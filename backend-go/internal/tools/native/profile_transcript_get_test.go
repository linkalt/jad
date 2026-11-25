package native

import (
	"strings"
	"testing"
)

// get_part takes explicit turn.part addresses only; a range or a bare turn is refused, and it does
// not combine with the list selectors.
func TestProfileTranscriptGetPartRefusesRangesAndBareTurns(t *testing.T) {
	f := newPTFixture(t)
	for _, bad := range []string{"3", "3.1-3.2", "3.1-2", "0.1", "3.0", "x", "3.", ".2", "-1.2"} {
		out := f.call(map[string]any{"get_part": []any{bad}})
		if out.errorCode() != "invalid_get_part" || out.head["get_part"] != bad {
			t.Errorf("get_part %q: %v", bad, out.head)
		}
	}
	for key, value := range map[string]any{"part": []any{"user"}, "search": []any{"a"}, "turn_part": []any{"3"}} {
		if out := f.call(map[string]any{"get_part": []any{"3.1"}, key: value}); out.errorCode() != "conflicting_selectors" {
			t.Errorf("get_part with %s: %v", key, out.head)
		}
	}
}

// get_part answers in the order named, once per address, and names what is missing.
func TestProfileTranscriptGetPartOrderAndMissing(t *testing.T) {
	f := newPTFixture(t)
	out := f.call(map[string]any{"get_part": []any{"3.2", "9.1", "3.1", "3.2", "3.9"}})
	if out.body != "== 3.2 assistant\nthird answer\n\n== 3.1 user\nthird question" {
		t.Fatalf("body = %q", out.body)
	}
	missing, _ := out.head["missing"].([]any)
	if len(missing) != 2 || missing[0] != "9.1" || missing[1] != "3.9" {
		t.Fatalf("missing = %v", out.head["missing"])
	}
	if out := f.call(map[string]any{"get_part": []any{"9.9", "1.99"}}); out.errorCode() != "no_such_part" || out.head["holds"] != "1-5" {
		t.Fatalf("none: %v", out.head)
	}
	// A turn is found in the default file when both hold it; source backup reads the backup's own.
	if out := f.call(map[string]any{"get_part": []any{"3.1"}, "source": "backup"}); out.body != "== 3.1 user\nthird question [backup]" {
		t.Fatalf("backup: %q", out.body)
	}
	if out := f.call(map[string]any{"get_part": []any{"1.1"}, "source": "default"}); out.errorCode() != "no_such_part" {
		t.Fatalf("default has no turn 1: %v", out.head)
	}
}

// A long part is paged by max_detail_bytes; the pages joined are the whole text.
func TestProfileTranscriptGetPartPages(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxDetailBytes = 1024
	text := strings.Repeat("héllo wörld ", 400)
	ptTestWrite(t, f.messages, ptTestUser("q"), ptTestResponse(1, 1, ptTestMessage(text)))
	out := f.call(map[string]any{"source": "default", "get_part": []any{"1.2"}})
	var joined strings.Builder
	pages := 0
	for {
		pages++
		if len(out.text) > 1024+400 || !isValidUTF8(out.body) {
			t.Fatalf("page %d: %d bytes", pages, len(out.text))
		}
		joined.WriteString(out.body)
		if out.cursor() == "" {
			break
		}
		if out.head["span"] == nil {
			t.Fatalf("no span: %v", out.head)
		}
		out = f.call(map[string]any{"cursor": out.cursor()})
		if pages > 20 {
			t.Fatal("too many pages")
		}
	}
	if joined.String() != "== 1.2 assistant\n"+text || pages < 4 {
		t.Fatalf("pages %d, joined %d bytes", pages, joined.Len())
	}
}

// A page is also bounded by response_max_bytes.
func TestProfileTranscriptGetPartWithinResponseMaxBytes(t *testing.T) {
	f := newPTFixture(t)
	f.settings.ResponseMaxBytes = 2048
	ptTestWrite(t, f.messages, ptTestUser("q"), ptTestResponse(1, 1, ptTestMessage(strings.Repeat("abcdefgh ", 2000))))
	out := f.call(map[string]any{"source": "default", "get_part": []any{"1.2"}})
	if len(out.text) > 2048 || out.cursor() == "" {
		t.Fatalf("len %d cursor %q", len(out.text), out.cursor())
	}
}

// get_part is capped at max_list_entries addresses.
func TestProfileTranscriptGetPartCapsAddresses(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxListEntries = 2
	if out := f.call(map[string]any{"get_part": []any{"1.1", "1.2", "1.3"}}); out.errorCode() != "too_many_parts" {
		t.Fatalf("head = %v", out.head)
	}
}

// Several long parts page as one text: the pages joined are the blocks joined, and a later part
// is reached though the earlier ones were only partly kept.
func TestProfileTranscriptGetPartPagesAcrossParts(t *testing.T) {
	f := newPTFixture(t)
	f.settings.MaxDetailBytes = 1024
	first, second := strings.Repeat("a1 ", 1000), strings.Repeat("b2 ", 900)
	ptTestWrite(t, f.messages, ptTestUser("q"), ptTestResponse(1, 1, ptTestMessage(first)), ptTestUser("r"), ptTestResponse(2, 1, ptTestMessage(second)))
	out := f.call(map[string]any{"source": "default", "get_part": []any{"2.2", "1.2", "2.1"}})
	var joined strings.Builder
	for pages := 0; ; pages++ {
		joined.WriteString(out.body)
		if out.cursor() == "" {
			break
		}
		if pages > 20 {
			t.Fatal("too many pages")
		}
		out = f.call(map[string]any{"cursor": out.cursor()})
	}
	want := "== 2.2 assistant\n" + second + "\n\n== 1.2 assistant\n" + first + "\n\n== 2.1 user\nr"
	if joined.String() != want {
		t.Fatalf("joined %d bytes, want %d\n%q", joined.Len(), len(want), joined.String()[:min(joined.Len(), 80)])
	}
}
