package worktree

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// crashAt leaves tree as a crash of its server would: the overlay lock is let go, and the record
// says phase, or is gone when phase is empty.
func crashAt(t *testing.T, tree *Tree, phase string) {
	t.Helper()
	tree.unlock()
	record := filepath.Join(tree.overlay.dir, overlayStateName)
	if phase == "" {
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		return
	}
	tree.overlay.state.Phase = phase
	if err := tree.saveOverlayState(); err != nil {
		t.Fatal(err)
	}
}

// SEC-09: a creation a crash cut off (its record says creating, or it has none and is older
// than the timeout) is removed by Sweep with its worktree folder and git's entry for it, and
// the base checkout only it held goes too. A creation that is still going (its lock is held), a
// folder without a record that is new, and a run that ran (running or collect-pending) are
// left alone; Open refuses a creating run.
func TestSweepRemovesCreationsACrashCutOff(t *testing.T) {
	repo := repository(t)
	ids := commitsOf(t, repo, 1)
	common := commonOf(t, repo)
	options := overlayOptions()
	create := func(name, from string) *Tree {
		tree, err := Create(context.Background(), options, repo, name, from)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	creating := create("creating", ids[0])
	crashAt(t, creating, PhaseCreating)
	if _, err := Open(context.Background(), options, creating.State()); err == nil || !strings.Contains(err.Error(), "never completely made") {
		t.Fatalf("Open of a creating run = %v", err)
	}
	unrecorded := create("unrecorded", ids[0])
	crashAt(t, unrecorded, "")
	old := time.Now().Add(-2 * options.Timeout)
	if err := os.Chtimes(unrecorded.overlay.dir, old, old); err != nil {
		t.Fatal(err)
	}
	fresh := create("fresh", "")
	crashAt(t, fresh, "")
	live := create("live", "")
	live.overlay.state.Phase = PhaseCreating
	if err := live.saveOverlayState(); err != nil {
		t.Fatal(err)
	}
	running := create("running", "")
	crashAt(t, running, PhaseRunning)
	pending := create("pending", "")
	crashAt(t, pending, PhaseCollectPending)

	removed := Sweep(context.Background(), common, options)
	slices.Sort(removed)
	if want := []string{creating.overlay.dir, unrecorded.overlay.dir}; !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	listed := gitIn(t, repo, "worktree", "list", "--porcelain")
	for _, gone := range []*Tree{creating, unrecorded} {
		for _, path := range []string{gone.overlay.dir, gone.Path, gone.Admin} {
			if _, err := os.Lstat(path); err == nil {
				t.Fatalf("%s is left", path)
			}
		}
		if strings.Contains(listed, gone.Path) {
			t.Fatalf("git still lists %s:\n%s", gone.Path, listed)
		}
	}
	if _, err := os.Lstat(filepath.Join(creating.baseFolder(), ids[0])); err == nil {
		t.Fatal("the base checkout only the dead creations held was kept")
	}
	for _, kept := range []*Tree{fresh, live, running, pending} {
		if _, err := os.Lstat(kept.overlay.dir); err != nil {
			t.Fatalf("%s was removed: %v", kept.Branch, err)
		}
		if !strings.Contains(listed, kept.Path) {
			t.Fatalf("git no longer lists %s", kept.Path)
		}
	}
	if !baseComplete(filepath.Join(live.baseFolder(), ids[1])) {
		t.Fatal("the base checkout the kept runs hold was removed")
	}
	// The live creation's lock is still its own.
	if _, err := lockOverlay(live.overlay.dir); err == nil {
		t.Fatal("the live creation's lock was let go")
	}
}

// SEC-09: Create records the creating phase as soon as it holds the run's lock, before it waits
// for the base checkout: a crash while it waits leaves a folder Sweep knows. A creation that
// fails removes its folder.
func TestCreateRecordsTheCreatingPhaseBeforeTheBase(t *testing.T) {
	repo := repository(t)
	ids := commitsOf(t, repo, 1)
	common := commonOf(t, repo)
	folder := filepath.Join(common, DefaultDirName, baseDirName)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := lockBase(context.Background(), folder, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	failed := make(chan error, 1)
	go func() {
		_, err := Create(ctx, overlayOptions(), repo, "waiting", ids[0])
		failed <- err
	}()
	record := filepath.Join(common, DefaultDirName, overlayDirName, "waiting", overlayStateName)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var state overlayState
		data, err := os.ReadFile(record)
		if err == nil && json.Unmarshal(data, &state) == nil {
			if state.Phase != PhaseCreating || len(state.Lower) != 0 {
				t.Fatalf("record while the base is awaited: %s", data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no creating record while Create waits for the base")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-failed; err == nil {
		t.Fatal("Create succeeded without its base")
	}
	held.unlock()
	if _, err := os.Lstat(filepath.Dir(record)); err == nil {
		t.Fatal("a failed creation left its overlay folder")
	}
}
