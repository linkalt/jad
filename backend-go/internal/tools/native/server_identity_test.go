package native

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/tools"
)

// subagentCallAs calls the tool as the session with the given key.
func subagentCallAs(t *testing.T, catalog *tools.Catalog, sessionKey, arguments string) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_9", "name": "subagent", "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: sessionKey})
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

// sharedManagerCatalogs builds two tools over one manager, as two sessions that share a
// storage directory get.
// Every caller starts runs with a wait_ms of a few milliseconds that must expire into a
// handle, so the host has the explicit-wait_ms floor off.
func sharedManagerCatalogs(t *testing.T, launcher SubagentLauncher) (*tools.Catalog, *tools.Catalog, *SubagentManager) {
	t.Helper()
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	host := newShortBlockAsyncHost(t)
	build := func() *tools.Catalog {
		parent := withExecutors(t, readOnlyTool("read"))
		tool, err := newSubagentToolAsync(subagentSettings(agentNamed("explore")), parent, nil, launcher, nil, manager, host)
		if err != nil {
			t.Fatal(err)
		}
		return catalogWithAsync(t, host, parent, tool)
	}
	return build(), build(), manager
}

func TestSubagentRunBelongsToTheSessionThatStartedIt(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var cancelled atomic.Int64
	first, second, _ := sharedManagerCatalogs(t, blockedLauncher(release, &cancelled))

	id := runIDOf(t, subagentCallAs(t, first, "alpha", `{"task":"x","wait_ms":5}`))

	for name, arguments := range map[string]string{
		"status": `{"action":"status","id":"` + id + `"}`,
		"stop":   `{"action":"stop","id":"` + id + `"}`,
	} {
		if out := asyncCallAs(t, second, "beta", arguments); !strings.Contains(out, "unknown_handle") {
			t.Errorf("%s: another session reached the run:\n%s", name, out)
		}
	}
	if cancelled.Load() != 0 {
		t.Fatal("another session's stop cancelled the child")
	}
	if out := asyncCallAs(t, second, "beta", `{"action":"list"}`); strings.Contains(out, id) {
		t.Errorf("another session lists the run:\n%s", out)
	}
	if out := asyncCallAs(t, first, "alpha", `{"action":"list"}`); !strings.Contains(out, id) {
		t.Errorf("the owner does not list its run:\n%s", out)
	}
	if out := asyncCallAs(t, first, "alpha", `{"action":"status","id":"`+id+`"}`); !strings.Contains(out, "running") {
		t.Errorf("the owner cannot read its run:\n%s", out)
	}
}

func TestSubagentCancelOwnerStopsOnlyThatSessionsActiveRuns(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var cancelled atomic.Int64
	first, _, manager := sharedManagerCatalogs(t, blockedLauncher(release, &cancelled))

	mine := runIDOf(t, subagentCallAs(t, first, "alpha", `{"task":"one","wait_ms":5}`))
	other := runIDOf(t, subagentCallAs(t, first, "beta", `{"task":"two","wait_ms":5}`))

	if got := manager.CancelOwner("alpha"); got != 1 {
		t.Fatalf("CancelOwner(alpha) = %d, want 1", got)
	}
	if out := asyncCallAs(t, first, "alpha", `{"action":"wait","wait_ms":3000}`); !strings.Contains(out, mine) || !strings.Contains(out, "stopped") {
		t.Fatalf("the cancelled run did not end as stopped:\n%s", out)
	}
	if cancelled.Load() != 1 {
		t.Fatalf("%d children saw a cancellation, want 1", cancelled.Load())
	}
	if out := asyncCallAs(t, first, "beta", `{"action":"status","id":"`+other+`"}`); !strings.Contains(out, "running") {
		t.Fatalf("the other session's run was touched:\n%s", out)
	}
	// An ended run is not counted again, and a session with no runs is a no-op.
	if got := manager.CancelOwner("alpha"); got != 0 {
		t.Errorf("second CancelOwner(alpha) = %d, want 0 (already ended)", got)
	}
	if got := manager.CancelOwner("nobody"); got != 0 {
		t.Errorf("CancelOwner(nobody) = %d, want 0", got)
	}
}

func TestSubagentCancelOwnerOnANilManagerIsHarmless(t *testing.T) {
	var manager *SubagentManager
	if got := manager.CancelOwner("alpha"); got != 0 {
		t.Fatalf("CancelOwner on nil = %d, want 0", got)
	}
}

