package session

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

// newMetaSleepCatalog is a "sleep" tool (the calls of parallelCallsStreamer) whose result carries
// UI-only tool metadata, with characters json.Marshal would escape.
func newMetaSleepCatalog(t *testing.T) *tools.Catalog {
	t.Helper()
	schema := json.RawMessage(`{"type":"object","properties":{"ms":{"type":"integer"}},"required":["ms"],"additionalProperties":false}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{{
		Definition: tools.Definition{ID: "native.sleep", Source: "native", Name: "sleep", Description: "Sleep.", InputSchema: schema},
		Validator:  validator,
		ExecuteResult: func(ctx context.Context, args map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			milliseconds, _ := args["ms"].(json.Number).Int64()
			select {
			case <-time.After(time.Duration(milliseconds) * time.Millisecond):
			case <-ctx.Done():
				return tools.Result{}, ctx.Err()
			}
			summary := "slept <" + execution.CallID + "> & woke"
			return tools.Result{
				Body: "done",
				Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "done", Summary: summary, MS: milliseconds, Tags: []string{"t1"}},
				V1:   &tools.ResultOptions{Status: tools.StatusOK, Summary: summary, Content: &tools.Content{Encoding: "utf8", Text: "done"}},
			}, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

// functionCallOutputLines are the persisted function_call_output records, in journal order.
func functionCallOutputLines(t *testing.T, journal *transcript.Journal) [][]byte {
	t.Helper()
	var lines [][]byte
	if err := journal.ReadLines(func(line []byte) error {
		if strings.Contains(string(line), `"type":"function_call_output"`) {
			lines = append(lines, append([]byte(nil), line...))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return lines
}

// persistedToolMeta decodes the __agent_meta.tool of a record; nil when it has none.
func persistedToolMeta(t *testing.T, line []byte) *transcript.ToolMeta {
	t.Helper()
	var record struct {
		Meta *struct {
			Tool *transcript.ToolMeta `json:"tool"`
		} `json:"__agent_meta"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatal(err)
	}
	if record.Meta == nil {
		return nil
	}
	if record.Meta.Tool == nil {
		t.Fatalf("record has __agent_meta without tool: %s", line)
	}
	return record.Meta.Tool
}

type publishedMeta struct {
	callID string
	item   json.RawMessage
	meta   *transcript.ToolMeta
}

