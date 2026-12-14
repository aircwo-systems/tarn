package dynamodb

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type UpdateTableInput struct {
	TableName                   string                               `json:"TableName"`
	AttributeDefinitions        []types.DynamoDBAttributeDefinition  `json:"AttributeDefinitions"`
	BillingMode                 string                               `json:"BillingMode"`
	ProvisionedThroughput       *types.DynamoDBProvisionedThroughput `json:"ProvisionedThroughput"`
	StreamSpecification         *types.DynamoDBStreamSpecification   `json:"StreamSpecification"`
	DeletionProtectionEnabled   *bool                                `json:"DeletionProtectionEnabled"`
	SSESpecification            *types.DynamoDBSSESpecification      `json:"SSESpecification"`
	TableClass                  string                               `json:"TableClass"`
	GlobalSecondaryIndexUpdates []GlobalSecondaryIndexUpdate         `json:"GlobalSecondaryIndexUpdates"`
}

type GlobalSecondaryIndexUpdate struct {
	Create *types.DynamoDBGlobalSecondaryIndex `json:"Create"`
	Update *struct {
		IndexName             string                               `json:"IndexName"`
		ProvisionedThroughput *types.DynamoDBProvisionedThroughput `json:"ProvisionedThroughput"`
	} `json:"Update"`
	Delete *struct {
		IndexName string `json:"IndexName"`
	} `json:"Delete"`
}

type indexInfo struct {
	name   string
	schema []types.DynamoDBKeySchemaElement
	proj   types.DynamoDBProjection
	local  bool
}

func allIndexes(t *types.DynamoDBTable) []indexInfo {
	out := make([]indexInfo, 0, len(t.LocalSecondaryIndexes)+len(t.GlobalSecondaryIndexes))
	for _, idx := range t.LocalSecondaryIndexes {
		out = append(out, indexInfo{idx.IndexName, idx.KeySchema, idx.Projection, true})
	}
	for _, idx := range t.GlobalSecondaryIndexes {
		out = append(out, indexInfo{idx.IndexName, idx.KeySchema, idx.Projection, false})
	}
	return out
}

func (s *Store) CreateTable(input *types.DynamoDBTable) (*types.DynamoDBTable, error) {
	if input == nil {
		return nil, validationError("Table definition is required")
	}
	if strings.TrimSpace(input.TableName) == "" {
		return nil, validationError("TableName is required")
	}
	if len(input.KeySchema) == 0 {
		return nil, validationError("KeySchema is required")
	}
	if err := validateTableDefinition(input); err != nil {
		return nil, err
	}
	sse, err := sseDescription(s.cfg, input.SSESpecification)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	table := cloneJSON(input)
	table.SSEDescription, table.SSESpecification = sse, nil
	table.TableArn = tableARN(s.cfg, table.TableName)
	table.TableId = fmt.Sprintf("%s-%d", table.TableName, now.UnixNano())
	table.TableStatus = types.DynamoDBTableStatusActive
	table.CreationDateTime = nowEpoch(now)
	table.ItemCount, table.TableSizeBytes = 0, 0
	if table.BillingModeSummary == nil || table.BillingModeSummary.BillingMode == "" {
		table.BillingModeSummary = &types.DynamoDBBillingModeSummary{BillingMode: "PAY_PER_REQUEST"}
	}
	if table.ProvisionedThroughput == nil {
		table.ProvisionedThroughput = &types.DynamoDBProvisionedThroughput{}
	}
	normalizeTableCompatibility(table)
	prepareIndexes(table)

	state := &tableState{Table: table, Items: make(map[string]itemState)}
	if table.StreamSpecification != nil && table.StreamSpecification.StreamEnabled {
		applyTableStreamUpdateLocked(s.cfg, state, table.StreamSpecification, now)
	}

	var created *types.DynamoDBTable
	err = s.mutate(func() error {
		if _, exists := s.tables[table.TableName]; exists {
			return resourceInUseError("Table already exists: %s", table.TableName)
		}
		s.tables[table.TableName] = state
		created = describeLocked(state)
		return nil
	})
	return created, err
}

