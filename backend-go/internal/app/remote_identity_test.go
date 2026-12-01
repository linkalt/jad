package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

// The resolver makes one identity, its hub compares remotes against it and its remote API answers it,
// so a remote entry that reaches this server under any address is known to be this machine.
func TestRemoteAPIAnswersTheIdentityTheResolverHubHolds(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	local := server.service.resolver.remotes.LocalIdentity()
	if len(local.ServerID) != 32 {
		t.Fatalf("the resolver's hub holds a server id: %+v", local)
	}

	request, _ := http.NewRequest(http.MethodGet, server.url+remoteapi.Prefix+"/identity", nil)
	request.Header.Set("Authorization", "Bearer "+remoteTestSecret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get(remote.HeaderServerID) != local.ServerID || response.Header.Get(remote.HeaderHostFingerprint) != local.HostFingerprint {
		t.Fatalf("identity: %d %v", response.StatusCode, response.Header)
	}

	// Through the real client and a hub with the same identity, as the server's own sessions see it.
	keyFile := filepath.Join(t.TempDir(), "peer-key.json")
	if err := os.WriteFile(keyFile, []byte(`{"kind":"remote_key","binding":"peer","token_env":"JAD_REMOTE_PEER"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := remote.Entry{Name: "peer", Workspace: "local", KeyName: "peer-key", KeyFile: keyFile, URL: server.url,
		Timeout: 5000, MaxResponseBytes: 1 << 20, MaxInFlight: 1, PollMs: 200, LostAfterMs: 1000}
	hub := remote.NewHubWithOptions(remote.HubOptions{Identity: local, Environment: func(string) string { return remoteTestSecret }})
	t.Cleanup(hub.Close)
	same, known, err := hub.Directory(t.TempDir()).SameHost(context.Background(), entry)
	if err != nil || !same || !known {
		t.Fatalf("this server reached by its url: same %v known %v err %v", same, known, err)
	}
	// Another server on this machine has its own id and the same fingerprint: still this machine.
	other := remote.NewServerIdentity()
	if other.ServerID == local.ServerID || (local.HostFingerprint != "" && !other.Matches(local)) {
		t.Fatalf("another server of this machine: %+v against %+v", other, local)
	}
}

// The identity reaches the server through remoteRuntime.options, so a reload keeps it.
func TestRemoteRuntimeOptionsCarryTheResolverIdentity(t *testing.T) {
	identity := remote.ServerIdentity{ServerID: "srv", HostFingerprint: "fp"}
	hub := remote.NewHubWithOptions(remote.HubOptions{Identity: identity})
	t.Cleanup(hub.Close)
	rt := &remoteRuntime{resolver: &Resolver{remotes: hub}}
	if options := rt.options(sessionfs.RemoteAPISettings{}, nil); options.ServerID != "srv" || options.HostFingerprint != "fp" {
		t.Fatalf("options: %q %q", options.ServerID, options.HostFingerprint)
	}
}
