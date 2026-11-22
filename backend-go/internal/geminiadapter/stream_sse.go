package geminiadapter

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// errFrameTooLarge and errStreamTooLarge report a cap reached while reading the upstream
// stream; the read stops there, so neither cap is ever exceeded in memory.
var (
	errFrameTooLarge  = errors.New("frame larger than max_event_bytes")
	errStreamTooLarge = errors.New("stream larger than max_response_bytes")
)

// sseReader reads the data of the events of an upstream server-sent event stream, within
// two caps: maxFrame bytes for one event (all its lines, comments and terminators
// included) and maxTotal bytes for the whole stream (every byte read: events, comments,
// blank lines and lines of fields it skips). Lines end with LF or CRLF; a lone CR, which
// EventSource also accepts, is not a line end here.
type sseReader struct {
	reader   *bufio.Reader
	maxFrame int64
	// remaining is what maxTotal still allows.
	remaining int64
	frame     int64
	line      bytes.Buffer
}

func newSSEReader(body io.Reader, maxFrame, maxTotal int64) *sseReader {
	return &sseReader{reader: bufio.NewReader(body), maxFrame: maxFrame, remaining: maxTotal}
}

// next returns the data of the next event, its data lines joined by LF. Comments, fields
// other than data, and events without a data field are skipped. A data field with an empty
// value counts, as in EventSource (it adds an empty line, and the trailing LF is
// stripped): an event whose only data field is empty is returned as empty data, which the
// caller refuses as not a JSON object. At the end of the stream it returns io.EOF; an
// event the stream ends in the middle of is dropped, as SSE requires.
func (r *sseReader) next() (string, error) {
	var data []string
	r.frame = 0
	for {
		line, err := r.readLine()
		if err != nil {
			return "", err
		}
		if line == "" {
			r.frame = 0
			if len(data) > 0 {
				return strings.Join(data, "\n"), nil
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		if field == "data" {
			data = append(data, strings.TrimPrefix(value, " "))
		}
	}
}

// readLine reads one line without its terminator. It counts the bytes against both caps
// as they arrive, so a line longer than either cap is never held whole.
func (r *sseReader) readLine() (string, error) {
	r.line.Reset()
	for {
		chunk, err := r.reader.ReadSlice('\n')
		if size := int64(len(chunk)); size > 0 {
			if r.frame+size > r.maxFrame {
				return "", errFrameTooLarge
			}
			if size > r.remaining {
				return "", errStreamTooLarge
			}
			r.frame += size
			r.remaining -= size
			r.line.Write(chunk)
		}
		switch {
		case err == nil:
			line := bytes.TrimSuffix(bytes.TrimSuffix(r.line.Bytes(), []byte("\n")), []byte("\r"))
			return string(line), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && r.line.Len() > 0:
			// A last line without terminator ends no event; the event it belongs to is
			// dropped with it.
			return "", io.EOF
		default:
			return "", err
		}
	}
}

// sseWriter writes Responses stream events to the client. The HTTP response starts with
// the first write, never before, so the handler can still answer with an error status
// while nothing was written. Every write is flushed. The first write or flush error is
// kept and every later write returns it without writing.
type sseWriter struct {
	w          http.ResponseWriter
	controller *http.ResponseController
	begun      bool
	events     int
	err        error
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	return &sseWriter{w: w, controller: http.NewResponseController(w)}
}

// event writes one event: its fields with type and the next sequence_number.
func (s *sseWriter) event(kind string, fields map[string]any) error {
	if s.err != nil {
		return s.err
	}
	payload := make(map[string]any, len(fields)+2)
	for name, value := range fields {
		payload[name] = value
	}
	payload["type"], payload["sequence_number"] = kind, s.events
	encoded, err := marshalJSON(payload)
	if err != nil {
		s.err = fmt.Errorf("encode %s event: %w", kind, err)
		return s.err
	}
	s.events++
	return s.write("event: " + kind + "\ndata: " + string(encoded) + "\n\n")
}

// done ends the stream as the Responses API does.
func (s *sseWriter) done() error { return s.write("data: [DONE]\n\n") }

func (s *sseWriter) write(text string) error {
	if s.err != nil {
		return s.err
	}
	if !s.begun {
		s.begun = true
		header := s.w.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		header.Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(http.StatusOK)
	}
	if _, err := io.WriteString(s.w, text); err != nil {
		s.err = err
		return err
	}
	if err := s.controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.err = err
		return err
	}
	return nil
}
