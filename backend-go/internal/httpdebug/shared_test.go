package httpdebug

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// labelledResponses answers each request with a body naming the request path.
func labelledResponses() roundTripperFunc {
	return func(request *http.Request) (*http.Response, error) {
		body := "resp" + request.URL.Path
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    request,
		}, nil
	}
}

// Transports on one directory (a primary and its fallbacks, a runner per fingerprint) must
// not reuse ids: each record and body file keeps its own request.
func TestTransportsOnOneDirectoryShareOneLoggerAndKeepDistinctRecords(t *testing.T) {
	directory := t.TempDir()
	first := pruneTransport(directory, 0, labelledResponses())
	second := pruneTransport(filepath.Join(directory, "."), 0, labelledResponses())
	if first.logger != second.logger {
		t.Fatal("transports on one directory must share a logger")
	}
	const workers, perWorker = 8, 5
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		transport := first
		if worker%2 == 1 {
			transport = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				label := "/w" + strconv.Itoa(worker) + "r" + strconv.Itoa(i)
				request, err := http.NewRequest(http.MethodPost, "http://provider.test"+label, strings.NewReader("req"+label))
				if err != nil {
					t.Error(err)
					return
				}
				response, err := transport.RoundTrip(request)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
		}()
	}
	wg.Wait()
	first.logger.pending.Wait()

	seen := map[string]bool{}
	for id := 1; id <= workers*perWorker; id++ {
		name := strconv.Itoa(id)
		path := strings.TrimPrefix(readRecord(t, directory, "request"+name)["url"].(string), "http://provider.test")
		if seen[path] {
			t.Fatalf("request %s repeats %s: an id was reused", name, path)
		}
		seen[path] = true
		if got := readRaw(t, directory, "request"+name+".body"); got != "req"+path {
			t.Errorf("request%s.body = %q, want %q", name, got, "req"+path)
		}
		if got := readRaw(t, directory, "response"+name+".body"); got != "resp"+path {
			t.Errorf("response%s.body = %q, want %q", name, got, "resp"+path)
		}
	}
}

// A transport must not prune the body file that another transport on the directory is
// still writing.
func TestPruneByOneTransportKeepsTheOpenBodyOfAnother(t *testing.T) {
	directory := t.TempDir()
	const maxTotal = 500
	pipeReader, pipeWriter := io.Pipe()
	streaming := pruneTransport(directory, maxTotal, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: pipeReader, Request: request}, nil
	}))
	pruning := pruneTransport(directory, maxTotal, fixedResponses(100))

	response, err := streaming.RoundTrip(newPruneRequest(t, 10))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = pipeWriter.Write([]byte(strings.Repeat("s", 600))) }()
	if _, err := io.ReadFull(response.Body, make([]byte, 600)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		roundTripAndDrain(t, pruning, 100)
	}
	pruning.logger.pending.Wait()

	sizes, _ := debugFiles(t, directory)
	if sizes["response1.body"] != 600 {
		t.Fatalf("the other transport's open body file was pruned or cut: %v", sizes)
	}
	_ = pipeWriter.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	pruning.logger.pending.Wait()
}

// The latest cap given for a directory applies to the shared logger.
func TestSharedLoggerTakesTheLatestTotalCap(t *testing.T) {
	directory := t.TempDir()
	first := pruneTransport(directory, 0, fixedResponses(10))
	if first.logger.limit() != 0 {
		t.Fatalf("cap = %d, want 0", first.logger.limit())
	}
	second := pruneTransport(directory, 1234, fixedResponses(10))
	if first.logger != second.logger || first.logger.limit() != 1234 {
		t.Fatalf("shared=%v cap=%d, want one logger with cap 1234", first.logger == second.logger, first.logger.limit())
	}
}

