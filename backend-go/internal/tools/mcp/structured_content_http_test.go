package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpSDK "github.com/modelcontextprotocol/go-sdk/mcp"

	"jad/backend-go/internal/sessionfs"
)

// A streamable_http server that offers resource subscriptions gets the watch tools, and a
// change it reports reaches the manager: over the standalone GET stream the SDK opens from
// its connection's sessionUpdated hook (a 2025 session), and over the subscriptions/listen
// stream of the 2026-07-28 protocol. The hook fires because the SDK's transport is not
// wrapped; structuredContent is captured on the HTTP requests instead.
func TestStreamableHTTPResourceSubscriptionsDeliverUpdates(t *testing.T) {
	for _, protocol := range []struct {
		name       string
		versions   []string
		standalone bool
	}{
		{name: "standalone GET stream", versions: []string{"2025-11-25"}, standalone: true},
		{name: "subscriptions/listen stream", standalone: false},
	} {
		t.Run(protocol.name, func(t *testing.T) {
			server := mcpSDK.NewServer(&mcpSDK.Implementation{Name: "watch", Version: "1.0.0"}, &mcpSDK.ServerOptions{
				SubscribeHandler:          func(context.Context, *mcpSDK.SubscribeRequest) error { return nil },
				UnsubscribeHandler:        func(context.Context, *mcpSDK.UnsubscribeRequest) error { return nil },
				SupportedProtocolVersions: protocol.versions,
			})
			server.AddResource(&mcpSDK.Resource{URI: "docs://plan", Name: "plan"}, func(_ context.Context, request *mcpSDK.ReadResourceRequest) (*mcpSDK.ReadResourceResult, error) {
				return &mcpSDK.ReadResourceResult{Contents: []*mcpSDK.ResourceContents{{URI: request.Params.URI, Text: "v1"}}}, nil
			})
			handler := mcpSDK.NewStreamableHTTPHandler(func(*http.Request) *mcpSDK.Server { return server }, nil)
			var standaloneGETs atomic.Int32
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					standaloneGETs.Add(1)
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(func() {
				httpServer.CloseClientConnections()
				httpServer.Close()
			})
			reference := bodyLimitTestServerReference(t, "docs", httpServer.URL, 65_536)
			reference.Resources = true
			manager := NewManager(nil)
			defer manager.Close()
			loaded, err := manager.LoadTools(context.Background(), []sessionfs.MCPServerReference{reference}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			subscribeTool := featureTool(t, loaded, "mcp:docs:resources/subscribe")
			unsubscribeTool := featureTool(t, loaded, "mcp:docs:resources/unsubscribe")
			if got := callFeature(t, subscribeTool, map[string]any{"uri": "docs://plan"}); !strings.Contains(got, `\"subscribed\":true`) {
				t.Fatalf("subscribe tool = %s", got)
			}

			// The standalone stream may open after the subscribe answered; a change the server
			// reports before it is open has nowhere to go, so the change is reported again until
			// one arrives.
			deadline := time.Now().Add(5 * time.Second)
			updated := false
			for !updated && time.Now().Before(deadline) {
				if err := server.ResourceUpdated(context.Background(), &mcpSDK.ResourceUpdatedNotificationParams{URI: "docs://plan"}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
				events, _, _ := manager.ResourceEvents(0)
				for _, event := range events {
					updated = updated || (event.Kind == ResourceEventUpdated && event.URI == "docs://plan")
				}
			}
			if !updated {
				events, _, _ := manager.ResourceEvents(0)
				t.Fatalf("no update of docs://plan reached the manager: %+v", events)
			}
			if protocol.standalone && standaloneGETs.Load() == 0 {
				t.Fatal("the client never opened the standalone GET stream")
			}

			if got := callFeature(t, unsubscribeTool, map[string]any{"uri": "docs://plan"}); !strings.Contains(got, `\"subscribed\":false`) {
				t.Fatalf("unsubscribe tool = %s", got)
			}
			if _, _, subscriptions := manager.ResourceEvents(0); len(subscriptions) != 0 {
				t.Fatalf("subscriptions after unsubscribe = %+v", subscriptions)
			}
		})
	}
}

// A tools/call answered as an event stream keeps its exact structured content: the answer
// comes split over two data lines with CRLF line ends, after a comment and a notification.
// Without the capture the SDK would refuse 1e400 and round the large integer.
func TestManagerKeepsStructuredContentOfAnEventStreamAnswer(t *testing.T) {
	parts := structuredContentAnswerParts(t, func(w http.ResponseWriter, id json.RawMessage) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": keep-alive\r\n\r\n")
		_, _ = io.WriteString(w, "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{\"level\":\"info\",\"data\":\"working\"}}\r\n\r\n")
		_, _ = io.WriteString(w, "id: 7\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":"+string(id)+",\r\ndata: \"result\":{\"content\":[{\"type\":\"text\",\"text\":\"ok\"}],\"structuredContent\":{\"m\":1e400,\"id\":9007199254740993}}}\r\n\r\n")
	}, 1<<20)
	for _, part := range parts {
		if part.Text != nil && strings.Contains(*part.Text, `"status":"error"`) {
			t.Fatalf("tool result reported an error: %+v", parts)
		}
	}
	if got, want := structuredContentText(t, parts), `{"m":null,"id":9007199254740993}`; got != want {
		t.Fatalf("structured content = %s, want %s", got, want)
	}
}

type closeTrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *closeTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

// stubStructuredRoundTripper answers every request with the given body and records the
// request body it was handed.
func stubStructuredRoundTripper(capture *structuredContentCapture, contentType string, body io.ReadCloser, sent *[]byte) *structuredContentRoundTripper {
	return &structuredContentRoundTripper{
		capture:       capture,
		maxEventBytes: 1 << 20,
		base: stubRoundTripper(func(request *http.Request) (*http.Response, error) {
			if request.Body != nil {
				data, err := io.ReadAll(request.Body)
				if err != nil {
					return nil, err
				}
				*sent = data
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{contentType}},
				Body:       body,
			}, nil
		}),
	}
}

// The standalone GET stream, the DELETE that ends a session and a POST that is not a
// tools/call get the base's response as it is (not read, not wrapped), and nothing is
// captured from them.
func TestStructuredContentRoundTripperPassesOtherRequestsThrough(t *testing.T) {
	answer := `{"jsonrpc":"2.0","id":1,"result":{"content":[],"structuredContent":{"x":1}}}`
	for _, test := range []struct {
		name, method, contentType, body string
	}{
		{name: "standalone GET", method: http.MethodGet, contentType: "text/event-stream", body: "data: " + answer + "\n\n"},
		{name: "DELETE", method: http.MethodDelete, contentType: "application/json", body: answer},
		{name: "POST tools/list", method: http.MethodPost, contentType: "application/json", body: answer},
		{name: "POST tools/list event stream", method: http.MethodPost, contentType: "text/event-stream", body: "data: " + answer + "\n\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			capture := newStructuredContentCapture()
			pending := capture.begin()
			responseBody := &closeTrackingBody{Reader: strings.NewReader(test.body)}
			var sent []byte
			transport := stubStructuredRoundTripper(capture, test.contentType, responseBody, &sent)
			var requestBody io.Reader
			requestJSON := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
			if test.method == http.MethodPost {
				requestBody = strings.NewReader(requestJSON)
			}
			request, err := http.NewRequest(test.method, "http://mcp.example.test/mcp", requestBody)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.Body != io.ReadCloser(responseBody) {
				t.Fatalf("response body was replaced by %T", response.Body)
			}
			if test.method == http.MethodPost && string(sent) != requestJSON {
				t.Fatalf("request body sent = %q, want %q", sent, requestJSON)
			}
			if got := capture.finish(pending); got != nil {
				t.Fatalf("captured %s from a request that is not a tools/call", got)
			}
		})
	}
}

