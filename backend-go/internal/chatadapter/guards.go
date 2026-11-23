package chatadapter

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"strings"
	"unicode/utf8"

	"jad/backend-go/internal/extrabody"
	"jad/backend-go/internal/promptcache"
)

// checkEffectiveRequest refuses, before any upstream call, the requests whose effective
// wire body would silently drop or contradict what the Responses request asked for.
// extra_body is merged last (translateRequest), so most checks compare the adapter's
// value with the static extra_body value that would replace it:
//   - every target: a static response_format whose merge into the translated text.format
//     (objects merge recursively, null removes a key) is not equal to that text.format;
//   - DeepSeek's official API (IsDeepSeekOrigin): a user that is not a valid user_id or
//     differs from a static user_id, json_schema, an explicit parallel_tool_calls with
//     tools (whatever extra_body sets for that key), and a forced tool_choice while
//     thinking is on;
//   - OpenRouter (host check): reasoning_effort together with reasoning.effort or
//     reasoning.max_tokens.
//
// On DeepSeek the user goes out as user_id, so chat.User moves to chat.UserID.
func checkEffectiveRequest(config *Config, chat *chatRequest, explicitFormat, deepSeek bool) *apiError {
	extra := config.ExtraBody
	if raw, ok := extra["response_format"]; ok && explicitFormat && !mergedFormatMatches(raw, chat.ResponseFormat) {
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

// mergedFormatMatches reports whether the response_format that goes out, the static value
// merged into the translated text.format the way translateRequest merges extra_body,
// equals that text.format. A static value that only repeats, or adds nothing to, what the
// request asked for passes; one that changes, adds or removes a key is a contradiction.
// A static null removes the field, which matches only an explicit text (no response_format).
func mergedFormatMatches(static json.RawMessage, dynamic map[string]any) bool {
	var base json.RawMessage
	if dynamic != nil {
		encoded, err := json.Marshal(dynamic)
		if err != nil {
			return false
		}
		base = encoded
	}
	merged, keep, err := extrabody.MergeValue(base, static)
	if err != nil {
		return false
	}
	if !keep {
		return dynamic == nil
	}
	return sameFormat(merged, dynamic)
}

// sameFormat reports whether a static response_format equals the translated text.format
// (nil is text, which sends no response_format: a static null or {"type":"text"} is equal).
// The comparison is structural (key order and spacing do not matter) and numbers compare
// by exact value, so a schema constant beyond float64 precision is not taken as equal.
func sameFormat(static json.RawMessage, dynamic map[string]any) bool {
	var want any
	if dynamic == nil {
		want = map[string]any{"type": "text"}
		if isNull(static) {
			return true
		}
	} else {
		encoded, err := json.Marshal(dynamic)
		if err != nil {
			return false
		}
		if want, err = decodeExact(encoded); err != nil {
			return false
		}
	}
	got, err := decodeExact(static)
	return err == nil && sameJSON(got, want)
}

// decodeExact decodes one JSON value keeping numbers as their literal text.
func decodeExact(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
	return value, err
}

// sameJSON compares two decodeExact values: objects by key, arrays in order, numbers by value.
func sameJSON(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for key, value := range a {
			other, present := b[key]
			if !present || !sameJSON(value, other) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for index := range a {
			if !sameJSON(a[index], b[index]) {
				return false
			}
		}
		return true
	case json.Number:
		b, ok := b.(json.Number)
		return ok && sameNumber(string(a), string(b))
	case string:
		b, ok := b.(string)
		return ok && a == b
	case bool:
		b, ok := b.(bool)
		return ok && a == b
	case nil:
		return b == nil
	}
	return false
}

// sameNumber compares two JSON number literals by exact value without expanding them:
// each becomes sign, significant digits and a decimal exponent (1, 1.0 and 10e-1 agree).
func sameNumber(a, b string) bool {
	aNeg, aDigits, aExp, aOK := decimalParts(a)
	bNeg, bDigits, bExp, bOK := decimalParts(b)
	return aOK && bOK && aDigits == bDigits && (aDigits == "" || aNeg == bNeg && aExp.Cmp(bExp) == 0)
}

// decimalParts splits a JSON number into 0.<digits> x 10^exp with digits free of leading
// and trailing zeros; zero has no digits. The exponent stays as large as written.
func decimalParts(number string) (negative bool, digits string, exponent *big.Int, ok bool) {
	negative = strings.HasPrefix(number, "-")
	number = strings.TrimPrefix(number, "-")
	exponent = new(big.Int)
	if cut := strings.IndexAny(number, "eE"); cut >= 0 {
		if _, ok := exponent.SetString(number[cut+1:], 10); !ok {
			return false, "", nil, false
		}
		number = number[:cut]
	}
	integer, fraction, _ := strings.Cut(number, ".")
	digits = integer + fraction
	shift := len(integer)
	for len(digits) > 0 && digits[0] == '0' {
		digits = digits[1:]
		shift--
	}
	digits = strings.TrimRight(digits, "0")
	return negative, digits, exponent.Add(exponent, big.NewInt(int64(shift))), true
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
	// A control still present after the no-tools drop is refused even when extra_body sets
	// the key: the static value would then reach DeepSeek or silently replace the request's.
	if chat.ParallelToolCalls != nil {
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
// file_data is a base64 data URL whose data decodes, and filename goes with file_data only.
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
		if !strings.HasPrefix(header, "data:") || !strings.HasSuffix(header, ";base64") || !validBase64(one.FileData[comma+1:]) {
			return badRequest(param, "input_file file_data must be a base64 data URL (data:<type>;base64,<data>) for DeepSeek")
		}
	case one.FileID != "" && one.Filename != "":
		return badRequest(param, "input_file filename is valid with file_data only; DeepSeek refuses it with file_id")
	}
	return nil
}

// validBase64 reports whether data is standard padded base64, decoding it in small blocks
// that are thrown away so no second file-sized buffer is kept.
func validBase64(data string) bool {
	_, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
	return err == nil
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
