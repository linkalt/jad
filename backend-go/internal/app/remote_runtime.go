package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

// remoteRuntime is the live server.remote_api of a service. A reload of global.json turns it on
// or off, changes its limits and token table, or moves it between the TCP listener and a unix
// socket (reconfigure), without a restart: the local sessions and their streams are not
// touched, and a change that keeps it on keeps its remote runs. The rest of the server settings
// stay as the server started.
type remoteRuntime struct {
	// route is what the listeners serve now, nil while the remote API is off. Every request
	// reads it without mu.
	route atomic.Pointer[remoteRoute]

	// mu guards the fields below. It is never held while a request is served or a server
	// waits for its requests to end.
	mu sync.Mutex
	// config is the service's configuration; only its fixed parts (server.host, logger,
	// shutdown timeout, workspaces) are read.
	config   Config
	resolver *Resolver
	logger   *slog.Logger
	settings sessionfs.RemoteAPISettings
	// server, backend and table are the remote API in force; nil server while it is off.
	server  *remoteapi.Server
	backend remoteBackend
	table   *remoteapi.TokenTable
	// attached is set once the process's listeners are given (attach): from then on the
	// runtime serves listen_unix itself, and bound, the address of the main TCP listener, is
	// checked on every change that puts the remote API on it.
	attached  bool
	bound     net.Addr
	newServer func(http.Handler) *http.Server
	// socket is the unix socket served now; nil when none is.
	socket *remoteSocket
	closed bool
	// retiring counts the socket servers still finishing their requests, and the servers still
	// stopping their runs, after a change.
	retiring sync.WaitGroup
}

// remoteRoute is the remote API a request reaches: server, on the main TCP listener only when
// tcp is set (no listen_unix).
type remoteRoute struct {
	server *remoteapi.Server
	tcp    bool
}

// remoteSocket is a served listen_unix socket; done closes when its server stops serving.
type remoteSocket struct {
	path     string
	mode     os.FileMode
	listener net.Listener
	server   *http.Server
	done     chan struct{}
}

// holdsPath reports whether the socket's path is still the socket file it published (not a
// file or link put there since), so a change of mode never reaches another file.
func (s *remoteSocket) holdsPath() bool {
	published, ok := s.listener.(*unixListener)
	if !ok {
		return false
	}
	info, err := os.Lstat(s.path)
	return err == nil && os.SameFile(info, published.info)
}

// newRemoteRuntime starts the remote API of config when it is enabled. A token table that does
// not load is an error.
func newRemoteRuntime(config Config, resolver *Resolver) (*remoteRuntime, error) {
	logger := config.HTTP.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	rt := &remoteRuntime{config: config, resolver: resolver, logger: logger}
	if !config.RemoteAPI.Enabled {
		return rt, nil
	}
	table, err := remoteapi.NewTokenTable(config.RemoteAPI.TokensFile, config.HTTP.Logger, nil)
	if err != nil {
		return nil, fmt.Errorf("server.remote_api: %w", err)
	}
	if err := rt.startServer(config.RemoteAPI, table); err != nil {
		return nil, err
	}
	rt.settings, rt.table = config.RemoteAPI, table
	rt.publish()
	return rt, nil
}

// options are the remote API options of settings; the backend is the caller's to set.
func (rt *remoteRuntime) options(settings sessionfs.RemoteAPISettings, table *remoteapi.TokenTable) remoteapi.Options {
	// The token table names a workspace in every row, and the server limits each request to
	// its row's workspace (docs/design_workspace_layout.md §30.5): the ones served now when
	// the resolver can load the layout again, else the ones it started with.
	workspaces := make([]string, 0, len(rt.config.Roots))
	for _, root := range rt.config.Roots {
		workspaces = append(workspaces, root.ID)
	}
	var workspaceIDs func() []string
	if rt.config.LoadOptions != nil {
		workspaceIDs = rt.resolver.WorkspaceIDs
	}
	// The server answers with the identity the resolver's hub compares remotes against, so a remote
	// entry that reaches this server under any address is known to be this machine.
	var identity remote.ServerIdentity
	if rt.resolver != nil {
		identity = rt.resolver.remotes.LocalIdentity()
	}
	return remoteapi.Options{
		Tokens:          table,
		Logger:          rt.config.HTTP.Logger,
		MaxHops:         settings.MaxHops,
		MaxRuns:         settings.MaxRuns,
		MaxRunsPerToken: settings.MaxRunsPerToken,
		RunRetention:    time.Duration(settings.RunRetentionMs) * time.Millisecond,
		WaitMax:         time.Duration(settings.WaitMaxMs) * time.Millisecond,
		BodyMaxBytes:    settings.BodyMaxBytes,
		ResultMaxBytes:  int(settings.ResultMaxBytes),
		Workspaces:      workspaces,
		WorkspaceIDs:    workspaceIDs,
		// expose_ephemeral_runs moves with a reload, like the limits.
		ExposeEphemeralRuns: settings.ExposeEphemeralRuns,
		ServerID:            identity.ServerID,
		HostFingerprint:     identity.HostFingerprint,
	}
}

