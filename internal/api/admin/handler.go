package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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
	stepfunctions *stepfunctionssvc.Service
	ecs           *ecssvc.Service
	traceStore    *tracesvc.Store
	redisViewer   *redisviewer.Service
	// taskRunner launches ECS tasks for the dashboard's run-task trigger.
	// It is optional: while unset, RunECSTask reports 503 like the AWS
	// protocol surface does without a runner.
	taskRunner types.TaskRunner

	// eventExamplesCache holds Lambda events/ fixtures keyed by the code they
	// were read from, so a poll does not re-extract and re-validate a zip whose
	// code has not changed. The Handler is per-account, so this is too.
	eventExamplesCache eventExampleCache

	// overview shares one computed overview body between pollers, so several
	// dashboard tabs, an MCP client and a just-opened page cost one computation
	// rather than one each. The Handler is per-account, so this is too.
	overview overviewCache
}

func NewHandler(cfg *config.Config, apigw *apigatewaysvc.Service, apigwv1 *apigatewayv1svc.Service, lambda *lambdasvc.Service, logs *logssvc.Service, sqs *sqssvc.Service, sns *snssvc.Service, dynamodb *dynamodbsvc.Service, secrets *secretssvc.Service, infra *infrasvc.Service, s3 *s3svc.Service, esm *eventsourcesvc.Service, eventbridge *eventbridgesvc.Service, stepfunctions *stepfunctionssvc.Service, traceStore *tracesvc.Store) *Handler {
	return &Handler{
		cfg:           cfg,
		apigw:         apigw,
		apigwv1:       apigwv1,
		lambda:        lambda,
		logs:          logs,
		s3:            s3,
		sqs:           sqs,
		sns:           sns,
		dynamodb:      dynamodb,
		secrets:       secrets,
		infra:         infra,
		esm:           esm,
		eventbridge:   eventbridge,
		stepfunctions: stepfunctions,
		traceStore:    traceStore,
	}
}

// SetECSService wires the account-local ECS service into the admin overview.
// The service owns the persisted ECS records, so the overview reads through
// this seam instead of keeping a second copy of ECS state.
func (h *Handler) SetECSService(svc *ecssvc.Service) {
	h.ecs = svc
}

// SetCognitoService adds the account's Cognito user pools to the overview.
func (h *Handler) SetCognitoService(svc *cognitosvc.Service) {
	h.cognito = svc
}

// SetKMSService attaches the account's KMS service to the overview.
func (h *Handler) SetKMSService(svc *kmssvc.Service) {
	h.kms = svc
}

// SetRedisViewer attaches the shared Redis viewer controller.
func (h *Handler) SetRedisViewer(svc *redisviewer.Service) {
	h.redisViewer = svc
}

// SetECSTaskRunner wires the account-local ECS task runner used by the
// dashboard's run-task trigger. Mirrors SetECSService: until called,
// RunECSTask reports 503 instead of reaching a nil runner.
func (h *Handler) SetECSTaskRunner(runner types.TaskRunner) {
	h.taskRunner = runner
}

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
	// ProxyURL reaches this service's running tasks through Tarn's /_ecs/
	// reverse proxy at a stable URL, round-robining across replicas — unlike
	// a task container's host port, it survives task restarts.
	ProxyURL string `json:"proxyUrl,omitempty"`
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

// ecsTaskContainerSummary is the per-container view of a running task: which
// image is up, whether it exited, and which host ports it published. The host
// port is what an operator (or an MCP caller verifying a pipeline) actually
// dials — ContainerPort alone does not say where it landed on the loopback
// interface.
type ecsTaskContainerSummary struct {
	Name            string                     `json:"name"`
	LastStatus      string                     `json:"lastStatus"`
	ExitCode        *int64                     `json:"exitCode,omitempty"`
	Reason          string                     `json:"reason,omitempty"`
	HealthStatus    string                     `json:"healthStatus,omitempty"`
	NetworkBindings []ecsNetworkBindingSummary `json:"networkBindings,omitempty"`
}

// ecsNetworkBindingSummary mirrors types.NetworkBinding with lowerCamel JSON
// field names, matching the convention the rest of the overview payload uses.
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
	StateMachines       int `json:"stateMachines"`
	CognitoPools        int `json:"cognitoPools"`
	KMSKeys             int `json:"kmsKeys"`
}

// kmsKeySummary is a KMS key with the resources that name it.
type kmsKeySummary struct {
	kmssvc.KeySummary
	UsedBy []kmsKeyReference `json:"usedBy"`
}

// kmsKeyReference is a resource whose configuration names a KMS key. Tab is
// the dashboard section that shows it; ID is set where that section selects
// by something other than the name.
type kmsKeyReference struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	ID    string `json:"id,omitempty"`
	Field string `json:"field"`
	Tab   string `json:"tab"`
}

