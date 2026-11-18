package transcript

import (
	"encoding/json"
	"strings"
	"testing"
)

const testStoredAt = "2026-11-13T07:01:02.345Z"

func metaRecord(meta string) []byte {
	return []byte(`{"type":"message","role":"user","content":"x","` + MetaField + `":` + meta + `}`)
}

func TestReadMetaReadsEachPartOnItsOwn(t *testing.T) {
	full := `{"stored_at":"` + testStoredAt + `",` +
		`"settings":{"version":1,"scope":"requested","model_ref":"alias@none","reasoning":{"effort":"none"},"mode":"plan","profile":"p","app_version":"v"},` +
		`"ui":{"version":1,"turn_id":"turn_1","client_message_id":"c-1","kind":"steer","later":true},"execution":{"version":9}}`
	got := ReadMeta(metaRecord(full))
	want := RecordMeta{
		StoredAt: testStoredAt,
		Settings: &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "alias@none", ReasoningEffort: "none", Mode: MetaModePlan},
		UI:       &UIMeta{TurnID: "turn_1", ClientMessageID: "c-1", Kind: MetaKindSteer},
	}
	assertRecordMeta(t, "full", got, want)
	if decoded := DecodeMeta(json.RawMessage(full)); !sameRecordMeta(decoded, want) {
		t.Fatalf("DecodeMeta = %+v", decoded)
	}

	goodUI := `"ui":{"version":1,"turn_id":"turn_1"}`
	goodSettings := `"settings":{"version":1,"scope":"prepared_primary"}`
	stamp := `"stored_at":"` + testStoredAt + `"`
	for name, test := range map[string]struct {
		meta string
		want RecordMeta
	}{
		"bad settings keeps siblings": {`{` + stamp + `,"settings":"high",` + goodUI + `}`,
			RecordMeta{StoredAt: testStoredAt, UI: &UIMeta{TurnID: "turn_1"}}},
		"settings version 2": {`{` + stamp + `,"settings":{"version":2,"scope":"requested"},` + goodUI + `}`,
			RecordMeta{StoredAt: testStoredAt, UI: &UIMeta{TurnID: "turn_1"}}},
		"settings without version": {`{"settings":{"scope":"requested"}}`, RecordMeta{}},
		"settings unknown scope": {`{"settings":{"version":1,"scope":"actual","model_ref":"m"},` + goodUI + `}`,
			RecordMeta{UI: &UIMeta{TurnID: "turn_1"}}},
		"bad ui keeps siblings": {`{` + stamp + `,"ui":[1],` + goodSettings + `}`,
			RecordMeta{StoredAt: testStoredAt, Settings: &SettingsMeta{Scope: MetaScopePreparedPrimary}}},
		"ui version string": {`{"ui":{"version":"1","turn_id":"t"},` + goodSettings + `}`,
			RecordMeta{Settings: &SettingsMeta{Scope: MetaScopePreparedPrimary}}},
		"bad stored_at keeps siblings": {`{"stored_at":5,` + goodSettings + `,` + goodUI + `}`,
			RecordMeta{Settings: &SettingsMeta{Scope: MetaScopePreparedPrimary}, UI: &UIMeta{TurnID: "turn_1"}}},
		"stored_at not a time": {`{"stored_at":"yesterday",` + goodUI + `}`, RecordMeta{UI: &UIMeta{TurnID: "turn_1"}}},
		"malformed known fields left out alone": {`{"settings":{"version":1,"scope":"requested","model_ref":7,"reasoning":"high","mode":"fast"},` +
			`"ui":{"version":1,"turn_id":"","client_message_id":"bad\u0001","kind":"robot"}}`,
			RecordMeta{Settings: &SettingsMeta{Scope: MetaScopeRequested}, UI: &UIMeta{}}},
		"effort not a string": {`{"settings":{"version":1,"scope":"requested","model_ref":"m","reasoning":{"effort":false,"budget":3}}}`,
			RecordMeta{Settings: &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "m"}}},
		"overlong client token": {`{"ui":{"version":1,"turn_id":"t","client_message_id":"` + strings.Repeat("a", ClientMessageIDMaxBytes+1) + `"}}`,
			RecordMeta{UI: &UIMeta{TurnID: "t"}}},
		"envelope not an object": {`[{"stored_at":"` + testStoredAt + `"}]`, RecordMeta{}},
		"envelope null":          {`null`, RecordMeta{}},
	} {
		assertRecordMeta(t, name, ReadMeta(metaRecord(test.meta)), test.want)
	}
	for name, record := range map[string]string{
		"no meta":    `{"type":"message"}`,
		"torn":       `{"type":"message","__agent_meta":{"stored_at":"` + testStoredAt + `"}`,
		"not object": `[1]`,
		"empty":      ``,
	} {
		assertRecordMeta(t, name, ReadMeta([]byte(record)), RecordMeta{})
	}
	if got := DecodeMeta(json.RawMessage(`{"stored_at":"` + testStoredAt)); !sameRecordMeta(got, RecordMeta{}) {
		t.Fatalf("invalid raw value decoded %+v", got)
	}
}

