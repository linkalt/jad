package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	answeringItem      = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`
	answeringCompleted = `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_am","status":"completed","output":[` + answeringItem + `]}}`
	answeringNoMeta    = answeringCompleted + "\n"
)

func answeringIdentity(effort string) *AnsweringModelMeta {
	return &AnsweringModelMeta{Provider: "openai", Model: "gpt-5", ReasoningEffort: effort}
}

func answeringSuffix(metaJSON string) string {
	return strings.TrimSuffix(answeringNoMeta, "}\n") + `,"__agent_meta":` + metaJSON + "}\n"
}

// commitAnswering commits one response with options on a fresh store and returns the line.
func commitAnswering(t *testing.T, mode ResponseMetadataMode, completed string, options ResponseCommitOptions) string {
	t.Helper()
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityProcess, mode)
	turn, err := store.BeginTurn("turn-answering")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, answeringItem)); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.CommitWithOptions([]byte(completed), options, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(journal.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAnsweringModelIsWrittenOnlyByTheTurnSettingsPreference(t *testing.T) {
	const (
		uiPart     = `"ui":{"version":1,"turn_id":"turn-1"}`
		answerFull = `"answering_model":{"version":1,"provider":"openai","model":"gpt-5","reasoning":{"effort":"high"}}`
		answerBare = `"answering_model":{"version":1,"provider":"openai","model":"gpt-5"}`
		answerNone = `"answering_model":{"version":1,"provider":"openai","model":"gpt-5","reasoning":{"effort":"none"}}`
	)
	cases := []struct {
		name         string
		turnSettings bool
		uiHints      bool
		observed     *AnsweringModelMeta
		want         string // the MetaField value, "" for none
		wantAdmitted *AnsweringModelMeta
	}{
		{"settings on, ui on", true, true, answeringIdentity("high"), `{` + uiPart + `,` + answerFull + `}`, answeringIdentity("high")},
		{"settings on, ui off", true, false, answeringIdentity("high"), `{` + answerFull + `}`, answeringIdentity("high")},
		{"settings off, ui on keeps the ui bytes", false, true, answeringIdentity("high"), `{` + uiPart + `}`, nil},
		{"settings off, ui off writes nothing", false, false, answeringIdentity("high"), ``, nil},
		{"no observation, ui on is the ui bytes", true, true, nil, `{` + uiPart + `}`, nil},
		{"no observation, ui off writes nothing", true, false, nil, ``, nil},
		{"effort not observed is omitted", true, true, answeringIdentity(""), `{` + uiPart + `,` + answerBare + `}`, answeringIdentity("")},
		{"explicit none is kept", true, true, answeringIdentity("none"), `{` + uiPart + `,` + answerNone + `}`, answeringIdentity("none")},
		{"unknown identity writes no part", true, true, &AnsweringModelMeta{Provider: "openai"}, `{` + uiPart + `}`, nil},
	}
	for _, mode := range []ResponseMetadataMode{ResponseMetadataMinimal, ResponseMetadataFull} {
		for _, tc := range cases {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				options := ResponseCommitOptions{
					// UserTimestamp stays on: it never belongs to a response record.
					Metadata:       MetadataPreferences{UserTimestamp: true, TurnSettings: tc.turnSettings, UIHints: tc.uiHints, MaxBytes: DefaultMetaMaxBytes},
					RunTurnID:      "turn-1",
					AnsweringModel: tc.observed,
				}
				want := answeringNoMeta
				if tc.want != "" {
					want = answeringSuffix(tc.want)
				}
				got := commitAnswering(t, mode, answeringCompleted, options)
				if got != want {
					t.Fatalf("record:\n%s\nwant:\n%s", got, want)
				}
				admitted := AdmitAnsweringModel(options)
				if (admitted == nil) != (tc.wantAdmitted == nil) || (admitted != nil && *admitted != *tc.wantAdmitted) {
					t.Fatalf("AdmitAnsweringModel = %+v, want %+v", admitted, tc.wantAdmitted)
				}
				// The live claim and the stored read agree.
				read := ReadMeta([]byte(got)).AnsweringModel
				if (read == nil) != (admitted == nil) || (read != nil && *read != *admitted) {
					t.Fatalf("ReadMeta answering = %+v, admitted %+v", read, admitted)
				}
			})
		}
	}
}

