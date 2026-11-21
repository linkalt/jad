package session

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"jad/backend-go/internal/responses"
)

func TestCompleteTextSendsTheMessagesWithoutToolsAndReturnsTheText(t *testing.T) {
	streamer := &multiRoundStreamer{rounds: [][]responses.Event{finalAnswerRound("sampled answer", 5)}}
	text, err := CompleteText(context.Background(), streamer, ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "session prompt", Request: json.RawMessage(`{"tool_choice":"auto","parallel_tool_calls":true,"max_output_tokens":9000}`)},
		"be brief", []TextMessage{{Role: "user", Text: "say hi"}, {Role: "assistant", Text: "hi"}, {Role: "user", Text: "again"}}, 40, 0)
	if err != nil || text != "sampled answer" {
		t.Fatalf("CompleteText = %q, %v", text, err)
	}
	request := string(streamer.requests[0])
	for _, want := range []string{`"be brief"`, `"say hi"`, `"output_text","text":"hi"`, `"max_output_tokens":40`} {
		if !strings.Contains(request, want) {
			t.Errorf("request misses %s: %s", want, request)
		}
	}
	for _, unwanted := range []string{"session prompt", "tool_choice", "parallel_tool_calls", "9000"} {
		if strings.Contains(request, unwanted) {
			t.Errorf("request holds %s: %s", unwanted, request)
		}
	}
	if _, err := CompleteText(context.Background(), streamer, ModelSettings{Model: "gpt-test"}, "", []TextMessage{{Role: "tool", Text: "x"}}, 0, 0); err == nil {
		t.Fatal("a tool role was accepted")
	}
	if _, err := CompleteText(context.Background(), streamer, ModelSettings{Model: "gpt-test"}, "", nil, 0, 0); err == nil {
		t.Fatal("no messages was accepted")
	}
}

func TestResponseOutputTextToleratesHostedItemsWithStringContent(t *testing.T) {
	fetch := `{"id":"st_1","type":"openrouter:web_fetch","status":"completed","url":"https://go.dev/dl/","content":"Go 1.26.5 release notes"}`
	search := `{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"go release"}}`
	message := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Go 1.26.5"}]}`
	event := `{"type":"response.completed","response":{"id":"resp-1","status":"completed","output":[` + fetch + `,` + search + `,` + message + `]}}`

	if got := responseOutputText([]byte(event)); got != "Go 1.26.5" {
		t.Fatalf("responseOutputText = %q, want %q", got, "Go 1.26.5")
	}
}

func TestCompleteTextReturnsATypedErrorForAnIncompleteResponse(t *testing.T) {
	streamer := &multiRoundStreamer{rounds: [][]responses.Event{{{
		Type: "response.incomplete",
		Raw:  json.RawMessage(`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"cut of"}]}]}}`),
	}}}}
	text, err := CompleteText(context.Background(), streamer, ModelSettings{Model: "gpt-test"}, "", []TextMessage{{Role: "user", Text: "hi"}}, 0, 0)
	var incomplete *ResponseIncompleteError
	if !errors.As(err, &incomplete) || incomplete.Reason != "max_output_tokens" || text != "" {
		t.Fatalf("CompleteText = %q, %v; want *ResponseIncompleteError max_output_tokens", text, err)
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error = %q", err)
	}
}
