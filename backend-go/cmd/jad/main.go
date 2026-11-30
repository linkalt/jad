package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"jad/backend-go/internal/app"
	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/tracing"
)

func main() {
	// Inside a sandbox with network_allow, jad's binary is the network forwarder that
	// starts the child; it reads no configuration.
	if len(os.Args) > 1 && os.Args[1] == native.SandboxNetForwardCommand {
		os.Exit(native.RunSandboxNetForward(os.Args[2:], os.Stderr))
	}
	// On Linux an unsandboxed bash, exec, tool_smith or hook child starts under jad's binary
	// as its subreaper (native's init runs it when the start is marked); it reads no
	// configuration either.
	if len(os.Args) > 1 && os.Args[1] == native.ExecReaperCommand {
		os.Exit(native.RunExecReaper(os.Args[2:], os.Stderr))
	}
	if err := run(); err != nil {
		if errors.Is(err, errCheckFailed) {
			os.Exit(1)
		}
		var exit *exitError
		if errors.As(err, &exit) {
			if exit.err != nil {
				fmt.Fprintf(os.Stderr, "jad: %v\n", exit.err)
			}
			os.Exit(exit.code)
		}
		// A startup or shutdown failure is always reported on stderr, whatever
		// server.log_level says: it explains why the process exited.
		fmt.Fprintf(os.Stderr, "jad: %v\n", err)
		os.Exit(1)
	}
}

// errCheckFailed is returned by "jad check" when it found a problem; the problems are
// already printed, so main exits 1 without adding a message.
var errCheckFailed = errors.New("check failed")

// runCommand runs a subcommand with the process's standard streams and stdout.
func runCommand(args []string, stdout io.Writer) error {
	return dispatchCommand(args, commandStreams{stdin: os.Stdin, stdout: stdout, stderr: os.Stderr})
}

// dispatchCommand runs "jad check", "jad run", "jad eval", "jad mcp", "jad plugin", "jad key",
// "jad transcript" or "jad output".
func dispatchCommand(args []string, streams commandStreams) error {
	switch args[0] {
	case "run":
		return runRunCommand(args[1:], streams)
	case "eval":
		return runEvalCommand(args[1:], streams)
	case "mcp":
		return runMCPCommand(args[1:], streams)
	case "plugin":
		return runPluginCommand(args[1:], streams)
	case "key":
		return runKeyCommand(args[1:], streams)
	case "transcript":
		return runTranscriptCommand(args[1:], streams)
	case "output":
		return runOutputCommand(args[1:], streams)
	case "migrate":
		return fmt.Errorf("jad migrate was removed with workspace layout v1; to migrate a v1 setting, use a jad built from commit %s or earlier (`jad migrate workspace` copies it into a workspace without moving or deleting anything)", sessionfs.LastMigrateCommit)
	case "check":
		if len(args) == 1 {
			return runCheckCommand(streams.stdout)
		}
	}
	return fmt.Errorf("unknown arguments %q; the commands are \"check\", \"run\", \"eval\", \"mcp\", \"plugin\", \"key\", \"transcript\" and \"output\"", args)
}

// runCheckCommand runs "jad check": it reads the global and workspace settings and every catalog and session
// file as the server would, starts nothing but one trial run of each enabled sandbox, needs
// no API token, and fails when a file is invalid or a sandbox does not start. The warnings
// of the settings are printed first and never fail it.
func runCheckCommand(stdout io.Writer) error {
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{})
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	// The notices of the settings load (the server logs them): they do not fail the check.
	for _, warning := range loaded.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", warning)
	}
	valid, err := app.CheckFiles(loaded.Roots, stdout)
	if err != nil {
		return err
	}
	// The listen address of the remote API and the cleartext remote URLs: a refusal fails the
	// check (the server would not start), an allow_insecure_tcp opt-in is only reported.
	if err := app.CheckRemoteListenHost(loaded.Server.Host, loaded.Server.RemoteAPI); err != nil {
		fmt.Fprintf(stdout, "server: %v\n", err)
		valid = false
	}
	// The admin API shares that listener: it has its own opt-in, and the remote one does not cover it.
	if err := app.CheckAdminListenHost(loaded.Server.Host, loaded.Server.AllowInsecureTCP); err != nil {
		fmt.Fprintf(stdout, "server: %v\n", err)
		valid = false
	}
	app.CheckAdminTransportWarnings(loaded.Server, stdout)
	app.CheckRemoteTransportWarnings(loaded.Roots, loaded.Server, stdout)
	app.CheckSelfBindings(loaded.Roots, loaded.Server, stdout)
	if !valid {
		return errCheckFailed
	}
	return nil
}

