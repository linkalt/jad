package native

import (
	"sort"
	"strings"

	"jad/backend-go/internal/tools"
)

// listFilteredLazyTools lists, as listLazyTools does, the lazy tools a load_tool filter matches.
// Each filter term must match the provider name or the whole description of the same tool, as in
// the skill filter; elements combine with OR, & within an element is AND, and ! negates a term.
// Only the tools the dispatching catalog holds are matched. Nothing is described, capped or
// dispatched, and a filter that matches nothing is a successful, empty result.
func listFilteredLazyTools(entries []tools.LazyEntry, filters filterExpr, dispatcher tools.Dispatcher) tools.Result {
	var matched []tools.LazyEntry
	for _, entry := range visibleEntries(entries, dispatcher) {
		definition := entry.Tool.Definition
		if filters.MatchesFields(definition.Name, definition.Description) {
			matched = append(matched, entry)
		}
	}
	return loadToolTextResult(listLazyTools(matched))
}

// describeNamedLazyTools describes the lazy tools that any pattern of a load_tool name call
// matches. Each pattern is trimmed, lower-cased and matched, as a whole-field glob (* any run, ?
// one rune; without either it is an exact match), against the provider name and, for an MCP tool,
// against its ID and its ID without the "mcp:" prefix (<server>:<tool>). Only the tools the
// dispatching catalog holds are matched and counted, each once. A match count above loadMax is
// refused, with nothing described. Matches are described ordered by provider name and then ID. A
// call that matches nothing is a successful, empty result. Nothing is dispatched or written.
func describeNamedLazyTools(entries []tools.LazyEntry, patterns []string, loadMax int, dispatcher tools.Dispatcher) tools.Result {
	globs := make([][]rune, 0, len(patterns))
	for _, pattern := range patterns {
		globs = append(globs, []rune(strings.ToLower(strings.TrimSpace(pattern))))
	}
	var matched []tools.Definition
	seen := map[string]bool{}
	for _, entry := range visibleEntries(entries, dispatcher) {
		definition := entry.Tool.Definition
		if seen[definition.ID] || !namedByAny(definition, globs) {
			continue
		}
		seen[definition.ID] = true
		matched = append(matched, definition)
	}
	if len(matched) > loadMax {
		return batchTooLargeResult(len(matched), loadMax)
	}
	sort.SliceStable(matched, func(a, b int) bool {
		if matched[a].Name != matched[b].Name {
			return matched[a].Name < matched[b].Name
		}
		return matched[a].ID < matched[b].ID
	})
	blocks := make([]string, 0, len(matched))
	for _, definition := range matched {
		blocks = append(blocks, describeLazyDefinition(definition))
	}
	return loadToolTextResult(strings.Join(blocks, "\n\n"))
}

// namedByAny reports whether any glob matches a name of the tool: its provider name or, for an MCP
// tool, its ID or its ID without the "mcp:" prefix.
func namedByAny(definition tools.Definition, globs [][]rune) bool {
	fields := [][]rune{[]rune(strings.ToLower(definition.Name))}
	if strings.HasPrefix(definition.ID, "mcp:") {
		fields = append(fields,
			[]rune(strings.ToLower(definition.ID)),
			[]rune(strings.ToLower(strings.TrimPrefix(definition.ID, "mcp:"))))
	}
	for _, glob := range globs {
		for _, field := range fields {
			if wildcardMatch(glob, field) {
				return true
			}
		}
	}
	return false
}
