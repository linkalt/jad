package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

func (w *messageWorkspaces) globalSetting() string {
	return filepath.Join(filepath.Dir(w.a), "home", ".jad", "global.json")
}

// setGlobal rewrites one top-level key of global.json (nil removes it).
func (w *messageWorkspaces) setGlobal(t *testing.T, key string, value any) {
	t.Helper()
	raw, err := os.ReadFile(w.globalSetting())
	if err != nil {
		t.Fatal(err)
	}
	var setting map[string]any
	if err := json.Unmarshal(raw, &setting); err != nil {
		t.Fatal(err)
	}
	if value == nil {
		delete(setting, key)
	} else {
		setting[key] = value
	}
	encoded, _ := json.Marshal(setting)
	writeWorkspaceTestFile(t, w.globalSetting(), string(encoded))
}

// forceLayoutCheck lets the next read check the layout files without waiting out the interval.
func forceLayoutCheck(r *Resolver) { r.lastLayoutCheck.Store(0) }

func (w *messageWorkspaces) libraryStatus(t *testing.T, workspace string) int {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, w.api.URL+"/api/library?workspace="+workspace, nil)
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func remotePolicy(w *messageWorkspaces, reference, profile string) error {
	return remoteBackend{resolver: w.service.resolver}.checkPolicy(httpapi.ResolvedSession{Reference: reference, Profile: profile})
}

// A workspace registered while the server runs is listed in global.json and served at once:
// /api/workspaces, a cross-workspace profile_message, the root library and the remote API's
// workspace ids and policy see it, without a restart (WS-01).
func TestRegisterWorkspaceServesItWithoutARestart(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	resolver := w.service.resolver
	ctx := context.Background()
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err == nil {
		t.Fatal("a workspace not listed yet was reached")
	}
	if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("WorkspaceIDs before = %q", ids)
	}
	if status := w.libraryStatus(t, "b"); status == http.StatusOK {
		t.Fatal("the library of a workspace not served yet answered")
	}
	if err := remotePolicy(w, "b:s1", "review/reviewer"); !errors.Is(err, remoteapi.ErrNoSession) {
		t.Fatalf("remote policy before = %v", err)
	}
	original, _ := os.ReadFile(w.globalSetting())

	info, err := resolver.RegisterWorkspace(ctx, "b", w.b, "Bee")
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != "b" || info.Label != "Bee" || info.Directory != w.b || info.Start || info.Unavailable != "" {
		t.Fatalf("info = %+v", info)
	}
	written, _ := os.ReadFile(w.globalSetting())
	var setting map[string]json.RawMessage
	var entries []map[string]string
	if err := json.Unmarshal(written, &setting); err != nil || json.Unmarshal(setting["workspaces"], &entries) != nil || len(entries) != 2 || entries[1]["id"] != "b" || entries[1]["path"] != w.b || string(written) == string(original) {
		t.Fatalf("global.json after the registration:\n%s", written)
	}
	if setting["libraries"] == nil {
		t.Fatal("the other keys of global.json were lost")
	}
	listed, err := resolver.Workspaces(ctx)
	if err != nil || len(listed) != 2 || listed[1].ID != "b" {
		t.Fatalf("Workspaces = %+v %v", listed, err)
	}
	if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("WorkspaceIDs after = %q", ids)
	}
	plan, err := w.prepare(t, ownerA, "b:s1", "review/reviewer")
	if err != nil {
		t.Fatalf("a message to the registered workspace: %v", err)
	}
	if outcome := w.send(t, plan); outcome.Err != nil {
		t.Fatalf("outcome = %+v", outcome)
	}
	if status := w.libraryStatus(t, "b"); status != http.StatusOK {
		t.Fatalf("the library of the registered workspace: %d", status)
	}
	if err := remotePolicy(w, "b:s1", "review/reviewer"); err != nil {
		t.Fatalf("remote policy after = %v", err)
	}
}

