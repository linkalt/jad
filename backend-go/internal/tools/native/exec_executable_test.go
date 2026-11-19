package native

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// executableFixture is a stand-in jad binary outside the workspace, a place, and a sandbox
// of backend whose read paths are restricted to the workspace.
func executableFixture(t *testing.T, backend string) (exe string, place sandboxPlace, sandbox *sessionfs.SandboxSettings) {
	t.Helper()
	bin := filepath.Join(realTempDir(t), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(bin, "jad")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	workspace := realTempDir(t)
	place = sandboxPlace{workspace: workspace, cwd: workspace, tmp: realTempDir(t)}
	sandbox = &sessionfs.SandboxSettings{
		Tools: []string{"exec"}, Backend: backend, Executable: backend,
		ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace}", "{tmp}"},
	}
	return exe, place, sandbox
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// bindCount is how often arguments hold the read-only bind of path onto itself.
func bindCount(arguments []string, path string) int {
	count := 0
	for index := 0; index+2 < len(arguments); index++ {
		if arguments[index] == "--ro-bind" && arguments[index+1] == path && arguments[index+2] == path {
			count++
		}
	}
	return count
}

func bwrapFor(sandbox *sessionfs.SandboxSettings, place sandboxPlace, network *sandboxNetwork) []string {
	return bwrapArguments(sandbox, place, sandboxExpander(place), network, "bash", "/usr/bin/bash", []string{"-c", "true"})
}

func TestSandboxWithExecutableBindsAndReadsOnlyTheBinaryUnderRestrictedReads(t *testing.T) {
	exe, place, sandbox := executableFixture(t, sessionfs.SandboxBackendBwrap)
	before := slices.Clone(sandbox.ReadPaths)
	form := sandboxWithExecutable(sandbox, place, exe)
	if form == sandbox {
		t.Fatal("restricted read paths did not get the binary")
	}
	if !slices.Equal(sandbox.ReadPaths, before) {
		t.Fatalf("the original read paths changed: %v", sandbox.ReadPaths)
	}
	if want := append(slices.Clone(before), exe); !slices.Equal(form.ReadPaths, want) {
		t.Fatalf("read paths = %v, want %v", form.ReadPaths, want)
	}
	if got := bindCount(bwrapFor(form, place, nil), exe); got != 1 {
		t.Errorf("bwrap binds the binary %d times, want 1", got)
	}
	if got := bindCount(bwrapFor(sandbox, place, nil), exe); got != 0 {
		t.Errorf("bwrap without the entry binds the binary %d times", got)
	}
	// Only the file: its folder stays out.
	sibling := filepath.Join(filepath.Dir(exe), "other")
	if err := os.WriteFile(sibling, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if execPathReadable(form, place)(sibling) || execPathReadable(form, place)(filepath.Dir(exe)) {
		t.Error("the folder of the binary is readable")
	}
	if !execPathReadable(form, place)(exe) || execPathReadable(sandbox, place)(exe) {
		t.Error("readability does not follow the bind")
	}
	source := execenv.Source{Executable: exe, Readable: execPathReadable(form, place)}
	if !source.CanRead(exe) {
		t.Error("JAD_EXECUTABLE would stay unset for a bound binary")
	}

	exe, place, seatbelt := executableFixture(t, sessionfs.SandboxBackendSeatbelt)
	allowed := seatbeltProfile(sandboxWithExecutable(seatbelt, place, exe), place, sandboxExpander(place))
	if !strings.Contains(allowed, "(subpath "+seatbeltString(exe)+")") {
		t.Errorf("seatbelt does not allow the binary:\n%s", allowed)
	}
	if strings.Contains(seatbeltProfile(seatbelt, place, sandboxExpander(place)), seatbeltString(exe)) {
		t.Error("seatbelt without the entry names the binary")
	}
}

func TestSandboxWithExecutableAddsNothingWhereTheBinaryIsReadableOrNoSandboxBinds(t *testing.T) {
	exe, place, sandbox := executableFixture(t, sessionfs.SandboxBackendBwrap)
	whole := *sandbox
	whole.ReadPaths = nil
	covered := *sandbox
	covered.ReadPaths = []string{"{workspace}", filepath.Dir(exe)}
	command := *sandbox
	command.Backend, command.Command = sessionfs.SandboxBackendCommand, []string{"wrap"}
	for name, given := range map[string]*sessionfs.SandboxSettings{"whole reads": &whole, "inside a read path": &covered, "command backend": &command} {
		if got := sandboxWithExecutable(given, place, exe); got != given {
			t.Errorf("%s: the sandbox changed to %+v", name, got)
		}
	}
	if got := bwrapFor(sandboxWithExecutable(&whole, place, exe), place, nil); !slices.Equal(got, bwrapFor(&whole, place, nil)) || bindCount(got, exe) != 0 {
		t.Errorf("whole reads got an entry: %v", got)
	}
	if !execPathReadable(&whole, place)(exe) || !execPathReadable(&covered, place)(exe) {
		t.Error("a binary readable through the read paths is judged unreadable")
	}
	if sandboxWithExecutable(sandbox, place, "") != sandbox || sandboxWithExecutable(nil, place, exe) != nil {
		t.Error("an unknown binary or no sandbox changed the sandbox")
	}
	if !execPathReadable(nil, place)(exe) {
		t.Error("without a sandbox the binary is not readable")
	}
	if (execenv.Source{Executable: "", Readable: execPathReadable(nil, place)}).CanRead("") {
		t.Error("an unknown binary is readable")
	}
}

func TestSandboxWithExecutableLeavesAHiddenBinaryUnboundAndUnreadable(t *testing.T) {
	exe, place, sandbox := executableFixture(t, sessionfs.SandboxBackendBwrap)
	for name, hide := range map[string][]string{"the binary": {exe}, "its folder": {filepath.Dir(exe)}, "a folder above": {filepath.Dir(filepath.Dir(exe))}} {
		hidden := *sandbox
		hidden.HidePaths = hide
		form := sandboxWithExecutable(&hidden, place, exe)
		if form != &hidden {
			t.Errorf("%s hidden: the binary was added: %v", name, form.ReadPaths)
		}
		if bindCount(bwrapFor(form, place, nil), exe) != 0 || execPathReadable(form, place)(exe) {
			t.Errorf("%s hidden: the binary is bound or readable", name)
		}
	}
	// The temp root of other calls is a fixed hidden rule.
	root, err := ensureSandboxTempRoot()
	if err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "jad")
	if err := os.WriteFile(inside, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(inside) })
	if form := sandboxWithExecutable(sandbox, place, inside); form != sandbox {
		t.Errorf("a binary in the sandbox temp root was added: %v", form.ReadPaths)
	}
}

