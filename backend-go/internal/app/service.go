package app

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"jad/backend-go/internal/contentlibrary"
	"jad/backend-go/internal/headless"
	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/triggers"
)

// Service owns the HTTP adapter and filesystem resolver for one server
// instance.
type Service struct {
	Handler http.Handler
	// Remote serves /api/remote/v1; nil unless server.remote_api is enabled. It answers on the
	// unix socket when listen_unix is set, else on the main listener, which is plain http.
	Remote http.Handler
	remote *remoteapi.Server
	api    *httpapi.Handler
	// triggers runs server.triggers; nil when they are off.
	triggers *triggers.Manager
	resolver *Resolver

	// stopRecovery cancels the start-time storage recovery; recovering closes when
	// that scan has ended. Both are nil when the scan was not started.
	stopRecovery context.CancelFunc
	recovering   chan struct{}
	closeOnce    sync.Once
}

// NewService wires validated runtime configuration into the injectable HTTP
// handler and filesystem-backed session resolver.
func NewService(config Config) (*Service, error) {
	return newServiceWithBudget(config, tools.NewLeafBudget(config.MaxLeafCalls))
}

// newServiceWithBudget is NewService with the budget of leaf tool calls the service's
// runs share. Production passes the one process budget; a test passes a smaller one.
func newServiceWithBudget(config Config, budget *tools.LeafBudget) (*Service, error) {
	resolver, err := NewResolver(config.Roots, config.Environment, CatalogConfig{
		SnapshotTurns:      config.HTTP.SnapshotTurns,
		MaxPageTurns:       config.HTTP.MaxPageTurns,
		MaxInlinePartBytes: config.HTTP.MaxInlinePartBytes,
		StoreIdle:          config.SessionStoreIdle,
	}, WithLogger(config.HTTP.Logger), withLeafBudget(budget), WithWorkspaces(config.Workspaces), WithServerBudget(config.ServerBudget, config.ServerBudgetPath), WithReloadOptions(config.LoadOptions))
	if err != nil {
		return nil, err
	}
	libraryOptions := config.RootLibraryOptions
	if config.LoadOptions != nil {
		// The libraries of the workspaces as the resolver serves them now (it loads the layout
		// again when it changes).
		libraryOptions.WorkspaceLibraries = resolver.WorkspaceLibraries
	}
	api, err := httpapi.NewHandlerWithRootLibrary(config.HTTP, resolver, contentlibrary.New(libraryOptions))
	if err != nil {
		resolver.Close()
		return nil, err
	}
	resolver.SetProfileRuns(api.ProfileRuns())
	resolver.SetRunActive(api.RunActive)
	resolver.SetRunStatus(api.RunStatus)
	resolver.SetHasActiveRuns(api.HasActiveRuns)
	service := &Service{Handler: api, api: api, resolver: resolver}
	if config.RemoteAPI.Enabled {
		// The token table names a workspace in every row, and the server limits each request to
		// its row's workspace (docs/design_workspace_layout.md §30.5): the ones served now when
		// the resolver can load the layout again, else the ones it started with.
		workspaces := make([]string, 0, len(config.Roots))
		for _, root := range config.Roots {
			workspaces = append(workspaces, root.ID)
		}
		var workspaceIDs func() []string
		if config.LoadOptions != nil {
			workspaceIDs = resolver.WorkspaceIDs
		}
		table, err := remoteapi.NewTokenTable(config.RemoteAPI.TokensFile, config.HTTP.Logger, nil)
		if err != nil {
			service.Close()
			return nil, fmt.Errorf("server.remote_api: %w", err)
		}
		server, err := remoteapi.NewServer(remoteapi.Options{
			Tokens:          table,
			Backend:         resolver.RemoteBackend(time.Duration(config.RemoteAPI.RunTimeoutMs) * time.Millisecond),
			Logger:          config.HTTP.Logger,
			MaxHops:         config.RemoteAPI.MaxHops,
			MaxRuns:         config.RemoteAPI.MaxRuns,
			MaxRunsPerToken: config.RemoteAPI.MaxRunsPerToken,
			RunRetention:    time.Duration(config.RemoteAPI.RunRetentionMs) * time.Millisecond,
			WaitMax:         time.Duration(config.RemoteAPI.WaitMaxMs) * time.Millisecond,
			BodyMaxBytes:    config.RemoteAPI.BodyMaxBytes,
			ResultMaxBytes:  int(config.RemoteAPI.ResultMaxBytes),
			Workspaces:      workspaces,
			WorkspaceIDs:    workspaceIDs,
		})
		if err != nil {
			service.Close()
			return nil, err
		}
		service.remote, service.Remote = server, server
	}
	if config.Triggers.Enabled {
		// The trigger runs go to the API handler itself with the server's token, as "jad run"
		// does in its own process; the webhook route sits in front of it.
		manager, err := triggers.New(triggers.Options{
			Settings: config.Triggers, Environment: config.Environment, Runner: headless.NewRunner(api, config.HTTP.APIToken),
			APIToken: config.HTTP.APIToken, Logger: config.HTTP.Logger,
		})
		if err != nil {
			service.Close()
			return nil, err
		}
		service.triggers = manager
		service.Handler = manager.Wrap(api)
		manager.Start()
	}
	// The scan starts after SetProfileRuns above: the queued profile_message calls it sends again
	// start their runs through the API's registry.
	options := StorageRecoveryOptions{SubagentRuns: config.RecoverSubagentRunsAtStart, QueuedProfileMessages: config.RecoverQueuedProfileMessagesAtStart}
	if options.SubagentRuns || options.QueuedProfileMessages {
		service.startStorageRecovery(options)
	}
	return service, nil
}