// A tools/call answered with one JSON body: the request goes on with its body (whether or
// not it can give it again), the answer loses its structuredContent with a length that
// matches the new body, and the capture holds the field byte for byte. In a batch only the
// tools/call answer is changed.
func TestStructuredContentRoundTripperStripsAJSONToolCallAnswer(t *testing.T) {
	for _, test := range []struct {
		name, request, answer, want, captured string
		noGetBody                             bool
	}{
		{
			name:     "single",
			request:  `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t"}}`,
			answer:   `{"jsonrpc":"2.0","id":2,"result":{"content":[],"structuredContent":{"b":1e400,"a":9007199254740993}}}`,
			want:     `{"jsonrpc":"2.0","id":2,"result":{"content":[]}}`,
			captured: `{"b":1e400,"a":9007199254740993}`,
		},
		{
			name:      "single without GetBody",
			request:   `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t"}}`,
			answer:    `{"jsonrpc":"2.0","id":2,"result":{"content":[],"structuredContent":{"b":2}}}`,
			want:      `{"jsonrpc":"2.0","id":2,"result":{"content":[]}}`,
			captured:  `{"b":2}`,
			noGetBody: true,
		},
		{
			name:     "batch",
			request:  `[{"jsonrpc":"2.0","id":1,"method":"tools/list"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"t"}}]`,
			answer:   `[{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"x":1}}},{"jsonrpc":"2.0","id":2,"result":{"content":[],"structuredContent":{"y":2}}}]`,
			want:     `[{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"x":1}}},{"jsonrpc":"2.0","id":2,"result":{"content":[]}}]`,
			captured: `{"y":2}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			capture := newStructuredContentCapture()
			pending := capture.begin()
			var sent []byte
			transport := stubStructuredRoundTripper(capture, "application/json; charset=utf-8", io.NopCloser(strings.NewReader(test.answer)), &sent)
			base := transport.base
			transport.base = stubRoundTripper(func(request *http.Request) (*http.Response, error) {
				response, err := base.RoundTrip(request)
				if err == nil {
					response.ContentLength = int64(len(test.answer))
					response.Header.Set("Content-Length", strconv.Itoa(len(test.answer)))
				}
				return response, err
			})
			request, err := http.NewRequest(http.MethodPost, "http://mcp.example.test/mcp", strings.NewReader(test.request))
			if err != nil {
				t.Fatal(err)
			}
			if test.noGetBody {
				request.GetBody = nil
				request.Body = io.NopCloser(strings.NewReader(test.request))
			}
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			if string(sent) != test.request {
				t.Fatalf("request body sent = %q, want %q", sent, test.request)
			}
			got, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != test.want {
				t.Fatalf("answer = %s, want %s", got, test.want)
			}
			if response.ContentLength != int64(len(got)) || response.Header.Get("Content-Length") != strconv.Itoa(len(got)) {
				t.Fatalf("length = %d / %q, body is %d bytes", response.ContentLength, response.Header.Get("Content-Length"), len(got))
			}
			if captured := capture.finish(pending); string(captured) != test.captured {
				t.Fatalf("captured = %s, want %s", captured, test.captured)
			}
		})
	}
}

func newTestEventBody(capture *structuredContentCapture, stream io.Reader, maxEventBytes int) (*structuredContentEventBody, *closeTrackingBody) {
	inner := &closeTrackingBody{Reader: stream}
	// A small buffer makes every long line arrive in pieces (bufio.ErrBufferFull).
	return &structuredContentEventBody{inner: inner, reader: bufio.NewReaderSize(inner, 16), capture: capture, maxEventBytes: maxEventBytes}, inner
}

func toolCallCapture(t *testing.T, ids ...float64) (*structuredContentCapture, *pendingToolResult) {
	t.Helper()
	capture := newStructuredContentCapture()
	pending := capture.begin()
	for _, id := range ids {
		capture.observeWrite(&jsonrpc.Request{ID: mustTestJSONRPCID(t, id), Method: "tools/call"})
	}
	return capture, pending
}

// An event stream is handed on one event at a time: a comment, a notification, a server
// request and an answer to another id go on byte for byte, the call's answer keeps its id,
// event and retry lines and has its data lines replaced by one line without the captured
// structuredContent; closing the body closes the response's.
func TestStructuredContentEventBodyStripsOnlyTheCallsAnswer(t *testing.T) {
	untouched := ": keep-alive\r\n\r\n" +
		"event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"structuredContent\":{\"n\":1}}}\r\n\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":\"s1\",\"method\":\"sampling/createMessage\",\"params\":{}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{\"structuredContent\":{\"other\":true}}}\n\n"
	answer := "id: 7\r\nevent: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\r\ndata:\"result\":{\"content\":[],\"structuredContent\":{\"a\":1e400}}}\r\nretry: 10\r\n\r\n"
	stripped, err := jsonrpc.EncodeMessage(&jsonrpc.Response{ID: mustTestJSONRPCID(t, float64(2)), Result: json.RawMessage(`{"content":[]}`)})
	if err != nil {
		t.Fatal(err)
	}
	want := untouched + "id: 7\r\nevent: message\r\ndata: " + string(stripped) + "\nretry: 10\r\n\r\n"

	capture, pending := toolCallCapture(t, 2)
	body, inner := newTestEventBody(capture, strings.NewReader(untouched+answer), 1<<20)
	got, err := io.ReadAll(iotest.OneByteReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("stream =\n%q\nwant\n%q", got, want)
	}
	if captured := capture.finish(pending); string(captured) != `{"a":1e400}` {
		t.Fatalf("captured = %s", captured)
	}
	if err := body.Close(); err != nil || !inner.closed.Load() {
		t.Fatalf("Close() = %v, inner closed = %v", err, inner.closed.Load())
	}
}

// A stripped answer is never longer than the event the server sent, so an event within the
// SDK's MaxEventSize stays within it: <, > and & in the content are not escaped again.
func TestStructuredContentEventBodyDoesNotGrowAnAnswer(t *testing.T) {
	text := strings.Repeat("<a&b>", 40)
	event := `data: {"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"` + text + `"}],"structuredContent":{"a":1}}}` + "\n\n"
	capture, pending := toolCallCapture(t, 2)
	body, _ := newTestEventBody(capture, strings.NewReader(event), len(event))
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	want := `data: {"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"` + text + `"}]}}` + "\n\n"
	if string(got) != want || len(got) > len(event) {
		t.Fatalf("stream =\n%q\nwant\n%q (at most %d bytes)", got, want, len(event))
	}
	if captured := capture.finish(pending); string(captured) != `{"a":1}` {
		t.Fatalf("captured = %s", captured)
	}
}

// An event larger than maxEventBytes is not held: what was read and the rest of the stream
// go on unchanged, so the SDK's MaxEventSize (the same limit) refuses it as before, and
// nothing is captured from it.
func TestStructuredContentEventBodyLeavesAnOversizedEventToTheSDK(t *testing.T) {
	const maxEventBytes = 64
	stream := "data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[],\"structuredContent\":{\"text\":\"" + strings.Repeat("x", 2*maxEventBytes) + "\"}}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{\"structuredContent\":{}}}\n\n"
	capture, pending := toolCallCapture(t, 2, 3)
	body, _ := newTestEventBody(capture, strings.NewReader(stream), maxEventBytes)
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != stream {
		t.Fatalf("stream =\n%q\nwant it unchanged", got)
	}
	if captured := capture.finish(pending); captured != nil {
		t.Fatalf("captured %s from an oversized event", captured)
	}
}

// A stream that ends inside an event hands that event on as the SDK reads it (stripped
// and captured at a clean end, as it came and not captured after a read error) and then
// the reader's error.
func TestStructuredContentEventBodyAtTheEndOfTheStream(t *testing.T) {
	event := "data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[],\"structuredContent\":{\"a\":1}}}"
	stripped, err := jsonrpc.EncodeMessage(&jsonrpc.Response{ID: mustTestJSONRPCID(t, float64(2)), Result: json.RawMessage(`{"content":[]}`)})
	if err != nil {
		t.Fatal(err)
	}

	capture, pending := toolCallCapture(t, 2)
	body, _ := newTestEventBody(capture, strings.NewReader(event), 1<<20)
	got, err := io.ReadAll(body)
	if err != nil || string(got) != "data: "+string(stripped)+"\n" {
		t.Fatalf("clean end: %q, %v", got, err)
	}
	if captured := capture.finish(pending); string(captured) != `{"a":1}` {
		t.Fatalf("clean end captured %s", captured)
	}

	failure := errors.New("connection reset")
	capture, pending = toolCallCapture(t, 2)
	body, _ = newTestEventBody(capture, io.MultiReader(strings.NewReader(event), iotest.ErrReader(failure)), 1<<20)
	got, err = io.ReadAll(body)
	if !errors.Is(err, failure) || !bytes.Equal(got, []byte(event)) {
		t.Fatalf("read error: %q, %v", got, err)
	}
	if captured := capture.finish(pending); captured != nil {
		t.Fatalf("captured %s from an event cut by a read error", captured)
	}
}
