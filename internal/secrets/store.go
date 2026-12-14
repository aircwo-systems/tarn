package secrets

import (
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const (
	vaultPrefix = "vault:v1:"
	vaultKeyLen = 32
)

var ErrSecretExists = errors.New("secret already exists")

type (
	Vault   struct{ gcm cipher.AEAD }
	store   = Store
	Service struct {
		*store
		cfg *config.Config
	}
	Store struct {
		mu      sync.RWMutex
		dirty   persist.Dirty
		flusher *persist.Flusher
		secrets map[string]*types.Secret
		cfg     *config.Config
		vault   *Vault
	}
	secretsSnapshot struct {
		Secrets []*types.Secret `json:"secrets"`
	}
)

func LoadOrCreateVault(keyPath string) (*Vault, error) {
	key, err := os.ReadFile(keyPath)
	if os.IsNotExist(err) {
		key = make([]byte, vaultKeyLen)
		_, _ = rand.Read(key)
		if err = cmp.Or(os.MkdirAll(filepath.Dir(keyPath), 0700), os.WriteFile(keyPath, key, 0600)); err != nil {
			return nil, fmt.Errorf("create vault key: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("read vault key: %w", err)
	}
	if len(key) != vaultKeyLen {
		return nil, fmt.Errorf("vault key must be exactly %d bytes, got %d", vaultKeyLen, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init GCM: %w", err)
	}
	return &Vault{gcm}, nil
}

func IsSealed(s string) bool                           { return strings.HasPrefix(s, vaultPrefix) }
func (v *Vault) Seal(plaintext string) (string, error) { return v.SealBytes([]byte(plaintext)) }
func (v *Vault) SealBytes(data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	nonce := make([]byte, v.gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return vaultPrefix + base64.StdEncoding.EncodeToString(v.gcm.Seal(nonce, nonce, data, nil)), nil
}
func (v *Vault) Unseal(sealed string) (string, error) {
	data, err := v.UnsealBytes(sealed)
	return string(data), err
}
func (v *Vault) UnsealBytes(sealed string) ([]byte, error) {
	if sealed == "" {
		return nil, nil
	}
	encoded, ok := strings.CutPrefix(sealed, vaultPrefix)
	if !ok {
		return nil, fmt.Errorf("not a sealed value (missing %s prefix)", vaultPrefix)
	}
	ct, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode sealed value: %w", err)
	}
	if ns := v.gcm.NonceSize(); len(ct) < ns {
		return nil, fmt.Errorf("sealed value too short")
	} else if plain, err := v.gcm.Open(nil, ct[:ns], ct[ns:], nil); err != nil {
		return nil, fmt.Errorf("decrypt: %w", err)
	} else {
		return plain, nil
	}
}

func NewService(cfg *config.Config) *Service { return &Service{NewStore(cfg), cfg} }
func (s *Service) DescribeSecret(nameOrArn string) (*types.Secret, error) {
	return s.PeekSecretValue(nameOrArn)
}
func (s *Service) PutSecretValue(nameOrArn, secretString string, secretBinary []byte) (*types.Secret, error) {
	return s.UpdateSecret(nameOrArn, secretString, secretBinary)
}
func (s *Service) CreateSecret(name, description, secretString string, secretBinary []byte, tags []types.SecretTag) (*types.Secret, error) {
	now, b := time.Now(), make([]byte, 3)
	_, _ = rand.Read(b)
	return s.store.CreateSecret(&types.Secret{
		ARN:  fmt.Sprintf("arn:aws:secretsmanager:%s:%s:secret:%s-%x", s.cfg.Region, s.cfg.AccountID, name, b),
		Name: name, Description: description, SecretString: secretString, SecretBinary: secretBinary,
		VersionId: uuid.New().String(), VersionStages: []string{"AWSCURRENT"}, Tags: tags,
		CreatedDate: now, LastChangedDate: now, LastAccessedDate: now,
	})
}

func NewStore(cfg *config.Config) *Store {
	return &Store{secrets: map[string]*types.Secret{}, cfg: cfg}
}
func (s *Store) SetVault(v *Vault) { s.vault = v }
func (s *Store) Close()            { s.flusher.Close() }
func (s *Store) Flush() {
	if s.flusher != nil {
		s.flusher.Flush()
		return
	}
	s.flushToDisk()
}

func (s *Store) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	if err := os.MkdirAll(s.cfg.SecretsDir(), 0755); err != nil {
		return fmt.Errorf("create secrets dir: %w", err)
	}
	var snap secretsSnapshot
	if ok, err := persist.LoadJSON(s.cfg.SecretsStatePath(), &snap); err != nil || !ok {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets = make(map[string]*types.Secret, len(snap.Secrets))
	for _, secret := range snap.Secrets {
		if secret == nil {
			continue
		}
		sec := cloneSecret(secret)
		if s.vault != nil {
			if err := unsealSecret(s.vault, sec); err != nil {
				return err
			}
		}
		s.secrets[sec.Name] = sec
	}
	return nil
}

func unsealSecret(v *Vault, sec *types.Secret) error {
	var err error
	if IsSealed(sec.SecretString) {
		if sec.SecretString, err = v.Unseal(sec.SecretString); err != nil {
			return fmt.Errorf("unseal secret %s: %w", sec.Name, err)
		}
	}
	if IsSealed(string(sec.SecretBinary)) {
		if sec.SecretBinary, err = v.UnsealBytes(string(sec.SecretBinary)); err != nil {
			return fmt.Errorf("unseal secret binary %s: %w", sec.Name, err)
		}
	}
	return nil
}

func (s *Store) CreateSecret(secret *types.Secret) (*types.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.secrets[secret.Name]; exists {
		return nil, ErrSecretExists
	}
	s.secrets[secret.Name] = cloneSecret(secret)
	s.dirty.Store(true)
	return cloneSecret(secret), nil
}

func (s *Store) withSecret(nameOrArn string, dirty bool, fn func(*types.Secret)) (*types.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sec := s.resolve(nameOrArn)
	if sec == nil {
		return nil, fmt.Errorf("secret %s not found", nameOrArn)
	}
	if fn != nil {
		fn(sec)
	}
	if dirty {
		s.dirty.Store(true)
	}
	return cloneSecret(sec), nil
}

func (s *Store) GetSecretValue(nameOrArn string) (*types.Secret, error) {
	return s.withSecret(nameOrArn, false, func(sec *types.Secret) { sec.LastAccessedDate = time.Now() })
}
func (s *Store) PeekSecretValue(nameOrArn string) (*types.Secret, error) {
	return s.withSecret(nameOrArn, false, nil)
}
func (s *Store) PeekSecretString(nameOrArn string) (string, bool) {
	if sec, err := s.PeekSecretValue(nameOrArn); err == nil {
		return sec.SecretString, true
	}
	return "", false
}
func (s *Store) SetKmsKeyID(nameOrArn, keyID string) error {
	_, err := s.withSecret(nameOrArn, true, func(sec *types.Secret) { sec.KmsKeyId = keyID })
	return err
}
func (s *Store) DeleteSecret(nameOrArn string) error {
	_, err := s.withSecret(nameOrArn, true, func(sec *types.Secret) { delete(s.secrets, sec.Name) })
	return err
}
func (s *Store) UpdateSecret(nameOrArn, secretString string, secretBinary []byte) (*types.Secret, error) {
	return s.withSecret(nameOrArn, true, func(sec *types.Secret) {
		if secretString != "" {
			sec.SecretString, sec.SecretBinary = secretString, nil
		} else if secretBinary != nil {
			sec.SecretBinary, sec.SecretString = secretBinary, ""
		}
		sec.VersionId, sec.LastChangedDate = uuid.New().String(), time.Now()
	})
}
func (s *Store) ListSecrets() []*types.Secret {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*types.Secret, 0, len(s.secrets))
	for _, name := range slices.Sorted(maps.Keys(s.secrets)) {
		out = append(out, cloneSecret(s.secrets[name]))
	}
	return out
}
func (s *Store) TagResource(nameOrArn string, tags []types.SecretTag) error {
	_, err := s.withSecret(nameOrArn, true, func(sec *types.Secret) {
		for _, t := range tags {
			if i := slices.IndexFunc(sec.Tags, func(e types.SecretTag) bool { return e.Key == t.Key }); i >= 0 {
				sec.Tags[i].Value = t.Value
			} else {
				sec.Tags = append(sec.Tags, t)
			}
		}
	})
	return err
}
func (s *Store) UntagResource(nameOrArn string, tagKeys []string) error {
	_, err := s.withSecret(nameOrArn, true, func(sec *types.Secret) {
		sec.Tags = slices.DeleteFunc(sec.Tags, func(t types.SecretTag) bool { return slices.Contains(tagKeys, t.Key) })
	})
	return err
}

func (s *Store) resolve(nameOrArn string) *types.Secret {
	if sec, ok := s.secrets[nameOrArn]; ok {
		return sec
	}
	var partial *types.Secret
	for _, sec := range s.secrets {
		if sec.ARN == nameOrArn {
			return sec
		}
		if partial == nil && (strings.HasSuffix(sec.ARN, ":secret:"+nameOrArn) || strings.Contains(sec.ARN, ":secret:"+nameOrArn+"-")) {
			partial = sec
		}
	}
	return partial
}

func (s *Store) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	snap := secretsSnapshot{s.ListSecrets()}
	if s.vault != nil {
		for _, sec := range snap.Secrets {
			var err error
			if sec.SecretString, err = s.vault.Seal(sec.SecretString); err != nil {
				log.Printf("[secrets] ERROR: failed to seal secret %s, aborting persist: %v", sec.Name, err)
				return
			}
			if len(sec.SecretBinary) > 0 {
				sealed, err := s.vault.SealBytes(sec.SecretBinary)
				if err != nil {
					log.Printf("[secrets] ERROR: failed to seal secret binary %s, aborting persist: %v", sec.Name, err)
					return
				}
				sec.SecretBinary = []byte(sealed)
			}
		}
	}
	_ = persist.SaveJSONAtomic(s.cfg.SecretsStatePath(), snap, false)
}

func cloneSecret(src *types.Secret) *types.Secret {
	if src == nil {
		return nil
	}
	c := *src
	c.SecretBinary, c.VersionStages, c.Tags = slices.Clone(src.SecretBinary), slices.Clone(src.VersionStages), slices.Clone(src.Tags)
	return &c
}
