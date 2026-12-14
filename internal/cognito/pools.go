package cognito

import (
	"cmp"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	defaultAuthFlows = []string{"ALLOW_REFRESH_TOKEN_AUTH", "ALLOW_USER_SRP_AUTH", "ALLOW_CUSTOM_AUTH"}
	standardStrAttrs = []string{
		"name", "given_name", "family_name", "middle_name", "nickname", "preferred_username",
		"profile", "picture", "website", "email",
	}
)

func standardAttributes() []SchemaAttributeType {
	str := func(name, minLen, maxLen string) SchemaAttributeType {
		return SchemaAttributeType{
			Name: name, AttributeDataType: "String", Mutable: true,
			StringAttributeConstraints: &StringAttributeConstraintsType{ptr(minLen), ptr(maxLen)},
		}
	}
	sub := str("sub", "1", "2048")
	sub.Mutable, sub.Required = false, true
	out := []SchemaAttributeType{sub}
	for _, n := range standardStrAttrs {
		out = append(out, str(n, "0", "2048"))
	}
	return append(out,
		SchemaAttributeType{Name: "email_verified", AttributeDataType: "Boolean", Mutable: true},
		str("gender", "0", "2048"), str("birthdate", "10", "10"), str("zoneinfo", "0", "2048"),
		str("locale", "0", "2048"), str("phone_number", "0", "2048"),
		SchemaAttributeType{Name: "phone_number_verified", AttributeDataType: "Boolean", Mutable: true},
		str("address", "0", "2048"),
		SchemaAttributeType{Name: "updated_at", AttributeDataType: "Number", Mutable: true, NumberAttributeConstraints: &NumberAttributeConstraintsType{MinValue: ptr("0")}},
	)
}

func schemaAttribute(in schemaAttributeInput) SchemaAttributeType {
	out := SchemaAttributeType{
		Name: in.Name, AttributeDataType: cmp.Or(in.AttributeDataType, "String"),
		Mutable: in.Mutable == nil || *in.Mutable, Required: in.Required != nil && *in.Required,
		DeveloperOnlyAttribute:     in.DeveloperOnlyAttribute != nil && *in.DeveloperOnlyAttribute,
		NumberAttributeConstraints: in.NumberAttributeConstraints, StringAttributeConstraints: in.StringAttributeConstraints,
	}
	name := strings.TrimPrefix(strings.TrimPrefix(in.Name, "dev:"), "custom:")
	if !slices.ContainsFunc(standardAttributes(), func(a SchemaAttributeType) bool { return a.Name == name }) {
		out.Name = "custom:" + name
		if out.DeveloperOnlyAttribute {
			out.Name = "dev:" + out.Name
		}
	}
	return out
}

func buildSchema(inputs []schemaAttributeInput) ([]SchemaAttributeType, error) {
	attrs := standardAttributes()
	for _, in := range inputs {
		if in.Name == "" {
			return nil, invalidParameter("Schema attribute name is required.")
		}
		a := schemaAttribute(in)
		if i := slices.IndexFunc(attrs, func(e SchemaAttributeType) bool { return e.Name == a.Name }); i >= 0 {
			if !strings.HasPrefix(a.Name, "custom:") && !strings.HasPrefix(a.Name, "dev:") {
				a.StringAttributeConstraints = cmp.Or(a.StringAttributeConstraints, attrs[i].StringAttributeConstraints)
				a.NumberAttributeConstraints = cmp.Or(a.NumberAttributeConstraints, attrs[i].NumberAttributeConstraints)
				a.AttributeDataType = attrs[i].AttributeDataType
			}
			attrs[i] = a
		} else {
			attrs = append(attrs, a)
		}
	}
	return attrs, nil
}

