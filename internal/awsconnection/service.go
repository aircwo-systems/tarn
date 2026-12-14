// Package awsconnection owns real AWS credentials separately from emulated resources.
package awsconnection

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/secrets"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/processcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/logging"
	"github.com/google/uuid"
)

var (
	ErrNotFound      = errors.New("AWS connection not found")
	ErrBusy          = errors.New("a connection operation is already in progress; try again shortly")
	ErrName          = errors.New("a connection with this name already exists")
	ErrStorage       = errors.New("could not save the AWS connection store")
	errInvalidStore  = errors.New("invalid")
	commercialRegion = regexp.MustCompile(`^(af|ap|ca|eu|il|me|mx|sa|us)-(central|east|west|north|south|northeast|northwest|southeast|southwest)-[1-9][0-9]*$`)
	discardLogger    = logging.NewStandardLogger(io.Discard)
)

type (
	Identity struct {
		AccountID string `json:"accountId"`
		ARN       string `json:"arn"`
	}
	Credentials struct {
		Kind            string `json:"kind"`
		Profile         string `json:"profile,omitempty"`
		AccessKeyID     string `json:"accessKeyId,omitempty"`
		SecretAccessKey string `json:"secretAccessKey,omitempty"`
		SessionToken    string `json:"sessionToken,omitempty"`
	}
	Validator       func(context.Context, string, Credentials) (Identity, error)
	ValidationError struct {
		Status  string `json:"status"`
		Message string `json:"error"`
	}
	IdentityChangedError struct {
		Identity Identity `json:"identity"`
	}
	Metadata struct {
		ID              string    `json:"id"`
		Name            string    `json:"name"`
		Region          string    `json:"region"`
		Kind            string    `json:"kind"`
		Profile         string    `json:"profile,omitempty"`
		AccessKeySuffix string    `json:"accessKeySuffix"`
		Identity        Identity  `json:"identity"`
		CreatedAt       time.Time `json:"createdAt"`
		UpdatedAt       time.Time `json:"updatedAt"`
		LastVerifiedAt  time.Time `json:"lastVerifiedAt"`
		LastTestedAt    time.Time `json:"lastTestedAt"`
		Status          string    `json:"status"`
		Message         string    `json:"message,omitempty"`
	}
	Input struct {
		Name             string       `json:"name"`
		Region           string       `json:"region"`
		Credentials      *Credentials `json:"credentials,omitempty"`
		AcceptedIdentity *Identity    `json:"acceptedIdentity,omitempty"`
	}
	record struct {
		Metadata    Metadata `json:"metadata"`
		Credentials string   `json:"credentials,omitempty"`
	}
	snapshot struct {
		Version int               `json:"version"`
		Records map[string]record `json:"records"`
	}
	Service struct {
		mu       sync.Mutex
		path     string
		vault    *secrets.Vault
		validate Validator
		records  map[string]record
		busy     map[string]bool
		slots    chan struct{}
		write    func([]byte) error
	}
)

func (e *ValidationError) Error() string { return e.Message }
func (*IdentityChangedError) Error() string {
	return "The AWS identity has changed. Confirm the new account and identity before replacing credentials."
}
func StorePath(dataDir string) string {
	return filepath.Join(dataDir, "aws-connections", "connections.json")
}
func (s *Service) ManualCredentialsAvailable() bool { return s.vault != nil }
func validProfileName(name string) bool {
	return len(name) > 0 && len(name) <= 128 && strings.TrimSpace(name) == name && !strings.ContainsAny(name, "\r\n\x00")
}

func readSnapshot(path string) (snapshot, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot{}, false, nil
	}
	if err != nil {
		return snapshot{}, true, err
	}
	var disk snapshot
	if json.Unmarshal(data, &disk) != nil || disk.Version != 1 || disk.Records == nil {
		return snapshot{}, true, errInvalidStore
	}
	return disk, true, nil
}

