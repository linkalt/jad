package native

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The part kinds. ptMarker stands for a line that is none of the five (an unknown record, an
// unreadable or oversized line) so that numbering stays stable; it is listed when nothing
// filters by kind or text, and no kind filter names it.
const (
	ptUser       = "user"
	ptAssistant  = "assistant"
	ptReasoning  = "reasoning"
	ptToolCall   = "tool_call"
	ptToolResult = "tool_result"
	ptMarker     = "marker"
)

// ptAddr is the address of a part: turn.part, both 1-based.
type ptAddr struct {
	turn, part int64
}

func (a ptAddr) less(b ptAddr) bool {
	return a.turn < b.turn || a.turn == b.turn && a.part < b.part
}

func (a ptAddr) String() string {
	return strconv.FormatInt(a.turn, 10) + "." + strconv.FormatInt(a.part, 10)
}

// ptPart is one part of a turn. text is the message, the call's arguments, the tool's output or
// the marker label; a reasoning part keeps its summary and content apart. A reasoning part of
// another profile whose reasoning is not shown is hidden and keeps no text.
type ptPart struct {
	turn, n int64
	kind    string
	name    string
	callID  string
	status  string
	text    string
	summary string
	content string
	hidden  bool
}

func (p *ptPart) addr() ptAddr { return ptAddr{p.turn, p.n} }

// reasoningText is what a list line and a search see of a reasoning part: the summary when it
// has one, else the content (a transcript of a model that gives no summary keeps the text there).
func (p *ptPart) reasoningText() string {
	if p.summary != "" {
		return p.summary
	}
	return p.content
}

// full is the whole text of a part as get_part shows it.
func (p *ptPart) full() string {
	if p.kind != ptReasoning {
		return p.text
	}
	if p.summary != "" && p.content != "" {
		return "[summary]\n" + p.summary + "\n[content]\n" + p.content
	}
	return p.reasoningText()
}

// searchText is the text a search looks into: messages, reasoning (unless hidden), the name and
// arguments of a call, the name and output of a result.
func (p *ptPart) searchText() string {
	switch p.kind {
	case ptUser, ptAssistant:
		return p.text
	case ptReasoning:
		if p.hidden {
			return ""
		}
		if p.summary != "" && p.content != "" {
			return p.summary + "\n" + p.content
		}
		return p.reasoningText()
	case ptToolCall, ptToolResult:
		return p.name + " " + p.text
	}
	return ""
}

// walkTurn reads the lines of turn index of src and calls visit with each part in file order,
// numbered from 1; visit returns false to stop. A part depends on its own turn only: a result
// takes the name of its call from the same turn.
func (t *profileTranscriptTool) walkTurn(ctx context.Context, src *ptSrc, index int, hideReasoning bool, visit func(*ptPart) bool) error {
	start, end := src.turnRange(index)
	number := src.turns[index].number
	var count int64
	calls := map[string]string{}
	more := true
	emit := func(part ptPart) {
		if !more {
			return
		}
		count++
		part.turn, part.n = number, count
		more = visit(&part)
	}
	return scanTranscript(ctx, src.file, start, end, t.settings.LineMaxBytes, func(line transcriptLine) (bool, error) {
		profileTranscriptLineParts(line, calls, hideReasoning, emit)
		return more, nil
	})
}

// profileTranscriptLineParts turns one messages.jsonl line into parts: a user message is one; a
// response.completed line is one per output item (message: assistant, reasoning, function_call:
// tool_call); a function_call_output line is a tool_result.
func profileTranscriptLineParts(line transcriptLine, calls map[string]string, hideReasoning bool, emit func(ptPart)) {
	marker := func(label string) { emit(ptPart{kind: ptMarker, text: label}) }
	if line.tooLong {
		marker(fmt.Sprintf("[line of %d bytes skipped: over line_max_bytes]", line.length))
		return
	}
	var record transcriptRecord
	if json.Unmarshal(line.data, &record) != nil {
		marker("[unreadable record]")
		return
	}
	switch {
	case record.Type == "function_call_output":
		text := replaceDataURLs(transcriptText(record.Output))
		emit(ptPart{kind: ptToolResult, name: calls[record.CallID], callID: record.CallID, status: transcriptResultStatus(text), text: text})
	case record.Type == "response.completed" && record.Response != nil:
		for _, raw := range record.Response.Output {
			var item transcriptRecord
			if json.Unmarshal(raw, &item) != nil {
				marker("[unreadable item]")
				continue
			}
			switch item.Type {
			case "message":
				emit(ptPart{kind: ptAssistant, text: replaceDataURLs(transcriptText(item.Content))})
			case "function_call":
				if item.CallID != "" {
					calls[item.CallID] = item.Name
				}
				emit(ptPart{kind: ptToolCall, name: item.Name, callID: item.CallID, text: replaceDataURLs(transcriptText(item.Arguments))})
			case "reasoning":
				if part, ok := profileTranscriptReasoning(raw, hideReasoning); ok {
					emit(part)
				}
			default:
				marker("[" + item.Type + "]")
			}
		}
	case record.Type == "message" || record.Role != "":
		text := replaceDataURLs(transcriptText(record.Content))
		switch record.Role {
		case "user":
			emit(ptPart{kind: ptUser, text: text})
		case "assistant":
			emit(ptPart{kind: ptAssistant, text: text})
		default:
			marker("[" + strings.TrimSpace(record.Role+" message") + "]")
		}
	default:
		label := record.Type
		if label == "" {
			label = "record"
		}
		marker("[" + label + "]")
	}
}

// profileTranscriptReasoning reads a reasoning item: its summary and its content texts. An item
// with no text (redacted or encrypted) is no part.
func profileTranscriptReasoning(raw json.RawMessage, hide bool) (ptPart, bool) {
	var item struct {
		Summary []struct {
			Text string `json:"text"`
		} `json:"summary"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return ptPart{}, false
	}
	join := func(texts []string) string { return strings.Join(texts, "\n") }
	var summary, content []string
	for _, entry := range item.Summary {
		if entry.Text != "" {
			summary = append(summary, entry.Text)
		}
	}
	for _, entry := range item.Content {
		if entry.Text != "" {
			content = append(content, entry.Text)
		}
	}
	if len(summary) == 0 && len(content) == 0 {
		return ptPart{}, false
	}
	if hide {
		return ptPart{kind: ptReasoning, hidden: true}, true
	}
	return ptPart{kind: ptReasoning, summary: replaceDataURLs(join(summary)), content: replaceDataURLs(join(content))}, true
}

// tailCut shortens text to at most budget bytes, marker included, keeping the beginning on a rune
// boundary and ending with "…+N bytes…" for the N bytes left out. Text that fits is returned as it
// is; when not even one byte plus the marker fits, the bare marker is returned if it is shorter.
func tailCut(text string, budget int) string {
	if len(text) <= budget {
		return text
	}
	bare := fmt.Sprintf("…+%d bytes…", len(text))
	keep := budget - len(bare)
	if keep < 1 {
		if len(bare) < len(text) {
			return bare
		}
		return text
	}
	for keep > 0 && !utf8.RuneStart(text[keep]) {
		keep--
	}
	cut := text[:keep] + fmt.Sprintf("…+%d bytes…", len(text)-keep)
	if len(cut) >= len(text) {
		return text
	}
	return cut
}

// ptRing keeps the last limit parts it was given, oldest first.
type ptRing struct {
	limit int
	parts []ptPart
}

func (r *ptRing) add(part ptPart) {
	if r.limit <= 0 {
		return
	}
	if len(r.parts) >= 2*r.limit {
		r.parts = append(r.parts[:0], r.parts[len(r.parts)-r.limit:]...)
	}
	r.parts = append(r.parts, part)
}

func (r *ptRing) items() []ptPart {
	if len(r.parts) > r.limit {
		return r.parts[len(r.parts)-r.limit:]
	}
	return r.parts
}

// partLine is the list line of a part: its address, its kind and a cut of its text. Messages and
// reasoning keep their beginning, a call keeps its keys and cuts each value in the middle, a
// result is cut in the middle. search, when it found the part, brings a literal match into view.
func (t *profileTranscriptTool) partLine(p *ptPart, search filterExpr) string {
	preview, value := int(t.settings.PreviewBytes), int(t.settings.ValueBytes)
	id := p.addr().String() + " "
	switch p.kind {
	case ptUser, ptAssistant:
		return id + p.kind + ": " + tailCut(collapseSpaces(searchWindow(p.text, search, p, preview)), preview)
	case ptReasoning:
		if p.hidden {
			return id + "reasoning: [reasoning hidden]"
		}
		return id + "reasoning: " + tailCut(collapseSpaces(searchWindow(p.reasoningText(), search, p, preview)), preview)
	case ptToolCall:
		name := p.name
		if name == "" {
			name = "?"
		}
		return id + "tool_call " + name + ": " + midCut(compactArguments(p.text, value), max(preview, value*4))
	case ptToolResult:
		label := "tool_result"
		if p.name != "" {
			label += " " + p.name
		}
		return id + label + " (" + p.status + "): " + midCut(collapseSpaces(p.text), preview)
	}
	return id + "marker: " + tailCut(p.text, preview)
}

// searchWindow starts text a little before the first match of the search's window needle when the
// match lies beyond the preview, so the cut line shows it. The needle is a positive substring term
// of a clause that selected the part (see filterExpr.windowNeedle); a wildcard-only, negation-only
// or content-only match has none and the plain start of text is shown.
func searchWindow(text string, search filterExpr, p *ptPart, budget int) string {
	if search.Empty() || len(text) <= budget {
		return text
	}
	lower := strings.ToLower(text)
	if len(lower) != len(text) {
		return text
	}
	needle := search.windowNeedle(lower, strings.ToLower(p.searchText()))
	if needle == "" {
		return text
	}
	index := strings.Index(lower, needle)
	if index < 0 || index+len(needle) <= budget {
		return text
	}
	start := max(index-budget/4, 0)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return "…" + text[start:]
}