func TestAnsweringModelValidationNeverFailsAndIsolatesEffort(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	valid := []AnsweringModelMeta{
		{Provider: "openai", Model: "gpt-5"},
		{Provider: "open-router_2.x", Model: "anthropic/claude-3.5-sonnet:beta"},
		{Provider: "ollama", Model: "mistral-small3.1:24b-instruct-2503-q4_K_M"},
		{Provider: "bedrock", Model: "us.anthropic.claude-3-5-sonnet-20241022-v2:0"},
		{Provider: "fireworks", Model: "accounts/fireworks/models/llama-v3p1-70b-instruct"},
		{Provider: "openrouter", Model: "~anthropic/claude-latest", ReasoningEffort: "xhigh"},
		{Provider: "p", Model: "ft:gpt-4o+custom@v1"},
		{Provider: long(AnsweringProviderMaxBytes), Model: long(AnsweringModelMaxBytes), ReasoningEffort: long(AnsweringEffortMaxBytes)},
	}
	for _, id := range valid {
		id := id
		got := AdmitAnsweringModel(ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, MaxBytes: MetaEnvelopeMaxBytes}, AnsweringModel: &id})
		if got == nil || *got != id {
			t.Errorf("%+v: admitted %+v", id, got)
		}
	}
	invalid := map[string]AnsweringModelMeta{
		"empty provider":        {Model: "gpt-5"},
		"empty model":           {Provider: "openai"},
		"provider too long":     {Provider: long(AnsweringProviderMaxBytes + 1), Model: "m"},
		"model too long":        {Provider: "p", Model: long(AnsweringModelMaxBytes + 1)},
		"provider whitespace":   {Provider: "open ai", Model: "m"},
		"model whitespace":      {Provider: "p", Model: "gpt 5"},
		"model newline":         {Provider: "p", Model: "gpt\n5"},
		"model quote":           {Provider: "p", Model: `gpt"5`},
		"model backslash":       {Provider: "p", Model: `gpt\5`},
		"model non ascii":       {Provider: "p", Model: "gpt-é"},
		"model invalid utf8":    {Provider: "p", Model: "gpt-\xff"},
		"model is a url":        {Provider: "p", Model: "https://api.example.com/v1"},
		"model embeds a url":    {Provider: "p", Model: "x/https://host"},
		"provider namespaced":   {Provider: "a/b", Model: "m"},
		"model contains secret": {Provider: "p", Model: "sk-proj key=abc"},
		"model is a path":       {Provider: "p", Model: "C:\\models\\m.json"},
		"model has a comma":     {Provider: "p", Model: "a,b"},
	}
	for name, id := range invalid {
		id := id
		options := ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true, MaxBytes: MetaEnvelopeMaxBytes}, RunTurnID: "turn-1", AnsweringModel: &id}
		if got := AdmitAnsweringModel(options); got != nil {
			t.Errorf("%s: admitted %+v", name, got)
		}
		// The commit still succeeds and keeps the ui sibling, with no answering part.
		got := commitAnswering(t, ResponseMetadataMinimal, answeringCompleted, options)
		if want := answeringSuffix(`{"ui":{"version":1,"turn_id":"turn-1"}}`); got != want {
			t.Errorf("%s: record %s, want %s", name, got, want)
		}
	}
	// An invalid effort is dropped on its own: the identity stays known.
	for _, bad := range []string{"high effort", `hi"gh`, "höch", strings.Repeat("x", AnsweringEffortMaxBytes+1), "a/b"} {
		got := AdmitAnsweringModel(ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true}, AnsweringModel: answeringIdentity(bad)})
		if got == nil || *got != *answeringIdentity("") {
			t.Errorf("effort %q: admitted %+v, want the identity without effort", bad, got)
		}
	}
}

