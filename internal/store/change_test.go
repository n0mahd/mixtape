package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/catalog"
)

func TestRunChangeCommitsCleanly(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "knowledge")
	initTestRepo(t, repoDir)
	mustWriteTestFile(t, filepath.Join(repoDir, "AGENTS.md"), "# Initial\n")
	mustGit(t, repoDir, "add", "AGENTS.md")
	mustGit(t, repoDir, "commit", "-q", "-m", "initial")

	var mu sync.Mutex
	outcome, err := RunChange(&mu, false, []RepoChange{
		{
			Kind:    catalog.RepoKnowledge{},
			Root:    repoDir,
			Paths:   []string{"AGENTS.md"},
			Message: "Edit instructions in Mixtape",
		},
	}, func() error {
		return WriteFile(repoDir, "AGENTS.md", []byte("# Updated\n"))
	})
	if err != nil {
		t.Fatalf("RunChange failed: %v", err)
	}
	if !outcome.Committed || outcome.SHA == "" {
		t.Fatalf("expected committed outcome, got %+v", outcome)
	}
	data, err := os.ReadFile(filepath.Join(repoDir, "AGENTS.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || string(data) != "# Updated\n" {
		t.Fatalf("AGENTS.md = (%q, %v)", string(data), err)
	}
	status := mustGit(t, repoDir, "status", "--porcelain")
	if status != "" {
		t.Fatalf("expected clean working tree, got:\n%s", status)
	}
}

func TestRunChangeRollsBackOnError(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "knowledge")
	initTestRepo(t, repoDir)
	mustWriteTestFile(t, filepath.Join(repoDir, "AGENTS.md"), "# Original\n")
	mustGit(t, repoDir, "add", "AGENTS.md")
	mustGit(t, repoDir, "commit", "-q", "-m", "initial")
	headBefore := mustGit(t, repoDir, "rev-parse", "HEAD")

	var mu sync.Mutex
	_, err := RunChange(&mu, false, []RepoChange{
		{
			Kind:    catalog.RepoKnowledge{},
			Root:    repoDir,
			Paths:   []string{"AGENTS.md", "memory/new.md"},
			Message: "Should roll back",
		},
	}, func() error {
		if err := WriteFile(repoDir, "AGENTS.md", []byte("# Mutated before error\n")); err != nil {
			return err
		}
		if err := WriteFile(repoDir, "memory/new.md", []byte("Should disappear\n")); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil {
		t.Fatalf("expected error from RunChange")
	}

	data, err := os.ReadFile(filepath.Join(repoDir, "AGENTS.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || string(data) != "# Original\n" {
		t.Fatalf("AGENTS.md not restored: (%q, %v)", string(data), err)
	}
	if _, err := os.Lstat(filepath.Join(repoDir, "memory", "new.md")); !os.IsNotExist(err) {
		t.Fatalf("new file memory/new.md should have been removed on rollback")
	}
	if headAfter := mustGit(t, repoDir, "rev-parse", "HEAD"); headAfter != headBefore {
		t.Fatalf("HEAD changed on error rollback: %s != %s", headAfter, headBefore)
	}
}

func TestRunChangeRollsBackOnPanic(t *testing.T) {
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "knowledge")
	initTestRepo(t, repoDir)
	mustWriteTestFile(t, filepath.Join(repoDir, "AGENTS.md"), "# Stable\n")
	mustGit(t, repoDir, "add", "AGENTS.md")
	mustGit(t, repoDir, "commit", "-q", "-m", "initial")
	headBefore := mustGit(t, repoDir, "rev-parse", "HEAD")

	var mu sync.Mutex
	_, err := RunChange(&mu, false, []RepoChange{
		{
			Kind:    catalog.RepoKnowledge{},
			Root:    repoDir,
			Paths:   []string{"AGENTS.md", "skills/new-skill/SKILL.md"},
			Message: "Should roll back on panic",
		},
	}, func() error {
		if err := WriteFile(repoDir, "AGENTS.md", []byte("# Corrupted before panic\n")); err != nil {
			return err
		}
		if err := WriteFile(repoDir, "skills/new-skill/SKILL.md", []byte("---\ndescription: x\n---\n")); err != nil {
			return err
		}
		panic("simulated crash inside apply")
	})
	if err == nil || !strings.Contains(err.Error(), "stopped unexpectedly") {
		t.Fatalf("expected caught panic error from RunChange, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repoDir, "AGENTS.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || string(data) != "# Stable\n" {
		t.Fatalf("AGENTS.md not restored after panic: (%q, %v)", string(data), err)
	}
	if _, err := os.Lstat(filepath.Join(repoDir, "skills", "new-skill", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("new file should have been removed on panic rollback")
	}
	if headAfter := mustGit(t, repoDir, "rev-parse", "HEAD"); headAfter != headBefore {
		t.Fatalf("HEAD changed on panic rollback: %s != %s", headAfter, headBefore)
	}
}

func TestRunChangeRefusesDirtyPathAndMultiRepoLockFailure(t *testing.T) {
	tmp := t.TempDir()
	repoA := filepath.Join(tmp, "repo-a")
	repoB := filepath.Join(tmp, "repo-b")
	initTestRepo(t, repoA)
	initTestRepo(t, repoB)

	mustWriteTestFile(t, filepath.Join(repoA, "a.md"), "a1\n")
	mustGit(t, repoA, "add", "a.md")
	mustGit(t, repoA, "commit", "-q", "-m", "init a")

	mustWriteTestFile(t, filepath.Join(repoB, "b.md"), "b1\n")
	mustGit(t, repoB, "add", "b.md")
	mustGit(t, repoB, "commit", "-q", "-m", "init b")

	// Dirty path pre-check must refuse before running apply.
	mustWriteTestFile(t, filepath.Join(repoA, "a.md"), "dirty uncommitted\n")
	var mu sync.Mutex
	applied := false
	_, err := RunChange(&mu, false, []RepoChange{
		{Kind: catalog.RepoKnowledge{}, Root: repoA, Paths: []string{"a.md"}, Message: "update a"},
	}, func() error {
		applied = true
		return nil
	})
	if err == nil || applied {
		t.Fatalf("expected dirty path refusal without running apply (err=%v, applied=%v)", err, applied)
	}
	mustWriteTestFile(t, filepath.Join(repoA, "a.md"), "a1\n")

	// Simulate locked .git/index.lock on repoB so repoB commit fails after repoA commits;
	// verify repoB working tree is rolled back cleanly.
	indexLock := filepath.Join(repoB, ".git", "index.lock")
	mustWriteTestFile(t, indexLock, "locked")
	defer removeQuiet(indexLock)

	_, err = RunChange(&mu, false, []RepoChange{
		{Kind: catalog.RepoKnowledge{}, Root: repoA, Paths: []string{"a.md"}, Message: "update a"},
		{Kind: catalog.RepoPublicSkills{}, Root: repoB, Paths: []string{"b.md"}, Message: "update b"},
	}, func() error {
		if wErr := WriteFile(repoA, "a.md", []byte("a2\n")); wErr != nil {
			return wErr
		}
		return WriteFile(repoB, "b.md", []byte("b2\n"))
	})
	if err == nil {
		t.Fatalf("expected error when repoB .git/index.lock blocks commit")
	}
	gotB, err := os.ReadFile(filepath.Join(repoB, "b.md")) // #nosec G304 -- test path inside TempDir
	if err != nil || strings.TrimSpace(string(gotB)) != "b1" {
		t.Fatalf("repoB b.md not restored after commit failure: %q", string(gotB))
	}
}
