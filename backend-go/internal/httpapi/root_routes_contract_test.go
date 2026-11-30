package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/contentlibrary"
)

// The expected statuses, headers, bodies and stub call counts below were captured
// literally from Handler.route at commit 74b7c135 before replacing the four
// authenticated root-group branches with a private table.

const contractAssetID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type contractRootLibrary struct {
	listCalls []string
	readCalls []recordedRead
}

func (l *contractRootLibrary) List(_ context.Context, workspace string) (contentlibrary.Catalog, error) {
	l.listCalls = append(l.listCalls, workspace)
	return contentlibrary.Catalog{
		Prompts:   []contentlibrary.Summary{},
		Templates: []contentlibrary.Summary{},
		Skills:    []contentlibrary.Summary{},
		Commands:  []contentlibrary.Summary{},
	}, nil
}

func (l *contractRootLibrary) Read(_ context.Context, kind contentlibrary.Kind, id, workspace string) (contentlibrary.Asset, bool, error) {
	l.readCalls = append(l.readCalls, recordedRead{kind: kind, id: id, workspace: workspace})
	return contentlibrary.Asset{
		ID:          id,
		Kind:        kind,
		Name:        "n",
		Description: "d",
		Source:      "s",
		Content:     "body $ARGUMENTS",
		CommandFields: contentlibrary.CommandFields{
			Command: "cmd",
		},
	}, true, nil
}

type contractCatalogResolver struct {
	*fakeResolver
	listCatalogCalls   [][2]string
	readCatalogCalls   [][3]string
	writeCatalogCalls  [][3]string
	deleteCatalogCalls [][3]string
	workspaceCalls     int
	sessionListCalls   int
}

func (r *contractCatalogResolver) ListCatalogFiles(_ context.Context, kind, scope string) ([]CatalogFileInfo, error) {
	r.listCatalogCalls = append(r.listCatalogCalls, [2]string{kind, scope})
	return []CatalogFileInfo{}, nil
}

func (r *contractCatalogResolver) ReadCatalogFile(_ context.Context, kind, id, scope string) (CatalogFile, error) {
	r.readCatalogCalls = append(r.readCatalogCalls, [3]string{kind, id, scope})
	return CatalogFile{
		CatalogFileInfo: CatalogFileInfo{ID: id, ETag: `"e1"`},
		Data:            []byte(`{"id":"openai/default"}`),
	}, nil
}

func (r *contractCatalogResolver) WriteCatalogFile(_ context.Context, kind, id, scope string, _ []byte, _, _ string) (CatalogFileInfo, bool, error) {
	r.writeCatalogCalls = append(r.writeCatalogCalls, [3]string{kind, id, scope})
	return CatalogFileInfo{ID: id, ETag: `"e2"`}, false, nil
}

func (r *contractCatalogResolver) DeleteCatalogFile(_ context.Context, kind, id, scope, _ string) error {
	r.deleteCatalogCalls = append(r.deleteCatalogCalls, [3]string{kind, id, scope})
	return nil
}

func (r *contractCatalogResolver) Workspaces(_ context.Context) ([]WorkspaceInfo, error) {
	r.workspaceCalls++
	return []WorkspaceInfo{{
		ID:        "w1",
		Label:     "W1",
		Directory: "/w1",
		Start:     true,
	}}, nil
}

var (
	_ CatalogFiles    = (*contractCatalogResolver)(nil)
	_ WorkspaceLister = (*contractCatalogResolver)(nil)
	_ SessionCatalog  = (*contractCatalogResolver)(nil)
)

func (r *contractCatalogResolver) ListSessions(_ context.Context, _ string, _ SessionRunProvider) (CatalogResponse, error) {
	r.sessionListCalls++
	return CatalogResponse{Body: json.RawMessage(`{"sessions":[]}`), ETag: `"s1"`}, nil
}

func (r *contractCatalogResolver) ReadSessionSnapshot(context.Context, string, string, SnapshotOptions, string, SessionRunProvider) (CatalogResponse, error) {
	return CatalogResponse{}, nil
}

