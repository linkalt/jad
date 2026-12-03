package asyncmgr

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The index must not make startup read every record (see TestRestartOpensOnly...). This
// benchmark compares startup from a valid index with a rebuild from the records.
func BenchmarkOpenFromIndex(b *testing.B) { benchmarkOpen(b, false) }
func BenchmarkOpenRebuild(b *testing.B)   { benchmarkOpen(b, true) }

func benchmarkOpen(b *testing.B, rebuild bool) {
	cfg := DefaultConfig()
	cfg.KeepFinished, cfg.UnreadMax = 10_000, 10_000
	cfg.MaxHandles, cfg.MaxHandlesTotal = 20_000, 20_000
	clock := &fakeClock{t: time.Now()}
	dir := b.TempDir()
	opts := Options{Dir: dir, Config: cfg, Server: ServerID{PID: 1, Start: 1}, Now: clock.Now}
	m, err := Open(opts)
	if err != nil {
		b.Fatal(err)
	}
	d := &fakeDriver{kind: "fake", m: m}
	_ = m.AddDriver(d)
	const total = 5000
	for _, id := range names("h", total) {
		_ = m.Register(Registration{ID: id, Owner: "s1", Kind: "fake"})
		_, _ = m.Complete(id, Result{State: StateDone, OK: true})
	}
	for {
		if res, _ := m.Wait(background, "s1", nil, 0); len(res.Signals) == 0 {
			break
		}
	}
	m.Close()
	if rebuild {
		_ = os.Remove(filepath.Join(dir, indexFile))
	}
	b.ResetTimer()
	for range b.N {
		if rebuild {
			_ = os.Remove(filepath.Join(dir, indexFile))
		}
		m2, err := Open(opts)
		if err != nil {
			b.Fatal(err)
		}
		// Closing is not part of the startup being measured.
		b.StopTimer()
		m2.Close()
		b.StartTimer()
	}
}

func BenchmarkListPage10Of10kRows(b *testing.B) {
	cfg := DefaultConfig()
	cfg.KeepFinished, cfg.UnreadMax = 10_000, 10_000
	cfg.MaxHandles, cfg.MaxHandlesTotal = 20_000, 20_000
	clock := &fakeClock{t: time.Now()}
	m, err := Open(Options{Dir: b.TempDir(), Config: cfg, Now: clock.Now})
	if err != nil {
		b.Fatal(err)
	}
	// Closing is not part of the listing being measured.
	defer func() {
		b.StopTimer()
		m.Close()
	}()
	_ = m.AddDriver(&fakeDriver{kind: "fake", m: m})
	for _, id := range names("h", 10_000) {
		_ = m.Register(Registration{ID: id, Owner: "s1", Kind: "fake"})
		_, _ = m.Complete(id, Result{State: StateDone, OK: true})
	}
	b.ResetTimer()
	for range b.N {
		if _, err := m.List(ListQuery{Owner: "s1", State: "all"}); err != nil {
			b.Fatal(err)
		}
	}
}
