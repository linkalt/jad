package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

func TestCloneStreamMessageDeepCopiesUIAndSettings(t *testing.T) {
	original := webui.Message{
		ID:     "turn-1",
		Sender: "assistant",
		Parts:  []webui.Part{{Type: "text", Text: "hi"}},
		UI:     &webui.MessageUI{TurnID: "turn-1", ClientMessageID: "cid-1", Kind: "user"},
		Settings: &webui.MessageSettings{
			Version:   1,
			Scope:     "requested",
			Mode:      "plan",
			Reasoning: &webui.MessageSettingsReasoning{Effort: "high"},
		},
	}
	cloned := cloneStreamMessage(original)
	if !reflect.DeepEqual(cloned, original) {
		t.Fatalf("cloned = %+v, want %+v", cloned, original)
	}
	cloned.UI.TurnID = "mutated-turn"
	cloned.Settings.Mode = "normal"
	cloned.Settings.Reasoning.Effort = "none"
	if original.UI.TurnID != "turn-1" || original.Settings.Mode != "plan" || original.Settings.Reasoning.Effort != "high" {
		t.Fatalf("mutating clone affected original: ui=%+v settings=%+v reasoning=%+v", original.UI, original.Settings, original.Settings.Reasoning)
	}
}

func TestLiveStreamAndAttachSnapshotPreserveAssistantUITurnID(t *testing.T) {
	firstDelta := make(chan struct{})
	releaseCommit := make(chan struct{})
	defer func() {
		select {
		case <-releaseCommit:
		default:
			close(releaseCommit)
		}
	}()

	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp-live-1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ab"}]}]}}`)
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		if err := options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"a"}`)}); err != nil {
			return session.RunResult{}, err
		}
		close(firstDelta)
		<-releaseCommit
		if err := options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"b"}`)}); err != nil {
			return session.RunResult{}, err
		}
		if options.OnResponseCommitted != nil {
			options.OnResponseCommitted(completed, transcript.CommitResult{})
		}
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})

	handler, err := NewHandler(Config{
		ShutdownTimeout:     50 * time.Millisecond,
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
		ToolStreamInterval:  0,
		MaxPageTurns:        50,
	}, &fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()

	run, err := handler.runs.begin("session\x00default", "turn-live-adapter")
	if err != nil {
		t.Fatal(err)
	}
	liveQueue := run.subscribe()
	defer run.detach(liveQueue)

	done := make(chan struct{})
	go func() {
		handler.executeRun(run, runner, json.RawMessage(`"hello"`))
		close(done)
	}()

	<-firstDelta
	// Wait until the first ui.message frame is delivered to liveQueue, then attach a late subscriber
	// via beginSubscribe/pendingSubscribe.finish to exercise the snapshot adapter.
	var liveInitial webui.Message
	for {
		ev, ok := nextRunTestEvent(t, liveQueue, time.Second)
		if !ok {
			t.Fatal("live queue ended before ui.message")
		}
		if ev.name == "ui.message" {
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			liveInitial = payload.Message
			break
		}
	}
	if liveInitial.ID != "turn-live-adapter" || liveInitial.UI == nil || liveInitial.UI.TurnID != "turn-live-adapter" || liveInitial.UI.ClientMessageID != "" || liveInitial.UI.Kind != "" || liveInitial.Settings != nil {
		t.Fatalf("live initial ui.message = %+v", liveInitial)
	}

	// Late subscriber while running gets a snapshot ui.message carrying ui.turnId.
	lateQueue := run.subscribe()
	defer run.detach(lateQueue)
	var lateSnapshot webui.Message
	for {
		ev, ok := nextRunTestEvent(t, lateQueue, time.Second)
		if !ok {
			t.Fatal("late queue ended before ui.message")
		}
		if ev.name == "ui.message" {
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			lateSnapshot = payload.Message
			break
		}
	}
	if lateSnapshot.UI == nil || lateSnapshot.UI.TurnID != "turn-live-adapter" || lateSnapshot.Settings != nil {
		t.Fatalf("late snapshot ui.message = %+v", lateSnapshot)
	}

	close(releaseCommit)
	<-done

	// Terminal ui.message and completed frames also carry ui.turnId.
	var sawDelta, sawTerminalUI, sawCompleted bool
	for {
		ev, ok := nextRunTestEvent(t, liveQueue, time.Second)
		if !ok {
			t.Fatal("stream ended before done")
		}
		switch ev.name {
		case "ui.delta":
			sawDelta = true
		case "ui.message":
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Message.Status == "complete" {
				sawTerminalUI = true
				if payload.Message.UI == nil || payload.Message.UI.TurnID != "turn-live-adapter" || payload.Message.Settings != nil {
					t.Fatalf("terminal ui.message = %+v", payload.Message)
				}
			}
		case "completed":
			sawCompleted = true
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Message.UI == nil || payload.Message.UI.TurnID != "turn-live-adapter" || payload.Message.Settings != nil {
				t.Fatalf("completed.message = %+v", payload.Message)
			}
		case "done":
			if !sawDelta || !sawTerminalUI || !sawCompleted {
				t.Fatalf("missing terminal events: delta=%v terminalUI=%v completed=%v", sawDelta, sawTerminalUI, sawCompleted)
			}
			// Terminal attach replay also preserves ui.turnId.
			terminalAttach := run.subscribe()
			defer run.detach(terminalAttach)
			var attachedCompleted webui.Message
			for {
				aev, aok := nextRunTestEvent(t, terminalAttach, time.Second)
				if !aok {
					t.Fatal("terminal attach ended before done")
				}
				if aev.name == "completed" {
					var payload struct {
						Message webui.Message `json:"message"`
					}
					if err := json.Unmarshal(parseEvents(t, string(aev.frame))[0].data, &payload); err != nil {
						t.Fatal(err)
					}
					attachedCompleted = payload.Message
				}
				if aev.name == "done" {
					break
				}
			}
			if attachedCompleted.UI == nil || attachedCompleted.UI.TurnID != "turn-live-adapter" {
				t.Fatalf("terminal attach completed = %+v", attachedCompleted)
			}
			return
		}
	}
}

func TestHTTPStartRouteEmitsLiveTurnIDWithoutRawLeak(t *testing.T) {
	// Ensure HTTP route test coverage uses real NewStreamingRun(run.turnID) path end-to-end.
	completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp-http","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"ok"}`)})
		return session.RunResult{TurnID: options.TurnID, Event: completed}, nil
	})
	handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "session-1", Runner: runner}}, Config{
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
	})
	defer handler.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/sessions/session-1/run", strings.NewReader(`{"input":"hi","client_message_id":"cid-http"}`))
	req.Header.Set("Authorization", "Bearer "+testAPIToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	events := parseEvents(t, rec.Body.String())
	var runTurnID string
	for _, ev := range events {
		if ev.name == "run" {
			var body struct {
				TurnID string `json:"turn_id"`
			}
			if err := json.Unmarshal(ev.data, &body); err != nil {
				t.Fatal(err)
			}
			runTurnID = body.TurnID
		}
		if ev.name == "completed" {
			var body struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(ev.data, &body); err != nil {
				t.Fatal(err)
			}
			if runTurnID == "" || body.Message.UI == nil || body.Message.UI.TurnID != runTurnID || body.Message.Settings != nil {
				t.Fatalf("completed message = %+v, runTurnID=%q", body.Message, runTurnID)
			}
			return
		}
	}
	t.Fatal("missing completed event")
}
