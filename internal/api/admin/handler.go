package admin

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	apigatewaysvc "github.com/aircwo-systems/tarn/internal/apigateway"
	apigatewayv1svc "github.com/aircwo-systems/tarn/internal/apigatewayv1"
	cognitosvc "github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/collection"
	"github.com/aircwo-systems/tarn/internal/config"
	dynamodbsvc "github.com/aircwo-systems/tarn/internal/dynamodb"
	ecssvc "github.com/aircwo-systems/tarn/internal/ecs"
	eventbridgesvc "github.com/aircwo-systems/tarn/internal/eventbridge"
	eventsourcesvc "github.com/aircwo-systems/tarn/internal/eventsource"
	infrasvc "github.com/aircwo-systems/tarn/internal/infrastructure"
	kmssvc "github.com/aircwo-systems/tarn/internal/kms"
	lambdasvc "github.com/aircwo-systems/tarn/internal/lambda"
	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	"github.com/aircwo-systems/tarn/internal/openapi"
	pipessvc "github.com/aircwo-systems/tarn/internal/pipes"
	"github.com/aircwo-systems/tarn/internal/redisviewer"
	s3svc "github.com/aircwo-systems/tarn/internal/s3"
	secretssvc "github.com/aircwo-systems/tarn/internal/secrets"
	snssvc "github.com/aircwo-systems/tarn/internal/sns"
	sqssvc "github.com/aircwo-systems/tarn/internal/sqs"
	stepfunctionssvc "github.com/aircwo-systems/tarn/internal/stepfunctions"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

// Handler serves JSON endpoints used by the dashboard UI.
type Handler struct {
	cfg           *config.Config
	apigw         *apigatewaysvc.Service
	apigwv1       *apigatewayv1svc.Service
	lambda        *lambdasvc.Service
	logs          *logssvc.Service
	s3            *s3svc.Service
	sqs           *sqssvc.Service
	sns           *snssvc.Service
	dynamodb      *dynamodbsvc.Service
	secrets       *secretssvc.Service
	cognito       *cognitosvc.Service
	kms           *kmssvc.Service
	infra         *infrasvc.Service
	esm           *eventsourcesvc.Service
	eventbridge   *eventbridgesvc.Service
	pipes         *pipessvc.Service
	stepfunctions *stepfunctionssvc.Service
	ecs           *ecssvc.Service
	traceStore    *tracesvc.Store
	redisViewer   *redisviewer.Service
	taskRunner    types.TaskRunner

	eventExamplesCache eventExampleCache
	overview           overviewCache
}

func NewHandler(cfg *config.Config, apigw *apigatewaysvc.Service, apigwv1 *apigatewayv1svc.Service, lambda *lambdasvc.Service, logs *logssvc.Service, sqs *sqssvc.Service, sns *snssvc.Service, dynamodb *dynamodbsvc.Service, secrets *secretssvc.Service, infra *infrasvc.Service, s3 *s3svc.Service, esm *eventsourcesvc.Service, eventbridge *eventbridgesvc.Service, stepfunctions *stepfunctionssvc.Service, traceStore *tracesvc.Store) *Handler {
	return &Handler{
		cfg: cfg, apigw: apigw, apigwv1: apigwv1, lambda: lambda, logs: logs,
		s3: s3, sqs: sqs, sns: sns, dynamodb: dynamodb, secrets: secrets,
		infra: infra, esm: esm, eventbridge: eventbridge, stepfunctions: stepfunctions, traceStore: traceStore,
	}
}

func (h *Handler) SetECSService(svc *ecssvc.Service)         { h.ecs = svc }
func (h *Handler) SetCognitoService(svc *cognitosvc.Service) { h.cognito = svc }
func (h *Handler) SetKMSService(svc *kmssvc.Service)         { h.kms = svc }
func (h *Handler) SetPipesService(svc *pipessvc.Service)     { h.pipes = svc }
func (h *Handler) SetRedisViewer(svc *redisviewer.Service)   { h.redisViewer = svc }
func (h *Handler) SetECSTaskRunner(runner types.TaskRunner)  { h.taskRunner = runner }

type overviewResponse struct {
	Status              string                   `json:"status"`
	Timestamp           time.Time                `json:"timestamp"`
	Services            []string                 `json:"services"`
	Config              overviewConfig           `json:"config"`
	Counts              overviewCounts           `json:"counts"`
	Gateways            []gatewaySummary         `json:"gateways"`
	Functions           []functionSummary        `json:"functions"`
	Queues              []queueSummary           `json:"queues"`
	Topics              []topicSummary           `json:"topics"`
	Subscriptions       []subscriptionSummary    `json:"subscriptions"`
	Secrets             []secretSummary          `json:"secrets"`
	Buckets             []s3BucketSummary        `json:"buckets"`
	DynamoDBTables      []dynamodbTableSummary   `json:"dynamodbTables,omitempty"`
	DynamoDBStreams     []dynamodbStreamSummary  `json:"dynamodbStreams,omitempty"`
	EventSourceMappings []esmSummary             `json:"eventSourceMappings"`
	EventBridgeRules    []eventBridgeRuleSummary `json:"eventBridgeRules,omitempty"`
	EventBuses          []eventBusSummary        `json:"eventBuses,omitempty"`
	EventBridgePipes    []pipeSummary            `json:"eventBridgePipes,omitempty"`
	StateMachines       []stateMachineSummary    `json:"stateMachines,omitempty"`
	CognitoPools        []cognitosvc.PoolSummary `json:"cognitoPools,omitempty"`
	KMSKeys             []kmsKeySummary          `json:"kmsKeys,omitempty"`
	ECS                 *ecsOverview             `json:"ecs,omitempty"`
	Infrastructure      []infrasvc.ProbeResult   `json:"infrastructure"`
	Connections         []infraConnection        `json:"connections,omitempty"`
	RecentTraces        []*tracesvc.Trace        `json:"recentTraces,omitempty"`
	Warnings            []string                 `json:"warnings,omitempty"`
}

type ecsOverview struct {
	Clusters        []ecsClusterSummary        `json:"clusters"`
	Services        []ecsServiceSummary        `json:"services"`
	Tasks           []ecsTaskSummary           `json:"tasks"`
	TaskDefinitions []ecsTaskDefinitionSummary `json:"taskDefinitions"`
}

type ecsClusterSummary struct {
	Name           string `json:"name"`
	Arn            string `json:"arn"`
	Status         string `json:"status"`
	RunningTasks   int    `json:"runningTasks"`
	PendingTasks   int    `json:"pendingTasks"`
	ActiveServices int    `json:"activeServices"`
}

type ecsServiceSummary struct {
	Name              string `json:"name"`
	Arn               string `json:"arn"`
	ClusterArn        string `json:"clusterArn"`
	TaskDefinitionArn string `json:"taskDefinitionArn"`
	DesiredCount      int    `json:"desiredCount"`
	RunningCount      int    `json:"runningCount"`
	PendingCount      int    `json:"pendingCount"`
	Status            string `json:"status"`
	LaunchType        string `json:"launchType,omitempty"`
	ProxyURL          string `json:"proxyUrl,omitempty"`
}

type ecsTaskSummary struct {
	Arn               string                    `json:"arn"`
	ClusterArn        string                    `json:"clusterArn"`
	TaskDefinitionArn string                    `json:"taskDefinitionArn"`
	Group             string                    `json:"group,omitempty"`
	LaunchType        string                    `json:"launchType,omitempty"`
	LastStatus        string                    `json:"lastStatus"`
	DesiredStatus     string                    `json:"desiredStatus"`
	StartedAt         *time.Time                `json:"startedAt,omitempty"`
	StoppedAt         *time.Time                `json:"stoppedAt,omitempty"`
	StoppedReason     string                    `json:"stoppedReason,omitempty"`
	StopCode          string                    `json:"stopCode,omitempty"`
	HealthStatus      string                    `json:"healthStatus,omitempty"`
	Containers        []ecsTaskContainerSummary `json:"containers,omitempty"`
}

type ecsTaskContainerSummary struct {
	Name            string                     `json:"name"`
	LastStatus      string                     `json:"lastStatus"`
	ExitCode        *int64                     `json:"exitCode,omitempty"`
	Reason          string                     `json:"reason,omitempty"`
	HealthStatus    string                     `json:"healthStatus,omitempty"`
	NetworkBindings []ecsNetworkBindingSummary `json:"networkBindings,omitempty"`
}

type ecsNetworkBindingSummary struct {
	ContainerPort int    `json:"containerPort"`
	HostPort      int    `json:"hostPort"`
	Protocol      string `json:"protocol,omitempty"`
	BindIP        string `json:"bindIP,omitempty"`
}

type ecsTaskDefinitionSummary struct {
	Arn               string `json:"arn"`
	TaskDefinitionArn string `json:"taskDefinitionArn"`
	Name              string `json:"name"`
	Family            string `json:"family"`
	Revision          int    `json:"revision"`
	Status            string `json:"status"`
}

type ecsRefIntegration struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	Arn               string `json:"arn"`
	ClusterArn        string `json:"clusterArn,omitempty"`
	ClusterName       string `json:"clusterName,omitempty"`
	TaskDefinitionArn string `json:"taskDefinitionArn"`
	ContainerName     string `json:"containerName"`
	EnvKey            string `json:"envKey"`
	MatchType         string `json:"matchType,omitempty"`
	Status            string `json:"status"`
	DesiredCount      int    `json:"desiredCount,omitempty"`
	RunningCount      int    `json:"runningCount,omitempty"`
	LogGroup          string `json:"logGroup,omitempty"`
}

type ecsEnvMatch struct {
	envKey    string
	matchType string
}

type overviewConfig struct {
	Region             string `json:"region"`
	AccountID          string `json:"accountId"`
	Endpoint           string `json:"endpoint"`
	DataDir            string `json:"dataDir"`
	UIEnabled          bool   `json:"uiEnabled"`
	RedisViewerEnabled bool   `json:"redisViewerEnabled"`
	Version            string `json:"version"`
}

type overviewCounts struct {
	Gateways            int `json:"gateways"`
	Functions           int `json:"functions"`
	Queues              int `json:"queues"`
	Topics              int `json:"topics"`
	Subscriptions       int `json:"subscriptions"`
	Secrets             int `json:"secrets"`
	Buckets             int `json:"buckets"`
	DynamoDBTables      int `json:"dynamodbTables"`
	DynamoDBStreams     int `json:"dynamodbStreams"`
	LogGroups           int `json:"logGroups"`
	EventSourceMappings int `json:"eventSourceMappings"`
	EventBridgeRules    int `json:"eventBridgeRules"`
	EventBridgePipes    int `json:"eventBridgePipes"`
	StateMachines       int `json:"stateMachines"`
	CognitoPools        int `json:"cognitoPools"`
	KMSKeys             int `json:"kmsKeys"`
}

type kmsKeySummary struct {
	kmssvc.KeySummary
	UsedBy []kmsKeyReference `json:"usedBy"`
}

type kmsKeyReference struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	ID    string `json:"id,omitempty"`
	Field string `json:"field"`
	Tab   string `json:"tab"`
}

const maxOverviewExecutions = 50

type stateMachineEventSummary struct {
	ID        int64          `json:"id"`
	Type      string         `json:"type"`
	Timestamp string         `json:"timestamp,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

type stateMachineExecutionSummary struct {
	Arn       string                     `json:"arn"`
	Name      string                     `json:"name"`
	Status    string                     `json:"status"`
	StartDate string                     `json:"startDate,omitempty"`
	StopDate  string                     `json:"stopDate,omitempty"`
	Output    string                     `json:"output,omitempty"`
	Error     string                     `json:"error,omitempty"`
	Cause     string                     `json:"cause,omitempty"`
	TraceID   string                     `json:"traceId,omitempty"`
	Events    []stateMachineEventSummary `json:"events,omitempty"`
}

type stateMachineSummary struct {
	Name       string                         `json:"name"`
	Arn        string                         `json:"arn"`
	Type       string                         `json:"type"`
	Status     string                         `json:"status"`
	RoleArn    string                         `json:"roleArn,omitempty"`
	Definition string                         `json:"definition,omitempty"`
	CreatedAt  string                         `json:"createdAt,omitempty"`
	Tags       map[string]string              `json:"tags,omitempty"`
	Executions []stateMachineExecutionSummary `json:"executions,omitempty"`
}

type esmSummary struct {
	EventSourceArn string                `json:"eventSourceArn"`
	SourceType     string                `json:"sourceType,omitempty"`
	SourceName     string                `json:"sourceName,omitempty"`
	UUID           string                `json:"uuid"`
	QueueName      string                `json:"queueName"`
	FunctionName   string                `json:"functionName"`
	BatchSize      int                   `json:"batchSize"`
	State          string                `json:"state"`
	LastResult     string                `json:"lastResult,omitempty"`
	FilterCriteria *types.FilterCriteria `json:"filterCriteria,omitempty"`
}

type eventBridgeTargetSummary struct {
	ID             string            `json:"id"`
	Arn            string            `json:"arn"`
	LastResult     string            `json:"lastResult,omitempty"`
	LastInvokedAt  *time.Time        `json:"lastInvokedAt,omitempty"`
	RoleArn        string            `json:"roleArn,omitempty"`
	Input          string            `json:"input,omitempty"`
	InputPath      string            `json:"inputPath,omitempty"`
	InputPathsMap  map[string]string `json:"inputPathsMap,omitempty"`
	InputTemplate  string            `json:"inputTemplate,omitempty"`
	TaskDefinition string            `json:"taskDefinition,omitempty"`
	MessageGroupID string            `json:"messageGroupId,omitempty"`
	DeadLetterArn  string            `json:"deadLetterArn,omitempty"`
}

type eventBusSummary struct {
	Name        string            `json:"name"`
	Arn         string            `json:"arn"`
	Description string            `json:"description,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
}

type pipeSummary struct {
	Name              string            `json:"name"`
	Arn               string            `json:"arn"`
	Description       string            `json:"description,omitempty"`
	DesiredState      string            `json:"desiredState"`
	CurrentState      string            `json:"currentState"`
	StateReason       string            `json:"stateReason,omitempty"`
	Source            string            `json:"source"`
	SourceTable       string            `json:"sourceTable,omitempty"`
	StartingPosition  string            `json:"startingPosition,omitempty"`
	BatchSize         int               `json:"batchSize"`
	MaxBatchingWindow int               `json:"maxBatchingWindow"`
	FilterPatterns    []string          `json:"filterPatterns,omitempty"`
	Enrichment        string            `json:"enrichment,omitempty"`
	Target            string            `json:"target"`
	TargetBus         string            `json:"targetBus,omitempty"`
	TargetSource      string            `json:"targetSource,omitempty"`
	TargetDetailType  string            `json:"targetDetailType,omitempty"`
	InputTemplate     string            `json:"inputTemplate,omitempty"`
	DeadLetterArn     string            `json:"deadLetterArn,omitempty"`
	LogLevel          string            `json:"logLevel,omitempty"`
	LogGroup          string            `json:"logGroup,omitempty"`
	ReceivedCount     int64             `json:"receivedCount"`
	FilteredCount     int64             `json:"filteredCount"`
	DeliveredCount    int64             `json:"deliveredCount"`
	FailedCount       int64             `json:"failedCount"`
	LastError         string            `json:"lastError,omitempty"`
	LastDeliveredAt   *time.Time        `json:"lastDeliveredAt,omitempty"`
	CreationTime      time.Time         `json:"creationTime"`
	LastModifiedTime  time.Time         `json:"lastModifiedTime"`
	Tags              map[string]string `json:"tags,omitempty"`
}

