package promptcache

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

const (
	breakpointKey   = "prompt_cache_breakpoint"
	cacheOptionsKey = "prompt_cache_options"
	functionOutput  = "function_call_output"
)

// partTarget is a resolved breakpoint: part Part of input[Item] with its TTL.
type partTarget struct {
	Item, Part int
	TTL        string
}

// rebuildResponses applies an advanced plan to a Responses body:
//
//  1. every function_call_output whose output is a JSON string becomes
//     [{"text":<string>,"type":"input_text"}], so a tool output has one byte form whether or
//     not a marker sits on it;
//  2. each anchor resolves to the last markable part of input[Forward] or, failing that, of
//     the newest item in [Floor, Index] that has one; unresolved anchors are dropped;
//  3. anchors on the same part merge, keeping the longest TTL (order);
//  4. each target part gets "prompt_cache_breakpoint":{"mode":"explicit","ttl":...};
//  5. prompt_cache_options becomes {"mode":"explicit","ttl":plan.TTL}, or
//     {"mode":"implicit","ttl":plan.TTL} when plan.Implicit is true (last_step disabled).
//
// For an OpenRouter target (plan.OpenRouter) only non-empty input_text parts are markable
// (its breakpoint is defined on input_text only), and prompt_cache_options, whose mode enum
// is just "explicit", is left out when plan.Implicit is true: the explicit breakpoints
// still carry their own mode and TTL.
//
// Items and top-level values that do not change keep their bytes; objects are written with
// sorted keys, like the session request builder.
func rebuildResponses(body json.RawMessage, plan Plan, order func(string) int) (json.RawMessage, error) {
	if plan.Mode != ModeAdvanced {
		return nil, fmt.Errorf("rebuild needs an advanced plan, got mode %q", plan.Mode)
	}
	fields, err := decodeBody(body)
	if err != nil {
		return nil, err
	}
	var input []json.RawMessage
	if err := json.Unmarshal(fields["input"], &input); err != nil || input == nil {
		return nil, errors.New("request input must be a JSON array")
	}
	for index, item := range input {
		if input[index], err = canonicalizeToolOutput(item); err != nil {
			return nil, fmt.Errorf("input item %d: %w", index, err)
		}
	}

	var targets []partTarget
	for _, anchor := range plan.Anchors {
		target, ok := resolveAnchor(input, anchor, plan.OpenRouter)
		if !ok {
			continue
		}
		merged := false
		for index := range targets {
			if targets[index].Item == target.Item && targets[index].Part == target.Part {
				if order(target.TTL) > order(targets[index].TTL) {
					targets[index].TTL = target.TTL
				}
				merged = true
				break
			}
		}
		if !merged {
			targets = append(targets, target)
		}
	}
	for _, target := range targets {
		if input[target.Item], err = stampPart(input[target.Item], target); err != nil {
			return nil, fmt.Errorf("input item %d: %w", target.Item, err)
		}
	}

	fields["input"] = encodeArray(input)
	if plan.OpenRouter && plan.Implicit {
		delete(fields, cacheOptionsKey)
		return encodeObject(fields), nil
	}
	optionsMode := "explicit"
	if plan.Implicit {
		optionsMode = "implicit"
	}
	if fields[cacheOptionsKey], err = modeTTL(optionsMode, plan.TTL); err != nil {
		return nil, err
	}
	return encodeObject(fields), nil
}

// decodeBody decodes a request body's top level.
func decodeBody(body json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errors.New("request body must be a JSON object")
	}
	return fields, nil
}

// modeTTL encodes {"mode":mode,"ttl":ttl}, the value of prompt_cache_options and of
// prompt_cache_breakpoint; ttl "" is omitted.
func modeTTL(mode, ttl string) (json.RawMessage, error) {
	return json.Marshal(struct {
		Mode string `json:"mode"`
		TTL  string `json:"ttl,omitempty"`
	}{mode, ttl})
}

