package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/interactions"
	"jad/backend-go/internal/tools"
)

// The clear for an answered question can reach the run before the announce of that
// same question; the late announce must not bring the settled question back.
func TestAnswerDeliveredBeforeItsAnnounceLeavesNothingPending(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	announce := make(chan struct{})
	announced := make(chan struct{})
	broker := interactions.NewBroker(func(pending *tools.PendingInteraction, ended *tools.InteractionEnd) {
		if pending != nil {
			close(announced)
			<-announce
		}
		run.setPendingInteraction(pending, ended)
	})
	asked := make(chan struct{})
	go func() {
		_, _ = broker.Request(context.Background(), tools.InteractionIdentity{Tool: "request_draft", ToolCallID: "call-1"}, tools.InteractionQuestion{
			Draft: json.RawMessage(`{"goal":"ship"}`), TimeoutMS: 60_000, MaxTimeoutMS: 60_000,
		})
		close(asked)
	}()
	<-announced
	pending := broker.Pending()
	if pending == nil {
		t.Fatal("broker holds no question")
	}
	if status := broker.Reply(pending.ID, tools.InteractionReply{Decision: tools.InteractionDecline}); status != tools.InteractionStatusAnswered {
		t.Fatalf("reply status = %v", status)
	}
	close(announce)
	<-asked
	run.mu.Lock()
	stale := run.pendingInteraction
	run.mu.Unlock()
	if stale != nil {
		t.Fatalf("settled question was republished as pending: %+v", stale)
	}
}

func TestFinishClearsAQuestionTheBrokerNoLongerHolds(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	queue := run.subscribe()
	run.setPendingInteraction(&tools.PendingInteraction{ID: "q1", Tool: "request_draft", ToolCallID: "call-1"}, nil)
	run.finish("completed", nil)

	run.mu.Lock()
	stuck := run.pendingInteraction
	run.mu.Unlock()
	if stuck != nil {
		t.Fatalf("finished run still holds %+v", stuck)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var last streamEvent
	for {
		event, ok := queue.next(ctx)
		if !ok {
			break
		}
		if event.name == "interaction" {
			last = event
		}
	}
	if last.name == "" || !strings.Contains(string(last.frame), `"pending":null`) {
		t.Fatalf("last interaction frame = %q", last.frame)
	}
}

// The broker notifies outside its lock, so an event for an earlier question can reach
// the run after the next question was announced. It must not change what is shown.

func interactionFrames(t *testing.T, queue *eventQueue) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var frames []string
	for {
		event, ok := queue.next(ctx)
		if !ok {
			return frames
		}
		if event.name == "interaction" {
			frames = append(frames, string(event.frame))
		}
	}
}

func pendingInteractionID(run *activeRun) string {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.pendingInteraction == nil {
		return ""
	}
	return run.pendingInteraction.ID
}

func TestDelayedClearOfAnEarlierQuestionKeepsTheNextOneVisible(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	queue := run.subscribe()
	run.setPendingInteraction(&tools.PendingInteraction{ID: "A", Seq: 1, Tool: "request_draft", ToolCallID: "call-1"}, nil)
	// Broker: A settled (seq 2), then B requested (seq 3); B's announce is applied first.
	run.setPendingInteraction(&tools.PendingInteraction{ID: "B", Seq: 3, Tool: "request_draft", ToolCallID: "call-2"}, nil)
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "A", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 2})

	if got := pendingInteractionID(run); got != "B" {
		t.Fatalf("pending after the delayed clear of A = %q, want B", got)
	}
	frames := interactionFrames(t, queue)
	if len(frames) != 2 {
		t.Fatalf("interaction frames = %d (%q), want the announces of A and B only", len(frames), frames)
	}
	for _, frame := range frames {
		if strings.Contains(frame, `"pending":null`) {
			t.Fatalf("delayed clear of A was published: %q", frame)
		}
	}
	// B's own clear still applies.
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "B", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 4})
	if got := pendingInteractionID(run); got != "" {
		t.Fatalf("pending after B's clear = %q", got)
	}
}

