package promptcache

import (
	"math/rand"
	"reflect"
	"testing"
)

const openaiAdvancedJSON = `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{
"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_turn":{"every":1,"ttl":"30m"},"last_step":{"every":1,"ttl":"30m"}}}`

func withStrides(profile Profile, turnEvery, stepEvery int) Profile {
	profile.Breakpoints.LastTurn.Every = turnEvery
	profile.Breakpoints.LastStep.Every = stepEvery
	return profile
}

func TestPlanForLifecycle(t *testing.T) {
	profile := mustParse(t, "openai-advanced", openaiAdvancedJSON)
	bp1 := Anchor{Slot: SlotSystem, Index: 0, Forward: -1, TTL: "12h"}
	for _, test := range []struct {
		name   string
		layout RequestLayout
		want   []Anchor
	}{
		{"turn 1 round 1 (no step yet -> BP1 only)", buildLayout(1, item{u, false}),
			[]Anchor{bp1}},
		{"turn 2 round 1 (no step in turn 2 -> BP3 only)", buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}),
			[]Anchor{bp1, {Slot: SlotLastTurn, Index: 4, Floor: 1, Forward: 5, TTL: "30m"}}},
		{"turn 2 after step 1", buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}),
			[]Anchor{bp1, {Slot: SlotLastTurn, Index: 4, Floor: 1, Forward: 5, TTL: "30m"}, {Slot: SlotLastStep, Index: 7, Floor: 5, Forward: -1, TTL: "30m"}}},
		{"turn 2 after step 1 and step 2", buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{r, false}),
			[]Anchor{bp1, {Slot: SlotLastTurn, Index: 4, Floor: 1, Forward: 5, TTL: "30m"}, {Slot: SlotLastStep, Index: 9, Floor: 5, Forward: -1, TTL: "30m"}}},
		{"turn 3 round 1 (no step in turn 3 -> turn 2 BP3, no BP4)", buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}),
			[]Anchor{bp1, {Slot: SlotLastTurn, Index: 6, Floor: 3, Forward: 7, TTL: "30m"}}},
		{"turn 3 after step 1 (turn 2 BP3 + turn 3 step 1 BP4)", buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false}),
			[]Anchor{bp1, {Slot: SlotLastTurn, Index: 6, Floor: 3, Forward: 7, TTL: "30m"}, {Slot: SlotLastStep, Index: 9, Floor: 7, Forward: -1, TTL: "30m"}}},
	} {
		if got := PlanFor(APIResponses, profile, test.layout); got.Mode != ModeAdvanced || got.Provider != "openai" || got.TTL != "30m" || !reflect.DeepEqual(got.Anchors, test.want) {
			t.Errorf("%s: got %+v, want anchors %+v", test.name, got, test.want)
		}
	}
}

// turnsLayout builds count turns of (user, assistant) and an active turn of one user message.
func turnsLayout(finished int) RequestLayout {
	var items []item
	for range finished {
		items = append(items, item{u, false}, item{o, false})
	}
	return buildLayout(1, append(items, item{u, false})...)
}

func anchorFor(plan Plan, slot SlotName) (Anchor, bool) {
	for _, anchor := range plan.Anchors {
		if anchor.Slot == slot {
			return anchor, true
		}
	}
	return Anchor{}, false
}

func TestPlanForTurnStride(t *testing.T) {
	base := mustParse(t, "p", openaiAdvancedJSON)
	for _, test := range []struct {
		every, finished, wantTurn int // wantTurn 0 = BP3 omitted
	}{
		{1, 0, 0}, {1, 1, 1}, {1, 3, 3},
		{2, 1, 0}, {2, 2, 2}, {2, 3, 2}, {2, 4, 4},
		{3, 2, 0}, {3, 3, 3}, {3, 5, 3}, {3, 6, 6},
	} {
		layout := turnsLayout(test.finished)
		anchor, ok := anchorFor(PlanFor(APIResponses, withStrides(base, test.every, 1), layout), SlotLastTurn)
		if test.wantTurn == 0 {
			if ok {
				t.Errorf("every %d, F %d: unexpected BP3 %+v", test.every, test.finished, anchor)
			}
			continue
		}
		prev := layout.Turns[test.wantTurn-1]
		want := Anchor{Slot: SlotLastTurn, Index: prev.EndInputIndex, Floor: prev.StartInputIndex, Forward: layout.Turns[test.wantTurn].StartInputIndex, TTL: "30m"}
		if !ok || anchor != want {
			t.Errorf("every %d, F %d: got %+v, want %+v", test.every, test.finished, anchor, want)
		}
	}
}

