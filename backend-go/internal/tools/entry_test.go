package tools

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// A lazy-list entry counts as allowed, and load_tool too while the profile has lazy tools; deny wins
// over both, and a profile without lazy tools still needs load_tool in its allow list.
func TestProfileShowsCountsLazyEntriesAsAllowed(t *testing.T) {
	read := Definition{ID: "native.read", Source: "native", Name: "read"}
	webSearch := Definition{ID: "extension.web_search", Source: "extension", Name: "web_search"}
	bash := Definition{ID: "native.bash", Source: "native", Name: "bash"}
	loadTool := Definition{ID: "native.load_tool", Source: "native", Name: "load_tool"}
	lookup := Definition{ID: "mcp:docs:lookup", Source: "mcp", Name: "mcp__docs__lookup"}
	other := Definition{ID: "mcp:other:lookup", Source: "mcp", Name: "mcp__other__lookup"}
	extensionLoadTool := Definition{ID: "extension.load_tool", Source: "extension", Name: "load_tool"}

	type profileAndLazy struct {
		settings sessionfs.ProfileToolSettings
		lazy     []string
	}
	lazy := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"bash"}}, []string{"web_search", "mcp:docs:*"}}
	noLazy := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"bash"}}, nil}
	emptyAllow := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{}}, []string{"web_search"}}
	nativeLazy := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"bash"}}, []string{"read"}}
	search := Definition{ID: "mcp:docs:search", Source: "mcp", Name: "mcp__docs__search"}
	narrowed := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:docs:search"}}, []string{"mcp:docs:*"}}
	wholeServer := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:docs:*"}}, []string{"mcp:docs:*"}}
	prefixServer := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:docsx:search"}}, []string{"mcp:docs:*"}}
	exactLazy := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:docs:search"}}, []string{"mcp:docs:*", "mcp:docs:lookup"}}
	denied := profileAndLazy{sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"bash"}, Deny: []string{"web_search", "load_tool"}}, []string{"web_search"}}
	for _, tc := range []struct {
		name       string
		cfg        profileAndLazy
		definition Definition
		want       bool
	}{
		{"allowed", lazy, bash, true},
		{"lazy extension tool, not in allow", lazy, webSearch, true},
		// A native tool is never lazy: a lazy entry that names one allows nothing, and the loader refuses it.
		{"lazy entry naming a native tool does not allow it", nativeLazy, read, false},
		{"lazy entry naming a native tool, load_tool", nativeLazy, loadTool, true},
		{"lazy wildcard", lazy, lookup, true},
		{"other server", lazy, other, false},
		{"load_tool with lazy tools", lazy, loadTool, true},
		{"load_tool without lazy tools", noLazy, loadTool, false},
		{"read without lazy tools", noLazy, read, false},
		{"empty allow, lazy", emptyAllow, webSearch, true},
		{"empty allow, not lazy", emptyAllow, bash, false},
		{"empty allow, load_tool", emptyAllow, loadTool, true},
		{"lazy but denied", denied, webSearch, false},
		{"load_tool denied", denied, loadTool, false},
		{"not native load_tool", lazy, extensionLoadTool, false},
		// A lazy wildcard does not widen an allow list that names some of the server's tools.
		{"lazy wildcard, allow names another tool of the server", narrowed, lookup, false},
		{"lazy wildcard, allow names this tool", narrowed, search, true},
		{"lazy wildcard, allow names the whole server", wholeServer, lookup, true},
		{"lazy wildcard, allow names a server with a longer name", prefixServer, lookup, true},
		{"exact lazy entry beside a narrower allow", exactLazy, lookup, true},
	} {
		if got := ProfileShows(tc.cfg.settings, tc.cfg.lazy, tc.definition); got != tc.want {
			t.Errorf("%s: ProfileShows = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A lazy entry names only a tool that can be lazy: an MCP or extension tool, never a native one.
func TestLazyEntryMatchesNeverNamesANativeTool(t *testing.T) {
	native := Definition{ID: "native.read_image", Source: "native", Name: "read_image"}
	extension := Definition{ID: "extension.web_search", Source: "extension", Name: "web_search"}
	mcp := Definition{ID: "mcp:docs:search", Source: "mcp", Name: "search"}
	for _, tc := range []struct {
		entry      string
		definition Definition
		want       bool
	}{
		{"read_image", native, false},
		{"web_search", extension, true},
		{"web_search", mcp, false},
		{"mcp:docs:search", mcp, true},
		{"mcp:docs:*", mcp, true},
		{"mcp:docs:*", native, false},
	} {
		if got := LazyEntryMatches(tc.entry, tc.definition); got != tc.want {
			t.Errorf("LazyEntryMatches(%q, %s) = %v, want %v", tc.entry, tc.definition.ID, got, tc.want)
		}
	}
	// allow and deny still name native tools.
	if !EntryMatches("read_image", native) || CanBeLazy(native) || !CanBeLazy(extension) || !CanBeLazy(mcp) {
		t.Error("EntryMatches must still match a native tool, and only MCP and extension tools can be lazy")
	}
}

// "profile", the name of the native tool that was split, covers the two extension tools it now
// stands for (sessionfs.SplitToolNames) and nothing else: no other extension tool (not the retired
// profile_edit either), no native or MCP tool, and each new name covers only itself. The loader
// keeps "profile" only in deny lists, so ProfileShows and WithoutDenied hide both with it and keep
// every other tool.
func TestTheSplitProfileNameCoversTheTwoProfileTools(t *testing.T) {
	split := []Definition{
		{ID: "extension.profile_info", Source: "extension", Name: "profile_info"},
		{ID: "extension.profile_action", Source: "extension", Name: "profile_action"},
	}
	others := []Definition{
		{ID: "extension.profile_list", Source: "extension", Name: "profile_list"},
		{ID: "native.profile_message", Source: "native", Name: "profile_message"},
		{ID: "native.profile_info", Source: "native", Name: "profile_info"},
		{ID: "mcp:docs:profile_info", Source: "mcp", Name: "profile_info"},
		{ID: "extension.profile_edit", Source: "extension", Name: "profile_edit"},
	}
	for _, definition := range split {
		if !EntryMatches("profile", definition) {
			t.Errorf("profile does not cover %s", definition.ID)
		}
		for _, other := range split {
			if got := EntryMatches(definition.Name, other); got != (other.Name == definition.Name) {
				t.Errorf("EntryMatches(%s, %s) = %v", definition.Name, other.ID, got)
			}
		}
	}
	for _, definition := range others {
		if EntryMatches("profile", definition) {
			t.Errorf("profile covers %s", definition.ID)
		}
	}
	if !EntryMatches("profile_info", others[2]) {
		t.Error("a native tool named profile_info is no longer matched by its own name")
	}
	if !LazyEntryMatches("profile", split[0]) {
		t.Error("LazyEntryMatches is EntryMatches for an extension tool")
	}
	deny := sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"profile"}}
	for _, definition := range split {
		if ProfileShows(deny, nil, definition) {
			t.Errorf("deny profile shows %s", definition.ID)
		}
	}
	for _, definition := range others {
		if !ProfileShows(deny, nil, definition) {
			t.Errorf("deny profile hides %s", definition.ID)
		}
	}
	var list []Tool
	for _, definition := range append(append([]Definition(nil), split...), others[:2]...) {
		tool := testTool(t)
		tool.Definition = definition
		list = append(list, tool)
	}
	catalog, err := NewCatalog(list)
	if err != nil {
		t.Fatal(err)
	}
	narrowed, err := catalog.WithoutDenied([]string{"profile"})
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, definition := range narrowed.Definitions() {
		kept = append(kept, definition.Name)
	}
	if strings.Join(kept, ",") != "profile_list,profile_message" {
		t.Fatalf("deny ceiling profile kept %v, want profile_list and profile_message", kept)
	}
}
