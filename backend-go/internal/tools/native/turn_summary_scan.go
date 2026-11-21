package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// summaryTurn is one turn of a transcript: the user message that started it and the assistant
// message that ended it. assistant is empty while the turn has no final assistant message.
type summaryTurn struct {
	// number counts the turns of the file from 1, the incomplete ones included.
	number    int
	user      string
	assistant string
	// runID and startedAt name the sub-agent run a turn came from; empty in profile mode.
	runID     string
	startedAt time.Time
}

// turnRecord is the part of a transcript record the turn scanner reads.
type turnRecord struct {
	Type       string          `json:"type"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Steer      json.RawMessage `json:"__agent_session_input_steer"`
	BatchID    string          `json:"__agent_session_input_batch_id"`
	BatchIndex *int64          `json:"__agent_session_input_batch_index"`
	Response   *struct {
		Status string            `json:"status"`
		Output []json.RawMessage `json:"output"`
	} `json:"response"`
}

// turnScanner splits transcript records into turns and finds the final assistant message of each,
// by the rules compaction applies: a user message starts a turn unless it is a steering message or
// continues the batch of the turn before it, and a response that calls a tool, or a tool call or
// result record, takes the final answer back until a later response gives one.
type turnScanner struct {
	emit    func(summaryTurn)
	number  int
	active  bool
	current summaryTurn
	batchID string
}

func newTurnScanner(emit func(summaryTurn)) *turnScanner {
	return &turnScanner{emit: emit}
}

// record feeds one transcript line. A line that is not a JSON object of the expected shape is
// skipped: a summary reader is read-only and must not fail on a damaged record.
func (s *turnScanner) record(line []byte) {
	var record turnRecord
	if json.Unmarshal(line, &record) != nil {
		return
	}
	switch {
	case record.Role == "user" && (record.Type == "" || record.Type == "message"):
		s.user(record)
	case record.Type == "response.completed":
		s.response(record)
	case record.Type == "function_call" || record.Type == "function_call_output":
		if s.active {
			s.current.assistant = ""
		}
	case record.Type == "message" && record.Role == "assistant":
		if text := strings.TrimSpace(transcriptText(record.Content)); s.active && text != "" {
			s.current.assistant = text
		}
	}
}

func (s *turnScanner) user(record turnRecord) {
	text := strings.TrimSpace(transcriptText(record.Content))
	steered := strings.TrimSpace(string(record.Steer)) == "true"
	continues := s.active && (steered || (record.BatchIndex != nil && *record.BatchIndex > 0) || (record.BatchID != "" && record.BatchID == s.batchID))
	if continues {
		if text != "" {
			if s.current.user != "" {
				s.current.user += "\n"
			}
			s.current.user += text
		}
		// A message that arrives in the turn needs an answer of its own.
		s.current.assistant = ""
		return
	}
	s.finish()
	s.number++
	s.active = true
	s.batchID = record.BatchID
	s.current = summaryTurn{number: s.number, user: text}
}

func (s *turnScanner) response(record turnRecord) {
	if !s.active || record.Response == nil {
		return
	}
	var answers []string
	for _, rawItem := range record.Response.Output {
		var item turnRecord
		if json.Unmarshal(rawItem, &item) != nil {
			continue
		}
		if item.Type == "function_call" {
			s.current.assistant = ""
			return
		}
		if item.Type == "message" && (item.Role == "" || item.Role == "assistant") {
			if text := strings.TrimSpace(transcriptText(item.Content)); text != "" {
				answers = append(answers, text)
			}
		}
	}
	if record.Response.Status == "completed" && len(answers) > 0 {
		s.current.assistant = strings.Join(answers, "\n")
	}
}

// finish hands over the turn in progress. It is called at the end of the input.
func (s *turnScanner) finish() {
	if s.active {
		s.emit(s.current)
	}
	s.active = false
	s.current = summaryTurn{}
}

// scanTurns reads the transcript at path and passes each turn of it to emit, oldest first. A
// missing file has no turns. Only complete lines are read, plus a last line without a newline
// when it is a whole JSON value, so a transcript a run is writing is read safely.
func scanTurns(ctx context.Context, path string, emit func(summaryTurn)) error {
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open transcript: %w", err)
	}
	defer file.Close()
	scanner := newTurnScanner(emit)
	reader := bufio.NewReader(file)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read transcript: %w", readErr)
		}
		complete := len(line) > 0 && line[len(line)-1] == '\n'
		if len(line) > 0 && (complete || json.Valid(line)) {
			scanner.record(line)
		}
		if readErr != nil {
			break
		}
	}
	scanner.finish()
	return nil
}

// latestCompletedTurns returns the newest limit turns of the transcript at path that have a final
// assistant message, oldest first. A turn without one is left out and does not count to limit.
func latestCompletedTurns(ctx context.Context, path string, limit int) ([]summaryTurn, error) {
	var kept []summaryTurn
	err := scanTurns(ctx, path, func(turn summaryTurn) {
		if turn.assistant == "" {
			return
		}
		kept = append(kept, turn)
		if len(kept) > limit {
			kept = append(kept[:0], kept[1:]...)
		}
	})
	return kept, err
}

// lastTurn returns the last turn of the transcript at path, complete or not; ok is false when the
// file has no turn.
func lastTurn(ctx context.Context, path string) (turn summaryTurn, ok bool, err error) {
	err = scanTurns(ctx, path, func(next summaryTurn) {
		turn, ok = next, true
	})
	return turn, ok, err
}
