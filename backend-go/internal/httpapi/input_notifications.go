package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

type inputAcceptedPayload struct {
	TurnID          string `json:"turn_id"`
	HasMessage      bool   `json:"has_message"`
	MessageID       string `json:"message_id,omitempty"`
	ClientMessageID string `json:"client_message_id,omitempty"`
	// Settings is the admitted locked primary selection of the visible user message, the
	// canonical projection of that record. It is present only with message_id and a whole
	// provider and model pair; any other marker keeps its keys unchanged.
	Settings *webui.MessageSettings `json:"settings,omitempty"`
}

type steerAppendMarker struct {
	HasMessage      bool   `json:"has_message"`
	MessageID       string `json:"message_id,omitempty"`
	ClientMessageID string `json:"client_message_id,omitempty"`
	Sequence        uint64 `json:"sequence,omitempty"`
}

type steerStateSnapshot struct {
	TurnID           string             `json:"turn_id"`
	PersistedThrough uint64             `json:"persisted_through"`
	Closed           bool               `json:"closed"`
	Last             *steerAppendMarker `json:"last,omitempty"`
}

type steerEventPayload struct {
	TurnID           string            `json:"turn_id"`
	Items            []json.RawMessage `json:"items"`
	HasMessage       bool              `json:"has_message"`
	MessageID        string            `json:"message_id,omitempty"`
	ClientMessageID  string            `json:"client_message_id,omitempty"`
	Sequence         uint64            `json:"sequence,omitempty"`
	PersistedThrough uint64            `json:"persisted_through"`
}

type droppedSteerDescriptor struct {
	ClientMessageID string `json:"client_message_id,omitempty"`
	Sequence        uint64 `json:"sequence,omitempty"`
	WriteFailed     bool   `json:"write_failed"`
}

type steerDroppedPayload struct {
	TurnID   string                   `json:"turn_id"`
	Inputs   []json.RawMessage        `json:"inputs"`
	Messages []droppedSteerDescriptor `json:"messages"`
}

func sanitizeClientMessageID(token string) string {
	if !transcript.ValidClientMessageID(token) {
		return ""
	}
	return token
}

func sanitizeSteerSequence(sequence uint64) uint64 {
	if sequence > session.MaxSteerSequence {
		return 0
	}
	return sequence
}

func buildInputAcceptedPayload(turnID, clientMessageID string, input session.PersistedInput) inputAcceptedPayload {
	var messageID string
	var settings *webui.MessageSettings
	if input.HasMessage {
		messageID = fmt.Sprintf("session-user-o%d", input.MessageOffset)
		// Only the admitted read-back of the append is used, never a requested or prepared offer.
		if projected := webui.ProjectUserSettings(&input.Settings); projected != nil && projected.Provider != "" {
			settings = projected
		}
	}
	return inputAcceptedPayload{
		TurnID:          turnID,
		HasMessage:      input.HasMessage,
		MessageID:       messageID,
		ClientMessageID: sanitizeClientMessageID(clientMessageID),
		Settings:        settings,
	}
}

func buildSteerAppendMarker(stored session.SteerStored) steerAppendMarker {
	var messageID string
	if stored.Result.HasMessage {
		messageID = fmt.Sprintf("session-user-o%d", stored.Result.MessageOffset)
	}
	return steerAppendMarker{
		HasMessage:      stored.Result.HasMessage,
		MessageID:       messageID,
		ClientMessageID: sanitizeClientMessageID(stored.ClientMessageID),
		Sequence:        sanitizeSteerSequence(stored.Sequence),
	}
}

func buildSteerEventPayload(turnID string, stored session.SteerStored, persistedThrough uint64, last steerAppendMarker) steerEventPayload {
	return steerEventPayload{
		TurnID:           turnID,
		Items:            rawItems(stored.Items),
		HasMessage:       last.HasMessage,
		MessageID:        last.MessageID,
		ClientMessageID:  last.ClientMessageID,
		Sequence:         last.Sequence,
		PersistedThrough: persistedThrough,
	}
}

func buildSteerDroppedPayload(turnID string, dropped []session.SteerMessage) steerDroppedPayload {
	inputs := make([]json.RawMessage, len(dropped))
	messages := make([]droppedSteerDescriptor, len(dropped))
	for index, message := range dropped {
		inputs[index] = message.Input
		messages[index] = droppedSteerDescriptor{
			ClientMessageID: sanitizeClientMessageID(message.ClientMessageID),
			Sequence:        sanitizeSteerSequence(message.Sequence),
			WriteFailed:     message.WriteFailed,
		}
	}
	return steerDroppedPayload{
		TurnID:   turnID,
		Inputs:   withoutInlineData(inputs),
		Messages: messages,
	}
}

