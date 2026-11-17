package session

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/transcript"
)

var (
	policySettings = transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias@none", ReasoningEffort: "none", Mode: transcript.MetaModePlan}
	policyUI       = transcript.UIMeta{TurnID: "turn_1", ClientMessageID: "c-1", Kind: transcript.MetaKindUser}
)

// policyResult is what one policyRun wrote: the metadata of the three user records of the run
// (0 initiating, 1 steering, 2 stop hook) and its response.completed records, with whether each
// record has a MetaField at all.
type policyResult struct {
	meta        [3]transcript.RecordMeta
	has         [3]bool
	responses   []transcript.RecordMeta
	responseHas []bool
	lines       []string
	requests    []string
	// turnID is the run's resolved ID (RunResult.TurnID), generated when the options gave none.
	turnID string
}

// continuationUI is the UI hint the steering (1) or stop-hook (2) record of a policyRun gets: the
// run's resolved ID and the kind, never a token or the initiating facts.
func continuationUI(turnID string, index int) *transcript.UIMeta {
	kind := transcript.MetaKindSteer
	if index == 2 {
		kind = transcript.MetaKindStopHook
	}
	return &transcript.UIMeta{TurnID: turnID, Kind: kind}
}

var policyTexts = [3]string{"fix the bug", "also check the tests", "keep going"}

// policyRun runs "fix the bug" with a steering message during the first round and a stop hook
// message of stopRole after the second, on a store whose own timestamp option is storeTimestamp.
func policyRun(t *testing.T, storeTimestamp bool, stopRole string, options RunOptions) policyResult {
	t.Helper()
	dir := t.TempDir()
	journal, err := transcript.NewJournal(filepath.Join(dir, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20, UserTimestamp: storeTimestamp})
	if err != nil {
		t.Fatal(err)
	}
	queue := NewSteerQueue(4)
	streamer := &pushingStreamer{scriptedStreamer: scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("first", 1), finalAnswerRound("second", 1), finalAnswerRound("third", 1)}}}
	streamer.before = func(index int) {
		if index == 0 {
			if _, err := queue.Push(json.RawMessage(`"also check the tests"`)); err != nil {
				t.Errorf("Push() error = %v", err)
			}
		}
	}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	options.Steer, options.StopMaxContinues, options.StopMessageRole = queue, 1, stopRole
	options.OnStop = func(context.Context, string, string, int) (string, error) { return "keep going", nil }
	run, err := runner.Run(context.Background(), json.RawMessage(`"fix the bug"`), options)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	result := policyResult{lines: strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), requests: streamer.requests, turnID: run.TurnID}
	for _, line := range result.lines {
		if strings.Contains(line, "response.completed") {
			result.responses = append(result.responses, transcript.ReadMeta([]byte(line)))
			result.responseHas = append(result.responseHas, strings.Contains(line, `"`+transcript.MetaField+`"`))
			continue
		}
		for index, text := range policyTexts {
			if strings.Contains(line, `"text":"`+text+`"`) {
				result.meta[index] = transcript.ReadMeta([]byte(line))
				result.has[index] = strings.Contains(line, `"`+transcript.MetaField+`"`)
			}
		}
	}
	return result
}

func sameMeta(got, want transcript.RecordMeta) bool {
	if got.StoredAt != want.StoredAt || (got.Settings == nil) != (want.Settings == nil) || (got.UI == nil) != (want.UI == nil) {
		return false
	}
	return (got.Settings == nil || *got.Settings == *want.Settings) && (got.UI == nil || *got.UI == *want.UI)
}

