package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// "jad transcript read" and "jad transcript list" are the exec helper's way to read
// transcripts: the shared profile_transcript and transcripts tools with the agent output (a JSON head
// line, then the raw body), run in this process for what the JAD_* variables name. They read
// no settings, session, profile or credential file, and never fall back to the host: what the
// sandbox hides is "not visible in this exec run".

const (
	// execTranscriptSession and execTranscriptProfile are the caller's own key in this process.
	// The CLI knows no session or profile; only the files its variables name are its own, and
	// every other key is refused by the port and before it.
	execTranscriptSession = "exec"
	execTranscriptProfile = "exec/caller"
	execTranscriptCallID  = "exec-transcript"
	// execInputMaxBytes bounds the JSON arguments read from stdin: the tools take a few short
	// strings, so anything larger is a mistake and not worth buffering.
	execInputMaxBytes = 1 << 20

	execUnavailableSuffix = "not visible in this exec run (not configured or hidden by the sandbox)"
)

// execTranscriptKind is the tool "jad transcript <name>" runs.
type execTranscriptKind struct {
	name string
	// use is the extension tool that reads where this command cannot.
	use string
}

var (
	execRead = execTranscriptKind{name: "read", use: "extension.profile_transcript"}
	execList = execTranscriptKind{name: "list", use: "extension.transcripts"}
)

// execHead is the one-line head of a failure this command reports itself.
type execHead struct {
	Error string `json:"error"`
	Msg   string `json:"msg,omitempty"`
	Use   string `json:"use,omitempty"`
}

// runTranscriptExec runs "jad transcript read" or "jad transcript list". The result is on
// stdout, exactly what the tool returned: exit 0 when its head has no error, 1 when it has one
// (or the variable that a selector needs is not visible), 2 for a usage or validation error,
// which is a head on stdout too. Stderr is for a failure to start at all.
func runTranscriptExec(kind execTranscriptKind, args []string, streams commandStreams) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return writeExecHelp(kind, streams.stdout)
	}
	raw, err := execInput(args, streams.stdin)
	if err != nil {
		return writeExecHead(streams, exitUsage, execHead{Error: "validation_failed", Msg: err.Error()})
	}
	tool, err := newExecTranscriptTool(kind)
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	arguments, err := tools.DecodeArguments(raw)
	if err != nil {
		msg := "the arguments must be a JSON object"
		if !json.Valid(raw) {
			msg = "the input is not valid JSON"
		}
		return writeExecHead(streams, exitUsage, execHead{Error: "validation_failed", Msg: msg})
	}
	issues, err := tool.Validator.Validate(raw)
	if err != nil {
		return &exitError{code: exitFailed, err: fmt.Errorf("validate the input: %w", err)}
	}
	if len(issues) > 0 {
		return writeExecHead(streams, exitUsage, execHead{
			Error: "validation_failed",
			Msg:   strings.Join(tools.DescribeArgumentIssues(tools.ApplyArgumentIssueHints(issues, tool.RejectedProperties)), "; "),
		})
	}
	if subject := kind.unavailable(arguments, os.Getenv); subject != "" {
		return writeExecHead(streams, exitFailed, execHead{Error: "context_unavailable", Msg: subject + " " + execUnavailableSuffix, Use: kind.use})
	}
	output, err := executeExecTool(tool, arguments)
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	if _, err := io.WriteString(streams.stdout, output); err != nil {
		return &exitError{code: exitFailed, err: fmt.Errorf("write the output: %w", err)}
	}
	if !headHasError(output) {
		return nil
	}
	return &exitError{code: exitFailed}
}

