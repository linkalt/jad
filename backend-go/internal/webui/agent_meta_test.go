package webui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/transcript"
)

func localFormattedRFC3339(t *testing.T, ts string) string {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Local().Format("3:04 PM")
}

func assertNoPrivateSentinels(t *testing.T, label, encoded string, sentinels ...string) {
	t.Helper()
	forbidden := append([]string{
		"__agent_meta",
		"stored_at",
		"model_ref",
		"profile",
		"model_path",
		"modelid",
		"app_version",
		"unknown_key",
		"source",
		"config",
		"execution",
		"SECRET_",
	}, sentinels...)
	for _, needle := range forbidden {
		if strings.Contains(encoded, needle) {
			t.Fatalf("%s leaked %q into encoded JSON: %s", label, needle, encoded)
		}
	}
}

func assertJSONKeysExact(t *testing.T, label string, raw json.RawMessage, want ...string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("%s: unmarshal object: %v (%s)", label, err, raw)
	}
	if len(obj) != len(want) {
		t.Fatalf("%s: key count %d (%v), want %v in %s", label, len(obj), obj, want, raw)
	}
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Fatalf("%s: missing key %q in %s", label, key, raw)
		}
	}
}

func stripStep11ProjectionFields(messages []Message) []Message {
	stripped := append([]Message(nil), messages...)
	for i := range stripped {
		if stripped[i].Sender == "user" {
			stripped[i].Timestamp = ""
		}
		stripped[i].UI = nil
		stripped[i].Settings = nil
	}
	return stripped
}

