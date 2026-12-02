package httpapi

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	interactionbroker "jad/backend-go/internal/interactions"
	"jad/backend-go/internal/serverconfig"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

type streamEvent struct {
	name  string
	frame []byte
}

type eventQueue struct {
	mu       sync.Mutex
	queue    []streamEvent
	bytes    int
	maxBytes int
	closed   bool
	// oversizedSnapshot is true while a full snapshot larger than the budget is
	// the frame at the front of the queue. That frame is the smallest unit the
	// protocol can send, so it is not charged against the frames behind it; it
	// leaves the budget when the client has read it (see next).
	oversizedSnapshot bool
	wake              chan struct{}

	// While holding, push parks events in held instead of queueing them: a late
	// subscriber is registered before its snapshot is built, and release puts the
	// snapshot first and then replays held in arrival order. holdSuperseded means a
	// full-state frame outgrew the hold budget and replaced what was held, so the
	// snapshot being built is older than a frame that follows it and is dropped.
	holding        bool
	held           []heldEvent
	heldBytes      int
	holdSuperseded bool
}

type heldEvent struct {
	event    streamEvent
	snapshot bool
}

func newEventQueue(maxBytes int) *eventQueue {
	return &eventQueue{maxBytes: maxBytes, wake: make(chan struct{}, 1)}
}

// terminalEvent reports whether name closes a run's stream: the answer, the
// failure and the end marker. They are finite and the connection ends right after
// them, so they are always queued, however large the message before them was.
func terminalEvent(name string) bool {
	return name == "completed" || name == "error" || name == "done"
}

func (q *eventQueue) push(event streamEvent, snapshot bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pushLocked(event, snapshot)
}

// startHold makes push park events until release. It is called before the queue is
// registered with a run, so no event can arrive earlier.
func (q *eventQueue) startHold() {
	q.mu.Lock()
	q.holding = true
	q.mu.Unlock()
}

// release ends the hold: lead is queued first (the snapshot, dropped when a newer
// full-state frame superseded it, then the small state frames of the same instant),
// then every held event in the order it arrived. Both happen in one critical section,
// so a concurrent push lands either in held or after the replay, never between.
func (q *eventQueue) release(snapshot *streamEvent, state []streamEvent) {
	q.mu.Lock()
	defer q.mu.Unlock()
	held := q.held
	superseded := q.holdSuperseded
	q.held, q.heldBytes, q.holding, q.holdSuperseded = nil, 0, false, false
	if q.closed {
		return
	}
	if snapshot != nil && !superseded {
		q.pushLocked(*snapshot, true)
	}
	for _, event := range state {
		q.pushLocked(event, false)
	}
	for _, parked := range held {
		if !q.pushLocked(parked.event, parked.snapshot) {
			return
		}
	}
}

func (q *eventQueue) holdLocked(event streamEvent, snapshot bool) bool {
	size := len(event.frame)
	if size > q.maxBytes && snapshot {
		q.held, q.heldBytes, q.holdSuperseded = []heldEvent{{event, true}}, 0, true
		return true
	}
	if q.heldBytes+size > q.maxBytes && !(terminalEvent(event.name) && !snapshot) {
		if !snapshot {
			q.closeLocked()
			return false
		}
		q.held, q.heldBytes, q.holdSuperseded = nil, 0, true
	}
	q.held = append(q.held, heldEvent{event, snapshot})
	q.heldBytes += size
	return true
}

func (q *eventQueue) pushLocked(event streamEvent, snapshot bool) bool {
	if q.closed {
		return false
	}
	if q.holding {
		return q.holdLocked(event, snapshot)
	}
	if terminalEvent(event.name) {
		// A terminal snapshot replaces what is still queued only when it does not
		// fit behind it, since the client then needs just the final state; a
		// marker (done) always follows what is there.
		if snapshot && q.bytes+len(event.frame) > q.maxBytes {
			q.queue = nil
			q.bytes = 0
			q.oversizedSnapshot = false
		}
		q.queue = append(q.queue, event)
		q.bytes += len(event.frame)
		q.signalLocked()
		return true
	}

	if len(event.frame) > q.maxBytes {
		if !snapshot {
			q.closeLocked()
			return false
		}
		// It replaces everything queued and is not charged to the budget, so the
		// frames that follow it are bounded on their own.
		q.queue = []streamEvent{event}
		q.bytes = 0
		q.oversizedSnapshot = true
		q.signalLocked()
		return true
	}
	if snapshot && q.bytes+len(event.frame) > q.maxBytes {
		q.queue = nil
		q.bytes = 0
		q.oversizedSnapshot = false
	}
	if q.bytes+len(event.frame) > q.maxBytes {
		q.closeLocked()
		return false
	}
	q.queue = append(q.queue, event)
	q.bytes += len(event.frame)
	q.signalLocked()
	return true
}

