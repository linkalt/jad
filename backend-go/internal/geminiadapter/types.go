package geminiadapter

import (
	"encoding/json"
	"fmt"
)

// Content is one Interactions Content block of a step: text, or an image given inline
// (Data, base64) or by reference (URI). Text is never sent empty: the API requires the
// text field, and empty text carries nothing, so converters drop it.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

// Step is one Interactions Step of a request input or an interaction. Which fields are
// set depends on Type: user_input and model_output carry Content; thought carries
// Signature and Summary; function_call carries ID, Name and Arguments (a JSON object);
// function_result carries CallID, Result (a string, an object or a Content list) and,
// when the call is known, Name. ID is the Gemini call id, not a Responses item id.
type Step struct {
	Type      string          `json:"type"`
	Content   []Content       `json:"content,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Summary   []Content       `json:"summary,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
}

// Step type names.
const (
	stepUserInput      = "user_input"
	stepModelOutput    = "model_output"
	stepThought        = "thought"
	stepFunctionCall   = "function_call"
	stepFunctionResult = "function_result"
)

// InputError is a Responses input the adapter refuses to translate. Unsupported marks a
// valid input that uses something the adapter does not map (the caller reports it as an
// unsupported parameter) as opposed to a malformed one. Messages name the input position
// and the offending type, never message text, image data, arguments or results.
type InputError struct {
	// Param is the request parameter path, for example "input[3].content[0]".
	Param       string
	Message     string
	Unsupported bool
}

func (e *InputError) Error() string { return e.Param + ": " + e.Message }

func badInput(param, format string, args ...any) *InputError {
	return &InputError{Param: param, Message: fmt.Sprintf(format, args...)}
}

func unsupportedInput(param, format string, args ...any) *InputError {
	return &InputError{Param: param, Message: fmt.Sprintf(format, args...), Unsupported: true}
}

// quoted is a caller-supplied name for an error message, cut to a readable length.
func quoted(value string) string {
	const limit = 64
	if len(value) > limit {
		value = value[:limit] + "..."
	}
	return fmt.Sprintf("%q", value)
}
