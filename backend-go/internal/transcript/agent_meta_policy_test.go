package transcript

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TurnStoreOptions is compared by the resolver for shared stores: the legacy defaults must stay
// comparable values.
var _ = TurnStoreOptions{} == TurnStoreOptions{}

var (
	policyUser       = []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}`)
	policyOutput     = []byte(`{"type":"function_call_output","call_id":"c","output":"x"}`)
	policyDeveloper  = []byte(`{"type":"message","role":"developer","content":[{"type":"input_text","text":"ctx"}]}`)
	policyUIFacts    = &UIMeta{TurnID: "turn_1", ClientMessageID: "c-1", Kind: MetaKindUser}
	policySetFacts   = &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "alias@none", ReasoningEffort: "none", Mode: MetaModePlan}
	policyStamp      = `"stored_at":"2026-11-13T07:01:02.345Z"`
	policySettingsJS = `"settings":{"version":1,"scope":"requested","model_ref":"alias@none","reasoning":{"effort":"none"},"mode":"plan"}`
	policyUIJS       = `"ui":{"version":1,"turn_id":"turn_1","client_message_id":"c-1","kind":"user"}`
)

func policyMetaOf(line string) string {
	_, meta, found := strings.Cut(line, `,"`+MetaField+`":`)
	if !found {
		return ""
	}
	return strings.TrimSuffix(meta, "}")
}

func policyStore(t *testing.T, timestamp bool) (*Journal, *TurnStore) {
	t.Helper()
	at := time.Date(2026, 11, 13, 7, 1, 2, 345_000_000, time.UTC)
	journal, store := newTestTurnStore(t, t.TempDir(), DurabilityProcess, ResponseMetadataMinimal)
	store.options.UserTimestamp = timestamp
	store.now = func() time.Time { return at }
	return journal, store
}

// The legacy appends keep writing the stored time only, whatever the new API offers, and an
// explicit call leaves the store's own options untouched.
func TestLegacyAppendsWriteTheStoredTimeOnly(t *testing.T) {
	journal, store := policyStore(t, true)
	before := store.options
	if _, err := store.AppendInputItemsWithMeta(MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 64}, InputMeta{Settings: policySetFacts, UI: policyUIFacts}, policyUser); err != nil {
		t.Fatal(err)
	}
	if store.options != before {
		t.Fatalf("options changed: %+v, was %+v", store.options, before)
	}
	if err := store.AppendInputItems(policyUser); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendInputItemsAt(policyUser); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendSteerInputItemsAt(policyUser); err != nil {
		t.Fatal(err)
	}
	lines := transcriptLines(t, journal.path)
	for index, line := range lines[1:] {
		if got := policyMetaOf(line); got != `{`+policyStamp+`}` {
			t.Errorf("legacy record %d: meta %q", index, got)
		}
	}
}

func TestLegacyCapDropsTheStoredTimeThatDoesNotFit(t *testing.T) {
	journal, store := policyStore(t, true)
	store.options.MetaMaxBytes = 39
	if err := store.AppendInputItems(policyUser); err != nil {
		t.Fatal(err)
	}
	if lines := transcriptLines(t, journal.path); strings.Contains(lines[0], MetaField) {
		t.Fatalf("over-cap legacy stamp written: %s", lines[0])
	}
}

// The preferences are complete: all-off is off even on a store with the timestamp on and with
// every fact supplied; each flag selects only its own part.
func TestExplicitPreferencesAreCompleteAndIndependent(t *testing.T) {
	facts := InputMeta{Settings: policySetFacts, UI: policyUIFacts}
	for name, test := range map[string]struct {
		preferences MetadataPreferences
		facts       InputMeta
		want        string
	}{
		"all off, facts given":    {MetadataPreferences{}, facts, ""},
		"all off, cap given":      {MetadataPreferences{MaxBytes: 4096}, facts, ""},
		"timestamp only":          {MetadataPreferences{UserTimestamp: true}, facts, `{` + policyStamp + `}`},
		"settings only":           {MetadataPreferences{TurnSettings: true}, facts, `{` + policySettingsJS + `}`},
		"ui only":                 {MetadataPreferences{UIHints: true}, facts, `{` + policyUIJS + `}`},
		"settings and ui":         {MetadataPreferences{TurnSettings: true, UIHints: true}, facts, `{` + policySettingsJS + `,` + policyUIJS + `}`},
		"all":                     {MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}, facts, `{` + policyStamp + `,` + policySettingsJS + `,` + policyUIJS + `}`},
		"ui enabled, none given":  {MetadataPreferences{UIHints: true, UserTimestamp: true}, InputMeta{Settings: policySetFacts}, `{` + policyStamp + `}`},
		"enabled, nothing given":  {MetadataPreferences{TurnSettings: true, UIHints: true}, InputMeta{}, ""},
		"malformed fact is left":  {MetadataPreferences{UIHints: true}, InputMeta{UI: &UIMeta{TurnID: "t\xff", Kind: MetaKindSteer}}, `{"ui":{"version":1,"kind":"steer"}}`},
		"unknown scope is left":   {MetadataPreferences{TurnSettings: true, UserTimestamp: true}, InputMeta{Settings: &SettingsMeta{Scope: "actual"}}, `{` + policyStamp + `}`},
		"negative cap is default": {MetadataPreferences{UserTimestamp: true, MaxBytes: -5}, InputMeta{}, `{` + policyStamp + `}`},
	} {
		for _, steer := range []bool{false, true} {
			journal, store := policyStore(t, true) // the store's own timestamp option is on
			var err error
			if steer {
				_, err = store.AppendSteerInputItemsWithMeta(test.preferences, test.facts, policyUser)
			} else {
				_, err = store.AppendInputItemsWithMeta(test.preferences, test.facts, policyUser)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			line := transcriptLines(t, journal.path)[0]
			if got := policyMetaOf(line); got != test.want {
				t.Errorf("%s (steer %v): meta %q, want %q", name, steer, got, test.want)
			}
			if steer && !strings.Contains(line, `,"`+SessionInputSteerField+`":true`) {
				t.Errorf("%s: no steer marker: %s", name, line)
			}
			if test.want != "" && !strings.HasSuffix(line, `"`+MetaField+`":`+test.want+`}`) {
				t.Errorf("%s: meta is not last: %s", name, line)
			}
		}
	}
	// The store without its own timestamp option writes it when the caller asks.
	journal, store := policyStore(t, false)
	if _, err := store.AppendInputItemsWithMeta(MetadataPreferences{UserTimestamp: true}, InputMeta{}, policyUser); err != nil {
		t.Fatal(err)
	}
	if got := policyMetaOf(transcriptLines(t, journal.path)[0]); got != `{`+policyStamp+`}` {
		t.Fatalf("neutral store, explicit timestamp: %q", got)
	}
}

// One batch: every user message shares the captured value, other records get none, and the
// result's offset and HasMessage are those of the legacy append.
func TestExplicitBatchSharesOneValueAndKeepsTheLegacyResult(t *testing.T) {
	var calls int
	journal, store := policyStore(t, false)
	at := store.now()
	store.now = func() time.Time { calls++; return at.Add(time.Duration(calls) * time.Second) }
	preferences := MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}
	items := [][]byte{policyUser, policyOutput, policyDeveloper, policyUser}
	got, err := store.AppendInputItemsWithMeta(preferences, InputMeta{Settings: policySetFacts, UI: policyUIFacts}, items...)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("clock read %d times for one batch", calls)
	}
	lines := transcriptLines(t, journal.path)
	want := `{"stored_at":"2026-11-13T07:01:03.345Z",` + policySettingsJS + `,` + policyUIJS + `}`
	for index, stamped := range []bool{true, false, false, true} {
		if (policyMetaOf(lines[index]) == want) != stamped || (!stamped && strings.Contains(lines[index], MetaField)) {
			t.Errorf("record %d: %s", index, lines[index])
		}
	}
	// The batch lands where the legacy append puts it (the metadata only makes its records
	// longer): the offset is that of the last visible user record, which is the fourth.
	legacyJournal, legacy := policyStore(t, false)
	wantResult, err := legacy.AppendInputItemsAt(items...)
	if err != nil {
		t.Fatal(err)
	}
	var start int64
	for _, line := range lines[:3] {
		start += int64(len(line)) + 1
	}
	if got.MessageOffset != start || !got.HasMessage || !wantResult.HasMessage {
		t.Fatalf("result %+v, want offset %d (legacy %+v)", got, start, wantResult)
	}
	legacyLines := transcriptLines(t, legacyJournal.path)
	for index, line := range lines {
		dropped, err := DropTrailingMeta([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if testBatchID.ReplaceAllString(string(dropped), "") != testBatchID.ReplaceAllString(legacyLines[index], "") {
			t.Fatalf("record %d without meta %s, legacy %s", index, dropped, legacyLines[index])
		}
	}
	// Metadata is read back as typed facts, and the history is the history without it.
	meta := ReadMeta([]byte(lines[0]))
	if meta.StoredAt == "" || meta.Settings == nil || *meta.Settings != *policySetFacts || meta.UI == nil || *meta.UI != *policyUIFacts {
		t.Fatalf("read back %+v", meta)
	}
	onHistory, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	offHistory, err := legacy.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(onHistory) != fmt.Sprint(offHistory) {
		t.Fatalf("history differs:\n%q\n%q", onHistory, offHistory)
	}
}

// Optional data never fails an append, and real errors stay errors with no record written.
func TestExplicitAppendKeepsItsRealErrors(t *testing.T) {
	preferences := MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 64}
	huge := InputMeta{Settings: &SettingsMeta{Scope: MetaScopeRequested, ModelRef: strings.Repeat("m", 100000)}, UI: &UIMeta{TurnID: strings.Repeat("t", 100000)}}
	journal, store := policyStore(t, false)
	if _, err := store.AppendInputItemsWithMeta(preferences, huge, policyUser); err != nil {
		t.Fatalf("oversized optional facts refused the input: %v", err)
	}
	if got := policyMetaOf(transcriptLines(t, journal.path)[0]); got != "" && got != `{`+policyStamp+`}` {
		t.Fatalf("meta %q", got)
	}

	size := func() int64 {
		info, err := os.Stat(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	before := size()
	if _, err := store.AppendInputItemsWithMeta(preferences, InputMeta{}, []byte(`{"type":"message","role":"user","content":"x","__agent_x":1}`)); err == nil {
		t.Fatal("a reserved field was accepted")
	}
	if _, err := store.AppendSteerInputItemsWithMeta(preferences, InputMeta{}, policyUser, []byte(`[1]`)); err == nil {
		t.Fatal("an invalid item was accepted")
	}
	turn, err := store.BeginTurn("turn-active")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendInputItemsWithMeta(preferences, InputMeta{}, policyUser); err == nil || !strings.Contains(err.Error(), "response turn is active") {
		t.Fatalf("append during an active turn: %v", err)
	}
	_ = turn
	if size() != before {
		t.Fatalf("a refused append wrote %d bytes", size()-before)
	}
	var nilStore *TurnStore
	if _, err := nilStore.AppendInputItemsWithMeta(preferences, InputMeta{}, policyUser); err == nil {
		t.Fatal("nil store accepted")
	}
	if _, err := nilStore.AppendInputItemsAt(policyUser); err == nil {
		t.Fatal("nil store accepted by the legacy append")
	}
}

// Concurrent callers of one store each get their own flags, cap and facts: a small cap neither
// inherits an earlier large one nor leaks into a later call.
func TestConcurrentExplicitAppendsKeepTheirOwnPolicies(t *testing.T) {
	journal, store := policyStore(t, true)
	big := &UIMeta{TurnID: "turn_" + strings.Repeat("u", 30), ClientMessageID: "client-big", Kind: MetaKindUser}
	callers := []struct {
		text        string
		preferences MetadataPreferences
		facts       InputMeta
		want        string
	}{
		{"large", MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: MetaEnvelopeMaxBytes}, InputMeta{Settings: policySetFacts, UI: big},
			`{` + policyStamp + `,` + policySettingsJS + `,"ui":{"version":1,"turn_id":"` + big.TurnID + `","client_message_id":"client-big","kind":"user"}}`},
		{"small", MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 64}, InputMeta{Settings: policySetFacts, UI: big}, `{` + policyStamp + `}`},
		{"off", MetadataPreferences{}, InputMeta{Settings: policySetFacts, UI: big}, ""},
		{"ui", MetadataPreferences{UIHints: true}, InputMeta{UI: &UIMeta{Kind: MetaKindSteer}}, `{"ui":{"version":1,"kind":"steer"}}`},
	}
	const rounds = 8
	var wg sync.WaitGroup
	for round := 0; round < rounds; round++ {
		for _, caller := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				item := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"` + caller.text + `"}]}`)
				preferences, facts := caller.preferences, caller.facts
				if _, err := store.AppendInputItemsWithMeta(preferences, facts, item); err != nil {
					t.Errorf("%s: %v", caller.text, err)
				}
			}()
		}
	}
	wg.Wait()
	counts := map[string]int{}
	for _, line := range transcriptLines(t, journal.path) {
		for _, caller := range callers {
			if strings.Contains(line, `"text":"`+caller.text+`"`) {
				counts[caller.text]++
				if got := policyMetaOf(line); got != caller.want {
					t.Errorf("%s: meta %q, want %q", caller.text, got, caller.want)
				}
			}
		}
	}
	for _, caller := range callers {
		if counts[caller.text] != rounds {
			t.Errorf("%s: %d records, want %d", caller.text, counts[caller.text], rounds)
		}
	}
}

// The facts are copied before the append starts: nothing the caller holds is shared.
func TestInputMetaCloneSharesNothing(t *testing.T) {
	original := InputMeta{Settings: &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "a"}, UI: &UIMeta{TurnID: "t"}}
	copied := original.Clone()
	original.Settings.ModelRef, original.UI.TurnID = "changed", "changed"
	if copied.Settings.ModelRef != "a" || copied.UI.TurnID != "t" {
		t.Fatalf("clone follows its source: %+v %+v", copied.Settings, copied.UI)
	}
	if empty := (InputMeta{}).Clone(); empty.Settings != nil || empty.UI != nil {
		t.Fatalf("clone of nothing: %+v", empty)
	}
}
