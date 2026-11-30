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
// It is the error the admin API maps to 501 (httpapi.ErrWorkspacesUnavailable).
var ErrReloadUnavailable = httpapi.ErrWorkspacesUnavailable

// errActiveRunModeChange is a layout that would change the server between one served workspace
// and several while a run is going. A session's canonical reference is bare ("s1") with one
// workspace and qualified ("a:s1") with several, so a switch under a running run would split the
// gate and run keys of the same session. It wraps sessionfs.ErrWorkspaceConflict (409).
var errActiveRunModeChange = fmt.Errorf("%w: switching between one workspace and several needs no run to be going; wait for the runs to end, or restart jad", sessionfs.ErrWorkspaceConflict)

// workspaceSnapshot is one load of the workspace layout: the served roots (start first) and
// every known workspace. It is never changed once published; a reload publishes a new one.
// watch are the files and folders whose change makes the automatic reload load the layout
// again, fingerprint their state when it was loaded.
type workspaceSnapshot struct {
	roots       []sessionfs.Root
	workspaces  []sessionfs.Workspace
	watch       []string
	fingerprint layoutFingerprint
	// remoteAPI is the server.remote_api the load read; set by loadSnapshot only.
	remoteAPI sessionfs.RemoteAPISettings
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
	if err == nil {
		err = r.commitSnapshot(next)
	}
	if errors.Is(err, errActiveRunModeChange) {
		// Not a bad layout: it loads once the runs end, so the next check tries it again (it
		// is not recorded in failedLayout). The warning is given once per state of the files.
		if !maps.Equal(fingerprint, r.deferredLayout) {
			r.deferredLayout = fingerprint
			r.logger.Warn("the workspace layout changed but is not served while runs are going; it is loaded again when they end", "error", err)
		}
		return
	}
	if err != nil {
		r.failedLayout = fingerprint
		r.logger.Warn("the workspace layout changed but does not load; the last loaded one stays in use", "error", err)
	}
}

// ReloadWorkspaces loads global.json and the workspace.json files again and serves what they
// now say: workspaces added to or removed from global.json, the profile_message rules, the
// libraries, the tool definition files and server.remote_api (on, off, its limits, token table
// and listener; see Service.ReconfigureRemoteAPI). The other server settings and the start
// workspace stay as the server started; a layout that does not load, names another start
// workspace or has a server.remote_api that cannot be served keeps the last good layout and
// remote API and returns the error (wrapping sessionfs.ErrInvalidWorkspace). A
// layout that switches the server between one workspace and several while a run is going is
// refused with sessionfs.ErrWorkspaceConflict and stays on disk for the next reload. It returns
// every known workspace.
func (r *Resolver) ReloadWorkspaces(ctx context.Context) ([]httpapi.WorkspaceInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.reloadOptions == nil {
		return nil, ErrReloadUnavailable
	}
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	next, err := r.loadSnapshot()
	if err == nil {
		err = r.commitSnapshot(next)
	}
	if err != nil {
		return nil, err
	}
	return workspaceInfos(next.workspaces), nil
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
	if len(current.roots) == 1 && r.hasActiveRuns() {
		// A second workspace switches the server from one to several. Refused before
		// global.json is touched (loadSnapshot checks again for a run that starts after this).
		return httpapi.WorkspaceInfo{}, errActiveRunModeChange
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
	if err == nil {
		err = r.commitSnapshot(next)
	}
	if err != nil {
		if restoreErr := backup.Restore(); restoreErr != nil {
			return httpapi.WorkspaceInfo{}, errors.Join(err, fmt.Errorf("put %s back: %w", settingPath, restoreErr))
		}
		return httpapi.WorkspaceInfo{}, err
	}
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
		return nil, fmt.Errorf("%w: the workspace layout does not load: %w", sessionfs.ErrInvalidWorkspace, err)
	}
	if len(current.roots) > 0 && (len(loaded.Roots) == 0 || loaded.Roots[0].ID != current.roots[0].ID || loaded.Roots[0].Directory != current.roots[0].Directory) {
		return nil, fmt.Errorf("%w: the start workspace would change from %s; restart jad to serve another start workspace", sessionfs.ErrInvalidWorkspace, current.roots[0].ID)
	}
	if len(current.roots) > 0 && (len(current.roots) == 1) != (len(loaded.Roots) == 1) && r.hasActiveRuns() {
		return nil, errActiveRunModeChange
	}
	for _, warning := range loaded.Warnings {
		r.logger.Warn("workspace layout reloaded with a warning", "warning", warning)
	}
	next := newWorkspaceSnapshot(loaded.Roots, loaded.Workspaces, r.reloadOptions)
	next.remoteAPI = loaded.Server.RemoteAPI
	next.fingerprint = fingerprintLayout(next.watch)
	for path, state := range before {
		if _, watched := next.fingerprint[path]; watched {
			next.fingerprint[path] = state
		}
	}
	return next, nil
}

// commitSnapshot applies next's server.remote_api and then serves next; reloadMu is held. A
// server.remote_api that cannot be served leaves the snapshot and the remote API in force as
// they are and returns the error, wrapping sessionfs.ErrInvalidWorkspace.
func (r *Resolver) commitSnapshot(next *workspaceSnapshot) error {
	if r.remoteAPIReload != nil {
		if err := r.remoteAPIReload(next.remoteAPI); err != nil {
			return fmt.Errorf("%w: %w", sessionfs.ErrInvalidWorkspace, err)
		}
	}
	r.publishSnapshot(next)
	return nil
}

// setRemoteAPIReload makes every reload apply server.remote_api through reload first.
func (r *Resolver) setRemoteAPIReload(reload func(sessionfs.RemoteAPISettings) error) {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()
	r.remoteAPIReload = reload
}

// publishSnapshot serves next; reloadMu is held. The session list's cached settings were
// composed with the old layouts, so they go.
func (r *Resolver) publishSnapshot(next *workspaceSnapshot) {
	r.snapshot.Store(next)
	r.failedLayout, r.deferredLayout = nil, nil
	r.listSettingsCache.clear()
}

// SetHasActiveRuns sets the check that tells whether any run is going. The HTTP handler owns
// the run registry, so the service sets it once the handler is built.
func (r *Resolver) SetHasActiveRuns(active func() bool) {
	r.hasActiveRunsFn.Store(&active)
}

// hasActiveRuns reports whether a run is going: one in the HTTP run registry (the check set by
// SetHasActiveRuns) or a persistent run the resolver tracks itself. It takes no lock the reload
// path holds (the registry's counter is atomic and runStops.mu is a leaf), so it is safe under
// reloadMu.
func (r *Resolver) hasActiveRuns() bool {
	if active := r.hasActiveRunsFn.Load(); active != nil && (*active)() {
		return true
	}
	return r.runStops.count() > 0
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
