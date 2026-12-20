//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/git"
)

// RepoChange describes one repository's portion of a transactional change.
type RepoChange struct {
	Kind    catalog.RepoKind
	Root    string
	Paths   []string
	Message string
}

// ChangeOutcome reports the result of RunChange / RunChangeWith.
type ChangeOutcome struct {
	Committed bool
	Kinds     []catalog.RepoKind
	SHA       string
	Pushed    *bool
}

func shownRepoName(root string) string {
	return filepath.Base(root)
}

// RewritePlacements reads mixtape/placements.toml fresh, passes it to edit, and
// atomically writes it back only when modified. Refuses if changed concurrently.
func RewritePlacements(knowledge string, edit func(*catalog.Placements) error) error {
	placements, hash, err := ReadPlacements(knowledge)
	if err != nil {
		return &userError{msg: fmt.Sprintf("%s.", err)}
	}
	before := renderPlacementsBody(placements)
	if err := edit(&placements); err != nil {
		return err
	}
	if renderPlacementsBody(placements) != before {
		if _, err := WritePlacements(knowledge, placements, hash); err != nil {
			return &userError{msg: fmt.Sprintf("%s.", err)}
		}
	}
	return nil
}

func openCheckedRepos(repos []RepoChange, open func(string) (*git.Repo, error)) ([]*git.Repo, error) {
	opened := make([]*git.Repo, 0, len(repos))
	for _, ch := range repos {
		repo, err := open(ch.Root)
		if err != nil {
			return nil, err
		}
		for _, prev := range opened {
			if prev.Root() == repo.Root() {
				return nil, &userError{msg: fmt.Sprintf("%s is listed twice in one change.", shownRepoName(ch.Root))}
			}
		}
		if reqBranch, hasReq := ch.Kind.RequiredBranch(); hasReq {
			actual, bErr := repo.CurrentBranch()
			if bErr != nil {
				return nil, bErr
			}
			if actual != reqBranch {
				got := actual
				if got == "" {
					got = "no branch"
				}
				return nil, &userError{msg: fmt.Sprintf(
					"%s is on %s, not %s. Changes commit to %s; switch branch first. Nothing changed.",
					shownRepoName(ch.Root), got, reqBranch, reqBranch,
				)}
			}
		}
		dirty, dErr := repo.DirtyPaths(ch.Paths)
		if dErr != nil {
			return nil, dErr
		}
		for i, isDirty := range dirty {
			if isDirty {
				return nil, &userError{msg: fmt.Sprintf(
					"%s has uncommitted changes made outside Mixtape. Commit or discard them first; nothing changed.",
					filepath.Join(shownRepoName(ch.Root), ch.Paths[i]),
				)}
			}
		}
		opened = append(opened, repo)
	}
	return opened, nil
}

type savedEntry struct {
	rel   string
	saved Saved
}

func findVanished(root string, entries []savedEntry) (string, bool) {
	for _, entry := range entries {
		if entry.saved.Kind == SavedMissing {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(entry.rel))); err != nil {
			return entry.rel, true
		}
	}
	return "", false
}

func notInGitMsg(root, rel string, committedIn []string) string {
	msg := fmt.Sprintf(
		"%s isn't in git, so Mixtape couldn't undo deleting it; delete it by hand.",
		filepath.Join(shownRepoName(root), rel),
	)
	if len(committedIn) == 0 {
		return msg + " Nothing changed."
	}
	return msg + " " + strings.Join(committedIn, " and ") + " already has its part committed."
}

func commitFailedMsg(root string, err error, committedIn []string) string {
	text := err.Error()
	var msg string
	if strings.Contains(text, "tell me who you are") || strings.Contains(text, "empty ident") {
		msg = fmt.Sprintf(
			"%s has no git name and email set, so git won't commit. Set user.name and user.email in it, then try again.",
			shownRepoName(root),
		)
	} else {
		msg = fmt.Sprintf("The commit in %s failed: %s", shownRepoName(root), text)
	}
	if len(committedIn) == 0 {
		return msg + " Nothing changed."
	}
	return msg + fmt.Sprintf(
		" %s already has its part committed, so the item is in both places for now; nothing is lost.",
		strings.Join(committedIn, " and "),
	)
}

