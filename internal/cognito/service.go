// Package cognito emulates Amazon Cognito User Pools.
package cognito

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
)

type (
	Error  struct{ Code, Message string }
	Sealer interface {
		Seal(plaintext string) (string, error)
		Unseal(sealed string) (string, error)
	}
	Index struct {
		mu             sync.RWMutex
		pools, clients map[string]string
	}
	Service struct {
		cfg        *config.Config
		index      *Index
		vault      Sealer
		invoker    TriggerInvoker
		encrypter  MessageEncrypter
		senders    sync.WaitGroup
		mu         sync.RWMutex
		pools      map[string]*pool
		challenges map[string]*authChallenge
		dirty      persist.Dirty
		flusher    *persist.Flusher
		now        func() time.Time
	}
	pool struct {
		Config          UserPoolType                   `json:"config"`
		Mfa             MfaSettings                    `json:"mfa"`
		KeyID           string                         `json:"keyId"`
		SigningKey      string                         `json:"signingKey"`
		Clients         map[string]*UserPoolClientType `json:"clients"`
		Users           map[string]*user               `json:"users"`
		Groups          map[string]*GroupType          `json:"groups"`
		ResourceServers map[string]*ResourceServerType `json:"resourceServers"`
		Domain          *DomainDescriptionType         `json:"domain,omitempty"`
		key             *rsa.PrivateKey
		refresh         map[string]refreshRef
	}
	refreshRef struct{ userKey, originJTI string }
	user       struct {
		Username     string                  `json:"username"`
		Sub          string                  `json:"sub"`
		Attributes   map[string]string       `json:"attributes"`
		PasswordHash string                  `json:"passwordHash,omitempty"`
		SRPSalt      string                  `json:"srpSalt,omitempty"`
		SRPVerifier  string                  `json:"srpVerifier,omitempty"`
		TempExpires  time.Time               `json:"tempPasswordExpires,omitzero"`
		Status       string                  `json:"status"`
		Enabled      bool                    `json:"enabled"`
		Created      time.Time               `json:"created"`
		Modified     time.Time               `json:"modified"`
		Groups       []string                `json:"groups,omitempty"`
		Codes        map[string]*pendingCode `json:"codes,omitempty"`
		Sessions     map[string]*session     `json:"sessions,omitempty"`
		MFA          *mfaPrefs               `json:"mfa,omitempty"`
	}
	session struct {
		OriginJTI   string    `json:"originJti"`
		ClientID    string    `json:"clientId"`
		RefreshHash string    `json:"refreshHash"`
		AuthTime    time.Time `json:"authTime"`
		Expires     time.Time `json:"expires"`
		Revoked     bool      `json:"revoked,omitempty"`
	}
	cognitoSnapshot struct {
		Pools []*pool `json:"pools"`
	}
)

