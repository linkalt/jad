package sessionfs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// splitProfileRefusal is the refusal of "profile" in a tool list that grants.
const splitProfileRefusal = `"profile" was split into profile_info, profile_action and profile_edit; name the ones you mean`

// tools.native.profile is refused with where each of its settings went, alone and next to another
// tool; the name is no native tool any more.
func TestNativeProfileKeyIsRefusedWithWhereItsSettingsWent(t *testing.T) {
	want := "tools.native.profile was split into tools.extension.profile_info (only response_max_bytes remains; its listing keys and allow_children are gone), tools.extension.profile_action and tools.extension.profile_edit; move the settings there (declare them in a payload toolset that tools.native.load_tool.toolset names to load them on demand)"
	for _, native := range []map[string]any{
		{"profile": map[string]any{}},
		{"exec": map[string]any{}, "profile": map[string]any{"max_entries": 5}},
	} {
		_, err := loadSetting(t, nativeTools(native))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("tools.native %v: error = %v, want %q", native, err, want)
		}
	}
	if containsString(nativeToolNames, "profile") {
		t.Fatal("profile is still a native tool name")
	}
}

// SplitToolNames is the one source of the split: profile stands for the three extension tools, each
// of them an extension tool name; every other name stands for nothing, and the list is a copy.
func TestSplitToolNamesNamesTheThreeProfileTools(t *testing.T) {
	want := []string{"profile_info", "profile_action", "profile_edit"}
	got := SplitToolNames("profile")
	if !slices.Equal(got, want) {
		t.Fatalf("SplitToolNames(profile) = %v, want %v", got, want)
	}
	for _, name := range got {
		if !containsString(extensionToolNames, name) {
			t.Errorf("%s is not an extension tool name", name)
		}
	}
	got[0] = "changed"
	if SplitToolNames("profile")[0] != "profile_info" {
		t.Fatal("SplitToolNames returned the map's own list")
	}
	for _, name := range []string{"profile_info", "profile_message", "exec", "transcripts", ""} {
		if names := SplitToolNames(name); names != nil {
			t.Errorf("SplitToolNames(%q) = %v, want nil", name, names)
		}
	}
}