type eventBridgeRuleSummary struct {
	Name               string                     `json:"name"`
	Arn                string                     `json:"arn"`
	EventBusName       string                     `json:"eventBusName,omitempty"`
	ScheduleExpression string                     `json:"scheduleExpression"`
	EventPattern       string                     `json:"eventPattern,omitempty"`
	State              string                     `json:"state"`
	Description        string                     `json:"description,omitempty"`
	LastRunAt          *time.Time                 `json:"lastRunAt,omitempty"`
	NextRunAt          *time.Time                 `json:"nextRunAt,omitempty"`
	LastResult         string                     `json:"lastResult,omitempty"`
	Targets            []eventBridgeTargetSummary `json:"targets,omitempty"`
}

type s3BucketSummary struct {
	Name             string                  `json:"name"`
	Objects          int                     `json:"objects"`
	TotalSize        int64                   `json:"totalSize"`
	CreatedDate      time.Time               `json:"createdDate"`
	HasNotifications bool                    `json:"hasNotifications,omitempty"`
	PreviewObjects   []s3BucketObjectPreview `json:"previewObjects,omitempty"`
}

type s3BucketObjectPreview struct {
	Key          string    `json:"key"`
	Size         int64     `json:"size"`
	LastModified time.Time `json:"lastModified"`
	ContentType  string    `json:"contentType"`
}

type dynamodbTableSummary struct {
	Name              string    `json:"name"`
	Arn               string    `json:"arn"`
	Status            string    `json:"status"`
	CreatedDate       time.Time `json:"createdDate"`
	BillingMode       string    `json:"billingMode,omitempty"`
	ItemCount         int64     `json:"itemCount"`
	KeySchema         string    `json:"keySchema"`
	LocalIndexes      int       `json:"localIndexes"`
	GlobalIndexes     int       `json:"globalIndexes"`
	StreamEnabled     bool      `json:"streamEnabled"`
	StreamArn         string    `json:"streamArn,omitempty"`
	StreamViewType    string    `json:"streamViewType,omitempty"`
	LatestStreamLabel string    `json:"latestStreamLabel,omitempty"`
}

type dynamodbStreamSummary struct {
	TableName    string    `json:"tableName"`
	StreamArn    string    `json:"streamArn"`
	StreamLabel  string    `json:"streamLabel"`
	StreamStatus string    `json:"streamStatus"`
	StreamView   string    `json:"streamViewType"`
	CreatedDate  time.Time `json:"createdDate"`
	ShardCount   int       `json:"shardCount"`
}

type routeDetailSummary struct {
	RouteKey            string            `json:"routeKey"`
	Method              string            `json:"method,omitempty"`
	Path                string            `json:"path,omitempty"`
	IntegrationType     string            `json:"integrationType,omitempty"`
	IntegrationTarget   string            `json:"integrationTarget,omitempty"`
	RequestTemplates    map[string]string `json:"requestTemplates,omitempty"`
	RequestParameters   map[string]string `json:"requestParameters,omitempty"`
	MethodRequestParams map[string]bool   `json:"methodRequestParams,omitempty"`
	BodyExample         json.RawMessage   `json:"bodyExample,omitempty"`
}

type gatewaySummary struct {
	APIID        string               `json:"apiId"`
	Name         string               `json:"name"`
	Description  string               `json:"description,omitempty"`
	ProtocolType string               `json:"protocolType"`
	Version      string               `json:"version"`
	Arn          string               `json:"arn"`
	ApiEndpoint  string               `json:"apiEndpoint"`
	DefaultStage string               `json:"defaultStage"`
	InvokeURL    string               `json:"invokeUrl"`
	Routes       int                  `json:"routes"`
	Integrations int                  `json:"integrations"`
	Stages       int                  `json:"stages"`
	Tags         map[string]string    `json:"tags,omitempty"`
	TagCount     int                  `json:"tagCount"`
	RouteKeys    []string             `json:"routeKeys,omitempty"`
	RouteDetails []routeDetailSummary `json:"routeDetails,omitempty"`
}

type functionSummary struct {
	Name              string            `json:"name"`
	Arn               string            `json:"arn"`
	Runtime           string            `json:"runtime"`
	State             string            `json:"state"`
	TimeoutSec        int               `json:"timeoutSec"`
	MemoryMB          int               `json:"memoryMB"`
	CodeSize          int64             `json:"codeSize"`
	MessagesProcessed int64             `json:"messagesProcessed"`
	Invocations       int64             `json:"invocations"`
	LastInvokedAt     *time.Time        `json:"lastInvokedAt,omitempty"`
	Version           string            `json:"version"`
	LastModified      time.Time         `json:"lastModified"`
	Layers            int               `json:"layers"`
	Tags              map[string]string `json:"tags,omitempty"`
	TagCount          int               `json:"tagCount"`
	EnvironmentKeys   []string          `json:"environmentKeys"`
	KMSKeyArn         string            `json:"kmsKeyArn,omitempty"`
}

type infraConnection struct {
	SourceFunction string                `json:"sourceFunction"`
	TargetID       string                `json:"targetId"`
	TargetName     string                `json:"targetName"`
	TargetKind     string                `json:"targetKind"`
	TargetHost     string                `json:"targetHost"`
	TargetPort     int                   `json:"targetPort"`
	Evidence       string                `json:"evidence"`
	Source         string                `json:"source"`
	FilterCriteria *types.FilterCriteria `json:"filterCriteria,omitempty"`
}

