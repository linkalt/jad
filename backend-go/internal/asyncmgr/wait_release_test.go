package asyncmgr

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitWithReleaseWakesAndLeavesLiveHandlesRunning(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "a")
	f.start(t, "s1", "b")

	release := make(chan struct{})
	var onWaitCalls atomic.Int32
	onWaitEntered := make(chan struct{})

	type waitOut struct {
		res WaitResult
		err error
	}
	done := make(chan waitOut, 1)
	go func() {
		res, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, release, func() {
			onWaitCalls.Add(1)
			// Must run outside mu/ioMu: Counts acquires mu.
			if c := f.m.Counts("s1"); c.Active != 2 {
				t.Errorf("Counts inside onWait = %+v, want Active 2", c)
			}
			close(onWaitEntered)
		})
		done <- waitOut{res: res, err: err}
	}()

	select {
	case <-onWaitEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("onWait was not called")
	}
	close(release)

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("WaitWithRelease error = %v", out.err)
		}
		if !out.res.Released || len(out.res.Signals) != 0 || out.res.Pending != 2 {
			t.Fatalf("WaitWithRelease = %+v, want Released=true Signals=0 Pending=2", out.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitWithRelease did not wake on release")
	}
	if onWaitCalls.Load() != 1 {
		t.Fatalf("onWait called %d times, want 1", onWaitCalls.Load())
	}
	if got := f.m.Counts("s1"); got.Active != 2 {
		t.Fatalf("live handles changed after release: %+v", got)
	}
	f.finish(t, "a", Result{})
	res, err := f.m.Wait(background, "s1", nil, time.Second)
	if err != nil || res.Released || len(res.Signals) != 1 || res.Signals[0].ID != "a" {
		t.Fatalf("follow-up Wait = %+v, %v", res, err)
	}
}

func TestWaitWithReleaseDoesNotCallOnWaitOnImmediateReturn(t *testing.T) {
	t.Run("nothing pending", func(t *testing.T) {
		f := newFixture(t, nil)
		called := false
		res, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, make(chan struct{}), func() { called = true })
		if err != nil || called || res.Released || res.Pending != 0 {
			t.Fatalf("got res=%+v err=%v called=%v", res, err, called)
		}
	})
	t.Run("zero wait poll", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "s1", "a")
		called := false
		res, err := f.m.WaitWithRelease(background, "s1", nil, 0, make(chan struct{}), func() { called = true })
		if err != nil || called || res.Released || res.Pending != 1 {
			t.Fatalf("got res=%+v err=%v called=%v", res, err, called)
		}
	})
	t.Run("immediate signal", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "s1", "a")
		f.finish(t, "a", Result{})
		called := false
		res, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, make(chan struct{}), func() { called = true })
		if err != nil || called || res.Released || len(res.Signals) != 1 {
			t.Fatalf("got res=%+v err=%v called=%v", res, err, called)
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "s1", "a")
		ctx, cancel := context.WithCancel(background)
		cancel()
		called := false
		_, err := f.m.WaitWithRelease(ctx, "s1", nil, time.Minute, make(chan struct{}), func() { called = true })
		if !errors.Is(err, context.Canceled) || called {
			t.Fatalf("got err=%v called=%v", err, called)
		}
	})
	t.Run("spurious changed calls onWait only once", func(t *testing.T) {
		f := newFixture(t, nil)
		f.start(t, "s1", "a")
		release := make(chan struct{})
		var calls atomic.Int32
		entered := make(chan struct{})
		done := make(chan WaitResult, 1)
		go func() {
			res, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, release, func() {
				if calls.Add(1) == 1 {
					close(entered)
				}
			})
			if err != nil {
				t.Errorf("WaitWithRelease error = %v", err)
			}
			done <- res
		}()
		<-entered
		// Trigger manager-wide changed notifications for another owner.
		f.start(t, "s2", "other")
		f.finish(t, "other", Result{})
		time.Sleep(15 * time.Millisecond)
		close(release)
		res := <-done
		if !res.Released {
			t.Fatalf("got %+v, want Released=true", res)
		}
		if calls.Load() != 1 {
			t.Fatalf("onWait calls = %d, want 1", calls.Load())
		}
	})
}

