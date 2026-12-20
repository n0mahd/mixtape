package client

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// Checkout identifies a local git checkout matching a registered project remote.
type Checkout struct {
	Name   string
	Dir    string
	Remote string
}

// DiscoverCheckouts searches roots for direct child directories whose git remote
// matches one of the registered project references from the signed manifest.
func DiscoverCheckouts(roots []string, projects []crypto.ProjectRef) []Checkout {
	if len(roots) == 0 || len(projects) == 0 {
		return nil
	}
	byNorm := make(map[string]crypto.ProjectRef, len(projects))
	for _, p := range projects {
		if norm := normalizeGitRemote(p.Remote); norm != "" {
			byNorm[norm] = p
		}
	}
	if len(byNorm) == 0 {
		return nil
	}

	var found []Checkout
	seenDirs := make(map[string]struct{})
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(root, e.Name())
			if _, seen := seenDirs[dir]; seen {
				continue
			}
			urls := store.GitRemotes(dir)
			for _, u := range urls {
				if ref, ok := byNorm[normalizeGitRemote(u)]; ok {
					seenDirs[dir] = struct{}{}
					found = append(found, Checkout{
						Name:   ref.Name,
						Dir:    dir,
						Remote: ref.Remote,
					})
					break
				}
			}
		}
	}
	slices.SortFunc(found, func(a, b Checkout) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Dir, b.Dir)
	})
	return found
}

// ProjectCheckoutSummary summarizes one local project checkout and its skills for Local Mixtape.
type ProjectCheckoutSummary struct {
	Name   string
	Dir    string
	Shown  string
	Skills []ProjectSkillSummary
}

// ProjectSkillSummary names one skill inside a local project checkout.
type ProjectSkillSummary struct {
	Name        string
	Description string
	RelPath     string
}

// FoundProjectCheckouts lists discovered project checkouts and their local `.agents/skills` / `.claude/skills`.
func FoundProjectCheckouts(paths Paths, cfg Config) []ProjectCheckoutSummary {
	st, err := LoadState(paths.State)
	if err != nil {
		return nil
	}
	checkouts := DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), st.LastProjects)
	out := make([]ProjectCheckoutSummary, 0, len(checkouts))
	for _, co := range checkouts {
		skills := readProjectCheckoutSkills(co.Dir)
		out = append(out, ProjectCheckoutSummary{
			Name:   co.Name,
			Dir:    co.Dir,
			Shown:  DisplayPath(paths.Home, co.Dir),
			Skills: skills,
		})
	}
	return out
}

func readProjectCheckoutSkills(repoDir string) []ProjectSkillSummary {
	seen := make(map[string]struct{})
	var out []ProjectSkillSummary
	for _, base := range []string{".agents/skills", ".claude/skills"} {
		dir := filepath.Join(repoDir, filepath.FromSlash(base))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			name := e.Name()
			if _, ok := seen[name]; ok {
				continue
			}
			rel := base + "/" + name + "/SKILL.md"
			raw, rErr := safefs.ReadBoundedRegular(filepath.Join(repoDir, filepath.FromSlash(rel)), 256*1024)
			if rErr != nil {
				continue
			}
			desc := ""
			if fm, fmErr := store.ParseSkillFrontmatter(string(raw)); fmErr == nil {
				desc = fm.Description
			}
			seen[name] = struct{}{}
			out = append(out, ProjectSkillSummary{
				Name:        name,
				Description: desc,
				RelPath:     rel,
			})
		}
	}
	slices.SortFunc(out, func(a, b ProjectSkillSummary) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func normalizeGitRemote(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if rest, ok := strings.CutPrefix(s, "git@"); ok {
		if host, path, okColon := strings.Cut(rest, ":"); okColon {
			return strings.ToLower(host) + "/" + strings.TrimPrefix(path, "/")
		}
	}
	for _, scheme := range []string{"https://", "http://", "ssh://"} {
		if rest, ok := strings.CutPrefix(s, scheme); ok {
			if idx := strings.IndexByte(rest, '@'); idx >= 0 {
				rest = rest[idx+1:]
			}
			if host, path, okSlash := strings.Cut(rest, "/"); okSlash {
				return strings.ToLower(host) + "/" + strings.TrimPrefix(path, "/")
			}
		}
	}
	return strings.ToLower(s)
}
