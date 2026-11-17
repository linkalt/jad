package session

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/transcript"
)

// The provider request is byte for byte the same whatever JAD-only fields the stored user
// records carry: none, a well-formed or malformed __agent_meta, or an __agent_ key no build
// knows. The comparison is not normalised.
func TestProviderRequestIsTheSameWithAndWithoutAgentFields(t *testing.T) {
	extras := []string{
		"",
		`,"` + transcript.MetaField + `":{"` + transcript.MetaStoredAt + `":"2026-11-13T07:01:02.345Z"}`,
		`,"` + transcript.MetaField + `":["malformed"]`,
		`,"__agent_x":{"a":1},"` + transcript.MetaField + `":{"unknown":"x"}`,
	}
	var want []json.RawMessage
	for _, extra := range extras {
		store, journal, stagingDir := newTestStore(t, transcript.ResponseMetadataMinimal)
		if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"earlier"}]}`)); err != nil {
			t.Fatal(err)
		}
		if err := journal.Append([]byte(`{"type":"response.completed","response":{"id":"resp_0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)); err != nil {
			t.Fatal(err)
		}
		if extra != "" {
			path := filepath.Join(filepath.Dir(stagingDir), "messages.jsonl")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			first, rest, _ := bytes.Cut(data, []byte("\n"))
			data = append(append(append(append([]byte(nil), bytes.TrimSuffix(first, []byte("}"))...), extra...), "}\n"...), rest...)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		streamer := &requestStreamer{}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "base prompt"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), json.RawMessage(`"next"`), RunOptions{TurnID: "turn-meta"}); err != nil {
			t.Fatalf("%q: %v", extra, err)
		}
		if len(streamer.requests) != 1 || strings.Contains(string(streamer.requests[0]), "__agent_") {
			t.Fatalf("%q: requests %s", extra, streamer.requests)
		}
		if want == nil {
			want = streamer.requests
			continue
		}
		if !bytes.Equal(streamer.requests[0], want[0]) {
			t.Fatalf("%q: request\n%s\nwant\n%s", extra, streamer.requests[0], want[0])
		}
	}
}

// The provider request is byte for byte the same whatever __agent_meta (or stripped space)
// prior response.completed records carry: none, actually produced UI hints, malformed/
// unsupported/oversized metadata, or StripLocalFields-blanked tail.
func TestProviderRequestIsTheSameWithAndWithoutResponseAgentFields(t *testing.T) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"prior answer"}]}`
	completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"prior answer"}]}]}}`)

	appendResponseMeta := func(t *testing.T, transcriptPath, rawMeta string) {
		t.Helper()
		raw, err := os.ReadFile(transcriptPath)
		if err != nil {
			t.Fatal(err)
		}
		trimmed := strings.TrimSuffix(string(raw), "\n")
		if !strings.HasSuffix(trimmed, "}") {
			t.Fatalf("unexpected transcript tail: %q", trimmed)
		}
		replaced := trimmed[:len(trimmed)-1] + `,"` + transcript.MetaField + `":` + rawMeta + "}\n"
		if err := os.WriteFile(transcriptPath, []byte(replaced), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type variant struct {
		name string
		prep func(t *testing.T, turn *transcript.ResponseTurn, transcriptPath string)
	}
	variants := []variant{
		{
			name: "no-meta",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, _ string) {
				if _, err := turn.Commit(completed); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "produced-ui",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, _ string) {
				opts := transcript.ResponseCommitOptions{
					Metadata:  transcript.MetadataPreferences{UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes},
					RunTurnID: "turn-prior-ui",
				}
				if _, err := turn.CommitWithOptions(completed, opts, nil); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "stripped-local",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, transcriptPath string) {
				opts := transcript.ResponseCommitOptions{
					Metadata:  transcript.MetadataPreferences{UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes},
					RunTurnID: "turn-prior-strip",
				}
				if _, err := turn.CommitWithOptions(completed, opts, nil); err != nil {
					t.Fatal(err)
				}
				if counts, err := transcript.StripLocalFields(transcriptPath, true, true); err != nil || counts.Meta == 0 {
					t.Fatalf("StripLocalFields counts=%+v err=%v", counts, err)
				}
			},
		},
		{
			name: "malformed-array",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, transcriptPath string) {
				if _, err := turn.Commit(completed); err != nil {
					t.Fatal(err)
				}
				appendResponseMeta(t, transcriptPath, `["malformed"]`)
			},
		},
		{
			name: "unsupported-version",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, transcriptPath string) {
				if _, err := turn.Commit(completed); err != nil {
					t.Fatal(err)
				}
				appendResponseMeta(t, transcriptPath, `{"version":99,"ui":{"version":99,"turn_id":"x"}}`)
			},
		},
		{
			name: "oversized-valid",
			prep: func(t *testing.T, turn *transcript.ResponseTurn, transcriptPath string) {
				if _, err := turn.Commit(completed); err != nil {
					t.Fatal(err)
				}
				appendResponseMeta(t, transcriptPath, `{"ui":{"version":1,"turn_id":"`+strings.Repeat("z", 70*1024)+`"}}`)
			},
		},
	}

	var want json.RawMessage
	for _, v := range variants {
		store, _, stagingDir := newTestStore(t, transcript.ResponseMetadataMinimal)
		if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"earlier"}]}`)); err != nil {
			t.Fatal(err)
		}
		turn, err := store.BeginTurn("turn-prior-0")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem([]byte(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`)); err != nil {
			t.Fatal(err)
		}
		transcriptPath := filepath.Join(filepath.Dir(stagingDir), "messages.jsonl")
		v.prep(t, turn, transcriptPath)

		streamer := &requestStreamer{}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "base prompt"})
		if err != nil {
			t.Fatal(err)
		}
		prefs := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes}
		if _, err := runner.Run(context.Background(), json.RawMessage(`"next"`), RunOptions{TurnID: "turn-next", Metadata: &prefs}); err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		if len(streamer.requests) != 1 || strings.Contains(string(streamer.requests[0]), "__agent_") {
			t.Fatalf("%s: requests %s", v.name, streamer.requests)
		}
		if want == nil {
			want = streamer.requests[0]
			continue
		}
		if !bytes.Equal(streamer.requests[0], want) {
			t.Fatalf("%s: request\n%s\nwant\n%s", v.name, streamer.requests[0], want)
		}
	}
}
