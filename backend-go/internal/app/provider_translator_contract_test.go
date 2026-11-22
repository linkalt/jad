package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
)

type contractModelFixture struct {
	fixture   layouttest.Fixture
	location  sessionfs.Location
	modelPath string
}

func newContractModelFixture(t *testing.T, modelRaw string) contractModelFixture {
	t.Helper()
	fixture := layouttest.Write(t, layouttest.Spec{ModelRaw: modelRaw})
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{
		WorkingDir:  fixture.Workspace,
		GlobalDir:   fixture.GlobalDir,
		Environment: map[string]string{},
	})
	if err != nil {
		t.Fatalf("sessionfs.Load: %v", err)
	}
	location, err := sessionfs.Resolve(loaded.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("sessionfs.Resolve: %v", err)
	}
	return contractModelFixture{
		fixture:   fixture,
		location:  location,
		modelPath: filepath.Join(fixture.GlobalDir, "models", "openai", "default.json"),
	}
}

func (f contractModelFixture) loadWith(t *testing.T, modelRaw string) sessionfs.SessionConfig {
	t.Helper()
	if err := os.WriteFile(f.modelPath, []byte(modelRaw), 0o600); err != nil {
		t.Fatalf("write model: %v", err)
	}
	cfg, err := sessionfs.LoadSessionConfig(f.location, "", "")
	if err != nil {
		t.Fatalf("LoadSessionConfig: %v", err)
	}
	resolved, err := cfg.WithModel()
	if err != nil {
		t.Fatalf("WithModel: %v", err)
	}
	return resolved
}

func TestProviderTranslatorNilHandlers(t *testing.T) {
	f := newContractModelFixture(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)

	t.Run("default omitted api returns nil", func(t *testing.T) {
		cfg := f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)
		if got := providerTranslator(cfg, nil, nil); got != nil {
			t.Fatalf("providerTranslator = %v, want nil", got)
		}
	})

	t.Run("explicit responses api returns nil", func(t *testing.T) {
		cfg := f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"responses"}`)
		if got := providerTranslator(cfg, nil, nil); got != nil {
			t.Fatalf("providerTranslator = %v, want nil", got)
		}
	})

	t.Run("unknown in-memory api returns nil", func(t *testing.T) {
		cfg := f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)
		cfg.Model.API = "unknown_protocol"
		if got := providerTranslator(cfg, nil, nil); got != nil {
			t.Fatalf("providerTranslator = %v, want nil", got)
		}
	})

	t.Run("empty in-memory api returns nil", func(t *testing.T) {
		cfg := f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)
		cfg.Model.API = ""
		if got := providerTranslator(cfg, nil, nil); got != nil {
			t.Fatalf("providerTranslator = %v, want nil", got)
		}
	})

	t.Run("valid translators return non-nil handlers", func(t *testing.T) {
		anthropicCfg := f.loadWith(t, `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages"}`)
		if got := providerTranslator(anthropicCfg, nil, nil); got == nil {
			t.Fatal("anthropic_messages returned nil handler")
		}
		chatCfg := f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions"}`)
		if got := providerTranslator(chatCfg, nil, nil); got == nil {
			t.Fatal("chat_completions returned nil handler")
		}
		geminiCfg := f.loadWith(t, `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions"}`)
		if got := providerTranslator(geminiCfg, nil, nil); got == nil {
			t.Fatal("gemini_interactions returned nil handler")
		}
	})
}

func TestProviderTranslatorExact422Bodies(t *testing.T) {
	f := newContractModelFixture(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)

	cases := []struct {
		name     string
		modelRaw string
		wantBody string
	}{
		{
			name:     "anthropic_messages invalid in-memory base_url",
			modelRaw: `{"schema_version":1,"provider":"anthropic","model":"claude-test","api":"anthropic_messages","anthropic":{"default_max_tokens":1024}}`,
			wantBody: `{"error":{"code":"invalid_model_settings","message":"anthropic: config: upstream.base_url must be an http or https URL, got \"ftp://bad.example\"","type":"invalid_request_error"}}` + "\n",
		},
		{
			name:     "chat_completions invalid in-memory base_url",
			modelRaw: `{"schema_version":1,"provider":"openai","model":"gpt-test","api":"chat_completions","chat_completions":{"system_role":"developer"}}`,
			wantBody: `{"error":{"code":"invalid_model_settings","message":"chat_completions: base_url must be an http or https URL, got \"ftp://bad.example\"","type":"invalid_request_error"}}` + "\n",
		},
		{
			name:     "gemini_interactions invalid in-memory base_url",
			modelRaw: `{"schema_version":1,"provider":"google","model":"gemini-test","api":"gemini_interactions","gemini_interactions":{"request_timeout_ms":1000}}`,
			wantBody: `{"error":{"code":"invalid_model_settings","message":"gemini_interactions: base_url must be an http or https URL","type":"invalid_request_error"}}` + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.loadWith(t, tc.modelRaw)
			cfg.Model.BaseURL = "ftp://bad.example"

			handler := providerTranslator(cfg, nil, nil)
			if handler == nil {
				t.Fatal("providerTranslator = nil, want 422 handler")
			}
			req := httptest.NewRequest(http.MethodPost, "/responses", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnprocessableEntity)
			}
			if gotType := rec.Header().Get("Content-Type"); gotType != "application/json" {
				t.Fatalf("Content-Type = %q, want %q", gotType, "application/json")
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
		})
	}
}

