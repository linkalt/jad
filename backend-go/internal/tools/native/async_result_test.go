package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callAsyncCatalog(t *testing.T, tool tools.Tool, args map[string]any, execCtx tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "call_async",
		"name":      "async",
		"arguments": string(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	execCtx.CallID = "call_async"
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execCtx)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output, meta
}

type asyncAgentLatestDriver struct {
	kind       asyncmgr.Kind
	transcript string
}

func (d *asyncAgentLatestDriver) Kind() asyncmgr.Kind { return d.kind }
func (d *asyncAgentLatestDriver) Stop(id, reason string) {
}
func (d *asyncAgentLatestDriver) latest(id string, info latestInfo, prev any, cfg asyncmgr.Config, now time.Time) (string, any) {
	return activityLatest(d.transcript, info, prev, cfg, now, !info.inline)
}

func writeAsyncResultTestTranscript(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	line := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"working on step 1"}]}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAsyncResultWaitSignalsPendingMoreDroppedAndLatest(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.WaitMaxSignals = 3
	cfg.KeepFinished = 4
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	transcriptPath := writeAsyncResultTestTranscript(t)
	agentDrv := &asyncAgentLatestDriver{kind: "subagent", transcript: transcriptPath}
	fakeDrv := &asyncFakeDriver{host: host, latestText: "live fake output"}
	if err := host.Manager().AddDriver(agentDrv); err != nil {
		t.Fatal(err)
	}
	if err := host.Manager().AddDriver(fakeDrv); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}

	// Register 3 terminal signals (1 done ok, 1 done nonzero, 1 failed) + 1 dropped + 1 live agent handle.
	for _, reg := range []asyncmgr.Registration{
		{ID: "sig_ok", Owner: "s1", Kind: "fake", Label: "ok job"},
		{ID: "sig_nz", Owner: "s1", Kind: "fake", Label: "nz job"},
		{ID: "sig_fail", Owner: "s1", Kind: "fake", Label: "fail job"},
		{ID: "sig_extra", Owner: "s1", Kind: "fake", Label: "extra job"},
		{ID: "sub_live", Owner: "s1", Kind: "subagent", Label: "live agent"},
	} {
		if err := host.Manager().Register(reg); err != nil {
			t.Fatal(err)
		}
	}
	// The result file exists: a missing one would add a ref_error line.
	okRef := filepath.Join(t.TempDir(), "ok.txt")
	if err := os.WriteFile(okRef, []byte("all good"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = host.Manager().Complete("sig_ok", asyncmgr.Result{
		State: asyncmgr.StateDone, OK: true, Summary: "all good",
		Ref: okRef, RefTranscript: "/host/secret/ok_messages.jsonl",
		Bytes: 123,
	})
	_, _ = host.Manager().Complete("sig_nz", asyncmgr.Result{
		State: asyncmgr.StateDone, OK: false, Code: "2", Reason: "exit 2",
		Summary: "bad exit", Cut: true,
	})
	_, _ = host.Manager().Complete("sig_fail", asyncmgr.Result{
		State: asyncmgr.StateFailed, Reason: "boom",
		ResumedFrom: "rr_prev", ConfigNote: "model changed", Summary: "crashed",
	})
	_, _ = host.Manager().Complete("sig_extra", asyncmgr.Result{
		State: asyncmgr.StateDone, OK: true, Summary: "more",
	})

	out, meta := callAsyncCatalog(t, tool, map[string]any{
		"action":  "wait",
		"wait_ms": 0,
	}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("meta = %+v", meta)
	}

	head, body := parseV2HeadAndBody(t, out)
	if head["pending"] != float64(1) || head["more"] != true {
		t.Fatalf("v2 head = %v", head)
	}
	for _, forbidden := range []string{"action", "signals", "conversation", "dropped_unread"} {
		if _, ok := head[forbidden]; ok {
			t.Fatalf("v2 head leaked %q: %v", forbidden, head)
		}
	}
	for _, want := range []string{
		"== sig_ok done\nall good",
		"== sig_nz done (2): exit 2 [cut]\nbad exit",
		"== sig_fail failed: boom\nresumed_from: rr_prev\nconfig_note: model changed\ncrashed",
		"== sub_live latest\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("v2 body missing %q:\n%s", want, body)
		}
	}
	for _, forbidden := range []string{
		okRef,
		"/host/secret/ok_messages.jsonl",
		transcriptPath,
		"transcript: ",
	} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("v2 output leaked host path %q:\n%s", forbidden, out)
		}
	}
}

