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

func (p *profileMessageTool) blockFor(arguments map[string]any, execution tools.ExecutionContext) time.Duration {
	if p.host == nil {
		return 0
	}
	return agentBlock(p.host.Config(), arguments, p.settings.DefaultBlockMs, execution.BatchWaiting)
}

// beginProfileMessageWaits marks the owner's run as blocked on the profile_message handles
// an async wait is about to wait for (the named ones, or all of its live ones).
func (h *AsyncHost) beginProfileMessageWaits(owner string, ids []string) func() {
	if len(ids) == 0 {
		list, err := h.manager.List(asyncmgr.ListQuery{Owner: owner, State: "active", Kind: asyncKindProfileMessage, Limit: h.Config().ListMaxLimit})
		if err != nil {
			return func() {}
		}
		for _, item := range list.Items {
			ids = append(ids, item.ID)
		}
	}
	var ends []func()
	for _, id := range ids {
		blocker, ok := h.profileMessageRun(id).(ProfileMessageBlocker)
		if !ok {
			continue
		}
		if _, err := h.manager.Status(owner, id); err != nil {
			continue
		}
		ends = append(ends, blocker.BeginWait())
	}
	return func() {
		for _, end := range ends {
			end()
		}
	}
}

// runHandle sends the message as a handle of the async manager and blocks up to block_ms
// for its end. The handle outlives the call: the call ending stops the wait, never the
// message.
func (p *profileMessageTool) runHandle(ctx context.Context, callID, profile, message, owner string, plan ProfileMessagePlan, block time.Duration) (tools.Result, error) {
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

	if blocker, ok := run.(ProfileMessageBlocker); ok {
		defer blocker.EndStartWait()
	}
	timer := time.NewTimer(block)
	defer timer.Stop()
	select {
	case <-ended:
		host.Manager().MarkRead(owner, id)
		return p.renderOutcome(callID, profile, run.Outcome(), profileMessageInformation(plan, run))
	case <-timer.C:
	case <-ctx.Done():
		return tools.Result{}, ctx.Err()
	}
	select {
	case <-ended:
		host.Manager().MarkRead(owner, id)
		return p.renderOutcome(callID, profile, run.Outcome(), profileMessageInformation(plan, run))
	default:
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
	info := append([]tools.Information{
		{Key: "run", Value: id},
		{Key: "state", Value: state},
	}, profileMessageInformation(plan, run)...)
	if latest != "" {
		info = append(info, tools.Information{Key: "latest", Value: latest})
	}
	head := []tools.Information{{Key: "run", Value: id}}
	if state == "queued" {
		head = append(head, tools.Information{Key: "state", Value: "queued"})
	}
	return tools.Result{
		Head: head,
		Body: latest,
		Meta: tools.ToolMeta{
			V:      1,
			OK:     true,
			Status: tools.StatusOK,
			State:  state,
		},
		V1: &tools.ResultOptions{
			Status: tools.StatusOK,
			Summary: fmt.Sprintf("Profile %s %s (message %s). Do not send the message again: use the async tool with id %s to wait for the answer (action wait), look at it (status) or stop it",
				profile, note, id, id),
			Information: info,
		},
	}, nil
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
// message has none here.
func transcriptRef(plan ProfileMessagePlan) string {
	target, _, _ := shownTranscripts(plan)
	return target
}
