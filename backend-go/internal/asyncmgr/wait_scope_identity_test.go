package asyncmgr

import "testing"

// replaceSameOwner ends Alice's handle id, reads its signal, forgets it and registers the id again
// for the same owner, the way a session reset followed by a new handle does while a scoped wait
// is between its validation and its next look (AT-002 D48). The new handle ends too when end is set.
func replaceSameOwner(t *testing.T, f *fixture, id string, end bool) {
	t.Helper()
	f.finish(t, id, Result{Summary: "first"})
	if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
		t.Errorf("Wait(Alice) = %+v, %v, want the first handle's signal", res, err)
	}
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	f.start(t, "Alice", id)
	if end {
		f.finish(t, id, Result{Summary: "second"})
	}
}

// reopenInPlace ends Alice's handle id as a restart does, reads its signal and reopens the same row
// as a new attempt (AT-002 D46): the row pointer is the one the scoped wait authorised. The new
// attempt ends too when end is set.
func reopenInPlace(t *testing.T, f *fixture, id string, end bool) {
	t.Helper()
	f.finish(t, id, Result{State: StateLost, Reason: ReasonShutdown, Summary: "first"})
	if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
		t.Errorf("Wait(Alice) = %+v, %v, want the first attempt's signal", res, err)
	}
	if err := f.m.ReopenRecoveredQueued(id, "Alice", "fake"); err != nil {
		t.Errorf("ReopenRecoveredQueued = %v", err)
		return
	}
	if end {
		f.m.MarkRunning(id)
		f.finish(t, id, Result{Summary: "second"})
	}
}

// A wait scoped to a handle is for that handle: a handle of the same owner that took the id after
// the wait validated it is neither counted as pending nor delivered by it, on the normal pass and
// on the drain after a timeout or a release, whether the id was forgotten and registered again or
// the same row was reopened in place as a new attempt. A later wait delivers the new handle once.
func TestScopedWaitDoesNotTakeAHandleThatReplacedItsScope(t *testing.T) {
	for _, how := range []struct {
		name    string
		replace func(*testing.T, *fixture, string, bool)
	}{{"re-registered", replaceSameOwner}, {"reopened in place", reopenInPlace}} {
		t.Run(how.name, func(t *testing.T) { scopedWaitCases(t, how.replace) })
	}
}

func scopedWaitCases(t *testing.T, replaceWith func(*testing.T, *fixture, string, bool)) {
	for _, tc := range []struct {
		name  string
		where string // "wait" (while blocked), "timeout" or "release" (before the drain)
		end   bool
	}{
		{"pass, replacement ended", "wait", true},
		{"pass, replacement live", "wait", false},
		{"timeout drain, replacement ended", "timeout", true},
		{"timeout drain, replacement live", "timeout", false},
		{"release drain, replacement ended", "release", true},
		{"release drain, replacement live", "release", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Alice", "x")
			replace := func() { replaceWith(t, f, "x", tc.end) }
			release := make(chan struct{})
			var onWait func()
			switch tc.where {
			case "wait":
				onWait = replace
			case "timeout":
				f.m.beforeWaitTimeout = replace
			case "release":
				f.m.beforeWaitRelease = replace
				onWait = func() { close(release) }
			}
			res, err := f.m.WaitWithRelease(background, "Alice", []string{"x"}, 50_000_000, release, onWait)
			if err != nil || len(res.Signals) != 0 || res.Pending != 0 {
				t.Fatalf("scoped wait = %+v, %v, want nothing taken or pending for the replaced handle", res, err)
			}
			if !tc.end {
				f.finish(t, "x", Result{Summary: "second"})
			}
			got, err := f.m.Wait(background, "Alice", nil, 0)
			if err != nil || len(got.Signals) != 1 || got.Signals[0].Summary != "second" {
				t.Fatalf("fresh wait = %+v, %v, want the new handle's signal once", got, err)
			}
			if again, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(again.Signals) != 0 {
				t.Fatalf("second fresh wait = %+v, %v, want nothing", again, err)
			}
		})
	}
}

// A MarkRead of a handle that the caller saw unread marks that attempt only: when the id was
// re-registered by the same owner, or the same row was reopened in place, between its check and
// its commit, the successor stays unread and a wait delivers it once (AT-002 AF-8-2).
func TestMarkReadLeavesASuccessorOfTheSameOwnerUnread(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, f *fixture)
	}{
		{"re-registered", func(t *testing.T, f *fixture) {
			f.m.DeleteOwnersWithPrefix("Alice", "test")
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "second"})
		}},
		{"reopened in place", func(t *testing.T, f *fixture) {
			if err := f.m.ReopenRecoveredQueued("x", "Alice", "fake"); err != nil {
				t.Errorf("ReopenRecoveredQueued = %v", err)
				return
			}
			f.m.MarkRunning("x")
			f.finish(t, "x", Result{Summary: "second"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{State: StateLost, Reason: ReasonShutdown, Summary: "first"})
			f.m.beforeConsume = func() {
				f.m.beforeConsume = nil
				if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
					t.Errorf("Wait(Alice) = %+v, %v, want the first attempt's signal", res, err)
				}
				tc.replace(t, f)
			}
			f.m.MarkRead("Alice", "x")
			if f.m.beforeConsume != nil {
				t.Fatal("the consume was never reached")
			}
			if c := f.m.Counts("Alice"); c.Unread != 1 {
				t.Fatalf("Counts(Alice) = %+v, want the successor's signal unread", c)
			}
			res, err := f.m.Wait(background, "Alice", nil, 0)
			if err != nil || len(res.Signals) != 1 || res.Signals[0].Summary != "second" {
				t.Fatalf("Wait(Alice) = %+v, %v, want the successor's signal", res, err)
			}
			if again, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(again.Signals) != 0 {
				t.Fatalf("second Wait(Alice) = %+v, %v, want nothing", again, err)
			}
		})
	}
}
