package native

import (
	"log/slog"
	"path/filepath"
)

// SubagentRunSnapshot is the read-only identity of one sub-agent run: what profile_info
// reports about it. Dir is the run's transcript folder (empty until it exists) and WorktreeDir
// the working folder of its isolated git worktree, which is the run's cwd, while the worktree
// exists (empty for any other run and once the worktree is cleaned up).
type SubagentRunSnapshot struct {
	ID          string
	Owner       string
	Agent       string
	Dir         string
	WorktreeDir string
	// State is the run's lifecycle state, one of the seven run states.
	State string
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
	snapshot := SubagentRunSnapshot{ID: run.id, Owner: run.owner, Agent: run.agent, Dir: run.dir, State: run.state}
	snapshot.WorktreeDir = worktreeWorkingDir(run.worktree)
	return snapshot, true
}

// worktreeWorkingDir is the folder a run of this worktree works in (its Workspace, the session's
// working folder inside the tree, else the tree itself), or "" when the tree is gone (Path is
// cleared once it is cleaned up).
func worktreeWorkingDir(tree *subagentWorktree) string {
	switch {
	case tree == nil || tree.Path == "":
		return ""
	case tree.Workspace != "":
		return tree.Workspace
	}
	return tree.Path
}

// LoadSubagentManifest reads the manifest of one run from <storageDir>/.runs/<id>.json,
// which is how a run of a profile with no live manager (or one finished before a restart) is
// found. Only a well-formed run id is looked up, so nothing outside the manifest folder is
// read, and the folder is never scanned. found is false when the manifest is absent or
// unreadable.
func LoadSubagentManifest(storageDir, id string) (SubagentRunSnapshot, bool) {
	manifest, ok := loadSubagentManifestRecord(storageDir, id)
	if !ok {
		return SubagentRunSnapshot{}, false
	}
	return SubagentRunSnapshot{ID: manifest.ID, Owner: manifest.Owner, Agent: manifest.Agent, Dir: manifest.Dir, WorktreeDir: worktreeWorkingDir(manifest.Worktree), State: manifest.State}, true
}

// loadSubagentManifestRecord reads <storageDir>/.runs/<id>.json; ok is false for a malformed id and an
// absent or unreadable manifest.
func loadSubagentManifestRecord(storageDir, id string) (subagentManifest, bool) {
	if storageDir == "" || !subagentManifestName.MatchString(id+".json") {
		return subagentManifest{}, false
	}
	root := filepath.Clean(storageDir)
	store := &subagentStore{dir: filepath.Join(root, subagentManifestDir), root: root, logger: slog.New(slog.DiscardHandler)}
	manifest, err := store.read(filepath.Join(store.dir, id+".json"), id)
	if err != nil {
		return subagentManifest{}, false
	}
	return manifest, true
}
