package session

import (
	"bytes"
	"encoding/json"
	"testing"
)

// responseTokensAndCalls decodes the committed event once (audit R2 / p2b2 PH2). It must
// answer exactly what responseTokens and responseFunctionCalls answer, malformed events
// included.
func TestResponseTokensAndCallsMatchesTheSeparateDecoders(t *testing.T) {
	call := `{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"}`
	events := []string{
		`{"type":"response.completed","response":{"output":[{"type":"message"},` + call + `],"usage":{"total_tokens":42}}}`,
		`{"response":{"output":[` + call + `],"usage":{"input_tokens":3,"output_tokens":4}}}`,
		`{"response":{"output":[` + call + `],"usage":"broken"}}`,
		`{"response":{"output":"broken","usage":{"total_tokens":5}}}`,
		`{"response":{"Output":[` + call + `],"USAGE":{"total_tokens":6}}}`,
		`{"response":{"output":[` + call + `,` + call + `]}}`,
		`{"response":null}`,
		`not json`,
		`{"response":{"output":[1,"x",{"type":"function_call"}],"usage":{"total_tokens":-1}}}`,
	}
	for _, text := range events {
		event := json.RawMessage(text)
		wantTokens := responseTokens(event)
		wantCalls, wantErr := responseFunctionCalls(event)
		tokens, calls, err := responseTokensAndCalls(event)
		if tokens != wantTokens {
			t.Errorf("%s: tokens = %d, want %d", text, tokens, wantTokens)
		}
		if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
			t.Errorf("%s: err = %v, want %v", text, err, wantErr)
		}
		if len(calls) != len(wantCalls) {
			t.Errorf("%s: %d calls, want %d", text, len(calls), len(wantCalls))
			continue
		}
		for index := range calls {
			if !bytes.Equal(calls[index], wantCalls[index]) {
				t.Errorf("%s: call %d = %s, want %s", text, index, calls[index], wantCalls[index])
			}
		}
	}
}

// An incomplete response keeps its tokens but runs none of its calls, and a call that is
// itself incomplete is skipped while the others run.
func TestResponseTokensAndCallsSkipsIncompleteCalls(t *testing.T) {
	call := `{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"}`
	partial := `{"type":"function_call","call_id":"c2","name":"read","arguments":"{","status":"incomplete"}`
	tokens, calls, err := responseTokensAndCalls(json.RawMessage(`{"response":{"status":"incomplete","output":[` + call + `],"usage":{"total_tokens":7}}}`))
	if err != nil || tokens != 7 || len(calls) != 0 {
		t.Errorf("incomplete response: tokens=%d calls=%d err=%v, want 7 tokens and no calls", tokens, len(calls), err)
	}
	_, calls, err = responseTokensAndCalls(json.RawMessage(`{"response":{"status":"completed","output":[` + partial + `,` + call + `]}}`))
	if err != nil || len(calls) != 1 || functionCallID(calls[0]) != "c1" {
		t.Errorf("completed response with a partial call: calls=%s err=%v, want only c1", calls, err)
	}
}

// The fallback decode (taken when the shared decode fails, here on a malformed usage) must
// keep the incomplete-response guard: no call of an incomplete or failed response runs.
func TestResponseFunctionCallsFallbackSkipsIncompleteResponse(t *testing.T) {
	call := `{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"}`
	for _, status := range []string{"incomplete", "failed"} {
		event := json.RawMessage(`{"response":{"status":"` + status + `","output":[` + call + `],"usage":"bad"}}`)
		calls, err := responseFunctionCalls(event)
		if err != nil || len(calls) != 0 {
			t.Errorf("responseFunctionCalls(%s): calls=%d err=%v, want none", status, len(calls), err)
		}
		_, calls, err = responseTokensAndCalls(event)
		if err != nil || len(calls) != 0 {
			t.Errorf("responseTokensAndCalls fallback(%s): calls=%d err=%v, want none", status, len(calls), err)
		}
	}
	calls, err := responseFunctionCalls(json.RawMessage(`{"response":{"status":"completed","output":[` + call + `],"usage":"bad"}}`))
	if err != nil || len(calls) != 1 {
		t.Errorf("completed fallback: calls=%d err=%v, want 1", len(calls), err)
	}
}
