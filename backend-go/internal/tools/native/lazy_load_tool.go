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

// loadToolInputSchema is the schema of sample/tools/native/load_tool.json, the definition the
// model sees. It is flat: no oneOf or anyOf, which the Anthropic adapter strips from the top
// level. It declares one form of each key: filter, a list of patterns that narrows the listing;
// name, a non-empty list of tool name globs whose definitions to describe; items, a list of calls,
// each pairing run, one tool name, with argument, that tool's own input object. The forms the
// backend still runs (a name given as one text, run and argument or arguments outside items,
// names, the old runs batch, an item's arguments) are only in loadToolRuntimeSchema. Which use a
// call is (list, describe, run) follows from the keys it sends (parseLoadToolCall). The limit
// (tools.native.load_tool.lazy_load_max) is enforced when the call runs, so it is not in the schema.
var loadToolInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "filter":{
      "type":"array",
      "description":"List by name, description; !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \\ esc.",
      "items":{"type":"string"}
    },
    "name":{
      "type":"array",
      "minItems":1,
      "description":"Describe up to {{lazy_load_max}} tools whose name or MCP id matches any glob (* ?, any case; else exact).",
      "items":{"type":"string","minLength":1}
    },
    "items":{
      "type":"array",
      "minItems":1,
      "description":"Up to {{lazy_load_max}} lazy tool calls, results in this order; repeats allowed. Each pairs one tool with its own input.",
      "items":{
        "type":"object",
        "properties":{
          "run":{"type":"string","minLength":1,"description":"Exact lazy tool name or mcp:<server>:<tool>, no patterns."},
          "argument":{"type":"object","description":"This tool's input, as its inputSchema says. Omit to send {}."}
        },
        "required":["run"],
        "additionalProperties":false
      }
    }
  },
  "additionalProperties":false
}`)

// loadToolRuntimeSchema is the schema the catalog checks a load_tool call against before it runs.
// It is not the definition the model sees (loadToolInputSchema): it also takes every form the
// backend still runs: run outside items, one tool name (never a list) with one input object under
// argument or arguments; name as one pattern as well as a list of them; names; and the runs batch,
// whose items, like those of items, take their input under argument or arguments. A wrong type at
// one of these keys fails validation; it is not stripped, so validation never removes a key the
// call parser reads (two batches or two inputs that conflict are refused by the parser, not
// hidden). The input objects of a run are free-form: the target checks them. Which keys may go
// together is the parser's rule (parseLoadToolCall), the same for the judgments and for execution.
var loadToolRuntimeSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "filter":{"type":"array","items":{"type":"string"}},
    "name":{"anyOf":[{"type":"string","minLength":1},{"type":"array","minItems":1,"items":{"type":"string","minLength":1}}]},
    "names":{"type":"array","minItems":1,"uniqueItems":true,"items":{"type":"string","minLength":1}},
    "run":{"type":"string","minLength":1},
    "argument":{"type":"object"},
    "arguments":{"type":"object"},
    "items":{"$ref":"#/$defs/batch"},
    "runs":{"$ref":"#/$defs/batch"}
  },
  "additionalProperties":false,
  "$defs":{
    "batch":{
      "type":"array",
      "minItems":1,
      "items":{
        "type":"object",
        "properties":{"run":{"type":"string","minLength":1},"argument":{"type":"object"},"arguments":{"type":"object"}},
        "required":["run"],
        "additionalProperties":false
      }
    }
  }
}`)

