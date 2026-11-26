package native

import (
	"reflect"
	"strings"

	"jad/backend-go/internal/tools"
)

// loadToolMode is what a load_tool call asks for.
type loadToolMode int

const (
	// loadToolInvalid runs and describes nothing; loadToolCall.reason says why.
	loadToolInvalid loadToolMode = iota
	// loadToolList lists the lazy tools: no selector and no run, or filter: [].
	loadToolList
	// loadToolFilter lists, without describing them, the lazy tools every pattern of filter matches.
	loadToolFilter
	// loadToolName describes the lazy tools any pattern of name matches by name.
	loadToolName
	// loadToolNames describes the lazy tools names selects (the backend-only old selector).
	loadToolNames
	// loadToolSingle runs one target, named by run outside items, and returns its own output.
	loadToolSingle
	// loadToolBatch runs the targets of an items (or old runs) batch of any length, one included,
	// and returns every output under its heading.
	loadToolBatch
)

// loadToolCall is a parsed load_tool call. Only a valid run or batch has targets, and only a
// filter, name or names call has patterns (a filter call also its compiled filter); an invalid call has a reason and nothing else.
type loadToolCall struct {
	mode     loadToolMode
	patterns []string
	filter   filterExpr
	targets  []tools.DelegateTarget
	reason   string
}

// parseLoadToolCall reads the decoded arguments of a load_tool call, the same way for the
// judgments and for execution. The keys it knows are filter, name, names, run, argument,
// arguments, items and runs; any other key is ignored. A selector (filter, name or names) and a
// run (run with its inputs, or an old items/runs batch) are told apart by which keys are present:
// two selectors, or a selector sent with a run, are refused, even filter: []. The whole call is
// checked before any target is returned, so no part of a refused call runs. The arguments, and the
// input objects in them, are never changed; a target sent without an input gets its own empty
// object.
func parseLoadToolCall(arguments map[string]any) loadToolCall {
	filter, hasFilter := arguments["filter"]
	name, hasName := arguments["name"]
	names, hasNames := arguments["names"]
	run, hasRun := arguments["run"]
	argument, hasArgument := arguments["argument"]
	legacyArguments, hasLegacyArguments := arguments["arguments"]
	items, hasItems := arguments["items"]
	runs, hasRuns := arguments["runs"]
	hasInputs := hasArgument || hasLegacyArguments
	hasBatch := hasItems || hasRuns
	switch {
	case hasFilter && hasName:
		return invalidLoadToolCall("filter and name cannot be combined: " + loadToolSelectorRecovery)
	case hasFilter && hasNames:
		return invalidLoadToolCall("filter and names cannot be combined: " + loadToolSelectorRecovery)
	case hasName && hasNames:
		return invalidLoadToolCall("name and names cannot be combined: describe with name")
	case hasName && (hasRun || hasInputs || hasBatch):
		return invalidLoadToolCall("name cannot be combined with run, argument or items: describe with name in one call; " + loadToolItemsRecovery + ", in another")
	case hasNames && (hasRun || hasInputs || hasBatch):
		return invalidLoadToolCall("names cannot be combined with run, argument or items: describe with name in one call; " + loadToolItemsRecovery + ", in another")
	case hasFilter && (hasRun || hasInputs || hasBatch):
		return invalidLoadToolCall("filter cannot be combined with run, argument or items: list with filter in one call; " + loadToolItemsRecovery + ", in another")
	case hasFilter:
		return parseLoadToolFilter(filter)
	case hasName:
		return parseLoadToolName(name)
	case hasNames:
		return parseLoadToolNames(names)
	case hasBatch && (hasRun || hasInputs):
		return invalidLoadToolCall("items cannot be combined with run, argument or arguments outside items: put each tool's run and argument in its own item")
	case hasBatch:
		return parseLoadToolBatch(items, hasItems, runs, hasRuns)
	case hasArgument && hasLegacyArguments:
		return invalidLoadToolCall("argument and arguments cannot be combined: " + loadToolItemsRecovery)
	case hasRun && hasArgument:
		return parseLoadToolRun(run, argument, true)
	case hasRun:
		return parseLoadToolRun(run, legacyArguments, hasLegacyArguments)
	case hasInputs:
		return invalidLoadToolCall("argument outside items has no tool to run: " + loadToolItemsRecovery + ", each input in the same item as its tool")
	}
	return loadToolCall{mode: loadToolList}
}

// loadToolSelectorRecovery is how a call that mixes selectors is told which one does what.
const loadToolSelectorRecovery = "list with filter in one call; describe with name in another"

func invalidLoadToolCall(reason string) loadToolCall {
	return loadToolCall{mode: loadToolInvalid, reason: reason}
}

// parseLoadToolFilter reads filter: a list of non-blank strings. An empty list lists the tools.
func parseLoadToolFilter(value any) loadToolCall {
	list, isList := value.([]any)
	if !isList {
		return invalidLoadToolCall("filter must be a list of patterns")
	}
	if len(list) == 0 {
		return loadToolCall{mode: loadToolList}
	}
	patterns := make([]string, 0, len(list))
	for _, element := range list {
		pattern, isText := element.(string)
		if !isText || strings.TrimSpace(pattern) == "" {
			return invalidLoadToolCall("filter must be a list of non-blank patterns")
		}
		patterns = append(patterns, pattern)
	}
	filter, err := compileFilterExpr(patterns)
	if err != nil {
		return invalidLoadToolCall("filter is invalid: " + err.Error())
	}
	return loadToolCall{mode: loadToolFilter, patterns: patterns, filter: filter}
}

