package store

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func TestOpenArtifactMirrorReadOnlyPreservesStagingDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")

	// Missing directory must fail without creating anything.
	if _, err := OpenArtifactMirrorReadOnly(root); err == nil {
		t.Fatal("expected error opening missing mirror read-only")
	}
	if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
		t.Fatalf("OpenArtifactMirrorReadOnly must not create missing root (stat err=%v)", statErr)
	}

	// Root without .blobs must fail without creating .blobs.
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenArtifactMirrorReadOnly(root); err == nil {
		t.Fatal("expected error opening mirror without .blobs")
	}
	if _, statErr := os.Lstat(filepath.Join(root, ".blobs")); !os.IsNotExist(statErr) {
		t.Fatalf("OpenArtifactMirrorReadOnly must not create .blobs (stat err=%v)", statErr)
	}

	// Populate a real mirrored site via the read-write opener.
	rw, err := OpenArtifactMirror(root)
	if err != nil {
		t.Fatalf("OpenArtifactMirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(root); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	data := []byte("<h1>hello</h1>\n")
	blobID := artifacts.BlobID(sha256.Sum256(data))
	if putErr := rw.PutBlob(blobID, data); putErr != nil {
		t.Fatalf("PutBlob: %v", putErr)
	}
	slug, err := artifacts.NewSiteSlug("demo-site")
	if err != nil {
		t.Fatal(err)
	}
	v1, _ := artifacts.NewVersionNo(1)
	idxPath, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		At:      1700000100,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			idxPath: {Path: idxPath, Blob: blobID, Size: uint64(len(data)), MIME: "text/html; charset=utf-8"},
		},
	}
	if _, appErr := rw.Apply([]MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}); appErr != nil {
		t.Fatalf("Apply: %v", appErr)
	}

	// Simulate an active staging directory created by a concurrent client sync.
	stagingDir := filepath.Join(root, slug.String(), ".v1.tmp.12345")
	if mkErr := os.MkdirAll(stagingDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	markerPath := filepath.Join(stagingDir, "in-progress.txt")
	const markerBody = "sync-in-progress"
	if wErr := os.WriteFile(markerPath, []byte(markerBody), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	// Open read-only and read the manifest; staging dir must remain untouched.
	ro, err := OpenArtifactMirrorReadOnly(root)
	if err != nil {
		t.Fatalf("OpenArtifactMirrorReadOnly: %v", err)
	}
	got, err := ro.Manifest(slug, v1)
	if err != nil || got == nil || got.Site != slug || got.Version != v1 {
		t.Fatalf("ro.Manifest = (%v, %v), want valid manifest", got, err)
	}
	gotMarker, err := safefs.ReadBoundedRegular(markerPath, 1024)
	if err != nil {
		t.Fatalf("staging marker disappeared after OpenArtifactMirrorReadOnly: %v", err)
	}
	if string(gotMarker) != markerBody {
		t.Fatalf("staging marker content = %q, want %q", string(gotMarker), markerBody)
	}

	// Symlinked root must be refused.
	symRoot := filepath.Join(t.TempDir(), "sym-artifacts")
	if symErr := os.Symlink(root, symRoot); symErr != nil {
		t.Fatal(symErr)
	}
	if _, roErr := OpenArtifactMirrorReadOnly(symRoot); roErr == nil {
		t.Fatal("expected error for symlinked mirror root")
	}

	// Symlinked .blobs must be refused.
	badRoot := filepath.Join(t.TempDir(), "bad-artifacts")
	if mkErr := os.MkdirAll(badRoot, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if symErr := os.Symlink(filepath.Join(root, ".blobs"), filepath.Join(badRoot, ".blobs")); symErr != nil {
		t.Fatal(symErr)
	}
	if _, roErr := OpenArtifactMirrorReadOnly(badRoot); roErr == nil {
		t.Fatal("expected error for symlinked .blobs directory")
	}
}

func TestArtifactMirrorPreservesOwnerEditsOnDeleteAndEvictWithoutRemovingOwnerFiles(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	root := filepath.Join(tmp, "artifacts")
	keepRoot := filepath.Join(tmp, "replaced", "2026-01-01", "artifacts")

	rw, err := OpenArtifactMirror(root)
	if err != nil {
		t.Fatalf("OpenArtifactMirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(root); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	body := []byte("<h1>original</h1>\n")
	blobID := artifacts.BlobID(sha256.Sum256(body))
	if putErr := rw.PutBlob(blobID, body); putErr != nil {
		t.Fatal(putErr)
	}
	slug, err := artifacts.NewSiteSlug("notes-site")
	if err != nil {
		t.Fatal(err)
	}
	v1, _ := artifacts.NewVersionNo(1)
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			fp: {Path: fp, Blob: blobID, Size: uint64(len(body)), MIME: "text/html"},
		},
	}
	if _, appErr := rw.ApplyKeeping([]MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}, keepRoot); appErr != nil {
		t.Fatalf("initial ApplyKeeping: %v", appErr)
	}

	// Owner unseals v1, modifies index.html in place (hard-linked!), adds an extra file
	// inside v1, AND places a personal file directly in the site directory.
	siteDir := filepath.Join(root, slug.String())
	v1Dir := filepath.Join(siteDir, "v1")
	if chErr := os.Chmod(v1Dir, 0o700); chErr != nil { // #nosec G302 -- test unsealing
		t.Fatal(chErr)
	}
	idxPath := filepath.Join(v1Dir, "index.html")
	if chErr := os.Chmod(idxPath, 0o600); chErr != nil {
		t.Fatal(chErr)
	}
	if wErr := os.WriteFile(idxPath, []byte("<h1>owner edit</h1>\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(v1Dir, "extra.txt"), []byte("owner note\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	ownerTopFile := filepath.Join(siteDir, "my-scratch.txt")
	if wErr := os.WriteFile(ownerTopFile, []byte("keep me in siteDir\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	// Delete/evict the site (empty wants list).
	res, err := rw.ApplyKeeping(nil, keepRoot)
	if err != nil {
		t.Fatalf("delete ApplyKeeping: %v", err)
	}
	if len(res.KeptEdits) != 2 {
		t.Fatalf("KeptEdits = %v, want 2 preserved files", res.KeptEdits)
	}
	if len(res.RemovedVersions) != 1 || res.RemovedVersions[0] != "notes-site/v1" {
		t.Fatalf("RemovedVersions = %v, want [notes-site/v1]", res.RemovedVersions)
	}

	// Both modified/added files MUST exist under keepRoot (outside mirror), NOT inside mirror/notes-site/keep!
	keptIdx := filepath.Join(keepRoot, "notes-site", "v1", "index.html")
	gotIdx, err := os.ReadFile(keptIdx) // #nosec G304 -- test path
	if err != nil || string(gotIdx) != "<h1>owner edit</h1>\n" {
		t.Fatalf("kept index.html = (%q, %v)", gotIdx, err)
	}
	keptExtra := filepath.Join(keepRoot, "notes-site", "v1", "extra.txt")
	gotExtra, err := os.ReadFile(keptExtra) // #nosec G304 -- test path
	if err != nil || string(gotExtra) != "owner note\n" {
		t.Fatalf("kept extra.txt = (%q, %v)", gotExtra, err)
	}
	if _, lerr := os.Lstat(filepath.Join(siteDir, "keep")); !os.IsNotExist(lerr) {
		t.Fatalf("mirror should not have created <siteDir>/keep when keepRoot was supplied: err=%v", lerr)
	}

	// Mixtape's v1 dir and live symlink MUST be gone, while owner's top-level file MUST survive!
	if _, lerr := os.Lstat(v1Dir); !os.IsNotExist(lerr) {
		t.Fatalf("v1 should be removed, err=%v", lerr)
	}
	if _, lerr := os.Lstat(filepath.Join(siteDir, "live")); !os.IsNotExist(lerr) {
		t.Fatalf("live symlink should be removed, err=%v", lerr)
	}
	gotScratch, err := os.ReadFile(ownerTopFile) // #nosec G304 -- test path
	if err != nil || string(gotScratch) != "keep me in siteDir\n" {
		t.Fatalf("owner file in siteDir was deleted/modified: (%q, %v)", gotScratch, err)
	}

	// Hard-linked blob modified in place must have been removed from .blobs/ so next sync re-fetches clean bytes.
	if rw.HasBlob(blobID) {
		t.Fatal("in-place modified blob should have been evicted from .blobs/")
	}
}

func TestArtifactMirrorRejectsSymlinkedKeepRootAndCleansBridgeLeftovers(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	root := filepath.Join(tmp, "artifacts")
	outsideVictim := filepath.Join(tmp, "outside-victim")
	if err := os.MkdirAll(outsideVictim, 0o700); err != nil {
		t.Fatal(err)
	}
	symKeepRoot := filepath.Join(tmp, "sym-keep")
	if err := os.Symlink(outsideVictim, symKeepRoot); err != nil {
		t.Fatal(err)
	}

	rw, err := OpenArtifactMirror(root)
	if err != nil {
		t.Fatalf("OpenArtifactMirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(root); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	body := []byte("<h1>v1</h1>\n")
	blobID := artifacts.BlobID(sha256.Sum256(body))
	if putErr := rw.PutBlob(blobID, body); putErr != nil {
		t.Fatal(putErr)
	}
	slug, err := artifacts.NewSiteSlug("bridge-site")
	if err != nil {
		t.Fatal(err)
	}
	v1, _ := artifacts.NewVersionNo(1)
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			fp: {Path: fp, Blob: blobID, Size: uint64(len(body)), MIME: "text/html"},
		},
	}
	if _, appErr := rw.Apply([]MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}); appErr != nil {
		t.Fatalf("initial Apply: %v", appErr)
	}

	// Owner adds a file in v1 so preserveOwnerEdits runs on site removal.
	siteDir := filepath.Join(root, slug.String())
	v1Dir := filepath.Join(siteDir, "v1")
	if chErr := os.Chmod(v1Dir, 0o700); chErr != nil { // #nosec G302 -- test unsealing
		t.Fatal(chErr)
	}
	if wErr := os.WriteFile(filepath.Join(v1Dir, "owner.txt"), []byte("keep\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	// Symlinked keepRoot MUST be rejected BEFORE os.MkdirAll creates any directory outside!
	if _, keepErr := rw.ApplyKeeping(nil, symKeepRoot); !errors.Is(keepErr, safefs.ErrSymlink) {
		t.Fatalf("ApplyKeeping(symlinked keepRoot) = %v, want ErrSymlink", keepErr)
	}
	entries, err := os.ReadDir(outsideVictim)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("symlinked keepRoot created entries outside mirror: %v", entries)
	}

	// Symlinked subdirectory inside keepRoot MUST also be rejected before creating anything outside!
	subKeepRoot := filepath.Join(tmp, "sub-keep")
	if mkErr := os.MkdirAll(subKeepRoot, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if symErr := os.Symlink(outsideVictim, filepath.Join(subKeepRoot, slug.String())); symErr != nil {
		t.Fatal(symErr)
	}
	if _, keepErr := rw.ApplyKeeping(nil, subKeepRoot); !errors.Is(keepErr, safefs.ErrSymlink) {
		t.Fatalf("ApplyKeeping(symlinked keepRoot subdir) = %v, want ErrSymlink", keepErr)
	}
	entries, err = os.ReadDir(outsideVictim)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("symlinked keepRoot subdir created entries outside mirror: %v", entries)
	}

	// Also verify interrupted .live.mixtape-bridge-* and .preview.mixtape-bridge-* leftovers are cleaned up on site removal.
	if symErr := os.Symlink("v1", filepath.Join(siteDir, ".live.mixtape-bridge-999-1")); symErr != nil {
		t.Fatal(symErr)
	}
	if symErr := os.Symlink("v1", filepath.Join(siteDir, ".preview.mixtape-bridge-999-2")); symErr != nil {
		t.Fatal(symErr)
	}
	realKeepRoot := filepath.Join(tmp, "real-keep")
	if _, appErr := rw.ApplyKeeping(nil, realKeepRoot); appErr != nil {
		t.Fatalf("ApplyKeeping(realKeepRoot) failed: %v", appErr)
	}
	// Site directory should now be completely removed (only managed files + bridge leftovers existed).
	if _, lerr := os.Lstat(siteDir); !os.IsNotExist(lerr) {
		t.Fatalf("expected siteDir with bridge leftovers to be fully removed, err=%v", lerr)
	}
}
