package app

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

func TestLoadConfigAppliesRootSettingsAndEnvironmentOverrides(t *testing.T) {
	cwd := t.TempDir()
	setting := `{"session_roots":[{"id":"work","path":"sessions"}],"server":{"host":"127.0.0.1","port":8789,"max_body_bytes":8192,"run_state_retention_ms":0,"tool_stream_interval_ms":17,"sse_max_buffered_bytes":4096,"allowed_origins":["https://ui.example.test"]}}`
	global := writeWorkspaceSetting(t, cwd, setting)
	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir: cwd,
		GlobalDir:  global,
		Environment: map[string]string{
			"JAD_API_TOKEN": integrationAPIToken,
			"HOST":          "localhost",
			"PORT":          "0",
		},
	})
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if config.Host != "localhost" || config.Port != 0 {
		t.Errorf("listener settings = %q:%d", config.Host, config.Port)
	}
	if len(config.Roots) != 1 || config.Roots[0].ID != "work" {
		t.Errorf("roots = %+v", config.Roots)
	}
	if config.HTTP.APIToken != integrationAPIToken || config.HTTP.MaxBodyBytes != 8192 || config.HTTP.RunStateRetention != 0 || !config.HTTP.AllowZeroRunStateRetention {
		t.Errorf("HTTP settings = %+v", config.HTTP)
	}
	if config.HTTP.MaxConcurrentRuns != 64 {
		t.Errorf("max concurrent runs = %d, want the default 64", config.HTTP.MaxConcurrentRuns)
	}
	if config.HTTP.RunStateMaxFinished != 256 || config.HTTP.RunStateMaxBytes != 32<<20 {
		t.Errorf("finished run caps = %d runs, %d bytes; want the defaults 256 and 32 MiB", config.HTTP.RunStateMaxFinished, config.HTTP.RunStateMaxBytes)
	}
	if config.HTTP.ToolStreamInterval != 17*time.Millisecond {
		t.Errorf("tool stream interval = %s, want 17ms", config.HTTP.ToolStreamInterval)
	}
	if _, hasToken := config.Environment[apiTokenEnvironmentName]; hasToken {
		t.Error("API authentication token was retained in the session environment")
	}
	if len(config.HTTP.AllowedOrigins) != 1 || config.HTTP.AllowedOrigins[0] != "https://ui.example.test" {
		t.Errorf("allowed origins = %#v", config.HTTP.AllowedOrigins)
	}
}

func TestLoadConfigRejectsInvalidPortAndServiceRequiresToken(t *testing.T) {
	cwd := t.TempDir()
	global := writeWorkspaceSetting(t, cwd, `{}`)
	if _, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir:  cwd,
		GlobalDir:   global,
		Environment: map[string]string{"PORT": "invalid"},
	}); err == nil {
		t.Fatal("LoadConfig(PORT=invalid) succeeded")
	}
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("LoadConfig(defaults) error = %v", err)
	}
	if _, err := NewService(config); err == nil {
		t.Fatal("NewService() without JAD_API_TOKEN succeeded")
	}
}

func TestLoadConfigRejectsLegacyAPITokenName(t *testing.T) {
	cwd := t.TempDir()
	global := writeWorkspaceSetting(t, cwd, `{}`)
	_, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"AGENT_API_TOKEN": integrationAPIToken}})
	if err == nil || !strings.Contains(err.Error(), "JAD_API_TOKEN") || !strings.Contains(err.Error(), "AGENT_API_TOKEN") {
		t.Fatalf("LoadConfig(legacy token only) error = %v, want one naming both variables", err)
	}
	if _, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"AGENT_API_TOKEN": "old", "JAD_API_TOKEN": integrationAPIToken}}); err != nil {
		t.Fatalf("LoadConfig(both set) error = %v, want success", err)
	}
}

func TestLoadConfigPassesMaxConcurrentRunsToTheHTTPConfig(t *testing.T) {
	cwd := t.TempDir()
	setting := `{"session_roots":[{"id":"work","path":"sessions"}],"server":{"max_concurrent_runs":7}}`
	global := writeWorkspaceSetting(t, cwd, setting)
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken}})
	if err != nil {
		t.Fatal(err)
	}
	if config.HTTP.MaxConcurrentRuns != 7 {
		t.Fatalf("HTTP.MaxConcurrentRuns = %d, want 7 from server.max_concurrent_runs", config.HTTP.MaxConcurrentRuns)
	}
}

