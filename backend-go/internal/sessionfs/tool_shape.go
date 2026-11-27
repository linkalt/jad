package sessionfs

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// retiredTranscriptHint says what replaced the transcript tool (T-088).
const retiredTranscriptHint = "replaced by tools.extension.profile_transcript (set its limits under tools.extension.profile_transcript)"

// retiredTranscriptsHint says what replaced the transcripts tool (T-096).
const retiredTranscriptsHint = "replaced by tools.extension.profile_list"

// retiredProfileEditHint says what to do instead of the profile_edit tool, which has no
// replacement (T-099).
const retiredProfileEditHint = "edit profile files outside the agent instead"

var (
	toolNodeNames   = []string{"native", "extension", "mcp"}
	nativeToolNames = []string{
		"exec", "async", "subagent", "profile_message", "tool_smith", "load_tool",
	}
	// removedNativeTools are the tools exec replaced (and memory, renamed to records), each
	// with what to do instead. Their keys are refused by name, never ignored, so a setting that still names one says why.
	// The advice is completed by removedToolKeyHint or removedToolListHint.
	removedNativeTools = map[string]string{
		"read":        "read files with exec (cat, sed -n, head) or a saved exec helper",
		"write":       "write files with exec (a heredoc, or a helper)",
		"edit":        "edit files with exec (a helper or a short script)",
		"apply_patch": "apply patches with exec (git apply, patch, or a helper)",
		"notebook":    "edit notebooks with exec (a python helper using nbformat)",
		"grep":        "search with exec (rg, grep)",
		"glob":        "list files with exec (rg --files, find)",
		"bash":        "exec runs shell commands (lang bash, its default); move the settings to tools.native.exec",
		"process":     "exec runs long commands: a call that outlasts wait_ms becomes an async handle",
		"fetch":       "fetch pages with exec (curl, or a helper)",
		"transcript":  retiredTranscriptHint,
		"transcripts": retiredTranscriptsHint,
		"memory":      "memory was renamed to records; move the settings to tools.extension.records and use the name records in tool lists",
	}
	// removedExtensionTools are the tools.extension tools that were retired, each with what
	// replaced it or what to do instead. Their keys, list entries and own-toolset names are refused
	// by name.
	removedExtensionTools = map[string]string{
		"transcript":   retiredTranscriptHint,
		"transcripts":  retiredTranscriptsHint,
		"profile_edit": retiredProfileEditHint,
	}
	// movedNativeTools are the tools that moved from tools.native to another section, each with
	// its new section. Only their tools.native keys are refused: the names stay valid in tool lists,
	// where they now mean the moved tool.
	movedNativeTools = map[string]string{
		"lsp":           "tools.extension.lsp",
		"read_image":    "tools.extension.read_image",
		"code_context":  "tools.extension.code_context",
		"skill":         "tools.extension.skill",
		"task":          "tools.extension.task",
		"records":       "tools.extension.records",
		"request_draft": "tools.extension.request_draft",
		"turn_summary":  "tools.extension.turn_summary",
	}
	// splitNativeTools are the native tools that were split into several extension tools, each with
	// the tools that replaced it and where its settings went. Their tools.native keys are refused
	// with the placement. In a deny list the old name stays an alias of all the new tools
	// (tools.EntryMatches); every other tool list refuses it (splitToolEntryError).
	splitNativeTools = map[string]splitNativeTool{
		"profile": {
			names:     []string{"profile_info", "profile_action"},
			placement: "tools.extension.profile_info (only response_max_bytes remains; its listing keys and allow_children are gone) and tools.extension.profile_action",
		},
	}
	// extensionToolNames are the tools under tools.extension: tools that call a provider API, the
	// LSP, transcript and profile tools, and read_image, code_context, skill, task, records,
	// request_draft and turn_summary (moved from tools.native by T-091). Every one can be lazy through a toolset named by tools.native.load_tool.toolset.
	extensionToolNames = []string{"lsp", "decide_systemone", "web_search", "profile_transcript", "profile_list", "profile_info", "profile_action", "read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"}
)

// splitNativeTool is one entry of splitNativeTools.
type splitNativeTool struct {
	names     []string // the extension tools that replaced it, in order
	placement string   // where its settings went, for the tools.native key's refusal
}

// SplitToolNames returns the extension tools a split native tool name stands for ("profile":
// profile_info and profile_action), or nil for any other name. It is the one source of
// the split: a deny entry naming the old tool covers every tool it returns.
func SplitToolNames(name string) []string {
	split, found := splitNativeTools[name]
	if !found {
		return nil
	}
	return append([]string(nil), split.names...)
}

// splitToolEntryError refuses a split native tool's name in a tool list that is not a deny list:
// the error text continues "<list>[i] ...". It is nil for any other name.
func splitToolEntryError(name string) error {
	split, found := splitNativeTools[name]
	if !found {
		return nil
	}
	last := len(split.names) - 1
	return fmt.Errorf("%q was split into %s and %s; name the ones you mean", name, strings.Join(split.names[:last], ", "), split.names[last])
}

// removedToolHint returns the advice for a retired tool's name in a tool list, which may name a
// native or an extension tool, and whether the name was retired.
func removedToolHint(name string) (string, bool) {
	if hint, removed := removedNativeTools[name]; removed {
		return hint, true
	}
	hint, removed := removedExtensionTools[name]
	return hint, removed
}

// removedToolKeyHint ends a removed tool's advice for a settings key that names it.
func removedToolKeyHint(hint string) string { return hint + "; delete the key" }

// removedToolListHint ends a removed tool's advice for a list entry that names it.
func removedToolListHint(hint string) string { return hint + "; remove it from the list" }

