package geminiadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// streamOutcome is how an interaction stream ended, for the handler.
//
// Committed is set once the response headers were committed (status 200, an event
// stream), even when writing the body then failed (see Err): the stream has ended with one
// terminal event or cannot be written to. While it is false nothing was written, and the
// handler still answers Failure as it chooses: as an HTTP error response, or as a stream
// with writeFailure.
type streamOutcome struct {
	Committed bool
	// Failure is why the response failed; nil when it ended completed or incomplete.
	Failure *ResponseError
	// Err is the write, flush or cancellation error that stopped the stream; nothing more
	// can be written then.
	Err error
}

// streamDriver turns the server-sent events of one CreateModelInteraction stream into a
// Responses stream: it reads the interaction lifecycle (interaction.created,
// interaction.status_update, step events, interaction.completed, error), passes the step
// events to streamItems and ends the stream with exactly one terminal event and [DONE].
//
// interaction.created must come first (an error event may come instead): it gives the
// interaction id every later event must name and the response id. The Responses stream
// starts (response.created, response.in_progress) with the first output event or the
// terminal event, so a failure that comes before any output leaves the handler free to
// answer with an error status. Only interaction.completed ends an interaction: a status
// update never does, whatever its status, and the end of the upstream stream or its
// [DONE] before it is a failure.
type streamDriver struct {
	request *Request
	config  *Config
	now     func() time.Time
	out     *sseWriter

	// response is the response skeleton, set by interaction.created; items assembles the
	// output from then on.
	response *Response
	items    *streamItems
	// interactionID is the id every event of the stream must name.
	interactionID string
	// usage is the latest cumulative usage reported; nil while none was.
	usage *Usage
	// started is set once response.created was sent, ended once a terminal event was.
	started bool
	ended   bool
}

func newStreamDriver(request *Request, config *Config, w http.ResponseWriter, now func() time.Time) *streamDriver {
	return &streamDriver{request: request, config: config, now: now, out: newSSEWriter(w)}
}

// Stream failure codes the adapter itself sets. The messages never repeat upstream values
// beyond the provider's bounded diagnostics (see interactionFailure).
const (
	codeInvalidStream    = "upstream_invalid_stream"
	codeEventTooLarge    = "upstream_event_too_large"
	codeStreamTooLarge   = "upstream_response_too_large"
	codeStreamEnded      = "upstream_stream_ended"
	codeReadFailed       = "upstream_read_failed"
	codeUpstreamTimeout  = "upstream_timeout"
	codeRequestCancelled = "request_cancelled"
	codeUpstreamError    = "upstream_error"
	codeContextOverflow  = "context_length_exceeded"
)

// run reads the upstream stream body until the interaction ends, a failure, or a write
// error. It stops reading at the terminal event and never waits for what follows it; the
// caller closes body and owns ctx. ctx is checked before every read and when a read
// returns, before what it returned: a cancellation or deadline then wins over an end of
// stream or read error that came with it. run does not interrupt a read that blocks; the
// caller binds the upstream request to ctx for that.
func (d *streamDriver) run(ctx context.Context, body io.Reader) streamOutcome {
	reader := newSSEReader(body, d.config.MaxEventBytes, d.config.MaxResponseBytes)
	for {
		if ctx.Err() != nil {
			return d.contextEnded(ctx)
		}
		data, err := reader.next()
		if ctx.Err() != nil {
			return d.contextEnded(ctx)
		}
		if err != nil {
			return d.readFailed(err)
		}
		if data == "[DONE]" {
			return d.fail(&ResponseError{Code: codeStreamEnded, Message: "the upstream stream ended before interaction.completed"})
		}
		done, failure := d.handle([]byte(data))
		if d.out.err != nil {
			return d.outcome(nil, d.out.err)
		}
		if failure != nil {
			return d.fail(failure)
		}
		if done {
			return d.outcome(nil, nil)
		}
	}
}

