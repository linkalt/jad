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

// transcript and transcripts are retired tools; profile_transcript and profile_list are accepted as lazy
// entries (extension tools); the native tools and load_tool are still refused.
func TestLazyEntryAcceptsTheExtensionTranscriptNamesOnly(t *testing.T) {
	for _, entry := range []string{"profile_transcript", "profile_list", "web_search", "decide_systemone", "mcp:docs:*"} {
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
	if err == nil || !strings.Contains(err.Error(), "native tool and cannot be lazy") || !strings.Contains(err.Error(), "decide_systemone, web_search, profile_transcript, profile_list") {
		t.Errorf("exec: %v", err)
	}
	if err := checkLazyEntry("load_tool"); err == nil || !strings.Contains(err.Error(), "cannot be lazy: it is the tool that loads the others") {
		t.Errorf("load_tool: %v", err)
	}
}

// The names stay valid where they name a tool: tools.allow, a lazy entry, and a tools.allow entry
// check, all meaning the extension tools.
func TestTranscriptNamesStayValidInToolLists(t *testing.T) {
	config, err := loadLazyPayload(t, map[string]any{"allow": []any{"read_image", "profile_transcript", "profile_list"}},
		"profile_transcript", "profile_list")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(config.ProfileTools.Allow, []string{"read_image", "profile_transcript", "profile_list"}) {
		t.Errorf("allow = %v", config.ProfileTools.Allow)
	}
	if got := slices.Sorted(slices.Values(config.LazyTools())); !slices.Equal(got, []string{"profile_list", "profile_transcript"}) {
		t.Errorf("lazy = %v", config.LazyTools())
	}
	for _, name := range []string{"profile_transcript", "profile_list"} {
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

// The retired transcripts tool (T-096) is refused by name in every config layer, naming profile_list.
// The old keys are never read, so a leftover tools.extension.transcripts cannot silently do nothing.
func TestRetiredTranscriptsToolIsRefusedEverywhere(t *testing.T) {
	const replacement = "replaced by tools.extension.profile_list"
	mustRefuse := func(where string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "transcripts") || !strings.Contains(err.Error(), "was removed") || !strings.Contains(err.Error(), replacement) {
			t.Errorf("%s: %v, want a removal naming %q", where, err, replacement)
		}
	}
	_, err := loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"transcripts": map[string]any{}}}})
	mustRefuse("tools.extension.transcripts", err)
	_, err = loadSetting(t, map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{"transcripts": map[string]any{"max_entries": 7}}}})
	mustRefuse("tools.extension.transcripts with keys", err)
	_, err = loadSetting(t, nativeTools(map[string]any{"transcripts": map[string]any{}}))
	mustRefuse("tools.native.transcripts", err)
	_, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"extension":{"transcripts":{}}}`})
	mustRefuse("toolset extension.transcripts", err)
	_, err = loadToolsetSession(t, profileSpec([]string{"a/one"}), map[string]string{"a/one": `{"native":{"transcripts":{}}}`})
	mustRefuse("toolset native.transcripts", err)
	for name, list := range map[string]toolEntryList{"allow": toolEntryAllow, "deny": toolEntryDeny, "lazy": toolEntryLazy} {
		_, err = normalizeToolEntries(json.RawMessage(`["transcripts"]`), "tools."+name, list)
		mustRefuse("tools list "+name, err)
	}
	mustRefuse("CheckToolEntry", CheckToolEntry("transcripts"))
	for name, body := range map[string]string{
		"omit.extension": `{"based_on":"global:coding/full","omit":{"extension":["transcripts"]}}`,
		"set.extension":  `{"based_on":"global:coding/full","set":{"extension":{"transcripts":{"max_entries":1}}}}`,
	} {
		_, err = parseOwnToolset("own.json", []byte(body))
		mustRefuse("own toolset "+name, err)
	}
	if slices.Contains(ExtensionToolNames(), "transcripts") || slices.Contains(NativeToolNames(), "transcripts") {
		t.Error("transcripts is still a tool name")
	}
}

// The in-process readers get the fixed hidden paths, the extension forms too.
func TestExtensionTranscriptReadersGetTheFixedHiddenPaths(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"extension":{"profile_transcript":{}}}`)
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "reader.json"), `{"models":["openai/default"],"toolset":["dev/read"]}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "dev/reader")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(f.global, "auth"), filepath.Join(b, ".jad"), filepath.Join(a, ".jad", "profile-own"), filepath.Join(a, ".jad", "data", "profiles")}
	shown := []string{filepath.Join(a, ".jad", "profile-own", "dev", "reader"), filepath.Join(a, ".jad", "data", "profiles", "dev", "reader")}
	for name, policy := range map[string]NativePathPolicy{"profile_transcript": session.ExtensionProfileTranscript.Policy} {
		if !slices.Equal(policy.Hidden, want) || !slices.Equal(policy.HiddenExcept, shown) {
			t.Errorf("%s hidden = %q except %q, want %q except %q", name, policy.Hidden, policy.HiddenExcept, want, shown)
		}
	}
}
