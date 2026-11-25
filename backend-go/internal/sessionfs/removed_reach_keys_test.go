package sessionfs

import (
	"path/filepath"
	"strings"
	"testing"
)

// Every tool-owned reach key is refused with its place and the name of what replaces it; the
// non-policy keys of the same sections stay (T-071).
func TestRemovedReachKeysAreRefusedWithAMigrationHint(t *testing.T) {
	const (
		accessWord = "set access (none, session, workspace, local or open)"
		remoteWord = "remote_keys"
	)
	normalizers := map[string]func(body string) error{
		"tools.native.profile_message": func(body string) error {
			_, err := normalizeNativeProfileMessageSettings(decideSystemoneSettingsFor(`{"profile_message":`+body+`}`), "s.json", MessageCaller{})
			return err
		},
		"tools.native.subagent": func(body string) error {
			_, err := normalizeNativeSubagentSettings(subagentSettingsFor(body), "s.json", "/w", "")
			return err
		},
		"tools.extension.profile_info": func(body string) error {
			_, err := normalizeExtensionProfileInfoSettings(extensionTranscriptSection("profile_info", body), "s.json", NativePathPolicy{})
			return err
		},
		"tools.extension.profile_action": func(body string) error {
			_, err := normalizeExtensionProfileActionSettings(extensionTranscriptSection("profile_action", body), "s.json", NativePathPolicy{})
			return err
		},
		"tools.extension.profile_transcript": func(body string) error {
			_, err := normalizeExtensionProfileTranscriptSettings(extensionTranscriptSection("profile_transcript", body), "s.json", NativePathPolicy{})
			return err
		},
		"tools.extension.transcript": func(body string) error {
			_, err := normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", body), "s.json", NativePathPolicy{})
			return err
		},
		"tools.extension.transcripts": func(body string) error {
			_, err := normalizeExtensionTranscriptsSettings(extensionTranscriptSection("transcripts", body), "s.json", NativePathPolicy{})
			return err
		},
	}
	want := map[string]map[string]string{}
	for section, keys := range removedReachKeys {
		want[section] = map[string]string{}
		for key, hint := range keys {
			switch hint {
			case removedReachAccessHint:
				want[section][key] = accessWord
			case removedReachRemotesHint:
				want[section][key] = remoteWord
			default:
				want[section][key] = "profile_message.deny of global.json or workspace.json"
			}
		}
	}
	// The table is the whole list: nothing else was removed, nothing is missing.
	counts := map[string]int{"tools.native.profile_message": 2, "tools.native.subagent": 1, "tools.extension.profile_info": 4, "tools.extension.profile_action": 2, "tools.extension.transcript": 4, "tools.extension.profile_transcript": 4, "tools.extension.transcripts": 4}
	for section, n := range counts {
		if len(want[section]) != n {
			t.Errorf("%s removes %d keys, want %d", section, len(want[section]), n)
		}
	}
	for section, keys := range want {
		normalize, found := normalizers[section]
		if !found {
			t.Fatalf("no normalizer for %s", section)
		}
		for key, word := range keys {
			value := `true`
			if key == "remotes" || key == "deny" {
				value = `[]`
			}
			err := normalize(`{"` + key + `":` + value + `}`)
			if err == nil || !strings.Contains(err.Error(), section+"."+key+" was removed") || !strings.Contains(err.Error(), word) {
				t.Errorf("%s.%s: %v, want a removal naming %q", section, key, err, word)
			}
		}
	}
}

// A removed key is reported before an unknown key that follows it, and an ordinary unknown key
// is still the unsupported-key error.
func TestRemovedReachKeyNamesWinOverUnknownKeys(t *testing.T) {
	_, err := normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", `{"allow_remote":true,"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "allow_remote was removed") {
		t.Errorf("removed first: %v", err)
	}
	_, err = normalizeExtensionTranscriptSettings(extensionTranscriptSection("transcript", `{"nope":1}`), "s.json", NativePathPolicy{})
	if err == nil || !strings.Contains(err.Error(), "nope is not supported") {
		t.Errorf("unknown: %v", err)
	}
}

// profile_message tells the model only of the peers of its session whose access admits a peer:
// a profile whose effective access is none is left out, one that admits its session stays. The
// profile can still be addressed (the messenger judges the call), it is only not advertised.
func TestProfileMessageSettingsListPeersWhoseAccessRefusesThePeers(t *testing.T) {
	f := newWSFixture(t)
	w := f.workspace(t, "proj", `{"access":"workspace"}`)
	wsPut(t, filepath.Join(f.global, "tools", "coding", "talk.json"), `{"native":{"profile_message":{}},"mcp":{}}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{`+accessProfileBase+`,"toolset":"coding/talk"}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "private.json"), `{`+accessProfileBase+`,"access":"none"}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "peer.json"), `{`+accessProfileBase+`,"access":"session"}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "plain.json"), `{`+accessProfileBase+`}`)
	session, err := wsSession(t, wsMustLoad(t, f, w), "proj:s1", "dev/coder")
	if err != nil {
		t.Fatal(err)
	}
	settings := session.NativeProfileMessage
	if settings == nil || len(settings.AccessDeniedTargets) != 1 || !settings.AccessDeniedTargets["dev/private"] {
		t.Fatalf("denied targets = %+v", settings)
	}
	shown := settings.ShownTargets(ProfileMessageTargets(session.Profiles, session.Profile))
	if strings.Contains(strings.Join(shown, ","), "dev/private") || !strings.Contains(strings.Join(shown, ","), "dev/peer") || !strings.Contains(strings.Join(shown, ","), "dev/plain") {
		t.Fatalf("shown = %q", shown)
	}
}
