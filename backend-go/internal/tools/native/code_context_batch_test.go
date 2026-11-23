package native

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func TestCodeContextBatchReadRunsEveryItemInOneWrite(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("b.go", numbered("b", 10))
	// path and priority given once apply to every item; an item's own field wins. With a
	// description each range is saved without printing its code.
	got := f.call(`{"action":"read","task":"T-30","items":[
		{"start":1,"end":2,"description":"first","path":"b.go","priority":2},
		{"start":20,"end":21,"description":"outside the file","path":"b.go","priority":2},
		{"start":4,"end":5,"description":"second","priority":1,"path":"b.go"},
		{"start":1,"end":2,"description":"first again","path":"b.go","priority":2}]}`)
	want := ccV2(1, "saved: #1 failed #2 #1\n"+
		"item 2 failed (range_outside_file): b.go has 10 lines; the range is 20-21\n")
	if got != want {
		t.Fatalf("batch read answered:\n%s\nwant:\n%s", got, want)
	}
	if list := f.call(`{"action":"list","task":"T-30"}`); list != ccV2(1, "#2 p1 b.go:4-5  second\n#1 p2 b.go:1-2  first again\n") {
		t.Fatalf("saved entries are not the two good items:\n%s", list)
	}
}

func TestCodeContextBatchUpdateAndMissingFields(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("u.go", numbered("u", 6))
	f.call(`{"action":"read","task":"T-31","items":[
		{"start":1,"end":2,"description":"one","path":"u.go","priority":3},
		{"start":3,"end":4,"description":"two","path":"u.go","priority":3}]}`)
	got := f.call(`{"action":"update","task":"T-31","items":[{"id":1,"description":"one, described"},{"id":9,"description":"none"},{"id":2,"priority":1},{"priority":2}]}`)
	want := ccV2(2, "saved: #1 failed #2 failed\n"+
		"item 2 failed (entry_not_found): task T-31 has no entry 9\n"+
		"item 4 failed (missing_fields): update needs id\n")
	if got != want {
		t.Fatalf("batch update answered:\n%s\nwant:\n%s", got, want)
	}
	// A read item without its range fails on its own, as a single read without one does.
	got = f.call(`{"action":"read","task":"T-31","items":[
		{"start":5,"path":"u.go"},
		{"start":5,"end":6,"description":"five","path":"u.go"}]}`)
	if got != ccV2(3, "saved: failed #3\nitem 1 failed (missing_fields): read needs path, start and end\n") {
		t.Fatalf("missing fields of one item were not reported on that item:\n%s", got)
	}
	if got := f.call(`{"action":"read","task":"T-31","items":[{"path":"u.go","start":5}]}`); ccCode(t, got) != "missing_fields" || !strings.Contains(got, "read needs path, start and end") {
		t.Fatalf("a single read without end was not refused:\n%s", got)
	}
}

func TestCodeContextBatchAllFailedWritesNothing(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("e.go", "only\n")
	got := f.call(`{"action":"update","task":"T-32","task_description":"never written","items":[{"id":1,"description":"x"},{"id":2,"description":"y"}]}`)
	if !strings.HasPrefix(got, "{\"error\":\"all_items_failed\"}\n") ||
		!strings.Contains(got, "item 1 (entry_not_found): task T-32 has no entry 1") || !strings.Contains(got, "item 2 (entry_not_found): task T-32 has no entry 2") {
		t.Fatalf("a batch with no item done is not a tool error naming each item:\n%s", got)
	}
	// Not even the task description was written.
	if got := f.call(`{}`); got != "{}\n" {
		t.Fatalf("a call whose every item failed wrote the task:\n%s", got)
	}
	small := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxBatchItems = 2 })
	if got := small.call(`{"action":"read","task":"T-32","items":[
		{"start":1,"end":1,"path":"e.go"},
		{"start":1,"end":1,"path":"e.go"},
		{"start":1,"end":1,"path":"e.go"}]}`); ccCode(t, got) != "too_many_items" || !strings.Contains(got, "max_batch_items is 2") {
		t.Fatalf("max_batch_items was not enforced:\n%s", got)
	}
}

