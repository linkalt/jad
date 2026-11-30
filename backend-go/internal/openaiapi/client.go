package openaiapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"
	sdkresponses "github.com/openai/openai-go/v3/responses"
	streamresponses "jad/backend-go/internal/responses"
)

// defaultBaseURL is the OpenAI production API root used when Config.BaseURL is empty.
const defaultBaseURL = "https://api.openai.com/v1/"

// Config configures the OpenAI-compatible Responses API client.
type Config struct {
	APIKey     string
	BaseURL    string
	HTTPClient *http.Client
	// Retry, when set, replaces the SDK's own retries for the request that opens a
	// response stream. When nil the SDK's defaults apply, as before the setting existed.
	Retry *RetryConfig
	// IdleTimeout fails a call whose stream sends nothing for this long. Zero turns the
	// guard off.
	IdleTimeout time.Duration
	// ExtraHeaders are sent on every request, retries included. Invalid headers (see
	// ValidateExtraHeaders) make every Stream call fail before any request is sent.
	ExtraHeaders map[string]string
}

// Event and EventHandler remain aliases for the provider-neutral stream
// contract so callers of this adapter do not depend on SDK-specific types.
type Event = streamresponses.Event

type EventHandler = streamresponses.EventHandler

// Client adapts the OpenAI Go SDK's Responses streaming API to raw JSON events.
type Client struct {
	// responses is built with sdkresponses.NewResponseService rather than openai.NewClient
	// so the SDK's DefaultClientOptions never read OPENAI_BASE_URL, OPENAI_ORG_ID,
	// OPENAI_PROJECT_ID, OPENAI_CUSTOM_HEADERS and similar variables, which would leak
	// OpenAI settings into requests for other providers.
	responses *sdkresponses.ResponseService
	retry     *RetryConfig
	// idleTimeout is the longest a provider call may stay silent; zero means no limit.
	idleTimeout time.Duration
	// configErr is an invalid Config detected by NewClient; Stream returns it unsent.
	configErr error
	// sleep and random are replaced by tests so a retry wait costs no time.
	sleep  func(context.Context, time.Duration) error
	random func() float64
}

// NewClient creates a client. An empty APIKey falls back to the OPENAI_API_KEY
// environment variable (no other OPENAI_* variable is read); an empty BaseURL uses
// the OpenAI production URL.
func NewClient(config Config) *Client {
	options := make([]option.RequestOption, 0, 4)
	options = append(options, option.WithMiddleware(normalizeErrorBodyMiddleware))
	apiKey := config.APIKey
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey != "" {
		options = append(options, option.WithAPIKey(apiKey))
	}
	baseURL := config.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	options = append(options, option.WithBaseURL(baseURL))
	if config.HTTPClient != nil {
		options = append(options, option.WithHTTPClient(config.HTTPClient))
	}
	// The headers are copied into options here, so later changes to the caller's map
	// have no effect.
	configErr := ValidateExtraHeaders(config.ExtraHeaders)
	if configErr == nil {
		for _, name := range slices.Sorted(maps.Keys(config.ExtraHeaders)) {
			options = append(options, option.WithHeader(name, config.ExtraHeaders[name]))
		}
	}
	service := sdkresponses.NewResponseService(options...)
	return &Client{responses: &service, retry: config.Retry, idleTimeout: config.IdleTimeout, configErr: configErr, sleep: sleepContext, random: defaultRandom}
}

// normalizeErrorBodyMiddleware rewrites HTTP >= 400 JSON bodies whose top-level "error"
// field is a non-object value (such as a string, number, bool, array, or null) into
// {"error":{"message":...}} so openai-go's apierror.Error.UnmarshalJSON returns a typed
// *openai.Error rather than a raw JSON decode error.
func normalizeErrorBodyMiddleware(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	if err != nil || res == nil || res.StatusCode < http.StatusBadRequest || res.Body == nil {
		return res, err
	}
	contents, readErr := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	normalized := normalizeErrorJSON(contents)
	res.Body = io.NopCloser(bytes.NewReader(normalized))
	res.ContentLength = int64(len(normalized))
	return res, nil
}

