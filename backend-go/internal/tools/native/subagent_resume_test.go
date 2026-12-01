package native

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
)

// persistedCatalogV2 is persistedCatalog with the catalog bound to the v2 result format.
func persistedCatalogV2(t *testing.T, dir string, launcher SubagentLauncher, keep int) (*tools.Catalog, *SubagentManager) {
	t.Helper()
	catalog, manager := persistedCatalog(t, dir, launcher, keep)
	return catalog, manager
}

// finishedSource runs one task to its end under owner and returns the id of the finished run.
func finishedSource(t *testing.T, catalog *tools.Catalog, manager *SubagentManager, owner string) string {
	t.Helper()
	return startedRunID(t, catalog, manager, owner, `{"task":"first"}`)
}

// resumeCall runs one subagent call under owner and returns the rendered output.
func resumeCall(t *testing.T, catalog *tools.Catalog, owner, arguments string) string {
	t.Helper()
	return subagentCallAs(t, catalog, owner, arguments)
}

func TestResumeOfAnUnknownOrOtherOwnersRunIsUnknown(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalogV2(t, root, &fakeLauncher{}, 10)
	id := finishedSource(t, catalog, manager, testSessionKey)
	for name, args := range map[string]string{
		"unknown id":       `{"resume":"sub_ffffffff","task":"more"}`,
		"other owner's id": `{"resume":"` + id + `","task":"more"}`,
	} {
		t.Run(name, func(t *testing.T) {
			owner := testSessionKey
			if name == "other owner's id" {
				owner = "someone-else"
			}
			out := resumeCall(t, catalog, owner, args)
			if !strings.HasPrefix(out, `{"error":"unknown_run"`) {
				t.Fatalf("output = %s, want unknown_run", out)
			}
		})
	}
}

// A non-string resume is rejected by the schema before the call reaches the code, so it never
// starts a plain run either.
func TestResumeMustBeAString(t *testing.T) {
	root := t.TempDir()
	launched := 0
	catalog, _ := persistedCatalogV2(t, root, &fakeLauncher{run: func(context.Context, SubagentRequest) (SubagentResult, error) {
		launched++
		return SubagentResult{Text: "unreachable"}, nil
	}}, 10)
	out := resumeCall(t, catalog, testSessionKey, `{"resume":5,"task":"more"}`)
	if !strings.HasPrefix(out, `{"error":"validation_failed"`) || !strings.Contains(out, "resume") {
		t.Fatalf("output = %s, want a schema rejection", out)
	}
	if launched != 0 {
		t.Fatalf("launched %d runs, want none", launched)
	}
}

// transcribingLauncher is a child that writes a transcript and answers. Its folder is unique to
// the run, as the real launcher's is, so two runs of one call never share a folder.
func transcribingLauncher(t *testing.T, root string) *fakeLauncher {
	var mu sync.Mutex
	runs := 0
	return &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		mu.Lock()
		runs++
		name := fmt.Sprintf("call-%s-%d", request.CallID, runs)
		mu.Unlock()
		// A run goroutine: t.Fatal is not allowed here, so the failure is the run's error.
		dir, err := writeTranscriptErr(root, name, "the answer")
		if err != nil {
			return SubagentResult{}, err
		}
		request.OnTranscript(dir)
		return SubagentResult{Text: "the answer", Rounds: 1}, nil
	}}
}

