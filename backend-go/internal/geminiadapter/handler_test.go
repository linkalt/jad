package geminiadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	jsonRequest   = `{"model":"gemini-2.5-pro","input":"hi"}`
	streamRequest = `{"model":"gemini-2.5-pro","input":"hi","stream":true}`
	interactionOK = `{"id":"int_1","status":"completed","model":"gemini-2.5-pro","steps":[{"type":"model_output","content":[{"type":"text","text":"hello"}]}]}`
)

// upstreamHit is one request the fake Gemini API received.
type upstreamHit struct {
	Method, Path string
	Header       http.Header
	Body         string
}

// fakeGemini is a Gemini API that answers every request with answer and records it.
type fakeGemini struct {
	*httptest.Server
	mu   sync.Mutex
	hits []upstreamHit
}

func newFakeGemini(t *testing.T, answer http.HandlerFunc) *fakeGemini {
	t.Helper()
	fake := &fakeGemini{}
	fake.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.hits = append(fake.hits, upstreamHit{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body)})
		fake.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(fake.Close)
	return fake
}

func (f *fakeGemini) calls() []upstreamHit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]upstreamHit(nil), f.hits...)
}

// answerWith answers with status, content type, extra headers and body.
func answerWith(status int, contentType, body string, header map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for name, value := range header {
			w.Header().Set(name, value)
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func handlerConfig(t *testing.T, settings, baseURL string) *Config {
	t.Helper()
	config, err := ParseConfig(json.RawMessage(settings), baseURL)
	if err != nil {
		t.Fatalf("ParseConfig(%s): %v", settings, err)
	}
	return config
}

func newTestHandler(t *testing.T, settings, baseURL string, client *http.Client) *Handler {
	t.Helper()
	handler := NewHandler(handlerConfig(t, settings, baseURL), client, nil)
	handler.now = func() time.Time { return testNow }
	return handler
}

// serveRequest sends one request to handler with ctx and the given headers (a Bearer key by
// default).
func serveRequest(ctx context.Context, handler http.Handler, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if header == nil {
		header = map[string]string{"Authorization": "Bearer test-key"}
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func serve(handler http.Handler, body string) *httptest.ResponseRecorder {
	return serveRequest(context.Background(), handler, http.MethodPost, "/v1/responses", body, nil)
}

// errorOf decodes the error envelope of an answer.
func errorOf(t *testing.T, recorder *httptest.ResponseRecorder) (code, kind, message string) {
	t.Helper()
	var envelope struct {
		Error struct {
			Code, Type, Message string
		}
	}
	if recorder.Header().Get("Content-Type") != "application/json" || json.Unmarshal(recorder.Body.Bytes(), &envelope) != nil {
		t.Fatalf("not a JSON error: %d %q %s", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
	}
	return envelope.Error.Code, envelope.Error.Type, envelope.Error.Message
}

func TestHandlerRoutes(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	handler := newTestHandler(t, `{}`, upstream.URL, nil)
	for _, path := range []string{"/responses", "/v1/responses", "/v1/responses/"} {
		if recorder := serveRequest(context.Background(), handler, http.MethodPost, path, jsonRequest, nil); recorder.Code != 200 {
			t.Errorf("POST %s: %d %s", path, recorder.Code, recorder.Body.String())
		}
	}
	for _, test := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/v1/responses", 404}, {http.MethodPut, "/responses", 404}, {http.MethodPost, "/v1/chat/completions", 404},
		{http.MethodGet, "/v1/responses/resp_1", 501}, {http.MethodPost, "/responses/resp_1/cancel", 501},
	} {
		recorder := serveRequest(context.Background(), handler, test.method, test.path, jsonRequest, nil)
		if recorder.Code != test.status {
			t.Errorf("%s %s: %d, want %d", test.method, test.path, recorder.Code, test.status)
		}
		errorOf(t, recorder)
	}
	if hits := len(upstream.calls()); hits != 3 {
		t.Errorf("%d upstream calls, want 3", hits)
	}
}

// A request the adapter refuses never reaches the upstream.
func TestHandlerRefusesBeforeUpstream(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	handler := newTestHandler(t, `{"max_request_bytes":64}`, upstream.URL, nil)
	for _, test := range []struct {
		name   string
		header map[string]string
		body   string
		status int
		code   string
	}{
		{"no credential", map[string]string{}, jsonRequest, 401, "invalid_api_key"},
		{"x-api-key only", map[string]string{"x-api-key": "k"}, jsonRequest, 401, "invalid_api_key"},
		{"x-goog-api-key only", map[string]string{"x-goog-api-key": "k"}, jsonRequest, 401, "invalid_api_key"},
		{"basic", map[string]string{"Authorization": "Basic azp2"}, jsonRequest, 401, "invalid_api_key"},
		{"bearer without token", map[string]string{"Authorization": "Bearer"}, jsonRequest, 401, "invalid_api_key"},
		{"blank token", map[string]string{"Authorization": "Bearer   "}, jsonRequest, 401, "invalid_api_key"},
		{"two tokens", map[string]string{"Authorization": "Bearer a b"}, jsonRequest, 401, "invalid_api_key"},
		{"control character", map[string]string{"Authorization": "Bearer a\x01b"}, jsonRequest, 401, "invalid_api_key"},
		{"non-ASCII", map[string]string{"Authorization": "Bearer clé"}, jsonRequest, 401, "invalid_api_key"},
		{"not JSON", nil, `{"model":`, 400, "invalid_request"},
		{"unsupported control", nil, `{"model":"m","input":"hi","previous_response_id":"r"}`, 400, "unsupported_parameter"},
		{"too large", nil, `{"model":"gemini-2.5-pro","input":"` + strings.Repeat("x", 64) + `"}`, 413, "request_too_large"},
	} {
		recorder := serveRequest(context.Background(), handler, http.MethodPost, "/v1/responses", test.body, test.header)
		code, _, message := errorOf(t, recorder)
		if recorder.Code != test.status || code != test.code {
			t.Errorf("%s: %d %s (%s), want %d %s", test.name, recorder.Code, code, message, test.status, test.code)
		}
		if strings.Contains(message, "a\x01b") || strings.Contains(message, "azp2") {
			t.Errorf("%s: message repeats the credential: %s", test.name, message)
		}
	}
	if hits := len(upstream.calls()); hits != 0 {
		t.Errorf("%d upstream calls, want none", hits)
	}
}

// The upstream request is the translated body, sent to base_url + /interactions with the
// adapter's headers, the static extras and the key as x-goog-api-key only.
func TestHandlerUpstreamRequest(t *testing.T) {
	for _, stream := range []bool{false, true} {
		answer := answerWith(200, "application/json", interactionOK, nil)
		body, accept := jsonRequest, "application/json"
		if stream {
			answer = answerWith(200, "text/event-stream", frames(createdEvent, completedEvent(interactionOK)), nil)
			body, accept = streamRequest, "text/event-stream"
		}
		upstream := newFakeGemini(t, answer)
		settings := `{"extra_headers":{"X-Goog-User-Project":"p1","User-Agent":"custom-agent"},"extra_body":{"labels":{"team":"a"}}}`
		handler := newTestHandler(t, settings, upstream.URL+"/proxy/v1beta/", nil)
		recorder := serveRequest(context.Background(), handler, http.MethodPost, "/v1/responses", body, map[string]string{
			"Authorization": "Bearer key-1", "X-Custom": "c", "Cookie": "session=s", "x-goog-api-key": "other",
			"OpenAI-Beta": "b", "X-Goog-User-Project": "caller",
		})
		if recorder.Code != 200 {
			t.Fatalf("stream %v: %d %s", stream, recorder.Code, recorder.Body.String())
		}
		calls := upstream.calls()
		if len(calls) != 1 {
			t.Fatalf("stream %v: %d calls", stream, len(calls))
		}
		call := calls[0]
		want, err := TranslateRequest(handlerConfig(t, settings, upstream.URL+"/proxy/v1beta"), []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if call.Method != http.MethodPost || call.Path != "/proxy/v1beta/interactions" || call.Body != string(want.Body) {
			t.Errorf("stream %v: %s %s %s", stream, call.Method, call.Path, call.Body)
		}
		if !strings.Contains(call.Body, `"labels":{"team":"a"}`) {
			t.Errorf("stream %v: extra_body missing from %s", stream, call.Body)
		}
		wantHeader := map[string]string{
			"X-Goog-Api-Key": "key-1", "Content-Type": "application/json", "Accept": accept,
			"X-Goog-User-Project": "p1", "User-Agent": "custom-agent",
		}
		for name, value := range wantHeader {
			if got := call.Header.Values(name); len(got) != 1 || got[0] != value {
				t.Errorf("stream %v: %s = %q, want %q", stream, name, got, value)
			}
		}
		for _, name := range []string{"Authorization", "X-Custom", "Cookie", "Openai-Beta"} {
			if call.Header.Get(name) != "" {
				t.Errorf("stream %v: caller header %s was forwarded", stream, name)
			}
		}
	}
}

func TestHandlerDefaultUserAgent(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	serve(newTestHandler(t, `{}`, upstream.URL, nil), jsonRequest)
	if got := upstream.calls()[0].Header.Get("User-Agent"); got != defaultUserAgent {
		t.Errorf("User-Agent %q", got)
	}
}

func TestHandlerJSONResponse(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "Application/JSON; charset=UTF-8", interactionOK, nil))
	recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), jsonRequest)
	var response Response
	if recorder.Code != 200 || recorder.Header().Get("Content-Type") != "application/json" || json.Unmarshal(recorder.Body.Bytes(), &response) != nil {
		t.Fatalf("%d %s", recorder.Code, recorder.Body.String())
	}
	if response.ID != "resp_int_1" || response.Status != statusCompleted || len(response.Output) != 1 || response.Output[0].Content[0].Text != "hello" {
		t.Errorf("response %+v", response)
	}
	// A failed interaction is a failed response, its usage kept.
	failed := `{"id":"int_2","status":"failed","usage":{"total_input_tokens":5,"total_output_tokens":0},"errors":[{"code":"x","message":"boom"}]}`
	upstream = newFakeGemini(t, answerWith(200, "application/json", failed, nil))
	recorder = serve(newTestHandler(t, `{}`, upstream.URL, nil), jsonRequest)
	response = Response{}
	if recorder.Code != 200 || json.Unmarshal(recorder.Body.Bytes(), &response) != nil || response.Status != statusFailed ||
		response.Error == nil || response.Error.Code != "interaction_failed" || response.Usage == nil || response.Usage.InputTokens != 5 {
		t.Errorf("failed: %d %s", recorder.Code, recorder.Body.String())
	}
	// Output that cannot be translated is a gateway error, never a completed response.
	upstream = newFakeGemini(t, answerWith(200, "application/json", `{"id":"int_3","status":"in_progress"}`, nil))
	recorder = serve(newTestHandler(t, `{}`, upstream.URL, nil), jsonRequest)
	if code, _, _ := errorOf(t, recorder); recorder.Code != 502 || code != "upstream_invalid_body" {
		t.Errorf("not final: %d %s", recorder.Code, code)
	}
}

func TestHandlerStreamResponse(t *testing.T) {
	events := frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "hel"), textDelta(0, "lo"), stopEvent(0),
		completedEvent(`{"id":"int_1","status":"completed","usage":{"total_input_tokens":3,"total_output_tokens":2}}`))
	upstream := newFakeGemini(t, answerWith(200, "text/event-stream; charset=utf-8", events, nil))
	recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), streamRequest)
	if recorder.Code != 200 || recorder.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	out := parseDownstream(t, recorder.Body.String())
	terminals := out.terminals()
	if len(terminals) != 1 || terminals[0].kind != "response.completed" || !out.done {
		t.Fatalf("events %v", out.kinds())
	}
	response := terminals[0].fields["response"].(map[string]any)
	if response["id"] != "resp_int_1" || numberField(t, response["usage"].(map[string]any)["total_tokens"]) != 5 {
		t.Errorf("response %v", response)
	}
}

