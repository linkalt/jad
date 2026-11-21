package sessionfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// persistence.meta is optional data: a mistake in it falls back to a safe value with one
// bounded warning and never refuses the session (T-027 supersedes T-042b's config error).
func TestLoadSessionConfigPersistenceMeta(t *testing.T) {
	all := PersistenceMeta{UserTimestamp: true, TurnSettings: true, UIHints: true, ToolResults: true, MaxBytes: 4096}
	with := func(change func(*PersistenceMeta)) PersistenceMeta {
		meta := all
		change(&meta)
		return meta
	}
	notObject := "persistence.meta: it is not an object, so every flag is off; this only affects optional message metadata"
	maxBytes := "max_bytes is not a safe integer between 64 and 65536, so 4096 is used"
	cases := []struct {
		setting string
		want    PersistenceMeta
		warn    []string // substrings of the one warning; none means no warning
	}{
		{setting: `{}`, want: all},
		{setting: `{"persistence":{}}`, want: all},
		{setting: `{"persistence":{"meta":null}}`, want: all},
		{setting: `{"persistence":{"meta":{}}}`, want: all},
		{setting: `{"persistence":{"meta":{"user_timestamp":null,"turn_settings":null,"ui_hints":null,"tool_results":null,"max_bytes":null}}}`, want: all},
		{setting: `{"persistence":{"meta":{"user_timestamp":false}}}`, want: with(func(m *PersistenceMeta) { m.UserTimestamp = false })},
		{setting: `{"persistence":{"meta":{"turn_settings":false}}}`, want: with(func(m *PersistenceMeta) { m.TurnSettings = false })},
		{setting: `{"persistence":{"meta":{"ui_hints":false}}}`, want: with(func(m *PersistenceMeta) { m.UIHints = false })},
		{setting: `{"persistence":{"meta":{"tool_results":false}}}`, want: with(func(m *PersistenceMeta) { m.ToolResults = false })},
		{setting: `{"persistence":{"meta":{"user_timestamp":false,"turn_settings":false,"ui_hints":false,"tool_results":false}}}`, want: PersistenceMeta{MaxBytes: 4096}},
		{setting: `{"persistence":{"meta":{"user_timestamp":false,"turn_settings":false,"ui_hints":false}}}`, want: PersistenceMeta{ToolResults: true, MaxBytes: 4096}},
		{setting: `{"persistence":{"meta":{"user_timestamp":true,"turn_settings":true,"ui_hints":true,"tool_results":true}}}`, want: all},
		{setting: `{"persistence":{"meta":{"max_bytes":64}}}`, want: with(func(m *PersistenceMeta) { m.MaxBytes = 64 })},
		{setting: `{"persistence":{"meta":{"max_bytes":65536}}}`, want: with(func(m *PersistenceMeta) { m.MaxBytes = 65536 })},
		{setting: `{"persistence":{"meta":{"max_bytes":4096.0}}}`, want: all},
		// An invalid cap is the default, never unlimited and never the invalid value.
		{setting: `{"persistence":{"meta":{"max_bytes":63}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":65537}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":0}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":-1}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":100.5}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":1e300}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":"4096"}}}`, want: all, warn: []string{maxBytes}},
		{setting: `{"persistence":{"meta":{"max_bytes":{}}}}`, want: all, warn: []string{maxBytes}},
		// A malformed flag turns off only its own producer; valid siblings stay as configured.
		{setting: `{"persistence":{"meta":{"user_timestamp":"true"}}}`, want: with(func(m *PersistenceMeta) { m.UserTimestamp = false }), warn: []string{"user_timestamp is not a boolean, so it is off"}},
		{setting: `{"persistence":{"meta":{"user_timestamp":1}}}`, want: with(func(m *PersistenceMeta) { m.UserTimestamp = false }), warn: []string{"user_timestamp is not a boolean"}},
		{setting: `{"persistence":{"meta":{"turn_settings":"yes","ui_hints":true,"max_bytes":128}}}`, want: PersistenceMeta{UserTimestamp: true, UIHints: true, ToolResults: true, MaxBytes: 128}, warn: []string{"turn_settings is not a boolean, so it is off"}},
		{setting: `{"persistence":{"meta":{"ui_hints":[],"turn_settings":false}}}`, want: PersistenceMeta{UserTimestamp: true, ToolResults: true, MaxBytes: 4096}, warn: []string{"ui_hints is not a boolean, so it is off"}},
		{setting: `{"persistence":{"meta":{"tool_results":"false"}}}`, want: with(func(m *PersistenceMeta) { m.ToolResults = false }), warn: []string{"tool_results is not a boolean, so it is off"}},
		{setting: `{"persistence":{"meta":{"tool_results":1,"ui_hints":false}}}`, want: with(func(m *PersistenceMeta) { m.ToolResults, m.UIHints = false, false }), warn: []string{"tool_results is not a boolean, so it is off"}},
		{setting: `{"persistence":{"meta":{"user_timestamp":0,"turn_settings":true,"ui_hints":{},"max_bytes":"x","extra":1}}}`, want: PersistenceMeta{TurnSettings: true, ToolResults: true, MaxBytes: 4096}, warn: []string{"user_timestamp is not a boolean", "ui_hints is not a boolean", maxBytes, "1 unknown key(s) ignored"}},
		// An unknown key is ignored, counted and never echoed.
		{setting: `{"persistence":{"meta":{"user_timestamps":false}}}`, want: all, warn: []string{"1 unknown key(s) ignored (the keys are user_timestamp, turn_settings, ui_hints, tool_results, max_bytes)"}},
		{setting: `{"persistence":{"meta":{"secret_token_abc":"sk-hidden-value","user_timestamp":false}}}`, want: with(func(m *PersistenceMeta) { m.UserTimestamp = false }), warn: []string{"1 unknown key(s) ignored"}},
		// A value that is not an object turns every producer off; the cap stays safe.
		{setting: `{"persistence":{"meta":true}}`, want: PersistenceMeta{MaxBytes: 4096}, warn: []string{notObject}},
		{setting: `{"persistence":{"meta":false}}`, want: PersistenceMeta{MaxBytes: 4096}, warn: []string{notObject}},
		{setting: `{"persistence":{"meta":[]}}`, want: PersistenceMeta{MaxBytes: 4096}, warn: []string{notObject}},
		{setting: `{"persistence":{"meta":"user_timestamp"}}`, want: PersistenceMeta{MaxBytes: 4096}, warn: []string{notObject}},
		{setting: `{"persistence":{"meta":7}}`, want: PersistenceMeta{MaxBytes: 4096}, warn: []string{notObject}},
	}
	for _, test := range cases {
		t.Run(test.setting, func(t *testing.T) {
			config := loadPersistenceMetaConfig(t, test.setting)
			if config.Persistence.Meta != test.want {
				t.Fatalf("meta = %+v, want %+v", config.Persistence.Meta, test.want)
			}
			var warnings []string
			for _, warning := range config.Warnings {
				if strings.Contains(warning, "persistence.meta") {
					warnings = append(warnings, warning)
				}
			}
			if len(test.warn) == 0 {
				if len(warnings) != 0 {
					t.Fatalf("warnings = %q, want none", warnings)
				}
				return
			}
			if len(warnings) != 1 {
				t.Fatalf("warnings = %q, want one persistence.meta warning", warnings)
			}
			for _, want := range test.warn {
				if !strings.Contains(warnings[0], want) {
					t.Errorf("warning %q does not say %q", warnings[0], want)
				}
			}
			for _, secret := range []string{"secret_token_abc", "sk-hidden-value", "user_timestamps", "extra", `"true"`, "100.5", "1e300"} {
				if strings.Contains(warnings[0], secret) {
					t.Errorf("warning %q echoes the configured %q", warnings[0], secret)
				}
			}
		})
	}
}

