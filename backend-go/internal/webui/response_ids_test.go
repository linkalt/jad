package webui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTranscriptResponseIDsMatrix(t *testing.T) {
	recordsOf := func(lines ...string) []TranscriptRecord {
		out := make([]TranscriptRecord, 0, len(lines))
		for idx, raw := range lines {
			out = append(out, TranscriptRecord{
				Offset:    int64(idx * 1024),
				Prefix:    "o",
				Cursor:    1,
				HasCursor: true,
				Raw:       json.RawMessage(raw),
			})
		}
		return out
	}
	userLine := func(text string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}`
	}
	respLine := func(idJSON, text string) string {
		idMember := ""
		if idJSON != "" {
			idMember = `"id":` + idJSON + `,`
		}
		return `{"type":"response.completed","session_turn":1,"session_step":1,"response":{` + idMember + `"output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]}]}}`
	}
	toolRespLine := func(idJSON, callID, text string) string {
		idMember := ""
		if idJSON != "" {
			idMember = `"id":` + idJSON + `,`
		}
		return `{"type":"response.completed","session_turn":1,"session_step":1,"response":{` + idMember + `"output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]},{"type":"function_call","call_id":"` + callID + `","name":"read","arguments":"{}"}]}}`
	}
	emptyRespLine := func(idJSON string) string {
		idMember := ""
		if idJSON != "" {
			idMember = `"id":` + idJSON + `,`
		}
		return `{"type":"response.completed","session_turn":1,"session_step":0,"response":{` + idMember + `"output":[]}}`
	}
	toolOutLine := func(callID string) string {
		return `{"type":"function_call_output","call_id":"` + callID + `","output":"done"}`
	}

	t.Run("single visible response has actual ID while Steps stays omitted", func(t *testing.T) {
		msgs, err := NormalizeTranscript(recordsOf(userLine("hi"), respLine(`"resp-single"`, "hello")))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("len = %d, want 2", len(msgs))
		}
		if msgs[0].ResponseIDs != nil {
			t.Fatalf("user ResponseIDs = %v, want nil", msgs[0].ResponseIDs)
		}
		if !reflect.DeepEqual(msgs[1].ResponseIDs, []string{"resp-single"}) {
			t.Fatalf("assistant ResponseIDs = %v, want [resp-single]", msgs[1].ResponseIDs)
		}
		if msgs[1].ID != "resp-single" || msgs[1].Steps != nil || msgs[1].Text != "hello" {
			t.Fatalf("presentation changed: %+v", msgs[1])
		}
	})

	t.Run("tool aggregate collects distinct actual IDs in order and skips empty responses", func(t *testing.T) {
		msgs, err := NormalizeTranscript(recordsOf(
			userLine("go"),
			emptyRespLine(`""`),
			emptyRespLine(`"resp-empty-first"`),
			toolRespLine(`"resp-1"`, "c1", "one "),
			toolOutLine("c1"),
			emptyRespLine(`"resp-empty-mid"`),
			toolRespLine(`"resp-1"`, "c2", "two "), // duplicate ID preserves first-contribution order
			toolOutLine("c2"),
			respLine(`"resp-2"`, "three"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("len = %d, want 2", len(msgs))
		}
		want := []string{"resp-1", "resp-2"}
		if !reflect.DeepEqual(msgs[1].ResponseIDs, want) {
			t.Fatalf("ResponseIDs = %v, want %v", msgs[1].ResponseIDs, want)
		}
		if msgs[1].ID != "resp-1" || len(msgs[1].Steps) != 3 || msgs[1].Text != "one two three" {
			t.Fatalf("presentation changed: %+v", msgs[1])
		}
	})

	t.Run("missing bad-type or empty ID omits coverage and cannot be restored", func(t *testing.T) {
		badIDs := []string{``, `""`, `null`, `123`, `true`, `{}`, `[]`}
		for _, badID := range badIDs {
			t.Run("standalone_"+badID, func(t *testing.T) {
				msgs, err := NormalizeTranscript(recordsOf(respLine(badID, "anon")))
				if err != nil {
					t.Fatal(err)
				}
				if len(msgs) != 1 || msgs[0].ResponseIDs != nil {
					t.Fatalf("badID=%s ResponseIDs = %v, want nil", badID, msgs[0].ResponseIDs)
				}
				if msgs[0].ID != "session-assistant-o0" {
					t.Fatalf("fallback ID = %q, want session-assistant-o0", msgs[0].ID)
				}
				encoded, err := json.Marshal(msgs[0])
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), "responseIds") {
					t.Fatalf("unexpected responseIds key in JSON: %s", encoded)
				}
			})
		}

		// Missing ID on first step, identified on later step -> stays nil.
		firstMissing, err := NormalizeTranscript(recordsOf(
			toolRespLine(``, "c1", "first "),
			toolOutLine("c1"),
			respLine(`"resp-2"`, "second"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if firstMissing[0].ResponseIDs != nil || firstMissing[0].ID != "session-assistant-o0" {
			t.Fatalf("firstMissing = %+v", firstMissing[0])
		}

		// Missing/bad ID in middle step -> clears whole aggregate and later identified step does NOT restore.
		middleMissing, err := NormalizeTranscript(recordsOf(
			toolRespLine(`"resp-1"`, "c1", "one "),
			toolOutLine("c1"),
			toolRespLine(`123`, "c2", "two "),
			toolOutLine("c2"),
			respLine(`"resp-3"`, "three"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if middleMissing[0].ResponseIDs != nil || len(middleMissing[0].Steps) != 3 {
			t.Fatalf("middleMissing = %+v", middleMissing[0])
		}

		// Missing ID on last step -> clears whole aggregate.
		lastMissing, err := NormalizeTranscript(recordsOf(
			toolRespLine(`"resp-1"`, "c1", "one "),
			toolOutLine("c1"),
			respLine(`""`, "two"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if lastMissing[0].ResponseIDs != nil || len(lastMissing[0].Steps) != 2 {
			t.Fatalf("lastMissing = %+v", lastMissing[0])
		}
	})

	t.Run("real response.id resembling fallback is preserved while synthesized fallback is omitted", func(t *testing.T) {
		msgs, err := NormalizeTranscript(recordsOf(
			toolRespLine(`"session-assistant-o0"`, "c1", "step1 "),
			toolOutLine("c1"),
			respLine(`"session-step-o2048"`, "step2"),
			respLine(``, "anon"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("len = %d, want 2", len(msgs))
		}
		want := []string{"session-assistant-o0", "session-step-o2048"}
		if !reflect.DeepEqual(msgs[0].ResponseIDs, want) {
			t.Fatalf("real fallback-like ResponseIDs = %v, want %v", msgs[0].ResponseIDs, want)
		}
		if msgs[1].ID != "session-assistant-o3072" || msgs[1].ResponseIDs != nil {
			t.Fatalf("synthesized message = %+v", msgs[1])
		}
	})

	t.Run("joined vs orphan tool outputs and steer/stop splits", func(t *testing.T) {
		msgs, err := NormalizeTranscript(recordsOf(
			userLine("prompt"),
			toolRespLine(`"resp-1"`, "c1", "calling"),
			toolOutLine("c1"), // joined: preserves resp-1
			userLine("steer"),
			toolRespLine(``, "c2", "anon calling"),
			toolOutLine("c2"), // joined to unknown-provenance row: cannot repair
			userLine("stop"),
			respLine(`"resp-2"`, "after stop"),
			toolOutLine("orphan-call"),
		))
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 7 {
			t.Fatalf("len = %d, want 7", len(msgs))
		}
		if msgs[0].ResponseIDs != nil {
			t.Fatalf("user[0] ResponseIDs = %v", msgs[0].ResponseIDs)
		}
		if !reflect.DeepEqual(msgs[1].ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("assistant[1] ResponseIDs = %v", msgs[1].ResponseIDs)
		}
		if msgs[2].ResponseIDs != nil || msgs[3].ResponseIDs != nil {
			t.Fatalf("steer user/anon assistant ResponseIDs = %v / %v", msgs[2].ResponseIDs, msgs[3].ResponseIDs)
		}
		if msgs[4].ResponseIDs != nil || !reflect.DeepEqual(msgs[5].ResponseIDs, []string{"resp-2"}) {
			t.Fatalf("stop/after-stop ResponseIDs = %v / %v", msgs[4].ResponseIDs, msgs[5].ResponseIDs)
		}
		if msgs[6].ResponseIDs != nil {
			t.Fatalf("orphan tool ResponseIDs = %v", msgs[6].ResponseIDs)
		}
	})
}

func TestNormalizeTranscriptResponseIDsAreIndependentOfAgentMeta(t *testing.T) {
	const storedAt = "2026-11-13T07:01:02.345Z"
	buildRecords := func(metaFor func(role string) string) []TranscriptRecord {
		withMeta := func(line, role string) string {
			m := metaFor(role)
			if m == "" {
				return line + `}`
			}
			return line + `,"__agent_meta":` + m + `}`
		}
		lines := []string{
			withMeta(`{"type":"message","role":"user","content":[{"type":"input_text","text":"start"}]`, "user"),
			withMeta(`{"type":"response.completed","session_turn":1,"session_step":0,"response":{"id":"r-empty","output":[]}`, "resp"),
			withMeta(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"r-single","output":[{"type":"message","content":[{"type":"output_text","text":"single"}]}]}`, "resp"),
			withMeta(`{"type":"message","role":"user","content":[{"type":"input_text","text":"steer"}]`, "steer"),
			withMeta(`{"type":"response.completed","session_turn":2,"session_step":1,"response":{"id":"r-tool-1","output":[{"type":"message","content":[{"type":"output_text","text":"step1 "}]},{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"}]}`, "resp"),
			withMeta(`{"type":"function_call_output","call_id":"c1","output":"ok"`, "tool"),
			withMeta(`{"type":"response.completed","session_turn":2,"session_step":2,"response":{"id":"r-tool-2","output":[{"type":"message","content":[{"type":"output_text","text":"step2"}]}]}`, "resp"),
		}
		out := make([]TranscriptRecord, 0, len(lines))
		for idx, raw := range lines {
			out = append(out, TranscriptRecord{Offset: int64(idx * 512), Prefix: "o", Cursor: 1, HasCursor: true, Raw: json.RawMessage(raw)})
		}
		return out
	}

	variants := map[string]func(string) string{
		"absent": func(string) string { return "" },
		"valid": func(role string) string {
			switch role {
			case "user":
				return `{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"requested","model_ref":"SECRET_REF","mode":"plan","profile":"SECRET_PROF"},"ui":{"version":1,"turn_id":"t1","client_message_id":"c1","kind":"user"}}`
			case "steer":
				return `{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"t1","client_message_id":"c2","kind":"steer"}}`
			default:
				return `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","model_ref":"SECRET_RESP","mode":"plan"}}`
			}
		},
		"malformed_and_oversized": func(string) string {
			return `{"stored_at":123,"ui":"bad","settings":{"version":1,"scope":"requested","pad":"` + strings.Repeat("x", 70000) + `"}}`
		},
		"unsupported_versions": func(string) string {
			return `{"stored_at":"` + storedAt + `","ui":{"version":9,"turn_id":"t-v9"},"settings":{"version":2,"scope":"future","mode":"plan"}}`
		},
	}

	baseline, err := NormalizeTranscript(buildRecords(variants["absent"]))
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := [][]string{nil, {"r-single"}, nil, {"r-tool-1", "r-tool-2"}}
	for i, want := range wantIDs {
		if !reflect.DeepEqual(baseline[i].ResponseIDs, want) {
			t.Fatalf("baseline[%d].ResponseIDs = %v, want %v", i, baseline[i].ResponseIDs, want)
		}
	}

	for name, metaFn := range variants {
		t.Run(name, func(t *testing.T) {
			got, err := NormalizeTranscript(buildRecords(metaFn))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(baseline) {
				t.Fatalf("len = %d, want %d", len(got), len(baseline))
			}
			for i := range got {
				if !reflect.DeepEqual(got[i].ResponseIDs, baseline[i].ResponseIDs) {
					t.Fatalf("variant %s msg[%d].ResponseIDs = %v, want %v", name, i, got[i].ResponseIDs, baseline[i].ResponseIDs)
				}
			}
			if !reflect.DeepEqual(stripStep11ProjectionFields(got), baseline) {
				t.Fatalf("variant %s changed grouping/authoritative fields:\n got %+v\nwant %+v", name, stripStep11ProjectionFields(got), baseline)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			assertNoPrivateSentinels(t, name, string(encoded))
		})
	}
}

func TestStreamingRunResponseIDsMatrix(t *testing.T) {
	t.Run("normal single-step exposes ResponseIDs even when Steps omitted", func(t *testing.T) {
		run := NewStreamingRun("turn-1", "10:10 AM")
		if _, changed := run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`)); changed {
			t.Fatal("response.created should not change visible state")
		}
		msg, changed := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"hello"}`))
		if !changed || !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-1"}) || msg.Steps != nil {
			t.Fatalf("streaming msg = %+v", msg)
		}
		done := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-1","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`))
		if !reflect.DeepEqual(done.ResponseIDs, []string{"resp-1"}) || done.Steps != nil {
			t.Fatalf("complete msg = %+v", done)
		}
	})

	t.Run("completed-only visible output vs empty completed-only", func(t *testing.T) {
		run := NewStreamingRun("turn-1", "10:10 AM")
		msg, changed := run.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-only","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}}`))
		if !changed || !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-only"}) {
			t.Fatalf("completed-only Update = %+v", msg)
		}
		final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-only","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}}`))
		if !reflect.DeepEqual(final.ResponseIDs, []string{"resp-only"}) {
			t.Fatalf("repeated terminal Complete = %+v", final)
		}

		emptyRun := NewStreamingRun("turn-2", "10:10 AM")
		emptyMsg, changed := emptyRun.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-empty","output":[]}}`))
		if !changed || emptyMsg.ResponseIDs != nil {
			t.Fatalf("empty completed-only = %+v", emptyMsg)
		}
	})

	t.Run("unknown delta then same-response late ID resolves cleanly", func(t *testing.T) {
		run := NewStreamingRun("turn-1", "10:10 AM")
		msg, changed := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"hel"}`))
		if !changed || msg.ResponseIDs != nil {
			t.Fatalf("provisional delta should omit ResponseIDs: %+v", msg)
		}
		// Repeated delta without ID still omits.
		msg, _ = run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"lo"}`))
		if msg.ResponseIDs != nil {
			t.Fatalf("second provisional delta should omit ResponseIDs: %+v", msg)
		}
		// Late resolution on response.completed, then repeated in Complete.
		msg, changed = run.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-late","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`))
		if !changed || !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-late"}) {
			t.Fatalf("late resolved Update = %+v", msg)
		}
		final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-late","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`))
		if !reflect.DeepEqual(final.ResponseIDs, []string{"resp-late"}) {
			t.Fatalf("late resolved Complete = %+v", final)
		}
	})

	t.Run("empty anonymous or known first response does not poison or leak into later response", func(t *testing.T) {
		for _, firstID := range []string{`""`, `"resp-empty-1"`} {
			t.Run("first_"+firstID, func(t *testing.T) {
				run := NewStreamingRun("turn-1", "10:10 AM")
				run.Update(json.RawMessage(`{"type":"response.created","response":{"id":` + firstID + `}}`))
				run.Update(json.RawMessage(`{"type":"response.completed","response":{"id":` + firstID + `,"output":[]}}`))
				run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-real"}}`))
				msg, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"real"}`))
				if !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-real"}) {
					t.Fatalf("msg.ResponseIDs = %v, want [resp-real]", msg.ResponseIDs)
				}
				final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-real","output":[{"type":"message","content":[{"type":"output_text","text":"real"}]}]}}`))
				if !reflect.DeepEqual(final.ResponseIDs, []string{"resp-real"}) {
					t.Fatalf("final.ResponseIDs = %v, want [resp-real]", final.ResponseIDs)
				}
			})
		}
	})

	t.Run("known first then anonymous visible next omits coverage rather than partial prior IDs", func(t *testing.T) {
		run := NewStreamingRun("turn-1", "10:10 AM")
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`))
		run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"first "}`))
		msg, _ := run.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-1","output":[{"type":"message","content":[{"type":"output_text","text":"first "}]}]}}`))
		if !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("before anonymous boundary = %v", msg.ResponseIDs)
		}
		// response.created with missing ID must NOT inherit resp-1 even though ensureStep keeps resp-1!
		run.Update(json.RawMessage(`{"type":"response.created","response":{}}`))
		// Coalescing delta extends the same Part (len(Parts) stays 1)!
		partialMsg, changed := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"anon tail"}`))
		if !changed || len(partialMsg.Parts) != 1 {
			t.Fatalf("expected coalesced single text part, got %+v", partialMsg.Parts)
		}
		if partialMsg.ResponseIDs != nil {
			t.Fatalf("anonymous tail advertised prior ResponseIDs: %v", partialMsg.ResponseIDs)
		}
		// Even if run fails/completes without resolving ID, coverage stays omitted.
		if errMsg := run.Message("streaming"); errMsg.ResponseIDs != nil {
			t.Fatalf("partial tail ResponseIDs = %v, want nil", errMsg.ResponseIDs)
		}
		// Later identified response cannot restore or repair.
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-3"}}`))
		run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"third"}`))
		final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-3","output":[{"type":"message","content":[{"type":"output_text","text":"third"}]}]}}`))
		if final.ResponseIDs != nil {
			t.Fatalf("final.ResponseIDs = %v, want nil", final.ResponseIDs)
		}
	})

	t.Run("anonymous earlier visible contribution then distinct later known response stays omitted", func(t *testing.T) {
		run := NewStreamingRun("turn-1", "10:10 AM")
		msg, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"orphan "}`))
		if msg.ResponseIDs != nil {
			t.Fatalf("provisional ResponseIDs = %v", msg.ResponseIDs)
		}
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-2"}}`))
		run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"known"}`))
		final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-2","output":[{"type":"message","content":[{"type":"output_text","text":"known"}]}]}}`))
		if final.ResponseIDs != nil {
			t.Fatalf("unrelated later response relabeled earlier unknown content: %v", final.ResponseIDs)
		}
	})

	t.Run("same-type text and reasoning coalescing across identified response boundaries", func(t *testing.T) {
		// Same-type text coalescing across response boundaries (len(Parts) stays 1, Steps stays nil).
		textRun := NewStreamingRun("turn-1", "10:10 AM")
		textRun.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-t1"}}`))
		textRun.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"ans1 "}`))
		textRun.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-t1","output":[{"type":"message","content":[{"type":"output_text","text":"ans1 "}]}]}}`))
		textRun.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-t2"}}`))
		msg, _ := textRun.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"ans2"}`))
		if len(msg.Parts) != 1 || msg.Steps != nil || !reflect.DeepEqual(msg.ResponseIDs, []string{"resp-t1", "resp-t2"}) {
			t.Fatalf("coalesced text streaming msg = %+v", msg)
		}
		finalText := textRun.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-t2","output":[{"type":"message","content":[{"type":"output_text","text":"ans2"}]}]}}`))
		if len(finalText.Parts) != 1 || finalText.Steps != nil || !reflect.DeepEqual(finalText.ResponseIDs, []string{"resp-t1", "resp-t2"}) {
			t.Fatalf("coalesced text final = %+v", finalText)
		}

		// Same-type reasoning coalescing across response boundaries (len(Parts) stays 1, Steps stays nil).
		reasonRun := NewStreamingRun("turn-2", "10:10 AM")
		reasonRun.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-r1"}}`))
		reasonRun.Update(json.RawMessage(`{"type":"response.reasoning_summary_text.delta","delta":"think1 "}`))
		reasonRun.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-r1","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"think1 "}]}]}}`))
		reasonRun.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-r2"}}`))
		rmsg, _ := reasonRun.Update(json.RawMessage(`{"type":"response.reasoning_summary_text.delta","delta":"think2"}`))
		if len(rmsg.Parts) != 1 || rmsg.Steps != nil || !reflect.DeepEqual(rmsg.ResponseIDs, []string{"resp-r1", "resp-r2"}) {
			t.Fatalf("coalesced reasoning streaming msg = %+v", rmsg)
		}
		finalReason := reasonRun.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-r2","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"think2"}]}]}}`))
		if len(finalReason.Parts) != 1 || finalReason.Steps != nil || !reflect.DeepEqual(finalReason.ResponseIDs, []string{"resp-r1", "resp-r2"}) {
			t.Fatalf("coalesced reasoning final = %+v", finalReason)
		}
	})

	t.Run("tool and hosted in-place updates track visibility across anonymous and identified boundaries", func(t *testing.T) {
		// Identified tool call + in-place args delta/done + owned tool result + second response.
		run := NewStreamingRun("turn-1", "10:10 AM")
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`))
		run.Update(json.RawMessage(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc1","type":"function_call","call_id":"c1","name":"read","arguments":""}}`))
		run.Update(json.RawMessage(`{"type":"response.function_call_arguments.delta","item_id":"fc1","output_index":0,"delta":"{\"a\":1}"}`))
		run.Update(json.RawMessage(`{"type":"response.function_call_arguments.done","item_id":"fc1","output_index":0,"arguments":"{\"a\":1}"}`))
		run.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-1","output":[{"type":"function_call","call_id":"c1","name":"read","arguments":"{\"a\":1}"}]}}`))
		// Even if a new empty anonymous response.created arrived before tool result, owned tool result preserves resp-1.
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":""}}`))
		resMsg, ok := run.AddToolResult(json.RawMessage(`{"type":"function_call_output","call_id":"c1","output":"ok"}`))
		if !ok || !reflect.DeepEqual(resMsg.ResponseIDs, []string{"resp-1"}) {
			t.Fatalf("owned tool result msg = %+v", resMsg)
		}
		// Now hosted tool in-place update inside anonymous response invalidates coverage even if part already existed.
		run2 := NewStreamingRun("turn-2", "10:10 AM")
		run2.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-h1"}}`))
		run2.Update(json.RawMessage(`{"type":"response.output_item.added","item":{"type":"web_search_call","id":"ws-1","status":"in_progress"}}`))
		m1, _ := run2.Update(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-h1","output":[{"type":"web_search_call","id":"ws-1","status":"in_progress"}]}}`))
		if !reflect.DeepEqual(m1.ResponseIDs, []string{"resp-h1"}) {
			t.Fatalf("m1.ResponseIDs = %v", m1.ResponseIDs)
		}
		run2.Update(json.RawMessage(`{"type":"response.created","response":{"id":""}}`))
		m2, changed := run2.Update(json.RawMessage(`{"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws-1","status":"completed"}}`))
		if !changed || len(m2.Parts) != 1 || m2.ResponseIDs != nil {
			t.Fatalf("in-place hosted tool update in anonymous response = %+v", m2)
		}

		// Orphan tool result cannot be assigned current/run/synthetic ID and prevents later recovery.
		orphanRun := NewStreamingRun("turn-3", "10:10 AM")
		orphanMsg, ok := orphanRun.AddToolResult(json.RawMessage(`{"type":"function_call_output","call_id":"unknown-call","output":"ok"}`))
		if !ok || orphanMsg.ResponseIDs != nil {
			t.Fatalf("orphan tool result = %+v", orphanMsg)
		}
		orphanRun.Update(json.RawMessage(`{"type":"response.created","response":{"id":"resp-after"}}`))
		orphanRun.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"hi"}`))
		final := orphanRun.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-after","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}}`))
		if final.ResponseIDs != nil {
			t.Fatalf("orphan tool result allowed later ResponseIDs: %v", final.ResponseIDs)
		}
	})

	t.Run("real response.id resembling fallback is preserved while fallback step ID is not", func(t *testing.T) {
		run := NewStreamingRun("turn-9", "10:10 AM")
		run.Update(json.RawMessage(`{"type":"response.created","response":{"id":"turn-9-step-1"}}`))
		msg, _ := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"ok"}`))
		if !reflect.DeepEqual(msg.ResponseIDs, []string{"turn-9-step-1"}) {
			t.Fatalf("fallback-like actual response ID = %v", msg.ResponseIDs)
		}

		fallbackRun := NewStreamingRun("turn-9", "10:10 AM")
		msg, _ = fallbackRun.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"ok"}`))
		if msg.ResponseIDs != nil {
			t.Fatalf("synthetic step ID leaked into ResponseIDs: %v", msg.ResponseIDs)
		}
	})
}