// An answer in another representation than the one asked for is refused, before any
// stream byte.
func TestHandlerRefusesOtherMediaTypes(t *testing.T) {
	sse := frames(createdEvent, completedEvent(interactionOK))
	for _, test := range []struct {
		name, request, contentType, body string
	}{
		{"JSON asked, stream answered", jsonRequest, "text/event-stream", sse},
		{"JSON asked, HTML answered", jsonRequest, "text/html", "<html>proxy login</html>"},
		{"JSON asked, no type", jsonRequest, "", interactionOK},
		{"stream asked, JSON answered", streamRequest, "application/json", interactionOK},
		{"stream asked, bad type", streamRequest, "text/event-stream; =", sse},
		{"stream asked, prefix only", streamRequest, "text/event-streamx", sse},
	} {
		upstream := newFakeGemini(t, answerWith(200, test.contentType, test.body, nil))
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), test.request)
		code, _, message := errorOf(t, recorder)
		if recorder.Code != 502 || code != "upstream_invalid_content_type" || strings.Contains(message, "proxy login") {
			t.Errorf("%s: %d %s %s", test.name, recorder.Code, code, message)
		}
	}
}

func TestHandlerResponseLimits(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	recorder := serve(newTestHandler(t, `{"max_response_bytes":32}`, upstream.URL, nil), jsonRequest)
	if code, _, _ := errorOf(t, recorder); recorder.Code != 502 || code != codeStreamTooLarge {
		t.Errorf("JSON: %d %s", recorder.Code, code)
	}
	upstream = newFakeGemini(t, answerWith(200, "text/event-stream", frames(createdEvent, completedEvent(interactionOK)), nil))
	recorder = serve(newTestHandler(t, `{"max_event_bytes":32}`, upstream.URL, nil), streamRequest)
	if code, _, _ := errorOf(t, recorder); recorder.Code != 502 || code != codeEventTooLarge {
		t.Errorf("stream event: %d %s", recorder.Code, code)
	}
	// Past interaction.created, the failure is the interaction's failed response.
	recorder = serve(newTestHandler(t, `{"max_response_bytes":200}`, upstream.URL, nil), streamRequest)
	out := parseDownstream(t, recorder.Body.String())
	if terminals := out.terminals(); len(terminals) != 1 ||
		terminals[0].fields["response"].(map[string]any)["error"].(map[string]any)["code"] != codeStreamTooLarge {
		t.Errorf("stream total: %v", out.kinds())
	}
}

