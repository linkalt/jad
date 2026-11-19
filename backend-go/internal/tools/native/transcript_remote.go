package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

// remoteReader is what transcript and transcripts know about remotes: whether the switch is on,
// the remote entries they may use and the folder those live in.
type remoteReader struct {
	allow     bool
	names     []string
	directory *remote.Directory
}

// transcriptRemoteKeys are the inputs of transcript that are forwarded to the remote's own tool.
var transcriptRemoteKeys = []string{"turns", "source", "role", "tool", "search", "context", "step", "part"}

// transcriptsRemoteKeys are the same for transcripts.
var transcriptsRemoteKeys = []string{"status", "limit"}

func (r remoteReader) permits(name string) bool {
	for _, allowed := range r.names {
		if allowed == name {
			return true
		}
	}
	return false
}

// remoteRead is one call to a remote: the tool to run there, the remote's name and what to ask.
type remoteRead struct {
	tool, name string
	query      url.Values
}

// remoteShapes are the forms of a remote path per tool: kind, parts without the session and
// parts with it (the session is always written). A path: is never read on a remote.
var remoteShapes = map[string]map[string][2]int{
	"transcript":  {"profile": {2, 3}, "subagent": {3, 4}},
	"transcripts": {"profile": {2, 3}, "session": {1, 1}},
}

// bindingPathForms are the forms in the workspace layout: the binding is the workspace, so the
// session is always bare and always written.
const bindingPathForms = "remote:<binding>/profile:<session>/<category>/<name>, remote:<binding>/subagent:<session>/<category>/<name>/<run id>"

// selector turns "remote:<name>/<rest>" into the name and the remote's own path, after the
// switch, the allow-list of this tool and the entry's profile globs. An empty rest lists the
// default session (transcripts only).
func (r remoteReader) selector(tool, reference string) (path string, failure *remoteFailure) {
	invalid := func(text string) (string, *remoteFailure) {
		return "", &remoteFailure{status: tools.StatusInvalidInput, code: "bad_remote_reference", text: text}
	}
	forms := bindingPathForms
	name, rest, _ := remote.Split(reference)
	if !remote.NamePattern.MatchString(name) {
		return invalid("a remote path is " + forms)
	}
	if failure := r.check(name); failure != nil {
		return "", failure
	}
	entry, err := r.directory.Entry(name)
	if err != nil {
		return "", &remoteFailure{status: tools.StatusError, code: "remote_unavailable", text: remoteProblem(name, err)}
	}
	if rest == "" {
		return invalid(fmt.Sprintf("name what to read on remote %s: %s", name, forms))
	}
	kind, body, found := strings.Cut(rest, ":")
	shape, known := remoteShapes[tool][kind]
	parts := strings.Split(body, "/")
	if !found || !known || len(parts) < shape[0] || len(parts) > shape[1] {
		return invalid("a remote path is " + forms + "; path: is never read on a remote")
	}
	if len(parts) == shape[0] && shape[0] != shape[1] {
		return invalid("a remote path is " + forms + ": the session is always written")
	}
	for index, part := range parts {
		valid := remote.NamePattern.MatchString(part)
		switch {
		case index == 0:
			valid = remote.SessionPattern.MatchString(part)
		case kind == "subagent" && index == 3:
			valid = transcriptRunID.MatchString(part)
		}
		if !valid {
			return invalid("a remote path is " + forms + " with plain names")
		}
	}
	if kind != "session" && !entry.Allows(parts[1]+"/"+parts[2]) {
		return "", &remoteFailure{status: tools.StatusForbidden, code: "remote_not_allowed", text: fmt.Sprintf("Profile %s/%s is not among the profiles this session may reach on remote %s", parts[1], parts[2], name)}
	}
	// The binding is the workspace: the server is asked for <workspace>:<session>.
	parts[0] = entry.WireSession(parts[0])
	return kind + ":" + strings.Join(parts, "/"), nil
}

// check refuses a remote the switch or the allow-list does not give.
func (r remoteReader) check(name string) *remoteFailure {
	if !r.allow || len(r.names) == 0 || r.directory == nil {
		return &remoteFailure{status: tools.StatusForbidden, code: "remote_disabled", text: "Reading another JAD server is off: set allow_remote and remotes in this tool's settings"}
	}
	if !r.permits(name) {
		return &remoteFailure{status: tools.StatusInvalidInput, code: "unknown_remote", text: fmt.Sprintf("Remote %s is not available to this tool (available: %s)", name, strings.Join(r.names, ", "))}
	}
	return nil
}