func TestIncrementsAndAdaptersPreserveResponseIDs(t *testing.T) {
	base := Message{
		ID:          "turn-1",
		Sender:      "assistant",
		Status:      "streaming",
		Parts:       []Part{{Type: "text", Text: "hello"}},
		ResponseIDs: []string{"resp-1"},
	}

	// Matching ResponseIDs keeps ordinary delta/part path.
	sameNext := base
	sameNext.Parts = []Part{{Type: "text", Text: "hello world"}}
	sameNext.ResponseIDs = []string{"resp-1"}
	events := Increments(base, sameNext)
	if len(events) != 1 || events[0].Name != "ui.delta" {
		t.Fatalf("unchanged ResponseIDs Increments = %+v, want ui.delta", events)
	}

	// Identity-only addition, removal/invalidation, and replacement with identical parts emit full ui.message.
	cases := map[string]struct {
		prev, next []string
	}{
		"addition":     {prev: nil, next: []string{"resp-1"}},
		"invalidation": {prev: []string{"resp-1"}, next: nil},
		"replacement":  {prev: []string{"resp-1"}, next: []string{"resp-2"}},
		"extension":    {prev: []string{"resp-1"}, next: []string{"resp-1", "resp-2"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := base
			p.ResponseIDs = tc.prev
			n := base
			n.ResponseIDs = tc.next
			ev := Increments(p, n)
			if len(ev) != 1 || ev[0].Name != "ui.message" {
				t.Fatalf("%s Increments = %+v, want ui.message", name, ev)
			}
		})
	}

	// CapMessages clones ResponseIDs without aliasing input slice.
	capped := CapMessages([]Message{base}, 3, nil)
	base.ResponseIDs[0] = "mutated"
	if !reflect.DeepEqual(capped[0].ResponseIDs, []string{"resp-1"}) {
		t.Fatalf("CapMessages aliased ResponseIDs: %v", capped[0].ResponseIDs)
	}

	// AttachSubagents preserves ResponseIDs on parent message while SubagentBuilder omits it on SubagentStep.
	subMsg := Message{
		ID:          "resp-sub",
		Sender:      "assistant",
		Parts:       []Part{{Type: "tool_call", CallID: "call-1", Name: "subagent"}, {Type: "tool_result", CallID: "call-1", Output: "done"}},
		ResponseIDs: []string{"resp-sub"},
	}
	builder := NewSubagentBuilder("explore", SubagentLimits{})
	builder.Add(0, []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-child","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"child"}]}]}}`))
	snap := builder.Snapshot()
	attached := AttachSubagents([]Message{subMsg}, func(SubagentCall) *SubagentSnapshot { return snap })
	if !reflect.DeepEqual(attached[0].ResponseIDs, []string{"resp-sub"}) {
		t.Fatalf("AttachSubagents lost ResponseIDs: %+v", attached[0])
	}
	snapJSON, err := json.Marshal(*snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(snapJSON), "responseIds") {
		t.Fatalf("SubagentSnapshot unexpectedly serialized responseIds: %s", snapJSON)
	}
}
