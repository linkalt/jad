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
	if info.MaxEntries != 50 || info.ScanMaxEntries != 2000 || info.ResponseMaxBytes != 16384 {
		t.Errorf("profile_info limits = %+v", info)
	}
	if !info.AllowOtherSessions || !info.AllowOtherProfiles || !info.AllowChildren || info.AllowRemote || len(info.Remotes) != 0 || info.HidePaths {
		t.Errorf("profile_info switches = %+v", info)
	}
	action, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{}`), "s.json", NativePathPolicy{})
	if err != nil || action == nil || !action.AllowOtherSessions || !action.AllowOtherProfiles {
		t.Errorf("profile_action = %+v, %v", action, err)
	}
	edit, err := normalizeExtensionProfileEditSettings(extensionTranscriptSection("profile_edit", `{}`), "s.json")
	if err != nil || edit == nil {
		t.Errorf("profile_edit = %+v, %v", edit, err)
	}
}

func TestExtensionProfileInfoSettingsBounds(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"every key", `{"max_entries":5,"scan_max_entries":10,"response_max_bytes":2048,"allow_other_sessions":false,"allow_other_profiles":false,"allow_children":false}`, true},
		{"max_entries 500", `{"max_entries":500}`, true},
		{"max_entries 501", `{"max_entries":501}`, false},
		{"max_entries 0", `{"max_entries":0}`, false},
		{"scan_max_entries 50000", `{"scan_max_entries":50000}`, true},
		{"scan_max_entries 50001", `{"scan_max_entries":50001}`, false},
		{"max_entries over scan", `{"max_entries":100,"scan_max_entries":10}`, false},
		{"response_max_bytes min", `{"response_max_bytes":1024}`, true},
		{"response_max_bytes below min", `{"response_max_bytes":1023}`, false},
		{"response_max_bytes max", `{"response_max_bytes":4194304}`, true},
		{"response_max_bytes over max", `{"response_max_bytes":4194305}`, false},
		{"response_max_bytes string", `{"response_max_bytes":"big"}`, false},
		{"bad switch", `{"allow_children":"yes"}`, false},
		{"hide_paths is not a key", `{"hide_paths":true}`, false},
		{"unknown", `{"nope":1}`, false},
	} {
		_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", tc.body), "s.json", NativePathPolicy{})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.name, err, tc.ok)
		}
	}
	info, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", `{"max_entries":null,"response_max_bytes":null,"allow_children":null}`), "s.json", NativePathPolicy{})
	if err != nil || info.MaxEntries != 50 || info.ResponseMaxBytes != 16384 || !info.AllowChildren {
		t.Errorf("null keys keep the defaults: %+v, %v", info, err)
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
	// profile_action takes the two switches only: the listing keys belong to profile_info.
	for _, key := range []string{"max_entries", "allow_children", "allow_remote", "remotes", "response_max_bytes"} {
		if _, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{"`+key+`":1}`), "s.json", NativePathPolicy{}); err == nil {
			t.Errorf("profile_action accepted %s", key)
		}
	}
	if _, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", `{"allow_other_sessions":"no"}`), "s.json", NativePathPolicy{}); err == nil {
		t.Error("profile_action accepted a non-boolean switch")
	}
}

// profile_edit takes no keys in P1: {} enables it and every key, agent_paths included, is refused.
func TestExtensionProfileEditTakesNoKeys(t *testing.T) {
	for _, key := range []string{"agent_paths", "set", "max_entries", "nope"} {
		_, err := normalizeExtensionProfileEditSettings(extensionTranscriptSection("profile_edit", `{"`+key+`":[]}`), "s.json")
		if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_edit."+key+" is not supported") {
			t.Errorf("profile_edit %s: %v", key, err)
		}
	}
	if _, err := normalizeExtensionProfileEditSettings(extensionTranscriptSection("profile_edit", `null`), "s.json"); err == nil {
		t.Error("profile_edit: null accepted")
	}
	if _, err := normalizeExtensionProfileEditSettings(extensionTranscriptSection("profile_edit", `[]`), "s.json"); err == nil {
		t.Error("profile_edit: an array accepted")
	}
}

func TestExtensionProfileInfoRemoteSwitchesNameTheExtensionSection(t *testing.T) {
	normalize := func(body string) error {
		_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", body), "s.json", NativePathPolicy{})
		return err
	}
	if err := normalize(`{"allow_remote":true}`); err == nil || !strings.Contains(err.Error(), "tools.extension.profile_info.allow_remote needs remotes") {
		t.Errorf("allow_remote without remotes: %v", err)
	}
	if err := normalize(`{"remotes":["boxa"]}`); err == nil || !strings.Contains(err.Error(), "tools.extension.profile_info.remotes is set but allow_remote is not true") {
		t.Errorf("remotes without allow_remote: %v", err)
	}
	if err := normalize(`{"allow_remote":true,"remotes":["boxa"]}`); err != nil {
		t.Errorf("with both: %v", err)
	}
	if err := normalize(`{"allow_remote":true,"remotes":["bad name"]}`); err == nil {
		t.Error("a remote name with a space accepted")
	}
}

