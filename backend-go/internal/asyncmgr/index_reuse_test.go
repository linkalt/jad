package asyncmgr

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// requireOnlyBobOwnsTheID checks that the handle id belongs to Bob alone: Alice, whose older
// handle of that id is long gone, cannot see, wait for or count it, and Bob sees his result.
func requireOnlyBobOwnsTheID(t *testing.T, f *fixture, id, when string) {
	t.Helper()
	if e, err := f.m.Status("Alice", id); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("%s: Status(Alice, %s) = %+v, %v, want ErrUnknownHandle", when, id, e, err)
	}
	res, err := f.m.Wait(background, "Alice", nil, 0)
	if err != nil || len(res.Signals) != 0 || res.Pending != 0 {
		t.Fatalf("%s: Wait(Alice) = %+v, %v, want nothing", when, res, err)
	}
	if c := f.m.Counts("Alice"); c.Total != 0 || c.Unread != 0 || c.Active != 0 {
		t.Fatalf("%s: Counts(Alice) = %+v, want zero", when, c)
	}
	e, err := f.m.Status("Bob", id)
	if err != nil || e.State != StateDone || !e.OK || e.Summary != "bob result" {
		t.Fatalf("%s: Status(Bob, %s) = %+v, %v, want done with Bob's result", when, id, e, err)
	}
	if c := f.m.Counts("Bob"); c.Total != 1 || c.Unread != 1 || c.Active != 0 {
		t.Fatalf("%s: Counts(Bob) = %+v, want one unread handle", when, c)
	}
}

// crashAndRestartAs opens the folder again as a new server without closing the old manager,
// the way a restart after a crash does.
func (f *fixture) crashAndRestartAs(t *testing.T, pid int) {
	t.Helper()
	f.opts.Server = ServerID{PID: pid, Start: uint64(pid)}
	f.open(t)
}

// Alice's handle x is on disk in index.json (flushed), then forgotten, and Bob registers and
// ends the same id before the delayed index write; the server then crashes. The index row of
// Alice's older handle must not be joined with Bob's record (AT-002 D40).
func TestAForgottenIDReusedBeforeTheIndexWriteIsNotAlicesAfterACrash(t *testing.T) {
	cases := []struct {
		name string
		// ready ends Alice's handle and decides what her flushed index row says.
		ready  func(t *testing.T, f *fixture)
		unread bool
	}{
		{"unread row", func(t *testing.T, f *fixture) {}, true},
		{"compact read row", func(t *testing.T, f *fixture) {
			if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
				t.Fatalf("Wait(Alice) = %+v, %v, want her signal", res, err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, slowIndex)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "alice result"})
			tc.ready(t, f)
			f.m.flushIndexNow()
			rows, ok := f.m.readIndex()
			if !ok || len(rows) != 1 || rows[0].Owner != "Alice" || rows[0].Unread != tc.unread {
				t.Fatalf("flushed index = %+v, %v, want Alice's row with unread %v", rows, ok, tc.unread)
			}
			if n := f.m.DeleteOwnersWithPrefix("Alice", "test"); n != 0 {
				t.Fatalf("DeleteOwnersWithPrefix stopped %d, want 0 (her handle had ended)", n)
			}
			f.start(t, "Bob", "x")
			f.finish(t, "x", Result{Summary: "bob result"})
			// Crash: the delayed index write never ran, so a stale row may still be listed.
			f.crashAndRestartAs(t, 200)
			requireOnlyBobOwnsTheID(t, f, "x", "after the first restart")
			f.m.Close()
			f.crashAndRestartAs(t, 300)
			requireOnlyBobOwnsTheID(t, f, "x", "after the second restart")
			res, err := f.m.Wait(background, "Bob", nil, 0)
			if err != nil || len(res.Signals) != 1 || res.Signals[0].ID != "x" || res.Signals[0].Summary != "bob result" {
				t.Fatalf("Wait(Bob) = %+v, %v, want his signal", res, err)
			}
		})
	}
}