func applyPoolDefaults(st *UserPoolSettings) {
	st.Policies = cmp.Or(st.Policies, &UserPoolPolicyType{})
	st.Policies.PasswordPolicy = cmp.Or(st.Policies.PasswordPolicy, &PasswordPolicyType{RequireUppercase: true, RequireLowercase: true, RequireNumbers: true, RequireSymbols: true})
	pp := st.Policies.PasswordPolicy
	pp.MinimumLength = cmp.Or(pp.MinimumLength, ptr(int32(8)))
	pp.TemporaryPasswordValidityDays = cmp.Or(pp.TemporaryPasswordValidityDays, int32(7))
	st.Policies.SignInPolicy = cmp.Or(st.Policies.SignInPolicy, &SignInPolicyType{[]string{"PASSWORD"}})
	st.DeletionProtection = cmp.Or(st.DeletionProtection, "INACTIVE")
	st.MfaConfiguration = cmp.Or(st.MfaConfiguration, "OFF")
	st.AdminCreateUserConfig = cmp.Or(st.AdminCreateUserConfig, &AdminCreateUserConfigType{})
	st.UserPoolTier = cmp.Or(st.UserPoolTier, "ESSENTIALS")
	if len(st.EmailConfiguration) == 0 {
		st.EmailConfiguration = json.RawMessage(`{"EmailSendingAccount":"COGNITO_DEFAULT"}`)
	}
	st.VerificationMessageTemplate = cmp.Or(st.VerificationMessageTemplate, &VerificationMessageTemplateType{})
	t := st.VerificationMessageTemplate
	t.DefaultEmailOption = cmp.Or(t.DefaultEmailOption, "CONFIRM_WITH_CODE")
	mirror := func(a, b **string) { *a, *b = cmp.Or(*a, *b), cmp.Or(*a, *b) }
	mirror(&st.EmailVerificationMessage, &t.EmailMessage)
	mirror(&st.EmailVerificationSubject, &t.EmailSubject)
	mirror(&st.SmsVerificationMessage, &t.SmsMessage)
}

func (p *pool) caseSensitive() bool {
	return p.Config.UsernameConfiguration != nil && p.Config.UsernameConfiguration.CaseSensitive
}
func (p *pool) passwordPolicy() *PasswordPolicyType {
	if p.Config.Policies != nil && p.Config.Policies.PasswordPolicy != nil {
		return p.Config.Policies.PasswordPolicy
	}
	return &PasswordPolicyType{MinimumLength: ptr(int32(8)), TemporaryPasswordValidityDays: 7}
}
func (p *pool) lambdaConfig() (lc LambdaConfigType) {
	if len(p.Config.LambdaConfig) > 0 {
		_ = json.Unmarshal(p.Config.LambdaConfig, &lc)
	}
	return lc
}
func (p *pool) schemaAttribute(name string) *SchemaAttributeType {
	if i := slices.IndexFunc(p.Config.SchemaAttributes, func(a SchemaAttributeType) bool { return a.Name == name }); i >= 0 {
		return &p.Config.SchemaAttributes[i]
	}
	return nil
}
func (p *pool) describe() UserPoolType {
	out := p.Config
	out.EstimatedNumberOfUsers = len(p.Users)
	if p.Domain != nil {
		out.Domain = p.Domain.Domain
	}
	return cloneJSON(out)
}

func (s *Service) CreateUserPool(in *CreateUserPoolInput) (*UserPoolOutput, error) {
	if strings.TrimSpace(in.PoolName) == "" {
		return nil, invalidParameter("1 validation error detected: Value null at 'poolName' failed to satisfy constraint: Member must not be null")
	}
	if len(in.AliasAttributes) > 0 && len(in.UsernameAttributes) > 0 {
		return nil, invalidParameter("Only one of the aliasAttributes or usernameAttributes can be set in a User Pool.")
	}
	schema, err := buildSchema(in.Schema)
	if err != nil {
		return nil, err
	}
	settings := in.UserPoolSettings
	applyPoolDefaults(&settings)
	if err := validateSignInSettings(&settings); err != nil {
		return nil, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	derPriv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	derPub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	sum := sha256.Sum256(derPub)
	now, id := EpochTime(s.now()), s.cfg.Region+"_"+randomString(alnum, 9)
	p := &pool{
		Config: UserPoolType{
			Id: id, Name: in.PoolName, Arn: fmt.Sprintf("arn:aws:cognito-idp:%s:%s:userpool/%s", s.cfg.Region, s.cfg.AccountID, id),
			UserPoolSettings: settings, SchemaAttributes: schema, AliasAttributes: in.AliasAttributes,
			UsernameAttributes: in.UsernameAttributes, UsernameConfiguration: cmp.Or(in.UsernameConfiguration, &UsernameConfigurationType{}),
			CreationDate: now, LastModifiedDate: now,
		},
		Mfa:        MfaSettings{MfaConfiguration: settings.MfaConfiguration},
		KeyID:      base64.RawURLEncoding.EncodeToString(sum[:])[:43],
		SigningKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: derPriv})),
		key:        key,
	}
	p.ensureMaps()
	s.mu.Lock()
	s.pools[id] = p
	out := p.describe()
	s.mu.Unlock()
	s.index.write(func() { s.index.pools[id] = s.cfg.AccountID })
	s.markDirty()
	return &UserPoolOutput{out}, nil
}

