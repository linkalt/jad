package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

// overviewClock makes every store.now call one second later than the last, so creates and
// updates have distinct stamps; frozen keeps the clock still.
type overviewClock struct {
	at     time.Time
	frozen bool
}

func newOverviewStore(t *testing.T, frozen bool) (*RecordsStore, string, *overviewClock) {
	t.Helper()
	store, root := newSearchTestStore(t)
	clock := &overviewClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), frozen: frozen}
	store.now = func() time.Time {
		if !clock.frozen {
			clock.at = clock.at.Add(time.Second)
		}
		return clock.at
	}
	return store, root, clock
}

func overviewSettings(root string, perType, limit int64) sessionfs.NativeRecordsSettings {
	settings := toolListSettings(root)
	settings.DefaultListPerType = perType
	settings.ListLimit = limit
	settings.MaxListLimit = 50
	settings.MaxTypes = 8
	return settings
}

func overviewCreate(t *testing.T, store *RecordsStore, settings sessionfs.NativeRecordsSettings, recordType string, count int) []string {
	t.Helper()
	refs := make([]string, 0, count)
	for index := range count {
		item, err := store.Create(recordType, map[string]any{"n": index, "t": recordType}, settings)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, item.Ref)
	}
	return refs
}

func overviewUpdate(t *testing.T, store *RecordsStore, settings sessionfs.NativeRecordsSettings, ref string) {
	t.Helper()
	recordType := strings.SplitN(ref, "/", 2)[0]
	if _, err := store.Update(recordType, ref, "", map[string]any{"updated": true}, settings); err != nil {
		t.Fatal(err)
	}
}

func overviewPages(t *testing.T, store *RecordsStore, settings sessionfs.NativeRecordsSettings) [][]string {
	t.Helper()
	var pages [][]string
	var token any
	for range 64 {
		page, err := store.ListDefault(token, settings)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, itemRefs(page))
		if page.NextCursor == "" {
			if page.HasMore {
				t.Fatalf("a page has more but no cursor: %+v", page)
			}
			return pages
		}
		token = page.NextCursor
	}
	t.Fatal("paging did not end")
	return nil
}

func overviewRefs(t *testing.T, store *RecordsStore, settings sessionfs.NativeRecordsSettings) []string {
	t.Helper()
	page, err := store.ListDefault(nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" {
		t.Fatalf("overview did not fit one page: %+v", page)
	}
	return itemRefs(page)
}

func TestListDefaultCapsEachTypeIndependentlyNewestUpdatedFirst(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 50)
	// Interleaved creation, so types do not form runs in the global order.
	var bug, note, task []string
	for round := range 5 {
		for _, recordType := range []string{"task", "bug", "note"} {
			if recordType == "note" && round >= 2 {
				continue
			}
			item, err := store.Create(recordType, map[string]any{"round": round}, settings)
			if err != nil {
				t.Fatal(err)
			}
			switch recordType {
			case "bug":
				bug = append(bug, item.Ref)
			case "note":
				note = append(note, item.Ref)
			default:
				task = append(task, item.Ref)
			}
		}
	}
	newest := func(refs []string, count int) []string {
		return reversedStrings(refs)[:min(count, len(refs))]
	}
	for _, tc := range []struct {
		name string
		cap  int64
		want int
	}{{"default three", 3, 3}, {"one", 1, 1}, {"two", 2, 2}, {"beyond every type", 9, 5}, {"zero falls back to three", 0, 3}} {
		settings.DefaultListPerType = tc.cap
		want := append(append(newest(bug, tc.want), newest(note, tc.want)...), newest(task, tc.want)...)
		if got := overviewRefs(t, store, settings); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: overview = %v, want %v", tc.name, got, want)
		}
	}
}

