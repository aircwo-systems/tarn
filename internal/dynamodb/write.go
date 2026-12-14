package dynamodb

import (
	"slices"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/pkg/types"
)

type pendingWrite struct {
	state         *tableState
	keyID         string
	key, old, new map[string]any
}

type WriteInput struct {
	TableName                           string            `json:"TableName"`
	Item                                map[string]any    `json:"Item"`
	Key                                 map[string]any    `json:"Key"`
	UpdateExpression                    string            `json:"UpdateExpression"`
	ConditionExpression                 string            `json:"ConditionExpression"`
	ExpressionAttributeNames            map[string]string `json:"ExpressionAttributeNames"`
	ExpressionAttributeValues           map[string]any    `json:"ExpressionAttributeValues"`
	ReturnValues                        string            `json:"ReturnValues"`
	ReturnValuesOnConditionCheckFailure string            `json:"ReturnValuesOnConditionCheckFailure"`
}

type writeKind int

const (
	writePut writeKind = iota
	writeUpdate
	writeDelete
	writeCheck
)

func (s *Store) planLocked(kind writeKind, in *WriteInput) (*pendingWrite, error) {
	_, state, err := s.getTableLocked(in.TableName)
	if err != nil {
		return nil, err
	}
	values, err := canonicalizeItem(in.ExpressionAttributeValues)
	if err != nil {
		return nil, err
	}
	w := &pendingWrite{state: state}
	if kind == writePut {
		if w.new, err = canonicalizeItem(in.Item); err != nil {
			return nil, err
		}
		if err := validateItem(state.Table, w.new); err != nil {
			return nil, err
		}
		if w.key, err = buildKeyMap(w.new, state.Table.KeySchema); err != nil {
			return nil, err
		}
	} else if w.key, err = canonicalKey(state.Table, in.Key); err != nil {
		return nil, err
	}
	if w.keyID, err = serializeKey(w.key, state.Table.KeySchema); err != nil {
		return nil, err
	}
	w.old = state.Items[w.keyID].Item

	if ok, err := evaluateConditionExpression(in.ConditionExpression, w.old, in.ExpressionAttributeNames, values); err != nil {
		return nil, err
	} else if !ok {
		failed := conditionalCheckFailed("The conditional request failed")
		if strings.EqualFold(in.ReturnValuesOnConditionCheckFailure, "ALL_OLD") {
			failed.Item = cloneItem(w.old)
		}
		return nil, failed
	}

	if kind == writeUpdate {
		if w.new = cloneItem(w.old); w.new == nil {
			w.new = cloneItem(w.key)
		}
		if err := applyUpdateExpression(w.new, in.UpdateExpression, in.ExpressionAttributeNames, values); err != nil {
			return nil, err
		}
		for name := range w.key {
			if !attributeValueEqual(w.new[name], w.key[name]) {
				return nil, validationError("One or more parameter values were invalid: Cannot update attribute %s. This attribute is part of the key", name)
			}
		}
		if w.new, err = canonicalizeItem(w.new); err != nil {
			return nil, err
		}
		if err := validateItem(state.Table, w.new); err != nil {
			return nil, err
		}
	} else if kind != writePut {
		w.new = nil
	}
	return w, nil
}

func (s *Store) commitLocked(w *pendingWrite, now time.Time, identity *types.StreamUserIdentity) {
	state := w.state
	s.pruneStreamLocked(state, now)
	switch {
	case w.new == nil && w.old == nil:
		return
	case w.new == nil:
		delete(state.Items, w.keyID)
		s.appendStreamRecordLocked(state, "REMOVE", w.key, w.old, nil, now, identity)
	default:
		state.Items[w.keyID] = itemState{Item: w.new}
		if w.old == nil {
			s.appendStreamRecordLocked(state, "INSERT", w.key, nil, w.new, now, identity)
		} else if !attributeValueEqual(map[string]any{"M": w.old}, map[string]any{"M": w.new}) {
			s.appendStreamRecordLocked(state, "MODIFY", w.key, w.old, w.new, now, identity)
		}
	}
	state.Table.ItemCount = int64(len(state.Items))
}

