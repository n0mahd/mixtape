package hubapi

import (
	"fmt"
	"path/filepath"
	"sort"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/store"
)

// TidyDuplicate represents a skill present in both Global and one or more
// project repositories so the owner can choose which copy to keep.
type TidyDuplicate struct {
	Name       kernel.Slug       `json:"name"`
	GlobalHome catalog.SkillHome `json:"global_home"`
	Projects   []kernel.Slug     `json:"projects"`
	GlobalDesc string            `json:"global_description"`
}

// FindTidyDuplicates inspects cat and returns all skills that exist in both
// Global (private/public) and at least one registered project.
func FindTidyDuplicates(cat *catalog.StoreCatalog) []TidyDuplicate {
	if cat == nil {
		return nil
	}
	globalByName := map[kernel.Slug]catalog.Skill{}
	projByName := map[kernel.Slug][]kernel.Slug{}
	for _, sk := range cat.Skills {
		if sk.Home.Scope().IsGlobal() {
			if prev, exists := globalByName[sk.Name]; !exists || prev.Home.Kind != catalog.SkillHomePrivate {
				globalByName[sk.Name] = sk
			}
		} else {
			projByName[sk.Name] = append(projByName[sk.Name], sk.Home.Project)
		}
	}
	var out []TidyDuplicate
	for name, gsk := range globalByName {
		projs := projByName[name]
		if len(projs) == 0 {
			continue
		}
		sort.Slice(projs, func(i, j int) bool { return projs[i] < projs[j] })
		out = append(out, TidyDuplicate{
			Name:       name,
			GlobalHome: gsk.Home,
			Projects:   projs,
			GlobalDesc: gsk.Description,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// TidyKeepGlobal removes a project's duplicate copy of skill name so Global's
// copy governs, committing the removal through CommitAs.
func TidyKeepGlobal(s *State, actor Actor, project, name kernel.Slug) (store.ChangeOutcome, error) {
	if s == nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrReadOnly}
	}
	root, ok := projectRootFor(s.Sources, project)
	if !ok {
		return store.ChangeOutcome{}, &ChangeError{
			Kind:    ChangeErrRefused,
			Message: fmt.Sprintf("Project %q is not registered.", project),
		}
	}
	rel := filepath.ToSlash(filepath.Join(".agents", "skills", string(name)))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoProject{Slug: project},
		Root:    root,
		Paths:   []string{rel},
		Message: fmt.Sprintf("Remove duplicate project skill %s (keep Global)", name),
	}}
	return CommitAs(s, actor, repos, func() error {
		return store.RemoveTree(root, rel)
	})
}

// TidyKeepProject removes Global's copy of skill name so the project's copy
// governs, cleaning up its placements entry in the same commit.
func TidyKeepProject(s *State, actor Actor, home catalog.SkillHome, name kernel.Slug) (store.ChangeOutcome, error) {
	if s == nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrReadOnly}
	}
	if home.Kind != catalog.SkillHomePrivate {
		return store.ChangeOutcome{}, &ChangeError{
			Kind:    ChangeErrRefused,
			Message: "Only private Global skills can be removed by Tidy up.",
		}
	}
	root := s.Sources.Knowledge
	rel := filepath.ToSlash(filepath.Join("skills", string(name)))
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{rel, catalog.PlacementsFile},
		Message: fmt.Sprintf("Remove Global skill %s (keep in project)", name),
	}}
	return CommitAs(s, actor, repos, func() error {
		if err := store.RemoveTree(root, rel); err != nil {
			return err
		}
		return store.RewritePlacements(root, func(p *catalog.Placements) error {
			p.Remove(home, name)
			return nil
		})
	})
}
