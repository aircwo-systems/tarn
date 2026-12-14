package dynamodb

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	dynamodbsvc "github.com/aircwo-systems/tarn/internal/dynamodb"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	dynamoPrefix       = "DynamoDB_20120810."
	dynamoStreamPrefix = "DynamoDBStreams_20120810."
)

type Handler struct{ svc *dynamodbsvc.Service }

func NewHandler(svc *dynamodbsvc.Service) *Handler { return &Handler{svc: svc} }

func IsDynamoDBRequest(r *http.Request) bool {
	_, ok1 := awsproto.TargetAction(r, dynamoPrefix)
	_, ok2 := awsproto.TargetAction(r, dynamoStreamPrefix)
	return ok1 || ok2
}

type operation = func(*dynamodbsvc.Service, []byte) (any, error)

func serErr(err error) error {
	return &dynamodbsvc.ServiceError{Code: "SerializationException", Message: err.Error()}
}

func op[T, O any](fn func(*dynamodbsvc.Service, *T) (O, error)) operation {
	return awsproto.Op(fn, serErr)
}

type dynamoReq struct {
	TableName                 string              `json:"TableName"`
	IndexName                 string              `json:"IndexName"`
	ContributorInsightsAction string              `json:"ContributorInsightsAction"`
	StreamArn                 string              `json:"StreamArn"`
	ResourceArn               string              `json:"ResourceArn"`
	Tags                      []types.DynamoDBTag `json:"Tags"`
	TagKeys                   []string            `json:"TagKeys"`
	Limit                     int                 `json:"Limit"`
	ExclusiveStartTableName   string              `json:"ExclusiveStartTableName"`
	ExclusiveStartStreamArn   string              `json:"ExclusiveStartStreamArn"`
	ExclusiveStartShardId     string              `json:"ExclusiveStartShardId"`
	ShardId                   string              `json:"ShardId"`
	ShardIteratorType         string              `json:"ShardIteratorType"`
	SequenceNumber            string              `json:"SequenceNumber"`
	ShardIterator             string              `json:"ShardIterator"`
	Key                       map[string]any      `json:"Key"`
	ProjectionExpression      string              `json:"ProjectionExpression"`
	ExpressionAttributeNames  map[string]string   `json:"ExpressionAttributeNames"`
	TimeToLiveSpecification   struct {
		AttributeName string `json:"AttributeName"`
		Enabled       bool   `json:"Enabled"`
	} `json:"TimeToLiveSpecification"`
	PointInTimeRecoverySpecification struct {
		PointInTimeRecoveryEnabled bool `json:"PointInTimeRecoveryEnabled"`
	} `json:"PointInTimeRecoverySpecification"`
}

