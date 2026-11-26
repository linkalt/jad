package sessionfs

import (
	"errors"
	"regexp"
	"strings"
)

// The local address grammar of the workspace layout (v2; docs/design_workspace_layout.md §30),
// shared by profile_message, the profile_* tools, transcript and transcripts. An address has a
// fixed number of '/' separated segments; a colon appears only after the local: or remote:
// prefix.
//
//	category/name                                a profile of the caller's own session
//	session/category/name                        a profile of a session of the caller's workspace
//	workspace/session/category/name              the same as local:workspace/session/category/name
//	local:workspace/session/category/name        a profile of a listed workspace of this process
//	local:workspace/session                      a session
//	local:workspace                              a workspace
//	remote:binding/session/category/name         a remote binding (read by callers, not here)
//
// Nothing is searched or defaulted: a form that does not name a segment never guesses it, and
// there is no bare name and no profile: prefix.

const (
	// LocalPrefix starts a local address that names its workspace.
	LocalPrefix = "local:"
	// RemotePrefix starts a remote address.
	RemotePrefix = "remote:"
)

// MessageCaller is who writes an address: the workspace, session and profile (<category>/<name>)
// of the calling run. Its Workspace is empty outside the workspace layout, which has no address
// grammar of its own.
type MessageCaller struct {
	Workspace string
	Session   string
	Profile   string
}

// MessageRef is a parsed local profile_message address, always fully qualified.
type MessageRef struct {
	Workspace string
	Session   string
	// Profile is <category>/<name>.
	Profile string
}

// Canonical is the one written form of a local address: local:<workspace>/<session>/<category>/<name>.
// Results, labels, chain entries and deny rules all use it.
func (r MessageRef) Canonical() string {
	return LocalPrefix + r.Workspace + "/" + r.Session + "/" + r.Profile
}

// Own reports whether the address names a profile of the caller's own session.
func (r MessageRef) Own(caller MessageCaller) bool {
	return r.Workspace == caller.Workspace && r.Session == caller.Session
}

// Reference is the session reference the address names for the roots: bare for a session of the
// caller's workspace and <workspace>:<session> for another (what ResolveMessageTarget takes).
func (r MessageRef) Reference(caller MessageCaller) string {
	if r.Workspace == caller.Workspace {
		return r.Session
	}
	return r.Workspace + ":" + r.Session
}

// ErrInvalidMessageRef is a profile address that is none of the valid forms.
var ErrInvalidMessageRef = errors.New("not a valid profile address")

// MessageRefForms is the sentence the tool and its errors use to list the valid forms.
const MessageRefForms = "<category>/<name>, <session>/<category>/<name>, <workspace>/<session>/<category>/<name>, local:<workspace>/<session>/<category>/<name> or remote:<binding>/<session>/<category>/<name>"

// LocalProfileForms is the sentence of the forms that write a local profile.
const LocalProfileForms = "<category>/<name>, <session>/<category>/<name>, <workspace>/<session>/<category>/<name> or local:<workspace>/<session>/<category>/<name>"

var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// LocalAddressKind is what a local address names.
type LocalAddressKind int

const (
	// LocalAddressProfile names a profile: category/name, optionally led by a session or a
	// workspace and a session.
	LocalAddressProfile LocalAddressKind = iota
	// LocalAddressSession names a session: local:<workspace>/<session>.
	LocalAddressSession
	// LocalAddressWorkspace names a workspace: local:<workspace>.
	LocalAddressWorkspace
)

// LocalAddress is a parsed local address. A segment the address does not write is empty: the
// reader decides what the caller's own value stands for.
type LocalAddress struct {
	Kind      LocalAddressKind
	Workspace string
	Session   string
	// Profile is <category>/<name> for a profile address, else empty.
	Profile string
}

// SessionRef is the session reference the address names for the roots: <workspace>:<session>
// when both are written, the bare session when only it is, else empty.
func (a LocalAddress) SessionRef() string {
	switch {
	case a.Workspace != "" && a.Session != "":
		return a.Workspace + ":" + a.Session
	case a.Session != "":
		return a.Session
	}
	return ""
}

// Canonical is the address written in the shortest form that names what it does.
func (a LocalAddress) Canonical() string {
	switch a.Kind {
	case LocalAddressSession:
		return FormatLocalSessionPath(a.Workspace, a.Session)
	case LocalAddressWorkspace:
		return LocalPrefix + a.Workspace
	}
	return FormatLocalProfilePath(a.Workspace, a.Session, a.Profile)
}

// FormatLocalProfilePath writes a profile as local:<workspace>/<session>/<category>/<name>. The
// session may be the <workspace>:<session> reference; with no workspace at all the shorter
// session/category/name or category/name is written.
func FormatLocalProfilePath(workspace, session, profile string) string {
	if workspace, session, ok := splitSessionRef(workspace, session); ok {
		return LocalPrefix + workspace + "/" + session + "/" + profile
	}
	if session != "" {
		return session + "/" + profile
	}
	return profile
}

// FormatLocalSessionPath writes a session as local:<workspace>/<session>, or the bare session
// when no workspace is known.
func FormatLocalSessionPath(workspace, session string) string {
	if workspace, session, ok := splitSessionRef(workspace, session); ok {
		return LocalPrefix + workspace + "/" + session
	}
	return session
}

