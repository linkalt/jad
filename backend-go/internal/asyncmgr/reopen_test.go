package asyncmgr

import (
	"errors"
	"testing"
)

// registerQueued registers a queued handle of the fake kind, as a profile_message call that waits
// for a busy target does.
func (f *fixture) registerQueued(t *testing.T, owner, id string) {
	t.Helper()
	if err := f.m.Register(Registration{ID: id, Owner: owner, Kind: "fake", Label: "job " + id, Queued: true}); err != nil {
		t.Fatalf("Register(%s) error = %v", id, err)
	}
}

// requireReopened checks a reopened handle: queued, no result, read, live in the counts, and its
// record says so as this server's.
func requireReopened(t *testing.T, f *fixture, owner, id string) {
	t.Helper()
	e, err := f.m.Status(owner, id)
	if err != nil || e.State != StateQueued || e.OK || e.Reason != "" || e.Code != "" || e.Summary != "" {
		t.Fatalf("reopened handle = %+v, %v", e, err)
	}
	if counts := f.m.Counts(owner); counts.Active != 1 || counts.Unread != 0 {
		t.Fatalf("counts = %+v, want one live handle and no unread signal", counts)
	}
	rec, err := f.m.readRecord(id)
	if err != nil || rec.State != StateQueued || rec.Reason != "" || !rec.EndedAt.IsZero() || rec.Unread || rec.Server == nil || *rec.Server != f.opts.Server {
		t.Fatalf("reopened record = %+v, %v", rec, err)
	}
}

// A queued handle that a crash left (lost, backend_restarted) is reopened: queued again, unread
// no more, and it then runs and ends as a new handle does. Recover alone still leaves it lost.
func TestReopenRecoveredQueuedReopensAHandleACrashLost(t *testing.T) {
	f := newFixture(t, nil)
	f.registerQueued(t, "s1", "q1")
	f.abandon()
	f.open(t)
	if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
		t.Fatalf("after the restart = %+v, %v; want lost", e, err)
	}
	if counts := f.m.Counts("s1"); counts.Unread != 1 {
		t.Fatalf("counts = %+v, want the lost signal unread", counts)
	}
	if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
		t.Fatal(err)
	}
	requireReopened(t, f, "s1", "q1")
	f.m.MarkRunning("q1")
	f.finish(t, "q1", Result{State: StateDone, OK: true, Summary: "answer"})
	if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateDone || !e.OK || e.Summary != "answer" {
		t.Fatalf("after its end = %+v, %v", e, err)
	}
	if counts := f.m.Counts("s1"); counts.Active != 0 || counts.Unread != 1 {
		t.Fatalf("counts = %+v, want the answer unread", counts)
	}
	// Its end is its own now: it is not reopened again.
	if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); !errors.Is(err, ErrNotReopenable) {
		t.Fatalf("reopen of an answered handle = %v", err)
	}
	// The index agrees with the records: a restart that finds it reads the answer.
	f.m.Close()
	f.open(t)
	if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateDone {
		t.Fatalf("after another restart = %+v, %v", e, err)
	}
}

// A queued handle the server's close ended (lost when its driver did not report, stopped when it
// did, both with server_shutdown) is reopened after the restart, also once its signal was read.
func TestReopenRecoveredQueuedReopensAHandleTheServersCloseEnded(t *testing.T) {
	t.Run("lost", func(t *testing.T) {
		f := newFixture(t, nil)
		f.opts.StopWait = 0
		f.m.Close()
		f.open(t)
		f.registerQueued(t, "s1", "q1")
		f.m.Close()
		f.open(t)
		if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateLost || e.Reason != ReasonShutdown {
			t.Fatalf("after the close = %+v, %v", e, err)
		}
		if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
			t.Fatal(err)
		}
		requireReopened(t, f, "s1", "q1")
	})
	t.Run("stopped, read", func(t *testing.T) {
		f := newFixture(t, nil)
		f.registerQueued(t, "s1", "q1")
		f.driver.autoComplete = true
		f.m.Close()
		f.open(t)
		if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateStopped || e.Reason != ReasonShutdown {
			t.Fatalf("after the close = %+v, %v", e, err)
		}
		// A read signal leaves a compact row: the reason is read from the record.
		f.m.MarkRead("s1", "q1")
		if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
			t.Fatal(err)
		}
		requireReopened(t, f, "s1", "q1")
	})
}

// Every handle that did not end by a restart or a close, or is not the caller's, stays as it is.
func TestReopenRecoveredQueuedRefusesEveryOtherHandle(t *testing.T) {
	f := newFixture(t, nil)
	for _, id := range []string{"lost", "done", "failed", "user", "live"} {
		f.registerQueued(t, "s1", id)
	}
	f.finish(t, "done", Result{})
	f.finish(t, "failed", Result{State: StateFailed, Reason: "boom"})
	f.finish(t, "user", Result{State: StateStopped, Reason: "user"})
	f.finish(t, "lost", Result{State: StateLost, Reason: ReasonRestarted})
	for name, c := range map[string]struct {
		id, owner string
		kind      Kind
		want      error
	}{
		"unknown":       {"nope", "s1", "fake", ErrUnknownHandle},
		"another owner": {"lost", "s2", "fake", ErrNotReopenable},
		"another kind":  {"lost", "s1", "other", ErrNotReopenable},
		"answered":      {"done", "s1", "fake", ErrNotReopenable},
		"failed":        {"failed", "s1", "fake", ErrNotReopenable},
		"user stop":     {"user", "s1", "fake", ErrNotReopenable},
		"live":          {"live", "s1", "fake", ErrNotReopenable},
	} {
		if err := f.m.ReopenRecoveredQueued(c.id, c.owner, c.kind); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	if e, err := f.m.Status("s1", "user"); err != nil || e.State != StateStopped || e.Reason != "user" {
		t.Fatalf("a refused handle changed: %+v, %v", e, err)
	}
	f.m.Close()
	if err := f.m.ReopenRecoveredQueued("lost", "s1", "fake"); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed manager: err = %v", err)
	}
}

// A queued handle another running server owns is that server's: it is refused as foreign.
func TestReopenRecoveredQueuedRefusesAForeignLiveHandle(t *testing.T) {
	f := newFixture(t, nil)
	f.registerQueued(t, "s1", "theirs")
	f.abandon()
	f.opts.Server = ServerID{PID: 200, Start: 2}
	f.opts.ServerAlive = func(id ServerID) bool { return id.PID == 100 }
	f.open(t)
	if err := f.m.ReopenRecoveredQueued("theirs", "s1", "fake"); !errors.Is(err, ErrForeignHandle) {
		t.Fatalf("err = %v, want ErrForeignHandle", err)
	}
	if e, err := f.m.Status("s1", "theirs"); err != nil || e.State != StateQueued {
		t.Fatalf("the foreign handle changed: %+v, %v", e, err)
	}
}
