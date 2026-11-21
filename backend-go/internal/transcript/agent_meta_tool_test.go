package transcript

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func toolInt(value int) *int       { return &value }
func toolInt64(value int64) *int64 { return &value }

// fullToolMeta sets every field, so a test sees each tier.
func fullToolMeta() *ToolMeta {
	return &ToolMeta{
		V: 1, OK: false, Code: "nonzero_exit", Status: "error",
		ExitCode: toolInt(0), Signal: "SIGTERM", State: "done",
		Summary: "ran the tests", MS: 1234,
		Agent: "coder", Transcript: "t/child", CallerTranscript: "t/parent", Model: "m-1",
		Truncated: true, Tags: []string{"a", "b"}, Ref: "r1", RefTranscript: "t/ref",
		Conversation: &AsyncConversation{Reason: "user_message", Message: "hi", ElapsedMS: toolInt64(0), RemainingMS: toolInt64(5)},
	}
}

// Every field is written in its tier order and read back as it was given.
func TestEncodeToolRecordMetaWritesEveryTierAndRoundTrips(t *testing.T) {
	tool := fullToolMeta()
	got := string(encodeToolRecordMeta(tool, DefaultMetaMaxBytes))
	want := `{"tool":{"v":1,"ok":false,"code":"nonzero_exit","status":"error",` +
		`"conversation":{"reason":"user_message","message":"hi","elapsed_ms":0,"remaining_ms":5},` +
		`"state":"done","exit_code":0,"signal":"SIGTERM","truncated":true,"ms":1234,` +
		`"agent":"coder","transcript":"t/child","caller_transcript":"t/parent","model":"m-1",` +
		`"tags":["a","b"],"summary":"ran the tests","ref":"r1","ref_transcript":"t/ref"}}`
	if got != want {
		t.Fatalf("encoded\n got %s\nwant %s", got, want)
	}
	if decoded := DecodeMeta(json.RawMessage(got)).Tool; !reflect.DeepEqual(decoded, tool) {
		t.Fatalf("DecodeMeta = %+v, want %+v", decoded, tool)
	}
	record := `{"type":"function_call_output","call_id":"c","output":"x","` + MetaField + `":` + got + `}`
	if decoded := ReadMeta([]byte(record)).Tool; !reflect.DeepEqual(decoded, tool) {
		t.Fatalf("ReadMeta = %+v, want %+v", decoded, tool)
	}
	// The encoding is what encoding/json reads too.
	var generic struct {
		Tool ToolMeta `json:"tool"`
	}
	if err := json.Unmarshal([]byte(got), &generic); err != nil || !reflect.DeepEqual(&generic.Tool, tool) {
		t.Fatalf("json.Unmarshal = %+v, %v", generic.Tool, err)
	}
	// A zero version is the current one; an unknown one and nil write nothing.
	zero := *tool
	zero.V = 0
	if string(encodeToolRecordMeta(&zero, DefaultMetaMaxBytes)) != want {
		t.Fatal("version 0 is not written as version 1")
	}
	other := *tool
	other.V = 2
	if encodeToolRecordMeta(&other, DefaultMetaMaxBytes) != nil || encodeToolRecordMeta(nil, DefaultMetaMaxBytes) != nil {
		t.Fatal("an unknown version or nil was written")
	}
}

