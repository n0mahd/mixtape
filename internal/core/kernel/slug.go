package kernel

import (
	"encoding/json"
	"fmt"
	"strings"
)

// MaxSlugLen is the maximum byte length of a valid Slug.
const MaxSlugLen = 64

// Slug is a validated lowercase kebab-case name (1..=64 characters of a-z, 0-9,
// optionally joined by single hyphens) safe to use as a path segment.
type Slug string

// InvalidSlugError explains why a string is not a valid Slug.
type InvalidSlugError struct {
	Value  string
	Reason string
}

func (e InvalidSlugError) Error() string {
	return fmt.Sprintf("invalid name %q: %s", e.Value, e.Reason)
}

// NewSlug validates and wraps value as a Slug.
func NewSlug(value string) (Slug, error) {
	if value == "" {
		return "", InvalidSlugError{Value: value, Reason: "must not be empty"}
	}
	if len(value) > MaxSlugLen {
		return "", InvalidSlugError{Value: value, Reason: "must be at most 64 characters"}
	}
	for i := range len(value) {
		b := value[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return "", InvalidSlugError{Value: value, Reason: "may contain only a-z, 0-9 and hyphens"}
		}
	}
	if strings.HasPrefix(value, "-") || strings.HasSuffix(value, "-") || strings.Contains(value, "--") {
		return "", InvalidSlugError{Value: value, Reason: "hyphens must sit between letters or digits"}
	}
	return Slug(value), nil
}

// String returns the slug text.
func (s Slug) String() string {
	return string(s)
}

// MarshalText implements encoding.TextMarshaler.
func (s Slug) MarshalText() ([]byte, error) {
	return []byte(s), nil
}

// UnmarshalText implements encoding.TextUnmarshaler, validating the slug.
func (s *Slug) UnmarshalText(text []byte) error {
	parsed, err := NewSlug(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// MarshalJSON implements json.Marshaler.
func (s Slug) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(s))
}

// UnmarshalJSON implements json.Unmarshaler, validating the slug.
func (s *Slug) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewSlug(raw)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}