// maxOverviewExecutions bounds how many executions (with full history) are
// surfaced per state machine in the dashboard overview payload.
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
	MethodRequestParams map[string]bool   `json:"methodRequestParams,omitempty"` // v1 method-level: "method.request.header.X-Foo": required
	BodyExample         json.RawMessage   `json:"bodyExample,omitempty"`         // best-match event from events/ folder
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
	Name             string            `json:"name"`
	URL              string            `json:"url"`
	Arn              string            `json:"arn"`
	FIFO             bool              `json:"fifo"`
	VisibilitySec    int               `json:"visibilitySec"`
	WaitTimeSec      int               `json:"waitTimeSec"`
	ApproxVisible    int               `json:"approxVisible"`
	ApproxInFlight   int               `json:"approxInFlight"`
	ApproxDelayed    int               `json:"approxDelayed"`
	ApproxStale      int               `json:"approxStale"`
	ProcessedCount   int64             `json:"processedCount"`
	CreatedTimestamp int64             `json:"createdTimestamp"`
	DLQName          string            `json:"dlqName,omitempty"`
	MaxReceiveCount  int               `json:"maxReceiveCount,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	TagCount         int               `json:"tagCount"`
	RecentMessages   []queueMessage    `json:"recentMessages,omitempty"`
	// Disruptor send-failure injection state (in-memory, not persisted).
	DisruptEnabled     bool   `json:"disruptEnabled"`
	DisruptFailureRate int    `json:"disruptFailureRate,omitempty"`
	DisruptCode        string `json:"disruptCode,omitempty"`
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

// pickBodyExample selects the most relevant event file for a given HTTP method
// from the map returned by lambda.GetEventExamples (filename → raw JSON).
//
// Priority:
//  1. Filename starts with the lowercase method (e.g. "post-batch" for POST).
//  2. File is a full API Gateway proxy event whose httpMethod matches.
//  3. Any plain JSON object (not a proxy event).
//
// For proxy events the body field is extracted (and decoded if it is a JSON string).
func pickBodyExample(events map[string]json.RawMessage, method string) json.RawMessage {
	if len(events) == 0 {
		return nil
	}
	lm := strings.ToLower(method)

	extractProxyBody := func(data json.RawMessage) json.RawMessage {
		var proxy struct {
			HTTPMethod string          `json:"httpMethod"`
			Body       json.RawMessage `json:"body"`
		}
		if json.Unmarshal(data, &proxy) != nil || !strings.EqualFold(proxy.HTTPMethod, method) {
			return nil
		}
		if len(proxy.Body) == 0 {
			return nil
		}
		// body is sometimes a JSON-encoded string — decode it
		var bodyStr string
		if json.Unmarshal(proxy.Body, &bodyStr) == nil && json.Valid([]byte(bodyStr)) {
			return json.RawMessage(bodyStr)
		}
		if json.Valid(proxy.Body) {
			return proxy.Body
		}
		return nil
	}

	isProxyEvent := func(data json.RawMessage) bool {
		var check struct {
			HTTPMethod string `json:"httpMethod"`
		}
		return json.Unmarshal(data, &check) == nil && check.HTTPMethod != ""
	}

	// Pass 1: filename prefix match (post-batch.json, patch-status.json …)
	for name, data := range events {
		if !strings.HasPrefix(strings.ToLower(name), lm) {
			continue
		}
		if body := extractProxyBody(data); body != nil {
			return body
		}
		if !isProxyEvent(data) {
			return data
		}
	}

	// Pass 2: proxy event with matching httpMethod
	for _, data := range events {
		if body := extractProxyBody(data); body != nil {
			return body
		}
	}

	// Pass 3: any plain JSON object
	for _, data := range events {
		if !isProxyEvent(data) {
			return data
		}
	}
	return nil
}

// ResourceCounts returns how many of each resource kind the account holds,
// using only list lengths so it stays cheap enough for the accounts view.
// Kinds with no resources are omitted.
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
			// Every account gets an implicit "default" cluster; it isn't
			// something the user created.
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

// overviewCacheWindow is how long a computed overview is shared between
// pollers. The dashboard polls every five seconds, so a window of a second or
// two collapses several tabs, an MCP client and a just-opened page onto one
// computation without anything noticing a stale second.
const overviewCacheWindow = 1500 * time.Millisecond

// overviewCache holds the most recently computed overview body and its ETag.
// It is what keeps the number of tabs open from multiplying the work: the
// second tab to poll within the window is served the first one's bytes.
type overviewCache struct {
	mu        sync.Mutex
	body      []byte
	etag      string
	computed  time.Time
	computing bool
	// waiters lets a poller that arrives during a computation wait for it
	// rather than starting a second one.
	waiters chan struct{}
}

// serve writes the cached body, recomputing it when the window has passed or
// nothing is cached. build is called at most once per window however many
// pollers arrive.
func (c *overviewCache) serve(w http.ResponseWriter, r *http.Request, build func() ([]byte, error)) {
	c.mu.Lock()
	if c.body != nil && time.Since(c.computed) < overviewCacheWindow {
		body, etag := c.body, c.etag
		c.mu.Unlock()
		writeOverviewBody(w, r, body, etag)
		return
	}
	if c.computing {
		// A computation is in flight. Wait for it rather than duplicating the
		// work, then use whatever it produced.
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
		// The computation finished but nothing usable was cached (an error, or
		// it landed as another window's edge). Fall through and compute.
	}
	c.computing = true
	c.waiters = make(chan struct{})
	wait := c.waiters
	c.mu.Unlock()

	body, err := build()

	c.mu.Lock()
	if err == nil {
		c.body = body
		c.etag = overviewETag(body)
		c.computed = time.Now()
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

// overviewETag is a content hash of the response, so an unchanged overview
// answers a conditional request with 304 and no body. Keying it on the content
// rather than on a change counter is what makes it safe: there is no
// notification channel to miss, so the tag cannot go stale.
func overviewETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// writeOverviewBody serves a pre-encoded overview, answering 304 when the caller
// already has it.
func writeOverviewBody(w http.ResponseWriter, r *http.Request, body []byte, etag string) {
	w.Header().Set("Content-Type", "application/json")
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

// buildOverview assembles the overview and encodes it once, so the bytes can be
// shared between pollers and hashed for an ETag.
func (h *Handler) buildOverview() ([]byte, error) {
	gateways := h.apigw.ListAPIs()
	var v1APIs []*types.RestAPI
	if h.apigwv1 != nil {
		v1APIs = h.apigwv1.ListAPIs()
	}

	functions, err := h.lambda.ListFunctions()
	if err != nil {
		return nil, err
	}

	queues := h.sqs.ListQueues("")
	topics := make([]*types.SNSTopic, 0)
	subscriptions := make([]*types.SNSSubscription, 0)
	if h.sns != nil {
		topics = h.sns.ListTopics()
		subscriptions = h.sns.ListSubscriptions()
	}
	secrets := h.secrets.ListSecrets()
	buckets := h.s3.ListBuckets()
	logGroups := h.logs.ListGroups()
	infraResults := []infrasvc.ProbeResult{}
	if h.infra != nil {
		infraResults = h.infra.ResultsForAccount(h.cfg.AccountID)
	}
	dynamoTables, dynamoStreams, dynamoRawTables, dynamoWarnings := h.listDynamoOverview()

	var esmMappings []*types.EventSourceMapping
	if h.esm != nil {
		esmMappings = h.esm.ListMappings("", "")
	}
	// Every bus's rules: flush reads this overview, so a rule hidden here
	// would survive a flush.
	var eventBridgeRules []*types.EventBridgeRule
	var eventBuses []*types.EventBridgeEventBus
	if h.eventbridge != nil {
		eventBridgeRules = h.eventbridge.AllRules()
		eventBuses = h.eventbridge.CustomEventBuses()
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
	services := []string{"apigateway", "apigatewayv2", "lambda", "s3", "sqs", "sns", "dynamodb", "secretsmanager", "eventsource", "eventbridge", "stepfunctions", "cognito-idp", "kms"}
	if ecsData != nil {
		services = append(services, "ecs")
	}

	resp := overviewResponse{
		Status:    "running",
		Timestamp: time.Now().UTC(),
		Services:  services,
		Config: overviewConfig{
			Region:             h.cfg.Region,
			AccountID:          h.cfg.AccountID,
			Endpoint:           h.cfg.Endpoint(),
			DataDir:            h.cfg.DataDir,
			UIEnabled:          h.cfg.UIEnabled,
			RedisViewerEnabled: h.redisViewerEnabled(),
			Version:            h.cfg.Version,
		},
		Counts: overviewCounts{
			Gateways:            len(gateways) + len(v1APIs),
			Functions:           len(functions),
			Queues:              len(queues),
			Topics:              len(topics),
			Subscriptions:       len(subscriptions),
			Secrets:             len(secrets),
			Buckets:             len(buckets),
			DynamoDBTables:      len(dynamoTables),
			DynamoDBStreams:     len(dynamoStreams),
			LogGroups:           len(logGroups),
			EventSourceMappings: len(esmMappings),
			EventBridgeRules:    len(eventBridgeRules),
			StateMachines:       len(stateMachines),
			CognitoPools:        len(cognitoPools),
		},
		Gateways:            make([]gatewaySummary, 0, len(gateways)),
		Functions:           make([]functionSummary, 0, len(functions)),
		Queues:              make([]queueSummary, 0, len(queues)),
		Topics:              make([]topicSummary, 0, len(topics)),
		Subscriptions:       make([]subscriptionSummary, 0, len(subscriptions)),
		Secrets:             make([]secretSummary, 0, len(secrets)),
		Buckets:             make([]s3BucketSummary, 0, len(buckets)),
		DynamoDBTables:      dynamoTables,
		DynamoDBStreams:     dynamoStreams,
		EventSourceMappings: make([]esmSummary, 0, len(esmMappings)),
		EventBridgeRules:    make([]eventBridgeRuleSummary, 0, len(eventBridgeRules)),
		StateMachines:       make([]stateMachineSummary, 0, len(stateMachines)),
		CognitoPools:        cognitoPools,
		ECS:                 ecsData,
		Infrastructure:      infraResults,
		Connections:         inferInfraConnections(functions, infraResults, h.secretValueLookup(secrets)),
		RecentTraces:        h.recentTraces(),
		Warnings:            dynamoWarnings,
	}
	resp.Connections = append(resp.Connections, inferDynamoTableConnections(functions, dynamoRawTables)...)

	// Event source mappings
	for _, m := range esmMappings {
		sourceType := normalizeEventSourceType(m)
		sourceName := eventSourceDisplayName(m)
		resp.EventSourceMappings = append(resp.EventSourceMappings, esmSummary{
			EventSourceArn: m.EventSourceArn,
			SourceType:     sourceType,
			SourceName:     sourceName,
			UUID:           m.UUID,
			QueueName:      m.QueueName,
			FunctionName:   m.FunctionName,
			BatchSize:      m.BatchSize,
			State:          m.State,
			LastResult:     m.LastProcessingResult,
			FilterCriteria: m.FilterCriteria,
		})

		targetKind := "sqs-lambda"
		sourceFunction := m.QueueName
		if sourceType == "dynamodb-stream" {
			targetKind = "dynamodb-stream-lambda"
			sourceFunction = sourceName
		}
		resp.Connections = append(resp.Connections, infraConnection{
			SourceFunction: sourceFunction,
			TargetID:       m.FunctionName,
			TargetName:     m.FunctionName,
			TargetKind:     targetKind,
			Evidence:       "esm",
			Source:         m.UUID,
			FilterCriteria: m.FilterCriteria,
		})
	}

	// EventBridge scheduled-rule summaries + EventBridge→Lambda connections.
	for _, rule := range eventBridgeRules {
		targets := make([]eventBridgeTargetSummary, 0, len(rule.Targets))
		for _, target := range rule.Targets {
			summary := eventBridgeTargetSummary{
				ID:            target.ID,
				Arn:           target.Arn,
				LastResult:    target.LastResult,
				LastInvokedAt: target.LastInvokedAt,
				RoleArn:       target.RoleArn,
				Input:         target.Input,
				InputPath:     target.InputPath,
			}
			if target.InputTransformer != nil {
				summary.InputPathsMap = target.InputTransformer.InputPathsMap
				summary.InputTemplate = target.InputTransformer.InputTemplate
			}
			if target.EcsParameters != nil {
				summary.TaskDefinition = target.EcsParameters.TaskDefinitionArn
			}
			if target.SqsParameters != nil {
				summary.MessageGroupID = target.SqsParameters.MessageGroupId
			}
			if target.DeadLetterConfig != nil {
				summary.DeadLetterArn = target.DeadLetterConfig.Arn
			}
			targets = append(targets, summary)
			targetName := lambdaNameFromARNOrName(target.Arn)
			connectionKind := "eventbridge-lambda"
			if queueName, ok := sqsQueueNameFromARN(target.Arn); ok {
				targetName, connectionKind = queueName, "eventbridge-sqs"
			}
			resp.Connections = append(resp.Connections, infraConnection{
				SourceFunction: rule.Name,
				TargetID:       targetName,
				TargetName:     targetName,
				TargetKind:     connectionKind,
				Evidence:       "rule-target",
				Source:         target.ID,
			})
		}
		busName := rule.EventBusName
		if busName == "" {
			busName = "default"
		}
		resp.EventBridgeRules = append(resp.EventBridgeRules, eventBridgeRuleSummary{
			Name:               rule.Name,
			Arn:                rule.Arn,
			EventBusName:       busName,
			ScheduleExpression: rule.ScheduleExpression,
			EventPattern:       rule.EventPattern,
			State:              rule.State,
			Description:        rule.Description,
			LastRunAt:          rule.LastRunAt,
			NextRunAt:          rule.NextRunAt,
			LastResult:         rule.LastResult,
			Targets:            targets,
		})
	}
	sort.SliceStable(resp.EventBridgeRules, func(i, j int) bool { return resp.EventBridgeRules[i].Name < resp.EventBridgeRules[j].Name })
	for _, bus := range eventBuses {
		resp.EventBuses = append(resp.EventBuses, eventBusSummary{Name: bus.Name, Arn: bus.Arn, Description: bus.Description, Tags: bus.Tags})
	}

	// Step Functions state machine summaries (with their recent executions).
	for _, sm := range stateMachines {
		var execs []stateMachineExecutionSummary
		if h.stepfunctions != nil {
			// Ask for only the executions that get surfaced, so the store
			// copies that many rather than every run the machine ever made.
			// ListExecutions is already newest-first.
			list, _ := h.stepfunctions.ListExecutions(sm.Arn, "", maxOverviewExecutions)
			execs = make([]stateMachineExecutionSummary, 0, len(list))
			for _, ex := range list {
				summary := stateMachineExecutionSummary{
					Arn:       ex.Arn,
					Name:      ex.Name,
					Status:    ex.Status,
					StartDate: ex.StartDate.UTC().Format(time.RFC3339),
					Output:    ex.Output,
					Error:     ex.Error,
					Cause:     ex.Cause,
					TraceID:   ex.TraceID,
				}
				if ex.StopDate != nil {
					summary.StopDate = ex.StopDate.UTC().Format(time.RFC3339)
				}
				summary.Events = make([]stateMachineEventSummary, 0, len(ex.History))
				for _, evt := range ex.History {
					summary.Events = append(summary.Events, stateMachineEventSummary{
						ID:        evt.ID,
						Type:      evt.Type,
						Timestamp: evt.Timestamp.UTC().Format(time.RFC3339),
						Details:   evt.Details,
					})
				}
				execs = append(execs, summary)
			}
		}
		resp.StateMachines = append(resp.StateMachines, stateMachineSummary{
			Name:       sm.Name,
			Arn:        sm.Arn,
			Type:       sm.Type,
			Status:     sm.Status,
			RoleArn:    sm.RoleArn,
			Definition: sm.Definition,
			CreatedAt:  sm.CreatedAt.UTC().Format(time.RFC3339),
			Tags:       sm.Tags,
			Executions: execs,
		})
	}
	sort.Slice(resp.StateMachines, func(i, j int) bool { return resp.StateMachines[i].Name < resp.StateMachines[j].Name })

	// S3→Lambda notification connections
	for _, b := range buckets {
		notifCfg := h.s3.GetBucketNotificationConfiguration(b.Name)
		if notifCfg == nil {
			continue
		}
		for _, lc := range notifCfg.LambdaConfigurations {
			resp.Connections = append(resp.Connections, infraConnection{
				SourceFunction: b.Name,
				TargetID:       lc.LambdaFunctionName,
				TargetName:     lc.LambdaFunctionName,
				TargetKind:     "s3-lambda",
				Evidence:       "notification",
				Source:         lc.ID,
			})
		}
	}

	gatewaySummaries, gatewayConns, gatewayWarnings := h.collectGateways(codeSHAs(functions))
	resp.Gateways = append(resp.Gateways, gatewaySummaries...)
	resp.Connections = append(resp.Connections, gatewayConns...)
	resp.Warnings = append(resp.Warnings, gatewayWarnings...)

	for _, fn := range functions {
		environmentKeys := make([]string, 0, len(fn.Environment))
		for key := range fn.Environment {
			environmentKeys = append(environmentKeys, key)
		}
		sort.Strings(environmentKeys)
		metrics := h.lambda.GetFunctionMetrics(fn.FunctionName)
		var lastInvokedAt *time.Time
		if !metrics.LastInvokedAt.IsZero() {
			t := metrics.LastInvokedAt
			lastInvokedAt = &t
		}
		resp.Functions = append(resp.Functions, functionSummary{
			Name:              fn.FunctionName,
			Arn:               fn.FunctionArn,
			Runtime:           string(fn.Runtime),
			State:             string(fn.State),
			TimeoutSec:        fn.Timeout,
			MemoryMB:          fn.MemorySize,
			CodeSize:          fn.CodeSize,
			MessagesProcessed: metrics.MessagesProcessed,
			Invocations:       metrics.Invocations,
			LastInvokedAt:     lastInvokedAt,
			Version:           fn.Version,
			LastModified:      fn.LastModified,
			Layers:            len(fn.Layers),
			Tags:              cloneStringMap(fn.Tags),
			TagCount:          len(fn.Tags),
			EnvironmentKeys:   environmentKeys,
			KMSKeyArn:         fn.KMSKeyArn,
		})
	}
	sort.Slice(resp.Functions, func(i, j int) bool { return resp.Functions[i].Name < resp.Functions[j].Name })

	for _, q := range queues {
		dlqName := ""
		if q.DeadLetterTargetArn != "" {
			parts := strings.Split(q.DeadLetterTargetArn, ":")
			if len(parts) > 0 {
				dlqName = parts[len(parts)-1]
			}
		}
		summary := queueSummary{
			Name:             q.QueueName,
			URL:              q.QueueUrl,
			Arn:              q.QueueArn,
			FIFO:             q.FifoQueue,
			VisibilitySec:    q.VisibilityTimeout,
			WaitTimeSec:      q.ReceiveMessageWaitTimeSeconds,
			ProcessedCount:   q.ProcessedCount,
			CreatedTimestamp: q.CreatedTimestamp,
			DLQName:          dlqName,
			MaxReceiveCount:  q.MaxReceiveCount,
			Tags:             cloneStringMap(q.Tags),
			TagCount:         len(q.Tags),
		}
		if h.sqs != nil {
			if rule, ok := h.sqs.GetDisruptorRule(q.QueueName); ok && rule.Enabled {
				summary.DisruptEnabled = true
				summary.DisruptFailureRate = rule.FailureRate
				summary.DisruptCode = rule.Code
			}
		}

		if dlqName != "" {
			resp.Connections = append(resp.Connections, infraConnection{
				SourceFunction: q.QueueName,
				TargetID:       dlqName,
				TargetName:     dlqName,
				TargetKind:     "queue-dlq",
				Evidence:       "dlq-config",
				Source:         q.QueueArn,
			})
		}

		attrs, err := h.sqs.GetQueueAttributes(q.QueueName, []string{
			"ApproximateNumberOfMessages",
			"ApproximateNumberOfMessagesNotVisible",
			"ApproximateNumberOfMessagesDelayed",
			"ApproximateNumberOfMessagesStale",
		})
		if err != nil {
			resp.Warnings = append(resp.Warnings, "queue metrics unavailable for "+q.QueueName)
		} else {
			summary.ApproxVisible = parseInt(attrs["ApproximateNumberOfMessages"])
			summary.ApproxInFlight = parseInt(attrs["ApproximateNumberOfMessagesNotVisible"])
			summary.ApproxDelayed = parseInt(attrs["ApproximateNumberOfMessagesDelayed"])
			summary.ApproxStale = parseInt(attrs["ApproximateNumberOfMessagesStale"])
		}

		msgs, err := h.sqs.PeekMessages(q.QueueName, 8)
		if err != nil {
			resp.Warnings = append(resp.Warnings, "queue messages unavailable for "+q.QueueName)
		} else {
			now := time.Now().UnixMilli()
			summary.RecentMessages = make([]queueMessage, 0, len(msgs))
			for _, msg := range msgs {
				state := "visible"
				if msg.Stale {
					state = "stale"
				} else if msg.DelayUntil > now {
					state = "delayed"
				} else if msg.VisibleAt > now {
					state = "inflight"
				}
				summary.RecentMessages = append(summary.RecentMessages, queueMessage{
					ID:           msg.MessageId,
					Body:         truncateText(msg.Body, 160),
					State:        state,
					SentAt:       msg.SentTimestamp,
					ReceiveCount: msg.ApproximateReceiveCount,
					RetryCount:   parseDLQRetryCount(msg.MessageAttributes),
				})
			}
		}

		resp.Queues = append(resp.Queues, summary)
	}
	sort.Slice(resp.Queues, func(i, j int) bool { return resp.Queues[i].Name < resp.Queues[j].Name })

	subscriptionsByTopicArn := make(map[string]int, len(topics))
	for _, sub := range subscriptions {
		subscriptionsByTopicArn[sub.TopicArn]++
	}
	for _, topic := range topics {
		resp.Topics = append(resp.Topics, topicSummary{
			Name:             topic.Name,
			Arn:              topic.TopicArn,
			FIFO:             topic.FifoTopic,
			Subscriptions:    subscriptionsByTopicArn[topic.TopicArn],
			CreatedTimestamp: topic.CreatedTimestamp,
			Tags:             cloneStringMap(topic.Tags),
			TagCount:         len(topic.Tags),
		})
	}
	sort.Slice(resp.Topics, func(i, j int) bool { return resp.Topics[i].Name < resp.Topics[j].Name })

	for _, sub := range subscriptions {
		topicName := topicNameFromARN(sub.TopicArn)
		resp.Subscriptions = append(resp.Subscriptions, subscriptionSummary{
			SubscriptionArn:    sub.SubscriptionArn,
			TopicArn:           sub.TopicArn,
			TopicName:          topicName,
			Protocol:           sub.Protocol,
			Endpoint:           sub.Endpoint,
			RawMessageDelivery: sub.RawMessageDelivery,
			FilterPolicy:       sub.FilterPolicy,
			FilterPolicyScope:  sub.FilterPolicyScope,
		})

		kind := ""
		targetID := sub.Endpoint
		targetName := sub.Endpoint
		switch strings.ToLower(sub.Protocol) {
		case "sqs":
			kind = "sns-sqs"
			targetName = queueNameFromEndpoint(sub.Endpoint)
			targetID = targetName
		case "lambda":
			kind = "sns-lambda"
			targetName = lambdaNameFromARNOrName(sub.Endpoint)
			targetID = targetName
		default:
			// unsupported target types are omitted from topology connections.
		}
		if kind != "" {
			resp.Connections = append(resp.Connections, infraConnection{
				SourceFunction: topicName,
				TargetID:       targetID,
				TargetName:     targetName,
				TargetKind:     kind,
				Evidence:       "subscription",
				Source:         sub.SubscriptionArn,
			})
		}
	}
	sort.Slice(resp.Subscriptions, func(i, j int) bool {
		if resp.Subscriptions[i].TopicName == resp.Subscriptions[j].TopicName {
			return resp.Subscriptions[i].SubscriptionArn < resp.Subscriptions[j].SubscriptionArn
		}
		return resp.Subscriptions[i].TopicName < resp.Subscriptions[j].TopicName
	})

	for _, secret := range secrets {
		resp.Secrets = append(resp.Secrets, secretSummary{
			Name:            secret.Name,
			Arn:             secret.ARN,
			Description:     secret.Description,
			VersionID:       secret.VersionId,
			Tags:            secretTagsToMap(secret.Tags),
			TagCount:        len(secret.Tags),
			CreatedDate:     secret.CreatedDate,
			LastChangedDate: secret.LastChangedDate,
			KmsKeyID:        secret.KmsKeyId,
		})
	}
	sort.Slice(resp.Secrets, func(i, j int) bool { return resp.Secrets[i].Name < resp.Secrets[j].Name })

	for _, b := range buckets {
		notifCfg := h.s3.GetBucketNotificationConfiguration(b.Name)
		hasNotifications := notifCfg != nil && len(notifCfg.LambdaConfigurations) > 0
		resp.Buckets = append(resp.Buckets, s3BucketSummary{
			Name:             b.Name,
			Objects:          h.s3.ObjectCount(b.Name),
			TotalSize:        h.s3.TotalSize(b.Name),
			CreatedDate:      b.CreationDate,
			HasNotifications: hasNotifications,
			PreviewObjects:   h.bucketPreviewObjects(b.Name, 12),
		})
	}
	sort.Slice(resp.Buckets, func(i, j int) bool { return resp.Buckets[i].Name < resp.Buckets[j].Name })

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
		Clusters:        make([]ecsClusterSummary, 0),
		Services:        make([]ecsServiceSummary, 0),
		Tasks:           make([]ecsTaskSummary, 0),
		TaskDefinitions: make([]ecsTaskDefinitionSummary, 0),
	}

	// Task definitions are listed as light refs, so the overview names every
	// revision without describing (and therefore deep-cloning) each one, and
	// without paging: refs are already in family/revision order.
	for _, ref := range h.ecs.ListTaskDefinitionRefs() {
		overview.TaskDefinitions = append(overview.TaskDefinitions, ecsTaskDefinitionSummary{
			Arn:               ref.Arn,
			TaskDefinitionArn: ref.Arn,
			Name:              ref.Family,
			Family:            ref.Family,
			Revision:          ref.Revision,
			Status:            ref.Status,
		})
	}

	clusterList, err := h.ecs.ListClusters(&types.ListClustersInput{})
	if err != nil || clusterList == nil || len(clusterList.ClusterArns) == 0 {
		return overview
	}

	clusterDetails, err := h.ecs.DescribeClusters(&types.DescribeClustersInput{
		Clusters: clusterList.ClusterArns,
	})
	if err != nil || clusterDetails == nil {
		return overview
	}

	for _, cluster := range clusterDetails.Clusters {
		overview.Clusters = append(overview.Clusters, ecsClusterSummary{
			Name:           cluster.ClusterName,
			Arn:            cluster.ClusterArn,
			Status:         cluster.Status,
			RunningTasks:   cluster.RunningTasksCount,
			PendingTasks:   cluster.PendingTasksCount,
			ActiveServices: cluster.ActiveServicesCount,
		})

		serviceList, err := h.ecs.ListServices(&types.ListServicesInput{Cluster: cluster.ClusterArn})
		if err == nil && serviceList != nil && len(serviceList.ServiceArns) > 0 {
			serviceDetails, describeErr := h.ecs.DescribeServices(&types.DescribeServicesInput{
				Cluster:  cluster.ClusterArn,
				Services: serviceList.ServiceArns,
			})
			if describeErr == nil && serviceDetails != nil {
				for _, service := range serviceDetails.Services {
					summary := ecsServiceSummary{
						Name:              service.ServiceName,
						Arn:               service.ServiceArn,
						ClusterArn:        service.ClusterArn,
						TaskDefinitionArn: service.TaskDefinitionArn,
						DesiredCount:      service.DesiredCount,
						RunningCount:      service.RunningCount,
						PendingCount:      service.PendingCount,
						Status:            service.Status,
						LaunchType:        service.LaunchType,
					}
					if endpoint := h.cfg.Endpoint(); endpoint != "" && h.cfg.AccountID != "" {
						summary.ProxyURL = endpoint + "/_ecs/" + h.cfg.AccountID + "/" +
							cluster.ClusterName + "/" + service.ServiceName + "/"
					}
					overview.Services = append(overview.Services, summary)
				}
			}
		}

		taskList, err := h.ecs.ListTasks(&types.ListTasksInput{Cluster: cluster.ClusterArn})
		if err == nil && taskList != nil && len(taskList.TaskArns) > 0 {
			taskDetails, describeErr := h.ecs.DescribeTasks(&types.DescribeTasksInput{
				Cluster: cluster.ClusterArn,
				Tasks:   taskList.TaskArns,
			})
			if describeErr == nil && taskDetails != nil {
				for _, task := range taskDetails.Tasks {
					var containers []ecsTaskContainerSummary
					for _, c := range task.Containers {
						var bindings []ecsNetworkBindingSummary
						for _, nb := range c.NetworkBindings {
							bindings = append(bindings, ecsNetworkBindingSummary{
								ContainerPort: nb.ContainerPort,
								HostPort:      nb.HostPort,
								Protocol:      nb.Protocol,
								BindIP:        nb.BindIP,
							})
						}
						containers = append(containers, ecsTaskContainerSummary{
							Name:            c.Name,
							LastStatus:      c.LastStatus,
							ExitCode:        c.ExitCode,
							Reason:          c.Reason,
							HealthStatus:    c.HealthStatus,
							NetworkBindings: bindings,
						})
					}
					overview.Tasks = append(overview.Tasks, ecsTaskSummary{
						Arn:               task.TaskArn,
						ClusterArn:        task.ClusterArn,
						TaskDefinitionArn: task.TaskDefinitionArn,
						Group:             task.Group,
						LaunchType:        task.LaunchType,
						LastStatus:        task.LastStatus,
						DesiredStatus:     task.DesiredStatus,
						StartedAt:         task.StartedAt,
						StoppedAt:         task.StoppedAt,
						StoppedReason:     task.StoppedReason,
						StopCode:          task.StopCode,
						HealthStatus:      task.HealthStatus,
						Containers:        containers,
					})
				}
			}
		}
	}

	sort.Slice(overview.Clusters, func(i, j int) bool {
		return overview.Clusters[i].Name < overview.Clusters[j].Name
	})
	sort.Slice(overview.Services, func(i, j int) bool {
		if overview.Services[i].ClusterArn == overview.Services[j].ClusterArn {
			return overview.Services[i].Name < overview.Services[j].Name
		}
		return overview.Services[i].ClusterArn < overview.Services[j].ClusterArn
	})
	sort.Slice(overview.Tasks, func(i, j int) bool {
		return overview.Tasks[i].Arn < overview.Tasks[j].Arn
	})
	sort.Slice(overview.TaskDefinitions, func(i, j int) bool {
		if overview.TaskDefinitions[i].Family == overview.TaskDefinitions[j].Family {
			return overview.TaskDefinitions[i].Revision < overview.TaskDefinitions[j].Revision
		}
		return overview.TaskDefinitions[i].Family < overview.TaskDefinitions[j].Family
	})

	return overview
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
	warnings := make([]string, 0)

	for _, name := range names {
		table, describeErr := h.dynamodb.DescribeTable(name)
		if describeErr != nil {
			warnings = append(warnings, "dynamodb table unavailable for "+name)
			continue
		}
		rawTables = append(rawTables, table)
		billingMode := ""
		if table.BillingModeSummary != nil {
			billingMode = table.BillingModeSummary.BillingMode
		}
		tables = append(tables, dynamodbTableSummary{
			Name:              table.TableName,
			Arn:               table.TableArn,
			Status:            table.TableStatus,
			CreatedDate:       dynamoCreationTime(table.CreationDateTime),
			BillingMode:       billingMode,
			ItemCount:         table.ItemCount,
			KeySchema:         formatDynamoKeySchema(table.KeySchema),
			LocalIndexes:      len(table.LocalSecondaryIndexes),
			GlobalIndexes:     len(table.GlobalSecondaryIndexes),
			StreamEnabled:     table.StreamSpecification != nil && table.StreamSpecification.StreamEnabled,
			StreamArn:         table.LatestStreamArn,
			StreamViewType:    dynamoStreamViewType(table),
			LatestStreamLabel: table.LatestStreamLabel,
		})
		if table.LatestStreamArn != "" {
			streams = append(streams, dynamodbStreamSummary{
				TableName:    table.TableName,
				StreamArn:    table.LatestStreamArn,
				StreamLabel:  table.LatestStreamLabel,
				StreamStatus: "ENABLED",
				StreamView:   dynamoStreamViewType(table),
				CreatedDate:  dynamoCreationTime(table.CreationDateTime),
				ShardCount:   1,
			})
		}
	}

	sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	sort.Slice(streams, func(i, j int) bool {
		if streams[i].TableName == streams[j].TableName {
			return streams[i].StreamArn < streams[j].StreamArn
		}
		return streams[i].TableName < streams[j].TableName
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
	nanos := int64((value - float64(secs)) * float64(time.Second))
	return time.Unix(secs, nanos).UTC()
}

func formatDynamoKeySchema(schema []types.DynamoDBKeySchemaElement) string {
	parts := make([]string, 0, len(schema))
	for _, element := range schema {
		role := strings.ToUpper(strings.TrimSpace(element.KeyType))
		switch role {
		case "HASH":
			role = "PK"
		case "RANGE":
			role = "SK"
		}
		if element.AttributeName == "" {
			continue
		}
		parts = append(parts, element.AttributeName+" ("+role+")")
	}
	if len(parts) == 0 {
		return "--"
	}
	return strings.Join(parts, " · ")
}

func normalizeEventSourceType(mapping *types.EventSourceMapping) string {
	if mapping == nil {
		return ""
	}
	if normalized := strings.ToLower(strings.TrimSpace(mapping.SourceType)); normalized != "" {
		return normalized
	}
	if strings.HasPrefix(mapping.EventSourceArn, "arn:aws:dynamodb:") {
		return "dynamodb-stream"
	}
	return "sqs"
}

func eventSourceDisplayName(mapping *types.EventSourceMapping) string {
	if mapping == nil {
		return ""
	}
	if value := strings.TrimSpace(mapping.SourceName); value != "" {
		return value
	}
	if value := strings.TrimSpace(mapping.QueueName); value != "" {
		return value
	}
	return strings.TrimSpace(mapping.EventSourceArn)
}

// recentTraces returns the last 50 traces from the store, or nil if none.
func (h *Handler) recentTraces() []*tracesvc.Trace {
	if h.traceStore == nil {
		return nil
	}
	t := h.traceStore.RecentFor(h.cfg.AccountID, 50)
	if len(t) == 0 {
		return nil
	}
	return t
}

// bucketPreviewObjects returns the bucket's newest objects for the dashboard.
// It reads the store's maintained index, so it costs the same whether the
// bucket holds ten objects or ten thousand — where listing with a large
// MaxResults read and parsed every object's metadata to show a dozen.
func (h *Handler) bucketPreviewObjects(bucket string, limit int) []s3BucketObjectPreview {
	if h.s3 == nil || limit <= 0 {
		return nil
	}

	objects, err := h.s3.RecentObjects(bucket, limit)
	if err != nil || len(objects) == 0 {
		return nil
	}

	previews := make([]s3BucketObjectPreview, 0, len(objects))
	for _, object := range objects {
		previews = append(previews, s3BucketObjectPreview{
			Key:          object.Key,
			Size:         object.Size,
			LastModified: object.LastModified,
			ContentType:  object.ContentType,
		})
	}
	return previews
}

// FunctionEnvironment returns variable values for one function on demand.
func (h *Handler) FunctionEnvironment(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "function name is required")
		return
	}
	fn, err := h.lambda.GetFunction(name)
	if err != nil {
		if errors.Is(err, lambdasvc.ErrFunctionNotFound) {
			writeError(w, http.StatusNotFound, "function not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load function environment")
		return
	}
	variables := cloneStringMap(fn.Environment)
	if variables == nil {
		variables = map[string]string{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":      fn.FunctionName,
		"variables": variables,
	})
}

type invokeFunctionRequest struct {
	Payload        json.RawMessage `json:"payload"`
	InvocationType string          `json:"invocationType"`
}

type invokeFunctionResponse struct {
	StatusCode    int    `json:"statusCode"`
	Payload       string `json:"payload"`
	FunctionError string `json:"functionError,omitempty"`
	Logs          string `json:"logs,omitempty"`
	RequestID     string `json:"requestId,omitempty"`
	LogGroup      string `json:"logGroup,omitempty"`
	LogStream     string `json:"logStream,omitempty"`
	DurationMs    int64  `json:"durationMs"`
	TraceID       string `json:"traceId,omitempty"`
}

// InvokeFunction executes a function directly from the dashboard and records its trace.
func (h *Handler) InvokeFunction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "function name is required")
		return
	}
	if h.lambda == nil {
		writeError(w, http.StatusServiceUnavailable, "lambda service unavailable")
		return
	}

	var req invokeFunctionRequest
	if r.Body != nil {
		bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(bodyBytes) > 0 {
			if err := json.Unmarshal(bodyBytes, &req); err != nil {
				req.Payload = bodyBytes
			}
		}
	}

	invType := strings.TrimSpace(req.InvocationType)
	if invType == "" {
		invType = "RequestResponse"
	}

	payloadBytes := []byte(req.Payload)
	var rawPayload string
	if err := json.Unmarshal(req.Payload, &rawPayload); err == nil {
		payloadBytes = []byte(rawPayload)
	}
	if len(payloadBytes) == 0 {
		payloadBytes = []byte("{}")
	}

	traceID := uuid.NewString()[:8]
	start := time.Now()

	input := &types.InvokeInput{
		FunctionName:   name,
		Payload:        payloadBytes,
		InvocationType: invType,
		LogType:        "Tail",
	}

	output, err := h.lambda.Invoke(r.Context(), input)
	durationMs := time.Since(start).Milliseconds()

	statusCode := 200
	spanStatus := "ok"
	functionError := ""
	if err != nil {
		statusCode = 500
		spanStatus = "error"
		functionError = err.Error()
	} else if output != nil && output.FunctionError != "" {
		spanStatus = "error"
		functionError = output.FunctionError
		if output.StatusCode > 0 {
			statusCode = output.StatusCode
		}
	} else if output != nil && output.StatusCode > 0 {
		statusCode = output.StatusCode
	}

	if h.traceStore != nil {
		h.traceStore.Add(&tracesvc.Trace{
			ID:            traceID,
			CorrelationID: traceID,
			StartedAt:     start,
			DurationMs:    durationMs,
			Status:        statusCode,
			Spans: []tracesvc.Span{
				{Kind: "lambda", Name: name, DurationMs: durationMs, Status: spanStatus},
			},
		})
	}

	resp := invokeFunctionResponse{
		StatusCode:    statusCode,
		FunctionError: functionError,
		DurationMs:    durationMs,
		TraceID:       traceID,
	}

	if output != nil {
		resp.Payload = string(output.Payload)
		resp.RequestID = output.RequestID
		resp.LogGroup = output.LogGroup
		resp.LogStream = output.LogStream
		if output.LogResult != "" {
			if decoded, decErr := base64.StdEncoding.DecodeString(output.LogResult); decErr == nil {
				resp.Logs = string(decoded)
			} else {
				resp.Logs = output.LogResult
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// SecretValue returns a single secret value by secret name.
func (h *Handler) SecretValue(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "secret name is required")
		return
	}
	if h.secrets == nil {
		writeError(w, http.StatusInternalServerError, "secrets service unavailable")
		return
	}

	secret, err := h.secrets.GetSecretValue(name)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	value := secret.SecretString
	valueType := "string"
	if value == "" && len(secret.SecretBinary) > 0 {
		value = base64.StdEncoding.EncodeToString(secret.SecretBinary)
		valueType = "binary"
	} else if value == "" {
		valueType = "empty"
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"name":      secret.Name,
		"value":     value,
		"valueType": valueType,
	})
}

// QueueMessages returns recent queue messages for a single queue.
func (h *Handler) QueueMessages(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "queue name is required")
		return
	}

	limit := 20
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			writeError(w, http.StatusBadRequest, "limit must be an integer")
			return
		}
		limit = parsed
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}

	msgs, err := h.sqs.PeekMessages(name, limit)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	now := time.Now().UnixMilli()
	result := make([]queueMessage, 0, len(msgs))
	for _, msg := range msgs {
		state := "visible"
		if msg.Stale {
			state = "stale"
		} else if msg.DelayUntil > now {
			state = "delayed"
		} else if msg.VisibleAt > now {
			state = "inflight"
		}
		result = append(result, queueMessage{
			ID:           msg.MessageId,
			Body:         msg.Body,
			State:        state,
			SentAt:       msg.SentTimestamp,
			ReceiveCount: msg.ApproximateReceiveCount,
			RetryCount:   parseDLQRetryCount(msg.MessageAttributes),
		})
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"queue":    name,
		"messages": result,
	})
}

func parseDLQRetryCount(attrs map[string]*types.MessageAttribute) int {
	if len(attrs) == 0 {
		return 0
	}
	attr := attrs["TarnRetryCount"]
	if attr == nil {
		return 0
	}
	value, err := strconv.Atoi(strings.TrimSpace(attr.StringValue))
	if err != nil || value < 0 {
		return 0
	}
	return value
}

type sendQueueMessageRequest struct {
	Body                   string                             `json:"body"`
	DelaySeconds           int                                `json:"delaySeconds,omitempty"`
	MessageGroupID         string                             `json:"messageGroupId,omitempty"`
	MessageDeduplicationID string                             `json:"messageDeduplicationId,omitempty"`
	Attributes             map[string]*types.MessageAttribute `json:"attributes,omitempty"`
}

// SendQueueMessage sends a message to the specified queue.
func (h *Handler) SendQueueMessage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "queue name is required")
		return
	}
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}

	var req sendQueueMessageRequest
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
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "invalid") {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"messageId": msg.MessageId,
		"md5OfBody": msg.MD5OfBody,
	})
}

// PurgeQueue removes all messages from the specified queue.
func (h *Handler) PurgeQueue(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "queue name is required")
		return
	}
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}

	if err := h.sqs.PurgeQueue(name); err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"queue":  name,
	})
}

// DeleteQueueMessage deletes a single message from the queue by ID or receipt handle.
func (h *Handler) DeleteQueueMessage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	messageID := r.PathValue("id")
	if name == "" || messageID == "" {
		writeError(w, http.StatusBadRequest, "queue name and message id are required")
		return
	}
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}

	if err := h.sqs.DeleteMessageByID(name, messageID); err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":    "ok",
		"messageId": messageID,
	})
}

type redriveQueueMessagesRequest struct {
	TargetQueue string `json:"targetQueue,omitempty"`
	MaxMessages int    `json:"maxMessages,omitempty"`
}

// RedriveQueueMessages redrives messages from a dead letter queue back to the target queue.
func (h *Handler) RedriveQueueMessages(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "queue name is required")
		return
	}
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}

	var req redriveQueueMessagesRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	}

	fromQueue := name
	toQueue := strings.TrimSpace(req.TargetQueue)

	// If target queue is not specified, infer it:
	if toQueue == "" {
		cfg, err := h.sqs.GetQueue(name)
		if err == nil && cfg != nil && cfg.DeadLetterTargetArn != "" {
			dlqName := queueNameFromEndpoint(cfg.DeadLetterTargetArn)
			if dlqName != "" && dlqName != name {
				fromQueue = dlqName
				toQueue = name
			}
		}

		if toQueue == "" {
			allQueues := h.sqs.ListQueues("")
			for _, q := range allQueues {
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
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sourceQueue": fromQueue,
		"targetQueue": toQueue,
		"moved":       moved,
	})
}

// disruptorRulePayload is the JSON body for setting SQS send-failure rules.
// It accepts either a single "queue" or multiple "queues" so the dashboard
// can target one queue from its detail panel or many from a bulk action.
type disruptorRulePayload struct {
	Queue       string   `json:"queue"`
	Queues      []string `json:"queues"`
	Enabled     bool     `json:"enabled"`
	FailureRate int      `json:"failureRate"`
	Code        string   `json:"code"`
	Message     string   `json:"message"`
}

// ListDisruptorRules returns all SQS send-failure rules for this account.
func (h *Handler) ListDisruptorRules(w http.ResponseWriter, r *http.Request) {
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}
	rules := h.sqs.ListDisruptorRules()
	if rules == nil {
		rules = []sqssvc.Rule{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"rules": rules})
}

// SetDisruptorRules creates or replaces SQS send-failure rules for one or
// multiple queues. Rules are in-memory only and do not survive restarts.
func (h *Handler) SetDisruptorRules(w http.ResponseWriter, r *http.Request) {
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}
	var req disruptorRulePayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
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
	code := strings.TrimSpace(req.Code)
	if code == "" {
		code = sqssvc.DisruptCodeServiceUnavailable
	}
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
			QueueName:   name,
			Enabled:     req.Enabled,
			FailureRate: req.FailureRate,
			Code:        code,
			Message:     strings.TrimSpace(req.Message),
		}))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"rules": applied})
}

// ClearDisruptorRules removes SQS send-failure rules. Accepts ?queue=<name>,
// a JSON body {queue|queues}, or ?all=true / empty body to clear everything.
func (h *Handler) ClearDisruptorRules(w http.ResponseWriter, r *http.Request) {
	if h.sqs == nil {
		writeError(w, http.StatusServiceUnavailable, "sqs service unavailable")
		return
	}
	if v := strings.TrimSpace(r.URL.Query().Get("queue")); v != "" {
		h.sqs.ClearDisruptorRule(v)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"cleared": []string{v}})
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("all")) == "true" {
		h.sqs.ClearAllDisruptorRules()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"clearedAll": true})
		return
	}
	var req disruptorRulePayload
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	names := collectDisruptorQueues(req)
	if len(names) == 0 {
		// No target given: clear everything (bulk "disable disruptor" action).
		h.sqs.ClearAllDisruptorRules()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"clearedAll": true})
		return
	}
	for _, name := range names {
		h.sqs.ClearDisruptorRule(name)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"cleared": names})
}

func collectDisruptorQueues(req disruptorRulePayload) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, dup := seen[v]; dup {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	add(req.Queue)
	for _, q := range req.Queues {
		add(q)
	}
	return out
}

// ecsRunTaskRequest is the dashboard run-task trigger payload. Field names
// are camelCase for the UI; it maps onto types.RunTaskInput one-to-one.
type ecsRunTaskRequest struct {
	Cluster        string               `json:"cluster"`
	TaskDefinition string               `json:"taskDefinition"`
	Count          int                  `json:"count"`
	LaunchType     string               `json:"launchType"`
	Overrides      *ecsRunTaskOverrides `json:"overrides,omitempty"`
}

type ecsRunTaskOverrides struct {
	ContainerOverrides []ecsContainerOverride `json:"containerOverrides,omitempty"`
}

type ecsContainerOverride struct {
	Name        string      `json:"name"`
	Command     []string    `json:"command,omitempty"`
	Environment []ecsEnvVar `json:"environment,omitempty"`
}

type ecsEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ecsLaunchedTask struct {
	TaskArn           string `json:"taskArn"`
	ClusterArn        string `json:"clusterArn"`
	TaskDefinitionArn string `json:"taskDefinitionArn"`
	LastStatus        string `json:"lastStatus"`
	DesiredStatus     string `json:"desiredStatus"`
	// StopCode/StoppedReason let the dialog report a task that was created
	// but failed to launch (stopCode TaskFailedToStart), which RunTask
	// returns as a task rather than a failure, as AWS does.
	StopCode      string `json:"stopCode,omitempty"`
	StoppedReason string `json:"stoppedReason,omitempty"`
}

type ecsRunFailure struct {
	Arn    string `json:"arn,omitempty"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// RunECSTask launches one or more ECS tasks for the dashboard's run-task
