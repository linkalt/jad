package native

import (
	"fmt"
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
	render(execution tools.ExecutionContext, page transcriptsPage) string
	fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) string
}

type nativeTranscriptsOutput struct {
	hidePaths bool
}

func (nativeTranscriptsOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) string {
	return tools.ExecutionError(execution.CallID, status, code, summary, information...)
}

func (o nativeTranscriptsOutput) render(execution tools.ExecutionContext, page transcriptsPage) string {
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
	result, err := tools.RenderToolResult(options)
	if err != nil {
		return o.fail(execution, tools.StatusError, "list_failed", "The result could not be rendered", tools.Information{Key: "system_error", Value: err.Error()})
	}
	return result
}
