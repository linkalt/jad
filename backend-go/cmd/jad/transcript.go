package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"jad/backend-go/internal/sessionlock"
	"jad/backend-go/internal/transcript"
)

const transcriptUsage = `usage: jad transcript read [<json arguments>]   (arguments on stdin when none are given)
       jad transcript strip-local [--dry-run] [--meta-only] <messages.jsonl or folder>...
       jad transcript strip-steer [--dry-run] <messages.jsonl or folder>...   (same as strip-local)
       jad transcript repair-backup [--dry-run] [--quarantine] <messages.backup.jsonl or folder>...

strip-local prepares transcripts for an older jad build. It blanks, in place, the fields jad
writes last in a record for itself: "__agent_session_input_steer" (the steering marker) and
"__agent_meta" (optional data, such as the time a user message was stored). The file keeps
its size and every record its offset. A folder is searched for files named messages.jsonl. A
transcript in use by a run is left alone and reported. Stop the server before you run it; a
run started afterwards writes the fields again.

A build from before "__agent_meta" (commit b9dc0c2a and earlier, the 6ac57497 migration build
included) sends it to the provider, which most providers refuse. Before going back to a build
that knows the steering marker, run it with --meta-only, which blanks "__agent_meta" only;
before going back to a build from before the steering marker, run it without.

It cannot be undone. The steering marker tells the current build that a steering or stop
hook message continues the run's turn; once stripped, each such message starts a turn of its
own for this build too, so compaction (keep_turns, the overflow compaction) and the counted
turns may cut those runs differently. Run it only right before the rollback.

Backups (messages.backup.jsonl) and compaction archives (messages-<time>.jsonl) keep the
fields: no build sends them to the provider.

repair-backup is for a compaction that stops with "messages.backup.jsonl: record at byte ...":
with compaction.keepbackup.append_limit above 0 a backup line that is not a JSON object, or is
longer than 64 MiB, makes every compaction fail. It lists such lines (line number, byte, reason)
and, without --dry-run, rewrites the file without them: the lines are lost, and so are blank
lines; a last record without a newline gets one. --quarantine keeps the original beside it as
messages.backup.jsonl.corrupt-<unix milliseconds>-<random hex>. A file with nothing to repair is
not touched. A folder is searched for files named messages.backup.jsonl. The backup is repaired
under the lock of the messages.jsonl beside it, which a run holds, so a session in use is left
alone and reported: stop the server first. (Setting compaction.keepbackup.on_corrupt to
quarantine makes a compaction move such a backup aside by itself.)`

// runTranscriptCommand runs "jad transcript".
func runTranscriptCommand(args []string, streams commandStreams) error {
	if len(args) > 0 {
		switch args[0] {
		case "read":
			return runTranscriptExec(execRead, args[1:], streams)
		}
	}
	if len(args) == 0 {
		return &exitError{code: exitFailed, err: errors.New(transcriptUsage)}
	}
	if args[0] == "repair-backup" {
		return runTranscriptRepairBackup(args[1:], streams)
	}
	if args[0] != "strip-local" && args[0] != "strip-steer" {
		return &exitError{code: exitUsage, err: errors.New(transcriptUsage)}
	}
	flags := flag.NewFlagSet("jad transcript "+args[0], flag.ContinueOnError)
	flags.SetOutput(streams.stderr)
	dryRun := flags.Bool("dry-run", false, "count the records without changing a file")
	metaOnly := false
	if args[0] == "strip-local" {
		flags.BoolVar(&metaOnly, "meta-only", false, "blank __agent_meta only and keep the steering marker")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return &exitError{code: exitFailed}
	}
	if flags.NArg() == 0 {
		return &exitError{code: exitFailed, err: errors.New(transcriptUsage)}
	}
	files, err := transcriptFiles(flags.Args())
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	verb := "stripped"
	if *dryRun {
		verb = "would strip"
	}
	var total transcript.LocalStripCounts
	changed, failed := 0, 0
	for _, path := range files {
		counts, err := stripTranscript(path, !*dryRun, metaOnly)
		if err != nil {
			failed++
			_, _ = fmt.Fprintf(streams.stderr, "jad: %v\n", err)
			continue
		}
		if counts.Records > 0 {
			total.Records += counts.Records
			total.Steer += counts.Steer
			total.Meta += counts.Meta
			changed++
			_, _ = fmt.Fprintf(streams.stdout, "%s: %s %d records (%d steering markers, %d __agent_meta)\n", path, verb, counts.Records, counts.Steer, counts.Meta)
		}
	}
	_, _ = fmt.Fprintf(streams.stdout, "%d transcripts read, %s %d records in %d (%d steering markers, %d __agent_meta)\n", len(files)-failed, verb, total.Records, changed, total.Steer, total.Meta)
	if failed > 0 {
		return &exitError{code: exitFailed, err: fmt.Errorf("%d transcripts were not changed", failed)}
	}
	return nil
}

