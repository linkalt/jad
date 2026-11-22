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

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// spillMountFixture is a workspace W whose call runs in W/sub with restricted reads, the spill
// folder in the profile state folder under W/.jad/state (missing) and the profile's transcript
// beside it (T-069 D5, D7).
func spillMountFixture(t *testing.T, backend string) (place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill sessionfs.NativeBashSpillSettings, messages string) {
	t.Helper()
	w := realTempDir(t)
	sub := filepath.Join(w, "sub")
	state := filepath.Join(w, ".jad", "state", "s1", "dev", "coder")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	messages = filepath.Join(state, "messages.jsonl")
	if err := os.WriteFile(messages, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	place = sandboxPlace{workspace: sub, cwd: sub, tmp: realTempDir(t), sessionDir: filepath.Join(w, ".jad", "state", "s1"), workspaceDir: w, profileState: state}
	sandbox = &sessionfs.SandboxSettings{
		Tools: []string{"exec"}, Backend: backend, Executable: backend,
		ReadPaths: []string{"{workspace}"}, WritablePaths: []string{"{workspace}", "{tmp}"},
	}
	spill = sessionfs.NativeBashSpillSettings{Enabled: true, Keep: "always", CapBytes: 1024, StorageDir: filepath.Join(state, "tools", ".exec-output")}
	return place, sandbox, spill, messages
}

// Only the spill folder is added, read-only, to a copy of the read paths, after it is made;
// the profile state folder and its transcript stay unreadable (D7).
func TestSandboxWithSpillDirMountsOnlyTheSpillFolder(t *testing.T) {
	place, sandbox, spill, messages := spillMountFixture(t, sessionfs.SandboxBackendBwrap)
	before := slices.Clone(sandbox.ReadPaths)
	form := sandboxWithSpillDir(sandbox, place, spill, nil)
	if form == sandbox {
		t.Fatal("restricted read paths did not get the spill folder")
	}
	if !slices.Equal(sandbox.ReadPaths, before) {
		t.Fatalf("the original read paths changed: %v", sandbox.ReadPaths)
	}
	if want := append(slices.Clone(before), spill.StorageDir); !slices.Equal(form.ReadPaths, want) {
		t.Fatalf("read paths = %v, want %v", form.ReadPaths, want)
	}
	if info, err := os.Stat(spill.StorageDir); err != nil || !info.IsDir() {
		t.Fatalf("the spill folder was not made: %v", err)
	}
	readable := execPathReadable(form, place)
	if !readable(spill.StorageDir) || execPathReadable(sandbox, place)(spill.StorageDir) {
		t.Error("readability does not follow the mount")
	}
	if readable(messages) || readable(place.profileState) || readable(place.workspaceDir) {
		t.Error("more than the spill folder became readable")
	}
	arguments := bwrapFor(form, place, nil)
	if got := bindCount(arguments, spill.StorageDir); got != 1 {
		t.Errorf("bwrap binds the spill folder read-only %d times, want 1: %v", got, arguments)
	}
	for index := 0; index+2 < len(arguments); index++ {
		if (arguments[index] == "--bind" || arguments[index] == "--bind-try") && arguments[index+1] == spill.StorageDir {
			t.Errorf("the spill folder is bound writable: %v", arguments)
		}
	}
	// Once there and readable, the same form is returned again: a standby's key stays put.
	if again := sandboxWithSpillDir(sandbox, place, spill, nil); !slices.Equal(again.ReadPaths, form.ReadPaths) {
		t.Fatalf("a second call gave %v", again.ReadPaths)
	}
	// A relative storage_dir is taken from the workspace root, as the spill writer takes it.
	relative := spill
	relative.StorageDir = "../outside-spill"
	if got := sandboxWithSpillDir(sandbox, place, relative, nil); !slices.Contains(got.ReadPaths, filepath.Join(place.workspaceDir, "outside-spill")) {
		t.Fatalf("relative storage_dir: %v", got.ReadPaths)
	}

	place, seatbelt, spill, _ := spillMountFixture(t, sessionfs.SandboxBackendSeatbelt)
	allowed := seatbeltProfile(sandboxWithSpillDir(seatbelt, place, spill, nil), place, sandboxExpander(place))
	if !strings.Contains(allowed, "(subpath "+seatbeltString(spill.StorageDir)+")") {
		t.Errorf("seatbelt does not allow the spill folder:\n%s", allowed)
	}
}

// Where the child could not read the spill folder anyway, or need not get it, the sandbox is
// returned as it is and no folder is made: a hidden path (as written or through a link), a
// hidden profile folder, a profile-own folder, spill off, whole reads, the command backend.
func TestSandboxWithSpillDirMakesNoFolderItWouldNotShow(t *testing.T) {
	for name, adjust := range map[string]func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string){
		"hidden": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			sandbox.HidePaths = []string{"{profile_state}/tools"}
		},
		"hidden through a link": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			link := filepath.Join(place.workspaceDir, "state-link")
			if err := os.Symlink(place.profileState, link); err != nil {
				t.Fatal(err)
			}
			sandbox.HidePaths = []string{link}
		},
		"a link into a hidden folder": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			secret := filepath.Join(place.workspaceDir, "secret")
			if err := os.Mkdir(secret, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secret, filepath.Join(place.profileState, "tools")); err != nil {
				t.Fatal(err)
			}
			sandbox.HidePaths = []string{secret}
		},
		"profile hidden": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			sandbox.ProfileHidden = []string{place.profileState}
		},
		"profile own": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			*own = []string{filepath.Join(place.profileState, "tools")}
		},
		"spill off": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			spill.Enabled = false
		},
		"older templates": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			spill.StorageDir, spill.StdoutFull = "", "{cwd}/.bash-output/bash-{call_id}.{stream}.log"
		},
		"whole reads": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			sandbox.ReadPaths = []string{"/"}
		},
		"command backend": func(place sandboxPlace, sandbox *sessionfs.SandboxSettings, spill *sessionfs.NativeBashSpillSettings, own *[]string) {
			sandbox.Backend, sandbox.Command = sessionfs.SandboxBackendCommand, []string{"env"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			place, sandbox, spill, _ := spillMountFixture(t, sessionfs.SandboxBackendBwrap)
			want := filepath.Join(place.profileState, "tools", ".exec-output")
			var own []string
			adjust(place, sandbox, &spill, &own)
			if got := sandboxWithSpillDir(sandbox, place, spill, own); got != sandbox {
				t.Fatalf("got another sandbox: %v", got.ReadPaths)
			}
			if _, err := os.Lstat(want); err == nil {
				t.Fatal("a spill folder was made")
			}
			secret := filepath.Join(place.workspaceDir, "secret", ".exec-output")
			if _, err := os.Lstat(secret); err == nil {
				t.Fatal("a spill folder was made through the link")
			}
		})
	}
	// A spill folder the read paths already show (in the working directory) is left as it is.
	place, sandbox, spill, _ := spillMountFixture(t, sessionfs.SandboxBackendBwrap)
	spill.StorageDir = filepath.Join(place.cwd, ".exec-output")
	if err := os.Mkdir(spill.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := sandboxWithSpillDir(sandbox, place, spill, nil); got != sandbox {
		t.Fatalf("a readable spill folder was added: %v", got.ReadPaths)
	}
}

