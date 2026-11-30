package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/responses"
)

// providerFailure is a provider's HTTP error with the structure openaiapi.StatusError reads
// out of the response body.
type providerFailure struct {
	status                 int
	code, errType, message string
}

func (e *providerFailure) Error() string {
	return fmt.Sprintf("read stream: %d %s %s %s", e.status, e.errType, e.code, e.message)
}
func (e *providerFailure) ProviderStatus() int          { return e.status }
func (e *providerFailure) ProviderErrorCode() string    { return e.code }
func (e *providerFailure) ProviderErrorType() string    { return e.errType }
func (e *providerFailure) ProviderErrorMessage() string { return e.message }

var overflowErrorPatterns = []string{"context_length_exceeded", "context window", "maximum context length", "prompt is too long", "too many tokens"}

func TestIsContextOverflowStatusAllowlist(t *testing.T) {
	for _, status := range []int{401, 402, 403, 404, 408, 409, 429, 500, 502, 503, 529} {
		for _, text := range []string{"context_length_exceeded", "maximum context length is 8192 tokens", "prompt is too long"} {
			err := &providerFailure{status: status, code: "context_length_exceeded", message: text}
			if IsContextOverflow(fmt.Errorf("round: %w", err), overflowErrorPatterns) {
				t.Errorf("HTTP %d %q is an overflow", status, text)
			}
			if plain := fmt.Errorf("%d %s", status, text); IsContextOverflow(&providerFailure{status: status, message: plain.Error()}, overflowErrorPatterns) {
				t.Errorf("HTTP %d plain %q is an overflow", status, text)
			}
		}
	}
	for _, status := range []int{400, 413, 422} {
		if !IsContextOverflow(&providerFailure{status: status, errType: "invalid_request_error", message: "prompt is too long: 250000 tokens > 200000 maximum"}, overflowErrorPatterns) {
			t.Errorf("HTTP %d prompt is too long is not an overflow", status)
		}
	}
}

func TestIsContextOverflowStructuredCodes(t *testing.T) {
	custom := []string{"unrelated wording"}
	tests := []struct {
		name    string
		err     error
		pattern []string
		want    bool
	}{
		{"canonical code, custom patterns", &providerFailure{status: 400, code: "context_length_exceeded"}, custom, true},
		{"canonical code, upper case path", &providerFailure{status: 400, code: "Models/Context_Length_Exceeded"}, custom, true},
		{"canonical type", &providerFailure{status: 400, errType: "model_context_window_exceeded"}, custom, true},
		{"canonical code without patterns", &providerFailure{status: 400, code: "context_length_exceeded"}, nil, false},
		{"canonical code, blank pattern", &providerFailure{status: 400, code: "context_length_exceeded"}, []string{" "}, false},
		{"insufficient_quota names the window", &providerFailure{status: 400, code: "insufficient_quota", message: "context window"}, overflowErrorPatterns, false},
		{"rate_limit_exceeded", &providerFailure{status: 400, code: "rate_limit_exceeded", message: "maximum context length"}, overflowErrorPatterns, false},
		{"billing_hard_limit_reached", &providerFailure{status: 400, code: "billing_hard_limit_reached", message: "context window"}, overflowErrorPatterns, false},
		{"authentication_error type", &providerFailure{status: 400, errType: "authentication_error", message: "context window"}, overflowErrorPatterns, false},
		{"non-overflow code beats the canonical type", &providerFailure{status: 400, code: "rate_limit_exceeded", errType: "context_length_exceeded"}, overflowErrorPatterns, false},
		{"upstream_error on a 400 is read by its message", &providerFailure{status: 400, code: "upstream_error", message: "maximum context length is 8192 tokens"}, overflowErrorPatterns, true},
		{"upstream_error on a 400, another message", &providerFailure{status: 400, code: "upstream_error", message: "bad things"}, overflowErrorPatterns, false},
		{"quota wording", &providerFailure{status: 400, message: "Quota exceeded: maximum context length per minute"}, overflowErrorPatterns, false},
		{"billing wording", &providerFailure{status: 400, message: "billing hard limit reached, context window"}, overflowErrorPatterns, false},
		{"credit balance wording", &providerFailure{status: 400, message: "Your credit balance is too low; prompt is too long"}, overflowErrorPatterns, false},
		{"authentication wording", &providerFailure{status: 400, message: "invalid API key for context window"}, overflowErrorPatterns, false},
		{"plain quota text", errors.New("429 Too Many Requests: Rate limit: too many tokens per minute"), overflowErrorPatterns, false},
		{"plain quota text, no status", errors.New("Quota exceeded: maximum context length per minute"), overflowErrorPatterns, false},
		{"plain overflow text", errors.New("400 Bad Request maximum context length is 8192 tokens"), overflowErrorPatterns, true},
		{"anthropic prompt is too long", &providerFailure{status: 400, errType: "invalid_request_error", message: "prompt is too long: 250000 tokens > 200000 maximum"}, overflowErrorPatterns, true},
		{"nothing but a status", &providerFailure{status: 400}, overflowErrorPatterns, false},
	}
	for _, test := range tests {
		if got := IsContextOverflow(test.err, test.pattern); got != test.want {
			t.Errorf("%s: overflow = %v, want %v", test.name, got, test.want)
		}
	}
}

