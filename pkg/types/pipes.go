package types

import "time"

const (
	PipeStateRunning = "RUNNING"
	PipeStateStopped = "STOPPED"
)

// PipeDeadLetterConfig specifies a dead-letter destination (SQS queue or SNS topic ARN)
// for records that fail processing after exhausting retries.
type PipeDeadLetterConfig struct {
	Arn string `json:"Arn,omitempty"`
}

// PipeSourceDynamoDBStreamParameters configures a DynamoDB Streams pipe source.
type PipeSourceDynamoDBStreamParameters struct {
	BatchSize                      *int                  `json:"BatchSize,omitempty"`
	DeadLetterConfig               *PipeDeadLetterConfig `json:"DeadLetterConfig,omitempty"`
	MaximumBatchingWindowInSeconds *int                  `json:"MaximumBatchingWindowInSeconds,omitempty"`
	MaximumRecordAgeInSeconds      *int                  `json:"MaximumRecordAgeInSeconds,omitempty"`
	MaximumRetryAttempts           *int                  `json:"MaximumRetryAttempts,omitempty"`
	OnPartialBatchItemFailure      string                `json:"OnPartialBatchItemFailure,omitempty"`
	ParallelizationFactor          *int                  `json:"ParallelizationFactor,omitempty"`
	StartingPosition               string                `json:"StartingPosition,omitempty"`
	StartingPositionTimestamp      *float64              `json:"StartingPositionTimestamp,omitempty"`
}

// PipeSourceParameters holds source-specific settings and optional filter criteria.
type PipeSourceParameters struct {
	FilterCriteria           *FilterCriteria                     `json:"FilterCriteria,omitempty"`
	DynamoDBStreamParameters *PipeSourceDynamoDBStreamParameters `json:"DynamoDBStreamParameters,omitempty"`
}

// PipeEnrichmentHttpParameters holds optional HTTP parameters for enrichment calls.
type PipeEnrichmentHttpParameters struct {
	HeaderParameters      map[string]string `json:"HeaderParameters,omitempty"`
	PathParameterValues   []string          `json:"PathParameterValues,omitempty"`
	QueryStringParameters map[string]string `json:"QueryStringParameters,omitempty"`
}

// PipeEnrichmentParameters holds configuration for the optional enrichment stage.
type PipeEnrichmentParameters struct {
	InputTemplate  string                        `json:"InputTemplate,omitempty"`
	HttpParameters *PipeEnrichmentHttpParameters `json:"HttpParameters,omitempty"`
}

// PipeTargetEventBridgeEventBusParameters configures an EventBridge Event Bus target.
type PipeTargetEventBridgeEventBusParameters struct {
	DetailType string   `json:"DetailType,omitempty"`
	EndpointId string   `json:"EndpointId,omitempty"`
	Resources  []string `json:"Resources,omitempty"`
	Source     string   `json:"Source,omitempty"`
	Time       string   `json:"Time,omitempty"`
}

// PipeTargetParameters holds target-specific settings and optional input transformation.
type PipeTargetParameters struct {
	InputTemplate                 string                                   `json:"InputTemplate,omitempty"`
	EventBridgeEventBusParameters *PipeTargetEventBridgeEventBusParameters `json:"EventBridgeEventBusParameters,omitempty"`
}

// PipeCloudwatchLogsLogDestination configures CloudWatch Logs delivery for a pipe.
type PipeCloudwatchLogsLogDestination struct {
	LogGroupArn string `json:"LogGroupArn,omitempty"`
}

// PipeLogConfiguration configures pipe execution logging.
type PipeLogConfiguration struct {
	CloudwatchLogsLogDestination *PipeCloudwatchLogsLogDestination `json:"CloudwatchLogsLogDestination,omitempty"`
	IncludeExecutionData         []string                          `json:"IncludeExecutionData,omitempty"`
	Level                        string                            `json:"Level,omitempty"`
}

// Pipe represents an EventBridge Pipe configuration and runtime state.
type Pipe struct {
	Name                 string                    `json:"Name"`
	Arn                  string                    `json:"Arn"`
	Description          string                    `json:"Description,omitempty"`
	DesiredState         string                    `json:"DesiredState"`
	CurrentState         string                    `json:"CurrentState"`
	StateReason          string                    `json:"StateReason,omitempty"`
	Source               string                    `json:"Source"`
	SourceParameters     *PipeSourceParameters     `json:"SourceParameters,omitempty"`
	Enrichment           string                    `json:"Enrichment,omitempty"`
	EnrichmentParameters *PipeEnrichmentParameters `json:"EnrichmentParameters,omitempty"`
	Target               string                    `json:"Target"`
	TargetParameters     *PipeTargetParameters     `json:"TargetParameters,omitempty"`
	RoleArn              string                    `json:"RoleArn,omitempty"`
	KmsKeyIdentifier     string                    `json:"KmsKeyIdentifier,omitempty"`
	LogConfiguration     *PipeLogConfiguration     `json:"LogConfiguration,omitempty"`
	Tags                 map[string]string         `json:"Tags,omitempty"`
	CreationTime         time.Time                 `json:"CreationTime"`
	LastModifiedTime     time.Time                 `json:"LastModifiedTime"`

	// Internal runtime/checkpoint state persisted to disk (excluded from AWS REST-JSON responses).
	LastStreamSequence string     `json:"lastStreamSequence,omitempty"`
	ReceivedCount      int64      `json:"receivedCount,omitempty"`
	FilteredCount      int64      `json:"filteredCount,omitempty"`
	DeliveredCount     int64      `json:"deliveredCount,omitempty"`
	FailedCount        int64      `json:"failedCount,omitempty"`
	LastError          string     `json:"lastError,omitempty"`
	LastDeliveredAt    *time.Time `json:"lastDeliveredAt,omitempty"`
}
