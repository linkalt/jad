package geminiadapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"jad/backend-go/internal/extrabody"
)

// Request is a Responses request translated to a stateless Interactions
// CreateModelInteraction call. Body is the exact JSON to POST; the other fields are what
// later stages need without decoding it again.
type Request struct {
	// Model is the request's model, sent as given.
	Model string
	// Stream is the stream flag sent upstream; true when the caller asked for a stream.
	Stream bool
	// Steps are the input steps sent, in order.
	Steps []Step
	// AllowedFunctions are the functions a new function_call of the reply may name: the
	// declared tools as restricted by tool_choice (none without tools or for "none"). Calls
	// already in Steps are history and are not checked against it.
	AllowedFunctions []string
	// Body is the JSON request body.
	Body []byte
	// apiKey is the caller's API key, set by the handler; it is never part of Body. The
	// failure messages that repeat provider diagnostics withhold it (see interactionFailure).
	apiKey string
}

// handledFields are the Responses request fields TranslateRequest reads.
var handledFields = map[string]bool{
	"model": true, "input": true, "instructions": true, "stream": true, "tools": true,
	"tool_choice": true, "max_output_tokens": true, "temperature": true, "top_p": true,
	"reasoning": true, "text": true,
}

// TranslateRequest converts a Responses request body to a CreateModelInteraction request.
//
// Every request sends the full input with store:false and an explicit stream flag, so no
// state is kept upstream. Controls the API has no equivalent for are refused with an
// *InputError (Unsupported set for a valid but unmapped control) rather than dropped or
// sent verbatim; only bookkeeping without effect on the generated text is ignored. The
// config's static extras are added once, to a request built fresh for the call, and never
// replace a field the adapter owns. config is not modified.
func TranslateRequest(config *Config, body []byte) (*Request, error) {
	if err := validateExtraBody(config.ExtraBody); err != nil {
		return nil, fmt.Errorf("gemini_interactions settings: %w", err)
	}
	fields, err := decodeObject(bytes.TrimSpace(body))
	if err != nil {
		return nil, badInput("", "request body must be a JSON object without duplicate fields")
	}
	if err := checkOtherFields(fields); err != nil {
		return nil, err
	}
	model, err := requestModel(fields["model"])
	if err != nil {
		return nil, err
	}
	stream, err := requestStream(fields["stream"])
	if err != nil {
		return nil, err
	}
	instructions, err := requestInstructions(fields["instructions"])
	if err != nil {
		return nil, err
	}
	input, err := ConvertInput(instructions, fields["input"])
	if err != nil {
		return nil, err
	}
	tools, declared, err := translateTools(fields["tools"])
	if err != nil {
		return nil, err
	}
	generation, allowed, err := translateGenerationConfig(fields, declared)
	if err != nil {
		return nil, err
	}
	responseFormat, err := translateTextOptions(fields["text"])
	if err != nil {
		return nil, err
	}

	wire := map[string][]byte{"store": []byte("false")}
	if wire["model"], err = marshalJSON(model); err != nil {
		return nil, err
	}
	if wire["input"], err = marshalJSON(input.Steps); err != nil {
		return nil, err
	}
	wire["stream"] = []byte(boolJSON(stream))
	if input.SystemInstruction != "" {
		if wire["system_instruction"], err = marshalJSON(input.SystemInstruction); err != nil {
			return nil, err
		}
	}
	setIfPresent(wire, "tools", tools)
	setIfPresent(wire, "generation_config", generation)
	setIfPresent(wire, "response_format", responseFormat)
	// validateExtraBody refused the reserved names, so the adapter's own fields are never
	// extra_body keys; MergeValue still merges objects key by key and null removes a key.
	for _, name := range slices.Sorted(maps.Keys(config.ExtraBody)) {
		merged, keep, err := extrabody.MergeValue(wire[name], config.ExtraBody[name])
		if err != nil {
			return nil, fmt.Errorf("gemini_interactions settings: extra_body: %s is not valid JSON", name)
		}
		if keep {
			wire[name] = merged
		} else {
			delete(wire, name)
		}
	}
	return &Request{Model: model, Stream: stream, Steps: input.Steps, AllowedFunctions: allowed, Body: encodeObject(wire)}, nil
}

