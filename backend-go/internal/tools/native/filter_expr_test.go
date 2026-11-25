package native

import (
	"fmt"
	"strings"
	"testing"
)

func mustFilterExpr(t *testing.T, elements ...string) filterExpr {
	t.Helper()
	expr, err := compileFilterExpr(elements)
	if err != nil {
		t.Fatalf("compile %q: %v", elements, err)
	}
	return expr
}

func TestFilterExprMatchesText(t *testing.T) {
	cases := []struct {
		name     string
		elements []string
		text     string
		want     bool
	}{
		{"empty", nil, "anything", true},
		{"or first", []string{"foo*", "bar*"}, "foo1", true},
		{"or second", []string{"foo*", "bar*"}, "bar1", true},
		{"or none", []string{"foo*", "bar*"}, "baz", false},
		{"and both", []string{"*foo*&*bar*"}, "xfooybarz", true},
		{"and one", []string{"*foo*&*bar*"}, "xfooy", false},
		{"and not ok", []string{"foo*&!*test*"}, "foo1", true},
		{"and not excluded", []string{"foo*&!*test*"}, "footest", false},
		{"not log", []string{"!*.log"}, "a.txt", true},
		{"not log excluded", []string{"!*.log"}, "a.log", false},
		{"precedence not over and", []string{"a&!b&c"}, "ac", true},
		{"precedence and over or", []string{"a&b", "c"}, "c", true},
		{"precedence and over or 2", []string{"a&b", "c"}, "a", false},
		{"case insensitive", []string{"FOO"}, "xfoox", true},
		{"unicode lowercasing", []string{"ÄÖ*"}, "äöx", true},
		{"substring", []string{"oo"}, "foo", true},
		{"glob whole string", []string{"fo?"}, "xfoo", false},
		{"question one rune", []string{"f?o"}, "fäo", true},
		{"escaped star literal", []string{`\*foo`}, "a*foo", true},
		{"escaped star not glob", []string{`\*foo`}, "afoo", false},
		{"mixed escaped and glob", []string{`\*foo*`}, "*foobar", true},
		{"mixed escaped and glob miss", []string{`\*foo*`}, "foobar", false},
		{"escaped question", []string{`\?a?`}, "?ab", true},
		{"escaped question miss", []string{`\?a?`}, "xab", false},
		{"escaped amp", []string{`foo\&bar`}, "foo&bar", true},
		{"escaped amp one term", []string{`foo\&bar`}, "foo bar", false},
		{"double backslash then amp", []string{`foo\\&bar`}, `x foo\ bar`, true},
		{"double backslash then amp needs both", []string{`foo\\&bar`}, `foo\`, false},
		{"triple backslash amp", []string{`foo\\\&bar`}, `foo\&bar`, true},
		{"escaped bang", []string{`\!foo`}, "!foo", true},
		{"escaped bang not negation", []string{`\!foo`}, "bar", false},
		{"negate escaped bang", []string{`!\!foo`}, "foo", true},
		{"negate escaped bang excluded", []string{`!\!foo`}, "!foo", false},
		{"non-operator backslash", []string{`C:\foo`}, `x C:\foo`, true},
		{"trailing backslash", []string{`foo\`}, `foo\`, true},
		{"trailing backslash miss", []string{`foo\`}, `foo`, false},
		{"spaces around amp", []string{"foo & !bar"}, "foo", true},
		{"spaces around amp excluded", []string{"foo & !bar"}, "foo bar", false},
		{"internal spaces", []string{"ls -la"}, "run ls -la now", true},
		{"internal spaces split", []string{"ls -la"}, "ls  -la", false},
		{"escaped amp with spaces", []string{`a \& b`}, "a & b", true},
		{"double not", []string{"!!foo"}, "foo", true},
		{"double not miss", []string{"!!foo"}, "bar", false},
		{"triple not", []string{"!!!foo"}, "foo", false},
		{"bang with space", []string{"! foo"}, "bar", true},
		{"middle bang", []string{"boom!"}, "a boom!", true},
		{"middle bang 2", []string{"a!b"}, "xa!b", true},
		{"parens literal", []string{"(a)"}, "x(a)", true},
		{"star only", []string{"*"}, "", true},
		{"consecutive stars", []string{"a**b"}, "axxb", true},
		{"backtrack", []string{"*ab*cd"}, "xabxabcd", true},
		{"backtrack miss", []string{"*ab*cd"}, "xabxabce", false},
		{"only negatives", []string{"!a&!b"}, "c", true},
		{"only negatives excluded", []string{"!a&!b"}, "cb", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expr := mustFilterExpr(t, tc.elements...)
			lower := lowerForTest(tc.text)
			if got := expr.MatchesText(lower); got != tc.want {
				t.Fatalf("MatchesText(%q, %q) = %v, want %v", tc.elements, tc.text, got, tc.want)
			}
		})
	}
}

func lowerForTest(s string) string {
	return strings.ToLower(s)
}

func TestFilterExprErrors(t *testing.T) {
	cases := [][]string{
		{""}, {"  "}, {"&"}, {"&foo"}, {"foo&"}, {"foo&&bar"}, {"foo & "},
		{"!"}, {"!!"}, {"! "}, {"foo&!"}, {"ok", "foo&"},
	}
	for _, elements := range cases {
		if _, err := compileFilterExpr(elements); err == nil {
			t.Errorf("compile %q: want error", elements)
		}
	}
}

func TestFilterExprMatchesFields(t *testing.T) {
	cases := []struct {
		name     string
		elements []string
		fields   []string
		want     bool
	}{
		{"and across fields", []string{"alpha&beta"}, []string{"Alpha", "Beta"}, true},
		{"and missing", []string{"alpha&gamma"}, []string{"Alpha", "Beta"}, false},
		{"not any field", []string{"alpha&!beta"}, []string{"Alpha", "Beta"}, false},
		{"not clear", []string{"alpha&!gamma"}, []string{"Alpha", "Beta"}, true},
		{"or", []string{"gamma", "beta"}, []string{"Alpha", "Beta"}, true},
		{"glob empty field", []string{"*"}, []string{"", ""}, true},
		{"negated before positive no early exit", []string{"!bad&good"}, []string{"good", "bad"}, false},
		{"early exit positive", []string{"good", "!bad"}, []string{"good", "bad"}, true},
		{"empty", nil, []string{"x"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expr := mustFilterExpr(t, tc.elements...)
			if got := expr.MatchesFields(tc.fields...); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFilterExprManyTermsUsesHeap(t *testing.T) {
	var parts []string
	text := ""
	for i := 0; i < 20; i++ {
		parts = append(parts, fmt.Sprintf("t%02d", i))
		text += fmt.Sprintf("t%02d ", i)
	}
	expr := mustFilterExpr(t, joinAnd(parts))
	if len(expr.terms) != 20 {
		t.Fatalf("terms = %d", len(expr.terms))
	}
	if !expr.MatchesText(text) {
		t.Fatal("all 20 terms present should match")
	}
	if expr.MatchesText(text[:len(text)-4]) {
		t.Fatal("last term missing should not match")
	}
	neg := mustFilterExpr(t, joinAnd(parts)+"&!zzz")
	if !neg.MatchesText(text) || neg.MatchesText(text+"zzz") {
		t.Fatal("negated term over 20 terms")
	}
}

func joinAnd(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "&"
		}
		out += p
	}
	return out
}

func TestFilterExprStreamingState(t *testing.T) {
	expr := mustFilterExpr(t, "a&b")
	s := expr.newMatchState()
	if s.observe("a") || s.matched() {
		t.Fatal("only a seen")
	}
	if !s.observe("b") || !s.matched() {
		t.Fatal("a and b seen across candidates")
	}
	neg := mustFilterExpr(t, "a&!b")
	s = neg.newMatchState()
	if s.observe("a") {
		t.Fatal("clause with negated term must not exit early")
	}
	s.observe("b")
	if s.matched() {
		t.Fatal("b seen after a must exclude")
	}
	empty := filterExpr{}
	s = empty.newMatchState()
	if !s.matched() {
		t.Fatal("empty matches")
	}
}

func TestFilterExprMatchCallback(t *testing.T) {
	expr := mustFilterExpr(t, "p1&!p10", "zzz")
	present := map[string]bool{"p1": true}
	got := expr.Match(func(term filterTerm) bool { return present[term.literal] })
	if !got {
		t.Fatal("p1 present, p10 absent")
	}
	present["p10"] = true
	if expr.Match(func(term filterTerm) bool { return present[term.literal] }) {
		t.Fatal("p10 present excludes")
	}
	if !(filterExpr{}).Match(func(filterTerm) bool { return false }) {
		t.Fatal("empty matches")
	}
}

func TestFilterExprWindowNeedle(t *testing.T) {
	cases := []struct {
		name     string
		elements []string
		rendered string
		search   string
		want     string
	}{
		{"simple", []string{"needle"}, "xx needle xx", "xx needle xx", "needle"},
		{"later or branch", []string{"nomatch", "needle"}, "xx needle", "xx needle", "needle"},
		{"negated and needle", []string{"!bad&needle"}, "xx needle", "xx needle", "needle"},
		{"negated excludes clause", []string{"!bad&needle", "other"}, "bad needle other", "bad needle other", "other"},
		{"wildcard only", []string{"ne*dle"}, "needle", "needle", ""},
		{"not only", []string{"!bad"}, "needle", "needle", ""},
		{"not in rendered", []string{"needle"}, "other", "needle", ""},
		{"empty expr", nil, "x", "x", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expr := mustFilterExpr(t, tc.elements...)
			if got := expr.windowNeedle(tc.rendered, tc.search); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
