package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/tracing"
)

// MidStreamRetry sends a response again when its stream broke after the provider's first
// event and before the response was committed (provider_retry.mid_stream_retries). The
// broken attempt's partial turn is closed uncommitted, so nothing of it reaches the
// transcript, and no call it named has run: calls run only after the commit.
type MidStreamRetry struct {
	// MaxRetries is how many times one response may be sent again; 0 never does.
	MaxRetries int
	// Retryable reports whether a stream error may be retried. A stream that ended with no
	// error before response.completed always may; nil retries only that.
	Retryable func(error) bool
	// Wait is the wait before retry number attempt (0 for the first) after err, and the
	// provider status that caused it (0 for none). Nil retries at once.
	Wait func(attempt int, err error) (time.Duration, int)
	// OnRetry, when set, is told about each retry before its wait; the app logs it.
	OnRetry func(wait responses.RetryWait, cause error)
	// Sleep waits for d or until ctx ends; nil uses a timer. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// sendModelRequest sends request as the response of round, and sends it again, under a turn
// id of its own, while midStreamRetryAllowed allows it.
func (r *Runner) sendModelRequest(ctx context.Context, run *runRounds, round int, responseTurnID string, request json.RawMessage) (RunResult, error) {
	turnID := responseTurnID
	for attempt := 0; ; attempt++ {
		roundCtx, roundSpan := tracing.StartModelRequest(ctx, r.settings.Model, round)
		responseResult, err := r.runResponse(roundCtx, request, run.sessionTurn, int64(round+1), turnID, run.options)
		tracing.EndModelRequest(roundSpan, responseResult.Event, err)
		if !midStreamRetryAllowed(ctx, err, responseResult, run.options, attempt) {
			return responseResult, err
		}
		if waitErr := waitMidStreamRetry(ctx, run, round, attempt, err); waitErr != nil {
			// The run was stopped during the wait: report the stop, not the broken stream.
			return responseResult, waitErr
		}
		if run.options.OnStreamReset != nil {
			run.options.OnStreamReset()
		}
		// A fresh id: the broken attempt's staging directory must not be reused.
		turnID = fmt.Sprintf("%s-stream-retry-%d", responseTurnID, attempt+1)
	}
}

// midStreamRetryAllowed reports whether a response attempt that failed after the provider's
// first event may be sent again. Never when the attempt was committed or its own handling
// failed (a response.failed or error event included), when the run was stopped, when the
// stream went idle (it may be a model that is still thinking), for a context overflow, or
// once the retries are used up.
func midStreamRetryAllowed(ctx context.Context, err error, result RunResult, options RunOptions, attempt int) bool {
	retry := options.MidStreamRetry
	if err == nil || retry == nil || attempt >= retry.MaxRetries || !result.providerEventDelivered || result.streamHandlerFailed {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var failed *ResponseFailedError
	var idle interface{ IdleTimeout() time.Duration }
	if errors.As(err, &failed) || errors.As(err, &idle) {
		return false
	}
	if compaction := options.AutomaticCompaction; compaction != nil && compaction.Overflow != nil && IsContextOverflow(err, compaction.Overflow.Patterns) {
		return false
	}
	if errors.Is(err, errPrematureStreamEnd) {
		return true
	}
	return retry.Retryable != nil && retry.Retryable(err)
}

// waitMidStreamRetry announces a mid-stream retry (the log, the memory trace and the run's
// retry notifier, which is cleared when the wait ends however it ends) and waits for it.
func waitMidStreamRetry(ctx context.Context, run *runRounds, round, attempt int, cause error) error {
	retry := run.options.MidStreamRetry
	var delay time.Duration
	status := 0
	if retry.Wait != nil {
		delay, status = retry.Wait(attempt, cause)
	}
	wait := responses.RetryWait{Attempt: attempt + 1, MaxRetries: retry.MaxRetries, Status: status, Delay: delay}
	if retry.OnRetry != nil {
		retry.OnRetry(wait, cause)
	}
	if run.trace.Enabled() {
		run.trace.Mark("provider-stream-retry", map[string]any{
			"round":       round,
			"attempt":     wait.Attempt,
			"max_retries": wait.MaxRetries,
			"status":      status,
			"wait_ms":     delay.Milliseconds(),
			"error":       cause.Error(),
		})
	}
	if notify := responses.RetryNotifierFrom(ctx); notify != nil {
		notify(&wait)
		defer notify(nil)
	}
	sleep := retry.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	return sleep(ctx, delay)
}

// sleepContext waits for d, or returns the context's error as soon as the run is stopped.
func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
