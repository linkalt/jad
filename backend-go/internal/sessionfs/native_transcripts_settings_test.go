package sessionfs

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func transcriptsSettingsFor(body string) map[string]json.RawMessage {
	return map[string]json.RawMessage{"tools": json.RawMessage(`{"extension":{"transcripts":` + body + `}}`)}
}

func TestTranscriptsSettingsAreOffUnlessConfigured(t *testing.T) {
	settings, err := normalizeExtensionTranscriptsSettings(map[string]json.RawMessage{}, "s.json", NativePathPolicy{})
	if err != nil || settings != nil {
		t.Fatalf("settings = %v, err = %v", settings, err)
	}
}

func TestTranscriptsSettingsDefaults(t *testing.T) {
	settings, err := normalizeExtensionTranscriptsSettings(transcriptsSettingsFor(`{}`), "s.json", NativePathPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if settings.MaxEntries != 50 || settings.ScanMaxEntries != 2000 || settings.TimeoutMs != 30000 {
		t.Fatalf("limits = %+v", settings)
	}
	if !settings.AllowChildren {
		t.Fatalf("children default to allowed: %+v", settings)
	}
}

func TestTranscriptsSettingsRejectUnknownKeysNamingThem(t *testing.T) {
	for _, key := range []string{"paths", "allow_path", "approval", "nope"} {
		_, err := normalizeExtensionTranscriptsSettings(transcriptsSettingsFor(`{"`+key+`":1}`), "s.json", NativePathPolicy{})
		if err == nil || !strings.Contains(err.Error(), "tools.extension.transcripts."+key) {
			t.Errorf("key %s: error = %v", key, err)
		}
	}
}

func TestTranscriptsSettingsCapsAndTypes(t *testing.T) {
	for _, body := range []string{`{"max_entries":0}`, `{"max_entries":501}`, `{"scan_max_entries":50001}`, `{"max_entries":100,"scan_max_entries":50}`, `{"allow_children":"no"}`, `{"timeout_ms":21600001}`} {
		if _, err := normalizeExtensionTranscriptsSettings(transcriptsSettingsFor(body), "s.json", NativePathPolicy{}); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
	settings, err := normalizeExtensionTranscriptsSettings(transcriptsSettingsFor(`{"max_entries":500,"scan_max_entries":50000,"allow_children":false}`), "s.json", NativePathPolicy{})
	if err != nil || settings.MaxEntries != 500 || settings.AllowChildren {
		t.Fatalf("settings = %+v, err = %v", settings, err)
	}
}

// The remote-reach keys of the transcripts tool were removed: each is refused naming where it went.
func TestTranscriptsRemovedReachKeysAreRefused(t *testing.T) {
	for _, body := range []string{`{"allow_remote":true}`, `{"remotes":["peer"]}`, `{"allow_other_sessions":true}`, `{"allow_other_profiles":false}`} {
		_, err := normalizeExtensionTranscriptsSettings(transcriptsSettingsFor(body), "s.json", NativePathPolicy{})
		if err == nil || !strings.Contains(err.Error(), "was removed") {
			t.Errorf("transcripts %s: %v", body, err)
		}
	}
}

// The remote API and the exec helper get the defaults of an empty section with paths hidden.
func TestRemoteAPITranscriptsSettingsAreTheEmptySectionDefaults(t *testing.T) {
	got, err := RemoteAPITranscriptsSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := NativeTranscriptsSettings{MaxEntries: 50, ScanMaxEntries: 2000, TimeoutMs: 30000, AllowChildren: true, HidePaths: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("transcripts = %#v\nwant %#v", got, want)
	}
}
