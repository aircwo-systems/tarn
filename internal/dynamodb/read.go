package dynamodb

import (
	"hash/fnv"
	"math/big"
	"slices"
	"sort"
	"strings"

	"github.com/aircwo-systems/tarn/pkg/types"
)

const maxPageBytes = 1024 * 1024

type ReadInput struct {
	TableName                 string            `json:"TableName"`
	IndexName                 string            `json:"IndexName"`
	KeyConditionExpression    string            `json:"KeyConditionExpression"`
	FilterExpression          string            `json:"FilterExpression"`
	ProjectionExpression      string            `json:"ProjectionExpression"`
	ExpressionAttributeNames  map[string]string `json:"ExpressionAttributeNames"`
	ExpressionAttributeValues map[string]any    `json:"ExpressionAttributeValues"`
	Limit                     int               `json:"Limit"`
	ExclusiveStartKey         map[string]any    `json:"ExclusiveStartKey"`
	ScanIndexForward          *bool             `json:"ScanIndexForward"`
	Select                    string            `json:"Select"`
	Segment                   *int              `json:"Segment"`
	TotalSegments             int               `json:"TotalSegments"`
}

type ReadResult struct {
	Items            []map[string]any
	Count            int
	ScannedCount     int
	LastEvaluatedKey map[string]any
}

type itemView struct {
	item  map[string]any
	key   map[string]any
	order []cachedAttributeOrder
}

type cachedAttributeOrder struct {
	number  *big.Rat
	encoded string
}

func (s *Store) Scan(in *ReadInput) (*ReadResult, error) {
	if in.KeyConditionExpression != "" || in.ScanIndexForward != nil {
		return nil, validationError("KeyConditionExpression and ScanIndexForward are not valid for Scan")
	}
	if (in.Segment == nil) != (in.TotalSegments == 0) {
		return nil, validationError("The TotalSegments and Segment parameters must be supplied together")
	}
	if in.Segment != nil && (in.TotalSegments < 1 || in.TotalSegments > 1000000 || *in.Segment < 0 || *in.Segment >= in.TotalSegments) {
		return nil, validationError("Segment must be less than TotalSegments, which must be between 1 and 1000000")
	}
	return s.read(in, false)
}

func (s *Store) Query(in *ReadInput) (*ReadResult, error) {
	if in.KeyConditionExpression == "" {
		return nil, validationError("Either the KeyConditions or KeyConditionExpression parameter must be specified in the request.")
	}
	if in.Segment != nil || in.TotalSegments != 0 {
		return nil, validationError("Segment and TotalSegments are not valid for Query")
	}
	return s.read(in, true)
}