// An HTTP error keeps its status and a valid Retry-After, and repeats a bounded excerpt of
// Gemini's error object only. Input too long is context_length_exceeded; a quota is not.
func TestHandlerHTTPErrors(t *testing.T) {
	overflow := `{"error":{"code":"invalid_argument","message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}}`
	for _, test := range []struct {
		name, request    string
		status           int
		body, retryAfter string
		wantStatus       int
		wantCode         string
		wantRetryAfter   string
		wantIn, wantOut  []string
	}{
		{"overflow", jsonRequest, 400, overflow, "", 400, codeContextOverflow, "", []string{"invalid_argument", "2000000"}, nil},
		{"overflow streamed", streamRequest, 400, overflow, "", 400, codeContextOverflow, "", []string{"1048576"}, nil},
		{"overflow by code", jsonRequest, 400, `{"error":{"code":"https://ai.google.dev/errors/context_length_exceeded","message":"too big"}}`, "",
			400, codeContextOverflow, "", []string{"too big"}, nil},
		{"quota", jsonRequest, 429, `{"error":{"code":"resource_exhausted","message":"Quota exceeded for metric: generate_content_free_tier_requests, limit: 2"}}`, "7",
			429, codeUpstreamError, "7", []string{"HTTP 429", "Quota exceeded"}, nil},
		{"input token quota", streamRequest, 429, `{"error":{"code":"resource_exhausted","message":"The input token count (300000) exceeds the maximum number of tokens allowed per minute (250000)."}}`, "",
			429, codeUpstreamError, "", []string{"per minute"}, nil},
		{"google status", jsonRequest, 403, `{"error":{"code":403,"message":"API key not valid.","status":"PERMISSION_DENIED"}}`, "",
			403, codeUpstreamError, "", []string{"PERMISSION_DENIED", "API key not valid."}, nil},
		{"proxy page", jsonRequest, 503, `<html>internal proxy secret page</html>`, "Wed, 21 Oct 2015 07:28:00 GMT",
			503, codeUpstreamError, "Wed, 21 Oct 2015 07:28:00 GMT", []string{"HTTP 503"}, []string{"proxy", "html"}},
		{"bad retry-after", jsonRequest, 500, `{}`, "soon", 500, codeUpstreamError, "", []string{"HTTP 500"}, nil},
		{"long message", jsonRequest, 400, `{"error":{"code":"x","message":"` + strings.Repeat("y", 5000) + `"}}`, "",
			400, codeUpstreamError, "", []string{"..."}, []string{strings.Repeat("y", maxDiagnosticBytes+1)}},
	} {
		upstream := newFakeGemini(t, answerWith(test.status, "application/json", test.body,
			map[string]string{"Retry-After": test.retryAfter, "X-Secret": "s3", "Location": "http://elsewhere.invalid/"}))
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), test.request)
		code, kind, message := errorOf(t, recorder)
		if recorder.Code != test.wantStatus || code != test.wantCode || recorder.Header().Get("Retry-After") != test.wantRetryAfter {
			t.Errorf("%s: %d %s Retry-After %q (%s)", test.name, recorder.Code, code, recorder.Header().Get("Retry-After"), message)
		}
		if (code == codeContextOverflow) != (kind == "invalid_request_error") {
			t.Errorf("%s: type %s", test.name, kind)
		}
		for _, want := range test.wantIn {
			if !strings.Contains(message, want) {
				t.Errorf("%s: message %q lacks %q", test.name, message, want)
			}
		}
		for _, unwanted := range append(test.wantOut, "test-key", "s3", "elsewhere") {
			if strings.Contains(message, unwanted) {
				t.Errorf("%s: message %q repeats %q", test.name, message, unwanted)
			}
		}
		if recorder.Header().Get("X-Secret") != "" || recorder.Header().Get("Location") != "" {
			t.Errorf("%s: upstream headers copied: %v", test.name, recorder.Header())
		}
	}
}