// writeIndexOf writes an index.json that lists rows, as an older server's delayed write left it.
func writeIndexOf(t *testing.T, f *fixture, rows []indexRow) {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(indexFileBody{Version: indexVersion, Sum: checksum(raw), Rows: raw})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, indexFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// An index row whose owner, kind or start differ from its record's describes an older handle of
// that id: the record wins whole, so the row's owner is not kept (AT-002 D40b).
func TestAnIndexRowOfAnotherHandleGenerationYieldsToTheRecord(t *testing.T) {
	cases := []struct {
		name   string
		change func(*indexRow)
	}{
		{"owner", func(r *indexRow) { r.Owner = "Alice" }},
		{"kind", func(r *indexRow) { r.Kind = "other" }},
		{"start", func(r *indexRow) { r.Started = r.Started.Add(-1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Bob", "x")
			f.finish(t, "x", Result{Summary: "bob result"})
			f.m.Close()
			rows, ok := f.m.readIndex()
			if !ok || len(rows) != 1 {
				t.Fatalf("index = %+v, %v, want Bob's row", rows, ok)
			}
			recordStart := rows[0].Started
			tc.change(&rows[0])
			rows[0].State, rows[0].Unread = StateDone, true
			writeIndexOf(t, f, rows)
			f.crashAndRestartAs(t, 200)
			requireOnlyBobOwnsTheID(t, f, "x", "after the restart")
			if again, ok := f.m.readIndex(); !ok || len(again) != 1 || again[0].Owner != "Bob" || again[0].Kind != "fake" {
				t.Fatalf("index after recovery = %+v, %v, want Bob's row only", again, ok)
			} else if !again[0].Started.Equal(recordStart) {
				// The recovered start is the record's, not the older generation's index row.
				t.Fatalf("recovered start = %v, want the record's %v", again[0].Started, recordStart)
			}
		})
	}
}

// A forgotten id whose old row may still be in index.json is not reused until an index write
// succeeds; when that write fails the new handle is refused and nothing is written for it.
func TestRegisterRefusesAReusedIDWhileTheIndexCannotBeWritten(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "Alice", "x")
	f.finish(t, "x", Result{Summary: "alice result"})
	f.m.flushIndexNow()
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	// A non-empty folder named index.json makes the rename of a new index fail.
	index := filepath.Join(f.dir, indexFile)
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(index, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"})
	if err == nil || !strings.Contains(err.Error(), `save async index before reusing id "x"`) {
		t.Fatalf("Register() = %v, want the index refusal", err)
	}
	if _, statErr := os.Stat(f.m.recordPath("x")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a record was written for the refused handle: %v", statErr)
	}
	if n := f.m.Counts("Bob").Total; n != 0 {
		t.Fatalf("Counts(Bob).Total = %d, want 0", n)
	}
	// Once the index can be written, the id is free again.
	if err := os.RemoveAll(index); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"}); err != nil {
		t.Fatalf("Register() after the index could be written = %v", err)
	}
	f.m.mu.Lock()
	left := len(f.m.unindexed)
	f.m.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d ids still noted unindexed after the index write", left)
	}
	// The barrier rewrote the index without Alice's old row.
	if rows, ok := f.m.readIndex(); !ok || len(rows) != 0 {
		t.Fatalf("index after the barrier = %+v, %v, want no row", rows, ok)
	}
}

