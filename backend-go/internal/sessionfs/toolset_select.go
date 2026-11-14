package sessionfs

import (
	"fmt"
	"strings"

	"jad/backend-go/internal/catalog"
)

// selectedToolset is one toolset an entry of a profile's toolset list or of a load_tool toolset
// list selects.
type selectedToolset struct {
	entry catalog.Entry
	// id names the toolset in messages and warnings: the entry itself for an ID, the matched
	// ID (with the pattern's scope prefix) for a pattern.
	id string
}

// selectToolsets resolves one entry of a profile's toolset list or of a load_tool toolset list
// against the owner's catalog (T-013 D1, D2, D9): an ID through Lookup, as before, a pattern
// through Match, in catalog order. pattern reports which. Agent toolset lists stay IDs (D8)
// and never come here. Callers keep the first selection of a file and drop the later ones (D3).
func selectToolsets(available *catalog.Catalog, ref string) (selected []selectedToolset, pattern bool, err error) {
	if !catalog.IsPattern(ref) {
		entry, err := available.Lookup(ref)
		if err != nil {
			return nil, false, err
		}
		return []selectedToolset{{entry: entry, id: ref}}, false, nil
	}
	entries, err := available.Match(ref)
	if err != nil {
		return nil, true, err
	}
	prefix := ""
	if scope, _, scoped := strings.Cut(ref, ":"); scoped {
		prefix = scope + ":"
	}
	selected = make([]selectedToolset, 0, len(entries))
	for _, entry := range entries {
		selected = append(selected, selectedToolset{entry: entry, id: prefix + entry.ID()})
	}
	return selected, true, nil
}

// profileToolsetField names a profile toolset list entry in an error: "toolset" for an ID, as
// before, "toolset[<index>]" for a pattern, whose error already quotes the pattern.
func profileToolsetField(index int, pattern bool) string {
	if pattern {
		return fmt.Sprintf("toolset[%d]", index)
	}
	return "toolset"
}
