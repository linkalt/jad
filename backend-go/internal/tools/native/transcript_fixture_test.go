package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"jad/backend-go/internal/tools"
)

// userLine, answerLine, textItem, callItem and resultLine are the transcript line shapes a run
// writes, shared by the tests of the transcript readers, the async and sub-agent views.
func userLine(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}, "__agent_session_input_batch_id": "b", "__agent_session_input_batch_index": 0})
	return string(raw)
}

func answerLine(turn, step int, output ...any) string {
	raw, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": turn, "session_step": step, "response": map[string]any{"id": "r", "output": output}})
	return string(raw)
}

func textItem(text string) any {
	return map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}
}

func callItem(id, name, arguments string) any {
	return map[string]any{"type": "function_call", "call_id": id, "name": name, "arguments": arguments}
}

func resultLine(id, output string) string {
	raw, _ := json.Marshal(map[string]any{"type": "function_call_output", "call_id": id, "output": output})
	return string(raw)
}

func writeTestTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeTranscriptProfiles is a TranscriptProfiles over a fixed table keyed "session|profile".
type fakeTranscriptProfiles struct {
	targets map[string]TranscriptTarget
	asked   []string
	// denied are the "session|profile" targets whose access refuses the caller: Profile answers
	// *ProfileDeniedError for them, as the host does.
	denied map[string]bool
}

func (f *fakeTranscriptProfiles) Candidates(_ context.Context, _, session string) ([]string, []string) {
	if session == "" || session == "demo" || session == "elsewhere" {
		var profiles []string
		for key := range f.targets {
			if _, profile, _ := strings.Cut(key, "|"); profile != "" {
				profiles = append(profiles, profile)
			}
		}
		return profiles, nil
	}
	return nil, []string{"demo", "elsewhere"}
}

func (f *fakeTranscriptProfiles) Profile(_ context.Context, _, session, profile string) (TranscriptTarget, error) {
	f.asked = append(f.asked, session+"|"+profile)
	// An empty session is the caller's own, "demo" in these fixtures.
	if f.denied[session+"|"+profile] || session == "" && f.denied["demo|"+profile] {
		return TranscriptTarget{}, &ProfileDeniedError{By: "profile", Action: "read"}
	}
	target, ok := f.targets[session+"|"+profile]
	if !ok {
		return TranscriptTarget{}, errors.New("no such profile")
	}
	return target, nil
}

// rewriteRemoteOutputForTool makes what a remote's tool printed usable here, as remoteReader.read
// does for each wire format; tests call it on a text without a server.
func rewriteRemoteOutputForTool(output, name, workspace, tool string, contentMax int) string {
	kind, head, rest := detectRemoteWireFormat(output)
	switch kind {
	case wireV1:
		return rewriteRemoteV1(output, name, workspace, contentMax)
	case wireV2:
		rewrittenHead, rewrittenBody := rewriteRemoteV2(head, rest, name, workspace, tool, contentMax)
		headBytes, err := tools.MarshalJSON(rewrittenHead)
		if err != nil {
			return output
		}
		return string(headBytes) + "\n" + rewrittenBody
	default:
		return output
	}
}

// assertAgentEnvelopeValid checks that an agent output is a JSON head line, a LF and a body, never
// a native envelope; it returns the head line, the head and the body.
func assertAgentEnvelopeValid(t *testing.T, agentOut string) (string, map[string]any, string) {
	t.Helper()
	if !utf8.ValidString(agentOut) {
		t.Fatalf("agent output is not valid UTF-8: %q", agentOut)
	}
	headLine, body, hasLF := strings.Cut(agentOut, "\n")
	if !hasLF {
		t.Fatalf("agent output missing LF separator: %q", agentOut)
	}
	if strings.HasPrefix(body, "\n--- INFORMATION ---") {
		t.Fatalf("agent output must never contain a native envelope:\n%s", agentOut)
	}
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("invalid agent head JSON %q: %v", headLine, err)
	}
	if _, hasID := head["id"]; hasID {
		t.Fatalf("agent head looks like a native envelope (has id): %s", headLine)
	}
	if _, hasStatus := head["status"]; hasStatus {
		t.Fatalf("agent head looks like a native envelope (has status): %s", headLine)
	}
	return headLine, head, body
}
