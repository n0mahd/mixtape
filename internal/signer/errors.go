//go:build unix

package signer

import "errors"

// Sentinel errors matching crates/mixtape-signer/src/lib.rs and
// crates/mixtape-web/src/delegation.rs.
var (
	// ErrOrigin reports that the hub's public address cannot be used as a WebAuthn origin/RP.
	ErrOrigin = errors.New("the hub's public address isn't usable for passkeys")
	// ErrCeremony reports a failed WebAuthn registration or authentication ceremony.
	ErrCeremony = errors.New("the passkey check failed")
	// ErrStore reports a filesystem or serialization error reading/writing signer state.
	ErrStore = errors.New("can't read or write the passkey file")
	// ErrUnknownKey reports that no enrolled passkey matches the given credential ID.
	ErrUnknownKey = errors.New("no passkey with that id")
	// ErrLastKey reports an attempt to remove the final enrolled passkey.
	ErrLastKey = errors.New("the last passkey can't be removed, or nobody could sign in")
	// ErrCantSign reports an authenticator key algorithm that cannot sign updates (not ES256 or Ed25519).
	ErrCantSign = errors.New("this passkey can't sign updates; add a passkey that can sign (ES256 or Ed25519)")
	// ErrDuplicateKey reports an attempt to enrol a credential ID already in the store.
	ErrDuplicateKey = errors.New("passkey credential is already enrolled")
	// ErrSignCountReplay reports a non-increasing non-zero authenticator signature counter.
	ErrSignCountReplay = errors.New("passkey signature counter did not advance; it may have been cloned")
	// ErrInsecurePermissions reports a private key or state file readable by group or others.
	ErrInsecurePermissions = errors.New("refusing group- or world-readable secret file (expected mode 0600)")
	// ErrCeremonyExpired reports an unknown, expired, or wrong-session delegation ceremony.
	ErrCeremonyExpired = errors.New("delegation ceremony is unknown, expired, or belongs to another session")
	// ErrDelegationRefused reports a passkey assertion that failed delegation verification.
	ErrDelegationRefused = errors.New("delegation passkey assertion was refused")
	// ErrNoActiveDelegation reports that no live delegation is active to sign a release.
	ErrNoActiveDelegation = errors.New("no active delegation is available to sign")
	// ErrSecretSerialization reports an attempt to marshal secret material to JSON or text.
	ErrSecretSerialization = errors.New("refusing to serialize secret material")
)