// The run's policy is complete and explicit: nil keeps the store's legacy timestamp, all-off
// overrides it, a metadata-neutral store still stamps a caller that asks, and the initiating facts
// stay on the initiating record. With UI hints on, the steering and stop-hook records get their
// own (the run's resolved ID and their kind), never the initiating facts or settings, and an
// initiating input offered no UI gets the run's own (InitiatingUI). The provider request never
// changes.
func TestRunMetadataPolicyIsExplicitAndReachesContinuations(t *testing.T) {
	facts := transcript.InputMeta{Settings: &policySettings, UI: &policyUI}
	all := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}
	type expectation struct {
		stamped  [3]bool // the stored time of the initiating, steering and stop-hook records
		settings bool    // on the initiating record only
		ui       bool    // the offered (or InitiatingUI) hint on the initiating record, their own on the others
	}
	for name, test := range map[string]struct {
		storeTimestamp bool
		options        RunOptions
		want           expectation
	}{
		"unset on a stamping store is the legacy stamp": {true, RunOptions{InputMeta: facts}, expectation{stamped: [3]bool{true, true, true}}},
		"unset on a neutral store writes nothing":       {false, RunOptions{InputMeta: facts}, expectation{}},
		"all off overrides a stamping store":            {true, RunOptions{Metadata: &transcript.MetadataPreferences{}, InputMeta: facts}, expectation{}},
		"timestamp on a neutral store":                  {false, RunOptions{Metadata: &transcript.MetadataPreferences{UserTimestamp: true}, InputMeta: facts}, expectation{stamped: [3]bool{true, true, true}}},
		"timestamp off, settings and ui on":             {true, RunOptions{Metadata: &transcript.MetadataPreferences{TurnSettings: true, UIHints: true}, InputMeta: facts}, expectation{settings: true, ui: true}},
		"everything on":                                 {false, RunOptions{Metadata: &all, InputMeta: facts}, expectation{stamped: [3]bool{true, true, true}, settings: true, ui: true}},
		"everything on, no facts offered":               {false, RunOptions{Metadata: &all}, expectation{stamped: [3]bool{true, true, true}, ui: true}},
	} {
		got := policyRun(t, test.storeTimestamp, "user", test.options)
		for index := range got.meta {
			want := transcript.RecordMeta{}
			if test.want.stamped[index] {
				want.StoredAt = got.meta[index].StoredAt
				if want.StoredAt == "" {
					t.Errorf("%s: record %d has no stored time", name, index)
				}
			}
			if index == 0 && test.want.settings {
				want.Settings = &policySettings
			}
			if test.want.ui {
				switch {
				case index > 0:
					want.UI = continuationUI(got.turnID, index)
				case test.options.InputMeta.UI != nil:
					want.UI = &policyUI
				default: // the run's turn ID is not known before the input is stored
					want.UI = &transcript.UIMeta{Kind: transcript.MetaKindUser}
				}
			}
			if !sameMeta(got.meta[index], want) {
				t.Errorf("%s: record %d (%q) has %+v, want %+v", name, index, policyTexts[index], got.meta[index], want)
			}
			if wantMeta := want.StoredAt != "" || want.Settings != nil || want.UI != nil; got.has[index] != wantMeta {
				t.Errorf("%s: record %d has a MetaField = %v, want %v", name, index, got.has[index], wantMeta)
			}
		}
		if len(got.responses) != 3 {
			t.Errorf("%s: responses = %d, want 3", name, len(got.responses))
		}
		wantRespUI := test.options.Metadata != nil && test.options.Metadata.UIHints
		for index, respMeta := range got.responses {
			if got.responseHas[index] != wantRespUI {
				t.Errorf("%s: response %d MetaField=%v, want %v", name, index, got.responseHas[index], wantRespUI)
			}
			if wantRespUI {
				if respMeta.StoredAt != "" || respMeta.Settings != nil || respMeta.UI == nil || *respMeta.UI != (transcript.UIMeta{TurnID: got.turnID}) {
					t.Errorf("%s: response %d meta = %+v (UI=%+v), want TurnID=%q", name, index, respMeta, respMeta.UI, got.turnID)
				}
			}
		}
		if strings.Contains(strings.Join(got.requests, ""), "__agent_") {
			t.Errorf("%s: a request carries a JAD-only field", name)
		}
	}
	// A stop-hook message of another role is never stamped, whatever the policy.
	got := policyRun(t, true, "developer", RunOptions{Metadata: &all, InputMeta: facts})
	if got.has[2] || !got.has[0] || !got.has[1] {
		t.Errorf("developer stop message: has %v", got.has)
	}
	// The provider requests are the same bytes whatever the policy.
	var want string
	for index, options := range []RunOptions{{}, {Metadata: &transcript.MetadataPreferences{}}, {Metadata: &all, InputMeta: facts}} {
		requests := strings.Join(policyRun(t, index == 0, "user", options).requests, "\n")
		if index == 0 {
			want = requests
		} else if requests != want {
			t.Errorf("policy %d changed the provider requests:\n%s\n---\n%s", index, requests, want)
		}
	}
}

