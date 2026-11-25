package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/transcript"
)

// recordsSeed is one record created through the real tool before the run, in this order.
type recordsSeed struct {
	recordType string
	data       string
	match      bool // satisfies the filter ["status","open"] over keys and values
}

// recordsRunStep is one scripted provider tool call; arguments is evaluated when the
// provider is asked for the round, so a continuation can be built from persisted output.
type recordsRunStep struct {
	callID    string
	arguments func() string
}

// recordsRunStreamer answers each provider round with the next scripted call, then with a
// final assistant message.
type recordsRunStreamer struct {
	steps    []recordsRunStep
	requests int
	tool     string // function name of every scripted call; empty means records
}

func (s *recordsRunStreamer) Stream(_ context.Context, request json.RawMessage, handle responses.EventHandler) error {
	round := s.requests
	s.requests++
	var item json.RawMessage
	switch {
	case round < len(s.steps):
		step := s.steps[round]
		name := s.tool
		if name == "" {
			name = "records"
		}
		item, _ = json.Marshal(map[string]any{"type": "function_call", "call_id": step.callID, "name": name, "arguments": step.arguments()})
	case round == len(s.steps):
		item = json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`)
	default:
		return fmt.Errorf("unexpected provider round %d", round+1)
	}
	for _, event := range goldenResponseEvents(fmt.Sprintf("records-run-%d", round+1), item) {
		if err := handle(event); err != nil {
			if errors.Is(err, errTerminalResponseCommitted) {
				return nil
			}
			return err
		}
	}
	return nil
}

// persistedRecordsLines reads messages.jsonl and requires every physical line to be one JSON object.
func persistedRecordsLines(t *testing.T, journal *transcript.Journal) []map[string]json.RawMessage {
	t.Helper()
	var lines []map[string]json.RawMessage
	if err := journal.ReadLines(func(line []byte) error {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(line, &object); err != nil {
			t.Fatalf("messages.jsonl line is not one JSON object: %v\n%s", err, line)
		}
		lines = append(lines, object)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return lines
}

// persistedRecordsOutput returns the arguments and the output text of one call ID, requiring
// exactly one function_call, which messages.jsonl keeps in the output of its response.completed
// line, and exactly one function_call_output line whose output is a string.
func persistedRecordsOutput(t *testing.T, lines []map[string]json.RawMessage, callID string) (arguments, output string) {
	t.Helper()
	calls, outputs := 0, 0
	for _, line := range lines {
		var kind, id string
		_ = json.Unmarshal(line["type"], &kind)
		_ = json.Unmarshal(line["call_id"], &id)
		switch kind {
		case "function_call_output":
			if id != callID {
				continue
			}
			outputs++
			if err := json.Unmarshal(line["output"], &output); err != nil {
				t.Fatalf("call %s output is not a string: %v (%s)", callID, err, line["output"])
			}
		case "response.completed":
			var response struct {
				Output []struct {
					Type      string `json:"type"`
					CallID    string `json:"call_id"`
					Arguments string `json:"arguments"`
				} `json:"output"`
			}
			if err := json.Unmarshal(line["response"], &response); err != nil {
				t.Fatalf("response line is malformed: %v", err)
			}
			for _, item := range response.Output {
				if item.Type == "function_call" && item.CallID == callID {
					calls++
					arguments = item.Arguments
				}
			}
		}
	}
	if calls != 1 || outputs != 1 {
		t.Fatalf("call %s persisted %d function_call and %d function_call_output items, want 1 and 1", callID, calls, outputs)
	}
	return arguments, output
}

type recordsRow struct {
	ref  string
	etag string
	data map[string]any
}

// decodeRecordsList splits a list result into its head object and one decoded row per body line.
func decodeRecordsList(t *testing.T, output string) (head map[string]json.RawMessage, rows []recordsRow) {
	t.Helper()
	headText, body, _ := strings.Cut(output, "\n")
	if err := json.Unmarshal([]byte(headText), &head); err != nil {
		t.Fatalf("result head %q is not a JSON object: %v", headText, err)
	}
	if body == "" {
		return head, nil
	}
	for _, line := range strings.Split(body, "\n") {
		ref, rest, ok := strings.Cut(line, " e:")
		etag, payload, ok2 := strings.Cut(rest, " ")
		if !ok || !ok2 {
			t.Fatalf("row %q is not \"<ref> e:<etag> <json>\"", line)
		}
		row := recordsRow{ref: ref, etag: etag}
		if err := json.Unmarshal([]byte(payload), &row.data); err != nil {
			t.Fatalf("row payload of %s is not a JSON object: %v\n%s", ref, err, payload)
		}
		rows = append(rows, row)
	}
	return head, rows
}

func TestRunnerNativeRecordsPersistsBoundedDefaultFilterContinuationAndRefusal(t *testing.T) {
	root := filepath.Join(t.TempDir(), "records")
	settings := sessionfs.NativeRecordsSettings{
		StorageDir: root, MaxTypes: 4, MaxRecordsPerType: 10, MaxTotalRecords: 20,
		MaxRecordBytes: 10_000, MaxTotalBytes: 50_000, ListLimit: 2, MaxListLimit: 4, DefaultListPerType: 2,
		MaxListBytes: 10_000, MaxScanRecords: 20, MaxScanBytes: 50_000,
		MaxFilterFields: 4, MaxFilterDepth: 4, MaxJSONDepth: 8, MaxQueryBytes: 1024,
		MaxCursors: 8, CursorTTLMS: 60_000, MaxCursorBytes: 10_000,
	}
	tool, err := native.NewRecordsTool(settings, native.NewRecordsStore(root))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	// Eight records, more than the page of two, over three types. "status" is a key and "open" a
	// value; decoys satisfy only one term. Index 3 carries quote, newline, backslash, markup and
	// non-ASCII text that must survive the transcript; index 7 matches only ignoring case.
	seeds := []recordsSeed{
		{"note", `{"status":"open","title":"first open note"}`, true},
		{"task", `{"status":"closed","title":"decoy key only"}`, false},
		{"idea", `{"state":"open","title":"decoy value only"}`, false},
		{"task", `{"status":"open","text":"say \"hi\"\nsecond line \\ <b>&</b> é \u2028 end"}`, true},
		{"note", `{"status":"open","n":4}`, true},
		{"idea", `{"status":"open","n":5}`, true},
		{"task", `{"status":"done","n":6}`, false},
		{"note", `{"Status":"OPEN"}`, true},
	}
	refs := make([]string, len(seeds))
	for i, seed := range seeds {
		arguments, _ := json.Marshal(map[string]any{"action": "create", "type": seed.recordType, "data": json.RawMessage(seed.data)})
		call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": fmt.Sprintf("seed-%d", i), "name": "records", "arguments": string(arguments)})
		raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{CallID: fmt.Sprintf("seed-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(item.Output, "\n")
		var created struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal([]byte(head), &created); err != nil || created.Ref == "" {
			t.Fatalf("seed %d create result %q has no ref (%v)", i, item.Output, err)
		}
		refs[i] = created.Ref
	}
	// Seed 0 is updated by the first call of the run, which makes it the most recently updated
	// note although it was created first; the typed list keeps its creation order.
	seeds[0].data = `{"status":"open","title":"first open note","rev":2}`

	store, journal, _ := newTestStore(t, transcript.ResponseMetadataFull)
	// continuation reads the actual persisted result of an earlier call and returns its next
	// object exactly as the model would see it.
	continuation := func(previousCallID string) func() string {
		return func() string {
			// Only the output is persisted while the turn is running; the calls follow it.
			var output string
			found := 0
			for _, line := range persistedRecordsLines(t, journal) {
				var kind, id string
				_ = json.Unmarshal(line["type"], &kind)
				_ = json.Unmarshal(line["call_id"], &id)
				if kind == "function_call_output" && id == previousCallID {
					found++
					if err := json.Unmarshal(line["output"], &output); err != nil {
						t.Errorf("output of %s is not a string: %v", previousCallID, err)
						return "{}"
					}
				}
			}
			if found != 1 {
				t.Errorf("%d persisted outputs of %s to continue from, want 1", found, previousCallID)
				return "{}"
			}
			head, _ := decodeRecordsList(t, output)
			if len(head["next"]) == 0 {
				t.Errorf("result of %s has no next to continue: %s", previousCallID, output)
				return "{}"
			}
			return string(head["next"])
		}
	}
	literal := func(arguments string) func() string { return func() string { return arguments } }
	streamer := &recordsRunStreamer{steps: []recordsRunStep{
		{"call-update", func() string {
			arguments, _ := json.Marshal(map[string]any{"action": "update", "ref": refs[0], "data": json.RawMessage(seeds[0].data)})
			return string(arguments)
		}},
		{"call-default", literal(`{}`)},
		{"call-default-2", continuation("call-default")},
		{"call-default-3", continuation("call-default-2")},
		{"call-filter-1", literal(`{"action":"list","type":"note","filter":["status","open"]}`)},
		{"call-filter-2", continuation("call-filter-1")},
		{"call-removed-action", literal(`{"action":"search","filter":["status","open"]}`)},
		{"call-removed-key", literal(`{"action":"list","type":"note","query":"open"}`)},
		{"call-untyped-list", literal(`{"action":"list"}`)},
	}}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), json.RawMessage(`"list records"`), RunOptions{
		TurnID:        "records-persisted",
		ToolCatalog:   catalog,
		MaxToolRounds: len(streamer.steps),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if streamer.requests != len(streamer.steps)+1 {
		t.Fatalf("provider requests = %d, want %d", streamer.requests, len(streamer.steps)+1)
	}

	lines := persistedRecordsLines(t, journal)
	decode := func(callID string) (arguments string, head map[string]json.RawMessage, rows []recordsRow) {
		arguments, output := persistedRecordsOutput(t, lines, callID)
		head, rows = decodeRecordsList(t, output)
		if _, failed := head["error"]; failed {
			t.Fatalf("%s returned an error instead of a list: %s", callID, output)
		}
		return arguments, head, rows
	}
	// wantPage requires exactly these seeds, in this order, with their payloads intact and no
	// decoy; a next head must be the plain continuation of the list.
	wantPage := func(callID string, rows []recordsRow, indexes ...int) {
		t.Helper()
		if len(rows) != len(indexes) {
			t.Fatalf("%s returned %d rows, want %d", callID, len(rows), len(indexes))
		}
		for position, index := range indexes {
			var want map[string]any
			if err := json.Unmarshal([]byte(seeds[index].data), &want); err != nil {
				t.Fatal(err)
			}
			if rows[position].ref != refs[index] || !reflect.DeepEqual(rows[position].data, want) {
				t.Fatalf("%s row %d = %s %v, want %s %v", callID, position, rows[position].ref, rows[position].data, refs[index], want)
			}
			if len(rows[position].etag) != 8 {
				t.Fatalf("%s row %d etag %q is not 8 characters", callID, position, rows[position].etag)
			}
		}
	}
	// wantNext requires the head to hold only next, with a cursor and exactly the other keys
	// named (none for the overview, whose next is only the cursor).
	wantNext := func(callID string, head map[string]json.RawMessage, wantPresent bool, others map[string]string) {
		t.Helper()
		next, present := head["next"]
		wantKeys := 0
		if wantPresent {
			wantKeys = 1
		}
		if present != wantPresent || len(head) != wantKeys {
			t.Fatalf("%s head keys = %v, want next present = %v and nothing else", callID, head, wantPresent)
		}
		if !present {
			return
		}
		var object map[string]any
		if err := json.Unmarshal(next, &object); err != nil {
			t.Fatal(err)
		}
		cursor, _ := object["cursor"].(string)
		if len(object) != len(others)+1 || cursor == "" {
			t.Fatalf("%s next = %s, want the cursor and %v", callID, next, others)
		}
		for key, want := range others {
			if object[key] != want {
				t.Fatalf("%s next = %s, want %s %q", callID, next, key, want)
			}
		}
	}
	typedNote := map[string]string{"action": "list", "type": "note"}

	arguments, updated := persistedRecordsOutput(t, lines, "call-update")
	if strings.Contains(updated, `"error"`) || !strings.Contains(arguments, `"action":"update"`) {
		t.Fatalf("update call arguments = %s", arguments)
	}

	// A bare {} is the overview: per type (ascending) the two most recently updated records,
	// newest update first (note 0 was just updated), paged by the page size of 2 of 6 rows. Its
	// next carries only the cursor and is sent back unchanged; the last page has none.
	arguments, head, rows := decode("call-default")
	if arguments != `{}` {
		t.Fatalf("default call arguments = %s", arguments)
	}
	wantPage("call-default", rows, 5, 2)
	// Only the initial overview also counts every record of each type, beyond the cap of two.
	if totals := string(head["totals"]); totals != `{"idea":2,"note":3,"task":3}` {
		t.Fatalf("call-default totals = %s, want idea 2, note 3, task 3", totals)
	}
	delete(head, "totals")
	wantNext("call-default", head, true, nil)

	firstNext := head["next"]
	arguments, head, rows = decode("call-default-2")
	if arguments != string(firstNext) {
		t.Fatalf("second overview page was asked with %s, want the first page's next unchanged", arguments)
	}
	wantPage("call-default-2", rows, 0, 7)
	wantNext("call-default-2", head, true, nil)

	secondNext := head["next"]
	arguments, head, rows = decode("call-default-3")
	if arguments != string(secondNext) {
		t.Fatalf("third overview page was asked with %s, want the second page's next unchanged", arguments)
	}
	wantPage("call-default-3", rows, 6, 3)
	wantNext("call-default-3", head, false, nil)

	// The typed filter call matches "status" as a key and "open" as a value among notes; its
	// continuation is the previous next, unchanged, with action, type and cursor.
	arguments, head1, rows1 := decode("call-filter-1")
	if arguments != `{"action":"list","type":"note","filter":["status","open"]}` {
		t.Fatalf("filter call arguments = %s", arguments)
	}
	wantPage("call-filter-1", rows1, 7, 4)
	wantNext("call-filter-1", head1, true, typedNote)

	arguments, head2, rows2 := decode("call-filter-2")
	if arguments != string(head1["next"]) {
		t.Fatalf("second page was asked with %s, want the first page's next %s unchanged", arguments, head1["next"])
	}
	wantPage("call-filter-2", rows2, 0)
	wantNext("call-filter-2", head2, false, nil)

	// Over the pages every matching note appears once and nothing else does.
	seen := map[string]int{}
	for _, row := range append(append([]recordsRow{}, rows1...), rows2...) {
		seen[row.ref]++
	}
	for index, seed := range seeds {
		want := 0
		if seed.match && seed.recordType == "note" {
			want = 1
		}
		if seen[refs[index]] != want {
			t.Fatalf("seed %d (%s) appeared %d times over the filtered pages, want %d", index, seed.data, seen[refs[index]], want)
		}
	}

	// Removed forms are refused with a structured error and no rows, never turned into a list.
	for callID, want := range map[string]string{
		"call-removed-action": `"error":"validation_failed"`,
		"call-removed-key":    `"error":"invalid_query"`,
		"call-untyped-list":   `"error":"validation_failed"`,
	} {
		_, output := persistedRecordsOutput(t, lines, callID)
		var refusal map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSuffix(output, "\n")), &refusal); err != nil {
			t.Fatalf("%s output is not one JSON object: %v\n%s", callID, err, output)
		}
		if !strings.Contains(output, want) || strings.Contains(strings.TrimSuffix(output, "\n"), "\n") || strings.Contains(output, refs[0]) {
			t.Fatalf("%s output = %s, want a refusal with %s and no records", callID, output, want)
		}
	}
}
