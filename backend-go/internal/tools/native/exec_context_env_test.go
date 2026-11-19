package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// probeProvider is a test-only provider: one value and one snapshot, so the wiring and the
// write-failure paths can be exercised without exec code knowing about it.
type probeProvider struct {
	builds *atomic.Int32
	panics bool
}

func (probeProvider) Spec() execenv.ProviderSpec {
	return execenv.ProviderSpec{
		Section: "probe",
		Variables: []execenv.VarSpec{
			{Name: "JAD_PROBE_VALUE", Kind: execenv.VarValue, Description: "Test value."},
			{Name: "JAD_PROBE_FILE", Kind: execenv.VarSnapshot, ManifestKey: "file", Description: "Test snapshot."},
		},
	}
}

func (p probeProvider) Build(_ execenv.Source, out *execenv.Builder) error {
	if p.builds != nil {
		p.builds.Add(1)
	}
	if p.panics {
		panic("probe provider exploded")
	}
	out.Value("JAD_PROBE_VALUE", "probe")
	out.Snapshot("JAD_PROBE_FILE", "probe.txt", func() ([]byte, error) { return []byte("probe snapshot"), nil })
	return nil
}

// useExecContextOptions replaces exec's execenv options for one test.
func useExecContextOptions(t *testing.T, options execenv.Options) {
	t.Helper()
	saved := execContextOptions
	execContextOptions = options
	t.Cleanup(func() { execContextOptions = saved })
}

// writeFailingFor writes like execenv does, except for the files named in failing.
func writeFailingFor(failing ...string) func(string, []byte) error {
	return func(path string, data []byte) error {
		if slices.Contains(failing, filepath.Base(path)) {
			return errors.New("injected write failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
}

// contextExecRun is what a context test call saw: its result text, the child's environment
// entries in order, the JAD_* values by name and the manifest it found (nil when unset).
type contextExecRun struct {
	text     string
	entries  []string
	values   map[string]string
	manifest map[string]any
	out      string
}

// runContextExec runs bash code that saves the child's environment (env -0) and a copy of
// its manifest into a folder of the test, with configured extra Env entries.
func runContextExec(t *testing.T, configured map[string]string, execution tools.ExecutionContext, arguments map[string]any) contextExecRun {
	t.Helper()
	root := execution.WorkspaceRoot
	out := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	settings.Child.Env["OUT"] = out
	for name, value := range configured {
		settings.Child.Env[name] = value
	}
	if arguments == nil {
		arguments = map[string]any{"lang": "bash", "code": `env -0 > "$OUT/env"; if [ -n "$JAD_CONTEXT_FILE" ]; then cp "$JAD_CONTEXT_FILE" "$OUT/context.json"; fi; echo done`}
	}
	text := executeNativeExec(context.Background(), normalizeExecArguments(arguments, settings.DefaultLang), settings, "", execution)
	return readContextExecRun(t, text, out)
}

func readContextExecRun(t *testing.T, text, out string) contextExecRun {
	t.Helper()
	run := contextExecRun{text: text, values: map[string]string{}, out: out}
	raw, err := os.ReadFile(filepath.Join(out, "env"))
	if err != nil {
		t.Fatalf("the child saved no environment: %v\n%s", err, text)
	}
	for _, entry := range strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		run.entries = append(run.entries, entry)
		if name, value, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "JAD_") {
			run.values[name] = value
		}
	}
	if data, err := os.ReadFile(filepath.Join(out, "context.json")); err == nil {
		if err := json.Unmarshal(data, &run.manifest); err != nil {
			t.Fatalf("manifest is not JSON: %v\n%s", err, data)
		}
	}
	return run
}

func (run contextExecRun) requireDone(t *testing.T) {
	t.Helper()
	if got := execContent(run.text); got != "done\n" {
		t.Fatalf("the call did not run to its end: %q\n%s", got, run.text)
	}
}

// manifestVariableSet is the "set" state the manifest's variables list gives name.
func (run contextExecRun) manifestVariableSet(t *testing.T, name string) bool {
	t.Helper()
	variables, _ := run.manifest["variables"].([]any)
	for _, item := range variables {
		entry, _ := item.(map[string]any)
		if entry["name"] == name {
			set, _ := entry["set"].(bool)
			return set
		}
	}
	t.Fatalf("manifest variables list no %s: %v", name, run.manifest["variables"])
	return false
}

func duplicateNames(entries []string) []string {
	seen := map[string]bool{}
	var duplicates []string
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, "=")
		if seen[name] && !slices.Contains(duplicates, name) {
			duplicates = append(duplicates, name)
		}
		seen[name] = true
	}
	return duplicates
}

