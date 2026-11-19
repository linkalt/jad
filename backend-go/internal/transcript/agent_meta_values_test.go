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
	record, err := persistInputItem([]byte(`{"type":"message","role":"user","content":"x"}`), "b", 0, true, meta, nil)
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

const preparedHead = `{"version":1,"scope":"prepared_primary"`

func TestPreparedPairEncodesAdditivelyAndRoundTrips(t *testing.T) {
	for name, test := range map[string]struct {
		settings SettingsMeta
		want     string
		read     SettingsMeta // what ReadMeta returns for the bytes
	}{
		"distinct selector kept": {
			SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModeNormal, Provider: "openrouter", Model: "anthropic/claude-3.5-sonnet:beta"},
			preparedHead + `,"model_ref":"alias@high","reasoning":{"effort":"high"},"mode":"normal","provider":"openrouter","model":"anthropic/claude-3.5-sonnet:beta"}`,
			SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModeNormal, Provider: "openrouter", Model: "anthropic/claude-3.5-sonnet:beta"},
		},
		"identical selector omitted": {
			SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "gpt-4o", Provider: "openai", Model: "gpt-4o"},
			preparedHead + `,"provider":"openai","model":"gpt-4o"}`,
			SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"},
		},
		"no selector": {
			SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"},
			preparedHead + `,"provider":"openai","model":"gpt-4o"}`,
			SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"},
		},
		"explicit none effort": {
			SettingsMeta{Scope: MetaScopePreparedPrimary, ReasoningEffort: "none", Provider: "openai", Model: "o3"},
			preparedHead + `,"reasoning":{"effort":"none"},"provider":"openai","model":"o3"}`,
			SettingsMeta{Scope: MetaScopePreparedPrimary, ReasoningEffort: "none", Provider: "openai", Model: "o3"},
		},
		"unset effort": {
			SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "o3"},
			preparedHead + `,"provider":"openai","model":"o3"}`,
			SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "o3"},
		},
	} {
		settings := test.settings
		got := string(encodeRecordMeta("", nil, &settings, 0))
		want := `{"settings":` + test.want + `}`
		if got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
		read := ReadMeta(metaRecord(got))
		if read.Settings == nil || *read.Settings != test.read {
			t.Errorf("%s: read back %+v, want %+v", name, read.Settings, test.read)
		}
	}
}

