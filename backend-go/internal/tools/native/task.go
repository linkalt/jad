package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const taskToolID = "native.task"

const taskDescription = "Manage session tasks. {} lists open tasks (newest updated first). Pass items to batch actions atomically."

var taskInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["list","get","add","update","done","delete"],"description":"Inferred when omitted; {} aliases list."},
    "id":{"type":"string","description":"Task id, e.g. T-001."},
    "title":{"type":"string","minLength":1},
    "status":{"type":"string","enum":["todo","in-progress","blocked","done","all"],"description":"all is list-only. List default: not done."},
    "priority":{"type":"string","enum":["low","normal","high","urgent"],"description":"Add default: normal."},
    "tags":{"type":"array","items":{"type":"string"},"description":"[] clears on update."},
    "data_ext":{"type":"object","description":"Extra JSON object; {} clears on update."},
    "filter":{"type":"array","items":{"type":"string"},"description":"List: patterns that must all match id, title, tags, or data_ext keys/values (* and ? glob, else substring)."},
    "limit":{"type":"integer","minimum":1},
    "cursor":{"type":"string","minLength":1,"description":"List: cursor from next."},
    "items":{"type":"array","minItems":1,"items":{"type":"object"},"description":"Batch instead of top-level fields: action objects run in order, all or nothing."}
  },
  "additionalProperties":false
}`)

// taskDescriptionPreP3 and taskInputSchemaPreP3 are the description and schema task had before the
// P3 rewrite (ops and offset): verbatim, frozen copies. A tool definition file copied from that
// version still loads (see requireTaskDefinition); the model is shown the current ones.
const taskDescriptionPreP3 = "Create and maintain session tasks. Pass ops to run several actions in one call."

var taskInputSchemaPreP3 = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["list","get","add","update","done","delete"],"description":"Inferred when omitted."},
    "id":{"type":"string","description":"Task id, e.g. T-001."},
    "title":{"type":"string","minLength":1},
    "status":{"type":"string","enum":["todo","in-progress","blocked","done","all"],"description":"all is a list filter. List default: not done."},
    "priority":{"type":"string","enum":["low","normal","high","urgent"],"description":"Default normal on add."},
    "tags":{"type":"array","items":{"type":"string"},"description":"[] clears on update."},
    "documents":{"type":"array","items":{"type":"string"},"description":"Planning-document paths; [] clears."},
    "tag":{"type":"string","description":"List filter."},
    "q":{"type":"string","description":"List: words found in title, tags or document paths."},
    "limit":{"type":"integer","minimum":1},
    "offset":{"type":"integer","minimum":0,"description":"List: skip this many."},
    "detail":{"type":"boolean","description":"List: add document paths and update time."},
    "ops":{"type":"array","minItems":1,"items":{"type":"object"},"description":"Batch instead of the fields above: objects with the same fields, run in order, all or nothing."}
  },
  "additionalProperties":false
}`)

// taskDescriptionPreT080 and taskInputSchemaPreT080 are the description and schema task had before
// T-080 (detail, documents, tag and q; no data_ext or filter): verbatim, frozen copies. A tool
// definition file copied from that version still loads (see requireTaskDefinition); the model is
// shown the current ones.
const taskDescriptionPreT080 = "Create and maintain session tasks. Pass items to run several actions in one call."

