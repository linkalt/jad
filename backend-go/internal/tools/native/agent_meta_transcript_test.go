package native

import (
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// The profile_transcript tool (and so the remote transcript route, which returns its output)
// renders a user record with __agent_meta exactly like the record without it: the field and its
// stored time are never shown to a model.
func TestProfileTranscriptDoesNotShowAgentMeta(t *testing.T) {
	meta := `,"__agent_meta":{"stored_at":"2026-11-13T07:01:02.345Z"}`
	write := func(withMeta bool) string {
		path := filepath.Join(t.TempDir(), "messages.jsonl")
		first, second := userLine("first question"), userLine("second question")
		if withMeta {
			first = strings.TrimSuffix(first, "}") + meta + "}"
			second = strings.TrimSuffix(second, "}") + `,"__agent_meta":"malformed"}`
		}
		writeTestTranscript(t, path, first, answerLine(1, 1, textItem("first answer")), second, answerLine(2, 1, textItem("second answer")))
		return path
	}
	plain, marked := write(false), write(true)
	run := func(path string, arguments map[string]any) string {
		tool, err := NewProfileTranscriptTool(ptTestSettings(), TranscriptFiles{Messages: path}, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := tool.ExecuteResult(t.Context(), arguments, tools.ExecutionContext{CallID: "c1", WorkspaceRoot: filepath.Dir(path)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, arguments := range []map[string]any{{}, {"get_part": []any{"1.1"}}, {"get_part": []any{"2.1"}}, {"search": []any{"question"}}, {"turn_part": []any{"1-2"}, "part": []any{"user"}}} {
		want, got := run(plain, arguments), run(marked, arguments)
		if strings.Contains(got, "__agent_meta") || strings.Contains(got, "stored_at") || strings.Contains(got, "2026-11-13") {
			t.Fatalf("%v: the tool showed the meta:\n%s", arguments, got)
		}
		if got != want {
			t.Errorf("%v: output differs\n got: %s\nwant: %s", arguments, got, want)
		}
	}
}
