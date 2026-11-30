//go:build linux

package native

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// sandboxPinsBinds says bwrap launches bind open files here (sandboxBinds).
const sandboxPinsBinds = true

// openBindSource opens path (absolute, resolved: the rules judged it by that name) as a bind
// source: an O_PATH file, a folder when dir, reached without following any link
// (RESOLVE_NO_SYMLINKS), so a name a call replaced with a link since is refused. bwrap binds
// O_PATH files of folders and regular files alike.
func openBindSource(path string, dir bool) (*os.File, error) {
	return openBindAt(unix.AT_FDCWD, path, path, dir, unix.RESOLVE_NO_SYMLINKS)
}

// openBindSourceBelow opens path, a folder inside the folder root (both resolved), as a bind
// source from root's own open file, never leaving it (RESOLVE_BENEATH) nor following a link.
func openBindSourceBelow(root, path string) (*os.File, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, &os.PathError{Op: "openat2", Path: path, Err: errors.New("not inside " + root)}
	}
	parent, err := openBindSource(root, true)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return openBindAt(int(parent.Fd()), relative, path, true, unix.RESOLVE_BENEATH|unix.RESOLVE_NO_SYMLINKS)
}

// openBindAt opens name below dirfd (path is its full name) with openat2 and resolve. A kernel
// without openat2 (before 5.6) opens path without following a final link and keeps the file
// only when the kernel names it path: the same folder or file, reached without a link.
func openBindAt(dirfd int, name, path string, dir bool, resolve uint64) (*os.File, error) {
	flags := openBindFlags(dir)
	fd, err := unix.Openat2(dirfd, name, &unix.OpenHow{Flags: uint64(flags), Resolve: resolve})
	if errors.Is(err, unix.ENOSYS) {
		return openBindSourceChecked(path, flags)
	}
	if err != nil {
		return nil, &os.PathError{Op: "openat2", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// openBindFlags are the open flags of a bind source: a folder's when dir.
func openBindFlags(dir bool) int {
	flags := unix.O_PATH | unix.O_CLOEXEC
	if dir {
		flags |= unix.O_DIRECTORY
	}
	return flags
}

// openBindSourceChecked is openBindAt without openat2.
func openBindSourceChecked(path string, flags int) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	named, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil || stat.Mode&unix.S_IFMT == unix.S_IFLNK || named != filepath.Clean(path) {
		unix.Close(fd)
		return nil, &os.PathError{Op: "open", Path: path, Err: unix.ELOOP}
	}
	return os.NewFile(uintptr(fd), path), nil
}
