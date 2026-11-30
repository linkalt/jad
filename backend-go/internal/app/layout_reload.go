package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"jad/backend-go/internal/contentlibrary"
	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
)

// layoutCheckInterval is how often, at most, the resolver looks at the files of the workspace
// layout for a change (the precedent is the remote token table's check, tokenFileCheckInterval).
const layoutCheckInterval = 250 * time.Millisecond

// ErrReloadUnavailable is a reload or registration on a resolver that has no options to load
// the workspace layout again (it was not made from a LoadConfig of the workspace layout).
var ErrReloadUnavailable = errors.New("the workspaces of this server cannot be loaded again")

// workspaceSnapshot is one load of the workspace layout: the served roots (start first) and
// every known workspace. It is never changed once published; a reload publishes a new one.
// watch are the files and folders whose change makes the automatic reload load the layout
// again, fingerprint their state when it was loaded.
type workspaceSnapshot struct {
	roots       []sessionfs.Root
	workspaces  []sessionfs.Workspace
	watch       []string
	fingerprint layoutFingerprint
}

// layoutFingerprint is the state of each watched path: kind, size, modification time and mode,
// or "missing".
type layoutFingerprint map[string]string

func newWorkspaceSnapshot(roots []sessionfs.Root, workspaces []sessionfs.Workspace, reload *sessionfs.LoadOptions) *workspaceSnapshot {
	snapshot := &workspaceSnapshot{roots: slices.Clone(roots), workspaces: slices.Clone(workspaces)}
	if reload != nil {
		snapshot.watch = layoutWatchPaths(snapshot.roots, snapshot.workspaces, reload.WorkingDir)
	}
	return snapshot
}

