package asyncmgr

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"
	"time"
)

// A retention eviction removes the record and retires the result of the row it drops only while
// the file still holds that row's end. Server N, which shares the folder, reopened M's handle b
// (queued, N's own): M's cached read row of b is stale, and the prune that Wait of a triggers
// in M must not unlink N's queued record (AT-002 D30).
func TestAnEvictionDoesNotUnlinkARecordAnotherServerReopened(t *testing.T) {
	m := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
	got := retireFiles(t, m)
	refB := resultFile(t, "b")
	m.start(t, "s1", "b")
	m.finish(t, "b", Result{State: StateLost, Reason: ReasonShutdown, Ref: refB})
	m.m.MarkRead("s1", "b")

	n := &fixture{clock: m.clock, dir: m.dir, opts: m.opts}
	n.opts.Server = ServerID{PID: 200, Start: 2}
	n.open(t)
	if err := n.m.ReopenRecoveredQueued("b", "s1", "fake"); err != nil {
		t.Fatal(err)
	}
	before := recordBytes(t, n, "b")

	m.start(t, "s1", "a")
	m.finish(t, "a", Result{Summary: "a"})
	res, err := m.m.Wait(background, "s1", nil, 0)
	if err != nil || !slices.Equal(ids(res.Signals), []string{"a"}) {
		t.Fatalf("Wait = %v, %v; want a", ids(res.Signals), err)
	}
	if rows := m.rowCount(); rows != 1 {
		t.Fatalf("rows after the wait = %d, want only a (the stale row of b is forgotten)", rows)
	}
	after, err := os.ReadFile(m.m.recordPath("b"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("record of the handle server N reopened after the eviction: %q, %v; want it byte-identical to %q", after, err, before)
	}
	if len(got.got()) != 0 || !fileExists(refB) {
		t.Fatalf("retired %v, result file present %v; want nothing retired", got.got(), fileExists(refB))
	}

	// N goes down without ending it: a restart still finds the handle and ends it as lost.
	n.abandon()
	n.opts.Server = ServerID{PID: 300, Start: 3}
	n.open(t)
	if e, err := n.m.Status("s1", "b"); err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
		t.Fatalf("handle b after N's restart = %+v, %v; want lost (restarted)", e, err)
	}
}

