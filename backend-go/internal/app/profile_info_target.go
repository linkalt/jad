package app

import (
	"errors"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// errProfileInfoNoCaller is an inspection whose owner key names no local top-level caller: no
// session or profile, the remote API's reader, a session that does not exist or a profile that is
// no <category>/<name>. Nothing of any target is looked up for it.
var errProfileInfoNoCaller = errors.New("profile_info needs the calling profile's session and profile")

// profileInfoTarget is the one local profile a profile_info inspection is bound to: the session it
// resolved to, the settings loaded for exactly that profile, and whether it is the caller's own
// profile (the same workspace, session and profile once resolved, never the spelling compared).
type profileInfoTarget struct {
	Location sessionfs.Location
	Config   sessionfs.SessionConfig
	Own      bool
}

// profileInfoTarget binds a profile_info inspection to one local profile. ownerKey is the calling
// run's session key, the only source of the caller: its session must exist and its profile be
// exactly a <category>/<name>, whatever the address, before any target is looked up. address is
// the trimmed local profile address (sessionfs.ParseMessageRef, resolved against the caller's
// workspace and session), and empty names the caller's own profile. A remote address is routed
// before this and is refused here like any other address that is not a local profile. The
// target's access is judged before its settings are loaded, and a load error of a profile the
// session does not offer, or of another profile, is answered as the shared reads answer it. No
// transcript is read or opened.
func (m profileMessenger) profileInfoTarget(ownerKey, address string) (profileInfoTarget, error) {
	from, caller, callerRef, err := m.profileInfoCaller(ownerKey)
	if err != nil {
		return profileInfoTarget{}, err
	}
	ref := callerRef
	if address != "" {
		if ref, err = sessionfs.ParseMessageRef(address, caller); err != nil {
			return profileInfoTarget{}, sessionfs.ErrInvalidMessageRef
		}
	}
	return m.bindProfileInfoTarget(from, caller, ref)
}

// profileInfoCaller is the local caller ownerKey names, or errProfileInfoNoCaller: the caller's
// resolved session, the caller as an address sees it and its own profile as a ref. Its session
// must exist and its profile be exactly a <category>/<name>; nothing of any target is looked up.
// Whether the run is a top-level one is the execution's, judged by the callers of this.
func (m profileMessenger) profileInfoCaller(ownerKey string) (sessionfs.Location, sessionfs.MessageCaller, sessionfs.MessageRef, error) {
	callerSession, callerProfile, found := strings.Cut(ownerKey, "\x00")
	if !found || ownerKey == remoteTranscriptCaller || callerSession == "" || callerProfile == "" {
		return sessionfs.Location{}, sessionfs.MessageCaller{}, sessionfs.MessageRef{}, errProfileInfoNoCaller
	}
	// The caller's own session file, not only a reference that resolves (one root, or a
	// qualified key, resolves without looking at the session).
	from, err := sessionfs.ResolveFrom(m.resolver.roots, callerSession, callerSession)
	if err != nil {
		return sessionfs.Location{}, sessionfs.MessageCaller{}, sessionfs.MessageRef{}, errProfileInfoNoCaller
	}
	caller := sessionfs.MessageCaller{Workspace: from.Root.ID, Session: from.SessionID, Profile: callerProfile}
	// The caller's own profile, read as an address in its own workspace and session: a profile
	// that is no <category>/<name> of its own (no ID, or one with a session) names no caller.
	callerRef, err := sessionfs.ParseMessageRef(callerProfile, caller)
	if err != nil || callerRef.Profile != callerProfile {
		return sessionfs.Location{}, sessionfs.MessageCaller{}, sessionfs.MessageRef{}, errProfileInfoNoCaller
	}
	return from, caller, callerRef, nil
}

// bindProfileInfoTarget is profileInfoTarget for the parsed ref and the caller resolved at from:
// the session ref names is resolved as the caller sees it, its access judged, then its settings
// loaded.
func (m profileMessenger) bindProfileInfoTarget(from sessionfs.Location, caller sessionfs.MessageCaller, ref sessionfs.MessageRef) (profileInfoTarget, error) {
	location, _, err := sessionfs.ResolveMessageTarget(m.resolver.roots, from.Reference, ref.Reference(caller))
	if err != nil {
		return profileInfoTarget{}, mapSessionError(err)
	}
	if !location.UsesLayout() {
		return profileInfoTarget{}, native.ErrProfileUnknown
	}
	// The caller already resolved, so it is judged as resolved, not looked up again by its key.
	access := accessCaller{workspace: caller.Workspace, session: caller.Session, profile: caller.Profile}
	own := location.Root.ID == caller.Workspace && location.SessionID == caller.Session && ref.Profile == caller.Profile
	offered, err := targetAccessRefusal(access.boundaryTo(location, ref.Profile), location, ref.Profile, accessActionRead)
	if err != nil {
		return profileInfoTarget{}, err
	}
	config, err := sessionfs.LoadSessionSettings(location, ref.Profile, "")
	if err != nil {
		if !offered {
			err = unofferedError(err)
		}
		err = mapSessionError(err)
		if !own {
			// An empty owner key is no caller, so otherProfileError shortens the target's own
			// model and toolset errors even when its profile ID is the caller's.
			err = otherProfileError("", ref.Profile, err)
		}
		return profileInfoTarget{}, err
	}
	if config.Profile != ref.Profile {
		return profileInfoTarget{}, native.ErrProfileUnknown
	}
	return profileInfoTarget{Location: location, Config: config, Own: own}, nil
}