func TestBwrapBindsTheBinaryOnceWithTheNetworkForwarder(t *testing.T) {
	exe, place, sandbox := executableFixture(t, sessionfs.SandboxBackendBwrap)
	sandbox.NetworkAllow, sandbox.ProxyPort = []string{"pypi.org"}, 3128
	form := sandboxWithExecutable(sandbox, place, exe)
	same := bwrapFor(form, place, &sandboxNetwork{socket: "/tmp/jad-netproxy-x/proxy.sock", forwarder: exe})
	if got := bindCount(same, exe); got != 1 {
		t.Errorf("the binary as forwarder is bound %d times, want 1: %v", got, same)
	}
	// The one bind left is the forwarder's, unchanged, after the hidden paths.
	if got, want := strings.Join(same, " "), "--ro-bind "+exe+" "+exe+" --bind /tmp/jad-netproxy-x/proxy.sock"; !strings.Contains(got, want) {
		t.Errorf("the forwarder bind moved: %s", got)
	}
	other := filepath.Join(filepath.Dir(exe), "jad-forwarder")
	both := bwrapFor(form, place, &sandboxNetwork{socket: "/tmp/jad-netproxy-x/proxy.sock", forwarder: other})
	if bindCount(both, exe) != 1 || bindCount(both, other) != 1 {
		t.Errorf("binary and forwarder: %v", both)
	}
	if !strings.Contains(strings.Join(both, " "), "--ro-bind "+other+" "+other+" --bind /tmp/jad-netproxy-x/proxy.sock") {
		t.Errorf("the forwarder bind changed: %v", both)
	}
}

