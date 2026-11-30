package sessionfs

import (
	"encoding/json"
	"strings"
	"testing"
)

// WS-01: server.allow_insecure_tcp is a boolean, false unless the operator writes true; a string,
// a number, a list or an object is refused by name, and null is the default.
func TestServerAllowInsecureTCPIsABoolean(t *testing.T) {
	load := func(body string) (ServerSettings, error) {
		return normalizeServerSettings(json.RawMessage(body), "setting.json", t.TempDir())
	}
	got, err := load(`{}`)
	if err != nil || got.AllowInsecureTCP {
		t.Fatalf("default: %+v %v", got.AllowInsecureTCP, err)
	}
	for body, want := range map[string]bool{
		`{"allow_insecure_tcp":true}`:  true,
		`{"allow_insecure_tcp":false}`: false,
		`{"allow_insecure_tcp":null}`:  false,
	} {
		got, err := load(body)
		if err != nil || got.AllowInsecureTCP != want {
			t.Errorf("%s: %v %v, want %v", body, got.AllowInsecureTCP, err, want)
		}
	}
	for _, value := range []string{`"true"`, `1`, `0`, `[]`, `{}`} {
		_, err := load(`{"allow_insecure_tcp":` + value + `}`)
		if err == nil || !strings.Contains(err.Error(), "server.allow_insecure_tcp must be a boolean") {
			t.Errorf("value %s: %v", value, err)
		}
	}
	// It is independent of the remote API's opt-in.
	got, err = load(`{"remote_api":{"enabled":true,"tokens_file":"t.json","allow_insecure_tcp":true}}`)
	if err != nil || got.AllowInsecureTCP || !got.RemoteAPI.AllowInsecureTCP {
		t.Errorf("remote opt-in alone: admin=%v remote=%v %v", got.AllowInsecureTCP, got.RemoteAPI.AllowInsecureTCP, err)
	}
}

// The schema describes server.allow_insecure_tcp as a boolean defaulting to false, and
// global.schema.json reaches it through its server reference.
func TestServerAllowInsecureTCPSchemaAgreesWithTheLoader(t *testing.T) {
	property := compileSchema(t, "settings/root-setting.schema.json#/properties/server/properties/allow_insecure_tcp")
	for raw, accept := range map[string]bool{"true": true, "false": true, `"yes"`: false, "1": false} {
		if got := schemaAccepts(t, property, raw); got != accept {
			t.Errorf("schema accepts %s = %v, want %v", raw, got, accept)
		}
	}
	global := compileSchema(t, "settings/global.schema.json")
	for text, want := range map[string]bool{
		`{"schema_version":2,"server":{"allow_insecure_tcp":true}}`:  true,
		`{"schema_version":2,"server":{"allow_insecure_tcp":"yes"}}`: false,
	} {
		if got := schemaAccepts(t, global, text); got != want {
			t.Errorf("%s: schema accepts = %v, want %v", text, got, want)
		}
	}
}
