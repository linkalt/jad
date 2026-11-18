package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
)

func TestSubagentStartFailure(t *testing.T) {
	wrap := func(text string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{
			"type":    "function_call_output",
			"call_id": "c",
			"output":  text,
		})
		if err != nil {
			t.Fatalf("marshal output: %v", err)
		}
		return raw
	}

	tests := []struct {
		name        string
		output      json.RawMessage
		format      tools.ResultFormat
		meta        *tools.ToolMeta
		wantErr     error
		wantRefusal string
		wantMsgSub  string
	}{
		{
			name:    "v1_subagent_busy",
			output:  wrap("something\nerror_code: subagent_busy"),
			format:  tools.ResultFormatV1,
			wantErr: remoteapi.ErrBusy,
		},
		{
			name:    "v1_unknown_agent",
			output:  wrap("something\nerror_code: unknown_agent"),
			format:  tools.ResultFormatV1,
			wantErr: remoteapi.ErrUnknownTarget,
		},
		{
			name:       "v1_ignores_meta",
			output:     wrap("plain text without error_code"),
			format:     tools.ResultFormatV1,
			meta:       &tools.ToolMeta{V: 1, OK: false, Code: "subagent_busy"},
			wantMsgSub: "did not start a run",
		},
		{
			name:    "v2_meta_wins_over_head",
			output:  wrap(`{"error":"x"}`),
			format:  tools.ResultFormatV2,
			meta:    &tools.ToolMeta{V: 1, OK: false, Code: "subagent_busy"},
			wantErr: remoteapi.ErrBusy,
		},
		{
			name:    "v2_meta_unknown_agent",
			output:  wrap(`{"error":"x"}`),
			format:  tools.ResultFormatV2,
			meta:    &tools.ToolMeta{V: 1, OK: false, Code: "unknown_agent"},
			wantErr: remoteapi.ErrUnknownTarget,
		},
		{
			name:    "v2_nil_meta_head_subagent_busy",
			output:  wrap(`{"error":"subagent_busy","msg":"m"}`),
			format:  tools.ResultFormatV2,
			wantErr: remoteapi.ErrBusy,
		},
		{
			name:    "v2_nil_meta_v1_text_fallback",
			output:  wrap("something\nerror_code: unknown_agent"),
			format:  tools.ResultFormatV2,
			wantErr: remoteapi.ErrUnknownTarget,
		},
		{
			name:       "v2_ok_meta_plain_text",
			output:     wrap("plain text"),
			format:     tools.ResultFormatV2,
			meta:       &tools.ToolMeta{V: 1, OK: true},
			wantMsgSub: "did not start a run",
		},
		{
			name:        "v1_other_code_refusal",
			output:      wrap("error_code: x"),
			format:      tools.ResultFormatV1,
			wantRefusal: "x",
		},
		{
			name:        "v2_other_code_refusal",
			output:      wrap(`{"error":"ignored"}`),
			format:      tools.ResultFormatV2,
			meta:        &tools.ToolMeta{V: 1, OK: false, Code: "x"},
			wantRefusal: "x",
		},
		{
			name:       "v1_nil_output_nil_meta",
			output:     nil,
			format:     tools.ResultFormatV1,
			wantMsgSub: "did not start a run",
		},
		{
			name:       "v2_nil_output_nil_meta",
			output:     nil,
			format:     tools.ResultFormatV2,
			wantMsgSub: "did not start a run",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := subagentStartFailure(tc.output, tc.format, tc.meta)
			if err == nil {
				t.Fatalf("subagentStartFailure returned nil, want error")
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want errors.Is(..., %v)", err, tc.wantErr)
				}
				return
			}
			if tc.wantRefusal != "" {
				var refusal *remoteapi.Refusal
				if !errors.As(err, &refusal) {
					t.Fatalf("err = %T (%v), want *remoteapi.Refusal", err, err)
				}
				if refusal.Code != tc.wantRefusal {
					t.Fatalf("refusal.Code = %q, want %q", refusal.Code, tc.wantRefusal)
				}
				return
			}
			if tc.wantMsgSub != "" && !strings.Contains(err.Error(), tc.wantMsgSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSub)
			}
		})
	}
}
