package execenv

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestSubagentProviderProfileRunOmitsSection(t *testing.T) {
	b := buildAndWrite(t, Source{Run: profileRun()}, []Provider{subagentProvider{}}, profileExist)
	if b.hasSection("subagent") {
		t.Fatalf("profile run should omit subagent section, got %v", b.manifest["subagent"])
	}
	wantUnset(t, b.env,
		"JAD_SUBAGENT_SOURCE", "JAD_SUBAGENT_RUN_DIR", "JAD_SUBAGENT_FILE", "JAD_SUBAGENT_DEPTH", "JAD_PARENT_RUN_DIR")
}

func TestSubagentProviderNamedInlineAndNested(t *testing.T) {
	subSecret := "sk-subagent-secret-987654"

	t.Run("named folder subagent", func(t *testing.T) {
		agent := &sessionfs.NativeSubagentAgent{
			Name:                    "reviewer",
			Description:             "Reviews diffs",
			Model:                   "openai/gpt",
			ModelPath:               "/g/models/openai/gpt.json",
			ReasoningEffort:         "high",
			Instructions:            "https://user:" + subSecret + "@example.com/hook",
			PromptDocuments:         []string{"/w/.jad/prompts/review.md"},
			Dir:                     "/w/.jad/agents/reviewer",
			SourcePath:              "/w/.jad/agents/reviewer",
			Tools:                   []string{"read", "grep"},
			HasTools:                true,
			DenyTools:               []string{"exec"},
			ToolsObject:             true,
			Toolset:                 []string{"dev/review"},
			MaxToolRounds:           12,
			MaxRunTokens:            4000,
			TimeoutMS:               30000,
			AutoCompaction:          true,
			HasAutoCompaction:       true,
			HasOverflowCompaction:   true,
			CompactionTriggerTokens: 2000,
			Isolation:               "worktree",
			IsolationBase:           "working",
			IsolationMaterialize:    "overlay",
			IsolationShare:          []string{"node_modules"},
			Sandbox: &sessionfs.SandboxSettings{
				Backend:       "bwrap",
				ReadPaths:     []string{"/w"},
				WritablePaths: []string{"/tmp/sub"},
				Command:       []string{"env", "SECRET=" + subSecret},
			},
			NoChangeTools:    true,
			NoProfileMessage: true,
		}
		run := &tools.RunInfo{
			Subagent: &tools.SubagentRunInfo{
				Name:          "reviewer",
				RunID:         "sub_00000042",
				Depth:         1,
				Source:        "/w/.jad/agents/reviewer",
				RunDir:        func() string { return "/w/.jad/sessions/p/.subagents/sub_42" },
				ParentRunDir:  "/w/.jad/sessions/p",
				Agent:         agent,
				AllowTools:    []string{"read", "grep"},
				DenyTools:     []string{"exec"},
				InheritedDeny: []string{"tool_smith"},
			},
		}
		exist := []string{"/w/.jad/agents/reviewer", "/w/.jad/sessions/p/.subagents/sub_42", "/w/.jad/sessions/p"}
		b := buildAndWrite(t, Source{Run: run, AgentDepth: 1, Secrets: []string{subSecret}}, []Provider{subagentProvider{}}, exist)

		wantEnv(t, b.env, "JAD_SUBAGENT_SOURCE", "/w/.jad/agents/reviewer")
		wantEnv(t, b.env, "JAD_SUBAGENT_RUN_DIR", "/w/.jad/sessions/p/.subagents/sub_42")
		wantEnv(t, b.env, "JAD_SUBAGENT_FILE", filepath.Join(b.dir, "subagent.json"))
		wantEnv(t, b.env, "JAD_SUBAGENT_DEPTH", "1")
		wantEnv(t, b.env, "JAD_PARENT_RUN_DIR", "/w/.jad/sessions/p")

		sec := b.section(t, "subagent")
		if sec["name"] != "reviewer" || sec["id"] != "sub_00000042" || sec["depth"] != float64(1) {
			t.Fatalf("subagent metadata = %v", sec)
		}
		if sec["snapshot"] != filepath.Join(b.dir, "subagent.json") {
			t.Fatalf("snapshot = %v", sec["snapshot"])
		}
		if got := pathEntry(t, sec, "source"); got.Path != "/w/.jad/agents/reviewer" || !got.Readable {
			t.Fatalf("source = %+v", got)
		}
		if got := pathEntry(t, sec, "run_dir"); got.Path != "/w/.jad/sessions/p/.subagents/sub_42" || !got.Readable {
			t.Fatalf("run_dir = %+v", got)
		}
		if got := pathEntry(t, sec, "parent_run_dir"); got.Path != "/w/.jad/sessions/p" || !got.Readable {
			t.Fatalf("parent_run_dir = %+v", got)
		}
		toolsEntry := sec["tools"].(map[string]any)
		if !reflect.DeepEqual(toolsEntry["allow"], []any{"read", "grep"}) ||
			!reflect.DeepEqual(toolsEntry["deny"], []any{"exec"}) ||
			!reflect.DeepEqual(toolsEntry["inherited_deny"], []any{"tool_smith"}) {
			t.Fatalf("tools manifest = %v", toolsEntry)
		}

		snapBytes := mustReadFile(t, filepath.Join(b.dir, "subagent.json"))
		snapText := string(snapBytes)
		if strings.Contains(snapText, subSecret) || strings.Contains(snapText, "user:") {
			t.Fatalf("subagent.json leaked secret/userinfo: %s", snapText)
		}
		var snap map[string]any
		if err := json.Unmarshal(snapBytes, &snap); err != nil {
			t.Fatalf("Unmarshal(subagent.json): %v", err)
		}
		if snap["description"] != "Reviews diffs" || snap["isolation"] != "worktree" || snap["max_tool_rounds"] != float64(12) {
			t.Fatalf("subagent.json fields = %v", snap)
		}
		if got, ok := snap["overflow_compaction"]; !ok || got != false {
			t.Fatalf("subagent.json overflow_compaction = %v (present %v), want false", got, ok)
		}
	})

	t.Run("inline agent and nested depth 2 with empty allow list", func(t *testing.T) {
		agent := &sessionfs.NativeSubagentAgent{
			Name:       "inline-child",
			SourcePath: "/w/.jad/tools/custom.json",
			Tools:      []string{},
			HasTools:   true,
		}
		run := &tools.RunInfo{
			Subagent: &tools.SubagentRunInfo{
				Name:          "inline-child",
				RunID:         "sub_nested",
				Depth:         2,
				Source:        "/w/.jad/tools/custom.json",
				RunDir:        func() string { return "/w/.jad/sessions/p/.subagents/sub_nested" },
				ParentRunDir:  "/w/.jad/sessions/p/.subagents/sub_parent",
				Agent:         agent,
				AllowTools:    []string{},
				InheritedDeny: []string{"exec"},
			},
		}
		exist := []string{"/w/.jad/tools/custom.json", "/w/.jad/sessions/p/.subagents/sub_nested", "/w/.jad/sessions/p/.subagents/sub_parent"}
		b := buildAndWrite(t, Source{Run: run, AgentDepth: 2}, []Provider{subagentProvider{}}, exist)

		wantEnv(t, b.env, "JAD_SUBAGENT_SOURCE", "/w/.jad/tools/custom.json")
		wantEnv(t, b.env, "JAD_SUBAGENT_DEPTH", "2")
		wantEnv(t, b.env, "JAD_PARENT_RUN_DIR", "/w/.jad/sessions/p/.subagents/sub_parent")

		sec := b.section(t, "subagent")
		toolsEntry := sec["tools"].(map[string]any)
		allow, hasAllow := toolsEntry["allow"].([]any)
		if !hasAllow || len(allow) != 0 {
			t.Fatalf("present-empty allow list was dropped or wrong: %v", toolsEntry)
		}
		if !reflect.DeepEqual(toolsEntry["inherited_deny"], []any{"exec"}) {
			t.Fatalf("inherited_deny = %v", toolsEntry["inherited_deny"])
		}

		var snap map[string]any
		if err := json.Unmarshal(mustReadFile(t, filepath.Join(b.dir, "subagent.json")), &snap); err != nil {
			t.Fatal(err)
		}
		snapTools := snap["tools"].(map[string]any)
		snapAllow, hasSnapAllow := snapTools["allow"].([]any)
		if !hasSnapAllow || len(snapAllow) != 0 {
			t.Fatalf("subagent.json dropped present-empty allow list: %v", snapTools)
		}
	})

	t.Run("unreadable and missing paths keep id and name", func(t *testing.T) {
		run := &tools.RunInfo{
			Subagent: &tools.SubagentRunInfo{
				Name:         "reviewer",
				RunID:        "sub_99",
				Depth:        1,
				Source:       "/secret/agent",
				RunDir:       func() string { return "" }, // folder not made yet
				ParentRunDir: "/secret/parent",
			},
		}
		b := buildAndWrite(t, Source{Run: run, AgentDepth: 1}, []Provider{subagentProvider{}},
			[]string{"/secret/agent", "/secret/parent"}, "/secret/agent", "/secret/parent")
		wantUnset(t, b.env, "JAD_SUBAGENT_SOURCE", "JAD_SUBAGENT_RUN_DIR", "JAD_SUBAGENT_FILE", "JAD_PARENT_RUN_DIR")
		wantEnv(t, b.env, "JAD_SUBAGENT_DEPTH", "1")
		sec := b.section(t, "subagent")
		if sec["id"] != "sub_99" || sec["name"] != "reviewer" {
			t.Fatalf("manifest missing id/name when paths unreadable: %v", sec)
		}
		if got := pathEntry(t, sec, "source"); got.Readable {
			t.Fatalf("source should be marked unreadable: %+v", got)
		}
		if got := pathEntry(t, sec, "parent_run_dir"); got.Readable {
			t.Fatalf("parent_run_dir should be marked unreadable: %+v", got)
		}
		if _, hasRunDir := sec["run_dir"]; hasRunDir {
			t.Fatalf("missing run_dir should be absent from manifest: %v", sec["run_dir"])
		}
	})
}