var (
	errUserNotFound        = &Error{"UserNotFoundException", "User does not exist."}
	errIncorrectPassword   = &Error{"NotAuthorizedException", "Incorrect username or password."}
	errUserDisabled        = &Error{"NotAuthorizedException", "User is disabled."}
	errUserNotConfirmed    = &Error{"UserNotConfirmedException", "User is not confirmed."}
	errResetRequired       = &Error{"PasswordResetRequiredException", "Password reset required for the user"}
	errCodeMismatch        = &Error{"CodeMismatchException", "Invalid verification code provided, please try again."}
	errExpiredCode         = &Error{"ExpiredCodeException", "Invalid code provided, please request a code again."}
	errAttemptLimit        = &Error{"LimitExceededException", "Attempt limit exceeded, please try after some time."}
	errInvalidAccessToken  = &Error{"NotAuthorizedException", "Invalid Access Token"}
	errAccessTokenExpired  = &Error{"NotAuthorizedException", "Access Token has expired"}
	errAccessTokenRevoked  = &Error{"NotAuthorizedException", "Access Token has been revoked"}
	errInvalidRefreshToken = &Error{"NotAuthorizedException", "Invalid Refresh Token"}
	errRefreshTokenRevoked = &Error{"NotAuthorizedException", "Refresh Token has been revoked"}
	errInvalidSession      = &Error{"NotAuthorizedException", "Invalid session for the user, session is expired."}
	errTempPasswordExpired = &Error{"NotAuthorizedException", "Temporary password has expired and must be reset by an administrator."}
	errGroupNotFound       = &Error{"ResourceNotFoundException", "Group not found."}
	poolIDPattern          = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d_[0-9A-Za-z]+$`)
)

const (
	alnum      = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	lowerAlnum = "abcdefghijklmnopqrstuvwxyz0123456789"
	digits     = "0123456789"
)

func (e *Error) Error() string                 { return e.Code + ": " + e.Message }
func newError(code, f string, a ...any) *Error { return &Error{code, fmt.Sprintf(f, a...)} }
func invalidParameter(f string, a ...any) *Error {
	return newError("InvalidParameterException", f, a...)
}
func notAuthorized(f string, a ...any) *Error { return newError("NotAuthorizedException", f, a...) }
func resourceNotFound(f string, a ...any) *Error {
	return newError("ResourceNotFoundException", f, a...)
}
func poolNotFound(id string) *Error { return resourceNotFound("User pool %s does not exist.", id) }
func clientNotFound(id string) *Error {
	return resourceNotFound("User pool client %s does not exist.", id)
}
func NotImplemented(action string) *Error {
	return newError("NotImplementedException", "Tarn does not implement Cognito %s", action)
}
func IsPoolID(s string) bool                    { return poolIDPattern.MatchString(s) }
func ptr[T any](v T) *T                         { return &v }
func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
func (s *Service) SetVault(v Sealer)            { s.vault = v }
func (s *Service) markDirty()                   { s.dirty.Store(true) }
func NewIndex() *Index                          { return &Index{pools: map[string]string{}, clients: map[string]string{}} }
func NewService(cfg *config.Config, ix *Index) *Service {
	return &Service{cfg: cfg, index: ix, pools: map[string]*pool{}, challenges: map[string]*authChallenge{}, now: time.Now}
}

func randomString(alphabet string, n int) string {
	b, max := make([]byte, n), big.NewInt(int64(len(alphabet)))
	for i := range b {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		b[i] = alphabet[v.Int64()]
	}
	return string(b)
}

func (x *Index) AccountForPool(poolID string) (string, bool) {
	if x == nil {
		return "", false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	acct, ok := x.pools[poolID]
	return acct, ok
}

func (x *Index) AccountForClient(clientID string) (string, bool) {
	if x == nil {
		return "", false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	acct, ok := x.pools[x.clients[clientID]]
	return acct, ok
}

func (x *Index) write(fn func()) {
	if x != nil {
		x.mu.Lock()
		defer x.mu.Unlock()
		fn()
	}
}

func (x *Index) RemoveAccount(accountID string) {
	x.write(func() {
		for poolID, acct := range x.pools {
			if acct == accountID {
				delete(x.pools, poolID)
				maps.DeleteFunc(x.clients, func(_, p string) bool { return p == poolID })
			}
		}
	})
}

func (s *Service) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	var snap cognitoSnapshot
	ok, err := persist.LoadJSON(s.cfg.CognitoStatePath(), &snap)
	if err != nil || !ok {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range snap.Pools {
		if p == nil {
			continue
		}
		keyPEM := p.SigningKey
		if !strings.HasPrefix(keyPEM, "-----BEGIN") {
			if s.vault == nil {
				return fmt.Errorf("cognito pool %s: signing key is sealed but no vault is configured", p.Config.Id)
			}
			if keyPEM, err = s.vault.Unseal(keyPEM); err != nil {
				return fmt.Errorf("unseal cognito pool %s signing key: %w", p.Config.Id, err)
			}
		}
		key, err := parseKeyPEM(keyPEM)
		if err != nil {
			return fmt.Errorf("cognito pool %s signing key: %w", p.Config.Id, err)
		}
		p.SigningKey, p.key = keyPEM, key
		p.ensureMaps()
		for k, u := range p.Users {
			for jti, sess := range u.Sessions {
				p.refresh[sess.RefreshHash] = refreshRef{k, jti}
			}
		}
		s.pools[p.Config.Id] = p
		s.index.write(func() {
			s.index.pools[p.Config.Id] = s.cfg.AccountID
			for cid := range p.Clients {
				s.index.clients[cid] = p.Config.Id
			}
		})
	}
	return nil
}

func (s *Service) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}

func (s *Service) Close() {
	s.senders.Wait()
	s.flusher.Close()
	if s.cfg != nil {
		s.index.RemoveAccount(s.cfg.AccountID)
	}
}

func (s *Service) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	s.mu.RLock()
	pools := make([]*pool, 0, len(s.pools))
	for _, id := range sortedKeys(s.pools) {
		p := *s.pools[id]
		if s.vault != nil {
			sealed, err := s.vault.Seal(p.SigningKey)
			if err != nil {
				s.mu.RUnlock()
				log.Printf("[cognito] ERROR: failed to seal signing key for %s, aborting persist: %v", id, err)
				return
			}
			p.SigningKey = sealed
		}
		pools = append(pools, &p)
	}
	err := persist.SaveJSONAtomic(s.cfg.CognitoStatePath(), cognitoSnapshot{pools}, false)
	s.mu.RUnlock()
	if err != nil {
		log.Printf("[cognito] ERROR: save state: %v", err)
	}
}

func (p *pool) ensureMaps() {
	if p.Clients == nil {
		p.Clients = map[string]*UserPoolClientType{}
	}
	if p.Users == nil {
		p.Users = map[string]*user{}
	}
	if p.Groups == nil {
		p.Groups = map[string]*GroupType{}
	}
	if p.ResourceServers == nil {
		p.ResourceServers = map[string]*ResourceServerType{}
	}
	p.refresh = map[string]refreshRef{}
}

func parseKeyPEM(s string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, fmt.Errorf("invalid PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("signing key is not RSA")
	}
	return rk, nil
}

func cloneJSON[T any](v T) T {
	b, err := json.Marshal(v)
	var out T
	if err != nil || json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

func paginate(keys []string, limit int, token string, maxLimit int) ([]string, string, error) {
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	start := 0
	if token != "" {
		n, err := strconv.Atoi(token)
		if err != nil || n < 0 || n > len(keys) {
			return nil, "", invalidParameter("Invalid pagination token.")
		}
		start = n
	}
	end, next := min(start+limit, len(keys)), ""
	if end < len(keys) {
		next = strconv.Itoa(end)
	}
	return keys[start:end], next, nil
}

func paginateMap[V, Out any](m map[string]V, limit int, token string, maxLimit int, conv func(string, V) Out) ([]Out, string, error) {
	page, next, err := paginate(sortedKeys(m), limit, token, maxLimit)
	if err != nil {
		return nil, "", err
	}
	out := make([]Out, 0, len(page))
	for _, k := range page {
		out = append(out, conv(k, m[k]))
	}
	return out, next, nil
}

func (s *Service) lookupPool(poolID string) (*pool, error) {
	if p, ok := s.pools[poolID]; ok {
		return p, nil
	}
	return nil, poolNotFound(poolID)
}

func (s *Service) lookupClient(clientID string) (*pool, *UserPoolClientType, error) {
	for _, p := range s.pools {
		if c, ok := p.Clients[clientID]; ok {
			return p, c, nil
		}
	}
	return nil, nil, clientNotFound(clientID)
}

func (s *Service) poolClient(poolID, clientID string) (*pool, *UserPoolClientType, error) {
	p, err := s.lookupPool(poolID)
	if err != nil {
		return nil, nil, err
	}
	if c, ok := p.Clients[clientID]; ok {
		return p, c, nil
	}
	return nil, nil, clientNotFound(clientID)
}

func (s *Service) adminUser(poolID, username string) (*pool, *user, error) {
	p, err := s.lookupPool(poolID)
	if err != nil {
		return nil, nil, err
	}
	u, err := p.mustFindUser(username)
	if err != nil {
		return nil, nil, err
	}
	return p, u, nil
}

func withPool[T any](s *Service, poolID string, write bool, fn func(*pool) (T, error)) (T, error) {
	if write {
		s.mu.Lock()
		defer s.mu.Unlock()
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	p, err := s.lookupPool(poolID)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(p)
}

func (s *Service) mutateAdminUser(poolID, username string, touch bool, fn func(*pool, *user) error) (struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, u, err := s.adminUser(poolID, username)
	if err != nil {
		return struct{}{}, err
	}
	if err := fn(p, u); err != nil {
		return struct{}{}, err
	}
	if touch {
		u.Modified = s.now()
	}
	s.markDirty()
	return struct{}{}, nil
}

func (s *Service) mutateAccessUser(token string, touch bool, fn func(*accessContext) error) (struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ac, err := s.authenticateAccess(token)
	if err != nil {
		return struct{}{}, err
	}
	if err := fn(ac); err != nil {
		return struct{}{}, err
	}
	if touch {
		ac.user.Modified = s.now()
	}
	s.markDirty()
	return struct{}{}, nil
}
