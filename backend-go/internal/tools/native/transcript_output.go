package native

import (
	"fmt"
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
	renderIndex(execution tools.ExecutionContext, page transcriptIndexPage) string
	renderDetail(execution tools.ExecutionContext, page transcriptDetailPage) string
	fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) string
}

type nativeTranscriptOutput struct {
	responseMaxBytes int64
	hidePaths        bool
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
