package promptcache

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type ctxMarker struct{}

func TestPrepareNoOps(t *testing.T) {
	disabled, _ := Builtin("disabled")
	standard, _ := Builtin("standard")
	advanced := mustParse(t, "p", openaiAdvancedJSON)
	body := json.RawMessage(`{"input":[` + userQ1 + `], "prompt_cache_options":{"mode":"implicit"}}`)
	for _, test := range []struct {
		name    string
		api     string
		profile Profile
	}{
		{"zero responses", APIResponses, Profile{}},
		{"zero anthropic", APIAnthropicMessages, Profile{}},
		{"disabled responses", APIResponses, disabled},
		{"disabled anthropic", APIAnthropicMessages, disabled},
		{"standard chat", APIChatCompletions, standard},
		{"advanced chat", APIChatCompletions, advanced},
	} {
		ctx := context.WithValue(context.Background(), ctxMarker{}, test.name)
		gotCtx, gotBody, err := Prepare(ctx, test.api, test.profile, body)
		if err != nil || gotCtx != ctx || string(gotBody) != string(body) {
			t.Errorf("%s: changed the request (err %v): %s", test.name, err, gotBody)
		}
		if _, ok := PlanFrom(gotCtx); ok {
			t.Errorf("%s: plan attached", test.name)
		}
	}
}

func TestPrepareResponsesStandard(t *testing.T) {
	standard, _ := Builtin("standard")
	body := json.RawMessage(`{"model":"m","input":[` + userQ1 + `],"text":{"format": {"type":"text"}}}`)
	ctx := context.Background()
	gotCtx, got, err := Prepare(ctx, APIResponses, standard, body)
	if err != nil || gotCtx != ctx {
		t.Fatal(err)
	}
	want := `{"input":[` + userQ1 + `],"model":"m","prompt_cache_options":{"mode":"implicit"},"text":{"format": {"type":"text"}}}`
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// A standard profile with a TTL; string tool outputs are not canonicalized.
	body = requestBody(devPrompt, userQ1, outC1)
	_, got, err = Prepare(ctx, APIResponses, mustParse(t, "s", `{"mode":"standard","provider":"openai","ttl":"12h"}`), body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"prompt_cache_options":{"mode":"implicit","ttl":"12h"}`) || !strings.Contains(string(got), outC1) || strings.Contains(string(got), breakpointKey) {
		t.Errorf("got %s", got)
	}
	if _, _, err := Prepare(ctx, APIResponses, standard, json.RawMessage(`[]`)); err == nil {
		t.Error("non-object body accepted")
	}
}

func TestPrepareResponsesAdvanced(t *testing.T) {
	profile := mustParse(t, "p", openaiAdvancedJSON)
	body := requestBody(devPrompt, userQ1, callC1, outC1, answerA1, userQ2)
	// The layout on ctx wins: claiming the history ends at input[3] puts BP4 on outC1 (not Q2).
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, true)
	builder.Add(2, o, false, true)
	builder.Add(3, r, false, true)
	layout := builder.Layout()
	layout.ActiveRun = true
	_, got, err := Prepare(WithRequestLayout(context.Background(), layout), APIResponses, profile, body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"tool \u003cone\u003e"`) ||
		strings.Contains(string(got), `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q2"`) {
		t.Errorf("ctx layout not used: %s", got)
	}
	// Without a layout one is derived: Q2 opens Turn 2 with no step yet → BP1 + BP3 forward on Q2 (no BP4).
	_, got, err = Prepare(context.Background(), APIResponses, profile, body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q2","type":"input_text"`) ||
		strings.Count(string(got), breakpointKey) != 2 ||
		!strings.Contains(string(got), `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
		t.Errorf("derived layout: %s", got)
	}
	if _, _, err := Prepare(context.Background(), APIResponses, profile, json.RawMessage(`{"input":"hi"}`)); err == nil || !strings.Contains(err.Error(), "input must be a JSON array") {
		t.Errorf("non-array input: %v", err)
	}
	anthropic := mustParse(t, "a", `{"mode":"advanced","provider":"anthropic"}`)
	if _, _, err := Prepare(context.Background(), APIResponses, anthropic, body); err == nil || !strings.Contains(err.Error(), "cannot rewrite") {
		t.Errorf("anthropic profile on responses: %v", err)
	}
}

func TestPrepareAnthropic(t *testing.T) {
	body := requestBody(devPrompt, userQ1, answerA1, userQ2)
	ctx, got, err := Prepare(context.Background(), APIAnthropicMessages, mustParse(t, "s", `{"mode":"standard","ttl":"1h"}`), body)
	if err != nil || string(got) != string(body) {
		t.Fatalf("standard: err %v, body %s", err, got)
	}
	if plan, ok := PlanFrom(ctx); !ok || !reflect.DeepEqual(*plan, Plan{Mode: ModeStandard, TTL: "1h"}) {
		t.Errorf("standard plan: %+v", plan)
	}

	profile := mustParse(t, "a", `{"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"compaction_cache":{"ttl":"1h"}}}`)
	// Turn 2 opener only: BP1 (system) + BP3 (last_turn), no BP4 yet.
	layout := buildLayout(1, item{u, false}, item{o, false}, item{u, false})
	ctx, got, err = Prepare(WithRequestLayout(context.Background(), layout), APIAnthropicMessages, profile, body)
	if err != nil || string(got) != string(body) {
		t.Fatalf("advanced: err %v, body %s", err, got)
	}
	plan, ok := PlanFrom(ctx)
	want := PlanFor(APIAnthropicMessages, profile, layout)
	if !ok || !reflect.DeepEqual(*plan, want) || len(want.Anchors) != 2 || want.Anchors[0].TTL != "1h" {
		t.Errorf("advanced plan: %+v, want %+v", plan, want)
	}
	// Turn 2 after a step: BP1 + BP3 + BP4.
	withStep := buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false})
	ctx, _, err = Prepare(WithRequestLayout(context.Background(), withStep), APIAnthropicMessages, profile, body)
	if plan, ok := PlanFrom(ctx); err != nil || !ok || len(plan.Anchors) != 3 {
		t.Errorf("advanced plan with step: %+v (err %v)", plan, err)
	}
	// Without a layout on ctx the plan uses the derived layout.
	ctx, _, err = Prepare(context.Background(), APIAnthropicMessages, profile, body)
	if plan, ok := PlanFrom(ctx); err != nil || !ok || !reflect.DeepEqual(*plan, PlanFor(APIAnthropicMessages, profile, DeriveLayoutFromBody(body))) {
		t.Errorf("derived plan: %+v (err %v)", plan, err)
	}
}

func TestPrepareErrors(t *testing.T) {
	standard, _ := Builtin("standard")
	if _, _, err := Prepare(context.Background(), "gemini", standard, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), `api "gemini" is not known`) {
		t.Errorf("unknown api: %v", err)
	}
	if _, _, err := Prepare(context.Background(), APIResponses, Profile{Name: "x", Mode: "auto"}, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), `mode "auto" is not valid`) {
		t.Errorf("unknown mode: %v", err)
	}
}

