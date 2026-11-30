package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// WS-01: the admin API is one bearer token (JAD_API_TOKEN) plus a cross-site guard. These tests
// pin that every route except GET /api/health sits behind both, whichever group it belongs to,
// so a route added later without them fails here.

type hardeningRoute struct{ method, path string }

// hardeningRoutes lists one request for every route group of the API: each root group
// (library, catalog, workspaces, server) with the methods it answers or refuses, and every
// session route of Handler.route.
func hardeningRoutes() []hardeningRoute {
	routes := []hardeningRoute{
		{http.MethodGet, "/api/library"},
		{http.MethodGet, "/api/library/skills/greet"},
		{http.MethodPut, "/api/library/skills/greet"},
		{http.MethodGet, "/api/catalog/models"},
		{http.MethodGet, "/api/catalog/models/openai/default"},
		{http.MethodPut, "/api/catalog/models/openai/default"},
		{http.MethodDelete, "/api/catalog/models/openai/default"},
		{http.MethodPost, "/api/catalog/models"},
		{http.MethodGet, "/api/catalog/sessions"},
		{http.MethodGet, "/api/workspaces"},
		{http.MethodPost, "/api/workspaces"},
		{http.MethodPut, "/api/workspaces"},
		{http.MethodDelete, "/api/workspaces"},
		{http.MethodGet, "/api/workspaces/reload"},
		{http.MethodPost, "/api/workspaces/reload"},
		{http.MethodDelete, "/api/workspaces/reload"},
		{http.MethodGet, "/api/workspaces/other"},
		{http.MethodGet, "/api/server"},
		{http.MethodGet, "/api/server/budget"},
		{http.MethodPost, "/api/server/budget/reset"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodPost, "/api/sessions"},
	}
	const session = "/api/sessions/main"
	for _, route := range []hardeningRoute{
		{http.MethodGet, ""},
		{http.MethodGet, "/tools"},
		{http.MethodGet, "/history"},
		{http.MethodGet, "/messages/1"},
		{http.MethodGet, "/messages/1/images/2/3"},
		{http.MethodGet, "/subagents/sa_1"},
		{http.MethodGet, "/images/1"},
		{http.MethodGet, "/mcp-prompts"},
		{http.MethodPost, "/mcp-prompts/get"},
		{http.MethodGet, "/mcp-resources"},
		{http.MethodPost, "/mcp-resources/read"},
		{http.MethodPost, "/mcp-resources/subscribe"},
		{http.MethodPost, "/mcp-resources/unsubscribe"},
		{http.MethodGet, "/mcp-resources/events"},
		{http.MethodGet, "/files"},
		{http.MethodPost, "/model-default"},
		{http.MethodPost, "/compact"},
		{http.MethodPost, "/reset"},
		{http.MethodPost, "/fork"},
		{http.MethodPost, "/front-compact"},
		{http.MethodGet, "/checkpoints"},
		{http.MethodPost, "/checkpoints/1/restore"},
		{http.MethodPost, "/run"},
		{http.MethodGet, "/run/stream"},
		{http.MethodGet, "/run/images/1/2"},
		{http.MethodPost, "/run/stop"},
		{http.MethodPost, "/run/steer"},
		{http.MethodPost, "/run/interaction"},
		{http.MethodPost, "/run/interaction/extend"},
		{http.MethodPost, "/run/wait/release"},
		{http.MethodPut, ""},
		{http.MethodDelete, ""},
	} {
		routes = append(routes, hardeningRoute{route.method, session + route.path})
	}
	return routes
}

func hardeningHandler(t *testing.T) *Handler {
	t.Helper()
	return crossOriginHandler(t)
}

