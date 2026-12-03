package asyncmgr

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// escapedRef is a ref of the longest size whose JSON form (each '<' is written \u003c) is
// several times larger than the entry budget of a small response.
var escapedRef = strings.Repeat("<", refMaxBytes)

// A signal whose fixed fields alone are over the response budget is still delivered, whole in
// its id, state and ref: it is the first of its wait, and the next signal follows in the next wait.
func TestOversizedFirstEntryIsDeliveredWithItsRef(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.SummaryMaxBytes = 1
		c.ResponseMaxBytes = 1 + envelopeBytes + EntryOverheadBytes
	})
	budget := int(f.m.cfg.ResponseMaxBytes) - envelopeBytes
	label := strings.Repeat("<", labelMaxBytes)
	if err := f.m.Register(Registration{ID: "a", Owner: "s1", Kind: "fake", Label: label}); err != nil {
		t.Fatal(err)
	}
	f.start(t, "s1", "b")
	f.finish(t, "a", Result{Summary: "x", Ref: escapedRef})
	f.finish(t, "b", Result{Summary: "x"})

	got := map[string]Entry{}
	more := []bool{}
	for pass := 0; pass < 2; pass++ {
		res, err := f.m.Wait(background, "s1", nil, 0)
		if err != nil || len(res.Signals) != 1 {
			t.Fatalf("wait %d = %+v, %v; want exactly one signal, not an empty result", pass, res, err)
		}
		got[res.Signals[0].ID] = res.Signals[0]
		more = append(more, res.More)
	}
	if !reflect.DeepEqual(more, []bool{true, false}) {
		t.Fatalf("more per wait = %v, want [true false]", more)
	}
	a, ok := got["a"]
	if !ok || got["b"].ID != "b" {
		t.Fatalf("delivered %v, want both handles", got)
	}
	if a.Ref != escapedRef || a.State != StateDone || !a.Cut {
		t.Fatalf("oversized entry ref intact = %v, state %q, cut %v", a.Ref == escapedRef, a.State, a.Cut)
	}
	if len(a.Label) >= len(label) || !strings.HasPrefix(label, a.Label) {
		t.Fatalf("label = %q, want a shorter prefix of the registered one", a.Label)
	}
	if encodedSize(a) <= budget {
		t.Fatalf("test needs the fixed fields alone over the budget, entry is %d of %d", encodedSize(a), budget)
	}
	if c := f.m.Counts("s1"); c.Unread != 0 {
		t.Fatalf("counts = %+v, want both signals read", c)
	}

	status, err := f.m.Status("s1", "a")
	if err != nil || status.Ref != escapedRef || !status.Cut {
		t.Fatalf("status = %+v, %v; want the ref intact and cut", status, err)
	}
}

// fitEntry cuts a long label, after the summary is gone, to the budget and says so.
func TestFitEntryCutsALongLabel(t *testing.T) {
	base := Entry{ID: "a", Kind: "fake", State: StateDone, Ref: strings.Repeat("r", 300), T: "2026-01-01T00:00:00Z"}
	full := base
	full.Label = strings.Repeat("l", labelMaxBytes)
	budget := encodedSize(base) + 40
	got := fitEntry(full, budget)
	if encodedSize(got) > budget {
		t.Fatalf("entry is %d bytes, want at most %d", encodedSize(got), budget)
	}
	if got.Label == "" || len(got.Label) >= labelMaxBytes || !got.Cut || got.Ref != base.Ref {
		t.Fatalf("fitEntry = %+v, want a shorter label, cut, ref intact", got)
	}
}

// A summary over summary_max_bytes is stored cut: status says so, unless a Detailer's live
// view replaced it, which is cut only when the driver cut it.
func TestStatusKeepsTheRecordedCut(t *testing.T) {
	long := strings.Repeat("s", 600)
	t.Run("no detailer", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "s1", "a")
		f.finish(t, "a", Result{Summary: long})
		e, err := f.m.Status("s1", "a")
		if err != nil || !e.Cut || len(e.Summary) != int(f.m.cfg.SummaryMaxBytes) {
			t.Fatalf("status = cut %v, summary %d bytes, %v; want the recorded cut", e.Cut, len(e.Summary), err)
		}
	})
	for name, c := range map[string]struct {
		srcCut, want bool
	}{"detailer view": {false, false}, "detailer view the driver cut": {true, true}} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.m.mu.Lock()
			f.m.drivers["fake"] = &detailDriver{fakeDriver{kind: "fake", m: f.m}}
			f.m.mu.Unlock()
			f.start(t, "s1", "a")
			f.finish(t, "a", Result{Summary: long, Cut: c.srcCut})
			e, err := f.m.Status("s1", "a")
			if err != nil || e.Summary != "live detail of a" || e.Cut != c.want {
				t.Fatalf("status = %q cut %v, %v; want the live view, cut %v", e.Summary, e.Cut, err, c.want)
			}
		})
	}
}

// A lost handle is reopened only when a live slot is free, for the owner cap and the total
// cap alike; a refusal leaves its record and state as they were.
func TestReopenRecoveredQueuedRefusesAtCapacity(t *testing.T) {
	for name, c := range map[string]struct {
		mutate  func(*Config)
		blocker string
		scope   string
		limit   int64
	}{
		"owner cap": {func(c *Config) { c.MaxHandles = 1 }, "s1", "owner", 1},
		"total cap": {func(c *Config) { c.MaxHandlesTotal = 1 }, "s2", "total", 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, c.mutate)
			f.registerQueued(t, "s1", "q1")
			f.abandon()
			f.open(t)
			f.start(t, c.blocker, "blocker")
			before, err := os.ReadFile(f.m.recordPath("q1"))
			if err != nil {
				t.Fatal(err)
			}

			err = f.m.ReopenRecoveredQueued("q1", "s1", "fake")
			var capErr *CapacityError
			if !errors.Is(err, ErrCapacity) || !errors.As(err, &capErr) || capErr.Scope != c.scope || capErr.Limit != c.limit {
				t.Fatalf("reopen at capacity = %v, want a %s capacity error", err, c.scope)
			}
			after, readErr := os.ReadFile(f.m.recordPath("q1"))
			if readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("record changed by a refused reopen: %v", readErr)
			}
			if e, err := f.m.Status("s1", "q1"); err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
				t.Fatalf("after the refusal = %+v, %v; want still lost", e, err)
			}
			if counts := f.m.Counts("s1"); counts.Unread != 1 {
				t.Fatalf("counts = %+v, want the lost signal still unread", counts)
			}

			f.finish(t, "blocker", Result{})
			if err := f.m.ReopenRecoveredQueued("q1", "s1", "fake"); err != nil {
				t.Fatalf("reopen after a slot freed = %v", err)
			}
			rec, err := f.m.readRecord("q1")
			if e, serr := f.m.Status("s1", "q1"); serr != nil || e.State != StateQueued || err != nil || rec.State != StateQueued || rec.Unread {
				t.Fatalf("reopened handle = %+v, %v; record %+v, %v", e, serr, rec, err)
			}
		})
	}
}
