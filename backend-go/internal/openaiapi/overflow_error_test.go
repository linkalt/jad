package openaiapi

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestStatusErrorCarriesTheProvidersErrorFields(t *testing.T) {
	tests := []struct {
		name, body, code, errType, message string
	}{
		{"nested", `{"error":{"code":"context_length_exceeded","type":"invalid_request_error","message":"Too long."}}`, "context_length_exceeded", "invalid_request_error", "Too long."},
		{"top level", `{"code":"insufficient_quota","type":"billing","message":"Pay up."}`, "insufficient_quota", "billing", "Pay up."},
		{"nested object takes the missing field from the top level", `{"type":"error","error":{"code":"rate_limit_exceeded","message":"Slow down."}}`, "rate_limit_exceeded", "error", "Slow down."},
		{"error string", `{"error":"prompt is too long"}`, "", "", "prompt is too long"},
		{"numeric code", `{"error":{"code":429,"message":"x"}}`, "429", "", "x"},
		{"null and object values", `{"error":{"code":null,"type":{"a":1},"message":"x"}}`, "", "", "x"},
		{"padded values", `{"error":{"code":"  context_length_exceeded  ","message":" x "}}`, "context_length_exceeded", "", "x"},
		{"detail only", `{"detail":"Store must be set to false"}`, "", "", ""},
		{"plain text", `upstream gateway says no`, "", "", ""},
		{"array", `[{"error":{"code":"x"}}]`, "", "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			contentType := "application/json"
			if test.body[0] != '{' && test.body[0] != '[' {
				contentType = "text/plain"
			}
			err := streamError(t, failingServer(t, http.StatusBadRequest, contentType, test.body))
			var status *StatusError
			if !errors.As(fmt.Errorf("outer: %w", err), &status) {
				t.Fatalf("errors.As(StatusError) = false, err = %v", err)
			}
			if status.ProviderStatus() != http.StatusBadRequest || status.ProviderErrorCode() != test.code || status.ProviderErrorType() != test.errType || status.ProviderErrorMessage() != test.message {
				t.Fatalf("status %d, code %q, type %q, message %q; want 400, %q, %q, %q", status.ProviderStatus(), status.ProviderErrorCode(), status.ProviderErrorType(), status.ProviderErrorMessage(), test.code, test.errType, test.message)
			}
		})
	}
}
