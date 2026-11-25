package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

type filterHasDispatcher map[string]bool

func (d filterHasDispatcher) Has(name string) bool { return d[name] }
func (d filterHasDispatcher) ExecuteFunctionCall(context.Context, json.RawMessage, tools.ExecutionContext) (json.RawMessage, error) {
	panic("a filter must not dispatch")
}

func filterEntry(id, name, description string) tools.LazyEntry {
	return tools.LazyEntry{
		Tool:    tools.Tool{Definition: tools.Definition{ID: id, Source: "mcp", Name: name, Description: description, InputSchema: json.RawMessage(`{ "type": "object" }`)}},
		Summary: "summary",
	}
}

func filterFixture() []tools.LazyEntry {
	return []tools.LazyEntry{
		filterEntry("mcp:b:search", "search", "Search the Web.\nSecond line mentions zebra."),
		filterEntry("mcp:a:search", "search", "Search notes."),
		filterEntry("mcp:docs:fetch", "fetch", "Fetch a page."),
		filterEntry("mcp:docs:Ünï", "ünï?", "Unicode."),
	}
}

func filterNames(text string) []string {
	var ids []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "id: ") {
			ids = append(ids, strings.TrimPrefix(line, "id: "))
		}
	}
	return ids
}

func TestDescribeFilteredLazyTools(t *testing.T) {
	for name, tc := range map[string]struct {
		patterns []string
		want     []string
	}{
		"case and trim":             {[]string{"  FETCH\t"}, []string{"mcp:docs:fetch"}},
		"substring on description":  {[]string{"notes"}, []string{"mcp:a:search"}},
		"anchored star name":        {[]string{"fet*"}, []string{"mcp:docs:fetch"}},
		"star not unanchored":       {[]string{"etch*"}, nil},
		"question one rune":         {[]string{"fetc?"}, []string{"mcp:docs:fetch"}},
		"question too short":        {[]string{"fetc??"}, nil},
		"rune question":             {[]string{"ü???"}, []string{"mcp:docs:Ünï"}},
		"rune question too short":   {[]string{"ü??"}, nil},
		"unicode name":              {[]string{"ünï?"}, []string{"mcp:docs:Ünï"}},
		"whole description star":    {[]string{"search the web.*zebra*"}, []string{"mcp:b:search"}},
		"later description line":    {[]string{"zebra"}, []string{"mcp:b:search"}},
		"id is not matched":         {[]string{"mcp:docs"}, nil},
		"schema is not matched":     {[]string{"object"}, nil},
		"summary is not matched":    {[]string{"summary"}, nil},
		"AND on one entry":          {[]string{"search", "web"}, []string{"mcp:b:search"}},
		"AND not across entries":    {[]string{"notes", "fetch"}, nil},
		"order by name then id":     {[]string{"e"}, []string{"mcp:docs:fetch", "mcp:a:search", "mcp:b:search", "mcp:docs:Ünï"}},
		"no match is not a listing": {[]string{"nothing"}, nil},
	} {
		res := describeFilteredLazyTools(filterFixture(), tc.patterns, 16, nil)
		if !res.Meta.OK {
			t.Errorf("%s: not OK: %+v", name, res)
			continue
		}
		got := filterNames(res.Body)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: ids = %v, want %v", name, got, tc.want)
		}
	}
}

func TestDescribeFilteredLazyToolsDescribesEachToolOnceInFull(t *testing.T) {
	res := describeFilteredLazyTools(filterFixture(), []string{"search", "web"}, 16, nil)
	want := "name: search\nid: mcp:b:search\ndescription: Search the Web.\nSecond line mentions zebra.\ninputSchema: {\"type\":\"object\"}"
	if res.Body != want {
		t.Fatalf("body = %q, want %q", res.Body, want)
	}
}

