package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

const deliveryCompleted = `{"type":"response.completed","response":{"id":"resp-1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}`

type deliveryCall struct {
	turnID string
	at     time.Time
}

// deliveryRunner is a run session that can also keep the delivery fact, like the bound runner.
type deliveryRunner struct {
	run    func(context.Context, json.RawMessage, session.RunOptions) (session.RunResult, error)
	record func(turnID string, at time.Time) (transcript.DeliveryResult, error)

	mu    sync.Mutex
	calls []deliveryCall
}

func (r *deliveryRunner) Run(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
	return r.run(ctx, input, options)
}

func (r *deliveryRunner) RecordDelivery(turnID string, at time.Time) (transcript.DeliveryResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, deliveryCall{turnID: turnID, at: at})
	r.mu.Unlock()
	if r.record != nil {
		return r.record(turnID, at)
	}
	return transcript.DeliveryResult{Record: transcript.DeliveryRecord{TurnID: turnID, DeliveredAt: at.UTC()}, Visible: true}, nil
}

func (r *deliveryRunner) recorded() []deliveryCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]deliveryCall(nil), r.calls...)
}

// succeed is a runner result a whole successful turn produces.
func succeed(options session.RunOptions) (session.RunResult, error) {
	return session.RunResult{TurnID: options.TurnID, Event: json.RawMessage(deliveryCompleted), Commit: transcript.CommitResult{LineHash: "hash"}}, nil
}

func newDeliveryHandler(t *testing.T) (*Handler, *syncBuffer) {
	t.Helper()
	return newDeliveryHandlerWithInterval(t, time.Minute)
}

func newDeliveryHandlerWithInterval(t *testing.T, interval time.Duration) (*Handler, *syncBuffer) {
	t.Helper()
	logger, output := capturedLogger(-4)
	handler, err := NewHandler(Config{
		ShutdownTimeout: 50 * time.Millisecond,
		Logger:          logger, APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096,
		RunStateRetention: time.Minute, ToolStreamInterval: interval, MaxPageTurns: 50,
	}, &fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handler.Close)
	return handler, output
}

// frameMessages decodes the message of every ui.message and completed frame.
func frameMessages(t *testing.T, events []streamEvent) map[string][]webui.Message {
	t.Helper()
	messages := map[string][]webui.Message{}
	for _, event := range events {
		if event.name != "ui.message" && event.name != "completed" {
			continue
		}
		for _, parsed := range parseEvents(t, string(event.frame)) {
			var payload struct {
				Message webui.Message `json:"message"`
			}
			if err := json.Unmarshal(parsed.data, &payload); err != nil {
				t.Fatal(err)
			}
			messages[event.name] = append(messages[event.name], payload.Message)
		}
	}
	return messages
}

// attach returns every frame a client that subscribes now receives.
func attach(t *testing.T, run *activeRun) []streamEvent {
	t.Helper()
	queue := run.subscribe()
	defer run.detach(queue)
	var events []streamEvent
	for {
		event, ok := nextRunTestEvent(t, queue, 50*time.Millisecond)
		if !ok {
			return events
		}
		events = append(events, event)
	}
}

func deliveredAts(t *testing.T, events []streamEvent) []string {
	t.Helper()
	var all []string
	for _, messages := range frameMessages(t, events) {
		for _, message := range messages {
			if message.DeliveredAt != "" {
				all = append(all, message.DeliveredAt)
			}
		}
	}
	return all
}