// publishInputAccepted records the initiating input replay marker and notifies live
// subscribers atomically with respect to beginSubscribe's point P. Encoding runs
// outside r.mu and encoding failures never fail the run or clear accepted state.
func (r *activeRun) publishInputAccepted(input session.PersistedInput, logger *slog.Logger) {
	if r == nil {
		return
	}
	event, err := makeSSEEvent("input", buildInputAcceptedPayload(r.turnID, r.clientMessageID, input))
	if err != nil {
		logging.Or(logger).Warn("failed to encode input acceptance event", slog.Any("error", err))
		return
	}
	r.mu.Lock()
	if r.status != "running" {
		r.mu.Unlock()
		return
	}
	r.inputAcceptedEvent = &event
	r.pushToSubscribersLocked(event)
	r.mu.Unlock()
}

// publishSteerStored advances the compact steering replay slot and publishes the
// enriched live steer event (or the compact steer_state event if the legacy items frame
// fails to encode) atomically with respect to beginSubscribe's point P.
func (r *activeRun) publishSteerStored(stored session.SteerStored, logger *slog.Logger) {
	if r == nil {
		return
	}
	last := buildSteerAppendMarker(stored)
	for {
		r.mu.Lock()
		if r.status != "running" || (r.steerState != nil && r.steerState.Closed) {
			r.mu.Unlock()
			return
		}
		prev := r.steerState
		var watermark uint64
		if prev != nil {
			watermark = prev.PersistedThrough
		}
		r.mu.Unlock()

		nextWatermark := watermark
		if last.Sequence > nextWatermark {
			nextWatermark = last.Sequence
		}
		snapshot := steerStateSnapshot{
			TurnID:           r.turnID,
			PersistedThrough: nextWatermark,
			Closed:           false,
			Last:             &last,
		}
		stateEvent, stateErr := makeSSEEvent("steer_state", snapshot)
		if stateErr != nil {
			logging.Or(logger).Warn("failed to encode steering state event", slog.Any("error", stateErr))
			return
		}
		liveEvent, steerErr := makeSSEEvent("steer", buildSteerEventPayload(r.turnID, stored, nextWatermark, last))
		if steerErr != nil {
			logging.Or(logger).Warn("failed to encode steering message event", slog.Any("error", steerErr))
			liveEvent = stateEvent
		}

		r.mu.Lock()
		if r.status != "running" || (r.steerState != nil && r.steerState.Closed) {
			r.mu.Unlock()
			return
		}
		if r.steerState != prev {
			r.mu.Unlock()
			continue
		}
		r.steerState = &snapshot
		r.steerStateEvent = &stateEvent
		r.pushToSubscribersLocked(liveEvent)
		r.mu.Unlock()
		return
	}
}

// finalizeSteerState marks the compact steering replay slot closed for steering-enabled
// runs (preserving any saved watermark and last entry) and publishes the final steer_state
// frame live before terminal events. It is idempotent and does nothing for runs with
// steering turned off unless a steer append was recorded.
func (r *activeRun) finalizeSteerState(logger *slog.Logger) {
	if r == nil {
		return
	}
	for {
		r.mu.Lock()
		if r.status != "running" || (!r.steerEnabled && r.steerState == nil) || (r.steerState != nil && r.steerState.Closed) {
			r.mu.Unlock()
			return
		}
		prev := r.steerState
		r.mu.Unlock()

		next := steerStateSnapshot{
			TurnID: r.turnID,
			Closed: true,
		}
		if prev != nil {
			next.PersistedThrough = prev.PersistedThrough
			if prev.Last != nil {
				lastCopy := *prev.Last
				next.Last = &lastCopy
			}
		}
		stateEvent, err := makeSSEEvent("steer_state", next)
		if err != nil {
			logging.Or(logger).Warn("failed to encode final steering state event", slog.Any("error", err))
			return
		}

		r.mu.Lock()
		if r.status != "running" || (r.steerState != nil && r.steerState.Closed) {
			r.mu.Unlock()
			return
		}
		if r.steerState != prev {
			r.mu.Unlock()
			continue
		}
		r.steerState = &next
		r.steerStateEvent = &stateEvent
		r.pushToSubscribersLocked(stateEvent)
		r.mu.Unlock()
		return
	}
}

// publishSteerDroppedMessages reports accepted steering messages that the run ended
// before storing, preserving order, correlation metadata, and write-failure attribution
// with inline image/file data redacted.
func publishSteerDroppedMessages(run *activeRun, dropped []session.SteerMessage, logger *slog.Logger) {
	if run == nil || len(dropped) == 0 {
		return
	}
	logging.Or(logger).Warn("steering messages dropped: the run ended before storing them", slog.Int("count", len(dropped)))
	if err := run.publish("steer_dropped", buildSteerDroppedPayload(run.turnID, dropped)); err != nil {
		logging.Or(logger).Warn("failed to publish dropped steering messages", slog.Any("error", err))
	}
}

// closeSteerAndFinalize closes the run's steering queue once via CloseMessages (reporting
// any unclosed dropped entries) and finalizes the compact steering state before terminal
// run completion or failure.
func closeSteerAndFinalize(run *activeRun, logger *slog.Logger) {
	if run == nil {
		return
	}
	if dropped := run.steer.CloseMessages(); len(dropped) > 0 {
		publishSteerDroppedMessages(run, dropped, logger)
	}
	run.finalizeSteerState(logger)
}
