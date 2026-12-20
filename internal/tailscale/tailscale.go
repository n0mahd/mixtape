// Package tailscale determines who an HTTP request to the hub is from when
// `tailscale serve` fronts the hub's Unix domain socket.
//
// `tailscale serve` strips any client-supplied Tailscale-User-Login header and
// sets the login of the tailnet peer it is proxying for. Because any local
// process able to open the Unix socket could send the same HTTP bytes, this
// package trusts Tailscale-User-Login strictly when the kernel reports via
// SO_PEERCRED (Linux) or LOCAL_PEERCRED (macOS) that the connecting process
// belongs to tailscaled's UID (default 0 / root). TCP connections, unknown
// peers, wrong UIDs, Funnel requests, duplicate headers, and empty logins all
// fail closed.
package tailscale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

const (
	// LoginHeader is the HTTP header tailscale serve sets with the tailnet peer's login.
	LoginHeader = "Tailscale-User-Login"
	// FunnelHeader is the HTTP header tailscale serve sets on public Funnel traffic.
	FunnelHeader = "Tailscale-Funnel-Request"
	// DefaultServeUID is tailscaled's default user ID (root).
	DefaultServeUID uint32 = 0
)

// Sentinel errors explaining why a request has no trusted Tailscale login.
var (
	// ErrNotTailscaled reports that the connection did not come from tailscaled's UID
	// (including TCP connections or peers whose UID could not be queried from the kernel).
	ErrNotTailscaled = errors.New("connection did not come from tailscaled's user")
	// ErrFunnel reports that the request arrived through Tailscale Funnel from the public internet.
	ErrFunnel = errors.New("request arrived through Tailscale Funnel")
	// ErrNoLogin reports a missing, empty, whitespace-only, or malformed Tailscale-User-Login header.
	ErrNoLogin = errors.New("request has no valid Tailscale-User-Login header")
	// ErrSeveralLogins reports multiple Tailscale-User-Login headers on the same request.
	ErrSeveralLogins = errors.New("request carries multiple Tailscale-User-Login headers")
)

// NotTailscaledError records the observed peer UID (if any) when a connection
// fails the tailscaled UID check.
type NotTailscaledError struct {
	UID    uint32
	HasUID bool
}

func (e *NotTailscaledError) Error() string {
	if e.HasUID {
		return fmt.Sprintf("%s (peer uid %d)", ErrNotTailscaled.Error(), e.UID)
	}
	return fmt.Sprintf("%s (peer uid unknown)", ErrNotTailscaled.Error())
}

// Unwrap returns ErrNotTailscaled for errors.Is matching.
func (e *NotTailscaledError) Unwrap() error {
	return ErrNotTailscaled
}

// Peer describes the OS user ID at the other end of a Unix socket connection,
// as reported by the kernel.
type Peer struct {
	uid    uint32
	hasUID bool
}

// PeerWithUID constructs a Peer carrying uid (useful in unit tests).
func PeerWithUID(uid uint32) Peer {
	return Peer{uid: uid, hasUID: true}
}

// UID returns the connecting process's user ID and whether the kernel reported one.
func (p Peer) UID() (uint32, bool) {
	return p.uid, p.hasUID
}

type peerContextKey struct{}

// PeerUID extracts the connecting process's user ID from conn using kernel
// Unix domain socket peer credentials (SO_PEERCRED on Linux, LOCAL_PEERCRED on
// macOS). Any non-Unix connection (such as TCP) or unsupported platform fails
// closed with (0, false).
func PeerUID(conn net.Conn) (uint32, bool) {
	uc, ok := conn.(*net.UnixConn)
	if !ok || uc == nil {
		return 0, false
	}
	return peerUIDFromUnixConn(uc)
}

// ConnContext is an http.Server.ConnContext hook that extracts kernel peer
// credentials from each accepted connection and attaches them to the request
// context. Non-Unix connections attach an empty (unauthenticated) Peer so
// downstream checks fail closed.
func ConnContext(ctx context.Context, conn net.Conn) context.Context {
	uid, ok := PeerUID(conn)
	return ContextWithPeer(ctx, Peer{uid: uid, hasUID: ok})
}

