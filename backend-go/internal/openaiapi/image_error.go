package openaiapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	openai "github.com/openai/openai-go/v3"
)

const imageInputUnsupportedMessage = "No endpoints found that support image input"

func responseBodyForClassification(apiError *openai.Error) []byte {
	if apiError == nil {
		return nil
	}
	if apiError.Response != nil && apiError.Response.Body != nil {
		body, readErr := io.ReadAll(apiError.Response.Body)
		apiError.Response.Body = io.NopCloser(bytes.NewReader(body))
		if readErr == nil && len(bytes.TrimSpace(body)) > 0 {
			return body
		}
	}
	if raw := strings.TrimSpace(apiError.RawJSON()); raw != "" {
		return []byte(raw)
	}
	return nil
}

func isImageInputUnsupportedError(status int, rawBody []byte) bool {
	if status != http.StatusNotFound {
		return false
	}
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(trimmed, &top) != nil {
		return false
	}
	if matchesImageInputUnsupportedMessage(top["message"]) {
		return true
	}
	rawErr := bytes.TrimSpace(top["error"])
	if len(rawErr) > 0 && rawErr[0] == '{' {
		var nested map[string]json.RawMessage
		if json.Unmarshal(rawErr, &nested) == nil && matchesImageInputUnsupportedMessage(nested["message"]) {
			return true
		}
	}
	return false
}

func matchesImageInputUnsupportedMessage(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var msg string
	if json.Unmarshal(raw, &msg) != nil {
		return false
	}
	msg = strings.TrimSpace(msg)
	msg = strings.TrimSuffix(msg, ".")
	msg = strings.TrimSpace(msg)
	return strings.EqualFold(msg, imageInputUnsupportedMessage)
}