func TestModelProviderPrimaryOwnModelAndFallback(t *testing.T) {
	apiSecret := "sk-live-model-secret-value-999"

	primary := tools.ModelInfo{
		Alias:    "mine/tutapaka@high",
		File:     "/w/.jad/models/mine/tutapaka.json",
		BaseFile: "/g/models/openai/gpt-5.json",
		Effort:   "high",
		Resolved: sessionfs.Model{
			Provider:         "openai",
			Name:             "gpt-5.4",
			API:              "responses",
			BaseURL:          "https://user:pass@api.example.com/v1?api_key=" + apiSecret,
			APIKeyEnv:        "MY_OPENAI_KEY",
			Request:          json.RawMessage(`{"reasoning":{"effort":"high"},"headers":{"Authorization":"Bearer ` + apiSecret + `"}}`),
			Efforts:          []string{"low", "medium", "high"},
			Effort:           "high",
			HostedTools:      []json.RawMessage{json.RawMessage(`{"type":"web_search"}`)},
			ProtocolSettings: json.RawMessage(`{"env":{"TOKEN":"` + apiSecret + `"}}`),
			PromptCacheKey:   "session",
			Pricing:          &sessionfs.ModelPricing{InputPerMTok: 2.5, OutputPerMTok: 10},
		},
	}

	t.Run("primary own model with base and nil round", func(t *testing.T) {
		run := &tools.RunInfo{Model: primary}
		exist := []string{primary.File, primary.BaseFile}
		b := buildAndWrite(t, Source{Run: run, Round: nil, Secrets: []string{apiSecret}}, []Provider{modelProvider{}}, exist)

		wantEnv(t, b.env, "JAD_MODEL_FILE", primary.File)
		wantEnv(t, b.env, "JAD_MODEL_BASE_FILE", primary.BaseFile)
		wantEnv(t, b.env, "JAD_MODEL_RESOLVED_FILE", filepath.Join(b.dir, "model.json"))
		wantEnv(t, b.env, "JAD_REASONING_EFFORT", "high")
		wantUnset(t, b.env, "JAD_MODEL_CONFIGURED_FILE")

		sec := b.section(t, "model")
		if sec["alias"] != "mine/tutapaka@high" || sec["effort"] != "high" || sec["fallback"] != false {
			t.Fatalf("model manifest = %v", sec)
		}
		if _, hasConfigured := sec["configured"]; hasConfigured {
			t.Fatalf("configured should be absent when primary answered: %v", sec["configured"])
		}
		if got := pathEntry(t, sec, "base_file"); got.Path != primary.BaseFile || !got.Readable {
			t.Fatalf("base_file = %+v", got)
		}

		raw := mustReadFile(t, filepath.Join(b.dir, "model.json"))
		text := string(raw)
		for _, forbidden := range []string{apiSecret, "user:pass", "pass@"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("model.json leaked %q: %s", forbidden, text)
			}
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatalf("Unmarshal(model.json): %v", err)
		}
		if snap["api_key_env"] != "MY_OPENAI_KEY" {
			t.Fatalf("api_key_env = %v, want MY_OPENAI_KEY", snap["api_key_env"])
		}
		if snap["provider"] != "openai" || snap["model"] != "gpt-5.4" || snap["effort"] != "high" {
			t.Fatalf("model.json fields = %v", snap)
		}
		if snap["base_url"] != "https://api.example.com/v1?api_key=<redacted>" {
			t.Fatalf("base_url = %v", snap["base_url"])
		}
	})

	t.Run("primary answered explicitly (Round.Answer nil)", func(t *testing.T) {
		run := &tools.RunInfo{Model: primary}
		exist := []string{primary.File, primary.BaseFile}
		b := buildAndWrite(t, Source{Run: run, Round: &tools.RoundInfo{Answer: nil}}, []Provider{modelProvider{}}, exist)
		wantEnv(t, b.env, "JAD_MODEL_FILE", primary.File)
		wantUnset(t, b.env, "JAD_MODEL_CONFIGURED_FILE")
		if b.section(t, "model")["fallback"] != false {
			t.Fatalf("expected fallback=false")
		}
	})

	t.Run("fallback model answered", func(t *testing.T) {
		fb := tools.ModelInfo{
			Alias: "backup/claude@low",
			File:  "/g/models/anthropic/claude.json",
			Resolved: sessionfs.Model{
				Provider:  "anthropic",
				Name:      "claude-sonnet",
				API:       "anthropic_messages",
				APIKeyEnv: "ANTHROPIC_API_KEY",
			},
		}
		run := &tools.RunInfo{Model: primary}
		exist := []string{primary.File, primary.BaseFile, fb.File}
		b := buildAndWrite(t, Source{Run: run, Round: &tools.RoundInfo{Answer: &fb}}, []Provider{modelProvider{}}, exist)

		wantEnv(t, b.env, "JAD_MODEL_FILE", fb.File)
		wantEnv(t, b.env, "JAD_MODEL_CONFIGURED_FILE", primary.File)
		wantUnset(t, b.env, "JAD_MODEL_BASE_FILE", "JAD_REASONING_EFFORT")

		sec := b.section(t, "model")
		if sec["alias"] != "backup/claude@low" || sec["fallback"] != true {
			t.Fatalf("fallback model manifest = %v", sec)
		}
		conf := sec["configured"].(map[string]any)
		if conf["alias"] != "mine/tutapaka@high" {
			t.Fatalf("configured alias = %v", conf["alias"])
		}
		if got := pathEntry(t, conf, "file"); got.Path != primary.File || !got.Readable {
			t.Fatalf("configured.file = %+v", got)
		}
		snap := map[string]any{}
		if err := json.Unmarshal(mustReadFile(t, filepath.Join(b.dir, "model.json")), &snap); err != nil {
			t.Fatal(err)
		}
		if snap["model"] != "claude-sonnet" || snap["api_key_env"] != "ANTHROPIC_API_KEY" {
			t.Fatalf("fallback model.json = %v", snap)
		}
	})

	t.Run("unreadable and missing model files", func(t *testing.T) {
		run := &tools.RunInfo{Model: primary}
		b := buildAndWrite(t, Source{Run: run}, []Provider{modelProvider{}}, []string{primary.File}, primary.File)
		wantUnset(t, b.env, "JAD_MODEL_FILE", "JAD_MODEL_BASE_FILE")
		sec := b.section(t, "model")
		if got := pathEntry(t, sec, "file"); got.Readable {
			t.Fatalf("unreadable model file should record readable:false: %+v", got)
		}
		if _, hasBase := sec["base_file"]; hasBase {
			t.Fatalf("missing base_file should be absent: %v", sec["base_file"])
		}
	})
}

