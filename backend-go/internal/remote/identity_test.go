package remote

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerIdentityMatches(t *testing.T) {
	a := ServerIdentity{ServerID: "s1", HostFingerprint: "h1"}
	for name, tc := range map[string]struct {
		other ServerIdentity
		want  bool
	}{
		"same server":                 {ServerIdentity{ServerID: "s1", HostFingerprint: "h1"}, true},
		"other server, same machine":  {ServerIdentity{ServerID: "s2", HostFingerprint: "h1"}, true},
		"same server, other host say": {ServerIdentity{ServerID: "s1", HostFingerprint: "h2"}, true},
		"other machine":               {ServerIdentity{ServerID: "s2", HostFingerprint: "h2"}, false},
		"no identity":                 {ServerIdentity{}, false},
		"server id only, other":       {ServerIdentity{ServerID: "s2"}, false},
	} {
		if got := a.Matches(tc.other); got != tc.want {
			t.Errorf("%s: Matches = %v, want %v", name, got, tc.want)
		}
	}
	if (ServerIdentity{}).Matches(ServerIdentity{}) {
		t.Fatal("two empty identities name nothing, so they never match")
	}
	if !(ServerIdentity{}).Empty() || a.Empty() || (ServerIdentity{HostFingerprint: "h"}).Empty() {
		t.Fatal("Empty is true only when both values are empty")
	}
}

