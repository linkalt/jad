//go:build linux

package native

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// execReaperEnv marks a start of jad's binary as the reaper, so a test binary, which has
	// no jad main, runs it from init too. The reaper drops it from the program's environment.
	execReaperEnv = "JAD_EXEC_REAPER"
	// execReaperForce is the hard kill the call sends the reaper: SIGKILL would end the reaper
	// itself and leave its setsid descendants to init.
	execReaperForce = syscall.SIGUSR1
	// execReaperParentGone is the reaper's parent-death signal: jad ended, so everything the
	// call left is stopped, SIGTERM first and SIGKILL after the call's kill grace. Not SIGHUP,
	// whose disposition (ignored under nohup) the program inherits as before.
	execReaperParentGone = syscall.SIGUSR2
	// execReaperKillPoll is how often a hard kill is repeated until no descendant is left, for
	// one that forked while it was being killed.
	execReaperKillPoll = 10 * time.Millisecond
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == ExecReaperCommand && os.Getenv(execReaperEnv) == "1" {
		os.Exit(RunExecReaper(os.Args[2:], os.Stderr))
	}
}

// execReapers are the reapers that were started and not yet waited for, by pid. The call's
// signals for a reaper's process group go to the reaper instead (signalExecReaper); *os.Process
// signals through a pidfd, so a waited-for reaper's reused pid is never signalled.
var execReapers = struct {
	sync.Mutex
	processes map[int]*os.Process
}{processes: make(map[int]*os.Process)}

