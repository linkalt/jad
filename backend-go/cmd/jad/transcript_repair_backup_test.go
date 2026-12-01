package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionlock"
)

func TestTranscriptRepairBackupWalksFoldersAndSkipsASessionInUse(t *testing.T) {
	root := t.TempDir()
	record := `{"type":"message","role":"user","content":"x"}` + "\n"
	damaged := record + "{oops\n" + record
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	idle := filepath.Join(root, "sessions", "a", "messages.backup.jsonl")
	busy := filepath.Join(root, "sessions", "b", "messages.backup.jsonl")
	clean := filepath.Join(root, "sessions", "c", "messages.backup.jsonl")
	loose := filepath.Join(root, "loose", "old-backup.jsonl")
	notes := filepath.Join(root, "sessions", "a", "notes.jsonl")
	write(idle, damaged)
	write(busy, damaged)
	write(clean, record)
	write(loose, damaged)
	write(notes, damaged)
	// A run holds the lock of the session's messages.jsonl, not of the backup.
	write(filepath.Join(filepath.Dir(busy), "messages.jsonl"), record)
	lockPath, err := sessionlock.PathFor(filepath.Join(filepath.Dir(busy), "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := sessionlock.Acquire(context.Background(), lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	var stdout, stderr bytes.Buffer
	streams := commandStreams{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := dispatchCommand([]string{"transcript", "repair-backup", "--dry-run", root, loose}, streams); !isExit(err, exitFailed) {
		t.Fatalf("dry run: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{
		idle + ": would drop 1 lines, keeps 2 records",
		"  line 2, byte " + strconv.Itoa(len(record)) + ": is not a JSON object",
		clean + ": ok, 1 records",
		loose + ": would drop 1 lines, keeps 2 records",
		"3 backups read, 2 damaged, 0 repaired",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry run stdout lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(stderr.String(), busy+" is in use by a run") {
		t.Fatalf("dry run stderr:\n%s", stderr.String())
	}
	for _, path := range []string{idle, busy, loose, notes} {
		if data, _ := os.ReadFile(path); string(data) != damaged {
			t.Fatalf("the dry run changed %s: %q", path, data)
		}
	}

	stdout.Reset()
	stderr.Reset()
	if err := dispatchCommand([]string{"transcript", "repair-backup", "--quarantine", root, loose}, streams); !isExit(err, exitFailed) {
		t.Fatalf("repair: %v (stderr %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), idle+": dropped 1 lines, keeps 2 records") || !strings.Contains(stdout.String(), "3 backups read, 2 damaged, 2 repaired") {
		t.Fatalf("repair stdout:\n%s", stdout.String())
	}
	for _, path := range []string{idle, loose} {
		if data, _ := os.ReadFile(path); string(data) != record+record {
			t.Fatalf("%s = %q after the repair", path, data)
		}
		kept, _ := filepath.Glob(path + ".corrupt-*")
		if len(kept) != 1 || !strings.Contains(stdout.String(), "the original is kept as "+kept[0]) {
			t.Fatalf("quarantined files of %s: %v", path, kept)
		}
		if data, _ := os.ReadFile(kept[0]); string(data) != damaged {
			t.Fatalf("the quarantined original = %q", data)
		}
	}
	if data, _ := os.ReadFile(busy); string(data) != damaged {
		t.Fatalf("the backup of a session in use was changed: %q", data)
	}
	if data, _ := os.ReadFile(notes); string(data) != damaged {
		t.Fatal("a file not named messages.backup.jsonl in a folder was changed")
	}

	// Without --quarantine the original is not kept.
	held.Close()
	stdout.Reset()
	stderr.Reset()
	if err := dispatchCommand([]string{"transcript", "repair-backup", filepath.Dir(busy)}, streams); err != nil {
		t.Fatalf("repair of the idle session: %v (stderr %s)", err, stderr.String())
	}
	if data, _ := os.ReadFile(busy); string(data) != record+record {
		t.Fatalf("busy backup = %q after the lock was released", data)
	}
	if kept, _ := filepath.Glob(busy + ".corrupt-*"); len(kept) != 0 {
		t.Fatalf("a file was kept without --quarantine: %v", kept)
	}
}

func TestTranscriptRepairBackupUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	streams := commandStreams{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := dispatchCommand([]string{"transcript", "repair-backup"}, streams); !isExit(err, exitFailed) {
		t.Fatalf("no path: %v", err)
	}
	if err := dispatchCommand([]string{"transcript", "repair-backup", "--nope", "x"}, streams); !isExit(err, exitFailed) {
		t.Fatalf("unknown flag: %v", err)
	}
	if err := dispatchCommand([]string{"transcript", "repair-backup", filepath.Join(t.TempDir(), "missing")}, streams); !isExit(err, exitFailed) {
		t.Fatalf("missing path: %v", err)
	}
	if !strings.Contains(transcriptUsage, "repair-backup [--dry-run] [--quarantine]") {
		t.Fatal("the usage does not list repair-backup")
	}
}