type fakeWaitControl struct {
	settlement tools.WaitControlSettlement
}

func (f *fakeWaitControl) PublishMessages(callID, messages string) {}
func (f *fakeWaitControl) IsConversationActive() bool              { return false }
func (f *fakeWaitControl) StartWait(reg tools.WaitControlRegistration) (tools.WaitControlSession, bool) {
	return &fakeWaitSession{settlement: f.settlement}, true
}

type fakeWaitSession struct {
	settlement tools.WaitControlSettlement
}

func (s *fakeWaitSession) Release() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}
func (s *fakeWaitSession) Finish(released bool) tools.WaitControlSettlement {
	return s.settlement
}

func TestAsyncResultWaitUserReleaseAndTimeout(t *testing.T) {
	cases := []struct {
		name       string
		settlement tools.WaitControlSettlement
		waitMs     int
		wantUser   *string
	}{
		{
			name:       "non_empty_user_release",
			settlement: tools.WaitControlSettlement{UserReleased: true, Message: "how long?", ElapsedMs: 100, RemainingMs: 9900},
			waitMs:     10000,
			wantUser:   strPtr("how long?"),
		},
		{
			name:       "empty_user_release",
			settlement: tools.WaitControlSettlement{UserReleased: true, Message: "", ElapsedMs: 100, RemainingMs: 9900},
			waitMs:     10000,
			wantUser:   strPtr(""),
		},
		{
			name:     "plain_timeout",
			waitMs:   10,
			wantUser: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := asyncmgr.DefaultConfig()
			cfg.WaitingConversation.Enabled = true
			cfg.WaitingConversation.MinWaitMs = 1000
			host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			if err := host.Manager().AddDriver(&asyncFakeDriver{host: host}); err != nil {
				t.Fatal(err)
			}
			if err := host.Manager().Register(asyncmgr.Registration{ID: "j1", Owner: "s1", Kind: "fake"}); err != nil {
				t.Fatal(err)
			}
			tool, err := NewAsyncTool(host)
			if err != nil {
				t.Fatal(err)
			}
			execCtx := tools.ExecutionContext{SessionKey: "s1"}
			if tc.wantUser != nil {
				execCtx.WaitControl = &fakeWaitControl{settlement: tc.settlement}
			}
			out, meta := callAsyncCatalog(t, tool, map[string]any{
				"action":  "wait",
				"wait_ms": tc.waitMs,
			}, execCtx)
			if meta == nil || !meta.OK {
				t.Fatalf("meta = %+v", meta)
			}
			// The UI-only metadata is the same under both formats: the summary, and the
			// release record when the user released the wait.
			if meta.Summary == "" {
				t.Fatalf("meta summary is empty: %+v", meta)
			}
			if tc.wantUser != nil {
				conv := meta.Conversation
				if conv == nil || conv.Reason != "user_released_wait" || conv.Message != *tc.wantUser ||
					conv.ElapsedMS == nil || *conv.ElapsedMS != 100 || conv.RemainingMS == nil || *conv.RemainingMS != 9900 {
					t.Fatalf("meta conversation = %+v", conv)
				}
			} else if meta.Conversation != nil {
				t.Fatalf("timeout meta conversation = %+v, want nil", meta.Conversation)
			}

			headLine, body, _ := strings.Cut(out, "\n")
			var head map[string]any
			if err := json.Unmarshal([]byte(headLine), &head); err != nil {
				t.Fatalf("invalid v2 head %q: %v", headLine, err)
			}
			if head["pending"] != float64(1) {
				t.Fatalf("v2 pending = %v, want 1", head["pending"])
			}
			if _, hasConv := head["conversation"]; hasConv {
				t.Fatalf("v2 head must not have conversation: %v", head)
			}
			if tc.wantUser != nil {
				got, ok := head["user"]
				if !ok || got != *tc.wantUser {
					t.Fatalf("v2 head[user] = (%v, %v), want %q (raw head: %s)", got, ok, *tc.wantUser, headLine)
				}
			} else {
				if _, ok := head["user"]; ok {
					t.Fatalf("v2 timeout must not emit user key: %s", headLine)
				}
			}
			if strings.Contains(body, "User stopped this async wait") {
				t.Fatalf("v2 leaked H6 userReleasedWaitSummary prose: %s", body)
			}
		})
	}
}

