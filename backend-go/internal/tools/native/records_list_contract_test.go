package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// recordsTestCreate creates a record through the catalog and returns its ref.
func recordsTestCreate(t *testing.T, tool tools.Tool, recordType string, data map[string]any) string {
	t.Helper()
	out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "create", "type": recordType, "data": data})
	if meta == nil || !meta.OK {
		t.Fatalf("create %s %v: out=%s meta=%+v", recordType, data, out, meta)
	}
	head, _ := parseRecordsV2Output(t, out)
	ref, _ := head["ref"].(string)
	if ref == "" {
		t.Fatalf("create %s returned no ref: %s", recordType, out)
	}
	return ref
}

// recordsTestRefs returns the refs of the body lines of a list result.
func recordsTestRefs(body string) []string {
	var refs []string
	if body == "" {
		return refs
	}
	for _, line := range strings.Split(body, "\n") {
		ref, _, _ := strings.Cut(line, " ")
		refs = append(refs, ref)
	}
	return refs
}

// recordsTestPages lists with first and then submits each emitted next object unchanged until
// there is none. It returns every ref in order and the next objects it was given.
func recordsTestPages(t *testing.T, tool tools.Tool, first map[string]any) ([]string, []map[string]any) {
	t.Helper()
	var refs []string
	var nexts []map[string]any
	args := first
	for page := 0; page < 12; page++ {
		out, meta := callRecordsCatalog(t, tool, args)
		if meta == nil || !meta.OK {
			t.Fatalf("page %d of %v: out=%s meta=%+v", page, args, out, meta)
		}
		head, body := parseRecordsV2Output(t, out)
		refs = append(refs, recordsTestRefs(body)...)
		next, hasNext := head["next"].(map[string]any)
		if !hasNext {
			return refs, nexts
		}
		nexts = append(nexts, next)
		args = next
	}
	t.Fatalf("pagination of %v did not end", first)
	return nil, nil
}

func recordsTestLookup(t *testing.T, tool tools.Tool, args map[string]any) []string {
	t.Helper()
	out, meta := callRecordsCatalog(t, tool, args)
	if meta == nil || !meta.OK {
		t.Fatalf("list %v: out=%s meta=%+v", args, out, meta)
	}
	_, body := parseRecordsV2Output(t, out)
	return recordsTestRefs(body)
}

