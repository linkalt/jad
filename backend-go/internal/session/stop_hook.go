package session

import (
	"encoding/json"
	"fmt"
	"strings"
)

// storeStopMessage appends the message a stop hook asked the run to go on with. It is
// stored as steering input (transcript.SessionInputSteerField), like a steering message: it
// continues the run's turn, so compaction keeps it with the run's earlier rounds instead of
// starting a turn at it.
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
	if _, err := r.store.AppendSteerInputItemsAt(item); err != nil {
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
