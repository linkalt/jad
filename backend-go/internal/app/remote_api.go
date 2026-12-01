package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// remoteBackend is what /api/remote/v1 does in this process. A message is an ordinary run of
// the target profile (same locks, registry entry and stop route as a user's message); a
// sub-agent is a call of the profile's own subagent tool.
type remoteBackend struct {
	resolver *Resolver
	// runTimeout bounds a message run it starts, in nanoseconds; SetRunTimeout changes it for
	// the runs started from then on (a live server.remote_api reload), a running one keeps its own.
	runTimeout *atomic.Int64
	// runs maps the remote run ids of the sub-agent runs this backend started ("rr_…") to the
	// local runs ("sub_…"). It lives in memory with the backend; a restarted server knows the runs
	// of the one before only when their manager keeps manifests (persist_runs), which record the
	// remote id (recordRestored).
	runs *remoteRunIndex
}

// remoteRunIndex is the map from the remote run id to the local run it started. The map is
// bounded by the manager's keep_finished: a run dropped from its manager is forgotten here too.
type remoteRunIndex struct {
	mu   sync.Mutex
	runs map[string]remoteRunRef
	// byLocal is the remote id of each local run in runs, keyed by the run's identity, which is never
	// drawn again. A local id can be, so a forget keyed by the id could remove a newer run's entry.
	byLocal map[any]string
	// byID is the remote id of each local run in runs, keyed by its local id, so a resume's source is
	// found without a scan. An id can be drawn again, so an entry is kept only while its identity is.
	byID map[string]remoteIDEntry
	// byManager holds the identities of the runs each manager started through this index, so a
	// manager that closes forgets only its own entries.
	byManager map[*native.SubagentManager]map[any]struct{}
}

// remoteIDEntry is the remote id of a local run and the identity it was recorded under.
type remoteIDEntry struct {
	remoteID string
	identity any
}

// remoteRunRef is the local run a remote run id names, and the session it belongs to. identity names
// the run for as long as its manager keeps it, and manager is the manager that holds it.
type remoteRunRef struct {
	local, session string
	identity       any
	manager        *native.SubagentManager
}

// newRemoteRunIndex returns an empty index.
func newRemoteRunIndex() *remoteRunIndex {
	return &remoteRunIndex{runs: make(map[string]remoteRunRef), byLocal: make(map[any]string), byID: make(map[string]remoteIDEntry), byManager: make(map[*native.SubagentManager]map[any]struct{})}
}

// record maps a remote id to the local run it started, when the manager still keeps that run. A run
// that was dropped before the hook went in is not recorded, so no entry outlives its run.
func (i *remoteRunIndex) record(remoteID string, ref remoteRunRef) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.recordLocked(remoteID, ref)
}

// recordLocked is record; the caller holds mu.
func (i *remoteRunIndex) recordLocked(remoteID string, ref remoteRunRef) {
	i.runs[remoteID] = ref
	i.byLocal[ref.identity] = remoteID
	i.byID[ref.local] = remoteIDEntry{remoteID, ref.identity}
	if i.byManager[ref.manager] == nil {
		i.byManager[ref.manager] = make(map[any]struct{})
	}
	i.byManager[ref.manager][ref.identity] = struct{}{}
}

// forget drops the entry of a run its manager has dropped; a later resume of its remote id is unknown.
func (i *remoteRunIndex) forget(identity any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	remoteID, ok := i.byLocal[identity]
	if !ok {
		return
	}
	ref := i.runs[remoteID]
	i.removeLocked(remoteID, ref, identity)
}

// forgetManager drops every entry of a manager that closed. Only that manager's identities are visited.
func (i *remoteRunIndex) forgetManager(manager *native.SubagentManager) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for identity := range i.byManager[manager] {
		remoteID := i.byLocal[identity]
		i.removeLocked(remoteID, i.runs[remoteID], identity)
	}
}

// size is the number of remote ids the index holds.
func (i *remoteRunIndex) size() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.runs)
}

// removeLocked drops one entry from every map. The caller holds mu.
func (i *remoteRunIndex) removeLocked(remoteID string, ref remoteRunRef, identity any) {
	delete(i.byLocal, identity)
	delete(i.runs, remoteID)
	if entry, ok := i.byID[ref.local]; ok && entry.identity == identity {
		delete(i.byID, ref.local)
	}
	if identities := i.byManager[ref.manager]; identities != nil {
		delete(identities, identity)
		if len(identities) == 0 {
			delete(i.byManager, ref.manager)
		}
	}
}