func TestDescribeFilteredLazyToolsOnlyCountsAndMatchesVisibleTools(t *testing.T) {
	dispatcher := filterHasDispatcher{"search": true}
	res := describeFilteredLazyTools(filterFixture(), []string{"e"}, 2, dispatcher)
	if !res.Meta.OK || strings.Join(filterNames(res.Body), ",") != "mcp:a:search,mcp:b:search" {
		t.Fatalf("visible-only at the cap: %+v", res)
	}
	if hidden := describeFilteredLazyTools(filterFixture(), []string{"fetch"}, 2, dispatcher); !hidden.Meta.OK || hidden.Body != "" {
		t.Fatalf("a hidden tool matched: %+v", hidden)
	}
	// Hidden tools that would exceed the cap do not count, and do not match.
	if all := describeFilteredLazyTools(filterFixture(), []string{"e"}, 2, nil); all.Meta.OK {
		t.Fatalf("four visible tools at cap 2 = %+v, want refusal", all)
	}
}

func TestDescribeFilteredLazyToolsRefusesOverTheCapWithoutPartialOutput(t *testing.T) {
	res := describeFilteredLazyTools(filterFixture(), []string{"e"}, 3, nil)
	if res.Meta.OK || res.Meta.Status != tools.StatusError || res.Body != "" || res.Msg != "matched 4, limit 3" {
		t.Fatalf("over the cap = %+v", res)
	}
	if at := describeFilteredLazyTools(filterFixture(), []string{"e"}, 4, nil); !at.Meta.OK || len(filterNames(at.Body)) != 4 {
		t.Fatalf("at the cap = %+v", at)
	}
}

func TestDescribeFilteredLazyToolsNoMatchIsEmptySuccess(t *testing.T) {
	res := describeFilteredLazyTools(filterFixture(), []string{"nothing"}, 16, nil)
	if !res.Meta.OK || res.Body != "" {
		t.Fatalf("no match = %+v", res)
	}
	if none := describeFilteredLazyTools(nil, []string{"x"}, 16, nil); !none.Meta.OK || none.Body != "" {
		t.Fatalf("no entries = %+v", none)
	}
}

func listLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func TestListFilteredLazyTools(t *testing.T) {
	for name, tc := range map[string]struct {
		patterns []string
		want     []string
	}{
		"case and trim":            {[]string{"  FETCH\t"}, []string{"fetch — summary"}},
		"substring on description": {[]string{"notes"}, []string{"search — summary"}},
		"anchored star name":       {[]string{"fet*"}, []string{"fetch — summary"}},
		"star not unanchored":      {[]string{"etch*"}, nil},
		"question one rune":        {[]string{"fetc?"}, []string{"fetch — summary"}},
		"question too short":       {[]string{"fetc??"}, nil},
		"later description line":   {[]string{"zebra"}, []string{"search — summary"}},
		"id is not matched":        {[]string{"mcp:docs"}, nil},
		"AND on one entry":         {[]string{"search", "web"}, []string{"search — summary"}},
		"AND not across entries":   {[]string{"notes", "fetch"}, nil},
		"sorted":                   {[]string{"e"}, []string{"fetch — summary", "search — summary", "search — summary", "ünï? — summary"}},
		"no match":                 {[]string{"nothing"}, nil},
	} {
		res := listFilteredLazyTools(filterFixture(), tc.patterns, nil)
		if !res.Meta.OK {
			t.Errorf("%s: not OK: %+v", name, res)
			continue
		}
		if got := listLines(res.Body); strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: lines = %q, want %q", name, got, tc.want)
		}
	}
}

func TestListFilteredLazyToolsListsNoDefinition(t *testing.T) {
	res := listFilteredLazyTools(filterFixture(), []string{"search", "web"}, nil)
	if res.Body != "search — summary" {
		t.Fatalf("body = %q", res.Body)
	}
	for _, leaked := range []string{"id:", "inputSchema", "Second line", "mcp:", "object"} {
		if strings.Contains(res.Body, leaked) {
			t.Errorf("body %q contains %q", res.Body, leaked)
		}
	}
}

