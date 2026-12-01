// Package app composes filesystem session resolution, HTTP/SSE routes, and the
// provider adapter into the executable Go backend.
package app

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"jad/backend-go/internal/contentlibrary"
	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/logging"
	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
)

const apiTokenEnvironmentName = "JAD_API_TOKEN"
const legacyAPITokenEnvironmentName = "AGENT_API_TOKEN"

// Config contains all runtime dependencies and settings loaded before serving.
type Config struct {
	Host string
	Port int
	// AllowInsecureTCP is server.allow_insecure_tcp: the operator's word that a VPN, tunnel or
	// reverse proxy protects a non-loopback Host. It never lifts the refusal of a wildcard.
	AllowInsecureTCP bool
	// ReadHeaderTimeout and IdleTimeout bound slow or idle clients; zero
	// disables a limit. There is deliberately no read or write timeout, which
	// would cut long-lived SSE run streams.
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	// ShutdownTimeout bounds how long ShutdownHTTPServer waits for in-flight requests;
	// zero waits without a limit.
	ShutdownTimeout time.Duration
	// Log configures the structured logger built by main; see internal/logging.
	Log logging.Settings
	// RecoverSubagentRunsAtStart starts a background recovery of every session's sub-agent
	// run manifests when the service is created; see Resolver.RecoverStorages.
	RecoverSubagentRunsAtStart bool
	// RecoverQueuedProfileMessagesAtStart applies, in the same background scan, each caller's
	// queue_recovery to the profile_message calls the last server kept queued (CORE-11); see
	// Resolver.RecoverQueuedProfileMessages. LoadConfig sets it for the long-running server; the
	// per-caller switch is tools.native.profile_message.queue_recovery.
	RecoverQueuedProfileMessagesAtStart bool
	Roots                               []sessionfs.Root
	// RootSettingWarnings are the notices of the settings load: keys it does not read.
	RootSettingWarnings []string
	// SessionStoreIdle is server.session_store_idle_ms; see CatalogConfig.StoreIdle.
	SessionStoreIdle time.Duration
	// MaxLeafCalls is server.max_leaf_calls: the leaf tool calls that may run at once in the process.
	MaxLeafCalls int
	// RemoteAPI is server.remote_api.
	RemoteAPI sessionfs.RemoteAPISettings
	// Tracing is server.tracing.
	Tracing sessionfs.TracingSettings
	// Metrics is server.metrics.
	Metrics sessionfs.MetricsSettings
	// Triggers is server.triggers; the server runs them, "jad run" and "jad eval" do not.
	Triggers           sessionfs.TriggerSettings
	HTTP               httpapi.Config
	Environment        map[string]string
	RootLibraryOptions contentlibrary.Options
	// Workspaces are the workspaces of the workspace layout, served or skipped.
	Workspaces []sessionfs.Workspace
	// ServerBudget is server.budget; ServerBudgetPath is the file of its ledger.
	ServerBudget     sessionfs.ServerBudgetSettings
	ServerBudgetPath string
	// LoadOptions are the options LoadConfig loaded the workspace layout with (its working and
	// global folders pinned, the API token left out), so the resolver can load the workspaces
	// again (Resolver.ReloadWorkspaces); nil for a Config not made by LoadConfig, whose
	// workspaces stay as they are.
	LoadOptions *sessionfs.LoadOptions
}

