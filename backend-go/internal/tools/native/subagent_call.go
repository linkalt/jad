package native

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/worktree"
)

// execute runs one call of the subagent tool: a call with a task starts a run and blocks up
// to wait_ms for it; a call without a task lists the agents. Waiting for, inspecting and
// stopping a run that outlived its call belong to the async tool.
func (s *subagentTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	if !s.normalizeAndValidateTags(arguments) {
		return tools.ExecutionErrorResult(execution.CallID, tools.StatusInvalidInput, "invalid_tags", "Sub-agent tags must be a string array within the configured limits"), nil
	}
	task, _ := arguments["task"].(string)
	task = strings.TrimSpace(task)
	if task == "" {
		// The caller wants the agent list. It needs no launcher, so it works even
		// where children cannot run.
		s.mu.RLock()
		defer s.mu.RUnlock()
		return renderSubagentList(s.agents, s.settings.ResultMaxBytes, s.settings, s.agentMarker), nil
	}
	// A call made below a plan-mode call that planModeGuard let through is judged as the top call is
	// (ExecutionContext.PlanGuarded): a child that may only read cannot start one that writes,
	// and no depth widens what plan mode allows. A call an allow entry kept whole is not guarded.
	if execution.PlanGuarded {
		if refusal := s.planModeRefusal(arguments, &execution); refusal != "" {
			res := tools.ExecutionErrorResult(execution.CallID, tools.StatusForbidden, tools.PlanModeErrorCode, refusal)
			res.Msg = refusal
			return res, nil
		}
	}
	// A child may not resume, a remote run included: a run it could continue is the session's
	// own, and the session's owner is the only one that may name it. This is checked before the
	// remote branch, so a child's remote resume sends no request.
	resume, _ := arguments["resume"].(string)
	if resume != "" && execution.AgentDepth > 0 {
		return refuseResume(execution.CallID, &resumeProblem{"resume_in_child", "A sub-agent cannot resume a run: only the session that owns the run can"})
	}
	agent, _ := arguments["agent"].(string)
	if strings.HasPrefix(agent, remote.Prefix) {
		if _, named := arguments["model"].(string); named {
			msg := "A remote agent runs on its remote's own model; leave model out"
			res := tools.ExecutionErrorResult(execution.CallID, tools.StatusInvalidInput, "model_unavailable", msg)
			res.Msg = msg
			return res, nil
		}
		if _, named := arguments["sandbox"].(string); named {
			msg := "A remote agent runs in its remote's own environment; leave sandbox out"
			res := tools.ExecutionErrorResult(execution.CallID, tools.StatusInvalidInput, sandboxUnavailableCode, msg)
			res.Msg = msg
			return res, nil
		}
		return s.startRemote(ctx, execution.CallID, agent, task, arguments, execution)
	}
	if resume != "" {
		return s.startResume(ctx, execution.CallID, resume, task, arguments, execution)
	}
	return s.startRun(ctx, execution.CallID, task, arguments, execution)
}

// childExecutionContext is the context of a sub-agent's tools. It is this call's context
// with its run scope carried over (ForNested): the child is a run of the same session, so it
// asks the same user (RequestInteraction, OnInteractionResolved: a child's request_draft reaches
// the parent's channel, or the headless fallback when the parent has none) and its file changes
// are reported to the caller's OnFileChange as well as to the manager's own list. The manager
// fills ProcessOwner, ProcessAsync, AgentDepth and RootRun when it starts the run. The caller's
// path scope (a worktree) carries over, and so does its environment, unless the agent has a
// sandbox of its own: then that one, narrowed by the caller's (childEnvironment).
func childExecutionContext(execution tools.ExecutionContext, agent sessionfs.NativeSubagentAgent) tools.ExecutionContext {
	child := execution.ForNested()
	child.AgentName = agent.Name
	child.PathScope = narrowScope(execution.WorkspaceRoot, execution.PathScope, nil)
	return child
}

