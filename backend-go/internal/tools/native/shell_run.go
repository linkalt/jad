package native

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var bashEnvironmentAllowlist = []string{
	"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TMP", "TEMP",
	"SYSTEMROOT", "WINDIR", "ComSpec", "PATHEXT",
}

// shellChildRun is what differs between the tools that run a child under the shell child policy (exec, tool_smith).
type shellChildRun struct {
	file      string
	argv      []string
	stdin     string
	cwd       string
	timeoutMs *int64
	// lineAware cuts a truncated stream at line boundaries.
	lineAware bool
	// extraEnv is added after the allowlist and denials were applied.
	extraEnv map[string]string
	// prependEnv puts a directory in front of the list variable of that name (PATH, PYTHONPATH, ...),
	// keeping the value the environment already has.
	prependEnv map[string]string
	// resultFile is a file the program may write its answer to; its text, cut to maxBytes,
	// is shown ahead of the raw output, which is then labeled [output].
	resultFile *shellResultFile
	// program names the interpreter in the "not installed" error; nil means the shell.
	program *shellProgram
	// section is the settings block the run reads, named in advice: tools.native.exec or tools.native.tool_smith.
	section string
	// standby is a waiting interpreter (exec) that runs standbyCode instead of a fresh start of
	// file and argv; file and argv still start the program when the standby declines it.
	standby     *standbyProcess
	standbyCode string
	// extraFiles are a fresh child's fd 3 and up (tool_smith's ended fd 3).
	extraFiles []*os.File
	// reservedEnv are names the tool generates itself (exec's JAD_* context contract): they are
	// removed from the inherited and configured environment (allowlist, env, env_file) before
	// extraEnv is added, so a configured value can neither override nor outlive them.
	reservedEnv []string
	// contextEnv, when set, gives more generated variables, from the sandbox form and place the
	// child starts in, and writes their files; they are added to extraEnv. With a standby it is
	// the handover write, before the code goes in: a standby started with other values
	// (standbyProcess.context) is stopped and the call starts fresh.
	contextEnv func(sandbox *sessionfs.SandboxSettings, place sandboxPlace) map[string]string
	// readsJad lets the child read the jad binary under restricted read paths, so that exec's
	// code can run "$JAD_EXECUTABLE" (sandboxWithExecutable).
	readsJad bool
}

type shellResultFile struct {
	path     string
	maxBytes int64
	// cutMarker adds a visible line with the cut counts to an answer that was cut.
	cutMarker bool
}

type shellProgram struct {
	name    string
	setting string
	// failureSuggestion is advice added to a non-zero exit, when the caller knows a likely cause.
	failureSuggestion string
	// suggestionExitCodes gates failureSuggestion to listed exit codes when non-nil; nil advises
	// on any known non-zero exit, and a non-nil empty slice turns the suggestion off.
	suggestionExitCodes []int
	// subject names what ran in summaries ("Command" when empty).
	subject string
}

// sandboxTool is the sandbox.tools name of the tool the run belongs to: exec or tool_smith.
func (run shellChildRun) sandboxTool() string {
	if run.section == "tools.native.tool_smith" {
		return "tool_smith"
	}
	return "exec"
}

// settingsSection is the block advice points the user at; a run that names none is exec's.
func (run shellChildRun) settingsSection() string {
	if run.section == "" {
		return "tools.native.exec"
	}
	return run.section
}

// runShellChild runs one child in a resolved working directory under the settings it is
// given (timeout, spill, stream budgets, environment) and renders the result. bash and exec
// each pass their own and share it, so the two cannot drift in how output is bounded or reported.
func runShellChild(
	ctx context.Context,
	run shellChildRun,
	settings sessionfs.NativeBashSettings,
	apiKeyEnv string,
	execution tools.ExecutionContext,
) string {
	return runShellChildDetailed(ctx, run, settings, apiKeyEnv, execution).text
}

// shellRunResult is a rendered shell child result with what it was made from. child and
// answer are nil when the run failed before the child started.
type shellRunResult struct {
	text   string
	child  *bashChildResult
	answer *shellResult
}

