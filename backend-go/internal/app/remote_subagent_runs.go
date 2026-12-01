package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

var _ remoteapi.SubagentRunsBackend = remoteBackend{}

// remoteRunsView is the sub-agent runs of one profile that a peer may see: the session and profile
// it was asked for, the profile's own key (the owner every run shown must have), and where the runs
// are kept. manager is nil when no run of the profile is live in this process and the profile keeps
// none on disk; hidden is set when the profile keeps no run on disk and the server does not expose
// such runs.
type remoteRunsView struct {
	location sessionfs.Location
	profile  string
	owner    string
	storage  string
	persist  bool
	// hasRuns is false when the profile has no sub-agent tool at all.
	hasRuns bool
	hidden  bool
	manager *native.SubagentManager
}

// subagentRunsView binds the profile of a run read. The checks are those of ProfileInfo and come
// first, in the same order: the token's reach (a profile it does not reach is unknown), the session,
// the profile among the session's, and its access open to a remote. Only then are persist_runs and
// expose_ephemeral_runs read, so a caller that may not see the profile learns nothing of its runs.
func (b remoteBackend) subagentRunsView(request remoteapi.SubagentRunsRequest) (remoteRunsView, error) {
	if !request.MayProfile(request.Session + "/" + request.Profile) {
		return remoteRunsView{}, remoteapi.ErrUnknownTarget
	}
	location, err := b.location(request.Session)
	if err != nil {
		return remoteRunsView{}, err
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return remoteRunsView{}, err
	}
	if !slices.Contains(info.Profiles, request.Profile) {
		return remoteRunsView{}, remoteapi.ErrUnknownTarget
	}
	if !remoteAdmits(info, request.Profile) {
		return remoteRunsView{}, remoteapi.ErrForbidden
	}
	config, err := sessionfs.LoadSessionSettings(location, request.Profile, "")
	if err != nil {
		return remoteRunsView{}, err
	}
	view := remoteRunsView{location: location, profile: request.Profile, owner: sessionKey(location.Reference, request.Profile)}
	if config.NativeSubagent == nil {
		return view, nil
	}
	view.hasRuns = true
	view.storage = config.NativeSubagent.StorageDir
	view.persist = config.NativeSubagent.PersistRuns
	switch {
	case view.persist:
		// The first read after a start loads the profile's manifests (and marks the runs the last
		// process left going as lost), so a persisted run is listed before any new one starts.
		view.manager = b.resolver.sharedSubagentManager(config)
		// The remote ids of the restored runs a remote caller started name them again, as a
		// resume by that id finds them.
		b.recordRestored(view.manager)
	case request.ExposeEphemeral:
		view.manager = b.resolver.existingSubagentManager(view.storage)
	default:
		view.hidden = true
	}
	return view, nil
}

// ListSubagentRuns implements remoteapi.SubagentRunsBackend: the runs the profile's own calls
// started, as the peer may see them. A profile that keeps no run on disk and is not exposed lists
// none, and does not say how many it holds.
func (b remoteBackend) ListSubagentRuns(_ context.Context, request remoteapi.SubagentRunsRequest) (remoteapi.SubagentRunList, error) {
	view, err := b.subagentRunsView(request)
	if err != nil {
		return remoteapi.SubagentRunList{}, err
	}
	list := remoteapi.SubagentRunList{Session: request.Session, Profile: request.Profile, Runs: []remoteapi.SubagentRun{}}
	if view.hidden || !view.hasRuns {
		return list, nil
	}
	list.Persisted, list.EphemeralExposed = view.persist, request.ExposeEphemeral
	for _, run := range view.manager.ListRuns(view.owner) {
		entry := remoteapi.SubagentRun{
			ID: run.ID, RemoteRunID: b.runs.remoteIDForRun(run.ID, view.owner, view.manager),
			Agent: run.Agent, Status: run.State, ResumedFrom: run.ResumedFrom,
		}
		if !run.StartedAt.IsZero() {
			started := run.StartedAt
			entry.StartedAt = &started
		}
		if !run.EndedAt.IsZero() {
			ended := run.EndedAt
			entry.EndedAt = &ended
		}
		list.Runs = append(list.Runs, entry)
	}
	return list, nil
}

