package promptcache

import (
	"context"
	"encoding/json"
	"strings"
)

// ItemKind classifies a history item for layout purposes only.
type ItemKind uint8

const (
	ItemOther       ItemKind = iota // assistant message, reasoning, function_call, hosted-tool items, developer/system messages
	ItemUserMessage                 // message (type "" or "message") with role user
	ItemToolOutput                  // function_call_output, custom_tool_call_output (any type ending in "_output")
)

// inputKind reports whether items of kind k end a step when the next item is not of this kind.
func (k ItemKind) inputKind() bool { return k == ItemUserMessage || k == ItemToolOutput }

// TurnSpan is one post-compaction turn of a request's input[].
type TurnSpan struct {
	StartInputIndex int // input[] index of the opening non-steered user message (or the first post-compaction item for a headless first turn)
	EndInputIndex   int // input[] index of the last *history* item of the turn (inline state-context blocks are not history items)
}

// RequestLayout is a passive description of a Responses request's input[]: where the system
// prompt, the compaction prefix, the turns and the steps of the last turn are. It holds
// input[] indices only, never bytes.
type RequestLayout struct {
	SystemInputIndex        int        // 0 if PromptText is present, else -1
	CompactionEndInputIndex int        // input[] index of the last compaction-cache item, else -1
	HistoryEndInputIndex    int        // input[] index of the last history item (before trailing Notes/PlanPrompt/trailing StateContext), else -1
	Turns                   []TurnSpan // post-compaction turns, each opened by a non-steered user message
	ActiveTurnStepEnds      []int      // input[] index ending each step of the last turn (BP4's `every` counts these when BP3 is enabled)
	AllStepEnds             []int      // input[] index ending every post-compaction step across turns, including turn openers (used by BP4 when BP3 is disabled)
	ActiveRun               bool       // a Runner round: the last turn is still running, F = max(0, len(Turns)-1)
}

type layoutKey struct{}

type planKey struct{}

// WithRequestLayout returns ctx carrying layout.
func WithRequestLayout(ctx context.Context, layout RequestLayout) context.Context {
	return context.WithValue(ctx, layoutKey{}, layout)
}

// RequestLayoutFrom returns the layout carried by ctx.
func RequestLayoutFrom(ctx context.Context) (RequestLayout, bool) {
	layout, ok := ctx.Value(layoutKey{}).(RequestLayout)
	return layout, ok
}

// WithPlan returns ctx carrying a copy of plan.
func WithPlan(ctx context.Context, plan Plan) context.Context {
	return context.WithValue(ctx, planKey{}, &plan)
}

// PlanFrom returns the plan carried by ctx. Callers must not modify it.
func PlanFrom(ctx context.Context) (*Plan, bool) {
	plan, ok := ctx.Value(planKey{}).(*Plan)
	return plan, ok && plan != nil
}

// LayoutBuilder is the one implementation of the turn/step bookkeeping; session and
// DeriveLayoutFromBody both feed it, so the two cannot drift.
type LayoutBuilder struct {
	layout   RequestLayout
	lastKind ItemKind // kind of the last post-compaction item
	post     bool     // a post-compaction item was added
	inOpener bool     // still in the opening user message(s) of the current turn (not a step end)
}

// NewLayoutBuilder starts a layout whose system prompt sits at systemInputIndex (-1: none).
func NewLayoutBuilder(systemInputIndex int) *LayoutBuilder {
	return &LayoutBuilder{layout: RequestLayout{
		SystemInputIndex:        systemInputIndex,
		CompactionEndInputIndex: -1,
		HistoryEndInputIndex:    -1,
	}}
}

