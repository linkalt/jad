package asyncmgr

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"
)

// The driver is asked to stop a handle by id, after the lock that authorised the stop was released
// (AT-002 D45). These tests end a handle from inside the driver's stop call, which is how a driver
// that reports fast behaves, and let another owner take its id there.

// idOnlyDriver records the ids it was asked to stop and runs a test's code for each ask. It has
// no StopKeyed, so the stop is by id alone.
type idOnlyDriver struct {
	fakeDriver
	onStop func(id string)
	asked  []string
}

func (d *idOnlyDriver) Stop(id, _ string) {
	d.asked = append(d.asked, id)
	if d.onStop != nil {
		d.onStop(id)
	}
}

func idOnlyFixture(t *testing.T) (*fixture, *idOnlyDriver) {
	t.Helper()
	f := newFixture(t, nil)
	d := &idOnlyDriver{fakeDriver: fakeDriver{kind: "fake", m: f.m}}
	f.m.mu.Lock()
	f.m.drivers["fake"] = d
	f.m.mu.Unlock()
	return f, d
}

// endAndForget ends Alice's live handles ids and deletes her handles, so each id can be taken.
func endAndForget(t *testing.T, f *fixture, ids ...string) {
	t.Helper()
	for _, id := range ids {
		f.finish(t, id, Result{Summary: "alice " + id})
	}
	f.m.DeleteOwnersWithPrefix("Alice", "test")
}

// A StopMany whose first driver call ends and forgets the next target, which Bob registers, does
// not ask the driver to stop Bob's handle, and answers ErrUnknownHandle for the gone targets.
func TestStopManyDoesNotStopAHandleThatTookATargetsID(t *testing.T) {
	f, d := idOnlyFixture(t)
	f.start(t, "Alice", "a")
	f.start(t, "Alice", "x")
	d.onStop = func(id string) {
		d.onStop = nil
		endAndForget(t, f, "a", "x")
		if err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"}); err != nil {
			t.Errorf("Register(Bob, x) = %v, want it free: the driver call in flight is for a", err)
		}
	}
	res := f.m.StopMany(background, "Alice", []string{"a", "x"}, "model")
	if len(res) != 2 || !errors.Is(res[0].Err, ErrUnknownHandle) || !errors.Is(res[1].Err, ErrUnknownHandle) {
		t.Fatalf("StopMany = %+v, want ErrUnknownHandle for both", res)
	}
	if len(d.asked) != 1 || d.asked[0] != "a" {
		t.Fatalf("driver was asked to stop %v, want only a (never Bob's x)", d.asked)
	}
	if _, state, _, ok := f.m.LiveInfo("Bob", "x"); !ok || state != StateRunning {
		t.Fatalf("LiveInfo(Bob, x) = %v, %v, want his handle still running", state, ok)
	}
}

// The same for the cancel fan-out: the target that ended and was taken meanwhile is not asked.
func TestCancelOwnerDoesNotStopAHandleThatTookATargetsID(t *testing.T) {
	f, d := idOnlyFixture(t)
	f.start(t, "Alice", "a")
	f.start(t, "Alice", "x")
	d.onStop = func(id string) {
		d.onStop = nil
		endAndForget(t, f, "a", "x")
		if err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"}); err != nil {
			t.Errorf("Register(Bob, x) = %v", err)
		}
	}
	if n := f.m.CancelOwner("Alice", "test"); n != 1 {
		t.Fatalf("CancelOwner asked %d, want 1 (a; x was gone before it was asked)", n)
	}
	if len(d.asked) != 1 || d.asked[0] != "a" {
		t.Fatalf("driver was asked to stop %v, want only a", d.asked)
	}
	if _, state, _, ok := f.m.LiveInfo("Bob", "x"); !ok || state != StateRunning {
		t.Fatalf("LiveInfo(Bob, x) = %v, %v, want his handle still running", state, ok)
	}
}

// While the driver is being asked to stop x, x names that handle alone: a handle registered under
// it is refused until the call returns, so the stop in flight cannot reach it. The driver here
// ends and forgets x inside its call.
func TestAnIDWithAStopInFlightIsNotRegisteredAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(f *fixture)
	}{
		{"Stop", func(f *fixture) {
			if _, err := f.m.Stop(background, "Alice", "x", "model"); !errors.Is(err, ErrUnknownHandle) {
				t.Errorf("Stop error = %v, want ErrUnknownHandle (the handle was forgotten)", err)
			}
		}},
		{"StopMany", func(f *fixture) {
			if res := f.m.StopMany(background, "Alice", []string{"x"}, "model"); len(res) != 1 || !errors.Is(res[0].Err, ErrUnknownHandle) {
				t.Errorf("StopMany = %+v, want ErrUnknownHandle", res)
			}
		}},
		{"CancelOwner", func(f *fixture) { f.m.CancelOwner("Alice", "test") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d := idOnlyFixture(t)
			f.start(t, "Alice", "x")
			var during error
			d.onStop = func(id string) {
				endAndForget(t, f, id)
				during = f.m.Register(Registration{ID: id, Owner: "Bob", Kind: "fake"})
			}
			tc.act(f)
			if !errors.Is(during, ErrDuplicate) {
				t.Fatalf("Register(Bob, x) during the stop call = %v, want ErrDuplicate", during)
			}
			if len(d.asked) != 1 {
				t.Fatalf("driver was asked %v, want one stop", d.asked)
			}
			// The pin is gone once the call returned.
			if err := f.m.Register(Registration{ID: "x", Owner: "Bob", Kind: "fake"}); err != nil {
				t.Fatalf("Register(Bob, x) after the stop returned = %v, want it free", err)
			}
			f.m.mu.Lock()
			pinned := len(f.m.pins)
			f.m.mu.Unlock()
			if pinned != 0 {
				t.Fatalf("%d ids still pinned", pinned)
			}
		})
	}
}

