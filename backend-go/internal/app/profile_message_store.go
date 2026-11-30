package app

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
)

const (
	// profileMessageQueueDirName is the folder of a target's tool storage that keeps the
	// profile_message calls queued for that target, one <id>.json per message, so that a server
	// that stops (gracefully or by a crash) finds them at its next start (CORE-11).
	profileMessageQueueDirName = ".profile_message_queue"
	// profileMessageQueueLockName is the flock file every change and listing of the folder holds.
	profileMessageQueueLockName = ".lock"
	// persistedQueuedProfileMessageVersion is the version of persistedQueuedProfileMessage; a
	// record of another version is not read.
	persistedQueuedProfileMessageVersion = 1
)

// queuedProfileMessageIDPattern is the form of a record's id (newQueuedProfileMessageID), the
// name of its file: an id of any other form names no record of the folder.
var queuedProfileMessageIDPattern = regexp.MustCompile(`^pmq_[0-9a-f]{16}$`)

// errQueuedConfinementLost refuses to rebuild a message that ran confined to its caller's
// sandbox when the record does not say, or no longer says, how: the run would reach more than
// its caller allowed, so it is never sent (fail closed).
var errQueuedConfinementLost = errors.New("the queued profile message was confined to its caller's sandbox, and its record does not keep that sandbox")

// persistedSandboxConfinement is what targetConfiner closes over: the caller's sandbox and
// place, the call's sandbox choice and whether the target is in another workspace. Every field
// of these sessionfs types is exported and has no json:"-", so the record keeps them whole.
type persistedSandboxConfinement struct {
	CallerSandbox  *sessionfs.SandboxSettings `json:"caller_sandbox,omitempty"`
	CallerPlace    sessionfs.SandboxPlace     `json:"caller_place"`
	Choice         *sessionfs.SandboxChoice   `json:"choice,omitempty"`
	OtherWorkspace bool                       `json:"other_workspace,omitempty"`
}

// confines reports whether the snapshot narrows a run at all, as Prepare decides it: a caller
// sandbox or a sandbox choice.
func (c *persistedSandboxConfinement) confines() bool {
	return c != nil && (c.CallerSandbox != nil || c.Choice != nil)
}

// persistedQueuedProfileMessage is one queued profile_message call on disk: everything
// profileMessagePlan holds but its ports and closures, which planFromRecord builds again
// (beforeRun from ContextTrigger, confine from Confinement).
type persistedQueuedProfileMessage struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	// Seq orders records written in the same instant by one process.
	Seq uint64 `json:"seq"`
	// HandleID, AsyncDir and Owner are the async handle (pm_...) that carries the message, its
	// host's folder and its owner; empty when no handle does.
	HandleID string `json:"handle_id,omitempty"`
	AsyncDir string `json:"async_dir,omitempty"`
	Owner    string `json:"owner,omitempty"`
	// TargetKey is the target's queue key (Reference NUL Target), TargetStorage its tool
	// storage, the folder that holds this record's queue.
	TargetKey     string        `json:"target_key"`
	TargetStorage string        `json:"target_storage"`
	Reference     string        `json:"reference"`
	Target        string        `json:"target"`
	Caller        string        `json:"caller"`
	CallerRef     string        `json:"caller_ref"`
	Chain         []string      `json:"chain"`
	Message       string        `json:"message"`
	Model         string        `json:"model,omitempty"`
	Timeout       time.Duration `json:"timeout_ns,omitempty"`
	QueueWait     time.Duration `json:"queue_wait_ns,omitempty"`
	QueuedAt      time.Time     `json:"queued_at"`
	// Deadline is when the message would have ended waiting: the earlier of the call's timeout
	// and its queue wait limit, both counted as the running server counted them; zero for none.
	Deadline      time.Time `json:"deadline,omitzero"`
	MaxQueued     int       `json:"max_queued,omitempty"`
	Hops          int       `json:"hops,omitempty"`
	Depth         int       `json:"depth"`
	MaxPerRoot    int       `json:"max_per_root,omitempty"`
	MaxPerSession int       `json:"max_per_session,omitempty"`
	WaitControls  bool      `json:"wait_controls,omitempty"`
	Deny          []string  `json:"deny,omitempty"`
	ModelKeys     []string  `json:"model_keys,omitempty"`
	Lineage       []string  `json:"lineage,omitempty"`
	// LineageKey is the key the message's run had in this process; a rebuilt message gets a new
	// one, since keys are unique only within a process.
	LineageKey     string                                 `json:"lineage_key,omitempty"`
	Foreign        bool                                   `json:"foreign,omitempty"`
	ContextTrigger sessionfs.ProfileMessageContextTrigger `json:"context_trigger"`
	// Confined says the run was narrowed by its caller's sandbox or its sandbox choice, and
	// Confinement how. A record that says Confined without a usable Confinement is never sent.
	Confined    bool                         `json:"confined,omitempty"`
	Confinement *persistedSandboxConfinement `json:"confinement,omitempty"`
	// TargetMessages and CallerMessages are the transcripts of the target and of the caller.
	TargetMessages string `json:"target_messages,omitempty"`
	CallerMessages string `json:"caller_messages,omitempty"`
	// RecoverableOnly marks a record a start kept without sending it (queue_recovery
	// mark_recoverable).
	RecoverableOnly bool `json:"recoverable_only,omitempty"`
	// QueueRecovery is the caller's queue_recovery when the message was sent: a start that cannot
	// read the caller's settings then applies it (empty is redispatch).
	QueueRecovery string `json:"queue_recovery,omitempty"`
}

