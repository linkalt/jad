package checkpoint

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// gitRepository runs git in the fixture's private repository, outside the
// service's own wrapper.
func gitRepository(t *testing.T, staging string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"--git-dir", filepath.Join(staging, GitDirectoryName)}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(output)
}

// objectCounts is `git count-objects -v` as name to value.
func objectCounts(t *testing.T, staging string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, line := range strings.Split(gitRepository(t, staging, "count-objects", "-v"), "\n") {
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		number, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("count-objects line %q: %v", line, err)
		}
		counts[name] = number
	}
	return counts
}

// reachableObjectCount is how many objects the kept checkpoints need.
func reachableObjectCount(t *testing.T, staging string) int {
	t.Helper()
	listed := strings.TrimSpace(gitRepository(t, staging, "rev-list", "--objects", "--all"))
	if listed == "" {
		return 0
	}
	return len(strings.Split(listed, "\n"))
}

// incompressible returns n bytes a pack cannot shrink, so one loose object occupies
// one block whatever the filesystem compresses.
func incompressible(seed int64, n int) string {
	source := rand.New(rand.NewSource(seed))
	data := make([]byte, n)
	_, _ = source.Read(data)
	return string(data)
}

// refusingGCGit returns a git wrapper that logs the subcommand of every call and
// fails a gc.
func refusingGCGit(t *testing.T) (binary, logPath string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	binary = filepath.Join(dir, "git")
	script := "#!/bin/sh\nwhile [ \"$1\" = \"-c\" ]; do shift 2; done\n" +
		"echo \"$1\" >> '" + logPath + "'\n" +
		"if [ \"$1\" = \"gc\" ]; then echo 'gc is not allowed here' >&2; exit 1; fi\n" +
		"exec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binary, logPath
}

// M09: deleting the refs of pruned checkpoints frees nothing. The gc that follows
// the prune is what gives the disk back.
func TestPruningReclaimsTheDiskTheDroppedCheckpointsHeld(t *testing.T) {
	f := newFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxCheckpoints = 1
		s.MaxTotalBytes = 512 * 1024
	})
	f.write(t, "a.txt", "a0\n")
	peak, previous, reclaimed := int64(0), int64(0), int64(-1)
	for turn := int64(1); turn <= 20; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "a.txt", incompressible(turn, 16*1024))
		f.service.Finish(id)
		f.service.reclaiming.Wait()
		measured, err := f.service.git.repositoryBytes(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if measured > peak {
			peak = measured
		}
		if measured < previous {
			// This run's prune was followed by a gc: the repository must hold
			// exactly what the kept record needs, all of it packed.
			counts := objectCounts(t, f.staging)
			reachable := reachableObjectCount(t, f.staging)
			if counts["count"] != 0 || counts["in-pack"] != reachable {
				t.Fatalf("after the gc of run %d the repository holds %d loose and %d packed objects, want none loose and only the %d the kept records need",
					turn, counts["count"], counts["in-pack"], reachable)
			}
			reclaimed = measured
		}
		previous = measured
	}
	if reclaimed < 0 {
		t.Fatal("no prune was followed by a gc in 20 runs")
	}
	if reclaimed >= peak {
		t.Fatalf("the gc left %d bytes, the repository peaked at %d: the reclaim freed nothing", reclaimed, peak)
	}
}

