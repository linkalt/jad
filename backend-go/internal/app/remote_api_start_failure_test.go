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
		meta        *tools.ToolMeta
		wantErr     error
		wantRefusal string
		wantMsgSub  string
	}{
		{
			name:    "meta_wins_over_head",
			output:  wrap(`{"error":"x"}`),
			meta:    &tools.ToolMeta{V: 1, OK: false, Code: "subagent_busy"},
			wantErr: remoteapi.ErrBusy,
		},
		{
			name:    "meta_unknown_agent",
			output:  wrap(`{"error":"x"}`),
			meta:    &tools.ToolMeta{V: 1, OK: false, Code: "unknown_agent"},
			wantErr: remoteapi.ErrUnknownTarget,
		},
		{
			name:    "nil_meta_head_subagent_busy",
			output:  wrap(`{"error":"subagent_busy","msg":"m"}`),
			wantErr: remoteapi.ErrBusy,
		},
		{
			name:    "nil_meta_head_unknown_agent",
			output:  wrap(`{"error":"unknown_agent"}` + "\n"),
			wantErr: remoteapi.ErrUnknownTarget,
		},
		{
			name:       "nil_meta_v1_error_code_text_is_not_read",
			output:     wrap("something\nerror_code: unknown_agent"),
			wantMsgSub: "did not start a run",
		},
		{
			name:       "ok_meta_plain_text",
			output:     wrap("plain text"),
			meta:       &tools.ToolMeta{V: 1, OK: true},
			wantMsgSub: "did not start a run",
		},
		{
			name:        "other_code_refusal",
			output:      wrap(`{"error":"ignored"}`),
			meta:        &tools.ToolMeta{V: 1, OK: false, Code: "x"},
			wantRefusal: "x",
		},
		{
			name:        "nil_meta_other_head_code_refusal",
			output:      wrap(`{"error":"x"}`),
			wantRefusal: "x",
		},
		{
			name:       "nil_output_nil_meta",
			output:     nil,
			wantMsgSub: "did not start a run",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := subagentStartFailure(tc.output, tc.meta)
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