func (d *streamDriver) outcome(failure *ResponseError, err error) streamOutcome {
	return streamOutcome{Committed: d.out.begun, Failure: failure, Err: err}
}

// contextEnded ends the stream once ctx is done. When it ended by request_timeout_ms (see
// requestTimedOut) that is a timeout failure, sent while the caller still reads. Any other
// end is the caller's, its cancellation or its own deadline: nobody reads the stream, so
// nothing more is written and ctx's error is Err.
func (d *streamDriver) contextEnded(ctx context.Context) streamOutcome {
	if requestTimedOut(ctx) {
		return d.fail(requestTimeoutFailure(d.config))
	}
	return d.outcome(&ResponseError{Code: codeRequestCancelled, Message: "the request was cancelled"}, ctx.Err())
}

// readFailed ends the stream after the upstream body could not be read further.
func (d *streamDriver) readFailed(err error) streamOutcome {
	switch {
	case errors.Is(err, io.EOF):
		return d.fail(&ResponseError{Code: codeStreamEnded, Message: "the upstream stream ended before interaction.completed"})
	case errors.Is(err, errFrameTooLarge):
		return d.fail(&ResponseError{Code: codeEventTooLarge,
			Message: fmt.Sprintf("an upstream event is larger than max_event_bytes (%d)", d.config.MaxEventBytes)})
	case errors.Is(err, errStreamTooLarge):
		return d.fail(&ResponseError{Code: codeStreamTooLarge,
			Message: fmt.Sprintf("the upstream stream is larger than max_response_bytes (%d)", d.config.MaxResponseBytes)})
	case isTimeout(err):
		// A transport timeout, such as the injected client's, with ctx still live.
		return d.fail(transportTimeoutFailure())
	}
	return d.fail(&ResponseError{Code: codeReadFailed, Message: "reading the upstream stream failed"})
}

// fail ends the response with failure: as response.failed when the stream has started,
// else by returning it unwritten for the handler.
func (d *streamDriver) fail(failure *ResponseError) streamOutcome {
	if !d.started {
		return d.outcome(failure, nil)
	}
	return d.outcome(failure, d.writeFailure(failure))
}

// writeFailure sends response.failed with failure, the latest usage and no output (a
// failed response has no usable output), then [DONE]. The handler may call it for a
// failure run returned unwritten; a stream that already ended gets no second terminal.
func (d *streamDriver) writeFailure(failure *ResponseError) error {
	response := d.skeleton()
	response.Status, response.Error, response.Usage = statusFailed, failure, d.usage
	return d.end("response.failed", &response)
}

// end sends the one terminal event of the stream, then [DONE].
func (d *streamDriver) end(kind string, response *Response) error {
	if d.ended {
		return errors.New("the response stream has already ended")
	}
	d.ended = true
	if err := d.emit(kind, map[string]any{"response": response}); err != nil {
		return err
	}
	return d.out.done()
}

// skeleton is a copy of the response skeleton; before interaction.created it has a
// local id, since no interaction id is known.
func (d *streamDriver) skeleton() Response {
	if d.response == nil {
		return Response{ID: "resp_gemini_unknown", Object: "response", CreatedAt: d.now().Unix(),
			Model: d.request.Model, Output: []OutputItem{}}
	}
	response := *d.response
	response.Output = []OutputItem{}
	return response
}

// emit sends one event, starting the Responses stream first (response.created and
// response.in_progress). It is also the sink of the items.
func (d *streamDriver) emit(kind string, fields map[string]any) error {
	if !d.started {
		d.started = true
		skeleton := d.skeleton()
		skeleton.Status = "in_progress"
		if err := d.out.event("response.created", map[string]any{"response": skeleton}); err != nil {
			return err
		}
		if err := d.out.event("response.in_progress", map[string]any{"response": skeleton}); err != nil {
			return err
		}
	}
	return d.out.event(kind, fields)
}