// The run copies the caller's policy when it starts: a callback that reuses the caller's struct
// once the input is stored (a deterministic point after the copy and before the continuations)
// changes nothing that a later steering or stop-hook message gets.
func TestRunOwnsItsMetadataPolicy(t *testing.T) {
	policy := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 4096}
	settings, ui := policySettings, policyUI
	facts := transcript.InputMeta{Settings: &settings, UI: &ui}
	accepted := 0
	got := policyRun(t, false, "user", RunOptions{
		Metadata:  &policy,
		InputMeta: facts,
		OnInputAccepted: func(PersistedInput) {
			accepted++
			policy = transcript.MetadataPreferences{} // the caller reuses its struct
			ui.TurnID, settings.ModelRef = "changed", "changed"
		},
	})
	if accepted != 1 {
		t.Fatalf("OnInputAccepted ran %d times", accepted)
	}
	for _, index := range []int{1, 2} {
		if got.meta[index].StoredAt == "" {
			t.Errorf("record %d lost its stored time after the caller reused its policy", index)
		}
		if got.meta[index].Settings != nil || got.meta[index].UI == nil || *got.meta[index].UI != *continuationUI(got.turnID, index) {
			t.Errorf("record %d does not carry its own hint only: %+v %+v", index, got.meta[index].Settings, got.meta[index].UI)
		}
	}
	if got.meta[0].UI == nil || got.meta[0].UI.TurnID != "turn_1" || got.meta[0].Settings == nil || got.meta[0].Settings.ModelRef != "alias@none" {
		t.Errorf("initiating record: %+v %+v", got.meta[0].UI, got.meta[0].Settings)
	}
	for index, respMeta := range got.responses {
		if respMeta.StoredAt != "" || respMeta.Settings != nil || respMeta.UI == nil || *respMeta.UI != (transcript.UIMeta{TurnID: got.turnID}) {
			t.Errorf("response %d lost run UI after policy reuse: %+v (UI=%+v)", index, respMeta, respMeta.UI)
		}
	}
}

func TestPersistInputWithMetaHonorsItsPreferences(t *testing.T) {
	facts := transcript.InputMeta{Settings: &policySettings, UI: &policyUI}
	input := json.RawMessage(`"hello"`)
	read := func(journalPath string) transcript.RecordMeta {
		t.Helper()
		data, err := os.ReadFile(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		return transcript.ReadMeta([]byte(lines[len(lines)-1]))
	}
	newStore := func(timestamp bool) (*transcript.TurnStore, string) {
		dir := t.TempDir()
		path := filepath.Join(dir, "messages.jsonl")
		journal, err := transcript.NewJournal(path, transcript.DurabilityProcess)
		if err != nil {
			t.Fatal(err)
		}
		store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20, UserTimestamp: timestamp})
		if err != nil {
			t.Fatal(err)
		}
		return store, path
	}

	store, path := newStore(true)
	if _, err := PersistInputWithMeta(store, input, nil, nil, transcript.MetadataPreferences{}, facts); err != nil {
		t.Fatal(err)
	}
	if got := read(path); !sameMeta(got, transcript.RecordMeta{}) {
		t.Errorf("all off on a stamping store: %+v", got)
	}
	store, path = newStore(false)
	persisted, err := PersistInputWithMeta(store, input, nil, nil, transcript.MetadataPreferences{TurnSettings: true, UIHints: true}, facts)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SessionTurn != 1 || persisted.Items != 1 || !persisted.HasMessage {
		t.Errorf("persisted %+v", persisted)
	}
	if got := read(path); !sameMeta(got, transcript.RecordMeta{Settings: &policySettings, UI: &policyUI}) {
		t.Errorf("settings and ui: %+v", got)
	}
	// The legacy wrappers write the stored time only: no settings or ui appear on their own.
	store, path = newStore(true)
	if _, err := PersistInputWithImages(store, input, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(path); got.StoredAt == "" || got.Settings != nil || got.UI != nil {
		t.Errorf("legacy wrapper: %+v", got)
	}
	if _, err := PersistInput(store, input, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(path); got.StoredAt == "" || got.Settings != nil || got.UI != nil {
		t.Errorf("PersistInput: %+v", got)
	}

	// A caller that stored the input itself is not stored again by Run, and the run's policy
	// still reaches its continuations.
	store, path = newStore(false)
	preferences := transcript.MetadataPreferences{UserTimestamp: true}
	persisted, err = PersistInputWithMeta(store, input, nil, nil, preferences, facts)
	if err != nil {
		t.Fatal(err)
	}
	streamer := &scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("ok", 1)}}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), input, RunOptions{PersistedInput: persisted, Metadata: &preferences}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if count := strings.Count(string(data), `"text":"hello"`); count != 1 {
		t.Errorf("the pre-stored input is in the transcript %d times", count)
	}
}

