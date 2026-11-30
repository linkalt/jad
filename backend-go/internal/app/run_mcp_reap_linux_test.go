//go:build linux

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	mcpclient "jad/backend-go/internal/tools/mcp"
	"jad/backend-go/internal/tools/native"
)

const (
	// appMCPParentEnvironment makes TestAppMCPParentFixtureProcess the jad of a sandboxed run's
	// stdio server: it starts the server file it names under bwrap and waits to be killed.
	appMCPParentEnvironment = "JAD_APP_MCP_PARENT_SERVER_FILE"
	// appMCPParentReadyEnvironment names the file it writes once the server is up.
	appMCPParentReadyEnvironment = "JAD_APP_MCP_PARENT_READY"
)

// TestAppMCPParentFixtureProcess starts a run's stdio MCP server the way the run loader does, through
// the sandbox's command wrapper, and then waits for its own end. It does nothing unless started as
// the fixture.
func TestAppMCPParentFixtureProcess(t *testing.T) {
	serverFile := os.Getenv(appMCPParentEnvironment)
	if serverFile == "" {
		return
	}
	workspace := filepath.Dir(serverFile)
	environment := map[string]string{}
	for _, entry := range os.Environ() {
		if name, value, ok := strings.Cut(entry, "="); ok {
			environment[name] = value
		}
	}
	manager := mcpclient.NewManager(environment)
	manager.SetCommandWrapper(workspace, sandboxCommandWrapper(mcpSandbox([]string{"exec", "mcp"}, "{workspace}"), workspace))
	if _, ids, err := manager.LoadStdioTools(context.Background(), []sessionfs.MCPServerReference{{ID: "stdio", ConfigPath: serverFile, Enabled: true}}, workspace); err != nil || len(ids) != 1 {
		fmt.Fprintln(os.Stderr, "start the server:", ids, err)
		os.Exit(2)
	}
	if err := os.WriteFile(os.Getenv(appMCPParentReadyEnvironment), []byte("ready"), 0o600); err != nil {
		os.Exit(2)
	}
	time.Sleep(time.Hour)
	os.Exit(0)
}

// bwrapFixtureProcesses counts the bwrap processes that run the stdio fixture server.
func bwrapFixtureProcesses() int {
	entries, _ := os.ReadDir("/proc")
	count := 0
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if command, _, _ := strings.Cut(string(data), "\x00"); err == nil && filepath.Base(command) == "bwrap" && strings.Contains(string(data), "TestAppStdioMCPFixtureProcess") {
			count++
		}
	}
	return count
}

// SEC-14: a sandboxed run's stdio MCP server, and what it started, die with the jad that started
// them, killed (SIGKILL) with no chance to stop them: bwrap runs them with --die-with-parent.
func TestSandboxedRunsMCPServerDiesWithItsParent(t *testing.T) {
	requireBwrap(t)
	workspace := t.TempDir()
	serverFile := filepath.Join(workspace, "stdio.json")
	body, _ := json.Marshal(appStdioMCPServerFile(t, "", func(file map[string]any) {
		file["transport"].(map[string]any)["env"].(map[string]string)[appStdioMCPGrandchildEnvironment] = "1"
	}))
	if err := os.WriteFile(serverFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	baseline, servers, boxed := grandchildProcesses(), fixtureProcesses(), bwrapFixtureProcesses()
	parent := exec.Command(executable, "-test.run=^TestAppMCPParentFixtureProcess$")
	parent.Env = append(os.Environ(), appMCPParentEnvironment+"="+serverFile, appMCPParentReadyEnvironment+"="+ready)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the parent did not start its server")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !waitGrandchildren(baseline+1) || bwrapFixtureProcesses() <= boxed {
		t.Fatalf("the sandboxed server did not start (%d grandchildren, %d before; %d bwrap servers, %d before)", grandchildProcesses(), baseline, bwrapFixtureProcesses(), boxed)
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	if !waitGrandchildren(baseline) || !waitFixtureProcesses(servers) {
		t.Fatalf("the sandboxed server outlived its parent: %d grandchildren (before %d), %d server processes (before %d)", grandchildProcesses(), baseline, fixtureProcesses(), servers)
	}
}

// delegatedRecord is the one worktree record in f's state folder, as its JSON fields.
func delegatedRecord(t *testing.T, f *loaderFixture) (string, map[string]any) {
	t.Helper()
	dir := filepath.Join(f.stateDir, "delegated-worktrees")
	entries, err := os.ReadDir(dir)
	var records []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			records = append(records, filepath.Join(dir, entry.Name()))
		}
	}
	if err != nil || len(records) != 1 {
		t.Fatalf("records %v: %v", records, err)
	}
	data, err := os.ReadFile(records[0])
	var fields map[string]any
	if err == nil {
		err = json.Unmarshal(data, &fields)
	}
	if err != nil {
		t.Fatal(err)
	}
	return records[0], fields
}

