package app

import (
	"context"
	"errors"
	"net/http"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/webui"
)

var (
	_ native.ProfileInspector     = profileMessenger{}
	_ native.ProfileCallerChecker = profileMessenger{}
)

// CheckProfileCaller implements native.ProfileCallerChecker: the execution's run must be a
// top-level run of a local caller (profileInfoCaller). Nothing of any target is looked up, and a
// failure is its class only.
func (m profileMessenger) CheckProfileCaller(_ context.Context, execution tools.ExecutionContext) error {
	if execution.AgentDepth != 0 {
		return inspectionFailure(native.ProfileInspectionChildDenied, "")
	}
	if _, _, _, err := m.profileInfoCaller(execution.SessionKey); err != nil {
		return inspectionFailure(native.ProfileInspectionNoCaller, "")
	}
	return nil
}

// InspectProfile implements native.ProfileInspector. The caller is the execution's top-level run:
// a child, a request without its transcript rules and a key that names no caller fail before any
// target is looked up. The target is bound once (profileInfoTarget), then its loaded transcript
// path is judged by the caller's read rules before its usage is read without opening its store.
// The caller's own profile shows its detail, read from the same loaded configuration; another
// profile shows only its identity and the input tokens of its last completed response. Every
// failure is a class (native.ProfileInspectionError) or the target's access refusal, never a
// path or another profile's diagnostic.
func (m profileMessenger) InspectProfile(_ context.Context, request native.ProfileInspectionRequest) (native.ProfileInspection, error) {
	if request.TranscriptDenied == nil {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, "")
	}
	if request.Execution.AgentDepth != 0 {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionChildDenied, "")
	}
	target, err := m.profileInfoTarget(request.Execution.SessionKey, request.Address)
	if err != nil {
		return native.ProfileInspection{}, inspectionBindFailure(err)
	}
	config := target.Config
	if config.MessagesPath == "" {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, "")
	}
	if request.TranscriptDenied(config.MessagesPath) {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionTranscriptDenied, "")
	}
	if target.Own && request.HidePaths {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionPathsHidden, "")
	}
	// ownReason is the cause a failure of the caller's own detail tells; another profile's
	// failure tells none.
	ownReason := func(err error) string {
		if target.Own {
			return err.Error()
		}
		return ""
	}
	usage, err := readTranscriptUsage(config)
	if err != nil {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, ownReason(err))
	}
	inspection := native.ProfileInspection{Workspace: target.Location.Root.ID, Session: target.Location.SessionID, Profile: config.Profile}
	if !target.Own {
		if usage.Current != nil && usage.Current.InputTokens != nil {
			tokens := *usage.Current.InputTokens
			inspection.ContextTokens = &tokens
		}
		return inspection, nil
	}
	run := sessionfs.ProfileRun{PlanMode: request.Execution.PlanMode}
	if request.Execution.Environment != nil {
		run.HasEnvironment, run.Sandbox = true, request.Execution.Environment.Sandbox
	}
	stored, err := sessionfs.ReadProfileConfig(config, run)
	if err != nil {
		return native.ProfileInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, ownReason(err))
	}
	detail := &native.ProfileDetail{
		StateDir:       config.ProfileStateDir,
		Messages:       config.MessagesPath,
		MessagesBackup: config.MessagesBackupPath,
		ProfilePath:    config.ProfilePath,
		TotalUsage:     knownTokenUsage(usage.TokenUsage),
		HistoryPartial: usage.HistoryPartial,
		ConfigRevision: stored.Revision,
		Config:         stored.Contents,
	}
	if usage.Current != nil {
		detail.CurrentUsage = knownTokenUsage(usage.Current.TokenUsage)
	}
	if stored.OwnDir != "" {
		detail.Documents = ownFileRevisions(stored.Documents, stored.DocumentsError)
		detail.Models = ownFileRevisions(stored.Models, stored.ModelsError)
		detail.Toolsets = ownFileRevisions(stored.Toolsets, stored.ToolsetsError)
	}
	inspection.Detail = detail
	return inspection, nil
}

func inspectionFailure(class, reason string) error {
	return &native.ProfileInspectionError{Class: class, Reason: reason}
}

// inspectionBindFailure is the class of a failed binding. Nothing proves the target is the
// caller's own then, so no failure tells its cause; a refusal of the target's access keeps only
// who refused.
func inspectionBindFailure(err error) error {
	var denied *native.ProfileDeniedError
	var status *httpapi.StatusError
	switch {
	case errors.Is(err, errProfileInfoNoCaller):
		return inspectionFailure(native.ProfileInspectionNoCaller, "")
	case errors.Is(err, sessionfs.ErrInvalidMessageRef):
		return inspectionFailure(native.ProfileInspectionInvalidAddress, "")
	case errors.As(err, &denied):
		return &native.ProfileDeniedError{By: denied.By, Action: denied.Action}
	case errors.Is(err, native.ErrProfileUnknown), errors.As(err, &status) && status.Code == http.StatusNotFound:
		return inspectionFailure(native.ProfileInspectionUnknown, "")
	}
	return inspectionFailure(native.ProfileInspectionUnavailable, "")
}

// knownTokenUsage is usage, or nil when none of its counts is known; a real zero is known.
func knownTokenUsage(usage webui.TokenUsage) *webui.TokenUsage {
	if usage.InputTokens == nil && usage.OutputTokens == nil && usage.TotalTokens == nil && usage.CachedInputTokens == nil {
		return nil
	}
	return &usage
}

// ownFileRevisions are the revisions of the own files of one kind, or unavailable when they
// could not be listed (failure, whose text is not kept).
func ownFileRevisions(files []sessionfs.ProfileDocument, failure string) *native.ProfileFileRevisions {
	if failure != "" {
		return &native.ProfileFileRevisions{Unavailable: true}
	}
	revisions := make(map[string]string, len(files))
	for _, file := range files {
		revisions[file.Path] = file.Revision
	}
	return &native.ProfileFileRevisions{Revisions: revisions}
}
