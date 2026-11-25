package native

import (
	"context"
	"encoding/json"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

// ProfileInspector is the port profile_info inspects one local profile through. The resolver
// implements it. The caller is the execution's own (its SessionKey and AgentDepth), never an
// input; a child is refused before anything of a target is looked up.
type ProfileInspector interface {
	InspectProfile(ctx context.Context, request ProfileInspectionRequest) (ProfileInspection, error)
}

// ProfileCallerChecker is the port profile_info admits the caller of a remote read through,
// before any remote binding is consulted or request made. The resolver implements it, by the same
// rule InspectProfile establishes the caller with: the execution's top-level run of a local
// profile of an existing session. It answers nil or a *ProfileInspectionError of the class
// ProfileInspectionChildDenied or ProfileInspectionNoCaller, and looks up nothing of a target.
type ProfileCallerChecker interface {
	CheckProfileCaller(ctx context.Context, execution tools.ExecutionContext) error
}

// ProfileInspectionRequest is one inspection. Execution is the calling run's, the authority of the
// call. Address is the trimmed local profile address; empty names the caller's own profile.
// TranscriptDenied is the caller's read path rules, bound to its execution: it judges the loaded
// transcript path of the target before any usage or detail is read, and an inspection without it
// fails. HidePaths refuses the caller's own detail, which carries host paths.
type ProfileInspectionRequest struct {
	Execution        tools.ExecutionContext
	Address          string
	HidePaths        bool
	TranscriptDenied func(path string) bool
}

// ProfileInspection is an inspected profile: its workspace ID, bare session ID and
// <category>/<name>. Detail is set for the caller's own profile only. Another profile is
// restricted to the summary its access already admits: ContextTokens, the input tokens of its last
// completed response (nil when none is known); nothing of its paths, usage totals or file.
type ProfileInspection struct {
	Workspace     string
	Session       string
	Profile       string
	Detail        *ProfileDetail
	ContextTokens *int64
}

// ProfileDetail is what the caller's own profile shows of itself. The paths are the loaded ones,
// absolute; a file need not exist (MessagesBackup is empty when none is configured).
// CurrentUsage is the latest completed response's usage and TotalUsage the transcript's
// accumulated usage, each nil when none of its counts is known; HistoryPartial marks totals that
// leave out history. Config is the stored profile file's bytes and ConfigRevision their CAS
// revision (sessionfs.CatalogETag). Documents, Models and Toolsets are the own files' revisions,
// nil without an own folder.
type ProfileDetail struct {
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
	ProfileInspectionChildDenied      = "child_denied"
	ProfileInspectionUnknown          = "unknown"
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
