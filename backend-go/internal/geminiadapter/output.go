package geminiadapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// OutputError is an interaction the adapter cannot turn into a Responses result without
// losing or inventing part of it: a malformed or unsupported step, an ambiguous echo of the
// request input, a repeated call id, or a status that is not a final one. Messages name the
// step position, types and ids, never text, arguments or signatures.
type OutputError struct {
	Message string
}

func (e *OutputError) Error() string { return e.Message }

func badOutput(format string, args ...any) *OutputError {
	return &OutputError{Message: fmt.Sprintf(format, args...)}
}

// OutputItem is one Responses output item: a message (Role, Content), a reasoning item
// (Summary, EncryptedContent) or a function_call (CallID, Name, Arguments). ID is the
// Responses item id; CallID is the Gemini call id, which a function_call_output answers.
type OutputItem struct {
	Type             string
	ID               string
	Status           string
	Role             string
	Content          []OutputText
	Summary          []SummaryText
	EncryptedContent string
	CallID           string
	Name             string
	Arguments        string
}

// OutputText is an output_text part of a message item.
type OutputText struct {
	Text string
}

// SummaryText is a summary_text part of a reasoning item.
type SummaryText struct {
	Text string
}

// Responses item types and statuses.
const (
	itemMessage      = "message"
	itemReasoning    = "reasoning"
	itemFunctionCall = "function_call"

	statusCompleted  = "completed"
	statusIncomplete = "incomplete"
	statusFailed     = "failed"
)

// MarshalJSON writes the fields the item's type has: a message always has content and a
// reasoning item always has summary, even when empty; a reasoning item without a
// signature has no encrypted_content.
func (item OutputItem) MarshalJSON() ([]byte, error) {
	fields := map[string]any{"type": item.Type, "id": item.ID}
	switch item.Type {
	case itemMessage:
		content := make([]map[string]any, 0, len(item.Content))
		for _, part := range item.Content {
			content = append(content, map[string]any{"type": "output_text", "text": part.Text, "annotations": []any{}})
		}
		fields["status"], fields["role"], fields["content"] = item.Status, item.Role, content
	case itemReasoning:
		summary := make([]map[string]any, 0, len(item.Summary))
		for _, part := range item.Summary {
			summary = append(summary, map[string]any{"type": "summary_text", "text": part.Text})
		}
		fields["summary"] = summary
		if item.EncryptedContent != "" {
			fields["encrypted_content"] = item.EncryptedContent
		}
	case itemFunctionCall:
		fields["status"], fields["call_id"], fields["name"], fields["arguments"] = item.Status, item.CallID, item.Name, item.Arguments
	}
	encoded := make(map[string][]byte, len(fields))
	for name, value := range fields {
		raw, err := marshalJSON(value)
		if err != nil {
			return nil, err
		}
		encoded[name] = raw
	}
	return encodeObject(encoded), nil
}

// itemID is the Responses id of the output item at index of response responseID. It
// depends only on the two, so a stream and its final snapshot name an item alike, and it
// is never the Gemini call id.
func itemID(itemType, responseID string, index int) string {
	prefix := map[string]string{itemMessage: "msg", itemReasoning: "rs", itemFunctionCall: "fc"}[itemType]
	return prefix + "_" + strings.TrimPrefix(responseID, "resp_") + "_" + strconv.Itoa(index)
}

// outputItem converts one validated model step (see decodeOutputStep) into the output
// item at index. Items start completed; finishItems marks them for an incomplete reply.
func outputItem(responseID string, index int, step Step) OutputItem {
	switch step.Type {
	case stepThought:
		item := OutputItem{Type: itemReasoning, ID: itemID(itemReasoning, responseID, index)}
		for _, content := range textSummary(step.Summary) {
			item.Summary = append(item.Summary, SummaryText{Text: content.Text})
		}
		item.EncryptedContent = EncodeThoughts([]Thought{{Signature: step.Signature, Summary: step.Summary}})
		return item
	case stepFunctionCall:
		return OutputItem{
			Type: itemFunctionCall, ID: itemID(itemFunctionCall, responseID, index), Status: statusCompleted,
			CallID: step.ID, Name: step.Name, Arguments: string(step.Arguments),
		}
	}
	item := OutputItem{Type: itemMessage, ID: itemID(itemMessage, responseID, index), Status: statusCompleted, Role: "assistant"}
	for _, content := range step.Content {
		if content.Text != "" {
			item.Content = append(item.Content, OutputText{Text: content.Text})
		}
	}
	return item
}

