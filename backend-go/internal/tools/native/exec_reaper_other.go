//go:build !linux

package native

import (
	"fmt"
	"io"
	"os/exec"
	"time"
)

// RunExecReaper is ExecReaperCommand; the reaper exists only on Linux.
func RunExecReaper(_ []string, stderr io.Writer) int {
	fmt.Fprintln(stderr, ExecReaperCommand+" runs only on Linux")
	return 2
}

// prepareExecReaper never wraps a command here: a child that calls setsid leaves the call's
// process group, as before.
func prepareExecReaper(*exec.Cmd, time.Duration) (*execReaperStatus, error) { return nil, nil }

func (s *execReaperStatus) start(command *exec.Cmd) error { return command.Start() }

func (c *startedBashChild) watchExecReaper() { c.watchCommand() }

func signalExecReaper(int, bool) bool { return false }
