package asyncmgr

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A repeat Close must not return before the first one has written the final index and shut
// the folder: its caller may exit, or reopen the folder, as soon as Close returns.
func TestRepeatCloseWaitsForTheFirstCloseToShutTheFolder(t *testing.T) {
	f := newFixture(t, nil)
	f.opts.StopWait = 20 * time.Millisecond
	f.m.Close()
	f.open(t)
	f.start(t, "s1", "late")
	claimed, release := make(chan struct{}), make(chan struct{})
	f.m.beforeCompleteWrite = func(string) {
		close(claimed)
		<-release
	}
	go func() { _, _ = f.m.Complete("late", Result{State: StateDone, OK: true, Summary: "the result"}) }()
	<-claimed
	first, second := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(first)
		f.m.Close()
	}()
	poll(t, "the first Close to claim the shutdown", f.closing)
	go func() {
		defer close(second)
		f.m.Close()
	}()
	// The first Close is held by the claimed Complete, long past the stop wait.
	select {
	case <-first:
		t.Fatal("the first Close returned while a Complete was still writing")
	case <-second:
		t.Fatal("a repeat Close returned before the first one shut the folder")
	case <-time.After(10 * f.opts.StopWait):
	}
	close(release)
	<-first
	<-second
	f.m.ioMu.Lock()
	shut := f.m.ioClosed
	f.m.ioMu.Unlock()
	if !shut {
		t.Fatal("the folder is not shut after Close returned")
	}
	if row, ok := indexRowOf(t, f, "late"); !ok || row.State != StateDone || !row.Unread {
		t.Fatalf("final index row = %+v (present %v), want the done result", row, ok)
	}
	// A Close after both is immediate.
	f.m.Close()
}

// Close stops a handle of a keyed driver the way every cancel does, with the handle's key.
func TestCloseStopsAKeyedDriversHandleWithItsKey(t *testing.T) {
	f := newFixture(t, nil)
	d := keyedDriver{&fakeDriver{kind: "keyed", m: f.m, autoComplete: true}}
	if err := f.m.AddDriver(d); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Register(Registration{ID: "k1", Owner: "s1", Kind: "keyed", Key: "run#1"}); err != nil {
		t.Fatal(err)
	}
	f.m.Close()
	want := []string{"k1:run#1/" + ReasonShutdown}
	if got := d.stopped(); !slices.Equal(got, want) {
		t.Fatalf("driver stops at Close = %v, want %v", got, want)
	}
}

// writeIndex that passes the closed check just before Close shuts the folder must not arm a
// delayed flush: nothing may write the index, or hold a timer, after Close.
func TestWriteIndexRacingCloseArmsNoFlushTimer(t *testing.T) {
	f := newFixture(t, slowIndex)
	f.m.beforeIndexSchedule = func() {
		f.m.beforeIndexSchedule = nil
		f.m.shutFiles()
		_ = os.Remove(filepath.Join(f.dir, indexFile))
	}
	f.m.writeIndex()
	f.m.flushMu.Lock()
	timer := f.m.flushTimer
	f.m.flushMu.Unlock()
	if timer != nil {
		timer.Stop()
		t.Fatal("a delayed index flush was armed after the folder was shut")
	}
	if indexExists(f.dir) {
		t.Fatal("index.json was written after the folder was shut")
	}
}