type queueSummary struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	Arn                string            `json:"arn"`
	FIFO               bool              `json:"fifo"`
	VisibilitySec      int               `json:"visibilitySec"`
	WaitTimeSec        int               `json:"waitTimeSec"`
	ApproxVisible      int               `json:"approxVisible"`
	ApproxInFlight     int               `json:"approxInFlight"`
	ApproxDelayed      int               `json:"approxDelayed"`
	ApproxStale        int               `json:"approxStale"`
	ProcessedCount     int64             `json:"processedCount"`
	CreatedTimestamp   int64             `json:"createdTimestamp"`
	DLQName            string            `json:"dlqName,omitempty"`
	MaxReceiveCount    int               `json:"maxReceiveCount,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	TagCount           int               `json:"tagCount"`
	RecentMessages     []queueMessage    `json:"recentMessages,omitempty"`
	DisruptEnabled     bool              `json:"disruptEnabled"`
	DisruptFailureRate int               `json:"disruptFailureRate,omitempty"`
	DisruptCode        string            `json:"disruptCode,omitempty"`
}

type topicSummary struct {
	Name             string            `json:"name"`
	Arn              string            `json:"arn"`
	FIFO             bool              `json:"fifo"`
	Subscriptions    int               `json:"subscriptions"`
	CreatedTimestamp int64             `json:"createdTimestamp"`
	Tags             map[string]string `json:"tags,omitempty"`
	TagCount         int               `json:"tagCount"`
}

type subscriptionSummary struct {
	SubscriptionArn    string `json:"subscriptionArn"`
	TopicArn           string `json:"topicArn"`
	TopicName          string `json:"topicName"`
	Protocol           string `json:"protocol"`
	Endpoint           string `json:"endpoint"`
	RawMessageDelivery bool   `json:"rawMessageDelivery"`
	FilterPolicy       string `json:"filterPolicy,omitempty"`
	FilterPolicyScope  string `json:"filterPolicyScope,omitempty"`
}

type queueMessage struct {
	ID           string `json:"id"`
	Body         string `json:"body"`
	State        string `json:"state"`
	SentAt       int64  `json:"sentAt"`
	ReceiveCount int    `json:"receiveCount"`
	RetryCount   int    `json:"retryCount,omitempty"`
}

type secretSummary struct {
	Name            string            `json:"name"`
	Arn             string            `json:"arn"`
	Description     string            `json:"description,omitempty"`
	VersionID       string            `json:"versionId"`
	Tags            map[string]string `json:"tags,omitempty"`
	TagCount        int               `json:"tagCount"`
	CreatedDate     time.Time         `json:"createdDate"`
	LastChangedDate time.Time         `json:"lastChangedDate"`
	KmsKeyID        string            `json:"kmsKeyId,omitempty"`
}

type userServicesPayload struct {
	Services []infrasvc.UserTarget `json:"services"`
}

func pickBodyExample(events map[string]json.RawMessage, method string) json.RawMessage {
	if len(events) == 0 {
		return nil
	}
	lm := strings.ToLower(method)
	parseProxy := func(data json.RawMessage) (string, json.RawMessage) {
		var p struct {
			HTTPMethod string          `json:"httpMethod"`
			Body       json.RawMessage `json:"body"`
		}
		if json.Unmarshal(data, &p) != nil || p.HTTPMethod == "" {
			return "", nil
		}
		if !strings.EqualFold(p.HTTPMethod, method) || len(p.Body) == 0 {
			return p.HTTPMethod, nil
		}
		var s string
		if json.Unmarshal(p.Body, &s) == nil && json.Valid([]byte(s)) {
			return p.HTTPMethod, json.RawMessage(s)
		}
		if json.Valid(p.Body) {
			return p.HTTPMethod, p.Body
		}
		return p.HTTPMethod, nil
	}

	var proxyHit, plainHit json.RawMessage
	for name, data := range events {
		hm, body := parseProxy(data)
		if strings.HasPrefix(strings.ToLower(name), lm) {
			if body != nil {
				return body
			}
			if hm == "" {
				return data
			}
		}
		if proxyHit == nil && body != nil {
			proxyHit = body
		}
		if plainHit == nil && hm == "" {
			plainHit = data
		}
	}
	if proxyHit != nil {
		return proxyHit
	}
	return plainHit
}

// ResourceCounts returns how many of each resource kind the account holds.
func (h *Handler) ResourceCounts() map[string]int {
	counts := map[string]int{}
	add := func(kind string, n int) {
		if n > 0 {
			counts[kind] += n
		}
	}
	if h.lambda != nil {
		if fns, err := h.lambda.ListFunctions(); err == nil {
			add("functions", len(fns))
		}
	}
	if h.sqs != nil {
		add("queues", len(h.sqs.ListQueues("")))
	}
	if h.sns != nil {
		add("topics", len(h.sns.ListTopics()))
	}
	if h.s3 != nil {
		add("buckets", len(h.s3.ListBuckets()))
	}
	if h.dynamodb != nil {
		if names, _, err := h.dynamodb.ListTables(1000, ""); err == nil {
			add("tables", len(names))
		}
	}
	if h.secrets != nil {
		add("secrets", len(h.secrets.ListSecrets()))
	}
	if h.cognito != nil {
		add("userPools", h.cognito.PoolCount())
	}
	if h.stepfunctions != nil {
		add("stateMachines", len(h.stepfunctions.ListStateMachines()))
	}
	if h.eventbridge != nil {
		add("rules", len(h.eventbridge.AllRules()))
	}
	if h.apigw != nil {
		add("apis", len(h.apigw.ListAPIs()))
	}
	if h.apigwv1 != nil {
		add("apis", len(h.apigwv1.ListAPIs()))
	}
	if h.ecs != nil {
		if out, err := h.ecs.ListClusters(&types.ListClustersInput{}); err == nil && out != nil {
			n := 0
			for _, arn := range out.ClusterArns {
				if !strings.HasSuffix(arn, "/default") {
					n++
				}
			}
			add("clusters", n)
		}
	}
	return counts
}

const overviewCacheWindow = 1500 * time.Millisecond

type overviewCache struct {
	mu        sync.Mutex
	body      []byte
	etag      string
	computed  time.Time
	computing bool
	waiters   chan struct{}
}

func (c *overviewCache) serve(w http.ResponseWriter, r *http.Request, build func() ([]byte, error)) {
	c.mu.Lock()
	if c.body != nil && time.Since(c.computed) < overviewCacheWindow {
		body, etag := c.body, c.etag
		c.mu.Unlock()
		writeOverviewBody(w, r, body, etag)
		return
	}
	if c.computing {
		wait := c.waiters
		c.mu.Unlock()
		select {
		case <-wait:
		case <-r.Context().Done():
			return
		}
		c.mu.Lock()
		body, etag := c.body, c.etag
		fresh := c.body != nil && time.Since(c.computed) < overviewCacheWindow
		c.mu.Unlock()
		if fresh {
			writeOverviewBody(w, r, body, etag)
			return
		}
		c.mu.Lock()
	}
	c.computing = true
	c.waiters = make(chan struct{})
	wait := c.waiters
	c.mu.Unlock()

	body, err := build()

	c.mu.Lock()
	if err == nil {
		c.body, c.etag, c.computed = body, overviewETag(body), time.Now()
	}
	etag := c.etag
	c.computing = false
	close(wait)
	c.mu.Unlock()

	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to build overview")
		return
	}
	writeOverviewBody(w, r, body, etag)
}

func overviewETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func writeOverviewBody(w http.ResponseWriter, r *http.Request, body []byte, etag string) {
	w.Header().Set("Content-Type", awsproto.ContentJSON)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if etag != "" && r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// Overview returns a dashboard-friendly snapshot of current resources.
func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	h.overview.serve(w, r, h.buildOverview)
}

func (h *Handler) buildOverview() ([]byte, error) {
	functions, err := h.lambda.ListFunctions()
	if err != nil {
		return nil, err
	}
	queues, secrets, buckets, logGroups := h.sqs.ListQueues(""), h.secrets.ListSecrets(), h.s3.ListBuckets(), h.logs.ListGroups()
	var topics []*types.SNSTopic
	var subscriptions []*types.SNSSubscription
	if h.sns != nil {
		topics, subscriptions = h.sns.ListTopics(), h.sns.ListSubscriptions()
	}
	infraResults := []infrasvc.ProbeResult{}
	if h.infra != nil {
		infraResults = h.infra.ResultsForAccount(h.cfg.AccountID)
	}
	dynamoTables, dynamoStreams, dynamoRawTables, dynamoWarnings := h.listDynamoOverview()
	var esmMappings []*types.EventSourceMapping
	if h.esm != nil {
		esmMappings = h.esm.ListMappings("", "")
	}
	var eventBridgeRules []*types.EventBridgeRule
	var eventBuses []*types.EventBridgeEventBus
	if h.eventbridge != nil {
		eventBridgeRules, eventBuses = h.eventbridge.AllRules(), h.eventbridge.CustomEventBuses()
	}
	var eventBridgePipes []*types.Pipe
	if h.pipes != nil {
		eventBridgePipes = h.pipes.AllPipes()
	}
	var stateMachines []*types.StateMachine
	if h.stepfunctions != nil {
		stateMachines = h.stepfunctions.ListStateMachines()
	}
	ecsData := h.listECSOverview()
	var cognitoPools []cognitosvc.PoolSummary
	if h.cognito != nil {
		cognitoPools = h.cognito.PoolSummaries()
	}
	services := []string{"apigateway", "apigatewayv2", "lambda", "s3", "sqs", "sns", "dynamodb", "secretsmanager", "eventsource", "eventbridge", "pipes", "stepfunctions", "cognito-idp", "kms"}
	if ecsData != nil {
		services = append(services, "ecs")
	}

	gatewaySummaries, gatewayConns, gatewayWarnings := h.collectGateways(codeSHAs(functions))
	if gatewaySummaries == nil {
		gatewaySummaries = []gatewaySummary{}
	}
	conns := append(inferInfraConnections(functions, infraResults, h.secretValueLookup(secrets)), inferDynamoTableConnections(functions, dynamoRawTables)...)
	conns = append(conns, gatewayConns...)
	warnings := append(dynamoWarnings, gatewayWarnings...)

	resp := overviewResponse{
		Status: "running", Timestamp: time.Now().UTC(), Services: services,
		Config: overviewConfig{
			Region: h.cfg.Region, AccountID: h.cfg.AccountID, Endpoint: h.cfg.Endpoint(),
			DataDir: h.cfg.DataDir, UIEnabled: h.cfg.UIEnabled, RedisViewerEnabled: h.redisViewerEnabled(), Version: h.cfg.Version,
		},
		Counts: overviewCounts{
			Gateways: len(gatewaySummaries), Functions: len(functions), Queues: len(queues),
			Topics: len(topics), Subscriptions: len(subscriptions), Secrets: len(secrets),
			Buckets: len(buckets), DynamoDBTables: len(dynamoTables), DynamoDBStreams: len(dynamoStreams),
			LogGroups: len(logGroups), EventSourceMappings: len(esmMappings),
			EventBridgeRules: len(eventBridgeRules), EventBridgePipes: len(eventBridgePipes), StateMachines: len(stateMachines), CognitoPools: len(cognitoPools),
		},
		Gateways: gatewaySummaries, Functions: make([]functionSummary, 0, len(functions)),
		Queues: make([]queueSummary, 0, len(queues)), Topics: make([]topicSummary, 0, len(topics)),
		Subscriptions: make([]subscriptionSummary, 0, len(subscriptions)), Secrets: make([]secretSummary, 0, len(secrets)),
		Buckets: make([]s3BucketSummary, 0, len(buckets)), DynamoDBTables: dynamoTables, DynamoDBStreams: dynamoStreams,
		EventSourceMappings: make([]esmSummary, 0, len(esmMappings)), EventBridgeRules: make([]eventBridgeRuleSummary, 0, len(eventBridgeRules)),
		StateMachines: make([]stateMachineSummary, 0, len(stateMachines)), CognitoPools: cognitoPools,
		ECS: ecsData, Infrastructure: infraResults, Connections: conns, RecentTraces: h.recentTraces(), Warnings: warnings,
	}

	for _, m := range esmMappings {
		srcType, srcName := normalizeEventSourceType(m), eventSourceDisplayName(m)
		resp.EventSourceMappings = append(resp.EventSourceMappings, esmSummary{
			EventSourceArn: m.EventSourceArn, SourceType: srcType, SourceName: srcName, UUID: m.UUID,
			QueueName: m.QueueName, FunctionName: m.FunctionName, BatchSize: m.BatchSize,
			State: m.State, LastResult: m.LastProcessingResult, FilterCriteria: m.FilterCriteria,
		})
		kind, srcFn := "sqs-lambda", m.QueueName
		if srcType == "dynamodb-stream" {
			kind, srcFn = "dynamodb-stream-lambda", srcName
		}
		c := makeConn(srcFn, m.FunctionName, m.FunctionName, kind, "esm", m.UUID)
		c.FilterCriteria = m.FilterCriteria
		resp.Connections = append(resp.Connections, c)
	}

	for _, rule := range eventBridgeRules {
		targets := make([]eventBridgeTargetSummary, 0, len(rule.Targets))
		for _, target := range rule.Targets {
			s := eventBridgeTargetSummary{
				ID: target.ID, Arn: target.Arn, LastResult: target.LastResult, LastInvokedAt: target.LastInvokedAt,
				RoleArn: target.RoleArn, Input: target.Input, InputPath: target.InputPath,
			}
			if target.InputTransformer != nil {
				s.InputPathsMap, s.InputTemplate = target.InputTransformer.InputPathsMap, target.InputTransformer.InputTemplate
			}
			if target.EcsParameters != nil {
				s.TaskDefinition = target.EcsParameters.TaskDefinitionArn
			}
			if target.SqsParameters != nil {
				s.MessageGroupID = target.SqsParameters.MessageGroupId
			}
			if target.DeadLetterConfig != nil {
				s.DeadLetterArn = target.DeadLetterConfig.Arn
			}
			targets = append(targets, s)
			targetName, connKind := lambdaNameFromARNOrName(target.Arn), "eventbridge-lambda"
			if qName, ok := sqsQueueNameFromARN(target.Arn); ok {
				targetName, connKind = qName, "eventbridge-sqs"
			}
			resp.Connections = append(resp.Connections, makeConn(rule.Name, targetName, targetName, connKind, "rule-target", target.ID))
		}
		resp.EventBridgeRules = append(resp.EventBridgeRules, eventBridgeRuleSummary{
			Name: rule.Name, Arn: rule.Arn, EventBusName: cmp.Or(rule.EventBusName, "default"),
			ScheduleExpression: rule.ScheduleExpression, EventPattern: rule.EventPattern, State: rule.State,
			Description: rule.Description, LastRunAt: rule.LastRunAt, NextRunAt: rule.NextRunAt, LastResult: rule.LastResult, Targets: targets,
		})
	}
	slices.SortStableFunc(resp.EventBridgeRules, func(a, b eventBridgeRuleSummary) int { return cmp.Compare(a.Name, b.Name) })
	for _, bus := range eventBuses {
		resp.EventBuses = append(resp.EventBuses, eventBusSummary{Name: bus.Name, Arn: bus.Arn, Description: bus.Description, Tags: bus.Tags})
	}
	for _, p := range eventBridgePipes {
		ps := buildPipeSummary(p)
		resp.EventBridgePipes = append(resp.EventBridgePipes, ps)
		if ps.SourceTable != "" {
			c := makeConn(ps.SourceTable, p.Name, p.Name, "dynamodb-pipe", "pipe-source", p.Name)
			if p.SourceParameters != nil {
				c.FilterCriteria = p.SourceParameters.FilterCriteria
			}
			resp.Connections = append(resp.Connections, c)
		}
		if p.Enrichment != "" {
			fnName := lambdaNameFromARNOrName(p.Enrichment)
			resp.Connections = append(resp.Connections, makeConn(p.Name, fnName, fnName, "pipe-lambda", "pipe-enrichment", p.Name))
		}
		if ps.TargetBus != "" {
			matchedRules := 0
			for _, rule := range resp.EventBridgeRules {
				if cmp.Or(rule.EventBusName, "default") == ps.TargetBus {
					resp.Connections = append(resp.Connections, makeConn(p.Name, rule.Name, rule.Name, "pipe-eventbridge", "pipe-target", ps.TargetBus))
					matchedRules++
				}
			}
			if matchedRules == 0 {
				resp.Connections = append(resp.Connections, makeConn(p.Name, ps.TargetBus, ps.TargetBus, "pipe-eventbus", "pipe-target", ps.TargetBus))
			}
		}
	}

	for _, sm := range stateMachines {
		var execs []stateMachineExecutionSummary
		if h.stepfunctions != nil {
			list, _ := h.stepfunctions.ListExecutions(sm.Arn, "", maxOverviewExecutions)
			execs = make([]stateMachineExecutionSummary, 0, len(list))
			for _, ex := range list {
				summary := stateMachineExecutionSummary{
					Arn: ex.Arn, Name: ex.Name, Status: ex.Status, StartDate: ex.StartDate.UTC().Format(time.RFC3339),
					Output: ex.Output, Error: ex.Error, Cause: ex.Cause, TraceID: ex.TraceID,
					Events: make([]stateMachineEventSummary, 0, len(ex.History)),
				}
				if ex.StopDate != nil {
					summary.StopDate = ex.StopDate.UTC().Format(time.RFC3339)
				}
				for _, evt := range ex.History {
					summary.Events = append(summary.Events, stateMachineEventSummary{
						ID: evt.ID, Type: evt.Type, Timestamp: evt.Timestamp.UTC().Format(time.RFC3339), Details: evt.Details,
					})
				}
				execs = append(execs, summary)
			}
		}
		resp.StateMachines = append(resp.StateMachines, stateMachineSummary{
			Name: sm.Name, Arn: sm.Arn, Type: sm.Type, Status: sm.Status, RoleArn: sm.RoleArn,
			Definition: sm.Definition, CreatedAt: sm.CreatedAt.UTC().Format(time.RFC3339), Tags: sm.Tags, Executions: execs,
		})
	}
	slices.SortFunc(resp.StateMachines, func(a, b stateMachineSummary) int { return cmp.Compare(a.Name, b.Name) })

	for _, fn := range functions {
		metrics := h.lambda.GetFunctionMetrics(fn.FunctionName)
		var lastInvokedAt *time.Time
		if !metrics.LastInvokedAt.IsZero() {
			t := metrics.LastInvokedAt
			lastInvokedAt = &t
		}
		resp.Functions = append(resp.Functions, functionSummary{
			Name: fn.FunctionName, Arn: fn.FunctionArn, Runtime: string(fn.Runtime), State: string(fn.State),
			TimeoutSec: fn.Timeout, MemoryMB: fn.MemorySize, CodeSize: fn.CodeSize,
			MessagesProcessed: metrics.MessagesProcessed, Invocations: metrics.Invocations, LastInvokedAt: lastInvokedAt,
			Version: fn.Version, LastModified: fn.LastModified, Layers: len(fn.Layers),
			Tags: cloneStringMap(fn.Tags), TagCount: len(fn.Tags), EnvironmentKeys: sortedMapKeys(fn.Environment), KMSKeyArn: fn.KMSKeyArn,
		})
	}
	slices.SortFunc(resp.Functions, func(a, b functionSummary) int { return cmp.Compare(a.Name, b.Name) })

	for _, q := range queues {
		dlqName := ""
		if q.DeadLetterTargetArn != "" {
			dlqName = topicNameFromARN(q.DeadLetterTargetArn)
		}
		summary := queueSummary{
			Name: q.QueueName, URL: q.QueueUrl, Arn: q.QueueArn, FIFO: q.FifoQueue,
			VisibilitySec: q.VisibilityTimeout, WaitTimeSec: q.ReceiveMessageWaitTimeSeconds,
			ProcessedCount: q.ProcessedCount, CreatedTimestamp: q.CreatedTimestamp,
			DLQName: dlqName, MaxReceiveCount: q.MaxReceiveCount, Tags: cloneStringMap(q.Tags), TagCount: len(q.Tags),
		}
		if rule, ok := h.sqs.GetDisruptorRule(q.QueueName); ok && rule.Enabled {
			summary.DisruptEnabled, summary.DisruptFailureRate, summary.DisruptCode = true, rule.FailureRate, rule.Code
		}
		if dlqName != "" {
			resp.Connections = append(resp.Connections, makeConn(q.QueueName, dlqName, dlqName, "queue-dlq", "dlq-config", q.QueueArn))
		}
		if attrs, err := h.sqs.GetQueueAttributes(q.QueueName, []string{
			"ApproximateNumberOfMessages", "ApproximateNumberOfMessagesNotVisible",
			"ApproximateNumberOfMessagesDelayed", "ApproximateNumberOfMessagesStale",
		}); err != nil {
			resp.Warnings = append(resp.Warnings, "queue metrics unavailable for "+q.QueueName)
		} else {
			summary.ApproxVisible = parseInt(attrs["ApproximateNumberOfMessages"])
			summary.ApproxInFlight = parseInt(attrs["ApproximateNumberOfMessagesNotVisible"])
			summary.ApproxDelayed = parseInt(attrs["ApproximateNumberOfMessagesDelayed"])
			summary.ApproxStale = parseInt(attrs["ApproximateNumberOfMessagesStale"])
		}
		if msgs, err := h.sqs.PeekMessages(q.QueueName, 8); err != nil {
			resp.Warnings = append(resp.Warnings, "queue messages unavailable for "+q.QueueName)
		} else {
			summary.RecentMessages = formatQueueMessages(msgs, 160)
		}
		resp.Queues = append(resp.Queues, summary)
	}
	slices.SortFunc(resp.Queues, func(a, b queueSummary) int { return cmp.Compare(a.Name, b.Name) })

	subsByTopic := make(map[string]int, len(topics))
	for _, sub := range subscriptions {
		subsByTopic[sub.TopicArn]++
		topicName := topicNameFromARN(sub.TopicArn)
		resp.Subscriptions = append(resp.Subscriptions, subscriptionSummary{
			SubscriptionArn: sub.SubscriptionArn, TopicArn: sub.TopicArn, TopicName: topicName,
			Protocol: sub.Protocol, Endpoint: sub.Endpoint, RawMessageDelivery: sub.RawMessageDelivery,
			FilterPolicy: sub.FilterPolicy, FilterPolicyScope: sub.FilterPolicyScope,
		})
		switch strings.ToLower(sub.Protocol) {
		case "sqs":
			t := queueNameFromEndpoint(sub.Endpoint)
			resp.Connections = append(resp.Connections, makeConn(topicName, t, t, "sns-sqs", "subscription", sub.SubscriptionArn))
		case "lambda":
			t := lambdaNameFromARNOrName(sub.Endpoint)
			resp.Connections = append(resp.Connections, makeConn(topicName, t, t, "sns-lambda", "subscription", sub.SubscriptionArn))
		}
	}
	slices.SortFunc(resp.Subscriptions, func(a, b subscriptionSummary) int {
		return cmp.Or(cmp.Compare(a.TopicName, b.TopicName), cmp.Compare(a.SubscriptionArn, b.SubscriptionArn))
	})

	for _, topic := range topics {
		resp.Topics = append(resp.Topics, topicSummary{
			Name: topic.Name, Arn: topic.TopicArn, FIFO: topic.FifoTopic, Subscriptions: subsByTopic[topic.TopicArn],
			CreatedTimestamp: topic.CreatedTimestamp, Tags: cloneStringMap(topic.Tags), TagCount: len(topic.Tags),
		})
	}
	slices.SortFunc(resp.Topics, func(a, b topicSummary) int { return cmp.Compare(a.Name, b.Name) })

	for _, sec := range secrets {
		resp.Secrets = append(resp.Secrets, secretSummary{
			Name: sec.Name, Arn: sec.ARN, Description: sec.Description, VersionID: sec.VersionId,
			Tags: secretTagsToMap(sec.Tags), TagCount: len(sec.Tags),
			CreatedDate: sec.CreatedDate, LastChangedDate: sec.LastChangedDate, KmsKeyID: sec.KmsKeyId,
		})
	}
	slices.SortFunc(resp.Secrets, func(a, b secretSummary) int { return cmp.Compare(a.Name, b.Name) })

	for _, b := range buckets {
		notifCfg := h.s3.GetBucketNotificationConfiguration(b.Name)
		hasNotif := notifCfg != nil && len(notifCfg.LambdaConfigurations) > 0
		if notifCfg != nil {
			for _, lc := range notifCfg.LambdaConfigurations {
				resp.Connections = append(resp.Connections, makeConn(b.Name, lc.LambdaFunctionName, lc.LambdaFunctionName, "s3-lambda", "notification", lc.ID))
			}
		}
		resp.Buckets = append(resp.Buckets, s3BucketSummary{
			Name: b.Name, Objects: h.s3.ObjectCount(b.Name), TotalSize: h.s3.TotalSize(b.Name),
			CreatedDate: b.CreationDate, HasNotifications: hasNotif, PreviewObjects: h.bucketPreviewObjects(b.Name, 12),
		})
	}
	slices.SortFunc(resp.Buckets, func(a, b s3BucketSummary) int { return cmp.Compare(a.Name, b.Name) })

	resp.KMSKeys = h.kmsKeySummaries(functions, secrets, queues, topics, dynamoRawTables, cognitoPools)
	resp.Counts.KMSKeys = len(resp.KMSKeys)

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(resp); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (h *Handler) listECSOverview() *ecsOverview {
	if h.ecs == nil {
		return nil
	}
	overview := &ecsOverview{
		Clusters: []ecsClusterSummary{}, Services: []ecsServiceSummary{},
		Tasks: []ecsTaskSummary{}, TaskDefinitions: []ecsTaskDefinitionSummary{},
	}
	for _, ref := range h.ecs.ListTaskDefinitionRefs() {
		overview.TaskDefinitions = append(overview.TaskDefinitions, ecsTaskDefinitionSummary{
			Arn: ref.Arn, TaskDefinitionArn: ref.Arn, Name: ref.Family, Family: ref.Family, Revision: ref.Revision, Status: ref.Status,
		})
	}
	clusterList, err := h.ecs.ListClusters(&types.ListClustersInput{})
	if err != nil || clusterList == nil || len(clusterList.ClusterArns) == 0 {
		return overview
	}
	clusterDetails, err := h.ecs.DescribeClusters(&types.DescribeClustersInput{Clusters: clusterList.ClusterArns})
	if err != nil || clusterDetails == nil {
		return overview
	}
	endpoint := h.cfg.Endpoint()
	for _, cluster := range clusterDetails.Clusters {
		overview.Clusters = append(overview.Clusters, ecsClusterSummary{
			Name: cluster.ClusterName, Arn: cluster.ClusterArn, Status: cluster.Status,
			RunningTasks: cluster.RunningTasksCount, PendingTasks: cluster.PendingTasksCount, ActiveServices: cluster.ActiveServicesCount,
		})
		if svcList, err := h.ecs.ListServices(&types.ListServicesInput{Cluster: cluster.ClusterArn}); err == nil && svcList != nil && len(svcList.ServiceArns) > 0 {
			if desc, err := h.ecs.DescribeServices(&types.DescribeServicesInput{Cluster: cluster.ClusterArn, Services: svcList.ServiceArns}); err == nil && desc != nil {
				for _, s := range desc.Services {
					sum := ecsServiceSummary{
						Name: s.ServiceName, Arn: s.ServiceArn, ClusterArn: s.ClusterArn, TaskDefinitionArn: s.TaskDefinitionArn,
						DesiredCount: s.DesiredCount, RunningCount: s.RunningCount, PendingCount: s.PendingCount, Status: s.Status, LaunchType: s.LaunchType,
					}
					if endpoint != "" && h.cfg.AccountID != "" {
						sum.ProxyURL = endpoint + "/_ecs/" + h.cfg.AccountID + "/" + cluster.ClusterName + "/" + s.ServiceName + "/"
					}
					overview.Services = append(overview.Services, sum)
				}
			}
		}
		if taskList, err := h.ecs.ListTasks(&types.ListTasksInput{Cluster: cluster.ClusterArn}); err == nil && taskList != nil && len(taskList.TaskArns) > 0 {
			if desc, err := h.ecs.DescribeTasks(&types.DescribeTasksInput{Cluster: cluster.ClusterArn, Tasks: taskList.TaskArns}); err == nil && desc != nil {
				for _, t := range desc.Tasks {
					var containers []ecsTaskContainerSummary
					for _, c := range t.Containers {
						var bindings []ecsNetworkBindingSummary
						for _, nb := range c.NetworkBindings {
							bindings = append(bindings, ecsNetworkBindingSummary{
								ContainerPort: nb.ContainerPort, HostPort: nb.HostPort, Protocol: nb.Protocol, BindIP: nb.BindIP,
							})
						}
						containers = append(containers, ecsTaskContainerSummary{
							Name: c.Name, LastStatus: c.LastStatus, ExitCode: c.ExitCode, Reason: c.Reason, HealthStatus: c.HealthStatus, NetworkBindings: bindings,
						})
					}
					overview.Tasks = append(overview.Tasks, ecsTaskSummary{
						Arn: t.TaskArn, ClusterArn: t.ClusterArn, TaskDefinitionArn: t.TaskDefinitionArn, Group: t.Group,
						LaunchType: t.LaunchType, LastStatus: t.LastStatus, DesiredStatus: t.DesiredStatus,
						StartedAt: t.StartedAt, StoppedAt: t.StoppedAt, StoppedReason: t.StoppedReason,
						StopCode: t.StopCode, HealthStatus: t.HealthStatus, Containers: containers,
					})
				}
			}
		}
	}
	slices.SortFunc(overview.Clusters, func(a, b ecsClusterSummary) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(overview.Services, func(a, b ecsServiceSummary) int {
		return cmp.Or(cmp.Compare(a.ClusterArn, b.ClusterArn), cmp.Compare(a.Name, b.Name))
	})
	slices.SortFunc(overview.Tasks, func(a, b ecsTaskSummary) int { return cmp.Compare(a.Arn, b.Arn) })
	slices.SortFunc(overview.TaskDefinitions, func(a, b ecsTaskDefinitionSummary) int {
		return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.Revision, b.Revision))
	})
	return overview
}

func (h *Handler) collectECSRefIntegrations(withCounts bool, match func([]types.KeyValuePair) []ecsEnvMatch) []ecsRefIntegration {
	out := []ecsRefIntegration{}
	if h.ecs == nil {
		return out
	}
	ecsOverview := h.listECSOverview()
	clusterNames := make(map[string]string, len(ecsOverview.Clusters))
	for _, c := range ecsOverview.Clusters {
		clusterNames[c.Arn] = c.Name
	}
	servicesByTD := map[string][]ecsServiceSummary{}
	for _, svc := range ecsOverview.Services {
		servicesByTD[svc.TaskDefinitionArn] = append(servicesByTD[svc.TaskDefinitionArn], svc)
	}
	inspectTDs := map[string]struct{}{}
	latestByFamily := map[string]ecsTaskDefinitionSummary{}
	for _, td := range ecsOverview.TaskDefinitions {
		if prev, ok := latestByFamily[td.Family]; !ok || td.Revision > prev.Revision {
			latestByFamily[td.Family] = td
		}
		if len(servicesByTD[td.TaskDefinitionArn]) > 0 {
			inspectTDs[td.TaskDefinitionArn] = struct{}{}
		}
	}
	for _, td := range latestByFamily {
		inspectTDs[td.TaskDefinitionArn] = struct{}{}
	}
	for _, tdArn := range sortedMapKeys(inspectTDs) {
		described, err := h.ecs.DescribeTaskDefinition(tdArn, nil)
		if err != nil || described == nil || described.TaskDefinition == nil {
			continue
		}
		td := described.TaskDefinition
		for _, cd := range td.ContainerDefinitions {
			logGroup := "/ecs/" + td.Family
			if cd.LogConfiguration != nil {
				if g := strings.TrimSpace(cd.LogConfiguration.Options["awslogs-group"]); g != "" {
					logGroup = g
				}
			}
			for _, m := range match(cd.Environment) {
				if svcs := servicesByTD[td.TaskDefinitionArn]; len(svcs) > 0 {
					for _, svc := range svcs {
						item := ecsRefIntegration{
							Kind: "service", Name: svc.Name, Arn: svc.Arn, ClusterArn: svc.ClusterArn,
							ClusterName: clusterNames[svc.ClusterArn], TaskDefinitionArn: td.TaskDefinitionArn,
							ContainerName: cd.Name, EnvKey: m.envKey, MatchType: m.matchType, Status: svc.Status, LogGroup: logGroup,
						}
						if withCounts {
							item.DesiredCount, item.RunningCount = svc.DesiredCount, svc.RunningCount
						}
						out = append(out, item)
					}
				} else {
					out = append(out, ecsRefIntegration{
						Kind: "task-definition", Name: td.Family + ":" + strconv.Itoa(td.Revision), Arn: td.TaskDefinitionArn,
						TaskDefinitionArn: td.TaskDefinitionArn, ContainerName: cd.Name, EnvKey: m.envKey,
						MatchType: m.matchType, Status: td.Status, LogGroup: logGroup,
					})
				}
			}
		}
	}
	return out
}

func (h *Handler) listDynamoOverview() ([]dynamodbTableSummary, []dynamodbStreamSummary, []*types.DynamoDBTable, []string) {
	if h.dynamodb == nil {
		return nil, nil, nil, nil
	}
	names, _, err := h.dynamodb.ListTables(500, "")
	if err != nil {
		return nil, nil, nil, []string{"dynamodb tables unavailable"}
	}
	tables := make([]dynamodbTableSummary, 0, len(names))
	streams := make([]dynamodbStreamSummary, 0, len(names))
	rawTables := make([]*types.DynamoDBTable, 0, len(names))
	var warnings []string
	for _, name := range names {
		table, err := h.dynamodb.DescribeTable(name)
		if err != nil {
			warnings = append(warnings, "dynamodb table unavailable for "+name)
			continue
		}
		rawTables = append(rawTables, table)
		billingMode := ""
		if table.BillingModeSummary != nil {
			billingMode = table.BillingModeSummary.BillingMode
		}
		created, viewType := dynamoCreationTime(table.CreationDateTime), dynamoStreamViewType(table)
		tables = append(tables, dynamodbTableSummary{
			Name: table.TableName, Arn: table.TableArn, Status: table.TableStatus, CreatedDate: created,
			BillingMode: billingMode, ItemCount: table.ItemCount, KeySchema: formatDynamoKeySchema(table.KeySchema),
			LocalIndexes: len(table.LocalSecondaryIndexes), GlobalIndexes: len(table.GlobalSecondaryIndexes),
			StreamEnabled: table.StreamSpecification != nil && table.StreamSpecification.StreamEnabled,
			StreamArn:     table.LatestStreamArn, StreamViewType: viewType, LatestStreamLabel: table.LatestStreamLabel,
		})
		if table.LatestStreamArn != "" {
			streams = append(streams, dynamodbStreamSummary{
				TableName: table.TableName, StreamArn: table.LatestStreamArn, StreamLabel: table.LatestStreamLabel,
				StreamStatus: "ENABLED", StreamView: viewType, CreatedDate: created, ShardCount: 1,
			})
		}
	}
	slices.SortFunc(tables, func(a, b dynamodbTableSummary) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(streams, func(a, b dynamodbStreamSummary) int {
		return cmp.Or(cmp.Compare(a.TableName, b.TableName), cmp.Compare(a.StreamArn, b.StreamArn))
	})
	return tables, streams, rawTables, warnings
}

func dynamoStreamViewType(table *types.DynamoDBTable) string {
	if table.StreamSpecification == nil {
		return ""
	}
	return table.StreamSpecification.StreamViewType
}

func dynamoCreationTime(value float64) time.Time {
	secs := int64(value)
	return time.Unix(secs, int64((value-float64(secs))*float64(time.Second))).UTC()
}

func formatDynamoKeySchema(schema []types.DynamoDBKeySchemaElement) string {
	parts := make([]string, 0, len(schema))
	for _, el := range schema {
		if el.AttributeName == "" {
			continue
		}
		role := strings.ToUpper(strings.TrimSpace(el.KeyType))
		if mapped, ok := map[string]string{"HASH": "PK", "RANGE": "SK"}[role]; ok {
			role = mapped
		}
		parts = append(parts, el.AttributeName+" ("+role+")")
	}
	if len(parts) == 0 {
		return "--"
	}
	return strings.Join(parts, " · ")
}

func normalizeEventSourceType(m *types.EventSourceMapping) string {
	if m == nil {
		return ""
	}
	if v := strings.ToLower(strings.TrimSpace(m.SourceType)); v != "" {
		return v
	}
	if strings.HasPrefix(m.EventSourceArn, "arn:aws:dynamodb:") {
		return "dynamodb-stream"
	}
	return "sqs"
}

func eventSourceDisplayName(m *types.EventSourceMapping) string {
	if m == nil {
		return ""
	}
	return cmp.Or(strings.TrimSpace(m.SourceName), strings.TrimSpace(m.QueueName), strings.TrimSpace(m.EventSourceArn))
}

func (h *Handler) recentTraces() []*tracesvc.Trace {
	if h.traceStore == nil {
		return nil
	}
	if t := h.traceStore.RecentFor(h.cfg.AccountID, 50); len(t) > 0 {
		return t
	}
	return nil
}

func (h *Handler) bucketPreviewObjects(bucket string, limit int) []s3BucketObjectPreview {
	if h.s3 == nil || limit <= 0 {
		return nil
	}
	objects, err := h.s3.RecentObjects(bucket, limit)
	if err != nil || len(objects) == 0 {
		return nil
	}
	previews := make([]s3BucketObjectPreview, 0, len(objects))
	for _, o := range objects {
		previews = append(previews, s3BucketObjectPreview{Key: o.Key, Size: o.Size, LastModified: o.LastModified, ContentType: o.ContentType})
	}
	return previews
}

// FunctionEnvironment returns variable values for one function on demand.
func (h *Handler) FunctionEnvironment(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "function name is required")
	if !ok {
		return
	}
	fn, err := h.lambda.GetFunction(name)
	if err != nil {
		if errors.Is(err, lambdasvc.ErrFunctionNotFound) {
			writeError(w, http.StatusNotFound, "function not found")
		} else {
			writeError(w, http.StatusInternalServerError, "failed to load function environment")
		}
		return
	}
	vars := cloneStringMap(fn.Environment)
	if vars == nil {
		vars = map[string]string{}
	}
	writeNoStoreJSON(w, map[string]any{"name": fn.FunctionName, "variables": vars})
}

// InvokeFunction executes a function directly from the dashboard and records its trace.
func (h *Handler) InvokeFunction(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "function name is required")
	if !ok || !requireService(w, h.lambda != nil, "lambda service unavailable") {
		return
	}
	var req struct {
		Payload        json.RawMessage `json:"payload"`
		InvocationType string          `json:"invocationType"`
	}
	if r.Body != nil {
		if bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20)); len(bodyBytes) > 0 {
			if json.Unmarshal(bodyBytes, &req) != nil {
				req.Payload = bodyBytes
			}
		}
	}
	payloadBytes := []byte(req.Payload)
	var rawPayload string
	if json.Unmarshal(req.Payload, &rawPayload) == nil {
		payloadBytes = []byte(rawPayload)
	}
	if len(payloadBytes) == 0 {
		payloadBytes = []byte("{}")
	}

	traceID, start := uuid.NewString()[:8], time.Now()
	output, err := h.lambda.Invoke(r.Context(), &types.InvokeInput{
		FunctionName: name, Payload: payloadBytes, InvocationType: cmp.Or(strings.TrimSpace(req.InvocationType), "RequestResponse"), LogType: "Tail",
	})
	durationMs := time.Since(start).Milliseconds()

	statusCode, spanStatus, functionError := 200, "ok", ""
	switch {
	case err != nil:
		statusCode, spanStatus, functionError = 500, "error", err.Error()
	case output != nil && output.FunctionError != "":
		spanStatus, functionError = "error", output.FunctionError
		if output.StatusCode > 0 {
			statusCode = output.StatusCode
		}
	case output != nil && output.StatusCode > 0:
		statusCode = output.StatusCode
	}
	if h.traceStore != nil {
		h.traceStore.Add(&tracesvc.Trace{
			ID: traceID, CorrelationID: traceID, StartedAt: start, DurationMs: durationMs, Status: statusCode,
			Spans: []tracesvc.Span{{Kind: "lambda", Name: name, DurationMs: durationMs, Status: spanStatus}},
		})
	}

	resp := struct {
		StatusCode    int    `json:"statusCode"`
		Payload       string `json:"payload"`
		FunctionError string `json:"functionError,omitempty"`
		Logs          string `json:"logs,omitempty"`
		RequestID     string `json:"requestId,omitempty"`
		LogGroup      string `json:"logGroup,omitempty"`
		LogStream     string `json:"logStream,omitempty"`
		DurationMs    int64  `json:"durationMs"`
		TraceID       string `json:"traceId,omitempty"`
	}{StatusCode: statusCode, FunctionError: functionError, DurationMs: durationMs, TraceID: traceID}
	if output != nil {
		resp.Payload, resp.RequestID, resp.LogGroup, resp.LogStream = string(output.Payload), output.RequestID, output.LogGroup, output.LogStream
		if output.LogResult != "" {
			if decoded, decErr := base64.StdEncoding.DecodeString(output.LogResult); decErr == nil {
				resp.Logs = string(decoded)
			} else {
				resp.Logs = output.LogResult
			}
		}
	}
	awsproto.WriteJSON(w, http.StatusOK, resp)
}

// SecretValue returns a single secret value by secret name.
func (h *Handler) SecretValue(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "secret name is required")
	if !ok {
		return
	}
	if h.secrets == nil {
		writeError(w, http.StatusInternalServerError, "secrets service unavailable")
		return
	}
	secret, err := h.secrets.GetSecretValue(name)
	if err != nil {
		writeServiceErr(w, err, false)
		return
	}
	value, valueType := secret.SecretString, "string"
	if value == "" && len(secret.SecretBinary) > 0 {
		value, valueType = base64.StdEncoding.EncodeToString(secret.SecretBinary), "binary"
	} else if value == "" {
		valueType = "empty"
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]string{"name": secret.Name, "value": value, "valueType": valueType})
}

// QueueMessages returns recent queue messages for a single queue.
func (h *Handler) QueueMessages(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "queue name is required")
	if !ok {
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "limit must be an integer")
			return
		}
		limit = max(1, min(parsed, 100))
	}
	msgs, err := h.sqs.PeekMessages(name, limit)
	if err != nil {
		writeServiceErr(w, err, false)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"queue": name, "messages": formatQueueMessages(msgs, 0)})
}

func formatQueueMessages(msgs []*types.SQSMessage, maxBody int) []queueMessage {
	now := time.Now().UnixMilli()
	out := make([]queueMessage, 0, len(msgs))
	for _, msg := range msgs {
		state := "visible"
		switch {
		case msg.Stale:
			state = "stale"
		case msg.DelayUntil > now:
			state = "delayed"
		case msg.VisibleAt > now:
			state = "inflight"
		}
		body := msg.Body
		if maxBody > 0 {
			body = truncateText(body, maxBody)
		}
		out = append(out, queueMessage{
			ID: msg.MessageId, Body: body, State: state, SentAt: msg.SentTimestamp,
			ReceiveCount: msg.ApproximateReceiveCount, RetryCount: parseDLQRetryCount(msg.MessageAttributes),
		})
	}
	return out
}

func parseDLQRetryCount(attrs map[string]*types.MessageAttribute) int {
	attr := attrs["TarnRetryCount"]
	if attr == nil {
		return 0
	}
	if value, err := strconv.Atoi(strings.TrimSpace(attr.StringValue)); err == nil && value >= 0 {
		return value
	}
	return 0
}

// SendQueueMessage sends a message to the specified queue.
func (h *Handler) SendQueueMessage(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "queue name is required")
	if !ok || !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	var req struct {
		Body                   string                             `json:"body"`
		DelaySeconds           int                                `json:"delaySeconds,omitempty"`
		MessageGroupID         string                             `json:"messageGroupId,omitempty"`
		MessageDeduplicationID string                             `json:"messageDeduplicationId,omitempty"`
		Attributes             map[string]*types.MessageAttribute `json:"attributes,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		writeError(w, http.StatusBadRequest, "message body is required")
		return
	}
	msg, err := h.sqs.SendMessage(name, req.Body, req.DelaySeconds, req.Attributes, req.MessageGroupID, req.MessageDeduplicationID)
	if err != nil {
		writeServiceErr(w, err, true)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"messageId": msg.MessageId, "md5OfBody": msg.MD5OfBody})
}

