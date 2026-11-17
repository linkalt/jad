package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
)

func decodeEventMap(t *testing.T, event parsedEvent) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(event.data, &body); err != nil {
		t.Fatalf("decode %s event %s: %v", event.name, event.data, err)
	}
	return body
}

func decodeStreamEventMap(t *testing.T, event streamEvent) map[string]any {
	t.Helper()
	parsed := parseEvents(t, string(event.frame))
	if len(parsed) != 1 {
		t.Fatalf("expected 1 SSE event in frame %q, got %d", event.frame, len(parsed))
	}
	return decodeEventMap(t, parsed[0])
}

func assertMapKeys(t *testing.T, got map[string]any, want ...string) {
	t.Helper()
	wantSet := make(map[string]struct{}, len(want))
	for _, key := range want {
		wantSet[key] = struct{}{}
	}
	if len(got) != len(wantSet) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in %v", key, got)
		}
	}
}

func newRealSessionTestRunner(t *testing.T, providerURL string, storeOpts transcript.TurnStoreOptions) (*transcript.Journal, *transcript.TurnStore, *session.Runner) {
	t.Helper()
	dir := t.TempDir()
	journal, err := transcript.NewJournal(filepath.Join(dir, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), storeOpts)
	if err != nil {
		t.Fatal(err)
	}
	client := openaiapi.NewClient(openaiapi.Config{APIKey: "local-test-key", BaseURL: providerURL + "/v1"})
	runner, err := session.NewRunner(store, client, session.ModelSettings{
		Model:   "gpt-test",
		Request: json.RawMessage(`{"temperature":0.2}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return journal, store, runner
}

func TestInputAcceptedNotificationShapesAndNoFalseAcceptance(t *testing.T) {
	t.Run("exact input JSON shapes across offset zero, nonzero, invisible, and token states", func(t *testing.T) {
		cases := []struct {
			name         string
			persisted    session.PersistedInput
			bodyToken    string
			directToken  string
			wantKeys     []string
			wantHasMsg   bool
			wantMsgID    string
			wantClientID string
		}{
			{
				name:         "offset zero with valid token",
				persisted:    session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1},
				bodyToken:    "tok-zero-01",
				wantKeys:     []string{"turn_id", "has_message", "message_id", "client_message_id"},
				wantHasMsg:   true,
				wantMsgID:    "session-user-o0",
				wantClientID: "tok-zero-01",
			},
			{
				name:       "nonzero offset without token",
				persisted:  session.PersistedInput{SessionTurn: 2, MessageOffset: 123, HasMessage: true, Items: 2},
				wantKeys:   []string{"turn_id", "has_message", "message_id"},
				wantHasMsg: true,
				wantMsgID:  "session-user-o123",
			},
			{
				name:       "invisible batch omits message_id even when offset nonzero",
				persisted:  session.PersistedInput{SessionTurn: 3, MessageOffset: 99, HasMessage: false, Items: 1},
				wantKeys:   []string{"turn_id", "has_message"},
				wantHasMsg: false,
			},
			{
				name:       "invalid body token is dropped",
				persisted:  session.PersistedInput{SessionTurn: 4, MessageOffset: 7, HasMessage: true, Items: 1},
				bodyToken:  "bad	token",
				wantKeys:   []string{"turn_id", "has_message", "message_id"},
				wantHasMsg: true,
				wantMsgID:  "session-user-o7",
			},
			{
				name:        "invalid direct run token is dropped",
				persisted:   session.PersistedInput{SessionTurn: 5, MessageOffset: 8, HasMessage: true, Items: 1},
				directToken: "non-ascii-\u00e9",
				wantKeys:    []string{"turn_id", "has_message", "message_id"},
				wantHasMsg:  true,
				wantMsgID:   "session-user-o8",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var capturedTurnID string
				runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
					capturedTurnID = options.TurnID
					options.OnInputAccepted(tc.persisted)
					return session.RunResult{}, errors.New("later provider error")
				})
				handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-input", Runner: runner}}, Config{
					APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute,
				})
				defer handler.Close()

				if tc.directToken != "" {
					run, err := handler.runs.begin("canonical-input\x00", "web-direct-1")
					if err != nil {
						t.Fatal(err)
					}
					run.clientMessageID = tc.directToken
					queue := run.subscribe()
					defer run.detach(queue)
					handler.executeRun(run, runner, json.RawMessage(`"secret raw input"`))
					events := drainUntilDone(queue)
					if got := pendingEventNames(events); got != "run,input,error,done" {
						t.Fatalf("direct events = %s", got)
					}
					got := decodeStreamEventMap(t, events[1])
					assertMapKeys(t, got, tc.wantKeys...)
					if got["turn_id"] != "web-direct-1" || got["has_message"] != tc.wantHasMsg {
						t.Fatalf("input event = %v", got)
					}
					return
				}

				bodyPayload := map[string]any{"input": "secret raw input"}
				if tc.bodyToken != "" {
					bodyPayload["client_message_id"] = tc.bodyToken
				}
				rawBody, _ := json.Marshal(bodyPayload)
				req := httptest.NewRequest(http.MethodPost, "/api/sessions/session-input/run", strings.NewReader(string(rawBody)))
				req.Header.Set("Authorization", "Bearer "+testAPIToken)
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				events := parseEvents(t, resp.Body.String())
				if got, want := eventNames(events), []string{"run", "input", "error", "done"}; !equalStrings(got, want) {
					t.Fatalf("live events = %v, want %v", got, want)
				}
				if strings.Contains(string(events[1].data), "secret raw input") {
					t.Fatalf("input event leaked raw input: %s", events[1].data)
				}
				got := decodeEventMap(t, events[1])
				assertMapKeys(t, got, tc.wantKeys...)
				if got["turn_id"] != capturedTurnID || got["has_message"] != tc.wantHasMsg {
					t.Fatalf("input payload = %v, want turn=%q has_message=%v", got, capturedTurnID, tc.wantHasMsg)
				}
				if tc.wantMsgID != "" && got["message_id"] != tc.wantMsgID {
					t.Fatalf("message_id = %v, want %q", got["message_id"], tc.wantMsgID)
				}
				if tc.wantClientID != "" && got["client_message_id"] != tc.wantClientID {
					t.Fatalf("client_message_id = %v, want %q", got["client_message_id"], tc.wantClientID)
				}

				// Terminal attach replays input before error/done with exact same bytes.
				attachReq := httptest.NewRequest(http.MethodGet, "/api/sessions/session-input/run/stream", nil)
				attachReq.Header.Set("Authorization", "Bearer "+testAPIToken)
				attachResp := httptest.NewRecorder()
				handler.ServeHTTP(attachResp, attachReq)
				attachEvents := parseEvents(t, attachResp.Body.String())
				if gotNames, wantNames := eventNames(attachEvents), []string{"run", "input", "error", "done"}; !equalStrings(gotNames, wantNames) {
					t.Fatalf("terminal attach events = %v, want %v", gotNames, wantNames)
				}
				if string(attachEvents[1].data) != string(events[1].data) {
					t.Fatalf("replayed input = %s, want %s", attachEvents[1].data, events[1].data)
				}
			})
		}
	})

	t.Run("real session append failure emits no input event and provider failure after accept still records", func(t *testing.T) {
		providerCalls := 0
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			providerCalls++
			http.Error(w, "upstream failure", http.StatusBadGateway)
		}))
		defer provider.Close()

		_, store, realRunner := newRealSessionTestRunner(t, provider.URL, transcript.TurnStoreOptions{
			MaxItemBytes: 1 << 20,
		})
		handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-real-fail", Runner: realRunner}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute,
		})
		defer handler.Close()

		// Open a turn so real input append fails before acceptance.
		blocker, err := store.BeginTurn("blocking-turn")
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/session-real-fail/run", strings.NewReader(`{"input":"never stored","client_message_id":"tok-fail"}`))
		req.Header.Set("Authorization", "Bearer "+testAPIToken)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		events := parseEvents(t, resp.Body.String())
		if got, want := eventNames(events), []string{"run", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("append-failure events = %v, want %v (no input allowed)", got, want)
		}
		if providerCalls != 0 {
			t.Fatalf("provider called %d times on append failure", providerCalls)
		}

		// Clean up the blocking turn by abandoning its dir? Even simpler: abort turn by committing or fresh runner.
		_ = blocker
		journal2, _, realRunner2 := newRealSessionTestRunner(t, provider.URL, transcript.TurnStoreOptions{
			MaxItemBytes: 1 << 20,
		})
		recorder := &recordingRunner{run: realRunner2.Run}
		handler2 := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-real-provider-fail", Runner: recorder}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute,
		})
		defer handler2.Close()

		req2 := httptest.NewRequest(http.MethodPost, "/api/sessions/session-real-provider-fail/run", strings.NewReader(`{"input":"saved then fails","client_message_id":"tok-saved"}`))
		req2.Header.Set("Authorization", "Bearer "+testAPIToken)
		resp2 := httptest.NewRecorder()
		handler2.ServeHTTP(resp2, req2)
		events2 := parseEvents(t, resp2.Body.String())
		if got, want := eventNames(events2), []string{"run", "input", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("provider-failure events = %v, want %v", got, want)
		}
		gotInput := decodeEventMap(t, events2[1])
		if gotInput["message_id"] != "session-user-o0" || gotInput["client_message_id"] != "tok-saved" {
			t.Fatalf("input event = %v", gotInput)
		}
		if len(recorder.recorded) != 1 || recorder.recorded[0].MessageID != "session-user-o0" {
			t.Fatalf("recorded failure = %+v", recorder.recorded)
		}
		var lineCount int
		_ = journal2.ReadLines(func([]byte) error { lineCount++; return nil })
		if lineCount != 1 {
			t.Fatalf("persisted lines = %d, want 1", lineCount)
		}
	})

	t.Run("accepted failure attribution survives subscriber overflow/close", func(t *testing.T) {
		recorder := &recordingRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			options.OnInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1})
			return session.RunResult{}, errors.New("provider boom")
		}}
		handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-tiny-sse", Runner: recorder}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 1024, RunStateRetention: time.Minute,
		})
		defer handler.Close()

		run, err := handler.runs.begin("canonical-tiny-sse\x00", "web-tiny")
		if err != nil {
			t.Fatal(err)
		}
		run.clientMessageID = strings.Repeat("x", transcript.ClientMessageIDMaxBytes)
		sub := run.subscribe()
		defer run.detach(sub)
		// Overflow the unread subscriber queue right before executeRun runs.
		for i := 0; i < 40; i++ {
			_ = run.publish("usage", map[string]any{"usage": i})
		}
		handler.executeRun(run, recorder, json.RawMessage(`"hello"`))

		if len(recorder.recorded) != 1 || recorder.recorded[0].MessageID != "session-user-o0" {
			t.Fatalf("accepted lost on SSE overflow: %+v", recorder.recorded)
		}
		run.mu.Lock()
		saved := run.inputAcceptedEvent
		run.mu.Unlock()
		if saved == nil || saved.name != "input" {
			t.Fatalf("inputAcceptedEvent = %v, want retained marker despite slow subscriber", saved)
		}
	})
}

func TestLiveSteerAndCompactStateReplayWatermarkAndCorrelation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prefs          transcript.MetadataPreferences
		corruptHistory bool
	}{
		{
			name:  "metadata all off",
			prefs: transcript.MetadataPreferences{UserTimestamp: false, TurnSettings: false, UIHints: false, MaxBytes: 4096},
		},
		{
			name:  "metadata cap 64 omits UI",
			prefs: transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 64},
		},
		{
			name:           "corrupt __agent_meta in existing history is ignored",
			prefs:          transcript.MetadataPreferences{UserTimestamp: false, TurnSettings: false, UIHints: false, MaxBytes: 4096},
			corruptHistory: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			round1Started := make(chan struct{})
			releaseRound1 := make(chan struct{})
			round2Ready := make(chan struct{})
			releaseRound2 := make(chan struct{})
			var rel1Once, rel2Once sync.Once
			rel1 := func() { rel1Once.Do(func() { close(releaseRound1) }) }
			rel2 := func() { rel2Once.Do(func() { close(releaseRound2) }) }
			defer rel1()
			defer rel2()
			var round int
			var mu sync.Mutex
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				round++
				cur := round
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				switch cur {
				case 1:
					close(round1Started)
					<-releaseRound1
					for _, payload := range []string{
						`{"type":"response.output_text.delta","delta":"round1"}`,
						`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"round1"}]}}`,
						`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
						"[DONE]",
					} {
						_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
					}
				default:
					close(round2Ready)
					<-releaseRound2
					for _, payload := range []string{
						`{"type":"response.output_text.delta","delta":"round2"}`,
						`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"round2"}]}}`,
						`{"type":"response.completed","response":{"id":"resp_2","status":"completed","output":[]}}`,
						"[DONE]",
					} {
						_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
					}
				}
			}))
			defer provider.Close()

			journal, _, realRunner := newRealSessionTestRunner(t, provider.URL, transcript.TurnStoreOptions{
				MaxItemBytes:     1 << 20,
				ResponseMetadata: transcript.ResponseMetadataMinimal,
			})
			if tc.corruptHistory {
				if err := journal.Append([]byte(`{"type":"message","role":"user","content":"old","__agent_meta":[1,2,3]}`)); err != nil {
					t.Fatal(err)
				}
			}

			var runner RunSession = runnerFunc(func(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				prefs := tc.prefs
				options.Metadata = &prefs
				return realRunner.Run(ctx, input, options)
			})

			handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-steer-real", Runner: runner}}, Config{
				APIToken: testAPIToken, MaxBodyBytes: 8192, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 8,
			})
			defer handler.Close()

			startReq := httptest.NewRequest(http.MethodPost, "/api/sessions/session-steer-real/run", strings.NewReader(`{"input":"initial","client_message_id":"init-tok"}`))
			startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
			startResp := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				handler.ServeHTTP(startResp, startReq)
				close(done)
			}()

			<-round1Started
			run := handler.runs.current("canonical-steer-real\x00")
			if run == nil {
				t.Fatal("missing active run")
			}
			// Queue two identical-text/repeated-token steers via HTTP, an invisible developer steer
			// directly on the queue (HasMessage=false), and a 4th steer via HTTP.
			for _, body := range []string{
				`{"input":"same steer","client_message_id":"dup-tok"}`,
				`{"input":"same steer","client_message_id":"dup-tok"}`,
			} {
				resp := postSteer(t, handler, body)
				if resp.Code != http.StatusAccepted {
					t.Fatalf("steer %s = %d %s", body, resp.Code, resp.Body.String())
				}
			}
			if _, err := run.steer.PushMessage(json.RawMessage(`[{"type":"message","role":"developer","content":"hidden hint"}]`), "dev-tok"); err != nil {
				t.Fatalf("PushMessage developer: %v", err)
			}
			if resp := postSteer(t, handler, `{"input":"fourth steer","client_message_id":"tok-4"}`); resp.Code != http.StatusAccepted {
				t.Fatalf("steer 4 = %d %s", resp.Code, resp.Body.String())
			}
			rel1()
			<-round2Ready

			// Reconnect mid-run after all 4 steers have persisted and before round 2 completes.
			midQueue := run.subscribe()
			rel2()
			midEvents := drainUntilDone(midQueue)
			run.detach(midQueue)
			<-done

			liveEvents := parseEvents(t, startResp.Body.String())
			var steerEvents []map[string]any
			for _, ev := range liveEvents {
				if ev.name == "steer_state" {
					body := decodeEventMap(t, ev)
					// Only the final closed steer_state appears live when legacy steer encodings succeed.
					if body["closed"] != true {
						t.Fatalf("unexpected non-closed live steer_state: %v", body)
					}
				}
				if ev.name == "steer" {
					steerEvents = append(steerEvents, decodeEventMap(t, ev))
				}
			}
			if len(steerEvents) != 4 {
				t.Fatalf("live steer count = %d, want 4; events=%v", len(steerEvents), eventNames(liveEvents))
			}
			// Equal-text/repeated-token steers stay distinct with increasing offsets and sequences.
			if steerEvents[0]["message_id"] == steerEvents[1]["message_id"] {
				t.Fatalf("duplicate steers shared message_id: %v vs %v", steerEvents[0], steerEvents[1])
			}
			if steerEvents[0]["client_message_id"] != "dup-tok" || steerEvents[1]["client_message_id"] != "dup-tok" {
				t.Fatalf("steer tokens = %v, %v", steerEvents[0]["client_message_id"], steerEvents[1]["client_message_id"])
			}
			if steerEvents[0]["persisted_through"] != float64(1) || steerEvents[1]["persisted_through"] != float64(2) {
				t.Fatalf("watermarks = %v, %v", steerEvents[0]["persisted_through"], steerEvents[1]["persisted_through"])
			}
			// 3rd steer has HasMessage: false, omits message_id, still advances persisted_through to 3.
			if steerEvents[2]["has_message"] != false {
				t.Fatalf("developer steer has_message = %v, want false", steerEvents[2]["has_message"])
			}
			if _, hasMsgID := steerEvents[2]["message_id"]; hasMsgID {
				t.Fatalf("developer steer unexpectedly carried message_id: %v", steerEvents[2])
			}
			if steerEvents[2]["persisted_through"] != float64(3) || steerEvents[3]["persisted_through"] != float64(4) {
				t.Fatalf("watermarks 3,4 = %v, %v", steerEvents[2]["persisted_through"], steerEvents[3]["persisted_through"])
			}

			// Mid-run reconnect saw input, open steer_state for ONLY the 4th steer, then closed steer_state.
			var midInput map[string]any
			var midSteerStates []map[string]any
			for _, ev := range midEvents {
				if ev.name == "input" {
					midInput = decodeStreamEventMap(t, ev)
				}
				if ev.name == "steer_state" {
					midSteerStates = append(midSteerStates, decodeStreamEventMap(t, ev))
				}
				if ev.name == "steer" {
					t.Fatalf("mid-run replay must not emit legacy steer: %s", ev.frame)
				}
			}
			if midInput == nil || midInput["client_message_id"] != "init-tok" {
				t.Fatalf("mid-run input replay = %v", midInput)
			}
			if len(midSteerStates) != 2 {
				t.Fatalf("mid-run steer_state count = %d, want 2 (open snapshot + live closed); events=%s", len(midSteerStates), pendingEventNames(midEvents))
			}
			if midSteerStates[0]["closed"] != false || midSteerStates[0]["persisted_through"] != float64(4) {
				t.Fatalf("mid-run snapshot steer_state = %v", midSteerStates[0])
			}
			lastMap, ok := midSteerStates[0]["last"].(map[string]any)
			if !ok || lastMap["client_message_id"] != "tok-4" || lastMap["sequence"] != float64(4) || lastMap["message_id"] != steerEvents[3]["message_id"] {
				t.Fatalf("mid-run steer_state.last = %v", midSteerStates[0]["last"])
			}
			if _, hasItems := lastMap["items"]; hasItems {
				t.Fatalf("steer_state.last must not contain items: %v", lastMap)
			}
			if strings.Contains(string(midEvents[0].frame), "same steer") {
				t.Fatal("unexpected steer text")
			}

			// Terminal attach replays input + closed steer_state(4, tok-4) before ui.message/completed/done.
			termReq := httptest.NewRequest(http.MethodGet, "/api/sessions/session-steer-real/run/stream", nil)
			termReq.Header.Set("Authorization", "Bearer "+testAPIToken)
			termResp := httptest.NewRecorder()
			handler.ServeHTTP(termResp, termReq)
			termEvents := parseEvents(t, termResp.Body.String())
			if gotNames, wantNames := eventNames(termEvents), []string{"run", "input", "steer_state", "ui.message", "completed", "done"}; !equalStrings(gotNames, wantNames) {
				t.Fatalf("terminal events = %v, want %v", gotNames, wantNames)
			}
			termSteer := decodeEventMap(t, termEvents[2])
			if termSteer["closed"] != true || termSteer["persisted_through"] != float64(4) {
				t.Fatalf("terminal steer_state = %v", termSteer)
			}
			termLast := termSteer["last"].(map[string]any)
			if termLast["client_message_id"] != "tok-4" {
				t.Fatalf("terminal steer_state.last = %v", termLast)
			}
		})
	}
}