func TestReadMetaUsesTheFixedEnvelopeCeiling(t *testing.T) {
	// A meta value of exactly n bytes: a padding sibling sized so the whole value is n long.
	sized := func(n int) string {
		head := `{"stored_at":"` + testStoredAt + `","ui":{"version":1,"turn_id":"t"},"pad":"`
		return head + strings.Repeat("x", n-len(head)-2) + `"}`
	}
	atCeiling := sized(MetaEnvelopeMaxBytes)
	if len(atCeiling) != MetaEnvelopeMaxBytes {
		t.Fatalf("sized %d", len(atCeiling))
	}
	// Read whatever the writer cap is (larger than the 4096 default): the ceiling is fixed.
	assertRecordMeta(t, "at the ceiling", ReadMeta(metaRecord(atCeiling)),
		RecordMeta{StoredAt: testStoredAt, UI: &UIMeta{TurnID: "t"}})
	assertRecordMeta(t, "one over the ceiling", ReadMeta(metaRecord(sized(MetaEnvelopeMaxBytes+1))), RecordMeta{})
	assertRecordMeta(t, "decoded over the ceiling", DecodeMeta(json.RawMessage(sized(MetaEnvelopeMaxBytes+1))), RecordMeta{})
	// The raw MetaValue contract is unchanged: its own cap, default 4096.
	if _, ok := MetaValue(metaRecord(sized(DefaultMetaMaxBytes+1)), MetaStoredAt, 0); ok {
		t.Fatal("MetaValue read over its default cap")
	}
	if _, ok := MetaValue(metaRecord(sized(DefaultMetaMaxBytes)), MetaStoredAt, 0); !ok {
		t.Fatal("MetaValue did not read at its default cap")
	}
}

func TestEncodeRecordMetaKeepsStoredAtThenUIThenSettingsWhole(t *testing.T) {
	ui := &UIMeta{TurnID: "turn_" + strings.Repeat("u", 20), ClientMessageID: "client-1", Kind: MetaKindUser}
	settings := &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "models/" + strings.Repeat("m", 60) + ".json", ReasoningEffort: "high", Mode: MetaModeNormal}
	full := encodeRecordMeta(testStoredAt, ui, settings, MetaEnvelopeMaxBytes)
	wantFull := `{"stored_at":"` + testStoredAt + `","settings":{"version":1,"scope":"requested","model_ref":"` + settings.ModelRef +
		`","reasoning":{"effort":"high"},"mode":"normal"},"ui":{"version":1,"turn_id":"` + ui.TurnID + `","client_message_id":"client-1","kind":"user"}}`
	if string(full) != wantFull {
		t.Fatalf("full = %s", full)
	}
	if !json.Valid(full) {
		t.Fatal("full is not JSON")
	}
	stampUI := encodeRecordMeta(testStoredAt, ui, nil, MetaEnvelopeMaxBytes)
	stampOnly := encodeRecordMeta(testStoredAt, nil, nil, MetaEnvelopeMaxBytes)
	if len(full) > DefaultMetaMaxBytes || len(stampUI) <= 64 {
		t.Fatalf("test sizes: full %d, stamp+ui %d", len(full), len(stampUI))
	}
	for name, test := range map[string]struct {
		maxBytes int
		want     []byte
	}{
		"default":               {0, full},
		"maximum":               {MetaEnvelopeMaxBytes, full},
		"above the ceiling":     {MetaEnvelopeMaxBytes * 2, full},
		"full exactly":          {len(full), full},
		"full one over":         {len(full) - 1, stampUI},
		"stored_at+ui exactly":  {len(stampUI), stampUI},
		"stored_at+ui one over": {len(stampUI) - 1, stampOnly},
		"minimum":               {64, stampOnly},
		"stored_at exactly":     {len(stampOnly), stampOnly},
		"stored_at one over":    {len(stampOnly) - 1, nil},
	} {
		if got := encodeRecordMeta(testStoredAt, ui, settings, test.maxBytes); string(got) != string(test.want) {
			t.Errorf("%s (cap %d): %s, want %s", name, test.maxBytes, got, test.want)
		}
	}
	// A cap above the protocol ceiling is the ceiling: the reader would not read more.
	huge := &UIMeta{TurnID: strings.Repeat("t", MetaEnvelopeMaxBytes)}
	if got := encodeRecordMeta("", huge, nil, MetaEnvelopeMaxBytes*2); got != nil {
		t.Fatalf("over the ceiling encoded %d bytes", len(got))
	}
	// A lower-priority part that fits is still written when a higher one does not.
	small := &SettingsMeta{Scope: MetaScopeRequested}
	big := &UIMeta{TurnID: strings.Repeat("t", 100)}
	if got := string(encodeRecordMeta(testStoredAt, big, small, 128)); got != `{"stored_at":"`+testStoredAt+`","settings":{"version":1,"scope":"requested"}}` {
		t.Fatalf("settings after a too-long ui: %s", got)
	}
	// Every result is a valid object no longer than the cap, and reads back as written.
	for maxBytes := 1; maxBytes <= len(full)+1; maxBytes++ {
		got := encodeRecordMeta(testStoredAt, ui, settings, maxBytes)
		if got == nil {
			continue
		}
		if len(got) > maxBytes || !json.Valid(got) {
			t.Fatalf("cap %d: %d bytes %s", maxBytes, len(got), got)
		}
	}
	assertRecordMeta(t, "round trip", ReadMeta(metaRecord(string(full))), RecordMeta{StoredAt: testStoredAt, Settings: settings, UI: ui})
}