// childEnvironment is the environment a run of agent starts in from a call in execution: the
// caller's, or the agent's own sandbox narrowed by it. The loader narrowed the agent by the
// session's sandbox already; a caller that is itself a sub-agent with a narrower sandbox, or a
// session narrowed by a profile_message caller, can be narrower still, and an agent that would
// reach more than its caller does not start.
func childEnvironment(execution tools.ExecutionContext, agent sessionfs.NativeSubagentAgent) (*tools.Environment, error) {
	if agent.Sandbox == nil {
		return execution.Environment, nil
	}
	if execution.Environment == nil {
		return &tools.Environment{Sandbox: agent.Sandbox}, nil
	}
	narrowed, err := sessionfs.NarrowSandbox(execution.Environment.Sandbox, agent.Sandbox, nil, nil)
	if err != nil {
		return nil, err
	}
	return &tools.Environment{Sandbox: narrowed}, nil
}

func (s *subagentTool) startRun(ctx context.Context, callID, task string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	return s.startRunFrom(ctx, callID, task, arguments, execution, resumeStart{})
}

// startRunFrom starts a run; a resume passes the run it continues in from.
func (s *subagentTool) startRunFrom(ctx context.Context, callID, task string, arguments map[string]any, execution tools.ExecutionContext, from resumeStart) (tools.Result, error) {
	if !s.normalizeAndValidateTags(arguments) {
		return tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_tags", "Sub-agent tags must be a string array within the configured limits"), nil
	}
	tags, validTags := s.effectiveTags(arguments, from.tags)
	if !validTags {
		return tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "invalid_tags", "Sub-agent tags must be a string array within the configured limits"), nil
	}
	if from.from != "" {
		arguments = withAgent(arguments, from.agent)
	}
	agent, problem := s.selectAgent(arguments)
	if problem != "" {
		res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "unknown_agent", problem,
			tools.Information{Key: "available", Value: s.agentNames()})
		if names := s.agentNameList(); len(names) > 0 {
			res.Fix = map[string]any{"one_of": boundedChoices(names, 20)}
		} else {
			res.Msg = problem
		}
		return res, nil
	}
	// Taken before a sandbox choice changes the agent: the key names the servers the agent's
	// tools were listed from.
	runMCP := s.runMCPFor(agent)
	if agent.config, problem = withCallModel(agent.config, arguments, s.settings.ProfileModels); problem != "" {
		return modelUnavailable(callID, problem, s.settings.ProfileModels), nil
	}
	sandboxName, _ := arguments["sandbox"].(string)
	if sandboxName == "" {
		// A resume that names no sandbox runs in the one its source ran in (D22).
		sandboxName = from.sandbox
	}
	agent, sandboxRefused := s.chooseSandbox(agent, sandboxName)
	if sandboxRefused == nil && from.from != "" && sandboxName != "" && agent.config.Isolated() != from.isolated {
		sandboxRefused = &sandboxProblem{message: fmt.Sprintf("Sandbox %s changes whether the run works in a git worktree of its own, unlike run %s it resumes", sandboxName, from.from), widens: "isolation.mode"}
	}
	if sandboxRefused != nil {
		if from.from != "" && sandboxName == from.sandbox {
			sandboxRefused.message = fmt.Sprintf("Run %s ran in sandbox %s, which cannot be used now: %s", from.from, sandboxName, sandboxRefused.message)
		}
		return sandboxUnavailableResult(sandboxRefused, s.settings.SandboxChoices), nil
	}
	if s.launcher == nil {
		msg := "Sub-agent runs are not available in this session"
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", msg)
		res.Msg = msg
		return res, nil
	}
	// A child at the deepest level gets no subagent tool: a call to it could only be refused.
	catalog, childCatalog := s.catalogsFor(agent, sandboxName, s.depthExceeded(execution.RunDepth()+1))
	if catalog == nil {
		msg := fmt.Sprintf("The MCP tools of agent %s were not loaded", agent.config.Name)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", msg)
		res.Msg = msg
		return res, nil
	}
	// What any run above the child denies is its ceiling (U3), as a sandbox is: the child's catalog
	// loses those tools for this call only, the agent's cached ones stay whole, and one no entry
	// narrows is the very catalog it had. The fingerprint (catalog) stays the agent definition's: a
	// caller's ceiling is inherited, like its model, so a resume from another caller does not report
	// a changed definition.
	childCatalog, narrowErr := childCatalog.WithoutDenied(execution.Deny)
	if narrowErr != nil {
		msg := "The agent's tools could not be narrowed by this run's tools.deny: " + narrowErr.Error()
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", msg)
		res.Msg = msg
		return res, nil
	}
	// An agent that may nest is a writer when it can start one (nestsWriter): the checkpoint and the
	// ordered slot of this call are the only ones its grandchild's writes have, and a handle would
	// outlive them (background stays false for it, so it runs to its end inside this call).
	nestsWriter := s.nestsWriter(agent)
	changes := agent.changesFiles() || nestsWriter
	// A run in a worktree of its own changes no file of the session, so it is scheduled
	// like a read-only run: it may be a handle and needs no background writer place. With
	// MCP tools it is a writer all the same (changesWorkspace, D10), although its stdio
	// servers start in the worktree.
	touches := agent.changesWorkspace() || nestsWriter
	depth := execution.AgentDepth
	if s.depthExceeded(execution.RunDepth()) {
		return depthExceededError(callID), nil
	}
	parentRun := execution.Run
	inheritedDeny := slices.Clone(execution.Deny)
	childExecution := childExecutionContext(execution, agent.config)
	// A sub-agent is a new run with its own rounds, so it never keeps its caller's Round or Run.
	childExecution.Round = nil
	childExecution.Run = childSubagentRunInfo(parentRun, agent.config, inheritedDeny)
	// The child hands its own runs this ceiling with its agent's deny added (the session's deny is
	// part of that already).
	childExecution.Deny = tools.JoinDeny(execution.Deny, agent.filter.Deny)
	// The child's own tools are its catalog, not its caller's: a tool_smith script of the child
	// reaches only what the child may call itself.
	childExecution.RunTools = func(definition tools.Definition) bool { return childCatalog.Has(definition.Name) }
	environment, err := childEnvironment(execution, agent.config)
	if err != nil && sandboxName != "" {
		return sandboxUnavailableResult(widensProblem(sandboxName, err), s.settings.SandboxChoices), nil
	}
	if err != nil {
		res := tools.ExecutionErrorResult(callID, tools.StatusForbidden, "sandbox_widens", "The agent's sandbox reaches more than this run's, so it cannot start here: "+err.Error(),
			tools.Information{Key: "agent", Value: agent.config.Name})
		res.Msg = err.Error()
		return res, nil
	}
	childExecution.Environment = environment
	// A writer becomes a handle only when it is allowed to (background_writers) and its
	// session has a place left; otherwise it runs to its end inside this call, where the
	// checkpoint belongs.
	background, note := false, ""
	if externalObserver(ctx) == nil && touches && agent.background && s.async != nil && execution.SessionKey != "" && depth == 0 {
		if background = s.manager.reserveWriter(execution.SessionKey, int(s.settings.MaxBackgroundWriters)); !background {
			note = fmt.Sprintf("Not handed off: the session already has %d background writer(s) going (tools.native.subagent.max_background_writers), so this call ran to its end", s.settings.MaxBackgroundWriters)
		}
	}
	// A run started inside a child belongs to that child's run: its handle is the child's
	// own, and exists only when the child has the async tool to collect it.
	asyncOwner, canHandle := handleOwner(execution)
	var handle *subagentAsyncHandle
	observe := externalObserver(ctx)
	if observe == nil && s.async != nil && (!touches || background) && canHandle {
		handle = newSubagentAsyncHandle(s.async, asyncOwner, agent.config.Name, subagentTaskPreview(task), RunLineageOf(ctx), tags)
	}
	// The question channel is the caller's only while the call is open: a run that outlives it
	// (a handle, a background writer) fails a question closed instead of asking nobody.
	callOpen := &atomic.Bool{}
	callOpen.Store(true)
	defer callOpen.Store(false)
	if handle != nil || background {
		childExecution.RequestInteraction = closedChannelGuard(childExecution.RequestInteraction, callOpen)
	}
	config, err := subagentFingerprint(agent.config, catalog)
	if err != nil {
		msg := "The agent definition could not be fingerprinted: " + err.Error()
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_unavailable", msg)
		res.Msg = msg
		return res, nil
	}
	run, err := s.manager.start(subagentStart{
		config:         config,
		tags:           tags,
		resumedFrom:    from.from,
		sandbox:        sandboxName,
		caller:         remoteCallerOf(ctx),
		resumedConfig:  from.config,
		seed:           from.seed,
		async:          handle,
		external:       observe != nil,
		asyncHost:      s.async,
		childAsync:     agent.keepsNativeTool(asyncToolID, execution.Deny),
		launcher:       s.launcher,
		owner:          execution.SessionKey,
		handleOwner:    asyncOwner,
		admission:      s.admissionFor(execution),
		parentID:       execution.ProcessOwner,
		lineage:        RunLineageOf(ctx),
		changes:        changes,
		worktree:       s.worktreeStart(agent.config, from),
		runMCP:         runMCP,
		note:           note,
		configNote:     configNoteFor(from, config),
		writerReserved: background,
		request: SubagentRequest{
			Agent:     agent.config,
			Task:      task,
			CallID:    callID,
			Tools:     childCatalog,
			Execution: childExecution,
			// Values only: a background child outlives the call that started it.
			CallerValues: context.WithoutCancel(ctx),
			Caller:       subagentCaller(ctx, execution, arguments, sandboxName),
		},
		changedMax: int(s.settings.ChangedFilesMax),
		keep:       int(s.settings.KeepFinished),
		resultMax:  s.settings.ResultMaxBytes,
	})
	if err != nil {
		if background {
			s.manager.releaseWriter(execution.SessionKey)
		}
		code := "subagent_unavailable"
		var retry bool
		var msg string
		switch {
		case errors.Is(err, errSubagentQueueFull), errors.Is(err, errSubagentNoSlot):
			code = "subagent_busy"
			retry = true
		case errors.Is(err, errSubagentDepth):
			code = "subagent_depth_exceeded"
		case errors.Is(err, errSubagentRunLimit):
			code = "subagent_limit_reached"
			retry = true
			msg = err.Error()
		}
		if errors.Is(err, asyncmgr.ErrCapacity) {
			code = "async_capacity_reached"
			retry = true
			msg = ""
		} else if code == "subagent_unavailable" {
			msg = err.Error()
		}
		res := tools.ExecutionErrorResult(callID, tools.StatusError, code, err.Error())
		res.Retry = retry
		res.Msg = msg
		return res, nil
	}
	if observe != nil {
		observe(&ExternalRun{run: run})
	}
	// A run without a handle (a writer, or a session without the async tool) has nobody to
	// collect it later: the checkpoint belongs to this call, which waits
	// for its end whatever wait_ms says, and cancelling the call cancels the run. The
	// agent's timeout_ms bounds the run only from the moment it holds a slot
	// (SubagentManager.execute): a top-level run that queued waits for its slot with no time
	// limit, ended only by a stop or the call's cancel. A handle outlives the call: the call's
	// end stops the wait, never the run.
	wait := -time.Millisecond
	if handle != nil {
		wait = s.blockFor(arguments, execution)
	}
	return s.await(ctx, callID, run, wait, handle == nil)
}