// handle reads one upstream event. done is set once the terminal event was written;
// failure is a failure of the interaction or of its stream. A write error is d.out.err.
func (d *streamDriver) handle(data []byte) (done bool, failure *ResponseError) {
	fields, err := decodeObject(bytes.TrimSpace(data))
	if err != nil {
		return false, invalidStream(badOutput("an upstream event is not a valid JSON object without duplicate fields"))
	}
	kind, err := stringField(fields, "event_type")
	if err != nil || kind == "" {
		return false, invalidStream(badOutput("an upstream event has no event_type"))
	}
	if kind != "interaction.created" && kind != "error" && d.response == nil {
		return false, invalidStream(badOutput("an upstream event came before interaction.created"))
	}
	switch kind {
	case "interaction.created":
		err = d.created(fields)
	case "interaction.status_update":
		err = d.statusUpdate(fields)
	case "step.start":
		err = d.items.start(fields)
	case "step.delta":
		if err = d.items.delta(fields); err == nil {
			err = d.deltaUsage(fields)
		}
	case "step.stop":
		if err = d.items.stop(fields); err == nil {
			err = d.observeUsage("step.stop usage", fields["usage"])
		}
	case "interaction.completed":
		return d.completed(fields)
	case "error":
		return false, d.providerError(fields)
	default:
		err = badOutput("an upstream event type is not supported")
	}
	if err != nil {
		return false, d.streamFailure(err)
	}
	return false, nil
}

// streamFailure is the failure for an error of the stream: nil for a write error, which
// is d.out.err and ends the stream without a failure event; an invalid stream otherwise.
func (d *streamDriver) streamFailure(err error) *ResponseError {
	var output *OutputError
	switch {
	case errors.As(err, &output):
		return invalidStream(output)
	case d.out.err != nil:
		return nil
	}
	return &ResponseError{Code: codeInvalidStream, Message: "the upstream stream cannot be translated"}
}

func invalidStream(err *OutputError) *ResponseError {
	return &ResponseError{Code: codeInvalidStream, Message: "the upstream stream cannot be translated: " + err.Message}
}

// created reads interaction.created: the interaction id, the response skeleton and the
// first usage snapshot. A second one is refused.
func (d *streamDriver) created(fields map[string]json.RawMessage) error {
	if d.response != nil {
		return badOutput("interaction.created came twice")
	}
	if isAbsent(fields["interaction"]) {
		return badOutput("interaction.created has no interaction")
	}
	interaction, err := decodeInteraction(fields["interaction"])
	if err != nil {
		return err
	}
	if interaction.ID == "" {
		return badOutput("interaction.created has no interaction id")
	}
	if interaction.Status == "" {
		return badOutput("interaction.created has no interaction status")
	}
	if err := d.observeUsage("interaction.created usage", interaction.Usage); err != nil {
		return err
	}
	d.interactionID = interaction.ID
	d.response = newResponse(interaction, d.request.Model, d.now())
	d.items = newStreamItems(d.request, d.response.ID, d.emit)
	return nil
}

// statusUpdate reads interaction.status_update: its id must be the interaction's, and its
// usage is a new snapshot. Its status ends nothing.
func (d *streamDriver) statusUpdate(fields map[string]json.RawMessage) error {
	id, err := stringField(fields, "interaction_id")
	if err != nil || id != d.interactionID {
		return badOutput("interaction.status_update names another interaction")
	}
	if status, err := stringField(fields, "status"); err != nil || status == "" {
		return badOutput("interaction.status_update has no status")
	}
	return d.observeUsage("interaction.status_update usage", fields["usage"])
}

// deltaUsage reads the cumulative usage a step.delta may carry in metadata.total_usage.
func (d *streamDriver) deltaUsage(fields map[string]json.RawMessage) error {
	if isAbsent(fields["metadata"]) {
		return nil
	}
	metadata, err := decodeObject(bytes.TrimSpace(fields["metadata"]))
	if err != nil {
		return badOutput("step.delta metadata is not a valid object")
	}
	return d.observeUsage("step.delta total_usage", metadata["total_usage"])
}