func strPtr(s string) *string { return &s }

func TestAsyncResultListPaginationAndLatest(t *testing.T) {
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	transcriptPath := writeAsyncResultTestTranscript(t)
	agentDrv := &asyncAgentLatestDriver{kind: "subagent", transcript: transcriptPath}
	if err := host.Manager().AddDriver(agentDrv); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"sub_1", "sub_2"} {
		if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "subagent", Label: "label " + id}); err != nil {
			t.Fatal(err)
		}
	}

	out, meta := callAsyncCatalog(t, tool, map[string]any{
		"action": "list",
		"state":  "active",
		"kind":   "subagent",
		"limit":  1,
	}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK {
		t.Fatalf("meta = %+v", meta)
	}
	head, body := parseV2HeadAndBody(t, out)
	next, ok := head["next"].(map[string]any)
	if !ok || next["action"] != "list" || next["state"] != "active" || next["kind"] != "subagent" || next["limit"] != float64(1) || next["cursor"] == "" {
		t.Fatalf("v2 list next = %#v", head["next"])
	}
	if !strings.Contains(body, "running subagent: label ") || !strings.Contains(body, " latest\n") {
		t.Fatalf("v2 list body unexpected:\n%s", body)
	}
	if strings.Contains(out, transcriptPath) {
		t.Fatalf("v2 list leaked host transcript path:\n%s", out)
	}
}

