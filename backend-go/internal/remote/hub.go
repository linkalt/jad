package remote

import (
	"context"
	"reflect"
	"sync"
)

// Hub owns the clients of one process and the goroutines that follow remote runs, so closing
// it ends them all. One Hub serves every session; each session names its own remotes folder.
type Hub struct {
	environment func(string) string
	// identity is the server's own (HubOptions.Identity), against which SameHost compares a remote's.
	identity ServerIdentity

	mu      sync.Mutex
	clients map[string]*hubClient
	closed  bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

type hubClient struct {
	entry  Entry
	client *Client
}

// HubOptions are what NewHubWithOptions takes.
type HubOptions struct {
	// Environment reads token_env; nil is os.Getenv.
	Environment func(string) string
	// Identity is the identity of the server the hub belongs to. Empty (the default) turns the identity
	// check of Directory.SameHost off: a hub of a test or of a process that serves no remote API.
	Identity ServerIdentity
}

// NewHub returns a hub whose clients read token_env through environment (nil is os.Getenv). It has no
// identity of its own.
func NewHub(environment func(string) string) *Hub {
	return NewHubWithOptions(HubOptions{Environment: environment})
}

// NewHubWithOptions returns a hub with options.
func NewHubWithOptions(options HubOptions) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{environment: options.Environment, identity: options.Identity, clients: map[string]*hubClient{}, ctx: ctx, cancel: cancel}
}

// Directory is the view of a hub onto one remotes folder, as one session sees it.
type Directory struct {
	hub   *Hub
	dir   string
	scope Scope
}

// Scope is what makes a Directory a session's: the keys the session may use, by binding. It is
// the one place a credential is chosen: every remote tool reads its entries and clients through
// the Directory, and nothing else can name a key file.
type Scope struct {
	// Keys are the session's effective keys by binding name (Key.File is a key file).
	Keys map[string]Key
}

// Key is one key a session may use: its name and the key file.
type Key struct{ Name, File string }

// Directory returns the hub's view of a remotes folder.
func (h *Hub) Directory(dir string) *Directory { return &Directory{hub: h, dir: dir} }

// Scoped is the view with the scope of a session. The hub and its clients are shared.
func (d *Directory) Scoped(scope Scope) *Directory {
	return &Directory{hub: d.hub, dir: d.dir, scope: scope}
}

// Dir is the folder.
func (d *Directory) Dir() string { return d.dir }

// ParseProfile reads remote:<binding>/<session>/<category>/<profile>.
func (d *Directory) ParseProfile(s string) (Target, error) {
	return ParseBindingProfile(s, d.Entry)
}

// ParseSubagent reads remote:<binding>/<session>/<category>/<profile>/<agent>.
func (d *Directory) ParseSubagent(s string) (Target, error) {
	return ParseBindingSubagent(s, d.Entry)
}

// List reads every binding of the folder.
func (d *Directory) List() ([]Entry, []error) { return ListBindings(d.dir) }

// Entry reads the binding's file, with the key this session has for it, if any (an unkeyed
// binding is returned as it is: Keyed is false).
func (d *Directory) Entry(name string) (Entry, error) {
	entry, err := LoadBinding(d.dir, name)
	if err != nil {
		return Entry{}, err
	}
	if key, ok := d.scope.Keys[name]; ok {
		entry.KeyName, entry.KeyFile = key.Name, key.File
	}
	return entry, nil
}

// Client returns the client of the named remote. The file is read on every call, so an edit
// applies to the next call; the client (and its connections) is reused while the entry is the same.
func (d *Directory) Client(name string) (*Client, error) {
	entry, err := d.Entry(name)
	if err != nil {
		return nil, err
	}
	return d.ClientFor(entry)
}

// ClientFor is Client for an entry the caller has already read and checked: the client is made for that
// entry, not for what the file holds now, so a caller that decided something from the entry (where it
// reaches) connects to what it decided on. Clients are kept per key file, so two sessions with
// different keys for one binding never share a credential.
func (d *Directory) ClientFor(entry Entry) (*Client, error) {
	return d.hub.client(d.dir+"\x00"+entry.Name+"\x00"+entry.KeyFile, entry)
}

func (h *Hub) client(key string, entry Entry) (*Client, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, context.Canceled
	}
	if existing := h.clients[key]; existing != nil && reflect.DeepEqual(existing.entry, entry) {
		return existing.client, nil
	}
	client := NewClient(entry, Options{Environment: h.environment})
	if existing := h.clients[key]; existing != nil {
		existing.client.Close()
	}
	h.clients[key] = &hubClient{entry: entry, client: client}
	return client, nil
}

// Go runs fn on a goroutine the hub waits for at Close; fn's context ends at Close. It returns
// false, without running fn, once the hub is closed.
func (d *Directory) Go(fn func(ctx context.Context)) bool { return d.hub.Go(fn) }

// Go is Directory.Go.
func (h *Hub) Go(fn func(ctx context.Context)) bool {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	h.wg.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.wg.Done()
		fn(h.ctx)
	}()
	return true
}

// Context ends when the hub closes.
func (h *Hub) Context() context.Context { return h.ctx }

// Close cancels every followed run, waits for their goroutines and drops all connections.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	clients := h.clients
	h.clients = map[string]*hubClient{}
	h.mu.Unlock()
	h.cancel()
	h.wg.Wait()
	for _, entry := range clients {
		entry.client.Close()
	}
}
