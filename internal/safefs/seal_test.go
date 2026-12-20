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

	// Direct top-level symlink without trailing slash also unlinks only the symlink.
	link2 := filepath.Join(base, "dir-link-direct")
	if err := os.Symlink(targetDir, link2); err != nil {
		t.Fatalf("symlink link2: %v", err)
	}
	if err := RemoveSealedAll(link2); err != nil {
		t.Fatalf("RemoveSealedAll(link2): %v", err)
	}
	if _, err := os.Lstat(link2); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("link2 still exists: %v", err)
	}
	if _, err := os.Stat(keepFile); err != nil {
		t.Fatalf("target directory contents were affected after direct symlink unlink: %v", err)
	}
}

func TestRenameAndSealBlocksTraversalAndSymlinkDst(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realSub := filepath.Join(base, "real-sub")
	if err := os.Mkdir(realSub, 0o700); err != nil {
		t.Fatalf("mkdir real-sub: %v", err)
	}
	symlinkDir := filepath.Join(base, "symlink-dir")
	if err := os.Symlink(realSub, symlinkDir); err != nil {
		t.Fatalf("symlink symlink-dir: %v", err)
	}

	stage := filepath.Join(base, ".stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatalf("mkdir stage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	// Traversal in dst (including symlink-dir/../target) must be blocked.
	for _, dst := range []string{
		realSub + "/../target",
		symlinkDir + "/../target",
		base + "/../outside-target",
	} {
		if err := RenameAndSeal(stage, dst); !errors.Is(err, ErrPathEscapes) {
			t.Fatalf("RenameAndSeal(stage, %q) = %v, want ErrPathEscapes", dst, err)
		}
	}

	// Symlinked ancestor in dst must be blocked.
	if err := RenameAndSeal(stage, filepath.Join(symlinkDir, "target")); !errors.Is(err, ErrSymlink) {
		t.Fatalf("RenameAndSeal(stage, symlinkDir/target) = %v, want ErrSymlink", err)
	}

	// Existing symlink at dst must be blocked.
	dstLink := filepath.Join(base, "dst-link")
	if err := os.Symlink(realSub, dstLink); err != nil {
		t.Fatalf("symlink dst-link: %v", err)
	}
	if err := RenameAndSeal(stage, dstLink); !errors.Is(err, ErrSymlink) {
		t.Fatalf("RenameAndSeal(stage, dstLink) = %v, want ErrSymlink", err)
	}

	// Trailing slash on src or dst must be blocked.
	if err := RenameAndSeal(stage+"/", filepath.Join(base, "out")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("RenameAndSeal(stage/, out) = %v, want ErrInvalidPath", err)
	}
	if err := RenameAndSeal(stage, filepath.Join(base, "out")+"/"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("RenameAndSeal(stage, out/) = %v, want ErrInvalidPath", err)
	}

	// Traversal in src must be blocked.
	if err := RenameAndSeal(realSub+"/../.stage", filepath.Join(base, "out")); !errors.Is(err, ErrPathEscapes) {
		t.Fatalf("RenameAndSeal(traversal src, out) = %v, want ErrPathEscapes", err)
	}

	// Stage directory must still exist and target must not have been created.
	if _, err := os.Lstat(stage); err != nil {
		t.Fatalf("stage was unexpectedly moved: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(base, "target")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target unexpectedly created: err=%v", err)
	}
}

func TestRemoveSealedAllBlocksTraversalAndSymlinkAncestors(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realSub := filepath.Join(base, "real-sub")
	if err := os.Mkdir(realSub, 0o700); err != nil {
		t.Fatalf("mkdir real-sub: %v", err)
	}
	symlinkDir := filepath.Join(base, "symlink-dir")
	if err := os.Symlink(realSub, symlinkDir); err != nil {
		t.Fatalf("symlink symlink-dir: %v", err)
	}

	victim := filepath.Join(base, "victim")
	if err := os.Mkdir(victim, 0o700); err != nil {
		t.Fatalf("mkdir victim: %v", err)
	}
	victimFile := filepath.Join(victim, "keep.txt")
	if err := os.WriteFile(victimFile, []byte("precious"), 0o600); err != nil {
		t.Fatalf("write victim keep.txt: %v", err)
	}
	subVictim := filepath.Join(realSub, "nested-victim")
	if err := os.Mkdir(subVictim, 0o700); err != nil {
		t.Fatalf("mkdir nested-victim: %v", err)
	}

	// Traversal paths (including symlink-dir/../victim) must be blocked with ErrPathEscapes.
	for _, p := range []string{
		realSub + "/../victim",
		realSub + "/../victim/",
		symlinkDir + "/../victim",
		symlinkDir + "/../victim/",
		base + "/../victim",
	} {
		if err := RemoveSealedAll(p); !errors.Is(err, ErrPathEscapes) {
			t.Fatalf("RemoveSealedAll(%q) = %v, want ErrPathEscapes", p, err)
		}
	}

	// Symlinked ancestor must be blocked with ErrSymlink.
	if err := RemoveSealedAll(filepath.Join(symlinkDir, "nested-victim")); !errors.Is(err, ErrSymlink) {
		t.Fatalf("RemoveSealedAll(symlinkDir/nested-victim) = %v, want ErrSymlink", err)
	}

	// Invalid roots/empty/dot paths must be rejected with ErrInvalidPath.
	for _, p := range []string{"", "/", "///", ".", "./", base + "/."} {
		if err := RemoveSealedAll(p); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("RemoveSealedAll(%q) = %v, want ErrInvalidPath", p, err)
		}
	}

	// Victims must remain completely intact.
	if _, err := os.Stat(victimFile); err != nil {
		t.Fatalf("victim file was affected: %v", err)
	}
	if _, err := os.Stat(subVictim); err != nil {
		t.Fatalf("nested-victim was affected: %v", err)
	}
}

