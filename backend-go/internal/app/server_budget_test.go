package app

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// startServerBudgetService serves two sessions, one and two, of the profile dev/coder, with
// server.budget set to budget and the model answering from provider.
func startServerBudgetService(t *testing.T, budget map[string]any, provider *httptest.Server, logs *lockedBuffer) (*httptest.Server, Config) {
	t.Helper()
	fixture := layouttest.Write(t, layouttest.Spec{
		SessionID: "one",
		Server:    map[string]any{"max_body_bytes": 4096, "sse_max_buffered_bytes": 4096, "budget": budget},
		Models:    map[string]map[string]any{"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_OPENAI_KEY", "base_url": provider.URL + "/v1"}},
	})
	fixture.AddSessionOn(t, "two", fixture.CWD, "dev/coder")
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_OPENAI_KEY": "local-provider-key"}})
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	config.HTTP.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() {
		service.Close()
		api.Close()
	})
	return api, config
}

func runBody(t *testing.T, address, input string) string {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"input": input})
	response := postRunBody(t, address, string(payload))
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	return string(body)
}

// serverBudgetCall sends method to /api/server/budget<suffix> with the API token and
// returns the status and the decoded body.
func serverBudgetCall(t *testing.T, apiURL, method, suffix, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(method, apiURL+"/api/server/budget"+suffix, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(response.Body).Decode(&decoded)
	return response.StatusCode, decoded
}

func ledgerTokens(t *testing.T, path string) int64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the ledger %s: %v", path, err)
	}
	var stored struct {
		Session struct {
			Tokens int64 `json:"tokens"`
		} `json:"session"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("ledger %s = %s: %v", path, data, err)
	}
	return stored.Session.Tokens
}

// The server-wide cap counts the runs of every session: once one session spent it, a run of
// another session is refused before it calls the provider; resetting today's count lets it run.
func TestServerBudgetCapsEverySessionTogether(t *testing.T) {
	provider, requests := usageProvider(t)
	api, config := startServerBudgetService(t, map[string]any{"max_daily_tokens": 50}, provider, &lockedBuffer{})
	if want := filepath.Join(config.Roots[0].Layout.GlobalDir, "budget.json"); config.ServerBudgetPath != want {
		t.Fatalf("server budget path = %q, want %q", config.ServerBudgetPath, want)
	}

	if body := runBody(t, api.URL+"/api/sessions/local:one/run", "first"); strings.Contains(body, "event: error") {
		t.Fatalf("first run failed: %s", body)
	}
	if got := ledgerTokens(t, config.ServerBudgetPath); got != 50 {
		t.Fatalf("server ledger tokens = %d, want 50", got)
	}
	body := runBody(t, api.URL+"/api/sessions/local:two/run", "second")
	if !strings.Contains(body, "server.budget.max_daily_tokens limit of 50 tokens") || requests.Load() != 1 {
		t.Fatalf("the other session's run was not refused at the server cap (requests %d): %s", requests.Load(), body)
	}

	status, snapshot := serverBudgetCall(t, api.URL, http.MethodGet, "", "")
	today, _ := snapshot["today"].(map[string]any)
	if status != http.StatusOK || snapshot["enabled"] != true || snapshot["max_daily_tokens"] != float64(50) || today["tokens"] != float64(50) {
		t.Fatalf("GET /api/server/budget = %d %v", status, snapshot)
	}
	status, snapshot = serverBudgetCall(t, api.URL, http.MethodPost, "/reset", `{"scope":"today"}`)
	today, _ = snapshot["today"].(map[string]any)
	total, _ := snapshot["total"].(map[string]any)
	if status != http.StatusOK || today["tokens"] != float64(0) || total["tokens"] != float64(50) {
		t.Fatalf("POST /api/server/budget/reset today = %d %v", status, snapshot)
	}
	if body := runBody(t, api.URL+"/api/sessions/local:two/run", "third"); strings.Contains(body, "event: error") || requests.Load() != 2 {
		t.Fatalf("the run after the reset did not run (requests %d): %s", requests.Load(), body)
	}
	status, snapshot = serverBudgetCall(t, api.URL, http.MethodPost, "/reset", "")
	total, _ = snapshot["total"].(map[string]any)
	if status != http.StatusOK || total["tokens"] != float64(0) {
		t.Fatalf("POST /api/server/budget/reset all = %d %v", status, snapshot)
	}
}

func TestServerBudgetCostCapNeedsPricing(t *testing.T) {
	provider, requests := usageProvider(t)
	logs := &lockedBuffer{}
	api, _ := startServerBudgetService(t, map[string]any{"max_daily_cost_usd": 1}, provider, logs)
	body := runBody(t, api.URL+"/api/sessions/local:one/run", "hi")
	if !strings.Contains(body, "event: error") || !strings.Contains(logs.String(), "server.budget caps a cost in US dollars") || requests.Load() != 0 {
		t.Fatalf("body=%s requests=%d logs=%s", body, requests.Load(), logs.String())
	}
}

func TestServerBudgetRoutesWithoutACap(t *testing.T) {
	provider, _ := usageProvider(t)
	api, config := startServerBudgetService(t, map[string]any{}, provider, &lockedBuffer{})
	if status, snapshot := serverBudgetCall(t, api.URL, http.MethodGet, "", ""); status != http.StatusOK || len(snapshot) != 1 || snapshot["enabled"] != false {
		t.Fatalf("GET /api/server/budget without a cap = %d %v", status, snapshot)
	}
	if status, _ := serverBudgetCall(t, api.URL, http.MethodPost, "/reset", ""); status != http.StatusConflict {
		t.Fatalf("POST /api/server/budget/reset without a cap = %d, want 409", status)
	}
	_ = runBody(t, api.URL+"/api/sessions/local:one/run", "hi")
	if _, err := os.Stat(config.ServerBudgetPath); !os.IsNotExist(err) {
		t.Fatalf("a server ledger was written with no server.budget cap: %v", err)
	}
}

// A sub-agent's tokens count in the session budget and in the server-wide one, each response
// once: the parent's two responses (15 and 31 tokens) and the child's two (15 and 17).
func TestSubagentTokensCountOnceInTheSessionAndServerBudgets(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{
		"description": "Finds facts.",
		"model":       "child.json",
		"__server":    map[string]any{"budget": map[string]any{"max_daily_tokens": 1_000_000}},
		"__session":   map[string]any{"budget": map[string]any{"max_session_tokens": 1_000_000}},
	})
	if body := f.run(t); !strings.Contains(body, "parent saw:") {
		t.Fatalf("the run did not end with the parent's answer:\n%s", body)
	}
	const want = 15 + 15 + 17 + 31
	if got := ledgerTokens(t, filepath.Join(f.sessionDir, "budget.json")); got != want {
		t.Fatalf("session ledger tokens = %d, want %d", got, want)
	}
	if got := ledgerTokens(t, f.config.ServerBudgetPath); got != want {
		t.Fatalf("server ledger tokens = %d, want %d", got, want)
	}
}

// A sub-agent that goes on for many rounds stops between them once the server-wide cap is
// reached, though the session has no budget of its own.
func TestSubagentStopsBetweenRoundsAtTheServerBudget(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{
		"description": "Finds facts.",
		"model":       "child.json",
		"__server":    map[string]any{"budget": map[string]any{"max_daily_tokens": 40}},
	})
	f.provider.childRounds = 5
	body := f.run(t)
	// The parent's call (15) and the child's first round (15) leave 30; the child's second
	// round (45) reaches the cap, so it starts no third.
	if got := len(f.provider.forModel("child-model")); got != 2 {
		t.Fatalf("child requests = %d, want 2: the child must stop at the server cap\n%s", got, body)
	}
	if !strings.Contains(body, "server.budget.max_daily_tokens limit of 40 tokens") {
		t.Fatalf("the run does not report the server cap:\n%s", body)
	}
	// The parent's round after the call was asked before the cap was reached (checks run
	// before a round's tool calls), so its answer (31) is counted too.
	if got := ledgerTokens(t, f.config.ServerBudgetPath); got != 45+31 {
		t.Fatalf("server ledger tokens = %d, want %d", got, 45+31)
	}
}

func TestServerBudgetPathPrefersTheGlobalFolder(t *testing.T) {
	layoutRoot := sessionfs.Root{GlobalJadRoot: "/jad-root", Layout: &sessionfs.Layout{GlobalDir: "/layout-g"}}
	for name, test := range map[string]struct {
		config sessionfs.Config
		want   string
	}{
		"config global dir": {sessionfs.Config{GlobalDir: "/g", Roots: []sessionfs.Root{layoutRoot}, SettingPath: "/s/global.json"}, "/g/budget.json"},
		"layout global dir": {sessionfs.Config{Roots: []sessionfs.Root{layoutRoot}, SettingPath: "/s/global.json"}, "/layout-g/budget.json"},
		"root global .jad":  {sessionfs.Config{Roots: []sessionfs.Root{{GlobalJadRoot: "/jad-root"}}, SettingPath: "/s/global.json"}, "/jad-root/budget.json"},
		"setting folder":    {sessionfs.Config{Roots: []sessionfs.Root{{}}, SettingPath: "/s/global.json"}, "/s/budget.json"},
		"none":              {sessionfs.Config{Roots: []sessionfs.Root{{}}}, ""},
	} {
		if got := ServerBudgetPath(test.config); got != filepath.FromSlash(test.want) {
			t.Errorf("%s: ServerBudgetPath = %q, want %q", name, got, test.want)
		}
	}
}
