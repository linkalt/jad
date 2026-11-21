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
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

type waitControlFakeDriver struct {
	host *native.AsyncHost
}

func (d *waitControlFakeDriver) Kind() asyncmgr.Kind { return "fake" }

func (d *waitControlFakeDriver) Stop(id, reason string) {
	_, _ = d.host.Manager().Complete(id, asyncmgr.Result{State: asyncmgr.StateStopped, Reason: reason})
}

func newWaitControlAsyncFixture(t *testing.T) (tools.Tool, *native.AsyncHost) {
	t.Helper()
	cfg := asyncmgr.DefaultConfig()
	cfg.WaitingConversation = asyncmgr.WaitingConversationConfig{Enabled: true, MinWaitMs: 30_000}
	host, err := native.NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	driver := &waitControlFakeDriver{host: host}
	if err := host.Manager().AddDriver(driver); err != nil {
		t.Fatal(err)
	}
	tool, err := native.NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return tool, host
}

func doWaitReleaseHTTP(t *testing.T, client *http.Client, url, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func decodeWaitControlsPayload(t *testing.T, data []byte) WaitControlsState {
	t.Helper()
	var state WaitControlsState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("unmarshal wait_controls %q: %v", string(data), err)
	}
	return state
}

func TestWaitControlEligibilityGating(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_gate","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)
	type observed struct {
		hasWaitControl bool
	}
	observedCh := make(chan observed, 8)
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		observedCh <- observed{hasWaitControl: options.ToolExecution.WaitControl != nil}
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "sess-gate", Profile: "dev", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 16 * 1024, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	// 1. Main user run with supports_interaction: true -> WaitControl wired
	req1, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-gate/run?profile=dev", strings.NewReader(`{"input":"hi","supports_interaction":true}`))
	req1.Header.Set("Authorization", "Bearer "+testAPIToken)
	req1.Header.Set("Content-Type", "application/json")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if got := <-observedCh; !got.hasWaitControl {
		t.Fatalf("expected WaitControl wired for main run with supports_interaction=true")
	}

	// 2. Main user run with supports_interaction: false -> WaitControl nil
	req2, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-gate/run?profile=dev", strings.NewReader(`{"input":"hi","supports_interaction":false}`))
	req2.Header.Set("Authorization", "Bearer "+testAPIToken)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if got := <-observedCh; got.hasWaitControl {
		t.Fatalf("expected WaitControl nil when supports_interaction=false")
	}

	// 3. ProfileRun (source != "") -> WaitControl nil even though profile_run sets supportsInteraction=true
	pRun, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
		Reference: "sess-gate",
		Profile:   "dev",
		Caller:    "caller-profile",
		Chain:     []string{"caller-profile", "dev"},
		Depth:     1,
		Message:   "hello",
	})
	if err != nil {
		t.Fatalf("StartProfileRun: %v", err)
	}
	<-pRun.Done()
	if got := <-observedCh; got.hasWaitControl {
		t.Fatalf("expected WaitControl nil for profile_run")
	}

	// 4. Direct depth > 0 run check
	run, err := handler.runs.begin("sess-depth\x00dev", "turn-depth")
	if err != nil {
		t.Fatal(err)
	}
	run.mu.Lock()
	run.supportsInteraction = true
	run.depth = 1
	run.mu.Unlock()
	if run.canWaitControl() {
		t.Fatalf("expected canWaitControl() == false when depth > 0")
	}
	// The delegated flag does not open a run that is not a profile_message run.
	run.mu.Lock()
	run.delegatedWaitControl = true
	run.mu.Unlock()
	if run.canWaitControl() {
		t.Fatalf("expected canWaitControl() == false for a depth-1 run without the profile_message source")
	}
	run.finish("completed", nil)

	// 5. ProfileRun whose caller turned wait_controls on (T-014 D5) -> WaitControl wired
	startDelegated := func(depth int, waitControl bool) bool {
		t.Helper()
		pRun, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
			Reference:   "sess-gate",
			Profile:     "dev",
			Caller:      "caller-profile",
			Chain:       []string{"caller-profile", "dev"},
			Depth:       depth,
			Message:     "hello",
			WaitControl: waitControl,
		})
		if err != nil {
			t.Fatalf("StartProfileRun: %v", err)
		}
		<-pRun.Done()
		return (<-observedCh).hasWaitControl
	}
	if !startDelegated(1, true) {
		t.Fatalf("expected WaitControl wired for a delegated depth-1 run with wait_controls on")
	}
	if !startDelegated(2, true) {
		t.Fatalf("expected WaitControl wired for a delegated depth-2 run with wait_controls on")
	}
	// 6. A profile_message run at depth 0 (the remote API's shape) never gets it, flag or not.
	if startDelegated(0, true) {
		t.Fatalf("expected WaitControl nil for a depth-0 profile_message run")
	}
	// 7. The delegated flag still needs supportsInteraction.
	flagged, err := handler.runs.beginFrom("sess-flag\x00dev", "turn-flag", profileMessageSource, "caller-profile")
	if err != nil {
		t.Fatal(err)
	}
	flagged.mu.Lock()
	flagged.depth = 1
	flagged.delegatedWaitControl = true
	flagged.mu.Unlock()
	if flagged.canWaitControl() {
		t.Fatalf("expected canWaitControl() == false without supportsInteraction")
	}
	flagged.finish("completed", nil)
}