// errChildChannelClosed is what a question of a child that outlived its call is answered with.
var errChildChannelClosed = errors.New("the user cannot be asked: this sub-agent outlived the call that started it, so nobody is waiting to answer; decide without asking, or end the run with what is known")

// closedChannelGuard is the question channel of a child whose run may outlive the call that
// started it. While the call is open it is the caller's channel (or, when the caller has none, the
// no-channel answer, so the tool applies its headless fallback exactly as for the caller itself);
// once the call has returned, a question fails with an error and is never auto-accepted: an
// unattended background run must not accept a draft nobody saw.
func closedChannelGuard(inner tools.InteractionHandler, open *atomic.Bool) tools.InteractionHandler {
	return func(ctx context.Context, identity tools.InteractionIdentity, question tools.InteractionQuestion) (tools.InteractionAnswer, error) {
		switch {
		case !open.Load():
			return tools.InteractionAnswer{}, errChildChannelClosed
		case inner == nil:
			return tools.InteractionAnswer{}, tools.ErrNoInteractionChannel
		}
		return inner(ctx, identity, question)
	}
}

// worktreeStart is the worktree of a run of agent, or nil for an agent without isolation
// worktree. A resume starts from the branch of the run it continues, when that run
// changed something.
func (s *subagentTool) worktreeStart(agent sessionfs.NativeSubagentAgent, from resumeStart) *subagentWorktreeStart {
	if !agent.Isolated() {
		return nil
	}
	options := worktreeOptions(s.settings.Worktree)
	if agent.IsolationBase == sessionfs.SandboxIsolationBaseWorking {
		options.Base = worktree.BaseWorking
	}
	return &subagentWorktreeStart{options: options, from: from.branch, materialize: agent.IsolationMaterialize, share: agent.IsolationShare}
}