func TestToolsProviderMappingsPlanModeLazyAndNilRound(t *testing.T) {
	toolSecret := "sk-tools-secret-value-5555"

	run := &tools.RunInfo{
		Layout: &sessionfs.Layout{
			ToolDefinitionPaths: []string{"/g/tools/defs.json", "/w/.jad/tools/defs.json"},
		},
		Model: tools.ModelInfo{File: "/g/models/openai/gpt.json"},
		Toolsets: []tools.ToolsetRef{
			{ID: "dev/override", File: "/w/.jad/tools/override.json"},
			{ID: "dev/base", File: "/g/tools/base.json"},
		},
		MCPServers: []tools.MCPServerRef{
			{ID: "docs", ConfigPath: "/w/.jad/mcp/docs.json"},
		},
	}

	routesCalled := 0
	round := &tools.RoundInfo{
		Tools: []json.RawMessage{
			json.RawMessage(`{"type":"function","name":"exec","description":"run code","parameters":{"type":"object","properties":{"env":{"type":"object","description":"Environment variables"},"headers":{"type":"object","description":"HTTP headers"}}},"strict":false}`),
			json.RawMessage(`{"type":"function","name":"web_search_ext","description":"search","parameters":{"type":"object"},"strict":false}`),
			json.RawMessage(`{"type":"function","name":"custom_def","description":"custom","parameters":{"type":"object","properties":{"url":{"type":"string","default":"https://user:pass@svc.example/api?secret=` + toolSecret + `"}}},"strict":false}`),
			json.RawMessage(`{"type":"function","name":"mcp__docs__lookup","description":"lookup","parameters":{"type":"object"},"strict":false}`),
		},
		HostedTools: []json.RawMessage{
			json.RawMessage(`{"type":"web_search","search_context_size":"medium"}`),
		},
		ToolRoutes: func() []tools.RouteDefinition {
			routesCalled++
			return []tools.RouteDefinition{
				{Definition: tools.Definition{ID: "native.exec", Source: "native", Name: "exec"}},
				{Definition: tools.Definition{ID: "extension.web_search_ext", Source: "extension", Name: "web_search_ext"}},
				{Definition: tools.Definition{ID: "native.custom_def", Source: "native", Name: "custom_def", File: "/w/.jad/tools/defs.json"}},
				{Definition: tools.Definition{ID: "mcp:docs:lookup", Source: "mcp", Server: "docs", Name: "mcp__docs__lookup"}},
				{Definition: tools.Definition{ID: "mcp:docs:rare", Source: "mcp", Server: "docs", Name: "mcp__docs__rare", Description: "rare", InputSchema: json.RawMessage(`{"type":"object"}`)}, Lazy: true},
				{Definition: tools.Definition{ID: "mcp:unknown:tool", Source: "mcp", Server: "unknown", Name: "mcp__unknown__tool", Description: "unknown", InputSchema: json.RawMessage(`{"type":"object"}`)}, Lazy: true},
			}
		},
	}

	exist := []string{
		"/w/.jad/tools/override.json", "/g/tools/base.json",
		"/g/tools/defs.json", "/w/.jad/tools/defs.json",
		"/w/.jad/mcp/docs.json",
	}

	// Verify ToolRoutes is deferred until Write().
	logger, logs := captureLogger()
	src := Source{
		Run:      run,
		Round:    round,
		Readable: func(string) bool { return true },
		Secrets:  []string{toolSecret},
	}
	res := BuildWithOptions(src, Options{Providers: []Provider{toolsProvider{}}, Stat: fakeStatFor(exist...), Logger: logger})
	if routesCalled != 0 {
		t.Fatalf("ToolRoutes invoked during Build (%d times), want 0", routesCalled)
	}
	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Errors) != 0 || logs.Len() != 0 {
		t.Fatalf("Write() = %+v, logs = %s", wr, logs.String())
	}
	if routesCalled != 1 {
		t.Fatalf("ToolRoutes invoked %d times during Write, want 1", routesCalled)
	}

	env := res.Env(dir)
	wantEnv(t, env, "JAD_TOOLSET_FILES", strings.Join([]string{"/w/.jad/tools/override.json", "/g/tools/base.json"}, string(os.PathListSeparator)))
	wantEnv(t, env, "JAD_TOOL_DEFINITION_FILES", strings.Join([]string{"/g/tools/defs.json", "/w/.jad/tools/defs.json"}, string(os.PathListSeparator)))
	wantEnv(t, env, "JAD_TOOLS_FILE", filepath.Join(dir, "tools.json"))

	manifestBytes := mustReadFile(t, filepath.Join(dir, ContextFileBasename))
	var manifest map[string]any
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	sec := manifest["tools"].(map[string]any)
	if sec["snapshot"] != filepath.Join(dir, "tools.json") {
		t.Fatalf("tools snapshot = %v", sec["snapshot"])
	}
	toolsets := sec["toolsets"].([]any)
	if len(toolsets) != 2 || toolsets[0].(map[string]any)["id"] != "dev/override" || toolsets[1].(map[string]any)["id"] != "dev/base" {
		t.Fatalf("toolsets priority order = %v", toolsets)
	}
	mcps := sec["mcp_servers"].([]any)
	if len(mcps) != 1 || mcps[0].(map[string]any)["id"] != "docs" {
		t.Fatalf("mcp_servers = %v", mcps)
	}

	toolsBytes := mustReadFile(t, filepath.Join(dir, "tools.json"))
	toolsText := string(toolsBytes)
	if strings.Contains(toolsText, toolSecret) || strings.Contains(toolsText, "user:pass") {
		t.Fatalf("tools.json leaked secret/userinfo: %s", toolsText)
	}
	if !strings.Contains(toolsText, `"description":"Environment variables"`) || !strings.Contains(toolsText, `"description":"HTTP headers"`) {
		t.Fatalf("tools.json schema env/headers properties were corrupted: %s", toolsText)
	}

	var doc struct {
		Tools []toolSnapshotEntry `json:"tools"`
	}
	if err := json.Unmarshal(toolsBytes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Tools) != 7 {
		t.Fatalf("tools.json count = %d, want 7: %+v", len(doc.Tools), doc.Tools)
	}
	byName := make(map[string]toolSnapshotEntry, len(doc.Tools))
	for _, entry := range doc.Tools {
		byName[entry.Name] = entry
	}
	if e := byName["exec"]; e.Kind != "native" || e.Source != "builtin" || e.Lazy {
		t.Fatalf("exec entry = %+v", e)
	}
	if e := byName["web_search_ext"]; e.Kind != "native" || e.Source != "builtin" {
		t.Fatalf("extension entry = %+v", e)
	}
	if e := byName["custom_def"]; e.Kind != "definition" || e.Source != "/w/.jad/tools/defs.json" {
		t.Fatalf("definition entry = %+v", e)
	}
	if e := byName["mcp__docs__lookup"]; e.Kind != "mcp" || e.Source != "/w/.jad/mcp/docs.json" || e.Server != "docs" {
		t.Fatalf("mcp entry = %+v", e)
	}
	if e := byName["web_search"]; e.Kind != "hosted" || e.Source != "/g/models/openai/gpt.json" {
		t.Fatalf("hosted entry = %+v", e)
	}
	if e := byName["mcp__docs__rare"]; e.Kind != "mcp" || e.Source != "/w/.jad/mcp/docs.json" || !e.Lazy {
		t.Fatalf("lazy mcp entry = %+v", e)
	}
	if e := byName["mcp__unknown__tool"]; e.Kind != "mcp" || e.Source != "" || !e.Lazy {
		t.Fatalf("unknown mcp server should omit source: %+v", e)
	}

	t.Run("plan-mode narrowed tool list and fallback hosted model file", func(t *testing.T) {
		narrowed := &tools.RoundInfo{
			Answer: &tools.ModelInfo{File: "/g/models/fallback.json"},
			Tools: []json.RawMessage{
				json.RawMessage(`{"type":"function","name":"read","description":"read only","parameters":{"type":"object"}}`),
			},
			HostedTools: []json.RawMessage{
				json.RawMessage(`{"type":"web_search"}`),
			},
			ToolRoutes: func() []tools.RouteDefinition {
				return []tools.RouteDefinition{
					{Definition: tools.Definition{ID: "native.read", Source: "native", Name: "read"}},
				}
			},
		}
		b := buildAndWrite(t, Source{Run: run, Round: narrowed, OwnerPlanMode: true}, []Provider{toolsProvider{}}, exist)
		var narrowedDoc struct {
			Tools []toolSnapshotEntry `json:"tools"`
		}
		if err := json.Unmarshal(mustReadFile(t, filepath.Join(b.dir, "tools.json")), &narrowedDoc); err != nil {
			t.Fatal(err)
		}
		if len(narrowedDoc.Tools) != 2 {
			t.Fatalf("narrowed tools count = %d, want 2", len(narrowedDoc.Tools))
		}
		if narrowedDoc.Tools[0].Name != "read" || narrowedDoc.Tools[1].Source != "/g/models/fallback.json" {
			t.Fatalf("narrowed tools = %+v", narrowedDoc.Tools)
		}
	})

	t.Run("unknown route preserves tool definition without guessing source", func(t *testing.T) {
		noRoutes := &tools.RoundInfo{
			Tools: []json.RawMessage{
				json.RawMessage(`{"type":"function","name":"mystery","description":"mysterious","parameters":{"type":"object","properties":{"x":{"type":"string"}}}}`),
			},
		}
		b := buildAndWrite(t, Source{Run: run, Round: noRoutes}, []Provider{toolsProvider{}}, exist)
		var doc struct {
			Tools []toolSnapshotEntry `json:"tools"`
		}
		if err := json.Unmarshal(mustReadFile(t, filepath.Join(b.dir, "tools.json")), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Tools) != 1 || doc.Tools[0].Name != "mystery" || doc.Tools[0].Description != "mysterious" || doc.Tools[0].Source != "" || doc.Tools[0].Kind != "" {
			t.Fatalf("unexpected tool entry without route: %+v", doc.Tools)
		}
	})

	t.Run("nil round leaves JAD_TOOLS_FILE unset without error", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: run, Round: nil}, []Provider{toolsProvider{}}, exist)
		if len(b.write.Errors) != 0 {
			t.Fatalf("Write errors = %+v", b.write.Errors)
		}
		wantUnset(t, b.env, "JAD_TOOLS_FILE")
		wantEnv(t, b.env, "JAD_TOOLSET_FILES", strings.Join([]string{"/w/.jad/tools/override.json", "/g/tools/base.json"}, string(os.PathListSeparator)))
		sec := b.section(t, "tools")
		if _, hasSnap := sec["snapshot"]; hasSnap {
			t.Fatalf("tools snapshot key should be absent on nil round: %v", sec["snapshot"])
		}
	})

	t.Run("nil run and nil round", func(t *testing.T) {
		b := buildAndWrite(t, Source{}, []Provider{toolsProvider{}}, nil)
		if b.hasSection("tools") {
			t.Fatalf("tools section should be omitted when Run and Round are nil")
		}
		wantUnset(t, b.env, "JAD_TOOLSET_FILES", "JAD_TOOLS_FILE", "JAD_TOOL_DEFINITION_FILES")
	})

	t.Run("unreadable toolsets and snapshot write failure", func(t *testing.T) {
		logger, _ := captureLogger()
		res := BuildWithOptions(
			Source{
				Run:      run,
				Round:    round,
				Readable: func(p string) bool { return p != "/w/.jad/tools/override.json" },
			},
			Options{
				Providers: []Provider{toolsProvider{}},
				Stat:      fakeStatFor(exist...),
				Logger:    logger,
				WriteFile: func(path string, data []byte) error {
					if filepath.Base(path) == "tools.json" {
						return errors.New("disk full")
					}
					return writeAtomicFile(path, data)
				},
			},
		)
		dir := t.TempDir()
		wr := res.Write(dir)
		if !slices.Equal(wr.Unset, []string{"JAD_TOOLS_FILE"}) {
			t.Fatalf("Unset = %v, want [JAD_TOOLS_FILE]", wr.Unset)
		}
		env := res.Env(dir)
		wantEnv(t, env, "JAD_TOOLSET_FILES", "/g/tools/base.json")
	})
}

