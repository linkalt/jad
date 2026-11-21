package native

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

// multiWaitControl hands every StartWait its own session, in order, like the run's registry
// does, so concurrent waits can be released one by one.
type multiWaitControl struct {
	mu                 sync.Mutex
	registrations      []tools.WaitControlRegistration
	sessions           []*multiSession
	settled            tools.WaitControlSettlement
	conversationActive bool
}

func (m *multiWaitControl) PublishMessages(string, string) {}

func (m *multiWaitControl) StartWait(reg tools.WaitControlRegistration) (tools.WaitControlSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registrations = append(m.registrations, reg)
	session := &multiSession{releaseCh: make(chan struct{}), settled: m.settled}
	m.sessions = append(m.sessions, session)
	return session, true
}

func (m *multiWaitControl) IsConversationActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conversationActive
}

func (m *multiWaitControl) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.registrations)
}

// session is the n-th session (0-based), waiting for it to be registered.
func (m *multiWaitControl) session(t *testing.T, n int) *multiSession {
	t.Helper()
	waitFor(t, "wait registration", func() bool { return m.count() > n })
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[n]
}

func (m *multiWaitControl) registration(n int) tools.WaitControlRegistration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.registrations[n]
}

// multiSession settles with the user's release only when its release channel closed.
type multiSession struct {
	releaseCh chan struct{}
	settled   tools.WaitControlSettlement
	mu        sync.Mutex
	finished  []bool
}

func (s *multiSession) Release() <-chan struct{} { return s.releaseCh }

func (s *multiSession) Finish(released bool) tools.WaitControlSettlement {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = append(s.finished, released)
	select {
	case <-s.releaseCh:
		return s.settled
	default:
		return tools.WaitControlSettlement{UserReleased: released}
	}
}

func (s *multiSession) finishedWith() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.finished...)
}

var userStopSettlement = tools.WaitControlSettlement{UserReleased: true, Message: "please hurry", ElapsedMs: 1200, RemainingMs: 3400}

// releasingSession closes done inside Finish, like a handle that finishes while the user's
// release is being settled.
type releasingSession struct {
	release chan struct{}
	done    chan struct{}
}

func (s *releasingSession) Release() <-chan struct{} { return s.release }
func (s *releasingSession) Finish(bool) tools.WaitControlSettlement {
	close(s.done)
	return userStopSettlement
}

type singleSessionControl struct{ session tools.WaitControlSession }

func (c singleSessionControl) PublishMessages(string, string) {}
func (c singleSessionControl) StartWait(tools.WaitControlRegistration) (tools.WaitControlSession, bool) {
	return c.session, true
}
func (c singleSessionControl) IsConversationActive() bool { return false }

func waitHeadValue(res tools.Result, key string) (any, bool) {
	for _, info := range res.Head {
		if info.Key == key {
			return info.Value, true
		}
	}
	return nil, false
}

func requireUserRelease(t *testing.T, res tools.Result, id string, wantRunning bool) {
	t.Helper()
	value, ok := waitHeadValue(res, "user")
	if !ok {
		t.Fatalf("no user head in %+v", res.Head)
	}
	if message, _ := value.(*string); message == nil || *message != "please hurry" {
		t.Fatalf("user head = %#v", value)
	}
	conv := res.Meta.Conversation
	if conv == nil || conv.Reason != "user_released_wait" || conv.Message != "please hurry" || conv.ElapsedMS == nil || *conv.ElapsedMS != 1200 || conv.RemainingMS == nil || *conv.RemainingMS != 3400 {
		t.Fatalf("conversation = %+v", conv)
	}
	if !strings.Contains(res.Meta.Summary, "please hurry") || !strings.Contains(res.Meta.Summary, id) {
		t.Fatalf("summary = %q", res.Meta.Summary)
	}
	if running := strings.Contains(res.Meta.Summary, "still running"); running != wantRunning {
		t.Fatalf("summary running = %v, want %v: %q", running, wantRunning, res.Meta.Summary)
	}
}

