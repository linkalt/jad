package native

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// subagentManifestVersion is the version written into every manifest. A manifest of
// another version is skipped, not guessed at.
const subagentManifestVersion = 1

// subagentManifestDir is the folder of run manifests under the storage directory. It
// sits beside the per-child transcript folders and holds only small JSON files.
const subagentManifestDir = ".runs"

var subagentManifestName = regexp.MustCompile(`^(sub_[0-9a-f]{8})\.json$`)

// subagentManifest is what survives a restart about one run. It holds no answer: the
// answer is already in the child's transcript, and is read back from there.
type subagentManifest struct {
	Tags    []string `json:"tags,omitempty"`
	Version int      `json:"version"`
	ID      string   `json:"id"`
	Owner   string   `json:"owner"`
	// Session and Root are the session of the run tree and its top-level run. A manifest
	// that predates them has none, and such a run keeps the owner as its only key.
	Session   string    `json:"session,omitempty"`
	Root      string    `json:"root,omitempty"`
	Agent     string    `json:"agent"`
	Task      string    `json:"task"`
	TimeoutMS int64     `json:"timeout_ms"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Rounds    int       `json:"rounds,omitempty"`
	Tokens    int64     `json:"tokens,omitempty"`
	Dir       string    `json:"dir,omitempty"`
	Cut       bool      `json:"cut,omitempty"`
	Changes   bool      `json:"changes,omitempty"`
	// Files are the files the child's write and edit changed, FilesOmitted how many more
	// there were than the list keeps.
	Files        []subagentFileChange `json:"files,omitempty"`
	FilesOmitted int                  `json:"files_omitted,omitempty"`
	Tracked      bool                 `json:"tracked,omitempty"`
	// Worktree is the git worktree of a run with isolation worktree: the branch that holds
	// its changes. Absent for any other run.
	Worktree *subagentWorktree `json:"worktree,omitempty"`
	// MCPProcesses are the stdio MCP server processes of the run's own servers that were running
	// when the manifest was written; a run's end empties it once they are stopped. Recovery kills
	// what a stopped server left of them (reapMCPProcesses) before it collects the run's worktree.
	MCPProcesses []mcpProcess `json:"mcp_processes,omitempty"`
	// Sandbox is the sandbox template the call picked with its sandbox argument; a resume that
	// names none runs in it again. Absent for a run in its agent's own environment.
	Sandbox string `json:"sandbox,omitempty"`
	// Config is the fingerprint of the agent definition the run started with; see
	// subagentFingerprint. Absent in a manifest written before it existed, and then no
	// config note is made.
	Config string `json:"config,omitempty"`
	// ResumedFrom is the run this one was resumed from; empty for a run that was not.
	ResumedFrom string `json:"resumed_from,omitempty"`
	// ResumedConfig is the source run's fingerprint at the time of the resume; the config note
	// is rebuilt from it and Config after a restart. Empty when the source had none.
	ResumedConfig string `json:"resumed_config,omitempty"`
	// Caller is the remote caller the run was started for; empty for a local run. A remote
	// resume after a restart still checks it.
	Caller string `json:"caller,omitempty"`
	// RemoteID is the remote run id ("rr_…") the remote API minted for the run it started; empty
	// for a local run, and in a manifest written before it existed. With Caller it lets a remote
	// resume after a restart name the run by that id (SubagentManager.RestoredRemoteRuns).
	RemoteID string `json:"remote_id,omitempty"`
	// Server is the process that last wrote the manifest. A manifest without it comes
	// from a version that did not record one and is treated as owned by no live server.
	Server *serverIdentity `json:"server,omitempty"`
	// Depth is the run's AgentDepth (1 for a top-level sub-agent) and ChainDepth the depth
	// across both kinds of run its calls had (ExecutionContext.ChainDepth), which max_depth is
	// checked on; Lineage is the run lineage of the call that started it. Absent in a manifest
	// written before they existed.
	Depth      int      `json:"depth,omitempty"`
	ChainDepth int      `json:"chain_depth,omitempty"`
	Lineage    []string `json:"lineage,omitempty"`
}

// subagentStore keeps one manifest file per run. Writes are best effort: a run goes on
// when its manifest cannot be written, and the failure is logged.
type subagentStore struct {
	dir    string // the manifest folder
	root   string // the storage directory; a run's transcript must lie inside it
	logger *slog.Logger
	// identity is written into every manifest, so another server that starts on the same
	// directory can tell that these runs are still going.
	identity serverIdentity
	mu       sync.Mutex
}

func newSubagentStore(storageDir string, logger *slog.Logger) *subagentStore {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	root := filepath.Clean(storageDir)
	return &subagentStore{dir: filepath.Join(root, subagentManifestDir), root: root, logger: logger, identity: currentServerIdentity()}
}

// save writes the run's current state. The snapshot is taken while holding the store
// lock, so the file on disk is always the newest state that any caller saw.
func (s *subagentStore) save(run *subagentRun) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	manifest := run.manifest()
	manifest.Server = &s.identity
	if err := s.write(manifest); err != nil {
		s.logger.Warn("save sub-agent run manifest", "run", run.id, "error", err)
	}
}

func (s *subagentStore) write(manifest subagentManifest) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(s.dir, "run-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := temporary.Write(append(encoded, '\n')); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, filepath.Join(s.dir, manifest.ID+".json"))
}

// remove deletes a run's manifest. The child's transcript folder is left alone.
func (s *subagentStore) remove(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(filepath.Join(s.dir, id+".json")); err != nil && !os.IsNotExist(err) {
		s.logger.Warn("remove sub-agent run manifest", "run", id, "error", err)
	}
	_ = os.Remove(filepath.Join(s.dir, id+subagentAdoptionLockSuffix))
}

// subagentAdoptionLockSuffix names a manifest's adoption lock file, <id>.json.lock, beside it
// (the manifest itself is replaced by rename, which would leave a lock on its old inode). It is
// made the first time a server adopts the run and removed with the manifest.
const subagentAdoptionLockSuffix = ".json.lock"

// subagentAdoptionStep, when set, is called with "lock" before a manifest's adoption lock is
// tried and "locked" once it is held; it is a variable so a test can hold one server inside
// the adoption while another starts.
var subagentAdoptionStep func(step, id string)

// adopt takes the adoption lock of a manifest that recovery is to change (a run a restart left
// going, or one whose worktree is still to collect) and reads the manifest again under it, so
// that of servers starting together on one folder a single one adopts the run: false, with no
// lock, when another process holds it, the manifest is gone or unreadable now, or a live server
// other than this one wrote it meanwhile (the winner, which owns the run now). The caller
// closes the lock once its changes are saved. A lock file that cannot be made leaves the run
// adopted without one, as before the lock existed.
func (s *subagentStore) adopt(manifest subagentManifest) (subagentManifest, *os.File, bool) {
	path := filepath.Join(s.dir, manifest.ID+".json")
	if step := subagentAdoptionStep; step != nil {
		step("lock", manifest.ID)
	}
	lock, err := lockRecord(filepath.Join(s.dir, manifest.ID+subagentAdoptionLockSuffix))
	if err != nil {
		s.logger.Warn("adopt a sub-agent run without its lock", "run", manifest.ID, "error", err)
		return manifest, nil, true
	}
	if lock == nil {
		s.logger.Info("leave a sub-agent run another server is adopting alone", "run", manifest.ID)
		return subagentManifest{}, nil, false
	}
	if step := subagentAdoptionStep; step != nil {
		step("locked", manifest.ID)
	}
	fresh, err := s.read(path, manifest.ID)
	if err != nil || (fresh.Server != nil && foreignServerAlive(s.identity, *fresh.Server)) {
		_ = lock.Close()
		return subagentManifest{}, nil, false
	}
	return fresh, lock, true
}

// load reads every manifest. A file that is unreadable, of another version, named
// differently from the id it holds, or in a state this code does not know is skipped
// and logged. A transcript path outside the storage directory is dropped, so a
// manifest cannot point the reader at another file.
func (s *subagentStore) load() []subagentManifest {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if !os.IsNotExist(err) {
			s.logger.Warn("read sub-agent run manifests", "dir", s.dir, "error", err)
		}
		return nil
	}
	var manifests []subagentManifest
	for _, entry := range entries {
		match := subagentManifestName.FindStringSubmatch(entry.Name())
		if match == nil || entry.IsDir() {
			continue
		}
		manifest, err := s.read(filepath.Join(s.dir, entry.Name()), match[1])
		if err != nil {
			s.logger.Warn("skip sub-agent run manifest", "file", entry.Name(), "error", err)
			continue
		}
		manifests = append(manifests, manifest)
	}
	return manifests
}

func (s *subagentStore) read(path, id string) (subagentManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return subagentManifest{}, err
	}
	var manifest subagentManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return subagentManifest{}, err
	}
	switch {
	case manifest.Version != subagentManifestVersion:
		return subagentManifest{}, fmt.Errorf("version %d is not %d", manifest.Version, subagentManifestVersion)
	case manifest.ID != id:
		return subagentManifest{}, fmt.Errorf("holds id %q", manifest.ID)
	case !knownSubagentRunState(manifest.State):
		return subagentManifest{}, fmt.Errorf("unknown state %q", manifest.State)
	case manifest.StartedAt.IsZero():
		return subagentManifest{}, fmt.Errorf("has no start time")
	}
	if manifest.Dir != "" && !s.inside(manifest.Dir) {
		s.logger.Warn("drop sub-agent transcript outside the storage directory", "run", id, "dir", manifest.Dir)
		manifest.Dir = ""
	}
	return manifest, nil
}

func (s *subagentStore) inside(dir string) bool { return insideDirectory(s.root, dir) }

// insideDirectory reports whether dir lies strictly below root.
func insideDirectory(root, dir string) bool {
	relative, err := filepath.Rel(root, filepath.Clean(dir))
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// transcriptFolderUnder reports whether dir is a child's transcript folder directly
// under the storage directory: one path element below it, and not the manifest folder.
// Only such a folder is ever deleted, so a bad manifest cannot aim a delete elsewhere.
func transcriptFolderUnder(root, dir string) bool {
	if root == "" || dir == "" || !insideDirectory(root, dir) {
		return false
	}
	relative, err := filepath.Rel(root, filepath.Clean(dir))
	return err == nil && !strings.ContainsRune(relative, filepath.Separator) && relative != subagentManifestDir
}

func knownSubagentRunState(state string) bool {
	switch state {
	case subagentRunQueued, subagentRunRunning, subagentRunDone, subagentRunFailed, subagentRunTimedOut, subagentRunStopped, subagentRunLost:
		return true
	}
	return false
}

// readSubagentManifest is where a run of another profile's storage directory has its transcript
// folder and who started it, read from the run's manifest without touching the directory.
func readSubagentManifest(storageDir, id string) (dir, owner string, found bool) {
	if storageDir == "" {
		return "", "", false
	}
	store := newSubagentStore(storageDir, nil)
	manifest, err := store.read(filepath.Join(store.dir, id+".json"), id)
	if err != nil {
		return "", "", false
	}
	return manifest.Dir, manifest.Owner, true
}

// DeleteSubagentManifests is SubagentManager.DeleteOwnersWithPrefix for a storage directory no
// manager of this server has open (a shared storage_dir not used since the start): it removes the
// manifest (and adoption lock) of every run whose owner or session key starts with prefix and,
// with deleteTranscripts, the run's transcript folder when it lies directly under storageDir. A
// manifest that keeps a worktree stays (it is the only record of those folders), and so does one
// of a run another live server still has going. It reports how many manifests it removed.
func DeleteSubagentManifests(storageDir, prefix string, deleteTranscripts bool, logger *slog.Logger) int {
	if storageDir == "" || prefix == "" {
		return 0
	}
	store := newSubagentStore(storageDir, logger)
	removed := 0
	for _, manifest := range store.load() {
		if !strings.HasPrefix(manifest.Owner, prefix) && !strings.HasPrefix(manifest.Session, prefix) {
			continue
		}
		if manifest.Worktree != nil && manifest.Worktree.Path != "" {
			continue
		}
		going := manifest.State == subagentRunQueued || manifest.State == subagentRunRunning
		if going && manifest.Server != nil && foreignServerAlive(store.identity, *manifest.Server) {
			continue
		}
		store.remove(manifest.ID)
		removed++
		if deleteTranscripts && transcriptFolderUnder(store.root, manifest.Dir) {
			if err := os.RemoveAll(manifest.Dir); err != nil {
				store.logger.Warn("delete sub-agent transcript folder", "dir", manifest.Dir, "error", err)
			}
		}
	}
	return removed
}

// subagentRunIDs lists the runs that have a manifest in a storage directory.
func subagentRunIDs(storageDir string) []string {
	if storageDir == "" {
		return nil
	}
	var ids []string
	for _, manifest := range newSubagentStore(storageDir, nil).load() {
		ids = append(ids, manifest.ID)
	}
	return ids
}
