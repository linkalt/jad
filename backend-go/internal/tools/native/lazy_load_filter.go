package native

import (
	"sort"
	"strings"

	"jad/backend-go/internal/tools"
)

// describeFilteredLazyTools describes the lazy tools that every pattern of a load_tool filter
// matches. The patterns are the validated ones of a filter call (parseLoadToolCall); each is
// trimmed and lower-cased, and must match the provider name or the whole description of the same
// tool, as in the skill filter. Only the tools the dispatching catalog holds are matched and
// counted. Each match is described once, ordered by provider name and then ID. A match count above
// loadMax is refused, with nothing described. A filter that matches nothing is a successful, empty
// result. Nothing is dispatched or written.
func describeFilteredLazyTools(entries []tools.LazyEntry, patterns []string, loadMax int, dispatcher tools.Dispatcher) tools.Result {
	filters := make([]toolSmithFilter, 0, len(patterns))
	for _, pattern := range patterns {
		filters = append(filters, newToolSmithFilter(strings.ToLower(strings.TrimSpace(pattern))))
	}
	var matched []tools.Definition
	for _, entry := range visibleEntries(entries, dispatcher) {
		definition := entry.Tool.Definition
		if toolSmithMatchesFilters(toolSmithListEntry{name: definition.Name, description: definition.Description}, filters) {
			matched = append(matched, definition)
		}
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
