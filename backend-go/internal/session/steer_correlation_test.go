package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/transcript"
)

// The queue keeps each accepted message's own copy, its sanitized token and a FIFO sequence that
// legacy pushes take part in. A refused message (bad input, full, closed) takes no sequence; an
// invalid token never refuses a message; equal messages and equal tokens stay separate messages.
func TestSteerQueueCorrelation(t *testing.T) {
	queue := NewSteerQueue(9)
	long := strings.Repeat("x", transcript.ClientMessageIDMaxBytes)
	for _, refused := range []string{`42`, `[{"type":"message","role":"user","content":"x","__agent_meta":{}}]`} {
		if _, err := queue.PushMessage(json.RawMessage(refused), "c"); err == nil {
			t.Fatalf("%s was queued", refused)
		}
	}
	input := []byte(`"same text"`)
	type push struct {
		token, want string
		legacy      bool
	}
	pushes := []push{
		{token: "c", want: "c"},
		{token: long, want: long},
		{legacy: true},
		{token: "c", want: "c"}, // the same token and text again: another message
		{token: ""},
		{token: "tab\there"},
		{token: "caf\u00e9"},
		{token: long + "x"},
		{token: "\x7f"},
	}
	for index, push := range pushes {
		var (
			enqueued SteerEnqueued
			err      error
		)
		if push.legacy {
			enqueued.Pending, err = queue.Push(input)
			enqueued.Sequence = uint64(index + 1)
		} else {
			enqueued, err = queue.PushMessage(input, push.token)
		}
		if err != nil || enqueued.Pending != index+1 || enqueued.Sequence != uint64(index+1) {
			t.Fatalf("push %d = %+v, %v", index, enqueued, err)
		}
	}
	input[1] = 'X' // the caller reuses its buffer
	if enqueued, err := queue.PushMessage(json.RawMessage(`"over"`), "c"); !errors.Is(err, ErrSteerFull) || enqueued != (SteerEnqueued{Pending: 9}) {
		t.Fatalf("push over the limit = %+v, %v", enqueued, err)
	}
	taken := queue.drain()
	if len(taken) != len(pushes) {
		t.Fatalf("drain = %d messages", len(taken))
	}
	for index, message := range taken {
		if string(message.Input) != `"same text"` || message.ClientMessageID != pushes[index].want || message.Sequence != uint64(index+1) || message.WriteFailed {
			t.Errorf("message %d = %+v %q", index, message, message.Input)
		}
	}
	// The refused pushes took no sequence: the next message gets the one after the last accepted.
	if enqueued, err := queue.PushMessage(json.RawMessage(`"next"`), ""); err != nil || enqueued != (SteerEnqueued{Pending: 1, Sequence: 10}) {
		t.Fatalf("push after the drain = %+v, %v", enqueued, err)
	}
	queue.acknowledge()
	dropped := queue.CloseMessages()
	if len(dropped) != len(pushes) || dropped[0].Sequence != 2 || dropped[len(dropped)-1].Sequence != 10 {
		t.Fatalf("CloseMessages = %+v", dropped)
	}
	if _, err := queue.PushMessage(json.RawMessage(`"late"`), "c"); !errors.Is(err, ErrSteerClosed) {
		t.Fatalf("push after close = %v", err)
	}
	if queue.Close() != nil || queue.CloseMessages() != nil {
		t.Fatal("a closed queue returned messages twice")
	}
	var none *SteerQueue
	if enqueued, err := none.PushMessage(json.RawMessage(`"x"`), "c"); !errors.Is(err, ErrSteerClosed) || enqueued != (SteerEnqueued{}) || none.CloseMessages() != nil {
		t.Fatal("a nil queue must refuse and close")
	}
}

// At the last sequence a JSON number holds exactly the queue goes on taking messages, without a
// sequence: it never wraps or reuses one.
func TestSteerSequenceStopsAtTheLastExactJSONInteger(t *testing.T) {
	if MaxSteerSequence != 1<<53-1 || uint64(float64(MaxSteerSequence)) != MaxSteerSequence || float64(MaxSteerSequence+1) != float64(MaxSteerSequence+2) {
		t.Fatalf("MaxSteerSequence = %d is not the last exact JSON integer", MaxSteerSequence)
	}
	queue := NewSteerQueue(4)
	queue.sequence = MaxSteerSequence - 1
	for index, want := range []uint64{MaxSteerSequence, 0, 0} {
		if enqueued, err := queue.PushMessage(json.RawMessage(`"go on"`), "c"); err != nil || enqueued.Sequence != want || enqueued.Pending != index+1 {
			t.Fatalf("push %d = %+v, %v; want sequence %d", index, enqueued, err, want)
		}
	}
	if queue.sequence != MaxSteerSequence {
		t.Fatalf("sequence moved to %d", queue.sequence)
	}
}

