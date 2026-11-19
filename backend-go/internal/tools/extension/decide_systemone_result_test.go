package extension

import (
	"context"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// resultTool builds the rig's tool on its own, so a test can run it in either result format.
func (r *decideSystemoneRig) resultTool(t *testing.T, key string) tools.Tool {
	t.Helper()
	tool, err := newDecideSystemoneTool(r.settings, func(string) string { return key }, r.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

const oneQuestion = `{"input":"x","questions":[{"name":"q","instructions":"?"}]}`

const usageReply = `{"model":"served-model","answers":{"q":{"type":"noul","noul":0.5}},"usage":{"input_tokens":7,"output_tokens":2}}`

func TestDecideSystemoneIsOnExecuteResultOnly(t *testing.T) {
	tool, err := NewDecideSystemoneTool(sessionfs.ExtensionDecideSystemoneSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if tool.Execute != nil || tool.ExecuteResult == nil || tool.ExecuteOutput != nil {
		t.Fatalf("executors: Execute %v ExecuteResult %v ExecuteOutput %v", tool.Execute != nil, tool.ExecuteResult != nil, tool.ExecuteOutput != nil)
	}
}

func TestDecideSystemoneSuccessV1AndV2(t *testing.T) {
	rig := newDecideSystemoneRig(t, 200, usageReply, nil)
	tool := rig.resultTool(t, "k")
	v1, meta := callExtensionTool(t, tool, tools.ResultFormatV1, oneQuestion)
	for _, want := range []string{"Answered 1 question", "model: served-model", "input_tokens: 7", "output_tokens: 2", "CONTENT"} {
		if !strings.Contains(v1, want) {
			t.Fatalf("v1 lacks %q:\n%s", want, v1)
		}
	}
	if meta == nil || !meta.OK {
		t.Fatalf("meta %+v", meta)
	}
	v2, meta := callExtensionTool(t, tool, tools.ResultFormatV2, oneQuestion)
	if !strings.HasPrefix(v2, "{}\n{\"answers\":") || strings.Contains(v2, "served-model") || strings.Contains(v2, "tokens") || strings.Contains(v2, "Answered") {
		t.Fatalf("v2:\n%s", v2)
	}
	if meta == nil || !meta.OK {
		t.Fatalf("meta %+v", meta)
	}
}

func TestDecideSystemoneLocalErrorsV1AndV2(t *testing.T) {
	cases := []struct {
		name, arguments, code, key string
		adjust                     func(*sessionfs.ExtensionDecideSystemoneSettings)
	}{
		{"blank text", `{"input":[" "],"questions":[{"instructions":"?"}]}`, "invalid_input", "k", nil},
		{"duplicate question", `{"input":"x","questions":[{"name":"a"},{"name":"a"}]}`, "invalid_question", "k", nil},
		{"too many questions", `{"input":"x","questions":[{"name":"a"},{"name":"b"}]}`, "too_many_questions", "k", func(s *sessionfs.ExtensionDecideSystemoneSettings) { s.MaxQuestions = 1 }},
		{"input too large", `{"input":"` + strings.Repeat("a", 200) + `","questions":[{"name":"a"}]}`, "input_too_large", "k", func(s *sessionfs.ExtensionDecideSystemoneSettings) { s.MaxInputBytes = 100 }},
		{"key missing", oneQuestion, "api_key_missing", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newDecideSystemoneRig(t, 200, usageReply, tc.adjust)
			tool := rig.resultTool(t, tc.key)
			v1, meta := callExtensionTool(t, tool, tools.ResultFormatV1, tc.arguments)
			if !strings.Contains(v1, "error_code: "+tc.code) {
				t.Fatalf("v1:\n%s", v1)
			}
			v2, v2meta := callExtensionTool(t, tool, tools.ResultFormatV2, tc.arguments)
			if !strings.HasPrefix(v2, `{"error":"`+tc.code+`","msg":"`) || strings.Contains(v2, `"retry"`) || strings.Contains(v2, "\n\n") {
				t.Fatalf("v2:\n%s", v2)
			}
			if meta == nil || meta.OK || meta.Code != tc.code || v2meta == nil || v2meta.OK || v2meta.Code != tc.code {
				t.Fatalf("meta %+v / %+v", meta, v2meta)
			}
			if len(rig.requests) != 0 {
				t.Fatalf("a refused call reached the provider: %d", len(rig.requests))
			}
		})
	}
}

func TestDecideSystemoneRequestErrorsV2(t *testing.T) {
	cases := []struct {
		name   string
		status int
		reply  string
		code   string
		msg    string // required in the v2 msg
		retry  bool
		stat   tools.Status
	}{
		{"unauthorized", 401, `{"error":"no"}`, "unauthorized", "HTTP 401", false, tools.StatusError},
		{"forbidden", 403, `{"error":"no"}`, "unauthorized", "HTTP 403", false, tools.StatusError},
		{"rate limited", 429, `{"error":"slow"}`, "rate_limited", "HTTP 429", true, tools.StatusError},
		{"rejected 400", 400, `{"error":"bad"}`, "request_rejected", "HTTP 400", false, tools.StatusInvalidInput},
		{"rejected 422", 422, `{"detail":"bad"}`, "request_rejected", "HTTP 422", false, tools.StatusInvalidInput},
		{"provider 500", 500, `{"error":"boom"}`, "provider_error", "HTTP 500", true, tools.StatusError},
		{"redirect", 307, ``, "provider_error", "HTTP 307", false, tools.StatusError},
		{"not json", 200, `not json`, "bad_response", "", false, tools.StatusError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newDecideSystemoneRig(t, tc.status, tc.reply, nil)
			tool := rig.resultTool(t, "k")
			v1, meta := callExtensionTool(t, tool, tools.ResultFormatV1, oneQuestion)
			if !strings.Contains(v1, "error_code: "+tc.code) {
				t.Fatalf("v1:\n%s", v1)
			}
			v2, v2meta := callExtensionTool(t, tool, tools.ResultFormatV2, oneQuestion)
			if !strings.HasPrefix(v2, `{"error":"`+tc.code+`"`) || strings.Contains(v2, `"retry":true`) != tc.retry || !strings.Contains(v2, tc.msg) || strings.Contains(v2, "reason") {
				t.Fatalf("v2:\n%s", v2)
			}
			if meta == nil || meta.OK || meta.Code != tc.code || meta.Status != tc.stat || v2meta == nil || v2meta.Code != tc.code {
				t.Fatalf("meta %+v / %+v", meta, v2meta)
			}
		})
	}
}

func TestDecideSystemoneOversizedResponseIsBadResponseV2(t *testing.T) {
	rig := newDecideSystemoneRig(t, 200, strings.Repeat("x", 300), func(s *sessionfs.ExtensionDecideSystemoneSettings) { s.MaxResponseBytes = 100 })
	v2, meta := callExtensionTool(t, rig.resultTool(t, "k"), tools.ResultFormatV2, oneQuestion)
	if !strings.HasPrefix(v2, `{"error":"bad_response","msg":"response is larger than 100 bytes"}`) || meta == nil || meta.Code != "bad_response" {
		t.Fatalf("v2 %q meta %+v", v2, meta)
	}
}

func TestDecideSystemoneTransportFailureRetriesAndHidesTheKeyV2(t *testing.T) {
	rig := newDecideSystemoneRig(t, 200, usageReply, nil)
	tool := rig.resultTool(t, "secret-key")
	rig.server.Close()
	v1, _ := callExtensionTool(t, tool, tools.ResultFormatV1, oneQuestion)
	if !strings.Contains(v1, "error_code: request_failed") {
		t.Fatalf("v1:\n%s", v1)
	}
	v2, meta := callExtensionTool(t, tool, tools.ResultFormatV2, oneQuestion)
	if !strings.HasPrefix(v2, `{"error":"request_failed","msg":"`) || !strings.Contains(v2, `"retry":true`) || strings.Contains(v2, "secret-key") || meta == nil || meta.Code != "request_failed" {
		t.Fatalf("v2 %q meta %+v", v2, meta)
	}
}

func TestDecideSystemoneTimeoutAndCancelV2(t *testing.T) {
	rig := newDecideSystemoneRig(t, 200, usageReply, nil)
	tool := rig.resultTool(t, "k")
	arguments := map[string]any{"input": "x", "questions": []any{map[string]any{"instructions": "?"}}}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := tool.ExecuteResult(ctx, arguments, tools.ExecutionContext{})
	if err != nil || result.Error != "cancelled" || result.Retry || result.Msg != "" {
		t.Fatalf("cancel %+v err %v", result, err)
	}
	if text, _ := tools.Render(tools.ResultFormatV2, "c", result); text != "{\"error\":\"cancelled\"}\n" {
		t.Fatalf("v2 %q", text)
	}

	ctx, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	result, err = tool.ExecuteResult(ctx, arguments, tools.ExecutionContext{})
	if err != nil || result.Error != "timeout" || !result.Retry || result.Msg != "" {
		t.Fatalf("timeout %+v err %v", result, err)
	}
	if text, _ := tools.Render(tools.ResultFormatV2, "c", result); text != "{\"error\":\"timeout\",\"retry\":true}\n" {
		t.Fatalf("v2 %q", text)
	}
}
