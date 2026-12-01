package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
)

func streamResetEvent(raw string) responses.Event {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal([]byte(raw), &head)
	return responses.Event{Type: head.Type, Raw: json.RawMessage(raw)}
}

func streamResetCompleted(id, text string) json.RawMessage {
	return json.RawMessage(`{"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}]}}`)
}

// A response whose stream broke and is sent again (OnStreamReset) disappears from the live
// message and the cached text, and the retry's text never follows it; what an earlier
// response of the run showed stays.
func TestStreamResetDropsTheBrokenAttemptAndKeepsTheEarlierResponse(t *testing.T) {
	for name, interval := range map[string]time.Duration{"every snapshot sent": 0, "snapshots coalesced": time.Minute} {
		t.Run(name, func(t *testing.T) {
			handler, err := NewHandler(Config{
				ShutdownTimeout:     50 * time.Millisecond,
				APIToken:            testAPIToken,
				MaxBodyBytes:        4096,
				SSEMaxBufferedBytes: 1 << 20,
				RunStateRetention:   time.Minute,
				ToolStreamInterval:  interval,
				MaxPageTurns:        50,
			}, &fakeResolver{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(handler.Close)
			run, err := handler.runs.begin("session\x00default", "turn-1")
			if err != nil {
				t.Fatal(err)
			}
			run.setContentCache(newRunContentCache(1<<20, 4096, 0))
			queue := run.subscribe()
			defer run.detach(queue)
			nextRunTestEvent(t, queue, time.Second) // the run summary

			shown := func() (string, string) {
				message := run.currentMessage()
				if message == nil {
					return "", run.content.Snapshot()
				}
				return message.Text, run.content.Snapshot()
			}
			final := streamResetCompleted("r2b", "world")
			runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				emit := func(raws ...string) {
					for _, raw := range raws {
						if err := options.OnEvent(streamResetEvent(raw)); err != nil {
							t.Fatal(err)
						}
					}
				}
				// The first response streams and is committed.
				options.OnTurnStarted("")
				emit(`{"type":"response.created","response":{"id":"r1","status":"in_progress","output":[]}}`,
					`{"type":"response.output_text.delta","output_index":0,"delta":"Hello "}`)
				options.OnResponseCommitted(streamResetCompleted("r1", "Hello "), transcript.CommitResult{})
				// The second breaks after some text and is sent again.
				options.OnTurnStarted("")
				emit(`{"type":"response.created","response":{"id":"r2","status":"in_progress","output":[]}}`,
					`{"type":"response.output_text.delta","output_index":0,"delta":"lost"}`,
					`{"type":"response.output_text.delta","output_index":0,"delta":" gone"}`)
				if text, cached := shown(); !strings.Contains(text+cached, "lost") {
					t.Errorf("before the reset the broken text is shown: text %q cached %q", text, cached)
				}
				options.OnStreamReset()
				if text, cached := shown(); strings.Contains(text, "lost") || strings.Contains(cached, "lost") || !strings.Contains(text+cached, "Hello") {
					t.Errorf("after the reset: text %q cached %q, want the first response only", text, cached)
				}
				options.OnTurnStarted("")
				emit(`{"type":"response.created","response":{"id":"r2b","status":"in_progress","output":[]}}`,
					`{"type":"response.output_text.delta","output_index":0,"delta":"world"}`)
				// The cache was closed at the first commit; the message carries the text now.
				if text, cached := shown(); strings.Contains(text+cached, "lost") || text != "Hello world" {
					t.Errorf("the retry's text: text %q cached %q", text, cached)
				}
				options.OnResponseCommitted(final, transcript.CommitResult{})
				return session.RunResult{TurnID: options.TurnID, Event: final}, nil
			})
			handler.executeRun(run, runner, json.RawMessage(`"input"`))

			var frames []string
			for {
				event, ok := nextRunTestEvent(t, queue, 200*time.Millisecond)
				if !ok {
					break
				}
				frames = append(frames, event.name+" "+string(event.frame))
			}
			// lost is the last frame that showed the broken attempt.
			lost := -1
			for index, frame := range frames {
				if strings.Contains(frame, "lost") || strings.Contains(frame, "gone") {
					lost = index
				}
			}
			if interval == 0 && lost < 0 {
				t.Fatalf("the broken text was never streamed: %v", frames)
			}
			for _, frame := range frames {
				if interval > 0 && strings.Contains(frame, "gone") {
					// The snapshot with the second delta waited in the coalescing window:
					// the reset drops it unsent.
					t.Fatalf("the coalesced broken text was sent: %s", frame)
				}
			}
			if lost >= 0 {
				// The clients were shown the broken text: the next message event replaces it.
				next := frames[lost+1]
				if strings.Contains(next, "lost") || !(strings.HasPrefix(next, "ui.message ") || strings.HasPrefix(next, "ui.part ")) {
					t.Fatalf("the event after the broken text = %s", next)
				}
				for _, frame := range frames[lost+1:] {
					if strings.Contains(frame, "lost") || strings.Contains(frame, "gone") {
						t.Fatalf("the broken text came back: %s", frame)
					}
				}
			}
			terminal := frames[len(frames)-1]
			for _, frame := range frames {
				if strings.Contains(frame, `"status":"complete"`) {
					terminal = frame
				}
			}
			if strings.Contains(terminal, "lost") || !strings.Contains(terminal, "world") {
				t.Fatalf("terminal message = %s", terminal)
			}
		})
	}
}

