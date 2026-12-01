package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

var testExtensionSpec = extension.AsyncSpec{Kind: "ext_search", IDPrefix: "xs_", Noun: "Search", LabelPrefix: "search: "}

// newExtensionAsyncFixture is a real host with config cfg, the async tool on it and a runner of
// testExtensionSpec bound to it.
func newExtensionAsyncFixture(t *testing.T, cfg asyncmgr.Config, spec extension.AsyncSpec) (*AsyncHost, tools.Tool, *extension.AsyncRunner) {
	t.Helper()
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := extension.BindAsync(host.ExtensionAsyncHost(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return host, tool, runner
}

func extensionWait(ms int64) *int64 { return &ms }

// blockingRun reports progress, says it started, and ends when release closes (done) or its
// context ends (an error result).
func blockingRun(started chan<- struct{}, release <-chan struct{}) func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
	return func(ctx context.Context, report *extension.AsyncReporter) extension.AsyncOutcome {
		report.Progress("page 1 of 3 fetched")
		report.SetDetail("query: golang")
		close(started)
		select {
		case <-release:
			return extension.AsyncOutcome{Result: tools.Result{Body: "three results"}}
		case <-ctx.Done():
			return extension.AsyncOutcome{Result: tools.ExecutionErrorResult("", tools.StatusError, "search_stopped", "")}
		}
	}
}

func extensionRunID(t *testing.T, res tools.Result) string {
	t.Helper()
	if len(res.Head) == 0 || res.Head[0].Key != "run" {
		t.Fatalf("no run head in %+v", res)
	}
	id, _ := res.Head[0].Value.(string)
	if !strings.HasPrefix(id, "xs_") || res.Meta.Ref != id {
		t.Fatalf("run id %q, ref %q", id, res.Meta.Ref)
	}
	return id
}

func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExtensionAsyncNilHostRunsInCall(t *testing.T) {
	var host *AsyncHost
	if host.ExtensionAsyncHost() != nil {
		t.Fatal("a nil host must give an untyped nil interface")
	}
	if err := host.AttachExtensionAsync(testExtensionSpec); err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{SessionKey: "s1"}
	run := func(_ context.Context, report *extension.AsyncReporter) extension.AsyncOutcome {
		report.Progress("ignored")
		report.MarkRunning()
		return extension.AsyncOutcome{Result: tools.Result{Body: "in call"}}
	}
	for name, h := range map[string]extension.AsyncHost{"untyped": host.ExtensionAsyncHost(), "typed": host} {
		runner, err := extension.BindAsync(h, testExtensionSpec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		res, err := runner.Start(context.Background(), extension.AsyncRequest{Execution: execution, WaitMs: extensionWait(0), Run: run})
		if err != nil || res.Body != "in call" || res.Meta.State != "" {
			t.Fatalf("%s: result %+v err %v", name, res, err)
		}
	}
	if res, _ := host.StartExtensionAsync(context.Background(), testExtensionSpec, extension.AsyncRequest{}); res.Error != "internal_error" {
		t.Fatalf("a request with no run = %+v", res)
	}
}

func TestExtensionAsyncCallThatCannotOwnHandlesRunsInCall(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	for name, execution := range map[string]tools.ExecutionContext{
		"no session":                           {CallID: "c1"},
		"child without async tool":             {CallID: "c1", SessionKey: "s1", ProcessOwner: "run_1"},
		"child without async tool, no session": {CallID: "c1", ProcessOwner: "run_1", ProcessAsync: false},
	} {
		res, err := runner.Start(context.Background(), extension.AsyncRequest{Execution: execution, WaitMs: extensionWait(0), Run: func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
			return extension.AsyncOutcome{Result: tools.Result{Body: "sync"}}
		}})
		if err != nil || res.Body != "sync" {
			t.Fatalf("%s: result %+v err %v", name, res, err)
		}
	}
	host.mu.Lock()
	runs := len(host.extRuns)
	host.mu.Unlock()
	listed, err := host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all"})
	if err != nil || runs != 0 || len(listed.Items) != 0 {
		t.Fatalf("a call that cannot own handles left runs %d, items %+v (err %v)", runs, listed.Items, err)
	}
}

func TestExtensionAsyncLifecycleThroughAsyncTool(t *testing.T) {
	host, asyncTool, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	started, release := make(chan struct{}), make(chan struct{})
	res, err := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{CallID: "c1", SessionKey: "s1"},
		Label:     extension.FormatAsyncLabel(runner.Spec(), "golang"),
		Tags:      []string{"web"},
		WaitMs:    extensionWait(0),
		Run:       blockingRun(started, release),
	})
	if err != nil || res.Meta.State != "running" || !res.Meta.OK {
		t.Fatalf("start = %+v err %v", res, err)
	}
	id := extensionRunID(t, res)
	<-started

	status := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "status", "id": id})
	for _, want := range []string{id + " running", "page 1 of 3 fetched", "search: golang is running", "query: golang"} {
		if !strings.Contains(status, want) {
			t.Errorf("status lacks %q:\n%s", want, status)
		}
	}
	again := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "status", "id": id})
	if !strings.Contains(again, "no new progress since") || !strings.Contains(again, "page 1 of 3 fetched") {
		t.Errorf("a second status must say nothing new:\n%s", again)
	}
	if full := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "status", "id": id, "full_tail": true}); !strings.Contains(full, "page 1 of 3 fetched") || strings.Contains(full, "no new progress since") {
		t.Errorf("full_tail must show the current progress again, not say nothing is new:\n%s", full)
	}
	if list := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "list"}); !strings.Contains(list, id) || !strings.Contains(list, "ext_search") {
		t.Errorf("list = %s", list)
	}
	if other := callAsyncV2(t, asyncTool, "s2", map[string]any{"action": "status", "id": id}); !strings.Contains(other, "unknown_handle") {
		t.Errorf("another session sees the handle:\n%s", other)
	}

	close(release)
	waited := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, id) || !strings.Contains(waited, "three results") {
		t.Fatalf("wait = %s", waited)
	}
	entry, err := host.Manager().Status("s1", id)
	if err != nil || entry.State != asyncmgr.StateDone || !entry.OK || entry.Ref == "" || entry.Bytes == 0 {
		t.Fatalf("entry = %+v err %v", entry, err)
	}
	if data, err := os.ReadFile(entry.Ref); err != nil || !strings.Contains(string(data), "three results") || filepath.Base(filepath.Dir(entry.Ref)) != "ext_search" {
		t.Fatalf("result file %s: %q %v", entry.Ref, data, err)
	}
	driver := host.Manager().Driver("ext_search").(asyncmgr.Detailer)
	if detail := driver.Detail(id, 4096); !strings.Contains(detail, "three results") {
		t.Fatalf("finished detail = %q", detail)
	}
	if driver.Detail("other_1", 4096) != "" {
		t.Fatal("detail of another prefix")
	}
	if host.extensionRun(id) != nil {
		t.Fatal("finished run still recorded")
	}
}

