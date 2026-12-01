package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/outputcheck"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tracing"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

type webUIMessage = webui.Message

// runUsageSummaryReader reads usage from inside a run. Like the TypeScript run,
// the usage is republished after every committed response and after an
// automatic compaction, so a client sees the totals grow across tool rounds.
type runUsageSummaryReader interface {
	ReadRunUsageSummary(context.Context) (webui.UsageSummary, error)
}

func (h *Handler) executeRun(run *activeRun, runner RunSession, input json.RawMessage) {
	// The retry notifier rides in the context: the client that retries is shared by every
	// run, and only this run should show the wait.
	ctx := responses.WithRetryNotifier(run.context(), run.setProviderRetry)
	logger := logging.Or(h.logger).With(runLogAttrs(run)...)
	reference, profile, _ := strings.Cut(run.key, "\x00")
	// The span ends after every other deferred step, the panic recovery included, so it
	// carries the run's final status.
	var runErr error
	ctx, span := tracing.StartRun(ctx, reference, profile, run.turnID, run.source)
	defer func() { tracing.EndRun(span, run.state(), runErr) }()
	started := time.Now()
	logger.Info("run started")
	// The turn and message the run's user input was saved as, once it is saved.
	// A failure is kept beside the transcript under them, so it outlives the
	// run-state window. Run calls OnInputAccepted on this goroutine.
	var accepted *session.PersistedInput
	recordFailure := func(message string) {
		recordRunFailure(runner, accepted, run.turnID, message, logger)
	}
	// A panic in the provider, a tool or an observer must fail this run, not the
	// process. finish is idempotent, so a run that already ended keeps its status.
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("run panicked", slog.Any("panic", recovered), slog.String("stack", string(debug.Stack())))
			closeSteerAndFinalize(run, logger)
			message := clientRunErrorMessage(fmt.Errorf("internal error"))
			recordFailure(message)
			run.finish("failed", failureEvents(message))
		}
		logger.Info("run finished", slog.String("status", run.state()), slog.Float64("duration_ms", durationMS(time.Since(started))))
	}()
	defer h.watchAsyncState(run, reference, profile)()
	timestamp := time.Now().Local().Format("3:04 PM")
	// No empty placeholder message is published: like the TypeScript run, the first
	// ui.message is the first visible change, so a client that attaches before any
	// output receives only the run summary.
	toolExecution := tools.ExecutionContext{}
	run.mu.Lock()
	toolExecution.RemoteHops = run.hops
	toolExecution.ChainDepth = run.depth
	toolExecution.RunNode = run.runNode
	run.mu.Unlock()
	if run.canRequestInteraction() && run.interactions != nil {
		toolExecution.RequestInteraction = run.interactions.Request
	}
	if run.canWaitControl() {
		toolExecution.WaitControl = run.waitControlHandler()
	}
	normalizedRun := webui.NewStreamingRun(run.turnID, timestamp)
	normalizedRun.SetHostedRawLimit(h.maxInlinePartBytes)
	emitter := newMessageStreamEmitter(h.toolStreamInterval, run.publishMessage)
	emitter.logger = logger
	defer emitter.discard()
	// The run's cost, from the pricing of the models that answered; its own meter (made by
	// Run) adds into this one, which the usage events report.
	meter := session.NewCostMeter(nil)
	ctx = session.WithCostMeter(ctx, meter)
	// Where the current response attempt began: a mid-stream retry (OnStreamReset) returns
	// the live message and the cached text there, keeping what earlier responses showed.
	// Every callback below runs on the runner's goroutine.
	markedContent := 0
	shownSinceMark := false
	result, err := runner.Run(ctx, input, session.RunOptions{
		TurnID:          run.turnID,
		ClientMessageID: run.clientMessageID,
		MemoryTrace:     h.memoryTrace,
		ToolExecution:   toolExecution,
		OutputFormat:    run.outputFormat,
		Plan:            run.plan,
		Tools:           run.tools,
		ExecutePlan:     run.executePlan,
		OnInputAccepted: func(input session.PersistedInput) {
			accepted = &input
			run.publishInputAccepted(input, logger)
		},
		Steer: run.steer,
		OnSteerStored: func(stored session.SteerStored) {
			run.publishSteerStored(stored, logger)
		},
		OnModelSelected: run.setModelSelection,
		OnSteerDroppedMessages: func(dropped []session.SteerMessage) {
			publishSteerDroppedMessages(run, dropped, logger)
		},
		OnTurnStarted: func(partialContentPath string) {
			run.setPartialContentPath(partialContentPath)
			normalizedRun.Mark()
			markedContent = run.contentLength()
			shownSinceMark = false
		},
		OnStreamReset: func() {
			normalizedRun.Rewind()
			run.rewindContent(markedContent)
			if !shownSinceMark {
				return
			}
			shownSinceMark = false
			// The snapshot still waiting shows the broken attempt: it is dropped, and the
			// message as it was before the attempt replaces what the clients were shown.
			emitter.discard()
			message := normalizedRun.Message("streaming")
			if message.Parts == nil {
				// An attempt in the run's first response leaves no part: a client reads
				// a message only when its parts are a list.
				message.Parts = []webui.Part{}
			}
			if err := emitter.push(message); err != nil {
				logger.Warn("failed to publish the message reset for a stream retry", slog.Any("error", err))
			}
		},
		OnResponseCommitted: func(event json.RawMessage, _ transcript.CommitResult) {
			if run.onCommitted != nil {
				run.onCommitted(event)
			}
			if err := emitter.flush(); err != nil {
				logger.Warn("failed to flush committed message", slog.Any("error", err))
			}
			run.setCommittedMessage(normalizedRun.Message("streaming"))
			publishRunUsage(run, runner, ctx, meter, logger)
		},
		OnUsageChanged: func() { publishRunUsage(run, runner, ctx, meter, logger) },
		OnHookReport: func(report session.HookReport) {
			if err := run.publish("hook_report", map[string]any{"turn_id": run.turnID, "event": report.Event, "trigger": report.Trigger, "report": report.Report}); err != nil {
				logger.Warn("failed to publish hook report", slog.Any("error", err))
			}
		},
		OnEvent: func(event responses.Event) error {
			if event.Type == "response.output_text.delta" {
				var payload struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(event.Raw, &payload) == nil {
					run.cacheContent(payload.Delta)
				}
			}
			message, changed := normalizedRun.Update(event.Raw)
			if !changed {
				return nil
			}
			shownSinceMark = true
			return emitter.push(message)
		},
		OnToolResultWithMeta: func(item json.RawMessage, meta *transcript.ToolMeta) {
			publishToolResult(run, normalizedRun, emitter, item, meta, runner, logger)
		},
	})
	// A run that failed before the session runner took its queue (a blocked prompt, a model
	// that did not load) never closed it: close it now via CloseMessages, so a later message
	// is refused and any unclosed entries are reported once, then finalize compact steer state.
	closeSteerAndFinalize(run, logger)
	runErr = err
	if err != nil {
		// Like the TypeScript run, a failed or stopped run drops the snapshot still
		// waiting in the coalescing window instead of publishing it: it describes
		// text the run never committed, and the terminal error follows.
		emitter.discard()
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			logger.Info("run aborted", slog.String("reason", abortReason(ctx)))
			run.finish("aborted", failureEvents("The run was stopped before it completed."))
			return
		}
		logger.Error("run failed", slog.Any("error", err))
		failure := clientRunErrorMessage(err)
		recordFailure(failure)
		run.finish("failed", failureEvents(failure))
		return
	}
	// The server time the whole turn was decided successful: after the runner, its tools,
	// steering and stop hooks are done, before any delivery record is written.
	completedAt := time.Now()
	if run.onResult != nil {
		run.onResult(result.Event)
	}
	message := normalizedRun.Complete(result.Event)
	var verdict *outputcheck.Verdict
	if run.outputValidator != nil {
		checked := outputcheck.Check(run.outputValidator, message.Text)
		verdict = &checked
	}
	terminal, err := encodeTerminalEvents(message, verdict)
	if err != nil {
		emitter.discard()
		logger.Error("run failed", slog.Any("error", err))
		failure := clientRunErrorMessage(err)
		recordFailure(failure)
		run.finish("failed", failureEvents(failure))
		return
	}
	terminal = recordDelivery(run, runner, result, message, verdict, terminal, completedAt, emitter, logger)
	// The terminal full message supersedes any append-only snapshot still waiting.
	emitter.discard()
	run.finish("completed", terminal)
}