func normalizeErrorJSON(contents []byte) []byte {
	trimmed := bytes.TrimSpace(contents)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return contents
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return contents
	}
	rawErr, hasErr := fields["error"]
	if !hasErr {
		return contents
	}
	trimmedErr := bytes.TrimSpace(rawErr)
	if len(trimmedErr) == 0 || trimmedErr[0] == '{' {
		return contents
	}
	var msg string
	if trimmedErr[0] != '"' || json.Unmarshal(trimmedErr, &msg) != nil {
		msg = string(trimmedErr)
	}
	wrapped, err := json.Marshal(struct {
		Message string `json:"message"`
	}{Message: msg})
	if err != nil {
		return contents
	}
	fields["error"] = json.RawMessage(wrapped)
	out, err := json.Marshal(fields)
	if err != nil {
		return contents
	}
	return out
}

// Stream posts a JSON Responses request and forwards each server-sent event
// without decoding/re-encoding its payload. The SDK supplies authentication,
// HTTP transport, and SSE framing; request fields are injected as raw JSON so
// provider-specific and future request fields remain available.
func (c *Client) Stream(ctx context.Context, request json.RawMessage, handle EventHandler) error {
	if c == nil || c.responses == nil {
		return errors.New("OpenAI client is not initialized")
	}
	if c.configErr != nil {
		return c.configErr
	}
	if handle == nil {
		return errors.New("OpenAI stream event handler is required")
	}
	requestOptions, err := rawRequestOptions(request)
	if err != nil {
		return err
	}

	parent := ctx
	ctx, guard, release := newIdleGuard(parent, c.idleTimeout)
	defer release()
	stream := c.openStream(ctx, requestOptions, guard)
	defer func() { _ = stream.Close() }()

	for stream.Next() {
		current := stream.Current()
		raw := json.RawMessage(current.RawJSON())
		if !json.Valid(raw) {
			return fmt.Errorf("OpenAI stream event %q did not contain valid raw JSON", current.Type)
		}
		// The handler's own time is not the provider's silence.
		guard.Stop()
		if err := handle(Event{Type: current.Type, Raw: raw}); err != nil {
			return fmt.Errorf("handle OpenAI stream event %q: %w", current.Type, err)
		}
		guard.Reset()
	}
	if err := stream.Err(); err != nil {
		if idle := guard.Err(parent); idle != nil {
			return idle
		}
		err = fmt.Errorf("read OpenAI Responses stream: %w", err)
		var apiError *openai.Error
		if errors.As(err, &apiError) && apiError.StatusCode > 0 {
			body := responseBodyForClassification(apiError)
			unsupported := isImageInputUnsupportedError(apiError.StatusCode, body)
			code, errType, message := providerErrorFields(body)
			return &StatusError{
				Status:                apiError.StatusCode,
				err:                   withResponseBody(err, apiError),
				imageInputUnsupported: unsupported,
				errorCode:             code,
				errorType:             errType,
				errorMessage:          message,
			}
		}
		return err
	}
	return nil
}

// openStream opens the response stream. With a retry setting, a failed opening request
// is retried here; the SDK's own retries are switched off so this loop is the only one.
// The SDK records an opening failure in the stream before any event is read, so
// stream.Err() right after NewStreaming separates "the request failed" from "the stream
// broke later": only the first is retried, because after that partial output was shown.
func (c *Client) openStream(ctx context.Context, requestOptions []option.RequestOption, guard *idleGuard) *ssestream.Stream[sdkresponses.ResponseStreamEventUnion] {
	if c.retry == nil {
		return c.responses.NewStreaming(ctx, sdkresponses.ResponseNewParams{}, requestOptions...)
	}
	options := append(append([]option.RequestOption{}, requestOptions...), option.WithMaxRetries(0))
	notify := streamresponses.RetryNotifierFrom(ctx)
	reported := false
	// The opening request is over on every return below, whether it worked, failed for
	// good or was stopped, so a wait that was announced is always cleared.
	defer func() {
		if reported {
			notify(nil)
		}
	}()
	for attempt := 0; ; attempt++ {
		stream := c.responses.NewStreaming(ctx, sdkresponses.ResponseNewParams{}, options...)
		err := stream.Err()
		if err == nil || attempt >= c.retry.MaxRetries || ctx.Err() != nil || !isRetryableError(err) {
			return stream
		}
		_ = stream.Close()
		delay := retryDelay(*c.retry, attempt, statusOf(err), responseHeader(err), time.Now(), c.random)
		if c.retry.OnRetry != nil {
			c.retry.OnRetry(RetryEvent{Attempt: attempt + 1, MaxRetries: c.retry.MaxRetries, Delay: delay, Status: statusOf(err)})
		}
		if notify != nil {
			reported = true
			notify(&streamresponses.RetryWait{Attempt: attempt + 1, MaxRetries: c.retry.MaxRetries, Status: statusOf(err), Delay: delay})
		}
		guard.Stop()
		if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
			// The run was stopped during the wait: report the stop, not the earlier failure.
			return ssestream.NewStream[sdkresponses.ResponseStreamEventUnion](nil, sleepErr)
		}
		guard.Reset()
	}
}