func TestRecordsSchemaAcceptsOverviewAndTypedListCalls(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	for _, raw := range []string{
		`{}`, `{"cursor":"abc"}`,
		`{"action":"list","type":"note"}`,
		`{"action":"list","type":"note","filter":["a","b?"],"limit":3,"order":"oldest"}`,
		`{"action":"list","type":"note","cursor":"abc"}`,
		`{"action":"create","type":"note","data":{"query":"nested"}}`,
		`{"action":"get","ref":"note/x"}`,
	} {
		if issues, err := tool.Validator.Validate([]byte(raw)); err != nil || len(issues) != 0 {
			t.Errorf("%s: issues=%v err=%v, want accepted", raw, issues, err)
		}
	}
	for _, raw := range []string{
		`{"action":"list"}`, `{"action":"list","cursor":"abc"}`, `{"action":"list","filter":["x"]}`, `{"operation":"list"}`,
		`{"action":"search"}`, `{"action":"search","query":"x"}`, `{"query":"x"}`,
		`{"filter":null}`, `{"filter":{"status":"open"}}`, `{"filter":"open"}`, `{"filter":["a",1]}`, `{"filter":["a",null]}`,
		`{"action":null}`, `{"action":""}`, `{"action":5}`, `{"type":null}`, `{"type":""}`, `{"type":5}`,
		`{"action":"create"}`, `{"action":"get"}`, `{"action":"update","ref":"note/x"}`, `{"action":"delete"}`,
	} {
		if issues, err := tool.Validator.Validate([]byte(raw)); err != nil || len(issues) == 0 {
			t.Errorf("%s: issues=%v err=%v, want refused", raw, issues, err)
		}
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(tool.Definition.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Required) != 0 || schema.Properties["query"] != nil {
		t.Fatalf("schema required=%v query=%s, want neither", schema.Required, schema.Properties["query"])
	}
	for _, text := range []string{string(tool.Definition.InputSchema), tool.Definition.Description} {
		if strings.Contains(text, "search") {
			t.Errorf("agent-facing contract still mentions search: %s", text)
		}
	}
	if !strings.Contains(string(schema.Properties["filter"]), `"type":"array"`) {
		t.Fatalf("filter schema = %s", schema.Properties["filter"])
	}
}

func TestRecordsNormalizeNeverInjectsAnAction(t *testing.T) {
	// No action stays no action: it is the all-types overview, not an implicit list.
	for _, in := range []map[string]any{{}, {"cursor": "m_x"}, {"filter": []any{"x"}}, {"type": "note"}} {
		if got, has := normalizeRecordsArguments(in)["action"]; has {
			t.Errorf("normalize %v injected action %#v", in, got)
		}
	}
	for _, tc := range []struct {
		in   map[string]any
		want any
	}{
		{map[string]any{"op": "GET", "ref": "note/1"}, "get"},
		{map[string]any{"operation": " List "}, "list"},
		{map[string]any{"operation": "SEARCH"}, "search"},
		{map[string]any{"action": ""}, ""},
		{map[string]any{"action": nil}, nil},
		{map[string]any{"action": float64(3)}, float64(3)},
	} {
		if got := normalizeRecordsArguments(tc.in)["action"]; got != tc.want {
			t.Errorf("normalize %v: action = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestRecordsOverviewScansEveryAllowedType(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, []string{"note", "plan"})
	outside := recordsTestSettings(store.root)
	noteRef := recordsTestCreate(t, tool, "note", map[string]any{"title": "alpha note"})
	planRef := recordsTestCreate(t, tool, "plan", map[string]any{"title": "beta plan"})
	if _, err := store.Create("secret", map[string]any{"title": "alpha secret"}, outside); err != nil {
		t.Fatal(err)
	}

	// No argument, or only a cursor, is the overview of every allowed type.
	out, meta := callRecordsCatalogRaw(t, tool, `{}`)
	if meta == nil || !meta.OK {
		t.Fatalf("{}: out=%s meta=%+v", out, meta)
	}
	_, body := parseRecordsV2Output(t, out)
	if refs, want := recordsTestRefs(body), []string{noteRef, planRef}; !slices.Equal(refs, want) {
		t.Fatalf("overview listed %v, want %v (type order, the secret type is not allowed)\n%s", refs, want, out)
	}

	// A list names its type; without one, or with arguments the overview does not take, it is refused.
	for raw, code := range map[string]string{
		`{"action":"list"}`: "validation_failed", `{"operation":"list"}`: "validation_failed", `{"op":"LIST"}`: "validation_failed",
		`{"action":"list","filter":["alpha"]}`: "validation_failed", `{"action":"list","cursor":"abc"}`: "validation_failed",
		`{"filter":[]}`: "invalid_operation", `{"filter":["alpha"]}`: "invalid_operation", `{"limit":4}`: "invalid_operation",
		`{"type":"note"}`: "invalid_operation", `{"order":"oldest"}`: "invalid_operation", `{"cursor":"abc","limit":2}`: "invalid_operation",
	} {
		if out, meta := callRecordsCatalogRaw(t, tool, raw); meta == nil || meta.OK || meta.Code != code {
			t.Errorf("%s: out=%s meta=%+v, want %s", raw, out, meta, code)
		}
	}
	// A cursor that no overview page issued is refused, never read as {}.
	if out, meta := callRecordsCatalogRaw(t, tool, `{"cursor":"m_00000000-0000-4000-8000-000000000000"}`); meta == nil || meta.OK || meta.Code != "records_storage_error" {
		t.Fatalf("unknown overview cursor: out=%s meta=%+v", out, meta)
	}

	// A typed list stays in its type and a no-match is a well formed empty result.
	if refs := recordsTestLookup(t, tool, map[string]any{"action": "list", "type": "plan", "filter": []any{"alpha"}}); len(refs) != 0 {
		t.Fatalf("typed no-match listed %v", refs)
	}
	if out, _ := callRecordsCatalogRaw(t, tool, `{"action":"list","type":"note","filter":["zzz"]}`); out != "{}\n" {
		t.Fatalf("no-match output = %q, want an empty head", out)
	}
	if out, _ := callRecordsCatalogRaw(t, tool, `{"action":"list","type":"plan"}`); !strings.Contains(out, planRef) || strings.Contains(out, noteRef) {
		t.Fatalf("typed list output = %s", out)
	}
	// A type outside the policy is still refused, and so is the empty list of a fresh store.
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "list", "type": "secret"}); meta == nil || meta.OK || meta.Code != "records_storage_error" {
		t.Fatalf("disallowed type: out=%s meta=%+v", out, meta)
	}
	empty, _, _ := newRecordsResultTestTool(t, nil)
	if out, meta := callRecordsCatalogRaw(t, empty, `{}`); meta == nil || !meta.OK || out != "{}\n" {
		t.Fatalf("empty store {} = %q meta=%+v", out, meta)
	}
}

// recordsOverviewTool is a records tool over a fresh store whose overview takes at most
// perType records of each type and at most pageLimit rows a page.
func recordsOverviewTool(t *testing.T, perType, pageLimit int64) tools.Tool {
	t.Helper()
	root := filepath.Join(t.TempDir(), "records")
	store := NewRecordsStore(root)
	store.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	settings := recordsTestSettings(root)
	settings.MaxRecordsPerType, settings.MaxTotalRecords = 10, 30
	settings.DefaultListPerType, settings.ListLimit, settings.MaxListLimit = perType, pageLimit, 20
	tool, err := NewRecordsTool(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func TestRecordsOverviewCapsEachTypeAtTheConfiguredCount(t *testing.T) {
	for _, perType := range []int64{3, 1, 2, 5} {
		tool := recordsOverviewTool(t, perType, 20)
		var notes, plans []string
		for index := 0; index < 4; index++ {
			notes = append(notes, recordsTestCreate(t, tool, "note", map[string]any{"n": index}))
		}
		for index := 0; index < 6; index++ {
			plans = append(plans, recordsTestCreate(t, tool, "plan", map[string]any{"n": index}))
		}
		tail := func(refs []string, count int) []string {
			// Newest first: the last created are the most recently updated.
			var out []string
			for index := len(refs) - 1; index >= 0 && len(out) < count; index-- {
				out = append(out, refs[index])
			}
			return out
		}
		want := append(tail(notes, int(perType)), tail(plans, int(perType))...)
		got := recordsTestLookup(t, tool, map[string]any{})
		if !slices.Equal(got, want) {
			t.Errorf("cap %d: overview listed %v, want %v", perType, got, want)
		}
		if len(got) != min(int(perType), 4)+min(int(perType), 6) {
			t.Errorf("cap %d: %d rows", perType, len(got))
		}
	}
}

func TestRecordsOverviewOrdersByLastUpdateAndPagesWithOnlyACursor(t *testing.T) {
	tool := recordsOverviewTool(t, 3, 2)
	var notes []string
	for index := 0; index < 4; index++ {
		notes = append(notes, recordsTestCreate(t, tool, "note", map[string]any{"n": index}))
	}
	var plans []string
	for index := 0; index < 3; index++ {
		plans = append(plans, recordsTestCreate(t, tool, "plan", map[string]any{"n": index}))
	}
	// The oldest note is updated last: it is now the most recently updated of its type.
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "update", "ref": notes[0], "data": map[string]any{"n": "changed"}}); meta == nil || !meta.OK {
		t.Fatalf("update: out=%s meta=%+v", out, meta)
	}
	want := []string{notes[0], notes[3], notes[2], plans[2], plans[1], plans[0]}

	refs, nexts := recordsTestPages(t, tool, map[string]any{})
	if !slices.Equal(refs, want) {
		t.Fatalf("overview pages gave %v, want %v", refs, want)
	}
	if len(nexts) != 2 {
		t.Fatalf("6 rows in pages of 2 gave %d nexts, want 2", len(nexts))
	}
	for _, next := range nexts {
		cursor, _ := next["cursor"].(string)
		if len(next) != 1 || cursor == "" {
			t.Fatalf("overview next = %v, want only a cursor", next)
		}
	}
	// A page of the overview is fixed by its first call: the same cursor pages the same rows.
	if again := recordsTestLookup(t, tool, nexts[0]); !slices.Equal(again, want[2:4]) {
		t.Fatalf("overview page 2 gave %v, want %v", again, want[2:4])
	}
}

func TestRecordsFilterPatterns(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	seventeen := recordsTestCreate(t, tool, "note", map[string]any{"title": "Release-17", "state": "reopened"})
	seven := recordsTestCreate(t, tool, "note", map[string]any{"title": "Release-7", "state": "open"})
	plan := recordsTestCreate(t, tool, "plan", map[string]any{"title": "Ship it", "count": 17, "status": "open"})
	closed := recordsTestCreate(t, tool, "plan", map[string]any{"title": "Done", "status": "closed"})

	for _, tc := range []struct {
		name   string
		filter []any
		want   []string
	}{
		{"substring ignores case", []any{"RELEASE"}, []string{seventeen, seven}},
		{"and across elements", []any{"release&open"}, []string{seventeen, seven}},
		{"whole value glob", []any{"release-??&open"}, []string{seventeen}},
		{"glob must match a whole value", []any{"lease*"}, nil},
		{"star spans the value", []any{"*lease-1*"}, []string{seventeen}},
		{"numbers match as text", []any{"17"}, []string{seventeen, plan}},
		{"a key alone matches", []any{"status"}, []string{plan, closed}},
		{"key and value", []any{"status&open"}, []string{plan}},
		{"value order is not a role", []any{"open&status"}, []string{plan}},
		{"same key with another value", []any{"status&closed"}, []string{closed}},
		{"same value under another key", []any{"state&open"}, []string{seventeen, seven}},
		{"key glob ignoring case and a value", []any{"STATU*&open"}, []string{plan}},
		{"key glob must cover the whole key", []any{"tat*&open"}, nil},
		{"a key every record has", []any{"title"}, []string{seventeen, seven, plan, closed}},
		{"values of any type in the scope", []any{"open"}, []string{seventeen, seven, plan}},
		{"no match", []any{"nothing-like-this"}, nil},
		{"empty array is unrestricted", []any{}, []string{seventeen, seven, plan, closed}},
	} {
		// A list names its type: the cases span both, so the two typed lists are joined.
		var got []string
		for _, recordType := range []string{"note", "plan"} {
			got = append(got, recordsTestLookup(t, tool, map[string]any{"action": "list", "type": recordType, "filter": tc.filter, "limit": 5})...)
		}
		want := slices.Clone(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s %v: got %v, want %v", tc.name, tc.filter, got, want)
		}
	}
	// The key example through typed lists, by action or by operation.
	for _, args := range []map[string]any{
		{"action": "list", "type": "plan", "filter": []any{"status&open"}},
		{"operation": "list", "type": "plan", "filter": []any{"STATUS&OPEN"}},
	} {
		if got := recordsTestLookup(t, tool, args); !slices.Equal(got, []string{plan}) {
			t.Errorf("key and value %v: got %v, want [%s]", args, got, plan)
		}
	}
	if got := recordsTestLookup(t, tool, map[string]any{"action": "list", "type": "note", "filter": []any{"status&open"}}); len(got) != 0 {
		t.Errorf("typed to note: got %v, want none", got)
	}
	// A blank element is an error, never an unrestricted list.
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "list", "type": "note", "filter": []any{"  "}}); meta == nil || meta.OK || v2HeadOf(t, out)["error"] == nil {
		t.Fatalf("blank pattern: out=%s meta=%+v", out, meta)
	}
}