func TestWaitControlsPublishMessagesLatestReplyAndReplay(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_wc","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}`)
	asyncTool, host := newWaitControlAsyncFixture(t)
	owner := "canonical-wc\x00dev"
	if err := host.Manager().Register(asyncmgr.Registration{
		ID: "h_wc_1", Owner: owner, Kind: "fake", Label: "background job",
	}); err != nil {
		t.Fatal(err)
	}

	allowRound2Finish := make(chan struct{})
	round2Started := make(chan struct{})
	runner := runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		wc := options.ToolExecution.WaitControl
		if wc == nil {
			return session.RunResult{}, fmt.Errorf("missing WaitControl")
		}
		// Unsolicited PublishMessages before any user release: populates call_messages, NOT latest_reply.
		wc.PublishMessages("call-unsolicited", "  Initial proactive update  ")

		// Execute real async(wait) with messages.
		args := map[string]any{"action": "wait", "wait_ms": float64(60_000), "messages": "Waiting for worker..."}
		if asyncTool.NormalizeArguments != nil {
			args = asyncTool.NormalizeArguments(args)
		}
		execCtx := options.ToolExecution
		execCtx.CallID = "call-wait-1"
		execCtx.SessionKey = owner
		res1, err := asyncTool.ExecuteResult(ctx, args, execCtx)
		if err != nil {
			return session.RunResult{}, err
		}
		out1, err := tools.Render(res1)
		if err != nil {
			return session.RunResult{}, err
		}
		if conversation := res1.Meta.Conversation; conversation == nil || conversation.Reason != "user_released_wait" {
			return session.RunResult{}, fmt.Errorf("released wait meta conversation = %+v, want user_released_wait", conversation)
		}
		for _, want := range []string{
			`"user":"How long this async run?"`,
			`"pending":1`,
		} {
			if !strings.Contains(out1, want) {
				return session.RunResult{}, fmt.Errorf("released wait output missing %q:\n%s", want, out1)
			}
		}

		// Round 2: model replies via async(wait, messages=...) -> should set latest_reply!
		close(round2Started)
		wc.PublishMessages("call-reply-2", "About 20 seconds left.")
		// A second PublishMessages without another user release must NOT bump latest_reply.Seq.
		wc.PublishMessages("call-followup-3", "Extra note without new release.")
		<-allowRound2Finish

		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-wc", Profile: "dev", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 16 * 1024, SSEMaxBufferedBytes: 32 * 1024, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	startReq, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-wc/run?profile=dev", strings.NewReader(`{"input":"go","supports_interaction":true}`))
	startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}

	waitEvents := make(chan WaitControlsState, 32)
	streamDone := make(chan error, 1)
	go func() {
		defer startResp.Body.Close()
		reader := bufio.NewReader(startResp.Body)
		for {
			ev, err := readSSEEvent(reader)
			if err != nil {
				if err == io.EOF {
					streamDone <- nil
				} else {
					streamDone <- err
				}
				return
			}
			if ev.name == "wait_controls" {
				waitEvents <- decodeWaitControlsPayload(t, ev.data)
			}
			if ev.name == "done" {
				streamDone <- nil
				return
			}
		}
	}()

	var activeWait WaitControlActive
	var sawUnsolicited bool
	for activeWait.WaitID == "" {
		select {
		case st := <-waitEvents:
			if st.LatestReply != nil {
				t.Fatalf("unexpected unsolicited latest_reply before user release: %+v", st.LatestReply)
			}
			if st.CallMessages["call-unsolicited"] == "Initial proactive update" {
				sawUnsolicited = true
			}
			if len(st.Active) == 1 {
				activeWait = st.Active[0]
			}
		case err := <-streamDone:
			t.Fatalf("stream ended before wait started: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for active wait_controls")
		}
	}
	if !sawUnsolicited {
		t.Fatal("expected unsolicited PublishMessages in call_messages")
	}
	if !strings.HasPrefix(activeWait.WaitID, "w_") || activeWait.CallID != "call-wait-1" || !activeWait.CanStop || activeWait.EffectiveWaitMs != 60_000 || activeWait.Messages != "Waiting for worker..." {
		t.Fatalf("unexpected active wait entry: %+v", activeWait)
	}
	if _, err := time.Parse(time.RFC3339Nano, activeWait.StartedAt); err != nil {
		t.Fatalf("invalid started_at %q: %v", activeWait.StartedAt, err)
	}
	if _, err := time.Parse(time.RFC3339Nano, activeWait.DeadlineAt); err != nil {
		t.Fatalf("invalid deadline_at %q: %v", activeWait.DeadlineAt, err)
	}

	// Re-attach mid-run and verify beginSubscribe replays wait_controls.
	attachReq, _ := http.NewRequest(http.MethodGet, server.URL+"/api/sessions/sess-wc/run/stream?profile=dev", nil)
	attachReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	attachResp, err := client.Do(attachReq)
	if err != nil {
		t.Fatal(err)
	}
	attachReader := bufio.NewReader(attachResp.Body)
	var replayed bool
	for i := 0; i < 6; i++ {
		ev, err := readSSEEvent(attachReader)
		if err != nil {
			t.Fatalf("read reattach event: %v", err)
		}
		if ev.name == "wait_controls" {
			st := decodeWaitControlsPayload(t, ev.data)
			if len(st.Active) != 1 || st.Active[0].WaitID != activeWait.WaitID || st.CallMessages["call-wait-1"] != "Waiting for worker..." {
				t.Fatalf("replayed wait_controls mismatch: %+v", st)
			}
			replayed = true
			break
		}
	}
	_ = attachResp.Body.Close()
	if !replayed {
		t.Fatal("mid-run SSE attach did not replay wait_controls")
	}

	// Release wait via HTTP with surrounding whitespace in message.
	releaseURL := server.URL + "/api/sessions/sess-wc/run/wait/release?profile=dev"
	relResp := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-1","message":"  How long this async run?  "}`, activeWait.WaitID))
	var relBody struct {
		WaitRelease waitReleaseResult `json:"wait_release"`
	}
	decodeResponse(t, relResp, &relBody)
	if relBody.WaitRelease.Status != "released" || relBody.WaitRelease.WaitID != activeWait.WaitID || relBody.WaitRelease.CallID != "call-wait-1" || relBody.WaitRelease.RequestID != "req-1" {
		t.Fatalf("unexpected release response: %+v", relBody.WaitRelease)
	}

	// Wait for cleared active + round 2 reply.
	select {
	case <-round2Started:
	case err := <-streamDone:
		t.Fatalf("stream ended before round 2 started: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for round 2")
	}
	var clearedActive, sawReply bool
	var replySeq uint64
	deadline := time.After(3 * time.Second)
	for !clearedActive || !sawReply {
		select {
		case st := <-waitEvents:
			if len(st.Active) == 0 {
				clearedActive = true
			}
			if st.LatestReply != nil {
				if st.LatestReply.CallID == "call-reply-2" && st.LatestReply.Messages == "About 20 seconds left." && st.LatestReply.Seq == 1 {
					sawReply = true
					replySeq = st.LatestReply.Seq
				} else if st.LatestReply.CallID == "call-followup-3" || st.LatestReply.Seq > 1 {
					t.Fatalf("unexpected second latest_reply bump without another user release: %+v", st.LatestReply)
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for clearedActive=%v sawReply=%v", clearedActive, sawReply)
		}
	}
	if replySeq != 1 {
		t.Fatalf("expected replySeq=1, got %d", replySeq)
	}

	// Idempotent retry while running returns cached 200.
	retryResp := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-1","message":"ignored"}`, activeWait.WaitID))
	var retryBody struct {
		WaitRelease waitReleaseResult `json:"wait_release"`
	}
	decodeResponse(t, retryResp, &retryBody)
	if retryBody.WaitRelease != relBody.WaitRelease {
		t.Fatalf("idempotent retry mismatch: got %+v want %+v", retryBody.WaitRelease, relBody.WaitRelease)
	}

	// Same request_id with a different wait_id returns 409 Conflict.
	diffWaitResp := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, `{"wait_id":"w_other","request_id":"req-1","message":""}`)
	if diffWaitResp.StatusCode != http.StatusConflict {
		t.Fatalf("different wait_id with same request_id status = %d, want 409", diffWaitResp.StatusCode)
	}
	_ = diffWaitResp.Body.Close()

	// Background handle must still be alive.
	listRes, err := host.Manager().List(asyncmgr.ListQuery{Owner: owner})
	if err != nil || listRes.Counts.Active != 1 {
		t.Fatalf("expected active background handle preserved, err=%v counts=%+v", err, listRes.Counts)
	}

	close(allowRound2Finish)
	select {
	case err := <-streamDone:
		if err != nil {
			t.Fatalf("stream error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not finish")
	}

	// Idempotent retry AFTER run finished still returns cached 200 while retained.
	postFinishRetry := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-1"}`, activeWait.WaitID))
	var postFinishBody struct {
		WaitRelease waitReleaseResult `json:"wait_release"`
	}
	decodeResponse(t, postFinishRetry, &postFinishBody)
	if postFinishBody.WaitRelease != relBody.WaitRelease {
		t.Fatalf("post-finish retry mismatch: got %+v want %+v", postFinishBody.WaitRelease, relBody.WaitRelease)
	}

	// New request_id after run finished returns 409 Conflict.
	postFinishNew := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-after-end"}`, activeWait.WaitID))
	if postFinishNew.StatusCode != http.StatusConflict {
		t.Fatalf("post-finish new request_id status = %d, want 409", postFinishNew.StatusCode)
	}
	_ = postFinishNew.Body.Close()
}

func TestWaitReleaseEmptyMessageAndSettledConflict(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_empty","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)
	asyncTool, host := newWaitControlAsyncFixture(t)
	owner := "canonical-empty\x00dev"
	if err := host.Manager().Register(asyncmgr.Registration{
		ID: "h_empty_1", Owner: owner, Kind: "fake", Label: "job",
	}); err != nil {
		t.Fatal(err)
	}

	round2Hold := make(chan struct{})
	round2Ready := make(chan struct{})
	runner := runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		args := map[string]any{"action": "wait", "wait_ms": float64(60_000)}
		if asyncTool.NormalizeArguments != nil {
			args = asyncTool.NormalizeArguments(args)
		}
		execCtx := options.ToolExecution
		execCtx.CallID = "call-empty-1"
		execCtx.SessionKey = owner
		res, err := asyncTool.ExecuteResult(ctx, args, execCtx)
		if err != nil {
			return session.RunResult{}, err
		}
		out, err := tools.Render(res)
		if err != nil {
			return session.RunResult{}, err
		}
		if conversation := res.Meta.Conversation; conversation == nil || conversation.Reason != "user_released_wait" {
			return session.RunResult{}, fmt.Errorf("empty-message released wait meta conversation = %+v, want user_released_wait", conversation)
		}
		for _, want := range []string{
			`"user":""`,
			`"pending":1`,
		} {
			if !strings.Contains(out, want) {
				return session.RunResult{}, fmt.Errorf("empty-message released output missing %q:\n%s", want, out)
			}
		}

		// Second wait completes naturally so we can test 409 on a settled wait while run is still running.
		s, ok := options.ToolExecution.WaitControl.StartWait(tools.WaitControlRegistration{
			CallID:          "call-settled-2",
			EffectiveWaitMs: 60_000,
			StartedAt:       time.Now(),
			DeadlineAt:      time.Now().Add(60_000 * time.Millisecond),
		})
		if !ok {
			return session.RunResult{}, fmt.Errorf("StartWait 2 failed")
		}
		s.Finish(false)
		close(round2Ready)
		<-round2Hold
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-wc", Profile: "dev", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 16 * 1024, SSEMaxBufferedBytes: 32 * 1024, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	startReq, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-empty/run?profile=dev", strings.NewReader(`{"input":"go","supports_interaction":true}`))
	startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}

	waitEvents := make(chan WaitControlsState, 32)
	streamDone := make(chan error, 1)
	go func() {
		defer startResp.Body.Close()
		reader := bufio.NewReader(startResp.Body)
		for {
			ev, err := readSSEEvent(reader)
			if err != nil {
				if err == io.EOF {
					streamDone <- nil
				} else {
					streamDone <- err
				}
				return
			}
			if ev.name == "wait_controls" {
				waitEvents <- decodeWaitControlsPayload(t, ev.data)
			}
			if ev.name == "done" {
				streamDone <- nil
				return
			}
		}
	}()

	var wait1ID string
	for wait1ID == "" {
		select {
		case st := <-waitEvents:
			if len(st.Active) == 1 {
				wait1ID = st.Active[0].WaitID
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for wait1")
		}
	}

	releaseURL := server.URL + "/api/sessions/sess-empty/run/wait/release?profile=dev"
	resp1 := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-empty"}`, wait1ID))
	if resp1.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp1.Body)
		t.Fatalf("empty message release status=%d body=%s", resp1.StatusCode, body)
	}
	_ = resp1.Body.Close()

	select {
	case <-round2Ready:
	case err := <-streamDone:
		t.Fatalf("stream ended before round2Ready: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for round2Ready")
	}
	var wait2ID string
	deadline := time.After(3 * time.Second)
	for wait2ID == "" {
		select {
		case st := <-waitEvents:
			for _, a := range st.Active {
				if a.CallID == "call-settled-2" {
					wait2ID = a.WaitID
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for wait2ID")
		}
	}

	// Releasing already-settled wait2 returns 409 Conflict.
	settledResp := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"req-settled-2"}`, wait2ID))
	if settledResp.StatusCode != http.StatusConflict {
		t.Fatalf("settled wait release status = %d, want 409", settledResp.StatusCode)
	}
	_ = settledResp.Body.Close()

	close(round2Hold)
	<-streamDone
}

func TestWaitReleaseValidationAndErrors(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_val","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)
	runHold := make(chan struct{})
	runStarted := make(chan struct{})
	resolver := &fakeResolver{
		resolved: ResolvedSession{
			Reference: "sess-val",
			Profile:   "dev",
			Runner: runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				close(runStarted)
				<-runHold
				return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
			}),
		},
	}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 12 * 1024, SSEMaxBufferedBytes: 16 * 1024, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	url := server.URL + "/api/sessions/sess-val/run/wait/release?profile=dev"

	// 1. Unauthenticated -> 401
	unauth := doWaitReleaseHTTP(t, client, url, "", `{"wait_id":"w_1","request_id":"r_1"}`)
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauth.StatusCode)
	}
	_ = unauth.Body.Close()

	// 2. No active run -> 404
	noRun := doWaitReleaseHTTP(t, client, url, testAPIToken, `{"wait_id":"w_1","request_id":"r_1"}`)
	if noRun.StatusCode != http.StatusNotFound {
		t.Fatalf("no active run status = %d, want 404", noRun.StatusCode)
	}
	_ = noRun.Body.Close()

	// 3. Unknown session -> 404
	resolver.mu.Lock()
	resolver.err = &StatusError{Code: http.StatusNotFound, Message: "session not found"}
	resolver.mu.Unlock()
	unknownSess := doWaitReleaseHTTP(t, client, url, testAPIToken, `{"wait_id":"w_1","request_id":"r_1"}`)
	if unknownSess.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", unknownSess.StatusCode)
	}
	_ = unknownSess.Body.Close()
	resolver.mu.Lock()
	resolver.err = nil
	resolver.mu.Unlock()

	// Start an active run for body validation checks.
	startReq, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-val/run?profile=dev", strings.NewReader(`{"input":"go","supports_interaction":true}`))
	startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}
	defer startResp.Body.Close()
	<-runStarted

	longReqID := strings.Repeat("r", 257)
	longMsg := strings.Repeat("a", 8193)
	oversizedBody := `{"wait_id":"w_1","request_id":"r_1","message":"` + strings.Repeat("b", 13*1024) + `"}`

	cases := []struct {
		name   string
		body   string
		status int
	}{
		{name: "invalid json", body: `{bad`, status: http.StatusBadRequest},
		{name: "non-object", body: `[]`, status: http.StatusBadRequest},
		{name: "trailing json", body: `{"wait_id":"w_1","request_id":"r_1"}{}`, status: http.StatusBadRequest},
		{name: "missing wait_id", body: `{"request_id":"r_1"}`, status: http.StatusBadRequest},
		{name: "empty wait_id", body: `{"wait_id":"   ","request_id":"r_1"}`, status: http.StatusBadRequest},
		{name: "non-string wait_id", body: `{"wait_id":123,"request_id":"r_1"}`, status: http.StatusBadRequest},
		{name: "missing request_id", body: `{"wait_id":"w_1"}`, status: http.StatusBadRequest},
		{name: "empty request_id", body: `{"wait_id":"w_1","request_id":""}`, status: http.StatusBadRequest},
		{name: "request_id too long", body: `{"wait_id":"w_1","request_id":"` + longReqID + `"}`, status: http.StatusBadRequest},
		{name: "non-string message number", body: `{"wait_id":"w_1","request_id":"r_1","message":123}`, status: http.StatusBadRequest},
		{name: "non-string message null", body: `{"wait_id":"w_1","request_id":"r_1","message":null}`, status: http.StatusBadRequest},
		{name: "message over 8192 bytes", body: `{"wait_id":"w_1","request_id":"r_1","message":"` + longMsg + `"}`, status: http.StatusBadRequest},
		{name: "oversized body", body: oversizedBody, status: http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		resp := doWaitReleaseHTTP(t, client, url, testAPIToken, tc.body)
		if resp.StatusCode != tc.status {
			b, _ := io.ReadAll(resp.Body)
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, resp.StatusCode, tc.status, b)
		}
		_ = resp.Body.Close()
	}

	close(runHold)
}

func TestWaitReleaseConcurrentRaceStress(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.WaitingConversation = asyncmgr.WaitingConversationConfig{Enabled: true, MinWaitMs: 1000}
	host, err := native.NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	driver := &waitControlFakeDriver{host: host}
	if err := host.Manager().AddDriver(driver); err != nil {
		t.Fatal(err)
	}
	registry := newRunRegistry(time.Minute, 16*1024, 0)
	defer registry.close(time.Second)

	const iterations = 40
	for i := 0; i < iterations; i++ {
		run, err := registry.begin(fmt.Sprintf("race-%d\x00dev", i), fmt.Sprintf("turn-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		run.mu.Lock()
		run.supportsInteraction = true
		run.mu.Unlock()

		owner := fmt.Sprintf("owner-race-%d", i)
		hID := fmt.Sprintf("h_race_%d", i)
		if err := host.Manager().Register(asyncmgr.Registration{
			ID: hID, Owner: owner, Kind: "fake", Label: "race",
		}); err != nil {
			t.Fatal(err)
		}

		wc := run.waitControlHandler()
		releaseCh := make(chan struct{})
		waitReady := make(chan string, 1)
		var session tools.WaitControlSession
		var sessionMu sync.Mutex

		var waitResult asyncmgr.WaitResult
		var waitErr error
		var waitDone sync.WaitGroup
		waitDone.Add(1)
		go func() {
			defer waitDone.Done()
			waitResult, waitErr = host.Manager().WaitWithRelease(context.Background(), owner, nil, 5*time.Second, releaseCh, func() {
				now := time.Now()
				s, ok := wc.StartWait(tools.WaitControlRegistration{
					CallID:          "call-race",
					EffectiveWaitMs: 5000,
					StartedAt:       now,
					DeadlineAt:      now.Add(5 * time.Second),
				})
				if !ok {
					return
				}
				sessionMu.Lock()
				session = s
				sessionMu.Unlock()
				go func() {
					select {
					case <-s.Release():
						close(releaseCh)
					case <-run.done:
					}
				}()
				waitReady <- s.(*waitControlSession).entry.waitID
			})
		}()

		waitID := <-waitReady
		startBarrier := make(chan struct{})

		var releaseErr error
		var releaseWG sync.WaitGroup
		releaseWG.Add(2)
		go func() {
			defer releaseWG.Done()
			<-startBarrier
			_, releaseErr = run.releaseWait(waitID, fmt.Sprintf("req-race-%d", i), "race message")
		}()
		go func() {
			defer releaseWG.Done()
			<-startBarrier
			_, _ = host.Manager().Complete(hID, asyncmgr.Result{State: asyncmgr.StateDone, Summary: "done"})
		}()

		close(startBarrier)
		releaseWG.Wait()
		waitDone.Wait()

		if waitErr != nil {
			t.Fatalf("iter %d: WaitWithRelease err: %v", i, waitErr)
		}
		sessionMu.Lock()
		s := session
		sessionMu.Unlock()
		settlement := s.Finish(waitResult.Released)

		if releaseErr == nil {
			if !settlement.UserReleased || settlement.Message != "race message" {
				t.Fatalf("iter %d: HTTP release returned 200 OK, but settlement=%+v", i, settlement)
			}
		} else {
			var statusErr *StatusError
			if !errors.As(releaseErr, &statusErr) || statusErr.Code != http.StatusConflict {
				t.Fatalf("iter %d: expected 409 Conflict when release lost, got %v", i, releaseErr)
			}
		}
		run.finish("completed", nil)
	}
}

func TestWaitReleaseReceiptCacheBounded(t *testing.T) {
	registry := newRunRegistry(time.Minute, 16*1024, 0)
	defer registry.close(time.Second)
	run, err := registry.begin("cache-sess\x00dev", "turn-cache")
	if err != nil {
		t.Fatal(err)
	}
	defer run.finish("completed", nil)

	run.mu.Lock()
	for i := 0; i < maxWaitReleaseReceipts+10; i++ {
		reqID := fmt.Sprintf("req-%03d", i)
		run.storeWaitReleaseReceiptLocked(reqID, "w_1", waitReleaseResult{WaitID: "w_1", RequestID: reqID, Status: "released"})
	}
	gotLen := len(run.waitReleaseReceipts)
	_, hasOldest := run.waitReleaseReceipts["req-000"]
	_, hasNewest := run.waitReleaseReceipts[fmt.Sprintf("req-%03d", maxWaitReleaseReceipts+9)]
	run.mu.Unlock()

	if gotLen != maxWaitReleaseReceipts {
		t.Fatalf("cache len = %d, want %d", gotLen, maxWaitReleaseReceipts)
	}
	if hasOldest {
		t.Fatal("expected oldest receipt to be evicted")
	}
	if !hasNewest {
		t.Fatal("expected newest receipt to be retained")
	}
}

func TestWaitControlsMultiTurnAndSteerContinuity(t *testing.T) {
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp_multi","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"all done"}]}]}}`)
	asyncTool, host := newWaitControlAsyncFixture(t)
	owner := "canonical-multi\x00dev"
	if err := host.Manager().Register(asyncmgr.Registration{
		ID: "h_multi_1", Owner: owner, Kind: "fake", Label: "multi-turn job",
	}); err != nil {
		t.Fatal(err)
	}

	steerReceived := make(chan struct{})
	allowFinish := make(chan struct{})
	runner := runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		execCtx := options.ToolExecution
		execCtx.SessionKey = owner
		wc := execCtx.WaitControl
		if wc == nil {
			return session.RunResult{}, fmt.Errorf("missing WaitControl")
		}

		// Turn 1: initial long wait (>= MinWaitMs 30s), released by user with message 1.
		execCtx.CallID = "call-turn-1"
		args1 := asyncTool.NormalizeArguments(map[string]any{"action": "wait", "wait_ms": float64(60_000)})
		res1, err := asyncTool.ExecuteResult(ctx, args1, execCtx)
		var out1 string
		if err == nil {
			out1, err = tools.Render(res1)
		}
		if err != nil || !strings.Contains(out1, `"user":"Question 1"`) {
			return session.RunResult{}, fmt.Errorf("turn 1 wait failed: err=%v out=%s", err, out1)
		}
		if !wc.IsConversationActive() {
			return session.RunResult{}, fmt.Errorf("expected IsConversationActive() == true after release 1")
		}

		// Turn 2: model replies with short wait (5000ms < MinWaitMs 30000ms) + messages -> MUST still register as stoppable!
		execCtx.CallID = "call-turn-2"
		args2 := asyncTool.NormalizeArguments(map[string]any{"action": "wait", "wait_ms": float64(5_000), "messages": "Answer 1"})
		res2, err := asyncTool.ExecuteResult(ctx, args2, execCtx)
		var out2 string
		if err == nil {
			out2, err = tools.Render(res2)
		}
		if err != nil || !strings.Contains(out2, `"user":"Follow-up 2"`) {
			return session.RunResult{}, fmt.Errorf("turn 2 wait failed: err=%v out=%s", err, out2)
		}

		// Turn 3: model calls short wait WITHOUT messages (still active conversation) -> MUST still register as stoppable!
		execCtx.CallID = "call-turn-3"
		args3 := asyncTool.NormalizeArguments(map[string]any{"action": "wait", "wait_ms": float64(5_000)})
		res3, err := asyncTool.ExecuteResult(ctx, args3, execCtx)
		var out3 string
		if err == nil {
			out3, err = tools.Render(res3)
		}
		if err != nil || !strings.Contains(out3, `"user":"Follow-up 3"`) {
			return session.RunResult{}, fmt.Errorf("turn 3 wait failed: err=%v out=%s", err, out3)
		}

		// Now wait for /run/steer to mark awaitingReply, then publish a reply.
		<-steerReceived
		wc.PublishMessages("call-after-steer", "Steer reply")
		<-allowFinish
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})

	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-multi", Profile: "dev", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 16 * 1024, SSEMaxBufferedBytes: 32 * 1024, RunStateRetention: time.Minute, SteerMaxPending: 4,
	})
	defer handler.Close()
	server := httptest.NewServer(handler)
	defer server.Close()
	client := server.Client()

	startReq, _ := http.NewRequest(http.MethodPost, server.URL+"/api/sessions/sess-multi/run?profile=dev", strings.NewReader(`{"input":"go","supports_interaction":true}`))
	startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
	startReq.Header.Set("Content-Type", "application/json")
	startResp, err := client.Do(startReq)
	if err != nil {
		t.Fatal(err)
	}

	waitEvents := make(chan WaitControlsState, 32)
	streamDone := make(chan error, 1)
	go func() {
		defer startResp.Body.Close()
		reader := bufio.NewReader(startResp.Body)
		for {
			ev, err := readSSEEvent(reader)
			if err != nil {
				streamDone <- err
				return
			}
			if ev.name == "wait_controls" {
				waitEvents <- decodeWaitControlsPayload(t, ev.data)
			}
			if ev.name == "done" {
				streamDone <- nil
				return
			}
		}
	}()

	awaitActive := func(callID string) WaitControlsState {
		deadline := time.After(3 * time.Second)
		for {
			select {
			case st := <-waitEvents:
				if len(st.Active) == 1 && st.Active[0].CallID == callID {
					return st
				}
			case err := <-streamDone:
				t.Fatalf("stream ended before %s active: %v", callID, err)
			case <-deadline:
				t.Fatalf("timed out waiting for %s active", callID)
			}
		}
	}

	releaseURL := server.URL + "/api/sessions/sess-multi/run/wait/release?profile=dev"

	// Turn 1 active -> release 1
	st1 := awaitActive("call-turn-1")
	r1 := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"m-1","message":"Question 1"}`, st1.Active[0].WaitID))
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("release 1 status = %d", r1.StatusCode)
	}
	_ = r1.Body.Close()

	// Turn 2 active (5000ms < 30000ms MinWaitMs, with Answer 1 + latest_reply.Seq == 1) -> release 2
	st2 := awaitActive("call-turn-2")
	if !st2.Active[0].CanStop || st2.Active[0].Messages != "Answer 1" {
		t.Fatalf("turn 2 active mismatch: %+v", st2.Active[0])
	}
	if st2.LatestReply == nil || st2.LatestReply.Seq != 1 || st2.LatestReply.Messages != "Answer 1" {
		t.Fatalf("turn 2 latest_reply = %+v, want Seq 1 Answer 1", st2.LatestReply)
	}
	r2 := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"m-2","message":"Follow-up 2"}`, st2.Active[0].WaitID))
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("release 2 status = %d", r2.StatusCode)
	}
	_ = r2.Body.Close()

	// Turn 3 active (5000ms < 30000ms MinWaitMs, NO messages) -> release 3
	st3 := awaitActive("call-turn-3")
	if !st3.Active[0].CanStop {
		t.Fatalf("turn 3 active mismatch: %+v", st3.Active[0])
	}
	r3 := doWaitReleaseHTTP(t, client, releaseURL, testAPIToken, fmt.Sprintf(`{"wait_id":%q,"request_id":"m-3","message":"Follow-up 3"}`, st3.Active[0].WaitID))
	if r3.StatusCode != http.StatusOK {
		t.Fatalf("release 3 status = %d", r3.StatusCode)
	}
	_ = r3.Body.Close()

	// Steer during active wait conversation sets awaitingReply=true -> PublishMessages emits latest_reply.Seq == 2.
	steerResp := doWaitReleaseHTTP(t, client, server.URL+"/api/sessions/sess-multi/run/steer?profile=dev", testAPIToken, `{"input":"Extra steer note"}`)
	if steerResp.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(steerResp.Body)
		t.Fatalf("steer status = %d body=%s", steerResp.StatusCode, body)
	}
	_ = steerResp.Body.Close()
	close(steerReceived)

	deadline := time.After(3 * time.Second)
	for {
		select {
		case st := <-waitEvents:
			if st.LatestReply != nil && st.LatestReply.CallID == "call-after-steer" {
				if st.LatestReply.Seq != 2 || st.LatestReply.Messages != "Steer reply" {
					t.Fatalf("steer reply = %+v", st.LatestReply)
				}
				goto gotSteerReply
			}
		case err := <-streamDone:
			t.Fatalf("stream ended before steer reply: %v", err)
		case <-deadline:
			t.Fatal("timed out waiting for steer reply")
		}
	}
