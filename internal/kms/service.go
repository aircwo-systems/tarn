// Package kms emulates AWS Key Management Service symmetric keys, aliases,
// Encrypt/Decrypt, data keys, and AWS Encryption SDK message envelopes.
package kms

import (
	"bytes"
	"cmp"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/persist"
	"github.com/google/uuid"
)

type EpochTime time.Time

func (t EpochTime) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, float64(time.Time(t).UnixMilli())/1000, 'f', -1, 64), nil
}

type (
	Error  struct{ Code, Message string }
	Sealer interface {
		Seal(plaintext string) (string, error)
		Unseal(sealed string) (string, error)
	}
	Tag                       struct{ TagKey, TagValue string }
	KeyMetadataOutput         struct{ KeyMetadata KeyMetadata }
	KeyIDInput                struct{ KeyId string }
	KeyIDOutput               struct{ KeyId string }
	KeyListEntry              struct{ KeyId, KeyArn string }
	UpdateKeyDescriptionInput struct{ KeyId, Description string }
	AliasInput                struct{ AliasName, TargetKeyId string }
	KeyPolicyInput            struct{ KeyId, PolicyName, Policy string }
	GetKeyPolicyOutput        struct{ Policy, PolicyName string }
	GenerateRandomInput       struct{ NumberOfBytes int }
	GenerateRandomOutput      struct{ Plaintext []byte }
	KeyMetadata               struct {
		AWSAccountId, KeyId, Arn, Description, KeyUsage, KeyState, Origin, KeyManager, CustomerMasterKeySpec, KeySpec string
		CreationDate                                                                                                  EpochTime
		Enabled, MultiRegion                                                                                          bool
		DeletionDate                                                                                                  *EpochTime `json:"DeletionDate,omitempty"`
		EncryptionAlgorithms                                                                                          []string
	}
	CreateKeyInput struct {
		Description, KeyUsage, KeySpec, CustomerMasterKeySpec, Origin, Policy string
		MultiRegion                                                           bool
		Tags                                                                  []Tag
	}
	ScheduleKeyDeletionInput struct {
		KeyId               string
		PendingWindowInDays int
	}
	ScheduleKeyDeletionOutput struct {
		KeyId, KeyState     string
		DeletionDate        EpochTime
		PendingWindowInDays int
	}
	ListKeysInput struct {
		Limit  int
		Marker string
	}
	ListKeysOutput struct {
		Keys      []KeyListEntry
		Truncated bool
	}
	ListAliasesInput struct {
		KeyId, Marker string
		Limit         int
	}
	AliasListEntry struct {
		AliasName, AliasArn           string
		TargetKeyId                   string `json:"TargetKeyId,omitempty"`
		CreationDate, LastUpdatedDate EpochTime
	}
	ListAliasesOutput struct {
		Aliases   []AliasListEntry
		Truncated bool
	}
	TagResourceInput struct {
		KeyId string
		Tags  []Tag
	}
	UntagResourceInput struct {
		KeyId   string
		TagKeys []string
	}
	ListResourceTagsInput struct {
		KeyId, Marker string
		Limit         int
	}
	ListResourceTagsOutput struct {
		Tags      []Tag
		Truncated bool
	}
	ListKeyPoliciesOutput struct {
		PolicyNames []string
		Truncated   bool
	}
	KeyRotationInput struct {
		KeyId                string
		RotationPeriodInDays int
	}
	GetKeyRotationStatusOutput struct {
		KeyId                string
		KeyRotationEnabled   bool
		RotationPeriodInDays int `json:"RotationPeriodInDays,omitempty"`
	}
	EncryptInput struct {
		KeyId, EncryptionAlgorithm string
		Plaintext                  []byte
		EncryptionContext          map[string]string
	}
	EncryptOutput struct {
		CiphertextBlob             []byte
		KeyId, EncryptionAlgorithm string
	}
	DecryptInput struct {
		CiphertextBlob             []byte
		KeyId, EncryptionAlgorithm string
		EncryptionContext          map[string]string
	}
	DecryptOutput struct {
		KeyId, EncryptionAlgorithm string
		Plaintext                  []byte
	}
	ReEncryptInput struct {
		CiphertextBlob                                        []byte
		SourceKeyId, DestinationKeyId                         string
		SourceEncryptionContext, DestinationEncryptionContext map[string]string
	}
	ReEncryptOutput struct {
		CiphertextBlob                                                                []byte
		SourceKeyId, KeyId, SourceEncryptionAlgorithm, DestinationEncryptionAlgorithm string
	}
	GenerateDataKeyInput struct {
		KeyId, KeySpec    string
		NumberOfBytes     int
		EncryptionContext map[string]string
	}
	GenerateDataKeyOutput struct {
		CiphertextBlob []byte
		Plaintext      []byte `json:"Plaintext,omitempty"`
		KeyId          string
	}
	KeySummary struct {
		ID                 string            `json:"id"`
		Arn                string            `json:"arn"`
		Description        string            `json:"description,omitempty"`
		State              string            `json:"state"`
		Manager            string            `json:"manager"`
		Created            time.Time         `json:"created"`
		DeletionDate       *time.Time        `json:"deletionDate,omitempty"`
		Aliases            []string          `json:"aliases"`
		RotationEnabled    bool              `json:"rotationEnabled"`
		RotationPeriodDays int               `json:"rotationPeriodDays,omitempty"`
		Tags               map[string]string `json:"tags,omitempty"`
		TagCount           int               `json:"tagCount"`
		Policy             string            `json:"policy"`
		Usage              keyUsage          `json:"usage"`
	}
	Service struct {
		cfg     *config.Config
		vault   Sealer
		mu      sync.Mutex
		keys    map[string]*key
		aliases map[string]*alias
		usage   map[string]*keyUsage
		dirty   persist.Dirty
		flusher *persist.Flusher
		now     func() time.Time
	}
	key struct {
		ID              string    `json:"id"`
		Description     string    `json:"description"`
		State           string    `json:"state"`
		Manager         string    `json:"manager"`
		Created         time.Time `json:"created"`
		DeletionDate    time.Time `json:"deletionDate,omitzero"`
		Policy          string    `json:"policy"`
		Tags            []Tag     `json:"tags,omitempty"`
		RotationEnabled bool      `json:"rotationEnabled,omitempty"`
		RotationPeriod  int       `json:"rotationPeriodDays,omitempty"`
		Material        string    `json:"material"`
		material        []byte
	}
	alias struct {
		Name     string    `json:"name"`
		TargetID string    `json:"targetId"`
		Created  time.Time `json:"created"`
		Updated  time.Time `json:"updated"`
	}
	keyUsage struct {
		Encrypt     int64      `json:"encrypt"`
		Decrypt     int64      `json:"decrypt"`
		DataKeys    int64      `json:"dataKeys"`
		ReEncrypt   int64      `json:"reEncrypt"`
		Failures    int64      `json:"failures"`
		LastUsed    *time.Time `json:"lastUsed,omitempty"`
		LastError   string     `json:"lastError,omitempty"`
		LastErrorAt *time.Time `json:"lastErrorAt,omitempty"`
	}
	kmsSnapshot struct {
		Keys    []*key   `json:"keys"`
		Aliases []*alias `json:"aliases"`
	}
)

