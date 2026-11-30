package native

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"jad/backend-go/internal/worktree"
)

// worktreeSweeps runs worktree.Sweep for each repository an isolated run of this process used,
// every worktree.base_cache_gc_interval_ms (worktree.Options.SweepInterval): one loop per
// common git directory however many managers use it, with the options of the first. A loop
// stops, and Close waits for it, when the last manager holding it closes.
var worktreeSweeps = worktreeSweepLoops{loops: make(map[string]*worktreeSweepLoop)}

type worktreeSweepLoops struct {
	mu    sync.Mutex
	loops map[string]*worktreeSweepLoop
}

// worktreeSweepLoop is the loop of one repository; users counts the managers holding it.
type worktreeSweepLoop struct {
	users int
	stop  context.CancelFunc
	done  chan struct{}
}

// hold starts the loop of common, or counts one more user of the one that runs.
func (l *worktreeSweepLoops) hold(common string, options worktree.Options) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if loop := l.loops[common]; loop != nil {
		loop.users++
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	loop := &worktreeSweepLoop{users: 1, stop: stop, done: make(chan struct{})}
	l.loops[common] = loop
	go loop.run(ctx, common, options)
}

// release counts one user less of common's loop; the last stops it and waits until it returned.
func (l *worktreeSweepLoops) release(common string) {
	l.mu.Lock()
	loop := l.loops[common]
	if loop == nil {
		l.mu.Unlock()
		return
	}
	loop.users--
	if loop.users > 0 {
		l.mu.Unlock()
		return
	}
	delete(l.loops, common)
	l.mu.Unlock()
	loop.stop()
	<-loop.done
}

// running reports whether common has a loop.
func (l *worktreeSweepLoops) running(common string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loops[common] != nil
}

// run sweeps common at once (a crashed creation an earlier server left in a repository no
// stored run names is found so), then every options.SweepInterval until ctx ends; a sweep in
// progress ends with ctx.
func (loop *worktreeSweepLoop) run(ctx context.Context, common string, options worktree.Options) {
	defer close(loop.done)
	ticker := time.NewTicker(options.SweepInterval)
	defer ticker.Stop()
	for {
		sweepWorktrees(ctx, common, options)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepWorktrees runs worktree.Sweep for common and logs what it removed.
func sweepWorktrees(ctx context.Context, common string, options worktree.Options) {
	for _, dir := range worktree.Sweep(ctx, common, options) {
		slog.Default().Info("removed the overlay folder of an isolated run whose creation a crash cut off", "common", common, "overlay", dir)
	}
}

// holdWorktreeSweep makes the manager a user of common's sweep loop until it closes; nothing
// when options.SweepInterval is zero, the manager is closed or already holds it.
func (m *SubagentManager) holdWorktreeSweep(common string, options worktree.Options) {
	if common == "" || options.SweepInterval <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if _, held := m.sweeps[common]; held {
		return
	}
	if m.sweeps == nil {
		m.sweeps = make(map[string]struct{})
	}
	m.sweeps[common] = struct{}{}
	worktreeSweeps.hold(common, options)
}

// releaseWorktreeSweeps lets go of every sweep loop the manager holds (Close).
func (m *SubagentManager) releaseWorktreeSweeps() {
	m.mu.Lock()
	sweeps := m.sweeps
	m.sweeps = nil
	m.mu.Unlock()
	for common := range sweeps {
		worktreeSweeps.release(common)
	}
}
