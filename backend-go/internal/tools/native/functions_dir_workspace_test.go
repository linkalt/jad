package native

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// libraryWorkspaceFixture is a workspace W whose call runs in W/sub: the saved helpers of exec
// are in W/.jad/exec, those of the project in W/sub/lib.
func libraryWorkspaceFixture(t *testing.T) (w, sub string) {
	t.Helper()
	w = realTempDir(t)
	sub = filepath.Join(w, "sub")
	for name, content := range map[string]string{
		filepath.Join(w, ".jad", "exec", "bash", "wlib.sh"): "#!/bin/bash\n# From W\necho from-w\n",
		filepath.Join(sub, "lib", "bash", "plib.sh"):        "#!/bin/bash\n# From the cwd\necho from-cwd\n",
		filepath.Join(w, ".jad", "functions", "wfn.ts"):     fnSource("wfn", "return 1;"),
		filepath.Join(sub, ".jad", "functions", "cwdfn.ts"): fnSource("cwdfn", "return 2;"),
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return w, sub
}

// The library is found under W when the call works in a folder below it, under the cwd for
// "{cwd}/...", under the cwd without a W; it never leaves the folder it is relative to, and a
// profile-own folder is refused (T-069 D8).
func TestResolveFunctionsDirFromWOrTheCWD(t *testing.T) {
	w, sub := libraryWorkspaceFixture(t)
	resolve := func(configured, workspaceDir string, own ...string) (string, string, error) {
		return resolveToolSmithFunctionsDir(configured, workspaceDir, sub, own)
	}
	if dir, realRoot, err := resolve(".jad/exec", w); err != nil || dir != filepath.Join(w, ".jad", "exec") || realRoot != w {
		t.Fatalf("default under W = %s, %s, %v", dir, realRoot, err)
	}
	if dir, realRoot, err := resolve("{cwd}/lib", w); err != nil || dir != filepath.Join(sub, "lib") || realRoot != sub {
		t.Fatalf("{cwd}/lib = %s, %s, %v", dir, realRoot, err)
	}
	if dir, realRoot, err := resolve("lib", ""); err != nil || dir != filepath.Join(sub, "lib") || realRoot != sub {
		t.Fatalf("without a W = %s, %s, %v", dir, realRoot, err)
	}
	if _, _, err := resolve("lib", w); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a plain relative one is not the cwd's: %v", err)
	}
	for _, bad := range []string{"{cwd}", "{cwd}/", "{cwd}/../x", "../x", "/abs", " ", "{cwd}x/lib"} {
		if _, _, err := resolve(bad, w); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q resolved: %v", bad, err)
		}
	}
	// A link inside W that leads out of it, and one inside the cwd that leads out of the cwd.
	outside := realTempDir(t)
	if err := os.MkdirAll(filepath.Join(outside, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, configured := range map[string]string{filepath.Join(w, "out"): "out/x", filepath.Join(sub, "out"): "{cwd}/out/x"} {
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		if _, _, err := resolve(configured, w); err == nil || !strings.Contains(err.Error(), "resolves outside") {
			t.Errorf("%s through a link out: %v", configured, err)
		}
	}
	own := filepath.Join(w, ".jad", "profile-own")
	if err := os.MkdirAll(filepath.Join(own, "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolve(".jad/profile-own/dev", w, own); err == nil || !strings.Contains(err.Error(), "profile-own") {
		t.Errorf("a profile-own library: %v", err)
	}
}

// With the call below W, exec and tool_smith list the helpers of W/.jad, and a library under
// "{cwd}/..." is the project's.
func TestHelperLibrariesAreFoundInWWhenTheCWDDiffers(t *testing.T) {
	w, sub := libraryWorkspaceFixture(t)
	execution := tools.ExecutionContext{CallID: "c", WorkspaceRoot: sub, WorkspaceDir: w}
	execSettings := execTestSettings()
	execSettings.FunctionsDir = ".jad/exec"
	execSettings.ListMaxResults, execSettings.ListMaxFiles, execSettings.ListHeaderBytes, execSettings.FunctionMaxBytes = 50, 200, 2048, 4096
	listing := func(settings sessionfs.NativeExecSettings) string {
		return renderedResult(t, executeExecList(map[string]any{}, settings, execution))
	}
	if out := listing(execSettings); !strings.Contains(out, "wlib.sh") || strings.Contains(out, "plib.sh") {
		t.Fatalf("exec list of the default library:\n%s", out)
	}
	execSettings.FunctionsDir = "{cwd}/lib"
	if out := listing(execSettings); !strings.Contains(out, "plib.sh") || strings.Contains(out, "wlib.sh") {
		t.Fatalf("exec list of {cwd}/lib:\n%s", out)
	}
	prepend, extra := execHelperEnvironment(execSettings, execSettings.Langs["bash"], "bash", w, sub)
	if extra[execFunctionsDirEnv] != filepath.Join(sub, "lib") || len(prepend) == 0 {
		t.Fatalf("helper environment of {cwd}/lib = %v %v", prepend, extra)
	}

	smith := fnStageSettings()
	smith.FunctionsDir = ".jad/functions"
	manifest := func(settings sessionfs.NativeToolSmithSettings) toolSmithFunctionsManifest {
		workDir := t.TempDir()
		if err := stageToolSmithFunctions(workDir, settings, w, sub); err != nil {
			t.Fatal(err)
		}
		return readFnManifest(t, workDir)
	}
	if got := manifest(smith); !slices.Equal(got.Callable, []string{"wfn"}) {
		t.Fatalf("tool_smith default library = %+v", got)
	}
	smith.FunctionsDir = "{cwd}/.jad/functions"
	if got := manifest(smith); !slices.Equal(got.Callable, []string{"cwdfn"}) {
		t.Fatalf("tool_smith {cwd}/.jad/functions = %+v", got)
	}
	if res := executeToolSmithList(map[string]any{}, smith, execution); !strings.Contains(renderedResult(t, res), "cwdfn") {
		t.Fatalf("tool_smith list of {cwd}/.jad/functions: %+v", res)
	}
}

func renderedResult(t *testing.T, res tools.Result) string {
	t.Helper()
	text, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func readFnManifest(t *testing.T, workDir string) toolSmithFunctionsManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(workDir, "fn-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest toolSmithFunctionsManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

// libraryMountFixture is a workspace W with the call in W/sub, restricted reads of {workspace}
// and the helper library in W/.jad/exec, outside them.
func libraryMountFixture(t *testing.T) (place sandboxPlace, sandbox *sessionfs.SandboxSettings, library string) {
	t.Helper()
	w, sub := libraryWorkspaceFixture(t)
	place = sandboxPlace{workspace: sub, cwd: sub, tmp: realTempDir(t), workspaceDir: w}
	sandbox = &sessionfs.SandboxSettings{
		Tools: []string{"exec"}, Backend: sessionfs.SandboxBackendBwrap, Executable: "bwrap",
		ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace}", "{tmp}"},
	}
	return place, sandbox, filepath.Join(w, ".jad", "exec")
}

// An existing library is bound read-only; nothing is made for one that is missing; a hidden
// path or a hidden profile folder over it keeps it out.
func TestSandboxWithReadPathBindsTheLibraryReadOnly(t *testing.T) {
	place, sandbox, library := libraryMountFixture(t)
	form := sandboxWithReadPath(sandbox, place, library)
	if form == sandbox || !slices.Equal(form.ReadPaths, append(slices.Clone(sandbox.ReadPaths), library)) {
		t.Fatalf("read paths = %v", form.ReadPaths)
	}
	if !execPathReadable(form, place)(filepath.Join(library, "bash", "wlib.sh")) || execPathReadable(sandbox, place)(library) {
		t.Fatal("readability does not follow the bind")
	}
	arguments := bwrapFor(form, place, nil)
	if bindCount(arguments, library) != 1 {
		t.Fatalf("not bound read-only once: %v", arguments)
	}
	for index := 0; index+2 < len(arguments); index++ {
		if (arguments[index] == "--bind" || arguments[index] == "--bind-try") && arguments[index+1] == library {
			t.Fatalf("the library is bound writable: %v", arguments)
		}
	}

	missing := filepath.Join(place.workspaceDir, ".jad", "functions-missing")
	if got := sandboxWithReadPath(sandbox, place, missing); got != sandbox {
		t.Fatalf("a missing library got a bind: %v", got.ReadPaths)
	}
	if _, err := os.Lstat(missing); err == nil {
		t.Fatal("a missing library was made")
	}
	hidden := *sandbox
	hidden.HidePaths = []string{library}
	if got := sandboxWithReadPath(&hidden, place, library); got != &hidden {
		t.Fatalf("a hidden library was bound: %v", got.ReadPaths)
	}
	profileHidden := *sandbox
	profileHidden.ProfileHidden = []string{filepath.Join(place.workspaceDir, ".jad")}
	if got := sandboxWithReadPath(&profileHidden, place, library); got != &profileHidden {
		t.Fatalf("a library in a hidden profile folder was bound: %v", got.ReadPaths)
	}
}

// A library or spill folder reached through a link outside the writable roots (a macOS /var,
// a workspace named through a link) is bound where the link leads; a link the child could have
// made, in a writable root, never gives more than the writable roots show (M3-2).
func TestSandboxReadFormsFollowLinksOutsideTheWritableRoots(t *testing.T) {
	place, sandbox, library := libraryMountFixture(t)
	link := filepath.Join(realTempDir(t), "w-link")
	if err := os.Symlink(place.workspaceDir, link); err != nil {
		t.Fatal(err)
	}
	viaLink := filepath.Join(link, ".jad", "exec")
	form := sandboxWithReadPath(sandbox, place, viaLink)
	if form == sandbox || !slices.Equal(form.ReadPaths[len(sandbox.ReadPaths):], []string{viaLink, library}) {
		t.Fatalf("a library through a link: %v", form.ReadPaths)
	}
	if !execPathReadable(form, place)(viaLink) || !execPathReadable(form, place)(library) {
		t.Fatal("not readable both ways")
	}
	if got := bindCount(bwrapFor(form, place, nil), library); got != 1 {
		t.Fatalf("bound %d times: %v", got, bwrapFor(form, place, nil))
	}

	// A link made inside the writable cwd that leads to a folder outside it.
	trap := filepath.Join(place.cwd, "trap")
	if err := os.Symlink(library, trap); err != nil {
		t.Fatal(err)
	}
	if got := sandboxWithReadPath(sandbox, place, trap); got != sandbox {
		t.Fatalf("a link in a writable root was followed: %v", got.ReadPaths)
	}
	// The spill folder: through the link it is made and bound at the real place; through the
	// writable link nothing is made where it leads.
	spill := sessionfs.NativeBashSpillSettings{Enabled: true, Keep: "always", CapBytes: 1024, StorageDir: filepath.Join(link, ".jad", "state", "tools", ".exec-output")}
	got := sandboxWithSpillDir(sandbox, place, spill, nil)
	real := filepath.Join(place.workspaceDir, ".jad", "state", "tools", ".exec-output")
	if got == sandbox || !slices.Contains(got.ReadPaths, real) || !slices.Contains(got.ReadPaths, spill.StorageDir) {
		t.Fatalf("a spill folder through a link: %v", got.ReadPaths)
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		t.Fatalf("the spill folder was not made: %v", err)
	}
	spill.StorageDir = filepath.Join(trap, "state", ".exec-output")
	if got := sandboxWithSpillDir(sandbox, place, spill, nil); got != sandbox {
		t.Fatalf("a spill folder through a writable link: %v", got.ReadPaths)
	}
	if _, err := os.Lstat(filepath.Join(library, "state")); err == nil {
		t.Fatal("a folder was made where the writable link leads")
	}
	// A link on the way that leads nowhere: nothing is made or bound.
	dangling := filepath.Join(place.workspaceDir, ".jad", "dangling")
	if err := os.Symlink(filepath.Join(place.workspaceDir, "not-there"), dangling); err != nil {
		t.Fatal(err)
	}
	spill.StorageDir = filepath.Join(dangling, ".exec-output")
	if forms, ok := sandboxReadForms(sandbox, place, spill.StorageDir); ok {
		t.Fatalf("forms behind a dangling link: %v", forms)
	}
	if got := sandboxWithSpillDir(sandbox, place, spill, nil); got != sandbox {
		t.Fatalf("a spill folder behind a dangling link: %v", got.ReadPaths)
	}
	if _, err := os.Lstat(filepath.Join(place.workspaceDir, "not-there")); err == nil {
		t.Fatal("a folder was made where the dangling link leads")
	}
}

// Under bwrap with restricted reads and the call below W, exec's code reads the helpers of
// W/.jad/exec (fresh and from a standby) and cannot change them; the library is never made.
func TestExecReadsTheWorkspaceLibraryUnderRestrictedBwrapReads(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash", "python3")
	w, sub := libraryWorkspaceFixture(t)
	library := filepath.Join(w, ".jad", "exec")
	pool := isolateStandbyPool(t)
	settings := standbyExecSettings()
	settings.FunctionsDir = ".jad/exec"
	settings.ListMaxResults, settings.ListMaxFiles, settings.ListHeaderBytes, settings.FunctionMaxBytes = 50, 200, 2048, 4096
	settings.Child = bashTestSettings(t, sub)
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(python); err == nil {
		python = real
	}
	settings.Child.Sandbox = restrictedExecSandbox(filepath.Dir(filepath.Dir(python)))
	lang := settings.Langs["python"]
	lang.Argv = []string{python, "-c", "{code}"}
	settings.Langs = maps.Clone(settings.Langs)
	settings.Langs["python"] = lang
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{WorkspaceRoot: sub, WorkspaceDir: w, SessionDir: t.TempDir()}
	call := func(id, lang, code string) string {
		execution := execution
		execution.CallID = id
		text, err := execToolText(tool, context.Background(), tool.NormalizeArguments(map[string]any{"lang": lang, "code": code}), execution)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	probe := `echo "dir=$JAD_FUNCTIONS_DIR"; cat "$JAD_FUNCTIONS_DIR/bash/wlib.sh"; wlib.sh; ` +
		`echo x > "$JAD_FUNCTIONS_DIR/bash/tamper" 2>/dev/null && echo tampered || echo kept`
	check := func(form, out string) {
		t.Helper()
		for _, want := range []string{"dir=" + library, "From W", "from-w", "kept"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: no %q in\n%s", form, want, out)
			}
		}
		if _, err := os.Lstat(filepath.Join(library, "bash", "tamper")); err == nil {
			t.Fatalf("%s: the library was written", form)
		}
	}
	check("fresh", call("fresh", "bash", probe))
	script := `import subprocess; print(subprocess.run(["bash", "-c", ` + jsonString(probe) + `], capture_output=True, text=True).stdout)`
	call("warm", "python", "print(1)")
	waitForReadyStandby(t, pool, 1)
	_, _, before := pool.stats()
	out := call("standby", "python", script)
	if _, _, taken := pool.stats(); taken != before+1 {
		t.Fatalf("the call did not take a standby: taken %d -> %d\n%s", before, taken, out)
	}
	check("standby", out)

	// A library that is not there is not made, and the call still runs.
	settings.FunctionsDir = ".jad/never"
	tool, err = NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := call("missing", "bash", "echo ok"); !strings.Contains(out, "ok") {
		t.Fatalf("a call with a missing library:\n%s", out)
	}
	if _, err := os.Lstat(filepath.Join(w, ".jad", "never")); err == nil {
		t.Fatal("a missing library was made")
	}
}
