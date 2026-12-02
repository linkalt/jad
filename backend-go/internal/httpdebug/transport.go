package httpdebug

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"jad/backend-go/internal/logging"
)

const redactedValue = "[REDACTED]"

// bodyFileSuffix names the raw body file next to a request or response record.
const bodyFileSuffix = ".body"

var (
	sensitiveHeaderPattern = regexp.MustCompile(`(?i)(?:authorization|api[-_]?key|token|secret|cookie|set-cookie|proxy-authorization)`)
	debugAnyFilePattern    = regexp.MustCompile(`^(?:request|response)([0-9]+)(?:\.body)?$`)
	sensitiveQueryPattern  = regexp.MustCompile(`(?i)(?:key|token|secret|signature|sig|password|passwd|auth|credential)`)
	// urlValuedHeaders hold a URL that can carry userinfo or credential query values.
	urlValuedHeaders = map[string]bool{"location": true, "content-location": true, "referer": true}
)

// Settings controls opt-in HTTP diagnostics. Body capture is bounded before
// text is written, and request credentials are redacted from captured headers.
type Settings struct {
	// Logger receives the adapter's own failures (it writes debug files, not
	// log records). Nil discards them.
	Logger                 *slog.Logger
	Enabled                bool
	IncludeRequestHeaders  bool
	IncludeRequestBody     bool
	IncludeResponseHeaders bool
	IncludeResponseBody    bool
	MaxBodyBytes           int64
	// MaxTotalBytes bounds the request and response files kept in the directory. The
	// oldest files beyond it are removed when logging starts, whenever the files written
	// since push the total over it, and on a periodic rescan that also catches another
	// process writing to the same directory. A body file still being written is never
	// removed; it is pruned once it is closed. 0 keeps everything. Transports of one
	// process on one directory share a logger; the latest value given applies.
	MaxTotalBytes int64
}

// NewTransport wraps next with best-effort provider HTTP logging. A nil next
// uses http.DefaultTransport; disabled settings return next unchanged.
func NewTransport(directory string, settings Settings, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	if !settings.Enabled || settings.MaxBodyBytes < 1 {
		return next
	}
	return &Transport{
		next:     next,
		settings: settings,
		logger:   sharedFileLogger(directory, settings.MaxTotalBytes, logging.Or(settings.Logger)),
	}
}

// Transport captures the same request/response records as the TypeScript
// backend's http_debug adapter without changing provider request semantics.
type Transport struct {
	next     http.RoundTripper
	settings Settings
	logger   *fileLogger
}

func (t *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.next == nil {
		return nil, fmt.Errorf("HTTP debug transport is not initialized")
	}
	if request == nil {
		return nil, fmt.Errorf("HTTP debug request is nil")
	}
	requestID := t.logger.reserve()
	requestRecord := map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"direction": "request",
		"method":    strings.ToUpper(request.Method),
		"url":       redactURL(request.URL),
	}
	if t.settings.IncludeRequestHeaders {
		requestRecord["headers"] = requestHeaders(request.Header)
	}
	if t.settings.IncludeRequestBody {
		t.recordRequestBody(requestRecord, requestID, request)
	}
	t.logger.enqueue("request"+strconv.FormatInt(requestID, 10), requestRecord)

	response, err := t.next.RoundTrip(request)
	if err != nil {
		t.logger.enqueue("response"+strconv.FormatInt(requestID, 10), map[string]any{
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"direction": "response",
			"url":       redactURL(request.URL),
			"error":     redactErrorURL(err.Error(), request.URL),
		})
		return response, err
	}
	responseRecord := map[string]any{
		"timestamp":   time.Now().UTC().Format(time.RFC3339Nano),
		"direction":   "response",
		"url":         responseURL(response, request),
		"status":      response.StatusCode,
		"status_text": responseStatusText(response),
	}
	if t.settings.IncludeResponseHeaders {
		responseRecord["headers"] = responseHeaders(response.Header)
	}
	if !t.settings.IncludeResponseBody {
		t.logger.enqueue("response"+strconv.FormatInt(requestID, 10), responseRecord)
		return response, nil
	}
	if response.Body == nil || response.Body == http.NoBody {
		responseRecord["body_unavailable"] = true
		t.logger.enqueue("response"+strconv.FormatInt(requestID, 10), responseRecord)
		return response, nil
	}
	name := "response" + strconv.FormatInt(requestID, 10)
	capture := &responseBodyCapture{
		body:     response.Body,
		logger:   t.logger,
		fileName: name,
		record:   responseRecord,
		maxBytes: t.settings.MaxBodyBytes,
		file:     t.logger.createBodyFile(name),
	}
	if capture.file != nil {
		responseRecord["body_file"] = name + bodyFileSuffix
	} else {
		// the body passes through untouched, but no file holds it
		responseRecord["body_capture_failed"] = true
	}
	t.logger.enqueue(name, responseRecord)
	response.Body = capture
	return response, nil
}

