package native

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const (
	toolSmithToolID     = "native.tool_smith"
	toolSmithInputEnv   = "TOOL_SMITH_INPUT"
	toolSmithRunExample = `{"code":"console.log(1);"}`
)

// toolSmithResultEnv is the name the prelude writes a returned value under; it predates exec's JAD_RESULT.
const toolSmithResultEnv = "EXEC_RESULT"

//go:embed tool_smith_prelude.ts
var toolSmithPrelude string

//go:embed tool_smith_main.ts
var toolSmithMain string

var toolSmithInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "filters":{
      "type":"array",
      "items":{"type":"string"},
      "description":"Only with no code: list the saved functions whose name or description matches every filter, case-insensitive. A filter with * or ? is a wildcard pattern (read*, *file*); any other is a substring."
    },
    "code":{"type":"string","description":"TypeScript async function body to run. Write output with console.log; return is optional."},
    "input":{"type":"object","additionalProperties":true,"description":"JSON data bound to the input variable of the function body."},
    "wait_ms":{"type":"integer","minimum":0,"description":"Most time to block for the result (at most {{max_wait_ms}} ms). If still running, returns a run handle for async wait."}
  },
  "additionalProperties":false
}`)

const toolSmithDescription = "Call with no parameters (or only filters, e.g. read*) to list the saved functions of the library; each entry starts with the call expression to type, fn.<name>(input), then the file and description. Give code to execute a TypeScript function body in a child process, waiting up to wait_ms (at most {{max_wait_ms}} ms). Write output with console.log: stdout is the result of the script. return is optional and only for structured values; a returned value is shown in a [result] block, and a body without return gives no [result] block; input is bound to the input variable. If the script is still running you get an id and it keeps going: use the async tool to wait for, list, inspect or stop it. Saved functions are reusable files called as fn.<name>(input) inside a function body. The script runs with full interpreter privileges: the nested tools list, the profile's allow and deny limit only the tools.* bridge, not what the script itself can do."

// NewToolSmithTool creates the tool_smith tool. It is ReadOnly so several calls may
// share a response, and a call with code says so through MayChangeFiles.
// A non-nil host lets a run that outlasts wait_ms continue as a handle of the async tool.
func NewToolSmithTool(settings sessionfs.NativeToolSmithSettings, apiKeyEnv string, nested *ToolSmithNested, host *AsyncHost) (tools.Tool, error) {
	validator, err := tools.CompileSchema(toolSmithInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native tool_smith schema: %w", err)
	}
	sweepStaleScratchOnce()
	if host != nil {
		host.attachShell(toolSmithAsync)
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          toolSmithToolID,
			Source:      "native",
			Name:        "tool_smith",
			Description: toolSmithDescription,
			InputSchema: append(json.RawMessage(nil), toolSmithInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		ExampleOperation:   json.RawMessage(toolSmithRunExample),
		NormalizeArguments: normalizeToolSmithArguments,
		IgnoredArguments:   toolSmithIgnoredArguments,
		RejectedProperties: map[string]string{
			"run":      "run is not a parameter: pass the script body as the top-level code string, with input and wait_ms beside it, for example " + toolSmithRunExample,
			"function": "function is not a parameter any more: pass the script body as the top-level code string, with input and wait_ms beside it, for example " + toolSmithRunExample,
		},
		MayChangeFiles: func(arguments map[string]any) bool {
			_, hasCode := arguments["code"]
			return hasCode
		},
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return executeToolSmith(ctx, arguments, settings, apiKeyEnv, nested, execution, host)
		},
	}, nil
}

// normalizeToolSmithArguments takes block_ms as wait_ms (I3), reads wait_ms given as a decimal
// string and raises a negative one to 0.
func normalizeToolSmithArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "wait_ms", "block_ms")
	tools.NormalizeIntMin(normalized, "wait_ms", 0)
	return normalized
}

// toolSmithIgnoredArguments is Tool.IgnoredArguments of tool_smith: filters only narrow a
// listing, so a call with code ignores them.
func toolSmithIgnoredArguments(arguments map[string]any) []string {
	_, hasCode := arguments["code"]
	_, hasFilters := arguments["filters"]
	if hasCode && hasFilters {
		return []string{"filters"}
	}
	return nil
}

// requirePrivateDirectory fails unless dir is a directory only its owner can enter (mode 0700).
func requirePrivateDirectory(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %v, want 0700", dir, info.Mode().Perm())
	}
	return nil
}

func executeToolSmith(
	ctx context.Context,
	arguments map[string]any,
	settings sessionfs.NativeToolSmithSettings,
	apiKeyEnv string,
	nested *ToolSmithNested,
	execution tools.ExecutionContext,
	host *AsyncHost,
) (tools.Result, error) {
	settings.Child.Policy = workspacePolicy(settings.Child.Policy, execution)
	if _, hasCode := arguments["code"]; !hasCode {
		return executeToolSmithList(arguments, settings, execution), nil
	}
	body, _ := arguments["code"].(string)
	if strings.TrimSpace(body) == "" {
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", "code is empty",
			tools.Information{Key: "suggestion", Value: "example: " + toolSmithRunExample})
		res.Msg = "code is empty"
		return res, nil
	}
	input := map[string]any{}
	if given, present := arguments["input"]; present && given != nil {
		object, ok := given.(map[string]any)
		if !ok {
			res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", "input must be an object")
			res.Msg = "input must be an object"
			return res, nil
		}
		input = object
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", "input is not valid JSON data",
			tools.Information{Key: "system_error", Value: err.Error()})
		res.Msg = "input is not valid JSON data"
		return res, nil
	}
	if size := int64(len(body) + len(inputJSON)); size > settings.CodeMaxBytes {
		summary := fmt.Sprintf("code and input are %d bytes, over the limit of %d", size, settings.CodeMaxBytes)
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", summary,
			tools.Information{Key: "suggestion", Value: "save the code as a library function and call it, or shorten the input"})
		res.Msg = summary
		return res, nil
	}
	script := toolSmithScript{body: body, inputJSON: inputJSON, settings: settings, apiKeyEnv: apiKeyEnv, nested: nested, execution: execution}
	if _, hasFilters := arguments["filters"]; hasFilters {
		script.v1Notes = []string{"ignored: filters"}
	}
	if _, canHandle := handleOwner(execution); host == nil || !canHandle {
		return runToolSmithScript(ctx, script).result, nil
	}
	return startToolSmithAsync(ctx, host, script, waitArgument(arguments))
}

// toolSmithScript is one validated run: what to execute and under which settings.
type toolSmithScript struct {
	body      string
	inputJSON []byte
	settings  sessionfs.NativeToolSmithSettings
	apiKeyEnv string
	nested    *ToolSmithNested
	execution tools.ExecutionContext
	// v1Notes are information lines added to the v1 result only; v2 reports the same facts in
	// its head (ignored).
	v1Notes []string
}

// runToolSmithScript runs the script to its end in a private work directory and renders the result.
// The entry main.ts loads the prelude and imports the call's wrapper.ts once its fd 3 ends: at once
// for a fresh start, which gets /dev/null, and when this call's files are written for a waiting
// interpreter (standby), which loaded the prelude before the call.
func runToolSmithScript(ctx context.Context, script toolSmithScript) shellRunResult {
	settings, execution, callID := script.settings, script.execution, script.execution.CallID
	allowed := script.nested.allowed(settings, execution.Deny, execution.RunTools)
	bridged := len(allowed) > 0
	standby := takeToolSmithStandby(settings, script.apiKeyEnv, execution, bridged)
	handedOver := false
	defer func() {
		if standby != nil && !handedOver {
			standby.stop()
		}
	}()
	var workDir, token string
	if standby != nil {
		workDir, token = standby.workDir, standby.token
	} else {
		tmp, err := callTempDir(callSandbox("tool_smith", settings.Child.Sandbox, execution), execution)
		if err != nil {
			res := sandboxTempErrorResult(err)
			return shellRunResult{text: renderShellV1(callID, res), result: res}
		}
		created, err := makeToolSmithPrivateDir(tmp)
		if err != nil {
			res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The working files could not be created",
				tools.Information{Key: "system_error", Value: err.Error()})
			return shellRunResult{text: renderShellV1(callID, res), result: res}
		}
		workDir = created
		if bridged {
			if token, err = newToolSmithToken(); err != nil {
				os.RemoveAll(workDir)
				res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The tool bridge could not be started",
					tools.Information{Key: "system_error", Value: err.Error()})
				return shellRunResult{text: renderShellV1(callID, res), result: res}
			}
		}
	}
	defer os.RemoveAll(workDir)
	launch := toolSmithLaunch(settings, workDir, bridged, token)
	files := []standbyFile{
		{path: filepath.Join(workDir, "wrapper.ts"), data: []byte("import { deliver, tools, fn } from \"./prelude.ts\";\nawait deliver(async (input) => {\n" + script.body + "\n});\n")},
		{path: filepath.Join(workDir, "input.json"), data: script.inputJSON},
	}
	if standby == nil {
		// A standby's directory already holds them: they are part of its key.
		files = append(launch.files, files...)
	}
	if err := writeStandbyFiles(files); err != nil {
		res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The script files could not be written",
			tools.Information{Key: "system_error", Value: err.Error()})
		return shellRunResult{text: renderShellV1(callID, res), result: res}
	}
	if err := stageToolSmithFunctions(workDir, settings, execution.WorkspaceRoot); err != nil {
		res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The saved functions could not be staged",
			tools.Information{Key: "system_error", Value: err.Error()})
		return shellRunResult{text: renderShellV1(callID, res), result: res}
	}
	var bridge *toolSmithBridge
	if bridged {
		var err error
		bridge, err = startToolSmithBridgeWithToken(ctx, workDir, settings, allowed, execution, token)
		if err != nil {
			res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The tool bridge could not be started",
				tools.Information{Key: "system_error", Value: err.Error()})
			return shellRunResult{text: renderShellV1(callID, res), result: res}
		}
		defer bridge.Close()
	}
	var extraFiles []*os.File
	if standby == nil {
		ended, err := os.Open(os.DevNull)
		if err != nil {
			res := tools.ExecutionErrorResult("", tools.StatusError, "spawn_failed", "The script's fd 3 could not be opened",
				tools.Information{Key: "system_error", Value: err.Error()})
			return shellRunResult{text: renderShellV1(callID, res), result: res}
		}
		defer ended.Close()
		extraFiles = []*os.File{ended}
	}
	handedOver = true
	result := runShellChildDetailed(ctx, shellChildRun{
		file:       launch.argv[0],
		argv:       launch.argv[1:],
		cwd:        ".",
		section:    "tools.native.tool_smith",
		extraEnv:   launch.extraEnv,
		resultFile: &shellResultFile{path: filepath.Join(workDir, "result.txt"), maxBytes: settings.ResultMaxBytes, cutMarker: true},
		program:    &shellProgram{name: filepath.Base(launch.argv[0]), setting: "tools.native.tool_smith.interpreter", subject: "Script"},
		standby:    standby,
		extraFiles: extraFiles,
	}, settings.Child, script.apiKeyEnv, execution)
	var bridgeLines []string
	if bridge != nil {
		bridgeLines = bridge.Close().informationLines()
	}
	if len(bridgeLines) > 0 {
		result.result.Notes = append(result.result.Notes, strings.Join(bridgeLines, "\n"))
	}
	if ignored := execution.IgnoredKeys; execution.ResultFormat == tools.ResultFormatV2 && len(ignored) > 0 && result.result.Error == "" && !tools.HasHeadKey(result.result.Head, "ignored") {
		// Set here rather than by the catalog so the stored result of an async run carries it too.
		result.result.Head = append(append([]tools.Information(nil), result.result.Head...), tools.Information{Key: "ignored", Value: ignored})
	}
	lines := append(bridgeLines, script.v1Notes...)
	if len(lines) > 0 {
		if result.result.V1 != nil {
			v1 := *result.result.V1
			v1.Information = append([]tools.Information(nil), v1.Information...)
			for _, line := range lines {
				if key, value, ok := strings.Cut(line, ": "); ok {
					v1.Information = append(v1.Information, tools.Information{Key: key, Value: value})
				}
			}
			result.result.V1 = &v1
		}
		result.text = renderShellV1(callID, result.result)
	}
	return result
}

// toolSmithLaunchSpec is how a script starts in workDir: the argv, the environment it adds, and the
// files that do not depend on the call.
type toolSmithLaunchSpec struct {
	argv     []string
	extraEnv map[string]string
	files    []standbyFile
}

// toolSmithLaunch builds the launch of a script in workDir. With bridged, the environment names
// the bridge socket inside workDir and the token.
func toolSmithLaunch(settings sessionfs.NativeToolSmithSettings, workDir string, bridged bool, token string) toolSmithLaunchSpec {
	mainPath := filepath.Join(workDir, "main.ts")
	argv := make([]string, len(settings.Interpreter))
	for index, item := range settings.Interpreter {
		argv[index] = strings.ReplaceAll(item, "{file}", mainPath)
	}
	extraEnv := map[string]string{
		toolSmithResultEnv:    filepath.Join(workDir, "result.txt"),
		toolSmithInputEnv:     filepath.Join(workDir, "input.json"),
		toolSmithFunctionsEnv: filepath.Join(workDir, "fn-manifest.json"),
	}
	if bridged {
		extraEnv[toolSmithSocketEnv] = filepath.Join(workDir, toolSmithSocketName)
		extraEnv[toolSmithTokenEnv] = token
	}
	return toolSmithLaunchSpec{argv: argv, extraEnv: extraEnv, files: []standbyFile{
		{path: mainPath, data: []byte(toolSmithMain)},
		{path: filepath.Join(workDir, "prelude.ts"), data: []byte(toolSmithPrelude)},
	}}
}

// standbyKeyToken stands in for the bridge token when the key is computed: each standby has its own.
const standbyKeyToken = "\x00standby-token\x00"

// takeToolSmithStandby returns an interpreter that started as this run would start one, with the
// prelude loaded, or nil; and starts a replacement in the background.
func takeToolSmithStandby(settings sessionfs.NativeToolSmithSettings, apiKeyEnv string, execution tools.ExecutionContext, bridged bool) *standbyProcess {
	if settings.StandbyPool <= 0 || len(settings.Interpreter) == 0 {
		return nil
	}
	resolved, problem := resolveExistingTarget(".", execution.WorkspaceRoot, settings.Child.Policy, execution.CallID)
	if problem != "" {
		return nil
	}
	if info, err := os.Stat(resolved.openPath); err != nil || !info.IsDir() {
		return nil
	}
	sandbox := callSandbox("tool_smith", settings.Child.Sandbox, execution)
	tmp, err := callTempDir(sandbox, execution)
	if err != nil {
		return nil
	}
	build := func(workDir, token string) standbySpawn {
		launch := toolSmithLaunch(settings, workDir, bridged, token)
		environment := shellChildEnvironment(shellChildRun{extraEnv: launch.extraEnv}, settings.Child, callModelKeys(apiKeyEnv, execution)...)
		return standbySpawn{file: launch.argv[0], argv: launch.argv[1:], cwd: resolved.realPath, environment: environment, files: launch.files, gate: true, token: token, sandbox: sandbox, workspace: execution.WorkspaceRoot, tmp: tmp, sessionDir: execution.SessionDir}
	}
	spawn := func(workDir string) (standbySpawn, error) {
		token := ""
		if bridged {
			var err error
			if token, err = newToolSmithToken(); err != nil {
				return standbySpawn{}, err
			}
		}
		return build(workDir, token), nil
	}
	key := standbyKey(build(standbyKeyDir, standbyKeyToken))
	idle := time.Duration(settings.StandbyIdleMs) * time.Millisecond
	process := execStandby.take(key, idle)
	execStandby.refill(key, func() (string, error) { return makeToolSmithPrivateDir(tmp) }, spawn, int(settings.StandbyPool), int(settings.StandbyMax), idle)
	return process
}

// makeToolSmithPrivateDir is the private (0700) work directory of one run or standby, in the
// call's temp folder tmp (callTempDir), or in the system temp folder when tmp is empty. A
// sandboxed call has no fallback: only its own temp folder is writable for it, and
// sandboxTempRoot already keeps the socket path short enough.
func makeToolSmithPrivateDir(tmp string) (string, error) {
	base, fallback := os.TempDir(), toolSmithShortTempDir
	if tmp != "" {
		base, fallback = tmp, tmp
	}
	dir, err := makeToolSmithWorkDir(base, fallback)
	if err != nil {
		return "", err
	}
	if err := requirePrivateDirectory(dir); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("the working directory is not private: %w", err)
	}
	return dir, nil
}

// toolSmithMaxSocketPath stays under sun_path (107 bytes on Linux, 103 on macOS).
const toolSmithMaxSocketPath = 100

const toolSmithShortTempDir = "/tmp"

// makeToolSmithWorkDir creates the private work directory under base, or under
// fallback when the bridge socket path inside it would be too long for a unix socket.
func makeToolSmithWorkDir(base, fallback string) (string, error) {
	dir, err := os.MkdirTemp(base, "tool-smith-")
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" || len(filepath.Join(dir, toolSmithSocketName)) <= toolSmithMaxSocketPath {
		return dir, nil
	}
	os.RemoveAll(dir)
	dir, err = os.MkdirTemp(fallback, "tool-smith-")
	if err != nil {
		return "", err
	}
	if length := len(filepath.Join(dir, toolSmithSocketName)); length > toolSmithMaxSocketPath {
		os.RemoveAll(dir)
		return "", fmt.Errorf("the bridge socket path would be %d bytes, over the unix socket limit of %d; use a shorter TMPDIR", length, toolSmithMaxSocketPath)
	}
	return dir, nil
}