// remoteFailure is a rendered-to-be failure of a remote read; it never carries a secret.
type remoteFailure struct {
	status tools.Status
	code   string
	text   string
}

func (f *remoteFailure) result(callID string) tools.Result {
	res := tools.ExecutionErrorResult(callID, f.status, f.code, f.text)
	res.Msg = f.text
	return res
}

// remoteCursor is the cursor text a remote's cursor is wrapped in, so the next call knows where
// to send it: remote:<name>/<cursor>.
func remoteCursor(name, cursor string) string { return remote.Prefix + name + "/" + cursor }

// splitRemoteCursor reads a wrapped cursor; ok is false when text is not one.
func splitRemoteCursor(text string) (name, cursor string, ok bool) {
	name, rest, found := remote.Split(text)
	if !found || rest == "" || !remote.NamePattern.MatchString(name) || strings.ContainsAny(rest, "/:") {
		return "", "", false
	}
	return name, rest, true
}

type remoteWireFormat int

const (
	wirePlain remoteWireFormat = iota
	wireV1
	wireV2
)

func jsonRawNonEmptyString(raw json.RawMessage) bool {
	var text string
	return len(raw) > 0 && json.Unmarshal(raw, &text) == nil && text != ""
}

func detectRemoteWireFormat(output string) (kind remoteWireFormat, head map[string]json.RawMessage, rest string) {
	firstLine, rest, _ := strings.Cut(output, "\n")
	if strings.HasPrefix(firstLine, "{") && json.Unmarshal([]byte(firstLine), &head) == nil && head != nil {
		if jsonRawNonEmptyString(head["id"]) && jsonRawNonEmptyString(head["status"]) {
			return wireV1, head, rest
		}
		if jsonRawNonEmptyString(head["status"]) && (strings.Contains(rest, "\n--- CONTENT ") || strings.Contains(rest, "--- INFORMATION ---")) {
			return wireV1, head, rest
		}
		return wireV2, head, rest
	}
	if strings.Contains(output, "\n--- CONTENT ") || strings.Contains(output, "--- INFORMATION ---") {
		return wireV1, nil, ""
	}
	return wirePlain, nil, ""
}

