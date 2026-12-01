package httpdebug

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pruneTransport logs bodies both ways through next, with the given total cap.
func pruneTransport(directory string, maxTotal int64, next http.RoundTripper) *Transport {
	return NewTransport(directory, Settings{
		Enabled:             true,
		IncludeRequestBody:  true,
		IncludeResponseBody: true,
		MaxBodyBytes:        1 << 20,
		MaxTotalBytes:       maxTotal,
	}, next).(*Transport)
}

// fixedResponses answers every request with a body of size bytes.
func fixedResponses(size int) roundTripperFunc {
	return func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{},
			Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("r"), size))),
			Request:    request,
		}, nil
	}
}

func newPruneRequest(t *testing.T, size int) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, "http://provider.test/v1/responses", strings.NewReader(strings.Repeat("q", size)))
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// roundTripAndDrain performs one request and reads and closes its whole response.
func roundTripAndDrain(t *testing.T, transport *Transport, requestSize int) {
	t.Helper()
	response, err := transport.RoundTrip(newPruneRequest(t, requestSize))
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Error(err)
	}
	_ = response.Body.Close()
}

// debugFiles lists the request/response files in directory with their sizes.
func debugFiles(t *testing.T, directory string) (sizes map[string]int64, total int64) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	sizes = map[string]int64{}
	for _, entry := range entries {
		if !debugAnyFilePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		sizes[entry.Name()] = info.Size()
		total += info.Size()
	}
	return sizes, total
}

func debugFileIDs(sizes map[string]int64) map[int64]bool {
	ids := map[int64]bool{}
	for name := range sizes {
		match := debugAnyFilePattern.FindStringSubmatch(name)
		id, _ := strconv.ParseInt(match[1], 10, 64)
		ids[id] = true
	}
	return ids
}

func TestTransportPrunesContinuouslyWhileOneTransportKeepsLogging(t *testing.T) {
	directory := t.TempDir()
	foreign := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(foreign, make([]byte, 5000), 0o600); err != nil {
		t.Fatal(err)
	}
	const maxTotal = 3000
	const requests = 60
	transport := pruneTransport(directory, maxTotal, fixedResponses(100))
	for i := 0; i < requests; i++ {
		roundTripAndDrain(t, transport, 100)
	}
	transport.logger.pending.Wait()

	sizes, total := debugFiles(t, directory)
	if total > maxTotal {
		t.Fatalf("debug files hold %d bytes, want <= %d (%v)", total, maxTotal, sizes)
	}
	if _, ok := sizes["response"+strconv.Itoa(requests)]; !ok {
		t.Errorf("newest response record was pruned: %v", sizes)
	}
	if _, ok := sizes["request1"]; ok {
		t.Errorf("oldest request record is still there: %v", sizes)
	}
	// the oldest ids go first: every id after the oldest survivor is still present
	ids := debugFileIDs(sizes)
	oldest := int64(requests)
	for id := range ids {
		if id < oldest {
			oldest = id
		}
	}
	for id := oldest + 1; id <= requests; id++ {
		if !ids[id] {
			t.Errorf("id %d was pruned although the older id %d was kept (%v)", id, oldest, sizes)
		}
	}
	if info, err := os.Stat(foreign); err != nil || info.Size() != 5000 {
		t.Errorf("foreign file was touched: %v, %v", info, err)
	}
}

func TestTransportKeepsAnOpenBodyFileAndPrunesItOnceClosed(t *testing.T) {
	directory := t.TempDir()
	const maxTotal = 500
	pipeReader, pipeWriter := io.Pipe()
	var calls atomic.Int64
	next := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: pipeReader, Request: request}, nil
		}
		return fixedResponses(100)(request)
	})
	transport := pruneTransport(directory, maxTotal, next)

	// a stream that alone is above the cap and is still open
	response, err := transport.RoundTrip(newPruneRequest(t, 10))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = pipeWriter.Write(bytes.Repeat([]byte("s"), 600)) }()
	if _, err := io.ReadFull(response.Body, make([]byte, 600)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		roundTripAndDrain(t, transport, 100)
	}
	transport.logger.pending.Wait()

	sizes, _ := debugFiles(t, directory)
	if sizes["response1.body"] != 600 {
		t.Fatalf("the open body file was pruned or cut: %v", sizes)
	}
	if len(sizes) != 1 {
		t.Errorf("finished files should have been pruned around the open one: %v", sizes)
	}
	// only the open file is left: nothing removable, so no scan is due on its account
	if transport.logger.shouldPrune() {
		t.Error("a scan is due although only the open body file is over the cap")
	}

	_ = pipeWriter.Close()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	_ = response.Body.Close() // a second close must not release the file twice
	transport.logger.pending.Wait()

	if _, total := debugFiles(t, directory); total > maxTotal {
		t.Fatalf("after the close the files hold %d bytes, want <= %d", total, maxTotal)
	}
	transport.logger.mu.Lock()
	active := len(transport.logger.activeFiles)
	transport.logger.mu.Unlock()
	if active != 0 {
		t.Errorf("active body files = %d after close, want 0", active)
	}
}