// trigger. It is a thin admin passthrough over the same runner the AWS
// RunTask API uses, so launched tasks behave identically.
func (h *Handler) RunECSTask(w http.ResponseWriter, r *http.Request) {
	if h.taskRunner == nil {
		writeError(w, http.StatusServiceUnavailable, "ECS task runner is not configured for this account")
		return
	}
	var req ecsRunTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if strings.TrimSpace(req.TaskDefinition) == "" {
		writeError(w, http.StatusBadRequest, "taskDefinition is required")
		return
	}
	count := req.Count
	if count == 0 {
		count = 1
	}
	if count < 1 || count > 10 {
		writeError(w, http.StatusBadRequest, "count must be between 1 and 10")
		return
	}

	in := &types.RunTaskInput{
		Cluster:        strings.TrimSpace(req.Cluster),
		TaskDefinition: strings.TrimSpace(req.TaskDefinition),
		Count:          count,
		LaunchType:     strings.TrimSpace(req.LaunchType),
	}
	if req.Overrides != nil {
		ov := &types.TaskOverride{}
		for _, co := range req.Overrides.ContainerOverrides {
			if strings.TrimSpace(co.Name) == "" {
				writeError(w, http.StatusBadRequest, "overrides.containerOverrides[].name is required")
				return
			}
			out := types.ContainerOverride{Name: strings.TrimSpace(co.Name), Command: co.Command}
			for _, kv := range co.Environment {
				if strings.TrimSpace(kv.Name) == "" {
					writeError(w, http.StatusBadRequest, "overrides environment entries need a name")
					return
				}
				out.Environment = append(out.Environment, types.KeyValuePair{Name: kv.Name, Value: kv.Value})
			}
			ov.ContainerOverrides = append(ov.ContainerOverrides, out)
		}
		in.Overrides = ov
	}

	out, err := h.taskRunner.RunTask(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	result := struct {
		Tasks    []ecsLaunchedTask `json:"tasks"`
		Failures []ecsRunFailure   `json:"failures,omitempty"`
	}{Tasks: []ecsLaunchedTask{}}
	for _, t := range out.Tasks {
		result.Tasks = append(result.Tasks, ecsLaunchedTask{
			TaskArn:           t.TaskArn,
			ClusterArn:        t.ClusterArn,
			TaskDefinitionArn: t.TaskDefinitionArn,
			LastStatus:        t.LastStatus,
			DesiredStatus:     t.DesiredStatus,
			StopCode:          t.StopCode,
			StoppedReason:     t.StoppedReason,
		})
	}
	for _, f := range out.Failures {
		result.Failures = append(result.Failures, ecsRunFailure{Arn: f.Arn, Reason: f.Reason, Detail: f.Detail})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(result)
}

type ecsStopTaskRequest struct {
	Cluster string `json:"cluster"`
	Task    string `json:"task"`
	Reason  string `json:"reason"`
}

// defaultConsoleStopReason is the stoppedReason recorded when the dashboard
// stops a task without a caller-supplied reason.
const defaultConsoleStopReason = "Stopped from Tarn console"

// StopECSTask stops one ECS task for the dashboard. Like RunECSTask it is a
// thin passthrough over the runner the AWS StopTask API uses, so the task
// ends with stopCode UserInitiated and a service replaces it as usual.
func (h *Handler) StopECSTask(w http.ResponseWriter, r *http.Request) {
	if h.taskRunner == nil {
		writeError(w, http.StatusServiceUnavailable, "ECS task runner is not configured for this account")
		return
	}
	var req ecsStopTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	task := strings.TrimSpace(req.Task)
	if task == "" {
		writeError(w, http.StatusBadRequest, "task is required")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = defaultConsoleStopReason
	}
	if err := h.taskRunner.StopTask(r.Context(), strings.TrimSpace(req.Cluster), task, reason); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"taskArn": task, "reason": reason})
}

