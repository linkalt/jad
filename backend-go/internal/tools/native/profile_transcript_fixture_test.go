package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// The transcript line shapes a run writes (see .jad/state/<session>/<category>/<name>/messages.jsonl):
// a user message, a response.completed line holding the output items of one model response, and one
// function_call_output line per tool result.
func ptTestUser(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}, "__agent_session_input_batch_id": "b", "__agent_session_input_batch_index": 0})
	return string(raw)
}

func ptTestResponse(turn, step int, items ...any) string {
	raw, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": turn, "session_step": step, "response": map[string]any{"id": "r", "output": items}})
	return string(raw)
}

func ptTestMessage(text string) any {
	return map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}
}

func ptTestCall(id, name, arguments string) any {
	return map[string]any{"type": "function_call", "call_id": id, "name": name, "arguments": arguments}
}

// ptTestReasoning is a reasoning item; the real transcripts keep the text in content with an empty summary.
func ptTestReasoning(summary, content string) any {
	item := map[string]any{"type": "reasoning", "id": "rs", "summary": []any{}, "content": []any{}}
	if summary != "" {
		item["summary"] = []any{map[string]any{"type": "summary_text", "text": summary}}
	}
	if content != "" {
		item["content"] = []any{map[string]any{"type": "reasoning_text", "text": content}}
	}
	return item
}

func ptTestResult(id, output string) string {
	raw, _ := json.Marshal(map[string]any{"type": "function_call_output", "call_id": id, "output": output})
	return string(raw)
}

