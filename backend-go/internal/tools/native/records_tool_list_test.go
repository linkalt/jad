package native

import (
	"encoding/base64"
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

// toolListFixture creates records of the given types in order, one record per entry, each
// {"title": "<type> <index>", "n": index}, and returns their refs in creation order.
func toolListFixture(t *testing.T, store *RecordsStore, settings sessionfs.NativeRecordsSettings, types ...string) []string {
	t.Helper()
	refs := make([]string, 0, len(types))
	for index, recordType := range types {
		item, err := store.Create(recordType, map[string]any{"title": fmt.Sprintf("%s %d", recordType, index), "n": index}, settings)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, item.Ref)
	}
	return refs
}

func toolListSettings(root string) sessionfs.NativeRecordsSettings {
	settings := recordsTestSettings(root)
	settings.MaxTypes = 8
	settings.MaxRecordsPerType = 32
	settings.MaxTotalRecords = 64
	settings.MaxQueryBytes = 64
	return settings
}

func itemRefs(result RecordsListResult) []string {
	refs := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		refs = append(refs, item.Ref)
	}
	return refs
}

// pageThrough follows a patterns list to its end and returns every page's refs.
func pageThrough(t *testing.T, store *RecordsStore, recordType string, patterns []string, limit int64, order string, settings sessionfs.NativeRecordsSettings) [][]string {
	t.Helper()
	var requestedOrder any
	if order != "" {
		requestedOrder = order
	}
	var pages [][]string
	var token any
	for range 64 {
		page, err := store.ListPatterns(recordType, patterns, limit, requestedOrder, token, settings)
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
		token, patterns, requestedOrder = page.NextCursor, nil, nil
	}
	t.Fatal("paging did not end")
	return nil
}

func flatten(pages [][]string) []string {
	out := []string{}
	for _, page := range pages {
		out = append(out, page...)
	}
	return out
}

func readPatternCursorFile(t *testing.T, root, token string) recordsPatternCursor {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".memory-cursors", strings.TrimPrefix(token, "m_")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var cursor recordsPatternCursor
	if err := json.Unmarshal(data, &cursor); err != nil {
		t.Fatal(err)
	}
	return cursor
}

func writeRawCursor(t *testing.T, root string, content any) string {
	t.Helper()
	directory := filepath.Join(root, ".memory-cursors")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := recordsUUID()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return "m_" + id
}

func requireCursorInvalid(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "cursor is invalid") {
		t.Fatalf("%s: error = %v, want a cursor is invalid error", label, err)
	}
}

func TestListPatternsPagesAcrossTypesInCreationOrderBothDirections(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "zeta", "task-old", "task", "task-old", "alpha", "zeta", "task", "alpha")
	reversed := reversedStrings(created)

	if got := flatten(pageThrough(t, store, "", nil, 3, "oldest", settings)); !reflect.DeepEqual(got, created) {
		t.Fatalf("all types oldest = %v, want %v", got, created)
	}
	if got := flatten(pageThrough(t, store, "", nil, 3, "", settings)); !reflect.DeepEqual(got, reversed) {
		t.Fatalf("all types default order = %v, want %v", got, reversed)
	}
	pages := pageThrough(t, store, "", []string{}, 3, "newest", settings)
	if len(pages) != 3 || !reflect.DeepEqual(flatten(pages), reversed) {
		t.Fatalf("all types, explicit empty patterns = %v", pages)
	}

	// A typed scope sees one type, in the same order the typed list gives.
	typed := flatten(pageThrough(t, store, "task-old", nil, 1, "oldest", settings))
	if want := []string{created[1], created[3]}; !reflect.DeepEqual(typed, want) {
		t.Fatalf("typed task-old = %v, want %v", typed, want)
	}
	plain, err := store.List("zeta", nil, 4, "newest", nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	if got := flatten(pageThrough(t, store, "zeta", nil, 4, "newest", settings)); !reflect.DeepEqual(got, itemRefs(plain)) {
		t.Fatalf("typed patterns list = %v, typed list = %v", got, itemRefs(plain))
	}

	// The stored cursors name their scope; only an all-types cursor has no type.
	first, err := store.ListPatterns("", nil, 2, "oldest", nil, settings)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first all-types page = %+v, %v", first, err)
	}
	all := readPatternCursorFile(t, root, first.NextCursor)
	if all.V != 2 || all.Scope != "all" || all.Type != "" || all.Order != "oldest" || all.Patterns == nil || len(all.Patterns) != 0 || all.Last != created[1] {
		t.Fatalf("all-types cursor = %+v", all)
	}
	firstTyped, err := store.ListPatterns("zeta", []string{"zeta"}, 1, nil, nil, settings)
	if err != nil || firstTyped.NextCursor == "" {
		t.Fatalf("first typed page = %+v, %v", firstTyped, err)
	}
	if one := readPatternCursorFile(t, root, firstTyped.NextCursor); one.Scope != "type" || one.Type != "zeta" || !reflect.DeepEqual(one.Patterns, []string{"zeta"}) || one.Order != "newest" {
		t.Fatalf("typed cursor = %+v", one)
	}
}