func TestSteerSequenceBoundariesAndFallbackEncoding(t *testing.T) {
	t.Run("zero sequence first, max safe sequence, zero exhaustion, out-of-order guard, and legacy encode fallback", func(t *testing.T) {
		handler := testHandler(t, &fakeResolver{}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 4,
		})
		defer handler.Close()

		run, err := handler.runs.begin("canonical-seq\x00", "web-seq")
		if err != nil {
			t.Fatal(err)
		}
		queue := run.subscribe()
		defer run.detach(queue)

		// 1. Sequence 0 as first steer: persisted_through is 0, sequence omitted.
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-z0",
			Sequence:        0,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 10},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"z0"}`)},
		}, nil)

		// 2. MaxSteerSequence advances watermark exactly without precision loss.
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-max",
			Sequence:        session.MaxSteerSequence,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 20},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"max"}`)},
		}, nil)

		// 3. Sequence 0 after exhaustion keeps watermark at MaxSteerSequence and sends exact last append.
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-exhausted",
			Sequence:        0,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 30},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"ex"}`)},
		}, nil)

		// 4. Lower sequence (and invalid > MaxSteerSequence) never regress watermark.
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-low",
			Sequence:        42,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 40},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"low"}`)},
		}, nil)
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-over-max",
			Sequence:        session.MaxSteerSequence + 1,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 50},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"over"}`)},
		}, nil)

		// 5. Broken legacy items JSON falls back to compact steer_state live instead of dropping marker.
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-bad-items",
			Sequence:        0,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 60},
			Items:           [][]byte{[]byte(`{invalid-json`)},
		}, nil)

		run.finalizeSteerState(nil)
		run.finish("completed", failureEvents("unused"))

		events := drainQueue(queue)
		if got, want := pendingEventNames(events), "run,steer,steer,steer,steer,steer,steer_state,steer_state,error,done"; got != want {
			t.Fatalf("events = %s, want %s", got, want)
		}

		s0 := decodeStreamEventMap(t, events[1])
		if s0["persisted_through"] != float64(0) {
			t.Fatalf("first seq-0 persisted_through = %v, want 0", s0["persisted_through"])
		}
		if _, hasSeq := s0["sequence"]; hasSeq {
			t.Fatalf("seq-0 must omit sequence: %v", s0)
		}

		// Check raw JSON text for exact 2^53-1 integer representation.
		if !strings.Contains(string(events[2].frame), `"persisted_through":9007199254740991`) ||
			!strings.Contains(string(events[2].frame), `"sequence":9007199254740991`) {
			t.Fatalf("max sequence lost precision: %s", events[2].frame)
		}
		if !strings.Contains(string(events[3].frame), `"persisted_through":9007199254740991`) ||
			strings.Contains(string(events[3].frame), `"sequence"`) {
			t.Fatalf("exhaustion event wrong: %s", events[3].frame)
		}
		if !strings.Contains(string(events[4].frame), `"persisted_through":9007199254740991`) {
			t.Fatalf("watermark regressed: %s", events[4].frame)
		}
		if strings.Contains(string(events[5].frame), `"sequence"`) {
			t.Fatalf("above-max sequence must be sanitized out: %s", events[5].frame)
		}

		fallbackState := decodeStreamEventMap(t, events[6])
		if fallbackState["closed"] != false || !strings.Contains(string(events[6].frame), `"persisted_through":9007199254740991`) {
			t.Fatalf("fallback steer_state = %s", events[6].frame)
		}
		fallbackLast := fallbackState["last"].(map[string]any)
		if fallbackLast["client_message_id"] != "tok-bad-items" || fallbackLast["message_id"] != "session-user-o60" {
			t.Fatalf("fallback last = %v", fallbackLast)
		}

		closedState := decodeStreamEventMap(t, events[7])
		if closedState["closed"] != true {
			t.Fatalf("final steer_state = %v", closedState)
		}
	})
}

func TestInputAndSteerStatePointPSubscribeRaces(t *testing.T) {
	t.Run("pending subscribe captures consistent snapshot at P before post-P steers, ui.message, close, and finish", func(t *testing.T) {
		run := pendingTestRun(t, 1<<20, 32<<10, 1<<10)
		run.steerEnabled = true
		run.clientMessageID = "tok-init"
		run.publishInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1}, nil)
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-1",
			Sequence:        1,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 10},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"one"}`)},
		}, nil)
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-2",
			Sequence:        2,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 20},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"two"}`)},
		}, nil)

		// Point P captured here while cache has 32 KiB text and steer watermark is 2.
		pending := run.beginSubscribe()

		// Post-P events arrive while finish() has not run yet.
		run.cacheContent("late-after-P")
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-3",
			Sequence:        3,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 30},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"three"}`)},
		}, nil)
		run.finalizeSteerState(nil)
		completed, _ := makeSSEEvent("completed", map[string]any{"ok": true})
		done, _ := makeSSEEvent("done", map[string]any{})
		run.finish("completed", []streamEvent{completed, done})

		pending.finish()
		events := drainUntilDone(pending.queue)
		if got, want := pendingEventNames(events), "run,ui.message,input,steer_state,steer,steer_state,completed,done"; got != want {
			t.Fatalf("Point-P events = %s, want %s", got, want)
		}
		if strings.Contains(string(events[1].frame), "late-after-P") {
			t.Fatal("ui.message snapshot leaked post-P content")
		}
		snapSteer := decodeStreamEventMap(t, events[3])
		snapLast := snapSteer["last"].(map[string]any)
		if snapSteer["persisted_through"] != float64(2) || snapSteer["closed"] != false || snapLast["client_message_id"] != "tok-2" || snapLast["sequence"] != float64(2) {
			t.Fatalf("captured steer_state inconsistent at P: %v", snapSteer)
		}
		liveSteer := decodeStreamEventMap(t, events[4])
		if liveSteer["persisted_through"] != float64(3) || liveSteer["client_message_id"] != "tok-3" {
			t.Fatalf("post-P steer = %v", liveSteer)
		}
		closedSteer := decodeStreamEventMap(t, events[5])
		closedLast := closedSteer["last"].(map[string]any)
		if closedSteer["persisted_through"] != float64(3) || closedSteer["closed"] != true || closedLast["client_message_id"] != "tok-3" {
			t.Fatalf("post-P closed steer_state = %v", closedSteer)
		}
	})

	t.Run("pending subscribe with no latest message and post-P terminal without message", func(t *testing.T) {
		registry := newRunRegistry(time.Minute, 1<<20, 0).withSteerLimit(4)
		run, err := registry.begin("k", "web-no-msg")
		if err != nil {
			t.Fatal(err)
		}
		run.clientMessageID = "tok-nomsg"
		run.publishInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1}, nil)
		pending := run.beginSubscribe()
		run.finalizeSteerState(nil)
		run.finish("failed", failureEvents("boom"))
		pending.finish()

		events := drainUntilDone(pending.queue)
		if got, want := pendingEventNames(events), "run,input,steer_state,error,done"; got != want {
			t.Fatalf("no-message events = %s, want %s", got, want)
		}

		// Terminal attach with no ui.message also replays input + steer_state before error/done.
		termQueue := run.subscribe()
		defer run.detach(termQueue)
		termEvents := drainUntilDone(termQueue)
		if got, want := pendingEventNames(termEvents), "run,input,steer_state,error,done"; got != want {
			t.Fatalf("terminal no-message events = %s, want %s", got, want)
		}
	})

	t.Run("concurrent beginSubscribe/finish with input, steers, publishMessage, and finish under barriers", func(t *testing.T) {
		const runs = 12
		for iter := 0; iter < runs; iter++ {
			registry := newRunRegistry(time.Minute, 1<<20, 0).withSteerLimit(8)
			run, err := registry.begin("k", fmt.Sprintf("web-race-%d", iter))
			if err != nil {
				t.Fatal(err)
			}
			run.clientMessageID = "tok-race"
			const subs = 8
			ready := make(chan struct{})
			var wg sync.WaitGroup
			results := make([][]streamEvent, subs)
			for s := 0; s < subs; s++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-ready
					q := run.subscribe()
					results[idx] = drainUntilDone(q)
					run.detach(q)
				}(s)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				close(ready)
				run.publishInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1}, nil)
				for k := 1; k <= 6; k++ {
					run.publishSteerStored(session.SteerStored{
						ClientMessageID: fmt.Sprintf("tok-%d", k),
						Sequence:        uint64(k),
						Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: int64(k * 10)},
						Items:           [][]byte{[]byte(fmt.Sprintf(`{"type":"message","role":"user","content":"m-%d"}`, k))},
					}, nil)
					if k%2 == 0 {
						_ = run.publishMessage(webUIMessage{ID: run.turnID, Sender: "assistant", Status: "streaming", Text: fmt.Sprintf("step-%d", k)})
					}
				}
				run.finalizeSteerState(nil)
				uiEv, _ := makeSSEEvent("ui.message", map[string]any{"message": webUIMessage{ID: run.turnID, Sender: "assistant", Status: "complete", Text: "final"}})
				doneEv, _ := makeSSEEvent("done", map[string]any{})
				run.finish("completed", []streamEvent{uiEv, doneEv})
			}()
			wg.Wait()

			for s, events := range results {
				if len(events) < 4 || events[0].name != "run" || events[len(events)-1].name != "done" {
					t.Fatalf("iter %d sub %d bad framing: %s", iter, s, pendingEventNames(events))
				}
				var inputCount, closedSteerCount int
				var prevWatermark float64 = -1
				for _, ev := range events {
					switch ev.name {
					case "input":
						inputCount++
					case "steer":
						body := decodeStreamEventMap(t, ev)
						wm := body["persisted_through"].(float64)
						if wm < prevWatermark {
							t.Fatalf("iter %d sub %d watermark regressed: %v < %v", iter, s, wm, prevWatermark)
						}
						prevWatermark = wm
					case "steer_state":
						body := decodeStreamEventMap(t, ev)
						wm := body["persisted_through"].(float64)
						if wm < prevWatermark {
							t.Fatalf("iter %d sub %d state watermark regressed: %v < %v", iter, s, wm, prevWatermark)
						}
						prevWatermark = wm
						if body["closed"] == true {
							closedSteerCount++
						}
						// Last sequence must never exceed persisted_through.
						if lastRaw, ok := body["last"].(map[string]any); ok {
							if seq, hasSeq := lastRaw["sequence"].(float64); hasSeq && seq > wm {
								t.Fatalf("iter %d sub %d inconsistent steer_state seq=%v > wm=%v", iter, s, seq, wm)
							}
						}
					}
				}
				if inputCount != 1 {
					t.Fatalf("iter %d sub %d input count = %d, want 1 (%s)", iter, s, inputCount, pendingEventNames(events))
				}
				if closedSteerCount != 1 {
					t.Fatalf("iter %d sub %d closed steer_state count = %d, want 1 (%s)", iter, s, closedSteerCount, pendingEventNames(events))
				}
				if prevWatermark != 6 {
					t.Fatalf("iter %d sub %d final watermark = %v, want 6", iter, s, prevWatermark)
				}
			}
		}
	})

	t.Run("detach and slow overflow during hold leave retained slots intact", func(t *testing.T) {
		run := pendingTestRun(t, 1024, 100, 1<<10)
		run.steerEnabled = true
		run.clientMessageID = "tok-hold"
		run.publishInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1}, nil)
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: "tok-s1",
			Sequence:        1,
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: 10},
			Items:           [][]byte{[]byte(`{"type":"message","role":"user","content":"one"}`)},
		}, nil)

		detached := run.beginSubscribe()
		overflowing := run.beginSubscribe()

		run.detach(detached.queue)
		for i := 0; i < 40; i++ {
			_ = run.publish("usage", map[string]any{"usage": i})
		}
		detached.finish()
		overflowing.finish()
		if evs := drainQueue(detached.queue); len(evs) != 0 {
			t.Fatalf("detached queue delivered %s", pendingEventNames(evs))
		}
		if _, ok := overflowing.queue.next(context.Background()); ok {
			t.Fatal("overflowing queue should have been closed")
		}

		// A subsequent normal subscriber still sees the intact input + steer_state markers.
		healthy := run.subscribe()
		defer run.detach(healthy)
		events := drainQueue(healthy)
		if got, want := pendingEventNames(events), "run,ui.message,input,steer_state,usage"; got != want {
			t.Fatalf("healthy subscriber events = %s, want %s", got, want)
		}
	})

	t.Run("no fabricated state on steering-disabled or pre-accept failure", func(t *testing.T) {
		handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{
			Reference: "canonical-no-fab",
			Runner: runnerFunc(func(context.Context, json.RawMessage, session.RunOptions) (session.RunResult, error) {
				return session.RunResult{}, errors.New("early failure")
			}),
		}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, SteerMaxPending: 0,
		})
		defer handler.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/s/run", strings.NewReader(`{"input":"hi","client_message_id":"tok"}`))
		req.Header.Set("Authorization", "Bearer "+testAPIToken)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if got, want := eventNames(parseEvents(t, resp.Body.String())), []string{"run", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("events = %v, want %v", got, want)
		}
	})
}

