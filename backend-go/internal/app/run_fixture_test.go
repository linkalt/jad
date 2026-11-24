package app

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// runFixture serves one session, local:one, over HTTP against a provider stub that answers
// every request with one assistant message.
type runFixture struct {
	t      *testing.T
	api    *httptest.Server
	config Config
	// failProvider makes the provider answer every request with a 400.
	failProvider atomic.Bool
	// onProviderRequest, when set before a run, is called as each provider request arrives.
	onProviderRequest func()
	// onProviderBody, when set before a run, receives the body of each provider request.
	onProviderBody func(body []byte)
}

// newRunFixture adds session settings and a server logger to the fixture.
func newRunFixture(t *testing.T, settings map[string]any, logger *slog.Logger) *runFixture {
	t.Helper()
	fixture := &runFixture{t: t}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fixture.onProviderRequest != nil {
			fixture.onProviderRequest()
		}
		if fixture.onProviderBody != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			fixture.onProviderBody(body)
		}
		if fixture.failProvider.Load() {
			http.Error(w, `{"error":{"message":"provider said no"}}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}`,
			`{"type":"response.completed","response":{"id":"resp-start","status":"completed","model":"gpt-test","usage":{"input_tokens":5},"output":[]}}`,
			"[DONE]",
		} {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", event); err != nil {
				return
			}
		}
	}))
	t.Cleanup(provider.Close)

	merged := map[string]any{"max_tool_rounds": 1}
	for key, value := range settings {
		merged[key] = value
	}
	config, _ := layoutConfig(t, layouttest.Spec{
		SessionID: "one",
		CWD:       t.TempDir(),
		Settings:  merged,
		Models:    map[string]map[string]any{"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_OPENAI_KEY", "base_url": provider.URL + "/v1"}},
	}, map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_OPENAI_KEY": "local-provider-key"})
	if logger != nil {
		config.HTTP.Logger = logger
	}
	fixture.config = config
	service, err := NewService(config)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	fixture.api = httptest.NewServer(service.Handler)
	t.Cleanup(func() {
		service.Close()
		fixture.api.Close()
	})
	return fixture
}

func (fixture *runFixture) run(input string) {
	fixture.t.Helper()
	fixture.runBody(input)
}

// runBody runs the input and returns the run's SSE stream.
func (fixture *runFixture) runBody(input string) string {
	fixture.t.Helper()
	request, err := http.NewRequest(http.MethodPost, fixture.api.URL+"/api/sessions/local:one/run", strings.NewReader(`{"input":"`+input+`"}`))
	if err != nil {
		fixture.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		fixture.t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		fixture.t.Fatalf("run %q: status=%d err=%v body=%s", input, response.StatusCode, err, body)
	}
	return string(body)
}

func (fixture *runFixture) messagesPath() string {
	fixture.t.Helper()
	location, err := sessionfs.Resolve(fixture.config.Roots, "local:one")
	if err != nil {
		fixture.t.Fatal(err)
	}
	sessionConfig, err := sessionfs.LoadSessionConfig(location, "", "")
	if err != nil {
		fixture.t.Fatal(err)
	}
	return sessionConfig.StoragePaths.Messages
}
