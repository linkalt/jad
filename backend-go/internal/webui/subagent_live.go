package webui

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
)

// SubagentLiveStep follows the response a running child is writing and holds the step its
// finished parts make: a reasoning, message, tool call or hosted-tool item joins it when the
// provider reports the item done (response.output_item.done), and a tool result when its call
// settles. Stream deltas never change it, so a part shows whole or not at all. It is built by
// the rules and limits of SubagentBuilder, from the same records, so the step it holds is
// the one the transcript will give once it is closed there.
//
// It lives in memory only, for as long as the child runs; the transcript is not read or
// written by it. Its methods are safe for concurrent use (tool results of parallel calls
// arrive together) and a nil SubagentLiveStep ignores every call.
type SubagentLiveStep struct {
	mu     sync.Mutex
	limits SubagentLimits
	// responseID is the id of the response being followed, "" until the stream names it;
	// previousResponseID is that of the response committed before it. A provider that gives
	// every response one id (an adapter's fallback) is told by the two being equal.
	responseID         string
	previousResponseID string
	// committed is set once the response's record is written (Committed); stepID is the
	// transcript's id of that step then, "" when the record has no turn and step.
	committed bool
	stepID    string
	// items are the finished output items of the response, by output index; results are the
	// tool results that arrived for its calls, in order, their output already cut to
	// MaxResultBytes (full is the length before).
	items   []liveItem
	results []liveResult
	// step is the step items and results make, nil when they make none; open says whether a
	// call it kept still waits for its result.
	step *SubagentStep
	open bool
}

type liveItem struct {
	index int64
	raw   json.RawMessage
}

type liveResult struct {
	part Part
	full int
}

// NewSubagentLiveStep starts following a child with the limits of its snapshots; a limit of
// zero or less takes its default, as NewSubagentBuilder does.
func NewSubagentLiveStep(limits SubagentLimits) *SubagentLiveStep {
	return &SubagentLiveStep{limits: NewSubagentBuilder("", limits).limits}
}

var (
	liveCreatedMarker   = []byte("response.created")
	liveItemDoneMarker  = []byte("response.output_item.done")
	liveCompletedMarker = []byte("response.completed")
	liveFailedMarker    = []byte("response.failed")
)

