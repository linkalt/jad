package asyncmgr

import (
	"errors"
	"io/fs"
	"slices"
	"sort"
	"time"
)

// recover loads the index and the records that are live or unread. Terminal read
// history is not opened. A missing or corrupt index is rebuilt once from the record
// files (names first, then the files).
func (m *Manager) recover() error {
	if err := mkdirAll(m.dir); err != nil {
		return err
	}
	now := m.opts.Now()
	indexed, ok := m.readIndex()
	var loaded []Record
	// One directory listing serves both paths: the names are cheap, no file is opened.
	names := m.recordNames()
	if ok {
		present := make(map[string]struct{}, len(names))
		for _, id := range names {
			present[id] = struct{}{}
		}
		for _, ir := range indexed {
			r := &row{id: ir.ID, owner: ir.Owner, kind: ir.Kind, state: ir.State, ok: ir.OK, label: ir.Label, tags: slices.Clone(ir.Tags),
				started: ir.Started, changed: ir.Changed, unread: ir.Unread, overflow: ir.Overflow, ref: ir.Ref}
			if r.state.Terminal() && !r.unread {
				// A compact row is trusted without opening its record, but a record that is
				// gone (deleted or pruned after the delayed index) is not brought back.
				if _, has := present[ir.ID]; has {
					m.addRowLocked(r)
				}
				continue
			}
			rec, err := m.readRecord(ir.ID)
			if err != nil {
				m.opts.Logger.Warn("async record unreadable; dropped", "handle", ir.ID, "error", err)
				continue
			}
			// The index may list an older handle of this id (forgotten, then reused, before the
			// delayed index write): that row's owner, kind and start are not this record's, and
			// the record is adopted whole as for a name the index does not know.
			if rec.Owner != ir.Owner || rec.Kind != ir.Kind || !rec.StartedAt.Equal(ir.Started) {
				m.opts.Logger.Warn("async index row describes another handle of the id; the record is used", "handle", ir.ID, "index_owner", ir.Owner, "record_owner", rec.Owner)
				loaded = append(loaded, m.adopt(rec))
				continue
			}
			// A full record outranks the delayed index, including its state and signal: the
			// record is written before the index, so a crash in between leaves the index behind.
			r.state, r.ok, r.unread, r.overflow = rec.State, rec.OK, rec.Unread, rec.Overflow
			if rec.State.Terminal() && !rec.EndedAt.IsZero() {
				r.changed = rec.EndedAt
			}
			r.tags = slices.Clone(rec.Tags)
			r.ref = rec.Ref
			if r.unread || !r.state.Terminal() {
				r.rec = &rec
			}
			loaded = append(loaded, rec)
			m.addRowLocked(r)
		}
		// Record files the index does not know (written after its last rewrite) are
		// read too: an unknown file is always opened.
		for _, id := range names {
			if m.rows[id] != nil {
				continue
			}
			if rec, err := m.readRecord(id); err == nil {
				loaded = append(loaded, m.adopt(rec))
			}
		}
		// The index on disk is snapshot 1: it lists every id it holds, whichever handle's row
		// the id has now, so forgetting such a row keeps the id unindexed until a write.
		m.snapSeq, m.okSeq = 1, 1
		for _, ir := range indexed {
			if r := m.rows[ir.ID]; r != nil {
				r.firstSnap = 1
			}
		}
	} else {
		for _, id := range names {
			if rec, err := m.readRecord(id); err == nil {
				loaded = append(loaded, m.adopt(rec))
			}
		}
		m.opts.Logger.Info("async index rebuilt from records", "records", len(names))
	}

	sort.Slice(loaded, func(i, j int) bool { return loaded[i].ID < loaded[j].ID })
	for _, rec := range loaded {
		r := m.rows[rec.ID]
		if rec.State.Terminal() || r == nil {
			continue
		}
		if m.foreignLive(rec) {
			m.foreign[rec.ID] = *rec.Server
			continue
		}
		rec.State, rec.OK, rec.Reason = StateLost, false, ReasonRestarted
		rec.EndedAt, rec.Unread = now, true
		m.mutateLocked(r, func(r *row) { r.state, r.ok, r.changed, r.unread = StateLost, false, now, true })
		r.rec = &rec
		if err := m.writeRecord(rec); err != nil {
			m.opts.Logger.Warn("lost async record not saved", "handle", rec.ID, "error", err)
		}
	}
	work := pruneWork{}
	for owner := range m.owners {
		work.merge(m.enforceUnreadLocked(owner))
	}
	work.merge(m.pruneLocked(now))
	m.applyWork(work, false)
	m.foreignN.Store(int32(len(m.foreign)))
	m.flushIndexNow()
	return nil
}

