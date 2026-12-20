package client

import (
	"errors"
	"strings"
)

// ErrSecretSerialization is returned whenever a SecretString is accidentally
// passed to JSON or text marshalers.
var ErrSecretSerialization = errors.New("client: refusing to serialize secret value")

// SecretString holds a sensitive bearer token or credential in memory.
// Value receivers guarantee formatting (%s, %v, %#v) and marshaling always
// redact or refuse serialization whether passed by value or pointer.
type SecretString struct {
	value string
}

// NewSecretString constructs a SecretString from raw token text (trimmed).
func NewSecretString(raw string) SecretString {
	return SecretString{value: strings.TrimSpace(raw)}
}

// Expose returns the raw underlying secret value. Call sites should be kept
// minimal and strictly limited to outbound auth headers and private config writes.
func (s SecretString) Expose() string {
	return s.value
}

// IsEmpty reports whether the secret holds no non-empty bytes.
func (s SecretString) IsEmpty() bool {
	return s.value == ""
}

// String redacts the secret for fmt %s/%v formatting.
func (s SecretString) String() string {
	return "<hidden>"
}

// GoString redacts the secret for fmt %#v formatting.
func (s SecretString) GoString() string {
	return "client.SecretString{<hidden>}"
}

// MarshalJSON refuses accidental JSON serialization of secret tokens.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretSerialization
}

// MarshalText refuses accidental text serialization of secret tokens.
func (s SecretString) MarshalText() ([]byte, error) {
	return nil, ErrSecretSerialization
}