// recordRequestBody saves the bytes the request will carry, exactly as sent, to its own
// file and describes them in the request record. The SDK has already encoded the body, so
// these are the wire bytes, not the JSON the runner built.
func (t *Transport) recordRequestBody(record map[string]any, requestID int64, request *http.Request) {
	data, truncated, ok := captureRequestBody(request, t.settings.MaxBodyBytes)
	if !ok {
		record["body_unavailable"] = true
		return
	}
	name := "request" + strconv.FormatInt(requestID, 10)
	if !t.logger.writeBodyFile(name, data) {
		// nothing was stored: no file is named and no bytes are counted
		record["body_capture_failed"] = true
		return
	}
	record["body_file"] = name + bodyFileSuffix
	record["body_bytes"] = len(data)
	record["body_truncated"] = truncated
}

func captureRequestBody(request *http.Request, maxBytes int64) (data []byte, truncated, ok bool) {
	if request.Body == nil || request.Body == http.NoBody {
		return nil, false, true
	}
	if request.GetBody == nil {
		return nil, false, false
	}
	body, err := request.GetBody()
	if err != nil {
		return nil, false, false
	}
	captured, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	_ = body.Close()
	if err != nil {
		return nil, false, false
	}
	if int64(len(captured)) > maxBytes {
		return captured[:maxBytes], true, true
	}
	return captured, false, true
}

func requestHeaders(headers http.Header) map[string]string {
	result := make(map[string]string, len(headers))
	for name, values := range headers {
		key := strings.ToLower(name)
		if sensitiveHeaderPattern.MatchString(key) {
			result[key] = redactedValue
			continue
		}
		if urlValuedHeaders[key] {
			masked := make([]string, len(values))
			for index, value := range values {
				masked[index] = redactURLValue(value)
			}
			result[key] = strings.Join(masked, ", ")
			continue
		}
		result[key] = strings.Join(values, ", ")
	}
	return result
}

// redactURLValue masks a header value that holds a URL like redactURL does. A value that
// does not parse as a URL is replaced whole: it is not known what it carries.
func redactURLValue(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return redactedValue
	}
	return redactURL(parsed)
}

func responseHeaders(headers http.Header) map[string]string {
	return requestHeaders(headers)
}

func responseURL(response *http.Response, request *http.Request) string {
	if response.Request != nil && response.Request.URL != nil {
		return redactURL(response.Request.URL)
	}
	return redactURL(request.URL)
}

// redactURL drops the password of the userinfo and masks the value of every query
// parameter whose name looks like a credential, so a key in a configured base_url does
// not reach the debug files. The order and the other parameters are kept.
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	clean := *u
	if clean.User != nil {
		clean.User = url.User("REDACTED")
	}
	if clean.RawQuery != "" {
		parts := strings.Split(clean.RawQuery, "&")
		for index, part := range parts {
			name, _, hasValue := strings.Cut(part, "=")
			if !hasValue {
				continue
			}
			if decoded, err := url.QueryUnescape(name); err == nil {
				name = decoded
			}
			if sensitiveQueryPattern.MatchString(name) {
				parts[index] = part[:strings.IndexByte(part, '=')+1] + redactedValue
			}
		}
		clean.RawQuery = strings.Join(parts, "&")
	}
	return clean.String()
}

// redactErrorURL replaces the raw URL inside a transport error, which the HTTP client
// writes in full, with the redacted form, so its credentials stay out of the log.
func redactErrorURL(message string, u *url.URL) string {
	if u == nil {
		return message
	}
	return strings.ReplaceAll(message, u.String(), redactURL(u))
}

func responseStatusText(response *http.Response) string {
	if _, text, ok := strings.Cut(response.Status, " "); ok {
		return text
	}
	return ""
}

