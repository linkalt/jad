package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestRunInfoForProfileAndDelegatedRuns(t *testing.T) {
	provider := &recordingProvider{}
	server := httptest.NewServer(provider.handler())
	t.Cleanup(server.Close)

	base := t.TempDir()
	home := filepath.Join(base, "home")
	w := filepath.Join(base, "w")
	put := func(path, text string) { writeWorkspaceTestFile(t, path, text) }

	defs1, _ := json.Marshal([]string{
		subagentSampleTool(t, "async.json"),
		subagentSampleTool(t, "profile_message.json"),
		subagentSampleTool(t, "read_image.json"),
	})
	put(filepath.Join(home, ".jad", "global.json"), `{"schema_version":2,"libraries":{"tool_definition_paths":`+string(defs1)+`}}`)
	put(filepath.Join(home, ".jad", "models", "openai", "default.json"),
		`{"provider":"openai","model":"gpt-test","efforts":["low","high"],"api_key_env":"FIXTURE_KEY","base_url":"`+server.URL+`/v1"}`)
	put(filepath.Join(home, ".jad", "models", "openai", "review.json"),
		`{"provider":"openai","model":"gpt-review","api_key_env":"FIXTURE_KEY","base_url":"`+server.URL+`/v1"}`)
	put(filepath.Join(home, ".jad", "tools", "dev", "base.json"),
		`{"extension":{"read_image":{}},"native":{"async":{},"profile_message":{}}}`)
	put(filepath.Join(home, ".jad", "tools", "review", "only.json"),
		`{"extension":{"read_image":{}}}`)
	put(filepath.Join(w, ".jad", "workspace.json"), `{"schema_version":2}`)
	put(filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1,"settings":{"project_instructions":{"enabled":true}}}`)
	put(filepath.Join(w, "AGENTS.md"), "workspace project instructions")
	put(filepath.Join(w, "doc.md"), "profile prompt doc")
	put(filepath.Join(w, "review-doc.md"), "reviewer prompt doc")

	put(filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{
		"models":["openai/default","profile:openai/fast"],
		"model_default":"profile:openai/fast@high",
		"instructions":"Coder inline instructions.",
		"prompt_documents":["doc.md"],
		"toolset":["dev/base"],
		"tools":{"deny":["read_image"]}
	}`)
	put(pinOwnModel(w, "fast"), `{"based_on":"global:openai/default","set":{"request":{"temperature":0.2}}}`)

	put(filepath.Join(w, ".jad", "profiles", "review", "reviewer.json"), `{
		"models":["openai/review"],
		"model_default":"openai/review",
		"instructions":"Reviewer inline instructions.",
		"prompt_documents":["review-doc.md"],
		"toolset":["review/only"]
	}`)

	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir: w,
		GlobalDir:  filepath.Join(home, ".jad"),
		Environment: map[string]string{
			"JAD_API_TOKEN": integrationAPIToken,
			"HOME":          home,
			"FIXTURE_KEY":   "fixture-key",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)

	var mu sync.Mutex
	var observed []tools.ExecutionContext
	service.resolver.onToolExecution = func(exec tools.ExecutionContext) {
		mu.Lock()
		observed = append(observed, exec)
		mu.Unlock()
	}

	// 1. User's profile run.
	resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolved.Runner.Run(context.Background(), json.RawMessage(`"hello"`), session.RunOptions{}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(observed) != 1 {
		mu.Unlock()
		t.Fatalf("observed = %d executions, want 1", len(observed))
	}
	profileExec := observed[0]
	mu.Unlock()

	run := profileExec.Run
	if run == nil {
		t.Fatal("profile RunInfo is nil")
	}
	if profileExec.Round != nil {
		t.Fatalf("initial Round = %+v, want nil", profileExec.Round)
	}
	if run.Subagent != nil {
		t.Fatalf("profile Subagent = %+v, want nil", run.Subagent)
	}
	if run.Layout == nil || run.Layout.Workspace != w || run.Layout.WorkspaceSetting != filepath.Join(w, ".jad", "workspace.json") {
		t.Fatalf("profile Layout = %+v", run.Layout)
	}
	if run.Config == nil || run.Config.Profile != "dev/coder" || run.Config.Model.APIKeyEnv != "FIXTURE_KEY" {
		t.Fatalf("profile Config = %+v", run.Config)
	}
	if run.SessionName != "s1" || run.ProfileKey != "dev/coder" {
		t.Fatalf("SessionName=%q ProfileKey=%q", run.SessionName, run.ProfileKey)
	}
	wantMessages := filepath.Join(w, ".jad", "state", "s1", "dev", "coder", "messages.jsonl")
	if run.MessagesPath() != wantMessages {
		t.Fatalf("MessagesPath = %q, want %q", run.MessagesPath(), wantMessages)
	}
	if run.Model.Alias != "openai/fast@high" ||
		run.Model.File != pinOwnModel(w, "fast") ||
		run.Model.BaseFile != filepath.Join(home, ".jad", "models", "openai", "default.json") ||
		run.Model.Effort != "high" ||
		run.Model.Resolved.Name != "gpt-test" {
		t.Fatalf("profile Model = %+v", run.Model)
	}
	wantToolset := filepath.Join(home, ".jad", "tools", "dev", "base.json")
	if len(run.Toolsets) != 1 || run.Toolsets[0] != (tools.ToolsetRef{ID: "dev/base", File: wantToolset}) {
		t.Fatalf("profile Toolsets = %+v, want %q", run.Toolsets, wantToolset)
	}
	wantPrompts := []string{filepath.Join(w, "doc.md"), filepath.Join(w, "AGENTS.md")}
	if !slices.Equal(run.PromptFiles, wantPrompts) {
		t.Fatalf("profile PromptFiles = %v, want %v", run.PromptFiles, wantPrompts)
	}
	if run.Instructions != "Coder inline instructions." {
		t.Fatalf("profile Instructions = %q", run.Instructions)
	}

	// 2. Profile run with an explicit requested model override.
	override, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", "openai/default@low")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := override.Runner.Run(context.Background(), json.RawMessage(`"override"`), session.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(observed) != 2 {
		mu.Unlock()
		t.Fatalf("observed = %d executions, want 2", len(observed))
	}
	overrideRun := observed[1].Run
	mu.Unlock()
	if overrideRun.Model.Alias != "openai/default@low" ||
		overrideRun.Model.File != filepath.Join(home, ".jad", "models", "openai", "default.json") ||
		overrideRun.Model.BaseFile != "" ||
		overrideRun.Model.Effort != "low" {
		t.Fatalf("override Model = %+v", overrideRun.Model)
	}

	// 3. Delegated profile run via profile_message.
	messenger := profileMessenger{resolver: service.resolver}
	callerCtx := context.WithValue(context.Background(), callerMessagesPathKey{}, wantMessages)
	if _, err := messenger.Message(callerCtx, resolved.Reference+"\x00dev/coder", "review/reviewer", "please review", 0, false); err != nil {
		t.Fatalf("profile_message: %v", err)
	}

	mu.Lock()
	if len(observed) != 3 {
		mu.Unlock()
		t.Fatalf("observed = %d executions, want 3", len(observed))
	}
	delegatedExec := observed[2]
	mu.Unlock()

	dRun := delegatedExec.Run
	if dRun == nil || dRun == run {
		t.Fatalf("delegated RunInfo = %p (parent %p), want distinct non-nil", dRun, run)
	}
	if dRun.Subagent != nil {
		t.Fatalf("delegated Subagent = %+v, want nil", dRun.Subagent)
	}
	if dRun.ProfileKey != "review/reviewer" || dRun.SessionName != "s1" {
		t.Fatalf("delegated ProfileKey=%q SessionName=%q", dRun.ProfileKey, dRun.SessionName)
	}
	wantReviewerMessages := filepath.Join(w, ".jad", "state", "s1", "review", "reviewer", "messages.jsonl")
	if dRun.MessagesPath() != wantReviewerMessages {
		t.Fatalf("delegated MessagesPath = %q, want %q", dRun.MessagesPath(), wantReviewerMessages)
	}
	if dRun.Model.Alias != "openai/review" || dRun.Model.File != filepath.Join(home, ".jad", "models", "openai", "review.json") || dRun.Model.BaseFile != "" {
		t.Fatalf("delegated Model = %+v", dRun.Model)
	}
	if dRun.Instructions != "Reviewer inline instructions." {
		t.Fatalf("delegated Instructions = %q", dRun.Instructions)
	}
	wantRevPrompts := []string{filepath.Join(w, "review-doc.md"), filepath.Join(w, "AGENTS.md")}
	if !slices.Equal(dRun.PromptFiles, wantRevPrompts) {
		t.Fatalf("delegated PromptFiles = %v, want %v", dRun.PromptFiles, wantRevPrompts)
	}
	wantRevToolset := filepath.Join(home, ".jad", "tools", "review", "only.json")
	if len(dRun.Toolsets) != 1 || dRun.Toolsets[0] != (tools.ToolsetRef{ID: "review/only", File: wantRevToolset}) {
		t.Fatalf("delegated Toolsets = %+v", dRun.Toolsets)
	}
}