func TestPlanForStepStride(t *testing.T) {
	base := mustParse(t, "p", openaiAdvancedJSON)
	// One turn: U(1), call(2), out(3), call(4), out(5), call(6), out(7), call(8), out(9) → step ends [3, 5, 7, 9].
	layout := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{r, false}, item{o, false}, item{r, false}, item{o, false}, item{r, false})
	for _, test := range []struct {
		every, steps, want int // want -1 = omitted
	}{
		{1, 0, -1}, {1, 1, 3}, {1, 2, 5}, {1, 3, 7}, {1, 4, 9},
		{2, 0, -1}, {2, 1, -1}, {2, 2, 5}, {2, 3, 5}, {2, 4, 9},
		{3, 2, -1}, {3, 3, 7}, {3, 4, 7},
	} {
		l := layout
		l.ActiveTurnStepEnds = layout.ActiveTurnStepEnds[:test.steps]
		anchor, ok := anchorFor(PlanFor(APIResponses, withStrides(base, 1, test.every), l), SlotLastStep)
		if test.want < 0 {
			if ok {
				t.Errorf("every %d, S %d: unexpected BP4 %+v", test.every, test.steps, anchor)
			}
		} else if !ok || anchor.Index != test.want || anchor.Floor != 1 {
			t.Errorf("every %d, S %d: got %+v, want index %d", test.every, test.steps, anchor, test.want)
		}
	}
}

func TestPlanForCompactionCeiling(t *testing.T) {
	profile := mustParse(t, "p", openaiAdvancedJSON)
	builder := NewLayoutBuilder(0)
	for at := 1; at <= 4; at++ {
		builder.Add(at, []ItemKind{u, o, r, o}[at-1], false, false)
	}
	ceiling := builder.Layout()
	ceiling.ActiveRun = true
	bp1 := Anchor{Slot: SlotSystem, Index: 0, Forward: -1, TTL: "12h"}
	bp2 := Anchor{Slot: SlotCompaction, Index: 4, Forward: -1, TTL: "12h"}
	if got := PlanFor(APIResponses, profile, ceiling); !reflect.DeepEqual(got.Anchors, []Anchor{bp1, bp2}) {
		t.Errorf("ceiling: got %+v", got.Anchors)
	}
	noBP2 := profile
	noBP2.Breakpoints.Compaction = Breakpoint{}
	if got := PlanFor(APIResponses, noBP2, ceiling); !reflect.DeepEqual(got.Anchors, []Anchor{bp1}) {
		t.Errorf("ceiling without BP2: got %+v", got.Anchors)
	}

	builder.Add(5, u, false, true)
	afterOpener := builder.Layout()
	afterOpener.ActiveRun = true
	if got := PlanFor(APIResponses, profile, afterOpener); !reflect.DeepEqual(got.Anchors, []Anchor{bp1, bp2}) {
		t.Errorf("after the ceiling (opener only): got %+v", got.Anchors)
	}

	builder.Add(6, o, false, true)
	builder.Add(7, r, false, true)
	afterStep := builder.Layout()
	afterStep.ActiveRun = true
	want := []Anchor{bp1, bp2, {Slot: SlotLastStep, Index: 7, Floor: 5, Forward: -1, TTL: "30m"}}
	if got := PlanFor(APIResponses, profile, afterStep); !reflect.DeepEqual(got.Anchors, want) {
		t.Errorf("after the ceiling (step 1): got %+v", got.Anchors)
	}
}

