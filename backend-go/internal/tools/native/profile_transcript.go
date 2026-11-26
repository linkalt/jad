package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// extensionProfileTranscriptToolID is the ID of extension.profile_transcript, the read-only,
// part-addressed view of one profile's messages files. It replaces extension.transcript.
//
// A transcript is read as parts, addressed turn.part (3.2 is part 2 of turn 3, both 1-based).
// A part is one logical piece of a turn: a user message, an assistant message, a reasoning item,
// a tool call or a tool result (a marker stands for a line that is none of these, so numbering
// stays stable). A part is not a step of messages.jsonl: session_step counts model responses
// (response.completed lines), one response can hold several parts (reasoning, calls, a message),
// and user messages and tool outputs carry no session_step at all. Turns are numbered as
// messages.jsonl numbers them (a user message opens a turn, session_turn wins), parts count from
// 1 in file order inside a turn, so an address depends on its own turn only.
const extensionProfileTranscriptToolID = "extension.profile_transcript"

const profileTranscriptDescription = "Read a profile's or sub-agent run's transcript as parts addressed turn.part (3.2: turn 3, part 2). A part is one user or assistant message, reasoning, tool call or tool result; it is not a messages.jsonl step.\n" +
	"No filter: the newest parts of backup and default, one cut line each, oldest first; next.cursor pages to older ones.\n" +
	"part and turn_part filter; search is a filter (items OR, a&b AND, !a NOT), over all of backup and default; get_part reads whole parts."

var profileTranscriptInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "profile":{"type":"string","description":"Omit: yours. <category>/<name>, <session>/<category>/<name>, local:... or remote:<binding>/... Ignored with file://."},
    "subagent":{"type":"string","description":"Run id (sub_...) on the profile. Omit: you in a sub-agent run, else none. Ignored with file://."},
    "source":{"type":"string","description":"Omit: backup and default. default, backup, a tag (test: messages.test.jsonl) or file://<path>."},
    "part":{"type":"array","items":{"type":"string","enum":["user","assistant","reasoning","tool_call","tool_result"]},"description":"Only parts of these kinds."},
    "search":{"type":"array","items":{"type":"string","minLength":1},"description":"On part text; !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \\ esc."},
    "turn_part":{"type":"array","items":{"type":"string","minLength":1},"description":"3 (turn), 3-5 (turns), 3.2, 3.1-3.9."},
    "get_part":{"type":"array","items":{"type":"string","minLength":1},"description":"Whole parts, 3.2 only; no ranges. Not with part, search or turn_part."},
    "cursor":{"type":"string","minLength":1,"description":"The next.cursor of the previous result. Use alone."}
  },
  "additionalProperties":false
}`)

// profileTranscriptTool is extension.profile_transcript. Without a profile port only the own
// profile can be read.
type profileTranscriptTool struct {
	settings sessionfs.ExtensionProfileTranscriptSettings
	own      TranscriptFiles
	profiles TranscriptProfiles
	remotes  remoteReader
	// agent is the exec helper: it never reads a remote.
	agent bool
	// subagentDir and runs are where the caller's own profile keeps its sub-agent runs (the
	// storage folder and the live manager); used when no profile port finds them.
	subagentDir string
	runs        *SubagentManager
}

// NewProfileTranscriptTool constructs the tool for the native catalog and the remote API. own is
// the transcript of the profile the catalog is built for; profiles finds the others and may be nil.
func NewProfileTranscriptTool(settings sessionfs.ExtensionProfileTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles) (tools.Tool, error) {
	return NewProfileTranscriptToolWithRemotes(settings, own, profiles, nil)
}

// NewProfileTranscriptToolWithRemotes is NewProfileTranscriptTool plus the remotes folder; a remote
// is read only when its name is in settings.Remotes (the session's remote bindings).
func NewProfileTranscriptToolWithRemotes(settings sessionfs.ExtensionProfileTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, remotes *remote.Directory) (tools.Tool, error) {
	return newProfileTranscriptTool(settings, own, profiles, remoteReader{names: settings.Remotes, directory: remotes}, false)
}

func newProfileTranscriptTool(settings sessionfs.ExtensionProfileTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, remotes remoteReader, agent bool) (tools.Tool, error) {
	return newProfileTranscriptToolWithRuns(settings, own, profiles, remotes, agent, "", nil)
}

// newProfileTranscriptToolWithRuns is newProfileTranscriptTool for a tool that also knows where the
// profile it is built for keeps its sub-agent runs: the storage folder and the live manager.
func newProfileTranscriptToolWithRuns(settings sessionfs.ExtensionProfileTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, remotes remoteReader, agent bool, subagentDir string, runs *SubagentManager) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileTranscriptInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_transcript schema: %w", err)
	}
	tool := &profileTranscriptTool{settings: settings, own: own, profiles: profiles, remotes: remotes, agent: agent, subagentDir: subagentDir, runs: runs}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          extensionProfileTranscriptToolID,
			Source:      "extension",
			Name:        "profile_transcript",
			Description: profileTranscriptDescription,
			InputSchema: append(json.RawMessage(nil), profileTranscriptInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		NormalizeArguments: normalizeProfileTranscriptArguments,
		ExampleOperation:   json.RawMessage(`{}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