func TestListPatternsGlobAndWordsAcrossTypesWithSparseMatches(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	var created []string
	for index := range 12 {
		recordType := []string{"bug", "note", "task"}[index%3]
		data := map[string]any{"title": fmt.Sprintf("item %d", index), "state": "closed"}
		if index == 4 || index == 10 {
			data["state"] = "Reopened"
			data["title"] = fmt.Sprintf("Release-%02d", index)
		}
		if index == 7 {
			data["title"] = "Release-7"
		}
		item, err := store.Create(recordType, data, settings)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, item.Ref)
	}
	// Whole-value glob and a plain word, across types; Release-7 has no "open" in any value.
	patterns := []string{"release-??", "open"}
	got := flatten(pageThrough(t, store, "", patterns, 4, "oldest", settings))
	if want := []string{created[4], created[10]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("glob and word = %v, want %v", got, want)
	}
	// Few scanned records per page: pages with no match still carry a cursor and progress.
	settings.MaxScanRecords = 3
	pages := pageThrough(t, store, "", patterns, 4, "oldest", settings)
	if got := flatten(pages); !reflect.DeepEqual(got, []string{created[4], created[10]}) {
		t.Fatalf("sparse matches = %v", got)
	}
	if len(pages) != 4 || len(pages[0]) != 0 || len(pages[1]) != 1 {
		t.Fatalf("sparse pages = %v, want empty first page and one record on the second", pages)
	}
	// A typed scope narrows the same patterns; a type with no match is an empty page.
	if got := flatten(pageThrough(t, store, "note", []string{"release-??"}, 4, "newest", settings)); !reflect.DeepEqual(got, []string{created[10], created[4]}) {
		t.Fatalf("typed glob = %v", got)
	}
	if got := flatten(pageThrough(t, store, "bug", []string{"release-??"}, 4, "newest", settings)); len(got) != 0 {
		t.Fatalf("a type without a match listed %v", got)
	}
}