// remoteIDOf is the remote id of the local run local, or local itself when this backend did not start it
// (a run the server started on its own, or a resume that has no remote name).
func (i *remoteRunIndex) remoteIDOf(local string) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if entry, ok := i.byID[local]; ok {
		return entry.remoteID
	}
	return local
}

// recordIfAbsent records ref under remoteID as record does, unless the run is already recorded or
// remoteID already names a run; it reports whether it recorded.
func (i *remoteRunIndex) recordIfAbsent(remoteID string, ref remoteRunRef) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	_, known := i.byLocal[ref.identity]
	_, taken := i.runs[remoteID]
	if known || taken {
		return false
	}
	i.recordLocked(remoteID, ref)
	return true
}

// lookup is the run a remote id names, only when the run belongs to session: the same id sent to
// another session or profile is not found.
func (i *remoteRunIndex) lookup(remoteID, session string) (remoteRunRef, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	ref, ok := i.runs[remoteID]
	return ref, ok && ref.session == session
}

// remoteAPIBackend returns the backend for the remote API of this resolver, with a new index of
// its remote runs; it is called each time the remote API is turned on.
func (r *Resolver) remoteAPIBackend(runTimeout time.Duration) remoteBackend {
	r.remoteRuns = newRemoteRunIndex()
	return newRemoteBackend(r, runTimeout, r.remoteRuns)
}

// newRemoteBackend is the backend of resolver with the run timeout and the index of its remote runs.
func newRemoteBackend(resolver *Resolver, runTimeout time.Duration, runs *remoteRunIndex) remoteBackend {
	backend := remoteBackend{resolver: resolver, runTimeout: new(atomic.Int64), runs: runs}
	backend.SetRunTimeout(runTimeout)
	return backend
}

// SetRunTimeout sets the bound of the message runs started from now on.
func (b remoteBackend) SetRunTimeout(timeout time.Duration) { b.runTimeout.Store(int64(timeout)) }

// location is the session a remote request names, in any workspace of this server: a token is not
// a session, so the workspace boundary of a session's tools (sessionfs.ResolveFrom, design Q6)
// does not apply, and the token's globs decide what it reaches. A bare id that more than one
// workspace holds is ambiguous; a session that does not exist fails later, where the session
// file is read, as the same "no session".
func (b remoteBackend) location(session string) (sessionfs.Location, error) {
	location, err := sessionfs.Resolve(b.resolver.liveRoots(), session)
	var resolveErr *sessionfs.ResolveError
	if errors.As(err, &resolveErr) {
		if resolveErr.Kind == sessionfs.ResolveAmbiguous {
			return sessionfs.Location{}, remoteapi.ErrAmbiguousSession
		}
		return sessionfs.Location{}, remoteapi.ErrNoSession
	}
	if err != nil {
		return sessionfs.Location{}, err
	}
	if !location.UsesLayout() {
		return sessionfs.Location{}, remoteapi.ErrNoSession
	}
	return location, nil
}

func (b remoteBackend) Profiles(_ context.Context, session string) ([]string, error) {
	location, err := b.location(session)
	if err != nil {
		return nil, err
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return nil, err
	}
	// Only profiles whose access is open are offered to another server (design §30, T-071).
	open := make([]string, 0, len(info.Profiles))
	for _, id := range info.Profiles {
		if remoteAdmits(info, id) {
			open = append(open, id)
		}
	}
	return open, nil
}

var _ remoteapi.ProfileStatusBackend = remoteBackend{}

// ProfileStatuses implements remoteapi.ProfileStatusBackend: the status of the turns of each
// listed profile of the session, as profile_info reports it for a local profile (queued, running,
// done, failed or stopped); a profile with none tracked is left out.
func (b remoteBackend) ProfileStatuses(_ context.Context, session string, profiles []string) map[string]string {
	location, err := b.location(session)
	if err != nil {
		return nil
	}
	messenger := profileMessenger{resolver: b.resolver}
	statuses := make(map[string]string, len(profiles))
	for _, id := range profiles {
		if status := messenger.profileRunStatus(location.Reference, id); status != "" {
			statuses[id] = status
		}
	}
	return statuses
}