// recordDelivery keeps the durable fact that the whole turn succeeded and returns the terminal
// frames to publish: the proof-bearing ones when the fact is visible, the given no-proof
// ones in every other case. It never fails the run: the run's outcome was decided by the
// runner, so a storage problem only loses the proof (logged) and a problem after the fact
// is published only loses its durability confirmation (logged).
//
// The proof is a claim on the successful ending (activeRun.claimCompletion) taken after every
// fallible preparation: a stop that came first wins and leaves no proof, and a stop that comes
// later does not cancel the finishing run. The claim is a flag only; the record is written
// outside every run lock.
func recordDelivery(run *activeRun, runner RunSession, result session.RunResult, message webUIMessage, verdict *outputcheck.Verdict, plain []streamEvent, completedAt time.Time, emitter *messageStreamEmitter, logger *slog.Logger) []streamEvent {
	recorder, ok := runner.(deliveryRecorder)
	if !ok || !deliveryEligible(result, run.turnID) {
		return plain
	}
	// The frames that carry the proof are built from the validated message and the time only,
	// before the claim: the time is a string, so the final frames cannot fail to encode
	// once the fact is published.
	proof := message
	proof.DeliveredAt = transcript.FormatDeliveredAt(completedAt)
	proofTerminal, err := encodeTerminalEvents(proof, verdict)
	if err != nil {
		logger.Warn("delivery proof not recorded: cannot encode the terminal message", slog.Any("error", err))
		return plain
	}
	if !run.claimCompletion() {
		return plain
	}
	// Nothing coalesced may publish while the record is written.
	emitter.discard()
	delivery, err := writeDelivery(recorder, run.turnID, completedAt)
	if err != nil {
		logger.Warn("failed to record turn delivery", slog.Bool("visible", delivery.Visible), slog.Any("error", err))
	}
	if !delivery.Visible {
		return plain
	}
	if delivery.Record.DeliveredAt.Equal(completedAt.UTC()) {
		return proofTerminal
	}
	// A record from an earlier attempt keeps its own time.
	proof.DeliveredAt = transcript.FormatDeliveredAt(delivery.Record.DeliveredAt)
	recorded, err := encodeTerminalEvents(proof, verdict)
	if err != nil {
		logger.Warn("delivery proof not published: cannot encode the terminal message", slog.Any("error", err))
		return plain
	}
	return recorded
}