func TestListPatternsAggregateLimitsCountAcrossTypes(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "bug", "note", "bug", "task", "note", "task", "bug")
	oldest := created

	// Scanned records: one budget for all types, and the page ends with a usable cursor.
	scan := settings
	scan.MaxScanRecords = 3
	page, err := store.ListPatterns("", nil, 4, "oldest", nil, scan)
	if err != nil || !reflect.DeepEqual(itemRefs(page), oldest[:3]) || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("scan-limited page = %v, %+v, %v", itemRefs(page), page, err)
	}
	if got := flatten(pageThrough(t, store, "", nil, 4, "oldest", scan)); !reflect.DeepEqual(got, oldest) {
		t.Fatalf("scan-limited paging = %v, want %v", got, oldest)
	}

	// Scanned bytes: a budget that holds exactly two records, whatever their types.
	item, err := store.Get("bug", created[0], settings)
	if err != nil {
		t.Fatal(err)
	}
	bytes := settings
	second, err := store.Get("note", created[1], settings)
	if err != nil {
		t.Fatal(err)
	}
	bytes.MaxScanBytes = int64(len(item.rawText) + len(second.rawText))
	page, err = store.ListPatterns("", nil, 4, "oldest", nil, bytes)
	if err != nil || !reflect.DeepEqual(itemRefs(page), oldest[:2]) || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("byte-limited page = %v, %v", itemRefs(page), err)
	}
	if got := flatten(pageThrough(t, store, "", nil, 4, "oldest", bytes)); !reflect.DeepEqual(got, oldest) {
		t.Fatalf("byte-limited paging = %v, want %v", got, oldest)
	}

	// Returned bytes: the page holds one record at a time; the page limit is global too.
	// The budget holds the largest single record, so every page carries at least one.
	size := 0
	for _, ref := range created {
		stored, err := store.Get(strings.SplitN(ref, "/", 2)[0], ref, settings)
		if err != nil {
			t.Fatal(err)
		}
		one, err := recordsListItemsSize([]RecordsItem{stored})
		if err != nil {
			t.Fatal(err)
		}
		size = max(size, one)
	}
	listBytes := settings
	listBytes.MaxListBytes = int64(size)
	if pages := pageThrough(t, store, "", nil, 4, "oldest", listBytes); len(pages) != len(oldest) || !reflect.DeepEqual(flatten(pages), oldest) {
		t.Fatalf("list-byte paging = %v", pages)
	}
	if pages := pageThrough(t, store, "", nil, 3, "oldest", settings); len(pages) != 3 || len(pages[0]) != 3 || len(pages[1]) != 3 || len(pages[2]) != 1 {
		t.Fatalf("limit 3 paging = %v", pages)
	}

	// Unreadable records warn once each and count against the same position and warning cap.
	if err := os.WriteFile(filepath.Join(root, created[1]), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	page, err = store.ListPatterns("", nil, 4, "oldest", nil, settings)
	if err != nil || len(page.Warnings) != 1 || page.Warnings[0] != "unreadable record: "+created[1] || len(page.Items) != 4 {
		t.Fatalf("page with a broken record = %v, %v, %v", itemRefs(page), page.Warnings, err)
	}
}

