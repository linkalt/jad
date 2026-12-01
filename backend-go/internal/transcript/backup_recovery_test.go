package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// quarantinedFiles lists the files moved aside next to backup.
func quarantinedFiles(t *testing.T, backup string) []string {
	t.Helper()
	found, err := filepath.Glob(backup + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

var quarantineName = regexp.MustCompile(`\.corrupt-[0-9]+-[0-9a-f]{8}$`)

func TestBackupTranscriptRecoveringQuarantinesACorruptBackup(t *testing.T) {
	setBackupRecordLimit(t, 400)
	good := turnLines(1, 2)
	cases := []struct {
		name     string
		existing string
		source   string
		limit    int
		want     string
	}{
		{"corrupt line", good + "garbage\n" + turnLines(3, 3), turnLines(4, 5), 5, turnLines(4, 5)},
		{"corrupt first line", "{broken\n", turnLines(4, 4), 2, turnLines(4, 4)},
		{"not an object", `"text"` + "\n", turnLines(4, 4), 2, turnLines(4, 4)},
		{"oversized record", good + userLineOfSize(t, 401), turnLines(4, 5), 5, turnLines(4, 5)},
		{"unterminated last record joined to a record", good + strings.TrimSuffix(assistantLine("a"), "\n"), assistantLine("x") + turnLines(4, 4), 5, assistantLine("x") + turnLines(4, 4)},
		{"the new backup is cut to the limit", "{oops\n", turnLines(4, 6), 2, turnLines(5, 6)},
		{"steering stays with its turn", "{oops\n", userLine("u4") + steerLine("s4") + turnLines(5, 5), 1, turnLines(5, 5)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, backup := backupFiles(t, &tc.existing, tc.source)
			quarantined, err := backupTranscriptRecovering(source, backup, "append", tc.limit, DurabilityStrict, "quarantine")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(quarantined, backup) || !quarantineName.MatchString(quarantined) {
				t.Fatalf("quarantine path = %q, want %s.corrupt-<unix ms>-<8 hex>", quarantined, backup)
			}
			if got := readTestFile(t, quarantined); got != tc.existing {
				t.Fatalf("the quarantined file = %q, want the corrupt backup as it was %q", got, tc.existing)
			}
			if got := readTestFile(t, backup); got != tc.want {
				t.Fatalf("the new backup = %q, want %q", got, tc.want)
			}
			if got := readTestFile(t, source); got != tc.source {
				t.Fatalf("the transcript was changed: %q", got)
			}
			if found := quarantinedFiles(t, backup); len(found) != 1 || found[0] != quarantined {
				t.Fatalf("quarantined files = %v", found)
			}
			assertNoBackupTemporaries(t, filepath.Dir(backup))
			// The new backup is a good one: the next append goes through.
			if again, err := backupTranscriptRecovering(source, backup, "append", tc.limit, DurabilityProcess, "quarantine"); err != nil || again != "" {
				t.Fatalf("the next append = %q, %v; want a plain append", again, err)
			}
		})
	}
}

// The live transcript is never moved or dropped: a record of its own that is refused fails
// the compaction, with both files as they were.
func TestBackupTranscriptRecoveringNeverQuarantinesBecauseOfTheTranscript(t *testing.T) {
	setBackupRecordLimit(t, 400)
	good := turnLines(1, 2)
	cases := []struct {
		name     string
		existing string
		source   string
		want     string
	}{
		{"corrupt transcript, good backup", good, turnLines(3, 3) + "[1,2]\n", "messages.jsonl: record at byte"},
		{"corrupt transcript, corrupt backup", good + "garbage\n", turnLines(3, 3) + "[1,2]\n", "messages.jsonl: record at byte"},
		{"oversized transcript, corrupt backup", "{oops\n", userLineOfSize(t, 401), "messages.jsonl: record at byte 0 exceeds the 400-byte limit"},
		{"oversized transcript, good backup", good, turnLines(3, 3) + userLineOfSize(t, 401), "messages.jsonl: record at byte"},
		{"corrupt first line of the transcript joined to an unterminated backup", good + strings.TrimSuffix(assistantLine("a"), "\n"), "{oops\n", "is not a JSON object"},
		{"unterminated corrupt transcript, corrupt backup", "{oops\n", turnLines(3, 3) + `{"role":"user"`, "messages.jsonl: record at byte"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, backup := backupFiles(t, &tc.existing, tc.source)
			quarantined, err := backupTranscriptRecovering(source, backup, "append", 2, DurabilityProcess, "quarantine")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if quarantined != "" {
				t.Fatalf("quarantined = %q", quarantined)
			}
			if got := readTestFile(t, backup); got != tc.existing {
				t.Fatalf("the backup was changed: %q", got)
			}
			if got := readTestFile(t, source); got != tc.source {
				t.Fatalf("the transcript was changed: %q", got)
			}
			if found := quarantinedFiles(t, backup); len(found) != 0 {
				t.Fatalf("a file was moved aside: %v", found)
			}
			assertNoBackupTemporaries(t, filepath.Dir(backup))
		})
	}
}