func (s *Store) DescribeTable(name string) (*types.DynamoDBTable, error) {
	return readTableVal(s, name, describeLocked)
}

func (s *Store) ListTables(limit int, exclusiveStart string) ([]string, string, error) {
	s.mu.RLock()
	names := slices.Sorted(maps.Keys(s.tables))
	s.mu.RUnlock()
	out, last := paginate(names, limit, exclusiveStart, func(n string) string { return n })
	return out, last, nil
}

func (s *Store) DeleteTable(name string) (*types.DynamoDBTable, error) {
	var deleted *types.DynamoDBTable
	err := s.mutateTable(name, "TableName", func(state *tableState) error {
		if state.Table.DeletionProtectionEnabled {
			return validationError("Resource cannot be deleted as it is currently protected against deletion. Disable deletion protection first.")
		}
		deleted = describeLocked(state)
		deleted.TableStatus = types.DynamoDBTableStatusDeleting
		if state.Stream != nil {
			s.signalStreamLocked(state.Stream.ARN)
		}
		delete(s.tables, state.Table.TableName)
		return nil
	})
	return deleted, err
}

func (s *Store) UpdateTable(in *UpdateTableInput) (*types.DynamoDBTable, error) {
	var updated *types.DynamoDBTable
	err := s.mutateTable(in.TableName, "TableName", func(state *tableState) error {
		next := cloneJSON(state.Table)
		if len(in.GlobalSecondaryIndexUpdates) > 0 {
			defined := attributeTypeMap(next.AttributeDefinitions)
			for _, def := range in.AttributeDefinitions {
				if _, ok := defined[def.AttributeName]; !ok {
					next.AttributeDefinitions = append(next.AttributeDefinitions, def)
				}
			}
			for _, u := range in.GlobalSecondaryIndexUpdates {
				switch {
				case u.Create != nil:
					next.GlobalSecondaryIndexes = append(next.GlobalSecondaryIndexes, *u.Create)
				case u.Delete != nil:
					i := slices.IndexFunc(next.GlobalSecondaryIndexes, func(g types.DynamoDBGlobalSecondaryIndex) bool { return g.IndexName == u.Delete.IndexName })
					if i < 0 {
						return notFoundError("Requested resource not found: Index: %s", u.Delete.IndexName)
					}
					next.GlobalSecondaryIndexes = slices.Delete(next.GlobalSecondaryIndexes, i, i+1)
				case u.Update != nil:
					idx := findGSI(next, u.Update.IndexName)
					if idx == nil {
						return notFoundError("Requested resource not found: Index: %s", u.Update.IndexName)
					}
					idx.ProvisionedThroughput = u.Update.ProvisionedThroughput
				}
			}
			next.AttributeDefinitions = usedAttributeDefinitions(next)
			if err := validateTableDefinition(next); err != nil {
				return err
			}
			prepareIndexes(next)
		}
		if in.BillingMode != "" {
			next.BillingModeSummary = &types.DynamoDBBillingModeSummary{BillingMode: in.BillingMode}
		}
		if in.ProvisionedThroughput != nil {
			next.ProvisionedThroughput = in.ProvisionedThroughput
		}
		if in.DeletionProtectionEnabled != nil {
			next.DeletionProtectionEnabled = *in.DeletionProtectionEnabled
		}
		if in.TableClass != "" {
			next.TableClassSummary = &types.DynamoDBTableClassSummary{TableClass: in.TableClass}
		}
		if in.SSESpecification != nil {
			sse, err := sseDescription(s.cfg, in.SSESpecification)
			if err != nil {
				return err
			}
			next.SSEDescription = sse
		}
		state.Table = next
		if in.StreamSpecification != nil {
			prevARN := ""
			if state.Stream != nil {
				prevARN = state.Stream.ARN
			}
			applyTableStreamUpdateLocked(s.cfg, state, in.StreamSpecification, time.Now().UTC())
			if prevARN != "" && (state.Stream == nil || state.Stream.ARN != prevARN) {
				s.signalStreamLocked(prevARN)
			}
		}
		updated = describeLocked(state)
		return nil
	})
	return updated, err
}

