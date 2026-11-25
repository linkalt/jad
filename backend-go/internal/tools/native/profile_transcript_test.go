package native

import (
	"os"
	"strings"
	"testing"
)

// The unfiltered call lists the newest parts of backup and default, oldest first, numbered
// turn.part, with the backup turns the default file keeps again hidden.
func TestProfileTranscriptListsBackupThenDefaultWithoutDuplicates(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{})
	want := []string{
		"--- source: backup ---",
		"1.1 user: first question about alpha",
		"1.2 reasoning: think alpha content",
		`1.3 tool_call exec: {"cmd":"ls -la","note":"x"}`,
		"1.4 tool_result exec (ok): {\"exit\":0} file1 file2",
		"1.5 assistant: answer one",
		"2.1 user: second question",
		"2.2 reasoning: plan two summary",
		"2.3 assistant: answer two",
		"--- source: default ---",
		"3.1 user: third question",
		"3.2 assistant: third answer",
		"4.1 user: fourth question",
		"4.2 assistant: fourth answer",
		"5.1 user: fifth question",
		`5.2 tool_call exec: {"cmd":"false"}`,
		"5.3 tool_result exec (error): {\"exit\":1} boom",
		"5.4 assistant: answer five",
	}
	if got := out.lines(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if out.head["holds"] != "1-5" || out.cursor() != "" {
		t.Fatalf("head = %v", out.head)
	}
}

// A part is not a messages.jsonl step: the response of turn 1 holds a reasoning item and a call
// (one session_step), which are two parts, and the result line has no step at all.
func TestProfileTranscriptPartsAreNotSteps(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{"get_part": []any{"1.2", "1.3", "1.4"}})
	want := "== 1.2 reasoning\nthink alpha content\n\n" +
		"== 1.3 tool_call exec c1\n{\"cmd\":\"ls -la\",\"note\":\"x\"}\n\n" +
		"== 1.4 tool_result exec (ok) c1\n{\"exit\":0}\nfile1 file2"
	if out.body != want {
		t.Fatalf("body = %q, want %q", out.body, want)
	}
}

// Reasoning shows its summary when it has one, else its content; get_part shows both.
func TestProfileTranscriptReasoningSummaryBeforeContent(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{"part": []any{"reasoning"}})
	if got := strings.Join(out.lines(), "\n"); !strings.Contains(got, "1.2 reasoning: think alpha content") || !strings.Contains(got, "2.2 reasoning: plan two summary") || strings.Contains(got, "content two") {
		t.Fatalf("lines = %s", got)
	}
	detail := f.call(map[string]any{"get_part": []any{"2.2"}})
	if detail.body != "== 2.2 reasoning\n[summary]\nplan two summary\n[content]\ncontent two" {
		t.Fatalf("body = %q", detail.body)
	}
}

// A reasoning item with no text (redacted) is no part and takes no number.
func TestProfileTranscriptSkipsReasoningWithoutText(t *testing.T) {
	f := newPTFixture(t)
	ptTestWrite(t, f.messages,
		ptTestUser("q"),
		ptTestResponse(1, 1, ptTestReasoning("", ""), ptTestMessage("a")))
	out := f.call(map[string]any{"source": "default"})
	if got := strings.Join(out.lines(), "\n"); got != "1.1 user: q\n1.2 assistant: a" {
		t.Fatalf("lines = %q", got)
	}
}

// Lines that are no known part are markers so the numbers stay put; a kind filter or a search leaves them out.
func TestProfileTranscriptMarkersKeepNumbering(t *testing.T) {
	f := newPTFixture(t)
	ptTestWrite(t, f.messages,
		ptTestUser("q"),
		"not json",
		`{"type":"compaction"}`,
		ptTestResponse(1, 1, map[string]any{"type": "web_search_call"}, ptTestMessage("a")))
	out := f.call(map[string]any{"source": "default"})
	want := "1.1 user: q\n1.2 marker: [unreadable record]\n1.3 marker: [compaction]\n1.4 marker: [web_search_call]\n1.5 assistant: a"
	if got := strings.Join(out.lines(), "\n"); got != want {
		t.Fatalf("lines = %q", got)
	}
	if got := f.call(map[string]any{"source": "default", "part": []any{"assistant"}}).body; got != "1.5 assistant: a" {
		t.Fatalf("filtered = %q", got)
	}
	if got := f.call(map[string]any{"source": "default", "search": []any{"a"}}).lines(); len(got) != 1 || strings.Contains(got[0], "marker") {
		t.Fatalf("search lines = %q", got)
	}
}

