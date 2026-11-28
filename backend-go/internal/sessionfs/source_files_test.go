package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// Each setting layer records the file it was read from: the layout's loader knows the global
// file, the workspace file, the session file and the profile file, and the built-in layer has
// none.
func TestSettingLayersKeepTheirFiles(t *testing.T) {
	f := newWSFixture(t)
	f.globalJSON(t, `{"defaults":{"max_tool_rounds":5}}`)
	w := f.workspace(t, "proj", `{"defaults":{"max_parallel_tool_calls":3}}`)
	session, err := wsSession(t, wsMustLoad(t, f, w), "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		SettingLayerBuiltIn:   "",
		SettingLayerGlobal:    filepath.Join(f.global, "global.json"),
		SettingLayerWorkspace: filepath.Join(w, ".jad", "workspace.json"),
		SettingLayerSession:   filepath.Join(w, ".jad", "sessions", "s1.json"),
		SettingLayerProfile:   filepath.Join(w, ".jad", "profiles", "dev", "coder.json"),
	}
	got := map[string]string{}
	for _, layer := range session.SettingSources.Layers {
		got[layer.Name] = layer.File
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("layer files = %v, want %v", got, want)
	}
	if session.SettingPath != want[SettingLayerSession] || session.ProfilePath != want[SettingLayerProfile] {
		t.Fatalf("SettingPath %q ProfilePath %q do not match the layer files", session.SettingPath, session.ProfilePath)
	}
}

// A global scope that has no global file leaves the global layer without one.
func TestSettingLayerWithoutAGlobalFileHasNone(t *testing.T) {
	f := newWSFixture(t)
	w := f.workspace(t, "proj", `{"schema_version":2}`)
	session, err := wsSession(t, wsMustLoad(t, f, w), "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, layer := range session.SettingSources.Layers {
		if layer.Name == SettingLayerGlobal && layer.File != "" {
			t.Fatalf("global layer file = %q, want none: there is no global.json", layer.File)
		}
	}
}

// The retained files never reach a JSON output: a layer, an agent, a definition and a
// configuration marshal as they did before.
func TestRetainedSourceFilesStayOutOfJSON(t *testing.T) {
	layer, err := json.Marshal(SettingLayer{Name: "x", File: "/secret/layer.json"})
	if err != nil || strings.Contains(string(layer), "layer.json") {
		t.Fatalf("layer JSON = %s (%v)", layer, err)
	}
	agent, err := json.Marshal(NativeSubagentAgent{Name: "a", SourcePath: "/secret/agent.json"})
	if err != nil || strings.Contains(string(agent), "agent.json") {
		t.Fatalf("agent JSON = %s (%v)", agent, err)
	}
	config, err := json.Marshal(SessionConfig{Instructions: "secret-inline-prompt", ToolsetFiles: []ToolsetFile{{ID: "a/b", Path: "/secret/toolset.json"}}})
	if err != nil || strings.Contains(string(config), "toolset.json") || strings.Contains(string(config), "secret-inline-prompt") {
		t.Fatalf("config JSON = %s (%v)", config, err)
	}
}

func toolsetPaths(files []ToolsetFile) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.ID+"="+file.Path)
	}
	return paths
}

// The profile's toolset files come in the order they are applied: the first listed wins a
// clash, so it comes first.
func TestProfileToolsetFilesFollowTheListOrder(t *testing.T) {
	files := map[string]string{"a/one": imageToolset("11", ""), "b/two": imageToolset("22", `,"skill":{}`)}
	for name, order := range map[string][]string{"listed": {"a/one", "b/two"}, "reversed": {"b/two", "a/one"}} {
		t.Run(name, func(t *testing.T) {
			fixture := layouttest.Write(t, profileSpec(order))
			for id, text := range files {
				writeToolsetFile(t, fixture, id, text)
			}
			config := loadFixtureSession(t, fixture)
			var want []string
			for _, id := range order {
				want = append(want, id+"="+filepath.Join(fixture.GlobalDir, "tools", filepath.FromSlash(id)+".json"))
			}
			if got := toolsetPaths(config.ToolsetFiles); !reflect.DeepEqual(got, want) {
				t.Fatalf("ToolsetFiles = %v, want %v", got, want)
			}
		})
	}
}

// A file that two entries select is listed once, at its first position (the order the merge
// uses), and a profile without a toolset lists none.
func TestProfileToolsetFilesListAFileOnce(t *testing.T) {
	fixture := layouttest.Write(t, profileSpec([]string{"a/one", "a/*"}))
	writeToolsetFile(t, fixture, "a/one", imageToolset("11", ""))
	writeToolsetFile(t, fixture, "a/two", `{"extension":{"skill":{}}}`)
	config := loadFixtureSession(t, fixture)
	dir := filepath.Join(fixture.GlobalDir, "tools", "a")
	want := []string{"a/one=" + filepath.Join(dir, "one.json"), "a/two=" + filepath.Join(dir, "two.json")}
	if got := toolsetPaths(config.ToolsetFiles); !reflect.DeepEqual(got, want) {
		t.Fatalf("ToolsetFiles = %v, want %v", got, want)
	}

	bare := loadFixtureSession(t, layouttest.Write(t, layouttest.Spec{}))
	if len(bare.ToolsetFiles) != 0 {
		t.Fatalf("a profile without a toolset lists %v", bare.ToolsetFiles)
	}
}

