// Package crypto implements pure-Go cryptographic and wire-format parity with
// Mixtape's Rust crates across releases, T3 overlay signing, age keystores,
// WebAuthn / passkeys, desktop vaults, and artifact share links.
package crypto

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// ErrSecretSerialization is returned when code attempts to serialize a
// SecretBytes value to JSON or text.
var ErrSecretSerialization = errors.New("refusing to serialize secret bytes")

// SecretBytes holds sensitive byte material that is redacted in formatted
// output, refuses JSON/text serialization, and can be explicitly zeroed.
type SecretBytes struct {
	data []byte
}

// NewSecretBytes wraps a copy of raw in a SecretBytes value.
func NewSecretBytes(raw []byte) *SecretBytes {
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return &SecretBytes{data: cp}
}

// AdoptSecretBytes takes ownership of raw without copying; the caller must not
// retain or reuse raw after calling this function.
func AdoptSecretBytes(raw []byte) *SecretBytes {
	return &SecretBytes{data: raw}
}

// Bytes returns the underlying secret byte slice. Callers must not log or
// serialize the returned bytes.
func (s *SecretBytes) Bytes() []byte {
	if s == nil {
		return nil
	}
	return s.data
}

// Len returns the number of secret bytes held.
func (s *SecretBytes) Len() int {
	if s == nil {
		return 0
	}
	return len(s.data)
}

// Zero overwrites the underlying secret buffer with zeros and releases the
// slice reference.
func (s *SecretBytes) Zero() {
	if s == nil {
		return
	}
	clear(s.data)
	s.data = nil
}

// String implements fmt.Stringer and always redacts secret material.
func (s *SecretBytes) String() string {
	return "<redacted>"
}

// GoString implements fmt.GoStringer and always redacts secret material.
func (s *SecretBytes) GoString() string {
	return "crypto.SecretBytes(<redacted>)"
}

// MarshalJSON always returns ErrSecretSerialization so secret key material can
// never accidentally leak into JSON output.
func (s *SecretBytes) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// MarshalText always returns ErrSecretSerialization so secret key material can
// never accidentally leak into text output.
func (s *SecretBytes) MarshalText() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// EncodeBase64URL encodes raw bytes as unpadded base64url (RFC 4648 §5),
// matching Mixtape's wire format across WebAuthn, releases, and T3 overlay.
func EncodeBase64URL(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeBase64URL decodes base64url with or without `=` padding (indifferent
// padding mode, matching Rust's DecodePaddingMode::Indifferent).
func DecodeBase64URL(input string) ([]byte, error) {
	s := strings.TrimSpace(input)
	if strings.ContainsRune(s, '=') {
		return base64.URLEncoding.DecodeString(s)
	}
	return base64.RawURLEncoding.DecodeString(s)
}

// DecodeBase64URLStrict decodes strictly unpadded base64url without trimming.
func DecodeBase64URLStrict(input string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(input)
}

// MarshalCanonicalJSON encodes v as compact UTF-8 JSON with HTML escaping
// disabled (matching Rust's serde_json::to_vec so `&`, `<`, and `>` are never
// escaped as \u0026 / \u003c / \u003e).
func MarshalCanonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	res := make([]byte, len(out))
	copy(res, out)
	return res, nil
}