var tableOps = map[string]operation{
	"CreateTable": func(svc *dynamodbsvc.Service, body []byte) (any, error) {
		table, err := decodeCreateTable(body)
		if err != nil {
			return nil, err
		}
		out, err := svc.CreateTable(table)
		return tableDescription(out), err
	},
	"UpdateTable": op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.UpdateTableInput) (any, error) {
		out, err := svc.UpdateTable(r)
		return tableDescription(out), err
	}),
	"DeleteTable": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		out, err := svc.DeleteTable(r.TableName)
		return tableDescription(out), err
	}),
	"DescribeTable": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		out, err := svc.DescribeTable(r.TableName)
		return map[string]any{"Table": tableOutput(out)}, err
	}),
	"ListTables": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		tables, last, err := svc.ListTables(r.Limit, r.ExclusiveStartTableName)
		return paged("TableNames", tables, "LastEvaluatedTableName", last), err
	}),
	"TagResource": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return struct{}{}, svc.TagResource(r.ResourceArn, r.Tags)
	}),
	"UntagResource": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return struct{}{}, svc.UntagResource(r.ResourceArn, r.TagKeys)
	}),
	"ListTagsOfResource": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		tags, err := svc.ListTagsOfResource(r.ResourceArn)
		return map[string]any{"Tags": tags}, err
	}),
	"DescribeTimeToLive": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) { return svc.DescribeTimeToLive(r.TableName) }),
	"UpdateTimeToLive": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.UpdateTimeToLive(r.TableName, r.TimeToLiveSpecification.AttributeName, r.TimeToLiveSpecification.Enabled)
	}),
	"DescribeContinuousBackups": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.DescribeContinuousBackups(r.TableName)
	}),
	"UpdateContinuousBackups": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.UpdateContinuousBackups(r.TableName, r.PointInTimeRecoverySpecification.PointInTimeRecoveryEnabled)
	}),
	"DescribeContributorInsights": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.DescribeContributorInsights(r.TableName, r.IndexName)
	}),
	"UpdateContributorInsights": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.UpdateContributorInsights(r.TableName, r.IndexName, r.ContributorInsightsAction)
	}),
	"DescribeKinesisStreamingDestination": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.DescribeKinesisStreamingDestination(r.TableName)
	}),
	"EnableKinesisStreamingDestination": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.EnableKinesisStreamingDestination(r.TableName, r.StreamArn)
	}),
	"DisableKinesisStreamingDestination": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.DisableKinesisStreamingDestination(r.TableName, r.StreamArn)
	}),
	"PutItem": op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.WriteInput) (any, error) {
		return optMap("Attributes")(svc.PutItem(r))
	}),
	"UpdateItem": op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.WriteInput) (any, error) {
		return optMap("Attributes")(svc.UpdateItem(r))
	}),
	"DeleteItem": op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.WriteInput) (any, error) {
		return optMap("Attributes")(svc.DeleteItem(r))
	}),
	"GetItem": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return optMap("Item")(svc.GetItem(r.TableName, r.Key, r.ProjectionExpression, r.ExpressionAttributeNames))
	}),
	"Scan":  op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.ReadInput) (any, error) { return page(svc.Scan(r)) }),
	"Query": op(func(svc *dynamodbsvc.Service, r *dynamodbsvc.ReadInput) (any, error) { return page(svc.Query(r)) }),
	"BatchWriteItem": op(func(svc *dynamodbsvc.Service, r *struct {
		RequestItems map[string][]dynamodbsvc.BatchWriteRequest `json:"RequestItems"`
	}) (any, error) {
		return map[string]any{"UnprocessedItems": map[string]any{}}, svc.BatchWriteItem(r.RequestItems)
	}),
	"BatchGetItem": op(func(svc *dynamodbsvc.Service, r *struct {
		RequestItems map[string]dynamodbsvc.KeysAndAttributes `json:"RequestItems"`
	}) (any, error) {
		out, err := svc.BatchGetItem(r.RequestItems)
		return map[string]any{"Responses": out, "UnprocessedKeys": map[string]any{}}, err
	}),
	"TransactWriteItems": op(func(svc *dynamodbsvc.Service, r *struct {
		TransactItems []dynamodbsvc.TransactWriteItem `json:"TransactItems"`
	}) (any, error) {
		return struct{}{}, svc.TransactWriteItems(r.TransactItems)
	}),
	"TransactGetItems": op(func(svc *dynamodbsvc.Service, r *struct {
		TransactItems []dynamodbsvc.TransactGetItem `json:"TransactItems"`
	}) (any, error) {
		items, err := svc.TransactGetItems(r.TransactItems)
		responses := make([]map[string]any, len(items))
		for i, item := range items {
			responses[i] = map[string]any{}
			if item != nil {
				responses[i]["Item"] = item
			}
		}
		return map[string]any{"Responses": responses}, err
	}),
}

