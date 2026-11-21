package webui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/transcript"
)

// NormalizeTranscript converts JSONL transcript entries into frontend messages.
// Prefix is "o" for current transcript offsets and "b" for backup offsets.
func NormalizeTranscript(records []TranscriptRecord) ([]Message, error) {
	return normalizeTranscript(records, nil, nil)
}

// normalizeTranscript is NormalizeTranscript that also reports, for every tool result, the
// id of the message it joined and the record it came from. When project is set, only the
// tool results whose call id it accepts read their output; the others join their message
// as an empty part. Messages are grouped the same way either way, since grouping never
// looks at a tool output.
func normalizeTranscript(records []TranscriptRecord, onToolResult func(messageID string, part Part, entry TranscriptRecord), project func(callID string) bool) ([]Message, error) {
	state := reducerState{toolMessages: make(map[string]int), activeToolMessage: -1, onToolResult: onToolResult}
	for _, entry := range records {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry.Raw, &fields); err != nil || fields == nil {
			return nil, fmt.Errorf("transcript record at byte %d is not a JSON object", entry.Offset)
		}
		prefix := entry.Prefix
		if prefix == "" {
			prefix = "o"
		}
		key := fmt.Sprintf("%s%d", prefix, entry.Offset)
		typeName := stringField(fields["type"])
		role := stringField(fields["role"])
		if typeName == "message" && role == "user" {
			message := userMessage(fields, key, entry)
			if message != nil {
				state.toolMessages = make(map[string]int)
				state.activeToolMessage = -1
				state.activeStepID = ""
				state.messages = append(state.messages, *message)
				continue
			}
		}
		if typeName == "function_call_output" {
			if project != nil {
				if callID := toolResultCallID(fields, key); !project(callID) {
					state.addToolResult(callID, Part{Type: "tool_result", CallID: callID, Status: "unknown"}, entry)
					continue
				}
			}
			if part, callID := toolResult(fields, key); part != nil {
				state.addToolResult(callID, *part, entry)
				continue
			}
		}
		if typeName != "response.completed" {
			continue
		}
		response, err := rawObject(fields["response"])
		if err != nil {
			return nil, fmt.Errorf("decode response at byte %d: %w", entry.Offset, err)
		}
		parts := responseParts(response)
		if len(parts) == 0 {
			continue
		}
		responseID := stringField(response["id"])
		var responseIDs []string
		if responseID != "" {
			responseIDs = []string{responseID}
		}
		id := responseID
		if id == "" {
			id = "session-assistant-" + key
		}
		stepID := responseID
		if stepID == "" {
			stepID = "session-step-" + key
		}
		timestamp := timestampFromRaw(response["created_at"])
		if timestamp == "" {
			timestamp = timestampFromRaw(fields["created_at"])
		}
		meta := decodeRecordMeta(fields)
		ui := projectAssistantUI(meta.UI)
		settings := projectSettings(meta.Settings)
		if hasToolCall(parts) {
			state.addResponseWithTools(id, stepID, responseID, timestamp, parts, entry, ui, settings)
			continue
		}
		if state.activeToolMessage >= 0 && hasMessageToolCall(state.messages[state.activeToolMessage]) {
			state.appendResponseStep(stepID, responseID, parts, false, ui, settings)
			state.toolMessages = make(map[string]int)
			state.activeToolMessage = -1
			state.activeStepID = ""
			continue
		}
		message := Message{ID: id, Sender: "assistant", Timestamp: timestamp, Parts: parts, Status: "complete", UI: ui, Settings: settings, ResponseIDs: responseIDs}
		setCursor(&message, entry)
		message.Text, message.ReasoningContent = FieldsFromParts(parts)
		state.messages = append(state.messages, message)
	}
	return state.messages, nil
}

type reducerState struct {
	messages          []Message
	toolMessages      map[string]int
	activeToolMessage int
	activeStepID      string
	onToolResult      func(messageID string, part Part, entry TranscriptRecord)
}

func (s *reducerState) addToolResult(callID string, part Part, entry TranscriptRecord) {
	if index, ok := s.toolMessages[callID]; ok && index >= 0 && index < len(s.messages) {
		message := s.messages[index]
		message.Parts = append(message.Parts, part)
		if len(message.Steps) > 0 {
			message.Steps[len(message.Steps)-1].EndPart = len(message.Parts)
		}
		message.Text, message.ReasoningContent = FieldsFromParts(message.Parts)
		s.messages[index] = message
		if s.onToolResult != nil {
			s.onToolResult(message.ID, part, entry)
		}
		return
	}
	message := Message{
		ID:        "session-tool-" + recordKey(entry),
		Sender:    "assistant",
		Timestamp: timestampFromRaw(recordCreatedAt(entry.Raw)),
		Parts:     []Part{part},
		Status:    "complete",
	}
	setCursor(&message, entry)
	message.Text, message.ReasoningContent = FieldsFromParts(message.Parts)
	s.messages = append(s.messages, message)
	if s.onToolResult != nil {
		s.onToolResult(message.ID, part, entry)
	}
}