func TestDeliveryIsRecordedOnlyWhenTheWholeTurnSucceeds(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	committed := make(chan struct{})
	release := make(chan struct{})
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		options.OnResponseCommitted(json.RawMessage(deliveryCompleted), transcript.CommitResult{LineHash: "first"})
		close(committed)
		<-release
		return succeed(options)
	}}
	run, err := handler.runs.begin("session-1\x00dev", "turn-7")
	if err != nil {
		t.Fatal(err)
	}
	queue := run.subscribe()
	defer run.detach(queue)
	finished := make(chan struct{})
	go func() {
		handler.executeRun(run, runner, json.RawMessage(`"input"`))
		close(finished)
	}()
	<-committed
	// A response was committed but the turn goes on: there is no record, and no frame
	// carries a delivery time.
	if calls := runner.recorded(); len(calls) != 0 {
		t.Fatalf("the delivery was recorded after one committed response: %+v", calls)
	}
	var before []streamEvent
	for {
		event, ok := nextRunTestEvent(t, queue, 50*time.Millisecond)
		if !ok {
			break
		}
		before = append(before, event)
	}
	for _, event := range before {
		if strings.Contains(string(event.frame), "deliveredAt") {
			t.Fatalf("a frame before the end of the turn carries a delivery time: %s", event.frame)
		}
	}
	startedBeforeEnd := time.Now()
	close(release)
	<-finished
	if run.state() != "completed" {
		t.Fatalf("run status = %q, want completed", run.state())
	}
	calls := runner.recorded()
	if len(calls) != 1 || calls[0].turnID != "turn-7" || calls[0].at.Before(startedBeforeEnd) {
		t.Fatalf("calls = %+v, want one record for turn-7 made after the turn went on", calls)
	}
	want := transcript.FormatDeliveredAt(calls[0].at)

	// The original stream and a client that attaches afterwards get the same time in both
	// terminal frames.
	var live []streamEvent
	for {
		event, ok := nextRunTestEvent(t, queue, 50*time.Millisecond)
		if !ok {
			break
		}
		live = append(live, event)
	}
	for name, events := range map[string][]streamEvent{"live": live, "attached": attach(t, run)} {
		messages := frameMessages(t, events)
		completed := messages["completed"]
		if len(completed) != 1 || completed[0].DeliveredAt != want {
			t.Fatalf("%s completed = %+v, want deliveredAt %s", name, completed, want)
		}
		last := messages["ui.message"][len(messages["ui.message"])-1]
		if last.DeliveredAt != want || last.Status != "complete" {
			t.Fatalf("%s final ui.message = %+v, want deliveredAt %s", name, last, want)
		}
		if completed[0].Timestamp == want || completed[0].Timestamp == "" {
			t.Fatalf("%s the start-time timestamp %q must stay apart from the delivery time", name, completed[0].Timestamp)
		}
	}
}

func TestDeliveryTimeIsCapturedAtTheEndNotAtTheStart(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		time.Sleep(15 * time.Millisecond)
		return succeed(options)
	}}
	run, err := handler.runs.begin("session-1\x00dev", "turn-7")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	calls := runner.recorded()
	if len(calls) != 1 || calls[0].at.Sub(started) < 15*time.Millisecond {
		t.Fatalf("calls = %+v, want a time taken after the runner returned", calls)
	}
}

func TestNoDeliveryForAFailedOrStoppedTurnAfterACommit(t *testing.T) {
	t.Run("failure", func(t *testing.T) {
		handler, _ := newDeliveryHandler(t)
		runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			options.OnResponseCommitted(json.RawMessage(deliveryCompleted), transcript.CommitResult{LineHash: "first"})
			return session.RunResult{}, errors.New("tool round failed")
		}}
		run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
		handler.executeRun(run, runner, json.RawMessage(`"input"`))
		if run.state() != "failed" || len(runner.recorded()) != 0 || len(deliveredAts(t, attach(t, run))) != 0 {
			t.Fatalf("status %q, calls %+v: a failed turn must carry no delivery", run.state(), runner.recorded())
		}
	})
	t.Run("stop", func(t *testing.T) {
		handler, _ := newDeliveryHandler(t)
		committed := make(chan struct{})
		runner := &deliveryRunner{run: func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
			options.OnResponseCommitted(json.RawMessage(deliveryCompleted), transcript.CommitResult{LineHash: "first"})
			close(committed)
			<-ctx.Done()
			return session.RunResult{}, ctx.Err()
		}}
		run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
		finished := make(chan struct{})
		go func() {
			handler.executeRun(run, runner, json.RawMessage(`"input"`))
			close(finished)
		}()
		<-committed
		if stop := run.stop(); !stop.Stopped {
			t.Fatalf("stop = %+v, want stopped", stop)
		}
		<-finished
		if run.state() != "aborted" || len(runner.recorded()) != 0 || len(deliveredAts(t, attach(t, run))) != 0 {
			t.Fatalf("status %q, calls %+v: a stopped turn must carry no delivery", run.state(), runner.recorded())
		}
	})
}

