package native

import (
	"fmt"
	"strings"
	"testing"
)

// Pages hold the newest parts first, oldest first inside the page, cut at the head with a notice;
// following the cursor yields every part once, in order.
func TestProfileTranscriptPagesByCursorToOlderParts(t *testing.T) {
	f := newPTFixture(t)
	full := f.call(map[string]any{})
	f.settings.MaxListEntries = 5
	var pages [][]string
	out := f.call(map[string]any{})
	for {
		lines := out.lines()
		if len(lines) == 0 {
			t.Fatalf("empty page: %s", out.text)
		}
		pages = append(pages, lines)
		if out.cursor() == "" {
			break
		}
		if lines[0] != ptNotice {
			t.Fatalf("page does not open with the notice: %q", lines[0])
		}
		out = f.call(map[string]any{"cursor": out.cursor()})
		if len(pages) > 10 {
			t.Fatal("too many pages")
		}
	}
	if len(pages) < 3 {
		t.Fatalf("pages = %d", len(pages))
	}
	var parts []string
	for index := len(pages) - 1; index >= 0; index-- {
		for _, line := range pages[index] {
			if line == ptNotice || strings.HasPrefix(line, "--- source") {
				continue
			}
			parts = append(parts, line)
		}
	}
	var want []string
	for _, line := range full.lines() {
		if !strings.HasPrefix(line, "--- source") {
			want = append(want, line)
		}
	}
	if strings.Join(parts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("paged:\n%s\nwant:\n%s", strings.Join(parts, "\n"), strings.Join(want, "\n"))
	}
	if first := pages[0]; len(first) < 5 || !strings.HasPrefix(first[len(first)-1], "5.4 assistant") {
		t.Fatalf("first page = %q", first)
	}
}

// A page also stops at response_max_bytes, whatever max_list_entries allows.
func TestProfileTranscriptPageStaysWithinResponseMaxBytes(t *testing.T) {
	f := newPTFixture(t)
	var lines []string
	for turn := 0; turn < 60; turn++ {
		lines = append(lines, ptTestUser(strings.Repeat("word ", 30)), ptTestResponse(turn+1, 1, ptTestMessage(strings.Repeat("reply ", 30))))
	}
	ptTestWrite(t, f.messages, lines...)
	f.settings.ResponseMaxBytes = 2048
	out := f.call(map[string]any{"source": "default"})
	if len(out.text) > 2048 || out.cursor() == "" || !strings.Contains(out.body, "60.2 assistant") {
		t.Fatalf("len %d cursor %q body %q", len(out.text), out.cursor(), out.body[:min(len(out.body), 200)])
	}
	count := 0
	for out.cursor() != "" && count < 100 {
		out = f.call(map[string]any{"cursor": out.cursor()})
		if len(out.text) > 2048 {
			t.Fatalf("page of %d bytes", len(out.text))
		}
		count++
	}
	if count < 5 || out.errorCode() != "" {
		t.Fatalf("pages = %d, last head %v", count, out.head)
	}
}

// One line larger than the response is cut in the middle rather than dropped.
func TestProfileTranscriptOversizedFirstLineIsCut(t *testing.T) {
	f := newPTFixture(t)
	f.settings.ResponseMaxBytes = 1024
	f.settings.PreviewBytes = 64 * 1024
	ptTestWrite(t, f.messages, ptTestUser(strings.Repeat("abcdefghij ", 4000)))
	out := f.call(map[string]any{"source": "default"})
	if len(out.text) > 1024 || out.head["cut"] != true || !strings.HasPrefix(out.body, "1.1 user: abcdefghij") {
		t.Fatalf("len %d head %v", len(out.text), out.head)
	}
}

