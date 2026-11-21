package sessionfs

import (
	"strings"
	"testing"
)

// wait_controls is the caller's opt-in (T-014 D4): off when absent or null, read as written,
// and a value that is not a boolean is refused with the key's path.
func TestProfileMessageWaitControlsSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		native string
		want   bool
	}{
		"absent":  {`{"profile_message":{}}`, false},
		"null":    {`{"profile_message":{"wait_controls":null}}`, false},
		"false":   {`{"profile_message":{"wait_controls":false}}`, false},
		"true":    {`{"profile_message":{"wait_controls":true}}`, true},
		"beside":  {`{"profile_message":{"model_choice":true,"wait_controls":true}}`, true},
		"others":  {`{"profile_message":{"model_choice":true}}`, false},
		"timeout": {`{"profile_message":{"timeout_ms":50}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := normalizeNativeProfileMessageSettings(decideSystemoneSettingsFor(tc.native), "setting.json", MessageCaller{})
			if err != nil || got == nil || got.WaitControls != tc.want {
				t.Fatalf("settings = %+v, %v; want WaitControls %v", got, err, tc.want)
			}
		})
	}
	for name, value := range map[string]string{"string": `"yes"`, "number": `1`, "array": `[]`, "object": `{}`} {
		t.Run("refused "+name, func(t *testing.T) {
			_, err := normalizeNativeProfileMessageSettings(decideSystemoneSettingsFor(`{"profile_message":{"wait_controls":`+value+`}}`), "setting.json", MessageCaller{})
			if err == nil || !strings.Contains(err.Error(), "tools.native.profile_message.wait_controls must be a boolean") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// The schema lists wait_controls with default false, accepts a boolean and refuses other values,
// as the loader does; the key is also named among the keys an own toolset may not set.
func TestProfileMessageWaitControlsSchemaMatchesTheLoader(t *testing.T) {
	if !containsString(nativeProfileMessageKeys, "wait_controls") {
		t.Fatal("wait_controls is not a key of native.profile_message")
	}
	setting := readSchemaJSON(t, "settings/setting.schema.json")
	native := setting["properties"].(map[string]any)["tools"].(map[string]any)["properties"].(map[string]any)["native"].(map[string]any)["properties"].(map[string]any)
	key := native["profile_message"].(map[string]any)["properties"].(map[string]any)["wait_controls"].(map[string]any)
	if key["type"] != "boolean" || key["default"] != false {
		t.Fatalf("schema = %v, want a boolean with default false", key)
	}
	compiled := compileSchema(t, "settings/setting.schema.json")
	for _, doc := range []string{`true`, `false`} {
		if text := `{"tools":{"native":{"profile_message":{"wait_controls":` + doc + `}}}}`; !schemaAccepts(t, compiled, text) {
			t.Errorf("setting.schema.json rejected %s", text)
		}
	}
	for _, doc := range []string{`"yes"`, `1`, `[]`} {
		if text := `{"tools":{"native":{"profile_message":{"wait_controls":` + doc + `}}}}`; schemaAccepts(t, compiled, text) {
			t.Errorf("setting.schema.json accepted %s", text)
		}
	}
	rule := ownToolsetTools["native"]["profile_message"]
	if _, tune := rule.keys["wait_controls"]; tune {
		t.Error("wait_controls is tuning in an own toolset")
	}
	if _, refused := rule.refused["wait_controls"]; !refused {
		t.Error("wait_controls is not refused by name in an own toolset")
	}
	toolset := readSchemaJSON(t, "profiles/profile-toolset.schema.json")
	set := toolset["properties"].(map[string]any)["set"].(map[string]any)["properties"].(map[string]any)["native"].(map[string]any)["properties"].(map[string]any)["profile_message"].(map[string]any)
	if description, _ := set["description"].(string); !strings.Contains(description, "wait_controls") {
		t.Error("the own toolset schema does not name wait_controls among the refused keys")
	}
}
