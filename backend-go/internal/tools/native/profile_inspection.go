package native

import (
	"context"
	"encoding/json"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

// ProfileInspector is the port profile_info inspects one local profile, or one sub-agent run of
// one, through. The resolver implements it. The caller is the execution's own (its SessionKey,
// AgentDepth and ProcessOwner), never an input; the caller is established before anything of a
// target is looked up.
type ProfileInspector interface {
	InspectProfile(ctx context.Context, request ProfileInspectionRequest) (ProfileInspection, error)
	InspectSubagent(ctx context.Context, request SubagentInspectionRequest) (SubagentInspection, error)
}

// ProfileCallerChecker is the port profile_info admits the caller of a remote read through,
// before any remote binding is consulted or request made. The resolver implements it, by the same
// rule InspectProfile establishes the caller with: the execution's run of a local profile of an
// existing session. It answers nil or a *ProfileInspectionError of the class
// ProfileInspectionNoCaller, and looks up nothing of a target.
type ProfileCallerChecker interface {
	CheckProfileCaller(ctx context.Context, execution tools.ExecutionContext) error
}

// ProfileInspectionRequest is one inspection. Execution is the calling run's, the authority of the
// call. Address is the trimmed local profile address; empty names the caller's own profile.
// TranscriptDenied is the caller's read path rules, bound to its execution: it judges the loaded
// transcript path of the target before any usage or detail is read, and an inspection without it
// fails. HidePaths refuses every detail, which carries host paths. AllowCrossProfileDetail
// (tools.extension.profile_info.allow_cross_profile_detail) gives the detail of another reachable
// profile as well as the caller's own; the target's access and TranscriptDenied still apply first.
type ProfileInspectionRequest struct {
	Execution               tools.ExecutionContext
	Address                 string
	HidePaths               bool
	AllowCrossProfileDetail bool
	TranscriptDenied        func(path string) bool
}

// SubagentInspectionRequest is one sub-agent inspection. Execution is the calling run's, the
// authority of the call. Profile is the trimmed local profile address whose sub-agent storage is
// read; empty names the caller's own profile, or, for a sub-agent calling for itself, the profile
// its run lives on. Subagent is the trimmed run id; empty for a sub-agent caller names itself.
// TranscriptDenied, HidePaths and AllowCrossProfileDetail are those of ProfileInspectionRequest.
type SubagentInspectionRequest struct {
	Execution               tools.ExecutionContext
	Profile                 string
	Subagent                string
	HidePaths               bool
	AllowCrossProfileDetail bool
	TranscriptDenied        func(path string) bool
}

// SubagentInspection is an inspected sub-agent run: the target profile's workspace ID and bare
// session ID, the sub-agent's own name as its run file records it (the name of its configuration
// folder, e.g. "web"; empty when unknown) and the run's id. Detail is set for a run the caller may see
// in full (its own, one of its own profile, one it started, or any reachable one when the request
// allowed cross-profile detail). Another profile's run is otherwise restricted to ContextTokens,
// the input tokens of its last completed response (nil when none is known).
type SubagentInspection struct {
	Workspace string
	Session   string
	Profile   string
	ID        string
	// Status is the run's lifecycle state: one of the seven run states, empty when unknown.
	Status        string
	Detail        *SubagentDetail
	ContextTokens *int64
}

// SubagentDetail is what the caller sees of a sub-agent run in full. CWD is the run's working
// directory; CallerProfile is the plain <category>/<name> of the profile that started it, with no
// session or workspace in front (empty when unknown).
// StateDir is the run's own folder and Messages its transcript, empty until the folder exists;
// MessagesBackup is empty (a run has no backup file); ConfigPath is the file that defines the
// agent, empty when the agent is no longer configured. CurrentUsage and TotalUsage are the
// transcript's, nil when unknown; HistoryPartial marks totals that leave out history. Config is
// that file's definition (an agent.json or the inline entry as json, a prompt.md as markdown) and
// ConfigKind its kind ("json", "markdown" or "text"); both are empty when it cannot be read.
type SubagentDetail struct {
	CWD            string
	CallerProfile  string
	StateDir       string
	Messages       string
	MessagesBackup string
	ConfigPath     string
	CurrentUsage   *webui.TokenUsage
	TotalUsage     *webui.TokenUsage
	HistoryPartial bool
	ConfigKind     string
	Config         []byte
}

// ProfileInspection is an inspected profile: its workspace ID, bare session ID and
// <category>/<name>. Detail is set for the caller's own profile, and for another profile only when
// the request allowed cross-profile detail. Another profile is otherwise restricted to the summary
// its access already admits: ContextTokens, the input tokens of its last completed response (nil
// when none is known); nothing of its paths, usage totals or file.
type ProfileInspection struct {
	Workspace string
	Session   string
	Profile   string
	// Status is the profile's run state: one of the seven run states, empty when no run is tracked.
	Status string
	// StatusStartedAt and StatusFinishedAt are when the run Status describes started and ended
	// (UTC, millisecond RFC 3339); each is empty when unknown, and StatusFinishedAt while the run
	// goes. A queued or untracked profile has neither.
	StatusStartedAt  string
	StatusFinishedAt string
	Detail           *ProfileDetail
	ContextTokens    *int64
}

// ProfileDetail is what the caller's own profile shows of itself. The paths are the loaded ones,
// absolute; a file need not exist (MessagesBackup is empty when none is configured). CWD is the
// profile's working directory.
// CurrentUsage is the latest completed response's usage and TotalUsage the transcript's
// accumulated usage, each nil when none of its counts is known; HistoryPartial marks totals that
// leave out history. Config is the stored profile file's bytes and ConfigRevision their CAS
// revision (sessionfs.CatalogETag). Documents, Models and Toolsets are the own files' revisions,
// nil without an own folder.
type ProfileDetail struct {
	CWD            string
	StateDir       string
	Messages       string
	MessagesBackup string
	ProfilePath    string
	CurrentUsage   *webui.TokenUsage
	TotalUsage     *webui.TokenUsage
	HistoryPartial bool
	ConfigRevision string
	Config         json.RawMessage
	Documents      *ProfileFileRevisions
	Models         *ProfileFileRevisions
	Toolsets       *ProfileFileRevisions
}

// ProfileFileRevisions are the own files of one kind, by path or ID, with each CAS revision (the
// if_match of an edit). Unavailable says they could not be listed: Revisions is then nil, not an
// empty folder.
type ProfileFileRevisions struct {
	Revisions   map[string]string
	Unavailable bool
}

// Profile inspection failure classes. A refusal of the target's access is a *ProfileDeniedError
// instead.
const (
	ProfileInspectionInvalidAddress   = "invalid_address"
	ProfileInspectionNoCaller         = "no_caller"
	ProfileInspectionUnknown          = "unknown"
	ProfileInspectionUnknownSubagent  = "unknown_subagent"
	ProfileInspectionTranscriptDenied = "transcript_denied"
	ProfileInspectionPathsHidden      = "paths_hidden"
	ProfileInspectionUnavailable      = "unavailable"
)

// ProfileInspectionError is an inspection that failed, by class. Its text is the class's, never
// a path or another profile's diagnostic. Reason is the cause of a failure of the caller's own
// detail, empty for any other failure.
type ProfileInspectionError struct {
	Class  string
	Reason string
}

func (e *ProfileInspectionError) Error() string {
	text := "profile inspection failed: " + e.Class
	if e.Reason != "" {
		text += ": " + e.Reason
	}
	return text
}

// The statuses profile_info reports for a profile or a sub-agent run: the closed set of run states.
const (
	ProfileStatusQueued   = subagentRunQueued
	ProfileStatusRunning  = subagentRunRunning
	ProfileStatusDone     = subagentRunDone
	ProfileStatusFailed   = subagentRunFailed
	ProfileStatusTimedOut = subagentRunTimedOut
	ProfileStatusStopped  = subagentRunStopped
	ProfileStatusLost     = subagentRunLost
)

// KnownProfileStatus reports whether status is one of the seven run states.
func KnownProfileStatus(status string) bool { return knownSubagentRunState(status) }