// ECSTaskDefinition describes one task definition for the run-task trigger,
// so the UI can offer its container names for per-run environment overrides.
func (h *Handler) ECSTaskDefinition(w http.ResponseWriter, r *http.Request) {
	if h.ecs == nil {
		writeError(w, http.StatusServiceUnavailable, "ecs service unavailable")
		return
	}
	family := strings.TrimSpace(r.PathValue("family"))
	if family == "" {
		writeError(w, http.StatusBadRequest, "task definition family is required")
		return
	}
	described, err := h.ecs.DescribeTaskDefinition(family, nil)
	if err != nil || described == nil || described.TaskDefinition == nil {
		status := http.StatusNotFound
		msg := "task definition not found: " + family
		if err != nil {
			msg = err.Error()
		}
		writeError(w, status, msg)
		return
	}
	td := described.TaskDefinition
	type container struct {
		Name      string `json:"name"`
		Image     string `json:"image"`
		Essential bool   `json:"essential"`
	}
	resp := struct {
		Family            string      `json:"family"`
		Revision          int         `json:"revision"`
		Status            string      `json:"status"`
		TaskDefinitionArn string      `json:"taskDefinitionArn"`
		Containers        []container `json:"containers"`
	}{
		Family:            td.Family,
		Revision:          td.Revision,
		Status:            td.Status,
		TaskDefinitionArn: td.TaskDefinitionArn,
		Containers:        []container{},
	}
	for _, cd := range td.ContainerDefinitions {
		essential := true
		if cd.Essential != nil {
			essential = *cd.Essential
		}
		resp.Containers = append(resp.Containers, container{Name: cd.Name, Image: cd.Image, Essential: essential})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// ecsEnvTarget resolves the task definition (and, for a task, the overrides
// it was launched with) an environment request names: ?task=<arn or id> for a
// task's own launch environment, or ?taskDefinition=<family:rev or ARN> for a
// definition (a service's deployment). A bare family names its latest ACTIVE
// revision.
func (h *Handler) ecsEnvTarget(r *http.Request) (*types.TaskDefinition, *types.TaskOverride, int, string) {
	q := r.URL.Query()
	var overrides *types.TaskOverride
	defRef := strings.TrimSpace(q.Get("taskDefinition"))
	if taskRef := strings.TrimSpace(q.Get("task")); taskRef != "" {
		task, err := h.ecs.GetTask(taskRef)
		if err != nil || task == nil {
			return nil, nil, http.StatusNotFound, "task not found: " + taskRef
		}
		overrides = task.Overrides
		defRef = task.TaskDefinitionArn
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

// ECSEnvironment lists each container's environment variables and secret
// references, with where each comes from and whether each secret resolves.
// Secret values are never included; see ECSRevealEnvironment.
func (h *Handler) ECSEnvironment(w http.ResponseWriter, r *http.Request) {
	if h.ecs == nil {
		writeError(w, http.StatusServiceUnavailable, "ecs service unavailable")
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
	resp := struct {
		TaskDefinitionArn string                    `json:"taskDefinitionArn"`
		Family            string                    `json:"family"`
		Revision          int                       `json:"revision"`
		HasOverrides      bool                      `json:"hasOverrides"`
		Containers        []ecssvc.ContainerEnvView `json:"containers"`
	}{
		TaskDefinitionArn: td.TaskDefinitionArn,
		Family:            td.Family,
		Revision:          td.Revision,
		HasOverrides:      overrides != nil && len(overrides.ContainerOverrides) > 0,
		Containers:        []ecssvc.ContainerEnvView{},
	}
	for _, cd := range td.ContainerDefinitions {
		resp.Containers = append(resp.Containers, ecssvc.BuildContainerEnvView(cd, ecssvc.ContainerOverrideFor(overrides, cd.Name), peek))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// ECSRevealEnvironment resolves one container's secret references to their
// current values, on explicit request from the console. Same query as
// ECSEnvironment plus ?container=<name>.
func (h *Handler) ECSRevealEnvironment(w http.ResponseWriter, r *http.Request) {
	if h.ecs == nil {
		writeError(w, http.StatusServiceUnavailable, "ecs service unavailable")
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
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"container": name, "values": values, "errors": errs})
		return
	}
	writeError(w, http.StatusNotFound, "container not found: "+name)
}

// LogGroups returns all log group summaries.
func (h *Handler) LogGroups(w http.ResponseWriter, r *http.Request) {
	groups := h.logs.ListGroups()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(groups)
}

// LogGroupDetail returns a single log group summary plus its streams.
func (h *Handler) LogGroupDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "group name is required")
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

	streams := h.logs.ListStreams(name)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"group":   summary,
		"streams": streams,
	})
}

// LogEvents returns filtered log events from a group.
func (h *Handler) LogEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "group name is required")
		return
	}

	q := r.URL.Query()
	filter := &logssvc.LogFilter{}

	if v := q.Get("level"); v != "" {
		filter.Level = logssvc.LogLevel(strings.ToUpper(v))
	}
	if v := q.Get("pattern"); v != "" {
		filter.Pattern = v
	}
	if v := q.Get("stream"); v != "" {
		filter.StreamName = v
	}
	if v := q.Get("order"); v != "" {
		filter.Order = strings.ToLower(v)
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			filter.Limit = n
		}
	}
	if v := q.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			filter.Offset = n
		}
	}
	if v := q.Get("cursor"); v != "" {
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
			filter.Cursor = &ts
		}
	}
	if groups := q["groups"]; len(groups) > 0 {
		for _, g := range groups {
			for _, part := range strings.Split(g, ",") {
				if part != "" {
					filter.Groups = append(filter.Groups, part)
				}
			}
		}
	} else if v := q.Get("groups"); v != "" {
		for _, part := range strings.Split(v, ",") {
			if part != "" {
				filter.Groups = append(filter.Groups, part)
			}
		}
	}

	events, total, hasMore := h.logs.GetLogEvents(name, filter)
	if events == nil {
		events = []logssvc.LogEvent{}
	}

	var nextCursor string
	if hasMore && len(events) > 0 {
		last := events[len(events)-1]
		nextCursor = last.Timestamp.Format(time.RFC3339Nano)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events":     events,
		"total":      total,
		"nextCursor": nextCursor,
	})
}

