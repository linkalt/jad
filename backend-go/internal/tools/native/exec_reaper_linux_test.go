//go:build linux

package native

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// markedSleep is a sleep command whose duration no other process uses, so the test finds
// it in /proc by its command line, inside a sandbox's PID namespace too.
func markedSleep() string {
	return fmt.Sprintf("60.%09d", time.Now().UnixNano()%1_000_000_000)
}

// markedSleepPID is the host pid of the live process running sleep marker, 0 if none.
func markedSleepPID(marker string) int {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err == nil && bytes.HasSuffix(data, []byte("\x00"+marker+"\x00")) && alive(pid) {
			return pid
		}
	}
	return 0
}

// waitMarkedSleep waits until the marked sleep runs and returns its pid.
func waitMarkedSleep(t *testing.T, marker string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if pid := markedSleepPID(marker); pid != 0 {
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("sleep %s never started", marker)
	return 0
}

func requireSetsid(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not installed")
	}
}

// setsidSleep is a shell command that leaves a sleep in its own session that ignores
// SIGTERM, so only the hard kill stops it.
func setsidSleep(marker string) string {
	return `setsid sh -c 'trap "" TERM; exec sleep ` + marker + `'`
}

// setsidRequest runs a shell that leaves a setsid sleep holding its stdout, then waits.
func setsidRequest(t *testing.T, marker string) bashChildRequest {
	return bashChildRequest{
		file:        "/bin/sh",
		args:        []string{"-c", setsidSleep(marker) + " & sleep 30"},
		cwd:         t.TempDir(),
		environment: []string{"PATH=/usr/bin:/bin"},
		killGrace:   100 * time.Millisecond,
	}
}

// expectGone fails unless the process with pid is gone within waitDead's wait.
func expectGone(t *testing.T, pid int, what string) {
	t.Helper()
	if !waitDead(pid) {
		t.Fatalf("%s: setsid sleep %d still runs", what, pid)
	}
}

// TOOL-01: a child that calls setsid leaves the call's process group; the exec reaper still
// stops it on the call's timeout and cancel.
func TestSetsidChildDiesWithTheCall(t *testing.T) {
	requireSetsid(t)
	cases := map[string]func(*testing.T, string) bashChildResult{
		"timeout": func(t *testing.T, marker string) bashChildResult {
			request := setsidRequest(t, marker)
			request.timeout = time.Second
			return runBashCommand(context.Background(), request)
		},
		"cancel": func(t *testing.T, marker string) bashChildResult {
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				// Not waitMarkedSleep: only the test's goroutine may fail it.
				for deadline := time.Now().Add(10 * time.Second); markedSleepPID(marker) == 0 && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
				cancel()
			}()
			return runBashCommand(ctx, setsidRequest(t, marker))
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			marker := markedSleep()
			done := make(chan bashChildResult, 1)
			go func() { done <- run(t, marker) }()
			pid := waitMarkedSleep(t, marker)
			t.Cleanup(func() { killIfMarked(pid, marker) })
			result := <-done
			if result.spawnError != nil {
				t.Fatal(result.spawnError)
			}
			if result.leftRunning || result.timedOut != (name == "timeout") || result.aborted != (name == "cancel") {
				t.Fatalf("result %+v, want a %s call that left nothing running", result, name)
			}
			expectGone(t, pid, name)
		})
	}
}

// SIGTERM reaches a setsid descendant too: one that ends on it ends the call long before the
// kill grace would bring SIGKILL.
func TestSetsidChildGetsTheCallsSIGTERM(t *testing.T) {
	requireSetsid(t)
	marker := markedSleep()
	request := setsidRequest(t, marker)
	request.args = []string{"-c", "setsid sleep " + marker + " & sleep 30"}
	request.timeout = 300 * time.Millisecond
	request.killGrace = 20 * time.Second
	done := make(chan bashChildResult, 1)
	started := time.Now()
	go func() { done <- runBashCommand(context.Background(), request) }()
	pid := waitMarkedSleep(t, marker)
	t.Cleanup(func() { killIfMarked(pid, marker) })
	result := <-done
	if elapsed := time.Since(started); elapsed > 10*time.Second || !result.timedOut || result.termination != "sigterm" {
		t.Fatalf("result %+v after %v, want a timeout that SIGTERM alone ended", result, elapsed)
	}
	expectGone(t, pid, "SIGTERM")
}