// What the eviction does for each state its record can be in: the one it dropped (same end) is
// unlinked and retired as before, an absent one counts as removed, and a record that is live,
// ended again, or unreadable is kept with its result and gets no mark.
func TestAnEvictionChecksTheRecordItRemoves(t *testing.T) {
	garbage := []byte("not json\n")
	cases := []struct {
		name string
		// change edits the record of a, a finished read handle, before the prune that evicts it.
		change func(t *testing.T, f *fixture)
		// kept is the record the file must hold afterwards, nil when it must be gone.
		kept func(t *testing.T, f *fixture) []byte
	}{
		{"same end", func(*testing.T, *fixture) {}, nil},
		{"absent", func(t *testing.T, f *fixture) {
			if err := os.Remove(f.m.recordPath("a")); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"live", func(t *testing.T, f *fixture) {
			rec, err := f.m.readRecord("a")
			if err != nil {
				t.Fatal(err)
			}
			rec.State, rec.EndedAt = StateQueued, time.Time{}
			if err := f.m.writeRecord(rec); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, f *fixture) []byte { return recordBytes(t, f, "a") }},
		{"ended otherwise", func(t *testing.T, f *fixture) {
			rec, err := f.m.readRecord("a")
			if err != nil {
				t.Fatal(err)
			}
			rec.State = StateFailed
			if err := f.m.writeRecord(rec); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, f *fixture) []byte { return recordBytes(t, f, "a") }},
		{"ended again", func(t *testing.T, f *fixture) {
			rec, err := f.m.readRecord("a")
			if err != nil {
				t.Fatal(err)
			}
			rec.EndedAt = rec.EndedAt.Add(1)
			if err := f.m.writeRecord(rec); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, f *fixture) []byte { return recordBytes(t, f, "a") }},
		{"unreadable", func(t *testing.T, f *fixture) {
			if err := os.WriteFile(f.m.recordPath("a"), garbage, 0o600); err != nil {
				t.Fatal(err)
			}
		}, func(*testing.T, *fixture) []byte { return garbage }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
			got := retireFiles(t, f)
			refA := resultFile(t, "a")
			f.start(t, "s1", "a")
			f.finish(t, "a", Result{Summary: "a", Ref: refA})
			f.m.MarkRead("s1", "a")
			tc.change(t, f)
			var want []byte
			if tc.kept != nil {
				want = tc.kept(t, f)
			}

			f.start(t, "s1", "b")
			f.finish(t, "b", Result{Summary: "b"})
			f.m.MarkRead("s1", "b")
			if rows := f.rowCount(); rows != 1 {
				t.Fatalf("rows = %d, want only b (a is evicted from memory in every case)", rows)
			}
			data, err := os.ReadFile(f.m.recordPath("a"))
			if tc.kept == nil {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("record of a after the eviction: %q, %v; want it gone", data, err)
				}
				if !slices.Equal(got.got(), []string{refA}) {
					t.Fatalf("retired %v, want %v", got.got(), []string{refA})
				}
				return
			}
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("record of a after the eviction: %q, %v; want %q untouched", data, err, want)
			}
			if len(got.got()) != 0 || !fileExists(refA) {
				t.Fatalf("retired %v, result file present %v; want nothing retired", got.got(), fileExists(refA))
			}
		})
	}
}

// A pass can flip a row read (its unread signal expired) and evict it in one go, which parks the
// flip until the removal is done (applyWorkIOLocked). When another server has ended the handle
// again since, the eviction leaves the record alone, and the parked flip must not become a
// fallback read mark on that record either: the file stays byte-identical, with its unread flag
// and its result (AT-002 D30).
func TestAnEvictionOfAFlippedRowLeavesTheRecordAnotherServerEndedAgain(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1; c.UnreadTTLDays = 1 })
	got := retireFiles(t, f)
	refA := resultFile(t, "a")
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "a", Ref: refA}) // unread: its signal expires with the clock
	f.clock.Advance(time.Hour)
	f.start(t, "s1", "b")
	f.finish(t, "b", Result{Summary: "b"})
	f.m.MarkRead("s1", "b")

	// Another server ended handle a again after this server's row was made: the file holds a
	// later end, and still an unread signal.
	rec, err := f.m.readRecord("a")
	if err != nil || !rec.Unread {
		t.Fatalf("record of a = %+v, %v; want an unread terminal record", rec, err)
	}
	rec.EndedAt = rec.EndedAt.Add(time.Minute)
	if err := f.m.writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	before := recordBytes(t, f, "a")
	var rewritten []string
	f.m.beforeRecordRewrite = func(id string) { rewritten = append(rewritten, id) }

	f.clock.Advance(2 * 24 * time.Hour)
	f.m.Prune()

	if rows := f.rowCount(); rows != 1 {
		t.Fatalf("rows = %d, want only b (a expired and went over keep_finished)", rows)
	}
	if cnt := f.m.Counts("s1"); cnt.Unread != 0 {
		t.Fatalf("counts = %+v, want the expired signal of a flipped in memory", cnt)
	}
	after, err := os.ReadFile(f.m.recordPath("a"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("record of a after the pass: %q, %v; want it byte-identical to %q (no unlink, no read mark)", after, err, before)
	}
	if len(rewritten) != 0 {
		t.Fatalf("records rewritten = %v, want none", rewritten)
	}
	if len(got.got()) != 0 || !fileExists(refA) {
		t.Fatalf("retired %v, result file present %v; want nothing retired", got.got(), fileExists(refA))
	}
}