func (q *eventQueue) next(ctx context.Context) (streamEvent, bool) {
	event, ok, _ := q.nextOrIdle(ctx, 0)
	return event, ok
}

// nextOrIdle is next with a quiet-stream signal: when idle is greater than zero
// and nothing arrives within it, it returns idle=true so the caller can write a
// keep-alive frame and wait again. The wait restarts after every event.
func (q *eventQueue) nextOrIdle(ctx context.Context, idle time.Duration) (event streamEvent, ok, timedOut bool) {
	var timer *time.Timer
	var idleC <-chan time.Time
	if idle > 0 {
		timer = time.NewTimer(idle)
		defer timer.Stop()
		idleC = timer.C
	}
	for {
		q.mu.Lock()
		if len(q.queue) > 0 {
			event := q.queue[0]
			q.queue[0] = streamEvent{}
			q.queue = q.queue[1:]
			if q.oversizedSnapshot {
				// The front frame was the uncharged oversized snapshot; the client
				// takes it now, so nothing is left to give back.
				q.oversizedSnapshot = false
			} else {
				q.bytes -= len(event.frame)
			}
			q.mu.Unlock()
			return event, true, false
		}
		if q.closed {
			q.mu.Unlock()
			return streamEvent{}, false, false
		}
		q.mu.Unlock()

		select {
		case <-q.wake:
		case <-idleC:
			return streamEvent{}, true, true
		case <-ctx.Done():
			return streamEvent{}, false, false
		}
	}
}

// takeQueued removes and returns every event queued right now, without waiting. The SSE
// writer sends them behind the event it just took and flushes once, instead of once per
// frame; the queue's byte budget bounds how much one call returns.
func (q *eventQueue) takeQueued() []streamEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.queue) == 0 {
		return nil
	}
	events := q.queue
	// Every queued frame leaves at once, the uncharged oversized snapshot included, so
	// nothing is left to account for.
	q.queue = nil
	q.bytes = 0
	q.oversizedSnapshot = false
	return events
}

func (q *eventQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closeLocked()
}

func (q *eventQueue) closeLocked() {
	q.closed = true
	q.queue = nil
	q.bytes = 0
	q.held, q.heldBytes = nil, 0
	q.signalLocked()
}

func (q *eventQueue) signalLocked() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

type runSummary = SessionRunState

type stopRunResult struct {
	Stopped bool   `json:"stopped"`
	TurnID  string `json:"turn_id,omitempty"`
}

