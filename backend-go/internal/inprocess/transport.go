// Package inprocess serves HTTP requests with a handler in this process, without a socket.
//
// A model whose provider speaks another protocol than the Responses API is served by a
// translator written as an http.Handler (the Anthropic adapter, the Chat Completions
// adapter). Transport puts that handler behind the ordinary Responses client, so the
// client's retry, idle guard and status handling apply to it unchanged.
package inprocess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync"

	"jad/backend-go/internal/logging"
)

// Transport is an http.RoundTripper that answers every request with Handler. The
// response body streams: the caller reads what the handler writes as it writes it, and
// closing the body cancels the handler's request context.
type Transport struct {
	Handler http.Handler
	// Logger records every handler panic with its stack: a panic after the request was
	// cancelled reaches no caller, and the error a caller gets has no stack. Nil discards.
	Logger *slog.Logger

	// afterFunc registers the hook that closes the pipe when the request context ends. Nil
	// uses context.AfterFunc; a test replaces it to hold that hook back.
	afterFunc func(ctx context.Context, f func()) (stop func() bool)
}

// errHandlerPanicked ends a stream whose handler panicked.
var errHandlerPanicked = errors.New("in-process handler panicked")

// RoundTrip runs the handler on its own goroutine and returns once it has sent its
// status, or the request was cancelled first.
func (t *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.Handler == nil {
		return nil, errors.New("in-process transport has no handler")
	}
	ctx, cancel := context.WithCancel(request.Context())
	served := request.Clone(ctx)
	if served.Body == nil {
		served.Body = http.NoBody
	}
	served.RequestURI = request.URL.RequestURI()
	served.RemoteAddr = "in-process"
	reader, writer := io.Pipe()
	w := &responseWriter{header: http.Header{}, pipe: writer, ready: make(chan struct{})}
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				// The handler's own context: the request's cancel and a closed body both end it,
				// and RoundTrip cancels it only once the abort below has closed ready.
				logging.Or(t.Logger).Error("in-process handler panicked", slog.Any("panic", recovered),
					slog.String("method", request.Method), slog.String("path", request.URL.Path),
					slog.Bool("cancelled", ctx.Err() != nil), slog.String("stack", string(debug.Stack())))
				w.abort(fmt.Errorf("%w: %v", errHandlerPanicked, recovered))
			}
			// A handler that returns because the request was cancelled would end the body with
			// EOF before the hook below closes it with the cancel: a reader would take the
			// truncated body for a complete one. After the status, the cancel is the end.
			if err := request.Context().Err(); err != nil && w.wroteHeader {
				_ = w.pipe.CloseWithError(err)
			}
			w.finish()
			if request.Body != nil {
				_ = request.Body.Close()
			}
		}()
		t.Handler.ServeHTTP(w, served)
	}()
	select {
	case <-w.ready:
	case <-request.Context().Done():
	}
	// A handler that returns because the request was cancelled sends its status as it
	// ends, so both cases can be ready at once; the cancel wins, whichever was picked. A
	// handler that panicked before its status keeps its panic in the error too; one that panics
	// later is only logged.
	if err := request.Context().Err(); err != nil {
		select {
		case <-w.ready:
			if w.err != nil {
				err = fmt.Errorf("%w; %w", err, w.err)
			}
		default:
		}
		cancel()
		_ = reader.CloseWithError(err)
		return nil, err
	}
	if w.err != nil {
		cancel()
		_ = reader.Close()
		return nil, w.err
	}
	// The status is out, so the caller owns the handler now. A caller that cancels the
	// request and never closes the body would leave a handler blocked in a pipe write
	// for good: the cancel closes the write side, which unblocks the handler and gives a
	// reader the context error, as net/http does. Close stops this hook.
	afterFunc := t.afterFunc
	if afterFunc == nil {
		afterFunc = context.AfterFunc
	}
	stop := afterFunc(request.Context(), func() {
		cancel()
		_ = writer.CloseWithError(request.Context().Err())
	})
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", w.status, http.StatusText(w.status)),
		StatusCode:    w.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        w.sent,
		Body:          &body{reader: reader, cancel: cancel, stop: stop},
		ContentLength: -1,
		Request:       request,
	}, nil
}

// body is the response body: closing it stops the handler.
type body struct {
	reader *io.PipeReader
	cancel context.CancelFunc
	// stop ends the hook that closes the pipe when the request context ends.
	stop func() bool
	once sync.Once
}

func (b *body) Read(p []byte) (int, error) { return b.reader.Read(p) }

func (b *body) Close() error {
	b.once.Do(func() {
		if b.stop != nil {
			b.stop()
		}
		b.cancel()
		_ = b.reader.Close()
	})
	return nil
}

// responseWriter hands the handler's status and header to RoundTrip at the first
// WriteHeader, Write or Flush, and its body through the pipe.
type responseWriter struct {
	header http.Header
	pipe   *io.PipeWriter
	ready  chan struct{}

	// Set before ready is closed and read only after it.
	status int
	sent   http.Header
	err    error

	wroteHeader bool
}

func (w *responseWriter) Header() http.Header { return w.header }

func (w *responseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	// 1xx answers are informational; the handler sends its real status later.
	if status >= 100 && status < 200 {
		return
	}
	w.wroteHeader = true
	w.status = status
	w.sent = w.header.Clone()
	close(w.ready)
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.pipe.Write(p)
}

// Flush makes the status visible; the pipe has no buffer, so written bytes already are.
func (w *responseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
}

// abort ends the exchange with an error: RoundTrip returns it when the status was not
// sent yet, and the body reader gets it otherwise.
func (w *responseWriter) abort(err error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.err = err
		close(w.ready)
	}
	_ = w.pipe.CloseWithError(err)
}

// finish ends the body; a handler that wrote nothing answers 200 with an empty body.
func (w *responseWriter) finish() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	_ = w.pipe.Close()
}