// endDeadForeign ends the handles kept live at Open for another server that has stopped
// since, with the end that server recorded or else as lost (endForeign): it can no longer
// report them here, so they would show running and count against the caps until this
// server restarts. It runs at the start of the calls that read or add handles (Counts and
// the snapshots included) and in the background check (peerCheck), checks each such
// server once, outside the locks, and costs nothing when no foreign handle is live.
//
// A call made by an API caller is not counted in peerChecks, so it can pass checkForeign's
// closed check just before Close and end a handle after Close's drain; the writes of that
// end are then skipped (ioClosed) and the next start ends the handle as lost again, to the
// same result. A background check is counted, so Close waits for it before the files shut:
// whatever it writes goes in, which is why endForeign takes a handle that another live
// server took over as that server's even when Close has begun (retakenForeign), and never
// ends it as lost over that server's record.
func (m *Manager) endDeadForeign() {
	m.checkForeign(false)
}

// checkForeign is endDeadForeign; with readLive it also reads again the records of the
// handles of a server still running and takes an end that server recorded since Open
// (endForeign with alive): it reports its own handles' ends only to itself, so without the
// read they would show running here, hold the caps and waits, and refuse a stop until it
// stops. Only the background check reads them, one record per such handle each
// peer_check_ms; the calls that read or add handles do not pay for it.
func (m *Manager) checkForeign(readLive bool) {
	if m.foreignN.Load() == 0 || m.opts.ServerAlive == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.pruneForeignLocked()
	byServer := map[ServerID][]string{}
	for id, server := range m.foreign {
		if !m.rows[id].finishing {
			byServer[server] = append(byServer[server], id)
		}
	}
	m.mu.Unlock()
	for server, ids := range byServer {
		alive := m.opts.ServerAlive(server)
		if alive && !readLive {
			continue
		}
		sort.Strings(ids)
		for _, id := range ids {
			m.endForeign(id, server, alive)
		}
	}
}

