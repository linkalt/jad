package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// ProfileInfo implements native.ProfileActions: the input tokens of the profile's last completed
// response, or nil when no response has completed (or none carried usage). It reads the same
// transcript index the catalog reads, so it never builds a second store.
func (m profileMessenger) ProfileInfo(ctx context.Context, ownerKey, session, profile string) (*int64, error) {
	config, err := m.profileConfig(ownerKey, session, profile)
	if err != nil {
		return nil, otherProfileError(ownerKey, strings.TrimSpace(profile), err)
	}
	shared, release, err := m.resolver.sharedStore(config)
	if err != nil {
		return nil, err
	}
	defer release()
	index, err := scanTranscriptIndex(shared, config)
	if err != nil {
		return nil, fmt.Errorf("read usage of profile %q: %w", profile, err)
	}
	if index.usage.Current == nil || index.usage.Current.InputTokens == nil {
		return nil, nil
	}
	tokens := *index.usage.Current.InputTokens
	return &tokens, nil
}

// CompactProfile implements native.ProfileActions through the same compaction the HTTP route
// uses (Resolver.CompactProfile).
func (m profileMessenger) CompactProfile(ctx context.Context, ownerKey, session, profile string) error {
	reference, name, offered, err := m.profileTarget(ownerKey, session, profile, sessionfs.MessageActionCompact)
	if err != nil {
		return err
	}
	_, err = m.resolver.CompactProfile(ctx, reference, name)
	if !offered {
		err = unofferedError(err)
	}
	return otherProfileError(ownerKey, name, err)
}

// ResetProfile implements native.ProfileActions through ResetProfile, which refuses while a run
// of the profile is active.
func (m profileMessenger) ResetProfile(ctx context.Context, ownerKey, session, profile string) error {
	reference, name, offered, err := m.profileTarget(ownerKey, session, profile, sessionfs.MessageActionReset)
	if err != nil {
		return err
	}
	err = m.resolver.ResetProfile(ctx, reference, name)
	if !offered {
		err = unofferedError(err)
	}
	return otherProfileError(ownerKey, name, err)
}

// resolveTarget finds the session a profile action names: one of the caller's workspace or of
// another workspace both are listed in (sessionfs.ResolveMessageTarget; the target's access
// judges the call after). The remote API's profile info has no local caller (hasCaller false): its
// session is the workspace's own, as ever.
func (m profileMessenger) resolveTarget(callerSession, session string, hasCaller bool) (sessionfs.Location, error) {
	if !hasCaller {
		return sessionfs.ResolveFrom(m.resolver.roots, callerSession, session)
	}
	location, _, err := sessionfs.ResolveMessageTarget(m.resolver.roots, callerSession, session)
	return location, err
}

// profileTarget resolves the session and profile a request names: an empty session is the
// caller's, which the messenger does not know here, so the session must be given. The session
// is looked up as the caller (ownerKey) sees it: in its own workspace, or in another listed one.
// action is what a refusal of the target's access names; offered is checkTargetAccess's.
func (m profileMessenger) profileTarget(ownerKey, session, profile, action string) (reference, name string, offered bool, err error) {
	if session == "" || profile == "" {
		return "", "", false, errors.New("profile actions need the session and the profile named")
	}
	callerSession, _, hasCaller := strings.Cut(ownerKey, "\x00")
	location, err := m.resolveTarget(callerSession, session, hasCaller)
	if err != nil {
		return "", "", false, mapSessionError(err)
	}
	if !location.UsesLayout() {
		return "", "", false, native.ErrProfileUnknown
	}
	name = strings.TrimSpace(profile)
	// A local caller is judged by the target's access (design §30, T-071). The remote API's
	// profile info passes the bare session as its owner key: it has judged the remote caller
	// against the target's access already.
	offered = true
	if hasCaller {
		if offered, err = m.checkTargetAccess(ownerKey, location, name, action); err != nil {
			return "", "", false, err
		}
	}
	return location.Reference, name, offered, nil
}

// ProfileConfig implements native.ProfileActions: the configuration of the caller's own
// profile. The session and the profile are those of ownerKey, so no input can name another.
func (m profileMessenger) ProfileConfig(_ context.Context, ownerKey string, run sessionfs.ProfileRun) (sessionfs.ProfileConfig, error) {
	session, profile, found := strings.Cut(ownerKey, "\x00")
	if !found || session == "" || profile == "" {
		return sessionfs.ProfileConfig{}, errors.New("config needs the caller's session and profile")
	}
	config, err := m.profileConfig(ownerKey, session, profile)
	if err != nil {
		return sessionfs.ProfileConfig{}, err
	}
	return sessionfs.ReadProfileConfig(config, run)
}

// EditProfile implements native.ProfileActions: an edit or revert of the caller's own profile
// file. The session and the profile are those of ownerKey. No gate or run lock is taken: the
// edit comes from inside the caller's run, which holds them, and changes only the next run.
func (m profileMessenger) EditProfile(_ context.Context, ownerKey string, request sessionfs.ProfileEditRequest) (sessionfs.ProfileEditResult, error) {
	location, profile, err := m.ownProfile(ownerKey)
	if err != nil {
		return sessionfs.ProfileEditResult{}, err
	}
	request.Audit.Session = location.Reference
	return sessionfs.EditProfile(location, profile, request)
}

// ProfileHistory implements native.ProfileActions: the history of the caller's own profile file.
func (m profileMessenger) ProfileHistory(_ context.Context, ownerKey string, limit int, before string) (sessionfs.ProfileHistory, error) {
	location, profile, err := m.ownProfile(ownerKey)
	if err != nil {
		return sessionfs.ProfileHistory{}, err
	}
	return sessionfs.ReadProfileHistory(location, profile, limit, before)
}

// ownProfile is the session location and profile of ownerKey, looked up as the caller sees it.
func (m profileMessenger) ownProfile(ownerKey string) (sessionfs.Location, string, error) {
	session, profile, found := strings.Cut(ownerKey, "\x00")
	if !found || session == "" || profile == "" {
		return sessionfs.Location{}, "", errors.New("a profile change needs the caller's session and profile")
	}
	reference, name, _, err := m.profileTarget(ownerKey, session, profile, accessActionRead)
	if err != nil {
		return sessionfs.Location{}, "", err
	}
	location, err := sessionfs.Resolve(m.resolver.roots, reference)
	if err != nil {
		return sessionfs.Location{}, "", mapSessionError(err)
	}
	return location, name, nil
}

// profileConfig loads the settings of a profile of a session for a read.
func (m profileMessenger) profileConfig(ownerKey, session, profile string) (sessionfs.SessionConfig, error) {
	reference, name, offered, err := m.profileTarget(ownerKey, session, profile, accessActionRead)
	if err != nil {
		return sessionfs.SessionConfig{}, err
	}
	location, err := sessionfs.Resolve(m.resolver.roots, reference)
	if err != nil {
		return sessionfs.SessionConfig{}, mapSessionError(err)
	}
	config, err := sessionfs.LoadSessionSettings(location, name, "")
	if err != nil && !offered {
		err = unofferedError(err)
	}
	if err != nil {
		return sessionfs.SessionConfig{}, mapSessionError(err)
	}
	return config, nil
}
