package app

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"jad/backend-go/internal/sessionfs"
)

// RemoteHandlers are the handlers for the listeners of one server. Main serves the UI routes
// and, when no socket is configured, the remote routes; Socket serves the remote routes alone
// on the unix socket.
type RemoteHandlers struct {
	Main   http.Handler
	Socket http.Handler
}

// HandlersFor builds them from the service. The remote routes have exactly one listener: the
// unix socket when listen_unix is set, which never exposes them on the network, and the plain
// TCP listener otherwise. That listener carries the bearer token of every remote in clear text,
// so it must sit behind a VPN or a loopback address (see LoadConfig).
//
// Once AttachRemoteListeners was called the service serves the socket itself, and Main follows
// every reload of server.remote_api. Before that, a config with listen_unix gives the socket
// handler to the caller to serve, and Main never serves the remote routes; without listen_unix,
// Main serves them while the remote API is on and has no socket.
func (s *Service) HandlersFor(config Config) RemoteHandlers {
	if config.RemoteAPI.ListenUnix != "" && !s.remote.isAttached() {
		handlers := RemoteHandlers{Main: s.Handler}
		if s.remote.enabled() {
			handlers.Socket = s.Remote
		}
		return handlers
	}
	return RemoteHandlers{Main: s.main}
}

// AttachRemoteListeners hands the service the address its main TCP listener is bound to and the
// builder of the process's HTTP servers, so a reload of global.json can move server.remote_api
// between that listener and a unix socket (ReconfigureRemoteAPI). The socket of the settings in
// force is opened and served now, an error when it cannot be; Close stops it. Call it once,
// before HandlersFor builds the main listener's handler.
func (s *Service) AttachRemoteListeners(bound net.Addr, newServer func(http.Handler) *http.Server) error {
	return s.remote.attach(bound, newServer)
}

// ReconfigureRemoteAPI serves next as server.remote_api without a restart; see
// remoteRuntime.reconfigure. When it returns an error, the remote API in force is unchanged.
func (s *Service) ReconfigureRemoteAPI(next sessionfs.RemoteAPISettings) error {
	return s.remote.reconfigure(next)
}

// ListenUnix opens the socket with the configured mode. A stale socket file is replaced; any
// other kind of file at the path is an error, and the socket is never left wider than asked.
func ListenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("server.remote_api.listen_unix: %s exists and is not a socket", path)
		}
		if conn, err := net.Dial("unix", path); err == nil {
			conn.Close()
			return nil, fmt.Errorf("server.remote_api.listen_unix: %s is in use by another server", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("server.remote_api.listen_unix: remove the stale socket %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("server.remote_api.listen_unix: %s: %w", path, err)
	}
	// The socket is bound inside a fresh 0700 directory, set to its mode and only then renamed
	// into place, so it is never reachable by others and no process-wide umask is touched.
	staging, err := os.MkdirTemp(filepath.Dir(path), ".js")
	if err != nil {
		return nil, fmt.Errorf("server.remote_api.listen_unix: %w", err)
	}
	defer os.Remove(staging)
	staged := filepath.Join(staging, "s")
	if len(staged) >= maxUnixSocketPath {
		return nil, fmt.Errorf("server.remote_api.listen_unix: %s is too long for a unix socket path; use a shorter path", path)
	}
	listener, err := netListen("unix", staged)
	if err != nil {
		return nil, fmt.Errorf("server.remote_api.listen_unix: %w", err)
	}
	if err := os.Chmod(staged, mode); err != nil {
		listener.Close()
		return nil, fmt.Errorf("server.remote_api.listen_unix: chmod %s: %w", path, err)
	}
	// Link refuses an existing path, so a socket published by another listener in the meantime is
	// never replaced.
	if err := os.Link(staged, path); err != nil {
		listener.Close()
		return nil, fmt.Errorf("server.remote_api.listen_unix: %w", err)
	}
	if err := os.Remove(staged); err != nil {
		os.Remove(path)
		listener.Close()
		return nil, fmt.Errorf("server.remote_api.listen_unix: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		listener.Close()
		return nil, fmt.Errorf("server.remote_api.listen_unix: %w", err)
	}
	return &unixListener{Listener: listener, path: path, info: info}, nil
}

// maxUnixSocketPath is the smallest sun_path limit in use, macOS 104 bytes including the NUL;
// Linux allows 108.
const maxUnixSocketPath = 104

var netListen = net.Listen

// unixListener removes the socket file at its final path when it closes, but only if that path
// still holds the socket it published; the inner listener only knows the staging path.
type unixListener struct {
	net.Listener
	path string
	info os.FileInfo
}

func (l *unixListener) Close() error {
	err := l.Listener.Close()
	if info, statErr := os.Lstat(l.path); statErr == nil && os.SameFile(info, l.info) {
		_ = os.Remove(l.path)
	}
	return err
}
