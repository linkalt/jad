package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

func init() {
	// What the host offers is tried by hostNotes' own test; the file checks stay the same on
	// every host.
	checkOverlay = func(context.Context, string, time.Duration) error { return nil }
	checkPlanFallback = func(context.Context) error { return nil }
}

func TestCheckHostNotesSayWhatDoesNotWorkHere(t *testing.T) {
	works := func(context.Context) error { return nil }
	overlayWorks := func(context.Context, string, time.Duration) error { return nil }
	if notes := hostNotes(nil, overlayWorks, works); len(notes) != 0 {
		t.Fatalf("notes on a host where everything works: %q", notes)
	}
	var tried []string
	overlayFails := func(_ context.Context, executable string, _ time.Duration) error {
		tried = append(tried, executable)
		return errors.New("no --overlay")
	}
	fails := func(context.Context) error { return errors.New("no user namespaces") }
	sandboxes := []sessionfs.CheckedSandbox{
		{Settings: &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, Executable: "/opt/bwrap"}},
		{Settings: &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, Executable: sessionfs.DefaultSandboxExecutable}},
		{Settings: &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendCommand}},
	}
	notes := hostNotes(sandboxes, overlayFails, fails)
	if len(notes) != 3 || !strings.Contains(notes[0], "materialize auto") || !strings.Contains(notes[0], "no --overlay") || !strings.Contains(notes[2], "plan mode") || !strings.Contains(notes[2], "no user namespaces") {
		t.Fatalf("notes = %q", notes)
	}
	if strings.Join(tried, " ") != sessionfs.DefaultSandboxExecutable+" /opt/bwrap" {
		t.Fatalf("overlay tried with %q, want the default bwrap and each configured one once", tried)
	}
}

func TestCheckFilesWritesTheHostNotesBeforeTheSummary(t *testing.T) {
	overlay, fallback := checkOverlay, checkPlanFallback
	t.Cleanup(func() { checkOverlay, checkPlanFallback = overlay, fallback })
	checkPlanFallback = func(context.Context) error { return errors.New("no user namespaces") }
	_, out := newLayoutFixture(t).checkFiles(t)
	if !strings.HasPrefix(out, "note: plan mode: ") || !strings.HasSuffix(out, "checked 6 files, 0 problems\n") {
		t.Fatalf("output = %q", out)
	}
}

// F1: share_paths are never run without the folders, so a setting that names them is a problem
// of jad check where the overlay trial fails, and none where it works.
func TestCheckFilesRefusesShareEntriesWhereTheOverlayDoesNotWork(t *testing.T) {
	overlay := checkOverlay
	t.Cleanup(func() { checkOverlay = overlay })
	f := newLayoutFixture(t)
	f.overwrite(t, "sessions/demo.json", `{"schema_version":1,"cwd":"`+f.cwd+`","scope":{"profiles":["dev","review"]},"settings":{"sandbox":{"enabled":false,"isolation":{"mode":"worktree","share_paths":["node_modules"]}}}}`)
	if valid, out := f.checkFiles(t); !valid {
		t.Fatalf("the overlay works, yet: %s", out)
	}
	checkOverlay = func(_ context.Context, executable string, _ time.Duration) error {
		return errors.New("no --overlay in " + executable)
	}
	valid, out := f.checkFiles(t)
	if valid || !strings.Contains(out, "session demo sandbox.isolation: isolation.share_paths [\"node_modules\"] need the overlay materialiser") || !strings.Contains(out, "no --overlay in "+sessionfs.DefaultSandboxExecutable) {
		t.Fatalf("valid = %v, output %q", valid, out)
	}
	// A session whose isolation names no share_paths is not a problem on the same host.
	f.overwrite(t, "sessions/demo.json", `{"schema_version":1,"cwd":"`+f.cwd+`","scope":{"profiles":["dev","review"]},"settings":{"sandbox":{"enabled":false,"isolation":{"mode":"worktree"}}}}`)
	if valid, out := f.checkFiles(t); !valid || strings.Contains(out, "need the overlay materialiser") {
		t.Fatalf("without share_paths: %v %q", valid, out)
	}
}

