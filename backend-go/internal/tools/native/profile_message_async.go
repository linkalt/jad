package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const asyncKindProfileMessage asyncmgr.Kind = "profile_message"

const profileMessageLabelBytes = 60

// attachProfileMessage registers the driver of kind profile_message once.
func (h *AsyncHost) attachProfileMessage() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.profileMessageSeen {
		return
	}
	h.profileMessageSeen = true
	_ = h.manager.AddDriver(&profileMessageDriver{host: h})
}

func (h *AsyncHost) profileMessageRun(id string) ProfileMessageRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.profileMessages[id]
}

func (h *AsyncHost) beginProfileMessage(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.profileStarting == nil {
		h.profileStarting = map[string]string{}
	}
	h.profileStarting[id] = ""
}

// setProfileMessageRun binds the run to its handle and returns the reason of a stop that
// came in before the run existed, empty when there was none.
func (h *AsyncHost) setProfileMessageRun(id string, run ProfileMessageRun) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.profileMessages == nil {
		h.profileMessages = map[string]ProfileMessageRun{}
	}
	h.profileMessages[id] = run
	reason := h.profileStarting[id]
	delete(h.profileStarting, id)
	return reason
}

func (h *AsyncHost) abandonProfileMessage(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.profileStarting, id)
}

// registerProfileMessage registers a handle the way a message or a remote run starts: the
// handle is marked as starting first, and the mark is dropped again when registration fails.
func (h *AsyncHost) registerProfileMessage(id string, reg asyncmgr.Registration) error {
	h.beginProfileMessage(id)
	if err := h.manager.Register(reg); err != nil {
		h.abandonProfileMessage(id)
		return err
	}
	return nil
}

// handleLabel is the label a handle shows for its message or task, cut to profileMessageLabelBytes.
func handleLabel(text string) string {
	label, cut := cutUTF8(text, profileMessageLabelBytes)
	if cut {
		label += "..."
	}
	return label
}

// registerErrorCode is the error code a handle that failed to register reports.
func registerErrorCode(err error) string {
	if errors.Is(err, asyncmgr.ErrCapacity) {
		return "async_capacity_reached"
	}
	return "spawn_failed"
}

// stopProfileMessage stops the run of a handle; a handle still starting is stopped as
// soon as its run exists.
func (h *AsyncHost) stopProfileMessage(id, reason string) {
	h.mu.Lock()
	run := h.profileMessages[id]
	if _, starting := h.profileStarting[id]; run == nil && starting {
		if h.profileStarting[id] == "" {
			h.profileStarting[id] = reason
			if reason == "" {
				h.profileStarting[id] = "stopped"
			}
		}
	}
	h.mu.Unlock()
	if run != nil {
		run.Stop(reason)
	}
}

func (h *AsyncHost) dropProfileMessageRun(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.profileMessages, id)
}

func (p *profileMessageTool) waitFor(arguments map[string]any, execution tools.ExecutionContext) time.Duration {
	if p.host == nil {
		return 0
	}
	return agentWait(p.host.Config(), arguments, p.settings.DefaultWaitMs, execution.BatchWaiting)
}

// beginProfileMessageWaits marks the owner's run as blocked on the profile_message handles
// an async wait is about to wait for (the named ones, or all of its live ones); a message that
// has ended blocks nobody. When one of the waits would close a loop of profiles each blocked on
// the next it returns ErrProfileCycle, and the waits it already recorded are ended first.
func (h *AsyncHost) beginProfileMessageWaits(owner string, ids []string) (func(), error) {
	if len(ids) == 0 {
		list, err := h.manager.List(asyncmgr.ListQuery{Owner: owner, State: "active", Kind: asyncKindProfileMessage, Limit: h.Config().ListMaxLimit})
		if err != nil {
			return func() {}, nil
		}
		for _, item := range list.Items {
			ids = append(ids, item.ID)
		}
	}
	var ends []func()
	endAll := func() {
		for _, end := range ends {
			end()
		}
	}
	for _, id := range ids {
		run := h.profileMessageRun(id)
		blocker, ok := run.(ProfileMessageBlocker)
		if !ok {
			continue
		}
		select {
		case <-run.Done():
			continue
		default:
		}
		if _, err := h.manager.Status(owner, id); err != nil {
			continue
		}
		end, err := blocker.BeginWait()
		if err != nil {
			endAll()
			return nil, err
		}
		ends = append(ends, end)
	}
	return endAll, nil
}

