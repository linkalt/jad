package native

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"jad/backend-go/internal/tools"
)

// lazyRun is one item of a load_tool runs call while it is prepared, run and combined.
type lazyRun struct {
	target    string
	name      string
	arguments map[string]any
	// call is the function call the item stands for, which the catalog judges (state, leaf).
	// It is nil for an item refused before it starts, whose output is the refusal.
	call   json.RawMessage
	output json.RawMessage
	meta   *tools.ToolMeta
}

// lazyRunJudge is what the batch needs of the dispatching catalog beyond dispatching: the
// judgments a round makes of the calls of one response. *tools.Catalog implements it.
type lazyRunJudge interface {
	ChangesState(call json.RawMessage) bool
	IsLeafCall(call json.RawMessage) bool
}

// runLazyTools is load_tool with an items batch (or the old runs batch, or several names in run):
// it runs each target, in the order parseLoadToolCall read them, through the dispatching catalog,
// one dispatch per item with the outer call_id and ViaRunner set, so every item takes the same path
// as a single run: the lazy gate, the schema check, plan mode, the sandbox, the target's own hooks.
// The items run under the rules a round applies to the calls of one response: with ordered
// scheduling a batch holding an item that can change state runs one item at a time in the order
// sent, and otherwise up to the call's share of max_parallel_tool_calls run together; a leaf item
// takes one token of the leaf budget. The output holds every item's output in the order sent, each
// under a heading, so an item refused or failing does not hide the others. Only a batch over
// lazy_load_max runs nothing (a malformed call never reaches here).
func runLazyTools(ctx context.Context, set *tools.LazySet, loadMax int, targets []tools.DelegateTarget, execution tools.ExecutionContext) (json.RawMessage, error) {
	if len(targets) > loadMax {
		res := tools.ExecutionErrorResult("", tools.StatusError, "batch_too_large",
			fmt.Sprintf("%d tool calls requested, the limit is %d (tools.native.load_tool.lazy_load_max); nothing was run", len(targets), loadMax),
			tools.Information{Key: "limit", Value: loadMax},
			tools.Information{Key: "requested", Value: len(targets)})
		res.Msg = fmt.Sprintf("requested %d, limit %d", len(targets), loadMax)
		return refuseLoadTool(execution, res)
	}
	runs := make([]lazyRun, len(targets))
	for index, target := range targets {
		runs[index] = prepareLazyRun(set, target, execution)
	}
	executeLazyRuns(ctx, runs, execution)
	output, err := combineLazyRuns(runs)
	if err != nil {
		return nil, err
	}
	if execution.MetaSink != nil {
		if agg, ok := aggregateLazyMeta(runs); ok {
			*execution.MetaSink = agg
		}
	}
	return output, nil
}

// prepareLazyRun resolves one item. A refusal is kept as the item's output; nothing is dispatched.
func prepareLazyRun(set *tools.LazySet, target tools.DelegateTarget, execution tools.ExecutionContext) lazyRun {
	run := lazyRun{target: target.Target}
	name, refusal, resolved := resolveLazyTarget(set, target.Target, execution)
	if !resolved {
		run.output, run.meta = renderBatchRefusal(execution, refusal)
		return run
	}
	call, err := tools.FunctionCall(execution.CallID, name, target.Arguments)
	if err != nil {
		run.output, run.meta = renderBatchRefusal(execution, invalidLoadToolInputResult(fmt.Sprintf("the arguments of %s cannot be encoded", target.Target)))
		return run
	}
	run.name, run.arguments, run.call = name, target.Arguments, call
	return run
}

// executeLazyRuns dispatches every prepared item and stores each item's output. It returns when all
// have settled. An item that fails, panics or is not started because the run was stopped has an
// error result as its output; nothing here fails the whole call.
func executeLazyRuns(ctx context.Context, runs []lazyRun, execution tools.ExecutionContext) {
	judge, _ := execution.Dispatcher.(lazyRunJudge)
	limit := execution.NestedParallel
	if judge == nil {
		// Without the catalog's judgments nothing says an item is safe beside another.
		limit = 1
	} else if execution.NestedOrdered && limit > 1 {
		for _, run := range runs {
			if run.call != nil && judge.ChangesState(run.call) {
				limit = 1
				break
			}
		}
	}
	limit = max(limit, 1)

	// slots bounds the items in flight; the leaf budget bounds the leaves of every call in the
	// process. This call holds no token while it waits (a batch is no leaf), and an item that
	// holds one waits on nothing that needs another, so a token holder always settles.
	slots := make(chan struct{}, limit)
	// With fewer slots than runnable items, an item that is not the last may hold a later one back
	// until it returns; it is told so (BatchWaiting), as a round tells its calls, so an async item
	// does not block long by default. A batch that is itself held keeps every item held.
	runnable, lastRunnable := 0, -1
	for index := range runs {
		if runs[index].call != nil {
			runnable++
			lastRunnable = index
		}
	}
	var wg sync.WaitGroup
	for index := range runs {
		run := &runs[index]
		if run.call == nil {
			continue
		}
		held := limit < runnable && index < lastRunnable
		slots <- struct{}{}
		if err := ctx.Err(); err != nil {
			<-slots
			run.output, run.meta = renderBatchRefusal(execution, tools.ExecutionErrorResult("", tools.StatusError, "not_run",
				"This tool was not run because the run was stopped first.", tools.Information{Key: "tool", Value: run.target}))
			continue
		}
		leaf := judge != nil && judge.IsLeafCall(run.call)
		if leaf {
			execution.LeafBudget.Acquire()
		}
		wg.Add(1)
		go func(run *lazyRun, leaf, held bool) {
			defer wg.Done()
			defer func() {
				if leaf {
					execution.LeafBudget.Release()
				}
				<-slots
			}()
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.Error("lazy tool run panicked", "tool", run.name, "call_id", execution.CallID, "panic", recovered)
					run.output, run.meta = failedRunOutput(execution, run)
				}
			}()
			nested := execution
			nested.ViaRunner = true
			nested.MetaSink = nil
			// The keys the catalog stripped from the load_tool call are load_tool's, not the item's.
			nested.IgnoredKeys = nil
			nested.BatchWaiting = execution.BatchWaiting || held
			var (
				output json.RawMessage
				meta   *tools.ToolMeta
				err    error
			)
			if metaDispatcher, hasMeta := nested.Dispatcher.(tools.MetaDispatcher); hasMeta {
				output, meta, err = tools.DispatchCallWithMeta(ctx, metaDispatcher, run.name, run.arguments, nested)
			} else {
				output, err = tools.DispatchCall(ctx, nested.Dispatcher, run.name, run.arguments, nested)
			}
			if err != nil {
				slog.Error("lazy tool run failed", "tool", run.name, "call_id", execution.CallID, "error", err)
				run.output, run.meta = failedRunOutput(execution, run)
				return
			}
			run.output = output
			run.meta = meta
		}(run, leaf, held)
	}
	wg.Wait()
}

