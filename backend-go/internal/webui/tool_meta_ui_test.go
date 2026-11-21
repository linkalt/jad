package webui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

// toolOutputRecord is a function_call_output record of call c1 with output (a JSON string or
// array) and, when tool is not empty, the __agent_meta.tool object tool.
func toolOutputRecord(t *testing.T, output any, tool string) json.RawMessage {
	t.Helper()
	record := map[string]any{"type": "function_call_output", "call_id": "c1", "output": output}
	if tool != "" {
		record[transcript.MetaField] = json.RawMessage(`{"tool":` + tool + `}`)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// persistedToolResult is the part NormalizeTranscript makes of raw.
func persistedToolResult(t *testing.T, raw json.RawMessage) Part {
	t.Helper()
	messages, err := NormalizeTranscript([]TranscriptRecord{{Offset: 0, Prefix: "o", Raw: raw}})
	if err != nil || len(messages) != 1 || len(messages[0].Parts) != 1 {
		t.Fatalf("NormalizeTranscript(%s) = %+v, %v; want one part", raw, messages, err)
	}
	return messages[0].Parts[0]
}

// liveToolResult is the part the live run projects of raw with meta.
func liveToolResult(t *testing.T, raw json.RawMessage, meta *transcript.ToolMeta) Part {
	t.Helper()
	part, ok := NewStreamingRun("turn", "now").ProjectToolResultWithMeta(raw, meta)
	if !ok {
		t.Fatalf("ProjectToolResultWithMeta(%s) refused the item", raw)
	}
	return part
}

// TestToolResultStatusIsMetaFirst: a result's __agent_meta.tool (or the meta the live run
// passes) decides its status whatever its text says, multi-part results included; without
// one the v1 status line, then the head of a failed v2 result, decide, else it is unknown.
func TestToolResultStatusIsMetaFirst(t *testing.T) {
	mcpError := []map[string]string{{"type": "input_text", "text": mcpToolErrorText}}
	plainParts := []map[string]string{{"type": "input_text", "text": "image could not be read"}}
	for _, test := range []struct {
		name   string
		output any
		tool   string
		want   string
		// live is the status of the live projection when it differs (MCP array rule).
		live string
	}{
		{name: "v2 ok meta", output: "done", tool: `{"v":1,"ok":true}`, want: "success"},
		{name: "v2 failed meta", output: "done", tool: `{"v":1,"ok":false,"code":"x"}`, want: "error"},
		{name: "meta beats v1 ok line", output: `{"id":"c1","status":"ok"}` + "\nbody", tool: `{"v":1,"ok":false}`, want: "error"},
		{name: "meta beats v1 error line", output: `{"id":"c1","status":"error"}`, tool: `{"v":1,"ok":true}`, want: "success"},
		{name: "multi-part failed meta", output: plainParts, tool: `{"v":1,"ok":false,"code":"image_unreadable"}`, want: "error"},
		{name: "multi-part ok meta beats MCP text", output: mcpError, tool: `{"v":1,"ok":true}`, want: "success"},
		{name: "unreadable meta falls back", output: `{"error":"boom"}`, tool: `{"v":2,"ok":true}`, want: "error"},
		{name: "v1 ok line", output: `{"id":"c1","status":"ok"}` + "\nbody", want: "success"},
		{name: "v1 error line", output: `{"id":"c1","status":"error"}`, want: "error"},
		{name: "v2 error head", output: `{"error":"not_found"}` + "\nno such file", want: "error"},
		{name: "v2 exit head", output: `{"exit":2,"ms":5}` + "\nout", want: "error"},
		{name: "v2 signal head", output: `{"signal":"SIGKILL"}`, want: "error"},
		{name: "v2 exit zero head", output: `{"exit":0,"ms":5}` + "\nout", want: "unknown"},
		{name: "v2 null error head", output: `{"error":null,"signal":""}`, want: "unknown"},
		{name: "v2 empty error head", output: `{"error":false,"signal":{},"exit":"0"}`, want: "unknown"},
		{name: "plain text", output: "hello", want: "unknown"},
		{name: "MCP error parts without meta", output: mcpError, want: "unknown", live: "error"},
		{name: "plain parts without meta", output: plainParts, want: "unknown", live: "success"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := toolOutputRecord(t, test.output, test.tool)
			if got := persistedToolResult(t, raw).Status; got != test.want {
				t.Errorf("persisted status = %q, want %q", got, test.want)
			}
			live := test.want
			if test.live != "" {
				live = test.live
			}
			if got := liveToolResult(t, raw, nil).Status; got != live {
				t.Errorf("live status = %q, want %q", got, live)
			}
		})
	}
}

// TestLiveToolResultMetaArgumentBeatsTheRecord: the meta the runner passes is the one the
// live part follows, ahead of any the item carries.
func TestLiveToolResultMetaArgumentBeatsTheRecord(t *testing.T) {
	raw := toolOutputRecord(t, []map[string]string{{"type": "input_text", "text": mcpToolErrorText}}, `{"v":1,"ok":false}`)
	part := liveToolResult(t, raw, &transcript.ToolMeta{V: 1, OK: true, State: "running", Agent: "explore"})
	if part.Status != "success" || part.SubagentMeta == nil || part.SubagentMeta.State != "running" {
		t.Fatalf("part = %+v, want success with the passed subagent meta", part)
	}
	if part := liveToolResult(t, toolOutputRecord(t, "done", ""), &transcript.ToolMeta{V: 1, OK: false}); part.Status != "error" {
		t.Fatalf("status = %q, want error from the passed meta", part.Status)
	}
}

// TestSubagentToolMetaStaysOnTheServer: the subagent facts of a result's metadata are kept
// on the part (Tags copied) but never marshaled, so the host transcript path stays on the
// server; a result whose metadata names none of them gets none.
func TestSubagentToolMetaStaysOnTheServer(t *testing.T) {
	const hostPath = "/home/someone/.jad/sessions/secret-child/messages.jsonl"
	tool := `{"v":1,"ok":true,"state":"done","agent":"explore","transcript":"` + hostPath + `","truncated":true,"tags":["a","b"],"code":"c"}`
	meta := transcript.DecodeMeta(json.RawMessage(`{"tool":` + tool + `}`)).Tool
	if meta == nil {
		t.Fatal("tool meta did not decode")
	}
	raw := toolOutputRecord(t, "the answer", tool)
	want := &SubagentToolMeta{Agent: "explore", Transcript: hostPath, State: "done", Code: "c", Truncated: true, Tags: []string{"a", "b"}}
	for name, part := range map[string]Part{"persisted": persistedToolResult(t, raw), "live": liveToolResult(t, raw, meta)} {
		if !reflect.DeepEqual(part.SubagentMeta, want) {
			t.Fatalf("%s SubagentMeta = %+v, want %+v", name, part.SubagentMeta, want)
		}
		encoded, err := json.Marshal(Message{ID: "m", Parts: []Part{part}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "secret-child") || strings.Contains(string(encoded), "explore") {
			t.Fatalf("%s part leaks its subagent meta: %s", name, encoded)
		}
	}
	meta.Tags[0] = "changed"
	if part := liveToolResult(t, raw, meta); part.SubagentMeta.Tags[0] != "changed" {
		t.Fatalf("tags = %v, want the passed ones", part.SubagentMeta.Tags)
	}
	part := liveToolResult(t, raw, meta)
	meta.Tags[0] = "again"
	if part.SubagentMeta.Tags[0] != "changed" {
		t.Fatal("SubagentMeta shares its tags with the meta it came from")
	}
	for _, plain := range []string{`{"v":1,"ok":true}`, `{"v":1,"ok":false,"status":"error","summary":"s","ms":3,"model":"m"}`} {
		if part := persistedToolResult(t, toolOutputRecord(t, "x", plain)); part.SubagentMeta != nil {
			t.Fatalf("meta %s gave SubagentMeta %+v, want none", plain, part.SubagentMeta)
		}
	}
}

// TestSubagentCallOfReadsSubagentMeta: with SubagentMeta the call's facts come from it alone
// (E-D191: only queued or running is handed off; an ended result omits the child's last
// text when it was cut or failed with any code but subagent_timeout), the agent falling back
// to the call's arguments; without it the result's information is read as before.
func TestSubagentCallOfReadsSubagentMeta(t *testing.T) {
	information := renderedSubagentResult(t, []tools.Information{{Key: "agent", Value: "legacy"}, {Key: "state", Value: "running"}, {Key: "tags", Value: []string{"old"}}}, "")
	for _, test := range []struct {
		name      string
		meta      *SubagentToolMeta
		arguments string
		want      SubagentCall
	}{
		{name: "queued", meta: &SubagentToolMeta{Agent: "explore", State: "queued"}, want: SubagentCall{Agent: "explore", OmitsLastText: true, HandedOff: true}},
		{name: "running", meta: &SubagentToolMeta{Agent: "explore", State: "running", Transcript: "/t"}, want: SubagentCall{Agent: "explore", Transcript: "/t", OmitsLastText: true, HandedOff: true}},
		{name: "done uncut", meta: &SubagentToolMeta{Agent: "explore", State: "done"}, want: SubagentCall{Agent: "explore"}},
		{name: "done cut", meta: &SubagentToolMeta{Agent: "explore", State: "done", Truncated: true}, want: SubagentCall{Agent: "explore", OmitsLastText: true}},
		{name: "stopped", meta: &SubagentToolMeta{Agent: "explore", State: "stopped"}, want: SubagentCall{Agent: "explore"}},
		{name: "timed out", meta: &SubagentToolMeta{Agent: "explore", State: "timed_out", Code: "subagent_timeout"}, want: SubagentCall{Agent: "explore"}},
		{name: "timed out cut", meta: &SubagentToolMeta{Agent: "explore", State: "timed_out", Code: "subagent_timeout", Truncated: true}, want: SubagentCall{Agent: "explore", OmitsLastText: true}},
		{name: "lost", meta: &SubagentToolMeta{Agent: "explore", State: "lost", Code: "subagent_lost"}, want: SubagentCall{Agent: "explore", OmitsLastText: true}},
		{name: "failed", meta: &SubagentToolMeta{Agent: "explore", State: "failed", Code: "subagent_failed"}, want: SubagentCall{Agent: "explore", OmitsLastText: true}},
		{name: "pre-run refusal", meta: &SubagentToolMeta{Code: "unknown_agent"}, arguments: `{"agent":" planner "}`, want: SubagentCall{Agent: "planner", OmitsLastText: true}},
		{name: "tags", meta: &SubagentToolMeta{Agent: "explore", State: "done", Tags: []string{"x", "y"}}, want: SubagentCall{Agent: "explore", Tags: []string{"x", "y"}}},
		{name: "agent from arguments", meta: &SubagentToolMeta{State: "running"}, arguments: `{"agent":"planner"}`, want: SubagentCall{Agent: "planner", OmitsLastText: true, HandedOff: true}},
		{name: "legacy information", arguments: `{"agent":"planner"}`, want: SubagentCall{Agent: "legacy", OmitsLastText: true, HandedOff: true, Tags: []string{"old"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			arguments := test.arguments
			if arguments == "" {
				arguments = "{}"
			}
			message := toolMessage("subagent", arguments, information)
			message.Parts[1].SubagentMeta = test.meta
			call, ok := SubagentCallOf(message.Parts[0], message.Parts[1])
			if !ok {
				t.Fatal("not a subagent call")
			}
			test.want.CallID = "c1"
			if !reflect.DeepEqual(call, test.want) {
				t.Fatalf("call = %+v, want %+v", call, test.want)
			}
		})
	}
	meta := &SubagentToolMeta{State: "done", Tags: []string{"x"}}
	message := toolMessage("subagent", "{}", "")
	message.Parts[1].SubagentMeta = meta
	call, _ := SubagentCallOf(message.Parts[0], message.Parts[1])
	call.Tags[0] = "changed"
	if meta.Tags[0] != "x" {
		t.Fatal("SubagentCallOf shares its tags with the part's meta")
	}
}

// TestAsyncConversationWireJSON: an async wait's release record reaches the browser as the
// part's camelCase conversation field (wait-controls.ts AsyncWaitReleaseRecord), the message
// trimmed and a zero time kept, from the persisted record and the live run alike; a record
// without a reason, or no record, adds nothing.
func TestAsyncConversationWireJSON(t *testing.T) {
	zero, remaining := int64(0), int64(4500)
	for _, test := range []struct {
		name         string
		conversation *transcript.AsyncConversation
		tool         string
		want         string
	}{
		{
			name:         "every field",
			conversation: &transcript.AsyncConversation{Reason: "user_released_wait", Message: "  stop now \n", ElapsedMS: &zero, RemainingMS: &remaining},
			tool:         `{"v":1,"ok":true,"conversation":{"reason":"user_released_wait","message":"  stop now \n","elapsed_ms":0,"remaining_ms":4500}}`,
			want:         `{"reason":"user_released_wait","message":"stop now","elapsedMs":0,"remainingMs":4500}`,
		},
		{
			name:         "blank message and no times",
			conversation: &transcript.AsyncConversation{Reason: "user_released_wait", Message: " \t "},
			tool:         `{"v":1,"ok":true,"conversation":{"reason":"user_released_wait","message":" \t "}}`,
			want:         `{"reason":"user_released_wait"}`,
		},
		{name: "no conversation", tool: `{"v":1,"ok":true}`},
		{name: "no reason", conversation: &transcript.AsyncConversation{Message: "m"}, tool: `{"v":1,"ok":true,"conversation":{"message":"m"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := toolOutputRecord(t, "released", test.tool)
			live := liveToolResult(t, raw, &transcript.ToolMeta{V: 1, OK: true, Conversation: test.conversation})
			for name, part := range map[string]Part{"persisted": persistedToolResult(t, raw), "live": live} {
				encoded, err := json.Marshal(part)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				if got := string(fields["conversation"]); got != test.want {
					t.Fatalf("%s conversation = %s, want %s (part %s)", name, got, test.want, encoded)
				}
			}
			if test.conversation != nil && test.conversation.ElapsedMS != nil {
				*test.conversation.ElapsedMS = 99
				if *live.AsyncConversation.ElapsedMS != 0 {
					t.Fatal("AsyncConversation shares its times with the meta it came from")
				}
			}
		})
	}
}

// TestSubagentStepResultsKeepTheirConversation: a child's async result in a subagent step
// keeps its release record and meta-first status.
func TestSubagentStepResultsKeepTheirConversation(t *testing.T) {
	builder := NewSubagentBuilder("explore", SubagentLimits{})
	lines := []string{
		`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"r1","status":"completed","output":[{"type":"function_call","call_id":"k1","name":"async","arguments":"{}"}]}}`,
		`{"type":"function_call_output","call_id":"k1","output":"released","__agent_meta":{"tool":{"v":1,"ok":false,"conversation":{"reason":"user_released_wait","elapsed_ms":3}}}}`,
	}
	for index, line := range lines {
		builder.Add(int64(index*100), []byte(line))
	}
	snapshot := builder.Snapshot()
	if snapshot == nil || len(snapshot.Steps) != 1 || len(snapshot.Steps[0].Parts) != 2 {
		t.Fatalf("snapshot = %+v, want one step with the call and its result", snapshot)
	}
	result := snapshot.Steps[0].Parts[1]
	elapsed := int64(3)
	if result.Status != "error" || !reflect.DeepEqual(result.AsyncConversation, &AsyncConversation{Reason: "user_released_wait", ElapsedMS: &elapsed}) || result.SubagentMeta != nil {
		t.Fatalf("result = %+v, want error status with the release record", result)
	}
}

// TestConversationOfAStoppedStartCallReachesItsToolPart: the release record is the same for every
// tool that blocks on a handle, so an exec, a subagent or a profile_message call stopped by the user
// carries it to the browser on its result part, from the stored transcript and from the live run.
func TestConversationOfAStoppedStartCallReachesItsToolPart(t *testing.T) {
	for _, name := range []string{"exec", "subagent", "profile_message", "tool_smith"} {
		t.Run(name, func(t *testing.T) {
			tool := `{"v":1,"ok":true,"state":"running","conversation":{"reason":"user_released_wait","message":"hurry","elapsed_ms":1200,"remaining_ms":3400}}`
			call, err := json.Marshal(map[string]any{"type": "response.completed", "session_turn": 1, "session_step": 1, "response": map[string]any{
				"id": "r1", "status": "completed",
				"output": []any{map[string]any{"type": "function_call", "call_id": "c1", "name": name, "arguments": "{}"}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			output := toolOutputRecord(t, "{\"run\":\"h1\"}", tool)
			messages, err := NormalizeTranscript([]TranscriptRecord{{Offset: 0, Prefix: "o", Raw: call}, {Offset: 100, Prefix: "o", Raw: output}})
			if err != nil || len(messages) != 1 || len(messages[0].Parts) != 2 {
				t.Fatalf("NormalizeTranscript = %+v, %v; want one message with the call and its result", messages, err)
			}
			if messages[0].Parts[0].Name != name {
				t.Fatalf("call part = %+v", messages[0].Parts[0])
			}
			elapsed, remaining := int64(1200), int64(3400)
			want := &AsyncConversation{Reason: "user_released_wait", Message: "hurry", ElapsedMS: &elapsed, RemainingMS: &remaining}
			live := liveToolResult(t, output, &transcript.ToolMeta{V: 1, OK: true, State: "running", Conversation: &transcript.AsyncConversation{Reason: "user_released_wait", Message: "hurry", ElapsedMS: &elapsed, RemainingMS: &remaining}})
			for source, part := range map[string]Part{"persisted": messages[0].Parts[1], "live": live} {
				if !reflect.DeepEqual(part.AsyncConversation, want) {
					t.Errorf("%s conversation = %+v, want %+v", source, part.AsyncConversation, want)
				}
			}
		})
	}
}
