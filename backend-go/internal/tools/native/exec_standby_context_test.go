package native

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// handoverProvider is a test-only provider whose snapshot content is read when the files are
// written, so a test sees whether a standby's snapshot is the call's current one.
type handoverProvider struct {
	content *atomic.Pointer[string]
}

func (handoverProvider) Spec() execenv.ProviderSpec {
	return execenv.ProviderSpec{
		Section: "handover",
		Variables: []execenv.VarSpec{
			{Name: "JAD_HANDOVER_VALUE", Kind: execenv.VarValue, Description: "Test value."},
			{Name: "JAD_HANDOVER_FILE", Kind: execenv.VarSnapshot, ManifestKey: "file", Description: "Test snapshot read at write time."},
		},
	}
}

func (p handoverProvider) Build(_ execenv.Source, out *execenv.Builder) error {
	out.Value("JAD_HANDOVER_VALUE", "handover")
	out.Snapshot("JAD_HANDOVER_FILE", "handover.txt", func() ([]byte, error) { return []byte(*p.content.Load()), nil })
	return nil
}

// standbyContextSetup is a workspace, standby settings writing into out, and exec's context
// options with the registered providers, the handover provider and a logger that counts
// warnings.
type standbyContextSetup struct {
	root     string
	out      string
	settings sessionfs.NativeExecSettings
	pool     *standbyPool
	content  *atomic.Pointer[string]
	logs     *lockedBuffer
}

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

// takeWarnings returns the warnings logged since the last call and forgets them.
func (b *lockedBuffer) takeWarnings() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	count := strings.Count(b.data.String(), "level=WARN")
	b.data.Reset()
	return count
}

func newStandbyContextSetup(t *testing.T, writeFile func(string, []byte) error) standbyContextSetup {
	t.Helper()
	requireInterpreters(t, "bash", "python3")
	setup := standbyContextSetup{root: t.TempDir(), out: t.TempDir(), content: &atomic.Pointer[string]{}, logs: &lockedBuffer{}}
	setup.pool = isolateStandbyPool(t)
	first := "first"
	setup.content.Store(&first)
	setup.settings = standbyExecSettings()
	setup.settings.Child = bashTestSettings(t, setup.root)
	setup.settings.Child.Env["OUT"] = setup.out
	useExecContextOptions(t, execenv.Options{
		Providers: append(slices.Clone(execenv.Providers), handoverProvider{content: setup.content}),
		WriteFile: writeFile,
		Logger:    slog.New(slog.NewTextHandler(setup.logs, nil)),
	})
	return setup
}

// standbyContextView is what one call's program saw: its JAD_* variables and the content of
// each file they name in the call's scratch directory, with that directory written <dir>,
// its process id and its rendered result.
type standbyContextView struct {
	Env   map[string]string `json:"env"`
	Files map[string]string `json:"files"`
	PID   int               `json:"pid"`
	text  string
}

const standbyContextCode = `import os, json
d = os.path.dirname(os.environ['JAD_RESULT'])
env = {k: v.replace(d, '<dir>') for k, v in os.environ.items() if k.startswith('JAD_')}
files = {}
for k, v in os.environ.items():
    if k.startswith('JAD_') and v.startswith(d + os.sep) and os.path.isfile(v):
        files[k] = open(v).read().replace(d, '<dir>')
json.dump({'env': env, 'files': files, 'pid': os.getpid()}, open(os.path.join(os.environ['OUT'], 'view.json'), 'w'))
print('done')
`

// call runs the probe code as execution with the owner's plan mode, in settings (the setup's
// unless changed).
func (setup standbyContextSetup) call(t *testing.T, settings sessionfs.NativeExecSettings, execution tools.ExecutionContext, ownerPlanMode bool) standbyContextView {
	t.Helper()
	_ = os.Remove(filepath.Join(setup.out, "view.json"))
	arguments := normalizeExecArguments(map[string]any{"lang": "python", "code": standbyContextCode}, settings.DefaultLang)
	res, _ := executeNativeExecAsync(context.Background(), arguments, settings, "", execution, ownerPlanMode, nil)
	text, _ := tools.Render(tools.ResultFormatV1, execution.CallID, res)
	if got := execContent(text); got != "done\n" {
		t.Fatalf("the call did not run to its end: %q\n%s", got, text)
	}
	data, err := os.ReadFile(filepath.Join(setup.out, "view.json"))
	if err != nil {
		t.Fatalf("the program saved no view: %v\n%s", err, text)
	}
	var view standbyContextView
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatal(err)
	}
	view.text = text
	return view
}