// ClearLogGroup removes all events from a log group but keeps the group.
func (h *Handler) ClearLogGroup(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "group name is required")
		return
	}

	if err := h.logs.ClearLogGroup(name); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"cleared": true})
}

// AllLogEvents returns filtered events across all log groups (virtual "All" group).
func (h *Handler) AllLogEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := &logssvc.LogFilter{}

	if groups := q["groups"]; len(groups) > 0 {
		for _, g := range groups {
			for _, part := range strings.Split(g, ",") {
				if part != "" {
					filter.Groups = append(filter.Groups, part)
				}
			}
		}
	} else if v := q.Get("groups"); v != "" {
		for _, part := range strings.Split(v, ",") {
			if part != "" {
				filter.Groups = append(filter.Groups, part)
			}
		}
	}

	if v := q.Get("level"); v != "" {
		filter.Level = logssvc.LogLevel(strings.ToUpper(v))
	}
	if v := q.Get("pattern"); v != "" {
		filter.Pattern = v
	}
	if v := q.Get("stream"); v != "" {
		filter.StreamName = v
	}
	if v := q.Get("order"); v != "" {
		filter.Order = strings.ToLower(v)
	}
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			filter.Limit = n
		}
	}
	if v := q.Get("cursor"); v != "" {
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
			filter.Cursor = &ts
		}
	}

	events, total, hasMore := h.logs.GetAllLogEvents(filter)
	if events == nil {
		events = []logssvc.LogEvent{}
	}

	var nextCursor string
	if hasMore && len(events) > 0 {
		last := events[len(events)-1]
		nextCursor = last.Timestamp.Format(time.RFC3339Nano)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events":     events,
		"total":      total,
		"nextCursor": nextCursor,
	})
}

// LogSummary groups structured log events by a JSON field across log groups.
func (h *Handler) LogSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	opts := logssvc.SummaryOptions{
		GroupBy: q.Get("groupBy"),
		Fields:  q["fields"],
		Flatten: q.Get("flatten"),
	}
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
		Pattern:    q.Get("pattern"),
		StreamName: q.Get("stream"),
	}
	for _, g := range q["groups"] {
		for _, part := range strings.Split(g, ",") {
			if part = strings.TrimSpace(part); part != "" {
				filter.Groups = append(filter.Groups, part)
			}
		}
	}
	if v := q.Get("level"); v != "" {
		filter.Level = logssvc.LogLevel(strings.ToUpper(v))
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

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(summary)
}

