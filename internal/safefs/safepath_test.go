//go:build unix

package safefs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type infiniteReader struct {
	reads int
}

func (r *infiniteReader) Read(p []byte) (int, error) {
	r.reads++
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestCheckNoSymlinksAlongCatchesAncestorsAndTraversal(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realDir := filepath.Join(base, "real", "sub")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	filePath := filepath.Join(realDir, "ok.txt")
	if err := os.WriteFile(filePath, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write ok.txt: %v", err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "real"), linkDir); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	linkFile := filepath.Join(realDir, "link.txt")
	if err := os.Symlink(filePath, linkFile); err != nil {
		t.Fatalf("symlink file: %v", err)
	}

	if err := CheckNoSymlinksAlong(filePath); err != nil {
		t.Fatalf("CheckNoSymlinksAlong(real file) = %v, want nil", err)
	}
	if err := CheckNoSymlinksAlong(realDir + "/"); err != nil {
		t.Fatalf("CheckNoSymlinksAlong(real dir with trailing slash) = %v, want nil", err)
	}
	if err := CheckNoSymlinksAlong("/"); err != nil {
		t.Fatalf("CheckNoSymlinksAlong(/) = %v, want nil", err)
	}
	if err := CheckNoSymlinksAlong(filepath.Join(realDir, "not-yet-created", "file.json")); err != nil {
		t.Fatalf("CheckNoSymlinksAlong(missing trailing) = %v, want nil", err)
	}
	if err := CheckNoSymlinksAlong(filepath.Join(realDir, "not-yet-created") + "/"); err != nil {
		t.Fatalf("CheckNoSymlinksAlong(missing trailing dir) = %v, want nil", err)
	}

	cases := []struct {
		name string
		path string
		want error
	}{
		{"symlink_ancestor", filepath.Join(linkDir, "sub", "ok.txt"), ErrSymlink},
		{"symlink_ancestor_missing_tail", filepath.Join(linkDir, "missing", "a.txt"), ErrSymlink},
		{"symlink_target", linkFile, ErrSymlink},
		{"symlink_target_trailing_slash", linkDir + "/", ErrSymlink},
		{"file_as_intermediate", filepath.Join(filePath, "child"), ErrNotDir},
		{"file_with_trailing_slash", filePath + "/", ErrNotDir},
		{"file_with_multiple_trailing_slashes", filePath + "///", ErrNotDir},
		{"parent_traversal", realDir + "/../escape.txt", ErrPathEscapes},
		{"traversal_past_missing", base + "/missing/../../escape.txt", ErrPathEscapes},
		{"empty_path", "", ErrInvalidPath},
		{"nul_byte", base + "\x00bad", ErrInvalidPath},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := CheckNoSymlinksAlong(tc.path)
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckNoSymlinksAlong(%q) = %v, want %v", tc.path, err, tc.want)
			}
		})
	}
}

