package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const recordsToolID = "native.records"

var recordsInputSchema = json.RawMessage(`{
  "type":"object",
  "additionalProperties":false,
  "properties":{
    "action":{"type":"string","enum":["create","get","list","update","delete"],"description":"Omit action (with at most cursor) for the overview. list needs type; get/update/delete need ref. delete is permanent."},
    "type":{"type":"string","minLength":1,"description":"Record type. Required with action; get/update/delete may take it from ref."},
    "ref":{"type":"string","minLength":1,"description":"The exact ref from create or list, for get/update/delete; never invent one."},
    "data":{"type":"object"},
    "filter":{"type":"array","items":{"type":"string"},"description":"Patterns that must all match a key or value of the record. [] is no restriction; omitted keeps a cursor's filter."},
    "limit":{"type":"integer","minimum":1},
    "order":{"type":"string","enum":["newest","oldest"],"description":"List order; when omitted while continuing, the cursor order is used."},
    "cursor":{"type":"string","minLength":1,"description":"Continue the overview or a list: send the result's next object unchanged. Survives deletion of its last record."},
    "if_match":{"type":"string","minLength":1,"description":"Optional current ETag for update or delete; on mismatch the call is rejected with current_etag. Omit: unconditional."}
  },
  "allOf":[
    {"if":{"required":["action"],"properties":{"action":{"const":"list"}}},"then":{"properties":{"type":{}},"required":["type"]}},
    {"if":{"required":["action"],"properties":{"action":{"const":"create"}}},"then":{"properties":{"data":{}},"required":["data"]}},
    {"if":{"required":["action"],"properties":{"action":{"const":"get"}}},"then":{"properties":{"ref":{}},"required":["ref"]}},
    {"if":{"required":["action"],"properties":{"action":{"const":"update"}}},"then":{"properties":{"ref":{},"data":{}},"required":["ref","data"]}},
    {"if":{"required":["action"],"properties":{"action":{"const":"delete"}}},"then":{"properties":{"ref":{}},"required":["ref"]}}
  ]
}`)

const recordsToolDescription = "Store and retrieve bounded JSON-object records. `{}` returns a capped overview: the most recently updated records of each type, plus `totals`, each type's full record count. `list` requires `type`. `create` returns the ref; never invent a ref or duplicate. Reuse refs with `get`/`update`/`delete`; `delete` is permanent. `filter`: patterns that must all match a key or value, ignoring case; plain text is a substring, `*`/`?` match a whole key or value, e.g. [\"status\",\"open\"]. Send `next` unchanged to continue. List before create."

type recordsOperation string

const (
	recordsCreate recordsOperation = "create"
	recordsGet    recordsOperation = "get"
	recordsList   recordsOperation = "list"
	recordsUpdate recordsOperation = "update"
	recordsDelete recordsOperation = "delete"
)

type recordsToolContext struct {
	settings sessionfs.NativeRecordsSettings
	store    *RecordsStore
}

// NewRecordsTool binds configured policy to a persistent records store.
func NewRecordsTool(settings sessionfs.NativeRecordsSettings, store *RecordsStore) (tools.Tool, error) {
	validator, err := tools.CompileSchema(recordsInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native records schema: %w", err)
	}
	if store == nil {
		store = NewRecordsStore(settings.StorageDir)
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          recordsToolID,
			Source:      "native",
			Name:        "records",
			Description: recordsToolDescription,
			InputSchema: append(json.RawMessage(nil), recordsInputSchema...),
		},
		Validator:          validator,
		ExampleOperation:   json.RawMessage(`{"action":"list","type":"workspace"}`),
		NormalizeArguments: normalizeRecordsArguments,
		ExecuteResult: func(_ context.Context, args map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return executeNativeRecords(args, execution, recordsToolContext{settings: settings, store: store})
		},
	}, nil
}

func normalizeRecordsArguments(args map[string]any) map[string]any {
	normalized := tools.CloneArguments(args)
	tools.NormalizeAliasKey(normalized, "action", "operation", "op")
	// An absent action is the all-types overview, not a list: it is never injected, and an
	// explicit action, valid or not, is never replaced.
	tools.NormalizeEnum(normalized, "action", "")
	tools.NormalizeEnum(normalized, "order", "")
	// I6: a ref names its type ("note/1" is of type "note"). A type the caller sent, even an
	// empty or mismatched one, is kept so the schema or the store refuses it.
	if _, hasType := normalized["type"]; !hasType {
		if ref, ok := normalized["ref"].(string); ok {
			if prefix, _, found := strings.Cut(ref, "/"); found && prefix != "" {
				normalized["type"] = prefix
			}
		}
	}
	tools.NormalizeIntMin(normalized, "limit", 1)
	return normalized
}