// retakenForeign reports a live foreign handle whose record names a server other than the
// one the caller judged (server, the identity Open or the last check cached): that server
// took the handle over (it reopened it, as ReopenRecoveredQueued does), so the cached
// server's death, or its liveness, says nothing about it. The cache and the row's record
// are moved to the record's server, and the handle is left for the next check to judge on
// that server; ending it here would write lost over the new owner's record. A record that
// names no server keeps the caller's judgement.
//
// The verdict comes from the record alone: true whenever the record is another server's,
// whether or not the cache may still be moved. The move is skipped when the manager closed,
// the row is gone, ended or being completed, or when the cache no longer holds server (a
// newer check moved it, and this observation would put an older owner back over it), but
// the caller must still leave the handle alone, or a Close racing the check would end it as
// lost over the new owner's record.
func (m *Manager) retakenForeign(id string, server ServerID, rec Record) bool {
	if rec.Server == nil || *rec.Server == server {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[id]
	if cached, foreign := m.foreign[id]; foreign && cached == server && r != nil && !m.closed && !r.state.Terminal() && !r.finishing {
		m.foreign[id] = *rec.Server
		r.rec = &rec
	}
	return true
}

// pruneForeignLocked forgets the foreign handles that ended or are gone.
func (m *Manager) pruneForeignLocked() {
	for id := range m.foreign {
		if r := m.rows[id]; r == nil || r.state.Terminal() {
			delete(m.foreign, id)
		}
	}
	m.foreignN.Store(int32(len(m.foreign)))
}

// armPeerCheckLocked schedules the next background check of the servers whose handles are
// kept live (peer_check_ms), when there are any and none is scheduled, so a dead one's
// handles end even while no call reads them: a wait in progress is woken by their end and
// a watcher (the run stream's counts) is told. Called with mu held.
func (m *Manager) armPeerCheckLocked() {
	if m.closed || m.peerTimer != nil || m.cfg.PeerCheckMs <= 0 || m.opts.ServerAlive == nil {
		return
	}
	if m.pruneForeignLocked(); len(m.foreign) == 0 {
		return
	}
	m.peerChecks.Add(1)
	m.peerTimer = time.AfterFunc(time.Duration(m.cfg.PeerCheckMs)*time.Millisecond, m.peerCheck)
}

// peerCheck is one background check: it ends the handles of the servers that stopped, takes
// the ends a running one recorded (checkForeign) and schedules the next check while handles
// of a running one remain.
func (m *Manager) peerCheck() {
	defer m.peerChecks.Done()
	m.mu.Lock()
	m.peerTimer = nil
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	m.checkForeign(true)
	m.mu.Lock()
	m.armPeerCheckLocked()
	m.mu.Unlock()
}

// endForeign ends one handle of a stopped server. Its record is read again first: that
// server may have ended the handle itself before it stopped (a result, a stop at its
// shutdown, a delete), while this server's row still holds what Open read. Only a record
// still live is ended as lost, as the next start would; a terminal record is taken as it
// is, and a missing one drops the row. An unreadable one (a newer build's version, say) also
// drops the row, as recover does, and is left as it is: not overwritten from the stale row
// and not unlinked either, a delete this server asked for (r.after) included, since a file
// it cannot read may be another build's live record. A reset or delete this server asked
// for meanwhile still applies to a record it read.
// The check acts only on the handle it judged: what it read is applied (a lost end, a terminal
// record, the drop of the row) only while the handle is still the foreign handle of server. A
// handle that another check ended and the app reopened meanwhile is this server's again
// (ReopenRecoveredQueued drops it from the cache) and is left as it is.
// With alive the server still runs: only an end it recorded (a terminal or missing record)
// is taken, and a live or unreadable record leaves the row as it is, still that server's.
func (m *Manager) endForeign(id string, server ServerID, alive bool) {
	rec, err := m.readRecord(id)
	if m.afterForeignRead != nil {
		m.afterForeignRead(id)
	}
	missing := errors.Is(err, fs.ErrNotExist)
	unreadable := err != nil && !missing
	if err == nil && !rec.State.Terminal() && m.retakenForeign(id, server, rec) {
		return
	}
	if alive && (unreadable || (err == nil && !rec.State.Terminal())) {
		return
	}
	if err == nil && !rec.State.Terminal() {
		_, _ = m.complete(id, Result{State: StateLost, Reason: ReasonRestarted}, &server)
		return
	}
	if unreadable {
		m.opts.Logger.Warn("async record of a stopped server unreadable; dropped", "handle", id, "error", err)
	}
	var w pruneWork
	changed := false
	m.ioMu.Lock()
	m.mu.Lock()
	cached, foreign := m.foreign[id]
	if r := m.rows[id]; r != nil && foreign && cached == server && !m.closed && !r.state.Terminal() && !r.finishing {
		changed = true
		if missing || unreadable || r.after == endRemove {
			m.forgetLocked(r)
			if err == nil && r.after == endRemove {
				w.removes = append(w.removes, removal{id: id, ref: rec.Ref})
			}
		} else {
			unread := rec.Unread && r.after == endKeep
			ended := rec.EndedAt
			if ended.IsZero() {
				ended = m.opts.Now()
			}
			m.mutateLocked(r, func(r *row) {
				r.state, r.ok, r.changed, r.unread, r.progress = rec.State, rec.OK, ended, unread, nil
				r.overflow = r.overflow || rec.Overflow
			})
			r.tags = slices.Clone(rec.Tags)
			r.ref = rec.Ref
			r.rec = nil
			if unread {
				r.rec = &rec
			} else if rec.Unread {
				w.flips = append(w.flips, flip{id: id})
			}
			w.merge(m.enforceUnreadLocked(r.owner))
		}
		w.merge(m.pruneLocked(m.opts.Now()))
		m.notifyLocked()
	}
	m.mu.Unlock()
	retired := m.applyWorkIOLocked(w)
	m.ioMu.Unlock()
	m.retire(retired)
	if changed {
		m.writeIndex()
	}
}

// adopt adds a row built from a record found without an index entry.
func (m *Manager) adopt(rec Record) Record {
	rec.Tags = slices.Clone(rec.Tags)
	r := &row{id: rec.ID, owner: rec.Owner, kind: rec.Kind, state: rec.State, ok: rec.OK, label: rec.Label, tags: slices.Clone(rec.Tags),
		started: rec.StartedAt, unread: rec.Unread, overflow: rec.Overflow, ref: rec.Ref}
	r.changed = rec.EndedAt
	if r.changed.IsZero() {
		r.changed = rec.StartedAt
	}
	if r.unread || !r.state.Terminal() {
		r.rec = &rec
	}
	m.addRowLocked(r)
	return rec
}

// foreignLive reports a non-terminal record that another, still running server wrote:
// it is that server's to end, so it is not ended as lost here. It stays tracked as live
// (it counts against the live caps) until that server records its end or is found dead
// (checkForeign).
func (m *Manager) foreignLive(rec Record) bool {
	if rec.Server == nil || m.opts.ServerAlive == nil {
		return false
	}
	if rec.Server.PID == m.opts.Server.PID && rec.Server.Start == m.opts.Server.Start {
		return false
	}
	return m.opts.ServerAlive(*rec.Server)
}