// writeDelivery calls the recorder and turns a panic in it into an error: the run is over and
// must finish as completed, with no proof, not as a failed run.
func writeDelivery(recorder deliveryRecorder, turnID string, at time.Time) (result transcript.DeliveryResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = transcript.DeliveryResult{}, fmt.Errorf("delivery recorder panicked: %v", recovered)
		}
	}()
	return recorder.RecordDelivery(turnID, at)
}

// deliveryEligible reports whether the runner's result is a whole turn that ended in a finished
// answer attributable to the run: the turn it ran is this one, its last response was
// committed, that response is a completed one (not incomplete, failed or cancelled), and the run
// did not end because the user declined a draft. The outer event type alone is not enough:
// a response.incomplete is reported as response.completed, and a nonempty text is not proof.
func deliveryEligible(result session.RunResult, turnID string) bool {
	if turnID == "" || result.TurnID != turnID || result.Declined || result.Commit.LineHash == "" {
		return false
	}
	var envelope struct {
		Type     string `json:"type"`
		Response struct {
			Status string `json:"status"`
		} `json:"response"`
	}
	if json.Unmarshal(result.Event, &envelope) != nil || envelope.Type != "response.completed" {
		return false
	}
	return envelope.Response.Status == "" || envelope.Response.Status == "completed"
}