func TestNormalizeTranscriptProjectsAllowlistedAgentMetaAndIsolatesFailures(t *testing.T) {
	const storedAt = "2026-11-13T07:01:02.345Z"
	wantStoredTime := localFormattedRFC3339(t, storedAt)
	const createdAt = "2025-05-01T14:22:00Z"
	wantCreatedTime := localFormattedRFC3339(t, createdAt)

	userLine := func(extra string) string {
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]` + extra + `}`
	}
	respLine := func(id, extra string) string {
		return `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"` + id + `","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}` + extra + `}`
	}

	// Hostile envelope with every private/unknown sentinel plus valid allowlisted fields.
	hostileUser := userLine(`,"__agent_meta":{` +
		`"stored_at":"` + storedAt + `",` +
		`"settings":{"version":1,"scope":"requested","model_ref":"SECRET_MODEL_REF","reasoning":{"effort":"none","budget":99},"mode":"plan","profile":"SECRET_PROFILE","model_path":"/secret/model.json","modelid":"SECRET_MODEL_ID","provider":"SECRET_PROVIDER","app_version":"SECRET_APP_VERSION","source":{"file":"x"},"config":{"raw":true},"unknown_key":"SECRET_UNKNOWN"},` +
		`"ui":{"version":1,"turn_id":"turn-user-1","client_message_id":"cid-1","kind":"plan_execute","extra":"SECRET_UI_EXTRA"},` +
		`"execution":{"version":1,"secret":"SECRET_EXEC"},` +
		`"raw":{"secret":"SECRET_RAW"}` +
		`}`)

	// Historical prepared_primary without mode/reasoning: scope-only settings is valid.
	preparedScopeUser := userLine(`,"__agent_meta":{"settings":{"version":1,"scope":"prepared_primary","model_ref":"SECRET_PREP_REF","profile":"SECRET_PREP_PROF","model_path":"/secret/prep.json","modelid":"SECRET_PREP_ID","provider":"SECRET_PREP_PROV","app_version":"SECRET_PREP_VER"}}`)

	pairUser := func(scope, extra string) string {
		return userLine(`,"__agent_meta":{"settings":{"version":1,"scope":"` + scope + `"` + extra + `}}`)
	}
	pairFields := `,"model_ref":"SECRET_PAIR_REF","provider":"openai","model":"gpt-5","mode":"normal"`

	// Assistant response carrying user-only fields that must NOT be forwarded.
	assistantWithUserHints := respLine("r1", `,"__agent_meta":{`+
		`"stored_at":"`+storedAt+`",`+
		`"settings":{"version":1,"scope":"requested","mode":"normal","model_ref":"SECRET_RESP_REF","profile":"SECRET_RESP_PROF"},`+
		`"ui":{"version":1,"turn_id":"turn-resp-1","client_message_id":"cid-resp","kind":"steer"}`+
		`}`)

	// Envelope above default 4096 writer cap (5000 bytes) and at exact 65536 reader ceiling vs 65537 over ceiling.
	sizedMeta := func(n int, turnID string) string {
		head := `{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"` + turnID + `"},"pad":"`
		return head + strings.Repeat("p", n-len(head)-2) + `"}`
	}
	overWriterCap := userLine(`,"__agent_meta":` + sizedMeta(5000, "turn-5k"))
	atCeiling := userLine(`,"__agent_meta":` + sizedMeta(transcript.MetaEnvelopeMaxBytes, "turn-64k"))
	overCeiling := userLine(`,"__agent_meta":` + sizedMeta(transcript.MetaEnvelopeMaxBytes+1, "turn-over"))

	cases := map[string]struct {
		raw           string
		wantTimestamp string
		wantUI        *MessageUI
		wantSettings  *MessageSettings
	}{
		"absent meta": {
			raw: userLine(""),
		},
		"hostile user keeps allowlisted fields only": {
			raw:           hostileUser,
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "turn-user-1", ClientMessageID: "cid-1", Kind: "plan_execute"},
			wantSettings:  &MessageSettings{Version: 1, Scope: "requested", Reasoning: &MessageSettingsReasoning{Effort: "none"}, Mode: "plan"},
		},
		"historical prepared_primary scope-only without reasoning or mode": {
			raw:          preparedScopeUser,
			wantSettings: &MessageSettings{Version: 1, Scope: "prepared_primary"},
		},
		"prepared pair projects without ui hints": {
			raw:          pairUser("prepared_primary", pairFields),
			wantSettings: &MessageSettings{Version: 1, Scope: "prepared_primary", Mode: "normal", Provider: "openai", Model: "gpt-5"},
		},
		"requested scope withholds a pair": {
			raw:          pairUser("requested", pairFields),
			wantSettings: &MessageSettings{Version: 1, Scope: "requested", Mode: "normal"},
		},
		"half pair is withheld": {
			raw:          pairUser("prepared_primary", `,"provider":"openai"`),
			wantSettings: &MessageSettings{Version: 1, Scope: "prepared_primary"},
		},
		"invalid pair is withheld": {
			raw:          pairUser("prepared_primary", `,"provider":"open ai","model":"gpt-5"`),
			wantSettings: &MessageSettings{Version: 1, Scope: "prepared_primary"},
		},
		"assistant withholds a valid pair": {
			raw:          respLine("r2", `,"__agent_meta":{"settings":{"version":1,"scope":"prepared_primary"`+pairFields+`}}`),
			wantSettings: &MessageSettings{Version: 1, Scope: "prepared_primary", Mode: "normal"},
		},
		"assistant projects turnId only and ignores stored_at": {
			raw:          assistantWithUserHints,
			wantUI:       &MessageUI{TurnID: "turn-resp-1"},
			wantSettings: &MessageSettings{Version: 1, Scope: "requested", Mode: "normal"},
		},
		"unsupported settings version keeps stored_at and ui": {
			raw:           userLine(`,"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":2,"scope":"requested","mode":"plan"},"ui":{"version":1,"turn_id":"t-v2","kind":"steer"}}`),
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "t-v2", Kind: "steer"},
		},
		"missing settings version keeps stored_at and ui": {
			raw:           userLine(`,"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"scope":"requested","mode":"plan"},"ui":{"version":1,"turn_id":"t-nov","kind":"stop_hook"}}`),
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "t-nov", Kind: "stop_hook"},
		},
		"unsupported settings scope omits settings": {
			raw:           userLine(`,"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"actual","mode":"plan"},"ui":{"version":1,"turn_id":"t-scope"}}`),
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "t-scope"},
		},
		"unsupported ui version keeps stored_at and settings": {
			raw:           userLine(`,"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"requested","mode":"normal"},"ui":{"version":9,"turn_id":"t-bad"}}`),
			wantTimestamp: wantStoredTime,
			wantSettings:  &MessageSettings{Version: 1, Scope: "requested", Mode: "normal"},
		},
		"malformed individual fields inside supported objects": {
			raw:          userLine(`,"__agent_meta":{"stored_at":"not-a-time","settings":{"version":1,"scope":"requested","reasoning":{"effort":false},"mode":"turbo"},"ui":{"version":1,"turn_id":"t-good","client_message_id":"bad\n","kind":"robot"}}`),
			wantUI:       &MessageUI{TurnID: "t-good"},
			wantSettings: &MessageSettings{Version: 1, Scope: "requested"},
		},
		"supported ui with no usable fields is omitted not empty object": {
			raw: userLine(`,"__agent_meta":{"ui":{"version":1,"turn_id":"","client_message_id":"bad\u0001","kind":"robot"}}`),
		},
		"malformed sibling ui keeps stored_at and settings": {
			raw:           userLine(`,"__agent_meta":{"stored_at":"` + storedAt + `","ui":[1,2],"settings":{"version":1,"scope":"requested","reasoning":{"effort":"high"}}}`),
			wantTimestamp: wantStoredTime,
			wantSettings:  &MessageSettings{Version: 1, Scope: "requested", Reasoning: &MessageSettingsReasoning{Effort: "high"}},
		},
		"non-object envelope reads absent": {
			raw: userLine(`,"__agent_meta":[1,2,3]`),
		},
		"malformed json envelope reads absent": {
			raw: userLine(`,"__agent_meta":null`),
		},
		"above default 4096 writer cap but below 65536 ceiling": {
			raw:           overWriterCap,
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "turn-5k"},
		},
		"at exact 65536 ceiling": {
			raw:           atCeiling,
			wantTimestamp: wantStoredTime,
			wantUI:        &MessageUI{TurnID: "turn-64k"},
		},
		"one over 65536 ceiling reads absent": {
			raw: overCeiling,
		},
		"valid created_at string takes precedence over stored_at": {
			raw:           userLine(`,"created_at":"` + createdAt + `","__agent_meta":{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"t-ca","kind":"user"}}`),
			wantTimestamp: wantCreatedTime,
			wantUI:        &MessageUI{TurnID: "t-ca", Kind: "user"},
		},
		"valid numeric created_at takes precedence over stored_at": {
			raw:           userLine(`,"created_at":1700000000,"__agent_meta":{"stored_at":"` + storedAt + `"}`),
			wantTimestamp: time.Unix(1700000000, 0).Local().Format("3:04 PM"),
		},
		"present null created_at suppresses stored_at fallback": {
			raw:    userLine(`,"created_at":null,"__agent_meta":{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"t-null"}}`),
			wantUI: &MessageUI{TurnID: "t-null"},
		},
		"present empty created_at suppresses stored_at fallback": {
			raw:    userLine(`,"created_at":"","__agent_meta":{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"t-empty"}}`),
			wantUI: &MessageUI{TurnID: "t-empty"},
		},
		"present malformed created_at suppresses stored_at fallback": {
			raw:    userLine(`,"created_at":"not-a-timestamp","__agent_meta":{"stored_at":"` + storedAt + `","ui":{"version":1,"turn_id":"t-bad-ca"}}`),
			wantUI: &MessageUI{TurnID: "t-bad-ca"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			messages, err := NormalizeTranscript([]TranscriptRecord{{Offset: 12, Prefix: "o", Cursor: 1, HasCursor: true, Raw: json.RawMessage(tc.raw)}})
			if err != nil {
				t.Fatalf("NormalizeTranscript error = %v", err)
			}
			if len(messages) != 1 {
				t.Fatalf("len(messages) = %d, want 1", len(messages))
			}
			got := messages[0]
			if got.Timestamp != tc.wantTimestamp {
				t.Fatalf("timestamp = %q, want %q", got.Timestamp, tc.wantTimestamp)
			}
			if !reflect.DeepEqual(got.UI, tc.wantUI) {
				t.Fatalf("UI = %+v, want %+v", got.UI, tc.wantUI)
			}
			if !reflect.DeepEqual(got.Settings, tc.wantSettings) {
				t.Fatalf("Settings = %+v, want %+v", got.Settings, tc.wantSettings)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			assertNoPrivateSentinels(t, name, string(encoded), "SECRET_UI_EXTRA")

			// Verify exact serialized key sets for ui and settings when present.
			var top map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &top); err != nil {
				t.Fatal(err)
			}
			if tc.wantUI == nil {
				if _, ok := top["ui"]; ok {
					t.Fatalf("unexpected ui key in %s", encoded)
				}
			} else if name == "hostile user keeps allowlisted fields only" {
				assertJSONKeysExact(t, name+".ui", top["ui"], "turnId", "clientMessageId", "kind")
			} else if name == "assistant projects turnId only and ignores stored_at" {
				assertJSONKeysExact(t, name+".ui", top["ui"], "turnId")
			}
			if tc.wantSettings == nil {
				if _, ok := top["settings"]; ok {
					t.Fatalf("unexpected settings key in %s", encoded)
				}
			} else if name == "hostile user keeps allowlisted fields only" {
				assertJSONKeysExact(t, name+".settings", top["settings"], "version", "scope", "reasoning", "mode")
				var settingsObj map[string]json.RawMessage
				if err := json.Unmarshal(top["settings"], &settingsObj); err != nil {
					t.Fatal(err)
				}
				assertJSONKeysExact(t, name+".settings.reasoning", settingsObj["reasoning"], "effort")
			} else if name == "historical prepared_primary scope-only without reasoning or mode" {
				assertJSONKeysExact(t, name+".settings", top["settings"], "version", "scope")
			}
		})
	}
}

