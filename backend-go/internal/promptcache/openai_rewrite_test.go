package promptcache

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// requestBody joins input items into a session-style body (sorted top-level keys).
func requestBody(items ...string) json.RawMessage {
	return json.RawMessage(`{"input":[` + strings.Join(items, ",") + `],"model":"gpt-5.6","stream":true,"tools":[{"type":"function","name":"exec","parameters":{}}]}`)
}

const (
	devPrompt = `{"role":"developer","content":[{"type":"input_text","text":"You are jad"}]}`
	userQ1    = `{"type":"message","role":"user","content":[{"type":"input_text","text":"Q1"}]}`
	callC1    = `{"type":"function_call","call_id":"c1","name":"exec","arguments":"{}"}`
	outC1     = `{"type":"function_call_output","call_id":"c1","output":"tool \u003cone\u003e"}`
	answerA1  = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A1"}]}`
	userQ2    = `{"type":"message","role":"user","content":[{"type":"input_text","text":"Q2"}]}`
	callC2    = `{"type":"function_call","call_id":"c2","name":"exec","arguments":"{}"}`
	outC2     = `{"type":"function_call_output","call_id":"c2","output":"two"}`
)

func rebuild(t *testing.T, profile Profile, layout RequestLayout, body json.RawMessage) string {
	t.Helper()
	plugin, _ := LookupPlugin(profile.Provider)
	out, err := plugin.(ResponsesRewriter).Rebuild(body, PlanFor(APIResponses, profile, layout))
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if !json.Valid(out) {
		t.Fatalf("Rebuild produced invalid JSON: %s", out)
	}
	return string(out)
}

func TestRebuildWorkedExample(t *testing.T) {
	profile := mustParse(t, "openai-advanced", openaiAdvancedJSON)
	body := requestBody(devPrompt, userQ1, callC1, outC1, answerA1, userQ2, callC2, outC2)
	layout := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false})
	got := rebuild(t, profile, layout, body)
	want := `{"input":[` +
		`{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"},"text":"You are jad","type":"input_text"}],"role":"developer"},` +
		userQ1 + `,` + callC1 + `,` +
		`{"call_id":"c1","output":[{"text":"tool \u003cone\u003e","type":"input_text"}],"type":"function_call_output"},` +
		answerA1 + `,` +
		`{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q2","type":"input_text"}],"role":"user","type":"message"},` +
		callC2 + `,` +
		`{"call_id":"c2","output":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"two","type":"input_text"}],"type":"function_call_output"}` +
		`],"model":"gpt-5.6","prompt_cache_options":{"mode":"explicit","ttl":"30m"},"stream":true,"tools":[{"type":"function","name":"exec","parameters":{}}]}`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if again := rebuild(t, profile, layout, json.RawMessage(got)); again != got {
		t.Errorf("Rebuild is not idempotent:\n%s\n%s", got, again)
	}
}

func TestRebuildDedupKeepsLongestTTL(t *testing.T) {
	// Two anchors resolving to the same part merge into one marker keeping the longest TTL.
	plugin, _ := LookupPlugin("openai")
	rewriter := plugin.(ResponsesRewriter)
	body := requestBody(devPrompt, userQ1, answerA1)
	for name, anchors := range map[string][]Anchor{
		"long first":  {{Slot: SlotSystem, Index: 0, Forward: -1, TTL: "12h"}, {Slot: SlotCompaction, Index: 1, Floor: 0, Forward: -1, TTL: "12h"}, {Slot: SlotLastTurn, Index: 2, Floor: 1, Forward: -1, TTL: "30m"}},
		"short first": {{Slot: SlotSystem, Index: 0, Forward: -1, TTL: "12h"}, {Slot: SlotCompaction, Index: 1, Floor: 0, Forward: -1, TTL: "30m"}, {Slot: SlotLastTurn, Index: 2, Floor: 1, Forward: -1, TTL: "12h"}},
	} {
		out, err := rewriter.Rebuild(body, Plan{Mode: ModeAdvanced, Provider: "openai", TTL: "30m", Anchors: anchors})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := string(out)
		if n := strings.Count(got, breakpointKey); n != 2 {
			t.Fatalf("%s: %d markers in %s", name, n, got)
		}
		if !strings.Contains(got, `{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"},"text":"Q1"`) {
			t.Errorf("%s: merged marker does not carry 12h: %s", name, got)
		}
	}
}

