package tools

import (
	"slices"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

const mcpEntryPrefix = "mcp:"

// EntryMatches reports whether one entry of a profile's tools.allow or tools.deny
// covers the definition. An entry is a native tool name ("read"), one MCP tool
// ("mcp:<server>:<tool>") or every tool of one MCP server ("mcp:<server>:*"). Server
// "docs" does not cover "docsx". The name of a native tool that was split into extension tools
// ("profile") covers each of them (sessionfs.SplitToolNames): the loader keeps such a name only in
// deny lists and refuses it in every list that grants.
func EntryMatches(entry string, definition Definition) bool {
	if !strings.HasPrefix(entry, mcpEntryPrefix) {
		switch definition.Source {
		case "native":
			return definition.Name == entry
		case "extension":
			return definition.Name == entry || slices.Contains(sessionfs.SplitToolNames(entry), definition.Name)
		}
		return false
	}
	if definition.Source != "mcp" {
		return false
	}
	if prefix, found := strings.CutSuffix(entry, ":*"); found {
		return strings.HasPrefix(definition.ID, prefix+":")
	}
	return definition.ID == entry
}

// CanBeLazy reports whether a tool may be lazy: only an MCP tool or an extension tool. A native
// tool is always in the model's tools array, so load_tool never lists, describes or runs one.
func CanBeLazy(definition Definition) bool {
	return definition.Source == "mcp" || definition.Source == "extension"
}

// LazyEntryMatches reports whether one entry of load_tool's lazy list (tools.native.load_tool.lazy) names the definition: it
// is EntryMatches, and only for a tool that can be lazy (CanBeLazy). A native tool is never named
// by a lazy entry, whatever the entry says.
func LazyEntryMatches(entry string, definition Definition) bool {
	return CanBeLazy(definition) && EntryMatches(entry, definition)
}

// AnyEntryMatches reports whether at least one entry covers the definition.
func AnyEntryMatches(entries []string, definition Definition) bool {
	for _, entry := range entries {
		if EntryMatches(entry, definition) {
			return true
		}
	}
	return false
}

// ProfileShows reports whether the profile's model sees the tool: no deny entry may
// cover it, and an allow list (when the block has one) must cover it. An entry of
// load_tool's lazy list counts as allowed (see lazyAllows), so a lazy tool need not be repeated in
// allow; while load_tool has lazy tools, load_tool counts as allowed too, since it is
// their only way to load. Deny still wins over both. Every surface that hides or
// exposes a tool by profile calls it, so they agree.
func ProfileShows(settings sessionfs.ProfileToolSettings, lazy []string, definition Definition) bool {
	if AnyEntryMatches(settings.Deny, definition) {
		return false
	}
	if !settings.HasAllow || AnyEntryMatches(settings.Allow, definition) || lazyAllows(settings, lazy, definition) {
		return true
	}
	return len(lazy) > 0 && definition.Source == "native" && definition.Name == sessionfs.LoadToolName
}

// lazyAllows reports whether a lazy-list entry allows the definition. An entry that
// names one tool does. A whole-server entry ("mcp:<server>:*") does only while allow
// names nothing of that server: when allow lists some of the server's tools, allow
// decides which of them are shown and the wildcard only makes those lazy, so a lazy
// wildcard never widens an allow list (a profile written before lazy entries counted as
// allowed shows the same tools).
func lazyAllows(settings sessionfs.ProfileToolSettings, lazy []string, definition Definition) bool {
	for _, entry := range lazy {
		if !LazyEntryMatches(entry, definition) {
			continue
		}
		server, wildcard := strings.CutSuffix(entry, ":*")
		if !wildcard || !strings.HasPrefix(entry, mcpEntryPrefix) || !allowNamesServer(settings.Allow, server) {
			return true
		}
	}
	return false
}

// allowNamesServer reports whether an allow entry names a tool of the MCP server whose
// entry prefix is server ("mcp:<server>"), or the whole server.
func allowNamesServer(allow []string, server string) bool {
	for _, entry := range allow {
		if strings.HasPrefix(entry, server+":") {
			return true
		}
	}
	return false
}
