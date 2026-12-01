package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExtensionProfileSettingsDefaults(t *testing.T) {
	info, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{}`), "s.json", NativePathPolicy{})
	if err != nil || info == nil {
		t.Fatalf("profile_info: %+v, %v", info, err)
	}
	if info.ResponseMaxBytes != 16384 {
		t.Errorf("profile_info limits = %+v", info)
	}
	if len(info.Remotes) != 0 || info.HidePaths || info.AllowCrossProfileDetail {
		t.Errorf("profile_info switches = %+v", info)
	}
	action, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{}`), "s.json", NativePathPolicy{})
	if err != nil || action == nil {
		t.Errorf("profile_action = %+v, %v", action, err)
	}
}

func TestExtensionProfileInfoSettingsBounds(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"every key", `{"response_max_bytes":2048}`, true},
		{"max_entries retired", `{"max_entries":5}`, false},
		{"scan_max_entries retired", `{"scan_max_entries":10}`, false},
		{"allow_children retired", `{"allow_children":true}`, false},
		{"allow_children false retired", `{"allow_children":false}`, false},
		{"retired null", `{"max_entries":null}`, false},
		{"allow_other_sessions removed", `{"allow_other_sessions":false}`, false},
		{"allow_remote removed", `{"allow_remote":true}`, false},
		{"response_max_bytes min", `{"response_max_bytes":1024}`, true},
		{"response_max_bytes below min", `{"response_max_bytes":1023}`, false},
		{"response_max_bytes max", `{"response_max_bytes":4194304}`, true},
		{"response_max_bytes over max", `{"response_max_bytes":4194305}`, false},
		{"response_max_bytes string", `{"response_max_bytes":"big"}`, false},
		{"hide_paths is not a key", `{"hide_paths":true}`, false},
		{"allow_cross_profile_detail true", `{"allow_cross_profile_detail":true}`, true},
		{"allow_cross_profile_detail false", `{"allow_cross_profile_detail":false}`, true},
		{"allow_cross_profile_detail null", `{"allow_cross_profile_detail":null}`, true},
		{"allow_cross_profile_detail string", `{"allow_cross_profile_detail":"yes"}`, false},
		{"allow_cross_profile_detail number", `{"allow_cross_profile_detail":1}`, false},
		{"unknown", `{"nope":1}`, false},
	} {
		_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", tc.body), "s.json", NativePathPolicy{})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.name, err, tc.ok)
		}
	}
	info, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{"response_max_bytes":null}`), "s.json", NativePathPolicy{})
	if err != nil || info.ResponseMaxBytes != 16384 {
		t.Errorf("null keys keep the defaults: %+v, %v", info, err)
	}
}

// allow_cross_profile_detail is read as a boolean, off by default and when null, and its
// wrong-typed value names the key.
func TestExtensionProfileInfoAllowCrossProfileDetail(t *testing.T) {
	for body, want := range map[string]bool{`{}`: false, `{"allow_cross_profile_detail":null}`: false, `{"allow_cross_profile_detail":false}`: false, `{"allow_cross_profile_detail":true}`: true} {
		info, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", body), "s.json", NativePathPolicy{})
		if err != nil || info.AllowCrossProfileDetail != want {
			t.Errorf("%s: %+v, %v, want %v", body, info, err, want)
		}
	}
	_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{"allow_cross_profile_detail":"yes"}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_info.allow_cross_profile_detail must be a boolean") {
		t.Errorf("wrong type: %v", err)
	}
}

func TestExtensionProfileSettingsRefuseUnknownKeysNamingTheSection(t *testing.T) {
	_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_info.nope") || strings.Contains(err.Error(), "tools.native") {
		t.Errorf("profile_info: %v", err)
	}
	_, err = normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_action.nope") {
		t.Errorf("profile_action: %v", err)
	}
	// profile_action takes no keys: the listing keys belong to profile_info.
	for _, key := range []string{"max_entries", "allow_children", "response_max_bytes"} {
		if _, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{"`+key+`":1}`), "s.json", NativePathPolicy{}); err == nil {
			t.Errorf("profile_action accepted %s", key)
		}
	}
}

// An absent section is nil (the tool is off), whatever else the tools holds.
func TestExtensionProfileSettingsAreNilWhenAbsent(t *testing.T) {
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":        {},
		"no extension":    {"tools": json.RawMessage(`{"native":{}}`)},
		"null extension":  {"tools": json.RawMessage(`{"extension":null}`)},
		"other extension": {"tools": json.RawMessage(`{"extension":{"web_search":{}}}`)},
	} {
		info, err := normalizeExtensionProfileInfoSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || info != nil {
			t.Errorf("%s: profile_info = %+v, %v", name, info, err)
		}
		action, err := normalizeExtensionProfileActionSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || action != nil {
			t.Errorf("%s: profile_action = %+v, %v", name, action, err)
		}
	}
}

