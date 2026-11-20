package anthropicadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseEmbeddedConfigDefaultsAndValues(t *testing.T) {
	config, err := ParseEmbeddedConfig(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if config.Upstream.BaseURL != DefaultUpstreamBaseURL || config.DefaultMaxTokens != DefaultMaxTokens {
		t.Fatalf("defaults = %+v", config)
	}
	config, err = ParseEmbeddedConfig(json.RawMessage(`{"default_max_tokens":1000,"models":[{"match":"^claude-","thinking":"adaptive"}]}`), "http://gateway:8080")
	if err != nil {
		t.Fatal(err)
	}
	if config.Upstream.BaseURL != "http://gateway:8080" || config.DefaultMaxTokens != 1000 || config.ProfileFor("claude-x").Thinking != ThinkingAdaptive {
		t.Fatalf("config = %+v", config)
	}
}

func TestParseEmbeddedConfigRefusals(t *testing.T) {
	for name, raw := range map[string]string{
		"not an object":     `[]`,
		"listen":            `{"listen":"127.0.0.1:1"}`,
		"caller token":      `{"caller_token_env":"X"}`,
		"upstream base_url": `{"upstream":{"base_url":"http://x"}}`,
		"unknown key":       `{"upstreams":{}}`,
		"invalid value":     `{"default_max_tokens":0}`,
	} {
		if _, err := ParseEmbeddedConfig(json.RawMessage(raw), ""); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// The listener keys of the removed standalone command are refused by name, not as
	// unknown fields, so a model file copied from an old adapter config says why.
	for _, key := range []string{"listen", "caller_token_env"} {
		_, err := ParseEmbeddedConfig(json.RawMessage(`{"`+key+`":"x"}`), "")
		if err == nil || !strings.HasPrefix(err.Error(), key+" is not used") || !strings.Contains(err.Error(), "no listener") {
			t.Errorf("%s: error %v", key, err)
		}
	}
	// The Claude subscription sign-in was removed. Its keys are refused by name, with the way
	// out, instead of being dropped (the request would go out with the caller's credential)
	// or reported as an unknown field.
	for _, key := range []string{"credential_file", "expiry_margin_ms"} {
		_, err := ParseEmbeddedConfig(json.RawMessage(`{"upstream":{"`+key+`":"x"}}`), "")
		if err == nil || !strings.HasPrefix(err.Error(), "upstream."+key+" was removed") || strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: error %v", key, err)
		}
	}
	if _, err := ParseEmbeddedConfig(json.RawMessage(`{"upstream":{"credential_file":"~/x.json"}}`), ""); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Errorf("credential_file error does not say to use an API key: %v", err)
	}
	if _, err := ParseEmbeddedConfig(nil, "ftp://x"); err == nil || !strings.Contains(err.Error(), "base_url") {
		t.Errorf("a base URL that is not http: %v", err)
	}
}

// A model jad serves in process places no breakpoint of its own: caching is the cache
// manager's (the model's cache_profile). anthropic.cache, the old adapter switches, is refused
// by name with the way to move it, not as an unknown field.
func TestEmbeddedConfigRefusesTheMovedCacheKey(t *testing.T) {
	for _, raw := range []string{``, `null`, `{"default_max_tokens":1000}`} {
		config, err := ParseEmbeddedConfig(json.RawMessage(raw), "")
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := markedPaths(t, translateOK(t, config, cacheBody)); len(got) != 0 {
			t.Errorf("%q: marked %v without a plan", raw, got)
		}
	}
	for _, raw := range []string{`{"cache":{}}`, `{"cache":{"automatic":true}}`, `{"cache":{"tools":true,"ttl":"1h"}}`} {
		_, err := ParseEmbeddedConfig(json.RawMessage(raw), "")
		if err == nil || !strings.HasPrefix(err.Error(), "cache was removed: anthropic.cache moved to cache profiles") ||
			!strings.Contains(err.Error(), "cache_profile") || strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: error %v", raw, err)
		}
	}
}
