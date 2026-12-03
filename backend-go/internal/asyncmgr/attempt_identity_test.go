package asyncmgr

import (
	"bytes"
	"os"
	"testing"
)

// A reopen puts the same row back to queued as a new attempt (AT-002 D46). A call that authorised
// the earlier attempt and acts after it released mu must leave the new one alone.

// The running record MarkRunning writes after it unlocks is its own attempt's: when the row ended
// and was reopened in place meanwhile, the queued record of the reopen is not overwritten.
func TestMarkRunningDoesNotOverwriteTheRecordOfAReopenedAttempt(t *testing.T) {
	f := newFixture(t, nil)
	f.registerQueued(t, "Alice", "q")
	var reopened []byte
	f.m.beforeRunningWrite = func(id string) {
		f.m.beforeRunningWrite = nil
		f.finish(t, id, Result{State: StateLost, Reason: ReasonShutdown})
		if err := f.m.ReopenRecoveredQueued(id, "Alice", "fake"); err != nil {
			t.Errorf("ReopenRecoveredQueued = %v", err)
			return
		}
		var err error
		if reopened, err = os.ReadFile(f.m.recordPath(id)); err != nil {
			t.Errorf("read record: %v", err)
		}
	}
	f.m.MarkRunning("q")
	if reopened == nil {
		t.Fatal("the hook did not reopen the handle")
	}
	got, err := os.ReadFile(f.m.recordPath("q"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, reopened) {
		t.Fatalf("record after MarkRunning = %s, want the reopen's queued record %s", got, reopened)
	}
	if e, err := f.m.Status("Alice", "q"); err != nil || e.State != StateQueued {
		t.Fatalf("Status = %+v, %v, want the reopened handle still queued", e, err)
	}
}

// A Stop that authorised an ended attempt does not consume the signal of the attempt the same
// row became when it was reopened and ended again: its handle is gone, and the new signal stays
// unread for the next wait.
func TestStopOfAReopenedHandleLeavesTheNextAttemptsSignalUnread(t *testing.T) {
	f := newFixture(t, nil)
	f.registerQueued(t, "Alice", "x")
	f.finish(t, "x", Result{State: StateLost, Reason: ReasonShutdown})
	f.m.beforeConsume = func() {
		f.m.beforeConsume = nil
		if err := f.m.ReopenRecoveredQueued("x", "Alice", "fake"); err != nil {
			t.Errorf("ReopenRecoveredQueued = %v", err)
			return
		}
		f.m.MarkRunning("x")
		f.finish(t, "x", Result{Summary: "second"})
	}
	if _, err := f.m.Stop(background, "Alice", "x", "model"); err != nil {
		t.Fatalf("Stop error = %v", err)
	}
	if f.m.beforeConsume != nil {
		t.Fatal("the consume was never reached")
	}
	if c := f.m.Counts("Alice"); c.Unread != 1 {
		t.Fatalf("Counts(Alice) = %+v, want the second attempt's signal unread", c)
	}
	res, err := f.m.Wait(background, "Alice", nil, 0)
	if err != nil || len(res.Signals) != 1 || res.Signals[0].Summary != "second" {
		t.Fatalf("Wait(Alice) = %+v, %v, want the second attempt's signal", res, err)
	}
	if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 0 {
		t.Fatalf("second Wait(Alice) = %+v, %v, want nothing", res, err)
	}
}