// Configured (env, env_file) and inherited values of contract names can neither override
// the generated ones nor survive when the contract leaves a name unset; each generated name
// appears once (A1). Other JAD_* names are not touched.
func TestExecContextGeneratedNamesWinOverConfiguredOnes(t *testing.T) {
	t.Setenv("JAD_PLAN_MODE", "1")
	root := t.TempDir()
	run := runContextExec(t, map[string]string{
		"JAD_ENV_VERSION":    "99",
		"JAD_CONTEXT_FILE":   "/nowhere/context.json",
		"JAD_AGENT_KIND":     "bogus",
		"JAD_SUBAGENT_DEPTH": "7",
		"JAD_MESSAGES_FILE":  "/nowhere/messages.jsonl",
		"JAD_CUSTOM":         "kept",
	}, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root}, nil)
	run.requireDone(t)
	want := map[string]string{"JAD_ENV_VERSION": execenv.EnvVersion, "JAD_AGENT_KIND": "profile", "JAD_PLAN_MODE": "0", "JAD_WORK_ROOT": root, "JAD_CUSTOM": "kept"}
	for name, value := range want {
		if got, ok := run.values[name]; !ok || got != value {
			t.Errorf("%s = %q (set %v), want %q", name, got, ok, value)
		}
	}
	for _, name := range []string{"JAD_SUBAGENT_DEPTH", "JAD_MESSAGES_FILE"} {
		if value, ok := run.values[name]; ok {
			t.Errorf("stale configured %s=%q survived", name, value)
		}
	}
	contextFile := run.values[execenv.ContextFileName]
	if filepath.Base(contextFile) != execenv.ContextFileBasename || run.manifest == nil {
		t.Fatalf("JAD_CONTEXT_FILE = %q, manifest %v", contextFile, run.manifest)
	}
	if run.manifest["kind"] != "profile" || run.manifest["plan_mode"] != false {
		t.Errorf("manifest kind/plan_mode = %v/%v", run.manifest["kind"], run.manifest["plan_mode"])
	}
	if !run.manifestVariableSet(t, "JAD_WORK_ROOT") || run.manifestVariableSet(t, "JAD_MESSAGES_FILE") {
		t.Errorf("manifest variables do not match the environment: %v", run.manifest["variables"])
	}
	if duplicates := duplicateNames(run.entries); len(duplicates) > 0 {
		t.Errorf("duplicate names in the child's environment: %v", duplicates)
	}
	if _, err := os.Stat(contextFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scratch directory's manifest outlived the call: %v", err)
	}
}

