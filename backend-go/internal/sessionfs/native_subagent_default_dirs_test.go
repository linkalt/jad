package sessionfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func TestDefaultSubagentAgentDirs(t *testing.T) {
	for name, tc := range map[string]struct {
		root Root
		want []string
	}{
		"no folders":           {Root{}, nil},
		"global only":          {Root{GlobalJadRoot: "/g"}, []string{"/g/subagents"}},
		"layout without W":     {Root{GlobalJadRoot: "/g", Layout: &Layout{}}, []string{"/g/subagents"}},
		"global and workspace": {Root{GlobalJadRoot: "/g", Layout: &Layout{GlobalDir: "/g", Workspace: "/w"}}, []string{"/g/subagents", "/w/.jad/subagents"}},
		"layout global wins":   {Root{GlobalJadRoot: "/old", Layout: &Layout{GlobalDir: "/g/", Workspace: "/w/"}}, []string{"/g/subagents", "/w/.jad/subagents"}},
		"workspace only":       {Root{Layout: &Layout{Workspace: "/w"}}, []string{"/w/.jad/subagents"}},
		"same folder once":     {Root{GlobalJadRoot: "/w/.jad", Layout: &Layout{GlobalDir: "/w/.jad", Workspace: "/w"}}, []string{"/w/.jad/subagents"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := defaultSubagentAgentDirs(tc.root)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("defaults = %v, want %v", got, tc.want)
			}
		})
	}
}

// loadWithDefaults loads a subagent section with the default folders root/global and
// root/workspace, and cwd root.
func loadWithDefaults(t *testing.T, root, subagent string) (*NativeSubagentSettings, error) {
	t.Helper()
	defaults := []string{filepath.Join(root, "global"), filepath.Join(root, "workspace")}
	return normalizeNativeSubagentSettingsWithDefaults(subagentSettingsFor(subagent), filepath.Join(root, "setting.json"), root, "", defaults, promptDocumentDirs{})
}

func promptOf(t *testing.T, settings *NativeSubagentSettings, name string) string {
	t.Helper()
	agent, ok := settings.Agent(name)
	if !ok {
		t.Fatalf("agent %s is missing from %v", name, agentNames(settings))
	}
	return agent.PromptText
}

// Without agents_dir the session reads <global>/subagents, then <workspace>/.jad/subagents.
func TestSubagentDefaultDirsAreGlobalThenWorkspace(t *testing.T) {
	root := subagentTree(t, map[string]string{
		"global/g/prompt.md":    "global.",
		"workspace/w/prompt.md": "workspace.",
	})
	for _, setting := range []string{`{}`, `{"agents_dir":null}`, `{"agents":null}`, `{"agents_dir":[]}`} {
		got, err := loadWithDefaults(t, root, setting)
		if err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
		want := []string{filepath.Join(root, "global"), filepath.Join(root, "workspace")}
		if strings.Join(got.AgentDirs, "|") != strings.Join(want, "|") || strings.Join(got.ConfiguredAgentDirs, "|") != strings.Join(want, "|") {
			t.Fatalf("%s: AgentDirs = %v, ConfiguredAgentDirs = %v, want %v", setting, got.AgentDirs, got.ConfiguredAgentDirs, want)
		}
		if names := strings.Join(agentNames(got), ","); names != "g,w" {
			t.Fatalf("%s: agents = %s, want g,w", setting, names)
		}
	}
}

// A default folder that does not exist is skipped, whatever agents_dir_missing_ok says, but
// stays a place a new agent can go; one that is a file is an error.
func TestSubagentMissingDefaultDirsAreSkippedAndFilesRefused(t *testing.T) {
	root := subagentTree(t, map[string]string{"workspace/w/prompt.md": "workspace."})
	got, err := loadWithDefaults(t, root, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.AgentDirs) != 1 || got.AgentDirs[0] != filepath.Join(root, "workspace") {
		t.Fatalf("AgentDirs = %v, want only the workspace folder", got.AgentDirs)
	}
	if len(got.ConfiguredAgentDirs) != 2 || got.ConfiguredAgentDirs[0] != filepath.Join(root, "global") {
		t.Fatalf("ConfiguredAgentDirs = %v, want both default folders", got.ConfiguredAgentDirs)
	}

	root = subagentTree(t, map[string]string{"global": "I am a file."})
	_, err = loadWithDefaults(t, root, `{"agents_dir_missing_ok":true}`)
	if err == nil || !strings.Contains(err.Error(), "default agents folder is not a directory: "+filepath.Join(root, "global")) {
		t.Fatalf("error = %v", err)
	}
}

