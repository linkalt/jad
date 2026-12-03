package asyncmgr

import (
	"errors"
	"testing"
)

// replaceWithBob forgets Alice's finished handle id and lets Bob register and end the same id,
// the way a session delete followed by a new handle does while a call of Alice's is between its
// authorisation and its action (AT-002 D43).
func replaceWithBob(t *testing.T, f *fixture, id string, res Result) {
	t.Helper()
	f.m.DeleteOwnersWithPrefix("Alice", "test")
	f.start(t, "Bob", id)
	f.finish(t, id, res)
}

// requireBobUnread checks that Bob's handle id was left alone: still unread, still counted, and
// delivered by his next wait; Alice has nothing.
func requireBobUnread(t *testing.T, f *fixture, id, when string) {
	t.Helper()
	if c := f.m.Counts("Bob"); c.Total != 1 || c.Unread != 1 || c.Active != 0 {
		t.Fatalf("%s: Counts(Bob) = %+v, want one unread handle", when, c)
	}
	if c := f.m.Counts("Alice"); c.Total != 0 || c.Unread != 0 {
		t.Fatalf("%s: Counts(Alice) = %+v, want zero", when, c)
	}
	res, err := f.m.Wait(background, "Bob", nil, 0)
	if err != nil || len(res.Signals) != 1 || res.Signals[0].ID != id || res.Signals[0].Summary != "bob result" {
		t.Fatalf("%s: Wait(Bob) = %+v, %v, want his signal", when, res, err)
	}
}

// The running record MarkRunning writes after it unlocks is its own generation's: when the id
// was forgotten and registered again meanwhile, Bob's record is not overwritten with Alice's.
func TestMarkRunningDoesNotOverwriteTheRecordOfAReusedID(t *testing.T) {
	f := newFixture(t, nil)
	if err := f.m.Register(Registration{ID: "q", Owner: "Alice", Kind: "fake", Queued: true}); err != nil {
		t.Fatal(err)
	}
	f.m.beforeRunningWrite = func(id string) {
		f.m.beforeRunningWrite = nil
		f.finish(t, id, Result{Summary: "alice result"})
		if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
			t.Errorf("Wait(Alice) = %+v, %v, want her signal", res, err)
		}
		f.m.DeleteOwnersWithPrefix("Alice", "test")
		if err := f.m.Register(Registration{ID: id, Owner: "Bob", Kind: "fake", Queued: true}); err != nil {
			t.Errorf("Register(Bob) = %v", err)
		}
	}
	f.m.MarkRunning("q")
	_, state, started, ok := f.m.LiveInfo("Bob", "q")
	if !ok || state != StateQueued {
		t.Fatalf("LiveInfo(Bob) = %v, %v, want his queued handle", state, ok)
	}
	rec, err := f.m.readRecord("q")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Owner != "Bob" || rec.State != StateQueued || !rec.StartedAt.Equal(started) {
		t.Fatalf("record on disk = owner %s, %s, started %v; want Bob's queued record started %v", rec.Owner, rec.State, rec.StartedAt, started)
	}
	// A restart gives the id to Bob, with his start, not to Alice (AT-002 AF-7-7).
	f.crashAndRestartAs(t, 200)
	if _, err := f.m.Status("Alice", "q"); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("Status(Alice) after the restart error = %v, want ErrUnknownHandle", err)
	}
	if e, err := f.m.Status("Bob", "q"); err != nil || e.State != StateLost {
		t.Fatalf("Status(Bob) after the restart = %+v, %v, want his handle, lost", e, err)
	}
	if after, err := f.m.readRecord("q"); err != nil || after.Owner != "Bob" || !after.StartedAt.Equal(started) {
		t.Fatalf("record after the restart = %+v, %v, want Bob's, started %v", after, err, started)
	}
}

