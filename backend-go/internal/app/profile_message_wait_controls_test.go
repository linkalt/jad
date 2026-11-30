package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// A local message hands the caller's wait_controls to the target run's request (T-014 D5), with
// the target's depth at 1 or more: from a user's run, from a delegated run, and from a sub-agent of
// the session's profile, whose tool is built from that profile's settings (D11).
func TestProfileMessageHandsTheCallersWaitControlsToTheTargetRun(t *testing.T) {
	f := newLayoutFixture(t)
	messenger := profileMessenger{resolver: f.service.resolver}
	for _, tc := range []struct {
		name      string
		caller    tools.CallerContext
		child     bool
		on        bool
		wantDepth int
	}{
		{name: "user run, off", on: false, wantDepth: 1},
		{name: "user run, on", on: true, wantDepth: 1},
		{name: "delegated run, on", caller: tools.CallerContext{ChainDepth: 1}, on: true, wantDepth: 2},
		{name: "sub-agent, on", caller: tools.CallerContext{Depth: 1}, child: true, on: true, wantDepth: 2},
		{name: "sub-agent, off", caller: tools.CallerContext{Depth: 1}, child: true, on: false, wantDepth: 2},
	} {
		ctx := context.Background()
		if tc.child {
			ctx = native.WithChildCall(ctx)
		}
		request := native.ProfileMessageRequest{
			OwnerKey:     profileMessageOwner,
			Target:       "review/reviewer",
			Message:      "hi",
			Caller:       tc.caller,
			WaitControls: tc.on,
		}
		plan, err := messenger.Prepare(callerContext(t, f, ctx), request)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := plan.(*profileMessagePlan).request(&profileMessageRun{}, false)
		if got.WaitControl != tc.on || got.Depth != tc.wantDepth {
			t.Errorf("%s: target run request WaitControl %v, Depth %d; want %v, %d", tc.name, got.WaitControl, got.Depth, tc.on, tc.wantDepth)
		}
	}
}

// A message the remote API brings has no local caller and no caller settings: its run never asks
// for wait controls, and its depth stays 0 (T-014 D4/D5).
func TestRemoteMessageRunNeverAsksForWaitControls(t *testing.T) {
	f := newLayoutFixture(t)
	registry := &recordingProfileRuns{err: httpapi.ErrSessionBusy}
	f.service.resolver.SetProfileRuns(registry)
	openToRemotes(t, f.service.resolver.currentRoots())
	backend := remoteBackend{resolver: f.service.resolver, runTimeout: time.Minute, runs: newRemoteRunIndex()}
	_, err := backend.SendMessage(context.Background(), remoteapi.MessageRequest{Session: "demo", Profile: "review/reviewer", Message: "hi", Caller: "remote:peer"})
	if !errors.Is(err, remoteapi.ErrBusy) {
		t.Fatalf("SendMessage err = %v, want the registry's busy answer", err)
	}
	if len(registry.got) != 1 {
		t.Fatalf("the registry got %d starts, want 1", len(registry.got))
	}
	if got := registry.got[0]; got.WaitControl || got.Depth != 0 {
		t.Fatalf("remote run request WaitControl %v, Depth %d; want false, 0", got.WaitControl, got.Depth)
	}
}

var execHandlePattern = regexp.MustCompile(`exec_[0-9a-f]{8}`)

type appSSEEvent struct {
	name string
	data string
}