var streamOps = map[string]operation{
	"ListStreams": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		streams, last, err := svc.ListStreams(r.TableName, r.Limit, r.ExclusiveStartStreamArn)
		return paged("Streams", streams, "LastEvaluatedStreamArn", last), err
	}),
	"DescribeStream": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		return svc.DescribeStream(r.StreamArn, r.Limit, r.ExclusiveStartShardId)
	}),
	"GetShardIterator": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		it, err := svc.GetShardIterator(r.StreamArn, r.ShardId, r.ShardIteratorType, r.SequenceNumber)
		return map[string]any{"ShardIterator": it}, err
	}),
	"GetRecords": op(func(svc *dynamodbsvc.Service, r *dynamoReq) (any, error) {
		records, next, err := svc.GetRecords(r.ShardIterator, r.Limit)
		return map[string]any{"Records": records, "NextShardIterator": next}, err
	}),
}

func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.Header.Get("X-Amz-Target"))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "ValidationException", "Failed to read request body")
		return
	}
	var fn operation
	if action, ok := strings.CutPrefix(target, dynamoPrefix); ok {
		fn = tableOps[action]
	} else if action, ok := strings.CutPrefix(target, dynamoStreamPrefix); ok {
		fn = streamOps[action]
	}
	if fn == nil {
		writeError(w, http.StatusBadRequest, "UnknownOperationException", "Operation not supported: "+target)
		return
	}
	out, err := fn(h.svc, body)
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, http.StatusOK, out)
}

func decodeCreateTable(body []byte) (*types.DynamoDBTable, error) {
	var table types.DynamoDBTable
	var extra struct {
		BillingMode               string                          `json:"BillingMode"`
		TableClass                string                          `json:"TableClass"`
		DeletionProtectionEnabled bool                            `json:"DeletionProtectionEnabled"`
		SSESpecification          *types.DynamoDBSSESpecification `json:"SSESpecification"`
	}
	if err := json.Unmarshal(body, &table); err != nil {
		return nil, serErr(err)
	}
	_ = json.Unmarshal(body, &extra)
	if extra.BillingMode != "" {
		table.BillingModeSummary = &types.DynamoDBBillingModeSummary{BillingMode: extra.BillingMode}
	}
	if extra.TableClass != "" {
		table.TableClassSummary = &types.DynamoDBTableClassSummary{TableClass: extra.TableClass}
	}
	table.DeletionProtectionEnabled, table.SSESpecification = extra.DeletionProtectionEnabled, extra.SSESpecification
	return &table, nil
}

func tableDescription(table *types.DynamoDBTable) any {
	return map[string]any{"TableDescription": tableOutput(table)}
}

func optMap(key string) func(map[string]any, error) (any, error) {
	return func(item map[string]any, err error) (any, error) {
		if item == nil {
			return struct{}{}, err
		}
		return map[string]any{key: item}, err
	}
}

func paged(key string, items any, lastKey, last string) map[string]any {
	resp := map[string]any{key: items}
	if last != "" {
		resp[lastKey] = last
	}
	return resp
}

func page(out *dynamodbsvc.ReadResult, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	resp := map[string]any{"Count": out.Count, "ScannedCount": out.ScannedCount}
	if out.Items != nil {
		resp["Items"] = out.Items
	}
	if out.LastEvaluatedKey != nil {
		resp["LastEvaluatedKey"] = out.LastEvaluatedKey
	}
	return resp, nil
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, status, map[string]any{"__type": code, "message": message})
}

func writeSvcError(w http.ResponseWriter, err error) {
	svcErr, ok := err.(*dynamodbsvc.ServiceError)
	if !ok {
		writeError(w, http.StatusInternalServerError, "InternalServerError", err.Error())
		return
	}
	body := map[string]any{"__type": svcErr.Code, "message": svcErr.Message}
	if svcErr.Item != nil {
		body["Item"] = svcErr.Item
	}
	if svcErr.CancellationReasons != nil {
		body["CancellationReasons"] = svcErr.CancellationReasons
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, svcErr.StatusCode(), body)
}

func tableOutput(table *types.DynamoDBTable) *types.DynamoDBTable {
	if table == nil {
		return nil
	}
	out := *table
	out.Tags = nil
	return &out
}
