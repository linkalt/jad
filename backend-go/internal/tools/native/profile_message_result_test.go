package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callProfileMessageCatalog(t *testing.T, tool tools.Tool, format tools.ResultFormat, args map[string]any, execCtx tools.ExecutionContext) (string, *tools.ToolMeta) {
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
		"call_id":   "call_pm",
		"name":      "profile_message",
		"arguments": string(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	execCtx.CallID = "call_pm"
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

func parseV2HeadAndBody(t *testing.T, output string) (map[string]any, string) {
	t.Helper()
	headLine, body, found := strings.Cut(output, "\n")
	if !found {
		t.Fatalf("v2 output missing newline: %q", output)
	}
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("invalid v2 head JSON %q: %v", headLine, err)
	}
	return head, body
}

type resultTestMessenger struct {
	prepare func(ctx context.Context, req ProfileMessageRequest) (ProfileMessagePlan, error)
}

func (m *resultTestMessenger) Prepare(ctx context.Context, req ProfileMessageRequest) (ProfileMessagePlan, error) {
	return m.prepare(ctx, req)
}

type resultTestPlan struct {
	targetTranscript string
	model            string
	outcome          ProfileMessageOutcome
	startErr         error
	run              ProfileMessageRun
}

func (p *resultTestPlan) Transcripts() (string, string) {
	return p.targetTranscript, "/host/caller/messages.jsonl"
}
func (p *resultTestPlan) Start(context.Context) (ProfileMessageRun, error) {
	if p.startErr != nil {
		return nil, p.startErr
	}
	if p.run != nil {
		return p.run, nil
	}
	done := make(chan struct{})
	close(done)
	started := make(chan struct{})
	close(started)
	return &resultTestRun{started: started, done: done, outcome: p.outcome, model: p.model}, nil
}

type resultTestRun struct {
	queued  bool
	started chan struct{}
	done    chan struct{}
	outcome ProfileMessageOutcome
	model   string
}

func (r *resultTestRun) Queued() bool                   { return r.queued }
func (r *resultTestRun) Started() <-chan struct{}       { return r.started }
func (r *resultTestRun) Done() <-chan struct{}          { return r.done }
func (r *resultTestRun) Outcome() ProfileMessageOutcome { return r.outcome }
func (r *resultTestRun) Status() string                 { return "working" }
func (r *resultTestRun) Stop(string)                    {}
func (r *resultTestRun) Model() string                  { return r.model }

func TestProfileMessageResultAnsweredAndWorktree(t *testing.T) {
	settings := profileMessageSettings()
	settings.ResultMaxBytes = 32

	t.Run("plain", func(t *testing.T) {
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{
				targetTranscript: "/host/state/review/messages.jsonl",
				model:            "/host/models/sonnet.json@high",
				outcome:          ProfileMessageOutcome{Text: "  looks good\n"},
			}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, m1 := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "profile: local:app/release/dev/reviewer") || !strings.Contains(v1, "transcript: /host/state/review/messages.jsonl") || !strings.Contains(v1, "model: /host/models/sonnet.json@high") {
			t.Fatalf("v1 = %s", v1)
		}
		if m1 == nil || !m1.OK || m1.State != "done" {
			t.Fatalf("v1 meta = %+v", m1)
		}

		v2, m2 := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, body := parseV2HeadAndBody(t, v2)
		if len(head) != 0 || body != "looks good" {
			t.Fatalf("v2 head=%v body=%q", head, body)
		}
		for _, leaked := range []string{"profile", "transcript", "model", "/host/"} {
			if strings.Contains(v2, leaked) {
				t.Fatalf("v2 leaked %q: %s", leaked, v2)
			}
		}
		if m2 == nil || !m2.OK || m2.State != "done" || m2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", m2)
		}
	})

	t.Run("truncated", func(t *testing.T) {
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{outcome: ProfileMessageOutcome{Text: strings.Repeat("a", 60)}}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "truncated: true") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if head["cut"] != true {
			t.Fatalf("v2 head = %v", head)
		}
	})

	t.Run("local-worktree-changes", func(t *testing.T) {
		record := subagentWorktree{
			Branch:  "jad/profile-1",
			Base:    "0123456789abcdef0123456789abcdef01234567",
			Commit:  "fedcba9876543210",
			Changed: true,
			Stat:    "1 file changed",
			Target:  "abcdef012345",
		}
		wt := &DelegatedWorktreeResult{
			Information: worktreeInformation(subagentRunView{worktree: &record}),
			v2:          worktreeHead(&record),
		}
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{outcome: ProfileMessageOutcome{Text: "done", Worktree: wt}}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "worktree_next:") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		wtObj, ok := head["worktree"].(map[string]any)
		if !ok || wtObj["branch"] != "jad/profile-1" || wtObj["base"] != "0123456789ab" || wtObj["stat"] != "1 file changed" {
			t.Fatalf("v2 worktree = %v", head["worktree"])
		}
		if strings.Contains(v2, "worktree_next") || strings.Contains(v2, "git merge") {
			t.Fatalf("v2 leaked worktree_next: %s", v2)
		}
	})

	t.Run("local-worktree-error-hides-path", func(t *testing.T) {
		record := subagentWorktree{
			Branch: "jad/profile-2",
			Path:   "/host/secret/worktree/dir",
			Error:  "merge conflict",
		}
		wt := &DelegatedWorktreeResult{
			Information: worktreeInformation(subagentRunView{worktree: &record}),
			v2:          worktreeHead(&record),
		}
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{outcome: ProfileMessageOutcome{Text: "done", Worktree: wt}}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "/host/secret/worktree/dir") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		wtObj, ok := head["worktree"].(map[string]any)
		if !ok || wtObj["error"] != "merge conflict" || wtObj["branch"] != "jad/profile-2" {
			t.Fatalf("v2 worktree = %v", head["worktree"])
		}
		if strings.Contains(v2, "/host/secret/worktree/dir") || wtObj["path"] != nil {
			t.Fatalf("v2 leaked worktree path: %s", v2)
		}
	})

	t.Run("local-worktree-no-changes", func(t *testing.T) {
		record := subagentWorktree{Branch: "jad/profile-3", Commit: "abc", Changed: false}
		wt := &DelegatedWorktreeResult{
			Information: worktreeInformation(subagentRunView{worktree: &record}),
			v2:          worktreeHead(&record),
		}
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{outcome: ProfileMessageOutcome{Text: "done", Worktree: wt}}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if _, has := head["worktree"]; has {
			t.Fatalf("v2 unexpected worktree key: %v", head)
		}
	})

	t.Run("remote-worktree", func(t *testing.T) {
		wt := remoteWorktree("peer", []remote.WorktreeLine{
			{Key: "worktree_branch", Value: "jad/remote-1"},
			{Key: "worktree_base", Value: "0123456789abcdef0123456789abcdef"},
			{Key: "worktree_changes", Value: "2 files changed"},
			{Key: "worktree_next", Value: "git merge jad/remote-1"},
			{Key: "worktree_path", Value: "/remote/host/path"},
		})
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return &resultTestPlan{outcome: ProfileMessageOutcome{Text: "done", Worktree: wt}}, nil
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		wtObj, ok := head["worktree"].(map[string]any)
		if !ok || wtObj["remote"] != "peer" || wtObj["branch"] != "jad/remote-1" || wtObj["base"] != "0123456789ab" {
			t.Fatalf("v2 worktree = %v", head["worktree"])
		}
		if strings.Contains(v2, "/remote/host/path") || strings.Contains(v2, "git merge") {
			t.Fatalf("v2 leaked remote path/next: %s", v2)
		}
	})
}

