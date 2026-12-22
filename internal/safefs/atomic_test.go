//go:build unix

package safefs

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIsTempNameParityWithRustTempOf(t *testing.T) {
	t.Parallel()

	generated := nextTempName("alpha")
	if !strings.HasPrefix(generated, fmt.Sprintf(".alpha.mixtape-%d-", os.Getpid())) {
		t.Fatalf("unexpected temp name %q", generated)
	}
	if base, ok := IsTempName(generated); !ok || base != "alpha" {
		t.Fatalf("IsTempName(%q) = (%q, %v), want (\"alpha\", true)", generated, base, ok)
	}

	valid := []struct {
		name string
		base string
	}{
		{".memory.mixtape-12-0", "memory"},
		{".alpha.mixtape-999-42", "alpha"},
		{".foo.mixtape-old.mixtape-1-2", "foo.mixtape-old"},
		{"..hidden.mixtape-1-0", ".hidden"},
	}
	for _, tc := range valid {
		base, ok := IsTempName(tc.name)
		if !ok || base != tc.base {
			t.Fatalf("IsTempName(%q) = (%q, %v), want (%q, true)", tc.name, base, ok, tc.base)
		}
	}

	invalid := []string{
		"",
		"alpha",
		".alpha",
		".alpha.mixtape-",
		".alpha.mixtape-1",
		".alpha.mixtape-1-",
		".alpha.mixtape--1",
		".alpha.mixtape-x-1",
		".alpha.mixtape-1-y",
		".alpha.mixtape-1-2-3",
		"..mixtape-1-2",
		"alpha.mixtape-1-2",
	}
	for _, name := range invalid {
		if base, ok := IsTempName(name); ok {
			t.Fatalf("IsTempName(%q) = (%q, true), want (_, false)", name, base)
		}
	}
}

