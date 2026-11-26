package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// listProfiles is ListProfiles for the run of owner, the way a tool call reaches it.
func listProfiles(m profileMessenger, owner, session string) (native.ProfileListResult, error) {
	return m.ListProfiles(context.Background(), tools.ExecutionContext{SessionKey: owner}, session)
}

func listedProfiles(list native.ProfileListResult) []string {
	names := make([]string, 0, len(list.Profiles))
	for _, entry := range list.Profiles {
		names = append(names, entry.Profile)
	}
	return names
}

func requireListClass(t *testing.T, label string, err error, class string) {
	t.Helper()
	var failure *native.ProfileListError
	if !errors.As(err, &failure) || failure.Class != class {
		t.Errorf("%s: %v, want class %s", label, err, class)
	}
}

// The session forms: empty is the caller's own, <session> one of its workspace, <workspace>/<session>
// one of the same process; each resolves to the session's own workspace and ID and lists the
// session's configured profiles.
func TestListProfilesSessionForms(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	for _, c := range []struct {
		name, owner, session string
		workspace, id        string
		profiles             []string
	}{
		{"own, empty", ownerA, "", "a", "s1", []string{"dev/base"}},
		{"own, bare", ownerA, "s1", "a", "s1", []string{"dev/base"}},
		{"own, qualified", ownerA, "a/s1", "a", "s1", []string{"dev/base"}},
		{"other workspace", ownerA, "b/s1", "b", "s1", []string{"dev/base", "review/reviewer"}},
		{"other workspace, other session", ownerA, "b/only-b", "b", "only-b", []string{"dev/base", "review/reviewer"}},
		{"same workspace, other session", accessNeighbour, "s1", "b", "s1", []string{"dev/base", "review/reviewer"}},
		{"own of another workspace's caller", ownerB, "", "b", "s1", []string{"dev/base", "review/reviewer"}},
		{"back to the first workspace", ownerB, "a/s1", "a", "s1", []string{"dev/base"}},
	} {
		list, err := listProfiles(m, c.owner, c.session)
		if err != nil || list.Workspace != c.workspace || list.Session != c.id || !slices.Equal(listedProfiles(list), c.profiles) {
			t.Errorf("%s: %+v, %v; want %s/%s %v", c.name, list, err, c.workspace, c.id, c.profiles)
		}
		for _, entry := range list.Profiles {
			if entry.Status != "" {
				t.Errorf("%s: %s has status %q with no registry", c.name, entry.Profile, entry.Status)
			}
		}
	}
}

// A caller that names no run of a local profile of an existing session, a session form that is
// not one of the three and a session that cannot be reached each fail by class; every session
// that is missing, not served, not listed or closed to the caller is the same class.
func TestListProfilesRefusals(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	for _, owner := range []string{"", "a:s1", "\x00dev/base", "a:s1\x00", remoteTranscriptCaller, "c:s1\x00dev/base", "a:ghost\x00dev/base", "a:s1\x00base"} {
		_, err := listProfiles(m, owner, "b/s1")
		requireListClass(t, "owner "+owner, err, native.ProfileListNoCaller)
	}
	for _, session := range []string{"a:s1", "b:s1", "local:b/s1", "remote:peer/s1", "s1/dev/base", "b/s1/dev/base", "a/", "/s1", " ", "-x", "b/-x", "s 1"} {
		_, err := listProfiles(m, ownerA, session)
		requireListClass(t, "session "+session, err, native.ProfileListInvalidSession)
	}
	for _, session := range []string{"ghost", "a/ghost", "b/ghost", "c/s1", "c/ghost", "only-b"} {
		_, err := listProfiles(m, ownerA, session)
		requireListClass(t, "session "+session, err, native.ProfileListNotFound)
	}
	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	for _, session := range []string{"b/s1", "b/only-b", "b/ghost", "ghost/s1"} {
		_, err := listProfiles(unlisted.messenger(), ownerA, session)
		requireListClass(t, "unlisted "+session, err, native.ProfileListNotFound)
	}
	// The failures of a closed session and a missing one are the same value, so nothing tells them apart.
	closed := startMessageWorkspaces(t, messageWorkspaceOptions{globalAccess: "none"})
	_, closedErr := listProfiles(closed.messenger(), ownerA, "b/s1")
	_, missingErr := listProfiles(closed.messenger(), ownerA, "b/ghost")
	var closedFailure, missingFailure *native.ProfileListError
	if !errors.As(closedErr, &closedFailure) || !errors.As(missingErr, &missingFailure) || *closedFailure != *missingFailure || closedErr.Error() != missingErr.Error() {
		t.Errorf("closed %v, missing %v: want the same failure", closedErr, missingErr)
	}
}