// An absent section is nil (the tool is off), whatever else the tools holds.
func TestExtensionProfileSettingsAreNilWhenAbsent(t *testing.T) {
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":        {},
		"no extension":    {"tools": json.RawMessage(`{"native":{}}`)},
		"null extension":  {"tools": json.RawMessage(`{"extension":null}`)},
		"other extension": {"tools": json.RawMessage(`{"extension":{"transcripts":{}}}`)},
		"native profile":  {"tools": json.RawMessage(`{"native":{"profile":{}}}`)},
	} {
		info, err := normalizeExtensionProfileInfoSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || info != nil {
			t.Errorf("%s: profile_info = %+v, %v", name, info, err)
		}
		action, err := normalizeExtensionProfileActionSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || action != nil {
			t.Errorf("%s: profile_action = %+v, %v", name, action, err)
		}
		edit, err := normalizeExtensionProfileEditSettings(setting, "s.json")
		if err != nil || edit != nil {
			t.Errorf("%s: profile_edit = %+v, %v", name, edit, err)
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
			"profile_info":   map[string]any{"max_entries": 7, "response_max_bytes": 4096},
			"profile_action": map[string]any{"allow_other_sessions": false},
			"profile_edit":   map[string]any{},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if config.ExtensionProfileInfo == nil || config.ExtensionProfileInfo.MaxEntries != 7 || config.ExtensionProfileInfo.ResponseMaxBytes != 4096 ||
		config.ExtensionProfileAction == nil || config.ExtensionProfileAction.AllowOtherSessions || config.ExtensionProfileEdit == nil {
		t.Fatalf("extension = %+v / %+v / %+v", config.ExtensionProfileInfo, config.ExtensionProfileAction, config.ExtensionProfileEdit)
	}
	if config.NativeProfile != nil {
		t.Errorf("native profile set by the extension sections: %+v", config.NativeProfile)
	}
	// The three sections are independent: one alone leaves the other two off.
	config, err = loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_edit": map[string]any{}}}})
	if err != nil || config.ExtensionProfileEdit == nil || config.ExtensionProfileInfo != nil || config.ExtensionProfileAction != nil {
		t.Errorf("profile_edit alone: %+v, %v", config, err)
	}
}

func TestExtensionProfileSettingsFailTheLoadWithTheSection(t *testing.T) {
	for tool, body := range map[string]map[string]any{
		"profile_info":   {"max_entries": 0},
		"profile_action": {"allow_children": true},
		"profile_edit":   {"agent_paths": []string{"x"}},
	} {
		_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{tool: body}}})
		if err == nil || !strings.Contains(err.Error(), "tools.extension."+tool) {
			t.Errorf("%s: load = %v", tool, err)
		}
	}
}

