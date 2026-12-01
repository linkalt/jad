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

// worktreeSandboxDirs is a workspace W with a sub folder, a worktree folder and a link to W/lib.
func worktreeSandboxDirs(t *testing.T) (w, to, link string) {
	t.Helper()
	root := t.TempDir()
	w, to, link = filepath.Join(root, "w"), filepath.Join(root, "wt"), filepath.Join(root, "link")
	for _, dir := range []string{filepath.Join(w, "sub"), filepath.Join(w, "lib"), to} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(w, "lib"), link); err != nil {
		t.Fatal(err)
	}
	return w, to, link
}

// A worktree run's write paths name its worktree, never W: {workspace_dir} and
// {workspace_dir}/<path> inside the run's origin move into the worktree, one that holds the
// origin becomes the worktree, one through {workspace_dir} or inside W beside the origin is left
// out, and a link into the origin moves too; a read path inside the origin moves into the
// worktree (one that holds it, W beside it, is kept: SEC-12), hidden paths keep W and add the
// worktree's copy, and the sandbox given is not changed (G-S2-1).
func TestWorktreeSandboxRewritesTheWorkspaceDirWrites(t *testing.T) {
	w, to, link := worktreeSandboxDirs(t)
	sandbox := &sessionfs.SandboxSettings{
		WritablePaths:     []string{"{workspace}", "{workspace_dir}", "{workspace_dir}/sub/x", "{tmp}", "/elsewhere", link},
		PlanWritablePaths: []string{"{tmp}", "{workspace_dir}/sub"},
		ReadPaths:         []string{"{system}", "{workspace_dir}", "{workspace_dir}/sub/src"},
		HidePaths:         []string{"{workspace_dir}/sub/.env", "{workspace_dir}/.env"},
		ProfileData:       "/w/.jad/data/profiles/dev/coder",
	}
	before := slices.Clone(sandbox.WritablePaths)
	for name, test := range map[string]struct {
		origin, workspaceDir    string
		write, plan, read, hide []string
	}{
		"session in W": {w, w,
			[]string{"{workspace}", to, filepath.Join(to, "sub", "x"), "{tmp}", "/elsewhere", filepath.Join(to, "lib")},
			[]string{"{tmp}", filepath.Join(to, "sub")},
			[]string{"{system}", to, filepath.Join(to, "sub", "src")},
			[]string{"{workspace_dir}/sub/.env", filepath.Join(to, "sub", ".env"), "{workspace_dir}/.env", filepath.Join(to, ".env")}},
		"session in W/sub": {filepath.Join(w, "sub"), w,
			[]string{"{workspace}", to, filepath.Join(to, "x"), "{tmp}", "/elsewhere"},
			[]string{"{tmp}", to},
			[]string{"{system}", "{workspace_dir}", filepath.Join(to, "src")},
			[]string{"{workspace_dir}/sub/.env", filepath.Join(to, ".env"), "{workspace_dir}/.env"}},
		// {workspace_dir} then stands for the origin itself; W beside it is not known to be W.
		"no W known": {filepath.Join(w, "sub"), "",
			[]string{"{workspace}", to, filepath.Join(to, "sub", "x"), "{tmp}", "/elsewhere", link},
			[]string{"{tmp}", filepath.Join(to, "sub")},
			[]string{"{system}", to, filepath.Join(to, "sub", "src")},
			[]string{"{workspace_dir}/sub/.env", filepath.Join(to, "sub", ".env"), "{workspace_dir}/.env", filepath.Join(to, ".env")}},
	} {
		moved := worktreeSandbox(sandbox, test.origin, test.workspaceDir, to)
		for list, pair := range map[string][2][]string{"write": {moved.WritablePaths, test.write}, "plan": {moved.PlanWritablePaths, test.plan}, "read": {moved.ReadPaths, test.read}, "hide": {moved.HidePaths, test.hide}} {
			if !slices.Equal(pair[0], pair[1]) {
				t.Errorf("%s: %s = %v, want %v", name, list, pair[0], pair[1])
			}
		}
		if moved.ProfileData != "" {
			t.Errorf("%s: the data folder is kept: %s", name, moved.ProfileData)
		}
	}
	if !slices.Equal(sandbox.WritablePaths, before) || sandbox.ProfileData == "" {
		t.Fatalf("the sandbox given changed: %v %q", sandbox.WritablePaths, sandbox.ProfileData)
	}
	// W beside the origin is left out of the write lists however it is written.
	moved := worktreeSandbox(&sessionfs.SandboxSettings{WritablePaths: []string{"{workspace_dir}/lib", filepath.Join(w, "lib"), link, "{workspace_dir}/../outside"}}, filepath.Join(w, "sub"), w, to)
	if len(moved.WritablePaths) != 0 {
		t.Fatalf("writes beside the origin = %v", moved.WritablePaths)
	}
	// An origin named through a link matches the paths under its real folder.
	linkW := filepath.Join(filepath.Dir(w), "linked-w")
	if err := os.Symlink(w, linkW); err != nil {
		t.Fatal(err)
	}
	moved = worktreeSandbox(&sessionfs.SandboxSettings{WritablePaths: []string{filepath.Join(w, "x")}}, linkW, linkW, to)
	if want := []string{filepath.Join(to, "x")}; !slices.Equal(moved.WritablePaths, want) {
		t.Fatalf("writes under a linked origin = %v, want %v", moved.WritablePaths, want)
	}
	// The delegated worktree of a profile_message target rewrites the same way.
	d := &DelegatedWorktree{tree: &worktree.Tree{Workspace: to}}
	if got := d.Sandbox(sandbox, w, w); !slices.Equal(got.WritablePaths, worktreeSandbox(sandbox, w, w, to).WritablePaths) {
		t.Fatalf("delegated worktree writes = %v", got.WritablePaths)
	}
}

