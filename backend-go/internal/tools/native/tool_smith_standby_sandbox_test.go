package native

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// toolSmithSpillFixture is a workspace W whose call runs in W/sub, with the profile state folder
// (and the spill folder in it) outside the call's workspace, and a secret file beside the
// workspace that no read path shows.
type toolSmithSpillFixture struct {
	sub, spillDir, secret, sentinel string
	execution                       tools.ExecutionContext
}

func newToolSmithSpillFixture(t *testing.T) toolSmithSpillFixture {
	t.Helper()
	w := realTempDir(t)
	f := toolSmithSpillFixture{sub: filepath.Join(w, "sub")}
	state := filepath.Join(w, ".jad", "state", "s1", "dev", "coder")
	f.spillDir = filepath.Join(state, "tools", ".tool-smith-output")
	f.secret = filepath.Join(w, "secret.txt")
	f.sentinel = filepath.Join(f.spillDir, "sentinel.txt")
	for _, dir := range []string{f.sub, f.spillDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(f.sentinel, []byte("spill-sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.secret, []byte("host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.execution = tools.ExecutionContext{CallID: "smith-call", WorkspaceRoot: f.sub, WorkspaceDir: w, SessionDir: filepath.Join(w, ".jad", "state", "s1"), ProfileStateDir: state}
	return f
}

// settings are tool_smith settings with a one-standby pool, reads limited to the system folders,
// the workspace and extra, and the spill folder on or off.
func (f toolSmithSpillFixture) settings(t *testing.T, spill bool, extra ...string) sessionfs.NativeToolSmithSettings {
	t.Helper()
	settings := bridgeSettings(t, f.sub)
	settings.StandbyPool, settings.StandbyIdleMs, settings.StandbyMax = 1, 60_000, 8
	settings.Child.Sandbox = restrictedExecSandbox(extra...)
	settings.Child.Spill = sessionfs.NativeBashSpillSettings{Enabled: spill, Keep: "always", CapBytes: 4096, StorageDir: f.spillDir}
	return settings
}

// TestToolSmithStandbyStartsWithTheSpillFolderMounted: a standby is started in the sandbox a
// fresh start has, so under restricted reads the spill folder, and only it, is bound read-only
// (T-095 M3-1); with the spill off the folder is not bound.
func TestToolSmithStandbyStartsWithTheSpillFolderMounted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spill bool
	}{{"spill on", true}, {"spill off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolateStandbyPool(t)
			spawned := make(chan standbySpawn, 8)
			pool.start = func(spawn standbySpawn) (*standbyProcess, error) {
				spawned <- spawn
				return nil, os.ErrClosed
			}
			f := newToolSmithSpillFixture(t)
			settings := f.settings(t, tc.spill)
			original := settings.Child.Sandbox
			readsBefore := slices.Clone(original.ReadPaths)
			if process := takeToolSmithStandby(settings, "", f.execution, false); process != nil {
				t.Fatal("the pool held a standby before any start")
			}
			var spawn standbySpawn
			select {
			case spawn = <-spawned:
			case <-time.After(10 * time.Second):
				t.Fatal("no standby was started")
			}
			if !slices.Equal(original.ReadPaths, readsBefore) {
				t.Fatalf("the settings' sandbox changed: %v", original.ReadPaths)
			}
			if spawn.sandbox == nil || spawn.sandbox.Backend != sessionfs.SandboxBackendBwrap {
				t.Fatalf("the standby has no bwrap sandbox: %+v", spawn.sandbox)
			}
			arguments := bwrapFor(spawn.sandbox, spawn.place, nil)
			readable := execPathReadable(spawn.sandbox, spawn.place)
			if readable(f.secret) || readable(filepath.Dir(f.sentinel)) != tc.spill {
				t.Errorf("readability: secret %v, spill folder %v, want spill %v", readable(f.secret), readable(filepath.Dir(f.sentinel)), tc.spill)
			}
			if !tc.spill {
				if !slices.Equal(spawn.sandbox.ReadPaths, readsBefore) {
					t.Errorf("spill off changed the reads: %v", spawn.sandbox.ReadPaths)
				}
				if got := bindCount(arguments, f.spillDir); got != 0 {
					t.Errorf("the spill folder is bound %d times with the spill off: %v", got, arguments)
				}
				return
			}
			if want := append(slices.Clone(readsBefore), f.spillDir); !slices.Equal(spawn.sandbox.ReadPaths, want) {
				t.Fatalf("read paths = %v, want %v", spawn.sandbox.ReadPaths, want)
			}
			if got := bindCount(arguments, f.spillDir); got != 1 {
				t.Errorf("bwrap binds the spill folder read-only %d times, want 1: %v", got, arguments)
			}
			for index := 0; index+1 < len(arguments); index++ {
				if (arguments[index] == "--bind" || arguments[index] == "--bind-try") && arguments[index+1] == f.spillDir {
					t.Errorf("the spill folder is bound writable: %v", arguments)
				}
			}
			if bindCount(arguments, f.secret) != 0 || bindCount(arguments, f.execution.ProfileStateDir) != 0 {
				t.Errorf("more than the spill folder is bound: %v", arguments)
			}
		})
	}
}