func TestListDefaultUpdatePromotesAnOlderRecord(t *testing.T) {
	for _, frozen := range []bool{false, true} {
		store, root, _ := newOverviewStore(t, frozen)
		settings := overviewSettings(root, 3, 50)
		notes := overviewCreate(t, store, settings, "note", 4)
		bugs := overviewCreate(t, store, settings, "bug", 2)
		if got, want := overviewRefs(t, store, settings), []string{bugs[1], bugs[0], notes[3], notes[2], notes[1]}; !reflect.DeepEqual(got, want) {
			t.Fatalf("frozen=%v before update = %v, want %v", frozen, got, want)
		}
		// The oldest record, outside the cap, comes to the front; records created later stay behind it.
		overviewUpdate(t, store, settings, notes[0])
		want := []string{bugs[1], bugs[0], notes[0], notes[3], notes[2]}
		if got := overviewRefs(t, store, settings); !reflect.DeepEqual(got, want) {
			t.Fatalf("frozen=%v after update = %v, want %v", frozen, got, want)
		}
		// A record created after the update is newer than it.
		later := overviewCreate(t, store, settings, "note", 1)
		want = []string{bugs[1], bugs[0], later[0], notes[0], notes[3]}
		if got := overviewRefs(t, store, settings); !reflect.DeepEqual(got, want) {
			t.Fatalf("frozen=%v after a later create = %v, want %v", frozen, got, want)
		}
		// A second update of another record goes first again.
		overviewUpdate(t, store, settings, notes[3])
		settings.DefaultListPerType = 1
		if got, want := overviewRefs(t, store, settings), []string{bugs[1], notes[3]}; !reflect.DeepEqual(got, want) {
			t.Fatalf("frozen=%v cap one = %v, want %v", frozen, got, want)
		}
	}
}

