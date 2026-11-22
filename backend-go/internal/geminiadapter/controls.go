package geminiadapter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// This file maps the Responses request controls to their Interactions counterparts. The
// wire names and types come from the Interactions OpenAPI schema (v1beta): Function tool,
// GenerationConfig, AllowedTools (mode auto|any|none|validated, tools = function names),
// ThinkingLevel, ThinkingSummaries and TextResponseFormat. A control with no counterpart
// is refused, not approximated.

// functionTool is the Interactions Function tool.
type functionTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// translateTools converts the Responses tools, which must all be ordinary flat function
// definitions, and returns the encoded array (nil when there are none) with the declared
// names in order. strict is an OpenAI-only guarantee, not a Gemini one, and is dropped; the
// parameters schema is passed on as written. Hosted tools are refused.
func translateTools(raw json.RawMessage) (encoded []byte, names []string, err error) {
	if isAbsent(raw) {
		return nil, nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, nil, badInput("tools", "tools must be an array")
	}
	tools := make([]functionTool, 0, len(items))
	for index, item := range items {
		param := fmt.Sprintf("tools[%d]", index)
		fields, err := objectFields(param, item)
		if err != nil {
			return nil, nil, err
		}
		var toolType string
		if json.Unmarshal(fields["type"], &toolType) != nil || toolType == "" {
			return nil, nil, badInput(param+".type", "tool needs a type")
		}
		if toolType != "function" {
			return nil, nil, unsupportedInput(param+".type", "tool type %s is not supported: only function tools are", quoted(toolType))
		}
		if err := rejectOtherFields(param, fields, "type", "name", "description", "parameters", "strict"); err != nil {
			return nil, nil, err
		}
		tool := functionTool{Type: "function"}
		if json.Unmarshal(fields["name"], &tool.Name) != nil || tool.Name == "" {
			return nil, nil, badInput(param+".name", "function tool needs a name")
		}
		if !isAbsent(fields["description"]) && json.Unmarshal(fields["description"], &tool.Description) != nil {
			return nil, nil, badInput(param+".description", "description must be a string")
		}
		if !isAbsent(fields["strict"]) && !isJSONValue(fields["strict"], "true") && !isJSONValue(fields["strict"], "false") {
			return nil, nil, badInput(param+".strict", "strict must be a boolean")
		}
		if !isAbsent(fields["parameters"]) {
			if bytes.TrimSpace(fields["parameters"])[0] != '{' {
				return nil, nil, badInput(param+".parameters", "parameters must be a JSON schema object")
			}
			tool.Parameters = fields["parameters"]
		}
		if slices.Contains(names, tool.Name) {
			return nil, nil, badInput(param+".name", "function %s is declared twice", quoted(tool.Name))
		}
		names = append(names, tool.Name)
		tools = append(tools, tool)
	}
	if len(tools) == 0 {
		return nil, nil, nil
	}
	encoded, err = marshalJSON(tools)
	return encoded, names, err
}

// translateGenerationConfig builds generation_config from the sampling, token limit,
// reasoning and tool choice controls, or returns nil when none is set. Values are sent as
// given, zero included; nothing is defaulted. allowed is the functions the model may call
// (see translateToolChoice).
func translateGenerationConfig(fields map[string]json.RawMessage, declared []string) (encoded []byte, allowed []string, err error) {
	config := map[string][]byte{}
	for _, name := range []string{"temperature", "top_p"} {
		if isAbsent(fields[name]) {
			continue
		}
		var number float64
		if json.Unmarshal(fields[name], &number) != nil {
			return nil, nil, badInput(name, "%s must be a number", name)
		}
		config[name], _ = compactJSON(fields[name])
	}
	if raw := fields["max_output_tokens"]; !isAbsent(raw) {
		limit, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
		if err != nil || limit < 1 || limit > 1<<31-1 {
			return nil, nil, badInput("max_output_tokens", "max_output_tokens must be an integer from 1 to %d", 1<<31-1)
		}
		config["max_output_tokens"] = []byte(strconv.FormatInt(limit, 10))
	}
	if err := translateReasoning(fields["reasoning"], config); err != nil {
		return nil, nil, err
	}
	choice, allowed, err := translateToolChoice(fields["tool_choice"], declared)
	if err != nil {
		return nil, nil, err
	}
	setIfPresent(config, "tool_choice", choice)
	if len(config) == 0 {
		return nil, allowed, nil
	}
	return encodeObject(config), allowed, nil
}

// thinkingLevels are the reasoning.effort values that are Gemini thinking levels as well.
var thinkingLevels = []string{"minimal", "low", "medium", "high", "xhigh"}

