//go:build unix

package git_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/git"
)

func filesIn(t *testing.T, dir, rev string) string {
	t.Helper()
	return sh(t, dir, "show", "--name-only", "--format=", rev)
}

func TestCommitsOnlyTheFileAndLeavesOtherChangesAlone(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	writeFile(t, filepath.Join(dir, "b.md"), "b dirty\n")
	writeFile(t, filepath.Join(dir, "c.md"), "c staged\n")
	sh(t, dir, "add", "c.md")
	before := sh(t, dir, "status", "--porcelain")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sha, err := repo.CommitFile("a.md", "Edit a", "main")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if sha != shTrim(t, dir, "rev-parse", "HEAD") || len(sha) != 40 {
		t.Fatalf("sha = %q", sha)
	}
	if got := strings.TrimSpace(filesIn(t, dir, "HEAD")); got != "a.md" {
		t.Fatalf("files in HEAD = %q", got)
	}
	if got := sh(t, dir, "show", "HEAD:a.md"); got != "a v2\n" {
		t.Fatalf("HEAD:a.md = %q", got)
	}
	if got := shTrim(t, dir, "log", "-1", "--format=%an <%ae>%n%B"); got != "Test <test@example.invalid>\nEdit a\n\nMixtape-Change: hub" {
		t.Fatalf("log = %q", got)
	}
	if after := sh(t, dir, "status", "--porcelain"); after != " M b.md\nM  c.md\n" {
		t.Fatalf("status after = %q", after)
	}
	if !strings.Contains(before, " M b.md") || !strings.Contains(before, "M  c.md") {
		t.Fatalf("status before = %q", before)
	}
	if cached := shTrim(t, dir, "diff", "--cached", "--name-only"); cached != "c.md" {
		t.Fatalf("cached = %q", cached)
	}
	if clean, cErr := repo.IsClean("a.md"); cErr != nil || !clean {
		t.Fatalf("IsClean(a.md) = (%v, %v)", clean, cErr)
	}
	if clean, cErr := repo.IsClean("b.md"); cErr != nil || clean {
		t.Fatalf("IsClean(b.md) = (%v, %v)", clean, cErr)
	}
	if eErr := repo.EnsureClean("c.md"); !errors.Is(eErr, git.ErrDirty) {
		t.Fatalf("EnsureClean(c.md) = %v, want ErrDirty", eErr)
	}
}

func TestCommitsANewUntrackedFileAlone(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "notes", "new.md"), "new\n")
	writeFile(t, filepath.Join(dir, "other.md"), "untracked too\n")
	writeFile(t, filepath.Join(dir, "c.md"), "c staged\n")
	sh(t, dir, "add", "c.md")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if clean, cErr := repo.IsClean("notes/new.md"); cErr != nil || clean {
		t.Fatalf("IsClean(notes/new.md) = (%v, %v)", clean, cErr)
	}
	if _, err := repo.CommitFile("notes/new.md", "Add note", ""); err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if got := strings.TrimSpace(filesIn(t, dir, "HEAD")); got != "notes/new.md" {
		t.Fatalf("HEAD files = %q", got)
	}
	if got := sh(t, dir, "status", "--porcelain"); got != "M  c.md\n?? other.md\n" {
		t.Fatalf("status = %q", got)
	}
}

func TestUnchangedFileIsNothingToCommit(t *testing.T) {
	dir := fixture(t)
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, cErr := repo.CommitFile("a.md", "noop", ""); !errors.Is(cErr, git.ErrNothingToCommit) {
		t.Fatalf("CommitFile unchanged = %v, want ErrNothingToCommit", cErr)
	}
	writeFile(t, filepath.Join(dir, "a.md"), "a staged\n")
	sh(t, dir, "add", "a.md")
	writeFile(t, filepath.Join(dir, "a.md"), "a.md v1\n")
	if _, cErr := repo.CommitFile("a.md", "noop", ""); !errors.Is(cErr, git.ErrNothingToCommit) {
		t.Fatalf("CommitFile reverted = %v, want ErrNothingToCommit", cErr)
	}
	if count := shTrim(t, dir, "rev-list", "--count", "HEAD"); count != "1" {
		t.Fatalf("commit count = %q, want 1", count)
	}
}

func TestWrongBranchFailsBeforeCommitting(t *testing.T) {
	dir := fixture(t)
	sh(t, dir, "switch", "--quiet", "-c", "feature")
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if b, bErr := repo.CurrentBranch(); bErr != nil || b != "feature" {
		t.Fatalf("CurrentBranch = (%q, %v)", b, bErr)
	}
	_, err = repo.CommitFile("a.md", "Edit", "main")
	var wb *git.WrongBranchError
	if !errors.As(err, &wb) || wb.Expected != "main" || wb.Actual != "feature" {
		t.Fatalf("err = %v, want WrongBranchError(main, feature)", err)
	}

	sh(t, dir, "switch", "--quiet", "--detach", "HEAD")
	if b, bErr := repo.CurrentBranch(); bErr != nil || b != "" {
		t.Fatalf("CurrentBranch detached = (%q, %v)", b, bErr)
	}
	_, err = repo.CommitFile("a.md", "Edit", "main")
	wb = nil
	if !errors.As(err, &wb) || wb.Actual != "" {
		t.Fatalf("err detached = %v, want WrongBranchError with empty Actual", err)
	}
	if count := shTrim(t, dir, "rev-list", "--count", "HEAD"); count != "1" {
		t.Fatalf("commit count = %q, want 1", count)
	}
}

func TestOpenRefusesSubfoldersAndNonRepos(t *testing.T) {
	dir := fixture(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if _, err := git.Open(sub); !errors.Is(err, git.ErrNotARepo) {
		t.Fatalf("Open(sub) = %v, want ErrNotARepo", err)
	}
	plain := t.TempDir()
	if _, err := git.Open(plain); !errors.Is(err, git.ErrNotARepo) {
		t.Fatalf("Open(plain) = %v, want ErrNotARepo", err)
	}
	if _, err := git.Open(filepath.Join(dir, "missing")); !errors.Is(err, git.ErrNotARepo) {
		t.Fatalf("Open(missing) = %v, want ErrNotARepo", err)
	}
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open(dir): %v", err)
	}
	canon, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if repo.Root() != canon {
		t.Fatalf("Root() = %q, want %q", repo.Root(), canon)
	}
}

func TestEscapingAndAbsolutePathsAreRefused(t *testing.T) {
	dir := fixture(t)
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, bad := range []string{"../a.md", "sub/../../x", "/etc/passwd", "", "./a.md"} {
		if _, cErr := repo.CommitFile(bad, "x", ""); !errors.Is(cErr, git.ErrInvalidPath) {
			t.Fatalf("CommitFile(%q) = %v, want ErrInvalidPath", bad, cErr)
		}
		if _, cErr := repo.IsClean(bad); !errors.Is(cErr, git.ErrInvalidPath) {
			t.Fatalf("IsClean(%q) = %v, want ErrInvalidPath", bad, cErr)
		}
	}
}

func TestPathspecMagicIsTakenLiterally(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "b.md"), "b dirty\n")
	writeFile(t, filepath.Join(dir, ":(glob)*.md"), "odd name\n")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := repo.CommitFile(":(glob)*.md", "odd", ""); err != nil {
		t.Fatalf("CommitFile magic: %v", err)
	}
	if got := strings.TrimSpace(filesIn(t, dir, "HEAD")); got != ":(glob)*.md" {
		t.Fatalf("HEAD files = %q", got)
	}
	if got := sh(t, dir, "status", "--porcelain"); got != " M b.md\n" {
		t.Fatalf("status = %q", got)
	}
}