func TestExtensionAsyncStopThroughAsyncTool(t *testing.T) {
	host, asyncTool, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	started := make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(started, nil)})
	id := extensionRunID(t, res)
	<-started
	stopped := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "stop", "id": id})
	if !strings.Contains(stopped, `"state":"stopped"`) {
		t.Fatalf("stop = %s", stopped)
	}
	entry, err := host.Manager().Status("s1", id)
	if err != nil || entry.State != asyncmgr.StateStopped || entry.Reason == "" || entry.Code != "search_stopped" {
		t.Fatalf("entry = %+v err %v", entry, err)
	}
}

func TestExtensionAsyncFastRunReturnsItsResult(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	ok := false
	res, err := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"},
		Run: func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
			return extension.AsyncOutcome{Result: tools.Result{Body: "quick", Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, OK: &ok, Summary: "quick summary"}
		},
	})
	if err != nil || res.Body != "quick" || res.Meta.State != "" || len(res.Head) != 0 {
		t.Fatalf("result %+v err %v", res, err)
	}
	waited, err := host.Manager().Wait(context.Background(), "s1", nil, 0)
	if err != nil || len(waited.Signals) != 0 {
		t.Fatalf("a result the call returned must be read: %+v err %v", waited, err)
	}
	listed, _ := host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all"})
	if len(listed.Items) != 1 || listed.Items[0].State != asyncmgr.StateDone {
		t.Fatalf("list = %+v", listed.Items)
	}
	entry, _ := host.Manager().Status("s1", listed.Items[0].ID)
	if entry.OK {
		t.Fatalf("the outcome's OK must win: %+v", entry)
	}
}

