package app

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// RecoverQueuedProfileMessages is RecoverStorages for the durable profile_message queues only:
// every queued message the last server kept is sent again, kept or deleted, as its caller's
// queue_recovery says (CORE-11). The service runs it at start (Config.RecoverQueuedProfileMessagesAtStart).
func (r *Resolver) RecoverQueuedProfileMessages(ctx context.Context) (StorageRecoveryReport, error) {
	return r.RecoverStorages(ctx, StorageRecoveryOptions{QueuedProfileMessages: true})
}

// queuedRecoveryScan is what one start-time scan of the durable queues shares: the queue folders
// it visited, the callers' settings it read (nil for one that cannot be read) and the port that
// starts the messages' runs.
type queuedRecoveryScan struct {
	seen    map[string]struct{}
	callers map[string]*sessionfs.SessionConfig
	starter httpapi.ProfileRunStarter
}

func newQueuedRecoveryScan(starter httpapi.ProfileRunStarter) *queuedRecoveryScan {
	return &queuedRecoveryScan{seen: map[string]struct{}{}, callers: map[string]*sessionfs.SessionConfig{}, starter: starter}
}

// caller is the current settings of the record's caller, read once per scan; nil when its session
// or profile cannot be read any more.
func (s *queuedRecoveryScan) caller(r *Resolver, record persistedQueuedProfileMessage) *sessionfs.SessionConfig {
	key := chainNode(record.CallerRef, record.Caller)
	if config, seen := s.callers[key]; seen {
		return config
	}
	var config *sessionfs.SessionConfig
	if location, err := sessionfs.Resolve(r.liveRoots(), record.CallerRef); err == nil {
		if loaded, err := sessionfs.LoadSessionSettings(location, record.Caller, ""); err == nil {
			config = &loaded
		}
	}
	s.callers[key] = config
	return config
}

// queuedRecoveryMode is the queue_recovery a start applies to a record: the caller's current
// one when its settings read and have a profile_message section (an operator can turn the replay
// off before a restart), else the one the record kept when the message was sent; redispatch when
// neither says.
func queuedRecoveryMode(record persistedQueuedProfileMessage, caller *sessionfs.SessionConfig) string {
	mode := record.QueueRecovery
	if caller != nil && caller.NativeProfileMessage != nil {
		mode = caller.NativeProfileMessage.QueueRecovery
	}
	if mode == "" {
		return sessionfs.ProfileMessageQueueRecoveryRedispatch
	}
	return mode
}

// queuedRemaining is what is left at now of a kept message's call timeout and queue wait, both
// counted from when it was queued and never longer than they were; ok is false for a message
// whose deadline or either limit has passed, which is not sent again. A message with neither
// limit but a deadline waits at most until that deadline.
func queuedRemaining(record persistedQueuedProfileMessage, now time.Time) (timeout, queueWait time.Duration, ok bool) {
	if !record.Deadline.IsZero() && !now.Before(record.Deadline) {
		return 0, 0, false
	}
	timeout, queueWait = record.Timeout, record.QueueWait
	if record.Timeout > 0 {
		left := record.QueuedAt.Add(record.Timeout).Sub(now)
		if left <= 0 {
			return 0, 0, false
		}
		timeout = min(record.Timeout, left)
	}
	if record.QueueWait > 0 {
		left := record.QueuedAt.Add(record.QueueWait).Sub(now)
		if left <= 0 {
			return 0, 0, false
		}
		queueWait = min(record.QueueWait, left)
	}
	if record.Timeout == 0 && record.QueueWait == 0 && !record.Deadline.IsZero() {
		queueWait = record.Deadline.Sub(now)
	}
	return timeout, queueWait, true
}

