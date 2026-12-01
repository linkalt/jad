package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/transcript"
)

// streamAttempt is one provider request of brokenStreamer: its events, then its error (nil
// ends the stream; before response.completed that is a stream cut between events).
type streamAttempt struct {
	events []responses.Event
	err    error
}

type brokenStreamer struct {
	attempts []streamAttempt
	requests []string
}

func (s *brokenStreamer) Stream(_ context.Context, request json.RawMessage, handle responses.EventHandler) error {
	index := len(s.requests)
	s.requests = append(s.requests, string(request))
	if index >= len(s.attempts) {
		return errors.New("unexpected provider request")
	}
	for _, event := range s.attempts[index].events {
		if err := handle(event); err != nil {
			if errors.Is(err, errTerminalResponseCommitted) {
				return nil
			}
			return err
		}
	}
	return s.attempts[index].err
}

// partialAnswer is the start of a response that never completes: a delta and a finished
// message item with the text.
func partialAnswer(text string) []responses.Event {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}`
	return []responses.Event{
		{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-broken","status":"in_progress","output":[]}}`)},
		{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","output_index":0,"delta":"` + text + `"}`)},
		{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`)},
	}
}

// retryProbe records what a run with a mid-stream retry told its callbacks.
type retryProbe struct {
	sleeps  []time.Duration
	notices []string
	retries []responses.RetryWait
	resets  int
	turns   []string
	commits int
	results int
}

func (p *retryProbe) options(maxRetries int, retryable func(error) bool) RunOptions {
	return RunOptions{
		MidStreamRetry: &MidStreamRetry{
			MaxRetries: maxRetries,
			Retryable:  retryable,
			Wait: func(attempt int, _ error) (time.Duration, int) {
				return time.Duration(attempt+1) * time.Millisecond, 0
			},
			OnRetry: func(wait responses.RetryWait, _ error) { p.retries = append(p.retries, wait) },
			Sleep: func(ctx context.Context, d time.Duration) error {
				p.sleeps = append(p.sleeps, d)
				return ctx.Err()
			},
		},
		OnStreamReset: func() { p.resets++ },
		OnTurnStarted: func(path string) {
			p.turns = append(p.turns, filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path))
		},
		OnResponseCommitted: func(json.RawMessage, transcript.CommitResult) { p.commits++ },
		OnToolResult:        func(json.RawMessage) { p.results++ },
	}
}

func (p *retryProbe) context(ctx context.Context) context.Context {
	return responses.WithRetryNotifier(ctx, func(wait *responses.RetryWait) {
		if wait == nil {
			p.notices = append(p.notices, "clear")
			return
		}
		p.notices = append(p.notices, "wait "+itoa(wait.Attempt)+"/"+itoa(wait.MaxRetries))
	})
}

// readJournal reads the messages.jsonl newTestStore made beside stagingDir.
func readJournal(t *testing.T, stagingDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(stagingDir), "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMidStreamRetrySendsABrokenResponseAgainAndCommitsItOnce(t *testing.T) {
	for name, cut := range map[string]error{
		"stream ended early": nil,
		"connection cut":     io.ErrUnexpectedEOF,
	} {
		t.Run(name, func(t *testing.T) {
			store, _, stagingDir := newTestStore(t, "")
			streamer := &brokenStreamer{attempts: []streamAttempt{
				{events: partialAnswer("lost words"), err: cut},
				{events: finalAnswerRound("recovered", 10)},
			}}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			probe := &retryProbe{}
			result, err := runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), probe.options(1, openaiapi.IsMidStreamRetryableError))
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if len(streamer.requests) != 2 || streamer.requests[0] != streamer.requests[1] {
				t.Fatalf("requests = %d, want the same request sent twice", len(streamer.requests))
			}
			if probe.resets != 1 || probe.commits != 1 || len(probe.sleeps) != 1 || probe.sleeps[0] != time.Millisecond {
				t.Fatalf("resets %d commits %d sleeps %v", probe.resets, probe.commits, probe.sleeps)
			}
			if len(probe.retries) != 1 || probe.retries[0].Attempt != 1 || probe.retries[0].MaxRetries != 1 || probe.retries[0].Delay != time.Millisecond {
				t.Fatalf("retries = %+v", probe.retries)
			}
			if strings.Join(probe.notices, ",") != "wait 1/1,clear" {
				t.Fatalf("notices = %v, want the wait announced and cleared", probe.notices)
			}
			// The retry stages under a turn id of its own.
			if len(probe.turns) != 2 || probe.turns[0] == probe.turns[1] || !strings.Contains(probe.turns[1], result.TurnID+"-0-stream-retry-1") {
				t.Fatalf("partial turns = %v (run turn %s)", probe.turns, result.TurnID)
			}
			records := readJournal(t, stagingDir)
			if strings.Contains(records, "lost words") || strings.Count(records, `"recovered"`) != 1 || strings.Count(records, `"response.completed"`) != 1 {
				t.Fatalf("messages.jsonl must hold the retried response once and nothing of the broken one:\n%s", records)
			}
			// The broken attempt keeps its staging for diagnostics, as any response that
			// failed does (startup recovery retains a turn with no final record); the
			// committed retry leaves none.
			if entries, _ := os.ReadDir(stagingDir); len(entries) != 1 || entries[0].Name() != result.TurnID+"-0" {
				t.Fatalf("staging = %v, want only the broken attempt's", entries)
			}
		})
	}
}

func TestMidStreamRetryIsOffByDefault(t *testing.T) {
	for name, options := range map[string]func(*retryProbe) RunOptions{
		"no retry":     func(p *retryProbe) RunOptions { o := p.options(0, nil); o.MidStreamRetry = nil; return o },
		"zero retries": func(p *retryProbe) RunOptions { return p.options(0, openaiapi.IsMidStreamRetryableError) },
	} {
		t.Run(name, func(t *testing.T) {
			store, _, stagingDir := newTestStore(t, "")
			streamer := &brokenStreamer{attempts: []streamAttempt{{events: partialAnswer("lost words")}, {events: finalAnswerRound("recovered", 10)}}}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			probe := &retryProbe{}
			_, err = runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), options(probe))
			if err == nil || err.Error() != "Responses stream ended before response.completed" {
				t.Fatalf("Run() error = %v, want the stream's early end", err)
			}
			if len(streamer.requests) != 1 || probe.resets != 0 || len(probe.notices) != 0 || len(probe.sleeps) != 0 {
				t.Fatalf("requests %d resets %d notices %v sleeps %v", len(streamer.requests), probe.resets, probe.notices, probe.sleeps)
			}
			if strings.Contains(readJournal(t, stagingDir), "lost words") {
				t.Fatal("the broken response reached messages.jsonl")
			}
		})
	}
}

func TestMidStreamRetryNeverRetriesWhatARetryCannotFix(t *testing.T) {
	failed := []responses.Event{
		partialAnswer("lost words")[0],
		{Type: "response.failed", Raw: json.RawMessage(`{"type":"response.failed","response":{"id":"resp-broken","status":"failed","error":{"code":"server_error","message":"boom"}}}`)},
	}
	everything := func(error) bool { return true }
	tests := []struct {
		name      string
		events    []responses.Event
		err       error
		retryable func(error) bool
		onEvent   func(responses.Event) error
		overflow  bool
		wantErr   string
	}{
		{name: "idle stream", events: partialAnswer("x"), err: &openaiapi.StreamIdleError{Timeout: time.Second}, retryable: everything, wantErr: "idle"},
		{name: "stop", events: partialAnswer("x"), err: context.Canceled, retryable: everything, wantErr: "context canceled"},
		{name: "deadline", events: partialAnswer("x"), err: context.DeadlineExceeded, retryable: everything, wantErr: "deadline"},
		{name: "response.failed", events: failed, retryable: everything, wantErr: "boom"},
		{name: "context overflow", events: partialAnswer("x"), err: errOverflow, retryable: everything, overflow: true, wantErr: "context_length_exceeded"},
		{name: "handler failure", events: partialAnswer("x"), retryable: everything, onEvent: func(responses.Event) error { return io.ErrUnexpectedEOF }, wantErr: "unexpected EOF"},
		{name: "not retryable for the provider", events: partialAnswer("x"), err: errors.New("400 bad request"), retryable: openaiapi.IsMidStreamRetryableError, wantErr: "400"},
		{name: "before the first event", err: io.ErrUnexpectedEOF, retryable: everything, wantErr: "unexpected EOF"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, _, stagingDir := newTestStore(t, "")
			streamer := &brokenStreamer{attempts: []streamAttempt{{events: test.events, err: test.err}, {events: finalAnswerRound("recovered", 10)}}}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			probe := &retryProbe{}
			options := probe.options(3, test.retryable)
			options.OnEvent = test.onEvent
			if test.overflow {
				var calls []overflowCall
				options.AutomaticCompaction = overflowCompaction(true, 0, &calls)
			}
			_, err = runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), options)
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Run() error = %v, want %q", err, test.wantErr)
			}
			if len(streamer.requests) != 1 || probe.resets != 0 || len(probe.notices) != 0 || len(probe.retries) != 0 {
				t.Fatalf("requests %d resets %d notices %v retries %v: must not retry", len(streamer.requests), probe.resets, probe.notices, probe.retries)
			}
			if records := readJournal(t, stagingDir); strings.Contains(records, "response.completed") {
				t.Fatalf("nothing of the response may be committed:\n%s", records)
			}
		})
	}
}

func TestMidStreamRetryStopsWhenTheRetriesAreUsedUp(t *testing.T) {
	store, _, stagingDir := newTestStore(t, "")
	broken := streamAttempt{events: partialAnswer("lost words")}
	streamer := &brokenStreamer{attempts: []streamAttempt{broken, broken, broken, {events: finalAnswerRound("recovered", 10)}}}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	probe := &retryProbe{}
	_, err = runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), probe.options(2, nil))
	if err == nil || err.Error() != "Responses stream ended before response.completed" {
		t.Fatalf("Run() error = %v", err)
	}
	if len(streamer.requests) != 3 || probe.resets != 2 || probe.commits != 0 {
		t.Fatalf("requests %d resets %d commits %d, want 3, 2, 0", len(streamer.requests), probe.resets, probe.commits)
	}
	if strings.Join(probe.notices, ",") != "wait 1/2,clear,wait 2/2,clear" {
		t.Fatalf("notices = %v", probe.notices)
	}
	if len(probe.sleeps) != 2 || probe.sleeps[0] != time.Millisecond || probe.sleeps[1] != 2*time.Millisecond {
		t.Fatalf("sleeps = %v, want the wait of each attempt", probe.sleeps)
	}
	if strings.Contains(readJournal(t, stagingDir), "lost words") {
		t.Fatal("a broken response reached messages.jsonl")
	}
}

func TestMidStreamRetryStopDuringTheWaitEndsTheRunAndClearsTheWait(t *testing.T) {
	store, _, _ := newTestStore(t, "")
	streamer := &brokenStreamer{attempts: []streamAttempt{{events: partialAnswer("lost words")}, {events: finalAnswerRound("recovered", 10)}}}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	probe := &retryProbe{}
	options := probe.options(1, nil)
	options.MidStreamRetry.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	_, err = runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), options)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want the stop", err)
	}
	if len(streamer.requests) != 1 || probe.resets != 0 || strings.Join(probe.notices, ",") != "wait 1/1,clear" {
		t.Fatalf("requests %d resets %d notices %v", len(streamer.requests), probe.resets, probe.notices)
	}
}

// A run whose second response breaks retries that response only: the first response and
// the call it made are committed and run once, and the retry sends the same request.
func TestMidStreamRetryInALaterRoundKeepsTheEarlierRoundsWork(t *testing.T) {
	store, _, stagingDir := newTestStore(t, "")
	streamer := &brokenStreamer{attempts: []streamAttempt{
		{events: tokenRound(0, 1, "")},
		{events: partialAnswer("lost words")},
		{events: finalAnswerRound("recovered", 10)},
	}}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	probe := &retryProbe{}
	options := probe.options(1, nil)
	options.ToolCatalog = newLookupCatalog(t)
	options.MaxToolRounds = 4
	if _, err := runner.Run(probe.context(context.Background()), json.RawMessage(`"hello"`), options); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(streamer.requests) != 3 || streamer.requests[1] != streamer.requests[2] {
		t.Fatalf("requests = %d, want the second round sent twice unchanged", len(streamer.requests))
	}
	if strings.Count(streamer.requests[2], `"function_call_output"`) != 1 {
		t.Fatalf("the retry must carry the first round's result once: %s", streamer.requests[2])
	}
	if probe.results != 1 || probe.commits != 2 || probe.resets != 1 {
		t.Fatalf("tool results %d commits %d resets %d, want 1, 2, 1", probe.results, probe.commits, probe.resets)
	}
	records := readJournal(t, stagingDir)
	if strings.Contains(records, "lost words") || strings.Count(records, `"call-0-0"`) != 2 || strings.Count(records, `"response.completed"`) != 2 {
		t.Fatalf("messages.jsonl = %s", records)
	}
}