// 0 and unknown stay distinct for exit_code and the conversation times; zero values are left out.
func TestEncodeToolRecordMetaKeepsZeroDistinctFromUnknown(t *testing.T) {
	for name, test := range map[string]struct {
		tool ToolMeta
		want string
	}{
		"minimal":                     {ToolMeta{OK: true}, `{"tool":{"v":1,"ok":true}}`},
		"exit 0":                      {ToolMeta{OK: true, ExitCode: toolInt(0)}, `{"tool":{"v":1,"ok":true,"exit_code":0}}`},
		"exit negative":               {ToolMeta{OK: false, ExitCode: toolInt(-1)}, `{"tool":{"v":1,"ok":false,"exit_code":-1}}`},
		"zero ms and false truncated": {ToolMeta{OK: true, MS: 0, Truncated: false}, `{"tool":{"v":1,"ok":true}}`},
		"times 0": {ToolMeta{OK: true, Conversation: &AsyncConversation{Reason: "r", ElapsedMS: toolInt64(0), RemainingMS: toolInt64(0)}},
			`{"tool":{"v":1,"ok":true,"conversation":{"reason":"r","elapsed_ms":0,"remaining_ms":0}}}`},
		"times unknown": {ToolMeta{OK: true, Conversation: &AsyncConversation{Reason: "r"}}, `{"tool":{"v":1,"ok":true,"conversation":{"reason":"r"}}}`},
		"no reason":     {ToolMeta{OK: true, Conversation: &AsyncConversation{Message: "m"}}, `{"tool":{"v":1,"ok":true}}`},
		"invalid utf8 is left out": {ToolMeta{OK: false, Code: "c\xff", Status: "s\xff", Agent: "a", Tags: []string{"\xff", "", "t"}},
			`{"tool":{"v":1,"ok":false,"agent":"a","tags":["t"]}}`},
	} {
		got := string(encodeToolRecordMeta(&test.tool, DefaultMetaMaxBytes))
		if got != test.want {
			t.Errorf("%s: got %s, want %s", name, got, test.want)
			continue
		}
		decoded := DecodeMeta(json.RawMessage(got)).Tool
		expected := test.tool.Clone()
		expected.V = 1
		if name == "no reason" {
			expected.Conversation = nil
		}
		if name == "invalid utf8 is left out" {
			expected.Code, expected.Status, expected.Tags = "", "", []string{"t"}
		}
		if !reflect.DeepEqual(decoded, &expected) {
			t.Errorf("%s: decoded %+v, want %+v", name, decoded, &expected)
		}
	}
}

// The cap is never exceeded, the value is always valid JSON, and the core survives every cap
// it fits in, whatever else is shed.
func TestEncodeToolRecordMetaNeverExceedsTheCap(t *testing.T) {
	heavy := fullToolMeta()
	heavy.Code = "c\"\\\n"
	heavy.Summary = strings.Repeat("é\"\\\n<>&日本", 300)
	heavy.Conversation.Message = strings.Repeat("ü\n\"😀", 300)
	heavy.Tags = []string{strings.Repeat("t", 40), "x\"y", strings.Repeat("日", 30), "z"}
	heavy.Agent, heavy.Ref = strings.Repeat("a", 500), strings.Repeat("r", 3000)
	core := len(`{"tool":{"v":1,"ok":false,"code":"c\"\\\n"}}`)
	caps := []int{1, 20, core - 1, core, 64, 96, 128, 4096, 65536, MetaEnvelopeMaxBytes + 1000}
	for limit := core; limit < 900; limit++ {
		caps = append(caps, limit)
	}
	for _, limit := range caps {
		out := encodeToolRecordMeta(heavy, limit)
		effective := min(limit, MetaEnvelopeMaxBytes)
		if limit <= 0 {
			effective = DefaultMetaMaxBytes
		}
		if effective < core {
			if out != nil {
				t.Fatalf("cap %d below the core %d wrote %s", limit, core, out)
			}
			continue
		}
		if out == nil || len(out) > effective || !json.Valid(out) {
			t.Fatalf("cap %d: %d bytes %s", limit, len(out), out)
		}
		decoded := DecodeMeta(out).Tool
		if decoded == nil || decoded.OK || decoded.Code != heavy.Code {
			t.Fatalf("cap %d: core lost in %s", limit, out)
		}
		// What is shortened stays a UTF-8 prefix of the original, marked when cut.
		if summary := decoded.Summary; summary != "" && summary != heavy.Summary {
			if !strings.HasSuffix(summary, metaCutMarker) || !strings.HasPrefix(heavy.Summary, strings.TrimSuffix(summary, metaCutMarker)) || !utf8.ValidString(summary) {
				t.Fatalf("cap %d: summary %q", limit, summary)
			}
		}
		if conversation := decoded.Conversation; conversation != nil && conversation.Message != "" && conversation.Message != heavy.Conversation.Message {
			message := conversation.Message
			if !strings.HasSuffix(message, metaCutMarker) || !strings.HasPrefix(heavy.Conversation.Message, strings.TrimSuffix(message, metaCutMarker)) {
				t.Fatalf("cap %d: message %q", limit, message)
			}
		}
		for index, tag := range decoded.Tags {
			if tag != heavy.Tags[index] {
				t.Fatalf("cap %d: tags %q are not a prefix of %q", limit, decoded.Tags, heavy.Tags)
			}
		}
	}
	// A code that alone is over the cap writes nothing rather than ok without its code.
	if out := encodeToolRecordMeta(&ToolMeta{OK: false, Code: strings.Repeat("c", 100)}, 64); out != nil {
		t.Fatalf("a code over the cap wrote %s", out)
	}
}