// remoteAdmits tells whether the access of profile id of info admits a caller from another
// server: only open does. A profile without a known access admits none (fail closed).
func remoteAdmits(info sessionfs.ProfileInfo, id string) bool {
	access, known := info.ProfileAccess[id]
	return known && access.Allows(sessionfs.AccessBoundaryRemote)
}

func (b remoteBackend) resolveProfile(ctx context.Context, session, profile string) (httpapi.ResolvedSession, error) {
	location, err := b.location(session)
	if err != nil {
		return httpapi.ResolvedSession{}, err
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return httpapi.ResolvedSession{}, err
	}
	found := false
	for _, name := range info.Profiles {
		found = found || name == profile
	}
	if !found {
		return httpapi.ResolvedSession{}, remoteapi.ErrUnknownTarget
	}
	// A message or a sub-agent from another server needs the target's access open; the refusal
	// answers as the server's own policy does.
	if !remoteAdmits(info, profile) {
		return httpapi.ResolvedSession{}, remoteapi.ErrForbidden
	}
	return b.resolver.Resolve(ctx, location.Reference, profile, "")
}

func (b remoteBackend) SendMessage(ctx context.Context, request remoteapi.MessageRequest) (remoteapi.Run, error) {
	if b.resolver.profileRunStarter() == nil {
		return nil, &remoteapi.Refusal{Code: "unavailable", Message: "profile messages are unavailable on this server"}
	}
	resolved, err := b.resolveProfile(ctx, request.Session, request.Profile)
	if err != nil {
		return nil, err
	}
	if err := b.checkPolicy(resolved); err != nil {
		return nil, err
	}
	run := &remoteMessageRun{done: make(chan struct{}), stops: &b.resolver.runStops}
	confine := targetRunner(nil, request.Caller, request.Message, run.setWorktree, nil, nil, nil)
	handle, err := b.resolver.StartRun(ctx, RunSpec{Kind: RunPersistent, Profile: httpapi.ProfileRunRequest{
		Reference: resolved.Reference,
		Profile:   resolved.Profile,
		Caller:    request.Caller,
		Chain:     []string{request.Caller, chainNode(resolved.Reference, resolved.Profile)},
		Message:   request.Message,
		Hops:      request.Hops,
		OnCommitted: func(event json.RawMessage) {
			if text := native.SubagentAnswerText(event); strings.TrimSpace(text) != "" {
				run.lastText.Store(text)
			}
		},
		OnEnd: run.ended,
		// The target's own sandbox.isolation applies as for a local profile_message: an
		// isolated target works in a git worktree of its own and the result says where its
		// work is. The caller's sandbox is on its own server and does not narrow this one.
		// Nor does its tools.deny (U3): no deny crosses the remote hop, so the run has the
		// target's own tools only. Nor do its model keys (T-009): the run hides its own models'.
		// The run hands its liveRunStops entry to run.begun, so that a stop of it through the
		// remote API reaches what it started (remoteMessageRun.Stop).
		Confine: func(runner httpapi.RunSession) (httpapi.RunSession, error) {
			confined, err := confine(runner)
			if bound, ok := confined.(boundRunner); ok && bound.delegation != nil {
				bound.delegation.begun = run.begun
			}
			return confined, err
		},
	}})
	if errors.Is(err, httpapi.ErrSessionBusy) {
		return nil, remoteapi.ErrBusy
	}
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(b.runTimeout.Load())
	if timeout <= 0 {
		timeout = time.Hour
	}
	run.arm(handle.ProfileRun(), timeout)
	return run, nil
}

// remoteMessageRun adapts a started profile run to remoteapi.Run.
type remoteMessageRun struct {
	started  *httpapi.ProfileRun
	lastText atomic.Value
	done     chan struct{}
	// stops are the resolver's live persistent runs, where Stop notes its reason on the run's entry.
	stops *liveRunStops

	mu     sync.Mutex
	reason string
	// runStop is the run's entry in stops (begun); nil until the run has one, and for a run whose
	// runner is not resolved from settings (a test's).
	runStop  *liveRunStop
	timed    bool
	finished bool
	timer    *time.Timer
	result   remoteapi.RunResult
	// worktree are the worktree_* lines of a target that worked in a worktree; set before
	// the run ends.
	worktree []remoteapi.WorktreeLine
}

