package cognito

import (
	"cmp"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

const (
	passwordSymbols = "^$*.[]{}()?\"!@#%&/\\,><':;|_~`=+- "
	srpNHex         = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE649286651ECE45B3DC2007CB8A163BF0598DA48361C55D39A69163FA8FD24CF5F83655D23DCA3AD961C62F356208552BB9ED529077096966D670C354E4ABC9804F1746C08CA18217C32905E462E36CE3BE39E772C180E86039B2783A2EC07A28FB5C55DF06F4C52C9DE2BCBF6955817183995497CEA956AE515D2261898FA051015728E5A8AAAC42DAD33170D04507A33A85521ABDF1CBA64ECFB850458DBEF0A8AEA71575D060C7DB3970F85A6E1E4C7ABF5AE8CDB0933D71E8C94E04A25619DCEE3D2261AD2EE6BF12FFA06D98A0864D87602733EC86A64521F2B18177B200CBBE117577A615D6C770988C0BAD946E208E24FA074E5AB3143DB5BFCE0FD108E4B82D120A93AD2CAFFFFFFFFFFFFFFFF"
	purposeSignUp   = "signup"
	purposeReset    = "reset"
	purposeInvite   = "invite"
	purposeMFA      = "mfa"
	maxCodeAttempts = 5
	mfaSMS          = "SMS_MFA"
	mfaEmail        = "EMAIL_OTP"
)

var (
	bcryptCost         = 10
	srpN, _            = new(big.Int).SetString(srpNHex, 16)
	srpG               = big.NewInt(2)
	srpK               = new(big.Int).SetBytes(hexHash(padHex(srpN) + padHex(srpG)))
	errMFACodeMismatch = &Error{"CodeMismatchException", "Invalid code or auth state for the user."}
)

type (
	credentials    struct{ hash, salt, verifier string }
	srpServerState struct {
		A, B, b, salt, v *big.Int
		secretBlock      []byte
	}
	pendingCode struct {
		Code      string    `json:"code"`
		Attribute string    `json:"attribute,omitempty"`
		Created   time.Time `json:"created"`
		Expires   time.Time `json:"expires"`
		Attempts  int       `json:"attempts,omitempty"`
	}
	mfaPrefs struct {
		SMS       bool   `json:"sms,omitempty"`
		Email     bool   `json:"email,omitempty"`
		Preferred string `json:"preferred,omitempty"`
	}
	authChallenge struct {
		name, poolID, clientID, userKey string
		choice                          *choiceState
		srp                             *srpServerState
		expires                         time.Time
	}
	choiceState struct {
		username, sub, attribute, destination string
		offered                               []string
		simulated, confirmation               bool
		code                                  *pendingCode
	}
)

// --- Passwords & SRP ---

func checkPasswordPolicy(pp *PasswordPolicyType, pw string) error {
	minLen := 8
	if pp.MinimumLength != nil {
		minLen = int(*pp.MinimumLength)
	}
	fail := func(r string) error {
		return newError("InvalidPasswordException", "Password did not conform with policy: %s", r)
	}
	if len([]rune(pw)) < minLen {
		return fail("Password not long enough")
	}
	var upper, lower, number, symbol bool
	for _, r := range pw {
		switch {
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		case unicode.IsDigit(r):
			number = true
		case strings.ContainsRune(passwordSymbols, r):
			symbol = true
		}
	}
	switch {
	case pp.RequireUppercase && !upper:
		return fail("Password must have uppercase characters")
	case pp.RequireLowercase && !lower:
		return fail("Password must have lowercase characters")
	case pp.RequireNumbers && !number:
		return fail("Password must have numeric characters")
	case pp.RequireSymbols && !symbol:
		return fail("Password must have symbol characters")
	}
	return nil
}

func newCredentials(poolID, username, pw string) (credentials, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	if err != nil {
		return credentials{}, invalidParameter("Password could not be hashed: %v", err)
	}
	salt, verifier := newSRPVerifier(poolID, username, pw)
	return credentials{string(hash), salt, verifier}, nil
}

func (p *pool) applyCredentials(u *user, c credentials, temporary bool, now time.Time) {
	u.PasswordHash, u.SRPSalt, u.SRPVerifier, u.TempExpires = c.hash, c.salt, c.verifier, time.Time{}
	if temporary {
		u.TempExpires = now.Add(time.Duration(cmp.Or(p.passwordPolicy().TemporaryPasswordValidityDays, int32(7))) * 24 * time.Hour)
	}
}

func (p *pool) setPassword(u *user, pw string, temporary bool, now time.Time) error {
	c, err := newCredentials(p.Config.Id, u.Username, pw)
	if err == nil {
		p.applyCredentials(u, c, temporary, now)
	}
	return err
}

func passwordMatches(hash, pw string) bool {
	return hash != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

func generateTemporaryPassword(pp *PasswordPolicyType) string {
	n := 12
	if pp.MinimumLength != nil && int(*pp.MinimumLength) > n {
		n = int(*pp.MinimumLength)
	}
	return randomString("ABCDEFGHJKLMNPQRSTUVWXYZ", 2) + randomString("abcdefghijkmnopqrstuvwxyz", 2) + randomString(digits, 2) + "!" + randomString(alnum, n-7)
}

func secretHash(clientSecret, username, clientID string) string {
	mac := hmac.New(sha256.New, []byte(clientSecret))
	mac.Write([]byte(username + clientID))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func checkSecretHash(c *UserPoolClientType, given string, usernames ...string) error {
	if c.ClientSecret == "" {
		return nil
	}
	if given != "" {
		for _, name := range usernames {
			if name != "" && hmac.Equal([]byte(given), []byte(secretHash(c.ClientSecret, name, c.ClientId))) {
				return nil
			}
		}
	}
	return notAuthorized("Unable to verify secret hash for client %s", c.ClientId)
}

func padHex(n *big.Int) string {
	s := n.Text(16)
	if len(s)%2 == 1 {
		s = "0" + s
	}
	if strings.IndexByte("89abcdef", s[0]) >= 0 {
		return "00" + s
	}
	return s
}

func hexHash(h string) []byte {
	b, _ := hex.DecodeString(h)
	sum := sha256.Sum256(b)
	return sum[:]
}

func poolName(poolID string) string { _, name, _ := strings.Cut(poolID, "_"); return name }

func srpX(poolID, userID, password string, salt *big.Int) *big.Int {
	inner := sha256.Sum256([]byte(poolName(poolID) + userID + ":" + password))
	return new(big.Int).SetBytes(hexHash(padHex(salt) + hex.EncodeToString(inner[:])))
}

func newSRPVerifier(poolID, userID, password string) (string, string) {
	sb := make([]byte, 16)
	_, _ = rand.Read(sb)
	s := new(big.Int).SetBytes(sb)
	return s.Text(16), new(big.Int).Exp(srpG, srpX(poolID, userID, password, s), srpN).Text(16)
}

func startSRP(aHex, saltHex, verifierHex string) (*srpServerState, bool) {
	A, ok := new(big.Int).SetString(aHex, 16)
	salt, ok1 := new(big.Int).SetString(saltHex, 16)
	v, ok2 := new(big.Int).SetString(verifierHex, 16)
	if !ok || !ok1 || !ok2 || new(big.Int).Mod(A, srpN).Sign() == 0 {
		return nil, false
	}
	bb, block := make([]byte, 128), make([]byte, 64)
	_, _ = rand.Read(bb)
	_, _ = rand.Read(block)
	b := new(big.Int).Mod(new(big.Int).SetBytes(bb), srpN)
	B := new(big.Int).Exp(srpG, b, srpN)
	B.Mod(B.Add(B, new(big.Int).Mul(srpK, v)), srpN)
	return &srpServerState{A, B, b, salt, v, block}, true
}

func (st *srpServerState) challengeParams(username string) map[string]string {
	return map[string]string{
		"SALT": st.salt.Text(16), "SRP_B": st.B.Text(16),
		"SECRET_BLOCK": base64.StdEncoding.EncodeToString(st.secretBlock),
		"USERNAME":     username, "USER_ID_FOR_SRP": username,
	}
}

func (st *srpServerState) verify(poolID, userID, secretBlockB64, timestamp, signatureB64 string) bool {
	block, err := base64.StdEncoding.DecodeString(secretBlockB64)
	if err != nil || subtle.ConstantTimeCompare(block, st.secretBlock) != 1 {
		return false
	}
	u := new(big.Int).SetBytes(hexHash(padHex(st.A) + padHex(st.B)))
	if u.Sign() == 0 {
		return false
	}
	S := new(big.Int).Exp(st.v, u, srpN)
	S.Exp(S.Mod(S.Mul(S, st.A), srpN), st.b, srpN)
	key, err := srpKey(S, u)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(poolName(poolID) + userID))
	mac.Write(block)
	mac.Write([]byte(timestamp))
	got, err := base64.StdEncoding.DecodeString(signatureB64)
	return err == nil && hmac.Equal(got, mac.Sum(nil))
}

func srpKey(S, u *big.Int) ([]byte, error) {
	ikm, _ := hex.DecodeString(padHex(S))
	salt, _ := hex.DecodeString(padHex(u))
	return hkdf.Key(sha256.New, ikm, salt, "Caldera Derived Key", 16)
}

// --- Codes & MFA ---

func authCodePurpose(session string) string { return "auth:" + session }
func (s *Service) pickCode() string         { return cmp.Or(s.cfg.CognitoFixedCode, randomString(digits, 6)) }

func (s *Service) issueCode(p *pool, u *user, purpose, attribute string, ev codeEvent) string {
	code, ttl := s.pickCode(), time.Hour
	if purpose == purposeSignUp {
		ttl = 24 * time.Hour
	}
	s.storeCode(p, u, purpose, attribute, code, ttl)
	s.sendCustom(p, u, attribute, code, ev)
	return code
}

func (s *Service) storeCode(p *pool, u *user, purpose, attribute, code string, ttl time.Duration) {
	now := s.now()
	if u.Codes == nil {
		u.Codes = map[string]*pendingCode{}
	}
	u.Codes[purpose] = &pendingCode{Code: code, Attribute: attribute, Created: now, Expires: now.Add(ttl)}
	log.Printf("[cognito] code pool=%s user=%s purpose=%s code=%s", p.Config.Id, u.Username, purpose, code)
	s.markDirty()
}

func (s *Service) consumeCode(u *user, purpose, code string) error {
	pc := u.Codes[purpose]
	switch {
	case pc == nil:
		return errCodeMismatch
	case pc.Attempts >= maxCodeAttempts:
		return errAttemptLimit
	case s.now().After(pc.Expires):
		return errExpiredCode
	case pc.Code != code:
		pc.Attempts++
		s.markDirty()
		return errCodeMismatch
	}
	delete(u.Codes, purpose)
	s.markDirty()
	return nil
}

func deliveryDetails(u *user, attribute string) *CodeDeliveryDetailsType {
	v := u.Attributes[attribute]
	if v == "" {
		return nil
	}
	if attribute == "phone_number" {
		dest := v
		if len(v) > 4 {
			dest = "+" + strings.Repeat("*", len(v)-5) + v[len(v)-4:]
		}
		return &CodeDeliveryDetailsType{dest, "SMS", attribute}
	}
	dest := "***"
	if local, domain, ok := strings.Cut(v, "@"); ok && local != "" && domain != "" {
		host, tld, _ := strings.Cut(domain, ".")
		dest = local[:1] + "***@" + host[:1] + "***"
		if tld != "" {
			dest += "." + tld[strings.LastIndexByte(tld, '.')+1:]
		}
	}
	return &CodeDeliveryDetailsType{dest, "EMAIL", attribute}
}

func (s *Service) PendingCodes(poolID, username string) ([]PendingCode, error) {
	return withPool(s, poolID, false, func(p *pool) ([]PendingCode, error) {
		var users []*user
		if username != "" {
			u, err := p.mustFindUser(username)
			if err != nil {
				return nil, err
			}
			users = []*user{u}
		} else {
			for _, u := range p.Users {
				users = append(users, u)
			}
		}
		now, out := s.now(), []PendingCode{}
		for _, u := range users {
			for purpose, c := range u.Codes {
				if !now.After(c.Expires) && c.Attempts < maxCodeAttempts {
					out = append(out, PendingCode{poolID, u.Username, purpose, c.Code, c.Attribute, c.Created, c.Expires})
				}
			}
		}
		for id, ch := range s.challenges {
			if ch.poolID != poolID || !now.Before(ch.expires) || ch.choice == nil || ch.choice.simulated || ch.choice.code == nil {
				continue
			}
			u := p.Users[ch.userKey]
			if u == nil || u.Sub != ch.choice.sub || !u.Enabled || u.Attributes[ch.choice.attribute] != ch.choice.destination || username != "" && p.findUser(username) != u {
				continue
			}
			pc := ch.choice.code
			out = append(out, PendingCode{poolID, u.Username, authCodePurpose(id), pc.Code, pc.Attribute, pc.Created, pc.Expires})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
		return out, nil
	})
}

func (u *user) mfa() mfaPrefs {
	if u.MFA == nil {
		return mfaPrefs{}
	}
	return *u.MFA
}

func (u *user) mfaSettingList() (out []string) {
	if m := u.mfa(); m.SMS {
		out = append(out, mfaSMS)
	}
	if m := u.mfa(); m.Email {
		out = append(out, mfaEmail)
	}
	return out
}

func (p *pool) mfaMode() string {
	return cmp.Or(p.Mfa.MfaConfiguration, p.Config.MfaConfiguration, "OFF")
}

func (p *pool) mfaChallengeType(u *user) string {
	mode := p.mfaMode()
	if mode == "OFF" {
		return ""
	}
	m, enabled := u.mfa(), []string{}
	if m.SMS && u.Attributes["phone_number"] != "" {
		enabled = append(enabled, mfaSMS)
	}
	if m.Email && u.Attributes["email"] != "" && len(p.Mfa.EmailMfaConfiguration) > 0 {
		enabled = append(enabled, mfaEmail)
	}
	switch {
	case slices.Contains(enabled, m.Preferred):
		return m.Preferred
	case len(enabled) > 0:
		return enabled[0]
	case mode == "ON" && u.Attributes["phone_number"] != "":
		return mfaSMS
	}
	return ""
}

func applyMFAPreference(u *user, in *SetUserMFAPreferenceInput) error {
	if t := in.SoftwareTokenMfaSettings; t != nil && t.Enabled {
		return invalidParameter("User has not verified software token mfa")
	}
	m := u.mfa()
	set := func(st *SMSMfaSettingsType, kind, attr string, enabled *bool) error {
		if st == nil {
			return nil
		}
		if st.Enabled && u.Attributes[attr] == "" {
			return invalidParameter("User does not have an %s to use for %s.", attr, kind)
		}
		*enabled = st.Enabled
		if st.Enabled && st.PreferredMfa {
			m.Preferred = kind
		} else if m.Preferred == kind {
			m.Preferred = ""
		}
		return nil
	}
	if err := set(in.SMSMfaSettings, mfaSMS, "phone_number", &m.SMS); err != nil {
		return err
	}
	if err := set(in.EmailMfaSettings, mfaEmail, "email", &m.Email); err != nil {
		return err
	}
	if m == (mfaPrefs{}) {
		u.MFA = nil
	} else {
		u.MFA = &m
	}
	return nil
}

func (s *Service) SetUserMFAPreference(in *SetUserMFAPreferenceInput) (struct{}, error) {
	return s.mutateAccessUser(in.AccessToken, true, func(ac *accessContext) error { return applyMFAPreference(ac.user, in) })
}
func (s *Service) AdminSetUserMFAPreference(in *SetUserMFAPreferenceInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(_ *pool, u *user) error { return applyMFAPreference(u, in) })
}

// --- Auth flows ---

func snapshot(c *UserPoolClientType) *UserPoolClientType {
	if c == nil {
		return nil
	}
	cc := *c
	return &cc
}

func userIdent(p *pool, login string) (*user, string, string) {
	if u := p.findUser(login); u != nil {
		return u, u.Username, u.Sub
	}
	return nil, "", ""
}

func userMissing(c *UserPoolClientType) error {
	if c.PreventUserExistenceErrors == "ENABLED" {
		return errIncorrectPassword
	}
	return errUserNotFound
}

func (s *Service) resolveAuthClient(poolID, clientID string, admin bool) (*pool, *UserPoolClientType, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if admin {
		p, c, err := s.poolClient(poolID, clientID)
		return p, snapshot(c), err
	}
	p, c, err := s.lookupClient(clientID)
	return p, snapshot(c), err
}

func (s *Service) InitiateAuth(in *InitiateAuthInput) (*AuthOutput, error) {
	return s.startAuth(in, false, "USER_AUTH", "USER_PASSWORD_AUTH", "USER_SRP_AUTH", "REFRESH_TOKEN_AUTH", "REFRESH_TOKEN", "CUSTOM_AUTH")
}
func (s *Service) AdminInitiateAuth(in *InitiateAuthInput) (*AuthOutput, error) {
	return s.startAuth(in, true, "USER_AUTH", "ADMIN_USER_PASSWORD_AUTH", "ADMIN_NO_SRP_AUTH", "USER_SRP_AUTH", "REFRESH_TOKEN_AUTH", "REFRESH_TOKEN", "CUSTOM_AUTH")
}

func (s *Service) startAuth(in *InitiateAuthInput, admin bool, allowed ...string) (*AuthOutput, error) {
	if !slices.Contains(allowed, in.AuthFlow) {
		return nil, invalidParameter("Initiate Auth method not supported.")
	}
	p, c, err := s.resolveAuthClient(in.UserPoolId, in.ClientId, admin)
	if err != nil {
		return nil, err
	}
	if !allowsFlow(c, in.AuthFlow) {
		return nil, invalidParameter("%s flow not enabled for this client", in.AuthFlow)
	}
	params := in.AuthParameters
	switch in.AuthFlow {
	case "USER_AUTH":
		return s.userAuth(p, c, in)
	case "USER_PASSWORD_AUTH", "ADMIN_USER_PASSWORD_AUTH", "ADMIN_NO_SRP_AUTH":
		return s.passwordAuth(p, c, params["USERNAME"], params["PASSWORD"], params["SECRET_HASH"], in.ClientMetadata)
	case "USER_SRP_AUTH":
		return s.srpAuth(p, c, params, in.ClientMetadata)
	case "REFRESH_TOKEN_AUTH", "REFRESH_TOKEN":
		s.mu.Lock()
		job, err := s.refreshLocked(p, c, params)
		s.mu.Unlock()
		return s.finishAuth(&AuthOutput{ChallengeParameters: map[string]string{}}, job, err, in.ClientMetadata)
	default:
		return nil, invalidParameter("Custom auth lambda trigger is not configured for the user pool.")
	}
}

func (s *Service) passwordAuth(p *pool, c *UserPoolClientType, login, password, hash string, meta map[string]string) (*AuthOutput, error) {
	s.mu.RLock()
	u, username, sub := userIdent(p, login)
	s.mu.RUnlock()
	if err := checkSecretHash(c, hash, login, username, sub); err != nil {
		return nil, err
	}
	if u == nil {
		migrated, err := s.migrateUser(p, c, login, password, migrateOnSignIn, meta)
		if err != nil {
			return nil, err
		}
		if migrated == nil {
			return nil, userMissing(c)
		}
		u = migrated
	}
	s.mu.RLock()
	pwHash, enabled, username, preAuth := u.PasswordHash, u.Enabled, u.Username, preAuthenticationCall(p, u, c.ClientId, meta)
	s.mu.RUnlock()
	if !enabled {
		return nil, errUserDisabled
	}
	if _, err := s.invoke(preAuth); err != nil {
		return nil, err
	}
	if !passwordMatches(pwHash, password) {
		return nil, errIncorrectPassword
	}
	s.mu.Lock()
	var (
		out *AuthOutput
		job *tokenJob
		err error
	)
	if p.Users[p.userKey(username)] != u {
		err = userMissing(c)
	} else {
		out, job, err = s.completeAuth(p, c, u, false, "Authentication")
	}
	s.mu.Unlock()
	return s.finishAuth(out, job, err, meta)
}

func (s *Service) completeAuth(p *pool, c *UserPoolClientType, u *user, mfaDone bool, source string) (*AuthOutput, *tokenJob, error) {
	switch u.Status {
	case StatusUnconfirmed:
		return nil, nil, errUserNotConfirmed
	case StatusResetRequired:
		return nil, nil, errResetRequired
	case StatusForceChangePassword:
		if !u.TempExpires.IsZero() && s.now().After(u.TempExpires) {
			return nil, nil, errTempPasswordExpired
		}
		attrs := make(map[string]string, len(u.Attributes))
		for k, v := range u.Attributes {
			if k != "sub" {
				attrs[k] = v
			}
		}
		required := []string{}
		for _, sa := range p.Config.SchemaAttributes {
			if sa.Required && sa.Name != "sub" && u.Attributes[sa.Name] == "" {
				required = append(required, "userAttributes."+sa.Name)
			}
		}
		attrJSON, _ := json.Marshal(attrs)
		reqJSON, _ := json.Marshal(required)
		return s.challenge(p, c, u, "NEW_PASSWORD_REQUIRED", nil, map[string]string{
			"USER_ID_FOR_SRP": u.Username, "requiredAttributes": string(reqJSON), "userAttributes": string(attrJSON),
		}), nil, nil
	}
	if !mfaDone {
		if typ := p.mfaChallengeType(u); typ != "" {
			attr := "phone_number"
			if typ == mfaEmail {
				attr = "email"
			}
			s.issueCode(p, u, purposeMFA, attr, codeEvent{"Authentication", c.ClientId, nil})
			d := deliveryDetails(u, attr)
			return s.challenge(p, c, u, typ, nil, map[string]string{
				"CODE_DELIVERY_DELIVERY_MEDIUM": d.DeliveryMedium, "CODE_DELIVERY_DESTINATION": d.Destination, "USER_ID_FOR_SRP": u.Username,
			}), nil, nil
		}
	}
	sess, refresh := s.startSession(p, c, u)
	return &AuthOutput{ChallengeParameters: map[string]string{}}, s.prepareTokens(p, c, u, sess, refresh, source), nil
}

func (s *Service) finishAuth(out *AuthOutput, job *tokenJob, err error, meta map[string]string) (*AuthOutput, error) {
	if err != nil || job == nil {
		return out, err
	}
	job.callerMeta = meta
	if out.AuthenticationResult, err = s.issueTokens(job); err != nil {
		return nil, err
	}
	if job.source != "RefreshTokens" && job.lambda.PostAuthentication != "" {
		if _, err := s.invoke(&triggerCall{
			name: "PostAuthentication", arn: job.lambda.PostAuthentication, source: "PostAuthentication_Authentication",
			poolID: job.poolID, username: job.username, clientID: job.clientID,
			request: map[string]any{"userAttributes": job.userAttrs, "newDeviceUsed": false, "clientMetadata": clientMetadata(meta)},
		}); err != nil {
			log.Printf("[cognito] %v", err)
		}
	}
	return out, nil
}

func (s *Service) challenge(p *pool, c *UserPoolClientType, u *user, name string, srp *srpServerState, params map[string]string) *AuthOutput {
	now := s.now()
	for id, ch := range s.challenges {
		if now.After(ch.expires) {
			delete(s.challenges, id)
		}
	}
	session := randomString(alnum, 160)
	s.challenges[session] = &authChallenge{
		name, p.Config.Id, c.ClientId, p.userKey(u.Username), nil, srp,
		now.Add(time.Duration(cmp.Or(c.AuthSessionValidity, int32(3))) * time.Minute),
	}
	return &AuthOutput{ChallengeName: name, Session: session, ChallengeParameters: params}
}

func (s *Service) srpAuth(p *pool, c *UserPoolClientType, params, meta map[string]string) (*AuthOutput, error) {
	login := params["USERNAME"]
	s.mu.RLock()
	u, username, sub := userIdent(p, login)
	var preAuth *triggerCall
	if u != nil {
		preAuth = preAuthenticationCall(p, u, c.ClientId, meta)
	}
	s.mu.RUnlock()
	if err := checkSecretHash(c, params["SECRET_HASH"], login, username, sub); err != nil {
		return nil, err
	}
	if u == nil {
		return nil, userMissing(c)
	}
	if _, err := s.invoke(preAuth); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case p.Users[p.userKey(username)] != u:
		return nil, userMissing(c)
	case !u.Enabled:
		return nil, errUserDisabled
	}
	srp, ok := startSRP(params["SRP_A"], u.SRPSalt, u.SRPVerifier)
	if !ok {
		return nil, invalidParameter("Invalid SRP_A value.")
	}
	return s.challenge(p, c, u, "PASSWORD_VERIFIER", srp, srp.challengeParams(u.Username)), nil
}

func (s *Service) refreshLocked(p *pool, c *UserPoolClientType, params map[string]string) (*tokenJob, error) {
	ref, ok := p.refresh[hashToken(params["REFRESH_TOKEN"])]
	if !ok {
		return nil, errInvalidRefreshToken
	}
	u := p.Users[ref.userKey]
	if u == nil {
		return nil, errInvalidRefreshToken
	}
	sess := u.Sessions[ref.originJTI]
	if sess == nil || sess.ClientID != c.ClientId {
		return nil, errInvalidRefreshToken
	}
	if err := checkSecretHash(c, params["SECRET_HASH"], params["USERNAME"], u.Username, u.Sub); err != nil {
		return nil, err
	}
	switch {
	case sess.Revoked:
		return nil, errRefreshTokenRevoked
	case s.now().After(sess.Expires):
		return nil, notAuthorized("Refresh Token has expired")
	case !u.Enabled:
		return nil, errUserDisabled
	}
	return s.prepareTokens(p, c, u, sess, "", "RefreshTokens"), nil
}

func (s *Service) RespondToAuthChallenge(in *RespondToAuthChallengeInput) (*AuthOutput, error) {
	p, c, err := s.resolveAuthClient("", in.ClientId, false)
	if err != nil {
		return nil, err
	}
	return s.respond(p, c, in)
}
func (s *Service) AdminRespondToAuthChallenge(in *RespondToAuthChallengeInput) (*AuthOutput, error) {
	p, c, err := s.resolveAuthClient(in.UserPoolId, in.ClientId, true)
	if err != nil {
		return nil, err
	}
	return s.respond(p, c, in)
}

func (s *Service) respond(p *pool, c *UserPoolClientType, in *RespondToAuthChallengeInput) (*AuthOutput, error) {
	s.mu.RLock()
	ch := s.challenges[in.Session]
	native, username, policy := ch != nil && ch.choice != nil, "", *p.passwordPolicy()
	if ch != nil && p.Users[ch.userKey] != nil {
		username = p.Users[ch.userKey].Username
	}
	s.mu.RUnlock()
	if native {
		return s.respondChoice(p, c, in)
	}
	var creds credentials
	if in.ChallengeName == "NEW_PASSWORD_REQUIRED" {
		if username == "" {
			return nil, errInvalidSession
		}
		if err := checkPasswordPolicy(&policy, in.ChallengeResponses["NEW_PASSWORD"]); err != nil {
			return nil, err
		}
		var err error
		if creds, err = newCredentials(p.Config.Id, username, in.ChallengeResponses["NEW_PASSWORD"]); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	out, job, err := s.respondLocked(p, c, in, creds)
	s.mu.Unlock()
	return s.finishAuth(out, job, err, in.ClientMetadata)
}

func (s *Service) respondLocked(p *pool, c *UserPoolClientType, in *RespondToAuthChallengeInput, creds credentials) (*AuthOutput, *tokenJob, error) {
	ch := s.challenges[in.Session]
	if ch == nil || ch.name != in.ChallengeName || ch.clientID != c.ClientId || ch.poolID != p.Config.Id || s.now().After(ch.expires) {
		return nil, nil, errInvalidSession
	}
	delete(s.challenges, in.Session)
	u := p.Users[ch.userKey]
	if u == nil {
		return nil, nil, userMissing(c)
	}
	resp := in.ChallengeResponses
	if err := checkSecretHash(c, resp["SECRET_HASH"], resp["USERNAME"], u.Username, u.Sub); err != nil {
		return nil, nil, err
	}
	switch in.ChallengeName {
	case "PASSWORD_VERIFIER":
		if !ch.srp.verify(p.Config.Id, u.Username, resp["PASSWORD_CLAIM_SECRET_BLOCK"], resp["TIMESTAMP"], resp["PASSWORD_CLAIM_SIGNATURE"]) {
			return nil, nil, errIncorrectPassword
		}
		return s.completeAuth(p, c, u, false, "Authentication")
	case mfaSMS, mfaEmail:
		code := resp["SMS_MFA_CODE"]
		if in.ChallengeName == mfaEmail {
			code = resp["EMAIL_OTP_CODE"]
		}
		if err := s.consumeCode(u, purposeMFA, code); err != nil {
			if err == errCodeMismatch {
				s.challenges[in.Session] = ch
				return nil, nil, errMFACodeMismatch
			}
			return nil, nil, err
		}
		return s.completeAuth(p, c, u, true, "Authentication")
	case "NEW_PASSWORD_REQUIRED":
		var attrs []AttributeType
		for k, v := range resp {
			if name, ok := strings.CutPrefix(k, "userAttributes."); ok {
				attrs = append(attrs, AttributeType{name, v})
			}
		}
		sort.Slice(attrs, func(i, j int) bool { return attrs[i].Name < attrs[j].Name })
		if err := checkWritable(c, attrs); err != nil {
			return nil, nil, err
		}
		if err := p.validateAttributes(attrs, false); err != nil {
			return nil, nil, err
		}
		u.applyAttributes(attrs)
		for _, sa := range p.Config.SchemaAttributes {
			if sa.Required && sa.Name != "sub" && u.Attributes[sa.Name] == "" {
				return nil, nil, invalidParameter("Invalid attributes given, %s is missing", sa.Name)
			}
		}
		p.applyCredentials(u, creds, false, s.now())
		u.Status, u.Modified = StatusConfirmed, s.now()
		delete(u.Codes, purposeInvite)
		s.markDirty()
		return s.completeAuth(p, c, u, false, "NewPasswordChallenge")
	}
	return nil, nil, invalidParameter("Unsupported challenge %s.", in.ChallengeName)
}

// --- Passwordless USER_AUTH ---

func firstFactors(st *UserPoolSettings) []string {
	if st.Policies == nil || st.Policies.SignInPolicy == nil {
		return []string{"PASSWORD"}
	}
	return st.Policies.SignInPolicy.AllowedFirstAuthFactors
}

func validateSignInSettings(st *UserPoolSettings) error {
	factors := firstFactors(st)
	switch {
	case st.UserPoolTier != "" && !slices.Contains([]string{"LITE", "ESSENTIALS", "PLUS"}, st.UserPoolTier):
		return invalidParameter("Invalid UserPoolTier.")
	case st.MfaConfiguration != "" && !slices.Contains([]string{"OFF", "ON", "OPTIONAL"}, st.MfaConfiguration):
		return invalidParameter("Invalid MfaConfiguration.")
	case len(factors) == 0 || len(factors) > 4:
		return invalidParameter("AllowedFirstAuthFactors must contain between 1 and 4 factors.")
	}
	seen := map[string]bool{}
	for _, f := range factors {
		switch {
		case !slices.Contains([]string{"PASSWORD", "EMAIL_OTP", "SMS_OTP", "WEB_AUTHN"}, f) || seen[f]:
			return invalidParameter("Invalid AllowedFirstAuthFactors.")
		case f != "PASSWORD" && st.UserPoolTier == "LITE":
			return newError("FeatureUnavailableInTierException", "Passwordless authentication requires Essentials or Plus.")
		case (f == "EMAIL_OTP" || f == "SMS_OTP") && st.MfaConfiguration == "ON":
			return invalidParameter("Required MFA is incompatible with OTP first factors.")
		}
		seen[f] = true
	}
	return nil
}

func otpAttribute(factor string) string {
	if factor == "SMS_OTP" {
		return "phone_number"
	}
	return "email"
}

func simulatedUser(username string) *user {
	return &user{Username: username, Attributes: map[string]string{"email": username, "phone_number": "+00000000000"}}
}

func (p *pool) choiceFactors(u *user) []string {
	out := []string{}
	for _, factor := range firstFactors(&p.Config.UserPoolSettings) {
		switch factor {
		case "PASSWORD":
			if u == nil || u.PasswordHash != "" {
				out = append(out, "PASSWORD", "PASSWORD_SRP")
			}
		case "EMAIL_OTP", "SMS_OTP":
			if p.mfaMode() == "ON" || u != nil && (p.mfaMode() == "OPTIONAL" && (u.mfa().SMS || u.mfa().Email) || u.Status == StatusForceChangePassword || u.Status == StatusResetRequired) {
				continue
			}
			if u == nil || u.Attributes[otpAttribute(factor)] != "" {
				out = append(out, factor)
			}
		}
	}
	return out
}

func (s *Service) choiceChallenge(p *pool, c *UserPoolClientType, u *user, factor string, state *choiceState, meta map[string]string) *AuthOutput {
	out := s.challenge(p, c, u, factor, nil, map[string]string{"USERNAME": u.Username})
	ch := s.challenges[out.Session]
	copyState := *state
	copyState.code = nil
	ch.choice = &copyState
	if factor == "SELECT_CHALLENGE" {
		out.AvailableChallenges = slices.Clone(state.offered)
	}
	if factor == "EMAIL_OTP" || factor == "SMS_OTP" {
		attr, code := otpAttribute(factor), s.pickCode()
		ch.choice.attribute, ch.choice.destination = attr, u.Attributes[attr]
		ch.choice.code = &pendingCode{Code: code, Attribute: attr, Created: s.now(), Expires: ch.expires}
		if !state.simulated {
			log.Printf("[cognito] code pool=%s user=%s purpose=auth:%s code=%s", p.Config.Id, u.Username, out.Session, code)
			s.sendCustom(p, u, attr, code, codeEvent{"Authentication", c.ClientId, meta})
		}
		if d := deliveryDetails(u, attr); d != nil {
			out.ChallengeParameters["CODE_DELIVERY_DELIVERY_MEDIUM"], out.ChallengeParameters["CODE_DELIVERY_DESTINATION"] = d.DeliveryMedium, d.Destination
		}
	}
	return out
}

func (s *Service) userAuth(p *pool, c *UserPoolClientType, in *InitiateAuthInput) (*AuthOutput, error) {
	if in.Session != "" {
		return s.confirmationAuth(p, c, in)
	}
	params := in.AuthParameters
	if params["USERNAME"] == "" {
		return nil, invalidParameter("Missing required parameter USERNAME")
	}
	var (
		out      *AuthOutput
		factor   string
		fallback bool
	)
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if p.Config.UserPoolTier == "LITE" {
			return newError("FeatureUnavailableInTierException", "USER_AUTH requires Essentials or Plus.")
		}
		u, username, sub := userIdent(p, params["USERNAME"])
		if err := checkSecretHash(c, params["SECRET_HASH"], params["USERNAME"], username, sub); err != nil {
			return err
		}
		if u == nil && c.PreventUserExistenceErrors != "ENABLED" {
			if params["PREFERRED_CHALLENGE"] == "PASSWORD" && params["PASSWORD"] != "" && slices.Contains(p.choiceFactors(nil), "PASSWORD") {
				fallback = true
				return nil
			}
			return errUserNotFound
		}
		if u != nil && !u.Enabled {
			return errUserDisabled
		}
		state := &choiceState{username: username, sub: sub, simulated: u == nil, offered: p.choiceFactors(u)}
		if u == nil {
			u = simulatedUser(params["USERNAME"])
			state.username = u.Username
		}
		if len(state.offered) == 0 {
			return notAuthorized("No available authentication methods.")
		}
		factor = "SELECT_CHALLENGE"
		if slices.Contains(state.offered, params["PREFERRED_CHALLENGE"]) {
			factor = params["PREFERRED_CHALLENGE"]
		}
		out = s.choiceChallenge(p, c, u, factor, state, in.ClientMetadata)
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if fallback {
		return s.passwordAuth(p, c, params["USERNAME"], params["PASSWORD"], params["SECRET_HASH"], in.ClientMetadata)
	}
	if factor == "PASSWORD" && params["PASSWORD"] != "" || factor == "PASSWORD_SRP" && params["SRP_A"] != "" {
		return s.respondChoice(p, c, &RespondToAuthChallengeInput{ClientId: c.ClientId, Session: out.Session, ChallengeName: factor, ChallengeResponses: params, ClientMetadata: in.ClientMetadata})
	}
	return out, nil
}

func (s *Service) choiceUser(p *pool, c *UserPoolClientType, id string) (*authChallenge, *user, error) {
	ch := s.challenges[id]
	if ch == nil || ch.choice == nil || ch.clientID != c.ClientId || ch.poolID != p.Config.Id || !s.now().Before(ch.expires) ||
		s.pools[p.Config.Id] != p || p.Clients[c.ClientId] == nil || !allowsFlow(p.Clients[c.ClientId], "USER_AUTH") || p.Config.UserPoolTier == "LITE" {
		return nil, nil, errInvalidSession
	}
	if ch.choice.simulated {
		return ch, nil, nil
	}
	u := p.Users[ch.userKey]
	if u == nil || u.Sub != ch.choice.sub {
		return nil, nil, errInvalidSession
	}
	if !u.Enabled {
		return nil, nil, errUserDisabled
	}
	return ch, u, nil
}

func (s *Service) choiceStillValid(p *pool, c *UserPoolClientType, ch *authChallenge, u *user, factor string) bool {
	return p.Users[ch.userKey] == u && u.Enabled && s.now().Before(ch.expires) &&
		u.Attributes[ch.choice.attribute] == ch.choice.destination && slices.Contains(p.choiceFactors(u), factor) &&
		s.pools[p.Config.Id] == p && p.Clients[c.ClientId] != nil && allowsFlow(p.Clients[c.ClientId], "USER_AUTH")
}

func (s *Service) respondChoice(p *pool, c *UserPoolClientType, in *RespondToAuthChallengeInput) (*AuthOutput, error) {
	var (
		out    *AuthOutput
		job    *tokenJob
		pre    *triggerCall
		ch     *authChallenge
		u      *user
		factor string
		runPW  bool
		runOTP bool
		srpPre bool
		resp   = in.ChallengeResponses
	)
	err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var err error
		if ch, u, err = s.choiceUser(p, c, in.Session); err != nil {
			return err
		}
		state, login := ch.choice, resp["USERNAME"]
		if login == "" || state.simulated && login != state.username || !state.simulated && p.findUser(login) != u {
			return errInvalidSession
		}
		if err := checkSecretHash(c, resp["SECRET_HASH"], login, state.username, state.sub); err != nil {
			return err
		}
		factor = in.ChallengeName
		if ch.name == "SELECT_CHALLENGE" {
			if factor == "SELECT_CHALLENGE" {
				factor = resp["ANSWER"]
			}
			if !slices.Contains(state.offered, factor) {
				return invalidParameter("Selected challenge is not available.")
			}
		} else if ch.name != factor {
			return errInvalidSession
		}
		eligible := factor
		if eligible == "PASSWORD_VERIFIER" {
			eligible = "PASSWORD_SRP"
		}
		if !slices.Contains(p.choiceFactors(u), eligible) {
			return errInvalidSession
		}
		if state.simulated && u == nil {
			u = simulatedUser(state.username)
		}
		if ch.name == "SELECT_CHALLENGE" || factor == "PASSWORD" || factor == "PASSWORD_SRP" {
			delete(s.challenges, in.Session)
			if factor == "PASSWORD" && resp["PASSWORD"] != "" {
				if state.simulated && p.findUser(login) != nil {
					return errIncorrectPassword
				}
				runPW = true
				return nil
			}
			if factor == "PASSWORD_SRP" && resp["SRP_A"] != "" {
				salt, verifier := u.SRPSalt, u.SRPVerifier
				if state.simulated {
					salt, verifier = newSRPVerifier(p.Config.Id, u.Username, randomString(alnum, 32))
				}
				srp, ok := startSRP(resp["SRP_A"], salt, verifier)
				if !ok {
					return invalidParameter("Invalid SRP_A value.")
				}
				out = s.choiceChallenge(p, c, u, "PASSWORD_VERIFIER", state, in.ClientMetadata)
				s.challenges[out.Session].srp, out.ChallengeParameters = srp, srp.challengeParams(u.Username)
				pre, srpPre = preAuthenticationCall(p, u, c.ClientId, in.ClientMetadata), true
				return nil
			}
			out = s.choiceChallenge(p, c, u, factor, state, in.ClientMetadata)
			return nil
		}
		if factor == "PASSWORD_VERIFIER" {
			delete(s.challenges, in.Session)
			if state.simulated || ch.srp == nil || !ch.srp.verify(p.Config.Id, u.Username, resp["PASSWORD_CLAIM_SECRET_BLOCK"], resp["TIMESTAMP"], resp["PASSWORD_CLAIM_SIGNATURE"]) {
				return errIncorrectPassword
			}
			out, job, err = s.completeAuth(p, c, u, false, "Authentication")
			return err
		}
		switch {
		case state.code == nil || state.confirmation:
			return errInvalidSession
		case state.simulated || subtle.ConstantTimeCompare([]byte(state.code.Code), []byte(resp[factor+"_CODE"])) != 1:
			return errCodeMismatch
		case u.Attributes[state.attribute] != state.destination:
			return errInvalidSession
		}
		pre, runOTP = preAuthenticationCall(p, u, c.ClientId, in.ClientMetadata), true
		delete(s.challenges, in.Session)
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if runPW {
		return s.passwordAuth(p, c, resp["USERNAME"], resp["PASSWORD"], resp["SECRET_HASH"], in.ClientMetadata)
	}
	if srpPre {
		if _, err := s.invoke(pre); err != nil {
			s.mu.Lock()
			delete(s.challenges, out.Session)
			s.mu.Unlock()
			return nil, err
		}
		return out, nil
	}
	if !runOTP {
		return s.finishAuth(out, job, nil, in.ClientMetadata)
	}
	if _, err := s.invoke(pre); err != nil {
		return nil, err
	}
	var post *triggerCall
	err = func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.choiceStillValid(p, c, ch, u, factor) {
			return errInvalidSession
		}
		if err := p.claimAlias(u, ch.choice.attribute, false); err != nil {
			return err
		}
		wasUnconfirmed := u.Status == StatusUnconfirmed
		u.Attributes[ch.choice.attribute+"_verified"] = "true"
		if wasUnconfirmed {
			u.Status = StatusConfirmed
			delete(u.Codes, purposeSignUp)
			post = postConfirmationCall(p, u, "PostConfirmation_ConfirmSignUp", c.ClientId, in.ClientMetadata)
		}
		u.Modified = s.now()
		s.markDirty()
		var err error
		out, job, err = s.completeAuth(p, c, u, true, "Authentication")
		return err
	}()
	if err != nil {
		return nil, err
	}
	if _, err := s.invoke(post); err != nil {
		return nil, err
	}
	return s.finishAuth(out, job, nil, in.ClientMetadata)
}

func (s *Service) confirmationAuth(p *pool, c *UserPoolClientType, in *InitiateAuthInput) (*AuthOutput, error) {
	var (
		ch  *authChallenge
		u   *user
		pre *triggerCall
	)
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var err error
		if ch, u, err = s.choiceUser(p, c, in.Session); err != nil {
			return err
		}
		if !ch.choice.confirmation || u == nil || u.Status != StatusConfirmed || !s.choiceStillValid(p, c, ch, u, ch.name) {
			return errInvalidSession
		}
		delete(s.challenges, in.Session)
		pre = preAuthenticationCall(p, u, c.ClientId, in.ClientMetadata)
		return nil
	}(); err != nil {
		return nil, err
	}
	if _, err := s.invoke(pre); err != nil {
		return nil, err
	}
	s.mu.Lock()
	var (
		out *AuthOutput
		job *tokenJob
		err error
	)
	if !s.choiceStillValid(p, c, ch, u, ch.name) {
		err = errInvalidSession
	} else {
		out, job, err = s.completeAuth(p, c, u, true, "Authentication")
	}
	s.mu.Unlock()
	return s.finishAuth(out, job, err, in.ClientMetadata)
}