func readAppSSEStream(t *testing.T, body io.ReadCloser) (<-chan appSSEEvent, <-chan error) {
	t.Helper()
	events := make(chan appSSEEvent, 64)
	errs := make(chan error, 1)
	go func() {
		defer body.Close()
		defer close(events)
		reader := bufio.NewReader(body)
		var cur appSSEEvent
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				if err != io.EOF {
					errs <- err
				} else {
					errs <- nil
				}
				return
			}
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			if line == "" {
				if cur.name != "" {
					events <- cur
					if cur.name == "done" {
						errs <- nil
						return
					}
					cur = appSSEEvent{}
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				cur.name = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				cur.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return events, errs
}

func setupDelegatedWaitFixture(t *testing.T, masterPMConfig, executorAsyncConfig string) (*layoutFixture, string) {
	t.Helper()
	f := newLayoutFixture(t)
	stopFile := filepath.Join(t.TempDir(), "stop-bg")
	t.Cleanup(func() { _ = os.WriteFile(stopFile, []byte("1"), 0o600) })

	f.overwrite(t, "tools/coding/master.json", fmt.Sprintf(`{"native":{"profile_message":%s,"async":{}},"mcp":{}}`, masterPMConfig))
	f.overwrite(t, "tools/coding/executor.json", fmt.Sprintf(`{"native":{"exec":{},"async":%s},"mcp":{}}`, executorAsyncConfig))
	f.overwrite(t, "profiles/dev/coder.json", `{"models":["openai/small","openai/large"],"model_default":"openai/small","toolset":"coding/master"}`)
	f.overwrite(t, "profiles/review/reviewer.json", `{"models":["openai/large"],"toolset":"coding/executor"}`)
	return f, stopFile
}

// TestProfileMessageDelegatedWaitControlsEndToEnd exercises the real user flow over HTTP/SSE
// with a scripted fake provider: Master (dev/coder) delegates via profile_message to Executor
// (review/reviewer), Executor starts a real background exec handle and calls async(wait), and
// the test attaches to Executor's own pane stream over HTTP/SSE.
func TestProfileMessageDelegatedWaitControlsEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}

	t.Run("enabled", func(t *testing.T) {
		f, stopFile := setupDelegatedWaitFixture(t, `{"wait_controls":true}`, `{}`)

		var (
			execStartedOnce sync.Once
			execStarted     = make(chan struct{})
			execRound2Body  = make(chan string, 1)
			execRound3Body  = make(chan string, 1)
			masterRound2    = make(chan string, 1)
			allowExecFinish = make(chan struct{})
		)
		var closeFinishOnce sync.Once
		t.Cleanup(func() { closeFinishOnce.Do(func() { close(allowExecFinish) }) })

		bgArgs, _ := json.Marshal(map[string]any{
			"code":    fmt.Sprintf("while [ ! -f %q ]; do sleep 0.05; done", stopFile),
			"wait_ms": 0,
		})
		bgCall, _ := json.Marshal(map[string]any{
			"type": "function_call", "call_id": "call-exec-bg", "name": "exec", "arguments": string(bgArgs),
		})
		waitArgs, _ := json.Marshal(map[string]any{
			"action": "wait", "wait_ms": 60000,
		})
		waitCall, _ := json.Marshal(map[string]any{
			"type": "function_call", "call_id": "call-exec-wait", "name": "async", "arguments": string(waitArgs),
		})
		pmArgs, _ := json.Marshal(map[string]any{
			"profile": "review/reviewer", "message": "start background work and wait",
		})
		pmCall, _ := json.Marshal(map[string]any{
			"type": "function_call", "call_id": "call-master-pm", "name": "profile_message", "arguments": string(pmArgs),
		})

		f.script = func(model, body string) string {
			switch model {
			case "model-small": // Master (dev/coder)
				if !strings.Contains(body, "function_call_output") {
					return string(pmCall)
				}
				select {
				case masterRound2 <- body:
				default:
				}
				return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"master finished"}]}`
			case "model-large": // Executor (review/reviewer)
				execStartedOnce.Do(func() { close(execStarted) })
				if !strings.Contains(body, "call-exec-bg") {
					return string(bgCall)
				}
				if !strings.Contains(body, "call-exec-wait") {
					select {
					case execRound2Body <- body:
					default:
					}
					return string(waitCall)
				}
				select {
				case execRound3Body <- body:
				default:
				}
				<-allowExecFinish
				return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"executor finished"}]}`
			}
			return ""
		}

		// Start Master's interactive run over HTTP.
		type masterResult struct {
			status int
			body   string
			err    error
		}
		masterDone := make(chan masterResult, 1)
		go func() {
			req, err := http.NewRequest(http.MethodPost, f.api.URL+"/api/sessions/local:demo/run?profile="+url.QueryEscape("dev/coder"),
				strings.NewReader(`{"input":"delegate to executor","supports_interaction":true}`))
			if err != nil {
				masterDone <- masterResult{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer "+integrationAPIToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				masterDone <- masterResult{err: err}
				return
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			masterDone <- masterResult{status: resp.StatusCode, body: string(raw), err: err}
		}()

		awaitSignal(t, execStarted, "Executor run to reach fake provider")

		// Attach to Executor's own profile pane over HTTP/SSE.
		attachReq, err := http.NewRequest(http.MethodGet, f.api.URL+"/api/sessions/local:demo/run/stream?profile="+url.QueryEscape("review/reviewer"), nil)
		if err != nil {
			t.Fatal(err)
		}
		attachReq.Header.Set("Authorization", "Bearer "+integrationAPIToken)
		attachResp, err := http.DefaultClient.Do(attachReq)
		if err != nil {
			t.Fatal(err)
		}
		if attachResp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(attachResp.Body)
			attachResp.Body.Close()
			t.Fatalf("attach Executor stream status %d: %s", attachResp.StatusCode, raw)
		}
		sseEvents, sseErrs := readAppSSEStream(t, attachResp.Body)

		var targetWait httpapi.WaitControlActive
		deadline := time.After(10 * time.Second)
	waitLoop:
		for {
			select {
			case ev, ok := <-sseEvents:
				if !ok {
					t.Fatal("Executor SSE stream closed before wait_controls with can_stop arrived")
				}
				if ev.name == "idle" {
					t.Fatal("Executor SSE stream returned idle instead of attaching to active delegated run")
				}
				if ev.name != "wait_controls" {
					continue
				}
				var state httpapi.WaitControlsState
				if err := json.Unmarshal([]byte(ev.data), &state); err != nil {
					t.Fatal(err)
				}
				for _, active := range state.Active {
					if active.CallID == "call-exec-wait" && active.CanStop {
						targetWait = active
						break waitLoop
					}
				}
			case <-deadline:
				t.Fatal("timed out waiting for can_stop wait_controls on Executor's SSE stream")
			}
		}
		if targetWait.WaitID == "" || targetWait.EffectiveWaitMs != 60000 {
			t.Fatalf("unexpected wait control active entry: %+v", targetWait)
		}

		// Extract background handle ID from Executor's round 2 request body.
		var bgHandleID string
		select {
		case body := <-execRound2Body:
			bgHandleID = execHandlePattern.FindString(body)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Executor round 2 body")
		}
		if bgHandleID == "" {
			t.Fatal("background exec handle id not found in Executor round 2 request")
		}

		// Release Executor's wait with a user message via the real HTTP release endpoint.
		releaseBody, _ := json.Marshal(map[string]string{
			"wait_id":    targetWait.WaitID,
			"request_id": "req-e2e-1",
			"message":    "keep bg running and report back",
		})
		relStatus, relResp := f.do(t, http.MethodPost, "/api/sessions/local:demo/run/wait/release?profile="+url.QueryEscape("review/reviewer"), string(releaseBody))
		if relStatus != http.StatusOK {
			t.Fatalf("wait release status %d: %s", relStatus, relResp)
		}
		if !strings.Contains(relResp, `"status":"released"`) || !strings.Contains(relResp, `"call_id":"call-exec-wait"`) {
			t.Fatalf("unexpected wait release response: %s", relResp)
		}

		// Executor proceeds to Round 3 with the released wait result containing the message.
		var round3 string
		select {
		case round3 = <-execRound3Body:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for Executor round 3 after wait release")
		}
		var req3 struct {
			Input []struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				Output string `json:"output"`
			} `json:"input"`
		}
		if err := json.Unmarshal([]byte(round3), &req3); err != nil {
			t.Fatalf("unmarshal Executor round 3: %v\n%s", err, round3)
		}
		var waitOutput string
		for _, item := range req3.Input {
			if item.Type == "function_call_output" && item.CallID == "call-exec-wait" {
				waitOutput = item.Output
			}
		}
		for _, want := range []string{`"user":"keep bg running and report back"`, `"pending":1`, bgHandleID} {
			if !strings.Contains(waitOutput, want) {
				t.Fatalf("Executor async wait output misses %q:\n%s", want, waitOutput)
			}
		}

		// Background handle, Executor run, and Master run must all still be running.
		execManager := f.service.resolver.sessionAsyncManager(boundRunnerOf(t, f, "review/reviewer").config)
		if execManager == nil {
			t.Fatal("expected async manager for Executor")
		}
		reference, err := f.service.resolver.CanonicalSessionReference("local:demo")
		if err != nil {
			t.Fatal(err)
		}
		execOwner := sessionKey(reference, "review/reviewer")
		bgEntry, err := execManager.Status(execOwner, bgHandleID)
		if err != nil || bgEntry.State != asyncmgr.StateRunning {
			t.Fatalf("background handle %s state = %+v, err = %v; want running", bgHandleID, bgEntry, err)
		}

		sessStatus, sessBody := f.do(t, http.MethodGet, "/api/sessions", "")
		if sessStatus != http.StatusOK {
			t.Fatalf("GET /api/sessions status %d: %s", sessStatus, sessBody)
		}
		var listed struct {
			Sessions []struct {
				ID            string `json:"id"`
				RunsByProfile map[string]struct {
					Status string `json:"status"`
					Source string `json:"source"`
					Caller string `json:"caller"`
				} `json:"runs_by_profile"`
			} `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(sessBody), &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Sessions) != 1 {
			t.Fatalf("sessions len = %d, want 1", len(listed.Sessions))
		}
		runs := listed.Sessions[0].RunsByProfile
		if runs["dev/coder"].Status != "running" {
			t.Fatalf("Master run state = %+v, want running", runs["dev/coder"])
		}
		if runs["review/reviewer"].Status != "running" || runs["review/reviewer"].Source != "profile_message" || runs["review/reviewer"].Caller != "dev/coder" {
			t.Fatalf("Executor run state = %+v, want running delegated from dev/coder", runs["review/reviewer"])
		}

		// Let Executor finish and assert both Executor's SSE stream and Master's run finish cleanly.
		closeFinishOnce.Do(func() { close(allowExecFinish) })

		select {
		case res := <-masterDone:
			if res.err != nil {
				t.Fatalf("Master POST /run error: %v", res.err)
			}
			if res.status != http.StatusOK || !strings.Contains(res.body, "event: completed") {
				t.Fatalf("Master POST /run status %d: %s", res.status, res.body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for Master run to complete")
		}

		select {
		case body := <-masterRound2:
			if !strings.Contains(body, "executor finished") {
				t.Fatalf("Master round 2 did not receive Executor answer: %s", body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Master round 2 body missing")
		}

		// Drain Executor SSE stream to done and ensure no active waits remain.
		var finalWaitState *httpapi.WaitControlsState
		drainDeadline := time.After(5 * time.Second)
	drainLoop:
		for {
			select {
			case ev, ok := <-sseEvents:
				if !ok {
					break drainLoop
				}
				if ev.name == "wait_controls" {
					var state httpapi.WaitControlsState
					if err := json.Unmarshal([]byte(ev.data), &state); err == nil {
						finalWaitState = &state
					}
				}
			case <-drainDeadline:
				t.Fatal("timed out waiting for Executor SSE stream to close")
			}
		}
		if err := <-sseErrs; err != nil {
			t.Fatalf("Executor SSE stream error: %v", err)
		}
		if finalWaitState != nil && len(finalWaitState.Active) != 0 {
			t.Fatalf("expected active waits cleared at end, got %+v", finalWaitState.Active)
		}
	})

	for _, tc := range []struct {
		name           string
		masterPMConfig string
		execAsyncCfg   string
	}{
		// min_wait_ms: 0 keeps the 300 ms wait_ms from being raised to the async floor, and
		// waiting_conversation.min_wait_ms: 100 with wait_ms: 300 satisfy waiting_conversation rules so only the
		// caller's wait_controls flag keeps controls off; if the gate ignores the flag,
		// wait_controls with can_stop=true would be emitted immediately.
		{name: "disabled_absent", masterPMConfig: `{}`, execAsyncCfg: `{"min_wait_ms":0,"waiting_conversation":{"enabled":true,"min_wait_ms":100}}`},
		{name: "disabled_false", masterPMConfig: `{"wait_controls":false}`, execAsyncCfg: `{"min_wait_ms":0,"waiting_conversation":{"enabled":true,"min_wait_ms":100}}`},
		// Target veto (D4): even with caller wait_controls on, the target's own
		// waiting_conversation.enabled=false prevents wait_controls from showing.
		{name: "target_veto_disabled", masterPMConfig: `{"wait_controls":true}`, execAsyncCfg: `{"min_wait_ms":0,"waiting_conversation":{"enabled":false,"min_wait_ms":100}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, stopFile := setupDelegatedWaitFixture(t, tc.masterPMConfig, tc.execAsyncCfg)

			var (
				execStartedOnce sync.Once
				execStarted     = make(chan struct{})
				sseAttachedOnce sync.Once
				sseAttached     = make(chan struct{})
				execRound3Body  = make(chan string, 1)
			)
			t.Cleanup(func() { sseAttachedOnce.Do(func() { close(sseAttached) }) })
			bgArgs, _ := json.Marshal(map[string]any{
				"code":    fmt.Sprintf("while [ ! -f %q ]; do sleep 0.05; done", stopFile),
				"wait_ms": 0,
			})
			bgCall, _ := json.Marshal(map[string]any{
				"type": "function_call", "call_id": "call-exec-bg", "name": "exec", "arguments": string(bgArgs),
			})
			waitArgs, _ := json.Marshal(map[string]any{
				"action": "wait", "wait_ms": 300,
			})
			waitCall, _ := json.Marshal(map[string]any{
				"type": "function_call", "call_id": "call-exec-wait", "name": "async", "arguments": string(waitArgs),
			})
			pmArgs, _ := json.Marshal(map[string]any{
				"profile": "review/reviewer", "message": "start background work and wait",
			})
			pmCall, _ := json.Marshal(map[string]any{
				"type": "function_call", "call_id": "call-master-pm", "name": "profile_message", "arguments": string(pmArgs),
			})

			f.script = func(model, body string) string {
				switch model {
				case "model-small":
					if !strings.Contains(body, "function_call_output") {
						return string(pmCall)
					}
					return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"master finished"}]}`
				case "model-large":
					execStartedOnce.Do(func() { close(execStarted) })
					if !strings.Contains(body, "call-exec-bg") {
						return string(bgCall)
					}
					if !strings.Contains(body, "call-exec-wait") {
						<-sseAttached
						return string(waitCall)
					}
					select {
					case execRound3Body <- body:
					default:
					}
					return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"executor finished"}]}`
				}
				return ""
			}

			type masterResult struct {
				status int
				body   string
				err    error
			}
			masterDone := make(chan masterResult, 1)
			go func() {
				req, err := http.NewRequest(http.MethodPost, f.api.URL+"/api/sessions/local:demo/run?profile="+url.QueryEscape("dev/coder"),
					strings.NewReader(`{"input":"delegate to executor","supports_interaction":true}`))
				if err != nil {
					masterDone <- masterResult{err: err}
					return
				}
				req.Header.Set("Authorization", "Bearer "+integrationAPIToken)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					masterDone <- masterResult{err: err}
					return
				}
				defer resp.Body.Close()
				raw, err := io.ReadAll(resp.Body)
				masterDone <- masterResult{status: resp.StatusCode, body: string(raw), err: err}
			}()

			awaitSignal(t, execStarted, "Executor run to reach fake provider")

			attachReq, err := http.NewRequest(http.MethodGet, f.api.URL+"/api/sessions/local:demo/run/stream?profile="+url.QueryEscape("review/reviewer"), nil)
			if err != nil {
				t.Fatal(err)
			}
			attachReq.Header.Set("Authorization", "Bearer "+integrationAPIToken)
			attachResp, err := http.DefaultClient.Do(attachReq)
			if err != nil {
				t.Fatal(err)
			}
			if attachResp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(attachResp.Body)
				attachResp.Body.Close()
				t.Fatalf("attach Executor stream status %d: %s", attachResp.StatusCode, raw)
			}
			sseEvents, sseErrs := readAppSSEStream(t, attachResp.Body)
			sseAttachedOnce.Do(func() { close(sseAttached) })

			deadline := time.After(10 * time.Second)
		streamLoop:
			for {
				select {
				case ev, ok := <-sseEvents:
					if !ok {
						break streamLoop
					}
					if ev.name == "idle" {
						t.Fatal("Executor SSE stream returned idle instead of attaching to active delegated run")
					}
					if ev.name == "wait_controls" {
						t.Fatalf("disabled wait_controls must not emit wait_controls SSE, got: %s", ev.data)
					}
				case <-deadline:
					t.Fatal("timed out waiting for disabled Executor SSE stream to finish")
				}
			}
			if err := <-sseErrs; err != nil {
				t.Fatalf("Executor SSE stream error: %v", err)
			}

			select {
			case round3 := <-execRound3Body:
				var req3 struct {
					Input []struct {
						Type   string `json:"type"`
						CallID string `json:"call_id"`
						Output string `json:"output"`
					} `json:"input"`
				}
				if err := json.Unmarshal([]byte(round3), &req3); err != nil {
					t.Fatalf("unmarshal Executor round 3: %v\n%s", err, round3)
				}
				var waitOutput string
				for _, item := range req3.Input {
					if item.Type == "function_call_output" && item.CallID == "call-exec-wait" {
						waitOutput = item.Output
					}
				}
				if !strings.Contains(waitOutput, `"pending":1`) {
					t.Fatalf("Executor async wait did not run against live bg handle:\n%s", waitOutput)
				}
				if strings.Contains(waitOutput, `"user":`) {
					t.Fatalf("disabled case must not report a user release: %s", waitOutput)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for Executor round 3")
			}

			select {
			case res := <-masterDone:
				if res.err != nil {
					t.Fatalf("Master POST /run error: %v", res.err)
				}
				if res.status != http.StatusOK || !strings.Contains(res.body, "event: completed") {
					t.Fatalf("Master POST /run status %d: %s", res.status, res.body)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for Master run to complete")
			}
		})
	}
}