// notifyShutdown returns a context that is done at the first interrupt or SIGTERM. The
// signal handlers are reset then, so a second signal ends the process at once: the shutdown
// that follows may wait for the async handles up to their longest stop.
func notifyShutdown() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func run() error {
	if len(os.Args) > 1 {
		return runCommand(os.Args[1:], os.Stdout)
	}
	shutdownSignal, stopSignals := notifyShutdown()
	defer stopSignals()

	config, err := app.LoadConfig(sessionfs.LoadOptions{})
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	logger, closeLog, err := logging.New(config.Log, os.Stderr)
	if err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	defer closeLog.Close()
	config.HTTP.Logger = logger
	for _, warning := range config.RootSettingWarnings {
		logger.Warn(warning)
	}
	shutdownTracing, err := tracing.Setup(config.Tracing, logger)
	if err != nil {
		return err
	}
	// Deferred before the service, so it runs after the service has closed and every run
	// span has ended: the last spans are exported before the process exits.
	defer func() {
		if err := tracing.Shutdown(shutdownTracing, config.Tracing); err != nil {
			logger.Warn("tracing shutdown failed", slog.Any("error", err))
		}
	}()
	shutdownMetrics, err := tracing.SetupMetrics(config.Metrics, logger)
	if err != nil {
		return err
	}
	// Like tracing: deferred before the service, so the last values include every run.
	defer func() {
		if err := tracing.ShutdownMetrics(shutdownMetrics, config.Metrics); err != nil {
			logger.Warn("metrics shutdown failed", slog.Any("error", err))
		}
	}()
	service, err := app.NewService(config)
	if err != nil {
		return fmt.Errorf("initialize Go backend: %w", err)
	}
	// Deferred before service.Close, so it runs after it (last in, first out): the language
	// servers the lsp tool started stop once no run can still ask them.
	defer native.ShutdownLanguageServers()
	defer service.Close()

	address := net.JoinHostPort(config.Host, strconv.Itoa(config.Port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	// The name in server.host may resolve to an interface the remote API must not answer on
	// without allow_insecure_tcp: the check is made on the address the listener really got.
	if err := app.CheckBoundRemoteListener(config, listener.Addr()); err != nil {
		listener.Close()
		return err
	}
	if err := app.CheckBoundAdminListener(config, listener.Addr()); err != nil {
		listener.Close()
		return err
	}
	if config.AllowInsecureTCP && !remote.IsLoopbackHost(config.Host) {
		logger.Warn("the admin API answers on a non-loopback TCP address in clear text (server.allow_insecure_tcp): the API token and the sessions are readable by anyone on the path, so a VPN, tunnel or reverse proxy must protect it",
			slog.String("address", listener.Addr().String()))
	}
	if config.RemoteAPI.Enabled && config.RemoteAPI.ListenUnix == "" && config.RemoteAPI.AllowInsecureTCP && !remote.IsLoopbackHost(config.Host) {
		logger.Warn("remote API answers on a non-loopback TCP address in clear text (server.remote_api.allow_insecure_tcp): the bearer token is readable by anyone on the path, so a VPN or tunnel must protect it",
			slog.String("address", listener.Addr().String()))
	}
	handlers := service.HandlersFor(config)
	server := config.NewHTTPServer(handlers.Main)
	serveErrors := make(chan error, 2)
	go func() { serveErrors <- server.Serve(listener) }()
	var socketServer *http.Server
	servers := 1
	if handlers.Socket != nil {
		socketListener, err := app.ListenUnix(config.RemoteAPI.ListenUnix, os.FileMode(config.RemoteAPI.ListenUnixMode))
		if err != nil {
			server.Close()
			return err
		}
		socketServer = config.NewHTTPServer(handlers.Socket)
		go func() { serveErrors <- socketServer.Serve(socketListener) }()
		servers++
		logger.Info("Go agent remote API listening", slog.String("socket", config.RemoteAPI.ListenUnix))
	}
	// Which listener serves /api/remote/v1: the socket alone when listen_unix is set, else the
	// plain TCP listener. No token or path of the token file is logged.
	remoteSocket := ""
	if config.RemoteAPI.Enabled {
		remoteSocket = config.RemoteAPI.ListenUnix
	}
	logger.Info("Go agent API listening",
		slog.String("address", listener.Addr().String()),
		slog.Bool("remote_api_tcp", config.RemoteAPI.Enabled && config.RemoteAPI.ListenUnix == ""),
		slog.String("remote_api_socket", remoteSocket),
		slog.String("log_level", config.Log.Level),
		slog.String("log_file", config.Log.File))
	if config.Triggers.Enabled {
		names := make([]string, 0, len(config.Triggers.Entries))
		for _, entry := range config.Triggers.Entries {
			names = append(names, entry.Name)
		}
		logger.Info("server.triggers enabled", slog.Any("triggers", names))
	}

	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			service.Close()
			return fmt.Errorf("serve HTTP requests: %w", err)
		}
		return nil
	case <-shutdownSignal.Done():
	}

	service.Close()
	if socketServer != nil {
		_, _ = config.ShutdownHTTPServer(socketServer, logger)
		_ = os.Remove(config.RemoteAPI.ListenUnix)
	}
	if _, err := config.ShutdownHTTPServer(server, logger); err != nil {
		return fmt.Errorf("shut down HTTP server: %w", err)
	}
	for range servers {
		if err := <-serveErrors; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP requests during shutdown: %w", err)
		}
	}
	return nil
}