func TestRecordsFilterTypesAreStrict(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	recordsTestCreate(t, tool, "note", map[string]any{"title": "x"})
	for _, raw := range []string{
		`{"filter":null}`, `{"filter":{}}`, `{"filter":{"status":"open"}}`, `{"filter":"open"}`, `{"filter":5}`,
		`{"filter":["a",1]}`, `{"filter":[null]}`, `{"filter":[["a"]]}`, `{"filter":["a",{"b":1}]}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "validation_failed" {
			t.Errorf("%s: out=%s meta=%+v, want validation_failed", raw, out, meta)
		}
	}
	// A direct call, which bypasses the schema, is refused by the handler itself.
	for _, filter := range []any{nil, map[string]any{}, "open", []any{"a", float64(1)}} {
		res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "list", "type": "note", "filter": filter}, tools.ExecutionContext{})
		if err != nil || res.Meta.OK || res.Meta.Code != "invalid_list" {
			t.Errorf("direct filter %#v: res=%+v err=%v", filter, res, err)
		}
	}
}

func TestRecordsFilteredNextRoundTripsUnchanged(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	var openNotes []string
	for _, name := range []string{"one", "two", "three"} {
		openNotes = append(openNotes, recordsTestCreate(t, tool, "note", map[string]any{"name": name, "state": "open"}))
		recordsTestCreate(t, tool, "plan", map[string]any{"name": name, "state": "open"})
	}
	// The filter below needs a key like stat* and the value open: this one has the value
	// under another key, and these have the key without the value.
	recordsTestCreate(t, tool, "note", map[string]any{"name": "nostate", "mode": "open"})
	recordsTestCreate(t, tool, "note", map[string]any{"name": "closed", "state": "done"})
	filter := []any{"stat*&OPEN"}

	// A typed list: the next names the type and an explicit limit, and stays in the type.
	refs, nexts := recordsTestPages(t, tool, map[string]any{"action": "list", "type": "note", "filter": filter, "limit": 2})
	got := slices.Clone(refs)
	slices.Sort(got)
	want := slices.Clone(openNotes)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(nexts) == 0 {
		t.Fatalf("typed pages gave %v (nexts %v), want %v", refs, nexts, want)
	}
	for _, next := range nexts {
		if next["type"] != "note" || next["limit"] != float64(2) || next["action"] != "list" {
			t.Fatalf("typed next = %v", next)
		}
		if _, has := next["filter"]; has {
			t.Fatalf("typed next carries a filter: %v", next)
		}
	}

	// The retained scope cannot be changed by the next call: an overview cursor does not
	// continue a typed list, nor a typed cursor the overview.
	_, overviewNexts := recordsTestPages(t, tool, map[string]any{})
	if len(overviewNexts) == 0 {
		t.Fatal("expected the overview to need several pages")
	}
	scoped := map[string]any{"action": "list", "type": "note"}
	for key, value := range overviewNexts[0] {
		scoped[key] = value
	}
	if out, meta := callRecordsCatalog(t, tool, scoped); meta == nil || meta.OK {
		t.Fatalf("an overview cursor continued a typed list: %s", out)
	}
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"cursor": nexts[0]["cursor"]}); meta == nil || meta.OK {
		t.Fatalf("a typed cursor continued the overview: %s", out)
	}
	// An explicit different filter cannot continue another filter's cursor, even an empty one.
	changed := map[string]any{"filter": []any{}}
	for key, value := range nexts[0] {
		changed[key] = value
	}
	if out, meta := callRecordsCatalog(t, tool, changed); meta == nil || meta.OK {
		t.Fatalf("an empty filter erased a cursor's filter: %s", out)
	}
}

func TestRecordsRemovedSearchAndQueryAreRefused(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, nil)
	settings := recordsTestSettings(store.root)
	recordsTestCreate(t, tool, "note", map[string]any{"title": "needle"})
	count := func() int {
		listed, err := store.List("note", nil, 100, "newest", nil, settings)
		if err != nil {
			t.Fatal(err)
		}
		return len(listed.Items)
	}
	before := count()

	for _, raw := range []string{
		`{"action":"search","type":"note","query":"needle"}`, `{"operation":"search","type":"note"}`, `{"op":"SEARCH","type":"note","filter":["x"]}`, `{"action":" Search "}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "validation_failed" || !strings.Contains(out, "search") {
			t.Errorf("%s: out=%s meta=%+v, want an enum refusal", raw, out, meta)
		}
	}
	for _, raw := range []string{
		`{"type":"note","query":"x"}`, `{"cursor":"m_x","query":null}`,
		`{"action":"list","type":"note","query":["x"]}`, `{"action":"list","type":"note","filter":["needle"],"query":"needle"}`,
		`{"action":"create","type":"note","data":{"title":"never written"},"query":"x"}`,
		`{"action":"create","type":"note","data":{"title":"never written"},"query":null}`,
		`{"operation":"create","type":"note","data":{"title":"never written"},"qu\u0065ry":1}`,
		`{"action":"delete","type":"note","ref":"note/x","query":"x"}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "invalid_query" || meta.Status != tools.StatusInvalidInput {
			t.Errorf("%s: out=%s meta=%+v, want invalid_query", raw, out, meta)
		}
	}
	if after := count(); after != before {
		t.Fatalf("a refused call wrote: %d records, want %d", after, before)
	}

	// Direct calls: the decoded map, and the argument text a rewrite hook leaves.
	for name, execution := range map[string]tools.ExecutionContext{
		"decoded map":   {},
		"rewritten raw": {RawArguments: json.RawMessage(`{"query":null}`)},
	} {
		args := map[string]any{"action": "list"}
		if name == "decoded map" {
			args["query"] = "x"
		}
		res, err := tool.ExecuteResult(context.Background(), args, execution)
		if err != nil || res.Meta.OK || res.Meta.Code != "invalid_query" {
			t.Errorf("%s: res=%+v err=%v", name, res, err)
		}
	}

	// A nested data.query is record content: it is stored, listed, matched and updated.
	ref := recordsTestCreate(t, tool, "note", map[string]any{"query": "inside"})
	if refs := recordsTestLookup(t, tool, map[string]any{"action": "list", "type": "note", "filter": []any{"inside"}}); !slices.Equal(refs, []string{ref}) {
		t.Fatalf("nested query value listed %v, want [%s]", refs, ref)
	}
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "update", "ref": ref, "data": map[string]any{"query": "changed"}}); meta == nil || !meta.OK {
		t.Fatalf("update with a nested query: out=%s meta=%+v", out, meta)
	}
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "get", "ref": ref}); meta == nil || !meta.OK || !strings.Contains(out, `"query":"changed"`) {
		t.Fatalf("get after update: out=%s meta=%+v", out, meta)
	}
}

func TestRecordsOmittedAndInvalidActionOrType(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, nil)
	settings := recordsTestSettings(store.root)
	recordsTestCreate(t, tool, "note", map[string]any{"title": "kept"})
	count := func() int {
		listed, err := store.List("note", nil, 100, "newest", nil, settings)
		if err != nil {
			t.Fatal(err)
		}
		return len(listed.Items)
	}
	before := count()

	// An explicit action or type that is empty, null or of another kind is never "absent".
	for _, raw := range []string{
		`{"action":""}`, `{"action":null}`, `{"action":5}`, `{"action":"nope"}`,
		`{"type":""}`, `{"type":null}`, `{"type":5}`, `{"action":"list","type":""}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "validation_failed" {
			t.Errorf("%s: out=%s meta=%+v, want validation_failed", raw, out, meta)
		}
	}
	// No action defaults its type, and nothing is written.
	for _, raw := range []string{
		`{"action":"create","data":{"title":"never"}}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "invalid_operation" {
			t.Errorf("%s: out=%s meta=%+v, want invalid_operation", raw, out, meta)
		}
	}
	// Only list needs no argument but a type; an absent action takes nothing but a cursor, so
	// data, ref, filter, limit or a lone type are refused and nothing is written.
	for _, raw := range []string{
		`{"data":{"title":"never"}}`, `{"type":"note","data":{"title":"never"}}`, `{"ref":"note/x"}`,
		`{"filter":["kept"]}`, `{"limit":4}`, `{"type":"note"}`, `{"cursor":"m_x","filter":[]}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "invalid_operation" {
			t.Errorf("%s: out=%s meta=%+v, want invalid_operation", raw, out, meta)
		}
	}
	// A list without a type is a schema refusal; a direct call, which skips the schema, is
	// refused by the handler.
	for _, raw := range []string{`{"action":"list"}`, `{"operation":"list"}`, `{"action":"list","cursor":"abc"}`} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "validation_failed" {
			t.Errorf("%s: out=%s meta=%+v, want validation_failed", raw, out, meta)
		}
	}
	for _, args := range []map[string]any{{"action": "list"}, {"action": "list", "cursor": "abc"}, {"action": "list", "filter": []any{"x"}}} {
		if res, err := tool.ExecuteResult(context.Background(), args, tools.ExecutionContext{}); err != nil || res.Meta.OK || res.Meta.Code != "invalid_operation" {
			t.Errorf("direct %v: res=%+v err=%v", args, res, err)
		}
	}
	// A direct call that carries an empty type is not an all-types list.
	if res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "list", "type": ""}, tools.ExecutionContext{}); err != nil || res.Meta.OK || res.Meta.Code != "invalid_operation" {
		t.Errorf("direct empty type: res=%+v err=%v", res, err)
	}
	// Malformed or empty argument text is a validation failure, not {}.
	for _, raw := range []string{``, `{`, `[]`, `null`, `"list"`} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "validation_failed" {
			t.Errorf("%q: out=%s meta=%+v, want validation_failed", raw, out, meta)
		}
	}
	if after := count(); after != before {
		t.Fatalf("a refused call wrote: %d records, want %d", after, before)
	}
}

