package catalog

import (
	"slices"
	"strings"
	"testing"
)

func globFixture() *Catalog {
	return newCatalog("toolset", []Entry{
		{Category: "jad", Name: "a"}, {Category: "jad", Name: "ab"}, {Category: "jad", Name: "b1"},
		{Category: "other", Name: "a"}, {Category: "other", Name: "x-1"}, {Category: "jadx", Name: "a"},
	})
}

func matchIDs(entries []Entry) []string {
	ids := make([]string, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID()
	}
	return ids
}

func TestIsPattern(t *testing.T) {
	for ref, want := range map[string]bool{
		"jad/x": false, "global:jad/x": false, "": false, "jad/*": true, "*/*": true, "jad/x?": true,
		"jad/[ab]": true, "workspace:j*/x": true,
	} {
		if got := IsPattern(ref); got != want {
			t.Errorf("IsPattern(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestMatchSelectsInCatalogOrder(t *testing.T) {
	c := globFixture()
	for pattern, want := range map[string][]string{
		"jad/*":      {"jad/a", "jad/ab", "jad/b1"},
		"*/a":        {"jad/a", "jadx/a", "other/a"},
		"jad*/a":     {"jad/a", "jadx/a"},
		"*/*":        {"jad/a", "jad/ab", "jad/b1", "jadx/a", "other/a", "other/x-1"},
		"jad/?":      {"jad/a"},
		"jad/??":     {"jad/ab", "jad/b1"},
		"jad/[ab]*":  {"jad/a", "jad/ab", "jad/b1"},
		"jad/[b]*":   {"jad/b1"},
		"jad/[^a]*":  {"jad/b1"},
		"jad/[a-b]?": {"jad/ab", "jad/b1"},
		"other/x-?":  {"other/x-1"},
		"o*/x*":      {"other/x-1"},
		"jad/a*":     {"jad/a", "jad/ab"},
		"jad/ab":     {"jad/ab"}, // a literal still selects itself
	} {
		found, err := c.Match(pattern)
		if err != nil || !slices.Equal(matchIDs(found), want) {
			t.Errorf("Match(%q) = %v, %v; want %v", pattern, matchIDs(found), err, want)
		}
	}
}

// '*' and '?' never cross the '/', and a class cannot straddle it.
func TestMatchStarDoesNotCrossTheSlash(t *testing.T) {
	c := globFixture()
	for _, pattern := range []string{"j*", "*", "jad*", "jad/a/*", "*/*/*", "jad[/]a", "jad?a", "jad[^x]a"} {
		if found, err := c.Match(pattern); err == nil {
			t.Errorf("Match(%q) = %v, want an error", pattern, matchIDs(found))
		}
	}
	if _, err := c.Match("jad/*"); err != nil {
		t.Fatal(err)
	}
}

func TestMatchErrors(t *testing.T) {
	c := globFixture()
	for pattern, want := range map[string]string{
		"jad*":                   "must be written <category>/<name> with one '/'",
		"*/*/a":                  "with one '/'",
		"jad/a/*":                "with one '/'",
		"jad/[":                  "malformed",
		"[/a":                    "malformed",
		"jad/[a":                 "malformed",
		"jad/[]":                 "malformed",
		"jad/a\\":                "malformed",
		"jad/*[":                 "malformed",
		"jad/zz*":                `toolset pattern "jad/zz*" matches nothing here (available: jad/a, jad/ab, jad/b1, jadx/a, other/a, other/x-1)`,
		"nothing/*":              "matches nothing here",
		"other:jad/*":            "write a category as its bare name",
		"global:jad/*":           "matches nothing here", // no scopes in a catalog of one folder
		"global:workspace:jad/*": "only one scope prefix may be given",
	} {
		found, err := c.Match(pattern)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Match(%q) = %v, %v; want error containing %q", pattern, matchIDs(found), err, want)
		}
	}
	if _, err := newCatalog("toolset", nil).Match("jad/*"); err == nil || !strings.Contains(err.Error(), "(available: none)") {
		t.Fatalf("empty catalog = %v", err)
	}
}

func TestMatchScopes(t *testing.T) {
	merged := scopedFixture() // openai/default is in both scopes; openai/mini is global, local/llama workspace
	for pattern, want := range map[string][]string{
		"local/*":         {"local/llama"},
		"openai/m*":       {"openai/mini"},
		"global:openai/*": {"openai/default", "openai/mini"},
		"workspace:*/*":   {"local/llama", "openai/default"},
		"workspace:o*/*":  {"openai/default"},
		"global:*/d*":     {"openai/default"},
	} {
		found, err := merged.Match(pattern)
		if err != nil || !slices.Equal(matchIDs(found), want) {
			t.Errorf("Match(%q) = %v, %v; want %v", pattern, matchIDs(found), err, want)
		}
	}
	found, _ := merged.Match("workspace:openai/*")
	if len(found) != 1 || found[0].Path != "/w/openai/default.json" || found[0].Scope != "workspace" {
		t.Fatalf("scoped entry = %+v", found)
	}
	found, _ = merged.Match("global:openai/d*")
	if len(found) != 1 || found[0].Path != "/g/openai/default.json" || found[0].Scope != "global" {
		t.Fatalf("scoped entry = %+v", found)
	}
	found, _ = merged.Match("local/*")
	if len(found) != 1 || found[0].Scope != "workspace" {
		t.Fatalf("merged entry = %+v", found)
	}
	for _, pattern := range []string{"openai/*", "*/*", "*/def*", "o*/default"} {
		_, err := merged.Match(pattern)
		if err == nil || !strings.Contains(err.Error(), "global:openai/default or workspace:openai/default") {
			t.Errorf("Match(%q) over an ambiguous ID = %v", pattern, err)
		}
	}
	if _, err := merged.Match("profile:local/*"); err == nil || !strings.Contains(err.Error(), "matches nothing here") {
		t.Fatalf("profile: in a catalog without that scope = %v", err)
	}
}