// Without quarantine nothing changes: the compaction fails as it always did.
func TestBackupTranscriptRecoveringFailsWithoutQuarantine(t *testing.T) {
	for _, tc := range []struct {
		name, mode, onCorrupt string
		limit                 int
		wantErr               bool
	}{
		{"default", "append", "", 2, true},
		{"fail", "append", "fail", 2, true},
		{"quarantine, replace ignores the backup", "replace", "quarantine", 2, false},
		{"quarantine, no limit appends the bytes", "append", "quarantine", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corrupt := turnLines(1, 1) + "{oops\n"
			source, backup := backupFiles(t, &corrupt, turnLines(4, 4))
			quarantined, err := backupTranscriptRecovering(source, backup, tc.mode, tc.limit, DurabilityProcess, tc.onCorrupt)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "messages.backup.jsonl: record at byte") {
					t.Fatalf("error = %v, want the backup error", err)
				}
				if got := readTestFile(t, backup); got != corrupt {
					t.Fatalf("the backup was changed: %q", got)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if quarantined != "" || len(quarantinedFiles(t, backup)) != 0 {
				t.Fatalf("a file was moved aside: %q %v", quarantined, quarantinedFiles(t, backup))
			}
		})
	}
}

// A good backup is appended to in quarantine mode as in any other.
func TestBackupTranscriptRecoveringLeavesAGoodBackupAlone(t *testing.T) {
	source, backup := backupFiles(t, text(turnLines(1, 2)), turnLines(3, 3))
	quarantined, err := backupTranscriptRecovering(source, backup, "append", 5, DurabilityProcess, "quarantine")
	if err != nil || quarantined != "" {
		t.Fatalf("%q, %v", quarantined, err)
	}
	if got, want := readTestFile(t, backup), turnLines(1, 3); got != want {
		t.Fatalf("backup = %q, want %q", got, want)
	}
}

// A failed second rename puts the corrupt backup back where it was.
func TestPublishBackupFileRestoresTheOriginalWhenTheRenameFails(t *testing.T) {
	dir := t.TempDir()
	destination := filepath.Join(dir, "messages.backup.jsonl")
	writeTestFile(t, destination, "{oops\n")
	quarantined, err := publishBackupFile(filepath.Join(dir, "missing-temporary"), destination, true, DurabilityProcess)
	if err == nil {
		t.Fatal("publishBackupFile succeeded without a temporary file")
	}
	if quarantined != "" {
		t.Fatalf("quarantined = %q after a restore", quarantined)
	}
	if got := readTestFile(t, destination); got != "{oops\n" {
		t.Fatalf("the backup = %q after the failed publish", got)
	}
	if found := quarantinedFiles(t, destination); len(found) != 0 {
		t.Fatalf("a file was left aside: %v", found)
	}
}