func TestNewServerIdentity(t *testing.T) {
	dir := t.TempDir()
	machineID := filepath.Join(dir, "machine-id")
	if err := os.WriteFile(machineID, []byte("0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	previous := machineIDFiles
	t.Cleanup(func() { machineIDFiles = previous })

	machineIDFiles = []string{filepath.Join(dir, "missing"), machineID}
	first, second := NewServerIdentity(), NewServerIdentity()
	if id, err := hex.DecodeString(first.ServerID); err != nil || len(id) != 16 {
		t.Fatalf("server id %q is not 128 random bits in hex", first.ServerID)
	}
	if first.ServerID == second.ServerID {
		t.Fatal("each server gets its own id")
	}
	if first.HostFingerprint != second.HostFingerprint || first.HostFingerprint != fingerprintOf("machine-id:0123456789abcdef") {
		t.Fatalf("the fingerprint is the domain-separated hash of the machine id: %q, %q", first.HostFingerprint, second.HostFingerprint)
	}
	if sum, err := hex.DecodeString(first.HostFingerprint); err != nil || len(sum) != 32 {
		t.Fatalf("the fingerprint is a SHA-256 in hex: %q", first.HostFingerprint)
	}

	// No machine id: the host name stands in, hashed in its own domain.
	machineIDFiles = []string{filepath.Join(dir, "missing")}
	name, err := os.Hostname()
	if err != nil || name == "" {
		t.Skip("no host name")
	}
	if got := NewServerIdentity().HostFingerprint; got != fingerprintOf("hostname:"+name) || got == first.HostFingerprint {
		t.Fatalf("host name fingerprint %q", got)
	}
}

// identityServer answers GET identity with what answer returns (nil is a 404 of an older server) and
// any other route with 200 and the headers of headers. It counts the identity requests.
type identityServer struct {
	mu      sync.Mutex
	answer  func(w http.ResponseWriter)
	headers ServerIdentity
	probes  atomic.Int32
	server  *httptest.Server
}

func newIdentityServer(t *testing.T) *identityServer {
	s := &identityServer{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		answer, headers := s.answer, s.headers
		s.mu.Unlock()
		if r.URL.Path == apiPrefix+"identity" {
			s.probes.Add(1)
			if answer == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found","code":"not_found"}`))
				return
			}
			answer(w)
			return
		}
		if headers.ServerID != "" {
			w.Header().Set(HeaderServerID, headers.ServerID)
		}
		if headers.HostFingerprint != "" {
			w.Header().Set(HeaderHostFingerprint, headers.HostFingerprint)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *identityServer) set(answer func(w http.ResponseWriter), headers ServerIdentity) {
	s.mu.Lock()
	s.answer, s.headers = answer, headers
	s.mu.Unlock()
}

func answerIdentity(identity string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(identity))
	}
}

func TestClientIdentityProbesOnceAndCachesTheAnswer(t *testing.T) {
	s := newIdentityServer(t)
	s.set(answerIdentity(`{"server_id":"srv","host_fingerprint":"fp"}`), ServerIdentity{})
	client := newClient(t, httpEntry(t, s.server))
	for i := 0; i < 3; i++ {
		identity, ok, err := client.Identity(context.Background())
		if err != nil || !ok || identity != (ServerIdentity{ServerID: "srv", HostFingerprint: "fp"}) {
			t.Fatalf("identity %+v ok %v err %v", identity, ok, err)
		}
	}
	if got := s.probes.Load(); got != 1 {
		t.Fatalf("%d probes, want 1 within the TTL", got)
	}
	// A probe asks again whatever the cache holds.
	if _, _, err := client.ProbeIdentity(context.Background()); err != nil || s.probes.Load() != 2 {
		t.Fatalf("probe: %v, %d probes", err, s.probes.Load())
	}
}

func TestClientIdentityExpiresAfterTheTTL(t *testing.T) {
	s := newIdentityServer(t)
	s.set(answerIdentity(`{"server_id":"srv"}`), ServerIdentity{})
	client := NewClient(httpEntry(t, s.server), Options{Environment: environment, IdentityTTL: time.Millisecond})
	t.Cleanup(client.Close)
	if _, _, err := client.Identity(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, _, err := client.Identity(context.Background()); err != nil || s.probes.Load() != 2 {
		t.Fatalf("an expired identity is probed again: %v, %d probes", err, s.probes.Load())
	}
}

// An older server does not know the route: it has no identity, which is remembered, and no error.
func TestClientIdentityOfAnOlderServerIsUnknownNotAnError(t *testing.T) {
	s := newIdentityServer(t)
	client := newClient(t, httpEntry(t, s.server))
	for i := 0; i < 2; i++ {
		identity, ok, err := client.Identity(context.Background())
		if err != nil || ok || !identity.Empty() {
			t.Fatalf("older server: identity %+v ok %v err %v", identity, ok, err)
		}
	}
	if got := s.probes.Load(); got != 1 {
		t.Fatalf("%d probes of an older server, want 1 (the 404 is remembered)", got)
	}
}

// A failed probe is an error and is not remembered; it is bounded by the identity timeout and not retried.
func TestClientIdentityProbeFailureIsBoundedAndNotRemembered(t *testing.T) {
	s := newIdentityServer(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s.set(func(w http.ResponseWriter) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}, ServerIdentity{})
	client := NewClient(httpEntry(t, s.server), Options{Environment: environment, IdentityTimeout: 100 * time.Millisecond})
	t.Cleanup(client.Close)
	began := time.Now()
	if _, ok, err := client.Identity(context.Background()); err == nil || ok {
		t.Fatalf("a probe that times out is an error: ok %v err %v", ok, err)
	}
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("the probe took %s, past its timeout", elapsed)
	}
	if got := s.probes.Load(); got != 1 {
		t.Fatalf("%d probes, the identity probe is never retried", got)
	}
	s.set(answerIdentity(`{"server_id":"srv"}`), ServerIdentity{})
	if identity, ok, err := client.Identity(context.Background()); err != nil || !ok || identity.ServerID != "srv" {
		t.Fatalf("a failed probe is not remembered: %+v %v %v", identity, ok, err)
	}
}

// A 200 OK non-JSON body (for example a proxy error page) fails the probe and is not cached as an
// empty identity.
func TestClientIdentityInvalidJSONProbeIsNotRemembered(t *testing.T) {
	s := newIdentityServer(t)
	s.set(func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>proxy</html>")) }, ServerIdentity{})
	client := newClient(t, httpEntry(t, s.server))
	if _, ok, err := client.Identity(context.Background()); err == nil || ok {
		t.Fatalf("non-JSON 200 must fail the probe: ok %v err %v", ok, err)
	}
	s.set(answerIdentity(`{"server_id":"srv"}`), ServerIdentity{})
	if identity, ok, err := client.Identity(context.Background()); err != nil || !ok || identity.ServerID != "srv" || s.probes.Load() != 2 {
		t.Fatalf("a non-JSON 200 probe must not be cached: %+v ok %v err %v probes %d", identity, ok, err, s.probes.Load())
	}
}

// Every successful answer says which server gave it, so no probe is needed after one, and a server
// without the headers replaces what an earlier one said.
func TestClientIdentityIsTakenFromTheHeadersOfAnyAnswer(t *testing.T) {
	s := newIdentityServer(t)
	s.set(nil, ServerIdentity{ServerID: "srv", HostFingerprint: "fp"})
	client := newClient(t, httpEntry(t, s.server))
	if err := client.Do(context.Background(), Request{Method: http.MethodGet, Path: apiPrefix + "profiles"}, nil); err != nil {
		t.Fatal(err)
	}
	identity, ok, err := client.Identity(context.Background())
	if err != nil || !ok || identity != (ServerIdentity{ServerID: "srv", HostFingerprint: "fp"}) || s.probes.Load() != 0 {
		t.Fatalf("identity %+v ok %v err %v after %d probes", identity, ok, err, s.probes.Load())
	}
	s.set(nil, ServerIdentity{})
	if err := client.Do(context.Background(), Request{Method: http.MethodGet, Path: apiPrefix + "profiles"}, nil); err != nil {
		t.Fatal(err)
	}
	if identity, ok, err := client.Identity(context.Background()); err != nil || ok || !identity.Empty() || s.probes.Load() != 0 {
		t.Fatalf("an answer without identity replaces the old one: %+v %v %v", identity, ok, err)
	}
}

func TestDirectorySameHostComparesTheHubIdentity(t *testing.T) {
	local := ServerIdentity{ServerID: "me", HostFingerprint: "here"}
	s := newIdentityServer(t)
	entry := httpEntry(t, s.server)
	hub := NewHubWithOptions(HubOptions{Environment: environment, Identity: local})
	t.Cleanup(hub.Close)
	directory := hub.Directory(t.TempDir())
	if hub.LocalIdentity() != local || directory.LocalIdentity() != local {
		t.Fatal("the hub and its directories hold the server's identity")
	}
	for name, tc := range map[string]struct {
		answer      func(w http.ResponseWriter)
		same, known bool
	}{
		"this machine": {answerIdentity(`{"server_id":"other","host_fingerprint":"here"}`), true, true},
		"this server":  {answerIdentity(`{"server_id":"me","host_fingerprint":"elsewhere"}`), true, true},
		"other":        {answerIdentity(`{"server_id":"other","host_fingerprint":"there"}`), false, true},
		"empty":        {answerIdentity(`{"server_id":"","host_fingerprint":""}`), false, false},
		"older server": {nil, false, false},
	} {
		s.set(tc.answer, ServerIdentity{})
		// Each case is a new client: the hub keeps one per entry, so the entry differs per case.
		caseEntry := entry
		caseEntry.Description = name
		same, known, err := directory.SameHost(context.Background(), caseEntry)
		if err != nil || same != tc.same || known != tc.known {
			t.Errorf("%s: same %v known %v err %v", name, same, known, err)
		}
	}

	// A hub without an identity never asks.
	plain := NewHub(environment)
	t.Cleanup(plain.Close)
	probes := s.probes.Load()
	if same, known, err := plain.Directory(t.TempDir()).SameHost(context.Background(), entry); same || known || err != nil || s.probes.Load() != probes {
		t.Fatalf("a hub without an identity: same %v known %v err %v", same, known, err)
	}
}
