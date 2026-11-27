package sessionfs

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestProfileTranscriptSettingsDefaults(t *testing.T) {
	got, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", `{}`), "s.json", NativePathPolicy{})
	if err != nil || got == nil {
		t.Fatalf("settings = %+v, %v", got, err)
	}
	want := ExtensionProfileTranscriptSettings{
		ResponseMaxBytes: 64 * 1024, LineMaxBytes: 16 * 1024 * 1024, ScanMaxBytes: 256 * 1024 * 1024, SuggestMax: 20, TimeoutMs: 30000,
		PreviewBytes: 200, ValueBytes: 80, MaxListEntries: 100, MaxDetailBytes: 16 * 1024, IndexCacheEntries: 32,
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("defaults = %#v\nwant %#v", *got, want)
	}
	absent, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("transcripts", `{}`), "s.json", NativePathPolicy{})
	if err != nil || absent != nil {
		t.Errorf("absent section = %+v, %v, want nil", absent, err)
	}
}

func TestProfileTranscriptSettingsReadEveryKey(t *testing.T) {
	got, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript",
		`{"response_max_bytes":2048,"line_max_bytes":2000,"scan_max_bytes":3000,"suggest_max":0,"timeout_ms":150,"preview_bytes":40,"value_bytes":20,"max_list_entries":7,"max_detail_bytes":1500,"index_cache_entries":0,"allow_other_reasoning":true,"allow_children":true,"allow_file":true}`), "s.json", NativePathPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	want := ExtensionProfileTranscriptSettings{
		ResponseMaxBytes: 2048, LineMaxBytes: 2000, ScanMaxBytes: 3000, SuggestMax: 0, TimeoutMs: 150, PreviewBytes: 40, ValueBytes: 20,
		MaxListEntries: 7, MaxDetailBytes: 1500, IndexCacheEntries: 0, AllowOtherReasoning: true, AllowChildren: true, AllowFile: true,
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("settings = %#v\nwant %#v", *got, want)
	}
}

func TestProfileTranscriptSettingsBounds(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"response_max_bytes":1023}`, false}, {`{"response_max_bytes":1024}`, true},
		{`{"line_max_bytes":1023}`, false}, {`{"line_max_bytes":268435457}`, false},
		{`{"scan_max_bytes":1023}`, false}, {`{"scan_max_bytes":4294967297}`, false}, {`{"scan_max_bytes":4294967296}`, true},
		{`{"suggest_max":-1}`, false}, {`{"suggest_max":501}`, false}, {`{"suggest_max":0}`, true},
		{`{"timeout_ms":99}`, false}, {`{"timeout_ms":21600001}`, false}, {`{"timeout_ms":100}`, true},
		{`{"preview_bytes":31}`, false}, {`{"preview_bytes":65537}`, false}, {`{"preview_bytes":32}`, true},
		{`{"value_bytes":15}`, false}, {`{"value_bytes":65537}`, false}, {`{"value_bytes":16}`, true},
		{`{"max_list_entries":0}`, false}, {`{"max_list_entries":5001}`, false}, {`{"max_list_entries":5000}`, true},
		{`{"max_detail_bytes":1023}`, false}, {`{"max_detail_bytes":1024}`, true},
		{`{"index_cache_entries":-1}`, false}, {`{"index_cache_entries":4097}`, false}, {`{"index_cache_entries":4096}`, true},
		{`{"allow_file":"yes"}`, false}, {`{"allow_children":1}`, false}, {`{"allow_other_reasoning":"no"}`, false},
	} {
		_, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", tc.body), "s.json", NativePathPolicy{})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.body, err, tc.ok)
		}
	}
}

func TestProfileTranscriptSettingsRefuseUnknownAndRetiredKeys(t *testing.T) {
	_, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_transcript.nope") || strings.Contains(err.Error(), "tools.native") {
		t.Errorf("unknown key: %v", err)
	}
	_, err = normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", `{"allow_path":true}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "allow_file") {
		t.Errorf("allow_path: %v, want a hint naming allow_file", err)
	}
	for _, key := range []string{"allow_other_sessions", "allow_other_profiles", "allow_remote", "remotes"} {
		_, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", `{"`+key+`":true}`), "s.json", NativePathPolicy{})
		if err == nil || !strings.Contains(err.Error(), "tools.extension.profile_transcript."+key+" was removed") {
			t.Errorf("%s: %v, want a removal error", key, err)
		}
	}
}

func TestRemoteAPIProfileTranscriptSettings(t *testing.T) {
	got, err := RemoteAPIProfileTranscriptSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := ExtensionProfileTranscriptSettings{
		ResponseMaxBytes: 64 * 1024, LineMaxBytes: 16 * 1024 * 1024, ScanMaxBytes: 256 * 1024 * 1024, SuggestMax: 20, TimeoutMs: 30000,
		PreviewBytes: 200, ValueBytes: 80, MaxListEntries: 100, MaxDetailBytes: 16 * 1024, IndexCacheEntries: 32, HidePaths: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("settings = %#v\nwant %#v", got, want)
	}
}

