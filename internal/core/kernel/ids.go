package kernel

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// MaxRelPathBytes is the maximum byte length of a validated RelPath.
const MaxRelPathBytes = 512

// MaxRelPathSegmentBytes is the maximum byte length of one RelPath segment.
const MaxRelPathSegmentBytes = 255

// MaxMachineIDLen is the maximum byte length of a MachineID.
const MaxMachineIDLen = 128

// MaxClientIDLen is the maximum byte length of a ClientID.
const MaxClientIDLen = 32

// RelPath is a validated, '/'-separated relative path with no empty, '.' or '..'
// segments, no backslashes, and no control characters.
type RelPath string

// InvalidRelPathError explains why a relative path was rejected.
type InvalidRelPathError struct {
	Value  string
	Reason string
}

func (e InvalidRelPathError) Error() string {
	return fmt.Sprintf("invalid relative path %q: %s", e.Value, e.Reason)
}

// NewRelPath validates and wraps a safe relative path.
func NewRelPath(value string) (RelPath, error) {
	if value == "" {
		return "", InvalidRelPathError{Value: value, Reason: "must not be empty"}
	}
	if len(value) > MaxRelPathBytes {
		return "", InvalidRelPathError{Value: value, Reason: "exceeds 512 bytes"}
	}
	if strings.HasPrefix(value, "/") {
		return "", InvalidRelPathError{Value: value, Reason: "must be relative"}
	}
	if strings.Contains(value, `\`) {
		return "", InvalidRelPathError{Value: value, Reason: "must use '/' separators"}
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", InvalidRelPathError{Value: value, Reason: "contains control characters"}
		}
	}
	for seg := range strings.SplitSeq(value, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", InvalidRelPathError{Value: value, Reason: "empty, '.' and '..' segments are not allowed"}
		}
		if len(seg) > MaxRelPathSegmentBytes {
			return "", InvalidRelPathError{Value: value, Reason: "segment exceeds 255 bytes"}
		}
	}
	return RelPath(value), nil
}

// String returns the relative path string.
func (p RelPath) String() string { return string(p) }

// MarshalJSON implements json.Marshaler.
func (p RelPath) MarshalJSON() ([]byte, error) { return json.Marshal(string(p)) }

// UnmarshalJSON implements json.Unmarshaler.
func (p *RelPath) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewRelPath(raw)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// MachineID is a validated ASCII machine identifier (1..=128 bytes of [A-Za-z0-9._:-],
// with no leading '-', leading '.', or '..').
type MachineID string

// InvalidMachineIDError explains why a MachineID was rejected.
type InvalidMachineIDError struct {
	Value string
}

func (e InvalidMachineIDError) Error() string {
	return fmt.Sprintf("invalid machine id %q", e.Value)
}

// NewMachineID validates and wraps value as a MachineID.
func NewMachineID(value string) (MachineID, error) {
	if value == "" || len(value) > MaxMachineIDLen ||
		strings.HasPrefix(value, "-") || strings.HasPrefix(value, ".") ||
		strings.Contains(value, "..") {
		return "", InvalidMachineIDError{Value: value}
	}
	for i := range len(value) {
		b := value[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == ':'
		if !ok {
			return "", InvalidMachineIDError{Value: value}
		}
	}
	return MachineID(value), nil
}

// String returns the machine id string.
func (m MachineID) String() string { return string(m) }

// MarshalJSON implements json.Marshaler.
func (m MachineID) MarshalJSON() ([]byte, error) { return json.Marshal(string(m)) }

// UnmarshalJSON implements json.Unmarshaler.
func (m *MachineID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewMachineID(raw)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// ClientID is a paired client's non-secret identifier (1..=32 bytes of [A-Za-z0-9_-],
// bounded so a 64-char secret token can never fit).
type ClientID string

// InvalidClientIDError explains why a ClientID was rejected.
type InvalidClientIDError struct {
	Value string
}

func (e InvalidClientIDError) Error() string {
	return fmt.Sprintf("invalid client id %q", e.Value)
}

// NewClientID validates and wraps value as a ClientID.
func NewClientID(value string) (ClientID, error) {
	if value == "" || len(value) > MaxClientIDLen {
		return "", InvalidClientIDError{Value: value}
	}
	for i := range len(value) {
		b := value[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_'
		if !ok {
			return "", InvalidClientIDError{Value: value}
		}
	}
	return ClientID(value), nil
}

// String returns the client id string.
func (c ClientID) String() string { return string(c) }

// MarshalJSON implements json.Marshaler.
func (c ClientID) MarshalJSON() ([]byte, error) { return json.Marshal(string(c)) }

// UnmarshalJSON implements json.Unmarshaler.
func (c *ClientID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewClientID(raw)
	if err != nil {
		return err
	}
	*c = parsed
	return nil
}

// Target identifies a supported mxtp build target platform.
type Target string

const (
	// TargetLinuxX8664 is Linux on 64-bit x86.
	TargetLinuxX8664 Target = "linux-x86_64"
	// TargetLinuxAArch64 is Linux on 64-bit ARM.
	TargetLinuxAArch64 Target = "linux-aarch64"
	// TargetMacOSAArch64 is macOS on Apple Silicon.
	TargetMacOSAArch64 Target = "macos-aarch64"
	// TargetMacOSX8664 is macOS on Intel x86_64.
	TargetMacOSX8664 Target = "macos-x86_64"
)

// AllTargets returns all supported mxtp release build targets in canonical order.
func AllTargets() [4]Target {
	return [4]Target{
		TargetLinuxX8664,
		TargetLinuxAArch64,
		TargetMacOSAArch64,
		TargetMacOSX8664,
	}
}

// UnknownTargetError explains why a target string was rejected.
type UnknownTargetError struct {
	Value string
}

func (e UnknownTargetError) Error() string {
	return fmt.Sprintf("unknown client target %q", e.Value)
}

// ParseTarget validates a canonical mxtp build target string.
func ParseTarget(s string) (Target, error) {
	switch Target(s) {
	case TargetLinuxX8664:
		return TargetLinuxX8664, nil
	case TargetLinuxAArch64:
		return TargetLinuxAArch64, nil
	case TargetMacOSAArch64:
		return TargetMacOSAArch64, nil
	case TargetMacOSX8664:
		return TargetMacOSX8664, nil
	default:
		return "", UnknownTargetError{Value: s}
	}
}

// String returns the canonical target string.
func (t Target) String() string { return string(t) }

// UnmarshalJSON implements json.Unmarshaler, rejecting unknown targets.
func (t *Target) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseTarget(raw)
	if err != nil {
		return err
	}
	*t = parsed
	return nil
}

// SourceKind discriminates which store repository a SourceID identifies.
type SourceKind string

const (
	// SourceKindKnowledge is the private knowledge repository.
	SourceKindKnowledge SourceKind = "knowledge"
	// SourceKindPublicSkills is the public skills repository.
	SourceKindPublicSkills SourceKind = "public-skills"
	// SourceKindProject is a registered project repository.
	SourceKindProject SourceKind = "project"
)

// SourceID identifies a Mixtape store repository (Knowledge, PublicSkills, or a Project).
// Its wire JSON matches Rust's `#[serde(rename_all = "kebab-case", tag = "kind", content = "name")]`.
type SourceID struct {
	Kind SourceKind
	Name Slug
}

// SourceIDVariant is the sealed sum-type view of a SourceID for exhaustive type switches.
//
//sumtype:decl
type SourceIDVariant interface {
	isSourceIDVariant()
}

// KnowledgeSource represents the private knowledge repository.
type KnowledgeSource struct{}

func (KnowledgeSource) isSourceIDVariant() {}

// PublicSkillsSource represents the public skills repository.
type PublicSkillsSource struct{}

func (PublicSkillsSource) isSourceIDVariant() {}

// ProjectSource represents a registered project repository.
type ProjectSource struct {
	Name Slug
}

func (ProjectSource) isSourceIDVariant() {}

// KnowledgeSourceID returns the SourceID for the private knowledge repository.
func KnowledgeSourceID() SourceID {
	return SourceID{Kind: SourceKindKnowledge}
}

// PublicSkillsSourceID returns the SourceID for the public skills repository.
func PublicSkillsSourceID() SourceID {
	return SourceID{Kind: SourceKindPublicSkills}
}

// ProjectSourceID returns the SourceID for a registered project repository.
func ProjectSourceID(slug Slug) SourceID {
	return SourceID{Kind: SourceKindProject, Name: slug}
}

// Variant converts s to its sealed sum-type representation.
func (s SourceID) Variant() SourceIDVariant {
	switch s.Kind {
	case SourceKindKnowledge:
		return KnowledgeSource{}
	case SourceKindPublicSkills:
		return PublicSkillsSource{}
	case SourceKindProject:
		return ProjectSource{Name: s.Name}
	}
	return KnowledgeSource{}
}

// Key returns the path/URL key ("knowledge", "public-skills", or "project-<slug>").
func (s SourceID) Key() string {
	switch s.Kind {
	case SourceKindKnowledge:
		return "knowledge"
	case SourceKindPublicSkills:
		return "public-skills"
	case SourceKindProject:
		return "project-" + string(s.Name)
	}
	return ""
}

// ParseSourceIDKey parses a path/URL key produced by SourceID.Key.
func ParseSourceIDKey(key string) (SourceID, bool) {
	switch key {
	case "knowledge":
		return KnowledgeSourceID(), true
	case "public-skills":
		return PublicSkillsSourceID(), true
	default:
		rest, ok := strings.CutPrefix(key, "project-")
		if !ok {
			return SourceID{}, false
		}
		slug, err := NewSlug(rest)
		if err != nil {
			return SourceID{}, false
		}
		return ProjectSourceID(slug), true
	}
}

// Compare returns -1, 0, or +1 ordering Knowledge < PublicSkills < Project(slug).
func (s SourceID) Compare(other SourceID) int {
	rank := func(k SourceKind) int {
		switch k {
		case SourceKindKnowledge:
			return 0
		case SourceKindPublicSkills:
			return 1
		case SourceKindProject:
			return 2
		}
		return 3
	}
	ra, rb := rank(s.Kind), rank(other.Kind)
	if ra < rb {
		return -1
	}
	if ra > rb {
		return 1
	}
	return strings.Compare(string(s.Name), string(other.Name))
}

type wireSourceID struct {
	Kind SourceKind `json:"kind"`
	Name *Slug      `json:"name,omitempty"`
}

// MarshalJSON implements json.Marshaler matching Rust's adjacently tagged representation.
func (s SourceID) MarshalJSON() ([]byte, error) {
	switch s.Kind {
	case SourceKindKnowledge:
		return json.Marshal(wireSourceID{Kind: SourceKindKnowledge})
	case SourceKindPublicSkills:
		return json.Marshal(wireSourceID{Kind: SourceKindPublicSkills})
	case SourceKindProject:
		name := s.Name
		return json.Marshal(wireSourceID{Kind: SourceKindProject, Name: &name})
	}
	return nil, fmt.Errorf("unknown source kind %q", s.Kind)
}

// UnmarshalJSON implements json.Unmarshaler matching Rust's adjacently tagged representation.
func (s *SourceID) UnmarshalJSON(data []byte) error {
	var wire wireSourceID
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	switch wire.Kind {
	case SourceKindKnowledge:
		if wire.Name != nil {
			return fmt.Errorf("knowledge source must not carry a name")
		}
		*s = KnowledgeSourceID()
		return nil
	case SourceKindPublicSkills:
		if wire.Name != nil {
			return fmt.Errorf("public-skills source must not carry a name")
		}
		*s = PublicSkillsSourceID()
		return nil
	case SourceKindProject:
		if wire.Name == nil {
			return fmt.Errorf("project source requires a name")
		}
		*s = ProjectSourceID(*wire.Name)
		return nil
	default:
		return fmt.Errorf("unknown source kind %q", wire.Kind)
	}
}
