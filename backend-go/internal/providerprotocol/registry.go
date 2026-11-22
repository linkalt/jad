package providerprotocol

import (
	"encoding/json"
	"net/http"

	"jad/backend-go/internal/anthropicadapter"
	"jad/backend-go/internal/chatadapter"
	"jad/backend-go/internal/geminiadapter"
)

// registry is the one list of provider protocols. Its order is the order api values are
// listed in the unknown-api error and settings objects are checked for a wrong owner;
// the model schema's api enum has the same order. It is private and never handed out:
// Descriptors returns a copy.
var registry = []Descriptor{
	{API: Responses},
	{
		API:              AnthropicMessages,
		SettingsKey:      "anthropic",
		APIKeyEnvDefault: "ANTHROPIC_API_KEY",
		Validate: func(settings json.RawMessage, baseURL string) error {
			_, err := anthropicadapter.ParseEmbeddedConfig(settings, baseURL)
			return err
		},
		NewHandler: func(settings json.RawMessage, baseURL string, deps BuildDeps) (http.Handler, error) {
			config, err := anthropicadapter.ParseEmbeddedConfig(settings, baseURL)
			if err != nil {
				return nil, err
			}
			handler := anthropicadapter.NewHandler(config, deps.Upstream)
			handler.SetLogger(deps.Logger)
			return handler, nil
		},
		RawCacheControl: func(settings json.RawMessage, baseURL, model string) bool {
			config, err := anthropicadapter.ParseEmbeddedConfig(settings, baseURL)
			return err == nil && config.HasExtraBodyCacheControl(model)
		},
	},
	{
		API:                 ChatCompletions,
		SettingsKey:         "chat_completions",
		APIKeyEnvDefaultFor: chatadapter.APIKeyEnvDefault,
		Validate: func(settings json.RawMessage, baseURL string) error {
			_, err := chatadapter.ParseConfig(settings, baseURL)
			return err
		},
		NewHandler: func(settings json.RawMessage, baseURL string, deps BuildDeps) (http.Handler, error) {
			config, err := chatadapter.ParseConfig(settings, baseURL)
			if err != nil {
				return nil, err
			}
			return chatadapter.NewHandler(config, deps.Upstream, deps.Logger), nil
		},
	},
	{
		API:              GeminiInteractions,
		SettingsKey:      "gemini_interactions",
		APIKeyEnvDefault: geminiadapter.DefaultAPIKeyEnv,
		Validate: func(settings json.RawMessage, baseURL string) error {
			_, err := geminiadapter.ParseConfig(settings, baseURL)
			return err
		},
		NewHandler: func(settings json.RawMessage, baseURL string, deps BuildDeps) (http.Handler, error) {
			config, err := geminiadapter.ParseConfig(settings, baseURL)
			if err != nil {
				return nil, err
			}
			return geminiadapter.NewHandler(config, deps.Upstream, deps.Logger), nil
		},
	},
}