// The loader reads the section into SessionConfig, and the name works in the tool lists.
func TestProfileTranscriptLoadsAndNamesAreValidInToolLists(t *testing.T) {
	config, err := loadLazyPayload(t, map[string]any{"allow": []any{"read_image", "profile_transcript"}},
		"profile_transcript")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(config.ProfileTools.Allow, []string{"read_image", "profile_transcript"}) || !slices.Equal(config.LazyTools(), []string{"profile_transcript"}) {
		t.Errorf("allow = %v, lazy = %v", config.ProfileTools.Allow, config.LazyTools())
	}
	if err := CheckToolEntry("profile_transcript"); err != nil {
		t.Errorf("CheckToolEntry: %v", err)
	}
	loaded, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_transcript": map[string]any{"preview_bytes": 64, "allow_file": true}}}})
	if err != nil || loaded.ExtensionProfileTranscript == nil || loaded.ExtensionProfileTranscript.PreviewBytes != 64 || !loaded.ExtensionProfileTranscript.AllowFile {
		t.Fatalf("loaded = %+v, %v", loaded.ExtensionProfileTranscript, err)
	}
}

// An own toolset tunes the limits and is refused the keys that widen what the tool reaches.
func TestProfileTranscriptOwnToolsetRule(t *testing.T) {
	rule := ownToolsetTools["extension"]["profile_transcript"]
	for _, key := range []string{"response_max_bytes", "line_max_bytes", "scan_max_bytes", "suggest_max", "timeout_ms", "preview_bytes", "value_bytes", "max_list_entries", "max_detail_bytes"} {
		if _, ok := rule.keys[key]; !ok {
			t.Errorf("%s is not tunable", key)
		}
	}
	for key, reason := range map[string]string{"allow_other_reasoning": refusedToolReach, "allow_children": refusedToolReach, "allow_file": refusedToolReach, "index_cache_entries": refusedToolEngine} {
		if rule.refused[key] != reason {
			t.Errorf("%s refused = %q, want %q", key, rule.refused[key], reason)
		}
	}
	raw := json.RawMessage(`{"extension":{"profile_transcript":{"preview_bytes":64}}}`)
	if _, err := parseOwnToolsetSet("own.json", raw); err != nil {
		t.Errorf("tuning set: %v", err)
	}
	raw = json.RawMessage(`{"extension":{"profile_transcript":{"allow_file":true}}}`)
	if _, err := parseOwnToolsetSet("own.json", raw); err == nil || !strings.Contains(err.Error(), "allow_file") {
		t.Errorf("allow_file set: %v, want a refusal", err)
	}
}

// The schemas take and refuse the profile_transcript settings as the loader does.
func TestProfileTranscriptSchemasAgreeWithTheLoader(t *testing.T) {
	toolset := compileSchema(t, "tools/toolset.schema.json")
	setting := compileSchema(t, "settings/setting.schema.json")
	for _, tc := range []struct {
		name, config string
		ok           bool
	}{
		{"every key", `{"response_max_bytes":2048,"preview_bytes":40,"value_bytes":20,"max_list_entries":5,"max_detail_bytes":2048,"line_max_bytes":2000,"scan_max_bytes":3000,"suggest_max":0,"timeout_ms":1000,"index_cache_entries":4,"allow_other_reasoning":true,"allow_children":true,"allow_file":true}`, true},
		{"no keys", `{}`, true},
		{"unknown", `{"nope":1}`, false},
		{"allow_path is gone", `{"allow_path":true}`, false},
		{"allow_remote removed", `{"allow_remote":true}`, false},
		{"remotes removed", `{"remotes":["boxa"]}`, false},
		{"response below minimum", `{"response_max_bytes":1023}`, false},
		{"preview below minimum", `{"preview_bytes":31}`, false},
		{"value below minimum", `{"value_bytes":15}`, false},
		{"timeout below minimum", `{"timeout_ms":99}`, false},
		{"timeout over six hours", `{"timeout_ms":21600001}`, false},
		{"bad switch", `{"allow_file":"yes"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config map[string]any
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			text := `{"extension":{"profile_transcript":` + tc.config + `}}`
			if got := schemaAccepts(t, toolset, `{"schema_version":1,`+text[1:]); got != tc.ok {
				t.Errorf("toolset.schema.json accepts = %v, want %v", got, tc.ok)
			}
			if got := schemaAccepts(t, setting, `{"tools":`+text+`}`); got != tc.ok {
				t.Errorf("setting.schema.json accepts = %v, want %v", got, tc.ok)
			}
			_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"profile_transcript": config}}})
			if (err == nil) != tc.ok {
				t.Errorf("loader accepts = %v, want %v (err: %v)", err == nil, tc.ok, err)
			}
		})
	}
	if config, err := loadLazyPayload(t, nil, "profile_transcript"); err != nil || !slices.Equal(config.LazyTools(), []string{"profile_transcript"}) {
		t.Errorf("load_tool payload profile_transcript: lazy = %v, err = %v", config.LazyTools(), err)
	}
}