func TestBlockWaitControl(t *testing.T) {
	host := newTestAsyncHost(t) // waiting_conversation on, min_wait_ms 30000
	longWait := time.Minute
	exec := func(wc tools.WaitControlHandler) tools.ExecutionContext {
		return tools.ExecutionContext{CallID: "call-1", SessionKey: "s1", WaitControl: wc}
	}

	t.Run("eligible wait registers and a release ends it", func(t *testing.T) {
		wc := &multiWaitControl{settled: userStopSettlement}
		done := make(chan struct{})
		go func() { close(wc.session(t, 0).releaseCh) }()
		finished, settlement, err := host.blockWaitControl(context.Background(), exec(wc), "", longWait, done)
		if err != nil || finished || !settlement.UserReleased || settlement.Message != "please hurry" {
			t.Fatalf("finished=%v settlement=%+v err=%v", finished, settlement, err)
		}
		reg := wc.registration(0)
		if reg.CallID != "call-1" || reg.EffectiveWaitMs != longWait.Milliseconds() || !reg.DeadlineAt.After(reg.StartedAt) {
			t.Fatalf("registration = %+v", reg)
		}
		if got := wc.session(t, 0).finishedWith(); len(got) != 1 || !got[0] {
			t.Fatalf("Finish calls = %v", got)
		}
	})

	t.Run("a wait nobody releases settles unreleased", func(t *testing.T) {
		wc := &multiWaitControl{}
		done := make(chan struct{})
		go func() { time.Sleep(20 * time.Millisecond); close(done) }()
		finished, settlement, err := host.blockWaitControl(context.Background(), exec(wc), "explicit", longWait, done)
		if err != nil || !finished || settlement.UserReleased {
			t.Fatalf("finished=%v settlement=%+v err=%v", finished, settlement, err)
		}
		if got := wc.session(t, 0).finishedWith(); len(got) != 1 || got[0] {
			t.Fatalf("Finish calls = %v", got)
		}
		if wc.registration(0).CallID != "explicit" {
			t.Fatalf("registration = %+v", wc.registration(0))
		}
	})

	t.Run("a handle that finishes while the release settles keeps the message", func(t *testing.T) {
		done := make(chan struct{})
		release := make(chan struct{})
		close(release)
		wc := singleSessionControl{session: &releasingSession{release: release, done: done}}
		finished, settlement, err := host.blockWaitControl(context.Background(), exec(wc), "", longWait, done)
		if err != nil || !finished || !settlement.UserReleased || settlement.Message != "please hurry" {
			t.Fatalf("finished=%v settlement=%+v err=%v", finished, settlement, err)
		}
	})

	t.Run("a cancelled call settles the wait and returns the context error", func(t *testing.T) {
		wc := &multiWaitControl{}
		ctx, cancel := context.WithCancel(context.Background())
		go func() { wc.session(t, 0); cancel() }()
		_, _, err := host.blockWaitControl(ctx, exec(wc), "", longWait, make(chan struct{}))
		if err != context.Canceled {
			t.Fatalf("err = %v", err)
		}
		waitFor(t, "Finish(false)", func() bool { got := wc.session(t, 0).finishedWith(); return len(got) == 1 && !got[0] })
	})

	t.Run("a finished handle registers nothing", func(t *testing.T) {
		wc := &multiWaitControl{}
		done := make(chan struct{})
		close(done)
		finished, _, err := host.blockWaitControl(context.Background(), exec(wc), "", longWait, done)
		if err != nil || !finished || wc.count() != 0 {
			t.Fatalf("finished=%v err=%v registrations=%d", finished, err, wc.count())
		}
	})

	t.Run("an expired wait returns running", func(t *testing.T) {
		wc := &multiWaitControl{}
		finished, settlement, err := host.blockWaitControl(context.Background(), exec(wc), "", 20*time.Millisecond, make(chan struct{}))
		if err != nil || finished || settlement.UserReleased || wc.count() != 0 {
			t.Fatalf("finished=%v settlement=%+v err=%v registrations=%d", finished, settlement, err, wc.count())
		}
	})

	t.Run("ineligible waits register nothing", func(t *testing.T) {
		disabled := asyncmgr.DefaultConfig()
		disabled.WaitingConversation.Enabled = false
		cases := []struct {
			name      string
			host      *AsyncHost
			execution func(*multiWaitControl) tools.ExecutionContext
			wait      time.Duration
			active    bool
		}{
			{"below min_wait_ms", host, func(m *multiWaitControl) tools.ExecutionContext { return exec(m) }, 20 * time.Millisecond, false},
			{"waiting_conversation disabled", newAsyncHostOver(t, disabled), func(m *multiWaitControl) tools.ExecutionContext { return exec(m) }, 20 * time.Millisecond, true},
			{"zero wait", host, func(m *multiWaitControl) tools.ExecutionContext { return exec(m) }, 0, true},
			{"no call id", host, func(m *multiWaitControl) tools.ExecutionContext {
				return tools.ExecutionContext{SessionKey: "s1", WaitControl: m}
			}, 20 * time.Millisecond, true},
			{"no wait control", host, func(*multiWaitControl) tools.ExecutionContext { return tools.ExecutionContext{CallID: "c"} }, 20 * time.Millisecond, true},
		}
		for _, tc := range cases {
			wc := &multiWaitControl{conversationActive: tc.active}
			done := make(chan struct{})
			finished, settlement, err := tc.host.blockWaitControl(context.Background(), tc.execution(wc), "", tc.wait, done)
			if err != nil || finished || settlement.UserReleased || wc.count() != 0 {
				t.Errorf("%s: finished=%v settlement=%+v err=%v registrations=%d", tc.name, finished, settlement, err, wc.count())
			}
		}
	})

	t.Run("an active conversation overrides min_wait_ms", func(t *testing.T) {
		wc := &multiWaitControl{conversationActive: true}
		finished, _, err := host.blockWaitControl(context.Background(), exec(wc), "", 20*time.Millisecond, make(chan struct{}))
		if err != nil || finished || wc.count() != 1 {
			t.Fatalf("finished=%v err=%v registrations=%d", finished, err, wc.count())
		}
	})
}

