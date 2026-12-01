package checkpoint

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

// versionedFixture runs turns 1..runs that each replace big.bin with a new 64 KiB
// incompressible version, so every record holds snapshots no other record shares
// whole. It returns the run record ids, oldest first, with every limit out of the way.
func versionedFixture(t *testing.T, runs int64) (*fixture, string, []string) {
	t.Helper()
	f, logPath := loggedFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxTotalBytes = 1 << 40
	})
	f.write(t, "big.bin", version(0))
	var ids []string
	for turn := int64(1); turn <= runs; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "big.bin", version(turn))
		f.service.Finish(id)
		ids = append(ids, id)
	}
	return f, logPath, ids
}

func version(turn int64) string { return incompressible(500+turn, 64*1024) }

// packedBytes is what the repository occupies after a gc: what the kept records need.
func packedBytes(t *testing.T, f *fixture) int64 {
	t.Helper()
	if err := f.service.git.gc(context.Background()); err != nil {
		t.Fatal(err)
	}
	measured, err := f.service.git.repositoryBytes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return measured
}

func storedIDs(f *fixture) map[string]Record {
	stored := map[string]Record{}
	for _, record := range f.service.readAll() {
		stored[record.ID] = record
	}
	return stored
}

// refNames are the refs of the private repository.
func refNames(t *testing.T, f *fixture) string {
	t.Helper()
	return gitRepository(t, f.staging, "for-each-ref", "--format=%(refname)")
}

// CORE-04: when the kept records alone are over max_total_bytes, a gc frees
// nothing; the capture drops the oldest records (and a skipped one before them)
// until the repository fits, instead of refusing every snapshot until the
// user raises the limit. What is kept still restores.
func TestKeptRecordsOverMaxTotalBytesDropTheOldestUntilTheRepositoryFits(t *testing.T) {
	f, logPath := loggedFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxTotalBytes = 1 << 40
		s.MaxFiles = 0
	})
	f.write(t, "big.bin", version(0))
	if id := f.service.Begin(context.Background(), "turn", 0); id != "" {
		t.Fatal("the max_files refusal took a checkpoint")
	}
	f.service.options.Settings.MaxFiles = 100
	var ids []string
	for turn := int64(1); turn <= 6; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "big.bin", version(turn))
		f.service.Finish(id)
		ids = append(ids, id)
	}
	// Seven 64 KiB versions are kept; two thirds of them fit once the passes of
	// one and two records have dropped the three oldest.
	f.service.options.Settings.MaxTotalBytes = packedBytes(t, f) * 2 / 3
	if id := f.service.Begin(context.Background(), "turn", 7); id == "" {
		t.Fatalf("the snapshot was refused instead of dropping old checkpoints: %+v", f.service.List())
	}
	stored := f.service.readAll()
	if stored[0].SessionTurn == 0 || stored[0].SessionTurn == 1 {
		t.Fatalf("oldest stored turn = %d, want the skipped record and turn 1 dropped", stored[0].SessionTurn)
	}
	for position, record := range stored {
		if record.SessionTurn != stored[0].SessionTurn+int64(position) {
			t.Fatalf("stored turns %+v are not the newest in order: only the oldest may be dropped", stored)
		}
	}
	if stored[len(stored)-1].SessionTurn != 7 || len(stored) < 3 {
		t.Fatalf("%d records kept, want turn 6 and the new turn 7 at least", len(stored))
	}
	refs := refNames(t, f)
	for _, id := range ids[:stored[0].SessionTurn-1] {
		if strings.Contains(refs, id) {
			t.Fatalf("the refs of dropped checkpoint %s are still there:\n%s", id, refs)
		}
	}
	if calls := countCalls(t, logPath, "gc"); calls < 2 {
		t.Fatalf("gc ran %d times, want the gc alone and one per pass that dropped records", calls)
	}
	oldest := stored[0]
	if _, err := f.service.Restore(context.Background(), oldest.ID, RestoreOptions{Mode: ModeFull}); err != nil {
		t.Fatalf("restore of the oldest kept checkpoint: %v", err)
	}
	if f.read(t, "big.bin") != version(oldest.SessionTurn-1) {
		t.Fatal("the oldest kept checkpoint did not restore its own big.bin")
	}
}

// A Finish that has to drop older records must not write the list it read before
// its capture back over the one the drop wrote.
func TestAFinishOverMaxTotalBytesKeepsItsOwnRecordAndDoesNotBringDroppedOnesBack(t *testing.T) {
	f, _, ids := versionedFixture(t, 3)
	id := f.begin(t, "turn", 4)
	f.write(t, "big.bin", version(4))
	f.service.options.Settings.MaxTotalBytes = packedBytes(t, f) / 2
	f.service.Finish(id)
	stored := storedIDs(f)
	if record := stored[id]; record.State != StateComplete || record.AfterTree == "" {
		t.Fatalf("finished record = %+v, want it complete with its end snapshot", record)
	}
	if _, kept := stored[ids[0]]; kept {
		t.Fatalf("the oldest record is still listed: %+v", f.service.List())
	}
	if refs := refNames(t, f); strings.Contains(refs, ids[0]) {
		t.Fatalf("the oldest record's refs are still there:\n%s", refs)
	}
}

// A Finish over a max_total_bytes it cannot meet drops every older record but
// never the one it closes: that record keeps its start snapshot and says why the
// end was not recorded.
func TestAFinishThatCannotFitMaxTotalBytesKeepsTheRecordItCloses(t *testing.T) {
	f, _, ids := versionedFixture(t, 2)
	id := f.begin(t, "turn", 3)
	f.service.options.Settings.MaxTotalBytes = 1024
	f.service.Finish(id)
	stored := f.service.readAll()
	if len(stored) != 1 || stored[0].ID != id {
		t.Fatalf("records = %+v, want only the record Finish closed (older %v dropped)", stored, ids)
	}
	if record := stored[0]; record.State != StateSkipped || record.BeforeTree == "" || !strings.Contains(record.Warning, "max_total_bytes") {
		t.Fatalf("record = %+v, want it skipped over max_total_bytes with its start snapshot", record)
	}
	if refs := refNames(t, f); !strings.Contains(refs, id+"-before") {
		t.Fatalf("the closed record's ref is gone:\n%s", refs)
	}
}

