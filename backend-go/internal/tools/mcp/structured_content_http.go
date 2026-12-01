package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// structuredContentRoundTripper keeps the exact structuredContent of a streamable_http
// tool result. It sits on the HTTP client instead of around the SDK connection, so the
// SDK's own streamable connection stays unwrapped: its sessionUpdated hook opens the
// standalone GET stream the server's notifications travel on (resource updates), which a
// wrapper around the connection hides.
//
// Only a POST carrying a tools/call request is looked at. Every other request, the
// standalone GET stream and the DELETE that ends a session included, goes through
// untouched and unbuffered.
type structuredContentRoundTripper struct {
	base    http.RoundTripper
	capture *structuredContentCapture
	// maxEventBytes bounds one event of a tools/call event stream (max_result_bytes, the
	// SDK's MaxEventSize too).
	maxEventBytes int
}

func (r *structuredContentRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.Body == nil || request.Body == http.NoBody {
		return r.base.RoundTrip(request)
	}
	request, data, err := requestBodyBytes(request)
	if err != nil {
		return nil, err
	}
	if !r.capture.observeToolCalls(data) {
		return r.base.RoundTrip(request)
	}
	response, err := r.base.RoundTrip(request)
	if err != nil || response == nil || response.Body == nil || response.StatusCode/100 != 2 {
		return response, err
	}
	switch responseMediaType(response.Header.Get("Content-Type")) {
	case "application/json":
		r.capture.stripJSONBody(response)
	case "text/event-stream":
		// The rewritten events change the body's length; an event stream has none to keep.
		response.ContentLength = -1
		response.Header.Del("Content-Length")
		response.Body = &structuredContentEventBody{
			inner:         response.Body,
			reader:        bufio.NewReader(response.Body),
			capture:       r.capture,
			maxEventBytes: r.maxEventBytes,
		}
	}
	return response, nil
}

// requestBodyBytes returns the request's body. A request that can give its body again
// (GetBody, as the SDK's requests do) is left as it is; any other is cloned with the read
// body put back, so the request handed on still carries it.
func requestBodyBytes(request *http.Request) (*http.Request, []byte, error) {
	if request.GetBody != nil {
		body, err := request.GetBody()
		if err != nil {
			_ = request.Body.Close()
			return request, nil, err
		}
		data, err := io.ReadAll(body)
		_ = body.Close()
		if err != nil {
			_ = request.Body.Close()
		}
		return request, data, err
	}
	data, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return request, nil, err
	}
	clone := request.Clone(request.Context())
	clone.Body = io.NopCloser(bytes.NewReader(data))
	clone.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	return clone, data, nil
}

// observeToolCalls records the ids of the tools/call requests in one POST body (a single
// message or a batch) for the call in progress, and reports whether there was one.
func (capture *structuredContentCapture) observeToolCalls(data []byte) bool {
	if capture == nil || !bytes.Contains(data, []byte(`"tools/call"`)) {
		return false
	}
	found := false
	for _, item := range jsonRPCPayloadItems(data) {
		message, err := jsonrpc.DecodeMessage(item)
		if err != nil {
			continue
		}
		if request, ok := message.(*jsonrpc.Request); ok && request.Method == "tools/call" && request.IsCall() {
			capture.observeWrite(request)
			found = true
		}
	}
	return found
}

// jsonRPCPayloadItems splits a JSON-RPC body into its messages: the members of a batch, or
// the one message. A batch that does not decode gives none.
func jsonRPCPayloadItems(data []byte) []json.RawMessage {
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(data, &items) != nil {
			return nil
		}
		return items
	}
	return []json.RawMessage{data}
}

// stripPayload captures the structured content of the tools/call responses in one JSON-RPC
// body (a message or a batch) and returns the body without it, or false when it captured
// nothing and the body is to go on as it came.
func (capture *structuredContentCapture) stripPayload(data []byte) ([]byte, bool) {
	items := jsonRPCPayloadItems(data)
	changed := false
	for index, item := range items {
		if stripped, ok := capture.stripMessage(item); ok {
			items[index] = stripped
			changed = true
		}
	}
	if !changed {
		return data, false
	}
	if len(items) == 1 && !bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("[")) {
		return items[0], true
	}
	var batch bytes.Buffer
	batch.WriteByte('[')
	for index, item := range items {
		if index > 0 {
			batch.WriteByte(',')
		}
		batch.Write(item)
	}
	batch.WriteByte(']')
	return batch.Bytes(), true
}

// stripMessage captures the structured content of one tools/call response and returns the
// response without it. jsonrpc.EncodeMessage does not escape <, > and &, so the answer does
// not grow past what the server sent (and the SDK's MaxEventSize) on the way.
func (capture *structuredContentCapture) stripMessage(data []byte) ([]byte, bool) {
	message, err := jsonrpc.DecodeMessage(data)
	if err != nil || !capture.observeRead(message) {
		return data, false
	}
	encoded, err := jsonrpc.EncodeMessage(withoutStructuredContent(message))
	if err != nil {
		return data, false
	}
	return encoded, true
}

