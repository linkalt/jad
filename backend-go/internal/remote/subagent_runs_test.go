package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

// seen is what a test server saw of its requests.
type seenRequest struct {
	method, path, rawPath, query, hops string
}

func recordingServer(t *testing.T, status int, body string) (*httptest.Server, func() []seenRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []seenRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, seenRequest{r.Method, r.URL.Path, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get(HeaderHops)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, func() []seenRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]seenRequest(nil), seen...)
	}
}

// ListSubagentRuns is one GET to the subagent_runs route with the session and the profile in the
// query, and decodes the list with its flags and run entries.
func TestClientListSubagentRunsIsOneReadOnlyGet(t *testing.T) {
	server, requests := recordingServer(t, http.StatusOK, `{"session":"w:main","profile":"dev/coder","persisted":true,"ephemeral_exposed":false,"runs":[{"id":"sub_0123abcd","remote_run_id":"rr_0123456789abcdef","agent":"reviewer","status":"done","started_at":"2026-02-19T10:00:00Z","ended_at":"2026-02-19T10:01:00Z","resumed_from":"sub_00000001"}]}`)
	client := newClient(t, httpEntry(t, server))
	list, err := client.ListSubagentRuns(context.Background(), "w:main", "dev/coder", 2)
	if err != nil || !list.Persisted || list.EphemeralExposed || len(list.Runs) != 1 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	run := list.Runs[0]
	if run.ID != "sub_0123abcd" || run.RemoteRunID != "rr_0123456789abcdef" || run.Agent != "reviewer" || run.Status != "done" || run.ResumedFrom != "sub_00000001" || run.StartedAt == nil || run.EndedAt == nil || run.EndedAt.Sub(*run.StartedAt).Minutes() != 1 {
		t.Fatalf("run: %+v", run)
	}
	seen := requests()
	if len(seen) != 1 || seen[0].method != http.MethodGet || seen[0].path != "/api/remote/v1/subagent_runs" || seen[0].hops != "2" {
		t.Fatalf("requests %+v", seen)
	}
	if values, _ := url.ParseQuery(seen[0].query); values.Get("session") != "w:main" || values.Get("profile") != "dev/coder" || len(values) != 2 {
		t.Fatalf("query = %q; want session and profile only", seen[0].query)
	}
}

// SubagentRunInfo and SubagentRunTranscript put the run id in the path (escaped) and the selectors
// in the query; the transcript's session and profile are never taken from the selectors.
func TestClientSubagentRunReadsPutTheRunInThePathAndTheSelectorsInTheQuery(t *testing.T) {
	server, requests := recordingServer(t, http.StatusOK, `{"output":"text from the peer"}`)
	client := newClient(t, httpEntry(t, server))
	output, err := client.SubagentRunInfo(context.Background(), "w:main", "dev/coder", "sub_0123abcd", 1)
	if err != nil || output != "text from the peer" {
		t.Fatalf("info: %q, %v", output, err)
	}
	query := url.Values{"part": {"user", "assistant"}, "source": {"default"}, "cursor": {"abc"}, "session": {"w:other"}, "profile": {"x/y"}}
	if output, err = client.SubagentRunTranscript(context.Background(), "w:main", "dev/coder", "rr_0123456789abcdef", query, 1); err != nil || output != "text from the peer" {
		t.Fatalf("transcript: %q, %v", output, err)
	}
	// A run id with a slash or a space cannot leave its path segment.
	if _, err = client.SubagentRunInfo(context.Background(), "w:main", "dev/coder", "../profile x", 1); err != nil {
		t.Fatal(err)
	}
	seen := requests()
	if len(seen) != 3 {
		t.Fatalf("requests %+v", seen)
	}
	if seen[0].method != http.MethodGet || seen[0].path != "/api/remote/v1/subagent_runs/sub_0123abcd" {
		t.Fatalf("info request %+v", seen[0])
	}
	if seen[1].method != http.MethodGet || seen[1].path != "/api/remote/v1/subagent_runs/rr_0123456789abcdef/transcript" {
		t.Fatalf("transcript request %+v", seen[1])
	}
	values, _ := url.ParseQuery(seen[1].query)
	if values.Get("session") != "w:main" || values.Get("profile") != "dev/coder" || values.Get("source") != "default" || values.Get("cursor") != "abc" || len(values["part"]) != 2 || len(values["session"]) != 1 || len(values["profile"]) != 1 {
		t.Fatalf("transcript query = %q", seen[1].query)
	}
	if seen[2].rawPath != "/api/remote/v1/subagent_runs/..%2Fprofile%20x" {
		t.Fatalf("escaped path = %q", seen[2].rawPath)
	}
}

// A refusal of the peer carries its code, so the caller can tell a missing run, runs that are not
// exposed and a peer that does not have the route (its own 404 not_found) apart.
func TestClientSubagentRunsReportThePeersCodes(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		code   string
	}{
		{http.StatusNotFound, `{"error":"x","code":"no_run"}`, "no_run"},
		{http.StatusForbidden, `{"error":"x","code":"ephemeral_runs_hidden"}`, "ephemeral_runs_hidden"},
		{http.StatusNotFound, `{"error":"not found","code":"not_found"}`, "not_found"},
	} {
		server, _ := recordingServer(t, c.status, c.body)
		client := newClient(t, httpEntry(t, server))
		_, err := client.SubagentRunInfo(context.Background(), "w:main", "dev/coder", "sub_0123abcd", 1)
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != c.code || failure.Status != c.status {
			t.Fatalf("%s: %v", c.code, err)
		}
		if _, err = client.ListSubagentRuns(context.Background(), "w:main", "dev/coder", 1); !errors.As(err, &failure) || failure.Code != c.code {
			t.Fatalf("list %s: %v", c.code, err)
		}
	}
}
