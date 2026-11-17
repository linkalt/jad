package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

func TestCloneStreamMessageAndEmitterPreserveResponseIDs(t *testing.T) {
	original := webui.Message{
		ID:          "turn-1",
		Sender:      "assistant",
		Parts:       []webui.Part{{Type: "text", Text: "hi"}},
		ResponseIDs: []string{"resp-1", "resp-2"},
	}
	cloned := cloneStreamMessage(original)
	if !reflect.DeepEqual(cloned, original) {
		t.Fatalf("cloned = %+v, want %+v", cloned, original)
	}
	cloned.ResponseIDs[0] = "mutated"
	if original.ResponseIDs[0] != "resp-1" {
		t.Fatalf("mutating cloned ResponseIDs affected original: %v", original.ResponseIDs)
	}

	// Coalesced emitter: matching ResponseIDs coalesce; identity-only change flushes and emits full message.
	var published []webui.Message
	emitter := newMessageStreamEmitter(time.Hour, func(msg webui.Message) error {
		published = append(published, msg)
		return nil
	})
	defer emitter.discard()

	run := webui.NewStreamingRun("turn-emit", "now")
	run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`))
	m1, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"a"}`))
	m2, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"b"}`))
	m3, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"c"}`))
	if err := emitter.push(m1); err != nil {
		t.Fatal(err)
	}
	if err := emitter.push(m2); err != nil {
		t.Fatal(err)
	}
	if err := emitter.push(m3); err != nil {
		t.Fatal(err)
	}
	if len(published) != 1 || !reflect.DeepEqual(published[0].ResponseIDs, []string{"resp-1"}) {
		t.Fatalf("before identity change published = %+v", published)
	}
	// Receiver mutating published[0].ResponseIDs must not affect lastEmitted or pending snapshots.
	published[0].ResponseIDs[0] = "receiver-mutated"
	if err := emitter.flush(); err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 || published[1].Text != "abc" || !reflect.DeepEqual(published[1].ResponseIDs, []string{"resp-1"}) {
		t.Fatalf("flushed snapshot after receiver mutation = %+v", published)
	}
	published[1].ResponseIDs[0] = "receiver-mutated-2"
	// With pending nil, a matching-ResponseIDs delta must still coalesce against unmutated lastEmitted.
	m3b, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"!"}`))
	if err := emitter.push(m3b); err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 {
		t.Fatalf("delta after receiver mutation should coalesce rather than flush a false identity change: %+v", published)
	}

	// Anonymous response.created + delta invalidates ResponseIDs -> flushes pending ("abc") and emits invalidated message.
	run.Update(json.RawMessage(`{"type":"response.created","response":{}}`))
	m4, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"d"}`))
	if err := emitter.push(m4); err != nil {
		t.Fatal(err)
	}
	if len(published) != 4 {
		t.Fatalf("expected flush + invalidated emission, got %d messages: %+v", len(published), published)
	}
	if published[2].Text != "abc!" || !reflect.DeepEqual(published[2].ResponseIDs, []string{"resp-1"}) {
		t.Fatalf("flushed snapshot = %+v", published[2])
	}
	if published[3].Text != "abc!d" || published[3].ResponseIDs != nil {
		t.Fatalf("invalidated snapshot = %+v", published[3])
	}
}