// responseBodyCapture copies the provider's response bytes to a file as they are read,
// so an interrupted stream keeps what arrived. The record file is rewritten at the end
// with the size and whether the cap cut the copy.
type responseBodyCapture struct {
	body     io.ReadCloser
	logger   *fileLogger
	fileName string
	record   map[string]any
	maxBytes int64

	mu       sync.Mutex
	file     *os.File
	written  int64
	failed   bool // a body file write failed: the file holds only the first written bytes
	finished bool
}

func (c *responseBodyCapture) Read(buffer []byte) (int, error) {
	n, err := c.body.Read(buffer)
	if n > 0 {
		c.capture(buffer[:n])
	}
	if err == io.EOF {
		c.finish(false)
	}
	return n, err
}

func (c *responseBodyCapture) Close() error {
	c.finish(false)
	return c.body.Close()
}

func (c *responseBodyCapture) capture(chunk []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return
	}
	if c.file == nil {
		// no body file (never created, or lost to a write error): nothing is captured, so
		// nothing is counted; the response passes through and finish records it
		return
	}
	remaining := c.maxBytes - c.written
	if remaining > 0 {
		if int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
		}
		n, err := c.file.Write(chunk)
		c.written += int64(n)
		if err == nil && n < len(chunk) {
			err = io.ErrShortWrite // a writer that stores less must say why
		}
		if err != nil {
			c.logger.log.Warn("unable to write HTTP debug body", slog.String("record", c.fileName), slog.Any("error", err))
			c.record["body_capture_failed"] = true
			c.failed = true
			c.closeFileLocked()
			return
		}
	}
	if c.written >= c.maxBytes {
		c.finishLocked(true)
	}
}

// closeFileLocked closes the body file once and releases it to the logger, which may
// then prune it. Callers hold c.mu.
func (c *responseBodyCapture) closeFileLocked() {
	if c.file == nil {
		return
	}
	_ = c.file.Close()
	c.file = nil
	c.logger.finishBodyFile(c.fileName+bodyFileSuffix, c.written)
}

func (c *responseBodyCapture) finish(truncated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finishLocked(truncated)
}

func (c *responseBodyCapture) finishLocked(truncated bool) {
	if c.finished {
		return
	}
	if c.written >= c.maxBytes || c.failed {
		truncated = true
	}
	c.closeFileLocked()
	c.record["body_bytes"] = c.written
	c.record["body_truncated"] = truncated
	c.finished = true
	c.logger.enqueue(c.fileName, c.record)
}

type fileWrite struct {
	name string
	data []byte
}

type fileLogger struct {
	directory      string
	initializeOnce sync.Once
	mu             sync.Mutex
	maxTotalBytes  int64 // guarded by mu: a later transport on the directory can change it
	nextID         int64
	queue          []fileWrite
	writing        bool
	// pending counts queued records not yet written or failed. Nothing in production
	// waits on it (the logger has no Close); tests use it as a flush barrier.
	pending sync.WaitGroup
	log     *slog.Logger
	// maxQueued caps queue: a record beyond it is dropped, never blocking the request.
	// dropped counts the records lost since the queue last drained and overflowed marks
	// the episode as warned, so one stalled disk does not warn per record. Guarded by mu.
	maxQueued  int
	dropped    int
	overflowed bool
	// writeFile is os.WriteFile; a test replaces it to stall the writer goroutine.
	writeFile func(name string, data []byte, perm os.FileMode) error

	// Pruning state, guarded by mu. trackedBytes is the bytes believed to be in the
	// directory: exact after every prune scan, then grown by what this logger writes.
	// unprunableBytes is what the last scan could not remove (open body files, failed
	// removals), so a file above the cap by itself does not cause a rescan per write.
	// addedBytes only grows with what this logger writes, so a scan can keep the bytes
	// written while it ran. activeFiles counts the body files that are open for writing.
	addedBytes      int64
	trackedBytes    int64
	unprunableBytes int64
	lastPrune       time.Time
	activeFiles     map[string]int
	// now and pruneInterval make the periodic rescan testable without sleeping.
	now           func() time.Time
	pruneInterval time.Duration

	// capVersion counts the real changes of maxTotalBytes (guarded by mu). prune compares
	// it to the value it started with, under pruneMu, before every removal: a scan that
	// began with an old cap stops removing and leaves the rescan request of the change.
	// Lock order: pruneMu, then mu. pruneMu is never taken with mu or a capture lock held
	// and never held across the directory scan.
	capVersion int64
	pruneMu    sync.Mutex
}

