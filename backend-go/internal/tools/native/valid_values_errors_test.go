package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/tools"
)

func recordsCall(t *testing.T, catalog *tools.Catalog, arguments string) string {
	t.Helper()
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "call-records", "name": "records", "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

// v2ErrorFix decodes the code, the message and fix.one_of of a v2 failure's head.
func v2ErrorFix(t *testing.T, output string) (code, msg string, oneOf []string) {
	t.Helper()
	head := v2HeadOf(t, output)
	code, _ = head["error"].(string)
	msg, _ = head["msg"].(string)
	fix, _ := head["fix"].(map[string]any)
	list, _ := fix["one_of"].([]any)
	for _, item := range list {
		text, _ := item.(string)
		oneOf = append(oneOf, text)
	}
	return code, msg, oneOf
}

func TestRecordsErrorsListTheValidValues(t *testing.T) {
	root := filepath.Join(t.TempDir(), "records")
	settings := recordsTestSettings(root)
	settings.AllowedTypes = []string{"note", "plan"}
	store := NewRecordsStore(root)
	tool, err := NewRecordsTool(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	var refs []string
	for _, title := range []string{"a", "b", "c"} {
		created, err := store.Create("note", map[string]any{"title": title}, settings)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, created.Ref)
	}

	notAllowed := recordsCall(t, catalog, `{"operation":"list","type":"secret"}`)
	if code, msg, oneOf := v2ErrorFix(t, notAllowed); code != "records_storage_error" || msg != "record type is not allowed" || !slices.Equal(oneOf, []string{"note", "plan"}) {
		t.Errorf("a type outside the allowed list did not name the allowed types:\n%s", notAllowed)
	}

	missing := recordsCall(t, catalog, `{"operation":"get","type":"note","ref":"note/note-20200101T000000.000Z-0000000000000001-00000000-0000-4000-8000-000000000000.json"}`)
	code, msg, offered := v2ErrorFix(t, missing)
	if code != "records_storage_error" || msg != "record was not found" {
		t.Fatalf("expected a not-found answer:\n%s", missing)
	}
	// ListLimit is 2, so only the two newest refs are offered, newest first.
	if !slices.Equal(offered, []string{refs[2], refs[1]}) {
		t.Errorf("not-found answer did not list the two newest refs %v:\n%s", []string{refs[2], refs[1]}, missing)
	}

	invalid := recordsCall(t, catalog, `{"operation":"get","type":"note","ref":"nonsense"}`)
	if code, msg, offered := v2ErrorFix(t, invalid); code != "records_storage_error" || msg != "record ref is invalid for the selected type" || len(offered) != 2 {
		t.Errorf("an invalid ref did not list refs:\n%s", invalid)
	}

	empty := recordsCall(t, catalog, `{"operation":"get","type":"plan","ref":"nonsense"}`)
	if _, _, offered := v2ErrorFix(t, empty); len(offered) != 0 || strings.Contains(empty, "fix") {
		t.Errorf("a type with no records offered refs:\n%s", empty)
	}
}

func TestTaskNotFoundListsTheOpenTaskIDs(t *testing.T) {
	directory := t.TempDir()
	settings := taskTestSettings(filepath.Join(directory, "tasks"))
	store := NewTaskStore(settings.StorageDir)
	if out := runTaskToolV2(t, store, settings, 1, map[string]any{"id": "T-001"}); strings.Contains(out, "one_of") {
		t.Errorf("an empty store offered ids:\n%s", out)
	}
	first := taskV2ID(t, runTaskToolV2(t, store, settings, 2, map[string]any{"title": "one"}))
	second := taskV2ID(t, runTaskToolV2(t, store, settings, 3, map[string]any{"title": "two"}))
	done := taskV2ID(t, runTaskToolV2(t, store, settings, 4, map[string]any{"title": "three"}))
	runTaskToolV2(t, store, settings, 5, map[string]any{"id": done, "status": "done"})
	out := runTaskToolV2(t, store, settings, 6, map[string]any{"id": "T-999"})
	code, _, open := v2ErrorFix(t, out)
	if code != "task_not_found" {
		t.Fatalf("expected task_not_found:\n%s", out)
	}
	for _, id := range []string{first, second} {
		if !slices.Contains(open, id) {
			t.Errorf("the open ids lack %s:\n%s", id, out)
		}
	}
	if slices.Contains(open, done) || strings.Contains(out, "available_ids") {
		t.Errorf("the open ids list the done task %s, or the old name is still used:\n%s", done, out)
	}
}

func TestAsyncUnknownHandleListsOnlyTheSessionsHandles(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var cancelled atomic.Int64
	first, second, _ := sharedManagerCatalogs(t, blockedLauncher(release, &cancelled))
	if out := asyncCallAs(t, first, "alpha", `{"action":"status","id":"sub_00000000"}`); !strings.Contains(out, "unknown_handle") {
		t.Errorf("an unknown id:\n%s", out)
	}
	id := runIDOf(t, subagentCallAs(t, first, "alpha", `{"task":"x","block_ms":5}`))
	if other := asyncCallAs(t, second, "beta", `{"action":"list"}`); strings.Contains(other, id) {
		t.Errorf("another session was offered the run id:\n%s", other)
	}
	if mine := asyncCallAs(t, first, "alpha", `{"action":"list"}`); !strings.Contains(mine, id) {
		t.Errorf("the owner's list lacks %s:\n%s", id, mine)
	}
}
