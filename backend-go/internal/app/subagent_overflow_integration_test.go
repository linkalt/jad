package app

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

const (
	overflowBody = `{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`
	// quotaBody names the context window in its message, as a provider's quota text may; its
	// code says it is not an over-long request.
	quotaBody = `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota; this request was not checked against the context window."}}`
)

// bigNotesLine is repeated bigNotesLines times in the notes skill the child reads.
const (
	bigNotesLine  = "a long line of notes\n"
	bigNotesLines = 1000
)

// overflowChildFixture is a child that reads the big notes skill twice (its own turn then holds
// two large tool outputs) and whose third request, the one after both reads, the provider
// refuses with status and body. The session's compaction settings are the caller's.
func overflowChildFixture(t *testing.T, agent, compaction map[string]any, status int, body string) subagentFixture {
	t.Helper()
	f := childCompactionFixture(t, agent, map[string]any{"compaction": compaction})
	writeNotesSkill(t, filepath.Dir(filepath.Dir(f.modelsDir)), strings.Repeat(bigNotesLine, bigNotesLines))
	f.provider.childRounds = 2
	f.provider.childInputTokens = 0
	f.provider.childRejectAt, f.provider.childRejectStatus, f.provider.childRejectBody = 3, status, body
	return f
}

func overflowOn() map[string]any {
	return map[string]any{"overflow": map[string]any{"enabled": true, "max_attempts": 2}}
}

// childRecovered asserts the child cut the tool outputs of its request, sent it again and
// finished, leaving the transcript whole.
func childRecovered(t *testing.T, f subagentFixture) {
	t.Helper()
	runChildToTheEnd(t, f)
	requests := f.provider.forModel("child-model")
	if len(requests) != 4 {
		t.Fatalf("the child made %d requests, want 4 (two reads, the refused one, the retry)", len(requests))
	}
	if strings.Contains(requests[2].Text, "left out of the request") || !strings.Contains(requests[3].Text, "left out of the request") {
		t.Fatalf("the refused request was already cut, or the retry was not:\nrefused: %s\nretry: %s", requests[2].Text, requests[3].Text)
	}
	transcript, ok := childFile(t, f, "messages.jsonl")
	if !ok || !strings.Contains(transcript, "the answer is 42") || strings.Contains(transcript, "left out of the request") {
		t.Fatalf("the child transcript lost its answer or holds the cut outputs:\n%s", transcript)
	}
	if got := strings.Count(transcript, "a long line of notes"); got != 2*bigNotesLines {
		t.Fatalf("the transcript holds %d lines of notes, want both reads whole (%d)", got, 2*bigNotesLines)
	}
}

// childFailed asserts the child gave up at the refused request: it made three requests, and
// the parent got the provider's refusal as the child's failure.
func childFailed(t *testing.T, f subagentFixture, text string) {
	t.Helper()
	body := f.run(t)
	if !strings.Contains(body, "event: completed") {
		t.Fatalf("the failed child failed the whole run:\n%s", body)
	}
	if got := len(f.provider.forModel("child-model")); got != 3 {
		t.Fatalf("the child made %d requests, want 3 (two reads and the refused one, no retry)", got)
	}
	parent := f.provider.forModel("parent-model")
	if len(parent) != 2 || !strings.Contains(parent[1].Text, `\"error\":\"subagent_failed\"`) || !strings.Contains(parent[1].Text, text) {
		t.Fatalf("the parent's tool result lacks the child's failure %q:\n%v", text, parent)
	}
}

func TestChildOverflowCutsItsToolOutputsWhenOnlyItsOwnTurnIsLeft(t *testing.T) {
	// compaction.overflow is the session's and the agent says nothing: the child follows it.
	childRecovered(t, overflowChildFixture(t, map[string]any{}, overflowOn(), http.StatusBadRequest, overflowBody))
}

// The child's recovery is logged under the calling session, as the session's own is.
func TestChildOverflowIsLoggedUnderTheCallingSession(t *testing.T) {
	logs := &lockedBuffer{}
	f := overflowChildFixture(t, map[string]any{"__logs": logs}, overflowOn(), http.StatusBadRequest, overflowBody)
	childRecovered(t, f)
	for _, want := range []string{"context overflow tool outputs cut", "session=demo profile=dev/coder", "context overflow compaction", "attempt=1"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs.String())
		}
	}
}

func TestChildOverflowIsOffWithTheSessionsDefault(t *testing.T) {
	f := overflowChildFixture(t, map[string]any{}, map[string]any{}, http.StatusBadRequest, overflowBody)
	childFailed(t, f, "context window")
}

func TestChildOverflowCompactionTrueTurnsItOnUnderASessionThatHasItOff(t *testing.T) {
	childRecovered(t, overflowChildFixture(t, map[string]any{"overflow_compaction": true}, map[string]any{}, http.StatusBadRequest, overflowBody))
}

func TestChildOverflowCompactionFalseTurnsItOffUnderASessionThatHasItOn(t *testing.T) {
	f := overflowChildFixture(t, map[string]any{"overflow_compaction": false}, overflowOn(), http.StatusBadRequest, overflowBody)
	childFailed(t, f, "context window")
}

// overflow_compaction decides the overflow recovery only: the child's automatic compaction
// stays the agent's auto_compaction, as for the session itself, so true cannot turn it on.
func TestChildOverflowNeedsTheChildsAutomaticCompaction(t *testing.T) {
	f := overflowChildFixture(t, map[string]any{"overflow_compaction": true, "auto_compaction": false}, map[string]any{}, http.StatusBadRequest, overflowBody)
	childFailed(t, f, "context window")
	f = overflowChildFixture(t, map[string]any{}, map[string]any{"auto_enabled": false, "overflow": overflowOn()["overflow"]}, http.StatusBadRequest, overflowBody)
	childFailed(t, f, "context window")
}

// A quota or rate-limit refusal that mentions the context window is not an over-long request:
// the child must not compact or cut for it, with either status.
func TestChildOverflowIgnoresAQuotaRefusal(t *testing.T) {
	for name, status := range map[string]int{"bad request": http.StatusBadRequest, "payment required": http.StatusPaymentRequired, "forbidden": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			f := overflowChildFixture(t, map[string]any{}, overflowOn(), status, quotaBody)
			childFailed(t, f, "quota")
			if _, ok := childFile(t, f, "compaction-cache.json"); ok {
				t.Fatal("the child compacted for a quota refusal")
			}
		})
	}
}