// A registration that fails leaves global.json byte for byte as it was and the served
// workspaces as they were: a taken id or folder, a bad path, and a workspace whose
// workspace.json does not load (global.json is put back after the reload refuses it).
func TestRegisterWorkspaceFailureLeavesGlobalJSONAndTheSnapshot(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	resolver := w.service.resolver
	ctx := context.Background()
	writeWorkspaceTestFile(t, filepath.Join(w.b, ".jad", "workspace.json"), `{"not_a_key":true}`)
	original, _ := os.ReadFile(w.globalSetting())
	before := resolver.currentSnapshot()
	for _, c := range []struct {
		name, id, path string
		want           error
	}{
		{"taken id", "a", w.b, sessionfs.ErrWorkspaceConflict},
		{"taken folder", "other", w.a, sessionfs.ErrWorkspaceConflict},
		{"bad id", "../b", w.b, sessionfs.ErrInvalidWorkspace},
		{"no workspace there", "c", t.TempDir(), sessionfs.ErrInvalidWorkspace},
		{"broken workspace.json", "b", w.b, sessionfs.ErrInvalidWorkspace},
	} {
		if _, err := resolver.RegisterWorkspace(ctx, c.id, c.path, ""); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if now, _ := os.ReadFile(w.globalSetting()); string(now) != string(original) {
			t.Fatalf("%s left global.json changed:\n%s", c.name, now)
		}
		if resolver.currentSnapshot() != before {
			t.Fatalf("%s replaced the served workspaces", c.name)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := resolver.RegisterWorkspace(cancelled, "b", w.b, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled registration: %v", err)
	}
	// Fixed, the same registration goes through.
	writeWorkspaceTestFile(t, filepath.Join(w.b, ".jad", "workspace.json"), `{}`)
	if _, err := resolver.RegisterWorkspace(ctx, "b", w.b, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.RegisterWorkspace(ctx, "b2", w.b, ""); !errors.Is(err, sessionfs.ErrWorkspaceConflict) {
		t.Fatalf("the same folder again: %v", err)
	}
}

// The profile_message rules of global.json and workspace.json take effect on the next call once
// the files change, through ReloadWorkspaces or the automatic check, for local and remote callers
// (WS-11); the session list's cached settings go with the old layout.
func TestProfileMessageRulesReloadWithoutARestart(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	resolver := w.service.resolver
	ctx := context.Background()
	bSetting := filepath.Join(w.b, ".jad", "workspace.json")
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.ListSessions(ctx, "", nil); err != nil {
		t.Fatal(err)
	}
	if resolver.listSettingsCache.len() == 0 {
		t.Fatal("the session list cached nothing")
	}

	// workspace.json deny, explicit reload.
	writeWorkspaceTestFile(t, bSetting, `{"profile_message":{"deny":[{}]}}`)
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err != nil {
		t.Fatalf("the rule applied before any reload or check: %v", err)
	}
	if _, err := resolver.ReloadWorkspaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := resolver.listSettingsCache.len(); n != 0 {
		t.Fatalf("the reload kept %d cached session settings", n)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); !isDenied(err, "workspace:b", "message") {
		t.Fatalf("after ReloadWorkspaces: %v", err)
	}
	if err := remotePolicy(w, "b:s1", "review/reviewer"); !errors.Is(err, remoteapi.ErrForbidden) {
		t.Fatalf("remote after ReloadWorkspaces: %v", err)
	}

	// global.json deny, automatic check.
	writeWorkspaceTestFile(t, bSetting, `{}`)
	w.setGlobal(t, "profile_message", map[string]any{"deny": []any{map[string]any{"to": "local:b/*/review/*"}}})
	forceLayoutCheck(resolver)
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); !isDenied(err, "global", "message") {
		t.Fatalf("after the automatic check: %v", err)
	}
	if err := remotePolicy(w, "b:s1", "review/reviewer"); !errors.Is(err, remoteapi.ErrForbidden) {
		t.Fatalf("remote after the automatic check: %v", err)
	}
	w.setGlobal(t, "profile_message", nil)
	forceLayoutCheck(resolver)
	if err := remotePolicy(w, "b:s1", "review/reviewer"); err != nil {
		t.Fatalf("remote once the global rule is gone: %v", err)
	}

	// allow_reset, automatic check, both ways.
	reset := withTrigger(sessionfs.ProfileMessageContextReset, 0)
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer", reset); !isDenied(err, "workspace:b", "reset") {
		t.Fatalf("a reset without allow_reset: %v", err)
	}
	writeWorkspaceTestFile(t, bSetting, `{"profile_message":{"allow_reset":[{"from":"local:a/*/dev/*"}]}}`)
	forceLayoutCheck(resolver)
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer", reset); err != nil {
		t.Fatalf("a reset once allow_reset is added: %v", err)
	}
	writeWorkspaceTestFile(t, bSetting, `{}`)
	forceLayoutCheck(resolver)
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer", reset); !isDenied(err, "workspace:b", "reset") {
		t.Fatalf("a reset once allow_reset is gone: %v", err)
	}
}

