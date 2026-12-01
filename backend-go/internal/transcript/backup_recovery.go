package transcript

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// quarantinePath is where a corrupt file at path is moved aside: path, ".corrupt-", the
// time in milliseconds and four random bytes in hex, so two moves never share a name.
func quarantinePath(path string) (string, error) {
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return path + ".corrupt-" + strconv.FormatInt(time.Now().UnixMilli(), 10) + "-" + hex.EncodeToString(random[:]), nil
}

// publishBackupFile makes the finished temporary file the file at destination, by rename.
// With keepOriginal the file that is there goes to a quarantinePath first, and comes back
// when the second rename fails, so a failure leaves destination as it was. It returns the
// quarantine path. The directory is synced unless durability is DurabilityProcess.
func publishBackupFile(tempPath, destination string, keepOriginal bool, durability DurabilityMode) (string, error) {
	var quarantined string
	if keepOriginal {
		var err error
		if quarantined, err = quarantinePath(destination); err != nil {
			return "", err
		}
		if err := os.Rename(destination, quarantined); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tempPath, destination); err != nil {
		if quarantined != "" {
			if restoreErr := os.Rename(quarantined, destination); restoreErr != nil {
				return quarantined, errors.Join(err, fmt.Errorf("restore %s: %w", destination, restoreErr))
			}
		}
		return "", err
	}
	if durability != DurabilityProcess {
		return quarantined, syncDirectory(filepath.Dir(destination))
	}
	return quarantined, nil
}

