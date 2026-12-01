package app

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remoteapi"
)

// AGENT-03 (design_unified_agent_runs.md §6, "Compatibility"): a remote caller on the version
// before X-Jad-Hops, tags and resume. It sends the smallest bodies of the first API (no hop
// header, no tags, no resume), and reads a run with the fields that API had. The server answers
// it as before, and what the newer API added is absent from a run that did not use it.

// olderRunView is the run view of the first remote API; a client of it ignores any other key.
type olderRunView struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Kind      string `json:"kind"`
	ElapsedMs int64  `json:"elapsed_ms"`
	Text      string `json:"text"`
	Cut       bool   `json:"cut"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Reason    string `json:"reason"`
}

// olderCall is a request of an older caller: only an Authorization header, no X-Jad-Hops. It
// returns the status, the body and the headers.
func olderCall(t *testing.T, s *remoteServer, method, path string, body any) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(data))
	}
	request, err := http.NewRequest(method, s.url+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+remoteTestSecret)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := s.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data, response.Header
}

// olderWait reads the run until it has ended, as an older client polling it does.
func olderWait(t *testing.T, s *remoteServer, id string) (olderRunView, map[string]json.RawMessage) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		status, data, _ := olderCall(t, s, http.MethodGet, remoteapi.Prefix+"/runs/"+id+"?wait_ms=2000", nil)
		if status != http.StatusOK {
			t.Fatalf("run status %d %s", status, data)
		}
		var view olderRunView
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(data, &view); err != nil || json.Unmarshal(data, &keys) != nil {
			t.Fatalf("view %s: %v", data, err)
		}
		if view.State != "running" {
			return view, keys
		}
	}
	t.Fatal("the run did not end")
	return olderRunView{}, nil
}

// assertOlderKeys fails when the view holds a key the first API did not have.
func assertOlderKeys(t *testing.T, keys map[string]json.RawMessage) {
	t.Helper()
	known := map[string]bool{"id": true, "state": true, "kind": true, "elapsed_ms": true, "text": true, "cut": true, "code": true, "message": true, "reason": true}
	for key := range keys {
		if !known[key] {
			t.Errorf("the view of an untagged, unresumed run holds %q, which the first API did not have", key)
		}
	}
}

// A message and a sub-agent started with the first API's bodies run and answer; the run is read
// by status and by result, and a stop of a finished run is a plain answer.
func TestOlderRemoteCallerStartsAndReadsMessageAndSubagentRuns(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	for name, c := range map[string]struct {
		path, kind, want string
		body             map[string]any
	}{
		"message": {"/messages", "message", "", map[string]any{"session": "demo", "profile": "dev/coder", "message": "hello", "request_id": "req-old-00001"}},
		"subagent": {"/subagents", "subagent", "the answer is 42", map[string]any{"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find the answer",
			"request_id": "req-old-00002"}},
	} {
		t.Run(name, func(t *testing.T) {
			status, data, _ := olderCall(t, server, http.MethodPost, remoteapi.Prefix+c.path, c.body)
			var started olderRunView
			if err := json.Unmarshal(data, &started); err != nil || status != http.StatusAccepted || started.ID == "" || started.Kind != c.kind {
				t.Fatalf("start: %d %s (%v)", status, data, err)
			}
			view, keys := olderWait(t, server, started.ID)
			if view.State != "done" || view.Text == "" || !strings.Contains(view.Text, c.want) || view.Kind != c.kind {
				t.Fatalf("view = %+v", view)
			}
			assertOlderKeys(t, keys)
			status, result, header := olderCall(t, server, http.MethodGet, remoteapi.Prefix+"/runs/"+started.ID+"/result", nil)
			if status != http.StatusOK || string(result) != view.Text || header.Get("X-Result-Bytes") == "" {
				t.Fatalf("result: %d %q (view text %q)", status, result, view.Text)
			}
			status, data, _ = olderCall(t, server, http.MethodPost, remoteapi.Prefix+"/runs/"+started.ID+"/stop", nil)
			var stopped olderRunView
			if err := json.Unmarshal(data, &stopped); err != nil || status != http.StatusOK || stopped.State != "done" {
				t.Fatalf("stop of a finished run: %d %s", status, data)
			}
		})
	}
}

// The first API's stop ends a sub-agent that is running.
func TestOlderRemoteCallerStopsARunningSubagent(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json"})
	f.provider.childBlocks = true
	f.provider.childEntered = make(chan struct{}, 4)
	f.provider.childRelease = make(chan struct{})
	t.Cleanup(func() { close(f.provider.childRelease) })
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	status, data, _ := olderCall(t, server, http.MethodPost, remoteapi.Prefix+"/subagents", map[string]any{
		"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find the answer", "request_id": "req-old-00003"})
	var started olderRunView
	if err := json.Unmarshal(data, &started); err != nil || status != http.StatusAccepted {
		t.Fatalf("start: %d %s", status, data)
	}
	select {
	case <-f.provider.childEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("the child never reached the provider")
	}
	if status, data, _ = olderCall(t, server, http.MethodPost, remoteapi.Prefix+"/runs/"+started.ID+"/stop", nil); status != http.StatusOK {
		t.Fatalf("stop: %d %s", status, data)
	}
	view, keys := olderWait(t, server, started.ID)
	if view.State != "stopped" {
		t.Fatalf("after stop: %+v", view)
	}
	assertOlderKeys(t, keys)
}

// What the first API refused it still refuses, with the same status and code, and a route it did
// not have answers not_found.
func TestOlderRemoteCallerBoundariesAreUnchanged(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json"})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	message := func(extra map[string]any) map[string]any {
		body := map[string]any{"session": "demo", "profile": "dev/coder", "message": "x", "request_id": "req-old-00004"}
		for key, value := range extra {
			body[key] = value
		}
		return body
	}
	for name, c := range map[string]struct {
		method, path string
		body         any
		status       int
		code         string
	}{
		"no request_id":             {http.MethodPost, "/messages", map[string]any{"session": "demo", "profile": "dev/coder", "message": "x"}, http.StatusBadRequest, "bad_request"},
		"unknown field":             {http.MethodPost, "/messages", message(map[string]any{"priority": 1}), http.StatusBadRequest, "bad_request"},
		"tags on a message":         {http.MethodPost, "/messages", message(map[string]any{"tags": []string{"x"}}), http.StatusBadRequest, "bad_request"},
		"resume on a message":       {http.MethodPost, "/messages", message(map[string]any{"resume": "sub_00000000"}), http.StatusBadRequest, "bad_request"},
		"unknown field on subagent": {http.MethodPost, "/subagents", map[string]any{"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "x", "request_id": "req-old-00005", "priority": 1}, http.StatusBadRequest, "bad_request"},
		"delete of a run":           {http.MethodDelete, "/runs/run_0000000000000000", nil, http.StatusNotFound, "not_found"},
		"a route it never had":      {http.MethodGet, "/runs", nil, http.StatusNotFound, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			status, data, _ := olderCall(t, server, c.method, remoteapi.Prefix+c.path, c.body)
			var answer struct{ Code string }
			_ = json.Unmarshal(data, &answer)
			if status != c.status || answer.Code != c.code {
				t.Fatalf("%d %s, want %d %s", status, data, c.status, c.code)
			}
		})
	}
	if n := len(f.provider.forModel("parent-model")) + len(f.provider.forModel("child-model")); n != 0 {
		t.Fatalf("a refused request ran a model (%d requests)", n)
	}
}