// recoverQueuedStorage applies queue_recovery to every record of the durable queue in a tool
// storage, in queue order. A folder is visited once per scan; one that cannot be listed, and a
// record that cannot be read, are logged and left as they are.
func (r *Resolver) recoverQueuedStorage(ctx context.Context, config sessionfs.SessionConfig, scan *queuedRecoveryScan, report *StorageRecoveryReport) error {
	storage := config.StoragePaths.ToolStorage
	store := newProfileMessageQueueStore(storage)
	if store == nil || !firstVisit(scan.seen, filepath.Clean(storage)) {
		return nil
	}
	records, corrupt, err := store.List()
	if err != nil {
		r.logger.Warn("queued profile messages not recovered", "storage", storage, "error", err)
		return nil
	}
	for _, name := range corrupt {
		r.logger.Warn("queued profile message record unreadable; left as it is", "storage", storage, "file", name)
	}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.profileQueues.wroteDuringScan(record.ID) {
			// A message this server queued after the scan began: it is waiting, not left over.
			continue
		}
		// The rebuilt message keeps and deletes its record in the folder it was found in.
		record.TargetStorage = storage
		r.recoverQueuedRecord(ctx, store, record, scan, report)
	}
	return nil
}

// recoverQueuedRecord applies the record's queue_recovery (queuedRecoveryMode): off deletes it,
// mark_recoverable marks it and sends nothing, redispatch sends it again (redispatchQueued). A
// value this build does not know keeps it as mark_recoverable does.
func (r *Resolver) recoverQueuedRecord(ctx context.Context, store *profileMessageQueueStore, record persistedQueuedProfileMessage, scan *queuedRecoveryScan, report *StorageRecoveryReport) {
	caller := scan.caller(r, record)
	switch mode := queuedRecoveryMode(record, caller); mode {
	case sessionfs.ProfileMessageQueueRecoveryOff:
		r.dropQueued(store, record, "queue_recovery is off", nil, report)
	case sessionfs.ProfileMessageQueueRecoveryRedispatch:
		r.redispatchQueued(ctx, store, record, caller, scan, report)
	default:
		if mode != sessionfs.ProfileMessageQueueRecoveryMarkRecoverable {
			r.logger.Warn("queued profile message has an unknown queue_recovery; kept", "record", record.ID, "queue_recovery", mode)
		}
		if !record.RecoverableOnly {
			if err := store.MarkRecoverable(record.ID); err != nil {
				r.logger.Warn("queued profile message not marked recoverable", "record", record.ID, "error", err)
			}
		}
		report.QueuedKept++
	}
}

// redispatchQueued sends a kept message again with what is left of its time (queuedRemaining):
// rebuilt from its record (planFromRecord, a new root of the run tree with its depth), it queues
// or starts as a new message does, and, when an async handle carried it, under that same handle,
// reopened (native.AsyncHost.ResumeProfileMessage). An expired message, a record that cannot be
// rebuilt (its sandbox confinement lost, say) and a start that fails delete the record and send
// nothing; a handle another running server owns, a closed manager, a folder that does not open,
// the live-handle caps, and a stop of the handle's earlier attempt still in flight keep it
// (reopenRefusalKeeps). A handle the caller's settings no longer say how to open is
// left as the restart ended it, and the message is sent without it.
func (r *Resolver) redispatchQueued(ctx context.Context, store *profileMessageQueueStore, record persistedQueuedProfileMessage, caller *sessionfs.SessionConfig, scan *queuedRecoveryScan, report *StorageRecoveryReport) {
	timeout, queueWait, ok := queuedRemaining(record, time.Now())
	if !ok {
		r.dropQueued(store, record, "its time ran out", nil, report)
		return
	}
	plan, err := profileMessenger{resolver: r}.planFromRecord(scan.starter, record)
	if err != nil {
		r.dropQueued(store, record, "it cannot be rebuilt", err, report)
		return
	}
	plan.timeout, plan.queueWait = timeout, queueWait
	host, settings, err := r.queuedHandleHost(record, caller)
	if err != nil {
		// The folder may open at a later start: nothing is sent without the handle meanwhile.
		r.logger.Warn("queued profile message kept: its async folder did not open", "record", record.ID, "dir", record.AsyncDir, "error", err)
		report.QueuedKept++
		return
	}
	switch {
	case host != nil:
		_, err = host.ResumeProfileMessage(ctx, record.HandleID, record.Owner, targetLabel(record.Reference, record.Target), settings, plan)
		if errors.Is(err, native.ErrHandleNotResumed) {
			// A refused reopen leaves the handle and its record as they are: the next start retries.
			if why, keep := reopenRefusalKeeps(err); keep {
				r.logger.Warn("queued profile message kept: "+why, "record", record.ID, "handle", record.HandleID, "error", err)
				report.QueuedKept++
				return
			}
			r.dropQueued(store, record, "its handle cannot be reopened", err, report)
			return
		}
	default:
		if record.HandleID != "" {
			r.logger.Warn("queued profile message sent without its handle: the caller's async settings cannot be read", "record", record.ID, "handle", record.HandleID)
		}
		_, err = plan.Start(ctx)
	}
	if err != nil {
		if ctx.Err() != nil || r.profileQueues.isShuttingDown() {
			// The server is closing: the record stays for the next start.
			report.QueuedKept++
			return
		}
		r.dropQueued(store, record, "its start failed", err, report)
		return
	}
	report.QueuedRedispatched++
}