// bodyError is a failure whose message also carries the provider's response body.
// Unwrap keeps the SDK's *openai.Error reachable for errors.As.
type bodyError struct {
	err  error
	body string
}

func (e *bodyError) Error() string { return strings.TrimRight(e.err.Error(), " ") + " " + e.body }
func (e *bodyError) Unwrap() error { return e.err }

// withResponseBody returns err with the provider's response body added when the SDK's
// own message left it out. The SDK reads the body of a failed response, keeps only the
// value of a top-level "error" key and prints that; a provider that answers in another
// shape, such as {"detail": "..."} or plain text, ends up with an empty message tail
// ("400 Bad Request "). The SDK puts the body back on Response.Body, so it is read here
// from that copy and put back again for any later reader. Nothing is added when the SDK
// already printed a body, so a standard error is unchanged.
//
// Since openai-go v3.74 the SDK's message is only "OpenAI API error: <status>" and no
// longer carries the body, even for the standard shape, so the error object it parsed
// (RawJSON) is added here. The text reaches the server log only; the client gets the
// status alone (see StatusError).
func withResponseBody(err error, apiError *openai.Error) error {
	if raw := strings.TrimSpace(apiError.RawJSON()); raw != "" {
		return &bodyError{err: err, body: raw}
	}
	if apiError.Response == nil || apiError.Response.Body == nil {
		return err
	}
	body, readErr := io.ReadAll(apiError.Response.Body)
	apiError.Response.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		return err
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		return err
	}
	var compact bytes.Buffer
	if json.Valid(body) && json.Compact(&compact, body) == nil {
		text = compact.String()
	}
	return &bodyError{err: err, body: text}
}

// StatusError is a failure the provider answered with an HTTP status. The
// session reports the status, and only the status, to the client; the response
// body stays in the server log.
type StatusError struct {
	Status                int
	err                   error
	imageInputUnsupported bool
	// errorCode, errorType and errorMessage are the provider's own error, read from the
	// response body ({"error":{"code","type","message"}} or the same at the top level);
	// each is empty when the body does not give it.
	errorCode, errorType, errorMessage string
}

func (e *StatusError) Error() string { return e.err.Error() }
func (e *StatusError) Unwrap() error { return e.err }

// ProviderStatus is the HTTP status the provider returned.
func (e *StatusError) ProviderStatus() int { return e.Status }

// ProviderErrorCode is the code of the provider's error ("context_length_exceeded",
// "insufficient_quota", ...), or "" when the response body gave none.
func (e *StatusError) ProviderErrorCode() string { return e.errorCode }

// ProviderErrorType is the type of the provider's error ("invalid_request_error",
// "rate_limit_error", ...), or "" when the response body gave none.
func (e *StatusError) ProviderErrorType() string { return e.errorType }

// ProviderErrorMessage is the message of the provider's error, or "" when the response
// body gave none.
func (e *StatusError) ProviderErrorMessage() string { return e.errorMessage }

// ImageInputUnsupported reports whether the provider explicitly rejected the
// request because the selected endpoint does not support image input.
func (e *StatusError) ImageInputUnsupported() bool {
	return e != nil && e.imageInputUnsupported
}

func rawRequestOptions(request json.RawMessage) ([]option.RequestOption, error) {
	if !json.Valid(request) {
		return nil, errors.New("Responses request must be valid JSON")
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(request, &fields); err != nil {
		return nil, fmt.Errorf("Responses request must be a JSON object: %w", err)
	}
	if fields == nil {
		return nil, errors.New("Responses request must be a JSON object")
	}

	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	options := make([]option.RequestOption, 0, len(keys))
	for _, key := range keys {
		options = append(options, option.WithJSONSet(key, fields[key]))
	}
	return options, nil
}