func (s *Store) TagResource(resource string, tags []types.DynamoDBTag) error {
	return s.mutateTable(resource, "ResourceArn", func(state *tableState) error {
		state.Table.Tags = updateTags(state.Table.Tags, tags, nil)
		return nil
	})
}

func (s *Store) UntagResource(resource string, tagKeys []string) error {
	return s.mutateTable(resource, "ResourceArn", func(state *tableState) error {
		state.Table.Tags = updateTags(state.Table.Tags, nil, tagKeys)
		return nil
	})
}

func (s *Store) ListTagsOfResource(resource string) ([]types.DynamoDBTag, error) {
	return readTableVal(s, resource, func(state *tableState) []types.DynamoDBTag {
		if len(state.Table.Tags) == 0 {
			return nil
		}
		return slices.Clone(state.Table.Tags)
	})
}

func (s *Store) DescribeTimeToLive(name string) (map[string]any, error) {
	return readTableVal(s, name, func(state *tableState) map[string]any {
		desc := map[string]any{"TimeToLiveStatus": "DISABLED"}
		if state.TTL != nil {
			desc["TimeToLiveStatus"] = state.TTL.Status
			if strings.TrimSpace(state.TTL.AttributeName) != "" {
				desc["AttributeName"] = state.TTL.AttributeName
			}
		}
		return map[string]any{"TimeToLiveDescription": desc}
	})
}

func (s *Store) UpdateTimeToLive(name, attributeName string, enabled bool) (map[string]any, error) {
	if enabled && strings.TrimSpace(attributeName) == "" {
		return nil, validationError("AttributeName is required when enabling TTL")
	}
	var out map[string]any
	err := s.mutateTable(name, "TableName", func(state *tableState) error {
		state.TTL = &ttlState{Status: "DISABLED"}
		spec := map[string]any{"Enabled": enabled}
		if enabled {
			state.TTL = &ttlState{AttributeName: strings.TrimSpace(attributeName), Status: "ENABLED"}
			spec["AttributeName"] = state.TTL.AttributeName
		}
		out = map[string]any{"TimeToLiveSpecification": spec}
		return nil
	})
	return out, err
}

func (s *Store) DescribeContinuousBackups(name string) (map[string]any, error) {
	return readTableVal(s, name, continuousBackupsDescription)
}

func (s *Store) UpdateContinuousBackups(name string, enabled bool) (map[string]any, error) {
	var out map[string]any
	err := s.mutateTable(name, "TableName", func(state *tableState) error {
		state.ContinuousBackups = &continuousBackupsState{PointInTimeRecoveryEnabled: enabled, LastUpdated: nowEpoch(time.Now().UTC())}
		out = continuousBackupsDescription(state)
		return nil
	})
	return out, err
}

func (s *Store) DescribeContributorInsights(name, indexName string) (map[string]any, error) {
	return readTableVal(s, name, func(state *tableState) map[string]any { return contributorInsightsDescription(state, indexName) })
}

func (s *Store) UpdateContributorInsights(name, indexName, action string) (map[string]any, error) {
	action = strings.ToUpper(strings.TrimSpace(action))
	if action == "" {
		return nil, validationError("ContributorInsightsAction is required")
	}
	if action != "ENABLE" && action != "DISABLE" {
		return nil, validationError("Invalid ContributorInsightsAction: %s", action)
	}
	var out map[string]any
	err := s.mutateTable(name, "TableName", func(state *tableState) error {
		if state.ContributorInsights == nil {
			state.ContributorInsights = make(map[string]*contributorInsightState)
		}
		status := "DISABLED"
		if action == "ENABLE" {
			status = "ENABLED"
		}
		state.ContributorInsights[strings.TrimSpace(indexName)] = &contributorInsightState{Status: status, LastUpdated: nowEpoch(time.Now().UTC())}
		out = contributorInsightsDescription(state, indexName)
		return nil
	})
	return out, err
}

func (s *Store) DescribeKinesisStreamingDestination(name string) (map[string]any, error) {
	return readTableVal(s, name, func(state *tableState) map[string]any {
		dests := make([]map[string]any, 0, len(state.KinesisDestinations))
		for _, d := range state.KinesisDestinations {
			if d != nil && strings.TrimSpace(d.StreamArn) != "" {
				dests = append(dests, map[string]any{"StreamArn": d.StreamArn, "DestinationStatus": d.DestinationStatus})
			}
		}
		return map[string]any{"KinesisDataStreamDestinations": dests}
	})
}

