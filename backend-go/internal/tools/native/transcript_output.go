package native

import (
	"bytes"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"jad/backend-go/internal/tools"
)

type transcriptIndexPage struct {
	empty       bool
	selector    string
	source      string
	path        string
	firstTurn   int64
	lastTurn    int64
	holdsFirst  int64
	holdsLast   int64
	compacted   bool
	lines       []string
	cursor      string
	hasMore     bool
	role        string
	toolPattern string
	search      string
	context     int64
}

type transcriptDetailPage struct {
	selector string
	path     string
	fromStep transcriptStepID
	toStep   transcriptStepID
	part     string
	from     int
	to       int
	total    int
	text     string
	cursor   string
}

type transcriptOutput interface {
	rejectRemote() bool
	indexHeadReserve(page transcriptIndexPage, identity string, startOff, endOff int64) int64
	detailHeadReserve(selector, source, identity string, from, to transcriptStepID, part string, offset int64, total int, maxDetailBytes int64) int64
	renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) string
	renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) string
	fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) string
}

type nativeTranscriptOutput struct {
	responseMaxBytes int64
	hidePaths        bool
}

func (nativeTranscriptOutput) rejectRemote() bool { return false }

func (nativeTranscriptOutput) indexHeadReserve(transcriptIndexPage, string, int64, int64) int64 {
	return 0
}

func (nativeTranscriptOutput) detailHeadReserve(string, string, string, transcriptStepID, transcriptStepID, string, int64, int, int64) int64 {
	return 0
}

func (o nativeTranscriptOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) string {
	return tools.ExecutionError(execution.CallID, status, code, summary, information...)
}

func (o nativeTranscriptOutput) renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) string {
	if page.empty {
		return o.renderOK(execution, "transcript is empty", page.path, "", "", false)
	}
	var header strings.Builder
	if page.selector != "" {
		header.WriteString(page.selector)
		header.WriteString(": ")
	}
	fmt.Fprintf(&header, "turns %d-%d; the transcript holds turns %d-%d", page.firstTurn, page.lastTurn, page.holdsFirst, page.holdsLast)
	if page.compacted {
		header.WriteString(": it was compacted, its earlier turns may be in the backup")
	}
	header.WriteString("; oldest step first in the page, the first page holds the newest steps and a cursor continues with older ones; steps are turn.step in file order, N.0 is the user message, gaps are reasoning")
	if len(page.lines) == 0 {
		header.WriteString("; no step matches")
	}
	return o.renderOK(execution, header.String(), page.path, strings.Join(page.lines, "\n"), page.cursor, page.hasMore)
}

func (o nativeTranscriptOutput) renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) string {
	label := ""
	if page.selector != "" {
		label = page.selector + ": "
	}
	spec := page.fromStep.String()
	if page.fromStep != page.toStep {
		spec += "-" + page.toStep.String()
	}
	summary := fmt.Sprintf("%sstep %s, part %s; bytes %d-%d of %d", label, spec, page.part, page.from, page.to, page.total)
	return o.renderOK(execution, summary, page.path, page.text, page.cursor, page.cursor != "")
}

func (o nativeTranscriptOutput) renderOK(execution tools.ExecutionContext, summary, path, text, cursor string, cut bool) string {
	if int64(len(text)) > o.responseMaxBytes {
		text = midCut(text, int(o.responseMaxBytes))
		cut = true
	}
	var information []tools.Information
	if !o.hidePaths {
		information = append(information, tools.Information{Key: "transcript", Value: path})
	}
	if cursor != "" {
		information = append(information, tools.Information{Key: "cursor", Value: cursor})
	}
	if cut {
		information = append(information, tools.Information{Key: "truncated", Value: true})
	}
	var content *tools.Content
	if text != "" {
		content = &tools.Content{Encoding: "utf8", Text: text}
	}
	rendered, err := tools.RenderToolResult(tools.ResultOptions{ID: execution.CallID, Status: tools.StatusOK, Summary: summary, Information: information, Content: content})
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	return rendered
}

type agentTranscriptOutput struct {
	responseMaxBytes int64
}

