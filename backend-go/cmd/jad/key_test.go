package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// keyEnv is a workspace whose global.json names a token table, so jad key finds it by itself.
type keyEnv struct {
	fixture layouttest.Fixture
	tokens  string
}

func newKeyEnv(t *testing.T) keyEnv {
	t.Helper()
	tokens := filepath.Join(t.TempDir(), "auth", "tokens.json")
	fixture := useFixture(t, layouttest.Spec{Server: map[string]any{"remote_api": map[string]any{"enabled": true, "tokens_file": tokens}}})
	return keyEnv{fixture: fixture, tokens: tokens}
}

func (e keyEnv) keyPath(name string) string {
	return filepath.Join(e.fixture.GlobalDir, "auth", "keys", name+".json")
}

type keyRun struct {
	stdout, stderr string
	err            error
}

func runKey(args ...string) keyRun {
	var out, errOut bytes.Buffer
	err := dispatchCommand(append([]string{"key"}, args...), commandStreams{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut})
	return keyRun{out.String(), errOut.String(), err}
}

func (r keyRun) mustSucceed(t *testing.T) keyRun {
	t.Helper()
	if r.err != nil {
		t.Fatalf("jad key: %v\nstdout: %s\nstderr: %s", r.err, r.stdout, r.stderr)
	}
	return r
}

func (r keyRun) all() string { return r.stdout + "\n" + r.stderr + "\n" + errText(r.err) }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// keyToken is the token a key file holds.
func keyToken(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &file); err != nil || file.Token == "" {
		t.Fatalf("key file %s: %v %s", path, err, data)
	}
	return file.Token
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
		t.Fatalf("%s: mode %v (%v), want %v", path, info, err, want)
	}
}

