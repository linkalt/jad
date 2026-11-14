package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"jad/backend-go/internal/tools"
)

const (
	waitReleaseMaxRequestIDBytes = 256
	waitReleaseMaxMessageBytes   = 8192
	maxWaitReleaseReceipts       = 64
)

// WaitControlActive describes one eligible active async.wait call on a running turn.
type WaitControlActive struct {
	WaitID          string `json:"wait_id"`
	CallID          string `json:"call_id"`
	EffectiveWaitMs int64  `json:"effective_wait_ms"`
	StartedAt       string `json:"started_at"`
	DeadlineAt      string `json:"deadline_at"`
	CanStop         bool   `json:"can_stop"`
	Messages        string `json:"messages,omitempty"`
}

// WaitControlReply describes a non-empty async(wait, messages=...) reply that arrived
// after the user released an earlier wait in the same run.
type WaitControlReply struct {
	CallID   string `json:"call_id"`
	Messages string `json:"messages"`
	Seq      uint64 `json:"seq"`
}

// WaitControlsState is the SSE payload for the run-scoped "wait_controls" event.
type WaitControlsState struct {
	TurnID       string              `json:"turn_id"`
	Seq          uint64              `json:"seq"`
	Active       []WaitControlActive `json:"active"`
	CallMessages map[string]string   `json:"call_messages,omitempty"`
	LatestReply  *WaitControlReply   `json:"latest_reply,omitempty"`
}

type waitControlState uint8

const (
	waitStateActive waitControlState = iota
	waitStateUserReleased
	waitStateSettled
)

type waitControlEntry struct {
	waitID          string
	callID          string
	effectiveWaitMs int64
	startedAt       time.Time
	deadlineAt      time.Time
	messages        string
	state           waitControlState
	releaseCh       chan struct{}
	userReleased    bool
	userMessage     string
	elapsedMs       int64
	remainingMs     int64
}

type waitReleaseResult struct {
	WaitID      string `json:"wait_id"`
	CallID      string `json:"call_id"`
	RequestID   string `json:"request_id"`
	Status      string `json:"status"`
	ElapsedMs   int64  `json:"elapsed_ms"`
	RemainingMs int64  `json:"remaining_ms"`
}

type waitReleaseReceipt struct {
	WaitID string
	Result waitReleaseResult
}

type waitControlHandler struct {
	run *activeRun
}

type waitControlSession struct {
	run   *activeRun
	entry *waitControlEntry
}

func newWaitControlID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "w_" + hex.EncodeToString(raw[:]), nil
}

// canWaitControl reports whether the run's async waits may get wait controls: a user's run
// that supports interaction, or a local profile_message run whose caller's
// tools.native.profile_message.wait_controls is on (depth 1 or more; a remote server's run has
// depth 0 and never sets the flag). The async tool still applies the profile's own
// waiting_conversation rules to every wait.
func (r *activeRun) canWaitControl() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.supportsInteraction {
		return false
	}
	if r.source == "" && r.depth == 0 {
		return true
	}
	return r.source == profileMessageSource && r.depth >= 1 && r.delegatedWaitControl
}

func (r *activeRun) waitControlHandler() tools.WaitControlHandler {
	if r == nil {
		return nil
	}
	return waitControlHandler{run: r}
}

func (h waitControlHandler) IsConversationActive() bool {
	if h.run == nil {
		return false
	}
	r := h.run
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status == "running" && r.waitConversationActive
}

func (r *activeRun) markWaitConversationFromSteer() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" {
		return
	}
	if r.waitConversationActive || r.waitSeq > 0 {
		r.waitConversationActive = true
		r.awaitingReply = true
	}
}

func (h waitControlHandler) PublishMessages(callID string, messages string) {
	if h.run == nil {
		return
	}
	trimmed := strings.TrimSpace(messages)
	if trimmed == "" || callID == "" {
		return
	}
	r := h.run
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" {
		return
	}
	if r.waitCallMessages == nil {
		r.waitCallMessages = make(map[string]string)
	}
	r.waitCallMessages[callID] = trimmed
	if r.awaitingReply {
		r.awaitingReply = false
		r.waitReplySeq++
		r.latestWaitReply = &WaitControlReply{
			CallID:   callID,
			Messages: trimmed,
			Seq:      r.waitReplySeq,
		}
	}
	r.waitSeq++
	r.pushWaitControlsLocked()
}