// The merge itself: reserved names leave the configured part before the generated values
// are added, so each is present at most once; a run without reserved names (tool_smith)
// keeps its configured environment as before.
func TestShellChildEnvironmentRemovesReservedNamesBeforeTheGeneratedOnes(t *testing.T) {
	settings := sessionfs.NativeBashSettings{Env: map[string]string{
		"JAD_CONTEXT_FILE":  "/configured",
		"JAD_SESSION_FILE":  "/stale",
		"JAD_OTHER":         "kept",
		execResultEnv:       "/configured-result",
		"GIT_TERMINAL_HINT": "1",
	}}
	reserved := execContextReserved()
	for _, name := range []string{execenv.EnvVersionName, execenv.ContextFileName, "JAD_SESSION_FILE", "JAD_PLAN_MODE"} {
		if !slices.Contains(reserved, name) {
			t.Fatalf("reserved names miss %s: %v", name, reserved)
		}
	}
	if slices.Contains(reserved, execResultEnv) || slices.Contains(reserved, "JAD_OTHER") {
		t.Fatalf("reserved names hold a name outside the contract: %v", reserved)
	}
	environment := shellChildEnvironment(shellChildRun{
		extraEnv:    map[string]string{execenv.ContextFileName: "/generated", execenv.EnvVersionName: "2"},
		reservedEnv: reserved,
	}, settings)
	count := func(environment []string, entry string) int {
		n := 0
		for _, item := range environment {
			if item == entry || strings.HasPrefix(item, entry+"=") {
				n++
			}
		}
		return n
	}
	for entry, want := range map[string]int{
		"JAD_CONTEXT_FILE=/generated": 1, "JAD_CONTEXT_FILE": 1, "JAD_ENV_VERSION": 1,
		"JAD_SESSION_FILE": 0, "JAD_OTHER=kept": 1, execResultEnv + "=/configured-result": 1,
	} {
		if got := count(environment, entry); got != want {
			t.Errorf("%s appears %d times, want %d: %v", entry, got, want, environment)
		}
	}
	toolSmith := shellChildEnvironment(shellChildRun{}, settings)
	if count(toolSmith, "JAD_SESSION_FILE=/stale") != 1 || count(toolSmith, "JAD_CONTEXT_FILE=/configured") != 1 {
		t.Errorf("a run without reserved names lost configured values: %v", toolSmith)
	}
}

// JAD_PLAN_MODE is the owning run's plan mode: a read_only call outside plan mode is 0.
func TestExecContextPlanModeIsTheOwnersBeforeReadOnly(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		planMode bool
		want     string
	}{{false, "0"}, {true, "1"}} {
		arguments := normalizeExecArguments(map[string]any{"lang": "bash", "read_only": true, "code": `printf %s "$JAD_PLAN_MODE"`}, settings.DefaultLang)
		text, err := execToolText(tool, context.Background(), arguments, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root, PlanMode: test.planMode, ResultFormat: tools.ResultFormatV2})
		if err != nil {
			t.Fatal(err)
		}
		if got := execBodyV2(text); got != test.want {
			t.Errorf("owner plan mode %v: JAD_PLAN_MODE = %q, want %q\n%s", test.planMode, got, test.want, text)
		}
	}
}

// A snapshot that cannot be written leaves only its variable unset (a configured value of it
// too), the manifest names the error, one warning is logged, and the call runs as usual.
// The injected provider needs no change in exec code.
func TestExecContextSnapshotWriteFailureUnsetsOnlyThatVariable(t *testing.T) {
	var logs bytes.Buffer
	useExecContextOptions(t, execenv.Options{
		Providers: append(slices.Clone(execenv.Providers), probeProvider{}),
		WriteFile: writeFailingFor("probe.txt"),
		Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
	})
	root := t.TempDir()
	run := runContextExec(t, map[string]string{"JAD_PROBE_FILE": "/stale"}, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root}, nil)
	run.requireDone(t)
	if value, ok := run.values["JAD_PROBE_FILE"]; ok {
		t.Errorf("JAD_PROBE_FILE = %q after its write failed", value)
	}
	if run.values["JAD_PROBE_VALUE"] != "probe" || run.values[execenv.ContextFileName] == "" {
		t.Errorf("other variables went missing: %v", run.values)
	}
	errorsList, _ := run.manifest["errors"].([]any)
	if len(errorsList) != 1 || !strings.Contains(string(mustJSON(t, errorsList[0])), "probe.txt") {
		t.Errorf("manifest errors = %v", run.manifest["errors"])
	}
	if run.manifestVariableSet(t, "JAD_PROBE_FILE") || !run.manifestVariableSet(t, "JAD_PROBE_VALUE") {
		t.Errorf("manifest variables = %v", run.manifest["variables"])
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
		t.Errorf("%d warnings logged, want 1:\n%s", got, logs.String())
	}
}

