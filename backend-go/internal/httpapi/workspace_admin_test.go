package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

// workspaceAdminResolver is a resolver with the WorkspaceAdmin port, answering what the test
// sets and recording what it was asked.
type workspaceAdminResolver struct {
	fakeResolver
	mu        sync.Mutex
	register  func(id, path, label string) (WorkspaceInfo, error)
	reload    func() ([]WorkspaceInfo, error)
	registers [][3]string
	reloads   int
}

func (r *workspaceAdminResolver) RegisterWorkspace(_ context.Context, id, path, label string) (WorkspaceInfo, error) {
	r.mu.Lock()
	r.registers = append(r.registers, [3]string{id, path, label})
	register := r.register
	r.mu.Unlock()
	return register(id, path, label)
}

func (r *workspaceAdminResolver) ReloadWorkspaces(context.Context) ([]WorkspaceInfo, error) {
	r.mu.Lock()
	r.reloads++
	reload := r.reload
	r.mu.Unlock()
	return reload()
}

func (r *workspaceAdminResolver) calls() (registers, reloads int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.registers), r.reloads
}

func workspaceAdminHandler(t *testing.T, resolver *workspaceAdminResolver) *Handler {
	t.Helper()
	handler := testHandler(t, resolver, Config{
		APIToken:            testAPIToken,
		AllowedOrigins:      []string{crossOriginAllowed},
		MaxBodyBytes:        64,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
	})
	t.Cleanup(handler.Close)
	return handler
}