// depthExceeded reports whether a call at depth (its RunDepth) may not start a sub-agent, local
// or remote.
func (s *subagentTool) depthExceeded(depth int) bool {
	return depthExceeds(depth, int(s.settings.MaxDepth))
}

func depthExceededError(callID string) tools.Result {
	return tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_depth_exceeded",
		"A sub-agent cannot start another one from this depth (tools.native.subagent.max_depth)")
}

// subagentCaller is the CallerContext of a subagent call (phase R1): the run scope of the call,
// the remote caller the remote API marked, the model the call named, and the sandbox the run
// starts in (the one the call named, or for a resume the source's, as subagentStart.sandbox).
func subagentCaller(ctx context.Context, execution tools.ExecutionContext, arguments map[string]any, sandboxName string) tools.CallerContext {
	caller := execution.Caller()
	caller.RemoteCaller = remoteCallerOf(ctx)
	caller.ModelChoice, _ = arguments["model"].(string)
	caller.SandboxChoice = sandboxName
	return caller
}

// handleOwner is the owner under which a call registers a handle of the async manager and
// whether it may: the session in the session's own run, the run's id inside a child, and
// there only when the child has the async tool (ProcessAsync).
func handleOwner(execution tools.ExecutionContext) (string, bool) {
	if execution.ProcessOwner != "" {
		return execution.ProcessOwner, execution.ProcessAsync
	}
	return execution.SessionKey, execution.SessionKey != ""
}

