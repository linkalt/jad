package native

import (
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
	indexHeadReserve(execution tools.ExecutionContext, page transcriptIndexPage, identity string, startOff, endOff int64) int64
	detailHeadReserve(execution tools.ExecutionContext, selector, source, identity string, from, to transcriptStepID, part string, offset int64, total int, maxDetailBytes int64) int64
	renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) tools.Result
	renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) tools.Result
	fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result
}

type nativeTranscriptOutput struct {
	responseMaxBytes int64
	hidePaths        bool
}

func (nativeTranscriptOutput) rejectRemote() bool { return false }

func (o nativeTranscriptOutput) indexHeadReserve(execution tools.ExecutionContext, page transcriptIndexPage, identity string, startOff, endOff int64) int64 {
	if execution.ResultFormat == tools.ResultFormatV2 {
		return agentTranscriptOutput{responseMaxBytes: o.responseMaxBytes}.indexHeadReserve(execution, page, identity, startOff, endOff)
	}
	return 0
}

func (o nativeTranscriptOutput) detailHeadReserve(execution tools.ExecutionContext, selector, source, identity string, from, to transcriptStepID, part string, offset int64, total int, maxDetailBytes int64) int64 {
	if execution.ResultFormat == tools.ResultFormatV2 {
		return agentTranscriptOutput{responseMaxBytes: o.responseMaxBytes}.detailHeadReserve(execution, selector, source, identity, from, to, part, offset, total, maxDetailBytes)
	}
	return 0
}

func (o nativeTranscriptOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	return buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptFailInfoAllowlist, information...)
}

func (o nativeTranscriptOutput) renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) tools.Result {
	var v1Opts tools.ResultOptions
	if page.empty {
		v1Opts = o.v1ResultOptions(execution, "transcript is empty", page.path, "", "", false)
	} else {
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
		v1Opts = o.v1ResultOptions(execution, header.String(), page.path, strings.Join(page.lines, "\n"), page.cursor, page.hasMore)
	}
	res, err := buildTranscriptIndexResult(o.responseMaxBytes, page)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	res.V1 = &v1Opts
	return res
}

func (o nativeTranscriptOutput) renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) tools.Result {
	label := ""
	if page.selector != "" {
		label = page.selector + ": "
	}
	spec := page.fromStep.String()
	if page.fromStep != page.toStep {
		spec += "-" + page.toStep.String()
	}
	summary := fmt.Sprintf("%sstep %s, part %s; bytes %d-%d of %d", label, spec, page.part, page.from, page.to, page.total)
	v1Opts := o.v1ResultOptions(execution, summary, page.path, page.text, page.cursor, page.cursor != "")
	res, err := buildTranscriptDetailResult(o.responseMaxBytes, page)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	res.V1 = &v1Opts
	return res
}

func (o nativeTranscriptOutput) v1ResultOptions(execution tools.ExecutionContext, summary, path, text, cursor string, cut bool) tools.ResultOptions {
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
	return tools.ResultOptions{ID: execution.CallID, Status: tools.StatusOK, Summary: summary, Information: information, Content: content}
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

func (o agentTranscriptOutput) indexHeadReserve(_ tools.ExecutionContext, page transcriptIndexPage, identity string, startOff, endOff int64) int64 {
	maxStep := strconv.FormatInt(math.MaxInt64, 10)
	page.cursor = encodeTranscriptCursor(transcriptCursor{
		Selector: page.selector,
		Source:   page.source,
		Identity: identity,
		Offset:   startOff,
		End:      endOff,
		From:     maxStep + "." + maxStep,
	})
	headLine, err := renderTranscriptHeadLine(buildTranscriptIndexHead(page, true))
	if err != nil {
		return 0
	}
	return int64(len(headLine))
}

func (o agentTranscriptOutput) detailHeadReserve(_ tools.ExecutionContext, selector, source, identity string, from, to transcriptStepID, part string, offset int64, total int, maxDetailBytes int64) int64 {
	if offset == 0 && int64(total) <= maxDetailBytes && 3+int64(total) <= o.responseMaxBytes {
		return 3
	}
	page := transcriptDetailPage{
		from:  total,
		to:    total,
		total: total,
		cursor: encodeTranscriptCursor(transcriptCursor{
			Selector: selector,
			Source:   source,
			Identity: identity,
			From:     from.String(),
			To:       to.String(),
			Part:     part,
			Bytes:    int64(total),
		}),
	}
	headLine, err := renderTranscriptHeadLine(buildTranscriptDetailHead(page, true))
	if err != nil {
		return 0
	}
	return int64(len(headLine))
}

func buildTranscriptIndexHead(page transcriptIndexPage, cut bool) []tools.Information {
	if page.empty {
		return nil
	}
	var next *agentNextRequest
	if page.cursor != "" {
		next = &agentNextRequest{
			Cursor: page.cursor,
			Role:   page.role,
			Tool:   page.toolPattern,
			Search: page.search,
		}
		if page.search != "" {
			next.Context = page.context
		}
	}
	var older *agentOlderRequest
	if page.compacted && page.source == "messages" && page.selector == "" {
		older = &agentOlderRequest{Source: "backup"}
	}
	return []tools.Information{
		{Key: "holds", Value: fmt.Sprintf("%d-%d", page.holdsFirst, page.holdsLast)},
		{Key: "next", Value: next},
		{Key: "older", Value: older},
		{Key: "cut", Value: cut},
	}
}

func buildTranscriptDetailHead(page transcriptDetailPage, cut bool) []tools.Information {
	var span string
	if page.cursor != "" || page.from > 0 {
		span = fmt.Sprintf("%d-%d/%d", page.from, page.to, page.total)
	}
	var next *agentNextRequest
	if page.cursor != "" {
		next = &agentNextRequest{Cursor: page.cursor}
	}
	return []tools.Information{
		{Key: "span", Value: span},
		{Key: "next", Value: next},
		{Key: "cut", Value: cut},
	}
}

func renderTranscriptHeadLine(head []tools.Information) (string, error) {
	return tools.Render(tools.ResultFormatV2, "", tools.Result{Head: head})
}

func applyAgentBodyBudget(body string, headNoCutLen, headWithCutLen int, responseMaxBytes int64) (string, bool) {
	if body != "" && int64(headNoCutLen)+int64(len(body)) > responseMaxBytes {
		budget := max(int(responseMaxBytes)-headWithCutLen, 0)
		if shortened := midCut(body, budget); shortened != body {
			return shortened, true
		}
	}
	return body, false
}

func buildTranscriptIndexResult(responseMaxBytes int64, page transcriptIndexPage) (tools.Result, error) {
	okMeta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}
	if page.empty {
		return tools.Result{Meta: okMeta}, nil
	}
	headNoCut := buildTranscriptIndexHead(page, false)
	headWithCut := buildTranscriptIndexHead(page, true)
	headLineNoCut, err := renderTranscriptHeadLine(headNoCut)
	if err != nil {
		return tools.Result{}, err
	}
	headLineWithCut, err := renderTranscriptHeadLine(headWithCut)
	if err != nil {
		return tools.Result{}, err
	}
	body, cut := applyAgentBodyBudget(strings.Join(page.lines, "\n"), len(headLineNoCut), len(headLineWithCut), responseMaxBytes)
	head := headNoCut
	if cut {
		head = headWithCut
	}
	return tools.Result{Head: head, Body: body, Meta: okMeta}, nil
}

