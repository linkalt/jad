package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// providersA are the providers of the workspace, session, profile and run groups, built
// through the real registry so the tests also see the registered order.
func providersA() []Provider { return Providers }

type builtEnv struct {
	env      map[string]string
	manifest map[string]any
	dir      string
	res      Result
	write    WriteResult
}

// buildAndWrite builds with the given providers, a stat that sees the listed paths, and a
// Readable that refuses the listed ones, then writes into a fresh scratch directory.
func buildAndWrite(t *testing.T, src Source, providers []Provider, exist []string, unreadable ...string) builtEnv {
	t.Helper()
	logger, _ := captureLogger()
	src.Readable = func(path string) bool { return !slices.Contains(unreadable, path) }
	res := BuildWithOptions(src, Options{Providers: providers, Stat: fakeStatFor(exist...), Logger: logger})
	dir := t.TempDir()
	wr := res.Write(dir)
	raw, err := os.ReadFile(filepath.Join(dir, ContextFileBasename))
	if err != nil {
		t.Fatalf("ReadFile(context.json): %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("Unmarshal(context.json): %v", err)
	}
	return builtEnv{env: res.Env(dir), manifest: manifest, dir: dir, res: res, write: wr}
}

func (b builtEnv) section(t *testing.T, name string) map[string]any {
	t.Helper()
	section, ok := b.manifest[name].(map[string]any)
	if !ok {
		t.Fatalf("manifest has no %q section: %v", name, b.manifest)
	}
	return section
}

func (b builtEnv) hasSection(name string) bool {
	_, ok := b.manifest[name]
	return ok
}

// pathEntry reads a {"path","readable"} manifest entry.
func pathEntry(t *testing.T, section map[string]any, key string) PathEntry {
	t.Helper()
	entry, ok := section[key].(map[string]any)
	if !ok {
		t.Fatalf("manifest section has no path entry %q: %v", key, section)
	}
	path, _ := entry["path"].(string)
	readable, _ := entry["readable"].(bool)
	return PathEntry{Path: path, Readable: readable}
}

func wantEnv(t *testing.T, env map[string]string, name, want string) {
	t.Helper()
	if got, ok := env[name]; !ok || got != want {
		t.Fatalf("%s = %q (set %v), want %q", name, got, ok, want)
	}
}

func wantUnset(t *testing.T, env map[string]string, names ...string) {
	t.Helper()
	for _, name := range names {
		if got, ok := env[name]; ok {
			t.Fatalf("%s = %q, want it unset", name, got)
		}
	}
}

func workspaceLayout() *sessionfs.Layout {
	return &sessionfs.Layout{
		GlobalDir:        "/g",
		RootSetting:      "/g/global.json",
		Workspace:        "/w",
		WorkspaceSetting: "/w/.jad/workspace.json",
		Profiles:         "/g/profiles",
		Models:           "/g/models",
		Tools:            "/g/tools",
		MCP:              "/g/mcp",
	}
}

func TestProvidersRegisteredInCatalogOrder(t *testing.T) {
	var sections []string
	var names []string
	for _, p := range providersA() {
		spec := p.Spec()
		sections = append(sections, spec.Section)
		for _, v := range spec.Variables {
			names = append(names, v.Name)
		}
	}
	if want := []string{"workspace", "session", "profile", "subagent", "model", "tools", "prompt", "run"}; !slices.Equal(sections, want) {
		t.Fatalf("sections = %v, want %v", sections, want)
	}
	want := []string{
		"JAD_GLOBAL_DIR", "JAD_GLOBAL_FILE", "JAD_WORKSPACE_DIR", "JAD_WORKSPACE_FILE", "JAD_WORK_ROOT",
		"JAD_SESSION_FILE", "JAD_SESSION_STATE_DIR", "JAD_MESSAGES_FILE", "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_DIR", "JAD_SUBAGENTS_STATE_DIR",
		"JAD_PROFILE_FILE", "JAD_PROFILE_DIR", "JAD_PROFILE_DATA_DIR", "JAD_SETTINGS_FILE",
		"JAD_SUBAGENT_SOURCE", "JAD_SUBAGENT_RUN_DIR", "JAD_SUBAGENT_FILE", "JAD_SUBAGENT_DEPTH", "JAD_PARENT_RUN_DIR",
		"JAD_MODEL_FILE", "JAD_MODEL_BASE_FILE", "JAD_MODEL_RESOLVED_FILE", "JAD_REASONING_EFFORT", "JAD_MODEL_CONFIGURED_FILE",
		"JAD_TOOLSET_FILES", "JAD_TOOLS_FILE", "JAD_TOOL_DEFINITION_FILES",
		"JAD_PROMPT_FILES", "JAD_SYSTEM_PROMPT_FILE",
		"JAD_AGENT_KIND", "JAD_PLAN_MODE", "JAD_EXECUTABLE",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("variables = %v, want %v", names, want)
	}
	if err := ValidateRegistry(Providers); err != nil {
		t.Fatalf("ValidateRegistry: %v", err)
	}
}

func TestProviderSpecsAreStatic(t *testing.T) {
	for _, p := range providersA() {
		first, second := p.Spec(), p.Spec()
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("%s: Spec() differs between calls", first.Section)
		}
		if len(first.Variables) > 0 && &first.Variables[0] == &second.Variables[0] {
			t.Fatalf("%s: Spec() shares its variable slice between calls", first.Section)
		}
	}
}

