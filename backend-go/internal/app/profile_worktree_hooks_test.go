package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/worktree"
)

// isolatedHookProbe is a hook command that records, in out/<event>.*, the folder it starts in,
// the workspace_root of its payload, whether it could read sibling (a file of the session's
// folder the worktree does not have) and the model key it sees.
func isolatedHookProbe(out, event, sibling string) []string {
	prefix := filepath.Join(out, event)
	return []string{"sh", "-c", "pwd > " + prefix + ".pwd; " +
		`grep -o '"workspace_root":"[^"]*"' > ` + prefix + ".root; " +
		"(cat " + sibling + " 2>/dev/null || echo blocked) > " + prefix + ".read; " +
		`echo "F=[$FIXTURE_KEY]" > ` + prefix + ".env"}
}

// isolatedHooksSettings are review/reviewer's settings with isolation worktree and the probe as
// its run_start, pre_tool (exec) and run_end commands, which are given FIXTURE_KEY (the key of
// its model, so hidden from them).
func isolatedHooksSettings(t *testing.T, out, sibling string) string {
	t.Helper()
	hook := func(event string) map[string]any {
		return map[string]any{"name": event, "argv": isolatedHookProbe(out, event, sibling)}
	}
	pre := hook("pre_tool")
	pre["match"] = "exec"
	settings := map[string]any{
		"models":  []string{"openai/large"},
		"toolset": "coding/exec",
		"settings": map[string]any{
			"sandbox": map[string]any{"isolation": map[string]any{"mode": "worktree", "materialize": "checkout"}},
			"hooks": map[string]any{"enabled": true, "env": map[string]string{"FIXTURE_KEY": "leaked"},
				"run_start": []any{hook("run_start")}, "pre_tool": []any{pre}, "run_end": []any{hook("run_end")}},
		},
	}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// checkIsolatedHookProbe checks what the probe of event recorded: it started in the run's
// worktree, its payload named the worktree, it read what read says and saw no model key.
func checkIsolatedHookProbe(t *testing.T, out, event, origin, read string) {
	t.Helper()
	value := func(suffix string) string {
		data, err := os.ReadFile(filepath.Join(out, event+suffix))
		if err != nil {
			t.Fatalf("%s did not run: %v", event, err)
		}
		return strings.TrimSpace(string(data))
	}
	pwd := value(".pwd")
	if pwd == origin || !strings.Contains(pwd, string(filepath.Separator)+worktree.DefaultDirName+string(filepath.Separator)) {
		t.Errorf("%s started in %s, want the run's worktree (not %s)", event, pwd, origin)
	}
	if event != "pre_tool" {
		if root := value(".root"); root != `"workspace_root":"`+pwd+`"` {
			t.Errorf("%s payload %s, want the worktree %s", event, root, pwd)
		}
	}
	if got := value(".read"); got != read {
		t.Errorf("%s read the session's file as %q, want %q", event, got, read)
	}
	if got := value(".env"); got != "F=[]" {
		t.Errorf("%s saw the model key: %s", event, got)
	}
}

// SEC-12: the run_start, pre_tool and run_end commands of a delegated run in a worktree of its
// own start in that worktree, are told it as workspace_root, and still hide the run's model key.
func TestIsolatedTargetRunHooksWorkInTheWorktree(t *testing.T) {
	f := isolatedTargetFixture(t, `{"mode":"worktree"}`)
	out := t.TempDir()
	sibling := filepath.Join(f.cwd, "sibling.txt")
	writeFile(t, sibling, []byte("session file"))
	f.overwrite(t, "profiles/review/reviewer.json", isolatedHooksSettings(t, out, sibling))
	outcome := sendToReviewer(t, f)
	if outcome.Err != nil || worktreeValue(outcome, "worktree_error") != "" {
		t.Fatalf("outcome = %+v", outcome)
	}
	// No sandbox: the commands may read the session's folder; they only work in the worktree.
	for _, event := range []string{"run_start", "pre_tool", "run_end"} {
		checkIsolatedHookProbe(t, out, event, f.cwd, "session file")
	}
}

// SEC-12: under a caller's read-restricted bwrap sandbox that pinned the session's folder as
// readable, a delegated isolated run's exec and its run_start, pre_tool and run_end commands
// read the worktree, not the session's other files, and its work is still collected.
func TestIsolatedTargetInAReadRestrictedSandboxCannotReadTheSessionFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap runs on Linux only")
	}
	if out, err := exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot run here: %v %s", err, out)
	}
	f := isolatedTargetFixture(t, `{"mode":"worktree"}`)
	out := t.TempDir()
	sibling := filepath.Join(f.cwd, "sibling.txt")
	writeFile(t, sibling, []byte("session file"))
	f.overwrite(t, "profiles/review/reviewer.json", isolatedHooksSettings(t, out, sibling))
	run := scriptFunctionCall("exec", map[string]any{"code": "printf 'by the target' > made.txt; (cat '" + sibling + "' 2>/dev/null || echo blocked) > seen.txt"})
	f.script = func(model, body string) string {
		if model == "model-large" {
			return run(model, body)
		}
		return ""
	}
	// {workspace} is the caller's folder, written out when the target inherits the sandbox.
	caller := &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, Executable: "bwrap", Tools: []string{"exec", "hooks"},
		ReadPaths: []string{"{system}", "{workspace}", "{tmp}"}, WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}", out}, PlanWritablePaths: []string{"{tmp}"}}
	messenger := profileMessenger{resolver: f.service.resolver}
	ctx, cancel := context.WithTimeout(callerContext(t, f, context.Background()), time.Minute)
	defer cancel()
	plan, err := messenger.Prepare(ctx, native.ProfileMessageRequest{OwnerKey: profileMessageOwner, Target: "review/reviewer", Message: "write it",
		Environment: &tools.Environment{Sandbox: caller}, CallerPlace: sessionfs.SandboxPlace{Workspace: f.cwd, CWD: f.cwd}})
	if err != nil {
		t.Fatal(err)
	}
	started, err := plan.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-started.Done()
	outcome := started.Outcome()
	branch := worktreeValue(outcome, "worktree_branch")
	if outcome.Err != nil || branch == "" || worktreeValue(outcome, "worktree_error") != "" {
		t.Fatalf("outcome = %+v worktree = %+v", outcome, outcome.Worktree)
	}
	if got := gitIn(t, f.cwd, "show", branch+":seen.txt"); got != "blocked" {
		t.Errorf("the target's exec read the session's file: %q", got)
	}
	if got := gitIn(t, f.cwd, "show", branch+":made.txt"); got != "by the target" {
		t.Errorf("made.txt on %s = %q", branch, got)
	}
	for _, event := range []string{"run_start", "pre_tool", "run_end"} {
		checkIsolatedHookProbe(t, out, event, f.cwd, "blocked")
	}
}
