package native

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSubagentInspect(t *testing.T) {
	t.Run("InspectRun", func(t *testing.T) {
		var nilManager *SubagentManager
		if _, ok := nilManager.InspectRun("sub_aaaaaaaa"); ok {
			t.Fatal("nil manager found a run")
		}
		manager := &SubagentManager{runs: map[string]*subagentRun{}}
		if _, ok := manager.InspectRun(""); ok {
			t.Fatal("empty id found a run")
		}
		if _, ok := manager.InspectRun("sub_aaaaaaaa"); ok {
			t.Fatal("missing id found a run")
		}
		manager.runs["sub_aaaaaaaa"] = &subagentRun{id: "sub_aaaaaaaa", owner: "alpha", agent: "finder", dir: "/s/dir", state: subagentRunRunning, worktree: &subagentWorktree{Path: "/w/tree"}}
		manager.runs["sub_bbbbbbbb"] = &subagentRun{id: "sub_bbbbbbbb", owner: "beta", agent: "other"}
		got, ok := manager.InspectRun("sub_aaaaaaaa")
		want := SubagentRunSnapshot{ID: "sub_aaaaaaaa", Owner: "alpha", Agent: "finder", Dir: "/s/dir", WorktreeDir: "/w/tree", State: subagentRunRunning}
		if !ok || got != want {
			t.Fatalf("got %+v ok=%v, want %+v", got, ok, want)
		}
		manager.runs["sub_cccccccc"] = &subagentRun{id: "sub_cccccccc", worktree: &subagentWorktree{Path: "/w/tree", Workspace: "/w/tree/sub"}}
		manager.runs["sub_dddddddd"] = &subagentRun{id: "sub_dddddddd", worktree: &subagentWorktree{Workspace: "/w/tree/sub", Branch: "b"}}
		if got, ok := manager.InspectRun("sub_cccccccc"); !ok || got.WorktreeDir != "/w/tree/sub" {
			t.Fatalf("a worktree with a working folder: %+v ok=%v", got, ok)
		}
		if got, ok := manager.InspectRun("sub_dddddddd"); !ok || got.WorktreeDir != "" {
			t.Fatalf("a cleaned up worktree: %+v ok=%v", got, ok)
		}
		if got, ok := manager.InspectRun("sub_bbbbbbbb"); !ok || got.Owner != "beta" || got.WorktreeDir != "" {
			t.Fatalf("other owner: %+v ok=%v", got, ok)
		}
	})

	t.Run("State", func(t *testing.T) {
		storage := t.TempDir()
		runs := filepath.Join(storage, subagentManifestDir)
		if err := os.MkdirAll(runs, 0o755); err != nil {
			t.Fatal(err)
		}
		manager := &SubagentManager{runs: map[string]*subagentRun{}}
		for i, state := range []string{subagentRunQueued, subagentRunRunning, subagentRunDone, subagentRunFailed, subagentRunTimedOut, subagentRunStopped, subagentRunLost} {
			id := fmt.Sprintf("sub_%08x", i+1)
			manager.runs[id] = &subagentRun{id: id, state: state}
			if got, ok := manager.InspectRun(id); !ok || got.State != state {
				t.Fatalf("InspectRun %s: %+v ok=%v", state, got, ok)
			}
			data, err := json.Marshal(subagentManifest{Version: subagentManifestVersion, ID: id, Owner: "alpha", Agent: "finder", State: state, StartedAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runs, id+".json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, ok := LoadSubagentManifest(storage, id); !ok || got.State != state {
				t.Fatalf("LoadSubagentManifest %s: %+v ok=%v", state, got, ok)
			}
		}
	})

	t.Run("LoadSubagentManifest", func(t *testing.T) {
		storage := t.TempDir()
		runs := filepath.Join(storage, subagentManifestDir)
		if err := os.MkdirAll(runs, 0o755); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(storage, "child")
		writeManifest := func(manifest subagentManifest) {
			data, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runs, manifest.ID+".json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		base := subagentManifest{Version: subagentManifestVersion, Owner: "alpha", Agent: "finder", State: subagentRunDone, StartedAt: time.Now()}
		first := base
		first.ID, first.Dir, first.Worktree = "sub_00000001", dir, &subagentWorktree{Path: "/w/tree"}
		writeManifest(first)
		second := base
		second.ID = "sub_00000002"
		writeManifest(second)
		// A manifest whose folder lies outside the storage directory loses it.
		outside := base
		outside.ID, outside.Dir = "sub_00000003", t.TempDir()
		writeManifest(outside)

		got, ok := LoadSubagentManifest(storage, "sub_00000001")
		want := SubagentRunSnapshot{ID: "sub_00000001", Owner: "alpha", Agent: "finder", Dir: dir, WorktreeDir: "/w/tree", State: subagentRunDone}
		if !ok || got != want {
			t.Fatalf("got %+v ok=%v, want %+v", got, ok, want)
		}
		inside := base
		inside.ID, inside.Worktree = "sub_00000004", &subagentWorktree{Path: "/w/tree", Workspace: "/w/tree/sub"}
		writeManifest(inside)
		cleaned := base
		cleaned.ID, cleaned.Worktree = "sub_00000005", &subagentWorktree{Workspace: "/w/tree/sub", Branch: "b"}
		writeManifest(cleaned)
		if got, ok := LoadSubagentManifest(storage, "sub_00000004"); !ok || got.WorktreeDir != "/w/tree/sub" {
			t.Fatalf("a worktree with a working folder: %+v ok=%v", got, ok)
		}
		if got, ok := LoadSubagentManifest(storage, "sub_00000005"); !ok || got.WorktreeDir != "" {
			t.Fatalf("a cleaned up worktree: %+v ok=%v", got, ok)
		}
		if got, ok := LoadSubagentManifest(storage, "sub_00000002"); !ok || got.Dir != "" || got.WorktreeDir != "" {
			t.Fatalf("plain manifest: %+v ok=%v", got, ok)
		}
		if got, ok := LoadSubagentManifest(storage, "sub_00000003"); !ok || got.Dir != "" {
			t.Fatalf("outside dir kept: %+v ok=%v", got, ok)
		}
		for _, id := range []string{"", "../foo", "sub_../../x", "sub_0000000", "sub_00000001/../sub_00000002", "sub_0000000G", "sub_00000009"} {
			if _, ok := LoadSubagentManifest(storage, id); ok {
				t.Fatalf("id %q was found", id)
			}
		}
		if _, ok := LoadSubagentManifest("", "sub_00000001"); ok {
			t.Fatal("empty storage dir found a run")
		}
	})
}
