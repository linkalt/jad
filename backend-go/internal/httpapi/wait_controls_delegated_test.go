package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools"
)

// profileRunners resolves every profile of one session to its own runner, so a caller's run
// and the run it delegates to are two runs with two keys, as in the real flow.
type profileRunners struct {
	reference string
	mu        sync.Mutex
	runners   map[string]RunSession
}

func (r *profileRunners) Resolve(_ context.Context, _, profile, _ string) (ResolvedSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	runner, ok := r.runners[profile]
	if !ok {
		return ResolvedSession{}, &StatusError{Code: http.StatusNotFound, Message: "no such profile"}
	}
	return ResolvedSession{Reference: r.reference, Profile: profile, Runner: runner}, nil
}

func (r *profileRunners) set(profile string, runner RunSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runners[profile] = runner
}

// asyncWaitCall runs async(action=wait) through the real async tool, as the run's own call.
func asyncWaitCall(ctx context.Context, asyncTool tools.Tool, options session.RunOptions, callID, owner string) (string, error) {
	args := map[string]any{"action": "wait", "wait_ms": float64(60_000)}
	if asyncTool.NormalizeArguments != nil {
		args = asyncTool.NormalizeArguments(args)
	}
	execution := options.ToolExecution
	execution.ResultFormat = tools.ResultFormatV2
	execution.CallID = callID
	execution.SessionKey = owner
	res, err := asyncTool.ExecuteResult(ctx, args, execution)
	if err != nil {
		return "", err
	}
	return tools.Render(tools.ResultFormatV2, callID, res)
}

// streamWaitControls attaches to a profile's run stream and sends every wait_controls state on it.
func streamWaitControls(t *testing.T, body io.ReadCloser) <-chan WaitControlsState {
	t.Helper()
	states := make(chan WaitControlsState, 64)
	go func() {
		defer body.Close()
		defer close(states)
		reader := bufio.NewReader(body)
		for {
			event, err := readSSEEvent(reader)
			if err != nil {
				return
			}
			if event.name == "wait_controls" {
				var state WaitControlsState
				if json.Unmarshal(event.data, &state) == nil {
					states <- state
				}
			}
			if event.name == "done" {
				return
			}
		}
	}()
	return states
}

func activeWaitFor(t *testing.T, states <-chan WaitControlsState, callID string) WaitControlActive {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case state, ok := <-states:
			if !ok {
				t.Fatalf("the stream ended before %s's wait was active", callID)
			}
			for _, active := range state.Active {
				if active.CallID == callID {
					return active
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s's wait", callID)
		}
	}
}

// waitEntryState is the state of the run's wait for callID, and whether it has one.
func waitEntryState(run *activeRun, callID string) (waitControlState, bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, entry := range run.waitEntries {
		if entry.callID == callID {
			return entry.state, true
		}
	}
	return 0, false
}