func serveHardening(handler http.Handler, route hardeningRoute, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(route.method, route.path, strings.NewReader("{}"))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestEveryNonHealthRouteRefusesAMissingOrWrongToken(t *testing.T) {
	handler := hardeningHandler(t)
	credentials := map[string]map[string]string{
		"no header":           nil,
		"empty header":        {"Authorization": ""},
		"basic scheme":        {"Authorization": "Basic " + testAPIToken},
		"bare token":          {"Authorization": testAPIToken},
		"lower-case scheme":   {"Authorization": "bearer " + testAPIToken},
		"empty bearer":        {"Authorization": "Bearer "},
		"blank bearer":        {"Authorization": "Bearer  "},
		"no space":            {"Authorization": "Bearer"},
		"wrong token":         {"Authorization": "Bearer " + strings.Repeat("x", len(testAPIToken))},
		"token prefix":        {"Authorization": "Bearer " + testAPIToken[:len(testAPIToken)-1]},
		"token with a suffix": {"Authorization": "Bearer " + testAPIToken + "x"},
		"token with a space":  {"Authorization": "Bearer " + testAPIToken + " "},
		"doubled scheme":      {"Authorization": "Bearer Bearer " + testAPIToken},
		"token in a header":   {"X-API-Token": testAPIToken, "Cookie": "token=" + testAPIToken},
	}
	for _, route := range hardeningRoutes() {
		for name, headers := range credentials {
			recorder := serveHardening(handler, route, headers)
			if recorder.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s): status = %d, want 401", route.method, route.path, name, recorder.Code)
				continue
			}
			if got := recorder.Header().Get("WWW-Authenticate"); got != `Bearer realm="jad"` {
				t.Errorf("%s %s (%s): WWW-Authenticate = %q", route.method, route.path, name, got)
			}
			if got := recorder.Body.String(); got != "{\"error\":\"API token required\"}\n" {
				t.Errorf("%s %s (%s): body = %q", route.method, route.path, name, got)
			}
		}
		// The token in the query string is never a credential.
		recorder := serveHardening(handler, hardeningRoute{route.method, route.path + "?token=" + testAPIToken + "&access_token=" + testAPIToken}, nil)
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with the token in the query: status = %d, want 401", route.method, route.path, recorder.Code)
		}
		// With the right token the request passes the check: it gets whatever the route answers
		// (never the token challenge).
		recorder = serveHardening(handler, route, map[string]string{"Authorization": "Bearer " + testAPIToken})
		if recorder.Code == http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s %s with the right token: status = %d, challenge %q", route.method, route.path, recorder.Code, recorder.Header().Get("WWW-Authenticate"))
		}
	}
}

func TestOnlyGETHealthAnswersWithoutAToken(t *testing.T) {
	handler := hardeningHandler(t)
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer wrong"}} {
		recorder := serveHardening(handler, hardeningRoute{http.MethodGet, "/api/health"}, headers)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != `{"ok":true}` {
			t.Errorf("GET /api/health %v: %d %q", headers, recorder.Code, recorder.Body.String())
		}
	}
	for _, route := range []hardeningRoute{{http.MethodPost, "/api/health"}, {http.MethodGet, "/api/health/x"}, {http.MethodGet, "/api/healthz"}, {http.MethodGet, "/api"}, {http.MethodGet, "/"}} {
		recorder := serveHardening(handler, route, nil)
		if recorder.Code == http.StatusOK || strings.Contains(recorder.Body.String(), "ok") {
			t.Errorf("%s %s answered %d %q without a token", route.method, route.path, recorder.Code, recorder.Body.String())
		}
	}
}