// The profiles listed are the ones whose access admits the caller: another session's profile that
// refuses it is left out, a session of which none admits it is not found, and the caller's own
// session lists what it may even when that is only its own profile.
func TestListProfilesKeepsOnlyAdmittedProfiles(t *testing.T) {
	cases := []struct {
		name    string
		options messageWorkspaceOptions
		owner   string
		session string
		want    []string // nil: not found
	}{
		{"default admits a local caller", messageWorkspaceOptions{}, ownerA, "b/s1", []string{"dev/base", "review/reviewer"}},
		{"a profile closed to the workspace", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"session"`)}, ownerA, "b/s1", []string{"dev/base"}},
		{"closed to other sessions", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"session"`)}, accessNeighbour, "s1", []string{"dev/base"}},
		{"open to other sessions", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"workspace"`)}, accessNeighbour, "s1", []string{"dev/base", "review/reviewer"}},
		{"closed to other workspaces", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"workspace"`)}, ownerA, "b/s1", []string{"dev/base"}},
		{"a peer profile leaves a closed one out", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)}, accessPeer, "", []string{"dev/base"}},
		{"the closed profile lists itself and its open neighbour", messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)}, "b:s1\x00review/reviewer", "", []string{"dev/base", "review/reviewer"}},
		{"nothing admitted is not found", messageWorkspaceOptions{globalAccess: "none"}, ownerA, "b/s1", nil},
		{"nothing admitted but the callers own", messageWorkspaceOptions{globalAccess: "none"}, ownerB, "", []string{"dev/base"}},
		{"nothing admitted in the own workspace", messageWorkspaceOptions{globalAccess: "none"}, accessNeighbour, "s1", nil},
	}
	for _, c := range cases {
		w := startMessageWorkspaces(t, c.options)
		list, err := listProfiles(w.messenger(), c.owner, c.session)
		if c.want == nil {
			requireListClass(t, c.name, err, native.ProfileListNotFound)
			continue
		}
		if err != nil || !slices.Equal(listedProfiles(list), c.want) {
			t.Errorf("%s: %v, %v; want %v", c.name, listedProfiles(list), err, c.want)
		}
	}
}

// The status of each profile is the one profile_info reports, read for the session's own
// reference; a sub-agent's run lists as the profile that started it.
func TestListProfilesCarriesTheRunStatus(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	var mu sync.Mutex
	var asked []string
	statuses := map[string]string{"b:s1\x00review/reviewer": "failed", "b:s1\x00dev/base": "running", "a:s1\x00dev/base": "completed"}
	m.resolver.SetRunStatus(func(reference, profile string) string {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, reference+"\x00"+profile)
		return statuses[reference+"\x00"+profile]
	})
	m.resolver.SetRunActive(func(string, string) bool { return false })
	m.resolver.profileQueues.queues = map[string]*targetQueue{"b:s1\x00review/reviewer": {waiting: []*profileMessageRun{{}}}}
	list, err := listProfiles(m, ownerA, "b/s1")
	want := []native.ProfileListEntry{{Profile: "dev/base", Status: "running"}, {Profile: "review/reviewer", Status: "queued"}}
	if err != nil || !slices.Equal(list.Profiles, want) {
		t.Fatalf("b/s1: %+v, %v; want %+v", list.Profiles, err, want)
	}
	list, err = listProfiles(m, ownerA, "")
	if err != nil || !slices.Equal(list.Profiles, []native.ProfileListEntry{{Profile: "dev/base", Status: "done"}}) {
		t.Fatalf("own: %+v, %v", list.Profiles, err)
	}
	for _, key := range asked {
		if key != "b:s1\x00dev/base" && key != "b:s1\x00review/reviewer" && key != "a:s1\x00dev/base" {
			t.Errorf("the registry was asked for %q", key)
		}
	}
	statuses["b:s1\x00review/reviewer"] = "aborted"
	m.resolver.profileQueues.queues = map[string]*targetQueue{}
	if list, _ := listProfiles(m, ownerA, "b/s1"); list.Profiles[1].Status != native.ProfileStatusStopped {
		t.Errorf("aborted: %+v", list.Profiles)
	}
	// A sub-agent run's session key is its starter's, so it lists as the starter does.
	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 2, ProcessOwner: "sub_0123abcd"}
	if list, err := m.ListProfiles(context.Background(), execution, "b/s1"); err != nil || len(list.Profiles) != 2 {
		t.Errorf("a sub-agent caller: %+v, %v", list, err)
	}
	// Without a registry no status is tracked.
	bare := w.messenger()
	bare.resolver.runStatus.Store(nil)
	bare.resolver.runActive.Store(nil)
	if list, err := listProfiles(bare, ownerA, "b/s1"); err != nil || list.Profiles[0].Status != "" {
		t.Errorf("no registry: %+v, %v", list.Profiles, err)
	}
}

// The remote API reports the status of the profiles it is asked about, for the session it
// resolves: only the tracked ones, and none for a session it does not serve.
func TestRemoteBackendProfileStatuses(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	m.resolver.SetRunStatus(func(reference, profile string) string {
		if reference == "b:s1" && profile == "dev/base" {
			return "completed"
		}
		return ""
	})
	m.resolver.SetRunActive(func(reference, profile string) bool { return reference == "b:s1" && profile == "review/reviewer" })
	backend := remoteBackend{resolver: w.service.resolver}
	got := backend.ProfileStatuses(context.Background(), "b:s1", []string{"dev/base", "review/reviewer", "dev/ghost"})
	if len(got) != 2 || got["dev/base"] != native.ProfileStatusDone || got["review/reviewer"] != native.ProfileStatusRunning {
		t.Fatalf("statuses = %v", got)
	}
	if got := backend.ProfileStatuses(context.Background(), "ghost", []string{"dev/base"}); len(got) != 0 {
		t.Fatalf("a missing session has statuses: %v", got)
	}
	if got := backend.ProfileStatuses(context.Background(), "a:s1", []string{"dev/base"}); len(got) != 0 {
		t.Fatalf("an untracked profile has statuses: %v", got)
	}
	if got := backend.ProfileStatuses(context.Background(), "b:s1", nil); len(got) != 0 {
		t.Fatalf("no profile asked: %v", got)
	}
	var _ interface {
		ProfileStatuses(context.Context, string, []string) map[string]string
	} = backend
}