// cold is the setup's settings without standbys: every call is a fresh start.
func (setup standbyContextSetup) cold() sessionfs.NativeExecSettings {
	settings := setup.settings
	settings.StandbyPool = 0
	return settings
}

func (setup standbyContextSetup) execution() tools.ExecutionContext {
	return tools.ExecutionContext{CallID: "exec-call", WorkspaceRoot: setup.root, SessionDir: setup.root}
}

// idleStandbyPIDs are the process ids of the standbys waiting in pool.
func idleStandbyPIDs(pool *standbyPool) []int {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	var pids []int
	for _, list := range pool.idle {
		for _, process := range list {
			pids = append(pids, process.child.command.Process.Pid)
		}
	}
	return pids
}

// warmStandby makes one call that starts a standby of its key and waits until it is ready; it
// returns the process ids then waiting.
func (setup standbyContextSetup) warmStandby(t *testing.T, execution tools.ExecutionContext, ownerPlanMode bool) []int {
	t.Helper()
	setup.call(t, setup.settings, execution, ownerPlanMode)
	waitForReadyStandby(t, setup.pool, 1)
	return idleStandbyPIDs(setup.pool)
}

func requireSameContext(t *testing.T, fresh, standby standbyContextView) {
	t.Helper()
	if !maps.Equal(fresh.Env, standby.Env) {
		t.Errorf("variables differ\nfresh:   %v\nstandby: %v", fresh.Env, standby.Env)
	}
	if !maps.Equal(fresh.Files, standby.Files) {
		t.Errorf("files differ\nfresh:   %v\nstandby: %v", fresh.Files, standby.Files)
	}
}

// TestExecStandbyContextIsTheFreshStartsContext: a call served by a standby sees the same
// JAD_* values and the same manifest and snapshot content as a fresh start with the same
// context; the snapshot is the one current at handover, not at the standby's start; and a
// configured contract name the call does not generate reaches neither (design §9, §13).
func TestExecStandbyContextIsTheFreshStartsContext(t *testing.T) {
	setup := newStandbyContextSetup(t, nil)
	setup.settings.Child.Env["JAD_SUBAGENT_RUN_DIR"] = "/stale/configured"
	execution := setup.execution()
	waiting := setup.warmStandby(t, execution, false)
	current := "current at handover"
	setup.content.Store(&current)
	setup.logs.takeWarnings()

	fresh := setup.call(t, setup.cold(), execution, false)
	standby := setup.call(t, setup.settings, execution, false)
	if !slices.Contains(waiting, standby.PID) {
		t.Fatalf("the call did not run in the waiting standby (pid %d, waiting %v)\n%s", standby.PID, waiting, standby.text)
	}
	requireSameContext(t, fresh, standby)
	if got := standby.Files["JAD_HANDOVER_FILE"]; got != current {
		t.Errorf("the standby's snapshot = %q, want the content at handover %q", got, current)
	}
	for _, name := range []string{"JAD_CONTEXT_FILE", "JAD_HANDOVER_VALUE", "JAD_AGENT_KIND", "JAD_PLAN_MODE", "JAD_WORK_ROOT"} {
		if _, ok := standby.Env[name]; !ok {
			t.Errorf("%s is not set in the standby: %v", name, standby.Env)
		}
	}
	if value, ok := standby.Env["JAD_SUBAGENT_RUN_DIR"]; ok {
		t.Errorf("a configured JAD_SUBAGENT_RUN_DIR reached the standby: %q", value)
	}
	if warnings := setup.logs.takeWarnings(); warnings != 0 {
		t.Errorf("%d warnings logged for calls without failures", warnings)
	}
}

