package native

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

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

func TestRecordsSchemaAcceptsDefaultAndFilterCalls(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	for _, raw := range []string{
		`{}`, `{"filter":["open"]}`, `{"filter":[]}`, `{"action":"list"}`, `{"type":"note"}`,
		`{"type":"note","filter":["a","b?"],"limit":3,"order":"oldest"}`,
		`{"action":"list","cursor":"abc"}`,
		`{"action":"create","type":"note","data":{"query":"nested"}}`,
		`{"action":"get","ref":"note/x"}`,
	} {
		if issues, err := tool.Validator.Validate([]byte(raw)); err != nil || len(issues) != 0 {
			t.Errorf("%s: issues=%v err=%v, want accepted", raw, issues, err)
		}
	}
	for _, raw := range []string{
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

func TestRecordsNormalizeDefaultsOnlyAnAbsentAction(t *testing.T) {
	for _, tc := range []struct {
		in   map[string]any
		want any
	}{
		{map[string]any{}, "list"},
		{map[string]any{"filter": []any{"x"}}, "list"},
		{map[string]any{"op": "GET", "ref": "note/1"}, "get"},
		{map[string]any{"operation": " List "}, "list"},
		{map[string]any{"operation": "SEARCH"}, "search"},
		{map[string]any{"action": ""}, ""},
		{map[string]any{"action": nil}, nil},
		{map[string]any{"action": float64(3)}, float64(3)},
	} {
		got := normalizeRecordsArguments(tc.in)["action"]
		if got != tc.want {
			t.Errorf("normalize %v: action = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestRecordsDefaultListScansEveryAllowedType(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, []string{"note", "plan"})
	outside := recordsTestSettings(store.root)
	noteRef := recordsTestCreate(t, tool, "note", map[string]any{"title": "alpha note"})
	planRef := recordsTestCreate(t, tool, "plan", map[string]any{"title": "beta plan"})
	if _, err := store.Create("secret", map[string]any{"title": "alpha secret"}, outside); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{`{}`, `{"action":"list"}`, `{"operation":"list"}`, `{"op":"LIST"}`, `{"filter":[]}`, `{"limit":4}`} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || !meta.OK {
			t.Fatalf("%s: out=%s meta=%+v", raw, out, meta)
		}
		_, body := parseRecordsV2Output(t, out)
		refs := recordsTestRefs(body)
		slices.Sort(refs)
		if want := []string{noteRef, planRef}; !slices.Equal(refs, want) {
			t.Fatalf("%s listed %v, want %v (the secret type is not allowed)\n%s", raw, refs, want, out)
		}
	}
	// Filter-only: no action, no type.
	if refs := recordsTestLookup(t, tool, map[string]any{"filter": []any{"ALPHA"}}); !slices.Equal(refs, []string{noteRef}) {
		t.Fatalf("filter-only listed %v, want [%s]", refs, noteRef)
	}
	// A typed list stays in its type and a no-match is a well formed empty result.
	if refs := recordsTestLookup(t, tool, map[string]any{"type": "plan", "filter": []any{"alpha"}}); len(refs) != 0 {
		t.Fatalf("typed no-match listed %v", refs)
	}
	if out, _ := callRecordsCatalogRaw(t, tool, `{"filter":["zzz"]}`); out != "{}\n" {
		t.Fatalf("no-match output = %q, want an empty head", out)
	}
	if out, _ := callRecordsCatalogRaw(t, tool, `{"type":"plan"}`); !strings.Contains(out, planRef) || strings.Contains(out, noteRef) {
		t.Fatalf("typed list output = %s", out)
	}
	// A type outside the policy is still refused, and so is the empty list of a fresh store.
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"type": "secret"}); meta == nil || meta.OK || meta.Code != "records_storage_error" {
		t.Fatalf("disallowed type: out=%s meta=%+v", out, meta)
	}
	empty, _, _ := newRecordsResultTestTool(t, nil)
	if out, meta := callRecordsCatalogRaw(t, empty, `{}`); meta == nil || !meta.OK || out != "{}\n" {
		t.Fatalf("empty store {} = %q meta=%+v", out, meta)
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
		{"and across elements", []any{"release", "open"}, []string{seventeen, seven}},
		{"whole value glob", []any{"release-??", "open"}, []string{seventeen}},
		{"glob must match a whole value", []any{"lease*"}, nil},
		{"star spans the value", []any{"*lease-1*"}, []string{seventeen}},
		{"numbers match as text", []any{"17"}, []string{seventeen, plan}},
		{"a key alone matches", []any{"status"}, []string{plan, closed}},
		{"key and value", []any{"status", "open"}, []string{plan}},
		{"value order is not a role", []any{"open", "status"}, []string{plan}},
		{"same key with another value", []any{"status", "closed"}, []string{closed}},
		{"same value under another key", []any{"state", "open"}, []string{seventeen, seven}},
		{"key glob ignoring case and a value", []any{"STATU*", "open"}, []string{plan}},
		{"key glob must cover the whole key", []any{"tat*", "open"}, nil},
		{"a key every record has", []any{"title"}, []string{seventeen, seven, plan, closed}},
		{"values of any type in the scope", []any{"open"}, []string{seventeen, seven, plan}},
		{"no match", []any{"nothing-like-this"}, nil},
		{"empty array is unrestricted", []any{}, []string{seventeen, seven, plan, closed}},
	} {
		got := recordsTestLookup(t, tool, map[string]any{"filter": tc.filter, "limit": 5})
		want := slices.Clone(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s %v: got %v, want %v", tc.name, tc.filter, got, want)
		}
	}
	// The key example through an explicit list, a typed list and a filter-only call.
	for _, args := range []map[string]any{
		{"action": "list", "filter": []any{"status", "open"}},
		{"action": "list", "type": "plan", "filter": []any{"status", "open"}},
		{"filter": []any{"status", "open"}},
		{"operation": "list", "type": "plan", "filter": []any{"STATUS", "OPEN"}},
	} {
		if got := recordsTestLookup(t, tool, args); !slices.Equal(got, []string{plan}) {
			t.Errorf("key and value %v: got %v, want [%s]", args, got, plan)
		}
	}
	if got := recordsTestLookup(t, tool, map[string]any{"type": "note", "filter": []any{"status", "open"}}); len(got) != 0 {
		t.Errorf("typed to note: got %v, want none", got)
	}
	// A blank element is an error, never an unrestricted list.
	if out, meta := callRecordsCatalog(t, tool, map[string]any{"filter": []any{"  "}}); meta == nil || meta.OK || v2HeadOf(t, out)["error"] == nil {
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
		res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "list", "filter": filter}, tools.ExecutionContext{})
		if err != nil || res.Meta.OK || res.Meta.Code != "invalid_list" {
			t.Errorf("direct filter %#v: res=%+v err=%v", filter, res, err)
		}
	}
}

