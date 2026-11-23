// Package geminiadapter serves the OpenAI Responses API on top of Google's Gemini
// Interactions API (POST {base_url}/interactions, CreateModelInteraction). jad runs it in
// process; it keeps no state, so every request carries the full history and store:false.
//
// Only text and function calls are mapped. Gemini text annotations (citations) are not
// carried over: output_text annotations are always empty.
package geminiadapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// Defaults and bounds of every configurable key. sample/schemes/models/
// gemini-interactions.schema.json documents the same values; config_test.go
// (TestSchemaMatchesTheConfig) keeps the two in step.
const (
	// DefaultBaseURL is the versioned API base /interactions is appended to. An explicit
	// base_url is used as written (minus trailing slashes); no version is inserted.
	DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	// DefaultAPIKeyEnv is the environment variable that holds the API key when the model
	// file sets no api_key_env.
	DefaultAPIKeyEnv        = "GEMINI_API_KEY"
	DefaultRequestTimeoutMS = 600_000
	MaxRequestTimeoutMS     = 3_600_000
	DefaultMaxRequestBytes  = 64 << 20
	DefaultMaxEventBytes    = 16 << 20
	DefaultMaxResponseBytes = 64 << 20
	// MaxByteLimit bounds max_request_bytes, max_event_bytes and max_response_bytes.
	MaxByteLimit = 1 << 30
)

// reservedHeaders are set by the adapter or by the HTTP transport: credentials, content
// negotiation, body framing and hop-by-hop controls. extra_headers cannot set them, in
// any letter case.
var reservedHeaders = []string{
	"accept", "accept-encoding", "authorization", "connection", "content-encoding",
	"content-length", "content-type", "expect", "host", "keep-alive", "proxy-authorization",
	"proxy-connection", "te", "trailer", "transfer-encoding", "upgrade", "x-goog-api-key",
}

// reservedBodyFields are owned by the adapter: built from the Responses request, fixed
// for a stateless model call (store, background, previous_interaction_id, ...), agent or
// environment selectors, output-only interaction fields, or cache selectors. extra_body
// cannot set them, even when a request would not send them.
var reservedBodyFields = []string{
	"agent", "agent_config", "background", "cache_control", "cached_content",
	"continuation_token", "created", "environment", "environment_id", "generation_config",
	"id", "input", "model", "previous_interaction_id", "response_format",
	"response_mime_type", "response_modalities", "status", "store", "stream",
	"system_instruction", "tools", "updated", "webhook_config",
}

// Config is the gemini_interactions object of a model file. Unknown keys are refused.
type Config struct {
	// BaseURL is the model file's base_url, or DefaultBaseURL: the versioned API base
	// /interactions is appended to. It is also where the API key is sent.
	BaseURL string
	// RequestTimeoutMS bounds one upstream request, response body included.
	RequestTimeoutMS int
	// MaxRequestBytes bounds the Responses request the adapter accepts.
	MaxRequestBytes int64
	// MaxEventBytes bounds one upstream SSE event; a larger one fails the response.
	MaxEventBytes int64
	// MaxResponseBytes bounds a JSON response body, or the total bytes of a stream.
	MaxResponseBytes int64
	// ExtraHeaders are added to every upstream request.
	ExtraHeaders map[string]string
	// ExtraBody holds top-level fields added to every request body, each value as
	// written (for example safety_settings, labels or service_tier). Reserved names (the
	// fields the adapter builds or fixes) are refused. An object value merges key by key
	// into an object the adapter sent under the same name (extra_body wins; scalars and
	// arrays replace), and null removes the key at any depth.
	ExtraBody map[string]json.RawMessage
}

// DefaultConfig returns the configuration of a model file without a gemini_interactions
// object. Each call returns fresh maps.
func DefaultConfig() Config {
	return Config{
		BaseURL:          DefaultBaseURL,
		RequestTimeoutMS: DefaultRequestTimeoutMS,
		MaxRequestBytes:  DefaultMaxRequestBytes,
		MaxEventBytes:    DefaultMaxEventBytes,
		MaxResponseBytes: DefaultMaxResponseBytes,
		ExtraHeaders:     map[string]string{},
		ExtraBody:        map[string]json.RawMessage{},
	}
}

// InteractionsURL is the upstream endpoint: BaseURL + "/interactions".
func (c *Config) InteractionsURL() string { return c.BaseURL + "/interactions" }

// ParseConfig reads the gemini_interactions object of a model file; absent or null means
// the defaults. An empty baseURL keeps DefaultBaseURL. Model validation and handler
// construction both call it, so they accept and refuse the same files. Errors name keys
// but never quote header values or the URL.
func ParseConfig(raw json.RawMessage, baseURL string) (*Config, error) {
	config := DefaultConfig()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && string(trimmed) != "null" {
		fields, err := decodeObject(trimmed)
		if err != nil {
			return nil, err
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			if err := config.set(key, fields[key]); err != nil {
				return nil, err
			}
		}
	}
	if baseURL != "" {
		config.BaseURL = baseURL
	}
	config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	if err := config.validate(); err != nil {
		return nil, err
	}
	return &config, nil
}

