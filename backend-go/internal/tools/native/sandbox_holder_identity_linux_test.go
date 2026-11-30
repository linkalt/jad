//go:build linux

package native

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SEC-09: on Linux 5.3+ a process is named by a pidfd, opened close-on-exec, and SIGKILL goes
// through it: it reaches the process the pidfd was opened for even when the pid now names
// another one, which is left alone.
func TestIdentityKillsThroughItsPidfd(t *testing.T) {
	target, identity := startSleeper(t)
	if identity.pidfd < 0 {
		t.Skip("no pidfd_open on this kernel (Linux < 5.3): the pid and start time are used")
	}
	flags, err := unix.FcntlInt(uintptr(identity.pidfd), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("pidfd flags = %#x, %v; want FD_CLOEXEC", flags, err)
	}
	bystander := exec.Command("sleep", "60")
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bystander.Process.Kill(); _ = bystander.Wait() })
	// The pid is another process's: a kill by pid would end the bystander.
	misnamed := identity
	misnamed.pid = bystander.Process.Pid
	if err := killProcess(misnamed); err != nil {
		t.Fatal(err)
	}
	if !endedWithin(target.Process.Pid, 10*time.Second) {
		t.Fatal("the kill did not reach the process of the pidfd")
	}
	if endedWithin(bystander.Process.Pid, grace) {
		t.Fatal("the kill went by pid to another process")
	}
}
