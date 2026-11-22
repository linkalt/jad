package geminiadapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// itemSink receives one Responses stream event: its type (for example
// "response.output_item.added") and its fields without "type". An error stops the
// assembly; nothing is sent after it.
type itemSink func(kind string, fields map[string]any) error

// streamItems turns the step.start, step.delta and step.stop events of one interaction
// stream into Responses output item events, item by item, as the steps arrive.
//
// Steps are tracked by their upstream index. Indexes must start in increasing order (gaps
// are allowed), so every step's place is known when it starts and no output index already
// sent ever changes; a start at or below an earlier index is refused. Output items get
// consecutive output indexes in step order and the item ids of the final snapshot
// (itemID), and the leading steps that repeat the request input are matched and dropped
// exactly as in convertOutput (see echoedInput). A step that may be such an echo is held
// back, with the steps after it, until it stops and can be compared; a stream that starts
// with model output, the usual case, is sent on at once.
//
// A stopped step is only a finished item: it neither authorizes a call nor makes the
// interaction successful. The caller (the stream driver) owns the rest: it reads usage,
// metadata and the final status from the events itself, bounds the bytes read (everything
// held here comes from them), and after the interaction ends calls finish, then checkCalls
// and finishResponse on the items. After any error, of the stream or of the sink, every
// method returns that error and sends nothing.
type streamItems struct {
	responseID string
	sent       []Step
	emit       itemSink

	// open holds the started steps that have not stopped, by upstream index.
	open map[int]*streamStep
	// last is the highest index started; started is false before the first start.
	last    int
	started bool
	// pending are the started steps not yet known to be echo or output, in index order.
	pending []*streamStep
	// echoed counts the steps matched to the request input; echoDone is set once the rest
	// of the steps are output.
	echoed   int
	echoDone bool
	// output are the output steps by output index; callIDs the call ids in use (request
	// input and output).
	output  []*streamStep
	callIDs map[string]bool

	err      error
	finished bool
}

// streamStep is one step of the stream, as far as it has arrived.
type streamStep struct {
	index  int
	kind   string
	fields map[string]json.RawMessage // the step object of step.start
	// stopped is set by step.stop; live once the step is output and its item was announced.
	stopped bool
	live    bool

	outputIndex int
	itemID      string

	// parts are the text parts of model_output (and of user_input once a text delta came).
	parts     []*strings.Builder
	textParts bool
	// summary and signature are the thought's summary texts and signature.
	summary   []string
	signature string
	// callID, name, arguments (from the start) and fragments (from arguments_delta) are the
	// function_call's; fragmented is set by the first non-empty fragment.
	callID     string
	name       string
	arguments  json.RawMessage
	fragments  strings.Builder
	fragmented bool
	// result is set once a function_result delta came.
	result bool

	item OutputItem
}

func newStreamItems(request *Request, responseID string, emit itemSink) *streamItems {
	items := &streamItems{responseID: responseID, sent: request.Steps, emit: emit,
		open: map[int]*streamStep{}, callIDs: map[string]bool{}}
	for _, step := range request.Steps {
		if step.Type == stepFunctionCall {
			items.callIDs[step.ID] = true
		}
	}
	return items
}

// fail keeps the first error; every later call returns it.
func (s *streamItems) fail(err error) error {
	if err != nil && s.err == nil {
		s.err = err
	}
	return err
}

func (s *streamItems) check() error {
	if s.err != nil {
		return s.err
	}
	if s.finished {
		return s.fail(badOutput("step event after the end of the interaction"))
	}
	return nil
}

// send passes one event to the sink. Every method stops at the first error, so nothing
// is sent after one.
func (s *streamItems) send(kind string, fields map[string]any) error {
	return s.fail(s.emit(kind, fields))
}

// stepIndex reads the index of a step event: a non-negative 32-bit integer, as the API
// defines it.
func stepIndex(event string, fields map[string]json.RawMessage) (int, error) {
	var index int32
	if isAbsent(fields["index"]) || json.Unmarshal(fields["index"], &index) != nil || index < 0 {
		return 0, badOutput("%s has no valid step index", event)
	}
	return int(index), nil
}

// start handles a step.start event (its decoded fields).
func (s *streamItems) start(fields map[string]json.RawMessage) error {
	if err := s.check(); err != nil {
		return err
	}
	index, err := stepIndex("step.start", fields)
	if err != nil {
		return s.fail(err)
	}
	if s.started && index <= s.last {
		if s.open[index] != nil {
			return s.fail(badOutput("step index %d started twice", index))
		}
		return s.fail(badOutput("step index %d started after step index %d", index, s.last))
	}
	step, err := newStreamStep(index, fields["step"])
	if err != nil {
		return s.fail(err)
	}
	s.started, s.last = true, index
	s.open[index] = step
	s.pending = append(s.pending, step)
	return s.fail(s.advance())
}