func (s *Service) DescribeUserPool(in *PoolIDInput) (*UserPoolOutput, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*UserPoolOutput, error) { return &UserPoolOutput{p.describe()}, nil })
}

func (s *Service) UpdateUserPool(in *UpdateUserPoolInput) (struct{}, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (struct{}, error) {
		st := in.UserPoolSettings
		if st.UserPoolTags == nil {
			st.UserPoolTags = p.Config.UserPoolTags
		}
		st.MfaConfiguration = cmp.Or(st.MfaConfiguration, p.Config.MfaConfiguration)
		applyPoolDefaults(&st)
		if err := validateSignInSettings(&st); err != nil {
			return struct{}{}, err
		}
		p.Config.UserPoolSettings, p.Mfa.MfaConfiguration, p.Config.LastModifiedDate = st, st.MfaConfiguration, EpochTime(s.now())
		s.markDirty()
		return struct{}{}, nil
	})
}

func (s *Service) DeleteUserPool(in *PoolIDInput) (struct{}, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (struct{}, error) {
		if p.Config.DeletionProtection == "ACTIVE" {
			return struct{}{}, invalidParameter("The user pool cannot be deleted because deletion protection is activated. Deletion protection must be inactivated first.")
		}
		delete(s.pools, in.UserPoolId)
		s.index.write(func() {
			delete(s.index.pools, in.UserPoolId)
			maps.DeleteFunc(s.index.clients, func(_, pid string) bool { return pid == in.UserPoolId })
		})
		s.markDirty()
		return struct{}{}, nil
	})
}

func (s *Service) ListUserPools(in *ListUserPoolsInput) (*ListUserPoolsOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items, next, err := paginateMap(s.pools, in.MaxResults, in.NextToken, 60, func(id string, p *pool) UserPoolDescriptionType {
		return UserPoolDescriptionType{id, p.Config.Name, p.Config.LambdaConfig, p.Config.CreationDate, p.Config.LastModifiedDate}
	})
	if err != nil {
		return nil, err
	}
	return &ListUserPoolsOutput{items, next}, nil
}

func (s *Service) AddCustomAttributes(in *AddCustomAttributesInput) (struct{}, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (struct{}, error) {
		for _, attr := range in.CustomAttributes {
			a := schemaAttribute(attr)
			if !strings.HasPrefix(a.Name, "custom:") && !strings.HasPrefix(a.Name, "dev:") {
				a.Name = "custom:" + a.Name
			}
			if p.schemaAttribute(a.Name) != nil {
				return struct{}{}, invalidParameter("Existing attribute already has name %s.", a.Name)
			}
			p.Config.SchemaAttributes = append(p.Config.SchemaAttributes, a)
		}
		p.Config.LastModifiedDate = EpochTime(s.now())
		s.markDirty()
		return struct{}{}, nil
	})
}

func (s *Service) GetUserPoolMfaConfig(in *PoolIDInput) (*MfaSettings, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*MfaSettings, error) {
		out := p.Mfa
		out.MfaConfiguration = cmp.Or(out.MfaConfiguration, "OFF")
		return &out, nil
	})
}

func (s *Service) SetUserPoolMfaConfig(in *SetUserPoolMfaConfigInput) (*MfaSettings, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (*MfaSettings, error) {
		st := p.Config.UserPoolSettings
		st.MfaConfiguration = in.MfaConfiguration
		if err := validateSignInSettings(&st); err != nil {
			return nil, err
		}
		p.Mfa = in.MfaSettings
		p.Mfa.MfaConfiguration = cmp.Or(p.Mfa.MfaConfiguration, "OFF")
		p.Config.MfaConfiguration = p.Mfa.MfaConfiguration
		s.markDirty()
		out := p.Mfa
		return &out, nil
	})
}

// --- Tags, domains & resource servers ---