func TestPlanForEmptyHistoryAndNoPrompt(t *testing.T) {
	profile := mustParse(t, "p", openaiAdvancedJSON)
	empty := NewLayoutBuilder(0).Layout()
	if got := PlanFor(APIResponses, profile, empty); !reflect.DeepEqual(got.Anchors, []Anchor{{Slot: SlotSystem, Index: 0, Forward: -1, TTL: "12h"}}) {
		t.Errorf("empty history: %+v", got.Anchors)
	}
	// No PromptText: BP1 is planned at index -1 (the plugin decides: OpenAI drops it,
	// Anthropic marks the last tool). Turn 1 opener alone gets no BP4; after step 1 it does.
	builder := NewLayoutBuilder(-1)
	builder.Add(0, u, false, true)
	layout := builder.Layout()
	layout.ActiveRun = true
	got := PlanFor(APIResponses, profile, layout)
	if len(got.Anchors) != 1 || got.Anchors[0].Slot != SlotSystem || got.Anchors[0].Index != -1 {
		t.Errorf("no prompt, opener only: %+v", got.Anchors)
	}
	builder.Add(1, o, false, true)
	builder.Add(2, r, false, true)
	layout = builder.Layout()
	layout.ActiveRun = true
	got = PlanFor(APIResponses, profile, layout)
	if len(got.Anchors) != 2 || got.Anchors[0].Slot != SlotSystem || got.Anchors[0].Index != -1 || got.Anchors[1].Slot != SlotLastStep || got.Anchors[1].Index != 2 {
		t.Errorf("no prompt, after step: %+v", got.Anchors)
	}
}

func TestPlanForHeadlessTurn(t *testing.T) {
	profile := mustParse(t, "p", openaiAdvancedJSON)
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, false)
	builder.Add(2, r, false, true) // headless turn
	builder.Add(3, o, false, true)
	builder.Add(4, u, false, true)
	layout := builder.Layout()
	layout.ActiveRun = true
	anchor, ok := anchorFor(PlanFor(APIResponses, profile, layout), SlotLastTurn)
	if want := (Anchor{Slot: SlotLastTurn, Index: 3, Floor: 2, Forward: 4, TTL: "30m"}); !ok || anchor != want {
		t.Errorf("got %+v, want %+v", anchor, want)
	}
}

func TestPlanForNonRunnerLayout(t *testing.T) {
	// Not an active run: every turn is finished, so BP3 covers the last one with no forward anchor.
	profile := mustParse(t, "p", openaiAdvancedJSON)
	layout := turnsLayout(1)
	layout.ActiveRun = false
	anchor, ok := anchorFor(PlanFor(APIResponses, profile, layout), SlotLastTurn)
	if want := (Anchor{Slot: SlotLastTurn, Index: 3, Floor: 3, Forward: -1, TTL: "30m"}); !ok || anchor != want {
		t.Errorf("got %+v, want %+v", anchor, want)
	}
}

func TestPlanForModes(t *testing.T) {
	layout := turnsLayout(2)
	standard, _ := Builtin("standard")
	disabled, _ := Builtin("disabled")
	advanced := mustParse(t, "p", openaiAdvancedJSON)
	for _, test := range []struct {
		name    string
		api     string
		profile Profile
		want    Plan
	}{
		{"zero", APIResponses, Profile{}, Plan{Mode: ModeDisabled}},
		{"disabled", APIResponses, disabled, Plan{Mode: ModeDisabled}},
		{"chat", APIChatCompletions, advanced, Plan{Mode: ModeDisabled}},
		{"unknown mode", APIResponses, Profile{Mode: "auto"}, Plan{Mode: ModeDisabled}},
		{"standard", APIResponses, standard, Plan{Mode: ModeStandard}},
		{"standard ttl", APIAnthropicMessages, Profile{Mode: ModeStandard, Provider: "anthropic", TTL: "1h"}, Plan{Mode: ModeStandard, Provider: "anthropic", TTL: "1h"}},
	} {
		if got := PlanFor(test.api, test.profile, layout); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %+v, want %+v", test.name, got, test.want)
		}
	}
}