// layoutWatchPaths are the files a load of the layout reads its settings from: both places of
// global.json, the working folder's workspace.json, the workspace.json of every known workspace
// (served or skipped, so fixing one is seen) and the folders the tool_definition_paths globs
// depend on.
func layoutWatchPaths(roots []sessionfs.Root, workspaces []sessionfs.Workspace, cwd string) []string {
	paths := []string{filepath.Join(cwd, ".jad", "global.json"), filepath.Join(cwd, ".jad", "workspace.json")}
	for _, root := range roots {
		if root.GlobalJadRoot != "" {
			paths = append(paths, filepath.Join(root.GlobalJadRoot, "global.json"))
		}
		if root.Layout != nil {
			if root.Layout.WorkspaceSetting != "" {
				paths = append(paths, root.Layout.WorkspaceSetting)
			}
			paths = append(paths, root.Layout.ToolDefinitionWatchDirs...)
		}
	}
	for _, workspace := range workspaces {
		paths = append(paths, filepath.Join(workspace.Directory, ".jad", "workspace.json"))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func fingerprintLayout(paths []string) layoutFingerprint {
	fingerprint := make(layoutFingerprint, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			fingerprint[path] = "missing"
			continue
		}
		fingerprint[path] = fmt.Sprintf("%s|%d|%d", info.Mode(), info.Size(), info.ModTime().UnixNano())
	}
	return fingerprint
}

// currentSnapshot is the published snapshot, without looking for a change on disk.
func (r *Resolver) currentSnapshot() *workspaceSnapshot {
	if snapshot := r.snapshot.Load(); snapshot != nil {
		return snapshot
	}
	return &workspaceSnapshot{}
}

// currentRoots are the served roots of the published snapshot. Callers must not change the
// slice. It does not look for a change on disk, so it is the one to use under mu or settingsMu.
func (r *Resolver) currentRoots() []sessionfs.Root {
	return r.currentSnapshot().roots
}

// liveRoots are the served roots after the throttled check for a changed layout
// (maybeRefreshLayout). Callers must not change the slice nor hold mu or settingsMu.
func (r *Resolver) liveRoots() []sessionfs.Root {
	r.maybeRefreshLayout()
	return r.currentRoots()
}

// maybeRefreshLayout loads the workspace layout again when one of the watched files changed
// since the snapshot was loaded, at most once per layoutCheckInterval. A layout that does not
// load (a half-written or wrong file) keeps the last good snapshot and is logged once per
// state of the files.
func (r *Resolver) maybeRefreshLayout() {
	if r.reloadOptions == nil {
		return
	}
	now := time.Now().UnixNano()
	last := r.lastLayoutCheck.Load()
	if now-last < int64(layoutCheckInterval) || !r.lastLayoutCheck.CompareAndSwap(last, now) {
		return
	}
	current := r.currentSnapshot()
	fingerprint := fingerprintLayout(current.watch)
	if maps.Equal(fingerprint, current.fingerprint) {
		return
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	if r.currentSnapshot() != current || maps.Equal(fingerprint, r.failedLayout) {
		return
	}
	next, err := r.loadSnapshot()
	if err != nil {
		r.failedLayout = fingerprint
		r.logger.Warn("the workspace layout changed but does not load; the last loaded one stays in use", "error", err)
		return
	}
	r.publishSnapshot(next)
}

// ReloadWorkspaces loads global.json and the workspace.json files again and serves what they
// now say: workspaces added to or removed from global.json, the profile_message rules, the
// libraries and the tool definition files. The server settings and the start workspace stay
// as the server started; a layout that does not load, or names another start workspace,
// keeps the last good one and returns the error. It returns every known workspace.
func (r *Resolver) ReloadWorkspaces() ([]sessionfs.Workspace, error) {
	if r.reloadOptions == nil {
		return nil, ErrReloadUnavailable
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	next, err := r.loadSnapshot()
	if err != nil {
		return nil, err
	}
	r.publishSnapshot(next)
	return slices.Clone(next.workspaces), nil
}

// RegisterWorkspace lists the workspace {id, path, label} in global.json and serves it at once.
// A bad id or path, or a folder that is no workspace, wraps sessionfs.ErrInvalidWorkspace; an
// id or folder a known workspace has wraps sessionfs.ErrWorkspaceConflict. When the layout
// does not load with the new entry, or the new workspace is skipped (a broken workspace.json),
// global.json is put back as it was and the error returned.
func (r *Resolver) RegisterWorkspace(ctx context.Context, id, path, label string) (httpapi.WorkspaceInfo, error) {
	if err := ctx.Err(); err != nil {
		return httpapi.WorkspaceInfo{}, err
	}
	if r.reloadOptions == nil {
		return httpapi.WorkspaceInfo{}, ErrReloadUnavailable
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	current := r.currentSnapshot()
	if len(current.roots) == 0 || current.roots[0].Layout == nil || current.roots[0].GlobalJadRoot == "" {
		return httpapi.WorkspaceInfo{}, ErrReloadUnavailable
	}
	home := strings.TrimSpace(r.reloadOptions.Environment["HOME"])
	id = strings.TrimSpace(id)
	dir, err := sessionfs.WorkspaceEntry(id, path, home)
	if err != nil {
		return httpapi.WorkspaceInfo{}, err
	}
	for _, known := range current.workspaces {
		if known.ID == id {
			return httpapi.WorkspaceInfo{}, fmt.Errorf("%w: workspace id %s is taken", sessionfs.ErrWorkspaceConflict, id)
		}
		if sessionfs.SameDirectory(known.Directory, dir) {
			return httpapi.WorkspaceInfo{}, fmt.Errorf("%w: %s is already workspace %s", sessionfs.ErrWorkspaceConflict, dir, known.ID)
		}
	}
	settingPath := current.roots[0].Layout.RootSetting
	if settingPath == "" {
		settingPath = filepath.Join(current.roots[0].GlobalJadRoot, "global.json")
	}
	if err := ctx.Err(); err != nil {
		return httpapi.WorkspaceInfo{}, err
	}
	backup, err := sessionfs.AppendGlobalWorkspace(settingPath, home, id, path, label)
	if err != nil {
		return httpapi.WorkspaceInfo{}, err
	}
	next, err := r.loadSnapshot()
	var info httpapi.WorkspaceInfo
	if err == nil {
		info, err = registeredWorkspace(next, id)
	}
	if err != nil {
		if restoreErr := backup.Restore(); restoreErr != nil {
			return httpapi.WorkspaceInfo{}, errors.Join(err, fmt.Errorf("put %s back: %w", settingPath, restoreErr))
		}
		return httpapi.WorkspaceInfo{}, err
	}
	r.publishSnapshot(next)
	return info, nil
}

// registeredWorkspace is the workspace id of snapshot, an error when it is not served.
func registeredWorkspace(snapshot *workspaceSnapshot, id string) (httpapi.WorkspaceInfo, error) {
	for _, workspace := range snapshot.workspaces {
		if workspace.ID != id {
			continue
		}
		if workspace.Unavailable != "" {
			return httpapi.WorkspaceInfo{}, fmt.Errorf("%w: %s", sessionfs.ErrInvalidWorkspace, workspace.Unavailable)
		}
		return workspaceInfo(workspace), nil
	}
	return httpapi.WorkspaceInfo{}, fmt.Errorf("%w: workspace %s is not served after the reload", sessionfs.ErrInvalidWorkspace, id)
}

// loadSnapshot loads the layout again into a new snapshot without publishing it; reloadMu is
// held. The fingerprint keeps, for a path both snapshots watch, its state from before the load,
// so a file changed while the load read it is seen as changed at the next check.
func (r *Resolver) loadSnapshot() (*workspaceSnapshot, error) {
	current := r.currentSnapshot()
	before := fingerprintLayout(current.watch)
	loaded, err := sessionfs.Load(*r.reloadOptions)
	if err != nil {
		return nil, err
	}
	if len(current.roots) > 0 && (len(loaded.Roots) == 0 || loaded.Roots[0].ID != current.roots[0].ID || loaded.Roots[0].Directory != current.roots[0].Directory) {
		return nil, fmt.Errorf("the start workspace would change from %s; restart jad to serve another start workspace", current.roots[0].ID)
	}
	for _, warning := range loaded.Warnings {
		r.logger.Warn("workspace layout reloaded with a warning", "warning", warning)
	}
	next := newWorkspaceSnapshot(loaded.Roots, loaded.Workspaces, r.reloadOptions)
	next.fingerprint = fingerprintLayout(next.watch)
	for path, state := range before {
		if _, watched := next.fingerprint[path]; watched {
			next.fingerprint[path] = state
		}
	}
	return next, nil
}

// publishSnapshot serves next; reloadMu is held. The session list's cached settings were
// composed with the old layouts, so they go.
func (r *Resolver) publishSnapshot(next *workspaceSnapshot) {
	r.snapshot.Store(next)
	r.failedLayout = nil
	r.listSettingsCache.clear()
}

// WorkspaceIDs are the ids of the served workspaces, start first, after the check for a
// changed layout; the remote API limits each token row to one of them.
func (r *Resolver) WorkspaceIDs() []string {
	roots := r.liveRoots()
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		ids = append(ids, root.ID)
	}
	return ids
}

// WorkspaceLibraries are the libraries of the served workspace ("" is the start workspace),
// after the check for a changed layout; contentlibrary.ErrUnknownWorkspace when it serves none.
func (r *Resolver) WorkspaceLibraries(workspace string) (*sessionfs.Libraries, error) {
	roots := r.liveRoots()
	if workspace == "" && len(roots) > 0 {
		workspace = roots[0].ID
	}
	for _, root := range roots {
		if root.ID == workspace && root.Layout != nil && root.Layout.Libraries != nil {
			return root.Layout.Libraries, nil
		}
	}
	return nil, contentlibrary.ErrUnknownWorkspace
}