func TestExtensionAsyncQueuedThenRunning(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	begin, release := make(chan struct{}), make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Queued: true,
		Run: func(_ context.Context, report *extension.AsyncReporter) extension.AsyncOutcome {
			<-begin
			report.MarkRunning()
			<-release
			return extension.AsyncOutcome{Result: tools.Result{Body: "ok"}}
		},
	})
	if res.Meta.State != "queued" {
		t.Fatalf("start = %+v", res)
	}
	id := extensionRunID(t, res)
	stateOf := func() asyncmgr.State {
		_, state, _, _ := host.Manager().LiveInfo("s1", id)
		return state
	}
	if stateOf() != asyncmgr.StateQueued {
		t.Fatalf("state = %s", stateOf())
	}
	close(begin)
	waitFor(t, "running", func() bool { return stateOf() == asyncmgr.StateRunning })
	close(release)
	waitFor(t, "done", func() bool { e, _ := host.Manager().Status("s1", id); return e.State == asyncmgr.StateDone })
}

func TestExtensionAsyncPanicFailsTheHandle(t *testing.T) {
	host, asyncTool, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	release := make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0),
		Run: func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
			<-release
			panic("boom")
		},
	})
	id := extensionRunID(t, res)
	close(release)
	waited := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, id) {
		t.Fatalf("wait = %s", waited)
	}
	entry, err := host.Manager().Status("s1", id)
	if err != nil || entry.State != asyncmgr.StateFailed || entry.Code != "internal_error" {
		t.Fatalf("entry = %+v err %v", entry, err)
	}
	if host.extensionRun(id) != nil {
		t.Fatal("panicked run still recorded")
	}

	// A panic within the block returns the failure as the call's result.
	fast, err := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"},
		Run:       func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome { panic("fast boom") },
	})
	if err != nil || fast.Error != "internal_error" || !fast.Retry {
		t.Fatalf("fast panic = %+v err %v", fast, err)
	}
}

func TestExtensionAsyncCapacity(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.MaxHandles = 1
	host, _, runner := newExtensionAsyncFixture(t, cfg, testExtensionSpec)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	first, _ := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(started, release)})
	extensionRunID(t, first)
	second, err := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(make(chan struct{}), release)})
	if err != nil || second.Error != "async_capacity_reached" {
		t.Fatalf("second = %+v err %v", second, err)
	}
	host.mu.Lock()
	runs := len(host.extRuns)
	host.mu.Unlock()
	if runs != 1 {
		t.Fatalf("a refused run stays recorded: %d runs", runs)
	}
}