// SEC-14: a jad that stops while a delegated run's stdio MCP server runs in its checkout, without a
// sandbox, leaves the server and its grandchild running and recorded; the next start kills both
// before it collects the worktree. A recorded start time that is not the process's (its pid taken
// by another process) leaves the process alone.
func TestLostDelegatedRunsMCPServerIsKilledAtRecovery(t *testing.T) {
	grandchildOf := func(file map[string]any) {
		file["transport"].(map[string]any)["env"].(map[string]string)[appStdioMCPGrandchildEnvironment] = "1"
	}
	for _, reused := range []bool{false, true} {
		t.Run(fmt.Sprintf("pid reused %v", reused), func(t *testing.T) {
			f := newLoaderFixtureWith(t, sessionfs.SandboxIsolationMaterializeCheckout, nil, grandchildOf)
			baseline, servers := grandchildProcesses(), fixtureProcesses()
			if err := f.opened.StartMCP(context.Background(), f.execution, f.resolver.runMCPLoader(f.config)); err != nil {
				t.Fatal(err)
			}
			defer f.finish()
			if !waitGrandchildren(baseline + 1) {
				t.Fatal("the run's server did not start its grandchild")
			}
			path, record := delegatedRecord(t, f)
			processes, _ := record["mcp_processes"].([]any)
			if len(processes) != 1 {
				t.Fatalf("the record's processes = %v, want the run's server", record["mcp_processes"])
			}
			process := processes[0].(map[string]any)
			pid := int(process["pid"].(float64))
			if cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); !strings.Contains(string(cmdline), "TestAppStdioMCPFixtureProcess") {
				t.Fatalf("the recorded process %d is not the server: %q", pid, cmdline)
			}
			// The server stops here without ending the run: its record names a stopped server.
			record["server"] = map[string]any{"pid": 1 << 30}
			if reused {
				process["start"] = process["start"].(float64) + 1
			}
			data, _ := json.Marshal(record)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			recovered := native.RecoverDelegatedWorktrees(context.Background(), f.stateDir, nil, nil)
			if len(recovered) != 1 || recovered[0].Path != "" {
				t.Fatalf("recovered = %+v", recovered)
			}
			if reused {
				// A kill would show within a moment; the processes stay for longer than that.
				for range 10 {
					if grandchildProcesses() != baseline+1 || fixtureProcesses() != servers+1 {
						t.Fatalf("a process whose start time is not the recorded one was killed: %d grandchildren (%d before), %d servers (%d before)", grandchildProcesses(), baseline, fixtureProcesses(), servers)
					}
					time.Sleep(20 * time.Millisecond)
				}
				return
			}
			if !waitGrandchildren(baseline) || !waitFixtureProcesses(servers) {
				t.Fatalf("the lost run's server outlived the recovery: %d grandchildren (before %d), %d servers (before %d)", grandchildProcesses(), baseline, fixtureProcesses(), servers)
			}
		})
	}
}