func TestReadBoundedRegularEnforcesCapRegularAndNoSymlinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	realFile := filepath.Join(dir, "data.txt")
	payload := []byte("0123456789")
	if err := os.WriteFile(realFile, payload, 0o600); err != nil {
		t.Fatalf("write data.txt: %v", err)
	}

	fileLink := filepath.Join(dir, "link.txt")
	if err := os.Symlink(realFile, fileLink); err != nil {
		t.Fatalf("symlink file: %v", err)
	}

	dirLink := filepath.Join(dir, "dir-link")
	if err := os.Symlink(dir, dirLink); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}

	fifoPath := filepath.Join(dir, "named-pipe")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	// Exact maxBytes succeeds.
	got, err := ReadBoundedRegular(realFile, int64(len(payload)))
	if err != nil {
		t.Fatalf("ReadBoundedRegular(exact) failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("got %q, want %q", got, payload)
	}

	// maxBytes + 1 fails with ErrTooLarge.
	if _, err = ReadBoundedRegular(realFile, int64(len(payload)-1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("ReadBoundedRegular(oversized) = %v, want ErrTooLarge", err)
	}

	// Symlink file, symlink ancestor, and directory are rejected.
	if _, err = ReadBoundedRegular(fileLink, 1024); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadBoundedRegular(fileLink) = %v, want ErrSymlink", err)
	}
	if _, err = ReadBoundedRegular(filepath.Join(dirLink, "data.txt"), 1024); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadBoundedRegular(dirLink/data.txt) = %v, want ErrSymlink", err)
	}
	if _, err = ReadBoundedRegular(dir, 1024); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ReadBoundedRegular(dir) = %v, want ErrNotRegular", err)
	}

	// Missing file returns os.ErrNotExist.
	if _, err = ReadBoundedRegular(filepath.Join(dir, "missing.txt"), 1024); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadBoundedRegular(missing) = %v, want os.ErrNotExist", err)
	}

	// FIFO must be rejected immediately without blocking.
	done := make(chan error, 1)
	go func() {
		_, fifoErr := ReadBoundedRegular(fifoPath, 1024)
		done <- fifoErr
	}()
	select {
	case fifoErr := <-done:
		if !errors.Is(fifoErr, ErrNotRegular) {
			t.Fatalf("ReadBoundedRegular(fifo) = %v, want ErrNotRegular", fifoErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadBoundedRegular blocked on FIFO")
	}
}

func TestReadCappedStopsWithoutUnboundedMemory(t *testing.T) {
	t.Parallel()

	r := &infiniteReader{}
	if _, err := readCapped(r, "infinite", 128); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("readCapped(infinite, 128) = %v, want ErrTooLarge", err)
	}
	if r.reads == 0 || r.reads > 4 {
		t.Fatalf("unexpected read count %d for 128-byte cap", r.reads)
	}
}

