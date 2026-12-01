package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/serverconfig"
	"jad/backend-go/internal/webui"
)

// spilledRun begins a run whose content cache spilled to a partial file and returns the file.
func spilledRun(t *testing.T, registry *runRegistry, key string) (*activeRun, string) {
	t.Helper()
	run, err := registry.begin(key, "turn-"+key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "responses.partial")
	cache := newRunContentCache(4, 4, time.Hour)
	run.setContentCache(cache)
	run.setPartialContentPath(path)
	run.cacheContent("streamed text past the memory limit")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the cache did not spill: %v", err)
	}
	return run, path
}

// A failed or stopped run never commits its message, so its content cache used to live
// (with its spill file) until the retention timer retired the run. It is released when the
// run finishes, while the run itself stays attachable.
func TestFinishedRunReleasesItsContentCacheBeforeRetention(t *testing.T) {
	for _, status := range []string{"failed", "aborted"} {
		registry := newRunRegistry(time.Hour, 1<<20, 0)
		run, path := spilledRun(t, registry, "ref\x00"+status)
		run.finish(status, nil)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: the partial file remains after finish: %v", status, err)
		}
		run.mu.Lock()
		content := run.content
		run.mu.Unlock()
		if content != nil {
			t.Fatalf("%s: the finished run still holds its content cache", status)
		}
		if registry.current("ref\x00"+status) != run {
			t.Fatalf("%s: the finished run is no longer attachable", status)
		}
		events := drainQueue(run.subscribe())
		if len(events) == 0 || events[0].name != "run" || !strings.Contains(string(events[0].frame), status) {
			t.Fatalf("%s: late subscriber events = %s", status, pendingEventNames(events))
		}
		registry.close(time.Second)
	}
}

// A subscriber that attached while the run was running pinned the cache; the release at
// finish waits for it, so its snapshot still holds the streamed text.
func TestPinnedSubscriberKeepsTheContentUntilItsSnapshotIsBuilt(t *testing.T) {
	registry := newRunRegistry(time.Hour, 1<<20, 0)
	defer registry.close(time.Second)
	run, path := spilledRun(t, registry, "ref\x00pinned")
	if err := run.publishMessage(webUIMessage{ID: "m", Sender: "assistant", Status: "streaming"}); err != nil {
		t.Fatal(err)
	}
	pending := run.beginSubscribe()
	if pending.cache == nil {
		t.Fatal("the subscriber did not pin the content cache")
	}
	run.finish("failed", nil)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the pinned partial file was removed before the snapshot: %v", err)
	}
	pending.finish()
	defer run.detach(pending.queue)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the partial file remains after the last unpin: %v", err)
	}
	var found bool
	for _, event := range drainQueue(pending.queue) {
		if event.name == "ui.message" && strings.Contains(string(event.frame), "streamed text past the memory limit") {
			found = true
		}
	}
	if !found {
		t.Fatal("the pinned snapshot lost the streamed text")
	}
}

func TestFinishedRunsBeyondTheCountCapAreDroppedOldestFirst(t *testing.T) {
	registry := newRunRegistry(time.Hour, 1<<20, 0).withRetentionLimits(2, 0)
	defer registry.close(time.Second)
	var runs []*activeRun
	for index := range 4 {
		run, err := registry.begin(fmt.Sprintf("ref\x00p%d", index), "turn")
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, run)
	}
	// A running run is never dropped, whatever the cap.
	for _, run := range runs[:3] {
		run.finish("completed", nil)
	}
	if registry.current("ref\x00p0") != nil {
		t.Fatal("the oldest finished run is still kept past the count cap")
	}
	for index := 1; index < 4; index++ {
		if registry.current(fmt.Sprintf("ref\x00p%d", index)) != runs[index] {
			t.Fatalf("run %d was dropped", index)
		}
	}
	registry.mu.Lock()
	dropped := runs[0].retireTimer != nil || runs[0].finishedElement != nil
	registry.mu.Unlock()
	if dropped {
		t.Fatal("the dropped run kept its timer or list entry")
	}
	runs[3].finish("completed", nil)
	registry.mu.Lock()
	finished := registry.finished.Len()
	registry.mu.Unlock()
	if finished != 2 || registry.current("ref\x00p1") != nil || registry.current("ref\x00p3") != runs[3] {
		t.Fatalf("kept %d finished runs, want the newest 2", finished)
	}
	// The retention timer of a dropped run finds nothing left to do.
	registry.retire(runs[0])
	registry.retire(runs[1])
	registry.mu.Lock()
	finished = registry.finished.Len()
	registry.mu.Unlock()
	if finished != 2 {
		t.Fatalf("retiring dropped runs again changed the kept runs to %d", finished)
	}
}

