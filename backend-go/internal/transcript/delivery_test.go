package transcript

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var deliveryTime = time.Date(2026, 3, 4, 5, 6, 7, 123456789, time.UTC)

func TestDeliveryRoundTripAfterReopen(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	if _, ok := ReadDelivery(messages, "web-1"); ok {
		t.Fatal("a turn without a record must read as unknown")
	}
	result, err := store.RecordDelivery("web-1", deliveryTime.In(time.FixedZone("x", 3600)))
	if err != nil || !result.Visible || result.AlreadyRecorded {
		t.Fatalf("RecordDelivery = %+v, %v", result, err)
	}
	// A new journal and store over the same path see the fact: it is on disk, not in memory.
	journal, err := NewJournal(messages, DurabilityStrict)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewTurnStore(journal, filepath.Join(filepath.Dir(messages), "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ReadDelivery(messages, "web-1")
	if !ok || got.TurnID != "web-1" || !got.DeliveredAt.Equal(deliveryTime) || got.DeliveredAt.Location() != time.UTC {
		t.Fatalf("ReadDelivery = %+v, %v; want %v in UTC", got, ok, deliveryTime)
	}
	if text := FormatDeliveredAt(got.DeliveredAt); text != "2026-03-04T05:06:07.123456789Z" {
		t.Fatalf("wire form = %q", text)
	}
	again, err := reopened.RecordDelivery("web-1", deliveryTime.Add(time.Hour))
	if err != nil || !again.AlreadyRecorded || !again.Record.DeliveredAt.Equal(deliveryTime) {
		t.Fatalf("a record after reopening must be kept: %+v, %v", again, err)
	}
}

func TestDeliveryIsolatedByTurnAndTranscript(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	if _, err := store.RecordDelivery("web-1", deliveryTime); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadDelivery(messages, "web-2"); ok {
		t.Fatal("another turn must not read as delivered")
	}
	other := filepath.Join(t.TempDir(), "messages.jsonl")
	if _, ok := ReadDelivery(other, "web-1"); ok {
		t.Fatal("another transcript must not read as delivered")
	}
	// The backup of the same transcript is a different path and a different scope.
	if _, ok := ReadDelivery(messages+".backup", "web-1"); ok {
		t.Fatal("a sibling path must not share the directory")
	}
	if got, want := DeliveryDirectory(messages), messages+".deliveries"; got != want {
		t.Fatalf("directory = %q, want %q", got, want)
	}
	if !strings.HasPrefix(DeliveryDirectory(messages), filepath.Dir(messages)) || strings.Contains(DeliveryDirectory(messages), "staging") {
		t.Fatalf("the directory must sit next to the transcript, not in staging: %s", DeliveryDirectory(messages))
	}
}

func TestDeliveryFileNameIsSafeForAnyValidTurnID(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	for _, id := range []string{"a/b", "", strings.Repeat("a", 129), "a b", "é"} {
		if _, err := store.RecordDelivery(id, deliveryTime); err == nil {
			t.Fatalf("turn ID %q must be rejected", id)
		}
		if _, ok := ReadDelivery(messages, id); ok {
			t.Fatalf("turn ID %q must read as unknown", id)
		}
	}
	for _, id := range []string{".", "..", "A", "a", strings.Repeat("Z", 128)} {
		if _, err := store.RecordDelivery(id, deliveryTime); err != nil {
			t.Fatalf("turn ID %q: %v", id, err)
		}
	}
	// Case differing IDs get distinct files even on a case-insensitive file system.
	if deliveryFileName("A") == deliveryFileName("a") || len(deliveryFileName(strings.Repeat("Z", 128))) != 64+len(".json") {
		t.Fatal("file names must be distinct and fixed length")
	}
	entries, err := os.ReadDir(DeliveryDirectory(messages))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
	if len(entries) != 5 {
		t.Fatalf("entries = %d, want 5", len(entries))
	}
}

func TestDeliveryReadIgnoresInvalidRecords(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	if _, err := store.RecordDelivery("web-seed", deliveryTime); err != nil {
		t.Fatal(err)
	}
	valid := `{"schema_version":1,"turn_id":"web-1","delivered_at":"2026-03-04T05:06:07Z"}`
	cases := map[string]string{
		"empty":        "",
		"truncated":    valid[:len(valid)-12],
		"not json":     "delivered",
		"wrong turn":   strings.Replace(valid, "web-1", "web-2", 1),
		"old version":  strings.Replace(valid, `"schema_version":1`, `"schema_version":0`, 1),
		"new version":  strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1),
		"no time":      `{"schema_version":1,"turn_id":"web-1"}`,
		"bad time":     strings.Replace(valid, "2026-03-04T05:06:07Z", "yesterday", 1),
		"zero time":    strings.Replace(valid, "2026-03-04T05:06:07Z", "0001-01-01T00:00:00Z", 1),
		"oversized":    valid + strings.Repeat(" ", deliveryMaxBytes),
		"wrong schema": `["web-1"]`,
	}
	path := filepath.Join(DeliveryDirectory(messages), deliveryFileName("web-1"))
	for name, content := range cases {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, ok := ReadDelivery(messages, "web-1"); ok {
			t.Fatalf("%s: corrupt record read as %+v", name, got)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadDelivery(messages, "web-1"); ok {
		t.Fatal("a directory must not read as a record")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadDelivery(messages, "web-1"); !ok || got.DeliveredAt.Format(time.RFC3339) != "2026-03-04T05:06:07Z" {
		t.Fatalf("the well formed record must read: %+v, %v", got, ok)
	}
}

func TestDeliveryReadNeverCreatesAndMissingDirectoryIsUnknown(t *testing.T) {
	messages := filepath.Join(t.TempDir(), "messages.jsonl")
	if _, ok := ReadDelivery(messages, "web-1"); ok {
		t.Fatal("no directory must read as unknown")
	}
	if _, err := os.Stat(DeliveryDirectory(messages)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read must not create the directory: %v", err)
	}
	if _, ok := ReadDelivery("", "web-1"); ok {
		t.Fatal("an empty path must read as unknown")
	}
}

func TestDeliveryIsWriteOnceAndCorruptRecordIsReplaced(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	first, err := store.RecordDelivery("web-1", deliveryTime)
	if err != nil || first.AlreadyRecorded {
		t.Fatalf("first = %+v, %v", first, err)
	}
	path := filepath.Join(DeliveryDirectory(messages), deliveryFileName("web-1"))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{deliveryTime, deliveryTime.Add(time.Minute), deliveryTime.Add(-time.Hour)} {
		again, err := store.RecordDelivery("web-1", at)
		if err != nil || !again.Visible || !again.AlreadyRecorded || !again.Record.DeliveredAt.Equal(deliveryTime) {
			t.Fatalf("duplicate at %v = %+v, %v", at, again, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatalf("a duplicate rewrote the record:\n%s\n%s", before, after)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	repaired, err := store.RecordDelivery("web-1", deliveryTime.Add(time.Minute))
	if err != nil || repaired.AlreadyRecorded || !repaired.Record.DeliveredAt.Equal(deliveryTime.Add(time.Minute)) {
		t.Fatalf("a corrupt record must be replaced: %+v, %v", repaired, err)
	}
	if got, ok := ReadDelivery(messages, "web-1"); !ok || !got.DeliveredAt.Equal(deliveryTime.Add(time.Minute)) {
		t.Fatalf("replacement not read: %+v, %v", got, ok)
	}
}

func TestDeliveryConcurrentDuplicatesKeepOneTime(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	var wait sync.WaitGroup
	for i := 0; i < 16; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := store.RecordDelivery("web-1", deliveryTime.Add(time.Duration(i)*time.Second)); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	got, ok := ReadDelivery(messages, "web-1")
	if !ok {
		t.Fatal("no record")
	}
	again, err := store.RecordDelivery("web-1", deliveryTime.Add(time.Hour))
	if err != nil || !again.AlreadyRecorded || !again.Record.DeliveredAt.Equal(got.DeliveredAt) {
		t.Fatalf("the winner must stay: %+v vs %+v, %v", again, got, err)
	}
}

func TestDeliveryLeavesTranscriptBytesUntouched(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	backup := filepath.Join(filepath.Dir(messages), "messages.backup.jsonl")
	mainBytes := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}` + "\n")
	backupBytes := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"older"}]}` + "\n")
	if err := os.WriteFile(messages, mainBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, backupBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(messages), "staging"), 0o755); err != nil {
		t.Fatal(err)
	}
	stagingBefore, err := os.ReadDir(filepath.Join(filepath.Dir(messages), "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordDelivery("web-1", deliveryTime); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(messages); !bytes.Equal(got, mainBytes) {
		t.Fatalf("main transcript changed: %q", got)
	}
	if got, _ := os.ReadFile(backup); !bytes.Equal(got, backupBytes) {
		t.Fatalf("backup changed: %q", got)
	}
	stagingAfter, err := os.ReadDir(filepath.Join(filepath.Dir(messages), "staging"))
	if err != nil || len(stagingAfter) != len(stagingBefore) {
		t.Fatalf("staging changed: %d -> %d, %v", len(stagingBefore), len(stagingAfter), err)
	}
	// Recovery treats every staging subdirectory as a response; the records must not be one.
	outcome, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	_ = outcome
	if _, ok := ReadDelivery(messages, "web-1"); !ok {
		t.Fatal("recovery must not disturb a delivery record")
	}
	if got, _ := os.ReadFile(messages); !bytes.Equal(got, mainBytes) {
		t.Fatalf("recovery changed the transcript: %q", got)
	}
}

func TestDeliveryPrePublicationFailureLeavesNoProof(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	// A regular file where the directory belongs: nothing can be published.
	if err := os.WriteFile(DeliveryDirectory(messages), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := store.RecordDelivery("web-1", deliveryTime)
	if err == nil || result.Visible || result.AlreadyRecorded {
		t.Fatalf("result = %+v, err = %v; want a failure with no visible proof", result, err)
	}
	if _, ok := ReadDelivery(messages, "web-1"); ok {
		t.Fatal("a failed write must not read as delivered")
	}
	if err := os.Remove(DeliveryDirectory(messages)); err != nil {
		t.Fatal(err)
	}
	// The transcript's own directory is never created for a record.
	missingParent := filepath.Join(t.TempDir(), "gone", "messages.jsonl")
	journal, err := NewJournal(missingParent, DurabilityStrict)
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := NewTurnStore(journal, filepath.Join(t.TempDir(), "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := orphan.RecordDelivery("web-1", deliveryTime); err == nil || result.Visible {
		t.Fatalf("missing session directory: %+v, %v", result, err)
	}
	if _, err := os.Stat(filepath.Dir(missingParent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the transcript directory must not be created: %v", err)
	}
	if _, err := store.RecordDelivery("web-1", time.Time{}); err == nil {
		t.Fatal("a zero time must be rejected")
	}
}

func TestDeliveryFailedWriteLeavesNoTemporaryFile(t *testing.T) {
	store, _, messages, _ := newRunErrorTestStore(t)
	directory := DeliveryDirectory(messages)
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory at the record's own name makes the final rename fail after the temporary
	// file is fully written, so the cleanup of the temporary file is what is under test.
	path := filepath.Join(directory, deliveryFileName("web-1"))
	if err := os.MkdirAll(filepath.Join(path, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if result, err := store.RecordDelivery("web-1", deliveryTime); err == nil || result.Visible {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
	if _, ok := ReadDelivery(messages, "web-1"); ok {
		t.Fatal("a failed publication must not read as delivered")
	}
}

func TestDeliveryPostPublicationSyncFailureKeepsProof(t *testing.T) {
	store, journal, messages, _ := newRunErrorTestStore(t)
	var synced []string
	syncErr := errors.New("sync failed")
	journal.dirSyncHook = func(path string) error {
		synced = append(synced, path)
		return syncErr
	}
	result, err := store.RecordDelivery("web-1", deliveryTime)
	if !errors.Is(err, syncErr) || !result.Visible || !result.Record.DeliveredAt.Equal(deliveryTime) {
		t.Fatalf("result = %+v, err = %v; want visible proof with the sync error", result, err)
	}
	if got, ok := ReadDelivery(messages, "web-1"); !ok || !got.DeliveredAt.Equal(deliveryTime) {
		t.Fatalf("the published fact must stay readable: %+v, %v", got, ok)
	}
	if len(synced) == 0 || synced[0] != DeliveryDirectory(messages) {
		t.Fatalf("synced = %v", synced)
	}
	// A retry finds the fact and does not report the failure again.
	journal.dirSyncHook = nil
	again, err := store.RecordDelivery("web-1", deliveryTime.Add(time.Minute))
	if err != nil || !again.AlreadyRecorded || !again.Record.DeliveredAt.Equal(deliveryTime) {
		t.Fatalf("retry = %+v, %v", again, err)
	}
}

func TestDeliveryDurabilityModes(t *testing.T) {
	for _, mode := range []DurabilityMode{DurabilityProcess, DurabilityTurn, DurabilityStrict} {
		t.Run(string(mode), func(t *testing.T) {
			dir := t.TempDir()
			messages := filepath.Join(dir, "messages.jsonl")
			journal, err := NewJournal(messages, mode)
			if err != nil {
				t.Fatal(err)
			}
			store, err := NewTurnStore(journal, filepath.Join(dir, "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			var synced []string
			journal.dirSyncHook = func(path string) error {
				synced = append(synced, path)
				return nil
			}
			for _, turnID := range []string{"web-1", "web-2"} {
				if _, err := store.RecordDelivery(turnID, deliveryTime); err != nil {
					t.Fatal(err)
				}
			}
			// Each new publication syncs the directory and then its parent, even when the
			// directory already existed.
			want := []string{DeliveryDirectory(messages), dir, DeliveryDirectory(messages), dir}
			if mode == DurabilityProcess {
				want = nil
			}
			if strings.Join(synced, "|") != strings.Join(want, "|") {
				t.Fatalf("directory syncs = %v, want %v", synced, want)
			}
			// Observing a record that already exists is read-only and claims no new durability.
			synced = nil
			if again, err := store.RecordDelivery("web-2", deliveryTime.Add(time.Hour)); err != nil || !again.AlreadyRecorded {
				t.Fatalf("repeat = %+v, %v", again, err)
			}
			if len(synced) != 0 {
				t.Fatalf("an existing record must not sync: %v", synced)
			}
			if _, ok := ReadDelivery(messages, "web-2"); !ok {
				t.Fatal("record not readable")
			}
		})
	}
}

// An existing delivery directory proves nothing about its own entry in the parent: an earlier
// attempt may have created it and failed before syncing the parent, and a store opened after a
// restart cannot know. A later publication for a different turn must still sync the parent and
// report a failure of it next to the visible record.
func TestDeliveryExistingDirectoryStillSyncsParent(t *testing.T) {
	parentErr := errors.New("parent sync failed")
	cases := map[string]func(t *testing.T, store *TurnStore, journal *Journal, messages string){
		"earlier publication failed its parent sync": func(t *testing.T, store *TurnStore, journal *Journal, messages string) {
			journal.dirSyncHook = func(path string) error {
				if path == filepath.Dir(messages) {
					return parentErr
				}
				return nil
			}
			if result, err := store.RecordDelivery("web-1", deliveryTime); !errors.Is(err, parentErr) || !result.Visible {
				t.Fatalf("first = %+v, %v", result, err)
			}
		},
		"earlier attempt created the directory and never published": func(t *testing.T, _ *TurnStore, _ *Journal, messages string) {
			if err := os.Mkdir(DeliveryDirectory(messages), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			store, journal, messages, _ := newRunErrorTestStore(t)
			prepare(t, store, journal, messages)
			// A store reopened over the same files has no memory of the earlier attempt.
			reopenedJournal, err := NewJournal(messages, DurabilityStrict)
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := NewTurnStore(reopenedJournal, filepath.Join(filepath.Dir(messages), "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20})
			if err != nil {
				t.Fatal(err)
			}
			var synced []string
			reopenedJournal.dirSyncHook = func(path string) error {
				synced = append(synced, path)
				if path == filepath.Dir(messages) {
					return parentErr
				}
				return nil
			}
			result, err := reopened.RecordDelivery("web-2", deliveryTime)
			if !errors.Is(err, parentErr) || !result.Visible || !result.Record.DeliveredAt.Equal(deliveryTime) {
				t.Fatalf("result = %+v, err = %v; want visible proof with the parent sync error", result, err)
			}
			if want := []string{DeliveryDirectory(messages), filepath.Dir(messages)}; strings.Join(synced, "|") != strings.Join(want, "|") {
				t.Fatalf("directory syncs = %v, want %v", synced, want)
			}
			if got, ok := ReadDelivery(messages, "web-2"); !ok || !got.DeliveredAt.Equal(deliveryTime) {
				t.Fatalf("the published fact must stay readable: %+v, %v", got, ok)
			}
		})
	}
}

// A failure to sync the directory itself must not hide the attempt to sync its parent entry,
// and both failures are reported with the proof.
func TestDeliveryReportsBothDirectorySyncFailures(t *testing.T) {
	store, journal, messages, _ := newRunErrorTestStore(t)
	childErr, parentErr := errors.New("child sync failed"), errors.New("parent sync failed")
	var synced []string
	journal.dirSyncHook = func(path string) error {
		synced = append(synced, path)
		if path == DeliveryDirectory(messages) {
			return childErr
		}
		return parentErr
	}
	result, err := store.RecordDelivery("web-1", deliveryTime)
	if !errors.Is(err, childErr) || !errors.Is(err, parentErr) || !result.Visible {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	if want := []string{DeliveryDirectory(messages), filepath.Dir(messages)}; strings.Join(synced, "|") != strings.Join(want, "|") {
		t.Fatalf("directory syncs = %v, want %v", synced, want)
	}
}