// ScanLogs scans logs across all groups for matches and counts.
func (h *Handler) ScanLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := &logssvc.LogScanFilter{}

	if v := q.Get("pattern"); v != "" {
		filter.Pattern = v
	} else if v := q.Get("query"); v != "" {
		filter.Pattern = v
	} else if v := q.Get("q"); v != "" {
		filter.Pattern = v
	}

	if v := q.Get("level"); v != "" {
		filter.Level = logssvc.LogLevel(strings.ToUpper(v))
	}
	if v := q.Get("samples"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			filter.MaxSamples = n
		}
	}
	if v := q.Get("startTime"); v != "" {
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
			filter.StartTime = &ts
		} else if ts, err := time.Parse(time.RFC3339, v); err == nil {
			filter.StartTime = &ts
		}
	}
	if v := q.Get("endTime"); v != "" {
		if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
			filter.EndTime = &ts
		} else if ts, err := time.Parse(time.RFC3339, v); err == nil {
			filter.EndTime = &ts
		}
	}
	if groups := q["groups"]; len(groups) > 0 {
		for _, g := range groups {
			for _, part := range strings.Split(g, ",") {
				if part != "" {
					filter.Groups = append(filter.Groups, part)
				}
			}
		}
	} else if v := q.Get("groups"); v != "" {
		for _, part := range strings.Split(v, ",") {
			if part != "" {
				filter.Groups = append(filter.Groups, part)
			}
		}
	}

	res := h.logs.ScanLogs(filter)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(res)
}

// TracesForLog resolves an exact structured trace ID, or falls back to a
// Lambda invocation window. Query params: traceId, or function and ts.
func (h *Handler) TracesForLog(w http.ResponseWriter, r *http.Request) {
	if traceID := strings.TrimSpace(r.URL.Query().Get("traceId")); traceID != "" {
		w.Header().Set("Content-Type", "application/json")
		var trace *tracesvc.Trace
		if h.traceStore != nil {
			trace = h.traceStore.FindByCorrelation(h.cfg.AccountID, traceID)
		}
		_ = json.NewEncoder(w).Encode(trace)
		return
	}
	functionName := r.URL.Query().Get("function")
	tsStr := r.URL.Query().Get("ts")
	if functionName == "" || tsStr == "" {
		writeError(w, http.StatusBadRequest, "function and ts are required")
		return
	}

	ts, err := time.Parse(time.RFC3339Nano, tsStr)
	if err != nil {
		ts, err = time.Parse(time.RFC3339, tsStr)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid ts: expected RFC3339")
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)

	if h.traceStore == nil {
		_ = enc.Encode(nil)
		return
	}

	matches := h.traceStore.FindNear(functionName, ts, 5000)
	if len(matches) == 0 {
		_ = enc.Encode(nil)
		return
	}
	_ = enc.Encode(matches[0])
}

// maxTracesQueryScan bounds how many recent traces are pulled from the store
// before filtering. The store itself caps retention at 2000 records, so this
// is "the whole store" in practice, not a partial window.
const maxTracesQueryScan = 2000

// defaultTracesLimit and maxTracesLimit bound the traces query response the
// same way logs/events does: a small default so a caller exploring gets a
// readable page, and a hard cap so a wide filter cannot return the whole
// store in one response.
const (
	defaultTracesLimit = 50
	maxTracesLimit     = 500
)

// Traces returns recent request traces, optionally filtered by correlation
// ID, a span resource name (substring match against any span's Name), or a
// span kind (exact match). Imported service traces are account-scoped.
// Legacy AWS invocation traces remain shared across accounts.
//
// Query params: correlationId, resource, kind, limit (default 50, max 500).
func (h *Handler) Traces(w http.ResponseWriter, r *http.Request) {
	if h.traceStore == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"traces": []*tracesvc.Trace{}})
		return
	}

	q := r.URL.Query()
	correlationID := strings.TrimSpace(q.Get("correlationId"))
	resource := strings.TrimSpace(q.Get("resource"))
	kind := strings.TrimSpace(q.Get("kind"))

	limit := defaultTracesLimit
	if raw := q.Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > maxTracesLimit {
		limit = maxTracesLimit
	}

	all := h.traceStore.RecentFor(h.cfg.AccountID, maxTracesQueryScan)
	filtered := make([]*tracesvc.Trace, 0, len(all))
	for _, t := range all {
		if correlationID != "" && t.CorrelationID != correlationID {
			continue
		}
		if resource != "" && !traceHasResource(t, resource) {
			continue
		}
		if kind != "" && !traceHasKind(t, kind) {
			continue
		}
		filtered = append(filtered, t)
		if len(filtered) >= limit {
			break
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"traces": filtered})
}

// traceHasResource reports whether any span in t has resource as a substring
// of its Name.
func traceHasResource(t *tracesvc.Trace, resource string) bool {
	for _, sp := range t.Spans {
		if strings.Contains(sp.Name, resource) {
			return true
		}
	}
	return false
}

// traceHasKind reports whether any span in t has kind as its Kind, exactly.
func traceHasKind(t *tracesvc.Trace, kind string) bool {
	for _, sp := range t.Spans {
		if sp.Kind == kind {
			return true
		}
	}
	return false
}

// PruneLogs removes events and traces older than the requested retention window.
func (h *Handler) PruneLogs(w http.ResponseWriter, r *http.Request) {
	retentionStr := r.URL.Query().Get("retention")
	retentionMin, err := strconv.Atoi(retentionStr)
	if err != nil || retentionMin < 1 {
		retentionMin = 30 // default 30 minutes
	}

	cutoff := time.Now().UTC().Add(-time.Duration(retentionMin) * time.Minute)
	pruned := h.logs.PruneOlderThan(cutoff)
	var prunedTraces int64
	if h.traceStore != nil {
		prunedTraces = h.traceStore.PruneOlderThan(cutoff)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pruned":           pruned,
		"prunedTraces":     prunedTraces,
		"retentionMinutes": retentionMin,
	})
}

// Infrastructure triggers a fresh probe and returns results.
func (h *Handler) Infrastructure(w http.ResponseWriter, r *http.Request) {
	h.infra.ProbeAll(r.Context())
	results := h.infra.ResultsForAccount(h.cfg.AccountID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(results)
}

// secretValueLookup resolves env values that reference a secret by name or ARN.
// Values are only read for secrets a function actually references.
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
		// Peek, not GetSecretValue: the overview polls, and must not count as secret access.
		value, ok := h.secrets.PeekSecretString(name)
		if !ok || value == "" {
			return "", "", false
		}
		return name, value, true
	}
}

// userServicesPayload is the body of GET/PUT /_tarn/admin/infrastructure/services.
type userServicesPayload struct {
	Services []infrasvc.UserTarget `json:"services"`
}

// ListUserServices returns services registered through the console.
func (h *Handler) ListUserServices(w http.ResponseWriter, r *http.Request) {
	if h.infra == nil {
		writeError(w, http.StatusServiceUnavailable, "infrastructure service unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(userServicesPayload{Services: h.infra.UserTargetsForAccount(h.cfg.AccountID)})
}

// SetUserServices replaces the registered services and probes them.
func (h *Handler) SetUserServices(w http.ResponseWriter, r *http.Request) {
	if h.infra == nil {
		writeError(w, http.StatusServiceUnavailable, "infrastructure service unavailable")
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
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(userServicesPayload{Services: services})
}

// RunChaos accepts a list of routes and fires one probe per route,
// streaming each ProbeRound result as an NDJSON line.
func (h *Handler) RunChaos(w http.ResponseWriter, r *http.Request) {
	var req struct {
		InvokeBase string `json:"invokeBase"`
		Routes     []struct {
			RouteKey        string                 `json:"routeKey"`
			Method          string                 `json:"method"`
			Path            string                 `json:"path"`
			SeedBody        json.RawMessage        `json:"seedBody,omitempty"`
			RequiredHeaders map[string]string      `json:"requiredHeaders,omitempty"`
			FieldOverrides  map[string]interface{} `json:"fieldOverrides,omitempty"`
			ProbeBodies     []collection.ProbeBody `json:"probeBodies,omitempty"`
		} `json:"routes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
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

	specs := make([]collection.RouteSpec, len(req.Routes))
	for i, rt := range req.Routes {
		specs[i] = collection.RouteSpec{
			RouteKey:        rt.RouteKey,
			Method:          rt.Method,
			Path:            rt.Path,
			InvokeBase:      req.InvokeBase,
			SeedBody:        rt.SeedBody,
			RequiredHeaders: rt.RequiredHeaders,
			FieldOverrides:  rt.FieldOverrides,
			ProbeBodies:     rt.ProbeBodies,
		}
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch := make(chan collection.ProbeRound, len(specs))
	go func() {
		collection.RunProbes(r.Context(), specs, ch)
		close(ch)
	}()

	enc := json.NewEncoder(w)
	for round := range ch {
		if err := enc.Encode(round); err != nil {
			return
		}
		flusher.Flush()
	}
}

// FireEventBridgeRule manually triggers one EventBridge rule now.
func (h *Handler) FireEventBridgeRule(w http.ResponseWriter, r *http.Request) {
	if h.eventbridge == nil {
		writeError(w, http.StatusServiceUnavailable, "eventbridge service unavailable")
		return
	}
	var req struct {
		RuleName     string `json:"ruleName"`
		EventBusName string `json:"eventBusName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req.RuleName = strings.TrimSpace(req.RuleName)
	if req.RuleName == "" {
		writeError(w, http.StatusBadRequest, "ruleName is required")
		return
	}

	meta := map[string]string{"trigger": "manual"}
	var result *eventbridgesvc.FireResult
	var err error
	if strings.TrimSpace(req.EventBusName) != "" {
		result, err = h.eventbridge.FireRuleNowOnBus(req.EventBusName, req.RuleName, meta)
	} else {
		result, err = h.eventbridge.FireRuleNow(req.RuleName, meta)
	}
	if err != nil {
		if se, ok := err.(*eventbridgesvc.ServiceError); ok {
			writeError(w, se.StatusCode(), se.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(result)
}

// RunEventBridgeRace triggers one rule repeatedly with bounded concurrency.
func (h *Handler) RunEventBridgeRace(w http.ResponseWriter, r *http.Request) {
	if h.eventbridge == nil {
		writeError(w, http.StatusServiceUnavailable, "eventbridge service unavailable")
		return
	}
	var req struct {
		RuleName    string `json:"ruleName"`
		Runs        int    `json:"runs"`
		Concurrency int    `json:"concurrency"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req.RuleName = strings.TrimSpace(req.RuleName)
	if req.RuleName == "" {
		writeError(w, http.StatusBadRequest, "ruleName is required")
		return
	}
	if req.Runs == 0 {
		req.Runs = 10
	}
	if req.Concurrency == 0 {
		req.Concurrency = 2
	}

	result, err := h.eventbridge.RunRuleRace(req.RuleName, req.Runs, req.Concurrency)
	if err != nil {
		if se, ok := err.(*eventbridgesvc.ServiceError); ok {
			writeError(w, se.StatusCode(), se.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(result)
}

// ScanChaosSource scans a local directory for Lambda project directories,
// parses any schemas.ts files found, and generates probe bodies for each
// function matched to the provided function names.
func (h *Handler) ScanChaosSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseDir       string   `json:"baseDir"`
		FunctionNames []string `json:"functionNames"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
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
			exports, err := collection.ParseSchemasFile(m.SchemasTs)
			if err == nil {
				mr.Schemas = exports
				// Try method-specific probe generation first (eliminates duplicates).
				byMethod := collection.GenerateProbesByMethod(exports, m.EventFiles)
				if len(byMethod) > 0 {
					mr.ProbesByMethod = byMethod
				}
				// Always generate the combined fallback for routes whose method
				// doesn't match any schema naming convention.
				mr.ProbeBodies = collection.GenerateProbesFromExports(exports, m.EventFiles)
			}
		}
		// Always include event-file probes and structural probes (malformed/empty),
		// even when no schema was found.
		if len(mr.ProbeBodies) == 0 {
			mr.ProbeBodies = collection.GenerateProbes(nil, m.EventFiles)
		}

		matches = append(matches, mr)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"matches":    matches,
		"unmatched":  result.Unmatched,
		"discovered": result.Discovered,
	})
}

func sanitizeLocalSourceDir(baseDir string) (string, error) {
	trimmed := strings.TrimSpace(baseDir)
	if trimmed == "" {
		return "", fmt.Errorf("baseDir is required")
	}
	if len(trimmed) > 1024 {
		return "", fmt.Errorf("baseDir is too long")
	}
	if strings.IndexFunc(trimmed, func(r rune) bool {
		return r == 0 || r < 32 || r == 127
	}) != -1 {
		return "", fmt.Errorf("baseDir contains invalid control characters")
	}
	if len(trimmed) >= 2 {
		if (trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') || (trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'') {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
		}
	}

	cleaned := filepath.Clean(trimmed)
	abs, err := filepath.Abs(cleaned)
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
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": message,
	})
}

func topicNameFromARN(topicArn string) string {
	parts := strings.Split(topicArn, ":")
	if len(parts) == 0 {
		return topicArn
	}
	return parts[len(parts)-1]
}

func queueNameFromEndpoint(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return endpoint
	}
	if strings.HasPrefix(endpoint, "arn:aws:sqs:") {
		parts := strings.Split(endpoint, ":")
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
	}
	if idx := strings.LastIndex(endpoint, "/"); idx >= 0 && idx+1 < len(endpoint) {
		return endpoint[idx+1:]
	}
	return endpoint
}

// sqsQueueNameFromARN returns the queue name of arn:aws:sqs:<r>:<a>:<name>.
func sqsQueueNameFromARN(arn string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(arn), ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "sqs" || parts[5] == "" {
		return "", false
	}
	return parts[5], true
}

func lambdaNameFromARNOrName(value string) string {
	value = strings.TrimSpace(value)
	const marker = ":function:"
	if !strings.Contains(value, marker) {
		return value
	}
	i := strings.Index(value, marker)
	name := value[i+len(marker):]
	if j := strings.IndexByte(name, ':'); j != -1 {
		name = name[:j]
	}
	if name == "" {
		return value
	}
	return name
}

func parseInt(v string) int {
	n, _ := strconv.Atoi(v)
	return n
}

func truncateText(s string, max int) string {
	if max <= 3 || len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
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
	cloned := make(map[string]string, len(src))
	for k, v := range src {
		cloned[k] = v
	}
	return cloned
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

	connections := make([]infraConnection, 0)
	seen := make(map[string]int)

	for _, fn := range functions {
		hints := inferEnvConnectionHints(fn.Environment)
		evidence := make(map[int]string, len(hints))
		envKeys := make([]string, 0, len(fn.Environment))
		for key := range fn.Environment {
			envKeys = append(envKeys, key)
		}
		sort.Strings(envKeys)
		for _, key := range envKeys {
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
				ev := evidence[i]
				if ev == "" {
					ev = "env"
				}
				// One link per function and service. When several env vars or secrets point at
				// the same service, keep a stable choice (secret first, then source name) so the
				// polled overview doesn't flip between them.
				key := fn.FunctionName + "|" + probe.Kind + "|" + normalizeConnectionHost(probe.Host) + "|" + strconv.Itoa(probe.Port)
				if idx, exists := seen[key]; exists {
					prev := connections[idx]
					if preferLinkEvidence(ev, hint.source, prev.Evidence, prev.Source) {
						connections[idx].Evidence, connections[idx].Source = ev, hint.source
					}
					continue
				}
				seen[key] = len(connections)
				connections = append(connections, infraConnection{
					SourceFunction: fn.FunctionName,
					TargetID:       infraProbeID(probe.Kind, probe.Host, probe.Port),
					TargetName:     probe.Name,
					TargetKind:     probe.Kind,
					TargetHost:     probe.Host,
					TargetPort:     probe.Port,
					Evidence:       ev,
					Source:         hint.source,
				})
			}
		}
	}

	sort.Slice(connections, func(i, j int) bool {
		if connections[i].SourceFunction == connections[j].SourceFunction {
			if connections[i].TargetName == connections[j].TargetName {
				return connections[i].TargetPort < connections[j].TargetPort
			}
			return connections[i].TargetName < connections[j].TargetName
		}
		return connections[i].SourceFunction < connections[j].SourceFunction
	})

	return connections
}

func inferDynamoTableConnections(functions []*types.FunctionConfig, tables []*types.DynamoDBTable) []infraConnection {
	if len(functions) == 0 || len(tables) == 0 {
		return nil
	}

	byName := make(map[string]*types.DynamoDBTable, len(tables))
	byARN := make(map[string]*types.DynamoDBTable, len(tables))
	for _, table := range tables {
		if table == nil || table.TableName == "" {
			continue
		}
		byName[strings.ToLower(strings.TrimSpace(table.TableName))] = table
		if table.TableArn != "" {
			byARN[strings.ToLower(strings.TrimSpace(table.TableArn))] = table
		}
		if table.LatestStreamArn != "" {
			byARN[strings.ToLower(strings.TrimSpace(table.LatestStreamArn))] = table
		}
	}

	connections := make([]infraConnection, 0)
	seen := make(map[string]struct{})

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
			connections = append(connections, infraConnection{
				SourceFunction: fn.FunctionName,
				TargetID:       table.TableName,
				TargetName:     table.TableName,
				TargetKind:     "dynamodb-table",
				Evidence:       "env",
				Source:         key,
			})
		}
	}

	sort.Slice(connections, func(i, j int) bool {
		if connections[i].SourceFunction == connections[j].SourceFunction {
			return connections[i].TargetName < connections[j].TargetName
		}
		return connections[i].SourceFunction < connections[j].SourceFunction
	})

	return connections
}

