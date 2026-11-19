package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestToolsResultFormatCatalogLayoutValuesAndValidation(t *testing.T) {
	t.Run("default when unset", func(t *testing.T) {
		layout, location, _ := sampleLayout(t)
		cfg, err := LoadLayoutSessionConfig(location, layout, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ToolsResultFormat != ToolsResultFormatV2 {
			t.Fatalf("ToolsResultFormat = %q, want %q", cfg.ToolsResultFormat, ToolsResultFormatV2)
		}
		view, err := ReadProfileConfig(cfg, ProfileRun{})
		if err != nil {
			t.Fatal(err)
		}
		if _, hasTools := view.Effective["tools"]; hasTools {
			t.Fatalf("Effective[tools] should be absent when unset, got %s", view.Effective["tools"])
		}
	})

	for _, tc := range []struct {
		name          string
		toolsJSON     string
		wantFormat    string
		wantEffective string
	}{
		{name: "v1", toolsJSON: `{"result_format":"v1"}`, wantFormat: ToolsResultFormatV1, wantEffective: `{"result_format":"v1"}`},
		{name: "v2", toolsJSON: `{"result_format":"v2"}`, wantFormat: ToolsResultFormatV2, wantEffective: `{"result_format":"v2"}`},
		{name: "null result_format", toolsJSON: `{"result_format":null}`, wantFormat: ToolsResultFormatV2},
		{name: "empty tools object", toolsJSON: `{}`, wantFormat: ToolsResultFormatV2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layout, location, _ := sampleLayout(t)
			editJSON(t, location.File, func(m map[string]any) {
				settings, _ := m["settings"].(map[string]any)
				if settings == nil {
					settings = map[string]any{}
				}
				var val any
				if err := json.Unmarshal([]byte(tc.toolsJSON), &val); err != nil {
					t.Fatal(err)
				}
				settings["tools"] = val
				m["settings"] = settings
			})
			cfg, err := LoadLayoutSessionConfig(location, layout, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ToolsResultFormat != tc.wantFormat {
				t.Fatalf("ToolsResultFormat = %q, want %q", cfg.ToolsResultFormat, tc.wantFormat)
			}
			// Sample profile uses toolsets (e.g., bash/native tools); verify they are still loaded.
			if cfg.NativeExec == nil {
				t.Fatal("expected NativeExec from toolset to remain loaded when settings.tools is set")
			}
			view, err := ReadProfileConfig(cfg, ProfileRun{})
			if err != nil {
				t.Fatal(err)
			}
			gotEffective, hasTools := view.Effective["tools"]
			if tc.wantEffective == "" {
				if hasTools {
					t.Fatalf("Effective[tools] = %s, want absent", gotEffective)
				}
			} else {
				if !hasTools || !sameJSON(gotEffective, json.RawMessage(tc.wantEffective)) {
					t.Fatalf("Effective[tools] = %s (present=%v), want %s", gotEffective, hasTools, tc.wantEffective)
				}
			}
		})
	}

	for _, tc := range []struct {
		name      string
		toolsJSON string
		wantSub   string
	}{
		{name: "invalid string", toolsJSON: `{"result_format":"v3"}`, wantSub: "tools.result_format"},
		{name: "wrong type for result_format", toolsJSON: `{"result_format":2}`, wantSub: "tools.result_format"},
		{name: "non-object tools string", toolsJSON: `"v2"`, wantSub: "tools must be an object"},
		{name: "non-object tools null", toolsJSON: `null`, wantSub: "tools must be an object"},
		{name: "unknown key", toolsJSON: `{"extra":"x"}`, wantSub: "tools.extra"},
		{name: "refuse native in settings", toolsJSON: `{"native":{}}`, wantSub: "settings may not carry tools.native; configure tools in a toolset file"},
		{name: "refuse extension in settings", toolsJSON: `{"extension":{}}`, wantSub: "settings may not carry tools.extension; configure tools in a toolset file"},
		{name: "refuse mcp in settings", toolsJSON: `{"mcp":{}}`, wantSub: "settings may not carry tools.mcp; configure tools in a toolset file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layout, location, _ := sampleLayout(t)
			editJSON(t, location.File, func(m map[string]any) {
				settings, _ := m["settings"].(map[string]any)
				if settings == nil {
					settings = map[string]any{}
				}
				var val any
				if err := json.Unmarshal([]byte(tc.toolsJSON), &val); err != nil {
					t.Fatal(err)
				}
				settings["tools"] = val
				m["settings"] = settings
			})
			_, err := LoadLayoutSessionConfig(location, layout, "", "")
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

func TestToolsResultFormatLayerInheritanceAndSubagentDerivation(t *testing.T) {
	f := newWSFixture(t)
	f.globalJSON(t, `{"defaults":{"tools":{"result_format":"v2"}}}`)
	w := f.workspace(t, "proj", `{"defaults":{"tools":{"result_format":"v1"}}}`)
	wsPut(t, filepath.Join(w, ".jad", "tools", "core", "base.json"), `{"native":{"exec":{},"async":{},"subagent":{"agents":{"helper":{"description":"helper","toolset":["core/agent_only"]}}}}}`)
	wsPut(t, filepath.Join(w, ".jad", "tools", "core", "agent_only.json"), `{"native":{"exec":{}}}`)
	wsPut(t, filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1,"settings":{"tools":{"result_format":"v2"}}}`)
	wsPut(t, filepath.Join(w, ".jad", "sessions", "s2.json"), `{"schema_version":1,"settings":{"tools":{"result_format":null}}}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{"models":["openai/default"],"toolset":["core/base"]}`)

	config := wsMustLoad(t, f, w)

	// s1: global(v2) -> workspace(v1) -> session(v2) => v2, including derived agent toolset.
	s1, err := wsSession(t, config, "s1", "")
	if err != nil {
		t.Fatal(err)
	}
	if s1.ToolsResultFormat != ToolsResultFormatV2 {
		t.Fatalf("s1 ToolsResultFormat = %q, want v2", s1.ToolsResultFormat)
	}
	if s1.NativeExec == nil {
		t.Fatal("s1 expected NativeExec from toolset")
	}
	derived, ok := s1.AgentToolsets["core/agent_only"]
	if !ok {
		t.Fatalf("s1 missing derived agent toolset; keys=%v", s1.AgentToolsets)
	}
	if derived.ToolsResultFormat != ToolsResultFormatV2 {
		t.Fatalf("derived.ToolsResultFormat = %q, want v2", derived.ToolsResultFormat)
	}
	view1, err := ReadProfileConfig(s1, ProfileRun{})
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(view1.Effective["tools"], json.RawMessage(`{"result_format":"v2"}`)) {
		t.Fatalf("s1 Effective[tools] = %s", view1.Effective["tools"])
	}
	wantSetBy := []string{SettingLayerSession}
	if !slices.Equal(view1.SetBy["tools.result_format"], wantSetBy) {
		t.Fatalf("s1 SetBy[tools.result_format] = %v, want %v", view1.SetBy["tools.result_format"], wantSetBy)
	}

	// s2: session sets tools.result_format: null => resets to default (v2), Effective[tools] absent.
	s2, err := wsSession(t, config, "s2", "")
	if err != nil {
		t.Fatal(err)
	}
	if s2.ToolsResultFormat != DefaultToolsResultFormat {
		t.Fatalf("s2 ToolsResultFormat = %q, want %q", s2.ToolsResultFormat, DefaultToolsResultFormat)
	}
	view2, err := ReadProfileConfig(s2, ProfileRun{})
	if err != nil {
		t.Fatal(err)
	}
	if _, hasTools := view2.Effective["tools"]; hasTools {
		t.Fatalf("s2 Effective[tools] = %s, want absent when null", view2.Effective["tools"])
	}
}

func TestLegacySettingJSONRejectsToolsResultFormatAndLeavesFieldEmpty(t *testing.T) {
	// Legacy validateToolSettingsShape still rejects tools.result_format.
	err := validateToolSettingsShape(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"result_format":"v2"}`),
	}, "setting.json")
	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) || !strings.Contains(cfgErr.Message, "result_format") {
		t.Fatalf("expected ConfigError naming result_format, got %v", err)
	}

	// Legacy loadSessionSettingsFrom without tools.result_format leaves SessionConfig.ToolsResultFormat empty.
	dir := t.TempDir()
	settingPath := filepath.Join(dir, "setting.json")
	modelPath := filepath.Join(dir, "model.json")
	if err := os.WriteFile(modelPath, []byte(`{"api":"responses","name":"gpt-4o","url":"https://example.com/v1/responses"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	pathsRaw, _ := json.Marshal(map[string]any{
		"active_profile": "p",
		"profiles": map[string]any{
			"p": map[string]any{
				"messages":     filepath.Join(dir, "messages.jsonl"),
				"staging":      filepath.Join(dir, "staging"),
				"tool_storage": filepath.Join(dir, "tools"),
				"models":       []string{modelPath},
			},
		},
	})
	cfg, err := loadSessionSettingsFrom(
		Location{Reference: settingPath, File: settingPath},
		map[string]json.RawMessage{
			"schema_version": json.RawMessage("1"),
			"cwd":            json.RawMessage(jsonString(dir)),
			"tools":          json.RawMessage(`{"native":{}}`),
			"paths":          pathsRaw,
		},
		settingPath, dir, "", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ToolsResultFormat != "" {
		t.Fatalf("legacy ToolsResultFormat = %q, want empty", cfg.ToolsResultFormat)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
