package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// copyTree copies a directory tree.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// sampleLayout copies sample/jad to a temp dir, points the session at a temp cwd that
// holds CLAUDE.md, and returns the layout and the session location.
func sampleLayout(t *testing.T) (Layout, Location, string) {
	t.Helper()
	root := t.TempDir()
	copyTree(t, filepath.Join("..", "..", "..", "sample", "jad"), root)
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "CLAUDE.md"), []byte("rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(root, "sessions", "default.json")
	editJSON(t, sessionFile, func(m map[string]any) { m["cwd"] = cwd })
	// agents_dir in the toolset is relative to the session cwd
	if err := os.MkdirAll(filepath.Join(cwd, ".jad", "subagents", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".jad", "subagents", "x", "prompt.md"), []byte("p"), 0o644); err != nil {
		t.Fatal(err)
	}
	layout := Layout{
		Profiles: filepath.Join(root, "profiles"), Models: filepath.Join(root, "models"),
		Tools: filepath.Join(root, "tools"), MCP: filepath.Join(root, "mcp"), Cache: filepath.Join(root, "cache"),
		State: filepath.Join(cwd, ".jad", "state"),
	}
	location := Location{
		Reference: "default", SessionID: "default", File: sessionFile,
		Root: Root{ID: "local", Directory: filepath.Join(root, "sessions"), GlobalJadRoot: root},
	}
	return layout, location, root
}

func editJSON(t *testing.T, path string, change func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	change(value)
	out, _ := json.MarshalIndent(value, "", "  ")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutLoadsTheSampleSession(t *testing.T) {
	layout, location, root := sampleLayout(t)
	config, err := LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.Profile != "dev/coder" || config.DefaultProfile != "dev/coder" {
		t.Fatalf("profile = %q default = %q", config.Profile, config.DefaultProfile)
	}
	if config.ModelDefault != "openai/gpt-deep" || strings.Join(config.Models, ",") != "openai/gpt-deep,openai/gpt-fast" {
		t.Fatalf("model default %q models %v", config.ModelDefault, config.Models)
	}
	if config.ModelPath != filepath.Join(root, "models", "openai", "gpt-deep.json") {
		t.Fatalf("model path = %s", config.ModelPath)
	}
	if config.Model.Name != "gpt-6-luna" {
		t.Fatalf("model file not read: %+v", config.Model)
	}
	if config.Model.PromptText != "rules" || config.Model.PromptRole != "developer" {
		t.Fatalf("prompt = %q role %q", config.Model.PromptText, config.Model.PromptRole)
	}
	wantMessages := filepath.Join(layout.State, "default", "dev", "coder", "messages.jsonl")
	if config.MessagesPath != wantMessages {
		t.Fatalf("messages = %s, want %s", config.MessagesPath, wantMessages)
	}
	if config.StoragePaths.Staging != filepath.Join(layout.State, "default", "dev", "coder", "staging") {
		t.Fatalf("staging = %s", config.StoragePaths.Staging)
	}
	if config.StoragePaths.ToolStorage != filepath.Join(config.WorkingDir, ".jad", "state", "default", "dev", "coder", "tools") {
		t.Fatalf("tool storage = %s", config.StoragePaths.ToolStorage)
	}
	if config.NativeExec == nil || config.NativeAsync == nil || config.NativeSubagent == nil {
		t.Fatalf("native tools missing: exec=%v async=%v subagent=%v", config.NativeExec, config.NativeAsync, config.NativeSubagent)
	}
	if config.MaxToolRounds != 500 {
		t.Fatalf("max tool rounds = %d", config.MaxToolRounds)
	}
	if strings.Join(config.ProfileTools.Allow, ",") == "" {
		t.Fatalf("profile tools.allow not carried: %+v", config.ProfileTools)
	}
}

// The session category was removed (T-041): a session file that still sets it loads as before
// and the load says it is ignored; a file without it says nothing. The file is never rewritten.
func TestLayoutSessionWithALegacyCategoryLoadsAndWarns(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	config, err := LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "category") {
			t.Fatalf("a session without a category warns: %q", warning)
		}
	}
	editJSON(t, location.File, func(m map[string]any) { m["category"] = "work" })
	before, err := os.ReadFile(location.File)
	if err != nil {
		t.Fatal(err)
	}
	config, err = LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatalf("a session that sets category must still load: %v", err)
	}
	if !slices.Contains(config.Warnings, legacyCategoryNote(location.File)) {
		t.Fatalf("warnings = %q, want the ignored-category note", config.Warnings)
	}
	if after, _ := os.ReadFile(location.File); string(after) != string(before) {
		t.Fatal("a load rewrote the session file")
	}
	// Whatever the value is, it is only read to warn.
	for _, value := range []any{nil, 7, []string{"a"}, ""} {
		editJSON(t, location.File, func(m map[string]any) { m["category"] = value })
		if _, err := LoadLayoutSessionConfig(location, layout, "", ""); err != nil {
			t.Fatalf("category %v: %v", value, err)
		}
	}
}

// A relative agents_dir entry resolves from the effective cwd, and a profile's
// settings.cwd beats the session cwd, so the profile decides which project folder it reads.
func TestLayoutAgentsDirFollowsTheProfileCwd(t *testing.T) {
	layout, location, root := sampleLayout(t)
	sessionConfig, err := LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	sessionAgents := filepath.Join(sessionConfig.WorkingDir, ".jad", "subagents")
	if got := sessionConfig.NativeSubagent.AgentDirs; len(got) != 1 || got[0] != sessionAgents {
		t.Fatalf("session cwd: agent dirs = %v, want [%s]", got, sessionAgents)
	}

	profileCwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(profileCwd, "CLAUDE.md"), []byte("rules"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(profileCwd, ".jad", "subagents", "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileCwd, ".jad", "subagents", "y", "prompt.md"), []byte("p"), 0o644); err != nil {
		t.Fatal(err)
	}
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"cwd": profileCwd}
	})
	config, err := LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(profileCwd, ".jad", "subagents")
	if config.WorkingDir != profileCwd {
		t.Fatalf("working dir = %s, want the profile cwd %s", config.WorkingDir, profileCwd)
	}
	if got := config.NativeSubagent.AgentDirs; len(got) != 1 || got[0] != want {
		t.Fatalf("profile cwd: agent dirs = %v, want [%s]", got, want)
	}
	if names := agentNames(config.NativeSubagent); len(names) != 1 || names[0] != "y" {
		t.Fatalf("agents = %v, want only the profile folder's y", names)
	}
}

func agentNames(settings *NativeSubagentSettings) []string {
	names := make([]string, 0, len(settings.Agents))
	for _, agent := range settings.Agents {
		names = append(names, agent.Name)
	}
	return names
}

