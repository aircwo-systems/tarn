package cognito

import (
	"encoding/json"
	"math"
	"strconv"
	"time"
)

const (
	StatusUnconfirmed         = "UNCONFIRMED"
	StatusConfirmed           = "CONFIRMED"
	StatusForceChangePassword = "FORCE_CHANGE_PASSWORD"
	StatusResetRequired       = "RESET_REQUIRED"
)

type EpochTime time.Time

func (t EpochTime) Time() time.Time { return time.Time(t) }
func (t EpochTime) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatFloat(float64(time.Time(t).UnixMilli())/1000, 'f', -1, 64)), nil
}
func (t *EpochTime) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err == nil {
		sec, frac := math.Modf(f)
		*t = EpochTime(time.Unix(int64(sec), int64(frac*1e9)).UTC())
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	*t = EpochTime(parsed)
	return nil
}

type (
	AttributeType                 struct{ Name, Value string }
	UsernameConfigurationType     struct{ CaseSensitive bool }
	SMSMfaSettingsType            struct{ Enabled, PreferredMfa bool }
	CustomSenderConfigType        struct{ LambdaArn, LambdaVersion string }
	ResourceServerScopeType       struct{ ScopeName, ScopeDescription string }
	CodeDeliveryDetailsType       struct{ Destination, DeliveryMedium, AttributeName string }
	UserPoolClientDescription     struct{ ClientId, UserPoolId, ClientName string }
	PoolIDInput                   struct{ UserPoolId string }
	ClientIDInput                 struct{ UserPoolId, ClientId string }
	AdminUserInput                struct{ UserPoolId, Username string }
	UserGroupInput                struct{ UserPoolId, Username, GroupName string }
	ResourceArnInput              struct{ ResourceArn string }
	AccessTokenInput              struct{ AccessToken string }
	UserPoolOutput                struct{ UserPool UserPoolType }
	UserPoolClientOutput          struct{ UserPoolClient UserPoolClientType }
	AdminCreateUserOutput         struct{ User UserType }
	GroupOutput                   struct{ Group GroupType }
	ResourceServerOutput          struct{ ResourceServer ResourceServerType }
	DescribeDomainOutput          struct{ DomainDescription DomainDescriptionType }
	TagsOutput                    struct{ Tags map[string]string }
	AdminListUserAuthEventsOutput struct{ AuthEvents []any }
	UpdateUserAttributesOutput    struct{ CodeDeliveryDetailsList []CodeDeliveryDetailsType }
	RevokeTokenInput              struct{ Token, ClientId, ClientSecret string }
	ChangePasswordInput           struct{ PreviousPassword, ProposedPassword, AccessToken string }
	ConfirmSignUpOutput           struct {
		Session string `json:"Session,omitempty"`
	}
	CodeDeliveryOutput struct {
		CodeDeliveryDetails *CodeDeliveryDetailsType `json:"CodeDeliveryDetails,omitempty"`
	}
	SignInPolicyType struct {
		AllowedFirstAuthFactors []string `json:"AllowedFirstAuthFactors,omitempty"`
	}
	UserPoolPolicyType struct {
		PasswordPolicy *PasswordPolicyType `json:"PasswordPolicy,omitempty"`
		SignInPolicy   *SignInPolicyType   `json:"SignInPolicy,omitempty"`
	}
	NumberAttributeConstraintsType struct {
		MinValue *string `json:"MinValue,omitempty"`
		MaxValue *string `json:"MaxValue,omitempty"`
	}
	StringAttributeConstraintsType struct {
		MinLength *string `json:"MinLength,omitempty"`
		MaxLength *string `json:"MaxLength,omitempty"`
	}
	TokenValidityUnitsType struct {
		AccessToken  string `json:"AccessToken,omitempty"`
		IdToken      string `json:"IdToken,omitempty"`
		RefreshToken string `json:"RefreshToken,omitempty"`
	}
	PasswordPolicyType struct {
		MinimumLength                                                      *int32 `json:"MinimumLength,omitempty"`
		RequireUppercase, RequireLowercase, RequireNumbers, RequireSymbols bool
		PasswordHistorySize                                                *int32 `json:"PasswordHistorySize,omitempty"`
		TemporaryPasswordValidityDays                                      int32
	}
	SchemaAttributeType struct {
		Name                                      string
		AttributeDataType                         string `json:"AttributeDataType,omitempty"`
		DeveloperOnlyAttribute, Mutable, Required bool
		NumberAttributeConstraints                *NumberAttributeConstraintsType `json:"NumberAttributeConstraints,omitempty"`
		StringAttributeConstraints                *StringAttributeConstraintsType `json:"StringAttributeConstraints,omitempty"`
	}
	schemaAttributeInput struct {
		Name, AttributeDataType                   string
		DeveloperOnlyAttribute, Mutable, Required *bool
		NumberAttributeConstraints                *NumberAttributeConstraintsType
		StringAttributeConstraints                *StringAttributeConstraintsType
	}
	VerificationMessageTemplateType struct {
		SmsMessage         *string `json:"SmsMessage,omitempty"`
		EmailMessage       *string `json:"EmailMessage,omitempty"`
		EmailSubject       *string `json:"EmailSubject,omitempty"`
		EmailMessageByLink *string `json:"EmailMessageByLink,omitempty"`
		EmailSubjectByLink *string `json:"EmailSubjectByLink,omitempty"`
		DefaultEmailOption string  `json:"DefaultEmailOption,omitempty"`
	}
	AdminCreateUserConfigType struct {
		AllowAdminCreateUserOnly  bool
		UnusedAccountValidityDays *int32          `json:"UnusedAccountValidityDays,omitempty"`
		InviteMessageTemplate     json.RawMessage `json:"InviteMessageTemplate,omitempty"`
	}
	LambdaConfigType struct {
		PreSignUp                   string                  `json:"PreSignUp,omitempty"`
		CustomMessage               string                  `json:"CustomMessage,omitempty"`
		PostConfirmation            string                  `json:"PostConfirmation,omitempty"`
		PreAuthentication           string                  `json:"PreAuthentication,omitempty"`
		PostAuthentication          string                  `json:"PostAuthentication,omitempty"`
		DefineAuthChallenge         string                  `json:"DefineAuthChallenge,omitempty"`
		CreateAuthChallenge         string                  `json:"CreateAuthChallenge,omitempty"`
		VerifyAuthChallengeResponse string                  `json:"VerifyAuthChallengeResponse,omitempty"`
		PreTokenGeneration          string                  `json:"PreTokenGeneration,omitempty"`
		UserMigration               string                  `json:"UserMigration,omitempty"`
		PreTokenGenerationConfig    *CustomSenderConfigType `json:"PreTokenGenerationConfig,omitempty"`
		CustomEmailSender           *CustomSenderConfigType `json:"CustomEmailSender,omitempty"`
		CustomSMSSender             *CustomSenderConfigType `json:"CustomSMSSender,omitempty"`
		KMSKeyID                    string                  `json:"KMSKeyID,omitempty"`
	}
	UserPoolSettings struct {
		Policies                    *UserPoolPolicyType              `json:"Policies,omitempty"`
		DeletionProtection          string                           `json:"DeletionProtection,omitempty"`
		LambdaConfig                json.RawMessage                  `json:"LambdaConfig,omitempty"`
		AutoVerifiedAttributes      []string                         `json:"AutoVerifiedAttributes,omitempty"`
		SmsVerificationMessage      *string                          `json:"SmsVerificationMessage,omitempty"`
		EmailVerificationMessage    *string                          `json:"EmailVerificationMessage,omitempty"`
		EmailVerificationSubject    *string                          `json:"EmailVerificationSubject,omitempty"`
		VerificationMessageTemplate *VerificationMessageTemplateType `json:"VerificationMessageTemplate,omitempty"`
		SmsAuthenticationMessage    *string                          `json:"SmsAuthenticationMessage,omitempty"`
		UserAttributeUpdateSettings json.RawMessage                  `json:"UserAttributeUpdateSettings,omitempty"`
		MfaConfiguration            string                           `json:"MfaConfiguration,omitempty"`
		DeviceConfiguration         json.RawMessage                  `json:"DeviceConfiguration,omitempty"`
		EmailConfiguration          json.RawMessage                  `json:"EmailConfiguration,omitempty"`
		SmsConfiguration            json.RawMessage                  `json:"SmsConfiguration,omitempty"`
		UserPoolTags                map[string]string                `json:"UserPoolTags,omitempty"`
		AdminCreateUserConfig       *AdminCreateUserConfigType       `json:"AdminCreateUserConfig,omitempty"`
		UserPoolAddOns              json.RawMessage                  `json:"UserPoolAddOns,omitempty"`
		AccountRecoverySetting      json.RawMessage                  `json:"AccountRecoverySetting,omitempty"`
		UserPoolTier                string                           `json:"UserPoolTier,omitempty"`
	}
	UserPoolType struct {
		Id, Name, Arn string
		UserPoolSettings
		SchemaAttributes               []SchemaAttributeType
		AliasAttributes                []string                   `json:"AliasAttributes,omitempty"`
		UsernameAttributes             []string                   `json:"UsernameAttributes,omitempty"`
		UsernameConfiguration          *UsernameConfigurationType `json:"UsernameConfiguration,omitempty"`
		EstimatedNumberOfUsers         int
		Domain                         string `json:"Domain,omitempty"`
		CreationDate, LastModifiedDate EpochTime
	}
	MfaSettings struct {
		SmsMfaConfiguration           json.RawMessage `json:"SmsMfaConfiguration,omitempty"`
		SoftwareTokenMfaConfiguration json.RawMessage `json:"SoftwareTokenMfaConfiguration,omitempty"`
		EmailMfaConfiguration         json.RawMessage `json:"EmailMfaConfiguration,omitempty"`
		WebAuthnConfiguration         json.RawMessage `json:"WebAuthnConfiguration,omitempty"`
		MfaConfiguration              string          `json:"MfaConfiguration,omitempty"`
	}
	UserPoolClientSettings struct {
		ClientName                               string
		RefreshTokenValidity                     int32                   `json:"RefreshTokenValidity,omitempty"`
		AccessTokenValidity                      *int32                  `json:"AccessTokenValidity,omitempty"`
		IdTokenValidity                          *int32                  `json:"IdTokenValidity,omitempty"`
		TokenValidityUnits                       *TokenValidityUnitsType `json:"TokenValidityUnits,omitempty"`
		ReadAttributes                           []string                `json:"ReadAttributes,omitempty"`
		WriteAttributes                          []string                `json:"WriteAttributes,omitempty"`
		ExplicitAuthFlows                        []string                `json:"ExplicitAuthFlows,omitempty"`
		SupportedIdentityProviders               []string                `json:"SupportedIdentityProviders,omitempty"`
		CallbackURLs                             []string                `json:"CallbackURLs,omitempty"`
		LogoutURLs                               []string                `json:"LogoutURLs,omitempty"`
		DefaultRedirectURI                       *string                 `json:"DefaultRedirectURI,omitempty"`
		AllowedOAuthFlows                        []string                `json:"AllowedOAuthFlows,omitempty"`
		AllowedOAuthScopes                       []string                `json:"AllowedOAuthScopes,omitempty"`
		AllowedOAuthFlowsUserPoolClient          bool
		AnalyticsConfiguration                   json.RawMessage `json:"AnalyticsConfiguration,omitempty"`
		PreventUserExistenceErrors               string          `json:"PreventUserExistenceErrors,omitempty"`
		EnableTokenRevocation                    *bool           `json:"EnableTokenRevocation,omitempty"`
		EnablePropagateAdditionalUserContextData bool
		AuthSessionValidity                      int32           `json:"AuthSessionValidity,omitempty"`
		RefreshTokenRotation                     json.RawMessage `json:"RefreshTokenRotation,omitempty"`
	}
	UserPoolClientType struct {
		UserPoolId, ClientId string
		ClientSecret         string `json:"ClientSecret,omitempty"`
		UserPoolClientSettings
		CreationDate, LastModifiedDate EpochTime
	}
	GroupType struct {
		GroupName, UserPoolId          string
		Description                    *string `json:"Description,omitempty"`
		RoleArn                        *string `json:"RoleArn,omitempty"`
		Precedence                     *int32  `json:"Precedence,omitempty"`
		CreationDate, LastModifiedDate EpochTime
	}
	ResourceServerType struct {
		UserPoolId, Identifier, Name string
		Scopes                       []ResourceServerScopeType `json:"Scopes,omitempty"`
	}
	DomainDescriptionType struct {
		UserPoolId             string          `json:"UserPoolId,omitempty"`
		AWSAccountId           string          `json:"AWSAccountId,omitempty"`
		Domain                 string          `json:"Domain,omitempty"`
		S3Bucket               string          `json:"S3Bucket,omitempty"`
		CloudFrontDistribution string          `json:"CloudFrontDistribution,omitempty"`
		Version                string          `json:"Version,omitempty"`
		Status                 string          `json:"Status,omitempty"`
		CustomDomainConfig     json.RawMessage `json:"CustomDomainConfig,omitempty"`
		ManagedLoginVersion    *int32          `json:"ManagedLoginVersion,omitempty"`
	}
	UserType struct {
		Username, UserStatus                 string
		Attributes                           []AttributeType
		UserCreateDate, UserLastModifiedDate EpochTime
		Enabled                              bool
	}
	AuthenticationResultType struct {
		AccessToken, TokenType, IdToken string
		ExpiresIn                       int
		RefreshToken                    string `json:"RefreshToken,omitempty"`
	}
	CreateUserPoolInput struct {
		PoolName string
		UserPoolSettings
		Schema                              []schemaAttributeInput
		AliasAttributes, UsernameAttributes []string
		UsernameConfiguration               *UsernameConfigurationType
	}
	UpdateUserPoolInput struct {
		UserPoolId string
		UserPoolSettings
	}
	ListUserPoolsInput struct {
		MaxResults int
		NextToken  string
	}
	UserPoolDescriptionType struct {
		Id, Name                       string
		LambdaConfig                   json.RawMessage `json:"LambdaConfig,omitempty"`
		CreationDate, LastModifiedDate EpochTime
	}
	ListUserPoolsOutput struct {
		UserPools []UserPoolDescriptionType
		NextToken string `json:"NextToken,omitempty"`
	}
	AddCustomAttributesInput struct {
		UserPoolId       string
		CustomAttributes []schemaAttributeInput
	}
	SetUserPoolMfaConfigInput struct {
		UserPoolId string
		MfaSettings
	}
	TagResourceInput struct {
		ResourceArn string
		Tags        map[string]string
	}
	UntagResourceInput struct {
		ResourceArn string
		TagKeys     []string
	}
	DomainInput struct {
		Domain, UserPoolId  string
		CustomDomainConfig  json.RawMessage
		ManagedLoginVersion *int32
	}
	DomainOutput struct {
		CloudFrontDomain    string `json:"CloudFrontDomain,omitempty"`
		ManagedLoginVersion *int32 `json:"ManagedLoginVersion,omitempty"`
	}
	ResourceServerInput struct {
		UserPoolId, Identifier, Name string
		Scopes                       []ResourceServerScopeType
	}
	ListResourceServersInput struct {
		UserPoolId, NextToken string
		MaxResults            int
	}
	ListUserPoolClientsInput  = ListResourceServersInput
	ListResourceServersOutput struct {
		ResourceServers []ResourceServerType
		NextToken       string `json:"NextToken,omitempty"`
	}
	CreateUserPoolClientInput struct {
		UserPoolId     string
		GenerateSecret bool
		UserPoolClientSettings
	}
	UpdateUserPoolClientInput struct {
		UserPoolId, ClientId string
		UserPoolClientSettings
	}
	ListUserPoolClientsOutput struct {
		UserPoolClients []UserPoolClientDescription
		NextToken       string `json:"NextToken,omitempty"`
	}
	AdminCreateUserInput struct {
		UserPoolId, Username, TemporaryPassword, MessageAction string
		UserAttributes, ValidationData                         []AttributeType
		ForceAliasCreation                                     bool
		DesiredDeliveryMediums                                 []string
		ClientMetadata                                         map[string]string
	}
	AdminGetUserOutput struct {
		Username, UserStatus                 string
		UserAttributes                       []AttributeType
		UserCreateDate, UserLastModifiedDate EpochTime
		Enabled                              bool
		UserMFASettingList                   []string `json:"UserMFASettingList,omitempty"`
		PreferredMfaSetting                  string   `json:"PreferredMfaSetting,omitempty"`
	}
	AdminUpdateUserAttributesInput struct {
		UserPoolId, Username string
		UserAttributes       []AttributeType
		ClientMetadata       map[string]string
	}
	AdminDeleteUserAttributesInput struct {
		UserPoolId, Username string
		UserAttributeNames   []string
	}
	AdminSetUserPasswordInput struct {
		UserPoolId, Username, Password string
		Permanent                      bool
	}
	AdminConfirmSignUpInput struct {
		UserPoolId, Username string
		ClientMetadata       map[string]string
	}
	AdminResetUserPasswordInput = AdminConfirmSignUpInput
	ListUsersInput              struct {
		UserPoolId, PaginationToken, Filter string
		AttributesToGet                     []string
		Limit                               int
	}
	ListUsersOutput struct {
		Users           []UserType
		PaginationToken string `json:"PaginationToken,omitempty"`
	}
	GroupInput struct {
		UserPoolId, GroupName string
		Description, RoleArn  *string
		Precedence            *int32
	}
	ListGroupsInput struct {
		UserPoolId, Username, NextToken string
		Limit                           int
	}
	ListGroupsOutput struct {
		Groups    []GroupType
		NextToken string `json:"NextToken,omitempty"`
	}
	ListUsersInGroupInput struct {
		UserPoolId, GroupName, NextToken string
		Limit                            int
	}
	ListUsersInGroupOutput struct {
		Users     []UserType
		NextToken string `json:"NextToken,omitempty"`
	}
	InitiateAuthInput struct {
		Session, UserPoolId, ClientId, AuthFlow string
		AuthParameters, ClientMetadata          map[string]string
	}
	AuthOutput struct {
		AvailableChallenges  []string                  `json:"AvailableChallenges,omitempty"`
		ChallengeName        string                    `json:"ChallengeName,omitempty"`
		Session              string                    `json:"Session,omitempty"`
		ChallengeParameters  map[string]string         `json:"ChallengeParameters"`
		AuthenticationResult *AuthenticationResultType `json:"AuthenticationResult,omitempty"`
	}
	RespondToAuthChallengeInput struct {
		UserPoolId, ClientId, ChallengeName, Session string
		ChallengeResponses, ClientMetadata           map[string]string
	}
	SignUpInput struct {
		ClientId, SecretHash, Username, Password string
		UserAttributes, ValidationData           []AttributeType
		ClientMetadata                           map[string]string
	}
	SignUpOutput struct {
		Session             string                   `json:"Session,omitempty"`
		UserConfirmed       bool                     `json:"UserConfirmed"`
		CodeDeliveryDetails *CodeDeliveryDetailsType `json:"CodeDeliveryDetails,omitempty"`
		UserSub             string                   `json:"UserSub"`
	}
	ConfirmSignUpInput struct {
		Session, ClientId, SecretHash, Username, ConfirmationCode string
		ForceAliasCreation                                        bool
		ClientMetadata                                            map[string]string
	}
	ClientUserInput struct {
		ClientId, SecretHash, Username string
		ClientMetadata                 map[string]string
	}
	ConfirmForgotPasswordInput struct {
		ClientId, SecretHash, Username, ConfirmationCode, Password string
		ClientMetadata                                             map[string]string
	}
	GetUserOutput struct {
		Username            string
		UserAttributes      []AttributeType
		UserMFASettingList  []string `json:"UserMFASettingList,omitempty"`
		PreferredMfaSetting string   `json:"PreferredMfaSetting,omitempty"`
	}
	UpdateUserAttributesInput struct {
		AccessToken    string
		UserAttributes []AttributeType
		ClientMetadata map[string]string
	}
	AttributeVerificationInput struct {
		AccessToken, AttributeName, Code string
		ClientMetadata                   map[string]string
	}
	SetUserMFAPreferenceInput struct {
		AccessToken, UserPoolId, Username                          string
		SMSMfaSettings, SoftwareTokenMfaSettings, EmailMfaSettings *SMSMfaSettingsType
	}
	JWK struct {
		Alg string `json:"alg"`
		E   string `json:"e"`
		Kid string `json:"kid"`
		Kty string `json:"kty"`
		N   string `json:"n"`
		Use string `json:"use"`
	}
	PendingCode struct {
		PoolID    string    `json:"poolId"`
		Username  string    `json:"username"`
		Purpose   string    `json:"purpose"`
		Code      string    `json:"code"`
		Attribute string    `json:"attribute,omitempty"`
		Created   time.Time `json:"created"`
		Expires   time.Time `json:"expires"`
	}
	PoolSummary struct {
		ID           string            `json:"id"`
		Name         string            `json:"name"`
		Arn          string            `json:"arn"`
		Issuer       string            `json:"issuer"`
		JwksURL      string            `json:"jwksUrl"`
		Users        int               `json:"users"`
		Clients      int               `json:"clients"`
		Groups       int               `json:"groups"`
		PendingCodes int               `json:"pendingCodes"`
		MfaMode      string            `json:"mfaMode"`
		Triggers     []string          `json:"triggers,omitempty"`
		KMSKeyID     string            `json:"kmsKeyId,omitempty"`
		Domain       string            `json:"domain,omitempty"`
		Tags         map[string]string `json:"tags,omitempty"`
		Created      time.Time         `json:"created"`
	}
	ClientView struct {
		ClientID                   string    `json:"clientId"`
		Name                       string    `json:"name"`
		HasSecret                  bool      `json:"hasSecret"`
		AuthFlows                  []string  `json:"authFlows"`
		AccessTokenValidity        string    `json:"accessTokenValidity"`
		IDTokenValidity            string    `json:"idTokenValidity"`
		RefreshTokenValidity       string    `json:"refreshTokenValidity"`
		ReadAttributes             []string  `json:"readAttributes,omitempty"`
		WriteAttributes            []string  `json:"writeAttributes,omitempty"`
		OAuthFlows                 []string  `json:"oauthFlows,omitempty"`
		OAuthScopes                []string  `json:"oauthScopes,omitempty"`
		PreventUserExistenceErrors string    `json:"preventUserExistenceErrors"`
		TokenRevocation            bool      `json:"tokenRevocation"`
		Created                    time.Time `json:"created"`
	}
	GroupView struct {
		Name        string    `json:"name"`
		Description string    `json:"description,omitempty"`
		Precedence  *int32    `json:"precedence,omitempty"`
		RoleArn     string    `json:"roleArn,omitempty"`
		Members     int       `json:"members"`
		Created     time.Time `json:"created"`
	}
	UserView struct {
		Username      string            `json:"username"`
		Sub           string            `json:"sub"`
		Status        string            `json:"status"`
		Enabled       bool              `json:"enabled"`
		Email         string            `json:"email,omitempty"`
		EmailVerified bool              `json:"emailVerified"`
		Phone         string            `json:"phone,omitempty"`
		PhoneVerified bool              `json:"phoneVerified"`
		Groups        []string          `json:"groups"`
		MFA           []string          `json:"mfa,omitempty"`
		PreferredMFA  string            `json:"preferredMfa,omitempty"`
		Sessions      int               `json:"sessions"`
		Attributes    map[string]string `json:"attributes"`
		Created       time.Time         `json:"created"`
		Modified      time.Time         `json:"modified"`
	}
	PoolSettingsView struct {
		UsernameAttributes     []string            `json:"usernameAttributes,omitempty"`
		AliasAttributes        []string            `json:"aliasAttributes,omitempty"`
		AutoVerifiedAttributes []string            `json:"autoVerifiedAttributes,omitempty"`
		CaseSensitive          bool                `json:"caseSensitive"`
		PasswordPolicy         *PasswordPolicyType `json:"passwordPolicy,omitempty"`
		MfaMode                string              `json:"mfaMode"`
		SmsMfa                 bool                `json:"smsMfa"`
		EmailMfa               bool                `json:"emailMfa"`
		AdminCreateOnly        bool                `json:"adminCreateOnly"`
		DeletionProtection     string              `json:"deletionProtection"`
		CustomAttributes       []string            `json:"customAttributes,omitempty"`
		RequiredAttributes     []string            `json:"requiredAttributes,omitempty"`
		Tags                   map[string]string   `json:"tags,omitempty"`
	}
	TarnSettingsView struct {
		IssuerMode string `json:"issuerMode"`
		FixedCode  bool   `json:"fixedCode"`
		TokenTTL   string `json:"tokenTtl,omitempty"`
		Triggers   bool   `json:"triggers"`
	}
	PoolDetail struct {
		PoolSummary
		Settings        PoolSettingsView  `json:"settings"`
		Tarn            TarnSettingsView  `json:"tarn"`
		LambdaConfig    map[string]string `json:"lambdaConfig"`
		PreTokenVersion string            `json:"preTokenGenerationVersion,omitempty"`
		Clients         []ClientView      `json:"clientList"`
		GroupList       []GroupView       `json:"groupList"`
		UserList        []UserView        `json:"userList"`
		UsersTotal      int               `json:"usersTotal"`
		UsersOmitted    int               `json:"usersOmitted"`
		Codes           []PendingCode     `json:"codes"`
		ResourceScope   []string          `json:"resourceServerScopes,omitempty"`
	}
	DecodedToken struct {
		Header         map[string]any `json:"header,omitempty"`
		Claims         map[string]any `json:"claims,omitempty"`
		PoolID         string         `json:"poolId,omitempty"`
		KnownPool      bool           `json:"knownPool"`
		SignatureValid bool           `json:"signatureValid"`
		Expired        bool           `json:"expired"`
		ExpiresAt      *time.Time     `json:"expiresAt,omitempty"`
		Error          string         `json:"error,omitempty"`
	}
)
