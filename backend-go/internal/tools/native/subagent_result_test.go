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
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callSubagentCatalog(t *testing.T, catalog *tools.Catalog, format tools.ResultFormat, args map[string]any, execCtx tools.ExecutionContext) (string, *tools.ToolMeta, error) {
	t.Helper()
	catalog = catalog.WithResultFormat(format)
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "call_sub",
		"name":      "subagent",
		"arguments": string(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	if execCtx.CallID == "" {
		execCtx.CallID = "call_sub"
	}
	execCtx.ResultFormat = format
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execCtx)
	if err != nil {
		return "", meta, err
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output, meta, nil
}

func TestSubagentResultList(t *testing.T) {
	t.Run("full_and_cut", func(t *testing.T) {
		reader := agentWithTools("explore", "read")
		reader.Description = "Search code cleanly"
		writer := writerAgent("coder", "read", "exec")
		writer.Description = "Edit repository files"

		for _, tc := range []struct {
			name    string
			maxByte int64
			wantCut bool
		}{
			{name: "full", maxByte: 4096, wantCut: false},
			{name: "cut", maxByte: 36, wantCut: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				settings := subagentSettings(reader, writer)
				settings.ResultMaxBytes = tc.maxByte
				catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"), writeTool("exec"))

				v1, m1, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{}, tools.ExecutionContext{SessionKey: testSessionKey})
				if err != nil {
					t.Fatal(err)
				}
				if m1 == nil || m1.V != 1 || !m1.OK || m1.Status != tools.StatusOK {
					t.Fatalf("v1 meta = %+v", m1)
				}
				for _, want := range []string{"2 agents available", "agents: 2", "--- CONTENT ", "explore: Search code cleanly", "coder [can change files; runs to its end]: Edit repository files"} {
					if !tc.wantCut && !strings.Contains(v1, want) {
						t.Fatalf("v1 missing %q:\n%s", want, v1)
					}
				}
				if tc.wantCut && !strings.Contains(v1, "truncated: true") {
					t.Fatalf("v1 cut missing truncated: true:\n%s", v1)
				}
				if !tc.wantCut && strings.Contains(v1, "truncated:") {
					t.Fatalf("v1 full unexpectedly truncated:\n%s", v1)
				}

				v2, m2, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{}, tools.ExecutionContext{SessionKey: testSessionKey})
				if err != nil {
					t.Fatal(err)
				}
				if m2 == nil || m2.V != 1 || !m2.OK || m2.Status != tools.StatusOK {
					t.Fatalf("v2 meta = %+v", m2)
				}
				head, body := parseV2HeadAndBody(t, v2)
				if tc.wantCut {
					if head["cut"] != true || len(head) != 1 {
						t.Fatalf("v2 cut head = %v, want {\"cut\":true}", head)
					}
				} else {
					if len(head) != 0 {
						t.Fatalf("v2 full head = %v, want {}", head)
					}
					if !strings.Contains(body, "explore: Search code cleanly\ncoder [can change files; runs to its end]: Edit repository files") {
						t.Fatalf("v2 body = %q", body)
					}
				}
				for _, forbidden := range []string{"--- SUMMARY ---", "agents:", "truncated:"} {
					if strings.Contains(v2, forbidden) {
						t.Fatalf("v2 leaked %q:\n%s", forbidden, v2)
					}
				}
			})
		}
	})

	t.Run("empty_denied", func(t *testing.T) {
		settings := subagentSettings()
		settings.DenyAgents = []string{"*"}
		catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"))

		v1, m1, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": ""}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m1 == nil || !m1.OK || !strings.Contains(v1, "0 agents available") || !strings.Contains(v1, "agents: 0") {
			t.Fatalf("v1 = %s, meta=%+v", v1, m1)
		}

		v2, m2, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": ""}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m2 == nil || m2.V != 1 || !m2.OK || m2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", m2)
		}
		head, body := parseV2HeadAndBody(t, v2)
		if len(head) != 0 || !strings.Contains(body, "All agents are disabled") {
			t.Fatalf("v2 empty head=%v body=%q", head, body)
		}
	})
}

