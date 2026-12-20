//go:build unix

package git_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/git"
)

func sourceWithAttributes(t *testing.T, dir, text string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	sh(t, dir, "init", "--quiet", "--initial-branch=main")
	sh(t, dir, "config", "user.name", "Test")
	sh(t, dir, "config", "user.email", "test@example.invalid")
	sh(t, dir, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(dir, ".gitattributes"), "* filter=evil\n*.md text eol=crlf\n*.txt ident\n")
	writeFile(t, filepath.Join(dir, "a.md"), text)
	writeFile(t, filepath.Join(dir, "b.txt"), "$Id$\n")
	sh(t, dir, "add", ".")
	sh(t, dir, "commit", "--quiet", "-m", "init")
	return shTrim(t, dir, "rev-parse", "HEAD")
}

func TestACheckoutRunsNoFilterAndConvertsNothing(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	src := filepath.Join(tmp, "src")
	head := sourceWithAttributes(t, src, "one\ntwo\n")
	copyDir := filepath.Join(tmp, "copy")
	repo, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	marker := filepath.Join(tmp, "filter-ran")
	program := "touch " + marker + "; cat"
	sh(t, copyDir, "config", "filter.evil.smudge", program)
	sh(t, copyDir, "config", "filter.evil.clean", program)
	sh(t, copyDir, "config", "filter.evil.required", "true")

	if err := repo.FetchCommit(head); err != nil {
		t.Fatalf("FetchCommit: %v", err)
	}
	if err := repo.CheckoutDetached(head, func([]git.LocalChange) error { return nil }); err != nil {
		t.Fatalf("CheckoutDetached: %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("the filter program ran")
	}
	if got := readFileStr(t, filepath.Join(copyDir, "a.md")); got != "one\ntwo\n" {
		t.Fatalf("a.md = %q, want no CRLF conversion", got)
	}
	if got := readFileStr(t, filepath.Join(copyDir, "b.txt")); got != "$Id$\n" {
		t.Fatalf("b.txt = %q, want no ident expansion", got)
	}
	attrs := readFileStr(t, filepath.Join(copyDir, ".git", "info", "attributes"))
	if !strings.Contains(attrs, "-filter") {
		t.Fatalf("attributes = %q, want -filter", attrs)
	}
}

func TestAnUntrustedAddressIsFetchedWithoutBecomingTheRemote(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	first := sourceWithAttributes(t, src, "one\n")
	copyDir := filepath.Join(tmp, "copy")
	repo, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	configBefore := readFileStr(t, filepath.Join(copyDir, ".git", "config"))

	other := filepath.Join(tmp, "other")
	theirs := sourceWithAttributes(t, other, "theirs\n")
	if first == theirs {
		t.Fatal("expected distinct commits")
	}
	if err := repo.FetchFrom(other, theirs); err != nil {
		t.Fatalf("FetchFrom: %v", err)
	}
	if !repo.HasCommit(theirs) {
		t.Fatal("expected fetched commit to exist")
	}
	if got := readFileStr(t, filepath.Join(copyDir, ".git", "config")); got != configBefore {
		t.Fatalf("config changed: %q != %q", got, configBefore)
	}
	if _, statErr := os.Stat(filepath.Join(copyDir, ".git", "FETCH_HEAD")); statErr == nil {
		t.Fatal("FETCH_HEAD should not be written")
	}
	oid := strings.Repeat("a", 40)
	for _, bad := range []string{"-oProxyCommand=x", "ext::sh -c x", "fd::0"} {
		if err := repo.FetchFrom(bad, oid); err == nil {
			t.Fatalf("expected error for untrusted remote %q", bad)
		}
	}
}

func TestRemoteHelpersBeyondGitsOwnAreRefused(t *testing.T) {
	tmp := t.TempDir()
	_, err := git.CloneOrOpen("fd::0", filepath.Join(tmp, "copy"))
	if err == nil {
		t.Fatal("expected error for fd::0")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("err = %v, expected 'not allowed'", err)
	}
}

func TestLocalChangesDoesNotRefreshTheGitIndex(t *testing.T) {
	tmp := t.TempDir()
	registerUnsealCleanup(t, tmp)
	src := filepath.Join(tmp, "src")
	head := sourceWithAttributes(t, src, "one\n")
	copyDir := filepath.Join(tmp, "copy")
	repo, err := git.CloneOrOpen(src, copyDir)
	if err != nil {
		t.Fatalf("CloneOrOpen: %v", err)
	}
	if fetchErr := repo.FetchCommit(head); fetchErr != nil {
		t.Fatalf("FetchCommit: %v", fetchErr)
	}
	if coErr := repo.CheckoutDetached(head, func([]git.LocalChange) error { return nil }); coErr != nil {
		t.Fatalf("CheckoutDetached: %v", coErr)
	}

	// Advance ctime past the index's cached stat timestamp (across a 1s boundary).
	time.Sleep(1100 * time.Millisecond)
	//nolint:gosec // G302: intentionally testing read-only sealed file permissions (0444).
	if chErr := os.Chmod(filepath.Join(copyDir, "a.md"), 0o444); chErr != nil {
		t.Fatalf("chmod a.md: %v", chErr)
	}

	indexPath := filepath.Join(copyDir, ".git", "index")
	//nolint:gosec // G304: reading test fixture index file.
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index before: %v", err)
	}
	changes, err := repo.LocalChanges(head)
	if err != nil {
		t.Fatalf("LocalChanges: %v", err)
	}
	if len(changes) != 0 {
		t.Fatalf("expected no changes, got %+v", changes)
	}
	//nolint:gosec // G304: reading test fixture index file.
	after, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("LocalChanges must be strictly read-only and never rewrite .git/index")
	}
}
