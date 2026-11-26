package native

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const transcriptsToolID = "native.transcripts"

var transcriptsInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "path":{"type":"string","minLength":1,"description":"Profile path: its runs. sessions or local:<workspace>: the sessions. remote:<binding>/<session>[/<category>/<name>]."},
    "filters":{"type":"array","items":{"type":"string"},"description":"Names matching every filter, case-insensitive; * ? wildcards, else substring. Runs also match agent and parent call id."},
    "status":{"type":"string","enum":["queued","running","done","failed","timed_out","stopped","lost"],"description":"Only sub-agent runs in this state. Only with a profile path."},
    "limit":{"type":"integer","minimum":1,"description":"Most items in this response; capped by the configuration."},
    "cursor":{"type":"string","minLength":1,"description":"Continue where the previous response stopped; use the cursor it gave. Not with path, filters or status."}
  },
  "additionalProperties":false
}`)

const transcriptsDescription = "List the sub-agent runs of a profile, newest first, or the sessions. A profile path is " + sessionfs.LocalProfileForms + ". Each line gives its path and the full messages.jsonl file path (profile_transcript reads it with source file://<file>), with size and time of last activity."

// transcriptsKinds are the forms of path, as the error for a bad one lists them.
const transcriptsKinds = "sessions, local:<workspace>, " + sessionfs.LocalProfileForms

// TranscriptSessions names the sessions a listing may show to the caller (ownerKey, the
// session key of the calling run). The profile port finds the rest.
type TranscriptSessions interface {
	Sessions(ctx context.Context, ownerKey string) []string
}

// transcriptsLevel is what a call lists: the sessions (of the caller's workspace, or of the
// workspace named), the profiles of a session (an empty session is the caller's) or the
// sub-agent runs of a profile. session is the reference the port takes: bare, or
// <workspace>:<session>.
type transcriptsLevel struct {
	kind      string // "sessions", "profiles" or "runs"
	workspace string
	session   string
	profile   string
}

// text is the path that selects this level; it is what a cursor carries.
func (l transcriptsLevel) text() string {
	switch l.kind {
	case "sessions":
		if l.workspace != "" {
			return sessionfs.LocalPrefix + l.workspace
		}
		return "sessions"
	case "runs":
		return sessionfs.FormatLocalProfilePath(l.workspace, l.session, l.profile)
	}
	return sessionfs.FormatLocalSessionPath(l.workspace, l.session)
}

// parseTranscriptsPath reads the path input; ok is false for anything but the listed forms.
func parseTranscriptsPath(path string) (transcriptsLevel, bool) {
	if path == "" {
		return transcriptsLevel{kind: "profiles"}, true
	}
	if path == "sessions" {
		return transcriptsLevel{kind: "sessions"}, true
	}
	address, err := sessionfs.ParseLocalAddress(path)
	if err != nil {
		return transcriptsLevel{}, false
	}
	switch address.Kind {
	case sessionfs.LocalAddressWorkspace:
		return transcriptsLevel{kind: "sessions", workspace: address.Workspace}, true
	case sessionfs.LocalAddressSession:
		return transcriptsLevel{kind: "profiles", workspace: address.Workspace, session: address.Session}, true
	}
	return transcriptsLevel{kind: "runs", workspace: address.Workspace, session: address.Session, profile: address.Profile}, true
}

// sessionRef is the session reference of the level as the port takes it.
func (l transcriptsLevel) sessionRef() string {
	return sessionfs.LocalAddress{Workspace: l.workspace, Session: l.session}.SessionRef()
}

// transcriptsCursor continues a listing after the item (Activity, Key): items are ordered by
// Activity descending then Key ascending, so the next page is whatever sorts after that pair
// whatever was added or touched since.
type transcriptsCursor struct {
	Level    string   `json:"l"`
	Filters  []string `json:"f,omitempty"`
	Status   string   `json:"s,omitempty"`
	Activity int64    `json:"a"`
	Key      string   `json:"k"`
}

func encodeTranscriptsCursor(cursor transcriptsCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeTranscriptsCursor(text string) (transcriptsCursor, bool) {
	var cursor transcriptsCursor
	raw, err := base64.RawURLEncoding.DecodeString(text)
	return cursor, err == nil && json.Unmarshal(raw, &cursor) == nil
}

type transcriptsTool struct {
	settings sessionfs.NativeTranscriptsSettings
	own      TranscriptFiles
	profiles TranscriptProfiles
	sessions TranscriptSessions
	runs     *SubagentManager
	remotes  remoteReader
	output   transcriptsOutput
}

// NewTranscriptsTool constructs the shared transcripts tool with its internal default ID
// (native.transcripts), which the catalog replaces with the extension ID. profiles, sessions and runs find what the
// own session does not hold and may be nil; the listing then shows what it can.
func NewTranscriptsTool(settings sessionfs.NativeTranscriptsSettings, own TranscriptFiles, profiles TranscriptProfiles, sessions TranscriptSessions, runs *SubagentManager) (tools.Tool, error) {
	return NewTranscriptsToolWithRemotes(settings, own, profiles, sessions, runs, nil)
}

// NewTranscriptsToolWithRemotes is NewTranscriptsTool plus the remotes folder; it lists a remote
// only when the name is in settings.Remotes (the session's remote bindings).
func NewTranscriptsToolWithRemotes(settings sessionfs.NativeTranscriptsSettings, own TranscriptFiles, profiles TranscriptProfiles, sessions TranscriptSessions, runs *SubagentManager, remotes *remote.Directory) (tools.Tool, error) {
	return newTranscriptsTool(settings, own, profiles, sessions, runs, remoteReader{names: settings.Remotes, directory: remotes},
		nativeTranscriptsOutput{})
}

func newAgentTranscriptsTool(settings sessionfs.NativeTranscriptsSettings, own TranscriptFiles, profiles TranscriptProfiles, sessions TranscriptSessions, runs *SubagentManager) (tools.Tool, error) {
	return newTranscriptsTool(settings, own, profiles, sessions, runs, remoteReader{}, agentTranscriptsOutput{})
}

// normalizeTranscriptsArguments spells status as its enum value and reads limit as an integer,
// raised to the schema minimum of 1.
func normalizeTranscriptsArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeEnum(normalized, "status", "_")
	tools.NormalizeIntMin(normalized, "limit", 1)
	return normalized
}

func newTranscriptsTool(settings sessionfs.NativeTranscriptsSettings, own TranscriptFiles, profiles TranscriptProfiles, sessions TranscriptSessions, runs *SubagentManager, remotes remoteReader, output transcriptsOutput) (tools.Tool, error) {
	validator, err := tools.CompileSchema(transcriptsInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native transcripts schema: %w", err)
	}
	tool := &transcriptsTool{
		settings: settings,
		own:      own,
		profiles: profiles,
		sessions: sessions,
		runs:     runs,
		remotes:  remotes,
		output:   output,
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          transcriptsToolID,
			Source:      "native",
			Name:        "transcripts",
			Description: transcriptsDescription,
			InputSchema: append(json.RawMessage(nil), transcriptsInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		NormalizeArguments: normalizeTranscriptsArguments,
		ExampleOperation:   json.RawMessage(`{}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

