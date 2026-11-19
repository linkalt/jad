package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// controlRun is a message the test ends by hand.
type controlRun struct {
	queued  bool
	started chan struct{}
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	outcome ProfileMessageOutcome
	stops   []string
}

func (r *controlRun) Queued() bool             { return r.queued }
func (r *controlRun) Started() <-chan struct{} { return r.started }
func (r *controlRun) Done() <-chan struct{}    { return r.done }
func (r *controlRun) Status() string           { return "control run" }
func (r *controlRun) Outcome() ProfileMessageOutcome {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.outcome
}

func (r *controlRun) begin() {
	select {
	case <-r.started:
	default:
		close(r.started)
	}
}

func (r *controlRun) finish(outcome ProfileMessageOutcome) {
	r.once.Do(func() {
		r.mu.Lock()
		r.outcome = outcome
		r.mu.Unlock()
		close(r.done)
	})
}

func (r *controlRun) Stop(reason string) {
	r.mu.Lock()
	r.stops = append(r.stops, reason)
	r.mu.Unlock()
	r.finish(ProfileMessageOutcome{Err: ErrProfileStopped, Reason: reason, Text: "partial answer"})
}

func (r *controlRun) stopped() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.stops...)
}

// controlMessenger hands out controlRuns and records what was prepared.
type controlMessenger struct {
	mu         sync.Mutex
	queued     bool
	prepareErr error
	startErr   error
	startHook  func()
	prepared   int
	runs       []*controlRun
}

func (m *controlMessenger) Prepare(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prepared++
	if m.prepareErr != nil {
		return nil, m.prepareErr
	}
	return controlPlan{m}, nil
}

type controlPlan struct{ m *controlMessenger }

// Transcripts implements ProfileMessageTranscripts with fixed paths.
func (controlPlan) Transcripts() (string, string) {
	return "/state/demo/review/reviewer/messages.jsonl", "/state/demo/dev/coder/messages.jsonl"
}

func (p controlPlan) Start(context.Context) (ProfileMessageRun, error) {
	if p.m.startHook != nil {
		p.m.startHook()
	}
	p.m.mu.Lock()
	defer p.m.mu.Unlock()
	if p.m.startErr != nil {
		return nil, p.m.startErr
	}
	run := &controlRun{queued: p.m.queued, started: make(chan struct{}), done: make(chan struct{})}
	if !p.m.queued {
		run.begin()
	}
	p.m.runs = append(p.m.runs, run)
	return run, nil
}

func (m *controlMessenger) run(t *testing.T, index int) *controlRun {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if index >= len(m.runs) {
		t.Fatalf("only %d runs started, want run %d", len(m.runs), index)
	}
	return m.runs[index]
}

// started counts the runs the messenger has started so far.
func (m *controlMessenger) started() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.runs)
}

type profileMessageHandleFixture struct {
	host      *AsyncHost
	messenger *controlMessenger
	message   tools.Tool
	async     tools.Tool
	dir       string
	// format is the result format send and asyncCall give a call that names none: unset keeps the
	// package default.
	format tools.ResultFormat
}

func newProfileMessageHandleFixture(t *testing.T, mutate func(*sessionfs.NativeProfileMessageSettings), config func(*asyncmgr.Config)) *profileMessageHandleFixture {
	t.Helper()
	cfg := asyncmgr.DefaultConfig()
	if config != nil {
		config(&cfg)
	}
	dir := t.TempDir()
	host, err := NewAsyncHost(filepath.Join(dir, ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	settings := sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024, MaxQueued: 4}
	if mutate != nil {
		mutate(&settings)
	}
	messenger := &controlMessenger{}
	message, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, host)
	if err != nil {
		t.Fatal(err)
	}
	async, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return &profileMessageHandleFixture{host: host, messenger: messenger, message: message, async: async, dir: dir}
}

// newProfileMessageHandleFixtureV2 is newProfileMessageHandleFixture whose calls render under the
// v2 result format, whatever the package default is.
func newProfileMessageHandleFixtureV2(t *testing.T, mutate func(*sessionfs.NativeProfileMessageSettings), config func(*asyncmgr.Config)) *profileMessageHandleFixture {
	t.Helper()
	f := newProfileMessageHandleFixture(t, mutate, config)
	f.format = tools.ResultFormatV2
	return f
}

var handleIDPattern = regexp.MustCompile(`pm_[0-9a-f]{8}`)