func withPoolByArn[T any](s *Service, arn string, write bool, fn func(*pool) T) (T, error) {
	if write {
		s.mu.Lock()
		defer s.mu.Unlock()
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	for _, p := range s.pools {
		if p.Config.Arn == arn {
			out := fn(p)
			if write {
				s.markDirty()
			}
			return out, nil
		}
	}
	var zero T
	return zero, resourceNotFound("Resource %s does not exist.", arn)
}

func (s *Service) ListTagsForResource(in *ResourceArnInput) (*TagsOutput, error) {
	return withPoolByArn(s, in.ResourceArn, false, func(p *pool) *TagsOutput {
		if tags := maps.Clone(p.Config.UserPoolTags); tags != nil {
			return &TagsOutput{tags}
		}
		return &TagsOutput{map[string]string{}}
	})
}

func (s *Service) TagResource(in *TagResourceInput) (struct{}, error) {
	return withPoolByArn(s, in.ResourceArn, true, func(p *pool) struct{} {
		if p.Config.UserPoolTags == nil {
			p.Config.UserPoolTags = map[string]string{}
		}
		maps.Copy(p.Config.UserPoolTags, in.Tags)
		return struct{}{}
	})
}

func (s *Service) UntagResource(in *UntagResourceInput) (struct{}, error) {
	return withPoolByArn(s, in.ResourceArn, true, func(p *pool) struct{} {
		for _, k := range in.TagKeys {
			delete(p.Config.UserPoolTags, k)
		}
		if len(p.Config.UserPoolTags) == 0 {
			p.Config.UserPoolTags = nil
		}
		return struct{}{}
	})
}

func (s *Service) poolByDomain(domain string) *pool {
	for _, p := range s.pools {
		if p.Domain != nil && p.Domain.Domain == domain {
			return p
		}
	}
	return nil
}

func (s *Service) CreateUserPoolDomain(in *DomainInput) (*DomainOutput, error) {
	if in.Domain == "" {
		return nil, invalidParameter("Domain is required.")
	}
	return withPool(s, in.UserPoolId, true, func(p *pool) (*DomainOutput, error) {
		if s.poolByDomain(in.Domain) != nil {
			return nil, invalidParameter("Domain already exists.")
		}
		if p.Domain != nil {
			return nil, invalidParameter("User pool already has a domain configured.")
		}
		cf, version := "", cmp.Or(in.ManagedLoginVersion, ptr(int32(1)))
		if len(in.CustomDomainConfig) > 0 {
			cf = strings.ToLower(randomString(alnum, 14)) + ".cloudfront.net"
		}
		p.Domain = &DomainDescriptionType{
			UserPoolId: p.Config.Id, AWSAccountId: s.cfg.AccountID, Domain: in.Domain, CloudFrontDistribution: cf,
			Version: strconv.FormatInt(s.now().Unix(), 10), Status: "ACTIVE",
			CustomDomainConfig: in.CustomDomainConfig, ManagedLoginVersion: version,
		}
		s.markDirty()
		return &DomainOutput{cf, version}, nil
	})
}

func (s *Service) DescribeUserPoolDomain(in *DomainInput) (*DescribeDomainOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p := s.poolByDomain(in.Domain); p != nil {
		return &DescribeDomainOutput{*p.Domain}, nil
	}
	return &DescribeDomainOutput{}, nil
}

func (s *Service) UpdateUserPoolDomain(in *DomainInput) (*DomainOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.poolByDomain(in.Domain)
	if p == nil || p.Config.Id != in.UserPoolId {
		return nil, resourceNotFound("Domain %s does not exist.", in.Domain)
	}
	if len(in.CustomDomainConfig) > 0 {
		p.Domain.CustomDomainConfig = in.CustomDomainConfig
	}
	p.Domain.ManagedLoginVersion = cmp.Or(in.ManagedLoginVersion, p.Domain.ManagedLoginVersion)
	s.markDirty()
	return &DomainOutput{p.Domain.CloudFrontDistribution, p.Domain.ManagedLoginVersion}, nil
}

func (s *Service) DeleteUserPoolDomain(in *DomainInput) (struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.poolByDomain(in.Domain)
	if p == nil || p.Config.Id != in.UserPoolId {
		return struct{}{}, resourceNotFound("Domain %s does not exist.", in.Domain)
	}
	p.Domain = nil
	s.markDirty()
	return struct{}{}, nil
}

func withResourceServer[T any](s *Service, poolID, id string, write bool, fn func(*pool, *ResourceServerType) T) (T, error) {
	return withPool(s, poolID, write, func(p *pool) (T, error) {
		rs, ok := p.ResourceServers[id]
		if !ok {
			var zero T
			return zero, resourceNotFound("Resource server %s does not exist.", id)
		}
		out := fn(p, rs)
		if write {
			s.markDirty()
		}
		return out, nil
	})
}

func (s *Service) CreateResourceServer(in *ResourceServerInput) (*ResourceServerOutput, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (*ResourceServerOutput, error) {
		if in.Identifier == "" || in.Name == "" {
			return nil, invalidParameter("Identifier and Name are required.")
		}
		if _, ok := p.ResourceServers[in.Identifier]; ok {
			return nil, invalidParameter("%s already exists in user pool %s.", in.Identifier, in.UserPoolId)
		}
		rs := &ResourceServerType{in.UserPoolId, in.Identifier, in.Name, in.Scopes}
		p.ResourceServers[in.Identifier] = rs
		s.markDirty()
		return &ResourceServerOutput{*rs}, nil
	})
}