func TestListDefaultUpdateIndexRecordsStampAndSequence(t *testing.T) {
	store, root, clock := newOverviewStore(t, true)
	settings := overviewSettings(root, 3, 50)
	refs := overviewCreate(t, store, settings, "note", 2)
	if _, err := os.Stat(filepath.Join(root, ".memory-updates.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("creating wrote an update index: %v", err)
	}
	clock.at = time.Date(2026, 3, 4, 5, 6, 7, 890_000_000, time.UTC)
	overviewUpdate(t, store, settings, refs[0])
	data, err := os.ReadFile(filepath.Join(root, ".memory-updates.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index recordsUpdateIndex
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	// Two creates took sequences 1 and 2; the update took 3.
	if want := (map[string]recordsUpdateEntry{refs[0]: {Stamp: "20260304T050607.890Z", Seq: 3}}); index.V != 1 || !reflect.DeepEqual(index.Updates, want) {
		t.Fatalf("update index = %+v, want %+v", index, want)
	}
	// The record file is still the only place of the record; the index never holds data.
	if strings.Contains(string(data), "updated") {
		t.Fatalf("update index holds record data: %s", data)
	}
	// The type listing and the quota scan ignore the index file.
	if got, err := store.ListPatterns("", nil, 10, "oldest", nil, settings); err != nil || len(got.Items) != 2 {
		t.Fatalf("all-types list with an update index = %v, %v", itemRefs(got), err)
	}
}

func TestListDefaultLegacyNamesAndDeterministicTies(t *testing.T) {
	store, root, _ := newOverviewStore(t, true)
	settings := overviewSettings(root, 10, 50)
	write := func(name string) string {
		t.Helper()
		directory := filepath.Join(root, "note")
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return "note/" + name
	}
	const (
		uuidLow  = "00000000-0000-4000-8000-000000000001"
		uuidHigh = "00000000-0000-4000-8000-0000000000ff"
	)
	newer := write("note-20260102T000000.000Z-" + uuidLow + ".json")                          // legacy, later stamp
	sequencedHigh := write("note-20260101T000000.000Z-0000000000000009-" + uuidLow + ".json") // same stamp, higher sequence
	sequencedLow := write("note-20260101T000000.000Z-0000000000000002-" + uuidHigh + ".json")
	legacyHigh := write("note-20260101T000000.000Z-" + uuidHigh + ".json") // legacy: no sequence, behind sequenced
	legacyLow := write("note-20260101T000000.000Z-" + uuidLow + ".json")   // tie with legacyHigh: larger name first
	want := []string{newer, sequencedHigh, sequencedLow, legacyHigh, legacyLow}
	for range 3 {
		if got := overviewRefs(t, store, settings); !reflect.DeepEqual(got, want) {
			t.Fatalf("legacy order = %v, want %v", got, want)
		}
	}
	settings.DefaultListPerType = 2
	if got := overviewRefs(t, store, settings); !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("capped legacy order = %v, want %v", got, want[:2])
	}
}

func TestRecordsNameStampAndSequenceParsing(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name, recordType string
		stamp            string
		hasStamp, hasSeq bool
		seq              uint64
	}{
		{"note-20260101T000000.000Z-0000000000000007-" + id + ".json", "note", "20260101T000000.000Z", true, true, 7},
		{"note-20260101T000000.000Z-" + id + ".json", "note", "20260101T000000.000Z", true, false, 0},
		{"a-b-20260101T000000.000Z-" + id + ".json", "a", "", false, false, 0},
		{"a-b-20260101T000000.000Z-" + id + ".json", "a-b", "20260101T000000.000Z", true, false, 0},
		{"whatever.json", "note", "", false, false, 0},
	} {
		stamp, hasStamp, seq, hasSeq := recordsNameStampAndSequence(recordsCandidate{Type: tc.recordType, Name: tc.name})
		if stamp != tc.stamp || hasStamp != tc.hasStamp || seq != tc.seq || hasSeq != tc.hasSeq {
			t.Fatalf("%s as %s = %q %v %d %v", tc.name, tc.recordType, stamp, hasStamp, seq, hasSeq)
		}
	}
	// Without any stamp a candidate sorts behind every stamped one and ties break by name.
	stamped := recordsOverviewCandidate{recordsCandidate: recordsCandidate{Type: "a", Name: "a-x"}, HasStamp: true, Stamp: "20260101T000000.000Z"}
	bare := recordsOverviewCandidate{recordsCandidate: recordsCandidate{Type: "a", Name: "a-y"}}
	if compareRecordsByUpdatedDesc(stamped, bare) >= 0 || compareRecordsByUpdatedDesc(bare, stamped) <= 0 || compareRecordsByUpdatedDesc(bare, bare) != 0 {
		t.Fatal("a candidate without a stamp must sort behind a stamped one")
	}
}

func TestRecordsDeletePrunesUpdateIndex(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 50)
	refs := overviewCreate(t, store, settings, "note", 3)
	indexPath := filepath.Join(root, ".memory-updates.json")
	readRefs := func() []string {
		t.Helper()
		data, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		var index recordsUpdateIndex
		if err := json.Unmarshal(data, &index); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(index.Updates))
		for ref := range index.Updates {
			out = append(out, ref)
		}
		if len(out) == 2 && out[0] > out[1] {
			out[0], out[1] = out[1], out[0]
		}
		return out
	}
	overviewUpdate(t, store, settings, refs[0])
	overviewUpdate(t, store, settings, refs[1])
	// Deleting a record that was never updated leaves the index alone.
	if _, err := store.Delete("note", refs[2], "", settings); err != nil {
		t.Fatal(err)
	}
	if got := readRefs(); !reflect.DeepEqual(got, []string{refs[0], refs[1]}) {
		t.Fatalf("index after deleting a plain record = %v", got)
	}
	if _, err := store.Delete("note", refs[0], "", settings); err != nil {
		t.Fatal(err)
	}
	if got := readRefs(); !reflect.DeepEqual(got, []string{refs[1]}) {
		t.Fatalf("index after deleting an updated record = %v", got)
	}
	if _, err := store.Delete("note", refs[1], "", settings); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(indexPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an empty update index was kept: %v", err)
	}
	// A conflicting delete changes nothing.
	more := overviewCreate(t, store, settings, "note", 1)
	overviewUpdate(t, store, settings, more[0])
	var conflict *RecordsConflictError
	if _, err := store.Delete("note", more[0], "sha256:"+strings.Repeat("0", 64), settings); !errors.As(err, &conflict) {
		t.Fatalf("delete with a wrong etag = %v", err)
	}
	if got := readRefs(); !reflect.DeepEqual(got, []string{more[0]}) {
		t.Fatalf("index after a refused delete = %v", got)
	}
}