// newQueuedProfileMessageID is a new record id: random, so that a record of a server that
// stopped is never overwritten by one of the next server.
func newQueuedProfileMessageID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "pmq_" + hex.EncodeToString(raw[:]), nil
}

// profileMessageQueueStore is the durable queue folder of one target's tool storage. Every
// change and listing holds the folder's flock (.lock), and a record is written to a temporary
// file, synced and renamed over <id>.json, so a reader in this or another process sees a whole
// record or none.
type profileMessageQueueStore struct {
	dir string
}

// newProfileMessageQueueStore is the queue of the target whose tool storage is toolStorage; nil
// for a target without one (nothing is kept).
func newProfileMessageQueueStore(toolStorage string) *profileMessageQueueStore {
	if toolStorage == "" {
		return nil
	}
	return &profileMessageQueueStore{dir: filepath.Join(toolStorage, profileMessageQueueDirName)}
}

func (s *profileMessageQueueStore) locked(do func() error) error {
	unlock, err := lockQueueFile(filepath.Join(s.dir, profileMessageQueueLockName))
	if err != nil {
		return err
	}
	defer unlock()
	return do()
}

func (s *profileMessageQueueStore) recordPath(id string) (string, error) {
	if !queuedProfileMessageIDPattern.MatchString(id) {
		return "", fmt.Errorf("queued profile message id %q is not one", id)
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// Save writes record as <ID>.json, replacing an older copy.
func (s *profileMessageQueueStore) Save(record persistedQueuedProfileMessage) error {
	path, err := s.recordPath(record.ID)
	if err != nil {
		return err
	}
	record.Version = persistedQueuedProfileMessageVersion
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.locked(func() error { return s.write(path, encoded) })
}

// Delete removes the record id; a record that is gone already is no error.
func (s *profileMessageQueueStore) Delete(id string) error {
	path, err := s.recordPath(id)
	if err != nil {
		return err
	}
	return s.locked(func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		syncQueueDir(s.dir)
		return nil
	})
}

// MarkRecoverable sets RecoverableOnly on the record id; a missing or unreadable record is an
// error.
func (s *profileMessageQueueStore) MarkRecoverable(id string) error {
	path, err := s.recordPath(id)
	if err != nil {
		return err
	}
	return s.locked(func() error {
		record, err := readQueuedProfileMessage(path, id)
		if err != nil {
			return err
		}
		record.RecoverableOnly = true
		encoded, err := json.Marshal(record)
		if err != nil {
			return err
		}
		return s.write(path, encoded)
	})
}

// List returns the folder's records in queue order (QueuedAt, then Seq, then ID), and the file
// names of those it cannot read (not JSON, another version, an id that is not its name), which
// stay on disk. Temporary files a crash left mid-write are removed. A missing folder holds none.
func (s *profileMessageQueueStore) List() ([]persistedQueuedProfileMessage, []string, error) {
	if _, err := os.Stat(s.dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	var records []persistedQueuedProfileMessage
	var corrupt []string
	err := s.locked(func() error {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() {
				continue
			}
			if strings.HasSuffix(name, ".tmp") {
				// Every write holds the lock, so a temporary file seen under it was left by a crash.
				_ = os.Remove(filepath.Join(s.dir, name))
				continue
			}
			id, isRecord := strings.CutSuffix(name, ".json")
			if !isRecord {
				continue
			}
			record, err := readQueuedProfileMessage(filepath.Join(s.dir, name), id)
			if err != nil {
				corrupt = append(corrupt, name)
				continue
			}
			records = append(records, record)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(records, func(a, b persistedQueuedProfileMessage) int {
		return cmp.Or(a.QueuedAt.Compare(b.QueuedAt), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.ID, b.ID))
	})
	return records, corrupt, nil
}

// write replaces path by encoded through a synced temporary file; the caller holds the lock.
func (s *profileMessageQueueStore) write(path string, encoded []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(s.dir, "pmq-*.tmp")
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
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	syncQueueDir(s.dir)
	return nil
}

// syncQueueDir makes a rename or removal in dir durable where the system allows it; a failure
// leaves it to the file system's own flush.
func syncQueueDir(dir string) {
	if handle, err := os.Open(dir); err == nil {
		_ = handle.Sync()
		_ = handle.Close()
	}
}

// readQueuedProfileMessage reads the record id at path: it must be JSON of the current version
// whose id is id and that names its target.
func readQueuedProfileMessage(path, id string) (persistedQueuedProfileMessage, error) {
	var record persistedQueuedProfileMessage
	data, err := os.ReadFile(path)
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, err
	}
	switch {
	case record.Version != persistedQueuedProfileMessageVersion:
		return record, fmt.Errorf("queued profile message %s has version %d", id, record.Version)
	case record.ID != id || !queuedProfileMessageIDPattern.MatchString(id):
		return record, fmt.Errorf("queued profile message file %s holds id %q", id, record.ID)
	case record.TargetKey == "" || record.Reference == "" || record.Target == "":
		return record, fmt.Errorf("queued profile message %s names no target", id)
	}
	return record, nil
}

// planFromRecord rebuilds the plan of a message the durable queue kept, with starter as its
// port. The message is a new root of the run tree (its caller's run is gone): reserveNode
// reserves it under the record's MaxPerRoot and MaxPerSession, and its target run keeps the
// record's Depth (ProfileRunRequest.Depth), so max_depth holds as it did before the restart.
// beforeRun is built again from ContextTrigger and confine from Confinement; a record that says
// it was confined without a usable confinement, or that names one it does not apply, fails
// (errQueuedConfinementLost) and is never sent.
func (m profileMessenger) planFromRecord(starter httpapi.ProfileRunStarter, record persistedQueuedProfileMessage) (*profileMessagePlan, error) {
	if record.Version != persistedQueuedProfileMessageVersion {
		return nil, fmt.Errorf("queued profile message %s has version %d", record.ID, record.Version)
	}
	if record.TargetKey == "" || record.TargetKey != record.Reference+"\x00"+record.Target {
		return nil, fmt.Errorf("queued profile message %s names no consistent target", record.ID)
	}
	if record.Depth < 1 {
		// Every message's run is at least one below its caller: a smaller depth would let the
		// rebuilt run start deeper than max_depth allows.
		return nil, fmt.Errorf("queued profile message %s has depth %d", record.ID, record.Depth)
	}
	if record.Confined != record.Confinement.confines() {
		return nil, errQueuedConfinementLost
	}
	plan := &profileMessagePlan{
		resolver:       m.resolver,
		starter:        starter,
		key:            record.TargetKey,
		reference:      record.Reference,
		target:         record.Target,
		caller:         record.Caller,
		callerRef:      record.CallerRef,
		chain:          slices.Clone(record.Chain),
		message:        record.Message,
		model:          record.Model,
		timeout:        record.Timeout,
		queueWait:      record.QueueWait,
		maxQueued:      record.MaxQueued,
		hops:           record.Hops,
		maxPerRoot:     record.MaxPerRoot,
		maxPerSession:  record.MaxPerSession,
		depth:          record.Depth,
		waitControls:   record.WaitControls,
		deny:           slices.Clone(record.Deny),
		modelKeys:      slices.Clone(record.ModelKeys),
		lineage:        slices.Clone(record.Lineage),
		targetMessages: record.TargetMessages,
		callerMessages: record.CallerMessages,
		foreign:        record.Foreign,
		contextTrigger: record.ContextTrigger,
		targetStorage:  record.TargetStorage,
		handleID:       record.HandleID,
		asyncDir:       record.AsyncDir,
		owner:          record.Owner,
		recordID:       record.ID,
		queueRecovery:  record.QueueRecovery,
	}
	if record.Confined {
		c := record.Confinement
		plan.confinement = c
		plan.confine = targetConfiner(c.CallerSandbox, c.CallerPlace, c.Choice, c.OtherWorkspace)
	}
	plan.beforeRun = m.contextStep(plan, record.ContextTrigger)
	return plan, nil
}
