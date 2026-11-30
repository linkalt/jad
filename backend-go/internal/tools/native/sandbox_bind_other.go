//go:build !linux

package native

import (
	"errors"
	"os"
)

// sandboxPinsBinds is false: bwrap, whose binds sandboxBinds pins, runs on Linux only.
const sandboxPinsBinds = false

func openBindSource(path string, dir bool) (*os.File, error) {
	return nil, &os.PathError{Op: "openat2", Path: path, Err: errors.ErrUnsupported}
}

func openBindSourceBelow(root, path string) (*os.File, error) {
	return nil, &os.PathError{Op: "openat2", Path: path, Err: errors.ErrUnsupported}
}
