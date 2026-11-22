package sessionfs

import (
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func loadContractModel(t *testing.T, body string) (Model, string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	model, err := loadModel(path, "", "", cacheEnv{})
	return model, path, err
}

func loadContractLayoutModel(t *testing.T, modelRaw string) (SessionConfig, string, error) {
	t.Helper()
	fixture := layouttest.Write(t, layouttest.Spec{ModelRaw: modelRaw})
	loaded, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(loaded.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	cfg, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatalf("LoadSessionConfig: %v", err)
	}
	modelPath := filepath.Join(fixture.GlobalDir, "models", "openai", "default.json")
	resolved, err := cfg.WithModel()
	return resolved, modelPath, err
}

func TestModelAPIExactErrorStrings(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantSuffix string
	}{
		{
			name:       "unknown api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"messages"}`,
			wantSuffix: `: api must be responses, anthropic_messages, chat_completions or gemini_interactions`,
		},
		{
			name:       "non-string api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":1}`,
			wantSuffix: `: api must be a non-empty string`,
		},
		{
			name:       "empty api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"   "}`,
			wantSuffix: `: api must be a non-empty string`,
		},
		{
			name:       "anthropic object with omitted responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","anthropic":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "anthropic object with explicit responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"responses","anthropic":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "anthropic object with chat_completions api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","anthropic":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "chat_completions object with omitted responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","chat_completions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "chat_completions object with explicit responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"responses","chat_completions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "chat_completions object with anthropic_messages api",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","chat_completions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "gemini_interactions object with omitted responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","gemini_interactions":{}}`,
			wantSuffix: `: gemini_interactions needs api gemini_interactions`,
		},
		{
			name:       "gemini_interactions object with chat_completions api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","gemini_interactions":{}}`,
			wantSuffix: `: gemini_interactions needs api gemini_interactions`,
		},
		{
			name:       "anthropic object with gemini_interactions api",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","anthropic":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "chat_completions object with gemini_interactions api",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","chat_completions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "anthropic parser error prefix refused key",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"listen":"127.0.0.1:1"}}`,
			wantSuffix: `: anthropic: listen is not used: jad runs the adapter in process, with no listener`,
		},
		{
			name:       "anthropic parser error prefix non-object",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":1}`,
			wantSuffix: `: anthropic: must be a JSON object`,
		},
		{
			name:       "chat_completions parser error prefix invalid system_role",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","chat_completions":{"system_role":"user"}}`,
			wantSuffix: `: chat_completions: system_role must be system or developer, got "user"`,
		},
		{
			name:       "chat_completions parser error prefix non-object",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","chat_completions":1}`,
			wantSuffix: `: chat_completions: must be a JSON object`,
		},
		{
			name:       "gemini_interactions parser error prefix unknown key",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","gemini_interactions":{"nope":1}}`,
			wantSuffix: `: gemini_interactions: unknown field "nope"`,
		},
		{
			name:       "gemini_interactions parser error prefix non-object",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","gemini_interactions":1}`,
			wantSuffix: `: gemini_interactions: must be a JSON object`,
		},
		{
			name:       "gemini_interactions parser error prefix base_url",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","base_url":"https://user@gemini.example/v1beta"}`,
			wantSuffix: `: gemini_interactions: base_url must not contain user info; the API key comes from api_key_env`,
		},
		{
			name:       "top-level extra_headers on gemini_interactions",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","extra_headers":{"X-A":"b"}}`,
			wantSuffix: `: extra_headers needs api responses: with api gemini_interactions the headers go in gemini_interactions.extra_headers`,
		},
		{
			name:       "hosted_tools on gemini_interactions",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","hosted_tools":[{"type":"web_search"}]}`,
			wantSuffix: `: hosted_tools needs api responses: the gemini_interactions translation serves function tools only`,
		},
		{
			name:       "prompt_cache_key session on gemini_interactions",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","prompt_cache_key":"session"}`,
			wantSuffix: `: prompt_cache_key "session" needs api responses`,
		},
		{
			name:       "hosted_tools on anthropic_messages",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","hosted_tools":[{"type":"web_search"}]}`,
			wantSuffix: `: hosted_tools needs api responses: the anthropic_messages translation serves function tools only`,
		},
		{
			name:       "hosted_tools on chat_completions",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","hosted_tools":[{"type":"web_search"}]}`,
			wantSuffix: `: hosted_tools needs api responses: the chat_completions translation serves function tools only`,
		},
		{
			name:       "prompt_cache_key session on anthropic_messages",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","prompt_cache_key":"session"}`,
			wantSuffix: `: prompt_cache_key "session" needs api responses`,
		},
		{
			name:       "prompt_cache_key session on chat_completions",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","prompt_cache_key":"session"}`,
			wantSuffix: `: prompt_cache_key "session" needs api responses`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, path, err := loadContractModel(t, tc.body)
			want := path + tc.wantSuffix
			if err == nil {
				t.Fatalf("expected error %q, got nil", want)
			}
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func TestModelAPIPrecedenceWhenSeveralFieldsInvalid(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantSuffix string
	}{
		{
			name:       "unknown api checked before ownership errors",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"messages","anthropic":{},"chat_completions":{}}`,
			wantSuffix: `: api must be responses, anthropic_messages, chat_completions or gemini_interactions`,
		},
		{
			name:       "anthropic ownership checked before chat_completions ownership on omitted api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","anthropic":{},"chat_completions":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "anthropic ownership checked before chat_completions ownership on responses api",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"responses","anthropic":{},"chat_completions":{}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "ownership checked before anthropic parser",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"listen":"127.0.0.1:1"},"chat_completions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "ownership checked before chat_completions parser",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","anthropic":{},"chat_completions":{"system_role":"user"}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "chat_completions ownership checked before gemini_interactions ownership",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","chat_completions":{},"gemini_interactions":{}}`,
			wantSuffix: `: chat_completions needs api chat_completions`,
		},
		{
			name:       "ownership checked before gemini_interactions parser",
			body:       `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","anthropic":{},"gemini_interactions":{"nope":1}}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "non-object wrong-owner checked before selected parser",
			body:       `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","anthropic":1,"chat_completions":1}`,
			wantSuffix: `: anthropic needs api anthropic_messages`,
		},
		{
			name:       "selected parser checked before hosted_tools and prompt_cache_key",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"listen":"127.0.0.1:1"},"hosted_tools":[{"type":"web_search"}],"prompt_cache_key":"session"}`,
			wantSuffix: `: anthropic: listen is not used: jad runs the adapter in process, with no listener`,
		},
		{
			name:       "hosted_tools checked before prompt_cache_key",
			body:       `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","hosted_tools":[{"type":"web_search"}],"prompt_cache_key":"session"}`,
			wantSuffix: `: hosted_tools needs api responses: the anthropic_messages translation serves function tools only`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, path, err := loadContractModel(t, tc.body)
			want := path + tc.wantSuffix
			if err == nil {
				t.Fatalf("expected error %q, got nil", want)
			}
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func TestModelAPINullTreatedAsAbsent(t *testing.T) {
	okCases := []struct {
		name    string
		body    string
		wantAPI string
		wantEnv string
	}{
		{
			name:    "omitted api with null protocol objects",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","anthropic":null,"chat_completions":null,"gemini_interactions":null}`,
			wantAPI: APIResponses,
			wantEnv: "OPENAI_API_KEY",
		},
		{
			name:    "null api with null protocol objects",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api":null,"anthropic":null,"chat_completions":null}`,
			wantAPI: APIResponses,
			wantEnv: "OPENAI_API_KEY",
		},
		{
			name:    "anthropic_messages with null anthropic and null chat_completions",
			body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":null,"chat_completions":null}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
		{
			name:    "anthropic_messages with object anthropic and null chat_completions",
			body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"default_max_tokens":2048},"chat_completions":null}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
		{
			name:    "chat_completions with null anthropic and null chat_completions",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","anthropic":null,"chat_completions":null}`,
			wantAPI: APIChatCompletions,
			wantEnv: "OPENAI_API_KEY",
		},
		{
			name:    "gemini_interactions with every protocol object null",
			body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","anthropic":null,"chat_completions":null,"gemini_interactions":null}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "GEMINI_API_KEY",
		},
		{
			name:    "gemini_interactions with null chat_completions and object gemini_interactions",
			body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","chat_completions":null,"gemini_interactions":{"request_timeout_ms":1000}}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "GEMINI_API_KEY",
		},
		{
			name:    "chat_completions with null anthropic and object chat_completions",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","anthropic":null,"chat_completions":{"system_role":"developer"}}`,
			wantAPI: APIChatCompletions,
			wantEnv: "OPENAI_API_KEY",
		},
	}

	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			model, _, err := loadContractModel(t, tc.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if model.API != tc.wantAPI {
				t.Fatalf("model.API = %q, want %q", model.API, tc.wantAPI)
			}
			if model.APIKeyEnv != tc.wantEnv {
				t.Fatalf("model.APIKeyEnv = %q, want %q", model.APIKeyEnv, tc.wantEnv)
			}
		})
	}

	t.Run("null gemini_interactions object still enforces other non-null object", func(t *testing.T) {
		_, path, err := loadContractModel(t, `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","gemini_interactions":null,"anthropic":{}}`)
		want := path + `: anthropic needs api anthropic_messages`
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	})

	t.Run("null own object still enforces other non-null object", func(t *testing.T) {
		_, path, err := loadContractModel(t, `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":null,"chat_completions":{}}`)
		want := path + `: chat_completions needs api chat_completions`
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	})
}

