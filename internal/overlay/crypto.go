//go:build unix

package overlay

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Identity holds the persistent FIPS 204 ML-DSA-44 signing identity plus
// a per-process UUIDv4 instance ID and ephemeral 32-byte CSPRNG API bearer token.
// All secret material is redacted via value-receiver String/GoString/MarshalJSON/MarshalText.
type Identity struct {
	signer   *crypto.T3OverlaySigner
	instance string
	apiToken SecretToken
}

// String implements fmt.Stringer and redacts secret key and token material.
func (id Identity) String() string {
	fp := ""
	if id.signer != nil {
		fp = id.signer.Fingerprint()
	}
	return fmt.Sprintf("Identity{fingerprint:%q instance:%q apiToken:<redacted>}", fp, id.instance)
}

// GoString implements fmt.GoStringer and redacts secret key and token material.
func (id Identity) GoString() string {
	return id.String()
}

// MarshalJSON always refuses to serialize Identity.
func (id Identity) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText always refuses to serialize Identity.
func (id Identity) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// LoadOrCreateIdentity loads the persistent 32-byte ML-DSA-44 seed from keyPath, or
// generates and persists a fresh one atomically with mode 0600 in a 0700 parent directory.
// Refuses symlinks and non-regular files, and tightens existing regular files to mode 0600.
func LoadOrCreateIdentity(keyPath string) (*Identity, error) {
	seed, err := loadOrCreateSeed(keyPath)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	return NewIdentityFromSeed(seed)
}

// LoadExistingPublic reads an existing ML-DSA-44 seed from keyPath without creating or
// modifying disk state, returning (publicKeyB64URL, fingerprint, true, nil) if present.
func LoadExistingPublic(keyPath string) (pubB64URL, fingerprint string, exists bool, err error) {
	seed, found, err := readExistingSeed(keyPath)
	if err != nil || !found {
		return "", "", found, err
	}
	defer clear(seed)
	signer, err := crypto.NewT3OverlaySignerFromSeed(seed)
	if err != nil {
		return "", "", false, err
	}
	defer signer.Zero()
	return signer.PublicKeyB64URL(), signer.Fingerprint(), true, nil
}

// NewIdentityFromSeed derives an Identity from a 32-byte ML-DSA-44 seed with a
// fresh UUIDv4 instance ID and ephemeral 32-byte CSPRNG API bearer token.
func NewIdentityFromSeed(seed []byte) (*Identity, error) {
	return NewIdentityFromSeedWithInstance(seed, "")
}

// NewIdentityFromSeedWithInstance derives an Identity from a 32-byte ML-DSA-44 seed
// using an explicit instance ID when non-empty (useful for deterministic parity tests).
func NewIdentityFromSeedWithInstance(seed []byte, instance string) (*Identity, error) {
	signer, err := crypto.NewT3OverlaySignerFromSeed(seed)
	if err != nil {
		return nil, err
	}
	if instance == "" {
		instance, err = freshUUIDv4()
		if err != nil {
			signer.Zero()
			return nil, err
		}
	}
	tok, err := freshAPIToken()
	if err != nil {
		signer.Zero()
		return nil, err
	}
	return &Identity{
		signer:   signer,
		instance: instance,
		apiToken: tok,
	}, nil
}

// PublicKeyB64URL returns the unpadded base64url DER SPKI (x-t3code-frontend-key).
func (id *Identity) PublicKeyB64URL() string {
	if id == nil || id.signer == nil {
		return ""
	}
	return id.signer.PublicKeyB64URL()
}

// Fingerprint returns the 24-hex grouped fingerprint displayed by T3 Desktop.
func (id *Identity) Fingerprint() string {
	if id == nil || id.signer == nil {
		return ""
	}
	return id.signer.Fingerprint()
}

// Instance returns the per-process UUIDv4 echoed in x-t3code-desktop-frontend.
func (id *Identity) Instance() string {
	if id == nil {
		return ""
	}
	return id.instance
}

// APIToken returns the redacted ephemeral bearer token wrapper.
func (id *Identity) APIToken() SecretToken {
	if id == nil {
		return SecretToken{}
	}
	return id.apiToken
}

// VerifyAPIToken performs a constant-time check against the ephemeral per-process API bearer token.
func (id *Identity) VerifyAPIToken(candidate string) bool {
	if id == nil || id.apiToken.IsEmpty() {
		return false
	}
	return sameSecret([]byte(candidate), id.apiToken.Bytes())
}