func (s *reducerState) addResponseWithTools(id, stepID, responseID, timestamp string, parts []Part, entry TranscriptRecord, ui *MessageUI, settings *MessageSettings) {
	if s.activeToolMessage < 0 || s.activeToolMessage >= len(s.messages) {
		var responseIDs []string
		if responseID != "" {
			responseIDs = []string{responseID}
		}
		message := Message{ID: id, Sender: "assistant", Timestamp: timestamp, Parts: append([]Part(nil), parts...), Status: "complete", UI: ui, Settings: settings, ResponseIDs: responseIDs}
		setCursor(&message, entry)
		message.Text, message.ReasoningContent = FieldsFromParts(message.Parts)
		s.messages = append(s.messages, message)
		s.activeToolMessage = len(s.messages) - 1
		s.activeStepID = stepID
		for _, part := range parts {
			if part.Type == "tool_call" {
				s.toolMessages[part.CallID] = s.activeToolMessage
			}
		}
		return
	}
	s.appendResponseStep(stepID, responseID, parts, true, ui, settings)
	for _, part := range parts {
		if part.Type == "tool_call" {
			s.toolMessages[part.CallID] = s.activeToolMessage
		}
	}
}

func (s *reducerState) appendResponseStep(stepID, responseID string, parts []Part, hasTools bool, ui *MessageUI, settings *MessageSettings) {
	index := s.activeToolMessage
	if index < 0 || index >= len(s.messages) {
		return
	}
	message := s.messages[index]
	if message.UI != nil && !messageUIEqual(message.UI, ui) {
		message.UI = nil
	}
	if message.Settings != nil && !messageSettingsEqual(message.Settings, settings) {
		message.Settings = nil
	}
	if responseID == "" {
		message.ResponseIDs = nil
	} else if message.ResponseIDs != nil && !slices.Contains(message.ResponseIDs, responseID) {
		message.ResponseIDs = append(slices.Clone(message.ResponseIDs), responseID)
	}
	start := len(message.Parts)
	previousSteps := message.Steps
	if previousSteps == nil {
		previousID := s.activeStepID
		if previousID == "" {
			previousID = "step-before-" + stepID
		}
		previousSteps = []Step{{ID: previousID, StartPart: 0, EndPart: start, HasTools: true}}
	} else {
		previousSteps = append([]Step(nil), previousSteps...)
		previousSteps[len(previousSteps)-1].EndPart = start
	}
	message.Parts = append(message.Parts, parts...)
	message.Steps = append(previousSteps, Step{ID: stepID, StartPart: start, EndPart: start + len(parts), HasTools: hasTools})
	message.Text, message.ReasoningContent = FieldsFromParts(message.Parts)
	s.messages[index] = message
	s.activeStepID = stepID
}

func userMessage(fields map[string]json.RawMessage, key string, entry TranscriptRecord) *Message {
	var content []UserContentPart
	if err := json.Unmarshal(fields["content"], &content); err != nil {
		return nil
	}
	text, images, files, visible := UserContent(content)
	if !visible {
		return nil
	}
	meta := decodeRecordMeta(fields)
	var timestamp string
	if createdAt, hasCreatedAt := fields["created_at"]; hasCreatedAt {
		timestamp = timestampFromRaw(createdAt)
	} else if meta.StoredAt != "" {
		timestamp = timestampFromString(meta.StoredAt)
	}
	message := Message{
		ID:        "session-user-" + key,
		Sender:    "user",
		Text:      text,
		Timestamp: timestamp,
		Parts:     []Part{{Type: "text", Text: text, Images: images, Files: files}},
		UI:        projectUserUI(meta.UI),
		Settings:  ProjectUserSettings(meta.Settings),
	}
	setCursor(&message, entry)
	return &message
}

