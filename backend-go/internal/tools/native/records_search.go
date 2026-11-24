package native

import (
	"strings"
)

// recordsSearchTerms splits a query into lower-case words; the task list uses it.
func recordsSearchTerms(query string) []string {
	return strings.Fields(strings.ToLower(query))
}
