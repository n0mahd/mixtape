//go:build unix

package relay

import (
	"errors"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// MaxTokenBytes is the maximum raw tunnel bearer token length in bytes.
	MaxTokenBytes = 4096
)

var (
	// ErrSecretSerialization is returned if code attempts to marshal a TunnelToken.
	ErrSecretSerialization = errors.New("refusing to serialize tunnel token")
	// ErrInvalidToken reports an empty, oversized, or control-character-bearing token.
	ErrInvalidToken = errors.New("invalid tunnel token")
)

// ValidateTunnelToken validates a raw bearer token before placing it in an HTTP
// Authorization header (matching tunnel_ws::validate_tunnel_token).
func ValidateTunnelToken(token string) error {
	if token == "" {
		return errors.New("tunnel token cannot be empty")
	}
	if len(token) > MaxTokenBytes {
		return errors.New("tunnel token is too long")
	}
	for i := range len(token) {
		b := token[i]
		if b < 0x20 || b == 0x7f {
			return errors.New("tunnel token contains invalid control characters")
		}
	}
	return nil
}

// TunnelToken holds a raw tunnel bearer or Cloudflare token with value-receiver
// redaction so formatting or marshaling by value or pointer can never leak it.
type TunnelToken struct {
	raw *mcrypto.SecretBytes
}

// NewTunnelToken validates and wraps a copy of token in a redacted TunnelToken.
func NewTunnelToken(token string) (TunnelToken, error) {
	if err := ValidateTunnelToken(token); err != nil {
		return TunnelToken{}, err
	}
	return TunnelToken{raw: mcrypto.NewSecretBytes([]byte(token))}, nil
}

// AdoptTunnelToken validates raw and takes ownership without copying, zeroing
// raw on validation failure.
func AdoptTunnelToken(raw []byte) (TunnelToken, error) {
	if err := ValidateTunnelToken(string(raw)); err != nil {
		clear(raw)
		return TunnelToken{}, err
	}
	return TunnelToken{raw: mcrypto.AdoptSecretBytes(raw)}, nil
}

// Expose returns the raw token string. Callers must never log or persist it.
func (t TunnelToken) Expose() string {
	if t.raw == nil {
		return ""
	}
	return string(t.raw.Bytes())
}

// Len returns the token's byte length.
func (t TunnelToken) Len() int {
	if t.raw == nil {
		return 0
	}
	return t.raw.Len()
}

// Zero overwrites the underlying secret buffer with zeros.
func (t *TunnelToken) Zero() {
	if t == nil {
		return
	}
	if t.raw != nil {
		t.raw.Zero()
		t.raw = nil
	}
}

// String implements fmt.Stringer with a value receiver.
func (t TunnelToken) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer with a value receiver.
func (t TunnelToken) GoString() string { return "relay.TunnelToken(<redacted>)" }

// MarshalJSON refuses serialization by value or pointer.
func (t TunnelToken) MarshalJSON() ([]byte, error) { return nil, ErrSecretSerialization }

// MarshalText refuses serialization by value or pointer.
func (t TunnelToken) MarshalText() ([]byte, error) { return nil, ErrSecretSerialization }
