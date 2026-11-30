package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
)

// adminCall sends one admin API request with the token and returns the status and body.
func (w *messageWorkspaces) adminCall(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, w.api.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if cache := response.Header.Get("Cache-Control"); cache != "no-store" {
		t.Errorf("%s %s: Cache-Control = %q", method, path, cache)
	}
	return response.StatusCode, string(raw)
}

// listedWorkspaces are the ids GET /api/workspaces answers, in order.
func (w *messageWorkspaces) listedWorkspaces(t *testing.T) []string {
	t.Helper()
	status, body := w.adminCall(t, http.MethodGet, "/api/workspaces", "")
	var listed struct {
		Workspaces []httpapi.WorkspaceInfo `json:"workspaces"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
		t.Fatalf("GET /api/workspaces = %d %s", status, body)
	}
	ids := make([]string, 0, len(listed.Workspaces))
	for _, workspace := range listed.Workspaces {
		ids = append(ids, workspace.ID)
	}
	return ids
}

// holdRun starts a run of reference (dev/base) whose provider request waits, and returns once
// the provider has it, so the run is going. The function it returns lets the run end and waits
// for the registry to say so.
func (w *messageWorkspaces) holdRun(t *testing.T, reference string) (release func()) {
	t.Helper()
	gate, reached := make(chan struct{}), make(chan struct{}, 1)
	w.mu.Lock()
	w.holdOn, w.gate, w.reached = "hold-me", gate, reached
	w.mu.Unlock()
	finished := make(chan int, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodPost, w.api.URL+"/api/sessions/"+url.PathEscape(reference)+"/run?profile="+url.QueryEscape("dev/base"), strings.NewReader(`{"input":"hold-me"}`))
		request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			finished <- -1
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		finished <- response.StatusCode
	}()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not reach the provider")
	}
	if !w.service.api.HasActiveRuns() {
		t.Fatal("the registry does not know the run")
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		close(gate)
		select {
		case status := <-finished:
			if status != http.StatusOK {
				t.Errorf("the held run answered %d", status)
			}
		case <-time.After(30 * time.Second):
			t.Error("the held run did not end")
		}
		deadline := time.Now().Add(10 * time.Second)
		for w.service.api.HasActiveRuns() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if w.service.api.HasActiveRuns() {
			t.Error("the registry still holds the run")
		}
	}
	t.Cleanup(release)
	return release
}

func (w *messageWorkspaces) failedLayoutState() (failed, deferred bool) {
	resolver := w.service.resolver
	resolver.reloadMu.Lock()
	defer resolver.reloadMu.Unlock()
	return resolver.failedLayout != nil, resolver.deferredLayout != nil
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// POST /api/workspaces registers a workspace while the server runs: it is listed, a
// cross-workspace profile_message reaches it and its library answers, with no restart (WS-01).
func TestPostWorkspacesServesTheNewWorkspaceWithoutARestart(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("listed before = %q", ids)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err == nil {
		t.Fatal("a workspace not listed yet was reached")
	}
	if status := w.libraryStatus(t, "b"); status == http.StatusOK {
		t.Fatal("the library of a workspace not served yet answered")
	}

	status, body := w.adminCall(t, http.MethodPost, "/api/workspaces", `{"id":"b","path":`+quoteJSON(w.b)+`,"label":"Bee"}`)
	var created struct {
		Workspace httpapi.WorkspaceInfo `json:"workspace"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &created) != nil || created.Workspace.ID != "b" || created.Workspace.Label != "Bee" || created.Workspace.Directory != w.b || created.Workspace.Start {
		t.Fatalf("POST /api/workspaces = %d %s", status, body)
	}
	if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("listed after = %q", ids)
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

	// The refusals leave global.json as it is.
	other := t.TempDir()
	writeWorkspaceTestFile(t, filepath.Join(other, ".jad", "workspace.json"), `{}`)
	before := readFileString(t, w.globalSetting())
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"taken id":     {`{"id":"b","path":` + quoteJSON(other) + `}`, http.StatusConflict},
		"taken folder": {`{"id":"c","path":` + quoteJSON(w.b) + `}`, http.StatusConflict},
		"bad id":       {`{"id":"B d","path":` + quoteJSON(w.b) + `}`, http.StatusBadRequest},
		"relative":     {`{"id":"c","path":"b"}`, http.StatusBadRequest},
		"no workspace": {`{"id":"c","path":` + quoteJSON(t.TempDir()) + `}`, http.StatusBadRequest},
		"unknown key":  {`{"id":"c","path":"/c","x":1}`, http.StatusBadRequest},
	} {
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces", tc.body); status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, status, body, tc.status)
		}
	}
	if after := readFileString(t, w.globalSetting()); after != before {
		t.Fatalf("a refused registration changed global.json:\n%s", after)
	}
}