// A driver that ends the handle from inside its stop call (Complete) must not wait on the pin.
func TestAReentrantCompleteDuringTheStopCallDoesNotWaitOnThePin(t *testing.T) {
	f := newFixture(t, nil)
	f.driver.autoComplete = true
	f.start(t, "Alice", "x")
	e, err := f.m.Stop(background, "Alice", "x", "model")
	if err != nil || e.State != StateStopped {
		t.Fatalf("Stop = %+v, %v, want stopped", e, err)
	}
	res := f.m.StopMany(background, "Alice", []string{"x"}, "model")
	if len(res) != 1 || res[0].Err != nil || res[0].Entry.State != StateStopped {
		t.Fatalf("StopMany = %+v", res)
	}
}

// Stop and StopMany of a handle that a lookup shows replaced answer ErrUnknownHandle, not the
// old handle's view, and leave the new handle's signal unread (AT-002 D47).
func TestStopDuringAReplacementLookupAnswersUnknownHandle(t *testing.T) {
	acts := []struct {
		name string
		act  func(t *testing.T, f *fixture)
	}{
		{"Stop", func(t *testing.T, f *fixture) {
			if e, err := f.m.Stop(background, "Alice", "x", "model"); !errors.Is(err, ErrUnknownHandle) {
				t.Errorf("Stop = %+v, %v, want ErrUnknownHandle", e, err)
			}
		}},
		{"StopMany", func(t *testing.T, f *fixture) {
			if res := f.m.StopMany(background, "Alice", []string{"x"}, "model"); len(res) != 1 || !errors.Is(res[0].Err, ErrUnknownHandle) {
				t.Errorf("StopMany = %+v, want ErrUnknownHandle", res)
			}
		}},
	}
	for _, a := range acts {
		t.Run(a.name+"/record read", func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "alice result"})
			if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
				t.Fatalf("Wait(Alice) = %+v, %v", res, err)
			}
			f.m.beforeStatusRead = func(id string) {
				f.m.beforeStatusRead = nil
				replaceWithBob(t, f, id, Result{Summary: "bob result"})
			}
			a.act(t, f)
			requireBobUnread(t, f, "x", a.name)
		})
		t.Run(a.name+"/detailer", func(t *testing.T) {
			f := newFixture(t, nil)
			d := &detailHookDriver{fakeDriver: fakeDriver{kind: "fake", m: f.m}}
			f.m.mu.Lock()
			f.m.drivers["fake"] = d
			f.m.mu.Unlock()
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "alice result"})
			d.detail = func(id string) string {
				d.detail = nil
				replaceWithBob(t, f, id, Result{Summary: "bob result"})
				return "live text"
			}
			a.act(t, f)
			requireBobUnread(t, f, "x", a.name)
		})
	}
}

// A terminal Stop or StopMany that flips nothing (the signal was read already) allocates no more
// for the protected consume than an unprotected one: the protect list is built only for flips.
func TestAConsumeThatFlipsNothingBuildsNoProtectList(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "Alice", "x")
	f.finish(t, "x", Result{Summary: "alice result"})
	if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
		t.Fatalf("Wait(Alice) = %+v, %v", res, err)
	}
	f.m.mu.Lock()
	ra := rowAttempt{f.m.rows["x"], f.m.rows["x"].attempt}
	f.m.mu.Unlock()
	plain := testing.AllocsPerRun(50, func() { f.m.consume(false, ra) })
	kept := testing.AllocsPerRun(50, func() { f.m.consume(true, ra) })
	if kept > plain {
		t.Fatalf("protected consume of a read row allocates %v, unprotected %v: want no more", kept, plain)
	}
}

// The wait after a stop is for the handle that was stopped: when it ended and another handle took
// its id, the wait is over, not held for the new handle's whole StopWait (AT-002 D45).
func TestTheStopWaitEndsWhenTheStoppedHandleIsReplacedByALiveOne(t *testing.T) {
	f := newFixture(t, nil)
	f.m.opts.StopWait = 10 * time.Second
	f.start(t, "Alice", "x")
	f.m.mu.Lock()
	ra := rowAttempt{f.m.rows["x"], f.m.rows["x"].attempt}
	f.m.mu.Unlock()
	endAndForget(t, f, "x")
	f.start(t, "Bob", "x")
	began := time.Now()
	f.m.awaitTerminal(background, ra)
	f.m.awaitAllTerminal(background, []stopTarget{{ra: ra}})
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the wait for the replaced handle took %v, want it over at once", took)
	}
}