func TestIgnoredNamesWhatGitIgnores(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, ".gitignore"), "*.local.md\na.md\n")
	writeFile(t, filepath.Join(dir, ".git", "info", "exclude"), "/notes.txt\n")
	for _, f := range []string{"CLAUDE.local.md", "notes.txt", "kept.md"} {
		writeFile(t, filepath.Join(dir, f), "x\n")
	}
	writeFile(t, filepath.Join(dir, ".claude", "CLAUDE.local.md"), "x\n")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ignored := func(rel string) bool {
		t.Helper()
		v, iErr := repo.IsIgnored(rel)
		if iErr != nil {
			t.Fatalf("IsIgnored(%q): %v", rel, iErr)
		}
		return v
	}
	if !ignored("CLAUDE.local.md") || !ignored(".claude/CLAUDE.local.md") || !ignored("notes.txt") {
		t.Fatal("expected ignored files to be reported ignored")
	}
	if ignored("kept.md") || ignored("missing.md") || ignored("a.md") {
		t.Fatal("expected tracked/non-ignored files not to be reported ignored")
	}
	if _, badErr := repo.IsIgnored("../x"); !errors.Is(badErr, git.ErrInvalidPath) {
		t.Fatalf("IsIgnored(../x) = %v, want ErrInvalidPath", badErr)
	}
}

func TestRepoHooksNeverRun(t *testing.T) {
	dir := fixture(t)
	marker := filepath.Join(dir, "hook-ran")
	hook := fmt.Sprintf("#!/bin/sh\ntouch '%s'\nexit 1\n", marker)
	for _, name := range []string{"pre-commit", "commit-msg", "post-commit", "pre-push"} {
		hp := filepath.Join(dir, ".git", "hooks", name)
		writeFile(t, hp, hook)
		//nolint:gosec // G302: executable git hook script in temp test repo.
		if err := os.Chmod(hp, 0o755); err != nil {
			t.Fatalf("chmod hook: %v", err)
		}
	}
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := repo.CommitFile("a.md", "Edit", ""); err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("a repo hook ran")
	}
	// Sanity check: plain git commit DOES run the hook.
	writeFile(t, filepath.Join(dir, "b.md"), "b v2\n")
	cmd := exec.CommandContext(context.Background(), "git", "commit", "-q", "-m", "x", "--", "b.md")
	cmd.Dir = dir
	if plainErr := cmd.Run(); plainErr == nil {
		t.Fatal("expected plain git commit to fail via pre-commit hook")
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("expected plain git commit to trigger hook marker: %v", statErr)
	}
}

func TestPushToLocalBareRemote(t *testing.T) {
	dir := fixture(t)
	remote := t.TempDir()
	sh(t, remote, "init", "--quiet", "--bare")
	sh(t, dir, "remote", "add", "origin", remote)
	sh(t, dir, "push", "--quiet", "-u", "origin", "main")

	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	sha, err := repo.CommitFile("a.md", "Edit", "")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if err := repo.Push(); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got := shTrim(t, remote, "rev-parse", "main"); got != sha {
		t.Fatalf("remote main = %q, want %q", got, sha)
	}
}

func TestPushCommitPushesOnlyThePinnedCommit(t *testing.T) {
	dir := fixture(t)
	remote := t.TempDir()
	sh(t, remote, "init", "--quiet", "--bare")
	sh(t, dir, "remote", "add", "origin", remote)
	sh(t, dir, "push", "--quiet", "-u", "origin", "main")
	first := shTrim(t, dir, "rev-parse", "HEAD")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if pushed, ok, pErr := repo.IsPushed(first); pErr != nil || !ok || !pushed {
		t.Fatalf("IsPushed(first) = (%v, %v, %v)", pushed, ok, pErr)
	}

	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	pinned, err := repo.CommitFile("a.md", "Pinned", "")
	if err != nil {
		t.Fatalf("CommitFile pinned: %v", err)
	}
	writeFile(t, filepath.Join(dir, "a.md"), "a v3\n")
	later, err := repo.CommitFile("a.md", "Later", "")
	if err != nil {
		t.Fatalf("CommitFile later: %v", err)
	}

	if pushed, ok, pErr := repo.IsPushed(pinned); pErr != nil || !ok || pushed {
		t.Fatalf("IsPushed(pinned) = (%v, %v, %v)", pushed, ok, pErr)
	}
	if pushed, ok, pErr := repo.IsPushed(later); pErr != nil || !ok || pushed {
		t.Fatalf("IsPushed(later) = (%v, %v, %v)", pushed, ok, pErr)
	}

	if err := repo.PushCommit(pinned); err != nil {
		t.Fatalf("PushCommit: %v", err)
	}
	if got := shTrim(t, remote, "rev-parse", "main"); got != pinned {
		t.Fatalf("remote main = %q, want %q", got, pinned)
	}
	if pushed, ok, pErr := repo.IsPushed(first); pErr != nil || !ok || !pushed {
		t.Fatalf("IsPushed(first) after push = (%v, %v, %v)", pushed, ok, pErr)
	}
	if pushed, ok, pErr := repo.IsPushed(pinned); pErr != nil || !ok || !pushed {
		t.Fatalf("IsPushed(pinned) after push = (%v, %v, %v)", pushed, ok, pErr)
	}
	if pushed, ok, pErr := repo.IsPushed(later); pErr != nil || !ok || pushed {
		t.Fatalf("IsPushed(later) after push = (%v, %v, %v)", pushed, ok, pErr)
	}
	if count, ok, uErr := repo.Unpushed(); uErr != nil || !ok || count != 1 {
		t.Fatalf("Unpushed = (%d, %v, %v)", count, ok, uErr)
	}
	if pErr := repo.PushCommit("not-an-oid"); !errors.Is(pErr, git.ErrInvalidPath) {
		t.Fatalf("PushCommit(bad) = %v, want ErrInvalidPath", pErr)
	}
}

func TestPushWithoutUpstreamFailsFast(t *testing.T) {
	dir := fixture(t)
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	start := time.Now()
	err = repo.Push()
	var noUp *git.NoUpstreamError
	if !errors.As(err, &noUp) || noUp.Branch != "main" {
		t.Fatalf("Push without upstream = %v, want NoUpstreamError(main)", err)
	}
	sh(t, dir, "remote", "add", "origin", "/nonexistent/remote.git")
	sh(t, dir, "config", "branch.main.remote", "origin")
	sh(t, dir, "config", "branch.main.merge", "refs/heads/main")
	if pErr := repo.Push(); !errors.Is(pErr, git.ErrCommand) {
		t.Fatalf("Push to nonexistent remote = %v, want ErrCommand", pErr)
	}
	if time.Since(start) >= 10*time.Second {
		t.Fatalf("Push took too long: %v", time.Since(start))
	}
}

func TestHeadAndRemoteAreRead(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "r")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sh(t, dir, "init", "-q", "-b", "main")
	sh(t, dir, "config", "user.name", "T")
	sh(t, dir, "config", "user.email", "t@example.com")
	sh(t, dir, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(dir, "a"), "a")
	sh(t, dir, "add", "a")
	sh(t, dir, "commit", "-qm", "a")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if url, uErr := repo.RemoteURL(); uErr != nil || url != "" {
		t.Fatalf("RemoteURL = (%q, %v), want empty", url, uErr)
	}
	sh(t, dir, "remote", "add", "origin", "https://git.example/r.git")
	if url, uErr := repo.RemoteURL(); uErr != nil || url != "https://git.example/r.git" {
		t.Fatalf("RemoteURL = (%q, %v)", url, uErr)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if head.Commit != shTrim(t, dir, "rev-parse", "HEAD") || head.Tree != shTrim(t, dir, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("Head = %+v", head)
	}
}