func TestExtensionAsyncBlock(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.DefaultWaitMs, cfg.MinWaitMs, cfg.MaxWaitMs = 100, 50, 1000
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	ms := time.Millisecond
	for _, tc := range []struct {
		name     string
		spec     int64
		wait     *int64
		batching bool
		want     time.Duration
	}{
		{"async default", 0, nil, false, 100 * ms},
		{"spec default", 700, nil, false, 700 * ms},
		{"spec default capped", 5000, nil, false, 1000 * ms},
		{"batch waiting takes async default", 700, nil, true, 100 * ms},
		{"wait zero", 700, extensionWait(0), false, 0},
		{"wait floored", 700, extensionWait(10), true, 50 * ms},
		{"wait capped", 0, extensionWait(9000), false, 1000 * ms},
	} {
		spec := testExtensionSpec
		spec.DefaultWaitMs = tc.spec
		got := host.extensionBlock(spec, extension.AsyncRequest{WaitMs: tc.wait, Execution: tools.ExecutionContext{BatchWaiting: tc.batching}})
		if got != tc.want {
			t.Errorf("%s: block %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExtensionAsyncBatchWaitingReturnsHandleEarly(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.DefaultWaitMs, cfg.MinWaitMs = 20, 0
	spec := testExtensionSpec
	spec.DefaultWaitMs = 60_000
	_, _, runner := newExtensionAsyncFixture(t, cfg, spec)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	begun := time.Now()
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1", BatchWaiting: true}, Run: blockingRun(started, release)})
	if res.Meta.State != "running" || time.Since(begun) > 10*time.Second {
		t.Fatalf("held call result %+v after %v", res, time.Since(begun))
	}
	<-started
	if !strings.Contains(res.Body, "running") {
		t.Fatalf("the running result shows no progress block: %q", res.Body)
	}
}

func TestExtensionAsyncSubagentOwnerAndLineageCancel(t *testing.T) {
	host, asyncTool, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	started := make(chan struct{})
	ctx := WithRunLineage(context.Background(), []string{"k1"})
	res, _ := runner.Start(ctx, extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1", ProcessOwner: "run_7", ProcessAsync: true}, WaitMs: extensionWait(0), Run: blockingRun(started, nil)})
	id := extensionRunID(t, res)
	<-started
	if _, err := host.Manager().Status("run_7", id); err != nil {
		t.Fatalf("the child's run does not own the handle: %v", err)
	}
	if out := callAsyncV2(t, asyncTool, "s1", map[string]any{"action": "status", "id": id}); !strings.Contains(out, "unknown_handle") {
		t.Fatalf("the session sees the child's handle:\n%s", out)
	}
	if n := host.Manager().CancelLineage(keyIs("k1"), "caller_stopped"); n != 1 {
		t.Fatalf("lineage cancel reached %d handles", n)
	}
	waitFor(t, "stopped", func() bool { e, _ := host.Manager().Status("run_7", id); return e.State == asyncmgr.StateStopped })
	entry, _ := host.Manager().Status("run_7", id)
	if entry.Reason != "caller_stopped" {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestExtensionAsyncCallCancelLeavesTheRunGoing(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	started, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := runner.Start(ctx, extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(60_000), Run: blockingRun(started, release)})
	if err == nil {
		t.Fatal("a cancelled call must report its context")
	}
	listed, _ := host.Manager().List(asyncmgr.ListQuery{Owner: "s1"})
	if len(listed.Items) != 1 || listed.Items[0].State != asyncmgr.StateRunning {
		t.Fatalf("the run must outlive the call: %+v", listed.Items)
	}
	close(release)
	id := listed.Items[0].ID
	waitFor(t, "done", func() bool { e, _ := host.Manager().Status("s1", id); return e.State == asyncmgr.StateDone })
}

func TestExtensionAsyncCloseStopsWaitsAndRefuses(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	started := make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(started, nil)})
	id := extensionRunID(t, res)
	<-started
	run := host.extensionRun(id)
	host.Close()
	select {
	case <-run.done:
	default:
		t.Fatal("Close returned before the stopped run's goroutine ended")
	}
	if run.stopReason() == "" {
		t.Fatal("the run was not stopped")
	}
	refused, err := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(make(chan struct{}), nil)})
	if err != nil || refused.Error != "spawn_failed" {
		t.Fatalf("a start after Close = %+v err %v", refused, err)
	}
}

func TestExtensionAsyncCloseIsBoundedByStopBound(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.StopWaitMs = 0
	spec := testExtensionSpec
	spec.StopBound = 50 * time.Millisecond
	host, _, runner := newExtensionAsyncFixture(t, cfg, spec)
	started, release := make(chan struct{}), make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0),
		Run: func(_ context.Context, _ *extension.AsyncReporter) extension.AsyncOutcome {
			close(started)
			<-release // ignores its context
			return extension.AsyncOutcome{Result: tools.Result{Body: "late"}}
		},
	})
	run := host.extensionRun(extensionRunID(t, res))
	<-started
	begun := time.Now()
	host.Close()
	if elapsed := time.Since(begun); elapsed > 5*time.Second {
		t.Fatalf("Close waited %v for a run that ignores its stop", elapsed)
	}
	if run.stopBound != spec.StopBound {
		t.Fatalf("stop bound %v", run.stopBound)
	}
	close(release)
	<-run.done
}

// Close waits for the goroutine of a stopped run beyond the manager's own wait, within the run's
// stop bound: the manager gives up on the handle at the bound, and the goroutine still ends
// before Close returns.
func TestExtensionAsyncCloseWaitsForTheRunGoroutine(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.StopWaitMs = 0
	spec := testExtensionSpec
	spec.StopBound = 400 * time.Millisecond
	host, _, runner := newExtensionAsyncFixture(t, cfg, spec)
	started := make(chan struct{})
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0),
		Run: func(ctx context.Context, _ *extension.AsyncReporter) extension.AsyncOutcome {
			close(started)
			<-ctx.Done()
			time.Sleep(600 * time.Millisecond) // past the manager's wait, within Close's
			return extension.AsyncOutcome{Result: tools.Result{Body: "late"}}
		},
	})
	run := host.extensionRun(extensionRunID(t, res))
	<-started
	host.Close()
	select {
	case <-run.done:
	default:
		t.Fatal("Close returned before the stopped run's goroutine ended")
	}
}