// A manifest that cannot be written unsets only JAD_CONTEXT_FILE.
func TestExecContextManifestWriteFailureUnsetsOnlyTheContextFile(t *testing.T) {
	var logs bytes.Buffer
	useExecContextOptions(t, execenv.Options{
		Providers: append(slices.Clone(execenv.Providers), probeProvider{}),
		WriteFile: writeFailingFor(execenv.ContextFileBasename),
		Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
	})
	root := t.TempDir()
	run := runContextExec(t, map[string]string{"JAD_CONTEXT_FILE": "/stale"}, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root},
		map[string]any{"lang": "bash", "code": `env -0 > "$OUT/env"; cat "$JAD_PROBE_FILE" > "$OUT/probe"; echo done`})
	run.requireDone(t)
	if value, ok := run.values[execenv.ContextFileName]; ok {
		t.Errorf("JAD_CONTEXT_FILE = %q after the manifest write failed", value)
	}
	if probe, _ := os.ReadFile(filepath.Join(run.out, "probe")); string(probe) != "probe snapshot" || run.values[execenv.EnvVersionName] != execenv.EnvVersion {
		t.Errorf("other variables went missing: probe %q, values %v", probe, run.values)
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
		t.Errorf("%d warnings logged, want 1:\n%s", got, logs.String())
	}
}

// Anything unexpected in the context build (here a panicking writer) leaves every generated
// variable out, still clears the configured ones, and the call runs as usual.
func TestExecContextFailureNeverFailsTheCall(t *testing.T) {
	var logs bytes.Buffer
	useExecContextOptions(t, execenv.Options{
		Providers: append(slices.Clone(execenv.Providers), probeProvider{panics: true}),
		WriteFile: func(string, []byte) error { panic("writer exploded") },
		Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
	})
	root := t.TempDir()
	run := runContextExec(t, map[string]string{"JAD_ENV_VERSION": "99"}, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root}, nil)
	run.requireDone(t)
	for name, value := range run.values {
		if name != execResultEnv {
			t.Errorf("%s=%q set after the context build failed", name, value)
		}
	}
	if !strings.Contains(logs.String(), "exec context environment failed") {
		t.Errorf("the failure was not logged:\n%s", logs.String())
	}
}

// A listing (no code) builds and writes nothing.
func TestExecListingWritesNoContext(t *testing.T) {
	var builds atomic.Int32
	var writes atomic.Int32
	useExecContextOptions(t, execenv.Options{
		Providers: append(slices.Clone(execenv.Providers), probeProvider{builds: &builds}),
		WriteFile: func(path string, data []byte) error { writes.Add(1); return os.WriteFile(path, data, 0o600) },
	})
	root, settings := execHelpersFixture(t, map[string]string{"bash/hello.sh": "#!/bin/sh\n# Say hello\necho hello\n"})
	settings.Child = bashTestSettings(t, root)
	text := executeNativeExec(context.Background(), map[string]any{}, settings, "", tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root})
	if !strings.Contains(text, "hello") {
		t.Fatalf("listing = %s", text)
	}
	if builds.Load() != 0 || writes.Load() != 0 {
		t.Errorf("listing built %d and wrote %d context files", builds.Load(), writes.Load())
	}
}