func ptTestWrite(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ptTestBackupLines and ptTestDefaultLines are a compacted profile: the backup holds turns 1 to 4
// (turn 4 only a user message), the default file keeps turns 3 to 5 (keep_turns), so turns 3 and 4
// are in both files; the backup's copies say [backup].
func ptTestBackupLines() []string {
	return []string{
		ptTestUser("first question about alpha"),
		ptTestResponse(1, 1, ptTestReasoning("", "think alpha content"), ptTestCall("c1", "exec", `{"cmd":"ls -la","note":"x"}`)),
		ptTestResult("c1", "{\"exit\":0}\nfile1 file2"),
		ptTestResponse(1, 2, ptTestMessage("answer one")),
		ptTestUser("second question"),
		ptTestResponse(2, 1, ptTestReasoning("plan two summary", "content two"), ptTestMessage("answer two")),
		ptTestUser("third question [backup]"),
		ptTestResponse(3, 1, ptTestMessage("third answer [backup]")),
		ptTestUser("fourth only user [backup]"),
	}
}

func ptTestDefaultLines() []string {
	return []string{
		ptTestUser("third question"),
		ptTestResponse(3, 1, ptTestMessage("third answer")),
		ptTestUser("fourth question"),
		ptTestResponse(4, 1, ptTestMessage("fourth answer")),
		ptTestUser("fifth question"),
		ptTestResponse(5, 1, ptTestCall("c9", "exec", `{"cmd":"false"}`)),
		ptTestResult("c9", "{\"exit\":1}\nboom"),
		ptTestResponse(5, 2, ptTestMessage("answer five")),
	}
}

func ptTestSettings() sessionfs.ExtensionProfileTranscriptSettings {
	return sessionfs.ExtensionProfileTranscriptSettings{
		ResponseMaxBytes: 64 * 1024, LineMaxBytes: 1 << 20, ScanMaxBytes: 1 << 30, SuggestMax: 20, TimeoutMs: 30000,
		PreviewBytes: 200, ValueBytes: 80, MaxListEntries: 100, MaxDetailBytes: 16384, IndexCacheEntries: 8, AllowChildren: true,
	}
}

// ptFixture is a profile state folder with the backup and the default file.
type ptFixture struct {
	t        *testing.T
	dir      string
	messages string
	backup   string
	settings sessionfs.ExtensionProfileTranscriptSettings
	profiles *ptFakeProfiles
	exec     tools.ExecutionContext
}

const ptCaller = "demo\x00dev/coder"

func newPTFixture(t *testing.T) *ptFixture {
	t.Helper()
	dir := t.TempDir()
	f := &ptFixture{t: t, dir: dir, messages: filepath.Join(dir, "messages.jsonl"), backup: filepath.Join(dir, "messages.backup.jsonl"), settings: ptTestSettings(), profiles: &ptFakeProfiles{targets: map[string]TranscriptTarget{}}}
	f.exec = tools.ExecutionContext{CallID: "c1", SessionKey: ptCaller, WorkspaceRoot: dir, WorkspaceDir: dir}
	ptTestWrite(t, f.backup, ptTestBackupLines()...)
	ptTestWrite(t, f.messages, ptTestDefaultLines()...)
	return f
}

func (f *ptFixture) tool() tools.Tool {
	f.t.Helper()
	tool, err := NewProfileTranscriptTool(f.settings, TranscriptFiles{Messages: f.messages, Backup: f.backup}, f.profiles)
	if err != nil {
		f.t.Fatal(err)
	}
	return tool
}

// ptOut is a rendered result split into its head and body lines.
type ptOut struct {
	text string
	head map[string]any
	body string
	res  tools.Result
}

func (o ptOut) lines() []string {
	if o.body == "" {
		return nil
	}
	return strings.Split(o.body, "\n")
}

func (o ptOut) cursor() string {
	next, _ := o.head["next"].(map[string]any)
	cursor, _ := next["cursor"].(string)
	return cursor
}

func (o ptOut) errorCode() string {
	code, _ := o.head["error"].(string)
	return code
}

func ptParse(t *testing.T, res tools.Result) ptOut {
	t.Helper()
	text, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	out := ptOut{text: text, res: res, body: text}
	if strings.HasPrefix(text, "{") {
		first, rest, _ := strings.Cut(text, "\n")
		out.body = rest
		if err := json.Unmarshal([]byte(first), &out.head); err != nil {
			t.Fatalf("head %q: %v", first, err)
		}
	}
	return out
}

// call runs the tool the way the catalog does: normalize, check the schema, execute.
func (f *ptFixture) call(arguments map[string]any) ptOut {
	f.t.Helper()
	return f.callWith(f.tool(), f.exec, arguments)
}

func (f *ptFixture) callWith(tool tools.Tool, execution tools.ExecutionContext, arguments map[string]any) ptOut {
	f.t.Helper()
	normalized := tool.NormalizeArguments(arguments)
	raw, err := json.Marshal(normalized)
	if err != nil {
		f.t.Fatal(err)
	}
	if issues, err := tool.Validator.Validate(raw); err != nil || len(issues) > 0 {
		f.t.Fatalf("arguments %s fail the schema: %v %v", raw, issues, err)
	}
	res, err := tool.ExecuteResult(context.Background(), normalized, execution)
	if err != nil {
		f.t.Fatal(err)
	}
	return ptParse(f.t, res)
}

// ptFakeProfiles is the profile port: targets are found by profile address, denied profiles
// answer as access refusals.
type ptFakeProfiles struct {
	targets map[string]TranscriptTarget
	denied  map[string]bool
	asked   []string
}

func (p *ptFakeProfiles) Profile(_ context.Context, _, session, profile string) (TranscriptTarget, error) {
	p.asked = append(p.asked, session+"|"+profile)
	if p.denied[profile] {
		return TranscriptTarget{}, &ProfileDeniedError{By: "profile", Action: "read"}
	}
	target, ok := p.targets[profile]
	if !ok {
		return TranscriptTarget{}, errors.New("no such profile")
	}
	return target, nil
}

func (p *ptFakeProfiles) Candidates(context.Context, string, string) ([]string, []string) {
	var names []string
	for name := range p.targets {
		names = append(names, name)
	}
	return names, nil
}

// addOther registers profile dev/other of the caller's session with its own files.
func (f *ptFixture) addOther(profile string, reasoning bool) TranscriptFiles {
	dir := filepath.Join(f.dir, strings.ReplaceAll(profile, "/", "_"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	files := TranscriptFiles{Messages: filepath.Join(dir, "messages.jsonl"), Backup: filepath.Join(dir, "messages.backup.jsonl")}
	ptTestWrite(f.t, files.Messages,
		ptTestUser("other question"),
		ptTestResponse(1, 1, ptTestReasoning("", "secret planning"), ptTestMessage("other answer")))
	f.profiles.targets[profile] = TranscriptTarget{Session: "demo", Profile: profile, Files: files}
	return files
}

// countingContext counts how often the scanner checks it, once per line it visits.
type countingContext struct {
	context.Context
	calls int
}

func (c *countingContext) Err() error {
	c.calls++
	return c.Context.Err()
}