// defaultPruneInterval is how often a write also rescans the directory, so files that
// another process added there are counted. There is no timer: an idle logger does nothing.
const defaultPruneInterval = 30 * time.Second

// defaultMaxQueuedWrites bounds the record queue behind the writer goroutine. Debug
// logging is best effort: when the disk stalls and the queue is full, new records are
// dropped (and counted) instead of growing memory without bound.
const defaultMaxQueuedWrites = 4096

// sharedLoggers holds the one fileLogger of each debug directory in this process, so
// transports on one directory (a primary and its fallbacks, a runner per fingerprint)
// share the id counter, the open-file registry, the queue and the pruning instead of
// reusing ids and pruning each other's open body files. Another process on the same
// directory is not covered: it converges through the periodic rescan.
var (
	sharedLoggersMu sync.Mutex
	sharedLoggers   = map[string]*fileLogger{}
)

// sharedFileLogger returns the logger of directory, creating it on first use. A later
// caller's maxTotalBytes replaces the earlier one; the first caller's logger is kept.
func sharedFileLogger(directory string, maxTotalBytes int64, logger *slog.Logger) *fileLogger {
	key := filepath.Clean(directory)
	if absolute, err := filepath.Abs(key); err == nil {
		key = absolute
	}
	sharedLoggersMu.Lock()
	shared, ok := sharedLoggers[key]
	if !ok {
		shared = newFileLogger(directory, maxTotalBytes, logger)
		sharedLoggers[key] = shared
	}
	sharedLoggersMu.Unlock()
	if ok {
		shared.setMaxTotalBytes(maxTotalBytes)
	}
	return shared
}

// setMaxTotalBytes applies a new cap. A changed cap is checked against the directory on
// the next write, because the tracked size is not kept while there is no cap.
func (l *fileLogger) setMaxTotalBytes(maxTotalBytes int64) {
	// pruneMu first: a removal in flight finishes before the change, and the next one
	// sees the new version
	l.pruneMu.Lock()
	defer l.pruneMu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxTotalBytes == maxTotalBytes {
		return
	}
	l.maxTotalBytes = maxTotalBytes
	l.capVersion++
	l.lastPrune = time.Time{}
}

// limit returns the current cap on the directory (0 keeps everything).
func (l *fileLogger) limit() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.maxTotalBytes
}

func newFileLogger(directory string, maxTotalBytes int64, logger *slog.Logger) *fileLogger {
	return &fileLogger{
		directory:     directory,
		maxTotalBytes: maxTotalBytes,
		nextID:        1,
		log:           logger,
		activeFiles:   map[string]int{},
		now:           time.Now,
		pruneInterval: defaultPruneInterval,
		maxQueued:     defaultMaxQueuedWrites,
		writeFile:     os.WriteFile,
	}
}

func (l *fileLogger) reserve() int64 {
	l.initializeOnce.Do(l.initialize)
	l.mu.Lock()
	defer l.mu.Unlock()
	id := l.nextID
	l.nextID++
	return id
}

func (l *fileLogger) initialize() {
	// a directory that cannot be read now is not rescanned on every write either
	l.mu.Lock()
	l.lastPrune = l.now()
	l.mu.Unlock()
	if err := os.MkdirAll(l.directory, 0o700); err != nil {
		l.log.Warn("unable to initialize HTTP debug directory", slog.String("directory", l.directory), slog.Any("error", err))
		return
	}
	entries, err := os.ReadDir(l.directory)
	if err != nil {
		l.log.Warn("unable to read HTTP debug directory", slog.String("directory", l.directory), slog.Any("error", err))
		return
	}
	var next int64 = 1
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		// metadata and .body names both: a retained body file of a dropped record must
		// not have its id reused, or the next record would truncate it
		match := debugAnyFilePattern.FindStringSubmatch(entry.Name())
		if len(match) != 2 {
			continue
		}
		id, err := strconv.ParseInt(match[1], 10, 64)
		if err == nil && id >= next {
			next = id + 1
		}
	}
	l.mu.Lock()
	l.nextID = next
	l.mu.Unlock()
	if l.limit() > 0 {
		l.prune(entries)
	}
}