func TestListDefaultPagesAndResumesAfterAChangedBoundary(t *testing.T) {
	setup := func() (*RecordsStore, sessionfs.NativeRecordsSettings, []string, []string) {
		store, root, _ := newOverviewStore(t, false)
		settings := overviewSettings(root, 3, 2)
		a := overviewCreate(t, store, settings, "alpha", 4)
		b := overviewCreate(t, store, settings, "beta", 3)
		overviewCreate(t, store, settings, "gamma", 1)
		return store, settings, a, b
	}

	store, settings, a, b := setup()
	pages := overviewPages(t, store, settings)
	gamma := pages[len(pages)-1]
	want := []string{a[3], a[2], a[1], b[2], b[1], b[0], gamma[len(gamma)-1]}
	if len(pages) != 4 || !reflect.DeepEqual(flatten(pages), want) || len(pages[0]) != 2 || len(gamma) != 1 {
		t.Fatalf("pages = %v, want %v in pages of two", pages, want)
	}
	// The cursor names the overview scope and carries the update moment of its last record.
	first, err := store.ListDefault(nil, settings)
	if err != nil || first.NextCursor == "" || !first.HasMore {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	cursor := readPatternCursorFile(t, store.root, first.NextCursor)
	if cursor.V != 2 || cursor.Scope != "overview" || cursor.Type != "" || cursor.Order != "newest" || cursor.Patterns == nil || len(cursor.Patterns) != 0 || cursor.Last != a[2] || !cursor.LastHasStamp || cursor.LastStamp == "" || !cursor.LastHasSeq || cursor.LastSeq == 0 {
		t.Fatalf("overview cursor = %+v", cursor)
	}

	// The boundary record is deleted between pages.
	store, settings, a, b = setup()
	first, err = store.ListDefault(nil, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(first), []string{a[3], a[2]}) {
		t.Fatalf("first page = %v, %v", itemRefs(first), err)
	}
	if _, err := store.Delete("alpha", a[2], "", settings); err != nil {
		t.Fatal(err)
	}
	second, err := store.ListDefault(first.NextCursor, settings)
	// alpha now holds a3, a1, a0 under the cap; a3 was seen, so a1 and a0 come next.
	if err != nil || !reflect.DeepEqual(itemRefs(second), []string{a[1], a[0]}) {
		t.Fatalf("page after the boundary was deleted = %v, %v", itemRefs(second), err)
	}
	third, err := store.ListDefault(second.NextCursor, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(third), []string{b[2], b[1]}) {
		t.Fatalf("next page = %v, %v", itemRefs(third), err)
	}

	// The boundary record is updated between pages: it moves in front of its type but is
	// not listed twice, and no record behind its old place is skipped.
	store, settings, a, b = setup()
	first, err = store.ListDefault(nil, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(first), []string{a[3], a[2]}) {
		t.Fatalf("first page = %v, %v", itemRefs(first), err)
	}
	overviewUpdate(t, store, settings, a[2])
	second, err = store.ListDefault(first.NextCursor, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(second), []string{a[1], b[2]}) {
		t.Fatalf("page after the boundary was updated = %v, %v", itemRefs(second), err)
	}
	// A record created in the meantime in a later type is reached by the same cursor.
	late, err := store.Create("zeta", map[string]any{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if got := flatten(func() [][]string {
		var rest [][]string
		token := any(second.NextCursor)
		for range 8 {
			page, err := store.ListDefault(token, settings)
			if err != nil {
				t.Fatal(err)
			}
			rest = append(rest, itemRefs(page))
			if page.NextCursor == "" {
				break
			}
			token = page.NextCursor
		}
		return rest
	}()); len(got) != 4 || got[len(got)-1] != late.Ref || !reflect.DeepEqual(got[:2], []string{b[1], b[0]}) {
		t.Fatalf("rest of the overview = %v", got)
	}
}

func TestListDefaultBoundsThePageByPolicy(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 5, 3)
	overviewCreate(t, store, settings, "alpha", 3)
	overviewCreate(t, store, settings, "beta", 3)

	settings.ListLimit = 0
	if page, err := store.ListDefault(nil, settings); err != nil || len(page.Items) != 6 || page.NextCursor != "" {
		t.Fatalf("zero list limit falls back to the default limit: %+v, %v", page, err)
	}
	settings.ListLimit = 5
	settings.MaxListLimit = 2
	if page, err := store.ListDefault(nil, settings); err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("list limit above the maximum: %+v, %v", page, err)
	}
	settings.ListLimit, settings.MaxListLimit = 50, 50
	// Scanned records end a page with a cursor that still progresses.
	settings.MaxScanRecords = 4
	pages := overviewPages(t, store, settings)
	if len(pages) != 2 || len(pages[0]) != 4 || len(pages[1]) != 2 {
		t.Fatalf("scan-limited pages = %v", pages)
	}
	settings.MaxScanRecords = 20
	// A complete page writes no cursor file.
	if entries, err := os.ReadDir(filepath.Join(root, ".memory-cursors")); err == nil {
		before := len(entries)
		if page, err := store.ListDefault(nil, settings); err != nil || page.NextCursor != "" || page.HasMore {
			t.Fatalf("complete page = %+v, %v", page, err)
		}
		if entries, _ := os.ReadDir(filepath.Join(root, ".memory-cursors")); len(entries) != before {
			t.Fatalf("a complete page wrote a cursor file")
		}
	}
	// A broken record warns, counts and is skipped over.
	items := overviewRefs(t, store, settings)
	if err := os.WriteFile(filepath.Join(root, items[0]), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListDefault(nil, settings)
	if err != nil || len(page.Warnings) != 1 || page.Warnings[0] != "unreadable record: "+items[0] || len(page.Items) != 5 {
		t.Fatalf("page with a broken record = %v, %v, %v", itemRefs(page), page.Warnings, err)
	}
}

func TestListDefaultEmptyStoreAndAllowedTypes(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 2, 50)
	if page, err := store.ListDefault(nil, settings); err != nil || len(page.Items) != 0 || page.NextCursor != "" || page.HasMore {
		t.Fatalf("empty store = %+v, %v", page, err)
	}
	bug := overviewCreate(t, store, settings, "bug", 3)
	note := overviewCreate(t, store, settings, "note", 3)
	task := overviewCreate(t, store, settings, "task", 3)
	if got, want := overviewRefs(t, store, settings), []string{bug[2], bug[1], note[2], note[1], task[2], task[1]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("all types = %v, want %v", got, want)
	}
	restricted := settings
	restricted.AllowedTypes = []string{"task", "bug"}
	if got, want := overviewRefs(t, store, restricted), []string{bug[2], bug[1], task[2], task[1]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("allowed types = %v, want %v", got, want)
	}
	restricted.AllowedTypes = []string{}
	if page, err := store.ListDefault(nil, restricted); err != nil || len(page.Items) != 0 {
		t.Fatalf("empty allow-list = %+v, %v", page, err)
	}
	// A type revoked after a cursor was made is passed over without opening any record.
	small := overviewSettings(root, 2, 3)
	first, err := store.ListDefault(nil, small)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	small.AllowedTypes = []string{"bug", "task"}
	rest, err := store.ListDefault(first.NextCursor, small)
	if err != nil || !reflect.DeepEqual(itemRefs(rest), []string{task[2], task[1]}) {
		t.Fatalf("resume with a revoked type = %v, %v", itemRefs(rest), err)
	}
	// A directory that is not a type, and hidden files, are no types.
	if err := os.MkdirAll(filepath.Join(root, "Not_A_Type"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := overviewRefs(t, store, settings); len(got) != 6 {
		t.Fatalf("overview with a foreign directory = %v", got)
	}
}

func TestListDefaultAndListPatternsRefuseEachOthersCursors(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 2)
	overviewCreate(t, store, settings, "bug", 3)
	overviewCreate(t, store, settings, "note", 3)

	overview, err := store.ListDefault(nil, settings)
	if err != nil || overview.NextCursor == "" {
		t.Fatalf("overview page = %+v, %v", overview, err)
	}
	for label, run := range map[string]func() error{
		"all types": func() error { _, e := store.ListPatterns("", nil, 2, nil, overview.NextCursor, settings); return e },
		"all types with order": func() error {
			_, e := store.ListPatterns("", nil, 2, "newest", overview.NextCursor, settings)
			return e
		},
		"all types and pattern": func() error {
			_, e := store.ListPatterns("", []string{}, 2, nil, overview.NextCursor, settings)
			return e
		},
		"typed":          func() error { _, e := store.ListPatterns("bug", nil, 2, nil, overview.NextCursor, settings); return e },
		"old typed list": func() error { _, e := store.List("bug", nil, 2, nil, overview.NextCursor, settings); return e },
	} {
		requireCursorInvalid(t, "overview cursor in "+label, run())
	}

	allTypes, err := store.ListPatterns("", nil, 2, nil, nil, settings)
	if err != nil || allTypes.NextCursor == "" {
		t.Fatalf("all-types page = %+v, %v", allTypes, err)
	}
	typed, err := store.ListPatterns("bug", nil, 1, nil, nil, settings)
	if err != nil || typed.NextCursor == "" {
		t.Fatalf("typed page = %+v, %v", typed, err)
	}
	legacy, err := store.List("bug", nil, 1, nil, nil, settings)
	if err != nil || legacy.NextCursor == "" {
		t.Fatalf("old typed page = %+v, %v", legacy, err)
	}
	for label, token := range map[string]any{"all-types": allTypes.NextCursor, "typed": typed.NextCursor, "old typed": legacy.NextCursor} {
		_, err := store.ListDefault(token, settings)
		requireCursorInvalid(t, label+" cursor in the overview", err)
	}
	inline, _ := json.Marshal(recordsLegacyCursor{V: 2, Type: "bug", Order: "newest"})
	for _, token := range []any{"nonsense", 7, "", "m_00000000-0000-4000-8000-000000000000", string(inline)} {
		if _, err := store.ListDefault(token, settings); err == nil {
			t.Fatalf("token %v was accepted", token)
		}
	}

	// Hand-made overview cursors are checked structurally.
	valid := readPatternCursorFile(t, root, overview.NextCursor)
	if _, err := store.ListDefault(writeRawCursor(t, root, valid), settings); err != nil {
		t.Fatalf("control cursor was refused: %v", err)
	}
	cases := map[string]func(c *recordsPatternCursor){
		"type given":         func(c *recordsPatternCursor) { c.Type = "bug" },
		"oldest order":       func(c *recordsPatternCursor) { c.Order = "oldest" },
		"patterns":           func(c *recordsPatternCursor) { c.Patterns = []string{"x"} },
		"null patterns":      func(c *recordsPatternCursor) { c.Patterns = nil },
		"fingerprint":        func(c *recordsPatternCursor) { c.FilterFingerprint = strings.Repeat("0", 64) },
		"no fingerprint":     func(c *recordsPatternCursor) { c.FilterFingerprint = "" },
		"empty position":     func(c *recordsPatternCursor) { c.Last = "" },
		"bad position":       func(c *recordsPatternCursor) { c.Last = "bug/whatever.json" },
		"traversal":          func(c *recordsPatternCursor) { c.Last = "../" + valid.Last },
		"stamp not flagged":  func(c *recordsPatternCursor) { c.LastHasStamp = false },
		"flag without stamp": func(c *recordsPatternCursor) { c.LastStamp = "" },
		"bad stamp":          func(c *recordsPatternCursor) { c.LastStamp = "yesterday" },
		"seq not flagged":    func(c *recordsPatternCursor) { c.LastHasSeq = false },
		"flag without seq":   func(c *recordsPatternCursor) { c.LastSeq = 0 },
		"seq beyond maximum": func(c *recordsPatternCursor) { c.LastSeq = recordsMaxSequence + 1 },
		"unflagged seq":      func(c *recordsPatternCursor) { c.LastHasSeq = false; c.LastSeq = 5 },
		"version":            func(c *recordsPatternCursor) { c.V = 1 },
		"scope":              func(c *recordsPatternCursor) { c.Scope = "overviews" },
	}
	for label, mutate := range cases {
		cursor := valid
		mutate(&cursor)
		_, err := store.ListDefault(writeRawCursor(t, root, cursor), settings)
		if err == nil {
			t.Fatalf("%s: cursor was accepted", label)
		}
	}
}

func TestRecordsUpdateIndexRefusesMalformedAndUnsafeFiles(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	validRef := "note/note-20260101T000000.000Z-0000000000000001-" + id + ".json"
	contents := map[string]string{
		"not json":        "{",
		"array":           "[]",
		"wrong version":   `{"v":2,"updates":{}}`,
		"no version":      `{"updates":{}}`,
		"no updates":      `{"v":1}`,
		"null updates":    `{"v":1,"updates":null}`,
		"bad ref":         `{"v":1,"updates":{"note/x":{"stamp":"20260101T000000.000Z","seq":1}}}`,
		"empty stamp":     `{"v":1,"updates":{"` + validRef + `":{"stamp":"","seq":1}}}`,
		"bad stamp":       `{"v":1,"updates":{"` + validRef + `":{"stamp":"2026-01-01","seq":1}}}`,
		"zero seq":        `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z","seq":0}}}`,
		"missing seq":     `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z"}}}`,
		"negative seq":    `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z","seq":-1}}}`,
		"seq above max":   `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z","seq":9007199254740992}}}`,
		"fractional seq":  `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z","seq":1.5}}}`,
		"string seq":      `{"v":1,"updates":{"` + validRef + `":{"stamp":"20260101T000000.000Z","seq":"1"}}}`,
		"empty ref":       `{"v":1,"updates":{"":{"stamp":"20260101T000000.000Z","seq":1}}}`,
		"traversing ref":  `{"v":1,"updates":{"../note/x":{"stamp":"20260101T000000.000Z","seq":1}}}`,
		"upper case type": `{"v":1,"updates":{"Note/x":{"stamp":"20260101T000000.000Z","seq":1}}}`,
	}
	check := func(t *testing.T, label string, install func(path string), message string) {
		t.Helper()
		store, root, _ := newOverviewStore(t, false)
		settings := overviewSettings(root, 3, 50)
		refs := overviewCreate(t, store, settings, "note", 2)
		sequencePath := filepath.Join(root, ".memory-sequence")
		sequenceBefore, err := os.ReadFile(sequencePath)
		if err != nil {
			t.Fatal(err)
		}
		recordBefore, err := os.ReadFile(filepath.Join(root, refs[0]))
		if err != nil {
			t.Fatal(err)
		}
		install(filepath.Join(root, ".memory-updates.json"))
		refused := func(operation string, err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), message) {
				t.Fatalf("%s: %s error = %v, want %q", label, operation, err, message)
			}
		}
		_, err = store.ListDefault(nil, settings)
		refused("list", err)
		_, err = store.Update("note", refs[0], "", map[string]any{"x": 1}, settings)
		refused("update", err)
		_, err = store.Delete("note", refs[0], "", settings)
		refused("delete", err)
		// Nothing was half done: the record and the sequence are as they were.
		recordAfter, err := os.ReadFile(filepath.Join(root, refs[0]))
		if err != nil || string(recordAfter) != string(recordBefore) {
			t.Fatalf("%s: record changed: %q, %v", label, recordAfter, err)
		}
		if sequenceAfter, err := os.ReadFile(sequencePath); err != nil || string(sequenceAfter) != string(sequenceBefore) {
			t.Fatalf("%s: sequence changed: %q, %v", label, sequenceAfter, err)
		}
		// Creating does not touch the index and still works.
		if _, err := store.Create("note", map[string]any{}, settings); err != nil {
			t.Fatalf("%s: create failed: %v", label, err)
		}
	}
	for label, content := range contents {
		check(t, label, func(path string) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "record update index is malformed")
	}
	check(t, "symlink", func(path string) {
		target := filepath.Join(filepath.Dir(path), "elsewhere.json")
		if err := os.WriteFile(target, []byte(`{"v":1,"updates":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}, "record update index is not a safe file")
	check(t, "directory", func(path string) {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}, "record update index is not a safe file")
}

func TestUpdateValueExhaustedSequenceLeavesRecordUnchanged(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 50)
	refs := overviewCreate(t, store, settings, "note", 1)
	before, err := os.ReadFile(filepath.Join(root, refs[0]))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".memory-sequence"), []byte(fmt.Sprint(recordsMaxSequence)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update("note", refs[0], "", map[string]any{"x": 1}, settings); err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("update with an exhausted sequence = %v", err)
	}
	after, err := os.ReadFile(filepath.Join(root, refs[0]))
	if err != nil || string(after) != string(before) {
		t.Fatalf("record changed: %q, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".memory-updates.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed update wrote an index: %v", err)
	}
}

func TestListDefaultInitialTotalsCountEveryPermittedRecord(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 50)
	bug := overviewCreate(t, store, settings, "bug_report", 10)
	overviewCreate(t, store, settings, "note", 2)
	overviewCreate(t, store, settings, "secret", 4)
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}

	settings.AllowedTypes = []string{"bug_report", "note", "empty", "absent"}
	page, err := store.ListDefault(nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"bug_report": 10, "note": 2, "empty": 0, "absent": 0}; !reflect.DeepEqual(page.Totals, want) {
		t.Fatalf("totals = %v, want %v", page.Totals, want)
	}
	if got, want := itemRefs(page)[:3], []string{bug[9], bug[8], bug[7]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sample = %v, want the same three newest %v", got, want)
	}
	if _, created := os.Stat(filepath.Join(root, "absent")); !os.IsNotExist(created) {
		t.Fatalf("counting created the absent type directory: %v", created)
	}

	// Unrestricted: every existing valid directory, no invented type.
	settings.AllowedTypes = nil
	page, err = store.ListDefault(nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"bug_report": 10, "note": 2, "secret": 4, "empty": 0}; !reflect.DeepEqual(page.Totals, want) {
		t.Fatalf("unrestricted totals = %v, want %v", page.Totals, want)
	}

	// An empty grant counts nothing; a hidden type never appears.
	settings.AllowedTypes = []string{}
	if page, err = store.ListDefault(nil, settings); err != nil || len(page.Totals) != 0 {
		t.Fatalf("empty grant totals = %v, %v", page.Totals, err)
	}
	settings.AllowedTypes = []string{"note"}
	if page, err = store.ListDefault(nil, settings); err != nil || !reflect.DeepEqual(page.Totals, map[string]int64{"note": 2}) {
		t.Fatalf("restricted totals = %v, %v", page.Totals, err)
	}
}

func TestListDefaultResumedPageCarriesNoTotals(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 2)
	overviewCreate(t, store, settings, "bug_report", 10)
	first, err := store.ListDefault(nil, settings)
	if err != nil || first.NextCursor == "" || first.Totals["bug_report"] != 10 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := store.ListDefault(first.NextCursor, settings)
	if err != nil || rest.Totals != nil {
		t.Fatalf("resumed page totals = %v, %v", rest.Totals, err)
	}
}

func TestOverviewRecordCandidatesCollectsTotalsOnlyWhenAsked(t *testing.T) {
	store, root, _ := newOverviewStore(t, false)
	settings := overviewSettings(root, 3, 50)
	bug := overviewCreate(t, store, settings, "bug_report", 10)
	settings.AllowedTypes = []string{"bug_report", "absent"}

	with, totals, err := store.overviewRecordCandidates(3, settings, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"bug_report": 10, "absent": 0}; !reflect.DeepEqual(totals, want) {
		t.Fatalf("enabled totals = %v, want %v", totals, want)
	}
	without, off, err := store.overviewRecordCandidates(3, settings, false)
	if err != nil {
		t.Fatal(err)
	}
	if off != nil {
		t.Fatalf("disabled collection built totals %v, want nil", off)
	}
	if !reflect.DeepEqual(with, without) || len(without) != 3 || without[0].ref() != bug[9] {
		t.Fatalf("candidates differ between modes: %v vs %v", with, without)
	}
}