// execInput is the JSON arguments: the one positional argument or stdin, never both. Stdin is
// not read when it is a terminal. No input is an empty object.
func execInput(args []string, stdin io.Reader) ([]byte, error) {
	if len(args) > 1 {
		return nil, errors.New("give the arguments as one JSON object, in one argument or on stdin")
	}
	var given string
	if len(args) == 1 {
		given = strings.TrimSpace(args[0])
	}
	var piped string
	if stdinIsData(stdin) {
		data, err := io.ReadAll(io.LimitReader(stdin, execInputMaxBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		if len(data) > execInputMaxBytes {
			return nil, fmt.Errorf("stdin is larger than %d bytes", execInputMaxBytes)
		}
		piped = strings.TrimSpace(string(data))
	}
	switch {
	case given != "" && piped != "":
		return nil, errors.New("the arguments are given twice: in the argument and on stdin")
	case given != "":
		return []byte(given), nil
	case piped != "":
		return []byte(piped), nil
	}
	return []byte("{}"), nil
}

// stdinIsData is whether stdin can hold the arguments: not nil and not a terminal.
func stdinIsData(stdin io.Reader) bool {
	if stdin == nil {
		return false
	}
	file, ok := stdin.(*os.File)
	if !ok {
		return true
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice == 0
}

func writeExecHead(streams commandStreams, code int, head execHead) error {
	raw, err := tools.MarshalJSON(head)
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	if _, err := streams.stdout.Write(append(raw, '\n')); err != nil {
		return &exitError{code: exitFailed, err: fmt.Errorf("write the output: %w", err)}
	}
	return &exitError{code: code}
}

// headHasError is whether the first line of a tool's output, its head, has an "error" key.
func headHasError(output string) bool {
	line, _, _ := strings.Cut(output, "\n")
	var head map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &head) != nil {
		return true
	}
	_, failed := head["error"]
	return failed
}

// executeExecTool runs the tool for the call of this process. A panic is a failure to run.
func executeExecTool(tool tools.Tool, arguments map[string]any) (output string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("transcript failed: %v", recovered)
		}
	}()
	workspaceDir := os.Getenv("JAD_WORKSPACE_DIR")
	workspace := workspaceDir
	if workspace == "" {
		if workspace, err = os.Getwd(); err != nil {
			return "", fmt.Errorf("find the working directory: %w", err)
		}
	}
	res, err := tool.ExecuteResult(context.Background(), arguments, tools.ExecutionContext{
		CallID:        execTranscriptCallID,
		ToolName:      tool.Definition.Name,
		WorkspaceRoot: workspace,
		WorkspaceDir:  workspaceDir,
		SessionKey:    execCallerKey(arguments, os.Getenv("JAD_SUBAGENTS_STATE_DIR")),
	})
	if err != nil {
		return "", err
	}
	return tools.Render(res)
}

// execCallerKey is the caller's key for this call. The sub-agent storage is the caller's own, so
// a run in it was started by the caller whatever session key that run recorded: a sub-agent
// read takes the run's recorded owner as the caller's key, which the tool admits as its own run.
func execCallerKey(arguments map[string]any, storageDir string) string {
	key := execTranscriptSession + "\x00" + execTranscriptProfile
	subagent, _ := arguments["subagent"].(string)
	if cursor, _ := arguments["cursor"].(string); cursor != "" {
		if fromCursor, ok := native.ProfileTranscriptCursorSubagent(cursor); ok {
			subagent = fromCursor
		}
	}
	if run, ok := native.LoadSubagentManifest(storageDir, strings.TrimSpace(subagent)); ok && run.Owner != "" {
		return run.Owner
	}
	return key
}

// newExecTranscriptTool builds the tool of kind from the variables the run was given. The files
// are the caller's own: JAD_MESSAGES_FILE and JAD_MESSAGES_BACKUP_FILE, and the sub-agent
// state folder JAD_SUBAGENTS_STATE_DIR; a variable that is not set leaves its file empty.
func newExecTranscriptTool(kind execTranscriptKind) (tools.Tool, error) {
	return newExecTranscriptToolWithEnv(kind, os.Getenv)
}

func newExecTranscriptToolWithEnv(kind execTranscriptKind, getenv func(string) string) (tools.Tool, error) {
	one, many, err := execTranscriptSettings()
	if err != nil {
		return tools.Tool{}, err
	}
	files := native.TranscriptFiles{Messages: getenv("JAD_MESSAGES_FILE"), Backup: getenv("JAD_MESSAGES_BACKUP_FILE")}
	subagents := getenv("JAD_SUBAGENTS_STATE_DIR")
	port := execTranscriptPort{target: native.TranscriptTarget{
		Session:     execTranscriptSession,
		Profile:     execTranscriptProfile,
		Files:       files,
		SubagentDir: subagents,
		// A listing says that finished runs are not kept only when it knows they are not; this
		// process cannot know, so it must not say it.
		PersistRuns: true,
	}}
	if kind == execList {
		return native.NewAgentTranscriptsTool(many, files, port, nil, nil)
	}
	return native.NewAgentProfileTranscriptTool(one, files, port)
}

