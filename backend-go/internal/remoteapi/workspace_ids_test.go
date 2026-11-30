package remoteapi

import (
	"net/http"
	"slices"
	"sync"
	"testing"
)

// With Options.WorkspaceIDs the server asks for the served workspaces on every request: a
// workspace added while it runs is reached at once, the static Workspaces are not read, and a
// bare name stays the row's only while the row's workspace is the only one served.
func TestWorkspaceIDsCallbackReachesAWorkspaceAddedWhileTheServerRuns(t *testing.T) {
	var mu sync.Mutex
	served := []string{"a"}
	f, backend := scopeFixture(t, "c")
	f.server.options().WorkspaceIDs = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(served)
	}
	secretC := "tokenC_0123456789abcdef0123456789abcdef"
	if status, body := f.do("POST", Prefix+"/messages", secretC, message("s1", "dev/base", "req-ids-00001")); status != http.StatusNotFound || body["code"] != "no_session" {
		t.Fatalf("a row of a workspace not served yet: %d %v (the static Workspaces must not be read)", status, body)
	}
	rowA, rowC := Token{Workspace: "a", Profiles: []string{"s1/dev/*"}}, Token{Workspace: "c"}
	if !f.server.may(rowA)("s1/dev/base") {
		t.Fatal("on a server of a alone, a bare name is the row of a's")
	}

	mu.Lock()
	served = append(served, "c")
	mu.Unlock()
	if _, reference, ok := f.server.qualify(rowC, "s1"); !ok || reference != "c:s1" {
		t.Fatalf("qualify for the added workspace = %q %v", reference, ok)
	}
	if status, body := f.do("POST", Prefix+"/messages", secretC, message("s1", "dev/base", "req-ids-00002")); status != http.StatusAccepted {
		t.Fatalf("a row of the added workspace: %d %v", status, body)
	}
	if last := backend.messages[len(backend.messages)-1]; last.Session != "c:s1" {
		t.Fatalf("the backend was given %q", last.Session)
	}
	if f.server.may(rowA)("s1/dev/base") || !f.server.may(rowA)("a:s1/dev/base") {
		t.Fatal("on a server of several workspaces a bare name is no row's; a qualified one is")
	}
}

// Without the callback the server keeps the workspaces it was given.
func TestWorkspacesWithoutCallbackStayAsGiven(t *testing.T) {
	f, _ := scopeFixture(t, "a")
	if _, _, ok := f.server.qualify(Token{Workspace: "c"}, "s1"); ok {
		t.Fatal("a workspace the server was not given was reached")
	}
	if _, reference, ok := f.server.qualify(Token{Workspace: "a"}, "s1"); !ok || reference != "a:s1" {
		t.Fatalf("qualify = %q %v", reference, ok)
	}
}
