package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

var _ extension.AsyncHost = (*AsyncHost)(nil)

// nativeAsyncKinds are the kinds and results folders of the native tools' handles; an extension
// spec may name neither, so its driver and files never take a native tool's.
var nativeAsyncKinds = map[asyncmgr.Kind]bool{
	asyncKindExec: true, asyncKindToolSmith: true, asyncKindSubagent: true,
	asyncKindRemoteSubagent: true, asyncKindProfileMessage: true,
}

// extensionRun is one extension run that runs as a handle.
type extensionRun struct {
	id     string
	report *extension.AsyncReporter
	cancel context.CancelFunc
	done   chan struct{}

	// result is the run's result; it is set before done closes.
	result tools.Result

	mu     sync.Mutex
	reason string
	start  time.Time
	label  string

	// stopBound bounds the wait of AsyncHost.Close for the run (AsyncSpec.StopBound, else the
	// async stop_wait_ms).
	stopBound time.Duration
}

func (r *extensionRun) stopWith(reason string) {
	r.mu.Lock()
	if r.reason == "" {
		r.reason = reason
	}
	r.mu.Unlock()
	r.cancel()
}

func (r *extensionRun) stopReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reason
}

// ExtensionAsyncHost is h as the host of extension async runs: nil (an untyped nil interface)
// for a nil host, so an extension tool built without one runs its requests in the call.
func (h *AsyncHost) ExtensionAsyncHost() extension.AsyncHost {
	if h == nil {
		return nil
	}
	return h
}

// AttachExtensionAsync registers the driver of spec's kind once. The same spec again is a no-op;
// another spec of an attached kind, a native kind or results folder, or a kind the manager already
// has a driver for, is an error. A nil host attaches nothing.
func (h *AsyncHost) AttachExtensionAsync(spec extension.AsyncSpec) error {
	if h == nil {
		return nil
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	spec = spec.Normalized()
	kind := asyncmgr.Kind(spec.Kind)
	if nativeAsyncKinds[kind] {
		return fmt.Errorf("async kind %q is a native tool's", spec.Kind)
	}
	if nativeAsyncKinds[asyncmgr.Kind(spec.ResultsDir)] {
		return fmt.Errorf("async results folder %q is a native tool's", spec.ResultsDir)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if attached, ok := h.extDrivers[kind]; ok {
		if attached == spec {
			return nil
		}
		return fmt.Errorf("async kind %q is already attached with another spec", spec.Kind)
	}
	if err := h.manager.AddDriver(&extensionDriver{host: h, spec: spec}); err != nil {
		return err
	}
	if h.extDrivers == nil {
		h.extDrivers = map[asyncmgr.Kind]extension.AsyncSpec{}
	}
	h.extDrivers[kind] = spec
	return nil
}

// StartExtensionAsync runs req as a handle of spec's kind and blocks up to its wait (see
// extension.AsyncHost). The run gets a context of its own: only a stop, a lineage cancel or the
// end of the server ends it, never the end of the call. A nil host, or a call that cannot own
// handles, runs req in the call.
func (h *AsyncHost) StartExtensionAsync(ctx context.Context, spec extension.AsyncSpec, req extension.AsyncRequest) (tools.Result, error) {
	if req.Run == nil {
		return tools.ExecutionErrorResult(req.Execution.CallID, tools.StatusError, "internal_error", "async request has no run"), nil
	}
	owner, canHandle := handleOwner(req.Execution)
	if h == nil || !canHandle {
		return extension.RunAsyncInCall(ctx, req), nil
	}
	spec = spec.Normalized()
	h.mu.Lock()
	attached, ok := h.extDrivers[asyncmgr.Kind(spec.Kind)]
	h.mu.Unlock()
	if !ok || attached != spec {
		return tools.Result{}, fmt.Errorf("async kind %q is not attached with this spec", spec.Kind)
	}
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The run id could not be created",
			tools.Information{Key: "system_error", Value: err.Error()}), nil
	}
	id := spec.IDPrefix + hex.EncodeToString(random)
	label := req.Label
	if label == "" {
		label = spec.Noun
	}
	stopBound := spec.StopBound
	if stopBound <= 0 {
		stopBound = time.Duration(h.Config().StopWaitMs) * time.Millisecond
	}
	// The run keeps the values of the call and drops only its cancellation: it must outlive it.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	report := extension.NewAsyncReporter(func() { h.manager.MarkRunning(id) })
	run := &extensionRun{id: id, report: report, cancel: cancel, done: make(chan struct{}), start: time.Now(), label: label, stopBound: stopBound}
	// The run is recorded before it is registered: Close refuses the runs that come later, and
	// a registration made after Close would leave a handle nothing ever completes.
	if !h.adoptExtensionRun(run) {
		cancel()
		res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The server is shutting down")
		res.Msg = "the server is shutting down"
		return res, nil
	}
	registration := asyncmgr.Registration{ID: id, Owner: owner, Kind: asyncmgr.Kind(spec.Kind), Label: label, Tags: req.Tags, Queued: req.Queued, Lineage: RunLineageOf(ctx)}
	if err := h.manager.Register(registration); err != nil {
		h.dropExtensionRun(id)
		cancel()
		code := "spawn_failed"
		if errors.Is(err, asyncmgr.ErrCapacity) {
			code = "async_capacity_reached"
		}
		return tools.ExecutionErrorResult("", tools.StatusError, code, err.Error()), nil
	}
	go h.runExtension(runCtx, spec, run, req.Run)

	// A user release ends this wait only: the run goes on as a handle and is read with async.
	finished, settlement, err := h.blockWaitControl(ctx, req.Execution, req.Execution.CallID, h.extensionBlock(spec, req), run.done)
	if err != nil {
		return tools.Result{}, err
	}
	if finished {
		h.manager.MarkRead(owner, id)
		res := run.result
		applyUserReleasedWait(&res, settlement, id, true)
		return res, nil
	}
	state := asyncmgr.StateRunning
	if _, live, _, ok := h.manager.LiveInfo(owner, id); ok && live == asyncmgr.StateQueued {
		state = asyncmgr.StateQueued
	}
	res := tools.Result{
		Head: []tools.Information{{Key: "run", Value: id}},
		Body: h.latestText(owner, id),
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: string(state), Ref: id},
	}
	applyUserReleasedWait(&res, settlement, id, false)
	return res, nil
}