func TestEncodeRecordMetaCountsEscapingAndNeverShortens(t *testing.T) {
	// Each control byte is one source byte and six encoded bytes.
	escaped := strings.Repeat("\x01", 10) + `"\`
	ui := &UIMeta{TurnID: escaped}
	encodedUI := `{"version":1,"turn_id":"` + strings.Repeat(`\u0001`, 10) + `\"\\"}`
	want := `{"ui":` + encodedUI + `}`
	if got := string(encodeRecordMeta("", ui, nil, len(want))); got != want {
		t.Fatalf("escaped exactly = %s", got)
	}
	if got := encodeRecordMeta("", ui, nil, len(want)-1); got != nil {
		t.Fatalf("escaped one over = %s", got)
	}
	if got := ReadMeta(metaRecord(want)); got.UI == nil || got.UI.TurnID != escaped {
		t.Fatalf("escaped read back %+v", got.UI)
	}
	// A source string longer than the cap is left out before it is encoded, never cut.
	long := strings.Repeat("m", 129)
	got := encodeRecordMeta("", nil, &SettingsMeta{Scope: MetaScopeRequested, ModelRef: long, Mode: MetaModePlan}, 128)
	if string(got) != `{"settings":{"version":1,"scope":"requested","mode":"plan"}}` {
		t.Fatalf("long model_ref = %s", got)
	}
	// Invalid UTF-8 is not replaced: the value is left out.
	got = encodeRecordMeta("", &UIMeta{TurnID: "t\xff", Kind: MetaKindStopHook}, nil, 0)
	if string(got) != `{"ui":{"version":1,"kind":"stop_hook"}}` {
		t.Fatalf("invalid UTF-8 = %s", got)
	}
}

func TestEncodeRecordMetaLeavesOutUnknownValues(t *testing.T) {
	for name, test := range map[string]struct {
		ui       *UIMeta
		settings *SettingsMeta
		want     string
	}{
		"nothing":            {nil, nil, ""},
		"empty ui":           {&UIMeta{}, nil, ""},
		"invalid token only": {&UIMeta{ClientMessageID: "has\nnewline"}, nil, ""},
		"invalid tokens dropped silently": {&UIMeta{TurnID: "t", ClientMessageID: strings.Repeat("a", ClientMessageIDMaxBytes+1), Kind: "robot"}, nil,
			`{"ui":{"version":1,"turn_id":"t"}}`},
		"token at its bound": {&UIMeta{ClientMessageID: strings.Repeat("~", ClientMessageIDMaxBytes)}, nil,
			`{"ui":{"version":1,"client_message_id":"` + strings.Repeat("~", ClientMessageIDMaxBytes) + `"}}`},
		"no scope":         {nil, &SettingsMeta{ModelRef: "m"}, ""},
		"unknown scope":    {nil, &SettingsMeta{Scope: "actual", ModelRef: "m"}, ""},
		"omitted effort":   {nil, &SettingsMeta{Scope: MetaScopeRequested, Mode: "fast"}, `{"settings":{"version":1,"scope":"requested"}}`},
		"explicit none":    {nil, &SettingsMeta{Scope: MetaScopeRequested, ReasoningEffort: "none"}, `{"settings":{"version":1,"scope":"requested","reasoning":{"effort":"none"}}}`},
		"prepared primary": {nil, &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m"}, `{"settings":{"version":1,"scope":"prepared_primary","model_ref":"m"}}`},
	} {
		if got := string(encodeRecordMeta("", test.ui, test.settings, 0)); got != test.want {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
	omitted := ReadMeta(metaRecord(`{"settings":{"version":1,"scope":"requested"}}`))
	none := ReadMeta(metaRecord(`{"settings":{"version":1,"scope":"requested","reasoning":{"effort":"none"}}}`))
	if omitted.Settings.ReasoningEffort != "" || none.Settings.ReasoningEffort != "none" {
		t.Fatalf("omitted %q, none %q", omitted.Settings.ReasoningEffort, none.Settings.ReasoningEffort)
	}
}

func TestValidClientMessageID(t *testing.T) {
	for value, want := range map[string]bool{
		"9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d": true,
		" ~":                                   true,
		strings.Repeat("a", ClientMessageIDMaxBytes):   true,
		strings.Repeat("a", ClientMessageIDMaxBytes+1): false,
		"":      false,
		"a\tb":  false,
		"a\x7f": false,
		"é":     false,
	} {
		if got := ValidClientMessageID(value); got != want {
			t.Errorf("%q: %v, want %v", value, got, want)
		}
	}
}

func TestEncodeRecordMetaWithOnlyStoredAtIsTheLegacyEncoding(t *testing.T) {
	for _, maxBytes := range []int{1, 39, 40, 41, 64, DefaultMetaMaxBytes, MetaEnvelopeMaxBytes} {
		legacy := encodeMeta(testStoredAt, maxBytes)
		if got := encodeRecordMeta(testStoredAt, nil, nil, maxBytes); string(got) != string(legacy) {
			t.Errorf("cap %d: %s, legacy %s", maxBytes, got, legacy)
		}
	}
	// The composite value stays the last member of a user record, so the tail locator,
	// DropTrailingMeta and strip-local treat it exactly as the stored_at-only value.
	meta := encodeRecordMeta(testStoredAt, &UIMeta{TurnID: "t", Kind: MetaKindSteer}, &SettingsMeta{Scope: MetaScopeRequested}, 0)
	record, err := persistInputItem([]byte(`{"type":"message","role":"user","content":"x"}`), "b", 0, true, meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(record), `,"`+SessionInputSteerField+`":true,"`+MetaField+`":`+string(meta)+`}`) {
		t.Fatalf("record %s", record)
	}
	dropped, err := DropTrailingMeta(record)
	if err != nil || strings.Contains(string(dropped), MetaField) {
		t.Fatalf("dropped %s, %v", dropped, err)
	}
	if got := ReadMeta(record); got.StoredAt != testStoredAt || got.UI == nil || got.Settings == nil {
		t.Fatalf("read back %+v", got)
	}
}

func sameRecordMeta(got, want RecordMeta) bool {
	if got.StoredAt != want.StoredAt || (got.Settings == nil) != (want.Settings == nil) || (got.UI == nil) != (want.UI == nil) ||
		(got.AnsweringModel == nil) != (want.AnsweringModel == nil) {
		return false
	}
	if got.AnsweringModel != nil && *got.AnsweringModel != *want.AnsweringModel {
		return false
	}
	if got.Settings != nil && *got.Settings != *want.Settings {
		return false
	}
	return got.UI == nil || *got.UI == *want.UI
}

func assertRecordMeta(t *testing.T, name string, got, want RecordMeta) {
	t.Helper()
	if !sameRecordMeta(got, want) {
		t.Errorf("%s: got stored_at %q settings %+v ui %+v; want stored_at %q settings %+v ui %+v",
			name, got.StoredAt, got.Settings, got.UI, want.StoredAt, want.Settings, want.UI)
	}
}
