package openaiapi

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// providerErrorFields reads the provider's own error out of a failed response's body:
// its code, type and message. The standard shape is {"error":{"code","type","message"}};
// a provider that answers {"code","type","message"} at the top level (or {"error":"text"})
// is read too, and a field the error object lacks is taken from the top level. A body
// that is not a JSON object, or a value that is neither a string nor a number, gives
// empty fields. The values are returned trimmed and as sent (the caller normalizes them).
func providerErrorFields(body []byte) (code, errType, message string) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", "", ""
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(trimmed, &top) != nil {
		return "", "", ""
	}
	if raw := bytes.TrimSpace(top["error"]); len(raw) > 0 {
		switch raw[0] {
		case '{':
			var nested map[string]json.RawMessage
			if json.Unmarshal(raw, &nested) == nil {
				code, errType, message = errorScalar(nested["code"]), errorScalar(nested["type"]), errorScalar(nested["message"])
			}
		case '"':
			message = errorScalar(raw)
		}
	}
	if code == "" {
		code = errorScalar(top["code"])
	}
	if errType == "" {
		errType = errorScalar(top["type"])
	}
	if message == "" {
		message = errorScalar(top["message"])
	}
	return code, errType, message
}

// errorScalar returns a JSON string or number as text, and "" for anything else.
func errorScalar(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return ""
		}
		return strings.TrimSpace(text)
	case '{', '[', 'n', 't', 'f':
		return ""
	}
	var number json.Number
	if json.Unmarshal(raw, &number) != nil {
		return ""
	}
	if _, err := strconv.ParseFloat(number.String(), 64); err != nil {
		return ""
	}
	return number.String()
}