func TestFingerprintRunnerProtocolAndSettingsIdentity(t *testing.T) {
	f := newContractModelFixture(t, `{"schema_version":1,"provider":"openai","model":"gpt-test"}`)
	const apiKey = "fixture-key"

	t.Run("unchanged settings reuse identical key", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			modelRaw string
		}{
			{
				name:     "responses",
				modelRaw: `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY"}`,
			},
			{
				name:     "anthropic_messages",
				modelRaw: `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages","anthropic":{"default_max_tokens":1024}}`,
			},
			{
				name:     "chat_completions",
				modelRaw: `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions","chat_completions":{"system_role":"developer"}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				first := fingerprintRunner(f.loadWith(t, tc.modelRaw), apiKey)
				second := fingerprintRunner(f.loadWith(t, tc.modelRaw), apiKey)
				if first == "" {
					t.Fatal("fingerprintRunner returned empty string")
				}
				if first != second {
					t.Fatalf("reloaded identical config changed fingerprint: %q vs %q", first, second)
				}
			})
		}
	})

	t.Run("null objects match absent objects", func(t *testing.T) {
		respOmitted := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY"}`), apiKey)
		respNull := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":null,"anthropic":null,"chat_completions":null}`), apiKey)
		if respOmitted != respNull {
			t.Fatalf("responses omitted vs null differed: %q vs %q", respOmitted, respNull)
		}

		anthOmitted := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages"}`), apiKey)
		anthNull := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages","anthropic":null,"chat_completions":null}`), apiKey)
		if anthOmitted != anthNull {
			t.Fatalf("anthropic omitted vs null differed: %q vs %q", anthOmitted, anthNull)
		}

		chatOmitted := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions"}`), apiKey)
		chatNull := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions","anthropic":null,"chat_completions":null}`), apiKey)
		if chatOmitted != chatNull {
			t.Fatalf("chat_completions omitted vs null differed: %q vs %q", chatOmitted, chatNull)
		}
	})

	t.Run("changing api changes fingerprint", func(t *testing.T) {
		resp := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"responses"}`), apiKey)
		anth := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages"}`), apiKey)
		chat := fingerprintRunner(f.loadWith(t, `{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions"}`), apiKey)
		if resp == anth || resp == chat || anth == chat {
			t.Fatalf("APIs did not produce distinct fingerprints: responses=%q anthropic=%q chat=%q", resp, anth, chat)
		}
	})

	t.Run("changing anthropic settings changes fingerprint", func(t *testing.T) {
		variants := []string{
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages"}`,
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages","anthropic":{}}`,
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages","anthropic":{"default_max_tokens":1024}}`,
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"anthropic_messages","anthropic":{"default_max_tokens":2048}}`,
		}
		seen := make(map[string]int, len(variants))
		for i, raw := range variants {
			fp := fingerprintRunner(f.loadWith(t, raw), apiKey)
			if prev, dup := seen[fp]; dup {
				t.Fatalf("anthropic variants %d and %d shared fingerprint %q", prev, i, fp)
			}
			seen[fp] = i
		}
	})

	t.Run("changing chat_completions settings changes fingerprint", func(t *testing.T) {
		variants := []string{
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions"}`,
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions","chat_completions":{"system_role":"developer"}}`,
			`{"schema_version":1,"provider":"openai","model":"gpt-test","base_url":"https://example.invalid/v1","api_key_env":"FIXTURE_KEY","api":"chat_completions","chat_completions":{"system_role":"system"}}`,
		}
		seen := make(map[string]int, len(variants))
		for i, raw := range variants {
			fp := fingerprintRunner(f.loadWith(t, raw), apiKey)
			if prev, dup := seen[fp]; dup {
				t.Fatalf("chat_completions variants %d and %d shared fingerprint %q", prev, i, fp)
			}
			seen[fp] = i
		}
	})
}