func TestAnsweringModelAdmissionKeepsUIAndTheCapIsAWholePartDecision(t *testing.T) {
	ui := string(encodeUIMeta(&UIMeta{TurnID: "turn-1"}, MetaEnvelopeMaxBytes))
	answer := string(encodeAnsweringModelMeta(answeringIdentity("high")))
	uiOnly := `{"ui":` + ui + `}`
	both := `{"ui":` + ui + `,"answering_model":` + answer + `}`
	answerOnly := `{"answering_model":` + answer + `}`
	base := ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true}, RunTurnID: "turn-1", AnsweringModel: answeringIdentity("high")}

	for _, tc := range []struct {
		name         string
		maxBytes     int
		wantValue    string
		wantAdmitted bool
	}{
		{"exactly both", len(both), both, true},
		{"one byte short of both keeps ui only", len(both) - 1, uiOnly, false},
		{"exactly ui", len(uiOnly), uiOnly, false},
		{"too small for anything", len(uiOnly) - 1, "", false},
	} {
		options := base
		options.Metadata.MaxBytes = tc.maxBytes
		value, admitted := responseMeta(options)
		if string(value) != tc.wantValue || (admitted != nil) != tc.wantAdmitted {
			t.Errorf("%s: value %s admitted %+v, want %s admitted=%v", tc.name, value, admitted, tc.wantValue, tc.wantAdmitted)
		}
		if got := AdmitAnsweringModel(options); (got != nil) != tc.wantAdmitted {
			t.Errorf("%s: AdmitAnsweringModel = %+v", tc.name, got)
		}
	}

	// With ui off the same cap admits the answering part alone.
	noUI := base
	noUI.Metadata.UIHints = false
	noUI.Metadata.MaxBytes = len(answerOnly)
	if value, admitted := responseMeta(noUI); string(value) != answerOnly || admitted == nil {
		t.Errorf("ui off: value %s admitted %+v", value, admitted)
	}
	noUI.Metadata.MaxBytes = len(answerOnly) - 1
	if value, admitted := responseMeta(noUI); value != nil || admitted != nil {
		t.Errorf("ui off, one byte short: value %s admitted %+v", value, admitted)
	}

	// A ui part that cannot be stored at all (longer than the cap) does not block the answering
	// part when that fits: whole parts, a later one that still fits is kept.
	hugeTurn := base
	hugeTurn.RunTurnID = strings.Repeat("t", 200)
	hugeTurn.Metadata.MaxBytes = len(answerOnly)
	if value, admitted := responseMeta(hugeTurn); string(value) != answerOnly || admitted == nil {
		t.Errorf("oversized ui: value %s admitted %+v", value, admitted)
	}

	// The cap is clamped to the envelope ceiling for the part as for the others.
	large := base
	large.Metadata.MaxBytes = MetaEnvelopeMaxBytes * 4
	if got := AdmitAnsweringModel(large); got == nil {
		t.Error("a large cap must still admit")
	}

	// Every cap decides identically for the writer and the live claim, and a stored record reads
	// back what was claimed.
	for maxBytes := 1; maxBytes <= len(both)+2; maxBytes++ {
		options := base
		options.Metadata.MaxBytes = maxBytes
		line := commitAnswering(t, ResponseMetadataMinimal, answeringCompleted, options)
		claimed, read := AdmitAnsweringModel(options), ReadMeta([]byte(line)).AnsweringModel
		if (claimed == nil) != (read == nil) || (claimed != nil && *claimed != *read) {
			t.Fatalf("cap %d: claimed %+v, stored %+v", maxBytes, claimed, read)
		}
	}
}

func TestAnsweringModelResultIsACopy(t *testing.T) {
	observed := answeringIdentity("high")
	options := ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true}, AnsweringModel: observed}
	admitted := AdmitAnsweringModel(options)
	admitted.Model = "changed"
	if observed.Model != "gpt-5" || AdmitAnsweringModel(options).Model != "gpt-5" {
		t.Fatal("the admitted result shares memory with the caller's observation")
	}
	if (*AnsweringModelMeta)(nil).Clone() != nil {
		t.Fatal("nil clone must stay nil")
	}
	if clone := observed.Clone(); clone == observed || *clone != *observed {
		t.Fatalf("clone = %+v", clone)
	}
}