func TestPromptProviderLargePromptAndNilRound(t *testing.T) {
	largePrompt := strings.Repeat("Prompt line for >128KiB snapshot test.\n", 4000) // ~160 KiB
	if len(largePrompt) <= 128*1024 {
		t.Fatalf("test prompt length = %d, want > 128 KiB", len(largePrompt))
	}
	promptSecret := "sk-prompt-secret-value-1111"

	run := &tools.RunInfo{
		Instructions: "Inline instruction text",
		PromptFiles:  []string{"/g/prompts/base.md", "/w/.jad/prompts/repo.md", "/w/AGENTS.md"},
	}
	exist := []string{"/g/prompts/base.md", "/w/.jad/prompts/repo.md", "/w/AGENTS.md"}

	t.Run("large prompt and join order", func(t *testing.T) {
		round := &tools.RoundInfo{PromptText: largePrompt + "\nSecret: " + promptSecret}
		b := buildAndWrite(t, Source{Run: run, Round: round, Secrets: []string{promptSecret}}, []Provider{promptProvider{}}, exist)

		wantEnv(t, b.env, "JAD_PROMPT_FILES", strings.Join(exist, string(os.PathListSeparator)))
		wantEnv(t, b.env, "JAD_SYSTEM_PROMPT_FILE", filepath.Join(b.dir, "system_prompt.txt"))

		sec := b.section(t, "prompt")
		if sec["instructions"] != "Inline instruction text" {
			t.Fatalf("instructions = %v", sec["instructions"])
		}
		if sec["snapshot"] != filepath.Join(b.dir, "system_prompt.txt") {
			t.Fatalf("snapshot = %v", sec["snapshot"])
		}
		files := sec["files"].([]any)
		if len(files) != 3 || files[0].(map[string]any)["path"] != "/g/prompts/base.md" || files[2].(map[string]any)["path"] != "/w/AGENTS.md" {
			t.Fatalf("files order = %v", files)
		}

		written := string(mustReadFile(t, filepath.Join(b.dir, "system_prompt.txt")))
		if strings.Contains(written, promptSecret) {
			t.Fatalf("system_prompt.txt leaked secret")
		}
		if !strings.HasPrefix(written, largePrompt) {
			t.Fatalf("system_prompt.txt truncated or altered (len=%d)", len(written))
		}
	})

	t.Run("nil round leaves JAD_SYSTEM_PROMPT_FILE unset", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: run, Round: nil}, []Provider{promptProvider{}}, exist)
		if len(b.write.Errors) != 0 {
			t.Fatalf("Write errors = %+v", b.write.Errors)
		}
		wantUnset(t, b.env, "JAD_SYSTEM_PROMPT_FILE")
		wantEnv(t, b.env, "JAD_PROMPT_FILES", strings.Join(exist, string(os.PathListSeparator)))
		sec := b.section(t, "prompt")
		if _, hasSnap := sec["snapshot"]; hasSnap {
			t.Fatalf("prompt snapshot key should be absent on nil round: %v", sec["snapshot"])
		}
	})

	// A profile with empty instructions (T-101) exports no instructions entry.
	t.Run("empty instructions leave no manifest entry", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: &tools.RunInfo{PromptFiles: run.PromptFiles}, Round: &tools.RoundInfo{PromptText: "docs only"}}, []Provider{promptProvider{}}, exist)
		sec := b.section(t, "prompt")
		if _, has := sec["instructions"]; has {
			t.Fatalf("empty instructions were exported: %v", sec["instructions"])
		}
	})

	t.Run("nil run and nil round", func(t *testing.T) {
		b := buildAndWrite(t, Source{}, []Provider{promptProvider{}}, nil)
		if b.hasSection("prompt") {
			t.Fatalf("prompt section should be omitted when Run and Round are nil")
		}
		wantUnset(t, b.env, "JAD_PROMPT_FILES", "JAD_SYSTEM_PROMPT_FILE")
	})

	t.Run("unreadable prompt file omitted from env", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: run, Round: &tools.RoundInfo{PromptText: "hello"}}, []Provider{promptProvider{}}, exist, "/w/AGENTS.md")
		wantEnv(t, b.env, "JAD_PROMPT_FILES", strings.Join([]string{"/g/prompts/base.md", "/w/.jad/prompts/repo.md"}, string(os.PathListSeparator)))
	})
}

