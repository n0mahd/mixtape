//go:build unix

package gateway

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// Redacted is written wherever a secret matched during response or log masking.
	Redacted = "[REDACTED]"
	// MaxMaskBytes is the largest response body buffered for byte-level masking (1 MiB).
	MaxMaskBytes = 1024 * 1024
	// minSecretLen ignores short non-secret strings so ordinary responses are not corrupted.
	minSecretLen = 8
)

var redactedBytes = []byte(Redacted)

// MaskSet holds pre-computed secret byte needles (raw, standard base64, URL-safe
// unpadded base64, and uppercase percent-encoded forms) used to scrub leaked
// secrets from upstream headers, JSON values, error text, and response bodies.
type MaskSet struct {
	needles [][]byte
}

// NewMaskSet builds a MaskSet from injected keystore secrets. Values shorter
// than 8 bytes are ignored.
func NewMaskSet(secrets []*crypto.SecretBytes) *MaskSet {
	var needles [][]byte
	for _, s := range secrets {
		if s == nil {
			continue
		}
		raw := s.Bytes()
		if len(raw) < minSecretLen {
			continue
		}
		rawCopy := make([]byte, len(raw))
		copy(rawCopy, raw)
		needles = pushUniqueNeedle(needles, rawCopy)

		b64 := make([]byte, base64.StdEncoding.EncodedLen(len(raw)))
		base64.StdEncoding.Encode(b64, raw)
		needles = pushUniqueNeedle(needles, b64)

		b64URL := make([]byte, base64.RawURLEncoding.EncodedLen(len(raw)))
		base64.RawURLEncoding.Encode(b64URL, raw)
		needles = pushUniqueNeedle(needles, b64URL)

		pct := percentEncodeBytes(raw)
		if !bytes.Equal(pct, raw) {
			needles = pushUniqueNeedle(needles, pct)
		}
	}
	// Longest first so longer encodings are scrubbed before shorter substrings.
	slices.SortFunc(needles, func(a, b []byte) int {
		if len(a) > len(b) {
			return -1
		}
		if len(a) < len(b) {
			return 1
		}
		return bytes.Compare(a, b)
	})
	return &MaskSet{needles: needles}
}

// String formats MaskSet without exposing any secret needles.
func (m MaskSet) String() string {
	return fmt.Sprintf("MaskSet(%d needles)", len(m.needles))
}

// GoString formats MaskSet safely for %#v without exposing any secret needles.
func (m MaskSet) GoString() string {
	return m.String()
}

// MarshalJSON always returns crypto.ErrSecretSerialization so secret needles
// can never be accidentally serialized to JSON.
func (m MaskSet) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText always returns crypto.ErrSecretSerialization so secret needles
// can never be accidentally serialized as text.
func (m MaskSet) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// IsEmpty reports whether the MaskSet holds no needles.
func (m *MaskSet) IsEmpty() bool {
	return m == nil || len(m.needles) == 0
}

// Zero overwrites all secret needle buffers with zeroes and clears the slice.
func (m *MaskSet) Zero() {
	if m == nil {
		return
	}
	for i := range m.needles {
		clear(m.needles[i])
		m.needles[i] = nil
	}
	m.needles = nil
}

// ScrubBytes replaces every matching needle in input with Redacted.
func (m *MaskSet) ScrubBytes(input []byte) []byte {
	if m.IsEmpty() || len(input) == 0 {
		out := make([]byte, len(input))
		copy(out, input)
		return out
	}
	current := make([]byte, len(input))
	copy(current, input)
	for _, needle := range m.needles {
		if len(needle) > len(current) {
			continue
		}
		if !bytes.Contains(current, needle) {
			continue
		}
		current = bytes.ReplaceAll(current, needle, redactedBytes)
	}
	return current
}

// ScrubString replaces every matching needle in text with Redacted.
func (m *MaskSet) ScrubString(text string) string {
	if m.IsEmpty() || text == "" {
		return text
	}
	return string(m.ScrubBytes([]byte(text)))
}

// ScrubErrorText scrubs both literal injected secrets and any heuristic secrets
// detected by internal/core/secret before logging or surfacing upstream errors.
func (m *MaskSet) ScrubErrorText(text string) string {
	cleaned := m.ScrubString(text)
	if cleaned == "" {
		return cleaned
	}
	return secret.MaskSecrets(cleaned)
}

// ScrubJSON recursively scrubs all string values inside a decoded JSON value
// (map[string]any, []any, string) and returns the scrubbed value.
func (m *MaskSet) ScrubJSON(value any) any {
	if m.IsEmpty() || value == nil {
		return value
	}
	switch v := value.(type) {
	case string:
		return m.ScrubString(v)
	case []any:
		for i, item := range v {
			v[i] = m.ScrubJSON(item)
		}
		return v
	case map[string]any:
		for k, val := range v {
			v[k] = m.ScrubJSON(val)
		}
		return v
	default:
		return value
	}
}

// ScrubHeaders scrubs all header values in place before returning them to callers.
func (m *MaskSet) ScrubHeaders(headers http.Header) {
	if m.IsEmpty() || headers == nil {
		return
	}
	for _, vals := range headers {
		for i, val := range vals {
			scrubbed := m.ScrubString(val)
			if scrubbed != val {
				vals[i] = scrubbed
			}
		}
	}
}

func pushUniqueNeedle(list [][]byte, candidate []byte) [][]byte {
	if len(candidate) < minSecretLen {
		return list
	}
	for _, existing := range list {
		if bytes.Equal(existing, candidate) {
			return list
		}
	}
	return append(list, candidate)
}

func percentEncodeBytes(raw []byte) []byte {
	const hexDigits = "0123456789ABCDEF"
	out := make([]byte, 0, len(raw))
	for _, b := range raw {
		isUnreserved := (b >= 'a' && b <= 'z') ||
			(b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == '~'
		if isUnreserved {
			out = append(out, b)
		} else {
			out = append(out, '%', hexDigits[b>>4], hexDigits[b&0x0F])
		}
	}
	return out
}
