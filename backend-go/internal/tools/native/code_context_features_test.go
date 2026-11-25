package native

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// onlyStale says a get answered with its one entry stale: listed as stale, its code not shown,
// and not taken as moved.
func onlyStale(got string) bool {
	return strings.Contains(got, "=== stale (code not shown) ===\n#1 p1 c.go:2-3 [stale: ") && !strings.Contains(got, "moved") && !strings.Contains(got, "--- code ")
}

func TestCodeContextRelocationNeedsASingleExactCopy(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("c.go", "x1\nx2\nx3\nx4\n")
	f.call(`{"action":"read","task":"T-10","items":[{"path":"c.go","start":2,"end":3,"description":"the pair","priority":1}]}`)

	// The saved bytes now occur twice: the tool cannot tell which is meant.
	f.write("c.go", "top\nnext\nx2\nx3\nmid\nx2\nx3\n")
	if got := f.call(`{"action":"get","task":"T-10"}`); !onlyStale(got) {
		t.Fatalf("two copies were taken as a move:\n%s", got)
	}
	// Same line count and length but other bytes is not the code either.
	f.write("c.go", "a\nb\nx2\nx9\n")
	if got := f.call(`{"action":"get","task":"T-10"}`); !onlyStale(got) {
		t.Fatalf("other bytes of the same length were taken as a move:\n%s", got)
	}
	// One copy, at the end of the file: a move.
	f.write("c.go", "a\nb\nc\nx2\nx3\n")
	if got := f.call(`{"action":"get","task":"T-10"}`); codeBlock(t, got, "c.go") != "x2\nx3\n" || !strings.Contains(got, "lines 4-5") {
		t.Fatalf("a single copy was not relocated:\n%s", got)
	}

	// With relocate off a move is stale.
	off := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.Relocate = false })
	off.write("c.go", "x1\nx2\nx3\n")
	off.call(`{"action":"read","task":"T-10","items":[{"path":"c.go","start":2,"end":3,"description":"the pair","priority":1}]}`)
	off.write("c.go", "new\nx1\nx2\nx3\n")
	if got := off.call(`{"action":"get","task":"T-10"}`); !onlyStale(got) {
		t.Fatalf("relocate false still moved the entry:\n%s", got)
	}
}

func TestCodeContextRelocationOntoAnotherEntryIsStale(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("d.go", "k1\nk2\nk3\n")
	f.call(`{"action":"read","task":"T-11","items":[{"path":"d.go","start":2,"end":3,"description":"old","priority":1}]}`)
	f.write("d.go", "new\nk1\nk2\nk3\n")
	// Before any check, a second entry is saved where the code now is.
	f.call(`{"action":"read","task":"T-11","items":[{"path":"d.go","start":3,"end":4,"description":"new","priority":1}]}`)
	got := f.call(`{"action":"get","task":"T-11"}`)
	if !strings.Contains(got, "#1 p1 d.go:2-3 [stale: the code moved to lines 3-4, which entry #2 reads; drop this entry]  old\n") || strings.Count(got, "--- code ") != 1 {
		t.Fatalf("a relocation onto entry #2 was not refused:\n%s", got)
	}
}

func TestRelocateCodeContextLineOffsets(t *testing.T) {
	for _, tc := range []struct {
		data string
		want []int
	}{
		{"", []int{0}},
		{"a", []int{0, 1}},
		{"a\n", []int{0, 2}},
		{"a\nb", []int{0, 2, 3}},
		{"a\n\nb\n", []int{0, 2, 3, 5}},
	} {
		file := &codeContextFile{data: []byte(tc.data)}
		got := file.lineOffsets()
		if len(got) != len(tc.want) {
			t.Errorf("lineOffsets(%q) = %v, want %v", tc.data, got, tc.want)
			continue
		}
		for index := range got {
			if got[index] != tc.want[index] {
				t.Errorf("lineOffsets(%q) = %v, want %v", tc.data, got, tc.want)
				break
			}
		}
	}
	content := []byte("x2\nx3")
	entry := codeContextEntry{Start: 1, End: 2, ContentSHA256: codeContextSHA256(content), ContentBytes: int64(len(content)), HeadSHA256: codeContextSHA256([]byte("x2\n"))}
	start, moved, found := relocateCodeContext(&codeContextFile{data: []byte("a\nx2\nx3")}, entry)
	if !found || start != 2 || string(moved) != "x2\nx3" {
		t.Fatalf("relocate to the last line without a newline = %d %q %v", start, moved, found)
	}
	// An entry written before content_bytes was kept is never relocated.
	entry.ContentBytes = 0
	if _, _, found := relocateCodeContext(&codeContextFile{data: []byte("a\nx2\nx3")}, entry); found {
		t.Fatal("an entry without content_bytes was relocated")
	}
}

