package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"jad/backend-go/internal/transcript"
)

// ErrSteerClosed is returned by SteerQueue.Push once the run has finished taking messages.
var ErrSteerClosed = errors.New("the run is no longer taking messages")

// ErrSteerFull is returned by SteerQueue.Push when the queue holds its limit.
var ErrSteerFull = errors.New("the run already holds the most queued messages")

// MaxSteerSequence is the largest enqueue sequence a SteerQueue issues: the largest integer a
// JSON number holds exactly (2^53-1), so a client that reads it as a double reads the same value.
// A queue that issued it keeps taking messages and gives the later ones no sequence (0); a
// sequence is never wrapped or reused.
const MaxSteerSequence uint64 = 1<<53 - 1

// SteerMessage is one accepted steering message: its input as sent (a copy the queue owns), the
// sender's correlation token (empty when it gave none or an invalid one) and its enqueue
// sequence (0 when the queue had none left). The sequence orders the messages of one run in
// arrival order; it is a run-local hint, never stored, and never a key for deduplication,
// authorization or replay: two equal messages, or two with the same token, are two messages.
type SteerMessage struct {
	Input           json.RawMessage
	ClientMessageID string
	Sequence        uint64
	// WriteFailed, on a dropped message, says the run tried to store it and the write failed. The
	// failed write may have left part of it in the transcript: the drop says it was not
	// stored as a whole, not that nothing of it was written.
	WriteFailed bool
}

// SteerEnqueued is what SteerQueue.PushMessage accepted: how many messages wait now and the
// sequence of the new one (0 when the queue had none left).
type SteerEnqueued struct {
	Pending  int
	Sequence uint64
}

// SteerStored tells RunOptions.OnSteerStored about one steering message the run stored: the
// token and sequence it was accepted with, the result of its append (which message row it is),
// and its items as stored. It is sent only after the append succeeded, whatever metadata the
// run writes.
type SteerStored struct {
	ClientMessageID string
	Sequence        uint64
	Result          transcript.InputAppendResult
	Items           [][]byte
}

// SteerQueue holds the user messages sent to a run while it works. The run stores them
// as user input before its next provider round, so the model sees them without the run
// stopping; a message that arrives as the run would end makes it go one more round. It is
// safe for concurrent use: the HTTP route pushes, the run's goroutine drains.
//
// A message the run took (drain) stays in flight until its append succeeded (acknowledge), so a
// run that fails while storing a batch reports the failed message and the rest of the batch as
// dropped, with the ones still waiting. Both lists hold at most limit messages. The messages in
// flight belong to the run's goroutine: the run closes the queue when it returns, and another
// caller closes it only after Run returned.
type SteerQueue struct {
	mu       sync.Mutex
	pending  []SteerMessage
	inFlight []SteerMessage
	limit    int
	closed   bool
	// sequence is the last enqueue sequence issued.
	sequence uint64
}

// NewSteerQueue returns a queue that holds at most limit messages; a limit below one
// refuses every message.
func NewSteerQueue(limit int) *SteerQueue {
	return &SteerQueue{limit: limit}
}

// Push queues one run input (the shapes POST /run takes: a string or a list of items). It
// is normalized and validated here, so a bad message is refused to its sender and never
// reaches the run. It returns how many messages wait now.
func (q *SteerQueue) Push(input json.RawMessage) (int, error) {
	enqueued, err := q.PushMessage(input, "")
	return enqueued.Pending, err
}

// PushMessage is Push with the sender's correlation token. A token that is not a valid client
// message ID (transcript.ValidClientMessageID) is dropped silently: it never refuses the
// message. It also returns the message's enqueue sequence.
func (q *SteerQueue) PushMessage(input json.RawMessage, clientMessageID string) (SteerEnqueued, error) {
	if q == nil {
		return SteerEnqueued{}, ErrSteerClosed
	}
	items, err := NormalizeInput(input)
	if err != nil {
		return SteerEnqueued{}, err
	}
	for index, item := range items {
		if err := transcript.ValidateInputItem(index, item); err != nil {
			return SteerEnqueued{}, err
		}
	}
	if !transcript.ValidClientMessageID(clientMessageID) {
		clientMessageID = ""
	}
	message := SteerMessage{Input: append(json.RawMessage(nil), input...), ClientMessageID: clientMessageID}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return SteerEnqueued{}, ErrSteerClosed
	}
	if len(q.pending) >= q.limit {
		return SteerEnqueued{Pending: len(q.pending)}, ErrSteerFull
	}
	if q.sequence < MaxSteerSequence {
		q.sequence++
		message.Sequence = q.sequence
	}
	q.pending = append(q.pending, message)
	return SteerEnqueued{Pending: len(q.pending), Sequence: message.Sequence}, nil
}

