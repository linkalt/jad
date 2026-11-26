package native

import (
	"context"
	"os"
	"path/filepath"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// TranscriptFiles are the transcript files of the profile the tool is built for.
type TranscriptFiles struct {
	Messages string
	Backup   string
	// OtherSession is set when the transcript belongs to another session than the caller.
	OtherSession bool
}

// TranscriptTarget is a profile transcript the source found: the canonical session reference
// and profile ID, and the files.
type TranscriptTarget struct {
	// Session is the session reference: a bare ID, or <workspace>:<ID> with several workspaces.
	Session string
	// Workspace is the ID of the workspace the session is in; empty when the source does not
	// know it (the canonical paths then carry no workspace).
	Workspace string
	Profile   string
	Files     TranscriptFiles
	// SubagentDir is the profile's sub-agent storage directory, empty when it has none; Runs is
	// its live manager, nil when none is running.
	SubagentDir string
	Runs        *SubagentManager
	// PersistRuns is whether the profile writes a manifest per run; without it a finished
	// run is known only to the server that holds it.
	PersistRuns bool
}

// TranscriptProfiles finds the transcript of a profile of a session (an empty session is the
// caller's own, an empty profile the caller's) for the caller ownerKey, the session key
// "<reference>\x00<profile>". Without one, only the own transcript can be read.
type TranscriptProfiles interface {
	Profile(ctx context.Context, ownerKey, session, profile string) (TranscriptTarget, error)
	// Candidates names what a failed Profile could have meant: the profiles of the session
	// (an empty session is the caller's) or, when that session cannot be read, the sessions.
	Candidates(ctx context.Context, ownerKey, session string) (profiles, sessions []string)
}

// TranscriptSubagentSelf is what a source implements besides TranscriptProfiles to let a sub-agent
// read its own run: the profile the run lives on, which a cross-profile run keeps apart from its
// caller's, found without the read access a call for another profile needs (a run may always read
// itself). execution.ProcessOwner is the run's id; its run info names the profile.
type TranscriptSubagentSelf interface {
	SelfSubagentTarget(ctx context.Context, execution tools.ExecutionContext) (TranscriptTarget, error)
}

// TranscriptWorkspaceSessions is what a source that can list a workspace implements besides
// TranscriptProfiles: the sessions of workspace the caller ownerKey may see, as
// local:<workspace>/<session>, sorted. A workspace that does not exist and one the caller may not
// reach give the same error, so the answer does not tell them apart.
type TranscriptWorkspaceSessions interface {
	WorkspaceSessions(ctx context.Context, ownerKey, workspace string) ([]string, error)
}

// transcriptDenied reports whether the read path rules deny target: a deny rule covers it, or
// the call's scope does not reach it. Unlike a read it does not require the workspace, because
// the state of a session lives outside it.
func transcriptDenied(policy sessionfs.NativePathPolicy, target string) bool {
	if policy.Hides(target) {
		return true
	}
	for _, rule := range policy.Paths {
		if rule.Action == "deny" && sessionfs.PathWithin(rule.Path, target) {
			return true
		}
	}
	return len(policy.Within) > 0 && !withinAny(policy.Within, target)
}

// workspaceStateRoot is the folder W/.jad/state that holds the state of every session of the
// call's workspace (transcripts, sub-agent runs, tool storage): under the workspace folder W,
// which is not the working directory when the profile works in another folder, else the
// folder around the session's own. Empty when the call knows neither.
func workspaceStateRoot(execution tools.ExecutionContext) string {
	if execution.WorkspaceDir != "" {
		return filepath.Join(execution.WorkspaceDir, ".jad", "state")
	}
	if execution.SessionDir != "" {
		return filepath.Dir(execution.SessionDir)
	}
	return ""
}

// logicalTranscriptDenied is transcriptDenied for a transcript a logical selector names
// (a profile path, subagent:, the profiles and sessions the listings show), judged by the tool's
// own read path policy as the call has it (scopedPolicy). Such a file is one the engine keeps
// in the workspace state folder, which lies outside the working directory, and so outside the
// reach of a restricted sandbox, when the profile works elsewhere than W: the file is not held
// to the reach of the sandbox's read paths (environmentPolicyWith). Everything else still
// refuses it: a hidden path, a deny rule, the policy's own Within and the call's path scope,
// and a file that only reaches the state folder through a link, since it is judged where it is
// on disk. A file outside the state folder stays under every rule. A path: selector names a
// file itself and uses the path rules (resolveExistingTargetFailure), not this.
func logicalTranscriptDenied(policy sessionfs.NativePathPolicy, path string, execution tools.ExecutionContext) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	scoped := scopedPolicy(policy, execution)
	// A name that is there but does not resolve (a dangling link) is nowhere yet: not the
	// state folder, whatever its own name says.
	_, notThere := os.Lstat(path)
	if state := workspaceStateRoot(execution); state != "" && (err == nil || notThere != nil) {
		realState, err := filepath.EvalSymlinks(state)
		if err != nil {
			realState = state
		}
		if sessionfs.PathWithin(realState, sessionfs.ResolveExisting(real)) {
			scoped = environmentPolicyWith(pathScopePolicy(workspacePolicy(policy, execution), execution), execution, false)
		}
	}
	return transcriptDenied(scoped, real)
}
