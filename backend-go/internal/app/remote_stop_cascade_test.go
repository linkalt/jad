package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remoteapi"
)

// AGENT-05 [remote]: a stop of a run through the remote API (remoteMessageRun.Stop) notes its
// reason on that run's liveRunStops entry, so the work the run started is stopped once its runner
// returns, as a user stop does for a local run. A timeout and a normal end note nothing.

// sendRemoteLate starts dev/coder of local:demo through the remote API's SendMessage and, once
// the run's runner returned and before the run ends, hands the run and the run's context to
// during. It returns the run once it has ended.
func sendRemoteLate(t *testing.T, l *lateRuns, during func(run *remoteMessageRun, ctx context.Context)) *remoteMessageRun {
	t.Helper()
	openToRemotes(t, l.f.service.resolver.currentRoots())
	backend := remoteBackend{resolver: l.f.service.resolver, runTimeout: time.Minute, runs: newRemoteRunIndex()}
	started := make(chan *remoteMessageRun, 1)
	l.during = func(ctx context.Context) {
		select {
		case run := <-started:
			during(run, ctx)
		case <-time.After(10 * time.Second):
			t.Error("SendMessage did not return while the run was going")
		}
	}
	run, err := backend.SendMessage(context.Background(), remoteapi.MessageRequest{Session: "demo", Profile: "dev/coder", Message: "hello", Caller: "remote:peer"})
	if err != nil {
		t.Fatal(err)
	}
	message := run.(*remoteMessageRun)
	started <- message
	select {
	case <-message.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the remote message run did not end")
	}
	return message
}

// A remote stop of the run reaches the work the run started: it is stopped with the stop's reason.
func TestRemoteStopOfAMessageRunStopsTheWorkItStarted(t *testing.T) {
	l := newLateRuns(t)
	run := sendRemoteLate(t, l, func(run *remoteMessageRun, ctx context.Context) {
		run.Stop("remote_stop")
		l.register(t, ctx, "late_1")
	})
	// The stop came once the runner had returned, so the run's answer stands (done); the stop is its reason.
	if got := run.Result(); got.Reason != "remote_stop" {
		t.Fatalf("result = %+v, want the reason remote_stop", got)
	}
	if got := l.driver.stopped(); !slices.Equal(got, []string{"late_1:remote_stop"}) {
		t.Fatalf("stops = %q, want the run's work stopped once with remote_stop", got)
	}
}

// The run's timeout cancels the run but is not a stop: the work it started goes on.
func TestRemoteMessageRunTimeoutLeavesTheWorkItStarted(t *testing.T) {
	l := newLateRuns(t)
	run := sendRemoteLate(t, l, func(run *remoteMessageRun, ctx context.Context) {
		run.expire()
		l.register(t, ctx, "late_1")
	})
	if got := run.Result(); got.State != "timed_out" {
		t.Fatalf("result = %+v, want timed_out", got)
	}
	if got := l.driver.stopped(); len(got) != 0 {
		t.Fatalf("stops = %q, want none after a timeout", got)
	}
	if state := l.state(t, "late_1"); state != asyncmgr.StateRunning {
		t.Fatalf("the work is %s after a timeout, want running", state)
	}
}

// A run that ends on its own leaves the work it started going.
func TestRemoteMessageRunNormalEndLeavesTheWorkItStarted(t *testing.T) {
	l := newLateRuns(t)
	run := sendRemoteLate(t, l, func(_ *remoteMessageRun, ctx context.Context) {
		l.register(t, ctx, "late_1")
	})
	if got := run.Result(); got.State != "done" {
		t.Fatalf("result = %+v, want done", got)
	}
	if got := l.driver.stopped(); len(got) != 0 {
		t.Fatalf("stops = %q, want none after a normal end", got)
	}
	if state := l.state(t, "late_1"); state != asyncmgr.StateRunning {
		t.Fatalf("the work is %s after a normal end, want running", state)
	}
}

// A stop that comes before the run has its liveRunStops entry is noted once the entry comes, and on
// that entry only: another run of the same profile keeps none.
func TestRemoteStopBeforeTheRunBeganIsNotedOnItsOwnEntry(t *testing.T) {
	var stops liveRunStops
	run := &remoteMessageRun{done: make(chan struct{}), stops: &stops}
	run.Stop("remote_stop")
	own := stops.begin("ref", "dev/p", "key-own")
	other := stops.begin("ref", "dev/p", "key-other")
	run.begun(own)
	if got := stops.end(own); got != "remote_stop" {
		t.Fatalf("own entry reason = %q, want remote_stop", got)
	}
	if got := stops.end(other); got != "" {
		t.Fatalf("other entry reason = %q, want none", got)
	}
	// A stop after the entry ended notes nothing.
	run.Stop("remote_stop")
	if stops.count() != 0 {
		t.Fatalf("entries left: %d", stops.count())
	}
}

// cascadeScript is the provider of a loop server for the multi-hop stop tests: dev/p1 (and a
// sub-agent of it) sends dev/p2 of b:s1 a message through the server's own entry without waiting,
// dev/p2 does the same to dev/p3 of a:s1, and then every run holds its next request (dev/p3 its
// first) until the request is cancelled. held and cancelled get the model of each held request.
type cascadeScript struct {
	held, cancelled chan string
}

func newCascadeScript() *cascadeScript {
	return &cascadeScript{held: make(chan string, 16), cancelled: make(chan string, 16)}
}