// startServer builds a new remote API server for settings; mu is held or the runtime is not
// shared yet.
func (rt *remoteRuntime) startServer(settings sessionfs.RemoteAPISettings, table *remoteapi.TokenTable) error {
	backend := rt.resolver.remoteAPIBackend(time.Duration(settings.RunTimeoutMs) * time.Millisecond)
	options := rt.options(settings, table)
	options.Backend = backend
	server, err := remoteapi.NewServer(options)
	if err != nil {
		return err
	}
	rt.server, rt.backend = server, backend
	return nil
}

// publish routes the requests to the remote API in force; mu is held or the runtime is not
// shared yet.
func (rt *remoteRuntime) publish() {
	if rt.server == nil {
		rt.route.Store(nil)
		return
	}
	rt.route.Store(&remoteRoute{server: rt.server, tcp: rt.settings.ListenUnix == ""})
}

// enabled reports whether the remote API is on.
func (rt *remoteRuntime) enabled() bool { return rt.route.Load() != nil }

// isAttached reports whether the runtime serves listen_unix itself.
func (rt *remoteRuntime) isAttached() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.attached
}

// serveTCP serves a request of the main listener: the remote routes go to the remote API when
// it is on and has no socket, everything else (and the remote routes otherwise, as an unknown
// route) to next.
func (rt *remoteRuntime) serveTCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route := rt.route.Load(); route != nil && route.tcp && isRemotePath(r.URL.Path) {
			route.server.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serveRemote serves a request of the remote API's own listener: the remote API in force, or
// not found while it is off.
func (rt *remoteRuntime) serveRemote(w http.ResponseWriter, r *http.Request) {
	route := rt.route.Load()
	if route == nil {
		http.NotFound(w, r)
		return
	}
	route.server.ServeHTTP(w, r)
}

// isRemotePath reports whether path is one of the remote API's.
func isRemotePath(path string) bool {
	return strings.HasPrefix(path, "/api/remote/") || path == "/api/remote"
}

// attach gives the runtime the address the main listener is bound to and the builder of the
// process's HTTP servers. From then on it serves listen_unix itself: the socket of the
// settings in force is opened now (an error when it cannot be), and a reload opens, moves and
// closes it.
func (rt *remoteRuntime) attach(bound net.Addr, newServer func(http.Handler) *http.Server) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return errors.New("server.remote_api: the service is closed")
	}
	if rt.attached {
		return errors.New("server.remote_api: the listeners are attached already")
	}
	rt.attached, rt.bound, rt.newServer = true, bound, newServer
	if rt.server == nil || rt.settings.ListenUnix == "" {
		return nil
	}
	socket, err := rt.listen(rt.settings)
	if err != nil {
		rt.attached, rt.bound, rt.newServer = false, nil, nil
		return err
	}
	rt.serve(socket)
	return nil
}

// listen opens the socket of settings; it is not served yet.
func (rt *remoteRuntime) listen(settings sessionfs.RemoteAPISettings) (*remoteSocket, error) {
	mode := os.FileMode(settings.ListenUnixMode)
	listener, err := ListenUnix(settings.ListenUnix, mode)
	if err != nil {
		return nil, err
	}
	return &remoteSocket{path: settings.ListenUnix, mode: mode, listener: listener, done: make(chan struct{})}, nil
}

// serve serves socket and makes it the one in force; mu is held.
func (rt *remoteRuntime) serve(socket *remoteSocket) {
	socket.server = rt.newServer(http.HandlerFunc(rt.serveRemote))
	go func() {
		defer close(socket.done)
		if err := socket.server.Serve(socket.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			rt.logger.Error("the remote API socket stopped serving", slog.String("socket", socket.path), slog.Any("error", err))
		}
	}()
	rt.socket = socket
	rt.logger.Info("Go agent remote API listening", slog.String("socket", socket.path))
}

// retire stops socket from taking connections, which removes its file, and lets its requests
// end in the background (at most the shutdown timeout); mu is held. Close waits for it.
func (rt *remoteRuntime) retire(socket *remoteSocket) {
	rt.retiring.Add(1)
	go func() {
		defer rt.retiring.Done()
		_, _ = rt.config.ShutdownHTTPServer(socket.server, rt.logger)
		<-socket.done
	}()
}