// A cap of 0 keeps everything. When another transport on the directory sets 0 after the
// caller decided to prune, the scan must use the cap it snapshots and remove nothing.
func TestPruneRemovesNothingWhenTheCapWasRemovedMeanwhile(t *testing.T) {
	directory := t.TempDir()
	logger := pruneTransport(directory, 100, fixedResponses(10)).logger
	for _, name := range []string{"request1", "response1.body", "response2"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(strings.Repeat("x", 200)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := debugFiles(t, directory)

	logger.setMaxTotalBytes(0) // the other transport, between the caller's check and the scan
	logger.prune(entries)

	if after, _ := debugFiles(t, directory); len(after) != len(before) {
		t.Fatalf("files before %v, after %v: a prune without a cap removed files", before, after)
	}
}

// A body file that cannot be created leaves the record without body_file, marks the
// capture as failed and does not count bytes that were never stored.
func TestTransportMarksAResponseBodyThatCouldNotBeStored(t *testing.T) {
	directory := t.TempDir()
	// a directory under the body file's name makes OpenFile fail
	if err := os.Mkdir(filepath.Join(directory, "response1.body"), 0o700); err != nil {
		t.Fatal(err)
	}
	transport := pruneTransport(directory, 0, fixedResponses(50))
	response, err := transport.RoundTrip(newPruneRequest(t, 5))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(response.Body); err != nil || len(got) != 50 {
		t.Fatalf("pass-through body = %d bytes, %v; want 50", len(got), err)
	}
	_ = response.Body.Close()
	transport.logger.pending.Wait()

	record := readRecord(t, directory, "response1")
	if _, ok := record["body_file"]; ok {
		t.Errorf("record names a body file that was never created: %#v", record)
	}
	if record["body_capture_failed"] != true || record["body_bytes"] != float64(0) {
		t.Errorf("record = %#v, want body_capture_failed and body_bytes 0", record)
	}
}

// A write error keeps the response flowing, counts only the bytes that were stored and
// says so in the record.
func TestTransportMarksAResponseBodyWhoseWriteFailed(t *testing.T) {
	directory := t.TempDir()
	transport := pruneTransport(directory, 0, fixedResponses(50))
	response, err := transport.RoundTrip(newPruneRequest(t, 5))
	if err != nil {
		t.Fatal(err)
	}
	capture := response.Body.(*responseBodyCapture)
	buffer := make([]byte, 20)
	if _, err := io.ReadFull(response.Body, buffer); err != nil {
		t.Fatal(err)
	}
	_ = capture.file.Close() // the next write fails
	if got, err := io.ReadAll(response.Body); err != nil || len(got) != 30 {
		t.Fatalf("pass-through after the failure = %d bytes, %v; want 30", len(got), err)
	}
	_ = response.Body.Close()
	transport.logger.pending.Wait()

	record := readRecord(t, directory, "response1")
	if record["body_capture_failed"] != true || record["body_bytes"] != float64(20) || record["body_truncated"] != true {
		t.Errorf("record = %#v, want body_capture_failed, body_bytes 20, body_truncated", record)
	}
	// the file was created before the write failed, so the record still names the partial file
	if record["body_file"] != "response1.body" {
		t.Errorf("body_file = %v, want response1.body", record["body_file"])
	}
	if got := readRaw(t, directory, "response1.body"); got != strings.Repeat("r", 20) {
		t.Errorf("body file = %q, want the 20 bytes stored before the failure", got)
	}
}

// Location, Content-Location and Referer hold URLs: userinfo and credential query values
// are masked, a value that is not a URL is replaced, and the cookie headers stay masked.
func TestTransportRedactsURLValuedAndCookieHeaders(t *testing.T) {
	directory := t.TempDir()
	redirecting := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Status:     "302 Found",
			Header: http.Header{
				"Location":         {"https://user:pw@host.test/cb?access_token=loc-secret&state=1"},
				"Content-Location": {"/doc?api_key=cl-secret&page=2"},
				"Set-Cookie":       {"sid=cookie-secret"},
			},
			Body:    http.NoBody,
			Request: request,
		}, nil
	})
	transport := NewTransport(directory, Settings{
		Enabled: true, IncludeRequestHeaders: true, IncludeResponseHeaders: true, MaxBodyBytes: 8,
	}, redirecting).(*Transport)
	request, err := http.NewRequest(http.MethodGet, "https://host.test/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Referer", "https://host.test/from?signature=ref-secret&x=1")
	request.Header.Set("Cookie", "sid=cookie-secret")
	request.Header.Set("Proxy-Authorization", "Basic proxy-secret")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	transport.logger.pending.Wait()

	requestHeaders := readRecord(t, directory, "request1")["headers"].(map[string]any)
	if requestHeaders["cookie"] != redactedValue || requestHeaders["proxy-authorization"] != redactedValue {
		t.Errorf("request headers = %#v", requestHeaders)
	}
	if requestHeaders["referer"] != "https://host.test/from?signature=[REDACTED]&x=1" {
		t.Errorf("referer = %q", requestHeaders["referer"])
	}
	responseHeaders := readRecord(t, directory, "response1")["headers"].(map[string]any)
	if responseHeaders["location"] != "https://REDACTED@host.test/cb?access_token=[REDACTED]&state=1" {
		t.Errorf("location = %q", responseHeaders["location"])
	}
	if responseHeaders["content-location"] != "/doc?api_key=[REDACTED]&page=2" || responseHeaders["set-cookie"] != redactedValue {
		t.Errorf("response headers = %#v", responseHeaders)
	}
	for _, name := range []string{"request1", "response1"} {
		raw := readRaw(t, directory, name)
		for _, secret := range []string{"loc-secret", "cl-secret", "ref-secret", "cookie-secret", "proxy-secret", "user:pw"} {
			if strings.Contains(raw, secret) {
				t.Errorf("%s leaks %q: %s", name, secret, raw)
			}
		}
	}
	if got := redactURLValue("http://[::1"); got != redactedValue {
		t.Errorf("redactURLValue of an unparsable value = %q, want %q", got, redactedValue)
	}
}

