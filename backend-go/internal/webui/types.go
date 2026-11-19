// Package webui defines the frontend-facing transcript message contract and
// normalization helpers shared by HTTP handlers and session catalog views.
package webui

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// PartTruncation reports the UTF-8 byte size before a part was capped for transport.
type PartTruncation struct {
	Bytes int `json:"bytes"`
}

// Citation is one web source a provider attached to answer text (a url_citation
// annotation), reduced to what the UI shows.
type Citation struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// Part is one renderable segment of a Web UI message.
//
// A "hosted_tool" part is any tool the provider ran itself (a response output
// item that is not text, reasoning or a client function call, for example
// web_search_call or openrouter:web_fetch): CallID is the item id, Name the item
// type without a trailing "_call", Status the provider's state, Target a short
// text such as the query or URL, and Raw the item as JSON (capped, see Truncated).
// No tool is named in the code. A "text" part may carry Citations.
type Part struct {
	Type      string     `json:"type"`
	Text      string     `json:"text,omitempty"`
	CallID    string     `json:"callId,omitempty"`
	Name      string     `json:"name,omitempty"`
	Arguments *string    `json:"arguments,omitempty"`
	Output    string     `json:"output,omitempty"`
	Status    string     `json:"status,omitempty"`
	Target    string     `json:"target,omitempty"`
	Raw       string     `json:"raw,omitempty"`
	Citations []Citation `json:"citations,omitempty"`
	// Images lists the stored image files (see internal/imagestore) a tool_result
	// refers to, as file names the image route serves. Inline images are not listed.
	Images []string `json:"images,omitempty"`
	// InlineImages counts the images of a tool_result that are still a base64 data URL in
	// the transcript. The browser fetches the n-th one through the message image route; the
	// bytes are never put in the message.
	InlineImages int `json:"inlineImages,omitempty"`
	// Files lists the names of the files attached to a user message, in order. The file
	// bytes stay in the transcript and are never sent to the browser.
	Files     []string        `json:"files,omitempty"`
	Partial   bool            `json:"partial,omitempty"`
	Truncated *PartTruncation `json:"truncated,omitempty"`
	// Subagent says how many completed steps the child a subagent tool_result came from
	// had (see SubagentSummary); the steps themselves are fetched on demand. It is set
	// only on a tool_result of the subagent tool and never changed once set.
	Subagent *SubagentSummary `json:"subagent,omitempty"`
	// SubagentMeta is what the tool result's __agent_meta.tool says about a subagent child
	// (SubagentCallOf reads it before the result's text). It stays on the server: the
	// transcript path it holds is a host path, so it is never sent to the browser.
	SubagentMeta *SubagentToolMeta `json:"-"`
	// AsyncConversation is why an async wait released the conversation, from the result's
	// __agent_meta.tool; absent when the result carries no such record.
	AsyncConversation *AsyncConversation `json:"conversation,omitempty"`
}

// SubagentToolMeta is the subagent part of a tool result's metadata (transcript.ToolMeta):
// the agent, the child's transcript path, its run state, the error code, whether the
// result was cut, and the run's tags. Server-side only (Part.SubagentMeta).
type SubagentToolMeta struct {
	Agent      string
	Transcript string
	State      string
	Code       string
	Truncated  bool
	Tags       []string
}

// AsyncConversation is the release record of an async wait as the browser reads it
// (AsyncWaitReleaseRecord in frontend_new/src/wait-controls.ts): the reason, the trimmed
// message the user sent with it, and the wait's elapsed and remaining times.
type AsyncConversation struct {
	Reason      string `json:"reason"`
	Message     string `json:"message,omitempty"`
	ElapsedMS   *int64 `json:"elapsedMs,omitempty"`
	RemainingMS *int64 `json:"remainingMs,omitempty"`
}

// Step describes the part range produced by one assistant response step.
type Step struct {
	ID        string `json:"id"`
	StartPart int    `json:"startPart"`
	EndPart   int    `json:"endPart"`
	HasTools  bool   `json:"hasTools"`
}