// LoadConfig reads root settings and server environment overrides. A supplied
// environment map makes configuration deterministic in tests and embedders.
func LoadConfig(options sessionfs.LoadOptions) (Config, error) {
	environment := options.Environment
	if environment == nil {
		environment = currentEnvironment()
	}
	options.Environment = environment
	if _, hasNew := environment[apiTokenEnvironmentName]; !hasNew {
		if _, hasOld := environment[legacyAPITokenEnvironmentName]; hasOld {
			return Config{}, fmt.Errorf("%s is no longer read; set %s instead", legacyAPITokenEnvironmentName, apiTokenEnvironmentName)
		}
	}
	loaded, err := sessionfs.Load(options)
	if err != nil {
		return Config{}, err
	}

	host := loaded.Server.Host
	if value, exists := environment["HOST"]; exists {
		host = strings.TrimSpace(value)
	}
	port := loaded.Server.Port
	if value, exists := environment["PORT"]; exists {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 0 || parsed > 65535 {
			return Config{}, fmt.Errorf("PORT must be an integer between 0 and 65535")
		}
		port = parsed
	}
	resolverEnvironment := cloneEnvironment(environment)
	delete(resolverEnvironment, apiTokenEnvironmentName)
	config := Config{
		Host:              host,
		Port:              port,
		AllowInsecureTCP:  loaded.Server.AllowInsecureTCP,
		ReadHeaderTimeout: loaded.Server.ReadHeaderTimeout,
		IdleTimeout:       loaded.Server.IdleTimeout,
		ShutdownTimeout:   loaded.Server.ShutdownTimeout,
		Log: logging.Settings{
			Level:  loaded.Server.LogLevel,
			Format: loaded.Server.LogFormat,
			File:   loaded.Server.LogFile,
		},
		SessionStoreIdle:                    loaded.Server.SessionStoreIdle,
		RecoverSubagentRunsAtStart:          loaded.Server.RecoverSubagentRunsAtStart,
		RecoverQueuedProfileMessagesAtStart: true,
		Roots:                               append([]sessionfs.Root(nil), loaded.Roots...),
		Workspaces:                          append([]sessionfs.Workspace(nil), loaded.Workspaces...),
		RootSettingWarnings:                 loaded.Warnings,
		RemoteAPI:                           loaded.Server.RemoteAPI,
		Tracing:                             loaded.Server.Tracing,
		Metrics:                             loaded.Server.Metrics,
		Triggers:                            loaded.Server.Triggers,
		MaxLeafCalls:                        loaded.Server.MaxLeafCalls,
		ServerBudget:                        loaded.Server.Budget,
		ServerBudgetPath:                    ServerBudgetPath(loaded),
		HTTP: httpapi.Config{
			APIToken:                   environment[apiTokenEnvironmentName],
			AllowedOrigins:             append([]string(nil), loaded.Server.AllowedOrigins...),
			MaxBodyBytes:               loaded.Server.MaxBodyBytes,
			SSEMaxBufferedBytes:        loaded.Server.SSEMaxBufferedBytes,
			SteerMaxPending:            loaded.Server.SteerMaxPending,
			ForkNameMaxBytes:           loaded.Server.ForkNameMaxBytes,
			SSEHeartbeatInterval:       loaded.Server.SSEHeartbeatInterval,
			SSEWriteTimeout:            loaded.Server.SSEWriteTimeout,
			ShutdownTimeout:            loaded.Server.ShutdownTimeout,
			SessionDeleteStopWait:      loaded.Server.SessionDeleteStopWait,
			RunStateRetention:          loaded.Server.RunStateRetention,
			AllowZeroRunStateRetention: loaded.Server.AllowZeroRunStateRetention,
			ToolStreamInterval:         loaded.Server.ToolStreamInterval,
			ConditionalRequests:        loaded.Server.ConditionalRequests,
			SnapshotTurns:              loaded.Server.SnapshotTurns,
			MaxPageTurns:               loaded.Server.MaxPageTurns,
			MaxInlinePartBytes:         loaded.Server.MaxInlinePartBytes,
			MaxRequestImages:           loaded.Server.MaxRequestImages,
			MaxRequestImageBytes:       loaded.Server.MaxRequestImageBytes,
			MaxRequestFiles:            loaded.Server.MaxRequestFiles,
			MaxRequestFileBytes:        loaded.Server.MaxRequestFileBytes,
			MaxConcurrentRuns:          loaded.Server.MaxConcurrentRuns,
			RunStateMaxFinished:        loaded.Server.RunStateMaxFinished,
			RunStateMaxBytes:           loaded.Server.RunStateMaxBytes,
			RunContentMemoryBytes:      loaded.Server.RunContentMemoryBytes,
			RunContentFallbackMaxBytes: loaded.Server.RunContentFallbackMaxBytes,
			RunContentWriteBatchBytes:  loaded.Server.RunContentWriteBatchBytes,
			RunContentFlushInterval:    loaded.Server.RunContentFlushInterval,
			RunContentMaxIndexSegments: loaded.Server.RunContentMaxIndexSegments,
		},
		Environment: resolverEnvironment,
	}
	// The library of each served workspace comes from global.json and workspace.json, read
	// at start; the service reads them from the resolver's live workspaces instead
	// (Resolver.WorkspaceLibraries).
	config.RootLibraryOptions.Workspaces = make(map[string]*sessionfs.Libraries, len(loaded.Roots))
	for _, root := range loaded.Roots {
		if root.Layout != nil && root.Layout.Libraries != nil {
			config.RootLibraryOptions.Workspaces[root.ID] = root.Layout.Libraries
		}
	}
	config.RootLibraryOptions.StartWorkspace = loaded.Roots[0].ID
	reload := options
	reload.Environment = cloneEnvironment(resolverEnvironment)
	reload.GlobalDir = loaded.GlobalDir
	if reload.WorkingDir == "" {
		reload.WorkingDir = "."
	}
	if reload.WorkingDir, err = filepath.Abs(reload.WorkingDir); err != nil {
		return Config{}, fmt.Errorf("resolve working directory: %w", err)
	}
	config.LoadOptions = &reload
	if config.ServerBudget.Active() && config.ServerBudgetPath == "" {
		return Config{}, fmt.Errorf("%s: server.budget sets a cap, but there is no global folder to keep its ledger in", loaded.SettingPath)
	}
	if err := config.checkRemoteListenHost(); err != nil {
		return Config{}, err
	}
	if err := config.checkAdminListenHost(); err != nil {
		return Config{}, err
	}
	return config, nil
}

