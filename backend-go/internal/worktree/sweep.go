package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Sweep removes what crashed overlay creations left for the repository whose common git
// directory is common, then collects its base cache (sweepBases). A creation is dead when its
// overlay lock is free and its record says creating (a crash cut Create off), or when it has no
// record at all and its folder is older than options.Timeout (the moment between the folder's
// mkdir and its lock in another server, or a version without the creating phase; with no
// timeout such a folder is kept). Such a run
// never ran: its overlay folder, its worktree folder (only when that holds at most a .git file)
// and git's entry for it (git worktree prune) are removed. Running and collect-pending runs are
// never touched: their work is in their layers, and recovery collects them. The overlay folders
// looked at are those beside options.Dir's worktrees (or DefaultDirName's) and those the base
// cache names as holders. Sweep returns the overlay folders it removed; what it cannot remove is
// left for the next sweep.
//
// Lock order is Create's: the repository's in-process lock, a dead run's overlay lock (never
// waited for), then the worktree list's lock; the base cache is collected after the list's lock
// is let go.
func Sweep(ctx context.Context, common string, options Options) []string {
	tree := &Tree{options: options, common: common}
	lock := lockFor(common)
	lock.Lock()
	defer lock.Unlock()
	removed := tree.sweepOverlays(ctx)
	tree.sweepBases(ctx)
	return removed
}

// deadOverlay is an overlay folder of a creation nobody finishes, with its lock held.
type deadOverlay struct {
	dir  string
	lock *os.File
}

// sweepOverlays removes the dead creations (Sweep); the caller holds the repository's lock.
func (t *Tree) sweepOverlays(ctx context.Context) []string {
	var dead []deadOverlay
	defer func() {
		for _, found := range dead {
			_ = found.lock.Close()
		}
	}()
	for _, parent := range t.overlayParents() {
		entries, err := os.ReadDir(parent)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			if found, ok := t.deadCreation(filepath.Join(parent, entry.Name())); ok {
				dead = append(dead, found)
			}
		}
	}
	if len(dead) == 0 {
		return nil
	}
	if t.options.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.options.Timeout)
		defer cancel()
	}
	list, err := lockWorktreeList(ctx, t.common)
	if err != nil {
		return nil
	}
	defer list.unlock()
	var removed []string
	for _, found := range dead {
		if removeDeadCreation(found.dir) == nil {
			removed = append(removed, found.dir)
		}
	}
	if len(removed) > 0 {
		// git's entries of the removed worktree folders go with their gitdir.
		_, _ = run(ctx, t.options, t.common, "worktree", "prune")
	}
	return removed
}

// overlayParents are the .overlay folders the repository's runs may have: beside the
// worktrees of options.Dir (or DefaultDirName), and the folders of the holders the base cache
// names.
func (t *Tree) overlayParents() []string {
	dir := t.options.Dir
	if dir == "" {
		dir = filepath.Join(t.common, DefaultDirName)
	}
	parents := []string{filepath.Join(dir, overlayDirName)}
	entries, _ := os.ReadDir(t.baseFolder())
	for _, entry := range entries {
		if !entry.IsDir() || !isCommitID(entry.Name()) {
			continue
		}
		holders, _ := readBaseRefs(filepath.Join(t.baseFolder(), entry.Name(), baseRefsName))
		for _, holder := range holders {
			parent := filepath.Dir(holder)
			if filepath.IsAbs(holder) && filepath.Base(parent) == overlayDirName && !slices.Contains(parents, parent) {
				parents = append(parents, parent)
			}
		}
	}
	return parents
}

// deadCreation reports whether dir is the overlay folder of a creation nobody finishes, and
// then returns it with its lock held. The record is read before the lock is tried, so a running
// or collect-pending run is never locked here, not even for a moment (an Open in between would
// take it as held); the record is read again under the lock.
func (t *Tree) deadCreation(dir string) (deadOverlay, bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return deadOverlay{}, false
	}
	// Taken before the lock is: making the lock file changes the folder's time. Without a
	// timeout no folder without a record counts as old.
	old := t.options.Timeout > 0 && time.Since(info.ModTime()) > t.options.Timeout
	if !creationPhase(dir, old) {
		return deadOverlay{}, false
	}
	lock, err := lockOverlay(dir)
	if err != nil {
		return deadOverlay{}, false
	}
	if !creationPhase(dir, old) {
		_ = lock.Close()
		return deadOverlay{}, false
	}
	return deadOverlay{dir: dir, lock: lock}, true
}

// creationPhase reports whether the record in dir says creating, or, with old set, whether
// there is none. A record that cannot be read is left alone.
func creationPhase(dir string, old bool) bool {
	data, err := os.ReadFile(filepath.Join(dir, overlayStateName))
	if errors.Is(err, os.ErrNotExist) {
		return old
	}
	var state overlayState
	if err != nil || json.Unmarshal(data, &state) != nil {
		return false
	}
	return state.Mode == MaterializeOverlay && state.Phase == PhaseCreating
}

// removeDeadCreation removes the worktree folder of the dead creation whose overlay folder is
// dir, and then dir. The worktree folder is removed only when it holds at most a .git file
// (git worktree add --no-checkout, and the session's working directory made in it): anything
// else is not a run's that never ran, and then both are kept.
func removeDeadCreation(dir string) error {
	path := filepath.Join(filepath.Dir(filepath.Dir(dir)), filepath.Base(dir))
	if info, err := os.Lstat(path); err == nil {
		if !info.IsDir() || !onlyGitFile(path) {
			return errors.New("the worktree folder of the dead creation holds more than its .git file")
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return removeAllWritable(dir)
}

// onlyGitFile reports whether the folder at path holds nothing but folders and, at its top, a
// regular .git file.
func onlyGitFile(path string) bool {
	clean := true
	_ = filepath.WalkDir(path, func(name string, entry os.DirEntry, err error) error {
		switch {
		case err != nil:
			clean = false
		case entry.IsDir():
			return nil
		case name == filepath.Join(path, ".git") && entry.Type().IsRegular():
			return nil
		default:
			clean = false
		}
		if !clean {
			return filepath.SkipAll
		}
		return nil
	})
	return clean
}