var taskInputSchemaPreT080 = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["list","get","add","update","done","delete"],"description":"Inferred when omitted."},
    "id":{"type":"string","description":"Task id, e.g. T-001."},
    "title":{"type":"string","minLength":1},
    "status":{"type":"string","enum":["todo","in-progress","blocked","done","all"],"description":"all is a list filter. List default: not done."},
    "priority":{"type":"string","enum":["low","normal","high","urgent"],"description":"Default normal on add."},
    "tags":{"type":"array","items":{"type":"string"},"description":"[] clears on update."},
    "documents":{"type":"array","items":{"type":"string"},"description":"Planning-document paths; [] clears."},
    "tag":{"type":"string","description":"List filter."},
    "q":{"type":"string","description":"List: words found in title, tags or document paths."},
    "limit":{"type":"integer","minimum":1},
    "cursor":{"type":"string","minLength":1,"description":"List: page cursor from next."},
    "detail":{"type":"boolean","description":"List: add document paths and update time."},
    "items":{"type":"array","minItems":1,"items":{"type":"object"},"description":"Batch instead of the fields above: objects with the same fields, run in order, all or nothing."}
  },
  "additionalProperties":false
}`)

type taskAction string

const (
	taskActionList   taskAction = "list"
	taskActionGet    taskAction = "get"
	taskActionAdd    taskAction = "add"
	taskActionUpdate taskAction = "update"
	taskActionDone   taskAction = "done"
	taskActionDelete taskAction = "delete"
)

var taskActionAliases = map[string]taskAction{
	"list":     taskActionList,
	"get":      taskActionGet,
	"add":      taskActionAdd,
	"create":   taskActionAdd,
	"new":      taskActionAdd,
	"update":   taskActionUpdate,
	"edit":     taskActionUpdate,
	"done":     taskActionDone,
	"complete": taskActionDone,
	"finish":   taskActionDone,
	"delete":   taskActionDelete,
	"remove":   taskActionDelete,
}

var taskStatusSeparator = regexp.MustCompile(`[ _]+`)
var taskIDTextPattern = regexp.MustCompile(`^T-[0-9]{3,}$`)

// taskRejectedProperties names what replaced a parameter task no longer has, for a validator run
// outside the catalog (the catalog ignores an unknown property and names it in ignored).
var taskRejectedProperties = map[string]string{
	"detail":    "detail was removed; list always shows the update time and data_ext",
	"documents": "documents was removed; keep such data in data_ext",
	"tag":       "tag was removed; use filter",
	"q":         "q was removed; use filter",
}

// NewTaskTool binds task policy to a persistent task store.
func NewTaskTool(settings sessionfs.NativeTaskSettings, store *TaskStore) (tools.Tool, error) {
	validator, err := tools.CompileSchema(taskInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native task schema: %w", err)
	}
	if store == nil {
		store = NewTaskStore(settings.StorageDir)
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          taskToolID,
			Source:      "native",
			Name:        "task",
			Description: taskDescription,
			InputSchema: append(json.RawMessage(nil), taskInputSchema...),
		},
		Validator:          validator,
		ExampleOperation:   json.RawMessage(`{"title":"Plan the next change"}`),
		NormalizeArguments: normalizeTaskArguments,
		RejectedProperties: taskRejectedProperties,
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return executeNativeTask(ctx, arguments, execution, settings, store)
		},
	}, nil
}

// normalizeTaskArguments takes ops as items (I5) and normalizes the call, or each item of a
// batch. A call that sends items or ops (both, when they differ, for the schema to refuse)
// infers no action.
func normalizeTaskArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "items", "ops")
	_, hasItems := normalized["items"]
	_, hasOps := normalized["ops"]
	normalized = normalizeTaskFields(normalized, !hasItems && !hasOps)
	if items, ok := normalized["items"].([]any); ok {
		// Each item is a call of its own: it is normalized the way a flat call is, so an
		// alias or an omitted action means the same in a batch.
		batch := make([]any, len(items))
		for index, item := range items {
			batch[index] = item
			if fields, ok := item.(map[string]any); ok {
				batch[index] = normalizeTaskFields(fields, true)
			}
		}
		normalized["items"] = batch
	}
	return normalized
}

// normalizeTaskID turns the spellings of a task number a model may write (1, T-1, t1,
// T-001) into the canonical T-001. Anything else is only trimmed and upper-cased, so a
// value that is not a positive task number stays invalid for the task action to refuse.
// Normalizing twice gives the same id, because %03d of a number reads back as that number.
func normalizeTaskID(id string) string {
	id = strings.ToUpper(strings.TrimSpace(id))
	digits := id
	if strings.HasPrefix(id, "T") {
		digits = strings.TrimPrefix(strings.TrimPrefix(id, "T"), "-")
	}
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return id
	}
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || number < 1 || number > maxSafeTaskID {
		return id
	}
	return fmt.Sprintf("T-%03d", number)
}

// normalizeTaskFields normalizes the fields of one call or of one batch item. A call that has
// items infers no action, so items stays the only field of a valid batch.
func normalizeTaskFields(arguments map[string]any, inferAction bool) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "action", "operation", "op")
	if _, hasID := normalized["id"]; !hasID {
		if taskID, exists := arguments["taskId"]; exists {
			normalized["id"] = taskID
		}
	}
	if _, hasLimit := normalized["limit"]; !hasLimit {
		if maxItems, exists := arguments["maxItems"]; exists {
			normalized["limit"] = maxItems
		}
	}
	delete(normalized, "taskId")
	delete(normalized, "maxItems")

	if action, ok := normalized["action"].(string); ok {
		raw := strings.ToLower(strings.TrimSpace(action))
		var compact strings.Builder
		for _, r := range raw {
			if r != ' ' && r != '_' && r != '-' {
				compact.WriteRune(r)
			}
		}
		key := compact.String()
		if mapped, exists := taskActionAliases[key]; exists {
			normalized["action"] = string(mapped)
		} else if key != "" {
			normalized["action"] = key
		}
	}
	if id, ok := normalized["id"].(string); ok {
		normalized["id"] = normalizeTaskID(id)
	}
	if title, ok := normalized["title"].(string); ok {
		normalized["title"] = strings.TrimSpace(title)
	}
	if status, ok := normalized["status"].(string); ok {
		status = strings.ToLower(strings.TrimSpace(status))
		status = taskStatusSeparator.ReplaceAllString(status, "-")
		switch status {
		case "inprogress":
			status = "in-progress"
		case "complete", "completed":
			status = "done"
		}
		normalized["status"] = status
	}
	if priority, ok := normalized["priority"].(string); ok {
		normalized["priority"] = strings.ToLower(strings.TrimSpace(priority))
	}
	if tags, exists := normalized["tags"]; exists {
		normalized["tags"] = normalizeTaskArray(tags)
	}
	tools.NormalizeIntMin(normalized, "limit", 1)
	normalizeTaskOffset(normalized)
	if cursor, ok := normalized["cursor"].(string); ok {
		normalized["cursor"] = strings.TrimSpace(cursor)
	}
	if _, exists := normalized["action"]; !exists && inferAction {
		id, isString := normalized["id"].(string)
		hasID := isString && len(id) > 0
		_, hasTitle := normalized["title"]
		hasPatch := false
		for _, key := range []string{"title", "status", "priority", "tags", "data_ext"} {
			if _, exists := normalized[key]; exists {
				hasPatch = true
				break
			}
		}
		switch {
		case hasID && hasPatch:
			normalized["action"] = string(taskActionUpdate)
		case hasID:
			normalized["action"] = string(taskActionGet)
		case hasTitle:
			normalized["action"] = string(taskActionAdd)
		default:
			normalized["action"] = string(taskActionList)
		}
	}
	return normalized
}

// normalizeTaskOffset turns a list offset (I2), clamped to 0, into the page cursor that
// replaced it. An offset next to an equal cursor is dropped; one next to a different cursor,
// or one that is not a whole number, is kept for the schema or the list check to refuse.
func normalizeTaskOffset(normalized map[string]any) {
	if _, hasOffset := normalized["offset"]; !hasOffset {
		return
	}
	tools.NormalizeIntMin(normalized, "offset", 0)
	offset, ok := tools.SafeInteger(normalized["offset"])
	if !ok || offset < 0 {
		return
	}
	encoded := strconv.FormatInt(offset, 10)
	existing, hasCursor := normalized["cursor"]
	if !hasCursor {
		normalized["cursor"] = encoded
		delete(normalized, "offset")
		return
	}
	if cursor, ok := existing.(string); ok && strings.TrimSpace(cursor) == encoded {
		delete(normalized, "offset")
	}
}

// encodeTaskOffsetCursor is the page cursor of a list offset: the offset in base 10.
func encodeTaskOffsetCursor(offset int) string {
	return strconv.Itoa(offset)
}

// decodeTaskOffsetCursor reads a page cursor back into its offset. Only a string of ASCII
// digits naming a safe integer is a cursor; signs, fractions and empty text are not.
func decodeTaskOffsetCursor(raw any) (int64, bool) {
	text, ok := raw.(string)
	if !ok {
		return 0, false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	offset, err := strconv.ParseInt(text, 10, 64)
	if err != nil || offset < 0 || offset > 9_007_199_254_740_991 {
		return 0, false
	}
	return offset, true
}

func normalizeTaskArray(value any) any {
	items, ok := value.([]any)
	if !ok {
		return value
	}
	seen := make(map[string]struct{}, len(items))
	result := make([]any, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			result = append(result, item)
			continue
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		text = strings.ToLower(text)
		if _, exists := seen[text]; exists {
			continue
		}
		seen[text] = struct{}{}
		result = append(result, text)
	}
	return result
}

func executeNativeTask(
	ctx context.Context,
	arguments map[string]any,
	execution tools.ExecutionContext,
	settings sessionfs.NativeTaskSettings,
	store *TaskStore,
) (tools.Result, error) {
	_ = ctx
	if store == nil {
		res := tools.ExecutionErrorResult(execution.CallID, tools.StatusError, "task_store_unavailable", "The task store is not available")
		res.Msg = "The task store is not available"
		return res, nil
	}
	_, hasItems := arguments["items"]
	_, hasOps := arguments["ops"]
	if hasItems || hasOps {
		return executeTaskBatch(arguments, execution, settings, store)
	}
	call, failure := parseTaskCall(arguments, settings)
	if failure != nil {
		return taskFailure(execution.CallID, failure.code, failure.summary), nil
	}
	op := call.op
	outcome, err := store.Apply([]TaskOp{op}, settings)
	result, found, err := oneTaskResult(outcome, err)
	if err != nil {
		return taskStorageError(execution.CallID, err), nil
	}
	if !found {
		return taskNotFound(execution.CallID, op.ID, outcome.Miss), nil
	}
	switch op.Action {
	case taskActionList:
		return renderTaskList(result.List, op.Filter, arguments["limit"] != nil, settings), nil
	case taskActionDelete:
		return tools.Result{
			Head: []tools.Information{{Key: "id", Value: op.ID}},
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}, nil
	default:
		return renderTask(execution.CallID, op.Action, result.Task), nil
	}
}

// taskCall is one validated call of the task tool, a flat call or one op of a batch.
type taskCall struct {
	op TaskOp
}

// taskCallFailure is a rule a call breaks, as the error code and summary the model reads.
type taskCallFailure struct {
	code    string
	summary string
}

// parseTaskCall checks one call against every rule of its action and builds the store
// operation. The rules are not in the schema (a flat schema cannot say them for the ops
// of a batch), so this is the one place that enforces them.
func parseTaskCall(arguments map[string]any, settings sessionfs.NativeTaskSettings) (taskCall, *taskCallFailure) {
	fail := func(code, summary string) (taskCall, *taskCallFailure) {
		return taskCall{}, &taskCallFailure{code: code, summary: summary}
	}
	action, valid := taskActionFor(arguments)
	if !valid {
		return fail("invalid_action", "Task action is invalid")
	}
	id := taskText(arguments["id"])
	if id != "" {
		id = normalizeTaskID(id)
	}
	taskStatus, hasTaskStatus := taskStatusValue(arguments["status"])
	taskPriority, hasTaskPriority := taskPriorityValue(arguments["priority"])
	title, hasTitle := taskString(arguments["title"])
	if hasTitle {
		title = strings.TrimSpace(title)
	}
	tags, hasTags := taskStringArray(arguments["tags"], settings.MaxTags, settings.MaxTagChars)

	if hasTitle && !validTaskText(title, settings.MaxTitleChars) {
		return fail("invalid_title", "Task title is empty or exceeds the configured length")
	}
	if _, exists := arguments["tags"]; exists && !hasTags {
		return fail("invalid_tags", "Task tags exceed the configured limits or contain empty values")
	}

	switch action {
	case taskActionList:
		if !taskNoExtra(arguments, "action", "status", "priority", "filter", "limit", "cursor") {
			return fail("invalid_list", "List accepts only status, priority, filter, limit, and cursor")
		}
		if _, exists := arguments["status"]; exists && arguments["status"] != "all" && !hasTaskStatus {
			return fail("invalid_status", "Task status is invalid")
		}
		if _, exists := arguments["priority"]; exists && !hasTaskPriority {
			return fail("invalid_priority", "Task priority is invalid")
		}
		patterns, refusal := taskFilterArgument(arguments, settings)
		if refusal != "" {
			return fail("invalid_list", refusal)
		}
		offset := int64(0)
		if raw, exists := arguments["cursor"]; exists {
			value, ok := decodeTaskOffsetCursor(raw)
			if !ok {
				return fail("invalid_list", "List cursor must be a valid page cursor")
			}
			offset = value
		}
		limit := int(settings.ListLimit)
		if requested, ok := safeInteger(arguments["limit"]); ok {
			limit = int(requested)
		}
		if limit < 1 {
			limit = 1
		}
		if int64(limit) > settings.MaxListLimit {
			limit = int(settings.MaxListLimit)
		}
		filter := TaskListFilter{Limit: limit, Offset: int(min(offset, math.MaxInt32))}
		if arguments["status"] == "all" {
			filter.Status = "all"
		} else if hasTaskStatus {
			filter.Status = string(taskStatus)
		}
		if hasTaskPriority {
			filter.Priority = taskPriority
		}
		filter.Filter = patterns
		return taskCall{op: TaskOp{Action: action, Filter: filter}}, nil

	case taskActionAdd:
		if !taskNoExtra(arguments, "action", "title", "status", "priority", "tags", "data_ext") {
			return fail("invalid_add", "Add accepts title, todo or in-progress status, priority, tags, and data_ext")
		}
		if !hasTitle || title == "" {
			return fail("missing_title", "Add requires a title")
		}
		if _, exists := arguments["status"]; exists && (!hasTaskStatus || (taskStatus != TaskTodo && taskStatus != TaskInProgress)) {
			return fail("invalid_creation_status", "New tasks must be todo or in-progress")
		}
		if _, exists := arguments["priority"]; exists && !hasTaskPriority {
			return fail("invalid_priority", "Task priority is invalid")
		}
		if !hasTaskStatus {
			taskStatus = TaskTodo
		}
		if !hasTaskPriority {
			taskPriority = TaskPriorityNormal
		}
		if !hasTags {
			tags = []string{}
		}
		dataExt, hasDataExt, refusal := taskDataExtArgument(arguments, settings)
		if refusal != "" {
			return fail("invalid_data_ext", refusal)
		}
		input := TaskInput{Title: title, Status: taskStatus, Priority: taskPriority, Tags: tags}
		if hasDataExt {
			input.DataExt = dataExt
		}
		return taskCall{op: TaskOp{Action: action, Input: input}}, nil

	default:
		if id == "" {
			return fail("missing_task_id", "This task action requires an id")
		}
		if !taskIDTextPattern.MatchString(id) {
			return fail("invalid_task_id", "Task id is invalid")
		}
		switch action {
		case taskActionGet:
			if !taskNoExtra(arguments, "action", "id") {
				return fail("invalid_get", "Get accepts only an id")
			}
			return taskCall{op: TaskOp{Action: action, ID: id}}, nil

		case taskActionDelete:
			if !taskNoExtra(arguments, "action", "id") {
				return fail("invalid_delete", "Delete requires exactly an id")
			}
			return taskCall{op: TaskOp{Action: action, ID: id}}, nil

		case taskActionDone:
			if !taskNoExtra(arguments, "action", "id") {
				return fail("invalid_done", "Done requires exactly an id")
			}
			return taskCall{op: TaskOp{Action: action, ID: id}}, nil

		case taskActionUpdate:
			if !taskNoExtra(arguments, "action", "id", "title", "status", "priority", "tags", "data_ext") {
				return fail("invalid_update", "Update accepts title, status, priority, tags, and data_ext")
			}
			if _, exists := arguments["status"]; exists && !hasTaskStatus {
				return fail("invalid_status", "Task status is invalid")
			}
			if _, exists := arguments["priority"]; exists && !hasTaskPriority {
				return fail("invalid_priority", "Task priority is invalid")
			}
			dataExt, hasDataExt, refusal := taskDataExtArgument(arguments, settings)
			if refusal != "" {
				return fail("invalid_data_ext", refusal)
			}
			patch := TaskPatch{}
			if hasTitle {
				patch.Title = &title
			}
			if hasTaskStatus {
				patch.Status = &taskStatus
			}
			if hasTaskPriority {
				patch.Priority = &taskPriority
			}
			if hasTags {
				patch.Tags = &tags
			}
			if hasDataExt {
				// An empty object stays a non-nil map: it clears data_ext, while an omitted
				// data_ext leaves the patch nil and keeps it.
				patch.DataExt = dataExt
			}
			if !hasTitle && !hasTaskStatus && !hasTaskPriority && !hasTags && !hasDataExt {
				return fail("missing_update", "Update needs a title, status, priority, tags, or data_ext")
			}
			return taskCall{op: TaskOp{Action: action, ID: id, Patch: patch}}, nil
		}
	}
	return fail("invalid_action", "Task action is invalid")
}

// taskListLineV2 formats one task line for v2 list output: the native fields, the update
// time, and the compact data_ext when the task has one.
func taskListLineV2(task TaskRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s %s", task.ID, task.Status, task.Priority, task.Title)
	for _, tag := range task.Tags {
		b.WriteString(" #")
		b.WriteString(tag)
	}
	if task.UpdatedAt != "" {
		b.WriteString(" updated:")
		b.WriteString(task.UpdatedAt)
	}
	if len(task.DataExt) > 0 {
		// A stored data_ext holds only decoded JSON values, so it always encodes.
		if raw, err := tools.MarshalJSON(task.DataExt); err == nil {
			b.WriteString(" data_ext:")
			b.Write(raw)
		}
	}
	return b.String()
}

// renderTaskList is the result of a flat list call: the lines that fit max_list_bytes,
// and, when matches remain (cut by the limit or by the bytes), has_more / next and the
// offset of the next page (v2: as a page cursor). The first line is always shown, even when it
// alone is over the budget, so next_offset / next.cursor always moves past it and paging cannot
// stall.
func renderTaskList(listed TaskListResult, filter TaskListFilter, hasLimit bool, settings sessionfs.NativeTaskSettings) tools.Result {
	offset := filter.Offset
	v2Lines := make([]string, 0, len(listed.Tasks))
	v2Bytes := 0
	for _, task := range listed.Tasks {
		line := taskListLineV2(task)
		nextBytes := v2Bytes + len(line)
		if len(v2Lines) > 0 {
			nextBytes++
		}
		if len(v2Lines) > 0 && int64(nextBytes) > settings.MaxListBytes {
			break
		}
		v2Lines = append(v2Lines, line)
		v2Bytes = nextBytes
	}
	var head []tools.Information
	if offset+len(v2Lines) < listed.Total {
		next := map[string]any{
			"action": "list",
			"cursor": encodeTaskOffsetCursor(offset + len(v2Lines)),
		}
		if filter.Status != "" {
			next["status"] = filter.Status
		}
		if filter.Priority != "" {
			next["priority"] = string(filter.Priority)
		}
		if len(filter.Filter) > 0 {
			next["filter"] = filter.Filter
		}
		if hasLimit {
			next["limit"] = filter.Limit
		}
		head = []tools.Information{{Key: "next", Value: next}}
	}
	return tools.Result{
		Head: head,
		Body: strings.Join(v2Lines, "\n"),
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}

func taskActionFor(arguments map[string]any) (taskAction, bool) {
	value, ok := arguments["action"].(string)
	if !ok {
		return "", false
	}
	action := taskAction(value)
	switch action {
	case taskActionList, taskActionGet, taskActionAdd, taskActionUpdate, taskActionDone, taskActionDelete:
		return action, true
	default:
		return "", false
	}
}

func taskStatusValue(value any) (TaskStatus, bool) {
	status, ok := value.(string)
	if !ok {
		return "", false
	}
	value = TaskStatus(status)
	switch value {
	case TaskTodo, TaskInProgress, TaskBlocked, TaskDone:
		return value.(TaskStatus), true
	default:
		return "", false
	}
}

func taskPriorityValue(value any) (TaskPriority, bool) {
	priority, ok := value.(string)
	if !ok {
		return "", false
	}
	result := TaskPriority(priority)
	switch result {
	case TaskPriorityLow, TaskPriorityNormal, TaskPriorityHigh, TaskPriorityUrgent:
		return result, true
	default:
		return "", false
	}
}

func taskText(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

func taskString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func validTaskText(value string, maximum int64) bool {
	return strings.TrimSpace(value) != "" && int64(len(utf16.Encode([]rune(value)))) <= maximum
}

func taskStringArray(value any, maximumItems, maximumChars int64) ([]string, bool) {
	items, ok := value.([]any)
	if !ok || int64(len(items)) > maximumItems {
		return nil, false
	}
	values := make([]string, len(items))
	for index, item := range items {
		text, ok := item.(string)
		if !ok || !validTaskText(text, maximumChars) {
			return nil, false
		}
		values[index] = text
	}
	return values, true
}

// taskMaxDataExtBytes and the three limits after it are the settings, or their defaults for
// settings built by hand without them.
func taskMaxDataExtBytes(settings sessionfs.NativeTaskSettings) int64 {
	if settings.MaxDataExtBytes <= 0 {
		return sessionfs.DefaultNativeTaskMaxDataExtBytes
	}
	return settings.MaxDataExtBytes
}

func taskMaxDataExtDepth(settings sessionfs.NativeTaskSettings) int64 {
	if settings.MaxDataExtDepth <= 0 {
		return sessionfs.DefaultNativeTaskMaxDataExtDepth
	}
	return settings.MaxDataExtDepth
}

func taskMaxFilterPatterns(settings sessionfs.NativeTaskSettings) int64 {
	if settings.MaxFilterPatterns <= 0 {
		return sessionfs.DefaultNativeTaskMaxFilterPatterns
	}
	return settings.MaxFilterPatterns
}

func taskMaxFilterBytes(settings sessionfs.NativeTaskSettings) int64 {
	if settings.MaxFilterBytes <= 0 {
		return sessionfs.DefaultNativeTaskMaxFilterBytes
	}
	return settings.MaxFilterBytes
}

// taskDataExtArgument reads data_ext of an add or update call. present is false when the key is
// absent. The value must be a JSON object within the configured bytes and depth; it is
// re-decoded with exact numbers, so what is stored is the single-line JSON the model sent. An
// empty object is returned as a non-nil empty map. refusal is the message of the refusal.
func taskDataExtArgument(arguments map[string]any, settings sessionfs.NativeTaskSettings) (dataExt map[string]any, present bool, refusal string) {
	value, present := arguments["data_ext"]
	if !present {
		return nil, false, ""
	}
	maxBytes, maxDepth := taskMaxDataExtBytes(settings), taskMaxDataExtDepth(settings)
	refusal = fmt.Sprintf("Task data_ext must be a JSON object of at most %d bytes and depth %d", maxBytes, maxDepth)
	object, isObject := value.(map[string]any)
	if !isObject {
		return nil, true, refusal
	}
	raw, err := tools.MarshalJSON(object)
	if err != nil {
		return nil, true, refusal
	}
	size, err := tools.DraftJSONBytes(raw)
	if err != nil || size > maxBytes {
		return nil, true, refusal
	}
	depth, err := tools.DraftJSONDepth(raw)
	if err != nil || depth > maxDepth {
		return nil, true, refusal
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoded := map[string]any{}
	if err := decoder.Decode(&decoded); err != nil || decoded == nil {
		return nil, true, refusal
	}
	return decoded, true, ""
}

// taskFilterArgument reads the filter of a list call: an array of non-blank strings, trimmed,
// within the configured count and total bytes. An empty array restricts nothing and is
// returned as nil. refusal is the message of the refusal.
func taskFilterArgument(arguments map[string]any, settings sessionfs.NativeTaskSettings) (patterns []string, refusal string) {
	value, present := arguments["filter"]
	if !present {
		return nil, ""
	}
	items, isList := value.([]any)
	if !isList {
		return nil, "List filter must be an array of strings"
	}
	if int64(len(items)) > taskMaxFilterPatterns(settings) {
		return nil, fmt.Sprintf("List filter holds at most %d patterns", taskMaxFilterPatterns(settings))
	}
	total := int64(0)
	for _, item := range items {
		text, isText := item.(string)
		if !isText {
			return nil, "List filter must be an array of strings"
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, "List filter patterns must not be blank"
		}
		total += int64(len(text))
		patterns = append(patterns, text)
	}
	if total > taskMaxFilterBytes(settings) {
		return nil, fmt.Sprintf("List filter patterns total at most %d bytes", taskMaxFilterBytes(settings))
	}
	return patterns, ""
}

func taskNoExtra(arguments map[string]any, allowed ...string) bool {
	for key := range arguments {
		found := false
		for _, candidate := range allowed {
			if key == candidate {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func taskFailure(callID, code, summary string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, code, summary)
	res.Msg = summary
	return res
}

// taskNotFound lists the ids of the tasks that are not done, so the agent can pick one
// instead of guessing. The store read them where the lookup failed.
func taskNotFound(callID, id string, miss *TaskMiss) tools.Result {
	information := []tools.Information{{Key: "task_id", Value: id}}
	if openIDs := taskOpenIDs(miss); openIDs != "" {
		information = append(information, tools.Information{Key: "open_ids", Value: openIDs})
	}
	res := tools.ExecutionErrorResult(callID, tools.StatusNotFound, "task_not_found", "No task has that id", information...)
	if miss != nil && len(miss.OpenIDs) > 0 {
		res.Fix = map[string]any{"one_of": miss.OpenIDs}
	}
	return res
}

// taskOpenIDs is the open_ids value: the ids, then how many more are not listed.
func taskOpenIDs(miss *TaskMiss) string {
	if miss == nil || len(miss.OpenIDs) == 0 {
		return ""
	}
	text := strings.Join(miss.OpenIDs, ", ")
	if more := miss.OpenTotal - len(miss.OpenIDs); more > 0 {
		text += fmt.Sprintf(" (+%d more)", more)
	}
	return text
}

func taskStorageError(callID string, err error) tools.Result {
	code, msg := "task_operation_failed", err.Error()
	var storageError *TaskStoreError
	if errors.As(err, &storageError) {
		code, msg = "task_storage_error", storageError.Error()
	}
	res := tools.ExecutionErrorResult(callID, tools.StatusError, code, msg)
	res.Msg = msg
	return res
}

type taskGetV2 struct {
	ID       string         `json:"id"`
	Status   TaskStatus     `json:"status"`
	Priority TaskPriority   `json:"priority"`
	Title    string         `json:"title"`
	Tags     []string       `json:"tags,omitempty"`
	DataExt  map[string]any `json:"data_ext,omitempty"`
	Updated  string         `json:"updated,omitempty"`
}

func marshalTaskGetV2(task TaskRecord) (string, error) {
	raw, err := tools.MarshalJSON(taskGetV2{
		ID:       task.ID,
		Status:   task.Status,
		Priority: task.Priority,
		Title:    task.Title,
		Tags:     task.Tags,
		DataExt:  task.DataExt,
		Updated:  task.UpdatedAt,
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func taskRenderFailed(callID string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusError, "tool_output_failed", "The task result could not be rendered")
	res.Msg = "The task result could not be rendered"
	return res
}

func renderTask(callID string, action taskAction, task TaskRecord) tools.Result {
	if action == taskActionGet {
		body, err := marshalTaskGetV2(task)
		if err != nil {
			return taskRenderFailed(callID)
		}
		return tools.Result{
			Body: body,
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}
	}
	return tools.Result{
		Head: []tools.Information{{Key: "id", Value: task.ID}},
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}

func pluralSuffix(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

// TaskStateContext is a bounded snapshot of the configured session tasks.
type TaskStateContext struct {
	Items   []TaskStateContextItem `json:"items"`
	HasMore bool                   `json:"has_more"`
	// Counts, set in summary mode, holds one entry per configured status that has
	// tasks; Items then lists only the detail statuses.
	Counts        []TaskStateContextCount `json:"counts,omitempty"`
	OmittedCounts int                     `json:"omitted_counts,omitempty"`
}

type TaskStateContextCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// TaskStateContextItem is the compact subset included in state-context snapshots.
type TaskStateContextItem struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	Status    TaskStatus   `json:"status"`
	Priority  TaskPriority `json:"priority"`
	Tags      []string     `json:"tags"`
	UpdatedAt string       `json:"updated_at"`
}

func CollectTaskStateContext(source TaskStateSource, settings sessionfs.NativeTaskStateContextSettings) (*TaskStateContext, error) {
	if source == nil {
		return nil, fmt.Errorf("task statecontext store is not available")
	}
	statuses := make([]TaskStatus, 0, len(settings.Statuses))
	for _, status := range settings.Statuses {
		statuses = append(statuses, TaskStatus(status))
	}
	if settings.Mode == sessionfs.NativeStateContextModeSummary {
		return collectTaskSummary(source, settings, statuses)
	}
	listed, err := source.List(TaskListFilter{Statuses: statuses, Limit: int(settings.Limit)})
	if err != nil {
		return nil, err
	}
	items := make([]TaskStateContextItem, 0, len(listed.Tasks))
	for _, task := range listed.Tasks {
		items = append(items, taskStateContextItem(task))
	}
	return &TaskStateContext{Items: items, HasMore: listed.HasMore}, nil
}

func taskStateContextItem(task TaskRecord) TaskStateContextItem {
	return TaskStateContextItem{ID: task.ID, Title: task.Title, Status: task.Status, Priority: task.Priority, Tags: append([]string{}, task.Tags...), UpdatedAt: task.UpdatedAt}
}

// collectTaskSummary reads every configured task once, so the counts and the listed
// detail tasks agree.
func collectTaskSummary(source TaskStateSource, settings sessionfs.NativeTaskStateContextSettings, statuses []TaskStatus) (*TaskStateContext, error) {
	listed, err := source.List(TaskListFilter{Statuses: statuses, Limit: math.MaxInt32})
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(listed.Tasks))
	items := make([]TaskStateContextItem, 0)
	hasMore := false
	for _, task := range listed.Tasks {
		values = append(values, string(task.Status))
		if !slices.Contains(settings.DetailStatuses, string(task.Status)) {
			continue
		}
		if len(items) >= int(settings.Limit) {
			hasMore = true
			continue
		}
		items = append(items, taskStateContextItem(task))
	}
	counts := make([]TaskStateContextCount, 0)
	for _, count := range countStates(settings.Statuses, values) {
		counts = append(counts, TaskStateContextCount{Status: count.State, Count: count.Count})
	}
	return &TaskStateContext{Items: items, HasMore: hasMore, Counts: counts}, nil
}

func (state *TaskStateContext) StateContextItemCount() int {
	if state == nil {
		return 0
	}
	return len(state.Items) + len(state.Counts)
}

func (state *TaskStateContext) TrimStateContextItem() bool {
	if state == nil {
		return false
	}
	if len(state.Items) > 0 {
		state.Items = state.Items[:len(state.Items)-1]
		state.HasMore = true
		return true
	}
	if len(state.Counts) > 0 {
		state.Counts = state.Counts[:len(state.Counts)-1]
		state.OmittedCounts++
		return true
	}
	return false
}