// --- Public user operations ---

func (p *pool) passwordlessSignUp(password string, attrs map[string]string) (bool, error) {
	if password != "" || p.Config.Policies == nil || p.Config.Policies.SignInPolicy == nil {
		return false, nil
	}
	factors := p.Config.Policies.SignInPolicy.AllowedFirstAuthFactors
	email, sms := slices.Contains(factors, "EMAIL_OTP"), slices.Contains(factors, "SMS_OTP")
	switch {
	case !email && !sms:
		return false, nil
	case email && attrs["email"] != "", sms && attrs["phone_number"] != "":
		return true, nil
	}
	return false, invalidParameter("A sign-up without a password needs an email or phone_number attribute that matches an allowed OTP sign-in method.")
}

func autoVerifyAttribute(p *pool, u *user) string {
	for _, attr := range []string{"email", "phone_number"} {
		if slices.Contains(p.Config.AutoVerifiedAttributes, attr) && u.Attributes[attr] != "" {
			return attr
		}
	}
	return ""
}

func (s *Service) clientUser(clientID, login, hash string) (*pool, *UserPoolClientType, *user, error) {
	p, c, err := s.lookupClient(clientID)
	if err != nil {
		return nil, nil, nil, err
	}
	u, username, sub := userIdent(p, login)
	if err := checkSecretHash(c, hash, login, username, sub); err != nil {
		return nil, nil, nil, err
	}
	if u == nil {
		return nil, nil, nil, userMissing(c)
	}
	return p, c, u, nil
}