// drain returns the queued messages and empties the queue. They stay in flight until
// acknowledge says each was stored.
func (q *SteerQueue) drain() []SteerMessage {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := q.pending
	q.pending = nil
	q.inFlight = append(q.inFlight, pending...)
	return pending
}

// acknowledge says the oldest message in flight was stored.
func (q *SteerQueue) acknowledge() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.inFlight) == 0 {
		return
	}
	q.inFlight[0] = SteerMessage{}
	q.inFlight = q.inFlight[1:]
	if len(q.inFlight) == 0 {
		q.inFlight = nil
	}
}

// writeFailed marks the oldest message in flight as one whose write failed.
func (q *SteerQueue) writeFailed() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.inFlight) > 0 {
		q.inFlight[0].WriteFailed = true
	}
}

// hasPending reports whether a message waits.
func (q *SteerQueue) hasPending() bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending) > 0
}

// closeIfEmpty closes the queue and reports true when nothing waits; with a message
// waiting it stays open and reports false, so the run goes on to take it.
func (q *SteerQueue) closeIfEmpty() bool {
	if q == nil {
		return true
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) > 0 {
		return false
	}
	q.closed = true
	return true
}

// Close stops taking messages and returns those still waiting (a run that failed or was
// stopped never stored them).
func (q *SteerQueue) Close() []json.RawMessage {
	messages := q.CloseMessages()
	if len(messages) == 0 {
		return nil
	}
	inputs := make([]json.RawMessage, len(messages))
	for index, message := range messages {
		inputs[index] = message.Input
	}
	return inputs
}

// CloseMessages is Close with each message's token and sequence: the messages the run took but
// did not store (in flight), then those still waiting, in arrival order.
func (q *SteerQueue) CloseMessages() []SteerMessage {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	var dropped []SteerMessage
	if len(q.inFlight)+len(q.pending) > 0 {
		dropped = make([]SteerMessage, 0, len(q.inFlight)+len(q.pending))
		dropped = append(append(dropped, q.inFlight...), q.pending...)
	}
	q.inFlight, q.pending = nil, nil
	return dropped
}

// storeSteerMessages appends the queued messages as user input, in arrival order, and
// tells OnSteer and OnSteerStored about each once its append succeeded. They are stored as
// steering input (transcript.SessionInputSteerField), so compaction keeps them in the run's
// turn, each with the UI hint of a steering message of the run (options.TurnID is the run's
// resolved ID) and its own token. A failure stops at the message it happened at: that message
// and the rest of the batch stay in flight and are reported dropped when the run closes the
// queue, never retried.
func (r *Runner) storeSteerMessages(options RunOptions) error {
	for _, message := range options.Steer.drain() {
		items, err := NormalizeInput(message.Input)
		if err != nil {
			return fmt.Errorf("normalize a steering message: %w", err)
		}
		for index, item := range items {
			items[index], _ = options.ImageStore.Externalize(item)
		}
		ui := &transcript.UIMeta{TurnID: options.TurnID, ClientMessageID: message.ClientMessageID, Kind: transcript.MetaKindSteer}
		result, err := r.appendContinuation(options, ui, items...)
		if err != nil {
			options.Steer.writeFailed()
			return fmt.Errorf("persist a steering message: %w", err)
		}
		options.Steer.acknowledge()
		stored := SteerStored{ClientMessageID: message.ClientMessageID, Sequence: message.Sequence, Result: result, Items: items}
		if options.OnSteer != nil && options.OnSteerStored != nil {
			stored.Items = cloneItems(items) // copied before OnSteer can keep or change its slices
		}
		if options.OnSteer != nil {
			options.OnSteer(items)
		}
		if options.OnSteerStored != nil {
			options.OnSteerStored(stored)
		}
	}
	return nil
}

// reportDroppedSteer tells OnSteerDropped and OnSteerDroppedMessages about the accepted
// steering messages the run did not store. Each gets its own copy when both are set.
func reportDroppedSteer(options RunOptions, dropped []SteerMessage) {
	if len(dropped) == 0 {
		return
	}
	if options.OnSteerDropped != nil {
		inputs := make([]json.RawMessage, len(dropped))
		for index, message := range dropped {
			inputs[index] = message.Input
			if options.OnSteerDroppedMessages != nil {
				inputs[index] = append(json.RawMessage(nil), message.Input...)
			}
		}
		options.OnSteerDropped(inputs)
	}
	if options.OnSteerDroppedMessages != nil {
		options.OnSteerDroppedMessages(dropped)
	}
}

func cloneItems(items [][]byte) [][]byte {
	cloned := make([][]byte, len(items))
	for index, item := range items {
		cloned[index] = append([]byte(nil), item...)
	}
	return cloned
}