func TestPrepareBP3AndBP4Disabled(t *testing.T) {
	body := requestBody(devPrompt, userQ1, answerA1, userQ2)
	layout := buildLayout(1, item{u, false}, item{o, false}, item{u, false})

	// Responses BP3 disabled: Turn 2 round 1 marks Q2 with BP4 and mode:explicit.
	oaiNoBP3 := mustParse(t, "o3", `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"last_turn":{"enabled":false}}}`)
	_, got, err := Prepare(WithRequestLayout(context.Background(), layout), APIResponses, oaiNoBP3, body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) ||
		!strings.Contains(string(got), `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"},"text":"Q2"`) {
		t.Errorf("responses BP3 disabled: %s", got)
	}

	// Responses BP4 disabled: mode:implicit + BP1 only.
	oaiNoBP4 := mustParse(t, "o4", `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"system":{"ttl":"12h"},"last_step":{"enabled":false}}}`)
	_, got, err = Prepare(WithRequestLayout(context.Background(), layout), APIResponses, oaiNoBP4, body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"prompt_cache_options":{"mode":"implicit","ttl":"30m"}`) ||
		strings.Count(string(got), breakpointKey) != 1 ||
		!strings.Contains(string(got), `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"},"text":"You are jad"`) {
		t.Errorf("responses BP4 disabled: %s", got)
	}

	// Anthropic BP4 disabled: Plan carries Implicit=true and only BP1/BP2 anchors.
	antNoBP4 := mustParse(t, "a4", `{"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"last_step":{"enabled":false}}}`)
	ctx, _, err := Prepare(WithRequestLayout(context.Background(), layout), APIAnthropicMessages, antNoBP4, body)
	if err != nil {
		t.Fatal(err)
	}
	plan, ok := PlanFrom(ctx)
	if !ok || !plan.Implicit || plan.TTL != "5m" || len(plan.Anchors) != 1 || plan.Anchors[0].Slot != SlotSystem {
		t.Errorf("anthropic BP4 disabled plan: %+v (ok=%v)", plan, ok)
	}
}

func TestPrepareGeminiInteractions(t *testing.T) {
	standard, _ := Builtin("standard")
	disabled, _ := Builtin("disabled")
	body := json.RawMessage(`{"input":"hi"}`)
	for _, profile := range []Profile{{}, disabled, standard} {
		ctx := context.WithValue(context.Background(), ctxMarker{}, profile.Name)
		gotCtx, gotBody, err := Prepare(ctx, APIGeminiInteractions, profile, body)
		if err != nil || gotCtx != ctx || string(gotBody) != string(body) {
			t.Errorf("%q: changed the request (err %v): %s", profile.Name, err, gotBody)
		}
		if _, ok := PlanFrom(gotCtx); ok {
			t.Errorf("%q: plan attached", profile.Name)
		}
	}
	for name, profile := range map[string]Profile{
		"advanced":         mustParse(t, "p", openaiAdvancedJSON),
		"standard ttl":     {Name: "p", Mode: ModeStandard, TTL: "5m"},
		"standard openai":  {Name: "p", Mode: ModeStandard, Provider: "openai"},
		"standard anthrop": {Name: "p", Mode: ModeStandard, Provider: "anthropic"},
		"bad mode":         {Name: "p", Mode: "weird"},
	} {
		if gotCtx, gotBody, err := Prepare(context.Background(), APIGeminiInteractions, profile, body); err == nil || gotCtx != nil || gotBody != nil {
			t.Errorf("%s: accepted (err %v)", name, err)
		}
	}
	if _, _, err := Prepare(context.Background(), "gemini", standard, body); err == nil {
		t.Error("api gemini is not the protocol name")
	}
}