// backupTranscriptRecovering is backupTranscript with the recovery onCorrupt asks for.
// With "quarantine", mode append and appendLimit above 0, a backup that stops the append
// because of its own bytes (a BackupRecordError of file 0: a record that is not a JSON
// object, one over the size limit, or an unterminated last record whose join with the
// transcript's first line is not one) is moved aside, and the live transcript becomes the
// new backup, cut to the newest appendLimit turns. The transcript is read and written to a
// temporary file first, and only then is the backup moved: a transcript with a record of
// its own that is refused (file 1) fails the compaction with both files as they were. It
// returns where the backup went, empty when nothing was moved.
func backupTranscriptRecovering(source, destination, mode string, appendLimit int, durability DurabilityMode, onCorrupt string) (string, error) {
	err := backupTranscript(source, destination, mode, appendLimit, durability)
	if err == nil || onCorrupt != "quarantine" || mode != "append" || appendLimit <= 0 {
		return "", err
	}
	var recordErr *BackupRecordError
	if !errors.As(err, &recordErr) || recordErr.File != 0 {
		return "", err
	}
	if _, statErr := os.Stat(source); statErr != nil {
		// Nothing to start a new backup from.
		return "", err
	}
	window := newBackupTurnWindow(appendLimit)
	sourceSize, last, scanErr := scanBackupTurns(source, 1, window, nil)
	if scanErr != nil {
		return "", scanErr
	}
	if last != nil {
		if scanErr := last.observe(window); scanErr != nil {
			return "", scanErr
		}
	}
	sourceFrom, sourceLength := int64(0), sourceSize
	if start, trimmed := window.cut(); trimmed {
		sourceFrom, sourceLength = start.offset, sourceSize-start.offset
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".compact-backup-*")
	if err != nil {
		return "", err
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	if _, err := copyBackupPart(temporary, source, sourceFrom, sourceLength); err != nil {
		_ = temporary.Close()
		return "", err
	}
	if durability != DurabilityProcess {
		if err := temporary.Sync(); err != nil {
			_ = temporary.Close()
			return "", err
		}
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	return publishBackupFile(tempPath, destination, true, durability)
}

// maxBackupRepairIssues is how many of the refused records a BackupRepairReport lists;
// IssueCount counts them all.
const maxBackupRepairIssues = 100

// BackupRepairIssue is one record of a backup that RepairBackup refuses.
type BackupRepairIssue struct {
	// Line is the 1-based line number and Offset the byte where the line starts.
	Line   int
	Offset int64
	Kind   BackupRecordErrorKind
	Reason string
}

// BackupRepairReport is what RepairBackup found in one file.
type BackupRepairReport struct {
	Path string
	// Records are the JSON object lines; blank lines are not counted.
	Records int
	// IssueCount counts the refused lines, Issues lists the first maxBackupRepairIssues.
	IssueCount int
	Issues     []BackupRepairIssue
	// Unterminated is set when the last record is a JSON object without a newline: the next
	// append would join it to the line that follows.
	Unterminated bool
	// Changed is set when the file was rewritten; QuarantinedPath is where the original went
	// (with quarantine).
	Changed         bool
	QuarantinedPath string
}

// Damaged reports whether the file needs a repair.
func (r BackupRepairReport) Damaged() bool { return r.IssueCount > 0 || r.Unterminated }

// scanBackupRecords reads the lines of the file at path without holding a line longer than
// backupRecordLimit: a longer one is drained to its newline, in the size of the reader's
// buffer, and reported as too large. keep, when it is not nil, gets each JSON object line
// (with its newline, if it has one) and must not keep it.
func scanBackupRecords(path string, keep func(line []byte, terminated bool) error) (BackupRepairReport, error) {
	report := BackupRepairReport{Path: path}
	input, err := os.Open(path)
	if err != nil {
		return report, err
	}
	defer input.Close()
	reader := bufio.NewReader(input)
	limit := backupRecordLimit
	var offset int64
	var line []byte
	for number := 1; ; number++ {
		line = line[:0]
		var readErr error
		oversized := false
		var size int64
		for {
			var chunk []byte
			chunk, readErr = reader.ReadSlice('\n')
			size += int64(len(chunk))
			if size > limit {
				oversized = true
				line = line[:0]
			} else {
				line = append(line, chunk...)
			}
			if !errors.Is(readErr, bufio.ErrBufferFull) {
				break
			}
		}
		if readErr != nil && readErr != io.EOF {
			return report, readErr
		}
		if size > 0 {
			terminated := readErr == nil
			issue := BackupRepairIssue{Line: number, Offset: offset}
			refused := false
			trimmed := bytes.TrimSpace(line)
			switch {
			case oversized:
				refused = true
				issue.Kind = BackupRecordTooLarge
				issue.Reason = fmt.Sprintf("exceeds the %d-byte limit", limit)
			case len(trimmed) == 0:
			default:
				if _, err := objectFields(trimmed); err != nil {
					refused = true
					issue.Kind = BackupRecordInvalidJSON
					issue.Reason = "is not a JSON object: " + err.Error()
				} else {
					report.Records++
					if !terminated {
						report.Unterminated = true
					}
					if keep != nil {
						if err := keep(line, terminated); err != nil {
							return report, err
						}
					}
				}
			}
			if refused {
				report.IssueCount++
				if len(report.Issues) < maxBackupRepairIssues {
					report.Issues = append(report.Issues, issue)
				}
			}
			offset += size
		}
		if readErr == io.EOF {
			return report, nil
		}
	}
}

// RepairBackup finds the lines of the backup at path that stop an append with
// append_limit (a line that is not a JSON object, or longer than the record limit) and,
// when write is true, rewrites the file without them. Blank lines are not records and are
// not reported. A last record without a newline gets one. Without write nothing is
// changed. A file with nothing to repair is left as it is. The rewrite goes to a
// temporary file in the same folder, synced, and replaces the file by rename; with
// quarantine the original is kept beside it as path.corrupt-<time>-<random>. The caller
// holds the session's lock.
func RepairBackup(path string, write, quarantine bool) (BackupRepairReport, error) {
	report, err := scanBackupRecords(path, nil)
	if err != nil {
		return report, err
	}
	if !write || !report.Damaged() {
		return report, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return report, err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".repair-backup-*")
	if err != nil {
		return report, err
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	fail := func(err error) (BackupRepairReport, error) {
		_ = temporary.Close()
		return report, err
	}
	writer := bufio.NewWriter(temporary)
	rewritten, err := scanBackupRecords(path, func(line []byte, terminated bool) error {
		if _, err := writer.Write(line); err != nil {
			return err
		}
		if !terminated {
			return writer.WriteByte('\n')
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	// The file may have grown between the two reads, but the caller holds its lock.
	report = rewritten
	if err := writer.Flush(); err != nil {
		return fail(err)
	}
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		return fail(err)
	}
	if err := temporary.Sync(); err != nil {
		return fail(err)
	}
	if err := temporary.Close(); err != nil {
		return report, err
	}
	quarantined, err := publishBackupFile(tempPath, path, quarantine, DurabilityStrict)
	report.QuarantinedPath = quarantined
	if err != nil {
		return report, err
	}
	report.Changed = true
	return report, nil
}
