package session

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// providerStatusError is a provider failure that carries the HTTP status the provider
// answered with (openaiapi.StatusError).
type providerStatusError interface{ ProviderStatus() int }

// providerErrorInfo is a provider failure that carries the code, type and message of the
// provider's own error object (openaiapi.StatusError).
type providerErrorInfo interface {
	ProviderErrorCode() string
	ProviderErrorType() string
	ProviderErrorMessage() string
}

// overflowCodes are the codes (or types) with which a provider itself names a request that
// is over the model's context window: OpenAI and the adapters' context_length_exceeded, and
// the Anthropic adapter's model_context_window_exceeded.
var overflowCodes = map[string]bool{
	"context_length_exceeded":       true,
	"model_context_window_exceeded": true,
}

// notOverflowCodes are the codes (or types) of failures that are not an over-long request:
// a quota or billing limit, a rate limit, a refused key or permission, an overloaded or
// failing provider. Such an error is never an overflow, whatever its message says.
var notOverflowCodes = map[string]bool{
	"insufficient_quota":         true,
	"quota_exceeded":             true,
	"rate_limit_exceeded":        true,
	"rate_limit_error":           true,
	"too_many_requests":          true,
	"billing_hard_limit_reached": true,
	"billing_not_active":         true,
	"billing_error":              true,
	"credit_balance_too_low":     true,
	"payment_required":           true,
	"authentication_error":       true,
	"permission_error":           true,
	"invalid_api_key":            true,
	"unauthorized":               true,
	"forbidden":                  true,
	"account_deactivated":        true,
	"overloaded_error":           true,
	"server_overloaded":          true,
	"resource_exhausted":         true,
	"server_error":               true,
	"internal_error":             true,
	"upstream_timeout":           true,
	"timeout":                    true,
	"not_found_error":            true,
}

// notOverflowWording is the wording of a quota, billing, rate-limit, credential or
// permission failure. A pattern found in a text that says so is not a context overflow
// ("Quota exceeded: maximum context length per minute").
var notOverflowWording = regexp.MustCompile(`(?i)quota|billing|credit balance|insufficient credit|payment|rate[ _-]?limit|per[ -]minute|too many requests|unauthori[sz]ed|authenticat|invalid[ _]api[ _]key|permission[ _](denied|error)`)

// IsContextOverflow reports whether err is the provider refusing a request for being over
// the model's context window. patterns are the configured compaction.overflow.patterns, blank
// ones ignored; with none left, nothing is an overflow. Three layers decide:
//
//  1. An error that carries an HTTP status counts only for 400, 413 and 422; a 401, 402,
//     403, 404, 429 or 5xx is never an overflow, whatever its body says.
//  2. The provider's own error code or type: a quota, billing, rate-limit, credential or
//     provider-failure class is never an overflow, and context_length_exceeded or
//     model_context_window_exceeded is, whether or not patterns list it.
//  3. Otherwise one of patterns, ignoring case, must be in the provider's error text, which
//     must not be worded as a quota, billing, rate-limit or credential failure. For a stream
//     that ended with response.failed or an error event, only the provider's error type,
//     code and message are read, not the response it echoed (its instructions and tools may
//     name a pattern); for a provider's HTTP error, its error object, else the error text;
//     any other error is read by its text.
func IsContextOverflow(err error, patterns []string) bool {
	if err == nil {
		return false
	}
	lowered := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if pattern = strings.ToLower(strings.TrimSpace(pattern)); pattern != "" {
			lowered = append(lowered, pattern)
		}
	}
	if len(lowered) == 0 {
		return false
	}
	var withStatus providerStatusError
	if errors.As(err, &withStatus) {
		if status := withStatus.ProviderStatus(); status > 0 && !overflowStatus(status) {
			return false
		}
	}
	text := err.Error()
	var code, errType string
	var failed *ResponseFailedError
	var info providerErrorInfo
	switch {
	case errors.As(err, &failed):
		code, errType, text = failed.Code, failed.Type, failed.Detail
	case errors.As(err, &info):
		code, errType = info.ProviderErrorCode(), info.ProviderErrorType()
		if structured := strings.TrimSpace(strings.Join(nonEmpty(errType, code, info.ProviderErrorMessage()), " ")); structured != "" {
			text = structured
		}
	}
	code, errType = normalizedErrorClass(code), normalizedErrorClass(errType)
	if notOverflowCodes[code] || notOverflowCodes[errType] {
		return false
	}
	if overflowCodes[code] || overflowCodes[errType] {
		return true
	}
	if notOverflowWording.MatchString(text) {
		return false
	}
	text = strings.ToLower(text)
	for _, pattern := range lowered {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

// overflowStatus reports whether an HTTP status can be a request refused for its size: a
// bad request, a payload too large or an unprocessable entity.
func overflowStatus(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity
}

// normalizedErrorClass lowercases a provider error code or type and keeps the last segment
// of a path or URI-shaped one, as the Gemini adapter reads its codes.
func normalizedErrorClass(value string) string {
	value = strings.TrimSpace(value)
	return strings.ToLower(value[strings.LastIndex(value, "/")+1:])
}

func nonEmpty(values ...string) []string {
	kept := values[:0:0]
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			kept = append(kept, value)
		}
	}
	return kept
}