func TestReadMetaIsolatesTheAnsweringModelFromItsSiblings(t *testing.T) {
	const (
		goodUI       = `"ui":{"version":1,"turn_id":"t"}`
		goodSettings = `"settings":{"version":1,"scope":"requested","model_ref":"m"}`
		goodAnswer   = `"answering_model":{"version":1,"provider":"openai","model":"gpt-5","reasoning":{"effort":"none"}}`
	)
	wantUI := &UIMeta{TurnID: "t"}
	wantSettings := &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "m"}
	cases := map[string]struct {
		answer string
		want   *AnsweringModelMeta
	}{
		"valid":                   {goodAnswer, &AnsweringModelMeta{Provider: "openai", Model: "gpt-5", ReasoningEffort: "none"}},
		"absent":                  {``, nil},
		"unknown fields ignored":  {`"answering_model":{"version":1,"provider":"p","model":"m","base_url":"https://x","model_ref":"r","model_path":"/p","extra":[1]}`, &AnsweringModelMeta{Provider: "p", Model: "m"}},
		"no version":              {`"answering_model":{"provider":"p","model":"m"}`, nil},
		"version 2":               {`"answering_model":{"version":2,"provider":"p","model":"m"}`, nil},
		"version string":          {`"answering_model":{"version":"1","provider":"p","model":"m"}`, nil},
		"not an object":           {`"answering_model":"p/m"`, nil},
		"array":                   {`"answering_model":[{"version":1,"provider":"p","model":"m"}]`, nil},
		"null":                    {`"answering_model":null`, nil},
		"missing provider":        {`"answering_model":{"version":1,"model":"m"}`, nil},
		"missing model":           {`"answering_model":{"version":1,"provider":"p"}`, nil},
		"provider wrong type":     {`"answering_model":{"version":1,"provider":7,"model":"m"}`, nil},
		"model empty":             {`"answering_model":{"version":1,"provider":"p","model":""}`, nil},
		"model unsafe":            {`"answering_model":{"version":1,"provider":"p","model":"https://api.example.com"}`, nil},
		"model has whitespace":    {`"answering_model":{"version":1,"provider":"p","model":"a b"}`, nil},
		"model too long":          {`"answering_model":{"version":1,"provider":"p","model":"` + strings.Repeat("m", AnsweringModelMaxBytes+1) + `"}`, nil},
		"effort wrong type":       {`"answering_model":{"version":1,"provider":"p","model":"m","reasoning":{"effort":3}}`, &AnsweringModelMeta{Provider: "p", Model: "m"}},
		"effort unsafe":           {`"answering_model":{"version":1,"provider":"p","model":"m","reasoning":{"effort":"a b"}}`, &AnsweringModelMeta{Provider: "p", Model: "m"}},
		"reasoning not an object": {`"answering_model":{"version":1,"provider":"p","model":"m","reasoning":"high"}`, &AnsweringModelMeta{Provider: "p", Model: "m"}},
	}
	for name, tc := range cases {
		parts := []string{goodUI, goodSettings}
		if tc.answer != "" {
			parts = append(parts, tc.answer)
		}
		record := metaRecord(`{` + strings.Join(parts, ",") + `}`)
		got := ReadMeta(record)
		if (got.AnsweringModel == nil) != (tc.want == nil) || (tc.want != nil && *got.AnsweringModel != *tc.want) {
			t.Errorf("%s: answering = %+v, want %+v", name, got.AnsweringModel, tc.want)
		}
		if got.UI == nil || *got.UI != *wantUI || got.Settings == nil || *got.Settings != *wantSettings {
			t.Errorf("%s: siblings changed: ui %+v settings %+v", name, got.UI, got.Settings)
		}
	}
	// A malformed envelope (a broken string inside the new part included) reads as absent as a
	// whole, as before: it is invalid JSON, not a sibling-isolation case.
	if got := ReadMeta(metaRecord(`{` + goodUI + `,"answering_model":{"version":1,"provider":"p","model":"m\u00"}}`)); got.AnsweringModel != nil || got.UI != nil {
		t.Errorf("broken string: %+v", got)
	}
	if got := ReadMeta(metaRecord(`{"answering_model":{"version":1,"provider":"p","model":"m"}`)); got.AnsweringModel != nil {
		t.Errorf("unterminated envelope: %+v", got)
	}
	// The envelope ceiling covers the new part too.
	huge := `{"answering_model":{"version":1,"provider":"p","model":"m"},"pad":"` + strings.Repeat("x", MetaEnvelopeMaxBytes) + `"}`
	if got := ReadMeta(metaRecord(huge)); got.AnsweringModel != nil {
		t.Errorf("oversized envelope: %+v", got)
	}
	// DecodeMeta reads the same value.
	if got := DecodeMeta(json.RawMessage(`{` + goodAnswer + `}`)); got.AnsweringModel == nil || got.AnsweringModel.ReasoningEffort != "none" {
		t.Errorf("DecodeMeta = %+v", got)
	}
}