// T-014 D8 / A2: a delegated run (Master -> Executor through profile_message, the caller's
// wait_controls on) shows a stoppable wait on Executor's own stream; releasing it there with a
// message ends only that async call, the message reaches Executor's async result, and neither
// Executor's background handle, Executor's run nor Master's run and wait are stopped.
func TestDelegatedRunWaitReleaseTargetsOnlyThatRunAndCall(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_del","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)
	asyncTool, host := newWaitControlAsyncFixture(t)
	const reference = "canonical-del"
	masterOwner, executorOwner := reference+"\x00master", reference+"\x00executor"
	for id, owner := range map[string]string{"h_master": masterOwner, "h_exec_bg": executorOwner} {
		if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: owner, Kind: "fake", Label: "job"}); err != nil {
			t.Fatal(err)
		}
	}

	masterOut := make(chan string, 1)
	executorOut := make(chan string, 1)
	executorProceed := make(chan struct{})
	resolver := &profileRunners{reference: reference, runners: map[string]RunSession{}}
	resolver.set("master", runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		out, err := asyncWaitCall(ctx, asyncTool, options, "call-master", masterOwner)
		masterOut <- out
		if err != nil {
			return session.RunResult{}, err
		}
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	}))
	resolver.set("executor", runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		if options.ToolExecution.WaitControl == nil {
			executorOut <- "no wait control"
			return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
		}
		out, err := asyncWaitCall(ctx, asyncTool, options, "call-exec", executorOwner)
		executorOut <- out
		if err != nil {
			return session.RunResult{}, err
		}
		select {
		case <-executorProceed:
		case <-ctx.Done():
			return session.RunResult{}, ctx.Err()
		}
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	}))
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 16 * 1024, SSEMaxBufferedBytes: 64 * 1024, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	// Master: a user's run with an async wait of its own.
	startReq, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-del/run?profile=master", strings.NewReader(`{"input":"go","supports_interaction":true}`))
	startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}
	masterStates := streamWaitControls(t, startResp.Body)
	masterWait := activeWaitFor(t, masterStates, "call-master")

	// Executor: the run Master's profile_message starts, with Master's wait_controls on.
	executorRun, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
		Reference:   "sess-del",
		Profile:     "executor",
		Caller:      "master",
		Chain:       []string{"sess-del/master", "sess-del/executor"},
		Message:     "work",
		Depth:       1,
		WaitControl: true,
	})
	if err != nil {
		t.Fatalf("StartProfileRun: %v", err)
	}
	attach, _ := http.NewRequest(http.MethodGet, server.URL+"/api/sessions/sess-del/run/stream?profile=executor", nil)
	attach.Header.Set("Authorization", "Bearer "+testAPIToken)
	attachResp, err := client.Do(attach)
	if err != nil {
		t.Fatal(err)
	}
	if attachResp.StatusCode != http.StatusOK {
		t.Fatalf("attach to Executor's pane: status %d", attachResp.StatusCode)
	}
	executorStates := streamWaitControls(t, attachResp.Body)
	executorWait := activeWaitFor(t, executorStates, "call-exec")
	if !executorWait.CanStop {
		t.Fatalf("Executor's wait is not stoppable: %+v", executorWait)
	}
	if executorWait.WaitID == masterWait.WaitID {
		t.Fatalf("the two runs share wait id %s", executorWait.WaitID)
	}

	// Master's wait id on Executor's pane is not Executor's wait: refused, nothing released.
	wrong := doWaitReleaseHTTP(t, client, server.URL+"/api/sessions/sess-del/run/wait/release?profile=executor", testAPIToken,
		fmt.Sprintf(`{"wait_id":%q,"request_id":"req-wrong","message":"x"}`, masterWait.WaitID))
	if wrong.StatusCode != http.StatusConflict {
		t.Fatalf("Master's wait id on Executor's pane: status %d, want 409", wrong.StatusCode)
	}
	_ = wrong.Body.Close()

	release := doWaitReleaseHTTP(t, client, server.URL+"/api/sessions/sess-del/run/wait/release?profile=executor", testAPIToken,
		fmt.Sprintf(`{"wait_id":%q,"request_id":"req-del","message":"focus on the tests first"}`, executorWait.WaitID))
	if release.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(release.Body)
		t.Fatalf("release status %d: %s", release.StatusCode, body)
	}
	var released struct {
		WaitRelease waitReleaseResult `json:"wait_release"`
	}
	if err := json.NewDecoder(release.Body).Decode(&released); err != nil {
		t.Fatal(err)
	}
	_ = release.Body.Close()
	if released.WaitRelease.CallID != "call-exec" || released.WaitRelease.Status != "released" {
		t.Fatalf("release result = %+v, want Executor's call-exec released", released.WaitRelease)
	}

	select {
	case out := <-executorOut:
		for _, want := range []string{`"user":"focus on the tests first"`, `"pending":1`} {
			if !strings.Contains(out, want) {
				t.Fatalf("Executor's async result misses %q:\n%s", want, out)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Executor's async wait did not return after the release")
	}

	// Only the call ended: the background handle, Executor's run and Master's run and wait go on.
	if entry, err := host.Manager().Status(executorOwner, "h_exec_bg"); err != nil || entry.State != asyncmgr.StateRunning {
		t.Fatalf("Executor's background handle = %+v, %v; want running", entry, err)
	}
	if status := executorRun.Status(); status != "running" {
		t.Fatalf("Executor's run status = %q, want running", status)
	}
	masterRun := handler.runs.current(masterOwner)
	if masterRun == nil || masterRun.state() != "running" {
		t.Fatalf("Master's run is not running")
	}
	if state, ok := waitEntryState(masterRun, "call-master"); !ok || state != waitStateActive {
		t.Fatalf("Master's wait = %v (known %v), want active", state, ok)
	}
	select {
	case out := <-masterOut:
		t.Fatalf("Master's wait returned: %s", out)
	default:
	}
	if entry, err := host.Manager().Status(masterOwner, "h_master"); err != nil || entry.State != asyncmgr.StateRunning {
		t.Fatalf("Master's handle = %+v, %v; want running", entry, err)
	}

	close(executorProceed)
	<-executorRun.Done()
	if status := executorRun.Status(); status != "completed" {
		t.Fatalf("Executor's run ended %q, want completed", status)
	}
	if _, err := host.Manager().Complete("h_master", asyncmgr.Result{State: asyncmgr.StateDone, Summary: "done"}); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-masterOut:
		if strings.Contains(out, `"user":`) {
			t.Fatalf("Master's wait was released by the user: %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Master's wait did not end with its handle")
	}
}

// With the caller's wait_controls off (the default), the same delegated run gets no wait control
// and its async wait offers nothing to release (T-014 scope 1).
func TestDelegatedRunWithoutWaitControlsOffersNoRelease(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_off","status":"completed","output":[]}}`)
	resolver := &profileRunners{reference: "canonical-off", runners: map[string]RunSession{}}
	got := make(chan bool, 1)
	resolver.set("executor", runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		got <- options.ToolExecution.WaitControl != nil
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	}))
	handler := testHandler(t, resolver, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 16 * 1024, RunStateRetention: time.Minute})
	defer handler.Close()
	run, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
		Reference: "sess-off", Profile: "executor", Caller: "master", Chain: []string{"master", "executor"}, Message: "work", Depth: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-run.Done()
	if <-got {
		t.Fatal("a delegated run without wait_controls got a WaitControl")
	}
}