// setWorktree keeps the end of the target's worktree for the run's result.
func (r *remoteMessageRun) setWorktree(result native.DelegatedWorktreeResult) {
	lines := remoteWorktreeLines(result.Information)
	r.mu.Lock()
	r.worktree = lines
	r.mu.Unlock()
}

// remoteWorktreeLines are worktree_* lines as the remote API carries them.
func remoteWorktreeLines(information []tools.Information) []remoteapi.WorktreeLine {
	var lines []remoteapi.WorktreeLine
	for _, item := range information {
		lines = append(lines, remoteapi.WorktreeLine{Key: item.Key, Value: fmt.Sprint(item.Value)})
	}
	return lines
}

func (r *remoteMessageRun) Done() <-chan struct{} { return r.done }

func (r *remoteMessageRun) Result() remoteapi.RunResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

// Stop is a stop of the run through the remote API (remote_stop, server_shutdown). The reason
// goes on the run's liveRunStops entry before the run is cancelled, so once its runner returns the
// work it started (its handles and sub-agent runs, here and through their own remote stops on the
// next server) is stopped too (endRunStop). A timeout (expire) and a normal end note nothing and
// leave that work going.
func (r *remoteMessageRun) Stop(reason string) {
	r.mu.Lock()
	if r.reason == "" {
		r.reason = reason
	}
	noted, runStop, started := r.reason, r.runStop, r.started
	r.mu.Unlock()
	if noted != "" && runStop != nil {
		r.stops.noteRun(runStop, noted)
	}
	if started != nil {
		started.Stop()
	}
}

// begun is the run's delegation hook (profileDelegation.begun): it keeps the run's liveRunStops
// entry, and notes on it the reason of a stop that came before it (Stop found no entry then).
func (r *remoteMessageRun) begun(runStop *liveRunStop) {
	r.mu.Lock()
	r.runStop = runStop
	noted := r.reason
	r.mu.Unlock()
	if noted != "" {
		r.stops.noteRun(runStop, noted)
	}
}

// arm starts the run's timeout. It runs after StartProfileRun returns, so a run that ends first
// is already finished here and needs no timer.
func (r *remoteMessageRun) arm(started *httpapi.ProfileRun, timeout time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = started
	if !r.finished {
		r.timer = time.AfterFunc(timeout, r.expire)
	}
}

// expire is the timeout. It is a no-op once the run has ended: the timer is stopped on end, and
// the finished flag covers a callback that already started.
func (r *remoteMessageRun) expire() {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	r.timed = true
	r.mu.Unlock()
	r.started.Stop()
}

// ended is the run's OnEnd hook. httpapi calls it after the run has ended and its transcript lock
// is released, once. It computes the result and closes done.
func (r *remoteMessageRun) ended(started *httpapi.ProfileRun) {
	r.mu.Lock()
	r.finished = true
	if r.timer != nil {
		r.timer.Stop()
	}
	timed, reason, worktree := r.timed, r.reason, r.worktree
	r.mu.Unlock()
	partial, _ := r.lastText.Load().(string)
	result := remoteapi.RunResult{Reason: reason, Worktree: worktree}
	switch {
	case timed:
		result.State, result.Text = "timed_out", partial
	case started.Status() == "completed":
		answer := native.SubagentAnswerText(started.Final())
		if strings.TrimSpace(answer) == "" {
			answer = partial
		}
		result.State, result.Text = "done", answer
		if strings.TrimSpace(answer) == "" {
			result.State, result.Code, result.Message = "failed", "profile_no_answer", "the profile finished without an answer"
		}
	case started.Status() == "aborted":
		result.State, result.Text = "stopped", partial
		if result.Reason == "" {
			result.Reason = "target_stopped"
		}
	default:
		result.State, result.Text, result.Code, result.Message = "failed", partial, "profile_failed", started.Failure()
	}
	r.mu.Lock()
	r.result = result
	r.mu.Unlock()
	close(r.done)
}

// afterRemoteObserved is a test seam: nil in production, and read only by StartSubagent. A test sets
// it to pause a remote start after its run is observed and before it is recorded; it may block until
// the test releases it.
var afterRemoteObserved func()

