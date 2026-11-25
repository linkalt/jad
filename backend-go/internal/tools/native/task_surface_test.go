package native

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// taskIDsOf is the ids of the lines of a flat list body, in order.
func taskIDsOf(body string) []string {
	var ids []string
	for _, line := range strings.Split(body, "\n") {
		if line != "" {
			ids = append(ids, strings.SplitN(line, " ", 2)[0])
		}
	}
	return ids
}

func TestTaskSchemaHasDataExtAndFilterNotTheRemovedParameters(t *testing.T) {
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(taskInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"detail", "documents", "tag", "q"} {
		if _, exists := schema.Properties[removed]; exists {
			t.Errorf("schema still has %s", removed)
		}
		if strings.Contains(taskDescription, removed+" ") {
			t.Errorf("description names %s", removed)
		}
	}
	if schema.Properties["data_ext"]["type"] != "object" {
		t.Errorf("data_ext = %v", schema.Properties["data_ext"])
	}
	filter := schema.Properties["filter"]
	if filter["type"] != "array" || !reflect.DeepEqual(filter["items"], map[string]any{"type": "string"}) {
		t.Errorf("filter = %v", filter)
	}
	tool, err := NewTaskTool(taskTestSettings(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	// A validator run outside the catalog (a hook rewrite) names what replaced a removed key.
	for _, removed := range []string{"detail", "documents", "tag", "q"} {
		if tool.RejectedProperties[removed] == "" {
			t.Errorf("no hint for removed %s", removed)
		}
		issues, err := tool.Validator.Validate([]byte(`{"` + removed + `":1}`))
		if err != nil || len(issues) == 0 {
			t.Fatalf("%s validates: issues %v, error %v", removed, issues, err)
		}
		lines := tools.DescribeArgumentIssues(tools.ApplyArgumentIssueHints(issues, tool.RejectedProperties))
		if !strings.Contains(strings.Join(lines, "\n"), tool.RejectedProperties[removed]) {
			t.Errorf("%s hint missing from %v", removed, lines)
		}
	}
}

func TestTaskRemovedParametersAreNamedOrRefused(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 0)
	callTaskCatalog(t, tool, map[string]any{"title": "kept", "tags": []string{"a"}})

	// A flat call: the catalog drops an unknown key and names it; the call goes on without it.
	output, meta := callTaskCatalog(t, tool, map[string]any{"action": "list", "tag": "zzz", "q": "zzz", "detail": true})
	head, body := parseTaskV2Output(t, output)
	ignored, _ := head["ignored"].([]any)
	if meta == nil || !meta.OK || len(ignored) != 3 || !strings.HasPrefix(body, "T-001 todo normal kept #a") {
		t.Fatalf("flat list with removed keys: meta %+v\n%s", meta, output)
	}
	// Dropping the only field of an update leaves no update.
	output, _ = callTaskCatalog(t, tool, map[string]any{"action": "update", "id": "T-001", "documents": []string{"a.md"}})
	if head, _ := parseTaskV2Output(t, output); head["error"] != "missing_update" || !strings.Contains(fmt.Sprint(head["msg"]), "data_ext") {
		t.Fatalf("update with only a removed key:\n%s", output)
	}

	// In a batch no key is dropped: the item is refused by name of its action.
	for _, test := range []struct {
		item map[string]any
		code string
	}{
		{map[string]any{"action": "list", "q": "x"}, "invalid_list"},
		{map[string]any{"action": "list", "tag": "x"}, "invalid_list"},
		{map[string]any{"action": "list", "detail": true}, "invalid_list"},
		{map[string]any{"action": "add", "title": "x", "documents": []any{"a.md"}}, "invalid_add"},
		{map[string]any{"action": "update", "id": "T-001", "documents": []any{"a.md"}}, "invalid_update"},
		{map[string]any{"action": "get", "id": "T-001", "detail": true}, "invalid_get"},
	} {
		output, _ := callTaskCatalog(t, tool, map[string]any{"items": []any{test.item}})
		if head, _ := parseTaskV2Output(t, output); head["error"] != "batch_failed" || head["op_code"] != test.code {
			t.Errorf("batch item %v:\n%s", test.item, output)
		}
	}
}

func TestTaskDataExtRoundTripThroughTheTool(t *testing.T) {
	tool, store, settings := newTaskResultTestTool(t, 0)
	// Exact numbers and nesting survive add, get, list and the file.
	data := `{"big":12345678901234567890,"price":1.50,"exp":1e3,"nested":{"list":[1,{"k":"v"}],"flag":true,"none":null},"text":"<&>"}`
	rawArguments := `{"title":"with data","priority":"high","tags":["x"],"data_ext":` + data + `}`
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "c1", "name": "task", "arguments": rawArguments})
	added, err := catalog.ExecuteFunctionCall(t.Context(), call, tools.ExecutionContext{})
	if err != nil || !strings.Contains(string(added), `T-001`) {
		t.Fatalf("add = %s, error %v", added, err)
	}
	stored := string(taskFileBytes(t, settings.StorageDir))
	if !strings.Contains(stored, `"big":12345678901234567890`) || !strings.Contains(stored, `"price":1.50`) || strings.Count(stored, "\n") != 1 {
		t.Fatalf("stored data_ext lost exact numbers or is not one line:\n%s", stored)
	}
	got, _ := callTaskCatalog(t, tool, map[string]any{"id": "T-001"})
	_, body := parseTaskV2Output(t, got)
	for _, fragment := range []string{`"big":12345678901234567890`, `"price":1.50`, `"nested":{"flag":true,"list":[1,{"k":"v"}],"none":null}`, `"text":"<&>"`, `"updated":"`, `"priority":"high"`} {
		if !strings.Contains(body, fragment) {
			t.Errorf("get lacks %s:\n%s", fragment, body)
		}
	}
	listed, _ := callTaskCatalog(t, tool, map[string]any{})
	if !strings.Contains(listed, ` data_ext:{"big":12345678901234567890,`) || strings.Count(listed, "\n") != 1 {
		t.Errorf("list line lacks compact data_ext:\n%s", listed)
	}

	// Omitted data_ext keeps it, native fields change around it.
	callTaskCatalog(t, tool, map[string]any{"id": "T-001", "status": "in-progress", "tags": []string{"y"}})
	task, _, err := store.Get("T-001")
	if err != nil || task.Status != TaskInProgress || !reflect.DeepEqual(task.Tags, []string{"y"}) || len(task.DataExt) != 5 {
		t.Fatalf("after native update: %+v, error %v", task, err)
	}
	// A key makes the call an update; the value replaces the whole object.
	output, _ := callTaskCatalog(t, tool, map[string]any{"id": "T-001", "data_ext": map[string]any{"only": 1}})
	if head, _ := parseTaskV2Output(t, output); head["id"] != "T-001" {
		t.Fatalf("data_ext-only update:\n%s", output)
	}
	task, _, _ = store.Get("T-001")
	if len(task.DataExt) != 1 || task.DataExt["only"] != json.Number("1") || task.Status != TaskInProgress {
		t.Fatalf("after replace: %+v", task)
	}
	// {} clears it, and the key is gone from the file and the output.
	callTaskCatalog(t, tool, map[string]any{"id": "T-001", "data_ext": map[string]any{}})
	task, _, _ = store.Get("T-001")
	if task.DataExt != nil || strings.Contains(string(taskFileBytes(t, settings.StorageDir)), "data_ext") {
		t.Fatalf("after clear: %+v\n%s", task, taskFileBytes(t, settings.StorageDir))
	}
	got, _ = callTaskCatalog(t, tool, map[string]any{"id": "T-001"})
	if strings.Contains(got, "data_ext") {
		t.Fatalf("cleared task still shows data_ext:\n%s", got)
	}
	// An add with {} stores none, and a batch carries data_ext the same way.
	callTaskCatalog(t, tool, map[string]any{"title": "empty", "data_ext": map[string]any{}})
	callTaskCatalog(t, tool, map[string]any{"items": []any{
		map[string]any{"title": "batched", "data_ext": map[string]any{"b": []any{1, 2}}},
		map[string]any{"id": "T-002", "data_ext": map[string]any{"c": "d"}},
	}})
	second, _, _ := store.Get("T-002")
	third, _, _ := store.Get("T-003")
	if !reflect.DeepEqual(second.DataExt, map[string]any{"c": "d"}) || len(third.DataExt) != 1 {
		t.Fatalf("batch data_ext: %+v %+v", second, third)
	}
}

