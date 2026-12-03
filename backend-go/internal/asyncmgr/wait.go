package asyncmgr

import (
	"context"
	"fmt"
	"time"
)

// WaitResult is the outcome of Wait. Signals is empty on timeout, cancellation-free
// polls and when nothing is pending.
type WaitResult struct {
	Signals []Entry
	// More is true when ready signals remain queued after the count or byte limit.
	More bool
	// Pending is the number of live handles in scope after the call.
	Pending int
	// Dropped counts unread signals lost to the unread cap or TTL since the last report.
	Dropped int
	// Released is true when WaitWithRelease ended because the release channel fired.
	Released bool
}

// Wait returns as soon as the owner has at least one unread signal, and then returns all
// signals ready at that moment, oldest first, up to wait_max_signals and the response
// byte budget; the rest stay queued (More). ids narrows the scope to those handles; an id
// the owner does not have is ErrUnknownHandle. With nothing live and nothing queued, or
// with wait <= 0, it returns at once. A cancelled ctx returns ctx.Err() and consumes
// nothing.
func (m *Manager) Wait(ctx context.Context, owner string, ids []string, wait time.Duration) (WaitResult, error) {
	return m.WaitWithRelease(ctx, owner, ids, wait, nil, nil)
}

// WaitWithRelease behaves like Wait, and also wakes when release is closed or receives
// while blocking. When release fires, it drains any ready signals under ioMu/mu, sets
// result.Released = true, and returns without stopping live handles. If onWait is non-nil,
// it is called once outside locks only when genuinely entering the blocking select.
func (m *Manager) WaitWithRelease(ctx context.Context, owner string, ids []string, wait time.Duration, release <-chan struct{}, onWait func()) (WaitResult, error) {
	m.endDeadForeign()
	var scope map[string]rowAttempt
	var unknown error
	m.commit(false, func() pruneWork {
		if len(ids) > 0 {
			scope = make(map[string]rowAttempt, len(ids))
			for _, id := range ids {
				r := m.rows[id]
				if r == nil || r.owner != owner {
					unknown = fmt.Errorf("%w: %q", ErrUnknownHandle, id)
					return pruneWork{}
				}
				// The wait is for this handle, not for whatever holds the id later (D48).
				scope[id] = rowAttempt{r, r.attempt}
			}
		}
		return m.pruneLocked(m.opts.Now())
	})
	if unknown != nil {
		return WaitResult{}, unknown
	}

	var timer *time.Timer
	var timeout <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	waited := false
	// A delivery holds ioMu from the pop until the signals are marked read on disk, so Close
	// cannot shut the folder between them and deliver them again after a restart.
	for {
		m.ioMu.Lock()
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			m.ioMu.Unlock()
			return WaitResult{}, err
		}
		if m.closed {
			m.mu.Unlock()
			m.ioMu.Unlock()
			return WaitResult{}, ErrClosed
		}
		result, flips, prune := m.popLocked(owner, scope)
		if len(result.Signals) > 0 || wait <= 0 || result.Pending == 0 {
			m.mu.Unlock()
			if m.deliverIOLocked(&result, flips, prune) {
				// Every popped signal was delivered by another server already: look again
				// for the next ones, or wait.
				continue
			}
			if len(result.Signals) > 0 || result.Pending == 0 {
				result.Dropped = m.takeDropped(owner)
			}
			return result, nil
		}
		changed := m.changed
		m.mu.Unlock()
		m.ioMu.Unlock()
		if !waited {
			waited = true
			if onWait != nil {
				onWait()
			}
		}
		if timer == nil {
			timer = time.NewTimer(wait)
			timeout = timer.C
		}
		select {
		case <-changed:
		case <-timeout:
			if m.beforeWaitTimeout != nil {
				m.beforeWaitTimeout()
			}
			return m.drainWaitResult(ctx, owner, scope, false)
		case <-release:
			if m.beforeWaitRelease != nil {
				m.beforeWaitRelease()
			}
			return m.drainWaitResult(ctx, owner, scope, true)
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		}
	}
}

func (m *Manager) drainWaitResult(ctx context.Context, owner string, scope map[string]rowAttempt, released bool) (WaitResult, error) {
	for {
		m.ioMu.Lock()
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			m.ioMu.Unlock()
			return WaitResult{}, err
		}
		if m.closed {
			m.mu.Unlock()
			m.ioMu.Unlock()
			return WaitResult{}, ErrClosed
		}
		result, flips, prune := m.popLocked(owner, scope)
		m.mu.Unlock()
		if !m.deliverIOLocked(&result, flips, prune) {
			result.Released = released
			result.Dropped = m.takeDropped(owner)
			return result, nil
		}
	}
}

