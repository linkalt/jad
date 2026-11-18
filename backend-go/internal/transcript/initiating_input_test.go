package transcript

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

var (
	initDeveloper = policyDeveloper
	initInvisible = []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":""}]}`)
	initFirst     = []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`)
	initSecond    = []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]}`)
	initFileOnly  = []byte(`{"type":"message","role":"user","content":[{"type":"input_file","file_id":"f1"}]}`)

	initRequested = &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "alias@none", ReasoningEffort: "none", Mode: MetaModePlan}
	initPrepared  = &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModePlan, Provider: "anthropic", Model: "claude-x"}
	initPrefs     = MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}
)

// initBatch: a non-user and an invisible user prefix, two visible user rows and a file-only row.
func initBatch() [][]byte {
	return [][]byte{initDeveloper, initInvisible, initFirst, initSecond, initFileOnly}
}

func lineOffset(lines []string, index int) int64 {
	var offset int64
	for _, line := range lines[:index] {
		offset += int64(len(line)) + 1
	}
	return offset
}

func initMetaOf(line string) string { return policyMetaOf(line) }

// The settings of an initiating batch sit on its first visible user record alone, and the
// result names that same record and the value that was written.
func TestInitiatingAppendPutsTheSettingsOnTheFirstVisibleUserRecord(t *testing.T) {
	journal, store := policyStore(t, false)
	result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initPrepared, initBatch()...)
	if err != nil {
		t.Fatal(err)
	}
	lines := transcriptLines(t, journal.path)
	records := lines
	if len(records) != 5 {
		t.Fatalf("records = %d, want 5", len(records))
	}
	// The first visible user message is batch item 2.
	if !result.HasMessage || result.MessageOffset != lineOffset(lines, 2) {
		t.Fatalf("result = %+v, want the offset %d of item 2", result, lineOffset(lines, 2))
	}
	if !strings.Contains(records[2], `"text":"first"`) {
		t.Fatalf("the offset does not start the first visible record: %s", records[2])
	}
	want := SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModePlan, Provider: "anthropic", Model: "claude-x"}
	if result.Settings != want {
		t.Fatalf("admitted = %+v, want %+v", result.Settings, want)
	}
	wantSettings := `"settings":{"version":1,"scope":"prepared_primary","model_ref":"alias@high","reasoning":{"effort":"high"},"mode":"plan","provider":"anthropic","model":"claude-x"}`
	if got, want := initMetaOf(records[2]), `{`+policyStamp+`,`+wantSettings+`,`+policyUIJS+`}`; got != want {
		t.Fatalf("representative meta = %s\nwant %s", got, want)
	}
	// Siblings carry the same time and ui hint and no settings; the non-user item nothing.
	for _, index := range []int{1, 3, 4} {
		if got, want := initMetaOf(records[index]), `{`+policyStamp+`,`+policyUIJS+`}`; got != want {
			t.Errorf("item %d meta = %s, want %s", index, got, want)
		}
	}
	if got := initMetaOf(records[0]); got != "" {
		t.Errorf("non-user item carries meta %s", got)
	}
	if n := strings.Count(strings.Join(records, "\n"), `"settings"`); n != 1 {
		t.Errorf("settings written %d times, want once", n)
	}
	// The same fixture through the legacy path keeps its meaning: every user record carries
	// the settings and the last visible record is the offset.
	legacyJournal, legacyStore := policyStore(t, false)
	legacy, err := legacyStore.AppendInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initBatch()...)
	if err != nil {
		t.Fatal(err)
	}
	legacyLines := transcriptLines(t, legacyJournal.path)
	if legacy.MessageOffset != lineOffset(legacyLines, 4) || legacy.Settings != (SettingsMeta{}) {
		t.Fatalf("legacy result = %+v, want the last visible offset and no settings", legacy)
	}
	if n := strings.Count(strings.Join(legacyLines, "\n"), `"settings"`); n != 4 {
		t.Errorf("legacy settings written %d times, want on each of the 4 user records", n)
	}
}

// The provider never sees any of the local fields, the locked pair included.
func TestInitiatingAppendReplayStripsTheLocalFields(t *testing.T) {
	_, store := policyStore(t, true)
	if _, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initPrepared, initBatch()...); err != nil {
		t.Fatal(err)
	}
	items, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("items = %d, want 5", len(items))
	}
	for _, item := range items {
		for _, leak := range []string{"__agent", "claude-x", "anthropic", "prepared_primary", "stored_at"} {
			if bytes.Contains(item, []byte(leak)) {
				t.Errorf("replayed item carries %q: %s", leak, item)
			}
		}
	}
}