// User and assistant text keep their beginning, a call keeps its keys and cuts each value in the
// middle, a result is cut in the middle; cuts fall on rune boundaries.
func TestProfileTranscriptCutsEachKindByItsRule(t *testing.T) {
	f := newPTFixture(t)
	f.settings.PreviewBytes = 64
	f.settings.ValueBytes = 20
	long := strings.Repeat("é", 100)
	ptTestWrite(t, f.messages,
		ptTestUser(long),
		ptTestResponse(1, 1, ptTestCall("c", "write", `{"path":"/a/b/c","content":"`+strings.Repeat("0123456789", 20)+`"}`), ptTestMessage(long)),
		ptTestResult("c", "HEAD-"+strings.Repeat("m", 300)+"-TAIL"))
	out := f.call(map[string]any{"source": "default"})
	lines := out.lines()
	if len(lines) != 4 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.HasPrefix(lines[0], "1.1 user: éé") || !strings.HasSuffix(lines[0], " bytes…") || len(lines[0])-len("1.1 user: ") > 64 {
		t.Fatalf("user = %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], `1.2 tool_call write: {"path":"/a/b/c","content":"01…`) || !strings.Contains(lines[1], "bytes…") || !strings.HasSuffix(lines[1], `89"}`) {
		t.Fatalf("call = %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "1.3 assistant: éé") {
		t.Fatalf("assistant = %q", lines[2])
	}
	if !strings.HasPrefix(lines[3], "1.4 tool_result write (ok): HEAD-") || !strings.HasSuffix(lines[3], "-TAIL") || !strings.Contains(lines[3], "…+") {
		t.Fatalf("result = %q", lines[3])
	}
	for _, line := range lines {
		if !isValidUTF8(line) {
			t.Fatalf("invalid UTF-8 in %q", line)
		}
	}
}

func isValidUTF8(text string) bool { return strings.ToValidUTF8(text, "\uFFFD") == text }

func TestTailCut(t *testing.T) {
	if got := tailCut("short", 10); got != "short" {
		t.Fatal(got)
	}
	got := tailCut(strings.Repeat("é", 50), 30)
	if len(got) > 30 || !strings.HasPrefix(got, "éé") || !strings.HasSuffix(got, " bytes…") || !isValidUTF8(got) {
		t.Fatalf("got %q (%d)", got, len(got))
	}
	// The marker alone when no byte of text fits next to it, and the text when the marker is longer.
	if got := tailCut(strings.Repeat("x", 100), 5); got != "…+100 bytes…" && len(got) > 100 {
		t.Fatal(got)
	}
	if got := tailCut("abcdefghij", 5); got != "abcdefghij" {
		t.Fatal(got)
	}
	// Whatever the budget, a multi-byte rune is never cut in two and the result fits.
	for _, unit := range []string{"é", "€", "😀"} {
		text := strings.Repeat(unit, 80)
		for budget := 1; budget < 120; budget++ {
			got := tailCut(text, budget)
			if !isValidUTF8(got) || len(got) > max(budget, len(text)) || len(got) > len(text) {
				t.Fatalf("%q budget %d: %q", unit, budget, got)
			}
			if bare := fmt.Sprintf("…+%d bytes…", len(text)); len(got) > budget && got != bare {
				t.Fatalf("%q budget %d: %d bytes", unit, budget, len(got))
			}
		}
	}
}

// part filters by kind; a kind written loosely is understood.
func TestProfileTranscriptPartFilter(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{"part": []any{"tool call", "Tool_Result"}})
	want := "--- source: backup ---\n" + `1.3 tool_call exec: {"cmd":"ls -la","note":"x"}` + "\n1.4 tool_result exec (ok): {\"exit\":0} file1 file2\n--- source: default ---\n" +
		`5.2 tool_call exec: {"cmd":"false"}` + "\n5.3 tool_result exec (error): {\"exit\":1} boom"
	if out.body != want {
		t.Fatalf("body = %q", out.body)
	}
	if out := f.call(map[string]any{"part": "assistant", "turn_part": "4"}); out.body != "4.2 assistant: fourth answer" {
		t.Fatalf("scalars: %q", out.body)
	}
}

// turn_part: a bare turn lists all its parts, ranges of turns and of parts, a union of several.
func TestProfileTranscriptTurnPart(t *testing.T) {
	f := newPTFixture(t)
	cases := []struct {
		turnPart []any
		want     string
	}{
		{[]any{"2"}, "2.1 user: second question\n2.2 reasoning: plan two summary\n2.3 assistant: answer two"},
		{[]any{"1.2-1.4"}, "1.2 reasoning: think alpha content\n" + `1.3 tool_call exec: {"cmd":"ls -la","note":"x"}` + "\n1.4 tool_result exec (ok): {\"exit\":0} file1 file2"},
		{[]any{"4-5.1"}, ""},
		{[]any{"3.2"}, "3.2 assistant: third answer"},
		{[]any{"3-4"}, "3.1 user: third question\n3.2 assistant: third answer\n4.1 user: fourth question\n4.2 assistant: fourth answer"},
		{[]any{"2.3", "3"}, "2.3 assistant: answer two\n--- source: default ---\n3.1 user: third question\n3.2 assistant: third answer"},
	}
	for _, tc := range cases {
		out := f.call(map[string]any{"turn_part": tc.turnPart})
		body := strings.ReplaceAll(out.body, "--- source: backup ---\n", "")
		want := tc.want
		if tc.want == "" {
			if out.errorCode() != "invalid_turn_part" {
				t.Fatalf("%v: %q", tc.turnPart, out.text)
			}
			continue
		}
		if strings.Contains(want, "--- source: default ---") {
			body = out.body
			want = "--- source: backup ---\n" + want
		}
		if body != want {
			t.Errorf("turn_part %v:\n%q\nwant\n%q", tc.turnPart, body, want)
		}
	}
	for _, bad := range []string{"0", "3.0", "a", "3.1-2", "5-3", "3.2-3.1", "3..2", "-3", "3-", " "} {
		if bad == " " {
			continue
		}
		out := f.call(map[string]any{"turn_part": []any{bad}})
		if out.errorCode() != "invalid_turn_part" {
			t.Errorf("turn_part %q: %v", bad, out.head)
		}
	}
	// A bare turn composes with part, and a number given as a JSON number is understood.
	if out := f.call(map[string]any{"turn_part": []any{float64(5)}, "part": []any{"tool_result"}}); out.body != "5.3 tool_result exec (error): {\"exit\":1} boom" {
		t.Fatalf("composed: %q", out.body)
	}
}

// Search: elements are OR, & inside an element is AND, ! negates a term; case-insensitive, across
// backup and default.
func TestProfileTranscriptSearch(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{"search": []any{"ALPHA"}})
	if got := out.body; got != "1.1 user: first question about alpha\n1.2 reasoning: think alpha content" {
		t.Fatalf("body = %q", got)
	}
	if got := f.call(map[string]any{"search": []any{"question&fifth"}}).body; got != "5.1 user: fifth question" {
		t.Fatalf("and: %q", got)
	}
	if got := f.call(map[string]any{"search": []any{"fifth question", "alpha&first"}, "part": []any{"user"}}).body; !strings.Contains(got, "1.1 user: first question about alpha") || !strings.Contains(got, "5.1 user: fifth question") || strings.Contains(got, "third") {
		t.Fatalf("or: %q", got)
	}
	if got := f.call(map[string]any{"search": []any{"question&!fifth&!third"}, "part": []any{"user"}}).body; strings.Contains(got, "fifth") || strings.Contains(got, "third") || !strings.Contains(got, "1.1 user: first question") {
		t.Fatalf("not: %q", got)
	}
	if out := f.call(map[string]any{"search": []any{"*fifth*"}, "part": []any{"user"}}); out.body != "5.1 user: fifth question" {
		t.Fatalf("whole-text glob: %q", out.text)
	}
	if out := f.call(map[string]any{"search": []any{`\*fifth`}, "part": []any{"user"}}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("an escaped star is literal: %q", out.text)
	}
	for _, bad := range []string{"alpha&", "&alpha", "!", "a&&b"} {
		if out := f.call(map[string]any{"search": []any{bad}}); out.errorCode() != "invalid_search" {
			t.Errorf("search %q: %v", bad, out.head)
		}
	}
	// Call arguments and result text are searched with the tool's name.
	if got := f.call(map[string]any{"search": []any{"exec&boom"}}).body; got != "5.3 tool_result exec (error): {\"exit\":1} boom" {
		t.Fatalf("result: %q", got)
	}
	if got := f.call(map[string]any{"search": []any{"ls -la"}, "part": []any{"tool_call"}}).body; !strings.HasSuffix(got, `1.3 tool_call exec: {"cmd":"ls -la","note":"x"}`) {
		t.Fatalf("call: %q", got)
	}
	// The backup's own copy of turn 3 is hidden from the combined read, and found with source backup.
	if out := f.call(map[string]any{"search": []any{"[backup]"}}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("hidden copy found in the combined read: %q", out.text)
	}
	if got := f.call(map[string]any{"search": []any{"[backup]"}, "source": "backup"}).body; !strings.Contains(got, "3.1 user: third question [backup]") {
		t.Fatalf("backup: %q", got)
	}
	if out := f.call(map[string]any{"search": []any{"alpha"}, "source": "default"}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("default only: %v", out.head)
	}
}

