package cognito

import (
	"cmp"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const maxDetailUsers = 500

func (s *Service) Issuer(poolID string) string {
	switch mode := s.cfg.CognitoIssuer; mode {
	case "", "local":
		return s.LocalBaseURL() + "/" + poolID
	case "aws":
		return fmt.Sprintf("https://cognito-idp.%s.amazonaws.com/%s", s.cfg.Region, poolID)
	default:
		return strings.TrimRight(mode, "/") + "/" + poolID
	}
}

func (s *Service) LocalBaseURL() string {
	host := s.cfg.Host
	if ip := net.ParseIP(host); host == "" || (ip != nil && (ip.IsUnspecified() || ip.IsLoopback())) {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(s.cfg.Port))
}

func PoolIDFromIssuer(iss string) string {
	iss = strings.TrimRight(iss, "/")
	return iss[strings.LastIndexByte(iss, '/')+1:]
}

func PoolIDFromToken(token string) string {
	if claims, err := decodeClaims(token); err == nil {
		iss, _ := claims["iss"].(string)
		return PoolIDFromIssuer(iss)
	}
	return ""
}

type jwtHeader struct {
	Kid string `json:"kid"`
	Alg string `json:"alg"`
}

func signJWT(key *rsa.PrivateKey, kid string, claims map[string]any) (string, error) {
	h, _ := json.Marshal(jwtHeader{kid, "RS256"})
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func decodeJWTSegment(part string, dst any, useNumber bool) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if useNumber {
		dec.UseNumber()
	}
	return dec.Decode(dst)
}

func decodeClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed token")
	}
	var claims map[string]any
	return claims, decodeJWTSegment(parts[1], &claims, true)
}

func verifyJWT(p *pool, token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed token")
	}
	var h jwtHeader
	if err := decodeJWTSegment(parts[0], &h, false); err != nil {
		return nil, err
	}
	if h.Alg != "RS256" || h.Kid != p.KeyID {
		return nil, fmt.Errorf("unexpected key")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&p.key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		return nil, err
	}
	return decodeClaims(token)
}

func claimInt(claims map[string]any, name string) int64 {
	switch v := claims[name].(type) {
	case json.Number:
		n, _ := v.Int64()
		return n
	case float64:
		return int64(v)
	case int64:
		return v
	}
	return 0
}

func (s *Service) JWKS(poolID string) (map[string][]JWK, error) {
	return withPool(s, poolID, false, func(p *pool) (map[string][]JWK, error) {
		pub := p.key.PublicKey
		return map[string][]JWK{"keys": {{
			"RS256", base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			p.KeyID, "RSA", base64.RawURLEncoding.EncodeToString(pub.N.Bytes()), "sig",
		}}}, nil
	})
}

func (s *Service) OpenIDConfiguration(poolID string) (map[string]any, error) {
	return withPool(s, poolID, false, func(*pool) (map[string]any, error) {
		local := s.LocalBaseURL() + "/" + poolID
		return map[string]any{
			"issuer": s.Issuer(poolID), "jwks_uri": local + "/.well-known/jwks.json",
			"authorization_endpoint": local + "/oauth2/authorize", "token_endpoint": local + "/oauth2/token",
			"userinfo_endpoint": local + "/oauth2/userInfo", "response_types_supported": []string{"code", "token"},
			"subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"},
			"scopes_supported":                      []string{"openid", "email", "phone", "profile"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		}, nil
	})
}

func (p *pool) groupNames(u *user) []string {
	names := slices.Clone(u.Groups)
	prec := func(n string) int32 {
		if g := p.Groups[n]; g != nil && g.Precedence != nil {
			return *g.Precedence
		}
		return 1 << 30
	}
	sort.SliceStable(names, func(i, j int) bool {
		return cmp.Or(cmp.Compare(prec(names[i]), prec(names[j])), strings.Compare(names[i], names[j])) < 0
	})
	return names
}

type tokenJob struct {
	poolID, kid, clientID, username, source, refresh string
	key                                              *rsa.PrivateKey
	userAttrs, callerMeta                            map[string]string
	groups                                           []string
	lambda                                           LambdaConfigType
	id, access                                       map[string]any
	expiresIn                                        int
}

