package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// loadToolID is the tool's ID in tool_definition_paths.
const loadToolID = "native.load_tool"

// loadToolInputSchema is the schema of sample/tools/native/load_tool.json. It is flat: no oneOf
// or anyOf, which the Anthropic adapter strips from the top level. Which of the three
// uses a call is (list, describe, run, run several) follows from the keys it sends. A batch is
// items; runs, its old name, is taken as items (I5). The batch limit
// (tools.native.load_tool.lazy_load_max) is enforced when the call runs, so it is not in the schema.
var loadToolInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "names":{
      "type":"array",
      "minItems":1,
      "uniqueItems":true,
      "description":"Describe lazy tools: their tool names or patterns, in one call: a tool name, mcp:<server>:<tool>, mcp:<server>:* or * (every lazy tool). Returns each tool's name, id, description and inputSchema. Omit names, run and items to list the lazy tools. At most {{lazy_load_max}} matched tools. Not together with run or items.",
      "items":{"type":"string","minLength":1}
    },
    "run":{
      "type":"string",
      "minLength":1,
      "description":"Run one lazy tool: its exact tool name or mcp:<server>:<tool>, no pattern. Give its arguments in arguments, as its inputSchema says (see names). Not together with names or items."
    },
    "arguments":{
      "type":"object",
      "description":"The arguments of the tool named in run. Defaults to {}. Used only with run.",
      "default":{}
    },
    "items":{
      "type":"array",
      "minItems":1,
      "description":"Run several lazy tools in one call: each item is run (the exact tool name or mcp:<server>:<tool>, no pattern) and arguments (as that tool's inputSchema says, default {}). At most {{lazy_load_max}} items. Tools that change nothing run together; if any of them can change state they run one after another in this order. The results come back in this order, each under a heading naming its run; one failing run does not stop the others. Not together with names, run or arguments.",
      "items":{
        "type":"object",
        "properties":{
          "run":{"type":"string","minLength":1},
          "arguments":{"type":"object","default":{}}
        },
        "required":["run"],
        "additionalProperties":false
      }
    }
  },
  "additionalProperties":false
}`)

// NewLoadToolTool builds load_tool, the runner for a session's lazy tools. A lazy tool is not in
// the model's tools array, so the array never changes with its use. With no names and no run it
// lists the lazy tools as "name — summary" lines. With names it describes the lazy tools they
// select (a tool name, mcp:<server>:<tool>, mcp:<server>:* or *): name, id, description and
// inputSchema. With run it runs one lazy tool, named exactly, through the catalog that runs
// load_tool (ExecutionContext.Dispatcher), with the tool's arguments in arguments, and returns the
// tool's own output. With items it runs several, each dispatched like a single run, and returns
// every output in the order sent (runLazyTools). Only the lazy tools the dispatching catalog holds are listed, described or run,
// so a plan-mode or narrowed catalog does not show what it cannot call. Nothing is written to the lazy set.
func NewLoadToolTool(set *tools.LazySet, loadMax int) (tools.Tool, error) {
	validator, err := tools.CompileSchema(loadToolInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native load_tool schema: %w", err)
	}
	// The {{lazy_load_max}} tokens are filled here too, so a load_tool built without BuildCatalog
	// (a sub-agent's catalog) never shows a raw token; BuildCatalog then replaces the definition.
	limit := int64(descriptionLazyLoadMaxDefault)
	if loadMax > 0 {
		limit = int64(loadMax)
	}
	definition, err := tools.ApplyDescriptionParams(tools.Definition{
		ID:          loadToolID,
		Source:      "native",
		Name:        sessionfs.LoadToolName,
		Description: loadToolDescription,
		InputSchema: append(json.RawMessage(nil), loadToolInputSchema...),
	}, map[string]string{"lazy_load_max": formatInt(limit)})
	if err != nil {
		return tools.Tool{}, fmt.Errorf("native load_tool description: %w", err)
	}
	return tools.Tool{
		Definition:         definition,
		Validator:          validator,
		ReadOnly:           true,
		ExampleOperation:   json.RawMessage(`{"run":"example_tool","arguments":{}}`),
		Delegate:           loadToolDelegate,
		DelegateRuns:       loadToolDelegateRuns,
		NormalizeArguments: normalizeLoadToolArguments,
		ExecuteOutput: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
			_, hasRun := arguments["run"]
			names, hasNames := arguments["names"].([]any)
			_, hasArguments := arguments["arguments"]
			_, hasRuns := arguments[loadToolBatchKey(arguments)]
			_, hasNamesKey := arguments["names"]
			switch {
			case hasRuns && (hasRun || hasNamesKey || hasArguments):
				return refuseLoadTool(execution, invalidLoadToolInputResult("runs cannot be combined with names, run or arguments: put each tool's arguments inside its item of runs"))
			case hasRuns:
				return runLazyTools(ctx, set, loadMax, arguments, execution)
			case hasRun && hasNames:
				return refuseLoadTool(execution, invalidLoadToolInputResult("names and run cannot be combined: describe with names, then run with run"))
			case hasRun:
				return runLazyTool(ctx, set, arguments, execution)
			case hasArguments:
				return refuseLoadTool(execution, invalidLoadToolInputResult("arguments is only used with run"))
			case !hasNames:
				return renderLoadToolResult(execution, loadToolTextResult(execution, listLazyTools(visibleEntries(set.Entries(), execution.Dispatcher), execution.ResultFormat == tools.ResultFormatV2)))
			}
			patterns := make([]string, 0, len(names))
			for _, value := range names {
				name, _ := value.(string)
				patterns = append(patterns, name)
			}
			matches := visibleMatches(set.Match(patterns), execution.Dispatcher)
			count := matchCount(matches)
			if count > loadMax {
				res := tools.ExecutionErrorResult("", tools.StatusError, "batch_too_large",
					fmt.Sprintf("matched %d lazy tools, the limit is %d (tools.lazy_load_max)", count, loadMax),
					tools.Information{Key: "limit", Value: loadMax},
					tools.Information{Key: "matched", Value: count})
				res.Msg = fmt.Sprintf("matched %d, limit %d", count, loadMax)
				return refuseLoadTool(execution, res)
			}
			return renderLoadToolResult(execution, loadToolTextResult(execution, describeLazyTools(patterns, matches, execution.ResultFormat == tools.ResultFormatV2)))
		},
	}, nil
}

const loadToolDescription = "Lazy tools (MCP and extension tools only; native tools are always in your tool list) are not in your tool list. Call with no arguments to list them, names to describe up to {{lazy_load_max}}, run with arguments to run one, or items to run up to {{lazy_load_max}} in one call (parallel when read-only, sequential otherwise; one failure does not stop the rest). A lazy tool is never called by its own name. names, run (with arguments) and items cannot be combined."

// normalizeLoadToolArguments takes runs, the old name of a batch, as items (I5). A runs that
// differs from items is kept for the schema to refuse.
func normalizeLoadToolArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "items", "runs")
	return normalized
}

// loadToolBatchKey is the key of a call's batch: items, or runs for a call that was not
// normalized and has no items.
func loadToolBatchKey(arguments map[string]any) string {
	if _, has := arguments["items"]; !has {
		if _, hasRuns := arguments["runs"]; hasRuns {
			return "runs"
		}
	}
	return "items"
}

// loadToolDelegateRuns is Tool.DelegateRuns of load_tool: a call with items (or runs), a non-empty
// list of {run, arguments} and none of names, run or arguments, runs those tools in the order
// listed. Anything else, a malformed item or both items and runs included, is no batch and runs
// nothing.
func loadToolDelegateRuns(arguments map[string]any) ([]tools.DelegateTarget, bool) {
	key := loadToolBatchKey(arguments)
	raw, present := arguments[key]
	if !present {
		return nil, false
	}
	for _, other := range []string{"run", "names", "arguments", "runs"} {
		if other == key {
			continue
		}
		if _, has := arguments[other]; has {
			return nil, false
		}
	}
	items, isArray := raw.([]any)
	if !isArray || len(items) == 0 {
		return nil, false
	}
	targets := make([]tools.DelegateTarget, 0, len(items))
	for _, item := range items {
		object, isObject := item.(map[string]any)
		if !isObject {
			return nil, false
		}
		for key := range object {
			if key != "run" && key != "arguments" {
				return nil, false
			}
		}
		target, _ := object["run"].(string)
		if target == "" {
			return nil, false
		}
		targetArguments := map[string]any{}
		if value, has := object["arguments"]; has {
			argumentsObject, isObject := value.(map[string]any)
			if !isObject {
				return nil, false
			}
			targetArguments = argumentsObject
		}
		targets = append(targets, tools.DelegateTarget{Target: target, Arguments: targetArguments})
	}
	return targets, true
}

// loadToolDelegate is Tool.Delegate of load_tool: a call with run (and no names, items or runs) runs the tool
// run names with the arguments in arguments, none being {}. Anything else runs nothing.
func loadToolDelegate(arguments map[string]any) (string, map[string]any, bool) {
	target, _ := arguments["run"].(string)
	if target == "" {
		return "", nil, false
	}
	if _, hasNames := arguments["names"]; hasNames {
		return "", nil, false
	}
	for _, key := range []string{"items", "runs"} {
		if _, has := arguments[key]; has {
			return "", nil, false
		}
	}
	targetArguments := map[string]any{}
	if value, present := arguments["arguments"]; present {
		object, isObject := value.(map[string]any)
		if !isObject {
			return "", nil, false
		}
		targetArguments = object
	}
	return target, targetArguments, true
}

// loadToolTextResult is the result of a list or a describe: the text as is under v1, and under
// v2 the head {} and the text as the body.
func loadToolTextResult(execution tools.ExecutionContext, text string) tools.Result {
	res := tools.Result{Body: text, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
	res.PreRendered = execution.ResultFormat != tools.ResultFormatV2
	return res
}

// renderLoadToolResult renders a result of load_tool itself in the call's format and gives its
// metadata to the call's sink.
func renderLoadToolResult(execution tools.ExecutionContext, res tools.Result) (json.RawMessage, error) {
	rendered, err := tools.Render(execution.ResultFormat, execution.CallID, res)
	if err != nil {
		return nil, err
	}
	if execution.MetaSink != nil {
		*execution.MetaSink = res.Meta
	}
	return tools.MarshalJSON(rendered)
}

func refuseLoadTool(execution tools.ExecutionContext, res tools.Result) (json.RawMessage, error) {
	return renderLoadToolResult(execution, res)
}

func invalidLoadToolInputResult(summary string) tools.Result {
	res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", summary)
	res.Msg = summary
	return res
}

// visibleEntries keeps the lazy tools the dispatching catalog holds. With no dispatcher (a call
// made outside a catalog) every tool is kept.
func visibleEntries(entries []tools.LazyEntry, dispatcher tools.Dispatcher) []tools.LazyEntry {
	if dispatcher == nil {
		return entries
	}
	kept := make([]tools.LazyEntry, 0, len(entries))
	for _, entry := range entries {
		if dispatcher.Has(entry.Tool.Definition.Name) {
			kept = append(kept, entry)
		}
	}
	return kept
}

func visibleMatches(matches [][]tools.LazyEntry, dispatcher tools.Dispatcher) [][]tools.LazyEntry {
	kept := make([][]tools.LazyEntry, len(matches))
	for index, entries := range matches {
		kept[index] = visibleEntries(entries, dispatcher)
	}
	return kept
}

// runLazyTool runs the one lazy tool the run argument names through the dispatching catalog and
// returns its output value. The call keeps the call ID, and the execution context passes through
// as it is, with ViaRunner set: the tool answers as it does for an eager tool, with its own
// schema check, its own hooks and its own output. A result it gives for invalid arguments is
// the tool's own.
func runLazyTool(ctx context.Context, set *tools.LazySet, arguments map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
	target, targetArguments, ok := loadToolDelegate(arguments)
	if !ok {
		return refuseLoadTool(execution, invalidLoadToolInputResult("arguments must be an object"))
	}
	name, refusal, resolved := resolveLazyTarget(set, target, execution)
	if !resolved {
		return refuseLoadTool(execution, refusal)
	}
	nested := execution
	nested.ViaRunner = true
	nested.MetaSink = nil
	metaDispatcher, hasMeta := nested.Dispatcher.(tools.MetaDispatcher)
	if !hasMeta {
		return tools.DispatchCall(ctx, nested.Dispatcher, name, targetArguments, nested)
	}
	output, meta, err := tools.DispatchCallWithMeta(ctx, metaDispatcher, name, targetArguments, nested)
	if err != nil {
		return output, err
	}
	if execution.MetaSink != nil && meta != nil && meta.V != 0 {
		*execution.MetaSink = *meta
	}
	return output, nil
}

// resolveLazyTarget is the lazy tool a run names, by its provider name, or the model-facing
// refusal (an error result) when the run cannot start: a pattern, a name that is not a lazy tool
// of the profile, or a tool the dispatching catalog does not hold. ok is true when the target resolved.
func resolveLazyTarget(set *tools.LazySet, target string, execution tools.ExecutionContext) (name string, refusal tools.Result, ok bool) {
	if tools.IsLazyPattern(target) {
		return "", invalidLoadToolInputResult(fmt.Sprintf("run takes one exact tool name or mcp:<server>:<tool>, not the pattern %s; list the lazy tools with %s and no arguments", target, sessionfs.LoadToolName)), false
	}
	entries := set.Match([]string{target})[0]
	if len(entries) != 1 {
		return "", tools.ExecutionErrorResult("", tools.StatusInvalidInput, "unknown_lazy_tool",
			fmt.Sprintf("%s is not a lazy tool of this profile; list the lazy tools with %s and no arguments", target, sessionfs.LoadToolName),
			tools.Information{Key: "tool", Value: target}), false
	}
	name = entries[0].Tool.Definition.Name
	if execution.Dispatcher == nil || !execution.Dispatcher.Has(name) {
		return "", tools.ExecutionErrorResult("", tools.StatusError, "unknown_tool", fmt.Sprintf("Tool %s is not available", name),
			tools.Information{Key: "tool", Value: name}), false
	}
	if judge, judged := execution.Dispatcher.(lazyTargetJudge); judged {
		// The set found the tool to execute; the catalog's judgments find the tool they judge. A run
		// executes only when both are the same tool.
		definition := entries[0].Tool.Definition
		found, found2 := judge.LazyTarget(target)
		if !found2 || found.ID != definition.ID || found.Name != definition.Name || found.Source != definition.Source {
			res := tools.ExecutionErrorResult("", tools.StatusError, "lazy_target_mismatch",
				fmt.Sprintf("%s was not run: the lazy set and the catalog do not identify the same tool for it, so its safety could not be judged", target),
				tools.Information{Key: "tool", Value: target})
			res.Msg = "lazy set and catalog disagree on target"
			return "", res, false
		}
	}
	return name, tools.Result{}, true
}

// lazyTargetJudge is a dispatcher that also judges runs: *tools.Catalog, whose LazyTarget is the
// tool its judgments take a run target for.
type lazyTargetJudge interface {
	LazyTarget(target string) (tools.Definition, bool)
}

// listLazyTools lists every lazy tool, sorted by name, as "name — summary", and says how to describe
// and run them.
func listLazyTools(entries []tools.LazyEntry, v2 bool) string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, entry.Tool.Definition.Name+" — "+entry.Summary)
	}
	sort.Strings(lines)
	if v2 {
		return strings.Join(lines, "\n")
	}
	if len(lines) == 0 {
		return "No lazy tools."
	}
	return strings.Join(lines, "\n") + "\n\n" + loadToolUsage
}

// loadToolUsage ends a list and a description.
const loadToolUsage = "Describe tools with names for their full definition; run one with run (its name) and arguments."

// matchCount is the number of distinct lazy tools the patterns select, a tool counted once
// however many patterns select it.
func matchCount(matches [][]tools.LazyEntry) int {
	seen := map[string]bool{}
	for _, entries := range matches {
		for _, entry := range entries {
			seen[entry.Tool.Definition.ID] = true
		}
	}
	return len(seen)
}

// describeLazyTools describes the lazy tools each pattern selects, one section per pattern in the order
// sent: name, id, description and inputSchema of each tool. A tool is described under the first section
// that selects it; a later section that selects it again says so. A pattern that selects nothing, or a
// name that is not a lazy tool, gets its own line, and the others are still described. The caller has
// checked the count against the limit.
func describeLazyTools(patterns []string, matches [][]tools.LazyEntry, v2 bool) string {
	shown := map[string]bool{}
	sections := make([]string, 0, len(patterns))
	described := false
	for index, pattern := range patterns {
		entries := matches[index]
		if len(entries) == 0 {
			sections = append(sections, noLazyToolLine(pattern))
			continue
		}
		blocks := make([]string, 0, len(entries))
		for _, entry := range entries {
			definition := entry.Tool.Definition
			if shown[definition.ID] {
				blocks = append(blocks, definition.Name+": already described above")
				continue
			}
			shown[definition.ID] = true
			described = true
			schema := string(definition.InputSchema)
			var compact bytes.Buffer
			if json.Compact(&compact, definition.InputSchema) == nil {
				schema = compact.String()
			}
			blocks = append(blocks, "name: "+definition.Name+"\nid: "+definition.ID+"\ndescription: "+definition.Description+"\ninputSchema: "+schema)
		}
		sections = append(sections, strings.Join(blocks, "\n\n"))
	}
	text := strings.Join(sections, "\n\n")
	if described && !v2 {
		text += "\n\n" + loadToolUsage
	}
	return text
}

// noLazyToolLine is the line for a pattern or name that selects no lazy tool of the profile.
func noLazyToolLine(pattern string) string {
	if tools.IsLazyPattern(pattern) {
		return fmt.Sprintf("no lazy tool matches %s", pattern)
	}
	return fmt.Sprintf("%s: not a lazy tool of this profile. Call load_tool with no arguments to list them.", pattern)
}