// ContextWithPeer returns a derived context carrying peer.
func ContextWithPeer(ctx context.Context, peer Peer) context.Context {
	return context.WithValue(ctx, peerContextKey{}, peer)
}

// PeerFromContext extracts the Peer attached by ConnContext or ContextWithPeer.
func PeerFromContext(ctx context.Context) (Peer, bool) {
	if ctx == nil {
		return Peer{}, false
	}
	peer, ok := ctx.Value(peerContextKey{}).(Peer)
	return peer, ok
}

// PeerUIDFromContext returns the kernel peer UID attached to ctx, or (0, false)
// if absent or unknown.
func PeerUIDFromContext(ctx context.Context) (uint32, bool) {
	peer, ok := PeerFromContext(ctx)
	if !ok {
		return 0, false
	}
	return peer.UID()
}

// Serve verifies incoming requests against the UID that tailscaled runs as.
type Serve struct {
	uid uint32
}

// NewServe returns a Serve verifier trusting Unix socket peers running as uid.
func NewServe(uid uint32) Serve {
	return Serve{uid: uid}
}

// DefaultServe returns a Serve verifier trusting DefaultServeUID (0 / root).
func DefaultServe() Serve {
	return NewServe(DefaultServeUID)
}

// UID returns the user ID whose connections are trusted.
func (s Serve) UID() uint32 {
	return s.uid
}

// Login extracts the trusted Tailscale login from r using the peer UID stored
// on r.Context() by ConnContext.
func (s Serve) Login(r *http.Request) (string, error) {
	if r == nil {
		return "", &NotTailscaledError{}
	}
	uid, hasUID := PeerUIDFromContext(r.Context())
	return ExtractLogin(r, uid, hasUID, s.uid)
}

// LoginWithPeer extracts the trusted Tailscale login from r using an explicit Peer.
func (s Serve) LoginWithPeer(r *http.Request, peer Peer) (string, error) {
	uid, hasUID := peer.UID()
	return ExtractLogin(r, uid, hasUID, s.uid)
}

// ExtractLogin validates peer credentials and HTTP headers and returns the
// Tailscale user login when the request came from serveUID over a Unix socket.
//
// Security invariants (fail-closed):
//   - Trusts Tailscale-User-Login ONLY when hasPeerUID && peerUID == serveUID.
//   - Rejects ANY request containing Tailscale-Funnel-Request (even if empty).
//   - Rejects multiple Tailscale-User-Login headers.
//   - Rejects missing, empty, whitespace-only, or non-ASCII/control-byte logins
//     (allowing only 0x09, 0x20, and 0x21..=0x7E, matching Rust HeaderValue::to_str()).
func ExtractLogin(r *http.Request, peerUID uint32, hasPeerUID bool, serveUID uint32) (string, error) {
	if !hasPeerUID || peerUID != serveUID {
		return "", &NotTailscaledError{UID: peerUID, HasUID: hasPeerUID}
	}
	if r == nil || r.Header == nil {
		return "", ErrNoLogin
	}

	var logins []string
	for key, vals := range r.Header {
		if strings.EqualFold(key, FunnelHeader) {
			return "", ErrFunnel
		}
		if strings.EqualFold(key, LoginHeader) {
			logins = append(logins, vals...)
		}
	}

	if len(logins) == 0 {
		return "", ErrNoLogin
	}
	if len(logins) > 1 {
		return "", ErrSeveralLogins
	}

	login := logins[0]
	if !isValidLoginHeader(login) {
		return "", ErrNoLogin
	}
	return login, nil
}

// isValidLoginHeader checks that the login value is non-empty, not whitespace-only,
// and contains only printable ASCII bytes (0x20..=0x7E) or horizontal tab (matching
// Rust http::HeaderValue::to_str while also rejecting blank/whitespace-only logins).
func isValidLoginHeader(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < 0x20 && b != '\t') || b >= 0x7f {
			return false
		}
	}
	return true
}
