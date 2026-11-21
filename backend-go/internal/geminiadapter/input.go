package geminiadapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Input is a Responses request input translated to what a stateless Interactions request
// carries: system_instruction and the input Step list.
type Input struct {
	// SystemInstruction joins the request's instructions and every system or developer
	// message, in the order met, with a blank line between them. The API has one
	// instruction for the whole interaction, so such a message loses its position.
	SystemInstruction string
	// Steps is the conversation in input order. It has at least one step.
	Steps []Step
}

// inputItem is a Responses input item. Fields outside it (id, status, ...) are ignored:
// they are bookkeeping, and a Responses item id is not a Gemini call id.
type inputItem struct {
	Type             string          `json:"type"`
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	Arguments        json.RawMessage `json:"arguments"`
	Output           json.RawMessage `json:"output"`
	EncryptedContent json.RawMessage `json:"encrypted_content"`
}

type inputBuilder struct {
	system []string
	steps  []Step
	// calls maps every function_call id seen to its name; open maps the calls still
	// without a result to the index of their item.
	calls map[string]string
	open  map[string]int
}

// ConvertInput translates a Responses input: a string, or an item list of messages,
// function_call, function_call_output and reasoning items. instructions is the request's
// instructions (may be empty). Nothing is fetched or dropped silently: content the API
// cannot take is an *InputError.
//
// Order is kept exactly, so a call and its result stay where the runner put them.
// Each message is one step; adjacent messages are not merged. A function_call keeps its
// call_id as the Gemini call id; a function_call_output whose call is not earlier in the
// input is sent as plain user text (as after a compaction); a second result for a call
// already answered, or a call without any result, is an error. A reasoning item yields
// thought steps only from valid Gemini-tagged encrypted_content (see EncodeThoughts), and
// only the signed ones.
func ConvertInput(instructions string, raw json.RawMessage) (*Input, error) {
	b := &inputBuilder{calls: map[string]string{}, open: map[string]int{}}
	if instructions != "" {
		b.system = append(b.system, instructions)
	}
	trimmed := bytes.TrimSpace(raw)
	switch {
	case len(trimmed) == 0 || string(trimmed) == "null":
		return nil, badInput("input", "input is required")
	case trimmed[0] == '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, badInput("input", "input is not a valid string")
		}
		b.addMessageStep(stepUserInput, textContents(text))
	case trimmed[0] == '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, badInput("input", "input is not a valid array")
		}
		for index, rawItem := range items {
			var item inputItem
			if err := json.Unmarshal(rawItem, &item); err != nil {
				return nil, badInput(fmt.Sprintf("input[%d]", index), "item is not a valid object")
			}
			if err := b.add(index, &item); err != nil {
				return nil, err
			}
		}
	default:
		return nil, badInput("input", "input must be a string or an array of items")
	}
	if len(b.open) > 0 {
		// Name the earliest unanswered call, so the error does not depend on map order.
		first, firstIndex := "", -1
		for id, index := range b.open {
			if firstIndex < 0 || index < firstIndex {
				first, firstIndex = id, index
			}
		}
		return nil, badInput(fmt.Sprintf("input[%d]", firstIndex), "function_call %s has no function_call_output", quoted(first))
	}
	if len(b.steps) == 0 {
		return nil, badInput("input", "input has no content to send")
	}
	return &Input{SystemInstruction: strings.Join(b.system, "\n\n"), Steps: b.steps}, nil
}

func (b *inputBuilder) add(index int, item *inputItem) error {
	param := fmt.Sprintf("input[%d]", index)
	switch item.Type {
	case "", "message":
		return b.addMessage(param, item)
	case "function_call":
		return b.addFunctionCall(index, item)
	case "function_call_output":
		return b.addFunctionResult(param, item)
	case "reasoning":
		b.steps = append(b.steps, replayThoughtSteps(encryptedContent(item.EncryptedContent))...)
		return nil
	}
	return unsupportedInput(param, "item type %s is not supported", quoted(item.Type))
}

func (b *inputBuilder) addMessage(param string, item *inputItem) error {
	contentParam := param + ".content"
	switch item.Role {
	case "user":
		contents, err := convertContent(contentParam, item.Content, true)
		if err != nil {
			return err
		}
		b.addMessageStep(stepUserInput, contents)
	case "assistant":
		contents, err := convertContent(contentParam, item.Content, false)
		if err != nil {
			return err
		}
		b.addMessageStep(stepModelOutput, contents)
	case "system", "developer":
		contents, err := convertContent(contentParam, item.Content, false)
		if err != nil {
			return err
		}
		texts := make([]string, 0, len(contents))
		for _, content := range contents {
			texts = append(texts, content.Text)
		}
		if text := strings.Join(texts, "\n\n"); text != "" {
			b.system = append(b.system, text)
		}
	default:
		return badInput(param+".role", "role %s is not supported", quoted(item.Role))
	}
	return nil
}

// addMessageStep appends a message step; a message without any content is not sent.
func (b *inputBuilder) addMessageStep(stepType string, contents []Content) {
	if len(contents) > 0 {
		b.steps = append(b.steps, Step{Type: stepType, Content: contents})
	}
}

func (b *inputBuilder) addFunctionCall(index int, item *inputItem) error {
	param := fmt.Sprintf("input[%d]", index)
	if item.CallID == "" || item.Name == "" {
		return badInput(param, "function_call needs call_id and name")
	}
	if _, repeated := b.calls[item.CallID]; repeated {
		return badInput(param, "function_call %s repeats an earlier call_id", quoted(item.CallID))
	}
	arguments, err := callArguments(param+".arguments", item.Arguments)
	if err != nil {
		return err
	}
	b.calls[item.CallID] = item.Name
	b.open[item.CallID] = index
	b.steps = append(b.steps, Step{Type: stepFunctionCall, ID: item.CallID, Name: item.Name, Arguments: arguments})
	return nil
}

func (b *inputBuilder) addFunctionResult(param string, item *inputItem) error {
	if item.CallID == "" {
		return badInput(param, "function_call_output needs call_id")
	}
	result, err := convertResult(param+".output", item.Output)
	if err != nil {
		return err
	}
	name, known := b.calls[item.CallID]
	if !known {
		// The call is not earlier in the input (a compaction can cut the pair). A
		// function_result without its call would be refused, so keep the content as user text.
		contents := append(textContents("Result of tool call "+item.CallID+":"), resultContents(result)...)
		b.addMessageStep(stepUserInput, contents)
		return nil
	}
	if _, open := b.open[item.CallID]; !open {
		return badInput(param, "function_call_output repeats the result of call %s", quoted(item.CallID))
	}
	delete(b.open, item.CallID)
	b.steps = append(b.steps, Step{Type: stepFunctionResult, CallID: item.CallID, Name: name, Result: result})
	return nil
}

// callArguments turns the Responses arguments string into the JSON object Gemini wants.
// The text is compacted, not re-encoded, so number literals keep every digit. Anything
// that is not a JSON object is refused, an empty string too: a call without arguments
// carries "{}".
func callArguments(param string, raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return nil, badInput(param, "arguments must be a JSON string")
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		return nil, badInput(param, "arguments is not a valid string")
	}
	text = strings.TrimSpace(text)
	var compact bytes.Buffer
	if text == "" || text[0] != '{' || json.Compact(&compact, []byte(text)) != nil {
		return nil, badInput(param, "arguments must be a JSON object")
	}
	return compact.Bytes(), nil
}

// encryptedContent reads an item's encrypted_content when it is a JSON string; anything
// else is no replay payload.
func encryptedContent(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}
