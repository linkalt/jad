package native

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
)

// newResultHost opens a host with the fake driver, its config changed by mutate.
func newResultHost(t *testing.T, mutate func(*asyncmgr.Config)) *AsyncHost {
	t.Helper()
	cfg := shortWaitConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	if err := host.Manager().AddDriver(&asyncFakeDriver{host: host}); err != nil {
		t.Fatal(err)
	}
	return host
}

// ageFile sets the modification time of path to age ago.
func ageFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A new result evicts the oldest result files of every results folder until it fits the cap, a
// result larger than the cap alone is not saved, and 0 turns the cap off.
func TestResultMaxTotalBytesEvictsTheOldestResultsAcrossFolders(t *testing.T) {
	host := newResultHost(t, func(c *asyncmgr.Config) { c.ResultMaxTotalBytes = 100 })
	text := strings.Repeat("x", 40)
	oldest, oldestErr := host.saveResult("exec", "a", text)
	middle, middleErr := host.saveResult("subagent", "b", text)
	if oldest == "" || middle == "" || oldestErr != "" || middleErr != "" {
		t.Fatalf("saves = %q %q, %q %q", oldest, middle, oldestErr, middleErr)
	}
	ageFile(t, oldest, 2*time.Hour)
	ageFile(t, middle, time.Hour)
	newest, refError := host.saveResult("profile_message", "c", text)
	if newest == "" || refError != "" {
		t.Fatalf("third save = %q, %q", newest, refError)
	}
	if fileExists(oldest) || !fileExists(middle) || !fileExists(newest) {
		t.Fatalf("after the third save: oldest %v, middle %v, newest %v; want only the oldest evicted", fileExists(oldest), fileExists(middle), fileExists(newest))
	}

	path, refError := host.saveResult("exec", "big", strings.Repeat("y", 101))
	if path != "" || refError != refErrorCapExceeded {
		t.Fatalf("oversized save = %q, %q; want none, %s", path, refError, refErrorCapExceeded)
	}
	if left, _ := filepath.Glob(filepath.Join(host.dir, "exec", "big*")); len(left) != 0 {
		t.Fatalf("an oversized result left %v", left)
	}
	if !fileExists(middle) || !fileExists(newest) {
		t.Fatal("an oversized result evicted the others")
	}

	uncapped := newResultHost(t, func(c *asyncmgr.Config) { c.ResultMaxTotalBytes = 0 })
	first, _ := uncapped.saveResult("exec", "a", strings.Repeat("z", 1000))
	second, refError := uncapped.saveResult("exec", "b", strings.Repeat("z", 1000))
	if second == "" || refError != "" || !fileExists(first) {
		t.Fatalf("without a cap: %q, %q, first kept %v", second, refError, fileExists(first))
	}
}

// A streamed answer (a remote's result route) stops at the cap: the fill is refused as soon as it
// would pass it, nothing beyond it is written, the temp file goes, and ref_error says why.
func TestStreamedResultStopsAtTheCap(t *testing.T) {
	host := newResultHost(t, func(c *asyncmgr.Config) { c.ResultMaxTotalBytes = 4096 })
	var accepted, offered int64
	fetch := func(w io.Writer) (int64, error) {
		chunk := []byte(strings.Repeat("r", 1024))
		for range 1024 { // 1 MiB on offer
			offered += int64(len(chunk))
			n, err := w.Write(chunk)
			accepted += int64(n)
			if err != nil {
				return accepted, err
			}
		}
		return accepted, nil
	}
	var result asyncmgr.Result
	host.saveFinal("remote_subagent", "rs_big", ProfileMessageOutcome{Text: "head", Cut: true, Full: &FullAnswer{Fetch: fetch}}, &result)
	if result.Ref != "" || result.RefError != refErrorCapExceeded {
		t.Fatalf("result = %+v; want no ref, ref_error %s", result, refErrorCapExceeded)
	}
	if accepted > 4096 || offered > 5*1024 {
		t.Fatalf("accepted %d and offered %d bytes; want the stream stopped at the cap", accepted, offered)
	}
	if left, _ := filepath.Glob(filepath.Join(host.dir, "remote_subagent", "*")); len(left) != 0 {
		t.Fatalf("files left behind: %v", left)
	}
}

