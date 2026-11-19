package native

import (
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

type nativeTranscriptsOutput struct{}

func (nativeTranscriptsOutput) rejectRemote() bool   { return false }
func (nativeTranscriptsOutput) defaultOwnRuns() bool { return false }

func (nativeTranscriptsOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	return buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptsFailInfoAllowlist, information...)
}

func (o nativeTranscriptsOutput) render(_ tools.ExecutionContext, page transcriptsPage) tools.Result {
	return buildTranscriptsResult(page)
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
	return buildTranscriptFailResult(execution.CallID, status, code, summary, agentTranscriptsFailInfoAllowlist, information...)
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

func (o agentTranscriptsOutput) render(_ tools.ExecutionContext, page transcriptsPage) tools.Result {
	return buildTranscriptsResult(page)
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
