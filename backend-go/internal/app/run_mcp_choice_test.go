package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SEC-15: a sub-agent in the session's folder called with a sandbox choice that lists mcp calls its
// stdio MCP tool on a server of the run's own, started under the chosen sandbox: the real server
// cannot write the session's folder, which the session's unconfined server would, and it is gone
// with the run, leaving only the session's. (The template writes nothing: a server belongs to no
// call, so {tmp} would be the system temp folder the test's folders are in.)
func TestSubagentSandboxChoiceConfinesItsStdioMCPServerUnderBwrap(t *testing.T) {
	requireBwrap(t)
	reader := map[string]any{"schema_version": 1, "description": "Reader: writes nothing", "enabled": true, "backend": "bwrap", "tools": []string{"exec", "mcp"},
		"write": map[string]any{"paths": []string{}, "plan_paths": []string{}}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{
		"model": "child.json", "tools": []string{"skill", "exec", "mcp:fixture:lookup"}, "__exec": map[string]any{},
		"__subagent_settings": map[string]any{"sandbox_choice": []string{"reader"}},
		"__sandbox_templates": map[string]map[string]any{"reader": reader},
	}, false, nil, &mcpFixture{stdio: true})
	f.provider.parentFirstCall = [2]string{"subagent", `{"task":"write it","sandbox":"reader"}`}
	f.provider.childFirstCall = [2]string{mcpToolNameFor("fixture", "lookup"), `{"word":"by the server"}`}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "from-mcp.txt")); !os.IsNotExist(err) {
		t.Fatalf("the run's MCP server wrote the session's folder under the reader choice: %v", err)
	}
	child := f.provider.forModel("child-model")
	if last := child[len(child)-1].Text; !strings.Contains(last, "MCP could not write from-mcp.txt") {
		t.Fatalf("the confined server's write did not fail:\n%s", last)
	}
	if !waitFixtureProcesses(1) {
		t.Fatalf("%d fixture servers after the run, want only the session's", fixtureProcesses())
	}
}