func TestCompactHistoryQuarantinesACorruptAppendBackup(t *testing.T) {
	store, messages, backup := compactionStore(t)
	corrupt := turnLines(1, 1) + "{oops\n"
	writeTestFile(t, backup, corrupt)
	appendTurns(t, store, 2, 4)
	result, err := store.CompactHistory(CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append", AppendLimit: 2, OnCorruptBackup: "quarantine"})
	if err != nil || !result.Compacted {
		t.Fatalf("CompactHistory() = %+v, %v", result, err)
	}
	if !quarantineName.MatchString(result.QuarantinedBackupPath) || !strings.HasPrefix(result.QuarantinedBackupPath, backup) {
		t.Fatalf("QuarantinedBackupPath = %q", result.QuarantinedBackupPath)
	}
	if got := readTestFile(t, result.QuarantinedBackupPath); got != corrupt {
		t.Fatalf("the quarantined backup = %q", got)
	}
	newBackup := readTestFile(t, backup)
	if strings.Contains(newBackup, "{oops") || strings.Count(newBackup, `"role":"user"`) != 2 || !strings.Contains(newBackup, `"u4"`) || !strings.Contains(newBackup, `"u3"`) {
		t.Fatalf("the new backup is the newest 2 turns of the transcript:\n%s", newBackup)
	}
	if strings.Contains(readTestFile(t, messages), `"u2"`) {
		t.Fatalf("the transcript was not compacted:\n%s", readTestFile(t, messages))
	}
	// The next compaction finds a good backup and moves nothing.
	appendTurns(t, store, 5, 7)
	next, err := store.CompactHistory(CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append", AppendLimit: 2, OnCorruptBackup: "quarantine"})
	if err != nil || !next.Compacted || next.QuarantinedBackupPath != "" {
		t.Fatalf("the next compaction = %+v, %v", next, err)
	}
	if found := quarantinedFiles(t, backup); len(found) != 1 {
		t.Fatalf("quarantined files = %v", found)
	}
}

func TestCompactHistoryQuarantineKeepsTheTranscriptAndBackupWhenTheTranscriptIsCorrupt(t *testing.T) {
	store, messages, backup := compactionStore(t)
	corrupt := turnLines(1, 1) + "{oops\n"
	writeTestFile(t, backup, corrupt)
	appendTurns(t, store, 2, 4)
	before := readTestFile(t, messages)
	// Planning refuses a transcript record that is not an object before the backup is
	// touched, so what reaches the backup scan is a transcript record over the limit.
	setBackupRecordLimit(t, 100)
	_, err := store.CompactHistory(CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append", AppendLimit: 2, OnCorruptBackup: "quarantine"})
	if err == nil || !strings.Contains(err.Error(), "messages.jsonl: record at byte 0 exceeds the 100-byte limit") {
		t.Fatalf("CompactHistory() error = %v, want the transcript record error", err)
	}
	if got := readTestFile(t, messages); got != before {
		t.Fatalf("the transcript changed:\n%s", got)
	}
	if got := readTestFile(t, backup); got != corrupt {
		t.Fatalf("the backup changed: %q", got)
	}
	if found := quarantinedFiles(t, backup); len(found) != 0 {
		t.Fatalf("a file was moved aside: %v", found)
	}
}

func TestCompactHistoryRejectsAnUnknownOnCorruptBackup(t *testing.T) {
	store, _, _ := compactionStore(t)
	appendTurns(t, store, 1, 3)
	_, err := store.CompactHistory(CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append", OnCorruptBackup: "repair"})
	if err == nil || !strings.Contains(err.Error(), "on corrupt backup must be fail or quarantine") {
		t.Fatalf("CompactHistory() error = %v", err)
	}
}

func writeRepairFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRepairBackupReportsAndLeavesTheFileInADryRun(t *testing.T) {
	setBackupRecordLimit(t, 400)
	content := userLine("u1") + "\n   \n{oops\n" + userLine("u2") + userLineOfSize(t, 401) + `"text"` + "\n" + assistantLine("a")
	path := writeRepairFile(t, content)
	report, err := RepairBackup(path, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.Changed || report.QuarantinedPath != "" || readTestFile(t, path) != content {
		t.Fatalf("a dry run changed the file: %+v", report)
	}
	if report.Records != 3 || report.IssueCount != 3 || len(report.Issues) != 3 || report.Unterminated || !report.Damaged() {
		t.Fatalf("report = %+v", report)
	}
	oopsOffset := int64(len(userLine("u1")) + len("\n   \n"))
	wantIssues := []BackupRepairIssue{
		{Line: 4, Offset: oopsOffset, Kind: BackupRecordInvalidJSON},
		{Line: 6, Offset: oopsOffset + int64(len("{oops\n")+len(userLine("u2"))), Kind: BackupRecordTooLarge},
		{Line: 7, Offset: oopsOffset + int64(len("{oops\n")+len(userLine("u2"))+401), Kind: BackupRecordInvalidJSON},
	}
	for i, want := range wantIssues {
		got := report.Issues[i]
		if got.Line != want.Line || got.Offset != want.Offset || got.Kind != want.Kind || got.Reason == "" {
			t.Errorf("issue %d = %+v, want %+v with a reason", i, got, want)
		}
	}
	if !strings.Contains(report.Issues[1].Reason, "400-byte limit") {
		t.Errorf("reason = %q", report.Issues[1].Reason)
	}
}

func TestRepairBackupWritesTheGoodRecords(t *testing.T) {
	setBackupRecordLimit(t, 400)
	content := userLine("u1") + "\n   \n{oops\n" + userLine("u2") + userLineOfSize(t, 401) + `"text"` + "\n" + assistantLine("a")
	want := userLine("u1") + userLine("u2") + assistantLine("a")
	for _, quarantine := range []bool{false, true} {
		t.Run(fmt.Sprint("quarantine=", quarantine), func(t *testing.T) {
			path := writeRepairFile(t, content)
			report, err := RepairBackup(path, true, quarantine)
			if err != nil {
				t.Fatal(err)
			}
			if !report.Changed || report.IssueCount != 3 || report.Records != 3 {
				t.Fatalf("report = %+v", report)
			}
			if got := readTestFile(t, path); got != want {
				t.Fatalf("repaired file = %q, want %q", got, want)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
				t.Fatalf("mode = %v, %v; want 0640 as before", info.Mode(), err)
			}
			found := quarantinedFiles(t, path)
			if !quarantine {
				if len(found) != 0 || report.QuarantinedPath != "" {
					t.Fatalf("a file was kept without quarantine: %v %q", found, report.QuarantinedPath)
				}
			} else {
				if len(found) != 1 || found[0] != report.QuarantinedPath || !quarantineName.MatchString(found[0]) {
					t.Fatalf("quarantined = %v, report %q", found, report.QuarantinedPath)
				}
				if got := readTestFile(t, found[0]); got != content {
					t.Fatalf("the original = %q", got)
				}
			}
			if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".repair-backup-*")); len(leftovers) != 0 {
				t.Fatalf("temporary files left: %v", leftovers)
			}
			// A second repair has nothing to do.
			again, err := RepairBackup(path, true, quarantine)
			if err != nil || again.Changed || again.Damaged() || again.Records != 3 {
				t.Fatalf("second repair = %+v, %v", again, err)
			}
		})
	}
}

func TestRepairBackupLeavesAGoodFileUntouched(t *testing.T) {
	content := turnLines(1, 3) + "\n"
	path := writeRepairFile(t, content)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	report, err := RepairBackup(path, true, true)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if report.Changed || report.Damaged() || report.Records != 6 || !os.SameFile(before, after) || readTestFile(t, path) != content {
		t.Fatalf("report = %+v, same file %v", report, os.SameFile(before, after))
	}
	if found := quarantinedFiles(t, path); len(found) != 0 {
		t.Fatalf("quarantined = %v", found)
	}
}

// A record over the limit is drained in pieces of the reader's buffer, whatever its size,
// and the records after it are read.
func TestRepairBackupDrainsAnOversizedRecordWithoutKeepingIt(t *testing.T) {
	setBackupRecordLimit(t, 1000)
	huge := userLine(strings.Repeat("y", 200000))
	content := userLine("u1") + huge + userLine("u2") + huge[:len(huge)-1]
	path := writeRepairFile(t, content)
	report, err := RepairBackup(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Records != 2 || report.IssueCount != 2 || report.Issues[0].Kind != BackupRecordTooLarge || report.Issues[1].Kind != BackupRecordTooLarge {
		t.Fatalf("report = %+v", report)
	}
	if report.Issues[1].Line != 4 || report.Issues[1].Offset != int64(len(userLine("u1"))*2+len(huge)) {
		t.Fatalf("issue 2 = %+v", report.Issues[1])
	}
	if got, want := readTestFile(t, path), userLine("u1")+userLine("u2"); got != want {
		t.Fatalf("repaired file = %q", got)
	}
}

// The scan does not hold a record over the limit: the memory it allocates stays far below
// the size of the record.
func TestRepairBackupScanDoesNotAllocateTheOversizedRecord(t *testing.T) {
	setBackupRecordLimit(t, 1000)
	const size = 8 << 20
	path := writeRepairFile(t, userLine("u1")+userLine(strings.Repeat("z", size)))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	report, err := RepairBackup(path, false, false)
	runtime.ReadMemStats(&after)
	if err != nil || report.IssueCount != 1 || report.Records != 1 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > size/8 {
		t.Fatalf("the scan allocated %d bytes for a %d-byte record", allocated, size)
	}
}

func TestRepairBackupTerminatesTheLastRecord(t *testing.T) {
	content := turnLines(1, 1) + strings.TrimSuffix(userLine("u2"), "\n")
	path := writeRepairFile(t, content)
	dry, err := RepairBackup(path, false, false)
	if err != nil || dry.IssueCount != 0 || !dry.Unterminated || !dry.Damaged() || readTestFile(t, path) != content {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	report, err := RepairBackup(path, true, false)
	if err != nil || !report.Changed {
		t.Fatalf("repair = %+v, %v", report, err)
	}
	if got, want := readTestFile(t, path), turnLines(1, 1)+userLine("u2"); got != want {
		t.Fatalf("repaired file = %q, want %q", got, want)
	}
	// The repaired backup can be appended to.
	source := filepath.Join(filepath.Dir(path), "messages.jsonl")
	writeTestFile(t, source, turnLines(3, 3))
	if err := backupTranscript(source, path, "append", 5, DurabilityProcess); err != nil {
		t.Fatalf("append after the repair: %v", err)
	}
}

func TestRepairBackupDropsAnUnterminatedCorruptLastLine(t *testing.T) {
	path := writeRepairFile(t, turnLines(1, 1)+`{"role":"user"`)
	report, err := RepairBackup(path, true, false)
	if err != nil || !report.Changed || report.IssueCount != 1 || report.Unterminated {
		t.Fatalf("report = %+v, %v", report, err)
	}
	if got := readTestFile(t, path); got != turnLines(1, 1) {
		t.Fatalf("repaired file = %q", got)
	}
}

func TestRepairBackupListsTheFirstIssuesAndCountsAll(t *testing.T) {
	var builder strings.Builder
	for i := 0; i < maxBackupRepairIssues+25; i++ {
		builder.WriteString("junk\n")
	}
	builder.WriteString(userLine("u1"))
	path := writeRepairFile(t, builder.String())
	report, err := RepairBackup(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.IssueCount != maxBackupRepairIssues+25 || len(report.Issues) != maxBackupRepairIssues || report.Issues[maxBackupRepairIssues-1].Line != maxBackupRepairIssues {
		t.Fatalf("report: count %d, listed %d", report.IssueCount, len(report.Issues))
	}
	if got := readTestFile(t, path); got != userLine("u1") {
		t.Fatalf("repaired file = %q", got)
	}
}

func TestRepairBackupMissingFileAndNoWriteOnFailure(t *testing.T) {
	if _, err := RepairBackup(filepath.Join(t.TempDir(), "missing.jsonl"), true, true); err == nil {
		t.Fatal("RepairBackup succeeded on a missing file")
	}
	// A folder where the file should be fails without leaving a temporary file.
	dir := t.TempDir()
	if _, err := RepairBackup(dir, true, false); err == nil {
		t.Fatal("RepairBackup succeeded on a folder")
	}
}

// A repaired backup is one a compaction with append_limit goes on to use.
func TestRepairBackupUnwedgesACompaction(t *testing.T) {
	store, _, backup := compactionStore(t)
	writeTestFile(t, backup, turnLines(1, 1)+"{oops\n"+turnLines(2, 2))
	appendTurns(t, store, 3, 5)
	options := CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append", AppendLimit: 3}
	if _, err := store.CompactHistory(options); err == nil {
		t.Fatal("compaction passed over a corrupt backup")
	}
	if _, err := RepairBackup(backup, true, false); err != nil {
		t.Fatal(err)
	}
	result, err := store.CompactHistory(options)
	if err != nil || !result.Compacted {
		t.Fatalf("compaction after the repair = %+v, %v", result, err)
	}
}
