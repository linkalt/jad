package chatadapter

import (
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"

	"jad/backend-go/internal/promptcache"
)

// checkEffectiveRequest refuses, before any upstream call, the requests whose effective
// wire body would silently drop or contradict what the Responses request asked for.
// extra_body is merged last (translateRequest), so each check compares the adapter's
// value with the static extra_body value that would replace it:
//   - every target: a static response_format that differs from an explicit text.format;
//   - DeepSeek's official API (IsDeepSeekOrigin): a user that is not a valid user_id or
//     differs from a static user_id, json_schema, a forwarded parallel_tool_calls, and a
//     forced tool_choice while thinking is on;
//   - OpenRouter (host check): reasoning_effort together with reasoning.effort or
//     reasoning.max_tokens.
//
// On DeepSeek the user goes out as user_id, so chat.User moves to chat.UserID.
func checkEffectiveRequest(config *Config, chat *chatRequest, explicitFormat, deepSeek bool) *apiError {
	extra := config.ExtraBody
	if raw, ok := extra["response_format"]; ok && explicitFormat && !sameFormat(raw, chat.ResponseFormat) {
		return badRequest("text.format", "text.format conflicts with extra_body.response_format of the model file: drop one of them or make them equal")
	}
	if deepSeek {
		if apiErr := checkDeepSeekRequest(extra, chat); apiErr != nil {
			return apiErr
		}
	}
	if promptcache.IsOpenRouterTarget("", config.BaseURL) {
		return checkOpenRouterReasoning(extra, chat)
	}
	return nil
}

// sameFormat reports whether a static response_format equals the translated text.format
// (nil is text, which sends no response_format: a static null or {"type":"text"} is equal).
func sameFormat(static json.RawMessage, dynamic map[string]any) bool {
	var want any
	if dynamic == nil {
		want = map[string]any{"type": "text"}
		if isNull(static) {
			return true
		}
	} else {
		encoded, err := json.Marshal(dynamic)
		if err != nil || json.Unmarshal(encoded, &want) != nil {
			return false
		}
	}
	var got any
	return json.Unmarshal(static, &got) == nil && reflect.DeepEqual(got, want)
}

func checkDeepSeekRequest(extra map[string]json.RawMessage, chat *chatRequest) *apiError {
	if chat.User != "" {
		if apiErr := validDeepSeekUserID(chat.User); apiErr != nil {
			return apiErr
		}
		chat.UserID, chat.User = chat.User, ""
		if raw, ok := extra["user_id"]; ok {
			var static string
			if json.Unmarshal(raw, &static) != nil || static != chat.UserID {
				return badRequest("user", "user conflicts with extra_body.user_id of the model file: drop one of them or make them equal")
			}
		}
	}
	if chat.ResponseFormat["type"] == "json_schema" {
		return badRequest("text.format", "text.format json_schema is not supported by DeepSeek: it accepts text and json_object")
	}
	if _, overridden := extra["parallel_tool_calls"]; chat.ParallelToolCalls != nil && !overridden {
		return badRequest("parallel_tool_calls", "parallel_tool_calls is not supported by DeepSeek: remove it from the request")
	}
	if forcesTool(chat.ToolChoice) && deepSeekThinking(extra, chat.ReasoningEffort) {
		return badRequest("tool_choice", "DeepSeek rejects a required or named tool_choice while thinking is on (the default): use auto, or turn thinking off with reasoning.effort none or extra_body.thinking.type disabled")
	}
	return nil
}

// validDeepSeekUserID checks user against DeepSeek's user_id: ASCII letters, digits, _ and -, 512 bytes at most.
func validDeepSeekUserID(user string) *apiError {
	if len(user) > DeepSeekMaxUserIDBytes {
		return badRequest("user", "user is %d bytes; DeepSeek user_id takes at most %d", len(user), DeepSeekMaxUserIDBytes)
	}
	for i := 0; i < len(user); i++ {
		c := user[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return badRequest("user", "user is sent as DeepSeek user_id, which takes ASCII letters, digits, _ and - only")
		}
	}
	return nil
}

// forcesTool reports a tool_choice that makes the model call a tool: required or a named function.
func forcesTool(choice any) bool {
	switch value := choice.(type) {
	case string:
		return value == "required"
	case map[string]any:
		return true
	}
	return false
}

// deepSeekThinking reports whether DeepSeek thinks for the effective body: an explicit
// extra_body.thinking.type wins, otherwise thinking is on unless the effective
// reasoning_effort is none.
func deepSeekThinking(extra map[string]json.RawMessage, effort string) bool {
	if raw, ok := extra["thinking"]; ok {
		var thinking struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &thinking) == nil {
			switch thinking.Type {
			case "enabled":
				return true
			case "disabled":
				return false
			}
		}
	}
	if raw, ok := extra["reasoning_effort"]; ok {
		effort = ""
		_ = json.Unmarshal(raw, &effort)
	}
	return effort != "none"
}

func checkDeepSeekImageURL(param, url string) *apiError {
	if strings.HasPrefix(strings.ToLower(url), "data:") {
		return nil
	}
	if length := utf8.RuneCountInString(url); length > DeepSeekMaxImageURLChars {
		return badRequest(param, "image_url is %d characters; DeepSeek takes at most %d for a web URL (a data URL is not limited)", length, DeepSeekMaxImageURLChars)
	}
	return nil
}

// checkDeepSeekFile applies DeepSeek's file rules: exactly one of file_id and file_data,
// file_data is a base64 data URL, and filename goes with file_data only.
func checkDeepSeekFile(param string, one *part) *apiError {
	switch {
	case one.FileData != "" && one.FileID != "":
		return badRequest(param, "input_file takes exactly one of file_data and file_id for DeepSeek")
	case one.FileData != "":
		comma := strings.IndexByte(one.FileData, ',')
		header := ""
		if comma >= 0 {
			header = strings.ToLower(one.FileData[:comma])
		}
		if !strings.HasPrefix(header, "data:") || !strings.HasSuffix(header, ";base64") {
			return badRequest(param, "input_file file_data must be a base64 data URL (data:<type>;base64,<data>) for DeepSeek")
		}
	case one.FileID != "" && one.Filename != "":
		return badRequest(param, "input_file filename is valid with file_data only; DeepSeek refuses it with file_id")
	}
	return nil
}

// checkOpenRouterReasoning refuses reasoning_effort together with reasoning.effort or
// reasoning.max_tokens, which OpenRouter rejects. A static null removes a field.
func checkOpenRouterReasoning(extra map[string]json.RawMessage, chat *chatRequest) *apiError {
	effort := chat.ReasoningEffort != ""
	if raw, ok := extra["reasoning_effort"]; ok {
		effort = !isNull(raw)
	}
	raw, ok := extra["reasoning"]
	if !effort || !ok {
		return nil
	}
	var reasoning map[string]json.RawMessage
	if json.Unmarshal(raw, &reasoning) != nil {
		return nil
	}
	for _, field := range []string{"effort", "max_tokens"} {
		if value, present := reasoning[field]; present && !isNull(value) {
			return badRequest("reasoning", "reasoning_effort cannot be combined with reasoning.%s for OpenRouter: send only one (extra_body.reasoning_effort null removes the adapter's)", field)
		}
	}
	return nil
}