func (b remoteBackend) StartSubagent(ctx context.Context, request remoteapi.SubagentRequest) (remoteapi.Run, error) {
	resolved, err := b.resolveProfile(ctx, request.Session, request.Profile)
	if err != nil {
		return nil, err
	}
	bound, ok := resolved.Runner.(boundRunner)
	if !ok {
		return nil, errors.New("remote sub-agent needs a bound session")
	}
	if bound.config.NativeSubagent == nil {
		return nil, &remoteapi.Refusal{Code: "subagent_unavailable", Message: "that profile has no subagent tool"}
	}
	known := false
	for _, agent := range bound.config.NativeSubagent.Agents {
		known = known || agent.Name == request.Agent
	}
	if !known {
		return nil, remoteapi.ErrUnknownTarget
	}
	config, err := remoteSubagentBase(bound.config)
	if err != nil {
		return nil, mapSessionError(err)
	}
	catalog, err := b.resolver.buildRegisteredCatalog(ctx, config, nil)
	if err != nil {
		return nil, err
	}
	values := map[string]any{"task": request.Task, "agent": request.Agent}
	if request.Resume != "" {
		// The remote run id names a local run this backend started; the local resume checks
		// that the caller owns it. A run another session started is unknown, as it is locally.
		// A run a remote caller started before a restart is known by its id again once its manager
		// has restored it (persist_runs); the identity check stays the local resume's.
		b.recordRestored(b.resolver.sharedSubagentManager(config))
		ref, ok := b.runs.lookup(request.Resume, sessionKey(resolved.Reference, resolved.Profile))
		if !ok {
			return nil, &remoteapi.Refusal{Code: "unknown_run", Message: "No sub-agent run " + request.Resume + " in this session"}
		}
		values["resume"] = ref.local
	}
	if request.Tags != nil {
		// Present only when the request named tags: an empty list clears them on a resume, and an
		// absent key lets the resume keep the source's. The local tool checks them.
		values["tags"] = request.Tags
	}
	arguments, _ := json.Marshal(values)
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "remote_" + request.Agent, "name": "subagent", "arguments": string(arguments)})

	runCtx, cancel := context.WithCancel(context.Background())
	observed := make(chan *native.ExternalRun, 1)
	finished := make(chan json.RawMessage, 1)
	runCtx = native.WithExternalRun(runCtx, func(run *native.ExternalRun) { observed <- run })
	// The caller is the token the request authenticated as (handleStart sets it), never a value
	// from the body; the resume branch reads it and nothing else does.
	runCtx = native.WithRemoteCaller(runCtx, request.Caller)
	// The run's manifest keeps the remote id with the caller, so after a restart the id names the
	// run again (recordRestored); a run that keeps no manifest is forgotten with the process.
	runCtx = native.WithRemoteRunID(runCtx, request.RunID)
	execution := tools.ExecutionContext{
		WorkspaceRoot:   config.WorkingDir,
		SessionDir:      config.StateDir,
		WorkspaceDir:    config.WorkspaceDir,
		ProfileStateDir: config.ProfileStateDir,
		SessionKey:      sessionKey(resolved.Reference, resolved.Profile),
		RemoteHops:      request.Hops,
		Environment:     runEnvironment(config),
		Run:             buildProfileRunInfo(config, bound.layout, bound.requestedModel, resolved.Reference),
	}
	var startMeta *tools.ToolMeta
	go func() {
		finished <- callSubagentTool(func() json.RawMessage {
			output, meta, _ := catalog.ExecuteFunctionCallWithMeta(runCtx, call, execution)
			startMeta = meta
			return output
		})
	}()
	select {
	case run := <-observed:
		// The hook goes in before the run is recorded, so a prune after this point is forgotten by
		// the hook.
		manager := b.resolver.sharedSubagentManager(config)
		b.watch(manager)
		if afterRemoteObserved != nil {
			afterRemoteObserved()
		}
		// Record first, then check: a drop that lands before the record is seen by Retains, and one
		// that lands after it is forgotten by the hook. The index lock is never held across a
		// manager call, so the two locks never nest.
		b.runs.record(request.RunID, remoteRunRef{local: run.ID(), session: sessionKey(resolved.Reference, resolved.Profile), identity: run.Identity(), manager: manager})
		if manager != nil && !manager.Retains(run.Identity()) {
			b.runs.forget(run.Identity())
		}
		go func() { <-run.Done(); cancel() }()
		return &remoteSubagentRun{run: run, runs: b.runs}, nil
	case output := <-finished:
		cancel()
		// startMeta is written before callSubagentTool returns and sends on finished,
		// so this receive provides happens-before; the observed branch never reads it.
		return nil, subagentStartFailure(output, startMeta)
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	}
}