// Not t.Parallel(): temporarily modifies process umask to prove Chmod is immune to umask.
func TestWriteAtomicModeImmuneToUmask(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// Permissive umask (0000): 0600 MUST stay strictly 0600.
	oldMask := unix.Umask(0o000)
	defer unix.Umask(oldMask)

	if err = WriteAtomic(root, "secret.json", []byte("secret-bytes"), 0o600); err != nil {
		t.Fatalf("WriteAtomic(0600): %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "secret.json"))
	if err != nil {
		t.Fatalf("stat secret.json: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode under umask 0000 = %04o, want 0600", got)
	}

	// Restrictive umask (0077): explicit 0644 and read-only 0444/0400 MUST be applied exactly.
	unix.Umask(0o077)
	cases := []struct {
		name string
		data []byte
		mode fs.FileMode
	}{
		{"public.txt", []byte("readable"), 0o644},
		{"blob.bin", []byte("readonly"), 0o444},
		{"owner-ro.bin", []byte("private-ro"), 0o400},
	}
	for _, tc := range cases {
		if err = WriteAtomic(root, tc.name, tc.data, tc.mode); err != nil {
			t.Fatalf("WriteAtomic(%s): %v", tc.name, err)
		}
		fi, statErr := os.Stat(filepath.Join(dir, tc.name))
		if statErr != nil {
			t.Fatalf("stat %s: %v", tc.name, statErr)
		}
		if got := fi.Mode().Perm(); got != tc.mode {
			t.Fatalf("%s mode = %04o, want %04o", tc.name, got, tc.mode)
		}
		gotBytes, readErr := ReadFileCapped(root, tc.name, 1024)
		if readErr != nil {
			t.Fatalf("ReadFileCapped(%s): %v", tc.name, readErr)
		}
		if !bytes.Equal(gotBytes, tc.data) {
			t.Fatalf("%s bytes = %q, want %q", tc.name, gotBytes, tc.data)
		}
	}

	// Overwriting with mode 0 preserves existing regular file's mode.
	if err = WriteAtomicPath(filepath.Join(dir, "secret.json"), []byte("updated"), 0); err != nil {
		t.Fatalf("WriteAtomicPath preserve mode: %v", err)
	}
	info, err = os.Stat(filepath.Join(dir, "secret.json"))
	if err != nil {
		t.Fatalf("stat updated secret.json: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("preserved mode = %04o, want 0600", got)
	}
}

func TestWriteAtomicZeroLeftoverTempFilesOnError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// Create a directory at the target path so Rename(file, dir) fails.
	blocker := filepath.Join(dir, "blocker")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatalf("mkdir blocker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write keep: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	if err = WriteAtomic(root, "blocker", []byte("should-fail"), 0o600); err == nil {
		t.Fatal("WriteAtomic over directory succeeded, want error")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if _, isTmp := IsTempName(e.Name()); isTmp {
			t.Fatalf("leftover temp file %q after failed WriteAtomic", e.Name())
		}
	}
	if len(entries) != 1 || entries[0].Name() != "blocker" {
		t.Fatalf("unexpected directory entries: %v", entries)
	}
}

func TestWriteAtomicReplacesSymlinkWithoutWritingThroughAndRefusesSymlinkParent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	linkTarget := filepath.Join(dir, "config.json")
	if err := os.Symlink("victim.txt", linkTarget); err != nil {
		t.Fatalf("symlink config.json: %v", err)
	}

	realSub := filepath.Join(dir, "real-sub")
	if err := os.Mkdir(realSub, 0o700); err != nil {
		t.Fatalf("mkdir real-sub: %v", err)
	}
	if err := os.Symlink("real-sub", filepath.Join(dir, "link-sub")); err != nil {
		t.Fatalf("symlink link-sub: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// Writing to a symlink target replaces the symlink entry atomically without touching victim.txt.
	if err = WriteAtomic(root, "config.json", []byte("new-config"), 0o600); err != nil {
		t.Fatalf("WriteAtomic over symlink: %v", err)
	}
	linfo, err := os.Lstat(linkTarget)
	if err != nil {
		t.Fatalf("lstat config.json: %v", err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		t.Fatal("config.json is still a symlink after WriteAtomic")
	}
	victimBytes, err := os.ReadFile(victim) //nolint:gosec // G304: test path in t.TempDir()
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if !bytes.Equal(victimBytes, []byte("untouched")) {
		t.Fatalf("victim.txt was modified: %q", victimBytes)
	}

	// Writing through an intra-root symlinked parent directory is refused.
	if err = WriteAtomic(root, "link-sub/out.txt", []byte("nope"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomic(link-sub/out.txt) = %v, want ErrSymlink", err)
	}
}

func TestWriteAtomicPathRejectsSymlinkParentsAndTraversal(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realParent := filepath.Join(base, "real")
	realChild := filepath.Join(realParent, "child")
	if err := os.MkdirAll(realChild, 0o700); err != nil {
		t.Fatalf("mkdir realChild: %v", err)
	}
	linkParent := filepath.Join(base, "link-parent")
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatalf("symlink link-parent: %v", err)
	}
	victim := filepath.Join(base, "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write victim.txt: %v", err)
	}

	// Symlinked parent dir must fail with ErrSymlink.
	if err := WriteAtomicPath(filepath.Join(linkParent, "out.txt"), []byte("bad"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicPath(symlink parent) = %v, want ErrSymlink", err)
	}
	if _, err := os.Lstat(filepath.Join(realParent, "out.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file was created through symlinked parent: err=%v", err)
	}

	// Symlinked grandparent dir must fail with ErrSymlink.
	if err := WriteAtomicPath(filepath.Join(linkParent, "child", "deep.txt"), []byte("bad"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicPath(symlink grandparent) = %v, want ErrSymlink", err)
	}
	if _, err := os.Lstat(filepath.Join(realChild, "deep.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file was created through symlinked grandparent: err=%v", err)
	}

	// Raw parent traversal and symlink-dir/../file must fail with ErrPathEscapes.
	traversals := []string{
		realChild + "/../victim.txt",
		linkParent + "/../victim.txt",
		base + "/../escape.txt",
		"../escape.txt",
		realParent + "/..",
	}
	for _, p := range traversals {
		if err := WriteAtomicPath(p, []byte("pwned"), 0o600); !errors.Is(err, ErrPathEscapes) {
			t.Fatalf("WriteAtomicPath(%q) = %v, want ErrPathEscapes", p, err)
		}
	}

	// Trailing slash and terminal dot must fail with ErrInvalidPath.
	invalids := []string{
		"",
		realParent + "/",
		realParent + "/.",
		".",
		"/",
	}
	for _, p := range invalids {
		if err := WriteAtomicPath(p, []byte("bad"), 0o600); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("WriteAtomicPath(%q) = %v, want ErrInvalidPath", p, err)
		}
	}

	gotVictim, err := os.ReadFile(victim) //nolint:gosec // G304: test path in t.TempDir()
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if !bytes.Equal(gotVictim, []byte("untouched")) {
		t.Fatalf("victim.txt modified: %q", gotVictim)
	}
}

func TestWriteAtomicMultiSegmentWalksPinnedChildRoots(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	nested := filepath.Join(dir, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.Symlink("b", filepath.Join(dir, "a", "link-b")); err != nil {
		t.Fatalf("symlink link-b: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "not-a-dir"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write not-a-dir: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// Deep multi-segment write succeeds via pinned child roots.
	if err = WriteAtomic(root, "a/b/c/data.json", []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("WriteAtomic(a/b/c/data.json): %v", err)
	}
	got, err := ReadFileCapped(root, "a/b/c/data.json", 1024)
	if err != nil {
		t.Fatalf("ReadFileCapped: %v", err)
	}
	if !bytes.Equal(got, []byte(`{"ok":true}`)) {
		t.Fatalf("got %q, want %q", got, `{"ok":true}`)
	}

	// Overwriting nested file with mode 0 preserves mode.
	if err = WriteAtomic(root, "a/b/c/data.json", []byte(`{"ok":2}`), 0); err != nil {
		t.Fatalf("WriteAtomic(preserve mode): %v", err)
	}
	fi, err := os.Stat(filepath.Join(nested, "data.json"))
	if err != nil {
		t.Fatalf("stat nested data.json: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o, want 0600", fi.Mode().Perm())
	}

	// Mid-path symlink is rejected with ErrSymlink.
	if err = WriteAtomic(root, "a/link-b/c/evil.txt", []byte("no"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomic(a/link-b/c/evil.txt) = %v, want ErrSymlink", err)
	}
	// Mid-path regular file is rejected with ErrNotDir.
	if err = WriteAtomic(root, "a/not-a-dir/evil.txt", []byte("no"), 0o600); !errors.Is(err, ErrNotDir) {
		t.Fatalf("WriteAtomic(a/not-a-dir/evil.txt) = %v, want ErrNotDir", err)
	}

	// Verify no temp files remain in nested directory.
	entries, err := os.ReadDir(nested)
	if err != nil {
		t.Fatalf("ReadDir(nested): %v", err)
	}
	for _, e := range entries {
		if _, isTmp := IsTempName(e.Name()); isTmp {
			t.Fatalf("leftover temp file %q in nested dir", e.Name())
		}
	}
}

func TestWriteAtomicUnderAllowsSymlinkedAncestorAboveAnchor(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realProjects := filepath.Join(base, "mnt", "projects")
	repo := filepath.Join(realProjects, "demo")
	infoDir := filepath.Join(repo, ".git", "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(infoDir, filepath.Join(repo, "info-link")); err != nil {
		t.Fatal(err)
	}

	projectsLink := filepath.Join(base, "Projects")
	if err := os.Symlink(realProjects, projectsLink); err != nil {
		t.Fatal(err)
	}
	repoViaLink := filepath.Join(projectsLink, "demo")

	// Writing inside repoViaLink succeeds even though ~/Projects is a symlink above anchor.
	excludePath := filepath.Join(repoViaLink, ".git", "info", "exclude")
	if err := WriteAtomicUnder(repoViaLink, excludePath, []byte("CLAUDE.md\n"), 0o644); err != nil {
		t.Fatalf("WriteAtomicUnder via symlinked Projects failed: %v", err)
	}
	// Plain ReadBoundedRegular rejects the symlinked grandparent, while ReadBoundedRegularUnder succeeds.
	if _, err := ReadBoundedRegular(excludePath, 1024); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadBoundedRegular(via symlinked Projects) = %v, want ErrSymlink", err)
	}
	got, err := ReadBoundedRegularUnder(repoViaLink, excludePath, 1024)
	if err != nil || string(got) != "CLAUDE.md\n" {
		t.Fatalf("ReadBoundedRegularUnder after WriteAtomicUnder = (%q, %v)", got, err)
	}

	// Symlink AT anchor itself MUST be refused (both with raw and canonical target).
	symAnchor := filepath.Join(base, "demo-link")
	if err := os.Symlink(repo, symAnchor); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomicUnder(symAnchor, filepath.Join(symAnchor, ".git", "info", "exclude"), []byte("bad"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicUnder(symlink anchor, raw target) = %v, want ErrSymlink", err)
	}
	if err := WriteAtomicUnder(symAnchor, filepath.Join(repo, ".git", "info", "exclude"), []byte("bad"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicUnder(symlink anchor, canonical target) = %v, want ErrSymlink", err)
	}
	// Non-dir anchor MUST be refused.
	if err := WriteAtomicUnder(filepath.Join(infoDir, "exclude"), filepath.Join(infoDir, "exclude", "child"), []byte("bad"), 0o600); !errors.Is(err, ErrNotDir) {
		t.Fatalf("WriteAtomicUnder(file anchor) = %v, want ErrNotDir", err)
	}

	// Symlink inside anchor is still refused!
	if err := WriteAtomicUnder(repoViaLink, filepath.Join(repoViaLink, "info-link", "bad"), []byte("x"), 0o600); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteAtomicUnder(symlink inside anchor) = %v, want ErrSymlink", err)
	}
	// Traversal outside anchor is still refused!
	if err := WriteAtomicUnder(repoViaLink, repoViaLink+"/../escape", []byte("x"), 0o600); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("WriteAtomicUnder(traversal) = %v, want ErrPathEscapes", err)
	}
}
