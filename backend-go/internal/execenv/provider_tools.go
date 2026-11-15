package execenv

import (
	"encoding/json"
	"slices"

	"jad/backend-go/internal/tools"
)

// toolsProvider exports the active toolset files, tool definition files, MCP server
// entries, and the round's tools snapshot (design §5.7).
type toolsProvider struct{}

func (toolsProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "tools",
		Variables: []VarSpec{
			{Name: "JAD_TOOLSET_FILES", Kind: VarPathList, ManifestKey: "-", Description: "Toolset files in force in priority order (first wins a clash)."},
			{Name: "JAD_TOOLS_FILE", Kind: VarSnapshot, ManifestKey: "snapshot", Description: "Snapshot of the exact tool definitions sent to the model this round, with kind, source, and lazy metadata."},
			{Name: "JAD_TOOL_DEFINITION_FILES", Kind: VarPathList, ManifestKey: "definition_files", Description: "Tool definition files, global then workspace."},
		},
	}
}

type toolsetManifestEntry struct {
	ID   string     `json:"id,omitempty"`
	File *PathEntry `json:"file,omitempty"`
}

type mcpServerManifestEntry struct {
	ID   string     `json:"id,omitempty"`
	File *PathEntry `json:"file,omitempty"`
}

type toolSnapshotEntry struct {
	ID          string          `json:"id,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Kind        string          `json:"kind,omitempty"`
	Source      string          `json:"source,omitempty"`
	Server      string          `json:"server,omitempty"`
	Lazy        bool            `json:"lazy,omitempty"`
	Definition  json.RawMessage `json:"definition,omitempty"`
}

func (toolsProvider) Build(src Source, out *Builder) error {
	var mcpConfigByID map[string]string
	var answeringModelFile string

	if src.Run != nil {
		if len(src.Run.Toolsets) > 0 {
			paths := make([]string, 0, len(src.Run.Toolsets))
			entries := make([]toolsetManifestEntry, 0, len(src.Run.Toolsets))
			for _, ref := range src.Run.Toolsets {
				if ref.File != "" {
					paths = append(paths, ref.File)
				}
				entry := toolsetManifestEntry{ID: ref.ID}
				if pathEntry, ok := out.InspectPath(ref.File); ok {
					entry.File = &pathEntry
				}
				if entry.ID != "" || entry.File != nil {
					entries = append(entries, entry)
				}
			}
			out.PathList("JAD_TOOLSET_FILES", paths)
			if len(entries) > 0 {
				out.Manifest("toolsets", entries)
			}
		}

		var defPaths []string
		if src.Run.Layout != nil && len(src.Run.Layout.ToolDefinitionPaths) > 0 {
			defPaths = slices.Clone(src.Run.Layout.ToolDefinitionPaths)
		} else if src.Run.Config != nil && len(src.Run.Config.ToolDefinitionPaths) > 0 {
			defPaths = slices.Clone(src.Run.Config.ToolDefinitionPaths)
		}
		if len(defPaths) > 0 {
			out.PathList("JAD_TOOL_DEFINITION_FILES", defPaths)
		}

		if len(src.Run.MCPServers) > 0 {
			mcpConfigByID = make(map[string]string, len(src.Run.MCPServers))
			mcpEntries := make([]mcpServerManifestEntry, 0, len(src.Run.MCPServers))
			for _, srv := range src.Run.MCPServers {
				if srv.ID != "" && srv.ConfigPath != "" {
					mcpConfigByID[srv.ID] = srv.ConfigPath
				}
				entry := mcpServerManifestEntry{ID: srv.ID}
				if pathEntry, ok := out.InspectPath(srv.ConfigPath); ok {
					entry.File = &pathEntry
				}
				if entry.ID != "" || entry.File != nil {
					mcpEntries = append(mcpEntries, entry)
				}
			}
			if len(mcpEntries) > 0 {
				out.Manifest("mcp_servers", mcpEntries)
			}
		}

		answeringModelFile = src.Run.Model.File
	}

	if src.Round == nil {
		return nil
	}
	if src.Round.Answer != nil {
		answeringModelFile = src.Round.Answer.File
	}

	roundTools := cloneRawSlice(src.Round.Tools)
	hostedTools := cloneRawSlice(src.Round.HostedTools)
	routesFn := src.Round.ToolRoutes

	out.Snapshot("JAD_TOOLS_FILE", "tools.json", func() ([]byte, error) {
		var routes []tools.RouteDefinition
		if routesFn != nil {
			routes = routesFn()
		}
		routeByName := make(map[string]tools.RouteDefinition, len(routes))
		for _, r := range routes {
			if _, exists := routeByName[r.Name]; !exists || !r.Lazy {
				routeByName[r.Name] = r
			}
		}

		entries := make([]toolSnapshotEntry, 0, len(roundTools)+len(hostedTools)+len(routes))
		for _, raw := range roundTools {
			var payload struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
				InputSchema json.RawMessage `json:"inputSchema"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			schema := payload.Parameters
			if len(schema) == 0 {
				schema = payload.InputSchema
			}
			entry := toolSnapshotEntry{
				Name:        payload.Name,
				Description: payload.Description,
				InputSchema: cloneRawMessage(schema),
			}
			if r, ok := routeByName[payload.Name]; ok {
				kind, source := classifyToolRoute(r, mcpConfigByID)
				entry.ID = r.ID
				entry.Kind = kind
				entry.Source = source
				entry.Server = r.Server
			}
			entries = append(entries, entry)
		}

		for _, raw := range hostedTools {
			var meta struct {
				Name string `json:"name"`
				Type string `json:"type"`
			}
			_ = json.Unmarshal(raw, &meta)
			name := meta.Name
			if name == "" {
				name = meta.Type
			}
			entries = append(entries, toolSnapshotEntry{
				Name:       name,
				Kind:       "hosted",
				Source:     answeringModelFile,
				Definition: cloneRawMessage(raw),
			})
		}

		for _, r := range routes {
			if !r.Lazy {
				continue
			}
			kind, source := classifyToolRoute(r, mcpConfigByID)
			entries = append(entries, toolSnapshotEntry{
				ID:          r.ID,
				Name:        r.Name,
				Description: r.Description,
				InputSchema: cloneRawMessage(r.InputSchema),
				Kind:        kind,
				Source:      source,
				Server:      r.Server,
				Lazy:        true,
			})
		}

		raw, err := json.Marshal(struct {
			Tools []toolSnapshotEntry `json:"tools"`
		}{Tools: entries})
		if err != nil {
			return nil, err
		}
		return src.Redactor().ScrubJSONSecrets(raw)
	})
	return nil
}

func classifyToolRoute(r tools.RouteDefinition, mcpConfigByID map[string]string) (kind, source string) {
	switch {
	case r.Source == "mcp":
		return "mcp", mcpConfigByID[r.Server]
	case r.File != "":
		return "definition", r.File
	case r.Source == "native", r.Source == "extension":
		return "native", "builtin"
	default:
		return r.Source, ""
	}
}