// read runs the call on the remote and returns its result in the local execution's format with
// paths and cursors rewritten so they remain usable here.
func (r remoteReader) read(ctx context.Context, execution tools.ExecutionContext, call remoteRead, hops, contentMax int) tools.Result {
	execErr := func(status tools.Status, code, summary string) tools.Result {
		res := tools.ExecutionErrorResult(execution.CallID, status, code, summary)
		res.Msg = summary
		return res
	}
	client, err := r.directory.Client(call.name)
	if err != nil {
		return execErr(tools.StatusError, "remote_unavailable", remoteProblem(call.name, err))
	}
	output, err := client.ReadTranscript(ctx, call.tool, call.query, hops)
	if err != nil {
		return remoteReadErrorResult(execution.CallID, call.name, err)
	}
	workspace := ""
	if entry, err := r.directory.Entry(call.name); err == nil {
		workspace = entry.Workspace
	}
	kind, head, rest := detectRemoteWireFormat(output)
	switch kind {
	case wireV1:
		rewrittenV1 := rewriteRemoteV1(output, call.name, workspace, contentMax)
		parsed := parseV1RemoteOutput(rewrittenV1)
		if execution.ResultFormat != tools.ResultFormatV2 {
			meta := tools.ToolMeta{
				V:      1,
				OK:     parsed.status == tools.StatusOK,
				Code:   parsed.errorCode,
				Status: parsed.status,
			}
			return tools.Result{Body: rewrittenV1, PreRendered: true, Meta: meta}
		}
		if parsed.status != tools.StatusOK {
			errCode := parsed.errorCode
			if errCode == "" {
				errCode = "remote_failed"
			}
			allowlist := agentTranscriptFailInfoAllowlist
			if call.tool == "transcripts" {
				allowlist = agentTranscriptsFailInfoAllowlist
			}
			return tools.Result{
				Error: errCode,
				Msg:   parsed.summary,
				Head:  filterAgentFailInfo(allowlist, parsed.info...),
				Meta:  tools.ToolMeta{V: 1, OK: false, Code: errCode, Status: parsed.status},
			}
		}
		var v2Head []tools.Information
		if parsed.cursor != "" {
			v2Head = append(v2Head, tools.Information{Key: "next", Value: map[string]any{"cursor": parsed.cursor}})
		}
		body := parsed.body
		if call.tool == "transcript" {
			if parsed.truncated && (parsed.cursor == "" || strings.Contains(body, "…+")) {
				v2Head = append(v2Head, tools.Information{Key: "cut", Value: true})
			}
		} else {
			if firstBodyLine, restBody, hasNL := strings.Cut(body, "\n"); hasNL && (firstBodyLine == transcriptsLegend || firstBodyLine == transcriptsLegendNoFile) {
				body = restBody
			} else if body == transcriptsLegend || body == transcriptsLegendNoFile {
				body = ""
			}
			var warn []string
			if parsed.hidden != "" {
				warn = append(warn, "hidden:"+parsed.hidden)
			}
			if parsed.skipped != "" {
				warn = append(warn, "skipped:"+parsed.skipped)
			}
			if parsed.truncated {
				warn = append(warn, "truncated")
			}
			if len(warn) > 0 {
				v2Head = append(v2Head, tools.Information{Key: "warn", Value: warn})
			}
		}
		return tools.Result{
			Head: v2Head,
			Body: body,
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}

	case wireV2:
		rewrittenHead, rewrittenBody := rewriteRemoteV2(head, rest, call.name, workspace, call.tool, contentMax)
		var errCode string
		if rawErr, hasErr := rewrittenHead["error"]; hasErr {
			_ = json.Unmarshal(rawErr, &errCode)
		}
		if execution.ResultFormat == tools.ResultFormatV2 {
			meta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}
			if errCode != "" {
				meta = tools.ToolMeta{V: 1, OK: false, Code: errCode, Status: remoteV2ErrorStatus(errCode)}
			}
			headBytes, err := tools.MarshalJSON(rewrittenHead)
			if err != nil {
				return execErr(tools.StatusError, "remote_failed", err.Error())
			}
			return tools.Result{
				Body:        string(headBytes) + "\n" + rewrittenBody,
				PreRendered: true,
				Meta:        meta,
			}
		}
		if errCode != "" {
			var msg string
			if rawMsg, hasMsg := rewrittenHead["msg"]; hasMsg {
				_ = json.Unmarshal(rawMsg, &msg)
			}
			if msg == "" {
				msg = errCode
			}
			return execErr(remoteV2ErrorStatus(errCode), errCode, msg)
		}
		var cursor string
		if rawNext, hasNext := rewrittenHead["next"]; hasNext {
			var nextObj struct {
				Cursor string `json:"cursor"`
			}
			if json.Unmarshal(rawNext, &nextObj) == nil {
				cursor = nextObj.Cursor
			}
		}
		var cut bool
		if rawCut, hasCut := rewrittenHead["cut"]; hasCut {
			_ = json.Unmarshal(rawCut, &cut)
		}
		var warn []string
		if rawWarn, hasWarn := rewrittenHead["warn"]; hasWarn {
			_ = json.Unmarshal(rawWarn, &warn)
		}
		var info []tools.Information
		if cursor != "" {
			info = append(info, tools.Information{Key: "cursor", Value: cursor})
		}
		if cut || cursor != "" || slices.Contains(warn, "truncated") {
			info = append(info, tools.Information{Key: "truncated", Value: true})
		}
		var content *tools.Content
		if rewrittenBody != "" {
			content = &tools.Content{Encoding: "utf8", Text: rewrittenBody}
		}
		return tools.Result{
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
			V1: &tools.ResultOptions{
				ID:          execution.CallID,
				Status:      tools.StatusOK,
				Summary:     "remote " + call.tool,
				Information: info,
				Content:     content,
			},
		}

	default:
		return tools.Result{
			Body:        output,
			PreRendered: true,
			Meta:        tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}
	}
}

type parsedV1Remote struct {
	status    tools.Status
	summary   string
	errorCode string
	cursor    string
	truncated bool
	hidden    string
	skipped   string
	info      []tools.Information
	body      string
}

