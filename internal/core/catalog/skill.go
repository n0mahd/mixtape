package catalog

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

// SkillHomeKind identifies where a skill's source lives.
type SkillHomeKind uint8

const (
	// SkillHomePrivate is the private Knowledge repository.
	SkillHomePrivate SkillHomeKind = iota + 1
	// SkillHomePublic is the public Skills repository.
	SkillHomePublic
	// SkillHomeProject is a registered project's .agents/skills folder.
	SkillHomeProject
)

// SkillHomeVariant is the sealed sum-type view of SkillHome.
//
//sumtype:decl
type SkillHomeVariant interface {
	isSkillHomeVariant()
}

// PrivateSkillHome represents the private Knowledge repo.
type PrivateSkillHome struct{}

func (PrivateSkillHome) isSkillHomeVariant() {}

// PublicSkillHome represents the public Skills repo.
type PublicSkillHome struct{}

func (PublicSkillHome) isSkillHomeVariant() {}

// ProjectSkillHome represents a registered project's .agents/skills folder.
type ProjectSkillHome struct{ Project kernel.Slug }

func (ProjectSkillHome) isSkillHomeVariant() {}

// SkillHome describes where a skill's source lives.
type SkillHome struct {
	Kind    SkillHomeKind
	Project kernel.Slug
}

// PrivateHome returns the private knowledge repo SkillHome.
func PrivateHome() SkillHome { return SkillHome{Kind: SkillHomePrivate} }

// PublicHome returns the public skills repo SkillHome.
func PublicHome() SkillHome { return SkillHome{Kind: SkillHomePublic} }

// ProjectHome returns a project SkillHome for slug.
func ProjectHome(slug kernel.Slug) SkillHome {
	return SkillHome{Kind: SkillHomeProject, Project: slug}
}

// Variant converts h into its sealed sum-type view.
func (h SkillHome) Variant() SkillHomeVariant {
	switch h.Kind {
	case SkillHomePrivate:
		return PrivateSkillHome{}
	case SkillHomePublic:
		return PublicSkillHome{}
	case SkillHomeProject:
		return ProjectSkillHome{Project: h.Project}
	}
	return PrivateSkillHome{}
}

// Scope returns Global for Private/Public homes and Project(slug) for project homes.
func (h SkillHome) Scope() kernel.Scope {
	switch h.Kind {
	case SkillHomePrivate, SkillHomePublic:
		return kernel.GlobalScope()
	case SkillHomeProject:
		return kernel.ProjectScope(h.Project)
	}
	return kernel.GlobalScope()
}

// Key returns the URL segment for h: "private", "public", or the project slug.
func (h SkillHome) Key() string {
	switch h.Kind {
	case SkillHomePrivate:
		return "private"
	case SkillHomePublic:
		return "public"
	case SkillHomeProject:
		return h.Project.String()
	}
	return "private"
}

// Rank returns display ordering rank: Public (0) < Private (1) < Project (2).
func (h SkillHome) Rank() uint8 {
	switch h.Kind {
	case SkillHomePublic:
		return 0
	case SkillHomePrivate:
		return 1
	case SkillHomeProject:
		return 2
	}
	return 1
}

// Skill represents one skill folder containing SKILL.md.
type Skill struct {
	Name         kernel.Slug
	Home         SkillHome
	Description  string
	DeclaredName *string
	Author       *string
	Homepage     *string
	Source       *string
	Path         string
	Files        []string
	Executables  []string
	Requires     []string
	Skipped      *string
	Body         kernel.Untrusted[kernel.Markdown]
	Flags        []scan.Flag
}

// OpenClawRequires holds optional nested metadata.openclaw.requires in SKILL.md frontmatter.
type OpenClawRequires struct {
	Bins []string
}

// OpenClawMetadata holds optional nested metadata.openclaw in SKILL.md frontmatter.
type OpenClawMetadata struct {
	Homepage *string
	Requires OpenClawRequires
}

// SkillMetadata holds optional nested metadata in SKILL.md frontmatter.
type SkillMetadata struct {
	Author   *string
	Homepage *string
	Source   *string
	OpenClaw OpenClawMetadata
}

// SkillFrontmatter holds the frontmatter fields Mixtape reads from SKILL.md.
type SkillFrontmatter struct {
	Name        *string
	Description string
	Requires    []string
	Author      *string
	Homepage    *string
	Source      *string
	Metadata    SkillMetadata
}