// A target that ended and was reopened in place before its stop was sent is a new attempt of the
// same live row: the stop is not sent for it (AT-002 D45, D46), and the wait for it is over.
func TestAStopIsNotSentToAReopenedAttempt(t *testing.T) {
	f, d := idOnlyFixture(t)
	f.registerQueued(t, "Alice", "a")
	f.registerQueued(t, "Alice", "x")
	d.onStop = func(id string) {
		d.onStop = nil
		f.finish(t, "x", Result{State: StateLost, Reason: ReasonShutdown})
		if err := f.m.ReopenRecoveredQueued("x", "Alice", "fake"); err != nil {
			t.Errorf("ReopenRecoveredQueued = %v", err)
		}
	}
	res := f.m.StopMany(background, "Alice", []string{"a", "x"}, "model")
	if len(res) != 2 || !errors.Is(res[1].Err, ErrUnknownHandle) {
		t.Fatalf("StopMany = %+v, want ErrUnknownHandle for the reopened x", res)
	}
	if len(d.asked) != 1 || d.asked[0] != "a" {
		t.Fatalf("driver was asked to stop %v, want only a (not the reopened attempt of x)", d.asked)
	}
}

// The wait after a stop does not hold for a reopened attempt of the stopped row either.
func TestTheStopWaitEndsWhenTheStoppedHandleIsReopened(t *testing.T) {
	f := newFixture(t, nil)
	f.m.opts.StopWait = 10 * time.Second
	f.registerQueued(t, "Alice", "x")
	f.m.mu.Lock()
	ra := rowAttempt{f.m.rows["x"], f.m.rows["x"].attempt}
	f.m.mu.Unlock()
	f.finish(t, "x", Result{State: StateLost, Reason: ReasonShutdown})
	if err := f.m.ReopenRecoveredQueued("x", "Alice", "fake"); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	f.m.awaitTerminal(background, ra)
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the wait for the reopened handle took %v, want it over at once", took)
	}
}

// A handle whose earlier attempt has a driver stop call in flight is not reopened: the driver
// answers by id, so the call could stop the new attempt. The refusal is temporary (ErrStopInFlight),
// waits for nothing and changes nothing; once the call returned the reopen succeeds and the new
// attempt is queued and was never asked to stop (AT-002 AF-8-1).
func TestAReopenIsRefusedWhileAStopOfTheHandleIsInFlight(t *testing.T) {
	f, d := idOnlyFixture(t)
	f.registerQueued(t, "Alice", "x")
	inCall, release := make(chan struct{}), make(chan struct{})
	// The gate is released once, by a cleanup too, so a failing assert never leaves the stop
	// goroutine parked in the driver call.
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)
	d.onStop = func(string) {
		d.onStop = nil
		close(inCall)
		<-release
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		f.m.Stop(background, "Alice", "x", "model")
	}()
	select {
	case <-inCall:
	case <-stopped:
		t.Fatal("Stop returned without asking the driver to stop the handle")
	case <-time.After(5 * time.Second):
		t.Fatal("the driver was never asked to stop the handle")
	}
	// Attempt A ends (a server close) while the driver call is still running.
	f.finish(t, "x", Result{State: StateLost, Reason: ReasonShutdown})
	before := recordBytes(t, f, "x")
	// The refused reopen runs apart and is bounded: a reopen that waits on the stop pin fails the
	// test here instead of hanging it.
	refused := make(chan error, 1)
	go func() { refused <- f.m.ReopenRecoveredQueued("x", "Alice", "fake") }()
	select {
	case err := <-refused:
		if !errors.Is(err, ErrStopInFlight) {
			t.Fatalf("ReopenRecoveredQueued with a stop in flight = %v, want ErrStopInFlight", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reopen waited on the stop pin")
	}
	if after := recordBytes(t, f, "x"); !bytes.Equal(before, after) {
		t.Fatalf("the refused reopen changed the record:\nbefore %s\nafter  %s", before, after)
	}
	if e, err := f.m.Status("Alice", "x"); err != nil || e.State != StateLost {
		t.Fatalf("Status after the refusal = %+v, %v, want the handle still lost", e, err)
	}
	open()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the driver call was released")
	}
	if err := f.m.ReopenRecoveredQueued("x", "Alice", "fake"); err != nil {
		t.Fatalf("ReopenRecoveredQueued after the stop returned = %v", err)
	}
	requireReopened(t, f, "Alice", "x")
	if len(d.asked) != 1 {
		t.Fatalf("driver was asked %v, want the one stop of attempt A", d.asked)
	}
}
