package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

func remoteUser(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}, "__agent_session_input_batch_id": "b", "__agent_session_input_batch_index": 0})
	return string(raw) + "\n"
}

func remoteAnswer(turn int, text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": turn, "session_step": 1, "response": map[string]any{"id": "r", "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}}}})
	return string(raw) + "\n"
}

var remoteTranscriptJSONL = remoteUser("what is the secret question") + remoteAnswer(1, "the answer is forty-two")

// transcriptSettings are the settings of the profile_transcript tool for a session whose remote
// bindings are names (none when allow is false: a session without a key reaches no remote).
func transcriptSettings(allow bool, names ...string) sessionfs.ExtensionProfileTranscriptSettings {
	if !allow {
		names = nil
	}
	return sessionfs.ExtensionProfileTranscriptSettings{
		ResponseMaxBytes: 64 << 10, LineMaxBytes: 1 << 20, ScanMaxBytes: 16 << 20, SuggestMax: 20, TimeoutMs: 10_000,
		PreviewBytes: 200, ValueBytes: 80, MaxListEntries: 100, MaxDetailBytes: 16 << 10, IndexCacheEntries: 8,
		AllowChildren: true, Remotes: names,
	}
}

func transcriptsSettings(allow bool, names ...string) sessionfs.NativeTranscriptsSettings {
	if !allow {
		names = nil
	}
	return sessionfs.NativeTranscriptsSettings{MaxEntries: 50, ScanMaxEntries: 2000, TimeoutMs: 10_000, AllowChildren: true, Remotes: names}
}