func TestApplyUserReleasedWait(t *testing.T) {
	shared := []tools.Information{{Key: "run", Value: "exec_1"}}
	res := tools.Result{Head: shared[:1:1], Body: "out", Meta: tools.ToolMeta{V: 1, OK: true, Summary: "queued"}}
	applyUserReleasedWait(&res, tools.WaitControlSettlement{}, "exec_1", false)
	if len(res.Head) != 1 || res.Meta.Conversation != nil || res.Meta.Summary != "queued" {
		t.Fatalf("an unreleased wait changed the result: %+v", res)
	}
	applyUserReleasedWait(&res, userStopSettlement, "exec_1", false)
	requireUserRelease(t, res, "exec_1", true)
	if !strings.HasSuffix(res.Meta.Summary, "\nqueued") || len(shared) != 1 {
		t.Fatalf("summary = %q shared head %v", res.Meta.Summary, shared)
	}
	finished := tools.Result{Body: "out", Meta: tools.ToolMeta{V: 1, OK: true}}
	applyUserReleasedWait(&finished, userStopSettlement, "exec_1", true)
	requireUserRelease(t, finished, "exec_1", false)
	if !strings.Contains(finished.Meta.Summary, "has now finished") || finished.Body != "out" {
		t.Fatalf("finished = %+v", finished)
	}
	silent := tools.Result{}
	applyUserReleasedWait(&silent, tools.WaitControlSettlement{UserReleased: true}, "exec_1", false)
	if !strings.Contains(silent.Meta.Summary, "without a message") || silent.Meta.Conversation == nil {
		t.Fatalf("silent = %+v", silent)
	}
}

// startFakeShell starts a handle whose run ends when release closes.
func startFakeShell(ctx context.Context, host *AsyncHost, execution tools.ExecutionContext, waitMs int64, release <-chan struct{}) (tools.Result, error) {
	return startShellAsync(ctx, host, execAsync, time.Hour, execution, "fake", &waitMs, func(runCtx context.Context) shellRunResult {
		select {
		case <-release:
		case <-runCtx.Done():
		}
		return shellRunResult{result: tools.Result{Body: "all done", Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "done"}}}
	})
}

func TestStartShellAsyncUserReleaseKeepsTheRunGoing(t *testing.T) {
	host := newExecAsyncFixtureConfig(t, 10_000, func(*asyncmgr.Config) {}).host
	wc := &multiWaitControl{settled: userStopSettlement}
	release := make(chan struct{})
	go func() { close(wc.session(t, 0).releaseCh) }()
	res, err := startFakeShell(context.Background(), host, tools.ExecutionContext{CallID: "c1", SessionKey: "s1", WaitControl: wc}, 60_000, release)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := waitHeadValue(res, "run")
	runID, _ := id.(string)
	if res.Meta.State != "running" || runID == "" {
		t.Fatalf("result = %+v", res)
	}
	requireUserRelease(t, res, runID, true)
	if wc.registration(0).CallID != "c1" {
		t.Fatalf("registration = %+v", wc.registration(0))
	}
	// The run was not cancelled: it still ends on its own.
	if entry, _ := host.Manager().Status("s1", runID); entry.State != asyncmgr.StateRunning {
		t.Fatalf("handle = %+v", entry)
	}
	close(release)
	waitFor(t, "run ended", func() bool { e, _ := host.Manager().Status("s1", runID); return e.State != asyncmgr.StateRunning })
}