func TestRebuildCanonicalizesEveryStringOutput(t *testing.T) {
	profile := mustParse(t, "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"enabled":false},"last_step":{"enabled":false}}}`)
	arrayOut := `{"type":"function_call_output","call_id":"c3","output":[{"type":"input_text","text":"kept"}]}`
	emptyOut := `{"type":"function_call_output","call_id":"c4","output":""}`
	custom := `{"type":"custom_tool_call_output","call_id":"c5","output":"raw"}`
	got := rebuild(t, profile, buildLayout(1, item{u, false}, item{r, false}, item{r, false}, item{r, false}, item{r, false}),
		requestBody(devPrompt, userQ1, outC1, arrayOut, emptyOut, custom))
	for _, want := range []string{
		`{"call_id":"c1","output":[{"text":"tool \u003cone\u003e","type":"input_text"}],"type":"function_call_output"}`,
		arrayOut,
		`{"call_id":"c4","output":[{"text":"","type":"input_text"}],"type":"function_call_output"}`,
		custom,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if n := strings.Count(got, breakpointKey); n != 1 {
		t.Errorf("%d markers, want BP1 only: %s", n, got)
	}
}

func TestRebuildBoundedScan(t *testing.T) {
	reasoning := `{"type":"reasoning","id":"r1","summary":[]}`
	hosted := `{"type":"web_search_call","id":"w1","status":"completed"}`
	// BP4 anchor Index 4, Floor 2: input[2..4] is call, reasoning, hosted → dropped, even
	// though input[1] (below the floor) is markable.
	plan := Plan{Mode: ModeAdvanced, Provider: "openai", TTL: "30m", Anchors: []Anchor{{Slot: SlotLastStep, Index: 4, Floor: 2, Forward: -1, TTL: "30m"}}}
	plugin, _ := LookupPlugin("openai")
	body := requestBody(devPrompt, userQ1, callC1, reasoning, hosted, answerA1)
	out, err := plugin.(ResponsesRewriter).Rebuild(body, plan)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(breakpointKey)) {
		t.Errorf("anchor escaped its bounds: %s", out)
	}
	// Index past the end is clamped; the backward scan skips the assistant answer.
	plan.Anchors[0] = Anchor{Slot: SlotLastStep, Index: 99, Floor: 0, Forward: -1, TTL: "30m"}
	out, err = plugin.(ResponsesRewriter).Rebuild(body, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q1"`)) || bytes.Count(out, []byte(breakpointKey)) != 1 {
		t.Errorf("clamped scan: %s", out)
	}
}

func TestRebuildForwardFallsBackToBackwardScan(t *testing.T) {
	plan := Plan{Mode: ModeAdvanced, TTL: "30m", Anchors: []Anchor{{Slot: SlotLastTurn, Index: 2, Floor: 1, Forward: 3, TTL: "30m"}}}
	plugin, _ := LookupPlugin("openai")
	// input[3] is an assistant message (not markable) → scan [1, 2] → output c1 at 2.
	out, err := plugin.(ResponsesRewriter).Rebuild(requestBody(devPrompt, userQ1, outC1, answerA1), plan)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"output":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"tool \u003cone\u003e"`)) {
		t.Errorf("got %s", out)
	}
}

func TestRebuildMarkableParts(t *testing.T) {
	plugin, _ := LookupPlugin("openai")
	mark := func(item string) string {
		t.Helper()
		plan := Plan{Mode: ModeAdvanced, TTL: "30m", Anchors: []Anchor{{Slot: SlotLastStep, Index: 1, Floor: 1, Forward: -1, TTL: "30m"}}}
		out, err := plugin.(ResponsesRewriter).Rebuild(requestBody(devPrompt, item), plan)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Input []json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		return string(decoded.Input[1])
	}
	for _, test := range []struct{ name, item, want string }{
		{"bare string user content", `{"role":"user","content":"hi"}`,
			`{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"hi","type":"input_text"}],"role":"user"}`},
		{"empty last text", `{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":""}]}`,
			`{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"a","type":"input_text"},{"type":"input_text","text":""}],"role":"user"}`},
		{"image last", `{"role":"system","content":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"u"}]}`,
			`{"content":[{"type":"input_text","text":"a"},{"image_url":"u","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"type":"input_image"}],"role":"system"}`},
		{"file", `{"role":"user","content":[{"type":"input_file","file_id":"f"}]}`,
			`{"content":[{"file_id":"f","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"type":"input_file"}],"role":"user"}`},
		{"empty bare string", `{"role":"user","content":""}`, `{"role":"user","content":""}`},
		{"assistant", answerA1, answerA1},
		{"assistant input_text", `{"role":"assistant","content":[{"type":"input_text","text":"x"}]}`, `{"role":"assistant","content":[{"type":"input_text","text":"x"}]}`},
		{"function call", callC1, callC1},
		{"custom tool output", `{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"x"}]}`, `{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"x"}]}`},
		{"output with only empty text", `{"type":"function_call_output","output":[{"type":"input_text","text":""}]}`, `{"type":"function_call_output","output":[{"type":"input_text","text":""}]}`},
	} {
		if got := mark(test.item); got != test.want {
			t.Errorf("%s:\ngot  %s\nwant %s", test.name, got, test.want)
		}
	}
}