// Real errors stay errors: a reserved field is refused before any image is written or any record
// appended, and a failed append never reports an accepted input.
func TestPersistInputWithMetaKeepsItsRealErrors(t *testing.T) {
	store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
	dir := filepath.Join(t.TempDir(), "images")
	images := imagestore.New(imagestore.Options{Dir: dir, MaxFileBytes: 1 << 20, MaxTotalBytes: 1 << 20})
	preferences := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}
	facts := transcript.InputMeta{Settings: &policySettings, UI: &policyUI}
	input := json.RawMessage(`[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]},{"type":"message","role":"user","content":"x","__agent_meta":{}}]`)
	if _, err := PersistInputWithMeta(store, input, nil, images, preferences, facts); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("a reserved field: %v", err)
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) != 0 {
		t.Fatalf("an image was written for a refused batch: %d", len(entries))
	}
	if _, err := PersistInputWithMeta(nil, json.RawMessage(`"x"`), nil, nil, preferences, facts); err == nil {
		t.Fatal("a nil store was accepted")
	}
	accepted := 0
	runner, err := NewRunner(store, &scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("ok", 1)}}, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), input, RunOptions{Metadata: &preferences, InputMeta: facts, OnInputAccepted: func(PersistedInput) { accepted++ }}); err == nil {
		t.Fatal("Run accepted a reserved field")
	}
	if accepted != 0 {
		t.Fatalf("OnInputAccepted fired %d times for input that was not stored", accepted)
	}
	lines := 0
	_ = journal.ReadLines(func([]byte) error { lines++; return nil })
	if lines != 0 {
		t.Fatalf("a refused input wrote %d records", lines)
	}
	// A write that fails for a real reason (a response turn is active) is an error whose input
	// is never reported as accepted, with or without the optional data.
	if _, err := store.BeginTurn("turn-active"); err != nil {
		t.Fatal(err)
	}
	good := json.RawMessage(`"hello"`)
	if _, err := PersistInputWithMeta(store, good, nil, nil, preferences, facts); err == nil || !strings.Contains(err.Error(), "response turn is active") {
		t.Fatalf("persist during an active turn: %v", err)
	}
	if _, err := runner.Run(context.Background(), good, RunOptions{Metadata: &preferences, InputMeta: facts, OnInputAccepted: func(PersistedInput) { accepted++ }}); err == nil || accepted != 0 {
		t.Fatalf("Run during an active turn: %v, accepted %d", err, accepted)
	}
}

