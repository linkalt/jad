package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

type lazyResultFixture struct {
	catalog *tools.Catalog
}

// newLazyResultFixture holds load_tool and four lazy tools: alpha and beta answer with a Result,
// pic with a content array, boom panics. A tool hidden from the catalog is in the set only.
func newLazyResultFixture(t *testing.T) lazyResultFixture {
	t.Helper()
	schema := mustSchema(t, `{"type":"object"}`)
	definition := func(name string) tools.Definition {
		return tools.Definition{ID: "extension." + name, Source: "extension", Name: name, Description: name + " tool.", InputSchema: json.RawMessage(`{"type":"object"}`)}
	}
	textTool := func(name string) tools.Tool {
		return tools.Tool{Definition: definition(name), Validator: schema, ReadOnly: true,
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{Body: name + " body", Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
			}}
	}
	failing := tools.Tool{Definition: definition("fail"), Validator: schema, ReadOnly: true,
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Fail("nope", "it failed"), nil
		}}
	pic := tools.Tool{Definition: definition("pic"), Validator: schema, ReadOnly: true,
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.RawMessage(`[{"type":"input_text","text":"caption"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]`), nil
		}}
	boom := tools.Tool{Definition: definition("boom"), Validator: schema, ReadOnly: true,
		Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
			panic("private details")
		}}
	hidden := tools.Tool{Definition: definition("hidden"), Validator: schema, ReadOnly: true,
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Result{Body: "hidden body"}, nil
		}}
	lazy := []tools.Tool{textTool("alpha"), textTool("beta"), failing, pic, boom, textTool("gamma"), hidden}
	set := tools.NewLazySet([]string{"alpha", "beta", "fail", "pic", "boom", "gamma", "hidden"}, 256, nil)
	set.Bind(lazy)
	loadTool, err := NewLoadToolTool(set, 5)
	if err != nil {
		t.Fatal(err)
	}
	if loadTool.Execute != nil || loadTool.ExecuteResult != nil || loadTool.ExecuteOutput == nil {
		t.Fatal("load_tool must stay on ExecuteOutput")
	}
	catalog, err := tools.NewCatalog(append([]tools.Tool{loadTool}, lazy[:6]...))
	if err != nil {
		t.Fatal(err)
	}
	return lazyResultFixture{catalog: catalog}
}