func (f *profileMessageHandleFixture) send(t *testing.T, execution tools.ExecutionContext, block int64) string {
	t.Helper()
	if execution.CallID == "" {
		execution.CallID = "call"
	}
	if execution.ResultFormat == "" {
		execution.ResultFormat = f.format
	}
	out, err := execToolText(f.message, context.Background(), map[string]any{"profile": "reviewer", "message": "check it", "block_ms": json.Number(fmt.Sprint(block))}, execution)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *profileMessageHandleFixture) asyncCall(t *testing.T, execution tools.ExecutionContext, arguments map[string]any) string {
	t.Helper()
	execution.CallID = "async"
	if execution.ResultFormat == "" {
		execution.ResultFormat = f.format
	}
	out, err := execToolText(f.async, context.Background(), arguments, execution)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var sessionCaller = tools.ExecutionContext{SessionKey: "s1:main"}

func TestProfileMessageAnsweringWithinBlockMsReturnsTheAnswerAndConsumesTheSignal(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	go func() {
		for f.messenger.started() == 0 {
			time.Sleep(time.Millisecond)
		}
		f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "looks fine"})
	}()
	out := f.send(t, sessionCaller, 5000)
	if out != "{}\nlooks fine" || handleIDPattern.MatchString(out) {
		t.Fatalf("output = %q, want the bare answer under an empty head and no handle", out)
	}
	if wait := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("0")}); wait != "{}\n" {
		t.Fatalf("the answer was returned inline, so no signal may remain:\n%s", wait)
	}
}

func TestProfileMessageOutlastingBlockMsBecomesAHandleTheAsyncToolCollects(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	out := f.send(t, sessionCaller, 0)
	id := handleIDPattern.FindString(out)
	if head := v2HeadOf(t, out); id == "" || head["run"] != id || len(head) != 1 {
		t.Fatalf("a running message is a bare run handle, got %s", out)
	}
	if list := f.asyncCall(t, sessionCaller, map[string]any{"action": "list"}); !strings.Contains(list, id) || !strings.Contains(list, "profile_message") {
		t.Fatalf("list lacks the handle:\n%s", list)
	}
	if status := f.asyncCall(t, sessionCaller, map[string]any{"action": "status", "id": id}); !strings.Contains(status, "control run") {
		t.Fatalf("status of a live message lacks the driver's detail:\n%s", status)
	}
	f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "the answer", Trace: "demo/review/reviewer#turn_1"})
	wait := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("5000")})
	if !strings.Contains(wait, "== "+id+" done\nthe answer") {
		t.Fatalf("wait did not deliver the answer:\n%s", wait)
	}
	if strings.Contains(wait, "turn_1") {
		t.Fatalf("the trace reference was returned to the model:\n%s", wait)
	}
	if again := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("0")}); strings.Contains(again, "the answer") {
		t.Fatalf("the answer was delivered twice:\n%s", again)
	}
	record, err := f.host.Manager().Status("s1:main", id)
	if err != nil || !strings.Contains(record.Summary, "the answer") {
		t.Fatalf("status after the end = %+v, %v; want the stored answer", record, err)
	}
	files, _ := filepath.Glob(filepath.Join(f.dir, ".async", id+".json"))
	if len(files) != 1 {
		t.Fatalf("record files = %v", files)
	}
}

func TestProfileMessageQueuedHandleIsQueuedUntilTheTargetIsFree(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	f.messenger.queued = true
	out := f.send(t, sessionCaller, 0)
	id := handleIDPattern.FindString(out)
	if head := v2HeadOf(t, out); id == "" || head["run"] != id || head["state"] != "queued" || len(head) != 2 {
		t.Fatalf("a queued message is a run handle that says queued, got %s", out)
	}
	if list := f.asyncCall(t, sessionCaller, map[string]any{"action": "list", "state": "active"}); !strings.Contains(list, id+" queued profile_message") {
		t.Fatalf("list does not show the queued state:\n%s", list)
	}
	f.messenger.run(t, 0).begin()
	eventually(t, "the handle to become running", func() bool {
		return strings.Contains(f.asyncCall(t, sessionCaller, map[string]any{"action": "list", "state": "active"}), id+" running profile_message")
	})
}