// newStreamStep reads the step of a step.start: its type and what it already carries.
// Model steps are checked as output steps are (text content only, a function_call id and
// name); input steps are kept as sent, to be compared with the request input.
func newStreamStep(index int, raw json.RawMessage) (*streamStep, error) {
	position := fmt.Sprintf("step index %d", index)
	fields, err := decodeObject(bytes.TrimSpace(raw))
	if err != nil {
		return nil, badOutput("%s: step.start has no valid step object", position)
	}
	kind, err := stringField(fields, "type")
	if err != nil || kind == "" {
		return nil, badOutput("%s has no step type", position)
	}
	step := &streamStep{index: index, kind: kind, fields: fields}
	switch kind {
	case stepModelOutput:
		contents, err := textContent(position+".content", fields["content"])
		if err != nil {
			return nil, err
		}
		step.textParts = true
		step.parts = textBuilders(contents)
	case stepThought:
		if step.signature, err = stringField(fields, "signature"); err != nil {
			return nil, badOutput("%s.signature is not a string", position)
		}
		summary, err := textContent(position+".summary", fields["summary"])
		if err != nil {
			return nil, err
		}
		for _, content := range textSummary(summary) {
			step.summary = append(step.summary, content.Text)
		}
	case stepFunctionCall:
		if step.callID, err = stringField(fields, "id"); err != nil || step.callID == "" {
			return nil, badOutput("%s: function_call needs a string id", position)
		}
		if step.name, err = stringField(fields, "name"); err != nil || step.name == "" {
			return nil, badOutput("%s: function_call %s needs a string name", position, quoted(step.callID))
		}
		if !isAbsent(fields["arguments"]) {
			step.arguments = bytes.TrimSpace(fields["arguments"])
		}
	case stepUserInput, stepFunctionResult:
	default:
		return nil, badOutput("%s: step type %s is not supported", position, quoted(kind))
	}
	return step, nil
}

// textBuilders holds the non-empty texts of contents, one part each.
func textBuilders(contents []Content) []*strings.Builder {
	var parts []*strings.Builder
	for _, content := range contents {
		if content.Text != "" {
			part := &strings.Builder{}
			part.WriteString(content.Text)
			parts = append(parts, part)
		}
	}
	return parts
}

// delta handles a step.delta event.
func (s *streamItems) delta(fields map[string]json.RawMessage) error {
	if err := s.check(); err != nil {
		return err
	}
	index, err := stepIndex("step.delta", fields)
	if err != nil {
		return s.fail(err)
	}
	step := s.open[index]
	if step == nil {
		return s.fail(badOutput("step.delta for step index %d, which is not an open step", index))
	}
	delta, err := decodeObject(bytes.TrimSpace(fields["delta"]))
	if err != nil {
		return s.fail(badOutput("step index %d: step.delta has no valid delta object", index))
	}
	kind, err := stringField(delta, "type")
	if err != nil || kind == "" {
		return s.fail(badOutput("step index %d: step.delta has no delta type", index))
	}
	if !deltaFits(kind, step.kind) {
		return s.fail(badOutput("step index %d: a %s delta does not belong to a %s step", index, quoted(kind), step.kind))
	}
	return s.fail(s.applyDelta(step, kind, delta))
}

// deltaFits reports whether a delta type applies to a step type. Text annotations are
// accepted on model output and dropped, as convertOutput drops them.
func deltaFits(delta, step string) bool {
	switch delta {
	case "text":
		return step == stepModelOutput || step == stepUserInput
	case "text_annotation_delta":
		return step == stepModelOutput
	case "thought_summary", "thought_signature":
		return step == stepThought
	case "arguments_delta":
		return step == stepFunctionCall
	case "function_result":
		return step == stepFunctionResult
	}
	return false
}