// profileTranscriptKindAliases spell the part kinds an agent may write loosely.
var profileTranscriptKindAliases = map[string]string{
	"call": ptToolCall, "tool call": ptToolCall, "tool-call": ptToolCall,
	"result": ptToolResult, "tool result": ptToolResult, "tool-result": ptToolResult,
	"summary": ptReasoning, "reasoning summary": ptReasoning,
}

// normalizeProfileTranscriptArguments trims the texts, makes a single string an array, spells the
// part kinds as their enum values and drops blank array entries; anything else is left for the
// schema.
func normalizeProfileTranscriptArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	for _, key := range []string{"profile", "subagent", "source", "cursor"} {
		if text, ok := normalized[key].(string); ok {
			normalized[key] = strings.TrimSpace(text)
		}
	}
	for _, key := range []string{"part", "search", "turn_part", "get_part"} {
		tools.NormalizeScalarToArray(normalized, key)
		list, ok := normalized[key].([]any)
		if !ok {
			continue
		}
		cleaned := make([]any, 0, len(list))
		for _, entry := range list {
			switch value := entry.(type) {
			case json.Number:
				entry = value.String()
			case float64:
				entry = strconv.FormatFloat(value, 'f', -1, 64)
			}
			if text, ok := entry.(string); ok {
				text = strings.TrimSpace(text)
				if key == "part" {
					text = strings.ToLower(text)
					if alias, found := profileTranscriptKindAliases[text]; found {
						text = alias
					}
				}
				if text == "" {
					continue
				}
				entry = text
			}
			cleaned = append(cleaned, entry)
		}
		normalized[key] = cleaned
	}
	return normalized
}

// ptRequest is the call's arguments, read once. A key of another type or unknown to the tool is
// not here: the catalog has already refused or stripped it.
type ptRequest struct {
	profile, subagent, source, cursor string
	parts, search                     []string
	turnParts, getParts               []string
}

func readProfileTranscriptRequest(arguments map[string]any) ptRequest {
	return ptRequest{
		profile:   strings.TrimSpace(stringArgument(arguments, "profile")),
		subagent:  strings.TrimSpace(stringArgument(arguments, "subagent")),
		source:    strings.TrimSpace(stringArgument(arguments, "source")),
		cursor:    strings.TrimSpace(stringArgument(arguments, "cursor")),
		parts:     stringListArgument(arguments, "part"),
		search:    stringListArgument(arguments, "search"),
		turnParts: stringListArgument(arguments, "turn_part"),
		getParts:  stringListArgument(arguments, "get_part"),
	}
}