// countingTransport counts the requests of the injected client's transport.
type countingTransport struct {
	next  http.RoundTripper
	count atomic.Int32
}

func (c *countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	c.count.Add(1)
	return c.next.RoundTrip(request)
}

// A redirect is never followed, so the key never reaches the host it names, and the
// injected client is used but left as it was.
func TestHandlerRefusesRedirects(t *testing.T) {
	elsewhere := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, request := range []string{jsonRequest, streamRequest} {
			upstream := newFakeGemini(t, answerWith(status, "", "", map[string]string{"Location": elsewhere.URL + "/v1beta/interactions"}))
			transport := &countingTransport{next: http.DefaultTransport}
			injected := &http.Client{Transport: transport, Timeout: time.Minute}
			recorder := serve(newTestHandler(t, `{}`, upstream.URL, injected), request)
			code, _, message := errorOf(t, recorder)
			if recorder.Code != 502 || code != "upstream_redirect" || recorder.Header().Get("Location") != "" || strings.Contains(message, elsewhere.URL) {
				t.Errorf("%d: %d %s %v %s", status, recorder.Code, code, recorder.Header(), message)
			}
			if transport.count.Load() != 1 || len(upstream.calls()) != 1 {
				t.Errorf("%d: %d transport requests, %d upstream calls", status, transport.count.Load(), len(upstream.calls()))
			}
			if injected.CheckRedirect != nil || injected.Transport != transport || injected.Timeout != time.Minute {
				t.Errorf("%d: the injected client was changed", status)
			}
		}
	}
	if hits := len(elsewhere.calls()); hits != 0 {
		t.Errorf("the redirect target got %d requests", hits)
	}
}

// blockingUpstream answers with status 200 and prefix, then waits until the client goes
// away, reporting that on gone.
func blockingUpstream(t *testing.T, contentType, prefix string) (*fakeGemini, chan struct{}, chan struct{}) {
	t.Helper()
	return blockingUpstreamStatus(t, 200, contentType, prefix)
}

// blockingUpstreamStatus is blockingUpstream with another status.
func blockingUpstreamStatus(t *testing.T, status int, contentType, prefix string) (*fakeGemini, chan struct{}, chan struct{}) {
	t.Helper()
	arrived, gone := make(chan struct{}, 4), make(chan struct{}, 4)
	release := make(chan struct{})
	upstream := newFakeGemini(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, prefix)
		w.(http.Flusher).Flush()
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
			gone <- struct{}{}
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	return upstream, arrived, gone
}

func waitFor(t *testing.T, signal chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// request_timeout_ms ends the call and the reading of the body: 504 before the stream
// started, response.failed after; the upstream request is closed either way.
func TestHandlerTimeout(t *testing.T) {
	// During an HTTP error's body the status stays Gemini's; only the detail is missing.
	for _, request := range []string{jsonRequest, streamRequest} {
		upstream, _, gone := blockingUpstreamStatus(t, 503, "application/json", `{"error":{"code":"unavailable",`)
		recorder := serve(newTestHandler(t, `{"request_timeout_ms":100}`, upstream.URL, nil), request)
		waitFor(t, gone, "upstream close during the error body")
		if code, _, message := errorOf(t, recorder); recorder.Code != 503 || code != codeUpstreamError || message != "the Gemini API answered HTTP 503" {
			t.Errorf("HTTP error body: %d %s %q", recorder.Code, code, message)
		}
	}
	output := frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "partial"))
	for _, test := range []struct {
		name, request, contentType, prefix string
	}{
		{"JSON", jsonRequest, "application/json", `{"id":`},
		{"stream before created", streamRequest, "text/event-stream", ""},
		{"stream after created", streamRequest, "text/event-stream", frame(createdEvent)},
		{"stream after output", streamRequest, "text/event-stream", output},
	} {
		upstream, _, gone := blockingUpstream(t, test.contentType, test.prefix)
		recorder := serve(newTestHandler(t, `{"request_timeout_ms":100}`, upstream.URL, nil), test.request)
		waitFor(t, gone, test.name+": upstream close")
		if test.prefix == "" || test.request == jsonRequest {
			if code, _, message := errorOf(t, recorder); recorder.Code != 504 || code != codeUpstreamTimeout ||
				!strings.Contains(message, "request_timeout_ms (100)") {
				t.Errorf("%s: %d %s %q", test.name, recorder.Code, code, message)
			}
			continue
		}
		out := parseDownstream(t, recorder.Body.String())
		terminals := out.terminals()
		if len(terminals) != 1 || terminals[0].kind != "response.failed" || !out.done ||
			terminals[0].fields["response"].(map[string]any)["error"].(map[string]any)["code"] != codeUpstreamTimeout {
			t.Errorf("%s: events %v", test.name, out.kinds())
		}
	}
}