func TestCodeContextReadPrintsAndSaves(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxEntries = 2 })
	f.write("r.go", numbered("r", 20))

	read := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":3,"end":6}]}`)
	if code := codeBlock(t, read, "r.go"); code != "r3\nr4\nr5\nr6\n" ||
		!strings.HasPrefix(read, "{\"gen\":1}\nsaved #1 (no description)\n=== r.go lines 3-6 ===\n#1 p6 lines 3-6  (no description)\n--- code ") {
		t.Fatalf("read:\n%s", read)
	}
	if listed := f.call(`{"action":"list","task":"T-15"}`); !strings.Contains(listed, "\n#1 p6 r.go:3-6  (no description)\n") {
		t.Fatalf("list of an undescribed entry:\n%s", listed)
	}

	// The same range again, and lines inside it: printed, not saved again.
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":3,"end":6}]}`); !strings.HasPrefix(got, "{\"gen\":1}\nalready #1\n") || codeBlock(t, got, "r.go") != "r3\nr4\nr5\nr6\n" {
		t.Fatalf("read of a saved range:\n%s", got)
	}
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":4,"end":5}]}`); !strings.HasPrefix(got, "{\"gen\":1}\ninside #1 (3-6)\n") || codeBlock(t, got, "r.go") != "r4\nr5\n" {
		t.Fatalf("read inside a saved range:\n%s", got)
	}
	// A description on the same range describes the entry, and the code is not printed:
	// the caller has seen it.
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":3,"end":6,"description":"the loop\nand its exit","priority":2}]}`); got != ccV2(2, "saved: #1\n") {
		t.Fatalf("read with a description:\n%s", got)
	}

	// Reading the exact range of a stale entry refreshes it.
	f.write("r.go", strings.Replace(numbered("r", 20), "r4\n", "r4 edited\n", 1))
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":3,"end":6}]}`); !strings.HasPrefix(got, "{\"gen\":3}\nupdated #1 (code changed; check description)\n") || codeBlock(t, got, "r.go") != "r3\nr4 edited\nr5\nr6\n" {
		t.Fatalf("read of a stale entry's range:\n%s", got)
	}
	if got := f.call(`{"action":"get","task":"T-15"}`); strings.Contains(got, "stale") {
		t.Fatalf("the refreshed entry is still stale:\n%s", got)
	}

	// Beyond max_entries the code is still printed; with a description nothing is
	// printed, so not saving it is an error.
	f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":10,"end":11}]}`)
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":15,"end":16}]}`); !strings.Contains(got, "not saved: the task already has 2 entries; max_entries is 2") || codeBlock(t, got, "r.go") != "r15\nr16\n" || strings.Contains(got, "#3") {
		t.Fatalf("read beyond max_entries:\n%s", got)
	}
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":15,"end":16,"description":"d"}]}`); ccCode(t, got) != "too_many_entries" {
		t.Fatalf("a described read beyond max_entries: %s", got)
	}
	if got := f.call(`{"action":"read","task":"T-15","items":[{"path":"r.go","start":30,"end":31}]}`); ccCode(t, got) != "range_outside_file" {
		t.Fatalf("read outside the file: %s", got)
	}
}