// Message is the frontend's normalized transcript message shape.
type Interaction struct {
	ID           string          `json:"id"`
	Tool         string          `json:"tool"`
	ToolCallID   string          `json:"tool_call_id"`
	Draft        json.RawMessage `json:"draft"`
	Title        string          `json:"title,omitempty"`
	CreatedAt    string          `json:"created_at"`
	ExpiresAt    string          `json:"expires_at"`
	MaxExpiresAt string          `json:"max_expires_at"`
	ExtendMS     int64           `json:"extend_ms"`
}

// MessageUI holds optional allowlisted UI correlation hints projected from __agent_meta.ui
// or live run identity.
type MessageUI struct {
	TurnID          string `json:"turnId,omitempty"`
	ClientMessageID string `json:"clientMessageId,omitempty"`
	Kind            string `json:"kind,omitempty"`
}

// MessageSettingsReasoning holds optional structured reasoning controls for MessageSettings.
type MessageSettingsReasoning struct {
	Effort string `json:"effort"`
}

// MessageSettings holds the allowlisted per-turn settings projection from __agent_meta.settings.
// Local provenance fields (model_ref, profile, model_path, modelid, app_version) are
// intentionally omitted; provider and model appear only on user rows via ProjectUserSettings.
type MessageSettings struct {
	Version   int                       `json:"version"`
	Scope     string                    `json:"scope"`
	Reasoning *MessageSettingsReasoning `json:"reasoning,omitempty"`
	Mode      string                    `json:"mode,omitempty"`
	// Provider and Model are the locked primary selection of a user row, present together
	// and only at prepared_primary scope.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

type Message struct {
	ID               string           `json:"id"`
	Sender           string           `json:"sender"`
	Text             string           `json:"text"`
	Timestamp        string           `json:"timestamp"`
	Parts            []Part           `json:"parts"`
	Steps            []Step           `json:"steps,omitempty"`
	Status           string           `json:"status,omitempty"`
	ReasoningContent string           `json:"reasoningContent,omitempty"`
	Cursor           *int64           `json:"cursor,omitempty"`
	Pending          *Interaction     `json:"pending,omitempty"`
	UI               *MessageUI       `json:"ui,omitempty"`
	Settings         *MessageSettings `json:"settings,omitempty"`
	// ResponseIDs lists the distinct nonempty authoritative response.id values
	// for all render-bearing contributions to this message, in first-contribution
	// order. Nil/omitted when none are known or when complete attribution cannot
	// be proven.
	ResponseIDs []string `json:"responseIds,omitempty"`
	// DeliveredAt is the server time (UTC, RFC 3339 with fractional seconds) at which the
	// whole run turn finished successfully. Only the terminal frames of such a run and the
	// canonical rows of its turn carry it; it is absent while the run is going and for a turn
	// that failed, was stopped or has no durable record. Absent means unknown, never failed.
	DeliveredAt string `json:"deliveredAt,omitempty"`
}

// TokenUsage contains token counts reported by one or more Responses.
type TokenUsage struct {
	InputTokens       *int64 `json:"input_tokens,omitempty"`
	OutputTokens      *int64 `json:"output_tokens,omitempty"`
	TotalTokens       *int64 `json:"total_tokens,omitempty"`
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
}

// CurrentResponseUsage identifies the most recent completed response.
type CurrentResponseUsage struct {
	TokenUsage
	Turn       int64  `json:"turn"`
	Step       int64  `json:"step"`
	ResponseID string `json:"response_id,omitempty"`
}

// UsageSummary mirrors the frontend's session usage contract.
type UsageSummary struct {
	TokenUsage
	CompletedResponses int64                 `json:"completed_responses"`
	ResponsesWithUsage int64                 `json:"responses_with_usage"`
	TurnCount          int64                 `json:"turn_count"`
	HistoryPartial     bool                  `json:"history_partial"`
	Current            *CurrentResponseUsage `json:"current,omitempty"`
}

// TranscriptRecord supplies a stable byte offset and origin for message IDs.
type TranscriptRecord struct {
	Offset    int64
	Prefix    string
	Raw       json.RawMessage
	Cursor    int64
	HasCursor bool
}

// StreamEvent is one normalized incremental SSE event.
type StreamEvent struct {
	Name string
	Data any
}

// CapMessages truncates oversized parts at valid UTF-8 boundaries. Cursors map
// message IDs to their transcript turn so clients can fetch the whole message.
func CapMessages(messages []Message, maxInlineBytes int, cursors map[string]int64) []Message {
	cappedMessages := append([]Message(nil), messages...)
	for messageIndex := range cappedMessages {
		message := cappedMessages[messageIndex]
		message.ResponseIDs = slices.Clone(message.ResponseIDs)
		transcriptCursor := message.Cursor
		message.Cursor = nil
		if maxInlineBytes <= 0 {
			if hasInlineImages(message.Parts) {
				message.Cursor = transcriptCursor
			}
			cappedMessages[messageIndex] = message
			continue
		}
		parts := append([]Part(nil), message.Parts...)
		capped := false
		for partIndex := range parts {
			part := &parts[partIndex]
			var value string
			var set func(string)
			if part.Type == "hosted_tool" {
				// Raw is JSON: shorten its longest strings rather than cut the bytes.
				if part.Truncated == nil {
					capHostedRaw(part, maxInlineBytes)
					capped = capped || part.Truncated != nil
				}
				continue
			}
			switch part.Type {
			case "text", "reasoning":
				value = part.Text
				set = func(text string) { part.Text = text }
			case "tool_call":
				if part.Arguments == nil {
					continue
				}
				value = *part.Arguments
				set = func(text string) { part.Arguments = &text }
			case "tool_result":
				value = part.Output
				set = func(text string) { part.Output = text }
			default:
				continue
			}
			fullBytes := len([]byte(value))
			if fullBytes <= maxInlineBytes {
				continue
			}
			cut := maxInlineBytes
			for cut > 0 && cut < len(value) && (value[cut]&0xc0) == 0x80 {
				cut--
			}
			set(value[:cut])
			part.Truncated = &PartTruncation{Bytes: fullBytes}
			capped = true
		}
		if capped {
			message.Parts = parts
			message.Text, message.ReasoningContent = FieldsFromParts(parts)
			if cursor, ok := cursors[message.ID]; ok {
				message.Cursor = &cursor
			} else if transcriptCursor != nil {
				message.Cursor = transcriptCursor
			}
		} else if hasInlineImages(parts) {
			message.Cursor = transcriptCursor
		}
		cappedMessages[messageIndex] = message
	}
	return cappedMessages
}

// hasInlineImages reports whether a part still carries an image the browser must fetch
// from the transcript; its message keeps the turn cursor so the route can find it.
func hasInlineImages(parts []Part) bool {
	for _, part := range parts {
		if part.InlineImages > 0 {
			return true
		}
	}
	return false
}

// FieldsFromParts recomputes the message-level text summaries after part edits.
func FieldsFromParts(parts []Part) (text, reasoningContent string) {
	var textParts []string
	var reasoningParts []string
	for _, part := range parts {
		switch part.Type {
		case "text":
			textParts = append(textParts, part.Text)
		case "reasoning":
			reasoningParts = append(reasoningParts, part.Text)
		}
	}
	text = strings.Join(textParts, "")
	reasoningContent = strings.TrimSpace(strings.Join(reasoningParts, "\n\n"))
	return text, reasoningContent
}

// Increments compares two streaming snapshots and returns the smallest
// frontend-compatible updates, falling back to a complete ui.message event.
func Increments(previous, next Message) []StreamEvent {
	if previous.ID != next.ID || previous.Status != next.Status ||
		!stepsEqual(previous.Steps, next.Steps) ||
		!stringsEqual(previous.ResponseIDs, next.ResponseIDs) ||
		!messageUIEqual(previous.UI, next.UI) ||
		!messageSettingsEqual(previous.Settings, next.Settings) ||
		len(next.Parts) < len(previous.Parts) {
		return []StreamEvent{{Name: "ui.message", Data: map[string]any{"message": next}}}
	}
	changed := 0
	for changed < len(previous.Parts) && partsEqual(previous.Parts[changed], next.Parts[changed]) {
		changed++
	}
	if changed == len(previous.Parts) && changed == len(next.Parts) {
		return nil
	}
	events := make([]StreamEvent, 0, len(next.Parts)-changed+1)
	index := changed
	if index < len(previous.Parts) {
		if appendText, ok := appendedText(previous.Parts[index], next.Parts[index]); ok {
			events = append(events, StreamEvent{Name: "ui.delta", Data: map[string]any{"id": next.ID, "index": index, "append": appendText}})
		} else {
			events = append(events, StreamEvent{Name: "ui.part", Data: map[string]any{"id": next.ID, "index": index, "part": next.Parts[index]}})
		}
		index++
	}
	for ; index < len(next.Parts); index++ {
		events = append(events, StreamEvent{Name: "ui.part", Data: map[string]any{"id": next.ID, "index": index, "part": next.Parts[index]}})
	}
	return events
}

// partsEqual matches reflect.DeepEqual on Part without boxing it: a nil slice differs
// from an empty one, and pointers compare by what they point to. Every field of Part
// must be compared here; TestPartsEqualCoversEveryPartField fails when one is added.
func partsEqual(a, b Part) bool {
	return a.Type == b.Type && a.Text == b.Text && a.CallID == b.CallID && a.Name == b.Name &&
		(a.Arguments == b.Arguments || a.Arguments != nil && b.Arguments != nil && *a.Arguments == *b.Arguments) &&
		a.Output == b.Output && a.Status == b.Status && a.Target == b.Target && a.Raw == b.Raw &&
		citationsEqual(a.Citations, b.Citations) &&
		stringsEqual(a.Images, b.Images) && a.InlineImages == b.InlineImages && stringsEqual(a.Files, b.Files) &&
		a.Partial == b.Partial &&
		(a.Truncated == b.Truncated || a.Truncated != nil && b.Truncated != nil && *a.Truncated == *b.Truncated) &&
		subagentSummariesEqual(a.Subagent, b.Subagent) &&
		subagentToolMetasEqual(a.SubagentMeta, b.SubagentMeta) &&
		asyncConversationsEqual(a.AsyncConversation, b.AsyncConversation)
}

func subagentToolMetasEqual(a, b *SubagentToolMeta) bool {
	return a == b || a != nil && b != nil && a.Agent == b.Agent && a.Transcript == b.Transcript &&
		a.State == b.State && a.Code == b.Code && a.Truncated == b.Truncated && stringsEqual(a.Tags, b.Tags)
}

func asyncConversationsEqual(a, b *AsyncConversation) bool {
	return a == b || a != nil && b != nil && a.Reason == b.Reason && a.Message == b.Message &&
		int64PointersEqual(a.ElapsedMS, b.ElapsedMS) && int64PointersEqual(a.RemainingMS, b.RemainingMS)
}

func int64PointersEqual(a, b *int64) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func subagentSummariesEqual(a, b *SubagentSummary) bool {
	return a == b || a != nil && b != nil && a.Agent == b.Agent && a.Steps == b.Steps &&
		a.OmitsLastText == b.OmitsLastText && stringsEqual(a.Tags, b.Tags)
}

func citationsEqual(a, b []Citation) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func stringsEqual(a, b []string) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func stepsEqual(a, b []Step) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func messageUIEqual(a, b *MessageUI) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func messageSettingsEqual(a, b *MessageSettings) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Version != b.Version || a.Scope != b.Scope || a.Mode != b.Mode || a.Provider != b.Provider || a.Model != b.Model {
		return false
	}
	if a.Reasoning == b.Reasoning {
		return true
	}
	return a.Reasoning != nil && b.Reasoning != nil && *a.Reasoning == *b.Reasoning
}

func appendedText(previous, next Part) (string, bool) {
	if previous.Type != next.Type || previous.Truncated != nil || next.Truncated != nil || !citationsEqual(previous.Citations, next.Citations) {
		return "", false
	}
	var before, after string
	switch previous.Type {
	case "text", "reasoning":
		before, after = previous.Text, next.Text
	case "tool_call":
		if previous.CallID != next.CallID || previous.Name != next.Name || previous.Partial != next.Partial || previous.Arguments == nil || next.Arguments == nil {
			return "", false
		}
		before, after = *previous.Arguments, *next.Arguments
	default:
		return "", false
	}
	if !strings.HasPrefix(after, before) || len(after) == len(before) {
		return "", false
	}
	appendText := after[len(before):]
	if !utf8.ValidString(appendText) {
		return "", false
	}
	return appendText, true
}
