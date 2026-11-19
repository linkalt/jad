package sessionfs

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// loadWithLayoutTools loads a workspace session whose layer (global or workspace defaults,
// session settings, profile settings) carries settings tools = toolsJSON, returning the
// first error of the load or the session compose.
func loadWithLayoutTools(t *testing.T, layer, toolsJSON string) error {
	t.Helper()
	f := newWSFixture(t)
	global, workspace := `{}`, `{"schema_version":2}`
	session, profile := `{"schema_version":1}`, `{"models":["openai/default"],"model_default":"openai/default"}`
	switch layer {
	case "global defaults":
		global = `{"defaults":{"tools":` + toolsJSON + `}}`
	case "workspace defaults":
		workspace = `{"schema_version":2,"defaults":{"tools":` + toolsJSON + `}}`
	case "session settings":
		session = `{"schema_version":1,"settings":{"tools":` + toolsJSON + `}}`
	case "profile settings":
		profile = `{"models":["openai/default"],"model_default":"openai/default","settings":{"tools":` + toolsJSON + `}}`
	default:
		t.Fatalf("unknown layer %q", layer)
	}
	f.globalJSON(t, global)
	w := f.workspace(t, "proj", workspace)
	wsPut(t, filepath.Join(w, ".jad", "sessions", "s1.json"), session)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), profile)
	config, err := f.load(w)
	if err != nil {
		return err
	}
	_, err = wsSession(t, config, "s1", "")
	return err
}

func TestLayoutSettingsRefuseTheRemovedToolsResultFormatOnEveryLayer(t *testing.T) {
	const migration = "tools.result_format was removed; v2 is now the only tool result format, so delete tools.result_format from settings"
	for _, layer := range []string{"global defaults", "workspace defaults", "session settings", "profile settings"} {
		for _, tc := range []struct {
			name      string
			toolsJSON string
			wantSub   string
		}{
			{name: "result_format v1", toolsJSON: `{"result_format":"v1"}`, wantSub: migration},
			{name: "result_format v2", toolsJSON: `{"result_format":"v2"}`, wantSub: migration},
			{name: "result_format null", toolsJSON: `{"result_format":null}`, wantSub: migration},
			{name: "result_format with native", toolsJSON: `{"native":{},"result_format":"v2"}`, wantSub: migration},
			{name: "native", toolsJSON: `{"native":{}}`, wantSub: "settings may not carry tools.native; configure tools in a toolset file"},
			{name: "extension", toolsJSON: `{"extension":{}}`, wantSub: "settings may not carry tools.extension; configure tools in a toolset file"},
			{name: "mcp", toolsJSON: `{"mcp":{}}`, wantSub: "settings may not carry tools.mcp; configure tools in a toolset file"},
			{name: "empty object", toolsJSON: `{}`, wantSub: "settings may not carry tools (tools.result_format was removed); configure tools in a toolset file"},
			{name: "unknown key", toolsJSON: `{"extra":"x"}`, wantSub: "settings may not carry tools (tools.result_format was removed)"},
			{name: "string", toolsJSON: `"v2"`, wantSub: "settings may not carry tools (tools.result_format was removed)"},
			{name: "null", toolsJSON: `null`, wantSub: "settings may not carry tools (tools.result_format was removed)"},
		} {
			t.Run(layer+"/"+tc.name, func(t *testing.T) {
				err := loadWithLayoutTools(t, layer, tc.toolsJSON)
				var cfgErr *ConfigError
				if !errors.As(err, &cfgErr) {
					t.Fatalf("expected ConfigError, got %T: %v", err, err)
				}
				if !strings.Contains(cfgErr.Message, tc.wantSub) {
					t.Fatalf("error = %q, want substring %q", cfgErr.Message, tc.wantSub)
				}
			})
		}
	}
}

func TestLayoutSettingsWithoutToolsKeepToolsetsAndOmitEffectiveTools(t *testing.T) {
	layout, location, _ := sampleLayout(t)
	cfg, err := LoadLayoutSessionConfig(location, layout, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NativeExec == nil {
		t.Fatal("expected NativeExec from the sample toolset")
	}
	view, err := ReadProfileConfig(cfg, ProfileRun{})
	if err != nil {
		t.Fatal(err)
	}
	if _, hasTools := view.Effective["tools"]; hasTools {
		t.Fatalf("Effective[tools] = %s, want absent: tools come from toolset files, not settings", view.Effective["tools"])
	}
}

func TestLegacySettingJSONRejectsToolsResultFormat(t *testing.T) {
	err := validateToolSettingsShape(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"result_format":"v2"}`),
	}, "setting.json")
	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) || !strings.Contains(cfgErr.Message, "result_format") {
		t.Fatalf("expected ConfigError naming result_format, got %v", err)
	}
}