func TestLiveStreamLateAttachCacheAndTerminalReplayPreserveResponseIDs(t *testing.T) {
	firstStepCommitted := make(chan struct{})
	secondDeltaSent := make(chan struct{})
	releaseComplete := make(chan struct{})
	defer func() {
		select {
		case <-releaseComplete:
		default:
			close(releaseComplete)
		}
	}()

	step1Completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp-1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"step1 "}]},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]}}`)
	step2Completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp-2","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"step2"}]}]}}`)

	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"step1 "}`)})
		_ = options.OnEvent(responses.Event{Type: "response.output_item.added", Raw: json.RawMessage(`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc-1","type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.completed", Raw: step1Completed})
		if options.OnResponseCommitted != nil {
			options.OnResponseCommitted(step1Completed, transcript.CommitResult{})
		}
		if options.OnToolResult != nil {
			options.OnToolResult(json.RawMessage(`{"type":"function_call_output","call_id":"call-1","output":"ok"}`))
		}
		close(firstStepCommitted)

		_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-2"}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"step2"}`)})
		close(secondDeltaSent)
		<-releaseComplete
		_ = options.OnEvent(responses.Event{Type: "response.completed", Raw: step2Completed})
		if options.OnResponseCommitted != nil {
			options.OnResponseCommitted(step2Completed, transcript.CommitResult{})
		}
		return session.RunResult{TurnID: options.TurnID, Event: step2Completed}, nil
	})

	handler, err := NewHandler(Config{
		ShutdownTimeout:     50 * time.Millisecond,
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 8192,
		RunStateRetention:   time.Minute,
		ToolStreamInterval:  0,
		MaxPageTurns:        50,
	}, &fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()

	run, err := handler.runs.begin("session\x00default", "turn-multi-resp")
	if err != nil {
		t.Fatal(err)
	}
	cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
	run.setContentCache(cache)
	liveQueue := run.subscribe()
	defer run.detach(liveQueue)

	done := make(chan struct{})
	go func() {
		handler.executeRun(run, runner, json.RawMessage(`"hello"`))
		close(done)
	}()

	<-firstStepCommitted
	<-secondDeltaSent

	// Wait until liveQueue receives the ui.message carrying both resp-1 and resp-2.
	for {
		ev, ok := nextRunTestEvent(t, liveQueue, time.Second)
		if !ok {
			t.Fatal("live queue closed before resp-2 update")
		}
		if ev.name == "ui.message" {
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(payload.Message.ResponseIDs, []string{"resp-1", "resp-2"}) {
				break
			}
		}
	}

	// Late active attach while running: snapshot preserves both response IDs and text.
	lateQueue := run.subscribe()
	defer run.detach(lateQueue)
	var lateMsg webui.Message
	for {
		ev, ok := nextRunTestEvent(t, lateQueue, time.Second)
		if !ok {
			t.Fatal("late queue closed before ui.message")
		}
		if ev.name == "ui.message" {
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			lateMsg = payload.Message
			break
		}
	}
	if !reflect.DeepEqual(lateMsg.ResponseIDs, []string{"resp-1", "resp-2"}) || lateMsg.Text == "" {
		t.Fatalf("late active snapshot = %+v", lateMsg)
	}

	close(releaseComplete)
	<-done

	// Verify terminal ui.message and completed frame.
	var terminalMsg, completedMsg webui.Message
	for {
		ev, ok := nextRunTestEvent(t, liveQueue, time.Second)
		if !ok {
			t.Fatal("live queue closed before done")
		}
		switch ev.name {
		case "ui.message":
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Message.Status == "complete" {
				terminalMsg = payload.Message
			}
		case "completed":
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			completedMsg = payload.Message
		case "done":
			wantIDs := []string{"resp-1", "resp-2"}
			if !reflect.DeepEqual(terminalMsg.ResponseIDs, wantIDs) || terminalMsg.Text != "step1 step2" || terminalMsg.Status != "complete" {
				t.Fatalf("terminal ui.message = %+v", terminalMsg)
			}
			if !reflect.DeepEqual(completedMsg.ResponseIDs, wantIDs) || completedMsg.Text != "step1 step2" || completedMsg.Status != "complete" {
				t.Fatalf("completed message = %+v", completedMsg)
			}

			// Terminal attach replay also preserves ResponseIDs.
			termAttach := run.subscribe()
			defer run.detach(termAttach)
			var replayed webui.Message
			for {
				aev, aok := nextRunTestEvent(t, termAttach, time.Second)
				if !aok {
					t.Fatal("terminal attach closed before done")
				}
				if aev.name == "completed" {
					var payload struct {
						Message webui.Message `json:"message"`
					}
					if err := json.Unmarshal(parseEvents(t, string(aev.frame))[0].data, &payload); err != nil {
						t.Fatal(err)
					}
					replayed = payload.Message
				}
				if aev.name == "done" {
					break
				}
			}
			if !reflect.DeepEqual(replayed.ResponseIDs, wantIDs) || replayed.Text != "step1 step2" {
				t.Fatalf("terminal attach completed = %+v", replayed)
			}
			return
		}
	}
}