func TestReadBoundedRegularAllowsSymlinkedGrandparentRejectsParentOrLeaf(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	// Simulate /home -> var/home and ~/Projects -> /mnt/projects.
	realRoot := filepath.Join(base, "var", "home", "alice", "mnt-projects", "repo")
	if err := os.MkdirAll(realRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(realRoot, "AGENTS.md")
	if err := os.WriteFile(filePath, []byte("# Repo rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlinked ancestor /home -> var/home and ~/Projects -> mnt-projects.
	homeLink := filepath.Join(base, "home")
	if err := os.Symlink(filepath.Join(base, "var", "home"), homeLink); err != nil {
		t.Fatal(err)
	}
	projLink := filepath.Join(base, "var", "home", "alice", "Projects")
	if err := os.Symlink(filepath.Join(base, "var", "home", "alice", "mnt-projects"), projLink); err != nil {
		t.Fatal(err)
	}

	viaSymlinkedAncestors := filepath.Join(homeLink, "alice", "Projects", "repo", "AGENTS.md")
	got, err := ReadBoundedRegular(viaSymlinkedAncestors, 4096)
	if err != nil {
		t.Fatalf("ReadBoundedRegular via symlinked grandparent failed: %v", err)
	}
	if string(got) != "# Repo rules\n" {
		t.Fatalf("got %q, want %q", got, "# Repo rules\n")
	}

	// Direct symlinked parent MUST still fail with ErrSymlink.
	directParentLink := filepath.Join(base, "var", "home", "alice", "repo-link")
	if err := os.Symlink(realRoot, directParentLink); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedRegular(filepath.Join(directParentLink, "AGENTS.md"), 4096); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadBoundedRegular(symlink direct parent) = %v, want ErrSymlink", err)
	}

	// Traversal must still fail with ErrPathEscapes.
	if _, err := ReadBoundedRegular(homeLink+"/alice/Projects/repo/../repo/AGENTS.md", 4096); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("ReadBoundedRegular(traversal) = %v, want ErrPathEscapes", err)
	}
}

func TestCheckNoSymlinksUnderAnchorsAtBase(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realProjects := filepath.Join(base, "mnt", "projects")
	repoDir := filepath.Join(realProjects, "myrepo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(repoDir, ".claude", "settings.json")
	if err := os.WriteFile(settingsPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repoDir, ".claude"), filepath.Join(repoDir, "claude-link")); err != nil {
		t.Fatal(err)
	}

	// Symlink ~/Projects -> /mnt/projects above repo anchor.
	projectsLink := filepath.Join(base, "Projects")
	if err := os.Symlink(realProjects, projectsLink); err != nil {
		t.Fatal(err)
	}
	anchorViaLink := filepath.Join(projectsLink, "myrepo")

	// Inside anchor succeeds even though Projects is a symlink above anchor.
	exists, err := CheckNoSymlinksUnder(anchorViaLink, filepath.Join(anchorViaLink, ".claude", "settings.json"), false)
	if err != nil || !exists {
		t.Fatalf("CheckNoSymlinksUnder(valid) = (%v, %v), want (true, nil)", exists, err)
	}
	// Missing file inside anchor returns (false, nil).
	exists, err = CheckNoSymlinksUnder(anchorViaLink, filepath.Join(anchorViaLink, ".claude", "missing.json"), false)
	if err != nil || exists {
		t.Fatalf("CheckNoSymlinksUnder(missing) = (%v, %v), want (false, nil)", exists, err)
	}
	// Symlink INSIDE anchor is still refused.
	if _, err := CheckNoSymlinksUnder(anchorViaLink, filepath.Join(anchorViaLink, "claude-link", "settings.json"), false); !errors.Is(err, ErrSymlink) {
		t.Fatalf("CheckNoSymlinksUnder(symlink inside anchor) = %v, want ErrSymlink", err)
	}
	// Traversal past missing dir is refused even when anchor doesn't exist.
	missingAnchor := filepath.Join(base, "no-such-anchor")
	if _, err := CheckNoSymlinksUnder(missingAnchor, missingAnchor+"/missing/../../escape.json", false); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("CheckNoSymlinksUnder(traversal) = %v, want ErrPathEscapes", err)
	}
	if _, err := CheckNoSymlinksUnder(anchorViaLink, filepath.Join(base, "outside.txt"), false); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("CheckNoSymlinksUnder(outside) = %v, want ErrPathEscapes", err)
	}
}

// Not t.Parallel(): modifies HOME via t.Setenv.
func TestCheckNoSymlinksAlongAllowsSymlinkedHomeAncestor(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "var", "home", "alice")
	cfgDir := filepath.Join(realHome, ".config", "mixtape")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfgDir, filepath.Join(realHome, ".config", "evil-link")); err != nil {
		t.Fatal(err)
	}

	// Simulate Fedora Silverblue /home -> var/home.
	homeRootLink := filepath.Join(base, "home")
	if err := os.Symlink(filepath.Join(base, "var", "home"), homeRootLink); err != nil {
		t.Fatal(err)
	}
	virtualHome := filepath.Join(homeRootLink, "alice")
	t.Setenv("HOME", virtualHome)

	// Path under virtual $HOME succeeds despite /home -> var/home.
	target := filepath.Join(virtualHome, ".config", "mixtape", "state.json")
	if err := CheckNoSymlinksAlong(target); err != nil {
		t.Fatalf("CheckNoSymlinksAlong under symlinked /home failed: %v", err)
	}
	if err := WriteAtomicPath(target, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("WriteAtomicPath under symlinked /home failed: %v", err)
	}

	// Symlink INSIDE $HOME is STILL rejected!
	evil := filepath.Join(virtualHome, ".config", "evil-link", "state.json")
	if err := CheckNoSymlinksAlong(evil); !errors.Is(err, ErrSymlink) {
		t.Fatalf("CheckNoSymlinksAlong(symlink inside HOME) = %v, want ErrSymlink", err)
	}
	if err := WriteAtomicPath(evil, []byte("bad"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicPath(symlink inside HOME) = %v, want ErrSymlink", err)
	}
}