// An isolated sub-agent's sandbox is moved into its worktree the same way: {workspace_dir} names
// the worktree in its write paths, while the caller's environment and sandbox stay as they were.
func TestIsolatedSubagentWritesItsWorktreeNotTheWorkspaceDir(t *testing.T) {
	repo := gitRepository(t)
	child := &worktreeChild{executions: make(chan tools.ExecutionContext, 1)}
	settings := writeSettings(isolatedAgent("fixer"))
	settings.StorageDir = t.TempDir()
	catalog, _ := buildSubagentCatalogV2(t, settings, &fakeLauncher{run: child.run}, readOnlyTool("read"), writeTool("exec"))
	parent := &sessionfs.SandboxSettings{Tools: []string{"exec"}, Backend: sessionfs.SandboxBackendCommand, Command: []string{"env"},
		WritablePaths: []string{"{workspace_dir}", "{workspace_dir}/docs", "{tmp}"}, PlanWritablePaths: []string{"{tmp}"}}
	environment := &tools.Environment{Sandbox: parent}
	_, _, err := callSubagentCatalog(t, catalog, map[string]any{"agent": "fixer", "task": "fix it", "wait_ms": 3000},
		tools.ExecutionContext{WorkspaceRoot: repo, WorkspaceDir: repo, SessionDir: "/sess", SessionKey: testSessionKey, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	execution := <-child.executions
	if execution.WorkspaceRoot == repo || execution.Environment == environment || execution.Environment.Sandbox == parent {
		t.Fatalf("the child shares its caller's place or environment: root %s", execution.WorkspaceRoot)
	}
	if want := []string{execution.WorkspaceRoot, filepath.Join(execution.WorkspaceRoot, "docs"), "{tmp}"}; !slices.Equal(execution.Environment.Sandbox.WritablePaths, want) {
		t.Fatalf("child writes = %v, want %v", execution.Environment.Sandbox.WritablePaths, want)
	}
	if environment.Sandbox != parent || !slices.Equal(parent.WritablePaths, []string{"{workspace_dir}", "{workspace_dir}/docs", "{tmp}"}) {
		t.Fatalf("the caller's sandbox changed: %v", parent.WritablePaths)
	}
}

// profileStateLink is a workspace with a profile state folder and a link to it made after the
// load, the way a sandboxed call could make one in its writable workspace.
func profileStateLink(t *testing.T) (w, state, link string) {
	t.Helper()
	w = t.TempDir()
	state = filepath.Join(w, ".jad", "state", "s1", "dev", "coder")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	link = filepath.Join(w, "out")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	return w, state, link
}

// A write path that leads into the profile state folder through a link made after the load is
// refused at the sandboxed start, before anything runs; the workspace that holds the folder is not.
func TestSandboxedStartRefusesAWritePathIntoTheProfileState(t *testing.T) {
	w, state, link := profileStateLink(t)
	place := sandboxPlace{workspace: w, cwd: w, profileState: state}
	for _, paths := range [][]string{{"{workspace}", link}, {filepath.Join(link, "tools")}, {"{workspace}/out"}} {
		sandbox := bwrapSandbox()
		sandbox.WritablePaths = paths
		if _, err := sandboxed(sandbox, place, "true", "/bin/true", nil, 0); err == nil || !strings.Contains(err.Error(), "write.paths entry") || !strings.Contains(err.Error(), "lies in {profile_state}") {
			t.Errorf("%v: %v", paths, err)
		}
	}
	sandbox := bwrapSandbox()
	sandbox.Executable = "/nonexistent/bwrap"
	if _, err := sandboxed(sandbox, place, "true", "/bin/true", nil, 0); err == nil || strings.Contains(err.Error(), "profile_state") {
		t.Fatalf("{workspace} holding the state folder: %v", err)
	}
	// exec fails to start the command (spawn_failed) and runs nothing; without the link it runs.
	requireBwrap(t)
	useOwnTempDir(t)
	run := func(writes ...string) string {
		settings := bashTestSettings(t, w)
		settings.Sandbox = bwrapSandbox()
		settings.Sandbox.WritablePaths = writes
		return executeNativeBash(context.Background(), map[string]any{"command": "touch ran && echo ran"}, settings, "", tools.ExecutionContext{WorkspaceRoot: w, SessionDir: t.TempDir(), ProfileStateDir: state})
	}
	if result := run("{workspace}", "{tmp}", "{workspace}/out"); !strings.Contains(result, "spawn_failed") {
		t.Fatalf("exec result: %q", result)
	}
	if _, err := os.Lstat(filepath.Join(w, "ran")); err == nil {
		t.Fatal("the command ran")
	}
	if result := run("{workspace}", "{tmp}"); !strings.Contains(result, "ran") || strings.Contains(result, "spawn_failed") {
		t.Fatalf("exec without the link: %q", result)
	}
}

// A sub-agent's narrowed sandbox that writes into its profile state folder is refused at the
// call: a choice as sandbox_unavailable naming why, an agent's own as sandbox_widens.
func TestSubagentSandboxIntoTheProfileStateIsRefused(t *testing.T) {
	w, state, link := profileStateLink(t)
	into := bwrapSandbox()
	into.WritablePaths = []string{"{tmp}", link}
	own := agentNamed("own")
	own.Sandbox = into
	settings := writeSettings(agentNamed("explore"), own)
	settings.SandboxChoices = []sessionfs.SandboxChoice{{Name: "scribe", Sandbox: into}}
	settings.SandboxChoice = []string{"scribe"}
	catalog, _ := buildSubagentCatalog(t, settings, &fakeLauncher{}, readOnlyTool("read"), writeTool("exec"))
	caller := bwrapSandbox()
	caller.WritablePaths = []string{w, "{tmp}"}
	execution := tools.ExecutionContext{WorkspaceRoot: w, WorkspaceDir: w, ProfileStateDir: state, SessionKey: testSessionKey, Environment: &tools.Environment{Sandbox: caller}}
	out, _, err := callSubagentCatalog(t, catalog, map[string]any{"task": "x", "agent": "explore", "sandbox": "scribe"}, execution)
	if err != nil {
		t.Fatal(err)
	}
	if head, _ := parseV2HeadAndBody(t, out); head["error"] != "sandbox_unavailable" || !strings.Contains(out, "lies in {profile_state}") {
		t.Fatalf("choice: %s", out)
	}
	out, _, err = callSubagentCatalog(t, catalog, map[string]any{"task": "x", "agent": "own"}, execution)
	if err != nil {
		t.Fatal(err)
	}
	if head, _ := parseV2HeadAndBody(t, out); head["error"] != "sandbox_widens" || !strings.Contains(out, "lies in {profile_state}") {
		t.Fatalf("own: %s", out)
	}
}

// SEC-12: a read path that pinned the session's folder moves into the worktree and keeps the
// repository's git folder readable, which the worktree's git commands read; one that pinned a
// folder inside the session's, which never held the git folder, does not gain it.
func TestWorktreeSandboxMovesPinnedReadPathsAndKeepsTheGitFolder(t *testing.T) {
	origin := t.TempDir()
	if err := os.MkdirAll(filepath.Join(origin, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(origin, ".git", worktree.DefaultDirName, "run")
	for name, test := range map[string]struct{ read, want []string }{
		"the session's folder":   {[]string{"{system}", origin}, []string{"{system}", to, filepath.Join(origin, ".git")}},
		"a folder inside it":     {[]string{"{system}", filepath.Join(origin, "src")}, []string{"{system}", filepath.Join(to, "src")}},
		"a folder that holds it": {[]string{filepath.Dir(origin)}, []string{filepath.Dir(origin)}},
	} {
		moved := worktreeSandbox(&sessionfs.SandboxSettings{ReadPaths: test.read}, origin, "", to)
		if !slices.Equal(moved.ReadPaths, test.want) {
			t.Errorf("%s: read = %v, want %v", name, moved.ReadPaths, test.want)
		}
	}
}

// SEC-12: a call of a run moved into a worktree that has no run sandbox starts in the tool's
// own sandbox moved into the worktree; a call of a run in the session's folder, or of one with a
// run sandbox, is not changed.
func TestCallSandboxMovesTheToolsOwnSandboxIntoTheWorktree(t *testing.T) {
	origin, to := t.TempDir(), t.TempDir()
	configured := &sessionfs.SandboxSettings{Tools: []string{"lsp"}, ReadPaths: []string{"{system}", origin}, WritablePaths: []string{"{workspace}", filepath.Join(origin, "build")}}
	moved := callSandbox("lsp", configured, tools.ExecutionContext{WorkspaceRoot: to, WorkspaceOrigin: origin})
	if !slices.Equal(moved.ReadPaths, []string{"{system}", to}) || !slices.Equal(moved.WritablePaths, []string{"{workspace}", filepath.Join(to, "build")}) {
		t.Fatalf("moved = read %v write %v", moved.ReadPaths, moved.WritablePaths)
	}
	if configured.ReadPaths[1] != origin {
		t.Fatalf("the configured sandbox changed: %v", configured.ReadPaths)
	}
	if got := callSandbox("lsp", configured, tools.ExecutionContext{WorkspaceRoot: origin, WorkspaceOrigin: origin}); got != configured {
		t.Fatalf("a run in the session's folder got %+v", got)
	}
	run := &sessionfs.SandboxSettings{Tools: []string{"lsp"}}
	if got := callSandbox("lsp", configured, tools.ExecutionContext{WorkspaceRoot: to, WorkspaceOrigin: origin, Environment: &tools.Environment{Sandbox: run}}); got != run {
		t.Fatalf("a run with its own sandbox got %+v", got)
	}
}
