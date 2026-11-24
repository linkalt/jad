package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// taskInfoLine is the value of the INFORMATION line key of a tool result, or "".
func taskInfoLine(output, key string) string {
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, key+": "); ok {
			return value
		}
	}
	return ""
}

// taskContent is the text of the CONTENT block of a tool result, or "".
func taskContent(output string) string {
	match := regexp.MustCompile(`(?s)--- CONTENT [^\n]*\n(.*)\n--- END CONTENT`).FindStringSubmatch(output)
	if len(match) != 2 {
		return ""
	}
	return match[1]
}

// seedTaskFile writes count (at most 60) todo/normal tasks T-001.. titled task-0.. whose
// update times fall by one second per id, so T-001 is the newest and the list order
// among them is by id ascending and does not depend on the clock.
func seedTaskFile(t *testing.T, directory string, count int) {
	t.Helper()
	tasks := make([]string, 0, count)
	for index := 0; index < count; index++ {
		tasks = append(tasks, fmt.Sprintf(`{"id":"T-%03d","title":"task-%d","status":"todo","priority":"normal","tags":[],"documents":[],"created_at":"2026-01-01T00:00:00.000Z","updated_at":"2026-01-01T00:00:%02d.000Z"}`, index+1, index, 59-index))
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	document := fmt.Sprintf(`{"schema_version":1,"next_id":%d,"tasks":[%s]}`, count+1, strings.Join(tasks, ","))
	if err := os.WriteFile(filepath.Join(directory, taskStorageFileName), []byte(document+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedTaskLine is the list line of task index (0-based) written by seedTaskFile.
func seedTaskLine(index int) string {
	return fmt.Sprintf("T-%03d todo normal task-%d updated:2026-01-01T00:00:%02d.000Z", index+1, index, 59-index)
}

// taskUpdatedStamp matches the update time of a list line, which the clock sets.
var taskUpdatedStamp = regexp.MustCompile(`updated:\S+`)

func taskFileBytes(t *testing.T, directory string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, taskStorageFileName))
	if err != nil {
		t.Fatalf("read task storage: %v", err)
	}
	return data
}

func TestNativeTaskBatchAppliesOpsInOrderAgainstOneDocument(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	for _, title := range []string{"one", "two", "three"} {
		if _, err := store.Create(TaskInput{Title: title, Status: TaskTodo, Priority: TaskPriorityNormal, Tags: []string{"x"}}, settings); err != nil {
			t.Fatal(err)
		}
	}
	output := runTaskToolV2(t, store, settings, 1, map[string]any{"ops": []any{
		map[string]any{"title": "four", "tags": []any{"y"}},
		map[string]any{"id": "T-001", "status": "IN PROGRESS", "priority": "high"},
		map[string]any{"action": "COMPLETE", "taskId": "2"},
		map[string]any{"action": "delete", "id": "t3"},
		map[string]any{"id": "T-001"},
		map[string]any{"action": "list"},
		map[string]any{"id": "T-004", "title": "four, renamed"},
	}})
	// v2 names how many ops were applied and the ids the batch added; only the reads (get, list)
	// have lines, numbered by their op.
	head, body := parseTaskV2Output(t, output)
	if len(head) != 2 || head["applied"] != float64(7) || fmt.Sprint(head["ids"]) != "[T-004]" {
		t.Fatalf("batch head = %#v:\n%s", head, output)
	}
	lines := strings.Split(body, "\n")
	if len(lines) != 4 {
		t.Fatalf("batch body:\n%s", body)
	}
	var got taskGetV2
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[0], "5 get ")), &got); err != nil || !strings.HasPrefix(lines[0], "5 get ") ||
		got.ID != "T-001" || got.Status != TaskInProgress || got.Priority != TaskPriorityHigh || got.Title != "one" || !slices.Equal(got.Tags, []string{"x"}) {
		t.Fatalf("batch get line %q decodes to %+v, error %v", lines[0], got, err)
	}
	// T-004 was added and T-001 updated by consecutive ops: their update times may tie at the
	// millisecond, so the order of the two list lines is not pinned here, only their text.
	listed := append([]string{}, lines[1:]...)
	slices.Sort(listed[1:])
	want := strings.Join([]string{
		"6 list 2 of 2",
		"  T-001 in-progress high one #x updated:",
		"  T-004 todo normal four #y updated:",
	}, "\n")
	listed = strings.Split(taskUpdatedStamp.ReplaceAllString(strings.Join(listed, "\n"), "updated:"), "\n")
	if strings.Join(listed, "\n") != want {
		t.Fatalf("batch lines:\n%s\nwant:\n%s", strings.Join(lines[1:], "\n"), want)
	}
	var document taskDocument
	if err := json.Unmarshal(taskFileBytes(t, settings.StorageDir), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Tasks) != 3 || document.NextID != 5 {
		t.Fatalf("stored document = %+v", document)
	}
	byID := map[string]TaskRecord{}
	for _, task := range document.Tasks {
		byID[task.ID] = task
	}
	if byID["T-001"].Status != TaskInProgress || byID["T-002"].Status != TaskDone || byID["T-004"].Title != "four, renamed" {
		t.Fatalf("stored tasks = %+v", byID)
	}
	if _, deleted := byID["T-003"]; deleted {
		t.Fatal("T-003 was not deleted")
	}
}