// prepareExecReaper makes command start under the reaper: jad's own binary, given the
// command's files at the same fds and the status pipe after them. A command that cannot
// start anyway (Err set) is left as it is. grace is the call's kill grace, which the reaper
// keeps between SIGTERM and SIGKILL when jad itself ended.
func prepareExecReaper(command *exec.Cmd, grace time.Duration) (*execReaperStatus, error) {
	if command.Err != nil {
		return nil, nil
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	files := len(command.ExtraFiles)
	args := []string{"jad", ExecReaperCommand,
		"--status-fd", strconv.Itoa(3 + files), "--files", strconv.Itoa(files),
		"--grace", strconv.FormatInt(grace.Milliseconds(), 10), "--argv0", command.Args[0],
		"--", command.Path}
	program := command.Path
	command.Args = append(args, command.Args[1:]...)
	// The running binary, even when a newer jad replaced the file since.
	command.Path = "/proc/self/exe"
	command.ExtraFiles = append(slices.Clip(command.ExtraFiles), writer)
	environment := command.Env
	if environment == nil {
		environment = os.Environ()
	}
	command.Env = append(slices.Clip(environment), execReaperEnv+"=1")
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Pdeathsig = execReaperParentGone
	return &execReaperStatus{file: reader, reader: bufio.NewReader(reader), writer: writer, program: program}, nil
}

// start starts the reaper and waits for its word on the program: started, or the error that
// starting it gave, as exec.Cmd.Start would have returned it.
func (s *execReaperStatus) start(command *exec.Cmd) error {
	err := command.Start()
	_ = s.writer.Close()
	if err != nil {
		_ = s.file.Close()
		return err
	}
	line, readErr := s.reader.ReadString('\n')
	if readErr == nil && line == "P\n" {
		execReapers.Lock()
		execReapers.processes[command.Process.Pid] = command.Process
		execReapers.Unlock()
		return nil
	}
	waitErr := command.Wait()
	_ = s.file.Close()
	if readErr == nil && strings.HasPrefix(line, "E ") {
		return s.startError(strings.TrimSuffix(line[2:], "\n"))
	}
	return fmt.Errorf("%s did not start %s: %v", ExecReaperCommand, s.program, waitErr)
}

// startError rebuilds the reaper's "<errno> <message>" as the *os.PathError a direct start
// gives, so a missing program still is os.ErrNotExist.
func (s *execReaperStatus) startError(report string) error {
	number, message, _ := strings.Cut(report, " ")
	if errno, err := strconv.Atoi(number); err == nil && errno > 0 {
		return &os.PathError{Op: "fork/exec", Path: s.program, Err: syscall.Errno(errno)}
	}
	return errors.New(message)
}

// watchExecReaper reports the program's exit as soon as the reaper writes it; the reaper itself
// is waited for after that, once its last descendant is gone.
func (c *startedBashChild) watchExecReaper() {
	go func() {
		reported := false
		if line, err := c.reaper.reader.ReadString('\n'); err == nil && strings.HasPrefix(line, "X ") {
			if value, err := strconv.ParseUint(strings.TrimSpace(line[2:]), 10, 32); err == nil {
				c.exitCode, c.hasExitCode, c.signal = waitStatusExit(syscall.WaitStatus(value))
				reported = true
				close(c.done)
			}
		}
		waitErr := c.command.Wait()
		execReapers.Lock()
		delete(execReapers.processes, c.command.Process.Pid)
		execReapers.Unlock()
		_ = c.reaper.file.Close()
		if !reported {
			c.exitCode, c.hasExitCode, c.signal = bashExitStatus(waitErr)
			close(c.done)
		}
	}()
}

// signalExecReaper hands a signal for process group pgid to the reaper that leads it: SIGTERM
// as it is, SIGKILL as execReaperForce. false means pgid is no reaper's.
func signalExecReaper(pgid int, force bool) bool {
	execReapers.Lock()
	process := execReapers.processes[pgid]
	execReapers.Unlock()
	if process == nil {
		return false
	}
	signal := syscall.SIGTERM
	if force {
		signal = execReaperForce
	}
	_ = process.Signal(signal)
	return true
}

// RunExecReaper is ExecReaperCommand: it marks itself a child subreaper, starts the program
// after "--" in its own process group with fds 0-2 and the --files fds from 3 on, writes the
// status pipe (--status-fd, see execReaperStatus), and stays until no descendant is left.
// SIGTERM reaches the program's group and every descendant outside it; execReaperForce kills
// them all, again until none is left; execReaperParentGone is SIGTERM and, after --grace ms,
// the hard kill. Its exit code is the program's (128 + signal for a killed one).
func RunExecReaper(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet(ExecReaperCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	statusFD := flags.Int("status-fd", -1, "fd of the status pipe")
	files := flags.Int("files", 0, "number of the program's fds from 3 on")
	graceMs := flags.Int64("grace", 0, "ms between SIGTERM and SIGKILL once jad ended")
	argv0 := flags.String("argv0", "", "the program's argv[0]")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	program := flags.Args()
	if *files < 0 || *statusFD != 3+*files || len(program) == 0 {
		fmt.Fprintln(stderr, ExecReaperCommand+": want --status-fd 3+files and a program after --")
		return 2
	}
	syscall.CloseOnExec(*statusFD)
	status := os.NewFile(uintptr(*statusFD), "exec-reaper-status")
	fail := func(err error) int {
		errno := 0
		var number syscall.Errno
		if errors.As(err, &number) {
			errno = int(number)
		}
		fmt.Fprintf(status, "E %d %s\n", errno, strings.ReplaceAll(err.Error(), "\n", " "))
		return 127
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fail(fmt.Errorf("%s: PR_SET_CHILD_SUBREAPER: %w", ExecReaperCommand, err))
	}
	// Before the start, so no signal of the call can end the reaper instead.
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGTERM, execReaperForce, execReaperParentGone)
	childFiles := []*os.File{os.Stdin, os.Stdout, os.Stderr}
	for index := range *files {
		childFiles = append(childFiles, os.NewFile(uintptr(3+index), "exec-reaper-file"))
	}
	argv := slices.Clone(program)
	if *argv0 != "" {
		argv[0] = *argv0
	}
	process, err := os.StartProcess(program[0], argv, &os.ProcAttr{
		Env:   slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, execReaperEnv+"=") }),
		Files: childFiles,
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return fail(err)
	}
	child := process.Pid
	_ = process.Release()
	_, _ = io.WriteString(status, "P\n")
	// Only the program holds the call's pipes now: the call sees their end when it and its
	// descendants close them, not when the reaper does.
	if null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
		for fd := range 3 {
			_ = unix.Dup3(int(null.Fd()), fd, 0)
		}
		_ = null.Close()
	}
	for _, file := range childFiles[3:] {
		_ = file.Close()
	}
	return superviseExecReaperChild(child, status, time.Duration(*graceMs)*time.Millisecond, signals)
}