func TestRunInfoForDepth1Depth2AndRemoteSubagents(t *testing.T) {
	p := &subagentProvider{
		parentFirstCall: [2]string{"subagent", `{"agent":"boss","task":"depth1"}`},
		childFirstCall:  [2]string{"subagent", `{"agent":"worker","task":"depth2"}`},
		leafFirstCall:   [2]string{"read_image", `{"path":"missing.png"}`},
		childAnswer:     "all done",
	}
	server := httptest.NewServer(p.handler(t))
	t.Cleanup(server.Close)

	base := t.TempDir()
	home := filepath.Join(base, "home")
	w := filepath.Join(base, "w")
	put := func(path, text string) { writeWorkspaceTestFile(t, path, text) }

	defs2, _ := json.Marshal([]string{
		subagentSampleTool(t, "async.json"),
		subagentSampleTool(t, "read_image.json"),
		subagentSampleTool(t, "subagent.json"),
		subagentSampleTool(t, "skill.json"),
	})
	put(filepath.Join(home, ".jad", "global.json"), `{"schema_version":2,"libraries":{"tool_definition_paths":`+string(defs2)+`}}`)
	put(filepath.Join(home, ".jad", "models", "openai", "default.json"),
		`{"provider":"openai","model":"parent-model","api_key_env":"FIXTURE_KEY","base_url":"`+server.URL+`/v1"}`)
	put(filepath.Join(home, ".jad", "models", "openai", "boss.json"),
		`{"provider":"openai","model":"child-model","efforts":["low","high"],"api_key_env":"FIXTURE_KEY","base_url":"`+server.URL+`/v1"}`)
	put(filepath.Join(home, ".jad", "tools", "agent", "tools.json"),
		`{"extension":{"read_image":{}}}`)
	put(filepath.Join(w, "boss-doc.md"), "boss prompt doc")
	put(filepath.Join(w, ".jad", "agents", "worker", "agent.json"),
		`{"schema_version":1,"description":"leaf worker","model":"openai/boss@low","tools":["read_image"]}`)

	toolsetPath := filepath.Join(home, ".jad", "tools", "dev", "sub.json")
	put(toolsetPath, `{
		"extension":{"read_image":{},"skill":{}},
		"native":{
			"async":{},
			"subagent":{
				"max_depth":2,
				"agents_dir":[`+mustJSONString(filepath.Join(w, ".jad", "agents"))+`],
				"agents":{
					"boss":{
						"description":"mid-level",
						"model":"openai/boss@high",
						"toolset":["agent/tools"],
						"instructions":"Boss instructions.",
						"prompt_documents":[`+mustJSONString(filepath.Join(w, "boss-doc.md"))+`],
						"tools":{"allow":["read_image","subagent"],"deny":["async"]}
					}
				}
			}
		}
	}`)

	put(filepath.Join(w, ".jad", "workspace.json"), `{"schema_version":2}`)
	put(filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1}`)
	put(filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{
		"models":["openai/default"],
		"model_default":"openai/default",
		"toolset":["dev/sub"],
		"tools":{"deny":["skill"]}
	}`)

	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir: w,
		GlobalDir:  filepath.Join(home, ".jad"),
		Environment: map[string]string{
			"JAD_API_TOKEN": integrationAPIToken,
			"HOME":          home,
			"FIXTURE_KEY":   "fixture-key",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)

	var mu sync.Mutex
	var observed []tools.ExecutionContext
	service.resolver.onToolExecution = func(exec tools.ExecutionContext) {
		mu.Lock()
		observed = append(observed, exec)
		mu.Unlock()
	}

	resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolved.Runner.Run(context.Background(), json.RawMessage(`"start nested"`), session.RunOptions{}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(observed) != 3 {
		mu.Unlock()
		t.Fatalf("observed = %d executions, want 3 (profile, depth-1, depth-2)", len(observed))
	}
	profileExec, depth1Exec, depth2Exec := observed[0], observed[1], observed[2]
	mu.Unlock()

	if profileExec.Run == nil || profileExec.Run.Subagent != nil {
		t.Fatalf("profileExec Run = %+v", profileExec.Run)
	}
	// Depth 1 assertions.
	r1 := depth1Exec.Run
	if r1 == nil || r1 == profileExec.Run || depth1Exec.Round != nil {
		t.Fatalf("depth-1 Run=%p (parent=%p) Round=%+v", r1, profileExec.Run, depth1Exec.Round)
	}
	if r1.Layout == nil || r1.Layout.Workspace != w {
		t.Fatalf("depth-1 Layout = %+v", r1.Layout)
	}
	if r1.Config == nil || r1.Config.Model.Effort != "high" {
		t.Fatalf("depth-1 Config = %+v", r1.Config)
	}
	if r1.Model.Alias != "openai/boss@high" ||
		r1.Model.File != filepath.Join(home, ".jad", "models", "openai", "boss.json") ||
		r1.Model.Effort != "high" ||
		r1.Model.Resolved.Name != "child-model" {
		t.Fatalf("depth-1 Model = %+v", r1.Model)
	}
	wantAgentToolset := filepath.Join(home, ".jad", "tools", "agent", "tools.json")
	if len(r1.Toolsets) != 1 || r1.Toolsets[0] != (tools.ToolsetRef{ID: "agent/tools", File: wantAgentToolset}) {
		t.Fatalf("depth-1 Toolsets = %+v, want %q", r1.Toolsets, wantAgentToolset)
	}
	if !slices.Equal(r1.PromptFiles, []string{filepath.Join(w, "boss-doc.md")}) || r1.Instructions != "Boss instructions." {
		t.Fatalf("depth-1 prompt files=%v instructions=%q", r1.PromptFiles, r1.Instructions)
	}
	s1 := r1.Subagent
	if s1 == nil || s1.Name != "boss" || s1.Depth != 1 || s1.RunID == "" || s1.Source != toolsetPath {
		t.Fatalf("depth-1 Subagent = %+v", s1)
	}
	if s1.Dir() == "" || r1.MessagesPath() != filepath.Join(s1.Dir(), "messages.jsonl") {
		t.Fatalf("depth-1 dir=%q msg=%q", s1.Dir(), r1.MessagesPath())
	}
	if s1.ParentRunDir != filepath.Dir(profileExec.Run.MessagesPath()) {
		t.Fatalf("depth-1 ParentRunDir = %q, want %q", s1.ParentRunDir, filepath.Dir(profileExec.Run.MessagesPath()))
	}
	if !slices.Equal(s1.AllowTools, []string{"read_image", "subagent"}) ||
		!slices.Equal(s1.DenyTools, []string{"async"}) ||
		!slices.Equal(s1.InheritedDeny, []string{"skill"}) {
		t.Fatalf("depth-1 tools allow=%v deny=%v inherited=%v", s1.AllowTools, s1.DenyTools, s1.InheritedDeny)
	}

	// Depth 2 assertions.
	r2 := depth2Exec.Run
	if r2 == nil || r2 == r1 || depth2Exec.Round != nil {
		t.Fatalf("depth-2 Run=%p (d1=%p) Round=%+v", r2, r1, depth2Exec.Round)
	}
	if r2.Model.Alias != "openai/boss@low" || r2.Model.Effort != "low" {
		t.Fatalf("depth-2 Model = %+v", r2.Model)
	}
	s2 := r2.Subagent
	workerSource := filepath.Join(w, ".jad", "agents", "worker", "agent.json")
	if s2 == nil || s2.Name != "worker" || s2.Depth != 2 || s2.RunID == "" || s2.RunID == s1.RunID || s2.Source != workerSource {
		t.Fatalf("depth-2 Subagent = %+v", s2)
	}
	if s2.Dir() == "" || s2.Dir() == s1.Dir() || r2.MessagesPath() != filepath.Join(s2.Dir(), "messages.jsonl") {
		t.Fatalf("depth-2 dir=%q msg=%q", s2.Dir(), r2.MessagesPath())
	}
	if s2.ParentRunDir != s1.Dir() {
		t.Fatalf("depth-2 ParentRunDir = %q, want depth-1 dir %q", s2.ParentRunDir, s1.Dir())
	}
	if !slices.Equal(s2.AllowTools, []string{"read_image"}) || !slices.Equal(s2.InheritedDeny, []string{"skill", "async"}) {
		t.Fatalf("depth-2 tools allow=%v inherited=%v", s2.AllowTools, s2.InheritedDeny)
	}

	// Remote StartSubagent builds RunInfo on the executing server.
	mu.Lock()
	observed = nil
	mu.Unlock()
	openToRemotes(t, service.resolver.currentRoots())
	backend := remoteBackend{resolver: service.resolver, runTimeout: time.Minute, runs: newRemoteRunIndex()}
	remoteRun, err := backend.StartSubagent(context.Background(), remoteapi.SubagentRequest{
		Session: "s1",
		Profile: "dev/coder",
		Agent:   "worker",
		Task:    "remote task",
		RunID:   "rr_info",
		Caller:  "remote:peer",
	})
	if err != nil {
		t.Fatalf("StartSubagent: %v", err)
	}
	select {
	case <-remoteRun.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("remote subagent did not finish")
	}
	mu.Lock()
	if len(observed) != 1 {
		mu.Unlock()
		t.Fatalf("remote StartSubagent observed = %d executions, want 1", len(observed))
	}
	remoteExec := observed[0]
	mu.Unlock()
	if remoteExec.Run == nil || remoteExec.Run.Layout == nil || remoteExec.Run.Layout.Workspace != w {
		t.Fatalf("remote RunInfo Layout = %+v", remoteExec.Run)
	}
	if remoteExec.Run.Subagent == nil || remoteExec.Run.Subagent.Depth != 1 || remoteExec.Run.Subagent.Dir() == "" {
		t.Fatalf("remote Subagent = %+v", remoteExec.Run.Subagent)
	}
	if remoteExec.Run.Subagent.ParentRunDir != filepath.Dir(profileExec.Run.MessagesPath()) {
		t.Fatalf("remote ParentRunDir = %q, want %q", remoteExec.Run.Subagent.ParentRunDir, filepath.Dir(profileExec.Run.MessagesPath()))
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
