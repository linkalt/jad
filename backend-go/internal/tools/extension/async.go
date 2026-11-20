package extension

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"jad/backend-go/internal/tools"
)

// AsyncState is the terminal state an extension's async run reports (asyncmgr's terminal states
// a run can choose; lost is the manager's own).
type AsyncState string

const (
	AsyncStateDone     AsyncState = "done"
	AsyncStateFailed   AsyncState = "failed"
	AsyncStateStopped  AsyncState = "stopped"
	AsyncStateTimedOut AsyncState = "timed_out"
)

// asyncSegment is a kind, id prefix or results folder: one path segment the async manager's
// handle ids accept (asyncmgr idPattern), with no dot so it never names "." or "..".
var asyncSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// asyncIDRandomChars is the hex the host appends to IDPrefix; asyncIDMaxChars is the longest id
// the async manager accepts.
const (
	asyncIDRandomChars = 8
	asyncIDMaxChars    = 64
)

// AsyncSpec names what an extension tool's async runs share: the handle kind of the async
// manager and how its handles are named, labelled and saved.
type AsyncSpec struct {
	// Kind is the async manager kind of the handles (async list kind=...); a native kind is refused.
	Kind string
	// IDPrefix starts every handle id ("search_"); the host appends random hex.
	IDPrefix string
	// Noun names a run in its live detail ("Search"); empty: Kind.
	Noun string
	// LabelPrefix starts the label FormatAsyncLabel builds ("search: ").
	LabelPrefix string
	// ResultsDir is the folder of finished results inside the async folder; empty: Kind.
	ResultsDir string
	// DefaultBlockMs is how long a call that names no wait_ms blocks (0: async default_block_ms).
	// A call other calls of its response wait behind takes async default_block_ms instead.
	DefaultBlockMs int64
	// StopBound is how long a stopped run may take to report its end; it bounds the server's
	// shutdown wait for the run (0: async stop_wait_ms).
	StopBound time.Duration
}

// Validate reports why spec cannot name async handles.
func (spec AsyncSpec) Validate() error {
	switch {
	case !asyncSegment.MatchString(spec.Kind):
		return fmt.Errorf("async kind %q must be letters, digits, _ or -", spec.Kind)
	case !asyncSegment.MatchString(spec.IDPrefix):
		return fmt.Errorf("async id prefix %q must be letters, digits, _ or -", spec.IDPrefix)
	case len(spec.IDPrefix)+asyncIDRandomChars > asyncIDMaxChars:
		return fmt.Errorf("async id prefix %q is longer than %d bytes", spec.IDPrefix, asyncIDMaxChars-asyncIDRandomChars)
	case spec.ResultsDir != "" && !asyncSegment.MatchString(spec.ResultsDir):
		return fmt.Errorf("async results folder %q must be one segment of letters, digits, _ or -", spec.ResultsDir)
	case spec.DefaultBlockMs < 0:
		return fmt.Errorf("async default block of kind %q is negative", spec.Kind)
	case spec.StopBound < 0:
		return fmt.Errorf("async stop bound of kind %q is negative", spec.Kind)
	}
	return nil
}

// Normalized is spec with its defaults filled in: Noun and ResultsDir default to Kind.
func (spec AsyncSpec) Normalized() AsyncSpec {
	if spec.Noun == "" {
		spec.Noun = spec.Kind
	}
	if spec.ResultsDir == "" {
		spec.ResultsDir = spec.Kind
	}
	return spec
}

// FormatAsyncLabel is the handle label of a run: LabelPrefix and detail on one line. The async
// manager cuts it to its label limit.
func FormatAsyncLabel(spec AsyncSpec, detail string) string {
	return spec.LabelPrefix + oneLine(detail)
}

// AsyncOutcome is what a run ends with. Result is the call's result: the call that started the
// run returns it when the run ends within its block, and the host saves its rendered text as the
// handle's result file. The other fields fill the handle's record; zero values are derived.
type AsyncOutcome struct {
	Result tools.Result
	// State is the terminal state; empty: stopped after a stop, else failed for an error
	// Result, else done.
	State AsyncState
	// OK, when set, overrides the record's ok (only honoured for done); nil: Result succeeded.
	OK *bool
	// Code and Reason are the record's; an empty Code takes Result.Error, an empty Reason of a
	// stopped run takes the stop's reason.
	Code   string
	Reason string
	// Summary is the record's short form; empty: the rendered Result (cut by the manager).
	Summary string
	// Detail is the full result text kept in the record; Trace a reference for later inspection.
	Detail string
	Trace  string
}

// AsyncReporter is how a run reports while it runs: its latest progress (shown by async wait,
// list and status and by the call that started it), a live detail (async status), and the move
// from queued to running. It is safe for concurrent use, and every method of a nil reporter is a
// no-op.
type AsyncReporter struct {
	mu       sync.Mutex
	progress string
	version  uint64
	detail   string

	runningOnce sync.Once
	onRunning   func()
}