// decodeOutputStep reads one step the model produced: model_output with text content, a
// thought (signature and text summary) or a function_call with an id, a name and an
// object of arguments. Input-only steps and every other type (hosted tools, media) are
// refused rather than dropped. Fields the adapter does not read, such as text annotations,
// are ignored. position names the step in errors.
func decodeOutputStep(position string, raw json.RawMessage) (Step, error) {
	fields, err := decodeObject(bytes.TrimSpace(raw))
	if err != nil {
		return Step{}, badOutput("%s is not a valid step object", position)
	}
	stepType, err := stringField(fields, "type")
	if err != nil || stepType == "" {
		return Step{}, badOutput("%s has no step type", position)
	}
	step := Step{Type: stepType}
	switch stepType {
	case stepModelOutput:
		if step.Content, err = textContent(position+".content", fields["content"]); err != nil {
			return Step{}, err
		}
	case stepThought:
		if step.Signature, err = stringField(fields, "signature"); err != nil {
			return Step{}, badOutput("%s.signature is not a string", position)
		}
		if step.Summary, err = textContent(position+".summary", fields["summary"]); err != nil {
			return Step{}, err
		}
	case stepFunctionCall:
		if step.ID, err = stringField(fields, "id"); err != nil || step.ID == "" {
			return Step{}, badOutput("%s: function_call needs a string id", position)
		}
		if step.Name, err = stringField(fields, "name"); err != nil || step.Name == "" {
			return Step{}, badOutput("%s: function_call %s needs a string name", position, quoted(step.ID))
		}
		arguments := bytes.TrimSpace(fields["arguments"])
		if len(arguments) == 0 || arguments[0] != '{' {
			return Step{}, badOutput("%s: function_call %s needs an arguments object", position, quoted(step.ID))
		}
		// A repeated argument name would leave the value to whichever parser reads it.
		if _, err := decodeObject(arguments); err != nil {
			return Step{}, badOutput("%s: function_call %s arguments are not a valid JSON object without duplicate fields", position, quoted(step.ID))
		}
		if step.Arguments, err = compactJSON(arguments); err != nil {
			return Step{}, badOutput("%s: function_call %s arguments are not valid JSON", position, quoted(step.ID))
		}
	case stepUserInput, stepFunctionResult:
		return Step{}, badOutput("%s is a %s step, which is input, not model output", position, stepType)
	default:
		return Step{}, badOutput("%s: step type %s is not supported", position, quoted(stepType))
	}
	return step, nil
}

// stringField reads an optional string field; absent or null is "".
func stringField(fields map[string]json.RawMessage, name string) (string, error) {
	raw := fields[name]
	if isAbsent(raw) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	return value, nil
}

// textContent reads an optional Content list of text blocks; any other block is refused.
func textContent(param string, raw json.RawMessage) ([]Content, error) {
	if isAbsent(raw) {
		return nil, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, badOutput("%s is not a content list", param)
	}
	contents := make([]Content, 0, len(blocks))
	for index, block := range blocks {
		blockParam := fmt.Sprintf("%s[%d]", param, index)
		fields, err := decodeObject(bytes.TrimSpace(block))
		if err != nil {
			return nil, badOutput("%s is not a valid content object", blockParam)
		}
		contentType, err := stringField(fields, "type")
		if err != nil || contentType != "text" {
			return nil, badOutput("%s: content type %s is not supported", blockParam, quoted(contentType))
		}
		var text string
		if isAbsent(fields["text"]) || json.Unmarshal(fields["text"], &text) != nil {
			return nil, badOutput("%s: text content needs a string text", blockParam)
		}
		contents = append(contents, Content{Type: "text", Text: text})
	}
	return contents, nil
}

