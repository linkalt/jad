package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"jad/backend-go/internal/checkpoint"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	mcpclient "jad/backend-go/internal/tools/mcp"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// boundRunner is a session resolved from its settings. Its model, tools and
// credential are prepared inside Run, once the user input is durable.
type boundRunner struct {
	resolver       *Resolver
	shared         *sharedSession
	config         sessionfs.SessionConfig
	reference      string
	layout         *sessionfs.Layout
	requestedModel string
	taskStore      *native.TaskStore
	recordsStore   *native.RecordsStore
	// delegation is set for a run a profile_message started (targetRunner); nil for a
	// user's run.
	delegation *profileDelegation
}

// hold leases the transcript store cached for the session now and points r at it for
// the rest of the operation. The store the runner was resolved with may have been
// dropped as idle since (CatalogConfig.StoreIdle), and only the cached store may write
// the transcript. A runner without a resolver (a test) keeps the store it was given.
func (r *boundRunner) hold() (func(), error) {
	if r.resolver == nil {
		return noRelease, nil
	}
	shared, release, err := r.resolver.sharedStore(r.config)
	if err != nil {
		return noRelease, err
	}
	r.shared = shared
	return release, nil
}

func (r boundRunner) Run(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
	release, err := r.hold()
	if err != nil {
		return session.RunResult{}, err
	}
	defer release()
	if err := r.shared.runMu.LockCtx(ctx); err != nil {
		return session.RunResult{}, err
	}
	defer r.shared.runMu.Unlock()
	if err := ctx.Err(); err != nil {
		return session.RunResult{}, err
	}
	if r.config.MaxRunDurationMS <= 0 {
		return r.runLocked(ctx, input, options)
	}
	// The limit counts from here: a run waiting for the lock behind another has not
	// started. When it ends the run, the run fails with a message naming the limit.
	limit := time.Duration(r.config.MaxRunDurationMS) * time.Millisecond
	limitErr := &session.RunDurationLimitError{Limit: limit}
	runCtx, cancel := context.WithTimeoutCause(ctx, limit, limitErr)
	defer cancel()
	result, err := r.runLocked(runCtx, input, options)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(runCtx), limitErr) {
		return result, limitErr
	}
	return result, err
}

