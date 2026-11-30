package remoteapi

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunsBackend answers the sub-agent run routes with canned values and records the requests.
type fakeRunsBackend struct {
	*fakeBackend
	mu          sync.Mutex
	lists       []SubagentRunsRequest
	infos       []SubagentRunRequest
	transcripts []SubagentRunTranscriptRequest
	list        SubagentRunList
	err         error
}

func (b *fakeRunsBackend) ListSubagentRuns(_ context.Context, request SubagentRunsRequest) (SubagentRunList, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists = append(b.lists, request)
	return b.list, b.err
}

func (b *fakeRunsBackend) InspectSubagentRun(_ context.Context, request SubagentRunRequest) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.infos = append(b.infos, request)
	return "subagent id: " + request.ID, b.err
}

func (b *fakeRunsBackend) SubagentRunTranscript(_ context.Context, request SubagentRunTranscriptRequest) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.transcripts = append(b.transcripts, request)
	return "transcript of " + request.ID, b.err
}

func (b *fakeRunsBackend) asked() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.lists) + len(b.infos) + len(b.transcripts)
}

const runsPath = Prefix + "/subagent_runs"

func runsFixture(t *testing.T, rows string) (*fixture, *fakeRunsBackend) {
	t.Helper()
	backend := &fakeRunsBackend{fakeBackend: &fakeBackend{profiles: map[string][]string{"main": {"review/a", "dev/coder"}}}}
	return newFixture(t, tokens(t, rows), func(opts *Options) { opts.Backend = backend }), backend
}