// Pushes, drains with acknowledgements and a close running at once lose and duplicate nothing:
// every accepted message is either stored or dropped, once, and each sender's messages keep
// their order.
func TestSteerQueueConcurrentPushDrainClose(t *testing.T) {
	const senders, each = 4, 50
	queue := NewSteerQueue(senders * each)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		accepted = map[uint64]string{}
		halfway  = make(chan struct{})
		once     sync.Once
	)
	for sender := 0; sender < senders; sender++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := 0; index < each; index++ {
				token := fmt.Sprintf("s%d-%03d", sender, index)
				enqueued, err := queue.PushMessage(json.RawMessage(`"steer"`), token)
				if errors.Is(err, ErrSteerClosed) {
					return
				}
				if err != nil {
					t.Errorf("push: %v", err)
					return
				}
				mu.Lock()
				accepted[enqueued.Sequence] = token
				if len(accepted) == senders*each/2 {
					once.Do(func() { close(halfway) })
				}
				mu.Unlock()
			}
		}()
	}
	stored := map[uint64]string{}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for {
			batch := queue.drain()
			for _, message := range batch {
				stored[message.Sequence] = message.ClientMessageID
				queue.acknowledge()
			}
			if len(batch) == 0 {
				select {
				case <-halfway:
					return
				default:
				}
			}
		}
	}()
	<-halfway
	<-drained
	dropped := queue.CloseMessages()
	wg.Wait()
	for _, message := range dropped {
		if _, twice := stored[message.Sequence]; twice {
			t.Errorf("message %d was stored and dropped", message.Sequence)
		}
		stored[message.Sequence] = message.ClientMessageID
	}
	if len(stored) != len(accepted) {
		t.Fatalf("stored or dropped %d messages, accepted %d", len(stored), len(accepted))
	}
	last := map[string]string{}
	for sequence := uint64(1); sequence <= uint64(len(accepted)); sequence++ {
		token, ok := accepted[sequence]
		if !ok || stored[sequence] != token {
			t.Fatalf("sequence %d: accepted %q, got %q", sequence, token, stored[sequence])
		}
		sender := token[:2]
		if token <= last[sender] {
			t.Fatalf("sender %s: %s after %s", sender, token, last[sender])
		}
		last[sender] = token
	}
}

// steerLine is one transcript line with its byte offset.
type steerLine struct {
	offset int64
	text   string
}

func steerTranscript(t *testing.T, path string) []steerLine {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lines []steerLine
	offset := int64(0)
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		if len(line) > 0 {
			lines = append(lines, steerLine{offset: offset, text: string(line)})
		}
		offset += int64(len(line))
	}
	return lines
}

