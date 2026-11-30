package native

import (
	"sort"
	"time"
)

// SubagentRunInfo is one sub-agent run as the remote API lists it: what a peer may see of it, plus
// Dir, the run's own folder, which the host reads the run's usage from and never sends.
type SubagentRunInfo struct {
	ID, Owner, Agent, State, ResumedFrom string
	StartedAt, EndedAt                   time.Time
	Dir                                  string
}

// ListRuns returns the runs this manager holds that owner started, whatever their state, oldest
// start first. A manager serves one storage directory, whose runs other sessions and profiles
// share, so the owner filter is what keeps a list to one session's profile. It changes nothing.
func (m *SubagentManager) ListRuns(owner string) []SubagentRunInfo {
	if m == nil {
		return nil
	}
	runs := m.ownedRuns(owner)
	list := make([]SubagentRunInfo, 0, len(runs))
	for _, run := range runs {
		run.mu.Lock()
		list = append(list, SubagentRunInfo{
			ID: run.id, Owner: run.owner, Agent: run.agent, State: run.state, ResumedFrom: run.resumedFrom,
			StartedAt: run.startedAt, EndedAt: run.endedAt, Dir: run.dir,
		})
		run.mu.Unlock()
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].StartedAt.Equal(list[j].StartedAt) {
			return list[i].StartedAt.Before(list[j].StartedAt)
		}
		return list[i].ID < list[j].ID
	})
	return list
}

// InspectRunInfo is InspectRun with the run's start, end and resume source: the same lookup in the
// live manager, whatever the owner, and false for a nil manager or an unknown id.
func (m *SubagentManager) InspectRunInfo(id string) (SubagentRunInfo, bool) {
	if m == nil || id == "" {
		return SubagentRunInfo{}, false
	}
	run := m.byID(id)
	if run == nil {
		return SubagentRunInfo{}, false
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	return SubagentRunInfo{
		ID: run.id, Owner: run.owner, Agent: run.agent, State: run.state, ResumedFrom: run.resumedFrom,
		StartedAt: run.startedAt, EndedAt: run.endedAt, Dir: run.dir,
	}, true
}

// LoadSubagentManifestInfo is LoadSubagentManifest with the run's start, end and resume source.
func LoadSubagentManifestInfo(storageDir, id string) (SubagentRunInfo, bool) {
	manifest, ok := loadSubagentManifestRecord(storageDir, id)
	if !ok {
		return SubagentRunInfo{}, false
	}
	return SubagentRunInfo{
		ID: manifest.ID, Owner: manifest.Owner, Agent: manifest.Agent, State: manifest.State, ResumedFrom: manifest.ResumedFrom,
		StartedAt: manifest.StartedAt, EndedAt: manifest.EndedAt, Dir: manifest.Dir,
	}, true
}