// reopenRefusalKeeps says whether a refused reopen (native.ErrHandleNotResumed) is one that
// changed nothing and may pass, so the record is kept for the next start, and why: a handle that
// another running server owns or a closed manager (not this server's to reopen), the live-handle
// caps, and a driver stop of the handle's earlier attempt still in flight (AT-002 AF-8-1). Any
// other refusal is a handle that cannot be reopened, and the message is dropped.
func reopenRefusalKeeps(err error) (why string, keep bool) {
	switch {
	case errors.Is(err, asyncmgr.ErrForeignHandle) || errors.Is(err, asyncmgr.ErrClosed):
		return "its handle is not this server's to reopen", true
	case errors.Is(err, asyncmgr.ErrCapacity):
		return "the async handle cap is reached", true
	case errors.Is(err, asyncmgr.ErrStopInFlight):
		return "a stop of its handle is still in flight", true
	}
	return "", false
}

// queuedHandleHost is the async host to reopen the record's handle in and the caller's
// profile_message settings its result is written with; nil and no error when the record has no
// handle, or the caller's settings no longer have both the profile_message and async sections.
// An error is a folder that did not open.
func (r *Resolver) queuedHandleHost(record persistedQueuedProfileMessage, caller *sessionfs.SessionConfig) (*native.AsyncHost, sessionfs.NativeProfileMessageSettings, error) {
	if record.HandleID == "" || record.AsyncDir == "" || caller == nil || caller.NativeProfileMessage == nil || caller.NativeAsync == nil {
		return nil, sessionfs.NativeProfileMessageSettings{}, nil
	}
	host, err := r.AsyncHost(native.AsyncHostConfig{Dir: record.AsyncDir, Config: caller.NativeAsync.Config})
	if err != nil {
		return nil, sessionfs.NativeProfileMessageSettings{}, err
	}
	return host, *caller.NativeProfileMessage, nil
}

// dropQueued deletes a record that is not sent again, logging why.
func (r *Resolver) dropQueued(store *profileMessageQueueStore, record persistedQueuedProfileMessage, why string, cause error, report *StorageRecoveryReport) {
	attrs := []any{"record", record.ID, "session", record.Reference, "profile", record.Target, "why", why}
	if cause != nil {
		attrs = append(attrs, "error", cause)
	}
	r.logger.Info("queued profile message dropped", attrs...)
	if err := store.Delete(record.ID); err != nil {
		r.logger.Warn("queued profile message not deleted", "record", record.ID, "error", err)
	}
	report.QueuedDropped++
}
