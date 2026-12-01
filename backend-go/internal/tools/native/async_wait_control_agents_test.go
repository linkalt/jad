package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// agentWaitMs is a wait long enough to be eligible for a wait control (waiting_conversation
// min_wait_ms is 30 s) and within the async max_wait_ms.
const agentWaitMs = 60_000

// callResult runs tool and returns its unrendered result, after the tool's own argument normalization.
func callResult(t *testing.T, tool tools.Tool, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	t.Helper()
	if tool.NormalizeArguments != nil {
		arguments = tool.NormalizeArguments(arguments)
	}
	res, err := tool.ExecuteResult(context.Background(), arguments, execution)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// releaseFirstWait ends the first registered wait the way the user's Stop does.
func releaseFirstWait(t *testing.T, wc *multiWaitControl) {
	t.Helper()
	go func() { close(wc.session(t, 0).releaseCh) }()
}

func handleIDOf(t *testing.T, res tools.Result) string {
	t.Helper()
	value, _ := waitHeadValue(res, "run")
	id, _ := value.(string)
	if id == "" {
		t.Fatalf("no run head in %+v", res.Head)
	}
	return id
}

func TestSubagentUserReleaseKeepsTheRunGoing(t *testing.T) {
	var cancelled atomic.Int64
	release := make(chan struct{})
	f := newSubagentAsyncFixtureV2(t, shortBlockConfig(), subagentSettings(agentNamed("explore")), blockedLauncher(release, &cancelled))
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseFirstWait(t, wc)
	res := callResult(t, f.tool, map[string]any{"task": "find the retry delay", "wait_ms": int64(agentWaitMs)},
		tools.ExecutionContext{CallID: "s1", WorkspaceRoot: f.dir, SessionDir: f.dir, SessionKey: "s1", WaitControl: wc})
	id := handleIDOf(t, res)
	requireUserRelease(t, res, id, true)
	if res.Meta.State != subagentRunRunning {
		t.Fatalf("state = %q", res.Meta.State)
	}
	if reg := wc.registration(0); reg.CallID != "s1" || reg.EffectiveWaitMs != agentWaitMs {
		t.Fatalf("registration = %+v", reg)
	}
	if finished := wc.session(t, 0).finishedWith(); len(finished) != 1 || !finished[0] {
		t.Fatalf("session finished with %v", finished)
	}
	// The child was not cancelled and still ends with its answer.
	if cancelled.Load() != 0 {
		t.Fatal("the user's release cancelled the child")
	}
	close(release)
	out := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": int64(5000)})
	if want := "== " + id + " done"; !strings.Contains(out, want) || !strings.Contains(out, "late answer") {
		t.Fatalf("wait output lacks %q and the answer:\n%s", want, out)
	}
}

func TestSubagentWithoutAHandleRegistersNoWait(t *testing.T) {
	// A writer run has no handle: the call waits for its end and cancelling the call cancels
	// the run, so there is nothing a stopped wait could leave running.
	release := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	settings := subagentSettings(sessionfs.NativeSubagentAgent{Name: "writer", MaxToolRounds: 5, TimeoutMS: 5000, HasTools: true, Tools: []string{"exec"}})
	dir := t.TempDir()
	host, err := NewAsyncHost(filepath.Join(dir, ".async"), shortBlockConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	manager := NewSubagentManager()
	defer manager.Close()
	tool, err := newSubagentToolAsync(settings, withExecutors(t, readOnlyTool("read"), writeTool("exec")), nil, blockedLauncher(release, nil), nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	wc := &multiWaitControl{settled: userStopSettlement}
	res := callResult(t, tool, map[string]any{"task": "edit", "wait_ms": int64(agentWaitMs)},
		tools.ExecutionContext{CallID: "w", SessionKey: "s1", WaitControl: wc})
	if res.Meta.Conversation != nil || res.Meta.State != subagentRunDone {
		t.Fatalf("result = %+v", res)
	}
	if wc.count() != 0 {
		t.Fatalf("an unhandled run registered %d waits", wc.count())
	}
}

func TestRemoteSubagentUserReleaseKeepsTheRunGoing(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseFirstWait(t, wc)
	execution := remoteCaller
	execution.CallID, execution.WaitControl = "call", wc
	res := callResult(t, f.tool, map[string]any{"task": "find the answer", "agent": remoteAgent, "wait_ms": json.Number("60000")}, execution)
	id := handleIDOf(t, res)
	requireUserRelease(t, res, id, true)
	if reg := wc.registration(0); reg.CallID != "call" || reg.EffectiveWaitMs != agentWaitMs {
		t.Fatalf("registration = %+v", reg)
	}
	run := f.peer.backend.run(t, 0)
	if stops := run.stops(); len(stops) != 0 {
		t.Fatalf("the user's release stopped the remote run: %v", stops)
	}
	go run.finish(remoteapi.RunResult{State: "done", Text: "found it"})
	waited := f.asyncCall(t, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "found it") || !strings.Contains(waited, "== "+id+" done") {
		t.Fatalf("wait:\n%s", waited)
	}
}

func TestRemoteSubagentWithoutAHandleRegistersNoWait(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	wc := &multiWaitControl{settled: userStopSettlement}
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "inline answer"}) }()
	// No session: no handle owner, so the call waits for the answer itself.
	res := callResult(t, f.tool, map[string]any{"task": "find the answer", "agent": remoteAgent, "wait_ms": json.Number("60000")},
		tools.ExecutionContext{CallID: "call", WaitControl: wc})
	if res.Body != "inline answer" || res.Meta.Conversation != nil {
		t.Fatalf("result = %+v", res)
	}
	if wc.count() != 0 {
		t.Fatalf("an unhandled remote run registered %d waits", wc.count())
	}
}