// listenHostPattern is a plain hostname: dot-separated labels of letters, digits, '-' and '_'.
// net.Listen resolves anything else (a URL, a host:port, stray punctuation) unpredictably, so
// such a server.host is refused rather than left to the resolver.
var listenHostPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9_-]*[A-Za-z0-9])?)*$`)

// listensOnEveryInterface reports whether net.Listen would bind every interface for host: the
// empty host, an unspecified address in any spelling (0.0.0.0, ::, ::0, 0:0:0:0:0:0:0:0,
// ::ffff:0.0.0.0, bracketed or with a zone), or a value that is neither an address nor a plain
// hostname (numeric spellings such as 0, 0.0, 00, 0x0 are not hostnames). A hostname resolving to such an address is out of scope: it is a name the operator
// wrote, not a wildcard spelling.
func listensOnEveryInterface(host string) bool {
	host = strings.TrimSpace(host)
	if inner, ok := strings.CutPrefix(host, "["); ok {
		host, _ = strings.CutSuffix(inner, "]")
	}
	if host == "" {
		return true
	}
	if address, err := netip.ParseAddr(host); err == nil {
		return address.WithZone("").Unmap().IsUnspecified()
	}
	if !listenHostPattern.MatchString(host) {
		return true
	}
	// The cgo resolver reads 0, 0.0, 00, 0x0 as 0.0.0.0 (inet_aton): a name needs a letter and a last label that is not a number.
	last := host[strings.LastIndexByte(host, '.')+1:]
	return !strings.ContainsFunc(host, unicode.IsLetter) || listenHostNumericLabel.MatchString(last)
}

var listenHostNumericLabel = regexp.MustCompile(`^(?:[0-9]+|0[xX][0-9A-Fa-f]*)$`)

// checkRemoteListenHost applies CheckRemoteListenHost to the loaded host and remote API.
func (c Config) checkRemoteListenHost() error {
	return CheckRemoteListenHost(c.Host, c.RemoteAPI)
}

// CheckRemoteListenHost refuses a listen address the remote API must not answer on when it
// shares the TCP listener (enabled, no listen_unix): the bearer token of every remote travels
// in clear text there. A wildcard host is always refused, allow_insecure_tcp or not, because it
// would answer on every interface of the machine. A host that is not loopback is refused unless
// server.remote_api.allow_insecure_tcp is true, the operator's statement that a VPN or tunnel
// protects that address. A listen_unix server never answers on TCP, so any host is fine there.
// The default host is loopback.
func CheckRemoteListenHost(host string, remoteAPI sessionfs.RemoteAPISettings) error {
	if !remoteAPI.Enabled || remoteAPI.ListenUnix != "" {
		return nil
	}
	if listensOnEveryInterface(host) {
		return fmt.Errorf("server.host must name the one address the remote API is reached at, the default 127.0.0.1 or the VPN address, when server.remote_api is enabled: a wildcard would answer on every interface, and the bearer token travels in clear text (server.remote_api.allow_insecure_tcp does not lift this)")
	}
	if !remoteAPI.AllowInsecureTCP && !remote.IsLoopbackHost(strings.TrimSpace(host)) {
		return fmt.Errorf("server.host %q is not a loopback address, and the remote API on the TCP listener sends the bearer token in clear text: listen on 127.0.0.1 or ::1, serve server.remote_api.listen_unix instead, or set server.remote_api.allow_insecure_tcp: true when a VPN or tunnel protects that address", strings.TrimSpace(host))
	}
	return nil
}

// CheckAdminListenHost refuses a listen address the admin HTTP API must not answer on: it is
// plain http, so the JAD_API_TOKEN and every session travel in clear text to whoever shares the
// path. A wildcard host is always refused, allow_insecure_tcp or not, because it would answer on
// every interface of the machine. A host that is not loopback is refused unless
// server.allow_insecure_tcp is true, the operator's statement that a VPN, tunnel or reverse
// proxy protects that address. It does not depend on server.remote_api.allow_insecure_tcp: that
// opt-in covers the remote routes only.
func CheckAdminListenHost(host string, allowInsecureTCP bool) error {
	if listensOnEveryInterface(host) {
		return fmt.Errorf("server.host %q is a wildcard (it would answer on every interface) or neither an address nor a plain hostname, and the admin API sends its token and sessions in clear text: name one address, the default 127.0.0.1 or the VPN address (server.allow_insecure_tcp does not lift this)", strings.TrimSpace(host))
	}
	if !allowInsecureTCP && !remote.IsLoopbackHost(strings.TrimSpace(host)) {
		return fmt.Errorf("server.host %q is not a loopback address, and the admin API sends its token and sessions in clear text: listen on 127.0.0.1 or ::1, or set server.allow_insecure_tcp: true when a VPN, tunnel or reverse proxy protects that address", strings.TrimSpace(host))
	}
	return nil
}

// checkAdminListenHost applies CheckAdminListenHost to the loaded host and opt-in.
func (c Config) checkAdminListenHost() error {
	return CheckAdminListenHost(c.Host, c.AllowInsecureTCP)
}

// CheckBoundAdminListener re-checks, once the main listener is bound, the address it really got:
// a hostname that passed CheckAdminListenHost (it is a name, not a spelling) may resolve to a
// non-loopback interface or to the unspecified address. An unspecified or non-TCP address is
// always refused; any other non-loopback address is refused unless server.allow_insecure_tcp is
// set. The caller closes the listener before it serves a route there.
func CheckBoundAdminListener(config Config, addr net.Addr) error {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return fmt.Errorf("server.host %q: the bound listener %v is not a TCP address; refusing to serve the admin API on it", config.Host, addr)
	}
	ip, ok := netip.AddrFromSlice(tcp.IP)
	if !ok {
		return fmt.Errorf("server.host %q: the bound listener %v has no IP address; refusing to serve the admin API on it", config.Host, addr)
	}
	ip = ip.WithZone("").Unmap()
	if ip.IsUnspecified() {
		return fmt.Errorf("server.host %q resolved to %s, which answers on every interface, and the admin API sends its token and sessions in clear text: name one address (server.allow_insecure_tcp does not lift this)", config.Host, tcp.IP)
	}
	if !config.AllowInsecureTCP && !ip.IsLoopback() {
		return fmt.Errorf("server.host %q resolved to %s, which is not a loopback address, and the admin API sends its token and sessions in clear text: listen on 127.0.0.1 or ::1, or set server.allow_insecure_tcp: true when a VPN, tunnel or reverse proxy protects that address", config.Host, tcp.IP)
	}
	return nil
}

// CheckBoundRemoteListener re-checks, once the main listener is bound, the address it really
// got: a hostname that passed CheckRemoteListenHost (it is a name, not a spelling) may resolve
// to a non-loopback interface. With the remote API on the TCP listener and no
// allow_insecure_tcp, the bound address must be loopback; anything else is refused, so the
// caller closes the listener before it serves a cleartext token route there.
func CheckBoundRemoteListener(config Config, addr net.Addr) error {
	if !config.RemoteAPI.Enabled || config.RemoteAPI.ListenUnix != "" || config.RemoteAPI.AllowInsecureTCP {
		return nil
	}
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return fmt.Errorf("server.remote_api: the bound listener %v is not a TCP address; refusing to serve the remote API on it", addr)
	}
	ip, ok := netip.AddrFromSlice(tcp.IP)
	if !ok || !ip.WithZone("").Unmap().IsLoopback() {
		return fmt.Errorf("server.host %q resolved to %s, which is not a loopback address, and the remote API on the TCP listener sends the bearer token in clear text: listen on 127.0.0.1 or ::1, serve server.remote_api.listen_unix instead, or set server.remote_api.allow_insecure_tcp: true when a VPN or tunnel protects that address", config.Host, tcp.IP)
	}
	return nil
}

func currentEnvironment() map[string]string {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

func cloneEnvironment(source map[string]string) map[string]string {
	copy := make(map[string]string, len(source))
	for key, value := range source {
		copy[key] = value
	}
	return copy
}

// NewHTTPServer returns an http.Server for handler with the configured header
// and idle timeouts. It sets no ReadTimeout or WriteTimeout because those would
// end long-lived SSE run streams.
func (c Config) NewHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: c.ReadHeaderTimeout,
		IdleTimeout:       c.IdleTimeout,
	}
}
