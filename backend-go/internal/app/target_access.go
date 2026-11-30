package app

import (
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// Target access (design §30, T-071): the target workspace, session or profile, not the tool,
// says who may reach it. The helpers here are the host side of that rule for the local tools
// (profile_message, profile_info, profile_action, transcript, transcripts) and the remote API.

// accessActionRead is the action a refusal of a read names (native.ProfileDeniedError.Action);
// compact and reset name theirs, a message names message.
const accessActionRead = "read"

// accessDeniedBy names the layer whose access refused a caller (ResolvedAccess.Source), never a
// path or a rule: profile, session, workspace:<id> (as a MessageRefusal names a workspace),
// global or default.
func accessDeniedBy(access sessionfs.ResolvedAccess, targetWorkspace string) string {
	if access.Source == "workspace" && targetWorkspace != "" {
		return "workspace:" + targetWorkspace
	}
	return access.Source
}

// accessRefusal is nil when access admits a caller across boundary, else the refusal the tools
// answer as profile_denied.
func accessRefusal(access sessionfs.ResolvedAccess, boundary sessionfs.AccessBoundary, targetWorkspace, action string) error {
	if access.Allows(boundary) {
		return nil
	}
	return &native.ProfileDeniedError{By: accessDeniedBy(access, targetWorkspace), Action: action}
}

// accessCaller is where the caller of ownerKey stands for BoundaryBetween: its workspace,
// session and profile. The remote API's reader stands nowhere (an empty workspace is a remote
// caller). A local caller whose session no longer resolves is not known (ok false), and the
// caller of accessCaller fails closed.
type accessCaller struct{ workspace, session, profile string }

func (m profileMessenger) accessCaller(ownerKey string) (accessCaller, bool) {
	if ownerKey == remoteTranscriptCaller {
		return accessCaller{}, true
	}
	callerSession, callerProfile, _ := strings.Cut(ownerKey, "\x00")
	from, err := sessionfs.Resolve(m.resolver.liveRoots(), callerSession)
	if err != nil {
		return accessCaller{}, false
	}
	return accessCaller{workspace: from.Root.ID, session: from.SessionID, profile: callerProfile}, true
}

// boundaryTo is the boundary the caller crosses to reach profile of the session at target.
func (c accessCaller) boundaryTo(target sessionfs.Location, profile string) sessionfs.AccessBoundary {
	return sessionfs.BoundaryBetween(c.workspace, c.session, c.profile, target.Root.ID, target.SessionID, profile)
}

// checkTargetAccess judges a call of the caller of ownerKey on profile of the session at location
// by the target's access, before anything of the target is loaded. The caller's own profile is
// always admitted. A profile whose access cannot be read (one that does not exist, among others)
// is native.ErrProfileUnknown, never a refusal, so a refusal tells only of a profile that exists;
// a caller that no longer resolves is the same error (fail closed). offered is false for an
// admitted profile the session does not offer as usable (out of its scope, or one whose files do
// not load): the load that follows fails, and its error goes through unofferedError.
func (m profileMessenger) checkTargetAccess(ownerKey string, location sessionfs.Location, profile, action string) (offered bool, err error) {
	caller, ok := m.accessCaller(ownerKey)
	if !ok {
		return false, native.ErrProfileUnknown
	}
	return targetAccessRefusal(caller.boundaryTo(location, profile), location, profile, action)
}

// targetAccessRefusal is checkTargetAccess for a caller that crosses boundary. The access of a
// usable profile is the one ReadLayoutProfileInfo judged; another profile's is read from its file,
// so a profile whose toolset does not load still answers its own error to an admitted caller
// (otherProfileError keeps its detail out).
func targetAccessRefusal(boundary sessionfs.AccessBoundary, location sessionfs.Location, profile, action string) (bool, error) {
	if boundary == sessionfs.AccessBoundarySelf {
		return true, nil
	}
	if !location.UsesLayout() {
		return false, native.ErrProfileUnknown
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return false, native.ErrProfileUnknown
	}
	if access, offered := info.ProfileAccess[profile]; offered {
		return true, accessRefusal(access, boundary, location.Root.ID, action)
	}
	// A profile the session does not offer is refused as unknown, so a refusal never tells of
	// a profile file the session does not use.
	access, err := sessionfs.ReadLayoutTargetAccess(location, profile)
	if err != nil || accessRefusal(access, boundary, location.Root.ID, action) != nil {
		return false, native.ErrProfileUnknown
	}
	return false, nil
}

// admitted keeps the profiles of info, the session at location, whose access admits the caller.
// A profile without a known access is left out.
func (c accessCaller) admitted(location sessionfs.Location, info sessionfs.ProfileInfo) []string {
	kept := make([]string, 0, len(info.Profiles))
	for _, id := range info.Profiles {
		boundary := c.boundaryTo(location, id)
		access, known := info.ProfileAccess[id]
		if boundary == sessionfs.AccessBoundarySelf || known && access.Allows(boundary) {
			kept = append(kept, id)
		}
	}
	return kept
}

// unofferedError is what a failed load of a profile the session does not offer answers: its own
// model or toolset error, which otherProfileError shortens for another profile, else
// native.ErrProfileUnknown. The load's other errors name the session file and the profiles the
// session offers, some of which the caller may not reach.
func unofferedError(err error) error {
	if err == nil || sessionfs.IsOwnModelError(err) || sessionfs.IsOwnToolsetError(err) {
		return err
	}
	return native.ErrProfileUnknown
}