func copySampleDefinition(t *testing.T, name, to string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "tools", "native", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestFile(t, to, string(raw))
}

func definitionPathsOf(t *testing.T, r *Resolver) []string {
	t.Helper()
	location, err := sessionfs.Resolve(r.liveRoots(), "a:s1")
	if err != nil {
		t.Fatal(err)
	}
	config, err := sessionfs.LoadSessionSettings(location, "dev/base", "")
	if err != nil {
		t.Fatal(err)
	}
	return config.ToolDefinitionPaths
}

// tool_definition_paths are expanded again when they change: a new entry in workspace.json, a
// new file a glob matches, and the files themselves, which every catalog build reads (WS-09).
func TestToolDefinitionPathsReloadWithoutARestart(t *testing.T) {
	// dev/base of a uses exec, which only the glob's one.json defines.
	w := startMessageWorkspaces(t, messageWorkspaceOptions{aToolset: "coding/exec"})
	resolver := w.service.resolver
	ctx := context.Background()
	defs := filepath.Join(w.a, ".jad", "defs")
	one, two := filepath.Join(defs, "one.json"), filepath.Join(defs, "two.json")
	copySampleDefinition(t, "exec", one)
	if slices.Contains(definitionPathsOf(t, resolver), one) {
		t.Fatal("a file no entry names was read")
	}
	if _, err := resolver.ListTools(ctx, "a:s1", "dev/base"); err == nil {
		t.Fatal("exec was defined before any entry named one.json")
	}

	writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "workspace.json"), `{"libraries":{"tool_definition_paths":["defs/*.json"]}}`)
	forceLayoutCheck(resolver)
	paths := definitionPathsOf(t, resolver)
	if !slices.Contains(paths, one) || slices.Contains(paths, two) {
		t.Fatalf("after the new entry: %q", paths)
	}

	copySampleDefinition(t, "tool_smith", two)
	forceLayoutCheck(resolver)
	if paths := definitionPathsOf(t, resolver); !slices.Contains(paths, one) || !slices.Contains(paths, two) {
		t.Fatalf("after a new file the glob matches: %q", paths)
	}
	if _, err := resolver.ListTools(ctx, "a:s1", "dev/base"); err != nil {
		t.Fatal(err)
	}

	// A file the list names is read again by every catalog build.
	writeWorkspaceTestFile(t, one, `{"tools":`)
	if _, err := resolver.ListTools(ctx, "a:s1", "dev/base"); err == nil {
		t.Fatal("a broken definition file was not read again")
	}
	copySampleDefinition(t, "exec", one)
	if _, err := resolver.ListTools(ctx, "a:s1", "dev/base"); err != nil {
		t.Fatal(err)
	}

	// A removed file leaves the glob's matches; the next check sees the folder change.
	if err := os.Remove(two); err != nil {
		t.Fatal(err)
	}
	forceLayoutCheck(resolver)
	if paths := definitionPathsOf(t, resolver); !slices.Contains(paths, one) || slices.Contains(paths, two) {
		t.Fatalf("after the file was removed: %q", paths)
	}
}

