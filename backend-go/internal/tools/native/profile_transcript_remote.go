package native

import (
	"context"
	"net/url"
	"time"

	"jad/backend-go/internal/tools"
)

// executeRemote reads a profile transcript on a remote: the peer runs its own profile_transcript
// and the answer comes back with its cursor prefixed remote:<name>/. A new call names the profile
// as remote:<binding>/<session>/<category>/<name> and forwards the selectors; a continuation is
// the wrapped cursor alone.
func (t *profileTranscriptTool) executeRemote(ctx context.Context, execution tools.ExecutionContext, request ptRequest, name string) tools.Result {
	if t.agent {
		return t.fail(tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.profile_transcript"})
	}
	query := url.Values{}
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
	} else {
		path, failure := t.remotes.selector("profile_transcript", request.profile)
		if failure != nil {
			return failure.result(execution.CallID)
		}
		if request.subagent != "" {
			// A run's transcript is not read on a remote; the binding was judged first, so a
			// remote that is not reachable is told as before.
			return t.fail(tools.StatusForbidden, "transcript_subagent_denied", "Sub-agent transcripts are not available over a remote binding")
		}
		query.Set("profile", path)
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
	return t.remotes.read(ctx, execution, remoteRead{tool: "profile_transcript", name: name, query: query}, execution.RemoteHops+1, int(t.settings.ResponseMaxBytes))
}
