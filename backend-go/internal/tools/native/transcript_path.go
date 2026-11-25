package native

import (
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// subagentPathPrefix is the start of the subagent: path of a run of target: the profile written as
// its local path without the local: prefix, so subagent:<workspace>/<session>/<category>/<name>/
// (subagent:<session>/<category>/<name>/ when the source names no workspace).
func subagentPathPrefix(target TranscriptTarget) string {
	return "subagent:" + strings.TrimPrefix(profileCanonicalPath(target), sessionfs.LocalPrefix) + "/"
}

// nearestTranscriptNames puts the names that share the longest start with query, or contain it,
// first, then the rest in order, and cuts the list at limit.
func nearestTranscriptNames(query string, names []string, limit int) []string {
	query = strings.ToLower(query)
	score := func(name string) int {
		name = strings.ToLower(name)
		if query != "" && strings.Contains(name, query) {
			return len(query) + 1
		}
		common := 0
		for common < len(name) && common < len(query) && name[common] == query[common] {
			common++
		}
		return common
	}
	sorted := append([]string(nil), names...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if a, b := score(sorted[i]), score(sorted[j]); a != b {
			return a > b
		}
		return sorted[i] < sorted[j]
	})
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}
	return sorted
}
