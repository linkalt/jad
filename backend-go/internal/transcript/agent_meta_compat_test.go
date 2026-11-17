package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// compatAllOn records every optional fact; compatAllOff is the complete explicit off choice
// (not only the stored time off).
var (
	compatAllOn  = MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: DefaultMetaMaxBytes}
	compatAllOff = MetadataPreferences{}
)

// compatTranscript writes the same authoritative history with preferences: an initiating batch
// (user and developer), a completed response, a stored steering message, a second completed
// response, and a later initiating batch whose user text is large, with its response. Only the
// recording policy differs between calls; the facts offered are the same.
func compatTranscript(t *testing.T, preferences MetadataPreferences) (*Journal, *TurnStore, string) {
	t.Helper()
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
	at := time.Date(2026, 11, 13, 7, 1, 2, 345_000_000, time.UTC)
	store.now = func() time.Time { return at }
	settings := &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "alias@high", ReasoningEffort: "high", Mode: MetaModeNormal}
	respond := func(turnID, runTurnID, text string) {
		t.Helper()
		item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}`
		turn, err := store.BeginTurn(turnID)
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
			t.Fatal(err)
		}
		completed := []byte(`{"type":"response.completed","response":{"id":"resp_` + turnID + `","status":"completed","output":[` + item + `]}}`)
		if _, err := turn.CommitWithOptions(completed, ResponseCommitOptions{Metadata: preferences, RunTurnID: runTurnID}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.AppendInputItemsWithMeta(preferences, InputMeta{Settings: settings, UI: &UIMeta{TurnID: "turn_1", ClientMessageID: "c-1", Kind: MetaKindUser}},
		[]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`), policyDeveloper); err != nil {
		t.Fatal(err)
	}
	respond("turn_1-1", "turn_1", "one")
	if _, err := store.AppendSteerInputItemsWithMeta(preferences, InputMeta{UI: &UIMeta{TurnID: "turn_1", ClientMessageID: "s-1", Kind: MetaKindSteer}},
		[]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"steer"}]}`)); err != nil {
		t.Fatal(err)
	}
	respond("turn_1-2", "turn_1", "two")
	large := strings.Repeat("L", 512<<10)
	if _, err := store.AppendInputItemsWithMeta(preferences, InputMeta{Settings: settings, UI: &UIMeta{TurnID: "turn_2", ClientMessageID: "c-2", Kind: MetaKindUser}},
		[]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"second `+large+`"}]}`)); err != nil {
		t.Fatal(err)
	}
	respond("turn_2-1", "turn_2", "three")
	return journal, store, filepath.Join(root, "messages.jsonl")
}

// compatOpen opens a store on a copy of data.
func compatOpen(t *testing.T, data []byte) (*Journal, *TurnStore, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "messages.jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
	return journal, store, path
}

// compatCompactLines reads path and returns each record compacted with its batch ID masked.
func compatCompactLines(t *testing.T, path string) []string {
	t.Helper()
	lines := transcriptLines(t, path)
	for index, line := range lines {
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(line)); err != nil {
			t.Fatalf("record %d is not JSON: %v", index, err)
		}
		lines[index] = testBatchID.ReplaceAllString(compact.String(), "")
	}
	return lines
}

func compatHistory(t *testing.T, store *TurnStore) string {
	t.Helper()
	items, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes.Join(items, []byte("\n")))
}

