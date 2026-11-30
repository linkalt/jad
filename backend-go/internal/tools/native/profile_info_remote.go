package native

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

// remoteSummary reads the summary of a profile on another JAD server: one request, whose answer
// is the peer's one-line text, shown as the peer's within profile_detail_unavailable (a remote
// profile has no full detail here). The gates are the session's remotes (its remote_keys), the
// shape of the address, the binding's profiles globs and the token's reach on the peer. No answer
// carries the peer's error text, a binding file's path or a credential. The caller is admitted
// first, as a local inspection's is, before the session's remotes are consulted. A sub-agent run
// of a remote profile (subagent given: its native id or the remote run id the start gave) passes
// the same gates, then is one request for the peer's summary of that run, shown the same way, as
// the peer's own text within profile_detail_unavailable; the peer never sends a folder.
func (t *profileInfoTool) remoteSummary(ctx context.Context, execution tools.ExecutionContext, address, subagent string) tools.Result {
	if t.callers == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	if err := t.callers.CheckProfileCaller(ctx, execution); err != nil {
		return t.inspectionFailure(err)
	}
	if t.remotes.directory == nil || len(t.remotes.names) == 0 {
		return t.failQuiet(tools.StatusForbidden, "remote_disabled", "This session has no remote server to read: "+noRemoteHint)
	}
	name, _, _ := remote.Split(address)
	if !slices.Contains(t.remotes.names, name) {
		res := t.fail(tools.StatusInvalidInput, "unknown_remote", fmt.Sprintf("Remote %s is not available to this tool", name), tools.Information{Key: "available", Value: strings.Join(t.remotes.names, ", ")})
		res.Msg = fmt.Sprintf("unknown remote %s", name)
		res.Fix = map[string]any{"one_of": append([]string(nil), t.remotes.names...)}
		return res
	}
	// The shape is checked first, before the binding is read; its error text names the forms only.
	if _, err := remote.ParseBindingProfile(address, func(string) (remote.Entry, error) { return remote.Entry{}, nil }); err != nil {
		return t.fail(tools.StatusInvalidInput, "bad_remote_reference", err.Error())
	}
	entry, err := t.remotes.directory.Entry(name)
	if err != nil {
		return t.remoteUnavailable(name, err)
	}
	target, err := remote.ParseBindingProfile(address, func(string) (remote.Entry, error) { return entry, nil })
	if err != nil {
		return t.fail(tools.StatusInvalidInput, "bad_remote_reference", err.Error())
	}
	if !entry.Allows(target.Scope()) {
		return t.fail(tools.StatusForbidden, "remote_not_allowed", fmt.Sprintf("Profile %s is not among the profiles this session may reach on remote %s", target.Scope(), name))
	}
	client, err := t.remotes.directory.Client(name)
	if err != nil {
		return t.remoteUnavailable(name, err)
	}
	if subagent != "" {
		output, err := client.SubagentRunInfo(ctx, target.WireSession(), target.Profile, subagent, execution.RemoteHops+1)
		if err != nil {
			return t.remoteSubagentFailed(name, err)
		}
		return renderRemoteSubagentSummary(address, subagent, output, t.settings.ResponseMaxBytes)
	}
	output, err := client.ProfileInfo(ctx, target.WireSession(), target.Profile, execution.RemoteHops+1)
	if err != nil {
		return t.remoteFailed(name, err)
	}
	return renderRemoteProfileDetailUnavailable(address, output, t.settings.ResponseMaxBytes)
}

// remoteUnavailable is the error of a remote that could not be used; trying again may work. It
// names the remote, not the cause.
func (t *profileInfoTool) remoteUnavailable(name string, err error) tools.Result {
	text := fmt.Sprintf("Remote %s cannot be used now", name)
	if errors.Is(err, remote.ErrNotFound) {
		text = fmt.Sprintf("Remote %s has no file in the remotes folder", name)
	}
	res := t.fail(tools.StatusError, "remote_unavailable", text)
	res.Retry = true
	return res
}

// remoteSubagentFailed is remoteFailed for a read of a sub-agent run: it also names the refusals a
// run read has (no such run, a profile whose runs are not exposed) and a peer that does not know
// the route, which answers its own 404 not_found.
func (t *profileInfoTool) remoteSubagentFailed(name string, err error) tools.Result {
	var failure *remote.Error
	if errors.As(err, &failure) {
		switch {
		case failure.Code == "no_run":
			return t.fail(tools.StatusNotFound, "remote_no_run", fmt.Sprintf("Remote %s has no such sub-agent run on that profile", name))
		case failure.Code == "ephemeral_runs_hidden":
			return t.fail(tools.StatusForbidden, "remote_ephemeral_runs_hidden", fmt.Sprintf("Remote %s does not show the sub-agent runs of that profile: it does not keep them and does not expose such runs", name))
		case failure.Code == "not_found" && failure.Status == http.StatusNotFound:
			return t.fail(tools.StatusError, "remote_unsupported", fmt.Sprintf("Remote %s is too old to read a sub-agent run", name))
		}
	}
	return t.remoteFailed(name, err)
}

// remoteFailed is the answer for a read the peer refused or did not answer: the class of the
// refusal (remoteCode), never the peer's own text.
func (t *profileInfoTool) remoteFailed(name string, err error) tools.Result {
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
	text := fmt.Sprintf("Remote %s refused the profile read (%s)", name, code)
	switch code {
	case "remote_forbidden":
		text = fmt.Sprintf("Remote %s refused the profile read: its token may not reach that profile", name)
	case "remote_unknown_target", "remote_no_session":
		text = fmt.Sprintf("Remote %s has no such profile it lets this server read", name)
	case "remote_hop_limit":
		text = fmt.Sprintf("Remote %s refused the profile read: it has passed through too many JAD servers", name)
	case "remote_unauthorized":
		text = fmt.Sprintf("Remote %s did not accept this server's token", name)
	}
	res := t.fail(tools.StatusError, code, text)
	res.Retry = code == "remote_unavailable"
	return res
}