// Configured paths, relative (from the cwd) or absolute, follow the two defaults.
func TestSubagentCustomDirsAreAppendedAfterTheDefaults(t *testing.T) {
	root := subagentTree(t, map[string]string{
		"global/g/prompt.md":    "global.",
		"workspace/w/prompt.md": "workspace.",
		"rel/r/prompt.md":       "relative.",
		"abs/x/prompt.md":       "absolute.",
	})
	abs := filepath.Join(root, "abs")
	got, err := loadWithDefaults(t, root, `{"agents_dir":["rel",`+quoteJSON(abs)+`]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "global"), filepath.Join(root, "workspace"), filepath.Join(root, "rel"), abs}
	if strings.Join(got.AgentDirs, "|") != strings.Join(want, "|") || strings.Join(got.ConfiguredAgentDirs, "|") != strings.Join(want, "|") {
		t.Fatalf("AgentDirs = %v, ConfiguredAgentDirs = %v, want %v", got.AgentDirs, got.ConfiguredAgentDirs, want)
	}
	if names := strings.Join(agentNames(got), ","); names != "g,w,r,x" {
		t.Fatalf("agents = %s, want g,w,r,x", names)
	}
	// A configured folder that is missing stays an error unless agents_dir_missing_ok.
	if _, err := loadWithDefaults(t, root, `{"agents_dir":["nowhere"]}`); err == nil || !strings.Contains(err.Error(), "agents_dir[0] is not a directory") {
		t.Fatalf("missing custom folder: %v", err)
	}
}

func quoteJSON(value string) string {
	return `"` + strings.ReplaceAll(value, `\`, `\\`) + `"`
}

// workspace beats global, a configured folder beats both, two configured folders clash
// unless agents_dir_override, and an inline agent is never replaced.
func TestSubagentDefaultTiersOverrideInOrder(t *testing.T) {
	root := subagentTree(t, map[string]string{
		"global/a/prompt.md":    "global a.",
		"global/b/prompt.md":    "global b.",
		"workspace/a/prompt.md": "workspace a.",
		"workspace/c/prompt.md": "workspace c.",
		"one/a/prompt.md":       "one a.",
		"two/a/prompt.md":       "two a.",
		"two/d/prompt.md":       "two d.",
	})
	got, err := loadWithDefaults(t, root, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(agentNames(got), ","); names != "a,b,c" || promptOf(t, got, "a") != "workspace a." {
		t.Fatalf("agents = %s, a = %q, want a,b,c with the workspace's a", names, promptOf(t, got, "a"))
	}

	got, err = loadWithDefaults(t, root, `{"agents_dir":["one"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(agentNames(got), ","); names != "a,b,c" || promptOf(t, got, "a") != "one a." {
		t.Fatalf("agents = %s, a = %q, want a,b,c with the configured a, in place", names, promptOf(t, got, "a"))
	}

	if _, err := loadWithDefaults(t, root, `{"agents_dir":["one","two"]}`); err == nil || !strings.Contains(err.Error(), "agent a is defined twice") {
		t.Fatalf("two configured folders, error = %v", err)
	}
	got, err = loadWithDefaults(t, root, `{"agents_dir_override":true,"agents_dir":["one","two"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(agentNames(got), ","); names != "a,b,c,d" || promptOf(t, got, "a") != "two a." {
		t.Fatalf("agents = %s, a = %q, want a,b,c,d with two's a", names, promptOf(t, got, "a"))
	}

	_, err = loadWithDefaults(t, root, `{"agents":{"a":{"description":"x"}}}`)
	if err == nil || !strings.Contains(err.Error(), "agent a is defined twice") {
		t.Fatalf("inline against a default folder, error = %v", err)
	}
}

// An agents_dir entry that is a default folder is read once; a repeat inside agents_dir is
// still an error; a relative entry from another cwd is its own folder.
func TestSubagentCustomDirEqualToADefaultIsReadOnce(t *testing.T) {
	root := subagentTree(t, map[string]string{"workspace/w/prompt.md": "workspace.", "global/g/prompt.md": "global."})
	got, err := loadWithDefaults(t, root, `{"agents_dir":["workspace","./global"]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "global"), filepath.Join(root, "workspace")}
	if strings.Join(got.AgentDirs, "|") != strings.Join(want, "|") || strings.Join(got.ConfiguredAgentDirs, "|") != strings.Join(want, "|") {
		t.Fatalf("AgentDirs = %v, ConfiguredAgentDirs = %v, want %v", got.AgentDirs, got.ConfiguredAgentDirs, want)
	}
	if names := strings.Join(agentNames(got), ","); names != "g,w" {
		t.Fatalf("agents = %s, want g,w", names)
	}
	_, err = loadWithDefaults(t, root, `{"agents_dir":["workspace","./workspace"]}`)
	if err == nil || !strings.Contains(err.Error(), "agents_dir lists "+filepath.Join(root, "workspace")+" twice") {
		t.Fatalf("repeat, error = %v", err)
	}

	// The same relative entry from a cwd other than the workspace is a different folder.
	other := filepath.Join(root, "other")
	writeFileT(t, filepath.Join(other, "workspace", "o", "prompt.md"), "other.")
	got, err = normalizeNativeSubagentSettingsWithDefaults(subagentSettingsFor(`{"agents_dir":["workspace"]}`), filepath.Join(root, "setting.json"), other, "",
		[]string{filepath.Join(root, "global"), filepath.Join(root, "workspace")}, promptDocumentDirs{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.AgentDirs) != 3 || got.AgentDirs[2] != filepath.Join(other, "workspace") {
		t.Fatalf("AgentDirs = %v, want the cwd's workspace folder last", got.AgentDirs)
	}
}

// A toolset with an empty subagent object and no agents_dir loads the default folders of a
// real layout (G/subagents, W/.jad/subagents) and a relative agents_dir after them, from the
// session cwd.
func TestLayoutSubagentDefaultsAreGlobalWorkspaceThenCustom(t *testing.T) {
	cwd := t.TempDir()
	fixture := layouttest.Write(t, layouttest.Spec{CWD: cwd, Native: map[string]any{"subagent": map[string]any{"agents_dir": []string{"extra"}, "agents_dir_missing_ok": true}}})
	writeFileT(t, filepath.Join(fixture.GlobalDir, "subagents", "gl", "prompt.md"), "global.")
	writeFileT(t, filepath.Join(fixture.Root, "subagents", "ws", "prompt.md"), "workspace.")
	writeFileT(t, filepath.Join(cwd, "extra", "ex", "prompt.md"), "extra.")
	backdateTree(t, fixture.Root, fixture.GlobalDir, cwd)
	config, _ := stampedLoad(t, fixture)
	if config.NativeSubagent == nil {
		t.Fatal("no subagent settings")
	}
	want := []string{filepath.Join(fixture.GlobalDir, "subagents"), filepath.Join(fixture.Root, "subagents"), filepath.Join(cwd, "extra")}
	if got := config.NativeSubagent.AgentDirs; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("AgentDirs = %v, want %v", got, want)
	}
	if names := strings.Join(agentNames(config.NativeSubagent), ","); names != "gl,ws,ex" {
		t.Fatalf("agents = %s, want gl,ws,ex", names)
	}

	// With neither agents_dir nor agents, only the defaults are read, and a missing one is fine.
	bare := layouttest.Write(t, layouttest.Spec{Native: map[string]any{"subagent": map[string]any{}}})
	writeFileT(t, filepath.Join(bare.Root, "subagents", "ws", "prompt.md"), "workspace.")
	backdateTree(t, bare.Root, bare.GlobalDir, bare.CWD)
	config, _ = stampedLoad(t, bare)
	if config.NativeSubagent == nil {
		t.Fatal("no subagent settings")
	}
	if names := strings.Join(agentNames(config.NativeSubagent), ","); names != "ws" {
		t.Fatalf("agents = %s, want ws", names)
	}
	if got := config.NativeSubagent.ConfiguredAgentDirs; len(got) != 2 || got[0] != filepath.Join(bare.GlobalDir, "subagents") {
		t.Fatalf("ConfiguredAgentDirs = %v, want the global and workspace folders", got)
	}
}

// A default folder that did not exist when the settings loaded is watched: creating an
// agent in it makes the stamp stale.
func TestSettingsStampSeesAnAgentInAMissingDefaultFolder(t *testing.T) {
	for name, dir := range map[string]func(layouttest.Fixture) string{
		"global":    func(f layouttest.Fixture) string { return filepath.Join(f.GlobalDir, "subagents") },
		"workspace": func(f layouttest.Fixture) string { return filepath.Join(f.Root, "subagents") },
	} {
		t.Run(name, func(t *testing.T) {
			fixture := layouttest.Write(t, layouttest.Spec{Native: map[string]any{"subagent": map[string]any{}}})
			backdateTree(t, fixture.Root, fixture.GlobalDir, fixture.CWD)
			folder := dir(fixture)
			if _, err := os.Stat(folder); !os.IsNotExist(err) {
				t.Fatalf("%s exists before the test: %v", folder, err)
			}
			config, stamp := stampedLoad(t, fixture)
			if config.NativeSubagent == nil || len(config.NativeSubagent.Agents) != 0 {
				t.Fatalf("subagent = %+v, want no agent", config.NativeSubagent)
			}
			writeFileT(t, filepath.Join(folder, "helper", "prompt.md"), "be brief")
			if stamp.Current() {
				t.Errorf("stamp is current after an agent folder was created in the missing default %s folder", name)
			}
		})
	}
}