func TestCodeContextBatchReadKeepsTheOutputBudget(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxOutputBytes = 10 })
	f.write("r1.go", "aaaa\nbbbb\n")
	f.write("r2.go", "cccc\ndddd\n")
	f.write("r3.go", "e\n")
	got := f.call(`{"action":"read","task":"T-33","items":[{"path":"r1.go","start":1,"end":2},{"path":"r2.go","start":1,"end":2},{"path":"r3.go","start":1,"end":1},{"path":"r3.go","start":5,"end":5}]}`)
	if !strings.HasPrefix(got, "{\"gen\":1}\nitem 1: saved #1") || codeBlock(t, got, "r1.go") != "aaaa\nbbbb\n" {
		t.Fatalf("batch read did not print the first item:\n%s", got)
	}
	// r2's 10 bytes no longer fit: it is saved, not printed. r3's 2 bytes do not fit either.
	r2 := got[strings.Index(got, "=== r2.go lines 1-2 ==="):]
	r2 = r2[:strings.Index(r2, "item 3")]
	if strings.Contains(r2, "--- code ") || !strings.Contains(r2, "(code not printed: this call reached max_output_bytes; get it with ids [2])") {
		t.Fatalf("the item past max_output_bytes was printed or not named:\n%s", got)
	}
	if !strings.Contains(got, "item 4 failed (range_outside_file): r3.go has 1 lines; the range is 5-5\n") {
		t.Fatalf("the failed read item is not reported:\n%s", got)
	}
	if list := f.call(`{"action":"list","task":"T-33"}`); strings.Count(list, "  (no description)\n") != 3 {
		t.Fatalf("the reads were not all saved:\n%s", list)
	}
}

func TestCodeContextItemsShapeAndIDs(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("s.go", numbered("s", 4))
	f.call(`{"action":"read","task":"T-34","items":[
		{"start":1,"end":1,"description":"a","path":"s.go","priority":1},
		{"start":2,"end":2,"description":"b","path":"s.go","priority":1},
		{"start":3,"end":3,"description":"c","path":"s.go","priority":1}]}`)
	for arguments, want := range map[string]string{
		`{"action":"get","task":"T-34","items":[{"path":"s.go"}]}`: "invalid_field",
		`{"action":"read","task":"T-34","items":[]}`:               "validation_failed",
	} {
		if got := f.call(arguments); ccCode(t, got) != want {
			t.Fatalf("%s answered, want %s:\n%s", arguments, want, got)
		}
	}
	// drop and get take items that only name an id as ids.
	if got := f.call(`{"action":"drop","task":"T-34","items":[{"id":1},{"id":3}]}`); got != ccV2(2, "") {
		t.Fatalf("drop with id items answered:\n%s", got)
	}
	if got := f.call(`{"action":"list","task":"T-34"}`); got != ccV2(2, "#2 p1 s.go:2-2  b\n") {
		t.Fatalf("drop with id items did not drop them:\n%s", got)
	}
	if got := f.call(`{"action":"get","task":"T-34","items":[{"id":2}]}`); codeBlock(t, got, "s.go") != "s2\n" {
		t.Fatalf("get with id items did not print that entry:\n%s", got)
	}
}

func TestCodeContextBatchInheritedDescriptionIsNotEchoed(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("b.go", numbered("b", 6))
	got := f.call(`{"action":"read","task":"T-32","items":[
		{"start":1,"end":2,"path":"b.go","description":"shared desc"},
		{"start":3,"end":4,"description":"item desc","path":"b.go"}]}`)
	want := ccV2(1, "saved: #1 #2\n")
	if got != want {
		t.Fatalf("batch read with inherited description answered:\n%s\nwant:\n%s", got, want)
	}
	if list := f.call(`{"action":"list","task":"T-32"}`); list != ccV2(1, "#1 p6 b.go:1-2  shared desc\n#2 p6 b.go:3-4  item desc\n") {
		t.Fatalf("list after batch read:\n%s", list)
	}
}

// A batch that saves answers the word saved once, whatever it mixes with: a read without
// a description still prints its code, and every failed item keeps its own line.
func TestCodeContextBatchMixesSavedPrintedAndFailedItems(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("m.go", numbered("m", 10))
	got := f.call(`{"action":"read","task":"T-38","items":[
		{"start":1,"end":2,"description":"one","path":"m.go"},
		{"start":3,"end":4,"path":"m.go"},
		{"start":30,"end":31,"description":"outside the file","path":"m.go"}]}`)
	want := ccV2(1, "saved: #1 #2 failed\nitem 2: saved #2 (no description)\n=== m.go lines 3-4 ===\n")
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "item 3 failed (range_outside_file): m.go has 10 lines; the range is 30-31\n") || codeBlock(t, got, "m.go") != "m3\nm4\n" {
		t.Fatalf("mixed batch answered:\n%s", got)
	}
	if strings.Count(got, "\nsaved: #1 #2 failed\n") != 1 || strings.Contains(got, "item 1") {
		t.Fatalf("the saved item was listed:\n%s", got)
	}
}

// A batch of saves names the entries it left stale, then says saved, then lists failures.
func TestCodeContextBatchSavedKeepsStaleNoticeAndFailures(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("s.go", numbered("s", 10))
	f.call(`{"action":"read","task":"T-39","items":[
		{"start":1,"end":2,"description":"one","path":"s.go"},
		{"start":3,"end":4,"description":"two","path":"s.go"}]}`)
	f.write("s.go", strings.Replace(numbered("s", 10), "s1\n", "s1 edited\n", 1))
	got := f.call(`{"action":"read","task":"T-39","items":[
		{"start":8,"end":9,"description":"eight","path":"s.go"},
		{"start":20,"end":21,"description":"outside","path":"s.go"}]}`)
	want := ccV2(2, "stale #1\nsaved: #3 failed\nitem 2 failed (range_outside_file): s.go has 10 lines; the range is 20-21\n")
	if got != want {
		t.Fatalf("batch save answered:\n%s\nwant:\n%s", got, want)
	}
}