func steerStore(t *testing.T) (*transcript.TurnStore, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	journal, err := transcript.NewJournal(path, transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

// Each stored steering message is reported once, after its append, with its token, sequence and
// the append's own result (the message row of its last visible user record), whatever metadata
// the run writes; the legacy OnSteer and OnSteerStored each run once per message without a second
// append and do not share item memory.
func TestSteerStoredReportsTheAppendOfEachMessage(t *testing.T) {
	all := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true}
	for name, metadata := range map[string]*transcript.MetadataPreferences{
		"legacy":  nil,
		"all off": {},
		"ui cap":  {UIHints: true, MaxBytes: 64},
		"all on":  &all,
	} {
		store, path := steerStore(t)
		queue := NewSteerQueue(8)
		messages := []struct{ input, token string }{
			{`"one"`, "c1"},
			{`[{"type":"message","role":"user","content":[{"type":"input_text","text":"two a"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"two b"}]}]`, "c2"},
			{`[{"type":"message","role":"developer","content":[{"type":"input_text","text":"hidden note"}]}]`, ""},
			{`"one"`, "c1"},
		}
		streamer := &pushingStreamer{scriptedStreamer: scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("first", 1), finalAnswerRound("second", 1)}}}
		streamer.before = func(index int) {
			if index != 0 {
				return
			}
			for _, message := range messages {
				if _, err := queue.PushMessage(json.RawMessage(message.input), message.token); err != nil {
					t.Errorf("push: %v", err)
				}
			}
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		var (
			legacy [][]byte
			stored []SteerStored
		)
		result, err := runner.Run(context.Background(), json.RawMessage(`"fix the bug"`), RunOptions{
			TurnID:          "run-7",
			ClientMessageID: "c-init",
			Metadata:        metadata,
			Steer:           queue,
			OnSteer: func(items [][]byte) {
				legacy = append(legacy, items...) // kept, not copied
				items[0][len(items[0])-1] = '!'   // and changed after OnSteerStored's copy was taken
			},
			OnSteerStored: func(message SteerStored) {
				stored = append(stored, message)
				if !bytes.HasSuffix(message.Items[0], []byte("}")) {
					t.Errorf("%s: OnSteerStored got OnSteer's change: %s", name, message.Items[0])
				}
				message.Items[0][0] = 'X' // a callback that changes its items changes only its copy
			},
			OnSteerDropped:         func([]json.RawMessage) { t.Errorf("%s: a message was dropped", name) },
			OnSteerDroppedMessages: func([]SteerMessage) { t.Errorf("%s: a message was dropped", name) },
		})
		if err != nil || result.TurnID != "run-7" {
			t.Fatalf("%s: Run() = %q, %v", name, result.TurnID, err)
		}
		lines := steerTranscript(t, path)
		rowOf := func(text string) (int64, transcript.RecordMeta) {
			for _, line := range lines {
				if strings.Contains(line.text, text) {
					return line.offset, transcript.ReadMeta([]byte(line.text))
				}
			}
			t.Fatalf("%s: no record with %s", name, text)
			return 0, transcript.RecordMeta{}
		}
		if len(stored) != len(messages) || len(legacy) != 5 {
			t.Fatalf("%s: OnSteerStored %d times, OnSteer items %d", name, len(stored), len(legacy))
		}
		for _, item := range legacy {
			if !bytes.HasPrefix(item, []byte("{")) {
				t.Errorf("%s: OnSteer's items were changed through OnSteerStored's: %s", name, item)
			}
		}
		// "one" was sent twice: two records, one per message, and no second append of either.
		var oneOffsets []int64
		for _, line := range lines {
			if strings.Contains(line.text, `"text":"one"`) {
				oneOffsets = append(oneOffsets, line.offset)
			}
		}
		if len(oneOffsets) != 2 {
			t.Fatalf("%s: %d records of \"one\", want 2", name, len(oneOffsets))
		}
		twoB, twoMeta := rowOf(`"two b"`)
		want := []transcript.InputAppendResult{
			{MessageOffset: oneOffsets[0], HasMessage: true},
			{MessageOffset: twoB, HasMessage: true},
			{},
			{MessageOffset: oneOffsets[1], HasMessage: true},
		}
		for index, message := range stored {
			if message.Sequence != uint64(index+1) || message.ClientMessageID != messages[index].token || message.Result != want[index] {
				t.Errorf("%s: stored %d = seq %d token %q result %+v, want %+v", name, index, message.Sequence, message.ClientMessageID, message.Result, want[index])
			}
		}
		// The steering record has its own token when the UI hints are on and fit.
		_, initMeta := rowOf(`"fix the bug"`)
		switch name {
		case "all on":
			if twoMeta.UI == nil || *twoMeta.UI != (transcript.UIMeta{TurnID: "run-7", ClientMessageID: "c2", Kind: transcript.MetaKindSteer}) || twoMeta.Settings != nil {
				t.Errorf("%s: steering meta %+v", name, twoMeta)
			}
			if initMeta.UI == nil || *initMeta.UI != (transcript.UIMeta{TurnID: "run-7", ClientMessageID: "c-init", Kind: transcript.MetaKindUser}) {
				t.Errorf("%s: initiating ui %+v", name, initMeta.UI)
			}
		case "legacy", "all off":
			if twoMeta.UI != nil || initMeta.UI != nil {
				t.Errorf("%s: ui written: %+v %+v", name, twoMeta.UI, initMeta.UI)
			}
		}
		if strings.Contains(strings.Join(streamer.requests, ""), "__agent_") {
			t.Errorf("%s: a request carries a JAD-only field", name)
		}
	}
}

