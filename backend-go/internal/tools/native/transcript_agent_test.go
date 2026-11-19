package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

type parsedNativeResult struct {
	status  string
	summary string
	info    map[string]string
	body    string
}

func parseNativeResult(t *testing.T, raw string) parsedNativeResult {
	t.Helper()
	headLine, rest, ok := strings.Cut(raw, "\n")
	if !ok {
		t.Fatalf("native output missing newline: %q", raw)
	}
	var header struct {
		Status  string `json:"status"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(headLine), &header); err != nil {
		t.Fatalf("invalid native header %q: %v", headLine, err)
	}
	infoPart := rest
	body := ""
	if before, after, hasContent := strings.Cut(rest, "\n--- CONTENT "); hasContent {
		infoPart = before
		_, afterHeader, hasHeaderEnd := strings.Cut(after, " ---\n")
		if !hasHeaderEnd {
			t.Fatalf("malformed native content header: %q", after)
		}
		content, _, hasEnd := strings.Cut(afterHeader, "\n--- END CONTENT ")
		if !hasEnd {
			t.Fatalf("malformed native content end: %q", afterHeader)
		}
		body = content
	}
	info := map[string]string{}
	if _, afterInfo, hasInfo := strings.Cut(infoPart, "--- INFORMATION ---\n"); hasInfo {
		for _, line := range strings.Split(strings.TrimSuffix(afterInfo, "\n"), "\n") {
			if line == "" {
				continue
			}
			if key, val, ok := strings.Cut(line, ": "); ok {
				info[key] = val
			}
		}
	}
	return parsedNativeResult{status: header.Status, summary: header.Summary, info: info, body: body}
}

func assertAgentEnvelopeValid(t *testing.T, agentOut string) (string, map[string]any, string) {
	t.Helper()
	if !utf8.ValidString(agentOut) {
		t.Fatalf("agent output is not valid UTF-8: %q", agentOut)
	}
	headLine, body, hasLF := strings.Cut(agentOut, "\n")
	if !hasLF {
		t.Fatalf("agent output missing LF separator: %q", agentOut)
	}
	if strings.HasPrefix(body, "\n--- INFORMATION ---") {
		t.Fatalf("agent output must never contain a native envelope:\n%s", agentOut)
	}
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("invalid agent head JSON %q: %v", headLine, err)
	}
	if _, hasID := head["id"]; hasID {
		t.Fatalf("agent head looks like a native envelope (has id): %s", headLine)
	}
	if _, hasStatus := head["status"]; hasStatus {
		t.Fatalf("agent head looks like a native envelope (has status): %s", headLine)
	}
	return headLine, head, body
}

func isLineSuffix(full, suffix string) bool {
	if suffix == "" {
		return false
	}
	fullLines := strings.Split(full, "\n")
	suffixLines := strings.Split(suffix, "\n")
	if len(suffixLines) > len(fullLines) {
		return false
	}
	offset := len(fullLines) - len(suffixLines)
	for i := range suffixLines {
		if fullLines[offset+i] != suffixLines[i] {
			return false
		}
	}
	return true
}

func assertAgentTranscriptParity(t *testing.T, arguments map[string]any, execution tools.ExecutionContext, nativeOut, agentOut string) {
	t.Helper()
	native := parseNativeResult(t, nativeOut)
	headLine, head, agentBody := assertAgentEnvelopeValid(t, agentOut)

	if native.status != "ok" {
		if agentBody != "" {
			t.Fatalf("agent error must have empty body, got %q (head: %s)", agentBody, headLine)
		}
		if got, _ := head["error"].(string); got != native.info["error_code"] {
			t.Fatalf("agent error = %q, want %q (head: %s)", got, native.info["error_code"], headLine)
		}
		if got, _ := head["msg"].(string); got != native.summary {
			t.Fatalf("agent msg = %q, want %q (head: %s)", got, native.summary, headLine)
		}
		for _, forbidden := range []string{"path", "error_type", "error_code"} {
			if _, exists := head[forbidden]; exists {
				t.Fatalf("agent error head must not contain %q: %s", forbidden, headLine)
			}
		}
		for key, want := range native.info {
			if !agentTranscriptFailInfoAllowlist[key] || filepath.IsAbs(want) {
				continue
			}
			if got, _ := head[key].(string); got != want {
				t.Fatalf("agent error head[%q] = %q, want %q (head: %s)", key, got, want, headLine)
			}
		}
		if execution.WorkspaceRoot != "" && strings.Contains(headLine, execution.WorkspaceRoot) {
			t.Fatalf("agent error head leaked WorkspaceRoot %q: %s", execution.WorkspaceRoot, headLine)
		}
		return
	}

	if _, hasErr := head["error"]; hasErr {
		t.Fatalf("agent output failed when native succeeded: %s", headLine)
	}
	_, hasStep := arguments["step"]
	_, hasSpan := head["span"]
	isDetail := hasStep || hasSpan || strings.HasPrefix(native.summary, "step ") || strings.Contains(native.summary, ": step ")

	if cut, _ := head["cut"].(bool); cut {
		if !strings.Contains(agentBody, "…+") {
			t.Fatalf("agent head has cut=true without midCut marker in body: %s\n%s", headLine, agentBody)
		}
		return
	}
	if agentBody == native.body {
		return
	}
	if head["next"] != nil {
		if isDetail {
			if strings.HasPrefix(native.body, agentBody) && len(agentBody) > 0 {
				return
			}
			t.Fatalf("agent detail body is not a byte-prefix of native:\nagent (%dB): %q\nnative (%dB): %q", len(agentBody), agentBody, len(native.body), native.body)
		}
		if isLineSuffix(native.body, agentBody) {
			return
		}
		t.Fatalf("agent index body is not a line-suffix of native:\nagent: %q\nnative: %q", agentBody, native.body)
	}
	t.Fatalf("agent body differs from native without next/cut:\nhead: %s\nagent: %q\nnative: %q", headLine, agentBody, native.body)
}

func runAgentTranscript(t *testing.T, tool tools.Tool, arguments map[string]any, execution tools.ExecutionContext) (string, map[string]any, string) {
	t.Helper()
	res, err := tool.ExecuteResult(t.Context(), arguments, execution)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		t.Fatal(err)
	}
	return assertAgentEnvelopeValid(t, out)
}

func TestAgentTranscriptFilteredSearchExhaustsViaNextOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	lines := []string{userLine("start needle")}
	for step := 1; step <= 14; step++ {
		lines = append(lines,
			answerLine(1, step*4-3, callItem(fmt.Sprintf("c%d", step), "exec", fmt.Sprintf(`{"code":"echo needle-%02d %s"}`, step, strings.Repeat("p", 50)))),
			resultLine(fmt.Sprintf("c%d", step), "ok"),
			answerLine(1, step*4-2, textItem(fmt.Sprintf("after-%02d %s", step, strings.Repeat("q", 50)))),
			answerLine(1, step*4-1, textItem(fmt.Sprintf("far-%02d %s", step, strings.Repeat("r", 50)))),
			answerLine(1, step*4, callItem(fmt.Sprintf("r%d", step), "read", `{"path":"skip.go"}`)),
			resultLine(fmt.Sprintf("r%d", step), "needle-ignored-by-tool-filter"),
		)
	}
	writeTestTranscript(t, path, lines...)

	unboundedNative := runTranscript(t, transcriptTestSettings(), path, map[string]any{
		"role":    "tool",
		"tool":    "ex*",
		"search":  "needle-",
		"context": json.Number("1"),
	})
	wantLines := stepLines(unboundedNative)
	if len(wantLines) != 42 {
		t.Fatalf("expected 42 filtered lines, got %d: %v", len(wantLines), wantLines)
	}

	settings := transcriptTestSettings()
	settings.ResponseMaxBytes = 500
	tool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	var pages [][]string
	args := map[string]any{
		"turns":   "1",
		"role":    "tool",
		"tool":    "ex*",
		"search":  "needle-",
		"context": json.Number("1"),
	}
	for page := 0; page < 40; page++ {
		headLine, head, body := runAgentTranscript(t, tool, args, tools.ExecutionContext{CallID: "c"})
		if totalLen := len(headLine) + 1 + len(body); int64(totalLen) > settings.ResponseMaxBytes {
			t.Fatalf("page %d exceeded ResponseMaxBytes: %d > %d (head: %s)", page, totalLen, settings.ResponseMaxBytes, headLine)
		}
		if body == "" {
			t.Fatalf("page %d had empty body: %s", page, headLine)
		}
		pages = append(pages, strings.Split(body, "\n"))
		rawNext, hasNext := head["next"]
		if !hasNext {
			break
		}
		nextMap, ok := rawNext.(map[string]any)
		if !ok {
			t.Fatalf("next is not an object: %#v", rawNext)
		}
		if nextMap["role"] != "tool" || nextMap["tool"] != "ex*" || nextMap["search"] != "needle-" || nextMap["context"] != float64(1) {
			t.Fatalf("next lost effective filters: %#v", nextMap)
		}
		for _, forbidden := range []string{"path", "turns", "step", "part"} {
			if _, exists := nextMap[forbidden]; exists {
				t.Fatalf("next must never carry %q: %#v", forbidden, nextMap)
			}
		}
		args = nextMap
	}
	if len(pages) < 3 {
		t.Fatalf("expected at least 3 pages, got %d", len(pages))
	}
	got := chronological(t, pages)
	if strings.Join(got, "\n") != strings.Join(wantLines, "\n") {
		t.Fatalf("filtered search via next mismatch:\ngot:  %v\nwant: %v", got, wantLines)
	}

	// context: 0 must be omitted from next.
	_, headZeroCtx, _ := runAgentTranscript(t, tool, map[string]any{
		"search":  "needle-",
		"context": json.Number("0"),
	}, tools.ExecutionContext{CallID: "c"})
	nextZero := headZeroCtx["next"].(map[string]any)
	if _, hasCtx := nextZero["context"]; hasCtx {
		t.Fatalf("next must omit zero context: %#v", nextZero)
	}
}

func TestAgentTranscriptSpanOnlyWhenMultiPage(t *testing.T) {
	result := strings.Repeat("detail line with content\n", 40)
	path := detailTranscript(t, result)

	// Single-page detail: head must be {}.
	singleTool, err := newAgentTranscriptTool(transcriptTestSettings(), TranscriptFiles{Messages: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	headLine, head, body := runAgentTranscript(t, singleTool, map[string]any{"step": "1.2", "part": "result"}, tools.ExecutionContext{CallID: "c"})
	if headLine != "{}" || len(head) != 0 || !strings.Contains(body, "detail line with content") {
		t.Fatalf("single-page detail head = %s, body len = %d", headLine, len(body))
	}

	// Multi-page detail: span present on first, middle, and last pages; next has only cursor.
	settings := transcriptTestSettings()
	settings.MaxDetailBytes = 250
	multiTool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	args := map[string]any{"step": "1.2", "part": "result"}
	pageCount := 0
	for ; pageCount < 20; pageCount++ {
		hl, h, b := runAgentTranscript(t, multiTool, args, tools.ExecutionContext{CallID: "c"})
		span, hasSpan := h["span"].(string)
		if !hasSpan || span == "" {
			t.Fatalf("page %d missing span: %s", pageCount, hl)
		}
		joined.WriteString(b)
		rawNext, hasNext := h["next"]
		if !hasNext {
			break
		}
		nextMap := rawNext.(map[string]any)
		if len(nextMap) != 1 || nextMap["cursor"] == "" {
			t.Fatalf("detail next must carry only cursor: %#v", nextMap)
		}
		args = nextMap
	}
	if pageCount < 2 {
		t.Fatalf("expected >= 3 pages, got %d", pageCount+1)
	}
	if joined.String() != body {
		t.Fatalf("reassembled detail mismatch: got %d bytes, want %d bytes", joined.Len(), len(body))
	}
}

func TestAgentTranscriptOlderOnlyForCompactedOwnMessages(t *testing.T) {
	dir := t.TempDir()
	compactedOwn := filepath.Join(dir, "own.jsonl")
	backup := filepath.Join(dir, "backup.jsonl")
	normalOwn := filepath.Join(dir, "normal.jsonl")
	otherProfile := filepath.Join(dir, "other.jsonl")
	subDir := filepath.Join(dir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestTranscript(t, compactedOwn, userLine("kept"), answerLine(41, 1, textItem("kept answer")))
	writeTestTranscript(t, backup, userLine("old"), answerLine(1, 1, textItem("old answer")))
	writeTestTranscript(t, normalOwn, userLine("one"), answerLine(1, 1, textItem("one answer")))
	writeTestTranscript(t, otherProfile, userLine("other"), answerLine(12, 1, textItem("other answer")))
	writeTestTranscript(t, filepath.Join(subDir, "messages.jsonl"), userLine("sub"), answerLine(9, 1, textItem("sub answer")))

	manager := NewSubagentManager()
	manager.runs["sub_00000001"] = &subagentRun{id: "sub_00000001", owner: selectCaller, dir: subDir}
	profiles := &fakeTranscriptProfiles{targets: map[string]TranscriptTarget{
		"|review/reviewer": {Session: "demo", Profile: "review/reviewer", Files: TranscriptFiles{Messages: otherProfile}},
	}}

	settings := transcriptTestSettings()
	settings.AllowPath = true
	execCtx := tools.ExecutionContext{CallID: "c", SessionKey: selectCaller, WorkspaceRoot: dir}

	// Compacted own messages -> older: {"source":"backup"}
	tool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: compactedOwn, Backup: backup}, profiles, manager)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, _ := runAgentTranscript(t, tool, map[string]any{}, execCtx)
	older, ok := h["older"].(map[string]any)
	if !ok || older["source"] != "backup" || len(older) != 1 {
		t.Fatalf("compacted own expected older={source:backup}, got %s", hl)
	}

	// Compacted own backup -> older omitted.
	hl, h, _ = runAgentTranscript(t, tool, map[string]any{"source": "backup"}, execCtx)
	if _, hasOlder := h["older"]; hasOlder {
		t.Fatalf("backup source must omit older: %s", hl)
	}

	// Compacted profile:, subagent:, path: -> older omitted (N15).
	for _, selector := range []string{"profile:review/reviewer", "subagent:sub_00000001", "path:" + otherProfile} {
		hl, h, _ = runAgentTranscript(t, tool, map[string]any{"path": selector}, execCtx)
		if _, hasOlder := h["older"]; hasOlder {
			t.Fatalf("selector %q must omit older: %s", selector, hl)
		}
	}

	// Non-compacted own -> older omitted.
	normalTool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: normalOwn, Backup: backup}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, _ = runAgentTranscript(t, normalTool, map[string]any{}, execCtx)
	if _, hasOlder := h["older"]; hasOlder {
		t.Fatalf("non-compacted own must omit older: %s", hl)
	}

	// Empty own -> head is {}.
	emptyPath := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	emptyTool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: emptyPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hl, _, body := runAgentTranscript(t, emptyTool, map[string]any{}, execCtx)
	if hl != "{}" || body != "" {
		t.Fatalf("empty transcript expected {}\n, got %q + %q", hl, body)
	}
}

func TestAgentTranscriptBudgetCutAndMultibyteSafety(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	multibyte := strings.Repeat("héllo_日本語_😀_", 80)
	lines := []string{
		userLine("needle " + multibyte),
		answerLine(1, 1, callItem("c1", "exec_long_tool_name", `{"code":"needle `+multibyte+`"}`)),
		resultLine("c1", "ok"),
		answerLine(1, 2, textItem("needle second "+multibyte)),
		answerLine(1, 3, textItem("needle third "+multibyte)),
	}
	writeTestTranscript(t, path, lines...)

	// 1. Oversized single line triggers cut:true, rune-safe midCut, and total <= ResponseMaxBytes.
	settings := transcriptTestSettings()
	settings.ResponseMaxBytes = 420
	tool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	longFilter := "needle"
	hl, h, body := runAgentTranscript(t, tool, map[string]any{
		"search":  longFilter,
		"tool":    strings.Repeat("*", 60) + "exec*",
		"context": json.Number("2"),
	}, tools.ExecutionContext{CallID: "c"})
	if total := len(hl) + 1 + len(body); int64(total) > settings.ResponseMaxBytes {
		t.Fatalf("cut list output exceeded budget: %d > %d (head: %s)", total, settings.ResponseMaxBytes, hl)
	}
	if cut, _ := h["cut"].(bool); !cut || !strings.Contains(body, "…+") {
		t.Fatalf("expected cut:true with midCut marker, head=%s body=%q", hl, body)
	}

	// 2. Normal multi-line list with long filters and cursors stays <= ResponseMaxBytes and omits cut.
	longSearch := "needle " + strings.Repeat("x", 150)
	writeTestTranscript(t, path,
		userLine(longSearch+" a"),
		answerLine(1, 1, textItem(longSearch+" b "+strings.Repeat("y", 40))),
		answerLine(1, 2, textItem(longSearch+" c "+strings.Repeat("z", 40))),
		answerLine(1, 3, textItem(longSearch+" d "+strings.Repeat("w", 40))),
		answerLine(1, 4, textItem(longSearch+" e "+strings.Repeat("v", 40))),
	)
	settings.ResponseMaxBytes = 650
	tool, err = newAgentTranscriptTool(settings, TranscriptFiles{Messages: path}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"search": longSearch, "context": json.Number("1")}
	for page := 0; page < 10; page++ {
		pHead, ph, pBody := runAgentTranscript(t, tool, args, tools.ExecutionContext{CallID: "c"})
		if total := len(pHead) + 1 + len(pBody); int64(total) > settings.ResponseMaxBytes {
			t.Fatalf("list page %d exceeded budget: %d > %d (head: %s)", page, total, settings.ResponseMaxBytes, pHead)
		}
		if _, hasCut := ph["cut"]; hasCut {
			t.Fatalf("normal multi-line page %d should not set cut: %s", page, pHead)
		}
		next, ok := ph["next"].(map[string]any)
		if !ok {
			break
		}
		args = next
	}

	// 3. Detail mode with ResponseMaxBytes < MaxDetailBytes and multibyte content stays <= ResponseMaxBytes.
	detailPath := detailTranscript(t, strings.Repeat("日本語😀é_row\n", 80))
	detailSettings := transcriptTestSettings()
	detailSettings.MaxDetailBytes = 4096
	detailSettings.ResponseMaxBytes = 380
	detailTool, err := newAgentTranscriptTool(detailSettings, TranscriptFiles{Messages: detailPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dArgs := map[string]any{"step": "1.2", "part": "result"}
	var assembled strings.Builder
	for page := 0; page < 30; page++ {
		dHead, dh, dBody := runAgentTranscript(t, detailTool, dArgs, tools.ExecutionContext{CallID: "c"})
		if total := len(dHead) + 1 + len(dBody); int64(total) > detailSettings.ResponseMaxBytes {
			t.Fatalf("detail page %d exceeded budget: %d > %d (head: %s)", page, total, detailSettings.ResponseMaxBytes, dHead)
		}
		assembled.WriteString(dBody)
		next, ok := dh["next"].(map[string]any)
		if !ok {
			break
		}
		dArgs = next
	}
	if !strings.Contains(assembled.String(), "日本語😀é_row") {
		t.Fatalf("detail reassembly corrupted multibyte text: %q", assembled.String())
	}
}

func TestAgentTranscriptRejectsRemoteBeforeExecuteRemote(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer server.Close()

	dir := t.TempDir()
	entry := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"proj"}}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := remote.NewHub(nil)
	defer hub.Close()

	settings := transcriptTestSettings()
	settings.AllowRemote = true
	settings.Remotes = []string{"peer"}
	tool, err := newTranscriptTool(settings, TranscriptFiles{}, nil, nil,
		remoteReader{allow: true, names: []string{"peer"}, directory: hub.Directory(dir)},
		agentTranscriptOutput{responseMaxBytes: settings.ResponseMaxBytes})
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range []map[string]any{
		{"path": "remote:peer/profile:main/dev/coder"},
		{"cursor": "remote:peer/abc123"},
	} {
		hl, h, body := runAgentTranscript(t, tool, args, tools.ExecutionContext{CallID: "c"})
		if body != "" || h["error"] != "remote_unavailable_in_exec" || h["use"] != "extension.transcript" {
			t.Fatalf("%v: got head=%s body=%q", args, hl, body)
		}
	}
	if hits != 0 {
		t.Fatalf("remote server was hit %d times, want 0", hits)
	}
}

func TestAgentTranscriptPathErrorsAndInfoAllowlistStripPaths(t *testing.T) {
	wsDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.jsonl")
	writeTestTranscript(t, outsideFile, userLine("secret"), answerLine(1, 1, textItem("hidden")))

	notes := filepath.Join(wsDir, "notes.txt")
	if err := os.WriteFile(notes, []byte("plain text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(wsDir, "ok.jsonl")
	writeTestTranscript(t, valid, userLine("hi"), answerLine(1, 1, textItem("ok")))

	settings := transcriptTestSettings()
	settings.AllowPath = true
	execCtx := tools.ExecutionContext{CallID: "c", WorkspaceRoot: wsDir}
	tool, err := newAgentTranscriptTool(settings, TranscriptFiles{Messages: valid}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// N11: not_found inside workspace
	hl, h, body := runAgentTranscript(t, tool, map[string]any{"path": "path:" + filepath.Join(wsDir, "missing.jsonl")}, execCtx)
	if body != "" || h["error"] != "not_found" || h["msg"] != "Could not find missing.jsonl" {
		t.Fatalf("not_found: head=%s body=%q", hl, body)
	}
	if _, hasPath := h["path"]; hasPath || strings.Contains(hl, wsDir) {
		t.Fatalf("not_found leaked path: %s", hl)
	}

	// N11: path_outside_workspace
	hl, h, body = runAgentTranscript(t, tool, map[string]any{"path": "path:" + outsideFile}, execCtx)
	if body != "" || h["error"] != "path_outside_workspace" {
		t.Fatalf("outside: head=%s body=%q", hl, body)
	}
	if _, hasPath := h["path"]; hasPath || strings.Contains(hl, outsideDir) || strings.Contains(hl, wsDir) {
		t.Fatalf("outside leaked path: %s", hl)
	}

	// not_a_transcript strips path info key
	hl, h, body = runAgentTranscript(t, tool, map[string]any{"path": "path:" + notes}, execCtx)
	if body != "" || h["error"] != "not_a_transcript" {
		t.Fatalf("not_a_transcript: head=%s body=%q", hl, body)
	}
	if _, hasPath := h["path"]; hasPath || strings.Contains(hl, wsDir) {
		t.Fatalf("not_a_transcript leaked path: %s", hl)
	}

	// DD18 / N16: flattened allowlisted info (bytes, scan_max_bytes, available) + defense-in-depth absolute path drop
	smallScan := settings
	smallScan.ScanMaxBytes = 5
	smallTool, _ := newAgentTranscriptTool(smallScan, TranscriptFiles{Messages: valid}, nil, nil)
	hl, h, _ = runAgentTranscript(t, smallTool, map[string]any{}, execCtx)
	if h["error"] != "transcript_too_large" {
		t.Fatalf("expected transcript_too_large: %s", hl)
	}
	if _, ok := h["bytes"].(string); !ok {
		t.Fatalf("bytes must be flattened as string: %s", hl)
	}
	if _, ok := h["scan_max_bytes"].(string); !ok {
		t.Fatalf("scan_max_bytes must be flattened as string: %s", hl)
	}

	// Defense in depth: absolute-path values on allowlisted keys and unknown keys are dropped.
	failRes := (agentTranscriptOutput{}).fail(execCtx, tools.StatusInvalidInput, "invalid_turns", "bad turns",
		tools.Information{Key: "turns", Value: "/abs/secret/path"},
		tools.Information{Key: "path", Value: "rel/path.jsonl"},
		tools.Information{Key: "available", Value: []string{"dev/coder", "/abs/hidden"}},
	)
	out, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, failRes)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, _ = assertAgentEnvelopeValid(t, out)
	if _, hasTurns := h["turns"]; hasTurns {
		t.Fatalf("absolute-path value on allowlisted key must be dropped: %s", hl)
	}
	if _, hasPath := h["path"]; hasPath {
		t.Fatalf("non-allowlisted key must be dropped: %s", hl)
	}
	if h["available"] != "dev/coder" {
		t.Fatalf("available list flattening failed: %s", hl)
	}
}