func (p *pool) claimAlias(u *user, attr string, force bool) error {
	if !slices.Contains(p.Config.AliasAttributes, attr) {
		return nil
	}
	for _, other := range p.Users {
		if other == u || other.Attributes[attr+"_verified"] != "true" || other.Attributes[attr] != u.Attributes[attr] {
			continue
		}
		if !force {
			return newError("AliasExistsException", "An account with the %s already exists.", attr)
		}
		other.Attributes[attr+"_verified"] = "false"
	}
	return nil
}

func (s *Service) SignUp(in *SignUpInput) (*SignUpOutput, error) {
	sub, attrs := uuid.NewString(), attrMap(in.UserAttributes)
	var (
		p            *pool
		c            *UserPoolClientType
		username     string
		passwordless bool
		preSignUp    *triggerCall
	)
	if err := func() error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		var err error
		if p, c, err = s.lookupClient(in.ClientId); err != nil {
			return err
		}
		if username, err = p.resolveNewUsername(in.Username, attrs, sub); err != nil {
			return err
		}
		if passwordless, err = p.passwordlessSignUp(in.Password, attrs); err != nil {
			return err
		}
		if p.Config.AdminCreateUserConfig != nil && p.Config.AdminCreateUserConfig.AllowAdminCreateUserOnly {
			return notAuthorized("SignUp is not permitted for this user pool")
		}
		if err := checkSecretHash(c, in.SecretHash, in.Username); err != nil {
			return err
		}
		if err := checkWritable(c, in.UserAttributes); err != nil {
			return err
		}
		if err := p.validateAttributes(mapToAttrs(attrs), true); err != nil {
			return err
		}
		if !passwordless {
			if err := checkPasswordPolicy(p.passwordPolicy(), in.Password); err != nil {
				return err
			}
		}
		preSignUp = preSignUpCall(p, "PreSignUp_SignUp", username, c.ClientId, attrs, in.ValidationData, in.ClientMetadata)
		return nil
	}(); err != nil {
		return nil, err
	}
	resp, err := s.invoke(preSignUp)
	if err != nil {
		return nil, err
	}
	var creds credentials
	if !passwordless {
		if creds, err = newCredentials(p.Config.Id, username, in.Password); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pools[p.Config.Id] != p {
		return nil, poolNotFound(p.Config.Id)
	}
	if err := p.checkUsernameFree(username, attrs, false); err != nil {
		return nil, err
	}
	u := s.newUser(username, sub, attrs, StatusUnconfirmed)
	p.applyCredentials(u, creds, false, s.now())
	if resp["autoVerifyEmail"] == true && u.Attributes["email"] != "" {
		u.Attributes["email_verified"] = "true"
	}
	if resp["autoVerifyPhone"] == true && u.Attributes["phone_number"] != "" {
		u.Attributes["phone_number_verified"] = "true"
	}
	if resp["autoConfirmUser"] == true {
		u.Status = StatusConfirmed
	}
	p.Users[p.userKey(username)] = u
	s.markDirty()
	out := &SignUpOutput{UserSub: sub, UserConfirmed: u.Status == StatusConfirmed}
	if attr := autoVerifyAttribute(p, u); attr != "" && !out.UserConfirmed {
		s.issueCode(p, u, purposeSignUp, attr, codeEvent{"SignUp", c.ClientId, in.ClientMetadata})
		out.CodeDeliveryDetails = deliveryDetails(u, attr)
	}
	if !out.UserConfirmed && allowsFlow(c, "USER_AUTH") {
		pending := s.challenge(p, c, u, "SIGN_UP", nil, map[string]string{})
		s.challenges[pending.Session].choice = &choiceState{username: u.Username, sub: u.Sub}
		out.Session = pending.Session
	}
	return out, nil
}