// runExtension is the goroutine of one run: it runs work, saves the rendered result, completes the
// handle and only then drops the run, so Close cannot miss it. done closes last, after the result
// is set and the signal is queued.
func (h *AsyncHost) runExtension(ctx context.Context, spec extension.AsyncSpec, run *extensionRun, work func(context.Context, *extension.AsyncReporter) extension.AsyncOutcome) {
	defer close(run.done)
	defer run.cancel()
	// A panic in the work fails the handle instead of taking the server down; registered after
	// close(run.done), so it runs first and the result is set before done closes.
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		slog.Error("async run failed inside the server", "run", run.id, "kind", spec.Kind, "panic", recovered)
		res := tools.ExecutionErrorResult("", tools.StatusError, "internal_error", "The run failed inside the server",
			tools.Information{Key: "system_error", Value: fmt.Sprint(recovered)})
		res.Retry = true
		run.result = res
		summaryText, _ := tools.Render(res)
		_, _ = h.manager.Complete(run.id, asyncmgr.Result{State: asyncmgr.StateFailed, Code: res.Error, Reason: "internal error", Summary: oneLine(summaryText)})
		h.dropExtensionRun(run.id)
	}()
	outcome := work(ctx, run.report)
	run.result = outcome.Result
	stored, _ := tools.Render(outcome.Result)
	result := extensionAsyncResult(outcome, stored, run.stopReason())
	if result.Ref, result.RefError = h.saveResult(spec.ResultsDir, run.id, stored); result.Ref != "" {
		result.Bytes = int64(len(stored))
	}
	_, _ = h.manager.Complete(run.id, result)
	h.dropExtensionRun(run.id)
}

// extensionAsyncResult maps a run's outcome to the handle's record: the state the run chose, else
// stopped after a stop, failed for an error result, done otherwise; ok is the run's, else whether
// the result succeeded; the summary is the run's, else the rendered result.
func extensionAsyncResult(outcome extension.AsyncOutcome, stored, stopReason string) asyncmgr.Result {
	res := outcome.Result
	result := asyncmgr.Result{Code: outcome.Code, Reason: outcome.Reason, Summary: outcome.Summary, Detail: outcome.Detail, Trace: outcome.Trace}
	switch outcome.State {
	case extension.AsyncStateDone, extension.AsyncStateFailed, extension.AsyncStateStopped, extension.AsyncStateTimedOut:
		result.State = asyncmgr.State(outcome.State)
	case "":
		switch {
		case stopReason != "":
			result.State = asyncmgr.StateStopped
		case res.Error != "":
			result.State = asyncmgr.StateFailed
		default:
			result.State = asyncmgr.StateDone
		}
	default:
		result.State = asyncmgr.StateFailed
		if result.Reason == "" {
			result.Reason = fmt.Sprintf("the run reported the unknown state %q", outcome.State)
		}
	}
	result.OK = res.Error == ""
	if outcome.OK != nil {
		result.OK = *outcome.OK
	}
	if result.Code == "" {
		result.Code = res.Error
	}
	if result.Reason == "" && result.State == asyncmgr.StateStopped {
		result.Reason = stopReason
	}
	if result.Summary == "" {
		result.Summary = stored
	}
	return result
}

