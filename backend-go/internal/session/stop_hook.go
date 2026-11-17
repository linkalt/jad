package session

import (
	"encoding/json"
	"fmt"
	"strings"

	"jad/backend-go/internal/transcript"
)

// storeStopMessage appends the message a stop hook asked the run to go on with. It is
// stored as steering input (transcript.SessionInputSteerField), like a steering message: it
// continues the run's turn, so compaction keeps it with the run's earlier rounds instead of
// starting a turn at it. A user message gets the UI hint of a stop-hook message of the run
// (options.TurnID is the run's resolved ID); a message of another role gets no metadata.
func (r *Runner) storeStopMessage(message string, options RunOptions) error {
	role := options.StopMessageRole
	if role == "" {
		role = "user"
	}
	type textPart struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	item, err := json.Marshal(struct {
		Type    string     `json:"type"`
		Role    string     `json:"role"`
		Content []textPart `json:"content"`
	}{"message", role, []textPart{{"input_text", message}}})
	if err != nil {
		return fmt.Errorf("encode the stop hook's message: %w", err)
	}
	ui := &transcript.UIMeta{TurnID: options.TurnID, Kind: transcript.MetaKindStopHook}
	if _, err := r.appendContinuation(options, ui, item); err != nil {
		return fmt.Errorf("persist the stop hook's message: %w", err)
	}
	return nil
}

// finalAnswerText is the output_text of the assistant messages of a completed response.
func finalAnswerText(event json.RawMessage) string {
	var envelope struct {
		Response struct {
			Output []json.RawMessage `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(event, &envelope) != nil {
		return ""
	}
	var parts []string
	for _, rawItem := range envelope.Response.Output {
		var item struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(rawItem, &item) != nil {
			continue
		}
		if item.Type != "message" || item.Role != "assistant" {
			continue
		}
		var contents []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(item.Content, &contents) != nil {
			continue
		}
		for _, part := range contents {
			if part.Type == "output_text" && part.Text != "" {
				parts = append(parts, part.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