func responseParts(response map[string]json.RawMessage) []Part {
	var outputs []json.RawMessage
	if err := json.Unmarshal(response["output"], &outputs); err != nil {
		return nil
	}
	parts := make([]Part, 0)
	for outputIndex, raw := range outputs {
		var output map[string]json.RawMessage
		if json.Unmarshal(raw, &output) != nil || output == nil {
			continue
		}
		typeName := stringField(output["type"])
		if typeName == "reasoning" {
			for _, text := range reasoningTexts(output) {
				parts = appendTextPart(parts, "reasoning", text)
			}
			continue
		}
		if typeName == "message" {
			var contents []struct {
				Type        string          `json:"type"`
				Text        string          `json:"text"`
				Refusal     *string         `json:"refusal"`
				Annotations json.RawMessage `json:"annotations"`
			}
			if json.Unmarshal(output["content"], &contents) == nil {
				for _, content := range contents {
					switch content.Type {
					case "output_text":
						parts = appendCitedTextPart(parts, content.Text, citationsFromAnnotations(content.Annotations))
					case "refusal":
						// The canonical refusal field wins even when empty; the
						// text key is a read-only fallback for older records.
						refusal := content.Text
						if content.Refusal != nil {
							refusal = *content.Refusal
						}
						parts = appendTextPart(parts, "text", refusal)
					case "reasoning":
						parts = appendTextPart(parts, "reasoning", content.Text)
					}
				}
			}
			continue
		}
		if part, ok := hostedToolPartAt(output, outputIndex, 0); ok {
			parts = append(parts, part)
			continue
		}
		if typeName == "function_call" {
			callID := stringField(output["call_id"])
			name := stringField(output["name"])
			if callID == "" || name == "" {
				continue
			}
			arguments := stringField(output["arguments"])
			parts = append(parts, Part{Type: "tool_call", CallID: callID, Name: name, Arguments: &arguments})
		}
	}
	return parts
}

func toolResult(fields map[string]json.RawMessage, key string) (*Part, string) {
	part, callID, _ := toolResultOutput(fields, key)
	return part, callID
}

// toolResultOutput is toolResult that also returns the output it read.
func toolResultOutput(fields map[string]json.RawMessage, key string) (*Part, string, toolOutput) {
	return toolResultOutputWithMeta(fields, key, nil)
}

// toolResultOutputWithMeta is toolResultOutput with the result's tool metadata: meta when
// given (the live run passes what the runner settled), else the record's __agent_meta.tool.
func toolResultOutputWithMeta(fields map[string]json.RawMessage, key string, meta *transcript.ToolMeta) (*Part, string, toolOutput) {
	return toolResultOutputOf(fields, key, effectiveToolMeta(fields, meta))
}

// toolResultOutputOf is toolResultOutputWithMeta for the metadata already resolved, nil
// when the result has none. The metadata decides the status and carries the subagent and
// async facts; without it the status is read from the output's first line.
func toolResultOutputOf(fields map[string]json.RawMessage, key string, toolMeta *transcript.ToolMeta) (*Part, string, toolOutput) {
	callID := toolResultCallID(fields, key)
	read := readToolOutput(fields["output"])
	output := read.text
	part := &Part{Type: "tool_result", CallID: callID, Output: output, Images: read.images, InlineImages: read.inlineImages}
	if toolMeta == nil {
		part.Status = statusFromHead(output)
		return part, callID, read
	}
	part.Status = "error"
	if toolMeta.OK {
		part.Status = "success"
	}
	part.SubagentMeta = subagentToolMetaOf(toolMeta)
	part.AsyncConversation = asyncConversationOf(toolMeta.Conversation)
	return part, callID, read
}

// effectiveToolMeta is meta, or when it is nil the tool metadata of the record.
func effectiveToolMeta(fields map[string]json.RawMessage, meta *transcript.ToolMeta) *transcript.ToolMeta {
	if meta != nil {
		return meta
	}
	return decodeRecordMeta(fields).Tool
}

// statusFromHead is the status of a result without tool metadata, read from the JSON
// object on its first line: its "status" ("ok" is success, any other value an error), else
// a non-empty "error" or "signal" or a non-zero "exit" (the head of a failed v2 result),
// else unknown.
func statusFromHead(output string) string {
	firstLine, _, _ := strings.Cut(output, "\n")
	var parsed map[string]json.RawMessage
	if json.Unmarshal([]byte(firstLine), &parsed) != nil {
		return "unknown"
	}
	if state := stringField(parsed["status"]); state != "" {
		if state == "ok" {
			return "success"
		}
		return "error"
	}
	if headValueSet(parsed["error"]) || headValueSet(parsed["signal"]) {
		return "error"
	}
	var exit float64
	if raw, ok := parsed["exit"]; ok && json.Unmarshal(raw, &exit) == nil && exit != 0 {
		return "error"
	}
	return "unknown"
}

