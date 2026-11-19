package native

import (
	"fmt"
	"strconv"
	"strings"

	"jad/backend-go/internal/tools"
)

type transcriptsPage struct {
	levelKind         string
	what              string
	total             int
	afterCursor       bool
	items             []transcriptsItem
	more              bool
	cursor            string
	limit             int
	hasLimit          bool
	notes             []string
	nonpersistentRuns bool
	hidden            int
	skipped           int
}

type transcriptsOutput interface {
	rejectRemote() bool
	defaultOwnRuns() bool
	render(execution tools.ExecutionContext, page transcriptsPage) tools.Result
	fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result
}

type nativeTranscriptsOutput struct {
	hidePaths bool
}

func (nativeTranscriptsOutput) rejectRemote() bool   { return false }
func (nativeTranscriptsOutput) defaultOwnRuns() bool { return false }

func (nativeTranscriptsOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	return buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptsFailInfoAllowlist, information...)
}

func (o nativeTranscriptsOutput) render(execution tools.ExecutionContext, page transcriptsPage) tools.Result {
	summary := fmt.Sprintf("%d %s", page.total, page.what)
	if page.afterCursor || page.more {
		summary = fmt.Sprintf("%d of %d %s", len(page.items), page.total, page.what)
	}
	var lines []string
	if len(page.items) > 0 {
		if o.hidePaths {
			lines = append(lines, transcriptsLegendNoFile)
		} else {
			lines = append(lines, transcriptsLegend)
		}
		for _, item := range page.items {
			lines = append(lines, item.line)
		}
	}
	options := tools.ResultOptions{ID: execution.CallID, Status: tools.StatusOK, Summary: summary}
	for _, note := range page.notes {
		options.Information = append(options.Information, tools.Information{Key: "note", Value: note})
	}
	if page.hidden > 0 {
		options.Information = append(options.Information, tools.Information{Key: "hidden", Value: fmt.Sprintf("%d not readable by this caller (read path rules, or allow_* switches)", page.hidden)})
	}
	if page.skipped > 0 {
		options.Information = append(options.Information, tools.Information{Key: "skipped", Value: fmt.Sprintf("%d could not be read", page.skipped)})
	}
	if page.more {
		options.Information = append(options.Information,
			tools.Information{Key: "truncated", Value: true},
			tools.Information{Key: "cursor", Value: page.cursor})
	}
	if len(lines) > 0 {
		options.Content = &tools.Content{Text: strings.Join(lines, "\n")}
	}
	res := buildTranscriptsResult(page)
	res.V1 = &options
	return res
}

type agentTranscriptsOutput struct{}

type agentTranscriptsNextRequest struct {
	Cursor string `json:"cursor"`
	Limit  int    `json:"limit,omitempty"`
}

// agentTranscriptsFailInfoAllowlist enumerates every non-path Information key passed to
// transcriptsTool.fail (DD18/N23). Path-bearing keys (notably "system_error") are excluded.
var agentTranscriptsFailInfoAllowlist = map[string]bool{
	"available":        true,
	"matched":          true,
	"scan_max_entries": true,
	"use":              true,
	"valid":            true,
}

func (agentTranscriptsOutput) rejectRemote() bool   { return true }
func (agentTranscriptsOutput) defaultOwnRuns() bool { return true }

func (agentTranscriptsOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptsFailInfoAllowlist, information...)
	rendered, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return tools.Result{
			Body:        `{"error":"list_failed","msg":"The result could not be rendered"}` + "\n",
			PreRendered: true,
			Meta:        tools.ToolMeta{V: 1, OK: false, Code: "list_failed", Status: tools.StatusError},
		}
	}
	return tools.Result{Body: rendered, PreRendered: true, Meta: res.Meta}
}

func buildTranscriptsResult(page transcriptsPage) tools.Result {
	var next *agentTranscriptsNextRequest
	if page.more {
		next = &agentTranscriptsNextRequest{Cursor: page.cursor}
		if page.hasLimit {
			next.Limit = page.limit
		}
	}
	var warn []string
	if page.nonpersistentRuns {
		warn = append(warn, "nonpersistent_runs")
	}
	if page.hidden > 0 {
		warn = append(warn, "hidden:"+strconv.Itoa(page.hidden))
	}
	if page.skipped > 0 {
		warn = append(warn, "skipped:"+strconv.Itoa(page.skipped))
	}
	if page.more {
		warn = append(warn, "truncated")
	}
	lines := make([]string, 0, len(page.items))
	for _, item := range page.items {
		if page.levelKind == "sessions" {
			lines = append(lines, item.key)
			continue
		}
		lines = append(lines, formatAgentRunLine(item))
	}
	return tools.Result{
		Head: []tools.Information{
			{Key: "next", Value: next},
			{Key: "warn", Value: warn},
		},
		Body: strings.Join(lines, "\n"),
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}

func (o agentTranscriptsOutput) render(execution tools.ExecutionContext, page transcriptsPage) tools.Result {
	res := buildTranscriptsResult(page)
	rendered, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return o.fail(execution, tools.StatusError, "list_failed", "The result could not be rendered")
	}
	return tools.Result{Body: rendered, PreRendered: true, Meta: res.Meta}
}

func formatAgentRunLine(item transcriptsItem) string {
	return strings.Join([]string{
		dashIfEmpty(item.selector),
		dashIfEmpty(item.state),
		formatAgentRunSize(item),
		dashIfEmpty(item.active),
		dashIfEmpty(item.call),
		dashIfEmpty(item.agent),
	}, " ")
}

func formatAgentRunSize(item transcriptsItem) string {
	switch item.sizeKind {
	case transcriptsSizeBytes:
		return strconv.FormatInt(item.bytes, 10) + "B"
	case transcriptsSizeMissing:
		return "missing"
	case transcriptsSizeUnreadable:
		return "unreadable"
	default:
		return "-"
	}
}

func dashIfEmpty(text string) string {
	if text == "" {
		return "-"
	}
	return text
}