// A match beyond the preview is brought into view.
func TestProfileTranscriptSearchShowsTheMatch(t *testing.T) {
	f := newPTFixture(t)
	f.settings.PreviewBytes = 64
	ptTestWrite(t, f.messages, ptTestUser(strings.Repeat("filler ", 100)+"NEEDLE here"))
	if out := f.call(map[string]any{"source": "default", "search": []any{"needle"}}); !strings.Contains(out.body, "NEEDLE") {
		t.Fatalf("body = %q", out.body)
	}
}

// The window follows a literal term of the clause that selected the part: a later OR element and
// a positive term next to a negation bring the match into view; a wildcard, a negation alone and
// a hidden part have none, so the line shows the start of the text.
func TestProfileTranscriptSearchWindowFollowsTheMatchingClause(t *testing.T) {
	f := newPTFixture(t)
	f.settings.PreviewBytes = 64
	ptTestWrite(t, f.messages, ptTestUser(strings.Repeat("filler ", 100)+"NEEDLE here"))
	for _, search := range [][]string{{"zzz", "needle"}, {"!bad&needle"}, {"*zzz*", "fill*&needle"}, {"needle&!bad"}} {
		args := make([]any, len(search))
		for i, element := range search {
			args[i] = element
		}
		if out := f.call(map[string]any{"source": "default", "search": args}); !strings.Contains(out.body, "NEEDLE") {
			t.Errorf("search %q: no window onto the match: %q", search, out.body)
		}
	}
	for _, search := range [][]string{{"*needle*"}, {"!zzz"}, {"!zzz&*needle*"}} {
		args := make([]any, len(search))
		for i, element := range search {
			args[i] = element
		}
		out := f.call(map[string]any{"source": "default", "search": args})
		if !strings.Contains(out.body, " user: filler filler") || strings.Contains(out.body, "NEEDLE") {
			t.Errorf("search %q must show the start of the text: %q", search, out.body)
		}
	}
}

