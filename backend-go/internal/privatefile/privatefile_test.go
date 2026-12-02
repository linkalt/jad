package privatefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestWriteCreatesPrivateFileAndFolders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "secret.json")
	if err := Write(path, []byte("one"), false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "one" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		for _, check := range []struct {
			path string
			want os.FileMode
		}{{path, 0o600}, {filepath.Dir(path), 0o700}, {filepath.Dir(filepath.Dir(path)), 0o700}} {
			info, err := os.Stat(check.path)
			if err != nil || info.Mode().Perm() != check.want {
				t.Errorf("%s mode = %v (%v), want %v", check.path, info.Mode().Perm(), err, check.want)
			}
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestWriteRefusesToReplaceUnlessAsked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.json")
	if err := Write(path, []byte("one"), false); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("two"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "one" {
		t.Fatalf("a refused write changed the file: %q", data)
	}
	if err := Write(path, []byte("two"), true); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "two" {
		t.Fatalf("content = %q", data)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v", info.Mode().Perm())
		}
	}
}

func TestWriteOverwriteTightensALooseFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	path := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), true); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestWriteDoesNotFollowADanglingLinkWithoutOverwrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.json")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), path); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("x"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "elsewhere")); err == nil {
		t.Fatal("the link target was created")
	}
}

// noHardLinks makes the link step fail the way a file system without hard links does.
func noHardLinks(t *testing.T) {
	t.Helper()
	previous := linkFile
	linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	t.Cleanup(func() { linkFile = previous })
}

func TestWriteWithoutHardLinksCreatesTheFileExclusively(t *testing.T) {
	noHardLinks(t)
	path := filepath.Join(t.TempDir(), "secret.json")
	if err := Write(path, []byte("one"), false); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "one" {
		t.Fatalf("content = %q, %v", data, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600", info.Mode().Perm())
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestWriteWithoutHardLinksNeverReplacesAnExistingPath(t *testing.T) {
	noHardLinks(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "old" {
		t.Fatalf("a refused write changed the file: %q", data)
	}
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), link); err != nil {
		t.Fatal(err)
	}
	if err := Write(link, []byte("x"), false); !errors.Is(err, ErrExists) {
		t.Fatalf("dangling link: err = %v, want ErrExists", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "elsewhere")); err == nil {
		t.Fatal("the link target was created")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestCreateExclusiveLeavesNothingWhenTheCreateFails(t *testing.T) {
	// The folder is missing: the exclusive create fails with a plain error and nothing remains.
	path := filepath.Join(t.TempDir(), "missing", "secret.json")
	if err := createExclusive(path, []byte("x")); err == nil || errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want a plain create error", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("path state = %v", err)
	}
}

func TestWriteReportsAFolderSyncErrorAndKeepsTheFile(t *testing.T) {
	cause := errors.New("sync failed")
	previous := syncDir
	syncDir = func(string) error { return cause }
	t.Cleanup(func() { syncDir = previous })
	for _, overwrite := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "secret.json")
		err := Write(path, []byte("kept"), overwrite)
		if !errors.Is(err, ErrDirSync) || !errors.Is(err, cause) {
			t.Fatalf("overwrite=%v: err = %v, want ErrDirSync wrapping the cause", overwrite, err)
		}
		if data, _ := os.ReadFile(path); string(data) != "kept" {
			t.Fatalf("overwrite=%v: the file was not kept: %q", overwrite, data)
		}
		if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
			t.Errorf("overwrite=%v: a temporary file was left: %v", overwrite, entries)
		}
	}
}

func TestSyncDirectoryReportsAnOpenError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("folder sync is skipped on Windows")
	}
	if err := syncDirectory(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a folder that cannot be opened was not reported")
	}
	if err := syncDirectory(t.TempDir()); err != nil {
		t.Fatalf("a normal folder sync failed: %v", err)
	}
}

func TestDirSyncUnsupportedIgnoresOnlyFileSystemsWithoutFolderSync(t *testing.T) {
	for _, err := range []error{syscall.EINVAL, syscall.ENOTSUP, &fs.PathError{Op: "sync", Err: syscall.EINVAL}} {
		if !dirSyncUnsupported(err) {
			t.Errorf("%v should be ignored", err)
		}
	}
	for _, err := range []error{syscall.EIO, syscall.ENOSPC, errors.New("other")} {
		if dirSyncUnsupported(err) {
			t.Errorf("%v should be reported", err)
		}
	}
}
