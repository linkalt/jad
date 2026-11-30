package remoteapi

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const secretC = "tokenC_0123456789abcdef0123456789abcdef"

// Reconfigure swaps the token table and the limits of a running server: the run it holds keeps
// its id and answers its token, the new rows and limits apply to the next request, and the
// rows that left the table are refused.
func TestReconfigureKeepsRunsAndAppliesTheNewTokensAndLimits(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	status, started := f.do("POST", Prefix+"/messages", secretA, message("main", "review/a", "req-rc-000001"))
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, started)
	}
	id := started["id"].(string)

	table := tokens(t, fmt.Sprintf(`{"tokens":[
 {"id":"build","sha256":%q,"profiles":["main/review/*"],"actions":["message","status","stop"]},
 {"id":"fresh","sha256":%q,"profiles":["main/review/*"],"actions":["message","status"]}]}`, hashOf(secretA), hashOf(secretC)))
	if err := f.server.Reconfigure(Options{Tokens: table, MaxHops: 1, MaxRuns: 3, MaxRunsPerToken: 1, WaitMax: 50 * time.Millisecond, BodyMaxBytes: 512, ResultMaxBytes: 4}); err != nil {
		t.Fatal(err)
	}

	if status, body := f.do("GET", Prefix+"/runs/"+id, secretA, nil); status != http.StatusOK || body["state"] != "running" || body["id"] != id {
		t.Fatalf("the run held before the change: %d %v", status, body)
	}
	if status, _ := f.do("GET", Prefix+"/runs/"+id, secretB, nil); status != http.StatusUnauthorized {
		t.Fatalf("a row that left the table must be refused: %d", status)
	}
	if status, body := f.do("POST", Prefix+"/messages", secretC, message("main", "review/a", "req-rc-000002"), HeaderHops, "2"); status != http.StatusLoopDetected || body["code"] != "remote_hop_limit" {
		t.Fatalf("the new hop limit: %d %v", status, body)
	}
	if status, body := f.do("POST", Prefix+"/messages", secretA, message("main", "review/a", "req-rc-000003")); status != http.StatusTooManyRequests || body["code"] != "too_many_runs" {
		t.Fatalf("the new per-token limit: %d %v", status, body)
	}
	long := message("main", "review/a", "req-rc-000004")
	long["message"] = strings.Repeat("x", 1024)
	if status, body := f.do("POST", Prefix+"/messages", secretC, long); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("the new body limit: %d %v", status, body)
	}
	if status, body := f.do("POST", Prefix+"/messages", secretC, message("main", "review/a", "req-rc-000005")); status != http.StatusAccepted {
		t.Fatalf("a row added to the table: %d %v", status, body)
	}
	begin := time.Now()
	if status, body := f.do("GET", Prefix+"/runs/"+id+"?wait_ms=5000", secretA, nil); status != http.StatusOK || body["state"] != "running" || time.Since(begin) > 2*time.Second {
		t.Fatalf("the new wait limit: %d %v after %v", status, body, time.Since(begin))
	}
	f.backend.runs[0].finish(RunResult{State: "done", Text: "the answer"})
	status, body := f.do("GET", Prefix+"/runs/"+id+"?wait_ms=1000", secretA, nil)
	if text, _ := body["text"].(string); status != http.StatusOK || body["state"] != "done" || len(text) > 4 || body["cut"] != true {
		t.Fatalf("the new result limit on the run held before the change: %d %v", status, body)
	}
}

func TestReconfigureRefusesNoTokensAndAClosedServer(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	if err := f.server.Reconfigure(Options{}); err == nil {
		t.Fatal("options without a token table must be refused")
	}
	if status, _ := f.do("GET", Prefix+"/profiles?session=main", secretA, nil); status != http.StatusOK {
		t.Fatalf("a refused change must keep the token table: %d", status)
	}
	f.server.Close()
	if err := f.server.Reconfigure(Options{Tokens: defaultTable(t)}); err == nil {
		t.Fatal("a closed server must refuse a change")
	}
}

// Requests read the options while they change (run with -race).
func TestReconfigureWhileRequestsAreServed(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	_, started := f.do("POST", Prefix+"/messages", secretA, message("main", "review/a", "req-rcr-00001"))
	id := started["id"].(string)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if status, _ := f.do("GET", Prefix+"/runs/"+id, secretA, nil); status != http.StatusOK {
					t.Errorf("status during a change: %d", status)
					return
				}
			}
		}()
	}
	for i := range 50 {
		if err := f.server.Reconfigure(Options{Tokens: defaultTable(t), MaxRuns: 10 + i, WaitMax: time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}
