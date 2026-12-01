package openaiapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"syscall"
	"testing"
	"time"
)

func TestIsMidStreamRetryableErrorRetriesABrokenStream(t *testing.T) {
	for name, err := range map[string]error{
		"cut stream":           io.ErrUnexpectedEOF,
		"end of stream":        fmt.Errorf("read OpenAI Responses stream: %w", io.EOF),
		"connection reset":     &url.Error{Op: "Post", URL: "https://p", Err: syscall.ECONNRESET},
		"network timeout":      &netTimeout{},
		"retryable status 503": &StatusError{Status: 503, err: apiError(503, nil)},
		"rate limit 429":       apiError(429, nil),
		"x-should-retry true":  apiError(400, map[string]string{"x-should-retry": "true"}),
	} {
		if !IsMidStreamRetryableError(err) {
			t.Errorf("%s: %v must be retried mid-stream", name, err)
		}
	}
}

func TestIsMidStreamRetryableErrorRefusesWhatARetryCannotFix(t *testing.T) {
	for name, err := range map[string]error{
		"nil":               nil,
		"stop":              context.Canceled,
		"wrapped stop":      fmt.Errorf("read OpenAI Responses stream: %w", context.Canceled),
		"deadline":          context.DeadlineExceeded,
		"idle stream":       &StreamIdleError{Timeout: time.Second},
		"wrapped idle":      fmt.Errorf("stream: %w", &StreamIdleError{Timeout: time.Second}),
		"image refused":     &StatusError{Status: 400, err: apiError(400, nil), imageInputUnsupported: true},
		"bad request":       apiError(400, nil),
		"unauthorized":      apiError(401, nil),
		"x-should-retry no": apiError(503, map[string]string{"x-should-retry": "false"}),
		"permanent":         fmt.Errorf("transport: %w", permanentFailure{}),
		"unparsable URL":    &url.Error{Op: "parse", URL: "::", Err: errors.New("missing protocol scheme")},
		"handler bug":       errors.New("a bug in this process"),
	} {
		if IsMidStreamRetryableError(err) {
			t.Errorf("%s: %v must not be retried mid-stream", name, err)
		}
	}
}

// The wait uses the opening request's backoff and cap, and a Retry-After the provider sent.
func TestMidStreamRetryWaitUsesTheRetryBackoff(t *testing.T) {
	config := RetryConfig{MaxRetries: 2, InitialDelay: 100 * time.Millisecond, MaxDelay: time.Second}
	for attempt, ceiling := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second} {
		delay, status := MidStreamRetryWait(config, attempt, io.ErrUnexpectedEOF)
		// Jitter subtracts up to a quarter.
		if status != 0 || delay > ceiling || delay < ceiling*3/4 {
			t.Errorf("attempt %d: delay %v status %d, want within [%v, %v] and status 0", attempt, delay, status, ceiling*3/4, ceiling)
		}
	}
	delay, status := MidStreamRetryWait(config, 0, apiError(503, map[string]string{"Retry-After-Ms": "250"}))
	if delay != 250*time.Millisecond || status != 503 {
		t.Errorf("Retry-After: delay %v status %d, want 250ms 503", delay, status)
	}
	delay, _ = MidStreamRetryWait(config, 0, apiError(503, map[string]string{"Retry-After": "60"}))
	if delay != time.Second {
		t.Errorf("a Retry-After above max_delay_ms is capped, got %v", delay)
	}
}

// The client itself still never retries once events arrived; what its cut stream returns
// is what the session runner's mid-stream retry reads.
func TestStreamCutAfterEventsIsNotRetriedByTheClientButIsMidStreamRetryable(t *testing.T) {
	server, requests := providerServer(t, providerReply{partial: true})
	client, waits := retryClient(server, &RetryConfig{MaxRetries: 5, InitialDelay: time.Millisecond, MaxDelay: time.Second})
	events, err := stream(client, context.Background())
	if err == nil || len(events) == 0 {
		t.Fatalf("events %v, err %v: want the delivered event and an error", events, err)
	}
	if requests.Load() != 1 || len(*waits) != 0 {
		t.Fatalf("requests = %d, waits = %v; the client never retries a started stream", requests.Load(), *waits)
	}
	if !IsMidStreamRetryableError(err) {
		t.Fatalf("the cut stream's error %v (%T) must be mid-stream retryable", err, errors.Unwrap(err))
	}
}
