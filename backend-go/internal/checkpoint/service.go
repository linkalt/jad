package checkpoint

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionlock"
)

// File names under the session staging directory.
const (
	MetadataFile     = "checkpoints.json"
	GitDirectoryName = "checkpoints.git"

	schemaVersion = 1
	refPrefix     = "refs/checkpoints/"
	// maxGitOutputBytes is the largest single git output accepted: a listing or
	// diff of a workspace at the file-count ceiling.
	maxGitOutputBytes = 256 * 1024 * 1024
	// backupFilePattern matches backups write and edit leave beside their file;
	// restoring must not roll the safety copies back.
	backupFilePattern = "*.bak-[0-9]*-*"
)

// Kinds and states of a checkpoint record.
const (
	KindRun        = "run"
	KindPreRestore = "pre_restore"

	StateOpen     = "open"
	StateComplete = "complete"
	StateSkipped  = "skipped"
	StateFailed   = "failed"
	// StateInterrupted is never stored: List reports it for a record that is still
	// open while no run of the session is live (the server stopped mid-run).
	StateInterrupted = "interrupted"

	// InterruptedWarning is shown for a record cut short; BeforeTree is kept, so a
	// full restore still works.
	InterruptedWarning = "The run ended without recording its end (the server stopped or crashed)."
)

// Restore modes.
const (
	ModeSafe = "safe"
	ModeFull = "full"
)