func parseV1RemoteOutput(raw string) parsedV1Remote {
	var out parsedV1Remote
	firstLine, rest, _ := strings.Cut(raw, "\n")
	if strings.HasPrefix(firstLine, "{") {
		var header struct {
			Status  tools.Status `json:"status"`
			Summary string       `json:"summary"`
		}
		if json.Unmarshal([]byte(firstLine), &header) == nil {
			out.status = header.Status
			out.summary = header.Summary
		}
	}
	if out.status == "" {
		out.status = tools.StatusOK
	}
	infoPart := rest
	if before, after, hasContent := strings.Cut(rest, "\n--- CONTENT "); hasContent {
		infoPart = before
		if end := strings.LastIndex(after, "\n--- END CONTENT "); end >= 0 {
			if _, body, ok := strings.Cut(after[:end], "\n"); ok {
				out.body = body
			}
		}
	}
	if _, afterInfo, hasInfo := strings.Cut(infoPart, "--- INFORMATION ---\n"); hasInfo {
		for _, line := range strings.Split(strings.TrimSuffix(afterInfo, "\n"), "\n") {
			if line == "" {
				continue
			}
			key, val, ok := strings.Cut(line, ": ")
			if !ok {
				continue
			}
			out.info = append(out.info, tools.Information{Key: key, Value: val})
			switch key {
			case "error_code":
				out.errorCode = val
			case "cursor":
				out.cursor = val
			case "truncated":
				out.truncated = val == "true"
			case "hidden":
				countStr, _, _ := strings.Cut(val, " ")
				if _, err := strconv.Atoi(countStr); err == nil {
					out.hidden = countStr
				}
			case "skipped":
				countStr, _, _ := strings.Cut(val, " ")
				if _, err := strconv.Atoi(countStr); err == nil {
					out.skipped = countStr
				}
			}
		}
	}
	return out
}

func remoteV2ErrorStatus(code string) tools.Status {
	switch code {
	case "no_transcript", "no_such_turns", "no_such_step", "no_such_run", "no_such_profile", "no_transcript_yet", "no_such_session", "not_found":
		return tools.StatusNotFound
	case "transcript_children_denied", "transcripts_children_denied", "transcript_path_disabled",
		"transcript_subagent_denied", "transcript_session_denied", "transcripts_session_denied",
		"transcript_profile_denied", "transcripts_profile_denied", "reasoning_denied",
		"path_denied", "path_forbidden", "path_outside_workspace", "path_outside_agent_paths", "symlink_outside_workspace",
		"remote_not_allowed", "remote_disabled", "remote_forbidden", "remote_unauthorized", "forbidden":
		return tools.StatusForbidden
	case "remote_unavailable_in_exec", "conflicting_selectors", "invalid_step", "invalid_tool_pattern",
		"invalid_cursor", "invalid_turns", "invalid_input", "invalid_path", "not_a_transcript",
		"profiles_moved", "too_many", "bad_remote_reference", "unknown_remote", "validation_failed":
		return tools.StatusInvalidInput
	default:
		return tools.StatusError
	}
}

func remoteReadErrorResult(callID, name string, err error) tools.Result {
	execErr := func(status tools.Status, code, summary string) tools.Result {
		res := tools.ExecutionErrorResult(callID, status, code, summary)
		res.Msg = summary
		return res
	}
	var failure *remote.Error
	switch {
	case errors.As(err, &failure):
		switch {
		case failure.Code == "forbidden" || failure.Status == http.StatusForbidden:
			return execErr(tools.StatusForbidden, "remote_forbidden", fmt.Sprintf("Remote %s refused: its token may not read transcripts there", name))
		case failure.Code == "unauthorized" || failure.Status == http.StatusUnauthorized:
			return execErr(tools.StatusForbidden, "remote_unauthorized", fmt.Sprintf("Remote %s did not accept this server's token", name))
		case failure.Code == "remote_hop_limit":
			return execErr(tools.StatusError, "remote_hop_limit", fmt.Sprintf("Remote %s refused: the request has passed through too many JAD servers", name))
		case failure.Code == "no_session":
			return execErr(tools.StatusNotFound, "no_such_session", fmt.Sprintf("Remote %s has no such session", name))
		}
		return execErr(tools.StatusError, "remote_failed", failure.Error())
	case errors.Is(err, remote.ErrRedirect), errors.Is(err, remote.ErrResponseTooLarge):
		return execErr(tools.StatusError, "remote_failed", err.Error())
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return execErr(tools.StatusError, "remote_timeout", fmt.Sprintf("Reading from remote %s took too long or was cancelled", name))
	}
	return execErr(tools.StatusError, "remote_unreachable", err.Error())
}