func (s *Store) EnableKinesisStreamingDestination(name, streamArn string) (map[string]any, error) {
	return s.setKinesisDestination(name, streamArn, true)
}

func (s *Store) DisableKinesisStreamingDestination(name, streamArn string) (map[string]any, error) {
	return s.setKinesisDestination(name, streamArn, false)
}

func (s *Store) setKinesisDestination(name, streamArn string, enable bool) (map[string]any, error) {
	arn := strings.TrimSpace(streamArn)
	if arn == "" {
		return nil, validationError("StreamArn is required")
	}
	var out map[string]any
	err := s.mutateTable(name, "TableName", func(state *tableState) error {
		filtered := make([]*kinesisStreamingDestinationState, 0, len(state.KinesisDestinations)+1)
		for _, d := range state.KinesisDestinations {
			if d != nil && strings.TrimSpace(d.StreamArn) != "" && strings.TrimSpace(d.StreamArn) != arn {
				filtered = append(filtered, &kinesisStreamingDestinationState{StreamArn: d.StreamArn, DestinationStatus: d.DestinationStatus})
			}
		}
		status := "DISABLED"
		if enable {
			status = "ACTIVE"
			filtered = append(filtered, &kinesisStreamingDestinationState{StreamArn: arn, DestinationStatus: status})
		}
		state.KinesisDestinations = filtered
		out = map[string]any{
			"TableName": state.Table.TableName, "StreamArn": arn, "DestinationStatus": status,
			"KinesisDataStreamDestination": map[string]any{"StreamArn": arn, "DestinationStatus": status},
		}
		return nil
	})
	return out, err
}

func validateTableDefinition(table *types.DynamoDBTable) error {
	attrTypes := attributeTypeMap(table.AttributeDefinitions)
	if err := validateKeySchema(table.KeySchema, attrTypes); err != nil {
		return err
	}
	if len(table.LocalSecondaryIndexes) > 5 {
		return validationError("One or more parameter values were invalid: Number of LocalSecondaryIndexes exceeds per-table limit of 5")
	}
	if len(table.GlobalSecondaryIndexes) > 20 {
		return validationError("One or more parameter values were invalid: GlobalSecondaryIndex count exceeds the per-table limit of 20")
	}
	names, used := make(map[string]struct{}), make(map[string]struct{})
	for _, p := range table.KeySchema {
		used[p.AttributeName] = struct{}{}
	}
	for _, idx := range allIndexes(table) {
		if _, dup := names[idx.name]; dup || idx.name == "" {
			return validationError("One or more parameter values were invalid: Duplicate index name: %s", idx.name)
		}
		names[idx.name] = struct{}{}
		if err := validateKeySchema(idx.schema, attrTypes); err != nil {
			return err
		}
		if (idx.proj.ProjectionType == "INCLUDE") != (len(idx.proj.NonKeyAttributes) > 0) {
			return validationError("One or more parameter values were invalid: NonKeyAttributes must be specified only with ProjectionType INCLUDE")
		}
		if idx.local && (len(table.KeySchema) != 2 || len(idx.schema) != 2 || hashKey(idx.schema) != hashKey(table.KeySchema)) {
			return validationError("One or more parameter values were invalid: Table KeySchema and LocalSecondaryIndex KeySchema must have the same hash key and both must have a range key")
		}
		for _, p := range idx.schema {
			used[p.AttributeName] = struct{}{}
		}
	}
	if len(used) != len(attrTypes) {
		return validationError("One or more parameter values were invalid: Number of attributes in KeySchema does not exactly match number of attributes defined in AttributeDefinitions")
	}
	return nil
}

