package webauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

// ErrSecretSerialization is returned when code attempts to marshal a redacted
// secret value (session token, CSRF token, handoff secret, pairing code, or
// challenge) to JSON or text.
var ErrSecretSerialization = errors.New("webauth: refusing to serialize secret value")

// SecretString wraps sensitive string material (tokens, session IDs, CSRF
// secrets, poll secrets, approval IDs, and one-time codes) so it never leaks
// through fmt formatting, logs, JSON, or text marshaling.
//
// All redaction methods use value receivers so both SecretString and
// *SecretString values are redacted everywhere.
type SecretString struct {
	raw string
}

// NewSecretString wraps s in a redacted SecretString.
func NewSecretString(s string) SecretString {
	return SecretString{raw: s}
}

// Expose returns the underlying secret string. Callers must never log or
// serialize the returned value.
func (s SecretString) Expose() string {
	return s.raw
}

// IsEmpty reports whether the wrapped secret is empty.
func (s SecretString) IsEmpty() bool {
	return s.raw == ""
}

// Equal compares s with other in constant time.
func (s SecretString) Equal(other SecretString) bool {
	return SameSecret(s.raw, other.raw)
}

// String implements fmt.Stringer and always redacts secret material.
func (s SecretString) String() string {
	return "<redacted>"
}

// GoString implements fmt.GoStringer and always redacts secret material.
func (s SecretString) GoString() string {
	return "webauth.SecretString(<redacted>)"
}

// MarshalJSON refuses to serialize secret material.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// MarshalText refuses to serialize secret material.
func (s SecretString) MarshalText() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// Token returns a fresh 256-bit cryptographically random lowercase hex token
// (64 hex characters), matching Mixtape's 64-hex token wire format.
func Token() string {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("webauth: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf[:])
}

// TokenSecret returns a fresh 256-bit cryptographically random token wrapped
// in a redacted SecretString.
func TokenSecret() SecretString {
	return NewSecretString(Token())
}

// RandomBytes returns n cryptographically random bytes.
func RandomBytes(n int) []byte {
	out := make([]byte, n)
	if _, err := rand.Read(out); err != nil {
		panic("webauth: crypto/rand failed: " + err.Error())
	}
	return out
}

// SHA256Hex returns the lowercase 64-character hex SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SameSecret compares two secret strings in constant time without
// short-circuiting on the first differing byte.
func SameSecret(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// IsHex64 reports whether s is exactly 64 ASCII hexadecimal characters.
func IsHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		if !ok {
			return false
		}
	}
	return true
}

// secretBytes decodes a lowercase-hex secret into raw bytes (32 bytes for a
// 64-hex token) or falls back to the raw string bytes, matching Rust's
// auth::secret_bytes.
func secretBytes(secret string) []byte {
	if len(secret)%2 == 0 {
		decoded := make([]byte, len(secret)/2)
		allLowerHex := true
		for i := 0; i < len(secret); i += 2 {
			hi, okHi := lowerHexNibble(secret[i])
			lo, okLo := lowerHexNibble(secret[i+1])
			if !okHi || !okLo {
				allLowerHex = false
				break
			}
			decoded[i/2] = (hi << 4) | lo
		}
		if allLowerHex {
			return decoded
		}
	}
	return []byte(secret)
}

func lowerHexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	default:
		return 0, false
	}
}

// MaskCSRF produces a fresh per-response BREACH-safe masked CSRF token:
// base64url(pad || (pad XOR secretBytes(secret))).
func MaskCSRF(secret string) string {
	raw := secretBytes(secret)
	out := make([]byte, len(raw)*2)
	if _, err := rand.Read(out[:len(raw)]); err != nil {
		return secret
	}
	for i := range raw {
		out[len(raw)+i] = out[i] ^ raw[i]
	}
	return mcrypto.EncodeBase64URL(out)
}

// CSRFMatches reports whether presented matches secret in either masked form
// (produced by MaskCSRF) or plain form, using constant-time comparisons.
func CSRFMatches(secret, presented string) bool {
	if presented == "" || secret == "" {
		return false
	}
	raw := secretBytes(secret)
	if masked, err := mcrypto.DecodeBase64URLStrict(presented); err == nil && len(masked) == len(raw)*2 {
		pad := masked[:len(raw)]
		xored := masked[len(raw):]
		unmasked := make([]byte, len(raw))
		for i := range raw {
			unmasked[i] = pad[i] ^ xored[i]
		}
		return subtle.ConstantTimeCompare(unmasked, raw) == 1
	}
	return SameSecret(secret, presented)
}
