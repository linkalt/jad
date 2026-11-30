package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// listProfileSubagents runs the list call (no arguments) of a profile's own subagent tool and
// returns its result, so the list shows the profile's agents, their [can change files] markers
// and its deny_agents as that profile's settings give them. No model is loaded.
func (r *Resolver) listProfileSubagents(ctx context.Context, bound boundRunner) (tools.Result, error) {
	config := bound.config
	if config.NativeSubagent == nil {
		return tools.Result{}, native.ErrNoSubagentTool
	}
	tool, err := r.profileSubagentTool(ctx, config, nil)
	if err != nil {
		return tools.Result{}, err
	}
	execution := tools.ExecutionContext{
		CallID:          "list_subagents",
		WorkspaceRoot:   config.WorkingDir,
		SessionDir:      config.StateDir,
		WorkspaceDir:    config.WorkspaceDir,
		ProfileStateDir: config.ProfileStateDir,
		SessionKey:      sessionKey(bound.reference, config.Profile),
		Environment:     runEnvironment(config),
		Run:             buildProfileRunInfo(config, bound.layout, bound.requestedModel, bound.reference),
	}
	return tool.ExecuteResult(ctx, map[string]any{}, execution)
}

// subagentProfileAction is the action a refusal of the target's access names for a subagent call.
const subagentProfileAction = "subagent"

// subagentTarget resolves the profile a subagent call names for another profile and admits the
// caller as profile_message does (design §30): an empty session is the caller's own, else one of
// its workspace or of another listed one; the target's access must admit the caller, and a profile
// the session does not list is unknown. The target loads with its own settings. foreign says the
// target is a session of another workspace (confineByCaller).
func (m profileMessenger) subagentTarget(ctx context.Context, ownerKey, session, profile string) (bound boundRunner, foreign bool, err error) {
	callerRef, _, found := strings.Cut(ownerKey, "\x00")
	if !found {
		return boundRunner{}, false, errors.New("a subagent call for another profile needs the calling session key")
	}
	targetRef := callerRef
	if session != "" {
		if targetRef, foreign, err = m.otherSession(callerRef, session, profile); err != nil {
			return boundRunner{}, false, err
		}
	}
	location, err := sessionfs.Resolve(m.resolver.liveRoots(), targetRef)
	if err != nil {
		return boundRunner{}, false, native.ErrProfileUnknown
	}
	offered, err := m.checkTargetAccess(ownerKey, location, profile, subagentProfileAction)
	if err != nil {
		return boundRunner{}, false, err
	}
	resolved, err := m.resolver.Resolve(ctx, location.Reference, profile, "")
	if err != nil {
		if !offered {
			err = unofferedError(err)
		}
		return boundRunner{}, false, otherProfileError(ownerKey, profile, err)
	}
	bound, ok := resolved.Runner.(boundRunner)
	if !ok {
		return boundRunner{}, false, errors.New("a subagent call for another profile needs a bound session")
	}
	return bound, foreign, nil
}

// ListSubagents implements native.SubagentProfiles: the agent list of another profile's own
// subagent tool (listProfileSubagents), after the caller is admitted.
func (m profileMessenger) ListSubagents(ctx context.Context, ownerKey, session, profile string) (tools.Result, error) {
	bound, _, err := m.subagentTarget(ctx, ownerKey, session, profile)
	if err != nil {
		return tools.Result{}, err
	}
	res, err := m.resolver.listProfileSubagents(ctx, bound)
	return res, otherProfileError(ownerKey, profile, err)
}