// runHandle sends the message as a handle of the async manager and blocks up to wait_ms
// for its end. The handle outlives the call: the call ending stops the wait, never the
// message.
func (p *profileMessageTool) runHandle(ctx context.Context, execution tools.ExecutionContext, callID, profile, message, owner string, plan ProfileMessagePlan, block time.Duration) (tools.Result, error) {
	host := p.host
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return tools.ExecutionErrorResult(callID, tools.StatusError, "spawn_failed", "The message id could not be created",
			tools.Information{Key: "system_error", Value: err.Error()}), nil
	}
	id := "pm_" + hex.EncodeToString(random)
	if err := host.registerProfileMessage(id, asyncmgr.Registration{ID: id, Owner: owner, Kind: asyncKindProfileMessage, Label: handleLabel(profile + ": " + oneLine(message)), Queued: true, Lineage: RunLineageOf(ctx)}); err != nil {
		code := registerErrorCode(err)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, code, err.Error())
		res.Retry = code == "async_capacity_reached"
		return res, nil
	}
	if binder, ok := plan.(ProfileMessageHandleBinder); ok {
		binder.BindAsyncHandle(id, host.dir, owner)
	}
	run, err := plan.Start(ctx)
	if err != nil {
		host.abandonProfileMessage(id)
		manager := host.Manager()
		_, _ = manager.Complete(id, asyncmgr.Result{State: asyncmgr.StateFailed, Reason: boundedReason(err.Error())})
		manager.MarkRead(owner, id)
		if ctx.Err() != nil {
			return tools.Result{}, ctx.Err()
		}
		return p.renderFailure(callID, profile, err, transcriptInformation(plan)...), nil
	}
	ended := p.watchHandle(id, profile, plan, run)

	if blocker, ok := run.(ProfileMessageBlocker); ok {
		defer blocker.EndStartWait()
	}
	finished, settlement, err := host.blockWaitControl(ctx, execution, callID, block, ended)
	if err != nil {
		return tools.Result{}, err
	}
	if finished {
		host.Manager().MarkRead(owner, id)
		res, err := p.renderOutcome(callID, profile, run.Outcome(), profileMessageInformation(plan, run))
		if err == nil {
			applyUserReleasedWait(&res, settlement, id, true)
		}
		return res, err
	}
	state, note := "running", "is still working on it"
	if run.Queued() {
		select {
		case <-run.Started():
		default:
			state, note = "queued", "is busy, so the message waits its turn"
		}
	}
	latest := host.latestText(owner, id)
	head := []tools.Information{{Key: "run", Value: id}}
	if state == "queued" {
		head = append(head, tools.Information{Key: "state", Value: "queued"})
	}
	summary := fmt.Sprintf("Profile %s %s (message %s). Do not send the message again: use the async tool with id %s to wait for the answer (action wait), look at it (status) or stop it",
		profile, note, id, id)
	res := tools.Result{
		Head: head,
		Body: latest,
		Meta: tools.ToolMeta{
			V:       1,
			OK:      true,
			Status:  tools.StatusOK,
			State:   state,
			Summary: summary,
		},
	}
	applyUserReleasedWait(&res, settlement, id, false)
	return res, nil
}

