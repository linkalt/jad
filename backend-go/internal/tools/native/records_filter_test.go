package native

import (
	"strings"
	"testing"
)

func TestRecordsValuePatternsMatching(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 4
	policy.MaxQueryBytes = 200
	record, err := parseRecordsJSON([]byte(`{"title":"Release-17","state":"reopened","path":"a/b/c.txt","n":8080,"tags":["Alpha",{"deep":"Ünï"}],"ok":true,"none":null,"status":"x","x y":"z"}`))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		patterns []string
		want     bool
	}{
		{"empty matches", nil, true},
		{"plain substring", []string{"lease"}, true},
		{"mixed case", []string{"RELEASE-17", "Open"}, true},
		{"separate values AND", []string{"alpha", "8080", "ünï"}, true},
		{"one fails", []string{"alpha", "missing"}, false},
		{"numeric text", []string{"808"}, true},
		{"key only", []string{"title"}, false},
		{"key and value of other field", []string{"status", "open"}, false},
		{"boolean text", []string{"true"}, false},
		{"null text", []string{"null"}, false},
		{"glob any rune", []string{"release-??", "open"}, true},
		{"glob too short", []string{"release-?"}, false},
		{"glob anchored start", []string{"elease*"}, false},
		{"glob anchored end", []string{"release*7"}, true},
		{"glob anchored end partial", []string{"release*1"}, false},
		{"zero length star", []string{"release-17*"}, true},
		{"star only", []string{"*"}, true},
		{"star crosses slash", []string{"a*txt"}, true},
		{"question one unicode rune", []string{"?n?"}, true},
		{"question not two bytes", []string{"??n?"}, false},
		{"literal bracket text", []string{"[a-z]*"}, false},
		{"literal brace text", []string{"{alpha,beta}"}, false},
		{"internal space not split", []string{"reopened release"}, false},
		{"surrounding whitespace trimmed", []string{"  alpha\t"}, true},
		{"key with space not matched", []string{"x y"}, false},
	}
	for _, tc := range cases {
		p, err := newRecordsValuePatterns(tc.patterns, policy)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := p.matches(record); got != tc.want {
			t.Errorf("%s: matches = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRecordsValuePatternsRelease7DoesNotMatchGlob(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxQueryBytes = 100
	p, err := newRecordsValuePatterns([]string{"release-??", "open"}, policy)
	if err != nil {
		t.Fatal(err)
	}
	record, _ := parseRecordsJSON([]byte(`{"title":"Release-7","state":"reopened"}`))
	if p.matches(record) {
		t.Fatal("Release-7 must not match release-??")
	}
}

func TestRecordsValuePatternsValidation(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 2
	policy.MaxQueryBytes = 8
	for name, tc := range map[string]struct {
		patterns []string
		wantErr  string
	}{
		"blank":            {[]string{"a", "  "}, "blank"},
		"empty string":     {[]string{""}, "blank"},
		"too many":         {[]string{"a", "b", "c"}, "patterns"},
		"bytes over":       {[]string{"abcde", "fghij"}, "bytes"},
		"whitespace bytes": {[]string{"   abcde  "}, "bytes"},
		"multibyte bytes":  {[]string{"ééééé"}, "bytes"},
	} {
		if _, err := newRecordsValuePatterns(tc.patterns, policy); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.wantErr)
		}
	}
	for name, patterns := range map[string][]string{
		"empty array":        {},
		"exactly 8 bytes":    {"abcd", "efgh"},
		"exactly 8 one":      {"abcdefgh"},
		"multibyte boundary": {"éééé"},
	} {
		if _, err := newRecordsValuePatterns(patterns, policy); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRecordsValuePatternsZeroLimitsDoNotBypass(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 0
	policy.MaxQueryBytes = 100
	if _, err := newRecordsValuePatterns([]string{"a"}, policy); err == nil {
		t.Fatal("zero MaxFilterFields allowed a pattern")
	}
	policy.MaxFilterFields = 4
	policy.MaxQueryBytes = 0
	if _, err := newRecordsValuePatterns([]string{"a"}, policy); err == nil {
		t.Fatal("zero MaxQueryBytes allowed a pattern")
	}
	if _, err := newRecordsValuePatterns([]string{}, policy); err != nil {
		t.Fatalf("empty array under zero limits: %v", err)
	}
}

func TestParseRecordsFilterPatterns(t *testing.T) {
	got, err := parseRecordsFilterPatterns([]any{"a b", "C"})
	if err != nil || len(got) != 2 || got[0] != "a b" || got[1] != "C" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := parseRecordsFilterPatterns([]any{}); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty = %#v, %v", got, err)
	}
	for _, bad := range []any{nil, "open", map[string]any{"a": "b"}, 3.0, []any{"a", nil}, []any{1.0}, []any{map[string]any{}}, []string{"a"}} {
		if _, err := parseRecordsFilterPatterns(bad); err == nil {
			t.Errorf("accepted %#v", bad)
		}
	}
}
