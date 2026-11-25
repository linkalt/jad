package native

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeRawTaskRecords writes tasks.json holding the given raw task records.
func writeRawTaskRecords(t *testing.T, directory string, records ...string) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	document := fmt.Sprintf(`{"schema_version":1,"next_id":%d,"tasks":[%s]}`, len(records)+1, strings.Join(records, ","))
	if err := os.WriteFile(filepath.Join(directory, taskStorageFileName), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rawTask builds one stored record; fields is appended verbatim (leading comma included).
func rawTask(id, title, updatedAt, fields string) string {
	return fmt.Sprintf(`{"id":%q,"title":%q,"status":"todo","priority":"normal","tags":[],"created_at":"2026-01-01T00:00:00.000Z","updated_at":%q%s}`, id, title, updatedAt, fields)
}

func decodeDataExt(t *testing.T, text string) map[string]any {
	t.Helper()
	dataExt, err := decodeTaskDataExt(json.RawMessage(text))
	if err != nil {
		t.Fatal(err)
	}
	return dataExt
}

func TestTaskStoreDataExtRoundTripKeepsNumbersAndNesting(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	dataExt := decodeDataExt(t, `{"big":12345678901234567890,"price":1.50,"exp":1e3,"nested":{"list":[1,"two",true,null,{"deep":"value"}]},"flag":false}`)
	created, err := store.Create(TaskInput{Title: "with data", Status: TaskTodo, Priority: TaskPriorityNormal, Tags: []string{}, DataExt: dataExt}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(created.DataExt, dataExt) {
		t.Fatalf("created data_ext = %#v, want %#v", created.DataExt, dataExt)
	}
	stored := string(taskFileBytes(t, settings.StorageDir))
	for _, text := range []string{`"big":12345678901234567890`, `"price":1.50`, `"exp":1e3`, `"deep":"value"`} {
		if !strings.Contains(stored, text) {
			t.Fatalf("stored file lost %s:\n%s", text, stored)
		}
	}
	// A fresh store reads the same value back, with the numbers exact.
	got, found, err := NewTaskStore(settings.StorageDir).Get(created.ID)
	if err != nil || !found || !reflect.DeepEqual(got.DataExt, dataExt) {
		t.Fatalf("reloaded = %#v found %v error %v", got.DataExt, found, err)
	}
	if number, ok := got.DataExt["big"].(json.Number); !ok || number.String() != "12345678901234567890" {
		t.Fatalf("big = %#v", got.DataExt["big"])
	}
	// A write that changes only a native field keeps data_ext, and the file stays one object per key.
	title := "renamed"
	updated, _, err := store.Update(created.ID, TaskPatch{Title: &title}, settings)
	if err != nil || !reflect.DeepEqual(updated.DataExt, dataExt) || updated.Title != "renamed" {
		t.Fatalf("native update = %+v error %v", updated, err)
	}
	if count := strings.Count(string(taskFileBytes(t, settings.StorageDir)), `"data_ext"`); count != 1 {
		t.Fatalf("data_ext keys in file = %d", count)
	}
}

func TestTaskStoreDataExtUpdateReplacesAndEmptyClears(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	created, err := store.Create(TaskInput{Title: "t", Status: TaskTodo, Priority: TaskPriorityNormal, Tags: []string{}, DataExt: map[string]any{"a": "1", "b": "2"}}, settings)
	if err != nil {
		t.Fatal(err)
	}
	replaced, _, err := store.Update(created.ID, TaskPatch{DataExt: map[string]any{"c": "3"}}, settings)
	if err != nil || !reflect.DeepEqual(replaced.DataExt, map[string]any{"c": "3"}) {
		t.Fatalf("replace = %#v error %v", replaced.DataExt, err)
	}
	cleared, _, err := store.Update(created.ID, TaskPatch{DataExt: map[string]any{}}, settings)
	if err != nil || cleared.DataExt != nil {
		t.Fatalf("clear = %#v error %v", cleared.DataExt, err)
	}
	if strings.Contains(string(taskFileBytes(t, settings.StorageDir)), "data_ext") {
		t.Fatalf("a cleared data_ext stays in the file:\n%s", taskFileBytes(t, settings.StorageDir))
	}
	empty, err := store.Create(TaskInput{Title: "e", Status: TaskTodo, Priority: TaskPriorityNormal, Tags: []string{}, DataExt: map[string]any{}}, settings)
	if err != nil || empty.DataExt != nil {
		t.Fatalf("empty add = %#v error %v", empty.DataExt, err)
	}
}

func TestTaskStoreDataExtIsDeepCopied(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	input := map[string]any{"obj": map[string]any{"k": "v"}, "list": []any{"x", map[string]any{"n": "1"}}}
	created, err := store.Create(TaskInput{Title: "t", Status: TaskTodo, Priority: TaskPriorityNormal, Tags: []string{}, DataExt: input}, settings)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"obj": map[string]any{"k": "v"}, "list": []any{"x", map[string]any{"n": "1"}}}
	// Change the caller's input, the add result, a get result and a list result in place.
	input["obj"].(map[string]any)["k"] = "changed"
	input["list"].([]any)[1].(map[string]any)["n"] = "changed"
	created.DataExt["obj"].(map[string]any)["k"] = "changed"
	got, _, err := store.Get(created.ID)
	if err != nil || !reflect.DeepEqual(got.DataExt, want) {
		t.Fatalf("after input and result edits = %#v error %v", got.DataExt, err)
	}
	got.DataExt["list"].([]any)[0] = "changed"
	listed, err := store.List(TaskListFilter{Limit: 5})
	if err != nil || !reflect.DeepEqual(listed.Tasks[0].DataExt, want) {
		t.Fatalf("after get edit = %#v error %v", listed.Tasks[0].DataExt, err)
	}
	listed.Tasks[0].DataExt["obj"].(map[string]any)["k"] = "changed"
	patch := map[string]any{"p": map[string]any{"q": "r"}}
	if _, _, err := store.Update(created.ID, TaskPatch{DataExt: patch}, settings); err != nil {
		t.Fatal(err)
	}
	patch["p"].(map[string]any)["q"] = "changed"
	got, _, err = store.Get(created.ID)
	if err != nil || !reflect.DeepEqual(got.DataExt, map[string]any{"p": map[string]any{"q": "r"}}) {
		t.Fatalf("after patch edit = %#v error %v", got.DataExt, err)
	}
}

func TestTaskStoreRejectsInvalidStoredDataExt(t *testing.T) {
	for _, stored := range []string{`null`, `[]`, `"text"`, `5`, `true`, `[{"a":1}]`} {
		directory := filepath.Join(t.TempDir(), "tasks")
		writeRawTaskRecords(t, directory, rawTask("T-001", "bad", "2026-01-01T00:00:00.000Z", `,"documents":[],"data_ext":`+stored))
		if _, _, err := NewTaskStore(directory).Get("T-001"); err == nil {
			t.Errorf("stored data_ext %s was accepted", stored)
		}
	}
}

func TestTaskStoreLegacyRecordsLoadWithoutDataExt(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "tasks")
	settings := taskTestSettings(directory)
	writeRawTaskRecords(t, directory,
		rawTask("T-001", "with documents", "2026-01-01T00:00:01.000Z", `,"documents":["a.md"]`),
		rawTask("T-002", "without documents", "2026-01-01T00:00:02.000Z", ``),
		rawTask("T-003", "empty data_ext", "2026-01-01T00:00:03.000Z", `,"documents":[],"data_ext":{}`),
		rawTask("T-004", "extension", "2026-01-01T00:00:04.000Z", `,"documents":[],"x_extension":{"keep":1}`),
	)
	store := NewTaskStore(directory)
	for _, id := range []string{"T-001", "T-002", "T-003", "T-004"} {
		task, found, err := store.Get(id)
		if err != nil || !found || task.DataExt != nil {
			t.Fatalf("%s = %+v found %v error %v", id, task, found, err)
		}
		if _, known := task.extra["data_ext"]; known {
			t.Fatalf("%s kept data_ext as an unknown field", id)
		}
	}
	// documents is no longer a native field: a legacy value stays an unknown field, verbatim.
	first, _, _ := store.Get("T-001")
	if string(first.extra["documents"]) != `["a.md"]` {
		t.Fatalf("legacy documents = %s", first.extra["documents"])
	}
	if second, _, _ := store.Get("T-002"); len(second.extra) != 0 {
		t.Fatalf("a record without documents gained fields: %v", second.extra)
	}
	// A write keeps loading, keeps the unknown fields of legacy records and does not move
	// documents into data_ext.
	title := "renamed"
	for _, id := range []string{"T-001", "T-004"} {
		if _, found, err := store.Update(id, TaskPatch{Title: &title}, settings); err != nil || !found {
			t.Fatalf("update %s = found %v error %v", id, found, err)
		}
	}
	written := string(taskFileBytes(t, directory))
	if !strings.Contains(written, `"x_extension":{"keep":1}`) || !strings.Contains(written, `"documents":["a.md"]`) {
		t.Fatalf("unknown field lost:\n%s", written)
	}
	if updated, _, _ := store.Get("T-001"); updated.DataExt != nil || updated.Title != "renamed" {
		t.Fatalf("legacy documents moved into data_ext: %+v", updated)
	}
}