// canonicalizeToolOutput rewrites a function_call_output with a string output to the
// one-part array form, reusing the string's bytes. Other items are returned unchanged.
func canonicalizeToolOutput(item json.RawMessage) (json.RawMessage, error) {
	if !bytes.Contains(item, []byte(functionOutput)) {
		return item, nil
	}
	var head struct {
		Type   string          `json:"type"`
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(item, &head) != nil || head.Type != functionOutput || len(head.Output) == 0 || head.Output[0] != '"' {
		return item, nil
	}
	fields, err := decodeItem(item)
	if err != nil {
		return nil, err
	}
	fields["output"] = encodeArray([]json.RawMessage{textPart(head.Output)})
	return encodeObject(fields), nil
}

// textPart builds {"text":<text>,"type":"input_text"} from an encoded JSON string.
func textPart(text json.RawMessage) json.RawMessage {
	return encodeObject(map[string]json.RawMessage{"text": text, "type": json.RawMessage(`"input_text"`)})
}

// markableRoles are the message roles whose parts may carry a breakpoint.
var markableRoles = map[string]bool{"system": true, "developer": true, "user": true}

// lastMarkablePart returns the index of the last part of item that may carry a breakpoint.
// A message with bare-string content counts as one input_text part (index 0). textOnly
// (OpenRouter) leaves input_image and input_file parts unmarkable.
func lastMarkablePart(item json.RawMessage, textOnly bool) (int, bool) {
	var head struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(item, &head) != nil {
		return 0, false
	}
	var parts json.RawMessage
	switch {
	case isMessageType(head.Type) && markableRoles[head.Role]:
		parts = head.Content
	case head.Type == functionOutput:
		parts = head.Output
	default:
		return 0, false
	}
	if len(parts) > 0 && parts[0] == '"' {
		var text string
		if json.Unmarshal(parts, &text) != nil || text == "" {
			return 0, false
		}
		return 0, true
	}
	var list []json.RawMessage
	if json.Unmarshal(parts, &list) != nil {
		return 0, false
	}
	for index := len(list) - 1; index >= 0; index-- {
		if markablePart(list[index], textOnly) {
			return index, true
		}
	}
	return 0, false
}

// markablePart reports a non-empty input_text, an input_image or an input_file part; with
// textOnly, only the non-empty input_text.
func markablePart(part json.RawMessage, textOnly bool) bool {
	var head struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(part, &head) != nil {
		return false
	}
	switch head.Type {
	case "input_text":
		return head.Text != ""
	case "input_image", "input_file":
		return !textOnly
	}
	return false
}

// resolveAnchor finds the part an anchor marks, never outside [Floor, Index] except the
// Forward item.
func resolveAnchor(input []json.RawMessage, anchor Anchor, textOnly bool) (partTarget, bool) {
	if anchor.Index < 0 {
		return partTarget{}, false
	}
	if anchor.Forward >= 0 && anchor.Forward < len(input) {
		if part, ok := lastMarkablePart(input[anchor.Forward], textOnly); ok {
			return partTarget{Item: anchor.Forward, Part: part, TTL: anchor.TTL}, true
		}
	}
	for index := min(anchor.Index, len(input)-1); index >= max(anchor.Floor, 0); index-- {
		if part, ok := lastMarkablePart(input[index], textOnly); ok {
			return partTarget{Item: index, Part: part, TTL: anchor.TTL}, true
		}
	}
	return partTarget{}, false
}

// stampPart sets the breakpoint on target.Part of item, canonicalizing bare-string message
// content to the one-part array form first.
func stampPart(item json.RawMessage, target partTarget) (json.RawMessage, error) {
	fields, err := decodeItem(item)
	if err != nil {
		return nil, err
	}
	key := "content"
	var itemType string
	if json.Unmarshal(fields["type"], &itemType) == nil && itemType == functionOutput {
		key = "output"
	}
	raw := fields[key]
	var parts []json.RawMessage
	if len(raw) > 0 && raw[0] == '"' {
		parts = []json.RawMessage{textPart(raw)}
	} else if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("%s must be an array: %w", key, err)
	}
	if target.Part >= len(parts) {
		return nil, fmt.Errorf("%s has no part %d", key, target.Part)
	}
	part, err := decodeItem(parts[target.Part])
	if err != nil {
		return nil, err
	}
	if part[breakpointKey], err = modeTTL("explicit", target.TTL); err != nil {
		return nil, err
	}
	parts[target.Part] = encodeObject(part)
	fields[key] = encodeArray(parts)
	return encodeObject(fields), nil
}

// decodeItem decodes one JSON object.
func decodeItem(item json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(item, &fields); err != nil || fields == nil {
		return nil, errors.New("must be a JSON object")
	}
	return fields, nil
}

// encodeObject writes fields with sorted keys; values are written as they are.
func encodeObject(fields map[string]json.RawMessage) json.RawMessage {
	keys := make([]string, 0, len(fields))
	size := 2
	for key, value := range fields {
		keys = append(keys, key)
		size += len(key) + len(value) + 4
	}
	sort.Strings(keys)
	out := bytes.NewBuffer(make([]byte, 0, size))
	out.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			out.WriteByte(',')
		}
		name, _ := json.Marshal(key) // a string always encodes
		out.Write(name)
		out.WriteByte(':')
		out.Write(fields[key])
	}
	out.WriteByte('}')
	return out.Bytes()
}

// encodeArray writes items as a JSON array; items are written as they are.
func encodeArray(items []json.RawMessage) json.RawMessage {
	size := 2
	for _, item := range items {
		size += len(item) + 1
	}
	out := bytes.NewBuffer(make([]byte, 0, size))
	out.WriteByte('[')
	for index, item := range items {
		if index > 0 {
			out.WriteByte(',')
		}
		out.Write(item)
	}
	out.WriteByte(']')
	return out.Bytes()
}
