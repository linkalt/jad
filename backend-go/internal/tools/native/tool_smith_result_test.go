package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callToolSmithCatalogWithMeta(t *testing.T, catalog *tools.Catalog, arguments string, execution tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "smith-call",
		"name":      "tool_smith",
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

func newToolSmithResultCatalogs(t *testing.T, settings sessionfs.NativeToolSmithSettings, nested *ToolSmithNested, host *AsyncHost) (v1 *tools.Catalog, v2 *tools.Catalog) {
	t.Helper()
	tool, err := NewToolSmithTool(settings, "", nested, host)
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

func TestToolSmithResultV1AndV2SyncSuccessAndNonZeroExit(t *testing.T) {
	root := t.TempDir()
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (1) Sync script exit 0 ($EXEC_RESULT)
	v1OK, v2OK := newToolSmithResultCatalogs(t, fakeToolSmithSettings(t, root, `echo hello-smith > "$EXEC_RESULT"`), nil, nil)
	outV1, metaV1 := callToolSmithCatalogWithMeta(t, v1OK, `{"code":"return 1;"}`, execCtx)
	if !strings.Contains(outV1, `"status":"ok"`) || execContent(outV1) != "[result]\nhello-smith" {
		t.Fatalf("case (1) v1 output = %s", outV1)
	}
	if metaV1 == nil || !metaV1.OK || metaV1.Status != tools.StatusOK || metaV1.ExitCode == nil || *metaV1.ExitCode != 0 || metaV1.State != "done" {
		t.Fatalf("case (1) v1 meta = %+v", metaV1)
	}

	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2OK, `{"code":"return 1;"}`, execCtx)
	if outV2 != "{}\n[result]\nhello-smith" {
		t.Fatalf("case (1) v2 output = %q, want %q", outV2, "{}\n[result]\nhello-smith")
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK || metaV2.ExitCode == nil || *metaV2.ExitCode != 0 || metaV2.State != "done" {
		t.Fatalf("case (1) v2 meta = %+v", metaV2)
	}

	// (2) Sync script nonzero exit + stderr
	v1Fail, v2Fail := newToolSmithResultCatalogs(t, fakeToolSmithSettings(t, root, `echo out-line; echo err-line >&2; exit 3`), nil, nil)
	outV1, metaV1 = callToolSmithCatalogWithMeta(t, v1Fail, `{"code":"return 1;"}`, execCtx)
	if !strings.Contains(outV1, `"status":"error"`) || execField(outV1, "error_code") != "nonzero_exit" || execField(outV1, "exit_code") != "3" || !strings.Contains(execContent(outV1), "out-line") || !strings.Contains(execContent(outV1), "err-line") {
		t.Fatalf("case (2) v1 output = %s", outV1)
	}
	if metaV1 == nil || metaV1.OK || metaV1.Code != "nonzero_exit" || metaV1.ExitCode == nil || *metaV1.ExitCode != 3 || metaV1.State != "done" {
		t.Fatalf("case (2) v1 meta = %+v", metaV1)
	}

	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Fail, `{"code":"return 1;"}`, execCtx)
	wantV2Fail := `{"exit":3}` + "\nout-line\n[stderr]\nerr-line\n"
	if outV2 != wantV2Fail {
		t.Fatalf("case (2) v2 output = %q, want %q", outV2, wantV2Fail)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "nonzero_exit" || metaV2.ExitCode == nil || *metaV2.ExitCode != 3 || metaV2.State != "done" {
		t.Fatalf("case (2) v2 meta = %+v", metaV2)
	}
}

func TestToolSmithResultV1AndV2BridgeNotesAndIgnoredFilters(t *testing.T) {
	shortTempDir(t)
	root := t.TempDir()
	echo := bridgeTestTool(t, "read", true, func(arguments map[string]any) string { return arguments["path"].(string) })
	settings := bridgeSettings(t, root, "read")
	nested := bridgeNested(echo)
	v1Cat, v2Cat := newToolSmithResultCatalogs(t, settings, nested, nil)
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	args := `{"code":"const r = await tools.read({ path: 'alpha' }); return r.content;","filters":["read*"]}`
	outV1, metaV1 := callToolSmithCatalogWithMeta(t, v1Cat, args, execCtx)
	if !strings.Contains(outV1, `"status":"ok"`) || execContent(outV1) != "[result]\nalpha" {
		t.Fatalf("case (3) v1 output = %s", outV1)
	}
	infoIdx := strings.Index(outV1, "--- INFORMATION ---\n")
	contentIdx := strings.Index(outV1, "--- CONTENT ")
	if infoIdx < 0 || contentIdx < 0 {
		t.Fatalf("case (3) v1 missing INFORMATION or CONTENT:\n%s", outV1)
	}
	infoBlock := outV1[infoIdx:contentIdx]
	for _, wantKey := range []string{"nested_calls: 1", "nested_tools: read=1", "nested_writes: 0", "nested_bytes_returned: ", "nested_duration_ms: ", "ignored: filters"} {
		if !strings.Contains(infoBlock, wantKey) {
			t.Fatalf("case (3) v1 INFORMATION block missing %q:\n%s", wantKey, infoBlock)
		}
	}
	if metaV1 == nil || !metaV1.OK || metaV1.Status != tools.StatusOK {
		t.Fatalf("case (3) v1 meta = %+v", metaV1)
	}

	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Cat, args, execCtx)
	if strings.Contains(outV2, "--- INFORMATION ---") {
		t.Fatalf("case (3) v2 leaked --- INFORMATION ---:\n%s", outV2)
	}
	pattern := regexp.MustCompile(`^\{"ignored":\["filters"\]\}
\[result\]
alpha

nested_calls: 1
nested_tools: read=1
nested_writes: 0
nested_bytes_returned: \d+
nested_duration_ms: \d+$`)
	if !pattern.MatchString(outV2) {
		t.Fatalf("case (3) v2 output = %q, want match %s", outV2, pattern)
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK {
		t.Fatalf("case (3) v2 meta = %+v", metaV2)
	}
}

func TestToolSmithResultV1AndV2List(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/alpha.ts", listTestFunction("alpha", "Alpha helper"))
	listTestWrite(t, root, "fn/beta.ts", listTestFunction("beta", "Beta helper"))
	settings := listTestSettings("fn")
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (4a) Full listing
	v1Cat, v2Cat := newToolSmithResultCatalogs(t, settings, nil, nil)
	outV1, metaV1 := callToolSmithCatalogWithMeta(t, v1Cat, `{}`, execCtx)
	wantBody := toolSmithListLegend + "\nfn.alpha(input: {a: string})   alpha.ts — Alpha helper\nfn.beta(input: {a: string})   beta.ts — Beta helper"
	if !strings.Contains(outV1, `"status":"ok"`) || execContent(outV1) != wantBody {
		t.Fatalf("case (4a) v1 output = %s", outV1)
	}
	if metaV1 == nil || !metaV1.OK || metaV1.Status != tools.StatusOK {
		t.Fatalf("case (4a) v1 meta = %+v", metaV1)
	}

	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Cat, `{}`, execCtx)
	if outV2 != "{}\n"+wantBody {
		t.Fatalf("case (4a) v2 output = %q, want %q", outV2, "{}\n"+wantBody)
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK {
		t.Fatalf("case (4a) v2 meta = %+v", metaV2)
	}

	// (4b) Truncated listing
	settings.ListMaxResults = 1
	v1Trunc, v2Trunc := newToolSmithResultCatalogs(t, settings, nil, nil)
	outV1, _ = callToolSmithCatalogWithMeta(t, v1Trunc, `{}`, execCtx)
	if execField(outV1, "truncated") != "true" || execField(outV1, "shown") != "1 of 2" || execField(outV1, "suggestion") == "" {
		t.Fatalf("case (4b) v1 output = %s", outV1)
	}
	outV2, _ = callToolSmithCatalogWithMeta(t, v2Trunc, `{}`, execCtx)
	wantTruncV2 := `{"cut":true,"shown":"1 of 2"}` + "\n" + toolSmithListLegend + "\nfn.alpha(input: {a: string})   alpha.ts — Alpha helper"
	if outV2 != wantTruncV2 {
		t.Fatalf("case (4b) v2 output = %q, want %q", outV2, wantTruncV2)
	}

	// (4c) list_failed omits functions_dir/system_error in v2 while preserving them in v1
	failSettings := listTestSettings("../outside")
	v1Fail, v2Fail := newToolSmithResultCatalogs(t, failSettings, nil, nil)
	outV1, metaV1 = callToolSmithCatalogWithMeta(t, v1Fail, `{}`, execCtx)
	if execField(outV1, "error_code") != "list_failed" || execField(outV1, "functions_dir") != "../outside" || execField(outV1, "system_error") == "" {
		t.Fatalf("case (4c) v1 output = %s", outV1)
	}
	if metaV1 == nil || metaV1.OK || metaV1.Code != "list_failed" {
		t.Fatalf("case (4c) v1 meta = %+v", metaV1)
	}
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Fail, `{}`, execCtx)
	if outV2 != `{"error":"list_failed"}`+"\n" {
		t.Fatalf("case (4c) v2 output = %q", outV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "list_failed" {
		t.Fatalf("case (4c) v2 meta = %+v", metaV2)
	}
}

func TestToolSmithResultV1AndV2ValidationRefusals(t *testing.T) {
	root := t.TempDir()
	settings := toolSmithTestSettings0(t, root)
	settings.CodeMaxBytes = 12
	settings.FunctionsDir = "fn"
	v1Cat, v2Cat := newToolSmithResultCatalogs(t, settings, nil, nil)
	tool, err := NewToolSmithTool(settings, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	execCtx := tools.ExecutionContext{CallID: "smith-call", WorkspaceRoot: root, SessionDir: root}

	// (5a) Empty code through Catalog
	outV1, metaV1 := callToolSmithCatalogWithMeta(t, v1Cat, `{"code":"   "}`, execCtx)
	if execField(outV1, "error_code") != "invalid_input" || !strings.Contains(outV1, "suggestion:") {
		t.Fatalf("case (5a) v1 output = %s", outV1)
	}
	if metaV1 == nil || metaV1.OK || metaV1.Code != "invalid_input" || metaV1.Status != tools.StatusInvalidInput {
		t.Fatalf("case (5a) v1 meta = %+v", metaV1)
	}
	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Cat, `{"code":"   "}`, execCtx)
	if outV2 != `{"error":"invalid_input","msg":"code is empty"}`+"\n" || strings.Contains(outV2, "suggestion") {
		t.Fatalf("case (5a) v2 output = %q", outV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "invalid_input" || metaV2.Status != tools.StatusInvalidInput {
		t.Fatalf("case (5a) v2 meta = %+v", metaV2)
	}

	// (5b) Too-large code+input through Catalog
	outV1, _ = callToolSmithCatalogWithMeta(t, v1Cat, `{"code":"return 1;","input":{"a":"1234567890"}}`, execCtx)
	if execField(outV1, "error_code") != "invalid_input" || !strings.Contains(outV1, "suggestion:") || !strings.Contains(outV1, "over the limit of 12") {
		t.Fatalf("case (5b) v1 output = %s", outV1)
	}
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Cat, `{"code":"return 1;","input":{"a":"1234567890"}}`, execCtx)
	wantTooLarge := `{"error":"invalid_input","msg":"code and input are 27 bytes, over the limit of 12"}` + "\n"
	if outV2 != wantTooLarge || strings.Contains(outV2, "suggestion") {
		t.Fatalf("case (5b) v2 output = %q, want %q", outV2, wantTooLarge)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "invalid_input" || metaV2.Status != tools.StatusInvalidInput {
		t.Fatalf("case (5b) v2 meta = %+v", metaV2)
	}

	// (5c) Non-object input and (5d) non-string filters via ExecuteResult rendered under v1 and v2
	for _, tc := range []struct {
		name string
		args map[string]any
		msg  string
	}{
		{name: "non_object_input", args: map[string]any{"code": "return 1;", "input": "bad"}, msg: "input must be an object"},
		{name: "non_string_filters", args: map[string]any{"filters": []any{"a", 123}}, msg: "filters must be strings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tool.ExecuteResult(context.Background(), tc.args, execCtx)
			if err != nil {
				t.Fatal(err)
			}
			gotV1, err := tools.Render(tools.ResultFormatV1, "smith-call", res)
			if err != nil {
				t.Fatal(err)
			}
			if execField(gotV1, "error_code") != "invalid_input" || !strings.Contains(gotV1, tc.msg) {
				t.Fatalf("v1 = %s", gotV1)
			}
			gotV2, err := tools.Render(tools.ResultFormatV2, "smith-call", res)
			if err != nil {
				t.Fatal(err)
			}
			wantV2 := `{"error":"invalid_input","msg":"` + tc.msg + `"}` + "\n"
			if gotV2 != wantV2 {
				t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
			}
		})
	}
}

func TestToolSmithResultV1AndV2AsyncRunningAndDone(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()

	// (6a) Still running (block_ms: 0)
	hostRun := newTestAsyncHost(t)
	settingsRun := fakeToolSmithSettings(t, root, `sleep 30`)
	settingsRun.Child.TimeoutMs = 10_000
	settingsRun.Child.MaxTimeoutMs = 20_000
	v1Run, v2Run := newToolSmithResultCatalogs(t, settingsRun, nil, hostRun)
	runCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-ts-run"}

	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Run, `{"code":"return 1;","block_ms":0}`, runCtx)
	runningPattern := regexp.MustCompile(`^\{"run":"(smith_[0-9a-f]{8})"\}
`)
	matches := runningPattern.FindStringSubmatch(outV2)
	if matches == nil {
		t.Fatalf("case (6a) v2 output = %q, want match %s", outV2, runningPattern)
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK || metaV2.State != "running" {
		t.Fatalf("case (6a) v2 meta = %+v", metaV2)
	}
	_ = hostRun.Manager().CancelOwner("s-ts-run", "test_cleanup")
	waitForState(t, hostRun, "s-ts-run", matches[1], asyncmgr.StateStopped)

	outV1, metaV1 := callToolSmithCatalogWithMeta(t, v1Run, `{"code":"return 1;","block_ms":0}`, runCtx)
	if execField(outV1, "state") != "running" || !strings.Contains(outV1, "is still running") {
		t.Fatalf("case (6a) v1 output = %s", outV1)
	}
	if metaV1 == nil || !metaV1.OK || metaV1.Status != tools.StatusOK || metaV1.State != "running" {
		t.Fatalf("case (6a) v1 meta = %+v", metaV1)
	}
	_ = hostRun.Manager().CancelOwner("s-ts-run", "test_cleanup")
	waitForState(t, hostRun, "s-ts-run", smithRunIDOf(t, outV1), asyncmgr.StateStopped)

	// (6b) Done within block under both v2 and v1 (stored result files hold respective format with Notes/INFORMATION)
	hostDone := newTestAsyncHost(t)
	settingsDone := fakeToolSmithSettings(t, root, `echo ok > "$EXEC_RESULT"`)
	v1Done, v2Done := newToolSmithResultCatalogs(t, settingsDone, nil, hostDone)

	doneV2Ctx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-ts-done-v2"}
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Done, `{"code":"return 1;","filters":["x"],"block_ms":5000}`, doneV2Ctx)
	wantDoneV2 := "{\"ignored\":[\"filters\"]}\n[result]\nok"
	if outV2 != wantDoneV2 {
		t.Fatalf("case (6b) v2 output = %q, want %q", outV2, wantDoneV2)
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK || metaV2.ExitCode == nil || *metaV2.ExitCode != 0 || metaV2.State != "done" {
		t.Fatalf("case (6b) v2 meta = %+v", metaV2)
	}
	listedV2, err := hostDone.Manager().List(asyncmgr.ListQuery{Owner: "s-ts-done-v2", State: "all", Limit: 10})
	if err != nil || len(listedV2.Items) != 1 {
		t.Fatalf("case (6b) v2 list = %+v, %v", listedV2, err)
	}
	entryV2, err := hostDone.Manager().Status("s-ts-done-v2", listedV2.Items[0].ID)
	if err != nil || entryV2.Ref == "" {
		t.Fatalf("case (6b) v2 status = %+v, %v", entryV2, err)
	}
	storedV2, err := os.ReadFile(filepath.Clean(entryV2.Ref))
	if err != nil || string(storedV2) != wantDoneV2 {
		t.Fatalf("case (6b) v2 stored file = %q, want %q, err=%v", storedV2, wantDoneV2, err)
	}

	doneV1Ctx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root, SessionKey: "s-ts-done-v1"}
	outV1, _ = callToolSmithCatalogWithMeta(t, v1Done, `{"code":"return 1;","filters":["x"],"block_ms":5000}`, doneV1Ctx)
	if !strings.Contains(outV1, `"status":"ok"`) || !strings.Contains(outV1, "--- INFORMATION ---\n") || !strings.Contains(outV1, "ignored: filters") || execContent(outV1) != "[result]\nok" {
		t.Fatalf("case (6b) v1 output = %s", outV1)
	}
	listedV1, err := hostDone.Manager().List(asyncmgr.ListQuery{Owner: "s-ts-done-v1", State: "all", Limit: 10})
	if err != nil || len(listedV1.Items) != 1 {
		t.Fatalf("case (6b) v1 list = %+v, %v", listedV1, err)
	}
	entryV1, err := hostDone.Manager().Status("s-ts-done-v1", listedV1.Items[0].ID)
	if err != nil || entryV1.Ref == "" {
		t.Fatalf("case (6b) v1 status = %+v, %v", entryV1, err)
	}
	storedV1, err := os.ReadFile(filepath.Clean(entryV1.Ref))
	if err != nil || !strings.Contains(string(storedV1), "--- INFORMATION ---\n") || !strings.Contains(string(storedV1), "ignored: filters") || execContent(string(storedV1)) != "[result]\nok" {
		t.Fatalf("case (6b) v1 stored file = %q, %v", storedV1, err)
	}
}
