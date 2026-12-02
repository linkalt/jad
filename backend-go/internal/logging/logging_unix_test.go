//go:build unix

package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A log path that is not a regular file (a FIFO here, a character device such as
// /dev/stderr in practice) is used as it is: its mode is not tightened.
func TestNewLeavesTheModeOfANonRegularLogPathAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.fifo")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	// Opening a FIFO for writing blocks until a reader exists.
	reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	_, closer, err := New(Settings{File: path}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("a FIFO log path keeps its mode 0644, got %v", info.Mode().Perm())
	}
}