// publishRunUsage sends the session's usage summary, and cost_usd, what this run's priced
// responses cost so far, once there is one.
func publishRunUsage(run *activeRun, runner RunSession, ctx context.Context, meter *session.CostMeter, logger *slog.Logger) {
	reader, ok := runner.(runUsageSummaryReader)
	if !ok {
		return
	}
	usage, err := reader.ReadRunUsageSummary(ctx)
	if err != nil {
		logger.Warn("failed to read usage summary", slog.Any("error", err))
		return
	}
	payload := map[string]any{"usage": usage}
	if cost, priced := meter.Total(); priced > 0 {
		payload["cost_usd"] = cost
	}
	if err := run.publish("usage", payload); err != nil {
		logger.Warn("failed to publish usage summary", slog.Any("error", err))
	}
}

// subagentSnapshotter is implemented by a run session that can show the completed steps of
// a subagent's child. A session without one publishes subagent results as they are.
type subagentSnapshotter interface {
	SubagentSnapshot(webui.SubagentCall) *webui.SubagentSnapshot
}

// runErrorRecorder is implemented by a run session that keeps failed runs in a
// cache beside the transcript. A session without one simply records nothing.
type runErrorRecorder interface {
	RecordRunError(transcript.RunErrorEntry) error
}

// deliveryRecorder is implemented by a run session that can keep the durable fact that a run
// turn finished successfully, beside its transcript. A session without one records nothing,
// so its terminal frames carry no delivery time.
type deliveryRecorder interface {
	RecordDelivery(turnID string, at time.Time) (transcript.DeliveryResult, error)
}

// recordRunFailure keeps one failed run, never changing the run's outcome: a
// write problem is only logged. Nothing is recorded when the user input was not
// saved, since there is no turn for the failure to belong to.
func recordRunFailure(runner RunSession, accepted *session.PersistedInput, turnID, message string, logger *slog.Logger) {
	recorder, ok := runner.(runErrorRecorder)
	if !ok || accepted == nil {
		return
	}
	entry := transcript.RunErrorEntry{
		Turn:    accepted.SessionTurn,
		TurnID:  turnID,
		At:      time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Message: message,
	}
	if accepted.HasMessage {
		entry.MessageID = fmt.Sprintf("session-user-o%d", accepted.MessageOffset)
	}
	if err := recorder.RecordRunError(entry); err != nil {
		logger.Warn("failed to record run error", slog.Any("error", err))
	}
}

// providerStatusError is implemented by an error that carries the HTTP status a
// provider answered with.
type providerStatusError interface{ ProviderStatus() int }

// streamIdleError is implemented by an error for a provider stream that went silent.
type streamIdleError interface{ IdleTimeout() time.Duration }

// clientRunErrorMessage is the only description of a failed run a client gets:
// the provider's HTTP status when there was one, otherwise a generic line. The
// detail (a response body, a path, a tool server's message) stays in the server
// log. The wording matches the TypeScript backend.
// clientMessageError is an error whose ClientMessage holds nothing a client may not read.
type clientMessageError interface {
	ClientMessage() string
}