// Helpers inherit the call's environment: the same interpreter (a module), a PATH shell
// helper and a cross-language subprocess all see the values the code sees.
func TestExecContextHelpersSeeIdenticalValues(t *testing.T) {
	requireInterpreters(t, "bash", "python3")
	dump := "import os\n\ndef run():\n    return '\\n'.join(sorted(k + '=' + v for k, v in os.environ.items() if k.startswith('JAD_')))\n"
	root, settings := execHelpersFixture(t, map[string]string{
		"bash/dump.sh":      "#!/bin/bash\n# Print the JAD variables\nenv | grep '^JAD_' | sort\n",
		"bash/chain.sh":     "#!/bin/bash\n# Chain to dump.sh\n\"$JAD_FUNCTIONS_DIR/bash/dump.sh\"\n",
		"python/ctxdump.py": "# Return the JAD variables\n" + dump,
	})
	out := t.TempDir()
	settings.Child = bashTestSettings(t, root)
	settings.Child.Env["OUT"] = out
	execution := tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root}
	pythonDump := `python3 -c "import os; print('\n'.join(sorted(k + '=' + v for k, v in os.environ.items() if k.startswith('JAD_'))))"`
	calls := map[string]map[string]any{
		"bash": {"lang": "bash", "code": `env | grep '^JAD_' | sort > "$OUT/bash-own"; dump.sh > "$OUT/bash-path"; ` + pythonDump + ` > "$OUT/bash-cross"`},
		"python": {"lang": "python", "code": "import os, subprocess, ctxdump\nout = os.environ['OUT']\n" +
			"open(out + '/python-own', 'w').write('\\n'.join(sorted(k + '=' + v for k, v in os.environ.items() if k.startswith('JAD_'))) + '\\n')\n" +
			"open(out + '/python-module', 'w').write(ctxdump.run() + '\\n')\n" +
			"open(out + '/python-shell', 'w').write(subprocess.run([os.environ['JAD_FUNCTIONS_DIR'] + '/bash/dump.sh'], capture_output=True, text=True).stdout)\n" +
			"open(out + '/python-chain', 'w').write(subprocess.run([os.environ['JAD_FUNCTIONS_DIR'] + '/bash/chain.sh'], capture_output=True, text=True).stdout)\n"},
	}
	for lang, arguments := range calls {
		executeNativeExec(context.Background(), normalizeExecArguments(arguments, settings.DefaultLang), settings, "", execution)
		var first string
		for i, view := range map[string][]string{"bash": {"own", "path", "cross"}, "python": {"own", "module", "shell", "chain"}}[lang] {
			data, err := os.ReadFile(filepath.Join(out, lang+"-"+view))
			if err != nil {
				t.Fatalf("%s %s: %v", lang, view, err)
			}
			if i == 0 {
				first = string(data)
				if !strings.Contains(first, execenv.ContextFileName+"=") || !strings.Contains(first, "JAD_WORK_ROOT="+root) {
					t.Fatalf("%s code sees no context: %s", lang, first)
				}
				continue
			}
			if string(data) != first {
				t.Errorf("%s %s sees\n%s\nthe code sees\n%s", lang, view, data, first)
			}
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// N8: a hidden root named through a symlink hides its real folder too; the pure check alone,
// which compares unresolved paths, would call the real path readable.
func TestExecPathReadableHidesTheRealFolderOfASymlinkedHiddenRoot(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "real", "secret")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(secret, "key")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(dir, "open")
	if err := os.WriteFile(open, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sandbox := range []*sessionfs.SandboxSettings{
		{Backend: sessionfs.SandboxBackendBwrap, HidePaths: []string{link}},
		{Backend: sessionfs.SandboxBackendBwrap, ProfileHidden: []string{link}},
	} {
		place := sandboxPlace{workspace: dir, cwd: dir}
		raw, _ := sandboxReadScopes(place)
		if !sandboxPathReadable(sandbox, raw, file) {
			t.Fatalf("precondition: the pure check is expected to miss the symlinked root")
		}
		readable := execPathReadable(sandbox, place)
		if readable(file) || readable(filepath.Join(link, "key")) {
			t.Errorf("hidden through symlink %v: real %v, link %v", sandbox, readable(file), readable(filepath.Join(link, "key")))
		}
		if !readable(open) {
			t.Errorf("a plain path next to it is not readable")
		}
	}
}

// N8: a symlink inside the read roots that points outside them is not readable.
func TestExecPathReadableRefusesASymlinkOutOfTheReadRoots(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")
	for _, folder := range []string{root, outside} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "plain"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(outside, "file"), link); err != nil {
		t.Fatal(err)
	}
	sandbox := &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, ReadPaths: []string{root}}
	readable := execPathReadable(sandbox, sandboxPlace{workspace: root, cwd: root})
	if readable(link) {
		t.Errorf("a symlink out of the read roots is readable")
	}
	if !readable(filepath.Join(root, "plain")) {
		t.Errorf("a plain file in the read root is not readable")
	}
	if readable(filepath.Join(root, "missing")) {
		t.Errorf("a missing path is readable")
	}
}