func workspaceAdminCall(handler http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

var workspaceAdminToken = map[string]string{"Authorization": "Bearer " + testAPIToken}

func TestRegisterWorkspaceRouteAnswersEachOutcome(t *testing.T) {
	resolver := &workspaceAdminResolver{}
	handler := workspaceAdminHandler(t, resolver)
	post := func(body string) *httptest.ResponseRecorder {
		return workspaceAdminCall(handler, http.MethodPost, "/api/workspaces", body, workspaceAdminToken)
	}
	check := func(name string, rec *httptest.ResponseRecorder, status int, body string) {
		t.Helper()
		if rec.Code != status || (body != "" && !strings.Contains(rec.Body.String(), body)) {
			t.Errorf("%s: %d %q, want %d containing %q", name, rec.Code, rec.Body.String(), status, body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q", name, got)
		}
	}

	// A body that is not one object with the known members never reaches the resolver.
	resolver.register = func(id, path, label string) (WorkspaceInfo, error) {
		t.Errorf("the resolver was called for a bad body: %q %q %q", id, path, label)
		return WorkspaceInfo{}, nil
	}
	check("empty body", post(""), http.StatusBadRequest, "JSON object")
	check("not JSON", post("{"), http.StatusBadRequest, "JSON object")
	check("an array", post(`[]`), http.StatusBadRequest, "JSON object")
	check("unknown member", post(`{"id":"b","path":"/b","extra":1}`), http.StatusBadRequest, "JSON object")
	check("trailing object", post(`{"id":"b","path":"/b"}{"id":"c"}`), http.StatusBadRequest, "one JSON object")
	check("trailing text", post(`{"id":"b","path":"/b"} x`), http.StatusBadRequest, "one JSON object")
	check("a member of the wrong type", post(`{"id":5}`), http.StatusBadRequest, "JSON object")
	check("body over the cap", post(`{"id":"b","path":"/`+strings.Repeat("x", 100)+`"}`), http.StatusRequestEntityTooLarge, "too large")
	if registers, _ := resolver.calls(); registers != 0 {
		t.Fatalf("%d calls reached the resolver", registers)
	}

	errorCases := []struct {
		name   string
		err    error
		status int
		text   string
	}{
		{"invalid", fmt.Errorf("%w: path is required", sessionfs.ErrInvalidWorkspace), http.StatusBadRequest, "path is required"},
		{"conflict", fmt.Errorf("%w: workspace id b is taken", sessionfs.ErrWorkspaceConflict), http.StatusConflict, "workspace id b is taken"},
		{"unavailable", ErrWorkspacesUnavailable, http.StatusNotImplemented, "cannot be changed"},
		{"internal", errors.New("open /secret/place/global.json: permission denied"), http.StatusInternalServerError, "internal server error"},
	}
	for _, tc := range errorCases {
		resolver.register = func(string, string, string) (WorkspaceInfo, error) { return WorkspaceInfo{}, tc.err }
		rec := post(`{"id":"b","path":"/b"}`)
		check(tc.name, rec, tc.status, tc.text)
		if strings.Contains(rec.Body.String(), "/secret") {
			t.Errorf("%s: the body shows an internal path: %q", tc.name, rec.Body.String())
		}
	}

	resolver.register = func(id, path, label string) (WorkspaceInfo, error) {
		return WorkspaceInfo{ID: id, Label: label, Directory: path}, nil
	}
	rec := post(`{"id":"b","path":"/work/b","label":"Bee"}`)
	check("created", rec, http.StatusCreated, `{"workspace":{"id":"b","label":"Bee","directory":"/work/b"}}`)
	resolver.mu.Lock()
	last := resolver.registers[len(resolver.registers)-1]
	resolver.mu.Unlock()
	if last != [3]string{"b", "/work/b", "Bee"} {
		t.Errorf("the resolver got %q", last)
	}
	check("created without a label", post(`{"id":"c","path":"/work/c"}`), http.StatusCreated, `"id":"c","label":""`)
}

func TestReloadWorkspacesRouteAnswersEachOutcome(t *testing.T) {
	resolver := &workspaceAdminResolver{}
	handler := workspaceAdminHandler(t, resolver)
	post := func(body string) *httptest.ResponseRecorder {
		return workspaceAdminCall(handler, http.MethodPost, "/api/workspaces/reload", body, workspaceAdminToken)
	}
	resolver.reload = func() ([]WorkspaceInfo, error) {
		return []WorkspaceInfo{{ID: "a", Directory: "/a", Start: true}}, nil
	}
	for _, body := range []string{"", "  \n", "{}", " {} "} {
		rec := post(body)
		if rec.Code != http.StatusOK || rec.Body.String() != `{"workspaces":[{"id":"a","label":"","directory":"/a","start":true}]}`+"\n" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("body %q: %d %q %v", body, rec.Code, rec.Body.String(), rec.Header())
		}
	}
	_, reloads := resolver.calls()
	if reloads != 4 {
		t.Fatalf("%d reloads, want 4", reloads)
	}
	for name, body := range map[string]string{"a member": `{"x":1}`, "not JSON": "reload", "an array": "[]", "two objects": "{}{}"} {
		if rec := post(body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if rec := post(strings.Repeat(" ", 100) + "{}"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the cap: %d, want 413", rec.Code)
	}
	if _, after := resolver.calls(); after != reloads {
		t.Fatalf("a bad body reached the resolver (%d reloads)", after)
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"bad layout", fmt.Errorf("%w: the workspace layout does not load: bad json", sessionfs.ErrInvalidWorkspace), http.StatusBadRequest},
		{"active runs", fmt.Errorf("%w: no run may be going", sessionfs.ErrWorkspaceConflict), http.StatusConflict},
		{"unavailable", ErrWorkspacesUnavailable, http.StatusNotImplemented},
		{"internal", errors.New("boom /secret"), http.StatusInternalServerError},
	} {
		resolver.reload = func() ([]WorkspaceInfo, error) { return nil, tc.err }
		rec := post("")
		if rec.Code != tc.status || strings.Contains(rec.Body.String(), "/secret") {
			t.Errorf("%s: %d %q, want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}
	}
	// A resolver that lists nothing answers an empty list, not null.
	resolver.reload = func() ([]WorkspaceInfo, error) { return nil, nil }
	if rec := post(""); rec.Code != http.StatusOK || rec.Body.String() != `{"workspaces":[]}`+"\n" {
		t.Errorf("an empty reload: %d %q", rec.Code, rec.Body.String())
	}
}

func TestWorkspaceAdminRoutesNeedTheTokenAndRefuseCrossSiteBeforeIt(t *testing.T) {
	resolver := &workspaceAdminResolver{
		register: func(id, path, label string) (WorkspaceInfo, error) { return WorkspaceInfo{ID: id}, nil },
		reload:   func() ([]WorkspaceInfo, error) { return nil, nil },
	}
	handler := workspaceAdminHandler(t, resolver)
	for _, path := range []string{"/api/workspaces", "/api/workspaces/reload"} {
		body := `{"id":"b","path":"/b"}`
		if rec := workspaceAdminCall(handler, http.MethodPost, path, body, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a token = %d, want 401", path, rec.Code)
		}
		if rec := workspaceAdminCall(handler, http.MethodPost, path, body, map[string]string{"Authorization": "Bearer " + strings.Repeat("x", len(testAPIToken))}); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with a wrong token = %d, want 401", path, rec.Code)
		}
		for _, site := range []string{"cross-site", "same-site"} {
			for _, token := range []map[string]string{nil, workspaceAdminToken} {
				headers := map[string]string{"Sec-Fetch-Site": site}
				for name, value := range token {
					headers[name] = value
				}
				if rec := workspaceAdminCall(handler, http.MethodPost, path, body, headers); rec.Code != http.StatusForbidden || rec.Body.String() != crossOriginDenied {
					t.Errorf("POST %s site=%s token=%v = %d %q, want 403 before the token", path, site, token != nil, rec.Code, rec.Body.String())
				}
			}
		}
		// An Origin off the allowlist is refused too, with the token.
		headers := map[string]string{"Origin": "https://evil.example.test", "Sec-Fetch-Site": "cross-site", "Authorization": "Bearer " + testAPIToken}
		if rec := workspaceAdminCall(handler, http.MethodPost, path, body, headers); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s from an unlisted origin = %d, want 403", path, rec.Code)
		}
	}
	if registers, reloads := resolver.calls(); registers != 0 || reloads != 0 {
		t.Fatalf("a refused request reached the resolver (%d registers, %d reloads)", registers, reloads)
	}
}

func TestWorkspaceAdminRoutesMethodsAndPaths(t *testing.T) {
	handler := workspaceAdminHandler(t, &workspaceAdminResolver{})
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead} {
		rec := workspaceAdminCall(handler, method, "/api/workspaces", "", workspaceAdminToken)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, POST" {
			t.Errorf("%s /api/workspaces = %d Allow %q, want 405 with GET, POST", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodHead} {
		rec := workspaceAdminCall(handler, method, "/api/workspaces/reload", "", workspaceAdminToken)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Errorf("%s /api/workspaces/reload = %d Allow %q, want 405 with POST", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, path := range []string{"/api/workspaces/", "/api/workspaces/other", "/api/workspaces/reload/", "/api/workspaces/reload/x", "/api/workspaces/Reload", "/api/workspaces/a/b"} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			if rec := workspaceAdminCall(handler, method, path, "{}", workspaceAdminToken); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", method, path, rec.Code)
			}
		}
	}
}

// HasActiveRuns follows the registry's running count.
func TestHandlerHasActiveRunsFollowsTheRunRegistry(t *testing.T) {
	handler := workspaceAdminHandler(t, &workspaceAdminResolver{})
	if handler.HasActiveRuns() {
		t.Fatal("a handler without runs reports an active one")
	}
	run, err := handler.runs.begin("s1\x00dev/base", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	if !handler.HasActiveRuns() {
		t.Fatal("a running run is not reported")
	}
	run.finish("completed", nil)
	if handler.HasActiveRuns() {
		t.Fatal("a finished run is still reported")
	}
	// A run a profile_message call started is not counted by the run cap, but it holds a
	// session's key, so it counts here.
	sourced, err := handler.runs.beginFrom("s2\x00dev/base", "turn-2", "profile_message", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !handler.HasActiveRuns() || handler.runs.running.Load() != 0 {
		t.Fatalf("a profile_message run: HasActiveRuns = %v, capped count = %d", handler.HasActiveRuns(), handler.runs.running.Load())
	}
	sourced.finish("completed", nil)
	sourced.finish("completed", nil) // a second finish does not count twice
	if handler.HasActiveRuns() || handler.runs.runningAll.Load() != 0 {
		t.Fatalf("after the profile_message run: HasActiveRuns = %v, count = %d", handler.HasActiveRuns(), handler.runs.runningAll.Load())
	}
}
