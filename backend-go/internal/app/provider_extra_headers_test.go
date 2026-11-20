package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/sessionfs"
)

// headerServer records the headers of the requests it gets and answers each with a 500, which
// ends the stream after one request when no retry is configured.
func headerServer(t *testing.T) (*httptest.Server, func() []http.Header) {
	t.Helper()
	var mu sync.Mutex
	var seen []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	return server, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return append([]http.Header(nil), seen...)
	}
}

func streamOnce(t *testing.T, resolver *Resolver, model sessionfs.Model) {
	t.Helper()
	client := resolver.newProviderStreamer(sessionfs.SessionConfig{Model: model}, "test-api-key")
	// The server answers 500, so the stream ends with an error; only the request matters here.
	if err := client.Stream(context.Background(), json.RawMessage(`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`), func(responses.Event) error { return nil }); err != nil {
		t.Logf("stream: %v", err)
	}
}

// A model with api responses sends its extra_headers on the request to its provider; a
// translated model's request to the provider carries only the translator's own headers.
func TestProviderStreamerSendsResponsesExtraHeaders(t *testing.T) {
	resolver := &Resolver{logger: logging.Discard()}
	extra := map[string]string{"HTTP-Referer": "https://jad.example", "X-Title": "jad"}

	server, seen := headerServer(t)
	streamOnce(t, resolver, sessionfs.Model{API: sessionfs.APIResponses, BaseURL: server.URL, ExtraHeaders: extra})
	requests := seen()
	if len(requests) != 1 {
		t.Fatalf("responses: %d requests, want 1", len(requests))
	}
	if got := requests[0].Get("HTTP-Referer"); got != "https://jad.example" {
		t.Errorf("responses: HTTP-Referer = %q", got)
	}
	if got := requests[0].Get("X-Title"); got != "jad" {
		t.Errorf("responses: X-Title = %q", got)
	}
	if got := requests[0].Get("Authorization"); got != "Bearer test-api-key" {
		t.Errorf("responses: Authorization = %q", got)
	}

	server, seen = headerServer(t)
	streamOnce(t, resolver, sessionfs.Model{API: sessionfs.APIChatCompletions, BaseURL: server.URL, ExtraHeaders: extra})
	requests = seen()
	if len(requests) == 0 {
		t.Fatal("chat_completions: no request reached the provider")
	}
	for _, header := range requests {
		if header.Get("HTTP-Referer") != "" || header.Get("X-Title") != "" {
			t.Errorf("chat_completions: the model's extra_headers reached the provider: %v", header)
		}
	}
}

// The runner holds the client, which holds the extra headers, so a changed header needs a new
// runner; the same headers (null or empty, as absent) keep the key.
func TestFingerprintRunnerFollowsExtraHeaders(t *testing.T) {
	f := newContractModelFixture(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)
	const apiKey = "fixture-key"
	model := func(extra string) string {
		return `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY"` + extra + `}`
	}
	absent := fingerprintRunner(f.loadWith(t, model(``)), apiKey)
	for _, extra := range []string{`,"extra_headers":null`, `,"extra_headers":{}`} {
		if got := fingerprintRunner(f.loadWith(t, model(extra)), apiKey); got != absent {
			t.Errorf("%s differs from absent", extra)
		}
	}
	one := fingerprintRunner(f.loadWith(t, model(`,"extra_headers":{"X-A":"1"}`)), apiKey)
	again := fingerprintRunner(f.loadWith(t, model(`,"extra_headers":{"X-A":"1"}`)), apiKey)
	other := fingerprintRunner(f.loadWith(t, model(`,"extra_headers":{"X-A":"2"}`)), apiKey)
	if one == absent || one != again || one == other {
		t.Errorf("absent %q, one %q, again %q, other %q", absent, one, again, other)
	}
}