func (h waitControlHandler) StartWait(reg tools.WaitControlRegistration) (tools.WaitControlSession, bool) {
	if h.run == nil {
		return nil, false
	}
	waitID, err := newWaitControlID()
	if err != nil {
		return nil, false
	}
	startedAt := reg.StartedAt.UTC()
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	deadlineAt := reg.DeadlineAt.UTC()
	if deadlineAt.IsZero() && reg.EffectiveWaitMs > 0 {
		deadlineAt = startedAt.Add(time.Duration(reg.EffectiveWaitMs) * time.Millisecond)
	}
	trimmedMsg := strings.TrimSpace(reg.Messages)
	entry := &waitControlEntry{
		waitID:          waitID,
		callID:          reg.CallID,
		effectiveWaitMs: reg.EffectiveWaitMs,
		startedAt:       startedAt,
		deadlineAt:      deadlineAt,
		messages:        trimmedMsg,
		state:           waitStateActive,
		releaseCh:       make(chan struct{}),
	}
	r := h.run
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" {
		return nil, false
	}
	if reg.CallID != "" && trimmedMsg != "" && r.waitCallMessages[reg.CallID] == "" {
		if r.waitCallMessages == nil {
			r.waitCallMessages = make(map[string]string)
		}
		r.waitCallMessages[reg.CallID] = trimmedMsg
	}
	if r.waitEntries == nil {
		r.waitEntries = make(map[string]*waitControlEntry)
	}
	r.waitEntries[waitID] = entry
	r.activeWaitOrder = append(r.activeWaitOrder, waitID)
	r.waitSeq++
	r.pushWaitControlsLocked()
	return &waitControlSession{run: r, entry: entry}, true
}

func (s *waitControlSession) Release() <-chan struct{} {
	if s == nil || s.entry == nil {
		return nil
	}
	return s.entry.releaseCh
}

func (s *waitControlSession) Finish(released bool) tools.WaitControlSettlement {
	if s == nil || s.run == nil || s.entry == nil {
		return tools.WaitControlSettlement{UserReleased: released}
	}
	return s.run.finishWait(s.entry, released)
}