// headValueSet reports whether a head value is present and not null, false, "" or empty.
func headValueSet(raw json.RawMessage) bool {
	value := strings.TrimSpace(string(raw))
	switch value {
	case "", "null", "false", `""`, "{}", "[]":
		return false
	}
	return true
}

// subagentToolMetaOf is the subagent part of meta, nil when it names none of it.
func subagentToolMetaOf(meta *transcript.ToolMeta) *SubagentToolMeta {
	if meta.Agent == "" && meta.Transcript == "" && meta.State == "" && meta.Code == "" && !meta.Truncated && len(meta.Tags) == 0 {
		return nil
	}
	return &SubagentToolMeta{Agent: meta.Agent, Transcript: meta.Transcript, State: meta.State, Code: meta.Code, Truncated: meta.Truncated, Tags: slices.Clone(meta.Tags)}
}

// asyncConversationOf is the browser's copy of an async wait's release record, nil when
// there is none or it names no reason.
func asyncConversationOf(conversation *transcript.AsyncConversation) *AsyncConversation {
	if conversation == nil || conversation.Reason == "" {
		return nil
	}
	return &AsyncConversation{
		Reason:      conversation.Reason,
		Message:     strings.TrimSpace(conversation.Message),
		ElapsedMS:   cloneInt64(conversation.ElapsedMS),
		RemainingMS: cloneInt64(conversation.RemainingMS),
	}
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// toolResultCallID is the call id a tool result part reports: the record's, or one made
// from the record key when the record has none.
func toolResultCallID(fields map[string]json.RawMessage, key string) string {
	if callID := stringField(fields["call_id"]); callID != "" {
		return callID
	}
	return "tool-call-" + key
}

// toolOutputPart is one entry of a tool output that is a list of content parts.
type toolOutputPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
	Filename string `json:"filename"`
}

// toolOutput is a function_call_output's output read once: the text the UI shows
// (toolOutputForUI), the stored images it names (storedImageNames) and the number of
// inline images (inlineImageURLs). parts is the decoded list, or nil when the output is
// not a list of content parts.
type toolOutput struct {
	text         string
	images       []string
	inlineImages int
	parts        []toolOutputPart
}

// readToolOutput reads an output with one decode where the old projection took up to
// five passes: three of them tried to read a plain-string output as a list and failed
// only after scanning all of it. A string is unquoted once; a list is decoded once into
// typed parts. Every other value, and a list the typed decode refuses (an entry that is
// not an object, or a field that is not a string), takes the per-field helpers, which
// give the same result for every output the typed decode accepts.
func readToolOutput(raw json.RawMessage) toolOutput {
	switch firstByte(raw) {
	case '"':
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return toolOutput{text: text}
		}
	case '[':
		var parts []toolOutputPart
		if json.Unmarshal(raw, &parts) == nil && parts != nil {
			return toolOutput{text: toolPartsForUI(parts), images: storedImageNamesOf(parts), inlineImages: len(inlineImageURLsOf(parts)), parts: parts}
		}
	}
	return toolOutput{text: toolOutputForUI(raw), images: storedImageNames(raw), inlineImages: len(inlineImageURLs(raw))}
}

// firstByte is the first byte of raw that is not JSON whitespace, or 0.
func firstByte(raw json.RawMessage) byte {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		}
		return b
	}
	return 0
}

// storedImageNames returns the stored-image file names a tool output refers to, in
// order and without repeats. An image still inline as a data URL is not listed.
func storedImageNames(raw json.RawMessage) []string {
	parts, ok := imageParts(raw)
	if !ok {
		return nil
	}
	return storedImageNamesOf(parts)
}

// imageParts decodes only the type and image_url of each entry of a tool output list,
// so an entry with an odd text or filename value still lists its image.
func imageParts(raw json.RawMessage) ([]toolOutputPart, bool) {
	var entries []struct {
		Type     string `json:"type"`
		ImageURL string `json:"image_url"`
	}
	if json.Unmarshal(raw, &entries) != nil {
		return nil, false
	}
	parts := make([]toolOutputPart, len(entries))
	for index, entry := range entries {
		parts[index] = toolOutputPart{Type: entry.Type, ImageURL: entry.ImageURL}
	}
	return parts, true
}

func storedImageNamesOf(parts []toolOutputPart) []string {
	var names []string
	for _, part := range parts {
		name, ok := strings.CutPrefix(part.ImageURL, imagestore.RefPrefix)
		if part.Type != "input_image" || !ok {
			continue
		}
		if _, valid := imagestore.ValidName(name); !valid || slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
	}
	return names
}