// Each preference stays its own: settings off keeps the rest, ui off keeps the rest, and the
// time follows its own flag. The representative offset does not depend on any of them.
func TestInitiatingAppendHonoursEachPreferenceIndependently(t *testing.T) {
	cases := []struct {
		name     string
		prefs    MetadataPreferences
		meta     string
		settings bool
	}{
		{"turn_settings off", MetadataPreferences{UserTimestamp: true, UIHints: true}, `{` + policyStamp + `,` + policyUIJS + `}`, false},
		{"ui_hints off", MetadataPreferences{UserTimestamp: true, TurnSettings: true}, "", true},
		{"user_timestamp off", MetadataPreferences{TurnSettings: true, UIHints: true}, "", true},
		{"all off", MetadataPreferences{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			journal, store := policyStore(t, false)
			result, err := store.AppendInitiatingInputItemsWithMeta(tc.prefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initPrepared, initBatch()...)
			if err != nil {
				t.Fatal(err)
			}
			lines := transcriptLines(t, journal.path)
			if !result.HasMessage || result.MessageOffset != lineOffset(lines, 2) {
				t.Fatalf("result = %+v, want the offset of item 2", result)
			}
			rep := initMetaOf(lines[2])
			if tc.settings != strings.Contains(rep, `"settings"`) {
				t.Fatalf("representative meta %q, settings expected: %v", rep, tc.settings)
			}
			if tc.settings != (result.Settings.Provider == "anthropic") {
				t.Fatalf("result settings %+v disagree with the record %q", result.Settings, rep)
			}
			if !tc.settings && result.Settings != (SettingsMeta{}) {
				t.Fatalf("settings reported although none were written: %+v", result.Settings)
			}
			if tc.meta != "" && rep != tc.meta {
				t.Fatalf("representative meta = %s, want %s", rep, tc.meta)
			}
			if strings.Contains(rep, `"ui"`) != tc.prefs.UIHints || strings.Contains(rep, "stored_at") != tc.prefs.UserTimestamp {
				t.Fatalf("representative meta %q does not follow ui=%v time=%v", rep, tc.prefs.UIHints, tc.prefs.UserTimestamp)
			}
			if strings.Contains(initMetaOf(lines[3]), `"settings"`) {
				t.Fatalf("a sibling carries settings: %s", lines[3])
			}
			if got := initMetaOf(lines[3]); strings.Contains(got, `"ui"`) != tc.prefs.UIHints {
				t.Fatalf("sibling meta %q does not follow ui=%v", got, tc.prefs.UIHints)
			}
		})
	}
}

// An offer without its complete valid pair is not a lock: the requested settings are written
// exactly as every other append writes them.
func TestInitiatingAppendFallsBackToTheRequestedSettings(t *testing.T) {
	offers := map[string]*SettingsMeta{
		"absent":          nil,
		"requested scope": {Scope: MetaScopeRequested, Provider: "anthropic", Model: "claude-x"},
		"no model":        {Scope: MetaScopePreparedPrimary, Provider: "anthropic"},
		"no provider":     {Scope: MetaScopePreparedPrimary, Model: "claude-x"},
		"url model":       {Scope: MetaScopePreparedPrimary, Provider: "anthropic", Model: "https://x/y"},
		"bad provider":    {Scope: MetaScopePreparedPrimary, Provider: "a b", Model: "claude-x"},
		"no scope":        {Provider: "anthropic", Model: "claude-x"},
	}
	for name, offer := range offers {
		t.Run(name, func(t *testing.T) {
			journal, store := policyStore(t, true)
			legacyJournal, legacyStore := policyStore(t, true)
			facts := InputMeta{Settings: initRequested, UI: policyUIFacts}
			result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, facts, offer, initFirst)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := legacyStore.AppendInputItemsWithMeta(initPrefs, facts, initFirst); err != nil {
				t.Fatal(err)
			}
			got := transcriptLines(t, journal.path)[0]
			if want := transcriptLines(t, legacyJournal.path)[0]; stripBatchID(got) != stripBatchID(want) {
				t.Fatalf("record = %s\nlegacy = %s", got, want)
			}
			if result.Settings != *initRequested {
				t.Fatalf("admitted = %+v, want the requested settings", result.Settings)
			}
		})
	}
}

// stripBatchID removes the random batch ID so two appends of the same record compare.
func stripBatchID(line string) string {
	start := strings.Index(line, SessionInputBatchIDField)
	if start < 0 {
		return line
	}
	end := strings.Index(line[start:], `,"`+SessionInputBatchIndexField)
	return line[:start] + line[start+end:]
}