// list takes ids, as get does, and filters: the entries whose path or description holds every
// filter, each filter a substring or a wildcard, in any case.
func TestCodeContextListTakesIDsAndFilters(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("glob_match.go", numbered("g", 10))
	f.write("other.go", numbered("o", 10))
	f.call(`{"action":"read","task":"T-20","items":[
		{"path":"glob_match.go","start":2,"end":4,"priority":1,"description":"expandGlobBraces caps the brace expansion at 64 patterns."},
		{"path":"other.go","start":1,"end":2,"description":"Glob options reach the walker here."},
		{"path":"other.go","start":5,"end":6,"priority":2,"description":"Glob walker, soon edited."}]}`)
	const first = "#1 p1 glob_match.go:2-4  expandGlobBraces caps the brace expansion at 64 patterns.\n"
	const second = "#2 p6 other.go:1-2  Glob options reach the walker here.\n"
	const third = "#3 p2 other.go:5-6  Glob walker, soon edited.\n"

	for arguments, want := range map[string]string{
		// Every filter must hold, each on the path or the description.
		`{"action":"list","task":"T-20","filters":["glob&cap"]}`: first,
		// A single filter may be a string, in any case; entries stay in priority order.
		`{"action":"list","task":"T-20","filters":" WALKER "}`: third + second,
		// A wildcard must match the whole path or the whole description.
		`{"action":"list","task":"T-20","filters":["glob_*.go"]}`:       first,
		`{"action":"list","task":"T-20","filters":["other.go&?lob"]}`:   "",
		`{"action":"list","task":"T-20","filters":["other.go&glob *"]}`: third + second,
		`{"action":"list","task":"T-20","filters":["nothing"]}`:         "",
		// Empty filters are no filters.
		`{"action":"list","task":"T-20","filters":["  ",""]}`: first + third + second,
		// ids select entries and ranges, as get does; ids naming no entry are reported.
		`{"action":"list","task":"T-20","ids":[2,3]}`:                 third + second,
		`{"action":"list","task":"T-20","ids":"2-3"}`:                 third + second,
		`{"action":"list","task":"T-20","id":1}`:                      first,
		`{"action":"list","task":"T-20","items":[{"id":3},{"id":1}]}`: first + third,
		`{"action":"list","task":"T-20","ids":[2,9,"10-20"]}`:         "no entry 9, 10-20\n" + second,
		// ids and filters together: an entry the filters leave out is not a missing id.
		`{"action":"list","task":"T-20","ids":[1,2,3],"filters":["walker"]}`: third + second,
		`{"action":"list","task":"T-20","ids":[1,9],"filters":["walker"]}`:   "no entry 9\n",
	} {
		if got := f.call(arguments); got != ccV2(1, want) {
			t.Errorf("%s answered:\n%s\nwant body:\n%s", arguments, got, want)
		}
	}
	// A filter that is not a string is refused by the schema.
	if got := f.call(`{"action":"list","task":"T-20","filters":[1]}`); ccCode(t, got) != "validation_failed" {
		t.Errorf("a numeric filter answered %s", got)
	}

	// A listed entry is checked against its file, so a stale one is marked; one the filters
	// left out is not checked at all.
	f.write("other.go", strings.Replace(numbered("o", 10), "o5\n", "o5 edited\n", 1))
	if got := f.call(`{"action":"list","task":"T-20","filters":["soon"]}`); got != ccV2(1, "#3 p2 other.go:5-6 [stale: the file changed and these lines differ from what was saved]  Glob walker, soon edited.\n") {
		t.Errorf("filtered list of a stale entry:\n%s", got)
	}
	if got := f.call(`{"action":"list","task":"T-20","filters":["caps"]}`); got != ccV2(1, first) {
		t.Errorf("an entry of an unchanged file was not listed plain:\n%s", got)
	}
}

// The fields the tool dropped are ignored, so a stale caller still gets its answer; an action the
// tool dropped is refused, as it names what to do.
func TestCodeContextRemovedFieldsAreIgnored(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("a.go", numbered("a", 3))
	f.call(`{"action":"read","task":"T-40","items":[{"path":"a.go","start":1,"end":2,"description":"d"}]}`)
	if got := f.call(`{"action":"add","task":"T-40","path":"a.go","start":1,"end":2,"priority":1,"description":"d"}`); !strings.Contains(got, "validation_failed") {
		t.Fatalf("the dropped add action was not refused:\n%s", got)
	}
	for arguments, key := range map[string]string{
		`{"action":"get","task":"T-40","since":"000000000000"}`:        "since",
		`{"action":"get","task":"T-40","mode":"outline"}`:              "mode",
		`{"action":"get","task":"T-40","max_priority":2}`:              "max_priority",
		`{"action":"list","task":"T-40","query":"d","all_tasks":true}`: "all_tasks",
		`{"action":"get","task":"T-41","from_task":"T-40","ids":[1]}`:  "from_task",
	} {
		if got := f.call(arguments); strings.Contains(got, "validation_failed") || !strings.Contains(got, `"`+key+`"`) {
			t.Fatalf("%s was not ignored:\n%s", arguments, got)
		}
	}
}

