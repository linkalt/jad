package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/tools/native"
)

// sessionDeleteFixture is the layout fixture with the async and sub-agent tools, subagent the
// tool's extra settings, and the demo session's settings (nil: none). A second session, "other",
// has the same scope.
func sessionDeleteFixture(t *testing.T, subagent map[string]any, settings map[string]any) *layoutFixture {
	t.Helper()
	f := newLayoutFixture(t)
	// The start's storage recovery opens the managers of the run storages it finds; it ends first,
	// so a shared folder made below stays without a manager until a test opens one.
	if f.service.recovering != nil {
		<-f.service.recovering
	}
	toolset, _ := json.Marshal(map[string]any{"native": map[string]any{"async": map[string]any{}, "subagent": subagent}, "mcp": map[string]any{}})
	f.overwrite(t, "tools/coding/none.json", string(toolset))
	for _, name := range []string{"demo", "other"} {
		session := map[string]any{"schema_version": 1, "cwd": f.cwd, "scope": map[string]any{"profiles": []string{"dev", "review"}}}
		if name == "demo" && settings != nil {
			session["settings"] = settings
		}
		data, _ := json.Marshal(session)
		f.overwrite(t, "sessions/"+name+".json", string(data))
	}
	return f
}

// openSessionTools opens the async host and the sub-agent manager of a profile of a session, as a
// run's catalog build does, and returns the profile's config folders: tool storage and sub-agent
// storage.
func openSessionTools(t *testing.T, f *layoutFixture, reference, profile string) (toolStorage, subagentDir string, manager *native.SubagentManager) {
	t.Helper()
	resolved, err := f.service.resolver.Resolve(context.Background(), reference, profile, "")
	if err != nil {
		t.Fatal(err)
	}
	config := resolved.Runner.(boundRunner).config
	if _, err := f.service.resolver.AsyncHost(native.AsyncHostConfig{Dir: native.AsyncDir(config.StoragePaths.ToolStorage), Config: config.NativeAsync.Config}); err != nil {
		t.Fatal(err)
	}
	manager = f.service.resolver.sharedSubagentManager(config)
	if manager == nil {
		t.Fatal("no sub-agent manager")
	}
	return config.StoragePaths.ToolStorage, config.NativeSubagent.StorageDir, manager
}

// openToolKeys are the folders of the open async hosts and sub-agent managers under dir.
func openToolKeys(r *Resolver, dir string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []string
	for key := range r.asyncHosts {
		if key == dir || strings.HasPrefix(key, dir+string(filepath.Separator)) {
			keys = append(keys, key)
		}
	}
	for key := range r.subagentManagers {
		if key == dir || strings.HasPrefix(key, dir+string(filepath.Separator)) {
			keys = append(keys, key)
		}
	}
	return keys
}

func deleteDemo(t *testing.T, f *layoutFixture, deleteState bool) error {
	t.Helper()
	file, err := f.service.resolver.ReadSessionConfig(context.Background(), "local:demo")
	if err != nil {
		t.Fatal(err)
	}
	return f.service.resolver.DeleteSessionConfig(context.Background(), "local:demo", file.ETag, deleteState)
}