// NativeToolNames lists the names tools.native accepts, in registration order.
func NativeToolNames() []string {
	return append([]string(nil), nativeToolNames...)
}

// ExtensionToolNames lists the names tools.extension accepts.
func ExtensionToolNames() []string {
	return append([]string(nil), extensionToolNames...)
}

// validateToolSettingsShape mirrors the TypeScript loader's namespace checks.
// Individual tool normalizers validate the keys inside each known native tool.
func validateToolSettingsShape(setting map[string]json.RawMessage, settingPath string) error {
	rawTools, exists := setting["tools"]
	if !exists {
		return nil
	}
	tools, err := decodeConfigObject(rawTools, settingPath+": tools")
	if err != nil {
		return configError("%s: tools must be an object", settingPath)
	}
	toolKeys, err := orderedObjectKeys(rawTools)
	if err != nil {
		return configError("%s: tools must be an object", settingPath)
	}
	for _, key := range toolKeys {
		if !containsString(toolNodeNames, key) {
			return unsupportedToolKey(settingPath+": tools", key, toolNodeNames, "tool definitions are configured with tool_definition_paths")
		}
	}

	changed := false
	nativeRaw, nativeExists := tools["native"]
	if nativeExists && strings.TrimSpace(string(nativeRaw)) == "null" {
		// TypeScript uses `native ?? {}`. Canonicalize null here so the native
		// per-tool normalizers receive the same empty object.
		tools["native"] = json.RawMessage(`{}`)
		nativeRaw = tools["native"]
		changed = true
	}
	if nativeExists {
		if _, err := decodeConfigObject(nativeRaw, settingPath+": tools.native"); err != nil {
			return configError("%s: tools.native must be an object", settingPath)
		}
		nativeKeys, err := orderedObjectKeys(nativeRaw)
		if err != nil {
			return configError("%s: tools.native must be an object", settingPath)
		}
		for _, key := range nativeKeys {
			if hint, removed := removedNativeTools[key]; removed {
				return configError("%s: tools.native.%s was removed; %s", settingPath, key, removedToolKeyHint(hint))
			}
			if split, found := splitNativeTools[key]; found {
				return configError("%s: tools.native.%s was split into %s; move the settings there (declare them in a payload toolset that tools.native.load_tool.toolset names to load them on demand)", settingPath, key, split.placement)
			}
			if target, moved := movedNativeTools[key]; moved {
				return configError("%s: tools.native.%s moved to %s; move the settings there (declare %s in a payload toolset that tools.native.load_tool.toolset names to load it on demand)", settingPath, key, target, key)
			}
			if !containsString(nativeToolNames, key) {
				return unsupportedToolKey(settingPath+": tools.native", key, nativeToolNames, "MCP servers are configured under tools.mcp")
			}
		}
	}

	if extensionRaw, exists := tools["extension"]; exists && strings.TrimSpace(string(extensionRaw)) != "null" {
		if _, err := decodeConfigObject(extensionRaw, settingPath+": tools.extension"); err != nil {
			return configError("%s: tools.extension must be an object", settingPath)
		}
		extensionKeys, err := orderedObjectKeys(extensionRaw)
		if err != nil {
			return configError("%s: tools.extension must be an object", settingPath)
		}
		for _, key := range extensionKeys {
			if hint, removed := removedExtensionTools[key]; removed {
				return configError("%s: tools.extension.%s was removed; %s", settingPath, key, removedToolKeyHint(hint))
			}
			if !containsString(extensionToolNames, key) {
				return unsupportedToolKey(settingPath+": tools.extension", key, extensionToolNames, "")
			}
		}
	}

	if mcpRaw, exists := tools["mcp"]; exists && strings.TrimSpace(string(mcpRaw)) != "null" {
		if _, err := decodeConfigObject(mcpRaw, settingPath+": tools.mcp"); err != nil {
			return configError("%s: tools.mcp must be an object", settingPath)
		}
	}

	if changed {
		canonical, err := json.Marshal(tools)
		if err != nil {
			return fmt.Errorf("normalize tools settings: %w", err)
		}
		setting["tools"] = canonical
	}
	return nil
}

func unsupportedToolKey(fieldPath, key string, candidates []string, hint string) error {
	if suggestion, distance := closestToolKey(key, candidates); suggestion != "" && distance <= 2 {
		return configError("%s.%s is not supported; did you mean %s?", fieldPath, key, suggestion)
	}
	sorted := append([]string(nil), candidates...)
	sort.Strings(sorted)
	detail := "supported keys are " + strings.Join(sorted, ", ")
	if hint != "" {
		detail += "; " + hint
	}
	return configError("%s.%s is not supported; %s", fieldPath, key, detail)
}

func closestToolKey(key string, candidates []string) (string, int) {
	best, bestDistance := "", len(key)+1
	for _, candidate := range candidates {
		distance := toolKeyEditDistance(key, candidate)
		if distance <= 2 && distance < bestDistance {
			best, bestDistance = candidate, distance
		}
	}
	return best, bestDistance
}

func toolKeyEditDistance(left, right string) int {
	previous := make([]int, len(right)+1)
	for column := range previous {
		previous[column] = column
	}
	for row := 1; row <= len(left); row++ {
		diagonal := previous[0]
		previous[0] = row
		for column := 1; column <= len(right); column++ {
			current := previous[column]
			cost := 1
			if left[row-1] == right[column-1] {
				cost = 0
			}
			deletion := previous[column] + 1
			insertion := previous[column-1] + 1
			substitution := diagonal + cost
			previous[column] = min(deletion, insertion, substitution)
			diagonal = current
		}
	}
	return previous[len(right)]
}
