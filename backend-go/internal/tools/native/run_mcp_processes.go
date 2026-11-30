package native

import (
	"log/slog"
	"time"
)

// A run's own stdio MCP servers stop when the run ends (runMCP.end). A server that stops without
// ending them (a crash, a SIGKILL) leaves them running, and those of a run without a sandbox, or
// in a checkout, keep writing in its folders while the next server collects them. So the servers
// a run starts are recorded where its recovery reads (the sub-agent run's manifest, the
// delegated run's worktree record) as long as they run, and recovery kills what is left of them
// before it touches the run's worktree.

// mcpProcess is a stdio MCP server process a run started: its pid, which leads a process group
// of its own (the MCP manager starts each server so), and its start time, which a process that
// reuses the pid does not share.
type mcpProcess struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

// mcpProcessesOf names the processes with pids as they are now. The servers are children of
// this process that have not been waited for, so no other process can have their pids yet; one
// that is gone already, or where the system cannot tell a start time (identify), is left out.
func mcpProcessesOf(pids []int) []mcpProcess {
	var processes []mcpProcess
	for _, pid := range pids {
		identity, err := identify(pid)
		if err != nil {
			continue
		}
		if identity.start != 0 {
			processes = append(processes, mcpProcess{PID: pid, Start: identity.start})
		}
		identity.close()
	}
	return processes
}

// reapMCPProcesses kills the recorded servers a stopped server left running, with what their
// process groups still hold (a wrapper's grandchildren), and waits at most timeout for each to
// be gone. A process is killed only when it is still the one recorded (identityOf: the same pid
// with the same start time): one that is gone, or whose pid another process has now, is left
// alone. It returns how many it killed.
func reapMCPProcesses(processes []mcpProcess, timeout time.Duration, logger *slog.Logger) int {
	killed := 0
	for _, process := range processes {
		if process.Start == 0 {
			continue
		}
		identity, err := identityOf(process.PID, process.Start)
		if err != nil {
			continue
		}
		// The group first, while its leader is alive and so its id is no other process's.
		groupErr := killProcessGroup(identity)
		leaderErr := killProcess(identity)
		if groupErr != nil || leaderErr != nil {
			logger.Warn("stop an MCP server a stopped server left running", "pid", process.PID, "group_error", groupErr, "error", leaderErr)
		} else {
			killed++
		}
		if timeout > 0 && !identity.waitGone(timeout) {
			logger.Warn("an MCP server a stopped server left running is still there after its kill", "pid", process.PID)
		}
		identity.close()
	}
	return killed
}