func TestProfileMessageUserReleaseKeepsTheMessageGoing(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseFirstWait(t, wc)
	execution := sessionCaller
	execution.CallID, execution.WaitControl = "call", wc
	res := callResult(t, f.message, map[string]any{"profile": "dev/reviewer", "message": "check it", "wait_ms": json.Number("60000")}, execution)
	id := handleIDOf(t, res)
	requireUserRelease(t, res, id, true)
	if reg := wc.registration(0); reg.CallID != "call" || reg.EffectiveWaitMs != agentWaitMs {
		t.Fatalf("registration = %+v", reg)
	}
	run := f.messenger.run(t, 0)
	if stops := run.stopped(); len(stops) != 0 {
		t.Fatalf("the user's release stopped the message: %v", stops)
	}
	go run.finish(ProfileMessageOutcome{Text: "looks fine"})
	waited := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("5000")})
	if !strings.Contains(waited, "looks fine") {
		t.Fatalf("wait:\n%s", waited)
	}
}

// blockerRun is a message run that counts the waits it is told about, and the ones that end.
// With refuse set it refuses every wait as a loop of blocked profiles.
type blockerRun struct {
	*controlRun
	refuse                bool
	begun, ended, waitEnd atomic.Int32
}

func (r *blockerRun) BeginWait() (func(), error) {
	r.begun.Add(1)
	if r.refuse {
		return nil, ErrProfileCycle
	}
	return func() { r.waitEnd.Add(1) }, nil
}
func (r *blockerRun) EndStartWait() { r.ended.Add(1) }

func TestProfileMessageUserReleaseEndsTheSendersStartWait(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	p := &profileMessageTool{host: f.host}
	inner := &controlRun{started: make(chan struct{}), done: make(chan struct{})}
	inner.begin()
	run := &blockerRun{controlRun: inner}
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseFirstWait(t, wc)
	res, err := p.runHandle(context.Background(), tools.ExecutionContext{CallID: "call", WaitControl: wc}, "call", "review/reviewer", "check", "s1", profileInformationPlan{run: run}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	requireUserRelease(t, res, handleIDOf(t, res), true)
	if run.ended.Load() != 1 {
		t.Fatalf("EndStartWait ran %d times, want 1", run.ended.Load())
	}
	if len(inner.stopped()) != 0 {
		t.Fatal("the user's release stopped the message")
	}
	inner.finish(ProfileMessageOutcome{Text: "done"})
}

func TestProfileMessageWithoutAHandleRegistersNoWait(t *testing.T) {
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	wc := &multiWaitControl{settled: userStopSettlement}
	go func() {
		waitFor(t, "the message to start", func() bool { return f.messenger.started() > 0 })
		f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "inline answer"})
	}()
	// No session: no handle owner, so the message runs inline.
	res := callResult(t, f.message, map[string]any{"profile": "dev/reviewer", "message": "check it", "wait_ms": json.Number("60000")},
		tools.ExecutionContext{CallID: "call", WaitControl: wc})
	if res.Body != "inline answer" || res.Meta.Conversation != nil {
		t.Fatalf("result = %+v", res)
	}
	if wc.count() != 0 {
		t.Fatalf("an inline message registered %d waits", wc.count())
	}
}

func TestRemoteProfileMessageUserReleaseKeepsTheMessageGoing(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, nil)
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseFirstWait(t, wc)
	execution := remoteCaller
	execution.CallID, execution.WaitControl = "call", wc
	res := callResult(t, f.message, map[string]any{"profile": remoteTarget, "message": "check it", "wait_ms": json.Number("60000")}, execution)
	id := handleIDOf(t, res)
	requireUserRelease(t, res, id, true)
	run := f.peer.backend.run(t, 0)
	if stops := run.stops(); len(stops) != 0 {
		t.Fatalf("the user's release stopped the remote message: %v", stops)
	}
	go run.finish(remoteapi.RunResult{State: "done", Text: "looks fine"})
	waited := f.asyncCall(t, "s1:main", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "looks fine") {
		t.Fatalf("wait:\n%s", waited)
	}
}