type activeRun struct {
	registry  *runRegistry
	key       string
	turnID    string
	startedAt string
	// started is the time startedAt names, kept for the run-state snapshot (RunState).
	started time.Time
	source  string
	caller  string
	// chain is the profiles a tool-started run descends through, ending with its own; set
	// under mu before the run starts, empty for a user run.
	chain []string
	// hops is the remote hop count a tool-started run inherits; set under mu before it starts.
	hops int
	// depth is the run's depth across both kinds of run (ProfileRunRequest.Depth), 0 for a user
	// run; set under mu before it starts.
	depth int
	// delegatedWaitControl lets a profile_message run (ProfileRunRequest.WaitControl) get async
	// wait controls like a user's run (canWaitControl); false for every other run. Set under mu
	// before the run starts.
	delegatedWaitControl bool
	// runNode is the run's run tree node (ProfileRunRequest.RunNode), empty for a user run; set
	// under mu before it starts.
	runNode             string
	cancel              context.CancelFunc
	ctx                 context.Context
	interactions        *interactionbroker.Broker
	supportsInteraction bool
	// steer holds the messages POST /run/steer sent; the run stores them before its next round.
	steer *session.SteerQueue
	// completing is set, under mu, once the run's goroutine has claimed the successful ending
	// (claimCompletion). From then on a stop does not cancel it and does not report having
	// stopped the run: the run finishes as completed.
	completing bool
	// onCommitted and onResult observe the run's committed responses and its final
	// response. They are set before the run starts and called on the run's goroutine.
	onCommitted func(event json.RawMessage)
	onResult    func(event json.RawMessage)
	// outputFormat is the text.format the run's requests send, nil for none. Set before
	// the run starts and read on the run's goroutine.
	outputFormat json.RawMessage
	// outputValidator checks the final answer against outputFormat's schema; nil for none.
	outputValidator *tools.SchemaValidator
	// plan starts the run in plan mode, tools narrows its tools (nil: all of them) and
	// executePlan puts plan_mode.execute_prompt before its input. clientMessageID is the
	// optional correlation token for the initiating input. Set before the run starts.
	plan            bool
	tools           []string
	executePlan     bool
	clientMessageID string
	steerEnabled    bool

	mu                 sync.Mutex
	status             string
	pendingInteraction *tools.PendingInteraction
	interactionKnown   bool
	finishedAt         time.Time
	latest             *streamEvent
	latestMessage      *webUIMessage
	latestUsage        *streamEvent
	inputAcceptedEvent *streamEvent
	steerState         *steerStateSnapshot
	steerStateEvent    *streamEvent
	content            *runContentCache
	contentFinal       bool
	terminal           []streamEvent
	subscribers        map[*eventQueue]struct{}
	done               chan struct{}

	// The prepared primary model's value-only snapshot, private to this run and
	// retained after termination. Guarded by mu; not part of registry JSON.
	modelSelection      session.ModelSelection
	modelSelectionKnown bool

	// interactionSeq is the newest broker transition applied per interaction id. Guarded by mu.
	interactionSeq map[string]uint64
	// newestInteractionSeq is the highest non-zero broker Seq applied by this run, over all
	// interaction ids. Guarded by mu.
	newestInteractionSeq uint64

	// providerRetry is the provider retry the run is waiting on, replayed to a client
	// that attaches mid-wait. nil when the run is not waiting. Guarded by mu.
	providerRetry *providerRetryWait

	// asyncState is the last async_state published, replayed to a client that attaches
	// later. nil until the session has handles to report. Guarded by mu.
	asyncState *AsyncState

	// Wait-control state for eligible main-run async.wait calls. Guarded by mu.
	waitSeq                 uint64
	waitReplySeq            uint64
	waitConversationActive  bool
	awaitingReply           bool
	latestWaitReply         *WaitControlReply
	waitEntries             map[string]*waitControlEntry
	activeWaitOrder         []string
	waitCallMessages        map[string]string
	waitReleaseReceipts     map[string]waitReleaseReceipt
	waitReleaseReceiptOrder []string

	// liveImages holds the decoded inline images of the run's tool results by call id,
	// served by the live image route. liveImagesBytes is their size and liveImageOrder
	// their call ids, oldest first, so the registry's byte cap drops the oldest. Guarded by mu.
	liveImages      map[string][]SessionImage
	liveImagesBytes int64
	liveImageOrder  []string

	// finishedElement is the run's entry in registry.finished, retainedBytes what it adds to
	// registry.finishedBytes and retireTimer its retention timer. Guarded by registry.mu.
	finishedElement *list.Element
	retainedBytes   int64
	retireTimer     *time.Timer

	// onEnd is a profile run's OnEnd hook, taken once by callOnEnd. Guarded by mu.
	onEnd func(*ProfileRun)
}

type runRegistry struct {
	mu        sync.Mutex
	runs      map[string][]*activeRun
	retention time.Duration
	maxQueue  int
	// maxRuns is the most runs that may be running at once; 0 means no cap.
	maxRuns int
	// steerLimit is the most steering messages one run holds; 0 refuses them.
	steerLimit int
	// running counts the runs whose status is "running": begin adds one under mu, finish
	// removes one when the run leaves that state, so the cap check never scans retained runs.
	running atomic.Int64
	// runningAll is the same count with the runs a profile_message call started (source set),
	// which the cap does not count: every run that holds a session's gate key.
	runningAll atomic.Int64
	closed     bool
	// finished holds the retained finished runs, oldest first; finishedBytes is the sum of
	// their retainedBytes. maxFinished and maxFinishedBytes cap them (0: no cap); the byte
	// cap also bounds one run's live tool images. Guarded by mu; the caps are set before use.
	finished         list.List
	finishedBytes    int64
	maxFinished      int
	maxFinishedBytes int64
}

func newRunRegistry(retention time.Duration, maxBufferedBytes, maxRuns int) *runRegistry {
	return &runRegistry{
		runs:      make(map[string][]*activeRun),
		retention: retention,
		maxQueue:  maxBufferedBytes,
		maxRuns:   maxRuns,
	}
}

