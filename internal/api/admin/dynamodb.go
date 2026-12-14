package admin

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	dynamodbsvc "github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	defaultDynamoReadLimit   = 50
	maxDynamoReadLimit       = 500
	defaultDynamoStreamLimit = 100
	maxDynamoStreamLimit     = 500
)

type dynamoKeySchemaItem struct {
	AttributeName string `json:"attributeName"`
	KeyType       string `json:"keyType"`
}

type dynamoAttributeDefinition struct {
	AttributeName string `json:"attributeName"`
	AttributeType string `json:"attributeType"`
}

type dynamoProjection struct {
	ProjectionType   string   `json:"projectionType,omitempty"`
	NonKeyAttributes []string `json:"nonKeyAttributes,omitempty"`
}

type dynamoThroughput struct {
	ReadCapacityUnits      int64 `json:"readCapacityUnits"`
	WriteCapacityUnits     int64 `json:"writeCapacityUnits"`
	NumberOfDecreasesToday int64 `json:"numberOfDecreasesToday,omitempty"`
}

type dynamoLSIDetail struct {
	IndexName      string                `json:"indexName"`
	IndexArn       string                `json:"indexArn,omitempty"`
	KeySchema      []dynamoKeySchemaItem `json:"keySchema"`
	Projection     dynamoProjection      `json:"projection"`
	ItemCount      int64                 `json:"itemCount"`
	IndexSizeBytes int64                 `json:"indexSizeBytes"`
}

type dynamoGSIDetail struct {
	IndexName             string                `json:"indexName"`
	IndexArn              string                `json:"indexArn,omitempty"`
	IndexStatus           string                `json:"indexStatus,omitempty"`
	KeySchema             []dynamoKeySchemaItem `json:"keySchema"`
	Projection            dynamoProjection      `json:"projection"`
	ProvisionedThroughput *dynamoThroughput     `json:"provisionedThroughput,omitempty"`
	ItemCount             int64                 `json:"itemCount"`
	IndexSizeBytes        int64                 `json:"indexSizeBytes"`
}

type dynamoTTLDetail struct {
	AttributeName string `json:"attributeName,omitempty"`
	Status        string `json:"status"`
}

type dynamoBackupsDetail struct {
	Status                     string  `json:"status"`
	PointInTimeRecoveryStatus  string  `json:"pointInTimeRecoveryStatus"`
	EarliestRestorableDateTime *string `json:"earliestRestorableDateTime,omitempty"`
	LatestRestorableDateTime   *string `json:"latestRestorableDateTime,omitempty"`
}

type dynamoKinesisDestination struct {
	StreamArn         string `json:"streamArn"`
	DestinationStatus string `json:"destinationStatus"`
}

type dynamoSSEDetail struct {
	Status          string `json:"status"`
	SSEType         string `json:"sseType"`
	KMSMasterKeyArn string `json:"kmsMasterKeyArn,omitempty"`
}

type dynamoStreamShardDetail struct {
	ShardID                string `json:"shardId"`
	StartingSequenceNumber string `json:"startingSequenceNumber,omitempty"`
	EndingSequenceNumber   string `json:"endingSequenceNumber,omitempty"`
}

type dynamoStreamDetail struct {
	Arn      string                    `json:"arn"`
	Label    string                    `json:"label,omitempty"`
	Status   string                    `json:"status"`
	ViewType string                    `json:"viewType,omitempty"`
	Shards   []dynamoStreamShardDetail `json:"shards"`
}

type dynamoTriggerIntegration struct {
	UUID           string                `json:"uuid"`
	FunctionName   string                `json:"functionName"`
	State          string                `json:"state"`
	BatchSize      int                   `json:"batchSize"`
	EventSourceArn string                `json:"eventSourceArn,omitempty"`
	LastResult     string                `json:"lastResult,omitempty"`
	FilterCriteria *types.FilterCriteria `json:"filterCriteria,omitempty"`
	LogGroup       string                `json:"logGroup,omitempty"`
}

type dynamoLambdaIntegration struct {
	FunctionName string `json:"functionName"`
	Runtime      string `json:"runtime"`
	State        string `json:"state"`
	EnvKey       string `json:"envKey"`
	MatchType    string `json:"matchType"`
	LogGroup     string `json:"logGroup,omitempty"`
}