func stringListArgument(arguments map[string]any, key string) []string {
	var list []string
	switch value := arguments[key].(type) {
	case []string:
		list = append(list, value...)
	case []any:
		for _, entry := range value {
			if text, ok := entry.(string); ok {
				list = append(list, text)
			}
		}
	}
	out := list[:0]
	for _, text := range list {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func (r ptRequest) selectors() bool {
	return r.profile != "" || r.subagent != "" || r.source != "" || len(r.parts) > 0 || len(r.search) > 0 || len(r.turnParts) > 0 || len(r.getParts) > 0
}

func (t *profileTranscriptTool) fail(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult("", status, code, summary)
	res.Msg = summary
	for _, item := range information {
		if text, ok := item.Value.(string); ok && (text == "" || strings.HasPrefix(text, "/")) {
			continue
		}
		res.Head = append(res.Head, item)
	}
	return res
}

func (t *profileTranscriptTool) scanFailure(err error) tools.Result {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return t.fail(tools.StatusError, "transcript_timeout", "Reading the transcript took longer than timeout_ms")
	case errors.Is(err, context.Canceled):
		return t.fail(tools.StatusError, "transcript_cancelled", "The call was cancelled")
	}
	return t.fail(tools.StatusError, "transcript_unreadable", "The transcript could not be read")
}

// selfSubagentRead reports whether the call is a sub-agent reading its own run: no profile, no
// file:// source and no run, or the run named by ProcessOwner, in a call or in the cursor that
// continues it. A sub-agent may always read itself; any other read needs allow_children. A cursor
// that is not valid, or is wrapped for a remote, is no self read.
func selfSubagentRead(request ptRequest, execution tools.ExecutionContext) bool {
	if execution.ProcessOwner == "" {
		return false
	}
	profile, subagent, source := request.profile, request.subagent, request.source
	if request.cursor != "" {
		if _, _, wrapped := splitRemoteCursor(request.cursor); wrapped || request.selectors() {
			return false
		}
		cursor, ok := decodeProfileTranscriptCursor(request.cursor)
		if !ok {
			return false
		}
		profile, subagent, source = cursor.Profile, cursor.Subagent, cursor.Source
	}
	if spec, ok := parseProfileTranscriptSource(source); ok && spec.kind == ptSourceFile {
		return false
	}
	return profile == "" && (subagent == "" || subagent == execution.ProcessOwner)
}

// ptRun is what one call resolved to before it reads: the files, the filters and the cursor
// fields every next page repeats.
type ptRun struct {
	srcs      []*ptSrc
	combined  bool
	canonical string
	// subagent is the run the call reads, empty for a profile's own transcript.
	subagent string
	hide     bool
	filter   ptFilter
	gets     []ptAddr
	cursor   profileTranscriptCursor
	// bound: with hasBound, only parts before it are listed (a cursor's position).
	bound    ptAddr
	hasBound bool
	offset   int64
	ignored  []string
}

func (t *profileTranscriptTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	request := readProfileTranscriptRequest(arguments)
	if execution.AgentDepth > 0 && !t.settings.AllowChildren && !selfSubagentRead(request, execution) {
		return t.fail(tools.StatusForbidden, "profile_transcript_children_denied", "A sub-agent may not read profile transcripts")
	}
	if name, _, wrapped := splitRemoteCursor(request.cursor); wrapped {
		return t.executeRemote(ctx, execution, request, name)
	}
	spec, ok := parseProfileTranscriptSource(request.source)
	if !ok {
		return t.fail(tools.StatusInvalidInput, "invalid_source", "source is default, backup, a tag like test, or file://<path>", tools.Information{Key: "source", Value: request.source})
	}
	if request.cursor == "" && spec.kind != ptSourceFile && strings.HasPrefix(request.profile, remote.Prefix) {
		name, _, _ := remote.Split(request.profile)
		return t.executeRemote(ctx, execution, request, name)
	}
	var cursor profileTranscriptCursor
	if request.cursor != "" {
		if request.selectors() {
			return t.fail(tools.StatusInvalidInput, "conflicting_selectors", "A cursor already holds its selectors; give only the cursor")
		}
		if cursor, ok = decodeProfileTranscriptCursor(request.cursor); !ok {
			return t.fail(tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
		request.profile, request.subagent, request.source = cursor.Profile, cursor.Subagent, cursor.Source
		request.parts, request.search, request.turnParts, request.getParts = cursor.Parts, cursor.Search, cursor.TurnParts, cursor.GetParts
		if spec, ok = parseProfileTranscriptSource(request.source); !ok {
			return t.fail(tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
	}
	if len(request.getParts) > 0 && (len(request.parts) > 0 || len(request.search) > 0 || len(request.turnParts) > 0) {
		return t.fail(tools.StatusInvalidInput, "conflicting_selectors", "get_part reads whole parts; it does not take part, search or turn_part")
	}
	run := ptRun{cursor: profileTranscriptCursor{Version: 1, Source: request.source, Parts: request.parts, Search: request.search, TurnParts: request.turnParts, GetParts: request.getParts}}
	var failure tools.Result
	if run.filter, failure, ok = t.buildFilter(request); !ok {
		return failure
	}
	if run.gets, failure, ok = t.parseGets(request.getParts); !ok {
		return failure
	}
	if request.cursor != "" {
		if len(run.gets) > 0 {
			run.offset = cursor.Offset
		} else if cursor.BeforeTurn < 1 || cursor.BeforePart < 1 {
			return t.fail(tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		} else {
			run.bound, run.hasBound = ptAddr{cursor.BeforeTurn, cursor.BeforePart}, true
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	resolved, failure, ok := t.resolve(ctx, execution, request.profile, request.subagent, spec)
	if !ok {
		return failure
	}
	srcs, failure, ok := t.openSources(ctx, resolved, spec)
	if !ok {
		return failure
	}
	defer closeProfileTranscriptSources(srcs)
	run.srcs, run.combined, run.canonical, run.ignored = srcs, spec.kind == ptSourceCombined, resolved.canonical, resolved.ignored
	run.hide = resolved.other && !t.settings.AllowOtherReasoning
	run.subagent = resolved.subagent
	run.cursor.Profile, run.cursor.Subagent = resolved.canonical, resolved.subagent
	if spec.kind == ptSourceFile {
		run.cursor.Profile, run.cursor.Subagent = "", ""
	}
	run.cursor.Identity = profileTranscriptIdentity(srcs, run.combined)
	if request.cursor != "" && cursor.Identity != run.cursor.Identity {
		return t.fail(tools.StatusError, "cursor_stale", "The transcript changed (compaction or reset) since this cursor was made; repeat the call without cursor")
	}
	var result tools.Result
	if len(run.gets) > 0 {
		result = t.runGet(ctx, execution, &run)
	} else {
		run.cursor.Mode = ptModeList
		result = t.runList(ctx, execution, &run)
	}
	if len(run.ignored) > 0 && result.Error == "" && !tools.HasHeadKey(result.Head, "ignored") {
		ignored := append(append([]string(nil), execution.IgnoredKeys...), run.ignored...)
		result.Head = append(result.Head, tools.Information{Key: "ignored", Value: ignored})
	}
	return result
}

// closeProfileTranscriptSources closes the files a call opened.
func closeProfileTranscriptSources(srcs []*ptSrc) {
	for _, src := range srcs {
		if src.file != nil {
			_ = src.file.Close()
		}
	}
}

// openSources opens, measures and indexes the files of a call. A file that is not there is left
// out of a combined read; with nothing left, or for a named source, there is no transcript.
func (t *profileTranscriptTool) openSources(ctx context.Context, resolved ptResolved, spec ptSourceSpec) ([]*ptSrc, tools.Result, bool) {
	var srcs []*ptSrc
	fail := func(result tools.Result) ([]*ptSrc, tools.Result, bool) {
		closeProfileTranscriptSources(srcs)
		return nil, result, false
	}
	for _, ref := range resolved.refs {
		var file *os.File
		var err error
		if ref.target != nil {
			file, err = ref.target.open()
		} else {
			file, err = os.Open(ref.path)
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fail(t.fail(tools.StatusError, "transcript_unreadable", "The transcript could not be opened"))
		}
		src := &ptSrc{name: ref.name, path: ref.path, file: file}
		srcs = append(srcs, src)
		info, err := file.Stat()
		if err != nil {
			return fail(t.fail(tools.StatusError, "transcript_unreadable", "The transcript could not be inspected"))
		}
		if info.Size() > t.settings.ScanMaxBytes {
			return fail(t.fail(tools.StatusError, "transcript_too_large", "The transcript is larger than scan_max_bytes",
				tools.Information{Key: "bytes", Value: info.Size()}, tools.Information{Key: "scan_max_bytes", Value: t.settings.ScanMaxBytes}))
		}
		if src.identity, err = transcriptIdentity(file, info.Size()); err != nil {
			return fail(t.fail(tools.StatusError, "transcript_unreadable", "The transcript could not be read"))
		}
		if src.turns, src.complete, err = transcriptIndexes.turns(ctx, file, ref.path, src.identity, info.Size(), t.settings.LineMaxBytes, int(t.settings.IndexCacheEntries)); err != nil {
			return fail(t.scanFailure(err))
		}
		src.visible = len(src.turns)
	}
	if len(srcs) == 0 {
		name := spec.label()
		return nil, t.fail(tools.StatusNotFound, "no_transcript", "There is no "+name+" transcript yet"), false
	}
	dedupeProfileTranscriptSources(srcs)
	return srcs, tools.Result{}, true
}

// dedupeProfileTranscriptSources hides the turns of the backup that the default file holds
// again: a keep_turns compaction keeps the newest turns in both files, with the same numbers.
func dedupeProfileTranscriptSources(srcs []*ptSrc) {
	if len(srcs) != 2 || srcs[0].name != ptNameBackup || srcs[1].name != ptNameDefault || len(srcs[1].turns) == 0 {
		return
	}
	first := srcs[1].turns[0].number
	backup := srcs[0]
	for index, turn := range backup.turns {
		if turn.number >= first {
			backup.visible = index
			return
		}
	}
}

// profileTranscriptIdentity names the files a cursor was made for: the hash of each first line,
// backup then default in a combined read.
func profileTranscriptIdentity(srcs []*ptSrc, combined bool) string {
	if !combined {
		return srcs[0].identity
	}
	backup, current := "-", "-"
	for _, src := range srcs {
		if src.name == ptNameBackup {
			backup = src.identity
		} else {
			current = src.identity
		}
	}
	return backup + "|" + current
}