func (s *Store) writeOne(kind writeKind, in *WriteInput, allowed ...string) (map[string]any, error) {
	if in.ReturnValues != "" && !slices.Contains(allowed, in.ReturnValues) {
		return nil, validationError("ReturnValues can only be %s", strings.Join(allowed, ", "))
	}
	var w *pendingWrite
	if err := s.mutate(func() error {
		var err error
		if w, err = s.planLocked(kind, in); err == nil {
			s.commitLocked(w, time.Now().UTC(), nil)
		}
		return err
	}); err != nil {
		return nil, err
	}
	switch in.ReturnValues {
	case "ALL_OLD":
		return cloneItem(w.old), nil
	case "ALL_NEW":
		return cloneItem(w.new), nil
	case "UPDATED_NEW":
		return diffItemAttributes(w.old, w.new), nil
	case "UPDATED_OLD":
		return diffItemAttributes(w.new, w.old), nil
	}
	return nil, nil
}

func (s *Store) PutItem(in *WriteInput) (map[string]any, error) {
	return s.writeOne(writePut, in, "NONE", "ALL_OLD")
}
func (s *Store) UpdateItem(in *WriteInput) (map[string]any, error) {
	return s.writeOne(writeUpdate, in, "NONE", "ALL_OLD", "ALL_NEW", "UPDATED_OLD", "UPDATED_NEW")
}
func (s *Store) DeleteItem(in *WriteInput) (map[string]any, error) {
	return s.writeOne(writeDelete, in, "NONE", "ALL_OLD")
}

func (s *Store) GetItem(tableName string, key map[string]any, projection string, names map[string]string) (map[string]any, error) {
	var out map[string]any
	err := s.readTable(tableName, func(state *tableState) error {
		var err error
		out, _, err = getItemProjectedLocked(state, key, projection, names)
		return err
	})
	return out, err
}

func getItemProjectedLocked(state *tableState, key map[string]any, proj string, names map[string]string) (map[string]any, string, error) {
	canonical, err := canonicalKey(state.Table, key)
	if err != nil {
		return nil, "", err
	}
	keyID, err := serializeKey(canonical, state.Table.KeySchema)
	if err != nil {
		return nil, "", err
	}
	item := cloneItem(state.Items[keyID].Item)
	if item != nil && proj != "" {
		if item, err = applyProjectionExpression(item, proj, names); err != nil {
			return nil, "", err
		}
	}
	return item, keyID, nil
}

type BatchWriteRequest struct {
	PutRequest *struct {
		Item map[string]any `json:"Item"`
	} `json:"PutRequest,omitempty"`
	DeleteRequest *struct {
		Key map[string]any `json:"Key"`
	} `json:"DeleteRequest,omitempty"`
}

func (s *Store) BatchWriteItem(requests map[string][]BatchWriteRequest) error {
	total := 0
	for _, list := range requests {
		total += len(list)
	}
	if total == 0 || total > 25 {
		return validationError("Too many items requested for the BatchWriteItem call")
	}
	return s.mutate(func() error {
		plans, seen := make([]*pendingWrite, 0, total), make(map[*tableState]map[string]struct{})
		for table, list := range requests {
			for _, req := range list {
				var w *pendingWrite
				var err error
				switch {
				case req.PutRequest != nil && req.DeleteRequest == nil:
					w, err = s.planLocked(writePut, &WriteInput{TableName: table, Item: req.PutRequest.Item})
				case req.DeleteRequest != nil && req.PutRequest == nil:
					w, err = s.planLocked(writeDelete, &WriteInput{TableName: table, Key: req.DeleteRequest.Key})
				default:
					err = validationError("Supplied AttributeValue has more than one or no request set")
				}
				if err == nil && markSeen(seen, w) {
					err = validationError("Provided list of item keys contains duplicates")
				}
				if err != nil {
					return err
				}
				plans = append(plans, w)
			}
		}
		now := time.Now().UTC()
		for _, w := range plans {
			s.commitLocked(w, now, nil)
		}
		return nil
	})
}

func markSeen(seen map[*tableState]map[string]struct{}, w *pendingWrite) bool {
	if seen[w.state] == nil {
		seen[w.state] = make(map[string]struct{})
	}
	if _, dup := seen[w.state][w.keyID]; dup {
		return true
	}
	seen[w.state][w.keyID] = struct{}{}
	return false
}

type KeysAndAttributes struct {
	Keys                     []map[string]any  `json:"Keys"`
	ProjectionExpression     string            `json:"ProjectionExpression"`
	ExpressionAttributeNames map[string]string `json:"ExpressionAttributeNames"`
	ConsistentRead           bool              `json:"ConsistentRead"`
}

