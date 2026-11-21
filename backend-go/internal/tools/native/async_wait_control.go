package native

import (
	"context"
	"fmt"
	"slices"
	"time"

	"jad/backend-go/internal/tools"
)

// blockWaitControl blocks a handled start call until done closes, wait elapses, ctx ends or
// the user releases the wait. A wait that is eligible (the same rule as async wait:
// waiting_conversation enabled, a wait of at least min_wait_ms or an active conversation)
// registers a wait control, so the user can stop the wait with a message while the
// background handle keeps running. finished tells whether done had closed when the wait
// ended; settlement tells whether the user released it. Only a call that leaves a handle
// behind may use it: releasing an inline call would cancel nothing.
func (h *AsyncHost) blockWaitControl(ctx context.Context, execution tools.ExecutionContext, callID string, wait time.Duration, done <-chan struct{}) (finished bool, settlement tools.WaitControlSettlement, err error) {
	select {
	case <-done:
		return true, tools.WaitControlSettlement{}, nil
	default:
	}
	var (
		session tools.WaitControlSession
		release <-chan struct{}
	)
	if h != nil && execution.WaitControl != nil && wait > 0 {
		if callID == "" {
			callID = execution.CallID
		}
		cfg := h.Config()
		eligible := callID != "" && cfg.WaitingConversation.Enabled &&
			(wait >= time.Duration(cfg.WaitingConversation.MinWaitMs)*time.Millisecond || execution.WaitControl.IsConversationActive())
		if eligible {
			now := time.Now()
			if s, ok := execution.WaitControl.StartWait(tools.WaitControlRegistration{
				CallID:          callID,
				EffectiveWaitMs: wait.Milliseconds(),
				StartedAt:       now,
				DeadlineAt:      now.Add(wait),
			}); ok && s != nil {
				session = s
				release = s.Release()
			}
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	released := false
	select {
	case <-done:
	case <-timer.C:
	case <-release:
		released = true
	case <-ctx.Done():
		if session != nil {
			session.Finish(false)
		}
		return false, tools.WaitControlSettlement{}, ctx.Err()
	}
	if session != nil {
		settlement = session.Finish(released)
	}
	select {
	case <-done:
		finished = true
	default:
	}
	return finished, settlement, nil
}

// applyUserReleasedWait marks res as the result of a wait the user stopped: the user's
// message goes to the agent (head "user"), the UI gets the release record, and the summary
// says whether handleID still runs. A result of a wait nobody released is left untouched.
// The head is copied: res may share its slice with the run's own result.
func applyUserReleasedWait(res *tools.Result, settlement tools.WaitControlSettlement, handleID string, handleFinished bool) {
	if res == nil || !settlement.UserReleased {
		return
	}
	message := settlement.Message
	res.Head = append(slices.Clone(res.Head), tools.Information{Key: "user", Value: &message})
	elapsed, remaining := settlement.ElapsedMs, settlement.RemainingMs
	res.Meta.Conversation = &tools.AsyncConversation{Reason: "user_released_wait", Message: message, ElapsedMS: &elapsed, RemainingMS: &remaining}
	summary := userReleasedHandleSummary(message, handleID, handleFinished)
	if res.Meta.Summary != "" {
		summary += "\n" + res.Meta.Summary
	}
	res.Meta.Summary = summary
}

// userReleasedHandleSummary is the text for a stopped wait on one handle the call started.
func userReleasedHandleSummary(message, handleID string, handleFinished bool) string {
	switch {
	case handleFinished && message != "":
		return fmt.Sprintf("User stopped this wait and has a message for you: %q\nThe background handle %s has now finished. Answer the user directly or take the next step.", message, handleID)
	case handleFinished:
		return fmt.Sprintf("User stopped this wait without a message; the background handle %s has now finished.", handleID)
	case message != "":
		return fmt.Sprintf("User stopped this wait and has a message for you: %q\nThe background handle %s is still running; do not start it again. Reply to the user by calling async(action=\"wait\", ids=[%q], wait_ms=..., messages=\"...\") so your reply pops up in the UI while you keep waiting.", message, handleID, handleID)
	default:
		return fmt.Sprintf("User stopped this wait without a message; the background handle %s is still running. Check it with async(action=\"wait\", ids=[%q], ...) or finish if appropriate.", handleID, handleID)
	}
}