// A line over line_max_bytes is a marker, not an error.
func TestProfileTranscriptOversizedLineIsAMarker(t *testing.T) {
	f := newPTFixture(t)
	f.settings.LineMaxBytes = 1024
	ptTestWrite(t, f.messages, ptTestUser("q"), ptTestResponse(1, 1, ptTestMessage(strings.Repeat("x", 5000))))
	out := f.call(map[string]any{"source": "default"})
	if got := out.lines(); len(got) != 2 || !strings.HasPrefix(got[1], "1.2 marker: [line of ") || !strings.Contains(got[1], "skipped") {
		t.Fatalf("lines = %q", got)
	}
}

// Data URLs are replaced and the whitespace of a preview is collapsed.
func TestProfileTranscriptPreviewCollapsesWhitespaceAndDataURLs(t *testing.T) {
	f := newPTFixture(t)
	ptTestWrite(t, f.messages, ptTestUser("a\n\n  b\tc data:image/png;base64,"+strings.Repeat("QUJD", 40)+" end"))
	out := f.call(map[string]any{"source": "default"})
	if got := out.body; !strings.HasPrefix(got, "1.1 user: a b c [data URL ") || !strings.HasSuffix(got, " bytes] end") {
		t.Fatalf("body = %q", got)
	}
}

// The tool reads and never writes: the files are as they were.
func TestProfileTranscriptNeverWrites(t *testing.T) {
	f := newPTFixture(t)
	before := map[string]os.FileInfo{}
	for _, path := range []string{f.messages, f.backup} {
		info, _ := os.Stat(path)
		before[path] = info
	}
	f.call(map[string]any{})
	f.call(map[string]any{"search": []any{"alpha"}})
	f.call(map[string]any{"get_part": []any{"1.1"}})
	entries, _ := os.ReadDir(f.dir)
	if len(entries) != 2 {
		t.Fatalf("entries = %v", entries)
	}
	for path, info := range before {
		after, _ := os.Stat(path)
		if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			t.Fatalf("%s changed", path)
		}
	}
}

// An unfinished last line (a run is writing it) is not a part yet.
func TestProfileTranscriptIgnoresAnUnfinishedLastLine(t *testing.T) {
	f := newPTFixture(t)
	file, err := os.OpenFile(f.messages, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(`{"type":"message","role":"user","content":"half`)
	file.Close()
	out := f.call(map[string]any{"source": "default"})
	if strings.Contains(out.body, "half") || !strings.Contains(out.body, "5.4 assistant: answer five") {
		t.Fatalf("body = %q", out.body)
	}
}

// No transcript at all, or none matching.
func TestProfileTranscriptEmptyAnswers(t *testing.T) {
	f := newPTFixture(t)
	if out := f.call(map[string]any{"source": "test"}); out.errorCode() != "no_transcript" {
		t.Fatalf("test source: %v", out.head)
	}
	if err := os.Remove(f.backup); err != nil {
		t.Fatal(err)
	}
	if out := f.call(map[string]any{"source": "backup"}); out.errorCode() != "no_transcript" {
		t.Fatalf("backup: %v", out.head)
	}
	if out := f.call(map[string]any{}); out.errorCode() != "" || !strings.Contains(out.body, "3.1 user: third question") || strings.Contains(out.body, "--- source") {
		t.Fatalf("default only: %q", out.text)
	}
	if err := os.Remove(f.messages); err != nil {
		t.Fatal(err)
	}
	if out := f.call(map[string]any{}); out.errorCode() != "no_transcript" {
		t.Fatalf("none: %v", out.head)
	}
	f2 := newPTFixture(t)
	if out := f2.call(map[string]any{"search": []any{"zzz-not-there"}}); out.errorCode() != "no_matching_parts" || out.head["holds"] != "1-5" {
		t.Fatalf("no match: %v", out.head)
	}
}
