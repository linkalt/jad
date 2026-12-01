package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	mcpclient "jad/backend-go/internal/tools/mcp"
	"jad/backend-go/internal/tools/native"
)

func (r *Resolver) ListSessionConfigs(ctx context.Context) ([]httpapi.CatalogFileInfo, bool, error) {
	if err := requireSettingsContext(ctx); err != nil {
		return nil, false, err
	}
	result, err := sessionfs.ListSessionFilesReport(r.liveRoots())
	if err != nil {
		return nil, false, mapCatalogFileError(err)
	}
	listing := make([]httpapi.CatalogFileInfo, 0, len(result.Files)+len(result.Skipped))
	for _, file := range result.Files {
		listing = append(listing, httpapi.CatalogFileInfo{ID: file.ID, ETag: file.ETag, Name: file.Name})
	}
	for _, skipped := range result.Skipped {
		listing = append(listing, httpapi.CatalogFileInfo{ID: skipped.ID, Error: skipped.Error})
	}
	return listing, result.Truncated, nil
}

func (r *Resolver) ReadSessionConfig(ctx context.Context, reference string) (httpapi.CatalogFile, error) {
	if err := requireSettingsContext(ctx); err != nil {
		return httpapi.CatalogFile{}, err
	}
	file, err := sessionfs.ReadSessionFile(r.liveRoots(), reference)
	if err != nil {
		return httpapi.CatalogFile{}, mapCatalogFileError(err)
	}
	return httpapi.CatalogFile{CatalogFileInfo: httpapi.CatalogFileInfo{ID: file.ID, ETag: file.ETag}, Data: file.Data}, nil
}

func (r *Resolver) WriteSessionConfig(ctx context.Context, reference string, data []byte, ifMatch, ifNoneMatch string) (httpapi.CatalogFileInfo, bool, error) {
	if err := requireSettingsContext(ctx); err != nil {
		return httpapi.CatalogFileInfo{}, false, err
	}
	// The published roots: a fork calls this under the gate, where no layout is loaded.
	roots := r.currentRoots()
	r.settingsMu.Lock()
	defer r.settingsMu.Unlock()
	info, created, err := sessionfs.WriteSessionFile(roots, reference, data, sessionfs.WriteCondition{IfMatch: ifMatch, IfNoneMatch: ifNoneMatch}, true)
	if err != nil {
		return httpapi.CatalogFileInfo{}, false, mapCatalogFileError(err)
	}
	return httpapi.CatalogFileInfo{ID: info.ID, ETag: info.ETag}, created, nil
}

func (r *Resolver) CheckSessionConfigDelete(ctx context.Context, reference, ifMatch string) (string, error) {
	if err := requireSettingsContext(ctx); err != nil {
		return "", err
	}
	location, err := sessionfs.CheckSessionDelete(r.liveRoots(), reference, ifMatch)
	if err != nil {
		return "", mapCatalogFileError(err)
	}
	return location.Reference, nil
}

func (r *Resolver) DeleteSessionConfig(ctx context.Context, reference, ifMatch string, deleteState bool) error {
	if err := requireSettingsContext(ctx); err != nil {
		return err
	}
	// The published roots: a fork calls this under the gate, where no layout is loaded.
	roots := r.currentRoots()
	r.settingsMu.Lock()
	defer r.settingsMu.Unlock()
	location, locateErr := sessionfs.Resolve(roots, reference)
	// Read before the file goes: where the session's tools keep their folders (CORE-18).
	var targets sessionfs.SessionDeleteTargets
	if locateErr == nil {
		targets = sessionfs.DeleteTargetsOf(location)
	}
	stateDir, err := sessionfs.DeleteSessionFile(roots, reference, ifMatch, deleteState)
	if stateDir != "" {
		r.forgetStores(stateDir)
	}
	if locateErr == nil {
		r.listSettingsCache.drop(location.File)
	}
	if locateErr == nil && (err == nil || sessionFileGone(location.File)) {
		r.releaseSessionChildren(location.File)
		// stateDir is set only when this delete removed the file with state=delete.
		r.releaseSessionTools(targets, stateDir != "")
	}
	return mapCatalogFileError(err)
}