func TestNativeTaskBatchOfReadsIsRunNotApplied(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	if _, err := store.Create(TaskInput{Title: "done already", Status: TaskDone, Priority: TaskPriorityNormal, Tags: []string{}}, settings); err != nil {
		t.Fatal(err)
	}
	before := taskFileBytes(t, settings.StorageDir)
	output := runTaskToolV2(t, store, settings, 1, map[string]any{"ops": []any{
		map[string]any{"action": "get", "id": "T-001"},
		map[string]any{"action": "done", "id": "T-001"},
		map[string]any{"status": "all"},
	}})
	// A batch that changes nothing is run, not applied: its head says nothing was applied.
	if head, body := parseTaskV2Output(t, output); len(head) != 0 || !strings.HasPrefix(body, "1 get {") || !strings.Contains(body, "\n3 list 1 of 1\n  T-001 done normal done already") {
		t.Fatalf("a batch that changes nothing:\n%s", output)
	}
	if !bytes.Equal(before, taskFileBytes(t, settings.StorageDir)) {
		t.Fatal("a batch that changes nothing rewrote the file")
	}
}

func TestNativeTaskBatchFailureWritesNothing(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	settings.MaxTasks = 4
	store := NewTaskStore(settings.StorageDir)
	seedTaskFile(t, settings.StorageDir, 3)
	before := taskFileBytes(t, settings.StorageDir)
	cases := []struct {
		name     string
		ops      []any
		failedOp int
		opCode   string
		openIDs  string
	}{
		{"missing id", []any{
			map[string]any{"title": "four"},
			map[string]any{"id": "T-001", "status": "done"},
			map[string]any{"action": "done", "id": "T-009"},
		}, 3, "task_not_found", "[T-001 T-002 T-003]"},
		{"invalid op", []any{
			map[string]any{"id": "T-001", "status": "done"},
			map[string]any{"title": "four", "status": "blocked"},
		}, 2, "invalid_creation_status", ""},
		{"invalid id", []any{
			map[string]any{"action": "get", "id": "T-xyz"},
		}, 1, "invalid_task_id", ""},
		{"capacity", []any{
			map[string]any{"title": "four"},
			map[string]any{"title": "five"},
		}, 2, "task_storage_error", ""},
	}
	for index, test := range cases {
		output := runTaskToolV2(t, store, settings, 10+index, map[string]any{"ops": test.ops})
		head := v2HeadOf(t, output)
		fix, _ := head["fix"].(map[string]any)
		if head["error"] != "batch_failed" || head["op"] != float64(test.failedOp) || head["op_code"] != test.opCode || head["msg"] == "" || head["msg"] == nil {
			t.Errorf("%s: output = %s", test.name, output)
		}
		if got := fmt.Sprint(fix["one_of"]); (test.openIDs != "" && got != test.openIDs) || (test.openIDs == "" && fix != nil) {
			t.Errorf("%s: open ids = %q:\n%s", test.name, got, output)
		}
		if strings.Count(output, "\n") != 1 {
			t.Errorf("%s: a failed batch has a body:\n%s", test.name, output)
		}
		if !bytes.Equal(before, taskFileBytes(t, settings.StorageDir)) {
			t.Fatalf("%s: a failed batch changed the stored file", test.name)
		}
	}
	entries, err := os.ReadDir(settings.StorageDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Errorf("temporary file left behind: %s", entry.Name())
		}
	}
}

