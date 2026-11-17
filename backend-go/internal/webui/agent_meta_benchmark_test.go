package webui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/transcript"
)

var benchMetaMessages []Message

// metaHistoryFixture writes turns through a real TurnStore with preferences and returns the
// records as the transcript reader hands them over: per turn an initiating user message, a
// response with a tool call, the tool output (1 KB of text) and a final answer. The facts
// offered and every authoritative byte are the same for every policy.
func metaHistoryFixture(b *testing.B, turns int, preferences transcript.MetadataPreferences) []TranscriptRecord {
	b.Helper()
	root := b.TempDir()
	journal, err := transcript.NewJournal(filepath.Join(root, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		b.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(root, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		b.Fatal(err)
	}
	settings := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "openai/gpt-5@high", ReasoningEffort: "high", Mode: transcript.MetaModeNormal}
	output, _ := json.Marshal(`{"status":"ok"}` + "\n" + strings.Repeat("line of file text\n", 1024/18))
	commit := func(turnID, runTurnID, responseID, item string) {
		turn, err := store.BeginTurn(turnID)
		if err != nil {
			b.Fatal(err)
		}
		if err := turn.StageOutputItem([]byte(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`)); err != nil {
			b.Fatal(err)
		}
		completed := `{"type":"response.completed","response":{"id":"` + responseID + `","status":"completed","output":[` + item + `]}}`
		if _, err := turn.CommitWithOptions([]byte(completed), transcript.ResponseCommitOptions{Metadata: preferences, RunTurnID: runTurnID}, nil); err != nil {
			b.Fatal(err)
		}
	}
	for index := 0; index < turns; index++ {
		runTurnID := fmt.Sprintf("turn_%06d", index)
		user := fmt.Sprintf(`{"type":"message","role":"user","content":[{"type":"input_text","text":"question %06d"}]}`, index)
		ui := &transcript.UIMeta{TurnID: runTurnID, ClientMessageID: fmt.Sprintf("client-%06d", index), Kind: transcript.MetaKindUser}
		if _, err := store.AppendInputItemsWithMeta(preferences, transcript.InputMeta{Settings: settings, UI: ui}, []byte(user)); err != nil {
			b.Fatal(err)
		}
		call := fmt.Sprintf(`{"type":"function_call","call_id":"call-%06d","name":"read","arguments":"{\"path\":\"a\"}"}`, index)
		commit(runTurnID+"-1", runTurnID, fmt.Sprintf("resp-%06d-a", index), call)
		toolOutput := fmt.Sprintf(`{"type":"function_call_output","call_id":"call-%06d","output":%s}`, index, output)
		if _, err := store.AppendInputItemsWithMeta(preferences, transcript.InputMeta{}, []byte(toolOutput)); err != nil {
			b.Fatal(err)
		}
		answer := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer %06d"}]}`, index)
		commit(runTurnID+"-2", runTurnID, fmt.Sprintf("resp-%06d-b", index), answer)
	}
	var records []TranscriptRecord
	if err := journal.ReadRecords(func(offset int64, line []byte) error {
		records = append(records, TranscriptRecord{Offset: offset, Prefix: "o", Raw: json.RawMessage(append([]byte(nil), line...))})
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	return records
}

// BenchmarkNormalizeTranscriptMeta projects the same 500-turn history written with the
// explicit all-off policy and with every optional fact recorded. It reports the records and
// raw input bytes the projection reads, and the messages and JSON bytes it returns.
func BenchmarkNormalizeTranscriptMeta(b *testing.B) {
	const turns = 500
	for _, policy := range []struct {
		name        string
		preferences transcript.MetadataPreferences
	}{
		{"off", transcript.MetadataPreferences{}},
		{"on", transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes}},
	} {
		b.Run(policy.name, func(b *testing.B) {
			records := metaHistoryFixture(b, turns, policy.preferences)
			inputBytes := 0
			for _, record := range records {
				inputBytes += len(record.Raw) + 1
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				messages, err := NormalizeTranscript(records)
				if err != nil {
					b.Fatal(err)
				}
				benchMetaMessages = messages
			}
			b.StopTimer()
			projected, err := json.Marshal(benchMetaMessages)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(len(records)), "records")
			b.ReportMetric(float64(inputBytes), "in-B")
			b.ReportMetric(float64(len(benchMetaMessages)), "msgs")
			b.ReportMetric(float64(len(projected)), "proj-B")
		})
	}
}