// A global.json or workspace.json that does not load (half written) keeps the last good
// layout for every reader, also under concurrent reads; an explicit reload returns the error;
// once fixed, the next check serves the new files.
func TestInvalidLayoutKeepsTheLastGoodSnapshotUnderConcurrentReads(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	resolver := w.service.resolver
	ctx := context.Background()
	stop := make(chan struct{})
	var readers sync.WaitGroup
	var failures sync.Map
	for reader := range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				forceLayoutCheck(resolver)
				if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a", "b"}) {
					failures.Store(reader, ids)
				}
				if _, err := resolver.WorkspaceLibraries("b"); err != nil {
					failures.Store(reader, err)
				}
				if listed, err := resolver.Workspaces(ctx); err != nil || len(listed) != 2 {
					failures.Store(reader, listed)
				}
				if _, err := sessionfs.Resolve(resolver.liveRoots(), "b:s1"); err != nil {
					failures.Store(reader, err)
				}
			}
		}()
	}
	good, _ := os.ReadFile(w.globalSetting())
	aSetting := filepath.Join(w.a, ".jad", "workspace.json")
	before := resolver.currentSnapshot()

	writeWorkspaceTestFile(t, w.globalSetting(), string(good[:len(good)/2]))
	forceLayoutCheck(resolver)
	resolver.maybeRefreshLayout()
	if _, err := resolver.ReloadWorkspaces(context.Background()); err == nil {
		t.Error("a half-written global.json reloaded")
	}
	// The start workspace's file breaks before global.json is good again, so no moment of the
	// files loads.
	writeWorkspaceTestFile(t, aSetting, `{"profile_message":`)
	writeWorkspaceTestFile(t, w.globalSetting(), string(good))
	forceLayoutCheck(resolver)
	resolver.maybeRefreshLayout()
	if _, err := resolver.ReloadWorkspaces(context.Background()); err == nil {
		t.Error("a broken workspace.json of the start workspace reloaded")
	}
	if resolver.currentSnapshot() != before {
		t.Error("a layout that does not load replaced the served one")
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err != nil {
		t.Errorf("the last good layout stopped serving: %v", err)
	}

	// A reader that checked just before may still be loading it; the next reads get it.
	writeWorkspaceTestFile(t, aSetting, `{"profile_message":{"deny":[{"to":"local:b/*/*/*"}]}}`)
	deadline := time.Now().Add(10 * time.Second)
	for {
		forceLayoutCheck(resolver)
		_, err := w.prepare(t, ownerA, "b:s1", "review/reviewer")
		if isDenied(err, "workspace:a", "message") {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the fixed layout was not served: %v", err)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	readers.Wait()
	failures.Range(func(reader, got any) bool {
		t.Errorf("reader %v saw %v", reader, got)
		return true
	})
}

// A resolver not made from LoadConfig has nothing to load again.
func TestReloadNeedsTheLoadOptions(t *testing.T) {
	resolver := resolverServing([]sessionfs.Root{{ID: "local", Directory: t.TempDir()}})
	if _, err := resolver.ReloadWorkspaces(context.Background()); !errors.Is(err, ErrReloadUnavailable) {
		t.Fatalf("ReloadWorkspaces = %v", err)
	}
	if _, err := resolver.RegisterWorkspace(context.Background(), "x", t.TempDir(), ""); !errors.Is(err, ErrReloadUnavailable) {
		t.Fatalf("RegisterWorkspace = %v", err)
	}
}

// A session list's load that began before a reload cleared the cache is not cached after it:
// it was composed with the old layout.
func TestListSettingsCacheDropsALoadThatBeganBeforeAClear(t *testing.T) {
	var cache listSettingsCache
	stale := cache.currentGeneration()
	cache.put("one", listSettingsEntry{}, stale)
	cache.clear()
	cache.put("two", listSettingsEntry{}, stale)
	if n := cache.len(); n != 0 {
		t.Fatalf("%d entries after the clear, want 0", n)
	}
	cache.put("three", listSettingsEntry{}, cache.currentGeneration())
	if n := cache.len(); n != 1 {
		t.Fatalf("%d entries, want the one loaded after the clear", n)
	}
}
