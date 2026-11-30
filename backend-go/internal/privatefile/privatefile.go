// Package privatefile writes a file that holds a credential: mode 0600 in a folder created with
// mode 0700, replaced atomically so a reader sees the old content or all of the new.
package privatefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrExists is returned by Write without overwrite when the path is already taken.
var ErrExists = errors.New("the file already exists")

// Write writes data to path through a temporary file in the same folder (created 0600, synced,
// closed), then puts it in place and syncs the folder. A missing folder, and the folders above
// it, are created with mode 0700. Without overwrite an existing path (a link included) is never
// replaced and Write returns ErrExists: the temporary file is hard-linked to path, which fails
// atomically when the path exists, so two writers cannot both succeed.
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
		err = linkNew(temporaryPath, path)
	}
	if err != nil {
		return err
	}
	if handle, err := os.Open(dir); err == nil {
		_ = handle.Sync()
		_ = handle.Close()
	}
	return nil
}

// linkNew gives temporary the name path unless path exists. A file system without hard links
// falls back to a check followed by a rename, which leaves a short window for a second writer.
func linkNew(temporary, path string) error {
	err := os.Link(temporary, path)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%w: %s", ErrExists, path)
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		return fmt.Errorf("%w: %s", ErrExists, path)
	}
	return os.Rename(temporary, path)
}