func TestWorkspaceProviderSetsPathsAndCatalogs(t *testing.T) {
	src := Source{
		WorkRoot: "/w/.jad/worktrees/t1",
		Run:      &tools.RunInfo{Layout: workspaceLayout()},
	}
	exist := []string{"/g", "/g/global.json", "/w", "/w/.jad/workspace.json", "/w/.jad/worktrees/t1", "/g/profiles", "/g/models", "/g/tools", "/g/mcp"}
	b := buildAndWrite(t, src, []Provider{workspaceProvider{}}, exist)

	wantEnv(t, b.env, "JAD_GLOBAL_DIR", "/g")
	wantEnv(t, b.env, "JAD_GLOBAL_FILE", "/g/global.json")
	wantEnv(t, b.env, "JAD_WORKSPACE_DIR", "/w")
	wantEnv(t, b.env, "JAD_WORKSPACE_FILE", "/w/.jad/workspace.json")
	// Worktree isolation: the work root is the worktree, the workspace is still W.
	wantEnv(t, b.env, "JAD_WORK_ROOT", "/w/.jad/worktrees/t1")

	section := b.section(t, "workspace")
	if got := pathEntry(t, section, "dir"); got != (PathEntry{Path: "/w", Readable: true}) {
		t.Fatalf("manifest dir = %+v", got)
	}
	if got := pathEntry(t, section, "work_root"); got.Path != "/w/.jad/worktrees/t1" || !got.Readable {
		t.Fatalf("manifest work_root = %+v", got)
	}
	catalogs, _ := section["catalogs"].(map[string]any)
	for key, want := range map[string]string{"profiles": "/g/profiles", "models": "/g/models", "tools": "/g/tools", "mcp": "/g/mcp"} {
		if got := pathEntry(t, catalogs, key); got != (PathEntry{Path: want, Readable: true}) {
			t.Fatalf("catalogs.%s = %+v", key, got)
		}
	}
}

func TestWorkspaceProviderUnreadableMissingAndAbsent(t *testing.T) {
	src := Source{
		WorkRoot: "/w",
		Run:      &tools.RunInfo{Layout: workspaceLayout()},
	}
	// /g and the profiles catalog are unreadable, /g/global.json and the other catalogs do
	// not exist.
	exist := []string{"/g", "/w", "/w/.jad/workspace.json", "/g/profiles"}
	b := buildAndWrite(t, src, []Provider{workspaceProvider{}}, exist, "/g", "/g/profiles")

	wantUnset(t, b.env, "JAD_GLOBAL_DIR", "JAD_GLOBAL_FILE")
	wantEnv(t, b.env, "JAD_WORKSPACE_DIR", "/w")
	section := b.section(t, "workspace")
	if got := pathEntry(t, section, "global_dir"); got != (PathEntry{Path: "/g", Readable: false}) {
		t.Fatalf("unreadable global_dir manifest = %+v, want readable false", got)
	}
	if _, ok := section["global_file"]; ok {
		t.Fatalf("a missing global file must not be in the manifest: %v", section)
	}
	catalogs, _ := section["catalogs"].(map[string]any)
	if got := pathEntry(t, catalogs, "profiles"); got.Readable {
		t.Fatalf("unreadable catalog recorded as readable: %+v", got)
	}
	if _, ok := catalogs["models"]; ok {
		t.Fatalf("a missing catalog must not be in the manifest: %v", catalogs)
	}
}

