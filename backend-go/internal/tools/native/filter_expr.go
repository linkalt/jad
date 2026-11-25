package native

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The shared filter language of every tool filter/filters/search parameter.
//
// A filter is a list of elements. Elements combine with OR. Inside one element unescaped '&'
// separates terms that combine with AND, and an unescaped leading '!' negates a term (NOT binds
// tighter than AND, AND tighter than OR). There is no grouping: parentheses are literal. A term
// with an unescaped '*' (any run) or '?' (one character) is a glob over the whole candidate;
// any other term is a substring. '\' escapes '*', '?', '&', '!' and '\'; before any other rune or
// at the end of a term it is a literal backslash. Matching is case-insensitive.

type filterTokenKind uint8

const (
	filterLiteral filterTokenKind = iota
	filterAnySeq
	filterAnyOne
)

type filterToken struct {
	kind filterTokenKind
	r    rune // lowercased rune for filterLiteral
}

// filterTerm is one pattern of a clause. literal is its lowercased text when it has no wildcard.
type filterTerm struct {
	negated  bool
	wildcard bool
	literal  string
	tokens   []filterToken
}

// filterClause is one array element: terms[start:end] of filterExpr.terms, all of which must hold.
type filterClause struct {
	start, end int
	hasNegated bool
}

// filterExpr is a compiled filter. The zero value is empty and matches everything.
type filterExpr struct {
	clauses []filterClause
	terms   []filterTerm
}

var (
	errFilterBlank        = errors.New("filter element is blank")
	errFilterEmptyTerm    = errors.New("filter has an empty term around '&'")
	errFilterMissingAfter = errors.New("filter has no pattern after '!'")
)

// filterItem is one rune of a term; lit marks an escaped or otherwise non-operator rune.
type filterItem struct {
	r   rune
	lit bool
}

