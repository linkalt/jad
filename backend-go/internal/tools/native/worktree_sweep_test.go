package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/worktree"
)

// SEC-09: the base cache of a repository an isolated run used is collected every
// SweepInterval by one loop however many managers hold it; the loop has stopped, and returned,
// once the last of them closed.
func TestWorktreeSweepLoopCollectsAndStopsWithItsLastManager(t *testing.T) {
	root := gitRepository(t)
	first := gitCommand(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-am", "v2")
	options := isolatedTestOptions()
	options.Materialize = worktree.MaterializeOverlay
	options.SweepInterval = 20 * time.Millisecond
	tree, err := worktree.Create(context.Background(), options, root, "lost", first)
	if err != nil {
		t.Fatal(err)
	}
	common := tree.Common()
	layers, _ := tree.Layers()
	entry := filepath.Dir(layers.Lower[0])

	managers := []*SubagentManager{NewSubagentManager(), NewSubagentManager()}
	for _, manager := range managers {
		manager.holdWorktreeSweep(common, options)
		manager.holdWorktreeSweep(common, options)
	}
	t.Cleanup(func() {
		for _, manager := range managers {
			_ = manager.Close()
		}
	})
	worktreeSweeps.mu.Lock()
	users := worktreeSweeps.loops[common].users
	worktreeSweeps.mu.Unlock()
	if users != 2 {
		t.Fatalf("the loop has %d users, want the two managers", users)
	}
	// A sweep leaves the base a run holds.
	time.Sleep(5 * options.SweepInterval)
	if _, err := os.Stat(entry); err != nil {
		t.Fatalf("the base checkout of a going run was removed: %v", err)
	}
	// The run is lost without a trace: a later tick drops its hold and the unheld entry.
	if err := os.RemoveAll(filepath.Dir(layers.Upper)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the periodic sweep to remove the unheld base checkout", func() bool { _, err := os.Lstat(entry); return err != nil })
	_ = managers[0].Close()
	if !worktreeSweeps.running(common) {
		t.Fatal("the loop stopped while a manager still holds it")
	}
	_ = managers[1].Close()
	if worktreeSweeps.running(common) {
		t.Fatal("the loop still runs after its last manager closed")
	}
	// A closed manager holds nothing more, and an interval of zero starts no loop.
	managers[1].holdWorktreeSweep(common, options)
	open := NewSubagentManager()
	t.Cleanup(func() { _ = open.Close() })
	options.SweepInterval = 0
	open.holdWorktreeSweep(common, options)
	if worktreeSweeps.running(common) {
		t.Fatal("a closed manager, or an interval of zero, started a loop")
	}
}

// deadCreation leaves, beside common's worktrees, the overlay folder of a creation a crash cut
// off before it held a base, and returns it.
func deadCreation(t *testing.T, common, name, start string) string {
	t.Helper()
	dir := filepath.Join(common, worktree.DefaultDirName, ".overlay", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, _ := json.Marshal(map[string]any{"version": 1, "mode": worktree.MaterializeOverlay, "start": start, "phase": worktree.PhaseCreating})
	if err := os.WriteFile(filepath.Join(dir, "jad-run.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// SEC-09: the recovery of a server start sweeps each repository its stored runs name: the
// sub-agent manifests' and the delegated runs' records.
func TestStartupRecoverySweepsTheRepositoriesTheRecordsName(t *testing.T) {
	root := gitRepository(t)
	head := gitCommand(t, root, "rev-parse", "HEAD")
	common, err := filepath.EvalSymlinks(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}

	dead := deadCreation(t, common, "sub_dead0001", head)
	storage := t.TempDir()
	store := newSubagentStore(storage, nil)
	if err := store.write(subagentManifest{Version: subagentManifestVersion, ID: "sub_0000c0de", Owner: "alpha", Agent: "explore", Task: "t",
		State: subagentRunDone, StartedAt: time.Now().Add(-time.Minute), EndedAt: time.Now(),
		Worktree: &subagentWorktree{Branch: "jad/sub_0000c0de", Common: common}}); err != nil {
		t.Fatal(err)
	}
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: storage, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	if _, err := os.Lstat(dead); err == nil {
		t.Fatal("the manager's startup recovery left a crashed creation")
	}

	dead = deadCreation(t, common, "profile-dead0002", head)
	state := t.TempDir()
	records := filepath.Join(state, delegatedWorktreeRecordDir)
	if err := os.MkdirAll(records, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(common, worktree.DefaultDirName, "profile-live")
	record, _ := json.Marshal(delegatedWorktreeRecord{Version: delegatedWorktreeRecordVersion, Server: currentServerIdentity(), Path: path, Workspace: path,
		Branch: "jad/profile-live", Base: head, Admin: filepath.Join(common, "worktrees", "profile-live"), Common: common, Top: root})
	if err := os.WriteFile(filepath.Join(records, "profile-live.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	RecoverDelegatedWorktrees(context.Background(), state, nil, nil)
	if _, err := os.Lstat(dead); err == nil {
		t.Fatal("the delegated runs' recovery left a crashed creation")
	}
	if _, err := os.Stat(filepath.Join(records, "profile-live.json")); err != nil {
		t.Fatalf("the record of this server's live run was touched: %v", err)
	}
}

// SEC-09: of servers starting together on one storage folder a single one adopts a run the last
// server left going. One that finds the adoption lock held leaves the run alone; one that read
// the manifest before another adopted it reads it again under the lock and finds it adopted.
func TestSubagentRunIsAdoptedByASingleServer(t *testing.T) {
	adopt := func(t *testing.T, block string) (string, chan struct{}, chan struct{}) {
		root := t.TempDir()
		other, cmd := otherProcess(t)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		writeForeignManifest(t, root, "sub_0000adad", subagentRunRunning, &other)
		reached, release := make(chan struct{}), make(chan struct{})
		var first atomic.Bool
		subagentAdoptionStep = func(step, id string) {
			// Only the first server to reach the step waits there.
			if step == block && id == "sub_0000adad" && first.CompareAndSwap(false, true) {
				close(reached)
				<-release
			}
		}
		t.Cleanup(func() { subagentAdoptionStep = nil })
		return root, reached, release
	}
	start := func(root string) (chan *SubagentManager, func() *SubagentManager) {
		started := make(chan *SubagentManager, 1)
		go func() { started <- NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10}) }()
		return started, func() *SubagentManager {
			manager := <-started
			t.Cleanup(func() { _ = manager.Close() })
			return manager
		}
	}
	listed := func(manager *SubagentManager) bool {
		for _, view := range manager.list("alpha") {
			if view.id == "sub_0000adad" {
				return true
			}
		}
		return false
	}

	t.Run("lock held", func(t *testing.T) {
		root, reached, release := adopt(t, "locked")
		_, winner := start(root)
		<-reached
		loser := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
		t.Cleanup(func() { _ = loser.Close() })
		close(release)
		won := winner()
		if listed(loser) {
			t.Fatal("a server adopted a run whose adoption lock another server held")
		}
		if !listed(won) || manifestOf(t, root, "sub_0000adad").State != subagentRunLost {
			t.Fatal("the server holding the lock did not adopt the run")
		}
	})

	t.Run("read again", func(t *testing.T) {
		root, reached, release := adopt(t, "lock")
		_, late := start(root)
		<-reached
		// The late server read the manifest as running; this one adopts it meanwhile.
		won := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
		t.Cleanup(func() { _ = won.Close() })
		adopted := manifestOf(t, root, "sub_0000adad")
		if adopted.State != subagentRunLost {
			t.Fatalf("manifest after the first adoption = %+v", adopted)
		}
		close(release)
		late()
		if after := manifestOf(t, root, "sub_0000adad"); !after.EndedAt.Equal(adopted.EndedAt) || after.Reason != adopted.Reason {
			t.Fatalf("the run was adopted twice: ended %v then %v", adopted.EndedAt, after.EndedAt)
		}
	})
}

// SEC-09: an isolated run makes its manager a user of the repository's sweep loop, which stops
// when the manager closes.
func TestIsolatedRunHoldsItsRepositorysSweepLoop(t *testing.T) {
	repo := gitRepository(t)
	common, err := filepath.EvalSymlinks(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	// Registered first, so it runs after the manager's Close.
	t.Cleanup(func() {
		if worktreeSweeps.running(common) {
			t.Error("the sweep loop still runs after its manager closed")
		}
	})
	child := &worktreeChild{executions: make(chan tools.ExecutionContext, 1), policy: sessionfs.NativePathPolicy{}}
	settings := writeSettings(isolatedAgent("fixer"))
	settings.StorageDir = t.TempDir()
	settings.Worktree.BaseCacheGCIntervalMS = 60_000
	catalog, _ := buildSubagentCatalogV2(t, settings, &fakeLauncher{run: child.run}, readOnlyTool("read"), writeTool("exec"))
	worktreeCall(t, catalog, repo, `{"agent":"fixer","task":"look","wait_ms":3000}`)
	<-child.executions
	if !worktreeSweeps.running(common) {
		t.Fatal("an isolated run started no sweep loop for its repository")
	}
}