// Many unknown keys and long values still give one short warning that names none of them.
func TestPersistenceMetaWarningIsBounded(t *testing.T) {
	fields := map[string]any{"user_timestamp": "no", "turn_settings": 3, "ui_hints": nil, "max_bytes": strings.Repeat("9", 5000)}
	for i := range 500 {
		fields[fmt.Sprintf("unknown_%03d_%s", i, strings.Repeat("k", 200))] = strings.Repeat("v", 1000)
	}
	raw, err := json.Marshal(map[string]any{"persistence": map[string]any{"meta": fields}})
	if err != nil {
		t.Fatal(err)
	}
	config := loadPersistenceMetaConfig(t, string(raw))
	if want := (PersistenceMeta{UIHints: true, ToolResults: true, MaxBytes: 4096}); config.Persistence.Meta != want {
		t.Fatalf("meta = %+v, want %+v", config.Persistence.Meta, want)
	}
	var warnings []string
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "persistence.meta") {
			warnings = append(warnings, warning)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "500 unknown key(s) ignored") {
		t.Fatalf("warnings = %q, want one counting 500 unknown keys", warnings)
	}
	// The path of the settings file plus fixed text: well under the size of one configured value.
	if len(warnings[0]) > 1024 || strings.Contains(warnings[0], "unknown_") || strings.Contains(warnings[0], "vvv") || strings.Contains(warnings[0], "999") {
		t.Fatalf("warning is not bounded or echoes configured text (%d bytes): %q", len(warnings[0]), warnings[0])
	}
}

