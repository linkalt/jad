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
	one, err := normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", `{}`), "s.json", NativePathPolicy{})
	if err != nil || one == nil {
		t.Fatalf("transcript: %+v, %v", one, err)
	}
	if one.ResponseMaxBytes != 64*1024 || one.TimeoutMs != 30000 || one.PreviewBytes != 200 || one.MaxDetailBytes != 16384 || one.IndexCacheEntries != 32 {
		t.Errorf("transcript limits = %+v", one)
	}
	if !one.AllowOtherSessions || !one.AllowOtherProfiles || !one.AllowChildren || one.AllowPath || one.AllowRemote || one.AllowOtherReasoning || one.HidePaths {
		t.Errorf("transcript switches = %+v", one)
	}
	many, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{}`), "s.json", NativePathPolicy{})
	if err != nil || many == nil {
		t.Fatalf("transcripts: %+v, %v", many, err)
	}
	if many.MaxEntries != 50 || many.ScanMaxEntries != 2000 || many.TimeoutMs != 30000 || !many.AllowOtherSessions || !many.AllowChildren || many.AllowRemote || many.HidePaths {
		t.Errorf("transcripts = %+v", many)
	}
}

func TestExtensionTranscriptSettingsRefuseUnknownKeysNamingTheExtensionSection(t *testing.T) {
	_, err := normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.transcript.nope") || strings.Contains(err.Error(), "tools.native") {
		t.Errorf("transcript: %v", err)
	}
	_, err = normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.transcripts.nope") || strings.Contains(err.Error(), "tools.native") {
		t.Errorf("transcripts: %v", err)
	}
}

func TestExtensionTranscriptRemoteSwitchesNameTheExtensionSection(t *testing.T) {
	for tool, normalize := range map[string]func(map[string]json.RawMessage) error{
		"transcript": func(s map[string]json.RawMessage) error {
			_, err := normalizeExtensionTranscriptSettings(s, "s.json", NativePathPolicy{})
			return err
		},
		"transcripts": func(s map[string]json.RawMessage) error {
			_, err := normalizeExtensionTranscriptsSettings(s, "s.json", NativePathPolicy{})
			return err
		},
	} {
		if err := normalize(extensionTranscriptSection(tool, `{"allow_remote":true}`)); err == nil || !strings.Contains(err.Error(), "tools.extension."+tool+".allow_remote needs remotes") {
			t.Errorf("%s allow_remote without remotes: %v", tool, err)
		}
		if err := normalize(extensionTranscriptSection(tool, `{"remotes":["boxa"]}`)); err == nil || !strings.Contains(err.Error(), "tools.extension."+tool+".remotes is set but allow_remote is not true") {
			t.Errorf("%s remotes without allow_remote: %v", tool, err)
		}
		if err := normalize(extensionTranscriptSection(tool, `{"allow_remote":true,"remotes":["boxa"]}`)); err != nil {
			t.Errorf("%s with both: %v", tool, err)
		}
	}
}

// An absent section is nil: the tool is off, and a tools.native key of the same name is not read.
func TestExtensionTranscriptSettingsAreNilWhenAbsent(t *testing.T) {
	for name, setting := range map[string]map[string]json.RawMessage{
		"no tools":              {},
		"no extension":          {"tools": json.RawMessage(`{"native":{}}`)},
		"null extension":        {"tools": json.RawMessage(`{"extension":null}`)},
		"other extension":       {"tools": json.RawMessage(`{"extension":{"web_search":{"provider":"brave"}}}`)},
		"native sections only":  {"tools": json.RawMessage(`{"native":{"transcript":{},"transcripts":{}}}`)},
		"native next to others": {"tools": json.RawMessage(`{"native":{"transcript":{}},"extension":{"decide_systemone":{}}}`)},
	} {
		one, err := normalizeExtensionTranscriptSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || one != nil {
			t.Errorf("%s: transcript = %+v, %v", name, one, err)
		}
		many, err := normalizeExtensionTranscriptsSettings(setting, "s.json", NativePathPolicy{})
		if err != nil || many != nil {
			t.Errorf("%s: transcripts = %+v, %v", name, many, err)
		}
	}
}

func TestExtensionTranscriptSettingsKeepTheReadPolicy(t *testing.T) {
	policy := NativePathPolicy{Paths: []NativePathRule{{Action: "deny", Path: "/x"}}}
	one, err := normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", `{}`), "s.json", policy)
	if err != nil || len(one.Policy.Paths) != 1 {
		t.Fatalf("transcript policy = %+v, %v", one, err)
	}
	many, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", `{}`), "s.json", policy)
	if err != nil || len(many.Policy.Paths) != 1 {
		t.Fatalf("transcripts policy = %+v, %v", many, err)
	}
}

// transcript and transcripts are accepted as lazy entries (extension tools); the native tools and
// load_tool are still refused.
func TestLazyEntryAcceptsTheExtensionTranscriptNamesOnly(t *testing.T) {
	for _, entry := range []string{"transcript", "transcripts", "web_search", "decide_systemone", "mcp:docs:*"} {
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
	if err == nil || !strings.Contains(err.Error(), "native tool and cannot be lazy") || !strings.Contains(err.Error(), "decide_systemone, web_search, transcript, transcripts") {
		t.Errorf("exec: %v", err)
	}
	if err := checkLazyEntry("load_tool"); err == nil || !strings.Contains(err.Error(), "cannot be lazy: it is the tool that loads the others") {
		t.Errorf("load_tool: %v", err)
	}
}

func TestExtensionTranscriptLoadsThroughTheSession(t *testing.T) {
	config, err := loadSetting(t, map[string]any{"tools": map[string]any{
		"native":    map[string]any{},
		"extension": map[string]any{"transcript": map[string]any{"timeout_ms": 1234}, "transcripts": map[string]any{"max_entries": 7}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if config.ExtensionTranscript == nil || config.ExtensionTranscript.TimeoutMs != 1234 || config.ExtensionTranscripts == nil || config.ExtensionTranscripts.MaxEntries != 7 {
		t.Fatalf("extension = %+v / %+v", config.ExtensionTranscript, config.ExtensionTranscripts)
	}
}

// tools.native.transcript and tools.native.transcripts moved to tools.extension: a setting or a
// toolset that still names one is refused with where to move it, never ignored.
func TestNativeTranscriptSectionsAreRefusedAsMoved(t *testing.T) {
	for _, name := range []string{"transcript", "transcripts"} {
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
	config, err := loadLazyTools(t, map[string]any{"allow": []any{"read_image", "transcript", "transcripts"}},
		map[string]any{"lazy": []any{"transcript", "transcripts"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(config.ProfileTools.Allow, []string{"read_image", "transcript", "transcripts"}) {
		t.Errorf("allow = %v", config.ProfileTools.Allow)
	}
	if !slices.Equal(config.LazyTools(), []string{"transcript", "transcripts"}) {
		t.Errorf("lazy = %v", config.LazyTools())
	}
	for _, name := range []string{"transcript", "transcripts"} {
		if err := CheckToolEntry(name); err != nil {
			t.Errorf("CheckToolEntry(%q) = %v", name, err)
		}
	}
}

// The in-process readers get the fixed hidden paths, the extension forms too.
func TestExtensionTranscriptReadersGetTheFixedHiddenPaths(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"extension":{"transcript":{"allow_path":true},"transcripts":{}}}`)
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "reader.json"), `{"models":["openai/default"],"toolset":["dev/read"]}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "dev/reader")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(f.global, "auth"), filepath.Join(b, ".jad"), filepath.Join(a, ".jad", "profile-own"), filepath.Join(a, ".jad", "data", "profiles")}
	shown := []string{filepath.Join(a, ".jad", "profile-own", "dev", "reader"), filepath.Join(a, ".jad", "data", "profiles", "dev", "reader")}
	for name, policy := range map[string]NativePathPolicy{"transcript": session.ExtensionTranscript.Policy, "transcripts": session.ExtensionTranscripts.Policy} {
		if !slices.Equal(policy.Hidden, want) || !slices.Equal(policy.HiddenExcept, shown) {
			t.Errorf("%s hidden = %q except %q, want %q except %q", name, policy.Hidden, policy.HiddenExcept, want, shown)
		}
	}
}

// A remote binding an extension transcript tool lists but no key reaches is a note naming the
// extension section.
func TestCheckNotesAListedBindingOfTheExtensionTranscriptForms(t *testing.T) {
	for _, tc := range []struct{ toolset, want string }{
		{`{"extension":{"transcript":{"allow_remote":true,"remotes":["boxa","boxb"]}}}`, "tools.extension.transcript.remotes lists binding boxb, but no key in remote_keys reaches it"},
		{`{"extension":{"transcripts":{"allow_remote":true,"remotes":["boxa","boxb"]}}}`, "tools.extension.transcripts.remotes lists binding boxb, but no key in remote_keys reaches it"},
	} {
		k := newKeysFixture(t, `{"remote_keys":["ka"]}`, "", "")
		wsPut(t, filepath.Join(k.f.global, "tools", "coding", "x.json"), tc.toolset)
		wsPut(t, filepath.Join(k.w, ".jad", "profiles", "dev", "coder.json"), `{`+profileBase+`,"toolset":"coding/x"}`)
		report := checkKeys(t, k)
		if len(report.Problems) != 0 {
			t.Fatalf("%s: problems: %s", tc.toolset, problemText(report))
		}
		if len(report.Notes) != 1 || !strings.Contains(report.Notes[0], tc.want) {
			t.Errorf("%s: notes %q, want one holding %q", tc.toolset, report.Notes, tc.want)
		}
	}
}

// An own toolset can tune the extension transcript tools' own limits and can not change what they
// reach.
func TestOwnToolsetTunesTheExtensionTranscriptForms(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"extension":{"transcript":{"timeout_ms":1000},"transcripts":{}}}`)
	wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"extension":{"transcript":{"timeout_ms":2000,"response_max_bytes":4096},"transcripts":{"max_entries":9}}}}`)
	config, err := o.load(t, "dev/coder")
	if err != nil || config.ExtensionTranscript == nil || config.ExtensionTranscript.TimeoutMs != 2000 || config.ExtensionTranscript.ResponseMaxBytes != 4096 ||
		config.ExtensionTranscripts == nil || config.ExtensionTranscripts.MaxEntries != 9 {
		t.Fatalf("composed = %+v / %+v, %v", config.ExtensionTranscript, config.ExtensionTranscripts, err)
	}
	for _, tc := range []struct{ name, set, want string }{
		{"transcript allow_other_sessions", `{"extension":{"transcript":{"allow_other_sessions":true}}}`, "set.extension.transcript.allow_other_sessions cannot be changed"},
		{"transcript allow_other_reasoning", `{"extension":{"transcript":{"allow_other_reasoning":true}}}`, "set.extension.transcript.allow_other_reasoning cannot be changed"},
		{"transcript allow_path", `{"extension":{"transcript":{"allow_path":true}}}`, "set.extension.transcript.allow_path cannot be changed"},
		{"transcript allow_remote", `{"extension":{"transcript":{"allow_remote":true}}}`, "set.extension.transcript.allow_remote cannot be changed"},
		{"transcript remotes", `{"extension":{"transcript":{"remotes":["boxa"]}}}`, "set.extension.transcript.remotes cannot be changed"},
		{"transcript index cache", `{"extension":{"transcript":{"index_cache_entries":1}}}`, "tunes how the engine runs the tool"},
		{"transcripts allow_children", `{"extension":{"transcripts":{"allow_children":false}}}`, "set.extension.transcripts.allow_children cannot be changed"},
		{"transcripts remotes", `{"extension":{"transcripts":{"remotes":["boxa"]}}}`, "set.extension.transcripts.remotes cannot be changed"},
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
		{"transcript every key", "transcript", `{"response_max_bytes":100,"preview_bytes":10,"value_bytes":10,"max_list_entries":5,"max_detail_bytes":100,"line_max_bytes":1000,"scan_max_bytes":1000,"suggest_max":3,"timeout_ms":1000,"index_cache_entries":4,"allow_other_sessions":false,"allow_other_reasoning":true,"allow_other_profiles":false,"allow_children":false,"allow_path":true}`, true},
		{"transcript no keys", "transcript", `{}`, true},
		{"transcript unknown", "transcript", `{"nope":1}`, false},
		{"transcript has no paths", "transcript", `{"paths":{"allow":["a"]}}`, false},
		{"transcript timeout over six hours", "transcript", `{"timeout_ms":21600001}`, false},
		{"transcript zero response max", "transcript", `{"response_max_bytes":0}`, false},
		{"transcript bad allow_path", "transcript", `{"allow_path":"yes"}`, false},
		{"transcript bad allow_other_reasoning", "transcript", `{"allow_other_reasoning":"yes"}`, false},
		{"transcripts every key", "transcripts", `{"max_entries":5,"scan_max_entries":10,"timeout_ms":1000,"allow_other_sessions":false,"allow_other_profiles":false,"allow_children":false}`, true},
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
	for entry, want := range map[string]bool{"transcript": true, "transcripts": true, "exec": false} {
		text := `{"tools":{"native":{"load_tool":{"lazy":["` + entry + `"]}}}}`
		if got := schemaAccepts(t, setting, text); got != want {
			t.Errorf("setting.schema.json lazy %q accepts = %v, want %v", entry, got, want)
		}
	}
}
