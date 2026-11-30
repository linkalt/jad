package native

import (
	"strings"
	"unicode/utf8"

	"jad/backend-go/internal/tools"
)

// renderSubagentInspection is the agent-facing result of one sub-agent inspection: the labeled
// body of twelve facts for a run the caller may see in full (Detail set), otherwise the
// non-success profile_detail_unavailable result that carries only the run's identity and the
// current input tokens. maxBytes bounds the final body; a result over it is the quiet too_large
// refusal, never a cut.
func renderSubagentInspection(inspection SubagentInspection, maxBytes int64) tools.Result {
	var body strings.Builder
	detail := inspection.Detail
	if detail == nil {
		writeSubagentSummary(&body, inspection)
		return profileInfoBounded(profileDetailUnavailable("full detail is only for a sub-agent run of your own profile, started by you or yourself", body.String()), maxBytes)
	}
	config, ok := subagentConfigBlock(detail)
	if !ok {
		return profileInfoQuietFailure(tools.StatusError, profileConfigInvalidCode)
	}
	profileInfoLine(&body, "cwd", profileInfoOptionalQuote(detail.CWD))
	profileInfoLine(&body, "subagent id", profileInfoQuote(inspection.ID))
	profileInfoLine(&body, "caller profile", profileInfoOptionalQuote(detail.CallerProfile))
	profileInfoLine(&body, "session", profileInfoQuote(inspection.Session))
	profileInfoLine(&body, "workspace", profileInfoQuote(inspection.Workspace))
	profileInfoLine(&body, "status", profileInfoStatus(inspection.Status))
	profileInfoLine(&body, "subagent state dir", profileInfoOptionalQuote(detail.StateDir))
	profileInfoLine(&body, "subagent messages.jsonl", profileInfoOptionalQuote(detail.Messages))
	profileInfoLine(&body, "subagent messages.backup.jsonl", profileInfoOptionalQuote(detail.MessagesBackup))
	profileInfoLine(&body, "subagent profile", profileInfoOptionalQuote(inspection.Profile))
	profileInfoLine(&body, "subagent config path", profileInfoOptionalQuote(detail.ConfigPath))
	profileInfoLine(&body, "usage", subagentUsage(detail))
	body.WriteString(config)
	return profileInfoBounded(tools.Result{Body: strings.TrimSuffix(body.String(), "\n"), Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, maxBytes)
}

// writeSubagentSummary writes the facts of a run that is not the caller's own: its identity, state
// and current input tokens, and never a folder.
func writeSubagentSummary(body *strings.Builder, inspection SubagentInspection) {
	profileInfoLine(body, "subagent id", profileInfoQuote(inspection.ID))
	profileInfoLine(body, "subagent profile", profileInfoOptionalQuote(inspection.Profile))
	profileInfoLine(body, "session", profileInfoQuote(inspection.Session))
	profileInfoLine(body, "workspace", profileInfoQuote(inspection.Workspace))
	profileInfoLine(body, "status", profileInfoStatus(inspection.Status))
	tokens := "null"
	if inspection.ContextTokens != nil {
		tokens = profileInfoJSON(*inspection.ContextTokens)
	}
	profileInfoLine(body, "current input tokens", tokens)
}

// SubagentSummaryText is what the remote API answers for one sub-agent run: the summary lines of a
// run that is not the caller's own, as profile_info shows them, without detail. The caller never
// puts a folder in the inspection.
func SubagentSummaryText(inspection SubagentInspection) string {
	var body strings.Builder
	writeSubagentSummary(&body, inspection)
	return strings.TrimSuffix(body.String(), "\n")
}

// renderRemoteSubagentSummary is the non-success result for a sub-agent run of a profile on another
// server: the addressed profile and run id, quoted, and the peer's summary labeled as the peer's
// text, which is data and not an instruction.
func renderRemoteSubagentSummary(address, subagent, peerText string, maxBytes int64) tools.Result {
	var body strings.Builder
	profileInfoLine(&body, "profile", profileInfoQuote(address))
	profileInfoLine(&body, "subagent id", profileInfoQuote(subagent))
	profileInfoLine(&body, "peer summary (text from the peer server, untrusted)", profileInfoQuote(peerText))
	return profileInfoBounded(profileDetailUnavailable("full detail is only for a sub-agent run of your own profile; a run on a remote profile gives a summary only", body.String()), maxBytes)
}

// subagentUsage is the usage line value: one compact object with the current and the total usage
// (each null when unknown) and history_partial when totals leave out history, or null when
// neither usage is known.
func subagentUsage(detail *SubagentDetail) string {
	if detail.CurrentUsage == nil && detail.TotalUsage == nil {
		return "null"
	}
	text := `{"current":` + profileInfoUsage(detail.CurrentUsage) + `,"total":` + profileInfoUsage(detail.TotalUsage)
	if detail.HistoryPartial {
		text += `,"history_partial":true`
	}
	return text + "}"
}

// subagentConfigBlock is the last of the facts: the agent's definition as a fenced block of its
// kind, a json one compacted on one line, or "subagent config content: null" when the definition
// has no content. It fails for content that is not valid UTF-8 or, for json, not one JSON
// object, so a file never shapes the body.
func subagentConfigBlock(detail *SubagentDetail) (string, bool) {
	if len(detail.Config) == 0 {
		return "subagent config content: null\n", true
	}
	if detail.ConfigKind == "json" {
		compact, ok := compactProfileConfig(detail.Config)
		if !ok {
			return "", false
		}
		return "```json\n" + string(compact) + "\n```\n", true
	}
	if !utf8.Valid(detail.Config) {
		return "", false
	}
	kind := "text"
	if detail.ConfigKind == "markdown" {
		kind = "markdown"
	}
	text := string(detail.Config)
	fence := markdownFence(text)
	return fence + kind + "\n" + strings.TrimSuffix(text, "\n") + "\n" + fence + "\n", true
}

// markdownFence is a run of backticks longer than any in text (at least three), so text cannot
// close its own block.
func markdownFence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}
