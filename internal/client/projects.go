package client

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// OpenProjectSkill reads a project skill's SKILL.md from a discovered local checkout.
func OpenProjectSkill(paths Paths, cfg Config, projectName, skillName string) (co ProjectCheckoutSummary, relPath, content string, err error) {
	checkouts := FoundProjectCheckouts(paths, cfg)
	for _, c := range checkouts {
		if c.Name != projectName {
			continue
		}
		for _, sk := range c.Skills {
			if sk.Name != skillName {
				continue
			}
			full := filepath.Join(c.Dir, filepath.FromSlash(sk.RelPath))
			raw, rErr := safefs.ReadBoundedRegular(full, 1024*1024)
			if rErr != nil {
				return c, sk.RelPath, "", rErr
			}
			return c, sk.RelPath, string(raw), nil
		}
		return c, "", "", fmt.Errorf("skill %q not found in project %q", skillName, projectName)
	}
	return ProjectCheckoutSummary{}, "", "", fmt.Errorf("project checkout %q not found on this machine", projectName)
}

// SaveProjectSkillResult describes the outcome of committing a local project skill edit.
type SaveProjectSkillResult struct {
	Unchanged bool
	ShortSHA  string
}

// SaveProjectSkill refuses secret-bearing text, writes the edited SKILL.md
// atomically, and commits it to the local project checkout without pushing.
func SaveProjectSkill(paths Paths, cfg Config, projectName, skillName, newContent string) (SaveProjectSkillResult, error) {
	if _, found := secret.FirstLine(newContent); found {
		return SaveProjectSkillResult{}, fmt.Errorf("refusing to save: text looks like it contains a secret or token")
	}
	co, relPath, current, err := OpenProjectSkill(paths, cfg, projectName, skillName)
	if err != nil {
		return SaveProjectSkillResult{}, err
	}
	normalized := strings.ReplaceAll(newContent, "\r\n", "\n")
	if normalized == current {
		return SaveProjectSkillResult{Unchanged: true}, nil
	}
	repo, err := git.Open(co.Dir)
	if err != nil {
		return SaveProjectSkillResult{}, fmt.Errorf("cannot open git repo %s: %w", co.Dir, err)
	}
	if cleanErr := repo.EnsureClean(relPath); cleanErr != nil {
		return SaveProjectSkillResult{}, fmt.Errorf("%s has uncommitted changes; commit or stash them first", relPath)
	}
	full := filepath.Join(co.Dir, filepath.FromSlash(relPath))
	if wErr := safefs.WriteAtomicPath(full, []byte(normalized), 0o644); wErr != nil {
		return SaveProjectSkillResult{}, wErr
	}
	sha, cErr := repo.CommitFile(relPath, git.WithMixtapeTrailer(fmt.Sprintf("Update skill %s", skillName)), "")
	if cErr != nil {
		if restoreErr := os.WriteFile(full, []byte(current), 0o644); restoreErr != nil { //nolint:gosec // rollback
			_ = restoreErr
		}
		return SaveProjectSkillResult{}, cErr
	}
	short := sha
	if len(short) > 8 {
		short = short[:8]
	}
	return SaveProjectSkillResult{ShortSHA: short}, nil
}
