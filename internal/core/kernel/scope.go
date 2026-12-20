package kernel

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ScopeKind discriminates whether an item applies globally or inside one project.
type ScopeKind string

const (
	// ScopeKindGlobal applies everywhere.
	ScopeKindGlobal ScopeKind = "global"
	// ScopeKindProject applies inside a single registered project.
	ScopeKindProject ScopeKind = "project"
)

// Scope describes where an item applies: globally or inside one registered project.
// Its wire JSON matches Rust's `#[serde(tag = "scope", content = "project", rename_all = "kebab-case")]`.
type Scope struct {
	Kind    ScopeKind
	Project Slug
}

// ScopeVariant is the sealed sum-type view of a Scope for exhaustive type switches.
//
//sumtype:decl
type ScopeVariant interface {
	isScopeVariant()
}

// GlobalScopeVariant represents a global scope.
type GlobalScopeVariant struct{}

func (GlobalScopeVariant) isScopeVariant() {}

// ProjectScopeVariant represents a project-scoped item.
type ProjectScopeVariant struct {
	Project Slug
}

func (ProjectScopeVariant) isScopeVariant() {}

// GlobalScope returns the global Scope.
func GlobalScope() Scope {
	return Scope{Kind: ScopeKindGlobal}
}

// ProjectScope returns a Scope targeting project slug.
func ProjectScope(slug Slug) Scope {
	return Scope{Kind: ScopeKindProject, Project: slug}
}

// IsGlobal returns true when s is global.
func (s Scope) IsGlobal() bool {
	return s.Kind == ScopeKindGlobal || s.Kind == ""
}

// ProjectSlug returns the project slug and true for a project scope, or ("", false) for global.
func (s Scope) ProjectSlug() (Slug, bool) {
	if s.Kind == ScopeKindProject {
		return s.Project, true
	}
	return "", false
}

// Variant converts s to its sealed sum-type representation.
func (s Scope) Variant() ScopeVariant {
	switch s.Kind {
	case ScopeKindProject:
		return ProjectScopeVariant{Project: s.Project}
	case ScopeKindGlobal:
		return GlobalScopeVariant{}
	}
	return GlobalScopeVariant{}
}

// Compare orders Global before Project(slug), then alphabetically by project slug.
func (s Scope) Compare(other Scope) int {
	aProj := s.Kind == ScopeKindProject
	bProj := other.Kind == ScopeKindProject
	if !aProj && bProj {
		return -1
	}
	if aProj && !bProj {
		return 1
	}
	return strings.Compare(string(s.Project), string(other.Project))
}

type wireScope struct {
	Scope   ScopeKind `json:"scope"`
	Project *Slug     `json:"project,omitempty"`
}

// MarshalJSON implements json.Marshaler matching Rust's adjacently tagged format.
func (s Scope) MarshalJSON() ([]byte, error) {
	switch s.Kind {
	case ScopeKindGlobal:
		return json.Marshal(wireScope{Scope: ScopeKindGlobal})
	case ScopeKindProject:
		proj := s.Project
		return json.Marshal(wireScope{Scope: ScopeKindProject, Project: &proj})
	}
	return json.Marshal(wireScope{Scope: ScopeKindGlobal})
}

// UnmarshalJSON implements json.Unmarshaler matching Rust's adjacently tagged format.
func (s *Scope) UnmarshalJSON(data []byte) error {
	var wire wireScope
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	switch wire.Scope {
	case ScopeKindGlobal:
		if wire.Project != nil {
			return fmt.Errorf("global scope must not carry a project")
		}
		*s = GlobalScope()
		return nil
	case ScopeKindProject:
		if wire.Project == nil {
			return fmt.Errorf("project scope requires a project slug")
		}
		*s = ProjectScope(*wire.Project)
		return nil
	default:
		return fmt.Errorf("unknown scope %q", wire.Scope)
	}
}