func TestProfileMessageResultStillWorkingRunningAndQueued(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "running"
		if queued {
			name = "queued"
		}
		t.Run(name, func(t *testing.T) {
			f := newProfileMessageHandleFixture(t, nil, nil)
			started := make(chan struct{})
			done := make(chan struct{})
			if !queued {
				close(started)
			}
			defer close(done)
			run := &resultTestRun{
				queued:  queued,
				started: started,
				done:    done,
				model:   "/host/models/sonnet.json",
			}
			messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
				return &resultTestPlan{
					targetTranscript: "/host/state/review/messages.jsonl",
					run:              run,
				}, nil
			}}
			tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, messenger, f.host)
			if err != nil {
				t.Fatal(err)
			}
			v1, m1 := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi", "block_ms": 0}, tools.ExecutionContext{SessionKey: "s1:main"})
			if !strings.Contains(v1, "state: "+name) || !strings.Contains(v1, "transcript: /host/state/review/messages.jsonl") {
				t.Fatalf("v1 = %s", v1)
			}
			if m1 == nil || !m1.OK || m1.State != name {
				t.Fatalf("v1 meta = %+v", m1)
			}

			v2, m2 := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi", "block_ms": 0}, tools.ExecutionContext{SessionKey: "s1:main"})
			head, body := parseV2HeadAndBody(t, v2)
			runID, _ := head["run"].(string)
			if !strings.HasPrefix(runID, "pm_") {
				t.Fatalf("v2 run = %v", head)
			}
			if queued {
				if head["state"] != "queued" {
					t.Fatalf("v2 queued state = %v", head)
				}
			} else if _, has := head["state"]; has {
				t.Fatalf("v2 running should omit state: %v", head)
			}
			if body == "" {
				t.Fatalf("v2 expected latest body, got empty")
			}
			if strings.Contains(v2, "/host/") {
				t.Fatalf("v2 leaked host path: %s", v2)
			}
			if m2 == nil || !m2.OK || m2.State != name {
				t.Fatalf("v2 meta = %+v", m2)
			}
		})
	}
}