func (s *Store) read(in *ReadInput, query bool) (*ReadResult, error) {
	switch in.Select {
	case "", "ALL_ATTRIBUTES", "ALL_PROJECTED_ATTRIBUTES", "COUNT":
	case "SPECIFIC_ATTRIBUTES":
		if in.ProjectionExpression == "" {
			return nil, validationError("SPECIFIC_ATTRIBUTES requires a ProjectionExpression")
		}
	default:
		return nil, validationError("Unsupported Select value: %s", in.Select)
	}
	if in.Select != "" && in.Select != "SPECIFIC_ATTRIBUTES" && in.ProjectionExpression != "" {
		return nil, validationError("Cannot specify the ProjectionExpression with a Select value other than SPECIFIC_ATTRIBUTES")
	}
	if in.Limit < 0 {
		return nil, validationError("Limit must be greater than or equal to 1")
	}
	values, err := canonicalizeItem(in.ExpressionAttributeValues)
	if err != nil {
		return nil, err
	}

	var (
		tableKeys  []types.DynamoDBKeySchemaElement
		indexKeys  []types.DynamoDBKeySchemaElement
		projection *types.DynamoDBProjection
		views      []itemView
	)
	reverse := in.ScanIndexForward != nil && !*in.ScanIndexForward
	err = s.readTable(in.TableName, func(state *tableState) error {
		tableKeys = slices.Clone(state.Table.KeySchema)
		var err error
		if indexKeys, projection, err = lookupIndex(state.Table, in.IndexName); err != nil {
			return err
		}
		views = collectSortedItems(state, indexKeys, reverse)
		return nil
	})
	if err != nil {
		return nil, err
	}
	projectedKeys := unionKeySchema(tableKeys, indexKeys)
	start, err := findExclusiveStart(views, projectedKeys, in.ExclusiveStartKey, reverse)
	if err != nil {
		return nil, err
	}

	out := &ReadResult{}
	if in.Select != "COUNT" {
		out.Items = make([]map[string]any, 0)
	}
	limit := in.Limit
	if limit == 0 {
		limit = len(views) + 1
	}
	bytes := 0
	for i := start; i < len(views); i++ {
		view := views[i]
		if in.Segment != nil && segmentOf(view.key, tableKeys, in.TotalSegments) != *in.Segment {
			continue
		}
		if query {
			if ok, err := evaluateConditionExpression(in.KeyConditionExpression, view.item, in.ExpressionAttributeNames, values); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		out.ScannedCount++
		bytes += itemSize(view.item)
		ok, err := evaluateConditionExpression(in.FilterExpression, view.item, in.ExpressionAttributeNames, values)
		if err != nil {
			return nil, err
		}
		if ok {
			out.Count++
			if out.Items != nil {
				item := view.item
				if projection != nil {
					item = applyIndexProjection(item, *projection, projectedKeys)
				}
				if in.ProjectionExpression != "" {
					if item, err = applyProjectionExpression(item, in.ProjectionExpression, in.ExpressionAttributeNames); err != nil {
						return nil, err
					}
				}
				out.Items = append(out.Items, item)
			}
		}
		if (out.ScannedCount >= limit || bytes >= maxPageBytes) && i+1 < len(views) {
			out.LastEvaluatedKey = cloneItem(view.key)
			break
		}
	}
	return out, nil
}

func segmentOf(key map[string]any, schema []types.DynamoDBKeySchemaElement, total int) int {
	id, _ := serializeKey(key, schema)
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return int(h.Sum32() % uint32(total))
}

func lookupIndex(table *types.DynamoDBTable, name string) ([]types.DynamoDBKeySchemaElement, *types.DynamoDBProjection, error) {
	if table == nil {
		return nil, nil, notFoundError("Requested resource not found")
	}
	if name == "" {
		return table.KeySchema, nil, nil
	}
	for _, idx := range allIndexes(table) {
		if idx.name == name {
			proj := idx.proj
			return idx.schema, &proj, nil
		}
	}
	return nil, nil, validationError("The table does not have the specified index: %s", name)
}

func unionKeySchema(primary, secondary []types.DynamoDBKeySchemaElement) []types.DynamoDBKeySchemaElement {
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	out := make([]types.DynamoDBKeySchemaElement, 0, len(primary)+len(secondary))
	for _, list := range [][]types.DynamoDBKeySchemaElement{secondary, primary} {
		for _, item := range list {
			if _, ok := seen[item.AttributeName]; !ok {
				seen[item.AttributeName] = struct{}{}
				out = append(out, item)
			}
		}
	}
	return out
}

func collectSortedItems(state *tableState, indexKeys []types.DynamoDBKeySchemaElement, reverse bool) []itemView {
	schema := unionKeySchema(state.Table.KeySchema, indexKeys)
	views := make([]itemView, 0, len(state.Items))
	for _, stored := range state.Items {
		if key, err := buildKeyMap(stored.Item, schema); err == nil {
			views = append(views, itemView{item: cloneItem(stored.Item), key: key, order: keyOrder(key, schema)})
		}
	}
	slices.SortFunc(views, func(a, b itemView) int {
		c := compareKeyOrder(a.order, b.order)
		if reverse {
			return -c
		}
		return c
	})
	return views
}

func keyOrder(key map[string]any, schema []types.DynamoDBKeySchemaElement) []cachedAttributeOrder {
	order := make([]cachedAttributeOrder, len(schema))
	for i, part := range schema {
		val := key[part.AttributeName]
		num, _ := asNumber(val)
		_, raw := scalarOrder(val)
		order[i] = cachedAttributeOrder{number: num, encoded: raw}
	}
	return order
}

func compareKeyOrder(a, b []cachedAttributeOrder) int {
	for i := range a {
		var c int
		if a[i].number != nil && b[i].number != nil {
			c = a[i].number.Cmp(b[i].number)
		} else {
			c = strings.Compare(a[i].encoded, b[i].encoded)
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

func findExclusiveStart(views []itemView, schema []types.DynamoDBKeySchemaElement, startKey map[string]any, reverse bool) (int, error) {
	if len(startKey) == 0 {
		return 0, nil
	}
	canonical, err := canonicalizeItem(startKey)
	if err != nil {
		return 0, err
	}
	for _, part := range schema {
		if _, ok := canonical[part.AttributeName]; !ok {
			return 0, validationError("The provided starting key is invalid: The provided key element does not match the schema")
		}
	}
	start := keyOrder(canonical, schema)
	return sort.Search(len(views), func(i int) bool {
		c := compareKeyOrder(views[i].order, start)
		return (reverse && c < 0) || (!reverse && c > 0)
	}), nil
}

func applyIndexProjection(item map[string]any, proj types.DynamoDBProjection, keySchema []types.DynamoDBKeySchemaElement) map[string]any {
	kind := strings.ToUpper(strings.TrimSpace(proj.ProjectionType))
	if item == nil || (kind != "KEYS_ONLY" && kind != "INCLUDE") {
		return item
	}
	allowed := make(map[string]struct{}, len(keySchema)+len(proj.NonKeyAttributes))
	for _, k := range keySchema {
		allowed[k.AttributeName] = struct{}{}
	}
	if kind == "INCLUDE" {
		for _, name := range proj.NonKeyAttributes {
			allowed[name] = struct{}{}
		}
	}
	out := make(map[string]any, len(allowed))
	for k, v := range item {
		if _, ok := allowed[k]; ok {
			out[k] = cloneAny(v)
		}
	}
	return out
}