// recordsTotalsTool builds a records tool over a fresh store whose settings tune can adjust.
func recordsTotalsTool(t *testing.T, tune func(*sessionfs.NativeRecordsSettings)) (tools.Tool, *RecordsStore, sessionfs.NativeRecordsSettings) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "records")
	store := NewRecordsStore(root)
	store.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	settings := recordsTestSettings(root)
	settings.MaxRecordsPerType, settings.MaxTotalRecords, settings.ListLimit, settings.MaxListLimit = 10, 30, 20, 20
	tune(&settings)
	tool, err := NewRecordsTool(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	return tool, store, settings
}

// The initial overview shows the same capped sample and, in its head, how many records each
// type really has: ten bug reports under a cap of three are three rows and a total of 10.
func TestRecordsOverviewTotalsCountEveryRecordOfTheType(t *testing.T) {
	tool, _, _ := recordsTotalsTool(t, func(*sessionfs.NativeRecordsSettings) {})
	var refs []string
	for index := 0; index < 10; index++ {
		refs = append(refs, recordsTestCreate(t, tool, "bug_report", map[string]any{"n": index}))
	}
	out, meta := callRecordsCatalogRaw(t, tool, `{}`)
	if meta == nil || !meta.OK {
		t.Fatalf("{}: out=%s meta=%+v", out, meta)
	}
	headLine, body, _ := strings.Cut(out, "\n")
	if headLine != `{"totals":{"bug_report":10}}` {
		t.Fatalf("overview head = %s, want only the total of 10", headLine)
	}
	if got, want := recordsTestRefs(body), []string{refs[9], refs[8], refs[7]}; !slices.Equal(got, want) {
		t.Fatalf("overview rows = %v, want the three newest %v", got, want)
	}
}