// TestExecStandbyHandoverWriteFailureStartsFresh: when a file cannot be written at handover,
// the standby is not used and the call starts fresh, with the result a fresh-launch failure
// has: only that variable unset, the manifest naming the error, one warning (design §9).
func TestExecStandbyHandoverWriteFailureStartsFresh(t *testing.T) {
	var failing atomic.Bool
	write := func(path string, data []byte) error {
		if failing.Load() {
			return writeFailingFor("handover.txt")(path, data)
		}
		return os.WriteFile(path, data, 0o600)
	}
	setup := newStandbyContextSetup(t, write)
	execution := setup.execution()
	waiting := setup.warmStandby(t, execution, false)
	failing.Store(true)
	setup.logs.takeWarnings()

	fresh := setup.call(t, setup.cold(), execution, false)
	if warnings := setup.logs.takeWarnings(); warnings != 1 {
		t.Errorf("a fresh-launch write failure logged %d warnings, want 1", warnings)
	}
	_, _, takenBefore := setup.pool.stats()
	standby := setup.call(t, setup.settings, execution, false)
	if _, _, taken := setup.pool.stats(); taken != takenBefore+1 {
		t.Fatal("the call took no standby, so the handover was not tried")
	}
	if slices.Contains(waiting, standby.PID) {
		t.Fatalf("the call ran in the standby whose handover write failed (pid %d)", standby.PID)
	}
	if warnings := setup.logs.takeWarnings(); warnings != 1 {
		t.Errorf("a handover write failure logged %d warnings, want 1", warnings)
	}
	requireSameContext(t, fresh, standby)
	if execComparable(fresh.text) != execComparable(standby.text) {
		t.Errorf("results differ\nfresh:   %s\nstandby: %s", fresh.text, standby.text)
	}
	if _, ok := standby.Env["JAD_HANDOVER_FILE"]; ok {
		t.Error("the variable of the snapshot that failed is set")
	}
	if _, ok := standby.Env["JAD_CONTEXT_FILE"]; !ok {
		t.Fatalf("JAD_CONTEXT_FILE is unset after a snapshot failure: %v", standby.Env)
	}
	if manifest := standby.Files["JAD_CONTEXT_FILE"]; !strings.Contains(manifest, "handover.txt") {
		t.Errorf("the manifest names no error for handover.txt:\n%s", manifest)
	}
}

// TestExecStandbyDeclinedCallStartsFreshWithTheContext: a call the standby declines starts
// fresh with the same context as a call that never tried a standby (decision N9).
func TestExecStandbyDeclinedCallStartsFreshWithTheContext(t *testing.T) {
	setup := newStandbyContextSetup(t, nil)
	setup.settings.Child.Env["JAD_SUBAGENT_RUN_DIR"] = "/stale/configured"
	python := setup.settings.Langs["python"]
	python.Standby = ""
	python.StandbyCode = "import os\nf = os.fdopen(3, 'rb')\nsource = f.read()\nf.close()\nif source:\n    os.write(4, b'F')\nos._exit(0)\n"
	setup.settings.Langs = maps.Clone(setup.settings.Langs)
	setup.settings.Langs["python"] = python
	execution := setup.execution()
	waiting := setup.warmStandby(t, execution, false)

	fresh := setup.call(t, setup.cold(), execution, false)
	_, _, takenBefore := setup.pool.stats()
	declined := setup.call(t, setup.settings, execution, false)
	if _, _, taken := setup.pool.stats(); taken != takenBefore+1 {
		t.Fatal("the call took no standby, so it was not declined")
	}
	if slices.Contains(waiting, declined.PID) {
		t.Fatal("the declining standby ran the call")
	}
	requireSameContext(t, fresh, declined)
	if _, ok := declined.Env["JAD_CONTEXT_FILE"]; !ok {
		t.Fatalf("the declined call has no context: %v", declined.Env)
	}
	if value, ok := declined.Env["JAD_SUBAGENT_RUN_DIR"]; ok {
		t.Errorf("a configured JAD_SUBAGENT_RUN_DIR reached the declined call: %q", value)
	}
}