// A caller that goes away ends the upstream call, and nothing is written to it.
func TestHandlerCallerCancel(t *testing.T) {
	for _, test := range []struct {
		name, request, contentType, prefix string
	}{
		{"JSON", jsonRequest, "application/json", `{"id":`},
		{"stream before created", streamRequest, "text/event-stream", ""},
		{"stream after created", streamRequest, "text/event-stream", frame(createdEvent)},
	} {
		upstream, arrived, gone := blockingUpstream(t, test.contentType, test.prefix)
		handler := newTestHandler(t, `{}`, upstream.URL, nil)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-arrived
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		recorder := serveRequest(ctx, handler, http.MethodPost, "/v1/responses", test.request, nil)
		waitFor(t, gone, test.name+": upstream close")
		if recorder.Body.Len() != 0 || len(recorder.Header()) != 0 {
			t.Errorf("%s: wrote %v %q", test.name, recorder.Header(), recorder.Body.String())
		}
	}
	// The caller's own deadline is the caller gone, not request_timeout_ms: nothing is
	// written either.
	for _, test := range []struct{ request, contentType, prefix string }{
		{jsonRequest, "application/json", `{"id":`},
		{streamRequest, "text/event-stream", ""},
		{streamRequest, "text/event-stream", frame(createdEvent)},
	} {
		upstream, _, gone := blockingUpstream(t, test.contentType, test.prefix)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		recorder := serveRequest(ctx, newTestHandler(t, `{}`, upstream.URL, nil), http.MethodPost, "/v1/responses", test.request, nil)
		cancel()
		waitFor(t, gone, "upstream close after the caller's deadline")
		if recorder.Body.Len() != 0 || len(recorder.Header()) != 0 {
			t.Errorf("caller deadline %q: wrote %v %q", test.prefix, recorder.Header(), recorder.Body.String())
		}
	}
	// The caller gone while an HTTP error's body is read: nothing is written.
	for _, request := range []string{jsonRequest, streamRequest} {
		upstream, arrived, gone := blockingUpstreamStatus(t, 500, "application/json", `{"error":{"code":"internal",`)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-arrived
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		recorder := serveRequest(ctx, newTestHandler(t, `{}`, upstream.URL, nil), http.MethodPost, "/v1/responses", request, nil)
		waitFor(t, gone, "upstream close during the error body")
		if recorder.Body.Len() != 0 || len(recorder.Header()) != 0 {
			t.Errorf("HTTP error body: wrote %v %q", recorder.Header(), recorder.Body.String())
		}
	}
	// A caller gone before the call: nothing is sent.
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := serveRequest(ctx, newTestHandler(t, `{}`, upstream.URL, nil), http.MethodPost, "/v1/responses", jsonRequest, nil)
	if recorder.Body.Len() != 0 || len(upstream.calls()) != 0 {
		t.Errorf("cancelled before the call: %d calls, wrote %q", len(upstream.calls()), recorder.Body.String())
	}
}

// callerDeadline is a caller context whose own deadline passes on expire: it then ends
// with context.DeadlineExceeded, as a caller's timeout does.
type callerDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newCallerDeadline() *callerDeadline {
	return &callerDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (c *callerDeadline) expire()                     { c.once.Do(func() { close(c.done) }) }
func (c *callerDeadline) Done() <-chan struct{}       { return c.done }
func (c *callerDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *callerDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// signalWriter is a response recorder that reports on seen once its body holds want.
type signalWriter struct {
	*httptest.ResponseRecorder
	want string
	seen chan struct{}
	once sync.Once
}

func (s *signalWriter) Write(p []byte) (int, error) { return s.WriteString(string(p)) }

// WriteString is what io.WriteString calls; the recorder's own would skip the signal.
func (s *signalWriter) WriteString(text string) (int, error) {
	n, err := s.ResponseRecorder.WriteString(text)
	if strings.Contains(s.Body.String(), s.want) {
		s.once.Do(func() { close(s.seen) })
	}
	return n, err
}

// The caller's own deadline after output was streamed is the caller gone: the stream
// gets no failure and no [DONE], however request_timeout_ms stands.
func TestHandlerCallerDeadlineAfterOutput(t *testing.T) {
	output := frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "partial"))
	upstream, _, gone := blockingUpstream(t, "text/event-stream", output)
	ctx := newCallerDeadline()
	writer := &signalWriter{ResponseRecorder: httptest.NewRecorder(), want: "response.output_text.delta", seen: make(chan struct{})}
	go func() {
		<-writer.seen
		ctx.expire()
	}()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(streamRequest))
	request.Header.Set("Authorization", "Bearer test-key")
	newTestHandler(t, `{}`, upstream.URL, nil).ServeHTTP(writer, request)
	waitFor(t, gone, "upstream close after the caller's deadline")
	out := parseDownstream(t, writer.Body.String())
	if !strings.Contains(writer.Body.String(), "response.output_text.delta") || len(out.terminals()) != 0 || out.done {
		t.Errorf("events %v", out.kinds())
	}
}