// shouldPrune reports whether the write that just finished calls for a scan: the files
// written since put the tracked total over the cap with something removable among them
// (or a closed body file made its bytes removable), or the periodic rescan is due.
func (l *fileLogger) shouldPrune() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxTotalBytes <= 0 {
		return false
	}
	if l.trackedBytes > l.maxTotalBytes && l.trackedBytes > l.unprunableBytes {
		return true
	}
	return l.pruneInterval > 0 && l.now().Sub(l.lastPrune) >= l.pruneInterval
}

// addTrackedBytes counts bytes just written to the directory.
func (l *fileLogger) addTrackedBytes(delta int64) {
	if delta == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxTotalBytes <= 0 {
		return
	}
	l.trackedBytes += delta
	l.addedBytes += delta
}

// prune rescans the directory, reconciles the tracked total with it and removes the
// oldest finished request and response files until the rest fit in maxTotalBytes. Only
// initialize and the single write goroutine call it, so scans never overlap.
func (l *fileLogger) prune(entries []os.DirEntry) {
	l.mu.Lock()
	addedBefore := l.addedBytes
	maxTotal := l.maxTotalBytes
	version := l.capVersion
	l.mu.Unlock()
	if maxTotal <= 0 {
		// The cap was removed after the caller checked it (a later transport on this
		// directory set 0, which keeps everything). Nothing is removed and no state is
		// touched: the cap change already scheduled a rescan for the next capped write.
		return
	}
	type kept struct {
		name    string
		id      int64
		size    int64
		modTime time.Time
	}
	var files []kept
	var total int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		match := debugAnyFilePattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		id, _ := strconv.ParseInt(match[1], 10, 64)
		files = append(files, kept{entry.Name(), id, info.Size(), info.ModTime()})
		total += info.Size()
	}
	// Snapshot after the scan: a body file is registered before it is created, so every
	// open one that the scan saw is in the snapshot and is never removed here.
	l.mu.Lock()
	active := make(map[string]bool, len(l.activeFiles))
	for name := range l.activeFiles {
		active[name] = true
	}
	l.mu.Unlock()

	var unprunable int64 // removal failures
	var skipped []kept   // open body files the scan had to leave
	if total > maxTotal {
		sort.Slice(files, func(i, j int) bool {
			if !files[i].modTime.Equal(files[j].modTime) {
				return files[i].modTime.Before(files[j].modTime)
			}
			if files[i].id != files[j].id {
				return files[i].id < files[j].id
			}
			return files[i].name < files[j].name
		})
		for _, file := range files {
			if total <= maxTotal {
				break
			}
			if active[file.name] {
				skipped = append(skipped, file)
				continue
			}
			removable, err := l.removeIfCapUnchanged(file.name, version)
			if !removable {
				break // the cap changed: this scan's cap is stale
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				l.log.Warn("unable to prune HTTP debug file", slog.String("name", file.name), slog.Any("error", err))
				unprunable += file.size
				continue
			}
			// a file another writer already removed is gone all the same
			total -= file.size
		}
	}
	l.mu.Lock()
	// An open file counts as unprunable only if it is still open: one closed since the
	// snapshot is removable, and finishBodyFile's reset must not be overwritten here.
	for _, file := range skipped {
		if l.activeFiles[file.name] > 0 {
			unprunable += file.size
		}
	}
	// bytes written while the scan ran may or may not be in total: count them, so the
	// tracked size can be too high (one extra scan) but never too low
	l.trackedBytes = total + (l.addedBytes - addedBefore)
	l.unprunableBytes = unprunable
	// A cap change during the scan asked for a rescan (lastPrune zero): keep that request.
	if l.capVersion == version {
		l.lastPrune = l.now()
	}
	l.mu.Unlock()
}

// removeIfCapUnchanged removes one file of directory unless the cap changed since the scan
// began (version). pruneMu makes the check and the removal one step with respect to
// setMaxTotalBytes; it is not held for anything else. removable is false when the cap
// changed and nothing was removed.
func (l *fileLogger) removeIfCapUnchanged(name string, version int64) (removable bool, err error) {
	l.pruneMu.Lock()
	defer l.pruneMu.Unlock()
	l.mu.Lock()
	changed := l.capVersion != version
	l.mu.Unlock()
	if changed {
		return false, nil
	}
	return true, os.Remove(filepath.Join(l.directory, name))
}