// RunChange executes a transactional multi-repo change under lock:
// verifies branch and clean paths, snapshots pre-change files, executes apply
// (rolling back cleanly on BOTH error AND panic via defer recover()), commits
// each repo's paths in order, and pushes those allowed by RepoKind.MayPush.
func RunChange(lock *sync.Mutex, pushAfterSave bool, repos []RepoChange, apply func() error) (ChangeOutcome, error) {
	return RunChangeWith(lock, pushAfterSave, repos, apply, git.Open)
}

// RunChangeWith is RunChange with a custom repository opener.
func RunChangeWith(
	lock *sync.Mutex,
	pushAfterSave bool,
	repos []RepoChange,
	apply func() error,
	open func(string) (*git.Repo, error),
) (ChangeOutcome, error) {
	if lock != nil {
		lock.Lock()
		defer lock.Unlock()
	}
	opened, err := openCheckedRepos(repos, open)
	if err != nil {
		return ChangeOutcome{}, err
	}

	saved := make([][]savedEntry, len(repos))
	for i, ch := range repos {
		kept := make([]savedEntry, 0, len(ch.Paths))
		for _, rel := range ch.Paths {
			s, sErr := SavePath(ch.Root, rel)
			if sErr != nil {
				return ChangeOutcome{}, fmt.Errorf(
					"%s can't be changed safely (%w); nothing changed",
					filepath.Join(shownRepoName(ch.Root), rel), sErr,
				)
			}
			kept = append(kept, savedEntry{rel: rel, saved: s})
		}
		saved[i] = kept
	}

	restoreFrom := func(from int) {
		for i := from; i < len(repos); i++ {
			ch := repos[i]
			repo := opened[i]
			for _, entry := range saved[i] {
				if pbErr := PutBack(ch.Root, entry.rel, entry.saved); pbErr != nil {
					_ = pbErr
				}
			}
			if rErr := repo.RestorePaths(ch.Paths); rErr != nil {
				_ = rErr
			}
		}
	}

	// Execute apply with full panic protection matching Rust's catch_unwind invariant.
	panicked, applyErr := runApplySafely(apply)
	if panicked {
		restoreFrom(0)
		return ChangeOutcome{}, &userError{msg: "The change stopped unexpectedly. Nothing changed."}
	}
	if applyErr != nil {
		restoreFrom(0)
		return ChangeOutcome{}, &userError{msg: fmt.Sprintf("%s Nothing changed.", applyErr)}
	}

	var kinds []catalog.RepoKind
	firstSHA := ""
	var committedIn []string
	for i, ch := range repos {
		repo := opened[i]
		reqBranch, _ := ch.Kind.RequiredBranch()
		sha, cErr := repo.CommitPaths(ch.Paths, ch.Message, reqBranch)
		if cErr == nil {
			if firstSHA == "" {
				firstSHA = sha
			}
			kinds = append(kinds, ch.Kind)
			committedIn = append(committedIn, shownRepoName(ch.Root))
			continue
		}
		if errors.Is(cErr, git.ErrNothingToCommit) {
			if vanishedRel, ok := findVanished(ch.Root, saved[i]); ok {
				restoreFrom(i)
				return ChangeOutcome{}, errors.New(notInGitMsg(ch.Root, vanishedRel, committedIn))
			}
			continue
		}
		restoreFrom(i)
		return ChangeOutcome{}, errors.New(commitFailedMsg(ch.Root, cErr, committedIn))
	}

	if firstSHA == "" {
		return ChangeOutcome{Committed: false}, nil
	}

	var pushed *bool
	for i, ch := range repos {
		repo := opened[i]
		if slices.Contains(kinds, ch.Kind) && ch.Kind.MayPush(pushAfterSave) {
			ok := repo.Push() == nil
			if pushed == nil {
				v := ok
				pushed = &v
			} else {
				v := *pushed && ok
				pushed = &v
			}
		}
	}

	return ChangeOutcome{
		Committed: true,
		Kinds:     kinds,
		SHA:       firstSHA,
		Pushed:    pushed,
	}, nil
}

func runApplySafely(apply func() error) (panicked bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
		}
	}()
	return false, apply()
}