func cleanInline(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 160 {
		return "", false
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return trimmed, true
}

// ResolvedAuthor returns the deterministic single-line author from author or metadata.author.
func (f SkillFrontmatter) ResolvedAuthor() (string, bool) {
	for _, cand := range [...]*string{f.Author, f.Metadata.Author} {
		if cand != nil {
			if clean, ok := cleanInline(*cand); ok {
				return clean, true
			}
		}
	}
	return "", false
}

// ResolvedHomepage returns the deterministic validated https:// URL from homepage,
// metadata.homepage, or metadata.openclaw.homepage.
func (f SkillFrontmatter) ResolvedHomepage() (string, bool) {
	for _, cand := range [...]*string{f.Homepage, f.Metadata.Homepage, f.Metadata.OpenClaw.Homepage} {
		if cand != nil {
			if valid, ok := ValidHTTPSURL(*cand); ok {
				return valid, true
			}
		}
	}
	return "", false
}

// ResolvedSource returns the deterministic source attribution from source or metadata.source.
func (f SkillFrontmatter) ResolvedSource() (string, bool) {
	for _, cand := range [...]*string{f.Source, f.Metadata.Source} {
		if cand != nil {
			if clean, ok := cleanInline(*cand); ok {
				return clean, true
			}
		}
	}
	return "", false
}

// ResolvedRequires merges top-level requires with metadata.openclaw.requires.bins
// in order, deduplicated.
func (f SkillFrontmatter) ResolvedRequires() []string {
	out := make([]string, 0, len(f.Requires)+len(f.Metadata.OpenClaw.Requires.Bins))
	for _, item := range f.Requires {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" && !slices.Contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	for _, bin := range f.Metadata.OpenClaw.Requires.Bins {
		trimmed := strings.TrimSpace(bin)
		if trimmed != "" && !slices.Contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	return out
}

// ValidHTTPSURL validates a strict https:// URL with a dotted ASCII host and no
// whitespace, control characters, credentials, or HTML-special characters.
func ValidHTTPSURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok || len(s) > 512 {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '<' || r == '>' || r == '"' || r == '\'' {
			return "", false
		}
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	if authority == "" || strings.Contains(authority, "@") {
		return "", false
	}
	host := authority
	if h, port, hasPort := strings.Cut(authority, ":"); hasPort {
		if port == "" {
			return "", false
		}
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return "", false
			}
		}
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return "", false
		}
		host = h
	}
	if host == "" || !strings.Contains(host, ".") ||
		strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") ||
		strings.Contains(host, "..") {
		return "", false
	}
	for i := range len(host) {
		b := host[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '.' && b != '-' {
			return "", false
		}
	}
	return s, true
}

// ParseSkillFrontmatter parses the YAML subset Mixtape reads from SKILL.md frontmatter
// without external YAML dependencies, supporting both scalar and sequence `requires:`
// (`requires: ardia`, `requires: [ardia, git]`, or YAML block lists) and nested
// `metadata:` / `metadata.openclaw:` fields.
func ParseSkillFrontmatter(fm Frontmatter) SkillFrontmatter {
	var out SkillFrontmatter
	lines := strings.Split(strings.ReplaceAll(string(fm), "\r\n", "\n"), "\n")

	type listTarget uint8
	const (
		listNone listTarget = iota
		listTopRequires
		listOpenClawBins
	)
	var activeList listTarget
	listIndent := -1
	inMetadata := false
	metadataIndent := -1
	inOpenClaw := false
	openClawIndent := -1
	inOpenClawReq := false
	openClawReqIndent := -1

	appendUnique := func(dst *[]string, vals ...string) {
		for _, v := range vals {
			t := strings.TrimSpace(unquoteYAMLScalar(v))
			if t != "" && !slices.Contains(*dst, t) {
				*dst = append(*dst, t)
			}
		}
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " "))

		if activeList != listNone {
			if indent >= listIndent && strings.HasPrefix(trimmed, "- ") {
				item := strings.TrimSpace(trimmed[2:])
				switch activeList {
				case listTopRequires:
					appendUnique(&out.Requires, item)
				case listOpenClawBins:
					appendUnique(&out.Metadata.OpenClaw.Requires.Bins, item)
				case listNone:
				}
				continue
			}
			activeList = listNone
			listIndent = -1
		}

		if inOpenClawReq && indent <= openClawReqIndent {
			inOpenClawReq = false
		}
		if inOpenClaw && indent <= openClawIndent {
			inOpenClaw = false
		}
		if inMetadata && indent <= metadataIndent {
			inMetadata = false
		}

		key, val, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch {
		case indent == 0:
			switch key {
			case "name":
				if s := unquoteYAMLScalar(val); s != "" {
					out.Name = &s
				}
			case "description":
				out.Description = unquoteYAMLScalar(val)
			case "author":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Author = &s
				}
			case "homepage":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Homepage = &s
				}
			case "source":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Source = &s
				}
			case "requires":
				if val == "" {
					activeList = listTopRequires
					listIndent = indent
				} else {
					appendUnique(&out.Requires, parseYAMLOneOrMany(val)...)
				}
			case "metadata":
				if val == "" {
					inMetadata = true
					metadataIndent = indent
				}
			}
		case inOpenClawReq:
			if key == "bins" {
				if val == "" {
					activeList = listOpenClawBins
					listIndent = indent
				} else {
					appendUnique(&out.Metadata.OpenClaw.Requires.Bins, parseYAMLOneOrMany(val)...)
				}
			}
		case inOpenClaw:
			switch key {
			case "homepage":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Metadata.OpenClaw.Homepage = &s
				}
			case "requires":
				if val == "" {
					inOpenClawReq = true
					openClawReqIndent = indent
				}
			}
		case inMetadata:
			switch key {
			case "author":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Metadata.Author = &s
				}
			case "homepage":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Metadata.Homepage = &s
				}
			case "source":
				if s := strings.TrimSpace(unquoteYAMLScalar(val)); s != "" {
					out.Metadata.Source = &s
				}
			case "openclaw":
				if val == "" {
					inOpenClaw = true
					openClawIndent = indent
				}
			}
		}
	}
	return out
}

func unquoteYAMLScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			if unq, err := strconv.Unquote(s); err == nil {
				return unq
			}
			return s[1 : len(s)-1]
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
		}
	}
	return s
}

func parseYAMLOneOrMany(val string) []string {
	trimmed := strings.TrimSpace(val)
	if inner, ok := strings.CutPrefix(trimmed, "["); ok {
		if inner, ok = strings.CutSuffix(inner, "]"); ok {
			var out []string
			for part := range strings.SplitSeq(inner, ",") {
				item := strings.TrimSpace(unquoteYAMLScalar(part))
				if item != "" {
					out = append(out, item)
				}
			}
			return out
		}
	}
	if s := strings.TrimSpace(unquoteYAMLScalar(trimmed)); s != "" {
		return []string{s}
	}
	return nil
}