// A timeout of the injected client is a timeout too, but not request_timeout_ms, which it
// does not name: 504 before the stream started, response.failed after.
func TestHandlerClientTimeout(t *testing.T) {
	output := frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "partial"))
	for _, test := range []struct {
		name, request, contentType, prefix string
		headers, stream                    bool
	}{
		{"awaiting headers", jsonRequest, "", "", false, false},
		{"JSON body", jsonRequest, "application/json", `{"id":`, true, false},
		{"stream before created", streamRequest, "text/event-stream", "", true, false},
		{"stream after created", streamRequest, "text/event-stream", frame(createdEvent), true, true},
		{"stream after output", streamRequest, "text/event-stream", output, true, true},
	} {
		var upstream *fakeGemini
		var gone chan struct{}
		if test.headers {
			upstream, _, gone = blockingUpstream(t, test.contentType, test.prefix)
		} else {
			gone = make(chan struct{}, 1)
			upstream = newFakeGemini(t, func(_ http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				gone <- struct{}{}
			})
		}
		client := &http.Client{Timeout: 150 * time.Millisecond}
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, client), test.request)
		waitFor(t, gone, test.name+": upstream close")
		var message string
		if !test.stream {
			var code string
			code, _, message = errorOf(t, recorder)
			if recorder.Code != 504 || code != codeUpstreamTimeout {
				t.Errorf("%s: %d %s %q", test.name, recorder.Code, code, message)
			}
		} else {
			out := parseDownstream(t, recorder.Body.String())
			terminals := out.terminals()
			if recorder.Code != 200 || len(terminals) != 1 || terminals[0].kind != "response.failed" || !out.done {
				t.Fatalf("%s: %d events %v", test.name, recorder.Code, out.kinds())
			}
			failure := terminals[0].fields["response"].(map[string]any)["error"].(map[string]any)
			if failure["code"] != codeUpstreamTimeout {
				t.Errorf("%s: failure %v", test.name, failure)
			}
			message = failure["message"].(string)
		}
		if strings.Contains(message, "request_timeout_ms") {
			t.Errorf("%s: a client timeout reported as request_timeout_ms: %q", test.name, message)
		}
	}
}

func TestHandlerUnreachable(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "application/json", interactionOK, nil))
	url := upstream.URL
	upstream.Close()
	recorder := serve(newTestHandler(t, `{}`, url, nil), jsonRequest)
	if code, _, message := errorOf(t, recorder); recorder.Code != 502 || code != "upstream_unreachable" ||
		message != "calling the Gemini API failed: connecting to it failed" {
		t.Errorf("%d %s %s", recorder.Code, code, message)
	}
}

// The text of a call error is never repeated: net/http quotes a redirect's Location it
// cannot parse (before CheckRedirect runs) and the request URL.
func TestHandlerCallErrorText(t *testing.T) {
	const location = "/%zz-synthetic-location-marker"
	for _, request := range []string{jsonRequest, streamRequest} {
		upstream := newFakeGemini(t, answerWith(302, "", "", map[string]string{"Location": location}))
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), request)
		code, _, message := errorOf(t, recorder)
		if recorder.Code != 502 || code != "upstream_unreachable" || message != "calling the Gemini API failed" {
			t.Errorf("%d %s %q", recorder.Code, code, message)
		}
		for _, unwanted := range []string{"synthetic-location-marker", "%zz", upstream.URL, "interactions", "Location"} {
			if strings.Contains(message, unwanted) || strings.Contains(recorder.Header().Get("Location"), "zz") {
				t.Errorf("message %q repeats %q", message, unwanted)
			}
		}
		if len(upstream.calls()) != 1 {
			t.Errorf("%d upstream calls", len(upstream.calls()))
		}
	}
}

// The caller's key, when a gateway quotes it back in its diagnostics, is withheld from
// every translated failure: a diagnostic field that contains it is replaced whole, even
// when the key lies past the excerpt's cut; overflow is still told from the diagnostics as
// received.
func TestHandlerWithholdsAPIKey(t *testing.T) {
	const key = "AIzaSyntheticKey0123456789"
	quoting := func(message string) string { return strings.ReplaceAll(message, "KEY", key) }
	diagnostic := func(code, message string) string {
		return fmt.Sprintf(`{"code":%q,"message":%q}`, quoting(code), quoting(message))
	}
	// The key straddles the excerpt's cut, so cutting the field would repeat a part.
	straddling := strings.Repeat("y", maxDiagnosticBytes-len("x ")-len("...")-10) + "KEY"
	overflow := "The input token count (2000000) exceeds the maximum number of tokens allowed (1048576) for KEY."
	failedInteraction := func(errors string) string {
		return `{"id":"int_1","status":"failed","errors":[` + errors + `]}`
	}
	for _, test := range []struct {
		name, request, contentType string
		status                     int
		body                       string
		wantCode                   string
	}{
		{"HTTP error", jsonRequest, "application/json", 403, `{"error":` + diagnostic("KEY", "API key KEY not valid") + `}`, codeUpstreamError},
		{"HTTP error cut", streamRequest, "application/json", 400, `{"error":` + diagnostic("x", straddling) + `}`, codeUpstreamError},
		{"HTTP overflow", jsonRequest, "application/json", 400, `{"error":` + diagnostic("invalid_argument", overflow) + `}`, codeContextOverflow},
		{"failed JSON", jsonRequest, "application/json", 200, failedInteraction(diagnostic("x", "bad KEY")), "interaction_failed"},
		{"failed JSON cut", jsonRequest, "application/json", 200, failedInteraction(diagnostic("x", straddling)), "interaction_failed"},
		{"failed JSON overflow", jsonRequest, "application/json", 200, failedInteraction(diagnostic("x", overflow)), codeContextOverflow},
		{"error event before created", streamRequest, "text/event-stream", 200,
			frames(`{"event_type":"error","error":` + diagnostic("KEY", "bad KEY") + `}`), codeUpstreamError},
		{"overflow event before created", streamRequest, "text/event-stream", 200,
			frames(`{"event_type":"error","error":` + diagnostic("x", overflow) + `}`), codeContextOverflow},
		{"error event after output", streamRequest, "text/event-stream", 200,
			frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), `{"event_type":"error","error":`+diagnostic("x", straddling)+`}`), codeUpstreamError},
		{"failed stream", streamRequest, "text/event-stream", 200,
			frames(createdEvent, completedEvent(failedInteraction(diagnostic("KEY", "bad KEY")))), "interaction_failed"},
	} {
		upstream := newFakeGemini(t, answerWith(test.status, test.contentType, test.body, nil))
		recorder := serveRequest(context.Background(), newTestHandler(t, `{}`, upstream.URL, nil), http.MethodPost, "/v1/responses",
			test.request, map[string]string{"Authorization": "Bearer " + key})
		code, message := failureOf(t, test.name, recorder)
		if code != test.wantCode || !strings.Contains(message, withheldKey) {
			t.Errorf("%s: %s %q", test.name, code, message)
		}
		if strings.Contains(recorder.Body.String(), key[:4]) {
			t.Errorf("%s: the answer repeats the key: %s", test.name, recorder.Body.String())
		}
		if calls := upstream.calls(); len(calls) != 1 || calls[0].Header.Get("x-goog-api-key") != key {
			t.Errorf("%s: the key was not sent upstream", test.name)
		}
	}
}