// withSteerLimit sets how many steering messages each run holds and returns r.
func (r *runRegistry) withSteerLimit(limit int) *runRegistry {
	r.steerLimit = limit
	return r
}

// withRetentionLimits caps the finished runs kept for reattachment by count and by bytes
// (0: no cap) and returns r. The byte cap also bounds the live tool images of one run.
func (r *runRegistry) withRetentionLimits(maxFinished int, maxBytes int64) *runRegistry {
	r.maxFinished = maxFinished
	r.maxFinishedBytes = maxBytes
	return r
}

func (r *runRegistry) begin(key, turnID string) (*activeRun, error) {
	return r.beginFrom(key, turnID, "", "")
}

func (r *runRegistry) beginFrom(key, turnID, source, caller string) (*activeRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("run registry is closed")
	}
	if source == "" && r.maxRuns > 0 && r.running.Load() >= int64(r.maxRuns) {
		return nil, &StatusError{
			Code:              http.StatusTooManyRequests,
			Message:           fmt.Sprintf("the server is already running %d runs (server.max_concurrent_runs); try again shortly", r.maxRuns),
			RetryAfterSeconds: serverconfig.RunCapRetryAfterSeconds,
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := time.Now().UTC()
	run := &activeRun{
		registry:     r,
		key:          key,
		turnID:       turnID,
		source:       source,
		caller:       caller,
		startedAt:    started.Format("2006-01-02T15:04:05.000Z"),
		started:      started,
		cancel:       cancel,
		ctx:          ctx,
		steerEnabled: r.steerLimit > 0,
		status:       "running",
		subscribers:  make(map[*eventQueue]struct{}),
		done:         make(chan struct{}),
	}
	run.interactions = interactionbroker.NewBroker(run.setPendingInteraction)
	run.steer = session.NewSteerQueue(r.steerLimit)
	r.runs[key] = append(r.runs[key], run)
	r.runningAll.Add(1)
	if source == "" {
		r.running.Add(1)
	}
	return run, nil
}

func (r *runRegistry) current(key string) *activeRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := r.runs[key]
	for _, run := range entries {
		if run.state() == "running" {
			return run
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return entries[len(entries)-1]
}

func (r *runRegistry) SessionRuns(reference, defaultProfile string) SessionRunSummaries {
	if r == nil {
		return SessionRunSummaries{}
	}
	prefix := reference + "\x00"
	r.mu.Lock()
	selected := make(map[string]*activeRun)
	for key, entries := range r.runs {
		if !strings.HasPrefix(key, prefix) || len(entries) == 0 {
			continue
		}
		profile := strings.TrimPrefix(key, prefix)
		chosen := entries[len(entries)-1]
		for index := len(entries) - 1; index >= 0; index-- {
			if entries[index].state() == "running" {
				chosen = entries[index]
				break
			}
		}
		selected[profile] = chosen
	}
	r.mu.Unlock()

	summaries := SessionRunSummaries{}
	for profile, run := range selected {
		runSummary := run.summary()
		state := runSummary
		// The TypeScript registry reports a profile-less run only as the default
		// run; runs_by_profile lists runs of named profiles.
		if profile != "" {
			if summaries.ByProfile == nil {
				summaries.ByProfile = make(map[string]SessionRunState, len(selected))
			}
			summaries.ByProfile[profile] = state
		}
		if profile == defaultProfile {
			defaultRun := state
			summaries.Default = &defaultRun
		}
	}
	return summaries
}

func (r *runRegistry) stop(key string) stopRunResult {
	run := r.current(key)
	if run == nil {
		return stopRunResult{}
	}
	return run.stop()
}

// runningInSession returns the runs of every profile of a session that are still going.
func (r *runRegistry) runningInSession(reference string) []*activeRun {
	prefix := reference + "\x00"
	r.mu.Lock()
	var candidates []*activeRun
	for key, entries := range r.runs {
		if strings.HasPrefix(key, prefix) {
			candidates = append(candidates, entries...)
		}
	}
	r.mu.Unlock()
	running := candidates[:0]
	for _, run := range candidates {
		if run.state() == "running" {
			running = append(running, run)
		}
	}
	return running
}

func (r *runRegistry) close(wait time.Duration) {
	r.mu.Lock()
	r.closed = true
	var active []*activeRun
	for _, entries := range r.runs {
		active = append(active, entries...)
	}
	// The finished runs stay readable until the process ends; their retention timers stop.
	for element := r.finished.Front(); element != nil; element = element.Next() {
		element.Value.(*activeRun).stopRetireTimerLocked()
	}
	r.mu.Unlock()
	for _, run := range active {
		run.stop()
	}
	var expired <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		expired = timer.C
	}
	for _, run := range active {
		select {
		case <-run.done:
		case <-expired:
			return
		}
	}
}

// retire drops run from the registry and releases what it holds. It is idempotent: the
// retention timer, an eviction and a direct call may all reach the same run.
func (r *runRegistry) retire(run *activeRun) {
	r.mu.Lock()
	r.removeLocked(run)
	r.mu.Unlock()
	run.disposeContent()
}

// removeLocked takes run out of runs and out of the finished list, and stops its retention
// timer. The caller holds r.mu and disposes the run's content after unlocking.
func (r *runRegistry) removeLocked(run *activeRun) {
	run.stopRetireTimerLocked()
	if run.finishedElement != nil {
		r.finished.Remove(run.finishedElement)
		run.finishedElement = nil
		r.finishedBytes -= run.retainedBytes
		run.retainedBytes = 0
	}
	entries := r.runs[run.key]
	for index, candidate := range entries {
		if candidate == run {
			entries = append(entries[:index], entries[index+1:]...)
			break
		}
	}
	if len(entries) == 0 {
		delete(r.runs, run.key)
	} else {
		r.runs[run.key] = entries
	}
}

// onRunFinished keeps a run that just finished for reattachment until its retention ends,
// then drops the oldest finished runs while the count or byte cap is exceeded. bytes is
// what the finished run still holds. Without retention the run is dropped at once.
// Lock order: the caller holds no activeRun.mu; removeLocked never takes one.
func (r *runRegistry) onRunFinished(run *activeRun, bytes int64) {
	r.mu.Lock()
	// A run retired while it was running is no longer in runs and is not kept.
	if r.retention <= 0 || !slices.Contains(r.runs[run.key], run) {
		r.removeLocked(run)
		r.mu.Unlock()
		run.disposeContent()
		return
	}
	run.retainedBytes = bytes
	run.finishedElement = r.finished.PushBack(run)
	r.finishedBytes += bytes
	if !r.closed {
		run.retireTimer = time.AfterFunc(r.retention, func() { r.retire(run) })
	}
	var evicted []*activeRun
	for r.finished.Len() > 0 && ((r.maxFinished > 0 && r.finished.Len() > r.maxFinished) || (r.maxFinishedBytes > 0 && r.finishedBytes > r.maxFinishedBytes)) {
		oldest := r.finished.Front().Value.(*activeRun)
		r.removeLocked(oldest)
		evicted = append(evicted, oldest)
	}
	r.mu.Unlock()
	for _, oldest := range evicted {
		oldest.disposeContent()
	}
}

// stopRetireTimerLocked stops the run's retention timer; the caller holds registry.mu.
func (r *activeRun) stopRetireTimerLocked() {
	if r.retireTimer != nil {
		r.retireTimer.Stop()
		r.retireTimer = nil
	}
}

func (r *activeRun) state() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// snapshot is the run's status and times read together under mu.
func (r *activeRun) snapshot() RunState {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := RunState{Status: r.status, StartedAt: r.started}
	if !r.finishedAt.IsZero() {
		state.FinishedAt = r.finishedAt.UTC()
	}
	return state
}

func (r *activeRun) summary() runSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	return runSummary{TurnID: r.turnID, StartedAt: r.startedAt, Status: r.status, Source: r.source, Caller: r.caller}
}