type agentNextRequest struct {
	Cursor  string `json:"cursor"`
	Role    string `json:"role,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Search  string `json:"search,omitempty"`
	Context int64  `json:"context,omitempty"`
}

type agentOlderRequest struct {
	Source string `json:"source"`
}

type agentIndexHead struct {
	Holds string             `json:"holds,omitempty"`
	Next  *agentNextRequest  `json:"next,omitempty"`
	Older *agentOlderRequest `json:"older,omitempty"`
	Cut   bool               `json:"cut,omitempty"`
}

type agentDetailHead struct {
	Span string            `json:"span,omitempty"`
	Next *agentNextRequest `json:"next,omitempty"`
	Cut  bool              `json:"cut,omitempty"`
}

type agentErrorHead struct {
	Error string `json:"error"`
	Msg   string `json:"msg,omitempty"`
	Use   string `json:"use,omitempty"`
}

// agentTranscriptFailInfoAllowlist enumerates every non-path Information key passed to
// transcriptTool.fail (DD18/N16). path-valued keys (notably "path") are excluded.
var agentTranscriptFailInfoAllowlist = map[string]bool{
	"available":      true,
	"bytes":          true,
	"scan_max_bytes": true,
	"step":           true,
	"tool":           true,
	"turns":          true,
	"valid":          true,
	"use":            true,
}

func (agentTranscriptOutput) rejectRemote() bool { return true }

func (o agentTranscriptOutput) indexHeadReserve(page transcriptIndexPage, identity string, startOff, endOff int64) int64 {
	maxStep := strconv.FormatInt(math.MaxInt64, 10)
	page.cursor = encodeTranscriptCursor(transcriptCursor{
		Selector: page.selector,
		Source:   page.source,
		Identity: identity,
		Offset:   startOff,
		End:      endOff,
		From:     maxStep + "." + maxStep,
	})
	head := buildAgentIndexHead(page, true)
	raw, err := tools.MarshalJSON(head)
	if err != nil {
		return 0
	}
	return int64(len(raw) + 1)
}

func (o agentTranscriptOutput) detailHeadReserve(selector, source, identity string, from, to transcriptStepID, part string, offset int64, total int, maxDetailBytes int64) int64 {
	if offset == 0 && int64(total) <= maxDetailBytes && 3+int64(total) <= o.responseMaxBytes {
		return 3
	}
	head := agentDetailHead{
		Span: fmt.Sprintf("%d-%d/%d", total, total, total),
		Next: &agentNextRequest{
			Cursor: encodeTranscriptCursor(transcriptCursor{
				Selector: selector,
				Source:   source,
				Identity: identity,
				From:     from.String(),
				To:       to.String(),
				Part:     part,
				Bytes:    int64(total),
			}),
		},
		Cut: true,
	}
	raw, err := tools.MarshalJSON(head)
	if err != nil {
		return 0
	}
	return int64(len(raw) + 1)
}

func buildAgentIndexHead(page transcriptIndexPage, cut bool) agentIndexHead {
	if page.empty {
		return agentIndexHead{}
	}
	head := agentIndexHead{
		Holds: fmt.Sprintf("%d-%d", page.holdsFirst, page.holdsLast),
		Cut:   cut,
	}
	if page.cursor != "" {
		next := &agentNextRequest{
			Cursor: page.cursor,
			Role:   page.role,
			Tool:   page.toolPattern,
			Search: page.search,
		}
		if page.search != "" {
			next.Context = page.context
		}
		head.Next = next
	}
	if page.compacted && page.source == "messages" && page.selector == "" {
		head.Older = &agentOlderRequest{Source: "backup"}
	}
	return head
}

func (o agentTranscriptOutput) renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) string {
	headWithoutCut, err := tools.MarshalJSON(buildAgentIndexHead(page, false))
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	if page.empty {
		return string(headWithoutCut) + "\n"
	}
	headWithCut, err := tools.MarshalJSON(buildAgentIndexHead(page, true))
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	return o.renderPage(headWithoutCut, headWithCut, strings.Join(page.lines, "\n"))
}

func buildAgentDetailHead(page transcriptDetailPage, cut bool) agentDetailHead {
	head := agentDetailHead{Cut: cut}
	if page.cursor != "" || page.from > 0 {
		head.Span = fmt.Sprintf("%d-%d/%d", page.from, page.to, page.total)
	}
	if page.cursor != "" {
		head.Next = &agentNextRequest{Cursor: page.cursor}
	}
	return head
}

func (o agentTranscriptOutput) renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) string {
	headWithoutCut, err := tools.MarshalJSON(buildAgentDetailHead(page, false))
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	headWithCut, err := tools.MarshalJSON(buildAgentDetailHead(page, true))
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	return o.renderPage(headWithoutCut, headWithCut, page.text)
}

func (o agentTranscriptOutput) renderPage(headWithoutCut, headWithCut []byte, body string) string {
	head := headWithoutCut
	if body != "" && int64(len(head))+1+int64(len(body)) > o.responseMaxBytes {
		budget := max(int(o.responseMaxBytes)-len(headWithCut)-1, 0)
		if shortened := midCut(body, budget); shortened != body {
			body = shortened
			head = headWithCut
		}
	}
	if body == "" {
		return string(head) + "\n"
	}
	return string(head) + "\n" + body
}

func (o agentTranscriptOutput) fail(_ tools.ExecutionContext, _ tools.Status, code, summary string, information ...tools.Information) string {
	return renderAgentErrorHead(code, summary, agentTranscriptFailInfoAllowlist, information...)
}

func renderAgentErrorHead(code, summary string, allowlist map[string]bool, information ...tools.Information) string {
	head := agentErrorHead{
		Error: code,
		Msg:   summary,
	}
	var extra []tools.Information
	for _, item := range information {
		if item.Key == "error_type" || item.Key == "error_code" {
			continue
		}
		if item.Key == "use" {
			if value := flattenAgentInfoValue(item.Value); value != "" && !filepath.IsAbs(value) {
				head.Use = value
			}
			continue
		}
		if !allowlist[item.Key] {
			continue
		}
		value := flattenAgentInfoValue(item.Value)
		if value == "" || filepath.IsAbs(value) {
			continue
		}
		extra = append(extra, tools.Information{Key: item.Key, Value: value})
	}
	raw, err := marshalAgentErrorHead(head, extra)
	if err != nil {
		return `{"error":"tool_output_failed","msg":"The transcript error could not be rendered"}` + "\n"
	}
	return string(raw) + "\n"
}

func flattenAgentInfoValue(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []string:
		var clean []string
		for _, entry := range typed {
			if entry != "" && !filepath.IsAbs(entry) {
				clean = append(clean, entry)
			}
		}
		return strings.Join(clean, ", ")
	default:
		return fmt.Sprint(value)
	}
}

func marshalAgentErrorHead(head agentErrorHead, extra []tools.Information) ([]byte, error) {
	base, err := tools.MarshalJSON(head)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return base, nil
	}
	var buf bytes.Buffer
	buf.Write(base[:len(base)-1])
	for _, item := range extra {
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		keyJSON, err := tools.MarshalJSON(item.Key)
		if err != nil {
			return nil, err
		}
		valJSON, err := tools.MarshalJSON(item.Value)
		if err != nil {
			return nil, err
		}
		buf.Write(keyJSON)
		buf.WriteByte(':')
		buf.Write(valJSON)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