func twoCommits(t *testing.T, src string) (string, string) {
	t.Helper()
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sh(t, src, "init", "-q", "-b", "main")
	sh(t, src, "config", "user.name", "T")
	sh(t, src, "config", "user.email", "t@example.com")
	sh(t, src, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(src, "a"), "one")
	sh(t, src, "add", "a")
	sh(t, src, "commit", "-qm", "one")
	first := shTrim(t, src, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(src, "a"), "two")
	sh(t, src, "commit", "-qam", "two")
	return first, shTrim(t, src, "rev-parse", "HEAD")
}

func copyAtFirst(t *testing.T, tmp string) (string, *git.Repo, string, string) {
	t.Helper()
	src := filepath.Join(tmp, "src")
	first, second := twoCommits(t, src)
	copyDir := filepath.Join(tmp, "cache", "src")
	repo, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	if err := repo.FetchCommit(second); err != nil {
		t.Fatalf("FetchCommit: %v", err)
	}
	if err := repo.CheckoutDetached(first, func([]git.LocalChange) error { return nil }); err != nil {
		t.Fatalf("CheckoutDetached: %v", err)
	}
	return copyDir, repo, first, second
}

type offeredItem struct {
	path  string
	bytes []byte
}

func collectOffered(t *testing.T, dst *[]offeredItem) func([]git.LocalChange) error {
	t.Helper()
	return func(changes []git.LocalChange) error {
		for _, c := range changes {
			var b []byte
			switch v := c.Content.(type) {
			case git.OnDiskContent:
				//nolint:gosec // G304: reading test file in t.TempDir().
				data, err := os.ReadFile(v.Path)
				if err != nil {
					t.Fatalf("read offered %s: %v", v.Path, err)
				}
				b = data
			case git.InGitContent:
				b = append([]byte(nil), v.Bytes...)
			}
			*dst = append(*dst, offeredItem{path: c.Path, bytes: b})
		}
		return nil
	}
}