type dynamoStepFunctionIntegration struct {
	Name       string   `json:"name"`
	Arn        string   `json:"arn"`
	Type       string   `json:"type"`
	Status     string   `json:"status"`
	MatchType  string   `json:"matchType"`
	StateNames []string `json:"stateNames"`
}

type dynamoKMSIntegration struct {
	KeyID       string   `json:"keyId"`
	Arn         string   `json:"arn"`
	Aliases     []string `json:"aliases"`
	Description string   `json:"description,omitempty"`
	State       string   `json:"state"`
}

type dynamoIntegrations struct {
	Triggers      []dynamoTriggerIntegration      `json:"triggers"`
	Lambdas       []dynamoLambdaIntegration       `json:"lambdas"`
	ECS           []ecsRefIntegration             `json:"ecs"`
	StepFunctions []dynamoStepFunctionIntegration `json:"stepFunctions"`
	KMSKey        *dynamoKMSIntegration           `json:"kmsKey,omitempty"`
}

type dynamoTableDetailResponse struct {
	Table struct {
		Name                      string                      `json:"name"`
		Arn                       string                      `json:"arn"`
		ID                        string                      `json:"id"`
		Status                    string                      `json:"status"`
		CreatedDate               string                      `json:"createdDate"`
		BillingMode               string                      `json:"billingMode,omitempty"`
		TableClass                string                      `json:"tableClass,omitempty"`
		ItemCount                 int64                       `json:"itemCount"`
		TableSizeBytes            int64                       `json:"tableSizeBytes"`
		DeletionProtectionEnabled bool                        `json:"deletionProtectionEnabled"`
		AttributeDefinitions      []dynamoAttributeDefinition `json:"attributeDefinitions"`
		KeySchema                 []dynamoKeySchemaItem       `json:"keySchema"`
		ProvisionedThroughput     *dynamoThroughput           `json:"provisionedThroughput,omitempty"`
		LocalSecondaryIndexes     []dynamoLSIDetail           `json:"localSecondaryIndexes"`
		GlobalSecondaryIndexes    []dynamoGSIDetail           `json:"globalSecondaryIndexes"`
		StreamEnabled             bool                        `json:"streamEnabled"`
		StreamViewType            string                      `json:"streamViewType,omitempty"`
		LatestStreamArn           string                      `json:"latestStreamArn,omitempty"`
		LatestStreamLabel         string                      `json:"latestStreamLabel,omitempty"`
		SSEDescription            *dynamoSSEDetail            `json:"sseDescription,omitempty"`
	} `json:"table"`
	TTL                 dynamoTTLDetail            `json:"ttl"`
	ContinuousBackups   dynamoBackupsDetail        `json:"continuousBackups"`
	KinesisDestinations []dynamoKinesisDestination `json:"kinesisDestinations"`
	Tags                map[string]string          `json:"tags"`
	Stream              *dynamoStreamDetail        `json:"stream,omitempty"`
	Integrations        dynamoIntegrations         `json:"integrations"`
}

