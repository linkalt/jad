package asyncmgr

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// crashReopen opens the folder again as server pid without closing the previous manager, the
// way a killed process leaves it: the delayed index keeps the last checkpoint.
func (f *fixture) crashReopen(t *testing.T, pid int) {
	t.Helper()
	f.opts.Server = ServerID{PID: pid, Start: uint64(pid)}
	f.open(t)
}

func waitIDs(t *testing.T, f *fixture, owner string, ids []string) WaitResult {
	t.Helper()
	res, err := f.m.Wait(background, owner, ids, 0)
	if err != nil {
		t.Fatalf("Wait(%v) error = %v", ids, err)
	}
	return res
}

// Open removes the temp file of a crashed write but leaves a fresh one: a live server on the same
// folder may be between its CreateTemp and its Rename.
func TestRecordNamesKeepsFreshTempFiles(t *testing.T) {
	f := newFixture(t, nil)
	f.m.Close()
	fresh := filepath.Join(f.dir, tempPrefix+"fresh")
	old := filepath.Join(f.dir, tempPrefix+"old")
	for _, p := range []string{fresh, old} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * staleTempAge)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	f.open(t)
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh temp file was removed: %v", err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale temp file stat error = %v, want not exist", err)
	}
}

// A record that ended read on disk outranks an index row that still says unread: the stale bit
// must not count against unread_max and push a real unread signal out.
func TestRecoverRecordReadOutranksStaleUnreadIndexRow(t *testing.T) {
	f := newFixture(t, func(c *Config) { slowIndex(c); c.UnreadMax, c.WaitMaxSignals = 2, 2 })
	f.start(t, "o", "b")
	f.finish(t, "b", Result{})
	f.start(t, "o", "a")
	f.finish(t, "a", Result{})
	f.m.flushIndexNow() // checkpoint: b and a unread
	if res := waitIDs(t, f, "o", []string{"a"}); len(res.Signals) != 1 {
		t.Fatalf("wait for a = %+v", res)
	}
	f.start(t, "o", "c")
	f.finish(t, "c", Result{})
	f.crashReopen(t, 200)
	for pass := 0; pass < 2; pass++ {
		if got := f.m.Counts("o"); got.Unread != 2 {
			t.Fatalf("pass %d: counts = %+v, want b and c unread", pass, got)
		}
		if pass == 0 {
			f.m.Close()
			f.opts.Server = ServerID{PID: 300, Start: 300}
			f.open(t)
		}
	}
	res := waitIDs(t, f, "o", nil)
	if got := ids(res.Signals); len(got) != 2 || got[0] != "b" || got[1] != "c" || res.Dropped != 0 {
		t.Fatalf("delivered %v dropped %d, want b and c, none dropped", got, res.Dropped)
	}
}

func TestRecoverDeliveredRecordGivesNoPhantomUnread(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "o", "x")
	f.finish(t, "x", Result{})
	f.m.flushIndexNow()
	waitIDs(t, f, "o", nil)
	f.crashReopen(t, 200)
	if got := f.m.Counts("o"); got.Unread != 0 || got.Total != 1 {
		t.Fatalf("counts = %+v, want the delivered handle read", got)
	}
	if res := waitIDs(t, f, "o", nil); len(res.Signals) != 0 || res.Dropped != 0 {
		t.Fatalf("wait = %+v, want nothing", res)
	}
}

// A handle deleted after the last index write does not come back from the compact index row.
func TestRecoverDoesNotRestoreADeletedCompactRow(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "o", "x")
	f.finish(t, "x", Result{})
	waitIDs(t, f, "o", nil)
	f.m.flushIndexNow() // checkpoint: x is a compact read row
	f.m.DeleteOwnersWithPrefix("o", "delete")
	f.crashReopen(t, 200)
	if _, err := f.m.Status("o", "x"); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("Status of the deleted handle = %v, want unknown", err)
	}
	if got := f.m.Counts("o"); got.Total != 0 {
		t.Fatalf("counts = %+v, want none", got)
	}
	f.m.Close()
	f.opts.Server = ServerID{PID: 300, Start: 300}
	f.open(t)
	rows, ok := f.m.readIndex()
	if !ok {
		t.Fatal("no index after the restart")
	}
	for _, r := range rows {
		if r.ID == "x" {
			t.Fatalf("index still lists the deleted handle: %+v", r)
		}
	}
}

// The reopen is checkpointed at once, so a start that finds the index sees the queued handle
// and not the compact read row it replaced.
func TestReopenRecoveredQueuedCheckpointsTheIndex(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.registerQueued(t, "s1", "q1")
	f.abandon()
	f.opts.Server = ServerID{PID: 200, Start: 200}
	f.open(t)
	f.m.MarkRead("s1", "q1")
	f.m.flushIndexNow() // checkpoint: q1 is a compact read lost row
	if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
		t.Fatal(err)
	}
	rows, ok := f.m.readIndex()
	if !ok {
		t.Fatal("no index")
	}
	found := false
	for _, r := range rows {
		if r.ID == "q1" {
			found = true
			if r.State != StateQueued {
				t.Fatalf("index row = %+v, want queued", r)
			}
		}
	}
	if !found {
		t.Fatal("index lost the handle")
	}
	// A crash now: the next start ends it as lost again and it can be reopened again.
	f.crashReopen(t, 300)
	if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
		t.Fatalf("after the crash = %+v, %v", e, err)
	}
	if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
		t.Fatalf("second reopen = %v", err)
	}
}

// An index row that says queued for a handle that a live peer already runs shows running.
func TestRecoverRecordStateOutranksIndexForALivePeer(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.opts.ServerAlive = func(s ServerID) bool { return s.PID == 100 }
	f.registerQueued(t, "s1", "h")
	f.m.flushIndexNow() // checkpoint: h queued
	f.m.MarkRunning("h")
	f.crashReopen(t, 200)
	if _, state, _, ok := f.m.LiveInfo("s1", "h"); !ok || state != StateRunning {
		t.Fatalf("LiveInfo state = %q, %v, want running", state, ok)
	}
	list, err := f.m.List(ListQuery{Owner: "s1", State: "all", Limit: 10})
	if err != nil || len(list.Items) != 1 || list.Items[0].State != StateRunning {
		t.Fatalf("List = %+v, %v, want one running item", list.Items, err)
	}
}