func TestAClientCopyFollowsAPinnedCommit(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir, repo, first, second := copyAtFirst(t, tmp)
	_ = first

	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "one" {
		t.Fatalf("a = %q", got)
	}
	// Files and folders are read-only.
	if os.WriteFile(filepath.Join(copyDir, "a"), []byte("edited"), 0o600) == nil {
		t.Fatal("expected write to sealed file to fail")
	}
	if os.WriteFile(filepath.Join(copyDir, "new"), []byte("x"), 0o600) == nil {
		t.Fatal("expected creating file in sealed dir to fail")
	}
	if os.Rename(filepath.Join(copyDir, "a"), filepath.Join(copyDir, "b")) == nil {
		t.Fatal("expected rename in sealed dir to fail")
	}
	if os.Remove(filepath.Join(copyDir, "a")) == nil {
		t.Fatal("expected remove in sealed dir to fail")
	}

	var offered []offeredItem
	if err := repo.CheckoutDetached(second, collectOffered(t, &offered)); err != nil {
		t.Fatalf("CheckoutDetached(second): %v", err)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "two" {
		t.Fatalf("a = %q, want two", got)
	}
	if len(offered) != 0 {
		t.Fatalf("expected no offered changes, got %+v", offered)
	}

	// Already there and untouched: nothing written, not even index or config.
	modTime := func(rel string) time.Time {
		info, err := os.Stat(filepath.Join(copyDir, rel))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		return info.ModTime()
	}
	idxBefore, cfgBefore := modTime(".git/index"), modTime(".git/config")
	time.Sleep(20 * time.Millisecond)
	reopened, err := git.CloneOrOpen(shTrim(t, copyDir, "remote", "get-url", "origin"), copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen reopen: %v", err)
	}
	if err := reopened.CheckoutDetached(second, func([]git.LocalChange) error {
		return errors.New("nothing to keep")
	}); err != nil {
		t.Fatalf("idle CheckoutDetached: %v", err)
	}
	if !modTime(".git/index").Equal(idxBefore) || !modTime(".git/config").Equal(cfgBefore) {
		t.Fatal("idle checkout modified .git/index or .git/config")
	}

	// Refusal from keep leaves everything as it was.
	unsealPath(t, filepath.Join(copyDir, "a"))
	writeFile(t, filepath.Join(copyDir, "a"), "edited")
	refused := reopened.CheckoutDetached(second, func([]git.LocalChange) error {
		return errors.New("no room")
	})
	var notKept *git.NotKeptError
	if !errors.As(refused, &notKept) || notKept.Reason != "no room" {
		t.Fatalf("refused = %v, want NotKeptError(no room)", refused)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "edited" {
		t.Fatalf("a after refusal = %q", got)
	}

	offered = nil
	if err := reopened.CheckoutDetached(second, collectOffered(t, &offered)); err != nil {
		t.Fatalf("CheckoutDetached after edit: %v", err)
	}
	if len(offered) != 1 || offered[0].path != "a" || string(offered[0].bytes) != "edited" {
		t.Fatalf("offered = %+v", offered)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "two" {
		t.Fatalf("a = %q, want two", got)
	}
	if err := reopened.CheckoutDetached("--help", func([]git.LocalChange) error { return nil }); err == nil {
		t.Fatal("expected error for --help")
	}
	if _, err := git.CloneOrOpen("--upload-pack=x", filepath.Join(tmp, "bad")); err == nil {
		t.Fatal("expected error for --upload-pack=x")
	}
}

func TestWhatOnlyGitHoldsInACopyIsOfferedToo(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir, repo, first, _ := copyAtFirst(t, tmp)

	unsealPath(t, copyDir)
	unsealPath(t, filepath.Join(copyDir, "a"))
	writeFile(t, filepath.Join(copyDir, "a"), "committed")
	sh(t, copyDir, "-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qam", "mine")

	writeFile(t, filepath.Join(copyDir, "staged"), "staged only")
	sh(t, copyDir, "add", "staged")
	if err := os.Remove(filepath.Join(copyDir, "staged")); err != nil {
		t.Fatalf("remove staged: %v", err)
	}

	oddName := string([]byte("notes-\xff.md"))
	oddPath := filepath.Join(copyDir, oddName)
	oddMade := os.WriteFile(oddPath, []byte("odd"), 0o600) == nil
	if !oddMade && runtime.GOOS != "darwin" {
		t.Fatal("expected non-UTF-8 filename creation to succeed on non-darwin")
	}

	var offered []offeredItem
	if err := repo.CheckoutDetached(first, collectOffered(t, &offered)); err != nil {
		t.Fatalf("CheckoutDetached: %v", err)
	}
	sort.Slice(offered, func(i, j int) bool { return offered[i].path < offered[j].path })

	want := []offeredItem{
		{path: "a", bytes: []byte("committed")},
		{path: "staged", bytes: []byte("staged only")},
	}
	if oddMade {
		want = []offeredItem{
			{path: "a", bytes: []byte("committed")},
			{path: oddName, bytes: []byte("odd")},
			{path: "staged", bytes: []byte("staged only")},
		}
	}
	if len(offered) != len(want) {
		t.Fatalf("offered = %+v, want %+v", offered, want)
	}
	for i := range want {
		if offered[i].path != want[i].path || !bytes.Equal(offered[i].bytes, want[i].bytes) {
			t.Fatalf("offered[%d] = (%q, %q), want (%q, %q)", i, offered[i].path, offered[i].bytes, want[i].path, want[i].bytes)
		}
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "one" {
		t.Fatalf("a = %q", got)
	}
	if got := shTrim(t, copyDir, "rev-parse", "HEAD"); got != first {
		t.Fatalf("HEAD = %q, want %q", got, first)
	}
	if _, lErr := os.Lstat(oddPath); lErr == nil {
		t.Fatal("odd file should be gone after checkout")
	}
}

func TestNothingWrittenWhileChangesAreKeptReachesTheOldTree(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir, repo, _, second := copyAtFirst(t, tmp)
	unsealPath(t, copyDir)
	writeFile(t, filepath.Join(copyDir, "first"), "FIRST")

	late := func(changes []git.LocalChange) error {
		if len(changes) != 1 {
			t.Fatalf("expected 1 change, got %d", len(changes))
		}
		if os.WriteFile(filepath.Join(copyDir, "late"), []byte("LATE"), 0o600) == nil {
			t.Fatal("expected write to live path while old tree is aside to fail")
		}
		return nil
	}
	if err := repo.CheckoutDetached(second, late); err != nil {
		t.Fatalf("CheckoutDetached: %v", err)
	}
	if _, err := os.Stat(filepath.Join(copyDir, "late")); err == nil {
		t.Fatal("late should not exist")
	}
	if _, err := os.Stat(filepath.Join(copyDir, "first")); err == nil {
		t.Fatal("first should not exist")
	}
}

func TestAStaleLockIsClearedAndAnInterruptedRunIsPutBack(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir, repo, _, second := copyAtFirst(t, tmp)

	lock := filepath.Join(copyDir, ".git", "index.lock")
	writeFile(t, lock, "")
	if err := repo.CheckoutDetached(second, func([]git.LocalChange) error { return nil }); err == nil {
		t.Fatal("a fresh lock must block checkout")
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "one" {
		t.Fatalf("a = %q, want one", got)
	}

	oldTime := time.Now().Add(-git.StaleLock - time.Second)
	if err := os.Chtimes(lock, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes lock: %v", err)
	}
	if err := repo.CheckoutDetached(second, func([]git.LocalChange) error { return nil }); err != nil {
		t.Fatalf("CheckoutDetached after stale lock: %v", err)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "two" {
		t.Fatalf("a = %q, want two", got)
	}

	aside := filepath.Join(filepath.Dir(copyDir), ".src.mixtape-1-0")
	unsealPath(t, copyDir)
	if err := os.Rename(copyDir, aside); err != nil {
		t.Fatalf("rename to aside: %v", err)
	}
	said := git.Recover(copyDir, func([]git.LocalChange) error { return nil })
	if len(said) != 1 {
		t.Fatalf("Recover = %+v, want 1 PutBack", said)
	}
	if pb, ok := said[0].(git.RecoveredPutBack); !ok || pb.Path != aside {
		t.Fatalf("Recover[0] = %+v, want RecoveredPutBack(%s)", said[0], aside)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a")); got != "two" {
		t.Fatalf("a after recover = %q, want two", got)
	}
	if _, lErr := os.Lstat(aside); lErr == nil {
		t.Fatal("aside should be gone after recover")
	}
}

func TestUpstreamAndWaitingCommits(t *testing.T) {
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "remote.git")
	work := filepath.Join(tmp, "work")
	if err := os.MkdirAll(bare, 0o750); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatalf("mkdir work: %v", err)
	}
	sh(t, bare, "init", "-q", "--bare", "-b", "main")
	sh(t, work, "init", "-q", "-b", "main")
	sh(t, work, "config", "user.name", "T")
	sh(t, work, "config", "user.email", "t@example.com")
	sh(t, work, "config", "commit.gpgsign", "false")
	sh(t, work, "commit", "-q", "--allow-empty", "-m", "one")

	repo, err := git.Open(work)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, ok, uErr := repo.UpstreamHead(); uErr != nil || ok {
		t.Fatalf("UpstreamHead before remote = (%v, %v)", ok, uErr)
	}
	sh(t, work, "remote", "add", "origin", bare)
	sh(t, work, "push", "-q", "-u", "origin", "main")
	one := shTrim(t, work, "rev-parse", "HEAD")
	sh(t, work, "commit", "-q", "--allow-empty", "-m", "two")

	up, ok, err := repo.UpstreamHead()
	if err != nil || !ok || up.Commit != one {
		t.Fatalf("UpstreamHead = (%+v, %v, %v), want %q", up, ok, err, one)
	}
	if count, cOK, cErr := repo.CommitsSince(one); cErr != nil || !cOK || count != 1 {
		t.Fatalf("CommitsSince(one) = (%d, %v, %v)", count, cOK, cErr)
	}
	if _, cOK, cErr := repo.CommitsSince(strings.Repeat("0", 40)); cErr != nil || cOK {
		t.Fatalf("CommitsSince(0) = (%v, %v)", cOK, cErr)
	}
}

func TestRestorePutsPathsBackAsHeadHasThem(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "skills", "kept", "SKILL.md"), "kept\n")
	sh(t, dir, "add", ".")
	sh(t, dir, "commit", "--quiet", "-m", "add kept")

	if err := os.RemoveAll(filepath.Join(dir, "skills", "kept")); err != nil {
		t.Fatalf("remove kept: %v", err)
	}
	writeFile(t, filepath.Join(dir, "skills", "new", "SKILL.md"), "new\n")
	sh(t, dir, "add", "skills/new")
	writeFile(t, filepath.Join(dir, "b.md"), "b dirty\n")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := repo.RestorePaths([]string{"skills/kept", "skills/new"}); err != nil {
		t.Fatalf("RestorePaths: %v", err)
	}
	if got := readFileStr(t, filepath.Join(dir, "skills", "kept", "SKILL.md")); got != "kept\n" {
		t.Fatalf("kept = %q", got)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "skills", "new")); statErr == nil {
		t.Fatal("skills/new should be removed")
	}
	if got := sh(t, dir, "status", "--porcelain"); got != " M b.md\n" {
		t.Fatalf("status = %q", got)
	}
}

func TestCommitsAFolderMoveAsOneCommitAndLeavesTheRest(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "skills", "old", "SKILL.md"), "old\n")
	sh(t, dir, "add", ".")
	sh(t, dir, "commit", "--quiet", "-m", "add old")

	if err := os.MkdirAll(filepath.Join(dir, "skills", "new"), 0o750); err != nil {
		t.Fatalf("mkdir new: %v", err)
	}
	if err := os.Rename(filepath.Join(dir, "skills", "old", "SKILL.md"), filepath.Join(dir, "skills", "new", "SKILL.md")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "skills", "old")); err != nil {
		t.Fatalf("rmdir old: %v", err)
	}
	writeFile(t, filepath.Join(dir, "b.md"), "b dirty\n")
	writeFile(t, filepath.Join(dir, "c.md"), "c staged\n")
	sh(t, dir, "add", "c.md")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := repo.CommitPaths([]string{"skills/old", "skills/new"}, "Move old", "main"); err != nil {
		t.Fatalf("CommitPaths: %v", err)
	}
	files := sh(t, dir, "show", "--no-renames", "--name-only", "--format=", "HEAD")
	if !strings.Contains(files, "skills/old/SKILL.md") || !strings.Contains(files, "skills/new/SKILL.md") {
		t.Fatalf("files = %q", files)
	}
	if strings.Contains(files, "b.md") || strings.Contains(files, "c.md") {
		t.Fatalf("unrelated files committed: %q", files)
	}
	status := sh(t, dir, "status", "--porcelain")
	if !strings.Contains(status, " M b.md") || !strings.Contains(status, "M  c.md") {
		t.Fatalf("status = %q", status)
	}
	if _, cErr := repo.CommitPaths([]string{"skills/new"}, "again", ""); !errors.Is(cErr, git.ErrNothingToCommit) {
		t.Fatalf("CommitPaths again = %v, want ErrNothingToCommit", cErr)
	}
	if _, cErr := repo.CommitPaths([]string{"../x"}, "bad", ""); !errors.Is(cErr, git.ErrInvalidPath) {
		t.Fatalf("CommitPaths(../x) = %v, want ErrInvalidPath", cErr)
	}
}

func TestANamedPathThatWasNeverWrittenDoesNotFailTheCommit(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := repo.CommitPaths([]string{"a.md", "mixtape/placements.toml"}, "Edit a", ""); err != nil {
		t.Fatalf("CommitPaths: %v", err)
	}
	if got := strings.TrimSpace(filesIn(t, dir, "HEAD")); got != "a.md" {
		t.Fatalf("HEAD files = %q", got)
	}
}