// Under a tight cap the higher tiers win and a later field that still fits is kept.
func TestEncodeToolRecordMetaAdmitsByPriority(t *testing.T) {
	tool := &ToolMeta{OK: false, Code: "x", Status: "error", State: "running", Summary: strings.Repeat("s", 200), Ref: "r"}
	// Core and status take 55 bytes: the state (18 more) is over 65, the summary has less
	// than 16 bytes left, and the ref (10 more) still fits.
	if got, want := string(encodeToolRecordMeta(tool, 65)), `{"tool":{"v":1,"ok":false,"code":"x","status":"error","ref":"r"}}`; got != want {
		t.Fatalf("cap 65: got %s, want %s", got, want)
	}
	// With 96 the state fits, the summary still has less than 16 bytes, and the ref fits.
	if got, want := string(encodeToolRecordMeta(tool, 96)), `{"tool":{"v":1,"ok":false,"code":"x","status":"error","state":"running","ref":"r"}}`; got != want {
		t.Fatalf("cap 96: got %s, want %s", got, want)
	}
	// With 106 the summary is shortened into the 22 bytes left, and the ref no longer fits.
	got := string(encodeToolRecordMeta(tool, 106))
	if want := `{"tool":{"v":1,"ok":false,"code":"x","status":"error","state":"running","summary":"` + strings.Repeat("s", 17) + `..."}}`; got != want || len(got) != 106 {
		t.Fatalf("cap 106: got %s (%d), want %s", got, len(got), want)
	}
	// With less than 16 bytes left a summary that does not fit whole is left out, one that
	// fits whole is kept.
	short := &ToolMeta{OK: true, Summary: strings.Repeat("s", 40)}
	base := len(`{"tool":{"v":1,"ok":true,"summary":}}`)
	if got := string(encodeToolRecordMeta(short, base+15)); got != `{"tool":{"v":1,"ok":true}}` {
		t.Fatalf("15 bytes left: %s", got)
	}
	if got := string(encodeToolRecordMeta(short, base+16)); got != `{"tool":{"v":1,"ok":true,"summary":"sssssssssss..."}}` || len(got) != base+16 {
		t.Fatalf("16 bytes left: %s", got)
	}
	tiny := &ToolMeta{OK: true, Summary: "hey"}
	if got := string(encodeToolRecordMeta(tiny, base+5)); got != `{"tool":{"v":1,"ok":true,"summary":"hey"}}` {
		t.Fatalf("whole short summary: %s", got)
	}
	// Tags shed from the end; a conversation keeps its reason and times before its message.
	tagged := &ToolMeta{OK: true, Tags: []string{"aaaa", "bbbb", "cccc"}}
	tagBase := len(`{"tool":{"v":1,"ok":true,"tags":[]}}`)
	if got := string(encodeToolRecordMeta(tagged, tagBase+13)); got != `{"tool":{"v":1,"ok":true,"tags":["aaaa","bbbb"]}}` {
		t.Fatalf("tags prefix: %s", got)
	}
	if got := string(encodeToolRecordMeta(tagged, tagBase+5)); got != `{"tool":{"v":1,"ok":true}}` {
		t.Fatalf("no tag fits: %s", got)
	}
	talk := &ToolMeta{OK: true, Conversation: &AsyncConversation{Reason: "r", Message: "日本語のメッセージ", ElapsedMS: toolInt64(7)}}
	talkBase := len(`{"tool":{"v":1,"ok":true,"conversation":{"reason":"r","elapsed_ms":7}}}`)
	if got := string(encodeToolRecordMeta(talk, talkBase)); got != `{"tool":{"v":1,"ok":true,"conversation":{"reason":"r","elapsed_ms":7}}}` {
		t.Fatalf("message left out: %s", got)
	}
	// 11 for ,"message": and 2 quotes, 3 for the marker: room for two 3-byte runes.
	if got := string(encodeToolRecordMeta(talk, talkBase+11+2+3+6)); got != `{"tool":{"v":1,"ok":true,"conversation":{"reason":"r","message":"日本...","elapsed_ms":7}}}` {
		t.Fatalf("message cut: %s", got)
	}
	if got := encodeToolRecordMeta(talk, talkBase-1); string(got) != `{"tool":{"v":1,"ok":true}}` {
		t.Fatalf("conversation dropped: %s", got)
	}
}