func Open(dataDir string, vault *secrets.Vault, validator Validator) (*Service, error) {
	if validator == nil {
		validator = ValidateSTS
	}
	s := &Service{
		path: StorePath(dataDir), vault: vault, validate: validator,
		records: map[string]record{}, busy: map[string]bool{}, slots: make(chan struct{}, 4),
	}
	s.write = s.atomicWrite
	disk, exists, err := readSnapshot(s.path)
	switch {
	case errors.Is(err, errInvalidStore):
		return nil, errors.New("cannot read the AWS connection store. Restore a valid backup; the file has been preserved")
	case err != nil:
		return nil, errors.New("cannot read the AWS connection store. Check its file permissions")
	case !exists:
		return s, nil
	}
	names := map[string]bool{}
	for id, r := range disk.Records {
		c, err := s.source(r)
		if err != nil {
			return nil, err
		}
		lower := strings.ToLower(r.Metadata.Name)
		if id == "" || id != r.Metadata.ID || validateInput(Input{Name: r.Metadata.Name, Region: r.Metadata.Region, Credentials: &c}, true) != nil || names[lower] {
			return nil, errors.New("the AWS connection store is invalid; the file has been preserved")
		}
		names[lower] = true
		r.Metadata.Status, r.Metadata.Message = "untested", "Not tested this session."
		disk.Records[id] = r
	}
	s.records = disk.Records
	return s, nil
}