// reconfigure serves next. Turning the remote API off stops serving it, closes its socket and
// stops its runs ("server_shutdown"). Turning it on, or changing it while it stays on, first
// checks the listen address (SEC-17: server.host and, once attached, the bound TCP address,
// when the remote API answers on TCP), loads a new token table and opens a new socket; when
// any of that fails nothing changes and the error is returned. A change that keeps it on keeps
// its server, so its live and finished remote runs stay; the new limits and run timeout apply
// to the requests and runs that start from then on. The same settings are a no-op, and so is
// any change after the service closed.
func (rt *remoteRuntime) reconfigure(next sessionfs.RemoteAPISettings) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed || next == rt.settings {
		return nil
	}
	previous := rt.settings
	if !next.Enabled {
		server := rt.server
		rt.server, rt.backend, rt.table, rt.settings = nil, remoteBackend{}, nil, next
		rt.publish()
		if rt.socket != nil {
			rt.retire(rt.socket)
			rt.socket = nil
		}
		if server != nil {
			// Its runs are stopped in the background: a reload holds the resolver's reloadMu,
			// which a run's stop must never wait for.
			rt.retiring.Add(1)
			go func() {
				defer rt.retiring.Done()
				server.Close()
			}()
		}
		rt.logTransition(previous)
		return nil
	}
	config := rt.config
	config.RemoteAPI = next
	if err := CheckRemoteListenHost(config.Host, next); err != nil {
		return err
	}
	if rt.bound != nil {
		if err := CheckBoundRemoteListener(config, rt.bound); err != nil {
			return err
		}
	}
	table := rt.table
	if table == nil || next.TokensFile != previous.TokensFile {
		loaded, err := remoteapi.NewTokenTable(next.TokensFile, rt.config.HTTP.Logger, nil)
		if err != nil {
			return fmt.Errorf("server.remote_api: %w", err)
		}
		table = loaded
	}
	// The socket: a new one is opened before anything changes; the same path only changes mode.
	var opened, closing *remoteSocket
	// undo puts the socket back as it was when the server cannot take next.
	undo := func() {}
	switch {
	case !rt.attached:
	case next.ListenUnix == "":
		closing = rt.socket
	case rt.socket != nil && rt.socket.path == next.ListenUnix:
		socket, mode := rt.socket, os.FileMode(next.ListenUnixMode)
		if mode != socket.mode {
			if !socket.holdsPath() {
				return fmt.Errorf("server.remote_api.listen_unix: %s no longer holds the socket this server serves", socket.path)
			}
			if err := os.Chmod(socket.path, mode); err != nil {
				return fmt.Errorf("server.remote_api.listen_unix: chmod %s: %w", socket.path, err)
			}
			before := socket.mode
			socket.mode = mode
			undo = func() {
				_ = os.Chmod(socket.path, before)
				socket.mode = before
			}
		}
	default:
		socket, err := rt.listen(next)
		if err != nil {
			return err
		}
		opened, closing = socket, rt.socket
		undo = func() { socket.listener.Close() }
	}
	if rt.server == nil {
		if err := rt.startServer(next, table); err != nil {
			undo()
			return err
		}
	} else {
		if err := rt.server.Reconfigure(rt.options(next, table)); err != nil {
			undo()
			return err
		}
		rt.backend.SetRunTimeout(time.Duration(next.RunTimeoutMs) * time.Millisecond)
	}
	rt.settings, rt.table = next, table
	if closing != nil {
		rt.retire(closing)
		rt.socket = nil
	}
	if opened != nil {
		rt.serve(opened)
	}
	rt.publish()
	rt.logTransition(previous)
	return nil
}

// logTransition logs where the remote API answers after a change from previous, and the
// cleartext warning when it now answers on a non-loopback TCP address. No token and no path of
// the token table is logged.
func (rt *remoteRuntime) logTransition(previous sessionfs.RemoteAPISettings) {
	next := rt.settings
	tcp := next.Enabled && next.ListenUnix == ""
	socket := ""
	if next.Enabled {
		socket = next.ListenUnix
	}
	rt.logger.Info("server.remote_api reloaded", slog.Bool("enabled", next.Enabled), slog.Bool("remote_api_tcp", tcp), slog.String("remote_api_socket", socket))
	wasInsecure := previous.Enabled && previous.ListenUnix == "" && previous.AllowInsecureTCP
	if tcp && next.AllowInsecureTCP && !wasInsecure && !remote.IsLoopbackHost(rt.config.Host) {
		address := rt.config.Host
		if rt.bound != nil {
			address = rt.bound.String()
		}
		rt.logger.Warn("remote API answers on a non-loopback TCP address in clear text (server.remote_api.allow_insecure_tcp): the bearer token is readable by anyone on the path, so a VPN or tunnel must protect it",
			slog.String("address", address))
	}
}

// close stops the remote API's runs ("server_shutdown") and its socket, and waits until every
// socket server has finished its requests (at most the shutdown timeout each). Later changes
// are ignored.
func (rt *remoteRuntime) close() {
	rt.mu.Lock()
	var server *remoteapi.Server
	if !rt.closed {
		rt.closed, server = true, rt.server
		if rt.socket != nil {
			rt.retire(rt.socket)
			rt.socket = nil
		}
	}
	rt.mu.Unlock()
	if server != nil {
		server.Close()
	}
	rt.retiring.Wait()
}