// Event takes one provider stream event of the child, as the runner hands it on. Only
// response.created (a new response begins), response.output_item.done (an item finished),
// response.completed (the response's id) and response.failed (the response is no step) are
// read; every other event, each delta included, is ignored.
func (l *SubagentLiveStep) Event(raw json.RawMessage) {
	if l == nil {
		return
	}
	// The markers only decide whether an event is worth parsing (a delta's text may hold
	// the words); its own type decides what it is.
	if !bytes.Contains(raw, liveItemDoneMarker) && !bytes.Contains(raw, liveCreatedMarker) && !bytes.Contains(raw, liveCompletedMarker) && !bytes.Contains(raw, liveFailedMarker) {
		return
	}
	var event struct {
		Type        string          `json:"type"`
		OutputIndex *int64          `json:"output_index"`
		Item        json.RawMessage `json:"item"`
		Response    struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch event.Type {
	case "response.created":
		l.reset()
		l.responseID = event.Response.ID
	case "response.output_item.done":
		if len(event.Item) == 0 {
			return
		}
		// A provider that sends no response.created starts its next response with an item.
		if l.committed {
			l.reset()
		}
		index := int64(len(l.items))
		if event.OutputIndex != nil {
			index = *event.OutputIndex
		}
		l.items = append(l.items, liveItem{index: index, raw: slices.Clone(event.Item)})
		// The record lists its output by index, whatever order the items finished in.
		slices.SortStableFunc(l.items, func(a, b liveItem) int { return cmp.Compare(a.index, b.index) })
		l.build()
	case "response.completed":
		if !l.committed && l.responseID == "" {
			l.responseID = event.Response.ID
		}
	case "response.failed":
		l.reset()
	}
}

// Committed takes the response.completed record the runner just wrote for the response. A
// step whose calls all have a result (or that has no call) is then in the transcript and is
// let go; one with a call still running stays, since the transcript shows it only once
// every result is written. A response the provider did not complete is never a step there,
// so it is let go too.
func (l *SubagentLiveStep) Committed(event json.RawMessage) {
	if l == nil {
		return
	}
	var record struct {
		SessionTurn *int64 `json:"session_turn"`
		SessionStep *int64 `json:"session_step"`
		Response    struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"response"`
	}
	if json.Unmarshal(event, &record) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if record.Response.ID != "" {
		l.responseID = record.Response.ID
	}
	l.previousResponseID = l.responseID
	// Let go: a step no call of which waits (the transcript holds it now), a response the
	// provider did not complete, and the step kept when a second record arrives with nothing
	// streamed between (a response with no item; the step is an older one's, written by now).
	if l.committed || (record.Response.Status != "" && record.Response.Status != "completed") || !l.open {
		l.reset()
		l.committed = true
		return
	}
	l.committed = true
	if record.SessionTurn != nil && record.SessionStep != nil {
		l.stepID = strconv.FormatInt(*record.SessionTurn, 10) + "." + strconv.FormatInt(*record.SessionStep, 10)
	}
}

// ToolResult takes the function_call_output item of a call that settled. A result for a
// call the step does not hold is ignored. The step stays once its last result arrived: the
// results reach the transcript only after the round, so it is the transcript's own step,
// once written, that takes its place (MergeSubagentLiveStep), or the next response.
func (l *SubagentLiveStep) ToolResult(item json.RawMessage) {
	if l == nil {
		return
	}
	messages, err := NormalizeTranscript([]TranscriptRecord{{Prefix: "o", Raw: item}})
	if err != nil || len(messages) != 1 || len(messages[0].Parts) != 1 || messages[0].Parts[0].Type != "tool_result" {
		return
	}
	read := messages[0].Parts[0]
	full := len(read.Output)
	l.mu.Lock()
	defer l.mu.Unlock()
	read.Output = cutUTF8(read.Output, l.limits.MaxResultBytes)
	read.Truncated = nil
	l.results = append(l.results, liveResult{part: read, full: full})
	l.build()
}

// Snapshot is a copy of the step the finished parts make, with status running, and the id
// of its response; nil when there is no such step. Once the response's record is written,
// the step has the transcript's id of it and the response id is "" (the step id tells it
// from the transcript's steps then). Before, the response id is "" too when the stream has
// not named it or named it as it named the response before (an id that cannot tell two
// responses apart), and the step's id is the response id, or "live".
func (l *SubagentLiveStep) Snapshot() (*SubagentStep, string) {
	if l == nil {
		return nil, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.step == nil {
		return nil, ""
	}
	step := *l.step
	step.Parts = slices.Clone(l.step.Parts)
	responseID := ""
	if !l.committed && l.responseID != l.previousResponseID {
		responseID = l.responseID
	}
	switch {
	case l.stepID != "":
		step.ID = l.stepID
	case responseID != "":
		step.ID = responseID
	default:
		step.ID = "live"
	}
	return &step, responseID
}

// reset forgets the response followed so far (not the id of the one committed before it).
// The caller holds the lock.
func (l *SubagentLiveStep) reset() {
	l.responseID, l.stepID, l.committed = "", "", false
	l.items, l.results = nil, nil
	l.step, l.open = nil, false
}

// build makes the step of the items and results, as SubagentBuilder makes it of the record
// the items become and the result lines that follow it. The caller holds the lock.
func (l *SubagentLiveStep) build() {
	l.step, l.open = nil, false
	if len(l.items) == 0 {
		return
	}
	output := make([]json.RawMessage, len(l.items))
	for index, item := range l.items {
		output[index] = item.raw
	}
	type response struct {
		Status string            `json:"status"`
		Output []json.RawMessage `json:"output"`
	}
	record, err := json.Marshal(struct {
		Type     string   `json:"type"`
		Response response `json:"response"`
	}{Type: "response.completed", Response: response{Status: "completed", Output: output}})
	if err != nil {
		return
	}
	messages, err := NormalizeTranscript([]TranscriptRecord{{Prefix: "o", Raw: record}})
	if err != nil || len(messages) == 0 {
		return
	}
	builder := SubagentBuilder{limits: l.limits}
	parts, size := builder.keep(messages[0].Parts)
	if len(parts) == 0 {
		return
	}
	pending := &pendingStep{step: SubagentStep{Status: SubagentStepRunning, Parts: parts}, bytes: size, open: map[string]bool{}}
	for _, part := range parts {
		if part.Type == "tool_call" {
			pending.open[part.CallID] = true
		}
	}
	// The results join as addResult joins them: a call kept and not yet paired, within the
	// step's remaining budget, which, once spent, leaves the remaining calls without one.
	for _, result := range l.results {
		if !pending.open[result.part.CallID] {
			continue
		}
		remaining := l.limits.MaxTotalBytes - pending.bytes
		if remaining <= 0 {
			clear(pending.open)
			break
		}
		pending.appendResult(result.part, result.full, min(l.limits.MaxResultBytes, remaining))
		delete(pending.open, result.part.CallID)
	}
	l.step, l.open = &pending.step, len(pending.open) > 0
}

// MergeSubagentLiveStep is base, the steps read from a running child's transcript, with the
// step live the child is writing added as its newest (responseID is that step's response,
// as SubagentLiveStep.Snapshot gives it). The step is left out when it has no part or is
// already base's newest step: the response base last closed is the same one, or base's
// newest step has its id. Base is never changed: it may be a cached snapshot, so the result
// is a copy whenever it differs. A step over limits.MaxSteps pushes base's oldest whole
// steps out (EarlierOmitted), as the builder does. A nil base with a step gives a snapshot
// of that step alone.
func MergeSubagentLiveStep(base *SubagentSnapshot, live *SubagentStep, responseID string, limits SubagentLimits) *SubagentSnapshot {
	if live == nil || len(live.Parts) == 0 {
		return base
	}
	if base != nil {
		if responseID != "" && base.LastClosedResponseID == responseID {
			return base
		}
		if count := len(base.Steps); count > 0 && base.Steps[count-1].ID == live.ID {
			return base
		}
	}
	merged := SubagentSnapshot{}
	if base != nil {
		merged = *base
	}
	steps := make([]SubagentStep, 0, len(merged.Steps)+1)
	steps = append(steps, merged.Steps...)
	steps = append(steps, *live)
	maxSteps := NewSubagentBuilder("", limits).limits.MaxSteps
	if over := len(steps) - maxSteps; over > 0 {
		steps = steps[over:]
		merged.EarlierOmitted = true
	}
	merged.Steps = steps
	return &merged
}