// Status shows the handle its caller owns: the record it reads after it unlocks is used only if
// it is that handle's, and the Detailer's live text only while the row still holds the id.
func TestStatusNeverShowsAnotherGenerationOfAReusedID(t *testing.T) {
	t.Run("record read after unlock", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "Alice", "x")
		f.finish(t, "x", Result{Summary: "alice result"})
		if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
			t.Fatalf("Wait(Alice) = %+v, %v, want her signal", res, err)
		}
		f.m.beforeStatusRead = func(id string) {
			f.m.beforeStatusRead = nil
			replaceWithBob(t, f, id, Result{Summary: "bob result", Ref: "/r/bob.txt"})
		}
		e, err := f.m.Status("Alice", "x")
		if err != nil {
			t.Fatalf("Status(Alice) error = %v, want her own view of the handle", err)
		}
		if e.ID != "x" || e.State != StateDone || e.Label != "job x" || e.Summary != "" || e.Ref != "" {
			t.Fatalf("Status(Alice) = %+v, want her compact view without Bob's summary or ref", e)
		}
		if e, err := f.m.Status("Bob", "x"); err != nil || e.Summary != "bob result" || e.Ref != "/r/bob.txt" {
			t.Fatalf("Status(Bob) = %+v, %v, want his result", e, err)
		}
	})
	t.Run("live text of a driver", func(t *testing.T) {
		f := newFixture(t, nil)
		d := &detailHookDriver{fakeDriver: fakeDriver{kind: "fake", m: f.m}}
		f.m.mu.Lock()
		f.m.drivers["fake"] = d
		f.m.mu.Unlock()
		f.start(t, "Alice", "x")
		d.detail = func(id string) string {
			d.detail = nil
			f.finish(t, id, Result{Summary: "alice result"})
			if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
				t.Errorf("Wait(Alice) = %+v, %v, want her signal", res, err)
			}
			replaceWithBob(t, f, id, Result{Summary: "bob result"})
			return "live text of Bob's handle"
		}
		e, err := f.m.Status("Alice", "x")
		if err != nil {
			t.Fatalf("Status(Alice) error = %v, want her own view of the handle", err)
		}
		if e.ID != "x" || e.State != StateRunning || e.Label != "job x" || e.Summary != "" {
			t.Fatalf("Status(Alice) = %+v, want her in-memory view without the live text of Bob's handle", e)
		}
	})
}

// A record that is another generation of the id on disk is not used for the row that is still
// current: the entry is the row's own view. The row stays current here and only the file's
// owner, kind or start change, so each of the three comparisons is needed (AT-002 AF-7-7).
func TestStatusOfACompactRowIgnoresAFileOfAnotherGeneration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"owner", func(r *Record) { r.Owner = "Bob" }},
		{"kind", func(r *Record) { r.Kind = "other" }},
		{"start", func(r *Record) { r.StartedAt = r.StartedAt.Add(-1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "alice result"})
			if res, err := f.m.Wait(background, "Alice", nil, 0); err != nil || len(res.Signals) != 1 {
				t.Fatalf("Wait(Alice) = %+v, %v, want her signal", res, err)
			}
			f.m.beforeStatusRead = func(id string) {
				f.m.beforeStatusRead = nil
				rec, err := f.m.readRecord(id)
				if err != nil {
					t.Errorf("readRecord = %v", err)
					return
				}
				tc.change(&rec)
				rec.Summary = "other generation"
				if err := f.m.writeRecord(rec); err != nil {
					t.Errorf("writeRecord = %v", err)
				}
			}
			e, err := f.m.Status("Alice", "x")
			if err != nil || e.State != StateDone || e.Label != "job x" || e.Summary != "" {
				t.Fatalf("Status(Alice) = %+v, %v, want her compact view, not the file's", e, err)
			}
		})
	}
}

// detailHookDriver is a Detailer whose live text is decided by the test.
type detailHookDriver struct {
	fakeDriver
	detail func(id string) string
}

func (d *detailHookDriver) Detail(id string, _ int) string {
	if d.detail == nil {
		return ""
	}
	return d.detail(id)
}

// A consume of Alice's handle that was authorised before the id changed hands never marks the
// handle Bob registered under it: his signal stays unread and his wait still delivers it.
func TestConsumeOfAForgottenHandleLeavesTheReusedIDAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(t *testing.T, f *fixture)
	}{
		{"Stop", func(t *testing.T, f *fixture) {
			e, err := f.m.Stop(background, "Alice", "x", "model")
			if err != nil || e.State != StateDone || e.Summary != "alice result" {
				t.Errorf("Stop(Alice) = %+v, %v, want her terminal entry", e, err)
			}
		}},
		{"StopMany", func(t *testing.T, f *fixture) {
			res := f.m.StopMany(background, "Alice", []string{"x"}, "model")
			if len(res) != 1 || res[0].Err != nil || res[0].Entry.State != StateDone {
				t.Errorf("StopMany(Alice) = %+v, want her terminal entry", res)
			}
		}},
		{"MarkRead", func(t *testing.T, f *fixture) { f.m.MarkRead("Alice", "x") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "Alice", "x")
			f.finish(t, "x", Result{Summary: "alice result"})
			f.m.beforeConsume = func() {
				f.m.beforeConsume = nil
				replaceWithBob(t, f, "x", Result{Summary: "bob result"})
			}
			tc.act(t, f)
			if f.m.beforeConsume != nil {
				t.Fatal("the consume was never reached")
			}
			requireBobUnread(t, f, "x", tc.name)
		})
	}
}