// M09b / CORE-04: a repository over max_total_bytes long before max_checkpoints is
// reached (here loose objects: 200 incompressible 2 KiB files are one 4 KiB block
// each) must not wait for a prune: the capture runs a gc first, drops no record,
// and lets the snapshot through, in the service that measured and in a fresh one
// for the same staging directory (the cached size is shared by staging path).
func TestAnOverBudgetRepositoryBelowMaxCheckpointsRecoversByAGcInTheSameAndAFreshService(t *testing.T) {
	f, logPath := loggedFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxTotalBytes = 1 << 40
	})
	loose := func(seed int64) int64 {
		t.Helper()
		for index := 0; index < 200; index++ {
			f.write(t, fmt.Sprintf("file-%d-%03d.bin", seed, index), incompressible(seed*1000+int64(index), 2048))
		}
		f.service.options.Settings.MaxTotalBytes = 1 << 40
		f.service.Finish(f.begin(t, "turn", seed))
		measured, err := f.service.git.repositoryBytes(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return measured
	}
	// Just under what the loose objects occupy: only a gc, which packs them, fits.
	limit := loose(1) - 1
	f.service.options.Settings.MaxTotalBytes = limit
	if id := f.service.Begin(context.Background(), "turn", 2); id == "" {
		t.Fatalf("the size gate still refuses after the gc it should have run, with %d bytes cached: %+v", f.service.size.bytes, f.service.List())
	}
	if calls := countCalls(t, logPath, "gc"); calls != 1 {
		t.Fatalf("gc ran %d times, want the one that packed the loose objects", calls)
	}
	if records := len(f.service.List()); records != 2 {
		t.Fatalf("%d records, want both kept: a gc alone was enough", records)
	}
	if f.service.size.bytes > limit {
		t.Fatalf("the cached size is %d, over the %d the gc brought it under", f.service.size.bytes, limit)
	}

	options := f.service.options
	options.Settings.MaxTotalBytes = loose(3) - 1
	fresh := NewService(options)
	if id := fresh.Begin(context.Background(), "turn", 4); id == "" {
		t.Fatalf("the size gate still refuses a fresh service, with %d bytes cached: %+v", fresh.size.bytes, fresh.List())
	}
	if calls := countCalls(t, logPath, "gc"); calls != 2 {
		t.Fatalf("gc ran %d times, want one more for the fresh service", calls)
	}
	if records := len(fresh.List()); records != 4 {
		t.Fatalf("%d records, want all 4 kept", records)
	}
}

// A run under max_total_bytes whose prune drops nothing runs no gc, even when
// the repository is over the share of max_total_bytes that makes one worth it
// after a prune: the over-budget recovery is only for a repository over the cap.
func TestNoReclaimWithoutADroppedRecord(t *testing.T) {
	f, logPath := loggedFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.MaxCheckpoints = 20
		s.MaxTotalBytes = 160 * 1024
	})
	f.write(t, "a.txt", "a0\n")
	for turn := int64(1); turn <= 5; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "a.txt", fmt.Sprintf("a%d\n", turn))
		f.service.Finish(id)
	}
	f.service.reclaiming.Wait()
	limit := f.service.options.Settings.MaxTotalBytes
	if share := limit / reclaimSizeDivisor; f.service.size.bytes <= share || f.service.size.bytes > limit {
		t.Fatalf("the repository holds %d bytes, not between the %d that make a gc worth it and max_total_bytes (%d): the test proves nothing", f.service.size.bytes, share, limit)
	}
	if calls := countCalls(t, logPath, "gc"); calls != 0 {
		t.Fatalf("gc ran %d times with all %d records kept, want none", calls, len(f.service.List()))
	}
}

// A gc that fails must not fail the run: the record is complete and the failure is
// logged.
func TestAFailedReclaimDoesNotFailTheRun(t *testing.T) {
	binary, logPath := refusingGCGit(t)
	f := newFixture(t, func(s *sessionfs.CheckpointSettings) {
		s.GitBinary = binary
		s.MaxCheckpoints = 2
		s.MaxTotalBytes = 64 * 1024
	})
	var logged bytes.Buffer
	f.service.logger = slog.New(slog.NewTextHandler(&logged, nil))
	f.write(t, "a.txt", "a0\n")
	for turn := int64(1); turn <= 3; turn++ {
		id := f.begin(t, "turn", turn)
		f.write(t, "a.txt", fmt.Sprintf("a%d\n", turn))
		f.service.Finish(id)
	}
	f.service.reclaiming.Wait()
	if calls := countCalls(t, logPath, "gc"); calls == 0 {
		t.Fatal("no gc was attempted after the prune")
	}
	if !strings.Contains(logged.String(), "cannot reclaim") {
		t.Fatalf("log = %q, want the failed gc", logged.String())
	}
	records := f.service.List()
	if len(records) == 0 || records[0].State != StateComplete {
		t.Fatalf("records = %+v, want the last run recorded as complete", records)
	}
}
