package asyncmgr

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ListQuery selects one page of an owner's handles. State is "active" (default: live
// handles and unread terminal ones), "all", or one terminal state name.
type ListQuery struct {
	Owner  string
	State  string
	Kind   Kind
	Limit  int64
	Cursor string
}

// ListResult is one page, newest first. Items are summaries only.
type ListResult struct {
	Counts Counts
	Items  []ListItem
	// Next is the opaque cursor of the next page; empty on the last page.
	Next string
	// Dropped counts unread signals lost to the unread cap or TTL.
	Dropped int
}

func sortIndexRows(rows []indexRow) {
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].Started.Equal(rows[j].Started) {
			return rows[i].Started.Before(rows[j].Started)
		}
		return rows[i].ID < rows[j].ID
	})
}

func encodeCursor(changed time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(changed.UnixNano(), 10) + "|" + id))
}

func decodeCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", ErrInvalidCursor
	}
	nanos, id, found := strings.Cut(string(raw), "|")
	value, parseErr := strconv.ParseInt(nanos, 10, 64)
	if !found || parseErr != nil || id == "" {
		return time.Time{}, "", ErrInvalidCursor
	}
	return time.Unix(0, value), id, nil
}

func stateMatches(r *row, state string) bool {
	switch state {
	case "", "active":
		return !r.state.Terminal() || r.unread
	case "all":
		return true
	case "done", "failed", "stopped", "lost", "timed_out":
		return string(r.state) == state
	}
	return false
}

// List returns one page. It works on the in-memory rows only (bounded by keep_finished
// plus the live and unread handles) and opens no file. The cursor is the changed time and
// id of the last row of the page, so paging is best-effort while handles change: a row not
// listed yet whose change moves it past the cursor is not on a later page.
func (m *Manager) List(q ListQuery) (ListResult, error) {
	m.endDeadForeign()
	switch q.State {
	case "", "active", "all", "done", "failed", "stopped", "lost", "timed_out":
	default:
		return ListResult{}, fmt.Errorf("unknown state filter %q", q.State)
	}
	var after time.Time
	var afterID string
	if q.Cursor != "" {
		var err error
		if after, afterID, err = decodeCursor(q.Cursor); err != nil {
			return ListResult{}, err
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = m.cfg.ListDefaultLimit
	}
	limit = min(limit, m.cfg.ListMaxLimit)

	m.mu.Lock()
	var matched []*row
	collect := func(r *row) {
		if r.owner == q.Owner && (q.Kind == "" || r.kind == q.Kind) && stateMatches(r, q.State) {
			matched = append(matched, r)
		}
	}
	if q.State == "" || q.State == "active" {
		if s := m.owners[q.Owner]; s != nil {
			for _, r := range s.live {
				collect(r)
			}
			for _, r := range s.unread {
				collect(r)
			}
		}
	} else {
		for _, r := range m.rows {
			collect(r)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].changed.Equal(matched[j].changed) {
			return matched[i].changed.After(matched[j].changed)
		}
		return matched[i].id > matched[j].id
	})
	result := ListResult{Counts: m.countsLocked(q.Owner)}
	if s := m.owners[q.Owner]; s != nil {
		result.Dropped = s.dropped
	}
	budget := int(m.cfg.ResponseMaxBytes) - envelopeBytes
	used := 0
	for _, r := range matched {
		if q.Cursor != "" && (r.changed.After(after) || (r.changed.Equal(after) && r.id >= afterID)) {
			continue
		}
		item := ListItem{ID: r.id, Kind: r.kind, State: r.state, OK: r.ok, Label: r.label, Tags: slices.Clone(r.tags), Unread: r.unread, T: formatTime(r.changed)}
		// Fit against a fresh page, never the remaining space: otherwise ordinary
		// pagination would silently discard metadata that fits on the next page.
		if encodedSize(item)+1 > budget && len(item.Tags) > 0 {
			item.Tags, item.Cut = nil, true
		}
		size := encodedSize(item) + 1
		if int64(len(result.Items)) >= limit || (len(result.Items) > 0 && used+size > budget) {
			last := m.rows[result.Items[len(result.Items)-1].ID]
			result.Next = encodeCursor(last.changed, last.id)
			break
		}
		used += size
		result.Items = append(result.Items, item)
	}
	m.mu.Unlock()
	return result, nil
}

