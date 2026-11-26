package sessionfs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// T-091: the seven tools read_image, code_context, skill, task, records, request_draft and turn_summary moved from tools.native to tools.extension. A setting or a
// toolset that still names them under native is refused with where to move them, never ignored, and the
// extension section loads with the same keys.
func TestMovedToolsNamespaceMigration(t *testing.T) {
	sections := map[string]struct {
		block   string
		loaded  func(SessionConfig) bool
		defined func(SessionConfig) bool
	}{
		"read_image": {`{"max_image_bytes":1234}`, func(c SessionConfig) bool {
			return c.ExtensionReadImage != nil && c.ExtensionReadImage.MaxImageBytes == 1234
		}, func(c SessionConfig) bool { return c.ExtensionReadImage == nil }},
		"code_context": {`{"max_entries":7}`, func(c SessionConfig) bool {
			return c.ExtensionCodeContext != nil && c.ExtensionCodeContext.MaxEntries == 7
		}, func(c SessionConfig) bool { return c.ExtensionCodeContext == nil }},
		"skill": {`{"max_bytes":2048}`, func(c SessionConfig) bool { return c.ExtensionSkill != nil && c.ExtensionSkill.MaxBytes == 2048 }, func(c SessionConfig) bool { return c.ExtensionSkill == nil }},
		"task":  {`{"max_tasks":9}`, func(c SessionConfig) bool { return c.ExtensionTask != nil && c.ExtensionTask.MaxTasks == 9 }, func(c SessionConfig) bool { return c.ExtensionTask == nil }},
		"request_draft": {`{"timeout_ms":1000}`, func(c SessionConfig) bool {
			return c.ExtensionRequestDraft != nil && c.ExtensionRequestDraft.TimeoutMS == 1000
		}, func(c SessionConfig) bool { return c.ExtensionRequestDraft == nil }},
		"turn_summary": {`{"max_turns":7}`, func(c SessionConfig) bool {
			return c.ExtensionTurnSummary != nil && c.ExtensionTurnSummary.MaxTurns == 7
		}, func(c SessionConfig) bool { return c.ExtensionTurnSummary == nil }},
		"records": {`{"max_types":9}`, func(c SessionConfig) bool { return c.ExtensionRecords != nil && c.ExtensionRecords.MaxTypes == 9 }, func(c SessionConfig) bool { return c.ExtensionRecords == nil }},
	}
	toolsSchema := compileSchema(t, "settings/setting.schema.json#/properties/tools")
	for name, section := range sections {
		t.Run(name, func(t *testing.T) {
			want := "tools.native." + name + " moved to tools.extension." + name + "; move the settings there (add " + name + " to tools.native.load_tool.lazy to load it on demand)"

			// The extension section loads from a shared toolset and from an ordinary setting.
			config, err := loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"extension":{"` + name + `":` + section.block + `}}`})
			if err != nil || !section.loaded(config) || len(config.LazyTools()) != 0 {
				t.Fatalf("extension toolset: %v, loaded %v, lazy %v", err, section.loaded(config), config.LazyTools())
			}
			config, err = loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{name: json.RawMessage(section.block)}}})
			if err != nil || !section.loaded(config) {
				t.Fatalf("extension setting: %v", err)
			}
			if config, err = loadSetting(t, nativeTools(map[string]any{})); err != nil || !section.defined(config) {
				t.Fatalf("absent = %v", err)
			}

			// The native keys are refused, in a setting and in a shared toolset.
			_, err = loadSessionSettingsFrom(Location{}, map[string]json.RawMessage{"tools": json.RawMessage(`{"native":{"` + name + `":` + section.block + `}}`)}, "setting.json", "", "", "")
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("ordinary setting = %v, want %q", err, want)
			}
			if _, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"native":{"` + name + `":` + section.block + `}}`}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("ordinary shared toolset = %v, want %q", err, want)
			}

			// The schema takes the extension node and refuses the native one.
			for _, tc := range []struct {
				raw    string
				accept bool
			}{
				{`{"extension":{"` + name + `":` + section.block + `}}`, true},
				{`{"native":{"` + name + `":` + section.block + `}}`, false},
				{`{"extension":{"` + name + `":{"nope":1}}}`, false},
			} {
				if got := schemaAccepts(t, toolsSchema, tc.raw); got != tc.accept {
					t.Errorf("schema accepts %s = %v", tc.raw, got)
				}
			}
		})
	}
}