func (s *streamItems) applyDelta(step *streamStep, kind string, delta map[string]json.RawMessage) error {
	position := fmt.Sprintf("step index %d", step.index)
	switch kind {
	case "text":
		var text string
		if isAbsent(delta["text"]) || json.Unmarshal(delta["text"], &text) != nil {
			return badOutput("%s: text delta needs a string text", position)
		}
		return s.addText(step, text)
	case "thought_summary":
		if isAbsent(delta["content"]) {
			return nil
		}
		contents, err := textContent(position+".summary", append(append([]byte{'['}, delta["content"]...), ']'))
		if err != nil {
			return err
		}
		for _, content := range textSummary(contents) {
			if err := s.addSummary(step, content.Text); err != nil {
				return err
			}
		}
	case "thought_signature":
		signature, err := stringField(delta, "signature")
		if err != nil {
			return badOutput("%s: thought_signature delta needs a string signature", position)
		}
		if signature != "" && step.signature != "" && signature != step.signature {
			return badOutput("%s: thought has two different signatures", position)
		}
		if signature != "" {
			step.signature = signature
		}
	case "arguments_delta":
		fragment, err := stringField(delta, "arguments")
		if err != nil {
			return badOutput("%s: arguments_delta needs string arguments", position)
		}
		if fragment == "" {
			return nil
		}
		step.fragmented = true
		step.fragments.WriteString(fragment)
		if step.live {
			return s.send("response.function_call_arguments.delta", map[string]any{
				"item_id": step.itemID, "output_index": step.outputIndex, "delta": fragment,
			})
		}
	case "function_result":
		if step.result || !isAbsent(step.fields["result"]) || isAbsent(delta["result"]) {
			return badOutput("%s: function_result needs exactly one result", position)
		}
		step.result = true
		step.fields = maps.Clone(step.fields)
		for _, name := range []string{"result", "name", "is_error"} {
			if !isAbsent(delta[name]) {
				step.fields[name] = delta[name]
			}
		}
	}
	return nil
}

// addText appends text to the last text part, starting one if there is none.
func (s *streamItems) addText(step *streamStep, text string) error {
	if text == "" {
		return nil
	}
	if !step.textParts {
		// A user_input step (a possible echo) takes text only when it holds text alone.
		contents, err := textContent(fmt.Sprintf("step index %d.content", step.index), step.fields["content"])
		if err != nil {
			return err
		}
		step.textParts, step.parts = true, textBuilders(contents)
	}
	if len(step.parts) == 0 {
		step.parts = append(step.parts, &strings.Builder{})
		if err := s.sendPartAdded(step, 0); err != nil {
			return err
		}
	}
	last := len(step.parts) - 1
	step.parts[last].WriteString(text)
	if !step.live {
		return nil
	}
	return s.send("response.output_text.delta", map[string]any{
		"item_id": step.itemID, "output_index": step.outputIndex, "content_index": last, "delta": text,
	})
}

// addSummary adds one summary text: each thought_summary delta is a new summary item.
func (s *streamItems) addSummary(step *streamStep, text string) error {
	step.summary = append(step.summary, text)
	return s.sendSummary(step, len(step.summary)-1)
}

func (s *streamItems) sendPartAdded(step *streamStep, index int) error {
	if !step.live {
		return nil
	}
	return s.send("response.content_part.added", map[string]any{
		"item_id": step.itemID, "output_index": step.outputIndex, "content_index": index,
		"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
	})
}

// sendSummary sends a whole summary part of a live reasoning item.
func (s *streamItems) sendSummary(step *streamStep, index int) error {
	if !step.live {
		return nil
	}
	text := step.summary[index]
	ids := func(more map[string]any) map[string]any {
		more["item_id"], more["output_index"], more["summary_index"] = step.itemID, step.outputIndex, index
		return more
	}
	if err := s.send("response.reasoning_summary_part.added", ids(map[string]any{
		"part": map[string]any{"type": "summary_text", "text": ""}})); err != nil {
		return err
	}
	if err := s.send("response.reasoning_summary_text.delta", ids(map[string]any{"delta": text})); err != nil {
		return err
	}
	if err := s.send("response.reasoning_summary_text.done", ids(map[string]any{"text": text})); err != nil {
		return err
	}
	return s.send("response.reasoning_summary_part.done", ids(map[string]any{
		"part": map[string]any{"type": "summary_text", "text": text}}))
}

// stop handles a step.stop event. Its usage fields are the driver's.
func (s *streamItems) stop(fields map[string]json.RawMessage) error {
	if err := s.check(); err != nil {
		return err
	}
	index, err := stepIndex("step.stop", fields)
	if err != nil {
		return s.fail(err)
	}
	step := s.open[index]
	if step == nil {
		return s.fail(badOutput("step.stop for step index %d, which is not an open step", index))
	}
	delete(s.open, index)
	step.stopped = true
	if step.live {
		return s.fail(s.finishStep(step))
	}
	return s.fail(s.advance())
}