func (r *contractCatalogResolver) ReadSessionHistory(context.Context, string, string, string) (CatalogResponse, error) {
	return CatalogResponse{}, nil
}

func (r *contractCatalogResolver) ReadSessionMessage(context.Context, string, string, string, *int64) (json.RawMessage, error) {
	return nil, nil
}

func newContractHandler(t *testing.T, withPorts bool, allowedOrigins []string) (*Handler, *contractRootLibrary, *contractCatalogResolver) {
	t.Helper()
	config := Config{
		APIToken:            testAPIToken,
		AllowedOrigins:      allowedOrigins,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
		SnapshotTurns:       24,
		MaxPageTurns:        50,
		MaxInlinePartBytes:  16 * 1024,
		ShutdownTimeout:     50 * time.Millisecond,
		ForkNameMaxBytes:    42,
	}
	if !withPorts {
		handler, err := NewHandler(config, &fakeResolver{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(handler.Close)
		return handler, nil, nil
	}
	lib := &contractRootLibrary{}
	resolver := &contractCatalogResolver{fakeResolver: &fakeResolver{}}
	handler, err := NewHandlerWithRootLibrary(config, resolver, lib)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	return handler, lib, resolver
}

type contractStubCounts struct {
	libList     int
	libRead     int
	catList     int
	catRead     int
	catWrite    int
	catDelete   int
	workspaces  int
	sessionList int
}

type contractExpectation struct {
	status          int
	wwwAuthenticate string
	allow           string
	cacheControl    string
	contentType     string
	etag            string
	corsOrigin      string
	corsVary        string
	corsHeaders     string
	corsExpose      string
	corsMethods     string
	body            string
	calls           contractStubCounts
}

func assertContractResponse(t *testing.T, name string, resp *httptest.ResponseRecorder, lib *contractRootLibrary, resolver *contractCatalogResolver, want contractExpectation) {
	t.Helper()
	if resp.Code != want.status {
		t.Errorf("%s: status = %d, want %d; body=%q", name, resp.Code, want.status, resp.Body.String())
	}
	if got := resp.Header().Get("WWW-Authenticate"); got != want.wwwAuthenticate {
		t.Errorf("%s: WWW-Authenticate = %q, want %q", name, got, want.wwwAuthenticate)
	}
	if got := resp.Header().Get("Allow"); got != want.allow {
		t.Errorf("%s: Allow = %q, want %q", name, got, want.allow)
	}
	if got := resp.Header().Get("Cache-Control"); got != want.cacheControl {
		t.Errorf("%s: Cache-Control = %q, want %q", name, got, want.cacheControl)
	}
	if got := resp.Header().Get("Content-Type"); got != want.contentType {
		t.Errorf("%s: Content-Type = %q, want %q", name, got, want.contentType)
	}
	if got := resp.Header().Get("ETag"); got != want.etag {
		t.Errorf("%s: ETag = %q, want %q", name, got, want.etag)
	}
	if got := resp.Header().Get("Access-Control-Allow-Origin"); got != want.corsOrigin {
		t.Errorf("%s: Access-Control-Allow-Origin = %q, want %q", name, got, want.corsOrigin)
	}
	if got := resp.Header().Get("Vary"); got != want.corsVary {
		t.Errorf("%s: Vary = %q, want %q", name, got, want.corsVary)
	}
	if got := resp.Header().Get("Access-Control-Allow-Headers"); got != want.corsHeaders {
		t.Errorf("%s: Access-Control-Allow-Headers = %q, want %q", name, got, want.corsHeaders)
	}
	if got := resp.Header().Get("Access-Control-Expose-Headers"); got != want.corsExpose {
		t.Errorf("%s: Access-Control-Expose-Headers = %q, want %q", name, got, want.corsExpose)
	}
	if got := resp.Header().Get("Access-Control-Allow-Methods"); got != want.corsMethods {
		t.Errorf("%s: Access-Control-Allow-Methods = %q, want %q", name, got, want.corsMethods)
	}
	if got := resp.Body.String(); got != want.body {
		t.Errorf("%s: body = %q, want %q", name, got, want.body)
	}
	var gotCalls contractStubCounts
	if lib != nil {
		gotCalls.libList = len(lib.listCalls)
		gotCalls.libRead = len(lib.readCalls)
	}
	if resolver != nil {
		gotCalls.catList = len(resolver.listCatalogCalls)
		gotCalls.catRead = len(resolver.readCatalogCalls)
		gotCalls.catWrite = len(resolver.writeCatalogCalls)
		gotCalls.catDelete = len(resolver.deleteCatalogCalls)
		gotCalls.workspaces = resolver.workspaceCalls
		gotCalls.sessionList = resolver.sessionListCalls
	}
	if gotCalls != want.calls {
		t.Errorf("%s: stub calls = %+v, want %+v", name, gotCalls, want.calls)
	}
}

func sendContractRequest(handler *Handler, method, target, token, origin string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	switch token {
	case "valid":
		req.Header.Set("Authorization", "Bearer "+testAPIToken)
	case "wrong":
		req.Header.Set("Authorization", "Bearer wrong-token-0123456789abcdef0123")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestRootRoutesContractMatrix(t *testing.T) {
	wantUnauthorized := contractExpectation{
		status:          http.StatusUnauthorized,
		wwwAuthenticate: `Bearer realm="jad"`,
		cacheControl:    "no-store",
		contentType:     "application/json; charset=utf-8",
		body:            "{\"error\":\"API token required\"}\n",
	}
	wantNotFound := contractExpectation{
		status:       http.StatusNotFound,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"not found\"}\n",
	}
	wantCatalogMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"method not allowed\"}\n",
	}
	wantWorkspaceMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		allow:        "GET, POST",
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the workspaces take GET and POST\"}\n",
	}
	// The stub resolver has no WorkspaceAdmin: the registration is 501 behind the token.
	wantWorkspaceUnavailable := contractExpectation{
		status:       http.StatusNotImplemented,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the workspaces of this server cannot be changed while it runs\"}\n",
	}
	wantWorkspaceReloadMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		allow:        http.MethodPost,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the workspace reload takes POST\"}\n",
	}
	wantServerMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		allow:        http.MethodGet,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the server info takes GET\"}\n",
	}
	wantServerOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"fork_name_max_bytes\":42}\n",
	}
	wantWorkspacesOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"workspaces\":[{\"id\":\"w1\",\"label\":\"W1\",\"directory\":\"/w1\",\"start\":true}]}\n",
		calls:        contractStubCounts{workspaces: 1},
	}
	wantLibraryListOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"prompts\":[],\"templates\":[],\"skills\":[],\"commands\":[]}\n",
		calls:        contractStubCounts{libList: 1},
	}
	wantLibraryReadOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"asset\":{\"id\":\"" + contractAssetID + "\",\"kind\":\"prompt\",\"name\":\"n\",\"description\":\"d\",\"source\":\"s\",\"content\":\"body $ARGUMENTS\",\"command\":\"cmd\"}}\n",
		calls:        contractStubCounts{libRead: 1},
	}
	wantLibraryExpandBadBody := contractExpectation{
		status:       http.StatusBadRequest,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"body must be {\\\"arguments\\\": string}\"}\n",
	}
	wantCatalogListOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"files\":[]}\n",
		calls:        contractStubCounts{catList: 1},
	}
	wantCatalogReadOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		etag:         `"e1"`,
		body:         `{"id":"openai/default"}`,
		calls:        contractStubCounts{catRead: 1},
	}
	wantCatalogWriteOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		etag:         `"e2"`,
		body:         "{\"id\":\"openai/default\",\"etag\":\"\\\"e2\\\"\"}\n",
		calls:        contractStubCounts{catWrite: 1},
	}
	wantCatalogDeleteOK := contractExpectation{
		status: http.StatusNoContent,
		calls:  contractStubCounts{catDelete: 1},
	}
	wantHealthOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"ok\":true}\n",
	}
	wantSessionListOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         `{"sessions":[]}`,
		calls:        contractStubCounts{sessionList: 1},
	}

	type pathOutcome struct {
		path      string
		needsAuth bool
		onValid   map[string]contractExpectation
	}

	routes := []pathOutcome{
		{
			path:      "/api/library",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantLibraryListOK,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/library/",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/library/prompt",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/library/prompt/" + contractAssetID,
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantLibraryReadOK,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/library/command/cmd-1/expand",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantLibraryExpandBadBody,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/catalog",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/catalog/models",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantCatalogListOK,
				http.MethodPost:   wantCatalogMethodNotAllowed,
				http.MethodPut:    wantCatalogMethodNotAllowed,
				http.MethodDelete: wantCatalogMethodNotAllowed,
				http.MethodHead:   wantCatalogMethodNotAllowed,
			},
		},
		{
			path:      "/api/catalog/models/openai",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/catalog/models/openai/default",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantCatalogReadOK,
				http.MethodPost:   wantCatalogMethodNotAllowed,
				http.MethodPut:    wantCatalogWriteOK,
				http.MethodDelete: wantCatalogDeleteOK,
				http.MethodHead:   wantCatalogMethodNotAllowed,
			},
		},
		{
			path:      "/api/workspaces",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantWorkspacesOK,
				http.MethodPost:   wantWorkspaceUnavailable,
				http.MethodPut:    wantWorkspaceMethodNotAllowed,
				http.MethodDelete: wantWorkspaceMethodNotAllowed,
				http.MethodHead:   wantWorkspaceMethodNotAllowed,
			},
		},
		{
			path:      "/api/workspaces/",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/workspaces/x",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			// The reload takes POST only; the stub resolver cannot reload, so POST is 501.
			path:      "/api/workspaces/reload",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantWorkspaceReloadMethodNotAllowed,
				http.MethodPost:   wantWorkspaceUnavailable,
				http.MethodPut:    wantWorkspaceReloadMethodNotAllowed,
				http.MethodDelete: wantWorkspaceReloadMethodNotAllowed,
				http.MethodHead:   wantWorkspaceReloadMethodNotAllowed,
			},
		},
		{
			path:      "/api/server",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantServerOK,
				http.MethodPost:   wantServerMethodNotAllowed,
				http.MethodPut:    wantServerMethodNotAllowed,
				http.MethodDelete: wantServerMethodNotAllowed,
				http.MethodHead:   wantServerMethodNotAllowed,
			},
		},
		{
			// The server group takes deeper paths (the budget routes) behind the token; any
			// other one is 404.
			path:      "/api/server/x",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantNotFound,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/serverx",
			needsAuth: false,
		},
		{
			path:      "/api/Server",
			needsAuth: false,
		},
		{
			path:      "/api/%6Cibrary",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantLibraryListOK,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api/%63atalog/models",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantCatalogListOK,
				http.MethodPost:   wantCatalogMethodNotAllowed,
				http.MethodPut:    wantCatalogMethodNotAllowed,
				http.MethodDelete: wantCatalogMethodNotAllowed,
				http.MethodHead:   wantCatalogMethodNotAllowed,
			},
		},
		{
			path:      "/api/%77orkspaces",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantWorkspacesOK,
				http.MethodPost:   wantWorkspaceUnavailable,
				http.MethodPut:    wantWorkspaceMethodNotAllowed,
				http.MethodDelete: wantWorkspaceMethodNotAllowed,
				http.MethodHead:   wantWorkspaceMethodNotAllowed,
			},
		},
		{
			path:      "/api/%73erver",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantServerOK,
				http.MethodPost:   wantServerMethodNotAllowed,
				http.MethodPut:    wantServerMethodNotAllowed,
				http.MethodDelete: wantServerMethodNotAllowed,
				http.MethodHead:   wantServerMethodNotAllowed,
			},
		},
		{
			path:      "/api/%68ealth",
			needsAuth: false,
		},
		{
			path:      "/api/library%2Fprompt",
			needsAuth: false,
		},
		{
			path:      "/api/health",
			needsAuth: false,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantHealthOK,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
		{
			path:      "/api",
			needsAuth: false,
		},
		{
			path:      "/",
			needsAuth: false,
		},
		{
			path:      "/api/unknown",
			needsAuth: false,
		},
		{
			path:      "/api/sessions",
			needsAuth: true,
			onValid: map[string]contractExpectation{
				http.MethodGet:    wantSessionListOK,
				http.MethodPost:   wantNotFound,
				http.MethodPut:    wantNotFound,
				http.MethodDelete: wantNotFound,
				http.MethodHead:   wantNotFound,
			},
		},
	}

	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead}
	tokens := []string{"none", "wrong", "valid"}

	for _, route := range routes {
		for _, method := range methods {
			for _, token := range tokens {
				name := fmt.Sprintf("%s_%s_token=%s", method, route.path, token)
				t.Run(name, func(t *testing.T) {
					handler, lib, resolver := newContractHandler(t, true, nil)
					resp := sendContractRequest(handler, method, route.path, token, "", nil)
					want := wantNotFound
					if route.needsAuth {
						if token != "valid" {
							want = wantUnauthorized
						} else {
							want = route.onValid[method]
						}
					} else if route.onValid != nil {
						want = route.onValid[method]
					}
					assertContractResponse(t, name, resp, lib, resolver, want)
				})
			}
		}
	}

	// /api/%zz: net/url.URL.EscapedPath() discards an invalid RawPath and escapes Path
	// to /api/%25zz, so direct ServeHTTP sees ["api", "%zz"] -> unauthenticated 404;
	// over a real HTTP wire, net/http rejects /api/%zz at ReadRequest with 400 Bad Request.
	for _, method := range methods {
		for _, token := range tokens {
			name := fmt.Sprintf("direct_%s_/api/%%zz_token=%s", method, token)
			t.Run(name, func(t *testing.T) {
				handler, lib, resolver := newContractHandler(t, true, nil)
				req := httptest.NewRequest(method, "/api/placeholder", nil)
				req.URL = &url.URL{Path: "/api/%zz", RawPath: "/api/%zz"}
				switch token {
				case "valid":
					req.Header.Set("Authorization", "Bearer "+testAPIToken)
				case "wrong":
					req.Header.Set("Authorization", "Bearer wrong-token-0123456789abcdef0123")
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				assertContractResponse(t, name, rec, lib, resolver, wantNotFound)
			})
		}
	}

	t.Run("wire_raw_invalid_escape", func(t *testing.T) {
		handler, lib, resolver := newContractHandler(t, true, nil)
		server := httptest.NewServer(handler)
		defer server.Close()
		addr := strings.TrimPrefix(server.URL, "http://")
		for _, method := range methods {
			for _, token := range tokens {
				conn, err := net.Dial("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				authHeader := ""
				if token == "valid" {
					authHeader = "Authorization: Bearer " + testAPIToken + "\r\n"
				} else if token == "wrong" {
					authHeader = "Authorization: Bearer wrong-token-0123456789abcdef0123\r\n"
				}
				_, err = fmt.Fprintf(conn, "%s /api/%%zz HTTP/1.1\r\nHost: %s\r\n%sConnection: close\r\n\r\n", method, addr, authHeader)
				if err != nil {
					conn.Close()
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					conn.Close()
					t.Fatal(err)
				}
				bodyBytes, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				conn.Close()
				if resp.StatusCode != http.StatusBadRequest {
					t.Errorf("%s token=%s: status = %d, want 400", method, token, resp.StatusCode)
				}
				if got := resp.Header.Get("WWW-Authenticate"); got != "" {
					t.Errorf("%s token=%s: WWW-Authenticate = %q, want empty", method, token, got)
				}
				if method != http.MethodHead && string(bodyBytes) != "400 Bad Request" {
					t.Errorf("%s token=%s: body = %q, want %q", method, token, string(bodyBytes), "400 Bad Request")
				}
			}
		}
		if len(lib.listCalls) != 0 || len(lib.readCalls) != 0 || resolver.workspaceCalls != 0 || resolver.sessionListCalls != 0 {
			t.Fatalf("unexpected stub calls on invalid escape")
		}
	})
}

func TestRootRoutesOriginAndOptionsPrecedence(t *testing.T) {
	const allowedOrigin = "https://ui.example.test"
	const blockedOrigin = "https://evil.example.test"
	const allowHeaders = "Authorization, Content-Type, If-Match, If-None-Match"
	const allowMethods = "GET, POST, PUT, DELETE, OPTIONS"

	paths := []string{"/api/health", "/api/library", "/api/catalog/models", "/api/workspaces", "/api/server", "/api/sessions", "/api/unknown", "/"}
	origins := []string{"", allowedOrigin, blockedOrigin}
	tokens := []string{"none", "wrong", "valid"}
	methods := []string{http.MethodOptions, http.MethodGet, http.MethodPost}

	for _, origin := range origins {
		for _, method := range methods {
			for _, path := range paths {
				for _, token := range tokens {
					name := fmt.Sprintf("origin=%q_%s_%s_token=%s", origin, method, path, token)
					t.Run(name, func(t *testing.T) {
						handler, lib, resolver := newContractHandler(t, true, []string{allowedOrigin})
						resp := sendContractRequest(handler, method, path, token, origin, nil)

						var want contractExpectation
						if origin == blockedOrigin {
							want = contractExpectation{
								status:       http.StatusForbidden,
								cacheControl: "no-store",
								contentType:  "application/json; charset=utf-8",
								body:         "{\"error\":\"origin is not allowed\"}\n",
							}
							assertContractResponse(t, name, resp, lib, resolver, want)
							return
						}

						if method == http.MethodOptions {
							want = contractExpectation{status: http.StatusNoContent}
						} else if path == "/api/health" {
							if method == http.MethodGet {
								want = contractExpectation{
									status:       http.StatusOK,
									cacheControl: "no-store",
									contentType:  "application/json; charset=utf-8",
									body:         "{\"ok\":true}\n",
								}
							} else {
								want = contractExpectation{
									status:       http.StatusNotFound,
									cacheControl: "no-store",
									contentType:  "application/json; charset=utf-8",
									body:         "{\"error\":\"not found\"}\n",
								}
							}
						} else if path == "/api/unknown" || path == "/" {
							want = contractExpectation{
								status:       http.StatusNotFound,
								cacheControl: "no-store",
								contentType:  "application/json; charset=utf-8",
								body:         "{\"error\":\"not found\"}\n",
							}
						} else if token != "valid" {
							want = contractExpectation{
								status:          http.StatusUnauthorized,
								wwwAuthenticate: `Bearer realm="jad"`,
								cacheControl:    "no-store",
								contentType:     "application/json; charset=utf-8",
								body:            "{\"error\":\"API token required\"}\n",
							}
						} else {
							switch path {
							case "/api/library":
								if method == http.MethodGet {
									want = contractExpectation{
										status:       http.StatusOK,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"prompts\":[],\"templates\":[],\"skills\":[],\"commands\":[]}\n",
										calls:        contractStubCounts{libList: 1},
									}
								} else {
									want = contractExpectation{
										status:       http.StatusNotFound,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"not found\"}\n",
									}
								}
							case "/api/catalog/models":
								if method == http.MethodGet {
									want = contractExpectation{
										status:       http.StatusOK,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"files\":[]}\n",
										calls:        contractStubCounts{catList: 1},
									}
								} else {
									want = contractExpectation{
										status:       http.StatusMethodNotAllowed,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"method not allowed\"}\n",
									}
								}
							case "/api/workspaces":
								if method == http.MethodGet {
									want = contractExpectation{
										status:       http.StatusOK,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"workspaces\":[{\"id\":\"w1\",\"label\":\"W1\",\"directory\":\"/w1\",\"start\":true}]}\n",
										calls:        contractStubCounts{workspaces: 1},
									}
								} else if method == http.MethodPost {
									want = contractExpectation{
										status:       http.StatusNotImplemented,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"the workspaces of this server cannot be changed while it runs\"}\n",
									}
								} else {
									want = contractExpectation{
										status:       http.StatusMethodNotAllowed,
										allow:        "GET, POST",
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"the workspaces take GET and POST\"}\n",
									}
								}
							case "/api/server":
								if method == http.MethodGet {
									want = contractExpectation{
										status:       http.StatusOK,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"fork_name_max_bytes\":42}\n",
									}
								} else {
									want = contractExpectation{
										status:       http.StatusMethodNotAllowed,
										allow:        http.MethodGet,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"the server info takes GET\"}\n",
									}
								}
							case "/api/sessions":
								if method == http.MethodGet {
									want = contractExpectation{
										status:       http.StatusOK,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         `{"sessions":[]}`,
										calls:        contractStubCounts{sessionList: 1},
									}
								} else {
									want = contractExpectation{
										status:       http.StatusNotFound,
										cacheControl: "no-store",
										contentType:  "application/json; charset=utf-8",
										body:         "{\"error\":\"not found\"}\n",
									}
								}
							}
						}

						if origin == allowedOrigin {
							want.corsOrigin = allowedOrigin
							want.corsVary = "Origin"
							want.corsHeaders = allowHeaders
							want.corsExpose = "ETag"
							want.corsMethods = allowMethods
						}
						assertContractResponse(t, name, resp, lib, resolver, want)
					})
				}
			}
		}
	}
}

func TestRootRoutesAbsentPortsAndTokenPrecedence(t *testing.T) {
	wantUnauthorized := contractExpectation{
		status:          http.StatusUnauthorized,
		wwwAuthenticate: `Bearer realm="jad"`,
		cacheControl:    "no-store",
		contentType:     "application/json; charset=utf-8",
		body:            "{\"error\":\"API token required\"}\n",
	}
	wantNotFound := contractExpectation{
		status:       http.StatusNotFound,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"not found\"}\n",
	}
	wantLibraryUnavailable := contractExpectation{
		status:       http.StatusNotImplemented,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"root library is unavailable\"}\n",
	}
	wantCatalogUnavailable := contractExpectation{
		status:       http.StatusNotImplemented,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"catalog files are unavailable\"}\n",
	}
	wantWorkspacesEmpty := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"workspaces\":[]}\n",
	}
	wantWorkspaceMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		allow:        "GET, POST",
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the workspaces take GET and POST\"}\n",
	}
	wantWorkspaceUnavailable := contractExpectation{
		status:       http.StatusNotImplemented,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the workspaces of this server cannot be changed while it runs\"}\n",
	}
	wantServerOK := contractExpectation{
		status:       http.StatusOK,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"fork_name_max_bytes\":42}\n",
	}
	wantServerMethodNotAllowed := contractExpectation{
		status:       http.StatusMethodNotAllowed,
		allow:        http.MethodGet,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"the server info takes GET\"}\n",
	}
	wantSessionsUnavailable := contractExpectation{
		status:       http.StatusNotImplemented,
		cacheControl: "no-store",
		contentType:  "application/json; charset=utf-8",
		body:         "{\"error\":\"session listing is unavailable\"}\n",
	}

	cases := []struct {
		method  string
		path    string
		onValid contractExpectation
	}{
		// Library without RootLibrary port: token checked before method/501.
		{http.MethodGet, "/api/library", wantLibraryUnavailable},
		{http.MethodPost, "/api/library", wantNotFound},
		{http.MethodPut, "/api/library", wantNotFound},
		{http.MethodDelete, "/api/library", wantNotFound},
		{http.MethodHead, "/api/library", wantNotFound},
		{http.MethodGet, "/api/library/prompt/" + contractAssetID, wantLibraryUnavailable},
		{http.MethodPost, "/api/library/command/cmd-1/expand", wantLibraryUnavailable},
		{http.MethodGet, "/api/library/command/cmd-1/expand", wantLibraryUnavailable},

		// Catalog without CatalogFiles port: token checked before 501/method/depth.
		{http.MethodGet, "/api/catalog", wantCatalogUnavailable},
		{http.MethodPost, "/api/catalog", wantCatalogUnavailable},
		{http.MethodGet, "/api/catalog/models", wantCatalogUnavailable},
		{http.MethodPost, "/api/catalog/models", wantCatalogUnavailable},
		{http.MethodPut, "/api/catalog/models", wantCatalogUnavailable},
		{http.MethodDelete, "/api/catalog/models", wantCatalogUnavailable},
		{http.MethodHead, "/api/catalog/models", wantCatalogUnavailable},

		// Workspaces without WorkspaceLister port: empty list on GET, token checked before method.
		{http.MethodGet, "/api/workspaces", wantWorkspacesEmpty},
		{http.MethodPost, "/api/workspaces", wantWorkspaceUnavailable},
		{http.MethodPut, "/api/workspaces", wantWorkspaceMethodNotAllowed},
		{http.MethodDelete, "/api/workspaces", wantWorkspaceMethodNotAllowed},
		{http.MethodHead, "/api/workspaces", wantWorkspaceMethodNotAllowed},

		// Server: token checked before method.
		{http.MethodGet, "/api/server", wantServerOK},
		{http.MethodPost, "/api/server", wantServerMethodNotAllowed},
		{http.MethodPut, "/api/server", wantServerMethodNotAllowed},
		{http.MethodDelete, "/api/server", wantServerMethodNotAllowed},
		{http.MethodHead, "/api/server", wantServerMethodNotAllowed},

		// Sessions without SessionCatalog port: token checked before 501/depth.
		{http.MethodGet, "/api/sessions", wantSessionsUnavailable},
		{http.MethodPost, "/api/sessions", wantNotFound},
	}

	for _, tc := range cases {
		for _, token := range []string{"none", "wrong", "valid"} {
			name := fmt.Sprintf("absent_%s_%s_token=%s", tc.method, tc.path, token)
			t.Run(name, func(t *testing.T) {
				handler, lib, resolver := newContractHandler(t, false, nil)
				resp := sendContractRequest(handler, tc.method, tc.path, token, "", nil)
				want := wantUnauthorized
				if token == "valid" {
					want = tc.onValid
				}
				assertContractResponse(t, name, resp, lib, resolver, want)
			})
		}
	}

	// Command expansion with a valid JSON body pins token-before-body-and-Read precedence.
	for _, token := range []string{"none", "wrong", "valid"} {
		name := "expand_with_body_token=" + token
		t.Run(name, func(t *testing.T) {
			handler, lib, resolver := newContractHandler(t, true, nil)
			resp := sendContractRequest(handler, http.MethodPost, "/api/library/command/cmd-1/expand", token, "", strings.NewReader(`{"arguments":"arg"}`))
			want := wantUnauthorized
			if token == "valid" {
				want = contractExpectation{
					status:       http.StatusOK,
					cacheControl: "no-store",
					contentType:  "application/json; charset=utf-8",
					body:         "{\"command\":\"cmd\",\"text\":\"body arg\"}\n",
					calls:        contractStubCounts{libRead: 1},
				}
			}
			assertContractResponse(t, name, resp, lib, resolver, want)
			if token == "valid" && (len(lib.readCalls) != 1 || lib.readCalls[0] != (recordedRead{kind: contentlibrary.Command, id: "cmd-1"})) {
				t.Errorf("readCalls = %+v, want command cmd-1", lib.readCalls)
			}
		})
	}
}