// A new id, or one never forgotten, costs no index write.
func TestRegisterOfAFreshIDWritesNoIndex(t *testing.T) {
	f := newFixture(t, slowIndex)
	if err := os.Remove(filepath.Join(f.dir, indexFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.start(t, "Bob", "fresh")
	if indexExists(f.dir) {
		t.Fatal("Register of an id never forgotten wrote the index at once")
	}
}

// An index write clears only the ids that were forgotten when its rows were read: an id forgotten
// after that read may be listed by the body, so it stays unindexed until the next write.
func TestAnIndexWriteClearsOnlyTheIDsForgottenBeforeItsRowsWereRead(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "A1", "a")
	f.start(t, "A2", "b")
	f.finish(t, "a", Result{})
	f.finish(t, "b", Result{})
	f.m.flushIndexNow() // both handles are listed by the index on disk
	f.m.DeleteOwnersWithPrefix("A1", "test")
	body, forgotten, ok := f.m.indexBody()
	if !ok {
		t.Fatal("indexBody failed")
	}
	f.m.DeleteOwnersWithPrefix("A2", "test") // forgotten after the rows were read
	f.m.ioMu.Lock()
	f.m.writeIndexBodyIOLocked(body, forgotten)
	f.m.ioMu.Unlock()
	f.m.mu.Lock()
	_, a := f.m.unindexed["a"]
	_, b := f.m.unindexed["b"]
	f.m.mu.Unlock()
	if a || !b {
		t.Fatalf("unindexed after the write: a = %v, b = %v, want a cleared and b kept", a, b)
	}
}

// blockIndex makes every later write of index.json fail (a non-empty folder of that name stops
// the rename) and returns the function that lifts the block.
func blockIndex(t *testing.T, f *fixture) (unblock func()) {
	t.Helper()
	index := filepath.Join(f.dir, indexFile)
	if err := os.Remove(index); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(index, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(index); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) unindexedIDs() map[string]uint64 {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	out := make(map[string]uint64, len(f.m.unindexed))
	for id, n := range f.m.unindexed {
		out[id] = n
	}
	return out
}

// While index writes keep failing, ids that no index ever listed leave nothing in the reuse guard
// (AT-002 AF-10-1); an id a written index lists stays refused until a write succeeds.
func TestUnindexedStaysBoundedByThePublishedIndexWhileWritesFail(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "Alice", "pub")
	f.finish(t, "pub", Result{Summary: "alice result"})
	f.m.flushIndexNow() // the published index lists pub (and nothing else)
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	unblock := blockIndex(t, f)
	for i := 0; i < 200; i++ {
		id := "fresh" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + strconv.Itoa(i)
		f.start(t, "Bob", id)
		f.finish(t, id, Result{})
		f.m.flushIndexNow() // fails: the snapshot lists the handle, the disk does not
		f.m.DeleteOwnersWithPrefix("Bob", "test")
		if got := f.unindexedIDs(); len(got) != 1 {
			t.Fatalf("round %d: unindexed = %v, want only the published id", i, got)
		}
	}
	if _, ok := f.unindexedIDs()["pub"]; !ok {
		t.Fatalf("unindexed = %v, want the published id kept", f.unindexedIDs())
	}
	err := f.m.Register(Registration{ID: "pub", Owner: "Bob", Kind: "fake"})
	if err == nil || !strings.Contains(err.Error(), `save async index before reusing id "pub"`) {
		t.Fatalf("Register(pub) = %v, want the index refusal", err)
	}
	// A never listed id is free at once, with the index still unwritable.
	if err := f.m.Register(Registration{ID: "fresh0", Owner: "Bob", Kind: "fake"}); err != nil {
		t.Fatalf("Register(fresh0) = %v, want it free: no index listed it", err)
	}
	unblock()
	if err := f.m.Register(Registration{ID: "pub", Owner: "Bob", Kind: "fake"}); err != nil {
		t.Fatalf("Register(pub) after the index could be written = %v", err)
	}
	if got := f.unindexedIDs(); len(got) != 0 {
		t.Fatalf("unindexed = %v after the write, want none", got)
	}
}

// A handle forgotten between the read of an index snapshot and the end of its write may be listed
// by that file: the id stays refused when the write succeeds and is not kept when it fails.
func TestAHandleForgottenWhileAnIndexSnapshotIsInFlight(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fail     bool
		wantKept bool
	}{{"write succeeds", false, true}, {"write fails", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, slowIndex)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{})
			body, forgotten, ok := f.m.indexBody() // snapshot in flight, lists x
			if !ok {
				t.Fatal("indexBody failed")
			}
			f.m.DeleteOwnersWithPrefix("Alice", "test")
			if got := f.unindexedIDs(); len(got) != 1 {
				t.Fatalf("unindexed = %v, want x while its snapshot is in flight", got)
			}
			if tc.fail {
				blockIndex(t, f)
			}
			f.m.ioMu.Lock()
			f.m.writeIndexBodyIOLocked(body, forgotten)
			f.m.ioMu.Unlock()
			if _, kept := f.unindexedIDs()["x"]; kept != tc.wantKept {
				t.Fatalf("x unindexed = %v after the write (failed = %v), want %v", kept, tc.fail, tc.wantKept)
			}
		})
	}
}

