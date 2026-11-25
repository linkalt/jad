package native

import (
	"context"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// What the extension profile tools share.

// ProfileActions is the port the profile tools (the extension tools profile_info, profile_action
// and profile_edit) use to read and change profiles. The resolver implements it: info reads the profile's latest usage, compact and reset go through the same
// maintenance the HTTP routes use. ownerKey is the session key of the calling run, so the
// session is looked up as the caller sees it (in the workspace layout, only in its workspace).
type ProfileActions interface {
	// ProfileInfo returns the input tokens of the profile's last completed response, or nil
	// when no response has completed (or none carried usage).
	ProfileInfo(ctx context.Context, ownerKey, session, profile string) (*int64, error)
	// CompactProfile compacts the profile's transcript now.
	CompactProfile(ctx context.Context, ownerKey, session, profile string) error
	// ResetProfile resets the profile's transcript and history; it refuses while a run is active.
	ResetProfile(ctx context.Context, ownerKey, session, profile string) error
	// ProfileConfig describes the caller's own profile: the session and profile come from
	// ownerKey only, never from the model's input.
	ProfileConfig(ctx context.Context, ownerKey string, run sessionfs.ProfileRun) (sessionfs.ProfileConfig, error)
	// EditProfile edits or reverts the caller's own profile file (sessionfs.EditProfile); the
	// session and profile come from ownerKey only.
	EditProfile(ctx context.Context, ownerKey string, request sessionfs.ProfileEditRequest) (sessionfs.ProfileEditResult, error)
	// ProfileHistory lists the history of the caller's own profile file, newest first; a
	// non-empty before is a history entry id, and only older entries are listed.
	ProfileHistory(ctx context.Context, ownerKey string, limit int, before string) (sessionfs.ProfileHistory, error)
}

// profileNoUsage is what info prints when no response has completed.
const profileNoUsage = "no usage yet"

// profileLocalForms are the forms of a local profile path, as the errors of the profile tools list
// them (sessionfs.LocalProfileForms).
var profileLocalForms = []string{"<category>/<name>", "<session>/<category>/<name>", "<workspace>/<session>/<category>/<name>", "local:<workspace>/<session>/<category>/<name>"}

// parseLocalPath reads a local address of the profile tools (sessionfs.ParseLocalAddress): a
// profile, a session or a workspace. The remote and agent forms are routed before this.
func parseLocalPath(path string) (sessionfs.LocalAddress, bool) {
	address, err := sessionfs.ParseLocalAddress(path)
	return address, err == nil
}

// sessionRefParts splits a session reference: a bare session, <workspace>:<session> or the
// session path local:<workspace>/<session> (what the sessions listings give). local:<session>
// with no slash is the <workspace>:<session> form of a workspace named local.
func sessionRefParts(reference string) (workspace, session string) {
	if body, found := strings.CutPrefix(reference, sessionfs.LocalPrefix); found {
		if workspace, session, found := strings.Cut(body, "/"); found && workspace != "" && session != "" && !strings.Contains(session, "/") {
			return workspace, session
		}
	}
	if workspace, session, found := strings.Cut(reference, ":"); found {
		return workspace, session
	}
	return "", reference
}

// sameSessionRef tells whether two session references name one session. A reference without a
// workspace (a single-workspace layout writes none) matches whichever workspace the other names.
func sameSessionRef(a, b string) bool {
	workspaceA, sessionA := sessionRefParts(a)
	workspaceB, sessionB := sessionRefParts(b)
	return sessionA == sessionB && (workspaceA == "" || workspaceB == "" || workspaceA == workspaceB)
}

// addressIsCaller tells whether the profile address names the caller's own profile: its profile is
// the caller's, and its session is the caller's own (an address without one) or the same session.
func addressIsCaller(address sessionfs.LocalAddress, callerSession, callerProfile string) bool {
	session := address.SessionRef()
	return address.Profile == callerProfile && (session == "" || sameSessionRef(session, callerSession))
}

// ProfileInfoText is the one line the remote API answers for a profile's context tokens; profile_info
// relays it verbatim as a remote profile's summary.
func ProfileInfoText(profile string, tokens *int64) string {
	if tokens == nil {
		return "profile " + profile + " | context tokens: " + profileNoUsage
	}
	return fmt.Sprintf("profile %s | context tokens: %d", profile, *tokens)
}

// profileCanonicalPath is the canonical path of the profile target found, or of session and
// profile as written when the source does not name the workspace.
func profileCanonicalPath(target TranscriptTarget) string {
	return sessionfs.FormatLocalProfilePath(target.Workspace, target.Session, target.Profile)
}