func TestLayoutPicksTheMCPEnvironmentByCategory(t *testing.T) {
	layout, location, root := sampleLayout(t)
	coder, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	pathOf := func(config SessionConfig, id string) string {
		for _, server := range config.MCPServers {
			if server.ID == id {
				return server.ConfigPath
			}
		}
		return ""
	}
	if got, want := pathOf(coder, "betterwright"), filepath.Join(root, "mcp", "browser-headed", "betterwright.json"); got != want {
		t.Fatalf("coder betterwright = %q, want %q", got, want)
	}
	if got, want := pathOf(reviewer, "betterwright"), filepath.Join(root, "mcp", "browser-headless", "betterwright.json"); got != want {
		t.Fatalf("reviewer betterwright = %q, want %q", got, want)
	}
}

func TestLayoutMCPUseSettingsComeFromTheToolset(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]MCPServerReference{}
	for _, server := range config.MCPServers {
		by[server.ID] = server
	}
	if got := by["codebase-memory-mcp"].DenyTools; strings.Join(got, ",") != "ingest_traces,delete_project" {
		t.Fatalf("deny_tools = %v", got)
	}
	for id, server := range by {
		if !server.Enabled {
			t.Fatalf("%s should be enabled by default", id)
		}
		if server.Resources || server.Prompts {
			t.Fatalf("%s should have resources and prompts off by default", id)
		}
		if !strings.Contains(server.TokenPath, string(filepath.Separator)+".mcp-oauth"+string(filepath.Separator)) {
			t.Fatalf("%s token path = %q, want it under the state folder's .mcp-oauth", id, server.TokenPath)
		}
	}
}

func TestLayoutRequestedModelIsAName(t *testing.T) {
	layout, location, root := sampleLayout(t)
	config, err := LoadLayoutSessionConfig(location, layout, "dev/coder", "openai/gpt-fast")
	if err != nil {
		t.Fatal(err)
	}
	if config.ModelPath != filepath.Join(root, "models", "openai", "gpt-fast.json") {
		t.Fatalf("model path = %s", config.ModelPath)
	}
	if config.ModelDefault != "openai/gpt-deep" {
		t.Fatalf("default changed: %q", config.ModelDefault)
	}
	_, err = LoadLayoutSessionSettings(location, layout, "dev/coder", "cheap/haiku")
	var clientErr *ClientError
	if err == nil || !asClientError(err, &clientErr) {
		t.Fatalf("a model outside the profile must be a client error, got %v", err)
	}
}

func asClientError(err error, target **ClientError) bool {
	value, ok := err.(*ClientError)
	if ok {
		*target = value
	}
	return ok
}

func TestLayoutSessionScopesProfilesByCategoryAndFile(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	scope := func(items ...any) {
		editJSON(t, location.File, func(m map[string]any) {
			m["scope"].(map[string]any)["profiles"] = items
		})
	}
	scope("dev")
	if _, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", ""); err == nil ||
		!strings.Contains(err.Error(), `"review/reviewer" is not available here`) {
		t.Fatalf("reviewer outside a category scope: %v", err)
	}
	scope("dev/coder")
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err != nil {
		t.Fatalf("a file scope keeps that file: %v", err)
	}
	scope("nope")
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "scope.profiles") {
		t.Fatalf("a category with no profile must be an error naming scope.profiles: %v", err)
	}
	scope("category:dev")
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "no prefix is used") {
		t.Fatalf("the old category: prefix must be refused: %v", err)
	}
}

// A session has no model, toolset or mcp scope: the key is not part of the file format.
func TestLayoutSessionHasNoScopeExceptProfiles(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	for _, key := range []string{"models", "mcp", "toolsets", "tools"} {
		editJSON(t, location.File, func(m map[string]any) {
			m["scope"].(map[string]any)[key] = []any{"openai"}
		})
		if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("scope.%s must be refused by name: %v", key, err)
		}
		editJSON(t, location.File, func(m map[string]any) {
			delete(m["scope"].(map[string]any), key)
		})
	}
}

// Every model of every category is available to a profile, and a profile narrows it.
func TestLayoutProfileSeesAllModelsUnlessItNarrows(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		delete(m, "models")
		delete(m, "model_default")
	})
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(config.Models, ","); got != "cheap/haiku,openai/gpt-deep,openai/gpt-fast" {
		t.Fatalf("models = %s", got)
	}
	if config.ModelDefault != "cheap/haiku" {
		t.Fatalf("default should be the first ID: %q", config.ModelDefault)
	}
	editJSON(t, filepath.Join(root, "profiles", "review", "reviewer.json"), func(m map[string]any) {
		m["models"] = []any{"openai/nope"}
	})
	if _, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", ""); err == nil || !strings.Contains(err.Error(), `"openai/nope" is not available here`) {
		t.Fatalf("a model that does not exist must be named: %v", err)
	}
}

func TestLayoutAReferenceWithoutACategoryIsRefused(t *testing.T) {
	layout, location, root := sampleLayout(t)
	if _, err := LoadLayoutSessionSettings(location, layout, "coder", ""); err == nil || !strings.Contains(err.Error(), "must be written <category>/<name>") {
		t.Fatalf("a bare profile name: %v", err)
	}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		mcp := m["mcp"].(map[string]any)
		delete(mcp, "browser-headed/betterwright")
		mcp["betterwright"] = map[string]any{}
	})
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "must be written <category>/<name>") {
		t.Fatalf("a bare mcp name: %v", err)
	}
}

func TestLayoutRefusesTwoMCPFilesWithTheSameName(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		m["mcp"].(map[string]any)["browser-headless/betterwright"] = map[string]any{}
	})
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), "browser-headed/betterwright") || !strings.Contains(err.Error(), "browser-headless/betterwright") ||
		!strings.Contains(err.Error(), "same tool names") {
		t.Fatalf("both environments in one toolset: %v", err)
	}
}

func TestLayoutRefusesSettingsThatHaveTheirOwnPlace(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["settings"].(map[string]any)["prompt_documents"] = []string{"X.md"}
	})
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "prompt_documents") {
		t.Fatalf("prompt_documents in profile settings must be refused: %v", err)
	}
}

func TestLayoutRefusesAnUnknownKeyInACatalogFile(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) { m["toolsett"] = "full" })
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "toolsett") {
		t.Fatalf("typo must be refused: %v", err)
	}
}

func TestLayoutSessionOverridesDefaultsAndProfileOverridesSession(t *testing.T) {
	layout, location, root := sampleLayout(t)
	layout.Defaults = map[string]json.RawMessage{
		"max_tool_rounds": json.RawMessage("10"),
		"hooks":           json.RawMessage(`{"enabled":false,"timeout_ms":1000}`),
	}
	editJSON(t, location.File, func(m map[string]any) {
		m["settings"] = map[string]any{"max_tool_rounds": 20}
	})
	config, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.MaxToolRounds != 20 {
		t.Fatalf("session should beat defaults: %d", config.MaxToolRounds)
	}
	editJSON(t, filepath.Join(root, "profiles", "review", "reviewer.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"max_tool_rounds": 30}
	})
	config, err = LoadLayoutSessionSettings(location, layout, "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.MaxToolRounds != 30 {
		t.Fatalf("profile should beat session: %d", config.MaxToolRounds)
	}
}

