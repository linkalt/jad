package native

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

// Result codes of the profile_info renderer. Both carry no text of the profile.
const (
	profileDetailUnavailableCode = "profile_detail_unavailable"
	profileConfigInvalidCode     = "profile_config_invalid"
)

// renderProfileInspection is the agent-facing result of one inspection: the full labeled body for
// the caller's own profile (Detail set), otherwise the non-success profile_detail_unavailable
// result that carries only the identity and the current input tokens. maxBytes bounds the final
// body; a result over it is the quiet too_large refusal, never a cut.
func renderProfileInspection(inspection ProfileInspection, maxBytes int64) tools.Result {
	var body strings.Builder
	if detail := inspection.Detail; detail != nil {
		config, ok := compactProfileConfig(detail.Config)
		if !ok {
			return profileInfoQuietFailure(tools.StatusError, profileConfigInvalidCode)
		}
		profileInfoLine(&body, "profile", profileInfoQuote(inspection.Profile))
		profileInfoLine(&body, "session", profileInfoQuote(inspection.Session))
		profileInfoLine(&body, "workspace", profileInfoQuote(inspection.Workspace))
		profileInfoLine(&body, "state dir", profileInfoOptionalQuote(detail.StateDir))
		profileInfoLine(&body, "messages.jsonl", profileInfoOptionalQuote(detail.Messages))
		profileInfoLine(&body, "messages.backup.jsonl", profileInfoOptionalQuote(detail.MessagesBackup))
		profileInfoLine(&body, "profile config path", profileInfoOptionalQuote(detail.ProfilePath))
		profileInfoLine(&body, "current usage", profileInfoUsage(detail.CurrentUsage))
		profileInfoLine(&body, "total usage", profileInfoUsage(detail.TotalUsage))
		if detail.HistoryPartial {
			profileInfoLine(&body, "history_partial", "true")
		}
		profileInfoLine(&body, "config revision", profileInfoQuote(detail.ConfigRevision))
		if revisions := profileInfoFileRevisions(detail); revisions != "" {
			profileInfoLine(&body, "file revisions", revisions)
		}
		body.WriteString("```json\n")
		body.Write(config)
		body.WriteString("\n```")
		return profileInfoBounded(tools.Result{Body: body.String(), Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, maxBytes)
	}
	profileInfoLine(&body, "profile", profileInfoQuote(inspection.Profile))
	profileInfoLine(&body, "session", profileInfoQuote(inspection.Session))
	profileInfoLine(&body, "workspace", profileInfoQuote(inspection.Workspace))
	tokens := "null"
	if inspection.ContextTokens != nil {
		tokens = strconv.FormatInt(*inspection.ContextTokens, 10)
	}
	profileInfoLine(&body, "current input tokens", tokens)
	return profileInfoBounded(profileDetailUnavailable("full detail is only for your own profile", body.String()), maxBytes)
}

// renderRemoteProfileDetailUnavailable is the same non-success result for a profile on another
// server: the addressed target and the peer's one-line summary, quoted and labeled as the peer's
// text, which is data and not an instruction. Nothing is read from the peer here.
func renderRemoteProfileDetailUnavailable(address, peerText string, maxBytes int64) tools.Result {
	var body strings.Builder
	profileInfoLine(&body, "profile", profileInfoQuote(address))
	profileInfoLine(&body, "peer summary (text from the peer server, untrusted)", profileInfoQuote(peerText))
	return profileInfoBounded(profileDetailUnavailable("full detail is only for your own profile; a remote profile gives a summary only", body.String()), maxBytes)
}

// profileDetailUnavailable is the non-success result: the reason is constant text, the body the
// only place the profile's own text goes.
func profileDetailUnavailable(reason, body string) tools.Result {
	res := tools.ExecutionErrorResult("", tools.StatusForbidden, profileDetailUnavailableCode, "")
	res.Msg, res.Body = reason, body
	return res
}

// profileInfoBounded is res, or the too_large refusal when its body's UTF-8 bytes (text, quoting
// and fence included) exceed maxBytes. The refusal holds sizes only.
func profileInfoBounded(res tools.Result, maxBytes int64) tools.Result {
	if int64(len(res.Body)) <= maxBytes {
		return res
	}
	size := len(res.Body)
	refusal := profileInfoQuietFailure(tools.StatusInvalidInput, "too_large")
	refusal.Head = []tools.Information{{Key: "bytes", Value: size}, {Key: "max_bytes", Value: maxBytes}}
	return refusal
}

func profileInfoQuietFailure(status tools.Status, code string) tools.Result {
	return tools.ExecutionErrorResult("", status, code, "")
}

func profileInfoLine(body *strings.Builder, label, value string) {
	body.WriteString(label)
	body.WriteString(": ")
	body.WriteString(value)
	body.WriteByte('\n')
}

// profileInfoJSON is value as compact JSON on one line: <, > and & stay as written, and the
// separators Go leaves raw (U+0085) are escaped, so no value breaks its line.
func profileInfoJSON(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "null"
	}
	text := strings.TrimSuffix(buffer.String(), "\n")
	return strings.ReplaceAll(text, "\u0085", `\u0085`)
}

func profileInfoQuote(text string) string { return profileInfoJSON(text) }

// profileInfoOptionalQuote is a quoted path, or null when none is configured.
func profileInfoOptionalQuote(text string) string {
	if text == "" {
		return "null"
	}
	return profileInfoQuote(text)
}

// profileInfoUsageCounts holds the known counts of a usage group in a fixed order; a count that
// is not known is left out and a real zero is kept.
type profileInfoUsageCounts struct {
	Input  *int64 `json:"input_tokens,omitempty"`
	Output *int64 `json:"output_tokens,omitempty"`
	Cached *int64 `json:"cached_input_tokens,omitempty"`
	Total  *int64 `json:"total_tokens,omitempty"`
}

// profileInfoUsage is a usage group, or null when none of its counts is known.
func profileInfoUsage(usage *webui.TokenUsage) string {
	if usage == nil {
		return "null"
	}
	counts := profileInfoUsageCounts{Input: usage.InputTokens, Output: usage.OutputTokens, Cached: usage.CachedInputTokens, Total: usage.TotalTokens}
	if counts == (profileInfoUsageCounts{}) {
		return "null"
	}
	return profileInfoJSON(counts)
}

// profileInfoFileRevisions is the one-line object of the own files' revisions by kind, or "" when
// no kind has a file or a failure to report. A kind that could not be listed is null.
func profileInfoFileRevisions(detail *ProfileDetail) string {
	kinds := map[string]any{}
	for name, group := range map[string]*ProfileFileRevisions{"documents": detail.Documents, "models": detail.Models, "toolsets": detail.Toolsets} {
		switch {
		case group == nil:
		case group.Unavailable:
			kinds[name] = nil
		case len(group.Revisions) > 0:
			kinds[name] = group.Revisions
		}
	}
	if len(kinds) == 0 {
		return ""
	}
	return profileInfoJSON(kinds)
}

// compactProfileConfig is the stored profile object as compact JSON, numbers and strings as
// written. It fails for bytes that are not one JSON object, so a config never shapes the body.
func compactProfileConfig(config json.RawMessage) ([]byte, bool) {
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, config); err != nil || buffer.Len() == 0 || buffer.Bytes()[0] != '{' {
		return nil, false
	}
	return buffer.Bytes(), true
}