func validateKeySchema(schema []types.DynamoDBKeySchemaElement, attrTypes map[string]string) error {
	if len(schema) == 0 || len(schema) > 2 {
		return validationError("KeySchema has invalid length")
	}
	hashCount, rangeCount := 0, 0
	for _, p := range schema {
		if _, ok := attrTypes[p.AttributeName]; !ok {
			return validationError("One or more parameter values were invalid: Some index key attributes are not defined in AttributeDefinitions. Keys: [%s], AttributeDefinitions: %v", p.AttributeName, slices.Sorted(maps.Keys(attrTypes)))
		}
		switch p.KeyType {
		case "HASH":
			hashCount++
		case "RANGE":
			rangeCount++
		default:
			return validationError("Invalid KeyType: %s", p.KeyType)
		}
	}
	if hashCount != 1 || rangeCount > 1 {
		return validationError("KeySchema is invalid")
	}
	return nil
}

func hashKey(schema []types.DynamoDBKeySchemaElement) string {
	for _, p := range schema {
		if p.KeyType == "HASH" {
			return p.AttributeName
		}
	}
	return ""
}

func attributeTypeMap(defs []types.DynamoDBAttributeDefinition) map[string]string {
	out := make(map[string]string, len(defs))
	for _, d := range defs {
		out[d.AttributeName] = d.AttributeType
	}
	return out
}

func prepareIndexes(table *types.DynamoDBTable) {
	for i := range table.GlobalSecondaryIndexes {
		idx := &table.GlobalSecondaryIndexes[i]
		idx.IndexArn, idx.IndexStatus = table.TableArn+"/index/"+idx.IndexName, "ACTIVE"
		idx.WarmThroughput = &types.DynamoDBWarmThroughput{ReadUnitsPerSecond: 1, WriteUnitsPerSecond: 1, Status: "ACTIVE"}
		if idx.ProvisionedThroughput == nil {
			idx.ProvisionedThroughput = &types.DynamoDBProvisionedThroughput{}
		}
	}
	for i := range table.LocalSecondaryIndexes {
		table.LocalSecondaryIndexes[i].IndexArn = table.TableArn + "/index/" + table.LocalSecondaryIndexes[i].IndexName
	}
}

func describeLocked(state *tableState) *types.DynamoDBTable {
	out := cloneJSON(state.Table)
	normalizeTableCompatibility(out)
	out.ItemCount, out.TableSizeBytes = int64(len(state.Items)), 0
	for i := range out.GlobalSecondaryIndexes {
		out.GlobalSecondaryIndexes[i].ItemCount, out.GlobalSecondaryIndexes[i].IndexSizeBytes = 0, 0
	}
	for i := range out.LocalSecondaryIndexes {
		out.LocalSecondaryIndexes[i].ItemCount, out.LocalSecondaryIndexes[i].IndexSizeBytes = 0, 0
	}
	for _, stored := range state.Items {
		size := int64(itemSize(stored.Item))
		out.TableSizeBytes += size
		for i := range out.GlobalSecondaryIndexes {
			if _, err := buildKeyMap(stored.Item, out.GlobalSecondaryIndexes[i].KeySchema); err == nil {
				out.GlobalSecondaryIndexes[i].ItemCount++
				out.GlobalSecondaryIndexes[i].IndexSizeBytes += size
			}
		}
		for i := range out.LocalSecondaryIndexes {
			if _, err := buildKeyMap(stored.Item, out.LocalSecondaryIndexes[i].KeySchema); err == nil {
				out.LocalSecondaryIndexes[i].ItemCount++
				out.LocalSecondaryIndexes[i].IndexSizeBytes += size
			}
		}
	}
	return out
}

func findGSI(table *types.DynamoDBTable, name string) *types.DynamoDBGlobalSecondaryIndex {
	if i := slices.IndexFunc(table.GlobalSecondaryIndexes, func(g types.DynamoDBGlobalSecondaryIndex) bool { return g.IndexName == name }); i >= 0 {
		return &table.GlobalSecondaryIndexes[i]
	}
	return nil
}

func usedAttributeDefinitions(table *types.DynamoDBTable) []types.DynamoDBAttributeDefinition {
	used := make(map[string]struct{})
	for _, p := range table.KeySchema {
		used[p.AttributeName] = struct{}{}
	}
	for _, idx := range allIndexes(table) {
		for _, p := range idx.schema {
			used[p.AttributeName] = struct{}{}
		}
	}
	return slices.DeleteFunc(slices.Clone(table.AttributeDefinitions), func(d types.DynamoDBAttributeDefinition) bool {
		_, ok := used[d.AttributeName]
		return !ok
	})
}

