package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// {workspace_dir} and {profile_state} are known sandbox placeholders; {work_root} is not (T-069 D4, G2).
func TestSandboxPlaceholdersNameTheWorkspaceAndProfileState(t *testing.T) {
	for _, value := range []string{"{workspace_dir}", "{workspace_dir}/docs", "{profile_state}", "{profile_state}/tools"} {
		if err := checkSandboxPlaceholders(value); err != nil {
			t.Errorf("%s: %v", value, err)
		}
	}
	err := checkSandboxPlaceholders("{work_root}")
	if err == nil || !strings.Contains(err.Error(), "{workspace_dir}, {profile_state}") {
		t.Fatalf("{work_root}: %v", err)
	}
}

// A place fills {workspace_dir} with W and {profile_state} with the profile's state folder,
// while {workspace} stays the working directory; an empty value leaves the path out.
func TestSandboxPlaceExpandsTheWorkspaceDirApartFromTheWorkspace(t *testing.T) {
	place := SandboxPlace{Workspace: "/w/sub", CWD: "/w/sub", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	expand := place.Expander()
	for value, want := range map[string]string{
		"{workspace}":           "/w/sub",
		"{workspace_dir}":       "/w",
		"{workspace_dir}/docs":  "/w/docs",
		"{profile_state}":       "/w/.jad/state/s1/dev/coder",
		"{profile_state}/tools": "/w/.jad/state/s1/dev/coder/tools",
	} {
		if got := expand(value); got != want {
			t.Errorf("%s = %q, want %q", value, got, want)
		}
	}
	empty := SandboxPlace{Workspace: "/w", CWD: "/w"}.Expander()
	for _, value := range []string{"{workspace_dir}", "{profile_state}/tools"} {
		if got := empty(value); got != "" {
			t.Errorf("%s without a value = %q, want it left out", value, got)
		}
	}
}

// Narrowing compares {workspace_dir} and {profile_state} expanded: a child may not reach W or
// the profile state through them when the parent shows only its working directory, and may
// not write W where the parent writes only {workspace}.
func TestNarrowSandboxConfinesTheWorkspaceDirPlaceholders(t *testing.T) {
	place := SandboxPlace{Workspace: "/w/sub", CWD: "/w/sub", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	expand := place.Expander()
	parent := &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{system}", "{workspace}"}, WritablePaths: []string{"{workspace}", "{tmp}"}}
	for _, read := range []string{"{workspace_dir}", "{profile_state}"} {
		child := &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{read}}
		if _, err := NarrowSandbox(parent, child, expand, expand); err == nil {
			t.Errorf("read %s under a parent that shows only {workspace} was accepted", read)
		}
	}
	child := &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace_dir}"}}
	if _, err := NarrowSandbox(parent, child, expand, expand); err == nil || !strings.Contains(err.Error(), "write.paths") {
		t.Fatalf("write {workspace_dir} under write {workspace}: %v", err)
	}
	wide := &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{system}", "{workspace}", "{workspace_dir}"}, WritablePaths: []string{"{workspace}", "{tmp}"}}
	child = &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{profile_state}", "{workspace_dir}/docs"}, WritablePaths: []string{"{workspace}"}}
	if _, err := NarrowSandbox(wide, child, expand, expand); err != nil {
		t.Fatalf("reads inside {workspace_dir}: %v", err)
	}
	// Across places the values compare: another workspace's W is not inside this one's.
	other := SandboxPlace{Workspace: "/x", CWD: "/x", WorkspaceDir: "/x", ProfileState: "/x/.jad/state/s2/dev/coder"}.Expander()
	if _, err := NarrowSandbox(wide, &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{workspace_dir}"}}, expand, other); err == nil {
		t.Fatal("another workspace's {workspace_dir} was accepted")
	}
}

