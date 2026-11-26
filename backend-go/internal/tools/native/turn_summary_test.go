package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

// tsUser is the record a run writes for a user message; batch is the id of its input batch.
func tsUser(batch string, index int, text string, steer bool) string {
	record := map[string]any{
		"type": "message", "role": "user",
		"content":                              []any{map[string]any{"type": "input_text", "text": text}},
		transcript.SessionInputBatchIDField:    batch,
		transcript.SessionInputBatchIndexField: index,
	}
	if steer {
		record[transcript.SessionInputSteerField] = true
	}
	raw, _ := json.Marshal(record)
	return string(raw)
}

func tsResponse(status string, output ...any) string {
	raw, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": "r", "status": status, "output": output}})
	return string(raw)
}

func tsAnswer(text string) string { return tsResponse("completed", textItem(text)) }

func tsToolCall() string {
	return tsResponse("completed", textItem("let me look"), callItem("c1", "exec", "{}"))
}

func tsWrite(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tsTurns is a transcript of n turns "question i" / "answer i".
func tsTurns(n int) []string {
	var lines []string
	for i := 1; i <= n; i++ {
		lines = append(lines, tsUser(fmt.Sprintf("b%d", i), 0, fmt.Sprintf("question %d", i), false), tsAnswer(fmt.Sprintf("answer %d", i)))
	}
	return lines
}

func scanAll(t *testing.T, path string) []summaryTurn {
	t.Helper()
	var turns []summaryTurn
	if err := scanTurns(context.Background(), path, func(turn summaryTurn) { turns = append(turns, turn) }); err != nil {
		t.Fatal(err)
	}
	return turns
}

func TestTurnScannerFindsTheFinalAssistantMessageOfEachTurn(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  []summaryTurn
	}{
		{"plain turns", tsTurns(2), []summaryTurn{{number: 1, user: "question 1", assistant: "answer 1"}, {number: 2, user: "question 2", assistant: "answer 2"}}},
		{"orphan assistant before the first user message is ignored", []string{tsAnswer("stray"), tsUser("b", 0, "q", false), tsAnswer("a")},
			[]summaryTurn{{number: 1, user: "q", assistant: "a"}}},
		{"a response with a tool call clears the answer and a later one sets it",
			[]string{tsUser("b", 0, "q", false), tsAnswer("early"), tsToolCall(), tsResponse("completed", textItem("late"))},
			[]summaryTurn{{number: 1, user: "q", assistant: "late"}}},
		{"a turn that ends in a tool call has no final answer",
			[]string{tsUser("b", 0, "q", false), tsAnswer("early"), tsToolCall(), `{"type":"function_call_output","call_id":"c1","output":"x"}`},
			[]summaryTurn{{number: 1, user: "q"}}},
		{"a tool result record clears the answer",
			[]string{tsUser("b", 0, "q", false), tsAnswer("early"), `{"type":"function_call_output","call_id":"c1","output":"x"}`},
			[]summaryTurn{{number: 1, user: "q"}}},
		{"an unfinished response does not answer", []string{tsUser("b", 0, "q", false), tsResponse("incomplete", textItem("partial"))},
			[]summaryTurn{{number: 1, user: "q"}}},
		{"a response without assistant text does not answer", []string{tsUser("b", 0, "q", false), tsResponse("completed", map[string]any{"type": "reasoning"})},
			[]summaryTurn{{number: 1, user: "q"}}},
		{"a steering message stays in its turn and needs a new answer",
			[]string{tsUser("b1", 0, "q", false), tsAnswer("first"), tsUser("b2", 0, "also this", true)},
			[]summaryTurn{{number: 1, user: "q\nalso this"}}},
		{"a steering message answered later gives the answer",
			[]string{tsUser("b1", 0, "q", false), tsAnswer("first"), tsUser("b2", 0, "also this", true), tsAnswer("second")},
			[]summaryTurn{{number: 1, user: "q\nalso this", assistant: "second"}}},
		{"the records of one input batch are one turn",
			[]string{tsUser("b1", 0, "one", false), tsUser("b1", 1, "two", false), tsAnswer("a")},
			[]summaryTurn{{number: 1, user: "one\ntwo", assistant: "a"}}},
		{"a repeated batch id without an index continues the turn",
			[]string{tsUser("b1", 0, "one", false), tsUser("b1", 0, "two", false), tsAnswer("a")},
			[]summaryTurn{{number: 1, user: "one\ntwo", assistant: "a"}}},
		{"a top-level assistant message answers", []string{tsUser("b", 0, "q", false), `{"type":"message","role":"assistant","content":"plain"}`},
			[]summaryTurn{{number: 1, user: "q", assistant: "plain"}}},
		{"a record without a type is a user message when it has the role", []string{`{"role":"user","content":"bare"}`, tsAnswer("a")},
			[]summaryTurn{{number: 1, user: "bare", assistant: "a"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "messages.jsonl")
			tsWrite(t, path, tc.lines...)
			got := scanAll(t, path)
			if len(got) != len(tc.want) {
				t.Fatalf("turns = %+v, want %+v", got, tc.want)
			}
			for index := range got {
				if got[index] != tc.want[index] {
					t.Errorf("turn %d = %+v, want %+v", index, got[index], tc.want[index])
				}
			}
		})
	}
}

