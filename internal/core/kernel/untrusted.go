package kernel

import "errors"

// ErrSecretMarshal is returned if a SecretBytes or SecretString is marshaled to JSON or text.
var ErrSecretMarshal = errors.New("secret values cannot be serialized")

// Untrusted wraps text read from a file someone else can edit (skill bodies, memory
// pages, instruction files). Its String and GoString methods never print the raw content,
// forcing callers to extract it explicitly inside a sanitizer.
type Untrusted[T any] struct {
	raw T
}

// NewUntrusted wraps raw in an Untrusted container.
func NewUntrusted[T any](raw T) Untrusted[T] {
	return Untrusted[T]{raw: raw}
}

// Raw returns the underlying untrusted value. Never send it to a browser without
// escaping or sanitizing it first.
func (u Untrusted[T]) Raw() T {
	return u.raw
}

// String redacts the untrusted value in fmt output.
func (Untrusted[T]) String() string {
	return "Untrusted(..)"
}

// GoString redacts the untrusted value in %#v formatting.
func (Untrusted[T]) GoString() string {
	return "Untrusted(..)"
}

// Markdown holds Markdown source text.
type Markdown string

// AsStr returns the raw Markdown text.
func (m Markdown) AsStr() string {
	return string(m)
}

// SecretBytes holds sensitive bytes that cannot be formatted, logged, or marshaled
// to JSON by accident. Call Clear when done to zero the backing slice.
type SecretBytes struct {
	buf []byte
}

// NewSecretBytes wraps a defensive copy of b in a SecretBytes container.
func NewSecretBytes(b []byte) *SecretBytes {
	cp := make([]byte, len(b))
	copy(cp, b)
	return &SecretBytes{buf: cp}
}

// Expose returns the underlying secret bytes. Call only at the explicit boundary
// where the secret leaves Mixtape's control.
func (s *SecretBytes) Expose() []byte {
	if s == nil {
		return nil
	}
	return s.buf
}

// Len returns the number of bytes held without exposing the contents.
func (s *SecretBytes) Len() int {
	if s == nil {
		return 0
	}
	return len(s.buf)
}

// Clear zeroes the backing byte slice and releases it.
func (s *SecretBytes) Clear() {
	if s == nil {
		return
	}
	clear(s.buf)
	s.buf = nil
}

// String never reveals the secret bytes.
func (s SecretBytes) String() string {
	return "[REDACTED]"
}

// GoString never reveals the secret bytes.
func (s SecretBytes) GoString() string {
	return "SecretBytes([REDACTED])"
}

// MarshalJSON always fails so a SecretBytes can never be serialized by accident.
func (s SecretBytes) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretMarshal
}

// MarshalText always fails so a SecretBytes can never be serialized by accident.
func (s SecretBytes) MarshalText() ([]byte, error) {
	return nil, ErrSecretMarshal
}

// SecretString holds a sensitive string (such as an MCP key or cookie value) that
// never prints in fmt output and refuses default JSON marshaling.
type SecretString struct {
	buf []byte
}

// NewSecretString wraps v in a SecretString backed by a zeroizable byte slice.
func NewSecretString(v string) *SecretString {
	return &SecretString{buf: []byte(v)}
}

// NewSecretStringBytes wraps a defensive copy of b in a SecretString backed by a
// zeroizable byte slice without allocating an immutable Go string.
func NewSecretStringBytes(b []byte) *SecretString {
	cp := make([]byte, len(b))
	copy(cp, b)
	return &SecretString{buf: cp}
}

// Expose returns the secret string. Call only at the explicit boundary where the
// secret is handed to its intended sink.
func (s *SecretString) Expose() string {
	if s == nil || len(s.buf) == 0 {
		return ""
	}
	return string(s.buf)
}

// Len returns the byte length of the secret without exposing its value.
func (s *SecretString) Len() int {
	if s == nil {
		return 0
	}
	return len(s.buf)
}

// Clear zeroes the backing buffer and clears the secret.
func (s *SecretString) Clear() {
	if s == nil {
		return
	}
	clear(s.buf)
	s.buf = nil
}

// String never reveals the secret.
func (s SecretString) String() string {
	return "[REDACTED]"
}

// GoString never reveals the secret.
func (s SecretString) GoString() string {
	return "SecretString([REDACTED])"
}

// MarshalJSON always fails so a SecretString cannot be serialized by accident.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return nil, ErrSecretMarshal
}

// MarshalText always fails so a SecretString cannot be serialized by accident.
func (s SecretString) MarshalText() ([]byte, error) {
	return nil, ErrSecretMarshal
}
