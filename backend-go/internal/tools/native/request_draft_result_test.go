package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callRequestDraftWithMeta(t *testing.T, catalog *tools.Catalog, format tools.ResultFormat, argsJSON string, execCtx tools.ExecutionContext) (string, tools.ToolMeta) {
	t.Helper()
	cat := catalog.WithResultFormat(format)
	execCtx.CallID = "call_1"
	execCtx.ToolName = "request_draft"
	raw, meta, err := cat.ExecuteFunctionCallWithMeta(
		context.Background(),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"request_draft","arguments":`+quoteJSON(argsJSON)+`}`),
		execCtx,
	)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatalf("unmarshal function_call_output: %v\n%s", err, raw)
	}
	if meta == nil {
		t.Fatal("expected non-nil ToolMeta")
	}
	return item.Output, *meta
}

func TestRequestDraftResultV1AndV2(t *testing.T) {
	policy := requestDraftTestSettings()
	tool, err := NewRequestDraftTool(policy)
	if err != nil {
		t.Fatal(err)
	}
	if tool.Execute != nil || tool.ExecuteResult == nil {
		t.Fatalf("request_draft must use ExecuteResult only: Execute=%v ExecuteResult=%v", tool.Execute != nil, tool.ExecuteResult != nil)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("accept", func(t *testing.T) {
		execCtx := tools.ExecutionContext{
			RequestInteraction: func(context.Context, tools.InteractionIdentity, tools.InteractionQuestion) (tools.InteractionAnswer, error) {
				return tools.InteractionAnswer{Decision: tools.InteractionAccept, Outcome: tools.InteractionAnswered, Source: tools.InteractionSourceUser}, nil
			},
		}
		v1, meta1 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV1, `{"draft":{"goal":"ship"}}`, execCtx)
		if !meta1.OK || meta1.Status != tools.StatusOK {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		wantV1 := "{\n  \"decision\": \"accept\",\n  \"status\": \"answered\"\n}"
		if v1 != wantV1 {
			t.Fatalf("v1 accept = %q, want %q", v1, wantV1)
		}

		v2, meta2 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV2, `{"draft":{"goal":"ship"}}`, execCtx)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		wantV2 := "{}\n{\"decision\":\"accept\",\"status\":\"answered\"}"
		if v2 != wantV2 {
			t.Fatalf("v2 accept = %q, want %q", v2, wantV2)
		}
	})

	t.Run("update_key_order_escaping_numbers_and_changed", func(t *testing.T) {
		argsJSON := `{"draft":{"2":"two","10":"ten","b":"old","x":"","n":1,"arr":["a"]}}`
		updated := json.RawMessage(`{"b":"new","10":"ten","2":"two","x":"\u0061","n":1e21,"arr":["a","b"]}`)
		execCtx := tools.ExecutionContext{
			RequestInteraction: func(context.Context, tools.InteractionIdentity, tools.InteractionQuestion) (tools.InteractionAnswer, error) {
				return tools.InteractionAnswer{
					Decision: tools.InteractionUpdate,
					Outcome:  tools.InteractionAnswered,
					Source:   tools.InteractionSourceUser,
					Draft:    updated,
				}, nil
			},
		}

		v1, meta1 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV1, argsJSON, execCtx)
		if !meta1.OK || meta1.Status != tools.StatusOK {
			t.Fatalf("v1 meta = %+v", meta1)
		}
		if !strings.Contains(v1, "{\n  \"decision\": \"update\",\n") || !strings.Contains(v1, "    \"2\": \"two\",\n    \"10\": \"ten\",\n") {
			t.Fatalf("v1 update = %s", v1)
		}

		v2, meta2 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV2, argsJSON, execCtx)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		wantV2 := "{}\n" + `{"decision":"update","status":"answered","draft":{"2":"two","10":"ten","b":"new","x":"a","n":1e+21,"arr":["a","b"]},"changed":["b","x","n","arr[1]"]}`
		if v2 != wantV2 {
			t.Fatalf("v2 update = %q\nwant      = %q", v2, wantV2)
		}
	})

	t.Run("decline_with_reason_is_ok_true", func(t *testing.T) {
		reason := "need different scope"
		execCtx := tools.ExecutionContext{
			RequestInteraction: func(context.Context, tools.InteractionIdentity, tools.InteractionQuestion) (tools.InteractionAnswer, error) {
				return tools.InteractionAnswer{
					Decision: tools.InteractionDecline,
					Outcome:  tools.InteractionAnswered,
					Source:   tools.InteractionSourceUser,
					Reason:   &reason,
				}, nil
			},
		}
		v1, meta1 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV1, `{"draft":{"goal":"ship"}}`, execCtx)
		if !meta1.OK || meta1.Status != tools.StatusOK {
			t.Fatalf("v1 decline meta = %+v", meta1)
		}
		wantV1 := "{\n  \"decision\": \"decline\",\n  \"status\": \"answered\",\n  \"reason\": \"need different scope\"\n}"
		if v1 != wantV1 {
			t.Fatalf("v1 decline = %q", v1)
		}

		v2, meta2 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV2, `{"draft":{"goal":"ship"}}`, execCtx)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 decline meta = %+v", meta2)
		}
		wantV2 := "{}\n" + `{"decision":"decline","status":"answered","reason":"need different scope"}`
		if v2 != wantV2 {
			t.Fatalf("v2 decline = %q, want %q", v2, wantV2)
		}
	})

	t.Run("headless_timeout_and_cancel", func(t *testing.T) {
		v1, meta1 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV1, `{"draft":{"goal":"ship"}}`, tools.ExecutionContext{})
		if !meta1.OK || !strings.Contains(v1, "  \"decision\": \"accept\"") {
			t.Fatalf("v1 headless timeout = %s (meta %+v)", v1, meta1)
		}
		v2, meta2 := callRequestDraftWithMeta(t, catalog, tools.ResultFormatV2, `{"draft":{"goal":"ship"}}`, tools.ExecutionContext{})
		if !meta2.OK || v2 != "{}\n{\"decision\":\"accept\",\"status\":\"answered\"}" {
			t.Fatalf("v2 headless timeout = %q (meta %+v)", v2, meta2)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resV1, err := tool.ExecuteResult(ctx, map[string]any{"draft": map[string]any{"goal": "ship"}}, tools.ExecutionContext{
			ResultFormat: tools.ResultFormatV1,
			RawArguments: json.RawMessage(`{"draft":{"goal":"ship"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		outV1, err := tools.Render(tools.ResultFormatV1, "call_1", resV1)
		if err != nil || !resV1.Meta.OK || !strings.Contains(outV1, "  \"status\": \"cancelled\"") {
			t.Fatalf("v1 cancel = %s (meta %+v, err %v)", outV1, resV1.Meta, err)
		}

		resV2, err := tool.ExecuteResult(ctx, map[string]any{"draft": map[string]any{"goal": "ship"}}, tools.ExecutionContext{
			ResultFormat: tools.ResultFormatV2,
			RawArguments: json.RawMessage(`{"draft":{"goal":"ship"}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		outV2, err := tools.Render(tools.ResultFormatV2, "call_1", resV2)
		if err != nil || !resV2.Meta.OK || resV2.Meta.Status != tools.StatusOK {
			t.Fatalf("v2 cancel meta = %+v (err %v)", resV2.Meta, err)
		}
		wantCancelV2 := "{}\n" + `{"decision":"decline","status":"cancelled","reason":"The run was stopped before the draft was answered."}`
		if outV2 != wantCancelV2 {
			t.Fatalf("v2 cancel = %q, want %q", outV2, wantCancelV2)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		// invalid_draft (direct tool call since schema validates object type at catalog layer)
		resInv1, err := tool.ExecuteResult(context.Background(), map[string]any{"draft": nil}, tools.ExecutionContext{ResultFormat: tools.ResultFormatV1})
		if err != nil {
			t.Fatal(err)
		}
		outInv1, err := tools.Render(tools.ResultFormatV1, "call_1", resInv1)
		if err != nil || resInv1.Meta.OK || resInv1.Meta.Code != "invalid_draft" || resInv1.Meta.Status != tools.StatusInvalidInput {
			t.Fatalf("v1 invalid_draft = %s (meta %+v, err %v)", outInv1, resInv1.Meta, err)
		}
		if outInv1 != "{\n  \"error\": \"invalid_draft\",\n  \"message\": \"draft must be a JSON object.\"\n}" {
			t.Fatalf("v1 invalid_draft = %q", outInv1)
		}
		resInv2, err := tool.ExecuteResult(context.Background(), map[string]any{"draft": nil}, tools.ExecutionContext{ResultFormat: tools.ResultFormatV2})
		if err != nil {
			t.Fatal(err)
		}
		outInv2, err := tools.Render(tools.ResultFormatV2, "call_1", resInv2)
		if err != nil || resInv2.Meta.OK || resInv2.Meta.Code != "invalid_draft" || resInv2.Meta.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 invalid_draft = %s (meta %+v, err %v)", outInv2, resInv2.Meta, err)
		}
		if outInv2 != `{"error":"invalid_draft","msg":"draft must be a JSON object."}`+"\n" {
			t.Fatalf("v2 invalid_draft = %q", outInv2)
		}

		// draft_too_large, draft_too_deep, title_too_long via Catalog.ExecuteFunctionCallWithMeta
		smallPolicy := sessionfs.NativeRequestDraftSettings{
			TimeoutMS: 5_000, HeadlessAutoAcceptTimeoutMS: 1, MaxTimeoutMS: 10_000, ExtendMS: 2_000,
			MaxDraftBytes: 20, MaxDraftDepth: 2, MaxTitleChars: 5,
		}
		smallTool, err := NewRequestDraftTool(smallPolicy)
		if err != nil {
			t.Fatal(err)
		}
		smallCat, err := tools.NewCatalog([]tools.Tool{smallTool})
		if err != nil {
			t.Fatal(err)
		}

		// draft_too_large
		bigArgs := `{"draft":{"goal":"this draft is way too large"}}`
		v1Large, meta1 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV1, bigArgs, tools.ExecutionContext{})
		if meta1.OK || meta1.Code != "draft_too_large" || meta1.Status != tools.StatusInvalidInput || !strings.Contains(v1Large, "  \"max_draft_bytes\": 20") {
			t.Fatalf("v1 draft_too_large = %s (meta %+v)", v1Large, meta1)
		}
		v2Large, meta2 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV2, bigArgs, tools.ExecutionContext{})
		if meta2.OK || meta2.Code != "draft_too_large" || meta2.Status != tools.StatusInvalidInput || !strings.HasPrefix(v2Large, `{"error":"draft_too_large","msg":`) || !strings.Contains(v2Large, `"max_draft_bytes":20`) {
			t.Fatalf("v2 draft_too_large = %s (meta %+v)", v2Large, meta2)
		}

		// draft_too_deep
		deepArgs := `{"draft":{"a":{"b":{"c":1}}}}`
		v1Deep, meta1 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV1, deepArgs, tools.ExecutionContext{})
		if meta1.OK || meta1.Code != "draft_too_deep" || meta1.Status != tools.StatusInvalidInput || !strings.Contains(v1Deep, "  \"max_draft_depth\": 2") {
			t.Fatalf("v1 draft_too_deep = %s (meta %+v)", v1Deep, meta1)
		}
		v2Deep, meta2 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV2, deepArgs, tools.ExecutionContext{})
		if meta2.OK || meta2.Code != "draft_too_deep" || meta2.Status != tools.StatusInvalidInput || !strings.HasPrefix(v2Deep, `{"error":"draft_too_deep","msg":`) || !strings.Contains(v2Deep, `"max_draft_depth":2`) {
			t.Fatalf("v2 draft_too_deep = %s (meta %+v)", v2Deep, meta2)
		}

		// title_too_long
		titleArgs := `{"title":"123456","draft":{"a":1}}`
		v1Title, meta1 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV1, titleArgs, tools.ExecutionContext{})
		if meta1.OK || meta1.Code != "title_too_long" || meta1.Status != tools.StatusInvalidInput || !strings.Contains(v1Title, "  \"max_title_chars\": 5") {
			t.Fatalf("v1 title_too_long = %s (meta %+v)", v1Title, meta1)
		}
		v2Title, meta2 := callRequestDraftWithMeta(t, smallCat, tools.ResultFormatV2, titleArgs, tools.ExecutionContext{})
		if meta2.OK || meta2.Code != "title_too_long" || meta2.Status != tools.StatusInvalidInput || !strings.HasPrefix(v2Title, `{"error":"title_too_long","msg":`) || !strings.Contains(v2Title, `"max_title_chars":5`) {
			t.Fatalf("v2 title_too_long = %s (meta %+v)", v2Title, meta2)
		}
	})
}
