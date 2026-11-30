package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remoteapi"
)

// remoteReload is the two-workspace layout server with its main listener attached
// (AttachRemoteListeners), as jad serve runs it, and server.remote_api off at start.
type remoteReload struct {
	*messageWorkspaces
	main  *httptest.Server
	table string
}

const remoteReloadSecret2 = "remote_SECRET2_0123456789abcdef01234567"

func startRemoteReload(t *testing.T, bound net.Addr) *remoteReload {
	t.Helper()
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	openToRemotes(t, w.service.resolver.currentRoots())
	main := httptest.NewUnstartedServer(nil)
	if bound == nil {
		bound = main.Listener.Addr()
	}
	if err := w.service.AttachRemoteListeners(bound, func(handler http.Handler) *http.Server { return &http.Server{Handler: handler} }); err != nil {
		t.Fatal(err)
	}
	main.Config.Handler = w.service.HandlersFor(Config{}).Main
	main.Start()
	t.Cleanup(main.Close)
	r := &remoteReload{messageWorkspaces: w, main: main, table: filepath.Join(t.TempDir(), "tokens.json")}
	r.writeTokens(t, tokenTable(workspaceRow("peer", remoteTestSecret, "a", fullGrant)))
	return r
}

func (r *remoteReload) writeTokens(t *testing.T, table string) {
	t.Helper()
	if err := os.WriteFile(r.table, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}
}

// setRemote writes server.remote_api into global.json; a nil settings removes server.
func (r *remoteReload) setRemote(t *testing.T, settings map[string]any) {
	t.Helper()
	if settings == nil {
		r.setGlobal(t, "server", nil)
		return
	}
	r.setGlobal(t, "server", map[string]any{"remote_api": settings})
}

func (r *remoteReload) reload(t *testing.T) (int, string) {
	t.Helper()
	return r.adminCall(t, http.MethodPost, "/api/workspaces/reload", "")
}

func (r *remoteReload) mustReload(t *testing.T) {
	t.Helper()
	if status, body := r.reload(t); status != http.StatusOK {
		t.Fatalf("reload: %d %s", status, body)
	}
}

// onTCP reports whether the main listener serves the remote API; when it does not, its remote
// routes must answer exactly as a route it never had.
func (r *remoteReload) onTCP(t *testing.T) bool {
	t.Helper()
	status, body := rawCall(t, r.main.URL+remoteapi.Prefix+"/profiles?session=s1", http.MethodGet)
	if status == http.StatusOK && strings.Contains(body, `"profiles"`) {
		return true
	}
	unknownStatus, unknownBody := rawCall(t, r.main.URL+"/api/remote/not-a-route", http.MethodGet)
	if status != http.StatusNotFound || status != unknownStatus || body != unknownBody {
		t.Fatalf("the remote route on TCP answered %d %q, an unknown route %d %q", status, body, unknownStatus, unknownBody)
	}
	return false
}

// onSocket reports whether the socket at path serves the remote API.
func onSocket(t *testing.T, path, secret string) bool {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	defer client.CloseIdleConnections()
	request, _ := http.NewRequest(http.MethodGet, "http://socket"+remoteapi.Prefix+"/profiles?session=s1", nil)
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode == http.StatusOK && strings.Contains(string(body), `"profiles"`)
}

// gone waits until nothing is at path: a socket that is no longer served is removed.
func gone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still there", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// socketDir is a short folder for sockets (sun_path is about 104 bytes).
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "jadrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// server.remote_api is turned on and off by a reload, by the route and by the automatic check
// of global.json, while a local run keeps going and ends normally.
func TestRemoteAPIReloadTurnsItOnAndOffWhileALocalRunGoes(t *testing.T) {
	r := startRemoteReload(t, nil)
	release := r.holdRun(t, "a:s1")
	if r.onTCP(t) {
		t.Fatal("the remote API is off at start")
	}
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	r.mustReload(t)
	if !r.onTCP(t) {
		t.Fatal("POST /api/workspaces/reload must turn the remote API on")
	}
	r.setRemote(t, map[string]any{"enabled": false, "tokens_file": r.table})
	r.mustReload(t)
	if r.onTCP(t) {
		t.Fatal("POST /api/workspaces/reload must turn the remote API off")
	}
	// The automatic check of global.json does the same.
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table, "max_hops": 2})
	forceLayoutCheck(r.service.resolver)
	r.service.resolver.WorkspaceIDs()
	if !r.onTCP(t) {
		t.Fatal("a changed global.json must turn the remote API on")
	}
	if !r.service.api.HasActiveRuns() {
		t.Fatal("the local run must keep going")
	}
	release()
	r.setRemote(t, nil)
	forceLayoutCheck(r.service.resolver)
	r.service.resolver.WorkspaceIDs()
	if r.onTCP(t) {
		t.Fatal("a changed global.json must turn the remote API off")
	}
}