// A cut never splits an escape or a rune, and a whole value is appendJSONString's encoding.
func TestCutMetaStringCountsEscaping(t *testing.T) {
	for _, value := range []string{"plain", "a\"b\\c\nd\x01e", "日本語😀", "<&>\u2028"} {
		whole := appendJSONString(nil, value)
		for limit := 0; limit <= len(whole)+2; limit++ {
			got, cut := cutMetaString(value, limit)
			if limit >= len(whole) {
				if cut || string(got) != string(whole) {
					t.Fatalf("%q limit %d: %s cut %v, want whole %s", value, limit, got, cut, whole)
				}
				continue
			}
			if !cut {
				t.Fatalf("%q limit %d: not reported as cut", value, limit)
			}
			if got == nil {
				continue
			}
			var decoded string
			if len(got) > limit || json.Unmarshal(got, &decoded) != nil || !strings.HasSuffix(decoded, metaCutMarker) ||
				!strings.HasPrefix(value, strings.TrimSuffix(decoded, metaCutMarker)) || decoded == metaCutMarker {
				t.Fatalf("%q limit %d: %s", value, limit, got)
			}
		}
	}
}

// A malformed tool part reads as absent, a malformed optional field is left out on its own,
// and neither touches the other parts.
func TestDecodeToolMetaIsFailSafe(t *testing.T) {
	stamp := `"stored_at":"2026-11-13T07:01:02.345Z"`
	for name, test := range map[string]struct {
		tool string
		want *ToolMeta
	}{
		"not an object":               {`[1]`, nil},
		"string":                      {`"x"`, nil},
		"version 2":                   {`{"v":2,"ok":true}`, nil},
		"version text":                {`{"v":"1","ok":true}`, nil},
		"no version":                  {`{"ok":true}`, nil},
		"no ok":                       {`{"v":1}`, nil},
		"ok not bool":                 {`{"v":1,"ok":"true"}`, nil},
		"ok null":                     {`{"v":1,"ok":null}`, nil},
		"unknown keys":                {`{"v":1,"ok":true,"future":{"a":1},"z":[]}`, &ToolMeta{V: 1, OK: true}},
		"bad optionals":               {`{"v":1,"ok":false,"code":7,"status":"","exit_code":1.5,"truncated":"yes","ms":-3,"summary":null,"agent":["a"]}`, &ToolMeta{V: 1}},
		"exit too big":                {`{"v":1,"ok":false,"exit_code":9007199254740993}`, &ToolMeta{V: 1}},
		"tags not array":              {`{"v":1,"ok":true,"tags":"a"}`, &ToolMeta{V: 1, OK: true}},
		"tags with null":              {`{"v":1,"ok":true,"tags":["a",null]}`, &ToolMeta{V: 1, OK: true}},
		"tags with num":               {`{"v":1,"ok":true,"tags":["a",1],"state":"done"}`, &ToolMeta{V: 1, OK: true, State: "done"}},
		"conversation without reason": {`{"v":1,"ok":true,"conversation":{"message":"m"}}`, &ToolMeta{V: 1, OK: true}},
		"conversation not object":     {`{"v":1,"ok":true,"conversation":"r"}`, &ToolMeta{V: 1, OK: true}},
		"conversation bad fields": {`{"v":1,"ok":true,"conversation":{"reason":"r","message":3,"elapsed_ms":-1,"remaining_ms":"5","x":1}}`,
			&ToolMeta{V: 1, OK: true, Conversation: &AsyncConversation{Reason: "r"}}},
	} {
		raw := `{` + stamp + `,"tool":` + test.tool + `}`
		meta := DecodeMeta(json.RawMessage(raw))
		if !reflect.DeepEqual(meta.Tool, test.want) {
			t.Errorf("%s: tool %+v, want %+v", name, meta.Tool, test.want)
		}
		if meta.StoredAt == "" {
			t.Errorf("%s: the tool part changed stored_at", name)
		}
	}
	// An oversized envelope reads as absent as a whole.
	big := `{"tool":{"v":1,"ok":true,"summary":"` + strings.Repeat("s", MetaEnvelopeMaxBytes) + `"}}`
	if meta := DecodeMeta(json.RawMessage(big)); meta.Tool != nil {
		t.Fatal("oversized envelope was read")
	}
	record := `{"type":"function_call_output","call_id":"c","output":"x","` + MetaField + `":` + big + `}`
	if meta := ReadMeta([]byte(record)); meta.Tool != nil {
		t.Fatal("oversized record meta was read")
	}
}