func TestLoadConfigPassesTheFinishedRunCapsToTheHTTPConfig(t *testing.T) {
	cwd := t.TempDir()
	setting := `{"session_roots":[{"id":"work","path":"sessions"}],"server":{"max_concurrent_runs":0,"run_state_max_finished":9,"run_state_max_bytes":4096}}`
	global := writeWorkspaceSetting(t, cwd, setting)
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken}})
	if err != nil {
		t.Fatal(err)
	}
	if config.HTTP.MaxConcurrentRuns != 0 || config.HTTP.RunStateMaxFinished != 9 || config.HTTP.RunStateMaxBytes != 4096 {
		t.Fatalf("HTTP caps = %d concurrent, %d finished, %d bytes; want 0, 9 and 4096", config.HTTP.MaxConcurrentRuns, config.HTTP.RunStateMaxFinished, config.HTTP.RunStateMaxBytes)
	}
}

func TestLoadConfigPassesMaxLeafCallsToTheConfig(t *testing.T) {
	cwd := t.TempDir()
	setting := `{"session_roots":[{"id":"work","path":"sessions"}],"server":{"max_leaf_calls":9}}`
	global := writeWorkspaceSetting(t, cwd, setting)
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken}})
	if err != nil {
		t.Fatal(err)
	}
	if config.MaxLeafCalls != 9 {
		t.Fatalf("MaxLeafCalls = %d, want 9 from server.max_leaf_calls", config.MaxLeafCalls)
	}
}

// The remote API's bearer token travels in clear text over TCP, so its listener names one
// address: the default loopback, or the VPN address a peer reaches. Every spelling of "every
// interface" is refused, and so is anything that is not an address or a plain hostname; with
// listen_unix set nothing answers on TCP, so any host is fine.
func TestLoadConfigRefusesAWildcardHostForTheRemoteAPI(t *testing.T) {
	cwd := t.TempDir()
	global := ""
	writeSetting := func(body string) {
		t.Helper()
		global = writeWorkspaceSetting(t, cwd, body)
	}
	load := func(host string) (Config, error) {
		return LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "HOST": host}})
	}
	refused := func(host, body string) {
		t.Helper()
		writeSetting(body)
		_, err := load(host)
		if err == nil || !strings.Contains(err.Error(), "server.host must name the one address") {
			t.Errorf("host %q: %v", host, err)
		}
	}
	accepted := func(host, body string) {
		t.Helper()
		writeSetting(body)
		config, err := load(host)
		if err != nil || config.Host != strings.TrimSpace(host) {
			t.Errorf("host %q: %+v %v", host, config.Host, err)
		}
	}
	tcpOnly := `{"session_roots":[],"server":{"remote_api":{"enabled":true,"tokens_file":"tokens.json"}}}`
	socketOnly := `{"session_roots":[],"server":{"remote_api":{"enabled":true,"tokens_file":"tokens.json","listen_unix":"/run/jad/remote.sock"}}}`
	wildcards := []string{"", "0.0.0.0", "::", "[::]", "0:0:0:0:0:0:0:0", "::0", "[::0]", "::ffff:0.0.0.0",
		"[::ffff:0.0.0.0]", "::%eth0", "0.0.0.0.", " [::] ", "0", "0.0", "0x0", "00", "0.0.0", "127.1", "0x7f.1", "1.2-3"}
	for _, host := range wildcards {
		refused(host, tcpOnly)
	}
	// Neither an address nor a plain hostname: the resolver would decide, so it is refused.
	for _, host := range []string{"*", "-bad", "trailing-", "a..b", "host:8787", "http://x"} {
		refused(host, tcpOnly)
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost", "[::1]", "foo.localhost", "LOCALHOST"} {
		accepted(host, tcpOnly)
	}
	// A name or address that is not loopback needs allow_insecure_tcp: the operator's word that a
	// VPN or tunnel protects it. A wildcard stays refused with it. The remote API and the admin API
	// each have their own opt-in (the admin one is server.allow_insecure_tcp, tested below), so
	// the host is accepted only when both are set.
	tcpInsecure := `{"session_roots":[],"server":{"allow_insecure_tcp":true,"remote_api":{"enabled":true,"tokens_file":"tokens.json","allow_insecure_tcp":true}}}`
	for _, host := range []string{"10.8.0.2", "jad.vpn.example", "fe80::1%eth0", "host1", "1host", "10.example"} {
		writeSetting(tcpOnly)
		if _, err := load(host); err == nil || !strings.Contains(err.Error(), "allow_insecure_tcp") || !strings.Contains(err.Error(), "not a loopback address") {
			t.Errorf("host %q without allow_insecure_tcp: %v", host, err)
		}
		accepted(host, tcpInsecure)
	}
	for _, host := range wildcards {
		refused(host, tcpInsecure)
	}
	// With listen_unix set the remote API never answers on TCP, so it checks nothing; the admin
	// API still answers on server.host, so a wildcard is refused by its own check.
	for _, host := range wildcards {
		writeSetting(socketOnly)
		if _, err := load(host); err == nil || !strings.Contains(err.Error(), "the admin API") || strings.Contains(err.Error(), "remote API") {
			t.Errorf("host %q with listen_unix: %v", host, err)
		}
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		accepted(host, socketOnly)
	}
}

