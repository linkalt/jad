package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// installUsageRecordsRead replaces the read-only usage reader's record read for one test. Tests
// that call it must not run in parallel: the seam is a package variable.
func installUsageRecordsRead(t *testing.T, read func(path string, start, end int64, visit func(int64, []byte) error) (int64, error)) {
	t.Helper()
	previous := readUsageRecords
	readUsageRecords = read
	t.Cleanup(func() { readUsageRecords = previous })
}

// profileFilesTree is every file and folder under the profile's transcript folder (transcript,
// backup, staging, usage cache and baseline), with each file's bytes.
func profileFilesTree(t *testing.T, config sessionfs.SessionConfig) map[string]string {
	t.Helper()
	root := filepath.Dir(config.MessagesPath)
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == root {
			return nil
		}
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			tree[relative+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tree[relative] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func readUsage(t *testing.T, config sessionfs.SessionConfig) webui.UsageSummary {
	t.Helper()
	usage, err := readTranscriptUsage(config)
	if err != nil {
		t.Fatalf("readTranscriptUsage: %v", err)
	}
	return usage
}

func writeTranscript(t *testing.T, config sessionfs.SessionConfig, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(config.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.MessagesPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replaceTranscript publishes text as a new transcript file, as a rewrite does: a rename over
// the old one.
func replaceTranscript(t *testing.T, config sessionfs.SessionConfig, text string) {
	t.Helper()
	next := config.MessagesPath + ".next"
	if err := os.WriteFile(next, []byte(text), 0o600); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(next, config.MessagesPath); err != nil {
		t.Error(err)
	}
}

const (
	usageReaderUser       = `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}`
	usageReaderFirst      = `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"r1","status":"completed","usage":{"input_tokens":100,"output_tokens":7,"total_tokens":107,"input_tokens_details":{"cached_tokens":40}},"output":[]}}`
	usageReaderSecond     = `{"type":"response.completed","session_turn":2,"session_step":1,"response":{"id":"r2","status":"completed","usage":{"input_tokens":250,"output_tokens":3,"total_tokens":253},"output":[]}}`
	usageReaderNoMetrics  = `{"type":"response.completed","session_turn":3,"session_step":1,"response":{"id":"r3","status":"completed","output":[]}}`
	usageReaderRealZero   = `{"type":"response.completed","session_turn":4,"session_step":1,"response":{"id":"r4","status":"completed","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0},"output":[]}}`
	usageReaderPartialEnd = `{"type":"response.completed","session_turn":9,"response":{"id":"r9","usage":{"input_tokens":999`
)

func int64Value(value *int64) string {
	if value == nil {
		return "nil"
	}
	return fmt.Sprint(*value)
}

// The reader counts what a store's scan counts: the latest completed response next to the
// cumulative totals, a response without metrics as unknown rather than zero, a real zero as zero,
// and a response repeated within the records it reads once. It agrees cold, from the cache the scan wrote, and after appends.
func TestReadTranscriptUsageCountsWhatTheStoreScanCounts(t *testing.T) {
	f := newUsageTimestampFixture(t)
	config := f.config
	lines := []string{usageReaderUser, usageReaderFirst, usageReaderUser, usageReaderSecond, usageReaderFirst}
	writeTranscript(t, config, strings.Join(lines, "\n")+"\n")
	removeUsageCache(t, config)

	usage := readUsage(t, config)
	if usage.CompletedResponses != 2 || usage.ResponsesWithUsage != 2 || int64Value(usage.InputTokens) != "350" ||
		int64Value(usage.OutputTokens) != "10" || int64Value(usage.TotalTokens) != "360" || int64Value(usage.CachedInputTokens) != "40" {
		t.Fatalf("cumulative usage = %+v (input %s output %s total %s cached %s)", usage, int64Value(usage.InputTokens), int64Value(usage.OutputTokens), int64Value(usage.TotalTokens), int64Value(usage.CachedInputTokens))
	}
	if usage.Current == nil || usage.Current.ResponseID != "r2" || int64Value(usage.Current.InputTokens) != "250" || usage.Current.CachedInputTokens != nil || usage.Current.Turn != 2 {
		t.Fatalf("current = %+v, want r2 with 250 input tokens and no cached count", usage.Current)
	}
	if usageCacheExists(t, config) {
		t.Fatal("the read-only reader wrote the usage cache")
	}

	shared, release, err := f.resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	compare := func(label string) webui.UsageSummary {
		t.Helper()
		read := readUsage(t, config)
		index, err := scanTranscriptIndex(shared, config)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(read, index.usage) {
			t.Fatalf("%s: reader %+v, store scan %+v", label, read, index.usage)
		}
		if again := readUsage(t, config); !reflect.DeepEqual(again, index.usage) {
			t.Fatalf("%s, from the scan's cache: reader %+v, store scan %+v", label, again, index.usage)
		}
		return read
	}
	compare("two responses")

	// A response without metrics is the latest, with unknown tokens; the totals keep their sum.
	appendTranscript(t, config, usageReaderUser+"\n"+usageReaderNoMetrics+"\n")
	usage = compare("a response without metrics")
	if usage.Current == nil || usage.Current.ResponseID != "r3" || usage.Current.InputTokens != nil || usage.CompletedResponses != 3 || usage.ResponsesWithUsage != 2 || int64Value(usage.InputTokens) != "350" {
		t.Fatalf("without metrics: %+v, current %+v", usage, usage.Current)
	}
	// A real zero is zero, not unknown; a repeated response is counted once.
	appendTranscript(t, config, usageReaderUser+"\n"+usageReaderRealZero+"\n"+usageReaderRealZero+"\n")
	usage = compare("a real zero and repeated responses")
	if usage.Current == nil || usage.Current.ResponseID != "r4" || int64Value(usage.Current.InputTokens) != "0" || usage.CompletedResponses != 4 || usage.ResponsesWithUsage != 3 || int64Value(usage.InputTokens) != "350" {
		t.Fatalf("real zero and duplicates: %+v, current %+v", usage, usage.Current)
	}
}

func appendTranscript(t *testing.T, config sessionfs.SessionConfig, text string) {
	t.Helper()
	file, err := os.OpenFile(config.MessagesPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// After a compaction the reader keeps the totals of the removed history from the baseline, with
// or without the cache, and says the history is partial only when neither accounts for it.
func TestReadTranscriptUsageKeepsCompactedTotals(t *testing.T) {
	b := newBaselineSession(t, 4)
	b.scan(t)
	b.compact(t)
	removeUsageCache(t, b.config)

	usage := readUsage(t, b.config)
	wantTotals(t, "from the baseline", usage, 4)
	if usage.HistoryPartial || usage.TurnCount != 4 || usage.Current == nil || usage.Current.ResponseID != "resp-4" || int64Value(usage.Current.InputTokens) != "0" {
		t.Fatalf("from the baseline: %+v, current %+v; want 4 turns, not partial, resp-4 reset to 0", usage, usage.Current)
	}
	if usageCacheExists(t, b.config) {
		t.Fatal("the read-only reader republished the usage cache")
	}
	if scanned := b.scan(t).usage; !reflect.DeepEqual(usage, scanned) {
		t.Fatalf("reader %+v, store scan %+v", usage, scanned)
	}
	if fromCache := readUsage(t, b.config); !reflect.DeepEqual(fromCache, usage) {
		t.Fatalf("from the cache: %+v, want %+v", fromCache, usage)
	}

	// Without cache or baseline, only the kept records count and the backup says history is gone.
	removeUsageCache(t, b.config)
	if err := os.Remove(sessionfs.UsageBaselinePath(b.config.UsageCachePath)); err != nil {
		t.Fatal(err)
	}
	usage = readUsage(t, b.config)
	if !usage.HistoryPartial || usage.CompletedResponses >= 4 {
		t.Fatalf("without cache or baseline: %+v; want only the kept records and partial history", usage)
	}
	if scanned := b.scan(t).usage; !reflect.DeepEqual(usage, scanned) {
		t.Fatalf("without cache or baseline: reader %+v, store scan %+v", usage, scanned)
	}
}

// A missing transcript has no usage, and reading it creates nothing; a later transcript is read.
func TestReadTranscriptUsageOfAMissingTranscript(t *testing.T) {
	f := newUsageTimestampFixture(t)
	config := f.config
	if err := os.RemoveAll(filepath.Dir(config.MessagesPath)); err != nil {
		t.Fatal(err)
	}
	usage := readUsage(t, config)
	if !reflect.DeepEqual(usage, webui.UsageSummary{}) {
		t.Fatalf("missing transcript: %+v, want no usage", usage)
	}
	if _, err := os.Stat(filepath.Dir(config.MessagesPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading a missing transcript created its folder: %v", err)
	}
	tokens, err := profileMessenger{resolver: f.resolver}.ProfileInfo(context.Background(), "session-1\x00dev/coder", "session-1", "dev/coder")
	if err != nil || tokens != nil {
		t.Fatalf("ProfileInfo of a missing transcript: %v, %v; want nil", tokens, err)
	}
	if _, err := os.Stat(filepath.Dir(config.MessagesPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ProfileInfo of a missing transcript created its folder: %v", err)
	}
	writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n")
	if usage := readUsage(t, config); usage.Current == nil || usage.Current.ResponseID != "r1" {
		t.Fatalf("new transcript: %+v", usage)
	}
}

// Reading the usage, directly or through ProfileInfo, leaves an incomplete last record, the
// staging folder (even orphaned partial caches a store open removes), the cache and the baseline
// exactly as they were, and does not count the incomplete record.
func TestReadTranscriptUsageChangesNoFile(t *testing.T) {
	f := newUsageTimestampFixture(t)
	config := f.config
	writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n"+usageReaderPartialEnd)
	removeUsageCache(t, config)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(config.StagingDir, "dead-turn")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	owner, _ := json.Marshal(map[string]any{"hostname": hostname, "pid": 1 << 30})
	for name, content := range map[string]string{"responses.partial": "content", "responses.partial.owner": string(owner)} {
		if err := os.WriteFile(filepath.Join(orphan, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := profileFilesTree(t, config)

	usage := readUsage(t, config)
	if usage.CompletedResponses != 1 || usage.Current == nil || usage.Current.ResponseID != "r1" {
		t.Fatalf("usage = %+v; want only the complete response r1", usage)
	}
	tokens, err := profileMessenger{resolver: f.resolver}.ProfileInfo(context.Background(), "session-1\x00dev/coder", "session-1", "dev/coder")
	if err != nil || tokens == nil || *tokens != 100 {
		t.Fatalf("ProfileInfo = %s, %v; want 100", int64Value(tokens), err)
	}
	if after := profileFilesTree(t, config); !reflect.DeepEqual(after, before) {
		t.Fatalf("reading the usage changed the profile files:\nbefore %q\nafter  %q", before, after)
	}

	// The fixture is one a store open changes: it repairs the tail and removes the orphan.
	_, release, err := f.resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if after := profileFilesTree(t, config); reflect.DeepEqual(after, before) {
		t.Fatal("control: opening the store left the fixture unchanged, so the test proves nothing")
	}
}

// Records a writer appends after the read began, complete or not, wait for the next read; a
// record that was incomplete when the read began is not counted even if it completes during it.
func TestReadTranscriptUsageStopsAtTheObservedSize(t *testing.T) {
	f := newUsageTimestampFixture(t)
	config := f.config
	writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n"+usageReaderUser+"\n"+usageReaderSecond[:40])
	removeUsageCache(t, config)
	installUsageRecordsRead(t, func(path string, start, end int64, visit func(int64, []byte) error) (int64, error) {
		appendTranscript(t, config, usageReaderSecond[40:]+"\n"+usageReaderUser+"\n"+usageReaderRealZero+"\n")
		return transcript.ReadCompleteRecordsFile(path, start, end, visit)
	})
	usage := readUsage(t, config)
	if usage.CompletedResponses != 1 || usage.Current == nil || usage.Current.ResponseID != "r1" {
		t.Fatalf("usage = %+v; want only r1, complete when the read began", usage)
	}
	installUsageRecordsRead(t, transcript.ReadCompleteRecordsFile)
	if usage := readUsage(t, config); usage.CompletedResponses != 3 || usage.Current == nil || usage.Current.ResponseID != "r4" {
		t.Fatalf("next read: %+v; want r1, r2 and r4", usage)
	}
}

// A read that races one replacement of the transcript is repeated on the new file; one that
// races a replacement every time reports the change instead of mixing two files.
func TestReadTranscriptUsageRetriesAReplacementOnce(t *testing.T) {
	f := newUsageTimestampFixture(t)
	config := f.config
	old := usageReaderUser + "\n" + usageReaderFirst + "\n"
	replacement := usageReaderUser + "\n" + usageReaderSecond + "\n" + usageReaderUser + "\n" + usageReaderRealZero + "\n"
	writeTranscript(t, config, old)
	removeUsageCache(t, config)

	calls := 0
	installUsageRecordsRead(t, func(path string, start, end int64, visit func(int64, []byte) error) (int64, error) {
		calls++
		if calls == 1 {
			replaceTranscript(t, config, replacement)
		}
		return transcript.ReadCompleteRecordsFile(path, start, end, visit)
	})
	usage := readUsage(t, config)
	if calls != 2 || usage.CompletedResponses != 2 || usage.Current == nil || usage.Current.ResponseID != "r4" || int64Value(usage.InputTokens) != "250" {
		t.Fatalf("after one replacement (%d reads): %+v; want the replacement's r2 and r4 only", calls, usage)
	}

	calls = 0
	installUsageRecordsRead(t, func(path string, start, end int64, visit func(int64, []byte) error) (int64, error) {
		calls++
		replaceTranscript(t, config, fmt.Sprintf("%s\n%s\n", usageReaderUser, usageReaderFirst))
		return transcript.ReadCompleteRecordsFile(path, start, end, visit)
	})
	if usage, err := readTranscriptUsage(config); !errors.Is(err, transcript.ErrTranscriptChanged) || calls != 2 {
		t.Fatalf("replaced on every read (%d reads): %+v, %v; want ErrTranscriptChanged", calls, usage, err)
	}
	if usageCacheExists(t, config) {
		t.Fatal("the read-only reader wrote the usage cache")
	}
}

// A complete record that is not a JSON object is a corrupt transcript, not a change.
func TestReadTranscriptUsageReportsACorruptRecord(t *testing.T) {
	f := newUsageTimestampFixture(t)
	writeTranscript(t, f.config, usageReaderUser+"\nnot json\n")
	removeUsageCache(t, f.config)
	_, err := readTranscriptUsage(f.config)
	if err == nil || errors.Is(err, transcript.ErrTranscriptChanged) || !strings.Contains(err.Error(), "is not a JSON object") {
		t.Fatalf("corrupt record: %v", err)
	}
}

// Readers that run while a store appends turns and compacts never fail on a change they cannot
// retry and never see fewer responses than the session started with. Run with -race.
func TestReadTranscriptUsageDuringCompactionsAndMessages(t *testing.T) {
	b := newBaselineSession(t, 3)
	b.scan(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	failures := make(chan string, 64)
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				usage, err := readTranscriptUsage(b.config)
				if errors.Is(err, transcript.ErrTranscriptChanged) {
					continue
				}
				if err != nil {
					failures <- err.Error()
					return
				}
				if usage.CompletedResponses < 3 {
					failures <- fmt.Sprintf("a reader saw %d completed responses, fewer than the session started with", usage.CompletedResponses)
					return
				}
			}
		}()
	}
	total := int64(3)
	for round := 0; round < 25; round++ {
		b.appendRaw(t, baselineTurns(int(total)+1, 1))
		total++
		b.compact(t)
	}
	close(stop)
	wg.Wait()
	close(failures)
	for failure := range failures {
		t.Error(failure)
	}
	wantTotals(t, "after the rounds", readUsage(t, b.config), total)
}