func TestTaskDataExtIsValidated(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	settings.MaxDataExtBytes = 40
	settings.MaxDataExtDepth = 3
	store := NewTaskStore(settings.StorageDir)
	runTaskToolV2(t, store, settings, 0, map[string]any{"title": "seed"})
	for name, value := range map[string]any{
		"null": nil, "array": []any{1}, "string": "x", "number": 5, "bool": true,
		"over bytes": map[string]any{"k": strings.Repeat("v", 60)},
		"too deep":   map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": 1}}}},
	} {
		for _, action := range []map[string]any{{"title": "new"}, {"id": "T-001", "action": "update"}} {
			item := map[string]any{"data_ext": value}
			for key, entry := range action {
				item[key] = entry
			}
			output := runTaskToolV2(t, store, settings, 1, map[string]any{"items": []any{item}})
			head := v2HeadOf(t, output)
			if head["error"] != "batch_failed" || head["op_code"] != "invalid_data_ext" {
				t.Errorf("%s through %v:\n%s", name, action, output)
			}
		}
	}
	// A flat call: the schema refuses a non-object, the limits refuse the rest.
	if output := runTaskToolV2(t, store, settings, 2, map[string]any{"title": "x", "data_ext": []any{1}}); v2HeadOf(t, output)["error"] != "validation_failed" {
		t.Errorf("flat array data_ext:\n%s", output)
	}
	output := runTaskToolV2(t, store, settings, 3, map[string]any{"title": "x", "data_ext": map[string]any{"k": strings.Repeat("v", 60)}})
	if head := v2HeadOf(t, output); head["error"] != "invalid_data_ext" || !strings.Contains(fmt.Sprint(head["msg"]), "40 bytes") {
		t.Errorf("flat over-bytes data_ext:\n%s", output)
	}
	// At the limits it is accepted; a zero limit means the default.
	if output := runTaskToolV2(t, store, settings, 4, map[string]any{"title": "x", "data_ext": map[string]any{"a": map[string]any{"b": map[string]any{"c": 1}}}}); v2HeadOf(t, output)["id"] != "T-002" {
		t.Errorf("data_ext at the depth limit:\n%s", output)
	}
	defaults := settings
	defaults.MaxDataExtBytes, defaults.MaxDataExtDepth = 0, 0
	if output := runTaskToolV2(t, store, defaults, 5, map[string]any{"title": "x", "data_ext": map[string]any{"k": strings.Repeat("v", 100)}}); v2HeadOf(t, output)["id"] != "T-003" {
		t.Errorf("default limits:\n%s", output)
	}
	// Nothing refused was stored.
	listed, err := store.List(TaskListFilter{Status: "all", Limit: 50})
	if err != nil || listed.Total != 3 {
		t.Fatalf("stored %d tasks, error %v", listed.Total, err)
	}
}