func TestListPatternsCursorBindsScopeOrderAndPatterns(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "bug", "note", "bug", "note", "bug", "note")
	first, err := store.ListPatterns("", []string{"bug"}, 1, "oldest", nil, settings)
	if err != nil || first.NextCursor == "" || !reflect.DeepEqual(itemRefs(first), created[:1]) {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	// Omitted patterns and order inherit; the same array may be given again.
	second, err := store.ListPatterns("", nil, 1, nil, first.NextCursor, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(second), created[2:3]) {
		t.Fatalf("inherited continuation = %v, %v", itemRefs(second), err)
	}
	again, err := store.ListPatterns("", []string{"bug"}, 1, "oldest", first.NextCursor, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(again), created[2:3]) {
		t.Fatalf("explicit continuation = %v, %v", itemRefs(again), err)
	}
	for label, run := range map[string]func() error{
		"different pattern": func() error {
			_, e := store.ListPatterns("", []string{"note"}, 1, nil, first.NextCursor, settings)
			return e
		},
		"case variant": func() error {
			_, e := store.ListPatterns("", []string{"BUG"}, 1, nil, first.NextCursor, settings)
			return e
		},
		"more patterns": func() error {
			_, e := store.ListPatterns("", []string{"bug", "bug"}, 1, nil, first.NextCursor, settings)
			return e
		},
		"explicit empty array": func() error { _, e := store.ListPatterns("", []string{}, 1, nil, first.NextCursor, settings); return e },
		"other order":          func() error { _, e := store.ListPatterns("", nil, 1, "newest", first.NextCursor, settings); return e },
		"type added":           func() error { _, e := store.ListPatterns("bug", nil, 1, nil, first.NextCursor, settings); return e },
		"type added with patterns": func() error {
			_, e := store.ListPatterns("bug", []string{"bug"}, 1, nil, first.NextCursor, settings)
			return e
		},
	} {
		requireCursorInvalid(t, label, run())
	}
	// A typed cursor never gives its type to an all-types request, nor to another type.
	typed, err := store.ListPatterns("bug", nil, 1, "oldest", nil, settings)
	if err != nil || typed.NextCursor == "" {
		t.Fatalf("typed page = %+v, %v", typed, err)
	}
	_, err = store.ListPatterns("", nil, 1, nil, typed.NextCursor, settings)
	requireCursorInvalid(t, "all types with a typed cursor", err)
	_, err = store.ListPatterns("note", nil, 1, nil, typed.NextCursor, settings)
	requireCursorInvalid(t, "other type with a typed cursor", err)
	_, err = store.ListPatterns("bug", []string{"x"}, 1, nil, typed.NextCursor, settings)
	requireCursorInvalid(t, "typed cursor with new patterns", err)
	if cont, err := store.ListPatterns("bug", nil, 1, nil, typed.NextCursor, settings); err != nil || !reflect.DeepEqual(itemRefs(cont), created[2:3]) {
		t.Fatalf("typed continuation = %v, %v", itemRefs(cont), err)
	}
	// An empty array given first stays unrestricted and cannot gain a pattern later.
	unrestricted, err := store.ListPatterns("", []string{}, 1, "oldest", nil, settings)
	if err != nil || unrestricted.NextCursor == "" {
		t.Fatalf("unrestricted page = %+v, %v", unrestricted, err)
	}
	_, err = store.ListPatterns("", []string{"bug"}, 1, nil, unrestricted.NextCursor, settings)
	requireCursorInvalid(t, "pattern added to an unrestricted cursor", err)
	if cont, err := store.ListPatterns("", []string{}, 1, nil, unrestricted.NextCursor, settings); err != nil || !reflect.DeepEqual(itemRefs(cont), created[1:2]) {
		t.Fatalf("unrestricted continuation = %v, %v", itemRefs(cont), err)
	}
	// The old typed list refuses the new format, and the tool list refuses unknown tokens.
	if _, err := store.List("bug", nil, 1, nil, typed.NextCursor, settings); err == nil || !strings.Contains(err.Error(), "cursor is invalid") {
		t.Fatalf("typed list accepted a v2 cursor: %v", err)
	}
	if _, err := store.List("", nil, 1, nil, nil, settings); err == nil || !strings.Contains(err.Error(), "type is invalid") {
		t.Fatalf("the old list took an empty type: %v", err)
	}
	for _, token := range []any{"m_00000000-0000-4000-8000-000000000000", "nonsense", 7, ""} {
		if _, err := store.ListPatterns("", nil, 1, nil, token, settings); err == nil {
			t.Fatalf("token %v was accepted", token)
		}
	}
}

