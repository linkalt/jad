package geminiadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
)

// defaultUserAgent names the adapter to the upstream; extra_headers can replace it.
const defaultUserAgent = "jad-gemini-adapter"

// refuseRedirect is the CheckRedirect of the handler's client. The request carries the API
// key, so it goes to base_url and nowhere else, whatever the status (307 and 308 resend
// the body and the header).
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// bearerToken returns the API key: the token of the caller's Authorization: Bearer header,
// which is what the OpenAI SDK sends. No other header is read, and a token that is empty or
// not one run of visible ASCII characters is refused before anything is sent upstream.
func bearerToken(r *http.Request) (string, *apiError) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", unauthorized("send the Gemini API key as an Authorization: Bearer token")
	}
	token = strings.Trim(token, " \t")
	if token == "" || strings.IndexFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
		return "", unauthorized("the Authorization Bearer token is not a well-formed API key")
	}
	return token, nil
}

func unauthorized(message string) *apiError {
	return &apiError{Status: http.StatusUnauthorized, Type: "authentication_error", Code: "invalid_api_key", Message: message}
}

// send posts the translated request to {base_url}/interactions once and returns the
// answer with its body unread, whatever its status. Only the adapter's own headers, the
// static extra_headers and the API key as x-goog-api-key are sent: no header of the
// caller's. ctx bounds the call and the reading of its body.
func (h *Handler) send(ctx context.Context, apiKey string, request *Request) (*http.Response, error) {
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, h.config.InteractionsURL(), bytes.NewReader(request.Body))
	if err != nil {
		return nil, err
	}
	header := upstream.Header
	header.Set("User-Agent", defaultUserAgent)
	// Validated names, none of them reserved, so they cannot replace the headers below.
	for name, value := range h.config.ExtraHeaders {
		header.Set(name, value)
	}
	header.Set("Content-Type", "application/json")
	header.Set("Accept", acceptedMediaType(request.Stream))
	header.Set("x-goog-api-key", apiKey)
	return h.client.Do(upstream)
}

func acceptedMediaType(stream bool) string {
	if stream {
		return "text/event-stream"
	}
	return "application/json"
}

// checkUpstream refuses an answer that is not a success in the representation asked for:
// a redirect (never followed, its Location never repeated), an HTTP error, or a body of
// another media type. Media type parameters such as charset are allowed.
func (h *Handler) checkUpstream(upstream *http.Response, request *Request) *apiError {
	status := upstream.StatusCode
	switch {
	case status >= 300 && status <= 399:
		h.logger.Warn("gemini upstream redirect refused", "status", status, "model", request.Model)
		return gatewayError("upstream_redirect",
			fmt.Sprintf("the Gemini API answered HTTP %d; the adapter does not follow redirects", status))
	case status < 200 || status > 299:
		apiErr := h.upstreamHTTPError(upstream, request)
		h.logger.Warn("gemini upstream failed", "status", status, "code", apiErr.Code, "model", request.Model)
		return apiErr
	}
	want := acceptedMediaType(request.Stream)
	if mediaType, _, err := mime.ParseMediaType(upstream.Header.Get("Content-Type")); err != nil || !strings.EqualFold(mediaType, want) {
		h.logger.Warn("gemini upstream answered another media type", "status", status, "want", want, "model", request.Model)
		return gatewayError("upstream_invalid_content_type", "the Gemini API did not answer with "+want)
	}
	return nil
}

// upstreamHTTPError is the answer to an upstream HTTP error. A 4xx or 5xx status is kept,
// with a valid Retry-After, so the caller's retry policy sees what Gemini said; no other
// header is copied. The message carries a bounded excerpt of Gemini's error object
// ({"error":{"code","message"}}), never other body text such as a proxy's page. Input too
// long (isInputTooLong on the whole error object) is context_length_exceeded; a quota, a
// rate limit or any other error keeps code upstream_error. A body that cannot be read
// whole only leaves the detail out: the status stays what Gemini said.
func (h *Handler) upstreamHTTPError(upstream *http.Response, request *Request) *apiError {
	status := upstream.StatusCode
	apiErr := &apiError{Status: status, Type: "api_error", Code: codeUpstreamError, RetryAfter: safeRetryAfter(upstream.Header.Get("Retry-After"))}
	if status < 400 || status > 599 {
		apiErr.Status, apiErr.RetryAfter = http.StatusBadGateway, ""
	}
	data, err := io.ReadAll(io.LimitReader(upstream.Body, h.config.MaxResponseBytes+1))
	var diagnostics []InteractionError
	if err == nil && int64(len(data)) <= h.config.MaxResponseBytes {
		diagnostics = httpDiagnostics(data)
	}
	message := fmt.Sprintf("the Gemini API answered HTTP %d", status)
	if isInputTooLong(diagnostics) {
		apiErr.Type, apiErr.Code, message = "invalid_request_error", codeContextOverflow, inputTooLongMessage
	}
	apiErr.Message = interactionFailure(apiErr.Code, message, diagnostics, request.apiKey).Message
	return apiErr
}