// A steering message whose append fails stops the run at it: the messages stored before it are
// reported stored once, it and the rest of its batch are reported dropped (it as a failed write),
// with a message that arrived meanwhile, each once, in arrival order; nothing after the failure
// is stored, reported stored, or retried.
func TestSteerWriteFailureDropsTheRestOfTheBatch(t *testing.T) {
	for _, structured := range []bool{true, false} {
		store, path := steerStore(t)
		queue := NewSteerQueue(8)
		streamer := &pushingStreamer{scriptedStreamer: scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("first", 1), finalAnswerRound("second", 1)}}}
		streamer.before = func(index int) {
			if index != 0 {
				return
			}
			for index, text := range []string{"first ok", "second fails", "third detached"} {
				if _, err := queue.PushMessage(json.RawMessage(`"`+text+`"`), fmt.Sprintf("c%d", index+1)); err != nil {
					t.Errorf("push: %v", err)
				}
			}
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		var (
			stored    []SteerStored
			legacy    int
			raw       [][]json.RawMessage
			messages  [][]SteerMessage
			blockTurn *transcript.ResponseTurn
		)
		options := RunOptions{
			Metadata: &transcript.MetadataPreferences{UIHints: true},
			Steer:    queue,
			OnSteer:  func([][]byte) { legacy++ },
			OnSteerStored: func(message SteerStored) {
				stored = append(stored, message)
				// The store refuses the next append (a response turn is open), and one more
				// message arrives while the run stores the batch.
				if blockTurn, err = store.BeginTurn("blocker"); err != nil {
					t.Errorf("BeginTurn: %v", err)
				}
				if _, err := queue.PushMessage(json.RawMessage(`"fourth pending"`), "c4"); err != nil {
					t.Errorf("push: %v", err)
				}
			},
			OnSteerDropped: func(inputs []json.RawMessage) { raw = append(raw, inputs) },
		}
		if structured {
			options.OnSteerDroppedMessages = func(dropped []SteerMessage) { messages = append(messages, dropped) }
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"fix the bug"`), options)
		if err == nil || !strings.Contains(err.Error(), "persist a steering message") {
			t.Fatalf("Run() error = %v, want the append's", err)
		}
		if blockTurn == nil || len(stored) != 1 || legacy != 1 || stored[0].Sequence != 1 || stored[0].ClientMessageID != "c1" || !stored[0].Result.HasMessage {
			t.Fatalf("stored %+v, OnSteer %d", stored, legacy)
		}
		wantInputs := []string{`"second fails"`, `"third detached"`, `"fourth pending"`}
		if len(raw) != 1 || len(raw[0]) != 3 {
			t.Fatalf("OnSteerDropped = %q", raw)
		}
		for index, input := range raw[0] {
			if string(input) != wantInputs[index] {
				t.Errorf("dropped input %d = %s", index, input)
			}
		}
		if structured {
			want := []SteerMessage{
				{Input: json.RawMessage(wantInputs[0]), ClientMessageID: "c2", Sequence: 2, WriteFailed: true},
				{Input: json.RawMessage(wantInputs[1]), ClientMessageID: "c3", Sequence: 3},
				{Input: json.RawMessage(wantInputs[2]), ClientMessageID: "c4", Sequence: 4},
			}
			if len(messages) != 1 || len(messages[0]) != len(want) {
				t.Fatalf("OnSteerDroppedMessages = %+v", messages)
			}
			for index, message := range messages[0] {
				if string(message.Input) != string(want[index].Input) || message.ClientMessageID != want[index].ClientMessageID || message.Sequence != want[index].Sequence || message.WriteFailed != want[index].WriteFailed {
					t.Errorf("dropped %d = %+v, want %+v", index, message, want[index])
				}
			}
			raw[0][0][1] = 'X' // the legacy callback's inputs are its own copy
			if string(messages[0][0].Input) != wantInputs[0] {
				t.Errorf("the two drop reports share memory: %s", messages[0][0].Input)
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "first ok") || strings.Contains(string(data), "third detached") || strings.Contains(string(data), "fourth pending") {
			t.Fatalf("transcript:\n%s", data)
		}
		if queue.CloseMessages() != nil {
			t.Fatal("the queue still holds messages after the run")
		}
	}
}

// A message accepted while a round fails at the provider, or before a cancelled run's next round,
// is reported dropped with its token and sequence, never as a failed write.
func TestSteerMessageOfAFailedOrCancelledRunIsReportedWithItsCorrelation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		store, _ := steerStore(t)
		queue := NewSteerQueue(4)
		ctx, cancel := context.WithCancel(context.Background())
		streamer := &pushingStreamer{scriptedStreamer: scriptedStreamer{rounds: [][]responses.Event{finalAnswerRound("first", 1)}}}
		if !cancelled {
			streamer.errs = []error{errors.New("500 server error")}
		}
		streamer.before = func(int) {
			if _, err := queue.PushMessage(json.RawMessage(`"also check the tests"`), "c-late"); err != nil {
				t.Errorf("push: %v", err)
			}
			if cancelled {
				cancel()
			}
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		var dropped []SteerMessage
		var raw []json.RawMessage
		_, err = runner.Run(ctx, json.RawMessage(`"fix the bug"`), RunOptions{
			Steer:                  queue,
			OnSteerStored:          func(SteerStored) { t.Error("a message was reported stored") },
			OnSteerDropped:         func(inputs []json.RawMessage) { raw = append(raw, inputs...) },
			OnSteerDroppedMessages: func(messages []SteerMessage) { dropped = append(dropped, messages...) },
		})
		cancel()
		if err == nil {
			t.Fatalf("cancelled=%v: Run() succeeded", cancelled)
		}
		if len(dropped) != 1 || dropped[0].ClientMessageID != "c-late" || dropped[0].Sequence != 1 || dropped[0].WriteFailed || len(raw) != 1 || string(raw[0]) != `"also check the tests"` {
			t.Fatalf("cancelled=%v: dropped %+v, raw %q", cancelled, dropped, raw)
		}
	}
}
