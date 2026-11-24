package native

import "sort"

// list returns the retained runs of one session, newest first.
func (m *SubagentManager) list(owner string) []subagentRunView {
	runs := m.ownedRuns(owner)
	views := make([]subagentRunView, 0, len(runs))
	for _, run := range runs {
		views = append(views, run.view())
	}
	sort.Slice(views, func(i, j int) bool {
		if !views[i].startedAt.Equal(views[j].startedAt) {
			return views[i].startedAt.After(views[j].startedAt)
		}
		return views[i].id < views[j].id
	})
	return views
}