func TestTaskStoreFilterMatchesIDTitleTagsAndDataExt(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "tasks")
	writeRawTaskRecords(t, directory,
		rawTask("T-001", "Write Parser", "2026-01-01T00:00:01.000Z", `,"documents":[],"data_ext":{"Owner":"alice","meta":{"estimate":13,"flags":[true,null],"ref":"JIRA-42"}}`),
		strings.Replace(rawTask("T-002", "Fix login", "2026-01-01T00:00:02.000Z", `,"documents":[]`), `"tags":[]`, `"tags":["Backend","urgent-fix"]`, 1),
		rawTask("T-003", "Plain", "2026-01-01T00:00:03.000Z", `,"documents":[],"data_ext":{"list":["red","green"]}`),
	)
	store := NewTaskStore(directory)
	ids := func(patterns ...string) string {
		t.Helper()
		listed, err := store.List(TaskListFilter{Status: "all", Filter: patterns, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(listed.Tasks))
		for _, task := range listed.Tasks {
			out = append(out, task.ID)
		}
		if listed.Total != len(out) {
			t.Fatalf("filter %v total = %d, listed %d", patterns, listed.Total, len(out))
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		name     string
		patterns []string
		want     string
	}{
		{"no filter", nil, "T-003,T-002,T-001"},
		{"empty filter", []string{}, "T-003,T-002,T-001"},
		{"id substring", []string{"t-002"}, "T-002"},
		{"id glob", []string{"T-00?"}, "T-003,T-002,T-001"},
		{"id plain prefix is a substring", []string{"T-0"}, "T-003,T-002,T-001"},
		{"id glob needs the whole id", []string{"T-0*1"}, "T-001"},
		{"title substring case-insensitive", []string{"PARSER"}, "T-001"},
		{"title glob", []string{"fix*"}, "T-002"},
		{"title glob is whole-candidate", []string{"login*"}, ""},
		{"tag substring", []string{"backend"}, "T-002"},
		{"tag glob", []string{"urgent-*"}, "T-002"},
		{"data_ext key", []string{"owner"}, "T-001"},
		{"data_ext key glob", []string{"est*"}, "T-001"},
		{"data_ext nested key", []string{"flags"}, "T-001"},
		{"data_ext string value", []string{"alice"}, "T-001"},
		{"data_ext nested value glob", []string{"jira-??"}, "T-001"},
		{"data_ext number value", []string{"13"}, "T-001"},
		{"data_ext bool value", []string{"true"}, "T-001"},
		{"data_ext null value", []string{"null"}, "T-001"},
		{"data_ext array element", []string{"green"}, "T-003"},
		{"containers are not matched whole", []string{"red,green"}, ""},
		{"no match", []string{"nothing-here"}, ""},
		{"AND across patterns on different fields", []string{"parser&alice&13"}, "T-001"},
		{"AND where one pattern fails", []string{"parser&bob"}, ""},
		{"AND across tasks", []string{"fix&backend"}, "T-002"},
		{"blank pattern is trimmed", []string{" parser "}, "T-001"},
	}
	for _, test := range cases {
		if got := ids(test.patterns...); got != test.want {
			t.Errorf("%s: filter %q = %q, want %q", test.name, test.patterns, got, test.want)
		}
	}
	// The filter combines with status, priority and paging.
	listed, err := store.List(TaskListFilter{Status: "done", Filter: []string{"parser"}, Limit: 5})
	if err != nil || listed.Total != 0 {
		t.Fatalf("status done with filter = %+v error %v", listed, err)
	}
	listed, err = store.List(TaskListFilter{Priority: TaskPriorityHigh, Filter: []string{"parser"}, Limit: 5})
	if err != nil || listed.Total != 0 {
		t.Fatalf("priority high with filter = %+v error %v", listed, err)
	}
	listed, err = store.List(TaskListFilter{Filter: []string{"t-00?"}, Offset: 1, Limit: 1})
	if err != nil || listed.Total != 3 || !listed.HasMore || listed.Tasks[0].ID != "T-002" {
		t.Fatalf("paged filter = %+v error %v", listed, err)
	}
}

func TestTaskStoreFilterReadsDataExtNumbersAndTypedValues(t *testing.T) {
	task := &TaskRecord{ID: "T-001", Title: "x", Tags: []string{}, DataExt: map[string]any{"n": json.Number("1.50"), "f": 2.5, "i": 7, "ok": true, "none": nil}}
	matches := func(task *TaskRecord, patterns ...string) bool {
		t.Helper()
		compiled, err := newTaskFilterPatterns(patterns)
		if err != nil {
			t.Fatalf("patterns %q: %v", patterns, err)
		}
		return compiled.matches(task)
	}
	for _, pattern := range []string{"1.50", "2.5", "7", "true", "null", "none"} {
		if !matches(task, pattern) {
			t.Errorf("pattern %q did not match %v", pattern, task.DataExt)
		}
	}
	if matches(&TaskRecord{ID: "T-001", DataExt: map[string]any{"n": json.Number("2")}}, "1.5") {
		t.Error("a number matched by mistake")
	}
	if !matches(task) {
		t.Error("no pattern must match")
	}
}

func TestTaskStoreFilterOperators(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "tasks")
	writeRawTaskRecords(t, directory,
		rawTask("T-001", "Write Parser", "2026-01-01T00:00:01.000Z", `,"documents":[],"data_ext":{"owner":"alice","meta":{"state":"open","note":"a&b"}}`),
		strings.Replace(rawTask("T-002", "Fix login", "2026-01-01T00:00:02.000Z", `,"documents":[],"data_ext":{"meta":{"state":"stale"}}`), `"tags":[]`, `"tags":["backend"]`, 1),
		rawTask("T-003", "Plain", "2026-01-01T00:00:03.000Z", `,"documents":[]`),
	)
	store := NewTaskStore(directory)
	ids := func(patterns ...string) string {
		t.Helper()
		listed, err := store.List(TaskListFilter{Status: "all", Filter: patterns, Limit: 50})
		if err != nil {
			t.Fatalf("filter %q: %v", patterns, err)
		}
		out := make([]string, 0, len(listed.Tasks))
		for _, task := range listed.Tasks {
			out = append(out, task.ID)
		}
		return strings.Join(out, ",")
	}
	for _, test := range []struct {
		name     string
		patterns []string
		want     string
	}{
		{"elements are OR", []string{"parser", "login"}, "T-002,T-001"},
		{"OR with a miss", []string{"parser", "nothing"}, "T-001"},
		{"AND inside an element", []string{"parser&alice"}, "T-001"},
		{"AND across different fields", []string{"parser&open&owner"}, "T-001"},
		{"AND one term fails", []string{"parser&bob"}, ""},
		{"spaces around & are trimmed", []string{"parser & alice"}, "T-001"},
		{"NOT alone", []string{"!parser"}, "T-003,T-002"},
		{"NOT a data_ext value excludes", []string{"!open"}, "T-003,T-002"},
		{"NOT a data_ext key excludes", []string{"!owner"}, "T-003,T-002"},
		{"NOT a tag excludes", []string{"!backend"}, "T-003,T-001"},
		{"NOT glob on id", []string{"!t-00?"}, ""},
		{"positive and NOT", []string{"meta&!open"}, "T-002"},
		{"NOT binds tighter than AND", []string{"!stale&!open"}, "T-003"},
		{"AND binds tighter than OR", []string{"parser&!alice", "login&backend"}, "T-002"},
		{"double NOT cancels", []string{"!!parser"}, "T-001"},
		{"escaped ampersand is literal", []string{`a\&b`}, "T-001"},
		{"escaped bang is literal", []string{`\!parser`}, ""},
		{"escaped star is a literal substring", []string{`\*parser`}, ""},
		{"empty list restricts nothing", nil, "T-003,T-002,T-001"},
	} {
		if got := ids(test.patterns...); got != test.want {
			t.Errorf("%s: filter %q = %q, want %q", test.name, test.patterns, got, test.want)
		}
	}
	for _, patterns := range [][]string{{"foo&"}, {"&foo"}, {"foo&&bar"}, {"!"}, {"foo&!"}, {"  "}} {
		if _, err := store.List(TaskListFilter{Status: "all", Filter: patterns, Limit: 5}); err == nil {
			t.Errorf("filter %q was accepted", patterns)
		}
	}
}

