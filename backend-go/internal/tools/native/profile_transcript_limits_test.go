package native

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestProfileTranscriptRefusesAFileOverScanMaxBytes(t *testing.T) {
	f := newPTFixture(t)
	f.settings.ScanMaxBytes = 100
	out := f.call(map[string]any{"source": "default"})
	if out.errorCode() != "transcript_too_large" || out.head["scan_max_bytes"] == nil {
		t.Fatalf("head = %v", out.head)
	}
}

func TestProfileTranscriptStopsWhenTheCallIsCancelled(t *testing.T) {
	f := newPTFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := f.tool().ExecuteResult(ctx, map[string]any{"source": "default"}, f.exec)
	if err != nil || res.Error != "transcript_cancelled" {
		t.Fatalf("%q %v", res.Error, err)
	}
}

// A turn count that is not the line count: the same turn numbers a messages.jsonl gives, whatever
// the lines in between (a mid-turn user message stays in its turn).
func TestProfileTranscriptNumbersTurnsLikeMessagesJSONL(t *testing.T) {
	f := newPTFixture(t)
	steered, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": "steer", "__agent_session_input_batch_index": 1})
	ptTestWrite(t, f.messages,
		ptTestUser("one"),
		ptTestResponse(7, 1, ptTestMessage("a")),
		string(steered),
		ptTestResponse(7, 2, ptTestMessage("b")),
		ptTestUser("two"))
	out := f.call(map[string]any{"source": "default"})
	want := "7.1 user: one\n7.2 assistant: a\n7.3 user: steer\n7.4 assistant: b\n8.1 user: two"
	if out.body != want {
		t.Fatalf("body = %q", out.body)
	}
}

// Against the real transcripts of this repository's own profile when they are there: the numbers
// the tool gives are the turns of the file, every turn counts its parts from 1 without a gap,
// and every user message opens a turn. Skipped when the sample is not in the checkout.
func TestProfileTranscriptOnTheRealSampleTranscripts(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".jad", "state", "jad", "jad", "master"))
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "messages.backup.jsonl")
	if _, err := os.Stat(backup); err != nil {
		t.Skip("no sample transcript in this checkout")
	}
	f := newPTFixture(t)
	f.settings.MaxListEntries = 5000
	f.settings.ResponseMaxBytes = 16 << 20
	f.settings.AllowFile = true
	f.settings.PreviewBytes = 32
	f.settings.ValueBytes = 16
	ptTestSettingsWorkspace(f, dir)
	out := f.call(map[string]any{"source": "file://" + backup})
	if out.errorCode() != "" {
		t.Fatalf("head = %v", out.head)
	}
	address := regexp.MustCompile(`^(\d+)\.(\d+) (user|assistant|reasoning|tool_call|tool_result|marker)\b`)
	lastTurn, lastPart := 0, 0
	users := map[int]bool{}
	for _, line := range out.lines() {
		match := address.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("not a part line: %q", line)
		}
		turn, _ := strconv.Atoi(match[1])
		part, _ := strconv.Atoi(match[2])
		switch {
		case turn == lastTurn && part == lastPart+1, turn > lastTurn && part == 1:
		default:
			t.Fatalf("numbering jumps from %d.%d to %d.%d", lastTurn, lastPart, turn, part)
		}
		if match[3] == "user" {
			users[turn] = true
		}
		lastTurn, lastPart = turn, part
	}
	userTurns := 0
	file, _ := os.Open(backup)
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := reader.ReadBytes('\n')
		var head transcriptHead
		if len(line) > 0 && json.Unmarshal(line, &head) == nil && head.startsUserTurn() {
			userTurns++
		}
		if err != nil {
			break
		}
	}
	if userTurns == 0 || len(users) != userTurns || lastTurn < userTurns {
		t.Fatalf("user turns in the file %d, turns with a user part %d, last turn %d", userTurns, len(users), lastTurn)
	}
	if strings.Contains(out.text, "[unreadable record]") {
		t.Fatal("a line of the sample was not read")
	}
}

func ptTestSettingsWorkspace(f *ptFixture, dir string) {
	f.exec.WorkspaceRoot, f.exec.WorkspaceDir = dir, dir
}
