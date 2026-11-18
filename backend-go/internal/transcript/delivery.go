package transcript

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// A delivery record is the durable positive fact that one whole run turn finished
// successfully. Each success is one small immutable file in a directory next to the
// canonical transcript, keyed by the run turn ID that the response records carry in their
// UI metadata. The transcript itself is never touched, so messages.jsonl stays byte for byte
// what the provider path wrote. There is no record for a failure, a stop or an unfinished
// turn: absence means "unknown", never "not delivered".

const (
	deliveryDirectorySuffix = ".deliveries"
	deliverySchemaVersion   = 1
	// deliveryMaxBytes bounds what a reader accepts for a record. The fixed-shape record is
	// well under this, so a larger file is corrupt or foreign.
	deliveryMaxBytes = 1024
)

// DeliveryRecord is one successful whole-turn delivery.
type DeliveryRecord struct {
	// TurnID is the run turn ID the record is keyed by.
	TurnID string
	// DeliveredAt is the server time at which the turn was decided successful, in UTC.
	DeliveredAt time.Time
}

// DeliveryResult reports what RecordDelivery left behind.
type DeliveryResult struct {
	// Record is the fact now visible to readers when Visible is true. It is the earlier record
	// when AlreadyRecorded is true, never the time that was offered.
	Record DeliveryRecord
	// Visible reports that a valid record for the turn is published (or already was). It stays
	// true when the returned error only says the directory entry's durability is unconfirmed;
	// it is false whenever the error means nothing usable was published.
	Visible bool
	// AlreadyRecorded reports that a valid record was found and left unchanged.
	AlreadyRecorded bool
}

type deliveryFile struct {
	SchemaVersion int    `json:"schema_version"`
	TurnID        string `json:"turn_id"`
	DeliveredAt   string `json:"delivered_at"`
}

// DeliveryDirectory is where the delivery records of the transcript at messagesPath live. It
// is a sibling of the transcript, never inside response staging. Its modification time moves
// when a record is published, so it can serve as a cheap validator stamp.
func DeliveryDirectory(messagesPath string) string {
	return messagesPath + deliveryDirectorySuffix
}