// observeUsage keeps a usage snapshot when it reports a count. Snapshots are cumulative,
// so the latest replaces the one before and none is added up; one without counts leaves
// the known usage as it is. A step's own step_usage is never read.
func (d *streamDriver) observeUsage(name string, raw json.RawMessage) error {
	usage, err := convertUsage(raw)
	if err != nil {
		var output *OutputError
		if errors.As(err, &output) {
			return badOutput("%s: %s", name, output.Message)
		}
		return err
	}
	if usage != nil {
		d.usage = usage
	}
	return nil
}

// providerError is the failure of an error event: an input-too-long error (see
// isInputTooLong) is context_length_exceeded, any other upstream_error; both keep a
// bounded excerpt of the provider's code and message.
func (d *streamDriver) providerError(fields map[string]json.RawMessage) *ResponseError {
	detail, err := decodeObject(bytes.TrimSpace(fields["error"]))
	if err != nil {
		return invalidStream(badOutput("error event has no error object"))
	}
	code, codeErr := stringField(detail, "code")
	message, messageErr := stringField(detail, "message")
	if codeErr != nil || messageErr != nil {
		return invalidStream(badOutput("error event has no string code and message"))
	}
	diagnostics := []InteractionError{{Code: code, Message: message}}
	if isInputTooLong(diagnostics) {
		return interactionFailure(codeContextOverflow, inputTooLongMessage, diagnostics, d.request.apiKey)
	}
	return interactionFailure(codeUpstreamError, "Gemini stream reported an error", diagnostics, d.request.apiKey)
}

// completed reads interaction.completed and ends the response by the interaction's own
// status, as ConvertInteraction does: a failure status fails it; completed,
// requires_action and incomplete finish the output. The final steps, when the event has
// them, must agree with the output streamed and may add the items it lacks; without them
// the streamed output is the output.
func (d *streamDriver) completed(fields map[string]json.RawMessage) (done bool, failure *ResponseError) {
	if isAbsent(fields["interaction"]) {
		return false, invalidStream(badOutput("interaction.completed has no interaction"))
	}
	interaction, err := decodeInteraction(fields["interaction"])
	if err != nil {
		return false, d.streamFailure(err)
	}
	if interaction.ID != d.interactionID {
		return false, invalidStream(badOutput("interaction.completed names another interaction"))
	}
	if err := d.observeUsage("interaction.completed usage", interaction.Usage); err != nil {
		return false, d.streamFailure(err)
	}
	if failure, final := failureFor(interaction.Status, interaction.Errors, d.request.apiKey); failure != nil {
		return false, failure
	} else if !final {
		return false, invalidStream(badOutput("interaction.completed has a status that is not a final status"))
	}
	if interaction.StepsInvalid {
		// Only a missing steps field leaves the output to what was streamed.
		return false, invalidStream(badOutput("interaction.completed has steps that are not a list"))
	}
	var allow func([]OutputItem) error
	if interaction.Status == interactionCompleted || interaction.Status == interactionRequiresAction {
		// These are the statuses whose calls run; one call the request did not offer makes
		// the whole reply unusable.
		allow = func(items []OutputItem) error { return checkCalls(items, d.request.AllowedFunctions) }
	}
	items, calls, err := d.items.complete(interaction.Steps, allow)
	if err != nil {
		return false, d.streamFailure(err)
	}
	response := d.skeleton()
	response.Usage = d.usage
	finishResponse(&response, interaction.Status, items, calls)
	if response.Status == statusFailed {
		return false, response.Error
	}
	kind := "response.completed"
	if response.Status == statusIncomplete {
		kind = "response.incomplete"
	}
	return d.end(kind, &response) == nil, nil
}