func TestFinishedRunsBeyondTheByteCapAreDroppedAndLoseTheirImages(t *testing.T) {
	terminal := func(size int) []streamEvent {
		return []streamEvent{{name: "completed", frame: bytes.Repeat([]byte{'x'}, size)}}
	}
	registry := newRunRegistry(time.Hour, 1<<20, 0).withRetentionLimits(0, 1000)
	defer registry.close(time.Second)
	first, _ := registry.begin("ref\x00a", "t1")
	first.mu.Lock()
	first.liveImages = map[string][]SessionImage{"call": {{ContentType: "image/png", Data: []byte("png")}}}
	first.liveImagesBytes = int64(len("image/png") + 3)
	first.liveImageOrder = []string{"call"}
	first.mu.Unlock()
	first.finish("completed", terminal(400))
	second, _ := registry.begin("ref\x00b", "t2")
	second.finish("completed", terminal(400))
	if registry.current("ref\x00a") != first || registry.current("ref\x00b") != second {
		t.Fatal("runs within the byte cap were dropped")
	}
	third, _ := registry.begin("ref\x00c", "t3")
	third.finish("completed", terminal(400))
	if registry.current("ref\x00a") != nil {
		t.Fatal("the oldest finished run is still kept past the byte cap")
	}
	if _, ok := first.liveImage("call", 0); ok {
		t.Fatal("the dropped run still serves its live images")
	}
	registry.mu.Lock()
	kept, held := registry.finished.Len(), registry.finishedBytes
	registry.mu.Unlock()
	if kept != 2 || held != 800 {
		t.Fatalf("kept %d runs holding %d bytes, want 2 and 800", kept, held)
	}
	// A run larger than the whole cap is not kept at all.
	huge, _ := registry.begin("ref\x00d", "t4")
	huge.finish("completed", terminal(2000))
	registry.mu.Lock()
	kept, held = registry.finished.Len(), registry.finishedBytes
	registry.mu.Unlock()
	if registry.current("ref\x00d") != nil || kept != 0 || held != 0 {
		t.Fatalf("after an oversized run: kept %d runs, %d bytes", kept, held)
	}
}

// The retention timer, an eviction and a direct retire may race for the same runs.
func TestFinishedRunRetentionAndEvictionRaceCleanly(t *testing.T) {
	registry := newRunRegistry(time.Millisecond, 1<<20, 0).withRetentionLimits(3, 2000)
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range 50 {
				run, err := registry.begin(fmt.Sprintf("ref\x00w%d-%d", worker, index%4), "turn")
				if err != nil {
					t.Error(err)
					return
				}
				run.finish("completed", []streamEvent{{name: "completed", frame: make([]byte, 300)}})
				if index%7 == 0 {
					registry.retire(run)
				}
			}
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for {
		registry.mu.Lock()
		kept, held, keys := registry.finished.Len(), registry.finishedBytes, len(registry.runs)
		registry.mu.Unlock()
		if kept == 0 && held == 0 && keys == 0 {
			break
		}
		if kept > 3 || held > 2000 || held < 0 {
			t.Fatalf("caps exceeded: %d runs, %d bytes", kept, held)
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention never emptied the registry: %d runs, %d bytes, %d keys", kept, held, keys)
		}
		time.Sleep(5 * time.Millisecond)
	}
	registry.close(time.Second)
}

func liveImageItem(t *testing.T, callID string, size int) (json.RawMessage, webui.Part) {
	t.Helper()
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, size-8)...)
	data := base64.StdEncoding.EncodeToString(png)
	item := json.RawMessage(`{"type":"function_call_output","call_id":"` + callID + `","output":[{"type":"input_image","image_url":"data:image/png;base64,` + data + `"}]}`)
	return item, webui.Part{Type: "tool_result", CallID: callID, InlineImages: 1}
}

func TestLiveImagesStayWithinTheByteCap(t *testing.T) {
	const imageType = len("image/png")
	registry := newRunRegistry(time.Hour, 1<<20, 0).withRetentionLimits(0, int64(2*(100+imageType)))
	defer registry.close(time.Second)
	run, _ := registry.begin("ref\x00images", "turn")
	defer run.finish("completed", nil)
	keep := func(callID string, size int) {
		item, part := liveImageItem(t, callID, size)
		run.keepLiveImages(item, part)
	}
	has := func(callID string) bool {
		_, ok := run.liveImage(callID, 0)
		return ok
	}
	keep("a", 100)
	keep("b", 100)
	if !has("a") || !has("b") {
		t.Fatal("images within the cap were dropped")
	}
	keep("c", 100)
	if has("a") || !has("b") || !has("c") {
		t.Fatalf("after c: a=%v b=%v c=%v, want the oldest call dropped", has("a"), has("b"), has("c"))
	}
	// Replacing a call's images counts only the new ones and evicts nothing.
	keep("c", 50)
	if !has("b") || !has("c") || run.liveImagesBytes != int64(150+2*imageType) || len(run.liveImageOrder) != 2 {
		t.Fatalf("after replacing c: b=%v c=%v, %d bytes, order %v", has("b"), has("c"), run.liveImagesBytes, run.liveImageOrder)
	}
	// One call larger than the whole cap is not kept and evicts nothing.
	keep("huge", 1000)
	if has("huge") || !has("b") || !has("c") {
		t.Fatal("an oversized call was kept or evicted the others")
	}
	run.disposeContent()
	if run.liveImagesBytes != 0 || run.liveImageOrder != nil || has("c") {
		t.Fatal("dispose kept image accounting")
	}
}