func TestStartShellAsyncReleaseRacingCompletionKeepsResultAndMessage(t *testing.T) {
	host := newExecAsyncFixtureConfig(t, 10_000, func(*asyncmgr.Config) {}).host
	release := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	// The session's Finish lets the run finish and waits until its result is stored, so the
	// settlement and the completion are simultaneous.
	session := &finishAfterRunSession{release: make(chan struct{}), finishRun: func() { once.Do(func() { close(release) }); time.Sleep(100 * time.Millisecond); close(done) }}
	close(session.release)
	res, err := startFakeShell(context.Background(), host, tools.ExecutionContext{CallID: "c1", SessionKey: "s1", WaitControl: singleSessionControl{session: session}}, 60_000, release)
	if err != nil {
		t.Fatal(err)
	}
	if res.Body != "all done" {
		t.Fatalf("the finished result was lost: %+v", res)
	}
	requireUserRelease(t, res, "exec_", false)
}

// finishAfterRunSession lets the run end during Finish and returns the user's release.
type finishAfterRunSession struct {
	release   chan struct{}
	finishRun func()
}

func (s *finishAfterRunSession) Release() <-chan struct{} { return s.release }
func (s *finishAfterRunSession) Finish(bool) tools.WaitControlSettlement {
	s.finishRun()
	return userStopSettlement
}

func TestStartShellAsyncIneligibleWaitsRegisterNothing(t *testing.T) {
	host := newExecAsyncFixtureConfig(t, 10_000, func(c *asyncmgr.Config) { c.MinWaitMs = 0 }).host
	wc := &multiWaitControl{}
	for name, tc := range map[string]struct {
		execution tools.ExecutionContext
		waitMs    int64
	}{
		"below min wait":  {tools.ExecutionContext{CallID: "c", SessionKey: "s1", WaitControl: wc}, 50},
		"zero wait":       {tools.ExecutionContext{CallID: "c", SessionKey: "s1", WaitControl: wc}, 0},
		"no wait control": {tools.ExecutionContext{CallID: "c", SessionKey: "s1"}, 50},
	} {
		release := make(chan struct{})
		res, err := startFakeShell(context.Background(), host, tc.execution, tc.waitMs, release)
		if err != nil || res.Meta.State != "running" || res.Meta.Conversation != nil {
			t.Errorf("%s: res=%+v err=%v", name, res, err)
		}
		close(release)
	}
	if wc.count() != 0 {
		t.Fatalf("registered %d waits", wc.count())
	}
}

func TestStartShellAsyncConcurrentWaitsReleaseIndependently(t *testing.T) {
	host := newExecAsyncFixtureConfig(t, 10_000, func(*asyncmgr.Config) {}).host
	wc := &multiWaitControl{settled: userStopSettlement}
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	type outcome struct {
		res tools.Result
		err error
	}
	resA, resB := make(chan outcome, 1), make(chan outcome, 1)
	go func() {
		res, err := startFakeShell(context.Background(), host, tools.ExecutionContext{CallID: "a", SessionKey: "s1", WaitControl: wc}, 60_000, releaseA)
		resA <- outcome{res, err}
	}()
	waitFor(t, "first wait", func() bool { return wc.count() == 1 })
	go func() {
		res, err := startFakeShell(context.Background(), host, tools.ExecutionContext{CallID: "b", SessionKey: "s1", WaitControl: wc}, 60_000, releaseB)
		resB <- outcome{res, err}
	}()
	waitFor(t, "second wait", func() bool { return wc.count() == 2 })
	if wc.registration(0).CallID != "a" || wc.registration(1).CallID != "b" {
		t.Fatalf("registrations = %+v / %+v", wc.registration(0), wc.registration(1))
	}
	close(wc.session(t, 0).releaseCh)
	got := <-resA
	if got.err != nil || got.res.Meta.Conversation == nil {
		t.Fatalf("released call = %+v %v", got.res, got.err)
	}
	select {
	case other := <-resB:
		t.Fatalf("releasing one wait released the other: %+v", other)
	case <-time.After(100 * time.Millisecond):
	}
	if got := wc.session(t, 1).finishedWith(); len(got) != 0 {
		t.Fatalf("second session finished early: %v", got)
	}
	close(releaseB)
	got = <-resB
	if got.err != nil || got.res.Body != "all done" || got.res.Meta.Conversation != nil {
		t.Fatalf("second call = %+v %v", got.res, got.err)
	}
	close(releaseA)
}