// A reset in the run's first response, before anything else was shown, leaves an empty
// message the clients can read (its parts a list, not null) and drops the cached text,
// which a client attaching later is given.
func TestStreamResetInTheFirstResponseSendsAnEmptyPartList(t *testing.T) {
	handler := newRetryTestHandler(t)
	run, err := handler.runs.begin("session\x00default", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	run.setContentCache(newRunContentCache(1<<20, 4096, 0))
	queue := run.subscribe()
	defer run.detach(queue)
	nextRunTestEvent(t, queue, time.Second) // the run summary
	final := streamResetCompleted("r1b", "fine")
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		options.OnTurnStarted("")
		if err := options.OnEvent(streamResetEvent(`{"type":"response.output_text.delta","output_index":0,"delta":"lost"}`)); err != nil {
			t.Fatal(err)
		}
		if cached := run.content.Snapshot(); cached != "lost" {
			t.Errorf("before the reset the cache holds %q", cached)
		}
		options.OnStreamReset()
		if message := run.currentMessage(); message == nil || message.Parts == nil || len(message.Parts) != 0 || message.Text != "" {
			t.Errorf("after the reset the run shows %+v, want an empty part list", message)
		}
		if cached := run.content.Snapshot(); cached != "" || run.content.Length() != 0 {
			t.Errorf("after the reset the cache holds %q", cached)
		}
		return session.RunResult{TurnID: options.TurnID, Event: final}, nil
	})
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	for {
		event, ok := nextRunTestEvent(t, queue, 200*time.Millisecond)
		if !ok {
			t.Fatal("no message event replaced the broken text")
		}
		if event.name == "ui.message" && !strings.Contains(string(event.frame), "lost") {
			if data := waitEvent(t, event.frame); data["message"].(map[string]any)["parts"] == nil {
				t.Fatalf("the reset message has no part list: %s", event.frame)
			}
			return
		}
	}
}

func TestRunContentCacheRewindDropsTheTextAfterTheMark(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		cache := newRunContentCache(1<<10, 4, 0)
		defer cache.Close(true)
		cache.Append("keep ")
		mark := cache.Length()
		cache.Append("drop")
		cache.Rewind(mark)
		cache.Append("new")
		if got := cache.Snapshot(); got != "keep new" || cache.Length() != len("keep new") {
			t.Fatalf("snapshot %q length %d", got, cache.Length())
		}
	})
	t.Run("spilled to the partial file, pending bytes included", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "responses.partial")
		cache := newRunContentCache(2, 3, time.Hour)
		defer cache.Close(true)
		cache.SetPartialPath(path)
		cache.Append("keep ")
		mark := cache.Length()
		cache.Append("dropped text")
		cache.Rewind(mark)
		if got, err := os.ReadFile(path); err != nil || string(got) != "keep " {
			t.Fatalf("partial file = %q, error=%v", got, err)
		}
		cache.Append("new")
		if got := cache.Snapshot(); got != "keep new" {
			t.Fatalf("snapshot = %q", got)
		}
		if got := cache.SnapshotPrefix(cache.Length()); got != "keep new" {
			t.Fatalf("prefix = %q", got)
		}
	})
	t.Run("memory fallback cut by its cap after the mark", func(t *testing.T) {
		cache := newRunContentCache(1<<10, 4, 0)
		defer cache.Close(true)
		cache.mu.Lock()
		cache.fallback = true
		cache.fallbackMax = 8
		cache.mu.Unlock()
		cache.Append("keep ")
		mark := cache.Length()
		cache.Append("dropped")
		if !cache.Truncated() {
			t.Fatal("the cap must cut the text")
		}
		cache.Rewind(mark)
		cache.Append("ok")
		if got := cache.Snapshot(); got != "keep ok" || cache.Truncated() {
			t.Fatalf("snapshot %q truncated %v, want the whole text again", got, cache.Truncated())
		}
	})
	t.Run("memory fallback cut before the mark stays cut", func(t *testing.T) {
		cache := newRunContentCache(1<<10, 4, 0)
		defer cache.Close(true)
		cache.mu.Lock()
		cache.fallback = true
		cache.fallbackMax = 4
		cache.mu.Unlock()
		cache.Append("too long")
		mark := cache.Length()
		cache.Append("more")
		cache.Rewind(mark)
		if !cache.Truncated() || !strings.HasPrefix(cache.Snapshot(), "too ") {
			t.Fatalf("snapshot %q truncated %v", cache.Snapshot(), cache.Truncated())
		}
	})
	t.Run("closed cache and nothing to drop", func(t *testing.T) {
		cache := newRunContentCache(1<<10, 4, 0)
		cache.Append("text")
		cache.Rewind(cache.Length())
		if cache.Snapshot() != "text" {
			t.Fatal("a rewind to the end must change nothing")
		}
		cache.Close(true)
		cache.Rewind(0)
		var nilCache *runContentCache
		nilCache.Rewind(0)
	})
}