func TestIsContextOverflowOfAFailedStreamReadsItsCodeAndType(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"canonical code, custom patterns", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"x"}}}`, true},
		{"anthropic model_context_window_exceeded code", `{"type":"error","error":{"type":"model_context_window_exceeded","message":"x"}}`, true},
		{"insufficient_quota names the window", `{"type":"response.failed","response":{"error":{"code":"insufficient_quota","message":"Your context window quota is used up"}}}`, false},
		{"rate_limit_exceeded names the length", `{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","message":"maximum context length"}}}`, false},
		{"billing code", `{"type":"error","code":"billing_hard_limit_reached","message":"context window"}`, false},
		{"authentication type", `{"type":"error","error":{"type":"authentication_error","message":"context window"}}`, false},
		{"quota wording without a code", `{"type":"response.failed","response":{"error":{"code":"failed","message":"Quota exceeded: maximum context length per minute"}}}`, false},
		{"overflow wording without a code", `{"type":"response.failed","response":{"error":{"code":"failed","message":"Your input exceeds the context window"}}}`, true},
	}
	for _, test := range tests {
		eventType := "response.failed"
		if strings.Contains(test.raw, `"type":"error"`) {
			eventType = "error"
		}
		err := terminalFailureError([]byte(test.raw), eventType)
		// Custom patterns that name neither the code nor the message: only the canonical
		// code can make the first two an overflow.
		patterns := []string{"context window", "maximum context length"}
		if strings.HasPrefix(test.name, "canonical") || strings.HasPrefix(test.name, "anthropic") {
			patterns = []string{"unrelated wording"}
		}
		if got := IsContextOverflow(fmt.Errorf("round: %w", err), patterns); got != test.want {
			t.Errorf("%s: overflow = %v, want %v (code %q, type %q)", test.name, got, test.want, err.(*ResponseFailedError).Code, err.(*ResponseFailedError).Type)
		}
	}
}