func (r *activeRun) finishWait(entry *waitControlEntry, released bool) tools.WaitControlSettlement {
	if r == nil || entry == nil {
		return tools.WaitControlSettlement{UserReleased: released}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch entry.state {
	case waitStateUserReleased:
		entry.state = waitStateSettled
		return tools.WaitControlSettlement{
			UserReleased: true,
			Message:      entry.userMessage,
			ElapsedMs:    entry.elapsedMs,
			RemainingMs:  entry.remainingMs,
		}
	case waitStateActive:
		entry.state = waitStateSettled
		r.removeActiveWaitOrderLocked(entry.waitID)
		if r.status == "running" {
			r.waitSeq++
			r.pushWaitControlsLocked()
		}
		return tools.WaitControlSettlement{UserReleased: released}
	default:
		return tools.WaitControlSettlement{
			UserReleased: entry.userReleased,
			Message:      entry.userMessage,
			ElapsedMs:    entry.elapsedMs,
			RemainingMs:  entry.remainingMs,
		}
	}
}

func (r *activeRun) releaseWait(waitID, requestID, message string) (waitReleaseResult, error) {
	if r == nil {
		return waitReleaseResult{}, &StatusError{Code: http.StatusNotFound, Message: "no run of this session is active"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if receipt, ok := r.waitReleaseReceipts[requestID]; ok {
		if receipt.WaitID != waitID {
			return waitReleaseResult{}, &StatusError{Code: http.StatusConflict, Message: "request_id was already used for a different wait"}
		}
		return receipt.Result, nil
	}
	if r.status != "running" {
		return waitReleaseResult{}, &StatusError{Code: http.StatusConflict, Message: "the run has already ended"}
	}
	entry := r.waitEntries[waitID]
	if entry == nil || entry.state != waitStateActive {
		return waitReleaseResult{}, &StatusError{Code: http.StatusConflict, Message: "the async wait has already finished"}
	}
	now := time.Now()
	elapsedMs := max(int64(0), now.Sub(entry.startedAt).Milliseconds())
	remainingMs := max(int64(0), entry.deadlineAt.Sub(now).Milliseconds())
	entry.state = waitStateUserReleased
	entry.userReleased = true
	entry.userMessage = message
	entry.elapsedMs = elapsedMs
	entry.remainingMs = remainingMs
	close(entry.releaseCh)
	r.waitConversationActive = true
	r.awaitingReply = true
	r.removeActiveWaitOrderLocked(waitID)
	r.waitSeq++
	r.pushWaitControlsLocked()

	result := waitReleaseResult{
		WaitID:      waitID,
		CallID:      entry.callID,
		RequestID:   requestID,
		Status:      "released",
		ElapsedMs:   elapsedMs,
		RemainingMs: remainingMs,
	}
	r.storeWaitReleaseReceiptLocked(requestID, waitID, result)
	return result, nil
}

func (r *activeRun) storeWaitReleaseReceiptLocked(requestID, waitID string, result waitReleaseResult) {
	if r.waitReleaseReceipts == nil {
		r.waitReleaseReceipts = make(map[string]waitReleaseReceipt)
	}
	if len(r.waitReleaseReceiptOrder) >= maxWaitReleaseReceipts {
		oldest := r.waitReleaseReceiptOrder[0]
		copy(r.waitReleaseReceiptOrder, r.waitReleaseReceiptOrder[1:])
		r.waitReleaseReceiptOrder = r.waitReleaseReceiptOrder[:len(r.waitReleaseReceiptOrder)-1]
		delete(r.waitReleaseReceipts, oldest)
	}
	r.waitReleaseReceipts[requestID] = waitReleaseReceipt{
		WaitID: waitID,
		Result: result,
	}
	r.waitReleaseReceiptOrder = append(r.waitReleaseReceiptOrder, requestID)
}

func (r *activeRun) removeActiveWaitOrderLocked(waitID string) {
	r.activeWaitOrder = slices.DeleteFunc(r.activeWaitOrder, func(id string) bool {
		return id == waitID
	})
}

func (r *activeRun) waitControlsPayloadLocked() WaitControlsState {
	active := make([]WaitControlActive, 0, len(r.activeWaitOrder))
	for _, waitID := range r.activeWaitOrder {
		entry := r.waitEntries[waitID]
		if entry == nil || entry.state != waitStateActive {
			continue
		}
		active = append(active, WaitControlActive{
			WaitID:          entry.waitID,
			CallID:          entry.callID,
			EffectiveWaitMs: entry.effectiveWaitMs,
			StartedAt:       entry.startedAt.UTC().Format(time.RFC3339Nano),
			DeadlineAt:      entry.deadlineAt.UTC().Format(time.RFC3339Nano),
			CanStop:         true,
			Messages:        entry.messages,
		})
	}
	var callMessages map[string]string
	if len(r.waitCallMessages) > 0 {
		callMessages = make(map[string]string, len(r.waitCallMessages))
		for k, v := range r.waitCallMessages {
			callMessages[k] = v
		}
	}
	var latestReply *WaitControlReply
	if r.latestWaitReply != nil {
		copyReply := *r.latestWaitReply
		latestReply = &copyReply
	}
	return WaitControlsState{
		TurnID:       r.turnID,
		Seq:          r.waitSeq,
		Active:       active,
		CallMessages: callMessages,
		LatestReply:  latestReply,
	}
}

func (r *activeRun) pushWaitControlsLocked() {
	event, err := makeSSEEvent("wait_controls", r.waitControlsPayloadLocked())
	if err != nil {
		return
	}
	for queue := range r.subscribers {
		if !queue.push(event, false) {
			delete(r.subscribers, queue)
		}
	}
}

func (h *Handler) handleRunWaitRelease(w http.ResponseWriter, r *http.Request, reference, profile string) {
	resolved, err := h.resolve(r.Context(), reference, profile, "")
	if err != nil {
		writeJSONError(w, err)
		return
	}
	run := h.runs.current(h.runKey(resolved))
	if run == nil {
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "no run of this session is active"})
		return
	}
	fields, err := readInteractionBody(w, r, h.maxBodyBytes)
	if err != nil {
		writeJSONError(w, err)
		return
	}
	waitID, requestID, message, parseErr := parseWaitReleaseBody(fields)
	if parseErr != nil {
		writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: parseErr.Error()})
		return
	}
	result, releaseErr := run.releaseWait(waitID, requestID, message)
	if releaseErr != nil {
		writeJSONError(w, releaseErr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"wait_release": result})
}

func parseWaitReleaseBody(fields map[string]json.RawMessage) (waitID, requestID, message string, err error) {
	rawWaitID, ok := fields["wait_id"]
	if !ok || !isJSONString(rawWaitID) || json.Unmarshal(rawWaitID, &waitID) != nil || strings.TrimSpace(waitID) == "" {
		return "", "", "", errors.New("wait_id must be a non-empty string")
	}
	rawRequestID, ok := fields["request_id"]
	if !ok || !isJSONString(rawRequestID) || json.Unmarshal(rawRequestID, &requestID) != nil || strings.TrimSpace(requestID) == "" {
		return "", "", "", errors.New("request_id must be a non-empty string")
	}
	if len(requestID) > waitReleaseMaxRequestIDBytes {
		return "", "", "", errors.New("request_id must be at most 256 bytes")
	}
	if rawMessage, exists := fields["message"]; exists {
		if !isJSONString(rawMessage) || json.Unmarshal(rawMessage, &message) != nil {
			return "", "", "", errors.New("message must be a string")
		}
		message = strings.TrimSpace(message)
		if len(message) > waitReleaseMaxMessageBytes {
			return "", "", "", errors.New("message must be at most 8192 bytes")
		}
	}
	return waitID, requestID, message, nil
}

func isJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '"'
}
