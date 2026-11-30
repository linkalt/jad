package native

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/worktree"
)

// workspaceDirFixture is a workspace W whose session works in W/sub (cwd != W), with the
// profile's state folder and transcript under W/.jad/state and a sibling profile's beside it.
type workspaceDirFixture struct {
	workspace, cwd, sessionDir, profileState, sibling, messages string
	// tmp is the call's own temp folder, apart from W (t.TempDir lies in the system one).
	tmp string
}

func newWorkspaceDirFixture(t *testing.T) workspaceDirFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := filepath.Join(base, "w")
	f := workspaceDirFixture{
		workspace:    w,
		cwd:          filepath.Join(w, "sub"),
		sessionDir:   filepath.Join(w, ".jad", "state", "s1"),
		profileState: filepath.Join(w, ".jad", "state", "s1", "dev", "coder"),
		sibling:      filepath.Join(w, ".jad", "state", "s1", "dev", "other"),
		tmp:          filepath.Join(base, "call-tmp"),
	}
	f.messages = filepath.Join(f.profileState, "messages.jsonl")
	for _, dir := range []string{f.cwd, f.profileState, f.sibling, f.tmp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{f.messages, filepath.Join(f.sibling, "messages.jsonl")} {
		if err := os.WriteFile(file, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f workspaceDirFixture) execution() tools.ExecutionContext {
	return tools.ExecutionContext{
		CallID:          "c",
		WorkspaceRoot:   f.cwd,
		SessionDir:      f.sessionDir,
		WorkspaceDir:    f.workspace,
		ProfileStateDir: f.profileState,
		Run: &tools.RunInfo{
			Layout:       &sessionfs.Layout{Workspace: f.workspace},
			Config:       &sessionfs.SessionConfig{StateDir: f.sessionDir},
			SessionName:  "s1",
			MessagesFile: func() string { return f.messages },
		},
	}
}

func restrictedSandbox(read ...string) *sessionfs.SandboxSettings {
	return &sessionfs.SandboxSettings{
		Tools:         []string{"exec"},
		Backend:       sessionfs.SandboxBackendBwrap,
		Executable:    "bwrap",
		ReadPaths:     append([]string{"{system}", "{workspace}"}, read...),
		WritablePaths: []string{"{workspace}", "{tmp}"},
	}
}

// A call's place carries W and the profile state folder; {workspace} stays the working
// directory (D3) while {workspace_dir} and {profile_state} name W and the state folder (D4).
func TestExecutionPlaceFillsTheWorkspaceDirPlaceholders(t *testing.T) {
	f := newWorkspaceDirFixture(t)
	place := executionPlace(f.execution(), f.cwd, "/tmp/call")
	expand := sandboxExpander(place)
	for value, want := range map[string]string{
		"{workspace}":           f.cwd,
		"{cwd}":                 f.cwd,
		"{workspace_dir}":       f.workspace,
		"{workspace_dir}/docs":  filepath.Join(f.workspace, "docs"),
		"{profile_state}":       f.profileState,
		"{profile_state}/tools": filepath.Join(f.profileState, "tools"),
		"{session_dir}":         f.sessionDir,
	} {
		if got := expand(value); got != want {
			t.Errorf("%s = %q, want %q", value, got, want)
		}
	}
	empty := sandboxExpander(sandboxPlace{workspace: f.cwd, cwd: f.cwd})
	for _, value := range []string{"{workspace_dir}", "{profile_state}/tools"} {
		if got := empty(value); got != "" {
			t.Errorf("%s without a value = %q, want it left out", value, got)
		}
	}
}

// With cwd != W, a sandbox that shows only {workspace} shows neither W nor the state folder;
// {profile_state} shows the profile's own state but not a sibling's, {workspace_dir} shows W.
func TestSandboxPathReadableWithTheWorkspaceDirPlaceholders(t *testing.T) {
	f := newWorkspaceDirFixture(t)
	raw, _ := sandboxReadScopes(executionPlace(f.execution(), f.cwd, f.tmp))
	sibling := filepath.Join(f.sibling, "messages.jsonl")
	for _, test := range []struct {
		name               string
		read               []string
		messages, w, other bool
	}{
		{name: "workspace only", read: nil},
		{name: "profile state", read: []string{"{profile_state}"}, messages: true},
		{name: "workspace dir", read: []string{"{workspace_dir}"}, messages: true, w: true, other: true},
	} {
		sandbox := restrictedSandbox(test.read...)
		if got := sandboxPathReadable(sandbox, raw, f.messages); got != test.messages {
			t.Errorf("%s: messages readable = %v, want %v", test.name, got, test.messages)
		}
		if got := sandboxPathReadable(sandbox, raw, filepath.Join(f.workspace, "README.md")); got != test.w {
			t.Errorf("%s: W readable = %v, want %v", test.name, got, test.w)
		}
		if got := sandboxPathReadable(sandbox, raw, sibling); got != test.other {
			t.Errorf("%s: sibling profile readable = %v, want %v", test.name, got, test.other)
		}
		if !sandboxPathReadable(sandbox, raw, filepath.Join(f.cwd, "main.go")) {
			t.Errorf("%s: the working directory is not readable", test.name)
		}
	}
	// A hidden path still wins over {profile_state}.
	hidden := restrictedSandbox("{profile_state}")
	hidden.HidePaths = []string{"{profile_state}/messages.jsonl"}
	if sandboxPathReadable(hidden, raw, f.messages) {
		t.Error("a hidden transcript is readable through {profile_state}")
	}
}

// execenv exports JAD_WORKSPACE_DIR and JAD_MESSAGES_FILE to a child in a restricted sandbox
// with cwd != W only when {workspace_dir} or {profile_state} shows them.
func TestExecContextExportsWorkspaceFilesOnlyWhenTheSandboxShowsThem(t *testing.T) {
	f := newWorkspaceDirFixture(t)
	execution := f.execution()
	place := executionPlace(execution, f.cwd, f.tmp)
	for _, test := range []struct {
		name          string
		read          []string
		workspace, ms bool
	}{
		{name: "workspace only"},
		{name: "profile state", read: []string{"{profile_state}"}, ms: true},
		{name: "workspace dir", read: []string{"{workspace_dir}"}, workspace: true, ms: true},
	} {
		env := execContextEnvironment(t.TempDir(), execution, false, "", restrictedSandbox(test.read...), place)
		if env == nil {
			t.Fatalf("%s: no environment", test.name)
		}
		if got, ok := env["JAD_WORKSPACE_DIR"]; ok != test.workspace || (ok && got != f.workspace) {
			t.Errorf("%s: JAD_WORKSPACE_DIR = %q (set %v), want set %v", test.name, got, ok, test.workspace)
		}
		if got, ok := env["JAD_MESSAGES_FILE"]; ok != test.ms || (ok && got != f.messages) {
			t.Errorf("%s: JAD_MESSAGES_FILE = %q (set %v), want set %v", test.name, got, ok, test.ms)
		}
	}
}

// write.paths ["{workspace}"] binds the working directory only, never W, whatever W is.
func TestWorkspaceWriteStaysInTheWorkingDirectory(t *testing.T) {
	f := newWorkspaceDirFixture(t)
	place := executionPlace(f.execution(), f.cwd, f.tmp)
	sandbox := restrictedSandbox("{workspace_dir}")
	writable := sandboxWritableRoots(sandboxWritePaths(sandbox.WritablePaths, place), sandboxExpander(place))
	if !slices.Contains(writable, f.cwd) {
		t.Fatalf("writable = %v, want the working directory %s", writable, f.cwd)
	}
	for _, root := range writable {
		if sessionfs.PathWithin(root, f.workspace) || sessionfs.PathWithin(root, f.profileState) {
			t.Fatalf("writable root %s holds W or the profile state", root)
		}
	}
}

// Standbys started for another W or another profile state folder are other processes.
func TestStandbyKeyIncludesTheWorkspaceDirAndProfileState(t *testing.T) {
	spawn := standbySpawn{file: "python3", argv: []string{"-c", "pass"}, cwd: "/w/sub", sandbox: bwrapSandbox(), place: sandboxPlace{workspace: "/w/sub", sessionDir: "/w/.jad/state/s1", workspaceDir: "/w", profileState: "/w/.jad/state/s1/dev/coder"}}
	base := standbyKey(spawn)
	otherW := spawn
	otherW.place.workspaceDir = "/v"
	otherProfile := spawn
	otherProfile.place.profileState = "/w/.jad/state/s1/dev/other"
	if base == standbyKey(otherW) || base == standbyKey(otherProfile) || standbyKey(otherW) == standbyKey(otherProfile) {
		t.Fatal("a standby must not be shared across workspaces or profile state folders")
	}
	if spawn.sandboxPlace().cwd != spawn.cwd || spawn.sandboxPlace().workspaceDir != "/w" {
		t.Fatalf("the standby's place = %+v", spawn.sandboxPlace())
	}
}

// The model reads the new placeholders by what they stand for.
func TestSandboxPathListNamesTheWorkspaceDirPlaceholders(t *testing.T) {
	got := sandboxPathList([]string{"{workspace}", "{workspace_dir}", "{profile_state}"})
	if got != "<workspace>, <workspace folder>, <profile state folder>" {
		t.Fatalf("list = %q", got)
	}
}

// A delegated worktree moves {workspace} but never {workspace_dir} or {profile_state}: the
// worktree's place keeps W and the profile state folder, and the sandbox keeps the placeholders.
func TestDelegatedWorktreeKeepsTheWorkspaceDirAndProfileState(t *testing.T) {
	repo := gitRepository(t)
	execution := tools.ExecutionContext{WorkspaceRoot: repo, WorkspaceDir: "/w", ProfileStateDir: "/w/.jad/state/s1/dev/coder"}
	tree, err := OpenDelegatedWorktree(context.Background(), nil, sessionfs.SandboxIsolation{Mode: sessionfs.SandboxIsolationWorktree}, &execution, t.TempDir(), "jad profile run review/reviewer\n\nwrite it")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close(context.Background(), execution, "done")
	if execution.WorkspaceRoot == repo || execution.WorkspaceDir != "/w" || execution.ProfileStateDir != "/w/.jad/state/s1/dev/coder" {
		t.Fatalf("execution after the worktree opened: root %s, W %s, profile state %s", execution.WorkspaceRoot, execution.WorkspaceDir, execution.ProfileStateDir)
	}
	expand := sandboxExpander(executionPlace(execution, execution.WorkspaceRoot, ""))
	if expand("{workspace}") != execution.WorkspaceRoot || expand("{workspace_dir}") != "/w" || expand("{profile_state}") != "/w/.jad/state/s1/dev/coder" {
		t.Fatalf("worktree place: {workspace}=%s {workspace_dir}=%s {profile_state}=%s", expand("{workspace}"), expand("{workspace_dir}"), expand("{profile_state}"))
	}
	d := &DelegatedWorktree{tree: &worktree.Tree{Workspace: "/wt/ws"}}
	sandbox := &sessionfs.SandboxSettings{ReadPaths: []string{"{workspace_dir}", "{profile_state}"}, WritablePaths: []string{"{workspace}", "{profile_state}/scratch"}}
	moved := d.Sandbox(sandbox, repo, "/w")
	if strings.Join(moved.ReadPaths, ",") != "{workspace_dir},{profile_state}" || strings.Join(moved.WritablePaths, ",") != "{workspace},{profile_state}/scratch" {
		t.Fatalf("moved read %v, write %v", moved.ReadPaths, moved.WritablePaths)
	}
}

// A bwrap child of a call with cwd != W reads its own transcript through {profile_state} and
// W through {workspace_dir}, while write.paths ["{workspace}"] writes only the working
// directory: W stays unwritable (D3, D4).
func TestSandboxedChildReadsTheWorkspaceDirPlaceholders(t *testing.T) {
	requireBwrap(t)
	useOwnTempDir(t)
	f := newWorkspaceDirFixture(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "README.md"), []byte("workspace-readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(read ...string) string {
		settings := bashTestSettings(t, f.cwd)
		settings.Sandbox = bwrapSandbox()
		settings.Sandbox.WritablePaths = []string{"{workspace}", "{tmp}"}
		settings.Sandbox.ReadPaths = append([]string{sessionfs.SandboxSystemPlaceholder, "{workspace}", "{tmp}"}, read...)
		execution := f.execution()
		execution.Run = nil
		return executeNativeBash(context.Background(), map[string]any{"command": `cat '` + f.messages + `' >/dev/null 2>&1 && echo messages-read || echo messages-missing
cat '` + f.workspace + `/README.md' 2>/dev/null || echo readme-missing
touch '` + f.workspace + `/new.txt' 2>/dev/null && echo w-written || echo w-refused
touch mine.txt && echo cwd-written`}, settings, "", execution)
	}
	// Where W is not shown, bwrap's own mount point folders stand in for it, so a write there
	// lands in the sandbox only; the host's W never changes.
	requireOutput(t, run(), "messages-missing", "readme-missing", "cwd-written")
	requireOutput(t, run("{profile_state}"), "messages-read", "readme-missing", "cwd-written")
	requireOutput(t, run("{workspace_dir}"), "messages-read", "workspace-readme", "w-refused", "cwd-written")
	if _, err := os.Stat(filepath.Join(f.workspace, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("the child wrote W: %v", err)
	}
}

// profile_message hands the caller's W and profile state folder to the target's confinement.
func TestProfileMessageCallerPlaceCarriesTheWorkspaceDir(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, messenger, nil)
	if err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{SessionKey: "s1:main", WorkspaceRoot: "/w/sub", SessionDir: "/w/.jad/state/s1", WorkspaceDir: "/w", ProfileStateDir: "/w/.jad/state/s1/dev/coder"}
	callProfileMessageCatalog(t, tool, map[string]any{"profile": "dev/reviewer", "message": "hi"}, execution)
	place := messenger.request.CallerPlace
	if place.Workspace != "/w/sub" || place.WorkspaceDir != "/w" || place.ProfileState != "/w/.jad/state/s1/dev/coder" || place.SessionDir != "/w/.jad/state/s1" {
		t.Fatalf("caller place = %+v", place)
	}
}