func (s *Service) DescribeResourceServer(in *ResourceServerInput) (*ResourceServerOutput, error) {
	return withResourceServer(s, in.UserPoolId, in.Identifier, false, func(_ *pool, rs *ResourceServerType) *ResourceServerOutput {
		return &ResourceServerOutput{*rs}
	})
}

func (s *Service) UpdateResourceServer(in *ResourceServerInput) (*ResourceServerOutput, error) {
	return withResourceServer(s, in.UserPoolId, in.Identifier, true, func(_ *pool, rs *ResourceServerType) *ResourceServerOutput {
		rs.Name, rs.Scopes = in.Name, in.Scopes
		return &ResourceServerOutput{*rs}
	})
}

func (s *Service) DeleteResourceServer(in *ResourceServerInput) (struct{}, error) {
	return withResourceServer(s, in.UserPoolId, in.Identifier, true, func(p *pool, _ *ResourceServerType) struct{} {
		delete(p.ResourceServers, in.Identifier)
		return struct{}{}
	})
}

func (s *Service) ListResourceServers(in *ListResourceServersInput) (*ListResourceServersOutput, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*ListResourceServersOutput, error) {
		items, next, err := paginateMap(p.ResourceServers, in.MaxResults, in.NextToken, 50, func(_ string, rs *ResourceServerType) ResourceServerType { return *rs })
		if err != nil {
			return nil, err
		}
		return &ListResourceServersOutput{items, next}, nil
	})
}

// --- App clients ---

func prepareClientSettings(p *pool, st *UserPoolClientSettings) error {
	for _, name := range append(slices.Clone(st.ReadAttributes), st.WriteAttributes...) {
		if p.schemaAttribute(name) == nil {
			return invalidParameter("Invalid read attributes specified while creating a client")
		}
	}
	st.RefreshTokenValidity = cmp.Or(st.RefreshTokenValidity, int32(30))
	if u := st.TokenValidityUnits; u != nil {
		u.AccessToken, u.IdToken, u.RefreshToken = cmp.Or(u.AccessToken, "hours"), cmp.Or(u.IdToken, "hours"), cmp.Or(u.RefreshToken, "days")
	}
	if len(st.ExplicitAuthFlows) == 0 {
		st.ExplicitAuthFlows = slices.Clone(defaultAuthFlows)
	}
	st.PreventUserExistenceErrors = cmp.Or(st.PreventUserExistenceErrors, "LEGACY")
	st.EnableTokenRevocation = cmp.Or(st.EnableTokenRevocation, ptr(true))
	st.AuthSessionValidity = cmp.Or(st.AuthSessionValidity, int32(3))
	if st.AuthSessionValidity < 3 || st.AuthSessionValidity > 15 {
		return invalidParameter("AuthSessionValidity must be between 3 and 15 minutes.")
	}
	if slices.Contains(st.ExplicitAuthFlows, "ALLOW_USER_AUTH") && p.Config.UserPoolTier == "LITE" {
		return newError("FeatureUnavailableInTierException", "USER_AUTH requires Essentials or Plus.")
	}
	return nil
}

func tokenUnits(c *UserPoolClientType) TokenValidityUnitsType {
	if c.TokenValidityUnits != nil {
		return *c.TokenValidityUnits
	}
	return TokenValidityUnitsType{"hours", "hours", "days"}
}

func unitDuration(unit string) time.Duration {
	switch unit {
	case "seconds":
		return time.Second
	case "minutes":
		return time.Minute
	case "days":
		return 24 * time.Hour
	default:
		return time.Hour
	}
}

func (s *Service) tokenTTL(n *int32, unit string) time.Duration {
	if s.cfg.CognitoTokenTTL > 0 {
		return s.cfg.CognitoTokenTTL
	}
	if n == nil {
		return time.Hour
	}
	return time.Duration(*n) * unitDuration(unit)
}

