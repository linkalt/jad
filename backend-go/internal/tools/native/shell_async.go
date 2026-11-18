package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const (
	// shellSweepEvery spaces the age sweeps of one results folder.
	shellSweepEvery = 10 * time.Minute
	shellLabelBytes = 60
)

// shellAsyncSpec names what differs between the tools whose child process can outlive the
// call as a handle: tool_smith and exec.
type shellAsyncSpec struct {
	kind      asyncmgr.Kind
	idPrefix  string
	idPattern *regexp.Regexp
	// noun starts the "still running" line.
	noun        string
	labelPrefix string
	// resultsDir is the folder of finished results inside the async folder.
	resultsDir string
}

// shellRun is one child that runs as a handle.
type shellRun struct {
	watch  *outputWatch
	id     string
	cancel context.CancelFunc
	done   chan struct{}

	// result is the structured result; it is set before done closes.
	result tools.Result

	mu     sync.Mutex
	reason string
	start  time.Time
	label  string

	// stopBound is how long the stop of this run may take (shellStopBound); it bounds the
	// wait of AsyncHost.Close for the run to report its stop and for its goroutine.
	stopBound time.Duration
}

func (r *shellRun) stopWith(reason string) {
	r.mu.Lock()
	if r.reason == "" {
		r.reason = reason
	}
	r.mu.Unlock()
	r.cancel()
}

func (r *shellRun) stopReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reason
}

// shellResultPath is where the full result of run id is kept.
func (h *AsyncHost) shellResultPath(spec shellAsyncSpec, id string) string {
	return h.resultPath(spec.resultsDir, id)
}

// resultPath is where the full result of handle id is kept in the results folder dir of the
// async folder: one <id>.txt per handle, whatever the kind.
func (h *AsyncHost) resultPath(dir, id string) string {
	return filepath.Join(h.dir, dir, id+".txt")
}

// saveResult writes text to the result file of handle id in the results folder dir and returns
// its path. It returns "" when there is nothing to save or the file could not be written (the
// failure is logged, and a partial file is removed), so a ref is never given for a file that
// does not hold the text.
func (h *AsyncHost) saveResult(dir, id, text string) string {
	if text == "" {
		return ""
	}
	h.sweepResults(dir)
	path := h.resultPath(dir, id)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		if err = os.WriteFile(path, []byte(text), 0o600); err != nil {
			_ = os.Remove(path)
		}
	}
	if err != nil {
		slog.Warn("async result file not saved", "handle", id, "error", err)
		return ""
	}
	return path
}

// saveFinal saves the whole answer of a profile message or sub-agent (profileFinalText) in the
// results folder dir and sets result.Ref to the file; with Full it streams the answer
// from its source instead, behind the worktree line, and sets result.Bytes to the file's size.
// When the answer cannot be had whole (no file, or the fetch failed after it was started: the
// failure is logged and the partial file removed) Ref stays empty, and result.Cut stays what it
// was, true for an answer the source cut, so the delivered text is never presented as whole.
func (h *AsyncHost) saveFinal(dir, id string, outcome ProfileMessageOutcome, result *asyncmgr.Result) {
	if outcome.Full == nil {
		result.Ref = h.saveResult(dir, id, profileFinalText(outcome))
		return
	}
	prefix := ""
	if outcome.Worktree != nil && outcome.Worktree.Text != "" {
		prefix = outcome.Worktree.Text + "\n"
	}
	path, size, err := h.saveResultFrom(dir, id, prefix, outcome.Full.Fetch)
	if err != nil {
		slog.Warn("async full result not saved", "handle", id, "error", err)
		return
	}
	result.Ref, result.Bytes = path, size
}

// saveResultFrom writes prefix and then what fill writes to the result file of handle id in the
// results folder dir. The file appears under its name only when fill succeeded, so a ref is never
// given for a partial one. It returns the file's path and size.
func (h *AsyncHost) saveResultFrom(dir, id, prefix string, fill func(io.Writer) (int64, error)) (path string, size int64, err error) {
	h.sweepResults(dir)
	path = h.resultPath(dir, id)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", 0, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), id+".tmp-*")
	if err != nil {
		return "", 0, err
	}
	temp := file.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(temp)
		}
	}()
	if err = os.Chmod(temp, 0o600); err != nil {
		_ = file.Close()
		return "", 0, err
	}
	written, err := io.WriteString(file, prefix)
	if err == nil {
		var n int64
		n, err = fill(file)
		size = int64(written) + n
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp, path)
	}
	if err != nil {
		return "", 0, err
	}
	return path, size, nil
}

// attachShell registers the driver of the spec's kind once.
func (h *AsyncHost) attachShell(spec shellAsyncSpec) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shellDrivers[spec.kind] {
		return
	}
	if h.shellDrivers == nil {
		h.shellDrivers = map[asyncmgr.Kind]bool{}
	}
	h.shellDrivers[spec.kind] = true
	_ = h.manager.AddDriver(&shellDriver{host: h, spec: spec})
}