func TestNoDeliveryForAResultThatIsNotAFinishedAnswer(t *testing.T) {
	cases := map[string]func(*session.RunResult){
		"another turn":            func(r *session.RunResult) { r.TurnID = "other-turn" },
		"no turn":                 func(r *session.RunResult) { r.TurnID = "" },
		"no commit":               func(r *session.RunResult) { r.Commit = transcript.CommitResult{} },
		"declined draft":          func(r *session.RunResult) { r.Declined = true },
		"incomplete response":     func(r *session.RunResult) { r.Event = incompleteEvent("incomplete") },
		"failed response":         func(r *session.RunResult) { r.Event = incompleteEvent("failed") },
		"cancelled response":      func(r *session.RunResult) { r.Event = incompleteEvent("cancelled") },
		"not a completed event":   func(r *session.RunResult) { r.Event = json.RawMessage(`{"type":"response.failed"}`) },
		"event that is not JSON":  func(r *session.RunResult) { r.Event = json.RawMessage(`nope`) },
		"empty event":             func(r *session.RunResult) { r.Event = nil },
		"unknown response status": func(r *session.RunResult) { r.Event = incompleteEvent("queued") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			handler, _ := newDeliveryHandler(t)
			runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				result, _ := succeed(options)
				mutate(&result)
				return result, nil
			}}
			run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
			handler.executeRun(run, runner, json.RawMessage(`"input"`))
			if run.state() != "completed" {
				t.Fatalf("status = %q: the existing outcome of the run must not change", run.state())
			}
			if calls := runner.recorded(); len(calls) != 0 {
				t.Fatalf("a delivery was recorded for %s: %+v", name, calls)
			}
			if got := deliveredAts(t, attach(t, run)); len(got) != 0 {
				t.Fatalf("frames carry a delivery time for %s: %v", name, got)
			}
		})
	}
	for name, event := range map[string]string{"no status": `{"type":"response.completed","response":{"id":"r"}}`, "completed status": deliveryCompleted} {
		t.Run("eligible with "+name, func(t *testing.T) {
			handler, _ := newDeliveryHandler(t)
			runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				result, _ := succeed(options)
				result.Event = json.RawMessage(event)
				return result, nil
			}}
			run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
			handler.executeRun(run, runner, json.RawMessage(`"input"`))
			if len(runner.recorded()) != 1 {
				t.Fatalf("calls = %+v, want one record", runner.recorded())
			}
		})
	}
}

func incompleteEvent(status string) json.RawMessage {
	return json.RawMessage(`{"type":"response.completed","response":{"id":"r","status":"` + status + `"}}`)
}

// A runner with no way to keep the fact, as in most tests, keeps the old terminal frames.
func TestNoDeliveryWhenTheRunnerCannotRecord(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		return succeed(options)
	})
	run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	events := attach(t, run)
	if run.state() != "completed" || len(frameMessages(t, events)["completed"]) != 1 {
		t.Fatalf("status %q, want completed with its terminal frames", run.state())
	}
	for _, event := range events {
		if strings.Contains(string(event.frame), "deliveredAt") {
			t.Fatalf("frame carries a delivery time: %s", event.frame)
		}
	}
}

