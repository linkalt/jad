package native

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// lspRepository is gitRepository with a committed a.fk for the fake language server.
func lspRepository(t *testing.T) string {
	t.Helper()
	repo := gitRepository(t)
	writeWorkspaceFile(t, filepath.Join(repo, "a.fk"), "x\n")
	gitCommand(t, repo, "add", "a.fk")
	gitCommand(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "a.fk")
	return repo
}

// lspSlotsAt are the pooled language servers whose root is root.
func lspSlotsAt(root string) []*lspSlot {
	languageServers.mu.Lock()
	defer languageServers.mu.Unlock()
	var slots []*lspSlot
	for _, slot := range languageServers.slots {
		if slot.root == root {
			slots = append(slots, slot)
		}
	}
	return slots
}

// lspSymbols calls the lsp tool's symbols action on a.fk for execution and fails on an error.
func lspSymbols(t *testing.T, settings sessionfs.NativeLSPSettings, execution tools.ExecutionContext) {
	t.Helper()
	tool, err := NewLSPTool(settings)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "symbols", "path": "a.fk"}, execution)
	if err != nil {
		t.Fatal(err)
	}
	if output, _ := tools.Render(result); strings.Contains(output, `"error"`) {
		t.Fatalf("lsp in %s: %s", execution.WorkspaceRoot, output)
	}
}

// stoppedServer fails unless the slot's server has exited.
func stoppedServer(t *testing.T, slot *lspSlot) {
	t.Helper()
	slot.mu.Lock()
	client, closed := slot.client, slot.closed
	slot.mu.Unlock()
	if !closed || client == nil {
		t.Fatalf("slot closed %v, client %v", closed, client)
	}
	select {
	case <-client.done:
	default:
		t.Fatal("the language server still runs")
	}
}

// SEC-12: the language server a delegated isolated run started in its worktree serves the
// worktree's root and stops when the worktree closes, before its work is collected; a server of
// the session's own folder keeps running.
func TestDelegatedWorktreeCloseStopsItsLanguageServers(t *testing.T) {
	t.Cleanup(ShutdownLanguageServers)
	repo := lspRepository(t)
	settings := fakeLSPSettings(t)
	lspSymbols(t, settings, tools.ExecutionContext{CallID: "own", WorkspaceRoot: repo, SessionKey: "lsp"})
	execution := tools.ExecutionContext{CallID: "run", WorkspaceRoot: repo, SessionKey: "lsp"}
	tree, err := OpenDelegatedWorktree(context.Background(), nil, sessionfs.SandboxIsolation{Mode: sessionfs.SandboxIsolationWorktree, Materialize: sessionfs.SandboxIsolationMaterializeCheckout}, &execution, t.TempDir(), "m")
	if err != nil {
		t.Fatal(err)
	}
	lspSymbols(t, settings, execution)
	slots := lspSlotsAt(tree.tree.Workspace)
	if len(slots) != 1 || execution.WorkspaceRoot != tree.tree.Workspace {
		t.Fatalf("%d servers at the worktree %s (run root %s)", len(slots), tree.tree.Workspace, execution.WorkspaceRoot)
	}
	if result := tree.Close(context.Background(), execution, "m"); strings.Contains(result.Text, "error") {
		t.Fatalf("close: %s", result.Text)
	}
	stoppedServer(t, slots[0])
	if left := lspSlotsAt(tree.tree.Workspace); len(left) != 0 {
		t.Fatalf("%d servers of the closed worktree are pooled", len(left))
	}
	if own := lspSlotsAt(repo); len(own) != 1 || own[0].closed {
		t.Fatalf("the session's own server was stopped: %v", own)
	}
}

