package native

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

// remoteProfilePattern is a profile ID a peer may name: <category>/<name>, plain segments. A name
// of any other shape is dropped, so no peer text but a plain ID reaches the output.
var remoteProfilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// remoteList lists the profiles of a session on another JAD server: one request, whose answer is
// the peer's names and statuses. The gates are the caller, the session's remotes (its
// remote_keys), the shape of the address and the binding's profiles globs; the token's reach on
// the peer filters the list there. No answer carries the peer's error text, a binding file's path
// or a credential. The caller is admitted first, as a local read's is, before the session's
// remotes are consulted.
func (t *profileListTool) remoteList(ctx context.Context, execution tools.ExecutionContext, address string, filter filterExpr) tools.Result {
	if t.callers == nil {
		return t.unavailable()
	}
	if err := t.callers.CheckProfileCaller(ctx, execution); err != nil {
		return t.callerFailure(err)
	}
	if t.remotes.directory == nil || len(t.remotes.names) == 0 {
		return t.fail(tools.StatusForbidden, "remote_disabled", "This session has no remote server to read: "+noRemoteHint)
	}
	name, session, _ := remote.Split(address)
	if name == "" {
		return t.invalidSession()
	}
	if !slices.Contains(t.remotes.names, name) {
		res := t.fail(tools.StatusInvalidInput, "unknown_remote", fmt.Sprintf("Remote %s is not available to this tool", name))
		res.Msg = fmt.Sprintf("unknown remote %s", name)
		res.Fix = map[string]any{"one_of": append([]string(nil), t.remotes.names...)}
		return res
	}
	// The shape is checked before the binding is read: a plain binding and a plain session ID.
	if !remote.NamePattern.MatchString(name) || !remote.SessionPattern.MatchString(session) {
		return t.invalidSession()
	}
	entry, err := t.remotes.directory.Entry(name)
	if err != nil {
		return t.remoteUnavailable(name, err)
	}
	client, err := t.remotes.directory.Client(name)
	if err != nil {
		return t.remoteUnavailable(name, err)
	}
	list, err := client.ListProfiles(ctx, entry.WireSession(session), execution.RemoteHops+1)
	if err != nil {
		return t.remoteFailed(name, err)
	}
	entries := make([]ProfileListEntry, 0, len(list.Profiles))
	seen := make(map[string]bool, len(list.Profiles))
	for _, profile := range list.Profiles {
		if seen[profile] || !remoteProfilePattern.MatchString(profile) || !entry.Allows(profile) {
			continue
		}
		seen[profile] = true
		entries = append(entries, ProfileListEntry{Profile: profile, Status: profileListStatus(list.Statuses[profile])})
	}
	// A session of which the binding lets the caller reach no profile answers like a missing one.
	if len(entries) == 0 {
		return t.notFound()
	}
	return renderProfileList(profileListHeader{session: session, label: "remote", value: name}, entries, filter)
}

// callerFailure is the answer for a caller check that failed.
func (t *profileListTool) callerFailure(err error) tools.Result {
	var failure *ProfileInspectionError
	if errors.As(err, &failure) && failure.Class == ProfileInspectionNoCaller {
		return t.callerUnknown()
	}
	return t.fail(tools.StatusError, "profile_unavailable", "The profiles could not be listed")
}

// remoteUnavailable is the error of a remote that could not be used; trying again may work. It
// names the remote, not the cause.
func (t *profileListTool) remoteUnavailable(name string, err error) tools.Result {
	text := fmt.Sprintf("Remote %s cannot be used now", name)
	if errors.Is(err, remote.ErrNotFound) {
		text = fmt.Sprintf("Remote %s has no file in the remotes folder", name)
	}
	res := t.fail(tools.StatusError, "remote_unavailable", text)
	res.Retry = true
	return res
}

// remoteFailed is the answer for a read the peer refused or did not answer: the class of the
// refusal (remoteCode), never the peer's own text.
func (t *profileListTool) remoteFailed(name string, err error) tools.Result {
	var failure *remote.Error
	if !errors.As(err, &failure) {
		if errors.Is(err, remote.ErrRedirect) || errors.Is(err, remote.ErrResponseTooLarge) {
			return t.fail(tools.StatusError, "remote_failed", fmt.Sprintf("Remote %s gave no usable answer", name))
		}
		res := t.fail(tools.StatusError, "remote_unreachable", fmt.Sprintf("Remote %s could not be reached", name))
		res.Retry = true
		return res
	}
	code := remoteCode(failure)
	text := fmt.Sprintf("Remote %s refused the profile list (%s)", name, code)
	switch code {
	case "remote_forbidden":
		text = fmt.Sprintf("Remote %s refused the profile list: its token may not list profiles", name)
	case "remote_unknown_target", "remote_no_session":
		text = fmt.Sprintf("Remote %s has no such session it lets this server list", name)
	case "remote_hop_limit":
		text = fmt.Sprintf("Remote %s refused the profile list: it has passed through too many JAD servers", name)
	case "remote_unauthorized":
		text = fmt.Sprintf("Remote %s did not accept this server's token", name)
	}
	res := t.fail(tools.StatusError, code, text)
	res.Retry = code == "remote_unavailable"
	return res
}
