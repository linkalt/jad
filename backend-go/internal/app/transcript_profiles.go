package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// Profile implements native.TranscriptProfiles: it finds the transcript files of a profile of a
// session without loading the profile or creating a file. An empty session is the caller's own
// and an empty profile is the caller's profile.
func (m profileMessenger) Profile(ctx context.Context, ownerKey, session, profile string) (native.TranscriptTarget, error) {
	callerSession, callerProfile, found := strings.Cut(ownerKey, "\x00")
	if !found {
		return native.TranscriptTarget{}, errors.New("transcript needs the calling session key")
	}
	if session == "" {
		session = callerSession
	}
	if profile == "" {
		profile = callerProfile
	}
	location, err := m.resolveSession(ownerKey, callerSession, session)
	if err != nil {
		return native.TranscriptTarget{}, mapSessionError(err)
	}
	messages, ok := location.ProfileMessagesPath(profile)
	if !ok {
		return native.TranscriptTarget{}, fmt.Errorf("profile %q is not a <category>/<name> profile of a catalog session", profile)
	}
	// The target's access admits the caller, or nothing of the profile is loaded (design §30,
	// T-071). A profile the session does not offer is not found, with no path and no list of the
	// session's profiles (the load's error has both): the tools suggest the candidates the caller
	// may reach.
	notFound := fmt.Errorf("profile %q is not a profile of session %s", profile, location.Reference)
	offered, err := m.checkTargetAccess(ownerKey, location, profile, accessActionRead)
	if errors.Is(err, native.ErrProfileUnknown) {
		return native.TranscriptTarget{}, notFound
	}
	if err != nil {
		return native.TranscriptTarget{}, err
	}
	config, err := sessionfs.LoadSessionSettings(location, profile, "")
	if err != nil && !offered {
		if err = unofferedError(err); errors.Is(err, native.ErrProfileUnknown) {
			return native.TranscriptTarget{}, notFound
		}
	}
	if err != nil {
		return native.TranscriptTarget{}, mapSessionError(err)
	}
	target := native.TranscriptTarget{
		Session:   location.Reference,
		Workspace: location.Root.ID,
		Profile:   config.Profile,
		Files:     native.TranscriptFiles{Messages: messages, Backup: config.StoragePaths.MessagesBackup},
	}
	if config.NativeSubagent != nil {
		target.SubagentDir = config.NativeSubagent.StorageDir
		target.PersistRuns = config.NativeSubagent.PersistRuns
		target.Runs = m.resolver.existingSubagentManager(target.SubagentDir)
	}
	return target, nil
}

// resolveSession finds the session a transcript tool names as its caller sees it: a session
// of the caller's workspace or of another workspace both are listed in (sessionfs.ResolveMessageTarget;
// the target's access judges the call after), or, for the remote API's reader, any
// workspace of the server, as the token's globs allow (a session that does not exist fails
// where its file is read). The reader is told by its whole owner
// key, which no session's key can equal (a profile id has a slash), not by a session id.
func (m profileMessenger) resolveSession(ownerKey, callerSession, session string) (sessionfs.Location, error) {
	if ownerKey == remoteTranscriptCaller {
		return sessionfs.Resolve(m.resolver.roots, session)
	}
	location, _, err := sessionfs.ResolveMessageTarget(m.resolver.roots, callerSession, session)
	return location, err
}

// Candidates implements native.TranscriptProfiles: the profiles of the session whose access
// admits the caller, or the sessions when that session cannot be read.
func (m profileMessenger) Candidates(ctx context.Context, ownerKey, session string) (profiles, sessions []string) {
	callerSession, _, _ := strings.Cut(ownerKey, "\x00")
	if session == "" {
		session = callerSession
	}
	if location, err := m.resolveSession(ownerKey, callerSession, session); err == nil && location.UsesLayout() {
		if info, err := sessionfs.ReadLayoutProfileInfo(location); err == nil {
			// Only profiles whose access admits the caller are named; a session none of
			// them admits answers as one that cannot be read.
			if caller, ok := m.accessCaller(ownerKey); ok {
				if admitted := caller.admitted(location, info); len(admitted) > 0 {
					return admitted, nil
				}
			}
		}
	}
	return nil, m.Sessions(ctx, ownerKey)
}