// SEC-12: an isolated sub-agent's language server stops when its worktree closes.
func TestIsolatedSubagentWorktreeCloseStopsItsLanguageServers(t *testing.T) {
	t.Cleanup(ShutdownLanguageServers)
	repo := lspRepository(t)
	lspSettings := fakeLSPSettings(t)
	tool, err := NewLSPTool(lspSettings)
	if err != nil {
		t.Fatal(err)
	}
	roots, outputs := make(chan string, 1), make(chan string, 1)
	// The child runs on the manager's goroutine: it hands back what it saw, the test checks it.
	run := func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		execution := request.Execution
		execution.CallID = "child-lsp"
		result, err := tool.ExecuteResult(ctx, map[string]any{"action": "symbols", "path": "a.fk"}, execution)
		output, _ := tools.Render(result)
		if err != nil {
			output = err.Error()
		}
		roots <- execution.WorkspaceRoot
		outputs <- output
		return SubagentResult{Text: "done"}, nil
	}
	settings := writeSettings(isolatedAgent("fixer"))
	settings.StorageDir = t.TempDir()
	catalog, _ := buildSubagentCatalogV2(t, settings, &fakeLauncher{run: run}, readOnlyTool("read"), writeTool("exec"))
	out := worktreeCall(t, catalog, repo, `{"agent":"fixer","task":"look","wait_ms":10000}`)
	root := <-roots
	if output := <-outputs; output == "" || strings.Contains(output, `"error"`) {
		t.Fatalf("the child's lsp call: %q", output)
	}
	if root == repo || !strings.Contains(root, filepath.Join(".git", "jad-worktrees", "sub_")) {
		t.Fatalf("the child's language server served %s:\n%s", root, out)
	}
	if left := lspSlotsAt(root); len(left) != 0 {
		t.Fatalf("%d servers of the closed worktree are pooled:\n%s", len(left), out)
	}
}

// SEC-12: a language server of a delegated isolated run that has no run sandbox starts in the
// lsp sandbox moved into the worktree: a read path that pinned the session's folder lets it
// read the worktree, not the session's other files.
func TestIsolatedLanguageServerCannotReadTheSessionFolder(t *testing.T) {
	requireBwrap(t)
	useOwnTempDir(t)
	t.Cleanup(ShutdownLanguageServers)
	repo := lspRepository(t)
	sibling := filepath.Join(repo, "sibling.txt")
	writeWorkspaceFile(t, sibling, "session file\n")
	out := t.TempDir()
	report := filepath.Join(out, "report.txt")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	settings := fakeLSPSettings(t)
	settings.Servers[0].Env = map[string]string{"JAD_FAKE_LSP": "1", "JAD_FAKE_LSP_REPORT": report, "JAD_FAKE_LSP_READ": sibling}
	settings.Sandbox = &sessionfs.SandboxSettings{Tools: []string{"lsp"}, Backend: sessionfs.SandboxBackendBwrap, Executable: "bwrap",
		ReadPaths: []string{"{system}", repo, filepath.Dir(executable), "{tmp}"}, WritablePaths: []string{"{workspace}", "{tmp}", out}}
	read := func(execution tools.ExecutionContext) string {
		t.Helper()
		_ = os.Remove(report)
		lspSymbols(t, settings, execution)
		got, err := os.ReadFile(report)
		if err != nil {
			t.Fatalf("no report from the language server: %v", err)
		}
		return strings.TrimSpace(string(got))
	}
	if got := read(tools.ExecutionContext{CallID: "own", WorkspaceRoot: repo, SessionKey: "lsp"}); got != "read=yes" {
		t.Fatalf("the session's own server: %q", got)
	}
	execution := tools.ExecutionContext{CallID: "run", WorkspaceRoot: repo, SessionKey: "lsp"}
	tree, err := OpenDelegatedWorktree(context.Background(), nil, sessionfs.SandboxIsolation{Mode: sessionfs.SandboxIsolationWorktree, Materialize: sessionfs.SandboxIsolationMaterializeCheckout}, &execution, t.TempDir(), "m")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close(context.Background(), execution, "m")
	if got := read(execution); got != "read=no" {
		t.Errorf("the worktree's server read the session's file: %q", got)
	}
	if slots := lspSlotsAt(tree.tree.Workspace); len(slots) != 1 {
		t.Fatalf("%d servers at the worktree", len(slots))
	}
}