// advance decides the pending steps in order, as far as they can be: a step is an echo
// of the next request input step only when it is equal to it once stopped (sameStep); the
// first step that is not ends the echo, and it and every later step is output. A step of
// the type of the next input step is held until it stops.
func (s *streamItems) advance() error {
	for len(s.pending) > 0 {
		step := s.pending[0]
		if !s.echoDone {
			if s.echoed == len(s.sent) {
				if err := s.endEcho(); err != nil {
					return err
				}
				continue
			}
			want := s.sent[s.echoed]
			if step.kind == want.Type {
				if !step.stopped {
					return nil
				}
				raw, err := step.final()
				if err != nil {
					return err
				}
				if sameStep(want, raw) {
					s.echoed++
					s.pending[0] = nil
					s.pending = s.pending[1:]
					continue
				}
			}
			if s.echoed > 0 {
				return badOutput("interaction repeats %d of the %d input steps sent; the model output cannot be told apart", s.echoed, len(s.sent))
			}
			s.echoDone = true
		}
		s.pending[0] = nil
		s.pending = s.pending[1:]
		if err := s.publish(step); err != nil {
			return err
		}
	}
	return nil
}

// endEcho ends a complete echo of the input, which is one only when the input has a step
// the model cannot produce (see echoedInput).
func (s *streamItems) endEcho() error {
	if s.echoed > 0 && !slices.ContainsFunc(s.sent, isInputOnly) {
		return badOutput("interaction starts with the %d model steps sent as input; an echo cannot be told from new output", s.echoed)
	}
	s.echoDone = true
	return nil
}

// publish makes a step output: it takes the next output index, announces the item and
// sends what the step already holds, and finishes it when it has stopped.
func (s *streamItems) publish(step *streamStep) error {
	itemType := ""
	switch step.kind {
	case stepModelOutput:
		itemType = itemMessage
	case stepThought:
		itemType = itemReasoning
	case stepFunctionCall:
		itemType = itemFunctionCall
		if s.callIDs[step.callID] {
			return badOutput("step index %d: function_call id %s is not unique", step.index, quoted(step.callID))
		}
		s.callIDs[step.callID] = true
	default:
		return badOutput("step index %d is a %s step, which is input, not model output", step.index, step.kind)
	}
	step.live, step.outputIndex = true, len(s.output)
	step.itemID = itemID(itemType, s.responseID, step.outputIndex)
	s.output = append(s.output, step)

	var item map[string]any
	switch itemType {
	case itemMessage:
		item = map[string]any{"type": itemMessage, "id": step.itemID, "status": "in_progress", "role": "assistant", "content": []any{}}
	case itemReasoning:
		item = map[string]any{"type": itemReasoning, "id": step.itemID, "summary": []any{}}
	default:
		item = map[string]any{"type": itemFunctionCall, "id": step.itemID, "call_id": step.callID, "name": step.name,
			"arguments": "", "status": "in_progress"}
	}
	if err := s.send("response.output_item.added", map[string]any{"output_index": step.outputIndex, "item": item}); err != nil {
		return err
	}
	for index, part := range step.parts {
		if err := s.sendPartAdded(step, index); err != nil {
			return err
		}
		if err := s.send("response.output_text.delta", map[string]any{
			"item_id": step.itemID, "output_index": step.outputIndex, "content_index": index, "delta": part.String(),
		}); err != nil {
			return err
		}
	}
	for index := range step.summary {
		if err := s.sendSummary(step, index); err != nil {
			return err
		}
	}
	if step.fragments.Len() > 0 {
		if err := s.send("response.function_call_arguments.delta", map[string]any{
			"item_id": step.itemID, "output_index": step.outputIndex, "delta": step.fragments.String(),
		}); err != nil {
			return err
		}
	}
	if step.stopped {
		return s.finishStep(step)
	}
	return nil
}

// final is the complete step as an interaction would list it: the start's step object
// with the parts, summary, signature, arguments and result the deltas brought.
//
// Arguments come from the fragments when there are any, and from the start otherwise. A
// start that already has arguments other than {} must then say the same, or which one the
// model meant is unknown.
func (step *streamStep) final() (json.RawMessage, error) {
	fields := maps.Clone(step.fields)
	set := func(name string, value any, present bool) error {
		if !present {
			delete(fields, name)
			return nil
		}
		encoded, err := marshalJSON(value)
		fields[name] = encoded
		return err
	}
	var err error
	switch step.kind {
	case stepModelOutput, stepUserInput:
		if step.textParts {
			err = set("content", partContents(step.parts), len(step.parts) > 0)
		}
	case stepThought:
		if err = set("signature", step.signature, step.signature != ""); err == nil {
			summary := make([]Content, 0, len(step.summary))
			for _, text := range step.summary {
				summary = append(summary, Content{Type: "text", Text: text})
			}
			err = set("summary", summary, len(summary) > 0)
		}
	case stepFunctionCall:
		if step.fragmented {
			fragments := json.RawMessage(step.fragments.String())
			if !json.Valid(fragments) {
				// The step object made with them would not be JSON either.
				return nil, badOutput("step index %d: function_call %s arguments are not a valid JSON object without duplicate fields",
					step.index, quoted(step.callID))
			}
			if err := sameArguments(step.index, step.arguments, fragments); err != nil {
				return nil, err
			}
			fields["arguments"] = fragments
		}
	}
	if err != nil {
		return nil, err
	}
	encoded := make(map[string][]byte, len(fields))
	for name, value := range fields {
		encoded[name] = value
	}
	return encodeObject(encoded), nil
}