func TestReadsWhatChangedBetweenTwoCommits(t *testing.T) {
	dir := fixture(t)
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	base := shTrim(t, dir, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(dir, "a.md"), "a v2\n")
	if rmErr := os.Remove(filepath.Join(dir, "b.md")); rmErr != nil {
		t.Fatalf("remove b.md: %v", rmErr)
	}
	writeFile(t, filepath.Join(dir, "hooks", "guard", "run.sh"), "echo hi\n")
	if _, cpErr := repo.CommitPaths([]string{"a.md", "b.md", "hooks"}, "Bring a into Mixtape from elsewhere", ""); cpErr != nil {
		t.Fatalf("CommitPaths: %v", cpErr)
	}
	writeFile(t, filepath.Join(dir, "c.md"), "c v2\n")
	sh(t, dir, "commit", "--quiet", "-am", "by hand")
	head := shTrim(t, dir, "rev-parse", "HEAD")

	changed, err := repo.ChangedPaths(base, head)
	if err != nil {
		t.Fatalf("ChangedPaths: %v", err)
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].Path < changed[j].Path })
	want := []git.ChangedPath{
		{Change: git.ChangeModified, Path: "a.md"},
		{Change: git.ChangeDeleted, Path: "b.md"},
		{Change: git.ChangeModified, Path: "c.md"},
		{Change: git.ChangeAdded, Path: "hooks/guard/run.sh"},
	}
	if len(changed) != len(want) {
		t.Fatalf("changed = %+v, want %+v", changed, want)
	}
	for i := range want {
		if changed[i] != want[i] {
			t.Fatalf("changed[%d] = %+v, want %+v", i, changed[i], want[i])
		}
	}

	all, err := repo.ChangedPaths("", head)
	if err != nil || len(all) != 3 {
		t.Fatalf("ChangedPaths('', head) = (%+v, %v)", all, err)
	}
	for _, c := range all {
		if c.Change != git.ChangeAdded {
			t.Fatalf("expected ChangeAdded, got %+v", c)
		}
	}

	data, ok, err := repo.FileAt(head, "hooks/guard/run.sh", 1024)
	if err != nil || !ok || string(data) != "echo hi\n" {
		t.Fatalf("FileAt = (%q, %v, %v)", string(data), ok, err)
	}
	if _, found, fErr := repo.FileAt(base, "hooks/guard/run.sh", 1024); fErr != nil || found {
		t.Fatalf("FileAt base = (%v, %v)", found, fErr)
	}
	if _, found, fErr := repo.FileAt(head, "hooks", 1024); fErr != nil || found {
		t.Fatalf("FileAt folder = (%v, %v)", found, fErr)
	}
	if _, _, fErr := repo.FileAt(head, "hooks/guard/run.sh", 3); !errors.Is(fErr, git.ErrTooLarge) {
		t.Fatalf("FileAt cap = %v, want ErrTooLarge", fErr)
	}
	if _, _, fErr := repo.FileAt(head, "../x", 1024); fErr == nil {
		t.Fatal("expected error for ../x")
	}

	entries, err := repo.TreeEntries(head, "hooks/guard")
	if err != nil || len(entries) != 1 || entries[0] != (git.ModePath{Mode: "100644", Path: "hooks/guard/run.sh"}) {
		t.Fatalf("TreeEntries = (%+v, %v)", entries, err)
	}
	mode, ok, err := repo.ModeAt(head, "hooks/guard/run.sh")
	if err != nil || !ok || mode != "100644" {
		t.Fatalf("ModeAt = (%q, %v, %v)", mode, ok, err)
	}
	diff, err := repo.Diff(base, head, "a.md")
	if err != nil || !strings.Contains(diff, "-a.md v1") || !strings.Contains(diff, "+a v2") {
		t.Fatalf("Diff = (%q, %v)", diff, err)
	}

	commits, err := repo.CommitsBetween(base, head)
	if err != nil || len(commits) != 2 {
		t.Fatalf("CommitsBetween = (%+v, %v)", commits, err)
	}
	if commits[0].Subject != "by hand" || commits[0].ByHub || commits[1].Subject != "Bring a into Mixtape from elsewhere" || !commits[1].ByHub {
		t.Fatalf("CommitsBetween = %+v", commits)
	}
	paths, err := repo.PathsInCommit(commits[0].ID)
	if err != nil || len(paths) != 1 || paths[0] != "c.md" {
		t.Fatalf("PathsInCommit = (%+v, %v)", paths, err)
	}
	if !repo.HasCommit(base) || repo.HasCommit(strings.Repeat("0", 40)) {
		t.Fatal("HasCommit mismatch")
	}
	if _, badErr := repo.ChangedPaths("HEAD", head); badErr == nil {
		t.Fatal("expected only full OIDs accepted")
	}
}

func TestACheckoutHoldsTheCommittedBytesWhateverTheAttributesSay(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	sh(t, src, "init", "-q", "-b", "main")
	sh(t, src, "config", "user.name", "T")
	sh(t, src, "config", "user.email", "t@example.invalid")
	sh(t, src, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(src, ".gitattributes"), "mcp.toml filter=lfs\nrun.sh text eol=crlf\nhook.toml filter=mine ident\n")
	writeFile(t, filepath.Join(src, "mcp.toml"), "version = 1\n")
	writeFile(t, filepath.Join(src, "run.sh"), "#!/bin/sh\nexit 0\n")
	writeFile(t, filepath.Join(src, "hook.toml"), "id = \"$Id$\"\nrun = \"a\"\n")
	sh(t, src, "add", "-A")
	sh(t, src, "commit", "-qm", "one")
	head := shTrim(t, src, "rev-parse", "HEAD")

	copyDir := filepath.Join(tmp, "copy")
	repo, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	sh(t, copyDir, "config", "filter.lfs.smudge", "sed s/1/2/")
	sh(t, copyDir, "config", "filter.lfs.process", "")
	sh(t, copyDir, "config", "filter.mine.smudge", "sed s/a/b/")
	sh(t, copyDir, "config", "core.autocrlf", "true")

	if err := repo.FetchCommit(head); err != nil {
		t.Fatalf("FetchCommit: %v", err)
	}
	if err := repo.CheckoutDetached(head, func([]git.LocalChange) error { return nil }); err != nil {
		t.Fatalf("CheckoutDetached: %v", err)
	}
	for _, f := range []string{"mcp.toml", "run.sh", "hook.toml"} {
		blob := sh(t, src, "cat-file", "-p", "HEAD:"+f)
		if got := readFileStr(t, filepath.Join(copyDir, f)); got != blob {
			t.Fatalf("%s = %q, want %q", f, got, blob)
		}
	}
}

func TestSaysWhetherAPathHoldsAnythingGitIgnores(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, ".gitignore"), "*.env\nstash/\n")
	writeFile(t, filepath.Join(dir, "hook", "run.sh"), "#!/bin/sh\n")
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "hook")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	has := func(rel string) bool {
		t.Helper()
		v, hErr := repo.HasIgnored(rel)
		if hErr != nil {
			t.Fatalf("HasIgnored(%q): %v", rel, hErr)
		}
		return v
	}
	if has("hook") {
		t.Fatal("hook should not have ignored files yet")
	}
	writeFile(t, filepath.Join(dir, "hook", "token.env"), "secret\n")
	if !has("hook") || !has("hook/token.env") || has("hook/run.sh") {
		t.Fatal("unexpected HasIgnored results for hook")
	}
	writeFile(t, filepath.Join(dir, "stash", "notes.md"), "only here\n")
	if !has("stash") || has("missing") {
		t.Fatal("unexpected HasIgnored results for stash/missing")
	}
	if _, badErr := repo.HasIgnored("../x"); badErr == nil {
		t.Fatal("expected error for ../x")
	}
}