func TestOnlyTheAuthoritativeTrailingFieldCarriesTheAnsweringModel(t *testing.T) {
	spoof := `{"type":"response.completed","session_turn":1,"session_step":1,"__agent_meta":{"answering_model":{"version":1,"provider":"spoof","model":"spoof"}},"response":{"id":"resp_am","status":"completed","__agent_meta":{"answering_model":{"version":1,"provider":"nested","model":"nested"}},"output":[` + answeringItem + `]}}`
	for _, mode := range []ResponseMetadataMode{ResponseMetadataMinimal, ResponseMetadataFull} {
		t.Run(string(mode), func(t *testing.T) {
			// No observation: neither the event's top-level field nor the nested one is a source.
			line := commitAnswering(t, mode, spoof, ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true}, RunTurnID: "turn-1"})
			if strings.Contains(line, `"provider":"spoof"`) {
				t.Fatalf("event metadata reached the record: %s", line)
			}
			if got := ReadMeta([]byte(line)); got.AnsweringModel != nil {
				t.Fatalf("spoofed answering model read back: %+v", got.AnsweringModel)
			}
			// With an observation, the writer's value is the only trailing one and wins.
			line = commitAnswering(t, mode, spoof, ResponseCommitOptions{
				Metadata:       MetadataPreferences{TurnSettings: true, UIHints: true},
				RunTurnID:      "turn-1",
				AnsweringModel: answeringIdentity("low"),
			})
			read := ReadMeta([]byte(line)).AnsweringModel
			if read == nil || *read != *answeringIdentity("low") {
				t.Fatalf("read %+v from %s", read, line)
			}
			if strings.Contains(line, `"provider":"spoof"`) {
				t.Fatalf("top-level event metadata survived: %s", line)
			}
		})
	}
	// A nested (non-trailing) annotation is never read as the record's.
	nestedOnly := `{"type":"response.completed","response":{"id":"r","__agent_meta":{"answering_model":{"version":1,"provider":"nested","model":"m"}},"output":[]}}`
	if got := ReadMeta([]byte(nestedOnly)); got.AnsweringModel != nil {
		t.Fatalf("nested field read as the record's: %+v", got.AnsweringModel)
	}
}