// toolSmithSpillProbe reads the spill sentinel and the secret, and tries to write into the spill
// folder, from the script. It names what happened, so a failure is not mistaken for another.
const toolSmithSpillProbe = `
const fs = await import('node:fs');
const attempt = (name, run) => { try { console.log(name + ': ' + run()); } catch (e) { console.log(name + ': error ' + (e && e.code)); } };
attempt('spill', () => fs.readFileSync(%q, 'utf8'));
attempt('secret', () => fs.readFileSync(%q, 'utf8'));
attempt('tamper', () => { fs.writeFileSync(%q, 'x'); return 'written'; });
`

// TestToolSmithStandbyReadsItsSpillFolderUnderRealBwrap: under real bwrap with restricted reads,
// a script in a tool_smith standby reads a file of the spill folder, outside the workspace, and
// cannot change it; a file beside the workspace is unreadable, while the same script with no
// sandbox reads it, so the probe can tell the two apart.
func TestToolSmithStandbyReadsItsSpillFolderUnderRealBwrap(t *testing.T) {
	requireBwrap(t)
	f := newToolSmithSpillFixture(t)
	settings := f.settings(t, true)
	// The interpreter lives outside the system folders: its install folder, resolved through
	// the links, is the only read path added.
	interpreter := toolSmithInterpreter(t)
	binary, err := exec.LookPath(interpreter[0])
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(binary); err == nil {
		binary = real
	}
	interpreter[0] = binary
	settings.Interpreter = interpreter
	settings.Child.Sandbox = restrictedExecSandbox(filepath.Dir(filepath.Dir(binary)))
	tamper := filepath.Join(f.spillDir, "tamper.txt")
	code := fmt.Sprintf(toolSmithSpillProbe, f.sentinel, f.secret, tamper)
	t.Logf("interpreter %v, extra read path %s", interpreter, filepath.Dir(filepath.Dir(binary)))

	pool := isolateStandbyPool(t)
	runExecution := func(settings sessionfs.NativeToolSmithSettings) string {
		res, _ := executeToolSmith(t.Context(), normalizeToolSmithArguments(map[string]any{"code": code}), settings, "", nil, f.execution, nil)
		rendered, _ := tools.Render(res)
		return execContent(rendered)
	}
	// Control: with no sandbox the secret is readable, so its absence below is the sandbox's doing.
	open := settings
	open.Child.Sandbox, open.StandbyPool = nil, 0
	if got := runExecution(open); !strings.Contains(got, "secret: host-secret") {
		t.Fatalf("the probe cannot read the secret without a sandbox:\n%s", got)
	}
	if err := os.Remove(tamper); err != nil {
		t.Fatalf("the unsandboxed control did not write the tamper file: %v", err)
	}
	check := func(form, got string) {
		t.Helper()
		for _, want := range []string{"spill: spill-sentinel", "secret: error ", "tamper: error "} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s: no %q in\n%s", form, want, got)
			}
		}
		if strings.Contains(got, "host-secret") {
			t.Fatalf("%s: the secret was read:\n%s", form, got)
		}
		if _, err := os.Lstat(tamper); err == nil {
			t.Fatalf("%s: the spill folder was written", form)
		}
	}
	cold := settings
	cold.StandbyPool = 0
	check("fresh", runExecution(cold))
	runExecution(settings)
	waitForReadyStandby(t, pool, 1)
	_, _, before := pool.stats()
	got := runExecution(settings)
	if _, _, taken := pool.stats(); taken != before+1 {
		t.Fatalf("the call did not take a standby: taken %d -> %d\n%s", before, taken, got)
	}
	check("standby", got)
}