// A result file that is gone (removed or evicted) shows ref_error: result_file_missing in status
// (one id and several) and wait, while the handle keeps its state and text.
func TestMissingResultFileShowsRefErrorInStatusAndWait(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	m := host.Manager()
	for _, id := range []string{"gone", "kept"} {
		if err := m.Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake", Label: "job " + id}); err != nil {
			t.Fatal(err)
		}
		ref, refError := host.saveResult("exec", id, "full "+id)
		if ref == "" || refError != "" {
			t.Fatalf("save %s = %q, %q", id, ref, refError)
		}
		if _, err := m.Complete(id, asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "out-" + id, Ref: ref}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(host.resultPath("exec", "gone")); err != nil {
		t.Fatal(err)
	}
	wait := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": 0})
	single := callAsyncV2(t, tool, "s1", map[string]any{"action": "status", "ids": []any{"gone"}})
	many := callAsyncV2(t, tool, "s1", map[string]any{"action": "status", "ids": []any{"gone", "kept"}})
	for name, out := range map[string]string{"wait": wait, "status": single, "status many": many} {
		if !strings.Contains(out, "== gone done\nref_error: result_file_missing\nout-gone") {
			t.Errorf("%s lacks the missing file's ref_error:\n%s", name, out)
		}
		if strings.Contains(out, "== kept done\nref_error") {
			t.Errorf("%s gives a ref_error to a file that is there:\n%s", name, out)
		}
	}
	if entry, err := m.Status("s1", "gone"); err != nil || entry.State != asyncmgr.StateDone || !entry.OK || entry.RefError != "" {
		t.Fatalf("manager entry = %+v, %v; want done and ok, the record unchanged", entry, err)
	}
}

// A record the manager removes (keep_finished, a session delete) takes its result file with it.
func TestRetiredRecordsTakeTheirResultFiles(t *testing.T) {
	host := newResultHost(t, func(c *asyncmgr.Config) { c.KeepFinished = 1 })
	m := host.Manager()
	refs := map[string]string{}
	for _, item := range []struct{ owner, id string }{{"s1:a", "first"}, {"s1:a", "second"}, {"s2:a", "third"}} {
		if err := m.Register(asyncmgr.Registration{ID: item.id, Owner: item.owner, Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
		ref, _ := host.saveResult("exec", item.id, "full "+item.id)
		refs[item.id] = ref
		if _, err := m.Complete(item.id, asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: item.id, Ref: ref}); err != nil {
			t.Fatal(err)
		}
		m.MarkRead(item.owner, item.id)
	}
	m.Prune()
	// keep_finished 1: the two older read records were pruned with their files.
	if fileExists(refs["first"]) || fileExists(refs["second"]) || !fileExists(refs["third"]) {
		t.Fatalf("after the prune: first %v, second %v, third %v; want only third", fileExists(refs["first"]), fileExists(refs["second"]), fileExists(refs["third"]))
	}
	m.DeleteOwnersWithPrefix("s2:", "session_deleted")
	if fileExists(refs["third"]) {
		t.Fatal("a session delete left its handle's result file")
	}
}

// removeResultFiles removes only a regular .txt file directly inside a results folder of the
// async folder: never one outside it, deeper, of another name, through a symbolic link, or relative.
func TestRemoveResultFilesKeepsWhatIsNotAResultFile(t *testing.T) {
	host := newResultHost(t, nil)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	results := filepath.Join(host.dir, "exec")
	deeper := filepath.Join(results, "nested", "deep.txt")
	record := filepath.Join(results, "rec.json")
	linked := filepath.Join(results, "link.txt")
	linkedDir := filepath.Join(host.dir, "linked")
	target := filepath.Join(t.TempDir(), "dir")
	for _, path := range []string{outside, deeper, record, filepath.Join(target, "x.txt")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linkedDir); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(mustGetwd(t), outside)
	if err != nil {
		t.Fatal(err)
	}
	host.removeResultFiles([]string{
		outside, deeper, record, linked, filepath.Join(linkedDir, "x.txt"), relative,
		filepath.Join(results, "..", "..", filepath.Base(filepath.Dir(outside)), "outside.txt"),
		host.dir, results, "",
	})
	for _, path := range []string{outside, deeper, record, linked, filepath.Join(target, "x.txt"), host.dir, results} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
	real, _ := host.saveResult("exec", "real", "text")
	host.removeResultFiles([]string{real})
	if fileExists(real) {
		t.Fatal("a real result file was not removed")
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

// The age sweep removes an old orphan result file but keeps an old one a retained record names.
func TestSweepResultsKeepsTheFilesOfRetainedRecords(t *testing.T) {
	host := newResultHost(t, func(c *asyncmgr.Config) { c.RetentionDays, c.UnreadTTLDays = 1, 1 })
	m := host.Manager()
	if err := m.Register(asyncmgr.Registration{ID: "kept", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	kept, _ := host.saveResult("exec", "kept", "kept")
	if _, err := m.Complete("kept", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "kept", Ref: kept}); err != nil {
		t.Fatal(err)
	}
	orphan, _ := host.saveResult("exec", "orphan", "orphan")
	ageFile(t, kept, 3*24*time.Hour)
	ageFile(t, orphan, 3*24*time.Hour)
	host.mu.Lock()
	delete(host.shellSwept, "exec")
	host.mu.Unlock()
	host.sweepResults("exec")
	if fileExists(orphan) || !fileExists(kept) {
		t.Fatalf("after the sweep: orphan %v, kept %v; want only the retained record's file", fileExists(orphan), fileExists(kept))
	}
}