// An inherited sandbox carries the parent's W and profile state folder filled in.
func TestInheritSandboxFillsTheWorkspaceDirPlaceholders(t *testing.T) {
	place := SandboxPlace{Workspace: "/w/sub", CWD: "/w/sub", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	parent := &SandboxSettings{Backend: SandboxBackendBwrap, ReadPaths: []string{"{system}", "{workspace_dir}", "{profile_state}"}, WritablePaths: []string{"{workspace}", "{tmp}"}}
	inherited := InheritSandbox(parent, place.Expander())
	if want := []string{"{system}", "/w", "/w/.jad/state/s1/dev/coder"}; !reflect.DeepEqual(inherited.ReadPaths, want) {
		t.Fatalf("read = %v, want %v", inherited.ReadPaths, want)
	}
	if want := []string{"/w/sub", "{tmp}"}; !reflect.DeepEqual(inherited.WritablePaths, want) {
		t.Fatalf("write = %v, want %v", inherited.WritablePaths, want)
	}
}

// {profile_state} holds the engine's own state of the running profile (its transcript among
// it): a write or plan-mode write path may not name it, in any spelling, while a read or hide
// path still may (T-069 G-S2-2).
func TestSandboxRefusesWritingTheProfileState(t *testing.T) {
	for name, raw := range map[string]string{
		"write":               `{"write":{"paths":["{profile_state}"]}}`,
		"write sub":           `{"write":{"paths":["{workspace}","{profile_state}/tools"]}}`,
		"write add":           `{"write":{"add_paths":["{profile_state}"]}}`,
		"plan write":          `{"write":{"plan_paths":["{profile_state}"]}}`,
		"plan write sub":      `{"write":{"plan_paths":["{profile_state}/staging"]}}`,
		"plan write add":      `{"write":{"add_plan_paths":["{profile_state}/tools"]}}`,
		"older writable":      `{"writable_paths":["{profile_state}"]}`,
		"older plan writable": `{"plan_writable_paths":["{profile_state}/tools"]}`,
	} {
		_, err := normalizeSandbox(json.RawMessage(raw), "s")
		if err == nil || !strings.Contains(err.Error(), "{profile_state} is the engine's own state") {
			t.Errorf("%s: error %v", name, err)
		}
	}
	got, err := normalizeSandbox(json.RawMessage(`{"enabled":true,"backend":"command","command":["env"],"read":{"paths":["{system}","{profile_state}"],"add_paths":["{profile_state}/tools"]},"hide_paths":["{profile_state}/staging"],"add_hide_paths":["{profile_state}"]}`), "s")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"{system}", "{profile_state}", "{profile_state}/tools"}; !reflect.DeepEqual(got.ReadPaths[:3], want) {
		t.Fatalf("read = %v", got.ReadPaths)
	}
	if want := []string{"{profile_state}/staging", "{profile_state}"}; !reflect.DeepEqual(got.HidePaths, want) {
		t.Fatalf("hide = %v", got.HidePaths)
	}
}

// A write path that reaches the profile state folder by what it stands for is refused at load:
// written out, inside it, through {workspace_dir} or {workspace}, or through a link, in the
// session's sandbox, an agent's and a sandbox choice of either tool, in write.paths,
// write.add_paths and write.plan_paths. {workspace}, which holds the state folder in the sealed
// W/.jad, still loads (G-S2-2).
func TestSandboxRefusesWritesIntoTheProfileStateFolder(t *testing.T) {
	w := t.TempDir()
	state := filepath.Join(w, ".jad", "state", "session-1", "dev", "coder")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(w, "link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	session := func(write map[string]any) map[string]any {
		return envSandbox(map[string]any{"write": write})
	}
	spec := func(sandbox map[string]any, native map[string]any, templates map[string]map[string]any) layouttest.Spec {
		if native == nil {
			native = map[string]any{"exec": map[string]any{}}
		}
		return layouttest.Spec{Workspace: w, CWD: w, Settings: map[string]any{"sandbox": sandbox}, Native: native, SandboxTemplates: templates}
	}
	config, err := loadLayoutSpec(t, spec(session(map[string]any{"paths": []string{"{workspace}", "{tmp}"}}), nil, nil))
	if err != nil {
		t.Fatalf("{workspace} holding the state folder: %v", err)
	}
	if config.ProfileStateDir != state || !slices.ContainsFunc(config.Sandbox.SealedPaths, func(sealed string) bool { return PathWithin(sealed, state) }) {
		t.Fatalf("profile state %s, sealed %v", config.ProfileStateDir, config.Sandbox.SealedPaths)
	}
	const refused = "lies in {profile_state}, the engine's own state"
	bad := map[string][]string{
		"absolute":       {state},
		"inside":         {"{workspace}", filepath.Join(state, "tools")},
		"workspace dir":  {"{workspace_dir}/.jad/state/session-1/dev/coder"},
		"workspace":      {"{workspace}/.jad/state/session-1/dev/coder/staging"},
		"link":           {link},
		"link inside":    {filepath.Join(link, "tools")},
		"dot dot inside": {filepath.Join(w, "sub", "..", ".jad", "state", "session-1", "dev", "coder")},
	}
	for name, paths := range bad {
		for _, key := range []string{"paths", "add_paths", "plan_paths"} {
			_, err := loadLayoutSpec(t, spec(session(map[string]any{key: paths}), nil, nil))
			if err == nil || !strings.Contains(err.Error(), refused) || !strings.Contains(err.Error(), ": sandbox: ") {
				t.Errorf("session %s %s: %v", name, key, err)
			}
		}
	}
	wide := session(map[string]any{"paths": []string{"{workspace}", "{tmp}"}, "plan_paths": []string{"{workspace}", "{tmp}"}})
	inState := envSandbox(map[string]any{"write": map[string]any{"paths": []string{"{tmp}"}, "plan_paths": []string{"{workspace}/.jad/state/session-1/dev/coder"}}})
	// An agent behind one that runs in its caller's sandbox (null) is read all the same (OI-09).
	agents := map[string]any{"exec": map[string]any{}, "async": map[string]any{}, "subagent": map[string]any{"agents": map[string]any{
		"a-inherits": map[string]any{"description": "a", "sandbox": nil},
		"b-own":      map[string]any{"description": "b", "sandbox": inState},
	}}}
	if _, err := loadLayoutSpec(t, spec(wide, agents, nil)); err == nil || !strings.Contains(err.Error(), "agent b-own: sandbox: write.plan_paths") || !strings.Contains(err.Error(), refused) {
		t.Errorf("agent: %v", err)
	}
	templates := map[string]map[string]any{"scribe": inState}
	for _, tool := range []string{"subagent", "profile_message"} {
		native := map[string]any{"exec": map[string]any{}, "async": map[string]any{}, tool: map[string]any{"sandbox_choice": []string{"scribe"}}}
		if tool == "subagent" {
			native[tool].(map[string]any)["agents"] = map[string]any{"finder": map[string]any{"description": "f"}}
		}
		if _, err := loadLayoutSpec(t, spec(wide, native, templates)); err == nil || !strings.Contains(err.Error(), "tools.native."+tool+".sandbox_choice scribe") || !strings.Contains(err.Error(), refused) {
			t.Errorf("%s choice: %v", tool, err)
		}
	}
}

