package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// childFile reads a file of the one child folder the run left behind.
func childFile(t *testing.T, f subagentFixture, name string) (string, bool) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.toolDir, ".subagents", "*", name))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) > 1 {
		t.Fatalf("%d child folders hold %s, want at most one: %v", len(matches), name, matches)
	}
	if len(matches) == 0 {
		return "", false
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

// bigNotes makes every read of notes.txt large, so a compaction has something to drop.
func bigNotes(t *testing.T, f subagentFixture) {
	t.Helper()
	writeFile(t, filepath.Join(f.workspace, "notes.txt"), []byte(strings.Repeat("a long line of notes\n", 400)))
}

func childCompactionFixture(t *testing.T, agent, session map[string]any) subagentFixture {
	t.Helper()
	agent["model"] = "child.json"
	if session != nil {
		agent["__session"] = session
	}
	f := newSubagentFixture(t, agent)
	bigNotes(t, f)
	f.provider.childRounds = 3
	f.provider.childInputTokens = 5000
	return f
}

func runChildToTheEnd(t *testing.T, f subagentFixture) {
	t.Helper()
	body := f.run(t)
	if !strings.Contains(body, "event: completed") || !strings.Contains(body, "the answer is 42") {
		t.Fatalf("the child did not finish with its answer:\n%s", body)
	}
}

func TestChildCompactsAtItsOwnTriggerNotTheSessions(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{"compaction_trigger_tokens": 100}, nil)
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); !ok {
		t.Fatal("the child never compacted, though every response was over its own trigger of 100 tokens")
	}
	transcript, ok := childFile(t, f, "messages.jsonl")
	if !ok || !strings.Contains(transcript, "the answer is 42") {
		t.Fatalf("the final answer is not in the child transcript, so a restart could not restore it:\n%s", transcript)
	}
}

func TestChildBelowItsTriggerKeepsItsFullTranscript(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{"compaction_trigger_tokens": 100000}, map[string]any{"compaction": map[string]any{"trigger_tokens": 100}})
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); ok {
		t.Fatal("the child compacted at the session's trigger of 100 tokens, not its own of 100000")
	}
}

func TestChildInheritsTheSessionsTriggerWhenTheAgentSetsNone(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{}, map[string]any{"compaction": map[string]any{"trigger_tokens": 100}})
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); !ok {
		t.Fatal("the child did not compact at the session's trigger of 100 tokens")
	}
}

func TestChildDefaultTriggerLeavesItUncompactedUnderTheSessionDefault(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{}, nil)
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); ok {
		t.Fatal("the child compacted at 5000 tokens, under the session default trigger")
	}
}

func TestChildWithAutoCompactionOffNeverCompacts(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{"auto_compaction": false}, map[string]any{"compaction": map[string]any{"trigger_tokens": 100}})
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); ok {
		t.Fatal("the child compacted though the agent turned auto_compaction off")
	}
}

func TestChildWithAutoCompactionOnUsesTheSessionTriggerEvenWhenTheSessionTurnedItOff(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{"auto_compaction": true}, map[string]any{"compaction": map[string]any{"auto_enabled": false, "trigger_tokens": 100}})
	runChildToTheEnd(t, f)
	if _, ok := childFile(t, f, "compaction-cache.json"); !ok {
		t.Fatal("the child did not compact though the agent turned auto_compaction on")
	}
}

func TestParentSessionTranscriptIsNotCompactedByAChild(t *testing.T) {
	f := childCompactionFixture(t, map[string]any{"compaction_trigger_tokens": 100}, nil)
	runChildToTheEnd(t, f)
	if _, err := os.Stat(filepath.Join(f.stateDir, "compaction-cache.json")); err == nil {
		t.Fatal("the session's own compaction cache exists after a child compacted")
	}
}