// TestExecStandbyPartitionsByRunAndMode: a standby started for one run, or for the owner's
// other plan mode, is not taken; an unchanged context still takes it (design §9, §13).
func TestExecStandbyPartitionsByRunAndMode(t *testing.T) {
	setup := newStandbyContextSetup(t, nil)
	runWith := func(messages string) *tools.RunInfo {
		path := filepath.Join(setup.root, messages)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return &tools.RunInfo{SessionName: "s", MessagesFile: func() string { return path }}
	}
	first := setup.execution()
	first.Run = runWith("first.jsonl")
	other := setup.execution()
	other.Run = runWith("other.jsonl")
	taken := func() int {
		_, _, count := setup.pool.stats()
		return count
	}

	setup.warmStandby(t, first, false)
	before := taken()
	setup.call(t, setup.settings, other, false)
	if taken() != before {
		t.Fatal("a call of another run took the standby")
	}
	waiting := idleStandbyPIDs(setup.pool)
	reused := setup.call(t, setup.settings, first, false)
	if taken() != before+1 || !slices.Contains(waiting, reused.PID) {
		t.Fatalf("an unchanged context did not run in its standby (pid %d, waiting %v)", reused.PID, waiting)
	}
	if !strings.HasSuffix(reused.Env["JAD_MESSAGES_FILE"], "first.jsonl") {
		t.Errorf("JAD_MESSAGES_FILE = %q, want the run's own", reused.Env["JAD_MESSAGES_FILE"])
	}

	// A plan-mode owner and a read_only call outside plan mode start in the same form; only
	// JAD_PLAN_MODE tells them apart.
	planned := setup.execution()
	planned.PlanMode = true
	setup.pool.stopAll()
	setup.warmStandby(t, planned, true)
	before = taken()
	readOnly := setup.call(t, setup.settings, planned, false)
	if taken() != before {
		t.Fatal("a read_only call outside plan mode took the plan-mode owner's standby")
	}
	if readOnly.Env["JAD_PLAN_MODE"] != "0" {
		t.Errorf("JAD_PLAN_MODE = %q for a read_only call outside plan mode", readOnly.Env["JAD_PLAN_MODE"])
	}
}

