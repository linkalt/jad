package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
)

func overflowBase(enabled bool) sessionfs.SessionConfig {
	var base sessionfs.SessionConfig
	base.Compaction.AutoEnabled = true
	base.Compaction.TriggerTokens = 1000
	base.Compaction.TurnType = "assistant_final"
	base.Compaction.KeepTurns = 1
	base.Compaction.BackupMode = "append"
	base.Compaction.Overflow = sessionfs.DefaultCompactionOverflow()
	base.Compaction.Overflow.Enabled = enabled
	base.Compaction.Overflow.MaxAttempts = 3
	base.Compaction.Overflow.ToolOutputMaxBytes = 4096
	base.Compaction.Overflow.Patterns = []string{"too big"}
	return base
}

func TestCompactionForWiresTheOverflowRecoveryFromTheAgentAndTheSession(t *testing.T) {
	yes, no := sessionfs.NativeSubagentAgent{HasOverflowCompaction: true, OverflowCompaction: true}, sessionfs.NativeSubagentAgent{HasOverflowCompaction: true}
	tests := []struct {
		name         string
		base         sessionfs.SessionConfig
		agent        sessionfs.NativeSubagentAgent
		wantOverflow bool
	}{
		{"absent, session off", overflowBase(false), sessionfs.NativeSubagentAgent{}, false},
		{"absent, session on", overflowBase(true), sessionfs.NativeSubagentAgent{}, true},
		{"false, session on", overflowBase(true), no, false},
		{"false, session off", overflowBase(false), no, false},
		{"true, session on", overflowBase(true), yes, true},
		{"true, session off", overflowBase(false), yes, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			before := test.base.Compaction.Overflow
			settings := compactionFor(test.base, test.agent, nil, "ref")
			if got := settings.Overflow != nil; got != test.wantOverflow {
				t.Fatalf("overflow set = %v, want %v", got, test.wantOverflow)
			}
			if !reflect.DeepEqual(test.base.Compaction.Overflow, before) {
				t.Fatalf("the session's own compaction.overflow was changed: %+v, was %+v", test.base.Compaction.Overflow, before)
			}
			if settings.Overflow == nil {
				return
			}
			if settings.Overflow.MaxAttempts != 3 || settings.Overflow.ToolOutputMaxBytes != 4096 || !reflect.DeepEqual(settings.Overflow.Patterns, []string{"too big"}) ||
				settings.Overflow.OnCompacted == nil || settings.Overflow.OnToolOutputsCut == nil {
				t.Fatalf("overflow = %+v, want the session's settings", settings.Overflow)
			}
		})
	}
}

// overflow_compaction decides the recovery; whether the child compacts at all is still the
// agent's auto_compaction or the session's auto_enabled.
func TestCompactionForLeavesTheAutomaticSwitchToAutoCompaction(t *testing.T) {
	base := overflowBase(true)
	base.Compaction.AutoEnabled = false
	settings := compactionFor(base, sessionfs.NativeSubagentAgent{HasOverflowCompaction: true, OverflowCompaction: true}, nil, "")
	if settings.Enabled || settings.Overflow == nil {
		t.Fatalf("settings = %+v, want automatic compaction off and the recovery configured behind it", settings)
	}
	settings = compactionFor(base, sessionfs.NativeSubagentAgent{HasAutoCompaction: true, AutoCompaction: true, HasOverflowCompaction: true}, nil, "")
	if !settings.Enabled || settings.Overflow != nil {
		t.Fatalf("settings = %+v, want automatic compaction on and no recovery", settings)
	}
}