// T-014 scope 6: on a delegated run with wait controls, a user's release, the wait ending with
// its handle and the run being stopped race; every outcome is consistent and race-free: a
// release either wins (the call carries its message) or is refused with 409/404, and once the
// run has ended nothing can be released.
func TestDelegatedRunWaitReleaseRacesWaitAndRunFinish(t *testing.T) {
	asyncTool, host := newWaitControlAsyncFixture(t)
	const reference = "canonical-race"
	resolver := &profileRunners{reference: reference, runners: map[string]RunSession{}}
	handler := testHandler(t, resolver, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 64 * 1024, RunStateRetention: time.Minute})
	defer handler.Close()

	const iterations = 20
	for i := range iterations {
		profile := fmt.Sprintf("executor-%d", i)
		owner := reference + "\x00" + profile
		handleID := fmt.Sprintf("h_del_race_%d", i)
		if err := host.Manager().Register(asyncmgr.Registration{ID: handleID, Owner: owner, Kind: "fake", Label: "race"}); err != nil {
			t.Fatal(err)
		}
		output := make(chan string, 1)
		resolver.set(profile, runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			if options.ToolExecution.WaitControl == nil {
				output <- "no wait control"
				return session.RunResult{}, errors.New("no wait control")
			}
			out, err := asyncWaitCall(ctx, asyncTool, options, "call-race", owner)
			output <- out
			if err != nil {
				return session.RunResult{}, err
			}
			return session.RunResult{TurnID: options.TurnID, Event: json.RawMessage(`{"type":"response.completed","response":{"id":"resp_race","status":"completed","output":[]}}`)}, nil
		}))
		profileRun, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
			Reference: "sess-race", Profile: profile, Caller: "master", Chain: []string{"master", profile}, Message: "work", Depth: 1, WaitControl: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		run := handler.runs.current(owner)
		var waitID string
		for deadline := time.Now().Add(5 * time.Second); waitID == ""; {
			if time.Now().After(deadline) {
				t.Fatalf("iter %d: the wait never became active", i)
			}
			run.mu.Lock()
			for id, entry := range run.waitEntries {
				if entry.callID == "call-race" && entry.state == waitStateActive {
					waitID = id
				}
			}
			run.mu.Unlock()
			if waitID == "" {
				time.Sleep(time.Millisecond)
			}
		}

		start := make(chan struct{})
		var releaseErr error
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			_, releaseErr = run.releaseWait(waitID, fmt.Sprintf("req-del-race-%d", i), "race message")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = host.Manager().Complete(handleID, asyncmgr.Result{State: asyncmgr.StateDone, Summary: "done"})
		}()
		go func() {
			defer wg.Done()
			<-start
			handler.runs.stop(owner)
		}()
		close(start)
		wg.Wait()
		select {
		case <-profileRun.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("iter %d: the run did not end", i)
		}
		out := <-output
		if releaseErr != nil {
			var statusErr *StatusError
			if !errors.As(releaseErr, &statusErr) || (statusErr.Code != http.StatusConflict && statusErr.Code != http.StatusNotFound) {
				t.Fatalf("iter %d: a lost release = %v, want 409 or 404", i, releaseErr)
			}
		}
		if strings.Contains(out, `"user":`) && !strings.Contains(out, "race message") {
			t.Fatalf("iter %d: a released wait lost its message:\n%s", i, out)
		}
		if _, err := run.releaseWait(waitID, fmt.Sprintf("req-del-race-after-%d", i), "late"); err == nil {
			t.Fatalf("iter %d: a release after the run ended succeeded", i)
		}
		if state, ok := waitEntryState(run, "call-race"); ok && state == waitStateActive {
			t.Fatalf("iter %d: the wait is still active after the run ended", i)
		}
	}
}
