package store

import (
	"crypto/sha256"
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