func TestModelAPIKeyEnvDefaults(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantAPI string
		wantEnv string
	}{
		{
			name:    "openai default responses",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test"}`,
			wantAPI: APIResponses,
			wantEnv: "OPENAI_API_KEY",
		},
		{
			name:    "openai chat_completions",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions"}`,
			wantAPI: APIChatCompletions,
			wantEnv: "OPENAI_API_KEY",
		},
		{
			name:    "openrouter by provider",
			body:    `{"schema_version":1,"provider":"openrouter","model":"gpt-test"}`,
			wantAPI: APIResponses,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "openrouter by provider case-insensitive",
			body:    `{"schema_version":1,"provider":"OpenRouter","model":"gpt-test"}`,
			wantAPI: APIResponses,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "openrouter by provider with chat_completions",
			body:    `{"schema_version":1,"provider":"openrouter","model":"gpt-test","api":"chat_completions"}`,
			wantAPI: APIChatCompletions,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "openrouter by base_url",
			body:    `{"schema_version":1,"provider":"custom","model":"gpt-test","base_url":"https://openrouter.ai/api/v1"}`,
			wantAPI: APIResponses,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "openrouter by base_url with chat_completions",
			body:    `{"schema_version":1,"provider":"custom","model":"gpt-test","api":"chat_completions","base_url":"https://openrouter.ai/api/v1"}`,
			wantAPI: APIChatCompletions,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "anthropic_messages overrides anthropic provider",
			body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages"}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
		{
			name:    "anthropic_messages overrides openai provider",
			body:    `{"schema_version":1,"provider":"openai","model":"claude-test","api":"anthropic_messages"}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
		{
			name:    "anthropic_messages overrides openrouter provider and base_url",
			body:    `{"schema_version":1,"provider":"openrouter","model":"claude-test","api":"anthropic_messages","base_url":"https://openrouter.ai/api/v1"}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
		{
			name:    "gemini_interactions default",
			body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions"}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "GEMINI_API_KEY",
		},
		{
			name:    "gemini_interactions overrides openrouter provider and base_url",
			body:    `{"schema_version":1,"provider":"openrouter","model":"gemini-test","api":"gemini_interactions","base_url":"https://openrouter.ai/api/v1"}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "GEMINI_API_KEY",
		},
		{
			name:    "explicit override on gemini_interactions",
			body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","api_key_env":"CUSTOM_GEMINI_KEY"}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "CUSTOM_GEMINI_KEY",
		},
		{
			name:    "null api_key_env falls back to gemini default",
			body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","api_key_env":null}`,
			wantAPI: APIGeminiInteractions,
			wantEnv: "GEMINI_API_KEY",
		},
		{
			name:    "explicit override on openai",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api_key_env":"CUSTOM_OPENAI_KEY"}`,
			wantAPI: APIResponses,
			wantEnv: "CUSTOM_OPENAI_KEY",
		},
		{
			name:    "explicit override on openrouter",
			body:    `{"schema_version":1,"provider":"openrouter","model":"gpt-test","api_key_env":"CUSTOM_OPENROUTER_KEY"}`,
			wantAPI: APIResponses,
			wantEnv: "CUSTOM_OPENROUTER_KEY",
		},
		{
			name:    "explicit override on anthropic_messages",
			body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","api_key_env":"CUSTOM_ANTHROPIC_KEY"}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "CUSTOM_ANTHROPIC_KEY",
		},
		{
			name:    "explicit override on chat_completions",
			body:    `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","api_key_env":"CUSTOM_CHAT_KEY"}`,
			wantAPI: APIChatCompletions,
			wantEnv: "CUSTOM_CHAT_KEY",
		},
		{
			name:    "null api_key_env falls back to openrouter default",
			body:    `{"schema_version":1,"provider":"openrouter","model":"gpt-test","api_key_env":null}`,
			wantAPI: APIResponses,
			wantEnv: "OPENROUTER_API_KEY",
		},
		{
			name:    "null api_key_env falls back to anthropic default",
			body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","api_key_env":null}`,
			wantAPI: APIAnthropicMessages,
			wantEnv: "ANTHROPIC_API_KEY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, _, err := loadContractModel(t, tc.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if model.API != tc.wantAPI {
				t.Fatalf("model.API = %q, want %q", model.API, tc.wantAPI)
			}
			if model.APIKeyEnv != tc.wantEnv {
				t.Fatalf("model.APIKeyEnv = %q, want %q", model.APIKeyEnv, tc.wantEnv)
			}
		})
	}
}