// NewAsyncReporter returns a reporter; onRunning, when set, is called once on the first
// MarkRunning, never while the reporter holds its lock.
func NewAsyncReporter(onRunning func()) *AsyncReporter {
	return &AsyncReporter{onRunning: onRunning}
}

// Progress replaces the run's latest progress text.
func (r *AsyncReporter) Progress(text string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.progress = text
	r.version++
	r.mu.Unlock()
}

// SetDetail replaces the run's live detail.
func (r *AsyncReporter) SetDetail(text string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.detail = text
	r.mu.Unlock()
}

// MarkRunning moves a run started queued (AsyncRequest.Queued) to running; later calls do nothing.
func (r *AsyncReporter) MarkRunning() {
	if r == nil {
		return
	}
	r.runningOnce.Do(func() {
		if r.onRunning != nil {
			r.onRunning()
		}
	})
}

// Latest is the last progress text and how many times it was set (0: never).
func (r *AsyncReporter) Latest() (text string, version uint64) {
	if r == nil {
		return "", 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.progress, r.version
}

// Detail is the last live detail ("" when none was set).
func (r *AsyncReporter) Detail() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.detail
}

// AsyncRequest is one async start.
type AsyncRequest struct {
	// Execution is the call's: its owner (SessionKey, or ProcessOwner with ProcessAsync) owns
	// the handle, and BatchWaiting shortens the default block.
	Execution tools.ExecutionContext
	// Label is the handle label (FormatAsyncLabel); empty: the spec's Noun.
	Label string
	// Tags is registration metadata of the handle.
	Tags []string
	// WaitMs is the call's wait (WaitArgument): nil takes the spec's default, zero or less
	// returns at once, a positive value is floored to min_block_ms; all within max_block_ms.
	WaitMs *int64
	// Queued starts the handle queued; the run calls MarkRunning when its work starts.
	Queued bool
	// Run does the work. Its context ends on a stop, a lineage cancel or the server's shutdown,
	// never when the call returns. It must return soon after its context ends.
	Run func(ctx context.Context, report *AsyncReporter) AsyncOutcome
}

// AsyncHost starts extension runs as handles of the async manager (native.AsyncHost).
type AsyncHost interface {
	// AttachExtensionAsync registers the kind of spec once; attaching the same spec again is a
	// no-op, and another spec of the same kind, or a native kind, is an error.
	AttachExtensionAsync(spec AsyncSpec) error
	// StartExtensionAsync runs req as a handle of an attached spec and blocks up to its wait:
	// the run's result when it ended, else a running result naming the handle (head run=<id>,
	// meta state running or queued, meta ref <id>). A call that cannot own handles runs req
	// in the call.
	StartExtensionAsync(ctx context.Context, spec AsyncSpec, req AsyncRequest) (tools.Result, error)
}

// AsyncRunner starts the async runs of one extension tool. A nil runner, or one bound to no
// host, runs every request in the call.
type AsyncRunner struct {
	host AsyncHost
	spec AsyncSpec
}

// BindAsync checks spec and, when host is set, attaches its kind. A nil host gives a runner
// that runs every request in the call.
func BindAsync(host AsyncHost, spec AsyncSpec) (*AsyncRunner, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	spec = spec.Normalized()
	if host != nil {
		if err := host.AttachExtensionAsync(spec); err != nil {
			return nil, err
		}
	}
	return &AsyncRunner{host: host, spec: spec}, nil
}

// Spec is the runner's normalized spec.
func (r *AsyncRunner) Spec() AsyncSpec {
	if r == nil {
		return AsyncSpec{}
	}
	return r.spec
}

// Start runs req as a handle of the runner's host, or in the call without one.
func (r *AsyncRunner) Start(ctx context.Context, req AsyncRequest) (tools.Result, error) {
	if req.Run == nil {
		return tools.ExecutionErrorResult(req.Execution.CallID, tools.StatusError, "internal_error", "async request has no run"), nil
	}
	if r == nil || r.host == nil {
		return RunAsyncInCall(ctx, req), nil
	}
	return r.host.StartExtensionAsync(ctx, r.spec, req)
}

// RunAsyncInCall runs req in the call and returns its result: the path of a call that has no
// async host or cannot own handles. Progress and MarkRunning go nowhere.
func RunAsyncInCall(ctx context.Context, req AsyncRequest) tools.Result {
	return req.Run(ctx, NewAsyncReporter(nil)).Result
}

// WaitArgument is the wait a start call asked for: wait_ms, or for a call that was not
// normalized (NormalizeAsyncWaitArguments) block_ms. Nil when neither is a safe integer.
func WaitArgument(arguments map[string]any) *int64 {
	key := "wait_ms"
	if _, has := arguments[key]; !has {
		key = "block_ms"
	}
	if value, ok := tools.SafeInteger(arguments[key]); ok {
		return &value
	}
	return nil
}

// NormalizeAsyncWaitArguments folds block_ms, the old name of a start tool's wait, into wait_ms
// and reads it as an integer of at least 0, on a copy of arguments.
func NormalizeAsyncWaitArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "wait_ms", "block_ms")
	tools.NormalizeIntMin(normalized, "wait_ms", 0)
	return normalized
}