func TestExecuteRunAnonymousPartialTailInvalidatesResponseIDsOnLiveStream(t *testing.T) {
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"ok "}`)})
		_ = options.OnEvent(responses.Event{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"resp-1","output":[{"type":"message","content":[{"type":"output_text","text":"ok "}]}]}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{}}`)})
		_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"partial"}`)})
		return session.RunResult{}, errors.New("stream failed")
	})

	handler, err := NewHandler(Config{
		ShutdownTimeout:     50 * time.Millisecond,
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
		MaxPageTurns:        50,
	}, &fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()

	run, err := handler.runs.begin("session\x00default", "turn-partial")
	if err != nil {
		t.Fatal(err)
	}
	q := run.subscribe()
	defer run.detach(q)

	handler.executeRun(run, runner, json.RawMessage(`"go"`))

	var lastMsg *webui.Message
	var sawError bool
	for {
		ev, ok := nextRunTestEvent(t, q, time.Second)
		if !ok {
			t.Fatal("queue ended before done")
		}
		switch ev.name {
		case "ui.message":
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parseEvents(t, string(ev.frame))[0].data, &payload); err != nil {
				t.Fatal(err)
			}
			msg := payload.Message
			lastMsg = &msg
		case "error":
			sawError = true
		case "done":
			if !sawError || lastMsg == nil || lastMsg.ResponseIDs != nil {
				t.Fatalf("expected invalidated ResponseIDs after anonymous partial tail; sawError=%v lastMsg=%+v", sawError, lastMsg)
			}
			return
		}
	}
}

func TestConcurrentRegistrySnapshotOwnershipWithResponseIDs(t *testing.T) {
	registry := newRunRegistry(time.Minute, 1<<20, 0)
	run, err := registry.begin("session\x00default", "turn-race")
	if err != nil {
		t.Fatal(err)
	}
	if err := run.publishMessage(webUIMessage{
		ID:          "turn-race",
		Sender:      "assistant",
		Status:      "streaming",
		Parts:       []webui.Part{{Type: "text", Text: "a"}},
		ResponseIDs: []string{"resp-1"},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				msg := webUIMessage{
					ID:          "turn-race",
					Sender:      "assistant",
					Status:      "streaming",
					Parts:       []webui.Part{{Type: "text", Text: "ab"}},
					ResponseIDs: []string{"resp-1", "resp-2"},
				}
				_ = run.publishMessage(msg)
				msg.ResponseIDs[0] = "caller-mutated"

				if cur := run.currentMessage(); cur != nil && len(cur.ResponseIDs) > 0 {
					cur.ResponseIDs[0] = "consumer-mutated"
				}
				pending := run.beginSubscribe()
				pending.finish()
				run.detach(pending.queue)
			}
		}(g)
	}
	wg.Wait()

	run.setCommittedMessage(webUIMessage{
		ID:          "turn-race",
		Sender:      "assistant",
		Status:      "streaming",
		Parts:       []webui.Part{{Type: "text", Text: "final"}},
		ResponseIDs: []string{"resp-1", "resp-2"},
	})
	final := run.currentMessage()
	if final == nil || !reflect.DeepEqual(final.ResponseIDs, []string{"resp-1", "resp-2"}) {
		t.Fatalf("final ResponseIDs = %+v", final)
	}
}