// A request body that could not be written names no file and counts no bytes.
func TestTransportMarksARequestBodyThatCouldNotBeStored(t *testing.T) {
	directory := t.TempDir()
	// a directory under the body file's name makes the write fail
	if err := os.Mkdir(filepath.Join(directory, "request1.body"), 0o700); err != nil {
		t.Fatal(err)
	}
	transport := pruneTransport(directory, 0, fixedResponses(5))
	roundTripAndDrain(t, transport, 5)
	transport.logger.pending.Wait()

	record := readRecord(t, directory, "request1")
	if _, ok := record["body_file"]; ok {
		t.Errorf("record names a body file that was not written: %#v", record)
	}
	if _, ok := record["body_bytes"]; ok || record["body_capture_failed"] != true {
		t.Errorf("record = %#v, want body_capture_failed and no body_bytes", record)
	}
}

// The retained .body file of a record whose metadata file was dropped still holds an id: a
// fresh logger must continue after it instead of truncating it with a new record.
func TestFreshLoggerSeedsIDsFromBodyFilesToo(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "request7.body"), []byte("retained"), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := pruneTransport(directory, 0, fixedResponses(5))
	roundTripAndDrain(t, transport, 5)
	transport.logger.pending.Wait()

	if got := readRecord(t, directory, "request8")["direction"]; got != "request" {
		t.Errorf("request8 direction = %v, want a record that continues after request7.body", got)
	}
	if got := readRaw(t, directory, "request7.body"); got != "retained" {
		t.Errorf("request7.body = %q, want it left as it was", got)
	}
}

// capChangingEntry is a directory entry whose Info call changes the cap, as a later
// transport on the directory does while a scan is running.
type capChangingEntry struct {
	os.DirEntry
	change func()
}

func (e capChangingEntry) Info() (os.FileInfo, error) {
	e.change()
	return e.DirEntry.Info()
}

// A cap change that lands during the scan must stop the removals made under the old cap
// and keep the rescan request that the change made (lastPrune stays zero).
func TestPruneStopsAndKeepsTheRescanRequestWhenTheCapChangesDuringTheScan(t *testing.T) {
	directory := t.TempDir()
	logger := pruneTransport(directory, 100, fixedResponses(10)).logger
	for _, name := range []string{"request1", "response1.body", "response2"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(strings.Repeat("x", 200)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		entries[i] = capChangingEntry{DirEntry: entries[i], change: func() { logger.setMaxTotalBytes(0) }}
	}
	before, _ := debugFiles(t, directory)

	logger.prune(entries)

	if after, _ := debugFiles(t, directory); len(after) != len(before) {
		t.Fatalf("files before %v, after %v: a scan removed files under a cap that was replaced", before, after)
	}
	logger.mu.Lock()
	last := logger.lastPrune
	logger.mu.Unlock()
	if !last.IsZero() {
		t.Errorf("lastPrune = %v, want zero: the scan overwrote the rescan request of the cap change", last)
	}
}

// A cap change to a smaller non-zero value during the scan keeps the old scan from
// removing anything, and the next prune applies the new cap to the directory.
func TestPruneAppliesTheNewNonZeroCapOnTheRescanAfterAChangeDuringTheScan(t *testing.T) {
	directory := t.TempDir()
	logger := pruneTransport(directory, 100, fixedResponses(10)).logger
	for _, name := range []string{"request1", "response1.body", "response2"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(strings.Repeat("x", 200)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []os.DirEntry {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	entries := read()
	for i := range entries {
		entries[i] = capChangingEntry{DirEntry: entries[i], change: func() { logger.setMaxTotalBytes(250) }}
	}
	logger.prune(entries)

	before, _ := debugFiles(t, directory)
	if len(before) != 3 {
		t.Fatalf("files after the stale scan = %v, want all 3 kept", before)
	}
	logger.mu.Lock()
	last := logger.lastPrune
	logger.mu.Unlock()
	if !last.IsZero() {
		t.Fatalf("lastPrune = %v, want zero: the rescan request must survive", last)
	}

	logger.prune(read())

	after, _ := debugFiles(t, directory)
	var total int64
	for _, size := range after {
		total += size
	}
	if total > 250 || len(after) != 1 {
		t.Errorf("files after the rescan = %v, want one file within the cap of 250", after)
	}
	logger.mu.Lock()
	last = logger.lastPrune
	logger.mu.Unlock()
	if last.IsZero() {
		t.Error("lastPrune is still zero after a completed scan")
	}
}