// A token with the profile action lists and inspects the runs of a profile it reaches; the backend
// is asked with the token's workspace qualified session, and a list that is empty is [] and not null.
func TestSubagentRunsRoutesAnswerForAGrantedToken(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"profile"`, `"main/review/*"`))
	started := time.Date(2026, 2, 19, 10, 0, 0, 0, time.UTC)
	backend.list = SubagentRunList{Session: "w:main", Profile: "review/a", Persisted: true, EphemeralExposed: false,
		Runs: []SubagentRun{{ID: "sub_0123abcd", RemoteRunID: "rr_0123456789abcdef", Agent: "reviewer", Status: "done", StartedAt: &started}}}
	status, body := f.do(http.MethodGet, runsPath+"?session=main&profile=review/a", secretA, nil)
	if status != http.StatusOK || body["persisted"] != true || body["ephemeral_exposed"] != false {
		t.Fatalf("list: %d %v", status, body)
	}
	runs := body["runs"].([]any)
	run := runs[0].(map[string]any)
	if len(runs) != 1 || run["id"] != "sub_0123abcd" || run["remote_run_id"] != "rr_0123456789abcdef" || run["status"] != "done" || run["started_at"] != "2026-02-19T10:00:00Z" {
		t.Fatalf("run: %v", run)
	}
	for key := range run {
		switch key {
		case "id", "remote_run_id", "agent", "status", "started_at", "ended_at", "resumed_from":
		default:
			t.Fatalf("a run entry has the key %q, which is not part of the contract", key)
		}
	}
	if len(backend.lists) != 1 || backend.lists[0].Session != testWorkspace+":main" || backend.lists[0].Profile != "review/a" || backend.lists[0].ExposeEphemeral {
		t.Fatalf("backend asked %+v", backend.lists)
	}

	backend.list = SubagentRunList{Session: "w:main", Profile: "review/a"}
	if status, body = f.do(http.MethodGet, runsPath+"?session=main&profile=review/a", secretA, nil); status != http.StatusOK {
		t.Fatalf("empty list: %d %v", status, body)
	}
	if runs, ok := body["runs"].([]any); !ok || len(runs) != 0 {
		t.Fatalf("an empty list is [], got %#v", body["runs"])
	}

	status, body = f.do(http.MethodGet, runsPath+"/sub_0123abcd?session=main&profile=review/a", secretA, nil)
	if status != http.StatusOK || body["output"] != "subagent id: sub_0123abcd" || len(backend.infos) != 1 || backend.infos[0].ID != "sub_0123abcd" || backend.infos[0].Profile != "review/a" {
		t.Fatalf("inspect: %d %v %+v", status, body, backend.infos)
	}
}

// The list and the inspection need the profile action; the transcript needs the transcripts action
// and nothing else. A refused token never reaches the backend.
func TestSubagentRunsRoutesNeedTheirActions(t *testing.T) {
	const query = "?session=main&profile=review/a"
	profileOnly, backend := runsFixture(t, profileTokenRows(`"profile"`, `"*/*/*"`))
	if status, _ := profileOnly.do(http.MethodGet, runsPath+"/sub_0123abcd/transcript"+query, secretA, nil); status != http.StatusForbidden {
		t.Fatalf("a profile token reads a transcript: %d", status)
	}
	if status, _ := profileOnly.do(http.MethodGet, runsPath+query, secretA, nil); status != http.StatusOK {
		t.Fatalf("a profile token lists: %d", status)
	}
	if backend.asked() != 1 {
		t.Fatalf("backend asked %d times, want only the list", backend.asked())
	}
	transcriptsOnly, backend := runsFixture(t, profileTokenRows(`"transcripts"`, `"*/*/*"`))
	for _, path := range []string{runsPath + query, runsPath + "/sub_0123abcd" + query} {
		if status, _ := transcriptsOnly.do(http.MethodGet, path, secretA, nil); status != http.StatusForbidden {
			t.Fatalf("a transcripts token on %s: %d", path, status)
		}
	}
	status, body := transcriptsOnly.do(http.MethodGet, runsPath+"/sub_0123abcd/transcript"+query, secretA, nil)
	if status != http.StatusOK || body["output"] != "transcript of sub_0123abcd" || backend.asked() != 1 {
		t.Fatalf("transcript: %d %v, backend asked %d", status, body, backend.asked())
	}
	none, backend := runsFixture(t, profileTokenRows(`"message"`, `"*/*/*"`))
	for _, path := range []string{runsPath + query, runsPath + "/sub_0123abcd" + query, runsPath + "/sub_0123abcd/transcript" + query} {
		if status, _ := none.do(http.MethodGet, path, secretA, nil); status != http.StatusForbidden {
			t.Fatalf("a message token on %s: %d", path, status)
		}
	}
	if status, _ := none.do(http.MethodGet, runsPath+query, secretB, nil); status != http.StatusUnauthorized || backend.asked() != 0 {
		t.Fatalf("no token: %d, asked %d", status, backend.asked())
	}
}

// Every query key is checked before the backend is asked: an unknown key, a repeated or missing
// session or profile, a run id of no known shape, and for the list and the inspection every
// transcript selector.
func TestSubagentRunsRoutesRefuseBadQueries(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"profile","transcripts"`, `"*/*/*"`))
	const target = "session=main&profile=review/a"
	for _, path := range []string{
		runsPath + "?" + target + "&limit=5",
		runsPath + "?" + target + "&cursor=x",
		runsPath + "/sub_0123abcd?" + target + "&source=default",
		runsPath + "/sub_0123abcd/transcript?" + target + "&limit=5",
		runsPath + "/sub_0123abcd/transcript?" + target + "&cursor=a&cursor=b",
		runsPath + "?session=main",
		runsPath + "?profile=review/a",
		runsPath + "?session=main&session=other&profile=review/a",
		runsPath + "?session=main&profile=review",
		runsPath + "?session=main&profile=review/../a",
		runsPath + "/sub_zzzzzzzz?" + target,
		runsPath + "/sub_0123abc?" + target,
		runsPath + "/rr_0123?" + target,
		runsPath + "/%2e%2e?" + target,
		runsPath + "/sub_0123abcd/transcript?session=main&profile=review/a&part=" + strings.Repeat("x", transcriptValueMax+1),
	} {
		if status, body := f.do(http.MethodGet, path, secretA, nil); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %v, want 400", path, status, body)
		}
	}
	if backend.asked() != 0 {
		t.Fatalf("a bad query reached the backend: %d", backend.asked())
	}
	// The run routes are read-only and their shape is fixed.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if status, _ := f.do(method, runsPath+"/sub_0123abcd?"+target, secretA, nil); status != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", method, status)
		}
	}
	if status, _ := f.do(http.MethodGet, runsPath+"/sub_0123abcd/stop?"+target, secretA, nil); status != http.StatusNotFound {
		t.Fatalf("an unknown sub-route: %d", status)
	}
	if backend.asked() != 0 {
		t.Fatalf("a refused route reached the backend: %d", backend.asked())
	}
}

