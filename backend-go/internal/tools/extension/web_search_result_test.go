package extension

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// executeResultV1 runs a tool's structured executor and renders it as v1 text.
func executeResultV1(tool tools.Tool, ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (string, error) {
	result, err := tool.ExecuteResult(ctx, arguments, execution)
	if err != nil {
		return "", err
	}
	return tools.Render(tools.ResultFormatV1, execution.CallID, result)
}

// callExtensionTool runs one call through a catalog in the given result format and returns
// the model-visible output and the per-call metadata.
func callExtensionTool(t *testing.T, tool tools.Tool, format tools.ResultFormat, arguments string) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(format)
	call, err := json.Marshal(map[string]any{"type": "function_call", "call_id": "call_1", "name": tool.Definition.Name, "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{CallID: "call_1"})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output, meta
}

func webSearchToolFor(t *testing.T, settings sessionfs.ExtensionWebSearchSettings, key string, client *http.Client) tools.Tool {
	t.Helper()
	tool, err := newWebSearchTool(settings, func(string) string { return key }, client)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func TestWebSearchIsOnExecuteResultOnly(t *testing.T) {
	tool := webSearchToolFor(t, webSearchSettings("brave", "http://x"), "k", &http.Client{})
	if tool.Execute != nil || tool.ExecuteResult == nil || tool.ExecuteOutput != nil {
		t.Fatalf("executors: Execute %v ExecuteResult %v ExecuteOutput %v", tool.Execute != nil, tool.ExecuteResult != nil, tool.ExecuteOutput != nil)
	}
}

func TestWebSearchSuccessV1AndV2(t *testing.T) {
	server, _ := searchServer(t, http.StatusOK, braveAnswer)
	tool := webSearchToolFor(t, webSearchSettings("brave", server.URL), "k", server.Client())
	v1, meta := callExtensionTool(t, tool, tools.ResultFormatV1, `{"query":"go context"}`)
	for _, want := range []string{"provider: brave", "results: 2", `2 results for \"go context\"`, "CONTENT"} {
		if !strings.Contains(v1, want) {
			t.Fatalf("v1 lacks %q:\n%s", want, v1)
		}
	}
	if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("meta %+v", meta)
	}
	v2, meta := callExtensionTool(t, tool, tools.ResultFormatV2, `{"query":"go context"}`)
	if !strings.HasPrefix(v2, "{}\n1. ") || strings.Contains(v2, "provider") || strings.Contains(v2, "results for") {
		t.Fatalf("v2:\n%s", v2)
	}
	if meta == nil || !meta.OK {
		t.Fatalf("meta %+v", meta)
	}
}

func TestWebSearchEmptyResultsV1AndV2(t *testing.T) {
	server, _ := searchServer(t, http.StatusOK, `{"web":{"results":[]}}`)
	tool := webSearchToolFor(t, webSearchSettings("brave", server.URL), "k", server.Client())
	v1, _ := callExtensionTool(t, tool, tools.ResultFormatV1, `{"query":"nothing"}`)
	if !strings.Contains(v1, "results: 0") || !strings.Contains(v1, "No results.") {
		t.Fatalf("v1:\n%s", v1)
	}
	v2, meta := callExtensionTool(t, tool, tools.ResultFormatV2, `{"query":"nothing"}`)
	if v2 != "{}\nNo results." || meta == nil || !meta.OK {
		t.Fatalf("v2 %q meta %+v", v2, meta)
	}
}

func TestWebSearchErrorsV2(t *testing.T) {
	status := func(code int, body string) tools.Tool {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return webSearchToolFor(t, webSearchSettings("brave", server.URL), "k", server.Client())
	}
	longQuery := strings.Repeat("a", 101)
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 64)))
	}))
	t.Cleanup(large.Close)
	smallSettings := webSearchSettings("brave", large.URL)
	smallSettings.MaxResponseBytes = 16
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedClient, closedURL := closed.Client(), closed.URL
	closed.Close()
	noKeySettings := webSearchSettings("brave", "http://x")

	cases := []struct {
		name      string
		tool      tools.Tool
		arguments string
		code      string
		v2        string
	}{
		{"blank", webSearchToolFor(t, webSearchSettings("brave", "http://x"), "k", &http.Client{}), `{"query":"  "}`, "invalid_input", "{\"error\":\"invalid_input\",\"msg\":\"query must not be blank\"}\n"},
		{"too long drops the config key", webSearchToolFor(t, webSearchSettings("brave", "http://x"), "k", &http.Client{}), `{"query":"` + longQuery + `"}`, "invalid_input", "{\"error\":\"invalid_input\",\"msg\":\"query is longer than 100 characters\"}\n"},
		{"key missing names the variable only", webSearchToolFor(t, noKeySettings, "", &http.Client{}), `{"query":"q"}`, "api_key_missing", "{\"error\":\"api_key_missing\",\"msg\":\"Environment variable SEARCH_KEY is not set\"}\n"},
		{"429 retries", status(429, "slow down"), `{"query":"q"}`, "search_failed", "{\"error\":\"search_failed\",\"msg\":\"HTTP 429: slow down\",\"retry\":true}\n"},
		{"500 retries", status(500, ""), `{"query":"q"}`, "search_failed", "{\"error\":\"search_failed\",\"msg\":\"HTTP 500\",\"retry\":true}\n"},
		{"400 does not retry", status(400, "bad\n  query"), `{"query":"q"}`, "search_failed", "{\"error\":\"search_failed\",\"msg\":\"HTTP 400: bad query\"}\n"},
		{"garbled body does not retry", status(200, "not json"), `{"query":"q"}`, "search_failed", ""},
		{"too large reports max_bytes", webSearchToolFor(t, smallSettings, "k", large.Client()), `{"query":"q"}`, "response_too_large", "{\"error\":\"response_too_large\",\"max_bytes\":16}\n"},
		{"network failure retries", webSearchToolFor(t, webSearchSettings("brave", closedURL), "k", closedClient), `{"query":"q"}`, "search_failed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v1, meta := callExtensionTool(t, tc.tool, tools.ResultFormatV1, tc.arguments)
			if !strings.Contains(v1, "error_code: "+tc.code) {
				t.Fatalf("v1:\n%s", v1)
			}
			if tc.code == "api_key_missing" && !strings.Contains(v1, "(tools.extension.web_search.api_key_env)") {
				t.Fatalf("v1 lost the config key:\n%s", v1)
			}
			v2, v2meta := callExtensionTool(t, tc.tool, tools.ResultFormatV2, tc.arguments)
			if strings.Contains(v2, "tools.extension.web_search.") {
				t.Fatalf("v2 leaks a config key:\n%s", v2)
			}
			if tc.v2 != "" && v2 != tc.v2 {
				t.Fatalf("v2 %q, want %q", v2, tc.v2)
			}
			if tc.name == "garbled body does not retry" && (strings.Contains(v2, `"retry"`) || !strings.Contains(v2, "could not be read")) {
				t.Fatalf("v2:\n%s", v2)
			}
			if tc.name == "network failure retries" && !strings.Contains(v2, `"retry":true`) {
				t.Fatalf("v2:\n%s", v2)
			}
			if meta == nil || meta.OK || meta.Code != tc.code || v2meta == nil || v2meta.OK || v2meta.Code != tc.code {
				t.Fatalf("meta %+v / %+v", meta, v2meta)
			}
		})
	}
}