func TestRecordsFilteredNextRoundTripsUnchanged(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	var open, openNotes []string
	for _, name := range []string{"one", "two", "three"} {
		ref := recordsTestCreate(t, tool, "note", map[string]any{"name": name, "state": "open"})
		open = append(open, ref)
		openNotes = append(openNotes, ref)
		open = append(open, recordsTestCreate(t, tool, "plan", map[string]any{"name": name, "state": "open"}))
	}
	// The filter below needs a key like stat* and the value open: this one has the value
	// under another key, and these have the key without the value.
	recordsTestCreate(t, tool, "note", map[string]any{"name": "nostate", "mode": "open"})
	recordsTestCreate(t, tool, "note", map[string]any{"name": "closed", "state": "done"})
	filter := []any{"stat*", "OPEN"}

	// Every type: the nexts name no type, no filter and no query, and the scope and the
	// pattern survive every page.
	refs, nexts := recordsTestPages(t, tool, map[string]any{"filter": filter})
	got := slices.Clone(refs)
	slices.Sort(got)
	want := slices.Clone(open)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(slices.Compact(got)) != len(got) {
		t.Fatalf("all-types pages gave %v, want %v", refs, want)
	}
	if len(nexts) < 2 {
		t.Fatalf("expected several pages, got %d nexts", len(nexts))
	}
	for _, next := range nexts {
		if next["action"] != "list" || next["cursor"] == "" {
			t.Fatalf("next = %v", next)
		}
		for _, key := range []string{"type", "filter", "query", "operation", "limit"} {
			if _, has := next[key]; has {
				t.Fatalf("all-types next carries %q: %v", key, next)
			}
		}
	}

	// One type: the next names the type and an explicit limit, and stays in the type.
	refs, nexts = recordsTestPages(t, tool, map[string]any{"type": "note", "filter": filter, "limit": 2})
	got = slices.Clone(refs)
	slices.Sort(got)
	want = slices.Clone(openNotes)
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

	// The retained scope cannot be changed by the next call.
	_, allNexts := recordsTestPages(t, tool, map[string]any{"filter": filter})
	scoped := map[string]any{"type": "note"}
	for key, value := range allNexts[0] {
		scoped[key] = value
	}
	if out, meta := callRecordsCatalog(t, tool, scoped); meta == nil || meta.OK {
		t.Fatalf("an all-types cursor continued a typed list: %s", out)
	}
	untyped := map[string]any{}
	for key, value := range nexts[0] {
		if key != "type" {
			untyped[key] = value
		}
	}
	if out, meta := callRecordsCatalog(t, tool, untyped); meta == nil || meta.OK {
		t.Fatalf("a typed cursor continued an all-types list: %s", out)
	}
	// An explicit different filter cannot continue another filter's cursor, even an empty one.
	changed := map[string]any{"filter": []any{}}
	for key, value := range allNexts[0] {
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
		`{"query":"needle"}`, `{"query":null}`, `{"query":""}`, `{"type":"note","query":"x"}`,
		`{"action":"list","type":"note","query":["x"]}`, `{"action":"list","filter":["needle"],"query":"needle"}`,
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
	if refs := recordsTestLookup(t, tool, map[string]any{"filter": []any{"inside"}}); !slices.Equal(refs, []string{ref}) {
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
	// Only list may omit the type; no other action defaults it, and nothing is written.
	for _, raw := range []string{
		`{"action":"create","data":{"title":"never"}}`,
	} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "invalid_operation" {
			t.Errorf("%s: out=%s meta=%+v, want invalid_operation", raw, out, meta)
		}
	}
	// An absent action is list: data or ref belong to other actions and are refused.
	for _, raw := range []string{`{"data":{"title":"never"}}`, `{"type":"note","data":{"title":"never"}}`, `{"ref":"note/x"}`} {
		out, meta := callRecordsCatalogRaw(t, tool, raw)
		if meta == nil || meta.OK || meta.Code != "invalid_list" {
			t.Errorf("%s: out=%s meta=%+v, want invalid_list", raw, out, meta)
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
