package sessionfs

import (
	"testing"
)

// The schema lists queue_recovery with its three values and default redispatch, accepts each of
// them and null and refuses anything else, as the loader does; an own toolset may not set it.
func TestProfileMessageQueueRecoverySchemaMatchesTheLoader(t *testing.T) {
	setting := readSchemaJSON(t, "settings/setting.schema.json")
	native := setting["properties"].(map[string]any)["tools"].(map[string]any)["properties"].(map[string]any)["native"].(map[string]any)["properties"].(map[string]any)
	key := native["profile_message"].(map[string]any)["properties"].(map[string]any)["queue_recovery"].(map[string]any)
	if key["default"] != ProfileMessageQueueRecoveryRedispatch {
		t.Fatalf("schema default = %v, want %s", key["default"], ProfileMessageQueueRecoveryRedispatch)
	}
	compiled := compileSchema(t, "settings/setting.schema.json")
	for _, doc := range []string{`"redispatch"`, `"mark_recoverable"`, `"off"`, `null`} {
		text := `{"tools":{"native":{"profile_message":{"queue_recovery":` + doc + `}}}}`
		if !schemaAccepts(t, compiled, text) {
			t.Errorf("setting.schema.json rejected %s", text)
		}
		if _, err := normalizeNativeProfileMessageSettings(decideSystemoneSettingsFor(`{"profile_message":{"queue_recovery":`+doc+`}}`), "setting.json", MessageCaller{}); err != nil {
			t.Errorf("the loader refused %s: %v", doc, err)
		}
	}
	for _, doc := range []string{`"replay"`, `"Off"`, `""`, `true`, `1`, `[]`} {
		text := `{"tools":{"native":{"profile_message":{"queue_recovery":` + doc + `}}}}`
		if schemaAccepts(t, compiled, text) {
			t.Errorf("setting.schema.json accepted %s", text)
		}
		if _, err := normalizeNativeProfileMessageSettings(decideSystemoneSettingsFor(`{"profile_message":{"queue_recovery":`+doc+`}}`), "setting.json", MessageCaller{}); err == nil {
			t.Errorf("the loader accepted %s", doc)
		}
	}
	rule := ownToolsetTools["native"]["profile_message"]
	if _, tune := rule.keys["queue_recovery"]; tune {
		t.Error("queue_recovery is tuning in an own toolset")
	}
	if _, refused := rule.refused["queue_recovery"]; !refused {
		t.Error("queue_recovery is not refused by name in an own toolset")
	}
}