// NewLoadToolTool builds load_tool, the runner for a session's lazy tools. A lazy tool is not in
// the model's tools array, so the array never changes with its use. What a call asks for is read
// once, by parseLoadToolCall, for the judgments (Delegate, DelegateRuns) and for execution alike.
// With nothing to describe or run it lists the lazy tools as "name — summary" lines; with filter it
// lists, the same way and without describing them, the lazy tools every pattern matches by name or
// description. With name it describes the lazy tools any glob pattern matches by name (or MCP id);
// with names, the old selector, the tools a name selects (a tool name, mcp:<server>:<tool>,
// mcp:<server>:* or *). With items it runs each item's lazy tool, named exactly, with the item's own
// input, through the catalog that runs load_tool (ExecutionContext.Dispatcher), like a single run,
// and returns every output in the order sent (runLazyTools). A run outside items, the form the
// backend still takes, runs one lazy tool and returns the tool's own output. Only the lazy tools the
// dispatching catalog holds are listed, described or run, so a plan-mode or narrowed catalog does
// not show what it cannot call. Nothing is written to the lazy set.
func NewLoadToolTool(set *tools.LazySet, loadMax int) (tools.Tool, error) {
	validator, err := tools.CompileSchema(loadToolRuntimeSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native load_tool runtime schema: %w", err)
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
		Definition:       definition,
		Validator:        validator,
		ReadOnly:         true,
		ExampleOperation: json.RawMessage(`{"items":[{"run":"example_tool","argument":{}}]}`),
		Delegate:         loadToolDelegate,
		DelegateRuns:     loadToolDelegateRuns,
		ExecuteOutput: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
			call := parseLoadToolCall(arguments)
			switch call.mode {
			case loadToolInvalid:
				return refuseLoadTool(execution, invalidLoadToolInputResult(call.reason))
			case loadToolSingle:
				return runLazyTool(ctx, set, call.targets[0], execution)
			case loadToolBatch:
				return runLazyTools(ctx, set, loadMax, call.targets, execution)
			case loadToolFilter:
				return renderLoadToolResult(execution, listFilteredLazyTools(catalogCopies(set, set.Entries(), execution.Dispatcher), call.filter, execution.Dispatcher))
			case loadToolName:
				return renderLoadToolResult(execution, describeNamedLazyTools(catalogCopies(set, set.Entries(), execution.Dispatcher), call.patterns, loadMax, execution.Dispatcher))
			case loadToolNames:
				matches := visibleMatches(catalogCopyMatches(set, set.Match(call.patterns), execution.Dispatcher), execution.Dispatcher)
				if count := matchCount(matches); count > loadMax {
					return refuseLoadTool(execution, batchTooLargeResult(count, loadMax))
				}
				return renderLoadToolResult(execution, loadToolTextResult(describeLazyTools(call.patterns, matches)))
			}
			return renderLoadToolResult(execution, loadToolTextResult(listLazyTools(visibleEntries(catalogCopies(set, set.Entries(), execution.Dispatcher), execution.Dispatcher))))
		},
	}, nil
}

const loadToolDescription = "Lazy tools (MCP and extension tools only; native tools are always in your tool list) are not in your tool list and are never called by their own name. No arguments, or filter [], lists them. filter lists only the matching ones, without definitions. name describes up to {{lazy_load_max}} tools it matches, with their inputSchema. items runs up to {{lazy_load_max}} of them in one call, each item a tool name in run with its own input in argument (items may overlap; results follow item order; one failure does not stop the rest). Send one of filter, name or items."

// loadToolDelegateRuns is Tool.DelegateRuns of load_tool: the targets of a call that
// parseLoadToolCall reads as a batch (an items or old runs batch of any length), in the order
// sent. Any other call, a refused one included, is no batch.
func loadToolDelegateRuns(arguments map[string]any) ([]tools.DelegateTarget, bool) {
	call := parseLoadToolCall(arguments)
	if call.mode != loadToolBatch {
		return nil, false
	}
	return call.targets, true
}

// loadToolDelegate is Tool.Delegate of load_tool: the one target, with its input, of a call that
// parseLoadToolCall reads as a single run. Any other call runs no single target.
func loadToolDelegate(arguments map[string]any) (string, map[string]any, bool) {
	call := parseLoadToolCall(arguments)
	if call.mode != loadToolSingle {
		return "", nil, false
	}
	return call.targets[0].Target, call.targets[0].Arguments, true
}