func recordsInvalidInput(callID, code, msg string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, code, msg)
	res.Msg = msg
	return res
}

func executeNativeRecords(args map[string]any, execution tools.ExecutionContext, toolContext recordsToolContext) (tools.Result, error) {
	callID := execution.CallID
	// The catalog strips unknown keys, so the removed query argument is looked for in the
	// call's own top-level keys, before anything is read or written. A call left with no
	// argument at all is the initial overview, which no ignored key may prevent.
	if len(args) > 0 && recordsQueryPresent(args, execution.RawArguments) {
		return recordsInvalidInput(callID, "invalid_query", "query was removed; use filter, an array of patterns"), nil
	}
	actionValue, hasAction := args["action"]
	// No action is the all-types overview: it takes no argument but the cursor of its own next.
	if !hasAction && !recordsOnlyKeys(args, "cursor") {
		return recordsInvalidInput(callID, "invalid_operation", "Omit parameters (or send only cursor from next) for the all-types overview; otherwise pass action and type"), nil
	}
	operation, okOperation := actionValue.(string)
	typeValue, hasType := args["type"]
	recordType, okType := typeValue.(string)
	// Every action, list included, names its type; one that was sent is a real type name, so
	// an empty or non-string type is never "absent".
	if hasAction && (!okOperation || !validRecordsOperation(recordsOperation(operation)) || !hasType || !okType || recordType == "") {
		return recordsInvalidInput(callID, "invalid_operation", "Records require a valid action and a type"), nil
	}
	settings := toolContext.settings
	store := toolContext.store
	if store == nil {
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "records_storage_error", "records storage is not available")
		res.Msg = "records storage is not available"
		return res, nil
	}
	if !hasAction {
		result, err := store.ListDefault(args["cursor"], settings)
		if err != nil {
			return recordsExecutionError(callID, recordsList, "", "", err, store, settings), nil
		}
		var next map[string]any
		if result.NextCursor != "" {
			// The overview continues in its own scope: the cursor alone, with no action.
			next = map[string]any{"cursor": result.NextCursor}
		}
		return renderRecordsListResult(callID, result, next, recordsTotalsHead(result.Totals, result.Items, settings.MaxListBytes))
	}
	switch recordsOperation(operation) {
	case recordsCreate:
		data, ok := args["data"].(map[string]any)
		if !ok || !recordsOnlyKeys(args, "action", "type", "data") {
			return recordsInvalidInput(callID, "invalid_create", "Create requires only type and an object data payload"), nil
		}
		value := recordsArgumentData(execution.RawArguments, data)
		item, err := store.CreateValue(recordType, value, data, settings)
		if err != nil {
			return recordsExecutionError(callID, recordsCreate, recordType, "", err, store, settings), nil
		}
		return renderRecordsItem(recordsCreate, item)
	case recordsGet:
		ref, ok := args["ref"].(string)
		if !ok || !recordsOnlyKeys(args, "action", "type", "ref") {
			return recordsInvalidInput(callID, "invalid_get", "Get requires only type and ref"), nil
		}
		item, err := store.Get(recordType, ref, settings)
		if err != nil {
			return recordsExecutionError(callID, recordsGet, recordType, ref, err, store, settings), nil
		}
		return renderRecordsItem(recordsGet, item)
	case recordsUpdate:
		ref, okRef := args["ref"].(string)
		data, okData := args["data"].(map[string]any)
		if_match, ifMatchExists := args["if_match"]
		if !okRef || !okData || (ifMatchExists && func() bool { _, ok := if_match.(string); return !ok }()) || !recordsOnlyKeys(args, "action", "type", "ref", "if_match", "data") {
			return recordsInvalidInput(callID, "invalid_update", "Update requires type, ref, and an object data payload; if_match is optional"), nil
		}
		ifMatch, _ := if_match.(string)
		value := recordsArgumentData(execution.RawArguments, data)
		item, err := store.updateValue(recordType, ref, ifMatch, value, data, settings, true)
		if err != nil {
			return recordsExecutionError(callID, recordsUpdate, recordType, ref, err, store, settings), nil
		}
		return renderRecordsItem(recordsUpdate, item)
	case recordsDelete:
		ref, okRef := args["ref"].(string)
		ifMatchValue, ifMatchExists := args["if_match"]
		ifMatch, okIfMatch := ifMatchValue.(string)
		if !okRef || (ifMatchExists && !okIfMatch) || !recordsOnlyKeys(args, "action", "type", "ref", "if_match") {
			return recordsInvalidInput(callID, "invalid_delete", "Delete requires type and ref; if_match is optional"), nil
		}
		item, err := store.delete(recordType, ref, ifMatch, settings, true)
		if err != nil {
			return recordsExecutionError(callID, recordsDelete, recordType, ref, err, store, settings), nil
		}
		return renderRecordsItem(recordsDelete, item)
	case recordsList:
		if !recordsOnlyKeys(args, "action", "type", "filter", "limit", "order", "cursor") {
			return recordsInvalidInput(callID, "invalid_list", "List accepts type, filter (an array of strings), limit, order, and cursor"), nil
		}
		// An absent filter stays nil so a cursor's own patterns apply; a present one, even
		// an empty array, is the request's.
		var patterns []string
		if rawFilter, exists := args["filter"]; exists {
			parsed, err := parseRecordsFilterPatterns(rawFilter)
			if err != nil {
				return recordsInvalidInput(callID, "invalid_list", "filter must be an array of strings"), nil
			}
			patterns = parsed
		}
		var requestedLimit int64
		if args["limit"] != nil {
			if parsed, ok := tools.SafeInteger(args["limit"]); ok {
				requestedLimit = parsed
			}
		}
		if requestedLimit == 0 {
			requestedLimit = settings.ListLimit
		}
		if requestedLimit < 1 {
			requestedLimit = 1
		}
		if requestedLimit > settings.MaxListLimit {
			requestedLimit = settings.MaxListLimit
		}
		result, err := store.ListPatterns(recordType, patterns, requestedLimit, args["order"], args["cursor"], settings)
		if err != nil {
			return recordsExecutionError(callID, recordsList, recordType, "", err, store, settings), nil
		}
		var next map[string]any
		if result.NextCursor != "" {
			// The cursor carries the scope, patterns and order, so next is sent back as it is.
			next = map[string]any{
				"action": string(recordsList),
				"type":   recordType,
				"cursor": result.NextCursor,
			}
			if args["limit"] != nil {
				next["limit"] = requestedLimit
			}
		}
		return renderRecordsListResult(callID, result, next, nil)
	default:
		return recordsInvalidInput(callID, "invalid_operation", "Records require a valid action and a type"), nil
	}
}

