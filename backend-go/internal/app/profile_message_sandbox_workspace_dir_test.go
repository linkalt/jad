package app

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// A profile_message target's {workspace_dir} and {profile_state} are its own W and profile
// state folder, compared expanded against the caller's (T-069 D4).
func TestProfileMessageTargetPlaceFillsTheWorkspaceDir(t *testing.T) {
	callerPlace := sessionfs.SandboxPlace{Workspace: "/w/a", CWD: "/w/a", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	caller := &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{system}", "{workspace}", "{workspace_dir}"}, WritablePaths: []string{"{workspace}", "{tmp}"}}
	own := &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{workspace}", "{profile_state}"}, WritablePaths: []string{"{workspace}"}}
	target := sessionfs.SessionConfig{WorkingDir: "/w/a/sub", StateDir: "/w/.jad/state/s2", WorkspaceDir: "/w", ProfileStateDir: "/w/.jad/state/s2/review/reviewer", Sandbox: own}
	if _, err := confineByCaller(caller, callerPlace, target, false); err != nil {
		t.Fatalf("a target whose profile state lies in the caller's W: %v", err)
	}
	// The same target of another workspace reaches a profile state outside the caller's W.
	target.WorkspaceDir, target.ProfileStateDir = "/x", "/x/.jad/state/s2/review/reviewer"
	if _, err := confineByCaller(caller, callerPlace, target, true); err == nil {
		t.Fatal("a target's profile state outside the caller's sandbox was accepted")
	}
	// Inherited, the caller's W is filled in.
	target.Sandbox = nil
	got, err := confineByCaller(caller, callerPlace, target, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"{system}", "/w/a", "/w"}; !reflect.DeepEqual(got.Sandbox.ReadPaths, want) {
		t.Fatalf("inherited read = %v, want %v", got.Sandbox.ReadPaths, want)
	}
	// A choice is narrowed by the target's own sandbox in the target's place.
	target.Sandbox = &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace}"}}
	target.WorkspaceDir, target.ProfileStateDir = "/w", "/w/.jad/state/s2/review/reviewer"
	choice := &sessionfs.SandboxChoice{Name: "reader", Sandbox: &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{profile_state}"}}}
	if _, err := chooseTargetSandbox(choice, target); err == nil {
		t.Fatal("a choice that reads the target's profile state outside its sandbox was accepted")
	}
}

// A profile_message target's narrowed sandbox may not write the target's profile state folder,
// whichever way the path gets there: the caller's write paths it inherits, its own narrowed by
// the caller's, or a sandbox choice (G-S2-2). Its W that holds the folder still may be written.
func TestProfileMessageTargetMayNotWriteItsProfileState(t *testing.T) {
	callerPlace := sessionfs.SandboxPlace{Workspace: "/w", CWD: "/w", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileState: "/w/.jad/state/s1/dev/coder"}
	caller := &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{system}", "{workspace}"}, WritablePaths: []string{"{workspace}", "{tmp}", "/w/.jad/state/s2/review/reviewer/staging"}}
	target := sessionfs.SessionConfig{WorkingDir: "/w", StateDir: "/w/.jad/state/s2", WorkspaceDir: "/w", ProfileStateDir: "/w/.jad/state/s2/review/reviewer"}
	const refused = "lies in {profile_state}"
	if _, err := confineByCaller(caller, callerPlace, target, false); err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("inherited caller writes: %v", err)
	}
	target.Sandbox = &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace}", "{workspace}/.jad/state/s2/review/reviewer/tools"}}
	if _, err := confineByCaller(caller, callerPlace, target, false); err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("own writes narrowed by the caller's: %v", err)
	}
	target.Sandbox = &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace_dir}", "{tmp}"}}
	confined, err := confineByCaller(caller, callerPlace, target, false)
	if err != nil {
		t.Fatalf("W holding the state folder: %v", err)
	}
	choice := &sessionfs.SandboxChoice{Name: "scribe", Sandbox: &sessionfs.SandboxSettings{Backend: "bwrap", Tools: []string{"exec"}, ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace_dir}/.jad/state/s2/review/reviewer"}}}
	_, err = chooseTargetSandbox(choice, confined)
	var widens *choiceWidensError
	if !errors.As(err, &widens) || widens.choice != "scribe" || !strings.Contains(err.Error(), refused) {
		t.Fatalf("choice into the state folder: %v", err)
	}
	choice.Sandbox.WritablePaths = []string{"{workspace}", "{tmp}"}
	if _, err := chooseTargetSandbox(choice, confined); err != nil {
		t.Fatalf("choice writing W: %v", err)
	}
}