func TestListFilteredLazyToolsOnlyMatchesVisibleToolsAndIsNotCapped(t *testing.T) {
	dispatcher := filterHasDispatcher{"search": true}
	res := listFilteredLazyTools(filterFixture(), []string{"e"}, dispatcher)
	if !res.Meta.OK || res.Body != "search — summary\nsearch — summary" {
		t.Fatalf("visible only: %+v", res)
	}
	if hidden := listFilteredLazyTools(filterFixture(), []string{"fetch"}, dispatcher); !hidden.Meta.OK || hidden.Body != "" {
		t.Fatalf("a hidden tool was listed: %+v", hidden)
	}
	var many []tools.LazyEntry
	for i := 0; i < 150; i++ {
		many = append(many, filterEntry("mcp:s:t"+strings.Repeat("x", i), "t"+strings.Repeat("x", i), "d"))
	}
	if all := listFilteredLazyTools(many, []string{"t*"}, nil); !all.Meta.OK || len(listLines(all.Body)) != 150 {
		t.Fatalf("a long listing was cut: ok=%v lines=%d", all.Meta.OK, len(listLines(all.Body)))
	}
}

func TestListFilteredLazyToolsNoMatchIsEmptySuccess(t *testing.T) {
	if res := listFilteredLazyTools(filterFixture(), []string{"nothing"}, nil); !res.Meta.OK || res.Body != "" {
		t.Fatalf("no match = %+v", res)
	}
	if none := listFilteredLazyTools(nil, []string{"x"}, nil); !none.Meta.OK || none.Body != "" {
		t.Fatalf("no entries = %+v", none)
	}
}

func namedFixture() []tools.LazyEntry {
	return []tools.LazyEntry{
		filterEntry("mcp:betterwright:click", "mcp_betterwright_click_a1b2c3d4e5", "Click."),
		filterEntry("mcp:betterwright:type", "mcp_betterwright_type_0123456789", "Type."),
		filterEntry("mcp:other:click", "mcp_other_click_ffffffffff", "Other click."),
		filterEntry("read", "read", "Read."),
		filterEntry("read_file", "read_file", "Read a file."),
		filterEntry("betterwright:fake", "plain_fake", "Not an MCP id."),
		filterEntry("mcp:docs:Ünï", "ünï?", "Unicode."),
	}
}

func namedIDs(patterns []string, loadMax int, dispatcher tools.Dispatcher) ([]string, tools.Result) {
	res := describeNamedLazyTools(namedFixture(), patterns, loadMax, dispatcher)
	return filterNames(res.Body), res
}

func TestDescribeNamedLazyTools(t *testing.T) {
	for name, tc := range map[string]struct {
		patterns []string
		want     []string
	}{
		"server glob on server:tool":    {[]string{"betterwright*"}, []string{"mcp:betterwright:click", "mcp:betterwright:type"}},
		"server tool exact":             {[]string{"betterwright:click"}, []string{"mcp:betterwright:click"}},
		"full mcp id":                   {[]string{"mcp:betterwright:*"}, []string{"mcp:betterwright:click", "mcp:betterwright:type"}},
		"provider name glob":            {[]string{"mcp_betterwright_*"}, []string{"mcp:betterwright:click", "mcp:betterwright:type"}},
		"tool name across servers":      {[]string{"*:click"}, []string{"mcp:betterwright:click", "mcp:other:click"}},
		"plain is exact not substring":  {[]string{"read"}, []string{"read"}},
		"plain prefix is not a match":   {[]string{"betterwright"}, nil},
		"non mcp id prefix not matched": {[]string{"betterwright:fake"}, nil},
		"non mcp id prefix by name":     {[]string{"plain_fake"}, []string{"betterwright:fake"}},
		"description is not matched":    {[]string{"*Other click*"}, nil},
		"union of patterns":             {[]string{"read", "betterwright:type"}, []string{"mcp:betterwright:type", "read"}},
		"case and trim":                 {[]string{"  BETTERWRIGHT*\t"}, []string{"mcp:betterwright:click", "mcp:betterwright:type"}},
		"question one rune":             {[]string{"rea?"}, []string{"read"}},
		"question too short":            {[]string{"rea?????????"}, nil},
		"rune question":                 {[]string{"ü???"}, []string{"mcp:docs:Ünï"}},
		"unicode name":                  {[]string{"ünï?"}, []string{"mcp:docs:Ünï"}},
		"sorted by name then id":        {[]string{"*"}, []string{"mcp:betterwright:click", "mcp:betterwright:type", "mcp:other:click", "betterwright:fake", "read", "read_file", "mcp:docs:Ünï"}},
		"no match":                      {[]string{"nothing*"}, nil},
	} {
		got, res := namedIDs(tc.patterns, 16, nil)
		if !res.Meta.OK {
			t.Errorf("%s: not OK: %+v", name, res)
			continue
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: ids = %v, want %v", name, got, tc.want)
		}
	}
}