func TestAsyncResultStatusAndStop(t *testing.T) {
	tool, host, drv := newAsyncToolFixture(t)
	drv.latestText = "still working"
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j_live", Owner: "s1", Kind: "fake", Label: "lbl"}); err != nil {
		t.Fatal(err)
	}
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j_done", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	_, _ = host.Manager().Complete("j_done", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "finished"})

	// status live
	out, meta := callAsyncCatalog(t, tool, map[string]any{"action": "status", "id": "j_live"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK || meta.State != "running" || meta.Ref != "j_live" || meta.Summary != "fake j_live is running" {
		t.Fatalf("status live meta = %+v", meta)
	}
	head, body := parseV2HeadAndBody(t, out)
	if len(head) != 0 {
		t.Fatalf("v2 status head = %v, want {}", head)
	}
	if !strings.Contains(body, "== j_live running\n\n== j_live latest\nstill working") {
		t.Fatalf("v2 status live body:\n%s", body)
	}

	// status terminal
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "id": "j_done"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK || meta.State != "done" {
		t.Fatalf("status done meta = %+v", meta)
	}
	head, body = parseV2HeadAndBody(t, out)
	if len(head) != 0 || body != "== j_done done\nfinished" {
		t.Fatalf("v2 status done = (%v, %q)", head, body)
	}

	// stop
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "id": "j_live"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK || meta.State != "stopped" || meta.Ref != "j_live" || meta.Summary != "fake j_live is stopped" {
		t.Fatalf("stop meta = %+v", meta)
	}
	if out != "{\"state\":\"stopped\"}\n" {
		t.Fatalf("v2 stop output = %q, want {\"state\":\"stopped\"}\n", out)
	}
}

func TestAsyncResultErrors(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j_lost", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	_, _ = host.Manager().Complete("j_lost", asyncmgr.Result{State: asyncmgr.StateLost})

	// invalid_action (bypass schema enum by passing an unvalidated normalized map? No, catalog validates schema enum;
	// test invalid_action via ExecuteResult directly, and other errors via catalog).
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "bogus"}, tools.ExecutionContext{CallID: "c", SessionKey: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	head, _ := parseV2HeadAndBody(t, rendered)
	if head["error"] != "invalid_action" || head["fix"] == nil {
		t.Fatalf("v2 invalid_action head = %v", head)
	}

	// invalid_field
	out, meta := callAsyncCatalog(t, tool, map[string]any{"action": "list", "wait_ms": 10}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "invalid_field" {
		t.Fatalf("invalid_field meta = %+v", meta)
	}
	head, _ = parseV2HeadAndBody(t, out)
	if head["error"] != "invalid_field" || head["field"] != "wait_ms" || head["msg"] != "list does not accept wait_ms" {
		t.Fatalf("v2 invalid_field head = %v", head)
	}

	// invalid_messages
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "wait", "messages": strings.Repeat("x", asyncMaxMessagesBytes+1)}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "invalid_messages" {
		t.Fatalf("invalid_messages meta = %+v", meta)
	}
	head, _ = parseV2HeadAndBody(t, out)
	if head["error"] != "invalid_messages" || head["msg"] == nil {
		t.Fatalf("v2 invalid_messages head = %v", head)
	}

	// invalid_list (bad cursor)
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "list", "cursor": "not-valid-cursor"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "invalid_list" {
		t.Fatalf("invalid_list meta = %+v", meta)
	}

	// invalid_target
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "invalid_target" {
		t.Fatalf("invalid_target meta = %+v", meta)
	}

	// unknown_handle
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "id": "nope"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "unknown_handle" {
		t.Fatalf("unknown_handle meta = %+v", meta)
	}
	head, _ = parseV2HeadAndBody(t, out)
	if _, hasDetail := head["detail"]; hasDetail {
		t.Fatalf("v2 unknown_handle leaked detail: %v", head)
	}

	// handle_lost
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "id": "j_lost"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "handle_lost" {
		t.Fatalf("handle_lost meta = %+v", meta)
	}
	head, _ = parseV2HeadAndBody(t, out)
	if _, hasID := head["id"]; hasID {
		t.Fatalf("v2 handle_lost echoed id: %v", head)
	}

	// handle_foreign
	foreignDir := filepath.Join(t.TempDir(), ".async")
	theirs, err := asyncmgr.Open(asyncmgr.Options{Dir: foreignDir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 100, Start: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(theirs.Close)
	if err := theirs.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	if err := theirs.Register(asyncmgr.Registration{ID: "j_foreign", Owner: "s1", Kind: "fake", Label: "foreign"}); err != nil {
		t.Fatal(err)
	}
	mine, err := asyncmgr.Open(asyncmgr.Options{
		Dir: foreignDir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 200, Start: 2},
		ServerAlive: func(id asyncmgr.ServerID) bool { return id.PID == 100 }, StopWait: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mine.Close)
	if err := mine.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	foreignTool, err := NewAsyncTool(&AsyncHost{manager: mine, dir: foreignDir})
	if err != nil {
		t.Fatal(err)
	}
	out, meta = callAsyncCatalog(t, foreignTool, map[string]any{"action": "stop", "id": "j_foreign"}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || meta.OK || meta.Code != "handle_foreign" {
		t.Fatalf("handle_foreign meta = %+v", meta)
	}
	head, _ = parseV2HeadAndBody(t, out)
	if _, hasID := head["id"]; hasID {
		t.Fatalf("v2 handle_foreign echoed id: %v", head)
	}
}

func TestAsyncResultN2FailedShellStartCompactV2Summary(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	asyncTool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}

	// Trigger a failed start asynchronously with a non-executable interpreter file while wait_ms=0 forces async.
	badBin := filepath.Join(t.TempDir(), "not-exec")
	if err := os.WriteFile(badBin, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	badSettings := sessionfs.NativeExecSettings{
		CodeMaxBytes: 1024,
		ArgMaxBytes:  1024,
		DefaultLang:  "bash",
		LangNames:    []string{"bash"},
		Langs: map[string]sessionfs.NativeExecLang{
			"bash": {
				Argv: []string{badBin, "-c", "{code}"},
				Mode: sessionfs.NativeExecModeArg,
			},
		},
	}
	execTool, err := NewExecTool(badSettings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	execCtx := tools.ExecutionContext{
		CallID:        "c_exec",
		WorkspaceRoot: ws,
		SessionKey:    "s1",
		ProcessAsync:  true,
	}
	startRes, err := execTool.ExecuteResult(context.Background(), map[string]any{
		"lang":    "bash",
		"code":    "echo hi",
		"wait_ms": json.Number("0"),
	}, execCtx)
	if err != nil {
		t.Fatal(err)
	}
	if startRes.Error != "" {
		t.Fatalf("expected async start, got sync error %q (%s)", startRes.Error, startRes.Msg)
	}

	out, meta := callAsyncCatalog(t, asyncTool, map[string]any{
		"action":  "wait",
		"wait_ms": 5000,
	}, tools.ExecutionContext{SessionKey: "s1"})
	if meta == nil || !meta.OK {
		t.Fatalf("meta = %+v", meta)
	}
	_, body := parseV2HeadAndBody(t, out)
	if strings.Contains(body, "--- INFORMATION ---") {
		t.Fatalf("N2 regression: v2 failed-start summary still contains v1 envelope:\n%s", body)
	}
	if !strings.Contains(body, `"error":`) {
		t.Fatalf("v2 N2 failed-start summary missing v2 error JSON (out=%q):\n%s", out, body)
	}
}

func TestAsyncResultStopMany(t *testing.T) {
	tool, host, driver := newAsyncToolFixture(t)
	exec := tools.ExecutionContext{SessionKey: "s1"}
	register := func(id string) {
		t.Helper()
		if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"j_a", "j_b", "j_c", "j_d", "j_e"} {
		register(id)
	}
	register("j_lost")
	_, _ = host.Manager().Complete("j_lost", asyncmgr.Result{State: asyncmgr.StateLost})

	// all ok: one line per handle in call order, count in the head, UI summary only in meta.
	out, meta := callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"j_b", "j_a"}}, exec)
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.Summary != "stop: 2 handles" || meta.State != "" || meta.Ref != "" {
		t.Fatalf("stop many meta = %+v", meta)
	}
	head, body := parseV2HeadAndBody(t, out)
	if head["ok"] != float64(2) || head["failed"] != nil || head["error"] != nil || body != "j_b stopped\nj_a stopped" {
		t.Fatalf("stop many output = %q", out)
	}

	// idempotent re-stop of ended handles; duplicate ids are one handle; driver stopped each once.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"j_a", " j_c ", "j_a", "j_b"}}, exec)
	if meta == nil || !meta.OK || meta.Summary != "stop: 3 handles" {
		t.Fatalf("stop many again meta = %+v", meta)
	}
	if _, body = parseV2HeadAndBody(t, out); body != "j_a stopped\nj_c stopped\nj_b stopped" {
		t.Fatalf("stop many again body = %q", body)
	}
	if len(driver.stop) != 3 {
		t.Fatalf("driver stops = %v, want one per handle", driver.stop)
	}

	// duplicates of one id are a single stop, in the single-handle output.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"j_d", "j_d"}}, exec)
	if meta == nil || !meta.OK || meta.State != "stopped" || meta.Ref != "j_d" || out != "{\"state\":\"stopped\"}\n" {
		t.Fatalf("one id twice = %q %+v", out, meta)
	}

	// partial failure stays ok; each failure names its code, in call order.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"nope", "j_e", "j_lost"}}, exec)
	if meta == nil || !meta.OK || meta.Code != "" || meta.Summary != "stop: 1 ok, 2 failed" {
		t.Fatalf("partial meta = %+v", meta)
	}
	head, body = parseV2HeadAndBody(t, out)
	wantBody := "nope error (unknown_handle): No handle of yours has that id\n" +
		"j_e stopped\n" +
		"j_lost error (handle_lost): The work belongs to a previous backend instance and cannot be safely signaled"
	if head["ok"] != float64(1) || head["failed"] != float64(2) || head["error"] != nil || body != wantBody {
		t.Fatalf("partial output = %q", out)
	}
	// the lost handle was refused before the manager, so its unread signal is still there.
	if waited := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": 0, "ids": []any{"j_lost"}}); !strings.Contains(waited, "j_lost") {
		t.Fatalf("wait after stop = %s, want the lost handle still delivered", waited)
	}

	// all failed: tool error, status of the first failure, every failure in the body.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"nope", "j_lost", "nada"}}, exec)
	if meta == nil || meta.OK || meta.Code != "all_items_failed" || meta.Status != tools.StatusNotFound {
		t.Fatalf("all failed meta = %+v", meta)
	}
	head, body = parseV2HeadAndBody(t, out)
	if head["error"] != "all_items_failed" || head["failed"] != float64(3) || head["ok"] != nil || head["msg"] != "none of the 3 handles could be stopped" {
		t.Fatalf("all failed head = %v", head)
	}
	if !strings.HasPrefix(body, "nope error (unknown_handle): ") || !strings.Contains(body, "\nj_lost error (handle_lost): ") || !strings.HasSuffix(body, "\nnada error (unknown_handle): No handle of yours has that id") {
		t.Fatalf("all failed body = %q", body)
	}

	// another owner's handle is unknown, not stopped.
	if _, err := host.Manager().Status("s2", "j_a"); err == nil {
		t.Fatal("s2 must not see s1 handles")
	}
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"j_a", "j_b"}}, tools.ExecutionContext{SessionKey: "s2"})
	if meta == nil || meta.OK || meta.Code != "all_items_failed" || !strings.Contains(out, "j_a error (unknown_handle)") {
		t.Fatalf("other owner = %q %+v", out, meta)
	}

	// invalid targets.
	for name, ids := range map[string]any{"empty": []any{}, "blank": []any{"j_a", " "}, "empty text": []any{"", "j_a"}} {
		out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": ids}, exec)
		if meta == nil || meta.OK || meta.Code != "invalid_target" || meta.Status != tools.StatusInvalidInput {
			t.Fatalf("%s: meta = %+v (%s)", name, meta, out)
		}
		if head, _ = parseV2HeadAndBody(t, out); head["msg"] != "stop requires one or more non-empty handle ids in ids" {
			t.Fatalf("%s: head = %v", name, head)
		}
	}
}