// A deny list keeps "profile" as written: it denies the three tools it was split into. A profile's
// tools.deny and an agent's deny take it.
func TestDenyListsKeepTheSplitProfileName(t *testing.T) {
	settings, err := normalizeProfileTools(json.RawMessage(`{"deny":["exec","profile"]}`), "paths.profiles.dev")
	if err != nil || !slices.Equal(settings.Deny, []string{"exec", "profile"}) {
		t.Fatalf("profile tools.deny = %+v, %v", settings, err)
	}
	subagent, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{"a":{"tools":{"deny":["profile"]}}}}`), "/s/setting.json", "/w", "")
	if err != nil || subagent == nil || len(subagent.Agents) != 1 || !slices.Equal(subagent.Agents[0].DenyTools, []string{"profile"}) {
		t.Fatalf("agent deny = %+v, %v", subagent, err)
	}
	// Through the loader: a profile whose tools.deny names profile loads.
	spec := layouttest.Spec{
		Native: map[string]any{"exec": map[string]any{}},
		Profiles: map[string]map[string]any{"dev/coder": {
			"models": []string{"openai/default"}, "model_default": "openai/default", "tools": map[string]any{"deny": []string{"profile"}},
		}},
	}
	if _, err := loadLayoutSpec(t, spec); err != nil {
		t.Fatalf("profile tools.deny with profile: %v", err)
	}
}

// Every list that grants refuses "profile" with the split, so the deny alias can never widen what a
// list allows: a profile's allow, an agent's allow (array and object), plan_mode.allow_tools,
// load_tool's lazy list, tool_smith's tools, a hook's match, and a run's or a command's tools
// (CheckToolEntry).
func TestListsThatGrantRefuseTheSplitProfileName(t *testing.T) {
	if _, err := normalizeProfileTools(json.RawMessage(`{"allow":["exec","profile"]}`), "paths.profiles.dev"); err == nil || !strings.Contains(err.Error(), "paths.profiles.dev.tools.allow[1] "+splitProfileRefusal) {
		t.Errorf("profile tools.allow: error = %v", err)
	}
	for setting, want := range map[string]string{
		`{"agents":{"a":{"tools":["exec","profile"]}}}`:                       `tools[1] ` + splitProfileRefusal,
		`{"agents":{"a":{"tools":{"allow":["profile"]}}}}`:                    `tools.allow[0] ` + splitProfileRefusal,
		`{"agents":{"a":{"tools":{"allow":["profile"],"deny":["profile"]}}}}`: `tools.allow[0] ` + splitProfileRefusal,
	} {
		if _, err := normalizeNativeSubagentSettings(subagentSettingsFor(setting), "/s/setting.json", "/w", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("agent %s: error = %v, want %q", setting, err, want)
		}
	}
	for name, extra := range map[string]map[string]any{
		"plan_mode.allow_tools": {"plan_mode": map[string]any{"allow_tools": []string{"task", "profile"}}},
		"hook match":            {"hooks": map[string]any{"pre_tool": []any{map[string]any{"name": "a", "argv": []any{"a"}, "match": "profile"}}}},
	} {
		if _, err := loadSetting(t, extra); err == nil || !strings.Contains(err.Error(), splitProfileRefusal) {
			t.Errorf("%s: error = %v, want %q", name, err, splitProfileRefusal)
		}
	}
	// A load_tool payload declares extension tools, so the split name is not one: it is an unknown key there.
	if _, err := loadLazyPayload(t, nil, "read_image", "profile"); err == nil || !strings.Contains(err.Error(), "tools.extension.profile is not supported") {
		t.Errorf("load_tool payload naming profile: error = %v, want the unsupported extension refusal", err)
	}
	if _, err := normalizeToolSmithForTest(t, `{"tool_smith":{"tools":["read_image","profile"]}}`); err == nil || !strings.Contains(err.Error(), `[1] `+splitProfileRefusal) {
		t.Errorf("tool_smith tools: error = %v", err)
	}
	if err := CheckToolEntry("profile"); err == nil || err.Error() != splitProfileRefusal {
		t.Errorf("CheckToolEntry(profile) = %v, want %q", err, splitProfileRefusal)
	}
	// Through the loader: a profile whose tools.allow still names profile.
	spec := layouttest.Spec{
		Native: map[string]any{"exec": map[string]any{}},
		Profiles: map[string]map[string]any{"dev/coder": {
			"models": []string{"openai/default"}, "model_default": "openai/default", "tools": map[string]any{"allow": []string{"exec", "profile"}},
		}},
	}
	if _, err := loadLayoutSpec(t, spec); err == nil || !strings.Contains(err.Error(), splitProfileRefusal) {
		t.Fatalf("profile tools.allow with profile: error = %v", err)
	}
}

// The three new names pass every list, and a hook may match one of them.
func TestTheSplitToolNamesPassEveryList(t *testing.T) {
	for _, name := range SplitToolNames("profile") {
		if err := CheckToolEntry(name); err != nil {
			t.Errorf("CheckToolEntry(%s) = %v", name, err)
		}
		if err := checkDenyToolEntry(name); err != nil {
			t.Errorf("checkDenyToolEntry(%s) = %v", name, err)
		}
		if _, err := normalizeToolSmithForTest(t, `{"tool_smith":{"tools":["`+name+`"]}}`); err != nil {
			t.Errorf("tool_smith tools %s: %v", name, err)
		}
		if _, err := loadSetting(t, map[string]any{"hooks": map[string]any{"pre_tool": []any{map[string]any{"name": "a", "argv": []any{"a"}, "match": name}}}}); err != nil {
			t.Errorf("hook match %s: %v", name, err)
		}
	}
}
