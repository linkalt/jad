package geminiadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Handler serves POST /responses (and /v1/responses) by calling the Interactions API
// (POST {base_url}/interactions) once per request. It holds no credential and no state:
// the caller's Bearer token is the API key, sent only to the configured base URL. It is
// safe for concurrent use.
type Handler struct {
	config *Config
	client *http.Client
	logger *slog.Logger
	now    func() time.Time
}

// NewHandler builds the handler. client supplies the transport (the HTTP debug logger and
// header timeout live there) and its timeout; a nil client uses the default transport. The
// handler calls through its own client, which never follows a redirect, so the API key
// never reaches a host other than base_url's, and has no cookie jar; client itself is left
// as it is. A nil logger discards.
func NewHandler(config *Config, client *http.Client, logger *slog.Logger) *Handler {
	upstream := &http.Client{CheckRedirect: refuseRedirect}
	if client != nil {
		upstream.Transport, upstream.Timeout = client.Transport, client.Timeout
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Handler{config: config, client: upstream, logger: logger, now: time.Now}
}

// ServeHTTP routes POST /responses and /v1/responses. Stored-response paths answer 501,
// since the adapter keeps no state; anything else is 404.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/"), "/v1")
	switch {
	case path == "/responses" && r.Method == http.MethodPost:
		h.create(w, r)
	case strings.HasPrefix(path, "/responses/"):
		writeError(w, &apiError{Status: http.StatusNotImplemented, Type: "invalid_request_error", Code: "unsupported_operation",
			Message: "stored responses are not supported: the adapter keeps no state"})
	default:
		writeError(w, &apiError{Status: http.StatusNotFound, Type: "invalid_request_error", Code: "not_found",
			Message: "only POST /responses is served"})
	}
}

// create checks the credential and the request before anything is sent upstream, then
// makes the one upstream call, bound to the caller's context and request_timeout_ms. The
// request context ends at request_timeout_ms with cause errRequestTimeout, which tells that
// timeout from the caller's own end. After every blocking call or read, a caller that is
// gone gets nothing written.
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	apiKey, apiErr := bearerToken(r)
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	body, apiErr := h.readRequest(r)
	if apiErr != nil {
		writeError(w, apiErr)
		return
	}
	request, err := TranslateRequest(h.config, body)
	if err != nil {
		writeError(w, translateError(err))
		return
	}
	request.apiKey = apiKey
	ctx, cancel := context.WithTimeoutCause(r.Context(), time.Duration(h.config.RequestTimeoutMS)*time.Millisecond, errRequestTimeout)
	defer cancel()
	upstream, err := h.send(ctx, apiKey, request)
	if err != nil {
		h.writeCallError(ctx, w, r, err)
		return
	}
	defer func() { _ = upstream.Body.Close() }()
	if apiErr := h.checkUpstream(upstream, request); apiErr != nil {
		// An HTTP error's body was read for its detail; the caller may have gone meanwhile.
		if r.Context().Err() == nil {
			writeError(w, apiErr)
		}
		return
	}
	if request.Stream {
		h.respondStream(ctx, w, r, upstream, request)
		return
	}
	h.respond(ctx, w, r, upstream, request)
}

// readRequest reads the request body within max_request_bytes.
func (h *Handler) readRequest(r *http.Request) ([]byte, *apiError) {
	if r.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, h.config.MaxRequestBytes+1))
	if err != nil {
		return nil, &apiError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_request",
			Message: "reading the request body failed"}
	}
	if int64(len(body)) > h.config.MaxRequestBytes {
		return nil, &apiError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "request_too_large",
			Message: fmt.Sprintf("request body exceeds max_request_bytes (%d)", h.config.MaxRequestBytes)}
	}
	return body, nil
}

// translateError is the answer to a request TranslateRequest refused: the caller's
// request, or (for any other error) the model's settings.
func translateError(err error) *apiError {
	var input *InputError
	if errors.As(err, &input) {
		code := "invalid_request"
		if input.Unsupported {
			code = "unsupported_parameter"
		}
		return &apiError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Param: input.Param, Message: input.Message}
	}
	return &apiError{Status: http.StatusUnprocessableEntity, Type: "invalid_request_error", Code: "invalid_model_settings", Message: err.Error()}
}

// respond answers a non-streaming request with the converted interaction. A failed
// interaction is a failed response with status 200, as the Responses API reports it.
func (h *Handler) respond(ctx context.Context, w http.ResponseWriter, r *http.Request, upstream *http.Response, request *Request) {
	data, err := io.ReadAll(io.LimitReader(upstream.Body, h.config.MaxResponseBytes+1))
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		h.writeReadError(ctx, w, err)
		return
	}
	if int64(len(data)) > h.config.MaxResponseBytes {
		writeError(w, gatewayError(codeStreamTooLarge,
			fmt.Sprintf("the upstream response is larger than max_response_bytes (%d)", h.config.MaxResponseBytes)))
		return
	}
	response, err := ConvertInteraction(request, data, h.now())
	if err != nil {
		var output *OutputError
		message := "the upstream interaction cannot be translated"
		if errors.As(err, &output) {
			message += ": " + output.Message
		}
		writeError(w, gatewayError("upstream_invalid_body", message))
		return
	}
	encoded, err := marshalJSON(response)
	if err != nil {
		writeError(w, &apiError{Status: http.StatusInternalServerError, Type: "api_error", Code: "encode_failed", Message: "encoding the response failed"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

// respondStream translates the upstream event stream. A failure before the Responses
// stream started is still the handler's to answer: before interaction.created (no
// interaction is known) it is a JSON error with a status that matches it; after it, the
// interaction's failed response is streamed, with its id and the usage known so far. Once
// the stream started, or the caller is gone, nothing more is written.
func (h *Handler) respondStream(ctx context.Context, w http.ResponseWriter, r *http.Request, upstream *http.Response, request *Request) {
	driver := newStreamDriver(request, h.config, w, h.now)
	outcome := driver.run(ctx, upstream.Body)
	if outcome.Committed || outcome.Err != nil || outcome.Failure == nil || r.Context().Err() != nil {
		return
	}
	if driver.response != nil {
		_ = driver.writeFailure(outcome.Failure)
		return
	}
	writeError(w, failureError(outcome.Failure))
}

// failureError is the JSON error of a failure answered before any interaction was known:
// input too long is the caller's request (400, never a retryable gateway error), a timeout
// is 504, anything else of the upstream 502.
func failureError(failure *ResponseError) *apiError {
	switch failure.Code {
	case codeContextOverflow:
		return &apiError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: failure.Code, Message: failure.Message}
	case codeUpstreamTimeout:
		return &apiError{Status: http.StatusGatewayTimeout, Type: "api_error", Code: failure.Code, Message: failure.Message}
	}
	return gatewayError(failure.Code, failure.Message)
}

func gatewayError(code, message string) *apiError {
	return &apiError{Status: http.StatusBadGateway, Type: "api_error", Code: code, Message: message}
}