// translateReasoning adds thinking_level and thinking_summaries. effort "none" and the
// summary styles concise and detailed have no Gemini counterpart and are refused.
func translateReasoning(raw json.RawMessage, config map[string][]byte) error {
	if isAbsent(raw) {
		return nil
	}
	fields, err := objectFields("reasoning", raw)
	if err != nil {
		return err
	}
	if err := rejectOtherFields("reasoning", fields, "effort", "summary"); err != nil {
		return err
	}
	if !isAbsent(fields["effort"]) {
		var effort string
		if json.Unmarshal(fields["effort"], &effort) != nil {
			return badInput("reasoning.effort", "effort must be a string")
		}
		switch {
		case slices.Contains(thinkingLevels, effort):
			config["thinking_level"], _ = marshalJSON(effort)
		case effort == "none":
			return unsupportedInput("reasoning.effort", "effort \"none\" has no Gemini thinking level; the lowest is \"minimal\"")
		default:
			return badInput("reasoning.effort", "effort must be one of minimal, low, medium, high, xhigh")
		}
	}
	if !isAbsent(fields["summary"]) {
		var summary string
		if json.Unmarshal(fields["summary"], &summary) != nil {
			return badInput("reasoning.summary", "summary must be a string")
		}
		switch summary {
		case "auto", "none":
			config["thinking_summaries"], _ = marshalJSON(summary)
		case "concise", "detailed":
			return unsupportedInput("reasoning.summary", "summary %s has no Gemini counterpart; use auto or none", summary)
		default:
			return badInput("reasoning.summary", "summary must be auto or none")
		}
	}
	return nil
}

// translateToolChoice converts tool_choice, or returns nil when it is absent. The modes
// auto and none go as they are, required is "any", and a named function or an allowed_tools
// list becomes an AllowedTools restriction (mode any or auto, with function names), so the
// model cannot pick another function. Without tools, auto and none change nothing and are
// not sent; a choice that requires or names a tool is an error.
//
// allowed is the functions a new function_call of the reply may name: the declared ones,
// none for "none", or those a named or allowed_tools choice keeps.
func translateToolChoice(raw json.RawMessage, declared []string) (encoded []byte, allowed []string, err error) {
	if isAbsent(raw) {
		return nil, declared, nil
	}
	var mode string
	if bytes.TrimSpace(raw)[0] == '"' {
		_ = json.Unmarshal(raw, &mode)
		switch mode {
		case "auto", "none":
			if mode == "auto" {
				allowed = declared
			}
			if len(declared) == 0 {
				return nil, allowed, nil
			}
			encoded, err = marshalJSON(mode)
			return encoded, allowed, err
		case "required":
			if len(declared) == 0 {
				return nil, nil, badInput("tool_choice", "tool_choice required needs tools")
			}
			encoded, err = marshalJSON("any")
			return encoded, declared, err
		}
		return nil, nil, badInput("tool_choice", "tool_choice must be auto, none or required, or an object")
	}
	fields, err := objectFields("tool_choice", raw)
	if err != nil {
		return nil, nil, err
	}
	var choiceType string
	if json.Unmarshal(fields["type"], &choiceType) != nil || choiceType == "" {
		return nil, nil, badInput("tool_choice.type", "tool_choice needs a type")
	}
	switch choiceType {
	case "function":
		if err := rejectOtherFields("tool_choice", fields, "type", "name"); err != nil {
			return nil, nil, err
		}
		name, err := declaredName("tool_choice.name", fields["name"], declared)
		if err != nil {
			return nil, nil, err
		}
		encoded, err = allowedTools("any", []string{name})
		return encoded, []string{name}, err
	case "allowed_tools":
		if err := rejectOtherFields("tool_choice", fields, "type", "mode", "tools"); err != nil {
			return nil, nil, err
		}
		return translateAllowedTools(fields, declared)
	}
	return nil, nil, unsupportedInput("tool_choice.type", "tool_choice type %s is not supported: only function tools are", quoted(choiceType))
}

// translateAllowedTools converts {"type":"allowed_tools","mode":auto|required,"tools":[{"type":"function","name":...}]}
// and returns the names it keeps.
func translateAllowedTools(fields map[string]json.RawMessage, declared []string) (encoded []byte, names []string, err error) {
	var mode string
	_ = json.Unmarshal(fields["mode"], &mode)
	switch mode {
	case "auto":
	case "required":
		mode = "any"
	default:
		return nil, nil, badInput("tool_choice.mode", "allowed_tools mode must be auto or required")
	}
	var items []json.RawMessage
	if json.Unmarshal(fields["tools"], &items) != nil || len(items) == 0 {
		return nil, nil, badInput("tool_choice.tools", "allowed_tools needs a non-empty tools array")
	}
	names = make([]string, 0, len(items))
	for index, item := range items {
		param := fmt.Sprintf("tool_choice.tools[%d]", index)
		entry, err := objectFields(param, item)
		if err != nil {
			return nil, nil, err
		}
		var entryType string
		if json.Unmarshal(entry["type"], &entryType) != nil || entryType == "" {
			return nil, nil, badInput(param+".type", "tool needs a type")
		}
		if entryType != "function" {
			return nil, nil, unsupportedInput(param+".type", "tool type %s is not supported: only function tools are", quoted(entryType))
		}
		if err := rejectOtherFields(param, entry, "type", "name"); err != nil {
			return nil, nil, err
		}
		name, err := declaredName(param+".name", entry["name"], declared)
		if err != nil {
			return nil, nil, err
		}
		names = append(names, name)
	}
	encoded, err = allowedTools(mode, names)
	return encoded, names, err
}

