//go:build unix

package signer

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	privateDirMode  os.FileMode = 0o700
	privateFileMode os.FileMode = 0o600
	maxStateFileLen int64       = 4 * 1024 * 1024
)

// SecretToken holds a one-time setup link token or pairing code. Value
// receivers guarantee that formatting or marshaling by value or pointer never
// leaks the token.
type SecretToken struct {
	raw *mcrypto.SecretBytes
}

// NewSecretToken wraps a copy of token in a redacted SecretToken.
func NewSecretToken(token string) SecretToken {
	return SecretToken{raw: mcrypto.NewSecretBytes([]byte(token))}
}

// Expose returns the raw token string. Callers must not log or persist it.
func (t SecretToken) Expose() string {
	if t.raw == nil {
		return ""
	}
	return string(t.raw.Bytes())
}

// Len returns the byte length of the held token.
func (t SecretToken) Len() int {
	if t.raw == nil {
		return 0
	}
	return t.raw.Len()
}

// Zero clears the underlying token bytes from memory.
func (t *SecretToken) Zero() {
	if t == nil {
		return
	}
	if t.raw != nil {
		t.raw.Zero()
		t.raw = nil
	}
}

// String implements fmt.Stringer with a value receiver so SecretToken never
// leaks in logs or formatted errors.
func (t SecretToken) String() string {
	return "<redacted>"
}

// GoString implements fmt.GoStringer with a value receiver.
func (t SecretToken) GoString() string {
	return "signer.SecretToken(<redacted>)"
}

// MarshalJSON refuses serialization of SecretToken by value or pointer.
func (t SecretToken) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// MarshalText refuses serialization of SecretToken by value or pointer.
func (t SecretToken) MarshalText() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// HybridKeypair wraps an ephemeral hybrid Ed25519 + FIPS 204 ML-DSA-87 signing
// keypair with value-receiver redaction so formatting or marshaling by value or
// pointer can never expose private seeds.
type HybridKeypair struct {
	edSeed *mcrypto.SecretBytes
	pqSeed *mcrypto.SecretBytes
	inner  *mcrypto.HybridReleaseKeypair
}

// GenerateHybridKeypair generates a fresh OS-CSPRNG hybrid Ed25519 + ML-DSA-87
// signing keypair.
func GenerateHybridKeypair() (*HybridKeypair, error) {
	edSeed := make([]byte, 32)
	defer clear(edSeed)
	if _, err := io.ReadFull(rand.Reader, edSeed); err != nil {
		return nil, fmt.Errorf("OS randomness unavailable: %w", err)
	}
	pqSeed := make([]byte, 32)
	defer clear(pqSeed)
	if _, err := io.ReadFull(rand.Reader, pqSeed); err != nil {
		return nil, fmt.Errorf("OS randomness unavailable: %w", err)
	}
	return HybridKeypairFromSeeds(edSeed, pqSeed)
}

// HybridKeypairFromSeeds derives a hybrid Ed25519 + ML-DSA-87 signing keypair
// from 32-byte Ed25519 and 32-byte ML-DSA-87 seeds.
func HybridKeypairFromSeeds(ed25519Seed, mldsa87Seed []byte) (*HybridKeypair, error) {
	inner, err := mcrypto.HybridReleaseKeypairFromSeeds(ed25519Seed, mldsa87Seed)
	if err != nil {
		return nil, err
	}
	return &HybridKeypair{
		edSeed: mcrypto.NewSecretBytes(ed25519Seed),
		pqSeed: mcrypto.NewSecretBytes(mldsa87Seed),
		inner:  inner,
	}, nil
}

// PublicKeyBytes returns a copy of the 2624-byte hybrid public key.
func (k *HybridKeypair) PublicKeyBytes() []byte {
	if k == nil || k.inner == nil {
		return nil
	}
	return k.inner.PublicKeyBytes()
}

// PublicKeyB64URL returns the unpadded base64url encoding of the 2624-byte hybrid public key.
func (k *HybridKeypair) PublicKeyB64URL() string {
	if k == nil || k.inner == nil {
		return ""
	}
	return k.inner.PublicKeyB64URL()
}

// Sign signs msg with Ed25519 and hedged FIPS 204 ML-DSA-87 (context "mixtape-release-v1").
func (k *HybridKeypair) Sign(msg []byte) ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, ErrNoActiveDelegation
	}
	return k.inner.Sign(msg)
}

// SignDeterministic signs msg with Ed25519 and deterministic FIPS 204 ML-DSA-87
// (context "mixtape-release-v1"), matching Rust's sign_deterministic byte-for-byte.
func (k *HybridKeypair) SignDeterministic(msg []byte) ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, ErrNoActiveDelegation
	}
	return k.inner.SignDeterministic(msg)
}

// Zero clears all secret seed and expanded key material from memory.
func (k *HybridKeypair) Zero() {
	if k == nil {
		return
	}
	if k.edSeed != nil {
		k.edSeed.Zero()
		k.edSeed = nil
	}
	if k.pqSeed != nil {
		k.pqSeed.Zero()
		k.pqSeed = nil
	}
	if k.inner != nil {
		k.inner.Zero()
		k.inner = nil
	}
}

// String implements fmt.Stringer with a value receiver to redact key material.
func (k HybridKeypair) String() string {
	return "<redacted>"
}

// GoString implements fmt.GoStringer with a value receiver.
func (k HybridKeypair) GoString() string {
	return "signer.HybridKeypair(<redacted>)"
}

// MarshalJSON refuses serialization of HybridKeypair by value or pointer.
func (k HybridKeypair) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// MarshalText refuses serialization of HybridKeypair by value or pointer.
func (k HybridKeypair) MarshalText() ([]byte, error) {
	return nil, ErrSecretSerialization
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func constantTimeEqualString(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ensurePrivateDir creates dir (0700) without traversing symlinks and enforces
// 0700 permissions on existing directories.
func ensurePrivateDir(dir string) (*safefs.Root, error) {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	if err := os.MkdirAll(dir, privateDirMode); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	// #nosec G302 -- privateDirMode is 0700 (owner-only directory permissions)
	if err := os.Chmod(dir, privateDirMode); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStore, err)
	}
	return root, nil
}

// readPrivateFile reads a regular 0600 file inside root, refusing symlinks,
// non-regular files, group/world-readable permissions, and oversized files.
func readPrivateFile(root *safefs.Root, name string, maxBytes int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s", safefs.ErrSymlink, name)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", safefs.ErrNotRegular, name)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %04o", ErrInsecurePermissions, name, perm)
	}
	return root.ReadFileCapped(name, maxBytes)
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		clear(buf)
		return nil, fmt.Errorf("OS randomness unavailable: %w", err)
	}
	return buf, nil
}

func newUUIDv4() (string, error) {
	b, err := randomBytes(16)
	if err != nil {
		return "", err
	}
	defer clear(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