// compileFilterExpr parses the elements into a filterExpr. No elements give an empty expression.
func compileFilterExpr(elements []string) (filterExpr, error) {
	var expr filterExpr
	for _, element := range elements {
		if strings.TrimSpace(element) == "" {
			return filterExpr{}, errFilterBlank
		}
		clause := filterClause{start: len(expr.terms)}
		var segment []filterItem
		flush := func() error {
			term, err := compileFilterTerm(segment)
			if err != nil {
				return err
			}
			expr.terms = append(expr.terms, term)
			clause.hasNegated = clause.hasNegated || term.negated
			segment = segment[:0]
			return nil
		}
		runes := []rune(element)
		for i := 0; i < len(runes); i++ {
			r := runes[i]
			switch {
			case r == '\\' && i+1 < len(runes) && strings.ContainsRune(`*?&!\`, runes[i+1]):
				segment = append(segment, filterItem{r: runes[i+1], lit: true})
				i++
			case r == '\\':
				segment = append(segment, filterItem{r: r, lit: true})
			case r == '&':
				if err := flush(); err != nil {
					return filterExpr{}, err
				}
			default:
				segment = append(segment, filterItem{r: r})
			}
		}
		if err := flush(); err != nil {
			return filterExpr{}, err
		}
		clause.end = len(expr.terms)
		expr.clauses = append(expr.clauses, clause)
	}
	return expr, nil
}

func trimFilterItems(items []filterItem) []filterItem {
	for len(items) > 0 && !items[0].lit && unicode.IsSpace(items[0].r) {
		items = items[1:]
	}
	for len(items) > 0 && !items[len(items)-1].lit && unicode.IsSpace(items[len(items)-1].r) {
		items = items[:len(items)-1]
	}
	return items
}

func compileFilterTerm(segment []filterItem) (filterTerm, error) {
	items := trimFilterItems(segment)
	if len(items) == 0 {
		return filterTerm{}, errFilterEmptyTerm
	}
	var term filterTerm
	negations := 0
	for len(items) > 0 && items[0].r == '!' && !items[0].lit {
		negations++
		items = trimFilterItems(items[1:])
	}
	term.negated = negations%2 == 1
	if len(items) == 0 {
		return filterTerm{}, errFilterMissingAfter
	}
	for _, item := range items {
		if !item.lit && (item.r == '*' || item.r == '?') {
			term.wildcard = true
			break
		}
	}
	var literal strings.Builder
	for _, item := range items {
		switch {
		case !item.lit && item.r == '*':
			if n := len(term.tokens); n > 0 && term.tokens[n-1].kind == filterAnySeq {
				continue
			}
			term.tokens = append(term.tokens, filterToken{kind: filterAnySeq})
		case !item.lit && item.r == '?':
			term.tokens = append(term.tokens, filterToken{kind: filterAnyOne})
		default:
			for _, lower := range strings.ToLower(string(item.r)) {
				term.tokens = append(term.tokens, filterToken{kind: filterLiteral, r: lower})
			}
			literal.WriteString(strings.ToLower(string(item.r)))
		}
	}
	if term.wildcard {
		return term, nil
	}
	term.tokens = nil
	term.literal = literal.String()
	return term, nil
}

// matches reports whether the lowercased candidate satisfies the term's pattern (before negation).
func (t *filterTerm) matches(lower string) bool {
	if !t.wildcard {
		return strings.Contains(lower, t.literal)
	}
	return wildcardMatchTokens(t.tokens, lower)
}

// wildcardMatchTokens matches all of value against tokens, backtracking only to the last '*'.
func wildcardMatchTokens(tokens []filterToken, value string) bool {
	p, v, star, mark := 0, 0, -1, 0
	for v < len(value) {
		r, width := utf8.DecodeRuneInString(value[v:])
		switch {
		case p < len(tokens) && tokens[p].kind == filterAnySeq:
			star, mark = p, v
			p++
		case p < len(tokens) && (tokens[p].kind == filterAnyOne || tokens[p].r == r):
			p++
			v += width
		case star >= 0:
			_, w := utf8.DecodeRuneInString(value[mark:])
			mark += w
			p, v = star+1, mark
		default:
			return false
		}
	}
	for p < len(tokens) && tokens[p].kind == filterAnySeq {
		p++
	}
	return p == len(tokens)
}

// Empty reports whether the expression has no elements and so matches everything.
func (f filterExpr) Empty() bool { return len(f.clauses) == 0 }

// Match evaluates the expression with matchTerm telling whether a term's pattern matches any
// eligible candidate of the item; negation is applied here. Empty matches.
func (f filterExpr) Match(matchTerm func(filterTerm) bool) bool {
	if f.Empty() {
		return true
	}
	for _, clause := range f.clauses {
		ok := true
		for _, term := range f.terms[clause.start:clause.end] {
			if matchTerm(term) == term.negated {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// MatchesText reports whether one already-lowercased candidate satisfies the expression.
func (f filterExpr) MatchesText(lowerText string) bool {
	if f.Empty() {
		return true
	}
	state := f.newMatchState()
	state.observe(lowerText)
	return state.matched()
}

// MatchesFields reports whether the expression holds over fields, each lowercased once; a term
// holds when its pattern matches any field.
func (f filterExpr) MatchesFields(fields ...string) bool {
	if f.Empty() {
		return true
	}
	state := f.newMatchState()
	for _, field := range fields {
		if state.observe(strings.ToLower(field)) {
			break
		}
	}
	return state.matched()
}

const filterStackTerms = 16

// filterMatchState evaluates a filterExpr over a stream of lowercased candidates: it records the
// terms whose pattern matched some candidate, and matched gives the verdict after the walk.
type filterMatchState struct {
	expr  filterExpr
	stack [filterStackTerms]bool
	heap  []bool
	done  bool
}

func (f filterExpr) newMatchState() filterMatchState {
	s := filterMatchState{expr: f}
	if len(f.terms) > filterStackTerms {
		s.heap = make([]bool, len(f.terms))
	}
	return s
}

func (s *filterMatchState) seen() []bool {
	if s.heap != nil {
		return s.heap
	}
	return s.stack[:len(s.expr.terms)]
}

// observe submits one lowercased candidate. It returns true once the verdict is certain to be a
// match, which only a clause without negated terms can settle early.
func (s *filterMatchState) observe(lower string) bool {
	if s.done {
		return true
	}
	seen := s.seen()
	for i := range s.expr.terms {
		if !seen[i] && s.expr.terms[i].matches(lower) {
			seen[i] = true
		}
	}
	for _, clause := range s.expr.clauses {
		if clause.hasNegated {
			continue
		}
		all := true
		for i := clause.start; i < clause.end; i++ {
			if !seen[i] {
				all = false
				break
			}
		}
		if all {
			s.done = true
			return true
		}
	}
	return false
}

// matched is the verdict over every candidate observed so far. An empty expression matches.
func (s *filterMatchState) matched() bool {
	if s.expr.Empty() {
		return true
	}
	seen := s.seen()
	for _, clause := range s.expr.clauses {
		ok := true
		for i := clause.start; i < clause.end; i++ {
			if seen[i] == s.expr.terms[i].negated {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// windowNeedle returns the first positive substring term of a clause that matches lowerSearch and
// whose literal occurs in lowerRendered, or "" when there is none.
func (f filterExpr) windowNeedle(lowerRendered, lowerSearch string) string {
	for _, clause := range f.clauses {
		terms := f.terms[clause.start:clause.end]
		ok := true
		for i := range terms {
			if terms[i].matches(lowerSearch) == terms[i].negated {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for _, term := range terms {
			if !term.negated && !term.wildcard && strings.Contains(lowerRendered, term.literal) {
				return term.literal
			}
		}
	}
	return ""
}