// A setsid sleep whose shell exits between the walk's read of the reaper's children and its
// read of the shell's is reparented to the reaper; the next pass lists it, once.
func TestExecReaperDescendantsFindsAnOrphanReparentedMidWalk(t *testing.T) {
	const self, shell, sleep = 1, 2, 3
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		if pid != self {
			return nil, true // the shell has exited; the sleep has none
		}
		if reads[self] == 1 {
			return []int{shell}, true
		}
		return []int{shell, sleep}, true // the shell is not reaped yet
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{shell, sleep}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if want := map[int]int{self: 3, shell: 3, sleep: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: a pass, one that finds the sleep, one that finds none, each reading every reachable process once", reads, want)
	}
}

// A process found twice, under two parents or again on a later pass, is listed once and read
// once per pass.
func TestExecReaperDescendantsListsEachProcessOnce(t *testing.T) {
	const self, first, second, shared = 1, 2, 3, 4
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		switch pid {
		case self:
			if reads[self] == 1 {
				return []int{first, second}, true
			}
			return []int{first, second, shared}, true
		case first, second:
			return []int{shared}, true
		}
		return nil, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{first, second, shared}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("descendants %v, want each of %v once", got, want)
	}
	if want := map[int]int{self: 2, first: 2, second: 2, shared: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: each process once per pass, though it has two parents", reads, want)
	}
}