const (
	stateEnabled         = "Enabled"
	stateDisabled        = "Disabled"
	statePendingDeletion = "PendingDeletion"
	symmetricDefault     = "SYMMETRIC_DEFAULT"
	usageEncrypt         = "ENCRYPT_DECRYPT"
	managerCustomer      = "CUSTOMER"
	managerAWS           = "AWS"
	managedAliasPrefix   = "alias/aws/"
	blobVersion          = 0x01
	keyIDLen             = 36
	nonceLen             = 12
	tagLen               = 16
	blobHeader           = 1 + keyIDLen + nonceLen
	maxPlaintext         = 4096
	esdkVersion          = 0x01
	esdkTypeAEAD         = 0x80
	esdkSuiteID          = 0x0178
	esdkContentType      = 0x02
	esdkFrameLength      = 4096
	esdkProviderID       = "aws-kms"
	frameAAD             = "AWSKMSEncryptionClient Frame"
	finalFrameAAD        = "AWSKMSEncryptionClient Final Frame"
	finalFrameEnd        = 0xFFFFFFFF
)

var (
	errInvalidCiphertext = &Error{Code: "InvalidCiphertextException"}
	errIncorrectKey      = &Error{"IncorrectKeyException", "The key ID in the request does not identify a CMK that can perform this operation."}
	aliasNamePattern     = regexp.MustCompile(`^alias/[a-zA-Z0-9/_-]+$`)
)

func (e *Error) Error() string                 { return e.Code + ": " + e.Message }
func newError(code, f string, a ...any) *Error { return &Error{code, fmt.Sprintf(f, a...)} }
func validation(f string, a ...any) *Error     { return newError("ValidationException", f, a...) }
func notFound(f string, a ...any) *Error       { return newError("NotFoundException", f, a...) }
func NotImplemented(action string) *Error {
	return newError("UnsupportedOperationException", "Tarn does not implement KMS %s", action)
}
func (s *Service) SetVault(v Sealer) { s.vault = v }
func (s *Service) Close()            { s.flusher.Close() }
func (s *Service) arnPrefix() string {
	return fmt.Sprintf("arn:aws:kms:%s:%s:", s.cfg.Region, s.cfg.AccountID)
}
func (s *Service) keyARN(id string) string     { return s.arnPrefix() + "key/" + id }
func (s *Service) aliasARN(name string) string { return s.arnPrefix() + name }
func (s *Service) isExpired(k *key) bool {
	return k.State == statePendingDeletion && !s.now().Before(k.DeletionDate)
}
func (s *Service) KeyCount() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.keys) }
func randBytes(n int) []byte     { b := make([]byte, n); _, _ = rand.Read(b); return b }
func blobAAD(id string, ctx map[string]string) []byte {
	return append(append([]byte{blobVersion}, id...), SerializeEncryptionContext(ctx)...)
}
func frameIV(seq uint32) []byte {
	iv := make([]byte, nonceLen)
	binary.BigEndian.PutUint32(iv[nonceLen-4:], seq)
	return iv
}
func bodyAAD(msgID []byte, c string, seq uint32, n int) []byte {
	return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint32(append(bytes.Clone(msgID), c...), seq), uint64(n))
}
func checkRange(v, lo, hi int, field string) error {
	if v < lo || v > hi {
		return validation("1 validation error detected: Value '%d' at '%s' failed to satisfy constraint: Member must have value between %d and %d", v, field, lo, hi)
	}
	return nil
}