func TestWorkspaceProviderOutsideWorkspaceLayout(t *testing.T) {
	layout := workspaceLayout()
	layout.Workspace, layout.WorkspaceSetting, layout.RootSetting = "", "", ""
	src := Source{WorkRoot: "/work", Run: &tools.RunInfo{Layout: layout}}
	b := buildAndWrite(t, src, []Provider{workspaceProvider{}}, []string{"/g", "/work"})

	wantEnv(t, b.env, "JAD_GLOBAL_DIR", "/g")
	wantEnv(t, b.env, "JAD_WORK_ROOT", "/work")
	wantUnset(t, b.env, "JAD_WORKSPACE_DIR", "JAD_WORKSPACE_FILE", "JAD_GLOBAL_FILE")
}

func TestWorkspaceProviderIgnoresRelativePaths(t *testing.T) {
	layout := workspaceLayout()
	layout.GlobalDir = "relative/g"
	src := Source{WorkRoot: "rel", Run: &tools.RunInfo{Layout: layout}}
	b := buildAndWrite(t, src, []Provider{workspaceProvider{}}, []string{"relative/g", "rel"})
	wantUnset(t, b.env, "JAD_GLOBAL_DIR", "JAD_WORK_ROOT")
}

func sessionRun() *tools.RunInfo {
	return &tools.RunInfo{
		SessionName:  "project",
		MessagesFile: func() string { return "/w/.jad/sessions/project/messages.jsonl" },
		Config: &sessionfs.SessionConfig{
			SettingPath: "/w/.jad/sessions/project.json",
			StateDir:    "/state/project",
		},
	}
}

func TestSessionProviderSetsPathsAndName(t *testing.T) {
	b := buildAndWrite(t, Source{Run: sessionRun()}, []Provider{sessionProvider{}},
		[]string{"/w/.jad/sessions/project.json", "/state/project", "/w/.jad/sessions/project/messages.jsonl"})

	wantEnv(t, b.env, "JAD_SESSION_FILE", "/w/.jad/sessions/project.json")
	wantEnv(t, b.env, "JAD_SESSION_STATE_DIR", "/state/project")
	wantEnv(t, b.env, "JAD_MESSAGES_FILE", "/w/.jad/sessions/project/messages.jsonl")
	section := b.section(t, "session")
	if section["name"] != "project" {
		t.Fatalf("session name = %v", section["name"])
	}
	if got := pathEntry(t, section, "messages_file"); !got.Readable {
		t.Fatalf("messages_file = %+v", got)
	}
}

func TestSessionProviderUnreadableAndMissing(t *testing.T) {
	// The state folder is unreadable (sandbox), the messages file is not there yet.
	b := buildAndWrite(t, Source{Run: sessionRun()}, []Provider{sessionProvider{}},
		[]string{"/w/.jad/sessions/project.json", "/state/project"}, "/state/project")

	wantEnv(t, b.env, "JAD_SESSION_FILE", "/w/.jad/sessions/project.json")
	wantUnset(t, b.env, "JAD_SESSION_STATE_DIR", "JAD_MESSAGES_FILE")
	section := b.section(t, "session")
	if got := pathEntry(t, section, "state_dir"); got != (PathEntry{Path: "/state/project", Readable: false}) {
		t.Fatalf("state_dir = %+v, want readable false", got)
	}
	if _, ok := section["messages_file"]; ok {
		t.Fatalf("a missing messages file must not be in the manifest: %v", section)
	}
}

func TestSessionProviderSubagentTranscript(t *testing.T) {
	run := sessionRun()
	dir := ""
	run.MessagesFile = func() string {
		if dir == "" {
			return ""
		}
		return filepath.Join(dir, "messages.jsonl")
	}
	// The sub-agent's folder is not made yet: the file is not known, so it is unset.
	b := buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, []string{"/state/project"})
	wantUnset(t, b.env, "JAD_MESSAGES_FILE")

	dir = "/w/.jad/sessions/project/sub_1"
	b = buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, []string{"/w/.jad/sessions/project/sub_1/messages.jsonl"})
	wantEnv(t, b.env, "JAD_MESSAGES_FILE", "/w/.jad/sessions/project/sub_1/messages.jsonl")
}

const settingsSecret = "sk-live-0123456789abcdef"