func TestListPatternsContinuesOldUnfilteredTypedCursorsOnly(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "page", "page", "page", "page")

	// Stored v1 cursor from the typed list.
	stored, err := store.List("page", nil, 2, "newest", nil, settings)
	if err != nil || stored.NextCursor == "" {
		t.Fatalf("typed list page = %+v, %v", stored, err)
	}
	got, err := store.ListPatterns("page", nil, 2, nil, stored.NextCursor, settings)
	if err != nil || !reflect.DeepEqual(itemRefs(got), []string{created[1], created[0]}) {
		t.Fatalf("v1 stored continuation = %v, %v", itemRefs(got), err)
	}
	for label, run := range map[string]func() error{
		"all types":  func() error { _, e := store.ListPatterns("", nil, 2, nil, stored.NextCursor, settings); return e },
		"other type": func() error { _, e := store.ListPatterns("note", nil, 2, nil, stored.NextCursor, settings); return e },
		"patterns given": func() error {
			_, e := store.ListPatterns("page", []string{"page"}, 2, nil, stored.NextCursor, settings)
			return e
		},
		"other order": func() error {
			_, e := store.ListPatterns("page", nil, 2, "oldest", stored.NextCursor, settings)
			return e
		},
	} {
		requireCursorInvalid(t, "v1 "+label, run())
	}
	if got, err := store.ListPatterns("page", []string{}, 2, nil, stored.NextCursor, settings); err != nil || len(got.Items) != 2 {
		t.Fatalf("explicit empty array on a v1 cursor = %v, %v", itemRefs(got), err)
	}

	// Old filtered, searched and excluding stored cursors are refused, never read as unfiltered.
	for i := range 3 {
		if _, err := store.Create("pagef", map[string]any{"k": 1, "i": i}, settings); err != nil {
			t.Fatal(err)
		}
	}
	filtered, err := store.List("pagef", map[string]any{"k": 1}, 1, "newest", nil, settings)
	if err != nil || filtered.NextCursor == "" {
		t.Fatalf("filtered page = %+v, %v", filtered, err)
	}
	_, err = store.ListPatterns("pagef", nil, 1, nil, filtered.NextCursor, settings)
	requireCursorInvalid(t, "object-filtered cursor", err)
	_, err = store.ListPatterns("pagef", []string{}, 1, nil, filtered.NextCursor, settings)
	requireCursorInvalid(t, "object-filtered cursor with an explicit empty array", err)
	// A historical search cursor binds its query into the fingerprint; one whose query was
	// written next to the plain unfiltered fingerprint must be refused as well.
	unfilteredFingerprint, err := recordsFilterFingerprint(map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	searchFingerprint, err := recordsFilterFingerprint(map[string]any{"filter": unfilteredFingerprint, "query": "page"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for label, fingerprint := range map[string]string{"search fingerprint": searchFingerprint, "unfiltered fingerprint": unfilteredFingerprint} {
		token := writeRawCursor(t, root, recordsStoredCursor{V: 1, Type: "page", Order: "newest", Filter: map[string]any{}, FilterFingerprint: fingerprint, Last: created[2], Query: "page"})
		_, err = store.ListPatterns("page", nil, 1, nil, token, settings)
		requireCursorInvalid(t, "search cursor with the "+label, err)
		_, err = store.List("page", nil, 1, nil, token, settings)
		requireCursorInvalid(t, "typed list of a search cursor with the "+label, err)
	}
	exclusions := []map[string]any{{"n": 99}}
	exclusionFingerprint, err := recordsFilterFingerprint(map[string]any{}, exclusions)
	if err != nil {
		t.Fatal(err)
	}
	excluding := writeRawCursor(t, root, recordsStoredCursor{V: 1, Type: "page", Order: "newest", Filter: map[string]any{}, ExcludeAny: exclusions, FilterFingerprint: exclusionFingerprint, Last: created[2]})
	_, err = store.ListPatterns("page", nil, 1, nil, excluding, settings)
	requireCursorInvalid(t, "exclusion cursor", err)
	if continued, err := store.List("page", nil, 1, nil, excluding, settings); err != nil || len(continued.Items) != 1 || continued.NextCursor == "" {
		t.Fatalf("typed list of an exclusion cursor = %+v, %v; want it to continue", continued, err)
	}
	// Inline (legacy) cursors: unfiltered typed continue, and the v1 exact hit is included.
	empty, err := recordsFilterFingerprint(map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	inline := func(v int, fingerprint, last string) string {
		data, _ := json.Marshal(recordsLegacyCursor{V: v, Type: "page", Order: "newest", Filter: fingerprint, Last: last})
		return base64.RawURLEncoding.EncodeToString(data)
	}
	if got, err := store.ListPatterns("page", nil, 4, nil, inline(1, empty, created[2]), settings); err != nil || !reflect.DeepEqual(itemRefs(got), []string{created[2], created[1], created[0]}) {
		t.Fatalf("inline v1 exact hit = %v, %v", itemRefs(got), err)
	}
	if got, err := store.ListPatterns("page", nil, 4, nil, inline(2, empty, created[2]), settings); err != nil || !reflect.DeepEqual(itemRefs(got), []string{created[1], created[0]}) {
		t.Fatalf("inline v2 = %v, %v", itemRefs(got), err)
	}
	filteredFingerprint, err := recordsFilterFingerprint(map[string]any{"n": 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.ListPatterns("page", nil, 4, nil, inline(2, filteredFingerprint, created[2]), settings)
	requireCursorInvalid(t, "inline filtered cursor", err)
	_, err = store.ListPatterns("page", nil, 4, nil, inline(2, searchFingerprint, created[2]), settings)
	requireCursorInvalid(t, "inline search cursor", err)
	_, err = store.ListPatterns("", nil, 4, nil, inline(2, empty, created[2]), settings)
	requireCursorInvalid(t, "inline typed cursor on all types", err)
}

func TestListPatternsRejectsMalformedPatternCursors(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "bug", "note", "bug")
	fingerprint, err := recordsPatternsFingerprint([]string{})
	if err != nil {
		t.Fatal(err)
	}
	nullFingerprint, err := recordsPatternsFingerprint(nil)
	if err != nil {
		t.Fatal(err)
	}
	good := func() recordsPatternCursor {
		return recordsPatternCursor{V: 2, Scope: "all", Order: "newest", Patterns: []string{}, FilterFingerprint: fingerprint, Last: created[1]}
	}
	if _, err := store.ListPatterns("", nil, 4, nil, writeRawCursor(t, root, good()), settings); err != nil {
		t.Fatalf("control cursor was refused: %v", err)
	}
	cases := map[string]func(c *recordsPatternCursor){
		"unknown scope":         func(c *recordsPatternCursor) { c.Scope = "some" },
		"empty scope":           func(c *recordsPatternCursor) { c.Scope = "" },
		"all scope with a type": func(c *recordsPatternCursor) { c.Type = "bug" },
		"typed scope no type":   func(c *recordsPatternCursor) { c.Scope = "type"; c.Type = "" },
		"typed other position":  func(c *recordsPatternCursor) { c.Scope = "type"; c.Type = "bug" },
		"position no slash":     func(c *recordsPatternCursor) { c.Last = "note" },
		"position bad name":     func(c *recordsPatternCursor) { c.Last = "note/whatever.json" },
		"position wrong prefix": func(c *recordsPatternCursor) { c.Last = "bug/" + strings.SplitN(created[1], "/", 2)[1] },
		"position bad type":     func(c *recordsPatternCursor) { c.Last = "Note/" + strings.SplitN(created[1], "/", 2)[1] },
		"position traversal":    func(c *recordsPatternCursor) { c.Last = "../" + created[1] },
		"empty position":        func(c *recordsPatternCursor) { c.Last = "" },
		"bad order":             func(c *recordsPatternCursor) { c.Order = "random" },
		"fingerprint":           func(c *recordsPatternCursor) { c.FilterFingerprint = strings.Repeat("0", 64) },
		"no fingerprint":        func(c *recordsPatternCursor) { c.FilterFingerprint = "" },
		"null patterns":         func(c *recordsPatternCursor) { c.Patterns = nil },
		"null patterns bound":   func(c *recordsPatternCursor) { c.Patterns = nil; c.FilterFingerprint = nullFingerprint },
		"version":               func(c *recordsPatternCursor) { c.V = 3 },
		"version zero":          func(c *recordsPatternCursor) { c.V = 0 },
	}
	for label, mutate := range cases {
		cursor := good()
		mutate(&cursor)
		_, err := store.ListPatterns("", nil, 4, nil, writeRawCursor(t, root, cursor), settings)
		requireCursorInvalid(t, label, err)
		if cursor.Scope == "type" && cursor.Type != "" {
			_, err = store.ListPatterns(cursor.Type, nil, 4, nil, writeRawCursor(t, root, cursor), settings)
			requireCursorInvalid(t, label+" (typed request)", err)
		}
	}
	for label, content := range map[string]any{"array": []int{1}, "string": "x", "empty object": map[string]any{}, "unknown fields": map[string]any{"v": 2, "scope": "all"}} {
		_, err := store.ListPatterns("", nil, 4, nil, writeRawCursor(t, root, content), settings)
		requireCursorInvalid(t, label, err)
	}
	// A hand-made typed v2 cursor whose position is of another type never reaches the scan.
	typed := recordsPatternCursor{V: 2, Scope: "type", Type: "note", Order: "newest", Patterns: []string{}, FilterFingerprint: fingerprint, Last: created[0]}
	_, err = store.ListPatterns("note", nil, 4, nil, writeRawCursor(t, root, typed), settings)
	requireCursorInvalid(t, "typed cursor with another type's position", err)
}

func TestListPatternsDeletedAndRevokedBoundaries(t *testing.T) {
	for _, order := range []string{"newest", "oldest"} {
		store, root := newSearchTestStore(t)
		settings := toolListSettings(root)
		created := toolListFixture(t, store, settings, "bug", "note", "task", "bug", "note", "task")
		sequence := created
		if order == "newest" {
			sequence = reversedStrings(created)
		}
		first, err := store.ListPatterns("", nil, 2, order, nil, settings)
		if err != nil || first.NextCursor == "" || !reflect.DeepEqual(itemRefs(first), sequence[:2]) {
			t.Fatalf("%s first page = %v, %v", order, itemRefs(first), err)
		}
		boundary := sequence[1]
		boundaryType := strings.SplitN(boundary, "/", 2)[0]
		// The boundary record is deleted, and with it its whole type directory.
		if _, err := store.Delete(boundaryType, boundary, "", settings); err != nil {
			t.Fatal(err)
		}
		for _, ref := range sequence {
			if strings.HasPrefix(ref, boundaryType+"/") && ref != boundary {
				if _, err := store.Delete(boundaryType, ref, "", settings); err != nil {
					t.Fatal(err)
				}
			}
		}
		// Deleting the last record may already have removed the directory.
		if err := os.Remove(filepath.Join(root, boundaryType)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		rest := []string{}
		for _, ref := range sequence[2:] {
			if !strings.HasPrefix(ref, boundaryType+"/") {
				rest = append(rest, ref)
			}
		}
		got, err := store.ListPatterns("", nil, 8, nil, first.NextCursor, settings)
		if err != nil || !reflect.DeepEqual(itemRefs(got), rest) {
			t.Fatalf("%s page after the boundary vanished = %v, %v; want %v", order, itemRefs(got), err, rest)
		}
	}

	// The boundary's type is no longer allowed: its position still orders, nothing of it is read.
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	created := toolListFixture(t, store, settings, "bug", "note", "task", "note", "bug")
	first, err := store.ListPatterns("", nil, 2, "oldest", nil, settings)
	if err != nil || first.NextCursor == "" || !reflect.DeepEqual(itemRefs(first), created[:2]) {
		t.Fatalf("first page = %v, %v", itemRefs(first), err)
	}
	// "bug" records are made unreadable: a scan that opened them would warn.
	for _, ref := range []string{created[0], created[4]} {
		if err := os.WriteFile(filepath.Join(root, ref), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	revoked := settings
	revoked.AllowedTypes = []string{"task", "note"}
	got, err := store.ListPatterns("", nil, 8, nil, first.NextCursor, revoked)
	if err != nil || len(got.Warnings) != 0 || !reflect.DeepEqual(itemRefs(got), []string{created[2], created[3]}) {
		t.Fatalf("page with a revoked type = %v, %v, %v", itemRefs(got), got.Warnings, err)
	}
	revoked.AllowedTypes = []string{"task"}
	got, err = store.ListPatterns("", nil, 8, nil, first.NextCursor, revoked)
	if err != nil || len(got.Warnings) != 0 || !reflect.DeepEqual(itemRefs(got), []string{created[2]}) {
		t.Fatalf("page with the boundary's type revoked = %v, %v, %v", itemRefs(got), got.Warnings, err)
	}
	// A fresh all-types list and a typed list obey the policy before any record is opened.
	got, err = store.ListPatterns("", nil, 8, "oldest", nil, revoked)
	if err != nil || len(got.Warnings) != 0 || !reflect.DeepEqual(itemRefs(got), []string{created[2]}) {
		t.Fatalf("fresh page with allowed types = %v, %v, %v", itemRefs(got), got.Warnings, err)
	}
	if _, err := store.ListPatterns("bug", nil, 8, nil, nil, revoked); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("typed list of a disallowed type: %v", err)
	}
	revoked.AllowedTypes = []string{}
	if got, err := store.ListPatterns("", nil, 8, nil, nil, revoked); err != nil || len(got.Items) != 0 || got.HasMore {
		t.Fatalf("empty allow-list = %+v, %v", got, err)
	}
}

func TestListPatternsBoundsPatternsBeforeScanningIncludingResumedOnes(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	toolListFixture(t, store, settings, "bug", "bug", "note", "note")
	cases := map[string][]string{
		"count":   {"a", "b", "c", "d", "e"},
		"bytes":   {strings.Repeat("x", 65)},
		"blank":   {"bug", "  "},
		"all bad": {""},
	}
	settings.MaxFilterFields = 4
	for label, patterns := range cases {
		if _, err := store.ListPatterns("", patterns, 4, nil, nil, settings); err == nil {
			t.Fatalf("%s: patterns were accepted", label)
		}
	}
	// At the limits they are accepted.
	if _, err := store.ListPatterns("", []string{"a", "b", "c", "d"}, 4, nil, nil, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListPatterns("", []string{strings.Repeat("x", 64)}, 4, nil, nil, settings); err != nil {
		t.Fatal(err)
	}
	// A cursor made under looser limits is checked again against today's.
	first, err := store.ListPatterns("", []string{"e", "o", "t"}, 1, "oldest", nil, settings)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	tight := settings
	tight.MaxFilterFields = 2
	for _, patterns := range [][]string{nil, {"e", "o", "t"}} {
		if _, err := store.ListPatterns("", patterns, 1, nil, first.NextCursor, tight); err == nil || !strings.Contains(err.Error(), "exceeds configured limits") {
			t.Fatalf("resumed over the count limit (%v): %v", patterns, err)
		}
	}
	tight = settings
	tight.MaxQueryBytes = 2
	if _, err := store.ListPatterns("", nil, 1, nil, first.NextCursor, tight); err == nil || !strings.Contains(err.Error(), "exceeds configured limits") {
		t.Fatalf("resumed over the byte limit: %v", err)
	}
	if _, err := store.ListPatterns("", nil, 1, nil, first.NextCursor, settings); err != nil {
		t.Fatalf("resumed within the limits: %v", err)
	}
	// The stored cursor keeps the original strings, so its byte limit is rechecked on them.
	if cursor := readPatternCursorFile(t, root, first.NextCursor); !reflect.DeepEqual(cursor.Patterns, []string{"e", "o", "t"}) {
		t.Fatalf("cursor patterns = %v", cursor.Patterns)
	}
	// A cursor too big for the configured size is a clean error, not a truncated cursor.
	small := settings
	small.MaxCursorBytes = 20
	if _, err := store.ListPatterns("", nil, 1, "oldest", nil, small); err == nil || !strings.Contains(err.Error(), "cursor exceeds configured size") {
		t.Fatalf("oversized cursor: %v", err)
	}
}

func TestListPatternsCreatesNoCursorForACompletePageAndNoPerTypeCursors(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	toolListFixture(t, store, settings, "bug", "note", "task", "bug", "note", "task")
	page, err := store.ListPatterns("", nil, 4, "oldest", nil, settings)
	if err != nil || page.NextCursor == "" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".memory-cursors"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("cursor files after one page across three types = %d, %v", len(entries), err)
	}
	last, err := store.ListPatterns("", nil, 4, nil, page.NextCursor, settings)
	if err != nil || last.NextCursor != "" || last.HasMore || len(last.Items) != 2 {
		t.Fatalf("last page = %+v, %v", last, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(root, ".memory-cursors")); len(entries) != 1 {
		t.Fatalf("the last page wrote a cursor: %d files", len(entries))
	}
}

func TestListPatternsCursorExpiresAndFreshStoreIsEmpty(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := toolListSettings(root)
	if got, err := store.ListPatterns("", nil, 4, nil, nil, settings); err != nil || len(got.Items) != 0 || got.HasMore || got.NextCursor != "" {
		t.Fatalf("empty store = %+v, %v", got, err)
	}
	toolListFixture(t, store, settings, "bug", "note", "bug")
	first, err := store.ListPatterns("", nil, 1, "oldest", nil, settings)
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	path := filepath.Join(root, ".memory-cursors", strings.TrimPrefix(first.NextCursor, "m_")+".json")
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListPatterns("", nil, 1, nil, first.NextCursor, settings); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired cursor: %v", err)
	}
}
