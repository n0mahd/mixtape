//go:build unix

package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRenameAndSealUnsealAndRemoveSealedAll(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	outsideFile := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("keep-writable"), 0o600); err != nil {
		t.Fatalf("write outsideFile: %v", err)
	}

	stage := filepath.Join(base, ".v1.tmp")
	nested := filepath.Join(stage, "assets", "deep")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	topFile := filepath.Join(stage, "index.html")
	deepFile := filepath.Join(nested, "app.js")
	if err := os.WriteFile(topFile, []byte("<h1>hi</h1>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	if err := os.WriteFile(deepFile, []byte("console.log(1)"), 0o600); err != nil {
		t.Fatalf("write app.js: %v", err)
	}
	// Symlink inside tree pointing outside must NOT be followed during seal or unseal.
	if err := os.Symlink(outsideFile, filepath.Join(stage, "ext-link")); err != nil {
		t.Fatalf("symlink ext-link: %v", err)
	}

	dst := filepath.Join(base, "v1")
	if err := RenameAndSeal(stage, dst); err != nil {
		t.Fatalf("RenameAndSeal: %v", err)
	}

	// Verify files are 0444 and directories are 0555.
	for _, f := range []string{
		filepath.Join(dst, "index.html"),
		filepath.Join(dst, "assets", "deep", "app.js"),
	} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatalf("stat %s: %v", f, err)
		}
		if fi.Mode().Perm() != 0o444 {
			t.Fatalf("file %s mode = %04o, want 0444", f, fi.Mode().Perm())
		}
	}
	for _, d := range []string{
		dst,
		filepath.Join(dst, "assets"),
		filepath.Join(dst, "assets", "deep"),
	} {
		di, err := os.Stat(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		if di.Mode().Perm() != 0o555 {
			t.Fatalf("dir %s mode = %04o, want 0555", d, di.Mode().Perm())
		}
	}

	// Symlink target outside tree was never chmodded.
	outInfo, err := os.Stat(outsideFile)
	if err != nil {
		t.Fatalf("stat outsideFile: %v", err)
	}
	if outInfo.Mode().Perm() != 0o600 {
		t.Fatalf("outsideFile mode = %04o, want 0600 (symlink should not be followed)", outInfo.Mode().Perm())
	}

	// Sealed directories reject new file writes (for non-root users).
	if os.Geteuid() != 0 {
		err = os.WriteFile(filepath.Join(dst, "assets", "deep", "intruder.txt"), []byte("no"), 0o600)
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("write inside sealed dir = %v, want permission error", err)
		}
		if err = os.RemoveAll(dst); err == nil {
			t.Fatal("plain os.RemoveAll on sealed dir succeeded unexpectedly")
		}
	}

	// UnsealWritable restores directories top-down to 0700 while keeping files 0444.
	if err = UnsealWritable(dst); err != nil {
		t.Fatalf("UnsealWritable: %v", err)
	}
	for _, d := range []string{
		dst,
		filepath.Join(dst, "assets"),
		filepath.Join(dst, "assets", "deep"),
	} {
		di, statErr := os.Stat(d)
		if statErr != nil {
			t.Fatalf("stat unsealed %s: %v", d, statErr)
		}
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("unsealed dir %s mode = %04o, want 0700", d, di.Mode().Perm())
		}
	}
	fi, err := os.Stat(filepath.Join(dst, "index.html"))
	if err != nil {
		t.Fatalf("stat unsealed index.html: %v", err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Fatalf("file mode changed by UnsealWritable: %04o, want 0444", fi.Mode().Perm())
	}

	// Re-seal and confirm RemoveSealedAll cleans up completely.
	if err = SealReadOnly(dst); err != nil {
		t.Fatalf("re-SealReadOnly: %v", err)
	}
	if err = RemoveSealedAll(dst); err != nil {
		t.Fatalf("RemoveSealedAll: %v", err)
	}
	if _, err = os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sealed dir still exists after RemoveSealedAll: %v", err)
	}
	// Missing path is a no-op.
	if err = RemoveSealedAll(dst); err != nil {
		t.Fatalf("RemoveSealedAll(missing) = %v, want nil", err)
	}
	// Outside file referenced by symlink inside deleted tree is untouched.
	if _, err = os.Stat(outsideFile); err != nil {
		t.Fatalf("outsideFile should remain intact: %v", err)
	}
}

func TestRemoveSealedAllDoesNotFollowTopLevelSymlink(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	targetDir := filepath.Join(base, "keep-me")
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatalf("mkdir targetDir: %v", err)
	}
	keepFile := filepath.Join(targetDir, "precious.txt")
	if err := os.WriteFile(keepFile, []byte("safe"), 0o600); err != nil {
		t.Fatalf("write precious.txt: %v", err)
	}
	link := filepath.Join(base, "dir-link")
	if err := os.Symlink(targetDir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := RemoveSealedAll(link + "/"); err != nil {
		t.Fatalf("RemoveSealedAll(link/): %v", err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link still exists: %v", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("target directory contents were affected: %v", err)
	}
}
