package catalog

import (
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

// MemoryKind is the sealed sum type for a memory page's metadata.type.
//
//sumtype:decl
type MemoryKind interface {
	isMemoryKind()
	Label() string
}

// MemoryKindUser stores user preferences or profile facts.
type MemoryKindUser struct{}

func (MemoryKindUser) isMemoryKind() {}

// Label returns "user".
func (MemoryKindUser) Label() string { return "user" }

// MemoryKindFeedback stores user corrections and behavioral feedback.
type MemoryKindFeedback struct{}

func (MemoryKindFeedback) isMemoryKind() {}

// Label returns "feedback".
func (MemoryKindFeedback) Label() string { return "feedback" }

// MemoryKindProject stores project-specific context.
type MemoryKindProject struct{}

func (MemoryKindProject) isMemoryKind() {}

// Label returns "project".
func (MemoryKindProject) Label() string { return "project" }

// MemoryKindReference stores pointers to external systems/resources.
type MemoryKindReference struct{}

func (MemoryKindReference) isMemoryKind() {}

// Label returns "reference".
func (MemoryKindReference) Label() string { return "reference" }

// MemoryKindUnknown captures missing or unrecognized memory types.
type MemoryKindUnknown struct{ Raw string }

func (MemoryKindUnknown) isMemoryKind() {}

// Label returns "untyped".
func (MemoryKindUnknown) Label() string { return "untyped" }

// ParseMemoryKind parses metadata.type into a MemoryKind.
func ParseMemoryKind(value *string) MemoryKind {
	if value == nil {
		return MemoryKindUnknown{Raw: ""}
	}
	trimmed := strings.TrimSpace(*value)
	switch trimmed {
	case "user":
		return MemoryKindUser{}
	case "feedback":
		return MemoryKindFeedback{}
	case "project":
		return MemoryKindProject{}
	case "reference":
		return MemoryKindReference{}
	default:
		return MemoryKindUnknown{Raw: trimmed}
	}
}

// MemoryMetadata holds metadata.type and metadata.host from a memory note's frontmatter.
type MemoryMetadata struct {
	Kind *string
	Host *string
}

// MemoryFrontmatter holds frontmatter parsed from a memory note.
type MemoryFrontmatter struct {
	Name        *string
	Description string
	Metadata    MemoryMetadata
}

// MemoryPage represents one durable fact page in Mixtape Memory.
type MemoryPage struct {
	Name        string
	Description string
	Kind        MemoryKind
	Host        string
	Path        string
	File        string
	Scope       kernel.Scope
	KeptBy      *kernel.HarnessKind
	Links       []string
	Body        kernel.Untrusted[kernel.Markdown]
	Flags       []scan.Flag
}

// WikiLinks finds [[name]] links in body, in order, deduplicated.
func WikiLinks(body string) []string {
	var links []string
	seen := make(map[string]struct{})
	rest := body
	for {
		start := strings.Index(rest, "[[")
		if start < 0 {
			break
		}
		rest = rest[start+2:]
		end := strings.Index(rest, "]]")
		if end < 0 {
			break
		}
		name := strings.TrimSpace(rest[:end])
		if name != "" && !strings.Contains(name, "\n") {
			if _, dup := seen[name]; !dup {
				seen[name] = struct{}{}
				links = append(links, name)
			}
		}
		rest = rest[end+2:]
	}
	return links
}

// NewMemoryPage builds a MemoryPage from its file stem, display path, frontmatter, and body.
func NewMemoryPage(name, path string, fm MemoryFrontmatter, body string) MemoryPage {
	host := "all"
	if fm.Metadata.Host != nil {
		host = *fm.Metadata.Host
	}
	return MemoryPage{
		Scope:       kernel.GlobalScope(),
		Name:        name,
		Description: fm.Description,
		Kind:        ParseMemoryKind(fm.Metadata.Kind),
		Host:        host,
		Path:        path,
		Links:       WikiLinks(body),
		Body:        kernel.NewUntrusted(kernel.Markdown(body)),
	}
}

// InStore reports whether this note lives in Mixtape's Knowledge git store rather than
// an agent's local folder outside Mixtape.
func (p MemoryPage) InStore() bool {
	return p.KeptBy == nil && strings.HasPrefix(p.File, "memory/")
}