func TestSubagentResultRenderRunAllStates(t *testing.T) {
	s := &subagentTool{}
	wtRich := &subagentWorktree{
		Branch:         "jad/sub-rich",
		Base:           "0123456789abcdef0123456789abcdef01234567",
		Commit:         "fedcba9876543210",
		Changed:        true,
		Stat:           "2 files changed",
		Target:         "abcdef012345",
		Conflicts:      []string{"conflict.go"},
		Uncommitted:    &worktreeUncommitted{Working: "1122334455667788", Overlap: []string{"a.go"}, Conflicts: []string{"a.go"}},
		Start:          "9988776655443322",
		OnWorkingState: true,
		Path:           "/host/secret/worktree/sub_11223344",
		Note:           "kept branch",
	}

	t.Run("done_rich_and_tracked_zero_changed", func(t *testing.T) {
		richView := subagentRunView{
			id:               "sub_11223344",
			agent:            "coder",
			state:            subagentRunDone,
			result:           SubagentResult{Text: "  finished answer\n", Rounds: 4, Tokens: 2500},
			cut:              true,
			changes:          true,
			tracked:          true,
			files:            []subagentFileChange{{Path: "a.go", Action: "edit"}, {Path: "b.go", Action: "write"}},
			filesOmitted:     2,
			worktree:         wtRich,
			sandbox:          "ro",
			note:             "Not handed off: the session already has 1 background writer(s) going (tools.native.subagent.max_background_writers), so this call ran to its end",
			configNote:       "instructions changed",
			resumedFrom:      "sub_prev0001",
			processesStopped: 2,
			dir:              "/host/secret/runs/sub_11223344",
			tags:             []string{"alpha", "beta"},
			elapsed:          1500 * time.Millisecond,
			timeoutMS:        5000,
		}
		res := s.renderRun("c_done", richView, "")
		if !res.Meta.OK || res.Meta.State != subagentRunDone || res.Meta.Status != tools.StatusOK {
			t.Fatalf("meta = %+v", res.Meta)
		}
		v1, err := tools.Render(tools.ResultFormatV1, "c_done", res)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"Agent coder finished",
			"agent: coder",
			"rounds: 4",
			"tokens: 2500",
			"truncated: true",
			"written_files: a.go (edit), b.go (write)",
			"written_files_omitted: 2",
			"worktree_branch: jad/sub-rich",
			"worktree_next:",
			"background_note:",
			"config_note: instructions changed",
			"stopped_processes: 2",
			"transcript: /host/secret/runs/sub_11223344/messages.jsonl",
			"resumed_from: sub_prev0001",
			"sandbox: ro",
			"tags: [\"alpha\",\"beta\"]",
			"finished answer",
		} {
			if !strings.Contains(v1, want) {
				t.Fatalf("v1 missing %q:\n%s", want, v1)
			}
		}

		v2, err := tools.Render(tools.ResultFormatV2, "c_done", res)
		if err != nil {
			t.Fatal(err)
		}
		head, body := parseV2HeadAndBody(t, v2)
		if body != "finished answer" {
			t.Fatalf("v2 body = %q", body)
		}
		if head["run"] != "sub_11223344" || head["cut"] != true || head["changed_omitted"] != float64(2) ||
			head["resumed_from"] != "sub_prev0001" || head["config_note"] != "instructions changed" ||
			head["stopped_processes"] != float64(2) {
			t.Fatalf("v2 head unexpected = %v", head)
		}
		changed, _ := head["changed"].([]any)
		if len(changed) != 2 || changed[0] != "a.go" || changed[1] != "b.go" {
			t.Fatalf("v2 changed = %v", head["changed"])
		}
		wtObj, ok := head["worktree"].(map[string]any)
		if !ok || wtObj["branch"] != "jad/sub-rich" || wtObj["base"] != "0123456789ab" || wtObj["stat"] != "2 files changed" || wtObj["note"] != "kept branch" {
			t.Fatalf("v2 worktree = %v", head["worktree"])
		}
		for _, forbidden := range []string{
			"agent", "rounds", "tokens", "elapsed_ms", "limit_ms", "sandbox", "transcript",
			"/host/secret", "tags", "background_note", "max_background_writers",
			"worktree_path", "worktree_next", "take the work with", "git branch -D", "--- SUMMARY ---",
		} {
			if strings.Contains(v2, forbidden) {
				t.Fatalf("v2 leaked %q:\n%s", forbidden, v2)
			}
		}

		// Tracked run with zero changed files omits changed in v2 while v1 keeps its prose.
		zeroView := subagentRunView{
			id:      "sub_zero0001",
			agent:   "coder",
			state:   subagentRunDone,
			tracked: true,
			result:  SubagentResult{Text: "ok", Rounds: 1, Tokens: 10},
		}
		zeroRes := s.renderRun("c_zero", zeroView, "")
		v1Zero, err := tools.Render(tools.ResultFormatV1, "c_zero", zeroRes)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Zero, "written_files: none (exec's changes are listed only with hooks.shell_changes scan)") {
			t.Fatalf("v1 zero-changed missing prose:\n%s", v1Zero)
		}
		v2Zero, err := tools.Render(tools.ResultFormatV2, "c_zero", zeroRes)
		if err != nil {
			t.Fatal(err)
		}
		zeroHead, zeroBody := parseV2HeadAndBody(t, v2Zero)
		if _, has := zeroHead["changed"]; has || zeroHead["run"] != "sub_zero0001" || zeroBody != "ok" {
			t.Fatalf("v2 zero-changed head=%v body=%q", zeroHead, zeroBody)
		}
		if strings.Contains(v2Zero, "shell_changes") {
			t.Fatalf("v2 zero-changed leaked prose:\n%s", v2Zero)
		}
	})

	t.Run("done_empty_result", func(t *testing.T) {
		view := subagentRunView{
			id:     "sub_empty001",
			agent:  "explore",
			state:  subagentRunDone,
			result: SubagentResult{Text: "   \n", Rounds: 2, Tokens: 50},
			files:  []subagentFileChange{{Path: "x.go", Action: "edit"}},
			dir:    "/host/secret/empty",
		}
		res := s.renderRun("c_empty", view, "")
		if res.Meta.OK || res.Meta.Code != "subagent_empty_result" || res.Meta.State != subagentRunDone || res.Meta.Status != tools.StatusError {
			t.Fatalf("meta = %+v", res.Meta)
		}
		v1, err := tools.Render(tools.ResultFormatV1, "c_empty", res)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1, "error_code: subagent_empty_result") || !strings.Contains(v1, "transcript: /host/secret/empty/messages.jsonl") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, err := tools.Render(tools.ResultFormatV2, "c_empty", res)
		if err != nil {
			t.Fatal(err)
		}
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "subagent_empty_result" || head["run"] != "sub_empty001" || head["changed"] == nil {
			t.Fatalf("v2 head = %v", head)
		}
		if strings.Contains(v2, "/host/secret") || strings.Contains(v2, "transcript") {
			t.Fatalf("v2 leaked host path:\n%s", v2)
		}
	})

	t.Run("running_and_queued", func(t *testing.T) {
		for _, state := range []string{subagentRunRunning, subagentRunQueued} {
			t.Run(state, func(t *testing.T) {
				view := subagentRunView{
					id:          "sub_live0001",
					agent:       "explore",
					state:       state,
					worktree:    &subagentWorktree{Branch: "jad/sub-live"},
					resumedFrom: "sub_prev0001",
					dir:         "/host/secret/live",
					elapsed:     250 * time.Millisecond,
					timeoutMS:   5000,
				}
				res := s.renderRun("c_live", view, "step 2: inspecting router.go")
				if !res.Meta.OK || res.Meta.State != state || res.Meta.Status != tools.StatusOK {
					t.Fatalf("meta = %+v", res.Meta)
				}
				v1, err := tools.Render(tools.ResultFormatV1, "c_live", res)
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"state: " + state, "elapsed_ms: 250", "limit_ms: 5000", "latest: step 2: inspecting router.go", "transcript: /host/secret/live/messages.jsonl"} {
					if !strings.Contains(v1, want) {
						t.Fatalf("v1 missing %q:\n%s", want, v1)
					}
				}
				v2, err := tools.Render(tools.ResultFormatV2, "c_live", res)
				if err != nil {
					t.Fatal(err)
				}
				head, body := parseV2HeadAndBody(t, v2)
				if head["run"] != "sub_live0001" || head["resumed_from"] != "sub_prev0001" || body != "step 2: inspecting router.go" {
					t.Fatalf("v2 head=%v body=%q", head, body)
				}
				if state == subagentRunQueued {
					if head["state"] != "queued" {
						t.Fatalf("v2 queued missing state: %v", head)
					}
				} else if _, has := head["state"]; has {
					t.Fatalf("v2 running must omit state: %v", head)
				}
				wtObj, _ := head["worktree"].(map[string]any)
				if wtObj["branch"] != "jad/sub-live" {
					t.Fatalf("v2 worktree = %v", head["worktree"])
				}
				for _, forbidden := range []string{"/host/secret", "transcript", "elapsed_ms", "limit_ms"} {
					if strings.Contains(v2, forbidden) {
						t.Fatalf("v2 leaked %q:\n%s", forbidden, v2)
					}
				}
			})
		}
	})

	t.Run("stopped_with_and_without_partial", func(t *testing.T) {
		withPartial := subagentRunView{
			id:     "sub_stop0001",
			agent:  "explore",
			state:  subagentRunStopped,
			reason: "user_cancelled",
			result: SubagentResult{Text: "partial notes", Rounds: 1, Tokens: 100},
			cut:    true,
		}
		res := s.renderRun("c_stop", withPartial, "")
		if !res.Meta.OK || res.Meta.State != subagentRunStopped || res.Meta.Status != tools.StatusOK {
			t.Fatalf("meta = %+v", res.Meta)
		}
		v1, err := tools.Render(tools.ResultFormatV1, "c_stop", res)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1, "partial: true") || !strings.Contains(v1, "truncated: true") || !strings.Contains(v1, "partial notes") {
			t.Fatalf("v1 = %s", v1)
		}
		v2, err := tools.Render(tools.ResultFormatV2, "c_stop", res)
		if err != nil {
			t.Fatal(err)
		}
		head, body := parseV2HeadAndBody(t, v2)
		if head["run"] != "sub_stop0001" || head["state"] != "stopped" || head["cut"] != true || body != "partial notes" {
			t.Fatalf("v2 stopped partial head=%v body=%q", head, body)
		}

		noPartial := withPartial
		noPartial.result.Text = ""
		resNo := s.renderRun("c_stop2", noPartial, "")
		if resNo.Meta.V != 1 || !resNo.Meta.OK || resNo.Meta.State != subagentRunStopped {
			t.Fatalf("noPartial meta = %+v", resNo.Meta)
		}
		v1No, err := tools.Render(tools.ResultFormatV1, "c_stop2", resNo)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(v1No, "partial: true") || strings.Contains(v1No, "truncated: true") {
			t.Fatalf("v1 stopped empty unexpectedly had partial/truncated:\n%s", v1No)
		}
		v2No, err := tools.Render(tools.ResultFormatV2, "c_stop2", resNo)
		if err != nil {
			t.Fatal(err)
		}
		headNo, bodyNo := parseV2HeadAndBody(t, v2No)
		if _, hasCut := headNo["cut"]; hasCut || headNo["state"] != "stopped" || bodyNo != "" {
			t.Fatalf("v2 stopped empty head=%v body=%q", headNo, bodyNo)
		}
	})

	t.Run("timed_out_and_lost", func(t *testing.T) {
		toView := subagentRunView{
			id:        "sub_to000001",
			agent:     "explore",
			state:     subagentRunTimedOut,
			timeoutMS: 5000,
			result:    SubagentResult{Text: "half done", Rounds: 3, Tokens: 700},
			cut:       true,
			worktree:  &subagentWorktree{Branch: "jad/sub-to", Base: "0123456789abcdef", Changed: true, Stat: "1 file"},
		}
		resTo := s.renderRun("c_to", toView, "")
		if resTo.Meta.OK || resTo.Meta.Code != "subagent_timeout" || resTo.Meta.State != subagentRunTimedOut {
			t.Fatalf("to meta = %+v", resTo.Meta)
		}
		v1To, err := tools.Render(tools.ResultFormatV1, "c_to", resTo)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1To, "error_code: subagent_timeout") || !strings.Contains(v1To, "partial: true") || !strings.Contains(v1To, "half done") {
			t.Fatalf("v1 timeout = %s", v1To)
		}
		v2To, err := tools.Render(tools.ResultFormatV2, "c_to", resTo)
		if err != nil {
			t.Fatal(err)
		}
		headTo, bodyTo := parseV2HeadAndBody(t, v2To)
		if headTo["error"] != "subagent_timeout" || headTo["retry"] != true || headTo["run"] != "sub_to000001" || headTo["cut"] != true || headTo["worktree"] == nil || bodyTo != "half done" {
			t.Fatalf("v2 timeout head=%v body=%q", headTo, bodyTo)
		}

		lostView := subagentRunView{
			id:      "sub_lost0001",
			agent:   "explore",
			state:   subagentRunLost,
			changes: true,
			result:  SubagentResult{Text: "before crash", Rounds: 2, Tokens: 400},
		}
		resLost := s.renderRun("c_lost", lostView, "")
		if resLost.Meta.OK || resLost.Meta.Code != "subagent_lost" || resLost.Meta.State != subagentRunLost {
			t.Fatalf("lost meta = %+v", resLost.Meta)
		}
		v1Lost, err := tools.Render(tools.ResultFormatV1, "c_lost", resLost)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Lost, "error_code: subagent_lost") || !strings.Contains(v1Lost, "Start the task again only if the partial work below is not enough") {
			t.Fatalf("v1 lost = %s", v1Lost)
		}
		v2Lost, err := tools.Render(tools.ResultFormatV2, "c_lost", resLost)
		if err != nil {
			t.Fatal(err)
		}
		headLost, bodyLost := parseV2HeadAndBody(t, v2Lost)
		if headLost["error"] != "subagent_lost" || headLost["run"] != "sub_lost0001" || headLost["retry"] != nil || bodyLost != "before crash" {
			t.Fatalf("v2 lost head=%v body=%q", headLost, bodyLost)
		}
	})

	t.Run("failed", func(t *testing.T) {
		failView := subagentRunView{
			id:     "sub_fail0001",
			agent:  "explore",
			state:  subagentRunFailed,
			reason: "provider returned 500",
			files:  []subagentFileChange{{Path: "broken.go", Action: "edit"}},
			dir:    "/host/secret/fail",
		}
		res := s.renderRun("c_fail", failView, "")
		if res.Meta.OK || res.Meta.Code != "subagent_failed" || res.Meta.State != subagentRunFailed || res.Meta.Status != tools.StatusError {
			t.Fatalf("meta = %+v", res.Meta)
		}
		v1, err := tools.Render(tools.ResultFormatV1, "c_fail", res)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1, "error_code: subagent_failed") || !strings.Contains(v1, "agent: explore") || !strings.Contains(v1, "transcript: /host/secret/fail/messages.jsonl") {
			t.Fatalf("v1 failed = %s", v1)
		}
		v2, err := tools.Render(tools.ResultFormatV2, "c_fail", res)
		if err != nil {
			t.Fatal(err)
		}
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != "subagent_failed" || head["msg"] != "provider returned 500" || head["run"] != "sub_fail0001" || head["changed"] == nil {
			t.Fatalf("v2 failed head = %v", head)
		}
		if strings.Contains(v2, "/host/secret") || strings.Contains(v2, "transcript") {
			t.Fatalf("v2 failed leaked host path:\n%s", v2)
		}
	})
}

