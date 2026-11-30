package native

import (
	"bufio"
	"os"
)

// ExecReaperCommand is the hidden jad subcommand an unsandboxed bash, exec, tool_smith or
// hook child starts under on Linux (TOOL-01). jad's binary, marked a child subreaper, starts
// the program in its own process group and adopts every descendant that leaves it, setsid
// ones included, so the call's timeout, cancel, group kill and run-end sweep reach them all:
// the call signals the reaper (signalExecReaper), and the reaper signals the descendants.
const ExecReaperCommand = "__exec-reaper"

// execReaperStatus is the parent's end of a reaper's status pipe. The reaper writes "P" once
// the program started (or "E <errno> <message>" when it could not), then "X <wait status>"
// when the program itself exited; the reaper may stay after that, while descendants the
// program left live.
type execReaperStatus struct {
	file   *os.File
	reader *bufio.Reader
	// writer is the reaper's end, closed here once the reaper started; program is the
	// program's path, for a start error.
	writer  *os.File
	program string
}