func TestProfileMessageStopOfAQueuedAndOfARunningHandle(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	f.messenger.queued = true
	queued := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	f.messenger.queued = false
	running := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	for _, id := range []string{queued, running} {
		out := f.asyncCall(t, sessionCaller, map[string]any{"action": "stop", "id": id})
		if !strings.Contains(out, "stopped") {
			t.Fatalf("stop of %s:\n%s", id, out)
		}
	}
	if reasons := f.messenger.run(t, 0).stopped(); len(reasons) != 1 {
		t.Fatalf("the queued message was asked to stop %v", reasons)
	}
	if reasons := f.messenger.run(t, 1).stopped(); len(reasons) != 1 {
		t.Fatalf("the running message was asked to stop %v", reasons)
	}
	if status := f.asyncCall(t, sessionCaller, map[string]any{"action": "status", "id": running}); !strings.Contains(status, "== "+running+" stopped: stopped_by_agent\npartial answer") {
		t.Fatalf("a stopped message must keep the partial text:\n%s", status)
	}
}

func TestProfileMessageHandlesBelongToTheirOwner(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	id := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	other := tools.ExecutionContext{SessionKey: "s2:main"}
	for _, action := range []string{"status", "stop"} {
		if out := f.asyncCall(t, other, map[string]any{"action": action, "id": id}); !strings.Contains(out, "unknown_handle") {
			t.Fatalf("%s from another session:\n%s", action, out)
		}
	}
	if reasons := f.messenger.run(t, 0).stopped(); len(reasons) != 0 {
		t.Fatalf("another session stopped the message: %v", reasons)
	}
}

func TestProfileMessageFailureKeepsThePartialTextAndNamesTheCode(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	id := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "half an answer", Err: &ProfileFailedError{Message: "The provider request failed (HTTP 500)."}})
	wait := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("5000")})
	for _, want := range []string{"== " + id + " failed: ", "HTTP 500", "\nhalf an answer"} {
		if !strings.Contains(wait, want) {
			t.Errorf("wait lacks %q:\n%s", want, wait)
		}
	}
	if entry, err := f.host.Manager().Status("s1:main", id); err != nil || entry.Code != "profile_failed" || entry.State != asyncmgr.StateFailed {
		t.Errorf("the record = %+v, %v; want a failed run with code profile_failed", entry, err)
	}
	timed := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	f.messenger.run(t, 1).finish(ProfileMessageOutcome{Err: ErrProfileTimeout})
	if wait := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("5000")}); !strings.Contains(wait, "== "+timed+" timed_out: ") || !strings.Contains(wait, "did not answer within") {
		t.Fatalf("a timeout is not reported:\n%s", wait)
	}
}

func TestProfileMessageRefusedBeforeAnyHandleExists(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	f.messenger.prepareErr = ErrProfileCycle
	if out := f.send(t, sessionCaller, 0); v2HeadOf(t, out)["error"] != "profile_cycle" {
		t.Fatalf("output = %s", out)
	}
	f.messenger.prepareErr = &ProfileBusyError{QueueFull: 4}
	if out := f.send(t, sessionCaller, 0); v2HeadOf(t, out)["error"] != "profile_busy" || !strings.Contains(out, "queue full (4)") {
		t.Fatalf("output = %s", out)
	}
	f.messenger.prepareErr = nil
	f.messenger.startErr = &ProfileBusyError{QueueFull: 4}
	if out := f.send(t, sessionCaller, 0); v2HeadOf(t, out)["error"] != "profile_busy" {
		t.Fatalf("output = %s", out)
	}
	list := f.asyncCall(t, sessionCaller, map[string]any{"action": "list", "state": "all"})
	if strings.Contains(list, "pm_") && strings.Contains(list, " running profile_message") {
		t.Fatalf("a refused message left a live handle:\n%s", list)
	}
}

func TestProfileMessageAtTheHandleCapStartsNothing(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, func(c *asyncmgr.Config) { c.MaxHandles = 1 })
	f.send(t, sessionCaller, 0)
	if out := f.send(t, sessionCaller, 0); !strings.Contains(out, "async_capacity_reached") {
		t.Fatalf("output = %s", out)
	}
	f.messenger.mu.Lock()
	started := len(f.messenger.runs)
	f.messenger.mu.Unlock()
	if started != 1 {
		t.Fatalf("%d messages were started, want only the first", started)
	}
}