// writeRemoteTranscript puts a messages.jsonl into the server's profile and returns its path.
func writeRemoteTranscript(t *testing.T, server *remoteServer, profile, content string) string {
	t.Helper()
	target, err := profileMessenger{resolver: server.service.resolver}.Profile(context.Background(), profileMessageOwner, "demo", profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(target.Files.Messages), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Files.Messages, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return target.Files.Messages
}

type remoteReaders struct {
	transcript, transcripts tools.Tool
	client                  *remoteClient
}

func startRemoteReaders(t *testing.T, server *remoteServer, allow bool, names ...string) remoteReaders {
	t.Helper()
	client := startRemoteClient(t, server.url, "")
	directory := client.directory
	transcript, err := native.NewProfileTranscriptToolWithRemotes(transcriptSettings(allow, names...), native.TranscriptFiles{}, nil, directory)
	if err != nil {
		t.Fatal(err)
	}
	transcripts, err := native.NewTranscriptsToolWithRemotes(transcriptsSettings(allow, names...), native.TranscriptFiles{}, nil, nil, nil, directory)
	if err != nil {
		t.Fatal(err)
	}
	return remoteReaders{transcript: transcript, transcripts: transcripts, client: client}
}

func (r remoteReaders) run(t *testing.T, tool tools.Tool, arguments map[string]any) string {
	t.Helper()
	res, err := tool.ExecuteResult(context.Background(), arguments, tools.ExecutionContext{CallID: "call", SessionKey: r.client.owner})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var remoteCursorLine = regexp.MustCompile(`"cursor":"([^"]+)"`)

func TestRemoteTranscriptsListAndReadWithoutPathsOrTokens(t *testing.T) {
	server, _ := e2eServer(t)
	file := writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	readers := startRemoteReaders(t, server, true, "peer")

	// The profiles of a session are listed by profile_info; transcripts only redirects there.
	if moved := readers.run(t, readers.transcripts, map[string]any{"path": "remote:peer/demo"}); !strings.Contains(moved, "profiles_moved") {
		t.Fatalf("a profile listing is redirected:\n%s", moved)
	}

	again := readers.run(t, readers.transcripts, map[string]any{"path": "remote:peer"})
	if strings.Contains(again, file) || strings.Contains(again, "messages.jsonl") || strings.Contains(again, e2eToken) {
		t.Fatalf("remote:<name> leaks:\n%s", again)
	}

	read := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if !strings.Contains(read, "1.2 assistant: the answer is forty-two") || v2ResultError(read) != "" {
		t.Fatalf("list:\n%s", read)
	}
	if strings.Contains(read, file) || strings.Contains(read, "messages.jsonl") {
		t.Fatalf("a remote read must show no file:\n%s", read)
	}
	if head, _, _ := strings.Cut(read, "\n"); !strings.Contains(head, `"profile":"remote:peer/demo/dev/coder"`) {
		t.Fatalf("the head names the profile as remote:<binding>/...:\n%s", read)
	}

	search := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder", "search": []any{"FORTY", "two"}})
	if !strings.Contains(search, "1.2 assistant: the answer is forty-two") || strings.Contains(search, "1.1 user") {
		t.Fatalf("search:\n%s", search)
	}
	part := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder", "part": []any{"user"}, "turn_part": []any{"1"}})
	if !strings.Contains(part, "1.1 user: what is the secret question") || strings.Contains(part, "forty-two") {
		t.Fatalf("part and turn_part:\n%s", part)
	}
	detail := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder", "get_part": []any{"1.2", "9.9"}})
	if !strings.Contains(detail, "the answer is forty-two") || !strings.Contains(detail, `"missing":["9.9"]`) {
		t.Fatalf("get_part:\n%s", detail)
	}
	// file:// ignores profile and is a local read, which allow_file leaves off here.
	file2 := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder", "source": "file://" + file})
	if !strings.Contains(file2, "transcript_file_disabled") || strings.Contains(file2, "forty-two") || strings.Contains(file2, "secret question") {
		t.Fatalf("file:// must not read through the remote profile:\n%s", file2)
	}
	// A binding has no default session: the session is always written.
	short := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/dev/coder"})
	if strings.Contains(short, "forty-two") {
		t.Fatalf("a binding must not fill in a session:\n%s", short)
	}
}

func TestRemoteTranscriptCursorIsWrappedAndContinues(t *testing.T) {
	server, _ := e2eServer(t)
	var lines strings.Builder
	for i := 0; i < 70; i++ {
		lines.WriteString(remoteUser(fmt.Sprintf("question %d", i)))
		lines.WriteString(remoteAnswer(i+1, fmt.Sprintf("answer %d", i)))
	}
	writeRemoteTranscript(t, server, "dev/coder", lines.String())
	readers := startRemoteReaders(t, server, true, "peer")
	first := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	match := remoteCursorLine.FindStringSubmatch(first)
	if match == nil || !strings.HasPrefix(match[1], "remote:peer/") {
		t.Fatalf("140 parts exceed one page, so a cursor with the remote prefix is expected:\n%s", first)
	}
	if !strings.Contains(first, "70.2 ") || !strings.Contains(first, "21.1 ") || strings.Contains(first, "20.2 ") {
		t.Fatalf("first page is the newest parts:\n%s", first)
	}
	next := readers.run(t, readers.transcript, map[string]any{"cursor": match[1]})
	if v2ResultError(next) != "" || !strings.Contains(next, "20.2 ") || !strings.Contains(next, "1.1 ") || strings.Contains(next, "21.1 ") {
		t.Fatalf("the cursor continues toward older parts:\n%s", next)
	}
	if out := readers.run(t, readers.transcript, map[string]any{"cursor": match[1], "profile": "remote:peer/demo/dev/coder"}); !strings.Contains(out, "conflicting_selectors") {
		t.Fatalf("cursor with path:\n%s", out)
	}
	if out := readers.run(t, readers.transcript, map[string]any{"cursor": "remote:peer/@@@"}); v2ResultError(out) == "" {
		t.Fatalf("a forged cursor must fail on the remote, not crash:\n%s", out)
	}
	off := startRemoteReaders(t, server, false)
	if out := off.run(t, off.transcript, map[string]any{"cursor": match[1]}); !strings.Contains(out, "remote_disabled") {
		t.Fatalf("a wrapped cursor is a remote read and obeys the switch:\n%s", out)
	}
}

func TestRemoteTranscriptSwitchOffTokenDeniedAndScope(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	grant := func(extra string) string { return tokenTable(tokenRow("client", e2eToken, extra)) }
	server := startRemoteServer(t, f, grant(`"profiles":["demo/review/*"],"actions":["message","status","stop","transcripts"]`))
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)

	off := startRemoteReaders(t, server, false)
	out := off.run(t, off.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if !strings.Contains(out, "remote_disabled") {
		t.Fatalf("the local switch is off by default:\n%s", out)
	}
	if out = off.run(t, off.transcripts, map[string]any{"path": "remote:peer/demo"}); !strings.Contains(out, "remote_disabled") {
		t.Fatalf("transcripts too:\n%s", out)
	}

	on := startRemoteReaders(t, server, true, "peer")
	out = on.run(t, on.transcript, map[string]any{"profile": "remote:other/demo/dev/coder"})
	if !strings.Contains(out, "unknown_remote") {
		t.Fatalf("a remote not in the tool's list:\n%s", out)
	}
	out = on.run(t, on.transcript, map[string]any{"profile": "remote:peer/path:/etc/passwd"})
	if !strings.Contains(out, "bad_remote_reference") || strings.Contains(out, "root:") {
		t.Fatalf("path: is never read on a remote:\n%s", out)
	}
	out = on.run(t, on.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if v2ResultError(out) == "" || strings.Contains(out, "forty-two") || strings.Contains(out, "demo.json") {
		t.Fatalf("a profile outside the token's globs must not be readable:\n%s", out)
	}
	listed := on.run(t, on.transcripts, map[string]any{"path": "remote:peer/demo"})
	if strings.Contains(listed, "dev/coder") {
		t.Fatalf("the listing shows only what the token reaches:\n%s", listed)
	}

	noTranscripts := startRemoteServer(t, f, grant(`"profiles":["*/*/*"],"actions":["message","status","stop"]`))
	denied := startRemoteReaders(t, noTranscripts, true, "peer")
	out = denied.run(t, denied.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if !strings.Contains(out, "remote_forbidden") || strings.Contains(out, e2eToken) {
		t.Fatalf("a token without the transcripts action:\n%s", out)
	}
}

func TestRemoteTranscriptAPIRejectsUnknownKeysAndPaths(t *testing.T) {
	server, _ := e2eServer(t)
	file := writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	get := func(query string) (int, map[string]any) {
		return server.call(t, "GET", remoteapi.Prefix+"/profile_transcript?"+query, e2eToken, nil)
	}
	cases := map[string]string{
		"unknown key":     "profile=" + url.QueryEscape("demo/dev/coder") + "&bogus=1",
		"old tool key":    "profile=" + url.QueryEscape("demo/dev/coder") + "&turns=1",
		"path: forbidden": "profile=" + url.QueryEscape("path:/etc/passwd"),
		"subagent run":    "profile=" + url.QueryEscape("subagent:demo/dev/coder/sub_00000001"),
		"own transcript":  "source=backup",
		"no session":      "profile=" + url.QueryEscape("dev/coder"),
		"traversal":       "profile=" + url.QueryEscape("local:local/demo/../coder"),
		"repeated key":    "profile=a&profile=b",
		"empty value":     "profile=" + url.QueryEscape("demo/dev/coder") + "&source=",
	}
	for name, query := range cases {
		if status, body := get(query); status != 400 {
			t.Errorf("%s: %d %v", name, status, body)
		}
	}
	address := url.QueryEscape("demo/dev/coder")
	if status, body := get("profile=" + address); status != 200 || !strings.Contains(fmt.Sprint(body["output"]), "forty-two") {
		t.Fatalf("a valid read: %d %v", status, body)
	}
	// The list keys repeat; the profile address is qualified with the token's workspace.
	if status, body := get("profile=" + address + "&search=forty&search=two&part=assistant"); status != 200 || !strings.Contains(fmt.Sprint(body["output"]), "1.2 assistant: the answer is forty-two") {
		t.Fatalf("a search read: %d %v", status, body)
	}
	if status, body := get("profile=" + address + "&get_part=1.2"); status != 200 || !strings.Contains(fmt.Sprint(body["output"]), "the answer is forty-two") {
		t.Fatalf("a get_part read: %d %v", status, body)
	}
	// The server never reads a file: the tool answers transcript_file_disabled, whatever profile says.
	if status, body := get("profile=" + address + "&source=" + url.QueryEscape("file://"+file)); status != 200 || !strings.Contains(fmt.Sprint(body["output"]), "transcript_file_disabled") || strings.Contains(fmt.Sprint(body["output"]), "forty-two") {
		t.Fatalf("a file:// read: %d %v", status, body)
	}
	if status, _ := server.call(t, "GET", remoteapi.Prefix+"/profile_transcript?profile=x", "", nil); status != 401 {
		t.Fatalf("no token: %d", status)
	}
	// The retired route is gone.
	if status, _ := server.call(t, "GET", remoteapi.Prefix+"/transcript?path="+address, e2eToken, nil); status == 200 {
		t.Fatalf("the transcript route still answers: %d", status)
	}
}

var _ = remote.Prefix

// A reader of the remote API sees another profile's reasoning as hidden: the part keeps its number,
// its text is neither listed, searched nor read, and no result names a file.
func TestRemoteProfileTranscriptHidesReasoningAndPaths(t *testing.T) {
	server, _ := e2eServer(t)
	reasoning, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": 1, "session_step": 1, "response": map[string]any{"id": "r", "output": []any{
		map[string]any{"type": "reasoning", "id": "rs", "summary": []any{}, "content": []any{map[string]any{"type": "reasoning_text", "text": "private thoughts about plums"}}},
		map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "the visible answer"}}},
	}}})
	file := writeRemoteTranscript(t, server, "dev/coder", remoteUser("a question")+string(reasoning)+"\n")
	get := func(query string) string {
		status, body := server.call(t, "GET", remoteapi.Prefix+"/profile_transcript?profile="+url.QueryEscape("demo/dev/coder")+query, e2eToken, nil)
		if status != 200 {
			t.Fatalf("%s: %d %v", query, status, body)
		}
		return fmt.Sprint(body["output"])
	}
	listed := get("")
	if !strings.Contains(listed, "1.2 reasoning: [reasoning hidden]") || !strings.Contains(listed, "1.3 assistant: the visible answer") || strings.Contains(listed, "plums") {
		t.Fatalf("list:\n%s", listed)
	}
	if found := get("&search=plums"); strings.Contains(found, "plums") || !strings.Contains(found, "no_matching_parts") {
		t.Fatalf("search must not match hidden reasoning:\n%s", found)
	}
	if read := get("&get_part=1.2"); strings.Contains(read, "plums") || !strings.Contains(read, "reasoning_denied") {
		t.Fatalf("get_part of hidden reasoning:\n%s", read)
	}
	for _, out := range []string{listed, get("&get_part=1.3"), get("&part=reasoning")} {
		if strings.Contains(out, file) || strings.Contains(out, "messages.jsonl") {
			t.Fatalf("a result names a file:\n%s", out)
		}
	}
}