// pruneDirectory is the write-driven scan: it lists the directory and prunes it.
func (l *fileLogger) pruneDirectory() {
	entries, err := os.ReadDir(l.directory)
	if err != nil {
		l.log.Warn("unable to read HTTP debug directory", slog.String("directory", l.directory), slog.Any("error", err))
		// do not retry on every write: wait for the next interval
		l.mu.Lock()
		l.lastPrune = l.now()
		l.mu.Unlock()
		return
	}
	l.prune(entries)
}

func (l *fileLogger) enqueue(name string, record map[string]any) {
	data, err := json.Marshal(record)
	if err != nil {
		l.log.Warn("unable to encode HTTP debug record", slog.String("record", name), slog.Any("error", err))
		return
	}
	data = append(data, '\n')
	l.mu.Lock()
	if len(l.queue) >= l.maxQueued {
		l.dropped++
		warn := !l.overflowed
		l.overflowed = true
		l.mu.Unlock()
		if warn {
			l.log.Warn("HTTP debug write queue is full; dropping records until it drains", slog.String("directory", l.directory), slog.Int("queued", l.maxQueued))
		}
		return
	}
	l.pending.Add(1)
	l.queue = append(l.queue, fileWrite{name: name, data: data})
	if !l.writing {
		l.writing = true
		go l.writeQueue()
	}
	l.mu.Unlock()
}

func (l *fileLogger) writeQueue() {
	for {
		l.mu.Lock()
		if len(l.queue) == 0 {
			l.writing = false
			dropped := l.dropped
			l.dropped = 0
			l.overflowed = false
			l.mu.Unlock()
			if dropped > 0 {
				l.log.Warn("HTTP debug records were dropped while the write queue was full", slog.String("directory", l.directory), slog.Int("dropped", dropped))
			}
			return
		}
		entry := l.queue[0]
		l.queue[0] = fileWrite{}
		l.queue = l.queue[1:]
		l.mu.Unlock()

		path := filepath.Join(l.directory, entry.name)
		var previous int64
		if l.limit() > 0 {
			// a rewritten record replaces its earlier bytes rather than adding to them
			if info, statErr := os.Stat(path); statErr == nil {
				previous = info.Size()
			}
		}
		err := l.writeFile(path, entry.data, 0o600)
		if err != nil {
			l.log.Warn("unable to write HTTP debug file", slog.String("path", path), slog.Any("error", err))
		} else {
			l.addTrackedBytes(int64(len(entry.data)) - previous)
		}
		if l.shouldPrune() {
			l.pruneDirectory()
		}
		l.pending.Done()
	}
}

// createBodyFile opens the raw body file of a record, or returns nil (and logs) when it
// cannot, so the response is still passed through untouched. The file counts as active,
// and is never pruned, until finishBodyFile releases it.
func (l *fileLogger) createBodyFile(name string) *os.File {
	fileName := name + bodyFileSuffix
	// registered before the file exists, so a scan that sees the file also sees this
	l.mu.Lock()
	l.activeFiles[fileName]++
	l.mu.Unlock()
	file, err := os.OpenFile(filepath.Join(l.directory, fileName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		l.log.Warn("unable to create HTTP debug body file", slog.String("record", name), slog.Any("error", err))
		l.releaseActive(fileName)
		return nil
	}
	return file
}

func (l *fileLogger) releaseActive(fileName string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeFiles[fileName] <= 1 {
		delete(l.activeFiles, fileName)
		return
	}
	l.activeFiles[fileName]--
}

// finishBodyFile releases a body file that createBodyFile opened and that its writer has
// now closed, with written bytes in it: it becomes prunable, and the next write (the
// record that describes it is queued right after) scans if the total is over the cap.
func (l *fileLogger) finishBodyFile(fileName string, written int64) {
	l.releaseActive(fileName)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxTotalBytes <= 0 {
		return
	}
	l.trackedBytes += written
	l.addedBytes += written
	l.unprunableBytes = 0
}

func (l *fileLogger) writeBodyFile(name string, data []byte) bool {
	path := filepath.Join(l.directory, name+bodyFileSuffix)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		l.log.Warn("unable to write HTTP debug body file", slog.String("path", path), slog.Any("error", err))
		return false
	}
	l.addTrackedBytes(int64(len(data)))
	return true
}
