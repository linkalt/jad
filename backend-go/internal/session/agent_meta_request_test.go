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

// The provider request is byte for byte the same whatever __agent_meta the stored user records
// of an initiating batch and a stored steering message carry: none (explicit all-off), every
// fact actually produced by the writer (stored time, requested settings, UI hints), the
// produced value blanked by strip-local --meta-only, an unsupported version, an oversized value
// or a malformed one. The comparison is not normalised.
func TestProviderRequestIsTheSameWithAndWithoutProducedUserAgentFields(t *testing.T) {
	user := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"earlier"}]}`)
	developer := []byte(`{"type":"message","role":"developer","content":[{"type":"input_text","text":"ctx"}]}`)
	steer := []byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"steered"}]}`)
	settings := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias@high", ReasoningEffort: "high", Mode: transcript.MetaModePlan}
	allOn := transcript.MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: transcript.DefaultMetaMaxBytes}
	// replaceUserMeta gives every user record of the transcript the trailing value raw.
	replaceUserMeta := func(t *testing.T, path, raw string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var out []byte
		for _, line := range strings.SplitAfter(string(data), "\n") {
			if strings.Contains(line, `"role":"user"`) {
				line = strings.TrimSuffix(line, "}\n") + `,"` + transcript.MetaField + `":` + raw + "}\n"
			}
			out = append(out, line...)
		}
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	variants := []struct {
		name        string
		preferences transcript.MetadataPreferences
		after       func(t *testing.T, path string)
	}{
		{name: "all-off"},
		{name: "produced", preferences: allOn},
		{name: "produced-stripped", preferences: allOn, after: func(t *testing.T, path string) {
			if counts, err := transcript.StripLocalFields(path, true, true); err != nil || counts.Meta != 2 {
				t.Fatalf("StripLocalFields counts=%+v err=%v", counts, err)
			}
		}},
		{name: "unsupported-version", after: func(t *testing.T, path string) {
			replaceUserMeta(t, path, `{"stored_at":"2026-11-13T07:01:02.345Z","settings":{"version":99,"scope":"x"},"ui":{"version":99,"kind":"x"}}`)
		}},
		{name: "oversized", after: func(t *testing.T, path string) {
			replaceUserMeta(t, path, `{"ui":{"version":1,"turn_id":"`+strings.Repeat("z", 70<<10)+`"}}`)
		}},
		{name: "malformed", after: func(t *testing.T, path string) { replaceUserMeta(t, path, `["malformed"]`) }},
	}
	var want json.RawMessage
	for _, v := range variants {
		store, journal, stagingDir := newTestStore(t, transcript.ResponseMetadataMinimal)
		path := filepath.Join(filepath.Dir(stagingDir), "messages.jsonl")
		if _, err := store.AppendInputItemsWithMeta(v.preferences, transcript.InputMeta{Settings: settings, UI: &transcript.UIMeta{TurnID: "turn-0", ClientMessageID: "c-0", Kind: transcript.MetaKindUser}}, user, developer); err != nil {
			t.Fatal(err)
		}
		if err := journal.Append([]byte(`{"type":"response.completed","response":{"id":"resp_0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendSteerInputItemsWithMeta(v.preferences, transcript.InputMeta{UI: &transcript.UIMeta{TurnID: "turn-0", ClientMessageID: "s-0", Kind: transcript.MetaKindSteer}}, steer); err != nil {
			t.Fatal(err)
		}
		if err := journal.Append([]byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok again"}]}]}}`)); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if produced := bytes.Count(data, []byte(`"settings":{"version":1`)) == 1 && bytes.Count(data, []byte(`"kind":"steer"`)) == 1; produced != (v.preferences == allOn) {
			t.Fatalf("%s: produced settings/ui = %v:\n%s", v.name, produced, data)
		}
		if v.after != nil {
			v.after(t, path)
		}
		streamer := &requestStreamer{}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "base prompt"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), json.RawMessage(`"next"`), RunOptions{TurnID: "turn-next", Metadata: &allOn}); err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		if len(streamer.requests) != 1 || strings.Contains(string(streamer.requests[0]), "__agent_") || !strings.Contains(string(streamer.requests[0]), "steered") {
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