func TestExtensionAsyncStopBoundDefaultsToStopWait(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	host, _, runner := newExtensionAsyncFixture(t, cfg, testExtensionSpec)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	res, _ := runner.Start(context.Background(), extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, WaitMs: extensionWait(0), Run: blockingRun(started, release)})
	if run := host.extensionRun(extensionRunID(t, res)); run.stopBound != time.Duration(cfg.StopWaitMs)*time.Millisecond {
		t.Fatalf("stop bound %v", run.stopBound)
	}
}

func TestExtensionAsyncAttach(t *testing.T) {
	host, _, _ := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	if err := host.AttachExtensionAsync(testExtensionSpec); err != nil {
		t.Fatalf("attaching the same spec again: %v", err)
	}
	if _, err := extension.BindAsync(host, testExtensionSpec); err != nil {
		t.Fatalf("binding the same spec again: %v", err)
	}
	other := testExtensionSpec
	other.IDPrefix = "other_"
	if err := host.AttachExtensionAsync(other); err == nil {
		t.Fatal("another spec of an attached kind was accepted")
	}
	for _, kind := range []asyncmgr.Kind{asyncKindExec, asyncKindToolSmith, asyncKindSubagent, asyncKindRemoteSubagent, asyncKindProfileMessage} {
		if err := host.AttachExtensionAsync(extension.AsyncSpec{Kind: string(kind), IDPrefix: "n_"}); err == nil {
			t.Errorf("native kind %s was accepted", kind)
		}
		if err := host.AttachExtensionAsync(extension.AsyncSpec{Kind: "ext_other", IDPrefix: "n_", ResultsDir: string(kind)}); err == nil {
			t.Errorf("native results folder %s was accepted", kind)
		}
	}
	if err := host.Manager().AddDriver(&asyncFakeDriver{host: host}); err != nil {
		t.Fatal(err)
	}
	if err := host.AttachExtensionAsync(extension.AsyncSpec{Kind: "fake", IDPrefix: "f_"}); err == nil {
		t.Fatal("a kind the manager already has a driver for was accepted")
	}
	if err := host.AttachExtensionAsync(extension.AsyncSpec{Kind: "bad/kind", IDPrefix: "b_"}); err == nil {
		t.Fatal("an invalid spec was accepted")
	}
	unattached := extension.AsyncSpec{Kind: "ext_unattached", IDPrefix: "u_"}
	if _, err := host.StartExtensionAsync(context.Background(), unattached, extension.AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, Run: func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
		return extension.AsyncOutcome{}
	}}); err == nil {
		t.Fatal("a start of an unattached kind was accepted")
	}
}

func TestExtensionAsyncResultMapping(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name    string
		outcome extension.AsyncOutcome
		stop    string
		want    asyncmgr.Result
	}{
		{"done", extension.AsyncOutcome{Result: tools.Result{Body: "b"}}, "", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "stored"}},
		{"error result", extension.AsyncOutcome{Result: tools.Result{Error: "e1"}}, "", asyncmgr.Result{State: asyncmgr.StateFailed, Code: "e1", Summary: "stored"}},
		{"stopped", extension.AsyncOutcome{Result: tools.Result{Error: "e1"}}, "user_stop", asyncmgr.Result{State: asyncmgr.StateStopped, Code: "e1", Reason: "user_stop", Summary: "stored"}},
		{"chosen", extension.AsyncOutcome{State: extension.AsyncStateTimedOut, OK: &yes, Code: "c", Reason: "r", Summary: "s", Detail: "d", Trace: "t"}, "x", asyncmgr.Result{State: asyncmgr.StateTimedOut, OK: true, Code: "c", Reason: "r", Summary: "s", Detail: "d", Trace: "t"}},
		{"unknown state", extension.AsyncOutcome{State: "running"}, "", asyncmgr.Result{State: asyncmgr.StateFailed, OK: true, Reason: fmt.Sprintf("the run reported the unknown state %q", "running"), Summary: "stored"}},
	} {
		if got := extensionAsyncResult(tc.outcome, "stored", tc.stop); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
