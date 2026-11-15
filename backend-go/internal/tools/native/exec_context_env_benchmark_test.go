package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func benchmarkTypicalContextFixture(tb testing.TB, promptBytes int) (tools.ExecutionContext, *sessionfs.SandboxSettings, sandboxPlace) {
	tb.Helper()
	root := tb.TempDir()
	globalDir := filepath.Join(root, "global")
	workspace := filepath.Join(root, "workspace")
	sessionDir := filepath.Join(workspace, ".jad", "state", "demo", "dev", "coder")
	profileDir := filepath.Join(workspace, ".jad", "profile-own", "dev", "coder")
	profileData := filepath.Join(workspace, ".jad", "data", "profiles", "dev", "coder")
	for _, dir := range []string{
		filepath.Join(globalDir, "models", "openai"),
		filepath.Join(globalDir, "tools", "dev"),
		filepath.Join(workspace, ".jad", "sessions"),
		filepath.Join(workspace, ".jad", "profiles", "dev"),
		sessionDir,
		profileDir,
		profileData,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	files := []string{
		filepath.Join(globalDir, "global.json"),
		filepath.Join(workspace, ".jad", "workspace.json"),
		filepath.Join(workspace, ".jad", "sessions", "demo.json"),
		filepath.Join(sessionDir, "messages.jsonl"),
		filepath.Join(workspace, ".jad", "profiles", "dev", "coder.json"),
		filepath.Join(globalDir, "models", "openai", "gpt.json"),
		filepath.Join(globalDir, "tools", "dev", "base.json"),
		filepath.Join(workspace, "AGENTS.md"),
	}
	for _, file := range files {
		if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
			tb.Fatal(err)
		}
	}

	prompt := "System prompt prefix.\n"
	if promptBytes > len(prompt) {
		prompt += strings.Repeat("A", promptBytes-len(prompt))
	}

	cfg := &sessionfs.SessionConfig{
		SettingPath:    filepath.Join(workspace, ".jad", "sessions", "demo.json"),
		StateDir:       sessionDir,
		ProfilePath:    filepath.Join(workspace, ".jad", "profiles", "dev", "coder.json"),
		ProfileOwnDir:  profileDir,
		ProfileDataDir: profileData,
		SettingSources: &sessionfs.SettingSources{
			Layers: []sessionfs.SettingLayer{
				{Name: sessionfs.SettingLayerGlobal, File: files[0]},
				{Name: sessionfs.SettingLayerWorkspace, File: files[1]},
				{Name: sessionfs.SettingLayerSession, File: files[2]},
				{Name: sessionfs.SettingLayerProfile, File: files[4]},
			},
			Effective: map[string]json.RawMessage{
				"max_tool_rounds": json.RawMessage(`8`),
			},
		},
	}
	run := &tools.RunInfo{
		Layout: &sessionfs.Layout{
			GlobalDir:           globalDir,
			RootSetting:         files[0],
			Workspace:           workspace,
			WorkspaceSetting:    files[1],
			Profiles:            filepath.Join(workspace, ".jad", "profiles"),
			Models:              filepath.Join(globalDir, "models"),
			Tools:               filepath.Join(globalDir, "tools"),
			MCP:                 filepath.Join(globalDir, "mcp"),
			ToolDefinitionPaths: []string{files[6]},
		},
		Config:       cfg,
		SessionName:  "demo",
		ProfileKey:   "dev/coder",
		MessagesFile: func() string { return files[3] },
		Model: tools.ModelInfo{
			Alias:  "openai/gpt@high",
			File:   files[5],
			Effort: "high",
			Resolved: sessionfs.Model{
				Provider:  "openai",
				Name:      "gpt-5.4",
				API:       "responses",
				APIKeyEnv: "OPENAI_API_KEY",
				Effort:    "high",
			},
		},
		Toolsets:    []tools.ToolsetRef{{ID: "dev/base", File: files[6]}},
		PromptFiles: []string{files[7]},
	}
	round := &tools.RoundInfo{
		Tools: []json.RawMessage{
			json.RawMessage(`{"type":"function","name":"exec","description":"Run code","parameters":{"type":"object","properties":{"code":{"type":"string"}}}}`),
			json.RawMessage(`{"type":"function","name":"skill","description":"Load skill","parameters":{"type":"object","properties":{"name":{"type":"string"}}}}`),
		},
		ToolRoutes: func() []tools.RouteDefinition {
			return []tools.RouteDefinition{
				{Definition: tools.Definition{ID: "native.exec", Source: "native", Name: "exec"}},
				{Definition: tools.Definition{ID: "native.skill", Source: "native", Name: "skill"}},
			}
		},
		PromptText: prompt,
	}
	sandbox := &sessionfs.SandboxSettings{
		Tools:             []string{"exec"},
		Backend:           sessionfs.SandboxBackendBwrap,
		Executable:        "bwrap",
		ReadPaths:         []string{"/"},
		WritablePaths:     []string{"{workspace}", "{tmp}"},
		PlanWritablePaths: []string{"{tmp}"},
		HidePaths:         []string{filepath.Join(globalDir, "auth")},
		SealedPaths:       []string{globalDir, filepath.Join(workspace, ".jad")},
	}
	execution := tools.ExecutionContext{
		CallID:        "bench-call",
		WorkspaceRoot: workspace,
		SessionDir:    sessionDir,
		Run:           run,
		Round:         round,
	}
	place := sandboxPlace{
		workspace:  workspace,
		cwd:        workspace,
		tmp:        filepath.Join(root, "tmp"),
		sessionDir: sessionDir,
	}
	return execution, sandbox, place
}

func BenchmarkExecContextStandbyEnvironmentBuild(b *testing.B) {
	execution, sandbox, place := benchmarkTypicalContextFixture(b, 8*1024)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		envFn := execContextStandbyEnvironment(execution, false, "", sandbox, place)
		env := envFn(standbyKeyDir)
		if len(env) == 0 {
			b.Fatal("empty standby context environment")
		}
	}
}

func BenchmarkExecContextLargePromptSnapshotWrite(b *testing.B) {
	const promptSize = 160 * 1024 // > 128 KiB
	execution, sandbox, place := benchmarkTypicalContextFixture(b, promptSize)
	src := execContextSource(execution, false, "", sandbox, place)
	result := execenv.Build(src)
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		written := result.Write(dir)
		if len(written.Errors) > 0 {
			b.Fatalf("Write errors: %+v", written.Errors)
		}
	}
}