func TestResponseFailedErrorCarriesTheProvidersCodeAndType(t *testing.T) {
	tests := []struct {
		name, raw, eventType, code, errType string
	}{
		{"response.error", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","type":"invalid_request_error","message":"x"}}}`, "response.failed", "context_length_exceeded", "invalid_request_error"},
		{"top-level error object", `{"type":"error","error":{"type":"rate_limit_error","message":"x"}}`, "error", "", "rate_limit_error"},
		{"top-level error string", `{"type":"error","error":"context_length_exceeded"}`, "error", "", ""},
		{"event fields", `{"type":"error","code":"insufficient_quota","message":"x"}`, "error", "insufficient_quota", ""},
		{"numeric code", `{"type":"error","error":{"code":429,"message":"x"}}`, "error", "", ""},
		{"not JSON", `context window exceeded`, "error", "", ""},
	}
	for _, test := range tests {
		failed, ok := terminalFailureError([]byte(test.raw), test.eventType).(*ResponseFailedError)
		if !ok || failed.Code != test.code || failed.Type != test.errType {
			t.Errorf("%s: failed = %+v, want code %q type %q", test.name, failed, test.code, test.errType)
		}
	}
}

// statusFailure is the error the real client gives for a provider answering status and body.
func statusFailure(t *testing.T, status int, body string) error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	client := openaiapi.NewClient(openaiapi.Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1", Retry: &openaiapi.RetryConfig{}})
	err := client.Stream(context.Background(), json.RawMessage(`{"model":"m","input":"hi"}`), func(openaiapi.Event) error { return nil })
	var provider providerStatusError
	if !errors.As(err, &provider) || provider.ProviderStatus() != status {
		t.Fatalf("Stream() error = %v, want a provider status %d error", err, status)
	}
	return err
}

// A run refused with an error that only looks like an overflow is not compacted; a real
// overflow is, with the client's own errors and whatever patterns are configured.
func TestOverflowRunsCompactOnlyForARealOverflow(t *testing.T) {
	overflowBody := `{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`
	tests := []struct {
		name      string
		status    int
		body      string
		patterns  []string
		compacted bool
	}{
		{"400 context_length_exceeded", 400, overflowBody, nil, true},
		{"413 context_length_exceeded", 413, overflowBody, nil, true},
		{"422 context_length_exceeded", 422, overflowBody, nil, true},
		{"400 anthropic prompt is too long", 400, `{"error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`, nil, true},
		{"429 with the overflow code", 429, overflowBody, nil, false},
		{"401 with the overflow wording", 401, `{"error":{"message":"maximum context length"}}`, nil, false},
		{"402", 402, overflowBody, nil, false},
		{"403", 403, overflowBody, nil, false},
		{"500", 500, overflowBody, nil, false},
		{"503", 503, overflowBody, nil, false},
		{"529", 529, overflowBody, nil, false},
		{"400 insufficient_quota naming the window", 400, `{"error":{"code":"insufficient_quota","type":"insufficient_quota","message":"You exceeded your context window quota."}}`, nil, false},
		{"400 rate limit naming the length", 400, `{"error":{"type":"rate_limit_error","message":"maximum context length per minute"}}`, nil, false},
		{"400 quota wording", 400, `{"error":{"message":"Quota exceeded: maximum context length per minute"}}`, nil, false},
		{"400 top-level billing code", 400, `{"code":"billing_hard_limit_reached","message":"context window"}`, nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, journal, _ := newAutomaticCompactionStore(t, "")
			appendOlderCompactionTurn(t, store, journal)
			streamer := &scriptedStreamer{errs: []error{statusFailure(t, test.status, test.body)}, rounds: [][]responses.Event{nil, finalAnswerRound("recovered", 10)}}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			var calls []overflowCall
			settings := overflowCompaction(true, 1, &calls)
			// The patterns name the wording of every body, so only the status and the guards
			// decide; for the canonical code they name nothing, so only the code can.
			settings.Overflow.Patterns = overflowErrorPatterns
			if strings.HasSuffix(test.name, "context_length_exceeded") && test.compacted {
				settings.Overflow.Patterns = []string{"unrelated wording"}
			}
			_, err = runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{AutomaticCompaction: settings})
			if test.compacted {
				if err != nil || len(streamer.requests) != 2 || len(calls) != 1 || !calls[0].compacted {
					t.Fatalf("Run() error = %v, requests = %d, calls = %+v, want one compaction and a retry", err, len(streamer.requests), calls)
				}
				return
			}
			if err == nil || len(streamer.requests) != 1 || len(calls) != 0 {
				t.Fatalf("Run() error = %v, requests = %d, calls = %+v, want the provider's error and no compaction", err, len(streamer.requests), calls)
			}
		})
	}
}

// A failed stream with a quota code is returned as it is; one with the overflow code is
// compacted for, with patterns that do not name it.
func TestOverflowRunsOfAFailedStream(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		compacted bool
	}{
		{"overflow code", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"Too long."}}}`, true},
		{"quota code naming the window", `{"type":"response.failed","response":{"error":{"code":"insufficient_quota","message":"context window"}}}`, false},
		{"rate limit naming the length", `{"type":"error","code":"rate_limit_exceeded","message":"maximum context length"}`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, journal, _ := newAutomaticCompactionStore(t, "")
			appendOlderCompactionTurn(t, store, journal)
			eventType := "response.failed"
			if strings.Contains(test.raw, `"type":"error"`) {
				eventType = "error"
			}
			streamer := &scriptedStreamer{errs: []error{terminalFailureError([]byte(test.raw), eventType)}, rounds: [][]responses.Event{nil, finalAnswerRound("recovered", 10)}}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			var calls []overflowCall
			settings := overflowCompaction(true, 1, &calls)
			settings.Overflow.Patterns = []string{"context window", "maximum context length"}
			if test.compacted {
				settings.Overflow.Patterns = []string{"unrelated wording"}
			}
			_, err = runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{AutomaticCompaction: settings})
			if test.compacted != (err == nil) || len(calls) != map[bool]int{true: 1, false: 0}[test.compacted] {
				t.Fatalf("Run() error = %v, calls = %+v, compacted want %v", err, calls, test.compacted)
			}
		})
	}
}
