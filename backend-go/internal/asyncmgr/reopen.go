package asyncmgr

import (
	"errors"
	"fmt"
	"slices"
)

// ErrNotReopenable refuses to reopen a handle that did not end by a restart or by the server's
// close (ReopenRecoveredQueued): its end is its own (an answer, a failure, a user's stop), and it
// stays as it ended.
var ErrNotReopenable = errors.New("handle did not end by a restart or the server's close")

// ReopenRecoveredQueued puts back to queued a handle of owner and kind that a restart (lost,
// ReasonRestarted) or this or an earlier server's close (lost or stopped, ReasonShutdown) ended
// while its work waited, because the work is sent again: the app's start-time recovery of the
// queued profile_message calls (CORE-11). The handle's result fields are cleared, its signal is
// no longer unread, it is this server's, and its record and the index say so; the work's driver
// then reports its run and end as for a new handle (MarkRunning, Complete). Every other handle is
// refused: an unknown one (ErrUnknownHandle), another owner's or kind's (ErrNotReopenable), a
// live one (ErrForeignHandle when another running server owns it, else ErrNotReopenable), and
// one that ended any other way (ErrNotReopenable). One whose id has a driver stop call still in
// flight (the call was dispatched for the attempt that ended, and the driver answers by id) is
// refused with ErrStopInFlight, temporarily and without waiting or changing anything. One that
// would exceed the live-handle caps is refused as Register is (a *CapacityError, errors.Is
// ErrCapacity), and stays as it was. A closed manager reopens none (ErrClosed).
// Recover itself still ends every such handle as lost at Open; only this call reopens one.
//
// The index is written before a reopen returns: a start that found index.json still listing
// the old read row would trust it and ignore the queued record. The call therefore holds
// indexMu (taken first, the lock order), so a writer that is already inside it finishes
// before the new rows are written, and it serves the index writes others asked for meanwhile.
func (m *Manager) ReopenRecoveredQueued(id, owner string, kind Kind) error {
	m.indexMu.Lock()
	err := m.reopenRecoveredQueued(id, owner, kind)
	if err == nil {
		m.indexDirty.Store(true)
	}
	m.drainIndexLocked()
	m.indexMu.Unlock()
	if m.indexDirty.Load() {
		m.flushIndexNow()
	}
	return err
}

// reopenRecoveredQueued is ReopenRecoveredQueued's work, with indexMu held by the caller,
// which writes the index after a nil return.
func (m *Manager) reopenRecoveredQueued(id, owner string, kind Kind) error {
	m.ioMu.Lock()
	m.mu.Lock()
	r, err := m.reopenableLocked(id, owner, kind)
	var rec Record
	compact := false
	if err == nil {
		if compact = r.rec == nil; !compact {
			rec = *r.rec
		}
	}
	m.mu.Unlock()
	if err != nil {
		m.ioMu.Unlock()
		return err
	}
	if compact {
		// A read terminal handle is a compact row: its reason is in its file. ioMu is held, so no
		// write of this handle can land in between.
		if rec, err = m.readRecord(id); err != nil {
			m.ioMu.Unlock()
			return fmt.Errorf("%w: %v", ErrNotReopenable, err)
		}
	}
	if !reopenableEnd(rec) {
		m.ioMu.Unlock()
		return ErrNotReopenable
	}
	reopened := Record{
		Version: recordVersion, ID: rec.ID, Kind: rec.Kind, Owner: rec.Owner, State: StateQueued,
		Label: rec.Label, Tags: slices.Clone(rec.Tags), StartedAt: rec.StartedAt, Overflow: rec.Overflow,
	}
	if m.opts.Server.PID > 0 {
		server := m.opts.Server
		reopened.Server = &server
	}
	now := m.opts.Now()
	m.mu.Lock()
	// mu was released for the read: the row must still be the one checked, and as it was.
	if again, err := m.reopenableLocked(id, owner, kind); err != nil || again != r {
		m.mu.Unlock()
		m.ioMu.Unlock()
		if err == nil {
			err = ErrNotReopenable
		}
		return err
	}
	// The handle is live again, so it counts against the caps as a new one does. A refusal
	// leaves the record and the row as they are: a later resume can retry once a slot frees.
	if err := m.capacityLocked(owner); err != nil {
		m.mu.Unlock()
		m.ioMu.Unlock()
		return err
	}
	// Another server's handle that the dead-peer check ended and this call reopens is this
	// server's now: left in the cache, the next check would move it to this server's own
	// identity, and Stop and the cancels would then leave it alone as a foreign handle.
	if _, foreign := m.foreign[id]; foreign {
		delete(m.foreign, id)
		m.foreignN.Store(int32(len(m.foreign)))
	}
	m.mutateLocked(r, func(r *row) {
		r.state, r.ok, r.changed, r.unread, r.after, r.progress = StateQueued, false, now, false, endKeep, nil
		// The same row is a new attempt: calls that authorised the earlier one must not act on it.
		r.attempt++
	})
	r.ref = ""
	r.rec = &reopened
	m.notifyLocked()
	m.mu.Unlock()
	if err := m.writeRecordIOLocked(reopened); err != nil {
		m.opts.Logger.Warn("reopened async record not saved", "handle", id, "error", err)
	}
	m.ioMu.Unlock()
	return nil
}

// reopenableLocked is the row of a terminal handle of owner and kind that ReopenRecoveredQueued
// may reopen, as far as the row tells; the caller holds ioMu and mu.
func (m *Manager) reopenableLocked(id, owner string, kind Kind) (*row, error) {
	if m.closed {
		return nil, ErrClosed
	}
	r := m.rows[id]
	switch {
	case r == nil:
		return nil, ErrUnknownHandle
	case r.owner != owner || r.kind != kind:
		return nil, ErrNotReopenable
	case !r.state.Terminal():
		if _, foreign := m.foreign[id]; foreign {
			return nil, ErrForeignHandle
		}
		return nil, ErrNotReopenable
	case r.finishing || (r.state != StateLost && r.state != StateStopped):
		return nil, ErrNotReopenable
	case m.pins[id] > 0:
		// A driver stop for the attempt that ended is still running and acts by id: it could
		// stop the reopened attempt (AT-002 AF-8-1). Never waited on: the caller retries.
		return nil, ErrStopInFlight
	}
	return r, nil
}

// reopenableEnd reports a record that a restart or a server's close ended.
func reopenableEnd(rec Record) bool {
	switch rec.State {
	case StateLost:
		return rec.Reason == ReasonRestarted || rec.Reason == ReasonShutdown
	case StateStopped:
		return rec.Reason == ReasonShutdown
	}
	return false
}
