package native

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// T-019 Step 9 (N47): what a transcript read costs by the two routes, as information. A cold
// call starts a jad process for each read, as the shim of an exec run does; a warm call is the
// native tool in this process. Nothing here asserts a time.

// e2eSyntheticTranscript writes a transcript of about size bytes: turns with a user message,
// an answer with a text, a call, and its result.
func e2eSyntheticTranscript(tb testing.TB, path string, size int) {
	tb.Helper()
	filler := strings.Repeat("transcript filler words ", 20)
	var out bytes.Buffer
	for turn := 1; out.Len() < size; turn++ {
		call := fmt.Sprintf("call_%d", turn)
		for _, line := range []string{
			userLine(fmt.Sprintf("question %d %s", turn, filler)),
			answerLine(turn, 1, textItem(fmt.Sprintf("answer %d %s", turn, filler)), callItem(call, "read", `{"path":"a.txt"}`)),
			resultLine(call, filler),
			answerLine(turn, 2, textItem(fmt.Sprintf("done %d", turn))),
		} {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		tb.Fatal(err)
	}
}

// e2eReadSources are the transcripts the measurement reads: the shared fixture of the
// end-to-end tests, and one of about 10 MB.
type e2eReadSource struct{ name, path string }

func e2eReadSources(tb testing.TB) []e2eReadSource {
	tb.Helper()
	fixture := newE2EFixture(tb).messages
	large := filepath.Join(tb.TempDir(), "messages.jsonl")
	e2eSyntheticTranscript(tb, large, 10<<20)
	return []e2eReadSource{{"fixture", fixture}, {"10MB", large}}
}

func BenchmarkTranscriptReadColdCLI(b *testing.B) {
	jad := e2eJadBinary(b)
	for _, source := range e2eReadSources(b) {
		name, path := source.name, source.path
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				command := exec.Command(jad, "transcript", "read", "{}")
				command.Env = append(os.Environ(), "JAD_MESSAGES_FILE="+path, "JAD_WORKSPACE_DIR="+filepath.Dir(path))
				if out, err := command.Output(); err != nil || len(out) == 0 {
					b.Fatalf("jad transcript read: %v %q", err, out)
				}
			}
		})
	}
}

func BenchmarkTranscriptReadWarmNative(b *testing.B) {
	for _, source := range e2eReadSources(b) {
		name, path := source.name, source.path
		b.Run(name, func(b *testing.B) {
			tool, err := NewTranscriptTool(transcriptTestSettings(), TranscriptFiles{Messages: path}, nil, nil)
			if err != nil {
				b.Fatal(err)
			}
			execution := tools.ExecutionContext{CallID: "bench", WorkspaceRoot: filepath.Dir(path)}
			for b.Loop() {
				if res, err := tool.ExecuteResult(context.Background(), map[string]any{}, execution); err != nil {
					b.Fatalf("transcript: %v", err)
				} else if out, err := tools.Render(tools.ResultFormatV1, execution.CallID, res); err != nil || out == "" {
					b.Fatalf("transcript: %v %q", err, out)
				}
			}
		})
	}
}

// The bytes, and tokens as about a quarter of them, of one index page and one detail page in
// the native envelope against head plus body of the agent strategy (what the CLI prints). The
// test only logs; it needs no binary.
func TestTranscriptOutputSizesReport(t *testing.T) {
	if testing.Short() {
		t.Skip("a report, not a check")
	}
	for _, source := range e2eReadSources(t) {
		name, path := source.name, source.path
		files := TranscriptFiles{Messages: path}
		native, err := NewTranscriptTool(transcriptTestSettings(), files, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		agent, err := newAgentTranscriptTool(transcriptTestSettings(), files, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		execution := tools.ExecutionContext{CallID: "report", WorkspaceRoot: filepath.Dir(path)}
		for _, request := range []struct {
			page      string
			arguments map[string]any
		}{{"index", map[string]any{}}, {"detail", map[string]any{"step": "1.1"}}} {
			page, arguments := request.page, request.arguments
			var sizes [2]int
			for index, tool := range []tools.Tool{native, agent} {
				res, err := tool.ExecuteResult(context.Background(), arguments, execution)
				if err != nil {
					t.Fatalf("%s %s: %v", name, page, err)
				}
				format := tools.ResultFormatV1
				if index == 1 {
					format = tools.ResultFormatV2
				}
				out, err := tools.Render(format, execution.CallID, res)
				if err != nil || out == "" {
					t.Fatalf("%s %s: %v %q", name, page, err, out)
				}
				sizes[index] = len(out)
			}
			t.Logf("REPORT %s %s page: native envelope %d B (~%d tokens), agent head+body %d B (~%d tokens)", name, page, sizes[0], sizes[0]/4, sizes[1], sizes[1]/4)
		}
	}
}