// runLocked is a run once the session's run lock is held.
func (r boundRunner) runLocked(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
	var err error
	// The profile's own models are read once, now: every model load of this run and of what it
	// starts uses this copy, so an edit made while it runs applies from the next run (3c.2b).
	r.config = r.config.PinOwnModels()
	// Listing and reading a session never create its transcript directory; the first
	// write of a run does, before the input is appended to the transcript.
	if err := os.MkdirAll(filepath.Dir(r.config.MessagesPath), 0o755); err != nil {
		return session.RunResult{}, fmt.Errorf("create transcript directory: %w", err)
	}
	nextSessionTurn := func() (int64, error) {
		index, err := scanTranscriptIndex(r.shared, r.config)
		if err != nil {
			return 0, fmt.Errorf("read prior usage: %w", err)
		}
		if index.usage.TurnCount >= maxSafeUsageInteger {
			return 0, errors.New("session turn counter is exhausted")
		}
		return index.usage.TurnCount + 1, nil
	}
	// Once the run lock is held, the user input is stored before the run can fail on the
	// model it names, an unreachable tool server or a missing credential: the message is not
	// lost, and the next run repairs and continues from it. (The model file itself is read
	// just before the input is stored, below; a failed read is only reported after the input
	// is stored and accepted.) A run that gives up while waiting for the lock stores nothing.
	// The prompt_submit commands run first: one that blocks leaves nothing stored.
	if options.ExecutePlan {
		if input, err = executePlanInput(input, r.config.PlanMode); err != nil {
			return session.RunResult{}, err
		}
	}
	// A spent budget refuses the run before prompt_submit runs and before the input is
	// stored, so nothing is left to repair.
	budget := r.resolver.sessionBudget(r.config)
	if err := budget.Check(time.Now()); err != nil {
		return session.RunResult{}, err
	}
	if input, err = r.sessionStartInput(ctx, input, options.TurnID, nextSessionTurn, options.OnHookReport); err != nil {
		return session.RunResult{}, err
	}
	if input, err = r.promptSubmitInput(ctx, input, options.TurnID, options.OnHookReport); err != nil {
		return session.RunResult{}, err
	}
	// The run records with its own profile's persistence.meta, never the store's or another
	// caller's: the same choice goes to the input here and, through options.Metadata, to the
	// steering and stop-hook messages the run stores later. The input gets the settings this
	// request asked for, known without preparing the run, and its own UI hint (the request's turn
	// ID, token and kind); the session runner gives the continuations theirs.
	preferences := metadataPreferences(r.config.Persistence.Meta)
	options.Metadata = &preferences
	requested := transcript.InputMeta{
		Settings: requestedSettings(r.config, r.requestedModel, options.Plan),
		UI:       session.InitiatingUI(options.TurnID, options.ClientMessageID, options.ExecutePlan),
	}
	// The model file is read once, here: the input records the primary selection this load
	// locks (the first visible user record carries it, whole or not at all), and the run is
	// prepared and dispatched with this same value, so an edit to a shared model file made
	// while the input is accepted cannot make the record and the request disagree. A failed load
	// is not returned yet: the input is stored with the settings the request asked for and
	// accepted first, and the error then ends the run where preparation failed before. A load
	// that succeeds locks the selection even if the tools, the credential or the pricing fail
	// later. r.config stays the unloaded configuration for what runs before the load is used.
	loaded, loadErr := r.config.WithModel()
	var lockOffer *transcript.SettingsMeta
	if loadErr == nil {
		lockOffer = preparedSettings(requested.Settings, loaded)
	}
	persisted, err := session.PersistInitiatingInputWithMeta(r.shared.store, input, nextSessionTurn, newImageStore(r.config.ImageStore), preferences, requested, lockOffer)
	if err != nil {
		return session.RunResult{}, err
	}
	if options.OnInputAccepted != nil {
		options.OnInputAccepted(*persisted)
	}
	// A run whose caller's narrowing moved where the stdio MCP servers start holds the manager of
	// that narrowing until the run and what it left going under its lineage key ended
	// (mcpScopeHold); a run that ends before it has a key releases it at once. Registered first,
	// so it runs after every other deferred end of the run (the worktree, the sweep, the stops).
	mcpHold, err := r.resolver.holdMCPScope(r.config, r.mcpScope())
	if err != nil {
		return session.RunResult{}, err
	}
	var lineageKey string
	defer func() { r.resolver.releaseMCPScopeAfter(mcpHold, lineageKey) }()
	if loadErr != nil {
		return session.RunResult{}, loadErr
	}
	prepared, err := r.resolver.prepareRun(ctx, r.shared, loaded, mcpHold)
	if err != nil {
		return session.RunResult{}, err
	}
	// From here on the configuration includes the model.
	r.config = prepared.config
	r.taskStore, r.recordsStore = prepared.taskStore, prepared.recordsStore
	options.ToolExecution.Run = buildProfileRunInfo(r.config, r.layout, r.requestedModel)
	if options.OnModelSelected != nil {
		model := options.ToolExecution.Run.Model
		options.OnModelSelected(session.ModelSelection{
			File: model.File, Effort: model.Effort, Own: r.config.OwnModel(model.File),
		})
	}
	options.ToolExecution.Round = nil
	options.PersistedInput = persisted
	options.ToolCatalog = prepared.toolCatalog
	if options.Plan {
		if options.ToolCatalog, err = options.ToolCatalog.PlanMode(r.config.PlanMode.AllowTools); err != nil {
			return session.RunResult{}, fmt.Errorf("prepare the plan-mode tools: %w", err)
		}
		options.PlanPrompt = planModePrompt(r.config.PlanMode)
	}
	if note := r.resourceChangesNote(mcpHold); note.Text != "" {
		options.Notes = append(options.Notes, note)
	}
	if options.Tools != nil {
		if options.ToolCatalog, err = options.ToolCatalog.Only(options.Tools); err != nil {
			return session.RunResult{}, fmt.Errorf("narrow the run's tools: %w", err)
		}
	}
	// A profile_message run is narrowed by its caller's deny (U3) for this run only: its catalog
	// loses what the caller's chain denies, and every run it starts gets that with its own deny.
	inherited := r.inheritedDeny()
	if options.ToolCatalog, err = options.ToolCatalog.WithoutDenied(inherited); err != nil {
		return session.RunResult{}, fmt.Errorf("narrow the run's tools by its caller's tools.deny: %w", err)
	}
	options.ToolExecution.Deny = tools.JoinDeny(inherited, r.config.ProfileTools.Deny)
	// The run's tools and hooks hide the key variables of the models that may answer it (T-009);
	// set on every run, so none inherits another run's, beside its caller's for a profile_message
	// run (profileDelegation.modelKeys). A sub-agent run adds its own (runEphemeral).
	options.ToolExecution.ModelKeyEnvs = tools.JoinDeny(r.inheritedModelKeys(), runModelKeys(r.config))
	// The run's own tools are what the request named, if it named any; a tool_smith script reaches no
	// other. Set on every run, so none inherits a caller's.
	options.ToolExecution.RunTools = nil
	if entries := options.Tools; entries != nil {
		options.ToolExecution.RunTools = func(definition tools.Definition) bool { return tools.AnyEntryMatches(entries, definition) }
	}
	options.ImageResizer = newImageResizer(r.config.ImageResize)
	options.ImageStore = newImageStore(r.config.ImageStore)
	options.MaxToolRounds = int(r.config.MaxToolRounds)
	options.MaxRunTokens = r.config.MaxRunTokens
	options.MaxRunCostUSD = r.config.MaxRunCostUSD
	options.Budget = budget
	options.MaxParallelToolCalls = int(r.config.MaxParallelToolCalls)
	options.ToolCallScheduling = r.config.ToolCallScheduling
	options.LeafBudget = r.resolver.leafBudget
	if r.config.Checkpoint.Enabled {
		options.Checkpoint = checkpoint.ForSession(r.config, r.resolver.logger)
	}
	options.ToolExecution.WorkspaceRoot = r.config.WorkingDir
	options.ToolExecution.SessionDir = r.config.StateDir
	options.ToolExecution.WorkspaceDir = r.config.WorkspaceDir
	options.ToolExecution.ProfileStateDir = r.config.ProfileStateDir
	options.ToolExecution.SessionKey = sessionKey(r.reference, r.config.Profile)
	options.ToolExecution.Environment = runEnvironment(r.config)
	if r.delegation != nil && r.delegation.isolation.Mode == sessionfs.SandboxIsolationWorktree {
		// A delegated run of a profile with isolation worktree works in a git worktree of its
		// own (docs/isolation-sandbox-design.md §9.7). It writes no file of the session, so
		// it sets no checkpoint. The worktree is finished once the run and everything it
		// started have ended (the deferred sweep below runs first).
		opened, err := r.openDelegatedWorktree(ctx, &options)
		if err != nil {
			return session.RunResult{}, err
		}
		defer opened.close(ctx)
		if r.resolver != nil {
			// The run's MCP tools call servers started in the worktree, not the session's. A
			// server that does not start ends the run (the deferred close finishes the worktree).
			if err := opened.worktree.StartMCP(ctx, options.ToolExecution, r.resolver.runMCPLoader(r.config)); err != nil {
				return session.RunResult{}, mapSessionError(err)
			}
			// Its calls to the stdio servers now go to the worktree's, so the ones its narrowing
			// started to list its tools (a manager of this run alone, profileDelegation.mcpScope)
			// would only idle: they stop. Its streamable HTTP connections stay, they are called.
			mcpHold.stopStdioServers()
		}
	}
	options.AutomaticCompaction = &session.AutomaticCompactionSettings{
		Enabled:       r.config.Compaction.AutoEnabled,
		TriggerTokens: r.config.Compaction.TriggerTokens,
		TurnType:      r.config.Compaction.TurnType,
		KeepTurns:     r.config.Compaction.KeepTurns,
		KeepToolPairs: r.config.Compaction.KeepToolPairs,
		BackupMode:    r.config.Compaction.BackupMode,
		AppendLimit:   r.config.Compaction.AppendLimit,
		Overflow:      overflowSettings(r.config, r.resolver.logger, r.reference),
	}
	options.NextSessionTurn = nextSessionTurn
	options.CompactHistory = func(compaction transcript.CompactionOptions) (transcript.CompactionResult, error) {
		hooked := r.fireHook(ctx, r.config.Model.APIKeyEnv, native.RunEvent{Event: native.HookEventPreCompact, TurnID: options.TurnID, Trigger: native.CompactTriggerAutomatic}, options.OnHookReport)
		if hooked.BlockedBy != "" {
			// A blocked automatic compaction is skipped, and the run goes on uncompacted.
			return transcript.CompactionResult{}, nil
		}
		return r.shared.compactPreservingUsage(r.config, compaction)
	}
	options.RefreshStateContext = func(context.Context) ([]session.StateContextPrompt, error) {
		snapshot, include, err := collectStateContextSnapshot(r.config, stateContextSources{
			task: r.taskStore, records: r.recordsStore,
			subagent: r.resolver.sharedSubagentManager(r.config), owner: sessionKey(r.reference, r.config.Profile),
			async: r.resolver.sessionAsyncManager(r.config),
		}, "compaction")
		if err != nil {
			return nil, fmt.Errorf("collect state context after automatic compaction: %w", err)
		}
		if include {
			if _, err := r.shared.store.AppendStateContext(snapshot, r.config.StateContext.Role); err != nil {
				return nil, fmt.Errorf("persist state context after automatic compaction: %w", err)
			}
		}
		return r.stateContextBlocks()
	}
	options.StateContext = nil
	stateContext, err := r.currentStateContext()
	if err != nil {
		return session.RunResult{}, err
	}
	options.StateContext = stateContext
	r.fireRunHook(ctx, native.RunEvent{Event: native.HookEventRunStart, TurnID: options.TurnID}, options.OnHookReport)
	r.applyStopHooks(&options)
	r.applyNotificationHooks(ctx, &options)
	finish := r.runEndHook(ctx, options.OnHookReport)
	// The run's own lineage key: what its calls start carries it, so a stop that reached the run
	// reaches that work too, once the run starts nothing more (liveRunStops).
	lineageKey = native.NewRunLineageKey("session_run")
	stop := r.resolver.runStops.begin(r.reference, r.config.Profile, lineageKey)
	runCtx, sweepChildren := native.WithChildGroups(context.WithValue(r.withLineage(ctx, lineageKey), callerMessagesPathKey{}, r.config.MessagesPath))
	defer sweepChildren()
	defer r.resolver.endRunStop(ctx, stop)
	if r.resolver != nil && r.resolver.onToolExecution != nil {
		r.resolver.onToolExecution(options.ToolExecution)
	}
	result, err := prepared.runner.Run(runCtx, input, options)
	if r.resolver.runnerReturned != nil {
		r.resolver.runnerReturned(runCtx)
	}
	finish(result.TurnID, err)
	return result, err
}

