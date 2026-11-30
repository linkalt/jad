package native

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A descendant that outlives the shell keeps the output pipes open; drainAfterExit is how long
// the call waits for it before it cuts the output.
func TestRunBashCommandDrainAfterExitIsTheRequestsOwn(t *testing.T) {
	run := func(drain time.Duration) time.Duration {
		started := time.Now()
		child := runBashCommand(context.Background(), bashChildRequest{
			file:           "/bin/sh",
			args:           []string{"-c", "sleep 1 & echo hi"},
			cwd:            t.TempDir(),
			environment:    []string{"PATH=/usr/bin:/bin"},
			drainAfterExit: drain,
		})
		if child.spawnError != nil {
			t.Skip("cannot start /bin/sh: " + child.spawnError.Error())
		}
		return time.Since(started)
	}
	short := run(60 * time.Millisecond)
	if short >= 400*time.Millisecond {
		t.Fatalf("drainAfterExit 60ms returned after %v, want well under the 500ms default", short)
	}
	long := run(700 * time.Millisecond)
	if long < 700*time.Millisecond {
		t.Fatalf("drainAfterExit 700ms returned after %v, want at least 700ms", long)
	}
}

func TestRunBashCommandZeroDeadlinesTakeTheDefaults(t *testing.T) {
	started := time.Now()
	child := runBashCommand(context.Background(), bashChildRequest{
		file:        "/bin/sh",
		args:        []string{"-c", "sleep 1 & echo hi"},
		cwd:         t.TempDir(),
		environment: []string{"PATH=/usr/bin:/bin"},
	})
	if child.spawnError != nil {
		t.Skip("cannot start /bin/sh: " + child.spawnError.Error())
	}
	if elapsed := time.Since(started); elapsed < bashDrainAfterExit {
		t.Fatalf("a request without drainAfterExit returned after %v, want at least %v", elapsed, bashDrainAfterExit)
	}
}

// heldPipeChild starts sleep 10 in its own process group with a stdout pipe whose write end
// the test also holds, as a descendant out of the kill's reach would: the pipe stays open
// after the child is killed until the cleanup closes it.
func heldPipeChild(t *testing.T) *startedBashChild {
	t.Helper()
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdoutWriter.Close() })
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("sleep", "10")
	command.Stdout, command.Stderr = stdoutWriter, stderrWriter
	configureProcessGroup(command)
	if err := command.Start(); err != nil {
		t.Skip("cannot start sleep: " + err.Error())
	}
	_ = stderrWriter.Close()
	child := &startedBashChild{command: command, stdout: stdoutReader, stderr: stderrReader}
	child.watch()
	return child
}

// An output pipe that stays open after SIGKILL makes the call wait; killDeadline is how long
// it waits after SIGKILL before it returns anyway.
func TestRunBashCommandKillDeadlineIsTheRequestsOwn(t *testing.T) {
	run := func(deadline time.Duration) (time.Duration, bool) {
		started := time.Now()
		child := superviseBashChild(context.Background(), bashChildRequest{
			collector:    newBashOutputCollector(bashStreamLimits{}, bashStreamLimits{}, 0, true),
			timeout:      50 * time.Millisecond,
			killGrace:    50 * time.Millisecond,
			killDeadline: deadline,
			// Longer than any killDeadline here, so the drain timer cannot end the call first.
			drainAfterExit: 30 * time.Second,
		}, heldPipeChild(t), started, bashChildResult{spill: make(map[bashStream]bashSpillOutcome)})
		if !child.timedOut || child.signal != "SIGTERM" {
			t.Fatalf("timedOut=%v signal=%q, want a timeout that ended the child with SIGTERM", child.timedOut, child.signal)
		}
		return time.Since(started), child.leftRunning
	}
	short, leftShort := run(150 * time.Millisecond)
	if !leftShort || short >= time.Second {
		t.Fatalf("killDeadline 150ms: leftRunning=%v after %v, want true and well under 1s", leftShort, short)
	}
	long, leftLong := run(900 * time.Millisecond)
	if !leftLong || long < 900*time.Millisecond {
		t.Fatalf("killDeadline 900ms: leftRunning=%v after %v, want true and at least 900ms", leftLong, long)
	}
}

// Without a request value the call keeps the old 2 s wait.
// The output pipes' write ends are held here too (holdBashOutputPipes), so the call waits for
// them after SIGKILL.
func TestRunBashCommandZeroKillDeadlineTakesTheDefault(t *testing.T) {
	holdBashOutputPipes(t)
	started := time.Now()
	child := runBashCommand(context.Background(), bashChildRequest{
		file:        "/bin/sh",
		args:        []string{"-c", "sleep 10"},
		cwd:         t.TempDir(),
		environment: []string{"PATH=/usr/bin:/bin"},
		timeout:     50 * time.Millisecond,
		killGrace:   50 * time.Millisecond,
		// Longer than the default kill deadline, so the drain timer cannot end the call first.
		drainAfterExit: 30 * time.Second,
	})
	if child.spawnError != nil {
		t.Skip("cannot start /bin/sh: " + child.spawnError.Error())
	}
	if elapsed := time.Since(started); !child.leftRunning || elapsed < bashKillDeadline {
		t.Fatalf("leftRunning=%v after %v, want true and at least %v", child.leftRunning, elapsed, bashKillDeadline)
	}
}

// holdBashOutputPipes makes every pipe runBashCommand opens keep a second write end, open until
// the test ends: like a descendant that outlives every kill.
func holdBashOutputPipes(t *testing.T) {
	installBashSeams(t, func() (*os.File, *os.File, error) {
		reader, writer, err := os.Pipe()
		if err != nil {
			return nil, nil, err
		}
		fd, err := syscall.Dup(int(writer.Fd()))
		if err != nil {
			_ = reader.Close()
			_ = writer.Close()
			return nil, nil, err
		}
		held := os.NewFile(uintptr(fd), "held")
		t.Cleanup(func() { _ = held.Close() })
		return reader, writer, nil
	}, newInterpreterCommand)
}