func NewService(cfg *config.Config) *Service {
	return &Service{cfg: cfg, keys: map[string]*key{}, aliases: map[string]*alias{}, usage: map[string]*keyUsage{}, now: time.Now}
}

func (s *Service) Init() error {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return nil
	}
	s.flusher = persist.StartFlusher(&s.dirty, s.flushToDisk)
	var snap kmsSnapshot
	ok, err := persist.LoadJSON(s.cfg.KMSStatePath(), &snap)
	if err != nil || !ok {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range snap.Keys {
		mat := k.Material
		if strings.HasPrefix(mat, "vault:") {
			if s.vault == nil {
				return fmt.Errorf("kms key %s: material is sealed but no vault is configured", k.ID)
			}
			if mat, err = s.vault.Unseal(mat); err != nil {
				return fmt.Errorf("unseal kms key %s: %w", k.ID, err)
			}
		}
		raw, err := base64.StdEncoding.DecodeString(mat)
		if err != nil || len(raw) != 32 {
			return fmt.Errorf("kms key %s: invalid key material", k.ID)
		}
		k.Material, k.material = mat, raw
		s.keys[k.ID] = k
	}
	for _, a := range snap.Aliases {
		s.aliases[a.Name] = a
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

func (s *Service) flushToDisk() {
	if s.cfg == nil || !s.cfg.PersistenceEnabled {
		return
	}
	s.mu.Lock()
	keys, aliases := make([]*key, 0, len(s.keys)), make([]*alias, 0, len(s.aliases))
	for _, id := range slices.Sorted(maps.Keys(s.keys)) {
		k := *s.keys[id]
		if s.vault != nil {
			sealed, err := s.vault.Seal(k.Material)
			if err != nil {
				s.mu.Unlock()
				log.Printf("[kms] ERROR: failed to seal key %s, aborting persist: %v", id, err)
				return
			}
			k.Material = sealed
		}
		keys = append(keys, &k)
	}
	for _, name := range slices.Sorted(maps.Keys(s.aliases)) {
		a := *s.aliases[name]
		aliases = append(aliases, &a)
	}
	s.mu.Unlock()
	if err := persist.SaveJSONAtomic(s.cfg.KMSStatePath(), kmsSnapshot{keys, aliases}, false); err != nil {
		log.Printf("[kms] ERROR: save state: %v", err)
	}
}

func (s *Service) newKeyLocked(description, manager, policy string, tags []Tag) *key {
	mat := randBytes(32)
	policy = cmp.Or(policy, fmt.Sprintf("{\n  \"Version\" : \"2012-10-17\",\n  \"Id\" : \"key-default-1\",\n  \"Statement\" : [ {\n    \"Sid\" : \"Enable IAM User Permissions\",\n    \"Effect\" : \"Allow\",\n    \"Principal\" : {\n      \"AWS\" : \"arn:aws:iam::%s:root\"\n    },\n    \"Action\" : \"kms:*\",\n    \"Resource\" : \"*\"\n  } ]\n}", s.cfg.AccountID))
	k := &key{
		ID: uuid.NewString(), Description: description, State: stateEnabled, Manager: manager,
		Created: s.now(), Policy: policy, Tags: tags, Material: base64.StdEncoding.EncodeToString(mat), material: mat,
	}
	s.keys[k.ID] = k
	s.dirty.Store(true)
	return k
}

func (s *Service) expiredLocked(k *key) bool {
	if !s.isExpired(k) {
		return false
	}
	delete(s.keys, k.ID)
	maps.DeleteFunc(s.aliases, func(_ string, a *alias) bool { return a.TargetID == k.ID })
	s.dirty.Store(true)
	return true
}

func (s *Service) resolveKeyLocked(ref string, mutate bool) (*key, error) {
	name := strings.TrimSpace(ref)
	if name == "" {
		return nil, validation("1 validation error detected: Value null at 'keyId' failed to satisfy constraint: Member must not be null")
	}
	if strings.HasPrefix(name, "arn:") {
		rest, ok := strings.CutPrefix(name, s.arnPrefix())
		if !ok {
			return nil, notFound("Key '%s' does not exist", name)
		}
		name = rest
	}
	if strings.HasPrefix(name, "alias/") {
		a := s.aliases[name]
		if a == nil {
			if !mutate || !strings.HasPrefix(name, managedAliasPrefix) {
				return nil, notFound("Alias %s is not found.", s.aliasARN(name))
			}
			k, now := s.newKeyLocked("Default key that protects my "+strings.TrimPrefix(name, managedAliasPrefix)+" resources when no other key is defined", managerAWS, "", nil), s.now()
			a = &alias{Name: name, TargetID: k.ID, Created: now, Updated: now}
			s.aliases[name] = a
		}
		name = a.TargetID
	}
	id := strings.TrimPrefix(name, "key/")
	k := s.keys[id]
	if k == nil || (mutate && s.expiredLocked(k)) || (!mutate && s.isExpired(k)) {
		return nil, notFound("Key '%s' does not exist", s.keyARN(id))
	}
	return k, nil
}

func (s *Service) checkUsable(k *key) error {
	switch k.State {
	case stateDisabled:
		return newError("DisabledException", "%s is disabled.", s.keyARN(k.ID))
	case statePendingDeletion:
		return newError("KMSInvalidStateException", "%s is pending deletion.", s.keyARN(k.ID))
	}
	return nil
}

func (s *Service) usableLocked(keyID string) (*key, error) {
	k, err := s.resolveKeyLocked(keyID, true)
	if err != nil {
		return nil, err
	}
	return k, s.checkUsable(k)
}

func (s *Service) metadata(k *key) KeyMetadata {
	m := KeyMetadata{
		AWSAccountId: s.cfg.AccountID, KeyId: k.ID, Arn: s.keyARN(k.ID), CreationDate: EpochTime(k.Created),
		Enabled: k.State == stateEnabled, Description: k.Description, KeyUsage: usageEncrypt, KeyState: k.State,
		Origin: "AWS_KMS", KeyManager: k.Manager, CustomerMasterKeySpec: symmetricDefault,
		KeySpec: symmetricDefault, EncryptionAlgorithms: []string{symmetricDefault},
	}
	if k.State == statePendingDeletion {
		d := EpochTime(k.DeletionDate)
		m.DeletionDate = &d
	}
	return m
}

func withKey[T any](s *Service, keyID string, fn func(*key) T) (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := s.resolveKeyLocked(keyID, true)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(k), nil
}

func (s *Service) mutateCustomerKey(keyID string, fn func(*key) error) (*struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := s.resolveKeyLocked(keyID, true)
	if err != nil {
		return nil, err
	}
	if k.Manager == managerAWS {
		return nil, newError("AccessDeniedException", "AWS managed key %s cannot be modified.", s.keyARN(k.ID))
	}
	if err := fn(k); err != nil {
		return nil, err
	}
	s.dirty.Store(true)
	return &struct{}{}, nil
}

func (s *Service) CreateKey(in *CreateKeyInput) (*KeyMetadataOutput, error) {
	spec := cmp.Or(in.KeySpec, in.CustomerMasterKeySpec)
	switch {
	case spec != "" && spec != symmetricDefault:
		return nil, NotImplemented("KeySpec " + spec)
	case in.KeyUsage != "" && in.KeyUsage != usageEncrypt:
		return nil, NotImplemented("KeyUsage " + in.KeyUsage)
	case in.Origin != "" && in.Origin != "AWS_KMS":
		return nil, NotImplemented("Origin " + in.Origin)
	case in.MultiRegion:
		return nil, NotImplemented("multi-Region keys")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return &KeyMetadataOutput{s.metadata(s.newKeyLocked(in.Description, managerCustomer, in.Policy, slices.Clone(in.Tags)))}, nil
}

func (s *Service) DescribeKey(in *KeyIDInput) (*KeyMetadataOutput, error) {
	return withKey(s, in.KeyId, func(k *key) *KeyMetadataOutput { return &KeyMetadataOutput{s.metadata(k)} })
}
func (s *Service) UpdateKeyDescription(in *UpdateKeyDescriptionInput) (*struct{}, error) {
	return s.mutateCustomerKey(in.KeyId, func(k *key) error { k.Description = in.Description; return nil })
}
func (s *Service) EnableKey(in *KeyIDInput) (*struct{}, error) {
	return s.setKeyState(in.KeyId, stateEnabled)
}
func (s *Service) DisableKey(in *KeyIDInput) (*struct{}, error) {
	return s.setKeyState(in.KeyId, stateDisabled)
}
func (s *Service) setKeyState(keyID, state string) (*struct{}, error) {
	return s.mutateCustomerKey(keyID, func(k *key) error {
		if k.State == statePendingDeletion {
			return s.checkUsable(k)
		}
		k.State = state
		return nil
	})
}

func (s *Service) ListKeys(*ListKeysInput) (*ListKeysOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &ListKeysOutput{Keys: []KeyListEntry{}}
	for _, id := range slices.Sorted(maps.Keys(s.keys)) {
		if !s.expiredLocked(s.keys[id]) {
			out.Keys = append(out.Keys, KeyListEntry{id, s.keyARN(id)})
		}
	}
	return out, nil
}

func (s *Service) ScheduleKeyDeletion(in *ScheduleKeyDeletionInput) (*ScheduleKeyDeletionOutput, error) {
	days := cmp.Or(in.PendingWindowInDays, 30)
	if err := checkRange(days, 7, 30, "pendingWindowInDays"); err != nil {
		return nil, err
	}
	var out *ScheduleKeyDeletionOutput
	_, err := s.mutateCustomerKey(in.KeyId, func(k *key) error {
		if k.State == statePendingDeletion {
			return s.checkUsable(k)
		}
		k.State, k.DeletionDate = statePendingDeletion, s.now().Add(time.Duration(days)*24*time.Hour)
		out = &ScheduleKeyDeletionOutput{KeyId: s.keyARN(k.ID), DeletionDate: EpochTime(k.DeletionDate), KeyState: k.State, PendingWindowInDays: days}
		return nil
	})
	return out, err
}

func (s *Service) CancelKeyDeletion(in *KeyIDInput) (*KeyIDOutput, error) {
	var out *KeyIDOutput
	_, err := s.mutateCustomerKey(in.KeyId, func(k *key) error {
		if k.State != statePendingDeletion {
			return newError("KMSInvalidStateException", "%s is not pending deletion.", s.keyARN(k.ID))
		}
		k.State, k.DeletionDate = stateDisabled, time.Time{}
		out = &KeyIDOutput{s.keyARN(k.ID)}
		return nil
	})
	return out, err
}

func (s *Service) mutateAlias(in *AliasInput, op string) (*struct{}, error) {
	if !aliasNamePattern.MatchString(in.AliasName) || len(in.AliasName) > 256 {
		return nil, newError("InvalidAliasNameException", "Alias must start with the prefix \"alias/\". Please see https://docs.aws.amazon.com/kms/latest/developerguide/kms-alias.html")
	}
	if strings.HasPrefix(in.AliasName, managedAliasPrefix) {
		return nil, newError("NotAuthorizedException", "Cannot create alias with prefix 'alias/aws/'")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.aliases[in.AliasName]
	if op == "create" && a != nil {
		return nil, newError("AlreadyExistsException", "An alias with the name %s already exists", s.aliasARN(in.AliasName))
	}
	if op != "create" && a == nil {
		return nil, notFound("Alias %s is not found.", s.aliasARN(in.AliasName))
	}
	if op == "delete" {
		delete(s.aliases, in.AliasName)
	} else {
		if strings.Contains(in.TargetKeyId, "alias/") {
			return nil, validation("Aliases must refer to keys. Not aliases")
		}
		k, err := s.resolveKeyLocked(in.TargetKeyId, true)
		if err != nil {
			return nil, err
		}
		if k.Manager == managerAWS {
			return nil, newError("NotAuthorizedException", "Cannot point an alias at an AWS managed key")
		}
		now := s.now()
		if op == "create" {
			s.aliases[in.AliasName] = &alias{in.AliasName, k.ID, now, now}
		} else {
			a.TargetID, a.Updated = k.ID, now
		}
	}
	s.dirty.Store(true)
	return &struct{}{}, nil
}

func (s *Service) CreateAlias(in *AliasInput) (*struct{}, error) { return s.mutateAlias(in, "create") }
func (s *Service) UpdateAlias(in *AliasInput) (*struct{}, error) { return s.mutateAlias(in, "update") }
func (s *Service) DeleteAlias(in *AliasInput) (*struct{}, error) { return s.mutateAlias(in, "delete") }

func (s *Service) ListAliases(in *ListAliasesInput) (*ListAliasesOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	targetID := ""
	if in.KeyId != "" {
		k, err := s.resolveKeyLocked(in.KeyId, true)
		if err != nil {
			return nil, err
		}
		targetID = k.ID
	}
	out := &ListAliasesOutput{Aliases: []AliasListEntry{}}
	for _, name := range slices.Sorted(maps.Keys(s.aliases)) {
		if a := s.aliases[name]; a != nil {
			if k := s.keys[a.TargetID]; k != nil && !s.expiredLocked(k) && (targetID == "" || a.TargetID == targetID) {
				out.Aliases = append(out.Aliases, AliasListEntry{
					AliasName: a.Name, AliasArn: s.aliasARN(a.Name), TargetKeyId: a.TargetID,
					CreationDate: EpochTime(a.Created), LastUpdatedDate: EpochTime(a.Updated),
				})
			}
		}
	}
	return out, nil
}

func (s *Service) TagResource(in *TagResourceInput) (*struct{}, error) {
	return s.mutateCustomerKey(in.KeyId, func(k *key) error {
		for _, t := range in.Tags {
			if i := slices.IndexFunc(k.Tags, func(e Tag) bool { return e.TagKey == t.TagKey }); i >= 0 {
				k.Tags[i].TagValue = t.TagValue
			} else {
				k.Tags = append(k.Tags, t)
			}
		}
		return nil
	})
}
func (s *Service) UntagResource(in *UntagResourceInput) (*struct{}, error) {
	return s.mutateCustomerKey(in.KeyId, func(k *key) error {
		k.Tags = slices.DeleteFunc(k.Tags, func(t Tag) bool { return slices.Contains(in.TagKeys, t.TagKey) })
		return nil
	})
}
func (s *Service) ListResourceTags(in *ListResourceTagsInput) (*ListResourceTagsOutput, error) {
	return withKey(s, in.KeyId, func(k *key) *ListResourceTagsOutput {
		if tags := slices.Clone(k.Tags); tags != nil {
			return &ListResourceTagsOutput{Tags: tags}
		}
		return &ListResourceTagsOutput{Tags: []Tag{}}
	})
}
func (s *Service) GetKeyPolicy(in *KeyPolicyInput) (*GetKeyPolicyOutput, error) {
	if in.PolicyName != "" && in.PolicyName != "default" {
		return nil, notFound("Policy %s does not exist", in.PolicyName)
	}
	return withKey(s, in.KeyId, func(k *key) *GetKeyPolicyOutput { return &GetKeyPolicyOutput{k.Policy, "default"} })
}
func (s *Service) PutKeyPolicy(in *KeyPolicyInput) (*struct{}, error) {
	if in.PolicyName != "" && in.PolicyName != "default" {
		return nil, notFound("Policy %s does not exist", in.PolicyName)
	}
	if strings.TrimSpace(in.Policy) == "" {
		return nil, newError("MalformedPolicyDocumentException", "The new key policy will not allow you to update the key policy in the future.")
	}
	return s.mutateCustomerKey(in.KeyId, func(k *key) error { k.Policy = in.Policy; return nil })
}
func (s *Service) ListKeyPolicies(in *KeyIDInput) (*ListKeyPoliciesOutput, error) {
	return withKey(s, in.KeyId, func(*key) *ListKeyPoliciesOutput { return &ListKeyPoliciesOutput{PolicyNames: []string{"default"}} })
}
func (s *Service) GetKeyRotationStatus(in *KeyIDInput) (*GetKeyRotationStatusOutput, error) {
	return withKey(s, in.KeyId, func(k *key) *GetKeyRotationStatusOutput {
		out := &GetKeyRotationStatusOutput{KeyId: s.keyARN(k.ID), KeyRotationEnabled: k.RotationEnabled}
		if k.RotationEnabled {
			out.RotationPeriodInDays = k.RotationPeriod
		}
		return out
	})
}
func (s *Service) EnableKeyRotation(in *KeyRotationInput) (*struct{}, error) {
	days := cmp.Or(in.RotationPeriodInDays, 365)
	if err := checkRange(days, 90, 2560, "rotationPeriodInDays"); err != nil {
		return nil, err
	}
	return s.mutateCustomerKey(in.KeyId, func(k *key) error { k.RotationEnabled, k.RotationPeriod = true, days; return nil })
}
func (s *Service) DisableKeyRotation(in *KeyRotationInput) (*struct{}, error) {
	return s.mutateCustomerKey(in.KeyId, func(k *key) error { k.RotationEnabled, k.RotationPeriod = false, 0; return nil })
}

// --- Crypto & ESDK ---

func SerializeEncryptionContext(ctx map[string]string) []byte {
	if len(ctx) == 0 {
		return nil
	}
	var b bytes.Buffer
	keys := slices.Sorted(maps.Keys(ctx))
	b.Write(binary.BigEndian.AppendUint16(nil, uint16(len(keys))))
	for _, k := range keys {
		writeBytes16(&b, []byte(k))
		writeBytes16(&b, []byte(ctx[k]))
	}
	return b.Bytes()
}

func writeBytes16(b *bytes.Buffer, v []byte) {
	b.Write(binary.BigEndian.AppendUint16(nil, uint16(len(v))))
	b.Write(v)
}

func newGCM(material []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(material)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func mustGCM(material []byte) cipher.AEAD {
	gcm, err := newGCM(material)
	if err != nil {
		panic(err)
	}
	return gcm
}

func (s *Service) seal(k *key, plaintext []byte, ctx map[string]string) []byte {
	blob := make([]byte, blobHeader, blobHeader+len(plaintext)+tagLen)
	blob[0] = blobVersion
	copy(blob[1:], k.ID)
	nonce := blob[1+keyIDLen : blobHeader]
	_, _ = rand.Read(nonce)
	return mustGCM(k.material).Seal(blob, nonce, plaintext, blobAAD(k.ID, ctx))
}

func (s *Service) sealWithKey(keyID, op string, plaintext []byte, ctx map[string]string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := s.usableLocked(keyID)
	if err != nil {
		s.recordLocked(k, op, err)
		return "", nil, err
	}
	blob := s.seal(k, plaintext, ctx)
	s.recordLocked(k, op, nil)
	return s.keyARN(k.ID), blob, nil
}

func (s *Service) openLocked(blob []byte, keyID string, ctx map[string]string) (*key, []byte, error) {
	if len(blob) < blobHeader+tagLen || blob[0] != blobVersion {
		return nil, nil, errInvalidCiphertext
	}
	k := s.keys[string(blob[1:1+keyIDLen])]
	if k == nil || s.expiredLocked(k) {
		return nil, nil, errInvalidCiphertext
	}
	if keyID != "" {
		named, err := s.resolveKeyLocked(keyID, true)
		if err != nil {
			return nil, nil, err
		}
		if named.ID != k.ID {
			return k, nil, errIncorrectKey
		}
	}
	if err := s.checkUsable(k); err != nil {
		return k, nil, err
	}
	plaintext, err := mustGCM(k.material).Open(nil, blob[1+keyIDLen:blobHeader], blob[blobHeader:], blobAAD(k.ID, ctx))
	if err != nil {
		return k, nil, errInvalidCiphertext
	}
	return k, plaintext, nil
}

func checkAlgorithm(alg string) error {
	if alg != "" && alg != symmetricDefault {
		return newError("InvalidKeyUsageException", "Algorithm %s is incompatible with a SYMMETRIC_DEFAULT key.", alg)
	}
	return nil
}

func (s *Service) Encrypt(in *EncryptInput) (*EncryptOutput, error) {
	if err := checkAlgorithm(in.EncryptionAlgorithm); err != nil {
		return nil, err
	}
	if len(in.Plaintext) == 0 || len(in.Plaintext) > maxPlaintext {
		return nil, validation("1 validation error detected: Value at 'plaintext' failed to satisfy constraint: Member must have length between 1 and %d", maxPlaintext)
	}
	arn, blob, err := s.sealWithKey(in.KeyId, "encrypt", in.Plaintext, in.EncryptionContext)
	if err != nil {
		return nil, err
	}
	return &EncryptOutput{blob, arn, symmetricDefault}, nil
}

func (s *Service) Decrypt(in *DecryptInput) (*DecryptOutput, error) {
	if err := checkAlgorithm(in.EncryptionAlgorithm); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k, plaintext, err := s.openLocked(in.CiphertextBlob, in.KeyId, in.EncryptionContext)
	s.recordLocked(k, "decrypt", err)
	if err != nil {
		return nil, err
	}
	return &DecryptOutput{s.keyARN(k.ID), symmetricDefault, plaintext}, nil
}

func (s *Service) ReEncrypt(in *ReEncryptInput) (*ReEncryptOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, plaintext, err := s.openLocked(in.CiphertextBlob, in.SourceKeyId, in.SourceEncryptionContext)
	if err != nil {
		s.recordLocked(src, "reEncrypt", err)
		return nil, err
	}
	dst, err := s.usableLocked(in.DestinationKeyId)
	if err != nil {
		s.recordLocked(dst, "reEncrypt", err)
		return nil, err
	}
	blob := s.seal(dst, plaintext, in.DestinationEncryptionContext)
	s.recordLocked(src, "reEncrypt", nil)
	if src != dst {
		s.recordLocked(dst, "reEncrypt", nil)
	}
	return &ReEncryptOutput{blob, s.keyARN(src.ID), s.keyARN(dst.ID), symmetricDefault, symmetricDefault}, nil
}

func (s *Service) GenerateDataKey(in *GenerateDataKeyInput) (*GenerateDataKeyOutput, error) {
	var size int
	switch {
	case in.KeySpec != "" && in.NumberOfBytes != 0, in.KeySpec == "" && in.NumberOfBytes == 0:
		return nil, validation("Please specify either number of bytes or key spec.")
	case in.KeySpec == "AES_256":
		size = 32
	case in.KeySpec == "AES_128":
		size = 16
	case in.KeySpec != "":
		return nil, validation("1 validation error detected: Value '%s' at 'keySpec' failed to satisfy constraint: Member must satisfy enum value set: [AES_256, AES_128]", in.KeySpec)
	default:
		if err := checkRange(in.NumberOfBytes, 1, 1024, "numberOfBytes"); err != nil {
			return nil, err
		}
		size = in.NumberOfBytes
	}
	plaintext := randBytes(size)
	arn, blob, err := s.sealWithKey(in.KeyId, "dataKey", plaintext, in.EncryptionContext)
	if err != nil {
		return nil, err
	}
	return &GenerateDataKeyOutput{blob, plaintext, arn}, nil
}

func (s *Service) GenerateDataKeyWithoutPlaintext(in *GenerateDataKeyInput) (*GenerateDataKeyOutput, error) {
	out, err := s.GenerateDataKey(in)
	if err == nil {
		out.Plaintext = nil
	}
	return out, err
}

func (s *Service) GenerateRandom(in *GenerateRandomInput) (*GenerateRandomOutput, error) {
	if err := checkRange(in.NumberOfBytes, 1, 1024, "numberOfBytes"); err != nil {
		return nil, err
	}
	return &GenerateRandomOutput{randBytes(in.NumberOfBytes)}, nil
}

func (s *Service) EncryptMessage(keyID string, plaintext []byte, ctx map[string]string) ([]byte, error) {
	dataKey, messageID := randBytes(32), randBytes(16)
	keyARN, edk, err := s.sealWithKey(keyID, "dataKey", dataKey, ctx)
	if err != nil {
		return nil, err
	}
	var header bytes.Buffer
	suiteBytes := binary.BigEndian.AppendUint16(nil, esdkSuiteID)
	header.Write([]byte{esdkVersion, esdkTypeAEAD})
	header.Write(suiteBytes)
	header.Write(messageID)
	writeBytes16(&header, SerializeEncryptionContext(ctx))
	header.Write(binary.BigEndian.AppendUint16(nil, 1))
	for _, f := range [][]byte{[]byte(esdkProviderID), []byte(keyARN), edk} {
		writeBytes16(&header, f)
	}
	header.Write([]byte{esdkContentType, 0, 0, 0, 0, nonceLen})
	header.Write(binary.BigEndian.AppendUint32(nil, esdkFrameLength))

	derived, err := hkdf.Key(sha256.New, dataKey, make([]byte, sha256.Size), string(append(suiteBytes, messageID...)), 32)
	if err != nil {
		return nil, err
	}
	gcm, zeroIV := mustGCM(derived), make([]byte, nonceLen)
	msg := bytes.NewBuffer(header.Bytes())
	msg.Write(zeroIV)
	msg.Write(gcm.Seal(nil, zeroIV, nil, header.Bytes()))
	writeFrame := func(seq uint32, chunk []byte, final bool) {
		iv, content := frameIV(seq), frameAAD
		if final {
			content = finalFrameAAD
			msg.Write(binary.BigEndian.AppendUint32(nil, finalFrameEnd))
		}
		msg.Write(binary.BigEndian.AppendUint32(nil, seq))
		msg.Write(iv)
		if final {
			msg.Write(binary.BigEndian.AppendUint32(nil, uint32(len(chunk))))
		}
		msg.Write(gcm.Seal(nil, iv, chunk, bodyAAD(messageID, content, seq, len(chunk))))
	}
	seq, rest := uint32(1), plaintext
	for len(rest) > esdkFrameLength {
		writeFrame(seq, rest[:esdkFrameLength], false)
		rest, seq = rest[esdkFrameLength:], seq+1
	}
	writeFrame(seq, rest, true)
	return msg.Bytes(), nil
}

// --- Admin / dashboard ---

func (s *Service) recordLocked(k *key, op string, err error) {
	if k == nil {
		return
	}
	u := s.usage[k.ID]
	if u == nil {
		u = &keyUsage{}
		s.usage[k.ID] = u
	}
	now := s.now()
	if err != nil {
		u.Failures++
		code := err.Error()
		var ke *Error
		if errors.As(err, &ke) {
			code = ke.Code
		}
		u.LastError, u.LastErrorAt = code, &now
		return
	}
	switch op {
	case "encrypt":
		u.Encrypt++
	case "decrypt":
		u.Decrypt++
	case "dataKey":
		u.DataKeys++
	case "reEncrypt":
		u.ReEncrypt++
	}
	u.LastUsed = &now
}

func (s *Service) LookupKeyID(ref string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k, err := s.resolveKeyLocked(ref, false); err == nil {
		return k.ID, true
	}
	return "", false
}

func (s *Service) KeySummaries() []KeySummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	aliases := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(s.aliases)) {
		a := s.aliases[name]
		aliases[a.TargetID] = append(aliases[a.TargetID], name)
	}
	out := make([]KeySummary, 0, len(s.keys))
	for _, id := range slices.Sorted(maps.Keys(s.keys)) {
		k := s.keys[id]
		if s.isExpired(k) {
			continue
		}
		al := slices.Clone(aliases[k.ID])
		if al == nil {
			al = []string{}
		}
		sum := KeySummary{
			ID: k.ID, Arn: s.keyARN(k.ID), Description: k.Description, State: k.State, Manager: k.Manager,
			Created: k.Created, Aliases: al, RotationEnabled: k.RotationEnabled,
			RotationPeriodDays: k.RotationPeriod, TagCount: len(k.Tags), Policy: k.Policy,
		}
		if k.State == statePendingDeletion {
			d := k.DeletionDate
			sum.DeletionDate = &d
		}
		if len(k.Tags) > 0 {
			sum.Tags = make(map[string]string, len(k.Tags))
			for _, t := range k.Tags {
				sum.Tags[t.TagKey] = t.TagValue
			}
		}
		if u := s.usage[k.ID]; u != nil {
			sum.Usage = *u
		}
		out = append(out, sum)
	}
	display := func(k KeySummary) string {
		if len(k.Aliases) > 0 {
			return k.Aliases[0]
		}
		return "~" + k.ID
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Manager == managerCustomer) != (out[j].Manager == managerCustomer) {
			return out[i].Manager == managerCustomer
		}
		return display(out[i]) < display(out[j])
	})
	return out
}