func TestWaitWithReleaseDrainsConcurrentSignalWithoutDropping(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "a")
	f.start(t, "s1", "b")

	release := make(chan struct{})
	entered := make(chan struct{})
	f.m.beforeWaitRelease = func() {
		f.finish(t, "a", Result{})
	}
	defer func() { f.m.beforeWaitRelease = nil }()

	type waitOut struct {
		res WaitResult
		err error
	}
	done := make(chan waitOut, 1)
	go func() {
		res, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, release, func() {
			close(entered)
		})
		done <- waitOut{res: res, err: err}
	}()
	<-entered
	close(release)

	out := <-done
	if out.err != nil {
		t.Fatalf("WaitWithRelease error = %v", out.err)
	}
	if !out.res.Released || len(out.res.Signals) != 1 || out.res.Signals[0].ID != "a" || out.res.Pending != 1 {
		t.Fatalf("WaitWithRelease = %+v, want Released=true with signal a and Pending=1", out.res)
	}
	// Signal a must already be consumed on disk and never delivered twice.
	next, err := f.m.Wait(background, "s1", nil, 0)
	if err != nil || len(next.Signals) != 0 || next.Pending != 1 {
		t.Fatalf("follow-up poll = %+v, %v; want no duplicate signal", next, err)
	}
}

func TestWaitWithReleaseCancelledDuringReleaseConsumesNothing(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "a")
	ctx, cancel := context.WithCancel(background)
	defer cancel()

	release := make(chan struct{})
	entered := make(chan struct{})
	f.m.beforeWaitRelease = func() {
		f.finish(t, "a", Result{})
		cancel()
	}
	defer func() { f.m.beforeWaitRelease = nil }()

	errs := make(chan error, 1)
	go func() {
		_, err := f.m.WaitWithRelease(ctx, "s1", nil, time.Minute, release, func() {
			close(entered)
		})
		errs <- err
	}()
	<-entered
	close(release)

	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	res, err := f.m.Wait(background, "s1", nil, 0)
	if err != nil || len(res.Signals) != 1 || res.Signals[0].ID != "a" {
		t.Fatalf("follow-up Wait = %+v, %v; want signal a still unread", res, err)
	}
}

func TestWaitWithReleaseClosedManagerDuringReleaseReturnsErrClosed(t *testing.T) {
	f := newFixture(t, nil)
	f.driver.autoComplete = true
	f.start(t, "s1", "a")

	release := make(chan struct{})
	entered := make(chan struct{})
	f.m.beforeWaitRelease = func() {
		f.m.Close()
	}
	defer func() { f.m.beforeWaitRelease = nil }()

	errs := make(chan error, 1)
	go func() {
		_, err := f.m.WaitWithRelease(background, "s1", nil, time.Minute, release, func() {
			close(entered)
		})
		errs <- err
	}()
	<-entered
	close(release)

	if err := <-errs; !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v, want ErrClosed", err)
	}
}

func TestWaitWithReleaseConcurrentSignalRace(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.MaxHandles, c.MaxHandlesTotal, c.KeepFinished, c.UnreadMax = 500, 500, 500, 500
	})
	const rounds = 40
	var delivered sync.Map

	for i := range rounds {
		id := names("r", rounds)[i]
		f.start(t, "s1", id)
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(background)

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			res, err := f.m.WaitWithRelease(ctx, "s1", []string{id}, 15*time.Millisecond, release, nil)
			if err == nil {
				for _, sig := range res.Signals {
					if _, dup := delivered.LoadOrStore(sig.ID, true); dup {
						t.Errorf("duplicate delivery for %s", sig.ID)
					}
				}
			}
		}()
		go func() {
			defer wg.Done()
			f.finish(t, id, Result{})
		}()
		go func() {
			defer wg.Done()
			if i%3 == 0 {
				cancel()
			} else {
				close(release)
			}
		}()
		wg.Wait()
		cancel()
	}

	// Drain any remaining unread signals and verify every handle was delivered exactly once.
	for range 10 {
		res, err := f.m.Wait(background, "s1", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, sig := range res.Signals {
			if _, dup := delivered.LoadOrStore(sig.ID, true); dup {
				t.Errorf("duplicate delivery during drain for %s", sig.ID)
			}
		}
		if len(res.Signals) == 0 {
			break
		}
	}
	for _, id := range names("r", rounds) {
		if _, ok := delivered.Load(id); !ok {
			t.Fatalf("signal %s was lost", id)
		}
	}
}
