package native

import (
	"fmt"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// ownedLoadTool is the load_tool of an agent toolset that owns its lazy tools: a toolset whose
// tools.native.load_tool lists toolsets (OwnedLazyEntries). Its lazy entries, loader settings,
// manifest and hooks are the toolset's, not the owning profile's: the owner's lazy set gates none of
// the toolset's tools and the owner's load_tool reaches none of its agents. Each agent of the
// toolset gets a load_tool of its own, built from this and the agent's own view
// (subagentTool.bindOwnedLoadTool), so two agents of one toolset with different filters never share
// one. It is built once per catalog build and never changed.
type ownedLoadTool struct {
	entries      []string
	summaryBytes int
	loadMax      int
	// definition is the toolset's load_tool manifest, as the owner's is built (requireNativeDefinition).
	definition tools.Definition
	// hooks and apiKeyEnv hook each agent's load_tool, as the toolset's other tools are hooked.
	hooks     sessionfs.HooksSettings
	apiKeyEnv string
}

// OwnedLazyEntries is the lazy entries of a derived agent toolset config that owns its lazy tools,
// and owned is true for it: its load_tool lists toolsets (an explicit, nonempty list). Any other
// config owns none (owned is false); its MCP tools are gated with the owner's lazy set as before.
func OwnedLazyEntries(config sessionfs.SessionConfig) (entries []string, owned bool) {
	if config.NativeLoadTool == nil || len(config.NativeLoadTool.Toolset) == 0 {
		return nil, false
	}
	return append([]string(nil), config.LazyTools()...), true
}

// newOwnedLoadTool is the owned load_tool of a derived toolset config, or nil when the config owns
// no lazy tools. definitions are the toolset's loaded manifests (buildNativeTools).
func newOwnedLoadTool(config sessionfs.SessionConfig, definitions map[string]tools.Definition) (*ownedLoadTool, error) {
	entries, owned := OwnedLazyEntries(config)
	if !owned {
		return nil, nil
	}
	definition, err := requireNativeDefinition(config, definitions, "load_tool", loadToolID, loadToolInputSchema)
	if err != nil {
		return nil, err
	}
	if definition, err = applyToolDescriptionParams(config, definition); err != nil {
		return nil, err
	}
	return &ownedLoadTool{
		entries:      entries,
		summaryBytes: int(config.NativeLoadTool.SummaryBytes),
		loadMax:      int(config.NativeLoadTool.LoadMax),
		definition:   definition,
		hooks:        config.Hooks,
		apiKeyEnv:    config.Model.APIKeyEnv,
	}, nil
}

// ownedLazySet is a set that gates the tools of a toolset that owns its lazy tools: its own entries,
// bound to list, which is the toolset's own tools. It is local to the caller, which only gates with it.
func ownedLazySet(entries []string, list []tools.Tool) *tools.LazySet {
	set := tools.NewLazySet(entries, 0, nil)
	set.Bind(list)
	return set
}

// names reports whether one of the toolset's lazy entries names the tool and the tool can be lazy.
func (o *ownedLoadTool) names(definition tools.Definition) bool {
	if !tools.CanBeLazy(definition) {
		return false
	}
	for _, entry := range o.entries {
		if tools.LazyEntryMatches(entry, definition) {
			return true
		}
	}
	return false
}

// unreachable reports whether the tool is one of the toolset's lazy tools and filter denies load_tool,
// the only way to run it: the agent then does not get it at all, so it is neither callable through
// another route nor counted as a tool the agent can use.
func (o *ownedLoadTool) unreachable(filter sessionfs.ProfileToolSettings, definition tools.Definition) bool {
	return tools.AnyEntryMatches(filter.Deny, o.definition) && o.names(definition)
}

// narrow gives a new agent of the toolset its owned load_tool config and drops its lazy native tools
// when its filter denies load_tool. An allow list that then leaves the agent nothing is the load
// error newSubagentAgent gives for an allow list that names nothing usable.
func (o *ownedLoadTool) narrow(agent subagentAgent, nesting bool) (subagentAgent, error) {
	agent.owned = o
	kept := make([]tools.Tool, 0, len(agent.nativeTools))
	for _, tool := range agent.nativeTools {
		if !o.unreachable(agent.filter, tool.Definition) {
			kept = append(kept, tool)
		}
	}
	if len(kept) == len(agent.nativeTools) {
		return agent, nil
	}
	agent.nativeTools = kept
	selfShown := nesting && tools.ProfileShows(agent.filter, nil, tools.Definition{ID: subagentToolID, Source: "native", Name: "subagent"})
	if agent.filter.HasAllow && len(kept) == 0 && !agent.needsMCP && !selfShown {
		return subagentAgent{}, fmt.Errorf("tools.native.subagent.agents.%s has no tool to use: its tools list names only lazy tools of its toolset, which run only through %s, and %s is denied", agent.config.Name, sessionfs.LoadToolName, sessionfs.LoadToolName)
	}
	return agent, nil
}

// withoutDenied is a child's catalog under deny, the ceiling of the runs above it (startRunFrom):
// Catalog.WithoutDenied, and for an agent whose toolset owns its lazy tools, when deny covers
// load_tool, the toolset's lazy tools too. load_tool is their only way to run, so a deny of it takes
// them as narrow does for the agent's own deny: no direct call, no load_tool and, because the
// child's RunTools is this catalog, no script reaches them. o may be nil (no owned lazy tools).
func (o *ownedLoadTool) withoutDenied(catalog *tools.Catalog, deny []string) (*tools.Catalog, error) {
	if o == nil || !tools.AnyEntryMatches(deny, o.definition) {
		return catalog.WithoutDenied(deny)
	}
	narrowed, _, err := catalog.Filter(func(definition tools.Definition) bool {
		return !tools.AnyEntryMatches(deny, definition) && !o.names(definition)
	})
	return narrowed, err
}

// bindOwnedLoadTool gives an agent whose toolset owns its lazy tools its own load_tool: a lazy set of
// the toolset's entries bound to the agent's own tools (native, then MCP; both are already narrowed
// by the agent's filter and gated, so the set lists, describes and runs only what the agent may use)
// and hooked with the toolset's hooks. The agent gets it when it has a lazy tool to load or when its
// allow list names load_tool; never when its filter denies load_tool (its lazy tools were dropped
// then). An unrestricted agent with no lazy tool gets no empty loader. An agent of any other toolset
// keeps the owner's load_tool (childCatalogSections). The caller holds s.mu and builds the agent's
// catalogs after it, so a catalog never holds a loader of other tools.
func (s *subagentTool) bindOwnedLoadTool(agent *subagentAgent) error {
	agent.loadTool = nil
	owned := agent.owned
	if owned == nil {
		return nil
	}
	set := tools.NewLazySet(owned.entries, owned.summaryBytes, nil)
	set.Bind(agent.nativeTools)
	set.Bind(agent.mcpTools)
	for _, entry := range set.Entries() {
		// Each lazy tool must be the gated copy: an ungated one would be in the tools array and
		// directly callable.
		if !entry.Tool.Lazy {
			return fmt.Errorf("tools.native.subagent.agents.%s: the lazy tool %s of toolset %s is not gated", agent.config.Name, entry.Tool.Definition.ID, agent.config.ToolsetKey())
		}
	}
	if tools.AnyEntryMatches(agent.filter.Deny, owned.definition) {
		return nil
	}
	if len(set.Entries()) == 0 && !(agent.filter.HasAllow && tools.AnyEntryMatches(agent.filter.Allow, owned.definition)) {
		return nil
	}
	tool, err := NewLoadToolTool(set, owned.loadMax)
	if err != nil {
		return err
	}
	tool.Definition = owned.definition
	tool = WithToolEventHooks(tool, owned.hooks, owned.apiKeyEnv)
	agent.loadTool = &tool
	return nil
}
