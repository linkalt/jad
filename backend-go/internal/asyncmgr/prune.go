package asyncmgr

import (
	"errors"
	"math"
	"os"
	"sort"
	"time"
)

// DaysDuration converts days to a Duration, saturating instead of wrapping so a huge
// value can never turn a prune cutoff into a time in the future.
func DaysDuration(days int64) time.Duration {
	const day = 24 * time.Hour
	if days > int64(math.MaxInt64/day) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(days) * day
}

// flip is a record whose unread flag must be cleared on disk.
type flip struct {
	id       string
	overflow bool
}

// pruneWork is file work decided under the manager lock and done after releasing it.
type pruneWork struct {
	flips   []flip
	removes []removal
}

// removal is a record file to remove and the result file (Ref) its record names, which is
// retired once the record is gone. An eviction (guarded) also carries the terminal generation
// its row stands for, state and end time: the record is removed only while the file still
// holds that generation.
type removal struct {
	id, ref string
	guarded bool
	state   State
	ended   time.Time
}

func (w *pruneWork) merge(o pruneWork) {
	w.flips = append(w.flips, o.flips...)
	w.removes = append(w.removes, o.removes...)
}

// remove schedules the removal of r's record and the retirement of its result file.
func (w *pruneWork) remove(r *row) {
	w.removes = append(w.removes, removal{id: r.id, ref: r.ref})
}

// evict schedules the removal of the record of r, a finished row the retention rules drop, and
// the retirement of its result file, for the generation r holds. A row of this server may be
// stale: another server sharing the folder can have reopened or ended the handle again since
// (applyWorkIOLocked).
func (w *pruneWork) evict(r *row) {
	w.removes = append(w.removes, removal{id: r.id, ref: r.ref, guarded: true, state: r.state, ended: r.changed})
}

func (w pruneWork) empty() bool { return len(w.flips) == 0 && len(w.removes) == 0 }

// applyWork does the file work and, when anything changed or index is true, rewrites the
// index. It must be called without m.mu or m.ioMu held.
func (m *Manager) applyWork(w pruneWork, index bool) {
	m.ioMu.Lock()
	retired := m.applyWorkIOLocked(w)
	m.ioMu.Unlock()
	m.retire(retired)
	if index || !w.empty() {
		m.writeIndex()
	}
}

// applyWorkIOLocked does the record work of w for a caller that holds ioMu (not mu); the
// caller rewrites the index once it has released ioMu, and then retires the result files it
// returns: those of the records it removed, none for a record that could not be removed and
// none once Close shut file writes (the records stay). A record that goes in this pass is not
// rewritten first; if its removal fails, it gets the read mark it would have had. An evicted
// row whose record another server has since changed (changedOnDiskIOLocked) keeps its file and
// its result, and gets no mark.
func (m *Manager) applyWorkIOLocked(w pruneWork) []string {
	var going map[string]struct{}
	if len(w.flips) > 0 && len(w.removes) > 0 {
		going = make(map[string]struct{}, len(w.removes))
		for _, rm := range w.removes {
			going[rm.id] = struct{}{}
		}
	}
	var skipped map[string]flip
	for _, f := range w.flips {
		if _, ok := going[f.id]; ok {
			if skipped == nil {
				skipped = make(map[string]flip, len(going))
			}
			skipped[f.id] = f
			continue
		}
		m.markReadIOLocked(f)
	}
	var retired []string
	for _, rm := range w.removes {
		if rm.guarded && m.changedOnDiskIOLocked(rm) {
			// Not this row's record any more: its file and result stay, and no read mark is
			// written to it either.
			continue
		}
		if m.removeRecordIOLocked(rm.id) {
			if rm.ref != "" {
				retired = append(retired, rm.ref)
			}
		} else if f, ok := skipped[rm.id]; ok {
			m.markReadIOLocked(f)
		}
	}
	if m.ioClosed {
		return nil
	}
	return retired
}

