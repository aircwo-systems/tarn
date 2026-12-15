package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Config struct {
	Host                      string
	Port                      int
	DataDir                   string
	DockerHost                string
	LambdaKeepAliveMS         int
	LambdaOverflowKeepAliveMS int
	LambdaMaxConcurrency      int
	LambdaDefaultTimeout      int
	LambdaDefaultMemory       int
	Region                    string
	AccountID                 string
	UIEnabled                 bool
	RedisViewerEnabled        bool
	RedisViewerExplicit       bool
	Version                   string
	UIDir                     string
	PersistenceEnabled        bool
	LogsMaxEventsPerGroup     int
	LogsPersistToDisk         bool
	InfraProbeEnabled         bool
	InfraProbeTargets         string
	ExposeSecretsProxy        bool
	SecretsProxyHost          string
	SecretsProxyPort          int
	SecretsProxySessionToken  string
	SecretsProxyRequireToken  bool
	VaultKeyPath              string
	AWSUIOrigin               string
	CognitoIssuer             string
	CognitoTokenTTL           time.Duration
	CognitoFixedCode          string
}

func Default() *Config {
	home, _ := os.UserHomeDir()
	return &Config{
		Host:                      "0.0.0.0",
		Port:                      4566,
		DataDir:                   filepath.Join(home, ".tarn", "data"),
		DockerHost:                "unix:///var/run/docker.sock",
		LambdaKeepAliveMS:         600000,
		LambdaOverflowKeepAliveMS: 30000,
		LambdaMaxConcurrency:      10,
		LambdaDefaultTimeout:      3,
		LambdaDefaultMemory:       128,
		Region:                    "us-east-1",
		AccountID:                 "000000000000",
		UIDir:                     "./ui/build",
		LogsMaxEventsPerGroup:     10000,
		InfraProbeEnabled:         true,
		InfraProbeTargets:         "postgresql:localhost:5432,redis:localhost:6379,mysql:localhost:3306,mongodb:localhost:27017",
		SecretsProxyHost:          "127.0.0.1",
		SecretsProxyPort:          2773,
		SecretsProxySessionToken:  "local-dev-token",
		SecretsProxyRequireToken:  true,
		VaultKeyPath:              filepath.Join(home, ".tarn", "vault.key"),
		CognitoIssuer:             "local",
	}
}

func envStr(key string, dst *string) {
	if v := os.Getenv(key); v != "" {
		*dst = v
	}
}

func envInt(key string, dst *int, minVal *int) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && (minVal == nil || n >= *minVal) {
			*dst = n
		}
	}
}

func envBool(key string, dst *bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
			return true
		}
	}
	return false
}

func (c *Config) LoadFromEnv() {
	one := 1
	envStr("TARN_HOST", &c.Host)
	envInt("TARN_PORT", &c.Port, nil)
	envStr("TARN_DATA_DIR", &c.DataDir)
	envStr("DOCKER_HOST", &c.DockerHost)
	envInt("TARN_LAMBDA_KEEPALIVE_MS", &c.LambdaKeepAliveMS, nil)
	envInt("TARN_LAMBDA_OVERFLOW_KEEPALIVE_MS", &c.LambdaOverflowKeepAliveMS, &one)
	envInt("TARN_LAMBDA_MAX_CONCURRENCY", &c.LambdaMaxConcurrency, &one)
	envStr("TARN_REGION", &c.Region)
	envStr("TARN_ACCOUNT_ID", &c.AccountID)
	envBool("TARN_UI_ENABLED", &c.UIEnabled)
	if envBool("TARN_REDIS_VIEWER", &c.RedisViewerEnabled) {
		c.RedisViewerExplicit = true
	}
	envStr("TARN_UI_DIR", &c.UIDir)
	envBool("TARN_PERSIST", &c.PersistenceEnabled)
	envInt("TARN_LOGS_MAX_EVENTS", &c.LogsMaxEventsPerGroup, nil)
	envBool("TARN_LOGS_PERSIST", &c.LogsPersistToDisk)
	envBool("TARN_INFRA_PROBE", &c.InfraProbeEnabled)
	envStr("TARN_INFRA_TARGETS", &c.InfraProbeTargets)
	envBool("TARN_EXPOSE_SECRETS_PROXY", &c.ExposeSecretsProxy)
	envStr("TARN_SECRETS_PROXY_HOST", &c.SecretsProxyHost)
	envInt("TARN_SECRETS_PROXY_PORT", &c.SecretsProxyPort, nil)
	envStr("TARN_SECRETS_PROXY_TOKEN", &c.SecretsProxySessionToken)
	envBool("TARN_SECRETS_PROXY_REQUIRE_TOKEN", &c.SecretsProxyRequireToken)
	envStr("TARN_VAULT_KEY", &c.VaultKeyPath)
	c.AWSUIOrigin = os.Getenv("TARN_AWS_UI_ORIGIN")
	envStr("TARN_COGNITO_ISSUER", &c.CognitoIssuer)
	if v := os.Getenv("TARN_COGNITO_TOKEN_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			c.CognitoTokenTTL = d
		} else if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.CognitoTokenTTL = time.Duration(n) * time.Second
		}
	}
	envStr("TARN_COGNITO_FIXED_CODE", &c.CognitoFixedCode)
}