// Add records one history item sent at input[at]. postCompaction is false for items of the
// compaction-cache prefix (they only move CompactionEndInputIndex) and true for the rest.
// Items must be added in input order.
func (b *LayoutBuilder) Add(at int, kind ItemKind, continued, postCompaction bool) {
	layout := &b.layout
	layout.HistoryEndInputIndex = at
	if !postCompaction {
		layout.CompactionEndInputIndex = at
		return
	}
	newTurn := (kind == ItemUserMessage && !continued) || len(layout.Turns) == 0
	if newTurn {
		// A non-steered user message opens a turn; so does the first post-compaction item
		// when it is not one (a headless turn: the history ended mid-turn).
		layout.Turns = append(layout.Turns, TurnSpan{StartInputIndex: at})
		layout.ActiveTurnStepEnds = layout.ActiveTurnStepEnds[:0]
		b.lastKind = ItemOther
		b.inOpener = kind == ItemUserMessage && !continued
	}
	layout.Turns[len(layout.Turns)-1].EndInputIndex = at
	if kind.inputKind() {
		// AllStepEnds tracks every post-compaction step across turns, including turn openers
		// (used when BP3 is disabled and BP4 never hands over to BP3).
		if !newTurn && b.post && b.lastKind.inputKind() && len(layout.AllStepEnds) > 0 {
			layout.AllStepEnds[len(layout.AllStepEnds)-1] = at
		} else {
			layout.AllStepEnds = append(layout.AllStepEnds, at)
		}
	}
	if b.inOpener {
		if kind == ItemUserMessage {
			// The opening user prompt (and any immediately following user message before
			// the first non-user item) is not a completed step of the turn yet.
			b.lastKind = kind
			b.post = true
			return
		}
		b.inOpener = false
	}
	if kind.inputKind() {
		// A run of input-kind items ends one step at its last item.
		if b.post && b.lastKind.inputKind() && len(layout.ActiveTurnStepEnds) > 0 {
			layout.ActiveTurnStepEnds[len(layout.ActiveTurnStepEnds)-1] = at
		} else {
			layout.ActiveTurnStepEnds = append(layout.ActiveTurnStepEnds, at)
		}
	}
	b.lastKind = kind
	b.post = true
}

// Layout returns the layout built so far. The result shares no memory with the builder.
func (b *LayoutBuilder) Layout() RequestLayout {
	layout := b.layout
	layout.Turns = append([]TurnSpan(nil), b.layout.Turns...)
	layout.ActiveTurnStepEnds = append([]int(nil), b.layout.ActiveTurnStepEnds...)
	layout.AllStepEnds = append([]int(nil), b.layout.AllStepEnds...)
	if b.post && !b.lastKind.inputKind() {
		// The history ends on a non-input item: it ends the last step too.
		layout.AllStepEnds = append(layout.AllStepEnds, layout.HistoryEndInputIndex)
		if !b.inOpener {
			layout.ActiveTurnStepEnds = append(layout.ActiveTurnStepEnds, layout.HistoryEndInputIndex)
		}
	}
	return layout
}

// itemHead holds the fields that classify a Responses input item.
type itemHead struct {
	Type string `json:"type"`
	Role string `json:"role"`
}

func isMessageType(itemType string) bool { return itemType == "" || itemType == "message" }

// classifyItem returns the layout kind of one Responses input item.
func classifyItem(head itemHead) ItemKind {
	switch {
	case isMessageType(head.Type) && head.Role == "user":
		return ItemUserMessage
	case strings.HasSuffix(head.Type, "_output"):
		return ItemToolOutput
	}
	return ItemOther
}

// isInstructionMessage reports a system or developer message.
func isInstructionMessage(head itemHead) bool {
	return isMessageType(head.Type) && (head.Role == "system" || head.Role == "developer")
}

// DeriveLayoutFromBody builds a conservative layout from body["input"] alone (callers that
// are not a Runner round: session.CompleteText / mcpSampler): CompactionEndInputIndex = -1,
// ActiveRun = true, every user message opens a turn (steering is unknown), HistoryEndInputIndex
// excludes trailing system/developer messages. A leading system/developer message is the
// system prompt; other system/developer messages are not history items. A body without an
// input array yields an empty layout.
func DeriveLayoutFromBody(body json.RawMessage) RequestLayout {
	var fields struct {
		Input []json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &fields) != nil {
		fields.Input = nil
	}
	heads := make([]itemHead, len(fields.Input))
	for index, item := range fields.Input {
		if json.Unmarshal(item, &heads[index]) != nil {
			heads[index] = itemHead{}
		}
	}
	system := -1
	if len(heads) > 0 && isInstructionMessage(heads[0]) {
		system = 0
	}
	builder := NewLayoutBuilder(system)
	for index := system + 1; index < len(heads); index++ {
		if isInstructionMessage(heads[index]) {
			continue
		}
		builder.Add(index, classifyItem(heads[index]), false, true)
	}
	layout := builder.Layout()
	layout.ActiveRun = true
	return layout
}