// The names stay valid where they name a tool: tools.allow, tools.deny and a lazy entry, which is now
// possible because an extension tool can be lazy.
func TestMovedToolsNamesStayValidAndCanBeLazy(t *testing.T) {
	names := []string{"read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"}
	config, err := loadLazyTools(t, map[string]any{"allow": []any{"read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"}, "deny": []any{"skill"}},
		map[string]any{"lazy": []any{"read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(config.ProfileTools.Allow, names) || !slices.Equal(config.ProfileTools.Deny, []string{"skill"}) {
		t.Errorf("allow = %v, deny = %v", config.ProfileTools.Allow, config.ProfileTools.Deny)
	}
	if !slices.Equal(config.LazyTools(), names) {
		t.Errorf("lazy = %v, want %v", config.LazyTools(), names)
	}
	for _, name := range names {
		if err := CheckToolEntry(name); err != nil {
			t.Errorf("CheckToolEntry(%q) = %v", name, err)
		}
		if got := checkLazyEntry(name); got != nil {
			t.Errorf("checkLazyEntry(%q) = %v", name, got)
		}
	}
	toolsSchema := compileSchema(t, "settings/setting.schema.json#/properties/tools")
	if !schemaAccepts(t, toolsSchema, `{"native":{"load_tool":{"lazy":["read_image","code_context","skill","task","records","request_draft","turn_summary"]}}}`) {
		t.Error("setting schema refuses a moved tool in load_tool.lazy")
	}
	if schemaAccepts(t, toolsSchema, `{"native":{"load_tool":{"lazy":["exec"]}}}`) {
		t.Error("setting schema accepts a native tool in load_tool.lazy")
	}
}

// An own toolset tunes them under set.extension and omits them under omit.extension; set.native
// no longer names them.
func TestMovedToolsOwnToolsetRows(t *testing.T) {
	for _, name := range []string{"read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"} {
		if _, native := ownToolsetTools["native"][name]; native {
			t.Errorf("%s is still an own-toolset native row", name)
		}
		if _, extension := ownToolsetTools["extension"][name]; !extension {
			t.Errorf("%s has no own-toolset extension row", name)
		}
		if !slices.Contains(extensionToolNames, name) || slices.Contains(nativeToolNames, name) {
			t.Errorf("%s is not listed as an extension tool only", name)
		}
	}
}

// An own toolset's set refuses the native name (it is not a native tool any more) and takes the extension
// one with the tuning keys it had.
func TestMovedToolsOwnToolsetSetMovesToExtension(t *testing.T) {
	for name, key := range map[string]string{"read_image": "max_image_bytes", "code_context": "max_list_bytes", "skill": "max_bytes", "task": "list_limit", "records": "list_limit", "request_draft": "timeout_ms", "turn_summary": "default_turns"} {
		raw := `{"` + "%s" + `":{"` + name + `":{"` + key + `":1}}}`
		if _, err := parseOwnToolsetSet("own.json", json.RawMessage(strings.Replace(raw, "%s", "native", 1))); err == nil || !strings.Contains(err.Error(), "set.native."+name+" is not a native tool") {
			t.Errorf("set.native.%s = %v, want the not-a-native-tool refusal", name, err)
		}
		set, err := parseOwnToolsetSet("own.json", json.RawMessage(strings.Replace(raw, "%s", "extension", 1)))
		if err != nil || string(set["extension"][name][key]) != "1" {
			t.Errorf("set.extension.%s = %v, %v", name, set, err)
		}
	}
	// The refused keys of read_image, code_context, task and records stay refused under extension.
	for _, raw := range []string{`{"extension":{"read_image":{"paths":{}}}}`, `{"extension":{"code_context":{"storage_dir":"x"}}}`, `{"extension":{"code_context":{"max_entries":1}}}`, `{"extension":{"task":{"storage_dir":"x"}}}`, `{"extension":{"task":{"max_tasks":1}}}`, `{"extension":{"records":{"storage_dir":"x"}}}`, `{"extension":{"records":{"allowed_types":["a"]}}}`, `{"extension":{"request_draft":{"max_timeout_ms":1}}}`, `{"extension":{"request_draft":{"headless_auto_accept_timeout_ms":1}}}`, `{"extension":{"turn_summary":{"max_turns":1}}}`} {
		if _, err := parseOwnToolsetSet("own.json", json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}