// Under bwrap with restricted reads and a working directory below W, exec's code reads the
// spill files of an earlier call (cut.full), fresh and from a standby, and cannot change them;
// the transcript beside them stays out of reach.
func TestExecReadsItsSpillFolderUnderRestrictedBwrapReads(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash", "python3")
	w := realTempDir(t)
	sub := filepath.Join(w, "sub")
	state := filepath.Join(w, ".jad", "state", "s1", "dev", "coder")
	for _, dir := range []string{sub, state} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	messages := filepath.Join(state, "messages.jsonl")
	if err := os.WriteFile(messages, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spillDir := filepath.Join(state, "tools", ".exec-output")
	pool := isolateStandbyPool(t)
	settings := standbyExecSettings()
	settings.Child = bashTestSettings(t, sub)
	settings.Child.Spill = sessionfs.NativeBashSpillSettings{Enabled: true, Keep: "always", CapBytes: 4096, StorageDir: spillDir}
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
	execution := tools.ExecutionContext{WorkspaceRoot: sub, WorkspaceDir: w, SessionDir: filepath.Join(w, ".jad", "state", "s1"), ProfileStateDir: state}
	call := func(id, lang, code string) string {
		execution := execution
		execution.CallID = id
		text, err := execToolText(tool, context.Background(), tool.NormalizeArguments(map[string]any{"lang": lang, "code": code}), execution)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	call("first", "bash", "echo first-output")
	entries, err := os.ReadDir(spillDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no spill file: %v %v", entries, err)
	}
	probe := `cat '` + spillDir + `'/*stdout*; echo x > '` + spillDir + `/tamper' 2>/dev/null && echo tampered || echo kept; ` +
		`test -r '` + messages + `' && echo transcript-visible || echo transcript-absent`
	check := func(form, out string) {
		t.Helper()
		for _, want := range []string{"first-output", "kept", "transcript-absent"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s: no %q in\n%s", form, want, out)
			}
		}
		if _, err := os.Lstat(filepath.Join(spillDir, "tamper")); err == nil {
			t.Fatalf("%s: the spill folder was written", form)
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
}
