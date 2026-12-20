package kernel

import (
	"encoding/json"
	"fmt"
)

// TreeHash is a git tree object id: 40 (SHA-1) or 64 (SHA-256) lowercase hex digits.
type TreeHash string

// InvalidTreeHashError explains why a string is not a valid TreeHash.
type InvalidTreeHashError struct {
	Value string
}

func (e InvalidTreeHashError) Error() string {
	return fmt.Sprintf("invalid git tree hash %q: expected 40 or 64 lowercase hex digits", e.Value)
}

// NewTreeHash validates and wraps a git tree hash.
func NewTreeHash(value string) (TreeHash, error) {
	if IsHex(value, 40) || IsHex(value, 64) {
		return TreeHash(value), nil
	}
	return "", InvalidTreeHashError{Value: value}
}

// String returns the hex hash string.
func (h TreeHash) String() string {
	return string(h)
}

// MarshalJSON implements json.Marshaler.
func (h TreeHash) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(h))
}

// UnmarshalJSON implements json.Unmarshaler, validating the hash.
func (h *TreeHash) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewTreeHash(raw)
	if err != nil {
		return err
	}
	*h = parsed
	return nil
}

// CommitID is a git commit object id: 40 (SHA-1) or 64 (SHA-256) lowercase hex digits.
type CommitID string

// InvalidCommitIDError explains why a string is not a valid CommitID.
type InvalidCommitIDError struct {
	Value string
}

func (e InvalidCommitIDError) Error() string {
	return fmt.Sprintf("invalid commit id %q", e.Value)
}

// NewCommitID validates and wraps a git commit id.
func NewCommitID(value string) (CommitID, error) {
	if IsHex(value, 40) || IsHex(value, 64) {
		return CommitID(value), nil
	}
	return "", InvalidCommitIDError{Value: value}
}

// String returns the hex commit id string.
func (c CommitID) String() string {
	return string(c)
}

// MarshalJSON implements json.Marshaler.
func (c CommitID) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(c))
}

// UnmarshalJSON implements json.Unmarshaler, validating the commit id.
func (c *CommitID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewCommitID(raw)
	if err != nil {
		return err
	}
	*c = parsed
	return nil
}