// A metadata mistake never hides a real persistence error: the operative keys refuse as before,
// also next to a malformed meta.
func TestPersistenceMetaToleranceKeepsOperativeErrors(t *testing.T) {
	for _, test := range []struct{ setting, wantErr string }{
		{`{"persistence":{"durability":"sometimes","meta":true}}`, "persistence.durability must be process, turn, or strict"},
		{`{"persistence":{"max_item_bytes":0,"meta":{"unknown":1}}}`, "persistence.max_item_bytes must be a safe integer between 1 and"},
		{`{"persistence":{"response_metadata":"everything","meta":{"max_bytes":1}}}`, "persistence.response_metadata must be minimal or full"},
		{`{"persistence":{"run_error_cache_max_entries":0,"meta":{"ui_hints":"x"}}}`, "persistence.run_error_cache_max_entries must be a safe integer between 1 and"},
		{`{"persistence":true}`, "persistence must be an object"},
		{`{"persistence":[{"meta":{}}]}`, "persistence must be an object"},
	} {
		t.Run(test.setting, func(t *testing.T) {
			var settings map[string]json.RawMessage
			if err := json.Unmarshal([]byte(test.setting), &settings); err != nil {
				t.Fatal(err)
			}
			location, _ := layoutLocation(t, layouttest.Spec{RawSettings: settings})
			_, err := LoadSessionConfig(location, "", "")
			var configErr *ConfigError
			if !errors.As(err, &configErr) || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("err = %v, want a config error %q", err, test.wantErr)
			}
		})
	}
}

// The layout loader adds its own notices after the settings loader: the persistence.meta
// warning must survive next to them.
func TestPersistenceMetaWarningSurvivesLayoutNotices(t *testing.T) {
	location, _ := layoutLocation(t, layouttest.Spec{RawSettings: map[string]json.RawMessage{"persistence": json.RawMessage(`{"meta":{"max_bytes":1}}`)}})
	editJSON(t, location.File, func(m map[string]any) { m["category"] = "work" })
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatalf("LoadSessionConfig: %v", err)
	}
	if !slices.Contains(config.Warnings, legacyCategoryNote(location.File)) {
		t.Fatalf("warnings = %q, want the ignored-category note", config.Warnings)
	}
	count := 0
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "persistence.meta: max_bytes is not a safe integer") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("warnings = %q, want one persistence.meta warning next to the layout note", config.Warnings)
	}
}

func loadPersistenceMetaConfig(t *testing.T, setting string) SessionConfig {
	t.Helper()
	var settings map[string]json.RawMessage
	if err := json.Unmarshal([]byte(setting), &settings); err != nil {
		t.Fatal(err)
	}
	location, _ := layoutLocation(t, layouttest.Spec{RawSettings: settings})
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatalf("a persistence.meta mistake refused the session: %v", err)
	}
	return config
}

func TestPersistenceMetaSchemaMatchesTheLoader(t *testing.T) {
	data, err := os.ReadFile("../../../sample/schemes/settings/setting.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Persistence struct {
				Properties struct {
					Meta struct {
						Type                 string `json:"type"`
						AdditionalProperties bool   `json:"additionalProperties"`
						Properties           map[string]struct {
							Type    string          `json:"type"`
							Default json.RawMessage `json:"default"`
							Minimum *int64          `json:"minimum"`
							Maximum *int64          `json:"maximum"`
						} `json:"properties"`
					} `json:"meta"`
				} `json:"properties"`
			} `json:"persistence"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	meta := schema.Properties.Persistence.Properties.Meta
	var keys []string
	for key := range meta.Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	want := append([]string(nil), persistenceMetaKeys...)
	sort.Strings(want)
	if meta.Type != "object" || meta.AdditionalProperties || !reflect.DeepEqual(keys, want) {
		t.Fatalf("schema meta %s keys %v (additionalProperties %v), loader accepts %v", meta.Type, keys, meta.AdditionalProperties, want)
	}
	// The schema stays strict for authoring (additionalProperties false, types and bounds);
	// the loader is tolerant at run time (TestLoadSessionConfigPersistenceMeta).
	for key, def := range map[string]bool{"user_timestamp": defaultMetaUserTimestamp, "turn_settings": defaultMetaTurnSettings, "ui_hints": defaultMetaUIHints, "tool_results": defaultMetaToolResults} {
		if flag := meta.Properties[key]; flag.Type != "boolean" || string(flag.Default) != "true" || !def {
			t.Errorf("schema %s = %+v (loader default %v)", key, flag, def)
		}
	}
	maxBytes := meta.Properties["max_bytes"]
	var def int64
	if err := json.Unmarshal(maxBytes.Default, &def); err != nil || maxBytes.Type != "integer" || def != defaultMetaMaxBytes || maxBytes.Minimum == nil || *maxBytes.Minimum != minMetaMaxBytes || maxBytes.Maximum == nil || *maxBytes.Maximum != maxMetaMaxBytes {
		t.Errorf("schema max_bytes = %+v (default %s)", maxBytes, maxBytes.Default)
	}
}