// changedOnDiskIOLocked reports whether the record of an evicted row is no longer that row's: it
// is live, ended again, or cannot be read (a newer build's version, a torn file), because
// another server sharing the folder reopened or ended the handle after this server's row was
// made. A record that is gone is not (its removal counts as done), and neither is one that
// still holds the terminal state and end time the row stands for. For a caller that holds ioMu;
// a shut folder is left to removeRecordIOLocked. The read and the removal are not atomic across
// processes (no compare-and-swap on a file), the same limit as the other foreign checks.
func (m *Manager) changedOnDiskIOLocked(rm removal) bool {
	if m.ioClosed {
		return false
	}
	rec, err := m.readRecord(rm.id)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err == nil && rec.State == rm.state {
		ended := rec.EndedAt
		if ended.IsZero() {
			ended = rec.StartedAt // the end time a row takes from a record that has none (adopt)
		}
		if ended.Equal(rm.ended) {
			return false
		}
	}
	m.opts.Logger.Info("async record kept; it no longer holds the handle's end", "handle", rm.id, "read_error", err)
	return true
}

// markReadIOLocked writes the read mark of f to its record, for a caller that holds ioMu.
func (m *Manager) markReadIOLocked(f flip) {
	m.updateRecordIOLocked(f.id, func(rec *Record) {
		rec.Unread = false
		if f.overflow {
			rec.Overflow = true
		}
	})
}

// SetOnRetire sets what the manager calls, outside its locks, with the result files (Ref) of
// the records it removes: pruned (keep_finished, retention_days) or deleted with their session
// (DeleteOwnersWithPrefix, DeleteLineage, a removed handle's end). Files retired before the first
// call (the prune of Open) are given to it at once. fn must not call back into the manager's
// removals.
func (m *Manager) SetOnRetire(fn func(refs []string)) {
	m.retireMu.Lock()
	m.onRetire = fn
	pending := m.retirePending
	m.retirePending = nil
	m.retireMu.Unlock()
	if fn != nil && len(pending) > 0 {
		fn(pending)
	}
}

// retire gives refs to the SetOnRetire callback, or keeps them until one is set. It must be
// called without mu or ioMu held.
func (m *Manager) retire(refs []string) {
	if len(refs) == 0 {
		return
	}
	m.retireMu.Lock()
	fn := m.onRetire
	if fn == nil {
		m.retirePending = append(m.retirePending, refs...)
	}
	m.retireMu.Unlock()
	if fn != nil {
		fn(refs)
	}
}

// ActiveRefs is the result files (Ref) that a retained record still names.
func (m *Manager) ActiveRefs() map[string]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	refs := make(map[string]struct{})
	for _, r := range m.rows {
		if r.ref != "" {
			refs[r.ref] = struct{}{}
		}
	}
	return refs
}

// commit makes an in-memory change and writes its files under ioMu, which Close takes to
// write the final index and shut file writes: a change is then either on disk and in that
// index, or not made before Close. change runs with mu held and returns the file work.
// The index is rewritten afterwards when index is true or the change had file work.
func (m *Manager) commit(index bool, change func() pruneWork) {
	m.ioMu.Lock()
	m.mu.Lock()
	w := change()
	m.mu.Unlock()
	if m.beforeCommitWrite != nil {
		m.beforeCommitWrite()
	}
	retired := m.applyWorkIOLocked(w)
	m.ioMu.Unlock()
	m.retire(retired)
	if index || !w.empty() {
		m.writeIndex()
	}
}

// markReadLocked clears the unread flag of r and drops its in-memory record.
func (m *Manager) markReadLocked(r *row, overflow bool) flip {
	m.mutateLocked(r, func(r *row) {
		r.unread = false
		if overflow {
			r.overflow = true
		}
	})
	r.rec = nil
	return flip{id: r.id, overflow: overflow}
}