// A batch names its saved ids in the order of the items: not sorted, not collapsed into
// spans, and a failed item says failed in its place; a batch that only prints says no saved.
func TestCodeContextBatchSavedIDsFollowInputOrder(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("o.go", numbered("o", 10))
	f.call(`{"action":"read","task":"T-49","items":[
		{"start":1,"end":2,"description":"one","path":"o.go"},
		{"start":3,"end":4,"description":"two","path":"o.go"}]}`)
	got := f.call(`{"action":"update","task":"T-49","items":[{"id":2,"description":"two again"},{"id":9},{"id":1,"description":"one again"}]}`)
	if want := ccV2(2, "saved: #2 failed #1\nitem 2 failed (entry_not_found): task T-49 has no entry 9\n"); got != want {
		t.Fatalf("update answered:\n%s\nwant:\n%s", got, want)
	}
	got = f.call(`{"action":"read","task":"T-49","items":[
		{"start":8,"end":9,"description":"new","path":"o.go"},
		{"start":1,"end":2,"description":"one","path":"o.go"},
		{"start":3,"end":4,"description":"two","path":"o.go"}]}`)
	if want := ccV2(3, "saved: #3 #1 #2\n"); got != want {
		t.Fatalf("read answered:\n%s\nwant:\n%s", got, want)
	}
	if got = f.call(`{"action":"read","task":"T-49","items":[
		{"start":1,"end":2,"path":"o.go"},
		{"start":8,"end":9,"path":"o.go"}]}`); strings.Contains(got, "saved:") {
		t.Fatalf("a batch that only prints said saved:\n%s", got)
	}
}

// A failed item says failed in its own place, so the ids after it stay aligned with the
// items: leading, consecutive and trailing failures each take one token.
func TestCodeContextBatchSavedMarksFailedItemsInPlace(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("s.go", numbered("s", 10))
	got := f.call(`{"action":"read","task":"T-51","items":[
		{"start":1,"end":2,"description":"a","path":"s.go"},
		{"start":3,"end":4,"description":"b","path":"s.go"},
		{"start":20,"end":21,"description":"out","path":"s.go"},
		{"start":5,"end":6,"description":"c","path":"s.go"},
		{"start":7,"end":8,"description":"d","path":"s.go"}]}`)
	want := ccV2(1, "saved: #1 #2 failed #3 #4\nitem 3 failed (range_outside_file): s.go has 10 lines; the range is 20-21\n")
	if got != want {
		t.Fatalf("one failure in five answered:\n%s\nwant:\n%s", got, want)
	}
	got = f.call(`{"action":"read","task":"T-51b","items":[
		{"start":1,"end":2,"description":"a","path":"s.go"},
		{"start":20,"end":21,"description":"x","path":"s.go"},
		{"start":30,"end":31,"description":"y","path":"s.go"},
		{"start":3,"end":4,"description":"b","path":"s.go"},
		{"start":40,"end":41,"description":"z","path":"s.go"}]}`)
	if !strings.HasPrefix(got, ccV2(1, "saved: #1 failed failed #2 failed\n")) || strings.Count(got, "failed (range_outside_file)") != 3 {
		t.Fatalf("consecutive and trailing failures answered:\n%s", got)
	}
	// A batch that only prints has no saved line, failures or not.
	got = f.call(`{"action":"read","task":"T-51c","items":[
		{"start":1,"end":2,"path":"s.go"},
		{"start":20,"end":21,"path":"s.go"}]}`)
	if strings.Contains(got, "saved:") || !strings.Contains(got, "item 2 failed (range_outside_file)") {
		t.Fatalf("a printing batch with a failure answered:\n%s", got)
	}
}

// A read that prints and that max_entries keeps out of the task takes its place as
// unsaved, never as #0.
func TestCodeContextBatchSavedMarksUnsavedPrintInPlace(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxEntries = 2 })
	f.write("s.go", numbered("s", 10))
	f.call(`{"action":"read","task":"T-51d","items":[{"path":"s.go","start":1,"end":2,"description":"a"}]}`)
	got := f.call(`{"action":"read","task":"T-51d","items":[
		{"start":3,"end":4,"description":"b","path":"s.go"},
		{"start":5,"end":6,"path":"s.go"},
		{"start":20,"end":21,"description":"out","path":"s.go"}]}`)
	if !strings.HasPrefix(got, ccV2(2, "saved: #2 unsaved failed\nitem 2: not saved: ")) || strings.Contains(got, "#0") ||
		!strings.Contains(got, "item 3 failed (range_outside_file)") || codeBlock(t, got, "s.go") != "s5\ns6\n" {
		t.Fatalf("mixed batch beyond max_entries answered:\n%s", got)
	}
}
