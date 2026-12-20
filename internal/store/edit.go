//go:build unix

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Located describes the repo and file path behind an editor target.
type Located struct {
	Kind     catalog.RepoKind
	Root     string
	Rel      string
	Shown    string
	Markdown bool
}

// EditErrorKind categorizes editor file operation errors.
type EditErrorKind uint8

const (
	// EditErrNotFound indicates the target item does not exist.
	EditErrNotFound EditErrorKind = iota + 1
	// EditErrSymlink indicates the target file is a symlink.
	EditErrSymlink
	// EditErrChanged indicates the file changed since it was opened.
	EditErrChanged
	// EditErrIO indicates a filesystem I/O failure.
	EditErrIO
)

// EditError reports why reading or writing an edit target failed.
type EditError struct {
	Kind    EditErrorKind
	Detail  string
	Wrapped error
}

func (e *EditError) Error() string {
	switch e.Kind {
	case EditErrNotFound:
		return "there's no such item to edit"
	case EditErrSymlink:
		return "this file is a link; edit it where it lives"
	case EditErrChanged:
		return "the file changed since you opened it"
	case EditErrIO:
		return e.Detail
	}
	return e.Detail
}

// Unwrap returns the underlying error, if any.
func (e *EditError) Unwrap() error {
	return e.Wrapped
}

// ContentHash returns a 32-hex-char SHA-256 prefix fingerprint of text for
// optimistic concurrency checks.
func ContentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// LocateEdit resolves target within sources and returns (Located, true) if the
// underlying file exists.
func LocateEdit(sources Sources, target catalog.EditTarget) (Located, bool) {
	var loc Located
	switch t := target.(type) {
	case catalog.EditSkill:
		switch hv := t.Home.Variant().(type) {
		case catalog.PrivateSkillHome:
			loc = Located{
				Kind:     catalog.RepoKnowledge{},
				Root:     sources.Knowledge,
				Rel:      fmt.Sprintf("skills/%s/SKILL.md", t.Name),
				Markdown: true,
			}
		case catalog.PublicSkillHome:
			if sources.PublicSkills == "" {
				return Located{}, false
			}
			loc = Located{
				Kind:     catalog.RepoPublicSkills{},
				Root:     sources.PublicSkills,
				Rel:      fmt.Sprintf("%s/SKILL.md", t.Name),
				Markdown: true,
			}
		case catalog.ProjectSkillHome:
			proj, ok := findProject(sources, hv.Project)
			if !ok {
				return Located{}, false
			}
			loc = Located{
				Kind:     catalog.RepoProject{Slug: hv.Project},
				Root:     proj.Root,
				Rel:      fmt.Sprintf(".agents/skills/%s/SKILL.md", t.Name),
				Markdown: true,
			}
		}
	case catalog.EditMemory:
		if !strings.HasPrefix(t.File, "memory/") || !strings.HasSuffix(t.File, ".md") {
			return Located{}, false
		}
		if _, err := checkRepoRel(t.File); err != nil {
			return Located{}, false
		}
		loc = Located{
			Kind:     catalog.RepoKnowledge{},
			Root:     sources.Knowledge,
			Rel:      t.File,
			Markdown: true,
		}
	case catalog.EditInstructions:
		if t.File != "AGENTS.md" && t.File != "CLAUDE.md" {
			return Located{}, false
		}
		if projSlug, isProj := t.Scope.ProjectSlug(); isProj {
			proj, ok := findProject(sources, projSlug)
			if !ok {
				return Located{}, false
			}
			loc = Located{
				Kind:     catalog.RepoProject{Slug: projSlug},
				Root:     proj.Root,
				Rel:      t.File,
				Markdown: true,
			}
		} else {
			if t.File != "AGENTS.md" {
				return Located{}, false
			}
			loc = Located{
				Kind:     catalog.RepoKnowledge{},
				Root:     sources.Knowledge,
				Rel:      t.File,
				Markdown: true,
			}
		}
	default:
		return Located{}, false
	}
	full := filepath.Join(loc.Root, filepath.FromSlash(loc.Rel))
	if _, err := os.Lstat(full); err != nil {
		return Located{}, false
	}
	loc.Shown = sources.Display(full)
	return loc, true
}

func findProject(sources Sources, slug kernel.Slug) (Project, bool) {
	for _, p := range sources.Projects {
		if p.Name == slug {
			return p, true
		}
	}
	return Project{}, false
}

// ReadEditRaw reads the full UTF-8 text of located, refusing symlinks and files
// exceeding catalog.MaxEditBytes.
func ReadEditRaw(located Located) (string, error) {
	dir, err := safefs.OpenRoot(located.Root)
	if err != nil {
		return "", &EditError{Kind: EditErrIO, Detail: err.Error(), Wrapped: err}
	}
	defer closeQuiet(dir)

	info, err := dir.Lstat(located.Rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &EditError{Kind: EditErrNotFound}
		}
		return "", &EditError{Kind: EditErrIO, Detail: err.Error(), Wrapped: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", &EditError{Kind: EditErrSymlink}
	}
	data, err := dir.ReadFileCapped(located.Rel, catalog.MaxEditBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrSymlink) {
			return "", &EditError{Kind: EditErrSymlink, Wrapped: err}
		}
		if errors.Is(err, os.ErrNotExist) {
			return "", &EditError{Kind: EditErrNotFound, Wrapped: err}
		}
		return "", &EditError{Kind: EditErrIO, Detail: err.Error(), Wrapped: err}
	}
	if !utf8.Valid(data) {
		return "", &EditError{Kind: EditErrIO, Detail: "file is not valid UTF-8"}
	}
	return string(data), nil
}

// WriteEditIfUnchanged replaces located with text only if its current content hash
// still matches expected, refusing symlinks and writing atomically.
func WriteEditIfUnchanged(located Located, expected, text string) error {
	current, err := ReadEditRaw(located)
	if err != nil {
		return err
	}
	if ContentHash(current) != expected {
		return &EditError{Kind: EditErrChanged}
	}
	if wErr := WriteFile(located.Root, located.Rel, []byte(text)); wErr != nil {
		var libErr *LibraryError
		if errors.As(wErr, &libErr) && libErr.Kind == LibraryErrSymlink {
			return &EditError{Kind: EditErrSymlink, Wrapped: wErr}
		}
		return &EditError{Kind: EditErrIO, Detail: wErr.Error(), Wrapped: wErr}
	}
	return nil
}