func TestNativeTaskBatchRefusals(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	settings.MaxBatchOps = 2
	store := NewTaskStore(settings.StorageDir)
	op := map[string]any{"title": "x"}

	output := runTaskToolV2(t, store, settings, 1, map[string]any{"ops": []any{op, op, op}})
	if head := v2HeadOf(t, output); head["error"] != "batch_too_large" || head["msg"] != "A batch holds at most 2 ops" || head["op"] != nil {
		t.Errorf("oversized batch:\n%s", output)
	}
	for index, extra := range []map[string]any{{"title": "y"}, {"action": "add"}, {"limit": 3}} {
		arguments := map[string]any{"ops": []any{op}}
		for key, value := range extra {
			arguments[key] = value
		}
		output = runTaskToolV2(t, store, settings, 2+index, arguments)
		if head := v2HeadOf(t, output); head["error"] != "invalid_batch" || head["msg"] != "items must be a list of 1 to 2 task objects and cannot be combined with other fields" || head["op"] != nil {
			t.Errorf("ops with %v:\n%s", extra, output)
		}
	}
	// Execute refuses what the schema would also refuse, for a caller that skips the schema.
	for index, ops := range [][]any{{}, {"not an object"}} {
		callID := "direct-invalid-batch-" + fmt.Sprint(index)
		res, err := executeNativeTask(context.Background(), map[string]any{"ops": ops}, tools.ExecutionContext{CallID: callID}, settings, store)
		if err != nil {
			t.Fatalf("direct ops %v error = %v", ops, err)
		}
		output, err := tools.Render(res)
		if err != nil || v2HeadOf(t, output)["error"] != "invalid_batch" {
			t.Errorf("direct ops %v = %q, error %v", ops, output, err)
		}
	}
	if output := runTaskToolV2(t, store, settings, 9, map[string]any{"ops": []any{}}); v2HeadOf(t, output)["error"] != "validation_failed" {
		t.Errorf("empty ops through the schema:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(settings.StorageDir, taskStorageFileName)); !os.IsNotExist(err) {
		t.Errorf("a refused batch created the task file: %v", err)
	}
}

func TestNativeTaskBatchListSectionsShareTheByteBudget(t *testing.T) {
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	store := NewTaskStore(settings.StorageDir)
	seedTaskFile(t, settings.StorageDir, 6)
	// The added task is the newest and is listed first: its line "  T-007 todo low added before
	// the lists is not cut updated:<24 bytes>" is 83 bytes and a seeded one is 59, a newline each:
	// the first section takes 144 of 210 and the second fits one more line, not two.
	settings.MaxListBytes = 210
	output := runTaskToolV2(t, store, settings, 1, map[string]any{"ops": []any{
		map[string]any{"title": "added before the lists is not cut", "priority": "low"},
		map[string]any{"action": "list", "limit": 2},
		map[string]any{"action": "list", "offset": 2, "limit": 4},
		map[string]any{"action": "list", "offset": 20},
	}})
	want := strings.Join([]string{
		"2 list 2 of 7, cursor 2",
		"  T-007 todo low added before the lists is not cut updated:",
		"  " + seedTaskLine(0),
		"3 list 1 of 7, cursor 3",
		"  " + seedTaskLine(1),
		"4 list 0 of 7",
	}, "\n")
	head, body := parseTaskV2Output(t, output)
	// The clock sets the update time of the added task only.
	body = regexp.MustCompile(`(not cut updated:)\S+`).ReplaceAllString(body, "$1")
	if body != want || head["applied"] != float64(4) || fmt.Sprint(head["ids"]) != "[T-007]" {
		t.Fatalf("batch lists:\n%s\nwant:\n%s", output, want)
	}
}