func (s *Service) ConfirmSignUp(in *ConfirmSignUpInput) (*ConfirmSignUpOutput, error) {
	var (
		out  = &ConfirmSignUpOutput{}
		call *triggerCall
	)
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		p, c, u, err := s.clientUser(in.ClientId, in.Username, in.SecretHash)
		if err != nil {
			return err
		}
		if in.Session != "" {
			if ch, owner, sErr := s.choiceUser(p, c, in.Session); sErr != nil || owner != u || ch.name != "SIGN_UP" {
				return errInvalidSession
			}
		}
		if u.Status != StatusUnconfirmed {
			return notAuthorized("User cannot be confirmed. Current status is %s", u.Status)
		}
		attr := ""
		if pc := u.Codes[purposeSignUp]; pc != nil {
			attr = pc.Attribute
		}
		if err := s.consumeCode(u, purposeSignUp, in.ConfirmationCode); err != nil {
			return err
		}
		if attr != "" {
			if err := p.claimAlias(u, attr, in.ForceAliasCreation); err != nil {
				return err
			}
			u.Attributes[attr+"_verified"] = "true"
		}
		u.Status, u.Modified = StatusConfirmed, s.now()
		s.markDirty()
		if in.Session != "" {
			delete(s.challenges, in.Session)
		}
		call = postConfirmationCall(p, u, "PostConfirmation_ConfirmSignUp", c.ClientId, in.ClientMetadata)
		if attr != "" && allowsFlow(c, "USER_AUTH") {
			factor := "EMAIL_OTP"
			if attr == "phone_number" {
				factor = "SMS_OTP"
			}
			if slices.Contains(p.choiceFactors(u), factor) {
				proof := s.challenge(p, c, u, factor, nil, map[string]string{})
				s.challenges[proof.Session].choice = &choiceState{username: u.Username, sub: u.Sub, attribute: attr, destination: u.Attributes[attr], confirmation: true}
				out.Session = proof.Session
			}
		}
		return nil
	}(); err != nil {
		return nil, err
	}
	if _, err := s.invoke(call); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) ResendConfirmationCode(in *ClientUserInput) (*CodeDeliveryOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _, u, err := s.clientUser(in.ClientId, in.Username, in.SecretHash)
	if err != nil {
		return nil, err
	}
	if u.Status != StatusUnconfirmed {
		return nil, invalidParameter("User is already confirmed.")
	}
	attr := autoVerifyAttribute(p, u)
	if attr == "" {
		return nil, invalidParameter("Auto verification not turned on.")
	}
	s.issueCode(p, u, purposeSignUp, attr, codeEvent{"ResendCode", in.ClientId, in.ClientMetadata})
	return &CodeDeliveryOutput{deliveryDetails(u, attr)}, nil
}