// failureOf is the code and message of a failed answer: the JSON error, or the error of the
// one response.failed of a stream.
func failureOf(t *testing.T, name string, recorder *httptest.ResponseRecorder) (code, message string) {
	t.Helper()
	if !strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/event-stream") {
		code, _, message = errorOf(t, recorder)
		return code, message
	}
	terminals := parseDownstream(t, recorder.Body.String()).terminals()
	if len(terminals) != 1 || terminals[0].kind != "response.failed" {
		t.Fatalf("%s: terminals %v", name, terminals)
	}
	failure := terminals[0].fields["response"].(map[string]any)["error"].(map[string]any)
	return failure["code"].(string), failure["message"].(string)
}

// Output the adapter cannot translate fails with the structural reason only: a wire value,
// here the caller's key in an id, a name, a type or a status, is never repeated by the
// failure, in a JSON answer, before interaction.created or after output. Only an item the
// stream already sent as it was (streamed) carries it.
func TestHandlerInvalidOutputRepeatsNoWireValue(t *testing.T) {
	const key = "AIzaSyntheticKey0123456789"
	interaction := func(status, steps string) string {
		return `{"id":"int_1","status":"` + status + `","steps":[` + steps + `]}`
	}
	call := func(id, name string) string {
		return `{"type":"function_call","id":"` + id + `","name":"` + name + `","arguments":{}}`
	}
	streamed := map[string]bool{"function not offered in stream": true}
	for _, test := range []struct {
		name, request, contentType, body string
		wantStatus                       int
		wantCode, wantMessage            string
	}{
		{"JSON status", jsonRequest, "application/json", interaction(key, ""), 502, "upstream_invalid_body", "interaction status is not a final status"},
		{"JSON step type", jsonRequest, "application/json", interaction("completed", `{"type":"`+key+`"}`), 502, "upstream_invalid_body", "steps[0]: step type is not supported"},
		{"JSON content type", jsonRequest, "application/json", interaction("completed", `{"type":"model_output","content":[{"type":"`+key+`"}]}`),
			502, "upstream_invalid_body", "steps[0].content[0]: content type is not supported"},
		{"JSON repeated call id", jsonRequest, "application/json", interaction("completed", call(key, "f")+","+call(key, "g")),
			502, "upstream_invalid_body", "steps[1]: function_call id is not unique"},
		{"JSON call without arguments", jsonRequest, "application/json", interaction("completed", `{"type":"function_call","id":"`+key+`","name":"f"}`),
			502, "upstream_invalid_body", "steps[0]: function_call needs an arguments object"},
		{"JSON function not offered", jsonRequest, "application/json", interaction("completed", call("c", key)),
			502, "upstream_invalid_body", "output item 0: function_call names a function, which the request does not offer"},
		{"event before created", streamRequest, "text/event-stream", frames(`{"event_type":"` + key + `"}`),
			502, codeInvalidStream, "an upstream event came before interaction.created"},
		{"event type after output", streamRequest, "text/event-stream",
			frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), `{"event_type":"`+key+`"}`),
			200, codeInvalidStream, "an upstream event type is not supported"},
		{"step type after output", streamRequest, "text/event-stream",
			frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), startEvent(1, `{"type":"`+key+`"}`)),
			200, codeInvalidStream, "step index 1: step type is not supported"},
		{"delta type after output", streamRequest, "text/event-stream",
			frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), deltaEvent(0, `{"type":"`+key+`"}`)),
			200, codeInvalidStream, "step index 0: the delta type does not belong to a model_output step"},
		{"completed status after output", streamRequest, "text/event-stream",
			frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), completedEvent(interaction(key, ""))),
			200, codeInvalidStream, "interaction.completed has a status that is not a final status"},
		{"function not offered in stream", streamRequest, "text/event-stream",
			frames(createdEvent, startEvent(0, call("c", key)), stopEvent(0), completedEvent(`{"id":"int_1","status":"completed"}`)),
			200, codeInvalidStream, "output item 0: function_call names a function, which the request does not offer"},
	} {
		upstream := newFakeGemini(t, answerWith(200, test.contentType, test.body, nil))
		recorder := serveRequest(context.Background(), newTestHandler(t, `{}`, upstream.URL, nil), http.MethodPost, "/v1/responses",
			test.request, map[string]string{"Authorization": "Bearer " + key})
		code, message := failureOf(t, test.name, recorder)
		if recorder.Code != test.wantStatus || code != test.wantCode || !strings.HasSuffix(message, ": "+test.wantMessage) {
			t.Errorf("%s: %d %s %q, want %q", test.name, recorder.Code, code, message, test.wantMessage)
		}
		if strings.Contains(message, key[:4]) || !streamed[test.name] && strings.Contains(recorder.Body.String(), key[:4]) {
			t.Errorf("%s: the answer repeats a wire value: %s", test.name, recorder.Body.String())
		}
	}
}