// A change that keeps the remote API on keeps its runs: a remote run started before a new
// token table, hop limit and run timeout ends normally and answers its token, and the new row
// and limits apply at once.
func TestRemoteAPIReloadKeepsARemoteRunAndAppliesTheNewTokensAndLimits(t *testing.T) {
	r := startRemoteReload(t, nil)
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	r.mustReload(t)
	gate, reached := make(chan struct{}), make(chan struct{}, 1)
	r.mu.Lock()
	r.holdOn, r.gate, r.reached = "remote-hold", gate, reached
	r.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	peer := &remoteServer{url: r.main.URL, server: r.main}
	call := func(method, path, secret string, body any, headers ...string) (int, map[string]any) {
		return peer.call(t, method, path, secret, body, headers...)
	}
	status, started := call(http.MethodPost, remoteapi.Prefix+"/messages", remoteTestSecret, map[string]any{"session": "s1", "profile": "dev/base", "message": "remote-hold", "request_id": "req-reload-0001"})
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, started)
	}
	id := started["id"].(string)
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the remote run did not reach the provider")
	}

	rows := tokenTable(workspaceRow("peer", remoteTestSecret, "a", fullGrant), workspaceRow("peer2", remoteReloadSecret2, "a", fullGrant))
	second := filepath.Join(t.TempDir(), "tokens2.json")
	if err := os.WriteFile(second, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": second, "max_hops": 1, "run_timeout_ms": 120_000})
	r.mustReload(t)
	if got := time.Duration(r.service.remote.backend.runTimeout.Load()); got != 2*time.Minute {
		t.Fatalf("the run timeout of the next runs = %v", got)
	}
	if status, body := call(http.MethodGet, remoteapi.Prefix+"/runs/"+id, remoteTestSecret, nil); status != http.StatusOK || body["state"] != "running" {
		t.Fatalf("the remote run after the change: %d %v", status, body)
	}
	if status, body := call(http.MethodGet, remoteapi.Prefix+"/profiles?session=s1", remoteReloadSecret2, nil); status != http.StatusOK {
		t.Fatalf("the row of the new table: %d %v", status, body)
	}
	if status, body := call(http.MethodGet, remoteapi.Prefix+"/profiles?session=s1", remoteTestSecret, nil, remoteapi.HeaderHops, "2"); status != http.StatusLoopDetected {
		t.Fatalf("the new hop limit: %d %v", status, body)
	}
	close(gate)
	if status, body := call(http.MethodGet, remoteapi.Prefix+"/runs/"+id+"?wait_ms=20000", remoteTestSecret, nil); status != http.StatusOK || body["state"] != "done" {
		t.Fatalf("the remote run must end normally: %d %v", status, body)
	}
}

// listen_unix moves with a reload: off to a socket, a new mode, another socket, TCP, a socket
// again and off. A socket left is closed and its file removed; the TCP listener serves the
// remote routes only while no socket is set.
func TestRemoteAPIReloadMovesBetweenTheTCPListenerAndUnixSockets(t *testing.T) {
	r := startRemoteReload(t, nil)
	dir := socketDir(t)
	first, second := filepath.Join(dir, "a.sock"), filepath.Join(dir, "b.sock")
	settings := func(socket string, mode int) map[string]any {
		values := map[string]any{"enabled": true, "tokens_file": r.table}
		if socket != "" {
			values["listen_unix"], values["listen_unix_mode"] = socket, mode
		}
		return values
	}
	r.setRemote(t, settings(first, 0o600))
	if status, body := r.reload(t); status != http.StatusOK {
		t.Skipf("unix sockets unavailable: %d %s", status, body)
	}
	if !onSocket(t, first, remoteTestSecret) || r.onTCP(t) {
		t.Fatal("off to a socket: the socket alone serves the remote API")
	}
	r.setRemote(t, settings(first, 0o640))
	r.mustReload(t)
	if info, err := os.Lstat(first); err != nil || info.Mode().Perm() != 0o640 || !onSocket(t, first, remoteTestSecret) {
		t.Fatalf("a new mode of the same socket: %v %v", info, err)
	}
	r.setRemote(t, settings(second, 0o600))
	r.mustReload(t)
	gone(t, first)
	if !onSocket(t, second, remoteTestSecret) || r.onTCP(t) {
		t.Fatal("socket to socket: the new socket alone serves")
	}
	r.setRemote(t, settings("", 0))
	r.mustReload(t)
	gone(t, second)
	if !r.onTCP(t) {
		t.Fatal("socket to TCP: the TCP listener serves")
	}
	r.setRemote(t, settings(first, 0o600))
	r.mustReload(t)
	if !onSocket(t, first, remoteTestSecret) || r.onTCP(t) {
		t.Fatal("TCP to socket: the socket alone serves")
	}
	r.setRemote(t, map[string]any{"enabled": false})
	r.mustReload(t)
	gone(t, first)
	if r.onTCP(t) {
		t.Fatal("off: nothing serves")
	}
}

