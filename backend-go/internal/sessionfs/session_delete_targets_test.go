package sessionfs

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// The relocated tool storage each profile gets (its own, else the session's over the root
// defaults) is found as <tool_storage_dir>/<session id>; a base no profile uses (here the
// session's and the defaults') is not, and the default tool storage lives in the state folder and
// adds none.
func TestDeleteTargetsFindTheRelocatedToolStorageOfEachProfile(t *testing.T) {
	cwd, profileCWD := t.TempDir(), t.TempDir()
	sessionBase, defaultsBase, otherBase := filepath.Join(t.TempDir(), "s"), filepath.Join(t.TempDir(), "d"), filepath.Join(t.TempDir(), "o")
	location, fixture := layoutLocation(t, layouttest.Spec{
		CWD:      cwd,
		Defaults: map[string]any{"tool_storage_dir": defaultsBase},
		Settings: map[string]any{"tool_storage_dir": sessionBase},
		Profiles: twoProfiles(map[string]any{"cwd": profileCWD, "tool_storage_dir": "{cwd}/mine"}, map[string]any{"tool_storage_dir": otherBase}),
	})
	targets := DeleteTargetsOf(location)
	if targets.Reference != location.Reference || targets.StateDir != filepath.Join(fixture.Workspace, ".jad", "state", "session-1") {
		t.Fatalf("reference %q, state %q", targets.Reference, targets.StateDir)
	}
	want := []string{
		filepath.Join(otherBase, "session-1"),
		filepath.Join(profileCWD, "mine", "session-1"),
	}
	slices.Sort(want)
	got := slices.Clone(targets.ToolStorageDirs)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("tool storage dirs = %v, want %v", got, want)
	}
	if exclusive := targets.ExclusiveDirs(); len(exclusive) != 3 || exclusive[0] != targets.StateDir {
		t.Fatalf("exclusive dirs = %v", exclusive)
	}

	plain, _ := layoutLocation(t, layouttest.Spec{CWD: t.TempDir()})
	if dirs := DeleteTargetsOf(plain).ToolStorageDirs; len(dirs) != 0 {
		t.Fatalf("the default tool storage added %v", dirs)
	}
}

// A <tool_storage_dir>/<session id> that is the state folder, or would hold the cwd, is never a
// target.
func TestDeleteTargetsRefuseAFolderThatHoldsWhatTheSessionNeeds(t *testing.T) {
	inW := t.TempDir()
	location, _ := layoutLocation(t, layouttest.Spec{CWD: inW, Workspace: inW, Settings: map[string]any{"tool_storage_dir": "{cwd}/.jad/state"}})
	if dirs := DeleteTargetsOf(location).ToolStorageDirs; len(dirs) != 0 {
		t.Fatalf("the state folder was listed as a relocated folder: %v", dirs)
	}
	parent := t.TempDir()
	cwd := filepath.Join(parent, "session-1")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	location, _ = layoutLocation(t, layouttest.Spec{CWD: cwd, Settings: map[string]any{"tool_storage_dir": parent}})
	if dirs := DeleteTargetsOf(location).ToolStorageDirs; len(dirs) != 0 {
		t.Fatalf("a folder that is the cwd was listed: %v", dirs)
	}
	for _, base := range []string{"", "relative"} {
		if dir, ok := sessionToolStorageDir(base, "session-1", nil); ok {
			t.Errorf("base %q gave %q", base, dir)
		}
	}
	if _, ok := sessionToolStorageDir("/tmp/x", "a/b", nil); ok {
		t.Error("a session id of two elements was accepted")
	}
}

// An explicit sub-agent storage_dir outside the session's folders is listed with its
// delete_transcripts; the default one, inside the tool storage, is not.
func TestDeleteTargetsListASharedSubagentStorageDirectory(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "runs")
	location, _ := layoutLocation(t, layouttest.Spec{Native: map[string]any{"subagent": map[string]any{"storage_dir": shared, "delete_transcripts": true}}})
	targets := DeleteTargetsOf(location)
	if len(targets.SubagentDirs) != 1 || targets.SubagentDirs[0] != (SubagentStorageDir{Dir: shared, DeleteTranscripts: true}) {
		t.Fatalf("sub-agent dirs = %+v, want %s", targets.SubagentDirs, shared)
	}
	plain, _ := layoutLocation(t, layouttest.Spec{Native: map[string]any{"subagent": map[string]any{}}})
	if dirs := DeleteTargetsOf(plain).SubagentDirs; len(dirs) != 0 {
		t.Fatalf("the default storage directory was listed as shared: %v", dirs)
	}
}

// A session file that cannot be read still gives its state folder and the folder the root
// defaults relocate the tool storage to.
func TestDeleteTargetsToleratesABrokenSessionFile(t *testing.T) {
	base := filepath.Join(t.TempDir(), "d")
	location, _ := layoutLocation(t, layouttest.Spec{Defaults: map[string]any{"tool_storage_dir": base}, Settings: map[string]any{"tool_storage_dir": t.TempDir()}})
	if err := os.WriteFile(location.File, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets := DeleteTargetsOf(location)
	if targets.StateDir == "" || !slices.Equal(targets.ToolStorageDirs, []string{filepath.Join(base, "session-1")}) || len(targets.SubagentDirs) != 0 {
		t.Fatalf("targets of a broken session = %+v", targets)
	}
}
