package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"jad/backend-go/internal/tools"
)

// errNoSubagentTool means the profile's settings carry no tools.native.subagent section.
var errNoSubagentTool = errors.New("that profile has no subagent tool")

// listProfileSubagents runs the list call (no arguments) of a profile's own subagent tool and
// returns the text it renders, so the list shows the profile's agents, their [can change files]
// markers and its deny_agents as that profile's settings give them. No model is loaded. The
// meta tells whether the call succeeded; the text is the tool's answer either way.
func (r *Resolver) listProfileSubagents(ctx context.Context, bound boundRunner) (string, *tools.ToolMeta, error) {
	config := bound.config
	if config.NativeSubagent == nil {
		return "", nil, errNoSubagentTool
	}
	catalog, _, _, err := r.buildRegisteredCatalog(ctx, config, nil)
	if err != nil {
		return "", nil, err
	}
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "list_subagents", "name": "subagent", "arguments": "{}"})
	execution := tools.ExecutionContext{
		WorkspaceRoot:   config.WorkingDir,
		SessionDir:      config.StateDir,
		WorkspaceDir:    config.WorkspaceDir,
		ProfileStateDir: config.ProfileStateDir,
		SessionKey:      sessionKey(bound.reference, config.Profile),
		Environment:     runEnvironment(config),
		Run:             buildProfileRunInfo(config, bound.layout, bound.requestedModel),
	}
	output, meta, err := catalog.ExecuteFunctionCallWithMeta(ctx, call, execution)
	if err != nil {
		return "", nil, err
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(output, &item); err != nil {
		return "", nil, fmt.Errorf("subagent list output: %w", err)
	}
	return item.Output, meta, nil
}