func profileRun() *tools.RunInfo {
	return &tools.RunInfo{
		Layout:     workspaceLayout(),
		ProfileKey: "dev/coder",
		Config: &sessionfs.SessionConfig{
			ProfilePath:    "/w/profiles/dev/coder.json",
			ProfileOwnDir:  "/w/.jad/profile-own/dev/coder",
			ProfileDataDir: "/w/.jad/data/profiles/dev/coder",
			ProfileTools:   sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"read"}, Deny: []string{"exec"}},
			SettingSources: &sessionfs.SettingSources{
				Layers: []sessionfs.SettingLayer{
					{Name: sessionfs.SettingLayerBuiltIn},
					{Name: sessionfs.SettingLayerGlobal, File: "/g/global.json"},
					{Name: sessionfs.SettingLayerWorkspace, File: "/w/.jad/workspace.json"},
					{Name: sessionfs.SettingLayerSession, File: "/w/.jad/sessions/project.json"},
					{Name: sessionfs.SettingLayerProfile, File: "/w/profiles/dev/coder.json"},
				},
				Effective: map[string]json.RawMessage{
					"mcp_servers":     json.RawMessage(`{"x":{"url":"https://user:` + settingsSecret + `@host.example/mcp","env":{"TOKEN":"` + settingsSecret + `"},"headers":{"Authorization":"Bearer ` + settingsSecret + `"},"env_file":"/w/secrets.env","api_key_env":"MY_KEY"}}`),
					"max_tool_rounds": json.RawMessage(`12`),
				},
			},
		},
	}
}

var profileExist = []string{
	"/w/profiles/dev/coder.json", "/w/.jad/profile-own/dev/coder", "/w/.jad/data/profiles/dev/coder",
	"/g/global.json", "/w/.jad/workspace.json", "/w/.jad/sessions/project.json",
}

