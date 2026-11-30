//go:build linux

package native

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// serverGroup starts what a stdio MCP server started through a wrapper is: a process leading a
// group of its own, with a child of its own in the group. It returns both pids; the group is
// killed when the test ends.
func serverGroup(t *testing.T) (leader, child int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	cmd := exec.Command("/bin/sh", "-c", `sleep 600 & echo $! > "$1"; exec sleep 600`, "sh", pidFile)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader = cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-leader, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(pidFile)
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil && pid > 1 {
			return leader, pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("the group's child did not start: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// processGone reports whether pid names no running process (a zombie has ended).
func processGone(pid int) bool {
	_, state, err := readProcessStart(pid)
	return err != nil || state == 'Z' || state == 'X'
}

func waitProcessesGone(pids ...int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for {
		gone := true
		for _, pid := range pids {
			gone = gone && processGone(pid)
		}
		if gone {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func recordedProcess(t *testing.T, pid int) mcpProcess {
	t.Helper()
	processes := mcpProcessesOf([]int{pid})
	if len(processes) != 1 || processes[0].PID != pid || processes[0].Start == 0 {
		t.Fatalf("mcpProcessesOf(%d) = %+v", pid, processes)
	}
	return processes[0]
}

// SEC-14: the recorded server and what its group holds are killed; a record whose start time is
// not the process's (its pid reused) and one of a process that is gone are left alone.
func TestReapMCPProcessesKillsOnlyTheRecordedProcessGroups(t *testing.T) {
	leader, child := serverGroup(t)
	other, otherChild := serverGroup(t)
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	reused := recordedProcess(t, other)
	reused.Start++
	processes := []mcpProcess{recordedProcess(t, leader), reused, {PID: exited.Process.Pid, Start: 1}, {PID: other}}
	if killed := reapMCPProcesses(processes, 5*time.Second, slog.New(slog.DiscardHandler)); killed != 1 {
		t.Fatalf("killed %d, want the one recorded server", killed)
	}
	if !waitProcessesGone(leader, child) {
		t.Fatalf("the recorded server %d (gone %v) or its group's child %d (gone %v) survived", leader, processGone(leader), child, processGone(child))
	}
	if processGone(other) || processGone(otherChild) {
		t.Fatal("a process whose start time is not the recorded one was killed")
	}
}

// SEC-14: a run's own servers are recorded while they run, and the record is emptied once the
// run's end stopped them; a start that ends after the run records nothing.
func TestRunMCPRecordsItsServerProcessesUntilItsEnd(t *testing.T) {
	leader, _ := serverGroup(t)
	var mu sync.Mutex
	var told [][]mcpProcess
	stopped := false
	stoppedBeforeLast := false
	mcp := newRunMCP("/tree", "/repo")
	mcp.record = func(processes []mcpProcess) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, processes)
		stoppedBeforeLast = stopped
	}
	load := func(context.Context, RunMCPRequest) (RunMCPServers, error) {
		return RunMCPServers{Servers: []string{"zvec"}, Processes: []int{leader}, Close: func() {
			mu.Lock()
			stopped = true
			mu.Unlock()
		}}, nil
	}
	if err := mcp.ensure(context.Background(), "", tools.ExecutionContext{}, load); err != nil {
		t.Fatal(err)
	}
	want := recordedProcess(t, leader)
	mu.Lock()
	if len(told) != 1 || len(told[0]) != 1 || told[0][0] != want {
		t.Fatalf("recorded after the start = %+v, want [%+v]", told, want)
	}
	mu.Unlock()
	mcp.end()
	mcp.end()
	if err := mcp.ensure(context.Background(), "late", tools.ExecutionContext{}, load); !errors.Is(err, errRunMCPEnded) {
		t.Fatalf("a start after the end = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 2 || told[1] != nil || !stoppedBeforeLast {
		t.Fatalf("recorded = %+v (stopped before the last: %v), want the servers then none once they stopped", told, stoppedBeforeLast)
	}
}

// SEC-14: a run that started no server process records nothing, at its start or its end.
func TestRunMCPWithoutServerProcessesRecordsNothing(t *testing.T) {
	calls := 0
	mcp := newRunMCP("/tree", "/repo")
	mcp.record = func([]mcpProcess) { calls++ }
	load := func(context.Context, RunMCPRequest) (RunMCPServers, error) {
		return RunMCPServers{Servers: []string{"zvec"}}, nil
	}
	if err := mcp.ensure(context.Background(), "", tools.ExecutionContext{}, load); err != nil {
		t.Fatal(err)
	}
	mcp.end()
	if calls != 0 {
		t.Fatalf("%d records for a run without server processes", calls)
	}
}

// SEC-14: a sub-agent run's server processes are kept in its manifest.
func TestSubagentRunKeepsItsMCPProcessesInItsManifest(t *testing.T) {
	root := t.TempDir()
	run := &subagentRun{id: "sub_0000beef", owner: "alpha", state: subagentRunRunning, store: newSubagentStore(root, nil)}
	processes := []mcpProcess{{PID: 4242, Start: 77}}
	run.recordMCPProcesses(processes)
	if got := manifestOf(t, root, run.id).MCPProcesses; len(got) != 1 || got[0] != processes[0] {
		t.Fatalf("manifest's processes = %+v", got)
	}
	run.recordMCPProcesses(nil)
	if got := manifestOf(t, root, run.id).MCPProcesses; len(got) != 0 {
		t.Fatalf("manifest's processes after the end = %+v", got)
	}
}

// SEC-14: a server that stops while a sub-agent run's own MCP servers run leaves them recorded;
// the next server kills them, and what their groups hold, when it recovers the run, and drops
// the record, under the run's adoption lock. A process whose start time is not the recorded one is
// left alone.
func TestLostSubagentRunsMCPServersAreKilledAtRecovery(t *testing.T) {
	root := t.TempDir()
	stopped, cmd := otherProcess(t)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	leader, child := serverGroup(t)
	other, otherChild := serverGroup(t)
	reused := recordedProcess(t, other)
	reused.Start++
	store := newSubagentStore(root, nil)
	for id, manifest := range map[string]subagentManifest{
		"sub_0000aaaa": {State: subagentRunRunning, MCPProcesses: []mcpProcess{recordedProcess(t, leader)}},
		"sub_0000bbbb": {State: subagentRunDone, EndedAt: time.Now(), MCPProcesses: []mcpProcess{reused}},
	} {
		manifest.Version, manifest.ID, manifest.Owner, manifest.Agent, manifest.Task = subagentManifestVersion, id, "alpha", "explore", "t"
		manifest.StartedAt, manifest.Server = time.Now().Add(-time.Minute), &stopped
		if err := store.write(manifest); err != nil {
			t.Fatal(err)
		}
	}
	// Each run recovery changes is adopted first, the ended one with recorded processes too.
	var adoptMu sync.Mutex
	adopted := map[string]bool{}
	subagentAdoptionStep = func(step, id string) {
		adoptMu.Lock()
		defer adoptMu.Unlock()
		adopted[id] = adopted[id] || step == "locked"
	}
	t.Cleanup(func() { subagentAdoptionStep = nil })
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	adoptMu.Lock()
	if !adopted["sub_0000aaaa"] || !adopted["sub_0000bbbb"] {
		t.Errorf("adopted under the lock: %v, want both runs", adopted)
	}
	adoptMu.Unlock()
	if !waitProcessesGone(leader, child) {
		t.Fatalf("the lost run's server %d (gone %v) or its group's child %d (gone %v) survived the recovery", leader, processGone(leader), child, processGone(child))
	}
	if processGone(other) || processGone(otherChild) {
		t.Fatal("recovery killed a process whose start time is not the recorded one")
	}
	lost := manifestOf(t, root, "sub_0000aaaa")
	if lost.State != subagentRunLost || len(lost.MCPProcesses) != 0 {
		t.Fatalf("the lost run's manifest = state %s, processes %+v", lost.State, lost.MCPProcesses)
	}
	if done := manifestOf(t, root, "sub_0000bbbb"); done.State != subagentRunDone || len(done.MCPProcesses) != 0 {
		t.Fatalf("the ended run's manifest = state %s, processes %+v", done.State, done.MCPProcesses)
	}
}

// SEC-14: an isolated run (in its worktree) and a confined run in the session's folder record the
// processes of their own servers in their manifest while their child runs, and drop them when
// the run ends.
func TestRunsRecordTheirOwnMCPServerProcessesInTheirManifest(t *testing.T) {
	leader, _ := serverGroup(t)
	want := recordedProcess(t, leader)
	for name, test := range map[string]struct {
		settings  sessionfs.NativeSubagentSettings
		folder    string
		arguments string
	}{
		"isolated": {writeSettings(mcpAgent(isolatedAgent("fixer"))), gitRepository(t), `{"agent":"fixer","task":"x","wait_ms":3000}`},
		"confined": {mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec"))), t.TempDir(), `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			test.settings.StorageDir = root
			manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
			t.Cleanup(func() { _ = manager.Close() })
			loader := &fakeRunMCP{t: t, processes: []int{leader}}
			var during []mcpProcess
			launcher := &fakeLauncher{run: func(context.Context, SubagentRequest) (SubagentResult, error) {
				during = onlyManifest(t, root).MCPProcesses
				return SubagentResult{Text: "done"}, nil
			}}
			catalog := buildWithMCPManager(t, test.settings, launcher, loader.load, manager)
			out := worktreeCall(t, catalog, test.folder, test.arguments)
			if loads, _ := loader.counts(); loads != 1 {
				t.Fatalf("%d starts\n%s", loads, out)
			}
			if len(during) != 1 || during[0] != want {
				t.Fatalf("the manifest's processes while the child ran = %+v, want [%+v]\n%s", during, want, out)
			}
			if after := onlyManifest(t, root); len(after.MCPProcesses) != 0 {
				t.Fatalf("the manifest's processes after the run = %+v", after.MCPProcesses)
			}
		})
	}
}

// onlyManifest is the one run manifest in root.
func onlyManifest(t *testing.T, root string) subagentManifest {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, subagentManifestDir))
	var ids []string
	for _, entry := range entries {
		if match := subagentManifestName.FindStringSubmatch(entry.Name()); match != nil {
			ids = append(ids, match[1])
		}
	}
	if err != nil || len(ids) != 1 {
		t.Fatalf("manifests %v: %v", ids, err)
	}
	return manifestOf(t, root, ids[0])
}
