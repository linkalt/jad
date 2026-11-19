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

func newToolSmithV2Catalog(t *testing.T, settings sessionfs.NativeToolSmithSettings, nested *ToolSmithNested, host *AsyncHost) *tools.Catalog {
	t.Helper()
	tool, err := NewToolSmithTool(settings, "", nested, host)
	if err != nil {
		t.Fatal(err)
	}
	base, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	return base.WithResultFormat(tools.ResultFormatV2)
}

func TestToolSmithResultV2SyncSuccessAndNonZeroExit(t *testing.T) {
	root := t.TempDir()
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (1) Sync script exit 0 ($EXEC_RESULT)
	v2OK := newToolSmithV2Catalog(t, fakeToolSmithSettings(t, root, `echo hello-smith > "$EXEC_RESULT"`), nil, nil)
	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2OK, `{"code":"return 1;"}`, execCtx)
	if outV2 != "{}\n[result]\nhello-smith" {
		t.Fatalf("case (1) v2 output = %q, want %q", outV2, "{}\n[result]\nhello-smith")
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK || metaV2.ExitCode == nil || *metaV2.ExitCode != 0 || metaV2.State != "done" {
		t.Fatalf("case (1) v2 meta = %+v", metaV2)
	}

	// (2) Sync script nonzero exit + stderr
	v2Fail := newToolSmithV2Catalog(t, fakeToolSmithSettings(t, root, `echo out-line; echo err-line >&2; exit 3`), nil, nil)
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Fail, `{"code":"return 1;"}`, execCtx)
	wantV2Fail := `{"exit":3}` + "\nout-line\n[stderr]\nerr-line\n"
	if outV2 != wantV2Fail {
		t.Fatalf("case (2) v2 output = %q, want %q", outV2, wantV2Fail)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "nonzero_exit" || metaV2.ExitCode == nil || *metaV2.ExitCode != 3 || metaV2.State != "done" {
		t.Fatalf("case (2) v2 meta = %+v", metaV2)
	}
}

func TestToolSmithResultV2BridgeNotesAndIgnoredFilters(t *testing.T) {
	shortTempDir(t)
	root := t.TempDir()
	echo := bridgeTestTool(t, "read", true, func(arguments map[string]any) string { return arguments["path"].(string) })
	settings := bridgeSettings(t, root, "read")
	nested := bridgeNested(echo)
	v2Cat := newToolSmithV2Catalog(t, settings, nested, nil)
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	args := `{"code":"const r = await tools.read({ path: 'alpha' }); return r.content;","filters":["read*"]}`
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

func TestToolSmithResultV2List(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/alpha.ts", listTestFunction("alpha", "Alpha helper"))
	listTestWrite(t, root, "fn/beta.ts", listTestFunction("beta", "Beta helper"))
	settings := listTestSettings("fn")
	execCtx := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}

	// (4a) Full listing
	v2Cat := newToolSmithV2Catalog(t, settings, nil, nil)
	wantBody := toolSmithListLegend + "\nfn.alpha(input: {a: string})   alpha.ts — Alpha helper\nfn.beta(input: {a: string})   beta.ts — Beta helper"
	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Cat, `{}`, execCtx)
	if outV2 != "{}\n"+wantBody {
		t.Fatalf("case (4a) v2 output = %q, want %q", outV2, "{}\n"+wantBody)
	}
	if metaV2 == nil || !metaV2.OK || metaV2.Status != tools.StatusOK {
		t.Fatalf("case (4a) v2 meta = %+v", metaV2)
	}

	// (4b) Truncated listing
	settings.ListMaxResults = 1
	v2Trunc := newToolSmithV2Catalog(t, settings, nil, nil)
	outV2, _ = callToolSmithCatalogWithMeta(t, v2Trunc, `{}`, execCtx)
	wantTruncV2 := `{"cut":true,"shown":"1 of 2"}` + "\n" + toolSmithListLegend + "\nfn.alpha(input: {a: string})   alpha.ts — Alpha helper"
	if outV2 != wantTruncV2 {
		t.Fatalf("case (4b) v2 output = %q, want %q", outV2, wantTruncV2)
	}

	// (4c) list_failed omits functions_dir/system_error in v2
	failSettings := listTestSettings("../outside")
	v2Fail := newToolSmithV2Catalog(t, failSettings, nil, nil)
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Fail, `{}`, execCtx)
	if outV2 != `{"error":"list_failed"}`+"\n" {
		t.Fatalf("case (4c) v2 output = %q", outV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "list_failed" {
		t.Fatalf("case (4c) v2 meta = %+v", metaV2)
	}
}

func TestToolSmithResultV2ValidationRefusals(t *testing.T) {
	root := t.TempDir()
	settings := toolSmithTestSettings0(t, root)
	settings.CodeMaxBytes = 12
	settings.FunctionsDir = "fn"
	v2Cat := newToolSmithV2Catalog(t, settings, nil, nil)
	tool, err := NewToolSmithTool(settings, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	execCtx := tools.ExecutionContext{CallID: "smith-call", WorkspaceRoot: root, SessionDir: root}

	// (5a) Empty code through Catalog
	outV2, metaV2 := callToolSmithCatalogWithMeta(t, v2Cat, `{"code":"   "}`, execCtx)
	if outV2 != `{"error":"invalid_input","msg":"code is empty"}`+"\n" || strings.Contains(outV2, "suggestion") {
		t.Fatalf("case (5a) v2 output = %q", outV2)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "invalid_input" || metaV2.Status != tools.StatusInvalidInput {
		t.Fatalf("case (5a) v2 meta = %+v", metaV2)
	}

	// (5b) Too-large code+input through Catalog
	outV2, metaV2 = callToolSmithCatalogWithMeta(t, v2Cat, `{"code":"return 1;","input":{"a":"1234567890"}}`, execCtx)
	wantTooLarge := `{"error":"invalid_input","msg":"code and input are 27 bytes, over the limit of 12"}` + "\n"
	if outV2 != wantTooLarge || strings.Contains(outV2, "suggestion") {
		t.Fatalf("case (5b) v2 output = %q, want %q", outV2, wantTooLarge)
	}
	if metaV2 == nil || metaV2.OK || metaV2.Code != "invalid_input" || metaV2.Status != tools.StatusInvalidInput {
		t.Fatalf("case (5b) v2 meta = %+v", metaV2)
	}

	// (5c) Non-object input and (5d) non-string filters via ExecuteResult rendered under v2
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

func TestToolSmithResultV2AsyncRunningAndDone(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()

	// (6a) Still running (block_ms: 0)
	hostRun := newTestAsyncHost(t)
	settingsRun := fakeToolSmithSettings(t, root, `sleep 30`)
	settingsRun.Child.TimeoutMs = 10_000
	settingsRun.Child.MaxTimeoutMs = 20_000
	v2Run := newToolSmithV2Catalog(t, settingsRun, nil, hostRun)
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

	// (6b) Done within block under v2 (stored result file holds v2 format with head & Notes)
	hostDone := newTestAsyncHost(t)
	settingsDone := fakeToolSmithSettings(t, root, `echo ok > "$EXEC_RESULT"`)
	v2Done := newToolSmithV2Catalog(t, settingsDone, nil, hostDone)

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
}