func TestRunnerPersistsToolMetaByPersistenceChoice(t *testing.T) {
	cases := []struct {
		name     string
		metadata *transcript.MetadataPreferences
		wantMeta bool
	}{
		{name: "tool_results on", metadata: &transcript.MetadataPreferences{ToolResults: true, MaxBytes: transcript.DefaultMetaMaxBytes}, wantMeta: true},
		{name: "tool_results off", metadata: &transcript.MetadataPreferences{MaxBytes: transcript.DefaultMetaMaxBytes}},
		{name: "no metadata", metadata: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			streamer := parallelCallsStreamer(t, []int{80, 5})
			store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var plain []string
			var withMeta []publishedMeta
			if _, err := runner.Run(context.Background(), json.RawMessage(`"run two"`), RunOptions{
				ToolCatalog:          newMetaSleepCatalog(t),
				MaxToolRounds:        2,
				MaxParallelToolCalls: 4,
				Metadata:             tc.metadata,
				OnToolResult: func(item json.RawMessage) {
					mu.Lock()
					defer mu.Unlock()
					plain = append(plain, functionCallID(item))
				},
				OnToolResultWithMeta: func(item json.RawMessage, meta *transcript.ToolMeta) {
					mu.Lock()
					defer mu.Unlock()
					withMeta = append(withMeta, publishedMeta{callID: functionCallID(item), item: item, meta: meta})
					if meta != nil {
						// The callback owns its copy: changing it reaches nothing else.
						meta.Tags[0], meta.Summary = "changed", "changed"
					}
				},
			}); err != nil {
				t.Fatalf("Run() error = %v", err)
			}

			// Live: both callbacks, in completion order, each with a clean item; the metadata
			// comes whatever the transcript keeps.
			if want := []string{"call-1", "call-0"}; !reflect.DeepEqual(plain, want) {
				t.Fatalf("OnToolResult order = %v, want %v", plain, want)
			}
			if len(withMeta) != 2 {
				t.Fatalf("OnToolResultWithMeta calls = %d, want 2", len(withMeta))
			}
			for index, got := range withMeta {
				if got.callID != plain[index] || strings.Contains(string(got.item), transcript.MetaField) {
					t.Fatalf("published %d = %s %s", index, got.callID, got.item)
				}
				if got.meta == nil || got.meta.V != 1 || !got.meta.OK || got.meta.Status != "ok" || got.meta.State != "done" {
					t.Fatalf("published %d meta = %+v", index, got.meta)
				}
			}

			lines := functionCallOutputLines(t, journal)
			if len(lines) != 2 {
				t.Fatalf("persisted outputs = %d, want 2", len(lines))
			}
			for index, line := range lines {
				callID := fmt.Sprintf("call-%d", index)
				meta := persistedToolMeta(t, line)
				if !tc.wantMeta {
					if meta != nil {
						t.Fatalf("record %s has tool meta: %s", callID, line)
					}
					continue
				}
				if !strings.HasSuffix(string(line), "}}}") || !strings.Contains(string(line), `,"`+transcript.MetaField+`":{"tool":{`) {
					t.Fatalf("tool meta is not the trailing member: %s", line)
				}
				want := "slept <" + callID + "> & woke"
				if meta == nil || meta.Summary != want || !reflect.DeepEqual(meta.Tags, []string{"t1"}) {
					t.Fatalf("record %s tool meta = %+v (callback changes must not reach it)", callID, meta)
				}
				if dropped, err := transcript.DropTrailingMeta(line); err != nil || strings.Contains(string(dropped), transcript.MetaField) {
					t.Fatalf("DropTrailingMeta = %s, %v", dropped, err)
				}
			}
			items, err := store.ReadInputItems()
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range items {
				if strings.Contains(string(item), transcript.MetaField) {
					t.Fatalf("read input item carries meta: %s", item)
				}
			}
			for _, request := range streamer.requests {
				if strings.Contains(string(request), transcript.MetaField) {
					t.Fatalf("provider request carries meta: %s", request)
				}
			}
		})
	}
}