// stopHookDriver runs a test's code when the manager asks it to stop a handle.
type stopHookDriver struct {
	fakeDriver
	onStop func(id string)
	detail func(id string) string
}

func (d *stopHookDriver) Stop(id, _ string) { d.onStop(id) }

func (d *stopHookDriver) Detail(id string, _ int) string {
	if d.detail == nil {
		return ""
	}
	return d.detail(id)
}

// A Stop whose handle ended and was replaced by a new handle of the same owner under the same id
// reports its handle as gone: it neither returns nor consumes the new handle.
func TestStopOfAHandleReplacedUnderTheSameIDByTheSameOwnerReportsItGone(t *testing.T) {
	for _, text := range replacedDetailTexts {
		t.Run(text.name, func(t *testing.T) { stopOfAReplacedHandle(t, text.text) })
	}
}

// replacedDetailTexts are the answers of the Detailer asked while the handle is replaced: a live
// text, and none (the check of the handle must not depend on the driver having answered, AF-8-3).
var replacedDetailTexts = []struct{ name, text string }{{"live text", "live text"}, {"empty text", ""}}

func stopOfAReplacedHandle(t *testing.T, text string) {
	f := newFixture(t, nil)
	d := &stopHookDriver{fakeDriver: fakeDriver{kind: "fake", m: f.m}}
	f.m.mu.Lock()
	f.m.drivers["fake"] = d
	f.m.mu.Unlock()
	f.start(t, "Alice", "x")
	d.onStop = func(id string) { f.finish(t, id, Result{Summary: "first"}) }
	// The id cannot be taken inside the stop call (it is pinned, D45): the same owner replaces the
	// handle while the status lookup that follows runs.
	d.detail = func(id string) string {
		d.detail = nil
		f.m.DeleteOwnersWithPrefix("Alice", "test")
		f.start(t, "Alice", id)
		f.finish(t, id, Result{Summary: "second"})
		return text
	}
	if e, err := f.m.Stop(background, "Alice", "x", "model"); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("Stop = %+v, %v, want ErrUnknownHandle for the replaced handle", e, err)
	}
	res, err := f.m.Wait(background, "Alice", nil, 0)
	if err != nil || len(res.Signals) != 1 || res.Signals[0].Summary != "second" {
		t.Fatalf("Wait(Alice) = %+v, %v, want the new handle's signal still unread", res, err)
	}
}

// StopMany reports a handle replaced under the same id by the same owner as gone, like Stop.
func TestStopManyOfAHandleReplacedUnderTheSameIDByTheSameOwnerReportsItGone(t *testing.T) {
	for _, text := range replacedDetailTexts {
		t.Run(text.name, func(t *testing.T) { stopManyOfAReplacedHandle(t, text.text) })
	}
}

func stopManyOfAReplacedHandle(t *testing.T, text string) {
	f := newFixture(t, nil)
	d := &stopHookDriver{fakeDriver: fakeDriver{kind: "fake", m: f.m}}
	f.m.mu.Lock()
	f.m.drivers["fake"] = d
	f.m.mu.Unlock()
	f.start(t, "Alice", "x")
	d.onStop = func(id string) { f.finish(t, id, Result{Summary: "first"}) }
	// The id cannot be taken inside the stop call (it is pinned, D45): the same owner replaces the
	// handle while the status lookup that follows runs.
	d.detail = func(id string) string {
		d.detail = nil
		f.m.DeleteOwnersWithPrefix("Alice", "test")
		f.start(t, "Alice", id)
		f.finish(t, id, Result{Summary: "second"})
		return text
	}
	res := f.m.StopMany(background, "Alice", []string{"x"}, "model")
	if len(res) != 1 || !errors.Is(res[0].Err, ErrUnknownHandle) {
		t.Fatalf("StopMany = %+v, want ErrUnknownHandle for the replaced handle", res)
	}
	sig, err := f.m.Wait(background, "Alice", nil, 0)
	if err != nil || len(sig.Signals) != 1 || sig.Signals[0].Summary != "second" {
		t.Fatalf("Wait(Alice) = %+v, %v, want the new handle's signal still unread", sig, err)
	}
}
