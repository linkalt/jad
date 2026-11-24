package native

import (
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// CatalogDeps carries the resolver-owned resources a native catalog is built with. Every
// field is optional, and the zero value builds a self-contained catalog: absent resources
// are private to it, which suits tests.
type CatalogDeps struct {
	// Locks shares mutation locks across catalogs owned by one Resolver, so write and edit
	// calls serialize even when sessions are resolved independently. Nil makes private locks.
	Locks *PathLocks
	// TaskStore and RecordsStore are the stateful stores shared by catalogs created for the
	// same configured storage directory.
	TaskStore    *TaskStore
	RecordsStore *RecordsStore
	// Launcher runs the children of the subagent tool. A nil launcher still lists the tool,
	// and a call to it answers that sub-agent runs are unavailable; listing needs no launcher.
	Launcher SubagentLauncher
	// MCP is the handle through which the subagent tool binds MCP tools. Nil makes a handle
	// that only carries the owner's hooks.
	MCP             *SubagentMCP
	SubagentManager *SubagentManager
	// SubagentProfiles lists and runs the agents of another local profile for the subagent tool's
	// profile argument. Nil answers a call that names another local profile as unavailable.
	SubagentProfiles SubagentProfiles
	// Toolsets gives the stores of the toolsets a sub-agent names. Nil makes each store private.
	Toolsets ToolsetResources
	// Messenger is behind the profile_message tool. Without it the tool is not offered.
	Messenger ProfileMessenger
	// AsyncResources shares one async host per tool storage folder. Without it the async tool
	// opens a host of its own.
	AsyncResources AsyncResources
	// Lazy is the owner's lazy set, which load_tool lists and runs. Nil means no lazy tools.
	Lazy *tools.LazySet
}

// BuildCatalog loads enabled native tools from normalized session settings and
// checks their manifest definitions against the in-code schemas.
func BuildCatalog(config sessionfs.SessionConfig) (*tools.Catalog, error) {
	return BuildCatalogWith(config, CatalogDeps{})
}

// BuildCatalogWith is BuildCatalog with the resources in deps.
func BuildCatalogWith(config sessionfs.SessionConfig, deps CatalogDeps) (*tools.Catalog, error) {
	sections, err := buildCatalogSections(config, deps)
	if err != nil {
		return nil, err
	}
	return sections.Compose()
}

// BuildCatalogSections is BuildCatalogWith for a build that composes the owner's catalog
// itself, after it adds the MCP tools and redescribes the subagent tool (the resolver's assembly):
// the native sections, not yet composed, with no MCP section. They are checked as a catalog here,
// so a native error is reported where BuildCatalogWith reports it.
func BuildCatalogSections(config sessionfs.SessionConfig, deps CatalogDeps) (CatalogSections, error) {
	sections, err := buildCatalogSections(config, deps)
	if err != nil {
		return CatalogSections{}, err
	}
	if _, err := sections.Compose(); err != nil {
		return CatalogSections{}, err
	}
	return sections, nil
}
