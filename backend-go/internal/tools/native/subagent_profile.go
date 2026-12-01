package native

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// SubagentProfiles lists and runs the agents of another local profile, with that profile's own
// settings: its agent list, tool set, limits and models, not the caller's. The owner's tool calls it
// for a profile argument that names a profile other than its own; the implementation resolves and
// admits the target (the access it offers, the sandbox and deny ceilings of the caller) and answers
// as the target's own subagent tool does. ownerKey is the calling session's key
// (ExecutionContext.SessionKey) and session the target's session: empty for the caller's own, a
// bare id of the caller's workspace, or <workspace>:<session>. The arguments of RunSubagent are the
// call's, without profile.
//
// Both answer ErrProfileUnknown for a profile the caller cannot see, a *ProfileDeniedError when
// the target's access refuses the caller, a *ProfileSandboxError when the target's sandbox reaches
// more than the caller's, and ErrNoSubagentTool when the target has no subagent tool; the tool
// renders each. A run call carries the caller's async host on ctx (withProfileCallHost), so the
// handle of the run is the caller's to collect.
type SubagentProfiles interface {
	ListSubagents(ctx context.Context, ownerKey, session, profile string) (tools.Result, error)
	RunSubagent(ctx context.Context, ownerKey, session, profile string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error)
}

// ErrNoSubagentTool means a profile's settings have no tools.native.subagent section.
var ErrNoSubagentTool = errors.New("that profile has no subagent tool")

// profileCallHostKey marks a run call another profile's subagent tool hands over
// (SubagentProfiles.RunSubagent); its value is a profileCallHost.
type profileCallHostKey struct{}

// profileCallHost is the async host of the calling profile's tool: the handle of the run lives
// there, owned as the caller's own calls' are, so the caller's async tool waits for, reads and
// stops it. A nil host means the caller has no async tool, and the run is no handle.
type profileCallHost struct{ host *AsyncHost }

func withProfileCallHost(ctx context.Context, host *AsyncHost) context.Context {
	return context.WithValue(ctx, profileCallHostKey{}, profileCallHost{host: host})
}

// callHost is the async host the handle of a run this call starts lives on: the calling
// profile's for a call another profile handed over, else this tool's own. The context returned
// no longer carries the mark, so the runs this one starts in turn use their own tool's host.
func (s *subagentTool) callHost(ctx context.Context) (*AsyncHost, context.Context) {
	mark, ok := ctx.Value(profileCallHostKey{}).(profileCallHost)
	if !ok {
		return s.async, ctx
	}
	if mark.host != nil && mark.host != s.async {
		// The caller's host finds the run in this tool's manager.
		mark.host.attachSubagent(s.manager)
	}
	return mark.host, context.WithValue(ctx, profileCallHostKey{}, nil)
}

// profileRoute is where a call's profile argument sends the call.
type profileRoute int

const (
	// profileSelf is no profile, or the caller's own: the call is the owner's.
	profileSelf profileRoute = iota
	// profileLocal is another local profile, served by SubagentProfiles.
	profileLocal
	// profileRemote is a profile of a remote JAD server.
	profileRemote
	// profileInvalid is an address that is none of the valid forms: the call fails, it never falls back.
	profileInvalid
)

// routeProfile reads the call's profile argument. ref is set for profileLocal.
func (s *subagentTool) routeProfile(profile string) (profileRoute, sessionfs.MessageRef) {
	if profile == "" {
		return profileSelf, sessionfs.MessageRef{}
	}
	if strings.HasPrefix(profile, remote.Prefix) {
		return profileRemote, sessionfs.MessageRef{}
	}
	ref, err := sessionfs.ParseMessageRef(profile, s.caller)
	if err != nil {
		return profileInvalid, sessionfs.MessageRef{}
	}
	if s.caller.Profile != "" && ref.Workspace == s.caller.Workspace && ref.Session == s.caller.Session && ref.Profile == s.caller.Profile {
		return profileSelf, ref
	}
	return profileLocal, ref
}

// invalidSubagentProfile is the answer for a profile argument that is none of the valid forms.
func invalidSubagentProfile(callID, profile string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_profile_ref",
		fmt.Sprintf("%q is not a valid profile address; write %s", profile, sessionfs.MessageRefForms))
	res.Msg = "write " + sessionfs.MessageRefForms
	return res
}

// executeProfile runs a call that names a profile. handled is false for a call the owner serves
// itself (the caller's own profile), which then takes the ordinary path.
func (s *subagentTool) executeProfile(ctx context.Context, profile string, arguments map[string]any, execution tools.ExecutionContext) (res tools.Result, handled bool, err error) {
	route, ref := s.routeProfile(profile)
	switch route {
	case profileSelf:
		return tools.Result{}, false, nil
	case profileInvalid:
		return invalidSubagentProfile(execution.CallID, profile), true, nil
	case profileRemote:
		res, err = s.executeRemoteProfile(ctx, profile, arguments, execution)
		return res, true, err
	}
	res, err = s.executeLocalProfile(ctx, profile, ref, arguments, execution)
	return res, true, err
}