func validRecordsOperation(operation recordsOperation) bool {
	switch operation {
	case recordsCreate, recordsGet, recordsList, recordsUpdate, recordsDelete:
		return true
	}
	return false
}

func recordsArgumentData(raw json.RawMessage, fallback map[string]any) *recordsJSONValue {
	if len(raw) > 0 {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			if data, exists := fields["data"]; exists {
				if value, err := parseRecordsJSON(data); err == nil && value.kind == recordsObject {
					return value
				}
			}
		}
	}
	return recordsValueFromGo(fallback)
}

// renderRecordsListResult renders a page of records as head (next, totals, warn) and one row
// per record. next is the continuation the caller sends back as it is, nil on the last page;
// totals is the head of recordsTotalsHead, nil on every page but the initial overview.
func renderRecordsListResult(callID string, result RecordsListResult, next map[string]any, totals []tools.Information) (tools.Result, error) {
	var head []tools.Information
	if next != nil {
		head = append(head, tools.Information{Key: "next", Value: next})
	}
	head = append(head, totals...)
	if len(result.Warnings) > 0 {
		head = append(head, tools.Information{Key: "warn", Value: result.Warnings})
	}
	var body string
	if len(result.Items) > 0 {
		lines := make([]string, 0, len(result.Items))
		for _, item := range result.Items {
			val := item.value
			if val == nil {
				val = recordsValueFromGo(item.Data)
			}
			compact, err := recordsJSONCompact(val)
			if err != nil {
				res := tools.ExecutionErrorResult(callID, tools.StatusError, "records_operation_failed", err.Error())
				res.Msg = err.Error()
				return res, nil
			}
			lines = append(lines, fmt.Sprintf("%s e:%s %s", item.Ref, shortETag(item.ETag), string(compact)))
		}
		body = strings.Join(lines, "\n")
	}
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}, nil
}

// recordsIgnoredValue skips a JSON value while decoding, so a key scan copies nothing.
type recordsIgnoredValue struct{}

func (*recordsIgnoredValue) UnmarshalJSON([]byte) error { return nil }