func refreshTTL(c *UserPoolClientType) time.Duration {
	return time.Duration(c.RefreshTokenValidity) * unitDuration(tokenUnits(c).RefreshToken)
}

func allowsFlow(c *UserPoolClientType, flow string) bool {
	has := func(names ...string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return slices.Contains(c.ExplicitAuthFlows, n) })
	}
	hasAllow := slices.ContainsFunc(c.ExplicitAuthFlows, func(f string) bool { return strings.HasPrefix(f, "ALLOW_") })
	switch flow {
	case "USER_AUTH":
		return has("ALLOW_USER_AUTH")
	case "USER_PASSWORD_AUTH":
		return has("ALLOW_USER_PASSWORD_AUTH", "USER_PASSWORD_AUTH")
	case "ADMIN_USER_PASSWORD_AUTH", "ADMIN_NO_SRP_AUTH":
		return has("ALLOW_ADMIN_USER_PASSWORD_AUTH", "ADMIN_NO_SRP_AUTH")
	case "USER_SRP_AUTH":
		return has("ALLOW_USER_SRP_AUTH") || !hasAllow
	case "REFRESH_TOKEN_AUTH", "REFRESH_TOKEN":
		return has("ALLOW_REFRESH_TOKEN_AUTH") || !hasAllow
	case "CUSTOM_AUTH":
		return has("ALLOW_CUSTOM_AUTH", "CUSTOM_AUTH_FLOW_ONLY")
	}
	return false
}

func (s *Service) CreateUserPoolClient(in *CreateUserPoolClientInput) (*UserPoolClientOutput, error) {
	if in.ClientName == "" {
		return nil, invalidParameter("1 validation error detected: Value null at 'clientName' failed to satisfy constraint: Member must not be null")
	}
	return withPool(s, in.UserPoolId, true, func(p *pool) (*UserPoolClientOutput, error) {
		settings := in.UserPoolClientSettings
		if err := prepareClientSettings(p, &settings); err != nil {
			return nil, err
		}
		now := EpochTime(s.now())
		c := &UserPoolClientType{
			UserPoolId: in.UserPoolId, ClientId: randomString(lowerAlnum, 26),
			UserPoolClientSettings: settings, CreationDate: now, LastModifiedDate: now,
		}
		if in.GenerateSecret {
			c.ClientSecret = randomString(lowerAlnum, 51)
		}
		p.Clients[c.ClientId] = c
		s.index.write(func() { s.index.clients[c.ClientId] = p.Config.Id })
		s.markDirty()
		return &UserPoolClientOutput{cloneJSON(*c)}, nil
	})
}

func (s *Service) DescribeUserPoolClient(in *ClientIDInput) (*UserPoolClientOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, c, err := s.poolClient(in.UserPoolId, in.ClientId)
	if err != nil {
		return nil, err
	}
	return &UserPoolClientOutput{cloneJSON(*c)}, nil
}

func (s *Service) UpdateUserPoolClient(in *UpdateUserPoolClientInput) (*UserPoolClientOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, c, err := s.poolClient(in.UserPoolId, in.ClientId)
	if err != nil {
		return nil, err
	}
	settings := in.UserPoolClientSettings
	settings.ClientName = cmp.Or(settings.ClientName, c.ClientName)
	if err := prepareClientSettings(p, &settings); err != nil {
		return nil, err
	}
	c.UserPoolClientSettings, c.LastModifiedDate = settings, EpochTime(s.now())
	s.markDirty()
	return &UserPoolClientOutput{cloneJSON(*c)}, nil
}

func (s *Service) DeleteUserPoolClient(in *ClientIDInput) (struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _, err := s.poolClient(in.UserPoolId, in.ClientId)
	if err != nil {
		return struct{}{}, err
	}
	delete(p.Clients, in.ClientId)
	s.index.write(func() { delete(s.index.clients, in.ClientId) })
	s.markDirty()
	return struct{}{}, nil
}

func (s *Service) ListUserPoolClients(in *ListUserPoolClientsInput) (*ListUserPoolClientsOutput, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*ListUserPoolClientsOutput, error) {
		items, next, err := paginateMap(p.Clients, in.MaxResults, in.NextToken, 60, func(id string, c *UserPoolClientType) UserPoolClientDescription {
			return UserPoolClientDescription{id, p.Config.Id, c.ClientName}
		})
		if err != nil {
			return nil, err
		}
		return &ListUserPoolClientsOutput{items, next}, nil
	})
}
