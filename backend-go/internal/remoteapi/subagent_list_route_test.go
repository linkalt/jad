package remoteapi

import (
	"context"
	"net/http"
	"testing"
)

type fakeSubagentListBackend struct {
	*fakeBackend
	asked []SubagentListRequest
}

func (b *fakeSubagentListBackend) ListSubagents(_ context.Context, request SubagentListRequest) (string, error) {
	b.asked = append(b.asked, request)
	return "agents of " + request.Profile, nil
}

func subagentListFixture(t *testing.T, rows string) (*fixture, *fakeSubagentListBackend) {
	t.Helper()
	backend := &fakeSubagentListBackend{fakeBackend: &fakeBackend{profiles: map[string][]string{"main": {"review/a", "dev/coder"}}}}
	return newFixture(t, tokens(t, rows), func(opts *Options) { opts.Backend = backend }), backend
}

func TestSubagentListRouteAnswersForAGrantedToken(t *testing.T) {
	f, backend := subagentListFixture(t, profileTokenRows(`"subagent"`, `"main/review/*"`))
	status, body := f.do(http.MethodGet, Prefix+"/subagents?session=main&profile=review/a", secretA, nil)
	if status != http.StatusOK || body["output"] != "agents of review/a" {
		t.Fatalf("list: %d %v", status, body)
	}
	if len(backend.asked) != 1 || bare(backend.asked[0].Session) != "main" || backend.asked[0].Profile != "review/a" {
		t.Fatalf("backend asked = %+v", backend.asked)
	}
}

func TestSubagentListRouteRefusalsNeverReachTheBackend(t *testing.T) {
	cases := map[string]struct {
		actions, globs, query string
		want                  int
	}{
		"no subagent action": {`"message"`, `"*/*/*"`, "session=main&profile=review/a", 403},
		"outside the globs":  {`"subagent"`, `"main/dev/*"`, "session=main&profile=review/a", 403},
		"other key":          {`"subagent"`, `"*/*/*"`, "session=main&profile=review/a&agent=x", 400},
		"bad profile":        {`"subagent"`, `"*/*/*"`, "session=main&profile=review", 400},
	}
	for name, c := range cases {
		f, backend := subagentListFixture(t, profileTokenRows(c.actions, c.globs))
		status, _ := f.do(http.MethodGet, Prefix+"/subagents?"+c.query, secretA, nil)
		if status != c.want {
			t.Fatalf("%s: status %d, want %d", name, status, c.want)
		}
		if len(backend.asked) != 0 {
			t.Fatalf("%s reached the backend: %+v", name, backend.asked)
		}
	}
}

// A backend without the optional interface answers 403, and POST is still the start route.
func TestSubagentListRouteNeedsTheOptionalBackend(t *testing.T) {
	f := newFixture(t, tokens(t, profileTokenRows(`"subagent"`, `"*/*/*"`)), func(opts *Options) {
		opts.Backend = &fakeBackend{profiles: map[string][]string{"main": {"review/a"}}}
	})
	if status, _ := f.do(http.MethodGet, Prefix+"/subagents?session=main&profile=review/a", secretA, nil); status != http.StatusForbidden {
		t.Fatalf("status %d, want 403", status)
	}
}