func TestTaskStoreListsNewestUpdateFirstWithNumericIDTiebreak(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "tasks")
	writeRawTaskRecords(t, directory,
		rawTask("T-001", "old", "2026-01-01T00:00:01.000Z", `,"documents":[]`),
		rawTask("T-999", "tie a", "2026-01-01T00:00:05.000Z", `,"documents":[]`),
		rawTask("T-1000", "tie b", "2026-01-01T00:00:05.000Z", `,"documents":[]`),
		rawTask("T-002", "tie c", "2026-01-01T00:00:05.000Z", `,"documents":[]`),
		rawTask("T-003", "newest", "2026-01-01T00:00:09.000Z", `,"documents":[]`),
		rawTask("T-004", "legacy blank", "", `,"documents":[]`),
	)
	listed, err := NewTaskStore(directory).List(TaskListFilter{Status: "all", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, task := range listed.Tasks {
		ids = append(ids, task.ID)
	}
	if got, want := strings.Join(ids, ","), "T-003,T-1000,T-999,T-002,T-001,T-004"; got != want {
		t.Fatalf("order = %s, want %s", got, want)
	}
}

func TestTaskStoreOrderIgnoresStatusAndPriority(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "tasks")
	writeRawTaskRecords(t, directory,
		strings.Replace(rawTask("T-001", "urgent blocked", "2026-01-01T00:00:01.000Z", `,"documents":[]`), `"priority":"normal"`, `"priority":"urgent"`, 1),
		strings.Replace(rawTask("T-002", "low todo", "2026-01-01T00:00:02.000Z", `,"documents":[]`), `"priority":"normal"`, `"priority":"low"`, 1),
	)
	listed, err := NewTaskStore(directory).List(TaskListFilter{Limit: 5})
	if err != nil || len(listed.Tasks) != 2 || listed.Tasks[0].ID != "T-002" {
		t.Fatalf("list = %+v error %v", listed, err)
	}
}