func TestPinnedSealHelpersRefuseSymlinkEntries(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	outsideDir := filepath.Join(base, "outside-dir")
	if err := os.Mkdir(outsideDir, 0o700); err != nil {
		t.Fatalf("mkdir outside-dir: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret.txt: %v", err)
	}

	tree := filepath.Join(base, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatalf("mkdir tree: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(tree, "dir-link")); err != nil {
		t.Fatalf("symlink dir-link: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(tree, "file-link")); err != nil {
		t.Fatalf("symlink file-link: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tree, "plain.txt"), []byte("plain"), 0o600); err != nil {
		t.Fatalf("write plain.txt: %v", err)
	}

	df, err := openDirNoFollowPinned(tree)
	if err != nil {
		t.Fatalf("openDirNoFollowPinned: %v", err)
	}
	defer func() {
		if closeErr := df.Close(); closeErr != nil {
			t.Errorf("close df: %v", closeErr)
		}
	}()

	// Even if a directory or file entry is swapped to a symlink after ReadDir,
	// openat(O_NOFOLLOW) refuses to traverse or fchmod the target.
	if err = sealSubdirAt(df, "dir-link"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("sealSubdirAt(dir-link) = %v, want ErrSymlink", err)
	}
	if err = unsealSubdirAt(df, "dir-link"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("unsealSubdirAt(dir-link) = %v, want ErrSymlink", err)
	}
	if err = sealSubdirAt(df, "plain.txt"); !errors.Is(err, ErrNotDir) {
		t.Fatalf("sealSubdirAt(plain.txt) = %v, want ErrNotDir", err)
	}
	if err = chmodRegularAt(df, "file-link", sealedFileMode); !errors.Is(err, ErrSymlink) {
		t.Fatalf("chmodRegularAt(file-link) = %v, want ErrSymlink", err)
	}

	// Outside directory and file permissions remain untouched.
	di, err := os.Stat(outsideDir)
	if err != nil {
		t.Fatalf("stat outsideDir: %v", err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("outsideDir mode = %04o, want 0700", di.Mode().Perm())
	}
	fi, err := os.Stat(outsideFile)
	if err != nil {
		t.Fatalf("stat outsideFile: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("outsideFile mode = %04o, want 0600", fi.Mode().Perm())
	}
}
