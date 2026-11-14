package openaiapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestStatusErrorImageInputUnsupportedPositiveShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "supplied openrouter top-level shape",
			body: `{"message":"No endpoints found that support image input","code":404,"metadata":{"provider_name":null,"failed_routing_step":"Filter by Image Support"}}`,
		},
		{
			name: "nested error object shape",
			body: `{"error":{"message":"No endpoints found that support image input","code":404,"metadata":{"failed_routing_step":"Filter by Image Support"}}}`,
		},
		{
			name: "case whitespace and trailing period normalized",
			body: `{"message":"  no endpoints found that support image input.  ","code":404}`,
		},
		{
			name: "nested error object normalized",
			body: `{"error":{"message":"  NO ENDPOINTS FOUND THAT SUPPORT IMAGE INPUT. "}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := streamError(t, failingServer(t, http.StatusNotFound, "application/json", tc.body))

			var status *StatusError
			if !errors.As(err, &status) {
				t.Fatalf("errors.As(StatusError) = false, err = %v", err)
			}
			if status.ProviderStatus() != http.StatusNotFound {
				t.Fatalf("ProviderStatus() = %d, want 404", status.ProviderStatus())
			}
			if !status.ImageInputUnsupported() {
				t.Fatalf("ImageInputUnsupported() = false, want true for body %s", tc.body)
			}
			if status.Unwrap() == nil || statusOf(err) != http.StatusNotFound {
				t.Fatalf("Unwrap()/statusOf must preserve underlying SDK error: %v", err)
			}
			if !strings.Contains(err.Error(), "404") {
				t.Fatalf("Error() = %q, want 404 status text preserved", err.Error())
			}

			wrapped := fmt.Errorf("outer context: %w", err)
			var wrappedStatus *StatusError
			if !errors.As(wrapped, &wrappedStatus) || !wrappedStatus.ImageInputUnsupported() {
				t.Fatalf("wrapped errors.As(StatusError).ImageInputUnsupported() = false")
			}
		})
	}
}

func TestStatusErrorImageInputUnsupportedNegatives(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{
			name:        "non-404 status with matching message (400)",
			status:      http.StatusBadRequest,
			contentType: "application/json",
			body:        `{"message":"No endpoints found that support image input","code":400}`,
		},
		{
			name:        "non-404 status with matching message (500)",
			status:      http.StatusInternalServerError,
			contentType: "application/json",
			body:        `{"error":{"message":"No endpoints found that support image input"}}`,
		},
		{
			name:        "404 metadata alone without message",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"code":404,"metadata":{"failed_routing_step":"Filter by Image Support"}}`,
		},
		{
			name:        "404 unrelated message",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"message":"No endpoints found for model foo","code":404}`,
		},
		{
			name:        "404 substring only inside message",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"message":"Upstream error: No endpoints found that support image input for route x"}`,
		},
		{
			name:        "404 quoted message in detail field",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"detail":"{"message":"No endpoints found that support image input"}"}`,
		},
		{
			name:        "404 echoed request text in unrelated field",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"message":"Model not found","echo":"No endpoints found that support image input"}`,
		},
		{
			name:        "404 plain text body",
			status:      http.StatusNotFound,
			contentType: "text/plain",
			body:        `No endpoints found that support image input`,
		},
		{
			name:        "404 empty body",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        ``,
		},
		{
			name:        "404 non-string message field",
			status:      http.StatusNotFound,
			contentType: "application/json",
			body:        `{"message":{"text":"No endpoints found that support image input"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := failingServer(t, tc.status, tc.contentType, tc.body)
			client.retry = &RetryConfig{MaxRetries: 0}
			err := streamError(t, client)

			var status *StatusError
			if !errors.As(err, &status) {
				t.Fatalf("errors.As(StatusError) = false, err = %v", err)
			}
			if status.ProviderStatus() != tc.status {
				t.Fatalf("ProviderStatus() = %d, want %d", status.ProviderStatus(), tc.status)
			}
			if status.ImageInputUnsupported() {
				t.Fatalf("ImageInputUnsupported() = true, want false for status=%d body=%s", tc.status, tc.body)
			}
		})
	}

	var nilStatus *StatusError
	if nilStatus.ImageInputUnsupported() {
		t.Fatal("nil StatusError.ImageInputUnsupported() = true, want false")
	}
}