func TestExecUserReleaseKeepsTheProgramRunning(t *testing.T) {
	f := newExecAsyncFixtureConfig(t, 10_000, func(*asyncmgr.Config) {})
	wc := &multiWaitControl{settled: userStopSettlement}
	go func() { close(wc.session(t, 0).releaseCh) }()
	res, err := f.exec.ExecuteResult(context.Background(),
		f.exec.NormalizeArguments(map[string]any{"code": "sleep 0.4; echo finished", "wait_ms": json.Number("60000")}),
		tools.ExecutionContext{CallID: "exec-call", WorkspaceRoot: f.root, SessionDir: f.root, SessionKey: "s1", WaitControl: wc})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := waitHeadValue(res, "run")
	runID, _ := id.(string)
	if !execRunID.MatchString(runID) {
		t.Fatalf("no run id in %+v", res)
	}
	requireUserRelease(t, res, runID, true)
	if wc.registration(0).CallID != "exec-call" {
		t.Fatalf("registration = %+v", wc.registration(0))
	}
	f.waitState(t, "s1", runID, asyncmgr.StateDone)
}

func TestExecWithoutHandleOwnerRegistersNoWait(t *testing.T) {
	f := newExecAsyncFixtureConfig(t, 10_000, func(*asyncmgr.Config) {})
	wc := &multiWaitControl{}
	res, err := f.exec.ExecuteResult(context.Background(),
		f.exec.NormalizeArguments(map[string]any{"code": "echo inline", "wait_ms": json.Number("60000")}),
		tools.ExecutionContext{CallID: "inline", WorkspaceRoot: f.root, SessionDir: f.root, WaitControl: wc})
	if err != nil || wc.count() != 0 || res.Meta.Conversation != nil {
		t.Fatalf("res=%+v err=%v registrations=%d", res, err, wc.count())
	}
}

func TestToolSmithUserReleaseKeepsTheScriptRunning(t *testing.T) {
	f := newToolSmithAsyncFixture(t, "sleep 0.4; echo '{\"ok\":1}'")
	wc := &multiWaitControl{settled: userStopSettlement}
	go func() { close(wc.session(t, 0).releaseCh) }()
	res, err := f.smith.ExecuteResult(context.Background(),
		f.smith.NormalizeArguments(map[string]any{"code": "x", "wait_ms": json.Number("60000")}),
		tools.ExecutionContext{CallID: "smith-call", WorkspaceRoot: f.root, SessionDir: f.root, SessionKey: "s1", WaitControl: wc})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := waitHeadValue(res, "run")
	runID, _ := id.(string)
	if !toolSmithRunID.MatchString(runID) {
		t.Fatalf("no run id in %+v", res)
	}
	requireUserRelease(t, res, runID, true)
	if wc.registration(0).CallID != "smith-call" {
		t.Fatalf("registration = %+v", wc.registration(0))
	}
	waitFor(t, "script done", func() bool {
		e, _ := f.host.Manager().Status("s1", runID)
		return e.State == asyncmgr.StateDone
	})
}

func TestExtensionAsyncUserReleaseKeepsTheRunGoing(t *testing.T) {
	host, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	wc := &multiWaitControl{settled: userStopSettlement}
	started, release := make(chan struct{}), make(chan struct{})
	go func() { close(wc.session(t, 0).releaseCh) }()
	res, err := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{CallID: "ext-call", SessionKey: "s1", WaitControl: wc},
		WaitMs:    extensionWait(60_000), Run: blockingRun(started, release),
	})
	if err != nil {
		t.Fatal(err)
	}
	id := extensionRunID(t, res)
	requireUserRelease(t, res, id, true)
	if wc.registration(0).CallID != "ext-call" {
		t.Fatalf("registration = %+v", wc.registration(0))
	}
	<-started
	if entry, _ := host.Manager().Status("s1", id); entry.State != asyncmgr.StateRunning {
		t.Fatalf("handle = %+v", entry)
	}
	close(release)
	waitFor(t, "done", func() bool { e, _ := host.Manager().Status("s1", id); return e.State == asyncmgr.StateDone })
}

func TestExtensionAsyncWithoutHandleOwnerRegistersNoWait(t *testing.T) {
	_, _, runner := newExtensionAsyncFixture(t, asyncmgr.DefaultConfig(), testExtensionSpec)
	wc := &multiWaitControl{}
	res, err := runner.Start(context.Background(), extension.AsyncRequest{
		Execution: tools.ExecutionContext{CallID: "ext-inline", WaitControl: wc},
		WaitMs:    extensionWait(60_000),
		Run: func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome {
			return extension.AsyncOutcome{Result: tools.Result{Body: "inline"}}
		},
	})
	if err != nil || res.Body != "inline" || wc.count() != 0 {
		t.Fatalf("res=%+v err=%v registrations=%d", res, err, wc.count())
	}
}