// A reaper whose every re-read finds a new child stops after execReaperRereads of them.
func TestExecReaperDescendantsStopsAfterTheRereads(t *testing.T) {
	const self = 1
	selfReads := 0
	children := func(pid int) ([]int, bool) {
		if pid != self {
			return nil, true
		}
		selfReads++
		return []int{100 + selfReads}, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := 1 + execReaperRereads; selfReads != want || len(got) != want {
		t.Fatalf("%d reads of the reaper's children listed %v, want %d of each", selfReads, got, want)
	}
}

// Without children lists, each read of the reaper's children takes a new snapshot of the
// parents: a sleep listed under its shell after the shell's stat is gone is found once the
// next snapshot shows it reparented to the reaper.
func TestExecReaperDescendantsBySnapshotsFindAnOrphanReparentedMidScan(t *testing.T) {
	const self, shell, sleep = 1, 2, 3
	snapshots := []map[int][]int{
		{shell: {sleep}},
		{self: {sleep}},
		{self: {sleep}},
	}
	taken := 0
	snapshot := func() (map[int][]int, bool) {
		taken++
		return snapshots[min(taken, len(snapshots))-1], true
	}
	got := execReaperDescendantsFrom(self, procChildrenFromSnapshots(self, snapshot))
	if want := []int{sleep}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if taken != 3 {
		t.Fatalf("%d snapshots, want 3: a walk, a re-read that finds the sleep, one that finds none", taken)
	}
}

// A grandchild whose parent exits between the walk's reads is adopted by its nearest living
// subreaper, which may be a descendant the walk already listed rather than the reaper: the
// next pass reads that subreaper again and lists the grandchild, once.
func TestExecReaperDescendantsFindsAnOrphanAdoptedByANestedSubreaper(t *testing.T) {
	const self, subreaper, parent, child = 1, 2, 3, 4
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		switch pid {
		case self:
			return []int{subreaper}, true
		case subreaper:
			if reads[subreaper] == 1 {
				return []int{parent}, true
			}
			return []int{child}, true // the parent has exited; the subreaper adopted its child
		}
		return nil, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{subreaper, parent, child}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if want := map[int]int{self: 3, subreaper: 3, parent: 1, child: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: every pass reads each reachable process once", reads, want)
	}
}

// Without children lists, the pass that finds an orphan adopted by a nested subreaper takes
// its own snapshot of the parents.
func TestExecReaperDescendantsBySnapshotsFindAnOrphanAdoptedByANestedSubreaper(t *testing.T) {
	const self, subreaper, parent, child = 1, 2, 3, 4
	snapshots := []map[int][]int{
		{self: {subreaper}, subreaper: {parent}},
		{self: {subreaper}, subreaper: {child}},
	}
	taken := 0
	snapshot := func() (map[int][]int, bool) {
		taken++
		return snapshots[min(taken, len(snapshots))-1], true
	}
	got := execReaperDescendantsFrom(self, procChildrenFromSnapshots(self, snapshot))
	if want := []int{subreaper, parent, child}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if taken != 3 {
		t.Fatalf("%d snapshots, want 3: a first pass, a pass that finds the child, a pass that finds none", taken)
	}
}

// A subreaper adopts a grandchild when its parent exits, and a process on the path to that
// subreaper can exit during a pass too: the pass then reaches fewer processes and lists
// nothing new, though the grandchild is adopted and unlisted. A pass that reaches a different
// set of processes than the one before does not end the walk.
func TestExecReaperDescendantsKeepsWalkingWhileTheReachedSetChanges(t *testing.T) {
	const self, b, a, subreaper, parent, child = 1, 2, 3, 4, 5, 6
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		switch pid {
		case self:
			return []int{b}, true
		case b:
			if reads[b] <= 2 {
				return []int{a}, true
			}
			return []int{subreaper}, true // a has exited; b adopted the subreaper
		case a:
			if reads[a] == 1 {
				return []int{subreaper}, true
			}
			return nil, true // a exits during the second pass, before its children are read
		case subreaper:
			if reads[subreaper] == 1 {
				return []int{parent}, true
			}
			return []int{child}, true // the parent has exited; the subreaper adopted its child
		}
		return nil, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{b, a, subreaper, parent, child}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if want := map[int]int{self: 4, b: 4, a: 2, subreaper: 3, parent: 1, child: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: a pass that reaches fewer processes lists nothing new but is not stable", reads, want)
	}
}

// A child of the reaper that exits after the reaper's read of its children yields none on the
// second pass: that pass reaches fewer processes and lists nothing new, and the process the
// child's exit reparented to the reaper shows only on the third pass.
func TestExecReaperDescendantsKeepsWalkingAfterAPassReachesFewer(t *testing.T) {
	const self, subreaper, parent, orphan = 1, 2, 3, 4
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		switch pid {
		case self:
			if reads[self] <= 2 {
				return []int{subreaper}, true
			}
			return []int{subreaper, orphan}, true
		case subreaper:
			if reads[subreaper] == 1 {
				return []int{parent}, true
			}
			return nil, true // the subreaper has exited, a zombie with no children; the orphan moved to self
		}
		return nil, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{subreaper, parent, orphan}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if want := map[int]int{self: 4, subreaper: 4, parent: 1, orphan: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: four passes, the second reaching fewer processes than the first", reads, want)
	}
}

// Without children lists, a pass that reaches fewer processes than the one before does not
// end the walk either, and each pass takes its own snapshot.
func TestExecReaperDescendantsBySnapshotsKeepWalkingAfterAPassReachesFewer(t *testing.T) {
	const self, subreaper, parent, orphan = 1, 2, 3, 4
	snapshots := []map[int][]int{
		{self: {subreaper}, subreaper: {parent}},
		{self: {subreaper}},
		{self: {subreaper, orphan}},
	}
	taken := 0
	snapshot := func() (map[int][]int, bool) {
		taken++
		return snapshots[min(taken, len(snapshots))-1], true
	}
	got := execReaperDescendantsFrom(self, procChildrenFromSnapshots(self, snapshot))
	if want := []int{subreaper, parent, orphan}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if taken != 4 {
		t.Fatalf("%d snapshots, want 4: a first pass, a pass that reaches fewer, a pass that finds the orphan, a pass that finds none", taken)
	}
}

// A snapshot taken while processes exit can be torn: a's stat is gone, so s, whose parent is
// a, hangs off nothing, and c below it is not reached. Two such snapshots reach the same
// processes, though c is adopted by the reaper's child r. A pass served from a torn
// snapshot is not a stable one; the walk goes on to the snapshot that is whole.
func TestExecReaperDescendantsBySnapshotsKeepWalkingAfterATornSnapshot(t *testing.T) {
	const self, r, a, s, c = 1, 2, 3, 4, 5
	snapshots := []struct {
		parents  map[int][]int
		complete bool
	}{
		{map[int][]int{self: {r}, a: {s}, s: {c}}, false}, // a's stat could not be read, s names it
		{map[int][]int{self: {r}, s: {c}}, false},         // s's stat could not be read, c names it
		{map[int][]int{self: {r}, r: {c}}, true},
	}
	taken := 0
	snapshot := func() (map[int][]int, bool) {
		taken++
		got := snapshots[min(taken, len(snapshots))-1]
		return got.parents, got.complete
	}
	got := execReaperDescendantsFrom(self, procChildrenFromSnapshots(self, snapshot))
	if want := []int{r, c}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if taken != 4 {
		t.Fatalf("%d snapshots, want 4: two torn ones, a whole one that finds c, a whole one that finds none", taken)
	}
}

// childrenByParent reports a snapshot as torn only when a stat that was read names a parent
// in the listing whose own stat was not.
func TestChildrenByParentReportsATornSnapshot(t *testing.T) {
	stats := func(ppids map[int]int) func(int) (int, bool) {
		return func(pid int) (int, bool) {
			ppid, ok := ppids[pid]
			return ppid, ok
		}
	}
	tests := []struct {
		name     string
		pids     []int
		ppids    map[int]int // absent: the stat could not be read
		want     map[int][]int
		complete bool
	}{
		{"every stat read", []int{1, 2, 3}, map[int]int{1: 0, 2: 1, 3: 1}, map[int][]int{0: {1}, 1: {2, 3}}, true},
		{"a parent's stat missing", []int{2, 3}, map[int]int{3: 2}, map[int][]int{2: {3}}, false},
		{"a parent outside the listing", []int{3}, map[int]int{3: 2}, map[int][]int{2: {3}}, true},
		{"parent zero", []int{3}, map[int]int{3: 0}, map[int][]int{0: {3}}, true},
		{"a child's stat missing", []int{1, 2}, map[int]int{1: 0}, map[int][]int{0: {1}}, true},
		{"a missing stat that no one names", []int{1, 2, 3}, map[int]int{1: 0, 3: 1}, map[int][]int{0: {1}, 1: {3}}, true},
	}
	for _, tt := range tests {
		got, complete := childrenByParent(tt.pids, stats(tt.ppids))
		if complete != tt.complete || !maps.EqualFunc(got, tt.want, slices.Equal[[]int]) {
			t.Errorf("%s: %v complete %v, want %v complete %v", tt.name, got, complete, tt.want, tt.complete)
		}
	}
}

// A pass that reaches the same processes as the one before and lists nothing new is not
// stable when one of its reads failed: that process may have exited before its children
// were read. The walk goes on, and ends at the first stable pass: one whose reads all
// succeeded, that reaches the same processes as the pass before, and that lists nothing new
// (here pass 4).
func TestExecReaperDescendantsKeepWalkingAfterAFailedRead(t *testing.T) {
	const self, r, n = 1, 2, 3
	reads := map[int]int{}
	children := func(pid int) ([]int, bool) {
		reads[pid]++
		switch pid {
		case self:
			if reads[self] <= 2 {
				return []int{r}, true
			}
			return []int{r, n}, true
		case r:
			if reads[r] == 2 {
				return nil, false // r's children could not be read
			}
		}
		return nil, true
	}
	got := execReaperDescendantsFrom(self, children)
	if want := []int{r, n}; !slices.Equal(got, want) {
		t.Fatalf("descendants %v, want %v", got, want)
	}
	if want := map[int]int{self: 4, r: 4, n: 2}; !maps.Equal(reads, want) {
		t.Fatalf("reads %v, want %v: the pass with the failed read is not stable, the pass after the one that lists n is", reads, want)
	}
}

// The reaper keeps none of the call's pipes: a setsid leftover that closed them does not hold
// the call's end for the drain wait, though the reaper stays for it.
func TestExecReaperLeavesTheOutputToTheProgram(t *testing.T) {
	requireSetsid(t)
	marker := markedSleep()
	t.Cleanup(func() {
		if pid := markedSleepPID(marker); pid != 0 {
			killIfMarked(pid, marker)
		}
	})
	extraReader, extraWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer extraReader.Close()
	started := time.Now()
	result := runBashCommand(context.Background(), bashChildRequest{
		file:           "/bin/sh",
		args:           []string{"-c", "setsid sleep " + marker + " >/dev/null 2>&1 </dev/null 3>&- & echo started"},
		cwd:            t.TempDir(),
		environment:    []string{"PATH=/usr/bin:/bin"},
		drainAfterExit: 20 * time.Second,
		extraFiles:     []*os.File{extraWriter},
	})
	_ = extraWriter.Close()
	if elapsed := time.Since(started); result.spawnError != nil || elapsed > 10*time.Second || !result.hasExitCode || result.exitCode != 0 {
		t.Fatalf("result %+v after %v, want exit 0 without the drain wait", result, elapsed)
	}
	waitMarkedSleep(t, marker)
	// fd 3 is closed everywhere once the shell is gone: the staying reaper holds no copy.
	_ = extraReader.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := extraReader.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("reading fd 3's pipe: %v, want EOF", err)
	}
}