func TestLoadSessionConfigModelAPIContract(t *testing.T) {
	t.Run("valid translated models via LoadSessionConfig and WithModel", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			body    string
			wantAPI string
			wantEnv string
		}{
			{
				name:    "anthropic_messages",
				body:    `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"default_max_tokens":1024}}`,
				wantAPI: APIAnthropicMessages,
				wantEnv: "ANTHROPIC_API_KEY",
			},
			{
				name:    "gemini_interactions",
				body:    `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","gemini_interactions":{"request_timeout_ms":1000}}`,
				wantAPI: APIGeminiInteractions,
				wantEnv: "GEMINI_API_KEY",
			},
			{
				name:    "chat_completions via openrouter",
				body:    `{"schema_version":1,"provider":"openrouter","model":"qwen-test","api":"chat_completions","chat_completions":{"system_role":"developer"}}`,
				wantAPI: APIChatCompletions,
				wantEnv: "OPENROUTER_API_KEY",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg, _, err := loadContractLayoutModel(t, tc.body)
				if err != nil {
					t.Fatalf("WithModel error: %v", err)
				}
				if cfg.Model.API != tc.wantAPI || cfg.Model.APIKeyEnv != tc.wantEnv {
					t.Fatalf("API=%q APIKeyEnv=%q, want API=%q APIKeyEnv=%q", cfg.Model.API, cfg.Model.APIKeyEnv, tc.wantAPI, tc.wantEnv)
				}
			})
		}
	})

	t.Run("precedence error surfaced verbatim via LoadSessionConfig and WithModel", func(t *testing.T) {
		_, modelPath, err := loadContractLayoutModel(t, `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"listen":"127.0.0.1:1"},"chat_completions":{}}`)
		want := modelPath + `: chat_completions needs api chat_completions`
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	})
}