gotSteerReply:
	close(allowFinish)
	if err := <-streamDone; err != nil {
		t.Fatalf("stream error: %v", err)
	}

	// A run with no prior wait (waitSeq == 0) steered via /run/steer must NOT set waitConversationActive or awaitingReply.
	plainRun, err := handler.runs.begin("plain-steer\x00dev", "turn-plain")
	if err != nil {
		t.Fatal(err)
	}
	plainRun.markWaitConversationFromSteer()
	if plainRun.waitControlHandler().IsConversationActive() {
		t.Fatal("steer on a run with no wait activity must not activate waitConversationActive")
	}
	plainRun.waitControlHandler().PublishMessages("c-plain", "proactive")
	plainRun.mu.Lock()
	gotReply := plainRun.latestWaitReply
	plainRun.mu.Unlock()
	if gotReply != nil {
		t.Fatalf("steer on a run with no wait activity must not set awaitingReply, got %+v", gotReply)
	}
	plainRun.finish("completed", nil)
}

// nextWaitControls reads the queue up to the next wait_controls frame.
func nextWaitControls(t *testing.T, queue *eventQueue) WaitControlsState {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		event, ok := queue.next(ctx)
		if !ok {
			t.Fatal("no wait_controls frame arrived")
		}
		if event.name != "wait_controls" {
			continue
		}
		_, data, _ := strings.Cut(string(event.frame), "data: ")
		return decodeWaitControlsPayload(t, []byte(strings.TrimSpace(data)))
	}
}