func TestDeliveryStorageOutcomesNeverChangeTheRun(t *testing.T) {
	tests := []struct {
		name      string
		record    func(string, time.Time) (transcript.DeliveryResult, error)
		wantProof bool
		wantLog   string
		wantTime  func(proposed time.Time) string
	}{
		{
			name: "write fails before publication",
			record: func(string, time.Time) (transcript.DeliveryResult, error) {
				return transcript.DeliveryResult{}, errors.New("disk full")
			},
			wantLog: "failed to record turn delivery",
		},
		{
			name:    "nothing recorded and no error (no UI hints)",
			record:  func(string, time.Time) (transcript.DeliveryResult, error) { return transcript.DeliveryResult{}, nil },
			wantLog: "",
		},
		{
			name: "published, directory sync failed afterwards",
			record: func(turnID string, proposed time.Time) (transcript.DeliveryResult, error) {
				return transcript.DeliveryResult{Record: transcript.DeliveryRecord{TurnID: turnID, DeliveredAt: proposed.UTC()}, Visible: true}, errors.New("sync failed")
			},
			wantProof: true,
			wantLog:   "failed to record turn delivery",
			wantTime:  func(proposed time.Time) string { return transcript.FormatDeliveredAt(proposed) },
		},
		{
			name: "already recorded with an earlier time",
			record: func(turnID string, _ time.Time) (transcript.DeliveryResult, error) {
				earlier := time.Date(2020, 1, 2, 3, 4, 5, 6, time.UTC)
				return transcript.DeliveryResult{Record: transcript.DeliveryRecord{TurnID: turnID, DeliveredAt: earlier}, Visible: true, AlreadyRecorded: true}, nil
			},
			wantProof: true,
			wantTime:  func(time.Time) string { return "2020-01-02T03:04:05.000000006Z" },
		},
		{
			name:    "recorder panics",
			record:  func(string, time.Time) (transcript.DeliveryResult, error) { panic("boom") },
			wantLog: "delivery recorder panicked",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, output := newDeliveryHandler(t)
			runner := &deliveryRunner{record: test.record, run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				return succeed(options)
			}}
			run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
			handler.executeRun(run, runner, json.RawMessage(`"input"`))
			if run.state() != "completed" {
				t.Fatalf("status = %q, want completed whatever the storage did", run.state())
			}
			events := attach(t, run)
			got := deliveredAts(t, events)
			if !test.wantProof {
				if len(got) != 0 {
					t.Fatalf("frames carry a delivery time without a visible record: %v", got)
				}
			} else {
				want := test.wantTime(runner.recorded()[0].at)
				if len(got) != 2 || got[0] != want || got[1] != want {
					t.Fatalf("deliveredAt = %v, want %s in both terminal frames", got, want)
				}
			}
			if test.wantLog != "" && !strings.Contains(output.String(), test.wantLog) {
				t.Fatalf("log does not mention %q:\n%s", test.wantLog, output.String())
			}
			if len(frameMessages(t, events)["completed"]) != 1 {
				t.Fatal("the terminal frames are missing")
			}
		})
	}
}

// A stop that arrives before the claim wins: the run still ends as it always did, but no
// record is written and no proof is sent.
func TestStopBeforeTheClaimLeavesNoDelivery(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	var run *activeRun
	var stop stopRunResult
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		stop = run.stop()
		return succeed(options)
	}}
	run, _ = handler.runs.begin("session-1\x00dev", "turn-7")
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	if !stop.Stopped {
		t.Fatalf("stop = %+v, want it to win before the claim", stop)
	}
	if len(runner.recorded()) != 0 || len(deliveredAts(t, attach(t, run))) != 0 {
		t.Fatalf("calls %+v: a stop that won must leave no proof", runner.recorded())
	}
}

// A stop that arrives once the record is being written neither cancels the run nor claims to
// have stopped it, and the run keeps its proof. The record is written with no run lock held.
func TestStopAfterTheClaimDoesNotUndoTheDelivery(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	var run *activeRun
	var stop stopRunResult
	var ctxErr error
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		return succeed(options)
	}}
	runner.record = func(turnID string, proposed time.Time) (transcript.DeliveryResult, error) {
		stop = run.stop()
		ctxErr = run.context().Err()
		return transcript.DeliveryResult{Record: transcript.DeliveryRecord{TurnID: turnID, DeliveredAt: proposed.UTC()}, Visible: true}, nil
	}
	run, _ = handler.runs.begin("session-1\x00dev", "turn-7")
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	if stop.Stopped || ctxErr != nil {
		t.Fatalf("stop = %+v, context error = %v: a stop after the claim must not cancel", stop, ctxErr)
	}
	if got := deliveredAts(t, attach(t, run)); len(got) != 2 || got[0] == "" || got[0] != got[1] {
		t.Fatalf("deliveredAt = %v, want the same proof in both frames", got)
	}
	if run.state() != "completed" {
		t.Fatalf("status = %q", run.state())
	}
}