func (s *Service) prepareTokens(p *pool, c *UserPoolClientType, u *user, sess *session, refreshToken, source string) *tokenJob {
	now, eventID, iss, groups := s.now(), uuid.NewString(), s.Issuer(p.Config.Id), p.groupNames(u)
	units := tokenUnits(c)
	accessTTL, idTTL := s.tokenTTL(c.AccessTokenValidity, units.AccessToken), s.tokenTTL(c.IdTokenValidity, units.IdToken)
	base := func(use string, ttl time.Duration) map[string]any {
		m := map[string]any{
			"sub": u.Sub, "iss": iss, "token_use": use, "auth_time": sess.AuthTime.Unix(),
			"iat": now.Unix(), "exp": now.Add(ttl).Unix(), "event_id": eventID,
			"origin_jti": sess.OriginJTI, "jti": uuid.NewString(),
		}
		if len(groups) > 0 {
			m["cognito:groups"] = groups
		}
		return m
	}
	id, access := base("id", idTTL), base("access", accessTTL)
	id["aud"], id["cognito:username"] = c.ClientId, u.Username
	access["client_id"], access["scope"], access["username"] = c.ClientId, "aws.cognito.signin.user.admin", u.Username
	for k, v := range u.Attributes {
		if k == "sub" || (len(c.ReadAttributes) > 0 && !slices.Contains(c.ReadAttributes, k)) {
			continue
		}
		if k == "email_verified" || k == "phone_number_verified" {
			id[k] = v == "true"
		} else {
			id[k] = v
		}
	}
	return &tokenJob{
		p.Config.Id, p.KeyID, c.ClientId, u.Username, source, refreshToken, p.key,
		u.triggerAttributes(), nil, groups, p.lambdaConfig(), id, access, int(accessTTL / time.Second),
	}
}

func (s *Service) issueTokens(job *tokenJob) (*AuthenticationResultType, error) {
	if err := s.runPreTokenGeneration(job); err != nil {
		return nil, err
	}
	idToken, err := signJWT(job.key, job.kid, job.id)
	if err != nil {
		return nil, err
	}
	accessToken, err := signJWT(job.key, job.kid, job.access)
	if err != nil {
		return nil, err
	}
	return &AuthenticationResultType{accessToken, "Bearer", idToken, job.expiresIn, job.refresh}, nil
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Service) startSession(p *pool, c *UserPoolClientType, u *user) (*session, string) {
	now := s.now()
	for jti, old := range u.Sessions {
		if now.After(old.Expires) {
			delete(p.refresh, old.RefreshHash)
			delete(u.Sessions, jti)
		}
	}
	refresh := randomString(alnum, 96)
	sess := &session{uuid.NewString(), c.ClientId, hashToken(refresh), now, now.Add(refreshTTL(c)), false}
	if u.Sessions == nil {
		u.Sessions = map[string]*session{}
	}
	u.Sessions[sess.OriginJTI] = sess
	p.refresh[sess.RefreshHash] = refreshRef{p.userKey(u.Username), sess.OriginJTI}
	s.markDirty()
	return sess, refresh
}

func (p *pool) revokeSessions(u *user, originJTI string) {
	for jti, sess := range u.Sessions {
		if originJTI == "" || jti == originJTI {
			sess.Revoked = true
		}
	}
}

type accessContext struct {
	pool   *pool
	client *UserPoolClientType
	user   *user
	claims map[string]any
}

func (s *Service) authenticateAccess(token string) (*accessContext, error) {
	p, ok := s.pools[PoolIDFromToken(token)]
	if token == "" || !ok {
		return nil, errInvalidAccessToken
	}
	claims, err := verifyJWT(p, token)
	if err != nil || claims["token_use"] != "access" {
		return nil, errInvalidAccessToken
	}
	if s.now().Unix() >= claimInt(claims, "exp") {
		return nil, errAccessTokenExpired
	}
	username, _ := claims["username"].(string)
	u := p.Users[p.userKey(username)]
	if u == nil {
		return nil, notAuthorized("User does not exist.")
	}
	jti, _ := claims["origin_jti"].(string)
	if sess := u.Sessions[jti]; sess == nil || sess.Revoked {
		return nil, errAccessTokenRevoked
	}
	if !u.Enabled {
		return nil, errUserDisabled
	}
	clientID, _ := claims["client_id"].(string)
	return &accessContext{p, p.Clients[clientID], u, claims}, nil
}

func (s *Service) VerifyToken(token string) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.pools[PoolIDFromToken(token)]
	if !ok {
		return nil, fmt.Errorf("unknown issuer")
	}
	claims, err := verifyJWT(p, token)
	if err != nil {
		return nil, err
	}
	if s.now().Unix() >= claimInt(claims, "exp") {
		return nil, fmt.Errorf("token expired")
	}
	return claims, nil
}

// --- Dashboard & admin views ---

