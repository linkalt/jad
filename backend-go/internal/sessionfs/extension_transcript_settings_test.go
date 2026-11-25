package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func extensionTranscriptSection(tool, body string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"tools": json.RawMessage(`{"extension":{"` + tool + `":` + body + `}}`)}
}

// The extension defaults, spot-checked against the constants.
func TestExtensionTranscriptSettingsDefaults(t *testing.T) {
	many, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{}`), "s.json", NativePathPolicy{})
	if err != nil || many == nil {
		t.Fatalf("transcripts: %+v, %v", many, err)
	}
	if many.MaxEntries != 50 || many.ScanMaxEntries != 2000 || many.TimeoutMs != 30000 || !many.AllowChildren || len(many.Remotes) != 0 || many.HidePaths {
		t.Errorf("transcripts = %+v", many)
	}
}

func TestExtensionTranscriptSettingsRefuseUnknownKeysNamingTheExtensionSection(t *testing.T) {
	_, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.transcripts.nope") || strings.Contains(err.Error(), "tools.native") {
		t.Errorf("transcripts: %v", err)
	}
}

// An absent section is nil: the tool is off, and a tools.native key of the same name is not read.
func TestExtensionTranscriptSettingsAreNilWhenAbsent(t *testing.T) {
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":              {},
		"no extension":          {"tools": json.RawMessage(`{"native":{}}`)},
		"null extension":        {"tools": json.RawMessage(`{"extension":null}`)},
		"other extension":       {"tools": json.RawMessage(`{"extension":{"web_search":{"provider":"brave"}}}`)},
		"native sections only":  {"tools": json.RawMessage(`{"native":{"transcripts":{}}}`)},
		"native next to others": {"tools": json.RawMessage(`{"native":{"exec":{}},"extension":{"decide_systemone":{}}}`)},
	} {
		many, err := normalizeExtensionTranscriptsSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || many != nil {
			t.Errorf("%s: transcripts = %+v, %v", name, many, err)
		}
	}
}

func TestExtensionTranscriptSettingsKeepTheReadPolicy(t *testing.T) {
	policy := NativePathPolicy{Paths: []NativePathRule{{Action: "deny", Path: "/x"}}}
	many, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{}`), "s.json", policy)
	if err != nil || len(many.Policy.Paths) != 1 {
		t.Fatalf("transcripts policy = %+v, %v", many, err)
	}
}

// transcript and transcripts are accepted as lazy entries (extension tools); the native tools and
// load_tool are still refused.
func TestLazyEntryAcceptsTheExtensionTranscriptNamesOnly(t *testing.T) {
	for _, entry := range []string{"profile_transcript", "transcripts", "web_search", "decide_systemone", "mcp:docs:*"} {
		if err := checkLazyEntry(entry); err != nil {
			t.Errorf("checkLazyEntry(%q) = %v, want accepted", entry, err)
		}
	}
	for _, entry := range nativeToolNames {
		if err := checkLazyEntry(entry); err == nil {
			t.Errorf("checkLazyEntry(%q) accepted a native tool", entry)
		}
	}
	err := checkLazyEntry("exec")
	if err == nil || !strings.Contains(err.Error(), "native tool and cannot be lazy") || !strings.Contains(err.Error(), "decide_systemone, web_search, transcripts, profile_transcript") {
		t.Errorf("exec: %v", err)
	}
	if err := checkLazyEntry("load_tool"); err == nil || !strings.Contains(err.Error(), "cannot be lazy: it is the tool that loads the others") {
		t.Errorf("load_tool: %v", err)
	}
}