// Status returns the entry of one handle without consuming its signal. A handle whose record
// holds a stored result (Detail) shows it, cut to the response budget like wait; otherwise its
// summary comes from its driver (Detailer) when it has one, cut to status_summary_max_bytes and
// to the response budget.
func (m *Manager) Status(owner, id string) (Entry, error) {
	entry, _, err := m.statusRow(owner, id, nil)
	return entry, err
}

// statusRow is Status that also returns the row the entry stands for, so a caller that acts on
// the handle afterwards (Stop, StopMany) acts on that row and not on a handle that took the id
// after it (AT-002 D43). Everything the entry shows is of that row: a record read from the file
// that is another generation of the id (owner, kind or start differ) is not used, the entry is
// then the row's own in-memory view; and a Detailer's live text is used only while the row is
// still the one the id names, because the driver answers for whichever handle holds the id now.
// want, when set, is the handle the caller already authorised (Stop, StopMany): any other row
// under the id, even of the same owner, and the same row reopened as a new attempt (D46), is a
// handle that is gone. With want set, a lookup that shows the handle gone while it ran (the row
// no longer holds the id, or is another attempt) answers ErrUnknownHandle as well, not the old
// handle's view (D47); an unreadable record of a handle still current keeps the in-memory view.
// Without want (Status) the in-memory view is the documented snapshot answer.
func (m *Manager) statusRow(owner, id string, want *rowAttempt) (Entry, rowAttempt, error) {
	m.endDeadForeign()
	m.mu.Lock()
	r := m.rows[id]
	if r == nil || r.owner != owner || (want != nil && !m.sameAttemptLocked(*want)) {
		m.mu.Unlock()
		return Entry{}, rowAttempt{}, fmt.Errorf("%w: %q", ErrUnknownHandle, id)
	}
	held := rowAttempt{r, r.attempt}
	kind, started := r.kind, r.started
	var rec Record
	have := r.rec != nil
	if have {
		rec = *r.rec
	}
	driver := m.drivers[r.kind]
	fallback := Entry{ID: id, Kind: r.kind, State: r.state, OK: r.ok, Label: r.label, Tags: slices.Clone(r.tags), T: formatTime(r.changed)}
	m.mu.Unlock()

	// snapshot is the row's own in-memory view, the answer when what was read after mu was
	// released is not usable. For a requested handle that is no longer current it is an error.
	snapshot := func() (Entry, rowAttempt, error) {
		if want != nil {
			m.mu.Lock()
			same := m.sameAttemptLocked(held)
			m.mu.Unlock()
			if !same {
				return Entry{}, rowAttempt{}, fmt.Errorf("%w: %q", ErrUnknownHandle, id)
			}
		}
		return fitEntry(fallback, int(m.cfg.ResponseMaxBytes)-envelopeBytes), held, nil
	}
	if !have {
		if m.beforeStatusRead != nil {
			m.beforeStatusRead(id)
		}
		var err error
		if rec, err = m.readRecord(id); err != nil {
			m.opts.Logger.Warn("async record unreadable", "handle", id, "error", err)
			return snapshot()
		}
		if rec.Owner != owner || rec.Kind != kind || !rec.StartedAt.Equal(started) {
			// The file is another generation of the id (the row was forgotten and the id
			// registered again): not this handle's record.
			return snapshot()
		}
	}
	limit := int(m.cfg.StatusSummaryBytes)
	// The result a driver stored in the record outranks its live view: the view is cut to the
	// status limit, the stored result only to the response budget, as wait delivers it.
	live, asked := false, false
	if detailer, ok := driver.(Detailer); ok && rec.Detail == "" {
		asked = true
		if text := detailer.Detail(id, limit); text != "" {
			// The live view replaces the summary, so the stored summary's cut says nothing
			// about it: only the driver's own cut (SrcCut) can.
			rec.Summary, rec.Detail, rec.Cut = text, "", rec.SrcCut
			live = true
		}
	}
	if live || !have || (want != nil && asked) {
		// What was read or asked after mu was released is the row's only while the row still
		// holds the id; if it does not, the entry is the row's own view from above. A requested
		// handle is checked after any Detailer call, also one that answered nothing: the driver
		// may have been asked while another handle held the id (AT-002 AF-8-3).
		m.mu.Lock()
		same := m.sameAttemptLocked(held)
		m.mu.Unlock()
		if !same {
			if want != nil {
				return Entry{}, rowAttempt{}, fmt.Errorf("%w: %q", ErrUnknownHandle, id)
			}
			return fitEntry(fallback, int(m.cfg.ResponseMaxBytes)-envelopeBytes), held, nil
		}
	}
	entry := entryOf(rec, limit, m.detailLimit())
	return fitEntry(entry, int(m.cfg.ResponseMaxBytes)-envelopeBytes), held, nil
}