func TestFileAtErrorsWhenAListedBlobIsMissing(t *testing.T) {
	dir := fixture(t)
	head := shTrim(t, dir, "rev-parse", "HEAD")
	blob := shTrim(t, dir, "rev-parse", "HEAD:a.md")
	if err := os.Remove(filepath.Join(dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, _, fErr := repo.FileAt(head, "a.md", 1024); !errors.Is(fErr, git.ErrCommand) {
		t.Fatalf("FileAt err = %v, want ErrCommand", fErr)
	}
}

func objectSet(t *testing.T, dir string, args ...string) map[string]struct{} {
	t.Helper()
	out := sh(t, dir, args...)
	set := make(map[string]struct{})
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if l != "" {
			set[l] = struct{}{}
		}
	}
	return set
}

func TestATreeTravelsAsAPackWithoutHistory(t *testing.T) {
	src := fixture(t)
	older := shTrim(t, src, "rev-parse", "HEAD")
	script := filepath.Join(src, "hooks", "guard", "run.sh")
	writeFile(t, script, "#!/bin/sh\nexit 0\n")
	//nolint:gosec // G302: executable test script for mode 100755 verification.
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatalf("chmod run.sh: %v", err)
	}
	if err := os.Symlink("a.md", filepath.Join(src, "link.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	sh(t, src, "add", "-A")
	sh(t, src, "commit", "--quiet", "-m", "second")
	tree := shTrim(t, src, "rev-parse", "HEAD^{tree}")

	hub, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	if !hub.HasTree(tree) {
		t.Fatal("hub should have tree")
	}
	if valErr := hub.ValidateTree(tree, git.DefaultTreeLimits); valErr != nil {
		t.Fatalf("ValidateTree: %v", valErr)
	}
	tp, err := hub.PackTree(tree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTree: %v", err)
	}
	pack := readPackAll(t, tp)

	// TreePack enforces byte cap while streaming.
	smallTP, err := hub.PackTree(tree, 16)
	if err != nil {
		t.Fatalf("PackTree(16): %v", err)
	}
	if _, readErr := io.ReadAll(smallTP); readErr == nil {
		t.Fatal("expected PackTree(16) to error past cap")
	}
	if closeErr := smallTP.Close(); closeErr != nil {
		t.Fatalf("Close smallTP: %v", closeErr)
	}

	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	copyDir := filepath.Join(tmp, "copy")
	copyRepo, err := git.InitOrOpen(copyDir)
	if err != nil {
		t.Fatalf("InitOrOpen: %v", err)
	}
	if copyRepo.HasTree(tree) {
		t.Fatal("fresh copy should not have tree")
	}
	if _, impErr := copyRepo.ImportPack(bytes.NewReader(pack), 16); impErr == nil {
		t.Fatal("expected ImportPack over 16 byte cap to fail")
	}
	if impErr := copyRepo.ImportVerifiedPack(bytes.NewReader(pack), tree, 1<<20, git.DefaultTreeLimits); impErr != nil {
		t.Fatalf("ImportVerifiedPack: %v", impErr)
	}
	if !copyRepo.HasTree(tree) {
		t.Fatal("copy should have tree after import")
	}
	allObjs := objectSet(t, copyDir, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	treeObjs := objectSet(t, src, "rev-list", "--objects", "--no-object-names", tree)
	if len(allObjs) != len(treeObjs) {
		t.Fatalf("objects mismatch: copy=%d srcTree=%d", len(allObjs), len(treeObjs))
	}
	for oid := range treeObjs {
		if _, ok := allObjs[oid]; !ok {
			t.Fatalf("missing object %s in copy", oid)
		}
	}
	if copyRepo.HasCommit(older) {
		t.Fatal("copy should not contain commit history")
	}

	commit, err := copyRepo.CommitForTree(tree)
	if err != nil {
		t.Fatalf("CommitForTree: %v", err)
	}
	commit2, err := copyRepo.CommitForTree(tree)
	if err != nil || commit != commit2 {
		t.Fatalf("CommitForTree determinism: %q != %q (%v)", commit, commit2, err)
	}
	gotTree, err := copyRepo.TreeOf(commit)
	if err != nil || gotTree != tree {
		t.Fatalf("TreeOf = (%q, %v), want %q", gotTree, err, tree)
	}
	if coErr := copyRepo.CheckoutDetached(commit, func([]git.LocalChange) error { return nil }); coErr != nil {
		t.Fatalf("CheckoutDetached: %v", coErr)
	}

	lsLines := strings.Split(shTrim(t, copyDir, "ls-files", "-s", "hooks/guard/run.sh", "link.md"), "\n")
	if len(lsLines) != 2 || !strings.HasPrefix(lsLines[0], "100755 ") || !strings.HasPrefix(lsLines[1], "120000 ") {
		t.Fatalf("ls-files = %+v", lsLines)
	}
	info, err := os.Stat(filepath.Join(copyDir, "hooks", "guard", "run.sh"))
	if err != nil {
		t.Fatalf("stat run.sh: %v", err)
	}
	mode := info.Mode().Perm()
	if mode&0o111 != 0o111 {
		t.Fatalf("run.sh mode = %o, want executable", mode)
	}
	if mode&0o222 != 0 {
		t.Fatalf("run.sh mode = %o, want read-only", mode)
	}
	target, err := os.Readlink(filepath.Join(copyDir, "link.md"))
	if err != nil || target != "a.md" {
		t.Fatalf("link.md -> (%q, %v), want a.md", target, err)
	}
	if got := sh(t, copyDir, "status", "--porcelain"); got != "" {
		t.Fatalf("status = %q", got)
	}
	if got := sh(t, copyDir, "remote"); got != "" {
		t.Fatalf("remote = %q", got)
	}
	if _, err := git.InitOrOpen(copyDir); err != nil {
		t.Fatalf("InitOrOpen again: %v", err)
	}
}

func TestATreeWithMissingContentsDoesNotCount(t *testing.T) {
	src := fixture(t)
	tree := shTrim(t, src, "rev-parse", "HEAD^{tree}")
	//nolint:gosec // G204: test invokes git cat-file on a fixture tree OID.
	cmd := exec.CommandContext(context.Background(), "git", "cat-file", "tree", tree)
	cmd.Dir = src
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("cat-file tree: %v", err)
	}

	tmp := t.TempDir()
	copyRepo, err := git.InitOrOpen(filepath.Join(tmp, "copy"))
	if err != nil {
		t.Fatalf("InitOrOpen: %v", err)
	}
	hashCmd := exec.CommandContext(context.Background(), "git", "hash-object", "-t", "tree", "-w", "--stdin")
	hashCmd.Dir = copyRepo.Root()
	hashCmd.Stdin = bytes.NewReader(raw)
	if hashErr := hashCmd.Run(); hashErr != nil {
		t.Fatalf("hash-object tree: %v", hashErr)
	}
	if copyRepo.HasTree(tree) {
		t.Fatal("tree without blobs must not count")
	}
	if copyRepo.HasTree("--all") {
		t.Fatal("--all must not count as a tree")
	}
	commit := shTrim(t, src, "rev-parse", "HEAD")
	srcRepo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open src: %v", err)
	}
	if srcRepo.HasTree(commit) {
		t.Fatal("a commit OID must not count as a tree")
	}
}

func TestACopyWithoutARemoteGetsOneAddedLater(t *testing.T) {
	src := fixture(t)
	tmp := t.TempDir()
	copyDir := filepath.Join(tmp, "copy")
	copyRepo, err := git.InitOrOpen(copyDir)
	if err != nil {
		t.Fatalf("InitOrOpen: %v", err)
	}
	same, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	if got := shTrim(t, copyDir, "remote", "get-url", "origin"); got != src {
		t.Fatalf("origin = %q, want %q", got, src)
	}
	head := shTrim(t, src, "rev-parse", "HEAD")
	if err := same.FetchCommit(head); err != nil {
		t.Fatalf("FetchCommit: %v", err)
	}
	if !copyRepo.HasCommit(head) {
		t.Fatal("expected copy to hold fetched commit")
	}
	if err := copyRepo.SetOrigin("--upload-pack=x"); err == nil {
		t.Fatal("expected SetOrigin with option-like remote to fail")
	}
}

func committedTree(t *testing.T, build func(string)) (string, string) {
	t.Helper()
	src := fixture(t)
	build(src)
	sh(t, src, "add", "-A")
	sh(t, src, "commit", "-q", "-m", "case")
	return src, shTrim(t, src, "rev-parse", "HEAD^{tree}")
}

func indexTree(t *testing.T, entries [][2]string) (string, string) {
	t.Helper()
	src := fixture(t)
	blobFile := filepath.Join(src, ".git", "mixtape-test-blob")
	for _, entry := range entries {
		writeFile(t, blobFile, entry[1])
		oid := shTrim(t, src, "hash-object", "-w", ".git/mixtape-test-blob")
		sh(t, src, "-c", "core.ignorecase=false", "update-index", "--add", "--cacheinfo", fmt.Sprintf("100644,%s,%s", oid, entry[0]))
	}
	if rmErr := os.Remove(blobFile); rmErr != nil {
		_ = rmErr
	}
	return src, shTrim(t, src, "-c", "core.ignorecase=false", "write-tree")
}

func TestValidateTreeRefusesPathsThatCollideWhenCaseIsIgnored(t *testing.T) {
	refused := func(entries [][2]string) string {
		t.Helper()
		src, tree := indexTree(t, entries)
		repo, err := git.Open(src)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		err = repo.ValidateTree(tree, git.DefaultTreeLimits)
		var ut *git.UnsafeTreeError
		if !errors.As(err, &ut) {
			t.Fatalf("ValidateTree = %v, want UnsafeTreeError", err)
		}
		return ut.Reason
	}

	why := refused([][2]string{
		{"skills/Foo/SKILL.md", "skills/Foo"},
		{"skills/foo/SKILL.md", "skills/foo"},
	})
	if !strings.Contains(why, "ignores case") {
		t.Fatalf("reason = %q, want 'ignores case'", why)
	}
	refused([][2]string{{"README.md", "a"}, {"readme.md", "b"}})
	refused([][2]string{{"Docs", "a"}, {"docs/x.md", "b"}})
	refused([][2]string{{"Docs/deep/x.md", "a"}, {"docs", "b"}})

	src, tree := indexTree(t, [][2]string{
		{"skills/foo/SKILL.md", "a"},
		{"skills/foo-bar/SKILL.md", "b"},
		{"Notes/foo/x.md", "c"},
	})
	repo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := repo.ValidateTree(tree, git.DefaultTreeLimits); err != nil {
		t.Fatalf("valid tree rejected: %v", err)
	}
}

func TestValidateTreeFollowsChainedLinksAsACaseInsensitiveFilesystemWould(t *testing.T) {
	src, tree := committedTree(t, func(root string) {
		if err := os.MkdirAll(filepath.Join(root, "sub"), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink("..", filepath.Join(root, "sub", "x")); err != nil {
			t.Fatalf("symlink x: %v", err)
		}
		if err := os.Symlink("X/../..", filepath.Join(root, "sub", "s")); err != nil {
			t.Fatalf("symlink s: %v", err)
		}
	})
	repo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	err = repo.ValidateTree(tree, git.DefaultTreeLimits)
	var ut *git.UnsafeTreeError
	if !errors.As(err, &ut) || !strings.Contains(ut.Reason, "escapes the tree") {
		t.Fatalf("ValidateTree = %v, want UnsafeTreeError(escapes the tree)", err)
	}

	src2, tree2 := committedTree(t, func(root string) {
		writeFile(t, filepath.Join(root, "sub", "deeper", "keep.md"), "x")
		if symErr := os.Symlink("deeper", filepath.Join(root, "sub", "x")); symErr != nil {
			t.Fatalf("symlink x: %v", symErr)
		}
		if symErr := os.Symlink("X/..", filepath.Join(root, "sub", "s")); symErr != nil {
			t.Fatalf("symlink s: %v", symErr)
		}
	})
	repo2, err := git.Open(src2)
	if err != nil {
		t.Fatalf("Open2: %v", err)
	}
	if err := repo2.ValidateTree(tree2, git.DefaultTreeLimits); err != nil {
		t.Fatalf("safe chained symlink rejected: %v", err)
	}
}

func TestValidateTreeRejectsUnsafeSymlinksAndGitlinks(t *testing.T) {
	// 1. Absolute symlink target.
	src, tree := committedTree(t, func(root string) {
		if err := os.Symlink("/etc/passwd", filepath.Join(root, "abs.md")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	})
	repo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if vErr := repo.ValidateTree(tree, git.DefaultTreeLimits); !errors.Is(vErr, git.ErrUnsafeTree) {
		t.Fatalf("abs symlink = %v, want ErrUnsafeTree", vErr)
	}

	// 2. Relative symlink escaping the tree.
	src, tree = committedTree(t, func(root string) {
		if mkErr := os.MkdirAll(filepath.Join(root, "skills", "a"), 0o750); mkErr != nil {
			t.Fatalf("mkdir: %v", mkErr)
		}
		if symErr := os.Symlink("../../../etc/passwd", filepath.Join(root, "skills", "a", "leak.md")); symErr != nil {
			t.Fatalf("symlink: %v", symErr)
		}
	})
	repo, err = git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if vErr := repo.ValidateTree(tree, git.DefaultTreeLimits); !errors.Is(vErr, git.ErrUnsafeTree) {
		t.Fatalf("escape symlink = %v, want ErrUnsafeTree", vErr)
	}

	// 3. Chained symlink escaping the tree.
	src, tree = committedTree(t, func(root string) {
		if mkErr := os.MkdirAll(filepath.Join(root, "a"), 0o750); mkErr != nil {
			t.Fatalf("mkdir: %v", mkErr)
		}
		if symErr := os.Symlink("..", filepath.Join(root, "a", "up")); symErr != nil {
			t.Fatalf("symlink up: %v", symErr)
		}
		if symErr := os.Symlink("a/up/../outside", filepath.Join(root, "chain")); symErr != nil {
			t.Fatalf("symlink chain: %v", symErr)
		}
	})
	repo, err = git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if vErr := repo.ValidateTree(tree, git.DefaultTreeLimits); !errors.Is(vErr, git.ErrUnsafeTree) {
		t.Fatalf("chained escape = %v, want ErrUnsafeTree", vErr)
	}

	// 4. Symlink targeting .git.
	src, tree = committedTree(t, func(root string) {
		if symErr := os.Symlink(".git/config", filepath.Join(root, "cfg")); symErr != nil {
			t.Fatalf("symlink cfg: %v", symErr)
		}
	})
	repo, err = git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if vErr := repo.ValidateTree(tree, git.DefaultTreeLimits); !errors.Is(vErr, git.ErrUnsafeTree) {
		t.Fatalf(".git symlink = %v, want ErrUnsafeTree", vErr)
	}

	// 5. Gitlink (mode 160000).
	src = fixture(t)
	subOID := shTrim(t, src, "rev-parse", "HEAD")
	sh(t, src, "update-index", "--add", "--cacheinfo", fmt.Sprintf("160000,%s,sub", subOID))
	sh(t, src, "commit", "-q", "-m", "gitlink")
	tree = shTrim(t, src, "rev-parse", "HEAD^{tree}")
	repo, err = git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if vErr := repo.ValidateTree(tree, git.DefaultTreeLimits); !errors.Is(vErr, git.ErrUnsafeTree) {
		t.Fatalf("gitlink = %v, want ErrUnsafeTree", vErr)
	}
}

func TestValidateTreeEnforcesFileAndByteCaps(t *testing.T) {
	src, tree := committedTree(t, func(root string) {
		writeFile(t, filepath.Join(root, "skills", "a", "SKILL.md"), "0123456789abcdef")
		if err := os.Symlink("a/SKILL.md", filepath.Join(root, "skills", "alias.md")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	})
	repo, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := repo.ValidateTree(tree, git.DefaultTreeLimits); err != nil {
		t.Fatalf("valid tree failed: %v", err)
	}
	fewFiles := git.DefaultTreeLimits
	fewFiles.MaxFiles = 2
	if err := repo.ValidateTree(tree, fewFiles); !errors.Is(err, git.ErrUnsafeTree) {
		t.Fatalf("MaxFiles err = %v, want ErrUnsafeTree", err)
	}
	fewBytes := git.DefaultTreeLimits
	fewBytes.MaxBytes = 8
	if err := repo.ValidateTree(tree, fewBytes); !errors.Is(err, git.ErrTooLarge) {
		t.Fatalf("MaxBytes err = %v, want ErrTooLarge", err)
	}
}

func TestImportVerifiedPackLeavesLiveCopyUntouchedOnRefusal(t *testing.T) {
	src := fixture(t)
	goodTree := shTrim(t, src, "rev-parse", "HEAD^{tree}")
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "bad.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	sh(t, src, "add", "-A")
	sh(t, src, "commit", "-q", "-m", "bad")
	badTree := shTrim(t, src, "rev-parse", "HEAD^{tree}")

	hub, err := git.Open(src)
	if err != nil {
		t.Fatalf("Open hub: %v", err)
	}
	badTP, err := hub.PackTree(badTree, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("PackTree: %v", err)
	}
	badPack := readPackAll(t, badTP)

	tmp := t.TempDir()
	copyDir := filepath.Join(tmp, "knowledge")
	copyRepo, err := git.InitOrOpen(copyDir)
	if err != nil {
		t.Fatalf("InitOrOpen: %v", err)
	}

	if wrongErr := copyRepo.ImportVerifiedPack(bytes.NewReader(badPack), goodTree, 1<<20, git.DefaultTreeLimits); !errors.Is(wrongErr, git.ErrWrongTree) {
		t.Fatalf("wrong tree err = %v, want ErrWrongTree", wrongErr)
	}
	if unsafeErr := copyRepo.ImportVerifiedPack(bytes.NewReader(badPack), badTree, 1<<20, git.DefaultTreeLimits); !errors.Is(unsafeErr, git.ErrUnsafeTree) {
		t.Fatalf("unsafe tree err = %v, want ErrUnsafeTree", unsafeErr)
	}
	packDirEntries, err := os.ReadDir(filepath.Join(copyDir, ".git", "objects", "pack"))
	if err != nil {
		t.Fatalf("readdir pack: %v", err)
	}
	if len(packDirEntries) != 0 {
		t.Fatalf("expected 0 packs installed, got %d", len(packDirEntries))
	}
	siblings, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("readdir tmp: %v", err)
	}
	if len(siblings) != 1 || siblings[0].Name() != "knowledge" {
		t.Fatalf("staging dirs leaked: %+v", siblings)
	}
}

func TestManyFilesAreReadAtACommitInOneGo(t *testing.T) {
	dir := fixture(t)
	paths := make([]string, 0, 3006)
	for i := range 3000 {
		rel := fmt.Sprintf("memory/note-with-a-long-name-%04d.md", i)
		writeFile(t, filepath.Join(dir, rel), fmt.Sprintf("note %d\n", i))
		paths = append(paths, rel)
	}
	writeFile(t, filepath.Join(dir, "big.md"), strings.Repeat("x", 5000))
	writeFile(t, filepath.Join(dir, "with space.md"), "spaced\n")
	sh(t, dir, "add", ".")
	sh(t, dir, "commit", "--quiet", "-m", "notes")
	head := shTrim(t, dir, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(dir, "a.md"), "changed\n")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	paths = append(paths, "a.md", "big.md", "with space.md", "missing.md", "memory", "../x")
	res, err := repo.FilesAt(head, paths, 1024, 1<<20)
	if err != nil {
		t.Fatalf("FilesAt: %v", err)
	}
	if len(res.Files) != 3002 {
		t.Fatalf("len(Files) = %d, want 3002", len(res.Files))
	}
	byPath := make(map[string]string, len(res.Files))
	for _, f := range res.Files {
		byPath[f.Path] = string(f.Data)
	}
	if byPath["a.md"] != "a.md v1\n" || byPath["with space.md"] != "spaced\n" || byPath["memory/note-with-a-long-name-2999.md"] != "note 2999\n" {
		t.Fatalf("unexpected file contents")
	}
	if _, exists := byPath["big.md"]; exists {
		t.Fatal("big.md should have been skipped")
	}
	if _, exists := byPath["memory"]; exists {
		t.Fatal("memory folder should not be returned as file")
	}
	if len(res.Skipped) != 2 || res.Skipped[0] != "../x" || res.Skipped[1] != "big.md" {
		t.Fatalf("Skipped = %+v, want [../x big.md]", res.Skipped)
	}

	budget, err := repo.FilesAt(head, paths, 1024, 30)
	if err != nil {
		t.Fatalf("FilesAt(budget=30): %v", err)
	}
	if len(budget.Files) >= 5 {
		t.Fatalf("expected budget to cap files read, got %d", len(budget.Files))
	}
	if len(budget.Files)+len(budget.Skipped) != 3004 {
		t.Fatalf("budget accounted = %d, want 3004", len(budget.Files)+len(budget.Skipped))
	}
}

func TestFilesAtMissingPathWithSpacesAndCRDoesNotDesyncBatch(t *testing.T) {
	dir := fixture(t)
	head := shTrim(t, dir, "rev-parse", "HEAD")

	repo, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := repo.FilesAt(head, []string{"a blob 10", "a.md", "bad\rpath"}, 1024, 1<<20)
	if err != nil {
		t.Fatalf("FilesAt: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "a.md" || string(res.Files[0].Data) != "a.md v1\n" {
		t.Fatalf("Files = %+v, want single a.md with v1 content", res.Files)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "bad\rpath" {
		t.Fatalf("Skipped = %+v, want [bad\\rpath]", res.Skipped)
	}
}

func TestCommitSubjectReadsWithAndWithoutObjectsSession(t *testing.T) {
	dir := fixture(t)
	writeFile(t, filepath.Join(dir, "note.md"), "hello\n")
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", "Edit memory deploy-notes in Mixtape\n\nMixtape-Change: hub")
	head := shTrim(t, dir, "rev-parse", "HEAD")

	plain, err := git.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	batched := plain.WithObjects()
	defer func() {
		if cErr := batched.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	if subj, ok, sErr := plain.CommitSubject(head); sErr != nil || !ok || subj != "Edit memory deploy-notes in Mixtape" {
		t.Fatalf("plain CommitSubject = (%q, %v, %v)", subj, ok, sErr)
	}
	if subj, ok, sErr := batched.CommitSubject(head); sErr != nil || !ok || subj != "Edit memory deploy-notes in Mixtape" {
		t.Fatalf("batched CommitSubject = (%q, %v, %v)", subj, ok, sErr)
	}
	if _, ok, sErr := batched.CommitSubject(strings.Repeat("0", 40)); sErr != nil || ok {
		t.Fatalf("batched missing CommitSubject = (%v, %v)", ok, sErr)
	}
}