func TestAnsweringModelIsMetadataNeutralForIdentityAndRecovery(t *testing.T) {
	options := func(observed *AnsweringModelMeta) ResponseCommitOptions {
		return ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true}, RunTurnID: "turn-1", AnsweringModel: observed}
	}
	withHigh := commitAnswering(t, ResponseMetadataMinimal, answeringCompleted, options(answeringIdentity("high")))
	plain := commitAnswering(t, ResponseMetadataMinimal, answeringCompleted, ResponseCommitOptions{})
	if plain != answeringNoMeta || withHigh == plain {
		t.Fatalf("fixtures are not distinct: %q", withHigh)
	}
	neutralHigh, ok, err := responseNeutralDigest(strings.NewReader(withHigh), 0, int64(len(withHigh)))
	if err != nil || !ok {
		t.Fatalf("neutral digest of the annotated record: ok=%v err=%v", ok, err)
	}
	neutralPlain, okPlain, err := responseNeutralDigest(strings.NewReader(plain), 0, int64(len(plain)))
	if err != nil || !okPlain {
		t.Fatalf("neutral digest of the plain record: ok=%v err=%v", okPlain, err)
	}
	if neutralHigh != neutralPlain {
		t.Fatal("the answering model changed the neutral digest")
	}
	if dropped, err := DropTrailingMeta([]byte(withHigh)); err != nil || string(dropped) != plain {
		t.Fatalf("DropTrailingMeta = %q, err=%v", dropped, err)
	}

	// The manifest keeps the metadata-free authoritative hash and the full record hash.
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityStrict, ResponseMetadataMinimal)
	turn, err := store.BeginTurn("turn-am-stage")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, answeringItem)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(journal.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.CommitWithOptions([]byte(answeringCompleted), options(answeringIdentity("high")), nil); err == nil {
		t.Fatal("expected an append error while messages.jsonl is a directory")
	}
	turnDir := filepath.Join(root, "staging", "turn-am-stage")
	manifest := readManifestFile(t, filepath.Join(turnDir, manifestFilename))
	if manifest.AuthoritativeLineSHA256 != mustHexSHA256([]byte(plain)) || manifest.CanonicalLineSHA256 != mustHexSHA256([]byte(withHigh)) {
		t.Fatalf("manifest = %+v", manifest)
	}
	staged, err := os.ReadFile(filepath.Join(turnDir, finalFilename))
	if err != nil || string(staged) != withHigh {
		t.Fatalf("staged final = %q, err=%v", staged, err)
	}
	_ = turn.Close()
	if err := os.Remove(journal.path); err != nil {
		t.Fatal(err)
	}
	// Recovery appends the staged bytes unchanged, annotation included.
	if report, err := store.Recover(); err != nil || report.CommittedTurns != 1 || len(report.Errors) != 0 {
		t.Fatalf("recover = %+v, err=%v", report, err)
	}
	if got, err := os.ReadFile(journal.path); err != nil || string(got) != withHigh {
		t.Fatalf("recovered transcript = %q, err=%v", got, err)
	}

	// A retry of the same response with another observation (or none) is the same response:
	// the existing line stays and is reported as already present.
	for name, retry := range map[string]ResponseCommitOptions{
		"other model": options(&AnsweringModelMeta{Provider: "anthropic", Model: "claude"}),
		"none":        {},
		"opt-out":     {Metadata: MetadataPreferences{UIHints: true}, RunTurnID: "turn-1", AnsweringModel: answeringIdentity("low")},
	} {
		r := t.TempDir()
		j, s := newTestTurnStore(t, r, DurabilityProcess, ResponseMetadataMinimal)
		if err := os.WriteFile(j.path, []byte(withHigh), 0o600); err != nil {
			t.Fatal(err)
		}
		turn, err := s.BeginTurn("turn-retry")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem(outputItemEvent(0, answeringItem)); err != nil {
			t.Fatal(err)
		}
		res, err := turn.CommitWithOptions([]byte(answeringCompleted), retry, nil)
		if err != nil || !res.AlreadyPresent {
			t.Fatalf("%s: result %+v err=%v, want already present", name, res, err)
		}
		if got, _ := os.ReadFile(j.path); string(got) != withHigh {
			t.Fatalf("%s: transcript rewritten: %q", name, got)
		}
	}
}

