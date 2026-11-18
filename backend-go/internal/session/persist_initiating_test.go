package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/transcript"
)

func initiatingStore(t *testing.T) (*transcript.TurnStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	journal, err := transcript.NewJournal(path, transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(filepath.Dir(path), "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

// PersistInitiatingInputWithMeta reports the first visible user record and the settings it
// carries, owns copies of what it was given, and leaves PersistInputWithMeta as it was.
func TestPersistInitiatingInputReportsTheRepresentativeRecordAndItsSettings(t *testing.T) {
	input := json.RawMessage(`[
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"ctx"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]}]`)
	prefs := transcript.MetadataPreferences{TurnSettings: true, UIHints: true}
	requested := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias@none"}
	prepared := &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, Provider: "anthropic", Model: "claude-x", ReasoningEffort: "high"}
	ui := &transcript.UIMeta{TurnID: "turn-1", Kind: transcript.MetaKindUser}

	store, path := initiatingStore(t)
	persisted, err := PersistInitiatingInputWithMeta(store, input, nil, nil, prefs, transcript.InputMeta{Settings: requested, UI: ui}, prepared)
	if err != nil {
		t.Fatal(err)
	}
	want := transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, Provider: "anthropic", Model: "claude-x", ReasoningEffort: "high"}
	if persisted.Settings != want || !persisted.HasMessage || persisted.Items != 3 {
		t.Fatalf("persisted = %+v, want settings %+v over 3 items", persisted, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	record, _, _ := strings.Cut(string(data[persisted.MessageOffset:]), "\n")
	if !strings.Contains(record, `"text":"first"`) || !strings.Contains(record, `"model":"claude-x"`) {
		t.Fatalf("the offset does not start the record that carries the lock: %s", record)
	}
	if strings.Count(string(data), `"settings"`) != 1 {
		t.Fatalf("settings written %d times, want once", strings.Count(string(data), `"settings"`))
	}

	// The legacy meta entry reports the last visible record and no settings.
	legacyStore, legacyPath := initiatingStore(t)
	legacy, err := PersistInputWithMeta(legacyStore, input, nil, nil, prefs, transcript.InputMeta{Settings: requested, UI: ui})
	if err != nil {
		t.Fatal(err)
	}
	legacyData, _ := os.ReadFile(legacyPath)
	legacyRecord, _, _ := strings.Cut(string(legacyData[legacy.MessageOffset:]), "\n")
	if legacy.Settings != (transcript.SettingsMeta{}) || !strings.Contains(legacyRecord, `"text":"second"`) {
		t.Fatalf("legacy = %+v, record %s", legacy, legacyRecord)
	}
}

// The offer and the facts are copied when the call starts: the caller's structs are never
// written to and the result is its own value.
func TestPersistInitiatingInputDoesNotChangeTheCallersFacts(t *testing.T) {
	store, _ := initiatingStore(t)
	prepared := &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, ModelRef: "claude-x", Provider: "anthropic", Model: "claude-x"}
	meta := transcript.InputMeta{Settings: &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias"}}
	persisted, err := PersistInitiatingInputWithMeta(store, json.RawMessage(`"hello"`), nil, nil, transcript.MetadataPreferences{TurnSettings: true}, meta, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ModelRef != "claude-x" || meta.Settings.ModelRef != "alias" {
		t.Fatalf("the caller's facts were changed: %+v %+v", prepared, meta.Settings)
	}
	// The selector equal to the model is not stored, so the result differs from the offer.
	if persisted.Settings.ModelRef != "" || persisted.Settings.Model != "claude-x" {
		t.Fatalf("settings = %+v", persisted.Settings)
	}
	persisted.Settings.Model = "changed"
	if prepared.Model != "claude-x" {
		t.Fatal("the result shares memory with the offer")
	}
}

// Input with no visible message reports no offset and no settings, and no offer is a plain
// requested write.
func TestPersistInitiatingInputWithoutAMessageOrAnOffer(t *testing.T) {
	store, _ := initiatingStore(t)
	prefs := transcript.MetadataPreferences{TurnSettings: true}
	facts := transcript.InputMeta{Settings: &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias"}}
	none, err := PersistInitiatingInputWithMeta(store, json.RawMessage(`[{"type":"message","role":"developer","content":[{"type":"input_text","text":"ctx"}]}]`), nil, nil, prefs, facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if none.HasMessage || none.MessageOffset != 0 || none.Settings != (transcript.SettingsMeta{}) {
		t.Fatalf("no visible message: %+v", none)
	}
	plain, err := PersistInitiatingInputWithMeta(store, json.RawMessage(`"hello"`), nil, nil, prefs, facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Settings != *facts.Settings || !plain.HasMessage {
		t.Fatalf("plain = %+v, want the requested settings", plain)
	}
	if _, err := PersistInitiatingInputWithMeta(nil, json.RawMessage(`"x"`), nil, nil, prefs, facts, nil); err == nil {
		t.Fatal("a nil store must be refused")
	}
}
