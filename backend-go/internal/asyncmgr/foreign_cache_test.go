package asyncmgr

import (
	"bytes"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// A foreign check moves the cache only from the server it judged. Check X judged the old server
// and read the live record of B, which took the handle over; meanwhile other checks moved the
// cache to B and then to C, which reopened the handle. X, and a check Y that judged B and read
// B's record, must not move the cache back to B or end the handle as lost over C's live record
// (AT-002 D37).
func TestAStaleTakeOverObservationDoesNotRestoreAnOldForeignOwner(t *testing.T) {
	f, peers := foreignFixtureWith(t, func(f *fixture) { f.opts.Config.PeerCheckMs = 0 }, "h")
	a, b, c := ServerID{PID: 100, Start: 1}, ServerID{PID: 300, Start: 3}, ServerID{PID: 400, Start: 4}
	peers.set(100, false)
	peers.set(300, false)
	peers.set(400, true)

	// The first and the third foreign read park right after the record is read.
	type gate struct{ parked, release chan struct{} }
	gates := map[int32]*gate{1: {make(chan struct{}), make(chan struct{})}, 3: {make(chan struct{}), make(chan struct{})}}
	var reads atomic.Int32
	f.m.afterForeignRead = func(string) {
		if g := gates[reads.Add(1)]; g != nil {
			close(g.parked)
			<-g.release
		}
	}
	waitParked := func(n int32, what string) {
		t.Helper()
		select {
		case <-gates[n].parked:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never read the record", what)
		}
	}
	cacheIs := func(want ServerID, when string) {
		t.Helper()
		if got, ok := foreignServer(f, "h"); !ok || got != want {
			t.Fatalf("foreign server %s = %+v, %v, want %+v", when, got, ok, want)
		}
	}
	cacheIs(a, "at Open")

	takeOverBy(t, f, "h", b)
	doneX := make(chan struct{})
	go func() {
		f.m.checkForeign(true)
		close(doneX)
	}()
	waitParked(1, "the check of the old server")

	f.m.checkForeign(true) // moves the cache from the old server to B
	cacheIs(b, "after the second check")
	doneY := make(chan struct{})
	go func() {
		f.m.checkForeign(true)
		close(doneY)
	}()
	waitParked(3, "the check of B")

	takeOverBy(t, f, "h", c)
	f.m.checkForeign(true) // moves the cache from B to C
	cacheIs(c, "after the fourth check")
	before := recordBytes(t, f, "h")

	close(gates[1].release)
	<-doneX
	cacheIs(c, "after the stale check of the old server")
	close(gates[3].release)
	<-doneY
	cacheIs(c, "after the stale check of B")

	if after := recordBytes(t, f, "h"); !bytes.Equal(after, before) {
		t.Fatalf("record of the handle C runs changed by the stale checks:\nbefore %s\nafter  %s", before, after)
	}
	if e, err := f.m.Status("s1", "h"); err != nil || e.State.Terminal() {
		t.Fatalf("handle C runs = %+v, %v, want still live", e, err)
	}
}

// A dead server's handle whose record is gone is forgotten with its cache entry: a handle this
// server then registers under the same id is its own, not a foreign handle of the dead server
// that a later check would move to this server and end as lost (AT-002 D38).
func TestRegisterAfterTheDeadServersRecordIsGoneStartsAnOwnHandle(t *testing.T) {
	f, peers := foreignFixtureWith(t, func(f *fixture) { f.opts.Config.PeerCheckMs = 0 }, "h")
	peers.set(100, false)
	peers.set(200, false)
	if err := os.Remove(f.m.recordPath("h")); err != nil {
		t.Fatal(err)
	}

	if err := f.m.Register(Registration{ID: "h", Owner: "s1", Kind: "fake", Label: "again"}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if s, ok := foreignServer(f, "h"); ok {
		t.Fatalf("the new handle is cached as foreign of %+v", s)
	}
	before := recordBytes(t, f, "h")
	for range 3 {
		f.m.endDeadForeign()
	}
	if _, err := f.m.Stop(background, "s1", "h", "stopped"); errors.Is(err, ErrForeignHandle) {
		t.Fatalf("Stop of the own handle = %v, want it not refused as foreign", err)
	}
	if after := recordBytes(t, f, "h"); !bytes.Equal(after, before) {
		t.Fatalf("record of the own handle changed by the checks:\nbefore %s\nafter  %s", before, after)
	}
	if e, err := f.m.Status("s1", "h"); err != nil || e.State.Terminal() {
		t.Fatalf("own handle after the checks = %+v, %v, want still live", e, err)
	}
	if ok, err := f.m.Complete("h", Result{State: StateDone, OK: true, Summary: "answer"}); err != nil || !ok {
		t.Fatalf("its driver's Complete = %v, %v, want accepted", ok, err)
	}
	if e, err := f.m.Status("s1", "h"); err != nil || e.State != StateDone || e.Summary != "answer" {
		t.Fatalf("handle after its driver's end = %+v, %v", e, err)
	}
}