// The overlay is tried once for each bwrap the settings name, and each setting is named.
func TestShareProblemsTryEachExecutableOnce(t *testing.T) {
	var tried []string
	overlay := func(_ context.Context, executable string, _ time.Duration) error {
		tried = append(tried, executable)
		return errors.New("fails")
	}
	custom := &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, Executable: "/opt/bwrap"}
	problems := shareProblems([]sessionfs.CheckedShares{
		{Where: "a", Paths: []string{"x"}},
		{Where: "b", Paths: []string{"x"}, Sandbox: custom},
		{Where: "c", Paths: []string{"y"}, Sandbox: &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendCommand}},
	}, overlay)
	if len(problems) != 3 || problems[1].ID != "b" || !strings.Contains(problems[1].Message, "/opt/bwrap") {
		t.Fatalf("problems = %+v", problems)
	}
	if strings.Join(tried, " ") != sessionfs.DefaultSandboxExecutable+" /opt/bwrap" {
		t.Fatalf("tried %q", tried)
	}
}

func (f *layoutFixture) checkFiles(t *testing.T) (bool, string) {
	t.Helper()
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: f.cwd, GlobalDir: f.global, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var out bytes.Buffer
	valid, err := CheckFiles(loaded.Roots, &out)
	if err != nil {
		t.Fatalf("CheckFiles: %v", err)
	}
	return valid, out.String()
}

