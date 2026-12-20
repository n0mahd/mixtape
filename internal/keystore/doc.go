//go:build unix

// Package keystore implements the hub's age-encrypted keystore and opaque
// cookie vault with 100% on-disk parity with Mixtape's Rust mixtape-keystore.
//
// Each key is stored as its own age file, <state>/keystore/<name>.age (mode
// 0600 inside a 0700 folder), encrypted to the hub's hybrid post-quantum
// (ML-KEM-768 + X25519, age1pq1…) identity in <state>/keystore/identity.txt
// (mode 0600, created lazily on first write or eagerly via OpenOrInit).
// Existing legacy X25519 (age1…) identities are loaded and decrypted
// transparently and upgraded in place via a crash-safe, flock-serialized
// 3-phase migration (UpgradeToPQ / UpgradeToPQWithVaults).
//
// Secret values are returned exclusively as *crypto.SecretBytes and never
// appear in error messages. Vault entries live in their own 0700 folder under
// 32-lowercase-hex hashed filenames and are strictly excluded from keystore
// backup exports.
package keystore
