//go:build unix

package safefs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRootBlocksSymlinkEscapeOutsideRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	outside := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(outside, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	rootDir := filepath.Join(base, "jail")
	if err := os.Mkdir(rootDir, 0o700); err != nil {
		t.Fatalf("mkdir jail: %v", err)
	}
	if err := os.Symlink("../secret.txt", filepath.Join(rootDir, "escape-rel")); err != nil {
		t.Fatalf("symlink escape-rel: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(rootDir, "escape-abs")); err != nil {
		t.Fatalf("symlink escape-abs: %v", err)
	}

	r, err := OpenRootNoSymlinkAncestors(rootDir)
	if err != nil {
		t.Fatalf("OpenRootNoSymlinkAncestors: %v", err)
	}
	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// Direct parent traversal is rejected.
	if _, err = r.ReadFileCapped("../secret.txt", 1024); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("ReadFileCapped(../secret.txt) err = %v, want ErrPathEscapes", err)
	}
	if _, err = r.Raw().Open("../secret.txt"); err == nil {
		t.Fatal("raw os.Root.Open(../secret.txt) succeeded, want error")
	}

	// Escaping symlinks (relative and absolute) are blocked by both os.Root and ReadFileCapped.
	for _, name := range []string{"escape-rel", "escape-abs"} {
		if _, err = r.ReadFileCapped(name, 1024); !errors.Is(err, ErrSymlink) {
			t.Fatalf("ReadFileCapped(%q) err = %v, want ErrSymlink", name, err)
		}
		if _, err = r.Raw().Open(name); err == nil {
			t.Fatalf("raw os.Root.Open(%q) succeeded, want error", name)
		}
	}
}

func TestReadFileCappedRefusesIntraRootSymlinks(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "sub")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	target := filepath.Join(subDir, "data.txt")
	if err := os.WriteFile(target, []byte("hello-inside"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	// Intra-root file symlink pointing to another regular file inside the same root.
	if err := os.Symlink("sub/data.txt", filepath.Join(rootDir, "intra-link.txt")); err != nil {
		t.Fatalf("symlink intra-link: %v", err)
	}
	// Intra-root directory symlink pointing to a subdirectory inside the same root.
	if err := os.Symlink("sub", filepath.Join(rootDir, "dir-link")); err != nil {
		t.Fatalf("symlink dir-link: %v", err)
	}

	r, err := OpenRoot(rootDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// Sanity check: reading the real regular file succeeds.
	got, err := r.ReadFileCapped("sub/data.txt", 1024)
	if err != nil {
		t.Fatalf("ReadFileCapped(sub/data.txt) failed: %v", err)
	}
	if !bytes.Equal(got, []byte("hello-inside")) {
		t.Fatalf("got %q, want %q", got, "hello-inside")
	}

	// Note: raw os.Root.ReadFile follows intra-root symlinks, whereas ReadFileCapped MUST refuse them!
	if _, err = r.Raw().ReadFile("intra-link.txt"); err != nil {
		t.Fatalf("expected raw os.Root.ReadFile to follow intra-root symlink in test setup: %v", err)
	}
	if _, err = r.ReadFileCapped("intra-link.txt", 1024); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadFileCapped(intra-link.txt) err = %v, want ErrSymlink", err)
	}
	if _, err = r.ReadFileCapped("dir-link/data.txt", 1024); !errors.Is(err, ErrSymlink) {
		t.Fatalf("ReadFileCapped(dir-link/data.txt) err = %v, want ErrSymlink", err)
	}
}

func TestReadFileCappedRefusesFIFOAndOversizedWithoutBlocking(t *testing.T) {
	t.Parallel()

	rootDir := t.TempDir()
	fifoPath := filepath.Join(rootDir, "pipe")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	bigPath := filepath.Join(rootDir, "big.bin")
	if err := os.WriteFile(bigPath, []byte("0123456789X"), 0o600); err != nil {
		t.Fatalf("write big.bin: %v", err)
	}

	r, err := OpenRoot(rootDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("close root: %v", closeErr)
		}
	}()

	// FIFO check must return immediately without blocking on an absent writer.
	done := make(chan error, 1)
	go func() {
		_, readErr := r.ReadFileCapped("pipe", 1024)
		done <- readErr
	}()
	select {
	case fifoErr := <-done:
		if !errors.Is(fifoErr, ErrNotRegular) {
			t.Fatalf("ReadFileCapped(pipe) err = %v, want ErrNotRegular", fifoErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadFileCapped blocked on FIFO")
	}

	// Exact size passes; maxBytes + 1 fails with ErrTooLarge.
	got, err := r.ReadFileCapped("big.bin", 11)
	if err != nil {
		t.Fatalf("ReadFileCapped(big.bin, 11) failed: %v", err)
	}
	if len(got) != 11 {
		t.Fatalf("len = %d, want 11", len(got))
	}
	if _, err = r.ReadFileCapped("big.bin", 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("ReadFileCapped(big.bin, 10) err = %v, want ErrTooLarge", err)
	}
}

func TestOpenRootNoSymlinkAncestorsRejectsSymlinkedAncestorAndTarget(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realDir := filepath.Join(base, "real", "nested")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "real"), linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Symlinked ancestor rejected.
	if _, err := OpenRootNoSymlinkAncestors(filepath.Join(linkDir, "nested")); !errors.Is(err, ErrSymlink) {
		t.Fatalf("OpenRootNoSymlinkAncestors(symlink ancestor) err = %v, want ErrSymlink", err)
	}
	// Symlinked target rejected.
	if _, err := OpenRootNoSymlinkAncestors(linkDir); !errors.Is(err, ErrSymlink) {
		t.Fatalf("OpenRootNoSymlinkAncestors(symlink target) err = %v, want ErrSymlink", err)
	}
	// Real path succeeds.
	r, err := OpenRootNoSymlinkAncestors(realDir)
	if err != nil {
		t.Fatalf("OpenRootNoSymlinkAncestors(realDir) failed: %v", err)
	}
	if err = r.Close(); err != nil {
		t.Fatalf("close root: %v", err)
	}
}

func TestOpenRootNoSymlinkAncestorsAllowsSystemTmpRoot(t *testing.T) {
	t.Parallel()

	// On macOS /tmp, /var, /etc are top-level OS symlinks; on Linux they are real dirs.
	// Passing /tmp directly must succeed on both platforms.
	targets := []string{"/tmp", "/tmp/"}
	if runtime.GOOS == "darwin" {
		targets = append(targets, "/var", "/etc")
	}
	for _, dir := range targets {
		r, err := OpenRootNoSymlinkAncestors(dir)
		if err != nil {
			t.Fatalf("OpenRootNoSymlinkAncestors(%q) failed: %v", dir, err)
		}
		if closeErr := r.Close(); closeErr != nil {
			t.Fatalf("close root(%q): %v", dir, closeErr)
		}
	}
}