// echoedInput returns how many leading steps of an interaction repeat the request input
// sent: all of sent, or 0 when the reply starts with model output. A reply that repeats
// only part of the input is ambiguous (which steps are new cannot be told) and is an
// error. The count is never taken from the length of sent alone: a step counts only when
// it carries every field of the sent step with an equal value (see sameStep).
func echoedInput(sent []Step, steps []json.RawMessage) (int, error) {
	count := 0
	for count < len(sent) && count < len(steps) && sameStep(sent[count], steps[count]) {
		count++
	}
	if count > 0 && count < len(sent) {
		return 0, badOutput("interaction repeats %d of the %d input steps sent; the model output cannot be told apart", count, len(sent))
	}
	return count, nil
}

// sameStep reports whether raw is an echo of sent: every field sent is present with an
// equal value. Object key order and whitespace do not matter, numbers are compared by
// value without rounding, and fields the API adds (such as annotations) are allowed.
func sameStep(sent Step, raw json.RawMessage) bool {
	encoded, err := marshalJSON(sent)
	if err != nil {
		return false
	}
	want, ok := decodeValue(encoded)
	if !ok {
		return false
	}
	got, ok := decodeValue(raw)
	return ok && containsValue(want, got)
}

func decodeValue(raw []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil, false
	}
	return value, true
}

// containsValue reports whether got has want: equal scalars and numbers, arrays of the
// same length with each element contained, and objects with every key of want.
func containsValue(want, got any) bool {
	switch want := want.(type) {
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range want {
			other, present := object[key]
			if !present || !containsValue(value, other) {
				return false
			}
		}
		return true
	case []any:
		array, ok := got.([]any)
		if !ok || len(array) != len(want) {
			return false
		}
		for index := range want {
			if !containsValue(want[index], array[index]) {
				return false
			}
		}
		return true
	case json.Number:
		number, ok := got.(json.Number)
		return ok && sameNumber(string(want), string(number))
	default:
		return want == got
	}
}

// sameNumber compares two JSON number literals by exact decimal value: 1, 1.0 and 1e0 are
// equal, 0.1 and 0.10000000000000001 are not.
func sameNumber(a, b string) bool {
	if a == b {
		return true
	}
	canonical := canonicalNumber(a)
	return canonical != "" && canonical == canonicalNumber(b)
}

// canonicalNumber writes a JSON number as sign, significant digits and exponent, or ""
// when it cannot (not a number, or an exponent out of range).
func canonicalNumber(literal string) string {
	sign := ""
	if rest, negative := strings.CutPrefix(literal, "-"); negative {
		sign, literal = "-", rest
	}
	mantissa, exponentText, hasExponent := strings.Cut(strings.ToLower(literal), "e")
	exponent := int64(0)
	if hasExponent {
		var err error
		if exponent, err = strconv.ParseInt(exponentText, 10, 32); err != nil {
			return ""
		}
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := whole + fraction
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	exponent -= int64(len(fraction))
	digits = strings.TrimLeft(digits, "0")
	trimmed := strings.TrimRight(digits, "0")
	exponent += int64(len(digits) - len(trimmed))
	if trimmed == "" {
		return "0"
	}
	return sign + trimmed + "e" + strconv.FormatInt(exponent, 10)
}

// convertOutput turns the steps of an interaction into Responses output items, after the
// echoed request input: one item per model step, in order, at consecutive output indexes.
// A function_call whose id repeats an earlier output call or a call of the request input
// is refused, since a result could not be paired with it. calls is the number of
// function_call items.
func convertOutput(responseID string, sent []Step, steps []json.RawMessage) (items []OutputItem, calls int, err error) {
	start, err := echoedInput(sent, steps)
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]bool{}
	for _, step := range sent {
		if step.Type == stepFunctionCall {
			seen[step.ID] = true
		}
	}
	items = make([]OutputItem, 0, len(steps)-start)
	for position := start; position < len(steps); position++ {
		step, err := decodeOutputStep(fmt.Sprintf("steps[%d]", position), steps[position])
		if err != nil {
			return nil, 0, err
		}
		if step.Type == stepFunctionCall {
			if seen[step.ID] {
				return nil, 0, badOutput("steps[%d]: function_call id %s is not unique", position, quoted(step.ID))
			}
			seen[step.ID] = true
			calls++
		}
		items = append(items, outputItem(responseID, len(items), step))
	}
	return items, calls, nil
}