// The facts are the operation's own from its entry: a caller that reuses its settings and ui
// structs in NextSessionTurn, after the operation started and before the input is appended,
// cannot change what the initiating record gets. Run and the direct call each own them.
func TestInitiatingFactsAreOwnedBeforeTheAppend(t *testing.T) {
	policy := transcript.MetadataPreferences{TurnSettings: true, UIHints: true, MaxBytes: 4096}
	want := transcript.RecordMeta{Settings: &policySettings, UI: &policyUI}
	sources := func() (transcript.InputMeta, func() (int64, error), *int) {
		settings, ui := policySettings, policyUI
		calls := 0
		return transcript.InputMeta{Settings: &settings, UI: &ui}, func() (int64, error) {
			calls++
			settings.ModelRef, settings.Mode = "reused@high", transcript.MetaModeNormal
			ui.TurnID, ui.ClientMessageID, ui.Kind = "turn_other", "c-other", transcript.MetaKindSteer
			return 1, nil
		}, &calls
	}

	t.Run("PersistInputWithMeta", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "messages.jsonl")
		journal, err := transcript.NewJournal(path, transcript.DurabilityProcess)
		if err != nil {
			t.Fatal(err)
		}
		store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		facts, nextSessionTurn, calls := sources()
		if _, err := PersistInputWithMeta(store, json.RawMessage(`"hello"`), nextSessionTurn, nil, policy, facts); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if got := transcript.ReadMeta([]byte(lines[len(lines)-1])); *calls != 1 || !sameMeta(got, want) {
			t.Errorf("NextSessionTurn ran %d times; initiating record %+v %+v", *calls, got.Settings, got.UI)
		}
	})

	t.Run("Run", func(t *testing.T) {
		facts, nextSessionTurn, calls := sources()
		got := policyRun(t, false, "user", RunOptions{Metadata: &policy, InputMeta: facts, NextSessionTurn: nextSessionTurn})
		if *calls != 1 || !sameMeta(got.meta[0], want) {
			t.Errorf("NextSessionTurn ran %d times; initiating record %+v %+v", *calls, got.meta[0].Settings, got.meta[0].UI)
		}
		// The continuations get their own hint (the run's resolved ID), never the reused facts.
		for _, index := range []int{1, 2} {
			if got.meta[index].Settings != nil || got.meta[index].UI == nil || *got.meta[index].UI != *continuationUI(got.turnID, index) {
				t.Errorf("record %d: %+v %+v", index, got.meta[index].Settings, got.meta[index].UI)
			}
		}
		for index, respMeta := range got.responses {
			if respMeta.StoredAt != "" || respMeta.Settings != nil || respMeta.UI == nil || *respMeta.UI != (transcript.UIMeta{TurnID: got.turnID}) {
				t.Errorf("response %d: %+v (UI=%+v)", index, respMeta, respMeta.UI)
			}
		}
	})
}

