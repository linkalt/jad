package native

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// remoteSubagentMarker is what the ref_transcript of a remote sub-agent run puts between the
// profile and the run id: remote:<binding>/<session>/<category>/<name>/subagent/<run id>.
const remoteSubagentMarker = "/subagent/"

// executeRemote reads a profile transcript on a remote: the peer runs its own profile_transcript
// and the answer comes back with its cursor prefixed remote:<name>/. A new call names the profile
// as remote:<binding>/<session>/<category>/<name> and forwards the selectors; a continuation is
// the wrapped cursor alone. A sub-agent run of that profile (subagent given, or the profile written
// with /subagent/<run id> after it, as the ref_transcript of a remote run is) is read through the
// peer's run route, with the same selectors; the cursor of such a read names its run, so it is
// continued the same way.
func (t *profileTranscriptTool) executeRemote(ctx context.Context, execution tools.ExecutionContext, request ptRequest, name string) tools.Result {
	if t.agent {
		return t.fail(tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.profile_transcript"})
	}
	query := url.Values{}
	var run remoteRunTarget
	if request.cursor != "" {
		wrapped, inner, ok := splitRemoteCursor(request.cursor)
		if !ok || wrapped != name {
			return t.fail(tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
		if request.selectors() {
			return t.fail(tools.StatusInvalidInput, "conflicting_selectors", "A cursor already holds its selectors; give only the cursor")
		}
		if failure := t.remotes.check(name); failure != nil {
			return failure.result(execution.CallID)
		}
		query.Set("cursor", inner)
		if subagent, _ := ProfileTranscriptCursorSubagent(inner); subagent != "" {
			target, failure := t.remoteCursorRun(name, inner, subagent)
			if failure != nil {
				return failure.result(execution.CallID)
			}
			run = target
		}
	} else {
		profile, subagent, ok := splitRemoteSubagentRef(request.profile, request.subagent)
		if !ok {
			return t.fail(tools.StatusInvalidInput, "conflicting_selectors", "The profile names a sub-agent run that subagent does not")
		}
		path, failure := t.remotes.selector("profile_transcript", profile)
		if failure != nil {
			return failure.result(execution.CallID)
		}
		if subagent != "" {
			target, failure := remoteRunOf(path, subagent)
			if failure != nil {
				return failure.result(execution.CallID)
			}
			run = target
		} else {
			query.Set("profile", path)
		}
		if request.source != "" {
			query.Set("source", request.source)
		}
		for key, values := range map[string][]string{"part": request.parts, "search": request.search, "turn_part": request.turnParts, "get_part": request.getParts} {
			for _, value := range values {
				query.Add(key, value)
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	call := remoteRead{tool: "profile_transcript", name: name, query: query}
	if run.id != "" {
		call.run = &run
	}
	return t.remotes.read(ctx, execution, call, execution.RemoteHops+1, int(t.settings.ResponseMaxBytes))
}

// remoteRunTarget is the sub-agent run a remote read names: the peer's session (<workspace>:<session>),
// the profile on it (category/name) and the run id.
type remoteRunTarget struct {
	session, profile, id string
}

// splitRemoteSubagentRef reads the run a remote profile address names: subagent when it is given,
// else the id after /subagent/ in the address (the ref_transcript of a remote run), which is cut
// from the profile. ok is false when both name a run and they differ.
func splitRemoteSubagentRef(profile, subagent string) (string, string, bool) {
	if !strings.HasPrefix(profile, remote.Prefix) {
		return profile, subagent, true
	}
	index := strings.LastIndex(profile, remoteSubagentMarker)
	if index < 0 {
		return profile, subagent, true
	}
	id := profile[index+len(remoteSubagentMarker):]
	if id == "" || strings.Contains(id, "/") {
		return profile, subagent, true
	}
	if subagent != "" && subagent != id {
		return profile, subagent, false
	}
	return profile[:index], id, true
}

// remoteRunOf is the run id on the profile the wire path path names (local:<workspace>/<session>/<category>/<name>,
// or the session alone when the binding names no workspace).
func remoteRunOf(path, id string) (remoteRunTarget, *remoteFailure) {
	address, err := sessionfs.ParseLocalAddress(path)
	if err != nil || address.Kind != sessionfs.LocalAddressProfile || address.Session == "" {
		return remoteRunTarget{}, &remoteFailure{status: tools.StatusInvalidInput, code: "bad_remote_reference", text: "a remote path is " + remotePathForms["profile_transcript"]}
	}
	session := address.Session
	if address.Workspace != "" {
		session = address.Workspace + ":" + session
	}
	return remoteRunTarget{session: session, profile: address.Profile, id: id}, nil
}

// remoteCursorRun is the run the cursor of a sub-agent read names: the profile and run it holds,
// which the binding must still allow. The cursor is the peer's, so its workspace must be the
// binding's: a cursor edited to point at another workspace or profile is refused here, as the peer
// refuses it too.
func (t *profileTranscriptTool) remoteCursorRun(name, cursor, subagent string) (remoteRunTarget, *remoteFailure) {
	invalid := &remoteFailure{status: tools.StatusInvalidInput, code: "invalid_cursor", text: "cursor is not a cursor this tool gave"}
	path, _, _ := ProfileTranscriptCursorTarget(cursor)
	target, failure := remoteRunOf(path, subagent)
	if failure != nil {
		return remoteRunTarget{}, invalid
	}
	entry, err := t.remotes.directory.Entry(name)
	if err != nil {
		return remoteRunTarget{}, &remoteFailure{status: tools.StatusError, code: "remote_unavailable", text: remoteProblem(name, err)}
	}
	address, _ := sessionfs.ParseLocalAddress(path)
	if address.Workspace != entry.Workspace {
		return remoteRunTarget{}, invalid
	}
	if !entry.Allows(target.profile) {
		return remoteRunTarget{}, &remoteFailure{status: tools.StatusForbidden, code: "remote_not_allowed", text: fmt.Sprintf("Profile %s is not among the profiles this session may reach on remote %s", target.profile, name)}
	}
	return target, nil
}

// remoteRunFailure is the result of a read of a sub-agent run the peer refused: no such run, a
// profile whose runs it does not expose, or a peer too old to have the route. Any other refusal is
// the general one.
func remoteRunFailure(callID, name string, err error) (tools.Result, bool) {
	var failure *remote.Error
	if !errors.As(err, &failure) {
		return tools.Result{}, false
	}
	execErr := func(status tools.Status, code, summary string) (tools.Result, bool) {
		res := tools.ExecutionErrorResult(callID, status, code, summary)
		res.Msg = summary
		return res, true
	}
	switch {
	case failure.Code == "no_run":
		return execErr(tools.StatusNotFound, "no_such_run", fmt.Sprintf("Remote %s has no such sub-agent run on that profile", name))
	case failure.Code == "ephemeral_runs_hidden":
		return execErr(tools.StatusForbidden, "remote_ephemeral_runs_hidden", fmt.Sprintf("Remote %s does not show the sub-agent runs of that profile: it does not keep them and does not expose such runs", name))
	case failure.Code == "not_found" && failure.Status == http.StatusNotFound:
		return execErr(tools.StatusError, "remote_unsupported", fmt.Sprintf("Remote %s is too old to read a sub-agent run", name))
	}
	return tools.Result{}, false
}
