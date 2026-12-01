package native

import "context"

type remoteCallerKey struct{}

// WithRemoteCaller marks a subagent call as made for a remote caller: caller is "remote:<token id>",
// set by the remote API from the authenticated token. Only the resume branch reads it.
func WithRemoteCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, remoteCallerKey{}, caller)
}

// remoteCallerOf is the remote caller a call carries, or "" for a local call.
func remoteCallerOf(ctx context.Context) string {
	caller, _ := ctx.Value(remoteCallerKey{}).(string)
	return caller
}

type remoteRunIDKey struct{}

// WithRemoteRunID carries the remote run id ("rr_…") the remote API minted for the subagent call.
// The run records it in its manifest only when the call also has a remote caller, so a persisted
// run is found by that id again after a restart (SubagentManager.RestoredRemoteRuns).
func WithRemoteRunID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, remoteRunIDKey{}, id)
}

// remoteRunIDOf is the remote run id of a remote call, or "" for a local call or one without an id.
func remoteRunIDOf(ctx context.Context) string {
	if remoteCallerOf(ctx) == "" {
		return ""
	}
	id, _ := ctx.Value(remoteRunIDKey{}).(string)
	return id
}