// POST /api/workspaces/reload serves the disk now: a profile_message rule added to global.json
// and a tool_definition_paths entry added to workspace.json, with the automatic check switched
// off so the route alone does it. A layout that does not load is 400 and the last good one stays.
func TestPostWorkspacesReloadServesTheDiskAndKeepsTheLastGoodLayout(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{aToolset: "coding/exec"})
	resolver := w.service.resolver
	// No automatic check from here on: only the route can bring the files in.
	resolver.lastLayoutCheck.Store(time.Now().Add(time.Hour).UnixNano())
	paths := func() []string {
		location, err := sessionfs.Resolve(resolver.currentRoots(), "a:s1")
		if err != nil {
			t.Fatal(err)
		}
		config, err := sessionfs.LoadSessionSettings(location, "dev/base", "")
		if err != nil {
			t.Fatal(err)
		}
		return config.ToolDefinitionPaths
	}

	one := filepath.Join(w.a, ".jad", "defs", "one.json")
	copySampleDefinition(t, "exec", one)
	writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "workspace.json"), `{"libraries":{"tool_definition_paths":["defs/*.json"]}}`)
	w.setGlobal(t, "profile_message", map[string]any{"deny": []any{map[string]any{"to": "local:b/*/review/*"}}})
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err != nil {
		t.Fatalf("the rule applied before the reload: %v", err)
	}
	if slices.Contains(paths(), one) {
		t.Fatal("the new entry applied before the reload")
	}
	status, body := w.adminCall(t, http.MethodPost, "/api/workspaces/reload", "")
	var reloaded struct {
		Workspaces []httpapi.WorkspaceInfo `json:"workspaces"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &reloaded) != nil || len(reloaded.Workspaces) != 2 {
		t.Fatalf("POST /api/workspaces/reload = %d %s", status, body)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); !isDenied(err, "global", "message") {
		t.Fatalf("after the reload: %v", err)
	}
	if !slices.Contains(paths(), one) {
		t.Fatalf("the glob entry was not read after the reload: %q", paths())
	}

	// A global.json that does not load: 400, the same workspaces and rules.
	good := readFileString(t, w.globalSetting())
	writeWorkspaceTestFile(t, w.globalSetting(), `{"workspaces":[`)
	status, body = w.adminCall(t, http.MethodPost, "/api/workspaces/reload", "{}")
	if status != http.StatusBadRequest || !strings.Contains(body, "does not load") {
		t.Fatalf("a broken global.json: %d %s", status, body)
	}
	if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("listed after the broken reload = %q", ids)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); !isDenied(err, "global", "message") {
		t.Fatalf("the last good rules after the broken reload: %v", err)
	}
	// Fixed and without the rule, the reload serves it again.
	writeWorkspaceTestFile(t, w.globalSetting(), good)
	w.setGlobal(t, "profile_message", nil)
	if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces/reload", ""); status != http.StatusOK {
		t.Fatalf("the fixed reload: %d %s", status, body)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); err != nil {
		t.Fatalf("after the rule was removed and reloaded: %v", err)
	}

	// A start workspace that would change is refused.
	w.setGlobal(t, "workspaces", []any{map[string]any{"id": "a2", "path": w.a}, map[string]any{"id": "b", "path": w.b}})
	status, body = w.adminCall(t, http.MethodPost, "/api/workspaces/reload", "")
	if status != http.StatusBadRequest || !strings.Contains(body, "start workspace") {
		t.Fatalf("a changed start workspace: %d %s", status, body)
	}
}

// The server serves one workspace or several: a canonical session reference is bare with one and
// qualified with several. While a run is going, a switch is refused (409) by the registration and
// the reload, global.json is not touched by the registration, and the automatic check defers the
// layout without marking it as one that does not load; once the run ends they all succeed.
func TestWorkspaceCountSwitchWaitsForActiveRuns(t *testing.T) {
	t.Run("one to several, registration then reload then automatic check", func(t *testing.T) {
		w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
		resolver := w.service.resolver
		release := w.holdRun(t, "s1")

		before := readFileString(t, w.globalSetting())
		status, body := w.adminCall(t, http.MethodPost, "/api/workspaces", `{"id":"b","path":`+quoteJSON(w.b)+`}`)
		if status != http.StatusConflict || !strings.Contains(body, "no run to be going") {
			t.Fatalf("a registration during a run: %d %s", status, body)
		}
		if after := readFileString(t, w.globalSetting()); after != before {
			t.Fatalf("the refused registration changed global.json:\n%s", after)
		}

		// global.json edited by hand: the reload route is refused, the file stays as edited.
		w.setGlobal(t, "workspaces", []any{map[string]any{"id": "a", "path": w.a}, map[string]any{"id": "b", "path": w.b}})
		edited := readFileString(t, w.globalSetting())
		status, body = w.adminCall(t, http.MethodPost, "/api/workspaces/reload", "")
		if status != http.StatusConflict || !strings.Contains(body, "no run to be going") {
			t.Fatalf("a reload during a run: %d %s", status, body)
		}
		if readFileString(t, w.globalSetting()) != edited {
			t.Fatal("the refused reload changed global.json")
		}
		if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a"}) {
			t.Fatalf("listed during the run = %q", ids)
		}

		// The automatic check defers, again and again, without marking the files as bad.
		for range 3 {
			forceLayoutCheck(resolver)
			if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a"}) {
				t.Fatalf("the automatic check served the switch during a run: %q", ids)
			}
		}
		if failed, deferred := w.failedLayoutState(); failed || !deferred {
			t.Fatalf("failedLayout set = %v, deferredLayout set = %v, want false and true", failed, deferred)
		}

		release()
		forceLayoutCheck(resolver)
		if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a", "b"}) {
			t.Fatalf("the automatic check after the run: %q", ids)
		}
		if failed, deferred := w.failedLayoutState(); failed || deferred {
			t.Fatalf("after the publish: failedLayout set = %v, deferredLayout set = %v", failed, deferred)
		}
	})

	t.Run("registration and reload succeed once the run ended", func(t *testing.T) {
		w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
		release := w.holdRun(t, "s1")
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces", `{"id":"b","path":`+quoteJSON(w.b)+`}`); status != http.StatusConflict {
			t.Fatalf("a registration during a run: %d %s", status, body)
		}
		release()
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces", `{"id":"b","path":`+quoteJSON(w.b)+`}`); status != http.StatusCreated {
			t.Fatalf("a registration after the run: %d %s", status, body)
		}
		if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a", "b"}) {
			t.Fatalf("listed = %q", ids)
		}
		// Back to one workspace by hand, while a run of a:s1 is going: refused too.
		release = w.holdRun(t, "a:s1")
		w.setGlobal(t, "workspaces", []any{map[string]any{"id": "a", "path": w.a}})
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces/reload", ""); status != http.StatusConflict {
			t.Fatalf("several to one during a run: %d %s", status, body)
		}
		if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a", "b"}) {
			t.Fatalf("listed during the run = %q", ids)
		}
		release()
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces/reload", ""); status != http.StatusOK {
			t.Fatalf("several to one after the run: %d %s", status, body)
		}
		if ids := w.listedWorkspaces(t); !slices.Equal(ids, []string{"a"}) {
			t.Fatalf("listed after = %q", ids)
		}
	})

	t.Run("a change that keeps several workspaces is served during a run", func(t *testing.T) {
		w := startMessageWorkspaces(t, messageWorkspaceOptions{})
		resolver := w.service.resolver
		w.holdRun(t, "a:s1")
		w.setGlobal(t, "profile_message", map[string]any{"deny": []any{map[string]any{"to": "local:b/*/review/*"}}})
		if status, body := w.adminCall(t, http.MethodPost, "/api/workspaces/reload", ""); status != http.StatusOK {
			t.Fatalf("a reload that keeps two workspaces during a run: %d %s", status, body)
		}
		if _, err := w.prepare(t, ownerA, "b:s1", "review/reviewer"); !isDenied(err, "global", "message") {
			t.Fatalf("the rule during the run: %v", err)
		}
		if resolver.hasActiveRuns() != true {
			t.Fatal("the resolver does not see the run")
		}
	})
}

func TestHasActiveRunsSeesTheHandlerAndThePersistentRuns(t *testing.T) {
	resolver := &Resolver{}
	if resolver.hasActiveRuns() {
		t.Fatal("a resolver without a check reports a run")
	}
	active := false
	resolver.SetHasActiveRuns(func() bool { return active })
	if resolver.hasActiveRuns() {
		t.Fatal("the check says none")
	}
	active = true
	if !resolver.hasActiveRuns() {
		t.Fatal("the check says a run")
	}
	active = false
	run := resolver.runStops.begin("s1", "dev/base", "key")
	if !resolver.hasActiveRuns() {
		t.Fatal("a persistent run is not seen")
	}
	resolver.runStops.end(run)
	if resolver.hasActiveRuns() {
		t.Fatal("an ended persistent run is still seen")
	}
}

// A resolver that cannot load the layout again is a 501 for both routes.
func TestWorkspaceAdminRoutesAre501WithoutTheLoadOptions(t *testing.T) {
	resolver := resolverServing([]sessionfs.Root{{ID: "local", Directory: t.TempDir()}})
	handler, err := httpapi.NewHandler(httpapi.Config{APIToken: integrationAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, SnapshotTurns: 24, MaxPageTurns: 50, MaxInlinePartBytes: 1024, ShutdownTimeout: 50 * time.Millisecond}, resolver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	for path, body := range map[string]string{"/api/workspaces/reload": "", "/api/workspaces": `{"id":"c","path":"/c"}`} {
		request, _ := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotImplemented {
			t.Errorf("POST %s = %d, want 501", path, response.StatusCode)
		}
	}
}

// A run that starts between the registration's first look and the load of the new layout: the
// load refuses the switch and global.json is put back byte for byte.
func TestRegisterWorkspaceRestoresGlobalJSONWhenARunStartsDuringIt(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	resolver := w.service.resolver
	before := readFileString(t, w.globalSetting())
	var calls atomic.Int32
	resolver.SetHasActiveRuns(func() bool { return calls.Add(1) > 1 })
	_, err := resolver.RegisterWorkspace(context.Background(), "b", w.b, "")
	if !errors.Is(err, errActiveRunModeChange) || !errors.Is(err, sessionfs.ErrWorkspaceConflict) {
		t.Fatalf("RegisterWorkspace = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("the run check was asked %d times, want the pre-check and the load", calls.Load())
	}
	if after := readFileString(t, w.globalSetting()); after != before {
		t.Fatalf("global.json was not put back:\n%s", after)
	}
	if ids := resolver.WorkspaceIDs(); !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("WorkspaceIDs = %q", ids)
	}
}