func (t *transcriptsTool) outputStrategy() transcriptsOutput {
	if t.output != nil {
		return t.output
	}
	return nativeTranscriptsOutput{}
}

func (t *transcriptsTool) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	return t.outputStrategy().fail(execution, status, code, summary, information...)
}

// transcriptsRequest is a call after its input was checked.
type transcriptsRequest struct {
	level    transcriptsLevel
	filters  filterExpr
	texts    []string
	status   string
	limit    int
	hasLimit bool
	after    *transcriptsCursor
}

func (t *transcriptsTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if execution.AgentDepth > 0 && !t.settings.AllowChildren {
		return t.fail(execution, tools.StatusForbidden, "transcripts_children_denied", "A sub-agent may not list transcripts: tools.extension.transcripts.allow_children is false")
	}
	if name, _, wrapped := splitRemoteCursor(stringArgument(arguments, "cursor")); wrapped {
		if t.outputStrategy().rejectRemote() {
			return t.fail(execution, tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.transcripts"})
		}
		return t.executeRemote(ctx, arguments, execution, name)
	}
	if path := stringArgument(arguments, "path"); strings.HasPrefix(path, remote.Prefix) {
		if t.outputStrategy().rejectRemote() {
			return t.fail(execution, tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.transcripts"})
		}
		name, _, _ := remote.Split(path)
		return t.executeRemote(ctx, arguments, execution, name)
	}
	request, failure, ok := t.parse(arguments, execution)
	if !ok {
		return failure
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	return t.list(ctx, request, execution)
}

func (t *transcriptsTool) parse(arguments map[string]any, execution tools.ExecutionContext) (transcriptsRequest, tools.Result, bool) {
	var request transcriptsRequest
	path, _ := arguments["path"].(string)
	cursorText, hasCursor := arguments["cursor"].(string)
	status, _ := arguments["status"].(string)
	given, hasFilters := arguments["filters"].([]any)
	for _, item := range given {
		text, ok := item.(string)
		if !ok {
			return request, t.fail(execution, tools.StatusInvalidInput, "invalid_input", "filters must be strings"), false
		}
		if text = strings.ToLower(strings.TrimSpace(text)); text != "" {
			request.texts = append(request.texts, text)
		}
	}
	filters, err := compileFilterExpr(request.texts)
	if err != nil {
		return request, t.fail(execution, tools.StatusInvalidInput, "invalid_input", "filters are invalid: "+err.Error()), false
	}
	request.filters = filters
	if hasCursor && (path != "" || hasFilters || status != "") {
		return request, t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "A cursor already names its listing, filters and status; give only the cursor (and limit)"), false
	}
	request.limit = int(t.settings.MaxEntries)
	if value, ok := safeInteger(arguments["limit"]); ok {
		request.limit = int(min(value, t.settings.MaxEntries))
		request.hasLimit = true
	}
	if hasCursor {
		cursor, ok := decodeTranscriptsCursor(cursorText)
		if !ok {
			return request, t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave"), false
		}
		path, status, request.texts = cursor.Level, cursor.Status, cursor.Filters
		filters, err := compileFilterExpr(request.texts)
		if err != nil {
			return request, t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave"), false
		}
		request.filters = filters
		request.after = &cursor
	}
	var level transcriptsLevel
	if !hasCursor && path == "" && t.outputStrategy().defaultOwnRuns() {
		_, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
		level = transcriptsLevel{kind: "runs", profile: callerProfile}
	} else {
		var ok bool
		level, ok = parseTranscriptsPath(path)
		if !ok {
			return request, t.fail(execution, tools.StatusInvalidInput, "invalid_path", "path is not a form this tool lists", tools.Information{Key: "valid", Value: transcriptsKinds}), false
		}
	}
	if status != "" && level.kind != "runs" {
		return request, t.fail(execution, tools.StatusInvalidInput, "invalid_input", "status only applies to the sub-agent runs of a profile: give the profile's path, <category>/<name> for one of your session"), false
	}
	request.level, request.status = level, status
	return request, tools.Result{}, true
}