func activeCallIDs(state WaitControlsState) []string {
	ids := make([]string, 0, len(state.Active))
	for _, active := range state.Active {
		ids = append(ids, active.CallID)
	}
	return ids
}

// Waits of different tools (exec, subagent, profile_message, ...) can be active in one run at
// once; each is released by its own wait_id and the others stay active, with a snapshot
// showing exactly the waits still active.
func TestWaitControlsTwoSimultaneousWaitsReleaseIndependently(t *testing.T) {
	registry := newRunRegistry(time.Minute, 16*1024, 0)
	defer registry.close(time.Second)
	run, err := registry.begin("two-waits\x00dev", "turn-two")
	if err != nil {
		t.Fatal(err)
	}
	run.mu.Lock()
	run.supportsInteraction = true
	run.mu.Unlock()
	queue := run.subscribe()
	wc := run.waitControlHandler()

	now := time.Now()
	start := func(callID string) tools.WaitControlSession {
		s, ok := wc.StartWait(tools.WaitControlRegistration{CallID: callID, EffectiveWaitMs: 60_000, StartedAt: now, DeadlineAt: now.Add(time.Minute)})
		if !ok {
			t.Fatalf("StartWait(%s) refused", callID)
		}
		return s
	}
	first, second := start("call-exec"), start("call-subagent")
	if got := activeCallIDs(nextWaitControls(t, queue)); len(got) != 1 || got[0] != "call-exec" {
		t.Fatalf("after the first start: %v", got)
	}
	state := nextWaitControls(t, queue)
	if got := activeCallIDs(state); len(got) != 2 || got[0] != "call-exec" || got[1] != "call-subagent" {
		t.Fatalf("after the second start: %v", got)
	}
	firstID, secondID := state.Active[0].WaitID, state.Active[1].WaitID
	if firstID == secondID || !state.Active[0].CanStop || !state.Active[1].CanStop {
		t.Fatalf("active = %+v", state.Active)
	}

	// Releasing the second wait wakes only its own session.
	if result, err := run.releaseWait(secondID, "req-2", "stop the subagent"); err != nil || result.CallID != "call-subagent" {
		t.Fatalf("release second = %+v, %v", result, err)
	}
	select {
	case <-second.Release():
	default:
		t.Fatal("the released wait was not woken")
	}
	select {
	case <-first.Release():
		t.Fatal("releasing one wait woke the other")
	default:
	}
	if got := activeCallIDs(nextWaitControls(t, queue)); len(got) != 1 || got[0] != "call-exec" {
		t.Fatalf("after releasing the second: %v", got)
	}
	settled := second.Finish(true)
	if !settled.UserReleased || settled.Message != "stop the subagent" {
		t.Fatalf("second settlement = %+v", settled)
	}

	// The first is still releasable, with its own message.
	if _, err := run.releaseWait(firstID, "req-1", "stop the exec"); err != nil {
		t.Fatalf("release first: %v", err)
	}
	if got := activeCallIDs(nextWaitControls(t, queue)); len(got) != 0 {
		t.Fatalf("after releasing both: %v", got)
	}
	if settled := first.Finish(true); !settled.UserReleased || settled.Message != "stop the exec" {
		t.Fatalf("first settlement = %+v", settled)
	}
	// A released wait cannot be released again under another request.
	var statusErr *StatusError
	if _, err := run.releaseWait(secondID, "req-again", "late"); !errors.As(err, &statusErr) || statusErr.Code != http.StatusConflict {
		t.Fatalf("second release of a settled wait = %v, want 409", err)
	}
	run.finish("completed", nil)
}