// A placeholder (a call deferred behind a user-decision tool) is published after the round is
// persisted, with the metadata of its failure.
func TestRunnerPublishesDeferredPlaceholderWithToolMeta(t *testing.T) {
	schema := json.RawMessage(`{"type":"object"}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{
		{
			Definition: tools.Definition{ID: "native.lookup", Source: "native", Name: "lookup", InputSchema: schema},
			Validator:  validator,
			Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
				return "unexpected execution", nil
			},
		},
		{
			Definition:           tools.Definition{ID: "native.request_draft", Source: "native", Name: "request_draft", InputSchema: schema},
			Validator:            validator,
			RequiresUserDecision: true,
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{
					Body: "accepted",
					Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, Summary: "draft accepted"},
					V1:   &tools.ResultOptions{Status: tools.StatusOK, Summary: "draft accepted"},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	callEvent := func(index int, callID, name string) responses.Event {
		item := fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":%q,"arguments":"{}"}`, callID, name)
		return responses.Event{Type: "response.output_item.done", Raw: json.RawMessage(fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, index, item))}
	}
	streamer := &multiRoundStreamer{rounds: [][]responses.Event{
		{
			callEvent(0, "call-lookup", "lookup"),
			callEvent(1, "call-draft", "request_draft"),
			{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"resp-calls","status":"completed","output":[]}}`)},
		},
		{
			{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`)},
			{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"resp-final","status":"completed","output":[]}}`)},
		},
	}}
	store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	var published []publishedMeta
	var plain []string
	if _, err := runner.Run(context.Background(), json.RawMessage(`"draft"`), RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 2,
		// Off: the live metadata comes all the same (E-D188).
		Metadata:     &transcript.MetadataPreferences{MaxBytes: transcript.DefaultMetaMaxBytes},
		OnToolResult: func(item json.RawMessage) { plain = append(plain, functionCallID(item)) },
		OnToolResultWithMeta: func(item json.RawMessage, meta *transcript.ToolMeta) {
			published = append(published, publishedMeta{callID: functionCallID(item), item: item, meta: meta})
		},
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if want := []string{"call-draft", "call-lookup"}; !reflect.DeepEqual(plain, want) {
		t.Fatalf("OnToolResult = %v, want %v", plain, want)
	}
	if len(published) != 2 || published[0].callID != "call-draft" || published[1].callID != "call-lookup" {
		t.Fatalf("OnToolResultWithMeta = %+v", published)
	}
	if meta := published[0].meta; meta == nil || meta.Summary != "draft accepted" || !meta.OK {
		t.Fatalf("decision meta = %+v", meta)
	}
	want := &transcript.ToolMeta{V: 1, OK: false, Code: "user_decision_required", Status: "error",
		Summary: "This call was not executed because a user-decision tool in the same response must be resolved first; re-plan after its result."}
	if !reflect.DeepEqual(published[1].meta, want) {
		t.Fatalf("placeholder meta = %+v, want %+v", published[1].meta, want)
	}
	for _, line := range functionCallOutputLines(t, journal) {
		if persistedToolMeta(t, line) != nil {
			t.Fatalf("tool_results off persisted meta: %s", line)
		}
	}
}

// A call without an output of its own gets a failure that keeps <, > and & as they are, with
// the metadata of that failure; a limit refusal persists it, a repair writes none.
func TestMissingToolOutputMetaAndRefusalPersistence(t *testing.T) {
	summary := "Stopped <early> & cleanly"
	output, meta, err := missingToolOutput(tools.ResultFormatV1, "call-x", "tool_round_limit", summary)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(output), `\u003c`) || strings.Contains(string(output), `\u0026`) || !strings.Contains(string(output), "<early> & cleanly") {
		t.Fatalf("output is HTML-escaped: %s", output)
	}
	if want := (&tools.ToolMeta{V: 1, OK: false, Code: "tool_round_limit", Status: tools.StatusError, Summary: summary}); !reflect.DeepEqual(meta, want) {
		t.Fatalf("meta = %+v, want %+v", meta, want)
	}

	calls := []json.RawMessage{
		json.RawMessage(`{"type":"function_call","call_id":"call-a","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"call-b","name":"lookup","arguments":"{}"}`),
	}
	store, journal, _ := newTestStore(t, transcript.ResponseMetadataMinimal)
	prefs := &transcript.MetadataPreferences{ToolResults: true, MaxBytes: transcript.DefaultMetaMaxBytes}
	runner, err := NewRunner(store, &multiRoundStreamer{}, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	options := RunOptions{ToolCatalog: newMetaSleepCatalog(t), MaxToolRounds: 1, Metadata: prefs}
	if err := runner.enforceToolLimits(calls, 1, 0, nil, options, func() error { return nil }); err == nil {
		t.Fatal("enforceToolLimits() error = nil, want the round limit")
	}
	lines := functionCallOutputLines(t, journal)
	if len(lines) != 2 {
		t.Fatalf("persisted = %d, want 2", len(lines))
	}
	for _, line := range lines {
		got := persistedToolMeta(t, line)
		if got == nil || got.OK || got.Code != "tool_round_limit" || got.Status != "error" || !strings.Contains(got.Summary, "1-round limit") {
			t.Fatalf("refusal tool meta = %+v in %s", got, line)
		}
	}

	// A repair answers the calls left without a result and writes no metadata.
	dir := t.TempDir()
	repairJournal, err := transcript.NewJournal(filepath.Join(dir, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	repairStore, err := transcript.NewTurnStore(repairJournal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20, ResponseMetadata: transcript.ResponseMetadataMinimal})
	if err != nil {
		t.Fatal(err)
	}
	if err := repairJournal.Append([]byte(`{"type":"function_call","call_id":"call-open","name":"read","arguments":"{}"}`)); err != nil {
		t.Fatal(err)
	}
	if err := repairPendingToolCalls(repairStore, repairStore.NewInputHistory()); err != nil {
		t.Fatal(err)
	}
	repaired := functionCallOutputLines(t, repairJournal)
	if len(repaired) != 1 || strings.Contains(string(repaired[0]), transcript.MetaField) || !strings.Contains(string(repaired[0]), "tool_result_missing") {
		t.Fatalf("repaired = %s", repaired)
	}
}