func TestTaskLegacyDocumentsStayInTheFile(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	if err := os.MkdirAll(settings.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	document := `{"schema_version":1,"next_id":3,"tasks":[` +
		`{"id":"T-001","title":"linked","status":"todo","priority":"normal","tags":["t"],"documents":["a.md","docs/b.md"],"created_at":"2026-01-01T00:00:00.000Z","updated_at":"2026-05-01T10:00:00.000Z"},` +
		`{"id":"T-002","title":"plain","status":"todo","priority":"low","tags":[],"documents":[],"created_at":"2026-01-01T00:00:00.000Z","updated_at":"2026-05-01T09:00:00.000Z"}]}`
	if err := os.WriteFile(filepath.Join(settings.StorageDir, taskStorageFileName), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	listed := runTaskToolV2(t, store, settings, 1, map[string]any{})
	if want := "{}\nT-001 todo normal linked #t updated:2026-05-01T10:00:00.000Z\nT-002 todo low plain updated:2026-05-01T09:00:00.000Z"; listed != want {
		t.Errorf("legacy list:\n%s", listed)
	}
	if got := runTaskToolV2(t, store, settings, 2, map[string]any{"id": "T-001"}); strings.Contains(got, "documents") || strings.Contains(got, "a.md") {
		t.Errorf("legacy get shows documents:\n%s", got)
	}
	runTaskToolV2(t, store, settings, 3, map[string]any{"id": "T-001", "title": "linked again"})
	written := string(taskFileBytes(t, settings.StorageDir))
	if !strings.Contains(written, `"documents":["a.md","docs/b.md"]`) || strings.Contains(written, "data_ext") {
		t.Errorf("legacy documents were changed or moved:\n%s", written)
	}
}

func TestTaskGetAndListShowUpdateTimeNewestFirst(t *testing.T) {
	tool, store, _ := newTaskResultTestTool(t, 0)
	for _, title := range []string{"first", "second", "third"} {
		callTaskCatalog(t, tool, map[string]any{"title": title})
		time.Sleep(3 * time.Millisecond)
	}
	// Touching the oldest makes it the newest.
	callTaskCatalog(t, tool, map[string]any{"id": "T-001", "priority": "low"})
	listed, _ := callTaskCatalog(t, tool, map[string]any{})
	_, body := parseTaskV2Output(t, listed)
	if got := taskIDsOf(body); !reflect.DeepEqual(got, []string{"T-001", "T-003", "T-002"}) {
		t.Fatalf("order = %v\n%s", got, listed)
	}
	task, _, _ := store.Get("T-001")
	if !strings.Contains(body, "T-001 todo low first updated:"+task.UpdatedAt+"\n") {
		t.Errorf("list line lacks the update time %s:\n%s", task.UpdatedAt, body)
	}
	got, _ := callTaskCatalog(t, tool, map[string]any{"id": "T-001"})
	if !strings.Contains(got, `"updated":"`+task.UpdatedAt+`"`) {
		t.Errorf("get lacks the update time %s:\n%s", task.UpdatedAt, got)
	}
}

func TestTaskNoParameterCallIsTheOpenList(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 0)
	for _, spec := range []map[string]any{
		{"title": "open"}, {"title": "finished", "status": "in-progress"},
	} {
		callTaskCatalog(t, tool, spec)
	}
	callTaskCatalog(t, tool, map[string]any{"action": "done", "id": "T-002"})
	empty, _ := callTaskCatalog(t, tool, map[string]any{})
	list, _ := callTaskCatalog(t, tool, map[string]any{"action": "list"})
	if empty != list || !strings.Contains(empty, "T-001 todo normal open") || strings.Contains(empty, "T-002") {
		t.Errorf("{} = %q, list = %q", empty, list)
	}
	if normalized := normalizeTaskArguments(map[string]any{}); normalized["action"] != "list" {
		t.Errorf("{} normalizes to %v", normalized)
	}
}

func TestTaskListFilterCombinesWithStatusPriorityAndCursor(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 0)
	for _, spec := range []map[string]any{
		{"title": "Parser rewrite", "priority": "high", "tags": []string{"core"}, "data_ext": map[string]any{"owner": "alice"}},
		{"title": "Parser docs", "priority": "low", "tags": []string{"docs"}},
		{"title": "Lexer rewrite", "priority": "high", "status": "in-progress", "data_ext": map[string]any{"Owner": "bob", "refs": []any{"JIRA-7"}}},
		{"title": "Release", "priority": "high", "tags": []string{"core"}, "data_ext": map[string]any{"owner": "alice"}},
	} {
		callTaskCatalog(t, tool, spec)
		time.Sleep(3 * time.Millisecond)
	}
	callTaskCatalog(t, tool, map[string]any{"action": "done", "id": "T-004"})
	ids := func(arguments map[string]any) []string {
		t.Helper()
		output, meta := callTaskCatalog(t, tool, arguments)
		if meta == nil || !meta.OK {
			t.Fatalf("%v: meta %+v\n%s", arguments, meta, output)
		}
		_, body := parseTaskV2Output(t, output)
		return taskIDsOf(body)
	}
	for _, test := range []struct {
		name      string
		arguments map[string]any
		want      []string
	}{
		{"id", map[string]any{"filter": []string{"t-002"}}, []string{"T-002"}},
		{"title substring", map[string]any{"filter": []string{"PARSER"}}, []string{"T-002", "T-001"}},
		{"tag", map[string]any{"filter": []string{"core"}}, []string{"T-001"}},
		{"data_ext key", map[string]any{"filter": []string{"owner"}}, []string{"T-003", "T-001"}},
		{"data_ext value", map[string]any{"filter": []string{"alice"}}, []string{"T-001"}},
		{"nested value glob", map[string]any{"filter": []string{"jira-*"}}, []string{"T-003"}},
		{"AND of fields", map[string]any{"filter": []string{"parser&alice"}}, []string{"T-001"}},
		{"AND finds nothing", map[string]any{"filter": []string{"parser&bob"}}, nil},
		{"status", map[string]any{"status": "in-progress"}, []string{"T-003"}},
		{"all statuses with filter", map[string]any{"status": "all", "filter": []string{"release"}}, []string{"T-004"}},
		{"priority", map[string]any{"priority": "low"}, []string{"T-002"}},
		{"status priority filter", map[string]any{"status": "todo", "priority": "high", "filter": []string{"rewrite"}}, []string{"T-001"}},
		{"empty filter is none", map[string]any{"filter": []string{}}, []string{"T-003", "T-002", "T-001"}},
	} {
		if got := ids(test.arguments); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
	// next echoes the filter with the status and priority, and the empty filter is not echoed.
	output, _ := callTaskCatalog(t, tool, map[string]any{"filter": []string{" rewrite&* "}, "priority": "high", "limit": 1, "status": "all"})
	head, body := parseTaskV2Output(t, output)
	next, _ := head["next"].(map[string]any)
	if !reflect.DeepEqual(taskIDsOf(body), []string{"T-003"}) || !reflect.DeepEqual(next, map[string]any{
		"action": "list", "cursor": "1", "status": "all", "priority": "high", "filter": []any{"rewrite&*"}, "limit": float64(1),
	}) {
		t.Errorf("next = %#v\n%s", next, output)
	}
	if output, _ := callTaskCatalog(t, tool, map[string]any{"status": "all", "limit": 1, "filter": []string{}}); strings.Contains(output, `"filter"`) {
		t.Errorf("an empty filter was echoed:\n%s", output)
	}
	// A batch list takes the same keys.
	batch, _ := callTaskCatalog(t, tool, map[string]any{"items": []any{map[string]any{"action": "list", "filter": []any{"alice"}, "status": "all"}}})
	if !strings.Contains(batch, "1 list 2 of 2\n") {
		t.Errorf("batch list:\n%s", batch)
	}
}

func TestTaskListFilterIsValidated(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	settings.MaxFilterPatterns = 2
	settings.MaxFilterBytes = 8
	store := NewTaskStore(settings.StorageDir)
	runTaskToolV2(t, store, settings, 0, map[string]any{"title": "seed"})
	for name, filter := range map[string]any{
		"string":      "seed",
		"number item": []any{1},
		"null item":   []any{nil},
		"blank":       []any{"  "},
		"too many":    []any{"a", "b", "c"},
		"too long":    []any{"abcde", "fghij"},
	} {
		output := runTaskToolV2(t, store, settings, 1, map[string]any{"items": []any{map[string]any{"action": "list", "filter": filter}}})
		if head := v2HeadOf(t, output); head["error"] != "batch_failed" || head["op_code"] != "invalid_list" {
			t.Errorf("%s:\n%s", name, output)
		}
	}
	// A flat call: the schema refuses a non-array and non-string items, the rest is refused by the list.
	for name, filter := range map[string]any{"string": "seed", "number item": []any{1}} {
		if output := runTaskToolV2(t, store, settings, 2, map[string]any{"filter": filter}); v2HeadOf(t, output)["error"] != "validation_failed" {
			t.Errorf("flat %s:\n%s", name, output)
		}
	}
	for name, filter := range map[string]any{"blank": []any{""}, "too many": []any{"a", "b", "c"}} {
		if output := runTaskToolV2(t, store, settings, 3, map[string]any{"filter": filter}); v2HeadOf(t, output)["error"] != "invalid_list" {
			t.Errorf("flat %s:\n%s", name, output)
		}
	}
	if output := runTaskToolV2(t, store, settings, 4, map[string]any{"filter": []any{"seed", "e"}}); !strings.Contains(output, "T-001") {
		t.Errorf("filter at the limits:\n%s", output)
	}
	defaults := settings
	defaults.MaxFilterPatterns, defaults.MaxFilterBytes = 0, 0
	if output := runTaskToolV2(t, store, defaults, 5, map[string]any{"filter": []any{"seed", "t-0", "e", "s"}}); !strings.Contains(output, "T-001") {
		t.Errorf("default filter limits:\n%s", output)
	}
	for _, helper := range []int64{taskMaxDataExtBytes(sessionfs.NativeTaskSettings{}), taskMaxDataExtDepth(sessionfs.NativeTaskSettings{}), taskMaxFilterPatterns(sessionfs.NativeTaskSettings{}), taskMaxFilterBytes(sessionfs.NativeTaskSettings{})} {
		if helper <= 0 {
			t.Errorf("a default limit is %d", helper)
		}
	}
}

func TestFrozenPreT080TaskSchemaDiffersFromTheCurrentOne(t *testing.T) {
	if same, err := sameJSON(taskInputSchemaPreT080, taskInputSchema); err != nil || same {
		t.Errorf("frozen pre-T-080 schema equals the current one (%v, %v)", same, err)
	}
	if taskDescriptionPreT080 == taskDescription {
		t.Errorf("taskDescriptionPreT080 equals the current description")
	}
	for _, removed := range []string{`"documents"`, `"tag"`, `"q"`, `"detail"`} {
		if !strings.Contains(string(taskInputSchemaPreT080), removed) {
			t.Errorf("frozen schema lost %s", removed)
		}
	}
}

func TestBuildCatalogAcceptsThePreT080TaskManifest(t *testing.T) {
	for _, test := range []struct {
		name, description, wantDescription string
	}{
		{"the pre-T-080 description", taskDescriptionPreT080, taskDescription},
		{"a custom description", "Our own task text.", "Our own task text."},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := fullContractConfig(t)
			config.ToolDefinitionPaths = tweakedManifests(t, func(tool map[string]any) {
				if tool["id"] == taskToolID {
					tool["description"] = test.description
					tool["inputSchema"] = rawSchemaValue(t, taskInputSchemaPreT080)
				}
			})
			catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
			if err != nil {
				t.Fatalf("BuildCatalogWith with a pre-T-080 manifest: %v", err)
			}
			shown := builtDefinition(t, catalog, "task")
			if shown.Description != test.wantDescription {
				t.Errorf("description = %q, want %q", shown.Description, test.wantDescription)
			}
			if same, err := sameJSON(shown.InputSchema, taskInputSchema); err != nil || !same {
				t.Errorf("the model is not shown the current schema:\n%s", shown.InputSchema)
			}
		})
	}
}