func TestExtensionProfileSettingsKeepTheReadPolicy(t *testing.T) {
	policy := NativePathPolicy{Paths: []NativePathRule{{Action: "deny", Path: "/x"}}}
	info, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{}`), "s.json", policy)
	if err != nil || len(info.Policy.Paths) != 1 {
		t.Fatalf("profile_info policy = %+v, %v", info, err)
	}
	action, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{}`), "s.json", policy)
	if err != nil || len(action.Policy.Paths) != 1 {
		t.Fatalf("profile_action policy = %+v, %v", action, err)
	}
}

func TestExtensionProfileLoadsThroughTheSession(t *testing.T) {
	config, err := loadSetting(t, map[string]any{"tools": map[string]any{
		"native": map[string]any{},
		"extension": map[string]any{
			"profile_info":   map[string]any{"response_max_bytes": 4096},
			"profile_action": map[string]any{},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if config.ExtensionProfileInfo == nil || config.ExtensionProfileInfo.ResponseMaxBytes != 4096 ||
		config.ExtensionProfileAction == nil {
		t.Fatalf("extension = %+v / %+v", config.ExtensionProfileInfo, config.ExtensionProfileAction)
	}
	// The sections are independent: one alone leaves the other off.
	config, err = loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_action": map[string]any{}}}})
	if err != nil || config.ExtensionProfileAction == nil || config.ExtensionProfileInfo != nil {
		t.Errorf("profile_action alone: %+v, %v", config, err)
	}
}

func TestExtensionProfileSettingsFailTheLoadWithTheSection(t *testing.T) {
	for tool, body := range map[string]map[string]any{
		"profile_info":   {"max_entries": 0},
		"profile_action": {"allow_children": true},
	} {
		_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{tool: body}}})
		if err == nil || !strings.Contains(err.Error(), "tools.extension."+tool) {
			t.Errorf("%s: load = %v", tool, err)
		}
	}
}

// The two names are extension tools only (lazy through a load_tool payload, pinned below), never native.
func TestExtensionProfileNamesAreExtensionOnly(t *testing.T) {
	for _, entry := range []string{"profile_info", "profile_action"} {
		if !slices.Contains(ExtensionToolNames(), entry) || slices.Contains(NativeToolNames(), entry) {
			t.Errorf("%s is not extension-only", entry)
		}
	}
}

func TestExtensionProfileReadersGetTheFixedHiddenPaths(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"extension":{"profile_info":{},"profile_action":{}}}`)
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "reader.json"), `{"models":["openai/default"],"toolset":["dev/read"]}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "dev/reader")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(f.global, "auth"), filepath.Join(b, ".jad"), filepath.Join(a, ".jad", "profile-own"), filepath.Join(a, ".jad", "data", "profiles")}
	shown := []string{filepath.Join(a, ".jad", "profile-own", "dev", "reader"), filepath.Join(a, ".jad", "data", "profiles", "dev", "reader")}
	for name, policy := range map[string]NativePathPolicy{"profile_info": session.ExtensionProfileInfo.Policy, "profile_action": session.ExtensionProfileAction.Policy} {
		if !slices.Equal(policy.Hidden, want) || !slices.Equal(policy.HiddenExcept, shown) {
			t.Errorf("%s hidden = %q except %q, want %q except %q", name, policy.Hidden, policy.HiddenExcept, want, shown)
		}
	}
}