func (s *Store) BatchGetItem(requests map[string]KeysAndAttributes) (map[string][]map[string]any, error) {
	total := 0
	for _, req := range requests {
		total += len(req.Keys)
	}
	if total == 0 || total > 100 {
		return nil, validationError("Too many items requested for the BatchGetItem call")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string][]map[string]any, len(requests))
	for table, req := range requests {
		_, state, err := s.getTableLocked(table)
		if err != nil {
			return nil, err
		}
		seen, items := make(map[string]struct{}, len(req.Keys)), make([]map[string]any, 0, len(req.Keys))
		for _, key := range req.Keys {
			item, id, err := getItemProjectedLocked(state, key, req.ProjectionExpression, req.ExpressionAttributeNames)
			if err != nil {
				return nil, err
			}
			if _, dup := seen[id]; dup {
				return nil, validationError("Provided list of item keys contains duplicates")
			}
			seen[id] = struct{}{}
			if item != nil {
				items = append(items, item)
			}
		}
		out[table] = items
	}
	return out, nil
}

type TransactWriteItem struct {
	ConditionCheck *WriteInput `json:"ConditionCheck,omitempty"`
	Put            *WriteInput `json:"Put,omitempty"`
	Update         *WriteInput `json:"Update,omitempty"`
	Delete         *WriteInput `json:"Delete,omitempty"`
}

func (s *Store) TransactWriteItems(actions []TransactWriteItem) error {
	if len(actions) == 0 || len(actions) > 100 {
		return validationError("Member must have length less than or equal to 100")
	}
	return s.mutate(func() error {
		plans, reasons := make([]*pendingWrite, len(actions)), make([]CancellationReason, len(actions))
		cancelled, seen := false, make(map[*tableState]map[string]struct{})
		for i, action := range actions {
			kind, in, err := action.unpack()
			if err != nil {
				return err
			}
			w, err := s.planLocked(kind, in)
			reasons[i] = CancellationReason{Code: "None"}
			if err != nil {
				se, ok := err.(*ServiceError)
				if !ok || se.Code != "ConditionalCheckFailedException" {
					return err
				}
				reasons[i] = CancellationReason{Code: "ConditionalCheckFailed", Message: se.Message, Item: se.Item}
				cancelled = true
				continue
			}
			if markSeen(seen, w) {
				return validationError("Transaction request cannot include multiple operations on one item")
			}
			if kind != writeCheck {
				plans[i] = w
			}
		}
		if cancelled {
			return transactionCanceled(reasons)
		}
		now := time.Now().UTC()
		for _, w := range plans {
			if w != nil {
				s.commitLocked(w, now, nil)
			}
		}
		return nil
	})
}

func (a TransactWriteItem) unpack() (writeKind, *WriteInput, error) {
	var kind writeKind
	var in *WriteInput
	n := 0
	for k, c := range [4]*WriteInput{a.Put, a.Update, a.Delete, a.ConditionCheck} {
		if c != nil {
			kind, in, n = writeKind(k), c, n+1
		}
	}
	if n != 1 {
		return 0, nil, validationError("TransactItems can only contain one of Check, Put, Update or Delete")
	}
	if kind == writeCheck && in.ConditionExpression == "" {
		return 0, nil, validationError("The expression can not be empty;")
	}
	return kind, in, nil
}

type TransactGetItem struct {
	Get *struct {
		TableName                string            `json:"TableName"`
		Key                      map[string]any    `json:"Key"`
		ProjectionExpression     string            `json:"ProjectionExpression"`
		ExpressionAttributeNames map[string]string `json:"ExpressionAttributeNames"`
	} `json:"Get"`
}

func (s *Store) TransactGetItems(actions []TransactGetItem) ([]map[string]any, error) {
	if len(actions) == 0 || len(actions) > 100 {
		return nil, validationError("Member must have length less than or equal to 100")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, len(actions))
	for i, action := range actions {
		if action.Get == nil {
			return nil, validationError("TransactItems must contain Get")
		}
		_, state, err := s.getTableLocked(action.Get.TableName)
		if err != nil {
			return nil, err
		}
		if out[i], _, err = getItemProjectedLocked(state, action.Get.Key, action.Get.ProjectionExpression, action.Get.ExpressionAttributeNames); err != nil {
			return nil, err
		}
	}
	return out, nil
}