func failedRunOutput(execution tools.ExecutionContext, run *lazyRun) (json.RawMessage, *tools.ToolMeta) {
	return renderBatchRefusal(execution, tools.ExecutionErrorResult("", tools.StatusError, "tool_execution_failed", "Tool "+run.name+" failed during execution"))
}

// renderBatchRefusal is the output and metadata of a batch item that was refused or failed
// before it produced output of its own, in the call's format.
func renderBatchRefusal(execution tools.ExecutionContext, res tools.Result) (json.RawMessage, *tools.ToolMeta) {
	text, err := tools.Render(res)
	if err != nil {
		return json.RawMessage(`""`), &res.Meta
	}
	return refusalOutput(text), &res.Meta
}

func aggregateLazyMeta(runs []lazyRun) (tools.ToolMeta, bool) {
	if len(runs) == 0 {
		return tools.ToolMeta{}, false
	}
	var firstFailCode string
	failed := false
	// live is the state of an item whose handle is still going: running wins over queued.
	live := ""
	for _, run := range runs {
		if run.meta == nil || run.meta.V == 0 {
			return tools.ToolMeta{}, false
		}
		switch run.meta.State {
		case "running":
			live = "running"
		case "queued":
			if live == "" {
				live = "queued"
			}
		}
		if !run.meta.OK && !failed {
			failed = true
			firstFailCode = run.meta.Code
		}
	}
	if !failed {
		return tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: live}, true
	}
	if firstFailCode == "" {
		firstFailCode = "tool_execution_failed"
	}
	return tools.ToolMeta{
		V:      1,
		OK:     false,
		Code:   firstFailCode,
		Status: tools.StatusError,
		State:  live,
	}, true
}

// refusalOutput is a text result as an output value.
func refusalOutput(text string) json.RawMessage {
	encoded, err := tools.MarshalJSON(text)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return encoded
}

// combineLazyRuns is the output of the call: every item's output in the order sent, each under
// the heading "== N <tool>" under the head {}. When every output is text the result is one text;
// when any is a content array (images, files) the result is one content array in which a heading
// text part precedes each item's parts, the parts passed through byte for byte.
func combineLazyRuns(runs []lazyRun) (json.RawMessage, error) {
	texts := make([]string, len(runs))
	allText := true
	for index, run := range runs {
		if err := json.Unmarshal(run.output, &texts[index]); err != nil {
			allText = false
			break
		}
	}
	headings := make([]string, len(runs))
	for index, run := range runs {
		headings[index] = "== " + strconv.Itoa(index+1) + " " + run.target
	}
	if allText {
		sections := make([]string, len(runs))
		for index := range runs {
			sections[index] = headings[index] + "\n" + texts[index]
		}
		rendered, err := tools.Render(tools.Result{Body: strings.Join(sections, "\n\n")})
		if err != nil {
			return nil, err
		}
		return tools.MarshalJSON(rendered)
	}
	parts := make([]json.RawMessage, 0, 2*len(runs))
	for index, run := range runs {
		heading, err := tools.MarshalJSON(textPart{Type: "input_text", Text: headings[index]})
		if err != nil {
			return nil, err
		}
		parts = append(parts, heading)
		var itemParts []json.RawMessage
		switch {
		case json.Unmarshal(run.output, &itemParts) == nil && itemParts != nil:
			parts = append(parts, itemParts...)
		default:
			var text string
			if json.Unmarshal(run.output, &text) != nil {
				text = string(run.output)
			}
			part, err := tools.MarshalJSON(textPart{Type: "input_text", Text: text})
			if err != nil {
				return nil, err
			}
			parts = append(parts, part)
		}
	}
	var combined strings.Builder
	combined.WriteByte('[')
	for index, part := range parts {
		if index > 0 {
			combined.WriteByte(',')
		}
		combined.Write(part)
	}
	combined.WriteByte(']')
	return json.RawMessage(combined.String()), nil
}

// textPart is a text part of a content array output.
type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