// An own toolset can tune profile_info's response budget, and can not change what
// the two tools reach. The own-toolset schema (profiles/profile-toolset.schema.json) and the
// own loader take and refuse the same documents.
func TestOwnToolsetTunesTheExtensionProfileTools(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	schema := compileSchema(t, "profiles/profile-toolset.schema.json")
	wsPut(t, o.base, `{"schema_version":1,"extension":{"profile_info":{"response_max_bytes":4096},"profile_action":{}}}`)
	for _, tc := range []struct{ name, set, want string }{
		{"info empty", `{"extension":{"profile_info":{}}}`, ""},
		{"info response_max_bytes", `{"extension":{"profile_info":{"response_max_bytes":2048}}}`, ""},
		{"info allow_children", `{"extension":{"profile_info":{"allow_children":false}}}`, "set.extension.profile_info.allow_children cannot be changed by a profile's own toolset: it was removed from profile_info"},
		{"info allow_children true", `{"extension":{"profile_info":{"allow_children":true}}}`, "set.extension.profile_info.allow_children cannot be changed"},
		{"info max_entries", `{"extension":{"profile_info":{"max_entries":9}}}`, "set.extension.profile_info.max_entries cannot be changed by a profile's own toolset: it was removed from profile_info"},
		{"info scan_max_entries", `{"extension":{"profile_info":{"scan_max_entries":99}}}`, "set.extension.profile_info.scan_max_entries cannot be changed by a profile's own toolset: it was removed from profile_info"},
		{"info allow_cross_profile_detail", `{"extension":{"profile_info":{"allow_cross_profile_detail":true}}}`, "set.extension.profile_info.allow_cross_profile_detail cannot be changed by a profile's own toolset: it changes what the tool can reach"},
		{"info unknown", `{"extension":{"profile_info":{"later":1}}}`, "set.extension.profile_info.later is not one"},
		{"action unknown", `{"extension":{"profile_action":{"later":1}}}`, "set.extension.profile_action.later is not one"},
		{"edit retired", `{"extension":{"profile_edit":{}}}`, "set.extension.profile_edit was removed; " + retiredProfileEditHint},
	} {
		raw := `{"schema_version":1,"based_on":"global:coding/full","set":` + tc.set + `}`
		wsPut(t, o.own, raw)
		config, err := o.load(t, "dev/coder")
		ok := tc.want == ""
		if got := schemaAccepts(t, schema, raw); got != ok {
			t.Errorf("%s: profile-toolset.schema.json accepts = %v, want %v", tc.name, got, ok)
		}
		if ok {
			want := int64(4096)
			if tc.name == "info response_max_bytes" {
				want = 2048
			}
			if err != nil || config.ExtensionProfileInfo == nil || int64(config.ExtensionProfileInfo.ResponseMaxBytes) != want || config.ExtensionProfileAction == nil {
				t.Errorf("%s: composed = %+v, %v, want response_max_bytes %d", tc.name, config.ExtensionProfileInfo, err, want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// The schemas take and refuse the extension profile settings as the loader does.
func TestExtensionProfileSchemasAgreeWithTheLoader(t *testing.T) {
	toolset := compileSchema(t, "tools/toolset.schema.json")
	setting := compileSchema(t, "settings/setting.schema.json")
	for _, tc := range []struct {
		name, tool, config string
		ok                 bool
	}{
		{"info every key", "profile_info", `{"response_max_bytes":2048}`, true},
		{"info max_entries retired", "profile_info", `{"max_entries":5}`, false},
		{"info scan_max_entries retired", "profile_info", `{"scan_max_entries":10}`, false},
		{"info allow_children retired", "profile_info", `{"allow_children":false}`, false},
		{"info allow_remote removed", "profile_info", `{"allow_remote":true}`, false},
		{"info no keys", "profile_info", `{}`, true},
		{"info unknown", "profile_info", `{"nope":1}`, false},
		{"info hide_paths", "profile_info", `{"hide_paths":true}`, false},
		{"info response below min", "profile_info", `{"response_max_bytes":1023}`, false},
		{"info response min", "profile_info", `{"response_max_bytes":1024}`, true},
		{"info response over max", "profile_info", `{"response_max_bytes":4194305}`, false},
		{"info response max", "profile_info", `{"response_max_bytes":4194304}`, true},
		{"info response string", "profile_info", `{"response_max_bytes":"big"}`, false},
		{"action allow_other_sessions removed", "profile_action", `{"allow_other_sessions":false}`, false},
		{"action no keys", "profile_action", `{}`, true},
		{"action unknown", "profile_action", `{"nope":1}`, false},
		{"action has no allow_children", "profile_action", `{"allow_children":true}`, false},
		{"action has no max_entries", "profile_action", `{"max_entries":5}`, false},
		{"edit retired", "profile_edit", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config map[string]any
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			text := `{"extension":{"` + tc.tool + `":` + tc.config + `}}`
			if got := schemaAccepts(t, toolset, `{"schema_version":1,`+text[1:]); got != tc.ok {
				t.Errorf("toolset.schema.json accepts = %v, want %v", got, tc.ok)
			}
			if got := schemaAccepts(t, setting, `{"tools":`+text+`}`); got != tc.ok {
				t.Errorf("setting.schema.json accepts = %v, want %v", got, tc.ok)
			}
			_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{tc.tool: config}}})
			if (err == nil) != tc.ok {
				t.Errorf("loader accepts = %v, want %v (err: %v)", err == nil, tc.ok, err)
			}
		})
	}
	// A load_tool payload and plan mode's allow list take the two names.
	for _, entry := range []string{"profile_info", "profile_action"} {
		if config, err := loadLazyPayload(t, nil, entry); err != nil || !slices.Equal(config.LazyTools(), []string{entry}) {
			t.Errorf("load_tool payload %q: lazy = %v, err = %v", entry, config.LazyTools(), err)
		}
		if text := `{"plan_mode":{"allow_tools":["` + entry + `"]}}`; !schemaAccepts(t, setting, text) {
			t.Errorf("setting.schema.json plan allow %q refused", entry)
		}
	}
}

// The retired profile_info keys are refused by name with the hint, whatever their value, and are
// never read: no accepted-but-ignored branch.
func TestExtensionProfileInfoRetiredKeysAreNamed(t *testing.T) {
	for _, key := range []string{"max_entries", "scan_max_entries", "allow_children"} {
		for _, value := range []string{`1`, `true`, `false`, `null`, `"x"`} {
			_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{"response_max_bytes":2048,"`+key+`":`+value+`}`), "s.json", NativePathPolicy{})
			if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_info."+key+" was removed") || !strings.Contains(err.Error(), "remove the key") {
				t.Errorf("%s=%s: %v", key, value, err)
			}
		}
		config, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_info": map[string]any{key: false}}}})
		if err == nil || !strings.Contains(err.Error(), "profile_info."+key+" was removed") {
			t.Errorf("loader %s: %v (%+v)", key, err, config.ExtensionProfileInfo)
		}
	}
}

// profile_list takes no keys: {} turns it on, an absent section leaves it off, any key is refused naming the section.
func TestExtensionProfileListSettings(t *testing.T) {
	on, err := normalizeExtensionProfileListSettings(extensionTranscriptSection("profile_list", `{}`), "s.json")
	if err != nil || on == nil {
		t.Fatalf("profile_list {} = %+v, %v", on, err)
	}
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":        {},
		"no extension":    {"tools": json.RawMessage(`{"native":{}}`)},
		"null extension":  {"tools": json.RawMessage(`{"extension":null}`)},
		"other extension": {"tools": json.RawMessage(`{"extension":{"profile_info":{}}}`)},
	} {
		off, err := normalizeExtensionProfileListSettings(setting, "s.json")
		if err != nil || off != nil {
			t.Errorf("%s: profile_list = %+v, %v", name, off, err)
		}
	}
	for _, body := range []string{`{"nope":1}`, `{"max_entries":5}`, `{"timeout_ms":1}`, `{"allow_children":true}`, `{"remotes":["a"]}`, `{"paths":{"allow":["a"]}}`} {
		_, err := normalizeExtensionProfileListSettings(extensionTranscriptSection("profile_list", body), "s.json")
		if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_list.") {
			t.Errorf("profile_list %s: %v, want the section named", body, err)
		}
	}
	config, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_list": map[string]any{}}}})
	if err != nil || config.ExtensionProfileList == nil || config.ExtensionProfileInfo != nil {
		t.Errorf("profile_list alone: %+v, %v", config.ExtensionProfileList, err)
	}
	_, err = loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_list": map[string]any{"limit": 1}}}})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_list") {
		t.Errorf("load with a key: %v", err)
	}
}

// An own toolset can switch profile_list on through its base and cannot give it keys; the schemas
// take and refuse the same documents as the loader.
func TestProfileListOwnToolsetAndSchemasAgreeWithTheLoader(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	own := compileSchema(t, "profiles/profile-toolset.schema.json")
	toolset := compileSchema(t, "tools/toolset.schema.json")
	setting := compileSchema(t, "settings/setting.schema.json")
	wsPut(t, o.base, `{"schema_version":1,"extension":{"profile_list":{}}}`)
	for _, tc := range []struct{ name, set, want string }{
		{"empty", `{"extension":{"profile_list":{}}}`, ""},
		{"unknown", `{"extension":{"profile_list":{"later":1}}}`, "set.extension.profile_list.later is not one"},
		{"max_entries", `{"extension":{"profile_list":{"max_entries":9}}}`, "set.extension.profile_list.max_entries is not one"},
	} {
		raw := `{"schema_version":1,"based_on":"global:coding/full","set":` + tc.set + `}`
		wsPut(t, o.own, raw)
		config, err := o.load(t, "dev/coder")
		ok := tc.want == ""
		if got := schemaAccepts(t, own, raw); got != ok {
			t.Errorf("%s: profile-toolset.schema.json accepts = %v, want %v", tc.name, got, ok)
		}
		if ok {
			if err != nil || config.ExtensionProfileList == nil {
				t.Errorf("%s: composed = %+v, %v", tc.name, config.ExtensionProfileList, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want %q", tc.name, err, tc.want)
		}
	}
	for _, tc := range []struct {
		name, config string
		ok           bool
	}{
		{"no keys", `{}`, true},
		{"unknown", `{"nope":1}`, false},
		{"max_entries", `{"max_entries":5}`, false},
		{"remotes", `{"remotes":["a"]}`, false},
	} {
		text := `{"extension":{"profile_list":` + tc.config + `}}`
		if got := schemaAccepts(t, toolset, `{"schema_version":1,`+text[1:]); got != tc.ok {
			t.Errorf("%s: toolset.schema.json accepts = %v, want %v", tc.name, got, tc.ok)
		}
		if got := schemaAccepts(t, setting, `{"tools":`+text+`}`); got != tc.ok {
			t.Errorf("%s: setting.schema.json accepts = %v, want %v", tc.name, got, tc.ok)
		}
		var config map[string]any
		if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
			t.Fatal(err)
		}
		_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_list": config}}})
		if (err == nil) != tc.ok {
			t.Errorf("%s: loader accepts = %v, want %v (err: %v)", tc.name, err == nil, tc.ok, err)
		}
	}
	// A load_tool payload, plan mode's allow list and the retired name: profile_list in, transcripts out.
	for entry, want := range map[string]bool{"profile_list": true, "profile_transcript": true, "transcripts": false, "transcript": false, "exec": false} {
		if config, err := loadLazyPayload(t, nil, entry); (err == nil) != want || (want && !slices.Equal(config.LazyTools(), []string{entry})) {
			t.Errorf("load_tool payload %q: accepts = %v (lazy %v, err %v), want %v", entry, err == nil, config.LazyTools(), err, want)
		}
		if entry == "exec" {
			continue
		}
		if got := schemaAccepts(t, setting, `{"plan_mode":{"allow_tools":["`+entry+`"]}}`); got != want {
			t.Errorf("setting.schema.json plan allow %q accepts = %v, want %v", entry, got, want)
		}
	}
}

// The retired profile_edit tool (T-099) is refused by name in every config layer that can name a
// tool, with what to do instead; it is no tool name any more.
func TestRetiredProfileEditToolIsRefusedEverywhere(t *testing.T) {
	mustRefuse := func(where string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "profile_edit") || !strings.Contains(err.Error(), "was removed") || !strings.Contains(err.Error(), retiredProfileEditHint) {
			t.Errorf("%s: %v, want a removal saying %q", where, err, retiredProfileEditHint)
		}
	}
	_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_edit": map[string]any{}}}})
	mustRefuse("tools.extension.profile_edit", err)
	_, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"extension":{"profile_edit":{}}}`})
	mustRefuse("toolset extension.profile_edit", err)
	for name, body := range map[string]string{
		"omit.extension": `{"based_on":"global:coding/full","omit":{"extension":["profile_edit"]}}`,
		"set.extension":  `{"based_on":"global:coding/full","set":{"extension":{"profile_edit":{}}}}`,
	} {
		_, err = parseOwnToolset("own.json", []byte(body))
		mustRefuse("own toolset "+name, err)
	}
	for name, list := range map[string]toolEntryList{"allow": toolEntryAllow, "deny": toolEntryDeny} {
		_, err = normalizeToolEntries(json.RawMessage(`["profile_edit"]`), "tools."+name, list)
		mustRefuse("tools list "+name, err)
	}
	mustRefuse("CheckToolEntry", CheckToolEntry("profile_edit"))
	_, err = loadSetting(t, map[string]any{"plan_mode": map[string]any{"allow_tools": []any{"profile_edit"}}})
	mustRefuse("plan_mode.allow_tools", err)
	_, err = normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{"a":{"tools":["profile_edit"]}}}`), "/s/setting.json", "/w", "")
	mustRefuse("subagent tools list", err)
	_, err = normalizeToolSmithForTest(t, `{"tool_smith":{"tools":["profile_edit"]}}`)
	mustRefuse("tool_smith tools list", err)
	if slices.Contains(ExtensionToolNames(), "profile_edit") || slices.Contains(NativeToolNames(), "profile_edit") {
		t.Error("profile_edit is still a tool name")
	}
}