// Every agent's sandbox is read, also those after an agent whose sandbox is null (OI-09: a null
// sandbox is no sandbox value, so resolveAgentSandboxes skips that agent alone).
func TestAgentSandboxesAfterAnInheritingAgentAreRead(t *testing.T) {
	reader := envSandbox(map[string]any{"write": map[string]any{"paths": []string{"{tmp}"}}})
	native := map[string]any{"exec": map[string]any{}, "async": map[string]any{}, "subagent": map[string]any{"agents": map[string]any{
		"a-inherits": map[string]any{"description": "a", "sandbox": nil},
		"b-own":      map[string]any{"description": "b", "sandbox": reader},
	}}}
	config, err := loadLayoutSpec(t, layouttest.Spec{Settings: map[string]any{"sandbox": envSandbox(map[string]any{"write": map[string]any{"paths": []string{"{workspace}", "{tmp}"}}})}, Native: native})
	if err != nil {
		t.Fatal(err)
	}
	inherits, _ := config.NativeSubagent.Agent("a-inherits")
	own, _ := config.NativeSubagent.Agent("b-own")
	if inherits.Sandbox != nil || own.Sandbox == nil || !reflect.DeepEqual(own.Sandbox.WritablePaths, []string{"{tmp}"}) {
		t.Fatalf("a-inherits %+v, b-own %+v", inherits.Sandbox, own.Sandbox)
	}
}

// The canonical check judges what a path stands for: inside the state folder or the folder
// itself is refused, a folder that holds it or lies beside it is not, and placeholders the run
// fills in later ({tmp}) or empty expansions are skipped.
func TestProfileStateWriteJudgesTheResolvedPath(t *testing.T) {
	place := SandboxPlace{Workspace: "/w/sub", CWD: "/w/sub", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	for _, ok := range []*SandboxSettings{
		{WritablePaths: []string{"{workspace}", "{workspace_dir}", "{session_dir}", "/w/.jad/state/s1/dev/coder2", "{tmp}", "{profile_data}"}, PlanWritablePaths: []string{"{tmp}"}},
		nil,
	} {
		if err := CheckProfileStateWrites(ok, place); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	err := CheckProfileStateWrites(&SandboxSettings{PlanWritablePaths: []string{"{tmp}", "{session_dir}/dev/coder/x"}}, place)
	if err == nil || !strings.Contains(err.Error(), `write.plan_paths entry "{session_dir}/dev/coder/x" (/w/.jad/state/s1/dev/coder/x) lies in {profile_state}`) {
		t.Fatalf("plan path in the state folder: %v", err)
	}
	if err := CheckProfileStateWrites(&SandboxSettings{WritablePaths: []string{"/w/.jad/state/s1/dev/coder"}}, SandboxPlace{Workspace: "/w"}); err != nil {
		t.Fatalf("no state folder: %v", err)
	}
}
