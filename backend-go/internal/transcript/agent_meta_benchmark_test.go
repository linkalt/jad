package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The optional-metadata benchmarks compare the explicit complete all-off policy with all-on
// (stored time, requested settings, UI hints) on the same authoritative records, the same
// offered facts, the same durability and a fresh store per variant. Only the policy differs.
var (
	benchMetaPolicies = []struct {
		name        string
		preferences MetadataPreferences
	}{
		{"off", MetadataPreferences{}},
		{"on", MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: DefaultMetaMaxBytes}},
	}
	benchMetaFacts = InputMeta{
		Settings: &SettingsMeta{Scope: MetaScopeRequested, ModelRef: "openai/gpt-5@high", ReasoningEffort: "high", Mode: MetaModeNormal},
		UI:       &UIMeta{TurnID: "turn_0123456789abcdef", ClientMessageID: "client-0123456789abcdef", Kind: MetaKindUser},
	}
	benchMetaUser = []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"Please read internal/transcript/turn.go and explain how a response turn commits."}]}`)
	benchMetaSink []byte
)

func benchMetaStore(b *testing.B, durability DurabilityMode) (*TurnStore, string) {
	b.Helper()
	root := benchmarkTurnRoot(b)
	path := filepath.Join(root, "messages.jsonl")
	journal, err := NewJournal(path, durability)
	if err != nil {
		b.Fatal(err)
	}
	store, err := NewTurnStore(journal, filepath.Join(root, "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		b.Fatal(err)
	}
	at := time.Date(2026, 11, 13, 7, 1, 2, 345_000_000, time.UTC)
	store.now = func() time.Time { return at }
	return store, path
}

// reportLineBytes reports the serialized bytes one operation added to the transcript. Every
// appended line of a variant has the same size (fixed-width batch ID and stored time), so the
// file size over b.N is the per-record size, not a label.
func reportLineBytes(b *testing.B, path string) {
	b.Helper()
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(info.Size())/float64(b.N), "line-B/op")
}

// BenchmarkMetaRecordEncode measures what an append adds for the policy before any I/O: the
// stored time and the encoding of the MetaField value of one batch (batchMeta). The owner's
// capture of the facts (app.requestedSettings) is measured in the app package.
func BenchmarkMetaRecordEncode(b *testing.B) {
	for _, policy := range benchMetaPolicies {
		b.Run(policy.name, func(b *testing.B) {
			store, _ := benchMetaStore(b, DurabilityProcess)
			facts := benchMetaFacts.Clone()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchMetaSink = store.batchMeta(policy.preferences, facts)
			}
			b.StopTimer()
			b.ReportMetric(float64(len(benchMetaSink)), "meta-B")
		})
	}
}

// BenchmarkInputAppendMeta appends one initiating batch of one user record per operation
// through AppendInputItemsWithMeta: validation, canonical JSON, batch ID, the policy's
// metadata, and the journal append (no fsync with process durability; one with turn).
func BenchmarkInputAppendMeta(b *testing.B) {
	for _, durability := range []DurabilityMode{DurabilityProcess, DurabilityTurn} {
		for _, policy := range benchMetaPolicies {
			b.Run(fmt.Sprintf("%s/%s", durability, policy.name), func(b *testing.B) {
				store, path := benchMetaStore(b, durability)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if _, err := store.AppendInputItemsWithMeta(policy.preferences, benchMetaFacts, benchMetaUser); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportLineBytes(b, path)
			})
		}
	}
}

// BenchmarkResponseCommitMeta runs one response turn per operation (begin, stage one output
// item, CommitWithOptions with the policy and the run turn ID, manifests, final line, append
// and cleanup); only UIHints and MaxBytes of the policy reach a response.
func BenchmarkResponseCommitMeta(b *testing.B) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The turn stages each output item, then renders and appends one final line."}]}`
	event := outputItemEvent(0, item)
	for _, durability := range []DurabilityMode{DurabilityProcess, DurabilityTurn} {
		for _, policy := range benchMetaPolicies {
			b.Run(fmt.Sprintf("%s/%s", durability, policy.name), func(b *testing.B) {
				store, path := benchMetaStore(b, durability)
				options := ResponseCommitOptions{Metadata: policy.preferences, RunTurnID: benchMetaFacts.UI.TurnID}
				// A distinct fixed-width response ID per operation: an identical last line would be
				// deduplicated instead of appended.
				turnIDs, completed := make([]string, b.N), make([][]byte, b.N)
				for i := range turnIDs {
					turnIDs[i] = fmt.Sprintf("turn-%d", i)
					completed[i] = []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%010d","status":"completed","output":[%s]}}`, i, item))
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					turn, err := store.BeginTurn(turnIDs[i])
					if err != nil {
						b.Fatal(err)
					}
					if err := turn.StageOutputItem(event); err != nil {
						b.Fatal(err)
					}
					if _, err := turn.CommitWithOptions(completed[i], options, nil); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				reportLineBytes(b, path)
			})
		}
	}
}