// The facts the append was given are copied: changing them later changes nothing written.
func TestInputMetaCloneCopiesTheToolMeta(t *testing.T) {
	original := InputMeta{ToolByCallID: map[string]*ToolMeta{"c": fullToolMeta(), "nil": nil}}
	copied := original.Clone()
	source := original.ToolByCallID["c"]
	source.Code, *source.ExitCode, source.Tags[0] = "changed", 9, "changed"
	*source.Conversation.ElapsedMS, *source.Conversation.RemainingMS, source.Conversation.Reason = 9, 9, "changed"
	original.ToolByCallID["new"] = &ToolMeta{}
	if !reflect.DeepEqual(copied.ToolByCallID["c"], fullToolMeta()) {
		t.Fatalf("clone follows its source: %+v", copied.ToolByCallID["c"])
	}
	if len(copied.ToolByCallID) != 2 || copied.ToolByCallID["nil"] != nil {
		t.Fatalf("clone map %v", copied.ToolByCallID)
	}
	if empty := (InputMeta{}).Clone(); empty.ToolByCallID != nil {
		t.Fatalf("clone of nothing: %+v", empty)
	}
}

// A function_call_output gets its own tool meta, last, and nothing of the user data; a user
// record gets nothing of the tool meta; and the history and strip see through it.
func TestAppendWritesToolMetaOnFunctionCallOutputsOnly(t *testing.T) {
	output := func(callID string) []byte {
		return []byte(fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":"x"}`, callID))
	}
	items := [][]byte{policyUser, output("c1"), output("c2"), output("none"), policyDeveloper}
	tools := map[string]*ToolMeta{
		"c1":   {V: 1, OK: false, Code: "nonzero_exit", Status: "error", ExitCode: toolInt(2)},
		"c2":   {OK: true, Summary: "done"},
		"user": {OK: true}, // never matched: a user record has no call_id
	}
	all := MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, ToolResults: true}
	journal, store := policyStore(t, false)
	if _, err := store.AppendInputItemsWithMeta(all, InputMeta{Settings: policySetFacts, UI: policyUIFacts, ToolByCallID: tools}, items...); err != nil {
		t.Fatal(err)
	}
	lines := transcriptLines(t, journal.path)
	userMeta := `{` + policyStamp + `,` + policySettingsJS + `,` + policyUIJS + `}`
	wants := []string{
		userMeta,
		`{"tool":{"v":1,"ok":false,"code":"nonzero_exit","status":"error","exit_code":2}}`,
		`{"tool":{"v":1,"ok":true,"summary":"done"}}`,
		"",
		"",
	}
	for index, want := range wants {
		if got := policyMetaOf(lines[index]); got != want {
			t.Errorf("record %d meta %q, want %q (%s)", index, got, want, lines[index])
		}
		if !strings.HasSuffix(lines[index], "}") || (want != "" && !strings.HasSuffix(lines[index], `"`+MetaField+`":`+want+`}`)) {
			t.Errorf("record %d: MetaField is not the last member: %s", index, lines[index])
		}
	}
	if tool := ReadMeta([]byte(lines[1])).Tool; tool == nil || tool.Code != "nonzero_exit" || *tool.ExitCode != 2 {
		t.Fatalf("read back %+v", tool)
	}
	if meta := ReadMeta([]byte(lines[0])); meta.Tool != nil || meta.Settings == nil {
		t.Fatalf("user record meta %+v", meta)
	}
	if meta := ReadMeta([]byte(lines[1])); meta.StoredAt != "" || meta.Settings != nil || meta.UI != nil {
		t.Fatalf("tool record carries user data: %+v", meta)
	}

	// Without ToolResults, or without facts, the tool records are what the legacy append writes.
	offJournal, off := policyStore(t, false)
	noTools := all
	noTools.ToolResults = false
	if _, err := off.AppendInputItemsWithMeta(noTools, InputMeta{Settings: policySetFacts, UI: policyUIFacts, ToolByCallID: tools}, items...); err != nil {
		t.Fatal(err)
	}
	emptyJournal, empty := policyStore(t, false)
	if _, err := empty.AppendInputItemsWithMeta(all, InputMeta{}, items...); err != nil {
		t.Fatal(err)
	}
	legacyJournal, legacy := policyStore(t, false)
	if err := legacy.AppendInputItems(items...); err != nil {
		t.Fatal(err)
	}
	legacyLines := transcriptLines(t, legacyJournal.path)
	for _, other := range [][]string{transcriptLines(t, offJournal.path), transcriptLines(t, emptyJournal.path)} {
		for index := 1; index < len(items); index++ {
			if testBatchID.ReplaceAllString(other[index], "") != testBatchID.ReplaceAllString(legacyLines[index], "") {
				t.Errorf("record %d: %s, legacy %s", index, other[index], legacyLines[index])
			}
		}
	}

	// Dropping the trailing member gives the legacy record back, and the history never has it.
	for index, line := range lines {
		dropped, err := DropTrailingMeta([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		if testBatchID.ReplaceAllString(string(dropped), "") != testBatchID.ReplaceAllString(legacyLines[index], "") {
			t.Fatalf("record %d without meta %s, legacy %s", index, dropped, legacyLines[index])
		}
	}
	onHistory, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	legacyHistory, err := legacy.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(onHistory) != fmt.Sprint(legacyHistory) || strings.Contains(fmt.Sprint(onHistory), reservedFieldPrefix) {
		t.Fatalf("history differs:\n%q\n%q", onHistory, legacyHistory)
	}
	// strip-local --meta-only blanks the tool meta in place like the user meta.
	counts, err := StripLocalFields(journal.path, true, true)
	if err != nil || counts.Meta != 3 {
		t.Fatalf("strip counts %+v, %v", counts, err)
	}
	for index, line := range transcriptLines(t, journal.path) {
		if len(line) != len(lines[index]) || strings.Contains(line, MetaField) {
			t.Fatalf("record %d after strip: %s", index, line)
		}
	}
}

// A release record belongs to no tool in particular: the result of any tool that blocked on a
// handle (exec, subagent, profile_message, ...) and was stopped by the user keeps it, with the
// running state and the summary, through the record the transcript stores.
func TestToolMetaOfAStoppedStartCallKeepsItsConversation(t *testing.T) {
	tool := &ToolMeta{
		V: 1, OK: true, Status: "ok", State: "running",
		Summary:      "User stopped this wait and has a message for you: \"hurry\"\nThe background handle sub_1 is still running",
		Conversation: &AsyncConversation{Reason: "user_released_wait", Message: "hurry", ElapsedMS: toolInt64(1200), RemainingMS: toolInt64(3400)},
	}
	encoded := encodeToolRecordMeta(tool, DefaultMetaMaxBytes)
	if !strings.Contains(string(encoded), `"conversation":{"reason":"user_released_wait","message":"hurry","elapsed_ms":1200,"remaining_ms":3400}`) {
		t.Fatalf("encoded = %s", encoded)
	}
	record := `{"type":"function_call_output","call_id":"c","output":"x","` + MetaField + `":` + string(encoded) + `}`
	if decoded := ReadMeta([]byte(record)).Tool; !reflect.DeepEqual(decoded, tool) {
		t.Fatalf("ReadMeta = %+v, want %+v", decoded, tool)
	}
}
