// Package privatefile writes a file that holds a credential: mode 0600 in a folder created with
// mode 0700, replaced atomically so a reader sees the old content or all of the new.
package privatefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// ErrExists is returned by Write without overwrite when the path is already taken.
var ErrExists = errors.New("the file already exists")

// ErrDirSync is returned by Write when the file is in place but the folder could not be opened or
// synced afterwards, so the new name may not survive a crash. The file is not removed: a caller
// that needs durability treats the error as written-but-not-durable.
var ErrDirSync = errors.New("the folder was not synced")

// linkFile and syncDir are seams for tests; production uses the os calls.
var (
	linkFile = os.Link
	syncDir  = syncDirectory
)

// Write writes data to path through a temporary file in the same folder (created 0600, synced,
// closed), then puts it in place and syncs the folder. A missing folder, and the folders above
// it, are created with mode 0700. Without overwrite an existing path (a link included) is never
// replaced and Write returns ErrExists: the temporary file is hard-linked to path, which fails
// atomically when the path exists, so two writers cannot both succeed. When the file is in place
// but the folder sync fails, the error wraps ErrDirSync and the file stays.
func Write(path string, data []byte, overwrite bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(dir, ".private-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if overwrite {
		err = os.Rename(temporaryPath, path)
	} else {
		err = linkNew(temporaryPath, path, data)
	}
	if err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrDirSync, dir, err)
	}
	return nil
}

// linkNew gives the file the name path unless path exists. When the file system has no hard
// links it creates path exclusively and writes data into it, so the no-replace guarantee holds
// without a check-then-rename window. A reader may then see a partly written file for a moment.
func linkNew(temporary, path string, data []byte) error {
	err := linkFile(temporary, path)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%w: %s", ErrExists, path)
	}
	return createExclusive(path, data)
}

// createExclusive creates path with O_EXCL (a link at path, dangling or not, counts as taken),
// writes and syncs data, and removes the file it created when any step fails.
func createExclusive(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %s", ErrExists, path)
		}
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// syncDirectory opens and syncs a folder. It is skipped on Windows, and EINVAL or ENOTSUP from
// Sync (a file system without folder sync) is not an error.
func syncDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := handle.Sync()
	_ = handle.Close()
	if syncErr != nil && !dirSyncUnsupported(syncErr) {
		return syncErr
	}
	return nil
}

// dirSyncUnsupported reports a Sync error that means the file system has no folder sync.
func dirSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP)
}
