package promptcache

// Anchor is one planned breakpoint, expressed in input[] indices. Plugins resolve it to a
// concrete part.
type Anchor struct {
	Slot    SlotName
	Index   int    // newest input[] index the breakpoint may sit on (a backward scan starts here)
	Floor   int    // oldest input[] index the scan may reach (inclusive); keeps BP3/BP4 out of BP2's territory
	Forward int    // exact input[] index to try first (OpenAI BP3 "forward anchor"), -1 when not applicable
	TTL     string // the slot's final TTL, native to the plugin
}

// Plan is the cache work for one provider request.
type Plan struct {
	Mode     Mode
	Provider string
	TTL      string   // the profile TTL: standard "" = provider default; advanced: the request-level TTL
	Anchors  []Anchor // advanced: BP1..BP4 order, at most Plugin.MaxBreakpoints()
}

// PlanFor plans profile for one request of the given api with the given layout. Disabled and
// zero profiles, and api chat_completions, plan nothing.
func PlanFor(api string, profile Profile, layout RequestLayout) Plan {
	switch {
	case profile.Mode == "" || profile.Mode == ModeDisabled || api == APIChatCompletions:
		return Plan{Mode: ModeDisabled}
	case profile.Mode == ModeStandard:
		return Plan{Mode: ModeStandard, Provider: profile.Provider, TTL: profile.TTL}
	case profile.Mode != ModeAdvanced:
		return Plan{Mode: ModeDisabled}
	}
	plan := Plan{Mode: ModeAdvanced, Provider: profile.Provider, TTL: profile.TTL}
	bps := profile.Breakpoints
	ce, he := layout.CompactionEndInputIndex, layout.HistoryEndInputIndex
	if bps.System.Enabled {
		plan.Anchors = append(plan.Anchors, Anchor{Slot: SlotSystem, Index: layout.SystemInputIndex, Forward: -1, TTL: bps.System.TTL})
	}
	if bps.Compaction.Enabled && ce >= 0 {
		plan.Anchors = append(plan.Anchors, Anchor{Slot: SlotCompaction, Index: ce, Forward: -1, TTL: bps.Compaction.TTL})
	}
	if he <= ce {
		// Compaction ceiling: nothing follows the compaction prefix (or the history is
		// empty), so neither BP3 nor BP4 has anything to cover.
		return capAnchors(plan)
	}
	bp3End := -1 // newest index BP3 covers; BP4 never sits before it
	if bps.LastTurn.Enabled {
		finished := len(layout.Turns)
		if layout.ActiveRun && finished > 0 {
			finished--
		}
		if anchorTurn := quantize(finished, bps.LastTurn.Every); anchorTurn > 0 {
			prev := layout.Turns[anchorTurn-1]
			anchor := Anchor{Slot: SlotLastTurn, Index: prev.EndInputIndex, Floor: prev.StartInputIndex, Forward: -1, TTL: bps.LastTurn.TTL}
			bp3End = anchor.Index
			if anchorTurn < len(layout.Turns) {
				anchor.Forward = layout.Turns[anchorTurn].StartInputIndex
				bp3End = anchor.Forward
			}
			plan.Anchors = append(plan.Anchors, anchor)
		}
	}
	if bps.LastStep.Enabled {
		ends := layout.ActiveTurnStepEnds
		// In a Runner round (ActiveRun) BP3 covers finished turns only, so BP4 is never
		// before it; without ActiveRun BP3 may cover the last turn past a quantized step
		// end, and a BP4 there would add nothing (and break the TTL order).
		if anchorStep := quantize(len(ends), bps.LastStep.Every); anchorStep > 0 && ends[anchorStep-1] >= bp3End {
			floor := ce + 1
			if len(layout.Turns) > 0 {
				floor = layout.Turns[len(layout.Turns)-1].StartInputIndex
			}
			plan.Anchors = append(plan.Anchors, Anchor{Slot: SlotLastStep, Index: ends[anchorStep-1], Floor: floor, Forward: -1, TTL: bps.LastStep.TTL})
		}
	}
	return capAnchors(plan)
}

// quantize rounds count down to a multiple of every (every < 1 counts as 1).
func quantize(count, every int) int {
	if every < 1 {
		every = 1
	}
	return count / every * every
}

// capAnchors keeps at most the plugin's breakpoint budget, in slot order.
func capAnchors(plan Plan) Plan {
	if plugin, ok := LookupPlugin(plan.Provider); ok && len(plan.Anchors) > plugin.MaxBreakpoints() {
		plan.Anchors = plan.Anchors[:plugin.MaxBreakpoints()]
	}
	return plan
}