// The token's workspace and globs decide what it sees before the backend is asked, and a profile the
// globs do not reach answers exactly as a profile that does not exist, so ephemeral runs of a
// profile a token may not see are not told apart from none.
func TestSubagentRunsRoutesHideWhatTheTokenDoesNotReach(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"profile","transcripts"`, `"main/review/*"`))
	backend.err = ErrEphemeralRunsHidden
	query := "?session=main&profile=dev/coder"
	var answers []map[string]any
	for _, path := range []string{runsPath + query, runsPath + "/sub_0123abcd" + query, runsPath + "/sub_0123abcd/transcript" + query} {
		status, body := f.do(http.MethodGet, path, secretA, nil)
		if status != http.StatusNotFound || body["code"] != "unknown_target" {
			t.Fatalf("%s: %d %v, want 404 unknown_target", path, status, body)
		}
		answers = append(answers, body)
	}
	// A profile that is not in the session answers the same.
	backend.err = ErrUnknownTarget
	if status, body := f.do(http.MethodGet, runsPath+"?session=main&profile=review/ghost", secretA, nil); status != http.StatusNotFound || body["code"] != answers[0]["code"] || body["error"] != answers[0]["error"] {
		t.Fatalf("a missing profile: %d %v, want the same as %v", status, body, answers[0])
	}
	if len(backend.lists) != 1 || len(backend.infos)+len(backend.transcripts) != 0 {
		t.Fatalf("a profile outside the globs reached the backend: %+v %+v %+v", backend.lists, backend.infos, backend.transcripts)
	}
	// A session of another workspace is no session, qualified or not.
	for _, session := range []string{"other:main", "other%3Amain"} {
		if status, body := f.do(http.MethodGet, runsPath+"?session="+session+"&profile=review/a", secretA, nil); status != http.StatusNotFound || body["code"] != "no_session" {
			t.Fatalf("session %s: %d %v", session, status, body)
		}
	}
	if len(backend.lists) != 1 {
		t.Fatalf("another workspace reached the backend: %+v", backend.lists)
	}
}

// What the backend refuses is told by its class: no such run, runs that are not exposed, policy, a
// session, a refusal with its own code.
func TestSubagentRunsRoutesMapBackendErrors(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"profile","transcripts"`, `"*/*/*"`))
	const query = "?session=main&profile=review/a"
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrNoRun, http.StatusNotFound, "no_run"},
		{ErrEphemeralRunsHidden, http.StatusForbidden, "ephemeral_runs_hidden"},
		{ErrForbidden, http.StatusForbidden, "forbidden"},
		{ErrUnknownTarget, http.StatusNotFound, "unknown_target"},
		{ErrNoSession, http.StatusNotFound, "no_session"},
		{&Refusal{Code: "invalid_cursor", Message: "that cursor is not one this run gave"}, http.StatusBadRequest, "invalid_cursor"},
		{context.DeadlineExceeded, http.StatusInternalServerError, "internal"},
	} {
		backend.err = c.err
		for _, path := range []string{runsPath + query, runsPath + "/sub_0123abcd" + query, runsPath + "/sub_0123abcd/transcript" + query} {
			status, body := f.do(http.MethodGet, path, secretA, nil)
			if status != c.status || body["code"] != c.code {
				t.Fatalf("%v on %s: %d %v, want %d %s", c.err, path, status, body, c.status, c.code)
			}
			if c.code == "internal" && strings.Contains(body["error"].(string), "deadline") {
				t.Fatalf("an internal error is not shown: %v", body)
			}
		}
	}
	if status, body := f.do(http.MethodGet, runsPath+"/sub_0123abcd"+query, secretA, nil); status != http.StatusInternalServerError {
		t.Fatalf("%d %v", status, body)
	}
}

