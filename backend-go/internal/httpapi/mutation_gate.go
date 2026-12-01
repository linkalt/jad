package httpapi

import (
	"time"

	"jad/backend-go/internal/sessiongate"
)

// newSessionGate returns the gate the resolver shares, or a private one for a resolver
// that does not share it.
func newSessionGate(resolver SessionResolver) *sessiongate.Gate {
	if shared, ok := resolver.(SessionGater); ok {
		if gate := shared.SessionGate(); gate != nil {
			return gate
		}
	}
	return &sessiongate.Gate{}
}

// runIsActive reports whether a run of key is still running.
func (h *Handler) runIsActive(key string) bool {
	run := h.runs.current(key)
	return run != nil && run.state() == "running"
}

// RunState is the status of the newest run of a session profile that the registry still holds,
// with when it started and, once it ended, when it ended (UTC). The zero value means no run is
// held, as RunStatus's empty string does. Status, StartedAt and FinishedAt are read together.
type RunState struct {
	Status     string
	StartedAt  time.Time
	FinishedAt time.Time
}

// RunState is RunStatus with the run's times. It picks the same run as RunStatus.
func (h *Handler) RunState(reference, profile string) RunState {
	run := h.runs.current(h.runKey(ResolvedSession{Reference: reference, Profile: profile}))
	if run == nil {
		return RunState{}
	}
	return run.snapshot()
}

// RunActive reports whether a run of the session profile is still running. The resolver
// calls it before a reset, so the refusal is decided in the same registry the run starts in.
func (h *Handler) RunActive(reference, profile string) bool {
	return h.runIsActive(h.runKey(ResolvedSession{Reference: reference, Profile: profile}))
}

// HasActiveRuns reports whether any run is still running, of any session, a run a
// profile_message call started included. The resolver asks
// before it switches the server between one served workspace and several, which changes the
// canonical references of every session.
func (h *Handler) HasActiveRuns() bool {
	return h.runs != nil && h.runs.runningAll.Load() > 0
}

// RunStatus is the status of the newest run of the session profile that the registry still holds
// (running, completed, aborted or failed), or "" when it holds none: before the profile's first
// run, after the retention of a finished one, or after a restart.
func (h *Handler) RunStatus(reference, profile string) string {
	run := h.runs.current(h.runKey(ResolvedSession{Reference: reference, Profile: profile}))
	if run == nil {
		return ""
	}
	return run.state()
}

func (h *Handler) beginMutation(key string) bool {
	return h.gate.Begin(key)
}

func (h *Handler) endMutation(key string) {
	h.gate.End(key)
}

func (h *Handler) markRestoring(key string) func() {
	return h.gate.MarkRestoring(key)
}

func (h *Handler) isRestoring(key string) bool {
	return h.gate.Restoring(key)
}

func (h *Handler) beginRun(key, turnID string) (*activeRun, error) {
	return h.beginRunFrom(key, turnID, "", "")
}

func (h *Handler) beginRunFrom(key, turnID, source, caller string) (*activeRun, error) {
	var run *activeRun
	free, err := h.gate.WhileFree(key, func() error {
		var err error
		run, err = h.runs.beginFrom(key, turnID, source, caller)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !free {
		return nil, &StatusError{Code: 409, Message: "session profile or compaction is already changing"}
	}
	return run, nil
}
