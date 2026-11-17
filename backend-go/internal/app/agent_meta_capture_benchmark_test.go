package app

import (
	"testing"

	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
)

var benchCaptureSink transcript.InputMeta

// BenchmarkInitiatingMetaCapture measures the owner's capture of one initiating input's facts
// in boundRunner.runLocked: the run's MetadataPreferences, the requested settings and the UI
// hint, from values already loaded (nothing is read or resolved). It is the same work whatever
// the policy says; the policy decides only what the append encodes (see the transcript
// package's BenchmarkMetaRecordEncode and BenchmarkInputAppendMeta).
func BenchmarkInitiatingMetaCapture(b *testing.B) {
	config := sessionfs.SessionConfig{ModelDefault: "openai/gpt-5@high", ReasoningEffort: "high"}
	config.Persistence.Meta = sessionfs.PersistenceMeta{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 4096}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		preferences := metadataPreferences(config.Persistence.Meta)
		benchCaptureSink = transcript.InputMeta{
			Settings: requestedSettings(config, "", false),
			UI:       session.InitiatingUI("turn_0123456789abcdef", "client-0123456789abcdef", false),
		}
		if !preferences.UIHints {
			b.Fatal("policy lost")
		}
	}
}
