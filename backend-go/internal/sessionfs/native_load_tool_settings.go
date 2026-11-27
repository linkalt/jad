package sessionfs

import (
	"encoding/json"
	"strings"
)

// nativeLoadToolKeys are the keys tools.native.load_tool accepts.
var nativeLoadToolKeys = []string{"lazy_load_max", "lazy_summary_bytes", "toolset"}

// nativeLoadToolRetiredKeys are the keys load_tool lost (T-097): lazy, its list of tool names,
// is gone and the lazy tools come only from the toolsets that load_tool.toolset names. A file
// that still sets one is refused by name, whatever the value (rejectRetiredLoadToolKeys, the
// own-toolset rule); none is ever read or ignored.
var nativeLoadToolRetiredKeys = []string{"lazy"}

// loadToolLazyRetiredHint says where the lazy tools come from now; the retirement refusals of
// the toolset, the settings and a profile's tools block end with it.
const loadToolLazyRetiredHint = "lazy tools now come only from payload toolsets: remove the key, declare the tools in a toolset file that has only extension tools and MCP servers, and list the ID of that toolset (not the tool names) in tools.native.load_tool.toolset of the shared toolset that carries load_tool for the profile; a sub-agent uses the lazy tools of the profile that owns it"

// rejectRetiredLoadToolKeys is the config error for a retired key of the load_tool object raw,
// where naming its source; nil when it has none. Only the presence of a member counts: the
// object is not otherwise read, so a value of any form, null included, is refused, and a value
// that is not an object is left to the normalizer.
func rejectRetiredLoadToolKeys(raw json.RawMessage, where string) error {
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil
	}
	for _, key := range keys {
		if containsString(nativeLoadToolRetiredKeys, key) {
			return configError("%s: tools.native.load_tool.%s was removed; %s", where, key, loadToolLazyRetiredHint)
		}
	}
	return nil
}

// Bounds of tools.native.load_tool.lazy_summary_bytes; the default keeps one summary line short
// enough that a long list of lazy tools stays small in the model's context.
const (
	defaultLazySummaryBytes = 256
	minLazySummaryBytes     = 1
	maxLazySummaryBytes     = 4096
)

// Bounds of tools.native.load_tool.lazy_load_max, the most lazy tools one load_tool describe call
// may match and the most items one load_tool runs call may list.
const (
	defaultLazyLoadMax = 16
	minLazyLoadMax     = 1
	maxLazyLoadMax     = 100
)

// NativeLoadToolSettings is tools.native.load_tool: its presence enables the tool, and the tool
// owns the lazy list and lazy-tool toolsets it runs. The profile does not own any of this; a
// profile reaches it through the toolset it names.
type NativeLoadToolSettings struct {
	// Lazy lists the tools the model sees by name and summary only, through load_tool: MCP tools
	// (mcp:<server>:<tool>, mcp:<server>:*) and extension tools (web_search, decide_systemone, profile_transcript, profile_list and the others of tools.extension).
	// Owned by load_tool and read through LazyEntries / SessionConfig.LazyTools; nil when the
	// key is absent.
	Lazy []string
	// Toolset lists toolset IDs owned by load_tool whose extension and MCP tools are composed
	// into the session and made lazy without listing them in the profile's toolset.
	Toolset []string
	// ToolsetLazy holds the lazy entries derived during compose from Toolset (each declared
	// extension name and mcp:<server-id>:* for each declared MCP server, in list order,
	// deduplicated). Attached by the loader, never user-writable in settings JSON.
	ToolsetLazy []string
	// ToolsetLazySources maps each entry in ToolsetLazy to the first load_tool toolset ID that
	// declared it, for error attribution.
	ToolsetLazySources map[string]string
	// SummaryBytes bounds the first line of a lazy tool's description that the model sees in
	// place of the full description.
	SummaryBytes int64
	// LoadMax bounds how many lazy tools one load_tool describe call (names) may match, and how
	// many items one load_tool runs call may list.
	LoadMax int64
}

// LazyEntries returns load_tool's lazy list followed by derived entries from Toolset not already
// present, or nil when load_tool is not configured or has no lazy entries.
func (s *NativeLoadToolSettings) LazyEntries() []string {
	if s == nil {
		return nil
	}
	if len(s.ToolsetLazy) == 0 {
		return s.Lazy
	}
	if len(s.Lazy) == 0 {
		return s.ToolsetLazy
	}
	merged := make([]string, 0, len(s.Lazy)+len(s.ToolsetLazy))
	merged = append(merged, s.Lazy...)
	for _, entry := range s.ToolsetLazy {
		if !containsString(merged, entry) {
			merged = append(merged, entry)
		}
	}
	return merged
}

// normalizeNativeLoadToolSettings reads tools.native.load_tool. The value must be an object; {}
// enables the tool with no lazy tools and the default bounds.
func normalizeNativeLoadToolSettings(setting map[string]json.RawMessage, settingPath string) (*NativeLoadToolSettings, error) {
	nativeRaw, exists, err := nativeEnvelope(setting, settingPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	nativeFields, err := decodeConfigObject(nativeRaw, settingPath+": tools.native")
	if err != nil {
		return nil, err
	}
	raw, exists := nativeFields["load_tool"]
	if !exists {
		return nil, nil
	}
	const section = "tools.native.load_tool"
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	if err := rejectRetiredLoadToolKeys(raw, settingPath); err != nil {
		return nil, err
	}
	for _, key := range keys {
		if !containsString(nativeLoadToolKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeLoadToolKeys, "")
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	settings := &NativeLoadToolSettings{}
	if settings.SummaryBytes, err = configuredInteger(fields, "lazy_summary_bytes", defaultLazySummaryBytes, minLazySummaryBytes, maxLazySummaryBytes, settingPath, section); err != nil {
		return nil, err
	}
	if settings.LoadMax, err = configuredInteger(fields, "lazy_load_max", defaultLazyLoadMax, minLazyLoadMax, maxLazyLoadMax, settingPath, section); err != nil {
		return nil, err
	}
	if toolsetRaw, hasToolset := fields["toolset"]; hasToolset {
		if settings.Toolset, err = normalizeLoadToolToolset(toolsetRaw, settingPath+": "+section+".toolset"); err != nil {
			return nil, err
		}
	}
	return settings, nil
}

func normalizeLoadToolToolset(raw json.RawMessage, field string) ([]string, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, configError("%s must be an array of toolset IDs", field)
	}
	ids := make([]string, 0, len(items))
	for index, item := range items {
		var id string
		if err := json.Unmarshal(item, &id); err != nil || strings.TrimSpace(id) == "" {
			return nil, configError("%s[%d] must be a non-empty string", field, index)
		}
		if containsString(ids, id) {
			return nil, configError("%s[%d] repeats %q", field, index, id)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func loadToolToolsetIDs(raw json.RawMessage, toolsetPath string) ([]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, nil
	}
	toolsetRaw, hasToolset := fields["toolset"]
	if !hasToolset {
		return nil, nil
	}
	return normalizeLoadToolToolset(toolsetRaw, toolsetPath+": tools.native.load_tool.toolset")
}
