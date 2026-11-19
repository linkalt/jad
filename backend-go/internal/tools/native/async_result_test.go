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

func callAsyncCatalog(t *testing.T, tool tools.Tool, format tools.ResultFormat, args map[string]any, execCtx tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(format)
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
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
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
			_, _ = host.Manager().Complete("sig_ok", asyncmgr.Result{
				State: asyncmgr.StateDone, OK: true, Summary: "all good",
				Ref: "/host/secret/ok.txt", RefTranscript: "/host/secret/ok_messages.jsonl",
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

			out, meta := callAsyncCatalog(t, tool, format, map[string]any{
				"action":  "wait",
				"wait_ms": 0,
			}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
				t.Fatalf("meta = %+v", meta)
			}

			if format == tools.ResultFormatV1 {
				for _, want := range []string{
					"action: wait",
					"signals:",
					`"ref":"/host/secret/ok.txt"`,
					`"ref_transcript":"/host/secret/ok_messages.jsonl"`,
					"more: true",
					"pending: 1",
					"transcript: " + transcriptPath,
				} {
					if !strings.Contains(out, want) {
						t.Fatalf("v1 output missing %q:\n%s", want, out)
					}
				}
				return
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
				"/host/secret/ok.txt",
				"/host/secret/ok_messages.jsonl",
				transcriptPath,
				"transcript: ",
			} {
				if strings.Contains(out, forbidden) {
					t.Fatalf("v2 output leaked host path %q:\n%s", forbidden, out)
				}
			}
		})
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
		for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
			t.Run(tc.name+"/"+string(format), func(t *testing.T) {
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
				out, meta := callAsyncCatalog(t, tool, format, map[string]any{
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

				if format == tools.ResultFormatV1 {
					if tc.wantUser != nil {
						if !strings.Contains(out, `"reason":"user_released_wait"`) {
							t.Fatalf("v1 missing conversation: %s", out)
						}
					} else if strings.Contains(out, "user_released_wait") {
						t.Fatalf("v1 timeout unexpectedly had user_released_wait: %s", out)
					}
					return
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
}

func strPtr(s string) *string { return &s }

func TestAsyncResultListPaginationAndLatest(t *testing.T) {
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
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

			out, meta := callAsyncCatalog(t, tool, format, map[string]any{
				"action": "list",
				"state":  "active",
				"kind":   "subagent",
				"limit":  1,
			}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || !meta.OK {
				t.Fatalf("meta = %+v", meta)
			}
			if format == tools.ResultFormatV1 {
				for _, want := range []string{"action: list", "counts:", "items:", "next:", "transcript: " + transcriptPath} {
					if !strings.Contains(out, want) {
						t.Fatalf("v1 list missing %q:\n%s", want, out)
					}
				}
				return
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
		})
	}
}

func TestAsyncResultStatusAndStop(t *testing.T) {
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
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
			out, meta := callAsyncCatalog(t, tool, format, map[string]any{"action": "status", "id": "j_live"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || !meta.OK || meta.State != "running" || meta.Ref != "j_live" || meta.Summary != "fake j_live is running" {
				t.Fatalf("status live meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, body := parseV2HeadAndBody(t, out)
				if len(head) != 0 {
					t.Fatalf("v2 status head = %v, want {}", head)
				}
				if !strings.Contains(body, "== j_live running\n\n== j_live latest\nstill working") {
					t.Fatalf("v2 status live body:\n%s", body)
				}
			}

			// status terminal
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "status", "id": "j_done"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || !meta.OK || meta.State != "done" {
				t.Fatalf("status done meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, body := parseV2HeadAndBody(t, out)
				if len(head) != 0 || body != "== j_done done\nfinished" {
					t.Fatalf("v2 status done = (%v, %q)", head, body)
				}
			}

			// stop
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "stop", "id": "j_live"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || !meta.OK || meta.State != "stopped" || meta.Ref != "j_live" || meta.Summary != "fake j_live is stopped" {
				t.Fatalf("stop meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				if out != "{\"state\":\"stopped\"}\n" {
					t.Fatalf("v2 stop output = %q, want {\"state\":\"stopped\"}\n", out)
				}
			} else if !strings.Contains(out, "action: stop") {
				t.Fatalf("v1 stop missing action: stop:\n%s", out)
			}
		})
	}
}

func TestAsyncResultErrors(t *testing.T) {
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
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
			rendered, err := tools.Render(format, "c", res)
			if err != nil {
				t.Fatal(err)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, rendered)
				if head["error"] != "invalid_action" || head["fix"] == nil {
					t.Fatalf("v2 invalid_action head = %v", head)
				}
			} else if !strings.Contains(rendered, "error_code: invalid_action") {
				t.Fatalf("v1 invalid_action:\n%s", rendered)
			}

			// invalid_field
			out, meta := callAsyncCatalog(t, tool, format, map[string]any{"action": "list", "wait_ms": 10}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "invalid_field" {
				t.Fatalf("invalid_field meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != "invalid_field" || head["field"] != "wait_ms" || head["msg"] != "list does not accept wait_ms" {
					t.Fatalf("v2 invalid_field head = %v", head)
				}
			}

			// invalid_messages
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "wait", "messages": strings.Repeat("x", asyncMaxMessagesBytes+1)}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "invalid_messages" {
				t.Fatalf("invalid_messages meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != "invalid_messages" || head["msg"] == nil {
					t.Fatalf("v2 invalid_messages head = %v", head)
				}
			}

			// invalid_list (bad cursor)
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "list", "cursor": "not-valid-cursor"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "invalid_list" {
				t.Fatalf("invalid_list meta = %+v", meta)
			}

			// invalid_target
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "status"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "invalid_target" {
				t.Fatalf("invalid_target meta = %+v", meta)
			}

			// unknown_handle
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "status", "id": "nope"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "unknown_handle" {
				t.Fatalf("unknown_handle meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if _, hasDetail := head["detail"]; hasDetail {
					t.Fatalf("v2 unknown_handle leaked detail: %v", head)
				}
			} else if !strings.Contains(out, "detail:") {
				t.Fatalf("v1 unknown_handle missing detail:\n%s", out)
			}

			// handle_lost
			out, meta = callAsyncCatalog(t, tool, format, map[string]any{"action": "stop", "id": "j_lost"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "handle_lost" {
				t.Fatalf("handle_lost meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if _, hasID := head["id"]; hasID {
					t.Fatalf("v2 handle_lost echoed id: %v", head)
				}
			} else if !strings.Contains(out, "id: j_lost") {
				t.Fatalf("v1 handle_lost missing id:\n%s", out)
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
			out, meta = callAsyncCatalog(t, foreignTool, format, map[string]any{"action": "stop", "id": "j_foreign"}, tools.ExecutionContext{SessionKey: "s1"})
			if meta == nil || meta.OK || meta.Code != "handle_foreign" {
				t.Fatalf("handle_foreign meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if _, hasID := head["id"]; hasID {
					t.Fatalf("v2 handle_foreign echoed id: %v", head)
				}
			} else if !strings.Contains(out, "id: j_foreign") {
				t.Fatalf("v1 handle_foreign missing id:\n%s", out)
			}
		})
	}
}

func TestAsyncResultN2FailedShellStartCompactV2Summary(t *testing.T) {
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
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

			// Trigger a failed start asynchronously with a non-executable interpreter file while block_ms=0 forces async.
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
				ResultFormat:  format,
			}
			startRes, err := execTool.ExecuteResult(context.Background(), map[string]any{
				"lang":     "bash",
				"code":     "echo hi",
				"block_ms": json.Number("0"),
			}, execCtx)
			if err != nil {
				t.Fatal(err)
			}
			if startRes.Error != "" {
				t.Fatalf("expected async start, got sync error %q (%s)", startRes.Error, startRes.Msg)
			}

			out, meta := callAsyncCatalog(t, asyncTool, format, map[string]any{
				"action":  "wait",
				"wait_ms": 5000,
			}, tools.ExecutionContext{SessionKey: "s1", ResultFormat: format})
			if meta == nil || !meta.OK {
				t.Fatalf("meta = %+v", meta)
			}
			if format == tools.ResultFormatV1 {
				if !strings.Contains(out, "--- INFORMATION ---") {
					t.Fatalf("v1 N2 output unexpected:\n%s", out)
				}
				return
			}
			_, body := parseV2HeadAndBody(t, out)
			if strings.Contains(body, "--- INFORMATION ---") {
				t.Fatalf("N2 regression: v2 failed-start summary still contains v1 envelope:\n%s", body)
			}
			if !strings.Contains(body, `"error":`) {
				t.Fatalf("v2 N2 failed-start summary missing v2 error JSON (out=%q):\n%s", out, body)
			}
		})
	}
}
