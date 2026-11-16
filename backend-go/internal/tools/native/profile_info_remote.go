package native

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

type profileInfoRemote struct {
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

// remoteSummary reads the summary of a profile on another JAD server: one request, and the peer's
// text comes back verbatim. Only the summary is read remotely. The gates are the remote switches,
// the names this tool may use, the shape of the reference and the token's reach on the peer.
func (t *profileInfoTool) remoteSummary(ctx context.Context, execution tools.ExecutionContext, path, section string) string {
	if section != "summary" {
		return t.fail(execution, tools.StatusInvalidInput, "unsupported_section", "A remote profile has a summary only: leave section out")
	}
	if !t.settings.AllowRemote || t.remotes.directory == nil || len(t.remotes.names) == 0 {
		return t.fail(execution, tools.StatusForbidden, "remote_disabled", "Reading another JAD server is off: set allow_remote and remotes in tools.extension.profile_info")
	}
	name, _, _ := remote.Split(path)
	if !slices.Contains(t.remotes.names, name) {
		return t.fail(execution, tools.StatusInvalidInput, "unknown_remote", fmt.Sprintf("Remote %s is not available to this tool", name), tools.Information{Key: "available", Value: strings.Join(t.remotes.names, ", ")})
	}
	// The path is remote:<name>/profile:<session>/<category>/<name>: the kind is checked here and
	// the rest is the reference remote.ParseProfile reads.
	if !strings.HasPrefix(path, remote.Prefix+name+"/profile:") {
		return t.fail(execution, tools.StatusInvalidInput, "bad_remote_reference", "a remote path is remote:<name>/profile:<session>/<category>/<name>")
	}
	target, err := t.remotes.directory.ParseProfile(strings.Replace(path, "/profile:", "/", 1))
	if err != nil {
		return t.fail(execution, tools.StatusInvalidInput, "bad_remote_reference", err.Error())
	}
	entry, err := t.remotes.directory.Entry(name)
	if err != nil {
		return t.fail(execution, tools.StatusError, "remote_unavailable", remoteProblem(name, err))
	}
	if !entry.Allows(target.Scope()) {
		return t.fail(execution, tools.StatusForbidden, "remote_not_allowed", fmt.Sprintf("Profile %s is not among the profiles this session may reach on remote %s", target.Scope(), name))
	}
	client, err := t.remotes.directory.Client(name)
	if err != nil {
		return t.fail(execution, tools.StatusError, "remote_unavailable", remoteProblem(name, err))
	}
	output, err := client.ProfileInfo(ctx, target.WireSession(), target.Profile, execution.RemoteHops+1)
	if err != nil {
		return t.fail(execution, tools.StatusError, "remote_failed", err.Error())
	}
	return t.respond(execution, profileInfoRemote{Path: path, Summary: output})
}