// releaseSessionTools closes the async hosts and sub-agent managers kept in the folders only the
// deleted session uses (its state folder and relocated tool storage), so none outlives the session
// in memory; a session created again under the name opens new ones. With purge (state=delete,
// after this delete removed the file) it then removes those folders, again after the close so
// nothing the close wrote stays, and has every other open async host and sub-agent manager, and
// each shared sub-agent storage directory no manager has open, forget the session's records,
// manifests and (where the storage deletes them) transcripts. A failed removal is logged: the
// session is already gone. The caller holds settingsMu; mu is never held across a close or a
// file operation.
func (r *Resolver) releaseSessionTools(targets sessionfs.SessionDeleteTargets, purge bool) {
	exclusive := targets.ExclusiveDirs()
	hosts, managers := r.evictSessionTools(exclusive)
	// Sub-agents first: they report their end to the async hosts (as in Resolver.Close).
	for _, manager := range managers {
		_ = manager.Close()
	}
	var closing sync.WaitGroup
	for _, host := range hosts {
		closing.Go(host.Close)
	}
	closing.Wait()
	if !purge || targets.Reference == "" {
		return
	}
	for _, dir := range exclusive {
		if err := os.RemoveAll(dir); err != nil {
			r.logger.Warn("remove a deleted session's folder", "dir", dir, "error", err)
		}
	}
	prefix := sessionKey(targets.Reference, "")
	for _, manager := range r.asyncManagers() {
		manager.DeleteOwnersWithPrefix(prefix, reasonSessionDelete)
	}
	for _, manager := range r.subagentManagerList() {
		manager.DeleteOwnersWithPrefix(prefix, reasonSessionDelete)
	}
	for _, storage := range targets.SubagentDirs {
		if r.existingSubagentManager(storage.Dir) != nil {
			continue // its manager forgot the session's runs above
		}
		native.DeleteSubagentManifests(storage.Dir, prefix, storage.DeleteTranscripts, r.logger)
	}
}