func overflowStore(t *testing.T) (*transcript.TurnStore, *transcript.Journal, string) {
	t.Helper()
	root := t.TempDir()
	journal, err := transcript.NewJournal(filepath.Join(root, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(root, "staging")
	store, err := transcript.NewTurnStore(journal, staging, transcript.TurnStoreOptions{
		MaxItemBytes:        1 << 20,
		ResponseMetadata:    transcript.ResponseMetadataFull,
		MessagesBackupPath:  filepath.Join(root, "messages.backup.jsonl"),
		CompactionCachePath: filepath.Join(staging, "compaction-cache.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, journal, root
}

// appendAnsweredTurn is a finished turn of a child: its task and its answer.
func appendAnsweredTurn(t *testing.T, store *transcript.TurnStore, journal *transcript.Journal, id, task, answer string) {
	t.Helper()
	if err := store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"` + task + `"}]}`)); err != nil {
		t.Fatal(err)
	}
	response := `{"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + answer + `"}]}]}}`
	if err := journal.Append([]byte(response)); err != nil {
		t.Fatal(err)
	}
}

func historyText(t *testing.T, store *transcript.TurnStore) string {
	t.Helper()
	items, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, item := range items {
		all.Write(item)
	}
	return all.String()
}

func TestCompactWhileWorkingNeverCompactsAFinalAnswerButCompactsAnOverflow(t *testing.T) {
	store, journal, _ := overflowStore(t)
	appendAnsweredTurn(t, store, journal, "resp-1", "older task", "older answer")
	appendAnsweredTurn(t, store, journal, "resp-2", "latest task", "latest answer")
	compact := compactWhileWorking(store)
	options := transcript.CompactionOptions{TurnType: "assistant_final", KeepTurns: 1, BackupMode: "append"}

	// After a final answer (no response to preserve, not an overflow) the transcript is left alone.
	result, err := compact(options)
	if err != nil || result.Compacted {
		t.Fatalf("a final-answer compaction = %+v, %v; want none", result, err)
	}
	if text := historyText(t, store); !strings.Contains(text, "older task") || !strings.Contains(text, "latest answer") {
		t.Fatalf("the final-answer compaction changed the history: %s", text)
	}

	// An overflow compaction keeps the latest turn whole, so a restart still reads the answer.
	options.KeepLatestTurn = true
	result, err = compact(options)
	if err != nil || !result.Compacted {
		t.Fatalf("an overflow compaction = %+v, %v; want it to compact", result, err)
	}
	text := historyText(t, store)
	if strings.Contains(text, "older task") || !strings.Contains(text, "latest task") || !strings.Contains(text, "latest answer") {
		t.Fatalf("the overflow compaction did not drop the older turn and keep the latest whole: %s", text)
	}
}

// refusingStreamer refuses the first request with a context-window error and answers the rest.
type refusingStreamer struct {
	requests []string
}

func (s *refusingStreamer) Stream(_ context.Context, request json.RawMessage, handle responses.EventHandler) error {
	s.requests = append(s.requests, string(request))
	if len(s.requests) == 1 {
		return errors.New(`400 Bad Request {"code":"context_length_exceeded","message":"too big for the context window"}`)
	}
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}`
	for _, raw := range []string{
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"resp-recovered","status":"completed","usage":{"input_tokens":10},"output":[` + item + `]}}`,
	} {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(raw), &head)
		if err := handle(responses.Event{Type: head.Type, Raw: json.RawMessage(raw)}); err != nil {
			return nil
		}
	}
	return nil
}

// A child that resumed a run holds more than its own turn: an overflow drops the earlier turns
// through the child's own CompactHistory, keeps the run's turn whole and finishes.
func TestMultiTurnChildCompactsEarlierTurnsOnOverflowAndFinishes(t *testing.T) {
	store, journal, _ := overflowStore(t)
	appendAnsweredTurn(t, store, journal, "resp-old", "earlier task", "earlier answer")
	streamer := &refusingStreamer{}
	runner, err := session.NewRunner(store, streamer, session.ModelSettings{Model: "child"})
	if err != nil {
		t.Fatal(err)
	}
	var compacted []bool
	settings := compactionFor(overflowBase(true), sessionfs.NativeSubagentAgent{}, nil, "ref")
	settings.Overflow.OnCompacted = func(_ int, did bool, _ error) { compacted = append(compacted, did) }
	if _, err := runner.Run(context.Background(), json.RawMessage(`"the new task"`), session.RunOptions{
		AutomaticCompaction: settings,
		CompactHistory:      compactWhileWorking(store),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(streamer.requests) != 2 || !reflect.DeepEqual(compacted, []bool{true}) {
		t.Fatalf("requests = %d, compactions = %v; want the refused request, one compaction and the retry", len(streamer.requests), compacted)
	}
	if !strings.Contains(streamer.requests[0], "earlier task") || strings.Contains(streamer.requests[1], "earlier task") || !strings.Contains(streamer.requests[1], "the new task") {
		t.Fatalf("the retry did not drop the earlier turn and keep the new one:\n%s", streamer.requests[1])
	}
	text := historyText(t, store)
	if strings.Contains(text, "earlier task") || !strings.Contains(text, "the new task") || !strings.Contains(text, "recovered") {
		t.Fatalf("the child transcript = %s", text)
	}
}