// subscribe attaches a client to the run's event stream.
//
// Invariant: the queue sees one gap-free, duplicate-free stream, in the order the run
// published it. For a running run the queue is registered, and the point P of the
// stream its snapshot describes is captured (latest message, content length, interaction,
// retry and usage state), in one critical section of r.mu. Every event published after P
// reaches the queue while it is holding, so it is parked in order; every event before P is
// part of the captured state. The snapshot (content read, marshal) is then built without
// r.mu, and release queues it first, then the small state frames, then the parked events,
// all under the queue's own lock.
func (r *activeRun) subscribe() *eventQueue {
	pending := r.beginSubscribe()
	pending.finish()
	return pending.queue
}

// pendingSubscribe is a subscriber registered at a point P whose snapshot is not built yet.
type pendingSubscribe struct {
	run      *activeRun
	queue    *eventQueue
	running  bool
	message  *webUIMessage
	fallback *streamEvent
	cache    *runContentCache
	length   int
	state    []streamEvent
}

func (r *activeRun) beginSubscribe() *pendingSubscribe {
	queue := newEventQueue(r.registry.maxQueue)
	pending := &pendingSubscribe{run: r, queue: queue}
	r.mu.Lock()
	defer r.mu.Unlock()

	summary, _ := makeSSEEvent("run", runSummary{TurnID: r.turnID, StartedAt: r.startedAt, Status: r.status, Source: r.source, Caller: r.caller})
	queue.push(summary, false)
	if r.status != "running" {
		if r.inputAcceptedEvent != nil {
			queue.push(*r.inputAcceptedEvent, false)
		}
		if r.steerStateEvent != nil {
			queue.push(*r.steerStateEvent, false)
		}
		if r.latestUsage != nil {
			queue.push(*r.latestUsage, false)
		}
		for _, event := range r.terminal {
			queue.push(event, event.name == "ui.message" || event.name == "completed")
		}
		return pending
	}

	pending.running = true
	queue.startHold()
	r.subscribers[queue] = struct{}{}
	if r.latestMessage != nil {
		message := *r.latestMessage
		message.Parts = append([]webui.Part(nil), message.Parts...)
		message.ResponseIDs = slices.Clone(message.ResponseIDs)
		pending.message = &message
		if !r.contentFinal && r.content != nil && message.Text == "" {
			pending.cache = r.content
			pending.cache.Pin()
			pending.length = pending.cache.Length()
		}
	}
	pending.fallback = r.latest
	if r.inputAcceptedEvent != nil {
		pending.state = append(pending.state, *r.inputAcceptedEvent)
	}
	if r.steerStateEvent != nil {
		pending.state = append(pending.state, *r.steerStateEvent)
	}
	if r.interactionKnown {
		var interaction any
		if r.pendingInteraction != nil {
			copy := r.pendingInteraction.Clone()
			interaction = &copy
		}
		if event, err := makeSSEEvent("interaction", map[string]any{"turn_id": r.turnID, "pending": interaction}); err == nil {
			pending.state = append(pending.state, event)
		}
	}
	if r.providerRetry != nil {
		if event, err := makeSSEEvent("provider_retry", map[string]any{"turn_id": r.turnID, "waiting": r.providerRetry}); err == nil {
			pending.state = append(pending.state, event)
		}
	}
	if r.asyncState != nil {
		if event, err := makeSSEEvent("async_state", asyncStatePayload(r.turnID, *r.asyncState)); err == nil {
			pending.state = append(pending.state, event)
		}
	}
	if r.waitSeq > 0 {
		if event, err := makeSSEEvent("wait_controls", r.waitControlsPayloadLocked()); err == nil {
			pending.state = append(pending.state, event)
		}
	}
	if r.latestUsage != nil {
		pending.state = append(pending.state, *r.latestUsage)
	}
	return pending
}

