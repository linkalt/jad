package sessionfs

import (
	"reflect"
	"strings"
	"testing"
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