func TestRemoteTranscriptOutageAndRedirectGiveCleanErrors(t *testing.T) {
	server, _ := e2eServer(t)
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	readers := startRemoteReaders(t, server, true, "peer")
	server.gate.cut.Store(true)
	out := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if !strings.Contains(out, "remote_unreachable") || strings.Contains(out, e2eToken) || strings.Contains(out, "127.0.0.1") || strings.Contains(out, "/api/remote") {
		t.Fatalf("a cut connection:\n%s", out)
	}
	server.gate.cut.Store(false)
	if out = readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"}); !strings.Contains(out, "forty-two") {
		t.Fatalf("the next call works again:\n%s", out)
	}
}

func TestRemoteTranscriptErrorsLeakNoPathNorOutOfScopeName(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("narrow", remoteTestSecret, `"profiles":["demo/review/*"],"actions":["transcripts"]`)))
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	read := func(tool, path string) string {
		key := "path"
		if tool == "profile_transcript" {
			key = "profile"
		}
		_, body := server.call(t, "GET", remoteapi.Prefix+"/"+tool+"?"+key+"="+url.QueryEscape(path), remoteTestSecret, nil)
		return fmt.Sprint(body["output"])
	}
	for _, tool := range []string{"profile_transcript", "transcripts"} {
		hidden := read(tool, "demo/dev/coder")
		for _, path := range []string{"demo/dev/nothere", "demo/review/nothere", "nosuch/dev/coder", "local:local/demo/dev/nothere"} {
			out := read(tool, path)
			if out != hidden {
				t.Errorf("%s %s differs from an out-of-scope profile:\n%s\nvs\n%s", tool, path, out, hidden)
			}
		}
		for _, leak := range []string{server.f.workspace, ".json", "dev/coder", "available"} {
			if strings.Contains(hidden, leak) {
				t.Errorf("%s leaks %q:\n%s", tool, leak, hidden)
			}
		}
	}
	if out := strings.ReplaceAll(read("transcripts", "local:local/nosuch"), "nosuch", "demo"); out != read("transcripts", "local:local/demo") {
		t.Errorf("a missing session differs from one with nothing visible:\n%s", out)
	}
}