// finish builds the snapshot outside r.mu and releases the held events behind it.
func (p *pendingSubscribe) finish() {
	if !p.running {
		return
	}
	defer p.cache.Unpin()
	var snapshot *streamEvent
	if p.message != nil {
		message := *p.message
		if p.cache != nil {
			injectContent(&message, p.cache.SnapshotPrefix(p.length))
		}
		if event, err := makeSSEEvent("ui.message", map[string]any{"message": message}); err == nil {
			snapshot = &event
		}
	}
	if snapshot == nil {
		snapshot = p.fallback
	}
	p.queue.release(snapshot, p.state)
}

func (r *activeRun) detach(queue *eventQueue) {
	r.mu.Lock()
	delete(r.subscribers, queue)
	r.mu.Unlock()
	queue.close()
}

func (r *activeRun) publishMessage(message webUIMessage) error {
	// Encoding a large message takes milliseconds and only needs the previous one, so
	// it runs outside the lock. If another writer replaced the previous message in
	// between, the frames are built again under the lock against the current one.
	r.mu.Lock()
	if r.status != "running" {
		r.mu.Unlock()
		return errors.New("run is not active")
	}
	previous := r.latestMessage
	r.mu.Unlock()
	frames, err := messageFrames(previous, message)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" {
		return errors.New("run is not active")
	}
	if r.latestMessage != previous {
		if frames, err = messageFrames(r.latestMessage, message); err != nil {
			return err
		}
	}
	latestMessage := message
	latestMessage.ResponseIDs = slices.Clone(message.ResponseIDs)
	r.latestMessage = &latestMessage
	for _, event := range frames {
		for queue := range r.subscribers {
			if !queue.push(event, event.name == "ui.message") {
				delete(r.subscribers, queue)
			}
		}
	}
	return nil
}