func (p *pool) lambdaTriggers() map[string]string {
	lc, out := p.lambdaConfig(), map[string]string{}
	for k, v := range map[string]string{
		"PreSignUp": lc.PreSignUp, "CustomMessage": lc.CustomMessage, "PostConfirmation": lc.PostConfirmation,
		"PreAuthentication": lc.PreAuthentication, "PostAuthentication": lc.PostAuthentication,
		"DefineAuthChallenge": lc.DefineAuthChallenge, "CreateAuthChallenge": lc.CreateAuthChallenge,
		"VerifyAuthChallengeResponse": lc.VerifyAuthChallengeResponse, "PreTokenGeneration": lc.PreTokenGeneration,
		"UserMigration": lc.UserMigration,
	} {
		if v != "" {
			out[k] = v
		}
	}
	for k, cfg := range map[string]*CustomSenderConfigType{
		"PreTokenGeneration": lc.PreTokenGenerationConfig, "CustomEmailSender": lc.CustomEmailSender, "CustomSMSSender": lc.CustomSMSSender,
	} {
		if cfg != nil && cfg.LambdaArn != "" {
			out[k] = cfg.LambdaArn
		}
	}
	return out
}

func (s *Service) summary(p *pool) PoolSummary {
	now, pending, domain := s.now(), 0, ""
	for _, u := range p.Users {
		for _, c := range u.Codes {
			if !now.After(c.Expires) && c.Attempts < maxCodeAttempts {
				pending++
			}
		}
	}
	if p.Domain != nil {
		domain = p.Domain.Domain
	}
	return PoolSummary{
		p.Config.Id, p.Config.Name, p.Config.Arn, s.Issuer(p.Config.Id),
		s.LocalBaseURL() + "/" + p.Config.Id + "/.well-known/jwks.json",
		len(p.Users), len(p.Clients), len(p.Groups), pending, p.mfaMode(),
		sortedKeys(p.lambdaTriggers()), p.lambdaConfig().KMSKeyID, domain,
		maps.Clone(p.Config.UserPoolTags), p.Config.CreationDate.Time(),
	}
}

func (s *Service) PoolSummaries() []PoolSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PoolSummary, 0, len(s.pools))
	for _, id := range sortedKeys(s.pools) {
		out = append(out, s.summary(s.pools[id]))
	}
	return out
}

func (s *Service) PoolCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.pools)
}

func validity(n *int32, unit, fallback string) string {
	if n == nil {
		return fallback
	}
	return strconv.Itoa(int(*n)) + " " + unit
}