// PurgeQueue removes all messages from the specified queue.
func (h *Handler) PurgeQueue(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "queue name is required")
	if !ok || !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	if err := h.sqs.PurgeQueue(name); err != nil {
		writeServiceErr(w, err, false)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "queue": name})
}

// DeleteQueueMessage deletes a single message from the queue by ID or receipt handle.
func (h *Handler) DeleteQueueMessage(w http.ResponseWriter, r *http.Request) {
	name, messageID := r.PathValue("name"), r.PathValue("id")
	if name == "" || messageID == "" {
		writeError(w, http.StatusBadRequest, "queue name and message id are required")
		return
	}
	if !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	if err := h.sqs.DeleteMessageByID(name, messageID); err != nil {
		writeServiceErr(w, err, false)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "messageId": messageID})
}

// RedriveQueueMessages redrives messages from a dead letter queue back to the target queue.
func (h *Handler) RedriveQueueMessages(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "queue name is required")
	if !ok || !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	var req struct {
		TargetQueue string `json:"targetQueue,omitempty"`
		MaxMessages int    `json:"maxMessages,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	}
	fromQueue, toQueue := name, strings.TrimSpace(req.TargetQueue)
	if toQueue == "" {
		if cfg, err := h.sqs.GetQueue(name); err == nil && cfg != nil && cfg.DeadLetterTargetArn != "" {
			if dlqName := queueNameFromEndpoint(cfg.DeadLetterTargetArn); dlqName != "" && dlqName != name {
				fromQueue, toQueue = dlqName, name
			}
		}
		if toQueue == "" {
			for _, q := range h.sqs.ListQueues("") {
				if q.DeadLetterTargetArn != "" && queueNameFromEndpoint(q.DeadLetterTargetArn) == name {
					toQueue = q.QueueName
					break
				}
			}
		}
	}
	if toQueue == "" {
		writeError(w, http.StatusBadRequest, "target queue could not be inferred; please specify targetQueue")
		return
	}
	moved, err := h.sqs.RedriveMessages(fromQueue, toQueue, req.MaxMessages)
	if err != nil {
		writeServiceErr(w, err, false)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"sourceQueue": fromQueue, "targetQueue": toQueue, "moved": moved})
}

type disruptorRulePayload struct {
	Queue       string   `json:"queue"`
	Queues      []string `json:"queues"`
	Enabled     bool     `json:"enabled"`
	FailureRate int      `json:"failureRate"`
	Code        string   `json:"code"`
	Message     string   `json:"message"`
}

// ListDisruptorRules returns all SQS send-failure rules for this account.
func (h *Handler) ListDisruptorRules(w http.ResponseWriter, _ *http.Request) {
	if !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	rules := h.sqs.ListDisruptorRules()
	if rules == nil {
		rules = []sqssvc.Rule{}
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

// SetDisruptorRules creates or replaces SQS send-failure rules for one or multiple queues.
func (h *Handler) SetDisruptorRules(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	var req disruptorRulePayload
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	names := collectDisruptorQueues(req)
	if len(names) == 0 {
		writeError(w, http.StatusBadRequest, "queue or queues is required")
		return
	}
	if req.FailureRate < 0 || req.FailureRate > 100 {
		writeError(w, http.StatusBadRequest, "failureRate must be between 0 and 100")
		return
	}
	code := cmp.Or(strings.TrimSpace(req.Code), sqssvc.DisruptCodeServiceUnavailable)
	switch code {
	case sqssvc.DisruptCodeInternalError, sqssvc.DisruptCodeServiceUnavailable, sqssvc.DisruptCodeOverLimit, sqssvc.DisruptCodeThrottling:
	default:
		writeError(w, http.StatusBadRequest, "unsupported code: "+code)
		return
	}
	applied := make([]sqssvc.Rule, 0, len(names))
	for _, name := range names {
		if _, err := h.sqs.GetQueue(name); err != nil {
			writeError(w, http.StatusNotFound, "queue not found: "+name)
			return
		}
		applied = append(applied, h.sqs.SetDisruptorRule(sqssvc.Rule{
			QueueName: name, Enabled: req.Enabled, FailureRate: req.FailureRate, Code: code, Message: strings.TrimSpace(req.Message),
		}))
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"rules": applied})
}

// ClearDisruptorRules removes SQS send-failure rules.
func (h *Handler) ClearDisruptorRules(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.sqs != nil, "sqs service unavailable") {
		return
	}
	if v := strings.TrimSpace(r.URL.Query().Get("queue")); v != "" {
		h.sqs.ClearDisruptorRule(v)
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"cleared": []string{v}})
		return
	}
	var names []string
	if strings.TrimSpace(r.URL.Query().Get("all")) != "true" {
		var req disruptorRulePayload
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		names = collectDisruptorQueues(req)
	}
	if len(names) == 0 {
		h.sqs.ClearAllDisruptorRules()
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"clearedAll": true})
		return
	}
	for _, name := range names {
		h.sqs.ClearDisruptorRule(name)
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"cleared": names})
}

func collectDisruptorQueues(req disruptorRulePayload) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, v := range append([]string{req.Queue}, req.Queues...) {
		if v = strings.TrimSpace(v); v != "" {
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	return out
}

const defaultConsoleStopReason = "Stopped from Tarn console"

// RunECSTask launches one or more ECS tasks for the dashboard's run-task trigger.
func (h *Handler) RunECSTask(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.taskRunner != nil, "ECS task runner is not configured for this account") {
		return
	}
	var in types.RunTaskInput
	if !decodeBadRequest(w, r, &in, 0) {
		return
	}
	in.Cluster, in.TaskDefinition, in.LaunchType = strings.TrimSpace(in.Cluster), strings.TrimSpace(in.TaskDefinition), strings.TrimSpace(in.LaunchType)
	if in.TaskDefinition == "" {
		writeError(w, http.StatusBadRequest, "taskDefinition is required")
		return
	}
	if in.Count == 0 {
		in.Count = 1
	}
	if in.Count < 1 || in.Count > 10 {
		writeError(w, http.StatusBadRequest, "count must be between 1 and 10")
		return
	}
	if in.Overrides != nil {
		for i := range in.Overrides.ContainerOverrides {
			co := &in.Overrides.ContainerOverrides[i]
			if co.Name = strings.TrimSpace(co.Name); co.Name == "" {
				writeError(w, http.StatusBadRequest, "overrides.containerOverrides[].name is required")
				return
			}
			for _, kv := range co.Environment {
				if strings.TrimSpace(kv.Name) == "" {
					writeError(w, http.StatusBadRequest, "overrides environment entries need a name")
					return
				}
			}
		}
	}
	out, err := h.taskRunner.RunTask(r.Context(), &in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	type launchedTask struct {
		TaskArn           string `json:"taskArn"`
		ClusterArn        string `json:"clusterArn"`
		TaskDefinitionArn string `json:"taskDefinitionArn"`
		LastStatus        string `json:"lastStatus"`
		DesiredStatus     string `json:"desiredStatus"`
		StopCode          string `json:"stopCode,omitempty"`
		StoppedReason     string `json:"stoppedReason,omitempty"`
	}
	type runFailure struct {
		Arn    string `json:"arn,omitempty"`
		Reason string `json:"reason,omitempty"`
		Detail string `json:"detail,omitempty"`
	}
	result := struct {
		Tasks    []launchedTask `json:"tasks"`
		Failures []runFailure   `json:"failures,omitempty"`
	}{Tasks: []launchedTask{}}
	for _, t := range out.Tasks {
		result.Tasks = append(result.Tasks, launchedTask{
			TaskArn: t.TaskArn, ClusterArn: t.ClusterArn, TaskDefinitionArn: t.TaskDefinitionArn,
			LastStatus: t.LastStatus, DesiredStatus: t.DesiredStatus, StopCode: t.StopCode, StoppedReason: t.StoppedReason,
		})
	}
	for _, f := range out.Failures {
		result.Failures = append(result.Failures, runFailure{Arn: f.Arn, Reason: f.Reason, Detail: f.Detail})
	}
	awsproto.WriteJSON(w, http.StatusOK, result)
}

// StopECSTask stops one ECS task for the dashboard.
func (h *Handler) StopECSTask(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.taskRunner != nil, "ECS task runner is not configured for this account") {
		return
	}
	var req struct {
		Cluster string `json:"cluster"`
		Task    string `json:"task"`
		Reason  string `json:"reason"`
	}
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	task := strings.TrimSpace(req.Task)
	if task == "" {
		writeError(w, http.StatusBadRequest, "task is required")
		return
	}
	reason := cmp.Or(strings.TrimSpace(req.Reason), defaultConsoleStopReason)
	if err := h.taskRunner.StopTask(r.Context(), strings.TrimSpace(req.Cluster), task, reason); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]string{"taskArn": task, "reason": reason})
}

// ECSTaskDefinition describes one task definition for the run-task trigger.
func (h *Handler) ECSTaskDefinition(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.ecs != nil, "ecs service unavailable") {
		return
	}
	family := strings.TrimSpace(r.PathValue("family"))
	if family == "" {
		writeError(w, http.StatusBadRequest, "task definition family is required")
		return
	}
	described, err := h.ecs.DescribeTaskDefinition(family, nil)
	if err != nil || described == nil || described.TaskDefinition == nil {
		msg := "task definition not found: " + family
		if err != nil {
			msg = err.Error()
		}
		writeError(w, http.StatusNotFound, msg)
		return
	}
	td := described.TaskDefinition
	type container struct {
		Name      string `json:"name"`
		Image     string `json:"image"`
		Essential bool   `json:"essential"`
	}
	containers := make([]container, 0, len(td.ContainerDefinitions))
	for _, cd := range td.ContainerDefinitions {
		containers = append(containers, container{Name: cd.Name, Image: cd.Image, Essential: cd.Essential == nil || *cd.Essential})
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{
		"family": td.Family, "revision": td.Revision, "status": td.Status,
		"taskDefinitionArn": td.TaskDefinitionArn, "containers": containers,
	})
}

func (h *Handler) ecsEnvTarget(r *http.Request) (*types.TaskDefinition, *types.TaskOverride, int, string) {
	q := r.URL.Query()
	var overrides *types.TaskOverride
	defRef := strings.TrimSpace(q.Get("taskDefinition"))
	if taskRef := strings.TrimSpace(q.Get("task")); taskRef != "" {
		task, err := h.ecs.GetTask(taskRef)
		if err != nil || task == nil {
			return nil, nil, http.StatusNotFound, "task not found: " + taskRef
		}
		overrides, defRef = task.Overrides, task.TaskDefinitionArn
	}
	if defRef == "" {
		return nil, nil, http.StatusBadRequest, "task or taskDefinition is required"
	}
	described, err := h.ecs.DescribeTaskDefinition(defRef, nil)
	if err != nil || described == nil || described.TaskDefinition == nil {
		msg := "task definition not found: " + defRef
		if err != nil {
			msg = err.Error()
		}
		return nil, nil, http.StatusNotFound, msg
	}
	return described.TaskDefinition, overrides, 0, ""
}

// ECSEnvironment lists each container's environment variables and secret references without values.
func (h *Handler) ECSEnvironment(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.ecs != nil, "ecs service unavailable") {
		return
	}
	td, overrides, status, msg := h.ecsEnvTarget(r)
	if td == nil {
		writeError(w, status, msg)
		return
	}
	var peek func(string) (*types.Secret, error)
	if h.secrets != nil {
		peek = h.secrets.PeekSecretValue
	}
	containers := make([]ecssvc.ContainerEnvView, 0, len(td.ContainerDefinitions))
	for _, cd := range td.ContainerDefinitions {
		containers = append(containers, ecssvc.BuildContainerEnvView(cd, ecssvc.ContainerOverrideFor(overrides, cd.Name), peek))
	}
	writeNoStoreJSON(w, map[string]any{
		"taskDefinitionArn": td.TaskDefinitionArn, "family": td.Family, "revision": td.Revision,
		"hasOverrides": overrides != nil && len(overrides.ContainerOverrides) > 0, "containers": containers,
	})
}

// ECSRevealEnvironment resolves one container's secret references to their current values.
func (h *Handler) ECSRevealEnvironment(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.ecs != nil, "ecs service unavailable") {
		return
	}
	td, _, status, msg := h.ecsEnvTarget(r)
	if td == nil {
		writeError(w, status, msg)
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("container"))
	for _, cd := range td.ContainerDefinitions {
		if cd.Name != name {
			continue
		}
		var lookup func(string) (*types.Secret, error)
		if h.secrets != nil {
			lookup = h.secrets.GetSecretValue
		}
		values, errs := ecssvc.RevealContainerSecrets(cd, lookup)
		writeNoStoreJSON(w, map[string]any{"container": name, "values": values, "errors": errs})
		return
	}
	writeError(w, http.StatusNotFound, "container not found: "+name)
}

// LogGroups returns all log group summaries.
func (h *Handler) LogGroups(w http.ResponseWriter, _ *http.Request) {
	awsproto.WriteJSON(w, http.StatusOK, h.logs.ListGroups())
}

// LogGroupDetail returns a single log group summary plus its streams.
func (h *Handler) LogGroupDetail(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "group name is required")
	if !ok {
		return
	}
	summary, err := h.logs.GetGroup(name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if summary == nil {
		writeError(w, http.StatusNotFound, "log group not found")
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"group": summary, "streams": h.logs.ListStreams(name)})
}

// LogEvents returns filtered log events from a group.
func (h *Handler) LogEvents(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "group name is required")
	if !ok {
		return
	}
	events, total, hasMore := h.logs.GetLogEvents(name, parseLogFilter(r.URL.Query(), true))
	writeLogEventsPage(w, events, total, hasMore)
}

// ClearLogGroup removes all events from a log group but keeps the group.
func (h *Handler) ClearLogGroup(w http.ResponseWriter, r *http.Request) {
	name, ok := requirePath(w, r, "name", "group name is required")
	if !ok {
		return
	}
	if err := h.logs.ClearLogGroup(name); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

// AllLogEvents returns filtered events across all log groups (virtual "All" group).
func (h *Handler) AllLogEvents(w http.ResponseWriter, r *http.Request) {
	events, total, hasMore := h.logs.GetAllLogEvents(parseLogFilter(r.URL.Query(), false))
	writeLogEventsPage(w, events, total, hasMore)
}

func parseCSVParam(vals []string, trim bool) []string {
	var out []string
	for _, g := range vals {
		for _, part := range strings.Split(g, ",") {
			if trim {
				part = strings.TrimSpace(part)
			}
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func parseLogFilter(q url.Values, includeOffset bool) *logssvc.LogFilter {
	f := &logssvc.LogFilter{
		Level: logssvc.LogLevel(strings.ToUpper(q.Get("level"))), Pattern: q.Get("pattern"),
		StreamName: q.Get("stream"), Order: strings.ToLower(q.Get("order")), Groups: parseCSVParam(q["groups"], false),
	}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		f.Limit = n
	}
	if includeOffset {
		if n, err := strconv.Atoi(q.Get("offset")); err == nil && n >= 0 {
			f.Offset = n
		}
	}
	if ts, err := time.Parse(time.RFC3339Nano, q.Get("cursor")); err == nil {
		f.Cursor = &ts
	}
	return f
}

func writeLogEventsPage(w http.ResponseWriter, events []logssvc.LogEvent, total int, hasMore bool) {
	if events == nil {
		events = []logssvc.LogEvent{}
	}
	nextCursor := ""
	if hasMore && len(events) > 0 {
		nextCursor = events[len(events)-1].Timestamp.Format(time.RFC3339Nano)
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "total": total, "nextCursor": nextCursor})
}

// LogSummary groups structured log events by a JSON field across log groups.
func (h *Handler) LogSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := logssvc.SummaryOptions{GroupBy: q.Get("groupBy"), Fields: q["fields"], Flatten: q.Get("flatten")}
	if strings.TrimSpace(opts.GroupBy) == "" {
		writeError(w, http.StatusBadRequest, "groupBy is required: a JSON field such as correlationId, a dotted path such as outcomes.certificate.kind, or message")
		return
	}
	for _, p := range []struct {
		name string
		dst  *int
	}{{"maxGroups", &opts.MaxGroups}, {"maxErrorsPerGroup", &opts.MaxErrorsPerGroup}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				writeError(w, http.StatusBadRequest, p.name+" must be an integer")
				return
			}
			*p.dst = n
		}
	}
	if v := q.Get("includeRuntime"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "includeRuntime must be true or false")
			return
		}
		opts.IncludeRuntime = b
	}
	filter := &logssvc.LogFilter{
		Pattern: q.Get("pattern"), StreamName: q.Get("stream"),
		Level: logssvc.LogLevel(strings.ToUpper(q.Get("level"))), Groups: parseCSVParam(q["groups"], true),
	}
	for _, p := range []struct {
		name string
		dst  **time.Time
	}{{"since", &filter.StartTime}, {"until", &filter.EndTime}} {
		if v := q.Get(p.name); v != "" {
			ts, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				writeError(w, http.StatusBadRequest, p.name+" must be an RFC3339 timestamp")
				return
			}
			*p.dst = &ts
		}
	}
	summary, err := h.logs.Summarize(filter, opts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, summary)
}

// ScanLogs scans logs across all groups for matches and counts.
func (h *Handler) ScanLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := &logssvc.LogScanFilter{
		Pattern: cmp.Or(q.Get("pattern"), q.Get("query"), q.Get("q")),
		Level:   logssvc.LogLevel(strings.ToUpper(q.Get("level"))),
		Groups:  parseCSVParam(q["groups"], false),
	}
	if n, err := strconv.Atoi(q.Get("samples")); err == nil && n >= 0 {
		filter.MaxSamples = n
	}
	if ts, err := time.Parse(time.RFC3339Nano, q.Get("startTime")); err == nil {
		filter.StartTime = &ts
	}
	if ts, err := time.Parse(time.RFC3339Nano, q.Get("endTime")); err == nil {
		filter.EndTime = &ts
	}
	awsproto.WriteJSON(w, http.StatusOK, h.logs.ScanLogs(filter))
}

// TracesForLog resolves an exact structured trace ID, or falls back to a Lambda invocation window.
func (h *Handler) TracesForLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if traceID := strings.TrimSpace(q.Get("traceId")); traceID != "" {
		var trace *tracesvc.Trace
		if h.traceStore != nil {
			trace = h.traceStore.FindByCorrelation(h.cfg.AccountID, traceID)
		}
		awsproto.WriteJSON(w, http.StatusOK, trace)
		return
	}
	functionName, tsStr := q.Get("function"), q.Get("ts")
	if functionName == "" || tsStr == "" {
		writeError(w, http.StatusBadRequest, "function and ts are required")
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid ts: expected RFC3339")
		return
	}
	var match *tracesvc.Trace
	if h.traceStore != nil {
		if matches := h.traceStore.FindNear(functionName, ts, 5000); len(matches) > 0 {
			match = matches[0]
		}
	}
	awsproto.WriteJSON(w, http.StatusOK, match)
}

const (
	maxTracesQueryScan = 2000
	defaultTracesLimit = 50
	maxTracesLimit     = 500
)

// Traces returns recent request traces, optionally filtered by correlationId, resource, or kind.
func (h *Handler) Traces(w http.ResponseWriter, r *http.Request) {
	if h.traceStore == nil {
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"traces": []*tracesvc.Trace{}})
		return
	}
	q := r.URL.Query()
	correlationID, resource, kind := strings.TrimSpace(q.Get("correlationId")), strings.TrimSpace(q.Get("resource")), strings.TrimSpace(q.Get("kind"))
	limit := clampLimit(parseInt(q.Get("limit")), defaultTracesLimit, maxTracesLimit)

	all := h.traceStore.RecentFor(h.cfg.AccountID, maxTracesQueryScan)
	filtered := make([]*tracesvc.Trace, 0, len(all))
	for _, t := range all {
		if correlationID != "" && t.CorrelationID != correlationID {
			continue
		}
		if resource != "" && !slices.ContainsFunc(t.Spans, func(sp tracesvc.Span) bool { return strings.Contains(sp.Name, resource) }) {
			continue
		}
		if kind != "" && !slices.ContainsFunc(t.Spans, func(sp tracesvc.Span) bool { return sp.Kind == kind }) {
			continue
		}
		filtered = append(filtered, t)
		if len(filtered) >= limit {
			break
		}
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"traces": filtered})
}

// PruneLogs removes events and traces older than the requested retention window.
func (h *Handler) PruneLogs(w http.ResponseWriter, r *http.Request) {
	retentionMin, err := strconv.Atoi(r.URL.Query().Get("retention"))
	if err != nil || retentionMin < 1 {
		retentionMin = 30
	}
	cutoff := time.Now().UTC().Add(-time.Duration(retentionMin) * time.Minute)
	pruned := h.logs.PruneOlderThan(cutoff)
	var prunedTraces int64
	if h.traceStore != nil {
		prunedTraces = h.traceStore.PruneOlderThan(cutoff)
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"pruned": pruned, "prunedTraces": prunedTraces, "retentionMinutes": retentionMin})
}

// Infrastructure triggers a fresh probe and returns results.
func (h *Handler) Infrastructure(w http.ResponseWriter, r *http.Request) {
	h.infra.ProbeAll(r.Context())
	awsproto.WriteJSON(w, http.StatusOK, h.infra.ResultsForAccount(h.cfg.AccountID))
}

func (h *Handler) secretValueLookup(secrets []*types.Secret) secretValueLookup {
	if h.secrets == nil || len(secrets) == 0 {
		return nil
	}
	names := make(map[string]string, len(secrets)*2)
	for _, sec := range secrets {
		names[sec.Name] = sec.Name
		if sec.ARN != "" {
			names[sec.ARN] = sec.Name
		}
	}
	return func(ref string) (string, string, bool) {
		name, ok := names[ref]
		if !ok {
			return "", "", false
		}
		value, ok := h.secrets.PeekSecretString(name)
		if !ok || value == "" {
			return "", "", false
		}
		return name, value, true
	}
}

// ListUserServices returns services registered through the console.
func (h *Handler) ListUserServices(w http.ResponseWriter, _ *http.Request) {
	if !requireService(w, h.infra != nil, "infrastructure service unavailable") {
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, userServicesPayload{Services: h.infra.UserTargetsForAccount(h.cfg.AccountID)})
}

// SetUserServices replaces the registered services and probes them.
func (h *Handler) SetUserServices(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.infra != nil, "infrastructure service unavailable") {
		return
	}
	var req userServicesPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	services, err := h.infra.SetUserTargetsForAccount(r.Context(), h.cfg.AccountID, req.Services)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, userServicesPayload{Services: services})
}

// RunChaos accepts a list of routes and streams ProbeRound results as NDJSON.
func (h *Handler) RunChaos(w http.ResponseWriter, r *http.Request) {
	var req struct {
		InvokeBase string                 `json:"invokeBase"`
		Routes     []collection.RouteSpec `json:"routes"`
	}
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	if req.InvokeBase == "" || len(req.Routes) == 0 {
		writeError(w, http.StatusBadRequest, "invokeBase and routes are required")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	for i := range req.Routes {
		req.Routes[i].InvokeBase = req.InvokeBase
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch := make(chan collection.ProbeRound, len(req.Routes))
	go func() {
		collection.RunProbes(r.Context(), req.Routes, ch)
		close(ch)
	}()
	enc := json.NewEncoder(w)
	for round := range ch {
		if enc.Encode(round) != nil {
			return
		}
		flusher.Flush()
	}
}

// FireEventBridgeRule manually triggers one EventBridge rule now.
func (h *Handler) FireEventBridgeRule(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.eventbridge != nil, "eventbridge service unavailable") {
		return
	}
	var req struct {
		RuleName     string `json:"ruleName"`
		EventBusName string `json:"eventBusName"`
	}
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	if req.RuleName = strings.TrimSpace(req.RuleName); req.RuleName == "" {
		writeError(w, http.StatusBadRequest, "ruleName is required")
		return
	}
	meta := map[string]string{"trigger": "manual"}
	var (
		result *eventbridgesvc.FireResult
		err    error
	)
	if strings.TrimSpace(req.EventBusName) != "" {
		result, err = h.eventbridge.FireRuleNowOnBus(req.EventBusName, req.RuleName, meta)
	} else {
		result, err = h.eventbridge.FireRuleNow(req.RuleName, meta)
	}
	if err != nil {
		writeEventBridgeErr(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, result)
}

// RunEventBridgeRace triggers one rule repeatedly with bounded concurrency.
func (h *Handler) RunEventBridgeRace(w http.ResponseWriter, r *http.Request) {
	if !requireService(w, h.eventbridge != nil, "eventbridge service unavailable") {
		return
	}
	var req struct {
		RuleName    string `json:"ruleName"`
		Runs        int    `json:"runs"`
		Concurrency int    `json:"concurrency"`
	}
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	if req.RuleName = strings.TrimSpace(req.RuleName); req.RuleName == "" {
		writeError(w, http.StatusBadRequest, "ruleName is required")
		return
	}
	result, err := h.eventbridge.RunRuleRace(req.RuleName, cmp.Or(req.Runs, 10), cmp.Or(req.Concurrency, 2))
	if err != nil {
		writeEventBridgeErr(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, result)
}

// ScanChaosSource scans a local directory for Lambda projects and generates probe bodies.
func (h *Handler) ScanChaosSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseDir       string   `json:"baseDir"`
		FunctionNames []string `json:"functionNames"`
	}
	if !decodeBadRequest(w, r, &req, 0) {
		return
	}
	baseDir, err := sanitizeLocalSourceDir(req.BaseDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := collection.ScanLocalSource(baseDir, req.FunctionNames)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "scan failed: "+err.Error())
		return
	}
	type matchResult struct {
		collection.ScanMatch
		Schemas        []collection.SchemaExport         `json:"schemas,omitempty"`
		ProbeBodies    []collection.ProbeBody            `json:"probeBodies,omitempty"`
		ProbesByMethod map[string][]collection.ProbeBody `json:"probesByMethod,omitempty"`
	}
	matches := make([]matchResult, 0, len(result.Matches))
	for _, m := range result.Matches {
		mr := matchResult{ScanMatch: m}
		if m.SchemasTs != "" {
			if exports, err := collection.ParseSchemasFile(m.SchemasTs); err == nil {
				mr.Schemas = exports
				if byMethod := collection.GenerateProbesByMethod(exports, m.EventFiles); len(byMethod) > 0 {
					mr.ProbesByMethod = byMethod
				}
				mr.ProbeBodies = collection.GenerateProbesFromExports(exports, m.EventFiles)
			}
		}
		if len(mr.ProbeBodies) == 0 {
			mr.ProbeBodies = collection.GenerateProbes(nil, m.EventFiles)
		}
		matches = append(matches, mr)
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{
		"matches": matches, "unmatched": result.Unmatched, "discovered": result.Discovered,
	})
}

func sanitizeLocalSourceDir(baseDir string) (string, error) {
	trimmed := strings.TrimSpace(baseDir)
	switch {
	case trimmed == "":
		return "", fmt.Errorf("baseDir is required")
	case len(trimmed) > 1024:
		return "", fmt.Errorf("baseDir is too long")
	case strings.IndexFunc(trimmed, func(r rune) bool { return r < 32 || r == 127 }) != -1:
		return "", fmt.Errorf("baseDir contains invalid control characters")
	}
	if len(trimmed) >= 2 && ((trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') || (trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'')) {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", fmt.Errorf("baseDir is invalid")
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("baseDir does not exist")
		}
		return "", fmt.Errorf("baseDir is unavailable")
	}
	if !info.IsDir() {
		return "", fmt.Errorf("baseDir must be a directory")
	}
	return abs, nil
}

func writeError(w http.ResponseWriter, status int, message string) {
	awsproto.WriteJSON(w, status, map[string]string{"error": message})
}

func writeNoStoreJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	awsproto.WriteJSON(w, http.StatusOK, v)
}

func writeServiceErr(w http.ResponseWriter, err error, checkBadReq bool) {
	status, msg := http.StatusInternalServerError, err.Error()
	if strings.Contains(msg, "not found") {
		status = http.StatusNotFound
	} else if checkBadReq && (strings.Contains(msg, "required") || strings.Contains(msg, "invalid")) {
		status = http.StatusBadRequest
	}
	writeError(w, status, msg)
}

func writeEventBridgeErr(w http.ResponseWriter, err error) {
	if se, ok := err.(*eventbridgesvc.ServiceError); ok {
		writeError(w, se.StatusCode(), se.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

func requireService(w http.ResponseWriter, ok bool, msg string) bool {
	if !ok {
		writeError(w, http.StatusServiceUnavailable, msg)
	}
	return ok
}

func requirePath(w http.ResponseWriter, r *http.Request, key, msg string) (string, bool) {
	v := r.PathValue(key)
	if v == "" {
		writeError(w, http.StatusBadRequest, msg)
		return "", false
	}
	return v, true
}

func decodeBadRequest(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	var src io.Reader = r.Body
	if maxBytes > 0 {
		src = io.LimitReader(r.Body, maxBytes)
	}
	if err := json.NewDecoder(src).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return false
	}
	return true
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	return decodeSplitJSON(w, r, allowEmpty, dst)
}

func decodeSplitJSON(w http.ResponseWriter, r *http.Request, allowEmpty bool, dsts ...any) bool {
	if r.Body == nil {
		if !allowEmpty {
			writeError(w, http.StatusBadRequest, "invalid request JSON")
		}
		return allowEmpty
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request JSON")
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if !allowEmpty {
			writeError(w, http.StatusBadRequest, "invalid request JSON")
		}
		return allowEmpty
	}
	for _, dst := range dsts {
		if json.Unmarshal(raw, dst) != nil {
			writeError(w, http.StatusBadRequest, "invalid request JSON")
			return false
		}
	}
	return true
}

func mapField(doc map[string]any, key string) map[string]any {
	v, _ := doc[key].(map[string]any)
	return v
}

func sortedMapKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return []string{}
	}
	return slices.Sorted(maps.Keys(m))
}

func makeConn(src, targetID, targetName, kind, evidence, source string) infraConnection {
	return infraConnection{
		SourceFunction: src, TargetID: targetID, TargetName: targetName,
		TargetKind: kind, Evidence: evidence, Source: source,
	}
}

func topicNameFromARN(arn string) string {
	if i := strings.LastIndexByte(arn, ':'); i >= 0 {
		return arn[i+1:]
	}
	return arn
}

func queueNameFromEndpoint(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if strings.HasPrefix(endpoint, "arn:aws:sqs:") {
		return topicNameFromARN(endpoint)
	}
	if i := strings.LastIndexByte(endpoint, '/'); i >= 0 && i+1 < len(endpoint) {
		return endpoint[i+1:]
	}
	return endpoint
}

func sqsQueueNameFromARN(arn string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(arn), ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "sqs" || parts[5] == "" {
		return "", false
	}
	return parts[5], true
}

func lambdaNameFromARNOrName(value string) string {
	value = strings.TrimSpace(value)
	_, rest, ok := strings.Cut(value, ":function:")
	if !ok {
		return value
	}
	name, _, _ := strings.Cut(rest, ":")
	return cmp.Or(name, value)
}

func parseInt(v string) int {
	n, _ := strconv.Atoi(v)
	return n
}

func truncateText(s string, maxLen int) string {
	if maxLen <= 3 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

func secretTagsToMap(tags []types.SecretTag) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	result := make(map[string]string, len(tags))
	for _, tag := range tags {
		result[tag.Key] = tag.Value
	}
	return result
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	return maps.Clone(src)
}

type connectionHint struct {
	kind   string
	host   string
	port   int
	source string
}

func inferInfraConnections(functions []*types.FunctionConfig, probes []infrasvc.ProbeResult, lookupSecret secretValueLookup) []infraConnection {
	if len(functions) == 0 || len(probes) == 0 {
		return nil
	}
	connections, seen := []infraConnection{}, map[string]int{}
	for _, fn := range functions {
		hints := inferEnvConnectionHints(fn.Environment)
		evidence := make(map[int]string, len(hints))
		for _, key := range sortedMapKeys(fn.Environment) {
			value := fn.Environment[key]
			hints = append(hints, inferURLConnectionHints(value, key)...)
			if lookupSecret == nil {
				continue
			}
			if name, secret, ok := lookupSecret(strings.TrimSpace(value)); ok {
				for _, hint := range inferSecretConnectionHints(name, secret) {
					evidence[len(hints)] = "secret"
					hints = append(hints, hint)
				}
			}
		}
		for i, hint := range hints {
			for _, probe := range probes {
				if !isLinkableProbeKind(probe.Kind) || !serviceHintMatches(probe, hint) {
					continue
				}
				ev := cmp.Or(evidence[i], "env")
				key := fn.FunctionName + "|" + probe.Kind + "|" + normalizeConnectionHost(probe.Host) + "|" + strconv.Itoa(probe.Port)
				if idx, exists := seen[key]; exists {
					if preferLinkEvidence(ev, hint.source, connections[idx].Evidence, connections[idx].Source) {
						connections[idx].Evidence, connections[idx].Source = ev, hint.source
					}
					continue
				}
				seen[key] = len(connections)
				connections = append(connections, infraConnection{
					SourceFunction: fn.FunctionName, TargetID: infraProbeID(probe.Kind, probe.Host, probe.Port),
					TargetName: probe.Name, TargetKind: probe.Kind, TargetHost: probe.Host, TargetPort: probe.Port,
					Evidence: ev, Source: hint.source,
				})
			}
		}
	}
	slices.SortFunc(connections, func(a, b infraConnection) int {
		return cmp.Or(cmp.Compare(a.SourceFunction, b.SourceFunction), cmp.Compare(a.TargetName, b.TargetName), cmp.Compare(a.TargetPort, b.TargetPort))
	})
	return connections
}

func inferDynamoTableConnections(functions []*types.FunctionConfig, tables []*types.DynamoDBTable) []infraConnection {
	if len(functions) == 0 || len(tables) == 0 {
		return nil
	}
	byName, byARN := make(map[string]*types.DynamoDBTable, len(tables)), make(map[string]*types.DynamoDBTable, len(tables))
	for _, table := range tables {
		if table == nil || table.TableName == "" {
			continue
		}
		byName[normalizeConnectionHost(table.TableName)] = table
		if table.TableArn != "" {
			byARN[normalizeConnectionHost(table.TableArn)] = table
		}
		if table.LatestStreamArn != "" {
			byARN[normalizeConnectionHost(table.LatestStreamArn)] = table
		}
	}
	connections, seen := []infraConnection{}, map[string]struct{}{}
	for _, fn := range functions {
		for key, value := range fn.Environment {
			if !looksLikeDynamoEnvKey(strings.ToUpper(strings.TrimSpace(key))) {
				continue
			}
			table := matchDynamoTableReference(strings.TrimSpace(value), byName, byARN)
			if table == nil {
				continue
			}
			dedupeKey := fn.FunctionName + "|" + table.TableName + "|" + key
			if _, exists := seen[dedupeKey]; exists {
				continue
			}
			seen[dedupeKey] = struct{}{}
			connections = append(connections, makeConn(fn.FunctionName, table.TableName, table.TableName, "dynamodb-table", "env", key))
		}
	}
	slices.SortFunc(connections, func(a, b infraConnection) int {
		return cmp.Or(cmp.Compare(a.SourceFunction, b.SourceFunction), cmp.Compare(a.TargetName, b.TargetName))
	})
	return connections
}

func looksLikeDynamoEnvKey(key string) bool {
	return strings.Contains(key, "DYNAMO") || strings.Contains(key, "DDB") || strings.Contains(key, "TABLE")
}

func matchDynamoTableReference(value string, byName, byARN map[string]*types.DynamoDBTable) *types.DynamoDBTable {
	if value == "" {
		return nil
	}
	norm := normalizeConnectionHost(value)
	if t := cmp.Or(byARN[norm], byName[norm]); t != nil {
		return t
	}
	if strings.HasPrefix(norm, "arn:aws:dynamodb:") {
		if tableName := dynamoTableNameFromArn(value); tableName != "" {
			return byName[strings.ToLower(tableName)]
		}
	}
	return nil
}

func dynamoTableNameFromArn(value string) string {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) >= 6 {
		if res := strings.Split(parts[5], "/"); len(res) >= 2 && res[0] == "table" {
			return res[1]
		}
	}
	return ""
}

func inferEnvConnectionHints(env map[string]string) []connectionHint {
	if len(env) == 0 {
		return nil
	}
	hints, seen := make([]connectionHint, 0, 8), map[string]struct{}{}
	genericDBKind := ""
	for _, k := range []string{"DATABASE_KIND", "DATABASE_TYPE", "DB_KIND", "DB_TYPE"} {
		if genericDBKind = normalizeDatabaseKind(env[k]); genericDBKind != "" {
			break
		}
	}
	addHint := func(kind, host string, port int, source string) {
		host, kind = strings.TrimSpace(host), normalizeDatabaseKind(kind)
		if port == 0 {
			port = defaultPortForKind(kind)
		}
		if host == "" || port == 0 {
			return
		}
		key := kind + "|" + normalizeConnectionHost(host) + "|" + strconv.Itoa(port) + "|" + source
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		hints = append(hints, connectionHint{kind: kind, host: host, port: port, source: source})
	}
	for key, value := range env {
		upperKey, value := strings.ToUpper(key), strings.TrimSpace(value)
		if value == "" || !looksLikeDatabaseEnvKey(upperKey) {
			continue
		}
		if kind, host, port, ok := parseDBConnectionValue(value, cmp.Or(kindHintFromEnvKey(upperKey), genericDBKind)); ok {
			addHint(kind, host, port, key)
		}
	}
	for _, pair := range [][3]string{
		{"postgresql", "PGHOST", "PGPORT"}, {"postgresql", "POSTGRES_HOST", "POSTGRES_PORT"},
		{"mysql", "MYSQL_HOST", "MYSQL_PORT"}, {"redis", "REDIS_HOST", "REDIS_PORT"},
		{genericDBKind, "DATABASE_HOST", "DATABASE_PORT"}, {genericDBKind, "DB_HOST", "DB_PORT"},
	} {
		addHint(pair[0], env[pair[1]], parseConnectionPort(env[pair[2]]), pair[1])
	}
	return hints
}

func looksLikeDatabaseEnvKey(key string) bool {
	if strings.HasPrefix(key, "DB") || strings.HasPrefix(key, "PG") {
		return true
	}
	for _, tok := range []string{"DATABASE", "DB_", "POSTGRES", "MYSQL", "REDIS", "MONGO"} {
		if strings.Contains(key, tok) {
			return true
		}
	}
	return false
}

func kindHintFromEnvKey(key string) string {
	switch {
	case strings.Contains(key, "POSTGRES"), strings.HasPrefix(key, "PG"):
		return "postgresql"
	case strings.Contains(key, "MYSQL"):
		return "mysql"
	case strings.Contains(key, "REDIS"):
		return "redis"
	case strings.Contains(key, "MONGO"):
		return "mongodb"
	}
	return ""
}

func parseDBConnectionValue(value, kindHint string) (string, string, int, bool) {
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || u.Hostname() == "" {
			return "", "", 0, false
		}
		kind := cmp.Or(normalizeDatabaseKind(u.Scheme), normalizeDatabaseKind(kindHint))
		port := cmp.Or(parseConnectionPort(u.Port()), defaultPortForKind(kind))
		return kind, u.Hostname(), port, true
	}
	if _, rest, ok := strings.Cut(value, "@tcp("); ok {
		if hostPort, _, ok := strings.Cut(rest, ")"); ok && hostPort != "" {
			if host, port := splitHostPort(hostPort); host != "" {
				return normalizeDatabaseKind(kindHint), host, cmp.Or(port, defaultPortForKind(kindHint)), true
			}
		}
	}
	if strings.Count(value, ":") == 1 && !strings.ContainsAny(value, "/@") {
		if host, port := splitHostPort(value); host != "" && port > 0 {
			return normalizeDatabaseKind(kindHint), host, port, true
		}
	}
	return "", "", 0, false
}

func splitHostPort(value string) (string, int) {
	host, rawPort, found := strings.Cut(strings.TrimSpace(value), ":")
	if !found {
		return strings.TrimSpace(value), 0
	}
	return strings.TrimSpace(host), parseConnectionPort(rawPort)
}

func parseConnectionPort(raw string) int {
	return parseInt(strings.TrimSpace(raw))
}

var dbKindAliases = map[string]string{
	"postgres": "postgresql", "postgresql": "postgresql", "pg": "postgresql",
	"mysql": "mysql", "mysql2": "mysql",
	"redis": "redis", "rediss": "redis",
	"mongodb": "mongodb", "mongo": "mongodb",
}

var defaultKindPorts = map[string]int{"postgresql": 5432, "mysql": 3306, "redis": 6379, "mongodb": 27017}

func normalizeDatabaseKind(kind string) string {
	return dbKindAliases[normalizeConnectionHost(kind)]
}

func defaultPortForKind(kind string) int { return defaultKindPorts[normalizeDatabaseKind(kind)] }
func isDatabaseKind(kind string) bool    { return normalizeDatabaseKind(kind) != "" }

func infraProbeID(kind, host string, port int) string {
	return kind + "-" + host + "-" + strconv.Itoa(port)
}

func probeMatchesHint(probe infrasvc.ProbeResult, hint connectionHint) bool {
	if hint.kind != "" && normalizeDatabaseKind(probe.Kind) != hint.kind {
		return false
	}
	return (hint.port == 0 || probe.Port == hint.port) && connectionHostsMatch(probe.Host, hint.host)
}

func connectionHostsMatch(a, b string) bool {
	aNorm, bNorm := normalizeConnectionHost(a), normalizeConnectionHost(b)
	return aNorm == bNorm || (isLocalAlias(aNorm) && isLocalAlias(bNorm))
}

func normalizeConnectionHost(host string) string { return strings.ToLower(strings.TrimSpace(host)) }

func isLocalAlias(host string) bool {
	switch normalizeConnectionHost(host) {
	case "localhost", "127.0.0.1", "0.0.0.0", "host.docker.internal":
		return true
	}
	return false
}

type eventExampleCache struct {
	mu      sync.Mutex
	entries map[string]eventExampleEntry
}

type eventExampleEntry struct {
	sha      string
	examples map[string]json.RawMessage
}

func (c *eventExampleCache) get(name, sha string) (map[string]json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[name]; ok && entry.sha == sha {
		return entry.examples, true
	}
	return nil, false
}

func (c *eventExampleCache) put(name, sha string, examples map[string]json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]eventExampleEntry{}
	}
	for key, entry := range c.entries {
		if key == name || (sha != "" && entry.sha != sha) {
			delete(c.entries, key)
		}
	}
	c.entries[name] = eventExampleEntry{sha: sha, examples: examples}
}

func (h *Handler) eventExamples(name, codeSHA string) map[string]json.RawMessage {
	if codeSHA != "" {
		if examples, ok := h.eventExamplesCache.get(name, codeSHA); ok {
			return examples
		}
	}
	examples := h.lambda.GetEventExamples(name)
	if codeSHA != "" {
		h.eventExamplesCache.put(name, codeSHA, examples)
	}
	return examples
}

func codeSHAs(functions []*types.FunctionConfig) map[string]string {
	if len(functions) == 0 {
		return nil
	}
	out := make(map[string]string, len(functions))
	for _, fn := range functions {
		if fn != nil {
			out[fn.FunctionName] = fn.CodeSHA256
		}
	}
	return out
}

func formatIntegrationTarget(sqsQueue, lambdaFn, integType, uri string) string {
	switch {
	case sqsQueue != "":
		return "sqs:" + sqsQueue
	case lambdaFn != "":
		return "lambda:" + lambdaFn
	case integType == "HTTP_PROXY":
		return uri
	}
	return ""
}

func (h *Handler) collectGateways(codeSHAs map[string]string) (summaries []gatewaySummary, conns []infraConnection, warnings []string) {
	lambdaEvents := map[string]map[string]json.RawMessage{}
	eventExamples := func(name string) map[string]json.RawMessage {
		if examples, ok := lambdaEvents[name]; ok {
			return examples
		}
		examples := h.eventExamples(name, codeSHAs[name])
		lambdaEvents[name] = examples
		return examples
	}

	for _, api := range h.apigw.ListAPIs() {
		routes, err := h.apigw.ListRoutes(api.APIID)
		if err != nil {
			warnings, routes = append(warnings, "gateway routes unavailable for "+api.APIID), nil
		}
		integrations, err := h.apigw.ListIntegrations(api.APIID)
		if err != nil {
			warnings, integrations = append(warnings, "gateway integrations unavailable for "+api.APIID), nil
		}
		stages, err := h.apigw.ListStages(api.APIID)
		if err != nil {
			warnings, stages = append(warnings, "gateway stages unavailable for "+api.APIID), nil
		}
		routeKeys := make([]string, 0, len(routes))
		for _, r := range routes {
			routeKeys = append(routeKeys, r.RouteKey)
		}
		slices.Sort(routeKeys)

		defaultStage, invokeURL := "$default", api.APIEndpoint
		for _, st := range stages {
			if st.StageName == "$default" {
				defaultStage, invokeURL = st.StageName, cmp.Or(st.InvokeURL, api.APIEndpoint)
				break
			}
		}
		integByID := make(map[string]*types.APIGatewayIntegration, len(integrations))
		for _, ig := range integrations {
			integByID[ig.IntegrationID] = ig
			if ig.IntegrationType == "AWS" && ig.SQSQueueName != "" {
				conns = append(conns, makeConn(api.APIID, ig.SQSQueueName, ig.SQSQueueName, "apigw-sqs", "integration", ig.IntegrationID))
			}
			if ig.IntegrationType == "AWS_PROXY" && ig.LambdaFunctionName != "" {
				conns = append(conns, makeConn(api.APIID, ig.LambdaFunctionName, ig.LambdaFunctionName, "apigw-lambda", "integration", ig.IntegrationID))
			}
		}
		routeDetails := make([]routeDetailSummary, 0, len(routes))
		for _, route := range routes {
			d := routeDetailSummary{RouteKey: route.RouteKey}
			if m, p, ok := strings.Cut(route.RouteKey, " "); ok {
				d.Method, d.Path = m, p
			}
			if ig := integByID[strings.TrimPrefix(route.Target, "integrations/")]; ig != nil {
				d.IntegrationType = ig.IntegrationType
				d.IntegrationTarget = formatIntegrationTarget(ig.SQSQueueName, ig.LambdaFunctionName, ig.IntegrationType, ig.IntegrationURI)
				if len(ig.RequestParameters) > 0 {
					d.RequestParameters = ig.RequestParameters
				}
				if ig.LambdaFunctionName != "" && d.Method != "" {
					d.BodyExample = pickBodyExample(eventExamples(ig.LambdaFunctionName), d.Method)
				}
			}
			routeDetails = append(routeDetails, d)
		}
		summaries = append(summaries, gatewaySummary{
			APIID: api.APIID, Name: api.Name, Description: api.Description, ProtocolType: api.ProtocolType, Version: "v2",
			Arn: api.APIArn, ApiEndpoint: api.APIEndpoint, DefaultStage: defaultStage, InvokeURL: invokeURL,
			Routes: len(routes), Integrations: len(integrations), Stages: len(stages),
			Tags: cloneStringMap(api.Tags), TagCount: len(api.Tags), RouteKeys: routeKeys, RouteDetails: routeDetails,
		})
	}

	if h.apigwv1 != nil {
		for _, v1api := range h.apigwv1.ListAPIs() {
			stages, err := h.apigwv1.ListStages(v1api.ID)
			if err != nil {
				warnings, stages = append(warnings, "v1 gateway stages unavailable for "+v1api.ID), nil
			}
			integrations, err := h.apigwv1.ListIntegrations(v1api.ID)
			if err != nil {
				warnings, integrations = append(warnings, "v1 gateway integrations unavailable for "+v1api.ID), nil
			}
			resources, err := h.apigwv1.ListResources(v1api.ID)
			if err != nil {
				warnings, resources = append(warnings, "v1 gateway resources unavailable for "+v1api.ID), nil
			}
			defaultStage, invokeURL := "", ""
			if len(stages) > 0 {
				defaultStage, invokeURL = stages[0].StageName, stages[0].InvokeURL
			}
			routeKeys := []string{}
			resourcePathByID := make(map[string]string, len(resources))
			for _, res := range resources {
				resourcePathByID[res.ID] = res.Path
				if res.Path != "/" {
					routeKeys = append(routeKeys, res.Path)
				}
			}
			slices.Sort(routeKeys)

			v1Details := make([]routeDetailSummary, 0, len(integrations))
			for _, ig := range integrations {
				resPath := resourcePathByID[ig.ResourceID]
				d := routeDetailSummary{
					RouteKey: ig.MethodHTTPMethod + " " + resPath, Method: ig.MethodHTTPMethod, Path: resPath,
					IntegrationType:   ig.Type,
					IntegrationTarget: formatIntegrationTarget(ig.SQSQueueName, ig.LambdaFunctionName, "", ""),
				}
				if len(ig.RequestTemplates) > 0 {
					d.RequestTemplates = ig.RequestTemplates
				}
				if method, err := h.apigwv1.GetMethod(v1api.ID, ig.ResourceID, ig.MethodHTTPMethod); err == nil && len(method.RequestParameters) > 0 {
					d.MethodRequestParams = method.RequestParameters
				}
				if ig.LambdaFunctionName != "" {
					d.BodyExample = pickBodyExample(eventExamples(ig.LambdaFunctionName), ig.MethodHTTPMethod)
				}
				v1Details = append(v1Details, d)
				src := ig.ResourceID + ":" + ig.MethodHTTPMethod
				if ig.SQSQueueName != "" {
					conns = append(conns, makeConn(v1api.ID, ig.SQSQueueName, ig.SQSQueueName, "apigw-sqs", "integration", src))
				}
				if ig.LambdaFunctionName != "" {
					conns = append(conns, makeConn(v1api.ID, ig.LambdaFunctionName, ig.LambdaFunctionName, "apigw-lambda", "integration", src))
				}
			}
			slices.SortFunc(v1Details, func(a, b routeDetailSummary) int { return cmp.Compare(a.RouteKey, b.RouteKey) })
			summaries = append(summaries, gatewaySummary{
				APIID: v1api.ID, Name: v1api.Name, Description: v1api.Description, ProtocolType: "REST", Version: "v1",
				Arn: v1api.APIArn, ApiEndpoint: invokeURL, DefaultStage: defaultStage, InvokeURL: invokeURL,
				Routes: len(resources) - 1, Integrations: len(integrations), Stages: len(stages),
				Tags: cloneStringMap(v1api.Tags), TagCount: len(v1api.Tags), RouteKeys: routeKeys, RouteDetails: v1Details,
			})
		}
	}

	slices.SortFunc(summaries, func(a, b gatewaySummary) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.APIID, b.APIID))
	})
	return summaries, conns, warnings
}

// OpenAPI returns a generated OpenAPI 3.1 document for one API Gateway.
func (h *Handler) OpenAPI(w http.ResponseWriter, r *http.Request) {
	apiID := r.PathValue("apiId")
	summaries, _, _ := h.collectGateways(nil)
	for _, gw := range summaries {
		if gw.APIID != apiID {
			continue
		}
		if r.URL.Query().Get("download") == "1" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", gw.APIID+".openapi.json"))
		}
		w.Header().Set("Content-Type", awsproto.ContentJSON)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(openapi.Build(openAPIInput(gw)))
		return
	}
	writeError(w, http.StatusNotFound, "gateway not found: "+apiID)
}

func openAPIInput(gw gatewaySummary) openapi.API {
	api := openapi.API{
		ID: gw.APIID, Name: gw.Name, Description: gw.Description,
		Version: gw.Version, Stage: gw.DefaultStage, InvokeURL: gw.InvokeURL,
	}
	for _, d := range gw.RouteDetails {
		api.Routes = append(api.Routes, openapi.Route{
			RouteKey: d.RouteKey, Method: d.Method, Path: d.Path, IntegrationType: d.IntegrationType,
			IntegrationTarget: d.IntegrationTarget, Params: methodRequestParams(d.MethodRequestParams), RequestExample: d.BodyExample,
		})
	}
	return api
}

func methodRequestParams(decl map[string]bool) []openapi.Param {
	locations := map[string]string{"header": "header", "querystring": "query", "path": "path"}
	var out []openapi.Param
	for key, required := range decl {
		if rest, ok := strings.CutPrefix(key, "method.request."); ok {
			if loc, name, ok := strings.Cut(rest, "."); ok && name != "" {
				if in, known := locations[loc]; known {
					out = append(out, openapi.Param{Name: name, In: in, Required: required})
				}
			}
		}
	}
	return out
}

const tryMaxBody = 1 << 20

// TryOperation sends one request to a gateway's own invoke URL on behalf of the UI.
func (h *Handler) TryOperation(w http.ResponseWriter, r *http.Request) {
	apiID := r.PathValue("apiId")
	var req struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Query   map[string]string `json:"query,omitempty"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    string            `json:"body,omitempty"`
	}
	if !decodeBadRequest(w, r, &req, tryMaxBody) {
		return
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" || strings.ContainsAny(method, " \t\r\n") {
		writeError(w, http.StatusBadRequest, "method is required")
		return
	}
	if !strings.HasPrefix(req.Path, "/") || strings.Contains(req.Path, "://") {
		writeError(w, http.StatusBadRequest, "path must start with /")
		return
	}
	invokeURL := ""
	summaries, _, _ := h.collectGateways(nil)
	for _, gw := range summaries {
		if gw.APIID == apiID {
			invokeURL = gw.InvokeURL
			break
		}
	}
	if invokeURL == "" {
		writeError(w, http.StatusNotFound, "gateway not found: "+apiID)
		return
	}
	base, err := url.Parse(invokeURL)
	if err != nil || base.Host == "" {
		writeError(w, http.StatusInternalServerError, "gateway has no usable invoke URL")
		return
	}
	if host := base.Hostname(); host == "0.0.0.0" || host == "::" {
		base.Host = net.JoinHostPort("127.0.0.1", base.Port())
	}
	target := *base
	target.Path, target.RawPath = strings.TrimSuffix(base.Path, "/")+req.Path, ""
	q := url.Values{}
	for k, v := range req.Query {
		q.Set(k, v)
	}
	target.RawQuery = q.Encode()

	var body io.Reader
	if req.Body != "" {
		body = strings.NewReader(req.Body)
	}
	out, err := http.NewRequestWithContext(r.Context(), method, target.String(), body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "build request: "+err.Error())
		return
	}
	for k, v := range req.Headers {
		out.Header.Set(k, v)
	}
	if req.Body != "" && out.Header.Get("Content-Type") == "" {
		out.Header.Set("Content-Type", awsproto.ContentJSON)
	}
	out.Header.Set("User-Agent", "Tarn-TryIt/1.0")

	start := time.Now()
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(out)
	if err != nil {
		writeError(w, http.StatusBadGateway, "request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, tryMaxBody+1))
	truncated := len(raw) > tryMaxBody
	if truncated {
		raw = raw[:tryMaxBody]
	}
	headers := make(map[string]string, len(resp.Header))
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}
	awsproto.WriteJSON(w, http.StatusOK, struct {
		Status     int               `json:"status"`
		Headers    map[string]string `json:"headers"`
		Body       string            `json:"body"`
		Truncated  bool              `json:"truncated,omitempty"`
		DurationMs int64             `json:"durationMs"`
		URL        string            `json:"url"`
	}{
		Status: resp.StatusCode, Headers: headers, Body: string(raw),
		Truncated: truncated, DurationMs: time.Since(start).Milliseconds(), URL: target.String(),
	})
}