type execReaperReaped struct {
	pid    int
	status syscall.WaitStatus
}

// superviseExecReaperChild reaps every descendant until none is left and acts on the call's
// signals; it returns the program's exit code.
func superviseExecReaperChild(child int, status *os.File, grace time.Duration, signals <-chan os.Signal) int {
	reaped := make(chan execReaperReaped)
	go func() {
		defer close(reaped)
		for {
			var waitStatus syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &waitStatus, 0, nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				// ECHILD: no descendant is left, and none can be adopted any more.
				return
			}
			reaped <- execReaperReaped{pid: pid, status: waitStatus}
		}
	}()
	var childStatus syscall.WaitStatus
	childReaped, forced := false, false
	var poll <-chan time.Time
	var graceChannel <-chan time.Time
	force := func() {
		if !forced {
			forced = true
			poll = time.NewTicker(execReaperKillPoll).C
		}
		signalExecReaperDescendants(child, !childReaped, syscall.SIGKILL)
	}
	for {
		select {
		case process, ok := <-reaped:
			if !ok {
				return execReaperExitCode(childStatus)
			}
			if process.pid == child {
				childReaped, childStatus = true, process.status
				_, _ = fmt.Fprintf(status, "X %d\n", uint32(process.status))
				_ = status.Close()
			}
		case received := <-signals:
			switch {
			case forced:
			case received == execReaperForce:
				force()
			case received == execReaperParentGone:
				signalExecReaperDescendants(child, !childReaped, syscall.SIGTERM)
				if graceChannel == nil {
					graceChannel = time.After(grace)
				}
			default:
				signalExecReaperDescendants(child, !childReaped, syscall.SIGTERM)
			}
		case <-graceChannel:
			graceChannel = nil
			force()
		case <-poll:
			signalExecReaperDescendants(child, !childReaped, syscall.SIGKILL)
		}
	}
}

func execReaperExitCode(status syscall.WaitStatus) int {
	switch {
	case status.Exited():
		return status.ExitStatus()
	case status.Signaled():
		return 128 + int(status.Signal())
	}
	return 1
}

// signalExecReaperDescendants signals the program's process group while the program is not
// reaped (its id cannot name another group until then), and every other descendant on its
// own: one that left the group, by setsid or setpgid, or any once the program is gone.
func signalExecReaperDescendants(child int, group bool, signal syscall.Signal) {
	if group {
		_ = syscall.Kill(-child, signal)
	}
	for _, pid := range execReaperDescendants() {
		if group {
			if stat, ok := readProcStat(pid); ok && stat.pgrp == child {
				continue
			}
		}
		_ = syscall.Kill(pid, signal)
	}
}

// execReaperRereads bounds how many passes execReaperDescendantsFrom makes after the first. A
// descendant a pass missed because its parent exited between two reads was reparented to its
// nearest living ancestor that is a subreaper: the reaper, or a descendant the pass had
// already reached. Either way it stays reachable from the reaper. When the adopter, or a
// process on the path to it, exits during a pass, that pass forces a further pass within the
// bound if it reaches a different set of processes than the one before or fails to read that
// process's children; an exit read as a zombie may do neither. A pass can still miss a
// descendant: one forked or reparented after its adopter's read; one that moves between the
// adopter's threads while procChildren reads their lists one by one; and one under a path
// process that exited and was read as a zombie, which returns ok with an empty list. The
// bound keeps a program that orphans children without end from holding the reaper's select
// loop, whose force signal and kill poll must still be served. Once forced cleanup starts,
// the kill poll walks again every execReaperKillPoll and recovers these; the call's SIGTERM
// alone makes one walk.
const execReaperRereads = 4