// takeDropped reports the owner's dropped count once and clears it. An owner with no rows
// left has nothing to keep its entry for, so the entry goes with the count. A wait takes the
// count only once it returns a result: a pass whose signals were all left out
// (deliverIOLocked) may still end in a cancellation or a close, which must not lose it.
func (m *Manager) takeDropped(owner string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.owners[owner]
	if s == nil {
		return 0
	}
	dropped := s.dropped
	s.dropped = 0
	if s.total == 0 {
		delete(m.owners, owner)
	}
	return dropped
}

// deliverIOLocked marks the popped signals read on disk, does the file work of prune (the
// rows those marks made finished and over the limits), releases ioMu, retires the result
// files of the removed records and rewrites the index when anything was marked. flips[i] is
// the read mark of result.Signals[i] (popLocked).
// A signal whose record already ended read on disk is taken out of result: another server
// sharing the folder loaded the same unread signal (at its start, or when it ended a
// stopped peer's handle) and delivered it, or dropped it to its unread cap, since this one
// loaded it. Its mark here is already cleared in memory and needs no write. The check reuses
// the read the mark does; two servers delivering the same signal at the same moment can
// both still return it. It reports whether result had signals and none is left.
func (m *Manager) deliverIOLocked(result *WaitResult, flips []flip, prune pruneWork) bool {
	if m.beforeCommitWrite != nil {
		m.beforeCommitWrite()
	}
	popped := len(result.Signals)
	kept := result.Signals[:0]
	for i, f := range flips {
		fresh := true
		m.updateRecordIfIOLocked(f.id, func(rec *Record) bool {
			// A live record means its result write failed: the in-memory end stands.
			if rec.State.Terminal() && !rec.Unread {
				fresh = false
				return false
			}
			rec.Unread = false
			return true
		})
		if fresh {
			kept = append(kept, result.Signals[i])
		}
	}
	result.Signals = kept
	retired := m.applyWorkIOLocked(prune)
	m.ioMu.Unlock()
	m.retire(retired)
	if len(flips) > 0 {
		m.writeIndex()
	}
	return popped > 0 && len(kept) == 0
}

// popLocked takes the ready signals of owner (inside scope when scope is set) within the
// count and byte limits and marks them read. It also returns the prune work the marks make
// due: the signals read are finished rows now, and the count rule applies to them, except
// that the rows of the signals taken stay (their Ref goes out with this result) and become
// removable at the next prune.
func (m *Manager) popLocked(owner string, scope map[string]rowAttempt) (WaitResult, []flip, pruneWork) {
	var result WaitResult
	s := m.owners[owner]
	if s == nil {
		return result, nil, pruneWork{}
	}
	if scope == nil {
		result.Pending = len(s.live)
	} else {
		for id, ra := range scope {
			if _, ok := s.live[id]; ok && m.sameAttemptLocked(ra) {
				result.Pending++
			}
		}
	}
	ready := sortedRows(s.unread)
	if scope != nil {
		filtered := ready[:0]
		for _, r := range ready {
			if ra, ok := scope[r.id]; ok && ra.r == r && m.sameAttemptLocked(ra) {
				filtered = append(filtered, r)
			}
		}
		ready = filtered
	}
	budget := int(m.cfg.ResponseMaxBytes) - envelopeBytes
	used := 0
	var taken []*row
	for _, r := range ready {
		if int64(len(taken)) >= m.cfg.WaitMaxSignals {
			break
		}
		entry := entryOf(*r.rec, int(m.cfg.SummaryMaxBytes), m.detailLimit())
		if len(taken) == 0 {
			entry = fitEntry(entry, budget-1)
		}
		size := encodedSize(entry) + 1
		// The first signal is always delivered, even when its fixed fields alone exceed the
		// budget (fitEntry): a signal that is never taken would be left unread for ever.
		if len(taken) > 0 && used+size > budget {
			break
		}
		used += size
		result.Signals = append(result.Signals, entry)
		taken = append(taken, r)
	}
	result.More = len(taken) < len(ready)
	flips := make([]flip, 0, len(taken))
	for _, r := range taken {
		flips = append(flips, m.markReadLocked(r, false))
	}
	var prune pruneWork
	if len(flips) > 0 {
		// The entries of this call carry the Ref of their rows: those rows stay for it.
		delivered := make([]string, len(flips))
		for i, f := range flips {
			delivered[i] = f.id
		}
		prune = m.pruneLocked(m.opts.Now(), delivered...)
	}
	return result, flips, prune
}
