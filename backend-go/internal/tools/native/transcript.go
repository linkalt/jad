package native

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const transcriptToolID = "native.transcript"

var transcriptInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "path":{"type":"string","minLength":1,"description":"Omit for own; a profile path or subagent: for another. {{allow_path_note}} {{allow_remote_note}} The header gives paths."},
    "turns":{"type":"string","minLength":1,"description":"List mode: turns 3, 3-7, -5 (last five) or 12- (from 12). A turn is a user message and its answer. Default: all, paged."},
    "source":{"type":"string","enum":["messages","backup"],"description":"messages (default) is the live transcript; backup is messages.backup.jsonl, the history before the last compaction."},
    "role":{"type":"string","enum":["user","assistant","tool"],"description":"List mode: only steps of this role; tool is a tool call (with its result)."},
    "tool":{"type":"string","minLength":1,"description":"List mode: only calls of tools whose name matches; * and ? are wildcards (read, exec*)."},
    "search":{"type":"string","minLength":1,"description":"List mode: steps whose whole text (call arguments and result too) contains this, case-insensitive."},
    "context":{"type":"integer","minimum":0,"description":"With search: how many steps to list on each side of a match. Default 0."},
    "step":{"type":"string","minLength":1,"description":"Detail mode: one step whole, 3.2 (turn 3, step 2), or a range 3.1-3.4. Not with turns, role, tool, search or context."},
    "part":{"type":"string","enum":["call","result","both","reasoning"],"description":"With step: both (default): a call and its result, or a message. call: calls, messages. result. reasoning (never listed)."},
    "cursor":{"type":"string","minLength":1,"description":"Continue where the previous response stopped; use the cursor it gave. Not with turns, step or part."}
  },
  "additionalProperties":false
}`)

const transcriptDescription = "Read a messages.jsonl transcript: yours by default, or what path names ([[<workspace>/]<session>/]<category>/<name>, subagent:<run id>). Without step it lists one short line per step (turn.step, e.g. 3.2), oldest step first within the page; the first page holds the newest steps and a cursor continues with older ones: messages cut to a preview, calls with arguments cut, ok or error, result size; results and reasoning are not listed. With step: that step whole, paged by cursor."

var transcriptRejectedProperties = map[string]string{
	"offset":   "transcript has no offset; select by turns or cursor",
	"tail":     "transcript has no tail; the first page of the list holds the newest steps, so read the first page, or use turns -N for the last N turns",
	"limit":    "transcript has no limit; the response is capped by the configuration, use turns or cursor",
	"full":     "transcript has no full; give step (3.2 or 3.1-3.4) to read a step whole",
	"list":     "transcript has no list; a not-found error names the available profiles and sub-agent runs, and path selects one: <category>/<name>, subagent:<run id> or path:<file>",
	"profile":  "transcript has no profile; use path \"<category>/<name>\"",
	"session":  "transcript has no session; use path \"<session>/<category>/<name>\"",
	"subagent": "transcript has no subagent; use path \"subagent:<run id>\"",
}

// TranscriptFiles are the transcript files of the profile the tool is built for.
type TranscriptFiles struct {
	Messages string
	Backup   string
	// OtherSession is set when the transcript belongs to another session than the caller.
	OtherSession bool
}

// TranscriptTarget is a profile transcript the source found: the canonical session reference
// and profile ID, and the files.
type TranscriptTarget struct {
	// Session is the session reference: a bare ID, or <workspace>:<ID> with several workspaces.
	Session string
	// Workspace is the ID of the workspace the session is in; empty when the source does not
	// know it (the canonical paths then carry no workspace).
	Workspace string
	Profile   string
	Files     TranscriptFiles
	// SubagentDir is the profile's sub-agent storage directory, empty when it has none; Runs is
	// its live manager, nil when none is running.
	SubagentDir string
	Runs        *SubagentManager
	// PersistRuns is whether the profile writes a manifest per run; without it a finished
	// run is known only to the server that holds it.
	PersistRuns bool
	// MayAgent, when set, limits which sub-agent runs of this profile are visible by agent
	// name; a run it refuses looks exactly like one that does not exist.
	MayAgent func(agent string) bool
}

// TranscriptProfiles finds the transcript of a profile of a session (an empty session is the
// caller's own, an empty profile the caller's) for the caller ownerKey, the session key
// "<reference>\x00<profile>". Without one, only the own transcript can be read.
type TranscriptProfiles interface {
	Profile(ctx context.Context, ownerKey, session, profile string) (TranscriptTarget, error)
	// Candidates names what a failed Profile could have meant: the profiles of the session
	// (an empty session is the caller's) or, when that session cannot be read, the sessions.
	Candidates(ctx context.Context, ownerKey, session string) (profiles, sessions []string)
}

// TranscriptWorkspaceSessions is what a source that can list a workspace implements besides
// TranscriptProfiles: the sessions of workspace the caller ownerKey may see, as
// local:<workspace>/<session>, sorted. A workspace that does not exist and one the caller may not
// reach give the same error, so the answer does not tell them apart.
type TranscriptWorkspaceSessions interface {
	WorkspaceSessions(ctx context.Context, ownerKey, workspace string) ([]string, error)
}

type transcriptTool struct {
	settings sessionfs.NativeTranscriptSettings
	own      TranscriptFiles
	profiles TranscriptProfiles
	runs     *SubagentManager
	remotes  remoteReader
	output   transcriptOutput
}

// NewTranscriptTool constructs the shared transcript tool with its internal default ID
// (native.transcript), which the catalog replaces with the extension ID. own is the transcript of the session and
// profile the catalog is built for; profiles and runs find the others and may be nil.
func NewTranscriptTool(settings sessionfs.NativeTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, runs *SubagentManager) (tools.Tool, error) {
	return NewTranscriptToolWithRemotes(settings, own, profiles, runs, nil)
}

// NewTranscriptToolWithRemotes is NewTranscriptTool plus the remotes folder; it reads a remote
// only when the name is in settings.Remotes (the session's remote bindings).
func NewTranscriptToolWithRemotes(settings sessionfs.NativeTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, runs *SubagentManager, remotes *remote.Directory) (tools.Tool, error) {
	return newTranscriptTool(settings, own, profiles, runs, remoteReader{names: settings.Remotes, directory: remotes},
		nativeTranscriptOutput{responseMaxBytes: settings.ResponseMaxBytes})
}

func newAgentTranscriptTool(settings sessionfs.NativeTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, runs *SubagentManager) (tools.Tool, error) {
	return newTranscriptTool(settings, own, profiles, runs, remoteReader{}, agentTranscriptOutput{responseMaxBytes: settings.ResponseMaxBytes})
}

// normalizeTranscriptArguments spells source, role and part as their enum values and reads
// context as an integer, raised to the schema minimum of 0.
func normalizeTranscriptArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeEnum(normalized, "source", "")
	tools.NormalizeEnum(normalized, "role", "")
	tools.NormalizeEnum(normalized, "part", "")
	tools.NormalizeIntMin(normalized, "context", 0)
	return normalized
}

func newTranscriptTool(settings sessionfs.NativeTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, runs *SubagentManager, remotes remoteReader, output transcriptOutput) (tools.Tool, error) {
	validator, err := tools.CompileSchema(transcriptInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native transcript schema: %w", err)
	}
	tool := &transcriptTool{
		settings: settings,
		own:      own,
		profiles: profiles,
		runs:     runs,
		remotes:  remotes,
		output:   output,
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          transcriptToolID,
			Source:      "native",
			Name:        "transcript",
			Description: transcriptDescription,
			InputSchema: append(json.RawMessage(nil), transcriptInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		RejectedProperties: transcriptRejectedProperties,
		NormalizeArguments: normalizeTranscriptArguments,
		ExampleOperation:   json.RawMessage(`{"turns":"-2"}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