// WS-01: the admin HTTP API answers in clear text on server.host, so a wildcard is always refused
// and a non-loopback host needs server.allow_insecure_tcp, with or without the remote API. The
// remote API's own opt-in does not stand in for it.
func TestLoadConfigRefusesAnInsecureAdminListenHostWithoutItsOptIn(t *testing.T) {
	cwd := t.TempDir()
	load := func(t *testing.T, host, server string) (Config, error) {
		t.Helper()
		global := writeWorkspaceSetting(t, cwd, `{"session_roots":[],"server":`+server+`}`)
		return LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "HOST": host}})
	}
	wildcards := []string{"", "0.0.0.0", "::", "[::]", "::ffff:0.0.0.0", "0", "0x0"}
	for _, host := range []string{"127.0.0.1", "::1", "[::1]", "localhost", "LOCALHOST", "foo.localhost"} {
		for _, server := range []string{`{}`, `{"allow_insecure_tcp":false}`, `{"allow_insecure_tcp":true}`} {
			config, err := load(t, host, server)
			if err != nil || config.Host != host {
				t.Errorf("loopback %q with %s: %q, %v", host, server, config.Host, err)
			}
		}
	}
	for _, host := range []string{"10.8.0.2", "192.0.2.7", "jad.vpn.example", "fe80::1%eth0"} {
		for _, server := range []string{`{}`, `{"allow_insecure_tcp":false}`} {
			_, err := load(t, host, server)
			if err == nil || !strings.Contains(err.Error(), "server.allow_insecure_tcp") || !strings.Contains(err.Error(), "not a loopback address") {
				t.Errorf("host %q with %s: %v", host, server, err)
			}
		}
		config, err := load(t, host, `{"allow_insecure_tcp":true}`)
		if err != nil || !config.AllowInsecureTCP || config.Host != host {
			t.Errorf("host %q with the opt-in: %+v, %v", host, config, err)
		}
		// The remote API's opt-in alone does not unlock the admin listener.
		_, err = load(t, host, `{"remote_api":{"enabled":true,"tokens_file":"tokens.json","allow_insecure_tcp":true}}`)
		if err == nil || !strings.Contains(err.Error(), "the admin API") || !strings.Contains(err.Error(), "server.allow_insecure_tcp") {
			t.Errorf("host %q with only the remote API's opt-in: %v", host, err)
		}
		_, err = load(t, host, `{"remote_api":{"enabled":true,"tokens_file":"tokens.json","listen_unix":"/run/jad/remote.sock"}}`)
		if err == nil || !strings.Contains(err.Error(), "the admin API") {
			t.Errorf("host %q with a remote socket: %v", host, err)
		}
	}
	for _, host := range wildcards {
		for _, server := range []string{`{}`, `{"allow_insecure_tcp":true}`} {
			_, err := load(t, host, server)
			if err == nil || !strings.Contains(err.Error(), "a wildcard") || !strings.Contains(err.Error(), "does not lift this") {
				t.Errorf("wildcard %q with %s: %v", host, server, err)
			}
		}
	}
	// The setting is a boolean.
	if _, err := load(t, "127.0.0.1", `{"allow_insecure_tcp":"yes"}`); err == nil || !strings.Contains(err.Error(), "server.allow_insecure_tcp must be a boolean") {
		t.Errorf("a string opt-in: %v", err)
	}
}

func TestCheckAdminListenHostKeepsAWildcardRefusedEvenWithTheOptIn(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::", "", " [::] "} {
		for _, optIn := range []bool{false, true} {
			if err := CheckAdminListenHost(host, optIn); err == nil || !strings.Contains(err.Error(), "does not lift this") {
				t.Errorf("wildcard %q optIn=%v: %v", host, optIn, err)
			}
		}
	}
	if err := CheckAdminListenHost("10.8.0.2", false); err == nil || !strings.Contains(err.Error(), "server.allow_insecure_tcp") {
		t.Errorf("non-loopback without the opt-in: %v", err)
	}
	if err := CheckAdminListenHost("10.8.0.2", true); err != nil {
		t.Errorf("non-loopback with the opt-in: %v", err)
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		if err := CheckAdminListenHost(host, false); err != nil {
			t.Errorf("loopback %q: %v", host, err)
		}
	}
}

