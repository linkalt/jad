package app

import (
	"log/slog"
	"maps"

	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

type resolverOptions struct {
	logger *slog.Logger
	// leafBudget is the budget of leaf tool calls the resolver shares with its runs. Nil
	// means the process default, which NewResolver creates.
	leafBudget *tools.LeafBudget
	// workspaces are the workspaces of the workspace layout, served or skipped, for
	// /api/workspaces; nil outside it.
	workspaces []sessionfs.Workspace
	// serverBudget and serverBudgetPath are server.budget and its ledger file; the budget
	// is off when it sets no cap.
	serverBudget     sessionfs.ServerBudgetSettings
	serverBudgetPath string
	// reload are the options to load the workspace layout again (WithReloadOptions); nil
	// keeps the roots fixed.
	reload *sessionfs.LoadOptions
}

// ResolverOption customizes NewResolver.
type ResolverOption func(*resolverOptions)

// withLeafBudget sets the budget of leaf tool calls. Only the process default and tests
// that bound the leaf calls to one token use it, so it stays unexported.
func withLeafBudget(budget *tools.LeafBudget) ResolverOption {
	return func(options *resolverOptions) { options.leafBudget = budget }
}

// WithLogger sets the logger for the resolver and the stores and adapters it
// builds. A nil logger, like no option, discards their records.
func WithLogger(logger *slog.Logger) ResolverOption {
	return func(options *resolverOptions) { options.logger = logging.Or(logger) }
}

// WithWorkspaces sets the workspaces /api/workspaces lists (sessionfs.Config.Workspaces).
func WithWorkspaces(workspaces []sessionfs.Workspace) ResolverOption {
	return func(options *resolverOptions) {
		options.workspaces = append([]sessionfs.Workspace(nil), workspaces...)
	}
}

// WithServerBudget sets the server-wide budget (server.budget) and the file of its ledger
// (ServerBudgetPath); every run of the resolver counts into it after its session's budget.
// Settings that set no cap, or an empty path, leave it off.
func WithServerBudget(settings sessionfs.ServerBudgetSettings, ledgerPath string) ResolverOption {
	return func(options *resolverOptions) {
		options.serverBudget, options.serverBudgetPath = settings, ledgerPath
	}
}

// WithReloadOptions lets the resolver load the workspace layout again with options (the ones
// LoadConfig used, Config.LoadOptions): ReloadWorkspaces, RegisterWorkspace and the automatic
// reload when global.json, a workspace.json or a folder a tool_definition_paths glob reads
// changes. Nil, like no option, keeps the roots NewResolver got.
func WithReloadOptions(options *sessionfs.LoadOptions) ResolverOption {
	return func(resolverOptions *resolverOptions) {
		if options == nil {
			resolverOptions.reload = nil
			return
		}
		copied := *options
		copied.Environment = maps.Clone(options.Environment)
		resolverOptions.reload = &copied
	}
}