func (s *Service) ForgotPassword(in *ClientUserInput) (*CodeDeliveryOutput, error) {
	s.mu.RLock()
	p, c, err := s.lookupClient(in.ClientId)
	missing, c := err == nil && p.findUser(in.Username) == nil, snapshot(c)
	s.mu.RUnlock()
	if missing {
		if err := checkSecretHash(c, in.SecretHash, in.Username); err != nil {
			return nil, err
		}
		if _, err := s.migrateUser(p, c, in.Username, "", migrateOnForgotPassword, in.ClientMetadata); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _, u, err := s.clientUser(in.ClientId, in.Username, in.SecretHash)
	if err != nil {
		return nil, err
	}
	if !u.Enabled {
		return nil, errUserDisabled
	}
	attr := recoveryAttribute(u)
	if attr == "" {
		return nil, invalidParameter("Cannot reset password for the user as there is no registered/verified email or phone_number")
	}
	s.issueCode(p, u, purposeReset, attr, codeEvent{"ForgotPassword", in.ClientId, in.ClientMetadata})
	return &CodeDeliveryOutput{deliveryDetails(u, attr)}, nil
}

func (s *Service) ConfirmForgotPassword(in *ConfirmForgotPasswordInput) (struct{}, error) {
	var call *triggerCall
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		p, c, u, err := s.clientUser(in.ClientId, in.Username, in.SecretHash)
		if err != nil {
			return err
		}
		if err := checkPasswordPolicy(p.passwordPolicy(), in.Password); err != nil {
			return err
		}
		if err := s.consumeCode(u, purposeReset, in.ConfirmationCode); err != nil {
			return err
		}
		if err := p.setPassword(u, in.Password, false, s.now()); err != nil {
			return err
		}
		if u.Status == StatusResetRequired || u.Status == StatusForceChangePassword {
			u.Status = StatusConfirmed
		}
		u.Modified = s.now()
		s.markDirty()
		call = postConfirmationCall(p, u, "PostConfirmation_ConfirmForgotPassword", c.ClientId, in.ClientMetadata)
		return nil
	}(); err != nil {
		return struct{}{}, err
	}
	_, err := s.invoke(call)
	return struct{}{}, err
}