type transcriptCursor struct {
	Selector string `json:"x"`
	Source   string `json:"s"`
	Identity string `json:"i"`
	Offset   int64  `json:"o"`
	End      int64  `json:"e"`
	// From is the newest step still to list (list mode; the list goes toward older steps) or the first step of the detail range;
	// To, Part and Bytes are set only in detail mode (Bytes: how far into its text).
	From  string `json:"f,omitempty"`
	To    string `json:"t,omitempty"`
	Part  string `json:"p,omitempty"`
	Bytes int64  `json:"b,omitempty"`
}

func encodeTranscriptCursor(cursor transcriptCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeTranscriptCursor(text string) (transcriptCursor, bool) {
	var cursor transcriptCursor
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Offset < 0 || cursor.Bytes < 0 || cursor.End < cursor.Offset {
		return transcriptCursor{}, false
	}
	return cursor, true
}

// transcriptRange selects turns by number: from..to inclusive, or, for -N, the last tail turns.
type transcriptRange struct {
	tail     int64
	from, to int64
}

func parseTranscriptRange(text string) (transcriptRange, bool) {
	text = strings.TrimSpace(text)
	number := func(s string) (int64, bool) {
		value, err := strconv.ParseInt(s, 10, 64)
		return value, err == nil && value > 0
	}
	if rest, ok := strings.CutPrefix(text, "-"); ok {
		value, valid := number(rest)
		return transcriptRange{tail: value}, valid
	}
	if rest, ok := strings.CutSuffix(text, "-"); ok {
		value, valid := number(rest)
		return transcriptRange{from: value, to: 1<<62 - 1}, valid
	}
	if from, to, ok := strings.Cut(text, "-"); ok {
		a, validA := number(from)
		b, validB := number(to)
		return transcriptRange{from: a, to: b}, validA && validB && a <= b
	}
	value, valid := number(text)
	return transcriptRange{from: value, to: value}, valid
}

func (t *transcriptTool) outputStrategy() transcriptOutput {
	if t.output != nil {
		return t.output
	}
	return nativeTranscriptOutput{responseMaxBytes: t.settings.ResponseMaxBytes}
}

func (t *transcriptTool) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	return t.outputStrategy().fail(execution, status, code, summary, information...)
}

