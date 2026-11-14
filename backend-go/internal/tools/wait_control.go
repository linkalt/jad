package tools

import "time"

// WaitControlRegistration describes an eligible async wait call that exposes a per-call
// Stop control while blocking.
type WaitControlRegistration struct {
	CallID          string
	EffectiveWaitMs int64
	StartedAt       time.Time
	DeadlineAt      time.Time
	Messages        string
}

// WaitControlSettlement describes how an active wait control settled when WaitWithRelease
// returned. UserReleased is true if a user release was claimed (either waking the wait or
// winning concurrently before Finish).
type WaitControlSettlement struct {
	UserReleased bool
	Message      string
	ElapsedMs    int64
	RemainingMs  int64
}

// WaitControlSession tracks one active wait registration until it settles.
type WaitControlSession interface {
	Release() <-chan struct{}
	Finish(released bool) WaitControlSettlement
}

// WaitControlHandler connects an eligible foreground async.wait call to the active run stream.
type WaitControlHandler interface {
	PublishMessages(callID string, messages string)
	StartWait(reg WaitControlRegistration) (WaitControlSession, bool)
	IsConversationActive() bool
}