func TestTaskIDNewerComparesNumbersThenText(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"T-1000", "T-999", true},
		{"T-999", "T-1000", false},
		{"T-002", "T-001", true},
		{"T-001", "T-001", false},
		{"T-010", "T-9", true},
		{"b", "a", true},
		{"a", "b", false},
		{"T-5", "x", false},
	}
	for _, test := range cases {
		if got := taskIDNewer(test.a, test.b); got != test.want {
			t.Errorf("taskIDNewer(%q, %q) = %v, want %v", test.a, test.b, got, test.want)
		}
	}
}

// Apply reloads the document from disk on every call, so sharing between the caller's maps
// and the stored task shows only inside one in-memory document: these tests use it directly.
func TestTaskDataExtIsNotSharedWithTheDocumentInMemory(t *testing.T) {
	settings := taskTestSettings(t.TempDir())
	document := &taskDocument{SchemaVersion: 1, NextID: 1, Tasks: []TaskRecord{}}
	input := map[string]any{"obj": map[string]any{"k": "v"}, "list": []any{map[string]any{"n": "1"}}}
	added, _, err := applyTaskOp(document, TaskOp{Action: taskActionAdd, Input: TaskInput{Title: "t", Status: TaskTodo, Priority: TaskPriorityNormal, DataExt: input}}, settings)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"obj": map[string]any{"k": "v"}, "list": []any{map[string]any{"n": "1"}}}
	input["obj"].(map[string]any)["k"] = "changed"
	input["list"].([]any)[0].(map[string]any)["n"] = "changed"
	added.Task.DataExt["obj"].(map[string]any)["k"] = "changed"
	if !reflect.DeepEqual(document.Tasks[0].DataExt, want) {
		t.Fatalf("document after add edits = %#v", document.Tasks[0].DataExt)
	}
	patch := map[string]any{"p": map[string]any{"q": "r"}}
	updated, _, err := applyTaskOp(document, TaskOp{Action: taskActionUpdate, ID: "T-001", Patch: TaskPatch{DataExt: patch}}, settings)
	if err != nil {
		t.Fatal(err)
	}
	patch["p"].(map[string]any)["q"] = "changed"
	updated.Task.DataExt["p"].(map[string]any)["q"] = "changed too"
	got := cloneTaskRecord(document.Tasks[0])
	got.DataExt["p"].(map[string]any)["q"] = "clone edit"
	if !reflect.DeepEqual(document.Tasks[0].DataExt, map[string]any{"p": map[string]any{"q": "r"}}) {
		t.Fatalf("document after update edits = %#v", document.Tasks[0].DataExt)
	}
}