// A stream failure before interaction.created is a JSON error with a status that matches
// it; once the interaction is known, its failed response is streamed with its id and usage.
func TestHandlerStreamFailures(t *testing.T) {
	overflowEvent := `{"event_type":"error","error":{"code":"invalid_argument","message":"The input token count (5) exceeds the maximum number of tokens allowed (4)."}}`
	createdWithUsage := `{"event_type":"interaction.created","interaction":{"id":"int_1","status":"in_progress","usage":{"total_input_tokens":9}}}`
	for _, test := range []struct {
		name       string
		events     string
		wantStatus int
		wantCode   string
	}{
		{"overflow before created", frames(overflowEvent), 400, codeContextOverflow},
		{"error before created", frames(`{"event_type":"error","error":{"code":"internal","message":"x"}}`), 502, codeUpstreamError},
		{"end before created", "", 502, codeStreamEnded},
		{"garbage before created", frames(`not json`), 502, codeInvalidStream},
	} {
		upstream := newFakeGemini(t, answerWith(200, "text/event-stream", test.events, nil))
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), streamRequest)
		if code, _, _ := errorOf(t, recorder); recorder.Code != test.wantStatus || code != test.wantCode {
			t.Errorf("%s: %d %s", test.name, recorder.Code, code)
		}
	}
	for _, test := range []struct {
		name, events, wantCode string
	}{
		{"failed interaction", frames(createdWithUsage, completedEvent(`{"id":"int_1","status":"failed","errors":[{"code":"x","message":"boom"}]}`)), "interaction_failed"},
		{"overflow after created", frames(createdWithUsage, overflowEvent), codeContextOverflow},
		{"end after created", frames(createdWithUsage), codeStreamEnded},
		{"error after output", frames(createdWithUsage, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"),
			`{"event_type":"error","error":{"code":"internal","message":"x"}}`), codeUpstreamError},
	} {
		upstream := newFakeGemini(t, answerWith(200, "text/event-stream", test.events, nil))
		recorder := serve(newTestHandler(t, `{}`, upstream.URL, nil), streamRequest)
		out := parseDownstream(t, recorder.Body.String())
		terminals := out.terminals()
		if recorder.Code != 200 || len(terminals) != 1 || terminals[0].kind != "response.failed" || !out.done {
			t.Fatalf("%s: %d events %v", test.name, recorder.Code, out.kinds())
		}
		response := terminals[0].fields["response"].(map[string]any)
		if response["id"] != "resp_int_1" || response["error"].(map[string]any)["code"] != test.wantCode ||
			numberField(t, response["usage"].(map[string]any)["input_tokens"]) != 9 {
			t.Errorf("%s: response %v", test.name, response)
		}
		if strings.Count(recorder.Body.String(), "event: response.created") != 1 {
			t.Errorf("%s: more than one response", test.name)
		}
	}
}

// closeTracker is an upstream body that records Close.
type closeTracker struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeTracker) Close() error { c.closed.Store(true); return nil }

type fixedTransport struct {
	status      int
	contentType string
	body        *closeTracker
}

func (f *fixedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	header := http.Header{}
	if f.contentType != "" {
		header.Set("Content-Type", f.contentType)
	}
	return &http.Response{StatusCode: f.status, Header: header, Body: f.body, Request: request}, nil
}

// Every answer's body is closed, whatever the outcome.
func TestHandlerClosesUpstreamBody(t *testing.T) {
	for _, test := range []struct {
		name, request, contentType, body, settings string
		status                                     int
	}{
		{"JSON", jsonRequest, "application/json", interactionOK, `{}`, 200},
		{"JSON too large", jsonRequest, "application/json", interactionOK, `{"max_response_bytes":8}`, 200},
		{"JSON invalid", jsonRequest, "application/json", `[]`, `{}`, 200},
		{"stream", streamRequest, "text/event-stream", frames(createdEvent, completedEvent(interactionOK)), `{}`, 200},
		{"stream failed early", streamRequest, "text/event-stream", "", `{}`, 200},
		{"stream with more after the end", streamRequest, "text/event-stream", frames(createdEvent, completedEvent(interactionOK)) + strings.Repeat("x", 1<<20), `{}`, 200},
		{"wrong media type", jsonRequest, "text/html", "<html/>", `{}`, 200},
		{"redirect", jsonRequest, "", "", `{}`, 307},
		{"HTTP error", streamRequest, "application/json", `{"error":{"code":"x","message":"y"}}`, `{}`, 500},
	} {
		tracker := &closeTracker{Reader: strings.NewReader(test.body)}
		client := &http.Client{Transport: &fixedTransport{status: test.status, contentType: test.contentType, body: tracker}}
		serve(newTestHandler(t, test.settings, "https://gemini.invalid/v1beta", client), test.request)
		if !tracker.closed.Load() {
			t.Errorf("%s: upstream body left open", test.name)
		}
	}
}

// One handler serves concurrent requests, each with its own key.
func TestHandlerConcurrentRequests(t *testing.T) {
	upstream := newFakeGemini(t, answerWith(200, "text/event-stream", frames(createdEvent, completedEvent(interactionOK)), nil))
	handler := newTestHandler(t, `{}`, upstream.URL, nil)
	const requests = 8
	var wait sync.WaitGroup
	for index := range requests {
		wait.Add(1)
		go func() {
			defer wait.Done()
			recorder := serveRequest(context.Background(), handler, http.MethodPost, "/v1/responses", streamRequest,
				map[string]string{"Authorization": fmt.Sprintf("Bearer key-%d", index)})
			if recorder.Code != 200 || !strings.Contains(recorder.Body.String(), "response.completed") {
				t.Errorf("request %d: %d", index, recorder.Code)
			}
		}()
	}
	wait.Wait()
	seen := map[string]bool{}
	for _, call := range upstream.calls() {
		seen[call.Header.Get("x-goog-api-key")] = true
	}
	if len(seen) != requests {
		t.Errorf("keys seen %v", seen)
	}
}