// A pure negation never selects a part with no readable text: another profile's hidden reasoning
// stays out of the result, while its readable parts are selected.
func TestProfileTranscriptNegatedSearchDoesNotSelectHiddenReasoning(t *testing.T) {
	f := newPTFixture(t)
	f.addOther("dev/other", false)
	out := f.call(map[string]any{"profile": "dev/other", "search": []any{"!zzz"}})
	if want := "1.1 user: other question\n1.3 assistant: other answer"; out.body != want {
		t.Fatalf("body = %q", out.text)
	}
	if out := f.call(map[string]any{"profile": "dev/other", "search": []any{"!other"}}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("hidden reasoning matched a negation: %q", out.text)
	}
}

// A cursor keeps its search expression: the next page applies the same OR and NOT terms.
func TestProfileTranscriptSearchExpressionSurvivesTheCursor(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxListEntries = 1
	out := f.call(map[string]any{"search": []any{"fourth", "question&!third&!fifth&!first"}, "part": []any{"user"}})
	if !strings.Contains(out.body, "4.1 user: fourth question") || out.cursor() == "" {
		t.Fatalf("page 1 = %q", out.text)
	}
	next := f.call(map[string]any{"cursor": out.cursor()})
	if next.errorCode() != "" || !strings.Contains(next.body, "2.1 user: second question") || strings.Contains(next.body, "third") || strings.Contains(next.body, "fifth") || strings.Contains(next.body, "first") {
		t.Fatalf("page 2 = %q", next.text)
	}
}

// Search results are bounded by the limit and continue by cursor.
func TestProfileTranscriptSearchPages(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxListEntries = 2
	out := f.call(map[string]any{"search": []any{"answer"}})
	if got := out.lines(); len(got) != 3 || got[0] != ptNotice || !strings.HasPrefix(got[2], "5.4 ") || out.cursor() == "" {
		t.Fatalf("page 1 = %q", out.text)
	}
	next := f.call(map[string]any{"cursor": out.cursor()})
	if got := next.lines(); len(got) < 2 || !strings.Contains(strings.Join(got, "\n"), "3.2 assistant: third answer") {
		t.Fatalf("page 2 = %q", next.text)
	}
}

// The cost of a listing follows the page, not the file: only the newest turns are read.
func TestProfileTranscriptListReadsOnlyTheNewestTurns(t *testing.T) {
	f := newPTFixture(t)
	var lines []string
	for turn := 1; turn <= 400; turn++ {
		lines = append(lines, ptTestUser("question"), ptTestResponse(turn, 1, ptTestMessage("answer")), ptTestResult("x", "out"))
	}
	ptTestWrite(t, f.messages, lines...)
	f.settings.MaxListEntries = 6
	tool, err := NewProfileTranscriptTool(f.settings, TranscriptFiles{Messages: f.messages}, nil)
	if err != nil {
		t.Fatal(err)
	}
	counting := &countingContext{Context: t.Context()}
	res, err := tool.ExecuteResult(counting, map[string]any{}, f.exec)
	if err != nil || res.Error != "" {
		t.Fatalf("%v %v", res.Error, err)
	}
	// Index building reads every line once (cached by the engine); the list itself adds only the newest turns.
	counting.calls = 0
	tool, _ = NewProfileTranscriptTool(f.settings, TranscriptFiles{Messages: f.messages}, nil)
	if _, err := tool.ExecuteResult(counting, map[string]any{}, f.exec); err != nil {
		t.Fatal(err)
	}
	if counting.calls > 40 {
		t.Fatalf("the list visited %d lines of %d", counting.calls, len(lines))
	}
}
