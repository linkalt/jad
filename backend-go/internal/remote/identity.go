package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// HeaderServerID carries the answering server's instance id (ServerIdentity.ServerID) on every
	// authenticated answer of a server that has one.
	HeaderServerID = "X-Jad-Server-ID"
	// HeaderHostFingerprint carries the answering server's host fingerprint
	// (ServerIdentity.HostFingerprint) beside HeaderServerID.
	HeaderHostFingerprint = "X-Jad-Host-Fingerprint"
	// DefaultIdentityTTL is how long a client trusts the identity it last saw of its remote.
	DefaultIdentityTTL = time.Minute
	// DefaultIdentityTimeout bounds one identity probe, so a remote that does not answer never holds
	// up the caller for longer.
	DefaultIdentityTimeout = 500 * time.Millisecond
	// identityValueMax bounds an identity value read from a remote.
	identityValueMax = 128
	// hostFingerprintDomain separates the host fingerprint from any other hash of the same input.
	hostFingerprintDomain = "jad-host-fingerprint-v1\x00"
)

// machineIDFiles are read in order for the host fingerprint; the host name is the fallback.
var machineIDFiles = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// ServerIdentity names a JAD server: ServerID is random per server process, HostFingerprint is an
// opaque hash of the machine it runs on. Two servers with the same HostFingerprint run on one machine
// (or on machines that share a machine id or host name); a server reached again under another address
// has the same ServerID. The zero value is a server that does not say.
type ServerIdentity struct {
	ServerID        string `json:"server_id"`
	HostFingerprint string `json:"host_fingerprint"`
}

// Empty reports that the identity names nothing.
func (i ServerIdentity) Empty() bool { return i.ServerID == "" && i.HostFingerprint == "" }

// Matches reports whether both identities name the same server or the same machine: a non-empty
// ServerID or a non-empty HostFingerprint that both hold.
func (i ServerIdentity) Matches(other ServerIdentity) bool {
	return (i.ServerID != "" && i.ServerID == other.ServerID) ||
		(i.HostFingerprint != "" && i.HostFingerprint == other.HostFingerprint)
}

// NewServerIdentity returns a new random ServerID and this machine's HostFingerprint: a
// domain-separated SHA-256 of the machine id (/etc/machine-id, then /var/lib/dbus/machine-id), else
// of the host name, else empty. Neither value can be turned back into what it was made from.
func NewServerIdentity() ServerIdentity {
	var random [16]byte
	identity := ServerIdentity{HostFingerprint: hostFingerprint()}
	if _, err := rand.Read(random[:]); err == nil {
		identity.ServerID = hex.EncodeToString(random[:])
	}
	return identity
}

func hostFingerprint() string {
	for _, file := range machineIDFiles {
		if data, err := os.ReadFile(file); err == nil {
			if id := strings.TrimSpace(string(data)); id != "" {
				return fingerprintOf("machine-id:" + id)
			}
		}
	}
	if name, err := os.Hostname(); err == nil && strings.TrimSpace(name) != "" {
		return fingerprintOf("hostname:" + strings.TrimSpace(name))
	}
	return ""
}

func fingerprintOf(source string) string {
	sum := sha256.Sum256([]byte(hostFingerprintDomain + source))
	return hex.EncodeToString(sum[:])
}

// identityOfHeader reads the identity an answer's headers carry (empty when the server sent none).
func identityOfHeader(header http.Header) ServerIdentity {
	return ServerIdentity{
		ServerID:        safeText(header.Get(HeaderServerID), identityValueMax),
		HostFingerprint: safeText(header.Get(HeaderHostFingerprint), identityValueMax),
	}
}

// identityCache is the identity a client last saw of its remote, from a probe or from the headers of
// any successful answer.
type identityCache struct {
	identity ServerIdentity
	seen     time.Time
	set      bool
}

// noteIdentity records the identity of the server that just answered with success. A server without
// one (an older server) is recorded as empty, so a name that now reaches another server is not judged
// by the one it reached before.
func (c *Client) noteIdentity(identity ServerIdentity) {
	c.identityMu.Lock()
	c.identity = identityCache{identity: identity, seen: time.Now(), set: true}
	c.identityMu.Unlock()
}

// Identity is the remote server's identity, from the last one seen within the client's identity TTL,
// else from a probe (ProbeIdentity). ok is false when the server has none: an older server that does
// not know the route, or one that sends empty values. An error is a probe that failed (unreachable,
// timed out, refused); it is not remembered.
func (c *Client) Identity(ctx context.Context) (ServerIdentity, bool, error) {
	c.identityMu.Lock()
	cached := c.identity
	c.identityMu.Unlock()
	if cached.set && time.Since(cached.seen) < c.options.IdentityTTL {
		return cached.identity, !cached.identity.Empty(), nil
	}
	return c.ProbeIdentity(ctx)
}

// ProbeIdentity asks the remote for its identity now (GET identity), bounded by the client's identity
// timeout and never retried, and remembers the answer. A 404 is an older server without the route: ok
// is false and the error nil.
func (c *Client) ProbeIdentity(ctx context.Context) (ServerIdentity, bool, error) {
	probeCtx, cancel := context.WithTimeout(ctx, c.options.IdentityTimeout)
	defer cancel()
	var answer ServerIdentity
	err := c.Do(probeCtx, Request{Method: http.MethodGet, Path: apiPrefix + "identity", Control: true}, &answer)
	var failure *Error
	switch {
	case err == nil:
	case errors.As(err, &failure) && failure.Status == http.StatusNotFound:
		answer = ServerIdentity{}
	default:
		return ServerIdentity{}, false, err
	}
	answer = ServerIdentity{ServerID: safeText(answer.ServerID, identityValueMax), HostFingerprint: safeText(answer.HostFingerprint, identityValueMax)}
	c.noteIdentity(answer)
	return answer, !answer.Empty(), nil
}

// LocalIdentity is the identity of the server this hub belongs to (empty when it has none).
func (h *Hub) LocalIdentity() ServerIdentity {
	if h == nil {
		return ServerIdentity{}
	}
	return h.identity
}

// LocalIdentity is the hub's LocalIdentity.
func (d *Directory) LocalIdentity() ServerIdentity {
	if d == nil {
		return ServerIdentity{}
	}
	return d.hub.LocalIdentity()
}

// SameHost reports whether entry's server is this server or runs on this machine, by the identity it
// gives (Client.Identity) against the hub's own. known is false when either side has no identity (a hub
// without one, an older server): same is then false and says nothing. err is a probe that failed, which
// says nothing either. It complements Entry.SameHost, which judges the address alone.
func (d *Directory) SameHost(ctx context.Context, entry Entry) (same, known bool, err error) {
	local := d.LocalIdentity()
	if local.Empty() {
		return false, false, nil
	}
	client, err := d.ClientFor(entry)
	if err != nil {
		return false, false, err
	}
	identity, ok, err := client.Identity(ctx)
	if err != nil || !ok {
		return false, false, err
	}
	return local.Matches(identity), true, nil
}
