// Package core holds Mixtape's pure domain types, wire rules, and hexagonal ports.
//
// This package must remain free of filesystem, network, process, and framework I/O
// (enforced by depguard in .golangci.yml, mirroring crates/mixtape-core's dependency allowlist).
package core

// KeyAlg identifies a supported release or delegation signing algorithm.
type KeyAlg uint8

const (
	// KeyAlgES256 is WebAuthn P-256 ECDSA (COSE -7).
	KeyAlgES256 KeyAlg = iota + 1
	// KeyAlgEdDSA is classical Ed25519 (COSE -8).
	KeyAlgEdDSA
	// KeyAlgEd25519MLDSA87 is hybrid Ed25519 + FIPS 204 ML-DSA-87.
	KeyAlgEd25519MLDSA87
)

// WireName returns the canonical wire string for a signing algorithm.
func (a KeyAlg) WireName() string {
	switch a {
	case KeyAlgES256:
		return "es256"
	case KeyAlgEdDSA:
		return "eddsa"
	case KeyAlgEd25519MLDSA87:
		return "ed25519+ml-dsa-87"
	}
	return ""
}

// ReleaseSigner is a sealed sum type describing how a release was authorized.
//
//sumtype:decl
type ReleaseSigner interface {
	isReleaseSigner()
}

// OwnerPasskeySigner indicates direct authorization by an enrolled owner passkey.
type OwnerPasskeySigner struct {
	KeyID string
}

func (OwnerPasskeySigner) isReleaseSigner() {}

// DelegatedKeySigner indicates authorization by an owner-delegated background sync key.
type DelegatedKeySigner struct {
	Algorithm KeyAlg
}

func (DelegatedKeySigner) isReleaseSigner() {}

// SignerSummary returns a stable human-readable summary for a sealed ReleaseSigner.
func SignerSummary(s ReleaseSigner) string {
	switch v := s.(type) {
	case OwnerPasskeySigner:
		return "owner:" + v.KeyID
	case DelegatedKeySigner:
		return "delegated:" + v.Algorithm.WireName()
	default:
		return ""
	}
}

// OptionalLabel safely dereferences an optional label pointer with a fallback.
func OptionalLabel(label *string, fallback string) string {
	if label == nil || *label == "" {
		return fallback
	}
	return *label
}
