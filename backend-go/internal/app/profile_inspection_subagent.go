package app

import (
	"context"
	"path/filepath"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/webui"
)

// subagentMessagesName is the transcript file inside a sub-agent run's own folder.
const subagentMessagesName = "messages.jsonl"

// InspectSubagent implements native.ProfileInspector for one sub-agent run. The caller is
// established first (a key that names no caller, or a request without the caller's transcript
// rules, fails before any target is looked up). A call for the calling sub-agent itself
// (a sub-agent run naming no profile and no run, or its own id) looks the run up on the profile it
// lives on, which a cross-profile run keeps apart from its caller's, and needs no read access to
// that profile: a run may always read itself. Any other call binds the target profile exactly as a
// profile inspection does, access included, before any run is looked up. The run is found in the
// profile's live manager, else in its manifest folder. Its full detail goes to the run itself, to
// any run of the caller's own profile and to a run the caller started; a run of another admitted
// profile that the caller did not start is only its identity and current input tokens, unless the
// tool's allow_cross_profile_detail grants every reachable run's detail (the transcript rules
// and hide-paths still refuse it). The run's transcript is judged by the caller's read rules
// before its usage is read, read-only and without a usage cache. Every failure is a class or the
// target's access refusal, never a path.
func (m profileMessenger) InspectSubagent(_ context.Context, request native.SubagentInspectionRequest) (native.SubagentInspection, error) {
	if request.TranscriptDenied == nil {
		return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, "")
	}
	execution := request.Execution
	from, caller, _, err := m.profileInfoCaller(execution.SessionKey)
	if err != nil {
		return native.SubagentInspection{}, inspectionBindFailure(err)
	}
	self := execution.AgentDepth > 0 && request.Profile == "" && (request.Subagent == "" || request.Subagent == execution.ProcessOwner)
	id := request.Subagent
	var target profileInfoTarget
	if self {
		id = execution.ProcessOwner
		target, err = m.subagentSelfTarget(from, caller, execution)
	} else {
		target, err = m.profileInfoTarget(execution.SessionKey, request.Profile)
	}
	if err != nil {
		return native.SubagentInspection{}, inspectionBindFailure(err)
	}
	config := target.Config
	if config.NativeSubagent == nil {
		return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionUnknownSubagent, "")
	}
	run, found := m.subagentRun(config.NativeSubagent.StorageDir, id)
	if !found {
		return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionUnknownSubagent, "")
	}
	full := self || target.Own || run.Owner == execution.SessionKey || request.AllowCrossProfileDetail
	messages := ""
	if run.Dir != "" {
		messages = filepath.Join(run.Dir, subagentMessagesName)
		if request.TranscriptDenied(messages) {
			return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionTranscriptDenied, "")
		}
	}
	if full && request.HidePaths {
		return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionPathsHidden, "")
	}
	// A run without a transcript yet, or whose file is not there, has no usage.
	var usage webui.UsageSummary
	if messages != "" {
		if usage, err = readTranscriptUsage(sessionfs.SessionConfig{MessagesPath: messages}); err != nil {
			return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, "")
		}
	}
	inspection := native.SubagentInspection{Workspace: target.Location.Root.ID, Session: target.Location.SessionID, Profile: subagentProfileName(run, execution, self), ID: run.ID, Status: run.State}
	if !full {
		if usage.Current != nil && usage.Current.InputTokens != nil {
			tokens := *usage.Current.InputTokens
			inspection.ContextTokens = &tokens
		}
		return inspection, nil
	}
	// A run that records no starter was started by its own profile: that is the caller's only
	// when the run is the caller's or on the caller's profile.
	callerFallback := ""
	if self || target.Own {
		callerFallback = execution.SessionKey
	}
	cwd := run.WorktreeDir
	if self && execution.WorkspaceRoot != "" {
		cwd = execution.WorkspaceRoot
	}
	if cwd == "" {
		cwd = config.WorkingDir
	}
	detail := &native.SubagentDetail{
		CWD:           cwd,
		CallerProfile: subagentCallerProfile(run.Owner, callerFallback),
		StateDir:      run.Dir,
		Messages:      messages,
		TotalUsage:    knownTokenUsage(usage.TokenUsage),
		// A run's own store has no backup file, so MessagesBackup stays empty.
		HistoryPartial: usage.HistoryPartial,
	}
	if usage.Current != nil {
		detail.CurrentUsage = knownTokenUsage(usage.Current.TokenUsage)
	}
	if agent, ok := config.NativeSubagent.Agent(run.Agent); ok {
		file, err := sessionfs.ReadSubagentConfig(agent)
		if err != nil {
			return native.SubagentInspection{}, inspectionFailure(native.ProfileInspectionUnavailable, "")
		}
		detail.ConfigPath, detail.Config, detail.ConfigKind = agent.SourcePath, file.Content, file.Kind
	}
	inspection.Detail = detail
	return inspection, nil
}

var _ native.TranscriptSubagentSelf = profileMessenger{}