func TestTurnScannerReadsDamagedFilesSafely(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	body := strings.Join([]string{tsUser("b1", 0, "q1", false), "{not json", "", tsAnswer("a1"), `[1,2]`, tsUser("b2", 0, "q2", false), tsAnswer("a2")}, "\n")

	// An unterminated last line that is a whole JSON value is read; a cut one is ignored.
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := scanAll(t, path); len(got) != 2 || got[1].assistant != "a2" {
		t.Fatalf("turns = %+v, want both turns", got)
	}
	if err := os.WriteFile(path, []byte(body+"\n"+tsUser("b3", 0, "q3", false)[:20]), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := scanAll(t, path); len(got) != 2 {
		t.Fatalf("a cut last line made %d turns, want 2", len(got))
	}
	// A missing file and an empty path have no turns.
	if got := scanAll(t, filepath.Join(dir, "absent.jsonl")); len(got) != 0 {
		t.Fatalf("missing file turns = %+v", got)
	}
	if got := scanAll(t, ""); len(got) != 0 {
		t.Fatalf("empty path turns = %+v", got)
	}
}

func TestTurnScannerReadsLinesLongerThanAnyBuffer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	huge := strings.Repeat("x", 3<<20)
	tsWrite(t, path, tsUser("b", 0, "q", false), tsToolCall(), `{"type":"function_call_output","call_id":"c1","output":"`+huge+`"}`, tsAnswer("done"))
	got := scanAll(t, path)
	if len(got) != 1 || got[0].assistant != "done" {
		t.Fatalf("turns = %+v", got)
	}
}

func TestLatestCompletedTurnsLeavesOutTurnsWithoutAnAnswerAndTheyDoNotCountToTheLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	lines := tsTurns(3)
	lines = append(lines, tsUser("b4", 0, "question 4", false), tsToolCall()) // no final answer
	lines = append(lines, tsUser("b5", 0, "question 5", false), tsAnswer("answer 5"))
	tsWrite(t, path, lines...)
	got, err := latestCompletedTurns(context.Background(), path, 3)
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	for _, turn := range got {
		numbers = append(numbers, turn.number)
	}
	if fmt.Sprint(numbers) != "[2 3 5]" {
		t.Fatalf("turn numbers = %v, want [2 3 5]", numbers)
	}
}