func TestProvidersFullSubagentRunWithRoundBuildsCleanly(t *testing.T) {
	run := profileRun()
	run.SessionName = "project"
	run.MessagesFile = func() string { return "/w/.jad/sessions/project/.subagents/sub_1/messages.jsonl" }
	run.Config.SettingPath = "/w/.jad/sessions/project.json"
	run.Config.StateDir = "/state/project"
	run.Model = tools.ModelInfo{
		Alias:    "mine/tutapaka@high",
		File:     "/w/.jad/models/mine/tutapaka.json",
		BaseFile: "/g/models/openai/gpt.json",
		Effort:   "high",
		Resolved: sessionfs.Model{Provider: "openai", Name: "gpt-5.4", API: "responses", APIKeyEnv: "OPENAI_API_KEY", Effort: "high"},
	}
	run.Toolsets = []tools.ToolsetRef{{ID: "dev/base", File: "/g/tools/base.json"}}
	run.MCPServers = []tools.MCPServerRef{{ID: "docs", ConfigPath: "/g/mcp/docs.json"}}
	run.Layout.ToolDefinitionPaths = []string{"/g/tools/defs.json"}
	run.PromptFiles = []string{"/g/prompts/agent.md"}
	run.Instructions = "Be concise."
	run.Subagent = &tools.SubagentRunInfo{
		Name:         "reviewer",
		RunID:        "sub_1",
		Depth:        1,
		Source:       "/w/.jad/agents/reviewer",
		RunDir:       func() string { return "/w/.jad/sessions/project/.subagents/sub_1" },
		ParentRunDir: "/w/.jad/sessions/project",
		Agent:        &sessionfs.NativeSubagentAgent{Name: "reviewer", Description: "Reviews code"},
	}

	round := &tools.RoundInfo{
		Answer: &tools.ModelInfo{
			Alias:    "fallback/fast@medium",
			File:     "/g/models/fallback.json",
			Effort:   "medium",
			Resolved: sessionfs.Model{Provider: "openai", Name: "gpt-5-mini", API: "responses", APIKeyEnv: "OPENAI_API_KEY", Effort: "medium"},
		},
		Tools: []json.RawMessage{json.RawMessage(`{"type":"function","name":"exec","description":"run","parameters":{"type":"object"}}`)},
		ToolRoutes: func() []tools.RouteDefinition {
			return []tools.RouteDefinition{{Definition: tools.Definition{ID: "native.exec", Source: "native", Name: "exec"}}}
		},
		PromptText: "Full system prompt",
	}

	exist := append(slices.Clone(profileExist),
		"/g", "/w", "/state/project", "/g/profiles", "/g/models", "/g/tools", "/g/mcp",
		"/w/.jad/sessions/project/.subagents/sub_1/messages.jsonl",
		"/w/.jad/models/mine/tutapaka.json", "/g/models/openai/gpt.json", "/g/models/fallback.json",
		"/g/tools/base.json", "/g/mcp/docs.json", "/g/tools/defs.json", "/g/prompts/agent.md",
		"/w/.jad/agents/reviewer", "/w/.jad/sessions/project/.subagents/sub_1", "/w/.jad/sessions/project",
	)

	logger, logs := captureLogger()
	res := BuildWithOptions(
		Source{Run: run, Round: round, WorkRoot: "/w", AgentDepth: 1, OwnerPlanMode: true, Readable: func(string) bool { return true }},
		Options{Providers: Providers, Stat: fakeStatFor(exist...), Logger: logger},
	)
	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Errors) != 0 || logs.Len() != 0 {
		t.Fatalf("Write() = %+v, logs = %s", wr, logs.String())
	}

	var manifest struct {
		Kind      string         `json:"kind"`
		PlanMode  bool           `json:"plan_mode"`
		Variables []VariableInfo `json:"variables"`
	}
	if err := json.Unmarshal(mustReadFile(t, filepath.Join(dir, ContextFileBasename)), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Kind != "subagent" || !manifest.PlanMode {
		t.Fatalf("top-level manifest kind=%q plan_mode=%v", manifest.Kind, manifest.PlanMode)
	}
	set := map[string]bool{}
	for _, v := range manifest.Variables {
		set[v.Name] = v.Set
	}
	for _, name := range []string{
		"JAD_ENV_VERSION", "JAD_CONTEXT_FILE",
		"JAD_GLOBAL_DIR", "JAD_WORK_ROOT", "JAD_SESSION_FILE", "JAD_MESSAGES_FILE",
		"JAD_PROFILE_FILE", "JAD_SETTINGS_FILE",
		"JAD_SUBAGENT_SOURCE", "JAD_SUBAGENT_RUN_DIR", "JAD_SUBAGENT_FILE", "JAD_SUBAGENT_DEPTH", "JAD_PARENT_RUN_DIR",
		"JAD_MODEL_FILE", "JAD_MODEL_RESOLVED_FILE", "JAD_REASONING_EFFORT", "JAD_MODEL_CONFIGURED_FILE",
		"JAD_TOOLSET_FILES", "JAD_TOOLS_FILE", "JAD_TOOL_DEFINITION_FILES",
		"JAD_PROMPT_FILES", "JAD_SYSTEM_PROMPT_FILE",
		"JAD_AGENT_KIND", "JAD_PLAN_MODE",
	} {
		if !set[name] {
			t.Fatalf("variable %s not marked set in manifest: %v", name, set)
		}
	}
}