func (f lazyResultFixture) call(t *testing.T, ctx context.Context, format tools.ResultFormat, arguments string) (json.RawMessage, tools.ToolMeta) {
	t.Helper()
	raw, meta, err := f.catalog.WithResultFormat(format).ExecuteFunctionCallWithMeta(ctx,
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"load_tool","arguments":`+quoteJSON(arguments)+`}`),
		tools.ExecutionContext{CallID: "call_1"})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	if meta == nil {
		t.Fatal("no ToolMeta")
	}
	return item.Output, *meta
}

func (f lazyResultFixture) text(t *testing.T, format tools.ResultFormat, arguments string) (string, tools.ToolMeta) {
	t.Helper()
	output, meta := f.call(t, context.Background(), format, arguments)
	var text string
	if err := json.Unmarshal(output, &text); err != nil {
		t.Fatalf("output is not text: %s", output)
	}
	return text, meta
}

func TestLoadToolListAndDescribeV1AndV2(t *testing.T) {
	f := newLazyResultFixture(t)
	v1, meta := f.text(t, tools.ResultFormatV1, `{}`)
	wantAll(t, v1, "alpha — alpha tool.", loadToolUsage)
	if !meta.OK || meta.V != 1 {
		t.Errorf("v1 list meta = %+v", meta)
	}
	v2, meta := f.text(t, tools.ResultFormatV2, `{}`)
	if !strings.HasPrefix(v2, "{}\nalpha — ") || strings.Contains(v2, loadToolUsage) || strings.HasSuffix(v2, "\n\n") {
		t.Errorf("v2 list = %q", v2)
	}
	if !meta.OK || meta.V != 1 || meta.Status != tools.StatusOK {
		t.Errorf("v2 list meta = %+v", meta)
	}

	v1, _ = f.text(t, tools.ResultFormatV1, `{"names":["alpha","nope"]}`)
	wantAll(t, v1, "name: alpha\nid: extension.alpha", "nope: not a lazy tool of this profile", loadToolUsage)
	v2, meta = f.text(t, tools.ResultFormatV2, `{"names":["alpha","nope"]}`)
	if !strings.HasPrefix(v2, "{}\nname: alpha\nid: extension.alpha") || strings.Contains(v2, loadToolUsage) || !strings.HasSuffix(v2, "nope: not a lazy tool of this profile. Call load_tool with no arguments to list them.") {
		t.Errorf("v2 describe = %q", v2)
	}
	if !meta.OK {
		t.Errorf("v2 describe meta = %+v", meta)
	}
}

func TestLoadToolSingleRunPassesThroughV1AndV2(t *testing.T) {
	f := newLazyResultFixture(t)
	v1, meta := f.text(t, tools.ResultFormatV1, `{"run":"alpha"}`)
	wantAll(t, v1, "alpha body")
	if !meta.OK {
		t.Errorf("meta = %+v", meta)
	}
	v2, meta := f.text(t, tools.ResultFormatV2, `{"run":"alpha"}`)
	if v2 != "{}\nalpha body" || !meta.OK {
		t.Errorf("v2 run = %q %+v", v2, meta)
	}
	v2, meta = f.text(t, tools.ResultFormatV2, `{"run":"fail"}`)
	if v2 != "{\"error\":\"nope\",\"msg\":\"it failed\"}\n" || meta.OK || meta.Code != "nope" {
		t.Errorf("v2 failing run = %q %+v", v2, meta)
	}
	output, meta := f.call(t, context.Background(), tools.ResultFormatV2, `{"run":"pic"}`)
	if !strings.HasPrefix(string(output), `[{"type":"input_text","text":"caption"}`) || !meta.OK {
		t.Errorf("v2 multimodal run = %s %+v", output, meta)
	}
}

func TestLoadToolBatchV1AndV2(t *testing.T) {
	f := newLazyResultFixture(t)
	arguments := `{"runs":[{"run":"alpha"},{"run":"beta"}]}`
	v1, meta := f.text(t, tools.ResultFormatV1, arguments)
	wantAll(t, v1, "--- run 1 of 2: alpha ---", "--- run 2 of 2: beta ---", "alpha body", "beta body")
	if !meta.OK {
		t.Errorf("v1 batch meta = %+v", meta)
	}
	v2, meta := f.text(t, tools.ResultFormatV2, arguments)
	if v2 != "{}\n== 1 alpha\n{}\nalpha body\n\n== 2 beta\n{}\nbeta body" || !meta.OK {
		t.Errorf("v2 batch = %q %+v", v2, meta)
	}

	// A failing item makes the aggregate fail with its code.
	v2, meta = f.text(t, tools.ResultFormatV2, `{"runs":[{"run":"alpha"},{"run":"fail"}]}`)
	if !strings.Contains(v2, "== 2 fail\n{\"error\":\"nope\"") || meta.OK || meta.Code != "nope" {
		t.Errorf("v2 batch with a failure = %q %+v", v2, meta)
	}

	// Text and a content array: heading parts precede each item's parts.
	mixed := `{"runs":[{"run":"alpha"},{"run":"pic"}]}`
	output, _ := f.call(t, context.Background(), tools.ResultFormatV1, mixed)
	if !strings.HasPrefix(string(output), `[{"type":"input_text","text":"--- run 1 of 2: alpha ---"}`) || !strings.Contains(string(output), `"text":"--- run 2 of 2: pic ---"`) {
		t.Errorf("v1 mixed batch = %s", output)
	}
	output, _ = f.call(t, context.Background(), tools.ResultFormatV2, mixed)
	if !strings.HasPrefix(string(output), `[{"type":"input_text","text":"== 1 alpha"},{"type":"input_text","text":"{}\nalpha body"}`) ||
		!strings.Contains(string(output), `{"type":"input_text","text":"== 2 pic"},{"type":"input_text","text":"caption"}`) {
		t.Errorf("v2 mixed batch = %s", output)
	}

	// A panicking item and a stopped run are error items, not a failed call.
	v2, meta = f.text(t, tools.ResultFormatV2, `{"runs":[{"run":"boom"},{"run":"alpha"}]}`)
	if !strings.Contains(v2, "== 1 boom\n{\"error\":\"tool_execution_failed\"") && !strings.Contains(v2, "== 1 boom\n{\"error\":\"internal") {
		t.Errorf("v2 panicking item = %q", v2)
	}
	if meta.OK {
		t.Errorf("v2 panicking batch meta = %+v", meta)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	output, meta = f.call(t, stopped, tools.ResultFormatV2, arguments)
	if meta.OK && !strings.Contains(string(output), "not_run") {
		t.Errorf("stopped batch = %s %+v", output, meta)
	}
}

func TestLoadToolLocalErrorsV1AndV2(t *testing.T) {
	f := newLazyResultFixture(t)
	for name, test := range map[string]struct {
		arguments string
		code      string
		v2        string
	}{
		"combined":       {`{"run":"alpha","names":["beta"]}`, "invalid_input", "{\"error\":\"invalid_input\",\"msg\":\"names and run cannot be combined: describe with names, then run with run\"}\n"},
		"pattern":        {`{"run":"*"}`, "invalid_input", ""},
		"unknown":        {`{"run":"zzz"}`, "unknown_lazy_tool", "{\"error\":\"unknown_lazy_tool\"}\n"},
		"not in catalog": {`{"run":"hidden"}`, "unknown_tool", "{\"error\":\"unknown_tool\"}\n"},
		"names too big":  {`{"names":["*"]}`, "batch_too_large", "{\"error\":\"batch_too_large\",\"msg\":\"matched 6, limit 5\"}\n"},
		"runs too big":   {`{"runs":[{"run":"alpha"},{"run":"alpha"},{"run":"alpha"},{"run":"alpha"},{"run":"alpha"},{"run":"alpha"}]}`, "batch_too_large", "{\"error\":\"batch_too_large\",\"msg\":\"requested 6, limit 5\"}\n"},
	} {
		v1, meta := f.text(t, tools.ResultFormatV1, test.arguments)
		wantAll(t, v1, "error_code: "+test.code)
		if meta.OK || meta.Code != test.code {
			t.Errorf("%s: v1 meta = %+v", name, meta)
		}
		v2, meta := f.text(t, tools.ResultFormatV2, test.arguments)
		if (test.v2 != "" && v2 != test.v2) || !strings.Contains(v2, `"error":"`+test.code+`"`) {
			t.Errorf("%s: v2 = %q", name, v2)
		}
		if meta.OK || meta.Code != test.code {
			t.Errorf("%s: v2 meta = %+v", name, meta)
		}
	}

	// A batch item refused before it starts keeps its refusal under the heading.
	v2, meta := f.text(t, tools.ResultFormatV2, `{"runs":[{"run":"alpha"},{"run":"zzz"}]}`)
	if v2 != "{}\n== 1 alpha\n{}\nalpha body\n\n== 2 zzz\n{\"error\":\"unknown_lazy_tool\"}\n" || meta.OK || meta.Code != "unknown_lazy_tool" {
		t.Errorf("v2 batch refusal = %q %+v", v2, meta)
	}
}
