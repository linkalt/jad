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
	// loadToolFilter describes the lazy tools every pattern of filter matches.
	loadToolFilter
	// loadToolNames describes the lazy tools names selects (the backend-only old selector).
	loadToolNames
	// loadToolSingle runs one target and returns its own output.
	loadToolSingle
	// loadToolBatch runs several targets, or the targets of an old items/runs batch of any length,
	// and returns every output under its heading.
	loadToolBatch
)

// loadToolCall is a parsed load_tool call. Only a valid run or batch has targets, and only a
// filter or names call has patterns; an invalid call has a reason and nothing else.
type loadToolCall struct {
	mode     loadToolMode
	patterns []string
	targets  []tools.DelegateTarget
	reason   string
}

// parseLoadToolCall reads the decoded arguments of a load_tool call, the same way for the
// judgments and for execution. The keys it knows are filter, names, run, argument, arguments,
// items and runs; any other key is ignored. A selector (filter or names) and a run (run with its
// inputs, or an old items/runs batch) are told apart by which keys are present, so a selector
// sent with a run is refused, even filter: []. The whole call is checked before any target is
// returned, so no part of a refused call runs. The arguments, and the input objects in them, are
// never changed; a target sent without an input gets its own empty object.
func parseLoadToolCall(arguments map[string]any) loadToolCall {
	filter, hasFilter := arguments["filter"]
	names, hasNames := arguments["names"]
	run, hasRun := arguments["run"]
	argument, hasArgument := arguments["argument"]
	legacyArguments, hasLegacyArguments := arguments["arguments"]
	items, hasItems := arguments["items"]
	runs, hasRuns := arguments["runs"]
	hasInputs := hasArgument || hasLegacyArguments
	hasBatch := hasItems || hasRuns
	switch {
	case hasFilter && hasNames:
		return invalidLoadToolCall("filter and names cannot be combined: describe with filter")
	case hasNames && (hasRun || hasInputs || hasBatch):
		return invalidLoadToolCall("names cannot be combined with run, argument or items: describe with filter, then run with run")
	case hasFilter && (hasRun || hasInputs || hasBatch):
		return invalidLoadToolCall("filter cannot be combined with run, argument or items: describe with filter, then run with run")
	case hasFilter:
		return parseLoadToolFilter(filter)
	case hasNames:
		return parseLoadToolNames(names)
	case hasBatch && (hasRun || hasInputs):
		return invalidLoadToolCall("items cannot be combined with run, argument or arguments: put each tool's arguments inside its item")
	case hasBatch:
		return parseLoadToolBatch(items, hasItems, runs, hasRuns)
	case hasArgument && hasLegacyArguments:
		return invalidLoadToolCall("argument and arguments cannot be combined: send the inputs once, in argument")
	case hasRun && hasArgument:
		return parseLoadToolRun(run, argument, true)
	case hasRun:
		return parseLoadToolRun(run, legacyArguments, hasLegacyArguments)
	case hasInputs:
		return invalidLoadToolCall("argument is only used with run")
	}
	return loadToolCall{mode: loadToolList}
}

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
	return loadToolCall{mode: loadToolFilter, patterns: patterns}
}

// parseLoadToolNames reads names, the old selector: a non-empty list of distinct non-empty strings.
func parseLoadToolNames(value any) loadToolCall {
	list, isList := value.([]any)
	if !isList || len(list) == 0 {
		return invalidLoadToolCall("names must be a non-empty list of tool names or patterns; describe with filter")
	}
	patterns := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, element := range list {
		pattern, isText := element.(string)
		if !isText || pattern == "" {
			return invalidLoadToolCall("names must be a non-empty list of tool names or patterns; describe with filter")
		}
		if _, repeated := seen[pattern]; repeated {
			return invalidLoadToolCall("names lists " + pattern + " twice")
		}
		seen[pattern] = struct{}{}
		patterns = append(patterns, pattern)
	}
	return loadToolCall{mode: loadToolNames, patterns: patterns}
}

// parseLoadToolRun reads run (one target, or a non-empty list of them) and its inputs (one object,
// or a list holding one object per target, by position). Without inputs each target gets {}.
// One target is a single run; several are a batch.
func parseLoadToolRun(run, inputs any, hasInputs bool) loadToolCall {
	var targets []string
	switch value := run.(type) {
	case string:
		if value == "" {
			return invalidLoadToolCall("run must name a tool")
		}
		targets = []string{value}
	case []any:
		if len(value) == 0 {
			return invalidLoadToolCall("run must be a non-empty list of tool names")
		}
		targets = make([]string, 0, len(value))
		for _, element := range value {
			target, isText := element.(string)
			if !isText || target == "" {
				return invalidLoadToolCall("run must be a non-empty list of tool names")
			}
			targets = append(targets, target)
		}
	default:
		return invalidLoadToolCall("run must be a non-empty list of tool names")
	}
	var objects []map[string]any
	if hasInputs {
		switch value := inputs.(type) {
		case map[string]any:
			objects = []map[string]any{value}
		case []any:
			objects = make([]map[string]any, 0, len(value))
			for _, element := range value {
				object, isObject := element.(map[string]any)
				if !isObject {
					return invalidLoadToolCall("argument must be a list of objects, one per tool in run")
				}
				objects = append(objects, object)
			}
		default:
			return invalidLoadToolCall("argument must be a list of objects, one per tool in run")
		}
		if len(objects) != len(targets) {
			return invalidLoadToolCall("argument must hold one object per tool in run, in the same order")
		}
	}
	parsed := make([]tools.DelegateTarget, len(targets))
	for index, target := range targets {
		targetArguments := map[string]any{}
		if hasInputs {
			targetArguments = objects[index]
		}
		parsed[index] = tools.DelegateTarget{Target: target, Arguments: targetArguments}
	}
	mode := loadToolSingle
	if len(parsed) > 1 {
		mode = loadToolBatch
	}
	return loadToolCall{mode: mode, targets: parsed}
}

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