// DynamoTableDetail returns schema, indexes, TTL, backups, stream shards, tags, and integrations.
func (h *Handler) DynamoTableDetail(w http.ResponseWriter, r *http.Request) {
	name, ok := h.requireDynamoTable(w, r)
	if !ok {
		return
	}
	table, err := h.dynamodb.DescribeTable(name)
	if err != nil {
		writeDynamoError(w, err)
		return
	}

	resp := dynamoTableDetailResponse{
		TTL:                 dynamoTTLDetail{Status: "DISABLED"},
		ContinuousBackups:   dynamoBackupsDetail{Status: "DISABLED", PointInTimeRecoveryStatus: "DISABLED"},
		KinesisDestinations: []dynamoKinesisDestination{},
		Tags:                map[string]string{},
	}
	t := &resp.Table
	t.Name, t.Arn, t.ID, t.Status = table.TableName, table.TableArn, table.TableId, table.TableStatus
	t.CreatedDate = formatUnixFloatRFC3339(table.CreationDateTime)
	if table.BillingModeSummary != nil {
		t.BillingMode = table.BillingModeSummary.BillingMode
	}
	if table.TableClassSummary != nil {
		t.TableClass = table.TableClassSummary.TableClass
	}
	t.ItemCount, t.TableSizeBytes, t.DeletionProtectionEnabled = table.ItemCount, table.TableSizeBytes, table.DeletionProtectionEnabled
	t.AttributeDefinitions = make([]dynamoAttributeDefinition, 0, len(table.AttributeDefinitions))
	for _, ad := range table.AttributeDefinitions {
		t.AttributeDefinitions = append(t.AttributeDefinitions, dynamoAttributeDefinition{AttributeName: ad.AttributeName, AttributeType: ad.AttributeType})
	}
	t.KeySchema = toDynamoKeySchema(table.KeySchema)
	t.ProvisionedThroughput = toDynamoThroughput(table.ProvisionedThroughput)
	t.LocalSecondaryIndexes = make([]dynamoLSIDetail, 0, len(table.LocalSecondaryIndexes))
	for _, lsi := range table.LocalSecondaryIndexes {
		t.LocalSecondaryIndexes = append(t.LocalSecondaryIndexes, dynamoLSIDetail{
			IndexName: lsi.IndexName, IndexArn: lsi.IndexArn, KeySchema: toDynamoKeySchema(lsi.KeySchema),
			Projection: dynamoProjection{ProjectionType: lsi.Projection.ProjectionType, NonKeyAttributes: lsi.Projection.NonKeyAttributes},
			ItemCount:  lsi.ItemCount, IndexSizeBytes: lsi.IndexSizeBytes,
		})
	}
	t.GlobalSecondaryIndexes = make([]dynamoGSIDetail, 0, len(table.GlobalSecondaryIndexes))
	for _, gsi := range table.GlobalSecondaryIndexes {
		t.GlobalSecondaryIndexes = append(t.GlobalSecondaryIndexes, dynamoGSIDetail{
			IndexName: gsi.IndexName, IndexArn: gsi.IndexArn, IndexStatus: gsi.IndexStatus, KeySchema: toDynamoKeySchema(gsi.KeySchema),
			Projection:            dynamoProjection{ProjectionType: gsi.Projection.ProjectionType, NonKeyAttributes: gsi.Projection.NonKeyAttributes},
			ProvisionedThroughput: toDynamoThroughput(gsi.ProvisionedThroughput),
			ItemCount:             gsi.ItemCount, IndexSizeBytes: gsi.IndexSizeBytes,
		})
	}
	if table.StreamSpecification != nil {
		t.StreamEnabled, t.StreamViewType = table.StreamSpecification.StreamEnabled, table.StreamSpecification.StreamViewType
	}
	t.LatestStreamArn, t.LatestStreamLabel = table.LatestStreamArn, table.LatestStreamLabel
	if table.SSEDescription != nil {
		t.SSEDescription = &dynamoSSEDetail{
			Status: table.SSEDescription.Status, SSEType: table.SSEDescription.SSEType, KMSMasterKeyArn: table.SSEDescription.KMSMasterKeyArn,
		}
	}

	if ttlDesc, err := h.dynamodb.DescribeTimeToLive(table.TableName); err == nil {
		if inner := mapField(ttlDesc, "TimeToLiveDescription"); inner != nil {
			if s := stringField(inner, "TimeToLiveStatus"); s != "" {
				resp.TTL.Status = s
			}
			resp.TTL.AttributeName = stringField(inner, "AttributeName")
		}
	}
	if cbDesc, err := h.dynamodb.DescribeContinuousBackups(table.TableName); err == nil {
		if inner := mapField(cbDesc, "ContinuousBackupsDescription"); inner != nil {
			if s := stringField(inner, "ContinuousBackupsStatus"); s != "" {
				resp.ContinuousBackups.Status = s
			}
			if pitr := mapField(inner, "PointInTimeRecoveryDescription"); pitr != nil {
				if s := stringField(pitr, "PointInTimeRecoveryStatus"); s != "" {
					resp.ContinuousBackups.PointInTimeRecoveryStatus = s
				}
				if v, ok := pitr["EarliestRestorableDateTime"].(float64); ok && v > 0 {
					s := formatUnixFloatRFC3339(v)
					resp.ContinuousBackups.EarliestRestorableDateTime = &s
				}
				if v, ok := pitr["LatestRestorableDateTime"].(float64); ok && v > 0 {
					s := formatUnixFloatRFC3339(v)
					resp.ContinuousBackups.LatestRestorableDateTime = &s
				}
			}
		}
	}
	if kinDesc, err := h.dynamodb.DescribeKinesisStreamingDestination(table.TableName); err == nil {
		if dests, ok := kinDesc["KinesisDataStreamDestinations"].([]map[string]any); ok {
			for _, d := range dests {
				if arn := stringField(d, "StreamArn"); arn != "" {
					resp.KinesisDestinations = append(resp.KinesisDestinations, dynamoKinesisDestination{
						StreamArn: arn, DestinationStatus: stringField(d, "DestinationStatus"),
					})
				}
			}
		}
	}
	if tags, err := h.dynamodb.ListTagsOfResource(table.TableArn); err == nil {
		for _, tag := range tags {
			if tag.Key != "" {
				resp.Tags[tag.Key] = tag.Value
			}
		}
	}
	if table.LatestStreamArn != "" {
		if desc, err := h.dynamodb.DescribeStream(table.LatestStreamArn, 100, ""); err == nil {
			if sd := mapField(desc, "StreamDescription"); sd != nil {
				stream := &dynamoStreamDetail{
					Arn: table.LatestStreamArn, Label: table.LatestStreamLabel,
					Status: stringField(sd, "StreamStatus"), ViewType: stringField(sd, "StreamViewType"),
					Shards: []dynamoStreamShardDetail{},
				}
				if shards, ok := sd["Shards"].([]map[string]any); ok {
					for _, sh := range shards {
						sr := mapField(sh, "SequenceNumberRange")
						stream.Shards = append(stream.Shards, dynamoStreamShardDetail{
							ShardID:                stringField(sh, "ShardId"),
							StartingSequenceNumber: stringField(sr, "StartingSequenceNumber"),
							EndingSequenceNumber:   stringField(sr, "EndingSequenceNumber"),
						})
					}
				}
				resp.Stream = stream
			}
		}
	}

	resp.Integrations = h.collectDynamoTableIntegrations(table)
	awsproto.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) collectDynamoTableIntegrations(table *types.DynamoDBTable) dynamoIntegrations {
	out := dynamoIntegrations{
		Triggers: []dynamoTriggerIntegration{}, Lambdas: []dynamoLambdaIntegration{},
		ECS: []ecsRefIntegration{}, StepFunctions: []dynamoStepFunctionIntegration{},
	}
	if table == nil {
		return out
	}

	tableNameLower := strings.ToLower(strings.TrimSpace(table.TableName))
	tableArnLower := strings.ToLower(strings.TrimSpace(table.TableArn))
	streamArnLower := strings.ToLower(strings.TrimSpace(table.LatestStreamArn))

	matchesRef := func(key, value string) (string, bool) {
		val := strings.TrimSpace(value)
		if val == "" {
			return "", false
		}
		lower := strings.ToLower(val)
		switch {
		case streamArnLower != "" && lower == streamArnLower:
			return "stream-arn", true
		case tableArnLower != "" && lower == tableArnLower:
			return "table-arn", true
		case strings.HasPrefix(lower, "arn:aws:dynamodb:"):
			if strings.EqualFold(dynamoTableNameFromArn(val), table.TableName) {
				if strings.Contains(lower, ":stream/") {
					return "stream-arn", true
				}
				return "table-arn", true
			}
			return "", false
		case looksLikeDynamoEnvKey(strings.ToUpper(strings.TrimSpace(key))) && lower == tableNameLower:
			return "table-name", true
		}
		return "", false
	}

	if h.esm != nil {
		for _, m := range h.esm.ListMappings("", "") {
			if normalizeEventSourceType(m) != "dynamodb-stream" {
				continue
			}
			srcLower := strings.ToLower(strings.TrimSpace(m.EventSourceArn))
			if !strings.EqualFold(eventSourceDisplayName(m), table.TableName) &&
				(streamArnLower == "" || srcLower != streamArnLower) &&
				(tableArnLower == "" || !strings.HasPrefix(srcLower, tableArnLower)) {
				continue
			}
			out.Triggers = append(out.Triggers, dynamoTriggerIntegration{
				UUID: m.UUID, FunctionName: m.FunctionName, State: m.State, BatchSize: m.BatchSize,
				EventSourceArn: m.EventSourceArn, LastResult: m.LastProcessingResult,
				FilterCriteria: m.FilterCriteria, LogGroup: "/aws/lambda/" + m.FunctionName,
			})
		}
		slices.SortFunc(out.Triggers, func(a, b dynamoTriggerIntegration) int {
			return cmp.Or(cmp.Compare(a.FunctionName, b.FunctionName), cmp.Compare(a.UUID, b.UUID))
		})
	}

	if h.lambda != nil {
		if fns, err := h.lambda.ListFunctions(); err == nil {
			seen := map[string]struct{}{}
			for _, fn := range fns {
				for k, v := range fn.Environment {
					mt, ok := matchesRef(k, v)
					if !ok {
						continue
					}
					if _, dup := seen[fn.FunctionName+"|"+k]; dup {
						continue
					}
					seen[fn.FunctionName+"|"+k] = struct{}{}
					out.Lambdas = append(out.Lambdas, dynamoLambdaIntegration{
						FunctionName: fn.FunctionName, Runtime: string(fn.Runtime), State: string(fn.State),
						EnvKey: k, MatchType: mt, LogGroup: "/aws/lambda/" + fn.FunctionName,
					})
				}
			}
			slices.SortFunc(out.Lambdas, func(a, b dynamoLambdaIntegration) int {
				return cmp.Or(cmp.Compare(a.FunctionName, b.FunctionName), cmp.Compare(a.EnvKey, b.EnvKey))
			})
		}
	}

	out.ECS = h.collectECSRefIntegrations(true, func(env []types.KeyValuePair) []ecsEnvMatch {
		var hits []ecsEnvMatch
		for _, e := range env {
			if mt, ok := matchesRef(e.Name, e.Value); ok {
				hits = append(hits, ecsEnvMatch{envKey: e.Name, matchType: mt})
			}
		}
		return hits
	})
	slices.SortFunc(out.ECS, func(a, b ecsRefIntegration) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.EnvKey, b.EnvKey))
	})

	if h.stepfunctions != nil {
		for _, sm := range h.stepfunctions.ListStateMachines() {
			if mt, stateNames := matchDynamoInASL(sm.Definition, table.TableName, table.TableArn); mt != "" {
				out.StepFunctions = append(out.StepFunctions, dynamoStepFunctionIntegration{
					Name: sm.Name, Arn: sm.Arn, Type: sm.Type, Status: sm.Status, MatchType: mt, StateNames: stateNames,
				})
			}
		}
		slices.SortFunc(out.StepFunctions, func(a, b dynamoStepFunctionIntegration) int { return cmp.Compare(a.Name, b.Name) })
	}

	if h.kms != nil && table.SSEDescription != nil && table.SSEDescription.KMSMasterKeyArn != "" {
		if keyID, ok := h.kms.LookupKeyID(table.SSEDescription.KMSMasterKeyArn); ok {
			for _, ks := range h.kms.KeySummaries() {
				if ks.ID == keyID {
					aliases := ks.Aliases
					if aliases == nil {
						aliases = []string{}
					}
					out.KMSKey = &dynamoKMSIntegration{
						KeyID: ks.ID, Arn: ks.Arn, Aliases: aliases, Description: ks.Description, State: ks.State,
					}
					break
				}
			}
		}
	}

	return out
}