// enforceUnreadLocked keeps at most unread_max unread signals for owner: the oldest ones
// are marked read-by-overflow and counted in dropped.
func (m *Manager) enforceUnreadLocked(owner string) pruneWork {
	var w pruneWork
	s := m.owners[owner]
	if s == nil || int64(len(s.unread)) <= m.cfg.UnreadMax {
		return w
	}
	rows := sortedRows(s.unread)
	for _, r := range rows[:int64(len(rows))-m.cfg.UnreadMax] {
		w.flips = append(w.flips, m.markReadLocked(r, true))
		s.dropped++
	}
	return w
}

// pruneLocked expires old unread signals and removes terminal, read records beyond
// keep_finished or older than retention_days. Live handles and unread signals younger
// than the TTL are never touched by the count rule. The rows named in keep are never removed
// by this pass, by either rule (a call that is returning their entries to its caller, whose
// Ref must outlive the call): the excess is still counted over every finished row, so the
// next unprotected rows go in their place, and the kept rows become removable at the next
// prune.
func (m *Manager) pruneLocked(now time.Time, keep ...string) pruneWork {
	var w pruneWork
	if m.finished <= int(m.cfg.KeepFinished) && (m.nextExpiry.IsZero() || now.Before(m.nextExpiry)) {
		return w
	}
	defer m.recomputeExpiryLocked()
	if m.cfg.UnreadTTLDays > 0 {
		cutoff := now.Add(-DaysDuration(m.cfg.UnreadTTLDays))
		for _, s := range m.owners {
			for _, r := range sortedRows(s.unread) {
				if r.changed.Before(cutoff) {
					w.flips = append(w.flips, m.markReadLocked(r, true))
					s.dropped++
				}
			}
		}
	}
	var finished []*row
	for _, r := range m.rows {
		if r.state.Terminal() && !r.unread && !r.finishing {
			finished = append(finished, r)
		}
	}
	if len(finished) == 0 {
		return w
	}
	sort.Slice(finished, func(i, j int) bool {
		if !finished[i].changed.Equal(finished[j].changed) {
			return finished[i].changed.Before(finished[j].changed)
		}
		return finished[i].id < finished[j].id
	})
	excess := 0
	if e := int64(len(finished)) - m.cfg.KeepFinished; e > 0 {
		excess = int(e)
	}
	retention := m.cfg.RetentionDays > 0
	var cutoff time.Time
	if retention {
		cutoff = now.Add(-DaysDuration(m.cfg.RetentionDays))
	}
	var kept map[string]struct{}
	if len(keep) > 0 {
		kept = make(map[string]struct{}, len(keep))
		for _, id := range keep {
			kept[id] = struct{}{}
		}
	}
	// finished is oldest first: the excess goes first, then the rows past the retention.
	for _, r := range finished {
		if _, ok := kept[r.id]; ok {
			continue
		}
		if excess > 0 {
			excess--
		} else if !retention || !r.changed.Before(cutoff) {
			break
		}
		w.evict(r)
		m.forgetLocked(r)
	}
	return w
}

// noteExpiryLocked lowers nextExpiry to the moment r may expire.
func (m *Manager) noteExpiryLocked(r *row) {
	var days int64
	switch {
	case r.unread:
		days = m.cfg.UnreadTTLDays
	case r.state.Terminal():
		days = m.cfg.RetentionDays
	}
	if days <= 0 {
		return
	}
	at := r.changed.Add(DaysDuration(days))
	if m.nextExpiry.IsZero() || at.Before(m.nextExpiry) {
		m.nextExpiry = at
	}
}

// recomputeExpiryLocked sets nextExpiry exactly from the rows left after a scan.
func (m *Manager) recomputeExpiryLocked() {
	m.nextExpiry = time.Time{}
	for _, r := range m.rows {
		m.noteExpiryLocked(r)
	}
}

// Prune applies the retention rules now.
func (m *Manager) Prune() {
	m.commit(false, func() pruneWork { return m.pruneLocked(m.opts.Now()) })
}