// watchHandle binds run to the handle id and starts the goroutine that marks the handle running
// when the target run begins and completes it with the message's outcome; ended closes once the
// handle is completed. A stop that reached the handle before the run existed stops it now.
func (p *profileMessageTool) watchHandle(id, profile string, plan ProfileMessagePlan, run ProfileMessageRun) <-chan struct{} {
	host := p.host
	if reason := host.setProfileMessageRun(id, run); reason != "" {
		run.Stop(reason)
	}
	shown, _, _ := shownTranscripts(plan)
	file := transcriptFile(plan)
	if shown == file {
		shown = ""
	}
	host.seedActivity(id, file, shown)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		select {
		case <-run.Started():
			host.Manager().MarkRunning(id)
		case <-run.Done():
		}
		<-run.Done()
		outcome := run.Outcome()
		host.dropProfileMessageRun(id)
		// The signal is queued before ended closes, so a call released by it finds it.
		result := p.asyncResult(profile, outcome)
		// The whole answer is saved before the cut the result carries, so ref holds what the
		// summary and the response budget could not.
		host.saveFinal(string(asyncKindProfileMessage), id, outcome, &result)
		result.RefTranscript = transcriptRef(plan)
		_, _ = host.Manager().Complete(id, result)
	}()
	return ended
}

// ErrHandleNotResumed is a ResumeProfileMessage that did not reopen the handle (it wraps the
// manager's reason, asyncmgr.ErrForeignHandle among them): nothing was started.
var ErrHandleNotResumed = errors.New("the profile_message handle was not reopened")

// ResumeProfileMessage sends again, under its own handle id, a profile_message call that waited
// for a busy target when the server stopped (CORE-11): the handle, which the restart or the close
// ended (asyncmgr.Manager.ReopenRecoveredQueued), is queued again for owner, plan is started, and
// the handle follows its run and end as a new one does. settings are the caller's profile_message
// settings and profile the target as the caller named it, for the result's text. A handle that
// cannot be reopened fails with ErrHandleNotResumed and plan is not started; a start that fails
// completes the handle as failed, unread, and returns the start's error.
func (h *AsyncHost) ResumeProfileMessage(ctx context.Context, id, owner, profile string, settings sessionfs.NativeProfileMessageSettings, plan ProfileMessagePlan) (ProfileMessageRun, error) {
	// The driver is in place before the handle is live again, so a stop or the host's close
	// reaches the message.
	h.attachProfileMessage()
	// Marked starting before it is live again, so a stop that comes before the run exists is kept
	// for it (setProfileMessageRun).
	h.beginProfileMessage(id)
	if err := h.manager.ReopenRecoveredQueued(id, owner, asyncKindProfileMessage); err != nil {
		h.abandonProfileMessage(id)
		return nil, fmt.Errorf("%w: %w", ErrHandleNotResumed, err)
	}
	run, err := plan.Start(ctx)
	if err != nil {
		h.abandonProfileMessage(id)
		// Nobody is waiting on this call: the failure stays unread for the handle's owner. A start
		// cut by the server's close ends the handle as that close would, so the next start can
		// reopen it again.
		result := asyncmgr.Result{State: asyncmgr.StateFailed, Reason: boundedReason(err.Error())}
		if ctx.Err() != nil {
			result = asyncmgr.Result{State: asyncmgr.StateLost, Reason: asyncmgr.ReasonShutdown}
		}
		_, _ = h.manager.Complete(id, result)
		return nil, err
	}
	tool := &profileMessageTool{settings: settings, host: h}
	tool.watchHandle(id, profile, plan, run)
	return run, nil
}

