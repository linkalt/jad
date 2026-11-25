package native

import (
	"os"
	"strings"
	"testing"
)

// A cursor holds every selector of its call: it is used alone, and a call that gives more is refused.
func TestProfileTranscriptCursorIsStandalone(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxListEntries = 3
	page := f.call(map[string]any{"search": []any{"question"}, "part": []any{"user"}})
	if page.cursor() == "" {
		t.Fatalf("no cursor: %q", page.text)
	}
	next := f.call(map[string]any{"cursor": page.cursor()})
	if got := next.body; !strings.Contains(got, "2.1 user: second question") || strings.Contains(got, "assistant") || strings.Contains(got, "5.1") {
		t.Fatalf("the cursor lost its filters: %q", got)
	}
	for key, value := range map[string]any{"profile": "dev/other", "source": "default", "part": []any{"user"}, "search": []any{"a"}, "turn_part": []any{"1"}, "get_part": []any{"1.1"}} {
		if out := f.call(map[string]any{"cursor": page.cursor(), key: value}); out.errorCode() != "conflicting_selectors" {
			t.Errorf("cursor with %s: %v", key, out.head)
		}
	}
	for _, bad := range []string{"nope", "e30", "eyJ2IjoyfQ"} {
		if out := f.call(map[string]any{"cursor": bad}); out.errorCode() != "invalid_cursor" {
			t.Errorf("cursor %q: %v", bad, out.head)
		}
	}
	profile, source, ok := ProfileTranscriptCursorTarget(page.cursor())
	if !ok || profile != "" || source != "" {
		t.Fatalf("target = %q %q %v", profile, source, ok)
	}
	if _, _, ok := ProfileTranscriptCursorTarget("nope"); ok {
		t.Fatal("garbage is not a cursor")
	}
}

// Appends to the live file keep a cursor valid (it pages backward); a compaction or a reset, which
// changes the first line of a file, makes it stale.
func TestProfileTranscriptCursorSurvivesAppendsAndGoesStaleOnRewrite(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxListEntries = 4
	page := f.call(map[string]any{})
	if page.cursor() == "" {
		t.Fatal("no cursor")
	}
	file, err := os.OpenFile(f.messages, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString(ptTestUser("sixth question") + "\n" + ptTestResponse(6, 1, ptTestMessage("answer six")) + "\n")
	file.Close()
	next := f.call(map[string]any{"cursor": page.cursor()})
	if next.errorCode() != "" || !strings.Contains(next.body, "4.2 assistant: fourth answer") || strings.Contains(next.body, "5.") || strings.Contains(next.body, "6.1") {
		t.Fatalf("after an append: %q %v", next.body, next.head)
	}
	ptTestWrite(t, f.messages, ptTestUser("reset"), ptTestResponse(1, 1, ptTestMessage("new")))
	if out := f.call(map[string]any{"cursor": page.cursor()}); out.errorCode() != "cursor_stale" {
		t.Fatalf("after a rewrite: %v", out.head)
	}
	// A rewritten backup makes a combined cursor stale too.
	f = newPTFixture(t)
	f.settings.MaxListEntries = 4
	page = f.call(map[string]any{})
	ptTestWrite(t, f.backup, ptTestUser("another history"))
	if out := f.call(map[string]any{"cursor": page.cursor()}); out.errorCode() != "cursor_stale" {
		t.Fatalf("after a backup rewrite: %v", out.head)
	}
}

// A get_part cursor continues the same text.
func TestProfileTranscriptCursorForGetPartIsStale(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxDetailBytes = 1024
	ptTestWrite(t, f.messages, ptTestUser("q"), ptTestResponse(1, 1, ptTestMessage(strings.Repeat("abcdefgh ", 500))))
	page := f.call(map[string]any{"source": "default", "get_part": []any{"1.2"}})
	ptTestWrite(t, f.messages, ptTestUser("other first line"))
	if out := f.call(map[string]any{"cursor": page.cursor()}); out.errorCode() != "cursor_stale" {
		t.Fatalf("head = %v", out.head)
	}
}
