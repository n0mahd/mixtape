//go:build unix

// Package signer implements Mixtape's passkey store, one-time setup links and
// pairing codes, and hybrid Ed25519 + ML-DSA-87 delegated release signer with
// full on-disk and wire parity with Mixtape's Rust mixtape-signer and
// mixtape-web delegation modules.
//
// All private state files (passkeys.json, setup-links.json, pairing-codes.json,
// delegation.json, delegation-revoked.json) are stored atomically with mode
// 0600 inside a 0700 directory via internal/safefs, refusing symlink traversal
// and group/world-readable secret files. Secret values and signing seeds are
// redacted on formatting and marshaling (using value receivers) and zeroed on
// close, revoke, expiry, or error.
package signer
