package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	crossOriginAllowed = "https://ui.example.test"
	crossOriginDenied  = `{"error":"cross-origin request is not allowed"}` + "\n"
)

func crossOriginHandler(t *testing.T) *Handler {
	t.Helper()
	handler := testHandler(t, &fakeResolver{}, Config{
		APIToken:            testAPIToken,
		AllowedOrigins:      []string{crossOriginAllowed},
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
	})
	t.Cleanup(handler.Close)
	return handler
}

// crossOriginRequest sends one request; empty origin, fetchSite or token leave that header out.
func crossOriginRequest(handler *Handler, method, target, origin, fetchSite, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if fetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", fetchSite)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestCrossSiteWriteWithoutAnOriginIsRefusedBeforeAuth(t *testing.T) {
	handler := crossOriginHandler(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, site := range []string{"cross-site", "same-site"} {
			for _, token := range []string{"", testAPIToken} {
				rec := crossOriginRequest(handler, method, "/api/workspaces", "", site, token)
				if rec.Code != http.StatusForbidden || rec.Body.String() != crossOriginDenied {
					t.Errorf("%s site=%s token=%q: %d %q, want 403 %q", method, site, token, rec.Code, rec.Body.String(), crossOriginDenied)
				}
				if rec.Header().Get("Access-Control-Allow-Origin") != "" {
					t.Errorf("%s site=%s: a refused request carries CORS headers: %v", method, site, rec.Header())
				}
			}
		}
		// The same requests without the browser header reach the routes: this is what the
		// refusal above changes.
		if rec := crossOriginRequest(handler, method, "/api/workspaces", "", "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a fetch-site header and token = %d, want 401", method, rec.Code)
		}
		// With a token the route answers: POST is a registration the stub resolver cannot do
		// (501); the other methods are 405.
		want := http.StatusMethodNotAllowed
		if method == http.MethodPost {
			want = http.StatusNotImplemented
		}
		if rec := crossOriginRequest(handler, method, "/api/workspaces", "", "", testAPIToken); rec.Code != want {
			t.Errorf("%s without a fetch-site header, valid token = %d, want %d from the route", method, rec.Code, want)
		}
	}
}

func TestSameOriginAndDirectWritesPassTheCrossOriginCheck(t *testing.T) {
	handler := crossOriginHandler(t)
	for _, site := range []string{"", "same-origin", "none"} {
		if rec := crossOriginRequest(handler, http.MethodPost, "/api/workspaces", "", site, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("site=%q without a token = %d, want 401 (reached auth)", site, rec.Code)
		}
		if rec := crossOriginRequest(handler, http.MethodPost, "/api/workspaces", "", site, testAPIToken); rec.Code != http.StatusNotImplemented {
			t.Errorf("site=%q with a token = %d, want 501 (reached the route)", site, rec.Code)
		}
	}
}

func TestSplitOriginFrontendOnTheAllowlistIsNotRefused(t *testing.T) {
	handler := crossOriginHandler(t)
	for _, site := range []string{"cross-site", "same-site", ""} {
		rec := crossOriginRequest(handler, http.MethodPost, "/api/workspaces", crossOriginAllowed, site, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("site=%q allowlisted origin without a token = %d %q, want 401 (reached auth)", site, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != crossOriginAllowed {
			t.Errorf("site=%q: CORS origin = %q", site, rec.Header().Get("Access-Control-Allow-Origin"))
		}
		rec = crossOriginRequest(handler, http.MethodDelete, "/api/workspaces", crossOriginAllowed, site, testAPIToken)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("site=%q allowlisted origin with a token = %d, want 405 (reached the route)", site, rec.Code)
		}
	}
}

func TestOriginCheckStillComesFirstForAnOriginOffTheAllowlist(t *testing.T) {
	handler := crossOriginHandler(t)
	rec := crossOriginRequest(handler, http.MethodPost, "/api/workspaces", "https://evil.example.test", "cross-site", testAPIToken)
	if rec.Code != http.StatusForbidden || rec.Body.String() != "{\"error\":\"origin is not allowed\"}\n" {
		t.Errorf("off-allowlist origin = %d %q, want the origin refusal", rec.Code, rec.Body.String())
	}
}

func TestSafeMethodsAndPreflightIgnoreTheFetchSite(t *testing.T) {
	handler := crossOriginHandler(t)
	if rec := crossOriginRequest(handler, http.MethodGet, "/api/health", "", "cross-site", ""); rec.Code != http.StatusOK || rec.Body.String() != "{\"ok\":true}\n" {
		t.Errorf("cross-site health = %d %q", rec.Code, rec.Body.String())
	}
	rec := crossOriginRequest(handler, http.MethodOptions, "/api/sessions/s1/run", crossOriginAllowed, "cross-site", "")
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != crossOriginAllowed {
		t.Errorf("cross-site preflight = %d headers=%v", rec.Code, rec.Header())
	}
	if rec := crossOriginRequest(handler, http.MethodOptions, "/api/workspaces", "", "cross-site", ""); rec.Code != http.StatusNoContent {
		t.Errorf("cross-site preflight without an origin = %d, want 204", rec.Code)
	}
}

func TestNewHandlerRefusesAnAllowedOriginTheCrossOriginCheckCannotTrust(t *testing.T) {
	config := func(origin string) Config {
		return Config{
			APIToken:            testAPIToken,
			AllowedOrigins:      []string{origin},
			MaxBodyBytes:        4096,
			SSEMaxBufferedBytes: 4096,
			RunStateRetention:   time.Minute,
			SnapshotTurns:       24,
			MaxPageTurns:        50,
			MaxInlinePartBytes:  16 * 1024,
			ShutdownTimeout:     50 * time.Millisecond,
		}
	}
	// Control: the same configuration with a valid origin builds, so the refusals below come
	// from the origin and from nothing else.
	valid, err := NewHandler(config(crossOriginAllowed), &fakeResolver{})
	if err != nil {
		t.Fatalf("a valid origin was refused: %v", err)
	}
	valid.Close()
	for _, origin := range []string{"ui.example.test", "https://ui.example.test/app", "https://", "*"} {
		handler, err := NewHandler(config(origin), &fakeResolver{})
		if err == nil {
			handler.Close()
			t.Errorf("origin %q was accepted", origin)
			continue
		}
		if !strings.Contains(err.Error(), "allowed origins") {
			t.Errorf("origin %q: error %q does not name the allowed origins", origin, err)
		}
	}
}
