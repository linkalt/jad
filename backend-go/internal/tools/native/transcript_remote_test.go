package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
)

func readerWithEntry(t *testing.T, profiles string) remoteReader {
	t.Helper()
	dir := t.TempDir()
	extra := ""
	if profiles != "" {
		extra += `,"profiles":[` + profiles + `]`
	}
	body := `{"kind":"remote","remote":{"url":"http://example.invalid:8787","workspace":"proj"` + extra + `}}`
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)
	return remoteReader{names: []string{"peer"}, directory: hub.Directory(dir)}
}

func TestRemoteSelectorSwitchListAndEntryGlobs(t *testing.T) {
	r := readerWithEntry(t, `"review/*"`)
	if _, failure := r.selector("profile_transcript", "remote:peer/main/dev/coder"); failure == nil || failure.code != "remote_not_allowed" {
		t.Fatalf("the entry's profile globs apply: %+v", failure)
	}
	if _, failure := r.selector("profile_transcript", "remote:peer/main/review/a"); failure != nil {
		t.Fatalf("%+v", failure)
	}
	off := r
	off.names = nil
	if _, failure := off.selector("profile_transcript", "remote:peer/main/review/a"); failure == nil || failure.code != "remote_disabled" {
		t.Fatalf("%+v", failure)
	}
	other := r
	other.names = []string{"another"}
	if _, failure := other.selector("profile_transcript", "remote:peer/main/review/a"); failure == nil || failure.code != "unknown_remote" {
		t.Fatalf("%+v", failure)
	}
}

func TestRewriteRemoteOutputPrefixesPathsAndCursorsOnly(t *testing.T) {
	in := `{"id":"remote","status":"ok","summary":"2 profiles of session demo"}

--- INFORMATION ---
truncated: true
cursor: abc123

--- CONTENT token=t1 encoding=utf8 ---
each line: kind name
profile dev/coder | active x | 5 bytes | backup no | path local:proj/demo/dev/coder
run sub_0123abcd | done | agent a | path subagent:proj/demo/dev/coder/sub_0123abcd
profile evil | path /etc/passwd
--- END CONTENT token=t1 ---
`
	out := rewriteRemoteOutputForTool(in, "peer", "", "transcripts", 0)
	for _, want := range []string{"cursor: remote:peer/abc123", "path remote:peer/demo/dev/coder", "path remote:peer/subagent:demo/dev/coder/sub_0123abcd", "path /etc/passwd\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "remote:peer//etc") {
		t.Error("a path that is not a known kind must be left alone")
	}
	cut := rewriteRemoteOutputForTool(in, "peer", "", "transcripts", 40)
	if !strings.Contains(cut, "--- END CONTENT token=t1 ---") || len(cut) >= len(out) {
		t.Fatalf("content must be cut but stay well-formed:\n%s", cut)
	}
	// With no workspace known, only a first segment that can be a workspace is taken for one.
	for _, text := range []string{`local:x","other":"a/b`, "local:/a/b", "subagent:a b/c"} {
		if got, ok := rewriteRemoteSelector(text, "remote:peer/", ""); ok || got != text {
			t.Errorf("%q was rewritten to %q", text, got)
		}
	}
	if got := rewriteRemoteOutputForTool("plain text", "peer", "", "transcripts", 5); got != "plain text" {
		t.Fatalf("%q", got)
	}
}

func TestSplitRemoteCursor(t *testing.T) {
	if name, inner, ok := splitRemoteCursor("remote:peer/abc_-123"); !ok || name != "peer" || inner != "abc_-123" {
		t.Fatalf("%q %q %v", name, inner, ok)
	}
	for _, bad := range []string{"", "abc", "remote:peer", "remote:peer/", "remote:peer/a/b", "remote:peer/a:b", "remote:/abc"} {
		if _, _, ok := splitRemoteCursor(bad); ok {
			t.Errorf("%q is not a wrapped cursor", bad)
		}
	}
}