// transcriptFiles expands the arguments: a file is taken as it is, a folder is searched for
// files named messages.jsonl.
func transcriptFiles(args []string) ([]string, error) {
	return filesNamed(args, "messages.jsonl")
}

// filesNamed expands the arguments: a file is taken as it is, a folder is searched for
// files named name.
func filesNamed(args []string, name string) ([]string, error) {
	var files []string
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, arg)
			continue
		}
		err = filepath.WalkDir(arg, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() && entry.Name() == name {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// stripTranscript strips one transcript under its lock, which a run holds while it writes.
func stripTranscript(path string, write, metaOnly bool) (transcript.LocalStripCounts, error) {
	lockPath, err := sessionlock.PathFor(path)
	if err != nil {
		return transcript.LocalStripCounts{}, err
	}
	lock, err := sessionlock.TryAcquire(context.Background(), lockPath)
	if errors.Is(err, sessionlock.ErrBusy) {
		return transcript.LocalStripCounts{}, fmt.Errorf("%s is in use by a run; stop the server and try again", path)
	}
	if err != nil {
		return transcript.LocalStripCounts{}, fmt.Errorf("lock %s: %w", path, err)
	}
	defer lock.Close()
	return transcript.StripLocalFields(path, write, metaOnly)
}

// runTranscriptRepairBackup runs "jad transcript repair-backup".
func runTranscriptRepairBackup(args []string, streams commandStreams) error {
	flags := flag.NewFlagSet("jad transcript repair-backup", flag.ContinueOnError)
	flags.SetOutput(streams.stderr)
	dryRun := flags.Bool("dry-run", false, "list the lines that would be dropped without changing a file")
	quarantine := flags.Bool("quarantine", false, "keep the original beside the repaired file as <file>.corrupt-<unix milliseconds>-<random hex>")
	if err := flags.Parse(args); err != nil {
		return &exitError{code: exitFailed}
	}
	if flags.NArg() == 0 {
		return &exitError{code: exitFailed, err: errors.New(transcriptUsage)}
	}
	files, err := filesNamed(flags.Args(), "messages.backup.jsonl")
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	failed, damaged, repaired := 0, 0, 0
	for _, path := range files {
		report, err := repairBackupFile(path, !*dryRun, *quarantine)
		if err != nil {
			failed++
			_, _ = fmt.Fprintf(streams.stderr, "jad: %v\n", err)
			continue
		}
		if !report.Damaged() {
			_, _ = fmt.Fprintf(streams.stdout, "%s: ok, %d records\n", path, report.Records)
			continue
		}
		damaged++
		verb := "would drop"
		if report.Changed {
			verb = "dropped"
			repaired++
		}
		_, _ = fmt.Fprintf(streams.stdout, "%s: %s %d lines, keeps %d records\n", path, verb, report.IssueCount, report.Records)
		for _, issue := range report.Issues {
			_, _ = fmt.Fprintf(streams.stdout, "  line %d, byte %d: %s\n", issue.Line, issue.Offset, issue.Reason)
		}
		if listed := len(report.Issues); report.IssueCount > listed {
			_, _ = fmt.Fprintf(streams.stdout, "  and %d more\n", report.IssueCount-listed)
		}
		if report.Unterminated {
			note := "one would be added"
			if report.Changed {
				note = "one was added"
			}
			_, _ = fmt.Fprintf(streams.stdout, "  the last record has no newline: %s\n", note)
		}
		if report.QuarantinedPath != "" {
			_, _ = fmt.Fprintf(streams.stdout, "  the original is kept as %s\n", report.QuarantinedPath)
		}
	}
	_, _ = fmt.Fprintf(streams.stdout, "%d backups read, %d damaged, %d repaired\n", len(files)-failed, damaged, repaired)
	if failed > 0 {
		return &exitError{code: exitFailed, err: fmt.Errorf("%d backups were not read", failed)}
	}
	return nil
}

// repairBackupFile repairs one backup under the lock a run holds on its session: the lock of
// the messages.jsonl beside it, or, when there is none, of the backup itself.
func repairBackupFile(path string, write, quarantine bool) (transcript.BackupRepairReport, error) {
	target := filepath.Join(filepath.Dir(path), "messages.jsonl")
	if _, err := os.Stat(target); err != nil {
		target = path
	}
	lockPath, err := sessionlock.PathFor(target)
	if err != nil {
		return transcript.BackupRepairReport{}, err
	}
	lock, err := sessionlock.TryAcquire(context.Background(), lockPath)
	if errors.Is(err, sessionlock.ErrBusy) {
		return transcript.BackupRepairReport{}, fmt.Errorf("%s is in use by a run; stop the server and try again", path)
	}
	if err != nil {
		return transcript.BackupRepairReport{}, fmt.Errorf("lock %s: %w", path, err)
	}
	defer lock.Close()
	report, err := transcript.RepairBackup(path, write, quarantine)
	if err != nil {
		return report, fmt.Errorf("%s: %w", path, err)
	}
	return report, nil
}