func (f *layoutFixture) overwrite(t *testing.T, rel, text string) {
	t.Helper()
	if err := os.WriteFile(f.path(rel), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func treeSnapshot(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				snapshot[path] = "dir"
				return nil
			}
			data, err := os.ReadFile(path)
			snapshot[path] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func TestCheckFilesAcceptsAValidLayoutAndChangesNothing(t *testing.T) {
	f := newLayoutFixture(t)
	before := treeSnapshot(t, f.root, f.cwd)
	valid, out := f.checkFiles(t)
	if !valid || out != "checked 6 files, 0 problems\n" {
		t.Fatalf("valid = %v, output %q", valid, out)
	}
	after := treeSnapshot(t, f.root, f.cwd)
	if len(after) != len(before) {
		t.Fatalf("the check changed the file tree: %d entries before, %d after", len(before), len(after))
	}
	for path, content := range before {
		if after[path] != content {
			t.Errorf("%s changed", path)
		}
	}
}

func TestCheckFilesReportsEachBrokenFileOnce(t *testing.T) {
	cases := []struct {
		name    string
		rel     string
		text    string
		want    []string
		problem int
	}{
		{"model with an empty base_url", "models/openai/large.json", `{"provider":"openai","model":"m","api_key_env":"FIXTURE_KEY","base_url":""}`, []string{"model openai/large:", "base_url"}, 1},
		{"model that is not JSON", "models/openai/large.json", `{`, []string{"model openai/large:"}, 1},
		{"toolset with an unknown key", "tools/coding/none.json", `{"bogus":1}`, []string{"toolset coding/none:", "bogus"}, 1},
		{"toolset that names a missing server", "tools/coding/none.json", `{"mcp":{"ext/none":{}}}`, []string{"toolset coding/none:", "ext/none"}, 1},
		{"profile that names a missing toolset", "profiles/review/reviewer.json", `{"models":["openai/large"],"toolset":"coding/missing"}`, []string{"profile review/reviewer:", "coding/missing"}, 1},
		{"profile with an unknown key", "profiles/dev/coder.json", `{"models":["openai/small"],"toolset":"coding/none","bogus":1}`, []string{"profile dev/coder:", "bogus"}, 1},
		{"session with an unknown key", "sessions/demo.json", `{"schema_version":1,"cwd":"/","scope":{"profiles":["dev","review"]},"bogus":1}`, []string{"session demo:", "bogus"}, 1},
		{"session that still names an active profile", "sessions/demo.json", `{"schema_version":1,"cwd":"/","active_profile":"dev/coder"}`, []string{"session demo:", "active_profile"}, 1},
		{"session whose scope matches no profile", "sessions/demo.json", `{"schema_version":1,"cwd":"/","scope":{"profiles":["nothing"]}}`, []string{"session demo:", "nothing"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLayoutFixture(t)
			f.overwrite(t, tc.rel, tc.text)
			valid, out := f.checkFiles(t)
			if valid {
				t.Fatalf("a broken file was accepted: %s", out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if got := len(lines) - 1; got != tc.problem {
				t.Errorf("%d problem lines, want %d:\n%s", got, tc.problem, out)
			}
			if want := "problems"; !strings.HasSuffix(lines[len(lines)-1], want) {
				t.Errorf("last line = %q", lines[len(lines)-1])
			}
		})
	}
}

func TestCheckFilesLoadsEveryProfileOfASession(t *testing.T) {
	f := newLayoutFixture(t)
	// Each file is valid alone and the session's active profile loads. Only loading the
	// session with the other profile finds that its toolset sets hooks that the session
	// settings set as well.
	f.overwrite(t, "tools/coding/hooked.json", `{"hooks":{"enabled":true,"timeout_ms":5000,"post_tool":[{"name":"audit","argv":["true"]}]}}`)
	f.overwrite(t, "profiles/review/reviewer.json", `{"models":["openai/large"],"toolset":"coding/hooked"}`)
	f.overwrite(t, "sessions/demo.json", `{"schema_version":1,"cwd":"`+f.cwd+`","scope":{"profiles":["dev","review"]},"settings":{"hooks":{"enabled":false}}}`)
	valid, out := f.checkFiles(t)
	if valid || !strings.Contains(out, "session demo (profile review/reviewer):") || !strings.Contains(out, "hooks is set here and in the settings") {
		t.Fatalf("valid = %v, output %q", valid, out)
	}
	if strings.Count(out, "\n") != 2 {
		t.Fatalf("want one problem line and the summary:\n%s", out)
	}
}

func TestCheckFilesRefusesRootsWithoutTheCatalogLayout(t *testing.T) {
	var out bytes.Buffer
	if _, err := CheckFiles([]sessionfs.Root{{ID: "plain", Directory: t.TempDir()}}, &out); err == nil {
		t.Fatal("roots without the catalog layout were accepted")
	}
}

func TestCheckFilesFindsBrokenSubagentReferences(t *testing.T) {
	cases := []struct {
		name string
		text func(agentsDir string) string
		want string
	}{
		{"agents_dir that does not exist", func(dir string) string {
			return `{"native":{"async":{},"subagent":{"agents_dir":["` + dir + `/missing"]}}}`
		}, "agents_dir"},
		{"agent that names a missing toolset", func(string) string {
			return `{"native":{"async":{},"subagent":{"agents":{"helper":{"description":"d","instructions":"p","model":"openai/small","toolset":"coding/missing"}}}}}`
		}, "coding/missing"},
		{"agent that names a missing model", func(string) string {
			return `{"native":{"async":{},"subagent":{"agents":{"helper":{"description":"d","instructions":"p","model":"openai/missing"}}}}}`
		}, "openai/missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLayoutFixture(t)
			f.overwrite(t, "tools/coding/none.json", tc.text(f.cwd))
			valid, out := f.checkFiles(t)
			if valid || !strings.Contains(out, tc.want) {
				t.Fatalf("valid = %v, output %q, want a problem naming %q", valid, out, tc.want)
			}
		})
	}
}

func TestCheckFilesReportsTwoSessionsThatFailWithTheSameMessage(t *testing.T) {
	f := newLayoutFixture(t)
	// Both sessions fail in the sub-agent's toolset, whose message names the agent and the
	// toolset but not the session, so the two lines are told apart only by the session.
	f.overwrite(t, "tools/coding/hooked.json", `{"hooks":{"enabled":true,"timeout_ms":5000,"post_tool":[{"name":"audit","argv":["true"]}]}}`)
	f.overwrite(t, "tools/coding/none.json", `{"native":{"async":{},"subagent":{"agents":{"helper":{"description":"d","instructions":"p","model":"openai/small","toolset":"coding/hooked"}}}}}`)
	body := `{"schema_version":1,"cwd":"` + f.cwd + `","scope":{"profiles":["dev"]},"settings":{"hooks":{"enabled":false}}}`
	f.overwrite(t, "sessions/demo.json", body)
	f.overwrite(t, "sessions/second.json", body)
	valid, out := f.checkFiles(t)
	if valid {
		t.Fatalf("broken sessions were accepted: %s", out)
	}
	for _, id := range []string{"session demo:", "session second:"} {
		if !strings.Contains(out, id) {
			t.Errorf("output lacks %q:\n%s", id, out)
		}
	}
}

func TestCheckFilesChecksTheOtherSessionsWhenOneCannotBeRead(t *testing.T) {
	f := newLayoutFixture(t)
	f.overwrite(t, "sessions/second.json", `{"schema_version":1,"cwd":"`+f.cwd+`","scope":{"profiles":["dev"]},"bogus":1}`)
	unreadable := filepath.Join(f.root, "sessions", "demo.json")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	if _, err := os.ReadFile(unreadable); err == nil {
		t.Skip("the file is readable despite mode 0, as for root")
	}
	valid, out := f.checkFiles(t)
	if valid {
		t.Fatalf("broken sessions were accepted: %s", out)
	}
	for _, want := range []string{"session demo:", "permission denied", "session second:", "bogus"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A sandbox that loads can still fail to start on this machine; jad check starts it once and
// reports the session, and a sandbox that starts adds no problem.
func TestCheckFilesStartsTheEnabledSandbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell")
	}
	for _, test := range []struct {
		script string
		valid  bool
	}{{`exec "$@"`, true}, {`echo "bwrap: No permissions to create new namespace" >&2; exit 1`, false}} {
		f := newLayoutFixture(t)
		sandbox, _ := json.Marshal(map[string]any{"enabled": true, "backend": "command", "command": []string{"sh", "-c", test.script, "sandbox"}})
		f.overwrite(t, "sessions/demo.json", `{"schema_version":1,"cwd":"`+f.cwd+`","scope":{"profiles":["dev"]},"settings":{"sandbox":`+string(sandbox)+`}}`)
		valid, out := f.checkFiles(t)
		if valid != test.valid {
			t.Fatalf("%s: valid = %v, output %q", test.script, valid, out)
		}
		if !test.valid && !strings.Contains(out, "session demo: sandbox: a trial start in the sandbox failed, so every sandboxed call would fail: bwrap: No permissions to create new namespace") {
			t.Fatalf("output %q", out)
		}
	}
}

// path is where a fixture file lives: the shared catalogs and global.json in the global folder, the
// rest (profiles, sessions, state) in the workspace's .jad.
func (f *layoutFixture) path(rel string) string {
	for _, shared := range []string{"models/", "tools/", "mcp/", "remotes/", "sandbox/", "cache/"} {
		if strings.HasPrefix(rel, shared) {
			return filepath.Join(f.global, rel)
		}
	}
	if rel == "global.json" {
		return filepath.Join(f.global, rel)
	}
	return filepath.Join(f.root, rel)
}

// bindRemote gives the fixture's session "demo" a binding to the workspace "local" of the server at
// url and a key for it that reads the token from JAD_REMOTE_E2E: the binding file in G/remotes,
// the key file in G/auth/keys, and the key in the session's remote_keys.
func (f *layoutFixture) bindRemote(t *testing.T, name, url string) {
	t.Helper()
	binding := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"local","timeout_ms":5000,"poll_ms":300,"lost_after_ms":1500,"retries":1}}`, url)
	key := `{"kind":"remote_key","binding":"` + name + `","token_env":"JAD_REMOTE_E2E"}`
	for path, text := range map[string]string{
		filepath.Join(f.global, "remotes", name+".json"):      binding,
		filepath.Join(f.global, "auth", "keys", name+".json"): key,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := f.path("sessions/demo.json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var session map[string]any
	if err := json.Unmarshal(data, &session); err != nil {
		t.Fatal(err)
	}
	keys, _ := session["remote_keys"].([]any)
	session["remote_keys"] = append(keys, name)
	if data, err = json.Marshal(session); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// SEC-03: a sandbox template listing a name no sandbox covers (a misspelt exec) is a note of jad
// check, not a problem: the check stays valid and the file still loads.
func TestCheckFilesNotesUnrecognizedSandboxTools(t *testing.T) {
	f := newLayoutFixture(t)
	if err := os.MkdirAll(filepath.Join(f.global, "sandbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.global, "sandbox", "typo.json"), []byte(`{"enabled":false,"tools":["exc","exec"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	valid, out := f.checkFiles(t)
	if !valid || !strings.Contains(out, `note: `) || !strings.Contains(out, `typo.json: sandbox: unrecognized sandbox.tools ["exc"]`) || !strings.HasSuffix(out, ", 0 problems\n") {
		t.Fatalf("valid %v, output = %q", valid, out)
	}
	if strings.Count(out, "unrecognized sandbox.tools") != 1 {
		t.Fatalf("output = %q", out)
	}
}

// jad check reports each place the operator opted into a cleartext network path (allow_insecure_tcp) as a
// warning, and nothing for a loopback address, a unix socket, a listen_unix server or an unset opt-in.
func TestCheckRemoteTransportWarningsNameTheOptedInCleartextPaths(t *testing.T) {
	remotes := t.TempDir()
	bindings := map[string]string{
		"vpn-box":    `{"schema_version":1,"kind":"remote","remote":{"url":"http://10.8.0.2:8787","workspace":"demo","allow_insecure_tcp":true}}`,
		"local-box":  `{"schema_version":1,"kind":"remote","remote":{"url":"http://127.0.0.1:8787","workspace":"demo","allow_insecure_tcp":true}}`,
		"socket-box": `{"schema_version":1,"kind":"remote","remote":{"url":"unix:///run/jad/remote.sock","workspace":"demo","allow_insecure_tcp":true}}`,
		"bad-box":    `{"schema_version":1,"kind":"remote","remote":{"url":"http://10.8.0.3:8787","workspace":"demo"}}`,
	}
	for name, body := range bindings {
		if err := os.WriteFile(filepath.Join(remotes, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	roots := []sessionfs.Root{{Layout: &sessionfs.Layout{Workspace: t.TempDir(), Remotes: remotes}}}
	warn := func(server sessionfs.ServerSettings) string {
		var out strings.Builder
		CheckRemoteTransportWarnings(roots, server, &out)
		return out.String()
	}
	text := warn(sessionfs.ServerSettings{Host: "127.0.0.1"})
	if !strings.Contains(text, "warning: remote binding vpn-box reaches http://10.8.0.2:8787 over plain http") {
		t.Errorf("no warning for the non-loopback binding:\n%s", text)
	}
	for _, quiet := range []string{"local-box", "socket-box", "bad-box", "server.remote_api"} {
		if strings.Contains(text, quiet) {
			t.Errorf("unexpected warning naming %s:\n%s", quiet, text)
		}
	}
	api := func(host string, enabled, optIn bool, listenUnix string) sessionfs.ServerSettings {
		return sessionfs.ServerSettings{Host: host, RemoteAPI: sessionfs.RemoteAPISettings{Enabled: enabled, AllowInsecureTCP: optIn, ListenUnix: listenUnix}}
	}
	if text := warn(api("10.8.0.2", true, true, "")); !strings.Contains(text, "warning: server.remote_api answers on 10.8.0.2 over plain http") {
		t.Errorf("no warning for the server:\n%s", text)
	}
	for name, server := range map[string]sessionfs.ServerSettings{
		"loopback host":   api("127.0.0.1", true, true, ""),
		"no opt-in":       api("10.8.0.2", true, false, ""),
		"remote api off":  api("10.8.0.2", false, true, ""),
		"listen_unix set": api("10.8.0.2", true, true, "/run/jad/remote.sock"),
	} {
		if strings.Contains(warn(server), "server.remote_api answers") {
			t.Errorf("%s: unexpected server warning", name)
		}
	}
	var none strings.Builder
	CheckRemoteTransportWarnings(nil, sessionfs.ServerSettings{}, &none)
	if none.Len() != 0 {
		t.Errorf("no roots: %q", none.String())
	}
}

func TestCheckAdminTransportWarningsNameTheOptedInCleartextAdminAPI(t *testing.T) {
	warned := func(server sessionfs.ServerSettings) string {
		var out strings.Builder
		CheckAdminTransportWarnings(server, &out)
		return out.String()
	}
	if got := warned(sessionfs.ServerSettings{Host: "10.8.0.2", AllowInsecureTCP: true}); !strings.Contains(got, "warning: the admin API answers on 10.8.0.2 over plain http (server.allow_insecure_tcp)") {
		t.Errorf("opted-in non-loopback host: %q", got)
	}
	for name, server := range map[string]sessionfs.ServerSettings{
		"no opt-in":           {Host: "10.8.0.2"},
		"loopback with it":    {Host: "127.0.0.1", AllowInsecureTCP: true},
		"localhost with it":   {Host: "localhost", AllowInsecureTCP: true},
		"remote opt-in alone": {Host: "10.8.0.2", RemoteAPI: sessionfs.RemoteAPISettings{Enabled: true, AllowInsecureTCP: true}},
	} {
		if got := warned(server); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