// splitSessionRef gives the workspace and the bare session of a session written as
// local:<workspace>/<session> (already canonical), <workspace>:<session> or bare with the
// workspace beside it; ok is false when no workspace is known. local:<session> with no slash is
// the <workspace>:<session> form of a workspace named local.
func splitSessionRef(workspace, session string) (string, string, bool) {
	if body, found := strings.CutPrefix(session, LocalPrefix); found {
		if ws, bare, ok := strings.Cut(body, "/"); ok && ws != "" && bare != "" && !strings.Contains(bare, "/") {
			return ws, bare, true
		}
	}
	if ws, bare, ok := strings.Cut(session, ":"); ok && ws != "" && bare != "" {
		return ws, bare, true
	}
	if workspace != "" && session != "" {
		return workspace, session, true
	}
	return "", session, false
}

// ParseLocalAddress reads a local address of the grammar above. It checks syntax only, not
// whether anything exists or who may reach it. A remote address (the remote: prefix) is not read
// here: callers split it off first. Every refusal is ErrInvalidMessageRef.
func ParseLocalAddress(raw string) (LocalAddress, error) {
	if raw == "" || strings.HasPrefix(raw, RemotePrefix) {
		return LocalAddress{}, ErrInvalidMessageRef
	}
	body, qualified := strings.CutPrefix(raw, LocalPrefix)
	if strings.Contains(body, ":") {
		return LocalAddress{}, ErrInvalidMessageRef
	}
	segments := strings.Split(body, "/")
	for _, segment := range segments {
		if !segmentPattern.MatchString(segment) {
			return LocalAddress{}, ErrInvalidMessageRef
		}
	}
	var address LocalAddress
	switch {
	case qualified && len(segments) == 1:
		address = LocalAddress{Kind: LocalAddressWorkspace, Workspace: segments[0]}
	case qualified && len(segments) == 2:
		address = LocalAddress{Kind: LocalAddressSession, Workspace: segments[0], Session: segments[1]}
	case len(segments) == 4:
		address = LocalAddress{Kind: LocalAddressProfile, Workspace: segments[0], Session: segments[1], Profile: segments[2] + "/" + segments[3]}
	case !qualified && len(segments) == 3:
		address = LocalAddress{Kind: LocalAddressProfile, Session: segments[0], Profile: segments[1] + "/" + segments[2]}
	case !qualified && len(segments) == 2:
		address = LocalAddress{Kind: LocalAddressProfile, Profile: body}
	default:
		return LocalAddress{}, ErrInvalidMessageRef
	}
	if address.Workspace != "" && !rootIDPattern.MatchString(address.Workspace) || address.Session != "" && !sessionIDPattern.MatchString(address.Session) {
		return LocalAddress{}, ErrInvalidMessageRef
	}
	return address, nil
}

// ParseMessageRef reads a local profile address written by caller: what the address does not
// write (the workspace, and the session) is the caller's own. A remote address (the remote:
// prefix) is not read here: callers split it off first.
func ParseMessageRef(reference string, caller MessageCaller) (MessageRef, error) {
	address, err := ParseLocalAddress(reference)
	if err != nil || address.Kind != LocalAddressProfile {
		return MessageRef{}, ErrInvalidMessageRef
	}
	ref := MessageRef{Workspace: address.Workspace, Session: address.Session, Profile: address.Profile}
	if ref.Workspace == "" {
		ref.Workspace = caller.Workspace
		if ref.Session == "" {
			ref.Session = caller.Session
		}
	}
	if !rootIDPattern.MatchString(ref.Workspace) || !sessionIDPattern.MatchString(ref.Session) {
		return MessageRef{}, ErrInvalidMessageRef
	}
	return ref, nil
}

// messageCallerOf is the caller of a session at location, without its profile (the profile is
// known only once the session's profile is selected).
func messageCallerOf(location Location) MessageCaller {
	return MessageCaller{Workspace: location.Root.ID, Session: location.SessionID}
}

// SessionAddressForms is the sentence the profile_list tool and its errors use to list the
// session forms it takes.
const SessionAddressForms = "<session>, <workspace>/<session> or remote:<binding>/<session>"

// ParseSessionAddress reads the local session address of the profile_list tool: empty (the
// caller's own session), <session> (a session of the caller's workspace) or
// <workspace>/<session>. It checks syntax only, with the ID patterns every other address uses. A
// segment the address does not write is empty. The local: and remote: prefixes, any colon, an
// empty segment and more than two segments are refused with ErrInvalidMessageRef; a remote
// address is split off by the caller first.
func ParseSessionAddress(raw string) (workspace, session string, err error) {
	if raw == "" {
		return "", "", nil
	}
	if strings.Contains(raw, ":") {
		return "", "", ErrInvalidMessageRef
	}
	segments := strings.Split(raw, "/")
	for _, segment := range segments {
		if !segmentPattern.MatchString(segment) {
			return "", "", ErrInvalidMessageRef
		}
	}
	switch len(segments) {
	case 1:
		session = segments[0]
	case 2:
		workspace, session = segments[0], segments[1]
	default:
		return "", "", ErrInvalidMessageRef
	}
	if workspace != "" && !rootIDPattern.MatchString(workspace) || !sessionIDPattern.MatchString(session) {
		return "", "", ErrInvalidMessageRef
	}
	return workspace, session, nil
}