func TestCheckBoundAdminListenerRefusesANonLoopbackAddressWithoutTheOptIn(t *testing.T) {
	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 8787} }
	config := func(optIn bool) Config {
		return Config{Host: "jad.vpn.example", AllowInsecureTCP: optIn,
			// The remote API's own opt-in must not matter here.
			RemoteAPI: sessionfs.RemoteAPISettings{Enabled: true, AllowInsecureTCP: true}}
	}
	for _, ip := range []string{"127.0.0.1", "127.8.9.10", "::1", "::ffff:127.0.0.1"} {
		for _, optIn := range []bool{false, true} {
			if err := CheckBoundAdminListener(config(optIn), tcp(ip)); err != nil {
				t.Errorf("loopback %s optIn=%v: %v", ip, optIn, err)
			}
		}
	}
	for _, ip := range []string{"10.8.0.2", "192.0.2.7", "fe80::1"} {
		err := CheckBoundAdminListener(config(false), tcp(ip))
		if err == nil || !strings.Contains(err.Error(), "server.allow_insecure_tcp") || !strings.Contains(err.Error(), "jad.vpn.example") {
			t.Errorf("non-loopback %s: %v", ip, err)
		}
		if err := CheckBoundAdminListener(config(true), tcp(ip)); err != nil {
			t.Errorf("non-loopback %s with the opt-in: %v", ip, err)
		}
	}
	// An unspecified bound address is refused with the opt-in as well: it answers everywhere.
	for _, ip := range []string{"0.0.0.0", "::", "::ffff:0.0.0.0"} {
		for _, optIn := range []bool{false, true} {
			if err := CheckBoundAdminListener(config(optIn), tcp(ip)); err == nil || !strings.Contains(err.Error(), "every interface") {
				t.Errorf("unspecified %s optIn=%v: %v", ip, optIn, err)
			}
		}
	}
	for _, optIn := range []bool{false, true} {
		if err := CheckBoundAdminListener(config(optIn), &net.UnixAddr{Name: "/tmp/x.sock", Net: "unix"}); err == nil {
			t.Errorf("a non-TCP address must be refused (optIn=%v)", optIn)
		}
		if err := CheckBoundAdminListener(config(optIn), &net.TCPAddr{Port: 1}); err == nil {
			t.Errorf("a TCP address with no IP must be refused (optIn=%v)", optIn)
		}
	}
}

// NewService builds the leaf budget from server.max_leaf_calls: exactly that many leaf calls
// take a token, and the next one waits.
func TestNewServiceSizesTheLeafBudgetFromMaxLeafCalls(t *testing.T) {
	cwd := t.TempDir()
	setting := `{"session_roots":[{"id":"work","path":"sessions"}],"server":{"max_leaf_calls":3}}`
	global := writeWorkspaceSetting(t, cwd, setting)
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken}})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	budget := service.resolver.leafBudget
	for range 3 {
		budget.Acquire()
	}
	acquired := make(chan struct{})
	go func() {
		budget.Acquire()
		close(acquired)
	}()
	// Free the blocked caller before the budget is dropped, so it does not outlive the test.
	t.Cleanup(func() {
		for range 3 {
			budget.Release()
		}
		<-acquired
	})
	select {
	case <-acquired:
		t.Fatal("a fourth leaf call took a token of a budget of 3")
	case <-time.After(50 * time.Millisecond):
	}
}

// writeWorkspaceSetting makes dir a workspace of the workspace layout and writes the global.json
// for it from a root-setting-shaped JSON text: its session_roots key (the first root's id becomes the
// workspace id) is dropped, the rest (server, libraries, defaults, cli) is global.json's. It returns
// the global folder, which a load needs as LoadOptions.GlobalDir.
func writeWorkspaceSetting(t *testing.T, dir, text string) string {
	t.Helper()
	var setting map[string]any
	if err := json.Unmarshal([]byte(text), &setting); err != nil {
		t.Fatal(err)
	}
	workspace := map[string]any{"schema_version": 2}
	if roots, _ := setting["session_roots"].([]any); len(roots) > 0 {
		if root, _ := roots[0].(map[string]any); root != nil && root["id"] != nil {
			workspace["id"] = root["id"]
		}
	}
	delete(setting, "session_roots")
	setting["schema_version"] = 2
	global := filepath.Join(t.TempDir(), "global")
	for path, value := range map[string]any{filepath.Join(dir, ".jad", "workspace.json"): workspace, filepath.Join(global, "global.json"): setting} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return global
}