// stripJSONBody reads a tools/call answer sent as one JSON body, which the SDK reads whole
// anyway (bodyLimitRoundTripper below bounds it to max_result_bytes), and puts it back
// without the captured structured content. A failed read is handed on as the same failure
// after the bytes that were read, so the SDK reacts to it as it did.
func (capture *structuredContentCapture) stripJSONBody(response *http.Response) {
	data, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		response.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), failingReader{err: err}))
		return
	}
	if stripped, ok := capture.stripPayload(data); ok {
		data = stripped
		response.ContentLength = int64(len(data))
		if response.Header.Get("Content-Length") != "" {
			response.Header.Set("Content-Length", strconv.Itoa(len(data)))
		}
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// structuredContentEventBody is the event stream of a tools/call POST. It reads one event at
// a time, at most maxEventBytes of it, and hands each on as soon as it ends: an event
// carrying the call's response loses its captured structuredContent; every other event
// (notifications, the server's own requests, comments) goes on byte for byte. Lines are
// framed as the SDK frames them: split at "\n", a trailing "\r" dropped, "data" values
// trimmed and joined with "\n", an event ended by an empty line or the end of the stream.
type structuredContentEventBody struct {
	inner         io.ReadCloser
	reader        *bufio.Reader
	capture       *structuredContentCapture
	maxEventBytes int

	event     []byte // the raw bytes of the event being read
	lineStart int    // where the event's current line starts
	eventDone bool   // event was handed on and may be reused
	pending   []byte // bytes to return before reading on
	// passThrough is set once one event outgrew maxEventBytes: the bytes read so far and
	// the rest of the stream go on unparsed, so the SDK's MaxEventSize, the same limit,
	// refuses that event as it would without this body, and nothing more is buffered here.
	passThrough bool
	err         error
}

func (b *structuredContentEventBody) Read(buffer []byte) (int, error) {
	for len(b.pending) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		if b.passThrough {
			return b.reader.Read(buffer)
		}
		b.readLine()
	}
	count := copy(buffer, b.pending)
	b.pending = b.pending[count:]
	return count, nil
}

func (b *structuredContentEventBody) readLine() {
	if b.eventDone {
		b.event, b.lineStart, b.eventDone = b.event[:0], 0, false
	}
	line, err := b.reader.ReadSlice('\n')
	b.event = append(b.event, line...)
	if b.maxEventBytes > 0 && len(b.event) > b.maxEventBytes {
		b.pending, b.event, b.lineStart = b.event, nil, 0
		b.passThrough = true
		return
	}
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return // the line goes on
	case errors.Is(err, io.EOF):
		// The SDK takes an event the stream ends in without an empty line.
		b.err = err
		b.pending = b.finishEvent()
		return
	case err != nil:
		// The SDK drops an event cut by a read error; nothing is captured from it.
		b.err = err
		b.pending, b.eventDone = b.event, true
		return
	}
	if len(bytes.TrimRight(b.event[b.lineStart:], "\r\n")) == 0 {
		b.pending = b.finishEvent()
		return
	}
	b.lineStart = len(b.event)
}

func (b *structuredContentEventBody) finishEvent() []byte {
	b.eventDone = true
	if stripped, ok := b.capture.stripEvent(b.event); ok {
		return stripped
	}
	return b.event
}

func (b *structuredContentEventBody) Close() error {
	return b.inner.Close()
}

// stripEvent captures the structured content of a tools/call response carried by one raw
// event and returns the event with its data lines replaced by one line of the response
// without it; its other lines (id, event, retry, comments) are kept. It reports false, and
// the event goes on unchanged, for anything else, including an event the SDK would refuse.
func (capture *structuredContentCapture) stripEvent(raw []byte) ([]byte, bool) {
	var name string
	var data []byte
	dataLines := 0
	for line := range bytes.Lines(raw) {
		field := bytes.TrimRight(line, "\r\n")
		if len(field) == 0 {
			continue
		}
		key, value, found := bytes.Cut(field, []byte{':'})
		if !found {
			return nil, false
		}
		switch string(key) {
		case "event":
			name = strings.TrimSpace(string(value))
		case "data":
			if dataLines > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimSpace(value)...)
			dataLines++
		}
	}
	if len(data) == 0 || (name != "" && name != "message") {
		return nil, false
	}
	message, ok := capture.stripMessage(data)
	if !ok {
		return nil, false
	}
	stripped := make([]byte, 0, len(raw))
	written := false
	for line := range bytes.Lines(raw) {
		if key, _, found := bytes.Cut(line, []byte{':'}); found && string(key) == "data" {
			if !written {
				stripped = append(stripped, "data: "...)
				stripped = append(stripped, message...)
				stripped = append(stripped, '\n')
				written = true
			}
			continue
		}
		stripped = append(stripped, line...)
	}
	return stripped, true
}

func responseMediaType(contentType string) string {
	mediaType, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(mediaType))
}