func TestWebSearchTimeoutAndCancelV2(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	settings := webSearchSettings("brave", server.URL)
	settings.TimeoutMS = 50
	tool := webSearchToolFor(t, settings, "k", server.Client())
	v1, _ := callExtensionTool(t, tool, tools.ResultFormatV1, `{"query":"q"}`)
	if !strings.Contains(v1, "error_code: search_timeout") || !strings.Contains(v1, "(tools.extension.web_search.timeout_ms)") {
		t.Fatalf("v1:\n%s", v1)
	}
	v2, meta := callExtensionTool(t, tool, tools.ResultFormatV2, `{"query":"q"}`)
	if v2 != "{\"error\":\"search_timeout\",\"msg\":\"The search did not answer within 50 ms\",\"retry\":true}\n" || meta == nil || meta.Code != "search_timeout" {
		t.Fatalf("v2 %q meta %+v", v2, meta)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	settings.TimeoutMS = 5000
	result, err := webSearchToolFor(t, settings, "k", server.Client()).ExecuteResult(ctx, map[string]any{"query": "q"}, tools.ExecutionContext{})
	if err != nil || result.Error != "search_cancelled" || result.Retry || result.Msg != "" {
		t.Fatalf("cancel %+v err %v", result, err)
	}
	if text, _ := tools.Render(tools.ResultFormatV2, "c", result); text != "{\"error\":\"search_cancelled\"}\n" {
		t.Fatalf("v2 %q", text)
	}
}