func (s *Service) PoolDetail(poolID string) (*PoolDetail, error) {
	d, err := withPool(s, poolID, false, func(p *pool) (*PoolDetail, error) {
		d := &PoolDetail{PoolSummary: s.summary(p), LambdaConfig: p.lambdaTriggers()}
		if _, ok := d.LambdaConfig["PreTokenGeneration"]; ok {
			d.PreTokenVersion = "V1_0"
			if cfg := p.lambdaConfig().PreTokenGenerationConfig; cfg != nil && cfg.LambdaVersion != "" {
				d.PreTokenVersion = cfg.LambdaVersion
			}
		}
		st := PoolSettingsView{
			UsernameAttributes: p.Config.UsernameAttributes, AliasAttributes: p.Config.AliasAttributes,
			AutoVerifiedAttributes: p.Config.AutoVerifiedAttributes, CaseSensitive: p.caseSensitive(),
			PasswordPolicy: p.passwordPolicy(), MfaMode: p.mfaMode(), SmsMfa: len(p.Mfa.SmsMfaConfiguration) > 0,
			EmailMfa: len(p.Mfa.EmailMfaConfiguration) > 0, DeletionProtection: p.Config.DeletionProtection,
			AdminCreateOnly: p.Config.AdminCreateUserConfig != nil && p.Config.AdminCreateUserConfig.AllowAdminCreateUserOnly,
			Tags:            p.Config.UserPoolTags,
		}
		for _, a := range p.Config.SchemaAttributes {
			if strings.HasPrefix(a.Name, "custom:") || strings.HasPrefix(a.Name, "dev:") {
				st.CustomAttributes = append(st.CustomAttributes, a.Name)
			}
			if a.Required && a.Name != "sub" {
				st.RequiredAttributes = append(st.RequiredAttributes, a.Name)
			}
		}
		d.Settings = cloneJSON(st)
		ttl := ""
		if s.cfg.CognitoTokenTTL > 0 {
			ttl = s.cfg.CognitoTokenTTL.String()
		}
		d.Tarn = TarnSettingsView{cmp.Or(s.cfg.CognitoIssuer, "local"), s.cfg.CognitoFixedCode != "", ttl, s.invoker != nil}
		for _, id := range sortedKeys(p.Clients) {
			c, u := p.Clients[id], tokenUnits(p.Clients[id])
			access, idv := validity(c.AccessTokenValidity, u.AccessToken, "60 minutes"), validity(c.IdTokenValidity, u.IdToken, "60 minutes")
			if s.cfg.CognitoTokenTTL > 0 {
				access = s.cfg.CognitoTokenTTL.String() + " (TARN_COGNITO_TOKEN_TTL)"
				idv = access
			}
			d.Clients = append(d.Clients, ClientView{
				id, c.ClientName, c.ClientSecret != "", slices.Clone(c.ExplicitAuthFlows), access, idv,
				validity(&c.RefreshTokenValidity, u.RefreshToken, "30 days"), slices.Clone(c.ReadAttributes),
				slices.Clone(c.WriteAttributes), slices.Clone(c.AllowedOAuthFlows), slices.Clone(c.AllowedOAuthScopes),
				c.PreventUserExistenceErrors, c.EnableTokenRevocation == nil || *c.EnableTokenRevocation, c.CreationDate.Time(),
			})
		}
		members := map[string]int{}
		for _, u := range p.Users {
			for _, g := range u.Groups {
				members[g]++
			}
		}
		for _, name := range sortedKeys(p.Groups) {
			g := p.Groups[name]
			v := GroupView{Name: name, Precedence: g.Precedence, Members: members[name], Created: g.CreationDate.Time()}
			if g.Description != nil {
				v.Description = *g.Description
			}
			if g.RoleArn != nil {
				v.RoleArn = *g.RoleArn
			}
			d.GroupList = append(d.GroupList, v)
		}
		for _, rs := range p.ResourceServers {
			for _, sc := range rs.Scopes {
				d.ResourceScope = append(d.ResourceScope, rs.Identifier+"/"+sc.ScopeName)
			}
		}
		sort.Strings(d.ResourceScope)
		users := slices.Collect(maps.Values(p.Users))
		sort.Slice(users, func(i, j int) bool { return users[i].Created.After(users[j].Created) })
		d.UsersTotal = len(users)
		if len(users) > maxDetailUsers {
			d.UsersOmitted, users = len(users)-maxDetailUsers, users[:maxDetailUsers]
		}
		now := s.now()
		for _, u := range users {
			live := 0
			for _, sess := range u.Sessions {
				if !sess.Revoked && now.Before(sess.Expires) {
					live++
				}
			}
			d.UserList = append(d.UserList, UserView{
				u.Username, u.Sub, u.Status, u.Enabled, u.Attributes["email"], u.Attributes["email_verified"] == "true",
				u.Attributes["phone_number"], u.Attributes["phone_number_verified"] == "true", p.groupNames(u),
				u.mfaSettingList(), u.mfa().Preferred, live, maps.Clone(u.Attributes), u.Created, u.Modified,
			})
		}
		return d, nil
	})
	if err != nil {
		return nil, err
	}
	d.Codes, err = s.PendingCodes(poolID, "")
	return d, err
}

func (s *Service) ClientSecret(poolID, clientID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, c, err := s.poolClient(poolID, clientID)
	if err != nil {
		return "", err
	}
	return c.ClientSecret, nil
}

func (s *Service) MintTokens(poolID, clientID, username string) (*AuthenticationResultType, error) {
	s.mu.Lock()
	p, c, err := s.poolClient(poolID, clientID)
	var job *tokenJob
	if err == nil {
		if u, uErr := p.mustFindUser(username); uErr != nil {
			err = uErr
		} else if !u.Enabled {
			err = errUserDisabled
		} else {
			sess, refresh := s.startSession(p, c, u)
			job = s.prepareTokens(p, c, u, sess, refresh, "Authentication")
		}
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.issueTokens(job)
}

func (s *Service) DecodeToken(token string) *DecodedToken {
	out := &DecodedToken{}
	parts := strings.Split(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer ")), ".")
	if len(parts) != 3 {
		out.Error = "Not a JWT: expected three dot-separated parts."
		return out
	}
	if decodeJWTSegment(parts[0], &out.Header, false) != nil {
		out.Error = "The header is not valid base64url JSON."
		return out
	}
	if err := decodeJWTSegment(parts[1], &out.Claims, true); err != nil {
		out.Error = "The payload is not valid base64url JSON."
		return out
	}
	iss, _ := out.Claims["iss"].(string)
	out.PoolID = PoolIDFromIssuer(iss)
	if exp := claimInt(out.Claims, "exp"); exp > 0 {
		t := time.Unix(exp, 0).UTC()
		out.ExpiresAt, out.Expired = &t, !s.now().Before(t)
	}
	s.mu.RLock()
	if p, ok := s.pools[out.PoolID]; ok {
		out.KnownPool = true
		_, err := verifyJWT(p, strings.Join(parts, "."))
		out.SignatureValid = err == nil
	}
	s.mu.RUnlock()
	return out
}