// Stop asks the driver to stop a live handle and waits up to StopWait for it to report.
// It is idempotent: an ended handle returns its terminal entry. Returning a terminal
// entry consumes that handle's unread signal; that call's prune leaves the handle's own row
// (and its result file) alone, so the returned Ref is still there. If the driver has not
// reported by then the entry is still live and the stop is in progress. A live handle
// another running server owns is refused at once (ErrForeignHandle): no driver here knows
// its run, so a stop would only wait out StopWait. The handle is the one the id named when Stop
// checked it: if it is gone by the time Stop answers and a new handle holds the id, the answer is
// ErrUnknownHandle and the new handle's signal is not consumed.
func (m *Manager) Stop(ctx context.Context, owner, id, reason string) (Entry, error) {
	m.endDeadForeign()
	m.mu.Lock()
	r := m.rows[id]
	if r == nil || r.owner != owner {
		m.mu.Unlock()
		return Entry{}, fmt.Errorf("%w: %q", ErrUnknownHandle, id)
	}
	driver := m.drivers[r.kind]
	key := r.key
	ra := rowAttempt{r, r.attempt}
	live := !r.state.Terminal()
	if server, foreign := m.foreign[id]; foreign && live {
		m.mu.Unlock()
		return Entry{}, fmt.Errorf("%w: %q (pid %d)", ErrForeignHandle, id, server.PID)
	}
	m.mu.Unlock()

	if live && driver != nil {
		if m.dispatchStop(stopTarget{ra: ra, driver: driver, key: key}, reason) {
			m.awaitTerminal(ctx, ra)
		}
	}
	entry, held, err := m.statusRow(owner, id, &ra)
	if err != nil {
		return Entry{}, err
	}
	if entry.State.Terminal() {
		// The returned Ref must outlive this call: the prune of the read mark keeps the row.
		m.consume(true, held)
	}
	return entry, nil
}

// StopResult is the outcome of one id of a StopMany call: its entry, or why it was refused.
type StopResult struct {
	ID    string
	Entry Entry
	Err   error
	// ra is the handle the id named when StopMany authorised it (AT-002 D43, D45).
	ra rowAttempt
}

// StopMany stops several handles of owner like Stop does for one, with the same per-handle
// outcome and error. Every live handle is signaled at once, then all of them share one
// StopWait, so a batch of slow handles waits once, not once per handle. The result has one
// element per id, in the order of ids; an id given twice is signaled once. The entries are
// taken first, then all the signals are consumed at once, and that prune leaves every
// requested row alone, as in Stop.
func (m *Manager) StopMany(ctx context.Context, owner string, ids []string, reason string) []StopResult {
	if len(ids) == 0 {
		return nil
	}
	m.endDeadForeign()
	results := make([]StopResult, len(ids))
	var signal []stopTarget
	seen := make(map[string]bool, len(ids))
	m.mu.Lock()
	for i, id := range ids {
		results[i].ID = id
		r := m.rows[id]
		if r == nil || r.owner != owner {
			results[i].Err = fmt.Errorf("%w: %q", ErrUnknownHandle, id)
			continue
		}
		live := !r.state.Terminal()
		if server, foreign := m.foreign[id]; foreign && live {
			results[i].Err = fmt.Errorf("%w: %q (pid %d)", ErrForeignHandle, id, server.PID)
			continue
		}
		// results[i].ra is the row each valid id named when it was checked; the entries, the
		// stops and the consume below are of those rows only (AT-002 D43, D45).
		results[i].ra = rowAttempt{r, r.attempt}
		driver := m.drivers[r.kind]
		if live && driver != nil && !seen[id] {
			seen[id] = true
			signal = append(signal, stopTarget{ra: results[i].ra, driver: driver, key: r.key})
		}
	}
	m.mu.Unlock()

	if len(signal) > 0 {
		// signal is reused as the wait list: a target that was not asked (its handle is gone) is
		// dropped, the rest keep their authorised row and attempt (AT-002 D45).
		asked := signal[:0]
		for _, t := range signal {
			if m.dispatchStop(t, reason) {
				asked = append(asked, t)
			}
		}
		m.awaitAllTerminal(ctx, asked)
	}
	// Every entry is taken before any consume, and every requested signal is consumed in one
	// commit whose prune keeps the requested rows, so the consume of one id cannot remove
	// another id's row or its Ref.
	var consume []rowAttempt
	consumed := make(map[string]bool, len(ids))
	for i := range results {
		if results[i].Err != nil {
			continue
		}
		entry, held, err := m.statusRow(owner, results[i].ID, &results[i].ra)
		if err != nil {
			results[i].Err = err
			continue
		}
		results[i].Entry = entry
		if entry.State.Terminal() && !consumed[results[i].ID] {
			consumed[results[i].ID] = true
			consume = append(consume, held)
		}
	}
	if len(consume) > 0 {
		// Protects the consumed terminal ids only; a live or refused id has nothing to protect.
		m.consume(true, consume...)
	}
	for i := range results {
		results[i].ra = rowAttempt{} // the caller's results do not keep the rows alive
	}
	return results
}