// blockFor is the block the call asked for, or the tool's default_block_ms, within the async
// policy cap.
func (s *subagentTool) blockFor(arguments map[string]any, execution tools.ExecutionContext) time.Duration {
	if s.async == nil {
		return 0
	}
	return agentBlock(s.async.Config(), arguments, s.settings.DefaultBlockMs, execution.BatchWaiting)
}

// waitArgument is the wait a start call asked for: wait_ms, or for a call that was not
// normalized (I3 folds block_ms into wait_ms) block_ms. Nil when neither is a safe integer.
func waitArgument(arguments map[string]any) *int64 {
	key := "wait_ms"
	if _, has := arguments[key]; !has {
		key = "block_ms"
	}
	if value, ok := safeInteger(arguments[key]); ok {
		return &value
	}
	return nil
}

// agentBlock is the block of a subagent or profile_message call: the call's wait_ms (an
// explicit positive one is raised to min_block_ms), else the tool's own default (zero: the
// async default_block_ms, never floored), clamped to max_block_ms. A call that other calls of
// its response wait behind (batchWaiting) and that names no wait_ms takes the async
// default_block_ms instead of the tool's own, so the long default does not delay them.
func agentBlock(config asyncmgr.Config, arguments map[string]any, toolDefault int64, batchWaiting bool) time.Duration {
	if value := waitArgument(arguments); value != nil {
		return config.BlockDuration(value)
	}
	if toolDefault > 0 && !batchWaiting {
		config.DefaultBlockMs = toolDefault
	}
	return config.BlockDuration(nil)
}

// await waits for a run to end, for at most wait (a negative wait has no limit), and
// renders where it stands. When ownsRun is set and ctx ends first, the run is cancelled
// and awaited, so the child has stopped when the call returns.
func (s *subagentTool) await(ctx context.Context, callID string, run *subagentRun, wait time.Duration, ownsRun bool) (tools.Result, error) {
	var expired <-chan time.Time
	if wait >= 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		expired = timer.C
	}
	cancelled := func() (tools.Result, error) {
		if ownsRun {
			s.manager.stop(run)
			<-run.done
		}
		return tools.Result{}, ctx.Err()
	}
	select {
	case <-run.done:
	case <-expired:
	case <-ctx.Done():
		return cancelled()
	}
	view := run.view()
	var latestText string
	if run.async != nil && (view.state == subagentRunQueued || view.state == subagentRunRunning) {
		latestText = s.async.latestText(run.handleOwner, run.id)
		// The latest block leaves the transcript path to the transcript item. The folder is set
		// once and never cleared, so a view taken after the block names it whenever the block saw it.
		view = run.view()
	}
	if run.async != nil && view.state != subagentRunQueued && view.state != subagentRunRunning {
		run.async.markRead(run.id)
	}
	return s.renderRun(callID, view, latestText), nil
}