func TestRebuildPreservesUnknownKeysAndNoPrompt(t *testing.T) {
	profile := mustParse(t, "p", openaiAdvancedJSON)
	body := json.RawMessage(`{"z_extra":{"b":2, "a":[1, 2]},"input":[` + userQ1 + `,` + callC1 + `,` + outC1 + `],"metadata":{"k":"v"},"model":"m"}`)
	builder := NewLayoutBuilder(-1)
	builder.Add(0, u, false, true)
	builder.Add(1, o, false, true)
	builder.Add(2, r, false, true)
	layout := builder.Layout()
	layout.ActiveRun = true
	got := rebuild(t, profile, layout, body)
	want := `{"input":[` + userQ1 + `,` + callC1 + `,{"call_id":"c1","output":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"tool \u003cone\u003e","type":"input_text"}],"type":"function_call_output"}],` +
		`"metadata":{"k":"v"},"model":"m","prompt_cache_options":{"mode":"explicit","ttl":"30m"},"z_extra":{"b":2, "a":[1, 2]}}`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRebuildTurnTransitionNoBP4OnTurn3Round1(t *testing.T) {
	profile := mustParse(t, "openai-advanced", openaiAdvancedJSON)
	// Turn 3 round 1: [devPrompt, userQ1, answerA1, userQ2, callC2, outC2, answerA2, userQ3]
	// Expect BP1 on devPrompt, BP3 forward on userQ3 (covering Turn 2), and NO BP4.
	userQ3 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"Q3"}]}`
	answerA2 := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A2"}]}`
	layout := buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false})
	body := requestBody(devPrompt, userQ1, answerA1, userQ2, callC2, outC2, answerA2, userQ3)
	got := rebuild(t, profile, layout, body)
	if n := strings.Count(got, breakpointKey); n != 2 {
		t.Fatalf("Turn 3 round 1: got %d markers, want 2 (BP1 + BP3 only): %s", n, got)
	}
	if !strings.Contains(got, `"text":"You are jad"`) || !strings.Contains(got, `{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q3"`) {
		t.Fatalf("Turn 3 round 1 missing BP1 or BP3 forward on Q3: %s", got)
	}
	if strings.Contains(got, `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"two"`) {
		t.Fatalf("Turn 2 outC2 must not still carry BP4 on Turn 3 round 1: %s", got)
	}
}

func TestRebuildErrors(t *testing.T) {
	plugin, _ := LookupPlugin("openai")
	rewriter := plugin.(ResponsesRewriter)
	advanced := Plan{Mode: ModeAdvanced, TTL: "30m"}
	for _, test := range []struct {
		name string
		body string
		plan Plan
		want string
	}{
		{"standard plan", `{"input":[]}`, Plan{Mode: ModeStandard}, "advanced plan"},
		{"not an object", `[]`, advanced, "request body must be a JSON object"},
		{"invalid", `{`, advanced, "request body must be a JSON object"},
		{"input missing", `{"model":"m"}`, advanced, "request input must be a JSON array"},
		{"input string", `{"input":"hi"}`, advanced, "request input must be a JSON array"},
		{"input null", `{"input":null}`, advanced, "request input must be a JSON array"},
	} {
		if _, err := rewriter.Rebuild(json.RawMessage(test.body), test.plan); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", test.name, err, test.want)
		}
	}
}