// The three names are tools.extension keys and lazy entries; the native tools are still refused.
func TestLazyEntryAcceptsTheExtensionProfileNames(t *testing.T) {
	for _, entry := range []string{"profile_info", "profile_action", "profile_edit"} {
		if err := checkLazyEntry(entry); err != nil {
			t.Errorf("checkLazyEntry(%q) = %v, want accepted", entry, err)
		}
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
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"extension":{"profile_info":{},"profile_action":{},"profile_edit":{}}}`)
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
	if session.ExtensionProfileEdit == nil {
		t.Error("profile_edit not loaded")
	}
}

func TestCheckNotesAListedBindingOfTheExtensionProfileInfo(t *testing.T) {
	k := newKeysFixture(t, `{"remote_keys":["ka"]}`, "", "")
	wsPut(t, filepath.Join(k.f.global, "tools", "coding", "x.json"), `{"extension":{"profile_info":{"allow_remote":true,"remotes":["boxa","boxb"]}}}`)
	wsPut(t, filepath.Join(k.w, ".jad", "profiles", "dev", "coder.json"), `{`+profileBase+`,"toolset":"coding/x"}`)
	report := checkKeys(t, k)
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %s", problemText(report))
	}
	want := "tools.extension.profile_info.remotes lists binding boxb, but no key in remote_keys reaches it"
	if len(report.Notes) != 1 || !strings.Contains(report.Notes[0], want) {
		t.Errorf("notes %q, want one holding %q", report.Notes, want)
	}
}

// An own toolset can tune profile_info's limits and the response budget, and can not change what
// the three tools reach.
func TestOwnToolsetTunesTheExtensionProfileTools(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"extension":{"profile_info":{"max_entries":10},"profile_action":{},"profile_edit":{}}}`)
	wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"extension":{"profile_info":{"max_entries":9,"scan_max_entries":99,"response_max_bytes":2048}}}}`)
	config, err := o.load(t, "dev/coder")
	if err != nil || config.ExtensionProfileInfo == nil || config.ExtensionProfileInfo.MaxEntries != 9 || config.ExtensionProfileInfo.ScanMaxEntries != 99 ||
		config.ExtensionProfileInfo.ResponseMaxBytes != 2048 || config.ExtensionProfileAction == nil || config.ExtensionProfileEdit == nil {
		t.Fatalf("composed = %+v, %v", config.ExtensionProfileInfo, err)
	}
	for _, tc := range []struct{ name, set, want string }{
		{"info allow_other_sessions", `{"extension":{"profile_info":{"allow_other_sessions":true}}}`, "set.extension.profile_info.allow_other_sessions cannot be changed"},
		{"info allow_other_profiles", `{"extension":{"profile_info":{"allow_other_profiles":true}}}`, "set.extension.profile_info.allow_other_profiles cannot be changed"},
		{"info allow_children", `{"extension":{"profile_info":{"allow_children":false}}}`, "set.extension.profile_info.allow_children cannot be changed"},
		{"info allow_remote", `{"extension":{"profile_info":{"allow_remote":true}}}`, "set.extension.profile_info.allow_remote cannot be changed"},
		{"info remotes", `{"extension":{"profile_info":{"remotes":["boxa"]}}}`, "set.extension.profile_info.remotes cannot be changed"},
		{"info unknown", `{"extension":{"profile_info":{"later":1}}}`, "set.extension.profile_info.later is not one"},
		{"action allow_other_sessions", `{"extension":{"profile_action":{"allow_other_sessions":true}}}`, "set.extension.profile_action.allow_other_sessions cannot be changed"},
		{"action allow_other_profiles", `{"extension":{"profile_action":{"allow_other_profiles":true}}}`, "set.extension.profile_action.allow_other_profiles cannot be changed"},
		{"action unknown", `{"extension":{"profile_action":{"later":1}}}`, "set.extension.profile_action.later is not one"},
		{"edit agent_paths", `{"extension":{"profile_edit":{"agent_paths":["x"]}}}`, "set.extension.profile_edit.agent_paths is not one"},
	} {
		wsPut(t, o.own, `{"based_on":"global:coding/full","set":`+tc.set+`}`)
		if _, err := o.load(t, "dev/coder"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// The schemas take and refuse the extension profile settings as the loader does.
func TestExtensionProfileSchemasAgreeWithTheLoader(t *testing.T) {
	toolset := compileSchema(t, "toolset.schema.json")
	setting := compileSchema(t, "setting.schema.json")
	for _, tc := range []struct {
		name, tool, config string
		ok                 bool
	}{
		{"info every key", "profile_info", `{"max_entries":5,"scan_max_entries":10,"response_max_bytes":2048,"allow_other_sessions":false,"allow_other_profiles":false,"allow_children":false}`, true},
		{"info no keys", "profile_info", `{}`, true},
		{"info unknown", "profile_info", `{"nope":1}`, false},
		{"info hide_paths", "profile_info", `{"hide_paths":true}`, false},
		{"info max_entries over cap", "profile_info", `{"max_entries":501}`, false},
		{"info zero max_entries", "profile_info", `{"max_entries":0}`, false},
		{"info scan over cap", "profile_info", `{"scan_max_entries":50001}`, false},
		{"info response below min", "profile_info", `{"response_max_bytes":1023}`, false},
		{"info response min", "profile_info", `{"response_max_bytes":1024}`, true},
		{"info response over max", "profile_info", `{"response_max_bytes":4194305}`, false},
		{"info bad switch", "profile_info", `{"allow_children":"yes"}`, false},
		{"action every key", "profile_action", `{"allow_other_sessions":false,"allow_other_profiles":false}`, true},
		{"action no keys", "profile_action", `{}`, true},
		{"action unknown", "profile_action", `{"nope":1}`, false},
		{"action has no allow_children", "profile_action", `{"allow_children":true}`, false},
		{"action has no max_entries", "profile_action", `{"max_entries":5}`, false},
		{"action bad switch", "profile_action", `{"allow_other_sessions":"yes"}`, false},
		{"edit no keys", "profile_edit", `{}`, true},
		{"edit agent_paths", "profile_edit", `{"agent_paths":["x"]}`, false},
		{"edit unknown", "profile_edit", `{"nope":1}`, false},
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
	// The lazy list and plan mode's allow list take the three names.
	for _, entry := range []string{"profile_info", "profile_action", "profile_edit"} {
		for name, text := range map[string]string{
			"lazy":       `{"tools":{"native":{"load_tool":{"lazy":["` + entry + `"]}}}}`,
			"plan allow": `{"plan_mode":{"allow_tools":["` + entry + `"]}}`,
		} {
			if !schemaAccepts(t, setting, text) {
				t.Errorf("setting.schema.json %s %q refused", name, entry)
			}
		}
	}
}
