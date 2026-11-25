package native

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
)

// equivalenceTranscript writes a transcript that exercises what a backward read could get
// wrong: results in another turn than their call (after the next user message, and before their
// own call's turn ends), calls that never get a result, a result whose call is missing, reasoning
// and unknown items, unreadable and over-long lines, a batch of user messages that opens one
// turn, and session_turn numbers that start above 1 as after a compaction.
func equivalenceTranscript(t *testing.T, seed uint64, turns int) string {
	t.Helper()
	random := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	tools := []string{"read", "grep", "exec", "edit", "bash"}
	var lines []string
	var carried []string
	for turn := 1; turn <= turns; turn++ {
		number := turn + 40
		batch := func(text string, index int) string {
			line := userLine(text)
			return strings.Replace(line, `"__agent_session_input_batch_index":0`, fmt.Sprintf(`"__agent_session_input_batch_index":%d`, index), 1)
		}
		lines = append(lines, batch(fmt.Sprintf("question %d %s", number, strings.Repeat("word ", random.IntN(60))), 0))
		if random.IntN(4) == 0 {
			lines = append(lines, batch("and a second message of the same batch", 1))
		}
		for _, id := range carried {
			lines = append(lines, resultLine(id, `{"status":"ok"}`+"\nlate result of "+id))
		}
		carried = nil
		steps := 1 + random.IntN(7)
		for step := 1; step <= steps; step++ {
			id := fmt.Sprintf("c%d_%d", number, step)
			switch random.IntN(9) {
			case 0:
				lines = append(lines, answerLine(number, step, map[string]any{"type": "reasoning", "summary": []any{map[string]any{"text": "thinking"}}}, callItem(id, tools[random.IntN(len(tools))], `{"path":"a.go"}`)))
				lines = append(lines, resultLine(id, `{"status":"error"}`+"\nfailed"))
			case 1:
				lines = append(lines, answerLine(number, step, callItem(id, tools[random.IntN(len(tools))], `{"command":"sleep"}`)))
				carried = append(carried, id) // its result comes in the next turn
			case 2:
				lines = append(lines, answerLine(number, step, callItem(id, "exec", `{"code":"x"}`))) // never answered
			case 3:
				lines = append(lines, resultLine("orphan_"+id, "a result without its call"))
			case 4:
				lines = append(lines, answerLine(number, step, map[string]any{"type": "web_search_call"}))
			case 5:
				lines = append(lines, "{not json")
			case 6:
				lines = append(lines, `{"type":"function_call_output","call_id":"long","output":"`+strings.Repeat("x", 3000)+`"}`)
			default:
				lines = append(lines, answerLine(number, step, callItem(id, tools[random.IntN(len(tools))], fmt.Sprintf(`{"path":"f%d.go"}`, step))))
				lines = append(lines, resultLine(id, `{"status":"ok"}`+"\n"+strings.Repeat("out ", random.IntN(200))))
			}
		}
		lines = append(lines, answerLine(number, steps+1, textItem(fmt.Sprintf("answer %d", number))))
	}
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	writeTestTranscript(t, path, lines...)
	return path
}