func RequiresVault(dataDir string) (bool, error) {
	disk, exists, err := readSnapshot(StorePath(dataDir))
	if errors.Is(err, errInvalidStore) {
		return true, errors.New("cannot read the AWS connection store")
	}
	if err != nil || !exists {
		return err != nil, err
	}
	for _, r := range disk.Records {
		if r.Metadata.Kind != "profile" || r.Credentials != "" {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) List() []Metadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Metadata, 0, len(s.records))
	for _, r := range s.records {
		out = append(out, r.Metadata)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func validateInput(in Input, requireCredentials bool) error {
	ws := func(s string) bool { return strings.ContainsAny(s, " \t\r\n") }
	c := in.Credentials
	switch {
	case in.Name != strings.TrimSpace(in.Name) || len(in.Name) < 1 || len(in.Name) > 80:
		return errors.New("enter a connection name between 1 and 80 characters, without surrounding spaces")
	case !commercialRegion.MatchString(in.Region):
		return errors.New("enter a commercial AWS region, such as us-east-1 or eu-west-2")
	case c == nil && requireCredentials:
		return errors.New("AWS credentials are required")
	case c == nil:
		return nil
	case c.Kind == "profile":
		if !validProfileName(c.Profile) || c.AccessKeyID != "" || c.SecretAccessKey != "" || c.SessionToken != "" {
			return errors.New("enter an AWS profile name without including manual credentials")
		}
		return nil
	case c.Profile != "":
		return errors.New("manual credentials must not include an AWS profile")
	case len(c.AccessKeyID) < 16 || len(c.AccessKeyID) > 128 || ws(c.AccessKeyID) || len(c.SecretAccessKey) < 1 || len(c.SecretAccessKey) > 4096 || ws(c.SecretAccessKey):
		return errors.New("enter a valid access key ID and secret access key")
	case len(c.SessionToken) > 16384 || ws(c.SessionToken):
		return errors.New("enter a valid session token")
	case (c.Kind == "long-lived" && c.SessionToken == "") || (c.Kind == "temporary" && c.SessionToken != ""):
		return nil
	default:
		return errors.New("temporary credentials require a session token; long-lived credentials must omit it")
	}
}

func (s *Service) check(ctx context.Context, region string, c Credentials) (Identity, error) {
	if c.Kind != "profile" && s.vault == nil {
		return Identity{}, errors.New("manual AWS credentials require Vault encryption; use an AWS profile or enable a vault key")
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return Identity{}, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	identity, err := s.validate(ctx, region, c)
	if err != nil {
		var safe *ValidationError
		if errors.As(err, &safe) {
			return Identity{}, safe
		}
		return Identity{}, classifyValidationError(err)
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, classifyValidationError(err)
	}
	return identity, nil
}

func applyVerified(m *Metadata, c Credentials, identity Identity, now time.Time) {
	sfx := ""
	if len(c.AccessKeyID) > 4 {
		sfx = c.AccessKeyID[len(c.AccessKeyID)-4:]
	}
	m.Identity, m.Kind, m.Profile, m.AccessKeySuffix = identity, c.Kind, c.Profile, sfx
	m.LastVerifiedAt, m.LastTestedAt, m.Status, m.Message = now, now, "verified", ""
}

func (s *Service) Create(ctx context.Context, in Input) (Metadata, error) {
	if err := validateInput(in, true); err != nil {
		return Metadata{}, err
	}
	identity, err := s.check(ctx, in.Region, *in.Credentials)
	if err != nil {
		return Metadata{}, err
	}
	sealed, err := s.seal(*in.Credentials)
	if err != nil {
		return Metadata{}, err
	}
	now := time.Now().UTC()
	m := Metadata{ID: uuid.NewString(), Name: in.Name, Region: in.Region, CreatedAt: now, UpdatedAt: now}
	applyVerified(&m, *in.Credentials, identity, now)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.unique(in.Name, ""); err != nil {
		return Metadata{}, err
	}
	return m, s.commit(m.ID, record{m, sealed}, false)
}

func (s *Service) withBusy(id string, fn func(record) (record, error)) (Metadata, error) {
	s.mu.Lock()
	r, ok := s.records[id]
	if !ok || s.busy[id] {
		s.mu.Unlock()
		if !ok {
			return Metadata{}, ErrNotFound
		}
		return Metadata{}, ErrBusy
	}
	s.busy[id] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.busy, id); s.mu.Unlock() }()
	next, err := fn(r)
	if err != nil {
		return Metadata{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if next.Metadata.Name != r.Metadata.Name {
		if err := s.unique(next.Metadata.Name, id); err != nil {
			return Metadata{}, err
		}
	}
	return next.Metadata, s.commit(id, next, false)
}

func (s *Service) Update(ctx context.Context, id string, in Input) (Metadata, error) {
	if err := validateInput(in, false); err != nil {
		return Metadata{}, err
	}
	return s.withBusy(id, func(r record) (record, error) {
		if in.Credentials != nil || in.Region != r.Metadata.Region {
			var (
				c   Credentials
				err error
			)
			if in.Credentials != nil {
				c = *in.Credentials
			} else if c, err = s.source(r); err != nil {
				return r, err
			}
			identity, err := s.check(ctx, in.Region, c)
			if err != nil {
				return r, err
			}
			if identity != r.Metadata.Identity && (in.AcceptedIdentity == nil || *in.AcceptedIdentity != identity) {
				return r, &IdentityChangedError{identity}
			}
			if r.Credentials, err = s.seal(c); err != nil {
				return r, err
			}
			applyVerified(&r.Metadata, c, identity, time.Now().UTC())
		}
		r.Metadata.Name, r.Metadata.Region, r.Metadata.UpdatedAt = in.Name, in.Region, time.Now().UTC()
		return r, nil
	})
}

func (s *Service) Test(ctx context.Context, id string) (Metadata, error) {
	return s.withBusy(id, func(r record) (record, error) {
		c, err := s.source(r)
		if err != nil {
			return r, err
		}
		identity, err := s.check(ctx, r.Metadata.Region, c)
		if errors.Is(err, ErrBusy) {
			return r, err
		}
		r.Metadata.LastTestedAt, r.Metadata.Status, r.Metadata.Message = time.Now().UTC(), "verified", ""
		if err != nil {
			var ve *ValidationError
			if !errors.As(err, &ve) {
				return r, err
			}
			r.Metadata.Status, r.Metadata.Message = ve.Status, ve.Message
		} else if identity != r.Metadata.Identity && (r.Metadata.Kind != "profile" || !sameAssumedRole(identity, r.Metadata.Identity)) {
			r.Metadata.Status, r.Metadata.Message = "rejected", "The identity has changed. Replace credentials to confirm the new identity."
		} else {
			r.Metadata.Identity, r.Metadata.LastVerifiedAt = identity, r.Metadata.LastTestedAt
		}
		return r, nil
	})
}

func sameAssumedRole(a, b Identity) bool {
	role := func(id Identity) string {
		if res, ok := strings.CutPrefix(id.ARN, "arn:aws:sts::"+id.AccountID+":assumed-role/"); ok {
			if i := strings.LastIndex(res, "/"); i > 0 && i < len(res)-1 {
				return res[:i]
			}
		}
		return ""
	}
	name := role(a)
	return a.AccountID == b.AccountID && name != "" && name == role(b)
}

func (s *Service) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.records[id]; !ok {
		return ErrNotFound
	}
	if s.busy[id] {
		return ErrBusy
	}
	return s.commit(id, record{}, true)
}

func (s *Service) unique(name, except string) error {
	for id, r := range s.records {
		if id != except && strings.EqualFold(r.Metadata.Name, name) {
			return ErrName
		}
	}
	return nil
}

func (s *Service) seal(c Credentials) (string, error) {
	if c.Kind == "profile" {
		return "", nil
	}
	if s.vault == nil {
		return "", errors.New("manual AWS credentials require Vault encryption")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return s.vault.SealBytes(data)
}

func (s *Service) source(r record) (Credentials, error) {
	if r.Metadata.Kind == "profile" {
		if r.Credentials != "" {
			return Credentials{}, errors.New("invalid profile record; the store has been preserved")
		}
		return Credentials{Kind: "profile", Profile: r.Metadata.Profile}, nil
	}
	var c Credentials
	if s.vault == nil {
		return c, errors.New("manual AWS connections exist; restore or enable their original Vault key; the store has been preserved")
	}
	if plain, err := s.vault.Unseal(r.Credentials); err != nil || json.Unmarshal([]byte(plain), &c) != nil {
		return c, errors.New("cannot decrypt saved credentials. Restore the original Vault key")
	}
	return c, nil
}

func (s *Service) commit(id string, r record, remove bool) error {
	next := maps.Clone(s.records)
	if remove {
		delete(next, id)
	} else {
		next[id] = r
	}
	data, err := json.Marshal(snapshot{Version: 1, Records: next})
	if err != nil {
		return errors.New("could not encode the AWS connection store")
	}
	if err := s.write(data); err != nil {
		return fmt.Errorf("%w; check available disk space and file permissions", ErrStorage)
	}
	s.records = next
	return nil
}

func (s *Service) atomicWrite(data []byte) error {
	dir := filepath.Dir(s.path)
	if err := errors.Join(os.MkdirAll(dir, 0700), os.Chmod(dir, 0700)); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".connections-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	defer f.Close()
	for _, fn := range []func() error{
		func() error { _, err := f.Write(data); return err }, f.Sync, f.Close, func() error { return os.Rename(tmp, s.path) },
	} {
		if err := fn(); err != nil {
			return err
		}
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open store directory: %w", err)
	}
	defer d.Close()
	return d.Sync()
}

func profileFiles() ([]string, []string) {
	home, _ := os.UserHomeDir()
	return []string{cmp.Or(os.Getenv("AWS_CONFIG_FILE"), filepath.Join(home, ".aws", "config"))},
		[]string{cmp.Or(os.Getenv("AWS_SHARED_CREDENTIALS_FILE"), filepath.Join(home, ".aws", "credentials"))}
}

func ProfileNames() ([]string, error) {
	configs, creds := profileFiles()
	names := map[string]bool{}
	for i, path := range append(configs, creds...) {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, errors.New("cannot read AWS profile names; check AWS configuration file permissions")
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			body, ok := strings.CutPrefix(strings.TrimSpace(line), "[")
			name, _, ok2 := strings.Cut(body, "]")
			if !ok || !ok2 {
				continue
			}
			name = strings.TrimSpace(name)
			if i < len(configs) {
				if name != "default" && !strings.HasPrefix(name, "profile ") {
					continue
				}
				name = strings.TrimSpace(strings.TrimPrefix(name, "profile "))
			}
			if validProfileName(name) {
				names[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

func ValidateSTS(ctx context.Context, region string, c Credentials) (Identity, error) {
	return validateSTS(ctx, region, c, &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
}

func validateSTS(ctx context.Context, region string, c Credentials, httpClient aws.HTTPClient) (Identity, error) {
	callSTS := func(provider aws.CredentialsProvider) (Identity, error) {
		out, err := sts.New(sts.Options{
			Region: region, Credentials: provider, HTTPClient: httpClient, RetryMaxAttempts: 2, Logger: discardLogger,
		}).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			return Identity{}, classifyValidationError(err)
		}
		id := Identity{AccountID: aws.ToString(out.Account), ARN: aws.ToString(out.Arn)}
		if len(id.AccountID) != 12 || !strings.HasPrefix(id.ARN, "arn:aws:") {
			return Identity{}, &ValidationError{"unavailable", "AWS returned an unsupported identity."}
		}
		return id, nil
	}
	if c.Kind != "profile" {
		return callSTS(aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)))
	}
	cfg, isSSO, err := loadProfileConfig(ctx, region, c.Profile, httpClient)
	if err != nil {
		return Identity{}, err
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return Identity{}, profileValidationError(err, c.Profile, isSSO)
	}
	id, err := callSTS(cfg.Credentials)
	if err != nil {
		return Identity{}, profileValidationError(err, c.Profile, isSSO)
	}
	return id, nil
}

func loadProfileConfig(ctx context.Context, region, name string, client aws.HTTPClient) (aws.Config, bool, error) {
	cfgFiles, credFiles := profileFiles()
	shared, err := awsconfig.LoadSharedConfigProfile(ctx, name, func(o *awsconfig.LoadSharedConfigOptions) {
		o.ConfigFiles, o.CredentialsFiles = cfgFiles, credFiles
	})
	if err != nil || shared.Source != nil || shared.RoleARN != "" || shared.CredentialSource != "" {
		return aws.Config{}, false, &ValidationError{"unavailable", "Cannot load this AWS profile. Check its name and credential configuration on the Tarn server. Assume-role profiles are not supported yet."}
	}
	var provider aws.CredentialsProvider
	usesSSO := shared.SSOSession != nil || shared.SSOStartURL != ""
	switch {
	case shared.Credentials.HasKeys():
		usesSSO = false
		provider = credentials.NewStaticCredentialsProvider(shared.Credentials.AccessKeyID, shared.Credentials.SecretAccessKey, shared.Credentials.SessionToken)
	case usesSSO:
		ssoRegion, startURL := shared.SSORegion, shared.SSOStartURL
		if shared.SSOSession != nil {
			ssoRegion, startURL = shared.SSOSession.SSORegion, shared.SSOSession.SSOStartURL
		}
		if ssoRegion == "" || startURL == "" || shared.SSOAccountID == "" || shared.SSORoleName == "" {
			return aws.Config{}, true, &ValidationError{"unavailable", "The AWS SSO profile is incomplete. Configure its session, account and role with the AWS CLI."}
		}
		var opts []func(*ssocreds.Options)
		if shared.SSOSession != nil {
			path, err := ssocreds.StandardCachedTokenFilepath(shared.SSOSession.Name)
			if err != nil {
				return aws.Config{}, true, &ValidationError{"unavailable", "Cannot locate the AWS SSO session cache on the Tarn server."}
			}
			tp := ssocreds.NewSSOTokenProvider(ssooidc.New(ssooidc.Options{Region: ssoRegion, HTTPClient: client, Logger: discardLogger}), path)
			opts = append(opts, func(o *ssocreds.Options) { o.SSOTokenProvider = tp })
		}
		provider = ssocreds.New(sso.New(sso.Options{Region: ssoRegion, HTTPClient: client, Logger: discardLogger}), shared.SSOAccountID, shared.SSORoleName, startURL, opts...)
	case shared.CredentialProcess != "":
		provider = processcreds.NewProvider(shared.CredentialProcess)
	default:
		return aws.Config{}, false, &ValidationError{"unavailable", "This AWS profile must configure SSO, access keys or credential_process. No ambient credentials were used."}
	}
	return aws.Config{Region: region, Credentials: aws.NewCredentialsCache(provider)}, usesSSO, nil
}

func profileValidationError(err error, profile string, isSSO bool) *ValidationError {
	var invalid *ssocreds.InvalidTokenError
	var apiErr smithy.APIError
	var safe *ValidationError
	login := errors.As(err, &invalid) || errors.Is(err, os.ErrNotExist) ||
		strings.Contains(err.Error(), "cached SSO token is expired, or not present, and cannot be refreshed") ||
		(errors.As(err, &apiErr) && slices.Contains([]string{"UnauthorizedException", "InvalidGrantException", "InvalidTokenException", "ExpiredToken", "ExpiredTokenException"}, apiErr.ErrorCode())) ||
		(errors.As(err, &safe) && safe.Status == "expired")
	if isSSO && login {
		return &ValidationError{"needs-login", "Sign in again with aws sso login --profile '" + strings.ReplaceAll(profile, "'", "'\\''") + "' in your terminal, then test this connection again."}
	}
	if safe != nil {
		return safe
	}
	return classifyValidationError(err)
}

func classifyValidationError(err error) *ValidationError {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "ExpiredToken", "ExpiredTokenException":
			return &ValidationError{"expired", "The AWS session has expired. Replace its credentials."}
		case "InvalidClientTokenId", "InvalidIdentityToken", "SignatureDoesNotMatch", "UnrecognizedClientException", "InvalidSignatureException":
			return &ValidationError{"rejected", "AWS rejected these credentials. Check the access key, secret key and session token."}
		}
	}
	return &ValidationError{"unavailable", "Could not verify the identity with AWS. Check your connection and try again."}
}