func TestPreparedPairNeverChangesLegacyRecords(t *testing.T) {
	// Without a valid pair the bytes are exactly the pre-pair encoding, model_ref included,
	// even when it equals the model.
	for name, test := range map[string]struct {
		settings SettingsMeta
		want     string
	}{
		"requested":                    {SettingsMeta{Scope: MetaScopeRequested, ModelRef: "m", ReasoningEffort: "low", Mode: MetaModePlan}, `{"version":1,"scope":"requested","model_ref":"m","reasoning":{"effort":"low"},"mode":"plan"}`},
		"requested with a pair":        {SettingsMeta{Scope: MetaScopeRequested, ModelRef: "m", Provider: "openai", Model: "m"}, `{"version":1,"scope":"requested","model_ref":"m"}`},
		"prepared without a pair":      {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m", ReasoningEffort: "none"}, preparedHead + `,"model_ref":"m","reasoning":{"effort":"none"}}`},
		"prepared provider only":       {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m", Provider: "openai"}, preparedHead + `,"model_ref":"m"}`},
		"prepared model only":          {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m", Model: "m"}, preparedHead + `,"model_ref":"m"}`},
		"prepared invalid provider":    {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m", Provider: "open ai", Model: "m", Mode: MetaModeNormal}, preparedHead + `,"model_ref":"m","mode":"normal"}`},
		"prepared invalid model":       {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "../m", Provider: "openai", Model: "../m"}, preparedHead + `,"model_ref":"../m"}`},
		"prepared pair, empty ref":     {SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "m"}, preparedHead + `,"provider":"openai","model":"m"}`},
		"prepared pair, other ref":     {SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "M", Provider: "openai", Model: "m"}, preparedHead + `,"model_ref":"M","provider":"openai","model":"m"}`},
		"prepared long invalid model":  {SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: strings.Repeat("m", MetaModelMaxBytes+1)}, preparedHead + `}`},
		"prepared long invalid prov":   {SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: strings.Repeat("p", MetaProviderMaxBytes+1), Model: "m"}, preparedHead + `}`},
		"prepared non-UTF-8 identity":  {SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "m\xff"}, preparedHead + `}`},
		"prepared pair, invalid scope": {SettingsMeta{Scope: "actual", Provider: "openai", Model: "m"}, ""},
	} {
		settings := test.settings
		got := encodeSettingsMeta(&settings, MetaEnvelopeMaxBytes)
		if string(got) != test.want {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
}

func TestReadPreparedPairIsStrict(t *testing.T) {
	pair := `"provider":"openai","model":"gpt-4o"`
	prepared := func(extra string) string {
		return `{"settings":{"version":1,"scope":"prepared_primary"` + extra + `}}`
	}
	for name, test := range map[string]struct {
		meta string
		want *SettingsMeta
	}{
		"valid pair":                {prepared(`,` + pair), &SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"}},
		"valid pair, order swapped": {prepared(`,"model":"gpt-4o","provider":"openai"`), &SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"}},
		"requested scope":           {`{"settings":{"version":1,"scope":"requested",` + pair + `}}`, &SettingsMeta{Scope: MetaScopeRequested}},
		"requested keeps legacy":    {`{"settings":{"version":1,"scope":"requested","model_ref":"m","mode":"plan",` + pair + `}}`, &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "m", Mode: MetaModePlan}},
		"scope alone":               {prepared(``), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"provider only":             {prepared(`,"provider":"openai"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"model only":                {prepared(`,"model":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"provider not a string":     {prepared(`,"provider":7,"model":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"model not a string":        {prepared(`,"provider":"openai","model":["gpt-4o"]`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"empty provider":            {prepared(`,"provider":"","model":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"empty model":               {prepared(`,"provider":"openai","model":""`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"invalid provider":          {prepared(`,"provider":"https://x","model":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"invalid model":             {prepared(`,"provider":"openai","model":"/etc/passwd"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"invalid half keeps legacy": {prepared(`,"model_ref":"m","reasoning":{"effort":"none"},"mode":"plan","provider":"openai","model":"a b"`), &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m", ReasoningEffort: "none", Mode: MetaModePlan}},
		"historical identity keys": {prepared(`,"model_ref":"m","profile":"p","model_path":"/x/m.json","modelid":"gpt-4o","provider":"openai","app_version":"v"`),
			&SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "m"}},
		"historical modelid pair":  {prepared(`,"provider":"openai","modelid":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary}},
		"selector is not identity": {prepared(`,"model_ref":"gpt-4o"`), &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "gpt-4o"}},
		"unknown fields ignored":   {prepared(`,` + pair + `,"later":{"x":1}`), &SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"}},
		"wrong version":            {`{"settings":{"version":2,"scope":"prepared_primary",` + pair + `}}`, nil},
		"version string":           {`{"settings":{"version":"1","scope":"prepared_primary",` + pair + `}}`, nil},
		"no version":               {`{"settings":{"scope":"prepared_primary",` + pair + `}}`, nil},
		"unknown scope":            {`{"settings":{"version":1,"scope":"answering",` + pair + `}}`, nil},
		"not an object":            {`{"settings":"prepared_primary"}`, nil},
	} {
		got := ReadMeta(metaRecord(test.meta)).Settings
		if (got == nil) != (test.want == nil) || (got != nil && *got != *test.want) {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
	// The pair is read with its siblings untouched.
	got := ReadMeta(metaRecord(`{"stored_at":"` + testStoredAt + `","settings":{"version":1,"scope":"prepared_primary",` + pair + `},"ui":{"version":1,"turn_id":"t"}}`))
	assertRecordMeta(t, "siblings", got, RecordMeta{StoredAt: testStoredAt,
		Settings: &SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: "gpt-4o"}, UI: &UIMeta{TurnID: "t"}})
}

func TestPreparedIdentifierBounds(t *testing.T) {
	for value, want := range map[string]bool{
		"openai": true, "anthropic": true, "openai-responses": true, "google_vertex": true, "azure.openai": true, "A1": true, "0": true,
		strings.Repeat("a", MetaProviderMaxBytes):   true,
		strings.Repeat("a", MetaProviderMaxBytes+1): false,
		"": false, "-openai": false, ".openai": false, "_x": false, "open ai": false, " openai": false, "openai ": false,
		"open\tai": false, "open\nai": false, "open\x00ai": false, "open\x7fai": false, "openaié": false, "é": false,
		"open/ai": false, "open:ai": false, "https://x": false, "a@b": false, `a\b`: false, "a%2e": false, "a?b": false, `a"b`: false,
	} {
		if got := validMetaProvider(value); got != want {
			t.Errorf("provider %q: %v, want %v", value, got, want)
		}
	}
	for value, want := range map[string]bool{
		"gpt-4o": true, "claude-3-5-sonnet-20241022": true, "o3": true, "gpt-4.1": true, "gemini-2.5-pro": true,
		"anthropic/claude-3.5-sonnet": true, "anthropic/claude-3.5-sonnet:beta": true, "qwen3:30b-a3b": true,
		"us.anthropic.claude-3-5-sonnet-20241022-v2:0": true, "accounts/fireworks/models/llama-v3p1-70b-instruct": true,
		"meta-llama/Llama-3.1-8B": true, "models/gemini-pro": true, "gpt_4+x": true, "a..b": true, "a/b..": true, "a/..b": true, "a/.b": true,
		strings.Repeat("a", MetaModelMaxBytes):   true,
		strings.Repeat("a", MetaModelMaxBytes+1): false,
		"":                                       false, "/": false, "/abs/model": false, "/etc/passwd": false, "../model": false, "a/../b": false, "a/..": false, "..": false,
		".": false, "./m": false, "a/./b": false, "a//b": false, "a/": false, "a/b/": false, "-m": false, ".hidden": false, "_m": false,
		"http://x/m": false, "https://x": false, "file:///m": false, "c:/m": false, `C:\m`: false, `a\b`: false, `a\..\b`: false, `..\m`: false,
		"gpt 4": false, "gpt-4o ": false, " gpt-4o": false, "gpt\t4": false, "gpt\n4": false, "gpt\x00": false, "gpt\x1f": false, "gpt\x7f": false,
		"gpt-é": false, "é": false, "m@high": false, "m%2e%2e": false, "m?x": false, "m#x": false, "~/m": false, `m"`: false, "m\xff": false,
	} {
		if got := validMetaModel(value); got != want {
			t.Errorf("model %q: %v, want %v", value, got, want)
		}
	}
}

func TestPreparedPairRejectsURIShapedModelsOnBothSides(t *testing.T) {
	pair := func(model string) string {
		return `{"version":1,"scope":"prepared_primary","provider":"openai","model":"` + model + `","mode":"plan"}`
	}
	for _, model := range []string{
		"file:/var/private/models/primary.json", "https:/private.example/model", "http:/x/m", "FILE:/var/m", "Https:/x/m",
		"file:private/model.json", "https:private.example/model", "HTTP:x", "File:m", "a:/b", "m:/", "s3:/bucket/model", "ftp:/h/m", "ssh:/host/models/m",
	} {
		if validMetaModel(model) {
			t.Errorf("validMetaModel(%q) = true", model)
		}
		// Write: the pair is left out whole, the other fields are kept.
		got := string(encodeSettingsMeta(&SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: model, Mode: MetaModePlan}, MetaEnvelopeMaxBytes))
		if want := preparedHead + `,"mode":"plan"}`; got != want {
			t.Errorf("write %q: %s, want %s", model, got, want)
		}
		// Read: the same stored value yields no lock, the legacy fields stay.
		read := ReadMeta(metaRecord(`{"settings":` + pair(model) + `}`)).Settings
		if want := (SettingsMeta{Scope: MetaScopePreparedPrimary, Mode: MetaModePlan}); read == nil || *read != want {
			t.Errorf("read %q: %+v, want %+v", model, read, want)
		}
	}
	// Valid tags and namespaces still lock.
	for _, model := range []string{"qwen3:30b-a3b", "anthropic/claude-3.5-sonnet:beta", "us.anthropic.claude-3-5-sonnet-20241022-v2:0", "filemodel", "httpx:1", "file-1:2", "models/file:x"} {
		if !validMetaModel(model) {
			t.Errorf("validMetaModel(%q) = false", model)
		}
		read := ReadMeta(metaRecord(`{"settings":` + pair(model) + `}`)).Settings
		if want := (SettingsMeta{Scope: MetaScopePreparedPrimary, Provider: "openai", Model: model, Mode: MetaModePlan}); read == nil || *read != want {
			t.Errorf("read %q: %+v, want %+v", model, read, want)
		}
	}
}

func TestPreparedPairIsAdmittedWholeUnderTheEnvelopeCap(t *testing.T) {
	ui := &UIMeta{TurnID: "turn_1", Kind: MetaKindUser}
	settings := &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModeNormal,
		Provider: "openrouter", Model: "anthropic/claude-3.5-sonnet"}
	full := encodeRecordMeta(testStoredAt, ui, settings, MetaEnvelopeMaxBytes)
	wantFull := `{"stored_at":"` + testStoredAt + `","settings":` + preparedHead +
		`,"model_ref":"alias@high","reasoning":{"effort":"high"},"mode":"normal","provider":"openrouter","model":"anthropic/claude-3.5-sonnet"},` +
		`"ui":{"version":1,"turn_id":"turn_1","kind":"user"}}`
	if string(full) != wantFull {
		t.Fatalf("full = %s", full)
	}
	stampUI := encodeRecordMeta(testStoredAt, ui, nil, MetaEnvelopeMaxBytes)
	stampOnly := encodeRecordMeta(testStoredAt, nil, nil, MetaEnvelopeMaxBytes)
	for name, test := range map[string]struct {
		maxBytes int
		want     []byte
	}{
		"full exactly":    {len(full), full},
		"full one over":   {len(full) - 1, stampUI},
		"stored_at+ui":    {len(stampUI), stampUI},
		"stored_at alone": {len(stampOnly), stampOnly},
	} {
		if got := encodeRecordMeta(testStoredAt, ui, settings, test.maxBytes); string(got) != string(test.want) {
			t.Errorf("%s (cap %d): %s, want %s", name, test.maxBytes, got, test.want)
		}
	}
	// At every cap the pair is in the stored object whole or not at all, and the stored
	// object reads back either as written or without settings.
	for maxBytes := 1; maxBytes <= len(full)+1; maxBytes++ {
		got := encodeRecordMeta(testStoredAt, ui, settings, maxBytes)
		if got == nil {
			continue
		}
		hasProvider, hasModel := strings.Contains(string(got), `"provider":`), strings.Contains(string(got), `"model":`)
		if hasProvider != hasModel {
			t.Fatalf("cap %d: half a pair in %s", maxBytes, got)
		}
		read := ReadMeta(metaRecord(string(got)))
		if hasProvider && (read.Settings == nil || *read.Settings != *settings) {
			t.Fatalf("cap %d: read back %+v", maxBytes, read.Settings)
		}
		if !hasProvider && read.Settings != nil {
			t.Fatalf("cap %d: settings without a pair in %s", maxBytes, got)
		}
	}
	// A higher-priority part that fits is kept and the pair does not displace it.
	if got := string(encodeRecordMeta("", &UIMeta{TurnID: strings.Repeat("t", 60)}, settings, 100)); !strings.HasPrefix(got, `{"ui":`) || strings.Contains(got, "provider") {
		t.Fatalf("ui before the pair: %s", got)
	}
}

func sameRecordMeta(got, want RecordMeta) bool {
	if got.StoredAt != want.StoredAt || (got.Settings == nil) != (want.Settings == nil) || (got.UI == nil) != (want.UI == nil) {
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
