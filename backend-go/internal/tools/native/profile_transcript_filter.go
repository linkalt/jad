package native

import (
	"math"
	"strconv"
	"strings"

	"jad/backend-go/internal/tools"
)

// ptRange selects the parts from..to, inclusive. A whole turn is (turn,0)..(turn,MaxInt64).
type ptRange struct {
	from, to ptAddr
}

// ptFilter selects parts: by kind, by text (a search expression over the part's search text) and
// by address. Each empty field selects everything.
type ptFilter struct {
	kinds  map[string]bool
	search filterExpr
	ranges []ptRange
}

// turnMayMatch is false for a turn no address range reaches, so the turn is not read.
func (f *ptFilter) turnMayMatch(turn int64) bool {
	if len(f.ranges) == 0 {
		return true
	}
	for _, r := range f.ranges {
		if turn >= r.from.turn && turn <= r.to.turn {
			return true
		}
	}
	return false
}

func (f *ptFilter) match(p *ptPart) bool {
	if f.kinds != nil && !f.kinds[p.kind] {
		return false
	}
	if len(f.ranges) > 0 {
		address, found := p.addr(), false
		for _, r := range f.ranges {
			if !address.less(r.from) && !r.to.less(address) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if !f.search.Empty() {
		// A part with no search text (hidden reasoning, a marker) is never selected, not even by a
		// pure negation: a search must not report what it could not read.
		text := strings.ToLower(p.searchText())
		if text == "" || !f.search.MatchesText(text) {
			return false
		}
	}
	return true
}

// buildFilter reads part, search and turn_part.
func (t *profileTranscriptTool) buildFilter(request ptRequest) (ptFilter, tools.Result, bool) {
	var filter ptFilter
	if len(request.parts) > 0 {
		filter.kinds = map[string]bool{}
		for _, kind := range request.parts {
			switch kind {
			case ptUser, ptAssistant, ptReasoning, ptToolCall, ptToolResult:
				filter.kinds[kind] = true
			default:
				return filter, t.fail(tools.StatusInvalidInput, "invalid_part", "part is user, assistant, reasoning, tool_call or tool_result", tools.Information{Key: "part", Value: kind}), false
			}
		}
	}
	search, err := compileFilterExpr(request.search)
	if err != nil {
		return filter, t.fail(tools.StatusInvalidInput, "invalid_search", "search is invalid: "+err.Error()), false
	}
	filter.search = search
	for _, text := range request.turnParts {
		r, ok := parseProfileTranscriptRange(text)
		if !ok {
			return filter, t.fail(tools.StatusInvalidInput, "invalid_turn_part", "turn_part is 3 (a turn), 3-5 (turns), 3.2 (a part) or 3.1-3.9 (parts)", tools.Information{Key: "turn_part", Value: text}), false
		}
		filter.ranges = append(filter.ranges, r)
	}
	return filter, tools.Result{}, true
}

// parseGets reads get_part: explicit turn.part addresses, never a range or a bare turn.
func (t *profileTranscriptTool) parseGets(texts []string) ([]ptAddr, tools.Result, bool) {
	var addresses []ptAddr
	seen := map[ptAddr]bool{}
	for _, text := range texts {
		address, ok := parseProfileTranscriptAddr(text)
		if !ok || address.turn < 1 || address.part < 1 {
			return nil, t.fail(tools.StatusInvalidInput, "invalid_get_part", "get_part takes explicit turn.part addresses like 3.2; ranges and bare turns are not accepted: list them with turn_part",
				tools.Information{Key: "get_part", Value: text}), false
		}
		if !seen[address] {
			seen[address] = true
			addresses = append(addresses, address)
		}
	}
	if limit := int(t.settings.MaxListEntries); len(addresses) > limit {
		return nil, t.fail(tools.StatusInvalidInput, "too_many_parts", "get_part names more parts than one call returns: split it", tools.Information{Key: "max", Value: strconv.Itoa(limit)}), false
	}
	return addresses, tools.Result{}, true
}

// parseProfileTranscriptAddr reads "N.P".
func parseProfileTranscriptAddr(text string) (ptAddr, bool) {
	turn, part, ok := strings.Cut(text, ".")
	if !ok {
		return ptAddr{}, false
	}
	a, validA := parsePTNumber(turn)
	b, validB := parsePTNumber(part)
	return ptAddr{a, b}, validA && validB
}

// parsePTNumber reads a positive decimal integer: digits only.
func parsePTNumber(text string) (int64, bool) {
	if text == "" || strings.TrimLeft(text, "0123456789") != "" {
		return 0, false
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil && value >= 1
}

// parseProfileTranscriptRange reads a turn_part entry: N (turn N), N-M (turns N to M), N.P (one
// part) or N.P-M.Q (parts N.P to M.Q, in order).
func parseProfileTranscriptRange(text string) (ptRange, bool) {
	text = strings.TrimSpace(text)
	low, high, isRange := strings.Cut(text, "-")
	if !isRange {
		if address, ok := parseProfileTranscriptAddr(text); ok {
			return ptRange{address, address}, address.turn >= 1 && address.part >= 1
		}
		turn, ok := parsePTNumber(text)
		return ptRange{ptAddr{turn, 0}, ptAddr{turn, math.MaxInt64}}, ok
	}
	if from, ok := parseProfileTranscriptAddr(low); ok {
		to, valid := parseProfileTranscriptAddr(high)
		return ptRange{from, to}, ok && valid && !to.less(from)
	}
	from, validFrom := parsePTNumber(low)
	to, validTo := parsePTNumber(high)
	return ptRange{ptAddr{from, 0}, ptAddr{to, math.MaxInt64}}, validFrom && validTo && from <= to
}