// execReaperDescendants lists this process's descendants: from the children lists of
// /proc/<pid>/task/<tid>/children, else, on a kernel without them, from every process's
// parent in /proc/<pid>/stat.
func execReaperDescendants() []int {
	self := os.Getpid()
	if _, ok := procChildren(self); !ok {
		return execReaperDescendantsFrom(self, procChildrenFromSnapshots(self, procChildrenByParent))
	}
	return execReaperDescendantsFrom(self, procChildren)
}

// execReaperDescendantsFrom lists self's descendants by children, each once: a pass from self,
// then up to execReaperRereads more, until one is stable: it lists nothing new, reaches the
// same processes as the pass before, and read every process's children (children's ok).
// Every pass reads the children of each process reachable from self once, those listed by an
// earlier pass included, so a process adopted by a descendant that was already listed is
// found too. A pass that reaches other processes than the one before, or that failed a read,
// may have missed a process reparented by an exit during it, so it is not a stable one.
func execReaperDescendantsFrom(self int, children func(int) ([]int, bool)) []int {
	var descendants []int
	listed := map[int]bool{self: true}
	pass := func() (visited map[int]bool, complete bool) {
		visited = map[int]bool{self: true}
		complete = true
		pending := []int{self}
		for len(pending) > 0 {
			pid := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			list, ok := children(pid)
			complete = complete && ok
			for _, child := range list {
				if !listed[child] {
					listed[child] = true
					descendants = append(descendants, child)
				}
				if !visited[child] {
					visited[child] = true
					pending = append(pending, child)
				}
			}
		}
		return visited, complete
	}
	previous, _ := pass()
	for range execReaperRereads {
		found := len(descendants)
		visited, complete := pass()
		if len(descendants) == found && complete && maps.Equal(visited, previous) {
			break
		}
		previous = visited
	}
	return descendants
}

// procChildren is pid's children from its threads' children lists; ok is false when the
// lists cannot be read, and true when any thread's list was read. The lists are read one by
// one, not as one atomic read.
func procChildren(pid int) ([]int, bool) {
	base := "/proc/" + strconv.Itoa(pid) + "/task/"
	tasks, err := os.ReadDir(base)
	if err != nil {
		return nil, false
	}
	var children []int
	read := false
	for _, task := range tasks {
		data, err := os.ReadFile(base + task.Name() + "/children")
		if err != nil {
			continue
		}
		read = true
		for _, field := range strings.Fields(string(data)) {
			if child, err := strconv.Atoi(field); err == nil {
				children = append(children, child)
			}
		}
	}
	return children, read
}

// procChildrenByParent maps every process's parent in its stat line to its children; complete
// is false when the snapshot is torn (see childrenByParent) or /proc cannot be listed.
func procChildrenByParent() (children map[int][]int, complete bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return childrenByParent(pids, func(pid int) (int, bool) {
		stat, ok := readProcStat(pid)
		return stat.ppid, ok
	})
}

// childrenByParent maps the parent that stat gives for each of pids to its children, those
// whose stat could not be read left out. The listing and the reads are not one atomic
// snapshot: complete is false when a stat that was read names a parent that is in pids but
// whose own stat could not be read, since that parent's exit left its subtree unconnected
// to the processes above it.
func childrenByParent(pids []int, stat func(pid int) (ppid int, ok bool)) (children map[int][]int, complete bool) {
	children = make(map[int][]int)
	read := make(map[int]bool, len(pids))
	for _, pid := range pids {
		ppid, ok := stat(pid)
		read[pid] = ok
		if ok {
			children[ppid] = append(children[ppid], pid)
		}
	}
	for ppid := range children {
		if ok, listed := read[ppid]; ppid != 0 && listed && !ok {
			return children, false
		}
	}
	return children, true
}

// procChildrenFromSnapshots is a children reader for execReaperDescendantsFrom over
// snapshots: reading root's children takes a new one, so each walk and re-read sees the
// reparenting since the last, the other reads use it. A read served from a torn snapshot
// (the snapshot's complete is false) reports ok false.
func procChildrenFromSnapshots(root int, snapshot func() (map[int][]int, bool)) func(int) ([]int, bool) {
	var children map[int][]int
	complete := false
	return func(pid int) ([]int, bool) {
		if pid == root || children == nil {
			children, complete = snapshot()
		}
		return children[pid], complete
	}
}