// profileTool builds the tool from a configuration whose backup is path.
func profileTool(t *testing.T, path string, settings sessionfs.NativeTurnSummarySettings) tools.Tool {
	t.Helper()
	tool, err := NewTurnSummaryTool(sessionfs.SessionConfig{MessagesBackupPath: path, ExtensionTurnSummary: &settings})
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func callTurnSummary(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (tools.Result, string) {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		t.Fatal(err)
	}
	args = tool.NormalizeArguments(args)
	result, err := tool.ExecuteResult(context.Background(), args, execution)
	if err != nil {
		t.Fatal(err)
	}
	text, err := tools.Render(result)
	if err != nil {
		t.Fatal(err)
	}
	return result, text
}

func headValue(result tools.Result, key string) (any, bool) {
	for _, item := range result.Head {
		if item.Key == key {
			return item.Value, true
		}
	}
	return nil, false
}

var tsDefaults = sessionfs.NativeTurnSummarySettings{DefaultTurns: 3, MaxTurns: 5, MaxOutputBytes: 65536}

func TestTurnSummaryProfileModeListsTheLatestTurnsOldestFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	tsWrite(t, path, tsTurns(5)...)
	tool := profileTool(t, path, tsDefaults)

	result, text := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{})
	want := "=== turn 3 ===\nuser:\nquestion 3\nassistant:\nanswer 3\n\n=== turn 4 ===\nuser:\nquestion 4\nassistant:\nanswer 4\n\n=== turn 5 ===\nuser:\nquestion 5\nassistant:\nanswer 5"
	if result.Body != want {
		t.Fatalf("body =\n%s\nwant\n%s", result.Body, want)
	}
	if mode, _ := headValue(result, "mode"); mode != "profile" {
		t.Errorf("mode = %v", mode)
	}
	if shown, _ := headValue(result, "turns"); shown != 3 {
		t.Errorf("turns = %v, want 3", shown)
	}
	for _, key := range []string{"clamped", "truncated", "empty"} {
		if _, has := headValue(result, key); has {
			t.Errorf("head has %s on a plain call", key)
		}
	}
	if !strings.HasPrefix(text, `{"mode":"profile","turns":3}`) {
		t.Errorf("rendered head = %q", strings.SplitN(text, "\n", 2)[0])
	}

	// An explicit count, also given as a string by a model, picks fewer turns.
	for _, arguments := range []string{`{"turns":1}`, `{"turns":"1"}`} {
		result, _ = callTurnSummary(t, tool, arguments, tools.ExecutionContext{})
		if !strings.HasPrefix(result.Body, "=== turn 5 ===") || strings.Contains(result.Body, "turn 4") {
			t.Errorf("%s body = %q", arguments, result.Body)
		}
	}
}

func TestTurnSummaryClampsTurnsAboveTheMaximumAndAnnouncesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	tsWrite(t, path, tsTurns(9)...)
	tool := profileTool(t, path, tsDefaults)
	result, _ := callTurnSummary(t, tool, `{"turns":99}`, tools.ExecutionContext{})
	if shown, _ := headValue(result, "turns"); shown != 5 {
		t.Errorf("turns = %v, want 5 (the maximum)", shown)
	}
	if clamped, _ := headValue(result, "clamped"); clamped != true {
		t.Errorf("clamped = %v", clamped)
	}
	if !strings.HasPrefix(result.Body, "=== turn 5 ===") {
		t.Errorf("body starts %q", result.Body[:20])
	}
	// Exactly the maximum is not a clamp.
	result, _ = callTurnSummary(t, tool, `{"turns":5}`, tools.ExecutionContext{})
	if _, has := headValue(result, "clamped"); has {
		t.Error("clamped is set for turns equal to the maximum")
	}
}

func TestTurnSummaryUsesTheConfiguredDefaultAndFallsBackWhenUnset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	tsWrite(t, path, tsTurns(30)...)
	tool := profileTool(t, path, sessionfs.NativeTurnSummarySettings{DefaultTurns: 2, MaxTurns: 4, MaxOutputBytes: 65536})
	if result, _ := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{}); strings.Count(result.Body, "=== turn") != 2 {
		t.Errorf("default turns body = %q", result.Body)
	}
	unset := profileTool(t, path, sessionfs.NativeTurnSummarySettings{})
	if result, _ := callTurnSummary(t, unset, `{}`, tools.ExecutionContext{}); strings.Count(result.Body, "=== turn") != 3 {
		t.Errorf("unset defaults body = %q", result.Body)
	}
	if result, _ := callTurnSummary(t, unset, `{"turns":1000}`, tools.ExecutionContext{}); strings.Count(result.Body, "=== turn") != 20 {
		t.Errorf("unset maximum body has %d turns, want 20", strings.Count(result.Body, "=== turn"))
	}
}