// subagentRun finds the run id names among the runs of the profile: its native id, or a remote id
// this backend minted for it. A run another session or profile started, which a shared storage
// directory holds, is not found, whatever the id.
func (b remoteBackend) subagentRun(view remoteRunsView, id string) (native.SubagentRunInfo, error) {
	if !view.hasRuns {
		return native.SubagentRunInfo{}, remoteapi.ErrNoRun
	}
	if view.hidden {
		return native.SubagentRunInfo{}, remoteapi.ErrEphemeralRunsHidden
	}
	if strings.HasPrefix(id, "rr_") {
		ref, ok := b.runs.lookup(id, view.owner)
		if !ok {
			return native.SubagentRunInfo{}, remoteapi.ErrNoRun
		}
		id = ref.local
	}
	run, found := view.manager.InspectRunInfo(id)
	if !found && view.persist {
		run, found = native.LoadSubagentManifestInfo(view.storage, id)
	}
	if !found || run.Owner != view.owner {
		return native.SubagentRunInfo{}, remoteapi.ErrNoRun
	}
	return run, nil
}

// InspectSubagentRun implements remoteapi.SubagentRunsBackend: the summary of one run, which names
// no folder and no working directory of this server.
func (b remoteBackend) InspectSubagentRun(_ context.Context, request remoteapi.SubagentRunRequest) (string, error) {
	view, err := b.subagentRunsView(request.SubagentRunsRequest)
	if err != nil {
		return "", err
	}
	run, err := b.subagentRun(view, request.ID)
	if err != nil {
		return "", err
	}
	inspection := native.SubagentInspection{
		Workspace: view.location.Root.ID, Session: view.location.SessionID, Profile: strings.TrimSpace(run.Agent), ID: run.ID, Status: run.State,
	}
	if tokens := runContextTokens(view.storage, run.Dir); tokens != nil {
		inspection.ContextTokens = tokens
	}
	return native.SubagentSummaryText(inspection), nil
}

// runContextTokens is the current input tokens of a run's transcript, nil when the run has none yet,
// the transcript is outside the profile's storage, or it cannot be read.
func runContextTokens(storage, dir string) *int64 {
	if dir == "" || storage == "" || !sessionfs.PathWithin(sessionfs.ResolveExisting(storage), sessionfs.ResolveExisting(dir)) {
		return nil
	}
	usage, err := readTranscriptUsage(sessionfs.SessionConfig{MessagesPath: filepath.Join(dir, subagentMessagesName)})
	if err != nil || usage.Current == nil || usage.Current.InputTokens == nil {
		return nil
	}
	tokens := *usage.Current.InputTokens
	return &tokens
}

// SubagentRunTranscript implements remoteapi.SubagentRunsBackend: the real profile_transcript tool
// reads the run, as it reads a run of a local profile, with the token's globs and the profile's
// access as the only view and no file path in the result. The run is bound to the profile first,
// so the tool is never asked for a run another session or profile started; a cursor continues one
// read of this very run.
func (b remoteBackend) SubagentRunTranscript(ctx context.Context, request remoteapi.SubagentRunTranscriptRequest) (string, error) {
	view, err := b.subagentRunsView(request.SubagentRunsRequest)
	if err != nil {
		return "", err
	}
	run, err := b.subagentRun(view, request.ID)
	if err != nil {
		return "", err
	}
	arguments := make(map[string]any, len(request.Arguments)+2)
	for key, value := range request.Arguments {
		arguments[key] = value
	}
	profilePath := sessionfs.FormatLocalProfilePath(view.location.Root.ID, view.location.Reference, view.profile)
	if cursor, ok := arguments["cursor"].(string); ok {
		subagent, valid := native.ProfileTranscriptCursorSubagent(cursor)
		target, _, _ := native.ProfileTranscriptCursorTarget(cursor)
		if !valid || subagent != run.ID || target != profilePath {
			return "", &remoteapi.Refusal{Code: "invalid_cursor", Message: "that cursor is not one this run's transcript gave"}
		}
	} else {
		arguments["profile"], arguments["subagent"] = profilePath, run.ID
	}
	profileSettings, err := sessionfs.RemoteAPIProfileTranscriptSettings()
	if err != nil {
		return "", err
	}
	profiles := tokenProfiles{inner: profileMessenger{resolver: b.resolver}, may: request.MayProfile}
	tool, err := native.NewProfileTranscriptTool(profileSettings, native.TranscriptFiles{}, profiles)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return "", err
	}
	issues, err := tool.Validator.Validate(encoded)
	if err != nil {
		return "", err
	}
	if len(issues) > 0 {
		return "", &remoteapi.Refusal{Code: "bad_request", Message: "the arguments do not fit the profile_transcript tool"}
	}
	res, err := tool.ExecuteResult(ctx, arguments, tools.ExecutionContext{CallID: "remote", SessionKey: remoteTranscriptCaller})
	if err != nil {
		return "", err
	}
	return tools.Render(res)
}
