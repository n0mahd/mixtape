//go:build unix

package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// LocateSkillFolder returns the repo root and repo-relative folder path for a skill.
func LocateSkillFolder(sources Sources, home catalog.SkillHome, name string) (root, rel string, ok bool) {
	switch hv := home.Variant().(type) {
	case catalog.PrivateSkillHome:
		return sources.Knowledge, "skills/" + name, true
	case catalog.PublicSkillHome:
		if sources.PublicSkills == "" {
			return "", "", false
		}
		return sources.PublicSkills, name, true
	case catalog.ProjectSkillHome:
		proj, found := findProject(sources, hv.Project)
		if !found {
			return "", "", false
		}
		return proj.Root, ".agents/skills/" + name, true
	}
	return "", "", false
}

// MoveSkillFolder moves folder fromRel of fromRoot to toRel of toRoot (copying first
// with execute bits preserved, refusing any skipped links/.git/specials, then removing source).
func MoveSkillFolder(fromRoot, fromRel, toRoot, toRel string) error {
	fromParts, err := checkRepoRel(fromRel)
	if err != nil {
		return err
	}
	fromDir, err := openRepoRoot(fromRoot)
	if err != nil {
		return err
	}
	if linkErr := refuseLinksInRoot(fromDir, fromParts); linkErr != nil {
		closeQuiet(fromDir)
		return linkErr
	}
	closeQuiet(fromDir)

	tree, err := ReadTree(filepath.Join(fromRoot, filepath.FromSlash(strings.Join(fromParts, "/"))))
	if err != nil {
		return err
	}
	if len(tree.Skipped) > 0 {
		return &LibraryError{
			Kind: LibraryErrIO,
			Detail: fmt.Sprintf(
				"%s/%s can't be copied (a link, a .git folder or a special file), so move this skill by hand",
				fromRel, tree.Skipped[0],
			),
		}
	}
	if err := WriteTree(toRoot, toRel, tree); err != nil {
		return err
	}
	return RemoveTree(fromRoot, fromRel)
}

// ViewErrorKind categorizes why a skill file cannot be viewed.
type ViewErrorKind uint8

const (
	// ViewErrMissing indicates the file does not exist or is not a regular file.
	ViewErrMissing ViewErrorKind = iota + 1
	// ViewErrLink indicates a symlink along the path or at the file.
	ViewErrLink
	// ViewErrTooBig indicates the file exceeds the caller's byte cap.
	ViewErrTooBig
)

// ViewError explains why ReadSkillViewFile failed.
type ViewError struct {
	Kind ViewErrorKind
}

func (e ViewError) Error() string {
	switch e.Kind {
	case ViewErrMissing:
		return "missing"
	case ViewErrLink:
		return "link"
	case ViewErrTooBig:
		return "too big"
	}
	return "view error"
}

// ReadSkillViewFile reads file inside folderRel of root up to maxBytes, refusing
// links anywhere along the path and non-regular files. folderRel may be "." to
// read a validated repo-relative file directly under root.
func ReadSkillViewFile(root, folderRel, file string, maxBytes int64) ([]byte, error) {
	var fParts []string
	if folderRel != "." {
		var err error
		fParts, err = checkRepoRel(folderRel)
		if err != nil {
			return nil, ViewError{Kind: ViewErrMissing}
		}
	}
	fileParts, err := checkRepoRel(file)
	if err != nil {
		return nil, ViewError{Kind: ViewErrMissing}
	}
	allParts := append(fParts, fileParts...)
	rel := strings.Join(allParts, "/")

	dir, err := safefs.OpenRoot(root)
	if err != nil {
		return nil, ViewError{Kind: ViewErrMissing}
	}
	defer closeQuiet(dir)

	if lErr := refuseLinksInRoot(dir, allParts); lErr != nil {
		var libErr *LibraryError
		if errors.As(lErr, &libErr) && libErr.Kind == LibraryErrSymlink {
			return nil, ViewError{Kind: ViewErrLink}
		}
		return nil, ViewError{Kind: ViewErrMissing}
	}
	info, err := dir.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ViewError{Kind: ViewErrMissing}
	}
	if info.Size() > maxBytes {
		return nil, ViewError{Kind: ViewErrTooBig}
	}
	data, err := dir.ReadFileCapped(rel, maxBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return nil, ViewError{Kind: ViewErrTooBig}
		}
		if errors.Is(err, safefs.ErrSymlink) {
			return nil, ViewError{Kind: ViewErrLink}
		}
		return nil, ViewError{Kind: ViewErrMissing}
	}
	return data, nil
}

// SkillCopy describes one copy of a skill name visible to agents.
type SkillCopy struct {
	Shown   string
	Digest  string
	HasDig  bool
	InStore bool
}

// SameNamedSkills returns every skill name held in more than one place (store homes
// and outside harness folders), with each copy's exact folder digest.
func SameNamedSkills(sources Sources, cat catalog.StoreCatalog, harnesses []catalog.HarnessView) map[string][]SkillCopy {
	return SameNamedSkillsWith(sources, cat, harnesses, nil)
}

// SameNamedSkillsWith is SameNamedSkills using an optional ReadCache for folder digests.
func SameNamedSkillsWith(sources Sources, cat catalog.StoreCatalog, harnesses []catalog.HarnessView, cache *ReadCache) map[string][]SkillCopy {
	type place struct {
		shown   string
		folder  string
		inStore bool
	}
	places := make(map[string][]place)
	for _, s := range cat.Skills {
		root, rel, ok := LocateSkillFolder(sources, s.Home, string(s.Name))
		if !ok {
			continue
		}
		folder := filepath.Join(root, filepath.FromSlash(rel))
		places[string(s.Name)] = append(places[string(s.Name)], place{
			shown:   sources.Display(folder),
			folder:  folder,
			inStore: true,
		})
	}
	layouts := harness.Layouts()
	for _, h := range harnesses {
		var layout *harness.Layout
		hk := kernelKindToHarness(h.Kind)
		for i := range layouts {
			if layouts[i].Kind == hk {
				layout = &layouts[i]
				break
			}
		}
		if layout == nil {
			continue
		}
		n := min(len(h.SkillDirs), len(layout.SkillDirs))
		for i := range n {
			dir := h.SkillDirs[i]
			relDir := layout.SkillDirs[i]
			for _, e := range dir.Entries {
				out, ok := e.(catalog.SkillOutside)
				if !ok {
					continue
				}
				folder := filepath.Join(sources.Home, filepath.FromSlash(relDir), out.SkillName)
				shown := sources.Display(folder)
				list := places[out.SkillName]
				dup := false
				for _, p := range list {
					if p.shown == shown {
						dup = true
						break
					}
				}
				if !dup {
					places[out.SkillName] = append(list, place{
						shown:   shown,
						folder:  folder,
						inStore: false,
					})
				}
			}
		}
	}

	out := make(map[string][]SkillCopy)
	for name, list := range places {
		if len(list) <= 1 {
			continue
		}
		copies := make([]SkillCopy, 0, len(list))
		for _, p := range list {
			var dig string
			var hasDig bool
			if cache != nil {
				dig, hasDig = cache.ExactDigest(p.folder)
			} else if tree, err := ReadTree(p.folder); err == nil {
				dig, hasDig = tree.ExactDigest()
			}
			copies = append(copies, SkillCopy{
				Shown:   p.shown,
				Digest:  dig,
				HasDig:  hasDig,
				InStore: p.inStore,
			})
		}
		out[name] = copies
	}
	return out
}
