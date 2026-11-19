package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools"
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
		// The runner publishes each result to both callbacks; the handler listens with meta.
		if options.OnToolResultWithMeta != nil {
			options.OnToolResultWithMeta(json.RawMessage(`{"type":"function_call_output","call_id":"call-1","output":"ok"}`), nil)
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

func decodeUIMessageSSE(t *testing.T, frame []byte) (webui.Message, map[string]any) {
	t.Helper()
	parsed := parseEvents(t, string(frame))
	if len(parsed) != 1 {
		t.Fatalf("expected 1 SSE block, got %d in %q", len(parsed), string(frame))
	}
	var typed struct {
		Message webui.Message `json:"message"`
	}
	if err := json.Unmarshal(parsed[0].data, &typed); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Message map[string]any `json:"message"`
	}
	if err := json.Unmarshal(parsed[0].data, &raw); err != nil {
		t.Fatal(err)
	}
	return typed.Message, raw.Message
}

func TestCacheReconstructionOmitsUnattributedResponseIDs(t *testing.T) {
	t.Run("beginSubscribe_and_currentMessage_frontier_with_held_authoritative_update", func(t *testing.T) {
		step1Published := make(chan struct{})
		releaseStep2 := make(chan struct{})
		step2Published := make(chan struct{})
		releaseComplete := make(chan struct{})
		defer func() {
			for _, ch := range []chan struct{}{releaseStep2, releaseComplete} {
				select {
				case <-ch:
				default:
					close(ch)
				}
			}
		}()

		step2Completed := json.RawMessage(`{"type":"response.completed","response":{"id":"resp-2","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"authoritative"}]}]}}`)
		runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`)})
			_ = options.OnEvent(responses.Event{Type: "response.output_item.added", Raw: json.RawMessage(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc-1","type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}}`)})
			close(step1Published)
			<-releaseStep2
			_ = options.OnEvent(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"resp-2"}}`)})
			_ = options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: json.RawMessage(`{"type":"response.output_text.delta","delta":"authoritative"}`)})
			close(step2Published)
			<-releaseComplete
			_ = options.OnEvent(responses.Event{Type: "response.completed", Raw: step2Completed})
			return session.RunResult{TurnID: options.TurnID, Event: step2Completed}, nil
		})

		handler, err := NewHandler(Config{
			ShutdownTimeout:     50 * time.Millisecond,
			APIToken:            testAPIToken,
			MaxBodyBytes:        4096,
			SSEMaxBufferedBytes: 1 << 20,
			RunStateRetention:   time.Minute,
			ToolStreamInterval:  0,
			MaxPageTurns:        50,
		}, &fakeResolver{})
		if err != nil {
			t.Fatal(err)
		}
		defer handler.Close()

		run, err := handler.runs.begin("session\x00default", "turn-cache-frontier")
		if err != nil {
			t.Fatal(err)
		}
		cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
		cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
		run.setContentCache(cache)
		defer run.disposeContent()

		liveQueue := run.subscribe()
		defer run.detach(liveQueue)

		done := make(chan struct{})
		go func() {
			handler.executeRun(run, runner, json.RawMessage(`"hello"`))
			close(done)
		}()

		<-step1Published
		// Wait until liveQueue receives the step-1 tool-call message with ResponseIDs=["resp-1"] and empty Text.
		for {
			ev, ok := nextRunTestEvent(t, liveQueue, time.Second)
			if !ok {
				t.Fatal("live queue closed before step-1 ui.message")
			}
			if ev.name == "ui.message" {
				msg, _ := decodeUIMessageSSE(t, ev.frame)
				if msg.Text == "" && reflect.DeepEqual(msg.ResponseIDs, []string{"resp-1"}) {
					break
				}
			}
		}

		// Positive control with empty cache: currentMessage and beginSubscribe keep ["resp-1"].
		if cur := run.currentMessage(); cur == nil || !reflect.DeepEqual(cur.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("empty-cache currentMessage = %+v, want ResponseIDs [resp-1]", cur)
		}
		emptyAttach := run.subscribe()
		emptyEvents := drainQueue(emptyAttach)
		run.detach(emptyAttach)
		if len(emptyEvents) < 2 || emptyEvents[1].name != "ui.message" {
			t.Fatalf("empty-cache subscribe events = %s", pendingEventNames(emptyEvents))
		}
		emptyMsg, emptyRaw := decodeUIMessageSSE(t, emptyEvents[1].frame)
		if !reflect.DeepEqual(emptyMsg.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("empty-cache attach ResponseIDs = %v, raw=%v", emptyMsg.ResponseIDs, emptyRaw)
		}

		// Stage the exact OnEvent frontier: cache receives nonempty delta before normalizedRun publishes.
		run.cacheContent("cached frontier ")

		// snapshotMessageLocked / currentMessage must inject text and omit ResponseIDs.
		cur := run.currentMessage()
		if cur == nil || cur.Text != "cached frontier " || len(cur.Parts) != 2 || cur.Parts[0].Type != "tool_call" || cur.Parts[1].Text != "cached frontier " {
			t.Fatalf("currentMessage after cacheContent = %+v", cur)
		}
		if cur.ResponseIDs != nil {
			t.Fatalf("currentMessage retained ResponseIDs across unattributed cache injection: %v", cur.ResponseIDs)
		}

		// beginSubscribe captures Point P while latestMessage has Text=="" and ResponseIDs=["resp-1"].
		pending := run.beginSubscribe()
		defer run.detach(pending.queue)

		// While pending is held, append extra cache text (must stay out of Point-P prefix)
		// and advance the runner to publish the authoritative resp-2 message into held.
		run.cacheContent("post-P ")
		close(releaseStep2)
		<-step2Published

		pending.finish()
		events := drainQueue(pending.queue)
		if len(events) < 3 || events[0].name != "run" || events[1].name != "ui.message" || events[2].name != "ui.message" {
			t.Fatalf("pending subscribe events = %s", pendingEventNames(events))
		}

		snapMsg, snapRaw := decodeUIMessageSSE(t, events[1].frame)
		if snapMsg.Text != "cached frontier " || len(snapMsg.Parts) != 2 || snapMsg.Parts[0].Type != "tool_call" || snapMsg.Parts[1].Text != "cached frontier " {
			t.Fatalf("Point-P snapshot = %+v", snapMsg)
		}
		if _, hasKey := snapRaw["responseIds"]; hasKey || snapMsg.ResponseIDs != nil {
			t.Fatalf("Point-P cache-reconstructed snapshot leaked responseIds: raw=%v typed=%v", snapRaw["responseIds"], snapMsg.ResponseIDs)
		}

		authMsg, authRaw := decodeUIMessageSSE(t, events[2].frame)
		if authMsg.Text != "authoritative" || !reflect.DeepEqual(authMsg.ResponseIDs, []string{"resp-1", "resp-2"}) {
			t.Fatalf("held authoritative ui.message = %+v, raw=%v", authMsg, authRaw)
		}
		if curAfter := run.currentMessage(); curAfter == nil || !reflect.DeepEqual(curAfter.ResponseIDs, []string{"resp-1", "resp-2"}) {
			t.Fatalf("currentMessage after authoritative update = %+v", curAfter)
		}

		close(releaseComplete)
		<-done

		termAttach := run.subscribe()
		defer run.detach(termAttach)
		var completedMsg webui.Message
		for {
			ev, ok := nextRunTestEvent(t, termAttach, time.Second)
			if !ok {
				t.Fatal("terminal attach closed before done")
			}
			if ev.name == "completed" {
				completedMsg, _ = decodeUIMessageSSE(t, ev.frame)
			}
			if ev.name == "done" {
				break
			}
		}
		if completedMsg.Text != "authoritative" || !reflect.DeepEqual(completedMsg.ResponseIDs, []string{"resp-1", "resp-2"}) {
			t.Fatalf("terminal completed message = %+v", completedMsg)
		}
	})

	t.Run("beginSubscribe_finish_omits_responseIds_at_point_p_without_touching_currentMessage", func(t *testing.T) {
		run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00default", "turn-sub-direct")
		if err != nil {
			t.Fatal(err)
		}
		cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
		cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
		run.setContentCache(cache)
		defer run.disposeContent()

		if err := run.publishMessage(webUIMessage{
			ID:          "turn-sub-direct",
			Sender:      "assistant",
			Status:      "streaming",
			Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
			ResponseIDs: []string{"resp-1"},
		}); err != nil {
			t.Fatal(err)
		}
		run.cacheContent("point-P text")

		pending := run.beginSubscribe()
		defer run.detach(pending.queue)
		run.cacheContent(" after-P text")
		pending.finish()

		events := drainQueue(pending.queue)
		if len(events) < 2 || events[1].name != "ui.message" {
			t.Fatalf("events = %s", pendingEventNames(events))
		}
		snapMsg, snapRaw := decodeUIMessageSSE(t, events[1].frame)
		if snapMsg.Text != "point-P text" || len(snapMsg.Parts) != 2 || snapMsg.Parts[1].Text != "point-P text" {
			t.Fatalf("Point-P snapshot = %+v", snapMsg)
		}
		if _, hasKey := snapRaw["responseIds"]; hasKey || snapMsg.ResponseIDs != nil {
			t.Fatalf("beginSubscribe/finish snapshot leaked responseIds: raw=%v typed=%v", snapRaw["responseIds"], snapMsg.ResponseIDs)
		}
	})

	t.Run("interaction_republication_omits_on_nonempty_cache_and_restores_on_authoritative", func(t *testing.T) {
		run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00default", "turn-interaction")
		if err != nil {
			t.Fatal(err)
		}
		cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
		cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
		run.setContentCache(cache)
		defer run.disposeContent()

		normalized := webui.NewStreamingRun("turn-interaction", "now")
		normalized.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`))
		m1, _ := normalized.Update(json.RawMessage(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc-1","type":"function_call","call_id":"call-1","name":"request_draft","arguments":"{}"}}`))
		if err := run.publishMessage(m1); err != nil {
			t.Fatal(err)
		}

		q := run.subscribe()
		defer run.detach(q)
		// Drain initial run + ui.message.
		_ = drainQueue(q)

		// Positive control: empty cache preserves ["resp-1"] across setPendingInteraction.
		run.setPendingInteraction(&tools.PendingInteraction{ID: "q1", Seq: 1, Tool: "request_draft", ToolCallID: "call-1"}, nil)
		evs := drainQueue(q)
		if len(evs) != 2 || evs[0].name != "interaction" || evs[1].name != "ui.message" {
			t.Fatalf("empty-cache interaction events = %s", pendingEventNames(evs))
		}
		msg1, _ := decodeUIMessageSSE(t, evs[1].frame)
		if msg1.Pending == nil || msg1.Pending.ID != "q1" || !reflect.DeepEqual(msg1.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("empty-cache interaction ui.message = %+v", msg1)
		}

		// Frontier: cache receives unattributed text before normalized update, then interaction re-publishes.
		run.cacheContent("cached interaction draft")
		run.setPendingInteraction(&tools.PendingInteraction{ID: "q2", Seq: 2, Tool: "request_draft", ToolCallID: "call-1"}, nil)
		evs = drainQueue(q)
		if len(evs) != 2 || evs[0].name != "interaction" || evs[1].name != "ui.message" {
			t.Fatalf("cached interaction events = %s", pendingEventNames(evs))
		}
		msg2, raw2 := decodeUIMessageSSE(t, evs[1].frame)
		if msg2.Text != "cached interaction draft" || msg2.Pending == nil || msg2.Pending.ID != "q2" || len(msg2.Parts) != 2 || msg2.Parts[0].Type != "tool_call" || msg2.Parts[1].Text != "cached interaction draft" {
			t.Fatalf("cached interaction ui.message = %+v", msg2)
		}
		if _, hasKey := raw2["responseIds"]; hasKey || msg2.ResponseIDs != nil {
			t.Fatalf("cached interaction ui.message leaked responseIds: raw=%v typed=%v", raw2["responseIds"], msg2.ResponseIDs)
		}
		if cur := run.currentMessage(); cur == nil || cur.ResponseIDs != nil {
			t.Fatalf("currentMessage after cached interaction = %+v", cur)
		}

		// Authoritative normalized update restores full ui.message with ResponseIDs.
		m2, _ := normalized.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"cached interaction draft"}`))
		if err := run.publishMessage(m2); err != nil {
			t.Fatal(err)
		}
		evs = drainQueue(q)
		if len(evs) != 1 || evs[0].name != "ui.message" {
			t.Fatalf("restoration events = %s", pendingEventNames(evs))
		}
		restored, _ := decodeUIMessageSSE(t, evs[0].frame)
		if restored.Text != "cached interaction draft" || !reflect.DeepEqual(restored.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("restored ui.message = %+v", restored)
		}
	})

	t.Run("setCommittedMessage_fallback_omits_on_nonempty_cache_only", func(t *testing.T) {
		newRun := func(memLimit int) *activeRun {
			run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00default", "turn-commit")
			if err != nil {
				t.Fatal(err)
			}
			cache := newRunContentCache(memLimit, 1<<10, 10*time.Millisecond)
			cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
			run.setContentCache(cache)
			t.Cleanup(run.disposeContent)
			return run
		}

		// 1. Nonempty untruncated cache with empty Parts injects text and omits ResponseIDs.
		run1 := newRun(1 << 16)
		run1.cacheContent("committed from cache")
		run1.setCommittedMessage(webUIMessage{
			ID:          "turn-commit",
			Sender:      "assistant",
			Status:      "streaming",
			ResponseIDs: []string{"resp-1"},
		})
		cur1 := run1.currentMessage()
		if cur1 == nil || cur1.Text != "committed from cache" || cur1.Status != "streaming" || len(cur1.Parts) != 1 || cur1.Parts[0].Text != "committed from cache" {
			t.Fatalf("setCommittedMessage fallback cur1 = %+v", cur1)
		}
		if cur1.ResponseIDs != nil {
			t.Fatalf("setCommittedMessage fallback retained ResponseIDs: %v", cur1.ResponseIDs)
		}
		q1 := run1.subscribe()
		evs1 := drainQueue(q1)
		run1.detach(q1)
		if len(evs1) < 2 || evs1[1].name != "ui.message" {
			t.Fatalf("subscribe after committed fallback = %s", pendingEventNames(evs1))
		}
		subMsg1, subRaw1 := decodeUIMessageSSE(t, evs1[1].frame)
		if subMsg1.Text != "committed from cache" {
			t.Fatalf("subscribe text = %q", subMsg1.Text)
		}
		if _, hasKey := subRaw1["responseIds"]; hasKey || subMsg1.ResponseIDs != nil {
			t.Fatalf("subscribe after committed fallback leaked responseIds: raw=%v typed=%v", subRaw1["responseIds"], subMsg1.ResponseIDs)
		}

		// 2. Nonempty untruncated cache with non-text Parts[0] preserves Parts[0], injects Text, omits ResponseIDs.
		run2 := newRun(1 << 16)
		run2.cacheContent("committed text")
		run2.setCommittedMessage(webUIMessage{
			ID:          "turn-commit",
			Sender:      "assistant",
			Status:      "streaming",
			Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
			ResponseIDs: []string{"resp-1"},
		})
		cur2 := run2.currentMessage()
		if cur2 == nil || cur2.Text != "committed text" || len(cur2.Parts) != 1 || cur2.Parts[0].Type != "tool_call" || cur2.ResponseIDs != nil {
			t.Fatalf("setCommittedMessage with tool_call part = %+v", cur2)
		}

		// 3. Empty cache preserves ResponseIDs.
		run3 := newRun(1 << 16)
		run3.setCommittedMessage(webUIMessage{
			ID:          "turn-commit",
			Sender:      "assistant",
			Status:      "streaming",
			Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
			ResponseIDs: []string{"resp-1"},
		})
		if cur3 := run3.currentMessage(); cur3 == nil || !reflect.DeepEqual(cur3.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("empty-cache setCommittedMessage = %+v", cur3)
		}

		// 4. Truncated cache does not inject text and preserves ResponseIDs.
		run4 := newRun(1 << 16)
		truncCache, _ := failingCache(t, 8)
		run4.setContentCache(truncCache)
		run4.cacheContent("0123456789abcdef")
		if !run4.content.Truncated() {
			t.Fatal("expected truncated cache")
		}
		run4.setCommittedMessage(webUIMessage{
			ID:          "turn-commit",
			Sender:      "assistant",
			Status:      "streaming",
			Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
			ResponseIDs: []string{"resp-1"},
		})
		if cur4 := run4.currentMessage(); cur4 == nil || cur4.Text != "" || !reflect.DeepEqual(cur4.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("truncated-cache setCommittedMessage = %+v", cur4)
		}

		// 5. Nonempty message.Text ignores cache and preserves ResponseIDs.
		run5 := newRun(1 << 16)
		run5.cacheContent("stale cache")
		run5.setCommittedMessage(webUIMessage{
			ID:          "turn-commit",
			Sender:      "assistant",
			Status:      "streaming",
			Text:        "authoritative",
			Parts:       []webui.Part{{Type: "text", Text: "authoritative"}},
			ResponseIDs: []string{"resp-1"},
		})
		if cur5 := run5.currentMessage(); cur5 == nil || cur5.Text != "authoritative" || !reflect.DeepEqual(cur5.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("nonempty-text setCommittedMessage = %+v", cur5)
		}
	})

	t.Run("anonymous_and_orphan_omissions_are_not_repaired_by_cache", func(t *testing.T) {
		run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00default", "turn-anon")
		if err != nil {
			t.Fatal(err)
		}
		cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
		cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
		run.setContentCache(cache)
		defer run.disposeContent()

		if err := run.publishMessage(webUIMessage{
			ID:     "turn-anon",
			Sender: "assistant",
			Status: "streaming",
			Parts:  []webui.Part{{Type: "tool_result", CallID: "orphan", Output: "ok"}},
		}); err != nil {
			t.Fatal(err)
		}
		run.cacheContent("anon text")
		if cur := run.currentMessage(); cur == nil || cur.ResponseIDs != nil {
			t.Fatalf("currentMessage repaired nil ResponseIDs: %+v", cur)
		}
		pending := run.beginSubscribe()
		pending.finish()
		evs := drainQueue(pending.queue)
		run.detach(pending.queue)
		if len(evs) < 2 || evs[1].name != "ui.message" {
			t.Fatalf("anon subscribe events = %s", pendingEventNames(evs))
		}
		_, raw := decodeUIMessageSSE(t, evs[1].frame)
		if _, hasKey := raw["responseIds"]; hasKey {
			t.Fatalf("anon subscribe leaked responseIds: %v", raw["responseIds"])
		}
		run.setPendingInteraction(&tools.PendingInteraction{ID: "q-anon", Seq: 1, Tool: "request_draft"}, nil)
		if cur := run.currentMessage(); cur == nil || cur.ResponseIDs != nil {
			t.Fatalf("interaction repaired nil ResponseIDs: %+v", cur)
		}
		run.setCommittedMessage(webUIMessage{ID: "turn-anon", Sender: "assistant", Status: "streaming"})
		if cur := run.currentMessage(); cur == nil || cur.ResponseIDs != nil {
			t.Fatalf("committed fallback repaired nil ResponseIDs: %+v", cur)
		}
	})
}

func TestConcurrentCacheSubscribeAndInteractionResponseIDs(t *testing.T) {
	registry := newRunRegistry(time.Minute, 1<<20, 0)
	run, err := registry.begin("session\x00default", "turn-cache-race")
	if err != nil {
		t.Fatal(err)
	}
	cache := newRunContentCache(1<<16, 1<<10, 10*time.Millisecond)
	cache.SetPartialPath(filepath.Join(t.TempDir(), "responses.partial"))
	run.setContentCache(cache)
	defer run.disposeContent()

	if err := run.publishMessage(webUIMessage{
		ID:          "turn-cache-race",
		Sender:      "assistant",
		Status:      "streaming",
		Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
		ResponseIDs: []string{"resp-1"},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if i%3 == 0 {
					run.cacheContent("x")
				}
				if cur := run.currentMessage(); cur != nil && len(cur.ResponseIDs) > 0 {
					cur.ResponseIDs[0] = "mutated"
				}
				pending := run.beginSubscribe()
				pending.finish()
				run.detach(pending.queue)

				run.setPendingInteraction(&tools.PendingInteraction{
					ID:         "q",
					Seq:        uint64(worker*100 + i + 1),
					Tool:       "request_draft",
					ToolCallID: "c1",
				}, nil)
				msg := webUIMessage{
					ID:          "turn-cache-race",
					Sender:      "assistant",
					Status:      "streaming",
					Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
					ResponseIDs: []string{"resp-1", "resp-2"},
				}
				_ = run.publishMessage(msg)
				msg.ResponseIDs[0] = "caller-mutated"
			}
		}(g)
	}
	wg.Wait()

	run.setCommittedMessage(webUIMessage{
		ID:          "turn-cache-race",
		Sender:      "assistant",
		Status:      "streaming",
		Parts:       []webui.Part{{Type: "tool_call", CallID: "c1"}},
		ResponseIDs: []string{"resp-1", "resp-2"},
	})
	if cur := run.currentMessage(); cur == nil || cur.ResponseIDs != nil {
		t.Fatalf("expected nil ResponseIDs after nonempty cache fallback commit, got %+v", cur)
	}
}