func TestNormalizeTranscriptAggregationAndGroupingWithAgentMeta(t *testing.T) {
	const storedAt = "2026-11-13T07:01:02.345Z"
	plain := func(records []string) []TranscriptRecord {
		out := make([]TranscriptRecord, 0, len(records))
		for idx, r := range records {
			out = append(out, TranscriptRecord{Offset: int64(idx * 2048), Prefix: "o", Cursor: 10, HasCursor: true, Raw: json.RawMessage(r)})
		}
		return out
	}

	userRec := func(text, meta string) string {
		if meta != "" {
			meta = `,"__agent_meta":` + meta
		}
		return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]` + meta + `}`
	}
	toolResp := func(id, callID, text, meta string) string {
		if meta != "" {
			meta = `,"__agent_meta":` + meta
		}
		return `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"` + id + `","output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]},{"type":"function_call","call_id":"` + callID + `","name":"read","arguments":"{}"}]}` + meta + `}`
	}
	textResp := func(id, text, meta string) string {
		if meta != "" {
			meta = `,"__agent_meta":` + meta
		}
		return `{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"` + id + `","output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]}]}` + meta + `}`
	}
	emptyResp := func(id, meta string) string {
		if meta != "" {
			meta = `,"__agent_meta":` + meta
		}
		return `{"type":"response.completed","session_turn":1,"session_step":0,"response":{"id":"` + id + `","output":[]}` + meta + `}`
	}
	toolOut := func(callID, meta string) string {
		if meta != "" {
			meta = `,"__agent_meta":` + meta
		}
		return `{"type":"function_call_output","call_id":"` + callID + `","output":"done"` + meta + `}`
	}

	t.Run("equal UI and settings across tool aggregate, with empty-first and steer-split", func(t *testing.T) {
		withMeta := plain([]string{
			userRec("go", `{"stored_at":"`+storedAt+`","settings":{"version":1,"scope":"requested","model_ref":"SECRET_M","mode":"plan"},"ui":{"version":1,"turn_id":"t1","client_message_id":"c1","kind":"user"}}`),
			emptyResp("r0", `{"ui":{"version":1,"turn_id":"t-other"},"settings":{"version":1,"scope":"requested","mode":"normal"}}`),
			toolResp("r1", "call-1", "step1 ", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","model_ref":"SECRET_A","mode":"plan"}}`),
			toolOut("call-1", `{"stored_at":"`+storedAt+`","ui":{"version":1,"turn_id":"t-tool","client_message_id":"c-tool","kind":"steer"}}`),
			textResp("r2", "step2", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","model_ref":"SECRET_B","mode":"plan"}}`),
			userRec("steer now", `{"stored_at":"`+storedAt+`","ui":{"version":1,"turn_id":"t1","client_message_id":"c2","kind":"steer"}}`),
			textResp("r3", "after steer", `{"ui":{"version":1,"turn_id":"t1"}}`),
			userRec("stop hook", `{"stored_at":"`+storedAt+`","ui":{"version":1,"turn_id":"t1","kind":"stop_hook"}}`),
			textResp("r4", "after stop", `{"ui":{"version":1,"turn_id":"t1"}}`),
			toolOut("orphan-call", `{"stored_at":"`+storedAt+`","ui":{"version":1,"turn_id":"t-orphan","client_message_id":"c-orphan","kind":"user"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
		})
		withoutMeta := plain([]string{
			userRec("go", ""),
			emptyResp("r0", ""),
			toolResp("r1", "call-1", "step1 ", ""),
			toolOut("call-1", ""),
			textResp("r2", "step2", ""),
			userRec("steer now", ""),
			textResp("r3", "after steer", ""),
			userRec("stop hook", ""),
			textResp("r4", "after stop", ""),
			toolOut("orphan-call", ""),
		})

		got, err := NormalizeTranscript(withMeta)
		if err != nil {
			t.Fatal(err)
		}
		wantPlain, err := NormalizeTranscript(withoutMeta)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 7 {
			t.Fatalf("message count = %d, want 7", len(got))
		}
		// Semantic equivalence ignoring only newly authorized projection/user timestamp fields.
		if !reflect.DeepEqual(stripStep11ProjectionFields(got), wantPlain) {
			t.Fatalf("grouping/authoritative fields changed:\n got %+v\nwant %+v", stripStep11ProjectionFields(got), wantPlain)
		}
		// 0: initiating user
		if got[0].UI == nil || got[0].UI.TurnID != "t1" || got[0].UI.ClientMessageID != "c1" || got[0].UI.Kind != "user" {
			t.Fatalf("got[0].UI = %+v", got[0].UI)
		}
		if got[0].Settings == nil || got[0].Settings.Mode != "plan" {
			t.Fatalf("got[0].Settings = %+v", got[0].Settings)
		}
		// 1: tool-aggregated assistant (emptyResp did not poison, differing raw model_ref SECRET_A vs SECRET_B still shares allowlisted settings)
		if got[1].ID != "r1" || len(got[1].Steps) != 2 {
			t.Fatalf("got[1] = %+v", got[1])
		}
		if got[1].UI == nil || got[1].UI.TurnID != "t1" || got[1].UI.ClientMessageID != "" || got[1].UI.Kind != "" {
			t.Fatalf("got[1].UI = %+v", got[1].UI)
		}
		if got[1].Settings == nil || got[1].Settings.Mode != "plan" {
			t.Fatalf("got[1].Settings = %+v", got[1].Settings)
		}
		// 2: steer user does not inherit settings
		if got[2].Settings != nil || got[2].UI == nil || got[2].UI.Kind != "steer" || got[2].UI.ClientMessageID != "c2" {
			t.Fatalf("got[2] steer = %+v", got[2])
		}
		// 4: stop_hook user does not inherit settings
		if got[4].Settings != nil || got[4].UI == nil || got[4].UI.Kind != "stop_hook" {
			t.Fatalf("got[4] stop_hook = %+v", got[4])
		}
		// 6: orphan tool output acquires no UI, settings, or stored_at timestamp
		if got[6].UI != nil || got[6].Settings != nil || got[6].Timestamp != "" {
			t.Fatalf("got[6] orphan tool = %+v", got[6])
		}
	})

	t.Run("sticky omission on missing/conflicting UI and independent settings", func(t *testing.T) {
		// Step 1: UI t1 + Settings plan
		// Step 2: UI t2 (conflicts!) + Settings plan (matches!) -> UI nil, Settings preserved
		// Step 3: UI t1 (later match must NOT restore UI!) + Settings plan
		conflictUI := plain([]string{
			toolResp("r1", "c1", "1", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
			toolOut("c1", ""),
			toolResp("r2", "c2", "2", `{"ui":{"version":1,"turn_id":"t2"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
			toolOut("c2", ""),
			textResp("r3", "3", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
		})
		msgs, err := NormalizeTranscript(conflictUI)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].UI != nil {
			t.Fatalf("UI should be omitted after conflict and not restored: %+v", msgs)
		}
		if msgs[0].Settings == nil || msgs[0].Settings.Mode != "plan" {
			t.Fatalf("independent agreeing settings should survive UI conflict: %+v", msgs[0].Settings)
		}

		// Missing UI on first step cannot be filled by later step; conflicting settings cleared and not restored while matching UI stays.
		missingFirstAndConflictSettings := plain([]string{
			toolResp("r1", "c1", "1", `{"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
			toolOut("c1", ""),
			toolResp("r2", "c2", "2", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"normal"}}`),
			toolOut("c2", ""),
			textResp("r3", "3", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
		})
		msgs, err = NormalizeTranscript(missingFirstAndConflictSettings)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].UI != nil || msgs[0].Settings != nil {
			t.Fatalf("missing-first UI and conflicted settings must both stay nil: %+v", msgs[0])
		}

		// Matching UI survives settings conflict.
		uiSurvivesSettingsConflict := plain([]string{
			toolResp("r1", "c1", "1", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"plan"}}`),
			toolOut("c1", ""),
			textResp("r2", "2", `{"ui":{"version":1,"turn_id":"t1"},"settings":{"version":1,"scope":"requested","mode":"normal"}}`),
		})
		msgs, err = NormalizeTranscript(uiSurvivesSettingsConflict)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].UI == nil || msgs[0].UI.TurnID != "t1" || msgs[0].Settings != nil {
			t.Fatalf("UI should survive settings conflict: %+v", msgs[0])
		}

		// Non-rendering response after valid aggregate does not invalidate active aggregate.
		emptyAfterValid := plain([]string{
			toolResp("r1", "c1", "1", `{"ui":{"version":1,"turn_id":"t1"}}`),
			toolOut("c1", ""),
			emptyResp("r-empty", `{"ui":{"version":1,"turn_id":"t-other"}}`),
			textResp("r2", "2", `{"ui":{"version":1,"turn_id":"t1"}}`),
		})
		msgs, err = NormalizeTranscript(emptyAfterValid)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].UI == nil || msgs[0].UI.TurnID != "t1" {
			t.Fatalf("empty non-rendering response invalidated aggregate: %+v", msgs[0])
		}
	})
}

func TestStreamingRunAndIncrementsProjectLiveTurnID(t *testing.T) {
	run := NewStreamingRun("turn-live-42", "10:10 AM")
	msg, changed := run.Update(json.RawMessage(`{"type":"response.output_text.delta","delta":"hello"}`))
	if !changed {
		t.Fatal("expected delta to change message")
	}
	if msg.ID != "turn-live-42" || msg.UI == nil || msg.UI.TurnID != "turn-live-42" || msg.UI.ClientMessageID != "" || msg.UI.Kind != "" {
		t.Fatalf("streaming msg UI = %+v, id=%q", msg.UI, msg.ID)
	}
	if msg.Settings != nil {
		t.Fatalf("live streaming message must not reconstruct settings: %+v", msg.Settings)
	}
	encoded, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &obj); err != nil {
		t.Fatal(err)
	}
	assertJSONKeysExact(t, "live.ui", obj["ui"], "turnId")
	if _, hasSettings := obj["settings"]; hasSettings {
		t.Fatalf("live message unexpectedly serialized settings: %s", encoded)
	}

	// Empty run ID omits UI cleanly (never {}).
	anon := NewStreamingRun("", "10:10 AM")
	anonMsg := anon.Message("streaming")
	if anonMsg.UI != nil {
		t.Fatalf("empty-id StreamingRun UI = %+v, want nil", anonMsg.UI)
	}

	// Complete keeps ui.turnId and no settings.
	final := run.Complete(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-99","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}`))
	if final.ID != "turn-live-42" || final.Status != "complete" || final.UI == nil || final.UI.TurnID != "turn-live-42" || final.Settings != nil {
		t.Fatalf("Complete message = %+v", final)
	}

	// Increments keeps delta path when UI/Settings match, and falls back to ui.message when they differ.
	nextDelta := msg
	nextDelta.Parts = []Part{{Type: "text", Text: "hello world"}}
	nextDelta.UI = &MessageUI{TurnID: "turn-live-42"}
	if events := Increments(msg, nextDelta); len(events) != 1 || events[0].Name != "ui.delta" {
		t.Fatalf("matching UI Increments = %+v, want ui.delta", events)
	}
	changedUI := nextDelta
	changedUI.UI = &MessageUI{TurnID: "turn-other"}
	if events := Increments(msg, changedUI); len(events) != 1 || events[0].Name != "ui.message" {
		t.Fatalf("changed UI Increments = %+v, want ui.message", events)
	}
	changedSettings := nextDelta
	changedSettings.Settings = &MessageSettings{Version: 1, Scope: "requested", Mode: "plan"}
	if events := Increments(msg, changedSettings); len(events) != 1 || events[0].Name != "ui.message" {
		t.Fatalf("changed Settings Increments = %+v, want ui.message", events)
	}
}

func TestSubagentBuilderDoesNotLeakPrivateAgentMeta(t *testing.T) {
	builder := NewSubagentBuilder("explore", SubagentLimits{})
	line := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"subagent answer"}]}]},"__agent_meta":{"stored_at":"2026-11-13T07:01:02.345Z","settings":{"version":1,"scope":"requested","model_ref":"SECRET_SUB_REF","profile":"SECRET_SUB_PROF","model_path":"/secret/sub.json","modelid":"SECRET_SUB_ID","provider":"SECRET_SUB_PROV","app_version":"SECRET_SUB_VER"},"ui":{"version":1,"turn_id":"sub-turn","client_message_id":"sub-cid","kind":"user"}}}`
	builder.Add(0, []byte(line))
	snapshot := builder.Snapshot()
	if len(snapshot.Steps) != 1 || len(snapshot.Steps[0].Parts) != 1 || snapshot.Steps[0].Parts[0].Text != "subagent answer" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	assertNoPrivateSentinels(t, "subagent snapshot", string(encoded))
}

func TestMessageSettingsEqualComparesTheSelectionPair(t *testing.T) {
	base := MessageSettings{Version: 1, Scope: "prepared_primary", Provider: "openai", Model: "gpt-5"}
	same := base
	if !messageSettingsEqual(&base, &same) {
		t.Fatal("equal pairs differ")
	}
	provider, model := base, base
	provider.Provider = "other"
	model.Model = "other"
	if messageSettingsEqual(&base, &provider) || messageSettingsEqual(&base, &model) {
		t.Fatal("a differing pair member compares equal")
	}
}

// The projection checks scope and both members itself, whatever built the value.
func TestProjectUserSettingsRequiresPreparedScopeAndWholePair(t *testing.T) {
	prepared := transcript.MetaScopePreparedPrimary
	for name, tc := range map[string]struct {
		in   *transcript.SettingsMeta
		pair bool
	}{
		"whole pair":      {&transcript.SettingsMeta{Scope: prepared, Provider: "openai", Model: "gpt-5"}, true},
		"requested scope": {&transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, Provider: "openai", Model: "gpt-5"}, false},
		"provider only":   {&transcript.SettingsMeta{Scope: prepared, Provider: "openai"}, false},
		"model only":      {&transcript.SettingsMeta{Scope: prepared, Model: "gpt-5"}, false},
	} {
		got := ProjectUserSettings(tc.in)
		if got == nil || (got.Provider != "" && got.Model != "") != tc.pair || (!tc.pair && (got.Provider != "" || got.Model != "")) {
			t.Fatalf("%s: %+v, want pair=%v", name, got, tc.pair)
		}
	}
	if ProjectUserSettings(nil) != nil {
		t.Fatal("nil settings project")
	}
}

// The effort bound applies to a complete pair only; a row without one projects as before.
func TestProjectUserSettingsBoundsTheEffortOfACompletePairOnly(t *testing.T) {
	prepared := transcript.MetaScopePreparedPrimary
	long := strings.Repeat("e", MaxUserEffortBytes+1)
	for name, tc := range map[string]struct {
		effort string
		want   string // "" means no reasoning
	}{
		"explicit none":       {"none", "none"},
		"dots and dashes":     {"xhigh-2.5_a", "xhigh-2.5_a"},
		"empty":               {"", ""},
		"longest allowed":     {strings.Repeat("e", MaxUserEffortBytes), strings.Repeat("e", MaxUserEffortBytes)},
		"one byte over":       {long, ""},
		"space":               {"high effort", ""},
		"non-ascii":           {"h\u00efgh", ""},
		"slash":               {"a/b", ""},
		"newline":             {"high\n", ""},
		"huge but admissible": {strings.Repeat("e", 3000), ""},
	} {
		got := ProjectUserSettings(&transcript.SettingsMeta{Scope: prepared, Provider: "openai", Model: "gpt-5", ReasoningEffort: tc.effort})
		if got == nil || got.Provider != "openai" || got.Model != "gpt-5" {
			t.Fatalf("%s: pair lost: %+v", name, got)
		}
		if tc.want == "" && got.Reasoning != nil || tc.want != "" && (got.Reasoning == nil || got.Reasoning.Effort != tc.want) {
			t.Fatalf("%s: reasoning = %+v, want %q", name, got.Reasoning, tc.want)
		}
	}
	for name, in := range map[string]*transcript.SettingsMeta{
		"requested":        {Scope: transcript.MetaScopeRequested, ReasoningEffort: long},
		"prepared no pair": {Scope: prepared, ReasoningEffort: long},
		"half pair":        {Scope: prepared, Provider: "openai", ReasoningEffort: long},
	} {
		got := ProjectUserSettings(in)
		if got == nil || got.Reasoning == nil || got.Reasoning.Effort != long || got.Provider != "" || got.Model != "" {
			t.Fatalf("%s changed: %+v", name, got)
		}
	}
}

func TestWireEffortRequiresANonemptyBoundedToken(t *testing.T) {
	if wireEffort("") || !wireEffort("none") || wireEffort("a b") || wireEffort(strings.Repeat("a", MaxUserEffortBytes+1)) {
		t.Fatal("wireEffort does not follow the token rule")
	}
}