// loadToolTextResult is the result of a list or a describe: the head {} and the text as the body.
func loadToolTextResult(text string) tools.Result {
	return tools.Result{Body: text, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
}

// renderLoadToolResult renders a result of load_tool itself in v2 and gives its
// metadata to the call's sink.
func renderLoadToolResult(execution tools.ExecutionContext, res tools.Result) (json.RawMessage, error) {
	rendered, err := tools.Render(res)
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

// catalogCopies gives each lazy entry the definition the dispatching catalog holds for it, so list,
// filter, name and names show what a run executes: a toolset child's own copy of a server it shares
// by ID with its owner has its own description and inputSchema, not the owner's bound copy. The
// catalog's copy replaces the bound one only when it is the same tool by the identity a run is
// judged on (ID, name and source, as resolveLazyTarget requires); a summary is made again only
// when the description differs. A dispatcher that is no judge, or does not hold the tool as a lazy
// target, leaves the bound entry as it is. The set is not written.
func catalogCopies(set *tools.LazySet, entries []tools.LazyEntry, dispatcher tools.Dispatcher) []tools.LazyEntry {
	judge, judged := dispatcher.(lazyTargetJudge)
	if !judged || len(entries) == 0 {
		return entries
	}
	copies := make([]tools.LazyEntry, len(entries))
	for index, entry := range entries {
		copies[index] = entry
		bound := entry.Tool.Definition
		found, ok := judge.LazyTarget(bound.Name)
		if !ok || found.ID != bound.ID || found.Name != bound.Name || found.Source != bound.Source {
			continue
		}
		copies[index].Tool.Definition = found
		if found.Description != bound.Description {
			copies[index].Summary = set.SummaryFor(found.Description)
		}
	}
	return copies
}

// catalogCopyMatches is catalogCopies for the entries each pattern of a names call matched.
func catalogCopyMatches(set *tools.LazySet, matches [][]tools.LazyEntry, dispatcher tools.Dispatcher) [][]tools.LazyEntry {
	copies := make([][]tools.LazyEntry, len(matches))
	for index, entries := range matches {
		copies[index] = catalogCopies(set, entries, dispatcher)
	}
	return copies
}

func visibleMatches(matches [][]tools.LazyEntry, dispatcher tools.Dispatcher) [][]tools.LazyEntry {
	kept := make([][]tools.LazyEntry, len(matches))
	for index, entries := range matches {
		kept[index] = visibleEntries(entries, dispatcher)
	}
	return kept
}

// runLazyTool runs the one lazy tool of a single run through the dispatching catalog and returns
// its output value. The call keeps the call ID, and the execution context passes through as it
// is, with ViaRunner set and without the keys ignored on the load_tool call itself: the tool
// answers as it does for an eager tool, with its own schema check, its own hooks, its own ignored
// keys and its own output. A result it gives for invalid arguments is the tool's own.
func runLazyTool(ctx context.Context, set *tools.LazySet, run tools.DelegateTarget, execution tools.ExecutionContext) (json.RawMessage, error) {
	target, targetArguments := run.Target, run.Arguments
	name, refusal, resolved := resolveLazyTarget(set, target, execution)
	if !resolved {
		return refuseLoadTool(execution, refusal)
	}
	nested := execution
	nested.ViaRunner = true
	nested.MetaSink = nil
	// The keys the catalog stripped from the load_tool call are load_tool's, not the target's.
	nested.IgnoredKeys = nil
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

// listLazyTools lists every lazy tool, sorted by name, as "name — summary".
func listLazyTools(entries []tools.LazyEntry) string {
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		lines = append(lines, entry.Tool.Definition.Name+" — "+entry.Summary)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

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
func describeLazyTools(patterns []string, matches [][]tools.LazyEntry) string {
	shown := map[string]bool{}
	sections := make([]string, 0, len(patterns))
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
			blocks = append(blocks, describeLazyDefinition(definition))
		}
		sections = append(sections, strings.Join(blocks, "\n\n"))
	}
	return strings.Join(sections, "\n\n")
}

// describeLazyDefinition is the block that describes one lazy tool: name, id, full description and
// the compact inputSchema.
func describeLazyDefinition(definition tools.Definition) string {
	schema := string(definition.InputSchema)
	var compact bytes.Buffer
	if json.Compact(&compact, definition.InputSchema) == nil {
		schema = compact.String()
	}
	return "name: " + definition.Name + "\nid: " + definition.ID + "\ndescription: " + definition.Description + "\ninputSchema: " + schema
}

// noLazyToolLine is the line for a pattern or name that selects no lazy tool of the profile.
func noLazyToolLine(pattern string) string {
	if tools.IsLazyPattern(pattern) {
		return fmt.Sprintf("no lazy tool matches %s", pattern)
	}
	return fmt.Sprintf("%s: not a lazy tool of this profile. Call load_tool with no arguments to list them.", pattern)
}

// batchTooLargeResult refuses a call that selects more lazy tools than
// tools.native.load_tool.lazy_load_max allows.
func batchTooLargeResult(count, loadMax int) tools.Result {
	res := tools.ExecutionErrorResult("", tools.StatusError, "batch_too_large",
		fmt.Sprintf("matched %d lazy tools, the limit is %d (tools.native.load_tool.lazy_load_max); narrow the name patterns", count, loadMax),
		tools.Information{Key: "limit", Value: loadMax},
		tools.Information{Key: "matched", Value: count})
	res.Msg = fmt.Sprintf("matched %d, limit %d", count, loadMax)
	return res
}