// load_tool.toolset files are applied after the profile's own list and are marked.
func TestToolsetFilesMarkTheLoadToolToolsets(t *testing.T) {
	spec := layouttest.Spec{
		Extension: map[string]any{"read_image": map[string]any{}}, Native: map[string]any{"load_tool": map[string]any{"toolset": []any{"extra/search"}}},
	}
	fixture := layouttest.Write(t, spec)
	writeToolsetFile(t, fixture, "extra/search", `{"extension":{"web_search":{"provider":"tavily"}}}`)
	config := loadFixtureSession(t, fixture)
	want := []ToolsetFile{
		{ID: "coding/default", Path: filepath.Join(fixture.GlobalDir, "tools", "coding", "default.json")},
		{ID: "extra/search", Path: filepath.Join(fixture.GlobalDir, "tools", "extra", "search.json"), FromLoadTool: true},
	}
	if !reflect.DeepEqual(config.ToolsetFiles, want) {
		t.Fatalf("ToolsetFiles = %+v, want %+v", config.ToolsetFiles, want)
	}
}

// An agent's toolset keeps its own files, in the priority order of that agent's list, apart
// from the profile's.
func TestAgentToolsetFilesAreKeptPerAgentToolset(t *testing.T) {
	agent := map[string]any{"toolset": []string{"b/two", "a/one"}}
	fixture := layouttest.Write(t, toolsetSpec(agent))
	writeToolsetFile(t, fixture, "a/one", imageToolset("11", ""))
	writeToolsetFile(t, fixture, "b/two", imageToolset("22", `,"skill":{}`))
	config := loadFixtureSession(t, fixture)
	tools := filepath.Join(fixture.GlobalDir, "tools")
	derived, ok := config.AgentToolsets["b/two+a/one"]
	if !ok {
		t.Fatalf("AgentToolsets = %v", config.AgentToolsets)
	}
	want := []string{"b/two=" + filepath.Join(tools, "b", "two.json"), "a/one=" + filepath.Join(tools, "a", "one.json")}
	if got := toolsetPaths(derived.ToolsetFiles); !reflect.DeepEqual(got, want) {
		t.Fatalf("agent ToolsetFiles = %v, want %v", got, want)
	}
	wantProfile := []string{"coding/default=" + filepath.Join(tools, "coding", "default.json")}
	if got := toolsetPaths(config.ToolsetFiles); !reflect.DeepEqual(got, wantProfile) {
		t.Fatalf("profile ToolsetFiles = %v, want %v after the agent toolset was composed", got, wantProfile)
	}
}

// An inline agent is defined in the toolset file that gave the subagent tool, the first one
// when two name it; the settings cannot carry tools, so there is no other file.
func TestInlineAgentSourceIsTheToolsetThatDefinesIt(t *testing.T) {
	fixture := layouttest.Write(t, toolsetSpec(map[string]any{}))
	config := loadFixtureSession(t, fixture)
	agent, ok := config.NativeSubagent.Agent("finder")
	if !ok {
		t.Fatal("no finder agent")
	}
	if want := filepath.Join(fixture.GlobalDir, "tools", "coding", "default.json"); agent.SourcePath != want {
		t.Fatalf("SourcePath = %q, want %q", agent.SourcePath, want)
	}

	spec := profileSpec([]string{"a/one", "b/two"})
	files := map[string]string{
		"a/one": `{"native":{"async":{},"subagent":{"agents":{"first":{}}}}}`,
		"b/two": `{"native":{"async":{},"subagent":{"agents":{"second":{}}}}}`,
	}
	fixture = layouttest.Write(t, spec)
	for id, text := range files {
		writeToolsetFile(t, fixture, id, text)
	}
	config = loadFixtureSession(t, fixture)
	if len(config.NativeSubagent.Agents) != 1 || config.NativeSubagent.Agents[0].Name != "first" {
		t.Fatalf("agents = %+v, want the first toolset's agent only", config.NativeSubagent.Agents)
	}
	if want := filepath.Join(fixture.GlobalDir, "tools", "a", "one.json"); config.NativeSubagent.Agents[0].SourcePath != want {
		t.Fatalf("SourcePath = %q, want %q", config.NativeSubagent.Agents[0].SourcePath, want)
	}
}

// A folder agent's file is its agent.json, or its prompt.md when it has no agent.json, and
// the file does not change the agent's JSON (the subagent fingerprint).
func TestFolderAgentSourceIsItsDefinitionFile(t *testing.T) {
	folder := t.TempDir()
	prompt := filepath.Join(folder, subagentDirPromptFile)
	if err := os.WriteFile(prompt, []byte("be brief"), 0o600); err != nil {
		t.Fatal(err)
	}
	agent, err := loadSubagentFolder("brief", folder, subagentPromptSource{})
	if err != nil {
		t.Fatal(err)
	}
	if agent.SourcePath != prompt {
		t.Fatalf("SourcePath = %q, want the prompt %q", agent.SourcePath, prompt)
	}
	settings := filepath.Join(folder, subagentDirSettingsFile)
	if err := os.WriteFile(settings, []byte(`{"schema_version":1,"description":"d"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withSettings, err := loadSubagentFolder("brief", folder, subagentPromptSource{})
	if err != nil {
		t.Fatal(err)
	}
	if withSettings.SourcePath != settings {
		t.Fatalf("SourcePath = %q, want %q", withSettings.SourcePath, settings)
	}
	before, _ := json.Marshal(withSettings)
	withSettings.SourcePath = ""
	after, _ := json.Marshal(withSettings)
	if string(before) != string(after) {
		t.Fatalf("the source file changes the agent's JSON:\n%s\n%s", before, after)
	}
}
