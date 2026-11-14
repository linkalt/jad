package catalog

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// IsPattern reports whether a reference is a glob pattern for Match rather than one ID for
// Lookup: it holds any of '*', '?' and '['. Those characters cannot be in an identifier
// (ValidateIdentifier), so no ID changes meaning.
func IsPattern(ref string) bool { return strings.ContainsAny(ref, "*?[") }

// Match returns the entries a glob pattern selects, in catalog order (category, then name). A
// pattern is "[<scope>:]<category-pattern>/<name-pattern>" with exactly one '/'; each half is
// matched with path.Match against the category and the name, so '*' and '?' never cross the
// '/' and "jad/*" selects every file of the jad category. "<scope>:" limits the match to the
// entries of that scope (workspace layout). Without a scope, a pattern that selects an ID
// found in more than one scope is an error, as naming that ID is. A malformed pattern, and one
// that selects nothing, are errors, so a typo cannot silently select nothing.
func (c *Catalog) Match(pattern string) ([]Entry, error) {
	scope, bare, err := splitScope(pattern)
	if err != nil {
		return nil, fmt.Errorf("%s pattern %q: %w", c.kind, pattern, err)
	}
	categoryPattern, namePattern, ok := strings.Cut(bare, "/")
	if !ok || strings.Contains(namePattern, "/") {
		return nil, fmt.Errorf("%s pattern %q must be written <category>/<name> with one '/'", c.kind, pattern)
	}
	for _, half := range [...]string{categoryPattern, namePattern} {
		if _, err := path.Match(half, ""); err != nil {
			return nil, fmt.Errorf("%s pattern %q is malformed: %w", c.kind, pattern, err)
		}
	}
	selects := func(entry Entry) bool {
		category, _ := path.Match(categoryPattern, entry.Category)
		name, _ := path.Match(namePattern, entry.Name)
		return category && name
	}
	var found []Entry
	if scope != "" {
		for _, entry := range c.scoped() {
			if entry.Scope == scope && selects(entry) {
				found = append(found, entry)
			}
		}
		// scoped() lists the ambiguous entries after the kept ones.
		sort.SliceStable(found, func(i, j int) bool {
			if found[i].Category != found[j].Category {
				return found[i].Category < found[j].Category
			}
			return found[i].Name < found[j].Name
		})
	} else {
		ids := make([]string, 0, len(c.ambiguous))
		for id := range c.ambiguous {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if category, name, _ := strings.Cut(id, "/"); selects(Entry{Category: category, Name: name}) {
				return nil, c.ambiguityError(id)
			}
		}
		for _, entry := range c.entries {
			if selects(entry) {
				found = append(found, entry)
			}
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("%s pattern %q matches nothing here (available: %s)", c.kind, pattern, availableText(c.IDs()))
	}
	return found, nil
}