func TestTaskListFilterOperatorsAndSyntaxErrors(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 0)
	for _, spec := range []map[string]any{
		{"title": "Parser rewrite", "tags": []string{"core"}, "data_ext": map[string]any{"owner": "alice"}},
		{"title": "Parser docs", "tags": []string{"docs"}},
		{"title": "Lexer rewrite", "data_ext": map[string]any{"Owner": "bob", "refs": []any{"JIRA-7"}}},
	} {
		callTaskCatalog(t, tool, spec)
		time.Sleep(3 * time.Millisecond)
	}
	ids := func(filter ...string) []string {
		t.Helper()
		output, meta := callTaskCatalog(t, tool, map[string]any{"filter": filter})
		if meta == nil || !meta.OK {
			t.Fatalf("%q: meta %+v\n%s", filter, meta, output)
		}
		_, body := parseTaskV2Output(t, output)
		return taskIDsOf(body)
	}
	for _, test := range []struct {
		name   string
		filter []string
		want   []string
	}{
		{"OR", []string{"docs", "lexer"}, []string{"T-003", "T-002"}},
		{"AND", []string{"parser&core"}, []string{"T-001"}},
		{"NOT", []string{"!parser"}, []string{"T-003"}},
		{"NOT a data_ext key", []string{"!owner"}, []string{"T-002"}},
		{"NOT a tag with AND", []string{"parser&!core"}, []string{"T-002"}},
		{"AND binds tighter than OR", []string{"parser&!core", "jira-*&!alice"}, []string{"T-003", "T-002"}},
		{"escaped ampersand", []string{`a\&b`}, nil},
	} {
		if got := ids(test.filter...); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s %q: %v, want %v", test.name, test.filter, got, test.want)
		}
	}
	for _, filter := range [][]string{{"&"}, {"a&"}, {"a&&b"}, {"!"}, {"ok", "x&!"}} {
		output, meta := callTaskCatalog(t, tool, map[string]any{"filter": filter})
		head, _ := parseTaskV2Output(t, output)
		if meta == nil || meta.OK || head["error"] != "invalid_list" || !strings.Contains(fmt.Sprint(head["msg"]), "List filter is invalid") {
			t.Errorf("filter %q: head=%v meta=%+v", filter, head, meta)
		}
	}
}
