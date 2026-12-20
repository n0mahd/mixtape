//go:build unix

// Package relay implements Mixtape's pure-stdlib RFC 6455 multiplexed WebSocket
// reverse-tunnel transport, self-hostable `mxtp relay` server, hub outbound
// relay connector, and supervised Cloudflare Tunnel (`cloudflared`) adapter
// with 100% wire and security parity with crates/mixtape-hub/src/{tunnel_ws,relay,tunnel}.rs.
//
// Security invariants preserved verbatim:
//   - Constant-time SHA-256 token verification bound to an exact subdomain slug
//   - Value-receiver secret redaction and explicit buffer zeroing for tunnel tokens
//   - Strict RFC 6455 frame-size (256 KiB), fragment (64), and header (64 KiB) caps
//   - Per-hub concurrent stream cap (128), per-stream bounded buffers, non-blocking
//     shared reader dispatch (slow-client isolation), read/write deadlines, and
//     zero goroutine leaks on disconnect or Close
//   - Hop-by-hop, Connection-nominated, and proxy/Tailscale identity header stripping
//   - Symlink-refusing O_NOFOLLOW 0600 token file loading; cloudflared tokens
//     passed strictly via TUNNEL_TOKEN env (never CLI argv) with bounded output
//     capture and clean process reap on shutdown
package relay