func TestSubagentCancelOwnerReachesAQueuedRun(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	settings := subagentSettings(agentNamed("explore"))
	settings.MaxConcurrent = 1
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	parent := withExecutors(t, readOnlyTool("read"))
	host := newShortBlockAsyncHost(t)
	tool, err := newSubagentToolAsync(settings, parent, nil, blockedLauncher(release, nil), nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	catalog := catalogWithAsync(t, host, parent, tool)
	subagentCallAs(t, catalog, "alpha", `{"task":"holds the slot","wait_ms":5}`)
	queued := runIDOf(t, subagentCallAs(t, catalog, "alpha", `{"task":"waits","wait_ms":5}`))
	if out := asyncCallAs(t, catalog, "alpha", `{"action":"status","id":"`+queued+`"}`); !strings.Contains(out, "queued") {
		t.Fatalf("second run is not queued:\n%s", out)
	}
	if got := manager.CancelOwner("alpha"); got != 2 {
		t.Fatalf("CancelOwner = %d, want 2 (one running, one queued)", got)
	}
	eventually(t, "the queued run to end as stopped", func() bool {
		return strings.Contains(asyncCallAs(t, catalog, "alpha", `{"action":"status","id":"`+queued+`"}`), "stopped")
	})
}

// A run that ends because an earlier cancel in the same CancelOwner call reached it is still
// one the call asked to stop, so it is counted.
func TestSubagentCancelOwnerCountsARunThatEndsDuringTheCall(t *testing.T) {
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	parentCtx, parentCancel := context.WithCancel(context.Background())
	childCtx, childCancel := context.WithCancel(parentCtx)
	defer childCancel()
	parent := &subagentRun{id: "sub_parent01", owner: "alpha", state: subagentRunRunning, ctx: parentCtx, cancel: parentCancel, done: make(chan struct{})}
	child := &subagentRun{id: "sub_child001", owner: "alpha", state: subagentRunRunning, ctx: childCtx, cancel: childCancel, done: make(chan struct{})}
	// The parent's cancel ends the child too, the way a nested run's context hangs off its parent's.
	parentCancelled := parent.cancel
	parent.cancel = func() {
		parentCancelled()
		child.setState(subagentRunStopped)
	}
	manager.runs[parent.id], manager.runs[child.id] = parent, child

	if got := manager.CancelOwner("alpha"); got != 2 {
		t.Fatalf("CancelOwner(alpha) = %d, want 2: the child was running when the call began", got)
	}
}

// A user stop of a sub-agent run that blocks its call keeps its reason, so the stopped result
// says why it ended, as a stopped handle does.
func TestSubagentCancelUnmanagedOwnerKeepsTheStopReason(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	tool, err := NewSubagentToolWithManager(subagentSettings(agentNamed("explore")), withExecutors(t, readOnlyTool("read")), blockedLauncher(release, nil), nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	// A run without a handle keeps its call waiting, so the call runs beside the test.
	done := make(chan string, 1)
	go func() { done <- subagentCall(t, catalog, `{"task":"one"}`) }()
	eventually(t, "the unmanaged run to be active", func() bool { return manager.CancelUnmanagedOwner(testSessionKey, "user_stop") > 0 })
	// The v2 text names the state; the reason is kept on the run, as a stopped handle keeps it.
	out := <-done
	head := v2HeadOf(t, out)
	id, _ := head["run"].(string)
	run := manager.byID(id)
	if head["state"] != "stopped" || run == nil || run.view().reason != "user_stop" {
		t.Fatalf("the stopped run does not say that it stopped, or why:\n%s", out)
	}
}

// A failed run keeps a bounded reason, the same bound the model's text has: the reason is
// stored in the manifest and handed to a remote peer by Outcome, so a provider's error body
// does not go there whole.
func TestSubagentFailedRunStoresABoundedReason(t *testing.T) {
	launcher := &fakeLauncher{run: func(context.Context, SubagentRequest) (SubagentResult, error) {
		return SubagentResult{}, errors.New("POST /v1/responses: 500 " + strings.Repeat("secret-body ", 200))
	}}
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	tool, err := NewSubagentToolWithManager(subagentSettings(agentNamed("explore")), withExecutors(t, readOnlyTool("read")), launcher, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	subagentCall(t, catalog, `{"task":"x"}`)
	runs := manager.allRuns()
	if len(runs) != 1 {
		t.Fatalf("manager holds %d runs, want 1", len(runs))
	}
	<-runs[0].done
	if _, _, reason := (&ExternalRun{run: runs[0]}).Outcome(); len(reason) > subagentReasonBytes+len("...") {
		t.Fatalf("the stored reason is %d bytes, want at most %d", len(reason), subagentReasonBytes+len("..."))
	}
}
