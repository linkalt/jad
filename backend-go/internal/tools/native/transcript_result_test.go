package native

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func execResultAndRender(t *testing.T, tool tools.Tool, format tools.ResultFormat, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, string) {
	t.Helper()
	if execution.CallID == "" {
		execution.CallID = "call_1"
	}
	execution.ResultFormat = format
	res, err := tool.ExecuteResult(t.Context(), arguments, execution)
	if err != nil {
		t.Fatalf("ExecuteResult(%s): %v", format, err)
	}
	out, err := tools.Render(format, execution.CallID, res)
	if err != nil {
		t.Fatalf("Render(%s): %v", format, err)
	}
	return res, out
}

func TestTranscriptResultV1AndV2(t *testing.T) {
	settings := transcriptTestSettings()
	settings.AllowPath = true

	dir := t.TempDir()
	emptyPath := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	popPath := filepath.Join(dir, "populated.jsonl")
	writeTestTranscript(t, popPath,
		userLine("first question"),
		answerLine(1, 1, textItem("first answer")),
		userLine("second question"),
		answerLine(2, 1, callItem("c1", "read", `{"path":"a.txt"}`)),
		resultLine("c1", "hello world"),
		answerLine(2, 2, textItem("done")),
	)

	compactedPath := filepath.Join(dir, "compacted.jsonl")
	backupPath := filepath.Join(dir, "backup.jsonl")
	writeTestTranscript(t, compactedPath, userLine("kept"), answerLine(41, 1, textItem("kept answer")))
	writeTestTranscript(t, backupPath, userLine("old"), answerLine(1, 1, textItem("old answer")))

	otherPath := filepath.Join(dir, "other.jsonl")
	writeTestTranscript(t, otherPath, userLine("other"), answerLine(1, 1, textItem("other answer")))
	profiles := &fakeTranscriptProfiles{targets: map[string]TranscriptTarget{
		"|review/reviewer": {Session: "demo", Profile: "review/reviewer", Files: TranscriptFiles{Messages: otherPath}},
	}}

	// 1. Both NewTranscriptTool and NewAgentTranscriptTool expose Execute == nil && ExecuteResult != nil.
	nativeTool, err := NewTranscriptTool(settings, TranscriptFiles{Messages: popPath}, profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	agentTool, err := NewAgentTranscriptTool(settings, TranscriptFiles{Messages: popPath}, profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]tools.Tool{"NewTranscriptTool": nativeTool, "NewAgentTranscriptTool": agentTool} {
		if tool.Execute != nil {
			t.Fatalf("%s: Execute must be nil", name)
		}
		if tool.ExecuteResult == nil {
			t.Fatalf("%s: ExecuteResult must be non-nil", name)
		}
	}

	execCtx := tools.ExecutionContext{CallID: "call_tx", WorkspaceRoot: dir}

	// 2. Index: empty transcript.
	emptyNative, err := NewTranscriptTool(settings, TranscriptFiles{Messages: emptyPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	emptyAgent, err := NewAgentTranscriptTool(settings, TranscriptFiles{Messages: emptyPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resV1, outV1 := execResultAndRender(t, emptyNative, tools.ResultFormatV1, map[string]any{}, execCtx)
	resV2, outV2 := execResultAndRender(t, emptyNative, tools.ResultFormatV2, map[string]any{}, execCtx)
	_, outAgent := execResultAndRender(t, emptyAgent, tools.ResultFormatV2, map[string]any{}, execCtx)

	parsedV1 := parseNativeResult(t, outV1)
	if parsedV1.status != "ok" || parsedV1.summary != "transcript is empty" || parsedV1.info["transcript"] != emptyPath {
		t.Fatalf("empty v1 = %+v", parsedV1)
	}
	if strings.Contains(outV1, "--- CONTENT ") {
		t.Fatalf("empty v1 must not have CONTENT:\n%s", outV1)
	}
	if !reflect.DeepEqual(resV1.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) {
		t.Fatalf("empty meta v1=%+v v2=%+v", resV1.Meta, resV2.Meta)
	}
	if outV2 != outAgent {
		t.Fatalf("empty v2 vs agent mismatch:\nv2:\n%s\nagent:\n%s", outV2, outAgent)
	}
	_, headV2, bodyV2 := assertAgentEnvelopeValid(t, outV2)
	if len(headV2) != 0 || bodyV2 != "" || strings.Contains(outV2, emptyPath) {
		t.Fatalf("empty v2 expected {} and empty body without path, got %q", outV2)
	}

	// 3. Index: populated transcript.
	_, outV1 = execResultAndRender(t, nativeTool, tools.ResultFormatV1, map[string]any{}, execCtx)
	resV2, outV2 = execResultAndRender(t, nativeTool, tools.ResultFormatV2, map[string]any{}, execCtx)
	_, outAgent = execResultAndRender(t, agentTool, tools.ResultFormatV2, map[string]any{}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if parsedV1.info["transcript"] != popPath || !strings.Contains(parsedV1.summary, "turns 1-2; the transcript holds turns 1-2") || !strings.Contains(outV1, "--- CONTENT ") {
		t.Fatalf("populated v1 = %+v\n%s", parsedV1, outV1)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) {
		t.Fatalf("populated v2 meta = %+v", resV2.Meta)
	}
	if outV2 != outAgent {
		t.Fatalf("populated v2 vs agent mismatch:\nv2:\n%s\nagent:\n%s", outV2, outAgent)
	}
	hlV2, headV2, _ := assertAgentEnvelopeValid(t, outV2)
	if headV2["holds"] != "1-2" || strings.Contains(hlV2, popPath) || strings.Contains(hlV2, "summary") {
		t.Fatalf("populated v2 head = %s", hlV2)
	}

	// 4. Index: paginated with next & indexHeadReserve check.
	manyPath := filepath.Join(dir, "many.jsonl")
	var manyLines []string
	for turn := 1; turn <= 8; turn++ {
		manyLines = append(manyLines, userLine(fmt.Sprintf("turn %d question", turn)), answerLine(turn, 1, textItem(fmt.Sprintf("turn %d answer", turn))))
	}
	writeTestTranscript(t, manyPath, manyLines...)
	smallPageSettings := settings
	smallPageSettings.ResponseMaxBytes = 260
	pagedNative, err := NewTranscriptTool(smallPageSettings, TranscriptFiles{Messages: manyPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pagedAgent, err := NewAgentTranscriptTool(smallPageSettings, TranscriptFiles{Messages: manyPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, outV1 = execResultAndRender(t, pagedNative, tools.ResultFormatV1, map[string]any{}, execCtx)
	resV2, outV2 = execResultAndRender(t, pagedNative, tools.ResultFormatV2, map[string]any{}, execCtx)
	_, outAgent = execResultAndRender(t, pagedAgent, tools.ResultFormatV2, map[string]any{}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if parsedV1.info["cursor"] == "" || parsedV1.info["truncated"] != "true" {
		t.Fatalf("paginated index v1 missing cursor/truncated: %+v", parsedV1.info)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("paginated index v2 mismatch/meta: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, _ = assertAgentEnvelopeValid(t, outV2)
	nextObj, ok := headV2["next"].(map[string]any)
	if !ok || nextObj["cursor"] == "" {
		t.Fatalf("paginated index v2 missing next.cursor: %s", hlV2)
	}
	reserveV1 := (nativeTranscriptOutput{responseMaxBytes: smallPageSettings.ResponseMaxBytes}).indexHeadReserve(
		tools.ExecutionContext{ResultFormat: tools.ResultFormatV1}, transcriptIndexPage{source: "messages"}, "id", 0, 100,
	)
	reserveV2 := (nativeTranscriptOutput{responseMaxBytes: smallPageSettings.ResponseMaxBytes}).indexHeadReserve(
		tools.ExecutionContext{ResultFormat: tools.ResultFormatV2}, transcriptIndexPage{source: "messages"}, "id", 0, 100,
	)
	if reserveV1 != 0 || reserveV2 <= 0 {
		t.Fatalf("indexHeadReserve v1=%d (want 0), v2=%d (want >0)", reserveV1, reserveV2)
	}

	// 5. Index: compacted transcript with older: {"source":"backup"}.
	compactedNative, err := NewTranscriptTool(settings, TranscriptFiles{Messages: compactedPath, Backup: backupPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	compactedAgent, err := NewAgentTranscriptTool(settings, TranscriptFiles{Messages: compactedPath, Backup: backupPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, outV1 = execResultAndRender(t, compactedNative, tools.ResultFormatV1, map[string]any{}, execCtx)
	resV2, outV2 = execResultAndRender(t, compactedNative, tools.ResultFormatV2, map[string]any{}, execCtx)
	_, outAgent = execResultAndRender(t, compactedAgent, tools.ResultFormatV2, map[string]any{}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if !strings.Contains(parsedV1.summary, "backup") || parsedV1.info["transcript"] != compactedPath {
		t.Fatalf("compacted v1 = %+v", parsedV1)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("compacted v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, _ = assertAgentEnvelopeValid(t, outV2)
	olderObj, ok := headV2["older"].(map[string]any)
	if !ok || olderObj["source"] != "backup" {
		t.Fatalf("compacted v2 missing older={source:backup}: %s", hlV2)
	}

	// 6. Index: budget-cut with cut: true.
	longPreviewPath := filepath.Join(dir, "long_preview.jsonl")
	writeTestTranscript(t, longPreviewPath, userLine(strings.Repeat("x", 180)), answerLine(1, 1, textItem(strings.Repeat("y", 180))))
	cutIdxSettings := settings
	cutIdxSettings.ResponseMaxBytes = 140
	cutIdxNative, err := NewTranscriptTool(cutIdxSettings, TranscriptFiles{Messages: longPreviewPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cutIdxAgent, err := NewAgentTranscriptTool(cutIdxSettings, TranscriptFiles{Messages: longPreviewPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, outV1 = execResultAndRender(t, cutIdxNative, tools.ResultFormatV1, map[string]any{}, execCtx)
	resV2, outV2 = execResultAndRender(t, cutIdxNative, tools.ResultFormatV2, map[string]any{}, execCtx)
	_, outAgent = execResultAndRender(t, cutIdxAgent, tools.ResultFormatV2, map[string]any{}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if parsedV1.info["truncated"] != "true" || !strings.Contains(parsedV1.body, "…+") {
		t.Fatalf("cut index v1 = %+v\nbody=%q", parsedV1.info, parsedV1.body)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("cut index v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, bodyV2 = assertAgentEnvelopeValid(t, outV2)
	if headV2["cut"] != true || !strings.Contains(bodyV2, "…+") {
		t.Fatalf("cut index v2 expected cut:true + midCut, got %s\n%s", hlV2, bodyV2)
	}

	// 7. Detail: single step.
	_, outV1 = execResultAndRender(t, nativeTool, tools.ResultFormatV1, map[string]any{"step": "1.1"}, execCtx)
	resV2, outV2 = execResultAndRender(t, nativeTool, tools.ResultFormatV2, map[string]any{"step": "1.1"}, execCtx)
	_, outAgent = execResultAndRender(t, agentTool, tools.ResultFormatV2, map[string]any{"step": "1.1"}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if !strings.HasPrefix(parsedV1.summary, "step 1.1, part ") || parsedV1.info["transcript"] != popPath || parsedV1.body != "== 1.1 assistant\nfirst answer" {
		t.Fatalf("detail single v1 = %+v", parsedV1)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("detail single v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, bodyV2 = assertAgentEnvelopeValid(t, outV2)
	if len(headV2) != 0 || bodyV2 != "== 1.1 assistant\nfirst answer" || strings.Contains(hlV2, popPath) {
		t.Fatalf("detail single v2 head=%s body=%q", hlV2, bodyV2)
	}

	// 8. Detail: paginated with span/next + detailHeadReserve check.
	bigDetailPath := filepath.Join(dir, "big_detail.jsonl")
	writeTestTranscript(t, bigDetailPath, userLine("q"), answerLine(1, 1, textItem(strings.Repeat("A", 400))))
	detailPageSettings := settings
	detailPageSettings.MaxDetailBytes = 200
	detailPageSettings.ResponseMaxBytes = 300
	detailNative, err := NewTranscriptTool(detailPageSettings, TranscriptFiles{Messages: bigDetailPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	detailAgent, err := NewAgentTranscriptTool(detailPageSettings, TranscriptFiles{Messages: bigDetailPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, outV1 = execResultAndRender(t, detailNative, tools.ResultFormatV1, map[string]any{"step": "1.1"}, execCtx)
	resV2, outV2 = execResultAndRender(t, detailNative, tools.ResultFormatV2, map[string]any{"step": "1.1"}, execCtx)
	_, outAgent = execResultAndRender(t, detailAgent, tools.ResultFormatV2, map[string]any{"step": "1.1"}, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if parsedV1.info["cursor"] == "" || parsedV1.info["truncated"] != "true" || parsedV1.info["transcript"] != bigDetailPath {
		t.Fatalf("detail paginated v1 = %+v", parsedV1.info)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("detail paginated v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, _ = assertAgentEnvelopeValid(t, outV2)
	if _, hasSpan := headV2["span"].(string); !hasSpan {
		t.Fatalf("detail paginated v2 missing span: %s", hlV2)
	}
	if nextMap, ok := headV2["next"].(map[string]any); !ok || nextMap["cursor"] == "" {
		t.Fatalf("detail paginated v2 missing next.cursor: %s", hlV2)
	}
	dReserveV1 := (nativeTranscriptOutput{responseMaxBytes: detailPageSettings.ResponseMaxBytes}).detailHeadReserve(
		tools.ExecutionContext{ResultFormat: tools.ResultFormatV1}, "", "messages", "id", transcriptStepID{turn: 1, step: 1}, transcriptStepID{turn: 1, step: 1}, "text", 0, 400, detailPageSettings.MaxDetailBytes,
	)
	dReserveV2 := (nativeTranscriptOutput{responseMaxBytes: detailPageSettings.ResponseMaxBytes}).detailHeadReserve(
		tools.ExecutionContext{ResultFormat: tools.ResultFormatV2}, "", "messages", "id", transcriptStepID{turn: 1, step: 1}, transcriptStepID{turn: 1, step: 1}, "text", 0, 400, detailPageSettings.MaxDetailBytes,
	)
	if dReserveV1 != 0 || dReserveV2 <= 0 {
		t.Fatalf("detailHeadReserve v1=%d (want 0), v2=%d (want >0)", dReserveV1, dReserveV2)
	}

	// 9. Detail: budget-cut with cut: true.
	cutPage := transcriptDetailPage{
		path:     bigDetailPath,
		fromStep: transcriptStepID{turn: 1, step: 1},
		toStep:   transcriptStepID{turn: 1, step: 1},
		part:     "text",
		from:     0,
		to:       120,
		total:    120,
		text:     strings.Repeat("A", 120),
	}
	cutDetRes := (nativeTranscriptOutput{responseMaxBytes: 50}).renderDetail(execCtx, cutPage)
	cutDetV1, err := tools.Render(tools.ResultFormatV1, execCtx.CallID, cutDetRes)
	if err != nil {
		t.Fatal(err)
	}
	cutDetV2, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, cutDetRes)
	if err != nil {
		t.Fatal(err)
	}
	cutDetAgent, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, (agentTranscriptOutput{responseMaxBytes: 50}).renderDetail(execCtx, cutPage))
	if err != nil {
		t.Fatal(err)
	}
	if parseNativeResult(t, cutDetV1).info["truncated"] != "true" {
		t.Fatalf("detail cut v1 missing truncated: %s", cutDetV1)
	}
	if !reflect.DeepEqual(cutDetRes.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || cutDetV2 != cutDetAgent {
		t.Fatalf("detail cut v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", cutDetRes.Meta, cutDetV2, cutDetAgent)
	}
	hlV2, headV2, bodyV2 = assertAgentEnvelopeValid(t, cutDetV2)
	if headV2["cut"] != true || !strings.Contains(bodyV2, "…+") {
		t.Fatalf("detail cut v2 expected cut:true + midCut, got %s\n%s", hlV2, bodyV2)
	}

	// 10. Errors: transcript_children_denied, invalid_turns, no_such_step, not_a_transcript, no_such_profile.
	notesFile := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notesFile, []byte("plain text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	noChildSettings := settings
	noChildSettings.AllowChildren = false
	noChildNative, err := NewTranscriptTool(noChildSettings, TranscriptFiles{Messages: popPath}, profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	errorCases := []struct {
		name     string
		tool     tools.Tool
		args     map[string]any
		exec     tools.ExecutionContext
		wantCode string
		wantStat tools.Status
		v1Key    string
		v2Key    string
		dropKey  string
	}{
		{
			name:     "transcript_children_denied",
			tool:     noChildNative,
			args:     map[string]any{},
			exec:     tools.ExecutionContext{CallID: "e1", AgentDepth: 1, WorkspaceRoot: dir},
			wantCode: "transcript_children_denied",
			wantStat: tools.StatusForbidden,
		},
		{
			name:     "invalid_turns",
			tool:     nativeTool,
			args:     map[string]any{"turns": "abc"},
			exec:     execCtx,
			wantCode: "invalid_turns",
			wantStat: tools.StatusInvalidInput,
		},
		{
			name:     "no_such_step",
			tool:     nativeTool,
			args:     map[string]any{"step": "99.1"},
			exec:     execCtx,
			wantCode: "no_such_step",
			wantStat: tools.StatusNotFound,
		},
		{
			name:     "not_a_transcript",
			tool:     nativeTool,
			args:     map[string]any{"path": "path:" + notesFile},
			exec:     execCtx,
			wantCode: "not_a_transcript",
			wantStat: tools.StatusInvalidInput,
			v1Key:    "path",
			dropKey:  "path",
		},
		{
			name:     "no_such_profile",
			tool:     nativeTool,
			args:     map[string]any{"path": "profile:dev/nobody"},
			exec:     execCtx,
			wantCode: "no_such_profile",
			wantStat: tools.StatusNotFound,
			v1Key:    "available",
			v2Key:    "available",
		},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			r1, o1 := execResultAndRender(t, tc.tool, tools.ResultFormatV1, tc.args, tc.exec)
			r2, o2 := execResultAndRender(t, tc.tool, tools.ResultFormatV2, tc.args, tc.exec)
			p1 := parseNativeResult(t, o1)
			if p1.status != string(tc.wantStat) || p1.info["error_code"] != tc.wantCode {
				t.Fatalf("v1 = %+v, want status=%s code=%s", p1, tc.wantStat, tc.wantCode)
			}
			if tc.v1Key != "" && p1.info[tc.v1Key] == "" {
				t.Fatalf("v1 missing expected INFORMATION %q: %+v", tc.v1Key, p1.info)
			}
			wantMeta := tools.ToolMeta{V: 1, OK: false, Code: tc.wantCode, Status: tc.wantStat}
			if !reflect.DeepEqual(r1.Meta, wantMeta) || !reflect.DeepEqual(r2.Meta, wantMeta) {
				t.Fatalf("meta v1=%+v v2=%+v, want %+v", r1.Meta, r2.Meta, wantMeta)
			}
			hl, h, b := assertAgentEnvelopeValid(t, o2)
			if b != "" || h["error"] != tc.wantCode || h["msg"] != p1.summary {
				t.Fatalf("v2 = head %s body %q, want code=%s msg=%q", hl, b, tc.wantCode, p1.summary)
			}
			if tc.dropKey != "" {
				if _, exists := h[tc.dropKey]; exists || strings.Contains(hl, dir) {
					t.Fatalf("v2 leaked %q or path in %s", tc.dropKey, hl)
				}
			}
			if tc.v2Key != "" && h[tc.v2Key] == "" {
				t.Fatalf("v2 missing allowlisted key %q: %s", tc.v2Key, hl)
			}
		})
	}

	// Verify "use" is placed first in filterAgentFailInfo.
	failWithUse := buildTranscriptFailResult("c1", tools.StatusInvalidInput, "remote_unavailable_in_exec", "remote unavailable", agentTranscriptFailInfoAllowlist,
		tools.Information{Key: "available", Value: "main"},
		tools.Information{Key: "path", Value: "/abs/secret"},
		tools.Information{Key: "use", Value: "extension.transcript"},
	)
	renderedUse, err := tools.Render(tools.ResultFormatV2, "c1", failWithUse)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(renderedUse, `{"error":"remote_unavailable_in_exec","msg":"remote unavailable","use":"extension.transcript","available":"main"}`) {
		t.Fatalf("use must be first and path dropped, got %q", renderedUse)
	}

	// 11. NewAgentTranscriptTool always-v2 contract (even when rendered with ResultFormatV1) + rejects remote:.
	agentRes, err := agentTool.ExecuteResult(t.Context(), map[string]any{}, tools.ExecutionContext{CallID: "ca", ResultFormat: tools.ResultFormatV1})
	if err != nil {
		t.Fatal(err)
	}
	if !agentRes.PreRendered || !reflect.DeepEqual(agentRes.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) {
		t.Fatalf("agent always-v2 result = %+v", agentRes)
	}
	forcedV1Out, err := tools.Render(tools.ResultFormatV1, "ca", agentRes)
	if err != nil {
		t.Fatal(err)
	}
	hlA, hA, _ := assertAgentEnvelopeValid(t, forcedV1Out)
	if hA["holds"] != "1-2" {
		t.Fatalf("agent rendered under v1 must remain v2: %s", hlA)
	}
	remoteAgentTool, err := NewAgentTranscriptTool(sessionfs.NativeTranscriptSettings{
		LineMaxBytes: 4096, ScanMaxBytes: 1 << 20, MaxDetailBytes: 4096, ResponseMaxBytes: 8192, TimeoutMs: 5000,
		AllowRemote: true, Remotes: []string{"peer"},
	}, TranscriptFiles{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rRemote, err := remoteAgentTool.ExecuteResult(t.Context(), map[string]any{"path": "remote:peer/profile:main/dev/coder"}, tools.ExecutionContext{CallID: "cr", ResultFormat: tools.ResultFormatV1})
	if err != nil {
		t.Fatal(err)
	}
	if !rRemote.PreRendered || rRemote.Meta.OK || rRemote.Meta.Code != "remote_unavailable_in_exec" || rRemote.Meta.Status != tools.StatusInvalidInput {
		t.Fatalf("agent remote refusal meta/prerendered = %+v", rRemote)
	}
}

func TestTranscriptsResultV1AndV2(t *testing.T) {
	f := newRunsFixture(t)
	for i, id := range []string{"sub_00000001", "sub_00000002", "sub_00000003"} {
		f.addRun(t, id, runOwn, subagentRunDone, "alpha", "call_"+id, "x\n", time.Duration(i+1)*time.Minute)
	}
	f.addRun(t, "sub_00000004", runOther, subagentRunDone, "alpha", "call_4", "x\n", 4*time.Minute)
	// Add a corrupt manifest directory to trigger skipped:1.
	runsManifestDir := filepath.Join(f.storage, subagentManifestDir)
	if err := os.MkdirAll(runsManifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runsManifestDir, "sub_deadbeef.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	f.settings.AllowOtherSessions = false
	f.settings.MaxEntries = 2
	f.target.PersistRuns = false
	f.set()

	sessions := fakeSessions{"demo", "other"}

	nativeTool, err := NewTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	agentTool, err := NewAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]tools.Tool{"NewTranscriptsTool": nativeTool, "NewAgentTranscriptsTool": agentTool} {
		if tool.Execute != nil {
			t.Fatalf("%s: Execute must be nil", name)
		}
		if tool.ExecuteResult == nil {
			t.Fatalf("%s: ExecuteResult must be non-nil", name)
		}
	}

	execCtx := tools.ExecutionContext{CallID: "call_ts", SessionKey: runOwn, WorkspaceRoot: f.dir}

	// 1. Sessions listing under v1 and v2.
	allowSessSettings := f.settings
	allowSessSettings.AllowOtherSessions = true
	sessNative, err := NewTranscriptsTool(allowSessSettings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessAgent, err := NewAgentTranscriptsTool(allowSessSettings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, outV1 := execResultAndRender(t, sessNative, tools.ResultFormatV1, map[string]any{"path": "sessions"}, execCtx)
	resV2, outV2 := execResultAndRender(t, sessNative, tools.ResultFormatV2, map[string]any{"path": "sessions"}, execCtx)
	_, outAgent := execResultAndRender(t, sessAgent, tools.ResultFormatV2, map[string]any{"path": "sessions"}, execCtx)

	parsedV1 := parseNativeResult(t, outV1)
	if parsedV1.status != "ok" || !strings.Contains(parsedV1.summary, "sessions") || !strings.Contains(parsedV1.body, transcriptsLegendNoFile) {
		t.Fatalf("sessions v1 = %+v", parsedV1)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("sessions v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, _, bodyV2 := assertAgentEnvelopeValid(t, outV2)
	if strings.Contains(hlV2, "summary") || strings.Contains(bodyV2, transcriptsLegendNoFile) || bodyV2 != "demo\nother" {
		t.Fatalf("sessions v2 = head %s body %q", hlV2, bodyV2)
	}

	// 2. Sub-agent runs with pagination next.limit and warn (nonpersistent_runs, hidden:1, skipped:1, truncated).
	args := map[string]any{"path": "profile:dev/coder", "limit": float64(2)}
	_, outV1 = execResultAndRender(t, nativeTool, tools.ResultFormatV1, args, execCtx)
	resV2, outV2 = execResultAndRender(t, nativeTool, tools.ResultFormatV2, args, execCtx)
	_, outAgent = execResultAndRender(t, agentTool, tools.ResultFormatV2, args, execCtx)

	parsedV1 = parseNativeResult(t, outV1)
	if parsedV1.info["note"] == "" || parsedV1.info["hidden"] == "" || parsedV1.info["truncated"] != "true" || parsedV1.info["cursor"] == "" {
		t.Fatalf("runs v1 missing expected info: %+v", parsedV1.info)
	}
	if !strings.Contains(parsedV1.body, transcriptsLegendNoFile) {
		t.Fatalf("runs v1 missing legend: %q", parsedV1.body)
	}
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("runs v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, bodyV2 := assertAgentEnvelopeValid(t, outV2)
	nextMap, ok := headV2["next"].(map[string]any)
	if !ok || nextMap["cursor"] == "" || nextMap["limit"] != float64(2) {
		t.Fatalf("runs v2 next = %#v", headV2["next"])
	}
	wantWarn := []any{"nonpersistent_runs", "hidden:1", "truncated"}
	if fmt.Sprint(headV2["warn"]) != fmt.Sprint(wantWarn) {
		t.Fatalf("runs v2 warn = %#v, want %#v (head=%s)", headV2["warn"], wantWarn, hlV2)
	}

	// skipped:1 rendering parity between nativeTranscriptsOutput (v1/v2) and agentTranscriptsOutput (v2).
	skipPage := transcriptsPage{levelKind: "runs", skipped: 1, notes: []string{"this profile has no sub-agent storage"}}
	skipV1Res := (nativeTranscriptsOutput{}).render(execCtx, skipPage)
	skipV1Out, err := tools.Render(tools.ResultFormatV1, execCtx.CallID, skipV1Res)
	if err != nil {
		t.Fatal(err)
	}
	skipV2Out, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, skipV1Res)
	if err != nil {
		t.Fatal(err)
	}
	skipAgentOut, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, (agentTranscriptsOutput{}).render(execCtx, skipPage))
	if err != nil {
		t.Fatal(err)
	}
	if parseNativeResult(t, skipV1Out).info["skipped"] != "1 could not be read" {
		t.Fatalf("skipped v1 missing skipped info: %s", skipV1Out)
	}
	if skipV2Out != skipAgentOut {
		t.Fatalf("skipped v2 vs agent mismatch:\nv2:\n%s\nagent:\n%s", skipV2Out, skipAgentOut)
	}
	_, skipHeadV2, _ := assertAgentEnvelopeValid(t, skipV2Out)
	if fmt.Sprint(skipHeadV2["warn"]) != "[skipped:1]" {
		t.Fatalf("skipped v2 warn = %#v", skipHeadV2["warn"])
	}
	if strings.Contains(bodyV2, transcriptsLegendNoFile) || strings.Contains(hlV2, "summary") {
		t.Fatalf("runs v2 should drop legend and summary: head=%s body=%q", hlV2, bodyV2)
	}

	// 3. Errors: invalid_path, too_many, transcripts_session_denied.
	smallScan := f.settings
	smallScan.ScanMaxEntries = 1
	smallScanNative, err := NewTranscriptsTool(smallScan, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}

	errCases := []struct {
		name     string
		tool     tools.Tool
		args     map[string]any
		wantCode string
		wantStat tools.Status
	}{
		{"invalid_path", nativeTool, map[string]any{"path": "bad:path"}, "invalid_path", tools.StatusInvalidInput},
		{"too_many", smallScanNative, map[string]any{"path": "profile:dev/coder"}, "too_many", tools.StatusInvalidInput},
		{"transcripts_session_denied", nativeTool, map[string]any{"path": "session:other"}, "transcripts_session_denied", tools.StatusForbidden},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			r1, o1 := execResultAndRender(t, tc.tool, tools.ResultFormatV1, tc.args, execCtx)
			r2, o2 := execResultAndRender(t, tc.tool, tools.ResultFormatV2, tc.args, execCtx)
			p1 := parseNativeResult(t, o1)
			if p1.status != string(tc.wantStat) || p1.info["error_code"] != tc.wantCode {
				t.Fatalf("v1 = %+v, want %s/%s", p1, tc.wantStat, tc.wantCode)
			}
			wantMeta := tools.ToolMeta{V: 1, OK: false, Code: tc.wantCode, Status: tc.wantStat}
			if !reflect.DeepEqual(r1.Meta, wantMeta) || !reflect.DeepEqual(r2.Meta, wantMeta) {
				t.Fatalf("meta v1=%+v v2=%+v, want %+v", r1.Meta, r2.Meta, wantMeta)
			}
			hl, h, b := assertAgentEnvelopeValid(t, o2)
			if b != "" || h["error"] != tc.wantCode || h["msg"] != p1.summary {
				t.Fatalf("v2 = head %s body %q", hl, b)
			}
		})
	}

	// system_error path-leak exclusion on nativeTranscriptsOutput.fail under v2.
	leakFail := (nativeTranscriptsOutput{}).fail(execCtx, tools.StatusError, "list_failed", "The result could not be rendered",
		tools.Information{Key: "system_error", Value: filepath.Join(f.dir, "secret.json")},
		tools.Information{Key: "valid", Value: "sessions"},
	)
	leakV2, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, leakFail)
	if err != nil {
		t.Fatal(err)
	}
	hlLeak, hLeak, _ := assertAgentEnvelopeValid(t, leakV2)
	if _, hasSys := hLeak["system_error"]; hasSys || strings.Contains(hlLeak, f.dir) || hLeak["valid"] != "sessions" {
		t.Fatalf("system_error leaked or valid missing: %s", hlLeak)
	}

	// 4. NewAgentTranscriptsTool: defaultOwnRuns() == true, rejectRemote() == true, always renders v2 under ResultFormatV1.
	if !(agentTranscriptsOutput{}).defaultOwnRuns() || !(agentTranscriptsOutput{}).rejectRemote() {
		t.Fatal("agentTranscriptsOutput must defaultOwnRuns and rejectRemote")
	}
	// Empty path on NewAgentTranscriptsTool lists caller's own runs instead of profiles_moved.
	resOwn, err := agentTool.ExecuteResult(t.Context(), map[string]any{}, tools.ExecutionContext{CallID: "ca", SessionKey: runOwn, ResultFormat: tools.ResultFormatV1})
	if err != nil {
		t.Fatal(err)
	}
	if !resOwn.PreRendered || !resOwn.Meta.OK || resOwn.Meta.Status != tools.StatusOK {
		t.Fatalf("agent transcripts own runs = %+v", resOwn)
	}
	forcedV1Out, err := tools.Render(tools.ResultFormatV1, "ca", resOwn)
	if err != nil {
		t.Fatal(err)
	}
	assertAgentEnvelopeValid(t, forcedV1Out)
}

func TestDetectRemoteWireFormatAndRewriteRemoteV2(t *testing.T) {
	// 1. detectRemoteWireFormat cases.
	v1Standard := "{\"id\":\"r1\",\"status\":\"ok\",\"summary\":\"ok\"}\n\n--- INFORMATION ---\ncursor: c1\n\n--- CONTENT token=t1 encoding=utf8 ---\nhi\n--- END CONTENT token=t1 ---\n"
	if k, _, _ := detectRemoteWireFormat(v1Standard); k != wireV1 {
		t.Fatalf("standard v1 detected as %v, want wireV1", k)
	}

	v1EmptyID := "{\"id\":\"\",\"status\":\"ok\",\"summary\":\"ok\"}\n\n--- INFORMATION ---\ncursor: c1\n"
	if k, _, _ := detectRemoteWireFormat(v1EmptyID); k != wireV1 {
		t.Fatalf("empty-id v1 with INFORMATION detected as %v, want wireV1", k)
	}

	v2Simple := "{\"holds\":\"1-2\"}\n1.0 user | hi"
	if k, _, _ := detectRemoteWireFormat(v2Simple); k != wireV2 {
		t.Fatalf("v2 simple detected as %v, want wireV2", k)
	}

	// Historical v1 envelope quoted inside a v2 transcript detail body must classify as wireV2!
	v2QuotingV1 := "{\"span\":\"0-120/120\"}\n{\"id\":\"old_1\",\"status\":\"ok\",\"summary\":\"read\"}\n\n--- INFORMATION ---\nfile: x.go\n\n--- CONTENT token=t9 encoding=utf8 ---\npackage main\n--- END CONTENT token=t9 ---\n"
	if k, head, rest := detectRemoteWireFormat(v2QuotingV1); k != wireV2 || head["span"] == nil || !strings.Contains(rest, "--- INFORMATION ---") {
		t.Fatalf("v2 quoting historical v1 detected as %v (head=%v), want wireV2", k, head)
	}

	if k, _, _ := detectRemoteWireFormat("just plain text\n--- nothing ---"); k != wirePlain {
		t.Fatalf("plain text detected as %v, want wirePlain", k)
	}

	// 2. rewriteRemoteOutputForTool / rewriteRemoteV2 for transcripts v2.
	tsV2 := `{"next":{"cursor":"abc123","limit":25},"warn":["hidden:1"]}` + "\n" +
		"profile:proj:main/dev/coder active - - - -\n" +
		"subagent:proj:main/dev/coder/sub_12345678 done 10B - c1 coder\n" +
		"session:proj:other\n" +
		"item | path profile:proj:main/review/a | extra\n" +
		"/etc/passwd untouched\n" +
		"item | path /etc/passwd | ok"
	rewrittenTS := rewriteRemoteOutputForTool(tsV2, "peer", "proj", "transcripts", 0)
	hlTS, headTS, bodyTS := assertAgentEnvelopeValid(t, rewrittenTS)
	nextTS := headTS["next"].(map[string]any)
	if nextTS["cursor"] != "remote:peer/abc123" || nextTS["limit"] != float64(25) {
		t.Fatalf("transcripts v2 next = %s", hlTS)
	}
	for _, want := range []string{
		"remote:peer/profile:main/dev/coder active",
		"remote:peer/subagent:main/dev/coder/sub_12345678 done",
		"remote:peer/session:other",
		" | path remote:peer/profile:main/review/a | extra",
		"/etc/passwd untouched",
		" | path /etc/passwd | ok",
	} {
		if !strings.Contains(bodyTS, want) {
			t.Fatalf("transcripts v2 rewrite missing %q in:\n%s", want, bodyTS)
		}
	}
	if strings.Contains(bodyTS, "remote:peer//etc") {
		t.Fatalf("non-selector path must not be prefixed:\n%s", bodyTS)
	}

	// contentMax on transcripts v2 sets cut:true and midCuts body.
	cutTS := rewriteRemoteOutputForTool(tsV2, "peer", "proj", "transcripts", 40)
	_, cutHeadTS, cutBodyTS := assertAgentEnvelopeValid(t, cutTS)
	if cutHeadTS["cut"] != true || !strings.Contains(cutBodyTS, "…+") || len(cutBodyTS) > 40 {
		t.Fatalf("transcripts v2 contentMax cut failed: head=%v body=%q", cutHeadTS, cutBodyTS)
	}

	// 3. rewriteRemoteOutputForTool / rewriteRemoteV2 for transcript v2 (body untouched!).
	txV2 := `{"holds":"1-5","next":{"cursor":"cur_9","role":"assistant","tool":"exec","search":"foo","context":2}}` + "\n" +
		"profile:proj:main/dev/coder should stay verbatim\n" +
		"line | path profile:proj:main/dev/coder | stay verbatim"
	rewrittenTX := rewriteRemoteOutputForTool(txV2, "peer", "proj", "transcript", 0)
	hlTX, headTX, bodyTX := assertAgentEnvelopeValid(t, rewrittenTX)
	nextTX := headTX["next"].(map[string]any)
	if nextTX["cursor"] != "remote:peer/cur_9" || nextTX["role"] != "assistant" || nextTX["tool"] != "exec" || nextTX["search"] != "foo" || nextTX["context"] != float64(2) {
		t.Fatalf("transcript v2 next = %s", hlTX)
	}
	if strings.Contains(bodyTX, "remote:peer/") {
		t.Fatalf("transcript v2 body must stay untouched:\n%s", bodyTX)
	}
	cutTX := rewriteRemoteOutputForTool(txV2, "peer", "proj", "transcript", 35)
	_, cutHeadTX, cutBodyTX := assertAgentEnvelopeValid(t, cutTX)
	if cutHeadTX["cut"] != true || !strings.Contains(cutBodyTX, "…+") || len(cutBodyTX) > 35 {
		t.Fatalf("transcript v2 contentMax cut failed: head=%v body=%q", cutHeadTX, cutBodyTX)
	}
}

func TestRemoteReaderCrossVersionMatrixAndHooks(t *testing.T) {
	var handler func(w http.ResponseWriter, r *http.Request)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	entry := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"proj"}}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "peer.key.json")
	if err := os.WriteFile(keyPath, []byte(`{"kind":"remote_key","binding":"peer","token_env":"JAD_REMOTE_PEER"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAD_REMOTE_PEER", "test-remote-secret-0123456789abcdef")
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)

	reader := remoteReader{
		allow:     true,
		names:     []string{"peer"},
		directory: hub.Directory(dir).Scoped(remote.Scope{Keys: map[string]remote.Key{"peer": {Name: "k", File: keyPath}}}),
	}

	serveOutput := func(out string) {
		handler = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"output": out})
		}
	}

	txSettings := transcriptTestSettings()
	txSettings.AllowRemote = true
	txSettings.Remotes = []string{"peer"}
	txSettings.ResponseMaxBytes = 4096
	txTool, err := newTranscriptTool(txSettings, TranscriptFiles{}, nil, nil, reader, nativeTranscriptOutput{responseMaxBytes: txSettings.ResponseMaxBytes})
	if err != nil {
		t.Fatal(err)
	}

	tsSettings := transcriptsTestSettings()
	tsSettings.AllowRemote = true
	tsSettings.Remotes = []string{"peer"}
	tsTool, err := newTranscriptsTool(tsSettings, TranscriptFiles{}, nil, nil, nil, reader, nativeTranscriptsOutput{})
	if err != nil {
		t.Fatal(err)
	}

	txArgs := map[string]any{"path": "remote:peer/profile:main/dev/coder"}
	tsArgs := map[string]any{"path": "remote:peer/session:main"}

	// Case 1: Remote wireV1 + Local v1
	v1TXOK := "{\"id\":\"r1\",\"status\":\"ok\",\"summary\":\"profile:proj:main/dev/coder: turns 1-2\"}\n\n--- INFORMATION ---\ncursor: c_v1\ntruncated: true\n\n--- CONTENT token=t1 encoding=utf8 ---\n1.0 user | hi\n--- END CONTENT token=t1 ---\n"
	serveOutput(v1TXOK)
	res, out := execResultAndRender(t, txTool, tools.ResultFormatV1, txArgs, tools.ExecutionContext{CallID: "c1"})
	p := parseNativeResult(t, out)
	if !res.Meta.OK || res.Meta.Status != tools.StatusOK || p.info["cursor"] != "remote:peer/c_v1" || !strings.HasPrefix(p.summary, "remote:peer/profile:main/dev/coder") {
		t.Fatalf("v1+v1 tx OK: meta=%+v parsed=%+v", res.Meta, p)
	}

	v1TSOK := "{\"id\":\"r2\",\"status\":\"ok\",\"summary\":\"1 run\"}\n\n--- INFORMATION ---\nhidden: 2 not readable\nskipped: 1 could not be read\ntruncated: true\ncursor: ts_v1\n\n--- CONTENT token=t2 encoding=utf8 ---\n" + transcriptsLegend + "\nrun sub_1 | done | path subagent:proj:main/dev/coder/sub_1\n--- END CONTENT token=t2 ---\n"
	serveOutput(v1TSOK)
	res, out = execResultAndRender(t, tsTool, tools.ResultFormatV1, tsArgs, tools.ExecutionContext{CallID: "c2"})
	p = parseNativeResult(t, out)
	if !res.Meta.OK || p.info["cursor"] != "remote:peer/ts_v1" || !strings.Contains(p.body, "path remote:peer/subagent:main/dev/coder/sub_1") {
		t.Fatalf("v1+v1 ts OK: meta=%+v parsed=%+v", res.Meta, p)
	}

	v1Err := "{\"id\":\"re\",\"status\":\"not_found\",\"summary\":\"no such profile\"}\n\n--- INFORMATION ---\nerror_type: execution\nerror_code: no_such_profile\navailable: main\npath: /secret/host/path\n"
	serveOutput(v1Err)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV1, txArgs, tools.ExecutionContext{CallID: "c3"})
	p = parseNativeResult(t, out)
	if res.Meta.OK || res.Meta.Code != "no_such_profile" || res.Meta.Status != tools.StatusNotFound || p.info["path"] != "/secret/host/path" {
		t.Fatalf("v1+v1 err: meta=%+v parsed=%+v", res.Meta, p)
	}

	// Case 2: Remote wireV1 + Local v2
	v1TXCut := "{\"id\":\"r1c\",\"status\":\"ok\",\"summary\":\"step 1.1\"}\n\n--- INFORMATION ---\ntruncated: true\n\n--- CONTENT token=t1 encoding=utf8 ---\nhello…+10B…world\n--- END CONTENT token=t1 ---\n"
	serveOutput(v1TXCut)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV2, txArgs, tools.ExecutionContext{CallID: "c4"})
	hl, h, b := assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["cut"] != true || b != "hello…+10B…world" {
		t.Fatalf("v1->v2 tx cut: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	serveOutput(v1TSOK)
	res, out = execResultAndRender(t, tsTool, tools.ResultFormatV2, tsArgs, tools.ExecutionContext{CallID: "c5"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || strings.Contains(b, transcriptsLegend) || !strings.Contains(b, "remote:peer/subagent:main/dev/coder/sub_1") {
		t.Fatalf("v1->v2 ts: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}
	if nextMap, ok := h["next"].(map[string]any); !ok || nextMap["cursor"] != "remote:peer/ts_v1" {
		t.Fatalf("v1->v2 ts next = %s", hl)
	}
	if fmt.Sprint(h["warn"]) != "[hidden:2 skipped:1 truncated]" {
		t.Fatalf("v1->v2 ts warn = %#v", h["warn"])
	}

	serveOutput(v1Err)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV2, txArgs, tools.ExecutionContext{CallID: "c6"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !reflect.DeepEqual(res.Meta, tools.ToolMeta{V: 1, OK: false, Code: "no_such_profile", Status: tools.StatusNotFound}) || b != "" {
		t.Fatalf("v1->v2 err meta=%+v head=%s body=%q", res.Meta, hl, b)
	}
	if h["error"] != "no_such_profile" || h["available"] != "main" {
		t.Fatalf("v1->v2 err head=%s", hl)
	}
	if _, hasPath := h["path"]; hasPath || strings.Contains(hl, "/secret/host/path") {
		t.Fatalf("v1->v2 err leaked path: %s", hl)
	}

	// Case 3: Remote wireV2 + Local v2
	v2TXOK := "{\"holds\":\"1-3\",\"next\":{\"cursor\":\"c_v2\"}}\nprofile:proj:main/stay_verbatim"
	serveOutput(v2TXOK)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV2, txArgs, tools.ExecutionContext{CallID: "c7"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["next"].(map[string]any)["cursor"] != "remote:peer/c_v2" || b != "profile:proj:main/stay_verbatim" {
		t.Fatalf("v2+v2 tx OK: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	// contentMax cut on v2+v2 transcript
	tinyTXSettings := txSettings
	tinyTXSettings.ResponseMaxBytes = 20
	tinyTXTool, err := newTranscriptTool(tinyTXSettings, TranscriptFiles{}, nil, nil, reader, nativeTranscriptOutput{responseMaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	v2TXLong := "{\"holds\":\"1-3\"}\n" + strings.Repeat("Z", 60)
	serveOutput(v2TXLong)
	res, out = execResultAndRender(t, tinyTXTool, tools.ResultFormatV2, txArgs, tools.ExecutionContext{CallID: "c7b"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["cut"] != true || !strings.Contains(b, "…+") || len(b) > 20 {
		t.Fatalf("v2+v2 tx cut: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	v2TSOK := "{\"next\":{\"cursor\":\"ts_v2\"}}\nprofile:proj:main/dev/coder done 5B - c1 coder"
	serveOutput(v2TSOK)
	res, out = execResultAndRender(t, tsTool, tools.ResultFormatV2, tsArgs, tools.ExecutionContext{CallID: "c8"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["next"].(map[string]any)["cursor"] != "remote:peer/ts_v2" || !strings.HasPrefix(b, "remote:peer/profile:main/dev/coder ") {
		t.Fatalf("v2+v2 ts OK: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	v2Err := `{"error":"no_such_session","msg":"Remote session missing"}` + "\n"
	serveOutput(v2Err)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV2, txArgs, tools.ExecutionContext{CallID: "c9"})
	hl, h, _ = assertAgentEnvelopeValid(t, out)
	if !res.PreRendered || !reflect.DeepEqual(res.Meta, tools.ToolMeta{V: 1, OK: false, Code: "no_such_session", Status: tools.StatusNotFound}) || h["error"] != "no_such_session" {
		t.Fatalf("v2+v2 err: res=%+v head=%s", res, hl)
	}

	// Case 4: Remote wireV2 + Local v1
	serveOutput(v2TXOK)
	res, out = execResultAndRender(t, txTool, tools.ResultFormatV1, txArgs, tools.ExecutionContext{CallID: "c10"})
	p = parseNativeResult(t, out)
	if !res.Meta.OK || p.summary != "remote transcript" || p.info["cursor"] != "remote:peer/c_v2" || p.info["truncated"] != "true" || p.body != "profile:proj:main/stay_verbatim" {
		t.Fatalf("v2->v1 tx OK: meta=%+v parsed=%+v", res.Meta, p)
	}

	serveOutput(v2Err)
	res, out = execResultAndRender(t, tsTool, tools.ResultFormatV1, tsArgs, tools.ExecutionContext{CallID: "c11"})
	p = parseNativeResult(t, out)
	if !reflect.DeepEqual(res.Meta, tools.ToolMeta{V: 1, OK: false, Code: "no_such_session", Status: tools.StatusNotFound}) || p.status != "not_found" || p.info["error_code"] != "no_such_session" {
		t.Fatalf("v2->v1 err: meta=%+v parsed=%+v", res.Meta, p)
	}

	// Case 5: Remote wirePlain under both local v1 and v2
	serveOutput("plain remote text")
	for _, fmtKind := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		res, out = execResultAndRender(t, txTool, fmtKind, txArgs, tools.ExecutionContext{CallID: "cp"})
		if !res.Meta.OK || res.Meta.Status != tools.StatusOK || out != "plain remote text" {
			t.Fatalf("wirePlain (%s): meta=%+v out=%q", fmtKind, res.Meta, out)
		}
	}

	// Remote refusal and HTTP/transport error cases under both v1 and v2.
	disabledReader := reader
	disabledReader.allow = false
	disabledTool, err := newTranscriptTool(txSettings, TranscriptFiles{}, nil, nil, disabledReader, nativeTranscriptOutput{responseMaxBytes: txSettings.ResponseMaxBytes})
	if err != nil {
		t.Fatal(err)
	}
	unknownReader := reader
	unknownReader.names = []string{"other"}
	unknownTool, err := newTranscriptTool(txSettings, TranscriptFiles{}, nil, nil, unknownReader, nativeTranscriptOutput{responseMaxBytes: txSettings.ResponseMaxBytes})
	if err != nil {
		t.Fatal(err)
	}
	for _, fmtKind := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		rDis, _ := execResultAndRender(t, disabledTool, fmtKind, txArgs, tools.ExecutionContext{CallID: "cd"})
		if rDis.Meta.OK || rDis.Meta.Code != "remote_disabled" || rDis.Meta.Status != tools.StatusForbidden {
			t.Fatalf("remote_disabled (%s) meta = %+v", fmtKind, rDis.Meta)
		}
		rUnk, _ := execResultAndRender(t, unknownTool, fmtKind, txArgs, tools.ExecutionContext{CallID: "cu"})
		if rUnk.Meta.OK || rUnk.Meta.Code != "unknown_remote" || rUnk.Meta.Status != tools.StatusInvalidInput {
			t.Fatalf("unknown_remote (%s) meta = %+v", fmtKind, rUnk.Meta)
		}
		handler = func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		}
		rForb, _ := execResultAndRender(t, txTool, fmtKind, txArgs, tools.ExecutionContext{CallID: "cf"})
		if rForb.Meta.OK || rForb.Meta.Code != "remote_forbidden" || rForb.Meta.Status != tools.StatusForbidden {
			t.Fatalf("remote_forbidden (%s) meta = %+v", fmtKind, rForb.Meta)
		}
	}

	server.Close()
	for _, fmtKind := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		rUnreach, _ := execResultAndRender(t, txTool, fmtKind, txArgs, tools.ExecutionContext{CallID: "cur"})
		if rUnreach.Meta.OK || rUnreach.Meta.Code != "remote_unreachable" || rUnreach.Meta.Status != tools.StatusError {
			t.Fatalf("remote_unreachable (%s) meta = %+v", fmtKind, rUnreach.Meta)
		}
	}

	// Catalog.DispatchCallWithMeta + WithToolEventHooks on transcript and transcripts under v1 and v2.
	hookDir := t.TempDir()
	hookScript := filepath.Join(hookDir, "post.sh")
	hookLog := filepath.Join(hookDir, "payload.json")
	if err := os.WriteFile(hookScript, []byte("#!/bin/sh\ncat > "+hookLog+"\nprintf 'hook-note\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookSettings := sessionfs.HooksSettings{
		Enabled:        true,
		TimeoutMS:      5000,
		MaxOutputBytes: 4096,
		PostTool: []sessionfs.ToolEventHook{{
			Name:  "tx-post",
			Match: "*",
			Argv:  []string{hookScript},
		}},
	}
	localPath := filepath.Join(dir, "local.jsonl")
	writeTestTranscript(t, localPath, userLine("hello"), answerLine(1, 1, textItem("world")))
	localTX, err := NewTranscriptTool(transcriptTestSettings(), TranscriptFiles{Messages: localPath}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	localTS, err := NewTranscriptsTool(transcriptsTestSettings(), TranscriptFiles{}, nil, fakeSessions{"demo"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		tool tools.Tool
		args string
	}{
		{"transcript", localTX, `{}`},
		{"transcripts", localTS, `{"path":"sessions"}`},
	} {
		for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
			wrapped := WithToolEventHooks(tc.tool, hookSettings, dir)
			cat, err := tools.NewCatalog([]tools.Tool{wrapped})
			if err != nil {
				t.Fatal(err)
			}
			cat = cat.WithResultFormat(format)
			var argsMap map[string]any
			if err := json.Unmarshal([]byte(tc.args), &argsMap); err != nil {
				t.Fatal(err)
			}
			out, meta, err := tools.DispatchCallWithMeta(context.Background(), cat, tc.tool.Definition.Name, argsMap, tools.ExecutionContext{CallID: "hook_1", WorkspaceRoot: dir, ResultFormat: format})
			if err != nil {
				t.Fatalf("%s (%s) DispatchCallWithMeta: %v", tc.name, format, err)
			}
			if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
				t.Fatalf("%s (%s) meta = %+v", tc.name, format, meta)
			}
			if !strings.Contains(string(out), "hook-note") {
				t.Fatalf("%s (%s) missing hook-note:\n%s", tc.name, format, out)
			}
			rawPayload, err := os.ReadFile(hookLog)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(rawPayload, &payload); err != nil {
				t.Fatal(err)
			}
			rm, ok := payload["result_meta"].(map[string]any)
			if !ok || rm["ok"] != true || rm["status"] != "ok" {
				t.Fatalf("%s (%s) hook result_meta = %#v", tc.name, format, payload["result_meta"])
			}
		}
	}
}