func TestTurnSummaryWithoutHistoryIsEmptyNotAnError(t *testing.T) {
	dir := t.TempDir()
	tool := profileTool(t, filepath.Join(dir, "absent.jsonl"), tsDefaults)
	result, text := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{})
	if result.Error != "" || result.Body != "" || !strings.HasPrefix(text, `{"mode":"profile","empty":true}`) {
		t.Fatalf("missing backup: %+v / %q", result, text)
	}
	// Only turns without an answer: also empty.
	path := filepath.Join(dir, "unanswered.jsonl")
	tsWrite(t, path, tsUser("b", 0, "q", false), tsToolCall())
	result, _ = callTurnSummary(t, profileTool(t, path, tsDefaults), `{}`, tools.ExecutionContext{})
	if empty, _ := headValue(result, "empty"); empty != true || result.Body != "" {
		t.Fatalf("unanswered: %+v", result)
	}
	// No backup configured at all.
	tool, err := NewTurnSummaryTool(sessionfs.SessionConfig{ExtensionTurnSummary: &tsDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if result, _ := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{}); result.Error != "" {
		t.Fatalf("no backup path: %+v", result)
	}
}

func TestTurnSummaryReportsAnUnreadableHistory(t *testing.T) {
	dir := t.TempDir() // a directory where the file should be
	result, _ := callTurnSummary(t, profileTool(t, dir, tsDefaults), `{}`, tools.ExecutionContext{})
	if result.Error != "read_failed" || strings.Contains(result.Msg, dir) {
		t.Fatalf("result = %+v, want read_failed without the path", result)
	}
}

func TestTurnSummaryPrefersTheRunsOwnBackupPath(t *testing.T) {
	dir := t.TempDir()
	built, own := filepath.Join(dir, "built.jsonl"), filepath.Join(dir, "own.jsonl")
	tsWrite(t, built, tsTurns(1)...)
	tsWrite(t, own, tsUser("b", 0, "from the run", false), tsAnswer("run answer"))
	tool := profileTool(t, built, tsDefaults)
	run := &tools.RunInfo{Config: &sessionfs.SessionConfig{StoragePaths: sessionfs.SessionStoragePaths{MessagesBackup: own}}}
	result, _ := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{Run: run})
	if !strings.Contains(result.Body, "run answer") || strings.Contains(result.Body, "answer 1") {
		t.Fatalf("body = %q, want the run's own backup", result.Body)
	}
	// A run without a configuration reads the path the tool was built with.
	result, _ = callTurnSummary(t, tool, `{}`, tools.ExecutionContext{Run: &tools.RunInfo{}})
	if !strings.Contains(result.Body, "answer 1") {
		t.Fatalf("body = %q, want the built backup", result.Body)
	}
}

func TestTurnSummaryNeverExceedsTheOutputBudgetAndStaysValidUTF8(t *testing.T) {
	long := strings.Repeat("héllo wörld — 日本語 ", 400)
	var turns []summaryTurn
	for index := 1; index <= 8; index++ {
		turns = append(turns, summaryTurn{number: index, user: fmt.Sprintf("q%d ", index) + long, assistant: fmt.Sprintf("a%d ", index) + long + long})
	}
	for _, budget := range []int{1024, 1500, 4096, 10000, 20000, 1 << 20} {
		body, shown, cut := renderTurnSummary(turns, "profile", budget)
		if len(body) > budget {
			t.Errorf("budget %d: body has %d bytes", budget, len(body))
		}
		if !utf8.ValidString(body) {
			t.Errorf("budget %d: body is not valid UTF-8", budget)
		}
		if shown < 1 || !strings.Contains(body, fmt.Sprintf("=== turn %d ===", 8)) {
			t.Errorf("budget %d: newest turn missing (shown %d)", budget, shown)
		}
		if shown < len(turns) && !cut {
			t.Errorf("budget %d: dropped turns without cut", budget)
		}
		if cut && budget < 1<<20 && !strings.Contains(body, turnSummaryTruncated) && shown == len(turns) {
			t.Errorf("budget %d: cut without a truncation marker", budget)
		}
	}
	// Everything fits: nothing is cut.
	body, shown, cut := renderTurnSummary(turns[:1], "profile", 1<<20)
	if cut || shown != 1 || strings.Contains(body, turnSummaryTruncated) {
		t.Errorf("fitting body was cut: shown %d cut %v", shown, cut)
	}
}