// profileMessageAsyncResult maps how a message ended to the unified result. The answer, or
// whatever final text the target left, is kept in the record, so it is delivered once even
// after the target moved on to another caller's task. With no text the summary is the
// failure itself, so a wait explains it. The text it delivers is cut to result_max_bytes and
// says so (cut), also when the remote already cut it; bytes is the size of the whole answer,
// which profileFinalText gives and the caller saves behind ref.
func (p *profileMessageTool) asyncResult(profile string, outcome ProfileMessageOutcome) asyncmgr.Result {
	text, cut := cutUTF8(strings.TrimSpace(outcome.Text), int64(p.settings.ResultMaxBytes))
	result := asyncmgr.Result{Summary: text, Detail: text, Cut: cut || outcome.Cut, Trace: outcome.Trace, Reason: outcome.Reason}
	if text != "" {
		result.Bytes = int64(len(profileFinalText(outcome)))
	}
	// A target that ran in a worktree of its own says where its changes are, as a sub-agent's
	// handle does (subagent_async.go): first, so a cut summary keeps the branch name whole.
	withWorktree := func(text string) string { return worktreeFirst(outcome.Worktree, text) }
	if outcome.Err == nil {
		result.State, result.OK = asyncmgr.StateDone, true
		result.Summary, result.Detail = withWorktree(result.Summary), withWorktree(result.Detail)
		return result
	}
	code, message := p.failure(profile, outcome.Err)
	result.Code = code
	switch {
	case errors.Is(outcome.Err, ErrProfileStopped):
		result.State = asyncmgr.StateStopped
	case errors.Is(outcome.Err, ErrProfileTimeout):
		result.State = asyncmgr.StateTimedOut
	case errors.Is(outcome.Err, ErrRemoteLost):
		result.State = asyncmgr.StateLost
	default:
		result.State = asyncmgr.StateFailed
	}
	if result.Reason == "" || result.State == asyncmgr.StateFailed {
		result.Reason = boundedReason(message)
	}
	if text == "" {
		result.Summary, result.Detail = message, message
	}
	result.Summary, result.Detail = withWorktree(result.Summary), withWorktree(result.Detail)
	return result
}

// profileMessageDriver is the async driver of kind profile_message: it stops a queued or
// running message. The message reports its own end.
type profileMessageDriver struct{ host *AsyncHost }

func (d *profileMessageDriver) Kind() asyncmgr.Kind { return asyncKindProfileMessage }

func (d *profileMessageDriver) Stop(id, reason string) {
	d.host.stopProfileMessage(id, reason)
}

func (d *profileMessageDriver) latest(id string, info latestInfo, prev any, cfg asyncmgr.Config, now time.Time) (string, any) {
	run := d.host.profileMessageRun(id)
	if remote, ok := run.(*remoteRun); ok {
		return remoteLatest(remote, info, now), prev
	}
	if run == nil {
		return "", prev
	}
	return activityLatest("", info, prev, cfg, now, !info.inline)
}

func (d *profileMessageDriver) Detail(id string, maxBytes int) string {
	run := d.host.profileMessageRun(id)
	if run == nil {
		return ""
	}
	text, _ := cutUTF8(run.Status(), int64(maxBytes))
	return text
}

// profileFinalText is the whole answer of a message as the handle saves it: the worktree line
// first, as in the delivered text, then the answer uncut. Empty when the target left no text.
func profileFinalText(outcome ProfileMessageOutcome) string {
	text := strings.TrimSpace(outcome.Text)
	if text == "" {
		return ""
	}
	return worktreeFirst(outcome.Worktree, text)
}

// worktreeFirst puts the worktree line of a target that ran in a worktree of its own before text.
func worktreeFirst(worktree *DelegatedWorktreeResult, text string) string {
	if worktree == nil || worktree.Text == "" {
		return text
	}
	return strings.TrimSpace(worktree.Text + "\n" + text)
}

// transcriptFile is the target's messages.jsonl itself, for the host's own reads (the activity
// cursor), never shown to the model. A remote message has none here.
func transcriptFile(plan ProfileMessagePlan) string {
	if known, ok := plan.(ProfileMessageTranscripts); ok {
		target, _ := known.Transcripts()
		return target
	}
	return ""
}

// transcriptRef is the target's messages.jsonl, the ref_transcript of the handle: where the
// full work of a message is, or its label when the target is in another workspace. A remote
// message's is the remote profile, remote:<binding>/<session>/<profile>, whose transcript is on
// that server.
func transcriptRef(plan ProfileMessagePlan) string {
	if remote, ok := plan.(*remotePlan); ok {
		return remoteTranscriptRef(remote.target, "")
	}
	target, _, _ := shownTranscripts(plan)
	return target
}