func toolOutputForUI(raw json.RawMessage) string {
	var fields []map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil && fields != nil {
		parts := make([]toolOutputPart, len(fields))
		for index, field := range fields {
			parts[index] = toolOutputPart{Type: stringField(field["type"]), Text: stringField(field["text"]), Filename: stringField(field["filename"])}
		}
		return toolPartsForUI(parts)
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	if len(raw) == 0 {
		return "null"
	}
	return string(raw)
}

// toolPartsForUI is the text the UI shows for a tool output that is a list of parts.
func toolPartsForUI(parts []toolOutputPart) string {
	lines := make([]string, 0, len(parts))
	for _, part := range parts {
		typeName := part.Type
		switch typeName {
		case "input_text":
			lines = append(lines, part.Text)
		case "input_image":
			lines = append(lines, "[MCP image content]")
		case "input_file":
			if part.Filename == "" {
				lines = append(lines, "[MCP file]")
			} else {
				lines = append(lines, "[MCP file: "+part.Filename+"]")
			}
		default:
			if typeName == "" {
				typeName = "unknown"
			}
			lines = append(lines, "[MCP content: "+typeName+"]")
		}
	}
	return strings.Join(lines, "\n")
}

func appendTextPart(parts []Part, kind, text string) []Part {
	if text == "" {
		return parts
	}
	if len(parts) > 0 && parts[len(parts)-1].Type == kind {
		parts[len(parts)-1].Text += text
		return parts
	}
	return append(parts, Part{Type: kind, Text: text})
}

// appendCitedTextPart appends answer text like appendTextPart and merges the
// url_citation sources into the text part that now holds it.
func appendCitedTextPart(parts []Part, text string, citations []Citation) []Part {
	if text == "" {
		return parts
	}
	parts = appendTextPart(parts, "text", text)
	last := &parts[len(parts)-1]
	last.Citations = mergeCitations(last.Citations, citations)
	return parts
}

// mergeCitations adds the new sources after the existing ones, skipping a URL
// that is already listed, so the same page cited twice shows once.
func mergeCitations(existing, added []Citation) []Citation {
	for _, citation := range added {
		duplicate := false
		for _, known := range existing {
			if known.URL == citation.URL {
				duplicate = true
				break
			}
		}
		if !duplicate {
			existing = append(existing, citation)
		}
	}
	return existing
}

// citationsFromAnnotations reads the url_citation entries of an output_text
// content item. Other annotation types and entries without a URL are ignored.
func citationsFromAnnotations(raw json.RawMessage) []Citation {
	var annotations []struct {
		Type  string `json:"type"`
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if json.Unmarshal(raw, &annotations) != nil {
		return nil
	}
	var citations []Citation
	for _, annotation := range annotations {
		if annotation.Type == "url_citation" && annotation.URL != "" {
			citations = mergeCitations(citations, []Citation{{URL: annotation.URL, Title: annotation.Title}})
		}
	}
	return citations
}

func hasToolCall(parts []Part) bool {
	for _, part := range parts {
		if part.Type == "tool_call" {
			return true
		}
	}
	return false
}

func hasMessageToolCall(message Message) bool { return hasToolCall(message.Parts) }

func setCursor(message *Message, entry TranscriptRecord) {
	if entry.HasCursor {
		cursor := entry.Cursor
		message.Cursor = &cursor
	}
}

func recordKey(entry TranscriptRecord) string {
	prefix := entry.Prefix
	if prefix == "" {
		prefix = "o"
	}
	return fmt.Sprintf("%s%d", prefix, entry.Offset)
}

func stringField(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func rawObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var result map[string]json.RawMessage
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("expected object")
	}
	return result, nil
}

// reasoningTexts is the text of one reasoning item. OpenAI puts it in `summary`;
// vLLM-style providers and the Anthropic adapter put it in `content` as
// reasoning_text and leave `summary` empty. A summary wins when both exist, so a
// provider that sends both does not show the same thinking twice.
func reasoningTexts(output map[string]json.RawMessage) []string {
	if summary := textArray(output["summary"]); len(summary) > 0 {
		return summary
	}
	return textArray(output["content"])
}

func textArray(raw json.RawMessage) []string {
	var entries []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	text := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Text != "" {
			text = append(text, entry.Text)
		}
	}
	return text
}

func timestampFromRaw(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var seconds float64
	if json.Unmarshal(raw, &seconds) == nil {
		return time.Unix(0, int64(seconds*float64(time.Second))).Local().Format("3:04 PM")
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || value == "" {
		return ""
	}
	return timestampFromString(value)
}

func timestampFromString(value string) string {
	if value == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z07:00", "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.Local().Format("3:04 PM")
		}
	}
	return ""
}

func recordCreatedAt(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	return fields["created_at"]
}