// Record is one checkpoint. The JSON shape is shared with the TypeScript backend.
type Record struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	TurnID      string `json:"turn_id"`
	SessionTurn int64  `json:"session_turn"`
	CreatedAt   string `json:"created_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
	State       string `json:"state"`
	// BeforeTree is the workspace before the run changed it; empty when the
	// snapshot was skipped or failed.
	BeforeTree string `json:"before_tree,omitempty"`
	// AfterTree is the workspace when the run ended; empty while the run is open
	// or when it ended abnormally.
	AfterTree       string `json:"after_tree,omitempty"`
	FileCount       *int   `json:"file_count,omitempty"`
	RepositoryBytes *int64 `json:"repository_bytes,omitempty"`
	// Warning says why a snapshot was skipped or failed, or what a restore did.
	Warning string `json:"warning,omitempty"`
	// RestoredFrom is, for a pre_restore record, the checkpoint that was restored.
	RestoredFrom string `json:"restored_from,omitempty"`
}

// RestoreResult is what a restore (or a dry run of one) did.
type RestoreResult struct {
	CheckpointID string   `json:"checkpoint_id"`
	Mode         string   `json:"mode"`
	DryRun       bool     `json:"dry_run"`
	Restored     []string `json:"restored"`
	Deleted      []string `json:"deleted"`
	Conflicts    []string `json:"conflicts"`
	// UndoCheckpointID names the checkpoint that undoes this restore; absent for
	// a dry run or when nothing changed.
	UndoCheckpointID string `json:"undo_checkpoint_id,omitempty"`
	// Warning is set when the restore could not cover part of the workspace.
	Warning string `json:"warning,omitempty"`
}

// RestoreOptions selects a dry run and a mode; an empty Mode takes the setting's default.
type RestoreOptions struct {
	DryRun bool
	Mode   string
}

// Error codes of Error.
const (
	CodeNotFound    = "not_found"
	CodeConflict    = "conflict"
	CodeUnavailable = "unavailable"
)

// Error is a refusal the caller can turn into a response: not_found, conflict or unavailable.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// skipped marks a snapshot that was not taken on purpose (a limit), as opposed to one that failed.
type skipped struct{ reason string }

func (s *skipped) Error() string { return s.reason }

// Options configure a Service.
type Options struct {
	Settings sessionfs.CheckpointSettings
	// Workspace is the directory the agent works in; its files are what a checkpoint covers.
	Workspace string
	// StagingDir holds checkpoints.json and checkpoints.git.
	StagingDir string
	// HarnessPaths are absolute paths owned by the harness that may sit inside the
	// workspace and must never be snapshotted.
	HarnessPaths []string
	// RestoreKeep are absolute paths a restore never writes or deletes, even from a checkpoint
	// taken before they were left out of snapshots: in the workspace layout (v2) the protected
	// profile folders (SessionConfig.SelfEditPaths), which checkpoints do not manage. They are
	// among HarnessPaths as well, so new snapshots leave them out.
	RestoreKeep []string
	// Durability is the session's persistence durability: process, turn or strict.
	Durability string
	Logger     *slog.Logger
}

// Service is the checkpoint service of one session.
type Service struct {
	options      Options
	metadataPath string
	git          *shadowGit
	logger       *slog.Logger
	// gate serializes the git work and the metadata file of the staging directory:
	// no git command of one operation runs while another operation's is in flight.
	gate *sync.Mutex
	// mu guards the in-memory state only (gcPending); it is never held across git.
	mu   *sync.Mutex
	size *repoSize
	// gcPending is set under mu by a prune that dropped records while the
	// repository was over a quarter of max_total_bytes; the run's Finish, or a
	// Begin that opened no checkpoint, starts the gc once mu is released.
	gcPending bool
	// reclaiming tracks the background gc, so a test can wait for the one a run
	// started before it measures the repository.
	reclaiming sync.WaitGroup
}

// repoSize is the last measured size of one private repository, shared by the
// services of a staging directory and only touched under their mutex. A capture
// gates on it instead of running count-objects again; the measurement after each
// snapshot refreshes it, so between measurements the gate lags the repository by
// at most commitObjectAllowance per commit written.
type repoSize struct {
	bytes int64
	known bool
}

// commitObjectAllowance is added to the cached size per commit written (one loose object's disk block).
const commitObjectAllowance = 4096

// reclaimSizeDivisor is the share of max_total_bytes at which a prune that dropped
// records is followed by a gc: a quarter. Below it the objects the dropped refs
// leave behind are a small part of what the size gate counts, so a gc would cost
// more than it frees; above it most of the repository is garbage. DECISIONS.md
// ("Pruning is followed by a gc") records the measurement behind the number.
const reclaimSizeDivisor = 4

var repoSizes sync.Map

// gates serialize the git work of services that share one staging directory, so a
// run's snapshots and a restore never interleave their git commands. locks back
// the mutex, which guards only the in-memory state and is never held across git.
var gates sync.Map
var locks sync.Map

// NewService builds the service for the given options.
func NewService(options Options) *Service {
	gate, _ := gates.LoadOrStore(filepath.Clean(options.StagingDir), &sync.Mutex{})
	mutex, _ := locks.LoadOrStore(filepath.Clean(options.StagingDir), &sync.Mutex{})
	size, _ := repoSizes.LoadOrStore(filepath.Clean(options.StagingDir), &repoSize{})
	return &Service{
		options:      options,
		metadataPath: filepath.Join(options.StagingDir, MetadataFile),
		git: &shadowGit{
			gitDir:    filepath.Join(options.StagingDir, GitDirectoryName),
			workDir:   options.Workspace,
			binary:    options.Settings.GitBinary,
			timeout:   time.Duration(options.Settings.TimeoutMS) * time.Millisecond,
			maxOutput: maxGitOutputBytes,
		},
		logger: logging.Or(options.Logger),
		gate:   gate.(*sync.Mutex),
		mu:     mutex.(*sync.Mutex),
		size:   size.(*repoSize),
	}
}

// ForSession builds the service of a session from its resolved settings.
func ForSession(config sessionfs.SessionConfig, logger *slog.Logger) *Service {
	return NewService(Options{
		Settings:     config.Checkpoint,
		Workspace:    config.WorkingDir,
		StagingDir:   config.StagingDir,
		HarnessPaths: HarnessPaths(config),
		RestoreKeep:  selfEditPaths(config),
		Durability:   config.Persistence.Durability,
		Logger:       logger,
	})
}

// Enabled reports whether the session records checkpoints.
func (s *Service) Enabled() bool { return s.options.Settings.Enabled }

// SnapshotOn is "first_mutation" or "run_start".
func (s *Service) SnapshotOn() string { return s.options.Settings.SnapshotOn }

// IncludeMCPTools reports whether a call to an MCP tool counts as a change.
func (s *Service) IncludeMCPTools() bool { return s.options.Settings.IncludeMCPTools }

// ---- exclusions ------------------------------------------------------------

func escapeGitPattern(path string) string {
	var escaped strings.Builder
	for _, character := range path {
		switch character {
		case '\\', '*', '?', '[', ']':
			escaped.WriteByte('\\')
		}
		escaped.WriteRune(character)
	}
	result := escaped.String()
	if strings.HasPrefix(result, "!") || strings.HasPrefix(result, "#") {
		result = `\` + result
	}
	return result
}

// ExclusionPatterns are the patterns kept out of the private repository: harness
// files inside the workspace, and the backups write and edit make.
func ExclusionPatterns(workspace string, harnessPaths []string) []string {
	patterns := []string{backupFilePattern}
	seen := map[string]bool{backupFilePattern: true}
	for _, path := range harnessPaths {
		inside, ok := insideWorkspace(workspace, path)
		if !ok {
			continue
		}
		pattern := "/" + escapeGitPattern(inside)
		if !seen[pattern] {
			seen[pattern] = true
			patterns = append(patterns, pattern)
		}
	}
	return patterns
}

// insideWorkspace is path relative to workspace with slashes, as a tree names it; false when
// path is the workspace itself or lies outside it.
func insideWorkspace(workspace, path string) (string, bool) {
	inside, err := filepath.Rel(workspace, path)
	if err != nil || inside == "" || inside == "." || strings.HasPrefix(inside, "..") || filepath.IsAbs(inside) {
		return "", false
	}
	return filepath.ToSlash(inside), true
}

// selfEditPaths are the session's SelfEditPaths, each also as the workspace names it when the
// workspace is reached through a link: snapshots and restores name paths relative to the
// workspace as written, so a folder known only by its real path would not be left out.
func selfEditPaths(config sessionfs.SessionConfig) []string {
	if len(config.SelfEditPaths) == 0 || config.WorkingDir == "" {
		return nil
	}
	workspace := filepath.Clean(config.WorkingDir)
	realWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		realWorkspace = workspace
	}
	var paths []string
	for _, path := range config.SelfEditPaths {
		path = filepath.Clean(path)
		paths = append(paths, path)
		real := path
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			real = resolved
		} else if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			real = filepath.Join(parent, filepath.Base(path))
		}
		if inside, ok := insideWorkspace(realWorkspace, real); ok {
			if named := filepath.Join(workspace, filepath.FromSlash(inside)); named != path {
				paths = append(paths, named)
			}
		}
	}
	return paths
}

// HarnessPaths are the absolute harness-owned paths of a session that may fall inside its workspace.
func HarnessPaths(config sessionfs.SessionConfig) []string {
	storage := config.StoragePaths
	candidates := []string{
		config.StagingDir, config.MessagesPath, config.MessagesBackupPath, config.SettingPath, config.ModelPath,
		storage.Messages, storage.MessagesBackup, storage.CompactionCache, storage.UsageCache,
		storage.CursorCache, storage.RunErrorCache, storage.Staging, storage.HTTPDebug, storage.ToolStorage,
		config.UsageCachePath, sessionfs.UsageBaselinePath(config.UsageCachePath),
	}
	// A profile's own model is read with its base: the base is the model file like ModelPath.
	candidates = append(candidates, config.ModelSourceFiles(config.ModelPath)[1:]...)
	if config.ExtensionTask != nil {
		candidates = append(candidates, config.ExtensionTask.StorageDir)
	}
	if config.ExtensionRecords != nil {
		candidates = append(candidates, config.ExtensionRecords.StorageDir)
	}
	if config.NativeSubagent != nil {
		candidates = append(candidates, config.NativeSubagent.StorageDir)
	}
	if config.ExtensionCodeContext != nil {
		candidates = append(candidates, config.ExtensionCodeContext.StorageDir)
	}
	if config.NativeExec != nil {
		candidates = append(candidates, config.NativeExec.Child.Spill.StorageDir)
	}
	if config.NativeToolSmith != nil {
		candidates = append(candidates, config.NativeToolSmith.Child.Spill.StorageDir)
	}
	// The protected profile folders (v2) are not snapshotted: checkpoints do not manage them.
	candidates = append(candidates, selfEditPaths(config)...)
	// The session's state folder is harness-owned unless the workspace is that folder.
	if config.StateDir != "" && filepath.Clean(config.StateDir) != filepath.Clean(config.WorkingDir) {
		candidates = append(candidates, config.StateDir)
	}
	// The lock file sits beside the session file; a restore replacing it would change its inode.
	if config.SettingPath != "" {
		if lock, err := sessionlock.PathFor(config.SettingPath); err == nil {
			candidates = append(candidates, lock)
		}
	}
	paths := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(config.WorkingDir, candidate)
		}
		paths = append(paths, filepath.Clean(candidate))
	}
	return paths
}

// ---- metadata --------------------------------------------------------------

func (s *Service) readAll() []Record {
	data, err := os.ReadFile(s.metadataPath)
	if err != nil {
		return nil
	}
	var document struct {
		Checkpoints []Record `json:"checkpoints"`
	}
	if json.Unmarshal(data, &document) != nil {
		// A damaged file only loses the list; the snapshots stay in the private repository.
		return nil
	}
	return document.Checkpoints
}

func (s *Service) writeAll(records []Record) error {
	if records == nil {
		records = []Record{}
	}
	encoded, err := json.Marshal(struct {
		SchemaVersion int      `json:"schema_version"`
		Checkpoints   []Record `json:"checkpoints"`
	}{schemaVersion, records})
	if err != nil {
		return err
	}
	if err := privateDir(filepath.Dir(s.metadataPath)); err != nil {
		return err
	}
	return writeFileAtomic(s.metadataPath, append(encoded, '\n'), s.options.Durability)
}

func writeFileAtomic(path string, data []byte, durability string) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if durability != "process" {
		if err := file.Sync(); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	if durability == "strict" {
		// Best effort: the file is already renamed into place; some filesystems cannot sync a directory.
		if directory, err := os.Open(filepath.Dir(path)); err == nil {
			_ = directory.Sync()
			_ = directory.Close()
		}
	}
	return nil
}

// List returns the checkpoints as stored, newest first. Reading never needs git,
// so a missing binary does not hide the list.
func (s *Service) List() []Record {
	records := s.readAll()
	listed := make([]Record, 0, len(records))
	for index := len(records) - 1; index >= 0; index-- {
		listed = append(listed, records[index])
	}
	return listed
}

// Report is List as the API shows it. A record still open while no run is live
// was cut short (the server stopped or crashed before Finish), so it is reported
// as interrupted. That is decided at read time and never written: the service is
// built per request and cannot know which runs are live, and a write here could
// race with a run that has just begun.
func (s *Service) Report(runIsLive bool) []Record {
	listed := s.List()
	if runIsLive {
		return listed
	}
	for index := range listed {
		if listed[index].State != StateOpen {
			continue
		}
		listed[index].State = StateInterrupted
		if listed[index].Warning == "" {
			listed[index].Warning = InterruptedWarning
		}
	}
	return listed
}

// ---- snapshots ---------------------------------------------------------------

func (s *Service) assertWorkspaceAllowed() error {
	workspace := filepath.Clean(s.options.Workspace)
	home, _ := os.UserHomeDir()
	if filepath.Dir(workspace) == workspace || (home != "" && workspace == filepath.Clean(home)) {
		return &skipped{fmt.Sprintf("the workspace %s is a filesystem root or the home directory; set a narrower cwd to use checkpoints", workspace)}
	}
	return nil
}

type capture struct {
	tree      string
	fileCount int
	bytes     int64
	// nested lists the nested git repositories left out of the snapshot.
	nested []string
}

// capture stages the workspace and returns its tree, or a *skipped error over a limit.
//
// protectIDs are records the over-budget recovery (reclaimToBudget) must never drop:
// the record being finished or restored and a restore's open undo record.
func (s *Service) capture(ctx context.Context, protectIDs ...string) (capture, error) {
	if err := s.assertWorkspaceAllowed(); err != nil {
		return capture{}, err
	}
	if _, err := os.Stat(filepath.Join(s.git.gitDir, "HEAD")); err != nil {
		s.size.known = false
	}
	if err := s.git.prepare(ctx, ExclusionPatterns(s.options.Workspace, s.options.HarnessPaths)); err != nil {
		return capture{}, err
	}
	measured := false
	if !s.size.known {
		bytes, err := s.git.repositoryBytes(ctx)
		if err != nil {
			return capture{}, err
		}
		s.size.bytes, s.size.known, measured = bytes, true, true
	}
	if s.size.bytes > s.options.Settings.MaxTotalBytes {
		bytes, fits, err := s.reclaimToBudget(ctx, measured, protectIDs)
		if err != nil {
			return capture{}, err
		}
		if !fits {
			return capture{}, &skipped{fmt.Sprintf("the checkpoint repository holds %d bytes, over checkpoint.max_total_bytes (%d) after trying a gc and pruning the oldest checkpoints it may drop; raise checkpoint.max_total_bytes", bytes, s.options.Settings.MaxTotalBytes)}
		}
	}
	over, nested, err := s.git.exceedsFiles(ctx, s.options.Settings.MaxFiles)
	if err != nil {
		return capture{}, err
	}
	if over {
		return capture{}, &skipped{fmt.Sprintf("the workspace has more than %d files, over checkpoint.max_files (%d)", s.options.Settings.MaxFiles, s.options.Settings.MaxFiles)}
	}
	// The snapshot writes objects, so the cached size is stale until re-measured below.
	s.size.known = false
	tree, fileCount, err := s.git.snapshot(ctx, nested, workspacePaths(s.options.Workspace, s.options.RestoreKeep))
	if err != nil {
		return capture{}, err
	}
	if int64(fileCount) > s.options.Settings.MaxFiles {
		return capture{}, &skipped{fmt.Sprintf("the workspace has %d files, over checkpoint.max_files (%d)", fileCount, s.options.Settings.MaxFiles)}
	}
	size, err := s.git.repositoryBytes(ctx)
	if err != nil {
		return capture{}, err
	}
	s.size.bytes, s.size.known = size, true
	return capture{tree: tree, fileCount: fileCount, bytes: size, nested: nested}, nil
}

func (s *Service) keep(ctx context.Context, id, suffix, tree, message string) error {
	commit, err := s.git.commit(ctx, tree, message)
	if err != nil {
		return err
	}
	if s.size.known {
		s.size.bytes += commitObjectAllowance
	}
	return s.git.setRef(ctx, refPrefix+id+"-"+suffix, commit)
}

// prune drops the records beyond max_checkpoints and the refs that name their
// snapshots. It reports how many records it dropped: the objects those refs kept
// alive stay in the repository until a gc.
func (s *Service) prune(records []Record) ([]Record, int) {
	excess := int64(len(records)) - s.options.Settings.MaxCheckpoints
	if excess <= 0 {
		return records, 0
	}
	s.dropRefs(records[:excess])
	return records[excess:], int(excess)
}

// dropRefs deletes the refs that name the snapshots of dropped records.
func (s *Service) dropRefs(dropped []Record) {
	for _, record := range dropped {
		for _, suffix := range []string{"before", "after"} {
			_ = s.git.deleteRef(context.Background(), refPrefix+record.ID+"-"+suffix)
		}
	}
}

// reclaimToBudget is what a capture does before it refuses a repository over
// max_total_bytes: it re-measures a cached size, runs a gc without dropping any
// record (loose objects and what pruned refs left behind), and then, while the
// repository is still over, drops the oldest records in passes of 1, 2, 4, ...
// records that hold a snapshot (with the snapshot-less records before them),
// with a gc and a measurement after each pass. A record in protectIDs is never
// dropped. It stops when the repository fits, when nothing more may be dropped,
// or when a gc or the list cannot be written, so it always ends; it reports the
// last measured size and whether it fits. The caller holds the gate.
func (s *Service) reclaimToBudget(ctx context.Context, measured bool, protectIDs []string) (int64, bool, error) {
	limit := s.options.Settings.MaxTotalBytes
	if !measured {
		bytes, err := s.git.repositoryBytes(ctx)
		if err != nil {
			return 0, false, err
		}
		s.size.bytes, s.size.known = bytes, true
		if bytes <= limit {
			return bytes, true, nil
		}
	}
	start := s.size.bytes
	protected := make(map[string]bool, len(protectIDs))
	for _, id := range protectIDs {
		if id != "" {
			protected[id] = true
		}
	}
	dropped := 0
	// batch 0 is the gc alone; each later pass doubles the snapshots it drops.
	for batch := 0; ; batch = max(1, batch*2) {
		if batch > 0 {
			kept, evicted := evictOldest(s.readAll(), batch, protected)
			if len(evicted) == 0 {
				break
			}
			// The list is written first: a record must never name a snapshot whose
			// objects the gc below has already removed.
			if err := s.writeAll(kept); err != nil {
				s.logger.Error("checkpoint: cannot prune checkpoints to fit checkpoint.max_total_bytes", "error", err)
				break
			}
			s.dropRefs(evicted)
			dropped += len(evicted)
		}
		if err := s.git.gc(ctx); err != nil {
			s.logger.Warn("checkpoint: cannot reclaim the private repository", "error", err)
			break
		}
		s.size.known = false
		bytes, err := s.git.repositoryBytes(ctx)
		if err != nil {
			return 0, false, err
		}
		s.size.bytes, s.size.known = bytes, true
		if bytes <= limit {
			break
		}
	}
	if dropped > 0 || s.size.bytes < start {
		s.logger.Info("checkpoint: reclaimed the private repository over checkpoint.max_total_bytes",
			"dropped_checkpoints", dropped, "before_bytes", start, "after_bytes", s.size.bytes, "max_total_bytes", limit)
	}
	return s.size.bytes, s.size.bytes <= limit, nil
}

// evictOldest splits records into those kept and the oldest ones dropped: up to
// count records that hold a snapshot, with the snapshot-less records (skipped or
// failed) before the last of them. Protected records are always kept.
func evictOldest(records []Record, count int, protected map[string]bool) (kept, evicted []Record) {
	cut, found := -1, 0
	for position, record := range records {
		if protected[record.ID] || (record.BeforeTree == "" && record.AfterTree == "") {
			continue
		}
		cut = position
		if found++; found == count {
			break
		}
	}
	if cut < 0 {
		return records, nil
	}
	for position, record := range records {
		if position <= cut && !protected[record.ID] {
			evicted = append(evicted, record)
		} else {
			kept = append(kept, record)
		}
	}
	return kept, evicted
}

// requestReclaim asks for the gc a prune needs; Finish, or a Begin that opened no
// checkpoint, starts it once the gate is released.
func (s *Service) requestReclaim(dropped int) {
	if !s.reclaimDue(dropped) {
		return
	}
	s.mu.Lock()
	s.gcPending = true
	s.mu.Unlock()
}

// reclaimDue reports whether the objects a prune leaves behind are worth a gc:
// the measured repository size is over a quarter of max_total_bytes, so most of
// what the size gate counts is garbage rather than the checkpoints that are kept.
func (s *Service) reclaimDue(dropped int) bool {
	return dropped > 0 && s.size.known && s.size.bytes > s.options.Settings.MaxTotalBytes/reclaimSizeDivisor
}

// startPendingReclaim runs the gc a prune asked for, if any, in the background.
// The caller must have released the gate: the gc takes it again, so it
// never interleaves with a capture and never holds up the run that pruned.
func (s *Service) startPendingReclaim() {
	s.mu.Lock()
	pending := s.gcPending
	s.gcPending = false
	s.mu.Unlock()
	if !pending {
		return
	}
	s.reclaiming.Add(1)
	go func() {
		defer s.reclaiming.Done()
		s.reclaim()
	}()
}

// reclaim is `git gc --prune=now`, the only command that frees what a prune only
// unreferenced. It never fails the run: a gc that cannot run is logged, and the
// next prune asks again. A successful gc drops the cached size, because it shrinks
// the repository far more than a snapshot grows it and every service of the
// staging directory reads the same cache: without that the gate would keep
// refusing a repository gc has already emptied.
func (s *Service) reclaim() {
	s.gate.Lock()
	defer s.gate.Unlock()
	if _, err := os.Stat(filepath.Join(s.git.gitDir, "HEAD")); err != nil {
		return
	}
	if err := s.git.gc(context.Background()); err != nil {
		s.logger.Warn("checkpoint: cannot reclaim the private repository", "error", err)
		return
	}
	s.size.known = false
}

func newCheckpointID() string {
	var random [4]byte
	_, _ = rand.Read(random[:])
	return "ckpt-" + strconv.FormatInt(time.Now().UnixMilli(), 36) + "-" + hex.EncodeToString(random[:])
}

func timestamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func stateFor(err error) string {
	var skip *skipped
	if errors.As(err, &skip) {
		return StateSkipped
	}
	return StateFailed
}

// Begin records the state before a run changes anything. It never fails the run:
// a snapshot that cannot be taken is a record with a warning. The returned id is
// empty when no checkpoint is open.
func (s *Service) Begin(ctx context.Context, turnID string, sessionTurn int64) string {
	id := s.begin(ctx, turnID, sessionTurn)
	if id == "" {
		// No checkpoint is open, so no Finish will come: the gc a prune asked for
		// has to start here, once the gate is released.
		s.startPendingReclaim()
	}
	return id
}

// begin takes the checkpoint under the gate.
func (s *Service) begin(ctx context.Context, turnID string, sessionTurn int64) string {
	s.gate.Lock()
	defer s.gate.Unlock()
	record := Record{ID: newCheckpointID(), Kind: KindRun, TurnID: turnID, SessionTurn: sessionTurn, CreatedAt: timestamp(), State: StateOpen}
	if captured, err := s.capture(ctx); err != nil {
		record.State = stateFor(err)
		record.Warning = "Checkpoint not taken: " + err.Error()
		record.FinishedAt = record.CreatedAt
	} else if err := s.keep(ctx, record.ID, "before", captured.tree, "before "+turnID); err != nil {
		record.State = stateFor(err)
		record.Warning = "Checkpoint not taken: " + err.Error()
		record.FinishedAt = record.CreatedAt
	} else {
		record.BeforeTree = captured.tree
		record.FileCount = &captured.fileCount
		record.RepositoryBytes = &captured.bytes
	}
	records, dropped := s.prune(append(s.readAll(), record))
	s.requestReclaim(dropped)
	if err := s.writeAll(records); err != nil {
		// Without the record there is nothing to finish or restore later.
		s.logger.Error("checkpoint: cannot record checkpoint", "checkpoint", record.ID, "error", err)
		return ""
	}
	if record.State == StateOpen {
		return record.ID
	}
	return ""
}

// Finish records the state when the run ended. It never fails the run.
func (s *Service) Finish(id string) {
	// The deferred end of a run, so a stop that cancelled the run must not cancel it: it
	// stays bounded by timeout_ms and is what safe restore needs.
	ctx := context.Background()
	// Registered before the unlock, so the gc a prune asked for starts after the
	// gate is released (defers run in reverse order).
	defer s.startPendingReclaim()
	s.gate.Lock()
	defer s.gate.Unlock()
	if recordIndex(s.readAll(), id) < 0 {
		return
	}
	captured, err := s.capture(ctx, id)
	// Read after the capture: one over max_total_bytes may have dropped older records.
	records := s.readAll()
	index := recordIndex(records, id)
	if index < 0 {
		return
	}
	record := &records[index]
	if err == nil {
		err = s.keep(ctx, record.ID, "after", captured.tree, "after "+record.TurnID)
	}
	if err != nil {
		record.State = stateFor(err)
		record.Warning = "The end of the run was not recorded: " + err.Error()
	} else {
		record.AfterTree = captured.tree
		record.FileCount = &captured.fileCount
		record.RepositoryBytes = &captured.bytes
		record.State = StateComplete
	}
	record.FinishedAt = timestamp()
	if err := s.writeAll(records); err != nil {
		s.logger.Error("checkpoint: cannot finish checkpoint", "checkpoint", id, "error", err)
	}
}

// recordIndex is the position of the record with id, or -1.
func recordIndex(records []Record, id string) int {
	for position := range records {
		if records[position].ID == id {
			return position
		}
	}
	return -1
}

// ---- restore -------------------------------------------------------------------

type plan struct {
	restore   []TreeChange
	remove    []TreeChange
	conflicts []string
}

// workspacePaths are those of paths inside workspace, relative with slashes as a tree names them.
func workspacePaths(workspace string, paths []string) []string {
	var inside []string
	for _, path := range paths {
		if relative, ok := insideWorkspace(workspace, filepath.Clean(path)); ok {
			inside = append(inside, relative)
		}
	}
	return inside
}

// keep drops from the plan every path at, below or above (a file or link that would replace
// the folder) one of keepPaths inside workspace, and returns how many it dropped. A checkpoint
// taken before those paths were left out of snapshots still holds them; a restore leaves them.
func (p *plan) keep(workspace string, keepPaths []string) int {
	prefixes := workspacePaths(workspace, keepPaths)
	if len(prefixes) == 0 {
		return 0
	}
	touches := func(path string) bool {
		for _, prefix := range prefixes {
			if path == prefix || strings.HasPrefix(path, prefix+"/") || strings.HasPrefix(prefix, path+"/") {
				return true
			}
		}
		return false
	}
	dropped := 0
	filter := func(changes []TreeChange) []TreeChange {
		left := changes[:0]
		for _, change := range changes {
			if touches(change.Path) {
				dropped++
				continue
			}
			left = append(left, change)
		}
		return left
	}
	p.restore, p.remove = filter(p.restore), filter(p.remove)
	conflicts := p.conflicts[:0]
	for _, path := range p.conflicts {
		if touches(path) {
			dropped++
			continue
		}
		conflicts = append(conflicts, path)
	}
	p.conflicts = conflicts
	return dropped
}

func paths(changes []TreeChange) []string {
	listed := make([]string, 0, len(changes))
	for _, change := range changes {
		listed = append(listed, change.Path)
	}
	return listed
}

// Restore reverts what a checkpoint's run changed. A restore first records its
// own checkpoint, so it can be undone. It returns *Error for a refusal.
func (s *Service) Restore(ctx context.Context, id string, options RestoreOptions) (RestoreResult, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	records := s.readAll()
	var record *Record
	for position := range records {
		if records[position].ID == id {
			record = &records[position]
			break
		}
	}
	if record == nil {
		return RestoreResult{}, &Error{CodeNotFound, fmt.Sprintf("checkpoint %s does not exist", id)}
	}
	if record.BeforeTree == "" {
		reason := record.Warning
		if reason == "" {
			reason = record.State
		}
		return RestoreResult{}, &Error{CodeConflict, fmt.Sprintf("checkpoint %s has no saved state to restore (%s)", id, reason)}
	}
	mode := options.Mode
	if mode == "" {
		mode = ModeFull
		if s.options.Settings.SafeRestore {
			mode = ModeSafe
		}
	}
	if mode == ModeSafe && record.AfterTree == "" {
		return RestoreResult{}, &Error{CodeConflict, fmt.Sprintf("checkpoint %s has no run-end snapshot, so a safe restore cannot tell what the run changed; use mode \"full\"", id)}
	}
	result, err := s.restore(ctx, *record, mode, options.DryRun)
	if err == nil {
		return result, nil
	}
	var refusal *Error
	if errors.As(err, &refusal) {
		return RestoreResult{}, err
	}
	var skip *skipped
	var gitErr *GitError
	if errors.As(err, &skip) || errors.As(err, &gitErr) {
		return RestoreResult{}, &Error{CodeUnavailable, err.Error()}
	}
	return RestoreResult{}, err
}

func (s *Service) restore(ctx context.Context, record Record, mode string, dryRun bool) (RestoreResult, error) {
	s.size.known = false
	if err := s.git.prepare(ctx, ExclusionPatterns(s.options.Workspace, s.options.HarnessPaths)); err != nil {
		return RestoreResult{}, err
	}
	// The checkpoint being restored is never dropped to fit max_total_bytes.
	current, err := s.capture(ctx, record.ID)
	if err != nil {
		return RestoreResult{}, err
	}
	changes, err := s.plan(ctx, record, current.tree, mode)
	if err != nil {
		return RestoreResult{}, err
	}
	kept := changes.keep(s.options.Workspace, s.options.RestoreKeep)
	result := RestoreResult{
		CheckpointID: record.ID, Mode: mode, DryRun: dryRun,
		Restored: paths(changes.restore), Deleted: paths(changes.remove), Conflicts: changes.conflicts,
	}
	if result.Conflicts == nil {
		result.Conflicts = []string{}
	}
	if len(current.nested) > 0 {
		result.Warning = fmt.Sprintf("Not restored: nested git repositories are not checkpointed (%s)", strings.Join(current.nested, ", "))
	}
	if kept > 0 {
		note := fmt.Sprintf("Not restored: %d path(s) in protected profile folders (not managed by checkpoints)", kept)
		if result.Warning != "" {
			note = result.Warning + "; " + note
		}
		result.Warning = note
	}
	if dryRun || (len(changes.restore) == 0 && len(changes.remove) == 0) {
		return result, nil
	}

	undo := Record{
		ID: newCheckpointID(), Kind: KindPreRestore, TurnID: "restore-" + record.ID, SessionTurn: record.SessionTurn,
		CreatedAt: timestamp(), State: StateOpen, BeforeTree: current.tree, RestoredFrom: record.ID,
	}
	if err := s.keep(ctx, undo.ID, "before", current.tree, "before restore of "+record.ID); err != nil {
		return RestoreResult{}, err
	}
	// Recorded before the first workspace write: a restore that fails or is cut
	// short from here on still leaves a record that names the pre-restore state.
	if err := s.storeRecord(ctx, undo); err != nil {
		return RestoreResult{}, err
	}
	failed := func(err error) (RestoreResult, error) {
		undo.State = StateFailed
		undo.FinishedAt = timestamp()
		undo.Warning = fmt.Sprintf("The restore of %s failed part-way (%v); the workspace may be partly restored, and this checkpoint holds the state before it", record.ID, err)
		if storeErr := s.storeRecord(ctx, undo); storeErr != nil {
			s.logger.Error("checkpoint: cannot record the failed restore", "checkpoint", undo.ID, "error", storeErr)
		}
		return RestoreResult{}, err
	}
	if err := s.git.checkout(ctx, record.BeforeTree, result.Restored); err != nil {
		return failed(err)
	}
	workspace := filepath.Clean(s.options.Workspace)
	realWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return failed(err)
	}
	for _, change := range changes.remove {
		target := filepath.Join(workspace, filepath.FromSlash(change.Path))
		if !strings.HasPrefix(target, workspace+string(filepath.Separator)) {
			continue
		}
		// The checkout may have turned a parent directory into a symlink; os.Remove would follow it.
		if !parentIsPlain(realWorkspace, workspace, target) {
			continue
		}
		// A planned removal is a file or symlink; a directory here is what checkout wrote over it.
		if info, err := os.Lstat(target); err == nil && info.IsDir() {
			continue
		}
		// ENOTDIR: checkout already replaced a parent directory with a file or symlink.
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
			return failed(err)
		}
	}
	after, err := s.capture(ctx, record.ID, undo.ID)
	if err != nil {
		return failed(err)
	}
	if err := s.keep(ctx, undo.ID, "after", after.tree, "after restore of "+record.ID); err != nil {
		return failed(err)
	}
	undo.AfterTree = after.tree
	undo.FileCount = &after.fileCount
	undo.RepositoryBytes = &after.bytes
	undo.State = StateComplete
	undo.FinishedAt = timestamp()
	undo.Warning = fmt.Sprintf("Restored %d and deleted %d path(s) from %s", len(changes.restore), len(changes.remove), record.ID)
	if len(changes.conflicts) > 0 {
		undo.Warning += fmt.Sprintf("; left %d changed path(s) alone", len(changes.conflicts))
	}
	if result.Warning != "" {
		undo.Warning += "; " + result.Warning
	}
	if err := s.storeRecord(ctx, undo); err != nil {
		return RestoreResult{}, err
	}
	result.UndoCheckpointID = undo.ID
	return result, nil
}

// storeRecord writes record over the stored one with its id, or appends it and prunes.
func (s *Service) storeRecord(ctx context.Context, record Record) error {
	records := s.readAll()
	for position := range records {
		if records[position].ID == record.ID {
			records[position] = record
			return s.writeAll(records)
		}
	}
	records, dropped := s.prune(append(records, record))
	s.requestReclaim(dropped)
	return s.writeAll(records)
}

// plan decides which paths to write back, which to delete, and which the user
// changed after the run.
func (s *Service) plan(ctx context.Context, record Record, currentTree, mode string) (plan, error) {
	if mode == ModeFull {
		// Turn the current workspace into `before`: what exists only now goes, the rest is written back.
		changes, err := s.git.diff(ctx, currentTree, record.BeforeTree)
		if err != nil {
			return plan{}, err
		}
		var result plan
		for _, change := range changes {
			if change.Status == "D" {
				result.remove = append(result.remove, change)
			} else {
				result.restore = append(result.restore, change)
			}
		}
		return result, nil
	}
	ran, err := s.git.diff(ctx, record.BeforeTree, record.AfterTree)
	if err != nil {
		return plan{}, err
	}
	since, err := s.git.diff(ctx, record.AfterTree, currentTree)
	if err != nil {
		return plan{}, err
	}
	changedSince := make(map[string]bool, len(since))
	for _, change := range since {
		changedSince[change.Path] = true
	}
	var result plan
	for _, change := range ran {
		switch {
		case changedSince[change.Path]:
			result.conflicts = append(result.conflicts, change.Path)
		case change.Status == "A":
			result.remove = append(result.remove, change)
		default:
			result.restore = append(result.restore, change)
		}
	}
	return result, nil
}

// parentIsPlain reports whether target's parent directory resolves, without any symlink, to the
// same place its lexical path names inside the workspace.
func parentIsPlain(realWorkspace, workspace, target string) bool {
	parent := filepath.Dir(target)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(workspace, parent)
	return err == nil && resolved == filepath.Join(realWorkspace, relative)
}
