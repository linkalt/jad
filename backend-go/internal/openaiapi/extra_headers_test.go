package openaiapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateExtraHeaders(t *testing.T) {
	valid := map[string]string{"HTTP-Referer": "https://example.test", "X-Title": "jad", "User-Agent": "jad/1", "OpenAI-Beta": "x", "X-Empty": ""}
	if err := ValidateExtraHeaders(valid); err != nil {
		t.Fatalf("valid headers refused: %v", err)
	}
	if err := ValidateExtraHeaders(nil); err != nil {
		t.Fatalf("nil headers refused: %v", err)
	}

	tests := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"empty name", map[string]string{"": "v"}, `"" is not an HTTP header name`},
		{"space in name", map[string]string{"a b": "v"}, `"a b" is not an HTTP header name`},
		{"colon in name", map[string]string{"X:Foo": "v"}, `"X:Foo" is not an HTTP header name`},
		{"Authorization", map[string]string{"Authorization": "Bearer x"}, "Authorization is set by the Responses client"},
		{"content-type", map[string]string{"content-type": "text/plain"}, "content-type is set by the Responses client"},
		{"Content-Length", map[string]string{"Content-Length": "1"}, "Content-Length is set by the Responses client"},
		{"HOST", map[string]string{"HOST": "evil"}, "HOST is set by the Responses client"},
		{"Accept", map[string]string{"Accept": "*/*"}, "Accept is set by the Responses client"},
		{"CR value", map[string]string{"X-A": "a\rb"}, "the value of X-A has a line break"},
		{"LF value", map[string]string{"X-A": "a\nb"}, "the value of X-A has a line break"},
		{"CRLF value", map[string]string{"X-A": "a\r\nb"}, "the value of X-A has a line break"},
		{"case duplicate", map[string]string{"X-Foo": "1", "x-foo": "2"}, "x-foo duplicates X-Foo (HTTP header names are case-insensitive)"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateExtraHeaders(test.headers)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
			if !strings.HasPrefix(err.Error(), "extra_headers: ") {
				t.Fatalf("error %q lacks the extra_headers prefix", err)
			}
		})
	}
}

func TestValidateExtraHeadersReportsFirstErrorInSortedOrder(t *testing.T) {
	headers := map[string]string{"b b": "v", "a a": "v", "c c": "v"}
	for range 20 {
		err := ValidateExtraHeaders(headers)
		if err == nil || !strings.Contains(err.Error(), `"a a"`) {
			t.Fatalf("error = %v, want the first name in sorted order", err)
		}
	}
}

// headerRecorder serves SSE completions (or the given leading statuses) and records the
// headers of every request.
type headerRecorder struct {
	mu       sync.Mutex
	requests []http.Header
	failures int
}

func (h *headerRecorder) handler(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.requests = append(h.requests, r.Header.Clone())
	fail := len(h.requests) <= h.failures
	h.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"output\":[]}}\n\n"))
}

func (h *headerRecorder) snapshot() []http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]http.Header(nil), h.requests...)
}

func newHeaderServer(t *testing.T, failures int) (*httptest.Server, *headerRecorder) {
	t.Helper()
	recorder := &headerRecorder{failures: failures}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	t.Cleanup(server.Close)
	return server, recorder
}

func TestExtraHeadersReachTheServer(t *testing.T) {
	server, recorder := newHeaderServer(t, 0)
	headers := map[string]string{"HTTP-Referer": "https://example.test", "X-Title": "jad", "User-Agent": "jad-test/1", "X-Empty": ""}
	client := NewClient(Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1/", ExtraHeaders: headers})
	// A later change to the caller's map must not reach the client.
	headers["X-Title"] = "changed"
	headers["X-Late"] = "late"

	if _, err := stream(client, t.Context()); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	requests := recorder.snapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	got := requests[0]
	if got.Get("HTTP-Referer") != "https://example.test" || got.Get("X-Title") != "jad" {
		t.Fatalf("custom headers = %q / %q", got.Get("HTTP-Referer"), got.Get("X-Title"))
	}
	if got.Get("User-Agent") != "jad-test/1" {
		t.Fatalf("User-Agent = %q, want the override", got.Get("User-Agent"))
	}
	if values, ok := got["X-Empty"]; !ok || len(values) != 1 || values[0] != "" {
		t.Fatalf("X-Empty = %q (present %v), want one empty value", values, ok)
	}
	if got.Get("X-Late") != "" {
		t.Fatalf("X-Late = %q, a later map change leaked into the client", got.Get("X-Late"))
	}
	if got.Get("Authorization") != "Bearer test-api-key" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	if !strings.HasPrefix(got.Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q", got.Get("Content-Type"))
	}
}

func TestExtraHeadersReachEveryRetryAttempt(t *testing.T) {
	server, recorder := newHeaderServer(t, 1)
	client := NewClient(Config{
		APIKey:       "test-api-key",
		BaseURL:      server.URL + "/v1/",
		Retry:        &RetryConfig{MaxRetries: 1, InitialDelay: time.Millisecond, MaxDelay: time.Second},
		ExtraHeaders: map[string]string{"X-Title": "jad"},
	})
	client.sleep = func(context.Context, time.Duration) error { return nil }

	if _, err := stream(client, t.Context()); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	requests := recorder.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2 (one failure, one retry)", len(requests))
	}
	for i, got := range requests {
		if got.Get("X-Title") != "jad" {
			t.Fatalf("attempt %d X-Title = %q, want jad", i+1, got.Get("X-Title"))
		}
		if got.Get("Authorization") != "Bearer test-api-key" {
			t.Fatalf("attempt %d Authorization = %q", i+1, got.Get("Authorization"))
		}
	}
}

func TestInvalidExtraHeadersFailStreamBeforeAnyRequest(t *testing.T) {
	for _, headers := range []map[string]string{
		{"Authorization": "Bearer other"},
		{"X-A": "a\nb"},
		{"bad name": "v"},
	} {
		server, recorder := newHeaderServer(t, 0)
		client := NewClient(Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1/", ExtraHeaders: headers})
		_, err := stream(client, t.Context())
		if err == nil || !strings.HasPrefix(err.Error(), "extra_headers: ") {
			t.Fatalf("headers %v: error = %v, want an extra_headers error", headers, err)
		}
		if n := len(recorder.snapshot()); n != 0 {
			t.Fatalf("headers %v: server got %d requests, want 0", headers, n)
		}
	}
}