// executeLocalProfile hands a call for another local profile to SubagentProfiles. It runs before the
// call's tags are checked, so the target's own tag limits apply, and the call goes on without profile,
// so the target's tool does not read it as a call for yet another profile.
func (s *subagentTool) executeLocalProfile(ctx context.Context, profile string, ref sessionfs.MessageRef, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	callID := execution.CallID
	if s.profiles == nil {
		return tools.ExecutionErrorResult(callID, tools.StatusError, "profile_unavailable",
			"This session cannot reach another profile's agents here"), nil
	}
	if agent, _ := arguments["agent"].(string); strings.HasPrefix(agent, remote.Prefix) {
		return remoteReferenceError(callID, "With profile set, agent is the agent's plain name, not a remote reference"), nil
	}
	session := ""
	if !ref.Own(s.caller) {
		session = ref.Reference(s.caller)
	}
	task, _ := arguments["task"].(string)
	if strings.TrimSpace(task) == "" {
		res, err := s.profiles.ListSubagents(ctx, execution.SessionKey, session, ref.Profile)
		return profileSubagentAnswer(callID, profile, res, err)
	}
	if res, refused := s.profileRunRefusal(arguments, execution); refused {
		return res, nil
	}
	delegated := tools.CloneArguments(arguments)
	delete(delegated, "profile")
	res, err := s.profiles.RunSubagent(withProfileCallHost(ctx, s.async), execution.SessionKey, session, ref.Profile, delegated, execution)
	return profileSubagentAnswer(callID, profile, res, err)
}

// profileSubagentAnswer renders the refusals SubagentProfiles answers with as errors; any other
// error is the call's failure.
func profileSubagentAnswer(callID, profile string, res tools.Result, err error) (tools.Result, error) {
	if err == nil {
		return res, nil
	}
	var denied *ProfileDeniedError
	var sandboxErr *ProfileSandboxError
	var msg string
	switch {
	case errors.Is(err, ErrProfileUnknown):
		msg = fmt.Sprintf("Profile %s is not available to this session", profile)
		res = tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "unknown_profile", msg)
	case errors.As(err, &denied):
		msg = profileAccessDeniedText(denied)
		res = tools.ExecutionErrorResult(callID, tools.StatusForbidden, "profile_denied", msg)
		res.Head = []tools.Information{{Key: "by", Value: denied.By}, {Key: "action", Value: denied.Action}}
	case errors.As(err, &sandboxErr):
		msg = fmt.Sprintf("Profile %s cannot run agents for this run: its sandbox reaches more than this run's (%s)", profile, sandboxErr.Message)
		res = tools.ExecutionErrorResult(callID, tools.StatusForbidden, "sandbox_widens", msg)
	case errors.Is(err, ErrNoSubagentTool):
		msg = fmt.Sprintf("Profile %s has no subagent tool", profile)
		res = tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", msg)
	default:
		return tools.Result{}, err
	}
	res.Msg = msg
	return res, nil
}

// profileRunRefusal is the refusal of a run for another profile that plan mode or a child's resume
// forbids; the same two checks the owner's own calls get.
func (s *subagentTool) profileRunRefusal(arguments map[string]any, execution tools.ExecutionContext) (tools.Result, bool) {
	if execution.PlanGuarded {
		if refusal := s.planModeRefusal(arguments, &execution); refusal != "" {
			res := tools.ExecutionErrorResult(execution.CallID, tools.StatusForbidden, tools.PlanModeErrorCode, refusal)
			res.Msg = refusal
			return res, true
		}
	}
	if resume, _ := arguments["resume"].(string); resume != "" && execution.AgentDepth > 0 {
		res, _ := refuseResume(execution.CallID, &resumeProblem{"resume_in_child", "A sub-agent cannot resume a run: only the session that owns the run can"})
		return res, true
	}
	return tools.Result{}, false
}