// parseLoadToolName reads name: a non-empty list of non-blank glob patterns, or one non-blank
// pattern, read as a list of one. A pattern may repeat; each tool is described once.
func parseLoadToolName(value any) loadToolCall {
	const reason = "name must be a non-empty list of non-blank tool name patterns"
	if pattern, isText := value.(string); isText {
		if strings.TrimSpace(pattern) == "" {
			return invalidLoadToolCall(reason)
		}
		return loadToolCall{mode: loadToolName, patterns: []string{pattern}}
	}
	list, isList := value.([]any)
	if !isList || len(list) == 0 {
		return invalidLoadToolCall(reason)
	}
	patterns := make([]string, 0, len(list))
	for _, element := range list {
		pattern, isText := element.(string)
		if !isText || strings.TrimSpace(pattern) == "" {
			return invalidLoadToolCall(reason)
		}
		patterns = append(patterns, pattern)
	}
	return loadToolCall{mode: loadToolName, patterns: patterns}
}

// parseLoadToolNames reads names, the old selector: a non-empty list of distinct non-empty strings.
func parseLoadToolNames(value any) loadToolCall {
	list, isList := value.([]any)
	if !isList || len(list) == 0 {
		return invalidLoadToolCall("names must be a non-empty list of tool names or patterns; describe with name")
	}
	patterns := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, element := range list {
		pattern, isText := element.(string)
		if !isText || pattern == "" {
			return invalidLoadToolCall("names must be a non-empty list of tool names or patterns; describe with name")
		}
		if _, repeated := seen[pattern]; repeated {
			return invalidLoadToolCall("names lists " + pattern + " twice")
		}
		seen[pattern] = struct{}{}
		patterns = append(patterns, pattern)
	}
	return loadToolCall{mode: loadToolNames, patterns: patterns}
}

// parseLoadToolRun reads a run outside items, the form the backend still takes: run, one tool
// name, and optionally its input, one object (under argument or, its older name, arguments; the
// caller has refused both). Without an input the target gets {}. It is a single run, never a
// batch: run is not a list, and a list is refused whole, not run in part or one by one.
func parseLoadToolRun(run, input any, hasInput bool) loadToolCall {
	target, isText := run.(string)
	if !isText || target == "" {
		return invalidLoadToolCall("run outside items must be one tool name: " + loadToolItemsRecovery)
	}
	targetArguments := map[string]any{}
	if hasInput {
		object, isObject := input.(map[string]any)
		if !isObject {
			return invalidLoadToolCall("argument outside items must be one object, the input of the tool in run: " + loadToolItemsRecovery)
		}
		targetArguments = object
	}
	return loadToolCall{mode: loadToolSingle, targets: []tools.DelegateTarget{{Target: target, Arguments: targetArguments}}}
}

// loadToolItemsRecovery is how a refused call is told to run tools: the declared form, each tool
// in its own item with its own input.
const loadToolItemsRecovery = "to run tools, send items, one object per tool with run and optionally argument"

// parseLoadToolBatch reads a batch: items, or runs, its older name. Each item is an object with
// run (a tool name) and optionally its input, one object under argument or arguments (the older
// name), never both; its other keys are ignored. Sent under both names, the batch runs once when
// both hold the same targets and inputs, and is refused otherwise. A batch is a batch even with one
// item.
func parseLoadToolBatch(items any, hasItems bool, runs any, hasRuns bool) loadToolCall {
	var targets []tools.DelegateTarget
	if hasItems {
		parsed, ok := parseLoadToolItems(items)
		if !ok {
			return invalidLoadToolCall(loadToolItemsReason)
		}
		targets = parsed
	}
	if hasRuns {
		parsed, ok := parseLoadToolItems(runs)
		if !ok {
			return invalidLoadToolCall(loadToolItemsReason)
		}
		if hasItems && !reflect.DeepEqual(targets, parsed) {
			return invalidLoadToolCall("items and runs list different tools or arguments: send items only")
		}
		targets = parsed
	}
	return loadToolCall{mode: loadToolBatch, targets: targets}
}

const loadToolItemsReason = "items must be a non-empty list of objects with run (a tool name) and optionally argument (an object), not both argument and arguments"

func parseLoadToolItems(value any) ([]tools.DelegateTarget, bool) {
	list, isList := value.([]any)
	if !isList || len(list) == 0 {
		return nil, false
	}
	targets := make([]tools.DelegateTarget, 0, len(list))
	for _, element := range list {
		item, isObject := element.(map[string]any)
		if !isObject {
			return nil, false
		}
		target, _ := item["run"].(string)
		if target == "" {
			return nil, false
		}
		argument, hasArgument := item["argument"]
		legacyArguments, hasLegacyArguments := item["arguments"]
		if hasArgument && hasLegacyArguments {
			return nil, false
		}
		if hasLegacyArguments {
			argument, hasArgument = legacyArguments, true
		}
		targetArguments := map[string]any{}
		if hasArgument {
			object, isObject := argument.(map[string]any)
			if !isObject {
				return nil, false
			}
			targetArguments = object
		}
		targets = append(targets, tools.DelegateTarget{Target: target, Arguments: targetArguments})
	}
	return targets, true
}