// httpDiagnostics reads the error object of an HTTP error body: its code (a string, or
// the status name when the code is a number) and message. Anything else gives none.
func httpDiagnostics(data []byte) []InteractionError {
	fields, err := decodeObject(bytes.TrimSpace(data))
	if err != nil {
		return nil
	}
	detail, err := decodeObject(bytes.TrimSpace(fields["error"]))
	if err != nil {
		return nil
	}
	message, err := stringField(detail, "message")
	if err != nil {
		return nil
	}
	code, err := stringField(detail, "code")
	if err != nil {
		if code, err = stringField(detail, "status"); err != nil {
			code = ""
		}
	}
	if code == "" && message == "" {
		return nil
	}
	return []InteractionError{{Code: code, Message: message}}
}

// safeRetryAfter is value when it is a Retry-After the caller can use (delay seconds or an
// HTTP date), else "".
func safeRetryAfter(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return ""
	}
	if strings.Trim(value, "0123456789") == "" {
		return value
	}
	if _, err := http.ParseTime(value); err == nil {
		return value
	}
	return ""
}

// errRequestTimeout is the cause of the request context's end at request_timeout_ms. It
// tells that timeout from the caller's own deadline, which ends the context with the same
// context.DeadlineExceeded but means nobody reads the answer.
var errRequestTimeout = errors.New("request_timeout_ms elapsed")

// requestTimedOut reports whether ctx, the request context, ended by request_timeout_ms
// rather than by the caller; false while it is live, whose cause is nil.
func requestTimedOut(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errRequestTimeout)
}

func requestTimeoutFailure(config *Config) *ResponseError {
	return &ResponseError{Code: codeUpstreamTimeout,
		Message: fmt.Sprintf("the upstream did not finish within request_timeout_ms (%d)", config.RequestTimeoutMS)}
}

// transportTimeoutFailure is a timeout of the transport, such as the injected client's
// timeout, while the request context is live: it is not request_timeout_ms, whose value it
// does not name.
func transportTimeoutFailure() *ResponseError {
	return &ResponseError{Code: codeUpstreamTimeout, Message: "the Gemini API call timed out"}
}

// isTimeout reports whether err is a timeout of the transport.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// timeoutFailure is the failure of a call or read that failed with err while the caller is
// still there, when it is a timeout: request_timeout_ms or a transport timeout. nil when
// it is not one.
func (h *Handler) timeoutFailure(ctx context.Context, err error) *ResponseError {
	switch {
	case requestTimedOut(ctx):
		return requestTimeoutFailure(h.config)
	case isTimeout(err):
		return transportTimeoutFailure()
	}
	return nil
}

// writeCallError answers a call that got no HTTP answer: nothing when the caller is gone,
// 504 for a timeout, 502 otherwise. The message is the adapter's own, from a short list:
// the error text is not repeated, since it may quote the request URL or upstream headers
// such as a redirect's Location.
func (h *Handler) writeCallError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	if failure := h.timeoutFailure(ctx, err); failure != nil {
		writeError(w, failureError(failure))
		return
	}
	writeError(w, gatewayError("upstream_unreachable", callFailureMessage(err)))
}

// callFailureMessage names the kind of a call failure without repeating its text.
func callFailureMessage(err error) string {
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.As(err, &dnsErr):
		return "calling the Gemini API failed: its host name could not be resolved"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "calling the Gemini API failed: connecting to it failed"
	}
	return "calling the Gemini API failed"
}

// writeReadError answers, to a caller that is still there, a JSON body that could not be
// read whole.
func (h *Handler) writeReadError(ctx context.Context, w http.ResponseWriter, err error) {
	if failure := h.timeoutFailure(ctx, err); failure != nil {
		writeError(w, failureError(failure))
		return
	}
	writeError(w, gatewayError(codeReadFailed, "reading the upstream response failed"))
}

// apiError is an error the handler answers with, in the OpenAI error envelope.
type apiError struct {
	Status  int
	Type    string
	Code    string
	Param   string
	Message string
	// RetryAfter is the upstream's Retry-After, when valid.
	RetryAfter string
}

func writeError(w http.ResponseWriter, apiErr *apiError) {
	if apiErr.RetryAfter != "" {
		w.Header().Set("Retry-After", apiErr.RetryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(apiErr.Status)
	var param *string
	if apiErr.Param != "" {
		param = &apiErr.Param
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"message": apiErr.Message, "type": apiErr.Type, "param": param, "code": apiErr.Code,
	}})
}