// A max_total_bytes smaller than the workspace itself cannot be met: every older
// record goes, the capture is skipped once (no endless loop), and the next one under
// a larger limit still works because the gc kept what the snapshot index names.
func TestAWorkspaceLargerThanMaxTotalBytesIsSkippedAfterDroppingWhatItCan(t *testing.T) {
	f, logPath, ids := versionedFixture(t, 2)
	// An unchanged file whose stat the index already holds is not hashed again
	// (a file as new as the index would be, which hides a pruned object).
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(f.path("big.bin"), old, old); err != nil {
		t.Fatal(err)
	}
	ids = append(ids, f.begin(t, "turn", 3))
	f.service.Finish(ids[2])
	f.service.options.Settings.MaxTotalBytes = 1024
	before := countCalls(t, logPath, "gc")
	if id := f.service.Begin(context.Background(), "turn", 4); id != "" {
		t.Fatal("a snapshot was taken over a max_total_bytes no gc can reach")
	}
	if calls := countCalls(t, logPath, "gc") - before; calls != 3 {
		t.Fatalf("gc ran %d times, want 3: the gc alone, then passes of 1 and 2 records until none was left to drop", calls)
	}
	stored := f.service.readAll()
	if len(stored) != 1 || stored[0].State != StateSkipped || !strings.Contains(stored[0].Warning, "max_total_bytes") {
		t.Fatalf("records = %+v, want only the skipped one", stored)
	}
	for _, id := range ids {
		if _, kept := storedIDs(f)[id]; kept {
			t.Fatalf("record %s kept", id)
		}
	}
	f.service.options.Settings.MaxTotalBytes = 1 << 40
	if id := f.service.Begin(context.Background(), "turn", 5); id == "" {
		t.Fatalf("a snapshot of the unchanged workspace failed after the recovery: %+v", f.service.List())
	}
}

// CORE-04: a checkpoint left open by a stopped server (listed as interrupted, no
// run-end snapshot) is restored in full mode while the repository is over
// max_total_bytes: the recovery drops older records but never the one restored.
func TestAnInterruptedCheckpointIsRestoredOverMaxTotalBytesAndIsNeverDropped(t *testing.T) {
	f, _ := loggedFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxTotalBytes = 1 << 40
	})
	f.write(t, "big.bin", version(0))
	target := f.begin(t, "turn", 1) // never finished: the server stopped
	f.write(t, "big.bin", version(1))
	for turn := int64(2); turn <= 4; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "big.bin", version(turn))
		f.service.Finish(id)
	}
	if listed := f.service.Report(false); listed[len(listed)-1].ID != target || listed[len(listed)-1].State != StateInterrupted {
		t.Fatalf("oldest listed = %+v, want the target interrupted", listed[len(listed)-1])
	}
	f.service.options.Settings.MaxTotalBytes = packedBytes(t, f) / 2
	_, err := f.service.Restore(context.Background(), target, RestoreOptions{Mode: ModeSafe})
	wantError(t, err, CodeConflict)
	stored := len(f.service.readAll())
	result, err := f.service.Restore(context.Background(), target, RestoreOptions{Mode: ModeFull})
	if err != nil {
		t.Fatalf("full restore over max_total_bytes: %v", err)
	}
	if f.read(t, "big.bin") != version(0) {
		t.Fatal("big.bin is not the interrupted checkpoint's state")
	}
	kept := storedIDs(f)
	if record, found := kept[target]; !found || record.State != StateOpen || record.BeforeTree == "" {
		t.Fatalf("target record = %+v (found %v), want it kept as it was", record, found)
	}
	if undo, found := kept[result.UndoCheckpointID]; !found || undo.State != StateComplete || undo.AfterTree == "" {
		t.Fatalf("undo record = %+v (found %v), want it complete", undo, found)
	}
	if len(kept) >= stored+1 {
		t.Fatalf("%d records after the restore, from %d: nothing was dropped, so the test proves nothing", len(kept), stored)
	}
}

// A restore whose own checkpoint alone is over max_total_bytes cannot fit: it is
// refused as unavailable (HTTP 422), the workspace is untouched and the checkpoint kept.
func TestARestoreThatCannotFitMaxTotalBytesIsUnavailableAndKeepsTheCheckpoint(t *testing.T) {
	f, _, ids := versionedFixture(t, 2)
	f.service.options.Settings.MaxTotalBytes = 1024
	_, err := f.service.Restore(context.Background(), ids[0], RestoreOptions{Mode: ModeFull})
	refusal := wantError(t, err, CodeUnavailable)
	if !strings.Contains(refusal.Message, "max_total_bytes") {
		t.Fatalf("message = %q", refusal.Message)
	}
	var skip *skipped
	if errors.As(err, &skip) {
		t.Fatal("the skipped error leaked through the refusal")
	}
	if f.read(t, "big.bin") != version(2) {
		t.Fatal("the refused restore changed the workspace")
	}
	if _, kept := storedIDs(f)[ids[0]]; !kept {
		t.Fatal("the checkpoint being restored was dropped")
	}
	if refs := refNames(t, f); !strings.Contains(refs, ids[0]+"-before") {
		t.Fatalf("the restored checkpoint's ref is gone:\n%s", refs)
	}
}
