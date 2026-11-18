package native

import "testing"

func TestTranscriptResultStatus(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "v1_ok", text: `{"id":"c","status":"ok","summary":"s"}`, want: "ok"},
		{name: "v1_not_found", text: `{"id":"c","status":"not_found","summary":"s"}`, want: "error"},
		{name: "v1_status_error_object_error", text: `{"status":"error","error":{"a":1}}`, want: "error"},
		{name: "v2_error", text: `{"error":"x"}`, want: "error"},
		{name: "v2_exit_nonzero", text: `{"exit":1}`, want: "error"},
		{name: "v2_signal", text: `{"signal":"SIGKILL"}`, want: "error"},
		{name: "v2_exit_zero", text: `{"exit":0}`, want: "ok"},
		{name: "v2_empty_head", text: `{}`, want: "ok"},
		{name: "plain_text", text: "plain text", want: "ok"},
		{name: "empty", text: "", want: "ok"},
		{name: "multiline_line2_error", text: "plain\n{\"error\":\"x\"}", want: "ok"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := transcriptResultStatus(tc.text); got != tc.want {
				t.Fatalf("transcriptResultStatus(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
