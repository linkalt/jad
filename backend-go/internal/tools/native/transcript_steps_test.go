package native

import (
	"strings"
	"testing"
)

func TestReplaceDataURLsLeavesTextWithoutADataURLUntouched(t *testing.T) {
	text := strings.Repeat("plain tool output ", 4096)
	if allocs := testing.AllocsPerRun(10, func() { replaceDataURLs(text) }); allocs != 0 {
		t.Fatalf("text without a data URL allocated %v times; it must be returned as is", allocs)
	}
	if got := replaceDataURLs("see data:image/png;base64," + strings.Repeat("A", 64) + " here"); got != "see [data URL 86 bytes] here" {
		t.Fatalf("data URL not replaced: %q", got)
	}
}

// A line the scan skipped as too long becomes a marker step that names the setting the profile_transcript
// tool reads its limit from, tools.extension.profile_transcript.line_max_bytes (the extension was
// renamed from transcript, and the old key no longer exists).
func TestTranscriptWalkOverLongLineMarkerNamesTheProfileTranscriptKey(t *testing.T) {
	walk := newTranscriptWalk([]transcriptTurn{{off: 0, number: 1}}, 0, "", 200, 80)
	walk.visit(transcriptLine{off: 0, length: 4242, tooLong: true})
	if len(walk.steps) != 1 {
		t.Fatalf("steps = %d, want one marker", len(walk.steps))
	}
	step := walk.steps[0]
	const want = "[line of 4242 bytes skipped: over tools.extension.profile_transcript.line_max_bytes]"
	if step.kind != "marker" || step.line != want {
		t.Fatalf("step = %q %q, want marker %q", step.kind, step.line, want)
	}
}