func (s *Service) GetUser(in *AccessTokenInput) (*GetUserOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ac, err := s.authenticateAccess(in.AccessToken)
	if err != nil {
		return nil, err
	}
	return &GetUserOutput{ac.user.Username, ac.user.attributeList(nil), ac.user.mfaSettingList(), ac.user.mfa().Preferred}, nil
}

func (s *Service) UpdateUserAttributes(in *UpdateUserAttributesInput) (*UpdateUserAttributesOutput, error) {
	out := &UpdateUserAttributesOutput{[]CodeDeliveryDetailsType{}}
	if _, err := s.mutateAccessUser(in.AccessToken, true, func(ac *accessContext) error {
		if err := checkWritable(ac.client, in.UserAttributes); err != nil {
			return err
		}
		if err := ac.pool.validateAttributes(in.UserAttributes, false); err != nil {
			return err
		}
		for _, a := range in.UserAttributes {
			if sa := ac.pool.schemaAttribute(a.Name); sa != nil && !sa.Mutable && ac.user.Attributes[a.Name] != "" {
				return invalidParameter("Cannot modify the non-mutable attribute %s", a.Name)
			}
		}
		for _, attr := range ac.user.applyAttributes(in.UserAttributes) {
			if slices.Contains(ac.pool.Config.AutoVerifiedAttributes, attr) {
				ac.user.Attributes[attr+"_verified"] = "false"
				s.issueCode(ac.pool, ac.user, "verify:"+attr, attr, codeEvent{"UpdateUserAttribute", ac.client.ClientId, in.ClientMetadata})
				if d := deliveryDetails(ac.user, attr); d != nil {
					out.CodeDeliveryDetailsList = append(out.CodeDeliveryDetailsList, *d)
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) DeleteUser(in *AccessTokenInput) (struct{}, error) {
	return s.mutateAccessUser(in.AccessToken, false, func(ac *accessContext) error { ac.pool.deleteUser(ac.user); return nil })
}

func (s *Service) GlobalSignOut(in *AccessTokenInput) (struct{}, error) {
	return s.mutateAccessUser(in.AccessToken, false, func(ac *accessContext) error { ac.pool.revokeSessions(ac.user, ""); return nil })
}

func (s *Service) ChangePassword(in *ChangePasswordInput) (struct{}, error) {
	return s.mutateAccessUser(in.AccessToken, true, func(ac *accessContext) error {
		if ac.user.PasswordHash != "" && !passwordMatches(ac.user.PasswordHash, in.PreviousPassword) {
			return errIncorrectPassword
		}
		if err := checkPasswordPolicy(ac.pool.passwordPolicy(), in.ProposedPassword); err != nil {
			return err
		}
		return ac.pool.setPassword(ac.user, in.ProposedPassword, false, s.now())
	})
}

func (s *Service) RevokeToken(in *RevokeTokenInput) (struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, c, err := s.lookupClient(in.ClientId)
	if err != nil {
		return struct{}{}, err
	}
	switch {
	case c.ClientSecret != "" && in.ClientSecret != c.ClientSecret:
		return struct{}{}, notAuthorized("Client secret mismatch")
	case c.EnableTokenRevocation != nil && !*c.EnableTokenRevocation:
		return struct{}{}, newError("UnsupportedOperationException", "Token revocation is not enabled for this client")
	}
	if ref, ok := p.refresh[hashToken(in.Token)]; ok {
		if u := p.Users[ref.userKey]; u != nil {
			if sess := u.Sessions[ref.originJTI]; sess != nil && sess.ClientID != c.ClientId {
				return struct{}{}, newError("UnauthorizedException", "Token does not belong to the client")
			}
			p.revokeSessions(u, ref.originJTI)
			s.markDirty()
		}
	}
	return struct{}{}, nil
}

func (s *Service) GetUserAttributeVerificationCode(in *AttributeVerificationInput) (*CodeDeliveryOutput, error) {
	var out *CodeDeliveryOutput
	_, err := s.mutateAccessUser(in.AccessToken, false, func(ac *accessContext) error {
		if (in.AttributeName != "email" && in.AttributeName != "phone_number") || ac.user.Attributes[in.AttributeName] == "" {
			return invalidParameter("Invalid attribute name or the attribute has no value: %s", in.AttributeName)
		}
		s.issueCode(ac.pool, ac.user, "verify:"+in.AttributeName, in.AttributeName, codeEvent{"VerifyUserAttribute", ac.client.ClientId, in.ClientMetadata})
		out = &CodeDeliveryOutput{deliveryDetails(ac.user, in.AttributeName)}
		return nil
	})
	return out, err
}

func (s *Service) VerifyUserAttribute(in *AttributeVerificationInput) (struct{}, error) {
	return s.mutateAccessUser(in.AccessToken, true, func(ac *accessContext) error {
		if err := s.consumeCode(ac.user, "verify:"+in.AttributeName, in.Code); err != nil {
			return err
		}
		if err := ac.pool.claimAlias(ac.user, in.AttributeName, false); err != nil {
			return err
		}
		ac.user.Attributes[in.AttributeName+"_verified"] = "true"
		return nil
	})
}