func (t *transcriptTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if execution.AgentDepth > 0 && !t.settings.AllowChildren {
		return t.fail(execution, tools.StatusForbidden, "transcript_children_denied", "A sub-agent may not read transcripts: tools.extension.transcript.allow_children is false")
	}
	turnsText, hasTurns := arguments["turns"].(string)
	cursorText, hasCursor := arguments["cursor"].(string)
	if name, _, wrapped := splitRemoteCursor(cursorText); wrapped && hasCursor {
		if t.outputStrategy().rejectRemote() {
			return t.fail(execution, tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.transcript"})
		}
		return t.executeRemote(ctx, arguments, execution, name)
	}
	if selector, _ := arguments["path"].(string); strings.HasPrefix(selector, remote.Prefix) {
		if t.outputStrategy().rejectRemote() {
			return t.fail(execution, tools.StatusInvalidInput, "remote_unavailable_in_exec", "", tools.Information{Key: "use", Value: "extension.transcript"})
		}
		name, _, _ := remote.Split(selector)
		return t.executeRemote(ctx, arguments, execution, name)
	}
	if hasTurns && hasCursor {
		return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "Give only one of turns and cursor")
	}
	stepText, hasStep := arguments["step"].(string)
	part, hasPart := arguments["part"].(string)
	if hasStep || hasPart {
		if hasCursor {
			return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "A cursor already names its step; do not give step or part with it")
		}
		for _, key := range []string{"turns", "role", "tool", "search", "context"} {
			if _, given := arguments[key]; given {
				return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "step reads one step whole; it does not take "+key)
			}
		}
		if !hasStep {
			return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "part needs step")
		}
	}
	var stepFrom, stepTo transcriptStepID
	if hasStep {
		var ok bool
		if stepFrom, stepTo, ok = parseTranscriptSteps(stepText); !ok {
			return t.fail(execution, tools.StatusInvalidInput, "invalid_step", "step must be turn.step, like 3.2, or a range like 3.1-3.4", tools.Information{Key: "step", Value: stepText})
		}
	}
	source, _ := arguments["source"].(string)
	role, _ := arguments["role"].(string)
	search, _ := arguments["search"].(string)
	contextValue, _ := safeInteger(arguments["context"])
	toolPattern, _ := arguments["tool"].(string)
	var toolFilter *compiledGlob
	if toolPattern != "" {
		var err error
		if toolFilter, err = compileGlob(toolPattern); err != nil {
			return t.fail(execution, tools.StatusInvalidInput, "invalid_tool_pattern", "tool is not a valid pattern", tools.Information{Key: "tool", Value: toolPattern})
		}
	}
	selector, _ := arguments["path"].(string)
	if hasCursor && selector != "" {
		return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "A cursor already names its transcript; do not give path with it")
	}
	var cursor transcriptCursor
	if hasCursor {
		var ok bool
		if cursor, ok = decodeTranscriptCursor(cursorText); !ok {
			return t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
		}
		if source != "" && source != cursor.Source {
			return t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "source differs from the one the cursor was made for")
		}
		source = cursor.Source
		selector = cursor.Selector
		if cursor.To != "" {
			var okFrom, okTo bool
			stepFrom, okFrom = parseTranscriptStepID(cursor.From)
			stepTo, okTo = parseTranscriptStepID(cursor.To)
			if !okFrom || !okTo {
				return t.fail(execution, tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
			}
			hasStep, part = true, cursor.Part
		}
	}
	if part == "" {
		part = "both"
	}
	if source == "" {
		source = "messages"
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.settings.TimeoutMs)*time.Millisecond)
	defer cancel()
	files, canonical, failure, ok := t.resolve(ctx, selector, source, execution)
	if !ok {
		return failure
	}
	selector = canonical
	label := ""
	if canonical != "" {
		label = canonical + ": "
	}
	path := files.Messages
	if source == "backup" {
		path = files.Backup
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return t.fail(execution, tools.StatusNotFound, "no_transcript", "There is no "+source+" transcript yet")
		}
		return t.fail(execution, tools.StatusError, "transcript_unreadable", "The transcript could not be opened")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return t.fail(execution, tools.StatusError, "transcript_unreadable", "The transcript could not be inspected")
	}
	size := info.Size()
	if size > t.settings.ScanMaxBytes {
		return t.fail(execution, tools.StatusError, "transcript_too_large", "The transcript is larger than tools.extension.transcript.scan_max_bytes",
			tools.Information{Key: "bytes", Value: size}, tools.Information{Key: "scan_max_bytes", Value: t.settings.ScanMaxBytes})
	}
	identity, err := transcriptIdentity(file, size)
	if err != nil {
		return t.fail(execution, tools.StatusError, "transcript_unreadable", "The transcript could not be read")
	}
	turns, complete, err := transcriptIndexes.turns(ctx, file, path, identity, size, t.settings.LineMaxBytes, int(t.settings.IndexCacheEntries))
	if err != nil {
		return t.scanFailure(execution, err)
	}
	if len(turns) == 0 {
		return t.outputStrategy().renderIndex(execution, transcriptIndexPage{empty: true, selector: selector, source: source, path: path})
	}

	if hasStep {
		var offset int64
		if hasCursor {
			if cursor.Identity != identity {
				return t.fail(execution, tools.StatusError, "cursor_stale", "The transcript changed (compaction or reset) since this cursor was made; repeat the call without cursor")
			}
			offset = cursor.Bytes
		}
		if part == "reasoning" && files.OtherSession && !t.settings.AllowOtherReasoning {
			return t.fail(execution, tools.StatusForbidden, "reasoning_denied", "Another session's reasoning is not shown: tools.extension.transcript.allow_other_reasoning is false")
		}
		return t.detail(transcriptRun{ctx: ctx, execution: execution, file: file, turns: turns, complete: complete, identity: identity, selector: selector, source: source, path: path, label: label},
			stepFrom, stepTo, part, offset)
	}

	var startOff, endOff int64
	var first, last int
	var resume transcriptStepID
	hasResume := false
	if hasCursor {
		if cursor.Identity != identity || cursor.End > complete {
			return t.fail(execution, tools.StatusError, "cursor_stale", "The transcript changed (compaction or reset) since this cursor was made; repeat the call without cursor")
		}
		startOff, endOff = cursor.Offset, cursor.End
		first = max(sort.Search(len(turns), func(i int) bool { return turns[i].off > startOff })-1, 0)
		last = sort.Search(len(turns), func(i int) bool { return turns[i].off >= endOff }) - 1
		resume, hasResume = parseTranscriptStepID(cursor.From)
	} else {
		selected := transcriptRange{from: 1, to: 1<<62 - 1}
		switch {
		case hasTurns:
			var ok bool
			if selected, ok = parseTranscriptRange(turnsText); !ok {
				return t.fail(execution, tools.StatusInvalidInput, "invalid_turns", "turns must be N, N-M, -N or N-", tools.Information{Key: "turns", Value: turnsText})
			}
		}
		if selected.tail > 0 {
			first = max(len(turns)-int(min(selected.tail, int64(len(turns)))), 0)
			last = len(turns) - 1
		} else {
			first = sort.Search(len(turns), func(i int) bool { return turns[i].number >= selected.from })
			last = sort.Search(len(turns), func(i int) bool { return turns[i].number > selected.to }) - 1
		}
		if first > last {
			return t.fail(execution, tools.StatusNotFound, "no_such_turns", fmt.Sprintf("The transcript has turns %d to %d", turns[0].number, turns[len(turns)-1].number))
		}
		startOff = turns[first].off
		endOff = complete
		if last+1 < len(turns) {
			endOff = turns[last+1].off
		}
	}

	list := transcriptList{tool: t, ctx: ctx, file: file, turns: turns, first: first, last: last, endOff: endOff,
		search: strings.ToLower(search), role: role, toolFilter: toolFilter, context: int(contextValue), resume: resume, hasResume: hasResume}
	selected, lastTurn, err := list.steps()
	if err != nil {
		return t.scanFailure(execution, err)
	}
	headReserve := int64(0)
	if len(selected) > 0 {
		headReserve = t.outputStrategy().indexHeadReserve(execution, transcriptIndexPage{
			selector:    selector,
			source:      source,
			holdsFirst:  turns[0].number,
			holdsLast:   turns[len(turns)-1].number,
			compacted:   turns[0].number != 1,
			role:        role,
			toolPattern: toolPattern,
			search:      search,
			context:     contextValue,
		}, identity, startOff, endOff)
	}
	bodyBudget := max(t.settings.ResponseMaxBytes-headReserve, 0)
	var lines []string
	var used int64
	var next *transcriptStep
	for index := len(selected) - 1; index >= 0; index-- {
		step := selected[index]
		line := stepLine(step)
		if len(lines) > 0 && (int64(len(lines)) >= t.settings.MaxListEntries || used+int64(len(line))+1 > bodyBudget) {
			next = step
			break
		}
		lines = append(lines, line)
		used += int64(len(line)) + 1
	}
	// The loop above walked newest to oldest to decide which steps fit; a page reads oldest to newest.
	slices.Reverse(lines)
	nextCursor := ""
	if next != nil {
		nextCursor = encodeTranscriptCursor(transcriptCursor{Selector: selector, Source: source, Identity: identity, Offset: startOff, End: endOff, From: next.id.String()})
	}
	return t.outputStrategy().renderIndex(execution, transcriptIndexPage{
		selector:    selector,
		source:      source,
		path:        path,
		firstTurn:   turns[first].number,
		lastTurn:    turns[min(lastTurn, len(turns)-1)].number,
		holdsFirst:  turns[0].number,
		holdsLast:   turns[len(turns)-1].number,
		compacted:   turns[0].number != 1,
		lines:       lines,
		cursor:      nextCursor,
		hasMore:     next != nil,
		role:        role,
		toolPattern: toolPattern,
		search:      search,
		context:     contextValue,
	})
}