// The pair, the selector equal to the model and the cap interact in the value that is read
// back: that is what the result reports, never what was offered.
func TestInitiatingAppendReportsTheNormalizedAdmittedValue(t *testing.T) {
	_, store := policyStore(t, false)
	offer := &SettingsMeta{Scope: MetaScopePreparedPrimary, ModelRef: "claude-x", Provider: "anthropic", Model: "claude-x", ReasoningEffort: "low"}
	result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{}, offer, initFirst)
	if err != nil {
		t.Fatal(err)
	}
	want := SettingsMeta{Scope: MetaScopePreparedPrimary, ReasoningEffort: "low", Provider: "anthropic", Model: "claude-x"}
	if result.Settings != want {
		t.Fatalf("admitted = %+v, want %+v (the selector equal to the model is omitted)", result.Settings, want)
	}
}

// Under a tight cap the prepared offer is dropped whole before the requested settings are, and
// the requested ones before nothing: the result and the record always agree.
func TestInitiatingAppendUnderATightCap(t *testing.T) {
	facts := InputMeta{Settings: initRequested, UI: policyUIFacts}
	stamp := "2026-11-13T07:01:02.345Z"
	withRequested := len(encodeRecordMeta(stamp, policyUIFacts, initRequested, MetaEnvelopeMaxBytes))
	withPrepared := len(encodeRecordMeta(stamp, policyUIFacts, initPrepared, MetaEnvelopeMaxBytes))
	withoutSettings := len(encodeRecordMeta(stamp, policyUIFacts, nil, MetaEnvelopeMaxBytes))
	if !(withoutSettings < withRequested && withRequested < withPrepared) {
		t.Fatalf("fixture sizes %d %d %d are not increasing", withoutSettings, withRequested, withPrepared)
	}
	cases := []struct {
		name    string
		cap     int
		want    SettingsMeta
		meta    string
		hasMeta bool
	}{
		{"prepared fits", withPrepared, *initPrepared, `"provider":"anthropic"`, true},
		{"only requested fits", withPrepared - 1, *initRequested, `"scope":"requested"`, true},
		{"requested fits exactly", withRequested, *initRequested, `"scope":"requested"`, true},
		{"neither fits", withRequested - 1, SettingsMeta{}, "", false},
		{"stamp and ui only", withoutSettings, SettingsMeta{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			journal, store := policyStore(t, false)
			prefs := initPrefs
			prefs.MaxBytes = tc.cap
			result, err := store.AppendInitiatingInputItemsWithMeta(prefs, facts, initPrepared, initFirst)
			if err != nil {
				t.Fatal(err)
			}
			rep := initMetaOf(transcriptLines(t, journal.path)[0])
			if result.Settings != tc.want || !result.HasMessage {
				t.Fatalf("result = %+v, want settings %+v", result, tc.want)
			}
			if tc.hasMeta != strings.Contains(rep, `"settings"`) || (tc.meta != "" && !strings.Contains(rep, tc.meta)) {
				t.Fatalf("record meta %s, want settings %v containing %q", rep, tc.hasMeta, tc.meta)
			}
			if !strings.Contains(rep, "stored_at") || !strings.Contains(rep, `"ui"`) || len(rep) > tc.cap {
				t.Fatalf("record meta %s lost the time or ui or exceeds the cap %d", rep, tc.cap)
			}
		})
	}
}

// A batch with no visible user message writes no settings and reports no offset and no
// settings; the user records in it still carry the shared time and ui hint.
func TestInitiatingAppendWithoutAVisibleUserMessage(t *testing.T) {
	journal, store := policyStore(t, false)
	result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initPrepared, initDeveloper, initInvisible)
	if err != nil {
		t.Fatal(err)
	}
	if result != (InputAppendResult{}) {
		t.Fatalf("result = %+v, want zero", result)
	}
	records := transcriptLines(t, journal.path)
	if got, want := initMetaOf(records[1]), `{`+policyStamp+`,`+policyUIJS+`}`; got != want {
		t.Fatalf("invisible user meta = %s, want %s", got, want)
	}
	if strings.Contains(strings.Join(records, "\n"), `"settings"`) {
		t.Fatal("settings written without a visible user message")
	}
}

// Offset zero is a real offset only with HasMessage; an empty append reports neither.
func TestInitiatingAppendReportsAbsenceOnlyThroughHasMessage(t *testing.T) {
	_, store := policyStore(t, false)
	empty, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested}, initPrepared)
	if err != nil || empty != (InputAppendResult{}) {
		t.Fatalf("empty append = %+v, %v", empty, err)
	}
}

