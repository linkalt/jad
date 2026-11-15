package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestSubagentStartPopulatesRunInfoAndClearsRound(t *testing.T) {
	parentDir := t.TempDir()
	layout := &sessionfs.Layout{Workspace: "/work", WorkspaceSetting: "/work/.jad/workspace.json"}
	parentRun := &tools.RunInfo{
		Layout:      layout,
		SessionName: "s1",
		ProfileKey:  "dev/coder",
		MessagesFile: func() string {
			return filepath.Join(parentDir, "messages.jsonl")
		},
		Model: tools.ModelInfo{Alias: "openai/fast@high"},
	}
	parentRound := &tools.RoundInfo{PromptText: "parent prompt"}

	boss := nestingAgent("boss", "read", "subagent")
	boss.SourcePath = "/tools/boss.json"
	boss.DenyTools = []string{"exec"}
	worker := nestingAgent("worker", "read")
	worker.SourcePath = "/agents/worker/agent.json"
	restrictedEmpty := nestingAgent("muted")
	restrictedEmpty.HasTools = true
	restrictedEmpty.Tools = []string{}

	settings := nestingSettings(boss, worker)
	var mu sync.Mutex
	var depth1Req, depth2Req SubagentRequest
	var depth1BeforeDir, depth1AfterDir string
	var depth1BeforeMsg, depth1AfterMsg string

	var catalog *tools.Catalog
	host := newTestAsyncHost(t)
	asyncTool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	parentTools := append(withExecutors(t, readOnlyTool("read")), asyncTool)
	manager := NewSubagentManager()
	t.Cleanup(func() { _ = manager.Close() })

	child1Dir := filepath.Join(t.TempDir(), "run-1")
	child2Dir := filepath.Join(t.TempDir(), "run-2")

	launcher := &fakeLauncher{run: func(ctx context.Context, req SubagentRequest) (SubagentResult, error) {
		switch req.Agent.Name {
		case "boss":
			// Before OnTranscript runs, RunDir() and MessagesPath() must be empty and race-free.
			beforeDir := req.Execution.Run.Subagent.Dir()
			beforeMsg := req.Execution.Run.MessagesPath()

			// Exercise concurrent reads while OnTranscript writes dir.
			var readers sync.WaitGroup
			for range 4 {
				readers.Add(1)
				go func() {
					defer readers.Done()
					_ = req.Execution.Run.Subagent.Dir()
					_ = req.Execution.Run.MessagesPath()
				}()
			}
			req.OnTranscript(child1Dir)
			readers.Wait()

			mu.Lock()
			depth1Req = req
			depth1BeforeDir, depth1BeforeMsg = beforeDir, beforeMsg
			depth1AfterDir = req.Execution.Run.Subagent.Dir()
			depth1AfterMsg = req.Execution.Run.MessagesPath()
			mu.Unlock()

			// Give depth-1 its own Round to verify depth-2 clears it too.
			req.Execution.Round = &tools.RoundInfo{PromptText: "depth-1 prompt"}
			out := childCall(t, ctx, req, "subagent", `{"agent":"worker","task":"leaf"}`)
			return SubagentResult{Text: out}, nil
		case "worker":
			req.OnTranscript(child2Dir)
			mu.Lock()
			depth2Req = req
			mu.Unlock()
			return SubagentResult{Text: "leaf-done"}, nil
		default:
			return SubagentResult{Text: "ok"}, nil
		}
	}}

	tool, err := newSubagentToolAsync(settings, parentTools, nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err = tools.NewCatalog(append(parentTools, tool))
	if err != nil {
		t.Fatal(err)
	}

	parentExec := tools.ExecutionContext{
		CallID:        "call-top",
		WorkspaceRoot: "/work",
		SessionDir:    "/sess",
		SessionKey:    testSessionKey,
		Deny:          []string{"write"},
		Run:           parentRun,
		Round:         parentRound,
	}
	call, _ := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "c1",
		"name":      "subagent",
		"arguments": `{"agent":"boss","task":"delegate"}`,
	})
	if _, err := catalog.ExecuteFunctionCall(context.Background(), call, parentExec); err != nil {
		t.Fatalf("ExecuteFunctionCall: %v", err)
	}

	// Verify depth-1 RunInfo.
	if depth1BeforeDir != "" || depth1BeforeMsg != "" {
		t.Fatalf("before OnTranscript: dir=%q msg=%q, want empty", depth1BeforeDir, depth1BeforeMsg)
	}
	if depth1AfterDir != child1Dir || depth1AfterMsg != filepath.Join(child1Dir, "messages.jsonl") {
		t.Fatalf("after OnTranscript: dir=%q msg=%q", depth1AfterDir, depth1AfterMsg)
	}
	if depth1Req.Execution.Round != nil {
		t.Fatalf("depth-1 Round = %+v, want nil", depth1Req.Execution.Round)
	}
	if depth1Req.Execution.Run == nil || depth1Req.Execution.Run == parentRun {
		t.Fatalf("depth-1 Run was not replaced: %p vs parent %p", depth1Req.Execution.Run, parentRun)
	}
	r1 := depth1Req.Execution.Run
	if r1.Layout != layout || r1.SessionName != "s1" || r1.ProfileKey != "dev/coder" || r1.Model.Alias != "openai/fast@high" {
		t.Fatalf("depth-1 inherited metadata = %+v", r1)
	}
	s1 := r1.Subagent
	if s1 == nil || s1.Name != "boss" || s1.Depth != 1 || s1.RunID == "" || s1.Source != "/tools/boss.json" {
		t.Fatalf("depth-1 Subagent = %+v", s1)
	}
	if s1.ParentRunDir != parentDir {
		t.Fatalf("depth-1 ParentRunDir = %q, want %q", s1.ParentRunDir, parentDir)
	}
	if !slices.Equal(s1.AllowTools, []string{"read", "subagent"}) || !slices.Equal(s1.DenyTools, []string{"exec"}) || !slices.Equal(s1.InheritedDeny, []string{"write"}) {
		t.Fatalf("depth-1 tool lists: allow=%#v deny=%#v inherited=%#v", s1.AllowTools, s1.DenyTools, s1.InheritedDeny)
	}

	// Verify depth-2 RunInfo.
	if depth2Req.Execution.Round != nil {
		t.Fatalf("depth-2 Round = %+v, want nil", depth2Req.Execution.Round)
	}
	if depth2Req.Execution.Run == nil || depth2Req.Execution.Run == r1 {
		t.Fatalf("depth-2 Run was not replaced")
	}
	r2 := depth2Req.Execution.Run
	s2 := r2.Subagent
	if s2 == nil || s2.Name != "worker" || s2.Depth != 2 || s2.RunID == "" || s2.RunID == s1.RunID || s2.Source != "/agents/worker/agent.json" {
		t.Fatalf("depth-2 Subagent = %+v", s2)
	}
	if s2.Dir() != child2Dir || r2.MessagesPath() != filepath.Join(child2Dir, "messages.jsonl") {
		t.Fatalf("depth-2 dir=%q msg=%q", s2.Dir(), r2.MessagesPath())
	}
	if s2.ParentRunDir != child1Dir {
		t.Fatalf("depth-2 ParentRunDir = %q, want depth-1 dir %q", s2.ParentRunDir, child1Dir)
	}
	if !slices.Equal(s2.InheritedDeny, []string{"write", "exec"}) {
		t.Fatalf("depth-2 InheritedDeny = %v, want [write exec]", s2.InheritedDeny)
	}

	// Verify unrestricted vs empty allow list.
	if got := agentAllowTools(agentNamed("open")); got != nil {
		t.Fatalf("unrestricted agent AllowTools = %#v, want nil", got)
	}
	if got := agentAllowTools(restrictedEmpty); got == nil || len(got) != 0 {
		t.Fatalf("empty allow list agent AllowTools = %#v, want non-nil empty slice", got)
	}
}