// A non-safe request marked cross-site (or same-site) by the browser is refused with 403 before
// the token check, whatever the route and whether or not it carries the right token; the same
// request without the browser's header reaches the token check.
func TestEveryMutatingRouteRefusesCrossSiteBeforeAuth(t *testing.T) {
	handler := hardeningHandler(t)
	checked := 0
	for _, route := range hardeningRoutes() {
		if route.method == http.MethodGet {
			continue
		}
		checked++
		for _, site := range []string{"cross-site", "same-site"} {
			for _, token := range []string{"", testAPIToken, "wrong"} {
				headers := map[string]string{"Sec-Fetch-Site": site}
				if token != "" {
					headers["Authorization"] = "Bearer " + token
				}
				recorder := serveHardening(handler, route, headers)
				if recorder.Code != http.StatusForbidden || recorder.Body.String() != crossOriginDenied {
					t.Errorf("%s %s site=%s token=%q: %d %q, want 403 %q", route.method, route.path, site, token, recorder.Code, recorder.Body.String(), crossOriginDenied)
				}
				if recorder.Header().Get("Access-Control-Allow-Origin") != "" || recorder.Header().Get("WWW-Authenticate") != "" {
					t.Errorf("%s %s site=%s: a refused request carries CORS or challenge headers: %v", route.method, route.path, site, recorder.Header())
				}
			}
		}
		// The browser's own marker for a request the user made on this site is accepted.
		for _, site := range []string{"same-origin", "none"} {
			if recorder := serveHardening(handler, route, map[string]string{"Sec-Fetch-Site": site}); recorder.Code != http.StatusUnauthorized {
				t.Errorf("%s %s site=%s without a token = %d, want 401 from the token check", route.method, route.path, site, recorder.Code)
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d mutating routes were checked", checked)
	}
}

// A cross-site GET is a safe method: it is not refused by the guard, but it still needs the token
// and an Origin that is not allowed is refused for every method.
func TestCrossSiteReadsNeedTheTokenAndAnUnlistedOriginIsRefused(t *testing.T) {
	handler := hardeningHandler(t)
	for _, route := range hardeningRoutes() {
		if recorder := serveHardening(handler, route, map[string]string{"Origin": "https://evil.example.test"}); recorder.Code != http.StatusForbidden || recorder.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s %s from an unlisted origin: %d %v", route.method, route.path, recorder.Code, recorder.Header())
		}
		if recorder := serveHardening(handler, route, map[string]string{"Origin": "https://evil.example.test", "Authorization": "Bearer " + testAPIToken}); recorder.Code != http.StatusForbidden {
			t.Errorf("%s %s from an unlisted origin with the token: %d", route.method, route.path, recorder.Code)
		}
		if route.method != http.MethodGet {
			continue
		}
		if recorder := serveHardening(handler, route, map[string]string{"Sec-Fetch-Site": "cross-site"}); recorder.Code != http.StatusUnauthorized {
			t.Errorf("GET %s cross-site without a token = %d, want 401", route.path, recorder.Code)
		}
	}
}

// The handler never starts without a usable token: empty, shorter than 32 bytes and a value with
// a line break are refused by both constructors, and a 32-byte token is the shortest accepted.
func TestHandlerConstructorsRefuseAnUnusableAPIToken(t *testing.T) {
	base := Config{MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, SnapshotTurns: 24, MaxPageTurns: 50, MaxInlinePartBytes: 1024, ShutdownTimeout: 50 * time.Millisecond}
	long := strings.Repeat("a", 32)
	for name, token := range map[string]string{
		"empty":            "",
		"short":            long[:31],
		"line feed":        long + "\n",
		"carriage return":  long + "\r",
		"embedded newline": long[:16] + "\n" + long[16:],
	} {
		config := base
		config.APIToken = token
		if _, err := NewHandler(config, &fakeResolver{}); err == nil || !strings.Contains(err.Error(), "API token must be at least 32 bytes") {
			t.Errorf("NewHandler with a %s token: %v", name, err)
		}
		if _, err := NewHandlerWithRootLibrary(config, &fakeResolver{}, &contractRootLibrary{}); err == nil || !strings.Contains(err.Error(), "API token must be at least 32 bytes") {
			t.Errorf("NewHandlerWithRootLibrary with a %s token: %v", name, err)
		}
	}
	config := base
	config.APIToken = long
	handler, err := NewHandler(config, &fakeResolver{})
	if err != nil {
		t.Fatalf("a 32-byte token: %v", err)
	}
	t.Cleanup(handler.Close)
	if recorder := serveHardening(handler, hardeningRoute{http.MethodGet, "/api/workspaces"}, map[string]string{"Authorization": "Bearer " + long}); recorder.Code == http.StatusUnauthorized {
		t.Errorf("a 32-byte token does not authorize: %d", recorder.Code)
	}
}