func TestSubagentResultLiveLocalTool(t *testing.T) {
	t.Run("sync_finish_and_async_handoff_with_latest", func(t *testing.T) {
		root := t.TempDir()
		transcriptWritten := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		var callSeq int
		launcher := &fakeLauncher{run: func(ctx context.Context, req SubagentRequest) (SubagentResult, error) {
			callSeq++
			if req.Task == "quick" {
				return SubagentResult{Text: "sync answer", Rounds: 1, Tokens: 42}, nil
			}
			dir := writeTranscript(t, root, fmt.Sprintf("live-%d", callSeq), "reading internal/tools/output.go")
			if req.OnTranscript != nil {
				req.OnTranscript(dir)
			}
			select {
			case <-transcriptWritten:
			default:
				close(transcriptWritten)
			}
			select {
			case <-release:
				return SubagentResult{Text: "late"}, nil
			case <-ctx.Done():
				return SubagentResult{}, ctx.Err()
			}
		}}
		settings := subagentSettings(agentNamed("explore"))
		catalog, _ := buildShortBlockSubagentCatalog(t, settings, launcher, readOnlyTool("read"))

		// Sync finish within block_ms
		v1, m1, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "quick", "block_ms": 5000}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m1 == nil || !m1.OK || m1.State != "done" || !strings.Contains(v1, "Agent explore finished") || !strings.Contains(v1, "sync answer") {
			t.Fatalf("v1 sync = %s, meta=%+v", v1, m1)
		}
		v2, m2, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "quick", "block_ms": 5000}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m2 == nil || !m2.OK || m2.State != "done" {
			t.Fatalf("v2 sync meta = %+v", m2)
		}
		head, body := parseV2HeadAndBody(t, v2)
		if id, _ := head["run"].(string); !strings.HasPrefix(id, "sub_") || body != "sync answer" {
			t.Fatalf("v2 sync head=%v body=%q", head, body)
		}

		// Still-running handoff in v1 and v2: OnTranscript runs before block_ms expires,
		// ensuring s.async.latestText populates latest: in v1 and body in v2.
		v1Run, m1Run, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "slow1", "block_ms": 500}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		<-transcriptWritten
		if m1Run == nil || !m1Run.OK || m1Run.State != "running" || !strings.Contains(v1Run, "state: running") || !strings.Contains(v1Run, "latest: ") {
			t.Fatalf("v1 running = %s, meta=%+v", v1Run, m1Run)
		}
		// Still-running handoff in v2:
		// ensuring s.async.latestText populates latestText in v1 and body in v2.
		v2Run, m2Run, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "slow", "block_ms": 500}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		<-transcriptWritten
		if m2Run == nil || !m2Run.OK || m2Run.State != "running" {
			t.Fatalf("v2 running meta = %+v", m2Run)
		}
		headRun, bodyRun := parseV2HeadAndBody(t, v2Run)
		if id, _ := headRun["run"].(string); !strings.HasPrefix(id, "sub_") {
			t.Fatalf("v2 running head = %v", headRun)
		}
		if _, hasState := headRun["state"]; hasState {
			t.Fatalf("v2 running must omit state: %v", headRun)
		}
		if !strings.Contains(bodyRun, "reading internal/tools/output.go") {
			t.Fatalf("v2 running body missing latestText: %q", bodyRun)
		}
		if strings.Contains(v2Run, root) {
			t.Fatalf("v2 running leaked host transcript path:\n%s", v2Run)
		}
	})

	t.Run("unknown_agent_and_model_unavailable", func(t *testing.T) {
		var many []sessionfs.NativeSubagentAgent
		for i := range 25 {
			many = append(many, agentNamed(fmt.Sprintf("ag%02d", i)))
		}
		settings := subagentSettings(many...)
		settings.ModelChoice = true
		settings.ProfileModels = map[string]string{"fast": "/m/fast.json", "smart": "/m/smart.json"}
		catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"))

		// unknown_agent bounded to 20 choices
		v1, m1, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "ghost"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m1 == nil || m1.OK || m1.Code != "unknown_agent" || !strings.Contains(v1, "available:") {
			t.Fatalf("v1 unknown_agent = %s, meta=%+v", v1, m1)
		}
		v2, m2, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "ghost"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m2 == nil || m2.OK || m2.Code != "unknown_agent" || m2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 unknown_agent meta = %+v", m2)
		}
		head, _ := parseV2HeadAndBody(t, v2)
		fix, _ := head["fix"].(map[string]any)
		oneOf, _ := fix["one_of"].([]any)
		if head["error"] != "unknown_agent" || len(oneOf) != 20 {
			t.Fatalf("v2 unknown_agent head = %v", head)
		}

		// model_unavailable with Fix.one_of
		v1Model, _, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "ag00", "model": "nope"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Model, "error_code: model_unavailable") || !strings.Contains(v1Model, "available: fast, smart") {
			t.Fatalf("v1 model_unavailable = %s", v1Model)
		}
		v2Model, m2Model, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "ag00", "model": "nope"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m2Model == nil || m2Model.OK || m2Model.Code != "model_unavailable" || m2Model.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 model_unavailable meta = %+v", m2Model)
		}
		headModel, _ := parseV2HeadAndBody(t, v2Model)
		fixModel, _ := headModel["fix"].(map[string]any)
		oneOfModel, _ := fixModel["one_of"].([]any)
		if headModel["error"] != "model_unavailable" || headModel["msg"] == nil || len(oneOfModel) != 2 {
			t.Fatalf("v2 model_unavailable head = %v", headModel)
		}

		// model_unavailable with empty ProfileModels omits fix and sets msg
		noModelSettings := subagentSettings(agentNamed("explore"))
		noModelSettings.ModelChoice = true
		noModelCat, _ := buildSubagentCatalog(t, noModelSettings, &fakeLauncher{}, readOnlyTool("read"))
		v1NoMod, _, err := callSubagentCatalog(t, noModelCat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "explore", "model": "nope"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1NoMod, "error_code: model_unavailable") {
			t.Fatalf("v1 empty model_unavailable = %s", v1NoMod)
		}
		v2NoMod, m2NoMod, err := callSubagentCatalog(t, noModelCat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "explore", "model": "nope"}, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil {
			t.Fatal(err)
		}
		if m2NoMod == nil || m2NoMod.V != 1 || m2NoMod.OK || m2NoMod.Code != "model_unavailable" {
			t.Fatalf("v2 empty model_unavailable meta = %+v", m2NoMod)
		}
		headNoMod, _ := parseV2HeadAndBody(t, v2NoMod)
		if headNoMod["error"] != "model_unavailable" || headNoMod["fix"] != nil || headNoMod["msg"] == nil {
			t.Fatalf("v2 empty model_unavailable head = %v", headNoMod)
		}
	})

	t.Run("sandbox_unavailable_and_sandbox_widens", func(t *testing.T) {
		wideAgent := agentNamed("wide")
		wideSandbox := bwrapSandbox()
		wideSandbox.Network = true
		wideAgent.Sandbox = wideSandbox

		settings := choiceSettings(agentNamed("explore"), wideAgent)
		catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"), writeTool("exec"))
		callerEnv := &tools.Environment{Sandbox: bwrapSandbox()}

		// Unknown sandbox choice -> Fix.one_of, no Msg (v1 + v2)
		v1Unk, m1Unk, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "explore", "sandbox": "missing"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		if m1Unk == nil || m1Unk.V != 1 || m1Unk.OK || m1Unk.Code != "sandbox_unavailable" || !strings.Contains(v1Unk, "available:") {
			t.Fatalf("v1 unknown sandbox = %s, meta=%+v", v1Unk, m1Unk)
		}
		v2Unk, m2Unk, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "explore", "sandbox": "missing"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		if m2Unk == nil || m2Unk.OK || m2Unk.Code != "sandbox_unavailable" {
			t.Fatalf("meta = %+v", m2Unk)
		}
		headUnk, _ := parseV2HeadAndBody(t, v2Unk)
		if headUnk["error"] != "sandbox_unavailable" || headUnk["fix"] == nil || headUnk["msg"] != nil {
			t.Fatalf("v2 unknown sandbox head = %v", headUnk)
		}

		// Widening sandbox choice -> Msg + widens (v1 + v2)
		v1WidenChoice, m1WidenChoice, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "explore", "sandbox": "online"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		if m1WidenChoice == nil || m1WidenChoice.V != 1 || m1WidenChoice.OK || m1WidenChoice.Code != "sandbox_unavailable" || !strings.Contains(v1WidenChoice, "widens:") {
			t.Fatalf("v1 widening choice = %s, meta=%+v", v1WidenChoice, m1WidenChoice)
		}
		v2WidenChoice, _, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "explore", "sandbox": "online"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		headWidenChoice, _ := parseV2HeadAndBody(t, v2WidenChoice)
		if headWidenChoice["error"] != "sandbox_unavailable" || headWidenChoice["msg"] == nil || headWidenChoice["widens"] == nil {
			t.Fatalf("v2 widening choice head = %v", headWidenChoice)
		}

		// Agent sandbox_widens caller sandbox -> Msg, StatusForbidden, v1 keeps agent, v2 omits agent
		v1Widens, m1Widens, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "wide"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		if m1Widens == nil || m1Widens.OK || m1Widens.Code != "sandbox_widens" || m1Widens.Status != tools.StatusForbidden || !strings.Contains(v1Widens, "agent: wide") {
			t.Fatalf("v1 sandbox_widens = %s, meta=%+v", v1Widens, m1Widens)
		}
		v2Widens, m2Widens, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "wide"}, tools.ExecutionContext{SessionKey: testSessionKey, Environment: callerEnv})
		if err != nil {
			t.Fatal(err)
		}
		if m2Widens == nil || m2Widens.OK || m2Widens.Code != "sandbox_widens" || m2Widens.Status != tools.StatusForbidden {
			t.Fatalf("v2 sandbox_widens meta = %+v", m2Widens)
		}
		headWidens, _ := parseV2HeadAndBody(t, v2Widens)
		if headWidens["error"] != "sandbox_widens" || headWidens["msg"] == nil || headWidens["agent"] != nil {
			t.Fatalf("v2 sandbox_widens head = %v", headWidens)
		}
	})

	t.Run("invalid_tags_plan_mode_depth_busy_limit_and_cancel", func(t *testing.T) {
		settings := subagentSettings(agentNamed("explore"), writerAgent("coder", "read", "exec"))
		settings.MaxTags = 1
		settings.MaxTagChars = 16
		catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"), writeTool("exec"))

		// invalid_tags
		for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
			out, meta, err := callSubagentCatalog(t, catalog, format, map[string]any{"task": "x", "agent": "explore", "tags": []string{"a", "b"}}, tools.ExecutionContext{SessionKey: testSessionKey})
			if err != nil {
				t.Fatal(err)
			}
			if meta == nil || meta.OK || meta.Code != "invalid_tags" || meta.Status != tools.StatusInvalidInput {
				t.Fatalf("%s invalid_tags meta = %+v", format, meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != "invalid_tags" {
					t.Fatalf("v2 invalid_tags head = %v", head)
				}
			} else if !strings.Contains(out, "error_code: invalid_tags") {
				t.Fatalf("v1 invalid_tags = %s", out)
			}
		}

		// plan_mode (PlanGuarded: true on writer)
		for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
			out, meta, err := callSubagentCatalog(t, catalog, format, map[string]any{"task": "x", "agent": "coder"}, tools.ExecutionContext{SessionKey: testSessionKey, PlanGuarded: true})
			if err != nil {
				t.Fatal(err)
			}
			if meta == nil || meta.OK || meta.Code != tools.PlanModeErrorCode || meta.Status != tools.StatusForbidden {
				t.Fatalf("%s plan_mode meta = %+v", format, meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != tools.PlanModeErrorCode || head["msg"] == nil {
					t.Fatalf("v2 plan_mode head = %v", head)
				}
			} else if !strings.Contains(out, "error_code: plan_mode") {
				t.Fatalf("v1 plan_mode = %s", out)
			}
		}

		// subagent_depth_exceeded (MaxDepth: 1, AgentDepth: 1)
		v1Depth, m1Depth, err := callSubagentCatalog(t, catalog, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "explore"}, tools.ExecutionContext{SessionKey: testSessionKey, AgentDepth: 1})
		if err != nil {
			t.Fatal(err)
		}
		if m1Depth == nil || m1Depth.OK || m1Depth.Code != "subagent_depth_exceeded" || !strings.Contains(v1Depth, "(tools.native.subagent.max_depth)") {
			t.Fatalf("v1 depth = %s, meta=%+v", v1Depth, m1Depth)
		}
		v2Depth, m2Depth, err := callSubagentCatalog(t, catalog, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "explore"}, tools.ExecutionContext{SessionKey: testSessionKey, AgentDepth: 1})
		if err != nil {
			t.Fatal(err)
		}
		if m2Depth == nil || m2Depth.OK || m2Depth.Code != "subagent_depth_exceeded" {
			t.Fatalf("v2 depth meta = %+v", m2Depth)
		}
		headDepth, _ := parseV2HeadAndBody(t, v2Depth)
		if headDepth["error"] != "subagent_depth_exceeded" || headDepth["msg"] != nil {
			t.Fatalf("v2 depth head = %v", headDepth)
		}
		if strings.Contains(v2Depth, "tools.native.subagent.max_depth") {
			t.Fatalf("v2 depth leaked config key:\n%s", v2Depth)
		}

		// subagent_busy (MaxConcurrent: 1, MaxQueued: 0)
		busySettings := subagentSettings(agentNamed("explore"))
		busySettings.MaxConcurrent = 1
		busySettings.MaxQueued = 0
		entered := make(chan struct{})
		releaseBusy := make(chan struct{})
		busyLauncher := &fakeLauncher{run: func(ctx context.Context, _ SubagentRequest) (SubagentResult, error) {
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-releaseBusy:
				return SubagentResult{Text: "done"}, nil
			case <-ctx.Done():
				return SubagentResult{}, ctx.Err()
			}
		}}
		busyCatalog, _ := buildSubagentCatalog(t, busySettings, busyLauncher, readOnlyTool("read"))
		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			_, _, _ = callSubagentCatalog(t, busyCatalog, tools.ResultFormatV2, map[string]any{"task": "hold", "block_ms": 5000}, tools.ExecutionContext{SessionKey: testSessionKey})
		}()
		<-entered
		for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
			out, meta, err := callSubagentCatalog(t, busyCatalog, format, map[string]any{"task": "second", "block_ms": 0}, tools.ExecutionContext{SessionKey: testSessionKey})
			if err != nil {
				t.Fatal(err)
			}
			if meta == nil || meta.OK || meta.Code != "subagent_busy" {
				t.Fatalf("%s busy meta = %+v", format, meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != "subagent_busy" || head["retry"] != true || head["msg"] != nil {
					t.Fatalf("v2 busy head = %v", head)
				}
			} else if !strings.Contains(out, "error_code: subagent_busy") {
				t.Fatalf("v1 busy = %s", out)
			}
		}
		close(releaseBusy)
		<-firstDone

		// subagent_limit_reached (nested child hits MaxRunsPerRoot: 1)
		limitSettings := nestingSettings(nestingAgent("boss", "read", "subagent", "async"), nestingAgent("leaf", "read"))
		limitSettings.MaxRunsPerRoot = 1
		var limitResults [2]struct {
			out  string
			meta *tools.ToolMeta
		}
		limitCatalog, _, _ := nestingFixture(t, limitSettings, map[string]nestedBehaviour{
			"boss": func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
				// First nested call consumes root cap (1); second nested call triggers subagent_limit_reached in v1 & v2.
				_, _, _ = callSubagentCatalog(t, request.Tools, tools.ResultFormatV2, map[string]any{"task": "t1", "agent": "leaf", "block_ms": 0}, request.Execution)
				limitResults[0].out, limitResults[0].meta, _ = callSubagentCatalog(t, request.Tools, tools.ResultFormatV1, map[string]any{"task": "t2", "agent": "leaf", "block_ms": 0}, request.Execution)
				limitResults[1].out, limitResults[1].meta, _ = callSubagentCatalog(t, request.Tools, tools.ResultFormatV2, map[string]any{"task": "t3", "agent": "leaf", "block_ms": 0}, request.Execution)
				return SubagentResult{Text: "boss done"}, nil
			},
			"leaf": holdUntilCancelled(nil),
		})
		_ = subagentCall(t, limitCatalog, `{"task":"run","agent":"boss"}`)
		if limitResults[0].meta == nil || limitResults[0].meta.Code != "subagent_limit_reached" || !strings.Contains(limitResults[0].out, "error_code: subagent_limit_reached") {
			t.Fatalf("v1 limit = %s, meta=%+v", limitResults[0].out, limitResults[0].meta)
		}
		if limitResults[1].meta == nil || limitResults[1].meta.Code != "subagent_limit_reached" {
			t.Fatalf("v2 limit meta = %+v", limitResults[1].meta)
		}
		headLim, _ := parseV2HeadAndBody(t, limitResults[1].out)
		if headLim["error"] != "subagent_limit_reached" || headLim["retry"] != true || headLim["msg"] == nil {
			t.Fatalf("v2 limit head = %v", headLim)
		}

		// ctx.Err() cancellation propagation (writer runs inline and cancels on ctx)
		cancelStarted := make(chan struct{})
		cancelLauncher := &fakeLauncher{run: func(ctx context.Context, _ SubagentRequest) (SubagentResult, error) {
			select {
			case <-cancelStarted:
			default:
				close(cancelStarted)
			}
			<-ctx.Done()
			return SubagentResult{}, ctx.Err()
		}}
		_, cancelTool := buildSubagentCatalog(t, subagentSettings(writerAgent("coder", "read", "exec")), cancelLauncher, readOnlyTool("read"), writeTool("exec"))
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-cancelStarted
			cancel()
		}()
		_, cancelErr := cancelTool.ExecuteResult(ctx, map[string]any{"task": "cancel me", "agent": "coder"}, tools.ExecutionContext{CallID: "c_cancel", SessionKey: testSessionKey, ResultFormat: tools.ResultFormatV2})
		if !errors.Is(cancelErr, context.Canceled) {
			t.Fatalf("cancel error = %v, want context.Canceled", cancelErr)
		}
	})
}

