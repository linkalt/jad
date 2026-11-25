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
