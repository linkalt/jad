package sessionfs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func turnSummarySetting(section string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"tools": json.RawMessage(`{"extension":{"turn_summary":` + section + `}}`)}
}

func TestNormalizeNativeTurnSummarySettingsNilWhenUnconfigured(t *testing.T) {
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":     {},
		"no native":    {"tools": json.RawMessage(`{}`)},
		"other native": {"tools": json.RawMessage(`{"extension":{"skill":{}}}`)},
	} {
		got, err := normalizeExtensionTurnSummarySettings(setting, "/s.json")
		if err != nil || got != nil {
			t.Errorf("%s: got %+v, %v; want nil, nil", name, got, err)
		}
	}
}

func TestNormalizeNativeTurnSummarySettings(t *testing.T) {
	for _, tc := range []struct {
		name, section string
		want          NativeTurnSummarySettings
	}{
		{"defaults", `{}`, NativeTurnSummarySettings{DefaultTurns: 3, MaxTurns: 20, MaxOutputBytes: 65536}},
		{"nulls are defaults", `{"default_turns":null,"max_turns":null,"max_output_bytes":null}`, NativeTurnSummarySettings{DefaultTurns: 3, MaxTurns: 20, MaxOutputBytes: 65536}},
		{"overrides", `{"default_turns":5,"max_turns":50,"max_output_bytes":2048}`, NativeTurnSummarySettings{DefaultTurns: 5, MaxTurns: 50, MaxOutputBytes: 2048}},
		{"omitted default capped to a low max", `{"max_turns":2}`, NativeTurnSummarySettings{DefaultTurns: 2, MaxTurns: 2, MaxOutputBytes: 65536}},
		{"omitted default with max 1", `{"max_turns":1}`, NativeTurnSummarySettings{DefaultTurns: 1, MaxTurns: 1, MaxOutputBytes: 65536}},
		{"default equals max", `{"default_turns":4,"max_turns":4}`, NativeTurnSummarySettings{DefaultTurns: 4, MaxTurns: 4, MaxOutputBytes: 65536}},
		{"upper bounds", `{"default_turns":1000,"max_turns":1000,"max_output_bytes":10485760}`, NativeTurnSummarySettings{DefaultTurns: 1000, MaxTurns: 1000, MaxOutputBytes: 10485760}},
		{"lower bounds", `{"default_turns":1,"max_turns":1,"max_output_bytes":1024}`, NativeTurnSummarySettings{DefaultTurns: 1, MaxTurns: 1, MaxOutputBytes: 1024}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeExtensionTurnSummarySettings(turnSummarySetting(tc.section), "/s.json")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("got %+v, want %+v", *got, tc.want)
			}
		})
	}
}

func TestNormalizeNativeTurnSummarySettingsRefusals(t *testing.T) {
	for _, tc := range []struct{ name, section, want string }{
		{"not an object", `3`, "tools.extension.turn_summary"},
		{"unknown key", `{"turns":3}`, "tools.extension.turn_summary.turns is not supported"},
		{"default zero", `{"default_turns":0}`, "tools.extension.turn_summary.default_turns must be a safe integer between 1 and 1000"},
		{"default over bound", `{"default_turns":1001}`, "tools.extension.turn_summary.default_turns must be a safe integer between 1 and 1000"},
		{"max zero", `{"max_turns":0}`, "tools.extension.turn_summary.max_turns must be a safe integer between 1 and 1000"},
		{"max over bound", `{"max_turns":1001}`, "tools.extension.turn_summary.max_turns must be a safe integer between 1 and 1000"},
		{"max text", `{"max_turns":"5"}`, "tools.extension.turn_summary.max_turns must be a safe integer"},
		{"max fraction", `{"max_turns":2.5}`, "tools.extension.turn_summary.max_turns must be a safe integer"},
		{"bytes below bound", `{"max_output_bytes":1023}`, "tools.extension.turn_summary.max_output_bytes must be a safe integer between 1024 and"},
		{"bytes over bound", `{"max_output_bytes":10485761}`, "tools.extension.turn_summary.max_output_bytes must be a safe integer between 1024 and"},
		{"default above explicit max", `{"default_turns":6,"max_turns":5}`, "tools.extension.turn_summary.default_turns (6) must not exceed tools.extension.turn_summary.max_turns (5)"},
		{"explicit default above low max", `{"default_turns":4,"max_turns":2}`, "default_turns (4) must not exceed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeExtensionTurnSummarySettings(turnSummarySetting(tc.section), "/s.json")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %+v, %v; want error containing %q", got, err, tc.want)
			}
		})
	}
}

// The tool is opt-in through tools.extension.turn_summary and reaches SessionConfig.
func TestNativeTurnSummaryLoadsIntoSessionConfig(t *testing.T) {
	config, err := loadSetting(t, extensionTools(map[string]any{"turn_summary": map[string]any{"max_turns": 7}}))
	if err != nil {
		t.Fatal(err)
	}
	want := &NativeTurnSummarySettings{DefaultTurns: 3, MaxTurns: 7, MaxOutputBytes: 65536}
	if !reflect.DeepEqual(config.ExtensionTurnSummary, want) {
		t.Fatalf("ExtensionTurnSummary = %+v, want %+v", config.ExtensionTurnSummary, want)
	}
	config, err = loadSetting(t, extensionTools(map[string]any{}))
	if err != nil || config.ExtensionTurnSummary != nil {
		t.Fatalf("unconfigured: %+v, %v; want nil", config.ExtensionTurnSummary, err)
	}
}

// turn_summary is a tool name for allow and deny lists, and the profile schema takes it.
func TestTurnSummaryIsAnAllowedToolName(t *testing.T) {
	if err := CheckToolEntry("turn_summary"); err != nil {
		t.Fatal(err)
	}
	if err := checkDenyToolEntry("turn_summary"); err != nil {
		t.Fatal(err)
	}
	profile := compileSchema(t, "profiles/profile.schema.json")
	for _, list := range []string{"allow", "deny"} {
		if !schemaAccepts(t, profile, `{"schema_version":1,"tools":{"`+list+`":["turn_summary"]}}`) {
			t.Errorf("profile.schema.json refuses turn_summary in %s", list)
		}
	}
	rule := ownToolsetTools["extension"]["turn_summary"]
	if _, tune := rule.keys["default_turns"]; !tune {
		t.Error("default_turns is not tuning")
	}
	if _, refused := rule.refused["max_turns"]; !refused {
		t.Error("max_turns is not refused")
	}
}

// extensionTools wraps tools.extension settings, with an empty native block.
func extensionTools(extension map[string]any) map[string]any {
	return map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": extension}}
}
