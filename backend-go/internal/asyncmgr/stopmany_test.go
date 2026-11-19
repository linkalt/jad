package asyncmgr

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestStopManyStopsEveryHandleInInputOrderAndConsumesTheirSignals(t *testing.T) {
	f := newFixture(t, nil)
	f.driver.autoComplete = true
	for _, id := range []string{"a", "b", "c"} {
		f.start(t, "s1", id)
	}
	got := f.m.StopMany(background, "s1", []string{"c", "a", "b"}, "model")
	if len(got) != 3 {
		t.Fatalf("StopMany returned %d results, want 3", len(got))
	}
	for i, id := range []string{"c", "a", "b"} {
		if got[i].ID != id || got[i].Err != nil || got[i].Entry.ID != id || got[i].Entry.State != StateStopped || got[i].Entry.Reason != "model" {
			t.Fatalf("result %d = %+v, want %s stopped", i, got[i], id)
		}
	}
	if stops := f.driver.stopped(); len(stops) != 3 {
		t.Fatalf("driver stops = %v, want one per handle", stops)
	}
	if res, _ := f.m.Wait(background, "s1", nil, 0); len(res.Signals) != 0 {
		t.Fatalf("Wait after StopMany = %v, want every signal consumed", ids(res.Signals))
	}
	again := f.m.StopMany(background, "s1", []string{"a", "b"}, "model")
	if again[0].Err != nil || again[0].Entry.State != StateStopped || again[1].Entry.State != StateStopped || len(f.driver.stopped()) != 3 {
		t.Fatalf("second StopMany = %+v, driver stops %v", again, f.driver.stopped())
	}
}

func TestStopManySharesOneStopWaitAcrossSlowHandles(t *testing.T) {
	f := newFixture(t, nil)
	const wait = 200 * time.Millisecond
	f.opts.StopWait = wait
	f.m.opts.StopWait = wait
	for _, id := range []string{"a", "b", "c"} {
		f.start(t, "s1", id)
	}
	began := time.Now()
	got := f.m.StopMany(background, "s1", []string{"a", "b", "c"}, "model")
	took := time.Since(began)
	if took >= 2*wait {
		t.Fatalf("StopMany of 3 slow handles took %v, want about one StopWait (%v)", took, wait)
	}
	if len(f.driver.stopped()) != 3 {
		t.Fatalf("driver stops = %v, want all three signaled", f.driver.stopped())
	}
	for _, r := range got {
		if r.Err != nil || r.Entry.State.Terminal() {
			t.Fatalf("result %+v, want the live entry", r)
		}
	}
	f.finish(t, "b", Result{State: StateStopped})
	res, _ := f.m.Wait(background, "s1", nil, 0)
	if !reflect.DeepEqual(ids(res.Signals), []string{"b"}) {
		t.Fatalf("Wait after a slow StopMany = %v, want the late signal of b", ids(res.Signals))
	}
}

func TestStopManyReturnsEarlyOnceEverySignaledHandleEnded(t *testing.T) {
	f := newFixture(t, nil)
	f.driver.autoComplete = true
	f.opts.StopWait = 10 * time.Second
	f.m.opts.StopWait = f.opts.StopWait
	f.start(t, "s1", "a")
	f.start(t, "s1", "b")
	began := time.Now()
	f.m.StopMany(background, "s1", []string{"a", "b"}, "model")
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("StopMany took %v, want it to return when the handles ended", took)
	}
}

func TestStopManyReportsEachHandleOutcomeInAMixedBatch(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "theirs")
	f.abandon()
	f.opts.Server = ServerID{PID: 200, Start: 2}
	f.opts.ServerAlive = func(id ServerID) bool { return id.PID == 100 }
	f.open(t)
	f.driver.autoComplete = true
	f.start(t, "s1", "live")
	f.start(t, "s1", "ended")
	f.finish(t, "ended", Result{Summary: "hi"})
	f.start(t, "s2", "other")

	got := f.m.StopMany(background, "s1", []string{"live", "ended", "missing", "other", "theirs"}, "model")
	if len(got) != 5 {
		t.Fatalf("StopMany returned %d results, want 5", len(got))
	}
	if got[0].Err != nil || got[0].Entry.State != StateStopped {
		t.Fatalf("live = %+v, want stopped", got[0])
	}
	if got[1].Err != nil || got[1].Entry.State != StateDone || got[1].Entry.Summary != "hi" {
		t.Fatalf("ended = %+v, want its done entry", got[1])
	}
	if !errors.Is(got[2].Err, ErrUnknownHandle) || !errors.Is(got[3].Err, ErrUnknownHandle) {
		t.Fatalf("missing/other = %v / %v, want ErrUnknownHandle", got[2].Err, got[3].Err)
	}
	if !errors.Is(got[4].Err, ErrForeignHandle) {
		t.Fatalf("theirs = %v, want ErrForeignHandle", got[4].Err)
	}
	for i, id := range []string{"live", "ended", "missing", "other", "theirs"} {
		if got[i].ID != id {
			t.Fatalf("result %d ID = %q, want %q", i, got[i].ID, id)
		}
	}
	if stops := f.driver.stopped(); !reflect.DeepEqual(stops, []string{"live:model"}) {
		t.Fatalf("driver stops = %v, want only live", stops)
	}
	if res, _ := f.m.Wait(background, "s1", nil, 0); len(res.Signals) != 0 {
		t.Fatalf("Wait = %v, want the ended signal consumed too", ids(res.Signals))
	}
}

func TestStopManySignalsADuplicatedIDOnce(t *testing.T) {
	f := newFixture(t, nil)
	f.driver.autoComplete = true
	f.start(t, "s1", "a")
	got := f.m.StopMany(background, "s1", []string{"a", "a"}, "model")
	if len(got) != 2 {
		t.Fatalf("StopMany returned %d results, want one per input id", len(got))
	}
	for i, r := range got {
		if r.ID != "a" || r.Err != nil || r.Entry.State != StateStopped {
			t.Fatalf("result %d = %+v", i, r)
		}
	}
	if stops := f.driver.stopped(); len(stops) != 1 {
		t.Fatalf("driver stops = %v, want one", stops)
	}
}

func TestStopManyWithNoIDsOrACanceledContextReturnsAtOnce(t *testing.T) {
	f := newFixture(t, nil)
	if got := f.m.StopMany(background, "s1", nil, "model"); len(got) != 0 {
		t.Fatalf("StopMany(nil) = %+v, want none", got)
	}
	f.opts.StopWait = 10 * time.Second
	f.m.opts.StopWait = f.opts.StopWait
	f.start(t, "s1", "a")
	ctx, cancel := context.WithCancel(background)
	cancel()
	began := time.Now()
	got := f.m.StopMany(ctx, "s1", []string{"a"}, "model")
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("StopMany with a canceled context took %v", took)
	}
	if len(got) != 1 || got[0].Err != nil || got[0].Entry.State.Terminal() {
		t.Fatalf("StopMany = %+v, want the live entry", got)
	}
}