func (t *transcriptTool) scanFailure(execution tools.ExecutionContext, err error) tools.Result {
	if errors.Is(err, context.DeadlineExceeded) {
		return t.fail(execution, tools.StatusError, "transcript_timeout", "Reading the transcript took longer than tools.extension.transcript.timeout_ms")
	}
	if errors.Is(err, context.Canceled) {
		return t.fail(execution, tools.StatusError, "transcript_cancelled", "The call was cancelled")
	}
	return t.fail(execution, tools.StatusError, "transcript_unreadable", "The transcript could not be read")
}

// transcriptDenied reports whether the read path rules deny target: a deny rule covers it, or
// the call's scope does not reach it. Unlike a read it does not require the workspace, because
// the state of a session lives outside it.
func transcriptDenied(policy sessionfs.NativePathPolicy, target string) bool {
	if policy.Hides(target) {
		return true
	}
	for _, rule := range policy.Paths {
		if rule.Action == "deny" && sessionfs.PathWithin(rule.Path, target) {
			return true
		}
	}
	return len(policy.Within) > 0 && !withinAny(policy.Within, target)
}

// workspaceStateRoot is the folder W/.jad/state that holds the state of every session of the
// call's workspace (transcripts, sub-agent runs, tool storage): under the workspace folder W,
// which is not the working directory when the profile works in another folder, else the
// folder around the session's own. Empty when the call knows neither.
func workspaceStateRoot(execution tools.ExecutionContext) string {
	if execution.WorkspaceDir != "" {
		return filepath.Join(execution.WorkspaceDir, ".jad", "state")
	}
	if execution.SessionDir != "" {
		return filepath.Dir(execution.SessionDir)
	}
	return ""
}