func runShellChildDetailed(
	ctx context.Context,
	run shellChildRun,
	settings sessionfs.NativeBashSettings,
	apiKeyEnv string,
	execution tools.ExecutionContext,
) shellRunResult {
	// A standby the call does not reach stops here; one it reaches is the run's from then on.
	standbyHandedOver := false
	defer func() {
		if run.standby != nil && !standbyHandedOver {
			run.standby.stop()
		}
	}()
	resolved, pathError := resolveExistingTarget(run.cwd, execution.WorkspaceRoot, settings.Policy, execution.CallID)
	if pathError != "" {
		return shellRunResult{text: pathError}
	}
	info, err := os.Stat(resolved.openPath)
	if err != nil {
		return shellRunResult{text: tools.ExecutionError(execution.CallID, tools.StatusError, "cwd_unavailable", "The working directory is not readable", tools.Information{Key: "path", Value: resolved.displayPath})}
	}
	if !info.IsDir() {
		return shellRunResult{text: tools.ExecutionError(execution.CallID, tools.StatusInvalidInput, "not_a_directory", "The working directory is not a directory", tools.Information{Key: "path", Value: resolved.displayPath})}
	}

	timeoutMs := effectiveBashTimeoutMs(run.timeoutMs, settings)
	spillPlan := planBashSpill(settings.Spill, settings.ProfileOwnRoots, execution.WorkspaceRoot, execution.SessionDir, execution.CallID)
	if spillPlan != nil && spillPlan.refused != "" {
		return shellRunResult{text: tools.ExecutionError(execution.CallID, tools.StatusError, "write_target_refused", run.settingsSection()+"."+spillPlan.refused)}
	}
	var spillWriters map[bashStream]bashSpillSink
	if spillPlan != nil {
		spillWriters = spillPlan.writers
	}
	collector := newBashOutputCollector(
		bashStreamLimits{headBytes: int(settings.Stdout.HeadBytes), tailBytes: int(settings.Stdout.TailBytes)},
		bashStreamLimits{headBytes: int(settings.Stderr.HeadBytes), tailBytes: int(settings.Stderr.TailBytes)},
		int(settings.MaxLineChars),
		settings.StripANSI,
	)
	collector.lineAware = run.lineAware
	if watch := outputWatchFrom(ctx); watch != nil {
		watch.set(collector)
	}
	sandbox := childCallSandbox(run.sandboxTool(), settings, execution)
	tmp, err := callTempDir(sandbox, execution)
	if err != nil {
		return shellRunResult{text: sandboxTempError(execution.CallID, err)}
	}
	place := sandboxPlace{workspace: execution.WorkspaceRoot, cwd: resolved.realPath, tmp: tmp, sessionDir: execution.SessionDir}
	if run.readsJad {
		sandbox = sandboxWithExecutable(sandbox, place, jadExecutable())
	}
	if run.contextEnv != nil {
		generated := run.contextEnv(sandbox, place)
		if run.standby != nil && !maps.Equal(generated, run.standby.context) {
			// The standby was started with other context values than the call has now (a
			// handover write failed, or the context changed since it started), and its
			// environment cannot change (design §9): it is not used, and the call starts fresh
			// in the same directory with what was written.
			run.standby.stop()
			run.standby = nil
		}
		if len(generated) > 0 {
			extra := maps.Clone(run.extraEnv)
			if extra == nil {
				extra = make(map[string]string, len(generated))
			}
			maps.Copy(extra, generated)
			run.extraEnv = extra
		}
	}
	environment := shellChildEnvironment(run, settings, callModelKeys(apiKeyEnv, execution)...)
	request := bashChildRequest{
		file:                     run.file,
		args:                     run.argv,
		cwd:                      resolved.realPath,
		environment:              environment,
		timeout:                  time.Duration(timeoutMs) * time.Millisecond,
		killGrace:                time.Duration(settings.KillGraceMs) * time.Millisecond,
		killDeadline:             time.Duration(settings.KillDeadlineMs) * time.Millisecond,
		drainAfterExit:           time.Duration(settings.DrainAfterExitMs) * time.Millisecond,
		killProcessGroupWhenDone: settings.KillProcessGroup == "always",
		sweepAtRunEnd:            settings.KillChildrenOnRunEnd,
		collector:                collector,
		spill:                    spillWriters,
		stdin:                    run.stdin,
		extraFiles:               run.extraFiles,
		sandbox:                  sandbox,
		workspace:                execution.WorkspaceRoot,
		tmp:                      tmp,
		sessionDir:               execution.SessionDir,
	}
	var child bashChildResult
	if run.standby != nil {
		standbyHandedOver = true
		child = runStandbyCommand(ctx, request, run.standby, run.standbyCode)
	} else {
		child = runBashCommand(ctx, request)
	}
	spillDecision := applyBashSpillPolicy(settings.Spill, spillPlan, child, execution.WorkspaceRoot)
	var answer *shellResult
	if run.resultFile != nil {
		answer = readShellResultFile(run.resultFile.path, run.resultFile.maxBytes)
		if answer != nil && answer.cutBytes > 0 && run.resultFile.cutMarker {
			answer.text += fmt.Sprintf("\n[result cut: %d bytes omitted after %d bytes]", answer.cutBytes, len(answer.text))
			answer.marked = true
		}
	}
	text := renderBashExecutionResult(execution.CallID, resolved.displayPath, run.file, timeoutMs, child, spillDecision, answer, run.program, run.settingsSection())
	return shellRunResult{text: text, child: &child, answer: answer}
}