func TestCheckRemoteListenHostKeepsAWildcardRefusedEvenWithTheOptIn(t *testing.T) {
	api := func(optIn bool, listenUnix string) sessionfs.RemoteAPISettings {
		return sessionfs.RemoteAPISettings{Enabled: true, AllowInsecureTCP: optIn, ListenUnix: listenUnix}
	}
	for _, host := range []string{"0.0.0.0", "::", ""} {
		if err := CheckRemoteListenHost(host, api(true, "")); err == nil || !strings.Contains(err.Error(), "server.host must name the one address") {
			t.Errorf("wildcard %q with the opt-in: %v", host, err)
		}
	}
	if err := CheckRemoteListenHost("10.8.0.2", api(false, "")); err == nil || !strings.Contains(err.Error(), "allow_insecure_tcp") {
		t.Errorf("non-loopback without the opt-in: %v", err)
	}
	if err := CheckRemoteListenHost("10.8.0.2", api(true, "")); err != nil {
		t.Errorf("non-loopback with the opt-in: %v", err)
	}
	if err := CheckRemoteListenHost("10.8.0.2", sessionfs.RemoteAPISettings{}); err != nil {
		t.Errorf("remote API off: %v", err)
	}
	if err := CheckRemoteListenHost("0.0.0.0", api(false, "/run/jad/remote.sock")); err != nil {
		t.Errorf("socket-only: %v", err)
	}
}

func TestCheckBoundRemoteListenerRefusesANonLoopbackAddressWithoutTheOptIn(t *testing.T) {
	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 8787} }
	config := func(enabled, optIn bool, listenUnix string) Config {
		return Config{Host: "jad.vpn.example", RemoteAPI: sessionfs.RemoteAPISettings{Enabled: enabled, AllowInsecureTCP: optIn, ListenUnix: listenUnix}}
	}
	for _, ip := range []string{"127.0.0.1", "127.8.9.10", "::1", "::ffff:127.0.0.1"} {
		if err := CheckBoundRemoteListener(config(true, false, ""), tcp(ip)); err != nil {
			t.Errorf("loopback %s: %v", ip, err)
		}
	}
	for _, ip := range []string{"10.8.0.2", "192.0.2.7", "0.0.0.0", "::", "fe80::1"} {
		err := CheckBoundRemoteListener(config(true, false, ""), tcp(ip))
		if err == nil || !strings.Contains(err.Error(), "allow_insecure_tcp") || !strings.Contains(err.Error(), "jad.vpn.example") {
			t.Errorf("non-loopback %s: %v", ip, err)
		}
		if err := CheckBoundRemoteListener(config(true, true, ""), tcp(ip)); err != nil {
			t.Errorf("non-loopback %s with the opt-in: %v", ip, err)
		}
		if err := CheckBoundRemoteListener(config(false, false, ""), tcp(ip)); err != nil {
			t.Errorf("non-loopback %s with the remote API off: %v", ip, err)
		}
		if err := CheckBoundRemoteListener(config(true, false, "/run/jad/remote.sock"), tcp(ip)); err != nil {
			t.Errorf("non-loopback %s with listen_unix: %v", ip, err)
		}
	}
	if err := CheckBoundRemoteListener(config(true, false, ""), &net.UnixAddr{Name: "/tmp/x.sock", Net: "unix"}); err == nil {
		t.Error("a non-TCP address must be refused")
	}
	if err := CheckBoundRemoteListener(config(true, false, ""), &net.TCPAddr{Port: 1}); err == nil {
		t.Error("a TCP address with no IP must be refused")
	}
}

// server.run_state_retention_ms reaches the HTTP config: the registry keeps a finished run, and so
// a profile's status and times, that long; 30 s without the key.
func TestLoadConfigPassesTheRunStateRetentionToTheHTTPConfig(t *testing.T) {
	for setting, want := range map[string]time.Duration{
		`{"session_roots":[{"id":"work","path":"sessions"}]}`:                                           30 * time.Second,
		`{"session_roots":[{"id":"work","path":"sessions"}],"server":{"run_state_retention_ms":45000}}`: 45 * time.Second,
	} {
		cwd := t.TempDir()
		global := writeWorkspaceSetting(t, cwd, setting)
		config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: cwd, GlobalDir: global, Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken}})
		if err != nil {
			t.Fatal(err)
		}
		if config.HTTP.RunStateRetention != want || config.HTTP.AllowZeroRunStateRetention {
			t.Errorf("%s: HTTP retention = %v (allow zero %v), want %v", setting, config.HTTP.RunStateRetention, config.HTTP.AllowZeroRunStateRetention, want)
		}
	}
}