// sameArguments refuses fragments that say something other than the start's arguments,
// unless the start has none or only {}.
func sameArguments(index int, start, fragments json.RawMessage) error {
	if len(start) == 0 {
		return nil
	}
	conflict := badOutput("step index %d: function_call arguments of the start and of the deltas differ", index)
	startValue, ok := decodeValue(start)
	if !ok || !uniqueFields(start) {
		return conflict
	}
	if object, isObject := startValue.(map[string]any); isObject && len(object) == 0 {
		return nil
	}
	fragmentValue, ok := decodeValue(fragments)
	if !ok || !uniqueFields(fragments) || !equalValue(startValue, fragmentValue) {
		return conflict
	}
	return nil
}

func partContents(parts []*strings.Builder) []Content {
	contents := make([]Content, 0, len(parts))
	for _, part := range parts {
		contents = append(contents, Content{Type: "text", Text: part.String()})
	}
	return contents
}

// finishStep completes a stopped output step: it checks the whole step as convertOutput
// does, closes its parts and sends output_item.done with the item of the final snapshot.
func (s *streamItems) finishStep(step *streamStep) error {
	raw, err := step.final()
	if err != nil {
		return err
	}
	parsed, err := decodeOutputStep(fmt.Sprintf("step index %d", step.index), raw)
	if err != nil {
		return err
	}
	item := outputItem(s.responseID, step.outputIndex, parsed)
	ids := func(more map[string]any) map[string]any {
		more["item_id"], more["output_index"] = step.itemID, step.outputIndex
		return more
	}
	for index, part := range item.Content {
		if err := s.send("response.output_text.done", ids(map[string]any{"content_index": index, "text": part.Text})); err != nil {
			return err
		}
		if err := s.send("response.content_part.done", ids(map[string]any{"content_index": index,
			"part": map[string]any{"type": "output_text", "text": part.Text, "annotations": []any{}}})); err != nil {
			return err
		}
	}
	if item.Type == itemFunctionCall {
		// Without fragments the start's arguments are the only ones; {} has nothing to add.
		if !step.fragmented && item.Arguments != "{}" {
			if err := s.send("response.function_call_arguments.delta", ids(map[string]any{"delta": item.Arguments})); err != nil {
				return err
			}
		}
		if err := s.send("response.function_call_arguments.done", ids(map[string]any{"arguments": item.Arguments})); err != nil {
			return err
		}
	}
	step.item = item
	step.parts, step.summary, step.fields, step.arguments = nil, nil, nil, nil
	step.fragments.Reset()
	return s.send("response.output_item.done", map[string]any{"output_index": step.outputIndex, "item": item})
}

// finish ends the assembly once the interaction ended: every step must have stopped, and
// an echo of the input must be a whole one (see echoedInput). It returns the output items
// in order, with calls the number of function calls. Items are completed; the caller
// applies the interaction status (finishResponse) and the request's functions (checkCalls).
func (s *streamItems) finish() (items []OutputItem, calls int, err error) {
	if err := s.check(); err != nil {
		return nil, 0, err
	}
	s.finished = true
	if len(s.open) > 0 {
		return nil, 0, s.fail(badOutput("step index %d did not stop", slices.Min(slices.Collect(maps.Keys(s.open)))))
	}
	if !s.echoDone && s.echoed > 0 {
		if s.echoed < len(s.sent) {
			return nil, 0, s.fail(badOutput("interaction repeats %d of the %d input steps sent; the model output cannot be told apart", s.echoed, len(s.sent)))
		}
		if err := s.endEcho(); err != nil {
			return nil, 0, s.fail(err)
		}
	}
	items = make([]OutputItem, 0, len(s.output))
	for _, step := range s.output {
		items = append(items, step.item)
		if step.item.Type == itemFunctionCall {
			calls++
		}
	}
	return items, calls, nil
}