func TestMergeSettingsMergesObjectsAndReplacesTheRest(t *testing.T) {
	base := map[string]json.RawMessage{
		"a": json.RawMessage(`{"x":1,"y":{"p":1,"q":2}}`),
		"b": json.RawMessage(`[1,2]`),
		"c": json.RawMessage(`1`),
	}
	over := map[string]json.RawMessage{
		"a": json.RawMessage(`{"y":{"q":3},"z":4}`),
		"b": json.RawMessage(`[3]`),
		"c": json.RawMessage(`{"k":1}`),
	}
	merged := mergeSettings(base, over)
	if string(merged["a"]) != `{"x":1,"y":{"p":1,"q":3},"z":4}` {
		t.Fatalf("a = %s", merged["a"])
	}
	if string(merged["b"]) != `[3]` || string(merged["c"]) != `{"k":1}` {
		t.Fatalf("b = %s c = %s", merged["b"], merged["c"])
	}
	if string(base["a"]) != `{"x":1,"y":{"p":1,"q":2}}` {
		t.Fatalf("base modified: %s", base["a"])
	}
}

// rootFromSample builds a workspace from the sample catalogs (sample/jad): its models, tools, MCP
// servers, sandbox templates and cache profiles are G's, its profiles and its session are the workspace's. The
// session works in the workspace itself. It returns the loaded config and W/.jad.
func rootFromSample(t *testing.T) (Config, string) {
	t.Helper()
	f := newWSFixture(t)
	sample := filepath.Join("..", "..", "..", "sample", "jad")
	for _, name := range []string{"models", "tools", "mcp", "sandbox", "cache"} {
		copyTree(t, filepath.Join(sample, name), filepath.Join(f.global, name))
	}
	w := filepath.Join(f.base, "proj")
	jad := filepath.Join(w, ".jad")
	wsPut(t, filepath.Join(jad, "workspace.json"), `{"schema_version":2}`)
	for _, name := range []string{"profiles", "sessions"} {
		copyTree(t, filepath.Join(sample, name), filepath.Join(jad, name))
	}
	if err := os.MkdirAll(filepath.Join(w, ".jad", "subagents", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	wsPut(t, filepath.Join(w, ".jad", "subagents", "x", "prompt.md"), "p")
	wsPut(t, filepath.Join(w, "CLAUDE.md"), "rules")
	editJSON(t, filepath.Join(jad, "sessions", "default.json"), func(m map[string]any) { m["cwd"] = w })
	return wsMustLoad(t, f, w), jad
}

func TestRootSettingGivesTheSessionRootALayout(t *testing.T) {
	config, root := rootFromSample(t)
	layout := config.Roots[0].Layout
	if layout == nil {
		t.Fatal("root has no layout")
	}
	if layout.Profiles != filepath.Join(root, "profiles") || layout.State != filepath.Join(root, "state") {
		t.Fatalf("folders = %s, %s", layout.Profiles, layout.State)
	}
}

// The session loaders the server calls read the catalog layout when <id>.json exists.
func TestLoadSessionConfigUsesTheLayoutWhenSessionJSONExists(t *testing.T) {
	config, _ := rootFromSample(t)
	location, err := Resolve(config.Roots, "default")
	if err != nil {
		t.Fatal(err)
	}
	if !location.UsesLayout() || filepath.Base(location.SettingFile()) != "default.json" {
		t.Fatalf("layout = %v, file = %s", location.UsesLayout(), location.SettingFile())
	}
	loaded, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Profile != "dev/coder" || loaded.ModelDefault != "openai/gpt-deep" {
		t.Fatalf("profile = %q, model = %q", loaded.Profile, loaded.ModelDefault)
	}
	if loaded.Model.Name == "" {
		t.Fatal("the model file was not read")
	}

}

// A session names no profile: its default is the first profile in scope by ID, the load
// and the profile list agree, a requested profile still wins, and an empty scope has no
// profile to run. The removed active_profile key is refused like any unknown key.
func TestLayoutSessionDefaultIsTheFirstProfileInScope(t *testing.T) {
	config, root := rootFromSample(t)
	sessionFile := filepath.Join(root, "sessions", "default.json")
	location, _ := Resolve(config.Roots, "default")

	loaded, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Profile != "dev/coder" || loaded.DefaultProfile != "dev/coder" {
		t.Fatalf("profile = %q, default = %q, want dev/coder", loaded.Profile, loaded.DefaultProfile)
	}
	info, err := ReadLayoutProfileInfo(location)
	if err != nil || info.ActiveProfile != "dev/coder" {
		t.Fatalf("info = %+v, err = %v", info, err)
	}
	other, err := LoadSessionConfig(location, "review/reviewer", "")
	if err != nil || other.Profile != "review/reviewer" || other.DefaultProfile != "dev/coder" {
		t.Fatalf("requested profile = %+v, err = %v", other, err)
	}

	editJSON(t, sessionFile, func(m map[string]any) { m["active_profile"] = "review/reviewer" })
	if _, err := LoadSessionConfig(location, "", ""); err == nil || !strings.Contains(err.Error(), "active_profile") {
		t.Fatalf("a session with active_profile: err = %v, want it refused by name", err)
	}

	editJSON(t, sessionFile, func(m map[string]any) {
		delete(m, "active_profile")
		m["scope"] = map[string]any{"profiles": []string{}}
	})
	if _, err := LoadSessionConfig(location, "", ""); err == nil || !strings.Contains(err.Error(), "matches no profile") {
		t.Fatalf("empty scope error = %v", err)
	}
}

// The model route edits the profile file: its model_default changes, every other key keeps
// its place and the file keeps its indentation. A session that uses the profile sees it.
func TestLayoutSetModelDefaultWritesTheProfileFile(t *testing.T) {
	config, root := rootFromSample(t)
	location, _ := Resolve(config.Roots, "default")
	profileFile := filepath.Join(root, "profiles", "dev", "coder.json")
	sessionFile := filepath.Join(root, "sessions", "default.json")
	profileBefore, _ := os.ReadFile(profileFile)
	sessionBefore, _ := os.ReadFile(sessionFile)

	update, err := SetLayoutModelDefault(location, "dev/coder", "openai/gpt-fast", "turn")
	if err != nil {
		t.Fatal(err)
	}
	if !update.Changed || update.ModelDefault != "openai/gpt-fast" {
		t.Fatalf("update = %+v", update)
	}
	loaded, err := LoadSessionSettings(location, "dev/coder", "")
	if err != nil || loaded.ModelDefault != "openai/gpt-fast" {
		t.Fatalf("model default = %q, err = %v", loaded.ModelDefault, err)
	}
	if after, _ := os.ReadFile(sessionFile); string(after) != string(sessionBefore) {
		t.Fatal("choosing a model changed session.json")
	}
	want := strings.Replace(string(profileBefore), `"model_default": "openai/gpt-deep"`, `"model_default": "openai/gpt-fast"`, 1)
	if after, _ := os.ReadFile(profileFile); string(after) != want {
		t.Fatalf("profile file after:\n%s\nwant:\n%s", after, want)
	}
	if again, _ := SetLayoutModelDefault(location, "dev/coder", "openai/gpt-fast", "turn"); again.Changed {
		t.Fatal("setting the same model twice reported a change")
	}
	// another profile keeps its own default
	other, err := LoadSessionSettings(location, "review/reviewer", "")
	if err != nil || other.ModelDefault != "openai/gpt-fast" {
		t.Fatalf("reviewer model = %q, err = %v", other.ModelDefault, err)
	}
	if entries, _ := filepath.Glob(filepath.Join(root, "profiles", "dev", "*.tmp-*")); len(entries) != 0 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

// A profile without model_default gets the key right after models, the file mode stays,
// and a tab-indented file stays tab-indented.
func TestLayoutSetModelDefaultAddsTheKeyAfterModelsAndKeepsTheMode(t *testing.T) {
	config, root := rootFromSample(t)
	location, _ := Resolve(config.Roots, "default")
	profileFile := filepath.Join(root, "profiles", "dev", "coder.json")
	text := "{\n\t\"schema_version\": 1,\n\t\"models\": [\n\t\t\"openai\"\n\t],\n\t\"toolset\": \"coding/full\"\n}\n"
	if err := os.WriteFile(profileFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(profileFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetLayoutModelDefault(location, "dev/coder", "openai/gpt-fast", "strict"); err != nil {
		t.Fatal(err)
	}
	want := "{\n\t\"schema_version\": 1,\n\t\"models\": [\n\t\t\"openai\"\n\t],\n\t\"model_default\": \"openai/gpt-fast\",\n\t\"toolset\": \"coding/full\"\n}\n"
	if after, _ := os.ReadFile(profileFile); string(after) != want {
		t.Fatalf("profile file after:\n%q\nwant:\n%q", after, want)
	}
	if info, _ := os.Stat(profileFile); info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, want 0600", info.Mode().Perm())
	}
}

// A model the profile does not offer, or a profile outside the session's scope, is a client
// error and writes nothing.
func TestLayoutSetModelDefaultRefusesWhatIsNotOffered(t *testing.T) {
	config, root := rootFromSample(t)
	location, _ := Resolve(config.Roots, "default")
	profileFile := filepath.Join(root, "profiles", "dev", "coder.json")
	before, _ := os.ReadFile(profileFile)
	for name, tc := range map[string]struct{ profile, model, want string }{
		"model not offered":    {"dev/coder", "cheap/haiku", "is not offered by profile"},
		"unknown model":        {"dev/coder", "openai/nope", "is not offered by profile"},
		"profile not in scope": {"other/x", "openai/gpt-fast", "is not available to this session"},
		"blank model":          {"dev/coder", "  ", "model_default must be a non-empty string"},
	} {
		var client *ClientError
		_, err := SetLayoutModelDefault(location, tc.profile, tc.model, "turn")
		if err == nil || !asClientError(err, &client) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want a client error containing %q", name, err, tc.want)
		}
	}
	if after, _ := os.ReadFile(profileFile); string(after) != string(before) {
		t.Fatal("a refused update changed the profile file")
	}
}

// The profile file changed between the read and the rename (here: by the hook the test
// installs before the write): nothing is written and the caller gets a conflict.
func TestWriteFileIfUnchangedReportsAConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	later := before.ModTime().Add(2 * time.Second)
	if err := os.WriteFile(path, []byte("{\"x\":1}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	err := writeFileIfUnchanged(path, []byte("{\"mine\":true}\n"), before, false)
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error = %v, want a ConflictError", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "{\"x\":1}\n" {
		t.Fatalf("the other writer's file was overwritten: %q", got)
	}
	if leftovers, _ := filepath.Glob(path + ".tmp-*"); len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
	// With the file as it was read, the write goes through.
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fresh, _ := os.Stat(path)
	if err := writeFileIfUnchanged(path, []byte("{\"mine\":true}\n"), fresh, false); err != nil {
		t.Fatalf("unchanged file: %v", err)
	}
}

// An old session.json that still has model_defaults is refused, by the loader and by the
// model route, with a message that says where the value goes now. Nothing is written.
func TestLayoutRefusesTheRemovedModelDefaultsKey(t *testing.T) {
	config, root := rootFromSample(t)
	location, _ := Resolve(config.Roots, "default")
	sessionFile := filepath.Join(root, "sessions", "default.json")
	editJSON(t, sessionFile, func(m map[string]any) {
		m["model_defaults"] = map[string]any{"dev/coder": "openai/gpt-fast"}
	})
	before, _ := os.ReadFile(sessionFile)
	profileBefore, _ := os.ReadFile(filepath.Join(root, "profiles", "dev", "coder.json"))
	want := []string{"model_defaults was removed", `{"dev/coder":"openai/gpt-fast"}`, "profile file's model_default"}
	check := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", what)
		}
		for _, text := range want {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("%s: error %q lacks %q", what, err, text)
			}
		}
	}
	_, err := LoadSessionSettings(location, "dev/coder", "")
	check("load", err)
	_, err = SetLayoutModelDefault(location, "dev/coder", "openai/gpt-fast", "turn")
	check("model route", err)
	if after, _ := os.ReadFile(sessionFile); string(after) != string(before) {
		t.Fatal("a refused call changed session.json")
	}
	if after, _ := os.ReadFile(filepath.Join(root, "profiles", "dev", "coder.json")); string(after) != string(profileBefore) {
		t.Fatal("a refused call changed the profile file")
	}
}

// cwd may come from the root defaults, the session or the profile; the nearer level wins.
func TestLayoutCWDComesFromDefaultsThenSessionThenProfile(t *testing.T) {
	layout, location, root := sampleLayout(t)
	fromDefaults, fromSettings, fromProfile := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{fromDefaults, fromSettings, fromProfile} {
		if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("rules"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".jad", "subagents", "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".jad", "subagents", "x", "prompt.md"), []byte("p"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sessionCWD := ""
	editJSON(t, location.File, func(m map[string]any) {
		sessionCWD, _ = m["cwd"].(string)
		delete(m, "cwd")
	})
	layout.Defaults = map[string]json.RawMessage{"cwd": json.RawMessage(strconv.Quote(fromDefaults))}
	load := func() string {
		t.Helper()
		config, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", "")
		if err != nil {
			t.Fatal(err)
		}
		return config.WorkingDir
	}
	if got := load(); got != fromDefaults {
		t.Fatalf("defaults only: cwd = %q, want %q", got, fromDefaults)
	}
	editJSON(t, location.File, func(m map[string]any) { m["cwd"] = sessionCWD })
	if got := load(); got != sessionCWD {
		t.Fatalf("session top-level cwd must beat defaults: cwd = %q, want %q", got, sessionCWD)
	}
	editJSON(t, location.File, func(m map[string]any) {
		delete(m, "cwd")
		m["settings"] = map[string]any{"cwd": fromSettings}
	})
	if got := load(); got != fromSettings {
		t.Fatalf("session settings.cwd must beat defaults: cwd = %q, want %q", got, fromSettings)
	}
	editJSON(t, location.File, func(m map[string]any) { m["cwd"] = sessionCWD })
	editJSON(t, filepath.Join(root, "profiles", "review", "reviewer.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"cwd": fromProfile}
	})
	if got := load(); got != fromProfile {
		t.Fatalf("profile cwd must beat the session: cwd = %q, want %q", got, fromProfile)
	}
	// another profile of the same session is not affected
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.WorkingDir != sessionCWD {
		t.Fatalf("dev/coder: cwd = %q, want the session's %q", config.WorkingDir, sessionCWD)
	}
}

// A relative cwd is refused wherever it comes from.
func TestLayoutRefusesARelativeCWDInProfileSettings(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "review", "reviewer.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"cwd": "relative/dir"}
	})
	_, err := LoadLayoutSessionSettings(location, layout, "review/reviewer", "")
	if err == nil || !strings.Contains(err.Error(), "cwd must be an absolute path") {
		t.Fatalf("error = %v", err)
	}
}

// The schemas list the setting keys a settings object may carry; the loader has its own
// list. They must be the same list, or the schema allows what the loader refuses.
func TestLayoutSettingKeysMatchTheSchemas(t *testing.T) {
	want := make([]string, 0, len(layoutSettingKeys))
	for key := range layoutSettingKeys {
		want = append(want, key)
	}
	sort.Strings(want)
	settingData, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settingSchema struct {
		Defs struct {
			LayoutSettings struct {
				PropertyNames struct {
					Enum []string `json:"enum"`
				} `json:"propertyNames"`
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"layout_settings"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(settingData, &settingSchema); err != nil {
		t.Fatal(err)
	}
	shared := settingSchema.Defs.LayoutSettings
	got := append([]string(nil), shared.PropertyNames.Enum...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("layout_settings.propertyNames.enum = %v, loader keys = %v", got, want)
	}
	described := make([]string, 0, len(shared.Properties))
	for key := range shared.Properties {
		described = append(described, key)
	}
	sort.Strings(described)
	if strings.Join(described, ",") != strings.Join(want, ",") {
		t.Errorf("layout_settings.properties = %v, loader keys = %v", described, want)
	}
	// $refs are relative to the schema file: the settings folder holds setting.schema.json
	// itself, the profiles folder reaches it through ../settings.
	for _, file := range []struct{ name, property, ref string }{
		{"settings/session.schema.json", "settings", "setting.schema.json#/$defs/layout_settings"},
		{"profiles/profile.schema.json", "settings", "../settings/setting.schema.json#/$defs/layout_settings"},
		{"settings/root-setting.schema.json", "defaults", "setting.schema.json#/$defs/layout_settings"},
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", file.name))
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Ref string `json:"$ref"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		if ref := schema.Properties[file.property].Ref; ref != file.ref {
			t.Errorf("%s %s $ref = %q, want the shared layout_settings definition", file.name, file.property, ref)
		}
	}
}

// A relative env_file in a toolset is relative to the folder of the root setting.json (the
// global root), not to a session folder: a toolset is shared by many sessions.
func TestLayoutEnvFileIsRelativeToTheRootFolder(t *testing.T) {
	layout, location, root := sampleLayout(t)
	if err := os.WriteFile(filepath.Join(root, "env"), []byte("FROM_ROOT=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		native := m["native"].(map[string]any)
		native["exec"] = map[string]any{"env_file": "env"}
		native["tool_smith"] = map[string]any{"env_file": "env"}
	})
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "env")
	if config.NativeExec == nil || config.NativeExec.Child.EnvFile != want || config.NativeExec.Child.Env["FROM_ROOT"] != "1" {
		t.Fatalf("exec env file = %+v, want %s with FROM_ROOT", config.NativeExec, want)
	}
	if config.NativeToolSmith == nil || config.NativeToolSmith.Child.EnvFile != want {
		t.Fatalf("tool_smith env file = %+v, want %s", config.NativeToolSmith, want)
	}
	// an absolute path is left alone
	other := filepath.Join(t.TempDir(), "other.env")
	if err := os.WriteFile(other, []byte("OTHER=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		m["native"].(map[string]any)["exec"] = map[string]any{"env_file": other}
	})
	if config, err = LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err != nil || config.NativeExec.Child.EnvFile != other {
		t.Fatalf("absolute env file: %v, %+v", err, config.NativeExec)
	}
}

// A missing relative env_file names the path it looked at, so the user sees the root folder.
func TestLayoutEnvFileErrorNamesTheRootFolderPath(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		m["native"].(map[string]any)["exec"] = map[string]any{"env_file": "missing.env"}
	})
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "missing.env")) {
		t.Fatalf("error = %v, want the root folder path", err)
	}
}

// exec's own relative env_file in a toolset is relative to the root folder as well, and
// the layout loader hands exec the environment built from it.
func TestLayoutExecEnvFileIsRelativeToTheRootFolder(t *testing.T) {
	layout, location, root := sampleLayout(t)
	for name, content := range map[string]string{"smith.env": "WHO=tool_smith\n", "exec.env": "WHO=exec\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		native := m["native"].(map[string]any)
		native["tool_smith"] = map[string]any{"env_file": "smith.env"}
		native["exec"] = map[string]any{"env_file": "exec.env"}
	})
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.NativeExec == nil || config.NativeExec.Child.EnvFile != filepath.Join(root, "exec.env") || config.NativeExec.Child.Env["WHO"] != "exec" {
		t.Fatalf("exec = %+v", config.NativeExec)
	}
	if config.NativeToolSmith.Child.Env["WHO"] != "tool_smith" {
		t.Fatalf("tool_smith env = %v", config.NativeToolSmith.Child.Env)
	}
}

// defaults.env_file is the env_file of exec and tool_smith when the toolset names none; a
// tool's own env_file wins, and a tool the toolset lacks is not added.
func TestLayoutDefaultEnvFileFeedsExecAndToolSmith(t *testing.T) {
	layout, location, root := sampleLayout(t)
	if err := os.WriteFile(filepath.Join(root, "env"), []byte("FROM_DEFAULT=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "own.env")
	if err := os.WriteFile(own, []byte("OWN=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		native := m["native"].(map[string]any)
		native["exec"] = map[string]any{"env_file": own}
		native["tool_smith"] = map[string]any{}
	})
	layout.Defaults = map[string]json.RawMessage{"env_file": json.RawMessage(`"env"`)}
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "env")
	if config.NativeExec == nil || config.NativeExec.Child.EnvFile != own {
		t.Fatalf("exec = %+v, want its own %s", config.NativeExec, own)
	}
	if config.NativeToolSmith == nil || config.NativeToolSmith.Child.EnvFile != want || config.NativeToolSmith.Child.Env["FROM_DEFAULT"] != "1" {
		t.Fatalf("tool_smith = %+v, want env file %s", config.NativeToolSmith, want)
	}
}

// A toolset without tool_smith gets no tool_smith from the default.
func TestLayoutDefaultEnvFileAddsNoTool(t *testing.T) {
	layout, location, root := sampleLayout(t)
	if err := os.WriteFile(filepath.Join(root, "env"), []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	layout.Defaults = map[string]json.RawMessage{"env_file": json.RawMessage(`"env"`)}
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.NativeToolSmith != nil || config.ExtensionLSP != nil {
		t.Fatalf("tool_smith = %+v, lsp = %+v, want neither", config.NativeToolSmith, config.ExtensionLSP)
	}
}

// The nearest level wins: profile settings, then session settings, then root defaults.
func TestLayoutEnvFileNearestLevelWins(t *testing.T) {
	layout, location, root := sampleLayout(t)
	for _, name := range []string{"env", "session.env", "profile.env"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("A=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	layout.Defaults = map[string]json.RawMessage{"env_file": json.RawMessage(`"env"`)}
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		m["native"].(map[string]any)["exec"] = map[string]any{}
	})
	check := func(label, want string) {
		t.Helper()
		config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if config.NativeExec == nil || config.NativeExec.Child.EnvFile != filepath.Join(root, want) {
			t.Fatalf("%s: exec = %+v, want %s", label, config.NativeExec, want)
		}
	}
	check("defaults", "env")
	editJSON(t, location.File, func(m map[string]any) {
		m["settings"] = map[string]any{"env_file": "session.env"}
	})
	check("session", "session.env")
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"env_file": "profile.env"}
	})
	check("profile", "profile.env")
}

// A default that names a missing file fails and names the path it looked at.
func TestLayoutDefaultEnvFileMissingFileFails(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
		m["native"].(map[string]any)["exec"] = map[string]any{}
	})
	layout.Defaults = map[string]json.RawMessage{"env_file": json.RawMessage(`"nope.env"`)}
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "nope.env")) {
		t.Fatalf("error = %v", err)
	}
}

// Without a cwd anywhere, the layout fails and says where to set one; it does not fall back
// to the root folder.
func TestLayoutRequiresACWD(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	var cwd string
	editJSON(t, location.File, func(m map[string]any) {
		cwd = m["cwd"].(string)
		delete(m, "cwd")
	})
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), "cwd is required") || !strings.Contains(err.Error(), "defaults.cwd") {
		t.Fatalf("error = %v", err)
	}
	layout.Defaults = map[string]json.RawMessage{"cwd": json.RawMessage(strconv.Quote(cwd))}
	if _, err := LoadLayoutSessionSettings(location, layout, "dev/coder", ""); err != nil {
		t.Fatalf("with defaults.cwd: %v", err)
	}
}

func TestLayoutRefusesANullCWD(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	editJSON(t, location.File, func(m map[string]any) {
		delete(m, "cwd")
		m["settings"] = map[string]any{"cwd": nil}
	})
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), "cwd is required") {
		t.Fatalf("settings.cwd null: error = %v", err)
	}
}

// setAgentModel writes agent x's agent.json in the session cwd with the given model value
// (none when empty) and returns the cwd.
func setAgentModel(t *testing.T, location Location, model string) string {
	t.Helper()
	var cwd string
	editJSON(t, location.File, func(m map[string]any) { cwd = m["cwd"].(string) })
	agent := map[string]any{"description": "x"}
	if model != "" {
		agent["model"] = model
	}
	data, err := json.Marshal(agent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".jad", "subagents", "x", "agent.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return cwd
}

func subagentX(t *testing.T, config SessionConfig) NativeSubagentAgent {
	t.Helper()
	if config.NativeSubagent == nil {
		t.Fatal("no sub-agent settings")
	}
	agent, ok := config.NativeSubagent.Agent("x")
	if !ok {
		t.Fatal("agent x missing")
	}
	return agent
}

// In a layout session an agent's model is a model ID of the catalog, also one the calling
// profile does not list.
func TestLayoutSubagentModelIsAnID(t *testing.T) {
	layout, location, root := sampleLayout(t)
	setAgentModel(t, location, "cheap/haiku")
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(config.Models, ","), "cheap/haiku") {
		t.Fatalf("the profile lists cheap/haiku, so this test proves nothing: %v", config.Models)
	}
	if got, want := subagentX(t, config).ModelPath, filepath.Join(root, "models", "cheap", "haiku.json"); got != want {
		t.Fatalf("agent model path = %s, want %s", got, want)
	}
}

// An unknown ID fails the load and lists what exists.
func TestLayoutSubagentUnknownModelIDFails(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	setAgentModel(t, location, "cheap/nope")
	_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), "cheap/nope") || !strings.Contains(err.Error(), "cheap/haiku") || !strings.Contains(err.Error(), "agent x") {
		t.Fatalf("error = %v", err)
	}
}

// A value ending in .json is still a file path, relative to the agent's folder.
func TestLayoutSubagentModelFilePathStillWorks(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	cwd := setAgentModel(t, location, "own.json")
	own := filepath.Join(cwd, ".jad", "subagents", "x", "own.json")
	if err := os.WriteFile(own, []byte(`{"provider":"openai","model":"m"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := subagentX(t, config).ModelPath; got != own {
		t.Fatalf("agent model path = %s, want %s", got, own)
	}
}

// No model means the calling session's model.
func TestLayoutSubagentWithoutModelKeepsTheCallersModel(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	setAgentModel(t, location, "")
	config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := subagentX(t, config).ModelPath; got != "" {
		t.Fatalf("agent model path = %q, want empty", got)
	}
}

// Tool state (bash spill, records, tasks, fetch, processes, sub-agent runs, write/edit
// backups) lives under the session cwd, so the file tools reach it with no extra rule.
// The transcript and staging stay under the root state folder.
// The tool storage is next to the transcript in the state folder, not under the cwd.
func TestLayoutToolStorageIsUnderTheState(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	layout.State = filepath.Join(t.TempDir(), "state")
	config, err := LoadLayoutSessionSettings(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(layout.State, "default", "dev", "coder", "tools")
	if config.StoragePaths.ToolStorage != want {
		t.Fatalf("tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
	if !strings.HasPrefix(config.NativeExec.Child.Spill.StorageDir, want+string(filepath.Separator)) {
		t.Fatalf("exec spill = %s, want it under %s", config.NativeExec.Child.Spill.StorageDir, want)
	}
	if filepath.Dir(config.MessagesPath) != filepath.Dir(want) {
		t.Fatalf("messages = %s, want it beside the tool storage %s", config.MessagesPath, want)
	}
	if strings.HasPrefix(config.StoragePaths.ToolStorage, config.WorkingDir+string(filepath.Separator)) {
		t.Fatalf("tool storage %s is under the cwd %s", config.StoragePaths.ToolStorage, config.WorkingDir)
	}
}

// tool_storage_dir moves the tool storage: the nearest level wins, a relative path is
// relative to the folder settings paths resolve from (G without a workspace), {cwd}/... is
// relative to the cwd and an absolute path is used as it is.
func TestLayoutToolStorageDirIsConfigurable(t *testing.T) {
	layout, location, root := sampleLayout(t)
	layout.Defaults = map[string]json.RawMessage{"tool_storage_dir": json.RawMessage(`"from-defaults"`)}
	config, err := LoadLayoutSessionSettings(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "from-defaults", "default", "dev", "coder", "tools"); config.StoragePaths.ToolStorage != want {
		t.Fatalf("defaults: tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
	abs := filepath.Join(config.WorkingDir, "abs-tools")
	editJSON(t, filepath.Join(root, "sessions", "default.json"), func(m map[string]any) {
		m["settings"].(map[string]any)["tool_storage_dir"] = abs
	})
	config, err = LoadLayoutSessionSettings(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(abs, "default", "dev", "coder", "tools"); config.StoragePaths.ToolStorage != want {
		t.Fatalf("session: tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
	editJSON(t, filepath.Join(root, "sessions", "default.json"), func(m map[string]any) {
		m["settings"].(map[string]any)["tool_storage_dir"] = "{cwd}/local"
	})
	config, err = LoadLayoutSessionSettings(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(config.WorkingDir, "local", "default", "dev", "coder", "tools"); config.StoragePaths.ToolStorage != want {
		t.Fatalf("{cwd}: tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
}

// The profile's instructions come first in the prompt, then its documents, and the
// settings loader carries them to the config.
func TestLayoutProfileInstructionsComeBeforeThePromptDocuments(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["instructions"] = "You are the coder."
	})
	config, err := LoadLayoutSessionConfig(location, layout, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.Model.PromptText != "You are the coder.\n\nrules" {
		t.Fatalf("PromptText = %q, want the instructions, a blank line, then CLAUDE.md", config.Model.PromptText)
	}
	if config.Model.PromptRole != "developer" {
		t.Fatalf("PromptRole = %q", config.Model.PromptRole)
	}
	// Without instructions the prompt is the documents only, as before.
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) { delete(m, "instructions") })
	config, err = LoadLayoutSessionConfig(location, layout, "dev/coder", "")
	if err != nil || config.Model.PromptText != "rules" {
		t.Fatalf("PromptText = %q, err = %v", config.Model.PromptText, err)
	}
}

// A profile with instructions and no documents still gets a prompt.
func TestLayoutProfileInstructionsWithoutDocuments(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["instructions"] = "Only this."
		delete(m, "prompt_documents")
	})
	config, err := LoadLayoutSessionConfig(location, layout, "dev/coder", "")
	if err != nil || config.Model.PromptText != "Only this." {
		t.Fatalf("PromptText = %q, err = %v", config.Model.PromptText, err)
	}
}

// A non-string instructions is refused, null included: Go reads null into a string without an
// error, so it must not pass for empty. Like model_default, it is read from the selected
// profile only.
func TestLayoutProfileInstructionsMustBeAString(t *testing.T) {
	for name, value := range map[string]any{"number": 3, "null": nil, "bool": true, "list": []any{"a"}, "object": map[string]any{}} {
		t.Run(name, func(t *testing.T) {
			layout, location, root := sampleLayout(t)
			editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) { m["instructions"] = value })
			_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
			if err == nil || !strings.Contains(err.Error(), "instructions must be a string") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// Empty instructions are the same as none (T-101): an empty or blank string loads, gives no
// Instructions, and puts no blank paragraph before the prompt documents; without documents
// the prompt is empty.
func TestLayoutProfileInstructionsMayBeEmpty(t *testing.T) {
	for name, value := range map[string]string{"empty": "", "blank": "  \n\t "} {
		t.Run(name, func(t *testing.T) {
			layout, location, root := sampleLayout(t)
			file := filepath.Join(root, "profiles", "dev", "coder.json")
			editJSON(t, file, func(m map[string]any) { m["instructions"] = value })
			config, err := LoadLayoutSessionConfig(location, layout, "dev/coder", "")
			if err != nil {
				t.Fatal(err)
			}
			if config.Instructions != "" || config.Model.PromptText != "rules" {
				t.Fatalf("Instructions = %q, PromptText = %q, want none and the documents only", config.Instructions, config.Model.PromptText)
			}
			editJSON(t, file, func(m map[string]any) { delete(m, "prompt_documents") })
			config, err = LoadLayoutSessionConfig(location, layout, "dev/coder", "")
			if err != nil || config.Instructions != "" || config.Model.PromptText != "" {
				t.Fatalf("Instructions = %q, PromptText = %q, err = %v, want an empty prompt", config.Instructions, config.Model.PromptText, err)
			}
		})
	}
}

// The catalog write check (PUT /api/catalog/profiles) judges instructions like the loader.
func TestValidateProfileFileInstructions(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{})
	layout := Layout{Models: fixture.ModelsDir, Tools: filepath.Join(fixture.GlobalDir, "tools")}
	path := filepath.Join(fixture.Root, "profiles", "dev", "coder.json")
	body := func(instructions string) []byte {
		return []byte(`{"models":["openai/default"],"model_default":"openai/default","instructions":` + instructions + `}`)
	}
	for _, accepted := range []string{`""`, `"  "`, `"text"`} {
		if err := validateProfileFile(layout, path, body(accepted)); err != nil {
			t.Fatalf("instructions %s: %v", accepted, err)
		}
	}
	for _, refused := range []string{`null`, `3`, `true`, `[]`, `{}`} {
		err := validateProfileFile(layout, path, body(refused))
		if err == nil || !strings.Contains(err.Error(), "instructions must be a string") {
			t.Fatalf("instructions %s: error = %v", refused, err)
		}
	}
}

// A model file with instructions fails to load and says where the text goes now, so the
// text a model file used to carry is never silently dropped.
func TestLayoutModelFileInstructionsAreRefused(t *testing.T) {
	layout, location, root := sampleLayout(t)
	editJSON(t, filepath.Join(root, "models", "openai", "gpt-deep.json"), func(m map[string]any) {
		m["instructions"] = "old text"
	})
	_, err := LoadLayoutSessionConfig(location, layout, "dev/coder", "")
	if err == nil || !strings.Contains(err.Error(), "gpt-deep.json: instructions was removed from the model file; put the text in the profile's instructions") {
		t.Fatalf("error = %v", err)
	}
	// A model the profile does not use, and a request-level key of the same name, are not
	// affected by this rule.
	editJSON(t, filepath.Join(root, "models", "openai", "gpt-deep.json"), func(m map[string]any) { delete(m, "instructions") })
	editJSON(t, filepath.Join(root, "models", "cheap", "haiku.json"), func(m map[string]any) { m["instructions"] = "unused model" })
	if _, err := LoadLayoutSessionConfig(location, layout, "dev/coder", ""); err != nil {
		t.Fatalf("a model file the run does not load must not matter: %v", err)
	}
}

// session_files is a settings key of the root defaults, the session and the profile; the
// nearer level wins and objects merge key by key.
func TestLayoutSessionFilesComeFromDefaultsSessionAndProfile(t *testing.T) {
	layout, location, root := sampleLayout(t)
	load := func() SessionFileListingSettings {
		t.Helper()
		config, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
		if err != nil {
			t.Fatal(err)
		}
		return config.SessionFiles
	}
	if got := load(); !got.Enabled || got.MaxDepth != 12 || got.MaxResults != 2000 || got.IncludeHidden || !got.IncludeDirectories {
		t.Fatalf("defaults = %+v", got)
	}

	layout.Defaults = map[string]json.RawMessage{"session_files": json.RawMessage(`{"max_depth":3,"include_hidden":true,"include_directories":false,"max_results":50}`)}
	if got := load(); got.MaxDepth != 3 || !got.IncludeHidden || got.IncludeDirectories || got.MaxResults != 50 || !got.Enabled {
		t.Fatalf("from defaults = %+v", got)
	}

	editJSON(t, location.File, func(m map[string]any) {
		m["settings"] = map[string]any{"session_files": map[string]any{"max_depth": 5, "ignore_directories": []any{"a", "b"}}}
	})
	got := load()
	if got.MaxDepth != 5 || !got.IncludeHidden || got.MaxResults != 50 || strings.Join(got.IgnoreDirectories, ",") != "a,b" {
		t.Fatalf("session over defaults = %+v (max_depth 5, include_hidden and max_results from defaults, ignore list replaced)", got)
	}

	editJSON(t, filepath.Join(root, "profiles", "dev", "coder.json"), func(m map[string]any) {
		m["settings"] = map[string]any{"session_files": map[string]any{"enabled": false}}
	})
	got = load()
	if got.Enabled || got.MaxDepth != 5 {
		t.Fatalf("profile over session = %+v (enabled false, max_depth 5 kept)", got)
	}
}

// A bad session_files value is a config error that names the key, from every level.
func TestLayoutSessionFilesErrors(t *testing.T) {
	for name, tc := range map[string]struct{ value, want string }{
		"not an object":  {`3`, "session_files"},
		"enabled string": {`{"enabled":"no"}`, "session_files.enabled must be a boolean"},
		"folders string": {`{"include_directories":"yes"}`, "session_files.include_directories must be a boolean"},
		"depth too big":  {`{"max_depth":65}`, "session_files.max_depth must be a safe integer between 0 and 64"},
		"ignore blank":   {`{"ignore_directories":[" "]}`, "session_files.ignore_directories[0] must be a non-empty string"},
	} {
		t.Run(name, func(t *testing.T) {
			layout, location, _ := sampleLayout(t)
			layout.Defaults = map[string]json.RawMessage{"session_files": json.RawMessage(tc.value)}
			_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A profile's name reaches the config for every profile in the session's scope, the selected
// one and the others alike; a profile without a name, or with a blank one, has no entry.
func TestLayoutProfileNamesReachTheConfig(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	editJSON(t, filepath.Join(layout.Profiles, "dev", "coder.json"), func(m map[string]any) { m["name"] = "  Coder  " })
	editJSON(t, filepath.Join(layout.Profiles, "review", "reviewer.json"), func(m map[string]any) { m["name"] = "   " })
	for _, selected := range []string{"dev/coder", "review/reviewer"} {
		config, err := LoadLayoutSessionConfig(location, layout, selected, "")
		if err != nil {
			t.Fatalf("%s: %v", selected, err)
		}
		if got := config.ProfileNames; len(got) != 1 || got["dev/coder"] != "Coder" {
			t.Errorf("selected %s: ProfileNames = %v, want only dev/coder = Coder", selected, got)
		}
	}
}

func TestListCatalogFilesReportsTheNameAProfileSets(t *testing.T) {
	layout, _, _ := sampleLayout(t)
	editJSON(t, filepath.Join(layout.Profiles, "dev", "coder.json"), func(m map[string]any) { m["name"] = "Coder" })
	editJSON(t, filepath.Join(layout.Profiles, "review", "reviewer.json"), func(m map[string]any) { m["name"] = 7 })
	files, err := ListCatalogFiles(layout, CatalogProfiles)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, file := range files {
		got[file.ID] = file.Name
	}
	if len(got) != 2 || got["dev/coder"] != "Coder" || got["review/reviewer"] != "" {
		t.Fatalf("names = %v, want dev/coder = Coder and review/reviewer unnamed", got)
	}
	models, err := ListCatalogFiles(layout, CatalogModels)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range models {
		if file.Name != "" {
			t.Errorf("model %s has a name %q; only sessions and profiles report one", file.ID, file.Name)
		}
	}
}

func TestLayoutProfileNameMustBeAString(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	editJSON(t, filepath.Join(layout.Profiles, "dev", "coder.json"), func(m map[string]any) { m["name"] = 7 })
	if _, err := LoadLayoutSessionConfig(location, layout, "dev/coder", ""); err == nil || !strings.Contains(err.Error(), "name") {
		t.Fatalf("a numeric profile name must be refused naming the key: %v", err)
	}
}

func TestLayoutRefusesTheRemovedApprovalKeysByName(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		layout, location, _ := sampleLayout(t)
		layout.Defaults = map[string]json.RawMessage{"approval": json.RawMessage(`{"default":"ask"}`)}
		_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
		if err == nil || !strings.Contains(err.Error(), "settings.approval was removed") {
			t.Fatalf("err = %v, want a named removed-key error", err)
		}
	})
	t.Run("toolset native tool", func(t *testing.T) {
		layout, location, root := sampleLayout(t)
		editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
			m["native"].(map[string]any)["exec"] = map[string]any{"approval": "off"}
		})
		_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
		if err == nil || !strings.Contains(err.Error(), "tools.native.exec.approval was removed") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("toolset mcp server", func(t *testing.T) {
		layout, location, root := sampleLayout(t)
		editJSON(t, filepath.Join(root, "tools", "coding", "full.json"), func(m map[string]any) {
			m["mcp"].(map[string]any)["code/zvec-grep"] = map[string]any{"approval": "off"}
		})
		_, err := LoadLayoutSessionSettings(location, layout, "dev/coder", "")
		if err == nil || !strings.Contains(err.Error(), "approval was removed") {
			t.Fatalf("err = %v", err)
		}
	})
}
