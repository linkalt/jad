package remoteapi

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

// statusBackend is a Backend that also reports profile statuses (ProfileStatusBackend). It
// records what it was asked about and answers the configured map as it is, unfiltered.
type statusBackend struct {
	*fakeBackend
	mu       sync.Mutex
	asked    [][]string
	sessions []string
	answer   map[string]string
}

func (b *statusBackend) ProfileStatuses(_ context.Context, session string, profiles []string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessions = append(b.sessions, session)
	b.asked = append(b.asked, append([]string(nil), profiles...))
	return b.answer
}

func newStatusFixture(t *testing.T, table *TokenTable, answer map[string]string) (*fixture, *statusBackend) {
	t.Helper()
	backend := &statusBackend{
		fakeBackend: &fakeBackend{profiles: map[string][]string{"main": {"review/a", "review/b", "dev/coder"}, "side": {"dev/coder"}}},
		answer:      answer,
	}
	f := newFixture(t, table, func(o *Options) { o.Backend = backend })
	return f, backend
}

// A Backend with ProfileStatusBackend adds statuses for the profiles the token may see, and only
// those: the backend is asked about the visible names, and a status it answers for a hidden
// profile, an empty status or a name nobody listed never reaches the client.
func TestProfilesListCarriesStatusesOfVisibleProfilesOnly(t *testing.T) {
	f, backend := newStatusFixture(t, defaultTable(t), map[string]string{
		"review/a":     "running",
		"review/b":     "",
		"dev/coder":    "failed",
		"review/ghost": "done",
	})
	status, body := f.do("GET", Prefix+"/profiles?session=main", secretA, nil)
	if status != 200 {
		t.Fatalf("profiles: %d %v", status, body)
	}
	if names, _ := body["profiles"].([]any); len(names) != 2 || names[0] != "review/a" || names[1] != "review/b" {
		t.Fatalf("profiles = %v", body["profiles"])
	}
	statuses, ok := body["statuses"].(map[string]any)
	if !ok || !reflect.DeepEqual(statuses, map[string]any{"review/a": "running"}) {
		t.Fatalf("statuses = %#v, want review/a running only", body["statuses"])
	}
	if !reflect.DeepEqual(backend.asked, [][]string{{"review/a", "review/b"}}) || !reflect.DeepEqual(backend.sessions, []string{"w:main"}) {
		t.Fatalf("the backend was asked %v about %v, want the visible names of the qualified session", backend.asked, backend.sessions)
	}
}

// A profile list with no status is an empty statuses object, not a missing key: the peer
// implements statuses and has none to report.
func TestProfilesListWithNoStatusIsAnEmptyObject(t *testing.T) {
	f, _ := newStatusFixture(t, defaultTable(t), nil)
	status, body := f.do("GET", Prefix+"/profiles?session=main", secretA, nil)
	statuses, ok := body["statuses"].(map[string]any)
	if status != 200 || !ok || len(statuses) != 0 {
		t.Fatalf("statuses = %d %#v", status, body)
	}
}

// A Backend without ProfileStatusBackend answers names only, as before: no statuses key.
func TestProfilesListWithoutStatusBackendHasNoStatusesKey(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	status, body := f.do("GET", Prefix+"/profiles?session=main", secretA, nil)
	if _, has := body["statuses"]; status != 200 || has {
		t.Fatalf("profiles: %d %v", status, body)
	}
}

// A missing session and a session none of whose profiles the token sees answer alike and never
// ask the backend for statuses.
func TestProfilesListHiddenSessionAsksNoStatuses(t *testing.T) {
	f, backend := newStatusFixture(t, defaultTable(t), map[string]string{"dev/coder": "running"})
	for _, session := range []string{"nope", "side"} {
		if status, body := f.do("GET", Prefix+"/profiles?session="+session, secretA, nil); status != 404 || body["code"] != "no_session" {
			t.Fatalf("%s: %d %v", session, status, body)
		}
	}
	if len(backend.asked) != 0 {
		t.Fatalf("statuses were asked for a hidden session: %v", backend.asked)
	}
}

// The profile action opens the profile list, as the message, subagent and transcripts actions
// do; an action that is none of them does not.
func TestProfilesListIsOpenToTheProfileAction(t *testing.T) {
	table := tokens(t, fmt.Sprintf(`{"tokens":[
 {"id":"lister","sha256":%q,"profiles":["main/review/*"],"actions":["profile"]},
 {"id":"stopper","sha256":%q,"profiles":["main/review/*"],"actions":["status","stop"]}]}`, hashOf(secretA), hashOf(secretB)))
	f, _ := newStatusFixture(t, table, map[string]string{"review/a": "queued"})
	status, body := f.do("GET", Prefix+"/profiles?session=main", secretA, nil)
	if statuses, _ := body["statuses"].(map[string]any); status != 200 || statuses["review/a"] != "queued" {
		t.Fatalf("a profile-action token: %d %v", status, body)
	}
	if status, _ := f.do("GET", Prefix+"/profiles?session=main", secretB, nil); status != 403 {
		t.Fatalf("a status/stop token: %d, want 403", status)
	}
}
