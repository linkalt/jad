package app

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A catalog file whose name is not an identifier ("file (1).json", the copy a file manager
// makes) used to fail every session that read its kind: the session list dropped them all. It is
// now left out with a warning that names it, the sessions keep listing and running, jad check
// names it, and renaming it brings it back without a restart.
func TestBadCatalogFileNamesDoNotFailSessionsAndComeBackWhenRenamed(t *testing.T) {
	logs := &lockedBuffer{}
	f := newLayoutFixtureWithBudget(t, nil, nil, func(c *Config) { c.HTTP.Logger = slog.New(slog.NewTextHandler(logs, nil)) })
	reviewer := `{"models":["openai/small"]}`
	copies := map[string]string{
		"profiles/review/reviewer (1).json": reviewer,
		"profiles/loose.json":               reviewer,
		"profiles/bad cat/x.json":           reviewer,
		"models/openai/small (copy).json":   `{"provider":"openai","model":"copy-model","api_key_env":"FIXTURE_KEY"}`,
		"models/loose.json":                 `{}`,
	}
	for rel, text := range copies {
		path := f.path(rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		f.overwrite(t, filepath.FromSlash(rel), text)
	}

	// The session is listed (it used to be dropped), with the files that can be named.
	status, etag, sessions := f.listSessions(t, "")
	if status != http.StatusOK || len(sessions) != 1 || sessions[0].ID != "demo" {
		t.Fatalf("list: %d %+v", status, sessions)
	}
	if got := strings.Join(sessions[0].Profiles, ","); got != "dev/coder,review/reviewer" {
		t.Fatalf("profiles = %q, want only the files that can be named", got)
	}
	for poll := 0; poll < 3; poll++ {
		f.listSessions(t, "")
	}
	for rel := range copies {
		skipped := f.path(rel)
		if strings.HasPrefix(rel, "profiles/bad cat") {
			skipped = filepath.Join(f.root, "profiles", "bad cat")
		}
		if n := strings.Count(logs.String(), skipped+" left out"); n != 1 {
			t.Errorf("%s was warned about %d times over 4 polls, want once:\n%s", rel, n, logs.String())
		}
	}

	// A run works, with the profile's own model.
	if status, body := f.do(t, http.MethodPost, "/api/sessions/local:demo/run", `{"input":"hi"}`); status != http.StatusOK || strings.Contains(body, "event: error") {
		t.Fatalf("run: %d %s", status, body)
	}
	if got := f.lastModel(); got != "model-small" {
		t.Fatalf("the run used %q", got)
	}

	// The catalog listings answer, with rows for the files that can be opened only.
	for kind, banned := range map[string]string{"profiles": "reviewer (1)", "models": "small (copy)"} {
		reply := f.catalogCall(t, "GET", "/api/catalog/"+kind, "", nil)
		if reply.status != http.StatusOK || strings.Contains(reply.body, banned) || strings.Contains(reply.body, "loose") {
			t.Errorf("catalog %s = %d %s", kind, reply.status, reply.body)
		}
	}
	// Naming a bad one is refused and nothing else answers in its place.
	if status, body := f.do(t, http.MethodPost, "/api/sessions/local:demo/run?profile=review%2Freviewer%20%281%29", `{"input":"x"}`); status == http.StatusOK && !strings.Contains(body, "event: error") {
		t.Fatalf("a run on a skipped profile: %d %s", status, body)
	}

	// jad check names every one of them.
	valid, report := f.checkFiles(t)
	if valid {
		t.Fatalf("check passed with bad names:\n%s", report)
	}
	for _, want := range []string{"reviewer (1).json", "loose.json", "bad cat", "small (copy).json"} {
		if !strings.Contains(report, want) {
			t.Errorf("check does not name %q:\n%s", want, report)
		}
	}

	// Renamed, the files are back at the next read: the list is not answered 304 and offers them.
	rename := func(from, to string) {
		t.Helper()
		if err := os.Rename(f.path(from), f.path(to)); err != nil {
			t.Fatal(err)
		}
	}
	rename("profiles/review/reviewer (1).json", "profiles/review/second.json")
	rename("models/openai/small (copy).json", "models/openai/copy.json")
	status, second, sessions := f.listSessions(t, etag)
	if status != http.StatusOK || second == etag || len(sessions) != 1 {
		t.Fatalf("after the rename: %d etag %q (was %q)", status, second, etag)
	}
	if got := strings.Join(sessions[0].Profiles, ","); got != "dev/coder,review/reviewer,review/second" {
		t.Fatalf("profiles after the rename = %q", got)
	}
}

// A copy of a session ("demo (1).json") or of a sandbox template under a name that cannot be used
// is not listed or applied, but the log and jad check name it, once per file, and the session it
// was copied from keeps listing and running. JSON in the session root that is not a session is not
// mentioned, and a rename brings the copy back at the next list.
func TestMisnamedSessionAndSandboxTemplateFilesAreReportedAndRepaired(t *testing.T) {
	logs := &lockedBuffer{}
	f := newLayoutFixtureWithBudget(t, nil, nil, func(c *Config) { c.HTTP.Logger = slog.New(slog.NewTextHandler(logs, nil)) })
	copySession := filepath.Join(f.root, "sessions", "demo (1).json")
	copyTemplate := filepath.Join(f.global, "sandbox", "base (1).json")
	for rel, text := range map[string]string{
		"sessions/demo (1).json":    `{"schema_version":1,"cwd":"` + f.cwd + `","category":"work","scope":{"profiles":["dev"]}}`,
		"sessions/package (2).json": `{"name":"x","version":"1.0.0"}`,
		"sessions/notes (1).json":   `{"name":"x","description":"y"}`,
		"sandbox/base (1).json":     `{"enabled":false}`,
	} {
		path := f.path(rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		f.overwrite(t, filepath.FromSlash(rel), text)
	}

	status, etag, sessions := f.listSessions(t, "")
	if status != http.StatusOK || len(sessions) != 1 || sessions[0].ID != "demo" {
		t.Fatalf("list: %d %+v", status, sessions)
	}
	for poll := 0; poll < 3; poll++ {
		f.listSessions(t, "")
	}
	for _, reported := range []string{copySession + " left out", copyTemplate + " left out"} {
		if n := strings.Count(logs.String(), reported); n != 1 {
			t.Errorf("%q logged %d times over 4 polls, want once:\n%s", reported, n, logs.String())
		}
	}
	for _, quiet := range []string{"package (2)", "notes (1)"} {
		if strings.Contains(logs.String(), quiet) {
			t.Errorf("%q is not a session but was logged:\n%s", quiet, logs.String())
		}
	}
	if status, body := f.do(t, http.MethodPost, "/api/sessions/local:demo/run", `{"input":"hi"}`); status != http.StatusOK || strings.Contains(body, "event: error") {
		t.Fatalf("run: %d %s", status, body)
	}
	// The misnamed file cannot be opened under that name.
	if status, _ := f.do(t, http.MethodGet, "/api/sessions/local:demo%20%281%29", ""); status == http.StatusOK {
		t.Errorf("a session under the bad name answered %d", status)
	}

	valid, report := f.checkFiles(t)
	if valid {
		t.Fatalf("check passed with misnamed files:\n%s", report)
	}
	for _, want := range []string{"demo (1).json", "base (1).json"} {
		if !strings.Contains(report, want) {
			t.Errorf("check does not name %q:\n%s", want, report)
		}
	}
	for _, quiet := range []string{"package (2)", "notes (1)"} {
		if strings.Contains(report, quiet) {
			t.Errorf("check names %q, which is not a session:\n%s", quiet, report)
		}
	}

	// Renamed, the copy is a session at the next list, and the list is not answered 304.
	if err := os.Rename(copySession, filepath.Join(f.root, "sessions", "demo2.json")); err != nil {
		t.Fatal(err)
	}
	status, second, sessions := f.listSessions(t, etag)
	if status != http.StatusOK || second == etag || len(sessions) != 2 {
		t.Fatalf("after the rename: %d etag %q (was %q) sessions %+v", status, second, etag, sessions)
	}
	before := len(logs.String())
	f.listSessions(t, "")
	if strings.Contains(logs.String()[before:], copySession) {
		t.Errorf("the repaired file is still reported:\n%s", logs.String()[before:])
	}
}

// The cache profile catalog is served at /api/catalog/cache/<name> (a flat kind: one id, no
// category), over the same stack as the other catalogs. A copy of a profile under a name that
// cannot be used ("fast (1).json"), and a file named like a built-in profile (standard.json), is
// not listed or applied; jad check names it, and renaming it brings it back.
func TestCacheProfileCatalogRoutesAndMisnamedFiles(t *testing.T) {
	f := newLayoutFixtureWithBudget(t, nil, nil, func(*Config) {})
	for rel, text := range map[string]string{
		"cache/fast (1).json": `{"mode":"standard"}`,
		"cache/standard.json": `{"mode":"standard"}`,
		"cache/disabled.json": `{"mode":"disabled"}`,
		"cache/hour.json":     `{"mode":"standard","provider":"anthropic","ttl":"1h"}`,
		"cache/.hidden.json":  `{"mode":"nonsense"}`,
		"cache/notes.txt":     `not json`,
		"cache/nested/x.json": `{"mode":"nonsense"}`,
	} {
		if err := os.MkdirAll(filepath.Dir(f.path(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		f.overwrite(t, filepath.FromSlash(rel), text)
	}

	status, body := f.do(t, http.MethodGet, "/api/catalog/cache", "")
	if status != http.StatusOK || !strings.Contains(body, `"hour"`) || strings.Contains(body, "fast (1)") || strings.Contains(body, "standard") || strings.Contains(body, "disabled") || strings.Contains(body, "hidden") {
		t.Fatalf("list: %d %s", status, body)
	}
	if status, _ := f.do(t, http.MethodGet, "/api/catalog/cache/hour", ""); status != http.StatusOK {
		t.Fatalf("read: %d", status)
	}
	if status, _ := f.do(t, http.MethodGet, "/api/catalog/cache/standard", ""); status != http.StatusBadRequest {
		t.Fatalf("read of a built-in name: %d", status)
	}
	if status, _ := f.do(t, http.MethodGet, "/api/catalog/cache/hour?scope=workspace:local", ""); status != http.StatusNotFound {
		t.Fatalf("workspace scope: %d", status)
	}

	valid, report := f.checkFiles(t)
	if valid {
		t.Fatalf("check passed with misnamed files:\n%s", report)
	}
	for _, want := range []string{"fast (1).json", "standard.json", "disabled.json"} {
		if !strings.Contains(report, want) {
			t.Errorf("check does not name %q:\n%s", want, report)
		}
	}
	for _, quiet := range []string{"hour", ".hidden", "notes.txt", "nested"} {
		if strings.Contains(report, quiet) {
			t.Errorf("check names %q:\n%s", quiet, report)
		}
	}

	// Renamed or removed, the files are no problem; the copy is a profile at the next list.
	for _, name := range []string{"standard.json", "disabled.json"} {
		if err := os.Remove(f.path("cache/" + name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(f.path("cache/fast (1).json"), f.path("cache/fast.json")); err != nil {
		t.Fatal(err)
	}
	if valid, report := f.checkFiles(t); !valid {
		t.Fatalf("check after the repair:\n%s", report)
	}
	if status, body := f.do(t, http.MethodGet, "/api/catalog/cache", ""); status != http.StatusOK || !strings.Contains(body, `"fast"`) {
		t.Fatalf("list after the rename: %d %s", status, body)
	}

	// Write, read and delete through the flat route, with the conditions.
	send := func(method, path, body string, headers map[string]string) (int, string) {
		t.Helper()
		request, err := http.NewRequest(method, f.api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(data) + "|" + response.Header.Get("ETag")
	}
	const profile = `{"mode":"advanced","provider":"anthropic"}`
	status, created := send(http.MethodPut, "/api/catalog/cache/deep", profile, map[string]string{"If-None-Match": "*"})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, created)
	}
	etag := created[strings.LastIndex(created, "|")+1:]
	if status, body := send(http.MethodPut, "/api/catalog/cache/standard", profile, map[string]string{"If-None-Match": "*"}); status != http.StatusBadRequest || !strings.Contains(body, "built in") {
		t.Fatalf("a profile named like a built-in: %d %s", status, body)
	}
	if status, body := send(http.MethodPut, "/api/catalog/cache/team/deep", profile, map[string]string{"If-None-Match": "*"}); status != http.StatusNotFound {
		t.Fatalf("a category in a flat kind: %d %s", status, body)
	}
	if status, _ := send(http.MethodDelete, "/api/catalog/cache/deep", "", nil); status != http.StatusPreconditionRequired {
		t.Fatalf("delete without If-Match: %d", status)
	}
	if status, body := send(http.MethodDelete, "/api/catalog/cache/deep", "", map[string]string{"If-Match": etag}); status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", status, body)
	}
	if _, err := os.Stat(f.path("cache/deep.json")); !os.IsNotExist(err) {
		t.Fatalf("the profile is still on disk: %v", err)
	}
}