// declaredName reads a function name that must be one of the declared tools.
func declaredName(param string, raw json.RawMessage, declared []string) (string, error) {
	var name string
	if json.Unmarshal(raw, &name) != nil || name == "" {
		return "", badInput(param, "a function name is required")
	}
	if !slices.Contains(declared, name) {
		return "", badInput(param, "function %s is not in tools", quoted(name))
	}
	return name, nil
}

func allowedTools(mode string, names []string) ([]byte, error) {
	return marshalJSON(map[string]any{"allowed_tools": map[string]any{"mode": mode, "tools": names}})
}

// translateTextOptions converts text.format to response_format, or returns nil when there
// is none: the format text becomes text/plain, json_object application/json, and
// json_schema application/json with the schema as written. name, description and strict
// annotate the schema and have no Gemini counterpart; they are not sent. Other text
// options (verbosity) are refused.
func translateTextOptions(raw json.RawMessage) ([]byte, error) {
	if isAbsent(raw) {
		return nil, nil
	}
	text, err := objectFields("text", raw)
	if err != nil {
		return nil, err
	}
	if err := rejectOtherFields("text", text, "format"); err != nil {
		return nil, err
	}
	if isAbsent(text["format"]) {
		return nil, nil
	}
	format, err := objectFields("text.format", text["format"])
	if err != nil {
		return nil, err
	}
	var formatType string
	if json.Unmarshal(format["type"], &formatType) != nil || formatType == "" {
		return nil, badInput("text.format.type", "format needs a type")
	}
	switch formatType {
	case "text":
		if err := rejectOtherFields("text.format", format, "type"); err != nil {
			return nil, err
		}
		return []byte(`{"mime_type":"text/plain","type":"text"}`), nil
	case "json_object":
		if err := rejectOtherFields("text.format", format, "type"); err != nil {
			return nil, err
		}
		return []byte(`{"mime_type":"application/json","type":"text"}`), nil
	case "json_schema":
		return translateJSONSchemaFormat(format)
	}
	return nil, unsupportedInput("text.format.type", "format type %s is not supported", quoted(formatType))
}

func translateJSONSchemaFormat(format map[string]json.RawMessage) ([]byte, error) {
	if err := rejectOtherFields("text.format", format, "type", "name", "description", "schema", "strict"); err != nil {
		return nil, err
	}
	for _, name := range []string{"name", "description"} {
		var text string
		if !isAbsent(format[name]) && json.Unmarshal(format[name], &text) != nil {
			return nil, badInput("text.format."+name, "%s must be a string", name)
		}
	}
	if !isAbsent(format["strict"]) && !isJSONValue(format["strict"], "true") && !isJSONValue(format["strict"], "false") {
		return nil, badInput("text.format.strict", "strict must be a boolean")
	}
	if isAbsent(format["schema"]) || bytes.TrimSpace(format["schema"])[0] != '{' {
		return nil, badInput("text.format.schema", "json_schema needs a schema object")
	}
	schema, err := compactJSON(format["schema"])
	if err != nil {
		return nil, badInput("text.format.schema", "schema is not valid JSON")
	}
	return encodeObject(map[string][]byte{"type": []byte(`"text"`), "mime_type": []byte(`"application/json"`), "schema": schema}), nil
}

// objectFields reads the raw fields of the JSON object at param.
func objectFields(param string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	fields, err := decodeObject(bytes.TrimSpace(raw))
	if err != nil {
		return nil, badInput(param, "must be a JSON object without duplicate fields")
	}
	return fields, nil
}

// rejectOtherFields refuses, in name order, a non-null field of an object that is not in
// known: nothing the adapter does not read may be lost silently.
func rejectOtherFields(param string, fields map[string]json.RawMessage, known ...string) error {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(known, name) && !isAbsent(fields[name]) {
			return unsupportedInput(safeParam(param, name), "field %s is not supported by the Gemini adapter", quoted(name))
		}
	}
	return nil
}