// partialInformation adds what a cut-off run left behind to a result: a flag that the
// text is incomplete, and the child's transcript, where its tool results are.
func partialInformation(information []tools.Information, run subagentRunView) []tools.Information {
	information = append(information, changedInformation(run)...)
	if strings.TrimSpace(run.result.Text) != "" {
		information = append(information, tools.Information{Key: "partial", Value: true})
		if run.cut {
			information = append(information, tools.Information{Key: "truncated", Value: true})
		}
	}
	return withTranscript(information, run)
}

// withTranscript adds the full path of the child's messages.jsonl once the child has one.
func withTranscript(information []tools.Information, run subagentRunView, after ...tools.Information) []tools.Information {
	if transcript := subagentRunTranscript(run); transcript != "" {
		information = append(information, tools.Information{Key: "transcript", Value: transcript})
	}
	if run.resumedFrom != "" {
		information = append(information, tools.Information{Key: "resumed_from", Value: run.resumedFrom})
	}
	if run.sandbox != "" {
		information = append(information, tools.Information{Key: "sandbox", Value: run.sandbox})
	}
	if tags := subagentRunTags(run); tags != nil {
		information = append(information, tools.Information{Key: "tags", Value: tags})
	}
	return append(information, after...)
}

// partialContent is the last text the child wrote before it was cut off, or nil when
// it wrote none. It is not an answer: the child did not finish.
func partialContent(run subagentRunView) *tools.Content {
	text := strings.TrimSpace(run.result.Text)
	if text == "" {
		return nil
	}
	return &tools.Content{Encoding: "utf8", Text: text}
}

// changesNote is added to the result of a child that can change files and did not
// finish: what it did to the files is not rolled back, and its answer is not there to
// say how far it got.
func changesNote(run subagentRunView) string {
	if !run.changes {
		return ""
	}
	if run.isolated {
		return ". It worked in a git worktree of its own: what it changed is on the branch below, and the session's files are unchanged"
	}
	return ". It can change files, so some changes may already be made: check them before starting it again"
}

// backgroundWriterNote is added to the running result of a writer: it keeps changing files
// after the turn ends, and the checkpoint of this turn does not cover that.
func backgroundWriterNote(run subagentRunView) string {
	if !run.changes || run.isolated {
		return ""
	}
	return ". It can change files and goes on after this turn ends: do not edit the paths it works on until it ends, and what it changes after this turn is not in this turn's checkpoint"
}

func stopReasonNote(run subagentRunView) string {
	if run.reason == "" {
		return ""
	}
	return ": " + run.reason
}