// shellChildEnvironment is the environment a run's child gets: the process environment under
// the settings' allowlist and denials, then the run's own variables and list prefixes.
// The run's extraEnv and prependEnv are the tool's own variables (the exec helpers, a tool_smith
// bridge), never configured ones, so they are not filtered. The run's reservedEnv names are
// removed from the inherited and configured part first, so each appears at most once, with
// the generated value when there is one.
func shellChildEnvironment(run shellChildRun, settings sessionfs.NativeBashSettings, modelKeys ...string) []string {
	environment := withoutEnvironmentNames(buildNativeBashEnvironment(os.Environ(), settings, modelKeys...), run.reservedEnv)
	for _, name := range sortedKeys(run.extraEnv) {
		environment = append(environment, name+"="+run.extraEnv[name])
	}
	for _, name := range sortedKeys(run.prependEnv) {
		environment = prependEnvironmentList(environment, name, run.prependEnv[name])
	}
	return environment
}

// withoutEnvironmentNames is environment (name=value entries) without the entries of names.
func withoutEnvironmentNames(environment []string, names []string) []string {
	if len(names) == 0 {
		return environment
	}
	kept := environment[:0:0]
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(names, name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

func sortedKeys(values map[string]string) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// shellResult is the answer a program wrote to its result file.
type shellResult struct {
	text     string
	cutBytes int64
	// marked is set when the text carries a cut marker, so the result also says truncated.
	marked bool
}

// readShellResultFile reads the answer, cut to maxBytes without splitting a character and
// with trailing whitespace removed. A missing, empty or blank file is no answer.
func readShellResultFile(path string, maxBytes int64) *shellResult {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return nil
	}
	// Read the cap plus one character's worth of bytes: enough to find a character
	// boundary at the cut, without loading a file the program made far larger.
	want := info.Size()
	if want > maxBytes+utf8.UTFMax {
		want = maxBytes + utf8.UTFMax
	}
	data := make([]byte, want)
	read, err := io.ReadFull(file, data)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil
	}
	data = data[:read]
	end := len(data)
	if int64(end) > maxBytes {
		end = int(maxBytes)
	}
	for end > 0 && end < len(data) && !utf8.RuneStart(data[end]) {
		end--
	}
	text := strings.TrimRightFunc(string(data[:end]), unicode.IsSpace)
	if text == "" {
		return nil
	}
	return &shellResult{text: text, cutBytes: info.Size() - int64(end)}
}

func effectiveBashTimeoutMs(requested *int64, settings sessionfs.NativeBashSettings) int64 {
	if requested == nil {
		return settings.TimeoutMs
	}
	floor := sessionfs.NativeBashMinCallTimeoutMs
	if floor > settings.MaxTimeoutMs {
		floor = settings.MaxTimeoutMs
	}
	if *requested < floor {
		return floor
	}
	if *requested > settings.MaxTimeoutMs {
		return settings.MaxTimeoutMs
	}
	return *requested
}

// callModelKeys are the model key variables a child process of a call never gets: apiKeyEnv, the
// key of the model the tool was built with, and the keys of the models that answer the call's
// run and the sub-agent runs above it (ExecutionContext.ModelKeyEnvs), so a tool shared by runs
// on different models hides from each call the key of its own run's model (T-009).
func callModelKeys(apiKeyEnv string, execution tools.ExecutionContext) []string {
	return append([]string{apiKeyEnv}, execution.ModelKeyEnvs...)
}

