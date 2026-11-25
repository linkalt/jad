package native

import (
	"errors"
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
		{"mixed case", []string{"RELEASE-17&Open"}, true},
		{"separate values AND", []string{"alpha&8080&ünï"}, true},
		{"one fails", []string{"alpha&missing"}, false},
		{"numeric text", []string{"808"}, true},
		{"key only", []string{"title"}, true},
		{"key and value of other members", []string{"status&open"}, true},
		{"boolean literal", []string{"true"}, true},
		{"null literal", []string{"null"}, true},
		{"glob any rune", []string{"release-??&open"}, true},
		{"glob too short", []string{"release-?"}, false},
		{"glob anchored start", []string{"elease*"}, false},
		{"glob anchored end", []string{"release*7"}, true},
		{"glob anchored end partial", []string{"release*1"}, false},
		{"zero length star", []string{"release-17*"}, true},
		{"star only", []string{"*"}, true},
		{"star crosses slash", []string{"a*txt"}, true},
		{"question one unicode rune", []string{"?n?"}, true},
		{"question not two bytes", []string{"??n??"}, false},
		{"literal bracket text", []string{"[a-z]*"}, false},
		{"literal brace text", []string{"{alpha,beta}"}, false},
		{"internal space not split", []string{"reopened release"}, false},
		{"surrounding whitespace trimmed", []string{"  alpha\t"}, true},
		{"key with space matches whole", []string{"x y&z"}, true},
		{"nested key in array", []string{"DEEP&ünï"}, true},
		{"key glob whole key", []string{"t?tl*"}, true},
		{"key glob anchored", []string{"itl*"}, false},
		{"false literal absent", []string{"false"}, false},
		{"punctuation is not a candidate", []string{"\":"}, false},
		{"container is not a candidate", []string{"tags.deep"}, false},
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
	p, err := newRecordsValuePatterns([]string{"release-??&open"}, policy)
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

func TestRecordsValuePatternsMatchKeysAndValues(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 4
	policy.MaxQueryBytes = 200
	cases := []struct {
		name     string
		record   string
		patterns []string
		want     bool
	}{
		// "status" occurs only as the key of the first record, "open" only as its value.
		{"key and value", `{"status":"open"}`, []string{"status&open"}, true},
		{"order is not a role", `{"status":"open"}`, []string{"open&status"}, true},
		{"value differs", `{"status":"closed"}`, []string{"status&open"}, false},
		{"key differs", `{"state":"open"}`, []string{"status&open"}, false},
		{"key only pattern", `{"status":"closed"}`, []string{"status"}, true},
		{"nested key inside an array", `{"items":[{"id":1},{"owner":{"Priority":"high"}}]}`, []string{"priority&high"}, true},
		{"nested key alone", `{"items":[{"id":1},{"owner":{"Priority":"high"}}]}`, []string{"owner"}, true},
		{"key glob ignoring case plus value", `{"Status-Code":"open"}`, []string{"STATUS-*&open"}, true},
		{"key glob must cover the key", `{"Status-Code":"open"}`, []string{"tatus*&open"}, false},
		{"separate branches", `{"a":{"status":"x"},"b":["y",{"k":"open"}]}`, []string{"status&open"}, true},
		{"one branch missing", `{"a":{"status":"x"},"b":["y"]}`, []string{"status&open"}, false},
		{"key never matches its value path", `{"a":{"b":"c"}}`, []string{"a.b"}, false},
		{"true literal alone", `{"ok":true}`, []string{"true"}, true},
		{"true is a value, ok is a key", `{"ok":true}`, []string{"ok&true"}, true},
		{"false literal alone", `{"x":[false]}`, []string{"false"}, true},
		{"null literal alone", `{"x":null}`, []string{"null"}, true},
		{"literal glob is whole candidate", `{"x":true}`, []string{"tr?e"}, true},
		{"literal glob too short", `{"x":true}`, []string{"tr?"}, false},
		{"no literal without decoys", `{"x":1,"y":"z"}`, []string{"true"}, false},
		{"no false without decoys", `{"x":1,"y":"z"}`, []string{"false"}, false},
		{"no null without decoys", `{"x":1,"y":"z"}`, []string{"null"}, false},
		{"empty object has no candidate", `{}`, []string{"x"}, false},
		{"empty patterns match anything", `{}`, nil, true},
	}
	for _, tc := range cases {
		record, err := parseRecordsJSON([]byte(tc.record))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		p, err := newRecordsValuePatterns(tc.patterns, policy)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := p.matches(record); got != tc.want {
			t.Errorf("%s: %s with %v = %v, want %v", tc.name, tc.record, tc.patterns, got, tc.want)
		}
	}
}

func TestRecordsValuePatternsOperators(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 4
	policy.MaxQueryBytes = 200
	cases := []struct {
		name     string
		record   string
		patterns []string
		want     bool
	}{
		{"elements are OR first", `{"status":"open"}`, []string{"closed", "open"}, true},
		{"elements are OR neither", `{"status":"open"}`, []string{"closed", "done"}, false},
		{"AND key and value", `{"status":"open"}`, []string{"status&open"}, true},
		{"AND value differs", `{"status":"closed"}`, []string{"status&open"}, false},
		{"AND with spaces around", `{"status":"open"}`, []string{"status & open"}, true},
		{"NOT present", `{"status":"open"}`, []string{"!open"}, false},
		{"NOT absent", `{"status":"closed"}`, []string{"!open"}, true},
		{"NOT matches a key", `{"debug":1}`, []string{"!debug"}, false},
		{"NOT nested key in array", `{"a":{"b":[{"debug":1}]}}`, []string{"!debug"}, false},
		{"NOT nested key absent", `{"a":{"b":[{"debug":1}]}}`, []string{"!nodebug"}, true},
		{"NOT sees a late candidate", `{"a":"x","z":{"y":"open"}}`, []string{"a&!open"}, false},
		{"NOT sees a late candidate absent", `{"a":"x","z":{"y":"done"}}`, []string{"a&!open"}, true},
		{"NOT on an empty object", `{}`, []string{"!x"}, true},
		{"positive on an empty object", `{}`, []string{"x"}, false},
		{"NOT on a null literal", `{"x":null}`, []string{"!null"}, false},
		{"NOT glob is whole candidate", `{"file":"a.log"}`, []string{"!*.log"}, false},
		{"NOT glob other candidate", `{"file":"a.txt"}`, []string{"!*.log"}, true},
		{"doc example matches", `{"n":"foobar"}`, []string{"foo*&!*test*"}, true},
		{"doc example excluded", `{"n":"foo-test"}`, []string{"foo*&!*test*"}, false},
		{"doc example both globs", `{"a":"foo1","b":"bar2"}`, []string{"*foo*&*bar*"}, true},
		{"AND binds tighter than OR miss", `{"status":"open","owner":"bob"}`, []string{"owner&!open", "status&!closed&!bob"}, false},
		{"AND binds tighter than OR hit", `{"status":"open","owner":"bob"}`, []string{"owner&!open", "status&!closed"}, true},
		{"double NOT cancels", `{"status":"open"}`, []string{"!!open"}, true},
		{"escaped ampersand is literal", `{"q":"a&b"}`, []string{`a\&b`}, true},
		{"escaped ampersand is not AND", `{"q":"a"}`, []string{`a\&b`}, false},
		{"escaped star is literal substring", `{"q":"x*y"}`, []string{`x\*y`}, true},
		{"escaped star is not a glob", `{"q":"xzzy"}`, []string{`x\*y`}, false},
		{"escaped bang is literal", `{"q":"!hot"}`, []string{`\!hot`}, true},
		{"NOT of an escaped bang", `{"q":"!hot"}`, []string{`!\!hot`}, false},
		{"mid bang is literal", `{"q":"boom!"}`, []string{"boom!"}, true},
	}
	for _, tc := range cases {
		record, err := parseRecordsJSON([]byte(tc.record))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		p, err := newRecordsValuePatterns(tc.patterns, policy)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := p.matches(record); got != tc.want {
			t.Errorf("%s: %s with %q = %v, want %v", tc.name, tc.record, tc.patterns, got, tc.want)
		}
	}
}

func TestRecordsValuePatternsRefuseSyntaxErrors(t *testing.T) {
	policy := recordsTestSettings(t.TempDir())
	policy.MaxFilterFields = 4
	policy.MaxQueryBytes = 200
	for _, pattern := range []string{"&", "&a", "a&", "a&&b", "a & ", "!", "!!", "! ", "a&!"} {
		_, err := newRecordsValuePatterns([]string{pattern}, policy)
		var storeError *RecordsStoreError
		if !errors.As(err, &storeError) || !strings.Contains(storeError.Message, "records filter is invalid") {
			t.Errorf("pattern %q: error = %v", pattern, err)
		}
	}
	if _, err := newRecordsValuePatterns([]string{"ok", "  "}, policy); err == nil || !strings.Contains(err.Error(), "must not be blank") {
		t.Errorf("blank element error = %v", err)
	}
}