func (s *subagentTool) renderRun(callID string, run subagentRunView, latestText string) tools.Result {
	switch run.state {
	case subagentRunQueued, subagentRunRunning:
		var latest []tools.Information
		if latestText != "" {
			latest = []tools.Information{{Key: "latest", Value: latestText}}
		}
		v1 := tools.ResultOptions{
			ID:     callID,
			Status: tools.StatusOK,
			Summary: fmt.Sprintf("Agent %s is still %s (run %s). Do not start the task again: use the async tool with id %s to wait for the answer (action wait), look at it (status) or cancel it (stop)%s",
				run.agent, run.state, run.id, run.id, backgroundWriterNote(run)),
			Information: withTranscript([]tools.Information{
				{Key: "run", Value: run.id},
				{Key: "state", Value: run.state},
				{Key: "elapsed_ms", Value: run.elapsed.Milliseconds()},
				{Key: "limit_ms", Value: run.timeoutMS},
			}, run, latest...),
		}
		head := []tools.Information{{Key: "run", Value: run.id}}
		if run.state == subagentRunQueued {
			head = append(head, tools.Information{Key: "state", Value: subagentRunQueued})
		}
		if wt := worktreeHead(run.worktree); wt != nil {
			head = append(head, tools.Information{Key: "worktree", Value: wt})
		}
		if run.resumedFrom != "" {
			head = append(head, tools.Information{Key: "resumed_from", Value: run.resumedFrom})
		}
		return tools.Result{
			Head: head,
			Body: latestText,
			Meta: withSubagentRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: run.state, MS: run.elapsed.Milliseconds()}, run, v1.Summary, false),
			V1:   &v1,
		}
	case subagentRunStopped:
		information := []tools.Information{{Key: "rounds", Value: run.result.Rounds}, {Key: "tokens", Value: run.result.Tokens}}
		v1 := tools.ResultOptions{
			ID:          callID,
			Status:      tools.StatusOK,
			Summary:     fmt.Sprintf("Agent %s was stopped (run %s)%s%s", run.agent, run.id, stopReasonNote(run), changesNote(run)),
			Information: partialInformation(information, run),
			Content:     partialContent(run),
		}
		text := strings.TrimSpace(run.result.Text)
		head := append([]tools.Information{{Key: "run", Value: run.id}, {Key: "state", Value: subagentRunStopped}}, subagentRunOutcomeHead(run)...)
		if text != "" && run.cut {
			head = append(head, tools.Information{Key: "cut", Value: true})
		}
		return tools.Result{
			Head: head,
			Body: text,
			Meta: withSubagentRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: subagentRunStopped}, run, v1.Summary, text != "" && run.cut),
			V1:   &v1,
		}
	case subagentRunTimedOut:
		information := []tools.Information{
			{Key: "error_type", Value: "execution"},
			{Key: "error_code", Value: "subagent_timeout"},
			{Key: "run", Value: run.id},
			{Key: "agent", Value: run.agent},
			{Key: "rounds", Value: run.result.Rounds},
			{Key: "tokens", Value: run.result.Tokens},
		}
		v1 := tools.ResultOptions{
			ID:          callID,
			Status:      tools.StatusError,
			Summary:     fmt.Sprintf("Agent %s did not finish within %d ms%s", run.agent, run.timeoutMS, changesNote(run)),
			Information: partialInformation(information, run),
			Content:     partialContent(run),
		}
		text := strings.TrimSpace(run.result.Text)
		head := append([]tools.Information{{Key: "run", Value: run.id}}, subagentRunOutcomeHead(run)...)
		if text != "" && run.cut {
			head = append(head, tools.Information{Key: "cut", Value: true})
		}
		return tools.Result{
			Error: "subagent_timeout",
			Retry: true,
			Head:  head,
			Body:  text,
			Meta:  withSubagentRunMeta(tools.ToolMeta{V: 1, OK: false, Code: "subagent_timeout", Status: tools.StatusError, State: subagentRunTimedOut}, run, v1.Summary, text != "" && run.cut),
			V1:    &v1,
		}
	case subagentRunLost:
		information := []tools.Information{
			{Key: "error_type", Value: "execution"},
			{Key: "error_code", Value: "subagent_lost"},
			{Key: "run", Value: run.id},
			{Key: "agent", Value: run.agent},
			{Key: "rounds", Value: run.result.Rounds},
			{Key: "tokens", Value: run.result.Tokens},
		}
		v1 := tools.ResultOptions{
			ID:     callID,
			Status: tools.StatusError,
			Summary: fmt.Sprintf("Agent %s was lost: the server stopped while it was going (run %s). The child did not survive. Start the task again only if the partial work below is not enough%s",
				run.agent, run.id, changesNote(run)),
			Information: partialInformation(information, run),
			Content:     partialContent(run),
		}
		text := strings.TrimSpace(run.result.Text)
		head := append([]tools.Information{{Key: "run", Value: run.id}}, subagentRunOutcomeHead(run)...)
		if text != "" && run.cut {
			head = append(head, tools.Information{Key: "cut", Value: true})
		}
		return tools.Result{
			Error: "subagent_lost",
			Head:  head,
			Body:  text,
			Meta:  withSubagentRunMeta(tools.ToolMeta{V: 1, OK: false, Code: "subagent_lost", Status: tools.StatusError, State: subagentRunLost}, run, v1.Summary, text != "" && run.cut),
			V1:    &v1,
		}
	case subagentRunFailed:
		reason := boundedReason(run.reason)
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_failed",
			fmt.Sprintf("Agent %s failed: %s%s", run.agent, reason, changesNote(run)),
			withTranscript(append([]tools.Information{{Key: "agent", Value: run.agent}}, changedInformation(run)...), run)...)
		res.Msg = reason
		res.Head = append([]tools.Information{{Key: "run", Value: run.id}}, subagentRunOutcomeHead(run)...)
		res.Meta.State = subagentRunFailed
		res.Meta = withSubagentRunMeta(res.Meta, run, res.V1.Summary, false)
		return res
	}
	text := strings.TrimSpace(run.result.Text)
	if text == "" {
		res := tools.ExecutionErrorResult(callID, tools.StatusError, "subagent_empty_result",
			fmt.Sprintf("Agent %s finished without an answer", run.agent),
			withTranscript(append([]tools.Information{
				{Key: "agent", Value: run.agent},
				{Key: "rounds", Value: run.result.Rounds},
				{Key: "tokens", Value: run.result.Tokens},
			}, changedInformation(run)...), run)...)
		res.Head = append([]tools.Information{{Key: "run", Value: run.id}}, subagentRunOutcomeHead(run)...)
		res.Meta.State = subagentRunDone
		res.Meta = withSubagentRunMeta(res.Meta, run, res.V1.Summary, false)
		return res
	}
	// The manager cut the answer to the limit when the run ended; this only reports it.
	information := []tools.Information{
		{Key: "agent", Value: run.agent},
		{Key: "rounds", Value: run.result.Rounds},
		{Key: "tokens", Value: run.result.Tokens},
	}
	if run.cut {
		information = append(information, tools.Information{Key: "truncated", Value: true})
	}
	information = withTranscript(append(information, changedInformation(run)...), run)
	v1 := tools.ResultOptions{
		ID:          callID,
		Status:      tools.StatusOK,
		Summary:     fmt.Sprintf("Agent %s finished", run.agent),
		Information: information,
		Content:     &tools.Content{Encoding: "utf8", Text: text},
	}
	head := append([]tools.Information{{Key: "run", Value: run.id}}, subagentRunOutcomeHead(run)...)
	if run.cut {
		head = append(head, tools.Information{Key: "cut", Value: true})
	}
	return tools.Result{
		Head: head,
		Body: text,
		Meta: withSubagentRunMeta(tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: subagentRunDone}, run, v1.Summary, run.cut),
		V1:   &v1,
	}
}