// A transcript read forwards the selectors the profile_transcript route takes (without session and
// profile, which are the target) and a cursor alone, and takes the run id from the path.
func TestSubagentRunTranscriptForwardsTheSelectors(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"transcripts"`, `"*/*/*"`))
	status, _ := f.do(http.MethodGet, runsPath+"/rr_0123456789abcdef/transcript?session=main&profile=review/a&source=default&part=user&part=assistant&search=needle&turn_part=user&get_part=1.1", secretA, nil)
	if status != http.StatusOK || len(backend.transcripts) != 1 {
		t.Fatalf("transcript: %d %+v", status, backend.transcripts)
	}
	got := backend.transcripts[0]
	if got.ID != "rr_0123456789abcdef" || got.Profile != "review/a" || got.Session != testWorkspace+":main" {
		t.Fatalf("target %+v", got)
	}
	if _, has := got.Arguments["profile"]; has || got.Arguments["source"] != "default" || len(got.Arguments["part"].([]any)) != 2 || got.Arguments["search"].([]any)[0] != "needle" || got.Arguments["get_part"].([]any)[0] != "1.1" {
		t.Fatalf("arguments %#v", got.Arguments)
	}
	if _, has := got.Arguments["session"]; has {
		t.Fatalf("session is the target, not a selector: %#v", got.Arguments)
	}
	if status, _ = f.do(http.MethodGet, runsPath+"/sub_0123abcd/transcript?session=main&profile=review/a&cursor=abc", secretA, nil); status != http.StatusOK || len(backend.transcripts) != 2 {
		t.Fatalf("cursor read: %d", status)
	}
	if args := backend.transcripts[1].Arguments; len(args) != 1 || args["cursor"] != "abc" {
		t.Fatalf("a cursor alone: %#v", args)
	}
}

// expose_ephemeral_runs is read on every request, so Reconfigure turns it on and off for the next
// one; the backend is asked with the value in force.
func TestSubagentRunsRoutesFollowReconfigureOfExposeEphemeralRuns(t *testing.T) {
	f, backend := runsFixture(t, profileTokenRows(`"profile","transcripts"`, `"*/*/*"`))
	table := f.server.options().Tokens
	const query = "?session=main&profile=review/a"
	paths := []string{runsPath + query, runsPath + "/sub_0123abcd" + query, runsPath + "/sub_0123abcd/transcript" + query}
	seen := func() []bool {
		var values []bool
		for _, request := range backend.lists {
			values = append(values, request.ExposeEphemeral)
		}
		for _, request := range backend.infos {
			values = append(values, request.ExposeEphemeral)
		}
		for _, request := range backend.transcripts {
			values = append(values, request.ExposeEphemeral)
		}
		return values
	}
	for _, expose := range []bool{false, true, false} {
		if err := f.server.Reconfigure(Options{Tokens: table, ExposeEphemeralRuns: expose}); err != nil {
			t.Fatal(err)
		}
		backend.lists, backend.infos, backend.transcripts = nil, nil, nil
		for _, path := range paths {
			if status, _ := f.do(http.MethodGet, path, secretA, nil); status != http.StatusOK {
				t.Fatalf("%s: %d", path, status)
			}
		}
		values := seen()
		if len(values) != 3 || values[0] != expose || values[1] != expose || values[2] != expose {
			t.Fatalf("expose_ephemeral_runs = %v: backend saw %v", expose, values)
		}
	}
}

// The profile route is untouched by the run routes: it still takes session and profile alone, so a
// remote cannot name a run there, and a backend without the run routes refuses them.
func TestProfileRouteStaysStrictAndARunlessBackendRefusesTheRunRoutes(t *testing.T) {
	f, backend := profileRouteFixture(t, profileTokenRows(`"profile","transcripts"`, `"*/*/*"`))
	for _, query := range []string{"session=main&profile=review/a&subagent=sub_0123abcd", "session=main&profile=review/a&id=sub_0123abcd"} {
		if status, _ := f.do(http.MethodGet, Prefix+"/profile?"+query, secretA, nil); status != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", query, status)
		}
	}
	if len(backend.asked) != 0 {
		t.Fatalf("a refused key reached the backend: %+v", backend.asked)
	}
	for _, path := range []string{runsPath, runsPath + "/sub_0123abcd", runsPath + "/sub_0123abcd/transcript"} {
		if status, _ := f.do(http.MethodGet, path+"?session=main&profile=review/a", secretA, nil); status != http.StatusForbidden {
			t.Fatalf("a backend without run routes on %s: %d, want 403", path, status)
		}
	}
}