// SignHandshake signs the /@t3code/desktop-frontend handshake proof using deterministic
// pure FIPS 204 ML-DSA-44 (matching Rust and testdata/go-parity/t3_overlay.json byte-for-byte).
func (id *Identity) SignHandshake(challenge string) (string, error) {
	if id == nil || id.signer == nil {
		return "", errors.New("overlay identity is uninitialized")
	}
	payload, err := crypto.T3HandshakeProofPayload(challenge, id.instance)
	if err != nil {
		return "", err
	}
	return id.signer.SignDeterministic(payload)
}

// SignResponse signs a proxied response proof using deterministic pure FIPS 204 ML-DSA-44.
func (id *Identity) SignResponse(challenge, rawURL string, status uint16, contentType string, body []byte) (string, error) {
	if id == nil || id.signer == nil {
		return "", errors.New("overlay identity is uninitialized")
	}
	digest := crypto.SHA256Hex(body)
	payload, err := crypto.T3ResponseProofPayload(challenge, id.instance, rawURL, status, contentType, digest)
	if err != nil {
		return "", err
	}
	return id.signer.SignDeterministic(payload)
}

// Zero clears all secret key and token material from memory.
func (id *Identity) Zero() {
	if id == nil {
		return
	}
	if id.signer != nil {
		id.signer.Zero()
		id.signer = nil
	}
	id.apiToken.Zero()
}

func sameSecret(a, b []byte) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare(a, b) == 1
}

func readExistingSeed(path string) ([]byte, bool, error) {
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, false, fmt.Errorf("refusing to load overlay signing key %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("couldn't inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("%s is a symlink; refusing to load overlay signing key", path)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file; refusing to load overlay signing key", path)
	}
	bytes, err := safefs.ReadBoundedRegular(path, crypto.T3OverlaySeedLen)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return nil, false, fmt.Errorf("%s exceeds %d-byte ML-DSA-44 seed length", path, crypto.T3OverlaySeedLen)
		}
		return nil, false, fmt.Errorf("couldn't read %s: %w", path, err)
	}
	if len(bytes) != crypto.T3OverlaySeedLen {
		clear(bytes)
		return nil, false, fmt.Errorf("%s has %d bytes, expected %d-byte ML-DSA-44 seed", path, len(bytes), crypto.T3OverlaySeedLen)
	}
	return bytes, true, nil
}

func loadOrCreateSeed(path string) ([]byte, error) {
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, fmt.Errorf("refusing to load overlay signing key %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink; refusing to load overlay signing key", path)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file; refusing to load overlay signing key", path)
		}
		if info.Mode().Perm()&0o077 != 0 {
			if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
				return nil, fmt.Errorf("couldn't tighten permissions on %s to 0600: %w", path, chmodErr)
			}
		}
		bytes, errRead := safefs.ReadBoundedRegular(path, crypto.T3OverlaySeedLen)
		if errRead != nil {
			return nil, fmt.Errorf("couldn't read %s: %w", path, errRead)
		}
		if len(bytes) != crypto.T3OverlaySeedLen {
			clear(bytes)
			return nil, fmt.Errorf("%s has %d bytes, expected %d-byte ML-DSA-44 seed", path, len(bytes), crypto.T3OverlaySeedLen)
		}
		return bytes, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("couldn't inspect %s: %w", path, err)
	}

	seed := make([]byte, crypto.T3OverlaySeedLen)
	if _, randErr := io.ReadFull(rand.Reader, seed); randErr != nil {
		clear(seed)
		return nil, fmt.Errorf("OS randomness unavailable: %w", randErr)
	}
	if dirErr := ensurePrivateDir(filepath.Dir(path), 0o700); dirErr != nil {
		clear(seed)
		return nil, dirErr
	}
	if writeErr := safefs.WriteAtomicPath(path, seed, 0o600); writeErr != nil {
		clear(seed)
		return nil, fmt.Errorf("couldn't write %s: %w", path, writeErr)
	}
	return seed, nil
}

func freshAPIToken() (SecretToken, error) {
	raw := make([]byte, 32)
	defer clear(raw)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return SecretToken{}, fmt.Errorf("OS randomness unavailable: %w", err)
	}
	return NewSecretToken(crypto.EncodeBase64URL(raw)), nil
}

func freshUUIDv4() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", fmt.Errorf("OS randomness unavailable: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