// Every permitted type is counted, a permitted type with no record is zero, and a type the
// policy does not permit is neither counted nor named. Only the initial call reports them.
func TestRecordsOverviewTotalsArePermittedAndInitialOnly(t *testing.T) {
	tool, store, settings := recordsTotalsTool(t, func(settings *sessionfs.NativeRecordsSettings) {
		settings.AllowedTypes = []string{"note", "plan", "absent"}
		settings.DefaultListPerType, settings.ListLimit = 1, 1
	})
	for index := 0; index < 4; index++ {
		recordsTestCreate(t, tool, "note", map[string]any{"n": index})
	}
	planRef := recordsTestCreate(t, tool, "plan", map[string]any{"n": 0})
	recordsTestCreate(t, tool, "plan", map[string]any{"n": 1})
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "delete", "ref": planRef}); meta == nil || !meta.OK {
		t.Fatalf("delete: out=%s meta=%+v", out, meta)
	}
	outside := settings
	outside.AllowedTypes = nil
	if _, err := store.Create("secret", map[string]any{"n": 0}, outside); err != nil {
		t.Fatal(err)
	}

	out, meta := callRecordsCatalogRaw(t, tool, `{}`)
	if meta == nil || !meta.OK || strings.Contains(out, "secret") {
		t.Fatalf("{}: out=%s meta=%+v", out, meta)
	}
	head, _ := parseRecordsV2Output(t, out)
	totals, _ := json.Marshal(head["totals"])
	if string(totals) != `{"absent":0,"note":4,"plan":1}` {
		t.Fatalf("totals = %s, want absent 0, note 4, plan 1\n%s", totals, out)
	}
	if _, omitted := head["totals_omitted"]; omitted {
		t.Fatalf("a fitting map omitted counts: %s", out)
	}
	next, _ := head["next"].(map[string]any)
	if len(next) != 1 {
		t.Fatalf("initial overview next = %v, want only its cursor", head["next"])
	}
	// A resumed page and a typed list keep their heads: no totals.
	for _, args := range []map[string]any{next, {"action": "list", "type": "note"}} {
		out, meta := callRecordsCatalog(t, tool, args)
		if meta == nil || !meta.OK || strings.Contains(out, "totals") {
			t.Fatalf("%v: out=%s meta=%+v, want no totals", args, out, meta)
		}
	}
	// A permitted type whose directory is empty is zero, never omitted.
	empty, emptyStore, _ := recordsTotalsTool(t, func(*sessionfs.NativeRecordsSettings) {})
	if err := os.MkdirAll(filepath.Join(emptyStore.root, "plan"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, _ := callRecordsCatalogRaw(t, empty, `{}`); out != "{\"totals\":{\"plan\":0}}\n" {
		t.Fatalf("empty directory overview = %q, want plan 0", out)
	}
}

// Unknown keys, the removed query included, never prevent the initial overview: a call left
// with no argument gets the same rows and totals and names what it ignored. A call that keeps
// an argument is still refused.
func TestRecordsOverviewIgnoresUnknownOnlyArguments(t *testing.T) {
	tool, store, settings := recordsTotalsTool(t, func(*sessionfs.NativeRecordsSettings) {})
	recordsTestCreate(t, tool, "note", map[string]any{"title": "needle"})
	plain, meta := callRecordsCatalogRaw(t, tool, `{}`)
	if meta == nil || !meta.OK {
		t.Fatalf("{}: out=%s meta=%+v", plain, meta)
	}
	plainHead, plainBody := parseRecordsV2Output(t, plain)
	for raw, ignored := range map[string]string{
		`{"query":"needle"}`: `["query"]`, `{"query":null}`: `["query"]`, `{"query":""}`: `["query"]`,
		`{"bogus":1}`: `["bogus"]`, `{"query":["x"],"bogus":{}}`: `["bogus","query"]`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || !meta.OK {
			t.Errorf("%s: out=%s meta=%+v, want the overview", raw, out, meta)
			continue
		}
		head, body := parseRecordsV2Output(t, out)
		got, _ := json.Marshal(head["ignored"])
		if body != plainBody || !reflect.DeepEqual(head["totals"], plainHead["totals"]) || string(got) != ignored {
			t.Errorf("%s: out=%s, want the {} overview %s ignoring %s", raw, out, plain, ignored)
		}
	}
	before, err := store.List("note", nil, 100, "newest", nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"cursor":"m_x","query":"x"}`, `{"type":"note","query":"x"}`, `{"action":"list","type":"note","query":"x"}`,
		`{"action":"create","type":"note","data":{"title":"never written"},"query":"x"}`,
	} {
		if out, meta := callRecordsCatalogRaw(t, tool, raw); meta == nil || meta.OK || meta.Code != "invalid_query" {
			t.Errorf("%s: out=%s meta=%+v, want invalid_query", raw, out, meta)
		}
	}
	// A direct call that still holds query is refused as before.
	if res, err := tool.ExecuteResult(context.Background(), map[string]any{"query": "x"}, tools.ExecutionContext{}); err != nil || res.Meta.Code != "invalid_query" {
		t.Errorf("direct query: res=%+v err=%v", res, err)
	}
	if after, err := store.List("note", nil, 100, "newest", nil, settings); err != nil || len(after.Items) != len(before.Items) {
		t.Fatalf("a refused call wrote: %v %v", after.Items, err)
	}
}

// When the whole map would not fit the list byte budget, the head keeps the exact count of
// every type the page shows and says how many other types were left out, never cutting rows.
func TestRecordsOverviewTotalsOverTheByteBudget(t *testing.T) {
	var many []string
	for index := 0; index < 10; index++ {
		many = append(many, fmt.Sprintf("t%02d_%s", index, strings.Repeat("x", 56)))
	}
	allowed := append([]string{"note"}, many...)
	full := map[string]int64{"note": 1}
	for _, name := range many {
		full[name] = 0
	}
	fullJSON, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		maxBytes int64
		records  bool
		want     string
	}{
		{"fits exactly", int64(len(fullJSON)), true, `{"totals":` + string(fullJSON) + `}`},
		{"one byte over", int64(len(fullJSON)) - 1, true, `{"totals":{"note":1},"totals_omitted":10}`},
		{"no row shown", int64(len(fullJSON)) - 1, false, `{"totals_omitted":11}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool, _, _ := recordsTotalsTool(t, func(settings *sessionfs.NativeRecordsSettings) {
				settings.AllowedTypes = allowed
				settings.MaxListBytes = tc.maxBytes
			})
			var refs []string
			if tc.records {
				refs = append(refs, recordsTestCreate(t, tool, "note", map[string]any{"n": 1}))
			}
			out, meta := callRecordsCatalogRaw(t, tool, `{}`)
			if meta == nil || !meta.OK {
				t.Fatalf("{}: out=%s meta=%+v", out, meta)
			}
			headLine, body, _ := strings.Cut(out, "\n")
			if headLine != tc.want || !slices.Equal(recordsTestRefs(body), refs) {
				t.Fatalf("head = %s rows = %v, want %s and %v", headLine, recordsTestRefs(body), tc.want, refs)
			}
		})
	}
}