func TestAsyncResultStopManyForeignHandle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".async")
	theirs, err := asyncmgr.Open(asyncmgr.Options{Dir: dir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 100, Start: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(theirs.Close)
	if err := theirs.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	if err := theirs.Register(asyncmgr.Registration{ID: "j_foreign", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	mine, err := asyncmgr.Open(asyncmgr.Options{
		Dir: dir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 200, Start: 2},
		ServerAlive: func(id asyncmgr.ServerID) bool { return id.PID == 100 }, StopWait: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mine.Close)
	if err := mine.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	if err := mine.Register(asyncmgr.Registration{ID: "j_done", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mine.Complete("j_done", asyncmgr.Result{State: asyncmgr.StateDone}); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(&AsyncHost{manager: mine, dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	out, meta := callAsyncCatalog(t, tool, map[string]any{"action": "stop", "ids": []any{"j_foreign", "j_done"}}, tools.ExecutionContext{SessionKey: "s1"})
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("stop took %v; want the foreign handle refused at once", took)
	}
	_, body := parseV2HeadAndBody(t, out)
	if meta == nil || !meta.OK || meta.Summary != "stop: 1 ok, 1 failed" || !strings.HasPrefix(body, "j_foreign error (handle_foreign): ") || !strings.HasSuffix(body, "\nj_done done") {
		t.Fatalf("stop with a foreign handle = %q %+v", out, meta)
	}
}

func TestAsyncResultStatusMany(t *testing.T) {
	tool, host, driver := newAsyncToolFixture(t)
	driver.latestText = "still working"
	exec := tools.ExecutionContext{SessionKey: "s1"}
	for _, id := range []string{"j_live", "j_live2", "j_done", "j_lost", "j_one"} {
		if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = host.Manager().Complete("j_done", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "finished"})
	_, _ = host.Manager().Complete("j_lost", asyncmgr.Result{State: asyncmgr.StateLost})

	// all ok: one entry section per handle in call order, then the latest blocks of the live ones;
	// count in the head, UI summary only in meta; duplicates are one handle.
	out, meta := callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": []any{"j_live", "j_done", " j_lost ", "j_live", "j_live2"}}, exec)
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.Summary != "status: 4 handles" || meta.State != "" || meta.Ref != "" {
		t.Fatalf("status many meta = %+v", meta)
	}
	head, body := parseV2HeadAndBody(t, out)
	if head["ok"] != float64(4) || head["failed"] != nil || head["error"] != nil {
		t.Fatalf("status many head = %v", head)
	}
	wantBody := "== j_live running\n\n== j_done done\nfinished\n\n== j_lost lost\n\n== j_live2 running\n\n" +
		"== j_live latest\nstill working\n\n== j_live2 latest\nstill working"
	if body != wantBody {
		t.Fatalf("status many body = %q, want %q", body, wantBody)
	}
	// status consumed no signal: the terminal and lost handles are still delivered by wait.
	waited := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": 0, "ids": []any{"j_done", "j_lost"}})
	if !strings.Contains(waited, "j_done") || !strings.Contains(waited, "j_lost") {
		t.Fatalf("wait after status = %s, want both still delivered", waited)
	}

	// duplicates of one id are a single status, in the single-handle output.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": []any{"j_one", "j_one"}}, exec)
	if meta == nil || !meta.OK || meta.State != "running" || meta.Ref != "j_one" || meta.Summary != "fake j_one is running" {
		t.Fatalf("one id twice meta = %+v", meta)
	}
	if head, body = parseV2HeadAndBody(t, out); len(head) != 0 || !strings.HasPrefix(body, "== j_one running\n\n== j_one latest\n") {
		t.Fatalf("one id twice = (%v, %q)", head, body)
	}

	// partial failure stays ok; the failure is its own section, in call order.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": []any{"nope", "j_done", "j_live"}}, exec)
	if meta == nil || !meta.OK || meta.Code != "" || meta.Summary != "status: 2 ok, 1 failed" {
		t.Fatalf("partial meta = %+v", meta)
	}
	head, body = parseV2HeadAndBody(t, out)
	wantBody = "== nope error (unknown_handle): No handle of yours has that id\n\n== j_done done\nfinished\n\n== j_live running\n\n== j_live latest\nstill working"
	if head["ok"] != float64(2) || head["failed"] != float64(1) || head["error"] != nil || body != wantBody {
		t.Fatalf("partial output = %q", out)
	}

	// all failed: tool error, status of the first failure, every failure in the body.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": []any{"nope", "nada"}}, exec)
	if meta == nil || meta.OK || meta.Code != "all_items_failed" || meta.Status != tools.StatusNotFound {
		t.Fatalf("all failed meta = %+v", meta)
	}
	head, body = parseV2HeadAndBody(t, out)
	if head["error"] != "all_items_failed" || head["failed"] != float64(2) || head["ok"] != nil || head["msg"] != "none of the 2 handles could be inspected" {
		t.Fatalf("all failed head = %v", head)
	}
	if body != "== nope error (unknown_handle): No handle of yours has that id\n\n== nada error (unknown_handle): No handle of yours has that id" {
		t.Fatalf("all failed body = %q", body)
	}

	// another owner's handles are unknown.
	out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": []any{"j_live", "j_done"}}, tools.ExecutionContext{SessionKey: "s2"})
	if meta == nil || meta.OK || meta.Code != "all_items_failed" || !strings.Contains(out, "== j_live error (unknown_handle)") {
		t.Fatalf("other owner = %q %+v", out, meta)
	}

	// invalid targets.
	for name, ids := range map[string]any{"empty": []any{}, "blank": []any{"j_live", " "}, "empty text": []any{"", "j_live"}} {
		out, meta = callAsyncCatalog(t, tool, map[string]any{"action": "status", "ids": ids}, exec)
		if meta == nil || meta.OK || meta.Code != "invalid_target" || meta.Status != tools.StatusInvalidInput {
			t.Fatalf("%s: meta = %+v (%s)", name, meta, out)
		}
		if head, _ = parseV2HeadAndBody(t, out); head["msg"] != "status requires one or more non-empty handle ids in ids" {
			t.Fatalf("%s: head = %v", name, head)
		}
	}
}