// logicalTranscriptDenied is transcriptDenied for a transcript a logical selector names
// (a profile path, subagent:, the profiles and sessions the listings show), judged by the tool's
// own read path policy as the call has it (scopedPolicy). Such a file is one the engine keeps
// in the workspace state folder, which lies outside the working directory, and so outside the
// reach of a restricted sandbox, when the profile works elsewhere than W: the file is not held
// to the reach of the sandbox's read paths (environmentPolicyWith). Everything else still
// refuses it: a hidden path, a deny rule, the policy's own Within and the call's path scope,
// and a file that only reaches the state folder through a link, since it is judged where it is
// on disk. A file outside the state folder stays under every rule. A path: selector names a
// file itself and uses the path rules (resolveExistingTargetFailure), not this.
func logicalTranscriptDenied(policy sessionfs.NativePathPolicy, path string, execution tools.ExecutionContext) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	scoped := scopedPolicy(policy, execution)
	// A name that is there but does not resolve (a dangling link) is nowhere yet: not the
	// state folder, whatever its own name says.
	_, notThere := os.Lstat(path)
	if state := workspaceStateRoot(execution); state != "" && (err == nil || notThere != nil) {
		realState, err := filepath.EvalSymlinks(state)
		if err != nil {
			realState = state
		}
		if sessionfs.PathWithin(realState, sessionfs.ResolveExisting(real)) {
			scoped = environmentPolicyWith(pathScopePolicy(workspacePolicy(policy, execution), execution), execution, false)
		}
	}
	return transcriptDenied(scoped, real)
}

// deniedFile applies the read path rules to the file a logical selector names, as it is on
// disk, symlinks resolved (logicalTranscriptDenied).
func (t *transcriptTool) deniedFile(path string, execution tools.ExecutionContext) bool {
	return logicalTranscriptDenied(t.settings.Policy, path, execution)
}

// looksLikeTranscript reports whether path is a regular file whose first line is a JSON
// object with a string type, as every record of a messages.jsonl is.
func looksLikeTranscript(path string, maxLine int64) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	ok := false
	_ = scanTranscript(context.Background(), file, 0, info.Size(), maxLine, func(line transcriptLine) (bool, error) {
		var head struct {
			Type string `json:"type"`
		}
		ok = !line.tooLong && json.Unmarshal(line.data, &head) == nil && head.Type != ""
		return false, nil
	})
	return ok
}