// TestRebuildRandomBodies checks random bodies and layouts: at most four markers, only on
// markable parts, valid JSON, idempotent output.
func TestRebuildRandomBodies(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	profile := mustParse(t, "p", openaiAdvancedJSON)
	pool := []struct {
		json string
		kind ItemKind
	}{
		{userQ1, u}, {`{"role":"user","content":"bare"}`, u}, {callC1, o}, {outC1, r}, {answerA1, o},
		{`{"type":"reasoning","summary":[]}`, o}, {`{"type":"custom_tool_call_output","output":"x"}`, r},
		{`{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"u"}]}`, r},
	}
	for round := range 500 {
		items := []string{devPrompt}
		builder := NewLayoutBuilder(0)
		compaction := rng.Intn(4)
		for index := range rng.Intn(15) {
			if rng.Intn(5) == 0 {
				items = append(items, `{"role":"developer","content":"state"}`) // inline state block
			}
			pick := pool[rng.Intn(len(pool))]
			builder.Add(len(items), pick.kind, rng.Intn(5) == 0, index >= compaction)
			items = append(items, pick.json)
		}
		layout := builder.Layout()
		layout.ActiveRun = true
		strided := withStrides(profile, 1+rng.Intn(2), 1+rng.Intn(2))
		got := rebuild(t, strided, layout, requestBody(items...))
		if n := strings.Count(got, breakpointKey); n > 4 {
			t.Fatalf("round %d: %d markers: %s", round, n, got)
		}
		var decoded struct {
			Input []map[string]json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal([]byte(got), &decoded); err != nil {
			t.Fatal(err)
		}
		for index, it := range decoded.Input {
			if !bytes.Contains(it["content"], []byte(breakpointKey)) && !bytes.Contains(it["output"], []byte(breakpointKey)) {
				continue
			}
			var head itemHead
			_ = json.Unmarshal(mustJSON(it), &head)
			if !(isMessageType(head.Type) && markableRoles[head.Role]) && head.Type != functionOutput {
				t.Fatalf("round %d: marker on non-markable item %d: %s", round, index, got)
			}
		}
		if again := rebuild(t, strided, layout, json.RawMessage(got)); again != got {
			t.Fatalf("round %d: Rebuild is not idempotent:\n%s\n%s", round, got, again)
		}
	}
}

func mustJSON(value any) []byte {
	out, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprint(err))
	}
	return out
}

func TestRebuildBP3Disabled(t *testing.T) {
	profile := mustParse(t, "no-bp3", `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{
		"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_turn":{"enabled":false},"last_step":{"every":1,"ttl":"30m"}}}`)
	userQ3 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"Q3"}]}`
	answerA2 := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A2"}]}`

	// Turn 3 round 1: BP1 on devPrompt, BP4 on Q3 (no BP3, explicit options).
	layout := buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false})
	body := requestBody(devPrompt, userQ1, answerA1, userQ2, callC2, outC2, answerA2, userQ3)
	got := rebuild(t, profile, layout, body)
	if n := strings.Count(got, breakpointKey); n != 2 {
		t.Fatalf("Turn 3 round 1: got %d markers, want 2: %s", n, got)
	}
	if !strings.Contains(got, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) ||
		!strings.Contains(got, `{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q3","type":"input_text"}],"role":"user","type":"message"}`) {
		t.Fatalf("Turn 3 round 1 missing explicit options or BP4 on Q3: %s", got)
	}

	// Pure chat with every:2 across 3 turns: BP1 on devPrompt + BP4 pinned on Q2.
	chatProfile := withStrides(profile, 1, 2)
	chatLayout := buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{u, false})
	chatBody := requestBody(devPrompt, userQ1, answerA1, userQ2, answerA2, userQ3)
	chatGot := rebuild(t, chatProfile, chatLayout, chatBody)
	if n := strings.Count(chatGot, breakpointKey); n != 2 ||
		!strings.Contains(chatGot, `{"content":[{"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q2","type":"input_text"}],"role":"user","type":"message"}`) {
		t.Fatalf("pure chat every:2: %s", chatGot)
	}
}

func TestRebuildBP4Disabled(t *testing.T) {
	profile := mustParse(t, "no-bp4", `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{
		"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_step":{"enabled":false}}}`)
	// History with compaction items [1..2] and turn 2 [3..5].
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, false)
	builder.Add(2, o, false, false)
	builder.Add(3, u, false, true)
	builder.Add(4, o, false, true)
	builder.Add(5, r, false, true)
	layout := builder.Layout()
	layout.ActiveRun = true

	body := requestBody(devPrompt, userQ1, answerA1, userQ2, callC2, outC2)
	got := rebuild(t, profile, layout, body)
	// Emits mode:"implicit" with ttl:"30m" AND explicit BP1 (devPrompt) + BP2 (Q1, since A1 is assistant), no BP3/BP4 on Q2 or outC2.
	if !strings.Contains(got, `"prompt_cache_options":{"mode":"implicit","ttl":"30m"}`) {
		t.Fatalf("want implicit prompt_cache_options: %s", got)
	}
	if n := strings.Count(got, breakpointKey); n != 2 {
		t.Fatalf("got %d markers, want 2 (BP1 + BP2 only): %s", n, got)
	}
	if !strings.Contains(got, `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"},"text":"You are jad"`) ||
		!strings.Contains(got, `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"},"text":"Q1"`) ||
		strings.Contains(got, `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}`) {
		t.Fatalf("unexpected markers: %s", got)
	}
	if again := rebuild(t, profile, layout, json.RawMessage(got)); again != got {
		t.Errorf("Rebuild is not idempotent:\n%s\n%s", got, again)
	}
}