func matchDynamoInASL(definition, tableName, tableArn string) (string, []string) {
	var doc map[string]any
	if strings.TrimSpace(definition) == "" || json.Unmarshal([]byte(definition), &doc) != nil {
		return "", nil
	}
	states := mapField(doc, "States")
	if states == nil {
		return "", nil
	}
	tableArnLower := strings.ToLower(tableArn)
	var matchedStates []string
	var matchType string
	var walk func(v any, anyStringMatch bool) bool
	walk = func(v any, anyStringMatch bool) bool {
		switch node := v.(type) {
		case map[string]any:
			for k, val := range node {
				if !anyStringMatch && strings.EqualFold(k, "TableName") {
					if str, ok := val.(string); ok && (strings.EqualFold(str, tableName) || (tableArn != "" && strings.EqualFold(str, tableArn))) {
						if matchType == "" {
							matchType = "asl-table-name"
						}
						return true
					}
				}
				if walk(val, anyStringMatch) {
					return true
				}
			}
		case []any:
			for _, elem := range node {
				if walk(elem, anyStringMatch) {
					return true
				}
			}
		case string:
			if anyStringMatch {
				return tableName != "" && strings.EqualFold(strings.TrimSpace(node), tableName)
			}
			if tableArnLower != "" && strings.Contains(strings.ToLower(node), tableArnLower) {
				matchType = "asl-table-arn"
				return true
			}
		}
		return false
	}

	for stateName, rawState := range states {
		stateMap, ok := rawState.(map[string]any)
		if !ok {
			continue
		}
		hasDynamoRes := strings.Contains(strings.ToLower(stringField(stateMap, "Resource")), ":dynamodb:")
		if walk(stateMap, false) || (hasDynamoRes && walk(rawState, true)) {
			if hasDynamoRes && matchType == "" {
				matchType = "asl-dynamodb-task"
			}
			matchedStates = append(matchedStates, stateName)
		}
	}
	slices.Sort(matchedStates)
	return matchType, matchedStates
}