func (c *cascadeScript) serve(w http.ResponseWriter, r *http.Request, raw []byte) {
	var request struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &request)
	next := map[string]string{"model-p1": "remote:self-b/s1/dev/p2", "model-p2": "remote:self-a/s1/dev/p3"}[request.Model]
	if next == "" || strings.Contains(string(raw), "function_call_output") {
		c.held <- request.Model
		<-r.Context().Done()
		c.cancelled <- request.Model
		return
	}
	item := layoutCall("call-next", "profile_message", map[string]any{"profile": next, "message": "pass it on", "wait_ms": 0})
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []string{
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"r1","status":"completed","model":"gpt-test","output":[]}}`,
		"[DONE]",
	} {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

// await collects one model from ch for each of want, in any order, or fails after 20 s.
func (c *cascadeScript) await(t *testing.T, ch chan string, what string, want ...string) {
	t.Helper()
	var got []string
	deadline := time.After(20 * time.Second)
	for len(got) < len(want) {
		select {
		case model := <-ch:
			got = append(got, model)
		case <-deadline:
			t.Fatalf("%s: got %q, want %q", what, got, want)
		}
	}
	slices.Sort(got)
	sorted := slices.Clone(want)
	slices.Sort(sorted)
	if !slices.Equal(got, sorted) {
		t.Fatalf("%s: got %q, want %q", what, got, sorted)
	}
}

// startCascadeLoop is a loop server whose provider is a cascadeScript; subagent adds the relay
// agent, which may send profile_message.
func startCascadeLoop(t *testing.T, subagent bool) (*remoteWorkspaces, *cascadeScript) {
	t.Helper()
	script := newCascadeScript()
	loop := &remoteLoop{provider: script.serve, toolset: `{"native":{"profile_message":{},"async":{}},"mcp":{}}`}
	if subagent {
		loop.subagent = true
		loop.toolset = `{"native":{"profile_message":{},"async":{},"subagent":{"agents":{"relay":{"description":"Relays a message.","tools":["profile_message"]}}}},"mcp":{}}`
	}
	return startRemoteWorkspacesWith(t, loopRows(), loop), script
}

// Two hops of profile_message: a remote stop of dev/p1's run stops it, its handle's run dev/p2 on
// the next hop, and dev/p2's handle's run dev/p3 on the hop after that. Before AGENT-05 [remote]
// the stop of dev/p2's run reached the run alone and dev/p3 went on.
func TestRemoteStopCascadesThroughTwoProfileMessageHops(t *testing.T) {
	w, script := startCascadeLoop(t, false)
	status, body := w.call(t, "POST", remoteapi.Prefix+"/messages", remoteTestSecret, map[string]any{
		"session": "a:s1", "profile": "dev/p1", "message": "start", "request_id": "req-cas-00001"})
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, body)
	}
	id := body["id"].(string)
	script.await(t, script.held, "held", "model-p1", "model-p2", "model-p3")
	if status, body = w.call(t, "POST", remoteapi.Prefix+"/runs/"+id+"/stop", remoteTestSecret, nil); status != http.StatusOK {
		t.Fatalf("stop: %d %v", status, body)
	}
	script.await(t, script.cancelled, "cancelled", "model-p1", "model-p2", "model-p3")
	if done := w.waitDone(t, id); done["state"] != "stopped" {
		t.Fatalf("after stop: %v", done)
	}
}

// A user stop of a local run reaches across the hops too: dev/p1's handle stops dev/p2's run
// through the remote API, and that stop reaches dev/p3.
func TestUserStopCascadesThroughTwoRemoteProfileMessageHops(t *testing.T) {
	w, script := startCascadeLoop(t, false)
	run := "/api/sessions/a:s1/run?profile=" + url.QueryEscape("dev/p1")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = mainCall(t, w, http.MethodPost, run, `{"input":"start"}`)
	}()
	script.await(t, script.held, "held", "model-p1", "model-p2", "model-p3")
	if status, body := mainCall(t, w, http.MethodPost, "/api/sessions/a:s1/run/stop?profile="+url.QueryEscape("dev/p1"), `{}`); status != http.StatusOK {
		t.Fatalf("stop: %d %s", status, body)
	}
	script.await(t, script.cancelled, "cancelled", "model-p1", "model-p2", "model-p3")
	wg.Wait()
}

// A remote sub-agent whose child sends a message without waiting: a remote stop of the sub-agent
// stops the message's run dev/p2 on the next hop and dev/p2's handle's run dev/p3 after it.
func TestRemoteSubagentStopCascadesThroughTwoHops(t *testing.T) {
	w, script := startCascadeLoop(t, true)
	status, body := w.call(t, "POST", remoteapi.Prefix+"/subagents", remoteTestSecret, map[string]any{
		"session": "a:s1", "profile": "dev/p1", "agent": "relay", "task": "pass it on", "request_id": "req-cas-00002"})
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, body)
	}
	id := body["id"].(string)
	script.await(t, script.held, "held", "model-p1", "model-p2", "model-p3")
	if status, body = w.call(t, "POST", remoteapi.Prefix+"/runs/"+id+"/stop", remoteTestSecret, nil); status != http.StatusOK {
		t.Fatalf("stop: %d %v", status, body)
	}
	script.await(t, script.cancelled, "cancelled", "model-p1", "model-p2", "model-p3")
	if done := w.waitDone(t, id); done["state"] != "stopped" {
		t.Fatalf("after stop: %v", done)
	}
}

// mainCall is a request to the server's main API with the integration token.
func mainCall(t *testing.T, w *remoteWorkspaces, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(method, w.url+path, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := w.server.Client().Do(request)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(data)
}