func TestResumeLeavesTheSourceRunUnchanged(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalogV2(t, root, transcribingLauncher(t, root), 10)
	id := finishedSource(t, catalog, manager, testSessionKey)
	before, err := os.ReadFile(filepath.Join(manifestDirOf(root), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	out := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if v2HeadOf(t, out)["resumed_from"] != id {
		t.Fatalf("result does not name the source run:\n%s", out)
	}
	after, err := os.ReadFile(filepath.Join(manifestDirOf(root), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("the source manifest changed:\n before %s\n after  %s", before, after)
	}
}

func manifestDirOf(root string) string { return filepath.Join(root, subagentManifestDir) }

func TestResumeRefusesARunThatIsNotFinished(t *testing.T) {
	root := t.TempDir()
	release := make(chan struct{})
	defer close(release)
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(writeTranscript(t, root, "call-running", "still going"))
		select {
		case <-release:
		case <-ctx.Done():
		}
		return SubagentResult{Text: "done", Rounds: 1}, nil
	}}
	host := newShortBlockAsyncHost(t)
	settings := subagentSettings(agentNamed("explore"))
	settings.StorageDir = root
	settings.PersistRuns = true
	settings.KeepFinished = 10
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	parent := withExecutors(t, readOnlyTool("read"))
	tool, err := newSubagentToolAsync(settings, parent, nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	catalog := catalogWithAsync(t, host, parent, tool)
	out := subagentCallAs(t, catalog, testSessionKey, `{"task":"slow","wait_ms":5}`)
	id := runIDOf(t, out)
	if state := manager.byID(id).view().state; state != subagentRunRunning {
		t.Fatalf("source state = %q, want running", state)
	}
	got := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if !strings.HasPrefix(got, `{"error":"resume_active"`) {
		t.Fatalf("a running source was not refused:\n%s", got)
	}
}

func TestResumeRefusesAnAgentThatIsNotTheSourcesAndInheritsWhenOmitted(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalogV2(t, root, transcribingLauncher(t, root), 10)
	id := finishedSource(t, catalog, manager, testSessionKey)
	mismatch := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more","agent":"other"}`)
	if !strings.Contains(mismatch, "resume_agent_mismatch") {
		t.Fatalf("a different agent was not refused:\n%s", mismatch)
	}
	inherited := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if v2HeadOf(t, inherited)["resumed_from"] != id {
		t.Fatalf("omitting agent did not inherit the source's agent:\n%s", inherited)
	}
}

func TestResumeRefusesASourceWithAnUnansweredToolCall(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	id := finishedSource(t, catalog, manager, testSessionKey)
	dir := manifestOf(t, root, id).Dir
	open := `{"type":"function_call","call_id":"c_open","name":"read","arguments":"{}"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, subagentResumeFile), []byte(open), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if !strings.Contains(got, "resume_unanswered_call") {
		t.Fatalf("an unanswered call was not refused:\n%s", got)
	}
}

func TestResumeRefusesAMissingTranscriptAndSaysItIsGone(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalogV2(t, root, transcribingLauncher(t, root), 10)
	id := finishedSource(t, catalog, manager, testSessionKey)
	if err := os.RemoveAll(manifestOf(t, root, id).Dir); err != nil {
		t.Fatal(err)
	}
	got := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if !strings.HasPrefix(got, `{"error":"unknown_run"`) {
		t.Fatalf("a missing transcript was not refused as gone:\n%s", got)
	}
}

func TestResumeRefusesALostRun(t *testing.T) {
	root := t.TempDir()
	transcript := writeTranscript(t, root, "call-lost", "partial work")
	release := make(chan struct{})
	defer close(release)
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(transcript)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return SubagentResult{}, ctx.Err()
	}}
	firstManager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = firstManager.Close() })
	host := newShortBlockAsyncHost(t)
	settings := subagentSettings(agentNamed("explore"))
	settings.StorageDir = root
	settings.PersistRuns = true
	parent := withExecutors(t, readOnlyTool("read"))
	firstTool, err := newSubagentToolAsync(settings, parent, nil, launcher, nil, firstManager, host)
	if err != nil {
		t.Fatal(err)
	}
	first := catalogWithAsync(t, host, parent, firstTool)
	id := runIDOf(t, subagentCallAs(t, first, testSessionKey, `{"task":"slow","wait_ms":5}`))
	// The server dies here: the manifest still says running. The restart reads it as lost.
	catalog, _ := persistedCatalogV2(t, root, &fakeLauncher{}, 10)
	got := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more"}`)
	if !strings.HasPrefix(got, `{"error":"resume_lost"`) {
		t.Fatalf("a lost run was not refused:\n%s", got)
	}
}

func TestResumedTranscriptSurvivesPruningTheSource(t *testing.T) {
	root := t.TempDir()
	// keep is 2: the resumed run and the newest other run stay; the source is the oldest and is pruned.
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 2)
	// Pruning deletes a dropped run's folder only when delete_transcripts is on.
	manager.DeleteTranscriptsUnder(root)
	source := finishedSource(t, catalog, manager, testSessionKey)
	sourceDir := manifestOf(t, root, source).Dir
	resumed := startedRunID(t, catalog, manager, testSessionKey, `{"resume":"`+source+`","task":"more"}`)
	finishedSource(t, catalog, manager, testSessionKey)
	if _, err := os.Stat(sourceDir); err == nil {
		t.Fatal("the source folder was not pruned, so the test proves nothing")
	}
	dir := manifestOf(t, root, resumed).Dir
	if _, err := os.Stat(filepath.Join(dir, subagentResumeFile)); err != nil {
		t.Fatalf("the resumed transcript is gone after the source was pruned: %v", err)
	}
}

func TestResumedRunIsAnAsyncHandleAndWaitStatusStopWorkOnIt(t *testing.T) {
	root := t.TempDir()
	host := newTestAsyncHost(t)
	settings := subagentSettings(agentNamed("explore"))
	settings.StorageDir = root
	settings.PersistRuns = true
	settings.KeepFinished = 10
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	parent := withExecutors(t, readOnlyTool("read"))
	launcher := transcribingLauncher(t, root)
	tool, err := newSubagentToolAsync(settings, parent, nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	catalog := catalogWithAsync(t, host, parent, tool)
	source := finishedSource(t, catalog, manager, testSessionKey)
	// The source has ended; only the resumed run is held until its handle is in hand.
	open := holdUntilHandle(t, launcher)
	out := resumeCall(t, catalog, testSessionKey, `{"resume":"`+source+`","task":"more","wait_ms":0}`)
	resumed := runIDOf(t, out)
	if v2HeadOf(t, out)["resumed_from"] != source {
		t.Fatalf("result lacks resumed_from:\n%s", out)
	}
	if got := manager.byID(resumed); got == nil || got.resumedFrom != source {
		t.Fatalf("the resumed run does not name its source: %+v", got)
	}
	// Status: the held resumed run is an async handle that is still running.
	if status := asyncCall(t, catalog, `{"action":"status","ids":["`+resumed+`"]}`); !strings.Contains(status, "running") {
		t.Fatalf("status of the held resumed run:\n%s", status)
	}
	// Wait: once released it finishes, and by then its transcript and manifest are written, so
	// nothing of it outlives the test's temp dir.
	open()
	waited := asyncCall(t, catalog, `{"action":"wait","ids":["`+resumed+`"],"wait_ms":60000}`)
	if !strings.Contains(waited, "== "+resumed+" done") {
		t.Fatalf("wait did not end the resumed run:\n%s", waited)
	}
	// Stop: a second resumed run, held again, is stopped through the async tool and has ended
	// before the test returns. Its gate is never opened by the test: the stop ends the run.
	holdUntilHandle(t, launcher)
	second := runIDOf(t, resumeCall(t, catalog, testSessionKey, `{"resume":"`+source+`","task":"again","wait_ms":0}`))
	if second == resumed {
		t.Fatalf("the second resume reused run %s", resumed)
	}
	if stopped := asyncCall(t, catalog, `{"action":"stop","ids":["`+second+`"]}`); !strings.HasPrefix(stopped, `{"state":"stopped"`) {
		t.Fatalf("stop result:\n%s", stopped)
	}
	got := manager.byID(second)
	if got == nil {
		t.Fatalf("the second resumed run %s is unknown", second)
	}
	<-got.done
	if got.active() {
		t.Fatalf("the stopped run is still active: %+v", got)
	}
}

func TestAChildCannotResumeARun(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	source := finishedSource(t, catalog, manager, testSessionKey)
	// A child with depth 1 names a run of its session: the refusal comes before any lookup.
	launcher := &fakeLauncher{}
	_, tool := buildSubagentCatalogFrom(t, subagentSettings(agentNamed("explore")), launcher, readOnlyTool("read"))
	out, err := execToolText(tool, context.Background(), map[string]any{"task": "more", "resume": source}, tools.ExecutionContext{CallID: "c", SessionKey: testSessionKey, AgentDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "resume_in_child") {
		t.Fatalf("a child's resume was not refused:\n%s", out)
	}
	if len(launcher.requests) != 0 {
		t.Fatalf("a refused child resume still started a child: %d", len(launcher.requests))
	}
}

func TestResumedRunsTranscriptIsItsOwnFolderAndHoldsTheSeededHistory(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	source := finishedSource(t, catalog, manager, testSessionKey)
	resumed := startedRunID(t, catalog, manager, testSessionKey, `{"resume":"`+source+`","task":"more"}`)
	dir, owner, found := manager.RunTranscript(resumed)
	if !found || owner != testSessionKey {
		t.Fatalf("RunTranscript(%s) = %q, %q, %v", resumed, dir, owner, found)
	}
	if dir == manifestOf(t, root, source).Dir {
		t.Fatal("the resumed run's transcript is the source's folder")
	}
	data, err := os.ReadFile(filepath.Join(dir, subagentResumeFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "task") {
		t.Fatalf("the resumed transcript does not hold the seeded history:\n%s", data)
	}
}

func TestConfigNoteSurvivesARestart(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	source := finishedSource(t, catalog, manager, testSessionKey)
	// The source ran with an older definition: its fingerprint differs from the agent's now.
	manager.byID(source).config = "fingerprint-of-an-older-definition"
	resumed := startedRunID(t, catalog, manager, testSessionKey, `{"resume":"`+source+`","task":"more"}`)
	if got := manager.byID(resumed).view().configNote; got == "" {
		t.Fatal("the resume made no config note")
	}
	// The server restarts: the note is rebuilt from the manifest and must still be there.
	restarted := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = restarted.Close() })
	if got := restarted.byID(resumed).view().configNote; got == "" {
		t.Fatal("the config note of a resumed run is lost on a restart")
	}
}

func TestResumeWithMatchingOrMissingFingerprintMakesNoConfigNote(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	source := finishedSource(t, catalog, manager, testSessionKey)
	// The source's fingerprint is the agent's own: a resume with an unchanged definition has no note.
	matching := startedRunID(t, catalog, manager, testSessionKey, `{"resume":"`+source+`","task":"more"}`)
	if got := manager.byID(matching).view().configNote; got != "" {
		t.Fatalf("an unchanged definition made a config note: %q", got)
	}
	// A source written before the field existed has no fingerprint, so there is nothing to compare.
	manager.byID(source).config = ""
	missing := startedRunID(t, catalog, manager, testSessionKey, `{"resume":"`+source+`","task":"more"}`)
	if got := manager.byID(missing).view().configNote; got != "" {
		t.Fatalf("a source without a fingerprint made a config note: %q", got)
	}
}

func TestResumedLocalRunAsyncWaitNamesItsSourceAndConfigNote(t *testing.T) {
	root := t.TempDir()
	host := newTestAsyncHost(t)
	settings := subagentSettings(agentNamed("explore"))
	settings.StorageDir = root
	settings.PersistRuns = true
	settings.KeepFinished = 10
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	parent := withExecutors(t, readOnlyTool("read"))
	launcher := transcribingLauncher(t, root)
	tool, err := newSubagentToolAsync(settings, parent, nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	catalog := catalogWithAsync(t, host, parent, tool)
	source := finishedSource(t, catalog, manager, testSessionKey)
	// The source was written under another agent definition, so the resume carries a config note.
	manager.byID(source).config = "an older definition"
	// The source has ended; only the resumed run is held until its handle is in hand.
	open := holdUntilHandle(t, launcher)
	out := resumeCall(t, catalog, testSessionKey, `{"resume":"`+source+`","task":"more","wait_ms":0}`)
	resumed := runIDOf(t, out)
	open()
	waited := asyncWait(t, catalog)
	if !strings.Contains(waited, resumed) {
		t.Fatalf("the async wait does not report the resumed run %s:\n%s", resumed, waited)
	}
	for _, want := range []string{"resumed_from: " + source + "\n", "config_note: The agent definition changed"} {
		if !strings.Contains(waited, want) {
			t.Fatalf("the async wait of a resumed local run lacks %s:\n%s", want, waited)
		}
	}
}
