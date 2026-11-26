package native

import (
	"log/slog"
	"path/filepath"
)

// SubagentRunSnapshot is the read-only identity of one sub-agent run: what profile_info
// reports about it. Dir is the run's transcript folder (empty until it exists) and WorktreeDir
// the folder of its isolated git worktree while that exists (empty for any other run).
type SubagentRunSnapshot struct {
	ID          string
	Owner       string
	Agent       string
	Dir         string
	WorktreeDir string
}

// InspectRun returns the snapshot of the run this manager holds under id, whatever its
// owner: the caller checks who may see it. found is false for an empty id, a nil manager and
// a run the manager does not hold. It changes nothing.
func (m *SubagentManager) InspectRun(id string) (SubagentRunSnapshot, bool) {
	if m == nil || id == "" {
		return SubagentRunSnapshot{}, false
	}
	run := m.byID(id)
	if run == nil {
		return SubagentRunSnapshot{}, false
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	snapshot := SubagentRunSnapshot{ID: run.id, Owner: run.owner, Agent: run.agent, Dir: run.dir}
	if run.worktree != nil {
		snapshot.WorktreeDir = run.worktree.Path
	}
	return snapshot, true
}

// LoadSubagentManifest reads the manifest of one run from <storageDir>/.runs/<id>.json,
// which is how a run of a profile with no live manager (or one finished before a restart) is
// found. Only a well-formed run id is looked up, so nothing outside the manifest folder is
// read, and the folder is never scanned. found is false when the manifest is absent or
// unreadable.
func LoadSubagentManifest(storageDir, id string) (SubagentRunSnapshot, bool) {
	if storageDir == "" || !subagentManifestName.MatchString(id+".json") {
		return SubagentRunSnapshot{}, false
	}
	root := filepath.Clean(storageDir)
	store := &subagentStore{dir: filepath.Join(root, subagentManifestDir), root: root, logger: slog.New(slog.DiscardHandler)}
	manifest, err := store.read(filepath.Join(store.dir, id+".json"), id)
	if err != nil {
		return SubagentRunSnapshot{}, false
	}
	snapshot := SubagentRunSnapshot{ID: manifest.ID, Owner: manifest.Owner, Agent: manifest.Agent, Dir: manifest.Dir}
	if manifest.Worktree != nil {
		snapshot.WorktreeDir = manifest.Worktree.Path
	}
	return snapshot, true
}