func TestAnsweringModelNeverReachesProviderInput(t *testing.T) {
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
	_ = journal
	if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`)); err != nil {
		t.Fatal(err)
	}
	turn, err := store.BeginTurn("turn-replay")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, answeringItem)); err != nil {
		t.Fatal(err)
	}
	options := ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true}, RunTurnID: "turn-1", AnsweringModel: answeringIdentity("high")}
	if _, err := turn.CommitWithOptions([]byte(answeringCompleted), options, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(journal.path)
	if err != nil || !bytes.Contains(raw, []byte(`"answering_model"`)) {
		t.Fatalf("the transcript lacks the annotation: %q, err=%v", raw, err)
	}
	items, err := store.ReadInputItems()
	if err != nil || len(items) != 2 {
		t.Fatalf("ReadInputItems = %q, err=%v", items, err)
	}
	for _, item := range items {
		for _, leak := range []string{"answering_model", MetaField, "gpt-5", "openai", "turn-1"} {
			if bytes.Contains(item, []byte(leak)) {
				t.Fatalf("provider input carries %q: %s", leak, item)
			}
		}
	}
}

func TestCompactionKeepsThePreservedResponseAnnotationBytes(t *testing.T) {
	for _, turnType := range []string{"assistant_final", "full"} {
		t.Run(turnType, func(t *testing.T) {
			root := t.TempDir()
			messagesPath := filepath.Join(root, "messages.jsonl")
			staging := filepath.Join(root, "staging")
			journal, err := NewJournal(messagesPath, DurabilityProcess)
			if err != nil {
				t.Fatal(err)
			}
			store, err := NewTurnStore(journal, staging, TurnStoreOptions{
				MaxItemBytes:        1 << 20,
				MessagesBackupPath:  filepath.Join(root, "messages.backup.jsonl"),
				CompactionCachePath: filepath.Join(staging, "compaction-cache.json"),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"older context"}]}`)); err != nil {
				t.Fatal(err)
			}
			if err := journal.Append([]byte(`{"type":"response.completed","response":{"id":"resp-old","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old ` + strings.Repeat("detail ", 30) + `"}]}]},"__agent_meta":{"answering_model":{"version":1,"provider":"old","model":"old"}}}`)); err != nil {
				t.Fatal(err)
			}
			if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"current request"}]}`)); err != nil {
				t.Fatal(err)
			}
			const annotation = `"__agent_meta":{"ui":{"version":1,"turn_id":"turn-1"},"answering_model":{"version":1,"provider":"openai","model":"gpt-5","reasoning":{"effort":"none"}}}`
			active := `{"type":"response.completed","response":{"id":"resp-active","status":"completed","output":[{"type":"function_call","call_id":"call-active","name":"lookup","arguments":"{}"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"text"}]}]},` + annotation + `}`
			if err := journal.Append([]byte(active)); err != nil {
				t.Fatal(err)
			}
			result, err := store.CompactHistory(CompactionOptions{TurnType: turnType, KeepTurns: 1, BackupMode: "append", PreserveResponseID: "resp-active"})
			if err != nil || !result.Compacted {
				t.Fatalf("CompactHistory = %+v, err=%v", result, err)
			}
			var records []string
			if err := journal.ReadLines(func(line []byte) error {
				records = append(records, string(line))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || !strings.HasSuffix(records[0], `,`+annotation+`}`) {
				t.Fatalf("retained response lost its annotation bytes: %q", records)
			}
			if read := ReadMeta([]byte(records[0])).AnsweringModel; read == nil || *read != *answeringIdentity("none") {
				t.Fatalf("retained answering model = %+v", read)
			}
		})
	}
}

func TestAnsweringModelDoesNotAddAnItemSizeLimit(t *testing.T) {
	root := t.TempDir()
	journal, err := NewJournal(filepath.Join(root, "messages.jsonl"), DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	prefix, suffix := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"`, `"}]}`
	item := prefix + strings.Repeat("x", 512) + suffix
	store, err := NewTurnStore(journal, filepath.Join(root, "staging"), TurnStoreOptions{MaxItemBytes: int64(len(item)), ResponseMetadata: ResponseMetadataMinimal})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := store.BeginTurn("turn-exact-item")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	completed := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_exact","status":"completed","output":[` + item + `]}}`
	options := ResponseCommitOptions{Metadata: MetadataPreferences{TurnSettings: true, UIHints: true}, RunTurnID: "turn-1", AnsweringModel: answeringIdentity("high")}
	if _, err := turn.CommitWithOptions([]byte(completed), options, nil); err != nil {
		t.Fatalf("commit at exact MaxItemBytes: %v", err)
	}
	data, err := os.ReadFile(journal.path)
	if err != nil {
		t.Fatal(err)
	}
	if read := ReadMeta(data).AnsweringModel; read == nil || *read != *answeringIdentity("high") {
		t.Fatalf("answering model = %+v", read)
	}
}