// TestPlanForInvariants checks random layouts: at most four anchors in slot order, every
// anchor inside its bounds, BP3/BP4 after the compaction prefix and BP1 < BP2 < BP3 <= BP4.
func TestPlanForInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	kinds := []ItemKind{u, o, r}
	for round := range 2000 {
		profile := mustParse(t, "p", openaiAdvancedJSON)
		profile = withStrides(profile, 1+rng.Intn(3), 1+rng.Intn(3))
		if rng.Intn(4) == 0 {
			profile.Breakpoints.Compaction = Breakpoint{}
		}
		system := rng.Intn(2) - 1 // -1 (no PromptText) or 0
		builder := NewLayoutBuilder(system)
		at := system + 1
		compaction := rng.Intn(5)
		for index := range rng.Intn(20) {
			at += rng.Intn(2) // inline state blocks shift indices
			builder.Add(at, kinds[rng.Intn(3)], rng.Intn(4) == 0, index >= compaction)
			at++
		}
		layout := builder.Layout()
		layout.ActiveRun = rng.Intn(2) == 0
		plan := PlanFor(APIResponses, profile, layout)
		if len(plan.Anchors) > 4 {
			t.Fatalf("round %d: %d anchors", round, len(plan.Anchors))
		}
		position := map[SlotName]int{}
		order := map[SlotName]int{SlotSystem: 0, SlotCompaction: 1, SlotLastTurn: 2, SlotLastStep: 3}
		last := -1
		for _, anchor := range plan.Anchors {
			if order[anchor.Slot] <= last {
				t.Fatalf("round %d: anchors out of slot order: %+v", round, plan.Anchors)
			}
			last = order[anchor.Slot]
			if anchor.Index >= 0 && anchor.Floor > anchor.Index {
				t.Fatalf("round %d: floor above index: %+v", round, anchor)
			}
			if anchor.Slot == SlotLastTurn || anchor.Slot == SlotLastStep {
				if anchor.Floor <= layout.CompactionEndInputIndex || anchor.Index > layout.HistoryEndInputIndex {
					t.Fatalf("round %d: %s outside the post-compaction history: %+v in %+v", round, anchor.Slot, anchor, layout)
				}
			}
			if anchor.Forward >= 0 && anchor.Forward <= anchor.Index {
				t.Fatalf("round %d: forward anchor not after index: %+v", round, anchor)
			}
			position[anchor.Slot] = anchor.Index
			if anchor.Forward >= 0 {
				position[anchor.Slot] = anchor.Forward
			}
		}
		check := func(a, b SlotName, strict bool) {
			pa, okA := position[a]
			pb, okB := position[b]
			if okA && okB && pa >= 0 && (pa > pb || strict && pa == pb) {
				t.Fatalf("round %d: %s at %d not before %s at %d: %+v", round, a, pa, b, pb, layout)
			}
		}
		check(SlotSystem, SlotCompaction, true)
		check(SlotCompaction, SlotLastTurn, true)
		check(SlotCompaction, SlotLastStep, true)
		check(SlotLastTurn, SlotLastStep, true)
	}
}

func TestPlanForDropsStepBehindLastTurn(t *testing.T) {
	// Without ActiveRun BP3 covers the whole last turn; a BP4 at or behind BP3 is dropped.
	profile := withStrides(mustParse(t, "p", openaiAdvancedJSON), 1, 2)
	layout := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{r, false})
	layout.ActiveRun = false // step ends [3, 5] → BP4 at 5, BP3 at 5 (5 > 5 false → no duplicate BP4)
	plan := PlanFor(APIResponses, profile, layout)
	if _, ok := anchorFor(plan, SlotLastStep); ok {
		t.Errorf("BP4 duplicated at BP3: %+v", plan.Anchors)
	}
	// Single-step completed turn with every=1: BP3 at 2, BP4 at 2 is dropped too.
	single := buildLayout(1, item{u, false}, item{o, false})
	single.ActiveRun = false
	planSingle := PlanFor(APIResponses, mustParse(t, "p", openaiAdvancedJSON), single)
	if bp3, ok := anchorFor(planSingle, SlotLastTurn); !ok || bp3.Index != 2 {
		t.Fatalf("single completed turn BP3: %+v", planSingle.Anchors)
	}
	if _, ok := anchorFor(planSingle, SlotLastStep); ok {
		t.Errorf("single completed turn BP4 kept at BP3: %+v", planSingle.Anchors)
	}
	layout.ActiveRun = true // BP3 omitted (no finished turn) → BP4 at 5
	if anchor, ok := anchorFor(PlanFor(APIResponses, profile, layout), SlotLastStep); !ok || anchor.Index != 5 {
		t.Errorf("active run: got %+v", anchor)
	}
}