// The remote:<binding> reads of the workspace layout: the session is always written bare, the
// request goes out as local:<workspace>/<session>/... (subagent:<workspace>/...), and the paths the
// remote prints come back without the workspace, so a path the model reads is a path it can write
// again. A path of another workspace is left as it is.
func TestBindingReaderQualifiesTheSessionAndRewritesTheAnswer(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(`{"kind":"remote","remote":{"url":"http://10.0.0.2:8787","workspace":"proj"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := remote.NewHub(nil)
	defer hub.Close()
	reader := remoteReader{names: []string{"peer"}, directory: hub.Directory(dir).Scoped(remote.Scope{})}
	for _, c := range []struct {
		tool, reference, want string
	}{
		{"profile_transcript", "remote:peer/main/review/security", "local:proj/main/review/security"},
		{"transcripts", "remote:peer/main", "local:proj/main"},
		{"transcripts", "remote:peer/main/review/security", "local:proj/main/review/security"},
	} {
		got, failure := reader.selector(c.tool, c.reference)
		if failure != nil || got != c.want {
			t.Errorf("%s %s: %q %v, want %q", c.tool, c.reference, got, failure, c.want)
		}
	}
	for _, c := range []struct{ tool, bad string }{
		{"profile_transcript", "remote:peer"},
		{"profile_transcript", "remote:peer/profile:main/review/security"},
		{"profile_transcript", "remote:peer/profile:review/security"},
		{"profile_transcript", "remote:peer/session:main"},
		{"profile_transcript", "remote:peer/proj:main/review/security"},
		{"profile_transcript", "remote:peer/local:proj/main/review/security"},
		{"profile_transcript", "remote:peer/review/security"},
		{"profile_transcript", "remote:peer/main"},
		{"profile_transcript", "remote:peer/path:/etc/passwd"},
		{"profile_transcript", "remote:peer/main/review/security/extra"},
		{"profile_transcript", "remote:peer/subagent:review/security/sub_0123abcd"},
		{"profile_transcript", "remote:peer/subagent:main/review/security/sub_0123abcd"},
		{"transcripts", "remote:peer/session:main"},
		{"transcripts", "remote:peer/profile:main/review/security"},
		{"transcripts", "remote:peer/subagent:main/review/security/sub_0123abcd"},
		{"transcripts", "remote:peer/main/review"},
	} {
		if got, failure := reader.selector(c.tool, c.bad); failure == nil {
			t.Errorf("%s %s was accepted as %q", c.tool, c.bad, got)
		} else if failure.code != "bad_remote_reference" {
			t.Errorf("%s %s: %+v", c.tool, c.bad, failure)
		}
	}
	in := `{"id":"remote","status":"ok","summary":"1 profile"}

--- INFORMATION ---
cursor: abc

--- CONTENT token=t1 encoding=utf8 ---
profile review/security | active x | 5 bytes | backup no | path local:proj/main/review/security
run sub_0123abcd | done | agent a | path subagent:proj/main/review/security/sub_0123abcd
profile other | path local:other/main/review/security
run other | path subagent:other/main/review/security/sub_0123abcd
--- END CONTENT token=t1 ---
`
	out := rewriteRemoteOutputForTool(in, "peer", "proj", "transcripts", 0)
	for _, want := range []string{"path remote:peer/main/review/security", "path remote:peer/subagent:main/review/security/sub_0123abcd", "path local:other/main/review/security", "path subagent:other/main/review/security/sub_0123abcd"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// Each rewritten path reads again through the selector as the wire path the remote printed.
	for _, c := range []struct{ tool, printed string }{
		{"profile_transcript", "local:proj/main/review/security"},
		{"transcripts", "local:proj/main"},
	} {
		local, ok := rewriteRemoteSelector(c.printed, "remote:peer/", "proj")
		if !ok {
			t.Fatalf("%s was not rewritten", c.printed)
		}
		if wire, failure := reader.selector(c.tool, local); failure != nil || wire != c.printed {
			t.Errorf("%s -> %s -> %q %v", c.printed, local, wire, failure)
		}
	}
	// The summary of a V1 answer starts with the path the transcript was read by.
	v1 := `{"id":"remote","status":"ok","summary":"local:proj/main/review/security: 3 steps"}` + "\n"
	if got := rewriteRemoteOutputForTool(v1, "peer", "proj", "transcripts", 0); !strings.Contains(got, `"summary":"remote:peer/main/review/security: 3 steps"`) {
		t.Errorf("v1 summary: %s", got)
	}
	v1Run := `{"id":"remote","status":"ok","summary":"subagent:proj/main/review/security/sub_0123abcd: 1 step"}` + "\n"
	if got := rewriteRemoteOutputForTool(v1Run, "peer", "proj", "transcripts", 0); !strings.Contains(got, `"summary":"remote:peer/subagent:main/review/security/sub_0123abcd: 1 step"`) {
		t.Errorf("v1 run summary: %s", got)
	}
	v1Other := `{"id":"remote","status":"ok","summary":"local:other/main/review/security: 3 steps"}` + "\n"
	if got := rewriteRemoteOutputForTool(v1Other, "peer", "proj", "transcripts", 0); !strings.Contains(got, `"summary":"local:other/main/review/security: 3 steps"`) {
		t.Errorf("v1 summary of another workspace: %s", got)
	}
}