// SEC-17 holds for a reload: the remote API is not turned on, nor moved off its socket, onto a
// TCP listener bound to a non-loopback address without allow_insecure_tcp, nor onto a
// non-loopback server.host. The refused reload answers 400 and leaves everything as it was.
func TestRemoteAPIReloadRefusesACleartextNonLoopbackListener(t *testing.T) {
	r := startRemoteReload(t, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 8080})
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	if status, body := r.reload(t); status != http.StatusBadRequest || !strings.Contains(body, "not a loopback address") {
		t.Fatalf("turning it on at a non-loopback bound address: %d %s", status, body)
	}
	if r.onTCP(t) {
		t.Fatal("a refused reload must leave the remote API off")
	}
	socket := filepath.Join(socketDir(t), "r.sock")
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table, "listen_unix": socket})
	if status, body := r.reload(t); status != http.StatusOK {
		t.Skipf("unix sockets unavailable: %d %s", status, body)
	}
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	if status, body := r.reload(t); status != http.StatusBadRequest {
		t.Fatalf("socket to TCP at a non-loopback bound address: %d %s", status, body)
	}
	if !onSocket(t, socket, remoteTestSecret) || r.onTCP(t) {
		t.Fatal("a refused move must keep the socket")
	}
	// The operator's opt-in lets it on.
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table, "allow_insecure_tcp": true})
	r.mustReload(t)
	gone(t, socket)
	if !r.onTCP(t) {
		t.Fatal("allow_insecure_tcp must let the remote API on the TCP listener")
	}

	// A non-loopback server.host is refused the same way, whatever the bound address says.
	host := startRemoteReload(t, nil)
	host.service.remote.mu.Lock()
	host.service.remote.config.Host = "192.0.2.7"
	host.service.remote.mu.Unlock()
	host.setRemote(t, map[string]any{"enabled": true, "tokens_file": host.table})
	if status, body := host.reload(t); status != http.StatusBadRequest || !strings.Contains(body, "server.host") {
		t.Fatalf("turning it on with a non-loopback server.host: %d %s", status, body)
	}
	if host.onTCP(t) {
		t.Fatal("a refused reload must leave the remote API off")
	}
}

// A token table that does not load or a socket that cannot be opened fails the reload, by the
// route (400) and by the automatic check (kept as a failed layout): the remote API in force and
// the last good workspace layout stay.
func TestRemoteAPIReloadKeepsTheLastGoodStateWhenItCannotServe(t *testing.T) {
	r := startRemoteReload(t, nil)
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	r.mustReload(t)
	c := filepath.Join(filepath.Dir(r.a), "c")
	writeWorkspaceTestFile(t, filepath.Join(c, ".jad", "workspace.json"), `{}`)
	r.setGlobal(t, "workspaces", []any{map[string]any{"id": "a", "path": r.a}, map[string]any{"id": "b", "path": r.b}, map[string]any{"id": "c", "path": c}})
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": filepath.Join(t.TempDir(), "missing.json")})
	if status, body := r.reload(t); status != http.StatusBadRequest {
		t.Fatalf("a token table that does not load: %d %s", status, body)
	}
	if !r.onTCP(t) || !slices.Equal(r.listedWorkspaces(t), []string{"a", "b"}) {
		t.Fatal("the remote API and the workspaces in force must stay")
	}
	forceLayoutCheck(r.service.resolver)
	r.service.resolver.WorkspaceIDs()
	if failed, _ := r.failedLayoutState(); !failed || !r.onTCP(t) {
		t.Fatalf("the automatic check must keep the last good state (failed=%v)", failed)
	}
	if ids := r.service.resolver.WorkspaceIDs(); slices.Contains(ids, "c") {
		t.Fatalf("the refused layout is served: %v", ids)
	}

	notSocket := filepath.Join(socketDir(t), "file")
	if err := os.WriteFile(notSocket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table, "listen_unix": notSocket})
	if status, body := r.reload(t); status != http.StatusBadRequest || !strings.Contains(body, "not a socket") {
		t.Fatalf("a socket that cannot be opened: %d %s", status, body)
	}
	if !r.onTCP(t) || !slices.Equal(r.listedWorkspaces(t), []string{"a", "b"}) {
		t.Fatal("the remote API and the workspaces in force must stay")
	}
	r.setRemote(t, map[string]any{"enabled": true, "tokens_file": r.table})
	r.mustReload(t)
	if !r.onTCP(t) || !slices.Equal(r.listedWorkspaces(t), []string{"a", "b", "c"}) {
		t.Fatal("the fixed layout is served")
	}
}