// A refused batch writes nothing and reports nothing.
func TestInitiatingAppendFailureLeavesNoRecordAndNoResult(t *testing.T) {
	journal, store := policyStore(t, false)
	if err := store.AppendInputItems(initDeveloper); err != nil {
		t.Fatal(err)
	}
	before := transcriptLines(t, journal.path)
	reserved := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"x"}],"__agent_meta":{}}`)
	result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested}, initPrepared, initFirst, reserved)
	if err == nil {
		t.Fatal("a reserved field must be refused")
	}
	if result != (InputAppendResult{}) {
		t.Fatalf("result = %+v on failure", result)
	}
	if after := transcriptLines(t, journal.path); len(after) != len(before) {
		t.Fatalf("a refused batch wrote %d records", len(after)-len(before))
	}
}

// The steer and legacy appends keep their last-visible offset, write no initiating settings
// and report none.
func TestLegacyAndSteerAppendsKeepTheirLastOffsetAndReportNoSettings(t *testing.T) {
	journal, store := policyStore(t, true)
	legacy, err := store.AppendInputItemsAt(initFirst, initSecond)
	if err != nil {
		t.Fatal(err)
	}
	steer, err := store.AppendSteerInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested, UI: policyUIFacts}, initFirst, initSecond)
	if err != nil {
		t.Fatal(err)
	}
	lines := transcriptLines(t, journal.path)
	if legacy.MessageOffset != lineOffset(lines, 1) || steer.MessageOffset != lineOffset(lines, 3) {
		t.Fatalf("offsets legacy %d steer %d, want the last visible rows %d and %d", legacy.MessageOffset, steer.MessageOffset, lineOffset(lines, 1), lineOffset(lines, 3))
	}
	if legacy.Settings != (SettingsMeta{}) || steer.Settings != (SettingsMeta{}) {
		t.Fatalf("settings reported: %+v %+v", legacy.Settings, steer.Settings)
	}
	if got := initMetaOf(lines[0]); got != `{`+policyStamp+`}` {
		t.Fatalf("legacy meta = %s", got)
	}
}

// The append takes its own copies of the offered facts, so a caller that reuses its structs
// cannot change what is written or reported. The store clock is read synchronously after the
// public entry made its copies and before the settings and ui hint are encoded, so the caller's
// structs are edited there; no scheduling is involved. The ordering of those copies before the
// store lock is a property of the production calls, not something this test detects.
func TestInitiatingAppendIgnoresTheCallersLaterEditsToItsFacts(t *testing.T) {
	cases := []struct {
		name     string
		prepared *SettingsMeta
		want     SettingsMeta
		inRecord string
	}{
		{"prepared offer wins", initPrepared, *initPrepared, `"provider":"anthropic"`},
		{"requested settings fallback", nil, *initRequested, `"model_ref":"alias@none"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			journal, store := policyStore(t, true)
			at := store.now()
			var offer *SettingsMeta
			if tc.prepared != nil {
				copied := *tc.prepared
				offer = &copied
			}
			requested := *initRequested
			ui := *policyUIFacts
			edited := false
			store.now = func() time.Time {
				edited = true
				if offer != nil {
					offer.Provider, offer.Model, offer.ModelRef = "other", "other", "other"
				}
				requested.ModelRef, requested.ReasoningEffort = "changed", "changed"
				ui.TurnID, ui.ClientMessageID = "changed", "changed"
				return at
			}
			result, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: &requested, UI: &ui}, offer, initFirst)
			if err != nil {
				t.Fatal(err)
			}
			if !edited {
				t.Fatal("the clock callback did not run, so no edit was made")
			}
			if result.Settings != tc.want {
				t.Fatalf("result = %+v follows the caller's edit, want %+v", result.Settings, tc.want)
			}
			rep := initMetaOf(transcriptLines(t, journal.path)[0])
			if strings.Contains(rep, "other") || strings.Contains(rep, "changed") {
				t.Fatalf("record %s follows the caller's edit", rep)
			}
			if !strings.Contains(rep, tc.inRecord) || !strings.Contains(rep, `"turn_id":"turn_1"`) {
				t.Fatalf("record %s lost the original facts", rep)
			}
		})
	}
}

// One time for the whole batch: the clock is read once, so the representative and its siblings
// carry the same stored_at even when the clock moves between reads.
func TestInitiatingAppendReadsTheClockOncePerBatch(t *testing.T) {
	journal, store := policyStore(t, false)
	base := store.now()
	calls := 0
	store.now = func() time.Time {
		calls++
		return base.Add(time.Duration(calls) * time.Second)
	}
	if _, err := store.AppendInitiatingInputItemsWithMeta(initPrefs, InputMeta{Settings: initRequested}, initPrepared, initFirst, initSecond, initFileOnly); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("the clock was read %d times, want once", calls)
	}
	stamps := map[string]bool{}
	for _, line := range transcriptLines(t, journal.path) {
		meta := initMetaOf(line)
		start := strings.Index(meta, `"stored_at":"`)
		stamps[meta[start:start+len(`"stored_at":"`)+24]] = true
	}
	if len(stamps) != 1 {
		t.Fatalf("stored_at values = %v, want one", stamps)
	}
}