// checkOtherFields refuses every request field the adapter does not read, unless it is
// known bookkeeping without effect on the generated text. Fields are checked in name
// order, so the first error is the same on every run.
func checkOtherFields(fields map[string]json.RawMessage) error {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		raw := fields[name]
		if handledFields[name] || isAbsent(raw) {
			continue
		}
		param := safeParam("", name)
		switch name {
		case "metadata", "prompt_cache_key", "safety_identifier", "user":
			// Bookkeeping: JAD's own cache key and attribution.
		case "prompt_cache_retention":
			return unsupportedInput(param, "prompt_cache_retention is not supported: Gemini manages implicit caching itself")
		case "stream_options":
			if err := checkStreamOptions(raw); err != nil {
				return err
			}
		case "previous_response_id", "conversation":
			return unsupportedInput(param, "%s is not supported: the adapter keeps no conversation state, send the full input", name)
		case "store", "background":
			if !isJSONValue(raw, "false") {
				return unsupportedInput(param, "%s must be false: the adapter keeps no state upstream", name)
			}
		case "truncation":
			if !isJSONValue(raw, `"disabled"`) {
				return unsupportedInput(param, "truncation must be disabled: the adapter cannot drop input items")
			}
		case "service_tier":
			if !isJSONValue(raw, `"auto"`) && !isJSONValue(raw, `"default"`) {
				return unsupportedInput(param, "service_tier must be auto or default")
			}
		case "parallel_tool_calls":
			if !isJSONValue(raw, "true") {
				return unsupportedInput(param, "parallel_tool_calls cannot be turned off: the API has no such control")
			}
		case "include":
			if !onlyEncryptedReasoning(raw) {
				return unsupportedInput(param, "include supports only reasoning.encrypted_content")
			}
		default:
			return unsupportedInput(param, "field %s is not supported by the Gemini adapter", quoted(name))
		}
	}
	return nil
}

// checkStreamOptions accepts stream_options that ask for nothing: an object whose
// include_obfuscation is absent, null or false (the translated stream carries no
// obfuscation). Requested obfuscation and any other option are refused.
func checkStreamOptions(raw json.RawMessage) error {
	fields, err := objectFields("stream_options", raw)
	if err != nil {
		return err
	}
	if err := rejectOtherFields("stream_options", fields, "include_obfuscation"); err != nil {
		return err
	}
	obfuscation := fields["include_obfuscation"]
	switch {
	case isAbsent(obfuscation), isJSONValue(obfuscation, "false"):
		return nil
	case isJSONValue(obfuscation, "true"):
		return unsupportedInput("stream_options.include_obfuscation", "include_obfuscation is not supported: the stream carries no obfuscation")
	}
	return badInput("stream_options.include_obfuscation", "include_obfuscation must be a boolean")
}

// onlyEncryptedReasoning reports whether raw is an array whose entries all ask for
// reasoning.encrypted_content, which the adapter returns whenever a thought has a signature.
func onlyEncryptedReasoning(raw json.RawMessage) bool {
	var entries []string
	if json.Unmarshal(raw, &entries) != nil {
		return false
	}
	for _, entry := range entries {
		if entry != "reasoning.encrypted_content" {
			return false
		}
	}
	return true
}

func requestModel(raw json.RawMessage) (string, error) {
	var model string
	if isAbsent(raw) || json.Unmarshal(raw, &model) != nil || strings.TrimSpace(model) == "" {
		return "", badInput("model", "model is required and must be a non-empty string")
	}
	return model, nil
}

func requestStream(raw json.RawMessage) (bool, error) {
	if isAbsent(raw) {
		return false, nil
	}
	var stream bool
	if json.Unmarshal(raw, &stream) != nil {
		return false, badInput("stream", "stream must be a boolean")
	}
	return stream, nil
}

func requestInstructions(raw json.RawMessage) (string, error) {
	if isAbsent(raw) {
		return "", nil
	}
	var instructions string
	if json.Unmarshal(raw, &instructions) != nil {
		return "", badInput("instructions", "instructions must be a string")
	}
	return instructions, nil
}