func TestLiveImagesWithoutAByteCapAreAllKept(t *testing.T) {
	registry := newRunRegistry(time.Hour, 1<<20, 0)
	defer registry.close(time.Second)
	run, _ := registry.begin("ref\x00images", "turn")
	defer run.finish("completed", nil)
	for index := range 20 {
		item, part := liveImageItem(t, fmt.Sprintf("call-%d", index), 1000)
		run.keepLiveImages(item, part)
	}
	if len(run.liveImages) != 20 {
		t.Fatalf("kept %d calls, want all 20", len(run.liveImages))
	}
}

// The default server.max_concurrent_runs is 64: the 65th user run is refused, a nested
// profile_message run is not counted, and an explicit 0 removes the cap.
func TestDefaultConcurrentRunCapRefusesThe65thRun(t *testing.T) {
	registry := newRunRegistry(time.Minute, 4096, serverconfig.DefaultMaxConcurrentRuns)
	var started []*activeRun
	defer func() {
		for _, run := range started {
			run.finish("completed", nil)
		}
		registry.close(time.Second)
	}()
	for index := range 64 {
		run, err := registry.begin(fmt.Sprintf("ref\x00p%d", index), "turn")
		if err != nil {
			t.Fatalf("run %d refused: %v", index, err)
		}
		started = append(started, run)
	}
	var statusErr *StatusError
	if _, err := registry.begin("ref\x00extra", "turn"); !errors.As(err, &statusErr) || statusErr.Code != http.StatusTooManyRequests {
		t.Fatalf("65th run error = %v, want 429", err)
	}
	nested, err := registry.beginFrom("ref\x00nested", "turn", "profile_message", "caller")
	if err != nil {
		t.Fatalf("a nested profile_message run was refused at the cap: %v", err)
	}
	started = append(started, nested)
	uncapped := newRunRegistry(time.Minute, 4096, 0)
	for index := range 100 {
		run, err := uncapped.begin(fmt.Sprintf("ref\x00p%d", index), "turn")
		if err != nil {
			t.Fatalf("run %d refused with the cap off: %v", index, err)
		}
		run.finish("completed", nil)
	}
	uncapped.close(time.Second)
}

func TestNewHandlerRefusesFinishedRunCapsOutOfRange(t *testing.T) {
	resolver, _ := newIdleTranscriptResolver(t)
	base := Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, SnapshotTurns: 24, MaxPageTurns: 50, RunStateRetention: time.Minute}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.RunStateMaxFinished = -1 },
		func(c *Config) { c.RunStateMaxFinished = serverconfig.MaxRunStateMaxFinished + 1 },
		func(c *Config) { c.RunStateMaxBytes = -1 },
		func(c *Config) { c.RunStateMaxBytes = serverconfig.MaxRunStateMaxBytes + 1 },
	} {
		config := base
		mutate(&config)
		if _, err := NewHandler(config, resolver); err == nil {
			t.Fatalf("config %+v was accepted", config)
		}
	}
	config := base
	config.RunStateMaxFinished, config.RunStateMaxBytes = 7, 4096
	handler, err := NewHandler(config, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if handler.runs.maxFinished != 7 || handler.runs.maxFinishedBytes != 4096 {
		t.Fatalf("registry caps = %d, %d; want 7 and 4096", handler.runs.maxFinished, handler.runs.maxFinishedBytes)
	}
}

// A run retired while it was running (the registry dropped it) is not kept when it finishes.
func TestRunRetiredWhileRunningIsNotKeptWhenItFinishes(t *testing.T) {
	registry := newRunRegistry(time.Hour, 1<<20, 0).withRetentionLimits(1, 0)
	defer registry.close(time.Second)
	kept, _ := registry.begin("ref\x00kept", "t1")
	kept.finish("completed", nil)
	gone, _ := registry.begin("ref\x00gone", "t2")
	registry.retire(gone)
	gone.finish("completed", nil)
	if registry.current("ref\x00kept") != kept || registry.current("ref\x00gone") != nil {
		t.Fatal("a retired run took the place of a kept one")
	}
	registry.mu.Lock()
	finished := registry.finished.Len()
	registry.mu.Unlock()
	if finished != 1 {
		t.Fatalf("kept %d finished runs, want 1", finished)
	}
}