// rewriteRemoteOutput makes what the remote's tool printed usable here: the paths a line gives
// and the cursor get the remote:<name>/ prefix, and the content is cut to contentMax bytes.
// The text is the remote's and is only data; just these line shapes are touched.
func rewriteRemoteOutput(output, name, workspace string, contentMax int) string {
	return rewriteRemoteOutputForTool(output, name, workspace, "transcripts", contentMax)
}

func rewriteRemoteOutputForTool(output, name, workspace, tool string, contentMax int) string {
	kind, head, rest := detectRemoteWireFormat(output)
	switch kind {
	case wireV1:
		return rewriteRemoteV1(output, name, workspace, contentMax)
	case wireV2:
		rewrittenHead, rewrittenBody := rewriteRemoteV2(head, rest, name, workspace, tool, contentMax)
		headBytes, err := tools.MarshalJSON(rewrittenHead)
		if err != nil {
			return output
		}
		return string(headBytes) + "\n" + rewrittenBody
	default:
		return output
	}
}

func rewriteRemoteSelector(selector, prefix, workspace string) (string, bool) {
	for _, kind := range []string{"profile:", "subagent:", "session:"} {
		if strings.HasPrefix(selector, kind) {
			rest := strings.TrimPrefix(selector, kind)
			if workspace != "" {
				rest = strings.TrimPrefix(rest, workspace+":")
			}
			return prefix + kind + rest, true
		}
	}
	return selector, false
}

func rewriteRemoteV2(head map[string]json.RawMessage, body, name, workspace, tool string, contentMax int) (map[string]json.RawMessage, string) {
	prefix := remote.Prefix + name + "/"
	outHead := make(map[string]json.RawMessage, len(head)+1)
	for key, val := range head {
		outHead[key] = val
	}
	if rawNext, ok := outHead["next"]; ok {
		var nextObj map[string]json.RawMessage
		if json.Unmarshal(rawNext, &nextObj) == nil && nextObj != nil {
			if rawCursor, hasCursor := nextObj["cursor"]; hasCursor {
				var cursor string
				if json.Unmarshal(rawCursor, &cursor) == nil && cursor != "" {
					if cursorBytes, err := tools.MarshalJSON(remoteCursor(name, cursor)); err == nil {
						nextObj["cursor"] = cursorBytes
						if nextBytes, err := tools.MarshalJSON(nextObj); err == nil {
							outHead["next"] = nextBytes
						}
					}
				}
			}
		}
	}
	if tool == "transcripts" && body != "" {
		rows := strings.Split(body, "\n")
		for i, row := range rows {
			firstTok, restTok, hasSpace := strings.Cut(row, " ")
			if rewritten, ok := rewriteRemoteSelector(firstTok, prefix, workspace); ok {
				if hasSpace {
					rows[i] = rewritten + " " + restTok
				} else {
					rows[i] = rewritten
				}
				continue
			}
			if before, after, found := strings.Cut(row, " | path "); found {
				path, rest, more := strings.Cut(after, " | ")
				if rewritten, ok := rewriteRemoteSelector(path, prefix, workspace); ok {
					newRow := before + " | path " + rewritten
					if more {
						newRow += " | " + rest
					}
					rows[i] = newRow
				}
			}
		}
		body = strings.Join(rows, "\n")
	}
	if contentMax > 0 && len(body) > contentMax {
		body = midCut(body, contentMax)
		outHead["cut"] = json.RawMessage("true")
	}
	return outHead, body
}

func rewriteRemoteV1(output, name, workspace string, contentMax int) string {
	prefix := remote.Prefix + name + "/"
	head, content, hasContent := strings.Cut(output, "\n--- CONTENT ")
	lines := strings.Split(head, "\n")
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "cursor: "):
			lines[i] = "cursor: " + remoteCursor(name, strings.TrimPrefix(line, "cursor: "))
		case i == 0 && strings.HasPrefix(line, `{"id":`):
			for _, kind := range []string{"profile:", "subagent:", "session:"} {
				lines[i] = strings.Replace(lines[i], `"summary":"`+kind, `"summary":"`+prefix+kind, 1)
			}
			if workspace != "" {
				for _, kind := range []string{"profile:", "subagent:", "session:"} {
					lines[i] = strings.Replace(lines[i], prefix+kind+workspace+":", prefix+kind, 1)
				}
			}
		}
	}
	head = strings.Join(lines, "\n")
	if !hasContent {
		return head
	}
	end := strings.LastIndex(content, "\n--- END CONTENT ")
	if end < 0 {
		return head + "\n--- CONTENT " + content
	}
	body, tail := content[:end], content[end+len("\n--- END CONTENT "):]
	label, text, _ := strings.Cut(body, "\n")
	rows := strings.Split(text, "\n")
	for i, row := range rows {
		if before, after, found := strings.Cut(row, " | path "); found {
			path, rest, more := strings.Cut(after, " | ")
			if rewritten, ok := rewriteRemoteSelector(path, prefix, workspace); ok {
				row = before + " | path " + rewritten
				if more {
					row += " | " + rest
				}
				rows[i] = row
			}
		}
	}
	text = strings.Join(rows, "\n")
	if contentMax > 0 && len(text) > contentMax {
		text = midCut(text, contentMax)
	}
	return head + "\n--- CONTENT " + label + "\n" + text + "\n--- END CONTENT " + tail
}