// executeRemoteProfile lists or runs the agents of a remote profile. A run names the agent in agent,
// a plain name, and goes where an agent written remote:<binding>/<session>/<category>/<profile>/<agent>
// goes (startRemoteTarget).
func (s *subagentTool) executeRemoteProfile(ctx context.Context, profile string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	callID := execution.CallID
	agent, _ := arguments["agent"].(string)
	if strings.HasPrefix(agent, remote.Prefix) {
		return remoteReferenceError(callID, "With profile set, agent is the agent's plain name, not a remote reference"), nil
	}
	if !s.normalizeAndValidateTags(arguments) {
		return tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_tags", "Sub-agent tags must be a string array within the configured limits"), nil
	}
	task, _ := arguments["task"].(string)
	if strings.TrimSpace(task) == "" {
		return s.listRemote(ctx, callID, profile, execution)
	}
	if res, refused := s.profileRunRefusal(arguments, execution); refused {
		return res, nil
	}
	if res, refused := refuseRemoteChoices(callID, arguments); refused {
		return res, nil
	}
	if agent == "" {
		return remoteReferenceError(callID, "Name the agent to run on that remote profile in agent"), nil
	}
	if !remote.NamePattern.MatchString(agent) {
		return remoteReferenceError(callID, fmt.Sprintf("%q is not an agent name: use letters, digits, '_' and '-'", agent)), nil
	}
	if s.depthExceeded(execution.RunDepth()) {
		return depthExceededError(callID), nil
	}
	name, _, _ := remote.Split(profile)
	if res, ok := s.remoteGate(callID, name); !ok {
		return res, nil
	}
	target, err := s.remotes.directory.ParseProfile(profile)
	if err != nil {
		return remoteReferenceError(callID, err.Error()), nil
	}
	target.Agent = agent
	return s.startRemoteTarget(ctx, callID, target, strings.TrimSpace(task), arguments, execution)
}

// remoteReferenceError is the answer for a remote reference or agent name that cannot be used.
func remoteReferenceError(callID, message string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "bad_remote_reference", message)
	res.Msg = message
	return res
}

// refuseRemoteChoices refuses the model, models and sandbox arguments of a call that runs on a remote: the
// remote's agent runs on its own model and in its own environment.
func refuseRemoteChoices(callID string, arguments map[string]any) (tools.Result, bool) {
	if _, named := arguments["model"].(string); named {
		msg := "A remote agent runs on its remote's own model; leave model out"
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "model_unavailable", msg)
		res.Msg = msg
		return res, true
	}
	if _, named := arguments["models"]; named {
		msg := "A remote agent runs on its remote's own model; leave models out"
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "model_unavailable", msg)
		res.Msg = msg
		return res, true
	}
	if _, named := arguments["sandbox"].(string); named {
		msg := "A remote agent runs in its remote's own environment; leave sandbox out"
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, sandboxUnavailableCode, msg)
		res.Msg = msg
		return res, true
	}
	return tools.Result{}, false
}

// listRemote lists the agents a remote profile offers, as that profile's own subagent tool renders
// them. It checks what a run checks: the remote is one of this session's, the address, and the
// binding's profiles globs.
func (s *subagentTool) listRemote(ctx context.Context, callID, profile string, execution tools.ExecutionContext) (tools.Result, error) {
	name, _, _ := remote.Split(profile)
	if res, ok := s.remoteGate(callID, name); !ok {
		return res, nil
	}
	target, err := s.remotes.directory.ParseProfile(profile)
	if err != nil {
		return remoteReferenceError(callID, err.Error()), nil
	}
	entry, err := s.remotes.directory.Entry(name)
	if err != nil {
		msg := remoteProblem(name, err)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "remote_unavailable", msg)
		res.Retry = true
		res.Msg = msg
		return res, nil
	}
	if !entry.Allows(target.Profile) {
		return tools.ExecutionErrorResult(callID, tools.StatusForbidden, "remote_not_allowed",
			fmt.Sprintf("Profile %s is not among the profiles this session may reach on remote %s", target.Profile, name)), nil
	}
	client, err := s.remotes.directory.ClientFor(entry)
	if err != nil {
		msg := remoteProblem(name, err)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "remote_unavailable", msg)
		res.Retry = true
		res.Msg = msg
		return res, nil
	}
	output, err := client.ListSubagents(ctx, target.WireSession(), target.Profile, execution.RemoteHops+1)
	if err != nil {
		if ctx.Err() != nil {
			return tools.Result{}, ctx.Err()
		}
		code := "remote_unreachable"
		var failure *remote.Error
		if errors.As(err, &failure) {
			code = remoteCode(failure)
		}
		res := tools.ExecutionErrorResult(callID, tools.StatusError, code, fmt.Sprintf("Remote %s could not list the agents of %s: %v", name, target.Profile, err))
		res.Retry = code == "remote_unreachable"
		return res, nil
	}
	text, cut := cutUTF8(output, s.settings.ResultMaxBytes)
	var head []tools.Information
	if cut {
		head = []tools.Information{{Key: "cut", Value: true}}
	}
	return tools.Result{Head: head, Body: text, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
}

// profileText is the part of the tool's description that tells the model what profile takes: the
// forms it can write, for the profiles it can reach from here. Outside the workspace layout there
// is no local address grammar, and without remotes no remote form; with neither it says nothing.
func (s *subagentTool) profileText() string {
	local := s.caller.Profile != ""
	remotes := len(s.remotes.names) > 0
	var forms string
	switch {
	case local && remotes:
		forms = sessionfs.LocalProfileForms + " or " + remote.BindingForms
	case local:
		forms = sessionfs.LocalProfileForms
	case remotes:
		forms = remote.BindingForms
	default:
		return ""
	}
	return "\nprofile uses another profile's agents and settings: " + forms + ". Omit it for yours."
}