func TestExtensionTranscriptLoadsThroughTheSession(t *testing.T) {
	config, err := loadSetting(t, map[string]any{"tools": map[string]any{
		"native":    map[string]any{},
		"extension": map[string]any{"transcripts": map[string]any{"max_entries": 7}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if config.ExtensionTranscripts == nil || config.ExtensionTranscripts.MaxEntries != 7 {
		t.Fatalf("extension = %+v", config.ExtensionTranscripts)
	}
}

// tools.native.transcripts moved to tools.extension: a setting or a toolset that still names it
// is refused with where to move it, never ignored.
func TestNativeTranscriptsSectionIsRefusedAsMoved(t *testing.T) {
	for _, name := range []string{"transcripts"} {
		want := "tools.native." + name + " moved to tools.extension." + name + "; move the settings there (add " + name + " to tools.native.load_tool.lazy to load it on demand)"
		_, err := loadSetting(t, nativeTools(map[string]any{name: map[string]any{}}))
		if err == nil || !strings.HasSuffix(err.Error(), ": "+want) {
			t.Errorf("%s in setting.json: %v, want it to end %q", name, err, want)
		}
		_, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"native":{"` + name + `":{}}}`})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s in a toolset: %v, want %q", name, err, want)
		}
	}
}

// The names stay valid where they name a tool: tools.allow, a lazy entry, and a tools.allow entry
// check, all meaning the extension tools.
func TestTranscriptNamesStayValidInToolLists(t *testing.T) {
	config, err := loadLazyTools(t, map[string]any{"allow": []any{"read_image", "profile_transcript", "transcripts"}},
		map[string]any{"lazy": []any{"profile_transcript", "transcripts"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(config.ProfileTools.Allow, []string{"read_image", "profile_transcript", "transcripts"}) {
		t.Errorf("allow = %v", config.ProfileTools.Allow)
	}
	if !slices.Equal(config.LazyTools(), []string{"profile_transcript", "transcripts"}) {
		t.Errorf("lazy = %v", config.LazyTools())
	}
	for _, name := range []string{"profile_transcript", "transcripts"} {
		if err := CheckToolEntry(name); err != nil {
			t.Errorf("CheckToolEntry(%q) = %v", name, err)
		}
	}
}

// The retired transcript tool is refused by name in every config layer, naming its replacement.
func TestRetiredTranscriptToolIsRefusedEverywhere(t *testing.T) {
	const replacement = "replaced by tools.extension.profile_transcript"
	mustRefuse := func(where string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "transcript") || !strings.Contains(err.Error(), "was removed") || !strings.Contains(err.Error(), replacement) {
			t.Errorf("%s: %v, want a removal naming %q", where, err, replacement)
		}
	}
	_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"transcript": map[string]any{}}}})
	mustRefuse("tools.extension.transcript", err)
	_, err = loadSetting(t, nativeTools(map[string]any{"transcript": map[string]any{}}))
	mustRefuse("tools.native.transcript", err)
	_, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"extension":{"transcript":{}}}`})
	mustRefuse("toolset extension.transcript", err)
	for name, list := range map[string]toolEntryList{"allow": toolEntryAllow, "deny": toolEntryDeny, "lazy": toolEntryLazy} {
		_, err = normalizeToolEntries(json.RawMessage(`["transcript"]`), "tools."+name, list)
		mustRefuse("tools list "+name, err)
	}
	mustRefuse("CheckToolEntry", CheckToolEntry("transcript"))
	for name, body := range map[string]string{
		"omit.extension": `{"based_on":"global:coding/full","omit":{"extension":["transcript"]}}`,
		"set.extension":  `{"based_on":"global:coding/full","set":{"extension":{"transcript":{"timeout_ms":1}}}}`,
	} {
		_, err = parseOwnToolset("own.json", []byte(body))
		mustRefuse("own toolset "+name, err)
	}
}

// The in-process readers get the fixed hidden paths, the extension forms too.
func TestExtensionTranscriptReadersGetTheFixedHiddenPaths(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"extension":{"transcripts":{}}}`)
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "reader.json"), `{"models":["openai/default"],"toolset":["dev/read"]}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "dev/reader")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(f.global, "auth"), filepath.Join(b, ".jad"), filepath.Join(a, ".jad", "profile-own"), filepath.Join(a, ".jad", "data", "profiles")}
	shown := []string{filepath.Join(a, ".jad", "profile-own", "dev", "reader"), filepath.Join(a, ".jad", "data", "profiles", "dev", "reader")}
	for name, policy := range map[string]NativePathPolicy{"transcripts": session.ExtensionTranscripts.Policy} {
		if !slices.Equal(policy.Hidden, want) || !slices.Equal(policy.HiddenExcept, shown) {
			t.Errorf("%s hidden = %q except %q, want %q except %q", name, policy.Hidden, policy.HiddenExcept, want, shown)
		}
	}
}

// An own toolset can tune the extension transcript tools' own limits and can not change what they
// reach.
func TestOwnToolsetTunesTheExtensionTranscriptForms(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"extension":{"transcripts":{}}}`)
	wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"extension":{"transcripts":{"max_entries":9}}}}`)
	config, err := o.load(t, "dev/coder")
	if err != nil || config.ExtensionTranscripts == nil || config.ExtensionTranscripts.MaxEntries != 9 {
		t.Fatalf("composed = %+v, %v", config.ExtensionTranscripts, err)
	}
	for _, tc := range []struct{ name, set, want string }{
		{"transcripts allow_children", `{"extension":{"transcripts":{"allow_children":false}}}`, "set.extension.transcripts.allow_children cannot be changed"},
		{"transcripts unknown", `{"extension":{"transcripts":{"later":1}}}`, "set.extension.transcripts.later is not one"},
	} {
		wsPut(t, o.own, `{"based_on":"global:coding/full","set":`+tc.set+`}`)
		if _, err := o.load(t, "dev/coder"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// The schemas take and refuse the extension transcript settings as the loader does.
func TestExtensionTranscriptSchemasAgreeWithTheLoader(t *testing.T) {
	toolset := compileSchema(t, "tools/toolset.schema.json")
	setting := compileSchema(t, "settings/setting.schema.json")
	for _, tc := range []struct {
		name, tool, config string
		ok                 bool
	}{
		{"transcripts every key", "transcripts", `{"max_entries":5,"scan_max_entries":10,"timeout_ms":1000,"allow_children":false}`, true},
		{"transcripts allow_other_profiles removed", "transcripts", `{"allow_other_profiles":false}`, false},
		{"transcripts remotes removed", "transcripts", `{"remotes":["boxa"]}`, false},
		{"transcripts no keys", "transcripts", `{}`, true},
		{"transcripts unknown", "transcripts", `{"nope":1}`, false},
		{"transcripts has no allow_path", "transcripts", `{"allow_path":true}`, false},
		{"transcripts has no paths", "transcripts", `{"paths":{"allow":["a"]}}`, false},
		{"transcripts timeout over six hours", "transcripts", `{"timeout_ms":21600001}`, false},
		{"transcripts zero max_entries", "transcripts", `{"max_entries":0}`, false},
		{"transcripts max_entries over cap", "transcripts", `{"max_entries":501}`, false},
		{"transcripts bad switch", "transcripts", `{"allow_children":"yes"}`, false},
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
	// The lazy list takes the two names, and still not a native-only tool.
	for entry, want := range map[string]bool{"transcript": false, "profile_transcript": true, "transcripts": true, "exec": false} {
		text := `{"tools":{"native":{"load_tool":{"lazy":["` + entry + `"]}}}}`
		if got := schemaAccepts(t, setting, text); got != want {
			t.Errorf("setting.schema.json lazy %q accepts = %v, want %v", entry, got, want)
		}
	}
}
