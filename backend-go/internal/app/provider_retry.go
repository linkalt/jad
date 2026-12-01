package app

import (
	"log/slog"
	"time"

	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
)

// providerRetryConfig turns the session's provider_retry setting into the client's retry
// configuration and logs each retry, like the TypeScript backend's [provider-retry] line.
func providerRetryConfig(settings sessionfs.ProviderRetrySettings, logger *slog.Logger) openaiapi.RetryConfig {
	return openaiapi.RetryConfig{
		MaxRetries:   int(settings.MaxRetries),
		InitialDelay: time.Duration(settings.InitialDelayMS) * time.Millisecond,
		MaxDelay:     time.Duration(settings.MaxDelayMS) * time.Millisecond,
		OnRetry: func(event openaiapi.RetryEvent) {
			if logger == nil {
				return
			}
			logger.Warn("provider request retry",
				"attempt", event.Attempt,
				"max_retries", event.MaxRetries,
				"status", event.Status,
				"wait_ms", event.Delay.Milliseconds(),
			)
		},
	}
}

// midStreamRetry turns provider_retry.mid_stream_retries into the run's mid-stream retry,
// nil when it is 0. The waits are those of the opening request's retries, and each retry
// is logged.
func midStreamRetry(settings sessionfs.ProviderRetrySettings, logger *slog.Logger) *session.MidStreamRetry {
	if settings.MidStreamRetries <= 0 {
		return nil
	}
	config := providerRetryConfig(settings, nil)
	return &session.MidStreamRetry{
		MaxRetries: int(settings.MidStreamRetries),
		Retryable:  openaiapi.IsMidStreamRetryableError,
		Wait: func(attempt int, err error) (time.Duration, int) {
			return openaiapi.MidStreamRetryWait(config, attempt, err)
		},
		OnRetry: func(wait responses.RetryWait, cause error) {
			if logger == nil {
				return
			}
			logger.Warn("provider stream retry",
				"attempt", wait.Attempt,
				"max_retries", wait.MaxRetries,
				"status", wait.Status,
				"wait_ms", wait.Delay.Milliseconds(),
				"error", cause.Error(),
			)
		},
	}
}