func TestSubagentResultResumeRefusals(t *testing.T) {
	root := t.TempDir()
	catalog, manager := persistedCatalog(t, root, transcribingLauncher(t, root), 10)
	sourceID := finishedSource(t, catalog, manager, testSessionKey)

	// Add a second agent in a fresh catalog over the same root to test resume_agent_mismatch.
	settings2 := subagentSettings(agentNamed("explore"), agentNamed("other"))
	settings2.StorageDir = root
	settings2.PersistRuns = true
	settings2.KeepFinished = 10
	manager2 := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager2.Close() })
	parent2 := withExecutors(t, readOnlyTool("read"))
	tool2, err := newSubagentToolAsync(settings2, parent2, nil, transcribingLauncher(t, root), nil, manager2, newTestAsyncHost(t))
	if err != nil {
		t.Fatal(err)
	}
	catMismatch, err := tools.NewCatalog(append(parent2, tool2))
	if err != nil {
		t.Fatal(err)
	}

	assertRefusal := func(t *testing.T, cat *tools.Catalog, args map[string]any, execCtx tools.ExecutionContext, wantCode string, wantMsg bool) {
		t.Helper()
		v1, m1, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, args, execCtx)
		if err != nil {
			t.Fatal(err)
		}
		if m1 == nil || m1.OK || m1.Code != wantCode || m1.Status != tools.StatusInvalidInput {
			t.Fatalf("v1 %s meta = %+v", wantCode, m1)
		}
		if !strings.Contains(v1, "error_code: "+wantCode) {
			t.Fatalf("v1 %s missing error_code:\n%s", wantCode, v1)
		}

		v2, m2, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, args, execCtx)
		if err != nil {
			t.Fatal(err)
		}
		if m2 == nil || m2.OK || m2.Code != wantCode || m2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 %s meta = %+v", wantCode, m2)
		}
		head, _ := parseV2HeadAndBody(t, v2)
		if head["error"] != wantCode {
			t.Fatalf("v2 %s head = %v", wantCode, head)
		}
		if wantMsg {
			if head["msg"] == nil || head["msg"] == "" {
				t.Fatalf("v2 %s expected msg, got %v", wantCode, head)
			}
		} else if _, has := head["msg"]; has {
			t.Fatalf("v2 %s must omit msg, got %v", wantCode, head)
		}
	}

	t.Run("resume_agent_mismatch", func(t *testing.T) {
		assertRefusal(t, catMismatch, map[string]any{"task": "more", "agent": "other", "resume": sourceID}, tools.ExecutionContext{SessionKey: testSessionKey}, "resume_agent_mismatch", true)
	})

	t.Run("resume_in_child", func(t *testing.T) {
		assertRefusal(t, catalog, map[string]any{"task": "more", "resume": sourceID}, tools.ExecutionContext{SessionKey: testSessionKey, AgentDepth: 1}, "resume_in_child", false)
	})

	t.Run("unknown_run", func(t *testing.T) {
		assertRefusal(t, catalog, map[string]any{"task": "more", "resume": "sub_ffffffff"}, tools.ExecutionContext{SessionKey: testSessionKey}, "unknown_run", false)
	})

	t.Run("resume_active", func(t *testing.T) {
		activeStarted := make(chan struct{})
		releaseActive := make(chan struct{})
		t.Cleanup(func() { close(releaseActive) })
		actRoot := t.TempDir()
		actHost := newShortBlockAsyncHost(t)
		actMgr := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: actRoot, Keep: 10})
		t.Cleanup(func() { _ = actMgr.Close() })
		actSettings := subagentSettings(agentNamed("explore"))
		actSettings.StorageDir = actRoot
		actSettings.PersistRuns = true
		actLauncher := &fakeLauncher{run: func(ctx context.Context, _ SubagentRequest) (SubagentResult, error) {
			select {
			case <-activeStarted:
			default:
				close(activeStarted)
			}
			select {
			case <-releaseActive:
				return SubagentResult{Text: "done"}, nil
			case <-ctx.Done():
				return SubagentResult{}, ctx.Err()
			}
		}}
		actParent := withExecutors(t, readOnlyTool("read"))
		actTool, err := newSubagentToolAsync(actSettings, actParent, nil, actLauncher, nil, actMgr, actHost)
		if err != nil {
			t.Fatal(err)
		}
		actCat := catalogWithAsync(t, actHost, actParent, actTool)
		out := subagentCall(t, actCat, `{"task":"slow","block_ms":0}`)
		<-activeStarted
		activeID := runIDOf(t, out)
		assertRefusal(t, actCat, map[string]any{"task": "more", "resume": activeID}, tools.ExecutionContext{SessionKey: testSessionKey}, "resume_active", false)
	})

	t.Run("resume_lost", func(t *testing.T) {
		lostRoot := t.TempDir()
		host1 := newShortBlockAsyncHost(t)
		mgr1 := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: lostRoot, Keep: 10})
		t.Cleanup(func() { _ = mgr1.Close() })
		s1 := subagentSettings(agentNamed("explore"))
		s1.StorageDir = lostRoot
		s1.PersistRuns = true
		release1 := make(chan struct{})
		t.Cleanup(func() { close(release1) })
		l1 := &fakeLauncher{run: func(ctx context.Context, _ SubagentRequest) (SubagentResult, error) {
			select {
			case <-release1:
				return SubagentResult{Text: "done"}, nil
			case <-ctx.Done():
				return SubagentResult{}, ctx.Err()
			}
		}}
		p1 := withExecutors(t, readOnlyTool("read"))
		t1, err := newSubagentToolAsync(s1, p1, nil, l1, nil, mgr1, host1)
		if err != nil {
			t.Fatal(err)
		}
		c1 := catalogWithAsync(t, host1, p1, t1)
		lostID := runIDOf(t, subagentCall(t, c1, `{"task":"slow","block_ms":0}`))

		cat2, _ := persistedCatalog(t, lostRoot, &fakeLauncher{}, 10)
		assertRefusal(t, cat2, map[string]any{"task": "more", "resume": lostID}, tools.ExecutionContext{SessionKey: testSessionKey}, "resume_lost", false)
	})

	t.Run("resume_unanswered_call", func(t *testing.T) {
		unansRoot := t.TempDir()
		catU, mgrU := persistedCatalog(t, unansRoot, transcribingLauncher(t, unansRoot), 10)
		unansID := finishedSource(t, catU, mgrU, testSessionKey)
		dir := manifestOf(t, unansRoot, unansID).Dir
		openCall := `{"type":"function_call","call_id":"c_open","name":"read","arguments":"{}"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, subagentResumeFile), []byte(openCall), 0o644); err != nil {
			t.Fatal(err)
		}
		assertRefusal(t, catU, map[string]any{"task": "more", "resume": unansID}, tools.ExecutionContext{SessionKey: testSessionKey}, "resume_unanswered_call", false)
	})
}

func TestSubagentResultRemote(t *testing.T) {
	target := remote.Target{Remote: "peer", Session: "main", Profile: "review/reviewer", Agent: "explore"}

	t.Run("renderRemoteOutcome", func(t *testing.T) {
		s := &subagentTool{
			settings: sessionfs.NativeSubagentSettings{ResultMaxBytes: 32},
			remotes:  remoteAgentSettings{timeout: 5000 * time.Millisecond},
		}

		// Finished run with remote_run, resumed_from, config_note, collapsed worktree, cut, tags
		wt := remoteWorktree("peer", []remote.WorktreeLine{
			{Key: "worktree_branch", Value: "jad/rem-1"},
			{Key: "worktree_base", Value: "0123456789abcdef0123456789abcdef"},
			{Key: "worktree_changes", Value: "3 files changed"},
			{Key: "worktree_next", Value: "git merge jad/rem-1"},
			{Key: "worktree_path", Value: "/remote/host/secret/wt"},
		})
		doneOutcome := ProfileMessageOutcome{
			Text:        strings.Repeat("x", 60),
			ResumedFrom: "peer/rr_0000000000000001",
			ConfigNote:  "prompt changed",
			Worktree:    wt,
		}
		resDone := s.renderRemoteOutcome("c_rem", target, "peer/rr_0123456789abcdef", []string{"prod"}, doneOutcome)
		if !resDone.Meta.OK || resDone.Meta.State != subagentRunDone || resDone.Meta.Status != tools.StatusOK {
			t.Fatalf("done meta = %+v", resDone.Meta)
		}
		v1Done, err := tools.Render(tools.ResultFormatV1, "c_rem", resDone)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"agent: remote:peer/main/review/reviewer/explore",
			"remote_run: peer/rr_0123456789abcdef",
			"resumed_from: peer/rr_0000000000000001",
			"config_note: prompt changed",
			`tags: ["prod"]`,
			"truncated: true",
			"worktree_remote: remote peer:",
			"worktree_branch: jad/rem-1",
			"worktree_next: git merge jad/rem-1",
			"worktree_path: /remote/host/secret/wt",
		} {
			if !strings.Contains(v1Done, want) {
				t.Fatalf("v1 done missing %q:\n%s", want, v1Done)
			}
		}
		v2Done, err := tools.Render(tools.ResultFormatV2, "c_rem", resDone)
		if err != nil {
			t.Fatal(err)
		}
		headDone, bodyDone := parseV2HeadAndBody(t, v2Done)
		if headDone["remote_run"] != "peer/rr_0123456789abcdef" || headDone["resumed_from"] != "peer/rr_0000000000000001" ||
			headDone["config_note"] != "prompt changed" || headDone["cut"] != true || len(bodyDone) != 32 {
			t.Fatalf("v2 done head=%v body=%q", headDone, bodyDone)
		}
		wtObj, ok := headDone["worktree"].(map[string]any)
		if !ok || wtObj["remote"] != "peer" || wtObj["branch"] != "jad/rem-1" || wtObj["base"] != "0123456789ab" || wtObj["stat"] != "3 files changed" {
			t.Fatalf("v2 done worktree = %v", headDone["worktree"])
		}
		for _, forbidden := range []string{"agent", "tags", "worktree_next", "git merge", "/remote/host/secret"} {
			if strings.Contains(v2Done, forbidden) {
				t.Fatalf("v2 done leaked %q:\n%s", forbidden, v2Done)
			}
		}

		// Stopped with partial text + cut
		stopOutcome := ProfileMessageOutcome{Err: ErrProfileStopped, Text: strings.Repeat("s", 50), Reason: "cancelled"}
		resStop := s.renderRemoteOutcome("c_rem_stop", target, "peer/rr_0123456789abcdef", nil, stopOutcome)
		if !resStop.Meta.OK || resStop.Meta.State != subagentRunStopped {
			t.Fatalf("stop meta = %+v", resStop.Meta)
		}
		v1Stop, err := tools.Render(tools.ResultFormatV1, "c_rem_stop", resStop)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Stop, "partial: true") || !strings.Contains(v1Stop, "was stopped: cancelled") {
			t.Fatalf("v1 remote stop = %s", v1Stop)
		}
		v2Stop, err := tools.Render(tools.ResultFormatV2, "c_rem_stop", resStop)
		if err != nil {
			t.Fatal(err)
		}
		headStop, bodyStop := parseV2HeadAndBody(t, v2Stop)
		if headStop["state"] != "stopped" || headStop["remote_run"] != "peer/rr_0123456789abcdef" || headStop["cut"] != true || len(bodyStop) != 32 {
			t.Fatalf("v2 stop head=%v body=%q", headStop, bodyStop)
		}

		// Timeout & lost with partial text
		toOutcome := ProfileMessageOutcome{Err: ErrProfileTimeout, Text: strings.Repeat("t", 40)}
		resTo := s.renderRemoteOutcome("c_rem_to", target, "peer/rr_0123456789abcdef", nil, toOutcome)
		if resTo.Meta.OK || resTo.Meta.Code != "subagent_timeout" || resTo.Meta.State != subagentRunTimedOut {
			t.Fatalf("to meta = %+v", resTo.Meta)
		}
		v1To, err := tools.Render(tools.ResultFormatV1, "c_rem_to", resTo)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1To, "error_code: subagent_timeout") || !strings.Contains(v1To, "did not finish within 5000 ms") {
			t.Fatalf("v1 remote timeout = %s", v1To)
		}
		v2To, err := tools.Render(tools.ResultFormatV2, "c_rem_to", resTo)
		if err != nil {
			t.Fatal(err)
		}
		headTo, bodyTo := parseV2HeadAndBody(t, v2To)
		if headTo["error"] != "subagent_timeout" || headTo["retry"] != true || headTo["cut"] != true || len(bodyTo) != 32 {
			t.Fatalf("v2 timeout head=%v body=%q", headTo, bodyTo)
		}

		lostOutcome := ProfileMessageOutcome{Err: ErrRemoteLost, Text: "partial remote"}
		resLost := s.renderRemoteOutcome("c_rem_lost", target, "peer/rr_0123456789abcdef", nil, lostOutcome)
		if resLost.Meta.OK || resLost.Meta.Code != "remote_lost" || resLost.Meta.State != subagentRunLost {
			t.Fatalf("lost meta = %+v", resLost.Meta)
		}
		v1Lost, err := tools.Render(tools.ResultFormatV1, "c_rem_lost", resLost)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Lost, "error_code: remote_lost") || !strings.Contains(v1Lost, "may still be running there") {
			t.Fatalf("v1 remote lost = %s", v1Lost)
		}
		v2Lost, err := tools.Render(tools.ResultFormatV2, "c_rem_lost", resLost)
		if err != nil {
			t.Fatal(err)
		}
		headLost, bodyLost := parseV2HeadAndBody(t, v2Lost)
		if headLost["error"] != "remote_lost" || headLost["retry"] != nil || bodyLost != "partial remote" {
			t.Fatalf("v2 lost head=%v body=%q", headLost, bodyLost)
		}

		// ErrProfileNoAnswer, *ProfileBusyError, *ProfileFailedError, *RemoteFailedError
		for _, tc := range []struct {
			name      string
			err       error
			wantCode  string
			wantRetry bool
			wantMsg   bool
		}{
			{name: "no_answer", err: ErrProfileNoAnswer, wantCode: "subagent_empty_result"},
			{name: "busy", err: &ProfileBusyError{}, wantCode: "subagent_busy", wantRetry: true},
			{name: "profile_failed", err: &ProfileFailedError{Message: "child failed"}, wantCode: "subagent_failed", wantMsg: true},
			{name: "remote_failed", err: &RemoteFailedError{Code: "remote_custom", Message: "bad peer"}, wantCode: "remote_custom", wantMsg: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res := s.renderRemoteOutcome("c_err", target, "peer/rr_0123456789abcdef", nil, ProfileMessageOutcome{Err: tc.err})
				if res.Meta.OK || res.Meta.Code != tc.wantCode {
					t.Fatalf("meta = %+v, want %s", res.Meta, tc.wantCode)
				}
				v1, err := tools.Render(tools.ResultFormatV1, "c_err", res)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(v1, "error_code: "+tc.wantCode) {
					t.Fatalf("v1 %s = %s", tc.name, v1)
				}
				v2, err := tools.Render(tools.ResultFormatV2, "c_err", res)
				if err != nil {
					t.Fatal(err)
				}
				head, _ := parseV2HeadAndBody(t, v2)
				if head["error"] != tc.wantCode {
					t.Fatalf("head = %v", head)
				}
				if tc.wantRetry && head["retry"] != true {
					t.Fatalf("expected retry=true: %v", head)
				}
				if tc.wantMsg && head["msg"] == nil {
					t.Fatalf("expected msg: %v", head)
				}
			})
		}
	})

	t.Run("remote_prestart_refusals_and_refuseRemoteCap", func(t *testing.T) {
		// remote_unavailable (not enabled) omits config key names in v2
		fOff := newRemoteSubagentFixture(t, peerGrant, func(s *sessionfs.NativeSubagentSettings) { s.Remotes = nil })
		catOff, err := tools.NewCatalog([]tools.Tool{fOff.tool})
		if err != nil {
			t.Fatal(err)
		}
		v1Off, _, err := callSubagentCatalog(t, catOff, tools.ResultFormatV1, map[string]any{"task": "x", "agent": remoteAgent}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1Off, "tools.native.subagent.remotes") || !strings.Contains(v1Off, "remote_keys") {
			t.Fatalf("v1 remote_unavailable = %s", v1Off)
		}
		v2Off, m2Off, err := callSubagentCatalog(t, catOff, tools.ResultFormatV2, map[string]any{"task": "x", "agent": remoteAgent}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if m2Off == nil || m2Off.OK || m2Off.Code != "remote_unavailable" {
			t.Fatalf("meta = %+v", m2Off)
		}
		headOff, _ := parseV2HeadAndBody(t, v2Off)
		if headOff["error"] != "remote_unavailable" || headOff["retry"] != nil || headOff["msg"] != nil {
			t.Fatalf("v2 remote_unavailable head = %v", headOff)
		}
		if strings.Contains(v2Off, "tools.native.subagent") || strings.Contains(v2Off, "remote_keys") {
			t.Fatalf("v2 remote_unavailable leaked config keys:\n%s", v2Off)
		}

		// Enabled fixture for unknown_remote, model/sandbox rejected, bad_remote_reference, bad_resume
		f := newRemoteSubagentFixture(t, peerGrant, func(s *sessionfs.NativeSubagentSettings) {
			s.ModelChoice = true
			s.ProfileModels = map[string]string{"fast": "/m/fast.json"}
			s.SandboxChoices = []sessionfs.SandboxChoice{readerChoice()}
			s.SandboxChoice = []string{"reader"}
		})
		cat, err := tools.NewCatalog([]tools.Tool{f.tool})
		if err != nil {
			t.Fatal(err)
		}

		// unknown_remote -> Fix.one_of (v1 + v2)
		v1UnkRem, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "remote:ghost/main/review/reviewer/explore"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1UnkRem, "error_code: unknown_remote") || !strings.Contains(v1UnkRem, "available: peer") {
			t.Fatalf("v1 unknown_remote = %s", v1UnkRem)
		}
		v2UnkRem, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "remote:ghost/main/review/reviewer/explore"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		headUnkRem, _ := parseV2HeadAndBody(t, v2UnkRem)
		if headUnkRem["error"] != "unknown_remote" || headUnkRem["fix"] == nil {
			t.Fatalf("v2 unknown_remote = %v", headUnkRem)
		}

		// remote + model -> model_unavailable + Msg (v1 + v2)
		v1RemModel, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": remoteAgent, "model": "fast"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1RemModel, "error_code: model_unavailable") {
			t.Fatalf("v1 remote model = %s", v1RemModel)
		}
		v2RemModel, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": remoteAgent, "model": "fast"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		headRemModel, _ := parseV2HeadAndBody(t, v2RemModel)
		if headRemModel["error"] != "model_unavailable" || headRemModel["msg"] == nil {
			t.Fatalf("v2 remote model = %v", headRemModel)
		}

		// remote + sandbox -> sandbox_unavailable + Msg (v1 + v2)
		v1RemSandbox, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": remoteAgent, "sandbox": "reader"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1RemSandbox, "error_code: sandbox_unavailable") {
			t.Fatalf("v1 remote sandbox = %s", v1RemSandbox)
		}
		v2RemSandbox, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": remoteAgent, "sandbox": "reader"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		headRemSandbox, _ := parseV2HeadAndBody(t, v2RemSandbox)
		if headRemSandbox["error"] != "sandbox_unavailable" || headRemSandbox["msg"] == nil {
			t.Fatalf("v2 remote sandbox = %v", headRemSandbox)
		}

		// bad_remote_reference -> Msg (v1 + v2)
		v1BadRef, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": "remote:peer/main/review"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1BadRef, "error_code: bad_remote_reference") {
			t.Fatalf("v1 bad_remote_reference = %s", v1BadRef)
		}
		v2BadRef, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": "remote:peer/main/review"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		headBadRef, _ := parseV2HeadAndBody(t, v2BadRef)
		if headBadRef["error"] != "bad_remote_reference" || headBadRef["msg"] == nil {
			t.Fatalf("v2 bad_remote_reference = %v", headBadRef)
		}

		// bad_resume -> Msg (v1 + v2)
		v1BadRes, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "x", "agent": remoteAgent, "resume": "wrong/rr_0123456789abcdef"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(v1BadRes, "error_code: bad_resume") {
			t.Fatalf("v1 bad_resume = %s", v1BadRes)
		}
		v2BadRes, _, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "x", "agent": remoteAgent, "resume": "wrong/rr_0123456789abcdef"}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		headBadRes, _ := parseV2HeadAndBody(t, v2BadRes)
		if headBadRes["error"] != "bad_resume" || headBadRes["msg"] == nil {
			t.Fatalf("v2 bad_resume = %v", headBadRes)
		}

		// refuseRemoteCap: errSubagentDepth, ErrRunTreeParentGone, errSubagentRunLimit
		for _, tc := range []struct {
			name      string
			err       error
			wantCode  string
			wantRetry bool
			wantMsg   bool
		}{
			{name: "depth", err: errSubagentDepth, wantCode: "subagent_depth_exceeded", wantRetry: false, wantMsg: false},
			{name: "parent_gone", err: ErrRunTreeParentGone, wantCode: "subagent_unavailable", wantRetry: false, wantMsg: true},
			{name: "limit", err: ErrRunTreeLimit, wantCode: "subagent_limit_reached", wantRetry: true, wantMsg: true},
		} {
			t.Run("cap_"+tc.name, func(t *testing.T) {
				res := refuseRemoteCap("c_cap", tc.err)
				if res.Meta.OK || res.Meta.Code != tc.wantCode {
					t.Fatalf("meta = %+v, want %s", res.Meta, tc.wantCode)
				}
				v1, err := tools.Render(tools.ResultFormatV1, "c_cap", res)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(v1, "error_code: "+tc.wantCode) {
					t.Fatalf("v1 %s = %s", tc.name, v1)
				}
				v2, err := tools.Render(tools.ResultFormatV2, "c_cap", res)
				if err != nil {
					t.Fatal(err)
				}
				head, _ := parseV2HeadAndBody(t, v2)
				if head["error"] != tc.wantCode {
					t.Fatalf("head = %v", head)
				}
				if tc.wantRetry != (head["retry"] == true) {
					t.Fatalf("retry mismatch: %v", head)
				}
				if tc.wantMsg != (head["msg"] != nil) {
					t.Fatalf("msg mismatch: %v", head)
				}
				if strings.Contains(v2, "tools.native.subagent.max_depth") {
					t.Fatalf("v2 leaked config key: %s", v2)
				}
			})
		}

		// Live remote start with successful answer in both v1 and v2
		go func() {
			f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "remote ok"})
		}()
		v1Live, m1Live, err := callSubagentCatalog(t, cat, tools.ResultFormatV1, map[string]any{"task": "find", "agent": remoteAgent, "block_ms": 5000}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if m1Live == nil || m1Live.V != 1 || !m1Live.OK || m1Live.State != "done" || !strings.Contains(v1Live, "remote ok") {
			t.Fatalf("v1 live remote = %s, meta=%+v", v1Live, m1Live)
		}
		go func() {
			f.peer.backend.run(t, 1).finish(remoteapi.RunResult{State: "done", Text: "remote ok"})
		}()
		v2Live, m2Live, err := callSubagentCatalog(t, cat, tools.ResultFormatV2, map[string]any{"task": "find", "agent": remoteAgent, "block_ms": 5000}, remoteCaller)
		if err != nil {
			t.Fatal(err)
		}
		if m2Live == nil || !m2Live.OK || m2Live.State != "done" {
			t.Fatalf("v2 live remote meta = %+v", m2Live)
		}
		headLive, bodyLive := parseV2HeadAndBody(t, v2Live)
		if headLive["remote_run"] == nil || bodyLive != "remote ok" {
			t.Fatalf("v2 live remote head=%v body=%q", headLive, bodyLive)
		}
	})
}

func TestSubagentResultWrapperComposition(t *testing.T) {
	root := t.TempDir()
	postPayloadPath := filepath.Join(root, "post-subagent.json")
	hooks := eventSettings(
		nil,
		[]sessionfs.ToolEventHook{eventHook("after", "*", `cat > `+postPayloadPath+`; echo hook-note`)},
	)

	reader := agentWithTools("explore", "read")
	writer := writerAgent("coder", "read", "exec")
	settings := subagentSettings(reader, writer)
	launcher := &fakeLauncher{run: func(context.Context, SubagentRequest) (SubagentResult, error) {
		return SubagentResult{Text: "wrapped answer", Rounds: 1, Tokens: 100}, nil
	}}
	parent := withExecutors(t, readOnlyTool("read"), writeTool("exec"))
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })
	host := newTestAsyncHost(t)
	rawTool, err := newSubagentToolAsync(settings, parent, nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}

	cat, err := tools.NewCatalog([]tools.Tool{WithToolEventHooks(rawTool, hooks, "")})
	if err != nil {
		t.Fatal(err)
	}
	planCat, err := cat.PlanMode(nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run("read_only_with_hooks/"+string(format), func(t *testing.T) {
			out, meta, err := callSubagentCatalog(t, planCat, format, map[string]any{"task": "search", "agent": "explore", "block_ms": 5000}, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: testSessionKey})
			if err != nil {
				t.Fatal(err)
			}
			if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.State != "done" {
				t.Fatalf("meta = %+v", meta)
			}
			rawPayload, err := os.ReadFile(postPayloadPath)
			if err != nil {
				t.Fatal(err)
			}
			var payload toolEventPayload
			if err := json.Unmarshal(rawPayload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ResultMeta == nil || !payload.ResultMeta.OK || payload.ResultMeta.Status != tools.StatusOK || payload.ResultMeta.State != "done" {
				t.Fatalf("hook result_meta = %+v", payload.ResultMeta)
			}
			if !strings.Contains(out, "wrapped answer") || !strings.Contains(out, "hook-note") {
				t.Fatalf("%s output missing answer or hook note:\n%s", format, out)
			}
			if format == tools.ResultFormatV2 {
				head, body := parseV2HeadAndBody(t, out)
				if id, _ := head["run"].(string); !strings.HasPrefix(id, "sub_") || !strings.Contains(body, "wrapped answer") || !strings.Contains(body, "hook-note") {
					t.Fatalf("v2 wrapped head=%v body=%q", head, body)
				}
			}
		})

		t.Run("writer_refused_by_plan_mode/"+string(format), func(t *testing.T) {
			out, meta, err := callSubagentCatalog(t, planCat, format, map[string]any{"task": "edit", "agent": "coder"}, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: testSessionKey})
			if err != nil {
				t.Fatal(err)
			}
			if meta == nil || meta.OK || meta.Code != tools.PlanModeErrorCode || meta.Status != tools.StatusForbidden {
				t.Fatalf("plan_mode meta = %+v", meta)
			}
			if format == tools.ResultFormatV2 {
				head, _ := parseV2HeadAndBody(t, out)
				if head["error"] != tools.PlanModeErrorCode || head["msg"] == nil {
					t.Fatalf("v2 plan_mode head = %v", head)
				}
			} else if !strings.Contains(out, "error_code: plan_mode") {
				t.Fatalf("v1 plan_mode = %s", out)
			}
		})
	}
}