// referenceTurns is the turn table every line decoded, as indexing did before the prefilter.
func referenceTurns(t *testing.T, path string, maxLine int64) ([]transcriptTurn, int64) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, _ := file.Stat()
	var turns []transcriptTurn
	var count, end int64
	err = scanTranscript(context.Background(), file, 0, info.Size(), maxLine, func(line transcriptLine) (bool, error) {
		end = line.off + line.length
		var head transcriptHead
		if !line.tooLong {
			_ = json.Unmarshal(line.data, &head)
		}
		if len(turns) == 0 || head.startsUserTurn() {
			count++
			turns = append(turns, transcriptTurn{off: line.off, number: count})
		}
		if head.SessionTurn != nil && *head.SessionTurn > 0 {
			count = *head.SessionTurn
			turns[len(turns)-1].number = count
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return turns, end
}

func cachedTurns(t *testing.T, cache *transcriptIndexCache, path string, maxLine int64, capacity int) ([]transcriptTurn, int64) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, _ := file.Stat()
	identity, err := transcriptIdentity(file, info.Size())
	if err != nil {
		t.Fatal(err)
	}
	turns, end, err := cache.turns(context.Background(), file, path, identity, info.Size(), maxLine, capacity)
	if err != nil {
		t.Fatal(err)
	}
	return turns, end
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

func requireTurns(t *testing.T, what string, cache *transcriptIndexCache, path string, capacity int) {
	t.Helper()
	want, wantEnd := referenceTurns(t, path, 2048)
	got, end := cachedTurns(t, cache, path, 2048, capacity)
	if !slices.Equal(got, want) || end != wantEnd {
		t.Fatalf("%s: turns %v end %d, want %v end %d", what, got, end, want, wantEnd)
	}
}

// TestTranscriptIndexMatchesADecodeOfEveryLine: the prefilter skips no line that starts or
// numbers a turn, over transcripts with batches, compaction numbering, over-long and unreadable
// lines.
func TestTranscriptIndexMatchesADecodeOfEveryLine(t *testing.T) {
	for seed := uint64(1); seed <= 8; seed++ {
		path := equivalenceTranscript(t, seed, 40)
		want, wantEnd := referenceTurns(t, path, 2048)
		got, end := cachedTurns(t, &transcriptIndexCache{entries: map[string]*transcriptIndexEntry{}}, path, 2048, 0)
		if !slices.Equal(got, want) || end != wantEnd || len(want) != 40 {
			t.Fatalf("seed %d: %d turns end %d, want %d turns end %d", seed, len(got), end, len(want), wantEnd)
		}
	}
}

// TestTranscriptIndexCacheFollowsTheFile: a kept table is extended by what was appended, a turn
// renumbered by an appended session_turn included; a file cut and grown again past the old end
// (a front-compaction keeps the first line) or rewritten (a reset) is indexed from the start.
// Every table equals a decode of the whole file.
func TestTranscriptIndexCacheFollowsTheFile(t *testing.T) {
	cache := &transcriptIndexCache{entries: map[string]*transcriptIndexEntry{}}
	path := equivalenceTranscript(t, 3, 10)
	requireTurns(t, "first read", cache, path, 4)

	appendLines(t, path, userLine("a new question"))
	requireTurns(t, "after a user message", cache, path, 4)
	appendLines(t, path, answerLine(90, 1, textItem("its answer, numbered by session_turn")))
	requireTurns(t, "after its numbered answer", cache, path, 4)
	appendLines(t, path, userLine("a question with no answer yet"))
	requireTurns(t, "after an unanswered question", cache, path, 4)
	appendLines(t, path, userLine("another one"))
	requireTurns(t, "after a second unanswered question", cache, path, 4)
	appendLines(t, path, `{"type":"function_call_output","call_id":"x","output":"partial`)
	requireTurns(t, "with an incomplete last line", cache, path, 4)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut := data[:lastLineEnd(data[:len(data)/2])]
	grown := append(append([]byte(nil), cut...), []byte(userLine("after the cut")+"\n"+answerLine(7, 1, textItem("x"))+"\n")...)
	for len(grown) < len(data)+100 {
		grown = append(grown, []byte(userLine("filler question past the old end")+"\n")...)
	}
	if err := os.WriteFile(path, grown, 0o644); err != nil {
		t.Fatal(err)
	}
	requireTurns(t, "cut and grown past the old end", cache, path, 4)

	if err := os.WriteFile(path, []byte(userLine("a reset transcript")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	requireTurns(t, "after a reset", cache, path, 4)
}

func lastLineEnd(data []byte) int {
	for index := len(data) - 1; index >= 0; index-- {
		if data[index] == '\n' {
			return index + 1
		}
	}
	return 0
}

// TestTranscriptIndexCacheKeepsAtMostItsCapacity: the least recently used table goes first, and a
// capacity of 0 keeps nothing.
func TestTranscriptIndexCacheKeepsAtMostItsCapacity(t *testing.T) {
	cache := &transcriptIndexCache{entries: map[string]*transcriptIndexEntry{}}
	paths := []string{equivalenceTranscript(t, 1, 3), equivalenceTranscript(t, 2, 3), equivalenceTranscript(t, 3, 3)}
	cachedTurns(t, cache, paths[0], 2048, 2)
	cachedTurns(t, cache, paths[1], 2048, 2)
	cachedTurns(t, cache, paths[0], 2048, 2)
	cachedTurns(t, cache, paths[2], 2048, 2)
	if len(cache.entries) != 2 || cache.entries[transcriptIndexKey(paths[1], 2048)] != nil || cache.entries[transcriptIndexKey(paths[0], 2048)] == nil {
		t.Fatalf("kept %d tables; want paths 0 and 2", len(cache.entries))
	}
	empty := &transcriptIndexCache{entries: map[string]*transcriptIndexEntry{}}
	cachedTurns(t, empty, paths[0], 2048, 0)
	if len(empty.entries) != 0 {
		t.Fatal("capacity 0 kept a table")
	}
}

// TestTranscriptIndexCacheUnderConcurrentReadsAndAppends: calls that share the kept table while
// a run appends turns see consistent tables (run with -race), and the last read lists the newest
// turn the file holds.
func TestTranscriptIndexCacheUnderConcurrentReadsAndAppends(t *testing.T) {
	path := equivalenceTranscript(t, 5, 5)
	settings := ptTestSettings()
	settings.IndexCacheEntries = 8
	done := make(chan struct{})
	go func() {
		defer close(done)
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		for turn := 100; turn < 160; turn++ {
			if _, err := file.WriteString(userLine("appended question") + "\n" + answerLine(turn, 1, textItem("appended answer")) + "\n"); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 30 {
				for _, arguments := range []map[string]any{{}, {"turn_part": []any{"100"}}, {"get_part": []any{"100.2"}}} {
					tool, err := NewProfileTranscriptTool(settings, TranscriptFiles{Messages: path}, nil)
					if err != nil {
						t.Error(err)
						return
					}
					if _, err := tool.ExecuteResult(context.Background(), arguments, tools.ExecutionContext{CallID: "c"}); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	readers.Wait()
	<-done
	tool, err := NewProfileTranscriptTool(settings, TranscriptFiles{Messages: path}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.ExecuteResult(context.Background(), map[string]any{}, tools.ExecutionContext{CallID: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := tools.Render(res); err != nil || !strings.Contains(out, "159.2 assistant: appended answer") {
		t.Fatalf("the last read does not list the newest turn (%v):\n%s", err, out)
	}
	requireTurns(t, "after the appends", transcriptIndexes, path, 8)
}