// messageFrames returns the SSE frames that take a client from previous to message
// (the whole message when there is no previous one).
func messageFrames(previous *webUIMessage, message webUIMessage) ([]streamEvent, error) {
	var updates []webui.StreamEvent
	if previous == nil {
		updates = []webui.StreamEvent{{Name: "ui.message", Data: map[string]any{"message": message}}}
	} else {
		updates = webui.Increments(*previous, message)
	}
	frames := make([]streamEvent, 0, len(updates))
	for _, update := range updates {
		event, err := makeSSEEvent(update.Name, update.Data)
		if err != nil {
			return nil, err
		}
		frames = append(frames, event)
	}
	return frames, nil
}

func (r *activeRun) setContentCache(cache *runContentCache) {
	r.mu.Lock()
	r.content = cache
	r.mu.Unlock()
}

func (r *activeRun) setModelSelection(selection session.ModelSelection) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelSelection = selection
	r.modelSelectionKnown = true
}

func (r *activeRun) setPartialContentPath(path string) {
	r.mu.Lock()
	cache := r.content
	r.mu.Unlock()
	if cache != nil {
		cache.SetPartialPath(path)
	}
}

func (r *activeRun) cacheContent(delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	cache := r.content
	r.mu.Unlock()
	if cache != nil {
		cache.Append(delta)
	}
}

// contentLength is the bytes of streamed text the run's content cache holds.
func (r *activeRun) contentLength() int {
	r.mu.Lock()
	cache := r.content
	r.mu.Unlock()
	return cache.Length()
}

// rewindContent drops the streamed text cached after it held n bytes.
func (r *activeRun) rewindContent(n int) {
	r.mu.Lock()
	cache := r.content
	r.mu.Unlock()
	cache.Rewind(n)
}

func (r *activeRun) currentMessage() *webUIMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latestMessage == nil {
		return nil
	}
	message := r.snapshotMessageLocked()
	return &message
}

func (r *activeRun) snapshotMessageLocked() webUIMessage {
	message := *r.latestMessage
	message.Parts = slices.Clone(message.Parts)
	message.ResponseIDs = slices.Clone(message.ResponseIDs)
	if !r.contentFinal && r.content != nil && message.Text == "" {
		injectContent(&message, r.content.Snapshot())
	}
	return message
}

// injectContent puts the run's streamed text into message (whose Parts it owns).
// Because cached text carries no response-bound attribution, nonempty injection
// clears ResponseIDs so the snapshot never advertises partial provenance.
func injectContent(message *webUIMessage, text string) {
	message.Text = text
	if text == "" {
		return
	}
	message.ResponseIDs = nil
	textPart := -1
	for index := range message.Parts {
		if message.Parts[index].Type == "text" {
			textPart = index
			break
		}
	}
	if textPart < 0 {
		message.Parts = append(message.Parts, webui.Part{Type: "text"})
		textPart = len(message.Parts) - 1
	}
	message.Parts[textPart].Text = text
}

func (r *activeRun) setCommittedMessage(message webUIMessage) {
	r.mu.Lock()
	if r.status != "running" {
		r.mu.Unlock()
		return
	}
	message.Parts = append([]webui.Part(nil), message.Parts...)
	message.ResponseIDs = slices.Clone(message.ResponseIDs)
	// A truncated cache holds only the start of the text plus a marker; the committed
	// message must never take that in place of the real text.
	if message.Text == "" && r.content != nil && !r.content.Truncated() {
		if text := r.content.Snapshot(); text != "" {
			message.Text = text
			message.ResponseIDs = nil
			if len(message.Parts) == 0 {
				message.Parts = []webui.Part{{Type: "text", Text: text}}
			} else if message.Parts[0].Type == "text" {
				message.Parts[0].Text = text
			}
		}
	}
	r.latestMessage = &message
	r.contentFinal = true
	cache := r.content
	r.mu.Unlock()
	if cache != nil {
		cache.Close(true)
	}
}

func (r *activeRun) disposeContent() {
	r.mu.Lock()
	cache := r.content
	r.content = nil
	r.liveImages = nil
	r.liveImagesBytes = 0
	r.liveImageOrder = nil
	r.mu.Unlock()
	if cache != nil {
		cache.Close(true)
	}
}