// FormatDeliveredAt is the wire form of a delivery time. Writers of every frame and every
// canonical row use it so the same fact always encodes to the same text.
func FormatDeliveredAt(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// deliveryFileName is derived from the turn ID by hashing, so a name is fixed-length, safe on
// every file system and cannot be "." or "..". The turn ID inside the file is checked on read.
func deliveryFileName(turnID string) string {
	sum := sha256.Sum256([]byte(turnID))
	return hex.EncodeToString(sum[:]) + ".json"
}

// ReadDelivery returns the delivery record for turnID in the transcript at messagesPath. It
// only reads: a missing directory, a missing, unreadable, oversized or corrupt file, a record
// for another turn or version, and an invalid turn ID all report false.
func ReadDelivery(messagesPath, turnID string) (DeliveryRecord, bool) {
	if messagesPath == "" || !validTurnID(turnID) {
		return DeliveryRecord{}, false
	}
	return readDeliveryFile(filepath.Join(DeliveryDirectory(messagesPath), deliveryFileName(turnID)), turnID)
}

func readDeliveryFile(path, turnID string) (DeliveryRecord, bool) {
	file, err := os.Open(path)
	if err != nil {
		return DeliveryRecord{}, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return DeliveryRecord{}, false
	}
	encoded, err := io.ReadAll(io.LimitReader(file, deliveryMaxBytes+1))
	if err != nil || len(encoded) > deliveryMaxBytes {
		return DeliveryRecord{}, false
	}
	var stored deliveryFile
	if json.Unmarshal(encoded, &stored) != nil || stored.SchemaVersion != deliverySchemaVersion || stored.TurnID != turnID {
		return DeliveryRecord{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, stored.DeliveredAt)
	if err != nil || at.IsZero() {
		return DeliveryRecord{}, false
	}
	return DeliveryRecord{TurnID: turnID, DeliveredAt: at.UTC()}, true
}

// RecordDelivery publishes the fact that turnID finished successfully at the given time. The
// record is write-once: when a valid record already exists it is kept, so a retry or a
// conflicting duplicate never moves the first success time. A corrupt record is replaced.
//
// The rename of a fully written, synced temporary file is the single visibility point. An
// error before it leaves nothing usable and returns Visible false. An error after it (syncing
// the directory, then its entry in the parent) returns Visible true with the error, so the
// caller keeps the proof and reports the durability problem separately. It never creates the
// transcript's own directory, and with the process durability mode it does not sync.
func (s *TurnStore) RecordDelivery(turnID string, at time.Time) (DeliveryResult, error) {
	if s == nil || s.journal == nil {
		return DeliveryResult{}, errors.New("turn store is not initialized")
	}
	if !validTurnID(turnID) {
		return DeliveryResult{}, errors.New("delivery turn ID must contain only letters, numbers, '.', '_' or '-' and be at most 128 characters")
	}
	if at.IsZero() {
		return DeliveryResult{}, errors.New("delivery time is required")
	}
	encoded, err := json.Marshal(deliveryFile{SchemaVersion: deliverySchemaVersion, TurnID: turnID, DeliveredAt: FormatDeliveredAt(at)})
	if err != nil {
		return DeliveryResult{}, fmt.Errorf("encode delivery record: %w", err)
	}
	encoded = append(encoded, '\n')
	directory := DeliveryDirectory(s.journal.path)
	path := filepath.Join(directory, deliveryFileName(turnID))
	sync := s.journal.durability != DurabilityProcess

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := readDeliveryFile(path, turnID); ok {
		return DeliveryResult{Record: existing, Visible: true, AlreadyRecorded: true}, nil
	}
	if err := os.Mkdir(directory, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return DeliveryResult{}, fmt.Errorf("create delivery directory: %w", err)
	}
	if err := writeDeliveryFile(directory, path, encoded, sync); err != nil {
		return DeliveryResult{}, err
	}
	result := DeliveryResult{Record: DeliveryRecord{TurnID: turnID, DeliveredAt: at.UTC()}, Visible: true}
	if sync {
		// An existing directory is no proof that its own entry was ever synced: an earlier
		// attempt, or a run before a restart, may have created it and failed or crashed before
		// the parent sync. Every new publication therefore syncs the directory and then its
		// parent. A failure here is reported next to the proof, never instead of it.
		var syncErrors []error
		if err := s.journal.syncDirectory(directory); err != nil {
			syncErrors = append(syncErrors, fmt.Errorf("delivery record published but its directory sync failed: %w", err))
		}
		if err := s.journal.syncDirectory(filepath.Dir(directory)); err != nil {
			syncErrors = append(syncErrors, fmt.Errorf("delivery record published but its directory entry sync failed: %w", err))
		}
		if len(syncErrors) > 0 {
			return result, errors.Join(syncErrors...)
		}
	}
	return result, nil
}

// writeDeliveryFile writes data to a temporary file in directory and renames it onto path.
// The rename is the visibility point; every error it returns happened before it.
func writeDeliveryFile(directory, path string, data []byte, sync bool) (result error) {
	file, err := os.CreateTemp(directory, ".tmp-")
	if err != nil {
		return fmt.Errorf("create delivery temporary file: %w", err)
	}
	temporaryPath := file.Name()
	defer func() {
		if result != nil {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := writeAll(file, data); err != nil {
		_ = file.Close()
		return fmt.Errorf("write delivery record: %w", err)
	}
	if sync {
		if err := file.Sync(); err != nil {
			_ = file.Close()
			return fmt.Errorf("sync delivery record: %w", err)
		}
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close delivery record: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish delivery record: %w", err)
	}
	return nil
}