func buildTranscriptDetailResult(responseMaxBytes int64, page transcriptDetailPage) (tools.Result, error) {
	headNoCut := buildTranscriptDetailHead(page, false)
	headWithCut := buildTranscriptDetailHead(page, true)
	headLineNoCut, err := renderTranscriptHeadLine(headNoCut)
	if err != nil {
		return tools.Result{}, err
	}
	headLineWithCut, err := renderTranscriptHeadLine(headWithCut)
	if err != nil {
		return tools.Result{}, err
	}
	body, cut := applyAgentBodyBudget(page.text, len(headLineNoCut), len(headLineWithCut), responseMaxBytes)
	head := headNoCut
	if cut {
		head = headWithCut
	}
	return tools.Result{
		Head: head,
		Body: body,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}, nil
}

func (o agentTranscriptOutput) renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) tools.Result {
	res, err := buildTranscriptIndexResult(o.responseMaxBytes, page)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	rendered, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	return tools.Result{Body: rendered, PreRendered: true, Meta: res.Meta}
}

func (o agentTranscriptOutput) renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) tools.Result {
	res, err := buildTranscriptDetailResult(o.responseMaxBytes, page)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	rendered, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return o.fail(execution, tools.StatusError, "tool_output_failed", "The transcript could not be rendered")
	}
	return tools.Result{Body: rendered, PreRendered: true, Meta: res.Meta}
}

func (o agentTranscriptOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptFailInfoAllowlist, information...)
	rendered, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return tools.Result{
			Body:        `{"error":"tool_output_failed","msg":"The transcript error could not be rendered"}` + "\n",
			PreRendered: true,
			Meta:        tools.ToolMeta{V: 1, OK: false, Code: "tool_output_failed", Status: tools.StatusError},
		}
	}
	return tools.Result{Body: rendered, PreRendered: true, Meta: res.Meta}
}

func filterAgentFailInfo(allowlist map[string]bool, information ...tools.Information) []tools.Information {
	if len(information) == 0 {
		return nil
	}
	var useValue string
	hasUse := false
	seen := make(map[string]bool, len(information))
	var extra []tools.Information
	for _, item := range information {
		if item.Key == "error_type" || item.Key == "error_code" || !allowlist[item.Key] {
			continue
		}
		if seen[item.Key] {
			continue
		}
		value := flattenAgentInfoValue(item.Value)
		if value == "" || filepath.IsAbs(value) {
			continue
		}
		seen[item.Key] = true
		if item.Key == "use" {
			useValue = value
			hasUse = true
			continue
		}
		extra = append(extra, tools.Information{Key: item.Key, Value: value})
	}
	if !hasUse {
		return extra
	}
	out := make([]tools.Information, 0, 1+len(extra))
	out = append(out, tools.Information{Key: "use", Value: useValue})
	out = append(out, extra...)
	return out
}

func buildTranscriptFailResult(callID string, status tools.Status, code, summary string, allowlist map[string]bool, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult(callID, status, code, summary, information...)
	res.Msg = summary
	res.Head = filterAgentFailInfo(allowlist, information...)
	return res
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