// The index found at Open is a published index: a handle opened from it and then forgotten keeps
// its id refused while index writes fail.
func TestAnIDListedByTheIndexFoundAtOpenIsRefusedAfterItsHandleIsForgotten(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "Alice", "x")
	f.finish(t, "x", Result{Summary: "alice result"})
	f.m.Close() // the final index lists x
	f.crashAndRestartAs(t, 200)
	// Open's own final index write may fail too, so the row must already be marked as listed by
	// the index it was opened from (snapshot 1), not only by that later snapshot.
	f.m.mu.Lock()
	first := f.m.rows["x"].firstSnap
	f.m.mu.Unlock()
	if first != 1 {
		t.Fatalf("firstSnap of a row opened from the index = %d, want 1", first)
	}
	blockIndex(t, f)
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"})
	if err == nil || !strings.Contains(err.Error(), `save async index before reusing id "x"`) {
		t.Fatalf("Register(x) = %v, want the index refusal: the index at Open lists x", err)
	}
}

// logHook is a logger whose handler runs fn for every record: a test reaches into Open while
// recover is running, after it has read index.json and before its own final index write.
type logHook struct {
	slog.Handler
	fn func(msg string)
}

func (h logHook) Enabled(context.Context, slog.Level) bool { return true }
func (h logHook) Handle(_ context.Context, r slog.Record) error {
	h.fn(r.Message)
	return nil
}

// Open's own final index write may fail. The row recovered from the index found at Open is then
// still listed by that index on disk, so once the handle is forgotten the id stays refused.
func TestAnIDListedByTheIndexFoundAtOpenStaysRefusedWhenOpensOwnIndexWriteFails(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.start(t, "Alice", "x")
	f.start(t, "Alice", "y")
	f.finish(t, "x", Result{Summary: "alice result"})
	f.finish(t, "y", Result{Summary: "alice result"})
	f.m.Close() // the final index lists x and y, both unread
	if err := os.Remove(filepath.Join(f.dir, "y.json")); err != nil {
		t.Fatal(err)
	}
	blocked := false
	f.opts.Server = ServerID{PID: 200, Start: 200}
	f.opts.Logger = slog.New(logHook{Handler: slog.DiscardHandler, fn: func(msg string) {
		// recover drops y (its record is gone) after it has read the index: from here on the
		// folder cannot take a new index.json, so Open's final write fails.
		if !blocked && strings.Contains(msg, "unreadable") {
			blocked = true
			blockIndex(t, f)
		}
	}})
	f.open(t)
	if !blocked {
		t.Fatal("recover did not drop y after reading the index")
	}
	if info, err := os.Stat(filepath.Join(f.dir, indexFile)); err != nil || !info.IsDir() {
		t.Fatalf("index.json = %v, %v, want the blocking folder (Open's write must have failed)", info, err)
	}
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"})
	if err == nil || !strings.Contains(err.Error(), `save async index before reusing id "x"`) {
		t.Fatalf("Register(x) = %v, want the index refusal: the index found at Open lists it", err)
	}
}