func TestProfileMessageWithoutTheAsyncHostWaitsInlineAndCancelStopsIt(t *testing.T) {
	messenger := &controlMessenger{}
	tool, err := NewProfileMessageTool(sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024}, profileMessageTargets, messenger, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan string, 1)
	go func() {
		out, _ := execToolText(tool, ctx, map[string]any{"profile": "reviewer", "message": "hi", "block_ms": json.Number("0")}, tools.ExecutionContext{CallID: "c", SessionKey: "s1:main"})
		done <- out
	}()
	eventually(t, "the message to start", func() bool { return messenger.started() == 1 })
	cancel()
	select {
	case out := <-done:
		if !strings.Contains(out, "cancelled") {
			t.Fatalf("output = %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an inline call did not end with its context")
	}
	if reasons := messenger.run(t, 0).stopped(); len(reasons) != 1 {
		t.Fatalf("the cancelled call left its message running: %v", reasons)
	}
}

func TestProfileMessageFromAChildIsAHandleOnlyWhenTheChildHasTheAsyncTool(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	withAsync := tools.ExecutionContext{SessionKey: "s1:main", ProcessOwner: "sub_00000001", ProcessAsync: true, AgentDepth: 1}
	id := handleIDPattern.FindString(f.send(t, withAsync, 0))
	if id == "" {
		t.Fatal("a child with the async tool got no handle")
	}
	if list := f.asyncCall(t, sessionCaller, map[string]any{"action": "list", "state": "all"}); strings.Contains(list, id) {
		t.Fatalf("the session sees its child's handle:\n%s", list)
	}
	if list := f.asyncCall(t, withAsync, map[string]any{"action": "list", "state": "all"}); !strings.Contains(list, id) {
		t.Fatalf("the child does not see its own handle:\n%s", list)
	}
	// A child without the async tool cannot collect a handle, so the call waits for the end.
	without := tools.ExecutionContext{CallID: "c2", SessionKey: "s1:main", ProcessOwner: "sub_00000002", AgentDepth: 1}
	go func() {
		for f.messenger.started() < 2 {
			time.Sleep(time.Millisecond)
		}
		f.messenger.run(t, 1).finish(ProfileMessageOutcome{Text: "inline answer"})
	}()
	out, err := execToolText(f.message, context.Background(), map[string]any{"profile": "reviewer", "message": "hi", "block_ms": json.Number("0")}, without)
	if err != nil || !strings.Contains(out, "inline answer") {
		t.Fatalf("output = %s, err %v", out, err)
	}
}

func TestProfileMessageHandleFoundRunningAfterARestartIsLost(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	id := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	second, err := NewAsyncHost(filepath.Join(f.dir, ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := second.Manager().AddDriver(&profileMessageDriver{host: second}); err != nil {
		t.Fatal(err)
	}
	entry, err := second.Manager().Status("s1:main", id)
	if err != nil || entry.State != asyncmgr.StateLost || entry.Reason != asyncmgr.ReasonRestarted {
		t.Fatalf("after a restart the handle = %+v, %v; want lost", entry, err)
	}
}

func TestProfileMessageHandleCyclesLeaveNoGoroutines(t *testing.T) {
	baseline := baselineCount()
	for range 5 {
		f := newProfileMessageHandleFixture(t, nil, nil)
		f.messenger.queued = true
		queued := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
		f.messenger.queued = false
		running := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
		finished := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
		f.messenger.run(t, 2).finish(ProfileMessageOutcome{Text: "done"})
		f.asyncCall(t, sessionCaller, map[string]any{"action": "stop", "id": queued})
		f.asyncCall(t, sessionCaller, map[string]any{"action": "stop", "id": running})
		f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{finished}, "wait_ms": json.Number("5000")})
		f.host.Close()
	}
	requireNoGrowth(t, baseline, "profile_message handles that were finished, stopped queued and stopped running")
}

var _ = errors.Is

func TestProfileMessageStopArrivingBeforeTheRunIsBoundStopsItOnceBound(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, func(c *asyncmgr.Config) { c.StopWaitMs = 0 })
	var id string
	f.messenger.startHook = func() {
		id = handleIDPattern.FindString(f.asyncCall(t, sessionCaller, map[string]any{"action": "list", "state": "all"}))
		if id == "" {
			t.Error("the handle is not registered while the message starts")
			return
		}
		f.asyncCall(t, sessionCaller, map[string]any{"action": "stop", "id": id})
	}
	f.send(t, sessionCaller, 0)
	run := f.messenger.run(t, 0)
	select {
	case <-run.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a stop that arrived before the run was bound was lost")
	}
	if reasons := run.stopped(); len(reasons) != 1 {
		t.Fatalf("the run was asked to stop %v", reasons)
	}
	// The record is completed by a goroutine after the run ends; wait for it so nothing
	// still writes into the folder when the test's cleanup removes it.
	f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("5000")})
}