func TestDescribeNamedLazyToolsDescribesEachToolOnceInFull(t *testing.T) {
	_, res := namedIDs([]string{"betterwright:click", "mcp_betterwright_click_*", "mcp:betterwright:click"}, 1, nil)
	want := "name: mcp_betterwright_click_a1b2c3d4e5\nid: mcp:betterwright:click\ndescription: Click.\ninputSchema: {\"type\":\"object\"}"
	if !res.Meta.OK || res.Body != want {
		t.Fatalf("overlapping patterns at cap 1 = %+v, want %q", res, want)
	}
}

func TestDescribeNamedLazyToolsOnlyCountsAndMatchesVisibleTools(t *testing.T) {
	dispatcher := filterHasDispatcher{"read": true, "mcp_betterwright_click_a1b2c3d4e5": true}
	got, res := namedIDs([]string{"*"}, 2, dispatcher)
	if !res.Meta.OK || strings.Join(got, ",") != "mcp:betterwright:click,read" {
		t.Fatalf("visible only at the cap: %v %+v", got, res)
	}
	if hidden := describeNamedLazyTools(namedFixture(), []string{"betterwright:type"}, 2, dispatcher); !hidden.Meta.OK || hidden.Body != "" {
		t.Fatalf("a hidden tool matched: %+v", hidden)
	}
}

func TestDescribeNamedLazyToolsRefusesOverTheCapWithoutPartialOutput(t *testing.T) {
	_, res := namedIDs([]string{"betterwright*", "read*"}, 3, nil)
	if res.Meta.OK || res.Meta.Status != tools.StatusError || res.Body != "" || res.Msg != "matched 4, limit 3" {
		t.Fatalf("over the cap = %+v", res)
	}
	if got, at := namedIDs([]string{"betterwright*", "read*"}, 4, nil); !at.Meta.OK || len(got) != 4 {
		t.Fatalf("at the cap = %+v", at)
	}
}

func TestDescribeNamedLazyToolsNoMatchIsEmptySuccess(t *testing.T) {
	if _, res := namedIDs([]string{"nothing"}, 16, nil); !res.Meta.OK || res.Body != "" {
		t.Fatalf("no match = %+v", res)
	}
	if none := describeNamedLazyTools(nil, []string{"x"}, 16, nil); !none.Meta.OK || none.Body != "" {
		t.Fatalf("no entries = %+v", none)
	}
}

func TestDescribeNamedLazyToolsCountsAToolOnceWhateverItsEntries(t *testing.T) {
	entries := append(namedFixture(), namedFixture()[0])
	res := describeNamedLazyTools(entries, []string{"betterwright:click"}, 1, nil)
	if !res.Meta.OK || len(filterNames(res.Body)) != 1 {
		t.Fatalf("a repeated entry = %+v", res)
	}
}