func TestSteerClosureDropsAndRecoveredPanicOwnership(t *testing.T) {
	pngDataURL := `data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==`

	t.Run("real session write failure drops failed entry + detached suffix + pending once with order and redaction", func(t *testing.T) {
		round1Started := make(chan struct{})
		releaseRound1 := make(chan struct{})
		var relOnce sync.Once
		rel1 := func() { relOnce.Do(func() { close(releaseRound1) }) }
		defer rel1()
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(round1Started)
			<-releaseRound1
			w.Header().Set("Content-Type", "text/event-stream")
			for _, payload := range []string{
				`{"type":"response.output_text.delta","delta":"round1"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"round1"}]}}`,
				`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
				"[DONE]",
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			}
		}))
		defer provider.Close()

		_, store, realRunner := newRealSessionTestRunner(t, provider.URL, transcript.TurnStoreOptions{
			MaxItemBytes: 1 << 20,
		})
		res := &fakeResolver{}
		handler := testHandler(t, res, Config{
			APIToken: testAPIToken, MaxBodyBytes: 8192, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute,
			SteerMaxPending: 8, MaxRequestImages: 1, MaxRequestImageBytes: 4096,
		})
		// Resolver needs handler pointer only to push 4th steer deterministically during OnSteerStored.
		var runner RunSession = runnerFunc(func(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			origStored := options.OnSteerStored
			count := 0
			options.OnSteerStored = func(stored session.SteerStored) {
				if origStored != nil {
					origStored(stored)
				}
				count++
				if count == 1 {
					if _, err := store.BeginTurn("blocker-turn"); err != nil {
						t.Errorf("BeginTurn: %v", err)
					}
					if _, err := options.Steer.PushMessage(json.RawMessage(`"fourth-pending"`), "tok-4"); err != nil {
						t.Errorf("push fourth: %v", err)
					}
				}
			}
			return realRunner.Run(ctx, input, options)
		})
		res.resolved = ResolvedSession{Reference: "canonical-drop-real", Runner: runner}
		defer handler.Close()

		startReq := httptest.NewRequest(http.MethodPost, "/api/sessions/session-drop-real/run", strings.NewReader(`{"input":"start"}`))
		startReq.Header.Set("Authorization", "Bearer "+testAPIToken)
		startResp := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			handler.ServeHTTP(startResp, startReq)
			close(done)
		}()

		<-round1Started
		for _, body := range []string{
			`{"input":"first-ok","client_message_id":"tok-1"}`,
			`{"input":"second-write-fail","client_message_id":"tok-2"}`,
			fmt.Sprintf(`{"input":[{"type":"text","text":"third-suffix"},{"type":"image","data":%q}],"client_message_id":"tok-3"}`, pngDataURL),
		} {
			resp := postSteer(t, handler, body)
			if resp.Code != http.StatusAccepted {
				t.Fatalf("steer %s = %d %s", body, resp.Code, resp.Body.String())
			}
		}
		rel1()
		<-done

		events := parseEvents(t, startResp.Body.String())
		var dropCount, finalStateCount int
		var dropBody, finalState map[string]any
		for _, ev := range events {
			switch ev.name {
			case "steer_dropped":
				dropCount++
				dropBody = decodeEventMap(t, ev)
			case "steer_state":
				finalStateCount++
				finalState = decodeEventMap(t, ev)
			}
		}
		if dropCount != 1 {
			t.Fatalf("steer_dropped count = %d, want 1; events=%v", dropCount, eventNames(events))
		}
		if finalStateCount != 1 {
			t.Fatalf("steer_state count = %d, want 1", finalStateCount)
		}
		if finalState["persisted_through"] != float64(1) || finalState["closed"] != true {
			t.Fatalf("final steer_state = %v, want persisted_through=1 closed=true", finalState)
		}
		lastMap := finalState["last"].(map[string]any)
		if lastMap["client_message_id"] != "tok-1" || lastMap["sequence"] != float64(1) {
			t.Fatalf("final steer_state.last = %v", lastMap)
		}

		// Verify ordered messages descriptors and inline image redaction.
		inputsRaw := dropBody["inputs"].([]any)
		msgsRaw := dropBody["messages"].([]any)
		if len(inputsRaw) != 3 || len(msgsRaw) != 3 {
			t.Fatalf("dropped inputs=%d messages=%d, want 3", len(inputsRaw), len(msgsRaw))
		}
		if strings.Contains(string(events[len(events)-1].data), "iVBORw0KGgo") || strings.Contains(fmt.Sprint(inputsRaw), "iVBORw0KGgo") {
			t.Fatal("raw base64 image data leaked in steer_dropped")
		}
		wantDescs := []struct {
			token       string
			seq         float64
			writeFailed bool
		}{
			{token: "tok-2", seq: 2, writeFailed: true},
			{token: "tok-3", seq: 3, writeFailed: false},
			{token: "tok-4", seq: 4, writeFailed: false},
		}
		for i, want := range wantDescs {
			m := msgsRaw[i].(map[string]any)
			if m["client_message_id"] != want.token || m["sequence"] != want.seq || m["write_failed"] != want.writeFailed {
				t.Fatalf("dropped descriptor %d = %v, want %+v", i, m, want)
			}
			if _, hasInput := m["input"]; hasInput {
				t.Fatalf("descriptor %d must not copy input: %v", i, m)
			}
		}

		// Terminal attach replays input + final closed steer_state(1, tok-1), never steer_dropped.
		termReq := httptest.NewRequest(http.MethodGet, "/api/sessions/session-drop-real/run/stream", nil)
		termReq.Header.Set("Authorization", "Bearer "+testAPIToken)
		termResp := httptest.NewRecorder()
		handler.ServeHTTP(termResp, termReq)
		if got, want := eventNames(parseEvents(t, termResp.Body.String())), []string{"run", "input", "steer_state", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("terminal attach events = %v, want %v", got, want)
		}
	})

	t.Run("pre-session failure without runner closing queue closes via CloseMessages and emits closed empty steer_state", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		runner := runnerFunc(func(context.Context, json.RawMessage, session.RunOptions) (session.RunResult, error) {
			close(started)
			<-release
			return session.RunResult{}, errors.New("prompt hook refused")
		})
		handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-pre-fail", Runner: runner}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 8192, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 4,
		})
		defer handler.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/sessions/session-pre-fail/run", strings.NewReader(`{"input":"hi"}`))
		req.Header.Set("Authorization", "Bearer "+testAPIToken)
		resp := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			handler.ServeHTTP(resp, req)
			close(done)
		}()
		<-started
		if r := postSteer(t, handler, `{"input":"queued-before-refusal","client_message_id":"tok-pre"}`); r.Code != http.StatusAccepted {
			t.Fatalf("steer status = %d", r.Code)
		}
		close(release)
		<-done

		events := parseEvents(t, resp.Body.String())
		if got, want := eventNames(events), []string{"run", "steer_dropped", "steer_state", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("pre-fail events = %v, want %v", got, want)
		}
		dropMap := decodeEventMap(t, events[1])
		desc := dropMap["messages"].([]any)[0].(map[string]any)
		if desc["client_message_id"] != "tok-pre" || desc["sequence"] != float64(1) || desc["write_failed"] != false {
			t.Fatalf("drop descriptor = %v", desc)
		}
		stateMap := decodeEventMap(t, events[2])
		assertMapKeys(t, stateMap, "turn_id", "persisted_through", "closed")
		if stateMap["persisted_through"] != float64(0) || stateMap["closed"] != true {
			t.Fatalf("final steer_state = %v", stateMap)
		}
	})

	t.Run("recovered panic closes queue idempotently, preserves acceptance failure record, and emits final steer_state", func(t *testing.T) {
		for _, runnerClosesQueue := range []bool{false, true} {
			name := "runner leaves queue open"
			if runnerClosesQueue {
				name = "runner closes queue before panic unwinds"
			}
			t.Run(name, func(t *testing.T) {
				started := make(chan struct{})
				release := make(chan struct{})
				recorder := &recordingRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
					if runnerClosesQueue {
						defer func() {
							dropped := options.Steer.CloseMessages()
							if len(dropped) > 0 && options.OnSteerDroppedMessages != nil {
								options.OnSteerDroppedMessages(dropped)
							}
						}()
					}
					options.OnInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1})
					close(started)
					<-release
					panic("boom during tool")
				}}
				handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-panic", Runner: recorder}}, Config{
					APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 4,
				})
				defer handler.Close()

				req := httptest.NewRequest(http.MethodPost, "/api/sessions/session-panic/run", strings.NewReader(`{"input":"hi","client_message_id":"tok-panic-init"}`))
				req.Header.Set("Authorization", "Bearer "+testAPIToken)
				resp := httptest.NewRecorder()
				done := make(chan struct{})
				go func() {
					handler.ServeHTTP(resp, req)
					close(done)
				}()
				<-started
				if r := postSteer(t, handler, `{"input":"queued","client_message_id":"tok-panic-steer"}`); r.Code != http.StatusAccepted {
					t.Fatalf("steer status = %d", r.Code)
				}
				close(release)
				<-done

				events := parseEvents(t, resp.Body.String())
				if got, want := eventNames(events), []string{"run", "input", "steer_dropped", "steer_state", "error", "done"}; !equalStrings(got, want) {
					t.Fatalf("panic events = %v, want %v", got, want)
				}
				if len(recorder.recorded) != 1 || recorder.recorded[0].MessageID != "session-user-o0" {
					t.Fatalf("panic recorded failure = %+v", recorder.recorded)
				}
				// Verify queue is closed after panic.
				if r := postSteer(t, handler, `{"input":"after"}`); r.Code != http.StatusNotFound {
					t.Fatalf("steer after panic = %d, want 404", r.Code)
				}
			})
		}
	})

	t.Run("profile_message shares executor notifications without inheriting caller token", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		runner := runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			if options.ClientMessageID != "" {
				t.Errorf("profile_message inherited ClientMessageID = %q", options.ClientMessageID)
			}
			options.OnInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 5, HasMessage: true, Items: 1})
			close(started)
			<-ctx.Done()
			return session.RunResult{}, ctx.Err()
		})
		handler := testHandler(t, &fakeResolver{resolved: ResolvedSession{Reference: "canonical-prof", Profile: "dev", Runner: runner}}, Config{
			APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 2,
		})
		defer handler.Close()
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()

		profileRun, err := handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
			Reference: "canonical-prof", Profile: "dev", Caller: "main", Message: "from caller",
		})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		profileRun.Stop()
		<-profileRun.Done()

		attachReq := httptest.NewRequest(http.MethodGet, "/api/sessions/canonical-prof/run/stream?profile=dev", nil)
		attachReq.Header.Set("Authorization", "Bearer "+testAPIToken)
		attachResp := httptest.NewRecorder()
		handler.ServeHTTP(attachResp, attachReq)
		events := parseEvents(t, attachResp.Body.String())
		if got, want := eventNames(events), []string{"run", "input", "steer_state", "error", "done"}; !equalStrings(got, want) {
			t.Fatalf("profile_message terminal events = %v, want %v", got, want)
		}
		inMap := decodeEventMap(t, events[1])
		if inMap["turn_id"] != profileRun.TurnID() || inMap["message_id"] != "session-user-o5" {
			t.Fatalf("profile_message input = %v", inMap)
		}
		if _, hasTok := inMap["client_message_id"]; hasTok {
			t.Fatalf("profile_message input unexpectedly had client_message_id: %v", inMap)
		}
	})
}

func TestBoundedNotificationReplaySlots(t *testing.T) {
	handler := testHandler(t, &fakeResolver{}, Config{
		APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 1 << 20, RunStateRetention: time.Minute, SteerMaxPending: 4,
	})
	defer handler.Close()

	run, err := handler.runs.begin("canonical-bounded\x00", "web-bounded")
	if err != nil {
		t.Fatal(err)
	}
	run.clientMessageID = "init-tok"
	run.publishInputAccepted(session.PersistedInput{SessionTurn: 1, MessageOffset: 0, HasMessage: true, Items: 1}, nil)

	const total = 60
	largeBody := strings.Repeat("Z", 8192)
	for i := 1; i <= total; i++ {
		item := fmt.Sprintf(`{"type":"message","role":"user","content":"msg-%02d-%s"}`, i, largeBody)
		run.publishSteerStored(session.SteerStored{
			ClientMessageID: fmt.Sprintf("tok-%02d", i),
			Sequence:        uint64(i),
			Result:          transcript.InputAppendResult{HasMessage: true, MessageOffset: int64(i * 100)},
			Items:           [][]byte{[]byte(item)},
		}, nil)
	}
	run.finalizeSteerState(nil)
	run.finish("completed", failureEvents("unused"))

	run.mu.Lock()
	inEv := run.inputAcceptedEvent
	stEv := run.steerStateEvent
	stSnap := run.steerState
	term := append([]streamEvent(nil), run.terminal...)
	latest := run.latest
	run.mu.Unlock()

	if inEv == nil || len(inEv.frame) > 256 {
		t.Fatalf("inputAcceptedEvent size = %v, want bounded <= 256", inEv)
	}
	if stEv == nil || len(stEv.frame) > 256 {
		t.Fatalf("steerStateEvent size = %d, want bounded <= 256: %s", len(stEv.frame), stEv.frame)
	}
	if strings.Contains(string(stEv.frame), largeBody) || strings.Contains(string(stEv.frame), "tok-01") || strings.Contains(string(stEv.frame), "tok-59") {
		t.Fatalf("steerStateEvent retained prior payloads/tokens: %s", stEv.frame)
	}
	if stSnap == nil || stSnap.PersistedThrough != total || !stSnap.Closed || stSnap.Last == nil || stSnap.Last.ClientMessageID != "tok-60" {
		t.Fatalf("steerState snapshot = %+v", stSnap)
	}
	if latest != nil {
		t.Fatalf("r.latest polluted by notifications: %+v", latest)
	}
	for _, ev := range term {
		if ev.name == "input" || ev.name == "steer_state" || ev.name == "steer_dropped" {
			t.Fatalf("terminal slice polluted with %q", ev.name)
		}
	}
	if !reflect.DeepEqual(eventNames(parseEvents(t, string(stEv.frame))), []string{"steer_state"}) {
		t.Fatalf("unexpected steerStateEvent frame: %s", stEv.frame)
	}
}

func TestPreLaunchProfileRunClosesSteerAndFinalizesState(t *testing.T) {
	pngDataURL := `data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==`
	wantBeforeErr := errors.New("before run refused")
	wantConfineErr := errors.New("confine refused")

	cases := []struct {
		name       string
		steerLimit int
		sendSteer  bool
		failPhase  string
		wantErr    error
		wantPanic  string
	}{
		{
			name:       "BeforeRun error with queued steer",
			steerLimit: 4,
			sendSteer:  true,
			failPhase:  "before_err",
			wantErr:    wantBeforeErr,
		},
		{
			name:       "BeforeRun panic with queued steer",
			steerLimit: 4,
			sendSteer:  true,
			failPhase:  "before_panic",
			wantPanic:  "before run failed",
		},
		{
			name:       "Confine error with queued steer",
			steerLimit: 4,
			sendSteer:  true,
			failPhase:  "confine_err",
			wantErr:    wantConfineErr,
		},
		{
			name:       "BeforeRun error with steering enabled and no queued input",
			steerLimit: 4,
			sendSteer:  false,
			failPhase:  "before_err",
			wantErr:    wantBeforeErr,
		},
		{
			name:       "BeforeRun error with steering disabled",
			steerLimit: 0,
			sendSteer:  false,
			failPhase:  "before_err",
			wantErr:    wantBeforeErr,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var runnerCalled atomic.Bool
			started := make(chan struct{}, 4)
			releaseRunner := make(chan struct{})
			var releaseRunnerOnce sync.Once
			closeRunnerRelease := func() { releaseRunnerOnce.Do(func() { close(releaseRunner) }) }
			inputs := make(chan string, 4)

			runner := runnerFunc(func(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				runnerCalled.Store(true)
				inputs <- string(input)
				started <- struct{}{}
				select {
				case <-releaseRunner:
				case <-ctx.Done():
					return session.RunResult{}, ctx.Err()
				}
				event := json.RawMessage(`{"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}}`)
				if options.OnResponseCommitted != nil {
					options.OnResponseCommitted(event, transcript.CommitResult{})
				}
				return session.RunResult{TurnID: options.TurnID, Event: event}, nil
			})

			f := &profileRunFixture{
				started:  started,
				release:  releaseRunner,
				inputs:   inputs,
				mutation: &fakeMutation{},
			}
			f.resolver = &transcriptLockedResolver{
				fakeMaintenanceResolver: &fakeMaintenanceResolver{
					fakeResolver: &fakeResolver{resolved: ResolvedSession{Reference: "canonical", Profile: "dev", Runner: runner}},
					mutation:     f.mutation,
				},
				transcript: make(chan struct{}, 1),
				waiting:    make(chan struct{}, 1),
			}
			f.handler = testHandler(t, f.resolver, Config{
				APIToken:             testAPIToken,
				MaxBodyBytes:         8192,
				SSEMaxBufferedBytes:  1 << 20,
				RunStateRetention:    time.Minute,
				SteerMaxPending:      tc.steerLimit,
				MaxRequestImages:     1,
				MaxRequestImageBytes: 4096,
			})
			t.Cleanup(f.handler.Close)
			t.Cleanup(closeRunnerRelease)

			recorder := newOnEndRecorder(t, f)
			entered := make(chan struct{})
			releaseCallback := make(chan struct{})
			var releaseCallbackOnce sync.Once
			unblockCallback := func() { releaseCallbackOnce.Do(func() { close(releaseCallback) }) }
			startDone := make(chan struct{})
			t.Cleanup(func() {
				unblockCallback()
				<-startDone
			})

			req := ProfileRunRequest{
				Reference: "canonical",
				Profile:   "dev",
				Caller:    "caller-pre",
				Message:   "hello",
				OnEnd:     recorder.hook,
			}
			if tc.failPhase == "confine_err" {
				req.Confine = func(RunSession) (RunSession, error) {
					close(entered)
					<-releaseCallback
					return nil, tc.wantErr
				}
			} else {
				req.BeforeRun = func(context.Context) error {
					close(entered)
					<-releaseCallback
					if tc.failPhase == "before_panic" {
						panic(tc.wantPanic)
					}
					return tc.wantErr
				}
			}

			var gotRun *ProfileRun
			var gotErr error
			var gotPanic any
			go func() {
				defer close(startDone)
				defer func() {
					if r := recover(); r != nil {
						gotPanic = r
					}
				}()
				gotRun, gotErr = f.handler.ProfileRuns().StartProfileRun(context.Background(), req)
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("start callback did not enter")
			}

			run := f.handler.runs.current(f.handler.runKey(ResolvedSession{Reference: "canonical", Profile: "dev"}))
			if run == nil || run.state() != "running" {
				t.Fatalf("registered run = %v, want running", run)
			}
			liveQueue := run.subscribe()
			defer run.detach(liveQueue)

			if tc.sendSteer {
				steerBody := fmt.Sprintf(`{"input":[{"type":"text","text":"queued-pre"},{"type":"image","data":%q}],"client_message_id":"tok-pre"}`, pngDataURL)
				steerReq := httptest.NewRequest(http.MethodPost, "/api/sessions/canonical/run/steer?profile=dev", strings.NewReader(steerBody))
				steerReq.Header.Set("Authorization", "Bearer "+testAPIToken)
				steerResp := httptest.NewRecorder()
				f.handler.ServeHTTP(steerResp, steerReq)
				if steerResp.Code != http.StatusAccepted {
					t.Fatalf("steer status = %d body=%s, want 202", steerResp.Code, steerResp.Body.String())
				}
				var accepted struct {
					Steer map[string]any `json:"steer"`
				}
				if err := json.Unmarshal(steerResp.Body.Bytes(), &accepted); err != nil {
					t.Fatalf("decode steer 202 body %s: %v", steerResp.Body.String(), err)
				}
				if accepted.Steer["turn_id"] != run.turnID || accepted.Steer["pending"] != float64(1) || accepted.Steer["sequence"] != float64(1) {
					t.Fatalf("steer 202 payload = %v, want turn_id=%q pending=1 sequence=1", accepted.Steer, run.turnID)
				}
			} else if tc.steerLimit == 0 {
				steerReq := httptest.NewRequest(http.MethodPost, "/api/sessions/canonical/run/steer?profile=dev", strings.NewReader(`{"input":"blocked"}`))
				steerReq.Header.Set("Authorization", "Bearer "+testAPIToken)
				steerResp := httptest.NewRecorder()
				f.handler.ServeHTTP(steerResp, steerReq)
				if steerResp.Code != http.StatusConflict {
					t.Fatalf("steer when disabled = %d body=%s, want 409", steerResp.Code, steerResp.Body.String())
				}
			}

			unblockCallback()
			select {
			case <-startDone:
			case <-time.After(5 * time.Second):
				t.Fatal("StartProfileRun did not return after callback release")
			}

			if tc.wantPanic != "" {
				if gotPanic != tc.wantPanic {
					t.Fatalf("panic = %v, want %q", gotPanic, tc.wantPanic)
				}
				if gotRun != nil || gotErr != nil {
					t.Fatalf("panicking start returned (%v, %v), want nil", gotRun, gotErr)
				}
			} else {
				if gotPanic != nil {
					t.Fatalf("unexpected panic: %v", gotPanic)
				}
				if !errors.Is(gotErr, tc.wantErr) || gotRun != nil {
					t.Fatalf("StartProfileRun = (%v, %v), want (nil, %v)", gotRun, gotErr, tc.wantErr)
				}
			}

			if runnerCalled.Load() || len(inputs) != 0 {
				t.Fatalf("runner was invoked unexpectedly: called=%v inputs=%d", runnerCalled.Load(), len(inputs))
			}
			recorder.awaitOnEnd(t, "failed")
			if _, ok := f.handler.ProfileRuns().RunningProfileRunCaller("canonical", "dev"); ok {
				t.Fatal("failed pre-launch run is still reported running")
			}
			if status := f.handler.runs.SessionRuns("canonical", "").ByProfile["dev"].Status; status != "failed" {
				t.Fatalf("run status = %q, want failed", status)
			}

			liveEvents := drainQueue(liveQueue)
			switch {
			case tc.steerLimit > 0 && tc.sendSteer:
				if got, want := pendingEventNames(liveEvents), "run,steer_dropped,steer_state,error,done"; got != want {
					t.Fatalf("live events = %s, want %s", got, want)
				}
				dropBody := decodeStreamEventMap(t, liveEvents[1])
				if dropBody["turn_id"] != run.turnID {
					t.Fatalf("steer_dropped turn_id = %v, want %q", dropBody["turn_id"], run.turnID)
				}
				inputsRaw, ok := dropBody["inputs"].([]any)
				if !ok || len(inputsRaw) != 1 {
					t.Fatalf("steer_dropped inputs = %v, want 1 item", dropBody["inputs"])
				}
				if strings.Contains(string(liveEvents[1].frame), "iVBORw0KGgo") || strings.Contains(fmt.Sprint(inputsRaw), "iVBORw0KGgo") {
					t.Fatal("raw base64 image data leaked in pre-launch steer_dropped")
				}
				msgsRaw, ok := dropBody["messages"].([]any)
				if !ok || len(msgsRaw) != 1 {
					t.Fatalf("steer_dropped messages = %v, want 1 descriptor", dropBody["messages"])
				}
				desc := msgsRaw[0].(map[string]any)
				if desc["client_message_id"] != "tok-pre" || desc["sequence"] != float64(1) || desc["write_failed"] != false {
					t.Fatalf("drop descriptor = %v", desc)
				}
				if _, hasInput := desc["input"]; hasInput {
					t.Fatalf("drop descriptor unexpectedly carried input: %v", desc)
				}
				stateBody := decodeStreamEventMap(t, liveEvents[2])
				assertMapKeys(t, stateBody, "turn_id", "persisted_through", "closed")
				if stateBody["turn_id"] != run.turnID || stateBody["persisted_through"] != float64(0) || stateBody["closed"] != true {
					t.Fatalf("live steer_state = %v", stateBody)
				}
			case tc.steerLimit > 0:
				if got, want := pendingEventNames(liveEvents), "run,steer_state,error,done"; got != want {
					t.Fatalf("live events = %s, want %s", got, want)
				}
				stateBody := decodeStreamEventMap(t, liveEvents[1])
				assertMapKeys(t, stateBody, "turn_id", "persisted_through", "closed")
				if stateBody["turn_id"] != run.turnID || stateBody["persisted_through"] != float64(0) || stateBody["closed"] != true {
					t.Fatalf("live steer_state = %v", stateBody)
				}
			default:
				if got, want := pendingEventNames(liveEvents), "run,error,done"; got != want {
					t.Fatalf("live events = %s, want %s", got, want)
				}
			}

			replayReq := httptest.NewRequest(http.MethodGet, "/api/sessions/canonical/run/stream?profile=dev", nil)
			replayReq.Header.Set("Authorization", "Bearer "+testAPIToken)
			replayResp := httptest.NewRecorder()
			f.handler.ServeHTTP(replayResp, replayReq)
			replayEvents := parseEvents(t, replayResp.Body.String())
			if tc.steerLimit > 0 {
				if got, want := eventNames(replayEvents), []string{"run", "steer_state", "error", "done"}; !equalStrings(got, want) {
					t.Fatalf("replay events = %v, want %v", got, want)
				}
				replayState := decodeEventMap(t, replayEvents[1])
				assertMapKeys(t, replayState, "turn_id", "persisted_through", "closed")
				if replayState["turn_id"] != run.turnID || replayState["persisted_through"] != float64(0) || replayState["closed"] != true {
					t.Fatalf("replay steer_state = %v", replayState)
				}
			} else {
				if got, want := eventNames(replayEvents), []string{"run", "error", "done"}; !equalStrings(got, want) {
					t.Fatalf("replay events = %v, want %v", got, want)
				}
			}

			if _, err := run.steer.PushMessage(json.RawMessage(`"after-close"`), "tok-after"); !errors.Is(err, session.ErrSteerClosed) {
				t.Fatalf("direct PushMessage after cleanup = %v, want ErrSteerClosed", err)
			}
			if remaining := run.steer.CloseMessages(); len(remaining) != 0 {
				t.Fatalf("CloseMessages after cleanup returned %d remaining entries, want 0", len(remaining))
			}

			next, err := f.handler.ProfileRuns().StartProfileRun(context.Background(), ProfileRunRequest{
				Reference: "canonical",
				Profile:   "dev",
				Caller:    "caller-next",
				Message:   "again",
			})
			if err != nil {
				t.Fatalf("next StartProfileRun after failed pre-launch = %v", err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("next profile run did not start")
			}
			if got := <-inputs; got != `"again"` {
				t.Fatalf("next runner input = %s, want %q", got, `"again"`)
			}
			closeRunnerRelease()
			awaitProfileRunDone(t, next)
			if next.Status() != "completed" {
				t.Fatalf("next run status = %q, want completed", next.Status())
			}
		})
	}
}