// evictSessionTools takes out of the resolver the async hosts and sub-agent managers whose folder
// is one of dirs or lies below one, and returns them for the caller to close. A host or manager of
// such a folder that is being built is waited for first, so none is published after the eviction.
func (r *Resolver) evictSessionTools(dirs []string) ([]*native.AsyncHost, []*native.SubagentManager) {
	if len(dirs) == 0 {
		return nil, nil
	}
	inside := func(key string) bool {
		key = filepath.Clean(key)
		for _, dir := range dirs {
			if key == dir || strings.HasPrefix(key, dir+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	for {
		r.mu.Lock()
		var pending []chan struct{}
		for key, build := range r.subagentBuilds {
			if inside(key) {
				pending = append(pending, build.done)
			}
		}
		for key, done := range r.asyncBuilds {
			if inside(key) {
				pending = append(pending, done)
			}
		}
		if len(pending) > 0 {
			r.mu.Unlock()
			for _, done := range pending {
				<-done
			}
			continue
		}
		var hosts []*native.AsyncHost
		for key, host := range r.asyncHosts {
			if inside(key) {
				hosts = append(hosts, host)
				delete(r.asyncHosts, key)
			}
		}
		var managers []*native.SubagentManager
		for key, manager := range r.subagentManagers {
			if inside(key) {
				managers = append(managers, manager)
				delete(r.subagentManagers, key)
			}
		}
		r.mu.Unlock()
		return hosts, managers
	}
}

// sessionFileGone reports whether a delete that returned an error had already removed the
// session file; the session is unreachable then, so its children must still be released.
func sessionFileGone(file string) bool {
	_, err := os.Stat(file)
	return errors.Is(err, fs.ErrNotExist)
}

// releaseSessionChildren stops the MCP server processes that belong to the deleted session
// file, and drops the task and records stores no other
// session uses. A store held by a run that outlives the delete keeps working; a later
// access builds a new one over the same files. Without it they would run until the server stops,
// with no session left to reach them. A session created again under the same name gets
// new managers.
func (r *Resolver) releaseSessionChildren(settingPath string) {
	settingPath = filepath.Clean(settingPath)
	mcpPrefix := settingPath + "\x00"
	r.mu.Lock()
	var mcpManagers []*mcpclient.Manager
	for key, manager := range r.mcpManagers {
		if strings.HasPrefix(key, mcpPrefix) {
			mcpManagers = append(mcpManagers, manager)
			delete(r.mcpManagers, key)
		}
	}
	for key, sessions := range r.storeSessions {
		if _, used := sessions[settingPath]; !used {
			continue
		}
		delete(sessions, settingPath)
		if len(sessions) > 0 {
			continue
		}
		delete(r.storeSessions, key)
		kind, storageKey, _ := strings.Cut(key, "\x00")
		switch kind {
		case "task":
			delete(r.taskStores, storageKey)
		case "records":
			delete(r.recordsStores, storageKey)
		}
	}
	r.mu.Unlock()
	for _, manager := range mcpManagers {
		_ = manager.Close()
	}
}

// forgetStores drops the transcript stores cached for files under dir, so a session created
// again under the same name starts from what is on disk and not from the deleted transcript.
func (r *Resolver) forgetStores(dir string) {
	prefix := filepath.Clean(dir) + string(filepath.Separator)
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, entry := range r.stores {
		if strings.HasPrefix(key, prefix) {
			if entry.idleTimer != nil {
				entry.idleTimer.Stop()
				entry.idleTimer = nil
			}
			delete(r.stores, key)
		}
	}
}

// CancelAllSessionChildren stops the handles of every profile of a session (processes and
// sub-agent runs, also on a storage other sessions share) and removes their records from
// the async manager, and reports how many were still going. It does not wait. The other
// sessions' handles are left alone.
func (r *Resolver) CancelAllSessionChildren(reference string) int {
	prefix := sessionKey(reference, "")
	// First, as in CancelSessionChildren: a run of the session that is still going reaches, once
	// its stop ends it, what its calls start after this fan-out has looked.
	r.runStops.note(func(o string) bool { return strings.HasPrefix(o, prefix) }, reasonSessionDelete)
	cancelled := 0
	for _, manager := range r.asyncManagers() {
		cancelled += manager.DeleteOwnersWithPrefix(prefix, reasonSessionDelete)
	}
	subagents := 0
	for _, manager := range r.subagentManagerList() {
		subagents += manager.CancelUnmanagedOwnersWithPrefix(prefix, reasonSessionDelete)
	}
	// The work the session's chains left in other sessions is stopped; its records stay with
	// the sessions that own it.
	descendants := r.cancelLineage(func(key string) bool { return strings.HasPrefix(key, prefix) }, reasonSessionDelete)
	return cancelled + subagents + descendants
}

// CanonicalSessionReference implements httpapi.SessionReferences. It does not need the
// session to exist, except to choose a root for an unqualified reference with several roots.
func (r *Resolver) CanonicalSessionReference(reference string) (string, error) {
	location, err := sessionfs.Resolve(r.liveRoots(), reference)
	if err != nil {
		return "", err
	}
	return location.Reference, nil
}

// CanonicalSessionProfile implements httpapi.SessionProfiles. A named profile is returned as
// it is; an empty one becomes the session's default profile, read without loading the
// session's settings.
func (r *Resolver) CanonicalSessionProfile(reference, profile string) (string, error) {
	if profile != "" {
		return profile, nil
	}
	location, err := sessionfs.Resolve(r.liveRoots(), reference)
	if err != nil {
		return "", err
	}
	if !location.UsesLayout() {
		return profile, nil
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return "", err
	}
	return info.ActiveProfile, nil
}