func TestDelayedExtendOfAnEarlierQuestionDoesNotReplaceTheNextOne(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	queue := run.subscribe()
	run.setPendingInteraction(&tools.PendingInteraction{ID: "A", Seq: 1, Tool: "request_draft", ToolCallID: "call-1"}, nil)
	// Broker: A extended (seq 2), A settled (seq 3), B requested (seq 4); B is applied first.
	run.setPendingInteraction(&tools.PendingInteraction{ID: "B", Seq: 4, Tool: "request_draft", ToolCallID: "call-2"}, nil)
	run.setPendingInteraction(&tools.PendingInteraction{ID: "A", Seq: 2, Tool: "request_draft", ToolCallID: "call-1"}, nil)

	if got := pendingInteractionID(run); got != "B" {
		t.Fatalf("pending after the delayed extend of A = %q, want B", got)
	}
	if frames := interactionFrames(t, queue); len(frames) != 2 {
		t.Fatalf("interaction frames = %d (%q), want the announces of A and B only", len(frames), frames)
	}
}

// A delayed announce of a question that already ended must not show it again, even
// when nothing is pending: a newer question of the run was already applied.
func TestDelayedAnnounceOfAnEndedQuestionIsIgnoredWhenNothingIsPending(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	queue := run.subscribe()
	// Broker: A requested (seq 1), A settled (seq 2), B requested (seq 3), B settled (seq 4).
	// B's events are applied first, A's arrive late.
	run.setPendingInteraction(&tools.PendingInteraction{ID: "B", Seq: 3, Tool: "request_draft", ToolCallID: "call-2"}, nil)
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "B", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 4})
	framesBefore := len(interactionFrames(t, queue))
	if framesBefore != 2 {
		t.Fatalf("interaction frames = %d, want the announce and clear of B", framesBefore)
	}

	run.setPendingInteraction(&tools.PendingInteraction{ID: "A", Seq: 1, Tool: "request_draft", ToolCallID: "call-1"}, nil)
	if got := pendingInteractionID(run); got != "" {
		t.Fatalf("pending after the delayed announce of A = %q, want none", got)
	}
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "A", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 2})
	if got := pendingInteractionID(run); got != "" {
		t.Fatalf("pending after the delayed clear of A = %q, want none", got)
	}
	if frames := interactionFrames(t, queue); len(frames) != 0 {
		t.Fatalf("delayed events of the ended question were published: %q", frames)
	}
}

// A clear with Seq 0 (the run-finish clear) must not move the ordering floor.
func TestFinishClearDoesNotRaiseTheInteractionOrderFloor(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	run.setPendingInteraction(&tools.PendingInteraction{ID: "A", Seq: 1, Tool: "request_draft", ToolCallID: "call-1"}, nil)
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "A", Tool: "request_draft", Outcome: tools.InteractionAnswered})
	run.mu.Lock()
	floor := run.newestInteractionSeq
	run.mu.Unlock()
	if floor != 1 {
		t.Fatalf("order floor after a Seq 0 clear = %d, want 1", floor)
	}
}

// A late clear of an old question must not lower the ordering floor, or a late announce
// of a middle question would show an ended question again.
func TestLateClearOfAnOldQuestionDoesNotLowerTheOrderFloor(t *testing.T) {
	run, err := newRunRegistry(time.Minute, 1<<20, 0).begin("session\x00dev", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	// Broker: A (1,2), B (3,4), C (5,6). Only C's events were applied; A's and B's arrive late.
	run.setPendingInteraction(&tools.PendingInteraction{ID: "C", Seq: 5, Tool: "request_draft", ToolCallID: "call-3"}, nil)
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "C", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 6})
	run.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: "A", Tool: "request_draft", Outcome: tools.InteractionAnswered, Seq: 2})
	run.setPendingInteraction(&tools.PendingInteraction{ID: "B", Seq: 3, Tool: "request_draft", ToolCallID: "call-2"}, nil)
	if got := pendingInteractionID(run); got != "" {
		t.Fatalf("pending after the late announce of B = %q, want none", got)
	}
}