// compatCut front-compacts permanently from the user message whose text starts with "second"
// and returns what is left.
func compatCut(t *testing.T, journal *Journal, store *TurnStore, path string) []byte {
	t.Helper()
	var target int64 = -1
	if err := journal.ReadRecords(func(offset int64, line []byte) error {
		if strings.Contains(string(line), `"text":"second `) {
			target = offset
		}
		return nil
	}); err != nil || target < 0 {
		t.Fatalf("second message at %d: %v", target, err)
	}
	if _, err := store.FrontCompactFromMessage(fmt.Sprintf("session-user-o%d", target), "permanent"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The transcript written with every optional fact recorded is the all-off transcript plus
// trailing __agent_meta only: the same records in the same order with the same required batch,
// steer and response fields; the same history; strip-local keeps size and offsets and reads as
// the all-off transcript (without its steer marker unless --meta-only); front compaction cuts at the same
// batch and leaves the same canonical content. Malformed and oversized values that a build did
// not write behave the same for both consumers.
func TestProducedMetadataKeepsStripAndFrontCompactionCompatible(t *testing.T) {
	_, onStore, onPath := compatTranscript(t, compatAllOn)
	_, offStore, offPath := compatTranscript(t, compatAllOff)
	onData, err := os.ReadFile(onPath)
	if err != nil {
		t.Fatal(err)
	}
	offData, err := os.ReadFile(offPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(offData, []byte(MetaField)) {
		t.Fatalf("all-off transcript holds %s", MetaField)
	}
	onLines, offLines := transcriptLines(t, onPath), transcriptLines(t, offPath)
	if len(onLines) != 7 || len(offLines) != len(onLines) {
		t.Fatalf("records on=%d off=%d, want 7", len(onLines), len(offLines))
	}
	annotated := 0
	for index, line := range onLines {
		if strings.Contains(line, `"`+MetaField+`"`) {
			annotated++
		}
		dropped, err := DropTrailingMeta([]byte(line))
		if err != nil {
			t.Fatalf("record %d: %v", index, err)
		}
		if testBatchID.ReplaceAllString(string(dropped), "") != testBatchID.ReplaceAllString(offLines[index], "") {
			t.Fatalf("record %d without meta:\n%s\nwant\n%s", index, dropped, offLines[index])
		}
	}
	// Three user records and three responses; the developer message gets nothing.
	if annotated != 6 {
		t.Fatalf("%d annotated records, want 6", annotated)
	}
	for _, want := range []string{`"settings":{"version":1,"scope":"requested"`, `"kind":"steer"`, `"client_message_id":"s-1"`, `"ui":{"version":1,"turn_id":"turn_2"}`} {
		if !bytes.Contains(onData, []byte(want)) {
			t.Fatalf("on transcript lacks %s", want)
		}
	}
	offHistory := compatHistory(t, offStore)
	if got := compatHistory(t, onStore); got != offHistory {
		t.Fatalf("history differs with metadata:\n%s\nwant\n%s", got, offHistory)
	}
	plain := compatCompactLines(t, offPath)

	for _, metaOnly := range []bool{true, false} {
		_, store, path := compatOpen(t, onData)
		want := LocalStripCounts{Records: 6, Meta: 6}
		if !metaOnly {
			want.Steer = 1
		}
		if counts, err := StripLocalFields(path, true, metaOnly); err != nil || counts != want {
			t.Fatalf("metaOnly=%v: strip = %+v, %v; want %+v", metaOnly, counts, err, want)
		}
		stripped := transcriptLines(t, path)
		for index, line := range stripped {
			if len(line) != len(onLines[index]) {
				t.Fatalf("metaOnly=%v: record %d moved", metaOnly, index)
			}
		}
		for index, line := range compatCompactLines(t, path) {
			want := plain[index]
			if !metaOnly {
				want = strings.Replace(want, `,"`+SessionInputSteerField+`":true`, "", 1)
			}
			if line != want {
				t.Fatalf("metaOnly=%v: record %d reads\n%s\nwant\n%s", metaOnly, index, line, want)
			}
		}
		if metaOnly {
			if got := compatHistory(t, store); got != offHistory {
				t.Fatalf("history after strip --meta-only:\n%s\nwant\n%s", got, offHistory)
			}
		}
	}

	// Values JAD did not write: an oversized valid-looking value on the later user record and a
	// malformed one after the steer marker, added to the all-off transcript.
	var injected []byte
	for _, line := range offLines {
		switch {
		case strings.Contains(line, `"text":"second `):
			line = strings.TrimSuffix(line, "}") + `,"` + MetaField + `":{"ui":{"version":1,"turn_id":"` + strings.Repeat("z", 70<<10) + `"}}}`
		case strings.Contains(line, SessionInputSteerField):
			line = strings.TrimSuffix(line, "}") + `,"` + MetaField + `":["malformed"]}`
		}
		injected = append(append(injected, line...), '\n')
	}
	{
		_, store, path := compatOpen(t, injected)
		if got := compatHistory(t, store); got != offHistory {
			t.Fatalf("history with foreign values:\n%s\nwant\n%s", got, offHistory)
		}
		if counts, err := StripLocalFields(path, true, true); err != nil || counts != (LocalStripCounts{Records: 2, Meta: 2}) {
			t.Fatalf("strip of foreign values = %+v, %v", counts, err)
		}
		for index, line := range compatCompactLines(t, path) {
			if line != plain[index] {
				t.Fatalf("record %d after strip of foreign values reads\n%s\nwant\n%s", index, line, plain[index])
			}
		}
	}

	offJournal, offCut, offCutPath := compatOpen(t, offData)
	offKept := compatCut(t, offJournal, offCut, offCutPath)
	if len(offKept) == 0 || len(offKept) >= len(offData) || !bytes.HasPrefix(offData, offKept) {
		t.Fatalf("all-off front compaction kept %d of %d bytes", len(offKept), len(offData))
	}
	offKeptLines := strings.Split(strings.TrimSuffix(string(offKept), "\n"), "\n")
	for name, data := range map[string][]byte{"all-on": onData, "foreign values": injected} {
		journal, store, path := compatOpen(t, data)
		kept := compatCut(t, journal, store, path)
		if !bytes.HasPrefix(data, kept) {
			t.Fatalf("%s: front compaction did not keep a prefix", name)
		}
		keptLines := strings.Split(strings.TrimSuffix(string(kept), "\n"), "\n")
		if len(keptLines) != len(offKeptLines) {
			t.Fatalf("%s: front compaction kept %d records, all-off kept %d", name, len(keptLines), len(offKeptLines))
		}
		for index, line := range keptLines {
			dropped, err := DropTrailingMeta([]byte(line))
			if err != nil {
				t.Fatalf("%s: kept record %d: %v", name, index, err)
			}
			if testBatchID.ReplaceAllString(string(dropped), "") != testBatchID.ReplaceAllString(offKeptLines[index], "") {
				t.Fatalf("%s: kept record %d:\n%s\nwant\n%s", name, index, dropped, offKeptLines[index])
			}
		}
		if got, want := compatHistory(t, store), compatHistory(t, offCut); got != want {
			t.Fatalf("%s: history after front compaction:\n%s\nwant\n%s", name, got, want)
		}
	}
}