func (m *Manager) awaitTerminal(ctx context.Context, ra rowAttempt) {
	m.awaitAllTerminal(ctx, []stopTarget{{ra: ra}})
}

// awaitAllTerminal blocks until every handle of targets is terminal or gone (removed, or no longer
// the row and attempt the stop was authorised for: a handle that took its id is not waited for),
// StopWait has passed (no wait when <=0) since the call, or ctx is done.
func (m *Manager) awaitAllTerminal(ctx context.Context, targets []stopTarget) {
	if m.opts.StopWait <= 0 {
		return
	}
	timer := time.NewTimer(m.opts.StopWait)
	defer timer.Stop()
	for {
		m.mu.Lock()
		done := true
		for _, t := range targets {
			if m.sameAttemptLocked(t.ra) && !t.ra.r.state.Terminal() {
				done = false
				break
			}
		}
		ch := m.changed
		m.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ch:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// MarkRead consumes the unread signal of a handle whose result the caller already
// returned to the model (a start tool that finished within wait_ms), so a later wait
// does not deliver it again. An unknown id, another owner's handle or a read one is a no-op.
func (m *Manager) MarkRead(owner, id string) {
	// An unknown id or another owner's handle has nothing to mark: return without entering the
	// commit, which waits on ioMu (AT-002 AF-7-6).
	m.mu.Lock()
	r := m.rows[id]
	none := r == nil || r.owner != owner || !r.unread
	var ra rowAttempt
	if !none {
		ra = rowAttempt{r, r.attempt}
	}
	m.mu.Unlock()
	if none {
		return
	}
	// The handle checked above is the one marked: a handle that took the id (another owner's or
	// the same owner's) or a reopen of this row as a new attempt in between is left alone
	// (AT-002 D43, D46). A row's owner never changes, so the owner check needs no repeat.
	m.consume(false, ra)
}

// consume marks the unread signals of rows read, in one commit. The signals just read are
// finished rows now: the count rule applies to them in the same commit. keep says the
// caller returns the entries of rows, so those rows stay through that prune (pruneLocked).
// rows are the handles the caller authorised: one that no longer holds its id (forgotten, and
// the id registered again) or that was reopened as a new attempt is left alone, together with
// the handle that holds the id now.
func (m *Manager) consume(keep bool, rows ...rowAttempt) {
	if m.beforeConsume != nil {
		m.beforeConsume()
	}
	m.commit(false, func() pruneWork {
		var work pruneWork
		for _, ra := range rows {
			if r := ra.r; m.sameAttemptLocked(ra) && r.unread {
				work.flips = append(work.flips, m.markReadLocked(r, false))
			}
		}
		if len(work.flips) == 0 {
			// Nothing was flipped: no prune, so nothing to protect and nothing to allocate.
			return work
		}
		var protect []string
		if keep {
			protect = make([]string, 0, len(rows))
			for _, ra := range rows {
				if m.sameAttemptLocked(ra) {
					protect = append(protect, ra.r.id)
				}
			}
		}
		work.merge(m.pruneLocked(m.opts.Now(), protect...))
		return work
	})
}