func TestRemoteTranscriptForgedCursorsCannotLeaveTheTokenScope(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("narrow", remoteTestSecret, `"profiles":["demo/review/*"],"actions":["transcripts"]`)))
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	secret := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(secret, []byte(remoteTranscriptJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	forge := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	cursors := map[string][]string{
		"profile_transcript": {
			forge(map[string]any{"v": 1, "m": "list", "i": "", "s": "file://" + secret, "bt": 9, "bp": 9}),
			forge(map[string]any{"v": 1, "m": "list", "i": "", "p": "local:local/demo/dev/coder", "bt": 9, "bp": 9}),
			forge(map[string]any{"v": 1, "m": "list", "i": "", "p": "demo/dev/coder", "bt": 9, "bp": 9}),
			forge(map[string]any{"v": 1, "m": "get", "i": "", "p": "local:local/demo/dev/coder", "gp": []string{"1.1"}}),
			forge(map[string]any{"v": 1, "m": "list", "i": "", "p": "subagent:local/demo/dev/coder/sub_00000001", "bt": 9, "bp": 9}),
			forge(map[string]any{"v": 1, "m": "list", "i": "", "bt": 9, "bp": 9}),
		},
		"transcripts": {
			forge(map[string]any{"l": "local:local/demo/dev/coder", "a": 0, "k": ""}),
			forge(map[string]any{"l": "local:local", "a": 0, "k": ""}),
			forge(map[string]any{"l": "sessions", "a": 0, "k": ""}),
			forge(map[string]any{"l": "local:local/demo", "a": 0, "k": ""}),
		},
	}
	for tool, list := range cursors {
		for _, cursor := range list {
			_, body := server.call(t, "GET", remoteapi.Prefix+"/"+tool+"?cursor="+url.QueryEscape(cursor), remoteTestSecret, nil)
			out := fmt.Sprint(body["output"])
			for _, leak := range []string{"forty-two", "secret question", "dev/coder", secret, "messages.jsonl"} {
				if strings.Contains(out, leak) {
					t.Errorf("%s forged cursor leaks %q:\n%s", tool, leak, out)
				}
			}
		}
	}
}

func writeRemoteSubagentRun(t *testing.T, storage, id, agent, transcript string) {
	t.Helper()
	dir := filepath.Join(storage, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{"version": 1, "id": id, "owner": "demo\x00dev/coder", "agent": agent, "task": "t", "state": "done", "started_at": "2026-01-01T00:00:00Z", "ended_at": "2026-01-01T00:01:00Z", "dir": dir})
	if err := os.MkdirAll(filepath.Join(storage, ".runs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, ".runs", id+".json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteSubagentRunListingsFollowTheTokensProfileGlobs(t *testing.T) {
	const remoteTestSecret2 = "remote_OTHER_0123456789abcdef0123456789"
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	table := tokenTable(
		tokenRow("scoped", remoteTestSecret, `"profiles":["demo/dev/*"],"actions":["transcripts"]`),
		tokenRow("other", remoteTestSecret2, `"profiles":["demo/dev/elsewhere"],"actions":["transcripts"]`),
	)
	server := startRemoteServer(t, f, table)
	target, err := profileMessenger{resolver: server.service.resolver}.Profile(context.Background(), profileMessageOwner, "demo", "dev/coder")
	if err != nil || target.SubagentDir == "" {
		t.Fatalf("the fixture's profile needs a sub-agent storage: %v %q", err, target.SubagentDir)
	}
	writeRemoteSubagentRun(t, target.SubagentDir, "sub_00000001", "explore", remoteTranscriptJSONL)
	writeRemoteSubagentRun(t, target.SubagentDir, "sub_00000002", "other", remoteUser("second question")+remoteAnswer(1, "second answer"))
	read := func(secret, tool, path string) string {
		_, body := server.call(t, "GET", remoteapi.Prefix+"/"+tool+"?path="+url.QueryEscape(path), secret, nil)
		return fmt.Sprint(body["output"])
	}
	listing := read(remoteTestSecret, "transcripts", "demo/dev/coder")
	if !strings.Contains(listing, "sub_00000001") || !strings.Contains(listing, "sub_00000002") {
		t.Fatalf("the run listing shows every run of a reachable profile:\n%s", listing)
	}
	// A run's transcript is not a profile transcript: the retired route reads nothing.
	if status, _ := server.call(t, "GET", remoteapi.Prefix+"/transcript?path="+url.QueryEscape("subagent:demo/dev/coder/sub_00000001"), remoteTestSecret, nil); status == 200 {
		t.Fatalf("the transcript route still answers: %d", status)
	}
	hidden := read(remoteTestSecret2, "transcripts", "demo/dev/coder")
	missing := read(remoteTestSecret2, "transcripts", "demo/dev/nobody")
	if strings.Contains(hidden, "sub_00000001") || hidden != missing {
		t.Fatalf("a profile outside the token's globs must answer like one that does not exist:\n%s\nvs\n%s", hidden, missing)
	}
}