func TestRecordsFilterOperators(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	open := recordsTestCreate(t, tool, "note", map[string]any{"title": "Release", "state": "open"})
	stale := recordsTestCreate(t, tool, "note", map[string]any{"title": "Release old", "state": "stale"})
	closed := recordsTestCreate(t, tool, "note", map[string]any{"title": "Ship", "state": "closed", "tags": []any{"log"}})
	for _, tc := range []struct {
		name   string
		filter []any
		want   []string
	}{
		{"OR", []any{"stale", "closed"}, []string{stale, closed}},
		{"AND", []any{"release&open"}, []string{open}},
		{"NOT", []any{"!open"}, []string{stale, closed}},
		{"AND NOT", []any{"release&!stale"}, []string{open}},
		{"AND binds tighter than OR", []any{"release&!stale", "ship&closed"}, []string{open, closed}},
		{"NOT glob", []any{"!rel*"}, []string{closed}},
		{"escaped ampersand matches nothing here", []any{`release\&open`}, nil},
	} {
		got := recordsTestLookup(t, tool, map[string]any{"action": "list", "type": "note", "filter": tc.filter})
		want := slices.Clone(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s %v: got %v, want %v", tc.name, tc.filter, got, want)
		}
	}
	// A syntax error is refused like a blank element, never read as unrestricted.
	for _, filter := range []any{"&", "a&", "!", "a&&b"} {
		out, meta := callRecordsCatalog(t, tool, map[string]any{"action": "list", "type": "note", "filter": []any{filter}})
		head := v2HeadOf(t, out)
		if meta == nil || meta.OK || head["error"] != "records_storage_error" || !strings.Contains(fmt.Sprint(head["msg"]), "records filter is invalid") {
			t.Errorf("filter %v: out=%s meta=%+v", filter, out, meta)
		}
	}
}
