package app

import (
	"context"
	"errors"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

var _ native.ProfileLister = profileMessenger{}

// ListProfiles implements native.ProfileLister: the profiles of one local session the caller may
// reach, each with the status of its turns. The caller is the execution's run, a sub-agent's too,
// and is established before any session is looked up. An empty session is the caller's own; a
// session of the caller's workspace is written <session>, one of another <workspace>/<session>
// (reached only when both workspaces are listed, design §30). The profiles are the session's
// configured usable ones, kept where the access of each admits the caller (Candidates and the
// other profile tools apply the same rule). A session that does not exist, one in a workspace
// the caller may not reach and another session of which the caller may reach no profile give the
// same ProfileListNotFound, so the answer does not tell them apart; the caller's own session may
// list none.
func (m profileMessenger) ListProfiles(_ context.Context, execution tools.ExecutionContext, session string) (native.ProfileListResult, error) {
	from, caller, _, err := m.profileInfoCaller(execution.SessionKey)
	if err != nil {
		return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListNoCaller}
	}
	workspace, id, err := sessionfs.ParseSessionAddress(session)
	if err != nil {
		return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListInvalidSession}
	}
	location := from
	if id != "" {
		reference := id
		if workspace != "" && workspace != caller.Workspace {
			reference = workspace + ":" + id
		}
		if location, _, err = sessionfs.ResolveMessageTarget(m.resolver.liveRoots(), from.Reference, reference); err != nil {
			return native.ProfileListResult{}, profileListResolveFailure(err)
		}
	}
	own := location.Root.ID == caller.Workspace && location.SessionID == caller.Session
	if !location.UsesLayout() {
		return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListNotFound}
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		// Another session's unreadable files are not told apart from a session that is not there.
		if own {
			return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListUnavailable}
		}
		return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListNotFound}
	}
	access := accessCaller{workspace: caller.Workspace, session: caller.Session, profile: caller.Profile}
	admitted := access.admitted(location, info)
	if len(admitted) == 0 && !own {
		return native.ProfileListResult{}, &native.ProfileListError{Class: native.ProfileListNotFound}
	}
	list := native.ProfileListResult{Session: location.SessionID, Workspace: location.Root.ID, Profiles: make([]native.ProfileListEntry, 0, len(admitted))}
	for _, profile := range admitted {
		list.Profiles = append(list.Profiles, native.ProfileListEntry{Profile: profile, Status: m.profileRunStatus(location.Reference, profile)})
	}
	return list, nil
}

// profileListResolveFailure is the class of a session that could not be resolved: a session that
// is not there, in a workspace not reached or not served is one class.
func profileListResolveFailure(err error) error {
	var resolveErr *sessionfs.ResolveError
	if errors.As(err, &resolveErr) {
		switch resolveErr.Kind {
		case sessionfs.ResolveInvalidReference:
			return &native.ProfileListError{Class: native.ProfileListInvalidSession}
		case sessionfs.ResolveRootNotFound, sessionfs.ResolveSessionNotFound:
			return &native.ProfileListError{Class: native.ProfileListNotFound}
		}
	}
	return &native.ProfileListError{Class: native.ProfileListUnavailable}
}