func TestProfileProviderSetsPathsLayersAndTools(t *testing.T) {
	b := buildAndWrite(t, Source{Run: profileRun()}, []Provider{profileProvider{}}, profileExist)

	wantEnv(t, b.env, "JAD_PROFILE_FILE", "/w/profiles/dev/coder.json")
	wantEnv(t, b.env, "JAD_PROFILE_DIR", "/w/.jad/profile-own/dev/coder")
	wantEnv(t, b.env, "JAD_PROFILE_DATA_DIR", "/w/.jad/data/profiles/dev/coder")
	wantEnv(t, b.env, "JAD_SETTINGS_FILE", filepath.Join(b.dir, "settings.json"))

	section := b.section(t, "profile")
	if section["key"] != "dev/coder" {
		t.Fatalf("profile key = %v", section["key"])
	}
	if section["settings_snapshot"] != filepath.Join(b.dir, "settings.json") {
		t.Fatalf("settings_snapshot = %v", section["settings_snapshot"])
	}
	layers, _ := section["setting_layers"].([]any)
	type layer struct {
		name string
		file string
	}
	var got []layer
	for _, raw := range layers {
		entry := raw.(map[string]any)
		l := layer{name: entry["name"].(string)}
		if file, ok := entry["file"].(map[string]any); ok {
			l.file = file["path"].(string)
			if file["readable"] != true {
				t.Fatalf("layer %s file not readable: %v", l.name, file)
			}
		}
		got = append(got, l)
	}
	want := []layer{
		{"built-in", ""}, {"global", "/g/global.json"}, {"workspace", "/w/.jad/workspace.json"},
		{"session", "/w/.jad/sessions/project.json"}, {"profile", "/w/profiles/dev/coder.json"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("setting_layers = %+v, want %+v", got, want)
	}
	toolsEntry, _ := section["tools"].(map[string]any)
	if !reflect.DeepEqual(toolsEntry["allow"], []any{"read"}) || !reflect.DeepEqual(toolsEntry["deny"], []any{"exec"}) {
		t.Fatalf("profile tools = %v", toolsEntry)
	}
}

func TestProfileProviderSettingsSnapshotIsRedacted(t *testing.T) {
	run := profileRun()
	sources := run.Config.SettingSources
	before := string(sources.Effective["mcp_servers"])
	b := buildAndWrite(t, Source{Run: run, Secrets: []string{settingsSecret}}, []Provider{profileProvider{}}, profileExist)
	if len(b.write.Unset) != 0 {
		t.Fatalf("unexpected unset variables: %+v", b.write)
	}
	raw, err := os.ReadFile(filepath.Join(b.dir, "settings.json"))
	if err != nil {
		t.Fatalf("ReadFile(settings.json): %v", err)
	}
	text := string(raw)
	if strings.Contains(text, settingsSecret) {
		t.Fatalf("settings snapshot leaks a secret: %s", text)
	}
	var snapshot struct {
		MaxRounds int `json:"max_tool_rounds"`
		Servers   map[string]struct {
			URL       string            `json:"url"`
			Env       map[string]string `json:"env"`
			Headers   map[string]string `json:"headers"`
			EnvFile   string            `json:"env_file"`
			APIKeyEnv string            `json:"api_key_env"`
		} `json:"mcp_servers"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("snapshot is not JSON: %v\n%s", err, text)
	}
	server := snapshot.Servers["x"]
	if snapshot.MaxRounds != 12 {
		t.Fatalf("max_tool_rounds = %d, want the effective value", snapshot.MaxRounds)
	}
	if server.Env["TOKEN"] != RedactedPlaceholder || server.Headers["Authorization"] != RedactedPlaceholder {
		t.Fatalf("env/headers values not redacted: %+v", server)
	}
	if server.EnvFile != "/w/secrets.env" || server.APIKeyEnv != "MY_KEY" {
		t.Fatalf("env_file path and api_key_env name must be kept: %+v", server)
	}
	if strings.Contains(server.URL, "user:") {
		t.Fatalf("URL userinfo kept: %q", server.URL)
	}
	// Redaction never edits the run's own settings.
	if after := string(sources.Effective["mcp_servers"]); after != before {
		t.Fatalf("redaction changed the run's effective settings:\n%s\n%s", before, after)
	}
}

func TestProfileProviderUnreadableMissingAndNoSources(t *testing.T) {
	run := profileRun()
	b := buildAndWrite(t, Source{Run: run}, []Provider{profileProvider{}},
		[]string{"/w/profiles/dev/coder.json", "/w/.jad/profile-own/dev/coder"}, "/w/.jad/profile-own/dev/coder")
	wantEnv(t, b.env, "JAD_PROFILE_FILE", "/w/profiles/dev/coder.json")
	wantUnset(t, b.env, "JAD_PROFILE_DIR", "JAD_PROFILE_DATA_DIR")
	section := b.section(t, "profile")
	if got := pathEntry(t, section, "dir"); got.Readable {
		t.Fatalf("unreadable profile dir recorded as readable: %+v", got)
	}
	if _, ok := section["data_dir"]; ok {
		t.Fatalf("a missing data dir must not be in the manifest: %v", section)
	}

	// A run without setting sources has no settings snapshot and no variable for it.
	run = profileRun()
	run.Config.SettingSources = nil
	b = buildAndWrite(t, Source{Run: run}, []Provider{profileProvider{}}, profileExist)
	wantUnset(t, b.env, "JAD_SETTINGS_FILE")
	if _, err := os.Stat(filepath.Join(b.dir, "settings.json")); err == nil {
		t.Fatalf("settings.json written without setting sources")
	}
	if _, ok := b.section(t, "profile")["setting_layers"]; ok {
		t.Fatalf("setting_layers recorded without setting sources")
	}
}

func TestProfileProviderSettingsSnapshotFailureUnsetsOnlyItsVariable(t *testing.T) {
	run := profileRun()
	logger, _ := captureLogger()
	res := BuildWithOptions(Source{Run: run, Readable: func(string) bool { return true }}, Options{
		Providers: []Provider{profileProvider{}},
		Stat:      fakeStatFor(profileExist...),
		Logger:    logger,
		WriteFile: func(path string, data []byte) error {
			if strings.HasSuffix(path, "settings.json") {
				return os.ErrPermission
			}
			return os.WriteFile(path, data, 0o600)
		},
	})
	wr := res.Write(t.TempDir())
	if !slices.Equal(wr.Unset, []string{"JAD_SETTINGS_FILE"}) {
		t.Fatalf("Unset = %v, want only JAD_SETTINGS_FILE", wr.Unset)
	}
}

// N5: a layout without a workspace setting file (the global-scope copy still carries the
// workspace layer's file) must never report a workspace setting file or layer.
func TestProfileProviderOmitsWorkspaceLayerWithoutWorkspaceSetting(t *testing.T) {
	run := profileRun()
	layout := workspaceLayout()
	layout.Workspace, layout.WorkspaceSetting = "", ""
	run.Layout = layout

	b := buildAndWrite(t, Source{Run: run}, []Provider{profileProvider{}}, profileExist)
	layers, _ := b.section(t, "profile")["setting_layers"].([]any)
	var names []string
	for _, raw := range layers {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	if want := []string{"built-in", "global", "session", "profile"}; !slices.Equal(names, want) {
		t.Fatalf("layers = %v, want %v (no workspace layer)", names, want)
	}
	if strings.Contains(string(mustReadFile(t, filepath.Join(b.dir, ContextFileBasename))), "workspace.json") {
		t.Fatalf("manifest names the workspace setting file")
	}

	// Without any layout the workspace layer is left out as well.
	run.Layout = nil
	b = buildAndWrite(t, Source{Run: run}, []Provider{profileProvider{}}, profileExist)
	if strings.Contains(string(mustReadFile(t, filepath.Join(b.dir, ContextFileBasename))), "workspace.json") {
		t.Fatalf("manifest names the workspace setting file without a layout")
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return raw
}

func TestRunProviderKindAndPlanMode(t *testing.T) {
	cases := []struct {
		name     string
		depth    int
		plan     bool
		wantKind string
		wantPlan string
	}{
		{"profile", 0, false, "profile", "0"},
		{"profile plan mode", 0, true, "profile", "1"},
		{"child", 1, false, "subagent", "0"},
		{"grandchild in plan mode", 2, true, "subagent", "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := buildAndWrite(t, Source{AgentDepth: tc.depth, OwnerPlanMode: tc.plan}, []Provider{runProvider{}}, nil)
			wantEnv(t, b.env, "JAD_AGENT_KIND", tc.wantKind)
			wantEnv(t, b.env, "JAD_PLAN_MODE", tc.wantPlan)
			section := b.section(t, "run")
			if section["kind"] != tc.wantKind || section["plan_mode"] != tc.plan {
				t.Fatalf("run section = %v", section)
			}
		})
	}
}

// A run without RunInfo (L1) reports what the call itself knows and leaves the rest unset;
// it is never an error.
func TestProvidersWithoutRunInfoLeaveVariablesUnset(t *testing.T) {
	logger, logs := captureLogger()
	src := Source{WorkRoot: "/w", Readable: func(string) bool { return true }}
	res := BuildWithOptions(src, Options{Providers: Providers, Stat: fakeStatFor("/w"), Logger: logger})
	env := res.Env("/scratch")

	wantEnv(t, env, "JAD_WORK_ROOT", "/w")
	wantEnv(t, env, "JAD_AGENT_KIND", "profile")
	wantEnv(t, env, "JAD_PLAN_MODE", "0")
	wantUnset(t, env,
		"JAD_GLOBAL_DIR", "JAD_GLOBAL_FILE", "JAD_WORKSPACE_DIR", "JAD_WORKSPACE_FILE",
		"JAD_SESSION_FILE", "JAD_SESSION_STATE_DIR", "JAD_MESSAGES_FILE",
		"JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_DIR", "JAD_SUBAGENTS_STATE_DIR", "JAD_EXECUTABLE",
		"JAD_PROFILE_FILE", "JAD_PROFILE_DIR", "JAD_PROFILE_DATA_DIR", "JAD_SETTINGS_FILE")
	if logs.Len() != 0 {
		t.Fatalf("nil RunInfo must not warn: %s", logs.String())
	}
	dir := t.TempDir()
	if wr := res.Write(dir); len(wr.Errors) != 0 || len(wr.Unset) != 0 {
		t.Fatalf("Write() = %+v", wr)
	}
	// A RunInfo without Config or Layout is the same.
	src.Run = &tools.RunInfo{}
	res = BuildWithOptions(src, Options{Providers: Providers, Stat: fakeStatFor("/w"), Logger: logger})
	if env := res.Env("/scratch"); env["JAD_SESSION_FILE"] != "" || env["JAD_PROFILE_FILE"] != "" {
		t.Fatalf("empty RunInfo set variables: %v", env)
	}
	if logs.Len() != 0 {
		t.Fatalf("empty RunInfo must not warn: %s", logs.String())
	}
}

// The providers of this step register every variable once, and the full registry builds
// without a warning for a fully populated run.
func TestProvidersAFullRunBuildsCleanly(t *testing.T) {
	run := profileRun()
	run.SessionName = "project"
	run.MessagesFile = func() string { return "/m/messages.jsonl" }
	run.Config.SettingPath = "/w/.jad/sessions/project.json"
	run.Config.StateDir = "/state/project"
	exist := append(slices.Clone(profileExist), "/g", "/w", "/m/messages.jsonl", "/state/project", "/g/profiles", "/g/models", "/g/tools", "/g/mcp")
	logger, logs := captureLogger()
	res := BuildWithOptions(Source{Run: run, WorkRoot: "/w", Readable: func(string) bool { return true }},
		Options{Providers: Providers, Stat: fakeStatFor(exist...), Logger: logger})
	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Errors) != 0 || logs.Len() != 0 {
		t.Fatalf("Write() = %+v, logs = %s", wr, logs.String())
	}
	var manifest struct {
		Variables []VariableInfo `json:"variables"`
	}
	if err := json.Unmarshal(mustReadFile(t, filepath.Join(dir, ContextFileBasename)), &manifest); err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, v := range manifest.Variables {
		set[v.Name] = v.Set
	}
	for _, name := range []string{"JAD_GLOBAL_DIR", "JAD_WORK_ROOT", "JAD_SESSION_FILE", "JAD_MESSAGES_FILE", "JAD_PROFILE_FILE", "JAD_SETTINGS_FILE", "JAD_AGENT_KIND", "JAD_PLAN_MODE"} {
		if !set[name] {
			t.Fatalf("variable %s not reported set in the manifest: %v", name, set)
		}
	}
}

func backupRun() *tools.RunInfo {
	run := sessionRun()
	run.Config.StoragePaths.MessagesBackup = "/custom/backup/messages.old.jsonl"
	run.Config.NativeSubagent = &sessionfs.NativeSubagentSettings{
		StorageDir:          "/w/.jad/state/subagents",
		ConfiguredAgentDirs: []string{"/g/subagents", "/w/.jad/subagents"},
		AgentDirs:           []string{"/g/subagents"},
	}
	return run
}

var backupExist = []string{
	"/custom/backup/messages.old.jsonl", "/w/.jad/state/subagents", "/g/subagents", "/w/.jad/subagents",
}

func manifestPathList(t *testing.T, section map[string]any, key string) []PathEntry {
	t.Helper()
	raw, ok := section[key].([]any)
	if !ok {
		t.Fatalf("manifest section has no path list %q: %v", key, section)
	}
	var out []PathEntry
	for _, item := range raw {
		m := item.(map[string]any)
		path, _ := m["path"].(string)
		readable, _ := m["readable"].(bool)
		out = append(out, PathEntry{Path: path, Readable: readable})
	}
	return out
}

func TestSessionProviderBackupAndSubagentsDirs(t *testing.T) {
	b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, backupExist)
	wantEnv(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "/custom/backup/messages.old.jsonl")
	wantEnv(t, b.env, "JAD_SUBAGENTS_STATE_DIR", "/w/.jad/state/subagents")
	wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents"+string(os.PathListSeparator)+"/w/.jad/subagents")
	section := b.section(t, "session")
	if got := pathEntry(t, section, "messages_backup_file"); got != (PathEntry{Path: "/custom/backup/messages.old.jsonl", Readable: true}) {
		t.Fatalf("messages_backup_file = %+v", got)
	}
	if got := pathEntry(t, section, "subagents_state_dir"); got != (PathEntry{Path: "/w/.jad/state/subagents", Readable: true}) {
		t.Fatalf("subagents_state_dir = %+v", got)
	}
	want := []PathEntry{{Path: "/g/subagents", Readable: true}, {Path: "/w/.jad/subagents", Readable: true}}
	if got := manifestPathList(t, section, "subagents_dir"); !slices.Equal(got, want) {
		t.Fatalf("subagents_dir = %+v, want %+v", got, want)
	}
}

func TestSessionProviderSubagentsDirSources(t *testing.T) {
	t.Run("single dir has no separator", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, []string{"/g/subagents"})
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents")
	})
	t.Run("falls back to AgentDirs", func(t *testing.T) {
		run := backupRun()
		run.Config.NativeSubagent.ConfiguredAgentDirs = nil
		b := buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, backupExist)
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents")
	})
	t.Run("configured dirs win over AgentDirs", func(t *testing.T) {
		run := backupRun()
		run.Config.NativeSubagent.AgentDirs = []string{"/other"}
		b := buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, append([]string{"/other"}, backupExist...))
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents"+string(os.PathListSeparator)+"/w/.jad/subagents")
	})
	t.Run("unreadable dir is dropped from env but recorded", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, backupExist, "/w/.jad/subagents")
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents")
		want := []PathEntry{{Path: "/g/subagents", Readable: true}, {Path: "/w/.jad/subagents", Readable: false}}
		if got := manifestPathList(t, b.section(t, "session"), "subagents_dir"); !slices.Equal(got, want) {
			t.Fatalf("subagents_dir = %+v, want %+v", got, want)
		}
	})
	t.Run("all unreadable", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, backupExist, "/g/subagents", "/w/.jad/subagents")
		wantUnset(t, b.env, "JAD_SUBAGENTS_DIR")
		for _, e := range manifestPathList(t, b.section(t, "session"), "subagents_dir") {
			if e.Readable {
				t.Fatalf("entry %+v must be unreadable", e)
			}
		}
	})
	t.Run("none exist", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, []string{"/w/.jad/state/subagents"})
		wantUnset(t, b.env, "JAD_SUBAGENTS_DIR")
		if _, ok := b.section(t, "session")["subagents_dir"]; ok {
			t.Fatal("subagents_dir must not be in the manifest")
		}
	})
	t.Run("no dirs configured", func(t *testing.T) {
		run := backupRun()
		run.Config.NativeSubagent.ConfiguredAgentDirs = nil
		run.Config.NativeSubagent.AgentDirs = nil
		b := buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, backupExist)
		wantUnset(t, b.env, "JAD_SUBAGENTS_DIR")
		wantEnv(t, b.env, "JAD_SUBAGENTS_STATE_DIR", "/w/.jad/state/subagents")
	})
}

func TestSessionProviderBackupAndSubagentsStateDirUnsetCases(t *testing.T) {
	t.Run("empty backup path and no NativeSubagent", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: sessionRun()}, []Provider{sessionProvider{}}, backupExist)
		wantUnset(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_DIR", "JAD_SUBAGENTS_STATE_DIR")
		section := b.section(t, "session")
		for _, key := range []string{"messages_backup_file", "subagents_dir", "subagents_state_dir"} {
			if _, ok := section[key]; ok {
				t.Fatalf("%s must not be in the manifest: %v", key, section)
			}
		}
	})
	t.Run("empty subagent storage dir", func(t *testing.T) {
		run := backupRun()
		run.Config.NativeSubagent.StorageDir = ""
		b := buildAndWrite(t, Source{Run: run}, []Provider{sessionProvider{}}, backupExist)
		wantEnv(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "/custom/backup/messages.old.jsonl")
		wantUnset(t, b.env, "JAD_SUBAGENTS_STATE_DIR")
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents"+string(os.PathListSeparator)+"/w/.jad/subagents")
	})
	t.Run("missing on disk", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, nil)
		wantUnset(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_DIR", "JAD_SUBAGENTS_STATE_DIR")
	})
	t.Run("unreadable under the sandbox", func(t *testing.T) {
		b := buildAndWrite(t, Source{Run: backupRun()}, []Provider{sessionProvider{}}, backupExist,
			"/custom/backup/messages.old.jsonl", "/w/.jad/state/subagents")
		wantUnset(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_STATE_DIR")
		section := b.section(t, "session")
		if got := pathEntry(t, section, "messages_backup_file"); got.Readable {
			t.Fatalf("messages_backup_file = %+v, want readable false", got)
		}
		if got := pathEntry(t, section, "subagents_state_dir"); got.Readable {
			t.Fatalf("subagents_state_dir = %+v, want readable false", got)
		}
	})
	t.Run("sub-agent run gets agent dirs but no backup or state dir", func(t *testing.T) {
		// The backup and the run-state folder belong to the profile; the agent definition
		// folders are the same for a sub-agent run.
		run := backupRun()
		run.Subagent = &tools.SubagentRunInfo{Name: "scout", RunID: "sub_1", Depth: 1, RunDir: func() string { return "/w/.jad/state/subagents/sub_1" }}
		run.MessagesFile = func() string { return "/w/.jad/state/subagents/sub_1/messages.jsonl" }
		b := buildAndWrite(t, Source{Run: run, AgentDepth: 1}, []Provider{sessionProvider{}},
			append([]string{"/w/.jad/state/subagents/sub_1/messages.jsonl"}, backupExist...))
		wantEnv(t, b.env, "JAD_MESSAGES_FILE", "/w/.jad/state/subagents/sub_1/messages.jsonl")
		wantEnv(t, b.env, "JAD_SUBAGENTS_DIR", "/g/subagents"+string(os.PathListSeparator)+"/w/.jad/subagents")
		wantUnset(t, b.env, "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_STATE_DIR")
		section := b.section(t, "session")
		for _, key := range []string{"messages_backup_file", "subagents_state_dir"} {
			if _, ok := section[key]; ok {
				t.Fatalf("%s must not be in the manifest of a sub-agent run: %v", key, section)
			}
		}
		if _, ok := section["subagents_dir"]; !ok {
			t.Fatalf("subagents_dir missing from the sub-agent manifest: %v", section)
		}
	})
}
