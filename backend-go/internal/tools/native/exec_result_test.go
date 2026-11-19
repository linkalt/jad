package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callExecCatalogWithMeta(t *testing.T, catalog *tools.Catalog, arguments string, execution tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "exec-call",
		"name":      "exec",
		"arguments": arguments,
	})
	if err != nil {
		t.Fatal(err)
	}
	output, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(output, &item); err != nil {
		t.Fatalf("function_call_output: %v: %s", err, output)
	}
	return item.Output, meta
}

func newExecV2Catalog(t *testing.T, settings sessionfs.NativeExecSettings, host *AsyncHost) *tools.Catalog {
	t.Helper()
	tool, err := NewExecTool(settings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	return catalog.WithResultFormat(tools.ResultFormatV2)
}

func TestExecResultV2BasicExitZeroAndNonZero(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	bashLang := settings.Langs["bash"]
	bashLang.LangMismatchExitCodes = []int{2}
	settings.Langs = map[string]sessionfs.NativeExecLang{"bash": bashLang}
	settings.LangNames = []string{"bash"}
	catalog := newExecV2Catalog(t, settings, nil)
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (1) echo hi -> "{}\nhi\n", Meta OK, ExitCode 0
	out, meta := callExecCatalogWithMeta(t, catalog, `{"code":"echo hi"}`, execCtx)
	if out != "{}\nhi\n" {
		t.Fatalf("case (1) output = %q, want %q", out, "{}\nhi\n")
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.Code != "" || meta.ExitCode == nil || *meta.ExitCode != 0 || meta.State != "done" {
		t.Fatalf("case (1) meta = %+v", meta)
	}

	// (2) echo out; echo err >&2; exit 3 -> "{\"exit\":3}\nout\n[stderr]\nerr\n"
	out, meta = callExecCatalogWithMeta(t, catalog, `{"code":"echo out; echo err >&2; exit 3"}`, execCtx)
	want := "{\"exit\":3}\nout\n[stderr]\nerr\n"
	if out != want {
		t.Fatalf("case (2) output = %q, want %q", out, want)
	}
	if meta == nil || meta.OK || meta.Status != tools.StatusError || meta.Code != "nonzero_exit" || meta.ExitCode == nil || *meta.ExitCode != 3 || meta.State != "done" {
		t.Fatalf("case (2) meta = %+v", meta)
	}
}

func TestExecResultV2Refusals(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	bashLang := settings.Langs["bash"]
	bashLang.LangMismatchExitCodes = []int{2}
	settings.Langs = map[string]sessionfs.NativeExecLang{"bash": bashLang}
	settings.LangNames = []string{"bash"}
	settings.LangNames = []string{"bash", "python"}
	settings.InputMaxBytes = 10
	catalog := newExecV2Catalog(t, settings, nil)
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (3) unknown_lang -> {"error":"unknown_lang","fix":{"one_of":[...]}}\n
	out, meta := callExecCatalogWithMeta(t, catalog, `{"lang":"nosuchlang","code":"echo x"}`, execCtx)
	wantUnknown := "{\"error\":\"unknown_lang\",\"fix\":{\"one_of\":[\"bash\",\"python\"]}}\n"
	if out != wantUnknown {
		t.Fatalf("case (3) output = %q, want %q", out, wantUnknown)
	}
	if meta == nil || meta.OK || meta.Code != "unknown_lang" || meta.Status != tools.StatusInvalidInput {
		t.Fatalf("case (3) meta = %+v", meta)
	}

	// (4a) conflicting_input with msg
	out, meta = callExecCatalogWithMeta(t, catalog, `{"code":"echo hi","filters":["a"]}`, execCtx)
	wantConflict := "{\"error\":\"conflicting_input\",\"msg\":\"filters is only for listing\"}\n"
	if out != wantConflict {
		t.Fatalf("case (4a) output = %q, want %q", out, wantConflict)
	}
	if meta == nil || meta.OK || meta.Code != "conflicting_input" || meta.Status != tools.StatusInvalidInput {
		t.Fatalf("case (4a) meta = %+v", meta)
	}

	// (4b) input_too_large with msg
	out, meta = callExecCatalogWithMeta(t, catalog, `{"code":"echo hi","input":{"a":"1234567890"}}`, execCtx)
	wantTooLarge := "{\"error\":\"input_too_large\",\"msg\":\"input is 19 bytes, over the limit of 10\"}\n"
	if out != wantTooLarge {
		t.Fatalf("case (4b) output = %q, want %q", out, wantTooLarge)
	}
	if meta == nil || meta.OK || meta.Code != "input_too_large" || meta.Status != tools.StatusInvalidInput {
		t.Fatalf("case (4b) meta = %+v", meta)
	}
}

func TestExecResultV2List(t *testing.T) {
	root, settings := execHelpersFixture(t, map[string]string{
		"bash/alpha.sh": "#!/bin/sh\n# Alpha helper\necho alpha\n",
		"bash/beta.sh":  "#!/bin/sh\n# Beta helper\necho beta\n",
	})
	settings.Child = bashTestSettings(t, root)
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (5a) Full listing under v2: libraryListingResult v2 shape
	catalog := newExecV2Catalog(t, settings, nil)
	out, meta := callExecCatalogWithMeta(t, catalog, `{}`, execCtx)
	wantFull := "{}\n" + strings.Join(execListLegend, "\n") + "\nbash:\n  alpha.sh — Alpha helper\n  beta.sh — Beta helper"
	if out != wantFull {
		t.Fatalf("case (5a) output = %q, want %q", out, wantFull)
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("case (5a) meta = %+v", meta)
	}

	// (5b) Truncated listing under v2: {"cut":true,"shown":"1 of 2"}
	settings.ListMaxResults = 1
	truncCatalog := newExecV2Catalog(t, settings, nil)
	out, meta = callExecCatalogWithMeta(t, truncCatalog, `{}`, execCtx)
	wantTrunc := "{\"cut\":true,\"shown\":\"1 of 2\"}\n" + strings.Join(execListLegend, "\n") + "\nbash:\n  alpha.sh — Alpha helper"
	if out != wantTrunc {
		t.Fatalf("case (5b) output = %q, want %q", out, wantTrunc)
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("case (5b) meta = %+v", meta)
	}
}

func TestExecResultV2AsyncRunningDoneAndPanic(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	host := newTestAsyncHost(t)
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	bashLang := settings.Langs["bash"]
	bashLang.LangMismatchExitCodes = []int{2}
	settings.Langs = map[string]sessionfs.NativeExecLang{"bash": bashLang}
	settings.LangNames = []string{"bash"}
	settings.Child.TimeoutMs = 10_000
	settings.Child.MaxTimeoutMs = 20_000
	v2Catalog := newExecV2Catalog(t, settings, host)

	execTool, err := NewExecTool(settings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	v1Catalog, err := tools.NewCatalog([]tools.Tool{execTool})
	if err != nil {
		t.Fatal(err)
	}
	v1Catalog = v1Catalog.WithResultFormat(tools.ResultFormatV1)

	// (6) Async still running under v2 and v1
	runningExecCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-run"}
	out, meta := callExecCatalogWithMeta(t, v2Catalog, `{"code":"sleep 30","block_ms":0}`, runningExecCtx)
	runningPattern := regexp.MustCompile(`^\{"run":"(exec_[0-9a-f]{8})"\}\n`)
	matches := runningPattern.FindStringSubmatch(out)
	if matches == nil {
		t.Fatalf("case (6) v2 output = %q, want match %s", out, runningPattern)
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.State != "running" {
		t.Fatalf("case (6) v2 meta = %+v", meta)
	}
	idV2 := matches[1]
	_ = host.Manager().CancelOwner("s-run", "test_cleanup")
	waitForState(t, host, "s-run", idV2, asyncmgr.StateStopped)

	v1Out, v1Meta := callExecCatalogWithMeta(t, v1Catalog, `{"code":"sleep 30","block_ms":0}`, runningExecCtx)
	if execField(v1Out, "state") != "running" || !strings.Contains(v1Out, "is still running") {
		t.Fatalf("case (6) v1 output = %q", v1Out)
	}
	if v1Meta == nil || !v1Meta.OK || v1Meta.Status != tools.StatusOK || v1Meta.State != "running" {
		t.Fatalf("case (6) v1 meta = %+v", v1Meta)
	}
	idV1 := execRunIDOf(t, v1Out)
	_ = host.Manager().CancelOwner("s-run", "test_cleanup")
	waitForState(t, host, "s-run", idV1, asyncmgr.StateStopped)

	// (7) Async done within the block under v2 (stored file holds v2) and v1 (stored file holds v1)
	doneV2Ctx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-done-v2"}
	out, meta = callExecCatalogWithMeta(t, v2Catalog, `{"code":"echo done-async","block_ms":5000}`, doneV2Ctx)
	if out != "{}\ndone-async\n" {
		t.Fatalf("case (7) v2 output = %q, want %q", out, "{}\ndone-async\n")
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.ExitCode == nil || *meta.ExitCode != 0 || meta.State != "done" {
		t.Fatalf("case (7) v2 meta = %+v", meta)
	}
	listed, err := host.Manager().List(asyncmgr.ListQuery{Owner: "s-done-v2", State: "all", Limit: 10})
	if err != nil || len(listed.Items) != 1 {
		t.Fatalf("case (7) v2 list = %+v, %v", listed, err)
	}
	entryV2, err := host.Manager().Status("s-done-v2", listed.Items[0].ID)
	if err != nil || entryV2.Ref == "" {
		t.Fatalf("case (7) v2 status = %+v, %v", entryV2, err)
	}
	v2Stored, err := os.ReadFile(entryV2.Ref)
	if err != nil || string(v2Stored) != "{}\ndone-async\n" {
		t.Fatalf("case (7) v2 stored file = %q, %v", v2Stored, err)
	}

	doneV1Ctx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-done-v1"}
	v1DoneOut, _ := callExecCatalogWithMeta(t, v1Catalog, `{"code":"echo done-async","block_ms":5000}`, doneV1Ctx)
	if execContent(v1DoneOut) != "done-async\n" {
		t.Fatalf("case (7) v1 output = %q", v1DoneOut)
	}
	listedV1, err := host.Manager().List(asyncmgr.ListQuery{Owner: "s-done-v1", State: "all", Limit: 10})
	if err != nil || len(listedV1.Items) != 1 {
		t.Fatalf("case (7) v1 list = %+v, %v", listedV1, err)
	}
	entryV1, err := host.Manager().Status("s-done-v1", listedV1.Items[0].ID)
	if err != nil || entryV1.Ref == "" {
		t.Fatalf("case (7) v1 status = %+v, %v", entryV1, err)
	}
	v1Stored, err := os.ReadFile(entryV1.Ref)
	if err != nil || !strings.Contains(string(v1Stored), `"status":"ok"`) || execContent(string(v1Stored)) != "done-async\n" {
		t.Fatalf("case (7) v1 stored file = %q, %v", v1Stored, err)
	}

	// (8) startShellAsync panic path under v2
	validator, err := tools.CompileSchema(json.RawMessage(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	panicTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "native:panic_shell",
			Source:      "native",
			Name:        "panic_shell",
			Description: "test panic",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		},
		Validator: validator,
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			block := int64(5000)
			return startShellAsync(ctx, host, execAsync, time.Hour, execution, "panic", &block, func(context.Context) shellRunResult {
				panic("boom")
			})
		},
	}
	panicCat, err := tools.NewCatalog([]tools.Tool{panicTool})
	if err != nil {
		t.Fatal(err)
	}
	panicCat = panicCat.WithResultFormat(tools.ResultFormatV2)
	panicCall, _ := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "panic-call",
		"name":      "panic_shell",
		"arguments": "{}",
	})
	panicRaw, panicMeta, err := panicCat.ExecuteFunctionCallWithMeta(context.Background(), panicCall, tools.ExecutionContext{SessionKey: "s-panic"})
	if err != nil {
		t.Fatal(err)
	}
	var panicItem struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(panicRaw, &panicItem); err != nil {
		t.Fatal(err)
	}
	wantPanic := "{\"error\":\"internal_error\",\"retry\":true}\n"
	if panicItem.Output != wantPanic {
		t.Fatalf("case (8) output = %q, want %q", panicItem.Output, wantPanic)
	}
	if panicMeta == nil || panicMeta.OK || panicMeta.Code != "internal_error" || panicMeta.Status != tools.StatusError {
		t.Fatalf("case (8) meta = %+v", panicMeta)
	}
}

func TestToolSmithAsyncV1KeepsInformationLines(t *testing.T) {
	// (9) An async tool_smith run under v1 still carries its information lines (E-D59).
	f := newToolSmithAsyncFixture(t, `echo ok > "$EXEC_RESULT"`).v1()
	out := f.run(t, "s1", `{"code":"return 1;","filters":["x"],"block_ms":5000}`)
	if !strings.Contains(out, `"status":"ok"`) || !strings.Contains(out, "ignored: filters") || execContent(out) != "[result]\nok" {
		t.Fatalf("case (9) output lacks information lines or content:\n%s", out)
	}
	listed, err := f.host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all", Limit: 10})
	if err != nil || len(listed.Items) != 1 {
		t.Fatalf("case (9) list = %+v, %v", listed, err)
	}
	entry, err := f.host.Manager().Status("s1", listed.Items[0].ID)
	if err != nil || entry.Ref == "" {
		t.Fatalf("case (9) status = %+v, %v", entry, err)
	}
	stored, err := os.ReadFile(filepath.Clean(entry.Ref))
	if err != nil || !strings.Contains(string(stored), "ignored: filters") || execContent(string(stored)) != "[result]\nok" {
		t.Fatalf("case (9) stored file = %q, %v", stored, err)
	}
}

func newExecResultCatalogs(t *testing.T, settings sessionfs.NativeExecSettings, host *AsyncHost) (v1 *tools.Catalog, v2 *tools.Catalog) {
	t.Helper()
	tool, err := NewExecTool(settings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	base, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	// Both are bound explicitly, so neither follows the package default.
	v1 = base.WithResultFormat(tools.ResultFormatV1)
	v2 = base.WithResultFormat(tools.ResultFormatV2)
	return v1, v2
}

func TestExecResultV1AndV2WrongLangHintSpillCutAndPathRefusal(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (10) Wrong-lang "hint" gated by lang_mismatch_exit_codes
	hintSettings := execTestSettings()
	hintSettings.Child = bashTestSettings(t, root)
	bashLang := hintSettings.Langs["bash"]
	bashLang.LangMismatchExitCodes = []int{2}
	shLang := hintSettings.Langs["sh"]
	shLang.LangMismatchExitCodes = []int{2}
	hintSettings.Langs = map[string]sessionfs.NativeExecLang{"bash": bashLang, "sh": shLang}
	hintSettings.LangNames = []string{"bash", "sh"}
	v1Hint, v2Hint := newExecResultCatalogs(t, hintSettings, nil)

	// Default lang omitted + matching exit code 2 -> v2 "hint", v1 "suggestion"
	outV1, _ := callExecCatalogWithMeta(t, v1Hint, `{"code":"exit 2"}`, execCtx)
	wantAdvice := "ran as lang=bash, the default when lang is omitted; if the code is for another interpreter, pass lang (available: bash, sh)"
	if execField(outV1, "error_code") != "nonzero_exit" || execField(outV1, "suggestion") != wantAdvice {
		t.Fatalf("case (10a) v1 output = %s", outV1)
	}
	outV2, metaV2 := callExecCatalogWithMeta(t, v2Hint, `{"code":"exit 2"}`, execCtx)
	wantHintV2 := `{"exit":2,"hint":"` + wantAdvice + `"}` + "\n"
	if outV2 != wantHintV2 || strings.Contains(outV2, "suggestion") {
		t.Fatalf("case (10a) v2 output = %q, want %q", outV2, wantHintV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "nonzero_exit" || metaV2.ExitCode == nil || *metaV2.ExitCode != 2 {
		t.Fatalf("case (10a) v2 meta = %+v", metaV2)
	}

	// Explicit non-default lang -> no hint in v2, no suggestion in v1
	outV1, _ = callExecCatalogWithMeta(t, v1Hint, `{"lang":"sh","code":"exit 2"}`, execCtx)
	if execField(outV1, "suggestion") != "" {
		t.Fatalf("case (10b) explicit lang v1 carried suggestion: %s", outV1)
	}
	outV2, _ = callExecCatalogWithMeta(t, v2Hint, `{"lang":"sh","code":"exit 2"}`, execCtx)
	if outV2 != `{"exit":2}`+"\n" {
		t.Fatalf("case (10b) explicit lang v2 = %q, want {\"exit\":2}\n", outV2)
	}

	// Default lang omitted + non-matching exit code 3 -> no hint in v2, no suggestion in v1
	outV1, _ = callExecCatalogWithMeta(t, v1Hint, `{"code":"exit 3"}`, execCtx)
	if execField(outV1, "suggestion") != "" {
		t.Fatalf("case (10c) non-matching exit v1 carried suggestion: %s", outV1)
	}
	outV2, _ = callExecCatalogWithMeta(t, v2Hint, `{"code":"exit 3"}`, execCtx)
	if outV2 != `{"exit":3}`+"\n" {
		t.Fatalf("case (10c) non-matching exit v2 = %q, want {\"exit\":3}\n", outV2)
	}

	// (11) Spill cut (v2 {"cut":{"omitted":N,"full":"..."}}, v1 keeps omitted_bytes/stdout_full)
	spillSettings := execTestSettings()
	spillSettings.Child = bashTestSettings(t, root)
	spillSettings.Child.Stdout = sessionfs.NativeBashStreamBudget{HeadBytes: 8, TailBytes: 8}
	spillSettings.Child.Spill = sessionfs.NativeBashSpillSettings{
		Enabled: true, Keep: "truncated_only", CapBytes: 4096, StorageDir: filepath.Join(root, ".bash-output"),
	}
	spillSettings.Langs = map[string]sessionfs.NativeExecLang{"bash": bashLang}
	spillSettings.LangNames = []string{"bash"}
	v1Spill, v2Spill := newExecResultCatalogs(t, spillSettings, nil)

	spillArgs := `{"lang":"bash","code":"printf 'abcdefghijklmnopqrstuvwxyz0123456789'"}`
	outV1, _ = callExecCatalogWithMeta(t, v1Spill, spillArgs, execCtx)
	if execField(outV1, "omitted_bytes") != "20" || !strings.HasPrefix(execField(outV1, "stdout_full"), ".bash-output/") {
		t.Fatalf("case (11) v1 output = %s", outV1)
	}
	outV2, _ = callExecCatalogWithMeta(t, v2Spill, spillArgs, execCtx)
	spillPattern := regexp.MustCompile(`^\{"cut":\{"omitted":20,"full":"\.bash-output/[^"]+"\}\}
`)
	if !spillPattern.MatchString(outV2) || !strings.Contains(outV2, "abcdefgh") || !strings.Contains(outV2, "23456789") {
		t.Fatalf("case (11) v2 output = %q", outV2)
	}

	// (12) H11 cwd: "../outside" -> v1 path_outside_workspace, v2 {"error":"path_outside_workspace","path":"../outside"}

	outsideArgs := `{"lang":"bash","code":"echo x","cwd":"../outside"}`
	outV1, metaV1 := callExecCatalogWithMeta(t, v1Hint, outsideArgs, execCtx)
	if !strings.Contains(outV1, `"status":"forbidden"`) || execField(outV1, "error_code") != "path_outside_workspace" || execField(outV1, "path") != "../outside" {
		t.Fatalf("case (12) v1 output = %s", outV1)
	}
	if metaV1 == nil || metaV1.OK || metaV1.Code != "path_outside_workspace" || metaV1.Status != tools.StatusForbidden {
		t.Fatalf("case (12) v1 meta = %+v", metaV1)
	}
	outV2, metaV2 = callExecCatalogWithMeta(t, v2Hint, outsideArgs, execCtx)
	wantOutsideV2 := `{"error":"path_outside_workspace","path":"../outside"}` + "\n"
	if outV2 != wantOutsideV2 {
		t.Fatalf("case (12) v2 output = %q, want %q", outV2, wantOutsideV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "path_outside_workspace" || metaV2.Status != tools.StatusForbidden {
		t.Fatalf("case (12) v2 meta = %+v", metaV2)
	}
}
