package providerprotocol

import (
	"encoding/json"
	"testing"
)

func TestRawCacheControlHook(t *testing.T) {
	for _, descriptor := range Descriptors() {
		if (descriptor.RawCacheControl != nil) != (descriptor.API == AnthropicMessages) {
			t.Errorf("%s: RawCacheControl set = %t", descriptor.API, descriptor.RawCacheControl != nil)
		}
	}
	descriptor, ok := Lookup(AnthropicMessages)
	if !ok {
		t.Fatal("anthropic_messages is not registered")
	}
	settings := json.RawMessage(`{"models":[
	  {"match":"^claude-raw","extra_body":{"cache_control":{"type":"ephemeral","ttl":"1h"}}},
	  {"match":"^claude-plain"}]}`)
	for _, test := range []struct {
		name     string
		settings json.RawMessage
		model    string
		want     bool
	}{
		{"profile with cache_control", settings, "claude-raw-1", true},
		{"profile without", settings, "claude-plain", false},
		{"default profile", settings, "other", false},
		{"absent settings", nil, "claude-raw-1", false},
		{"null settings", json.RawMessage(`null`), "claude-raw-1", false},
		{"invalid settings", json.RawMessage(`{"bogus":1}`), "claude-raw-1", false},
	} {
		if got := descriptor.RawCacheControl(test.settings, "", test.model); got != test.want {
			t.Errorf("%s: %t, want %t", test.name, got, test.want)
		}
	}
	if responses, _ := Lookup(Responses); responses.RawCacheControl != nil {
		t.Error("responses has no raw cache_control hook")
	}
}