// buildNativeBashEnvironment is the environment of a native child process: the allowlisted names
// of base, then settings.Env, without JAD_API_TOKEN, any of modelKeys (empty ones are skipped) and
// settings.EnvDeny, whichever of base and settings.Env sets them.
func buildNativeBashEnvironment(base []string, settings sessionfs.NativeBashSettings, modelKeys ...string) []string {
	denied := map[string]struct{}{"JAD_API_TOKEN": {}}
	for _, name := range modelKeys {
		if name != "" {
			denied[name] = struct{}{}
		}
	}
	for _, name := range settings.EnvDeny {
		denied[name] = struct{}{}
	}
	allowed := make(map[string]struct{}, len(bashEnvironmentAllowlist))
	for _, name := range bashEnvironmentAllowlist {
		allowed[name] = struct{}{}
	}
	values := make(map[string]string, len(allowed)+len(settings.Env))
	for _, item := range base {
		name, value, found := strings.Cut(item, "=")
		if !found {
			continue
		}
		if _, ok := allowed[name]; !ok {
			continue
		}
		if _, isDenied := denied[name]; !isDenied {
			values[name] = value
		}
	}
	for name, value := range settings.Env {
		if _, isDenied := denied[name]; !isDenied {
			values[name] = value
		}
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	environment := make([]string, 0, len(names))
	for _, name := range names {
		environment = append(environment, name+"="+values[name])
	}
	return environment
}

func renderBashExecutionResult(callID, cwd, shell string, timeoutMs int64, result bashChildResult, spill bashSpillDecision, answer *shellResult, program *shellProgram, section string) string {
	information := []tools.Information{{Key: "cwd", Value: cwd}}
	if result.leftRunning {
		information = append(information, tools.Information{Key: "left_running", Value: true})
	}
	contentText := result.output.text
	if answer != nil {
		if contentText != "" {
			contentText = "[result]\n" + answer.text + "\n[output]\n" + contentText
		} else {
			contentText = "[result]\n" + answer.text
		}
	}
	content := (*tools.Content)(nil)
	if contentText != "" {
		content = &tools.Content{Text: contentText, Encoding: "utf8"}
	}
	contentStream := ""
	if result.output.stdout.text != "" && result.output.stderr.text != "" {
		contentStream = "mixed"
	} else if result.output.stderr.text != "" {
		contentStream = "stderr"
	} else if result.output.stdout.text != "" {
		contentStream = "stdout"
	}
	truncated := result.output.truncated || result.timedOut
	measured := make([]tools.Information, 0, 14)
	if result.hasExitCode && result.exitCode != 0 {
		measured = append(measured, tools.Information{Key: "exit_code", Value: result.exitCode})
	}
	if result.signal != "" {
		measured = append(measured, tools.Information{Key: "signal", Value: result.signal})
	}
	if result.timedOut {
		measured = append(measured, tools.Information{Key: "timed_out", Value: true})
	}
	if contentStream != "" && truncated {
		measured = append(measured, tools.Information{Key: "content_stream", Value: contentStream})
	}
	if truncated {
		measured = append(measured, tools.Information{Key: "truncated", Value: true})
		reason := "max_bytes"
		if result.timedOut {
			reason = "timeout"
		}
		measured = append(measured, tools.Information{Key: "truncation_reason", Value: reason})
	}
	if result.output.omittedBytes > 0 {
		measured = append(measured, tools.Information{Key: "omitted_bytes", Value: result.output.omittedBytes})
	}
	if spill.stdout != nil {
		measured = append(measured, tools.Information{Key: "stdout_full", Value: spill.stdout.display})
		if spill.stdout.capped {
			measured = append(measured, tools.Information{Key: "stdout_full_capped", Value: true})
		}
	}
	if spill.stderr != nil {
		measured = append(measured, tools.Information{Key: "stderr_full", Value: spill.stderr.display})
		if spill.stderr.capped {
			measured = append(measured, tools.Information{Key: "stderr_full_capped", Value: true})
		}
	}
	if spill.err != "" {
		measured = append(measured, tools.Information{Key: "spill_error", Value: spill.err})
	}
	if spill.hint != "" {
		measured = append(measured, tools.Information{Key: "hint", Value: spill.hint})
	}
	if result.output.binary {
		measured = append(measured, tools.Information{Key: "binary_output", Value: true})
	}
	if answer != nil && answer.cutBytes > 0 {
		measured = append(measured, tools.Information{Key: "result_truncated_bytes", Value: answer.cutBytes})
	}
	if answer != nil && answer.marked && !truncated {
		measured = append(measured,
			tools.Information{Key: "truncated", Value: true},
			tools.Information{Key: "truncation_reason", Value: "max_bytes"})
	}

	subject := "Command"
	if program != nil && program.subject != "" {
		subject = program.subject
	}
	render := func(status tools.Status, summary string, errorFields ...tools.Information) string {
		items := append([]tools.Information(nil), errorFields...)
		items = append(items, information...)
		items = append(items, measured...)
		text, err := tools.RenderToolResult(tools.ResultOptions{ID: callID, Status: status, Summary: summary, Information: items, Content: content})
		if err != nil {
			return ""
		}
		return text
	}
	if result.spawnError != nil {
		unavailable := errors.Is(result.spawnError, exec.ErrNotFound) || errors.Is(result.spawnError, os.ErrNotExist)
		// An interpreter is named "interpreter" and the shell "shell", so each message
		// points at the setting that would fix it.
		programKey := "shell"
		if program != nil {
			programKey = "interpreter"
		}
		if unavailable {
			summary, code := "The shell is not available", "shell_unavailable"
			suggestion := "install the shell or point tools.native.exec.shell at an executable"
			if program != nil {
				summary, code = program.name+" is not available", "interpreter_unavailable"
				suggestion = "install " + program.name + " or point " + program.setting + " at it"
				if program.setting == "" {
					suggestion = "install " + program.name + " or check its path"
				}
			}
			return render(tools.StatusError, summary,
				tools.Information{Key: "error_type", Value: "execution"},
				tools.Information{Key: "error_code", Value: code},
				tools.Information{Key: programKey, Value: shell},
				tools.Information{Key: "suggestion", Value: suggestion},
			)
		}
		return render(tools.StatusError, "The command could not be started",
			tools.Information{Key: "error_type", Value: "execution"},
			tools.Information{Key: "error_code", Value: "spawn_failed"},
			tools.Information{Key: programKey, Value: shell},
			tools.Information{Key: "system_error", Value: result.spawnError.Error()},
		)
	}
	if result.timedOut {
		summary := fmt.Sprintf("%s timed out after %d ms", subject, timeoutMs)
		if result.leftRunning {
			summary += " and survived SIGKILL"
		}
		suggestion := "raise timeout_ms for this call or " + section + ".timeout_ms, or narrow the command"
		if result.leftRunning {
			suggestion = "the process is blocked in the kernel and was left to the operating system; nothing of it can be reached from here"
		}
		return render(tools.StatusError, summary,
			tools.Information{Key: "error_type", Value: "execution"},
			tools.Information{Key: "error_code", Value: "timeout"},
			tools.Information{Key: "timeout_ms", Value: timeoutMs},
			tools.Information{Key: "suggestion", Value: suggestion},
		)
	}
	if result.signal != "" {
		return render(tools.StatusError, subject+" was killed by "+result.signal,
			tools.Information{Key: "error_type", Value: "execution"},
			tools.Information{Key: "error_code", Value: "signaled"},
		)
	}
	if !result.hasExitCode || result.exitCode != 0 {
		exitCode := "null"
		if result.hasExitCode {
			exitCode = strconv.Itoa(result.exitCode)
		}
		fields := []tools.Information{
			{Key: "error_type", Value: "execution"},
			{Key: "error_code", Value: "nonzero_exit"},
		}
		if result.hasExitCode && (result.exitCode == 126 || result.exitCode == 127) {
			fields = append(fields, tools.Information{Key: "hint", Value: "exit code 127 means the command was not found; 126 means it is not executable"})
		}
		if shouldSuggestWrongLang(program, result) {
			fields = append(fields, tools.Information{Key: "suggestion", Value: program.failureSuggestion})
		}
		return render(tools.StatusError, subject+" exited with "+exitCode, fields...)
	}
	return render(tools.StatusOK, fmt.Sprintf("%s completed in %d ms", subject, result.durationMs))
}

func shouldSuggestWrongLang(program *shellProgram, result bashChildResult) bool {
	if program == nil || program.failureSuggestion == "" || !result.hasExitCode {
		return false
	}
	if program.suggestionExitCodes == nil {
		return true
	}
	return slices.Contains(program.suggestionExitCodes, result.exitCode)
}

// prependEnvironmentList sets name to dir followed by the list separator and the value name
// already has; with no value it is just dir.
func prependEnvironmentList(environment []string, name, dir string) []string {
	for index := len(environment) - 1; index >= 0; index-- {
		if existing, found := strings.CutPrefix(environment[index], name+"="); found {
			if existing != "" {
				dir += string(os.PathListSeparator) + existing
			}
			break
		}
	}
	return append(environment, name+"="+dir)
}