func (c *Config) set(key string, value json.RawMessage) error {
	switch key {
	case "request_timeout_ms":
		number, err := integerField(key, value)
		if err != nil {
			return err
		}
		if number < 1 || number > MaxRequestTimeoutMS {
			return fmt.Errorf("%s must be 1..%d, got %d", key, MaxRequestTimeoutMS, number)
		}
		c.RequestTimeoutMS = int(number)
	case "max_request_bytes", "max_event_bytes", "max_response_bytes":
		number, err := integerField(key, value)
		if err != nil {
			return err
		}
		switch key {
		case "max_request_bytes":
			c.MaxRequestBytes = number
		case "max_event_bytes":
			c.MaxEventBytes = number
		default:
			c.MaxResponseBytes = number
		}
	case "extra_headers":
		fields, err := objectField(key, value)
		if err != nil {
			return err
		}
		headers := make(map[string]string, len(fields))
		for name, raw := range fields {
			if raw[0] != '"' {
				return fmt.Errorf("extra_headers: the value of %s must be a string", name)
			}
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return fmt.Errorf("extra_headers: the value of %s must be a string", name)
			}
			headers[name] = text
		}
		c.ExtraHeaders = headers
	case "extra_body":
		fields, err := objectField(key, value)
		if err != nil {
			return err
		}
		c.ExtraBody = fields
	default:
		return fmt.Errorf("unknown field %q", key)
	}
	return nil
}

func (c *Config) validate() error {
	if err := validateBaseURL(c.BaseURL); err != nil {
		return err
	}
	if c.RequestTimeoutMS < 1 || c.RequestTimeoutMS > MaxRequestTimeoutMS {
		return fmt.Errorf("request_timeout_ms must be 1..%d, got %d", MaxRequestTimeoutMS, c.RequestTimeoutMS)
	}
	for _, limit := range []struct {
		name  string
		value int64
	}{{"max_event_bytes", c.MaxEventBytes}, {"max_request_bytes", c.MaxRequestBytes}, {"max_response_bytes", c.MaxResponseBytes}} {
		if limit.value < 1 || limit.value > MaxByteLimit {
			return fmt.Errorf("%s must be 1..%d, got %d", limit.name, MaxByteLimit, limit.value)
		}
	}
	if err := validateExtraHeaders(c.ExtraHeaders); err != nil {
		return err
	}
	return validateExtraBody(c.ExtraBody)
}

// validateBaseURL accepts an absolute http or https URL with a host and an optional path
// prefix (a version or a proxy path). The API key is sent there, so userinfo, a query and
// a fragment are refused; the message never quotes the URL, which may hold a secret.
func validateBaseURL(base string) error {
	parsed, err := url.Parse(base)
	switch {
	case err != nil:
		return errors.New("base_url is not a valid URL")
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return errors.New("base_url must be an http or https URL")
	case parsed.Opaque != "" || parsed.Hostname() == "":
		return errors.New("base_url must have a host")
	case parsed.User != nil:
		return errors.New("base_url must not contain user info; the API key comes from api_key_env")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return errors.New("base_url must not have a query")
	case parsed.Fragment != "" || strings.Contains(base, "#"):
		return errors.New("base_url must not have a fragment")
	}
	return nil
}

// validateExtraHeaders checks names (RFC 9110 tokens, not reserved, unique without
// regard to case) and values (no control characters other than tab), in sorted order so
// the first error is the same on every run. Values are never quoted.
func validateExtraHeaders(headers map[string]string) error {
	seen := make(map[string]string, len(headers))
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if !validHeaderName(name) {
			return fmt.Errorf("extra_headers: %q is not an HTTP header name", name)
		}
		lower := strings.ToLower(name)
		if isReservedHeader(lower) {
			return fmt.Errorf("extra_headers: %s is set by the adapter", name)
		}
		if first, ok := seen[lower]; ok {
			return fmt.Errorf("extra_headers: %s duplicates %s (HTTP header names are case-insensitive)", name, first)
		}
		seen[lower] = name
		if !validHeaderValue(headers[name]) {
			return fmt.Errorf("extra_headers: the value of %s has a control character", name)
		}
	}
	return nil
}

// validateExtraBody refuses empty, reserved and invalid top-level fields, in sorted order.
func validateExtraBody(body map[string]json.RawMessage) error {
	for _, name := range slices.Sorted(maps.Keys(body)) {
		if name == "" {
			return errors.New("extra_body: a field name is empty")
		}
		if isReservedBodyField(name) {
			return fmt.Errorf("extra_body: %s is set by the adapter", name)
		}
		if !json.Valid(body[name]) {
			return fmt.Errorf("extra_body: %s is not valid JSON", name)
		}
	}
	return nil
}

// isReservedHeader reports whether the adapter or transport owns the header name (any case).
func isReservedHeader(name string) bool {
	return slices.Contains(reservedHeaders, strings.ToLower(name))
}

// isReservedBodyField reports whether the adapter owns the top-level request field.
func isReservedBodyField(name string) bool { return slices.Contains(reservedBodyFields, name) }

// validHeaderName reports whether name is an RFC 9110 token.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return true
}

// validHeaderValue reports whether value has no control character but tab (RFC 9110
// field-value: visible characters, space, tab and obs-text).
func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if b := value[i]; (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

func integerField(key string, value json.RawMessage) (int64, error) {
	var number int64
	if value[0] == 'n' || json.Unmarshal(value, &number) != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return number, nil
}

func objectField(key string, value json.RawMessage) (map[string]json.RawMessage, error) {
	if value[0] != '{' {
		return nil, fmt.Errorf("%s must be a JSON object", key)
	}
	fields, err := decodeObject(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return fields, nil
}

// decodeObject reads one JSON object into its raw top-level fields, refusing a duplicate
// key (encoding/json would keep the last one silently) and trailing data.
func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	if len(data) == 0 || data[0] != '{' {
		return nil, errors.New("must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("parse: %w", err)
		}
		key := token.(string)
		if _, ok := fields[key]; ok {
			return nil, fmt.Errorf("duplicate field %q", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("parse: %w", err)
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("parse: trailing data after the JSON object")
	}
	return fields, nil
}