// N8: the {tmp} root reached through a symlinked parent is hidden at its real path, except
// the call's own {tmp} folder.
func TestExecPathReadableHidesTheRealTempRoot(t *testing.T) {
	// A short parent: a long one makes sandboxTempRoot fall back to the short tool_smith folder.
	real, err := os.MkdirTemp(toolSmithShortTempDir, "jr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(real) })
	link := real + "l"
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	saved := sandboxTempParent
	sandboxTempParent = func() string { return link }
	t.Cleanup(func() { sandboxTempParent = saved })
	root := sandboxTempRoot()
	if !strings.HasPrefix(root, link+string(filepath.Separator)) {
		t.Skipf("the temp root %s is not below the test parent", root)
	}
	realRoot := filepath.Join(real, filepath.Base(root))
	other := filepath.Join(realRoot, "other", "file")
	own := filepath.Join(realRoot, "own")
	for _, folder := range []string{filepath.Dir(other), own} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	sandbox := &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap}
	readable := execPathReadable(sandbox, sandboxPlace{workspace: workspace, cwd: workspace, tmp: filepath.Join(root, "own")})
	if readable(other) {
		t.Errorf("another call's {tmp} file under the real temp root is readable")
	}
	if !readable(own) {
		t.Errorf("the call's own {tmp} folder is not readable")
	}
}

// Without a sandbox an existing path is readable; under the command backend nothing is.
func TestExecPathReadableWithoutASandboxAndUnderACommandBackend(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !execPathReadable(nil, sandboxPlace{})(file) {
		t.Errorf("an existing path without a sandbox is not readable")
	}
	if execPathReadable(nil, sandboxPlace{})(file + ".missing") {
		t.Errorf("a missing path without a sandbox is readable")
	}
	if execPathReadable(&sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendCommand}, sandboxPlace{})(file) {
		t.Errorf("a command backend path is readable")
	}
}

// §13: Snapshot write failure injected per real snapshot file (settings.json, subagent.json,
// model.json, tools.json, system_prompt.txt) and context.json. Only the failed variable is
// unset, the manifest records the error (for snapshots), one warning is logged, and exec runs.
func TestExecContextPerFileSnapshotWriteFailure(t *testing.T) {
	root := t.TempDir()
	settingFile := filepath.Join(root, "session.json")
	if err := os.WriteFile(settingFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := &tools.RunInfo{
		Config: &sessionfs.SessionConfig{
			SettingPath: settingFile,
			SettingSources: &sessionfs.SettingSources{
				Effective: map[string]json.RawMessage{"max_tool_rounds": json.RawMessage(`4`)},
			},
		},
		Model: tools.ModelInfo{
			Alias: "openai/default",
			Resolved: sessionfs.Model{
				Provider:  "openai",
				Name:      "gpt-test",
				API:       "responses",
				APIKeyEnv: "OPENAI_API_KEY",
			},
		},
		Subagent: &tools.SubagentRunInfo{
			Name:  "explorer",
			RunID: "sub_1",
			Depth: 1,
			Agent: &sessionfs.NativeSubagentAgent{Name: "explorer", Description: "Explores"},
		},
	}
	round := &tools.RoundInfo{
		Tools: []json.RawMessage{
			json.RawMessage(`{"type":"function","name":"exec","description":"run","parameters":{"type":"object"}}`),
		},
		PromptText: "Prompt text",
	}
	execution := tools.ExecutionContext{
		CallID:        "c-per-file",
		WorkspaceRoot: root,
		SessionDir:    root,
		AgentDepth:    1,
		Run:           run,
		Round:         round,
	}

	allSnapVars := []string{
		"JAD_SETTINGS_FILE",
		"JAD_SUBAGENT_FILE",
		"JAD_MODEL_RESOLVED_FILE",
		"JAD_TOOLS_FILE",
		"JAD_SYSTEM_PROMPT_FILE",
	}
	cases := []struct {
		file    string
		unset   string
		noError bool // context.json cannot record itself when its write fails
	}{
		{file: "settings.json", unset: "JAD_SETTINGS_FILE"},
		{file: "subagent.json", unset: "JAD_SUBAGENT_FILE"},
		{file: "model.json", unset: "JAD_MODEL_RESOLVED_FILE"},
		{file: "tools.json", unset: "JAD_TOOLS_FILE"},
		{file: "system_prompt.txt", unset: "JAD_SYSTEM_PROMPT_FILE"},
		{file: execenv.ContextFileBasename, unset: execenv.ContextFileName, noError: true},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			var logs bytes.Buffer
			useExecContextOptions(t, execenv.Options{
				WriteFile: writeFailingFor(tc.file),
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			res := runContextExec(t, map[string]string{tc.unset: "/stale"}, execution, nil)
			res.requireDone(t)
			if v, ok := res.values[tc.unset]; ok {
				t.Errorf("%s = %q, want unset when %s fails", tc.unset, v, tc.file)
			}
			for _, other := range allSnapVars {
				if other == tc.unset {
					continue
				}
				if res.values[other] == "" {
					t.Errorf("%s unset when only %s failed", other, tc.file)
				}
			}
			if !tc.noError {
				if res.values[execenv.ContextFileName] == "" || res.manifest == nil {
					t.Fatalf("JAD_CONTEXT_FILE missing when %s failed", tc.file)
				}
				errs, _ := res.manifest["errors"].([]any)
				if len(errs) != 1 || !strings.Contains(string(mustJSON(t, errs[0])), tc.file) {
					t.Errorf("manifest errors = %v, want %s", res.manifest["errors"], tc.file)
				}
				if res.manifestVariableSet(t, tc.unset) {
					t.Errorf("manifest variables still marks %s set", tc.unset)
				}
			}
			if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
				t.Errorf("warnings = %d, want 1:\n%s", got, logs.String())
			}
		})
	}
}