func (h *AsyncHost) shellRun(id string) *shellRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shellRuns[id]
}

// adoptShellRun records a run before its goroutine starts, so Close sees every run it has
// to wait for. It reports false when the host is already closing, in which case no run may
// start.
func (h *AsyncHost) adoptShellRun(run *shellRun) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.shellRuns == nil {
		h.shellRuns = map[string]*shellRun{}
	}
	h.shellRuns[run.id] = run
	return true
}

func (h *AsyncHost) dropShellRun(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.shellRuns, id)
}

// sweepShellResults sweeps the results folder of a shell kind; see sweepResults.
func (h *AsyncHost) sweepShellResults(spec shellAsyncSpec) { h.sweepResults(spec.resultsDir) }

// sweepResults removes result files older than the longest time the manager keeps a
// handle, at most once per shellSweepEvery for each folder.
func (h *AsyncHost) sweepResults(resultsDir string) {
	cfg := h.Config()
	days := max(cfg.RetentionDays, cfg.UnreadTTLDays)
	if days <= 0 {
		return
	}
	h.mu.Lock()
	if time.Since(h.shellSwept[resultsDir]) < shellSweepEvery {
		h.mu.Unlock()
		return
	}
	if h.shellSwept == nil {
		h.shellSwept = map[string]time.Time{}
	}
	h.shellSwept[resultsDir] = time.Now()
	h.mu.Unlock()
	dir := filepath.Join(h.dir, resultsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-asyncmgr.DaysDuration(days))
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// shellStopBound is how long a stopped child may take to end: SIGTERM, the kill grace, then
// SIGKILL and at most the kill deadline, or the drain of its output after it exited (the
// child's own defaults stand in for a zero deadline or drain).
func shellStopBound(settings sessionfs.NativeBashSettings) time.Duration {
	deadline := time.Duration(settings.KillDeadlineMs) * time.Millisecond
	if deadline <= 0 {
		deadline = bashKillDeadline
	}
	drain := time.Duration(settings.DrainAfterExitMs) * time.Millisecond
	if drain <= 0 {
		drain = bashDrainAfterExit
	}
	return time.Duration(settings.KillGraceMs)*time.Millisecond + deadline + drain
}

// built returns r.result when already built, or a temporary PreRendered adapter for
// unconverted tool_smith paths (removed in 8d).
func (r shellRunResult) built() tools.Result {
	if r.result.Meta.V != 0 {
		return r.result
	}
	return tools.Result{
		PreRendered: true,
		Body:        r.text,
		Meta:        tools.LegacyMeta(r.text),
	}
}

// startShellAsync runs the child as a handle of the async manager and blocks up to blockMs
// for it. run gets a context of its own: only a stop, the child's timeout or the end of the
// server ends it, never the end of the call.
func startShellAsync(ctx context.Context, host *AsyncHost, spec shellAsyncSpec, stopBound time.Duration, execution tools.ExecutionContext, label string, blockMs *int64, run func(context.Context) shellRunResult) (tools.Result, error) {
	callID := execution.CallID
	owner, _ := handleOwner(execution)
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The run id could not be created",
			tools.Information{Key: "system_error", Value: err.Error()}), nil
	}
	id := spec.idPrefix + hex.EncodeToString(random)
	// The run keeps the values of the call that started it and drops only its cancellation:
	// the child must outlive the call, but a group it leaves behind is still swept by the
	// run when the run ends (kill_children_on_run_end), so ChildGroups must reach it.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	watch := newOutputWatch()
	runCtx = withOutputWatch(runCtx, watch)
	handle := &shellRun{id: id, cancel: cancel, done: make(chan struct{}), start: time.Now(), label: label, watch: watch, stopBound: stopBound}
	// The run is recorded before it is registered: Close refuses the runs that come later,
	// and a registration made after Close would leave a handle nothing ever completes.
	if !host.adoptShellRun(handle) {
		cancel()
		res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The server is shutting down")
		res.Msg = "the server is shutting down"
		return res, nil
	}
	if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: owner, Kind: spec.kind, Label: label, Lineage: RunLineageOf(ctx)}); err != nil {
		host.dropShellRun(id)
		cancel()
		code := "spawn_failed"
		if errors.Is(err, asyncmgr.ErrCapacity) {
			code = "async_capacity_reached"
		}
		return tools.ExecutionErrorResult("", tools.StatusError, code, err.Error()), nil
	}
	host.sweepShellResults(spec)
	go func() {
		defer close(handle.done)
		defer cancel()
		// A panic in the run (template, staging, the script itself) must fail this handle, not
		// take the server down and leave the handle running: it is logged, completed as failed
		// and dropped. Registered after close(handle.done), so it runs first and the result is
		// set before done closes (P6BM-03).
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			slog.Error("async run failed inside the server", "run", id, "kind", string(spec.kind), "panic", recovered)
			res := tools.ExecutionErrorResult("", tools.StatusError, "internal_error", "The run failed inside the server",
				tools.Information{Key: "system_error", Value: fmt.Sprint(recovered)})
			res.Retry = true
			handle.result = res
			summaryText, _ := tools.Render(tools.ResultFormatV1, callID, res)
			_, _ = host.Manager().Complete(id, asyncmgr.Result{State: asyncmgr.StateFailed, Reason: "internal error", Summary: oneLine(summaryText)})
			host.dropShellRun(id)
		}()
		result := run(runCtx)
		res := result.built()
		handle.result = res
		stored, renderErr := tools.Render(execution.ResultFormat, callID, res)
		if renderErr != nil {
			stored = result.text
		}
		ref := host.shellResultPath(spec, id)
		if err := os.MkdirAll(filepath.Dir(ref), 0o700); err != nil || os.WriteFile(ref, []byte(stored), 0o600) != nil {
			ref = ""
		}
		outcome := shellAsyncResult(result, handle.stopReason(), int(host.Config().SummaryMaxBytes))
		outcome.Ref = ref
		// The signal is queued before done closes, so a call released by done finds it, and
		// the run leaves the map only once it is complete, so Close cannot miss it.
		_, _ = host.Manager().Complete(id, outcome)
		host.dropShellRun(id)
	}()

	timer := time.NewTimer(host.Config().BlockDuration(blockMs))
	defer timer.Stop()
	select {
	case <-handle.done:
	case <-timer.C:
	case <-ctx.Done():
		return tools.Result{}, ctx.Err()
	}
	select {
	case <-handle.done:
		host.Manager().MarkRead(owner, id)
		return handle.result, nil
	default:
	}
	latest := host.latestText(owner, id)
	info := []tools.Information{
		{Key: "run", Value: id},
		{Key: "state", Value: "running"},
	}
	if latest != "" {
		info = append(info, tools.Information{Key: "latest", Value: latest})
	}
	return tools.Result{
		Head: []tools.Information{{Key: "run", Value: id}},
		Body: latest,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "running"},
		V1: &tools.ResultOptions{
			Status:      tools.StatusOK,
			Summary:     fmt.Sprintf("%s %s is still running. Do not start it again: use the async tool with id %s to wait for the result (action wait), look at it (status) or stop it", spec.noun, id, id),
			Information: info,
		},
	}, nil
}