// currentStateContext returns the stored blocks whose trigger is still configured. With
// none, the session_start trigger writes one, so the model sees the stores from the
// first run on and again after a compaction that found nothing to report. Then the
// run_start trigger writes a block if the stores differ from the latest one.
func (r boundRunner) currentStateContext() ([]session.StateContextPrompt, error) {
	settings := r.config.StateContext
	if !settings.Enabled {
		return nil, nil
	}
	entries, err := r.stateContextEntries()
	if err != nil {
		return nil, err
	}
	sources := stateContextSources{
		task: r.taskStore, records: r.recordsStore,
		subagent: r.resolver.sharedSubagentManager(r.config), owner: sessionKey(r.reference, r.config.Profile),
		async: r.resolver.sessionAsyncManager(r.config),
	}
	changed := false
	if _, configured := settings.Triggers[sessionfs.StateContextTriggerSessionStart]; configured && len(entries) == 0 {
		started, include, err := collectStateContextSnapshot(r.config, sources, sessionfs.StateContextTriggerSessionStart)
		if err != nil {
			return nil, fmt.Errorf("collect state context at session start: %w", err)
		}
		if include {
			if _, err := r.shared.store.AppendStateContext(started, settings.Role); err != nil {
				return nil, fmt.Errorf("persist state context at session start: %w", err)
			}
			changed = true
		}
	}
	if _, configured := settings.Triggers[sessionfs.StateContextTriggerRunStart]; configured {
		if changed {
			if entries, err = r.stateContextEntries(); err != nil {
				return nil, err
			}
		}
		var latest *transcript.StateContextEntry
		if len(entries) > 0 {
			latest = &entries[len(entries)-1]
		}
		snapshot, write, err := collectRunStartStateContext(r.config, sources, latest)
		if err != nil {
			return nil, fmt.Errorf("collect state context at run start: %w", err)
		}
		if write {
			if _, err := r.shared.store.AppendStateContext(snapshot, settings.Role); err != nil {
				return nil, fmt.Errorf("persist state context at run start: %w", err)
			}
			changed = true
		}
	}
	if !changed {
		return promptsFromStateContextEntries(entries), nil
	}
	return r.stateContextBlocks()
}