// startStorageRecovery recovers the storages options names, for every session, in the
// background, so listening is not delayed by it.
func (s *Service) startStorageRecovery(options StorageRecoveryOptions) {
	ctx, cancel := context.WithCancel(context.Background())
	if options.QueuedProfileMessages {
		// Before the scan's goroutine runs: a message queued from here on is this server's own.
		s.resolver.profileQueues.trackWritten(true)
	}
	s.stopRecovery = cancel
	s.recovering = make(chan struct{})
	go func() {
		defer close(s.recovering)
		began := time.Now()
		report, err := s.resolver.RecoverStorages(ctx, options)
		logger := s.resolver.logger
		switch {
		case err != nil && ctx.Err() != nil:
			logger.Info("storage recovery at start was cancelled")
		case err != nil:
			logger.Warn("storage recovery at start failed", "error", err)
		default:
			logger.Info("storage recovery at start finished",
				"subagent_runs", options.SubagentRuns, "queued_profile_messages", options.QueuedProfileMessages,
				"sessions", report.Sessions, "run_storages", report.RunStorages,
				"queued_redispatched", report.QueuedRedispatched, "queued_kept", report.QueuedKept, "queued_dropped", report.QueuedDropped,
				"unreadable", report.Unreadable, "took", time.Since(began).String())
		}
	}()
}

// Close cancels active runs before preventing additional filesystem resolutions.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		// The scan ends first: it builds managers the resolver's Close would stop.
		if s.stopRecovery != nil {
			s.stopRecovery()
			<-s.recovering
		}
	})
	// From here every queued profile_message that ends was stopped by this close, whoever saw it
	// first (a caller's run the API stops, a handle, the resolver): each keeps its durable record
	// for the next start (CORE-11).
	if s.resolver != nil {
		s.resolver.profileQueues.BeginShutdown()
	}
	// Trigger runs are stopped through the API, so they end before it closes.
	if s.triggers != nil {
		s.triggers.Close()
	}
	if s.remote != nil {
		s.remote.Close()
	}
	if s.api != nil {
		s.api.Close()
	}
	if s.resolver != nil {
		s.resolver.Close()
	}
}
