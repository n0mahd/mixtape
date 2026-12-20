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