func normalizeTableCompatibility(table *types.DynamoDBTable) {
	if table == nil {
		return
	}
	if table.TableClassSummary == nil {
		table.TableClassSummary = &types.DynamoDBTableClassSummary{TableClass: "STANDARD"}
	}
	if table.WarmThroughput == nil {
		table.WarmThroughput = &types.DynamoDBWarmThroughput{ReadUnitsPerSecond: 1, WriteUnitsPerSecond: 1, Status: "ACTIVE"}
	}
}

func sseDescription(cfg *config.Config, spec *types.DynamoDBSSESpecification) (*types.DynamoDBSSEDescription, error) {
	if spec == nil || spec.Enabled == nil || !*spec.Enabled {
		if spec != nil && spec.KMSMasterKeyId != "" {
			return nil, validationError("One or more parameter values were invalid: KMSMasterKeyId can only be specified when SSE is enabled")
		}
		return nil, nil
	}
	if spec.SSEType != "" && spec.SSEType != "KMS" {
		return nil, validationError("One or more parameter values were invalid: Unsupported SSEType %s, only KMS is supported", spec.SSEType)
	}
	return &types.DynamoDBSSEDescription{Status: "ENABLED", SSEType: "KMS", KMSMasterKeyArn: kmsKeyARN(cfg, spec.KMSMasterKeyId)}, nil
}

func kmsKeyARN(cfg *config.Config, keyID string) string {
	keyID = strings.TrimSpace(keyID)
	switch {
	case strings.HasPrefix(keyID, "arn:"):
		return keyID
	case keyID == "":
		keyID = "alias/aws/dynamodb"
	case !strings.HasPrefix(keyID, "alias/"):
		keyID = "key/" + keyID
	}
	return fmt.Sprintf("arn:aws:kms:%s:%s:%s", cfg.Region, cfg.AccountID, keyID)
}

func updateTags(existing, add []types.DynamoDBTag, remove []string) []types.DynamoDBTag {
	m := make(map[string]string, len(existing)+len(add))
	for _, list := range [][]types.DynamoDBTag{existing, add} {
		for _, t := range list {
			if strings.TrimSpace(t.Key) != "" {
				m[t.Key] = t.Value
			}
		}
	}
	for _, k := range remove {
		delete(m, k)
	}
	if len(m) == 0 {
		return nil
	}
	out := make([]types.DynamoDBTag, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, types.DynamoDBTag{Key: k, Value: m[k]})
	}
	return out
}

func continuousBackupsDescription(state *tableState) map[string]any {
	status, lastUpdated := "DISABLED", 0.0
	if state != nil && state.ContinuousBackups != nil {
		lastUpdated = state.ContinuousBackups.LastUpdated
		if state.ContinuousBackups.PointInTimeRecoveryEnabled {
			status = "ENABLED"
		}
	}
	pitr := map[string]any{"PointInTimeRecoveryStatus": status}
	if lastUpdated > 0 {
		pitr["LatestRestorableDateTime"], pitr["EarliestRestorableDateTime"] = lastUpdated, lastUpdated
	}
	return map[string]any{"ContinuousBackupsDescription": map[string]any{
		"ContinuousBackupsStatus": status, "PointInTimeRecoveryDescription": pitr,
	}}
}

func contributorInsightsDescription(state *tableState, indexName string) map[string]any {
	key := strings.TrimSpace(indexName)
	desc := map[string]any{"ContributorInsightsStatus": "DISABLED"}
	if state != nil && state.Table != nil {
		desc["TableName"] = state.Table.TableName
	}
	if key != "" {
		desc["IndexName"] = key
	}
	if state != nil && state.ContributorInsights != nil {
		if ins := state.ContributorInsights[key]; ins != nil {
			desc["ContributorInsightsStatus"] = ins.Status
			if ins.LastUpdated > 0 {
				desc["LastUpdateDateTime"] = ins.LastUpdated
			}
		}
	}
	return desc
}