// forwardRemoteArguments copies the listed keys of arguments into a query. Values are strings
// or integers by the tool's schema; anything else cannot get here.
func forwardRemoteArguments(arguments map[string]any, keys []string, query url.Values) {
	for _, key := range keys {
		switch value := arguments[key].(type) {
		case string:
			query.Set(key, value)
		case json.Number:
			query.Set(key, value.String())
		case float64:
			query.Set(key, strconv.FormatInt(int64(value), 10))
		}
	}
}

// executeRemote reads a transcript of a remote: the remote runs its own transcript tool and the
// answer comes back rendered, with the paths and the cursor prefixed remote:<name>/.
func (t *transcriptTool) executeRemote(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext, name string) tools.Result {
	query := url.Values{}
	if cursor, has := arguments["cursor"].(string); has {
		wrapped, inner, ok := splitRemoteCursor(cursor)
		if !ok || wrapped != name {
			return t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
		for _, key := range []string{"path", "turns", "step", "part"} {
			if _, given := arguments[key]; given {
				return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "A cursor already names its transcript; give only the cursor")
			}
		}
		if failure := t.remotes.check(name); failure != nil {
			return failure.result(execution.CallID)
		}
		query.Set("cursor", inner)
		if source, ok := arguments["source"].(string); ok {
			query.Set("source", source)
		}
	} else {
		selector, _ := arguments["path"].(string)
		path, failure := t.remotes.selector("transcript", selector)
		if failure != nil {
			return failure.result(execution.CallID)
		}
		query.Set("path", path)
		forwardRemoteArguments(arguments, transcriptRemoteKeys, query)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	return t.remotes.read(ctx, execution, remoteRead{tool: "transcript", name: name, query: query}, execution.RemoteHops+1, int(t.settings.ResponseMaxBytes))
}

func stringArgument(arguments map[string]any, key string) string {
	text, _ := arguments[key].(string)
	return text
}

// executeRemote lists on a remote: its own transcripts tool runs there, with the paths hidden,
// and the answer comes back with every path and the cursor prefixed remote:<name>/.
func (t *transcriptsTool) executeRemote(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext, name string) tools.Result {
	if execution.AgentDepth > 0 && !t.settings.AllowChildren {
		return t.fail(execution, tools.StatusForbidden, "transcripts_children_denied", "A sub-agent may not list transcripts: tools.extension.transcripts.allow_children is false")
	}
	query := url.Values{}
	if cursor, has := arguments["cursor"].(string); has {
		wrapped, inner, ok := splitRemoteCursor(cursor)
		if !ok || wrapped != name {
			return t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
		for _, key := range []string{"path", "filters", "status"} {
			if _, given := arguments[key]; given {
				return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "A cursor already names its listing, filters and status; give only the cursor (and limit)")
			}
		}
		if failure := t.remotes.check(name); failure != nil {
			return failure.result(execution.CallID)
		}
		query.Set("cursor", inner)
	} else {
		path, failure := t.remotes.selector("transcripts", stringArgument(arguments, "path"))
		if failure != nil {
			return failure.result(execution.CallID)
		}
		query.Set("path", path)
		if filters, ok := arguments["filters"].([]any); ok {
			for _, filter := range filters {
				if text, ok := filter.(string); ok && strings.TrimSpace(text) != "" {
					query.Add("filters", text)
				}
			}
		}
	}
	forwardRemoteArguments(arguments, transcriptsRemoteKeys[:], query)
	if _, has := arguments["cursor"]; has {
		query.Del("status")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	return t.remotes.read(ctx, execution, remoteRead{tool: "transcripts", name: name, query: query}, execution.RemoteHops+1, 0)
}