// SelfSubagentTarget implements native.TranscriptSubagentSelf: the profile the calling sub-agent
// run lives on, with that profile's sub-agent storage and live manager, bound exactly as
// InspectSubagent binds a run for itself (profile_info): through the caller's run info, with no
// access check, since a run reads itself. A key that names no caller, or a profile that does not
// load, fails; the caller maps every failure to a run that is not found.
func (m profileMessenger) SelfSubagentTarget(_ context.Context, execution tools.ExecutionContext) (native.TranscriptTarget, error) {
	from, caller, _, err := m.profileInfoCaller(execution.SessionKey)
	if err != nil {
		return native.TranscriptTarget{}, err
	}
	bound, err := m.subagentSelfTarget(from, caller, execution)
	if err != nil {
		return native.TranscriptTarget{}, err
	}
	config := bound.Config
	target := native.TranscriptTarget{
		Session:   bound.Location.Reference,
		Workspace: bound.Location.Root.ID,
		Profile:   config.Profile,
		Files:     native.TranscriptFiles{Messages: config.StoragePaths.Messages, Backup: config.StoragePaths.MessagesBackup},
	}
	if config.NativeSubagent != nil {
		target.SubagentDir = config.NativeSubagent.StorageDir
		target.PersistRuns = config.NativeSubagent.PersistRuns
		target.Runs = m.resolver.existingSubagentManager(target.SubagentDir)
	}
	return target, nil
}

// subagentSelfTarget binds the profile a sub-agent run lives on for the run itself: the profile
// its run info names (the caller's own when none), in the caller's session, with no access check,
// since a run reads itself. The profile must be the <category>/<name> of a profile that loads.
func (m profileMessenger) subagentSelfTarget(from sessionfs.Location, caller sessionfs.MessageCaller, execution tools.ExecutionContext) (profileInfoTarget, error) {
	profile := caller.Profile
	if execution.Run != nil && execution.Run.ProfileKey != "" {
		profile = execution.Run.ProfileKey
	}
	if ref, err := sessionfs.ParseMessageRef(profile, caller); err != nil || ref.Profile != profile {
		return profileInfoTarget{}, native.ErrProfileUnknown
	}
	// A cross-profile run lives on a profile of another session or workspace: its run info names
	// that session, while the caller's key names the one that started it.
	location := from
	if execution.Run != nil && execution.Run.SessionRef != "" {
		var err error
		if location, err = sessionfs.ResolveFrom(m.resolver.liveRoots(), execution.Run.SessionRef, execution.Run.SessionRef); err != nil {
			return profileInfoTarget{}, mapSessionError(err)
		}
	}
	config, err := sessionfs.LoadSessionSettings(location, profile, "")
	if err != nil {
		return profileInfoTarget{}, mapSessionError(err)
	}
	if config.Profile != profile {
		return profileInfoTarget{}, native.ErrProfileUnknown
	}
	own := location.Root.ID == from.Root.ID && location.SessionID == from.SessionID && profile == caller.Profile
	return profileInfoTarget{Location: location, Config: config, Own: own}, nil
}

// subagentRun finds the run id in a sub-agent storage dir: the live run of the folder's manager,
// else its manifest on disk.
func (m profileMessenger) subagentRun(storageDir, id string) (native.SubagentRunSnapshot, bool) {
	if storageDir == "" || id == "" {
		return native.SubagentRunSnapshot{}, false
	}
	if run, found := m.resolver.existingSubagentManager(storageDir).InspectRun(id); found {
		return run, true
	}
	return native.LoadSubagentManifest(storageDir, id)
}

// subagentProfileName is the sub-agent's own name: the agent the run file records, which is the
// name of its configuration folder (or of its inline entry). A run file without one leaves a
// call for the run itself to take the name from its own run info; any other call has none (empty).
func subagentProfileName(run native.SubagentRunSnapshot, execution tools.ExecutionContext, self bool) string {
	if name := strings.TrimSpace(run.Agent); name != "" {
		return name
	}
	if !self {
		return ""
	}
	if name := strings.TrimSpace(execution.AgentName); name != "" {
		return name
	}
	if execution.Run == nil || execution.Run.Subagent == nil {
		return ""
	}
	info := execution.Run.Subagent
	if name := strings.TrimSpace(info.Name); name != "" {
		return name
	}
	if info.Agent != nil {
		if dir := strings.TrimSpace(info.Agent.Dir); dir != "" {
			if base := filepath.Base(dir); base != "." && base != string(filepath.Separator) {
				return base
			}
		}
	}
	return ""
}

// subagentCallerProfile is the profile that started a run (owner is its session key, the
// inspecting caller's key when the run does not record one): its plain <category>/<name>, whatever
// session or workspace it ran in. Empty when no profile is known.
func subagentCallerProfile(owner, fallback string) string {
	if owner == "" {
		owner = fallback
	}
	session, profile, found := strings.Cut(owner, "\x00")
	if !found || owner == remoteTranscriptCaller || session == "" || profile == "" {
		return ""
	}
	return profile
}