type dynamoReadResponse struct {
	Items            []map[string]any `json:"items"`
	Count            int              `json:"count"`
	ScannedCount     int              `json:"scannedCount"`
	LastEvaluatedKey map[string]any   `json:"lastEvaluatedKey,omitempty"`
}

// DynamoScan scans a table or secondary index for the built-in viewer.
func (h *Handler) DynamoScan(w http.ResponseWriter, r *http.Request) {
	h.handleDynamoRead(w, r, false)
}

// DynamoQuery queries a table or secondary index for the built-in viewer.
func (h *Handler) DynamoQuery(w http.ResponseWriter, r *http.Request) {
	h.handleDynamoRead(w, r, true)
}

func (h *Handler) handleDynamoRead(w http.ResponseWriter, r *http.Request, isQuery bool) {
	name, ok := h.requireDynamoTable(w, r)
	if !ok {
		return
	}
	var input dynamodbsvc.ReadInput
	if !decodeJSONBody(w, r, &input, !isQuery) {
		return
	}
	input.TableName = name
	input.IndexName = strings.TrimSpace(input.IndexName)
	input.Select = strings.TrimSpace(input.Select)
	input.Limit = clampLimit(input.Limit, defaultDynamoReadLimit, maxDynamoReadLimit)

	op := h.dynamodb.Scan
	if isQuery {
		op = h.dynamodb.Query
	}
	res, err := op(&input)
	if err != nil {
		writeDynamoError(w, err)
		return
	}
	items := res.Items
	if items == nil {
		items = []map[string]any{}
	}
	awsproto.WriteJSON(w, http.StatusOK, dynamoReadResponse{
		Items: items, Count: res.Count, ScannedCount: res.ScannedCount, LastEvaluatedKey: res.LastEvaluatedKey,
	})
}