// recordsTotalsHead returns the head fields of the per-type record counts: totals holds every
// count when its compact JSON fits maxBytes. Otherwise it holds the counts of the types the
// page shows, and totals_omitted the number of other types left out (not records, and not
// zero). Type names are safe, so the size is summed without encoding. No counts, no fields.
func recordsTotalsHead(totals map[string]int64, items []RecordsItem, maxBytes int64) []tools.Information {
	if len(totals) == 0 {
		return nil
	}
	size := int64(1) // the opening brace; each entry adds its separator or the closing brace
	for recordType, count := range totals {
		size += int64(len(recordType)+len(`"":,`)) + int64(len(strconv.FormatInt(count, 10)))
	}
	if size <= maxBytes {
		return []tools.Information{{Key: "totals", Value: totals}}
	}
	shown := make(map[string]int64)
	for _, item := range items {
		recordType, _, _ := strings.Cut(item.Ref, "/")
		if count, exists := totals[recordType]; exists {
			shown[recordType] = count
		}
	}
	head := make([]tools.Information, 0, 2)
	if len(shown) > 0 {
		head = append(head, tools.Information{Key: "totals", Value: shown})
	}
	if omitted := len(totals) - len(shown); omitted > 0 {
		head = append(head, tools.Information{Key: "totals_omitted", Value: omitted})
	}
	return head
}

// recordsQueryPresent reports whether the call names the removed top-level query argument,
// even with a null value. It looks at the decoded arguments (a direct call) and at the top
// level keys of the argument text the catalog or a rewrite hook handed over; a nested
// data.query is record content and never counts.
func recordsQueryPresent(args map[string]any, raw json.RawMessage) bool {
	if _, exists := args["query"]; exists {
		return true
	}
	if len(raw) == 0 {
		return false
	}
	var keys map[string]recordsIgnoredValue
	if json.Unmarshal(raw, &keys) != nil {
		return false
	}
	_, exists := keys["query"]
	return exists
}

func recordsOnlyKeys(args map[string]any, allowed ...string) bool {
	keys := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		keys[key] = struct{}{}
	}
	for key := range args {
		if _, exists := keys[key]; !exists {
			return false
		}
	}
	return true
}

func recordsExecutionError(callID string, operation recordsOperation, recordType, ref string, err error, store *RecordsStore, settings sessionfs.NativeRecordsSettings) tools.Result {
	var validationErr *RecordsValidationError
	if errors.As(err, &validationErr) {
		code := validationErr.Code
		if code == "" {
			code = "invalid_if_match"
		}
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, code, validationErr.Message)
		res.Msg = validationErr.Message
		return res
	}
	var conflict *RecordsConflictError
	if errors.As(err, &conflict) {
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "records_conflict", err.Error(),
			tools.Information{Key: "operation", Value: string(operation)},
			tools.Information{Key: "type", Value: recordType},
			tools.Information{Key: "ref", Value: ref},
			tools.Information{Key: "current_etag", Value: conflict.CurrentETag},
		)
		res.Head = []tools.Information{{Key: "etag", Value: shortETag(conflict.CurrentETag)}}
		return res
	}
	var storeError *RecordsStoreError
	if errors.As(err, &storeError) {
		status := tools.StatusError
		if strings.Contains(storeError.Error(), "not found") {
			status = tools.StatusNotFound
		}
		info, fix := recordsValidValues(storeError, recordType, store, settings)
		res := tools.ExecutionErrorResult(callID, status, "records_storage_error", storeError.Error(), info...)
		res.Msg = storeError.Error()
		res.Fix = fix
		return res
	}
	res := tools.ExecutionErrorResult(callID, tools.StatusError, "records_operation_failed", err.Error())
	res.Msg = err.Error()
	return res
}

// recordsValidValues lists what the agent can use instead: the allowed types after a
// type error, the newest refs of the type after a ref error.
func recordsValidValues(storeError *RecordsStoreError, recordType string, store *RecordsStore, settings sessionfs.NativeRecordsSettings) ([]tools.Information, any) {
	switch storeError.Kind {
	case recordsErrorType:
		if len(settings.AllowedTypes) > 0 {
			return []tools.Information{{Key: "available_types", Value: strings.Join(settings.AllowedTypes, ", ")}},
				map[string]any{"one_of": settings.AllowedTypes}
		}
	case recordsErrorRef:
		if refs := store.RecentRefs(recordType, settings.ListLimit); len(refs) > 0 {
			return []tools.Information{{Key: "available_refs", Value: strings.Join(refs, ", ")}},
				map[string]any{"one_of": refs}
		}
	}
	return nil, nil
}

func renderRecordsItem(operation recordsOperation, item RecordsItem) (tools.Result, error) {
	var body string
	if operation == recordsGet {
		val := item.value
		if val == nil {
			val = recordsValueFromGo(item.Data)
		}
		compact, err := recordsJSONCompact(val)
		if err != nil {
			return tools.Result{}, err
		}
		body = string(compact)
	}
	var head []tools.Information
	switch operation {
	case recordsCreate, recordsUpdate:
		head = []tools.Information{
			{Key: "ref", Value: item.Ref},
			{Key: "etag", Value: shortETag(item.ETag)},
		}
	case recordsDelete, recordsGet:
		head = []tools.Information{
			{Key: "etag", Value: shortETag(item.ETag)},
		}
	}
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}, nil
}