// RunSubagent implements native.SubagentProfiles: the call goes to the target profile's own
// subagent tool, built from the target's settings (its agents, toolsets, limits, models, launcher
// and manager), so nothing of the caller's subagent settings applies. What bounds the caller
// bounds the run too: the target's sandbox is narrowed by the caller's (confineByCaller, as for a
// profile_message target), its stdio MCP servers then start in that narrowing, and the caller's
// tools.deny, model keys, depth, run tree and lineage go with the call. The run, its handle and
// a later resume belong to the caller's session key, so the caller's async tool collects it and
// the target's own runs stay the target's.
func (m profileMessenger) RunSubagent(ctx context.Context, ownerKey, session, profile string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	bound, foreign, err := m.subagentTarget(ctx, ownerKey, session, profile)
	if err != nil {
		return tools.Result{}, err
	}
	if bound.config.NativeSubagent == nil {
		return tools.Result{}, native.ErrNoSubagentTool
	}
	config, err := remoteSubagentBase(bound.config)
	if err != nil {
		return tools.Result{}, otherProfileError(ownerKey, profile, mapSessionError(err))
	}
	ownMCP, _ := mcpSandboxWrapper(config)
	if execution.Environment != nil && execution.Environment.Sandbox != nil {
		callerSandbox := execution.Environment.Sandbox
		if execution.PlanMode {
			// A plan-mode caller's calls run in the plan-mode form of its sandbox (callerEnvironment).
			callerSandbox = callerSandbox.ForPlanMode()
		}
		place := sessionfs.SandboxPlace{Workspace: execution.WorkspaceRoot, CWD: execution.WorkspaceRoot, SessionDir: execution.SessionDir, ProfileData: callerSandbox.ProfileData, WorkspaceDir: execution.WorkspaceDir, ProfileState: execution.ProfileStateDir}
		if config, err = confineByCaller(callerSandbox, place, config, foreign); err != nil {
			return tools.Result{}, profileSandboxError(err)
		}
	}
	// A narrowing that moves where the target's stdio MCP servers start gives this call servers of
	// that narrowing, held until the work under its lineage key ends, never the target's shared
	// ones rewrapped (as for a narrowed profile_message run).
	lineageKey := native.NewRunLineageKey("profile_subagent")
	var hold *mcpScopeHold
	if runMCP, _ := mcpSandboxWrapper(config); runMCP != ownMCP {
		if hold, err = m.resolver.holdMCPScope(config, runMCP); err != nil {
			return tools.Result{}, err
		}
	}
	defer m.resolver.releaseMCPScopeAfter(hold, lineageKey)
	tool, err := m.resolver.profileSubagentTool(ctx, config, hold)
	if err != nil {
		return tools.Result{}, otherProfileError(ownerKey, profile, err)
	}
	if tool.Validator != nil {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return tools.Result{}, err
		}
		issues, err := tool.Validator.Validate(raw)
		if err != nil {
			return tools.Result{}, err
		}
		if len(issues) > 0 {
			msg := fmt.Sprintf("Profile %s's subagent tool does not take these arguments: %s", profile, strings.Join(tools.DescribeArgumentIssues(issues), "; "))
			res := tools.ExecutionErrorResult(execution.CallID, tools.StatusInvalidInput, "invalid_arguments", msg)
			res.Msg = msg
			return res, nil
		}
	}
	target := execution
	// The target's places and environment; the caller's worktree, MCP route and run tools are not
	// the target's.
	target.WorkspaceRoot = config.WorkingDir
	target.WorkspaceOrigin = ""
	target.SessionDir = config.StateDir
	target.WorkspaceDir = config.WorkspaceDir
	target.ProfileStateDir = config.ProfileStateDir
	target.Environment = runEnvironment(config)
	target.Run = buildProfileRunInfo(config, bound.layout, bound.requestedModel, bound.reference)
	target.Round = nil
	target.MCPRoute = nil
	target.RunTools = nil
	target.Dispatcher = nil
	target.MetaSink = nil
	target.IgnoredKeys = nil
	runCtx := native.WithRunLineage(ctx, native.ExtendRunLineage(native.RunLineageOf(ctx), lineageKey))
	return tool.ExecuteResult(runCtx, arguments, target)
}

// profileSubagentTool builds config's registered tools, as buildRegisteredCatalog does, and returns
// its subagent tool with its children's catalogs assembled. mcpScope is as for buildRegisteredCatalog.
func (r *Resolver) profileSubagentTool(ctx context.Context, config sessionfs.SessionConfig, mcpScope *mcpScopeHold) (tools.Tool, error) {
	parts, err := r.acquireCatalogParts(ctx, config, mcpScope)
	if err != nil {
		return tools.Tool{}, err
	}
	if _, err := assembleRegisteredCatalog(config, parts, r.catalogWarn(config)); err != nil {
		return tools.Tool{}, err
	}
	if parts.sections.Subagent == nil || parts.sections.Subagent.ExecuteResult == nil {
		return tools.Tool{}, native.ErrNoSubagentTool
	}
	return *parts.sections.Subagent, nil
}