// watch makes manager tell the index about the runs it drops and about its close, so no entry
// outlives its run. It goes in before a run of manager is recorded.
func (b remoteBackend) watch(manager *native.SubagentManager) {
	if manager == nil {
		return
	}
	manager.SetOnDropped(b.runs.forget)
	manager.SetOnClosed(func() { b.runs.forgetManager(manager) })
}

// recordRestored records the runs manager restored from its manifests (persist_runs) that a remote
// caller started, under the remote ids their manifests keep, so a resume or a read by that id after
// a restart finds them as it finds a run this process started. A run already recorded, or an id that
// already names a run, is left as it is. As for a start, the hooks go in first and a run the manager
// dropped meanwhile is forgotten again; the index lock is never held across a manager call.
func (b remoteBackend) recordRestored(manager *native.SubagentManager) {
	if manager == nil {
		return
	}
	restored := manager.RestoredRemoteRuns()
	if len(restored) == 0 {
		return
	}
	b.watch(manager)
	for _, run := range restored {
		if b.runs.recordIfAbsent(run.RemoteID, remoteRunRef{local: run.ID, session: run.Owner, identity: run.Identity, manager: manager}) && !manager.Retains(run.Identity) {
			b.runs.forget(run.Identity)
		}
	}
}

// callSubagentTool runs the tool call on the goroutine that observes the run it starts.
// Nothing above that goroutine recovers, so the boundary is here: a panic must fail the
// call, as it does on the batch path (session/tool_batch.go), not end the process. On a
// panic the call returns no output, which subagentStartFailure reports as "did not start
// a run" instead of the remote API goroutine taking the whole process down.
func callSubagentTool(call func() json.RawMessage) (output json.RawMessage) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("remote sub-agent tool call panicked", "error", recovered)
		}
	}()
	return call()
}

// subagentStartFailure turns the error result of a subagent call that never started a run
// into a client-safe refusal.
func subagentStartFailure(output json.RawMessage, meta *tools.ToolMeta) error {
	code := ""
	if meta != nil && meta.V != 0 && !meta.OK && meta.Code != "" {
		code = meta.Code
	} else {
		var item struct {
			Output string `json:"output"`
		}
		_ = json.Unmarshal(output, &item)
		if first, _, _ := strings.Cut(item.Output, "\n"); strings.HasPrefix(first, "{") {
			var head struct {
				Error string `json:"error"`
			}
			if json.Unmarshal([]byte(first), &head) == nil && head.Error != "" {
				code = head.Error
			}
		}
	}
	switch code {
	case "subagent_busy":
		return remoteapi.ErrBusy
	case "unknown_agent":
		return remoteapi.ErrUnknownTarget
	case "":
		return fmt.Errorf("the subagent tool did not start a run")
	}
	return &remoteapi.Refusal{Code: code, Message: "the sub-agent could not be started (" + code + ")"}
}

type remoteSubagentRun struct {
	run  *native.ExternalRun
	runs *remoteRunIndex
}

func (r *remoteSubagentRun) Done() <-chan struct{} { return r.run.Done() }
func (r *remoteSubagentRun) Stop(reason string)    { r.run.Stop(reason) }

// Tags are the run's resolved tags, live and after the end (remoteapi.TaggedRun).
func (r *remoteSubagentRun) Tags() []string { return r.run.Tags() }

func (r *remoteSubagentRun) Result() remoteapi.RunResult {
	state, text, reason := r.run.Outcome()
	resumedFrom, configNote := r.run.ResumeFacts()
	result := remoteapi.RunResult{State: state, Text: text, Reason: reason, ResumedFrom: r.runs.remoteIDOf(resumedFrom), ConfigNote: configNote,
		Worktree: remoteWorktreeLines(r.run.WorktreeInformation())}
	if state == "failed" {
		result.Code, result.Message = "subagent_failed", reason
	}
	return result
}

