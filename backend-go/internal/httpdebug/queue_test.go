package httpdebug

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// stalledLogger returns a logger whose writer goroutine blocks inside its first write
// until release is called, and the buffer its warnings go to.
func stalledLogger(t *testing.T) (logger *fileLogger, output *lockedBuffer, release func()) {
	t.Helper()
	output = &lockedBuffer{}
	logger = newFileLogger(t.TempDir(), 0, slog.New(slog.NewTextHandler(output, nil)))
	logger.initializeOnce.Do(func() {})
	started := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	logger.writeFile = func(name string, data []byte, perm os.FileMode) error {
		once.Do(func() { close(started) })
		<-unblock
		return os.WriteFile(name, data, perm)
	}
	logger.enqueue("request0", map[string]any{"id": 0})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the writer goroutine never started")
	}
	var released sync.Once
	release = func() { released.Do(func() { close(unblock) }) }
	t.Cleanup(release)
	return logger, output, release
}

// waitForLog polls until the buffer holds text: the drain warning is written by the writer
// goroutine after its last record, which pending.Wait does not cover.
func waitForLog(t *testing.T, output *lockedBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(output.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("log never contained %q:\n%s", text, output.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStalledWriterKeepsTheQueueAtItsCapAndCountsTheDrops(t *testing.T) {
	logger, output, release := stalledLogger(t)
	const extra = 5
	for i := 1; i <= defaultMaxQueuedWrites+extra; i++ {
		logger.enqueue("request"+strconv.Itoa(i), map[string]any{"id": i})
	}
	logger.mu.Lock()
	queued, dropped := len(logger.queue), logger.dropped
	logger.mu.Unlock()
	if queued != defaultMaxQueuedWrites || dropped != extra {
		t.Fatalf("queue = %d, dropped = %d; want %d and %d", queued, dropped, defaultMaxQueuedWrites, extra)
	}
	if got := strings.Count(output.String(), "write queue is full"); got != 1 {
		t.Fatalf("overflow warnings = %d, want one for the whole episode:\n%s", got, output.String())
	}
	if strings.Contains(output.String(), "were dropped") {
		t.Fatalf("the drop count was logged before the queue drained:\n%s", output.String())
	}

	release()
	logger.pending.Wait()
	waitForLog(t, output, "dropped="+strconv.Itoa(extra))
	logger.mu.Lock()
	reset := logger.dropped == 0 && !logger.overflowed
	logger.mu.Unlock()
	if !reset {
		t.Fatal("a drained queue must reset the episode")
	}
	// records beyond the cap were not written; the queued ones were
	if _, err := os.Stat(logger.directory + "/request" + strconv.Itoa(defaultMaxQueuedWrites+1)); err == nil {
		t.Error("a record that was dropped must not be written")
	}
	if _, err := os.Stat(logger.directory + "/request" + strconv.Itoa(defaultMaxQueuedWrites)); err != nil {
		t.Errorf("the last queued record must be written: %v", err)
	}
}

func TestEachOverflowEpisodeWarnsOnceAndADrainStartsANewEpisode(t *testing.T) {
	logger, output, release := stalledLogger(t)
	logger.mu.Lock()
	logger.maxQueued = 2
	logger.mu.Unlock()
	for i := 1; i <= 6; i++ {
		logger.enqueue("request"+strconv.Itoa(i), map[string]any{"id": i})
	}
	release()
	logger.pending.Wait()
	waitForLog(t, output, "dropped=4")

	// the writer goroutine has left its loop: stall the next one and overflow again
	started := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	logger.writeFile = func(name string, data []byte, perm os.FileMode) error {
		once.Do(func() { close(started) })
		<-unblock
		return os.WriteFile(name, data, perm)
	}
	logger.enqueue("request7", map[string]any{"id": 7})
	<-started
	for i := 8; i <= 12; i++ {
		logger.enqueue("request"+strconv.Itoa(i), map[string]any{"id": i})
	}
	close(unblock)
	logger.pending.Wait()
	waitForLog(t, output, "dropped=3")
	if got := strings.Count(output.String(), "write queue is full"); got != 2 {
		t.Fatalf("overflow warnings = %d, want one per episode (2):\n%s", got, output.String())
	}
}