func TestResponseUIOnMultiRoundIncompleteAndRetryPaths(t *testing.T) {
	prefs := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes}

	// 1. Supplied & generated TurnID across empty-first + tool call + incomplete final response,
	// plus callback metadata-freedom.
	for _, suppliedTurnID := range []string{"supplied-run-id", ""} {
		dir := t.TempDir()
		journal, err := transcript.NewJournal(filepath.Join(dir, "messages.jsonl"), transcript.DurabilityProcess)
		if err != nil {
			t.Fatal(err)
		}
		store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		callItem := json.RawMessage(`{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{\"query\":\"x\"}"}`)
		streamer := &scriptedStreamer{rounds: [][]responses.Event{
			// Round 0: empty response (no visible text, only function_call)
			{
				{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + string(callItem) + `}`)},
				{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"resp-r0","status":"completed","output":[]}}`)},
			},
			// Round 1: another tool call
			{
				{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + string(callItem) + `}`)},
				{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"resp-r1","status":"completed","output":[]}}`)},
			},
			// Round 2: response.incomplete terminal event normalized to response.completed
			{
				{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial visible"}]}}`)},
				{Type: "response.incomplete", Raw: json.RawMessage(`{"type":"response.incomplete","response":{"id":"resp-r2","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`)},
			},
		}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		var callbackEvents []string
		res, err := runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{
			TurnID:        suppliedTurnID,
			Metadata:      &prefs,
			ToolCatalog:   newLookupCatalog(t),
			MaxToolRounds: 4,
			OnResponseCommitted: func(event json.RawMessage, _ transcript.CommitResult) {
				callbackEvents = append(callbackEvents, string(event))
			},
		})
		if err != nil {
			t.Fatalf("supplied=%q Run() error = %v", suppliedTurnID, err)
		}
		if res.TurnID == "" || (suppliedTurnID != "" && res.TurnID != suppliedTurnID) {
			t.Fatalf("res.TurnID = %q", res.TurnID)
		}
		if len(callbackEvents) != 3 {
			t.Fatalf("callbacks = %d, want 3", len(callbackEvents))
		}
		for i, ev := range callbackEvents {
			if strings.Contains(ev, transcript.MetaField) {
				t.Errorf("OnResponseCommitted[%d] contains %s: %s", i, transcript.MetaField, ev)
			}
		}
		if strings.Contains(string(res.Event), transcript.MetaField) {
			t.Errorf("RunResult.Event contains %s: %s", transcript.MetaField, res.Event)
		}
		data, err := os.ReadFile(filepath.Join(dir, "messages.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		respCount := 0
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			if !strings.HasPrefix(line, `{"type":"response.completed"`) {
				continue
			}
			respCount++
			meta := transcript.ReadMeta([]byte(line))
			if meta.StoredAt != "" || meta.Settings != nil || meta.UI == nil || *meta.UI != (transcript.UIMeta{TurnID: res.TurnID}) {
				t.Errorf("supplied=%q response %d meta = %+v (UI=%+v), want TurnID=%q", suppliedTurnID, respCount, meta, meta.UI, res.TurnID)
			}
		}
		if respCount != 3 {
			t.Fatalf("supplied=%q response count = %d, want 3", suppliedTurnID, respCount)
		}
	}

	// 2. Failed terminal event writes no completed wrapper.
	{
		store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
		streamer := &scriptedStreamer{rounds: [][]responses.Event{{
			{Type: "response.failed", Raw: json.RawMessage(`{"type":"response.failed","response":{"id":"resp-fail","status":"failed","error":{"message":"boom"}}}`)},
		}}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), json.RawMessage(`"fail"`), RunOptions{TurnID: "turn-fail", Metadata: &prefs}); err == nil {
			t.Fatal("expected error from response.failed")
		}
		var lines []string
		_ = journal.ReadLines(func(line []byte) error { lines = append(lines, string(line)); return nil })
		for _, line := range lines {
			if strings.Contains(line, "response.completed") {
				t.Fatalf("failed event invented response.completed: %s", line)
			}
		}
	}

	// 3. Overflow retry suffix path keeps the enclosing RunOptions.TurnID, never the retry staging ID.
	{
		store, journal, _ := newAutomaticCompactionStore(t, "")
		appendOlderCompactionTurn(t, store, journal)
		streamer := &scriptedStreamer{errs: []error{errOverflow}, rounds: [][]responses.Event{nil, finalAnswerRound("recovered", 10)}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		var calls []overflowCall
		res, err := runner.Run(context.Background(), json.RawMessage(`"retry"`), RunOptions{
			TurnID:              "turn-overflow-ui",
			Metadata:            &prefs,
			AutomaticCompaction: overflowCompaction(true, 1, &calls),
		})
		if err != nil {
			t.Fatalf("overflow Run() error = %v", err)
		}
		var lastResponse []byte
		_ = journal.ReadLines(func(line []byte) error {
			if bytes.HasPrefix(line, []byte(`{"type":"response.completed"`)) {
				lastResponse = append([]byte(nil), line...)
			}
			return nil
		})
		meta := transcript.ReadMeta(lastResponse)
		if meta.UI == nil || *meta.UI != (transcript.UIMeta{TurnID: res.TurnID}) || res.TurnID != "turn-overflow-ui" {
			t.Fatalf("overflow response meta = %+v (UI=%+v), res.TurnID=%q", meta, meta.UI, res.TurnID)
		}
	}

	// 4. Direct runResponse caller without a known RunOptions.TurnID omits overlay rather than using staging turnID.
	{
		store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
		streamer := &scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("direct", 1)}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.runResponse(context.Background(), json.RawMessage(`{}`), 1, 1, "stage-only-id", RunOptions{Metadata: &prefs}); err != nil {
			t.Fatalf("direct runResponse error = %v", err)
		}
		_ = journal.ReadLines(func(line []byte) error {
			if strings.Contains(string(line), transcript.MetaField) {
				t.Fatalf("direct runResponse without TurnID wrote meta: %s", line)
			}
			return nil
		})
	}
}