func (r *activeRun) pushToSubscribersLocked(event streamEvent) {
	snapshot := event.name == "ui.message"
	for queue := range r.subscribers {
		if !queue.push(event, snapshot) {
			delete(r.subscribers, queue)
		}
	}
}

func (r *activeRun) publish(name string, data any) error {
	event, err := makeSSEEvent(name, data)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if name == "ui.message" {
		r.latest = &event
	}
	if name == "usage" {
		r.latestUsage = &event
	}
	r.pushToSubscribersLocked(event)
	r.mu.Unlock()
	return nil
}

func (r *activeRun) finish(status string, terminal []streamEvent) {
	if r.interactions != nil {
		r.interactions.Cancel("The run ended before the draft was answered.")
	}
	r.mu.Lock()
	stuck := r.pendingInteraction
	r.mu.Unlock()
	if stuck != nil {
		r.setPendingInteraction(nil, &tools.InteractionEnd{InteractionID: stuck.ID, Tool: stuck.Tool, Outcome: tools.InteractionCancelled})
	}
	r.mu.Lock()
	if r.status != "running" {
		r.mu.Unlock()
		return
	}
	for _, entry := range r.waitEntries {
		if entry.state == waitStateActive {
			entry.state = waitStateSettled
		}
	}
	r.activeWaitOrder = nil
	r.waitConversationActive = false
	r.awaitingReply = false
	r.status = status
	r.registry.runningAll.Add(-1)
	if r.source == "" {
		r.registry.running.Add(-1)
	}
	r.providerRetry = nil
	r.finishedAt = time.Now()
	r.terminal = append([]streamEvent(nil), terminal...)
	for _, event := range terminal {
		if event.name == "ui.message" {
			r.latest = &event
		}
		if event.name == "usage" {
			r.latestUsage = &event
		}
		for queue := range r.subscribers {
			if !queue.push(event, event.name == "ui.message" || event.name == "completed") {
				delete(r.subscribers, queue)
			}
		}
	}
	close(r.done)
	// A finished run never reads its streamed text again (beginSubscribe replays the
	// terminal events; a pending subscriber pinned the cache), so it is released now
	// instead of when the run is retired.
	cache := r.content
	r.content = nil
	retained := r.retainedBytesLocked()
	r.mu.Unlock()
	if cache != nil {
		cache.Close(true)
	}
	r.registry.onRunFinished(r, retained)
}

// retainedBytesLocked estimates the bytes a finished run keeps for reattachment: its live
// tool images, the events beginSubscribe replays and the latest message. The caller holds r.mu.
func (r *activeRun) retainedBytesLocked() int64 {
	total := r.liveImagesBytes
	for _, event := range []*streamEvent{r.inputAcceptedEvent, r.steerStateEvent, r.latestUsage} {
		if event != nil {
			total += int64(len(event.frame))
		}
	}
	for _, event := range r.terminal {
		total += int64(len(event.frame))
	}
	if r.latestMessage != nil {
		total += int64(len(r.latestMessage.Text))
		for _, part := range r.latestMessage.Parts {
			total += int64(len(part.Text))
		}
	}
	return total
}

func (r *activeRun) stop() stopRunResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" || r.completing {
		return stopRunResult{}
	}
	r.cancel()
	return stopRunResult{Stopped: true, TurnID: r.turnID}
}

// claimCompletion decides, once, the race between a stop and the successful end of the run.
// It reports true when the run is still running and no stop has cancelled it: the claim is
// then taken, and a later stop neither cancels the run nor reports stopping it. It reports
// false when the stop (or the end of the run) came first. It only flips a flag under the run
// mutex; the caller does its slow work after it returns.
func (r *activeRun) claimCompletion() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status != "running" || r.completing || r.ctx.Err() != nil {
		return false
	}
	r.completing = true
	return true
}

func (r *activeRun) context() context.Context {
	return r.ctx
}

func makeSSEEvent(name string, data any) (streamEvent, error) {
	if name == "" || strings.ContainsAny(name, "\r\n") {
		return streamEvent{}, errors.New("invalid SSE event name")
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return streamEvent{}, fmt.Errorf("encode SSE event data: %w", err)
	}
	frame := make([]byte, 0, len(name)+len(payload)+16)
	frame = append(frame, "event: "...)
	frame = append(frame, name...)
	frame = append(frame, '\n')
	frame = append(frame, "data: "...)
	frame = append(frame, payload...)
	frame = append(frame, '\n', '\n')
	return streamEvent{name: name, frame: frame}, nil
}