func TestTurnSummaryTruncationFavorsTheAnswerAndKeepsShortTextsWhole(t *testing.T) {
	turns := []summaryTurn{{number: 1, user: "short question", assistant: strings.Repeat("a", 5000)}}
	body, _, cut := renderTurnSummary(turns, "profile", 1024)
	if !cut || !strings.Contains(body, "user:\nshort question\nassistant:\n") || len(body) > 1024 {
		t.Fatalf("body (%d bytes) = %q", len(body), body)
	}
	if !strings.HasSuffix(body, turnSummaryTruncated) || len(body) < 900 {
		t.Errorf("the answer did not get the unused share: %d bytes", len(body))
	}
}

func TestTurnSummaryTruncationIsReportedInTheHead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	var lines []string
	for index := 1; index <= 6; index++ {
		lines = append(lines, tsUser(fmt.Sprintf("b%d", index), 0, strings.Repeat("q", 600), false), tsAnswer(strings.Repeat("a", 600)))
	}
	tsWrite(t, path, lines...)
	tool := profileTool(t, path, sessionfs.NativeTurnSummarySettings{DefaultTurns: 5, MaxTurns: 5, MaxOutputBytes: 2048})
	result, _ := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{})
	if len(result.Body) > 2048 {
		t.Fatalf("body has %d bytes", len(result.Body))
	}
	if truncated, _ := headValue(result, "truncated"); truncated != true {
		t.Fatalf("head = %+v, want truncated", result.Head)
	}
	if shown, _ := headValue(result, "turns"); shown != strings.Count(result.Body, "=== turn") {
		t.Fatalf("turns = %v, body has %d", shown, strings.Count(result.Body, "=== turn"))
	}
	if !strings.Contains(result.Body, "=== turn 6 ===") {
		t.Fatal("the newest turn is missing")
	}
}

// subagentFixture is a sub-agent storage directory with runs of two agents.
type subagentFixture struct {
	t       *testing.T
	storage string
	n       int
}

func newSubagentFixture(t *testing.T) *subagentFixture {
	return &subagentFixture{t: t, storage: filepath.Join(t.TempDir(), "subagents")}
}

// run adds a run folder with its transcript lines and manifest, and returns the manifest.
func (f *subagentFixture) run(agent, state string, started time.Time, lines ...string) subagentManifest {
	f.t.Helper()
	f.n++
	id := fmt.Sprintf("sub_%08x", f.n)
	dir := filepath.Join(f.storage, "call"+id)
	tsWrite(f.t, filepath.Join(dir, "messages.jsonl"), lines...)
	manifest := subagentManifest{Version: subagentManifestVersion, ID: id, Agent: agent, State: state, StartedAt: started, EndedAt: started.Add(time.Minute), Dir: dir}
	if err := newSubagentStore(f.storage, nil).write(manifest); err != nil {
		f.t.Fatal(err)
	}
	return manifest
}

// asRun is the run info of a call made inside the run described by manifest. RunDir is the run's
// folder; the run carries no configuration, like a child run.
func asRun(manifest subagentManifest, agent string) *tools.RunInfo {
	return &tools.RunInfo{Subagent: &tools.SubagentRunInfo{Name: agent, RunID: manifest.ID, RunDir: func() string { return manifest.Dir }}}
}