func (h *Handler) kmsKeySummaries(functions []*types.FunctionConfig, secrets []*types.Secret, queues []*types.QueueConfig, topics []*types.SNSTopic, tables []*types.DynamoDBTable, pools []cognitosvc.PoolSummary) []kmsKeySummary {
	if h.kms == nil {
		return nil
	}
	refs := map[string][]kmsKeyReference{}
	add := func(keyRef string, ref kmsKeyReference) {
		if keyRef != "" {
			if id, ok := h.kms.LookupKeyID(keyRef); ok {
				refs[id] = append(refs[id], ref)
			}
		}
	}
	for _, fn := range functions {
		add(fn.KMSKeyArn, kmsKeyReference{Kind: "function", Name: fn.FunctionName, Field: "KMSKeyArn", Tab: "functions"})
	}
	for _, s := range secrets {
		add(s.KmsKeyId, kmsKeyReference{Kind: "secret", Name: s.Name, Field: "KmsKeyId", Tab: "secrets"})
	}
	for _, q := range queues {
		add(q.KmsMasterKeyId, kmsKeyReference{Kind: "queue", Name: q.QueueName, Field: "KmsMasterKeyId", Tab: "queues"})
	}
	for _, t := range topics {
		add(t.KmsMasterKeyId, kmsKeyReference{Kind: "topic", Name: t.Name, Field: "KmsMasterKeyId", Tab: "sns"})
	}
	for _, t := range tables {
		if t.SSEDescription != nil {
			add(t.SSEDescription.KMSMasterKeyArn, kmsKeyReference{Kind: "table", Name: t.TableName, Field: "SSESpecification", Tab: "dynamodb"})
		}
	}
	for _, p := range pools {
		add(p.KMSKeyID, kmsKeyReference{Kind: "userpool", Name: p.Name, ID: p.ID, Field: "KMSKeyID", Tab: "cognito"})
	}
	keys := h.kms.KeySummaries()
	out := make([]kmsKeySummary, 0, len(keys))
	for _, k := range keys {
		used := refs[k.ID]
		if used == nil {
			used = []kmsKeyReference{}
		}
		out = append(out, kmsKeySummary{KeySummary: k, UsedBy: used})
	}
	return out
}

