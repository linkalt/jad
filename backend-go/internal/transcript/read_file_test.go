package transcript

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type visitedRecord struct {
	offset int64
	line   string
}

func readFileRecords(t *testing.T, path string, start, end int64) ([]visitedRecord, int64, error) {
	t.Helper()
	var visited []visitedRecord
	scanned, err := ReadCompleteRecordsFile(path, start, end, func(offset int64, line []byte) error {
		visited = append(visited, visitedRecord{offset, string(line)})
		return nil
	})
	return visited, scanned, err
}

// The read visits only LF-terminated records before end, skips empty lines, stops at an
// incomplete record or one that crosses end, and leaves the file byte-identical.
func TestReadCompleteRecordsFileStopsAtTheFirstIncompleteRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	content := "{\"a\":1}\n\n{\"b\":2}\n{\"c\":3}\n{\"partial\""
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	all := []visitedRecord{{0, `{"a":1}`}, {9, `{"b":2}`}, {17, `{"c":3}`}}
	cases := []struct {
		name        string
		start, end  int64
		want        []visitedRecord
		wantScanned int64
	}{
		{"whole file", 0, int64(len(content)), all, 25},
		{"past the end", 0, 1 << 40, all, 25},
		{"from a later record", 9, 1 << 40, all[1:], 25},
		{"a record crosses the end", 0, 20, all[:2], 17},
		{"the end is a record boundary", 0, 17, all[:2], 17},
		{"empty range", 25, 25, nil, 25},
	}
	for _, test := range cases {
		visited, scanned, err := readFileRecords(t, path, test.start, test.end)
		if err != nil || scanned != test.wantScanned || !reflect.DeepEqual(visited, test.want) {
			t.Errorf("%s: visited %v scanned %d err %v; want %v scanned %d", test.name, visited, scanned, err, test.want, test.wantScanned)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != content {
		t.Fatalf("the read changed the file: %q, %v", data, err)
	}
}

func TestReadCompleteRecordsFileRefusesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	if err := os.WriteFile(path, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	visit := func(int64, []byte) error { return nil }
	if _, err := ReadCompleteRecordsFile(filepath.Join(dir, "missing.jsonl"), 0, 10, visit); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: %v, want os.ErrNotExist", err)
	}
	if _, err := ReadCompleteRecordsFile(path, 3, 10, visit); err == nil || !strings.Contains(err.Error(), "record boundary") {
		t.Errorf("start inside a record: %v", err)
	}
	if _, err := ReadCompleteRecordsFile(path, 5, 4, visit); err == nil {
		t.Error("an inverted range was accepted")
	}
	if _, err := ReadCompleteRecordsFile(path, 0, 10, nil); err == nil {
		t.Error("a nil visitor was accepted")
	}
	stop := errors.New("stop")
	scanned, err := ReadCompleteRecordsFile(path, 0, 1<<40, func(offset int64, _ []byte) error {
		if offset > 0 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || scanned != 8 {
		t.Errorf("visitor error: scanned %d err %v; want 8 and the visitor's error", scanned, err)
	}
}