type erroringProvider struct {
	section string
	varName string
	err     error
}

func (p erroringProvider) Spec() execenv.ProviderSpec {
	return execenv.ProviderSpec{
		Section:   p.section,
		Variables: []execenv.VarSpec{{Name: p.varName, Kind: execenv.VarValue, Description: "Test erroring var."}},
	}
}

func (p erroringProvider) Build(_ execenv.Source, out *execenv.Builder) error {
	out.Value(p.varName, "should-drop")
	out.Manifest("partial", "should-drop")
	return p.err
}

// §13: A failing or panicking test provider has all its entries dropped, its section records
// the error, other providers stay present, and the exec call succeeds.
func TestExecContextFailingOrPanickingProviderKeepsOthers(t *testing.T) {
	var logs bytes.Buffer
	useExecContextOptions(t, execenv.Options{
		Providers: append(
			slices.Clone(execenv.Providers),
			erroringProvider{section: "err_probe", varName: "JAD_ERR_PROBE", err: fmt.Errorf("provider failed")},
			probeProvider{panics: true},
		),
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	root := t.TempDir()
	run := runContextExec(t, map[string]string{
		"JAD_ERR_PROBE":   "/stale",
		"JAD_PROBE_VALUE": "/stale",
	}, tools.ExecutionContext{CallID: "c-iso", WorkspaceRoot: root, SessionDir: root}, nil)
	run.requireDone(t)

	for _, absent := range []string{"JAD_ERR_PROBE", "JAD_PROBE_VALUE", "JAD_PROBE_FILE"} {
		if v, ok := run.values[absent]; ok {
			t.Errorf("%s = %q, want absent", absent, v)
		}
	}
	if run.values[execenv.EnvVersionName] != execenv.EnvVersion || run.values["JAD_WORK_ROOT"] != root || run.values[execenv.ContextFileName] == "" {
		t.Errorf("healthy providers missing: %v", run.values)
	}
	errSec, _ := run.manifest["err_probe"].(map[string]any)
	if !strings.Contains(fmt.Sprint(errSec["error"]), "provider failed") || errSec["partial"] != nil {
		t.Errorf("err_probe manifest = %v", errSec)
	}
	probeSec, _ := run.manifest["probe"].(map[string]any)
	if !strings.Contains(fmt.Sprint(probeSec["error"]), "probe provider exploded") {
		t.Errorf("probe manifest = %v", probeSec)
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 2 {
		t.Errorf("warnings = %d, want 2:\n%s", got, logs.String())
	}
}