// stateContextEntries reads the stored blocks in write order and drops those of a trigger
// that is no longer configured.
func (r boundRunner) stateContextEntries() ([]transcript.StateContextEntry, error) {
	settings := r.config.StateContext
	if !settings.Enabled {
		return nil, nil
	}
	stored, err := r.shared.store.ReadStateContextEntries()
	if err != nil {
		return nil, fmt.Errorf("read state context: %w", err)
	}
	var entries []transcript.StateContextEntry
	for _, entry := range stored {
		if _, configured := settings.Triggers[entry.Trigger]; configured {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func (r boundRunner) stateContextBlocks() ([]session.StateContextPrompt, error) {
	entries, err := r.stateContextEntries()
	if err != nil {
		return nil, err
	}
	return promptsFromStateContextEntries(entries), nil
}

func promptsFromStateContextEntries(entries []transcript.StateContextEntry) []session.StateContextPrompt {
	var blocks []session.StateContextPrompt
	for _, entry := range entries {
		blocks = append(blocks, session.StateContextPrompt{Role: entry.Role, Text: entry.Text, After: entry.After})
	}
	return blocks
}

// ReadRunUsageSummary reads the session's usage from inside a run, where the
// run already holds runMu (it serializes against compaction and reset), so it
// must not be called from outside Run callbacks.
func (r boundRunner) ReadRunUsageSummary(ctx context.Context) (webui.UsageSummary, error) {
	var empty webui.UsageSummary
	if ctx == nil {
		return empty, errors.New("usage summary context is required")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	release, err := r.hold()
	if err != nil {
		return empty, err
	}
	defer release()
	if r.shared == nil || r.shared.store == nil || r.config.MessagesPath == "" {
		return empty, errors.New("bound session runner is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	index, err := scanTranscriptIndex(r.shared, r.config)
	if err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return index.usage, nil
}

// RecordRunError keeps a failed run in the session's run-error cache, outside
// messages.jsonl. The cap is the session's persistence.run_error_cache_max_entries.
func (r boundRunner) RecordRunError(entry transcript.RunErrorEntry) error {
	release, err := r.hold()
	if err != nil {
		return err
	}
	defer release()
	if r.shared == nil || r.shared.store == nil {
		return errors.New("bound session runner is not initialized")
	}
	return r.shared.store.RecordRunError(entry, r.config.Persistence.RunErrorCacheMaxEntries)
}

// RecordDelivery keeps the fact that the run turn finished successfully, in the delivery
// directory beside the session's canonical transcript (transcript.RecordDelivery). The
// write goes through the cached store the transcript is read with, so the same path serves
// both. It records nothing, and reports no error, when the profile does not write the UI
// hints that tie a transcript row to the run turn: without them the fact would not be
// attributable to any row, so there is no proof to keep. The result's Visible is false then.
func (r boundRunner) RecordDelivery(turnID string, at time.Time) (transcript.DeliveryResult, error) {
	if !r.config.Persistence.Meta.UIHints {
		return transcript.DeliveryResult{}, nil
	}
	release, err := r.hold()
	if err != nil {
		return transcript.DeliveryResult{}, err
	}
	defer release()
	if r.shared == nil || r.shared.store == nil {
		return transcript.DeliveryResult{}, errors.New("bound session runner is not initialized")
	}
	result, err := r.shared.store.RecordDelivery(turnID, at)
	// A record that became visible moves the transcript's delivery revision, which every
	// snapshot and history version carries. It also does so when the call reports only that
	// the directory's durability is unconfirmed: the record is visible to readers either way.
	// A repeat, a refused record and a failed write add nothing readers could see.
	if result.Visible && !result.AlreadyRecorded && r.resolver != nil {
		r.resolver.deliveries.advance(filepath.Clean(r.config.MessagesPath))
	}
	return result, err
}

// executePlanInput is the input of a run that carries out a plan: plan_mode.execute_prompt,
// then the person's own text, when there is any, on a new paragraph. The run route lets
// only a text input (or none) through with execute_plan.
func executePlanInput(input json.RawMessage, settings sessionfs.PlanModeSettings) (json.RawMessage, error) {
	prompt := settings.ExecutePrompt
	if prompt == "" {
		prompt = sessionfs.DefaultPlanModeExecutePrompt
	}
	var text string
	if len(input) > 0 {
		if err := json.Unmarshal(input, &text); err != nil {
			return nil, errors.New("execute_plan takes a text input")
		}
	}
	if text = strings.TrimSpace(text); text != "" {
		prompt = strings.TrimRight(prompt, "\n") + "\n\n" + text
	}
	return json.Marshal(prompt)
}

// planModePrompt is the message a plan-mode run sends after the history. A configuration
// built without the loader (zero settings) gets the defaults.
func planModePrompt(settings sessionfs.PlanModeSettings) session.StateContextPrompt {
	defaults := sessionfs.DefaultPlanModeSettings()
	prompt := session.StateContextPrompt{Role: settings.Role, Text: settings.Instructions}
	if prompt.Text == "" {
		prompt.Text = defaults.Instructions
	}
	if prompt.Role == "" {
		prompt.Role = defaults.Role
	}
	return prompt
}

// resourceChangesNote tells the run what the MCP servers it calls reported changed since the last
// run that called them (resources it watches, resource lists); each change is told once. Those are
// the profile's shared servers, or for a run narrowed by its caller (scope) the servers of that
// narrowing, so a narrowed run does not take the changes the profile's own next run is to hear.
// It is sent in the model's prompt role and is not stored.
func (r boundRunner) resourceChangesNote(scope *mcpScopeHold) session.StateContextPrompt {
	if len(r.config.MCPServers) == 0 {
		return session.StateContextPrompt{}
	}
	manager, err := r.resolver.runMCPManager(r.config, scope)
	if err != nil {
		return session.StateContextPrompt{}
	}
	text := mcpclient.ResourceChangesNote(manager.TakeResourceChanges())
	if text == "" {
		return session.StateContextPrompt{}
	}
	role := r.config.Model.PromptRole
	if role == "" {
		role = "developer"
	}
	return session.StateContextPrompt{Role: role, Text: text}
}

// runEnvironment is the environment a run of config starts its calls in: the session's sandbox
// (narrowed by a profile_message caller's, when one started the run). Nil without a sandbox.
func runEnvironment(config sessionfs.SessionConfig) *tools.Environment {
	if config.Sandbox == nil {
		return nil
	}
	return &tools.Environment{Sandbox: config.Sandbox}
}

// mcpScope is the run's MCP sandbox scope (profileDelegation.mcpScope): empty for a user's run and
// for a run whose caller did not change where the servers start.
func (r boundRunner) mcpScope() string {
	if r.delegation == nil {
		return ""
	}
	return r.delegation.mcpScope
}

// inheritedDeny is the deny ceiling the run got from the caller that started it
// (profileDelegation.deny): nil for a user's run and for a run the remote API started.
func (r boundRunner) inheritedDeny() []string {
	if r.delegation == nil {
		return nil
	}
	return r.delegation.deny
}

// inheritedModelKeys is the model key variables the run got from the caller that started it
// (profileDelegation.modelKeys): nil for a user's run and for a run the remote API started.
func (r boundRunner) inheritedModelKeys() []string {
	if r.delegation == nil {
		return nil
	}
	return r.delegation.modelKeys
}
