package app

import (
	"errors"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// errProfileInfoNoCaller is an inspection whose owner key names no local top-level caller: no
// session or profile, or the remote API's reader. Nothing of any target is looked up for it.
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
// run's session key, the only source of the caller; address is the trimmed local profile address
// (sessionfs.ParseMessageRef, resolved against the caller's workspace and session), and empty
// names the caller's own profile. A remote address is routed before this and is refused here like
// any other address that is not a local profile. The target's access (checkTargetAccess) is judged
// before its settings are loaded, and a load error of a profile the session does not offer, or of
// another profile, is answered as the shared reads answer it. No transcript is read or opened.
func (m profileMessenger) profileInfoTarget(ownerKey, address string) (profileInfoTarget, error) {
	callerSession, callerProfile, found := strings.Cut(ownerKey, "\x00")
	if !found || ownerKey == remoteTranscriptCaller || callerSession == "" || callerProfile == "" {
		return profileInfoTarget{}, errProfileInfoNoCaller
	}
	from, err := sessionfs.Resolve(m.resolver.roots, callerSession)
	if err != nil {
		return profileInfoTarget{}, errProfileInfoNoCaller
	}
	caller := sessionfs.MessageCaller{Workspace: from.Root.ID, Session: from.SessionID, Profile: callerProfile}
	if address == "" {
		// The caller's own profile, by its <category>/<name> in its own workspace and session; a
		// key whose profile is no such ID names no caller.
		ref, err := sessionfs.ParseMessageRef(callerProfile, caller)
		if err != nil || ref.Profile != callerProfile {
			return profileInfoTarget{}, errProfileInfoNoCaller
		}
		return m.bindProfileInfoTarget(ownerKey, callerSession, caller, ref)
	}
	ref, err := sessionfs.ParseMessageRef(address, caller)
	if err != nil {
		return profileInfoTarget{}, sessionfs.ErrInvalidMessageRef
	}
	return m.bindProfileInfoTarget(ownerKey, callerSession, caller, ref)
}

// bindProfileInfoTarget is profileInfoTarget for the parsed ref: the session it names is resolved
// as the caller sees it, its access judged, then its settings loaded.
func (m profileMessenger) bindProfileInfoTarget(ownerKey, callerSession string, caller sessionfs.MessageCaller, ref sessionfs.MessageRef) (profileInfoTarget, error) {
	location, _, err := sessionfs.ResolveMessageTarget(m.resolver.roots, callerSession, ref.Reference(caller))
	if err != nil {
		return profileInfoTarget{}, mapSessionError(err)
	}
	if !location.UsesLayout() {
		return profileInfoTarget{}, native.ErrProfileUnknown
	}
	own := location.Root.ID == caller.Workspace && location.SessionID == caller.Session && ref.Profile == caller.Profile
	offered, err := m.checkTargetAccess(ownerKey, location, ref.Profile, accessActionRead)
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