func (c *Config) EnsureDataDir() error     { return os.MkdirAll(c.DataDir, 0700) }
func (c *Config) FunctionsDir() string     { return filepath.Join(c.DataDir, "functions") }
func (c *Config) LayersDir() string        { return filepath.Join(c.DataDir, "layers") }
func (c *Config) QueuesDir() string        { return filepath.Join(c.DataDir, "queues") }
func (c *Config) QueuesStatePath() string  { return filepath.Join(c.QueuesDir(), "state.json") }
func (c *Config) SNSDir() string           { return filepath.Join(c.DataDir, "sns") }
func (c *Config) SNSStatePath() string     { return filepath.Join(c.SNSDir(), "state.json") }
func (c *Config) SecretsDir() string       { return filepath.Join(c.DataDir, "secrets") }
func (c *Config) SecretsStatePath() string { return filepath.Join(c.SecretsDir(), "state.json") }
func (c *Config) APIGatewayDir() string    { return filepath.Join(c.DataDir, "apigateway") }
func (c *Config) APIGatewayStatePath() string {
	return filepath.Join(c.APIGatewayDir(), "state.json")
}
func (c *Config) APIGatewayV1Dir() string { return filepath.Join(c.DataDir, "apigatewayv1") }
func (c *Config) APIGatewayV1StatePath() string {
	return filepath.Join(c.APIGatewayV1Dir(), "state.json")
}
func (c *Config) S3Dir() string          { return filepath.Join(c.DataDir, "s3") }
func (c *Config) EventSourceDir() string { return filepath.Join(c.DataDir, "eventsource") }
func (c *Config) EventBridgeDir() string { return filepath.Join(c.DataDir, "eventbridge") }
func (c *Config) EventBridgeStatePath() string {
	return filepath.Join(c.EventBridgeDir(), "state.json")
}
func (c *Config) PipesDir() string         { return filepath.Join(c.DataDir, "pipes") }
func (c *Config) PipesStatePath() string   { return filepath.Join(c.PipesDir(), "state.json") }
func (c *Config) ECSDir() string           { return filepath.Join(c.DataDir, "ecs") }
func (c *Config) ECSStatePath() string     { return filepath.Join(c.ECSDir(), "state.json") }
func (c *Config) StepFunctionsDir() string { return filepath.Join(c.DataDir, "stepfunctions") }
func (c *Config) StepFunctionsStatePath() string {
	return filepath.Join(c.StepFunctionsDir(), "state.json")
}
func (c *Config) DynamoDBDir() string       { return filepath.Join(c.DataDir, "dynamodb") }
func (c *Config) DynamoDBStatePath() string { return filepath.Join(c.DynamoDBDir(), "state.json") }
func (c *Config) CognitoDir() string        { return filepath.Join(c.DataDir, "cognito") }
func (c *Config) CognitoStatePath() string  { return filepath.Join(c.CognitoDir(), "state.json") }
func (c *Config) KMSStatePath() string      { return filepath.Join(c.DataDir, "kms", "state.json") }
func (c *Config) PIDFilePath() string       { return filepath.Join(c.DataDir, "tarn.pid") }

func (c *Config) ForAccount(accountID string) *Config {
	derived := *c
	derived.AccountID = accountID
	if accountID != c.AccountID {
		derived.DataDir = filepath.Join(c.DataDir, "accounts", accountID)
	}
	return &derived
}

func (c *Config) Endpoint() string {
	host := c.Host
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d", host, c.Port)
}