// withSubagentRunMeta adds the UI-only facts of a run to meta: its agent, the child's
// transcript once it has one, its tags, the one-line summary, and whether the shown text was cut.
func withSubagentRunMeta(meta tools.ToolMeta, run subagentRunView, summary string, truncated bool) tools.ToolMeta {
	meta.Agent = run.agent
	meta.Transcript = subagentRunTranscript(run)
	meta.Tags = subagentRunTags(run)
	meta.Summary = summary
	meta.Truncated = truncated
	return meta
}

// subagentRunTranscript is the full path of the child's messages.jsonl, or "" before it has one.
func subagentRunTranscript(run subagentRunView) string {
	if run.dir == "" {
		return ""
	}
	return filepath.Join(run.dir, "messages.jsonl")
}

// subagentRunTags is a copy of the run's tags, or nil without any.
func subagentRunTags(run subagentRunView) []string {
	if len(run.tags) == 0 {
		return nil
	}
	return append([]string(nil), run.tags...)
}

// childSubagentRunInfo builds the child run's initial RunInfo before SubagentManager.start
// assigns the run ID, depth and RunDir accessor. It never shares the parent's Run pointer.
func childSubagentRunInfo(parent *tools.RunInfo, agent sessionfs.NativeSubagentAgent, inheritedDeny []string) *tools.RunInfo {
	agentCopy := agent
	info := &tools.RunInfo{
		Subagent: &tools.SubagentRunInfo{
			Name:          agent.Name,
			Source:        agent.SourcePath,
			ParentRunDir:  parentRunDir(parent),
			Agent:         &agentCopy,
			AllowTools:    agentAllowTools(agent),
			DenyTools:     slices.Clone(agent.DenyTools),
			InheritedDeny: inheritedDeny,
		},
	}
	if parent != nil {
		info.Layout = parent.Layout
		info.SessionName = parent.SessionName
		info.ProfileKey = parent.ProfileKey
		if agent.ModelPath == "" {
			info.Model.Alias = parent.Model.Alias
		}
	}
	return info
}

func parentRunDir(parent *tools.RunInfo) string {
	if parent == nil {
		return ""
	}
	if parent.Subagent != nil {
		if dir := parent.Subagent.Dir(); dir != "" {
			return dir
		}
	}
	if msg := parent.MessagesPath(); msg != "" {
		return filepath.Dir(msg)
	}
	if parent.Config != nil && parent.Config.StoragePaths.Messages != "" {
		return filepath.Dir(parent.Config.StoragePaths.Messages)
	}
	return ""
}

func agentAllowTools(agent sessionfs.NativeSubagentAgent) []string {
	if agent.ToolsUnrestricted() {
		return nil
	}
	if len(agent.Tools) == 0 {
		return []string{}
	}
	return slices.Clone(agent.Tools)
}