func turnSummarySubagentTool(t *testing.T, storage string) tools.Tool {
	t.Helper()
	tool, err := NewTurnSummaryTool(sessionfs.SessionConfig{ExtensionTurnSummary: &tsDefaults, NativeSubagent: &sessionfs.NativeSubagentSettings{StorageDir: storage}})
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func runQA(n int) []string {
	return []string{tsUser(fmt.Sprintf("r%d", n), 0, fmt.Sprintf("task %d", n), false), tsAnswer(fmt.Sprintf("result %d", n))}
}

func TestTurnSummarySubagentModeReadsTheLatestFinishedRunsOfItsOwnAgent(t *testing.T) {
	f := newSubagentFixture(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	f.run("explore", subagentRunDone, base, runQA(1)...)
	f.run("other", subagentRunDone, base.Add(1*time.Minute), runQA(2)...)
	f.run("explore", subagentRunDone, base.Add(2*time.Minute), runQA(3)...)
	f.run("explore", subagentRunRunning, base.Add(3*time.Minute), runQA(4)...)
	f.run("explore", subagentRunQueued, base.Add(4*time.Minute), runQA(5)...)
	f.run("explore", subagentRunFailed, base.Add(5*time.Minute), tsUser("r6", 0, "task 6", false), tsToolCall()) // no final answer
	f.run("explore", subagentRunStopped, base.Add(6*time.Minute), runQA(7)...)
	f.run("explore", subagentRunTimedOut, base.Add(7*time.Minute), runQA(8)...)
	current := f.run("explore", subagentRunRunning, base.Add(8*time.Minute), runQA(9)...)
	tool := turnSummarySubagentTool(t, f.storage)

	result, text := callTurnSummary(t, tool, `{"turns":3}`, tools.ExecutionContext{Run: asRun(current, "explore")})
	want := strings.Join([]string{
		"=== run sub_00000003 (2026-03-01T10:02:00Z) ===\nuser:\ntask 3\nassistant:\nresult 3",
		"=== run sub_00000007 (2026-03-01T10:06:00Z) ===\nuser:\ntask 7\nassistant:\nresult 7",
		"=== run sub_00000008 (2026-03-01T10:07:00Z) ===\nuser:\ntask 8\nassistant:\nresult 8",
	}, "\n\n")
	if result.Body != want {
		t.Fatalf("body =\n%s\nwant\n%s", result.Body, want)
	}
	if !strings.HasPrefix(text, `{"mode":"subagent","turns":3}`) {
		t.Errorf("head = %q", strings.SplitN(text, "\n", 2)[0])
	}

	// With a larger limit the earlier finished run joins, still oldest first; the runs of another
	// agent, the running ones, the unanswered one and the caller itself never do.
	result, _ = callTurnSummary(t, tool, `{"turns":5}`, tools.ExecutionContext{Run: asRun(current, "explore")})
	for _, id := range []string{"sub_00000001", "sub_00000003", "sub_00000007", "sub_00000008"} {
		if !strings.Contains(result.Body, id) {
			t.Errorf("body misses %s:\n%s", id, result.Body)
		}
	}
	for _, id := range []string{"sub_00000002", "sub_00000004", "sub_00000005", "sub_00000006", "sub_00000009"} {
		if strings.Contains(result.Body, id) {
			t.Errorf("body holds %s:\n%s", id, result.Body)
		}
	}
	if strings.Index(result.Body, "sub_00000001") > strings.Index(result.Body, "sub_00000008") {
		t.Error("runs are not oldest first")
	}
}

func TestTurnSummarySubagentModeUsesTheLastTurnOfEachRunSoAResumeDoesNotRepeatItsSource(t *testing.T) {
	f := newSubagentFixture(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	first := runQA(1)
	f.run("explore", subagentRunDone, base, first...)
	// A resumed run starts from a copy of its source, then adds its own turn.
	resumed := append(append([]string{}, first...), runQA(2)...)
	f.run("explore", subagentRunDone, base.Add(time.Minute), resumed...)
	// A resume that failed before it answered shows nothing, not the answer it inherited.
	failed := append(append([]string{}, resumed...), tsUser("r3", 0, "task 3", false), tsToolCall())
	f.run("explore", subagentRunFailed, base.Add(2*time.Minute), failed...)
	current := f.run("explore", subagentRunRunning, base.Add(3*time.Minute), runQA(4)...)

	result, _ := callTurnSummary(t, turnSummarySubagentTool(t, f.storage), `{"turns":5}`, tools.ExecutionContext{Run: asRun(current, "explore")})
	if strings.Count(result.Body, "task 1") != 1 || strings.Count(result.Body, "task 2") != 1 || strings.Contains(result.Body, "task 3") {
		t.Fatalf("body =\n%s", result.Body)
	}
	if shown, _ := headValue(result, "turns"); shown != 2 {
		t.Errorf("turns = %v, want 2", shown)
	}
}

func TestTurnSummarySubagentModeFindsItsStorageWithoutARunConfigurationInThreeWays(t *testing.T) {
	f := newSubagentFixture(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	f.run("explore", subagentRunDone, base, runQA(1)...)
	current := f.run("explore", subagentRunRunning, base.Add(time.Minute), runQA(2)...)

	// 1: the run's own folder sits in the storage directory; the tool was built with none.
	bare, err := NewTurnSummaryTool(sessionfs.SessionConfig{ExtensionTurnSummary: &tsDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if result, _ := callTurnSummary(t, bare, `{}`, tools.ExecutionContext{Run: asRun(current, "explore")}); !strings.Contains(result.Body, "task 1") {
		t.Errorf("folder tier: %q", result.Body)
	}
	// 2: no folder known, the run's configuration names the storage.
	run := asRun(current, "explore")
	run.Subagent.RunDir = nil
	run.Config = &sessionfs.SessionConfig{NativeSubagent: &sessionfs.NativeSubagentSettings{StorageDir: f.storage}}
	if result, _ := callTurnSummary(t, bare, `{}`, tools.ExecutionContext{Run: run}); !strings.Contains(result.Body, "task 1") {
		t.Errorf("run configuration tier: %q", result.Body)
	}
	// 3: neither; the storage the tool was built with.
	run = asRun(current, "explore")
	run.Subagent.RunDir = func() string { return "" }
	if result, _ := callTurnSummary(t, turnSummarySubagentTool(t, f.storage), `{}`, tools.ExecutionContext{Run: run}); !strings.Contains(result.Body, "task 1") {
		t.Errorf("built storage tier: %q", result.Body)
	}
	// None at all: empty, not an error.
	if result, _ := callTurnSummary(t, bare, `{}`, tools.ExecutionContext{Run: run}); result.Error != "" || result.Body != "" {
		t.Errorf("no storage: %+v", result)
	}
}

func TestTurnSummarySubagentModeIgnoresTheProfileBackupAndSkipsUnreadableRuns(t *testing.T) {
	f := newSubagentFixture(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	f.run("explore", subagentRunDone, base, runQA(1)...)
	broken := f.run("explore", subagentRunDone, base.Add(time.Minute), runQA(2)...)
	if err := os.Remove(filepath.Join(broken.Dir, "messages.jsonl")); err != nil { // a run whose folder lost its transcript
		t.Fatal(err)
	}
	f.run("explore", subagentRunLost, base.Add(2*time.Minute), runQA(3)...) // lost, but it did answer
	current := f.run("explore", subagentRunRunning, base.Add(3*time.Minute), runQA(4)...)
	backup := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	tsWrite(t, backup, tsTurns(3)...)
	tool, err := NewTurnSummaryTool(sessionfs.SessionConfig{MessagesBackupPath: backup, ExtensionTurnSummary: &tsDefaults, NativeSubagent: &sessionfs.NativeSubagentSettings{StorageDir: f.storage}})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := callTurnSummary(t, tool, `{}`, tools.ExecutionContext{Run: asRun(current, "explore")})
	if strings.Contains(result.Body, "question") || !strings.Contains(result.Body, "task 1") || !strings.Contains(result.Body, "task 3") || strings.Contains(result.Body, "task 2") {
		t.Fatalf("body =\n%s", result.Body)
	}
}

func TestTurnSummarySubagentModeOmitsAZeroRunTime(t *testing.T) {
	heading := turnHeading(summaryTurn{runID: "sub_00000001"}, "subagent")
	if heading != "=== run sub_00000001 ===" {
		t.Fatalf("heading = %q", heading)
	}
}

func TestTurnSummaryRefusesInvalidArgumentsThroughTheCatalogAndIsReadOnly(t *testing.T) {
	config := fullContractConfig(t)
	backup := filepath.Join(t.TempDir(), "messages.backup.jsonl")
	tsWrite(t, backup, tsTurns(4)...)
	config.MessagesBackupPath = backup
	config.ExtensionTurnSummary = &sessionfs.NativeTurnSummarySettings{DefaultTurns: 2, MaxTurns: 3, MaxOutputBytes: 65536}
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.Has("turn_summary") {
		t.Fatal("catalog has no turn_summary")
	}

	// A call without arguments answers in one shot; the definition shows the configured numbers.
	out := functionCallOutput(t, executeNamedCall(t, catalog, "turn_summary", `{}`))
	if strings.Count(out, "=== turn") != 2 || !strings.Contains(out, "=== turn 4 ===") {
		t.Fatalf("output =\n%s", out)
	}
	if text := shownDefinitionText(builtDefinition(t, catalog, "turn_summary")); !strings.Contains(text, "Defaults to 2 turns (max 3).") {
		t.Fatalf("definition does not show the settings:\n%s", text)
	}
	// A string count is accepted; one above the maximum is clamped.
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "turn_summary", `{"turns":"3"}`)); strings.Count(out, "=== turn") != 3 {
		t.Fatalf("string turns output =\n%s", out)
	}
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "turn_summary", `{"turns":50}`)); strings.Count(out, "=== turn") != 3 || !strings.Contains(out, `"clamped":true`) {
		t.Fatalf("clamped output =\n%s", out)
	}
	// A key the schema does not know is ignored and named.
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "turn_summary", `{"count":2}`)); strings.Contains(out, "validation_failed") || !strings.HasPrefix(out, `{"ignored":["count"]`) {
		t.Errorf("an unknown count was not ignored:\n%s", out)
	}
	// Values the schema refuses stay refusals.
	for _, arguments := range []string{`{"turns":0}`, `{"turns":-1}`, `{"turns":1.5}`, `{"turns":"many"}`} {
		if out := functionCallOutput(t, executeNamedCall(t, catalog, "turn_summary", arguments)); !strings.Contains(out, `"error":"validation_failed"`) {
			t.Errorf("%s was accepted:\n%s", arguments, out)
		}
	}
	// A denied tool is gone.
	denied, err := catalog.WithoutDenied([]string{"turn_summary"})
	if err != nil {
		t.Fatal(err)
	}
	if denied.Has("turn_summary") || !denied.Has("records") {
		t.Fatal("deny did not remove exactly turn_summary")
	}
	call := json.RawMessage(`{"type":"function_call","call_id":"c","name":"turn_summary","arguments":"{}"}`)
	if catalog.ChangesState(call) {
		t.Fatal("a turn_summary call counts as a state change")
	}
	if tool := profileTool(t, backup, tsDefaults); !tool.ReadOnly {
		t.Fatal("turn_summary is not read-only")
	}
}

func TestTurnSummaryIsAbsentUnlessConfigured(t *testing.T) {
	config := fullContractConfig(t)
	config.ExtensionTurnSummary = nil
	config.ToolDefinitionPaths = config.ToolDefinitionPaths[:len(config.ToolDefinitionPaths):len(config.ToolDefinitionPaths)]
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Has("turn_summary") {
		t.Fatal("an unconfigured turn_summary is in the catalog")
	}
}

func TestTurnSummaryNeedsItsManifest(t *testing.T) {
	_, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: filepath.Join(t.TempDir(), "setting.json"), ExtensionTurnSummary: &tsDefaults})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.turn_summary is configured but extension.turn_summary is missing from tool_definition_paths") {
		t.Fatalf("error = %v", err)
	}
}

func TestTurnSummarySubagentModeNeverShowsTheCallersOwnRunEvenWhenItsManifestIsTerminal(t *testing.T) {
	f := newSubagentFixture(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	f.run("explore", subagentRunDone, base, runQA(1)...)
	current := f.run("explore", subagentRunDone, base.Add(time.Minute), runQA(2)...)
	result, _ := callTurnSummary(t, turnSummarySubagentTool(t, f.storage), `{}`, tools.ExecutionContext{Run: asRun(current, "explore")})
	if !strings.Contains(result.Body, "task 1") || strings.Contains(result.Body, current.ID) {
		t.Fatalf("body =\n%s", result.Body)
	}
}