func buildPipeSummary(p *types.Pipe) pipeSummary {
	ps := pipeSummary{
		Name: p.Name, Arn: p.Arn, Description: p.Description,
		DesiredState: p.DesiredState, CurrentState: p.CurrentState, StateReason: p.StateReason,
		Source: p.Source, Enrichment: p.Enrichment, Target: p.Target,
		ReceivedCount: p.ReceivedCount, FilteredCount: p.FilteredCount,
		DeliveredCount: p.DeliveredCount, FailedCount: p.FailedCount,
		LastError: p.LastError, LastDeliveredAt: p.LastDeliveredAt,
		CreationTime: p.CreationTime, LastModifiedTime: p.LastModifiedTime, Tags: p.Tags,
	}
	if _, rest, ok := strings.Cut(p.Source, ":table/"); ok {
		ps.SourceTable, _, _ = strings.Cut(rest, "/stream/")
	}
	if _, bus, ok := strings.Cut(p.Target, ":event-bus/"); ok {
		ps.TargetBus = bus
	}
	if sp := p.SourceParameters; sp != nil {
		if sp.FilterCriteria != nil {
			for _, f := range sp.FilterCriteria.Filters {
				if strings.TrimSpace(f.Pattern) != "" {
					ps.FilterPatterns = append(ps.FilterPatterns, f.Pattern)
				}
			}
		}
		if ddb := sp.DynamoDBStreamParameters; ddb != nil {
			ps.StartingPosition = ddb.StartingPosition
			if ddb.BatchSize != nil {
				ps.BatchSize = *ddb.BatchSize
			}
			if ddb.MaximumBatchingWindowInSeconds != nil {
				ps.MaxBatchingWindow = *ddb.MaximumBatchingWindowInSeconds
			}
			if ddb.DeadLetterConfig != nil {
				ps.DeadLetterArn = ddb.DeadLetterConfig.Arn
			}
		}
	}
	if tp := p.TargetParameters; tp != nil {
		ps.InputTemplate = tp.InputTemplate
		if eb := tp.EventBridgeEventBusParameters; eb != nil {
			ps.TargetSource, ps.TargetDetailType = eb.Source, eb.DetailType
		}
	}
	if lc := p.LogConfiguration; lc != nil {
		ps.LogLevel = lc.Level
		if lc.CloudwatchLogsLogDestination != nil {
			if _, rest, ok := strings.Cut(lc.CloudwatchLogsLogDestination.LogGroupArn, ":log-group:"); ok {
				ps.LogGroup = strings.TrimSuffix(strings.TrimSuffix(rest, ":*"), ":")
			} else {
				ps.LogGroup = lc.CloudwatchLogsLogDestination.LogGroupArn
			}
		}
	}
	return ps
}
