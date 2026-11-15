//go:build !unix

package worktree

import (
	"context"
	"errors"
	"os"
)

// lockOverlay fails: the overlay materialiser needs Linux.
func lockOverlay(string) (*os.File, error) {
	return nil, errors.New("the overlay materialiser runs on Linux only")
}

// tryFlock fails: the overlay materialiser needs Linux.
func tryFlock(*os.File) (bool, error) {
	return false, errors.New("the overlay materialiser runs on Linux only")
}

// lockWorktreeList takes nothing: without flock only the process's own lock (lockFor) keeps
// the worktree list's changes apart.
func lockWorktreeList(context.Context, string) (*worktreeListLock, error) {
	return &worktreeListLock{}, nil
}
