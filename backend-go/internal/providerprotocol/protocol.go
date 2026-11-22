// Package providerprotocol is the registry of provider protocols: the values of the
// model file's api key. A protocol other than responses is served by a translator jad runs
// in process, which answers the Responses API on top of the provider's own API. Each
// protocol is one adapter package plus one entry in registry.go; model loading, the
// translator seam and the runner identity read the entry instead of naming the protocol.
//
// The package imports only the adapter packages and the standard library, so the session
// and app packages can depend on it.
package providerprotocol

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
)

// The api values of a model file.
const (
	Responses          = "responses"
	AnthropicMessages  = "anthropic_messages"
	ChatCompletions    = "chat_completions"
	GeminiInteractions = "gemini_interactions"
)

// BuildDeps are what a translator is built with.
type BuildDeps struct {
	// Upstream is the client the translator calls the provider with. It is never nil.
	Upstream *http.Client
	Logger   *slog.Logger
}

// Descriptor describes one api value. Responses has neither a settings key nor callbacks:
// the host calls the provider directly. A translator has both callbacks.
type Descriptor struct {
	// API is the model file's api value.
	API string
	// SettingsKey is the model file's object key for the protocol's settings, also the
	// prefix of its error texts; empty for responses.
	SettingsKey string
	// APIKeyEnvDefault replaces the core OpenAI/OpenRouter api_key_env default when set;
	// empty keeps it.
	APIKeyEnvDefault string
	// APIKeyEnvDefaultFor, when set, returns the api_key_env default for the model's
	// base_url; a non-empty result replaces both defaults above, empty keeps them. Nil:
	// no base_url-dependent default.
	APIKeyEnvDefaultFor func(baseURL string) string
	// Validate checks the settings object (nil or null mean the defaults) against the
	// model's base_url, and returns the adapter's own error. Nil for responses.
	Validate func(settings json.RawMessage, baseURL string) error
	// NewHandler parses the settings and builds the in-process handler, returning the
	// adapter's own parse error. Nil for responses.
	NewHandler func(settings json.RawMessage, baseURL string, deps BuildDeps) (http.Handler, error)
	// RawCacheControl reports whether the settings object, for the model named model, sends
	// its own cache_control (anthropic: extra_body.cache_control of the profile that serves
	// model). Nil: false.
	RawCacheControl func(settings json.RawMessage, baseURL, model string) bool
}

// Descriptors returns the protocols in registry order: the order api values are listed in
// error texts and settings objects are checked in. The slice is a copy.
func Descriptors() []Descriptor {
	return slices.Clone(registry)
}

// Lookup returns the descriptor of an api value.
func Lookup(api string) (Descriptor, bool) {
	for _, descriptor := range registry {
		if descriptor.API == api {
			return descriptor, true
		}
	}
	return Descriptor{}, false
}