// writeRunManifest writes a finished run's manifest into a sub-agent storage directory, with its
// transcript folder, and returns both paths.
func writeRunManifest(t *testing.T, storage, id, owner, session string) (manifest, transcript string) {
	t.Helper()
	transcript = filepath.Join(storage, "call-"+id)
	if err := os.MkdirAll(transcript, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{
		"version": 1, "id": id, "owner": owner, "session": session, "agent": "a", "task": "t", "timeout_ms": 0,
		"state": "done", "started_at": "2026-01-01T00:00:00Z", "ended_at": "2026-01-01T00:00:01Z", "dir": transcript,
	})
	manifest = filepath.Join(storage, ".runs", id+".json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest, transcript
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// state=delete with the default tool storage: the state folder (async records, sub-agent runs,
// transcripts) is gone and the session's async hosts and sub-agent managers are closed and out of
// the resolver.
func TestDeletingASessionWithItsStateClosesAndRemovesItsToolFolders(t *testing.T) {
	f := sessionDeleteFixture(t, map[string]any{}, nil)
	toolStorage, _, _ := openSessionTools(t, f, "local:demo", "dev/coder")
	stateDir := filepath.Join(f.root, "state", "demo")
	if !strings.HasPrefix(toolStorage, stateDir+string(filepath.Separator)) {
		t.Fatalf("tool storage %s is not in the state folder %s", toolStorage, stateDir)
	}
	if keys := openToolKeys(f.service.resolver, stateDir); len(keys) != 2 {
		t.Fatalf("open tool folders = %v, want the async host and the sub-agent manager", keys)
	}
	if err := deleteDemo(t, f, true); err != nil {
		t.Fatal(err)
	}
	if keys := openToolKeys(f.service.resolver, stateDir); len(keys) != 0 {
		t.Fatalf("tool folders still open after the delete: %v", keys)
	}
	if pathExists(stateDir) {
		t.Fatal("the state folder is still there")
	}
}

// state=delete with a relocated tool storage removes <tool_storage_dir>/<session> and leaves its
// sibling; a session made again under the name opens new managers.
func TestDeletingASessionWithItsStateRemovesTheRelocatedToolStorage(t *testing.T) {
	base := filepath.Join(t.TempDir(), "tools")
	f := sessionDeleteFixture(t, map[string]any{}, map[string]any{"tool_storage_dir": base})
	toolStorage, _, before := openSessionTools(t, f, "local:demo", "dev/coder")
	relocated := filepath.Join(base, "demo")
	if !strings.HasPrefix(toolStorage, relocated+string(filepath.Separator)) {
		t.Fatalf("tool storage %s is not under %s", toolStorage, relocated)
	}
	sibling := filepath.Join(base, "other", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(toolStorage, 0o755); err != nil {
		t.Fatal(err)
	}
	session, err := os.ReadFile(f.path("sessions/demo.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteDemo(t, f, true); err != nil {
		t.Fatal(err)
	}
	if pathExists(relocated) {
		t.Fatal("the relocated tool storage of the session is still there")
	}
	if !pathExists(sibling) || !pathExists(base) {
		t.Fatal("the sibling session's tool storage or the base was removed")
	}
	if keys := openToolKeys(f.service.resolver, relocated); len(keys) != 0 {
		t.Fatalf("tool folders still open after the delete: %v", keys)
	}
	f.overwrite(t, "sessions/demo.json", string(session))
	if _, _, after := openSessionTools(t, f, "local:demo", "dev/coder"); after == before {
		t.Fatal("the session made again got the closed manager")
	}
}

// state=delete with a shared sub-agent storage_dir, open or not: the session's manifests (the
// nested run's included) and transcripts go, the other session's stay, and so does the folder.
func TestDeletingASessionWithItsStatePurgesItsRunsFromASharedSubagentFolder(t *testing.T) {
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			shared := filepath.Join(t.TempDir(), "runs")
			f := sessionDeleteFixture(t, map[string]any{"storage_dir": shared, "delete_transcripts": true}, nil)
			demo, other := sessionReference(t, f), canonicalOf(t, f, "local:other")
			topManifest, topDir := writeRunManifest(t, shared, "sub_0000000a", demo+"\x00dev/coder", demo+"\x00dev/coder")
			nestedManifest, nestedDir := writeRunManifest(t, shared, "sub_0000000b", "sub_0000000a", demo+"\x00dev/coder")
			otherManifest, otherDir := writeRunManifest(t, shared, "sub_0000000c", other+"\x00dev/coder", other+"\x00dev/coder")
			var manager *native.SubagentManager
			if open {
				var storage string
				_, storage, manager = openSessionTools(t, f, "local:other", "dev/coder")
				if storage != shared {
					t.Fatalf("sub-agent storage = %s, want %s", storage, shared)
				}
			}
			if !open && f.service.resolver.existingSubagentManager(shared) != nil {
				t.Fatal("a manager is open on the shared folder before the delete")
			}
			if err := deleteDemo(t, f, true); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{topManifest, topDir, nestedManifest, nestedDir} {
				if pathExists(path) {
					t.Errorf("%s of the deleted session is still there", path)
				}
			}
			if !pathExists(otherManifest) || !pathExists(otherDir) || !pathExists(shared) {
				t.Fatal("the other session's run or the shared folder was removed")
			}
			if open {
				if _, _, found := manager.RunTranscript("sub_0000000c"); !found {
					t.Error("the open manager forgot the other session's run")
				}
				if _, _, found := manager.RunTranscript("sub_0000000a"); found {
					t.Error("the open manager still has the deleted session's run")
				}
				if f.service.resolver.existingSubagentManager(shared) != manager {
					t.Error("the shared manager was evicted")
				}
			}
		})
	}
}

func canonicalOf(t *testing.T, f *layoutFixture, reference string) string {
	t.Helper()
	canonical, err := f.service.resolver.CanonicalSessionReference(reference)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

// state=keep closes the session's managers in memory and keeps every folder and manifest.
func TestDeletingASessionKeepingItsStateClosesItsManagersAndKeepsTheFiles(t *testing.T) {
	base, shared := filepath.Join(t.TempDir(), "tools"), filepath.Join(t.TempDir(), "runs")
	f := sessionDeleteFixture(t, map[string]any{"storage_dir": shared, "delete_transcripts": true}, map[string]any{"tool_storage_dir": base})
	manifest, transcript := writeRunManifest(t, shared, "sub_0000000a", sessionReference(t, f)+"\x00dev/coder", "")
	toolStorage, _, _ := openSessionTools(t, f, "local:demo", "dev/coder")
	if err := os.MkdirAll(toolStorage, 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(f.root, "state", "demo")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	relocated := filepath.Join(base, "demo")
	if err := deleteDemo(t, f, false); err != nil {
		t.Fatal(err)
	}
	if keys := openToolKeys(f.service.resolver, relocated); len(keys) != 0 {
		t.Fatalf("tool folders still open after the delete: %v", keys)
	}
	for _, path := range []string{toolStorage, stateDir, manifest, transcript} {
		if !pathExists(path) {
			t.Errorf("state=keep removed %s", path)
		}
	}
}

// A state=delete that removed the session file and then failed (its lock file could not be
// removed) closes the session's managers, which nothing can reach any more, and removes no folder:
// the delete did not get as far as the state.
func TestADeleteThatFailsAfterTheFileWentOnlyClosesTheManagers(t *testing.T) {
	base := filepath.Join(t.TempDir(), "tools")
	f := sessionDeleteFixture(t, map[string]any{}, map[string]any{"tool_storage_dir": base})
	toolStorage, _, _ := openSessionTools(t, f, "local:demo", "dev/coder")
	if err := os.MkdirAll(toolStorage, 0o755); err != nil {
		t.Fatal(err)
	}
	// A lock path that is a folder with a file in it cannot be removed.
	lock := filepath.Join(filepath.Dir(f.path("sessions/demo.json")), ".demo.json.jad-lock")
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lock, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := deleteDemo(t, f, true); err == nil {
		t.Fatal("the delete did not report the lock file it could not remove")
	}
	if pathExists(f.path("sessions/demo.json")) {
		t.Fatal("setup: the session file is still there")
	}
	relocated := filepath.Join(base, "demo")
	if keys := openToolKeys(f.service.resolver, relocated); len(keys) != 0 {
		t.Fatalf("tool folders still open: %v", keys)
	}
	if !pathExists(toolStorage) {
		t.Fatal("a delete that failed before the state removed the relocated tool storage")
	}
}

// A delete whose If-Match fails changes nothing: the managers stay open and every folder and
// manifest stays.
func TestADeleteWhoseIfMatchFailsLeavesTheToolsAlone(t *testing.T) {
	base, shared := filepath.Join(t.TempDir(), "tools"), filepath.Join(t.TempDir(), "runs")
	f := sessionDeleteFixture(t, map[string]any{"storage_dir": shared, "delete_transcripts": true}, map[string]any{"tool_storage_dir": base})
	manifest, transcript := writeRunManifest(t, shared, "sub_0000000a", sessionReference(t, f)+"\x00dev/coder", "")
	toolStorage, _, _ := openSessionTools(t, f, "local:demo", "dev/coder")
	if err := os.MkdirAll(toolStorage, 0o755); err != nil {
		t.Fatal(err)
	}
	relocated := filepath.Join(base, "demo")
	before := openToolKeys(f.service.resolver, relocated)
	if len(before) == 0 {
		t.Fatal("no tool folder open")
	}
	if err := f.service.resolver.DeleteSessionConfig(context.Background(), "local:demo", `"stale"`, true); err == nil {
		t.Fatal("a delete with a stale If-Match succeeded")
	}
	if after := openToolKeys(f.service.resolver, relocated); len(after) != len(before) {
		t.Fatalf("open tool folders %v, want %v", after, before)
	}
	for _, path := range []string{toolStorage, manifest, transcript, f.path("sessions/demo.json")} {
		if !pathExists(path) {
			t.Errorf("a failed delete removed %s", path)
		}
	}
}