// DynamoGetItem retrieves a single item by primary key.
func (h *Handler) DynamoGetItem(w http.ResponseWriter, r *http.Request) {
	name, ok := h.requireDynamoTable(w, r)
	if !ok {
		return
	}
	var req struct {
		Key                      map[string]any    `json:"key"`
		ProjectionExpression     string            `json:"projectionExpression"`
		ExpressionAttributeNames map[string]string `json:"expressionAttributeNames"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	item, err := h.dynamodb.GetItem(name, req.Key, req.ProjectionExpression, req.ExpressionAttributeNames)
	if err != nil {
		writeDynamoError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"item": item, "found": item != nil})
}

func (h *Handler) handleDynamoWrite(w http.ResponseWriter, r *http.Request, op func(*dynamodbsvc.WriteInput) (map[string]any, error)) {
	name, ok := h.requireDynamoTable(w, r)
	if !ok {
		return
	}
	var input dynamodbsvc.WriteInput
	if !decodeJSONBody(w, r, &input, false) {
		return
	}
	input.TableName = name
	attrs, err := op(&input)
	if err != nil {
		writeDynamoError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "attributes": attrs})
}

// DynamoPutItem creates or replaces an item in a table.
func (h *Handler) DynamoPutItem(w http.ResponseWriter, r *http.Request) {
	h.handleDynamoWrite(w, r, h.dynamodb.PutItem)
}

// DynamoUpdateItem updates an item in a table using UpdateExpression.
func (h *Handler) DynamoUpdateItem(w http.ResponseWriter, r *http.Request) {
	h.handleDynamoWrite(w, r, h.dynamodb.UpdateItem)
}

// DynamoDeleteItem deletes an item from a table by primary key.
func (h *Handler) DynamoDeleteItem(w http.ResponseWriter, r *http.Request) {
	h.handleDynamoWrite(w, r, h.dynamodb.DeleteItem)
}

// DynamoStreamRecords fetches stream records for a table's latest stream.
func (h *Handler) DynamoStreamRecords(w http.ResponseWriter, r *http.Request) {
	name, ok := h.requireDynamoTable(w, r)
	if !ok {
		return
	}
	table, err := h.dynamodb.DescribeTable(name)
	if err != nil {
		writeDynamoError(w, err)
		return
	}
	if table.LatestStreamArn == "" {
		writeError(w, http.StatusBadRequest, "dynamodb stream is not enabled on table "+table.TableName)
		return
	}

	q := r.URL.Query()
	limit := defaultDynamoStreamLimit
	if parsed, err := strconv.Atoi(strings.TrimSpace(q.Get("limit"))); err == nil {
		limit = clampLimit(parsed, defaultDynamoStreamLimit, maxDynamoStreamLimit)
	}
	shardID := strings.TrimSpace(q.Get("shardId"))
	if shardID == "" {
		if desc, err := h.dynamodb.DescribeStream(table.LatestStreamArn, 10, ""); err == nil {
			if shards, ok := mapField(desc, "StreamDescription")["Shards"].([]map[string]any); ok && len(shards) > 0 {
				shardID = stringField(shards[0], "ShardId")
			}
		}
	}
	if shardID == "" {
		shardID = "shardId-000000000000"
	}

	iterator := strings.TrimSpace(q.Get("shardIterator"))
	if iterator == "" {
		iteratorType := cmp.Or(strings.ToUpper(strings.TrimSpace(q.Get("iteratorType"))), "TRIM_HORIZON")
		if iterator, err = h.dynamodb.GetShardIterator(table.LatestStreamArn, shardID, iteratorType, strings.TrimSpace(q.Get("sequenceNumber"))); err != nil {
			writeDynamoError(w, err)
			return
		}
	}

	records, nextIterator, err := h.dynamodb.GetRecords(iterator, limit)
	if err != nil {
		writeDynamoError(w, err)
		return
	}
	if records == nil {
		records = []*types.StreamRecord{}
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{
		"streamArn":         table.LatestStreamArn,
		"streamViewType":    dynamoStreamViewType(table),
		"shardId":           shardID,
		"records":           records,
		"nextShardIterator": nextIterator,
	})
}

func (h *Handler) requireDynamoTable(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !requireService(w, h.dynamodb != nil, "dynamodb service unavailable") {
		return "", false
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "table name is required")
		return "", false
	}
	return name, true
}

func toDynamoKeySchema(in []types.DynamoDBKeySchemaElement) []dynamoKeySchemaItem {
	out := make([]dynamoKeySchemaItem, 0, len(in))
	for _, ks := range in {
		out = append(out, dynamoKeySchemaItem{AttributeName: ks.AttributeName, KeyType: ks.KeyType})
	}
	return out
}

func toDynamoThroughput(pt *types.DynamoDBProvisionedThroughput) *dynamoThroughput {
	if pt == nil {
		return nil
	}
	return &dynamoThroughput{
		ReadCapacityUnits:      pt.ReadCapacityUnits,
		WriteCapacityUnits:     pt.WriteCapacityUnits,
		NumberOfDecreasesToday: pt.NumberOfDecreasesToday,
	}
}

func clampLimit(value, def, maxVal int) int {
	if value <= 0 {
		return def
	}
	return min(value, maxVal)
}

func formatUnixFloatRFC3339(ts float64) string {
	if ts <= 0 {
		return ""
	}
	return dynamoCreationTime(ts).Format(time.RFC3339)
}

func writeDynamoError(w http.ResponseWriter, err error) {
	var svcErr *dynamodbsvc.ServiceError
	if errors.As(err, &svcErr) {
		status := svcErr.StatusCode()
		if svcErr.Code == "ResourceNotFoundException" {
			status = http.StatusNotFound
		}
		awsproto.WriteJSON(w, status, map[string]string{"error": svcErr.Message, "code": svcErr.Code})
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}
