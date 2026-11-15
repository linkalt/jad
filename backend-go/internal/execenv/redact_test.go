package execenv

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactorRules(t *testing.T) {
	secret := "sk-live-secret-key-987654"
	shortSecret := "tok1"
	r := NewRedactor(secret, shortSecret)

	input := map[string]any{
		"env_file":    "/workspace/.env",
		"api_key_env": "OPENAI_API_KEY",
		"env": map[string]any{
			"OPENAI_API_KEY": secret,
			"OTHER_VAR":      "plain-value",
		},
		"headers": map[string]any{
			"Authorization": "Bearer " + secret,
			"X-Custom":      "value",
		},
		"nested": map[string]any{
			"Headers": map[string]any{
				"X-Token": "abc",
			},
			"Env": map[string]any{
				"FOO": "bar",
			},
			"url_with_userinfo": "https://user:pass@api.example.com:8443/v1?model=gpt&api_key=abc123&token=" + secret,
			"clean_url":         "https://api.example.com/v1?model=gpt",
			"exact_secret":      secret,
			"short_secret":      shortSecret,
			"embedded_secret":   "Bearer " + secret,
		},
	}

	redactedVal, err := r.Value(input)
	if err != nil {
		t.Fatalf("Value() failed: %v", err)
	}
	encoded, err := json.Marshal(redactedVal)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	text := string(encoded)

	for _, forbidden := range []string{secret, shortSecret, "user:pass", "pass@", "abc123", "plain-value"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("redacted output leaked %q: %s", forbidden, text)
		}
	}

	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if got := decoded["env_file"]; got != "/workspace/.env" {
		t.Errorf("env_file = %v, want /workspace/.env", got)
	}
	if got := decoded["api_key_env"]; got != "OPENAI_API_KEY" {
		t.Errorf("api_key_env = %v, want OPENAI_API_KEY", got)
	}

	envMap := decoded["env"].(map[string]any)
	if envMap["OPENAI_API_KEY"] != RedactedPlaceholder || envMap["OTHER_VAR"] != RedactedPlaceholder {
		t.Errorf("env map not properly redacted: %v", envMap)
	}
	headersMap := decoded["headers"].(map[string]any)
	if headersMap["Authorization"] != RedactedPlaceholder || headersMap["X-Custom"] != RedactedPlaceholder {
		t.Errorf("headers map not properly redacted: %v", headersMap)
	}

	nested := decoded["nested"].(map[string]any)
	if nested["Headers"].(map[string]any)["X-Token"] != RedactedPlaceholder {
		t.Errorf("nested Headers not redacted: %v", nested["Headers"])
	}
	if nested["Env"].(map[string]any)["FOO"] != RedactedPlaceholder {
		t.Errorf("nested Env not redacted: %v", nested["Env"])
	}
	if nested["url_with_userinfo"] != "https://api.example.com:8443/v1?model=gpt&api_key=<redacted>&token=<redacted>" {
		t.Errorf("url_with_userinfo = %v", nested["url_with_userinfo"])
	}
	if nested["clean_url"] != "https://api.example.com/v1?model=gpt" {
		t.Errorf("clean_url = %v", nested["clean_url"])
	}
	if nested["exact_secret"] != RedactedPlaceholder {
		t.Errorf("exact_secret = %v", nested["exact_secret"])
	}
	if nested["short_secret"] != RedactedPlaceholder {
		t.Errorf("short_secret = %v", nested["short_secret"])
	}
	if nested["embedded_secret"] != "Bearer <redacted>" {
		t.Errorf("embedded_secret = %v", nested["embedded_secret"])
	}
}

func TestScrubJSONSecretsPreservesToolSchemas(t *testing.T) {
	secret := "sk-secret-value-12345"
	r := NewRedactor(secret)

	toolsDoc := []byte(`{
		"tools": [
			{
				"name": "http_call",
				"inputSchema": {
					"type": "object",
					"properties": {
						"headers": {"type": "object", "description": "HTTP headers"},
						"env": {"type": "object", "description": "Environment variables"}
					}
				}
			}
		],
		"leaked": "sk-secret-value-12345"
	}`)

	scrubbed, err := r.ScrubJSONSecrets(toolsDoc)
	if err != nil {
		t.Fatalf("ScrubJSONSecrets failed: %v", err)
	}
	text := string(scrubbed)
	if strings.Contains(text, secret) {
		t.Fatalf("secret leaked in ScrubJSONSecrets: %s", text)
	}
	if !strings.Contains(text, `"description":"HTTP headers"`) {
		t.Fatalf("inputSchema headers property was corrupted: %s", text)
	}
	if !strings.Contains(text, `"description":"Environment variables"`) {
		t.Fatalf("inputSchema env property was corrupted: %s", text)
	}
}