// restrictedExecSandbox is a bwrap sandbox for exec that reads only the system folders, the
// workspace and extra.
func restrictedExecSandbox(extra ...string) *sessionfs.SandboxSettings {
	sandbox := bwrapSandbox()
	sandbox.ReadPaths = append([]string{sessionfs.SandboxSystemPlaceholder, "{workspace}"}, extra...)
	sandbox.PlanWritablePaths = []string{"{tmp}"}
	return sandbox
}

// Under bwrap with restricted reads, exec's code finds the jad binary (here the test binary,
// which serves as a fake language server) in JAD_EXECUTABLE and runs it; with the binary's
// folder hidden, the variable is unset and the file is not there.
func TestExecRunsJadExecutableUnderRestrictedBwrapReads(t *testing.T) {
	requireBwrap(t)
	exe := jadExecutable()
	if exe == "" {
		t.Fatal("the test binary was not found")
	}
	root, _, _ := sandboxDirs(t)
	code := `echo "exe=$JAD_EXECUTABLE"; test -r '` + exe + `' && echo visible || echo absent; ` +
		`if [ -n "$JAD_EXECUTABLE" ]; then JAD_FAKE_LSP=1 "$JAD_EXECUTABLE" </dev/null; echo "exit=$?"; fi`
	run := func(sandbox *sessionfs.SandboxSettings) string {
		settings := execTestSettings()
		settings.Child = bashTestSettings(t, root)
		settings.Child.Sandbox = sandbox
		tool, err := NewExecTool(settings, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := tools.NewCatalog([]tools.Tool{tool})
		if err != nil {
			t.Fatal(err)
		}
		return runExecCall(t, catalog, `{"lang":"bash","code":`+jsonString(code)+`}`, root)
	}
	if out := run(restrictedExecSandbox()); !strings.Contains(out, "exe="+exe+`\n`) || !strings.Contains(out, "visible") || !strings.Contains(out, "exit=0") {
		t.Fatalf("restricted reads:\n%s", out)
	}
	hidden := restrictedExecSandbox()
	hidden.HidePaths = []string{filepath.Dir(exe)}
	if out := run(hidden); !strings.Contains(out, `exe=\n`) || !strings.Contains(out, "absent") || strings.Contains(out, "exit=") {
		t.Fatalf("hidden binary:\n%s", out)
	}
}

// A standby starts with the binary bound as a fresh start does, so the call it takes runs
// "$JAD_EXECUTABLE" too.
func TestExecStandbyRunsJadExecutableUnderRestrictedBwrapReads(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "python3")
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(python); err == nil {
		python = real
	}
	exe := jadExecutable()
	root, _, _ := sandboxDirs(t)
	pool := isolateStandbyPool(t)
	settings := standbyExecSettings()
	settings.Child = bashTestSettings(t, root)
	settings.Child.Sandbox = restrictedExecSandbox(filepath.Dir(filepath.Dir(python)))
	lang := settings.Langs["python"]
	lang.Argv = []string{python, "-c", "{code}"}
	settings.Langs = maps.Clone(settings.Langs)
	settings.Langs["python"] = lang
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	code := `import os, subprocess
exe = os.environ.get("JAD_EXECUTABLE", "")
code = subprocess.run([exe], env={**os.environ, "JAD_FAKE_LSP": "1"}, stdin=subprocess.DEVNULL).returncode if exe else -1
open(os.environ["JAD_RESULT"], "w").write(exe + "|" + str(code))
`
	call := func() string {
		arguments := tool.NormalizeArguments(map[string]any{"lang": "python", "code": code})
		text, err := execToolText(tool, context.Background(), arguments, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root, SessionDir: root, ResultFormat: tools.ResultFormatV2})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(strings.TrimPrefix(execBodyV2(text), "[result]\n"))
	}
	if got := call(); got != exe+"|0" {
		t.Fatalf("fresh start: %q, want %q", got, exe+"|0")
	}
	waitForReadyStandby(t, pool, 2)
	_, _, before := pool.stats()
	got := call()
	if _, _, taken := pool.stats(); taken != before+1 {
		t.Fatalf("the call did not take a standby: taken %d -> %d", before, taken)
	}
	if got != exe+"|0" {
		t.Fatalf("standby: %q, want %q", got, exe+"|0")
	}
}