// Sessions implements native.TranscriptSessions: the references of the catalog sessions the
// caller may see (in the workspace layout, those of its own workspace) where a profile's access
// admits the caller.
func (m profileMessenger) Sessions(ctx context.Context, ownerKey string) []string {
	callerSession, _, _ := strings.Cut(ownerKey, "\x00")
	files, _ := sessionfs.ListSessionFiles(m.resolver.roots)
	sessions := make([]string, 0, len(files))
	for _, file := range files {
		sessions = append(sessions, file.ID)
	}
	visible := sessionfs.VisibleFrom(m.resolver.roots, callerSession, sessions)
	caller, ok := m.accessCaller(ownerKey)
	if !ok {
		return nil
	}
	kept := visible[:0]
	for _, reference := range visible {
		if m.admitsSession(caller, callerSession, reference) {
			kept = append(kept, reference)
		}
	}
	return kept
}

// errWorkspaceNotFound is what WorkspaceSessions answers for a workspace that does not exist and
// for one the caller may not reach: the same, so the answer does not tell them apart.
var errWorkspaceNotFound = errors.New("workspace not found")

// WorkspaceSessions implements native.TranscriptWorkspaceSessions: the sessions of workspace the
// caller may see, as local:<workspace>/<session>, sorted. The caller's own workspace is always
// reachable; another is reachable when both are listed in global.json (the rule of
// sessionfs.ResolveMessageTarget). A session none of whose profiles admits the caller is left out,
// as in Sessions. The remote API's reader lists no workspace.
func (m profileMessenger) WorkspaceSessions(ctx context.Context, ownerKey, workspace string) ([]string, error) {
	caller, ok := m.accessCaller(ownerKey)
	if !ok || caller.workspace == "" {
		return nil, errWorkspaceNotFound
	}
	var from, target *sessionfs.Root
	for i := range m.resolver.roots {
		if m.resolver.roots[i].ID == caller.workspace {
			from = &m.resolver.roots[i]
		}
		if m.resolver.roots[i].ID == workspace {
			target = &m.resolver.roots[i]
		}
	}
	if from == nil || target == nil {
		return nil, errWorkspaceNotFound
	}
	if target.ID != from.ID && (from.Layout == nil || !from.Layout.Listed || target.Layout == nil || !target.Layout.Listed) {
		return nil, errWorkspaceNotFound
	}
	files, _ := sessionfs.ListSessionFiles([]sessionfs.Root{*target})
	paths := make([]string, 0, len(files))
	for _, file := range files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		location, err := sessionfs.Resolve(m.resolver.roots, target.ID+":"+file.ID)
		if err != nil || !admitsSessionLocation(caller, location) {
			continue
		}
		paths = append(paths, sessionfs.FormatLocalSessionPath(location.Root.ID, location.SessionID))
	}
	sort.Strings(paths)
	return paths, nil
}

// admitsSession tells whether a profile of the session reference admits the caller: a session
// none of whose profiles does is not listed. The caller's own session always is.
func (m profileMessenger) admitsSession(caller accessCaller, callerSession, reference string) bool {
	location, err := sessionfs.ResolveFrom(m.resolver.roots, callerSession, reference)
	if err != nil {
		return false
	}
	return admitsSessionLocation(caller, location)
}

// admitsSessionLocation is admitsSession for a session already resolved.
func admitsSessionLocation(caller accessCaller, location sessionfs.Location) bool {
	if location.Root.ID == caller.workspace && location.SessionID == caller.session {
		return true
	}
	if !location.UsesLayout() {
		return false
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	return err == nil && len(caller.admitted(location, info)) > 0
}