// The sleep in its own session outlives the call that ends normally, as a background job
// does, until the run-end sweep or, with kill_process_group "always", the call's end.
func TestSetsidLeftoverIsSweptAtRunEnd(t *testing.T) {
	requireSetsid(t)
	// start runs the call and returns the marked sleep it left, which is started (the call
	// waits for it a little) and stays killed at the test's end either way.
	start := func(t *testing.T, ctx context.Context, sweep bool, killGroup string) string {
		root := t.TempDir()
		bash := bashTestSettings(t, root)
		bash.KillProcessGroup = killGroup
		bash.KillChildrenOnRunEnd = sweep
		marker := markedSleep()
		t.Cleanup(func() {
			if pid := markedSleepPID(marker); pid != 0 {
				killIfMarked(pid, marker)
			}
		})
		runExecWith(ctx, root, execTestSettings(), bash, map[string]any{"lang": "bash", "code": setsidSleep(marker) + " >/dev/null 2>&1 & sleep 0.3"})
		return marker
	}
	t.Run("sweep", func(t *testing.T) {
		ctx, sweep := WithChildGroups(context.Background())
		pid := waitMarkedSleep(t, start(t, ctx, true, "timeout_only"))
		expectAlive(t, pid, "the setsid sleep died before the run ended")
		sweep()
		expectGone(t, pid, "sweep")
	})
	t.Run("sweep off", func(t *testing.T) {
		ctx, sweep := WithChildGroups(context.Background())
		pid := waitMarkedSleep(t, start(t, ctx, false, "timeout_only"))
		sweep()
		expectAlive(t, pid, "kill_children_on_run_end off still stopped the setsid sleep")
	})
	t.Run("kill always", func(t *testing.T) {
		ctx, _ := WithChildGroups(context.Background())
		marker := start(t, ctx, false, "always")
		deadline := time.Now().Add(5 * time.Second)
		for markedSleepPID(marker) != 0 {
			if time.Now().After(deadline) {
				t.Fatal("kill_process_group always left the setsid sleep running")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// Under bwrap the reaper is not used: the sandbox's own PID namespace ends with it.
func TestSetsidChildDiesWithTheCallUnderBwrap(t *testing.T) {
	requireBwrap(t)
	requireSetsid(t)
	marker := markedSleep()
	root := t.TempDir()
	request := setsidRequest(t, marker)
	request.cwd, request.workspace, request.tmp = root, root, t.TempDir()
	request.sandbox = bwrapSandbox()
	request.timeout = time.Second
	done := make(chan bashChildResult, 1)
	go func() { done <- runBashCommand(context.Background(), request) }()
	pid := waitMarkedSleep(t, marker)
	t.Cleanup(func() { killIfMarked(pid, marker) })
	result := <-done
	if result.spawnError != nil || !result.timedOut || result.leftRunning {
		t.Fatalf("result %+v, want a timed out call that left nothing running", result)
	}
	expectGone(t, pid, "bwrap timeout")
}

// When jad ends, the reaper's parent-death signal stops the program and every descendant:
// SIGTERM, and SIGKILL after the call's kill grace for the setsid sleep that ignores it.
func TestExecReaperStopsEverythingWhenJadEnds(t *testing.T) {
	requireSetsid(t)
	command := exec.Command("/bin/true")
	status, err := prepareExecReaper(command, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = status.file.Close()
	_ = status.writer.Close()
	if command.SysProcAttr.Pdeathsig != execReaperParentGone {
		t.Fatalf("Pdeathsig = %v, want %v", command.SysProcAttr.Pdeathsig, execReaperParentGone)
	}
	marker := markedSleep()
	done := make(chan bashChildResult, 1)
	go func() { done <- runBashCommand(context.Background(), setsidRequest(t, marker)) }()
	pid := waitMarkedSleep(t, marker)
	t.Cleanup(func() { killIfMarked(pid, marker) })
	// The sleep's parent is the call's shell, whose parent is the reaper; signalling it
	// stands for jad's end here.
	sleepStat, ok := readProcStat(pid)
	if !ok {
		t.Fatal("cannot read the sleep's stat")
	}
	shellStat, ok := readProcStat(sleepStat.ppid)
	if !ok {
		t.Fatal("cannot read the call's shell's stat")
	}
	reaper := shellStat.ppid
	execReapers.Lock()
	_, known := execReapers.processes[reaper]
	execReapers.Unlock()
	if !known {
		t.Fatalf("process %d above the call's shell is no exec reaper", reaper)
	}
	if err := syscall.Kill(reaper, execReaperParentGone); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.signal != "SIGTERM" {
			t.Fatalf("the call's shell ended with %+v, want SIGTERM", result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not end after the reaper's parent-death signal")
	}
	expectGone(t, pid, "parent death")
}

// The reaper hands the program the call's fds from 3 on, its input and output, and its exit
// code or signal as the program's own.
func TestExecReaperKeepsFilesAndExitStatus(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ended, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer ended.Close()
	result := runBashCommand(context.Background(), bashChildRequest{
		file:        "/bin/sh",
		args:        []string{"-c", `read line; echo "$line" >&4; echo out; echo err >&2; test "$JAD_EXEC_REAPER" = "" || echo leaked; exit 7`},
		cwd:         t.TempDir(),
		environment: []string{"PATH=/usr/bin:/bin"},
		stdin:       "piped\n",
		extraFiles:  []*os.File{ended, writer},
		collector:   newBashOutputCollector(bashStreamLimits{headBytes: 64, tailBytes: 64}, bashStreamLimits{headBytes: 64, tailBytes: 64}, 200, false),
	})
	_ = writer.Close()
	if result.spawnError != nil {
		t.Fatal(result.spawnError)
	}
	got, _ := io.ReadAll(reader)
	if string(got) != "piped\n" {
		t.Fatalf("fd 4 got %q, want the input line", got)
	}
	if !result.hasExitCode || result.exitCode != 7 {
		t.Fatalf("exit %d (has %v), want 7", result.exitCode, result.hasExitCode)
	}
	if stdout := result.output.stdout.text; !strings.Contains(stdout, "out") || strings.Contains(stdout, "leaked") {
		t.Fatalf("stdout %q, want out and no reaper variable", stdout)
	}
	if !strings.Contains(result.output.stderr.text, "err") {
		t.Fatalf("stderr %q", result.output.stderr.text)
	}
	signalled := runBashCommand(context.Background(), bashChildRequest{
		file: "/bin/sh", args: []string{"-c", "kill -TERM $$"}, cwd: t.TempDir(), environment: []string{"PATH=/usr/bin:/bin"},
	})
	if signalled.signal != "SIGTERM" || signalled.hasExitCode {
		t.Fatalf("signal %q (exit %d, has %v), want SIGTERM", signalled.signal, signalled.exitCode, signalled.hasExitCode)
	}
	notExecutable := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := runBashCommand(context.Background(), bashChildRequest{file: notExecutable, cwd: t.TempDir(), environment: []string{"PATH=/usr/bin:/bin"}})
	if !os.IsPermission(refused.spawnError) {
		t.Fatalf("spawnError = %v, want permission denied as a direct start reports it", refused.spawnError)
	}
}

// killIfMarked kills pid if it still runs the marked sleep, so a failed test leaves nothing.
func killIfMarked(pid int, marker string) {
	if markedSleepPID(marker) == pid {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