// execTranscriptSettings are the settings of both tools, built in memory like the remote API's
// and without a file. The access switches mean nothing here: the OS sandbox decides what this
// process can read, so every remaining switch is on, and a file named by file:// is read wherever
// the sandbox lets it.
func execTranscriptSettings() (sessionfs.ExtensionProfileTranscriptSettings, sessionfs.NativeTranscriptsSettings, error) {
	one, err := sessionfs.RemoteAPIProfileTranscriptSettings()
	if err != nil {
		return one, sessionfs.NativeTranscriptsSettings{}, fmt.Errorf("transcript settings: %w", err)
	}
	many, err := sessionfs.RemoteAPITranscriptsSettings()
	if err != nil {
		return one, many, fmt.Errorf("transcript settings: %w", err)
	}
	policy := sessionfs.NativePathPolicy{UnrestrictedPaths: true}
	one.Policy, many.Policy = policy, policy
	one.AllowFile, one.AllowChildren, one.AllowOtherReasoning = true, true, true
	many.AllowChildren = true
	return one, many, nil
}

// execTranscriptPort is the profile port of this process: it knows the caller's own profile
// and nothing else.
type execTranscriptPort struct {
	target native.TranscriptTarget
}

func (p execTranscriptPort) Profile(_ context.Context, ownerKey, session, profile string) (native.TranscriptTarget, error) {
	callerSession, callerProfile, _ := strings.Cut(ownerKey, "\x00")
	if (session == "" || session == callerSession) && (profile == "" || profile == callerProfile) {
		return p.target, nil
	}
	return native.TranscriptTarget{}, errors.New("another profile or session is " + execUnavailableSuffix)
}

func (execTranscriptPort) Candidates(context.Context, string, string) (profiles, sessions []string) {
	return nil, nil
}

// unavailable is what a call needs that this run does not have: the name of the variable that
// is not set, or the kind of transcript that this command does not read at all, each with its verb. It is empty
// when the tool can run. Remote selectors and cursors are left to the tool, which refuses them
// before it reads anything.
func (k execTranscriptKind) unavailable(arguments map[string]any, getenv func(string) string) string {
	text := func(key string) string {
		value, _ := arguments[key].(string)
		return value
	}
	needs := func(variable string) string {
		if getenv(variable) == "" {
			return variable + " is"
		}
		return ""
	}
	const others = "the transcripts of other profiles and sessions are"
	cursor := text("cursor")
	if k == execList {
		path := text("path")
		if cursor != "" {
			if cursorPath, ok := native.TranscriptsCursorPath(cursor); ok {
				path = cursorPath
			}
		}
		switch {
		case path == "" || path == execTranscriptProfile:
			return needs("JAD_SUBAGENTS_STATE_DIR")
		case path == "sessions" || isLocalAddress(path, true):
			return others
		}
		return ""
	}
	profile, source := text("profile"), strings.ToLower(strings.TrimSpace(text("source")))
	subagent := strings.TrimSpace(text("subagent"))
	if cursor != "" {
		if cursorProfile, cursorSource, ok := native.ProfileTranscriptCursorTarget(cursor); ok {
			profile, source = cursorProfile, strings.ToLower(strings.TrimSpace(cursorSource))
		}
		if cursorSubagent, ok := native.ProfileTranscriptCursorSubagent(cursor); ok {
			subagent = strings.TrimSpace(cursorSubagent)
		}
	}
	switch {
	case strings.HasPrefix(source, "file://"):
		// A file path needs no variable, and profile and subagent are ignored with it.
		return ""
	case strings.TrimSpace(profile) == "" && subagent != "":
		return needs("JAD_SUBAGENTS_STATE_DIR")
	case strings.TrimSpace(profile) == "":
		if source == "backup" || source == "messages.backup.jsonl" {
			return needs("JAD_MESSAGES_BACKUP_FILE")
		}
		return needs("JAD_MESSAGES_FILE")
	case isLocalAddress(strings.TrimSpace(profile), false):
		return others
	}
	return ""
}

// isLocalAddress reports whether the text is a local address of this process: a profile one, or
// with anyKind also a session or workspace one. Other forms, the retired profile: and
// session: ones included, are left to the tool to refuse.
func isLocalAddress(text string, anyKind bool) bool {
	address, err := sessionfs.ParseLocalAddress(text)
	return err == nil && (anyKind || address.Kind == sessionfs.LocalAddressProfile)
}