// extensionBlock is how long a start blocks: the request's wait, else the spec's default, which a
// call other calls of its response wait behind replaces by async default_wait_ms (agentWait).
func (h *AsyncHost) extensionBlock(spec extension.AsyncSpec, req extension.AsyncRequest) time.Duration {
	var arguments map[string]any
	if req.WaitMs != nil {
		arguments = map[string]any{"wait_ms": *req.WaitMs}
	}
	return agentWait(h.Config(), arguments, spec.DefaultWaitMs, req.Execution.BatchWaiting)
}

// adoptExtensionRun records a run before its goroutine starts, so Close sees every run it has to
// wait for. It reports false when the host is already closing, in which case no run may start.
func (h *AsyncHost) adoptExtensionRun(run *extensionRun) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.extRuns == nil {
		h.extRuns = map[string]*extensionRun{}
	}
	h.extRuns[run.id] = run
	return true
}

func (h *AsyncHost) dropExtensionRun(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.extRuns, id)
}

func (h *AsyncHost) extensionRun(id string) *extensionRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.extRuns[id]
}

// waitExtensionRuns waits for the extension-run goroutines Close just stopped, each within its
// stop bound, so a run that ignores its context cannot hang the shutdown.
func (h *AsyncHost) waitExtensionRuns() {
	h.mu.Lock()
	runs := make([]*extensionRun, 0, len(h.extRuns))
	for _, run := range h.extRuns {
		runs = append(runs, run)
	}
	h.mu.Unlock()
	for _, run := range runs {
		if run.stopBound <= 0 {
			continue
		}
		timer := time.NewTimer(run.stopBound)
		select {
		case <-run.done:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// extensionDriver is the async driver of one extension kind: it stops a live run and shows its
// progress and detail. The run reports its own end.
type extensionDriver struct {
	host *AsyncHost
	spec extension.AsyncSpec
}

// extensionProgress is the latest cursor of an extension handle: the progress version shown last
// and when it was first shown.
type extensionProgress struct {
	version uint64
	shownAt time.Time
}

func (d *extensionDriver) Kind() asyncmgr.Kind { return asyncmgr.Kind(d.spec.Kind) }

func (d *extensionDriver) Stop(id, reason string) {
	if run := d.host.extensionRun(id); run != nil {
		run.stopWith(reason)
	}
}

func (d *extensionDriver) latest(id string, info latestInfo, prev any, cfg asyncmgr.Config, now time.Time) (string, any) {
	run := d.host.extensionRun(id)
	if run == nil {
		return "", prev
	}
	head := fmt.Sprintf("%s %s", info.state, latestAge(now.Sub(info.started)))
	text, version := run.report.Latest()
	if version == 0 {
		return head + ", no progress yet", prev
	}
	// The progress is the run's current state, not a stream, so it is shown every time; a
	// progress shown before is marked so, unless the caller asked for the full tail again.
	next := any(&extensionProgress{version: version, shownAt: now})
	if seen, ok := prev.(*extensionProgress); ok && seen.version == version && !info.fullTail {
		head += ", no new progress since " + seen.shownAt.UTC().Format(time.RFC3339)
		next = prev
	}
	shown, cut := tailUTF8(text, int(cfg.LatestBytes))
	if cut {
		shown = earlierBytesMarker(int64(len(text)-len(shown))) + shown
	}
	return head + "\n" + shown, next
}

func (d *extensionDriver) Detail(id string, maxBytes int) string {
	if !strings.HasPrefix(id, d.spec.IDPrefix) {
		return ""
	}
	if run := d.host.extensionRun(id); run != nil {
		text := fmt.Sprintf("%s is running: %ds used", run.label, int64(time.Since(run.start).Seconds()))
		if detail := run.report.Detail(); detail != "" {
			text += "\n" + detail
		}
		text, _ = cutUTF8(text, int64(maxBytes))
		return text
	}
	data, err := os.ReadFile(d.host.resultPath(d.spec.ResultsDir, id))
	if err != nil {
		return ""
	}
	text, _ := cutUTF8(strings.TrimSpace(string(data)), int64(maxBytes))
	return text
}
