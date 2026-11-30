package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/session"
)

type serverBudgetResolver struct {
	fakeResolver
	budget ServerBudget
}

func (r *serverBudgetResolver) ServerBudget() ServerBudget { return r.budget }

func newServerBudgetHandler(t *testing.T, budget ServerBudget) *Handler {
	t.Helper()
	handler, err := NewHandler(Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, MaxPageTurns: 1, ShutdownTimeout: 50 * time.Millisecond, ForkNameMaxBytes: 42}, &serverBudgetResolver{budget: budget})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	return handler
}

func callServerRoute(handler http.Handler, method, path, body string, token bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token {
		request.Header.Set("Authorization", "Bearer "+testAPIToken)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeServerBudget(t *testing.T, recorder *httptest.ResponseRecorder) serverBudgetStatus {
	t.Helper()
	var status serverBudgetStatus
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil {
		t.Fatalf("body %q: %v", recorder.Body, err)
	}
	return status
}

func TestServerBudgetRoutesReportAndResetTheBudget(t *testing.T) {
	budget := &session.Budget{Ledger: session.NewBudgetLedger(filepath.Join(t.TempDir(), "budget.json")), Limits: session.BudgetLimits{MaxDailyTokens: 500, MaxDailyCostUSD: 2, KeepDays: 35}, Server: true}
	now := time.Now()
	if err := budget.Record(120, 0.5, now.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	if err := budget.Record(80, 0.25, now); err != nil {
		t.Fatal(err)
	}
	handler := newServerBudgetHandler(t, budget)

	got := callServerRoute(handler, http.MethodGet, "/api/server/budget", "", true)
	status := decodeServerBudget(t, got)
	if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" || !status.Enabled || status.MaxDailyTokens != 500 || status.MaxDailyCostUSD != 2 || status.TimeZone != "UTC" || status.KeepDays != 35 ||
		status.Day != now.UTC().Format(time.DateOnly) || status.Today == nil || status.Today.Tokens != 80 || status.Total == nil || status.Total.Tokens != 200 || len(status.Days) != 2 {
		t.Fatalf("GET /api/server/budget = %d %s", got.Code, got.Body)
	}
	if got := callServerRoute(handler, http.MethodGet, "/api/server/budget", "", false); got.Code != http.StatusUnauthorized {
		t.Fatalf("GET without the token = %d", got.Code)
	}
	if got := callServerRoute(handler, http.MethodPost, "/api/server/budget", "", true); got.Code != http.StatusMethodNotAllowed || got.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST /api/server/budget = %d allow %q", got.Code, got.Header().Get("Allow"))
	}
	if got := callServerRoute(handler, http.MethodGet, "/api/server/budget/reset", "", true); got.Code != http.StatusMethodNotAllowed || got.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /api/server/budget/reset = %d allow %q", got.Code, got.Header().Get("Allow"))
	}
	for _, body := range []string{`{"scope":"week"}`, `{"scope":""}`, `not json`, `{"scope":1}`} {
		if got := callServerRoute(handler, http.MethodPost, "/api/server/budget/reset", body, true); got.Code != http.StatusBadRequest {
			t.Fatalf("reset %s = %d %s, want 400", body, got.Code, got.Body)
		}
	}

	// A field the route does not know is ignored.
	got = callServerRoute(handler, http.MethodPost, "/api/server/budget/reset", `{"scope":"today","extra":true}`, true)
	status = decodeServerBudget(t, got)
	if got.Code != http.StatusOK || status.Today.Tokens != 0 || status.Total.Tokens != 200 || len(status.Days) != 1 {
		t.Fatalf("reset today = %d %s", got.Code, got.Body)
	}
	got = callServerRoute(handler, http.MethodPost, "/api/server/budget/reset", "", true)
	status = decodeServerBudget(t, got)
	if got.Code != http.StatusOK || status.Total.Tokens != 0 || status.Total.CostUSD != 0 || len(status.Days) != 0 {
		t.Fatalf("reset with no body (all) = %d %s", got.Code, got.Body)
	}

	// The server info route is unchanged, and other paths of the group are 404 behind the token.
	if got := callServerRoute(handler, http.MethodGet, "/api/server", "", true); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"fork_name_max_bytes":42`) {
		t.Fatalf("GET /api/server = %d %s", got.Code, got.Body)
	}
	for _, path := range []string{"/api/server/other", "/api/server/budget/other", "/api/server/budget/reset/x"} {
		if got := callServerRoute(handler, http.MethodGet, path, "", true); got.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, got.Code)
		}
		if got := callServerRoute(handler, http.MethodGet, path, "", false); got.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without the token = %d, want 401", path, got.Code)
		}
	}
	for path, want := range map[string]string{"/api/server/budget": "/api/server/budget", "/api/server/budget/reset": "/api/server/budget/reset", "/api/server/other": "unmatched"} {
		if got := routeTemplate(path); got != want {
			t.Errorf("routeTemplate(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestServerBudgetRoutesWithoutABudget(t *testing.T) {
	plain, err := NewHandler(Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, MaxPageTurns: 1, ShutdownTimeout: 50 * time.Millisecond}, &fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(plain.Close)
	for name, handler := range map[string]*Handler{"no budget": newServerBudgetHandler(t, nil), "no adapter": plain} {
		got := callServerRoute(handler, http.MethodGet, "/api/server/budget", "", true)
		if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != `{"enabled":false}` {
			t.Fatalf("%s: GET /api/server/budget = %d %s", name, got.Code, got.Body)
		}
		if got := callServerRoute(handler, http.MethodPost, "/api/server/budget/reset", `{"scope":"today"}`, true); got.Code != http.StatusConflict {
			t.Fatalf("%s: reset = %d %s, want 409", name, got.Code, got.Body)
		}
	}
}