// The proof frames are built before the claim from the validated message: a message that
// cannot be encoded takes no claim, writes no record and keeps the plain frames.
func TestNoDeliveryWhenTheTerminalMessageCannotBeEncoded(t *testing.T) {
	handler, output := newDeliveryHandler(t)
	run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
	runner := &deliveryRunner{}
	message := webUIMessage{ID: "turn-7", Sender: "assistant", Pending: &webui.Interaction{Draft: json.RawMessage("{")}}
	plain := []streamEvent{{name: "done"}}
	logger := handler.logger
	got := recordDelivery(run, runner, session.RunResult{TurnID: "turn-7", Event: json.RawMessage(deliveryCompleted), Commit: transcript.CommitResult{LineHash: "h"}}, message, nil, plain, time.Now(), newMessageStreamEmitter(time.Minute, run.publishMessage), logger)
	if len(got) != 1 || got[0].name != "done" || len(runner.recorded()) != 0 {
		t.Fatalf("frames = %+v, calls = %+v", got, runner.recorded())
	}
	if !strings.Contains(output.String(), "cannot encode the terminal message") {
		t.Fatalf("log does not report the encoding problem:\n%s", output.String())
	}
	if !run.claimCompletion() {
		t.Fatal("a run that never claimed must still be claimable")
	}
}

func TestClaimCompletionIsOnceAndAfterAStopNever(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
	if !run.claimCompletion() || run.claimCompletion() {
		t.Fatal("the claim must be granted exactly once")
	}
	if stop := run.stop(); stop.Stopped {
		t.Fatalf("stop = %+v after the claim", stop)
	}
	other, _ := handler.runs.begin("session-2\x00dev", "turn-8")
	if stop := other.stop(); !stop.Stopped {
		t.Fatalf("stop = %+v, want stopped", stop)
	}
	if other.claimCompletion() {
		t.Fatal("a stopped run must not be claimable")
	}
}

// Text still waiting in the coalescing window is dropped before the record is written: it
// must not publish a streaming snapshot while the record is being stored, after the turn
// was decided successful.
func TestNothingCoalescedPublishesWhileTheDeliveryIsWritten(t *testing.T) {
	handler, _ := newDeliveryHandlerWithInterval(t, 20*time.Millisecond)
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		for _, delta := range []string{"a", "b"} {
			raw := json.RawMessage(`{"type":"response.output_text.delta","delta":"` + delta + `"}`)
			if err := options.OnEvent(responses.Event{Type: "response.output_text.delta", Raw: raw}); err != nil {
				return session.RunResult{}, err
			}
		}
		return succeed(options)
	}}
	// The snapshot "ab" is waiting when the write starts; the window would flush it at once.
	runner.record = func(turnID string, proposed time.Time) (transcript.DeliveryResult, error) {
		time.Sleep(100 * time.Millisecond)
		return transcript.DeliveryResult{Record: transcript.DeliveryRecord{TurnID: turnID, DeliveredAt: proposed.UTC()}, Visible: true}, nil
	}
	run, _ := handler.runs.begin("session-1\x00dev", "turn-7")
	queue := run.subscribe()
	defer run.detach(queue)
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	for {
		event, ok := nextRunTestEvent(t, queue, 50*time.Millisecond)
		if !ok {
			break
		}
		if event.name == "ui.delta" {
			t.Fatalf("a coalesced snapshot was published during the delivery write: %s", event.frame)
		}
	}
	if run.state() != "completed" || len(deliveredAts(t, attach(t, run))) != 2 {
		t.Fatalf("status %q, want a completed run with proof", run.state())
	}
}

// A run with no turn ID has nothing a transcript row could name, so it cannot be proved.
func TestNoDeliveryForARunWithoutATurnID(t *testing.T) {
	handler, _ := newDeliveryHandler(t)
	runner := &deliveryRunner{run: func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		return succeed(options)
	}}
	run, err := handler.runs.begin("session-1\x00dev", "")
	if err != nil {
		t.Fatal(err)
	}
	handler.executeRun(run, runner, json.RawMessage(`"input"`))
	if run.state() != "completed" || len(runner.recorded()) != 0 {
		t.Fatalf("status %q, calls %+v: no turn ID, no record", run.state(), runner.recorded())
	}
}
