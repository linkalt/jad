package asyncmgr

import (
	"errors"
	"testing"
	"time"
)

// A reopen writes the index before it returns, also when another writer is inside indexMu: it
// waits for that writer instead of leaving the write to it, which may have read the rows before
// the reopen. A crash right after the return then still finds the handle queued, not the
// compact read row the old index listed.
func TestReopenRecoveredQueuedWaitsForAnIndexWriterAndWritesTheIndex(t *testing.T) {
	f := newFixture(t, nil)
	f.registerQueued(t, "s1", "q1")
	f.abandon()
	f.open(t)
	f.m.MarkRead("s1", "q1")
	f.m.flushIndexNow()
	rows, ok := f.m.readIndex()
	if !ok || len(rows) != 1 || rows[0].State != StateLost || rows[0].Unread {
		t.Fatalf("index before the reopen = %+v, %v; want one read lost row", rows, ok)
	}

	// An index writer is in flight: it holds indexMu and writes what it read earlier.
	f.m.indexMu.Lock()
	done := make(chan error, 1)
	go func() { done <- f.m.ReopenRecoveredQueued("q1", "s1", "fake") }()
	select {
	case err := <-done:
		f.m.indexMu.Unlock()
		t.Fatalf("reopen returned (%v) while an index writer held indexMu", err)
	case <-time.After(100 * time.Millisecond):
	}
	f.m.indexMu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reopen = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reopen did not return once the index writer finished")
	}
	rows, ok = f.m.readIndex()
	if !ok || len(rows) != 1 || rows[0].State != StateQueued {
		t.Fatalf("index after the reopen = %+v, %v; want the queued row", rows, ok)
	}

	// Crash right after: the next start reads the queued record, so the handle is lost again with
	// its signal unread, and can be reopened. The old read row would have hidden it.
	f.abandon()
	f.opts.Server = ServerID{PID: 300, Start: 3}
	f.open(t)
	if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
		t.Fatalf("after the crash = %+v, %v; want lost (restarted)", e, err)
	}
	if counts := f.m.Counts("s1"); counts.Unread != 1 {
		t.Fatalf("counts after the crash = %+v, want the lost signal unread", counts)
	}
}

// A request for an index write that failed TryLock while a reopen held indexMu, even one that
// the reopen refused, is served before the reopen returns.
func TestReopenRecoveredQueuedServesAnIndexRequestMadeWhileItHeldIndexMu(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "live")
	f.m.indexMu.Lock()
	done := make(chan error, 1)
	go func() { done <- f.m.ReopenRecoveredQueued("live", "s1", "fake") }()
	f.m.indexDirty.Store(true)
	f.m.indexMu.Unlock()
	if err := <-done; !errors.Is(err, ErrNotReopenable) {
		t.Fatalf("reopen of a live handle = %v, want ErrNotReopenable", err)
	}
	if f.m.indexDirty.Load() {
		t.Fatal("an index request is left unserved after the reopen")
	}
}

// A foreign handle that the dead-peer check ended and the app then reopens is this server's own:
// the next check must not move it to this server's identity as a foreign one, which would make
// Stop refuse it and the cancels skip it.
func TestAHandleReopenedAfterItsForeignServerEndedIsNotForeignAgain(t *testing.T) {
	for _, name := range []string{"Stop", "CancelOwner"} {
		t.Run(name, func(t *testing.T) {
			f, peers := foreignFixture(t, "h")
			peers.set(100, false)
			f.m.endDeadForeign()
			// Not Status: it runs the check again, which forgets the ended handle's cache entry.
			f.m.mu.Lock()
			state := f.m.rows["h"].state
			f.m.mu.Unlock()
			if _, ok := foreignServer(f, "h"); state != StateLost || !ok {
				t.Fatalf("after the dead-peer check: state %q, cached %v; want lost and still cached", state, ok)
			}
			if err := f.m.ReopenRecoveredQueued("h", "s1", "fake"); err != nil {
				t.Fatal(err)
			}
			if s, ok := foreignServer(f, "h"); ok || f.m.foreignN.Load() != 0 {
				t.Fatalf("foreign cache after the reopen = %+v, %v, %d; want empty", s, ok, f.m.foreignN.Load())
			}
			f.m.checkForeign(true)
			if s, ok := foreignServer(f, "h"); ok {
				t.Fatalf("foreign cache after the next check = %+v; the reopened handle is this server's", s)
			}
			switch name {
			case "Stop":
				if _, err := f.m.Stop(background, "s1", "h", "stopped"); errors.Is(err, ErrForeignHandle) {
					t.Fatalf("Stop of the reopened handle = %v", err)
				}
				if got := f.driver.stopped(); len(got) != 1 || got[0] != "h:stopped" {
					t.Fatalf("driver stops = %v, want the reopened handle stopped", got)
				}
			case "CancelOwner":
				if n := f.m.CancelOwner("s1", "why"); n != 1 {
					t.Fatalf("cancel count = %d, want 1 (the reopened handle)", n)
				}
			}
		})
	}
}