func TestProfileMessageResultErrorsAndRefusals(t *testing.T) {
	settings := profileMessageSettings()

	t.Run("profile_busy", func(t *testing.T) {
		messenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return nil, &ProfileBusyError{HeldBy: "dev/coder", Waited: 500 * time.Millisecond, QueueFull: 3}
		}}
		tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "tools.native.profile_message.max_queued_per_profile") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, m2 := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "profile_busy" || head["retry"] != true || head["msg"] != "held by dev/coder; queue full (3)" {
			t.Fatalf("v2 head = %v", head)
		}
		if strings.Contains(v2, "tools.native.") {
			t.Fatalf("v2 leaked setting path: %s", v2)
		}
		if m2 == nil || m2.OK || m2.Code != "profile_busy" || m2.State != "failed" {
			t.Fatalf("v2 meta = %+v", m2)
		}
	})

	t.Run("unknown_profile", func(t *testing.T) {
		targets := make([]string, 25)
		for i := range targets {
			targets[i] = fmt.Sprintf("dev/p%02d", i)
		}
		tool, err := NewProfileMessageTool(settings, targets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV1, map[string]any{"profile": "missing", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		if !strings.Contains(v1, "available: ") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "missing", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		fix, _ := head["fix"].(map[string]any)
		oneOf, _ := fix["one_of"].([]any)
		if head["error"] != "unknown_profile" || len(oneOf) != 20 {
			t.Fatalf("v2 head = %v", head)
		}
	})

	t.Run("sandbox_unavailable_and_widens", func(t *testing.T) {
		choiceSettings := profileMessageChoiceSettings()
		tool, err := NewProfileMessageTool(choiceSettings, profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Unknown choice -> fix.one_of
		v2, _ := callProfileMessageCatalog(t, tool, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi", "sandbox": "nope"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "sandbox_unavailable" || head["fix"] == nil || head["msg"] != nil {
			t.Fatalf("v2 unknown choice = %v", head)
		}

		// Empty choices -> msg
		noChoiceSettings := profileMessageChoiceSettings()
		noChoiceSettings.SandboxChoices = nil
		toolNoChoice, err := NewProfileMessageTool(noChoiceSettings, profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ = callProfileMessageCatalog(t, toolNoChoice, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi", "sandbox": "nope"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "sandbox_unavailable" || head["fix"] != nil || head["msg"] == nil {
			t.Fatalf("v2 empty choices = %v", head)
		}

		// Choice widens -> widens + msg
		widenMessenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return nil, &ProfileSandboxError{Choice: "ro", Message: "write /tmp"}
		}}
		toolWiden, err := NewProfileMessageTool(choiceSettings, profileMessageTargets, widenMessenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ = callProfileMessageCatalog(t, toolWiden, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi", "sandbox": "reader"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "sandbox_unavailable" || head["widens"] != "write /tmp" || head["msg"] == nil {
			t.Fatalf("v2 choice widens = %v", head)
		}

		// Target sandbox_widens -> sandbox_widens + msg
		targetWidenMessenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return nil, &ProfileSandboxError{Message: "write /etc"}
		}}
		toolTargetWiden, err := NewProfileMessageTool(settings, profileMessageTargets, targetWidenMessenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, m2 := callProfileMessageCatalog(t, toolTargetWiden, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "sandbox_widens" || head["msg"] != "write /etc" || m2.Status != tools.StatusForbidden {
			t.Fatalf("v2 target widens = %v, meta=%+v", head, m2)
		}
	})

	t.Run("refusals_and_failures", func(t *testing.T) {
		deniedSettings := settings
		deniedSettings.Deny = []sessionfs.MessageRule{{To: "local:*/*/dev/reviewer"}}
		toolDenied, err := NewProfileMessageTool(deniedSettings, profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, m2 := callProfileMessageCatalog(t, toolDenied, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "profile_denied" || head["by"] == nil || head["action"] != "message" || m2.Status != tools.StatusForbidden {
			t.Fatalf("v2 denied = %v, meta=%+v", head, m2)
		}

		// invalid_profile_ref
		v2, _ = callProfileMessageCatalog(t, toolDenied, tools.ResultFormatV2, map[string]any{"profile": "a/b/c/d/e", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "invalid_profile_ref" || head["msg"] == nil {
			t.Fatalf("v2 invalid_profile_ref = %v", head)
		}

		// model_unavailable
		modelMessenger := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
			return nil, &ProfileModelError{Model: "sonnet", Message: "unknown model"}
		}}
		toolModel, err := NewProfileMessageTool(settings, profileMessageTargets, modelMessenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ = callProfileMessageCatalog(t, toolModel, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "model_unavailable" || head["msg"] != "unknown model" {
			t.Fatalf("v2 model_unavailable = %v", head)
		}

		// profile_chain_too_long, profile_depth_exceeded, profile_limit_reached, profile_stopped, profile_failed with worktree
		cases := []struct {
			name      string
			prepErr   error
			outcome   *ProfileMessageOutcome
			chain     int
			wantCode  string
			wantRetry bool
			wantState string
			wantWT    bool
		}{
			{name: "chain", prepErr: ErrProfileChainTooLong, wantCode: "profile_chain_too_long", wantState: "failed"},
			{name: "depth", chain: 0, wantCode: "profile_depth_exceeded", wantState: "failed"},
			{name: "limit", prepErr: ErrRunTreeLimit, wantCode: "profile_limit_reached", wantRetry: true, wantState: "failed"},
			{name: "stopped", prepErr: ErrProfileStopped, wantCode: "profile_stopped", wantState: "stopped"},
			{
				name: "failed-with-worktree",
				outcome: &ProfileMessageOutcome{
					Err:      &ProfileFailedError{Message: "boom"},
					Worktree: &DelegatedWorktreeResult{v2: &worktreeV2{Error: "cleanup failed"}},
				},
				wantCode:  "profile_failed",
				wantState: "failed",
				wantWT:    true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sub := &sessionfs.NativeSubagentSettings{}
				if tc.name == "depth" {
					sub.MaxDepth = 1
				}
				m := &resultTestMessenger{prepare: func(context.Context, ProfileMessageRequest) (ProfileMessagePlan, error) {
					if tc.prepErr != nil {
						return nil, tc.prepErr
					}
					if tc.outcome == nil {
						return &resultTestPlan{}, nil
					}
					return &resultTestPlan{outcome: *tc.outcome}, nil
				}}
				toolCase, err := newProfileMessageTool(settings, sub, profileMessageTargets, m, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				execCtx := tools.ExecutionContext{SessionKey: "s1:main"}
				if tc.name == "depth" {
					execCtx.AgentDepth = 1
				}
				v2, meta := callProfileMessageCatalog(t, toolCase, tools.ResultFormatV2, map[string]any{"profile": "reviewer", "message": "hi"}, execCtx)
				head, _ := parseV2HeadAndBody(t, v2)
				if head["error"] != tc.wantCode || meta.State != tc.wantState {
					t.Fatalf("%s: head=%v meta=%+v", tc.name, head, meta)
				}
				if tc.wantRetry && head["retry"] != true {
					t.Fatalf("%s: expected retry=true, got %v", tc.name, head)
				}
				if tc.wantWT && head["worktree"] == nil {
					t.Fatalf("%s: expected worktree in head, got %v", tc.name, head)
				}
			})
		}
	})

	t.Run("remote_refusals", func(t *testing.T) {
		// remote_unavailable (disabled)
		toolDisabled, err := NewProfileMessageTool(settings, profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		v2, _ := callProfileMessageCatalog(t, toolDisabled, tools.ResultFormatV2, map[string]any{"profile": "remote:peer/s1/dev/reviewer", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "remote_unavailable" || head["retry"] != nil {
			t.Fatalf("v2 remote disabled = %v", head)
		}

		// With remote directory
		hub := remote.NewHub(func(name string) string {
			if name == "JAD_REMOTE_PEER" {
				return remoteSecret
			}
			return ""
		})
		t.Cleanup(hub.Close)
		p := startPeer(t, peerGrant)
		if err := os.WriteFile(filepath.Join(p.dir, "peer.json"), []byte(fmt.Sprintf(`{"kind":"remote","description":"peer","remote":{"url":%q,"workspace":"w","profiles":["dev/allowed"],"timeout_ms":3000,"poll_ms":200,"lost_after_ms":1500,"retries":1}}`, p.server.URL)), 0o600); err != nil {
			t.Fatal(err)
		}
		remDir := p.directory(hub)
		remSettings := settings
		remSettings.Remotes = []string{"peer"}
		remSettings.ModelChoice = true
		remSettings.SandboxChoice = profileMessageChoiceSettings().SandboxChoice
		remSettings.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: sessionfs.ProfileMessageContextReset}
		toolRem, err := NewProfileMessageToolWithRemotes(remSettings, profileMessageTargets, &fakeMessenger{}, nil, remDir)
		if err != nil {
			t.Fatal(err)
		}
		// remote + model
		v2, _ = callProfileMessageCatalog(t, toolRem, tools.ResultFormatV2, map[string]any{"profile": "remote:peer/s1/dev/allowed", "message": "hi", "model": "fast"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "model_unavailable" || head["msg"] == nil {
			t.Fatalf("v2 remote+model = %v", head)
		}
		// remote + sandbox
		v2, _ = callProfileMessageCatalog(t, toolRem, tools.ResultFormatV2, map[string]any{"profile": "remote:peer/s1/dev/allowed", "message": "hi", "sandbox": "ro"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "sandbox_unavailable" || head["msg"] == nil {
			t.Fatalf("v2 remote+sandbox = %v", head)
		}
		// unknown_remote
		v2, _ = callProfileMessageCatalog(t, toolRem, tools.ResultFormatV2, map[string]any{"profile": "remote:other/s1/dev/allowed", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "unknown_remote" || head["fix"] == nil {
			t.Fatalf("v2 unknown_remote = %v", head)
		}
		// remote_not_allowed
		v2, _ = callProfileMessageCatalog(t, toolRem, tools.ResultFormatV2, map[string]any{"profile": "remote:peer/s1/dev/forbidden", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "remote_not_allowed" {
			t.Fatalf("v2 remote_not_allowed = %v", head)
		}
		// context_trigger_unsupported
		v2, _ = callProfileMessageCatalog(t, toolRem, tools.ResultFormatV2, map[string]any{"profile": "remote:peer/s1/dev/allowed", "message": "hi"}, tools.ExecutionContext{SessionKey: "s1:main"})
		head, _ = parseV2HeadAndBody(t, v2)
		if head["error"] != "context_trigger_unsupported" || head["msg"] == nil {
			t.Fatalf("v2 context_trigger_unsupported = %v", head)
		}
	})
}

var _ = errors.New