// shellLabel is the first line of the program, cut for the handle list.
func shellLabel(spec shellAsyncSpec, body string) string {
	label, cut := cutUTF8(oneLine(body), shellLabelBytes)
	if cut {
		label += "..."
	}
	return spec.labelPrefix + label
}

// shellAsyncResult maps a finished child to the unified result: a stop is stopped, a
// timeout is timed_out, a failure before or while starting is failed, any exit is done (ok
// when the code is 0 and no signal ended it). The summary is the program's answer, else the
// tail of its output.
func shellAsyncResult(run shellRunResult, stopReason string, summaryMax int) asyncmgr.Result {
	child := run.child
	if child == nil || child.spawnError != nil {
		return asyncmgr.Result{State: asyncmgr.StateFailed, Reason: "the program could not be started", Summary: oneLine(run.text), Cut: false}
	}
	text := child.output.text
	if run.answer != nil {
		text = run.answer.text
	}
	summary, cut := tailUTF8(text, summaryMax)
	result := asyncmgr.Result{Summary: summary, Cut: cut, Bytes: child.output.returnedBytes}
	if child.hasExitCode {
		result.Code = fmt.Sprint(child.exitCode)
	} else if child.signal != "" {
		result.Code = child.signal
	}
	switch {
	case child.timedOut:
		result.State = asyncmgr.StateTimedOut
	case child.aborted:
		result.State, result.Reason = asyncmgr.StateStopped, stopReason
	default:
		result.State = asyncmgr.StateDone
		result.OK = child.hasExitCode && child.exitCode == 0 && child.signal == ""
	}
	return result
}

// shellDriver is the async driver of one spec's kind: it stops a running child. The run
// reports its own end.
type shellDriver struct {
	host *AsyncHost
	spec shellAsyncSpec
}

func (d *shellDriver) Kind() asyncmgr.Kind { return d.spec.kind }

func (d *shellDriver) Stop(id, reason string) {
	if run := d.host.shellRun(id); run != nil {
		run.stopWith(reason)
	}
}

func (d *shellDriver) latest(id string, info latestInfo, prev any, cfg asyncmgr.Config, now time.Time) (string, any) {
	run := d.host.shellRun(id)
	if run == nil {
		return "", prev
	}
	return outputLatest(run.watch.get(), info, prev, cfg, now)
}

func (d *shellDriver) Detail(id string, maxBytes int) string {
	if !d.spec.idPattern.MatchString(id) {
		return ""
	}
	if run := d.host.shellRun(id); run != nil {
		return fmt.Sprintf("%s is running: %ds used", run.label, int64(time.Since(run.start).Seconds()))
	}
	data, err := os.ReadFile(d.host.shellResultPath(d.spec, id))
	if err != nil {
		return ""
	}
	text, _ := cutUTF8(strings.TrimSpace(string(data)), int64(maxBytes))
	return text
}
