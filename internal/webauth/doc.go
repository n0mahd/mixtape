// Package webauth implements Mixtape Hub's self-contained pure-Go web
// infrastructure: WebAuthn passkey ceremonies and legacy webauthn-rs 0.6
// passkeys.json persistence, sessions, BREACH-safe masked CSRF tokens,
// single-use fresh-tap confirmation grants, desktop/iOS browser handoffs,
// CLI/setup/pairing/machine tokens with atomic 0600 JSON storage, BREACH-gated
// HTTP compression and security headers, pure-Go ISO/IEC 18004 QR SVG
// rendering, bounded SSE broadcasters (/api/events and /ui/events), and the
// fail-closed Hub self-updater.
package webauth