func clientRunErrorMessage(err error) string {
	var safe clientMessageError
	if errors.As(err, &safe) {
		return safe.ClientMessage()
	}
	// Its text holds only numbers the harness counted, so a client may read it.
	var tokenLimit *session.RunTokenLimitError
	if errors.As(err, &tokenLimit) {
		return tokenLimit.Error()
	}
	var costLimit *session.RunCostLimitError
	if errors.As(err, &costLimit) {
		return costLimit.Error()
	}
	var idle streamIdleError
	if errors.As(err, &idle) {
		return fmt.Sprintf("The model provider sent nothing for %s, so the run was ended. Details are in the server log.", idle.IdleTimeout().Round(time.Second))
	}
	var provider providerStatusError
	if errors.As(err, &provider) {
		if status := provider.ProviderStatus(); status >= 100 && status <= 599 {
			return fmt.Sprintf("The provider request failed (HTTP %d). Response details were withheld.", status)
		}
	}
	return "The run failed. Response details were withheld; check server logs for diagnostics."
}

func failureEvents(message string) []streamEvent {
	errorEvent, _ := makeSSEEvent("error", map[string]string{"message": message})
	doneEvent, _ := makeSSEEvent("done", struct{}{})
	return []streamEvent{errorEvent, doneEvent}
}

// encodeTerminalEvents ends a completed run. A run sent with output_format gets the verdict
// on its answer as the completed event's output member.
func encodeTerminalEvents(message webUIMessage, verdict *outputcheck.Verdict) ([]streamEvent, error) {
	uiEvent, err := makeSSEEvent("ui.message", map[string]any{"message": message})
	if err != nil {
		return nil, err
	}
	completed := map[string]any{"message": message, "committed": true}
	if verdict != nil {
		completed["output"] = verdict
	}
	completedEvent, err := makeSSEEvent("completed", completed)
	if err != nil {
		return nil, err
	}
	doneEvent, err := makeSSEEvent("done", struct{}{})
	if err != nil {
		return nil, err
	}
	return []streamEvent{uiEvent, completedEvent, doneEvent}, nil
}

// runLogAttrs identifies a run in the log by its session reference, profile and
// turn. The run key is "reference\x00profile"; an empty profile logs as "-".
func runLogAttrs(run *activeRun) []any {
	reference, profile, _ := strings.Cut(run.key, "\x00")
	if profile == "" {
		profile = "-"
	}
	return []any{slog.String("session", reference), slog.String("profile", profile), slog.String("turn", run.turnID)}
}

// abortReason names why a run's context ended, like the TypeScript
// "[agent-run] aborted ... reason=" line.
func abortReason(ctx context.Context) string {
	if cause := context.Cause(ctx); cause != nil {
		return cause.Error()
	}
	return "unspecified"
}

// publishToolResult shows a tool result the runner just settled: its inline images are kept
// for the live image route first, then the message part that counts them is published. One
// projection serves both, so the images are kept under the call id the part reports.
//
// meta is the tool metadata the runner settled with item (nil when it has none); it decides
// the part's status and, for a subagent call, which child the result describes.
//
// The result of a subagent call also carries the summary of its child (agent and the
// number of steps it has completed): a synchronous call settles after the child ended, so
// all of them are counted; a call that left the child running gets the count so far. Either
// way the summary says whether the result omits the child's last text
// (webui.SubagentSummaryOf), and the open message does not change as the child goes on. The steps are not published; the browser reads them from the subagent route
// when asked.
func publishToolResult(run *activeRun, streaming *webui.StreamingRun, emitter *messageStreamEmitter, item json.RawMessage, meta *transcript.ToolMeta, runner RunSession, logger *slog.Logger) {
	part, ok := streaming.ProjectToolResultWithMeta(item, meta)
	if !ok {
		return
	}
	if snapshotter, ok := runner.(subagentSnapshotter); ok {
		if call, isCall := streaming.ToolCall(part.CallID); isCall {
			if described, isSubagent := webui.SubagentCallOf(call, part); isSubagent {
				part.Subagent = webui.SubagentSummaryOf(described, snapshotter.SubagentSnapshot(described))
			}
		}
	}
	run.keepLiveImages(item, part)
	if err := emitter.push(streaming.AddToolResultPart(part)); err != nil {
		logging.Or(logger).Warn("failed to publish tool result", slog.Any("error", err))
	}
}