func TestTransportRescansPeriodicallyForFilesOfOtherWriters(t *testing.T) {
	directory := t.TempDir()
	// the cap is far above what this logger writes itself, so only a rescan can see the siblings
	const maxTotal = 5000
	transport := pruneTransport(directory, maxTotal, fixedResponses(10))
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	transport.logger.now = func() time.Time { return time.Unix(0, clock.Load()) }

	roundTripAndDrain(t, transport, 10)
	transport.logger.pending.Wait()

	// a sibling process adds old files that no write of this logger accounts for
	old := time.Now().Add(-time.Hour)
	for _, name := range []string{"request900", "response900.body"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, make([]byte, 4000), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	roundTripAndDrain(t, transport, 10)
	transport.logger.pending.Wait()
	if sizes, _ := debugFiles(t, directory); sizes["request900"] == 0 {
		t.Fatal("the sibling file was pruned before the rescan interval passed")
	}

	clock.Add(int64(transport.logger.pruneInterval + time.Second))
	roundTripAndDrain(t, transport, 10)
	transport.logger.pending.Wait()
	sizes, total := debugFiles(t, directory)
	if total > maxTotal {
		t.Fatalf("after the rescan the files hold %d bytes, want <= %d (%v)", total, maxTotal, sizes)
	}
	if _, ok := sizes["request900"]; ok {
		t.Errorf("the old sibling file survived the rescan: %v", sizes)
	}
}

func TestPrunesEqualModTimesByAscendingNumericId(t *testing.T) {
	directory := t.TempDir()
	stamp := time.Now().Add(-time.Hour)
	for _, name := range []string{"request2", "request10", "response10.body", "request11", "response11"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	newFileLogger(directory, 300, slog.New(slog.NewTextHandler(io.Discard, nil))).reserve()

	sizes, _ := debugFiles(t, directory)
	for name, want := range map[string]bool{"request2": false, "request10": false, "response10.body": true, "request11": true, "response11": true} {
		if _, ok := sizes[name]; ok != want {
			t.Errorf("%s kept=%v, want %v (id 2 must go before id 10, then request before response)", name, ok, want)
		}
	}
}

func TestTransportPrunesConcurrentRequestsWithinTheCap(t *testing.T) {
	directory := t.TempDir()
	const maxTotal = 4000
	transport := pruneTransport(directory, maxTotal, fixedResponses(150))
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				roundTripAndDrain(t, transport, 150)
			}
		}()
	}
	wg.Wait()
	transport.logger.pending.Wait()

	sizes, total := debugFiles(t, directory)
	if total > maxTotal {
		t.Fatalf("debug files hold %d bytes, want <= %d (%d files)", total, maxTotal, len(sizes))
	}
	if len(sizes) == 0 {
		t.Fatal("everything was pruned")
	}
	transport.logger.mu.Lock()
	active := len(transport.logger.activeFiles)
	transport.logger.mu.Unlock()
	if active != 0 {
		t.Errorf("active body files = %d, want 0", active)
	}
}

func TestTransportNeverPrunesWhenTheCapIsZero(t *testing.T) {
	directory := t.TempDir()
	transport := pruneTransport(directory, 0, fixedResponses(100))
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	transport.logger.now = func() time.Time { return time.Unix(0, clock.Load()) }
	for i := 0; i < 20; i++ {
		if i == 10 {
			// even a due periodic rescan must leave everything alone
			clock.Add(int64(transport.logger.pruneInterval + time.Second))
		}
		roundTripAndDrain(t, transport, 100)
	}
	transport.logger.pending.Wait()
	if sizes, _ := debugFiles(t, directory); len(sizes) != 20*4 {
		t.Fatalf("files = %d, want %d", len(sizes), 20*4)
	}
	if transport.logger.shouldPrune() {
		t.Error("a zero cap must never schedule a scan")
	}
}

func TestPruneCountsAFileAnotherWriterAlreadyRemovedAsGone(t *testing.T) {
	directory := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for index, name := range []string{"request1", "request2", "request3"} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, make([]byte, 100), 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := base.Add(time.Duration(index) * time.Minute)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	// a sibling process removes the oldest file between the listing and the prune
	if err := os.Remove(filepath.Join(directory, "request1")); err != nil {
		t.Fatal(err)
	}
	var output lockedBuffer
	logger := newFileLogger(directory, 150, slog.New(slog.NewTextHandler(&output, nil)))
	logger.prune(entries)

	sizes, _ := debugFiles(t, directory)
	if _, ok := sizes["request3"]; !ok || len(sizes) != 1 {
		t.Errorf("files after prune = %v, want only request3 (request1 was already gone and counted as freed)", sizes)
	}
	if output.String() != "" {
		t.Errorf("an already removed file was reported:\n%s", output.String())
	}
	if logger.trackedBytes != 100 || logger.unprunableBytes != 0 {
		t.Errorf("tracked=%d unprunable=%d, want 100 and 0", logger.trackedBytes, logger.unprunableBytes)
	}
}
