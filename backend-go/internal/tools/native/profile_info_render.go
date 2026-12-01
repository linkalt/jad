package native

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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
// body; a result over it is cut (profileInfoBounded).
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
		writeProfileStatus(&body, inspection)
		profileInfoLine(&body, "cwd", profileInfoOptionalQuote(detail.CWD))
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
	writeProfileStatus(&body, inspection)
	tokens := "null"
	if inspection.ContextTokens != nil {
		tokens = strconv.FormatInt(*inspection.ContextTokens, 10)
	}
	profileInfoLine(&body, "current input tokens", tokens)
	return profileInfoBounded(profileDetailUnavailable("full detail is only for your own profile", body.String()), maxBytes)
}

// writeProfileStatus writes the status line and, when the inspection knows them, the times of
// the run it describes.
func writeProfileStatus(body *strings.Builder, inspection ProfileInspection) {
	profileInfoLine(body, "status", profileInfoStatus(inspection.Status))
	if inspection.StatusStartedAt != "" {
		profileInfoLine(body, "status started at", profileInfoQuote(inspection.StatusStartedAt))
	}
	if inspection.StatusFinishedAt != "" {
		profileInfoLine(body, "status finished at", profileInfoQuote(inspection.StatusFinishedAt))
	}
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

// profileInfoCutMarker ends a body that was cut to response_max_bytes. A budget too small for it
// gets the cut text alone: cut: true says the body is not whole.
const profileInfoCutMarker = "\n[cut: over response_max_bytes]"

// profileInfoBounded is res, or res with its body cut when the body's UTF-8 bytes (text, quoting
// and fence included) exceed maxBytes. The cut keeps whole characters, ends with the cut marker and
// is never longer than maxBytes; the result keeps its meta, error code and message, and its head
// gains cut: true, the original bytes and max_bytes.
func profileInfoBounded(res tools.Result, maxBytes int64) tools.Result {
	size := len(res.Body)
	maxBytes = max(maxBytes, 0)
	if int64(size) <= maxBytes {
		return res
	}
	marker := profileInfoCutMarker
	if int64(len(marker)) > maxBytes {
		marker = ""
	}
	keep := int(maxBytes) - len(marker)
	// keep < size: back off to the start of a character so no code point is split.
	for keep > 0 && !utf8.RuneStart(res.Body[keep]) {
		keep--
	}
	res.Body = res.Body[:keep] + marker
	res.Head = append(slices.Clone(res.Head), tools.Information{Key: "cut", Value: true}, tools.Information{Key: "bytes", Value: size}, tools.Information{Key: "max_bytes", Value: maxBytes})
	return res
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

// profileConfigSeparators are the line separators a valid JSON string may hold raw (U+0085,
// U+2028, U+2029), each with the JSON escape that stands for the same character.
var profileConfigSeparators = [][2]string{{"\u0085", `\u0085`}, {"\u2028", `\u2028`}, {"\u2029", `\u2029`}}

// compactProfileConfig is the stored profile object as compact JSON on one line, numbers and
// strings as written. It fails for bytes that are not valid UTF-8 or not one JSON object, so a
// config never shapes the body. A raw separator inside a string becomes its JSON escape: the
// string keeps its value and the object its stored form, but no line break can split the block.
func compactProfileConfig(config json.RawMessage) ([]byte, bool) {
	if !utf8.Valid(config) {
		return nil, false
	}
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, config); err != nil || buffer.Len() == 0 || buffer.Bytes()[0] != '{' {
		return nil, false
	}
	compact := buffer.Bytes()
	for _, separator := range profileConfigSeparators {
		compact = bytes.ReplaceAll(compact, []byte(separator[0]), []byte(separator[1]))
	}
	return compact, true
}

// profileInfoStatus is status as a JSON string when it is one of the seven run states, else null.
func profileInfoStatus(status string) string {
	if !KnownProfileStatus(status) {
		return "null"
	}
	return profileInfoQuote(status)
}
