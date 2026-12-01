package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const codeContextToolID = "extension.code_context"

// The priority of an entry is a connection depth, 1 (closest) to 1000.
const (
	codeContextMinPriority int64 = 1
	codeContextMaxPriority int64 = 1000
)

var codeContextInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["read","update","drop","get","list","clear"],"description":"read: print+save lines (description: save only). update, drop: by id. get: saved code. list: task's entries. clear."},
    "task":{"type":"string","pattern":"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$","description":"Task key, e.g. T-023; required; no parameters lists tasks."},
    "task_description":{"type":"string","minLength":1,"description":"read, update: what the task is about."},
    "ids":{"type":["integer","string","array"],"minimum":1,"pattern":"^[1-9][0-9]*(-[1-9][0-9]*)?$","minItems":1,"items":{"anyOf":[{"type":"integer","minimum":1},{"type":"string","pattern":"^[1-9][0-9]*(-[1-9][0-9]*)?$"}]},"description":"update, drop, get, list: entry id(s) or ranges such as \"1-20\"; get and list without ids cover all."},
    "filters":{"type":"array","items":{"type":"string"},"description":"On path, description, priority (p1); !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \\ esc."},
    "items":{"type":"array","minItems":1,"description":"read, update: one object per range; an item that fails does not fail the others.","items":{"type":"object","properties":{
      "id":{"type":"integer","minimum":1,"description":"update: entry id."},
      "path":{"type":"string","minLength":1,"description":"File, relative to cwd."},
      "start":{"type":"integer","minimum":1,"description":"First line, 1-based."},
      "end":{"type":"integer","minimum":1,"description":"Last line, inclusive."},
      "description":{"type":"string","minLength":1,"description":"What the code does and why it matters for the task; no line numbers."},
      "priority":{"type":"integer","minimum":1,"maximum":1000,"description":"1-1000 (default 6); lower is higher priority / closer connection depth. get leaves out high numbers first."}
    }}}
  },
  "additionalProperties":false,
  "allOf":[
    {"if":{"properties":{"action":{"enum":["read","update","drop","get","list","clear"]}},"required":["action"]},"then":{"required":["task"]}}
  ]
}`)

// codeContextValidationSchema is the schema the catalog validates a call against: the model-facing
// codeContextInputSchema without the schema of the items. A read or update item is checked on its
// own (parseCodeContextItem), so an item of the wrong type fails that item and not the call.
func codeContextValidationSchema() (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(codeContextInputSchema))
	decoder.UseNumber()
	var schema map[string]any
	if err := decoder.Decode(&schema); err != nil {
		return nil, err
	}
	properties, _ := schema["properties"].(map[string]any)
	items, ok := properties["items"].(map[string]any)
	if !ok {
		return nil, errors.New("code_context schema has no items property")
	}
	delete(items, "items")
	return json.Marshal(schema)
}

// NewCodeContextTool constructs extension.code_context: per task, a list of exact source
// ranges with descriptions. get reads each range again and prints its code. A range whose
// saved bytes now occur exactly once elsewhere in the file is moved there; one whose bytes
// changed is listed for the caller to re-read and update, never printed as code. The tool
// never computes a new range from edits. The path, start, end, description and priority of a
// range are fields of the items of read and update only; a key the schema does not name is
// ignored by the catalog.
func NewCodeContextTool(settings sessionfs.NativeCodeContextSettings) (tools.Tool, error) {
	validationSchema, err := codeContextValidationSchema()
	if err != nil {
		return tools.Tool{}, fmt.Errorf("derive native code_context validation schema: %w", err)
	}
	validator, err := tools.CompileSchema(validationSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native code_context schema: %w", err)
	}
	store := codeContextStore{dir: settings.StorageDir}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          codeContextToolID,
			Source:      "extension",
			Name:        "code_context",
			Description: "Save exact source ranges with descriptions per task, list a task's entries, and print their current code. Call with no parameters (or only filters) to list tasks.",
			InputSchema: append(json.RawMessage(nil), codeContextInputSchema...),
		},
		Validator:          validator,
		ExampleOperation:   json.RawMessage(`{"action":"get","task":"T-001"}`),
		NormalizeArguments: normalizeCodeContextArguments,
		IgnoredArguments:   codeContextIgnoredArguments,
		ExecuteResult: func(_ context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return executeCodeContext(arguments, execution, settings, store), nil
		},
	}, nil
}

// codeContextItemKeys are the keys an item of update takes; read takes them but id.
var codeContextItemKeys = []string{"id", "path", "start", "end", "description", "priority"}

// codeContextIgnoredArguments is Tool.IgnoredArguments of code_context: the keys a call's action
// accepts without reading them (ids, then filters), then the keys of the items of read and update
// that the item does not take, as items[i].key. A key the schema does not name is stripped by the
// catalog and reported there. task_description and items outside read and update are not listed:
// validateCodeContextCall refuses them.
func codeContextIgnoredArguments(arguments map[string]any) []string {
	var keys []string
	ignore := func(key string) {
		if _, has := arguments[key]; has {
			keys = append(keys, key)
		}
	}
	action, _ := arguments["action"].(string)
	items, _ := arguments["items"].([]any)
	switch action {
	case "":
		// Without action and task the call lists tasks, which ids do not select.
		ignore("ids")
	case "clear", "read":
		ignore("ids")
		ignore("filters")
	case "update":
		// An item names its own entry by id; one without id takes the entry ids names.
		if codeContextItemsAllHaveID(items) {
			ignore("ids")
		}
		ignore("filters")
	case "drop", "get":
		ignore("filters")
	}
	if action != "read" && action != "update" {
		return keys
	}
	taken := codeContextItemKeys
	if action == "read" {
		taken = taken[1:]
	}
	for index, item := range items {
		fields, isObject := item.(map[string]any)
		if !isObject {
			continue
		}
		var unused []string
		for key := range fields {
			if !slices.Contains(taken, key) {
				unused = append(unused, key)
			}
		}
		slices.Sort(unused)
		for _, key := range unused {
			keys = append(keys, fmt.Sprintf("items[%d].%s", index, key))
		}
	}
	return keys
}

// codeContextItemsAllHaveID answers whether there are items and every one is an object with an id.
func codeContextItemsAllHaveID(items []any) bool {
	for _, item := range items {
		fields, isObject := item.(map[string]any)
		if _, has := fields["id"]; !isObject || !has {
			return false
		}
	}
	return len(items) > 0
}

func normalizeCodeContextArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "action", "operation", "op")
	for _, key := range []string{"action", "task"} {
		if text, ok := normalized[key].(string); ok {
			normalized[key] = strings.TrimSpace(text)
		}
	}
	// A blank action is no action. Without one, a call that names a task lists its entries and
	// a call without a task lists the tasks (action stays absent); list itself needs a task.
	action := ""
	if text, ok := normalized["action"].(string); ok {
		if action = strings.ToLower(text); action == "" {
			delete(normalized, "action")
		} else {
			normalized["action"] = action
		}
	}
	if _, has := normalized["action"]; !has {
		if task, _ := normalized["task"].(string); task != "" {
			action = "list"
			normalized["action"] = action
		}
	}
	if items, ok := normalized["items"].([]any); ok {
		copied := make([]any, len(items))
		for index, item := range items {
			copied[index] = item
			if fields, ok := item.(map[string]any); ok {
				trimmed := make(map[string]any, len(fields))
				for key, value := range fields {
					if text, ok := value.(string); ok && key == "path" {
						value = strings.TrimSpace(text)
					}
					trimmed[key] = value
				}
				for _, key := range []string{"id", "start", "end", "priority"} {
					tools.NormalizeInt(trimmed, key)
				}
				copied[index] = trimmed
			}
		}
		normalized["items"] = copied
		// drop, get and list take ids: items that only name an id become those ids.
		if action == "drop" || action == "get" || action == "list" {
			if ids, only := codeContextItemIDs(copied); only {
				if _, hasIDs := normalized["ids"]; !hasIDs {
					normalized["ids"] = ids
					delete(normalized, "items")
				}
			}
		}
	}
	// A single id, or a single range, is accepted where ids is expected (I4). An id next to
	// an equal single ids is dropped; one next to different ids is kept, and the catalog
	// ignores it as a key the schema does not name, so ids win and the call says so.
	tools.NormalizeScalarToArray(normalized, "ids")
	tools.NormalizeScalarToArray(normalized, "filters")
	if id, hasID := normalized["id"]; hasID && (action == "update" || action == "drop" || action == "get" || action == "list") {
		ids, hasIDs := normalized["ids"]
		if !hasIDs {
			normalized["ids"] = []any{id}
			delete(normalized, "id")
		} else if list, ok := ids.([]any); ok && len(list) == 1 && sameCodeContextID(id, list[0]) {
			delete(normalized, "id")
		}
	}
	if ids, ok := normalized["ids"].([]any); ok {
		copied := make([]any, len(ids))
		for index, id := range ids {
			if text, ok := id.(string); ok {
				id = strings.Join(strings.Fields(text), "")
			}
			copied[index] = id
		}
		normalized["ids"] = copied
	}
	return normalized
}

// sameCodeContextID answers whether two spellings name the same id: equal whole numbers, or
// equal text once spaces are removed, as they are from ids.
func sameCodeContextID(a, b any) bool {
	if left, ok := codeContextIDNumber(a); ok {
		if right, ok := codeContextIDNumber(b); ok {
			return left == right
		}
	}
	left, leftText := a.(string)
	right, rightText := b.(string)
	return leftText && rightText && strings.Join(strings.Fields(left), "") == strings.Join(strings.Fields(right), "")
}

func codeContextIDNumber(value any) (int64, bool) {
	if number, ok := tools.SafeInteger(value); ok {
		return number, true
	}
	text, ok := value.(string)
	if !ok {
		return 0, false
	}
	number, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	return number, err == nil
}

// codeContextItemIDs answers the ids of items that each hold only an id.
func codeContextItemIDs(items []any) ([]any, bool) {
	ids := make([]any, 0, len(items))
	for _, item := range items {
		fields, ok := item.(map[string]any)
		id, hasID := fields["id"]
		if !ok || !hasID || len(fields) != 1 {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, len(ids) > 0
}

// codeContextCall is one call's arguments, or, in items, one item of a read or update. Only an
// item has path, start, end, description and priority.
type codeContextCall struct {
	action string
	task   string
	id     int64
	ids    []int64
	// idRanges are the ranges of ids, first and last included, ids gives as "a-b".
	idRanges [][2]int64
	// badIDs are the ids and ranges of ids that are not whole numbers an entry id can be
	// (one too large, say); the call is refused, never read as one without them.
	badIDs      []string
	path        string
	start, end  int64
	description string
	priority    int64
	// taskDescription describes the task itself, not an entry.
	taskDescription string
	// filters is the compiled filters of list and of the task listing (filter_expr.go).
	filters filterExpr
	// badFilter is why filters did not compile; list and the task listing refuse it, the
	// other actions ignore filters.
	badFilter string
	// items are the item calls of a read or update, nil without items.
	items []codeContextCall
	// err is why an item cannot be done, found when it was read; the other items go on.
	err *codeContextItemError
	has map[string]bool
}

func parseCodeContextCall(arguments map[string]any) codeContextCall {
	call := codeContextCall{has: map[string]bool{}}
	call.action, _ = arguments["action"].(string)
	call.task, _ = arguments["task"].(string)
	if text, ok := arguments["task_description"].(string); ok {
		call.taskDescription, call.has["task_description"] = normalizeCodeContextDescription(text), true
	}
	if given, ok := arguments["filters"].([]any); ok {
		var elements []string
		for _, item := range given {
			text, _ := item.(string)
			if text = strings.TrimSpace(text); text != "" {
				elements = append(elements, text)
			}
		}
		var err error
		if call.filters, err = compileFilterExpr(elements); err != nil {
			call.badFilter = err.Error()
		}
	}
	if items, ok := arguments["ids"].([]any); ok {
		parseCodeContextIDs(&call, items)
	}
	// update names its entry by id; normalization moves that id into ids (I4).
	if call.action == "update" && len(call.ids) == 1 && len(call.idRanges) == 0 && len(call.badIDs) == 0 {
		call.id, call.has["id"] = call.ids[0], true
	}
	if items, ok := arguments["items"].([]any); ok {
		call.has["items"] = true
		call.items = make([]codeContextCall, len(items))
		for index, item := range items {
			call.items[index] = parseCodeContextItem(item, call)
		}
	}
	return call
}

// parseCodeContextIDs reads ids: integers or strings; a string with a dash is a range of two
// int64s; other strings are ParseInt; a value below 1 or not an integer goes to badIDs.
func parseCodeContextIDs(call *codeContextCall, items []any) {
	for _, item := range items {
		value, ok := safeInteger(item)
		if text, isText := item.(string); isText {
			first, last, isRange := strings.Cut(text, "-")
			if isRange {
				from, fromErr := strconv.ParseInt(first, 10, 64)
				to, toErr := strconv.ParseInt(last, 10, 64)
				if fromErr != nil || toErr != nil {
					call.badIDs = append(call.badIDs, text)
				} else if span := [2]int64{from, to}; !slices.Contains(call.idRanges, span) {
					call.idRanges = append(call.idRanges, span)
				}
				continue
			}
			parsed, err := strconv.ParseInt(text, 10, 64)
			value, ok = parsed, err == nil
		}
		switch {
		case !ok || value < 1:
			call.badIDs = append(call.badIDs, fmt.Sprint(item))
		case !slices.Contains(call.ids, value):
			call.ids = append(call.ids, value)
		}
	}
	call.has["ids"] = len(call.ids) > 0 || len(call.idRanges) > 0 || len(call.badIDs) > 0
}

// parseCodeContextItem reads one item of a read or update. The item carries the call's action and
// task, and for update the id the call's single ids names. A field that is not what it should be
// sets the item's err, the first in the order id (update), path, start, end, description,
// priority, and no other item is touched. A null field is as if it were left out; a key the item does not take is
// ignored (codeContextIgnoredArguments reports it).
func parseCodeContextItem(raw any, base codeContextCall) codeContextCall {
	item := codeContextCall{action: base.action, task: base.task, has: map[string]bool{}}
	if base.has["id"] {
		item.id, item.has["id"] = base.id, true
	}
	fields, isObject := raw.(map[string]any)
	if !isObject {
		item.err = &codeContextItemError{status: tools.StatusInvalidInput, code: "invalid_item", summary: "item must be a JSON object"}
		return item
	}
	fail := func(code, summary string) {
		if item.err == nil {
			item.err = &codeContextItemError{status: tools.StatusInvalidInput, code: code, summary: summary}
		}
	}
	// given answers a field of the item that is present and not null.
	given := func(key string) (any, bool) {
		value, has := fields[key]
		return value, has && value != nil
	}
	integer := func(key string, min, max int64, code, summary string) int64 {
		value, has := given(key)
		if !has {
			return 0
		}
		number, ok := safeInteger(value)
		if !ok || number < min || number > max {
			fail(code, summary)
			return 0
		}
		return number
	}
	const unbounded = int64(1) << 53 // tools.SafeInteger already refuses a larger number
	// Only update names an entry; the id of a read item is left alone, and reported as ignored.
	if base.action == "update" {
		if value := integer("id", 1, unbounded, "invalid_id", "id must be a whole number from 1"); value > 0 {
			item.id, item.has["id"] = value, true
		}
	}
	if value, has := given("path"); has {
		if text, isText := value.(string); isText && strings.TrimSpace(text) != "" {
			item.path, item.has["path"] = strings.TrimSpace(text), true
		} else {
			fail("invalid_field", "path must be a non-empty string")
		}
	}
	if value := integer("start", 1, unbounded, "invalid_range", "start must be a whole number from 1"); value > 0 {
		item.start, item.has["start"] = value, true
	}
	if value := integer("end", 1, unbounded, "invalid_range", "end must be a whole number from 1"); value > 0 {
		item.end, item.has["end"] = value, true
	}
	if value, has := given("description"); has {
		if text, isText := value.(string); isText {
			item.description, item.has["description"] = normalizeCodeContextDescription(text), true
		} else {
			fail("invalid_description", "description must be a string")
		}
	}
	if value := integer("priority", codeContextMinPriority, codeContextMaxPriority, "invalid_priority", "priority must be 1 to 1000"); value > 0 {
		item.priority, item.has["priority"] = value, true
	}
	return item
}

// codeContextCaller names who wrote an entry: the sub-agent, else the session's profile.
func codeContextCaller(execution tools.ExecutionContext) string {
	if execution.AgentName != "" {
		return execution.AgentName
	}
	if _, profile, found := strings.Cut(execution.SessionKey, "\x00"); found && profile != "" {
		return profile
	}
	return "session"
}

func codeContextOKResult(head []tools.Information, body string) tools.Result {
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}

func codeContextErrorResult(callID string, status tools.Status, code, summary string) tools.Result {
	res := tools.ExecutionErrorResult(callID, status, code, summary)
	res.Msg = summary
	return res
}

type codeContextItemError struct {
	status  tools.Status
	code    string
	summary string
	result  *tools.Result
}

func (e *codeContextItemError) toResult(callID string) tools.Result {
	if e.result != nil {
		return *e.result
	}
	return codeContextErrorResult(callID, e.status, e.code, e.summary)
}

func executeCodeContext(arguments map[string]any, execution tools.ExecutionContext, settings sessionfs.NativeCodeContextSettings, store codeContextStore) tools.Result {
	call := parseCodeContextCall(arguments)
	callID := execution.CallID
	if failure, ok := validateCodeContextCall(call, settings, callID); !ok {
		return failure
	}
	reader := codeContextReader{settings: settings, execution: execution}
	by := codeContextCaller(execution)
	switch call.action {
	case "":
		if call.task == "" {
			return codeContextTasks(call, store, settings, execution)
		}
	case "list":
		return codeContextList(call, reader, store, by)
	case "read", "update":
		return codeContextWrite(call, reader, store, by)
	case "drop":
		return codeContextDrop(call, execution, store, settings, by)
	case "get":
		return codeContextGet(call, reader, store, by)
	case "clear":
		removed, err := store.clear(call.task)
		if err != nil {
			return codeContextStoreFailure(callID, err)
		}
		if !removed {
			return codeContextOKResult([]tools.Information{{Key: "empty", Value: true}}, "")
		}
		return codeContextOKResult(nil, "")
	}
	return codeContextErrorResult(callID, tools.StatusInvalidInput, "invalid_action", "action must be read, update, drop, get, list or clear")
}

// validateCodeContextCall checks what each action requires and the task. What an item holds is
// checked per item, so that one item that is wrong does not refuse the others.
func validateCodeContextCall(call codeContextCall, settings sessionfs.NativeCodeContextSettings, callID string) (tools.Result, bool) {
	invalid := func(code, summary string) (tools.Result, bool) {
		return codeContextErrorResult(callID, tools.StatusInvalidInput, code, summary), false
	}
	if !codeContextTaskPattern.MatchString(call.task) && (call.task != "" || call.action != "") {
		return invalid("invalid_task", "task must be a plain name such as T-023")
	}
	writes := call.action == "read" || call.action == "update"
	for _, key := range []string{"task_description", "items"} {
		if call.has[key] && !writes {
			return invalid("invalid_field", key+" is taken by read and update only")
		}
	}
	if int64(len(call.items)) > settings.MaxBatchItems {
		return invalid("too_many_items", fmt.Sprintf("the call has %d items; max_batch_items is %d", len(call.items), settings.MaxBatchItems))
	}
	if call.badFilter != "" && (call.action == "list" || (call.action == "" && call.task == "")) {
		return invalid("invalid_filter", "filters is not a valid filter: "+call.badFilter)
	}
	if len(call.badIDs) > 0 {
		return invalid("invalid_id", fmt.Sprintf("ids holds %s, which is not an entry id; ids are whole numbers from 1, or ranges such as \"1-20\"", call.badIDs[0]))
	}
	if call.action == "update" && call.has["ids"] && (len(call.ids) != 1 || len(call.idRanges) > 0) {
		return invalid("invalid_id", "update takes a single entry id")
	}
	switch {
	case call.action == "drop" && !call.has["ids"]:
		return invalid("missing_fields", "drop needs ids")
	case call.action == "read" && !call.has["items"]:
		return invalid("missing_fields", "read needs items")
	case call.action == "update" && len(call.items) == 0 && (call.has["items"] || call.has["ids"] || call.has["id"] || !call.has["task_description"]):
		// Only task_description with neither ids nor items is an update without items.
		return invalid("missing_fields", "update needs items, or task_description without ids")
	}
	for _, span := range call.idRanges {
		if span[0] < 1 || span[1] < span[0] {
			return invalid("invalid_range", fmt.Sprintf("the id range %d-%d is not from a smaller id to a larger one", span[0], span[1]))
		}
	}
	if call.has["task_description"] && !validCodeContextDescription(call.taskDescription, settings) {
		return invalid("invalid_description", fmt.Sprintf("task_description is empty or longer than %d characters", settings.MaxDescriptionChars))
	}
	return tools.Result{}, true
}

// validateCodeContextItem checks the description and priority of one read or update item.
func validateCodeContextItem(call codeContextCall, settings sessionfs.NativeCodeContextSettings) *codeContextItemError {
	if call.has["description"] && !validCodeContextDescription(call.description, settings) {
		return &codeContextItemError{
			status:  tools.StatusInvalidInput,
			code:    "invalid_description",
			summary: fmt.Sprintf("description is empty or longer than %d characters", settings.MaxDescriptionChars),
		}
	}
	if call.has["priority"] && (call.priority < codeContextMinPriority || call.priority > codeContextMaxPriority) {
		return &codeContextItemError{
			status:  tools.StatusInvalidInput,
			code:    "invalid_priority",
			summary: "priority must be 1 to 1000",
		}
	}
	return nil
}

func validCodeContextDescription(text string, settings sessionfs.NativeCodeContextSettings) bool {
	return text != "" && int64(utf8.RuneCountInString(text)) <= settings.MaxDescriptionChars
}

// codeContextMissingFields names what a read or update still lacks.
func codeContextMissingFields(call codeContextCall) string {
	switch {
	case call.action == "read" && !(call.has["path"] && call.has["start"] && call.has["end"]):
		return "read needs path, start and end"
	case call.action == "update" && !call.has["id"]:
		return "update needs id"
	}
	return ""
}

func codeContextStoreFailure(callID string, err error) tools.Result {
	var storeErr *codeContextStoreError
	if errors.As(err, &storeErr) {
		return codeContextErrorResult(callID, tools.StatusError, "code_context_storage", storeErr.message)
	}
	return codeContextErrorResult(callID, tools.StatusError, "code_context_failed", oneLine(err.Error()))
}

// errCodeContextNoChange ends a mutation without writing.
var errCodeContextNoChange = errors.New("no change")

func codeContextDrop(call codeContextCall, execution tools.ExecutionContext, store codeContextStore, settings sessionfs.NativeCodeContextSettings, by string) tools.Result {
	var dropped []int64
	var missing []string
	document, err := store.mutate(call.task, by, settings.MaxStorageBytes, func(document *codeContextDocument) error {
		kept := document.Entries[:0]
		for _, entry := range document.Entries {
			if call.selects(entry.ID) {
				dropped = append(dropped, entry.ID)
				continue
			}
			kept = append(kept, entry)
		}
		document.Entries = kept
		missing = call.unmatched(dropped)
		if len(dropped) == 0 {
			return errCodeContextNoChange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errCodeContextNoChange) {
		return codeContextStoreFailure(execution.CallID, err)
	}
	v2Body := ""
	if len(missing) > 0 {
		v2Body = "no entry " + strings.Join(missing, ", ") + "\n"
	}
	return codeContextOKResult([]tools.Information{{Key: "gen", Value: document.Generation}}, v2Body)
}

// selects reports whether the call's ids or id ranges name id.
func (c codeContextCall) selects(id int64) bool {
	if slices.Contains(c.ids, id) {
		return true
	}
	return slices.ContainsFunc(c.idRanges, func(span [2]int64) bool { return span[0] <= id && id <= span[1] })
}

// unmatched names the ids, and the id ranges, of the call that found holds none of:
// "9", "30-40".
func (c codeContextCall) unmatched(found []int64) []string {
	var missing []string
	for _, id := range c.ids {
		if !slices.Contains(found, id) {
			missing = append(missing, strconv.FormatInt(id, 10))
		}
	}
	for _, span := range c.idRanges {
		if !slices.ContainsFunc(found, func(id int64) bool { return span[0] <= id && id <= span[1] }) {
			missing = append(missing, fmt.Sprintf("%d-%d", span[0], span[1]))
		}
	}
	return missing
}

// codeContextReader reads ranges under the tool's path rules and size limits.
type codeContextReader struct {
	settings  sessionfs.NativeCodeContextSettings
	execution tools.ExecutionContext
}

type codeContextRead struct {
	// path is the stored form: relative to the workspace when inside it.
	path          string
	data          []byte
	content       []byte
	fileSHA256    string
	contentSHA256 string
}

// store sets the hashes of what was read on entry.
func (r codeContextRead) store(entry *codeContextEntry) {
	entry.FileSHA256, entry.ContentSHA256 = r.fileSHA256, r.contentSHA256
	entry.ContentBytes, entry.HeadSHA256 = int64(len(r.content)), codeContextSHA256(codeContextHead(r.content))
}

// readFile reads the whole file the path names. A failure is a typed item error, and
// reason is the short form a stale entry reports.
func (r codeContextReader) readFile(path string) (data []byte, display string, failure *codeContextItemError, reason string) {
	callID := r.execution.CallID
	target, pf := resolveExistingTargetFailure(path, r.execution.WorkspaceRoot, scopedPolicy(r.settings.Policy, r.execution))
	if !pf.ok() {
		res := pf.result(path)
		reason = "the file can no longer be read here"
		if pf.code == "not_found" {
			reason = "the file no longer exists"
		}
		return nil, "", &codeContextItemError{status: pf.status, code: pf.code, summary: pf.summary, result: &res}, reason
	}
	info, err := os.Lstat(target.openPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			summary := "Could not find " + target.errorPath
			res := tools.ExecutionErrorResult(callID, tools.StatusNotFound, "not_found", summary)
			res.Head = []tools.Information{{Key: "path", Value: path}}
			return nil, "", &codeContextItemError{status: tools.StatusNotFound, code: "not_found", summary: summary, result: &res}, "the file no longer exists"
		}
		return nil, "", &codeContextItemError{status: tools.StatusError, code: "read_failed", summary: target.errorPath + " cannot be read"}, "the file cannot be read"
	}
	if !info.Mode().IsRegular() {
		return nil, "", &codeContextItemError{status: tools.StatusInvalidInput, code: "not_a_file", summary: target.errorPath + " is not a regular file"}, "the path is no longer a regular file"
	}
	tooLarge := &codeContextItemError{
		status:  tools.StatusInvalidInput,
		code:    "file_too_large",
		summary: fmt.Sprintf("%s is larger than max_file_bytes (%d)", target.errorPath, r.settings.MaxFileBytes),
	}
	if info.Size() > r.settings.MaxFileBytes {
		return nil, "", tooLarge, "the file is now larger than max_file_bytes"
	}
	data, _, err = readVerifiedTarget(target, info, r.settings.MaxFileBytes)
	if err != nil {
		if strings.Contains(err.Error(), "past configured limit") {
			return nil, "", tooLarge, "the file is now larger than max_file_bytes"
		}
		return nil, "", &codeContextItemError{status: tools.StatusError, code: "read_failed", summary: target.errorPath + " cannot be read: " + oneLine(err.Error())}, "the file cannot be read"
	}
	return data, target.displayPath, nil, ""
}

// readRange reads lines start..end of path for read and update, refusing a range the
// file does not hold.
func (r codeContextReader) readRange(path string, start, end int64) (codeContextRead, *codeContextItemError) {
	if start < 1 || end < start {
		return codeContextRead{}, &codeContextItemError{status: tools.StatusInvalidInput, code: "invalid_range", summary: "start must be at least 1 and end at least start"}
	}
	if end-start+1 > r.settings.MaxRangeLines {
		return codeContextRead{}, &codeContextItemError{status: tools.StatusInvalidInput, code: "range_too_long", summary: fmt.Sprintf("the range has %d lines; max_range_lines is %d", end-start+1, r.settings.MaxRangeLines)}
	}
	data, display, failure, _ := r.readFile(path)
	if failure != nil {
		return codeContextRead{}, failure
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return codeContextRead{}, &codeContextItemError{status: tools.StatusInvalidInput, code: "not_text", summary: display + " is not a text file"}
	}
	content, lines, ok := codeContextLines(data, start, end)
	if !ok {
		return codeContextRead{}, &codeContextItemError{status: tools.StatusInvalidInput, code: "range_outside_file", summary: fmt.Sprintf("%s has %d lines; the range is %d-%d", display, lines, start, end)}
	}
	return codeContextRead{path: display, data: data, content: content, fileSHA256: codeContextSHA256(data), contentSHA256: codeContextSHA256(content)}, nil
}

// codeContextLines returns the exact bytes of lines start..end (1-based, inclusive),
// line endings included, and the file's line count. A final line without a newline is
// a line; a trailing newline does not start another.
func codeContextLines(data []byte, start, end int64) ([]byte, int64, bool) {
	var line int64 = 1
	from, to := -1, -1
	if start == 1 {
		from = 0
	}
	for index, char := range data {
		if char != '\n' {
			continue
		}
		if line == end {
			to = index + 1
		}
		line++
		if line == start {
			from = index + 1
		}
	}
	lines := line - 1
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines = line
		if end == line {
			to = len(data)
		}
	}
	if from < 0 || to < 0 || end > lines || from > to {
		return nil, lines, false
	}
	return data[from:to], lines, true
}

func codeContextSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func indentCodeContext(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if line != "" {
			lines[index] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

// codeContextToken marks where code starts and ends, so code that contains a marker-like
// line cannot end a block early.
func codeContextToken() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "000000000000"
	}
	return hex.EncodeToString(raw[:])
}