func looksLikeDynamoEnvKey(key string) bool {
	return strings.Contains(key, "DYNAMO") ||
		strings.Contains(key, "DDB") ||
		strings.Contains(key, "TABLE")
}

func matchDynamoTableReference(
	value string,
	byName map[string]*types.DynamoDBTable,
	byARN map[string]*types.DynamoDBTable,
) *types.DynamoDBTable {
	if value == "" {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(value))
	if table := byARN[normalized]; table != nil {
		return table
	}
	if table := byName[normalized]; table != nil {
		return table
	}
	if strings.HasPrefix(normalized, "arn:aws:dynamodb:") {
		if tableName := dynamoTableNameFromArn(value); tableName != "" {
			return byName[strings.ToLower(tableName)]
		}
	}
	return nil
}

func dynamoTableNameFromArn(value string) string {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) < 6 {
		return ""
	}
	resourceParts := strings.Split(parts[5], "/")
	if len(resourceParts) >= 2 && resourceParts[0] == "table" {
		return resourceParts[1]
	}
	return ""
}

func inferEnvConnectionHints(env map[string]string) []connectionHint {
	if len(env) == 0 {
		return nil
	}

	hints := make([]connectionHint, 0, 8)
	seen := make(map[string]struct{})
	genericDBKind := parseDatabaseKind(env["DATABASE_KIND"])
	if genericDBKind == "" {
		genericDBKind = parseDatabaseKind(env["DATABASE_TYPE"])
	}
	if genericDBKind == "" {
		genericDBKind = parseDatabaseKind(env["DB_KIND"])
	}
	if genericDBKind == "" {
		genericDBKind = parseDatabaseKind(env["DB_TYPE"])
	}

	addHint := func(kind, host string, port int, source string) {
		host = strings.TrimSpace(host)
		if host == "" {
			return
		}
		kind = normalizeDatabaseKind(kind)
		if port == 0 {
			port = defaultPortForKind(kind)
		}
		if port == 0 {
			return
		}
		key := kind + "|" + normalizeConnectionHost(host) + "|" + strconv.Itoa(port) + "|" + source
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		hints = append(hints, connectionHint{
			kind:   kind,
			host:   host,
			port:   port,
			source: source,
		})
	}

	for key, value := range env {
		upperKey := strings.ToUpper(key)
		value = strings.TrimSpace(value)
		if value == "" || !looksLikeDatabaseEnvKey(upperKey) {
			continue
		}
		kindHint := kindHintFromEnvKey(upperKey)
		if kindHint == "" {
			kindHint = genericDBKind
		}
		if kind, host, port, ok := parseDBConnectionValue(value, kindHint); ok {
			addHint(kind, host, port, key)
		}
	}

	addHint("postgresql", env["PGHOST"], parseConnectionPort(env["PGPORT"]), "PGHOST")
	addHint("postgresql", env["POSTGRES_HOST"], parseConnectionPort(env["POSTGRES_PORT"]), "POSTGRES_HOST")
	addHint("mysql", env["MYSQL_HOST"], parseConnectionPort(env["MYSQL_PORT"]), "MYSQL_HOST")
	addHint("redis", env["REDIS_HOST"], parseConnectionPort(env["REDIS_PORT"]), "REDIS_HOST")
	addHint(genericDBKind, env["DATABASE_HOST"], parseConnectionPort(env["DATABASE_PORT"]), "DATABASE_HOST")
	addHint(genericDBKind, env["DB_HOST"], parseConnectionPort(env["DB_PORT"]), "DB_HOST")

	return hints
}

func looksLikeDatabaseEnvKey(key string) bool {
	return strings.Contains(key, "DATABASE") ||
		strings.Contains(key, "DB_") ||
		strings.HasPrefix(key, "DB") ||
		strings.Contains(key, "POSTGRES") ||
		strings.HasPrefix(key, "PG") ||
		strings.Contains(key, "MYSQL") ||
		strings.Contains(key, "REDIS") ||
		strings.Contains(key, "MONGO")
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
	default:
		return ""
	}
}

func parseDBConnectionValue(value, kindHint string) (kind string, host string, port int, ok bool) {
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil {
			return "", "", 0, false
		}
		host = u.Hostname()
		if host == "" {
			return "", "", 0, false
		}
		kind = normalizeDatabaseKind(u.Scheme)
		if kind == "" {
			kind = normalizeDatabaseKind(kindHint)
		}
		port = parseConnectionPort(u.Port())
		if port == 0 {
			port = defaultPortForKind(kind)
		}
		return kind, host, port, true
	}

	if idx := strings.Index(value, "@tcp("); idx >= 0 {
		start := idx + len("@tcp(")
		end := strings.Index(value[start:], ")")
		if end > 0 {
			hostPort := value[start : start+end]
			host, port = splitHostPort(hostPort)
			if host != "" {
				if port == 0 {
					port = defaultPortForKind(kindHint)
				}
				return normalizeDatabaseKind(kindHint), host, port, true
			}
		}
	}

	if strings.Count(value, ":") == 1 && !strings.Contains(value, "/") && !strings.Contains(value, "@") {
		host, port = splitHostPort(value)
		if host != "" && port > 0 {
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
	port, _ := strconv.Atoi(strings.TrimSpace(raw))
	return port
}

func parseDatabaseKind(raw string) string {
	return normalizeDatabaseKind(strings.TrimSpace(raw))
}

func normalizeDatabaseKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "postgres", "postgresql", "pg":
		return "postgresql"
	case "mysql", "mysql2":
		return "mysql"
	case "redis", "rediss":
		return "redis"
	case "mongodb", "mongo":
		return "mongodb"
	default:
		return ""
	}
}

func defaultPortForKind(kind string) int {
	switch normalizeDatabaseKind(kind) {
	case "postgresql":
		return 5432
	case "mysql":
		return 3306
	case "redis":
		return 6379
	case "mongodb":
		return 27017
	default:
		return 0
	}
}

func isDatabaseKind(kind string) bool {
	switch normalizeDatabaseKind(kind) {
	case "postgresql", "mysql", "redis", "mongodb":
		return true
	default:
		return false
	}
}

func infraProbeID(kind, host string, port int) string {
	return kind + "-" + host + "-" + strconv.Itoa(port)
}

func probeMatchesHint(probe infrasvc.ProbeResult, hint connectionHint) bool {
	if hint.kind != "" && normalizeDatabaseKind(probe.Kind) != hint.kind {
		return false
	}
	if hint.port != 0 && probe.Port != hint.port {
		return false
	}
	return connectionHostsMatch(probe.Host, hint.host)
}

func connectionHostsMatch(a, b string) bool {
	aNorm := normalizeConnectionHost(a)
	bNorm := normalizeConnectionHost(b)
	if aNorm == bNorm {
		return true
	}
	return isLocalAlias(aNorm) && isLocalAlias(bNorm)
}

func normalizeConnectionHost(host string) string {
	return strings.ToLower(strings.TrimSpace(host))
}

func isLocalAlias(host string) bool {
	switch normalizeConnectionHost(host) {
	case "localhost", "127.0.0.1", "0.0.0.0", "host.docker.internal":
		return true
	default:
		return false
	}
}

// eventExampleCache holds a function's events/ fixtures keyed by the code they
// came from. Reading them extracts the function zip, takes the function's write
// lock and re-validates every fixture, and a dashboard poll does it for every
// route targeting the function — several times a minute, for code that has not
// changed. A code update changes the SHA, which retires the entry.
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
	entry, ok := c.entries[name]
	if !ok || entry.sha != sha {
		return nil, false
	}
	return entry.examples, true
}

func (c *eventExampleCache) put(name, sha string, examples map[string]json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]eventExampleEntry)
	}
	// Drop retired entries so a function whose code changed does not leave a
	// stale set behind for as long as the process lives.
	for key, entry := range c.entries {
		if key == name || (sha != "" && entry.sha != sha) {
			delete(c.entries, key)
		}
	}
	c.entries[name] = eventExampleEntry{sha: sha, examples: examples}
}

// eventExamples returns a function's fixtures, reading them only when the code
// has changed since they were last read. codeSHA may be empty, in which case
// nothing is cached and the fixtures are read every time.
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

// codeSHAs indexes function code SHAs by name, so the gateway walk can key its
// event-example cache without reading each function's config again.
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