// ProfileInfo implements remoteapi.ProfileBackend: the context tokens of one profile, for a token
// whose globs reach it. A profile outside the globs answers like one that does not exist, one
// whose access is not open is forbidden (design §30, T-071), and the read is the local one
// (profile_actions.go), so a remote never compacts or resets.
func (b remoteBackend) ProfileInfo(ctx context.Context, request remoteapi.ProfileRequest) (string, error) {
	if !request.MayProfile(request.Session + "/" + request.Profile) {
		return "", remoteapi.ErrUnknownTarget
	}
	location, err := b.location(request.Session)
	if err != nil {
		return "", err
	}
	info, err := sessionfs.ReadLayoutProfileInfo(location)
	if err != nil {
		return "", err
	}
	if !slices.Contains(info.Profiles, request.Profile) {
		return "", remoteapi.ErrUnknownTarget
	}
	if !remoteAdmits(info, request.Profile) {
		return "", remoteapi.ErrForbidden
	}
	tokens, err := profileMessenger{resolver: b.resolver}.ProfileInfo(ctx, request.Session, request.Session, request.Profile)
	if err != nil {
		return "", err
	}
	return native.ProfileInfoText(request.Profile, tokens), nil
}

// count is how many remote runs the index holds; a test reads it.
func (i *remoteRunIndex) count() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.runs)
}

// entry is the local run and session of a remote id; a test reads it.
func (i *remoteRunIndex) entry(remoteID string) (remoteRunRef, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	ref, ok := i.runs[remoteID]
	return ref, ok
}

// ListSubagents answers the sub-agent list of a profile of this server's session: the target's own
// subagent tool, under the same policy as a start (an unknown profile is unknown, one whose
// access is not open is forbidden).
func (b remoteBackend) ListSubagents(ctx context.Context, request remoteapi.SubagentListRequest) (string, error) {
	resolved, err := b.resolveProfile(ctx, request.Session, request.Profile)
	if err != nil {
		return "", err
	}
	bound, ok := resolved.Runner.(boundRunner)
	if !ok {
		return "", errors.New("remote sub-agent list needs a bound session")
	}
	res, err := b.resolver.listProfileSubagents(ctx, bound)
	if errors.Is(err, native.ErrNoSubagentTool) {
		return "", &remoteapi.Refusal{Code: "subagent_unavailable", Message: "that profile has no subagent tool"}
	}
	if err != nil {
		return "", err
	}
	if res.Error != "" {
		return "", &remoteapi.Refusal{Code: "subagent_unavailable", Message: res.Msg}
	}
	// The body alone: the caller's tool gives it a head of its own.
	return res.Body, nil
}

// remoteSubagentBase is the configuration of a remote sub-agent run, which starts here: the
// profile's own models are read once, as for a run (decider 3c.2b), and the child's model loads
// from that copy (childConfig).
func remoteSubagentBase(config sessionfs.SessionConfig) (sessionfs.SessionConfig, error) {
	return config.PinOwnModels().WithModel()
}

// checkPolicy applies the profile_message deny rules of global.json and of the target's
// workspace to a message that comes in from another server (design §30.3, R5): a remote caller has
// no local address, so only a rule without from can match it, and it can ask for the message
// action alone (no reset or model choice crosses the wire). The refusal is ErrForbidden, which the
// server answers like a token whose globs do not reach the target.
func (b remoteBackend) checkPolicy(resolved httpapi.ResolvedSession) error {
	location, err := sessionfs.Resolve(b.resolver.liveRoots(), resolved.Reference)
	if err != nil {
		return remoteapi.ErrNoSession
	}
	to := sessionfs.MessageRef{Workspace: location.Root.ID, Session: location.SessionID, Profile: resolved.Profile}.Canonical()
	policy := sessionfs.PolicyOf(nil, location.Root.Layout, "", location.Root.ID)
	if refusal := policy.Check("", to, []string{sessionfs.MessageActionMessage}); refusal != nil {
		return remoteapi.ErrForbidden
	}
	return nil
}

// remoteIDForRun is the remote id of local run local of manager, only when this backend started it
// for session (a session key); "" when it did not or no longer knows it. Unlike remoteIDOf it never
// answers with the local id, and a run of another session or manager is not named.
func (i *remoteRunIndex) remoteIDForRun(local, session string, manager *native.SubagentManager) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	entry, ok := i.byID[local]
	if !ok {
		return ""
	}
	if ref, ok := i.runs[entry.remoteID]; !ok || ref.session != session || ref.manager != manager || ref.identity != entry.identity {
		return ""
	}
	return entry.remoteID
}
