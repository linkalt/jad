package native

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

// sandboxBinds pin the sources of one bwrap launch's binds (SEC-05): each source is opened when
// the launch is built, right after the rules judged it, without following a link anywhere on
// its way (openBindSource), and bwrap binds the open file (--bind-fd, --ro-bind-fd) instead of
// resolving the name again when it starts. A folder a call swapped for a link in between is
// then refused, and one renamed away is still the one bound. files go to the child after the
// caller's own extra files, so the first is fd 3+offset there. A nil sandboxBinds binds by
// name: an overlay run's launch, whose names are resolved in its holder's mount, and a
// launcher that cannot hand files to its process.
type sandboxBinds struct {
	offset int
	files  []*os.File
	err    error
}

// newSandboxBinds pins the binds of a launch whose caller gives the child extraFiles files of
// its own, or is nil when the binds go by name (extraFiles sandboxBindsByName, or no pinning
// on this system).
func newSandboxBinds(extraFiles int) *sandboxBinds {
	if extraFiles < 0 || !sandboxPinsBinds {
		return nil
	}
	return &sandboxBinds{offset: extraFiles}
}

// sandboxBindsByName is the extra-file count of a launch whose binds go by name.
const sandboxBindsByName = -1

// writableRoot binds a writable root read-write; one that is gone is left out (--bind-try).
func (b *sandboxBinds) writableRoot(arguments []string, path string) []string {
	if b == nil {
		return append(arguments, "--bind-try", path, path)
	}
	file, err := openBindSource(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return arguments
	}
	return b.add(arguments, "--bind-fd", path, file, err)
}

// bind binds path (a folder when dir) read-write when write, else read-only.
func (b *sandboxBinds) bind(arguments []string, write bool, path string, dir bool) []string {
	flag := "--ro-bind"
	if write {
		flag = "--bind"
	}
	if b == nil {
		return append(arguments, flag, path, path)
	}
	file, err := openBindSource(path, dir)
	return b.add(arguments, flag+"-fd", path, file, err)
}

// keep shows keep again in its hidden folder, read-write when write; a keep with a root is
// opened below it (openBindSourceBelow).
func (b *sandboxBinds) keep(arguments []string, write bool, keep sandboxKeep) []string {
	if b == nil || keep.root == "" {
		return b.bind(arguments, write, keep.path, false)
	}
	flag := "--ro-bind-fd"
	if write {
		flag = "--bind-fd"
	}
	file, err := openBindSourceBelow(keep.root, keep.path)
	return b.add(arguments, flag, keep.path, file, err)
}

func (b *sandboxBinds) add(arguments []string, flag, path string, file *os.File, err error) []string {
	if err != nil {
		if b.err == nil {
			b.err = fmt.Errorf("pin the sandbox bind of %s (it may have changed since the sandbox checked it): %w", path, err)
		}
		return arguments
	}
	b.files = append(b.files, file)
	return append(arguments, flag, strconv.Itoa(3+b.offset+len(b.files)-1), path)
}

// close closes the pinned files.
func (b *sandboxBinds) close() {
	if b != nil {
		closeFiles(b.files)
	}
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}