func tokenRows(t *testing.T, path string) []remoteapi.TokenRow {
	t.Helper()
	rows, err := remoteapi.LoadTokenRows(path)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestKeyCommandIsWiredAndDocumentsItself(t *testing.T) {
	var out bytes.Buffer
	if err := dispatchCommand([]string{"key", "help"}, commandStreams{stdout: &out}); err != nil || !strings.HasPrefix(out.String(), "usage: jad key issue") {
		t.Fatalf("help = %q, %v", out.String(), err)
	}
	for _, args := range [][]string{{}, {"nonsense"}, {"issue", "--nope"}, {"list", "extra"}, {"issue"}} {
		result := runKey(args...)
		if exitCode(result.err) != exitUsage {
			t.Errorf("jad key %v: err = %v, want a usage error", args, result.err)
		}
	}
	if out.Reset(); runKey("issue", "-h").err != nil {
		t.Error("-h is not an error")
	}
	err := dispatchCommand([]string{"nonsense"}, commandStreams{})
	if err == nil || !strings.Contains(err.Error(), `"key"`) {
		t.Fatalf("the unknown-command message must list key: %v", err)
	}
}

func TestKeyIssueRotateRevokeEndToEndAgainstRemoteAuth(t *testing.T) {
	env := newKeyEnv(t)
	var table *remoteapi.TokenTable
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := table.Authenticate(r.Header.Get("Authorization"))
		if err != nil {
			http.Error(w, "refused", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": token.ID, "workspace": token.Workspace})
	}))
	defer server.Close()
	binding := `{"kind":"remote","remote":{"workspace":"ws","url":"` + server.URL + `","timeout_ms":2000,"retries":0}}`
	entry, err := remote.ParseBinding("hub", "/x/hub.json", []byte(binding))
	if err != nil {
		t.Fatal(err)
	}
	entry.KeyName, entry.KeyFile = "hub", env.keyPath("hub")
	client := remote.NewClient(entry, remote.Options{})
	defer client.Close()
	call := func() error {
		var out struct{ ID, Workspace string }
		if err := client.Do(context.Background(), remote.Request{Method: "GET", Path: "/api/remote/v1/profiles"}, &out); err != nil {
			return err
		}
		if out.ID != "peer" || out.Workspace != "ws" {
			t.Fatalf("answer = %+v", out)
		}
		return nil
	}

	// issue: a key file and a row, and the token is nowhere in what the command printed.
	issued := runKey("issue", "--id", "peer", "--workspace", "ws", "--profiles", "main/dev/*", "--actions", "message,status", "--key", "hub", "--binding", "hub").mustSucceed(t)
	first := keyToken(t, env.keyPath("hub"))
	if strings.Contains(issued.all(), first) {
		t.Fatalf("the token was printed:\n%s", issued.all())
	}
	requireMode(t, env.keyPath("hub"), 0o600)
	requireMode(t, env.tokens, 0o600)
	rows := tokenRows(t, env.tokens)
	wantHash, _ := remoteapi.HashToken(first)
	if len(rows) != 1 || rows[0].ID != "peer" || rows[0].SHA256 != wantHash || rows[0].Workspace != "ws" || len(rows[0].Actions) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	table, err = remoteapi.NewTokenTable(env.tokens, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := call(); err != nil {
		t.Fatalf("the issued key is not accepted: %v", err)
	}

	// rotate: the old token is refused once the table is read again and the new key works.
	rotated := runKey("rotate", "--id", "peer", "--key", "hub").mustSucceed(t)
	second := keyToken(t, env.keyPath("hub"))
	if second == first || strings.Contains(rotated.all(), second) || strings.Contains(rotated.all(), first) {
		t.Fatalf("rotate: new token = old token, or a token was printed:\n%s", rotated.all())
	}
	waitFor(t, "the old token to be refused", func() bool {
		_, err := table.Authenticate("Bearer " + first)
		return err != nil
	})
	if err := call(); err != nil {
		t.Fatalf("the rotated key is not accepted: %v", err)
	}
	if rows := tokenRows(t, env.tokens); rows[0].Workspace != "ws" || len(rows[0].Profiles) != 1 || rows[0].SHA256 == wantHash {
		t.Fatalf("rotate lost the grant or kept the hash: %+v", rows)
	}

	// revoke: the key is no longer accepted; the row stays.
	runKey("revoke", "--id", "peer").mustSucceed(t)
	waitFor(t, "the revoked token to be refused", func() bool { return call() != nil })
	if rows := tokenRows(t, env.tokens); len(rows) != 1 || !rows[0].Revoked {
		t.Fatalf("rows = %+v", rows)
	}

	// rotate --unrevoke brings it back with a third token.
	runKey("rotate", "--id", "peer", "--key", "hub", "--unrevoke").mustSucceed(t)
	waitFor(t, "the unrevoked token to be accepted", func() bool { return call() == nil })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func TestKeyIssueNeverPrintsTheTokenUnlessAskedAndRefusesWithoutASink(t *testing.T) {
	env := newKeyEnv(t)
	for name, args := range map[string][]string{
		"no sink":                   {"issue", "--id", "a", "--workspace", "ws"},
		"binding but no key":        {"issue", "--id", "a", "--workspace", "ws", "--binding", "hub", "--stdout-key"},
		"key without binding":       {"issue", "--id", "a", "--workspace", "ws", "--key", "hub"},
		"token-env without stdout":  {"issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--binding", "hub", "--token-env", "JAD_REMOTE_HUB"},
		"foreign token-env":         {"issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--binding", "hub", "--token-env", "PATH", "--stdout-key"},
		"key and key-file":          {"issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--key-file", "/tmp/x", "--binding", "hub"},
		"bad key name":              {"issue", "--id", "a", "--workspace", "ws", "--key", "../hub", "--binding", "hub"},
		"bad workspace":             {"issue", "--id", "a", "--workspace", "-ws", "--stdout-key"},
		"bad action":                {"issue", "--id", "a", "--workspace", "ws", "--actions", "agents", "--stdout-key"},
		"missing id":                {"issue", "--workspace", "ws", "--stdout-key"},
		"no-tokens-file and a file": {"issue", "--id", "a", "--workspace", "ws", "--stdout-key", "--no-tokens-file", "--tokens-file", "x"},
	} {
		result := runKey(args...)
		if result.err == nil {
			t.Errorf("%s: succeeded:\n%s", name, result.all())
		}
		if _, err := os.Stat(env.tokens); err == nil {
			t.Fatalf("%s: the token table was created", name)
		}
		if _, err := os.Stat(env.keyPath("hub")); err == nil {
			t.Fatalf("%s: a key file was written", name)
		}
	}

	shown := runKey("issue", "--id", "a", "--workspace", "ws", "--stdout-key").mustSucceed(t)
	rows := tokenRows(t, env.tokens)
	line := ""
	for _, candidate := range strings.Split(shown.stdout, "\n") {
		if token, ok := strings.CutPrefix(candidate, "token: "); ok {
			line = token
		}
	}
	if hash, _ := remoteapi.HashToken(line); line == "" || len(rows) != 1 || rows[0].SHA256 != hash {
		t.Fatalf("--stdout-key must print the token whose hash is in the row: %q %+v", line, rows)
	}
	if shown.stderr != "" || strings.Contains(shown.stderr, line) {
		t.Fatalf("stderr = %q", shown.stderr)
	}

	asJSON := runKey("issue", "--id", "b", "--workspace", "ws", "--stdout-key", "--json").mustSucceed(t)
	var result struct{ Token, SHA256, ID string }
	if err := json.Unmarshal([]byte(asJSON.stdout), &result); err != nil || result.Token == "" || result.ID != "b" {
		t.Fatalf("json = %s %v", asJSON.stdout, err)
	}
	if hash, _ := remoteapi.HashToken(result.Token); hash != result.SHA256 {
		t.Fatalf("json sha256 %s is not the hash of the token", result.SHA256)
	}
	quiet := runKey("issue", "--id", "c", "--workspace", "ws", "--key", "hub", "--binding", "hub", "--json").mustSucceed(t)
	if token := keyToken(t, env.keyPath("hub")); strings.Contains(quiet.all(), token) || strings.Contains(quiet.stdout, `"token"`) {
		t.Fatalf("--json without --stdout-key leaked the token:\n%s", quiet.all())
	}
}

func TestKeyIssueTokenEnvKeepsTheNameOnlyAndShowsTheTokenOnRequest(t *testing.T) {
	env := newKeyEnv(t)
	shown := runKey("issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--binding", "hub", "--token-env", "JAD_REMOTE_HUB", "--stdout-key", "--json").mustSucceed(t)
	var result struct{ Token string }
	if err := json.Unmarshal([]byte(shown.stdout), &result); err != nil || result.Token == "" {
		t.Fatalf("json = %s %v", shown.stdout, err)
	}
	data, _ := os.ReadFile(env.keyPath("hub"))
	if strings.Contains(string(data), result.Token) || !strings.Contains(string(data), `"token_env": "JAD_REMOTE_HUB"`) {
		t.Fatalf("key file = %s", data)
	}
	entry := remote.Entry{Name: "hub", KeyName: "hub", KeyFile: env.keyPath("hub")}
	if token, err := entry.Token(func(string) string { return result.Token }); err != nil || token != result.Token {
		t.Fatalf("Token = %q %v", token, err)
	}
	// A rotation keeps token_env, so it too needs --stdout-key.
	if result := runKey("rotate", "--id", "a", "--key", "hub"); result.err == nil {
		t.Fatal("rotate of a token_env key without --stdout-key succeeded")
	}
	rotated := runKey("rotate", "--id", "a", "--key", "hub", "--stdout-key").mustSucceed(t)
	if !strings.Contains(rotated.stdout, "token: ") {
		t.Fatalf("rotate stdout = %q", rotated.stdout)
	}
	if data, _ := os.ReadFile(env.keyPath("hub")); !strings.Contains(string(data), `"token_env": "JAD_REMOTE_HUB"`) || strings.Contains(string(data), `"token":`) {
		t.Fatalf("rotate changed the key to hold the token: %s", data)
	}
}

func TestKeyIssueRefusesToOverwriteAKeyUnlessForcedAndChangesNothingWhenRefused(t *testing.T) {
	env := newKeyEnv(t)
	runKey("issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--binding", "hub").mustSucceed(t)
	before, _ := os.ReadFile(env.keyPath("hub"))
	tableBefore, _ := os.ReadFile(env.tokens)
	if result := runKey("issue", "--id", "b", "--workspace", "ws", "--key", "hub", "--binding", "hub"); result.err == nil || !strings.Contains(result.err.Error(), "--force") {
		t.Fatalf("an existing key file: %v", result.err)
	}
	if result := runKey("issue", "--id", "a", "--workspace", "ws", "--key-file", filepath.Join(t.TempDir(), "other.json"), "--binding", "hub"); result.err == nil || !strings.Contains(result.err.Error(), "already exists") {
		t.Fatalf("a duplicate id: %v", result.err)
	}
	after, _ := os.ReadFile(env.keyPath("hub"))
	tableAfter, _ := os.ReadFile(env.tokens)
	if string(before) != string(after) || string(tableBefore) != string(tableAfter) {
		t.Fatal("a refused issue changed a file")
	}
	runKey("issue", "--id", "b", "--workspace", "ws", "--key", "hub", "--binding", "hub", "--force").mustSucceed(t)
	if forced, _ := os.ReadFile(env.keyPath("hub")); string(forced) == string(before) {
		t.Fatal("--force did not replace the key")
	}
	if len(tokenRows(t, env.tokens)) != 2 {
		t.Fatal("the second row is missing")
	}
}

func TestKeyIssueNoTokensFileWritesTheKeyAndShowsTheHash(t *testing.T) {
	env := newKeyEnv(t)
	result := runKey("issue", "--id", "a", "--workspace", "ws", "--no-tokens-file", "--key", "hub", "--binding", "hub").mustSucceed(t)
	hash, _ := remoteapi.HashToken(keyToken(t, env.keyPath("hub")))
	if !strings.Contains(result.stdout, hash) {
		t.Fatalf("the hash is not shown:\n%s", result.stdout)
	}
	if _, err := os.Stat(env.tokens); err == nil {
		t.Fatal("the token table was written")
	}
	if result := runKey("issue", "--id", "a", "--workspace", "-bad", "--no-tokens-file", "--key", "hub2", "--binding", "hub", "--force"); result.err == nil {
		t.Fatal("an invalid row was accepted without a table")
	}
	if _, err := os.Stat(env.keyPath("hub2")); err == nil {
		t.Fatal("a key file was written for an invalid row")
	}
}

func TestKeyWritesFailCleanlyAndTheTableIsRestored(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot write to")
	}
	env := newKeyEnv(t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	target := filepath.Join(locked, "hub.json")

	result := runKey("issue", "--id", "a", "--workspace", "ws", "--key-file", target, "--binding", "hub")
	if result.err == nil {
		t.Fatal("issue into an unwritable folder succeeded")
	}
	if rows := tokenRows(t, env.tokens); len(rows) != 0 {
		t.Fatalf("the row of the failed issue was left: %+v", rows)
	}

	runKey("issue", "--id", "a", "--workspace", "ws", "--stdout-key").mustSucceed(t)
	before := tokenRows(t, env.tokens)
	if result := runKey("rotate", "--id", "a", "--key-file", target, "--binding", "hub"); result.err == nil {
		t.Fatal("rotate into an unwritable folder succeeded")
	}
	if after := tokenRows(t, env.tokens); len(after) != 1 || after[0].SHA256 != before[0].SHA256 {
		t.Fatalf("the old token must still be the row's after a failed rotate: %+v", after)
	}
}

func TestKeyRotateReusesTheBindingOfTheKeyFile(t *testing.T) {
	env := newKeyEnv(t)
	runKey("issue", "--id", "a", "--workspace", "ws", "--key", "hub", "--binding", "other-name").mustSucceed(t)
	runKey("rotate", "--id", "a", "--key", "hub").mustSucceed(t)
	if binding, _, err := remote.KeyInfo("hub", env.keyPath("hub")); err != nil || binding != "other-name" {
		t.Fatalf("binding = %q %v", binding, err)
	}
	// A key file that is not there needs a binding, and nothing is changed without one.
	before := tokenRows(t, env.tokens)
	if result := runKey("rotate", "--id", "a", "--key", "fresh"); result.err == nil || !strings.Contains(result.err.Error(), "--binding") {
		t.Fatalf("rotate into a new key without a binding: %v", result.err)
	}
	if after := tokenRows(t, env.tokens); after[0].SHA256 != before[0].SHA256 {
		t.Fatal("a refused rotate changed the table")
	}
	runKey("rotate", "--id", "a", "--key", "fresh", "--binding", "b2").mustSucceed(t)
	requireMode(t, env.keyPath("fresh"), 0o600)
	if result := runKey("rotate", "--id", "ghost", "--stdout-key"); result.err == nil || !errors.Is(result.err, remoteapi.ErrNoTokenRow) {
		t.Fatalf("an unknown id: %v", result.err)
	}
	if result := runKey("rotate", "--id", "a"); result.err == nil {
		t.Fatal("rotate with nowhere for the token succeeded")
	}
}

func TestKeyRevokeDeleteAndUpdateAndList(t *testing.T) {
	env := newKeyEnv(t)
	for _, id := range []string{"a", "b"} {
		runKey("issue", "--id", id, "--workspace", "ws", "--stdout-key").mustSucceed(t)
	}
	runKey("revoke", "--id", "a", "--delete").mustSucceed(t)
	if rows := tokenRows(t, env.tokens); len(rows) != 1 || rows[0].ID != "b" {
		t.Fatalf("rows = %+v", rows)
	}
	if result := runKey("revoke", "--id", "a"); result.err == nil {
		t.Fatal("revoke of a removed row succeeded")
	}

	runKey("update", "--id", "b", "--workspace", "ws2", "--profiles", "x/y/*", "--profiles", "x/z/*,p/q/*", "--actions", "status,stop",
		"--expires", "2099-01-02T03:04:05Z", "--max-hops", "2", "--revoked").mustSucceed(t)
	row := tokenRows(t, env.tokens)[0]
	if row.Workspace != "ws2" || len(row.Profiles) != 3 || len(row.Actions) != 2 || row.Expires != "2099-01-02T03:04:05Z" || row.MaxHops != 2 || !row.Revoked {
		t.Fatalf("row = %+v", row)
	}
	runKey("update", "--id", "b", "--unrevoke", "--clear-expires", "--profiles", "").mustSucceed(t)
	row = tokenRows(t, env.tokens)[0]
	if row.Revoked || row.Expires != "" || len(row.Profiles) != 0 || row.Workspace != "ws2" {
		t.Fatalf("row = %+v", row)
	}
	for name, args := range map[string][]string{
		"nothing to change": {"update", "--id", "b"},
		"no id":             {"update", "--workspace", "x"},
		"both expiries":     {"update", "--id", "b", "--expires", "2099-01-02T03:04:05Z", "--clear-expires"},
		"both revoke flags": {"update", "--id", "b", "--revoked", "--unrevoke"},
		"repair with id":    {"update", "--id", "b", "--repair"},
		"bad workspace":     {"update", "--id", "b", "--workspace", "-x"},
		"bad expires":       {"update", "--id", "b", "--expires", "tomorrow"},
		"unknown id":        {"update", "--id", "ghost", "--workspace", "x"},
	} {
		if result := runKey(args...); result.err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	if after := tokenRows(t, env.tokens)[0]; after.Workspace != "ws2" {
		t.Fatalf("a refused update changed the row: %+v", after)
	}

	listed := runKey("list").mustSucceed(t)
	if !strings.Contains(listed.stdout, "b  workspace=ws2  active") {
		t.Fatalf("list = %q", listed.stdout)
	}
	runKey("update", "--id", "b", "--expires", "2001-01-01T00:00:00Z", "--revoked").mustSucceed(t)
	if listed := runKey("list").mustSucceed(t); !strings.Contains(listed.stdout, "revoked") {
		t.Fatalf("list = %q", listed.stdout)
	}
	runKey("update", "--id", "b", "--unrevoke").mustSucceed(t)
	if listed := runKey("list").mustSucceed(t); !strings.Contains(listed.stdout, "expired") {
		t.Fatalf("list = %q", listed.stdout)
	}
	asJSON := runKey("list", "--json").mustSucceed(t)
	var parsed struct {
		Tokens []map[string]any `json:"tokens"`
	}
	if err := json.Unmarshal([]byte(asJSON.stdout), &parsed); err != nil || len(parsed.Tokens) != 1 || parsed.Tokens[0]["sha256"] == "" || strings.Contains(asJSON.stdout, `"token"`) {
		t.Fatalf("list --json = %s %v", asJSON.stdout, err)
	}
	runKey("revoke", "--id", "b", "--delete").mustSucceed(t)
	if empty := runKey("list", "--json").mustSucceed(t); !strings.Contains(empty.stdout, `"tokens": []`) {
		t.Fatalf("empty list = %s", empty.stdout)
	}
	if empty := runKey("list").mustSucceed(t); !strings.HasPrefix(empty.stdout, "No tokens in ") {
		t.Fatalf("empty list = %q", empty.stdout)
	}
}

func TestKeyUpdateRepairsALegacyTable(t *testing.T) {
	env := newKeyEnv(t)
	if err := os.MkdirAll(filepath.Dir(env.tokens), 0o700); err != nil {
		t.Fatal(err)
	}
	hash, _ := remoteapi.HashToken("legacy-secret")
	legacy := `{"schema_version":1,"tokens":[{"id":"old","sha256":"` + hash + `","agents":["main/x/*/y"],"profiles":["*/*/*"],"actions":["message"]}]}`
	if err := os.WriteFile(env.tokens, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if result := runKey("list"); result.err == nil || !strings.Contains(result.err.Error(), "agents") {
		t.Fatalf("a legacy table must say why it is refused: %v", result.err)
	}
	if result := runKey("update", "--repair"); result.err == nil || !strings.Contains(result.err.Error(), "fill-missing-workspace") {
		t.Fatalf("repair without a workspace: %v", result.err)
	}
	if after, _ := os.ReadFile(env.tokens); string(after) != legacy {
		t.Fatal("a refused repair changed the table")
	}
	repaired := runKey("update", "--fill-missing-workspace", "ws", "--json").mustSucceed(t)
	var summary struct {
		Repair remoteapi.RepairSummary
	}
	if err := json.Unmarshal([]byte(repaired.stdout), &summary); err != nil || summary.Repair != (remoteapi.RepairSummary{Rows: 1, AgentsRemoved: 1, WorkspaceFilled: 1}) {
		t.Fatalf("repair = %s %v", repaired.stdout, err)
	}
	requireMode(t, env.tokens, 0o600)
	if _, err := remoteapi.NewTokenTable(env.tokens, nil, nil); err != nil {
		t.Fatalf("the server would still refuse the table: %v", err)
	}
	if again := runKey("update", "--repair").mustSucceed(t); !strings.Contains(again.stdout, "already current") {
		t.Fatalf("a current table: %q", again.stdout)
	}
}

func TestKeyCommandsNeedNoConfigurationWhenTheFilesAreNamed(t *testing.T) {
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	dir := t.TempDir()
	tokens, keyFile := filepath.Join(dir, "t.json"), filepath.Join(dir, "k", "hub.json")
	runKey("issue", "--id", "a", "--workspace", "ws", "--tokens-file", tokens, "--key-file", keyFile, "--binding", "hub").mustSucceed(t)
	requireMode(t, keyFile, 0o600)
	requireMode(t, tokens, 0o600)
	requireMode(t, filepath.Dir(keyFile), 0o700)
	if result := runKey("list"); result.err == nil || !strings.Contains(result.err.Error(), "tokens-file") {
		t.Fatalf("without a table named or configured: %v", result.err)
	}
	runKey("list", "--tokens-file", tokens).mustSucceed(t)
}