func TestCodeContextPriorityBoundsAndOrdering(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxOutputBytes = 300 })
	f.write("a.go", numbered("a", 3))
	f.write("b.go", numbered("long line b ", 40))
	f.write("c.go", numbered("c", 3))
	for _, item := range []string{
		`{"path":"c.go","start":1,"end":3,"description":"deep","priority":1000}`,
		`{"path":"b.go","start":1,"end":40,"description":"mid","priority":500}`,
		`{"path":"a.go","start":1,"end":3,"description":"near","priority":1}`,
	} {
		f.call(`{"action":"read","task":"T-P","items":[` + item + `]}`)
	}
	// A read without priority keeps the default of 6; 1001 and 0 are refused.
	f.call(`{"action":"read","task":"T-P","items":[{"path":"a.go","start":2,"end":3,"description":"dflt"}]}`)
	got := f.call(`{"action":"list","task":"T-P"}`)
	for _, want := range []string{"#3 p1 a.go:1-3", "#4 p6 a.go:2-3", "#2 p500 b.go:1-40", "#1 p1000 c.go:1-3"} {
		if !strings.Contains(got, want) {
			t.Errorf("list lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"0", "1001"} {
		if code := ccCode(t, f.call(`{"action":"read","task":"T-P","items":[{"path":"a.go","start":1,"end":1,"description":"x","priority":`+bad+`}]}`)); code != "invalid_priority" {
			t.Errorf("priority %s code = %s", bad, code)
		}
	}
	got = f.call(`{"action":"get","task":"T-P"}`)
	if !strings.Contains(got, "=== a.go lines 1-3 ===") || !strings.Contains(got, "=== left out (max_output_bytes) ===\n#2 p500 b.go:1-40\n#1 p1000 c.go:1-3\n") {
		t.Errorf("get with high priorities:\n%s", got)
	}
}

func TestCodeContextListFiltersByPriority(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("http1.go", numbered("h", 10))
	f.write("glob.go", numbered("g", 10))
	f.call(`{"action":"read","task":"T-PF","items":[
		{"path":"glob.go","start":1,"end":2,"priority":1,"description":"one"},
		{"path":"glob.go","start":3,"end":4,"priority":2,"description":"two"},
		{"path":"glob.go","start":5,"end":6,"priority":10,"description":"ten"},
		{"path":"glob.go","start":7,"end":8,"priority":1000,"description":"thousand"},
		{"path":"http1.go","start":1,"end":2,"description":"step1 default"}]}`)
	const (
		p1    = "#1 p1 glob.go:1-2  one\n"
		p2    = "#2 p2 glob.go:3-4  two\n"
		p10   = "#3 p10 glob.go:5-6  ten\n"
		p1000 = "#4 p1000 glob.go:7-8  thousand\n"
		p6    = "#5 p6 http1.go:1-2  step1 default\n"
	)
	for arguments, want := range map[string]string{
		`{"action":"list","task":"T-PF","filters":["p1"]}`:             p1,
		`{"action":"list","task":"T-PF","filters":[" P2 "]}`:           p2,
		`{"action":"list","task":"T-PF","filters":["p1000"]}`:          p1000,
		`{"action":"list","task":"T-PF","filters":["p6"]}`:             p6,
		`{"action":"list","task":"T-PF","filters":["p1&glob"]}`:        p1,
		`{"action":"list","task":"T-PF","filters":["p1&http1"]}`:       "",
		`{"action":"list","task":"T-PF","filters":["p1&p2"]}`:          "",
		`{"action":"list","task":"T-PF","filters":["p01"]}`:            "",
		`{"action":"list","task":"T-PF","filters":["p?"]}`:             p1 + p2 + p6,
		`{"action":"list","task":"T-PF","filters":["p1*"]}`:            p1 + p10 + p1000,
		`{"action":"list","task":"T-PF","filters":["p*"]}`:             p1 + p2 + p6 + p10 + p1000,
		`{"action":"list","task":"T-PF","filters":["1"]}`:              p6,
		`{"action":"list","task":"T-PF","filters":["http1"]}`:          p6,
		`{"action":"list","task":"T-PF","ids":[1,3],"filters":["p1"]}`: p1,
		`{"action":"list","task":"T-PF","ids":[2,9],"filters":["p1"]}`: "no entry 9\n",
	} {
		got := f.call(arguments)
		if got != ccV2(1, want) {
			t.Errorf("%s answered:\n%s\nwant body:\n%s", arguments, got, want)
		}
	}
}

func TestCodeContextListFilterOperators(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("http1.go", numbered("h", 10))
	f.write("glob.go", numbered("g", 10))
	f.call(`{"action":"read","task":"T-PF","items":[
		{"path":"glob.go","start":1,"end":2,"priority":1,"description":"one"},
		{"path":"glob.go","start":3,"end":4,"priority":2,"description":"two"},
		{"path":"glob.go","start":5,"end":6,"priority":10,"description":"ten"},
		{"path":"glob.go","start":7,"end":8,"priority":1000,"description":"thousand"},
		{"path":"http1.go","start":1,"end":2,"description":"step1 default"}]}`)
	const (
		p1    = "#1 p1 glob.go:1-2  one\n"
		p2    = "#2 p2 glob.go:3-4  two\n"
		p10   = "#3 p10 glob.go:5-6  ten\n"
		p1000 = "#4 p1000 glob.go:7-8  thousand\n"
		p6    = "#5 p6 http1.go:1-2  step1 default\n"
	)
	for arguments, want := range map[string]string{
		// Elements are OR.
		`{"action":"list","task":"T-PF","filters":["p1","p2"]}`:     p1 + p2,
		`{"action":"list","task":"T-PF","filters":["one","step1"]}`: p1 + p6,
		`{"action":"list","task":"T-PF","filters":["p1","!p1"]}`:    p1 + p2 + p6 + p10 + p1000,
		// NOT on a priority token is exact; on other patterns it looks at path and description.
		`{"action":"list","task":"T-PF","filters":["!p1"]}`:    p2 + p6 + p10 + p1000,
		`{"action":"list","task":"T-PF","filters":["!http1"]}`: p1 + p2 + p10 + p1000,
		`{"action":"list","task":"T-PF","filters":["!one"]}`:   p2 + p6 + p10 + p1000,
		// AND with a priority token, a wildcard tag and NOT.
		`{"action":"list","task":"T-PF","filters":["p1&*glob*"]}`:    p1,
		`{"action":"list","task":"T-PF","filters":["p1*&!p10"]}`:     p1 + p1000,
		`{"action":"list","task":"T-PF","filters":["glob&!p1&!p2"]}`: p10 + p1000,
		`{"action":"list","task":"T-PF","filters":["p1&p2"]}`:        "",
		// AND binds tighter than OR.
		`{"action":"list","task":"T-PF","filters":["p1*&!p1","p6"]}`: p6 + p10 + p1000,
		// An escaped operator is literal text.
		`{"action":"list","task":"T-PF","filters":["step1\\&x"]}`:       "",
		`{"action":"list","task":"T-PF","ids":[1,2],"filters":["!p1"]}`: p2,
	} {
		if got := f.call(arguments); got != ccV2(1, want) {
			t.Errorf("%s answered:\n%s\nwant body:\n%s", arguments, got, want)
		}
	}
}

func TestCodeContextBadFilterRefusesListOnly(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("a.go", numbered("a", 6))
	f.call(`{"action":"read","task":"T-BF","items":[{"path":"a.go","start":1,"end":2,"description":"one"}]}`)
	for _, filters := range []string{`["&"]`, `["a&"]`, `["a&&b"]`, `["!"]`, `["ok","x&!"]`} {
		for _, arguments := range []string{
			`{"action":"list","task":"T-BF","filters":` + filters + `}`,
			`{"filters":` + filters + `}`,
		} {
			if got := f.call(arguments); ccCode(t, got) != "invalid_filter" {
				t.Errorf("%s answered %s, want invalid_filter", arguments, got)
			}
		}
	}
	// Where filters are ignored a bad one changes nothing.
	for _, arguments := range []string{
		`{"action":"get","task":"T-BF","ids":[1],"filters":["&"]}`,
		`{"action":"read","task":"T-BF","items":[{"path":"a.go","start":3,"end":4}],"filters":["a&"]}`,
		`{"action":"update","task":"T-BF","id":1,"items":[{"description":"uno"}],"filters":["!"]}`,
		`{"action":"drop","task":"T-BF","ids":[2],"filters":["&"]}`,
	} {
		if got := f.call(arguments); ccCode(t, got) != "" {
			t.Errorf("%s answered %s, want success", arguments, got)
		}
	}
	// Blank elements are still dropped, not an error.
	if got := f.call(`{"action":"list","task":"T-BF","filters":["  ",""]}`); ccCode(t, got) != "" {
		t.Errorf("blank filters answered %s", got)
	}
}