// N10.1 / N8.4: under a live bwrap sandbox with standby_pool > 0, a writable call prewarms
// the read_only (plan-mode) standby form using PlanMode=true readability. The subsequent
// read_only call runs in that prewarmed standby PID, sees paths outside PlanWritablePaths
// unset in JAD_* and marked readable:false in context.json, and keeps JAD_PLAN_MODE=0.
func TestExecStandbyPrewarmReadOnlyUnderBwrap(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "python3")
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	realPython, err := filepath.EvalSymlinks(pythonPath)
	if err != nil {
		realPython = pythonPath
	}

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	outsideDir := t.TempDir()
	if real, err := filepath.EvalSymlinks(outsideDir); err == nil {
		outsideDir = real
	}
	outsideWritable := filepath.Join(outsideDir, "rw-only.md")
	outsideUnreadable := filepath.Join(outsideDir, "never-read.md")
	for _, f := range []string{outsideWritable, outsideUnreadable} {
		if err := os.WriteFile(f, []byte("prompt doc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	pool := isolateStandbyPool(t)
	settings := standbyExecSettings()
	settings.ResultMaxBytes = 256 * 1024
	settings.Child = bashTestSettings(t, root)
	// Include Python installation root in ReadPaths so python3 runs inside bwrap with narrow ReadPaths.
	pythonRoot := filepath.Dir(filepath.Dir(realPython))
	settings.Child.Sandbox = &sessionfs.SandboxSettings{
		Tools:             []string{"exec"},
		Backend:           sessionfs.SandboxBackendBwrap,
		Executable:        "bwrap",
		ReadPaths:         []string{sessionfs.SandboxSystemPlaceholder, "{workspace}", pythonRoot},
		WritablePaths:     []string{"{workspace}", "{tmp}", outsideWritable},
		PlanWritablePaths: []string{"{tmp}"},
	}
	pyLang := settings.Langs["python"]
	pyLang.Argv = []string{realPython, "-c", "{code}"}
	settings.Langs = maps.Clone(settings.Langs)
	settings.Langs["python"] = pyLang

	execution := tools.ExecutionContext{
		CallID:        "bwrap-prewarm",
		WorkspaceRoot: root,
		SessionDir:    root,
		ResultFormat:  tools.ResultFormatV2,
		Run: &tools.RunInfo{
			SessionName: "s",
			PromptFiles: []string{outsideWritable, outsideUnreadable},
		},
	}

	probeCode := `import os, json
env = {k: v for k, v in os.environ.items() if k.startswith("JAD_")}
manifest = json.load(open(os.environ["JAD_CONTEXT_FILE"]))
json.dump({"env": env, "manifest": manifest, "work_dir": os.path.dirname(os.environ["JAD_CONTEXT_FILE"])}, open(os.environ["JAD_RESULT"], "w"), indent=2)
`
	execTool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	runProbe := func(readOnly bool) (map[string]string, map[string]any, string) {
		args := execTool.NormalizeArguments(map[string]any{
			"lang":      "python",
			"code":      probeCode,
			"read_only": readOnly,
		})
		text, execErr := execToolText(execTool, context.Background(), args, execution)
		if execErr != nil {
			t.Fatalf("read_only=%v Execute error: %v", readOnly, execErr)
		}
		out := strings.TrimSpace(strings.TrimPrefix(execBodyV2(text), "[result]\n"))
		var payload struct {
			Env      map[string]string `json:"env"`
			Manifest map[string]any    `json:"manifest"`
			WorkDir  string            `json:"work_dir"`
		}
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("read_only=%v output is not JSON: %v\nraw:\n%s", readOnly, err, text)
		}
		return payload.Env, payload.Manifest, payload.WorkDir
	}

	idleWorkDirs := func() []string {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		var dirs []string
		for _, list := range pool.idle {
			for _, process := range list {
				dirs = append(dirs, process.workDir)
			}
		}
		return dirs
	}

	// 1. Writable call: outsideWritable is readable (WritablePaths); prewarms both forms.
	rwEnv, _, _ := runProbe(false)
	if rwEnv["JAD_PROMPT_FILES"] != outsideWritable {
		t.Fatalf("writable call JAD_PROMPT_FILES = %q, want %q", rwEnv["JAD_PROMPT_FILES"], outsideWritable)
	}
	waitForReadyStandby(t, pool, 2)
	waitingDirs := idleWorkDirs()
	_, _, takenBefore := pool.stats()

	// 2. read_only call: must hit the prewarmed plan-mode standby, where outsideWritable is
	// unreadable because ForPlanMode switches WritablePaths to PlanWritablePaths ({tmp}).
	roEnv, roManifest, roDir := runProbe(true)
	if _, _, taken := pool.stats(); taken != takenBefore+1 {
		t.Fatalf("read_only call did not take a standby: taken %d -> %d", takenBefore, taken)
	}
	if !slices.Contains(waitingDirs, roDir) {
		t.Fatalf("read_only call workDir %q was not one of the prewarmed standbys %v", roDir, waitingDirs)
	}
	if roEnv["JAD_PLAN_MODE"] != "0" {
		t.Errorf("JAD_PLAN_MODE = %q, want 0 (owning run is not in plan mode)", roEnv["JAD_PLAN_MODE"])
	}
	if v, ok := roEnv["JAD_PROMPT_FILES"]; ok {
		t.Errorf("JAD_PROMPT_FILES = %q in read_only bwrap standby, want unset", v)
	}
	promptSec, _ := roManifest["prompt"].(map[string]any)
	files, _ := promptSec["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("manifest prompt.files = %v, want 2 entries", files)
	}
	for _, raw := range files {
		entry, _ := raw.(map[string]any)
		if entry["readable"] != false {
			t.Errorf("prompt file %v marked readable in read_only bwrap standby", entry)
		}
	}
}
