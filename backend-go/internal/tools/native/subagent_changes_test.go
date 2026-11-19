package native

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
)

// changesLauncher makes the child "write" the given files through the request's hook, the
// way exec's change scan does.
func changesLauncher(files ...string) *fakeLauncher {
	return &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		for _, file := range files {
			request.Execution.OnFileChange(file, "created")
		}
		return SubagentResult{Text: "done", Rounds: 2, Tokens: 10}, nil
	}}
}

func TestSubagentResultListsTheFilesAWriterChanged(t *testing.T) {
	settings := writeSettings(writerAgent("fixer", "read", "exec"))
	settings.ChangedFilesMax = 100
	catalog, _ := buildSubagentCatalogV2(t, settings, changesLauncher("src/a.go", "src/b.go", "src/a.go"), readOnlyTool("read"), writeTool("exec"))
	out := subagentCall(t, catalog, `{"task":"fix"}`)
	if head := v2HeadOf(t, out); !reflect.DeepEqual(head["changed"], []any{"src/a.go", "src/b.go"}) {
		t.Fatalf("the finished result does not list the files once each, in order:\n%s", out)
	}
	if strings.Contains(out, "changed_omitted") {
		t.Fatalf("nothing was left out:\n%s", out)
	}
}

func TestSubagentResultSaysWhenAWriterChangedNoFile(t *testing.T) {
	settings := writeSettings(writerAgent("fixer", "read", "exec"))
	settings.ChangedFilesMax = 100
	catalog, _ := buildSubagentCatalogV2(t, settings, changesLauncher(), readOnlyTool("read"), writeTool("exec"))
	out := subagentCall(t, catalog, `{"task":"fix"}`)
	// v2 has no "none" note: an empty list leaves the head with the run id alone, no changed key.
	if head := v2HeadOf(t, out); len(head) != 1 || head["run"] == nil {
		t.Fatalf("a writer that changed no file must report a bare run head:\n%s", out)
	}
}

func TestSubagentChangedFilesAreCappedAndTheRestCounted(t *testing.T) {
	settings := writeSettings(writerAgent("fixer", "read", "exec"))
	settings.ChangedFilesMax = 2
	catalog, _ := buildSubagentCatalogV2(t, settings, changesLauncher("a", "b", "c", "d", "a"), readOnlyTool("read"), writeTool("exec"))
	out := subagentCall(t, catalog, `{"task":"fix"}`)
	if head := v2HeadOf(t, out); !reflect.DeepEqual(head["changed"], []any{"a", "b"}) || head["changed_omitted"] != float64(2) {
		t.Fatalf("two kept, two counted (a repeat of a kept file is not a new file):\n%s", out)
	}
}

func TestSubagentChangedFilesOffAndReadersSayNothing(t *testing.T) {
	off := writeSettings(writerAgent("fixer", "read", "exec"))
	off.ChangedFilesMax = 0
	catalog, _ := buildSubagentCatalogV2(t, off, changesLauncher(), readOnlyTool("read"), writeTool("exec"))
	if out := subagentCall(t, catalog, `{"task":"fix"}`); strings.Contains(out, `"changed`) {
		t.Fatalf("changed_files_max 0 still printed a list:\n%s", out)
	}
	reader := writeSettings(writerAgent("reader", "read"))
	reader.ChangedFilesMax = 100
	launcher := &fakeLauncher{}
	catalog, _ = buildSubagentCatalogV2(t, reader, launcher, readOnlyTool("read"), writeTool("exec"))
	if out := subagentCall(t, catalog, `{"task":"look"}`); strings.Contains(out, `"changed`) {
		t.Fatalf("a read-only agent printed a file list:\n%s", out)
	}
	if launcher.requests[0].Execution.OnFileChange != nil {
		t.Fatal("a read-only child got a change hook")
	}
}

func TestSubagentCutOffWriterStillListsWhatItChanged(t *testing.T) {
	settings := writeSettings(writerAgent("fixer", "read", "exec"))
	settings.ChangedFilesMax = 100
	settings.Agents[0].TimeoutMS = 1000
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.Execution.OnFileChange("src/half.go", "created")
		<-ctx.Done()
		return SubagentResult{Text: "partway", Rounds: 1}, ctx.Err()
	}}
	catalog, _ := buildSubagentCatalogV2(t, settings, launcher, readOnlyTool("read"), writeTool("exec"))
	out := subagentCall(t, catalog, `{"task":"fix"}`)
	// v2 has no "some changes may already be made" note: the changed list in the head says it.
	head := v2HeadOf(t, out)
	if head["error"] != "subagent_timeout" || !reflect.DeepEqual(head["changed"], []any{"src/half.go"}) {
		t.Errorf("a cut-off writer must name the timeout and what it changed:\n%s", out)
	}
}

func TestSubagentChangedFilesSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	reported := make(chan struct{})
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.Execution.OnFileChange("src/kept.go", "edited")
		request.Execution.OnFileChange("src/more.go", "created")
		close(reported)
		<-ctx.Done()
		return SubagentResult{}, ctx.Err()
	}}
	first, manager := persistedWriterCatalog(t, dir, launcher)
	// A writer is never handed off, so its call blocks; the test lets it run in the
	// background and reads the manifest the way a restart would find it.
	callContext, stopCall := context.WithCancel(context.Background())
	callDone := make(chan struct{})
	go func() {
		defer close(callDone)
		call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_9", "name": "subagent", "arguments": `{"task":"fix"}`})
		_, _ = first.ExecuteFunctionCall(callContext, call, tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: "owner"})
	}()
	defer func() { stopCall(); <-callDone }()
	select {
	case <-reported:
	case <-time.After(5 * time.Second):
		t.Fatal("the child never ran")
	}
	var id string
	for deadline := time.Now().Add(5 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if views := manager.list("owner"); len(views) == 1 {
			id = views[0].id
		}
	}
	if id == "" {
		t.Fatal("no run was registered")
	}
	manifest := manifestOf(t, dir, id)
	if manifest.State != subagentRunRunning || len(manifest.Files) != 2 || manifest.Files[0].Path != "src/kept.go" || !manifest.Tracked {
		t.Fatalf("manifest = %+v; the changed files must be on disk while the run is still going", manifest)
	}

	// The process dies here: the first manager is not closed, so the manifest still
	// says running. A new manager over the same directory is the restart.
	_, second := persistedWriterCatalog(t, dir, &fakeLauncher{})
	out := restoredOutput(t, second, "owner", id)
	if !strings.Contains(out, "subagent_lost") || !strings.Contains(out, "written_files: src/kept.go (edited), src/more.go (created)") {
		t.Fatalf("a lost writer must still say which files it had changed:\n%s", out)
	}
}

func persistedWriterCatalog(t *testing.T, dir string, launcher SubagentLauncher) (*tools.Catalog, *SubagentManager) {
	t.Helper()
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: dir, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	settings := writeSettings(writerAgent("explore", "read", "exec"))
	settings.StorageDir = dir
	settings.PersistRuns = true
	settings.ChangedFilesMax = 100
	parent := withExecutors(t, readOnlyTool("read"), writeTool("exec"))
	tool, err := NewSubagentToolWithManager(settings, parent, launcher, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog(append(parent, tool))
	if err != nil {
		t.Fatal(err)
	}
	return catalog, manager
}

// The changed-file list is bounded in bytes as well as by count: a long list of long paths
// is cut to the result limit, and the files it leaves out are counted.
func TestSubagentChangedFilesListIsCutToTheResultLimit(t *testing.T) {
	settings := writeSettings(writerAgent("fixer", "read", "exec"))
	settings.ChangedFilesMax, settings.ResultMaxBytes = 100, 512
	var files []string
	for i := range 40 {
		files = append(files, fmt.Sprintf("generated/%03d/%s.go", i, strings.Repeat("deep", 20)))
	}
	catalog, _ := buildSubagentCatalogV2(t, settings, changesLauncher(files...), readOnlyTool("read"), writeTool("exec"))
	out := subagentCall(t, catalog, `{"task":"fix"}`)
	head := v2HeadOf(t, out)
	changed, _ := head["changed"].([]any)
	list, _ := json.Marshal(changed)
	if len(list) > 512 {
		t.Fatalf("the changed list is %d bytes, over result_max_bytes 512:\n%s", len(list), out)
	}
	kept := len(changed)
	if kept == 0 || kept == 40 || head["changed_omitted"] != float64(40-kept) {
		t.Fatalf("the %d files the cut left out are not all counted (kept %d):\n%s", 40-kept, kept, out)
	}
}

// The byte count that decides whether a file fits is the length of the list it would make.
func TestSubagentChangedFilesByteCountIsTheLengthOfTheList(t *testing.T) {
	files := []subagentFileChange{{Path: "a.go", Action: "created"}, {Path: "src/b.go", Action: "edited"}}
	more := subagentFileChange{Path: "c/d.go", Action: "created"}
	if got, want := filesValueBytes(files, more), len(filesValue(append(append([]subagentFileChange(nil), files...), more))); got != int64(want) {
		t.Fatalf("filesValueBytes = %d, the list is %d bytes", got, want)
	}
	if got, want := filesValueBytes(nil, more), len(filesValue([]subagentFileChange{more})); got != int64(want) {
		t.Fatalf("filesValueBytes of the first file = %d, the list is %d bytes", got, want)
	}
}
