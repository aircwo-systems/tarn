package cognito

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type (
	TriggerInvoker   func(ctx context.Context, functionArn string, payload []byte) ([]byte, error)
	MessageEncrypter func(keyID string, plaintext []byte, ctx map[string]string) ([]byte, error)
	callerMetaKey    struct{}
	triggerCall      struct {
		name, arn, version, source, poolID, username, clientID string
		request, response                                      map[string]any
		callerMeta                                             map[string]string
	}
	codeEvent struct {
		source, clientID string
		metadata         map[string]string
	}
)

const (
	triggerTimeout          = 30 * time.Second
	migrateOnSignIn         = "UserMigration_Authentication"
	migrateOnForgotPassword = "UserMigration_ForgotPassword"
)

var (
	metadataSources = map[string]bool{"SignUp": true, "ForgotPassword": true, "Authentication": true}
	reservedClaims  = []string{
		"acr", "amr", "at_hash", "aud", "auth_time", "azp", "client_id", "cognito:username",
		"exp", "iat", "identities", "iss", "jti", "nbf", "nonce", "origin_jti", "scope",
		"sub", "token_use", "username", "event_id",
	}
)

func (s *Service) SetTriggerInvoker(fn TriggerInvoker)     { s.invoker = fn }
func (s *Service) SetMessageEncrypter(fn MessageEncrypter) { s.encrypter = fn }
func (s *Service) WaitForSenders()                         { s.senders.Wait() }
func CallerMetadata(ctx context.Context) map[string]string {
	m, _ := ctx.Value(callerMetaKey{}).(map[string]string)
	return m
}
func WithCallerMetadata(ctx context.Context, meta map[string]string) context.Context {
	if len(meta) == 0 {
		return ctx
	}
	return context.WithValue(ctx, callerMetaKey{}, meta)
}
func clientMetadata(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func (u *user) triggerAttributes() map[string]string {
	attrs := maps.Clone(u.Attributes)
	if attrs == nil {
		attrs = map[string]string{}
	}
	if u.Status != "" {
		attrs["cognito:user_status"] = u.Status
	}
	return attrs
}

func (s *Service) invoke(call *triggerCall) (map[string]any, error) {
	if call == nil || call.arn == "" {
		return nil, nil
	}
	if s.invoker == nil {
		log.Printf("[cognito] %s trigger %s skipped: no Lambda invoker configured", call.name, call.arn)
		return nil, nil
	}
	resp := call.response
	if resp == nil {
		resp = map[string]any{}
	}
	payload, err := json.Marshal(map[string]any{
		"version": cmp.Or(call.version, "1"), "region": s.cfg.Region, "userPoolId": call.poolID, "userName": call.username,
		"callerContext": map[string]any{"awsSdkVersion": "aws-sdk-unknown-unknown", "clientId": call.clientID},
		"triggerSource": call.source, "request": call.request, "response": resp,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(WithCallerMetadata(context.Background(), call.callerMeta), triggerTimeout)
	defer cancel()
	out, err := s.invoker(ctx, call.arn, payload)
	if err != nil {
		return nil, newError("UserLambdaValidationException", "%s failed with error %s.", call.name, err.Error())
	}
	var result struct {
		Response map[string]any `json:"response"`
	}
	if json.Unmarshal(out, &result) != nil {
		return nil, newError("InvalidLambdaResponseException", "Invalid lambda response from %s.", call.name)
	}
	return result.Response, nil
}

func newTrigger(p *pool, name, arn, source, username, clientID string, req, resp map[string]any) *triggerCall {
	if arn == "" {
		return nil
	}
	return &triggerCall{name: name, arn: arn, source: source, poolID: p.Config.Id, username: username, clientID: clientID, request: req, response: resp}
}

func preSignUpCall(p *pool, source, username, clientID string, attrs map[string]string, validation []AttributeType, meta map[string]string) *triggerCall {
	return newTrigger(p, "PreSignUp", p.lambdaConfig().PreSignUp, source, username, clientID,
		map[string]any{"userAttributes": maps.Clone(attrs), "validationData": attrMap(validation), "clientMetadata": clientMetadata(meta)},
		map[string]any{"autoConfirmUser": false, "autoVerifyEmail": false, "autoVerifyPhone": false})
}
func postConfirmationCall(p *pool, u *user, source, clientID string, meta map[string]string) *triggerCall {
	return newTrigger(p, "PostConfirmation", p.lambdaConfig().PostConfirmation, source, u.Username, clientID,
		map[string]any{"userAttributes": u.triggerAttributes(), "clientMetadata": clientMetadata(meta)}, nil)
}
func preAuthenticationCall(p *pool, u *user, clientID string, meta map[string]string) *triggerCall {
	return newTrigger(p, "PreAuthentication", p.lambdaConfig().PreAuthentication, "PreAuthentication_Authentication", u.Username, clientID,
		map[string]any{"userAttributes": u.triggerAttributes(), "validationData": map[string]string{}, "userNotFound": false, "clientMetadata": clientMetadata(meta)}, nil)
}

func applyClaimOverrides(claims, details map[string]any) {
	if add, ok := details["claimsToAddOrOverride"].(map[string]any); ok {
		for k, v := range add {
			if slices.Contains(reservedClaims, k) || strings.HasPrefix(k, "cognito:") {
				log.Printf("[cognito] PreTokenGeneration cannot override reserved claim %q; ignored", k)
				continue
			}
			claims[k] = v
		}
	}
	if suppress, ok := details["claimsToSuppress"].([]any); ok {
		for _, v := range suppress {
			if k, ok := v.(string); ok && !slices.Contains(reservedClaims, k) {
				delete(claims, k)
			}
		}
	}
}

func (s *Service) runPreTokenGeneration(job *tokenJob) error {
	arn, version := job.lambda.PreTokenGeneration, "1"
	if cfg := job.lambda.PreTokenGenerationConfig; cfg != nil && cfg.LambdaArn != "" {
		arn = cfg.LambdaArn
		if cfg.LambdaVersion != "" && cfg.LambdaVersion != "V1_0" {
			version = "2"
		}
	}
	if arn == "" {
		return nil
	}
	scope, _ := job.access["scope"].(string)
	request := map[string]any{
		"userAttributes": job.userAttrs, "clientMetadata": map[string]string{},
		"groupConfiguration": map[string]any{"groupsToOverride": job.groups, "iamRolesToOverride": []string{}, "preferredRole": nil},
	}
	if version == "2" {
		request["scopes"] = strings.Fields(scope)
	}
	resp, err := s.invoke(&triggerCall{
		"PreTokenGeneration", arn, version, "TokenGeneration_" + job.source,
		job.poolID, job.username, job.clientID, request, nil, job.callerMeta,
	})
	if err != nil || resp == nil {
		return err
	}
	var details map[string]any
	if version == "1" {
		details, _ = resp["claimsOverrideDetails"].(map[string]any)
		applyClaimOverrides(job.id, details)
	} else {
		details, _ = resp["claimsAndScopeOverrideDetails"].(map[string]any)
		if idGen, _ := details["idTokenGeneration"].(map[string]any); idGen != nil {
			applyClaimOverrides(job.id, idGen)
		}
		if accessGen, _ := details["accessTokenGeneration"].(map[string]any); accessGen != nil {
			applyClaimOverrides(job.access, accessGen)
			scopes := strings.Fields(scope)
			if add, ok := accessGen["scopesToAdd"].([]any); ok {
				for _, v := range add {
					if sc, ok := v.(string); ok && !slices.Contains(scopes, sc) {
						scopes = append(scopes, sc)
					}
				}
			}
			if drop, ok := accessGen["scopesToSuppress"].([]any); ok {
				scopes = slices.DeleteFunc(scopes, func(sc string) bool { return slices.Contains(drop, any(sc)) })
			}
			job.access["scope"] = strings.Join(scopes, " ")
		}
	}
	if g, _ := details["groupOverrideDetails"].(map[string]any); g != nil {
		if raw, ok := g["groupsToOverride"].([]any); ok {
			groups := make([]string, 0, len(raw))
			for _, item := range raw {
				if name, ok := item.(string); ok {
					groups = append(groups, name)
				}
			}
			for _, claims := range []map[string]any{job.id, job.access} {
				if len(groups) == 0 {
					delete(claims, "cognito:groups")
				} else {
					claims["cognito:groups"] = groups
				}
			}
		}
	}
	return nil
}

func (s *Service) sendCustom(p *pool, u *user, attribute, code string, ev codeEvent) {
	lc := p.lambdaConfig()
	name, kind, sender := "CustomEmailSender", "customEmailSenderRequestV1", lc.CustomEmailSender
	if attribute == "phone_number" {
		name, kind, sender = "CustomSMSSender", "customSMSSenderRequestV1", lc.CustomSMSSender
	}
	if sender == nil || sender.LambdaArn == "" {
		return
	}
	if lc.KMSKeyID == "" || s.encrypter == nil {
		log.Printf("[cognito] %s trigger %s skipped: missing KMSKeyID or encrypter", name, sender.LambdaArn)
		return
	}
	if ev.source == "AdminCreateUser" {
		code = html.EscapeString(code)
	}
	request := map[string]any{"type": kind, "userAttributes": u.triggerAttributes()}
	if metadataSources[ev.source] {
		request["clientMetadata"] = clientMetadata(ev.metadata)
	}
	call := &triggerCall{name, sender.LambdaArn, "1", name + "_" + ev.source, p.Config.Id, u.Username, ev.clientID, request, nil, ev.metadata}
	keyID, encCtx := lc.KMSKeyID, map[string]string{"userpool-id": p.Config.Id}
	s.senders.Add(1)
	go func() {
		defer s.senders.Done()
		msg, err := s.encrypter(keyID, []byte(code), encCtx)
		if err != nil {
			log.Printf("[cognito] %s trigger %s skipped: encrypt code with %s: %v", name, call.arn, keyID, err)
			return
		}
		call.request["code"] = base64.StdEncoding.EncodeToString(msg)
		if _, err := s.invoke(call); err != nil {
			log.Printf("[cognito] %s trigger %s: %v", name, call.arn, err)
		}
	}()
}

func (s *Service) migrateUser(p *pool, c *UserPoolClientType, login, password, source string, meta map[string]string) (*user, error) {
	s.mu.RLock()
	arn, poolID := p.lambdaConfig().UserMigration, p.Config.Id
	s.mu.RUnlock()
	if arn == "" || login == "" || source == migrateOnSignIn && password == "" {
		return nil, nil
	}
	request := map[string]any{"validationData": map[string]string{}, "clientMetadata": clientMetadata(meta)}
	if source == migrateOnSignIn {
		request["password"] = password
	}
	resp, err := s.invoke(&triggerCall{name: "UserMigration", arn: arn, source: source, poolID: poolID, username: login, clientID: c.ClientId, request: request})
	if err != nil {
		return nil, err
	}
	rawAttrs, _ := resp["userAttributes"].(map[string]any)
	if len(rawAttrs) == 0 {
		return nil, nil
	}
	attrs := make(map[string]string, len(rawAttrs)+1)
	for k, v := range rawAttrs {
		if k != "sub" && k != "username" && !strings.HasPrefix(k, "cognito:") && v != nil {
			attrs[k] = fmt.Sprint(v)
		}
	}
	status := StatusConfirmed
	if source == migrateOnForgotPassword {
		if recoveryAttribute(&user{Attributes: attrs}) == "" {
			return nil, invalidParameter("Cannot reset password for the user as there is no registered/verified email or phone_number")
		}
		status = StatusResetRequired
	} else if fs, _ := resp["finalUserStatus"].(string); fs == StatusResetRequired {
		status = StatusResetRequired
	}
	sub := uuid.NewString()
	s.mu.RLock()
	username, err := p.resolveNewUsername(login, attrs, sub)
	if err == nil {
		err = p.validateAttributes(mapToAttrs(attrs), false)
	}
	s.mu.RUnlock()
	if err != nil {
		return nil, newError("UserLambdaValidationException", "UserMigration failed with error %s", err.Error())
	}
	var creds credentials
	if password != "" && source == migrateOnSignIn {
		if creds, err = newCredentials(poolID, username, password); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := p.findUser(login); existing != nil {
		return existing, nil
	}
	if err := p.checkUsernameFree(username, attrs, true); err != nil {
		return nil, err
	}
	u := s.newUser(username, sub, attrs, status)
	if creds.hash != "" {
		p.applyCredentials(u, creds, false, s.now())
	}
	p.Users[p.userKey(username)] = u
	s.markDirty()
	return u, nil
}