// collectGateways builds UI summaries for every v2 and v1 API Gateway, plus the
// gateway→integration connections used by the topology view. codeSHAs may be
// nil, which disables the event-example cache.
func (h *Handler) collectGateways(codeSHAs map[string]string) (summaries []gatewaySummary, conns []infraConnection, warnings []string) {
	gateways := h.apigw.ListAPIs()
	var v1APIs []*types.RestAPI
	if h.apigwv1 != nil {
		v1APIs = h.apigwv1.ListAPIs()
	}
	// One memo for the whole walk, not one per API: two APIs routing to the
	// same function used to extract its zip twice per poll.
	lambdaEvents := make(map[string]map[string]json.RawMessage)
	eventExamples := func(name string) map[string]json.RawMessage {
		if examples, ok := lambdaEvents[name]; ok {
			return examples
		}
		examples := h.eventExamples(name, codeSHAs[name])
		lambdaEvents[name] = examples
		return examples
	}
	for _, api := range gateways {
		routes, err := h.apigw.ListRoutes(api.APIID)
		if err != nil {
			warnings = append(warnings, "gateway routes unavailable for "+api.APIID)
			routes = nil
		}
		integrations, err := h.apigw.ListIntegrations(api.APIID)
		if err != nil {
			warnings = append(warnings, "gateway integrations unavailable for "+api.APIID)
			integrations = nil
		}
		stages, err := h.apigw.ListStages(api.APIID)
		if err != nil {
			warnings = append(warnings, "gateway stages unavailable for "+api.APIID)
			stages = nil
		}

		routeKeys := make([]string, 0, len(routes))
		for _, route := range routes {
			routeKeys = append(routeKeys, route.RouteKey)
		}
		sort.Strings(routeKeys)

		defaultStage := "$default"
		invokeURL := ""
		for _, stage := range stages {
			if stage.StageName == "$default" {
				defaultStage = stage.StageName
				invokeURL = stage.InvokeURL
				break
			}
		}
		if invokeURL == "" {
			invokeURL = api.APIEndpoint
		}

		// Build per-route integration detail for the UI
		integByID := make(map[string]*types.APIGatewayIntegration, len(integrations))
		for _, ig := range integrations {
			integByID[ig.IntegrationID] = ig
		}
		routeDetails := make([]routeDetailSummary, 0, len(routes))
		for _, route := range routes {
			detail := routeDetailSummary{RouteKey: route.RouteKey}
			if parts := strings.SplitN(route.RouteKey, " ", 2); len(parts) == 2 {
				detail.Method = parts[0]
				detail.Path = parts[1]
			}
			integID := strings.TrimPrefix(route.Target, "integrations/")
			if ig, ok := integByID[integID]; ok {
				detail.IntegrationType = ig.IntegrationType
				switch {
				case ig.SQSQueueName != "":
					detail.IntegrationTarget = "sqs:" + ig.SQSQueueName
				case ig.LambdaFunctionName != "":
					detail.IntegrationTarget = "lambda:" + ig.LambdaFunctionName
				case ig.IntegrationType == "HTTP_PROXY":
					detail.IntegrationTarget = ig.IntegrationURI
				}
				if len(ig.RequestParameters) > 0 {
					detail.RequestParameters = ig.RequestParameters
				}
				// Populate body example from the Lambda's events/ folder.
				if fn := ig.LambdaFunctionName; fn != "" && detail.Method != "" {
					detail.BodyExample = pickBodyExample(eventExamples(fn), detail.Method)
				}
			}
			routeDetails = append(routeDetails, detail)
		}

		summaries = append(summaries, gatewaySummary{
			APIID:        api.APIID,
			Name:         api.Name,
			Description:  api.Description,
			ProtocolType: api.ProtocolType,
			Version:      "v2",
			Arn:          api.APIArn,
			ApiEndpoint:  api.APIEndpoint,
			DefaultStage: defaultStage,
			InvokeURL:    invokeURL,
			Routes:       len(routes),
			Integrations: len(integrations),
			Stages:       len(stages),
			Tags:         cloneStringMap(api.Tags),
			TagCount:     len(api.Tags),
			RouteKeys:    routeKeys,
			RouteDetails: routeDetails,
		})

		// APIGW→SQS and APIGW→Lambda connections
		for _, integ := range integrations {
			if integ.IntegrationType == "AWS" && integ.SQSQueueName != "" {
				conns = append(conns, infraConnection{
					SourceFunction: api.APIID,
					TargetID:       integ.SQSQueueName,
					TargetName:     integ.SQSQueueName,
					TargetKind:     "apigw-sqs",
					Evidence:       "integration",
					Source:         integ.IntegrationID,
				})
			}
			if integ.IntegrationType == "AWS_PROXY" && integ.LambdaFunctionName != "" {
				conns = append(conns, infraConnection{
					SourceFunction: api.APIID,
					TargetID:       integ.LambdaFunctionName,
					TargetName:     integ.LambdaFunctionName,
					TargetKind:     "apigw-lambda",
					Evidence:       "integration",
					Source:         integ.IntegrationID,
				})
			}
		}
	}
	// API Gateway v1 (REST APIs)
	for _, v1api := range v1APIs {
		stages, err := h.apigwv1.ListStages(v1api.ID)
		if err != nil {
			warnings = append(warnings, "v1 gateway stages unavailable for "+v1api.ID)
			stages = nil
		}
		integrations, err := h.apigwv1.ListIntegrations(v1api.ID)
		if err != nil {
			warnings = append(warnings, "v1 gateway integrations unavailable for "+v1api.ID)
			integrations = nil
		}
		resources, err := h.apigwv1.ListResources(v1api.ID)
		if err != nil {
			warnings = append(warnings, "v1 gateway resources unavailable for "+v1api.ID)
			resources = nil
		}

		defaultStage := ""
		invokeURL := ""
		if len(stages) > 0 {
			defaultStage = stages[0].StageName
			invokeURL = stages[0].InvokeURL
		}

		// Collect route-like paths from resources (non-root)
		routeKeys := make([]string, 0)
		for _, res := range resources {
			if res.Path != "/" {
				routeKeys = append(routeKeys, res.Path)
			}
		}
		sort.Strings(routeKeys)

		// Build per-route integration detail for the UI
		resourcePathByID := make(map[string]string, len(resources))
		for _, res := range resources {
			resourcePathByID[res.ID] = res.Path
		}
		v1RouteDetails := make([]routeDetailSummary, 0, len(integrations))
		for _, integ := range integrations {
			resPath := resourcePathByID[integ.ResourceID]
			detail := routeDetailSummary{
				RouteKey:        integ.MethodHTTPMethod + " " + resPath,
				Method:          integ.MethodHTTPMethod,
				Path:            resPath,
				IntegrationType: integ.Type,
			}
			switch {
			case integ.SQSQueueName != "":
				detail.IntegrationTarget = "sqs:" + integ.SQSQueueName
			case integ.LambdaFunctionName != "":
				detail.IntegrationTarget = "lambda:" + integ.LambdaFunctionName
			}
			if len(integ.RequestTemplates) > 0 {
				detail.RequestTemplates = integ.RequestTemplates
			}
			// Fetch method-level request parameters (required headers, query params, body flag).
			if method, err := h.apigwv1.GetMethod(v1api.ID, integ.ResourceID, integ.MethodHTTPMethod); err == nil && len(method.RequestParameters) > 0 {
				detail.MethodRequestParams = method.RequestParameters
			}
			// Populate body example from the Lambda's events/ folder.
			if integ.LambdaFunctionName != "" {
				if example := pickBodyExample(eventExamples(integ.LambdaFunctionName), integ.MethodHTTPMethod); example != nil {
					detail.BodyExample = example
				}
			}
			v1RouteDetails = append(v1RouteDetails, detail)
		}
		sort.Slice(v1RouteDetails, func(i, j int) bool {
			return v1RouteDetails[i].RouteKey < v1RouteDetails[j].RouteKey
		})

		summaries = append(summaries, gatewaySummary{
			APIID:        v1api.ID,
			Name:         v1api.Name,
			Description:  v1api.Description,
			ProtocolType: "REST",
			Version:      "v1",
			Arn:          v1api.APIArn,
			ApiEndpoint:  invokeURL,
			DefaultStage: defaultStage,
			InvokeURL:    invokeURL,
			Routes:       len(resources) - 1, // exclude root
			Integrations: len(integrations),
			Stages:       len(stages),
			Tags:         cloneStringMap(v1api.Tags),
			TagCount:     len(v1api.Tags),
			RouteKeys:    routeKeys,
			RouteDetails: v1RouteDetails,
		})

		// APIGW v1 → SQS/Lambda connections
		for _, integ := range integrations {
			if integ.SQSQueueName != "" {
				conns = append(conns, infraConnection{
					SourceFunction: v1api.ID,
					TargetID:       integ.SQSQueueName,
					TargetName:     integ.SQSQueueName,
					TargetKind:     "apigw-sqs",
					Evidence:       "integration",
					Source:         integ.ResourceID + ":" + integ.MethodHTTPMethod,
				})
			}
			if integ.LambdaFunctionName != "" {
				conns = append(conns, infraConnection{
					SourceFunction: v1api.ID,
					TargetID:       integ.LambdaFunctionName,
					TargetName:     integ.LambdaFunctionName,
					TargetKind:     "apigw-lambda",
					Evidence:       "integration",
					Source:         integ.ResourceID + ":" + integ.MethodHTTPMethod,
				})
			}
		}
	}

	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Name == summaries[j].Name {
			return summaries[i].APIID < summaries[j].APIID
		}
		return summaries[i].Name < summaries[j].Name
	})
	return summaries, conns, warnings
}

// OpenAPI returns a generated OpenAPI 3.1 document for one API Gateway.
// With ?download=1 the response is served as an attachment.
func (h *Handler) OpenAPI(w http.ResponseWriter, r *http.Request) {
	apiID := r.PathValue("apiId")
	summaries, _, _ := h.collectGateways(nil)
	for _, gw := range summaries {
		if gw.APIID != apiID {
			continue
		}
		doc := openapi.Build(openAPIInput(gw))
		if r.URL.Query().Get("download") == "1" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", gw.APIID+".openapi.json"))
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(doc)
		return
	}
	writeError(w, http.StatusNotFound, "gateway not found: "+apiID)
}

// openAPIInput maps a gateway summary onto the OpenAPI generator's input.
func openAPIInput(gw gatewaySummary) openapi.API {
	api := openapi.API{
		ID:          gw.APIID,
		Name:        gw.Name,
		Description: gw.Description,
		Version:     gw.Version,
		Stage:       gw.DefaultStage,
		InvokeURL:   gw.InvokeURL,
	}
	for _, d := range gw.RouteDetails {
		api.Routes = append(api.Routes, openapi.Route{
			RouteKey:          d.RouteKey,
			Method:            d.Method,
			Path:              d.Path,
			IntegrationType:   d.IntegrationType,
			IntegrationTarget: d.IntegrationTarget,
			Params:            methodRequestParams(d.MethodRequestParams),
			RequestExample:    d.BodyExample,
		})
	}
	return api
}

// methodRequestParams converts v1 "method.request.{header|querystring|path}.X"
// declarations into client-facing OpenAPI parameters.
func methodRequestParams(decl map[string]bool) []openapi.Param {
	locations := map[string]string{"header": "header", "querystring": "query", "path": "path"}
	var out []openapi.Param
	for key, required := range decl {
		rest, ok := strings.CutPrefix(key, "method.request.")
		if !ok {
			continue
		}
		loc, name, ok := strings.Cut(rest, ".")
		if in, known := locations[loc]; ok && known && name != "" {
			out = append(out, openapi.Param{Name: name, In: in, Required: required})
		}
	}
	return out
}

// tryRequest is a request sent from the API spec viewer's "Try it" panel.
type tryRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"` // resolved path, relative to the gateway invoke URL
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

type tryResponse struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	Truncated  bool              `json:"truncated,omitempty"`
	DurationMs int64             `json:"durationMs"`
	URL        string            `json:"url"`
}

const tryMaxBody = 1 << 20

// TryOperation sends one request to a gateway's own invoke URL on behalf of
// the UI. Sending server-side avoids browser CORS limits; the target is always
// the gateway's invoke URL, never a caller-supplied host.
func (h *Handler) TryOperation(w http.ResponseWriter, r *http.Request) {
	apiID := r.PathValue("apiId")
	var req tryRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, tryMaxBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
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

	var invokeURL string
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
	target.Path = strings.TrimSuffix(base.Path, "/") + req.Path
	target.RawPath = ""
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
		out.Header.Set("Content-Type", "application/json")
	}
	out.Header.Set("User-Agent", "Tarn-TryIt/1.0")

	client := &http.Client{Timeout: 30 * time.Second}
	start := time.Now()
	resp, err := client.Do(out)
	if err != nil {
		writeError(w, http.StatusBadGateway, "request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, tryMaxBody+1))

	result := tryResponse{
		Status:     resp.StatusCode,
		Headers:    make(map[string]string, len(resp.Header)),
		DurationMs: time.Since(start).Milliseconds(),
		URL:        target.String(),
	}
	if len(raw) > tryMaxBody {
		raw, result.Truncated = raw[:tryMaxBody], true
	}
	result.Body = string(raw)
	for k := range resp.Header {
		result.Headers[k] = resp.Header.Get(k)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

// kmsKeySummaries lists the account's KMS keys with the resources whose
// configuration names each one. References are resolved without side
// effects, so polling never creates AWS managed keys.
func (h *Handler) kmsKeySummaries(functions []*types.FunctionConfig, secrets []*types.Secret, queues []*types.QueueConfig, topics []*types.SNSTopic, tables []*types.DynamoDBTable, pools []cognitosvc.PoolSummary) []kmsKeySummary {
	if h.kms == nil {
		return nil
	}
	refs := map[string][]kmsKeyReference{}
	add := func(keyRef string, ref kmsKeyReference) {
		if keyRef == "" {
			return
		}
		if id, ok := h.kms.LookupKeyID(keyRef); ok {
			refs[id] = append(refs[id], ref)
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
