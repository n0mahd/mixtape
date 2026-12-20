package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

type fakeArtifactSource struct {
	etag          string
	index         artifacts.ArtifactIndex
	manifests     map[string]artifacts.VersionManifest
	blobs         map[artifacts.BlobID][]byte
	manifestCalls int
	blobCalls     int
}

func (f *fakeArtifactSource) ArtifactIndex(_ context.Context, etag string) (artifacts.ArtifactIndex, string, bool, error) {
	if etag != "" && etag == f.etag {
		return artifacts.ArtifactIndex{}, etag, true, nil
	}
	return f.index, f.etag, false, nil
}

func (f *fakeArtifactSource) ArtifactManifest(_ context.Context, slug artifacts.SiteSlug, version artifacts.VersionNo) (artifacts.VersionManifest, error) {
	f.manifestCalls++
	key := slug.String() + "--v" + version.String()
	m, ok := f.manifests[key]
	if !ok {
		return artifacts.VersionManifest{}, errors.New("manifest not found")
	}
	return m, nil
}

func (f *fakeArtifactSource) ArtifactBlob(_ context.Context, id artifacts.BlobID, _ uint64) ([]byte, error) {
	f.blobCalls++
	data, ok := f.blobs[id]
	if !ok {
		return nil, errors.New("blob not found")
	}
	return append([]byte(nil), data...), nil
}

func TestSyncArtifactMirrorColdCacheMiss(t *testing.T) {
	t.Parallel()

	mirrorDir := filepath.Join(t.TempDir(), "artifacts")
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(mirrorDir); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})
	slug, err := artifacts.NewSiteSlug("isolation-probe")
	if err != nil {
		t.Fatal(err)
	}
	ver, ok := artifacts.NewVersionNo(2)
	if !ok {
		t.Fatal("invalid version number")
	}

	// Verify the cold-cache precondition: Manifest returns (nil, nil).
	opened, err := store.OpenArtifactMirror(mirrorDir)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := opened.Manifest(slug, ver)
	if err != nil || cached != nil {
		t.Fatalf("cold cache Manifest = (%v, %v), want (nil, nil)", cached, err)
	}

	indexHTML := []byte("<!doctype html><h1>v2</h1>\n")
	notesMD := []byte("# Notes\n")
	indexID := artifacts.BlobID(sha256.Sum256(indexHTML))
	notesID := artifacts.BlobID(sha256.Sum256(notesMD))

	indexPath, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	notesPath, err := artifacts.NewFilePath("notes.md")
	if err != nil {
		t.Fatal(err)
	}

	src := &fakeArtifactSource{
		etag: `"v2-etag"`,
		index: artifacts.ArtifactIndex{
			Artifacts: []artifacts.ArtifactSummary{
				{
					Slug:      slug.String(),
					Title:     "Isolation probe",
					Live:      &ver,
					Latest:    ver.Get(),
					UpdatedAt: 100,
				},
				{
					Slug:    "deleted-site",
					Title:   "Deleted",
					Live:    &ver,
					Deleted: true,
				},
			},
		},
		manifests: map[string]artifacts.VersionManifest{
			slug.String() + "--v" + ver.String(): {
				Site:    slug,
				Version: ver,
				By:      artifacts.OwnerPublisher(),
				Files: map[artifacts.FilePath]artifacts.FileEntry{
					indexPath: {Path: indexPath, Blob: indexID, Size: uint64(len(indexHTML)), MIME: "text/html"},
					notesPath: {Path: notesPath, Blob: notesID, Size: uint64(len(notesMD)), MIME: "text/markdown"},
				},
			},
		},
		blobs: map[artifacts.BlobID][]byte{
			indexID: indexHTML,
			notesID: notesMD,
		},
	}

	syncArtifactMirror(context.Background(), mirrorDir, src, 10<<20)

	if src.manifestCalls != 1 {
		t.Fatalf("manifestCalls = %d, want 1", src.manifestCalls)
	}
	if src.blobCalls != 2 {
		t.Fatalf("blobCalls = %d, want 2", src.blobCalls)
	}
	if got := store.MirrorEtagAt(mirrorDir); got != `"v2-etag"` {
		t.Fatalf("MirrorEtagAt = %q, want %q", got, `"v2-etag"`)
	}

	liveDir := filepath.Join(mirrorDir, slug.String(), "live")
	linkTarget, err := os.Readlink(liveDir)
	if err != nil {
		t.Fatalf("readlink live: %v", err)
	}
	if linkTarget != "v2" {
		t.Fatalf("live symlink = %q, want %q", linkTarget, "v2")
	}
	gotIndex, err := os.ReadFile(filepath.Join(liveDir, "index.html")) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatalf("read mirrored index.html: %v", err)
	}
	if string(gotIndex) != string(indexHTML) {
		t.Fatalf("index.html = %q, want %q", gotIndex, indexHTML)
	}
	gotNotes, err := os.ReadFile(filepath.Join(liveDir, "notes.md")) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatalf("read mirrored notes.md: %v", err)
	}
	if string(gotNotes) != string(notesMD) {
		t.Fatalf("notes.md = %q, want %q", gotNotes, notesMD)
	}

	fiIndex, err := os.Stat(filepath.Join(liveDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := fiIndex.Mode().Perm(); mode != 0o444 {
		t.Fatalf("index.html mode = %04o, want 0444", mode)
	}
	fiDir, err := os.Stat(liveDir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fiDir.Mode().Perm(); mode != 0o555 {
		t.Fatalf("live dir mode = %04o, want 0555", mode)
	}
	if _, err := os.Stat(filepath.Join(mirrorDir, "deleted-site")); !os.IsNotExist(err) {
		t.Fatalf("deleted-site should not be mirrored, stat err = %v", err)
	}

	// Second pass with unchanged ETag writes nothing and makes no manifest/blob calls.
	syncArtifactMirror(context.Background(), mirrorDir, src, 10<<20)
	if src.manifestCalls != 1 || src.blobCalls != 2 {
		t.Fatalf("second pass fetched unexpectedly: manifests=%d blobs=%d", src.manifestCalls, src.blobCalls)
	}
}

func TestSyncArtifactMirrorRejectsSizeMismatchWithoutAdvancingEtag(t *testing.T) {
	t.Parallel()

	mirrorDir := filepath.Join(t.TempDir(), "artifacts")
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(mirrorDir); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})
	slug, err := artifacts.NewSiteSlug("bad-size")
	if err != nil {
		t.Fatal(err)
	}
	ver, ok := artifacts.NewVersionNo(1)
	if !ok {
		t.Fatal("invalid version number")
	}

	body := []byte("<h1>more than two bytes</h1>")
	blobID := artifacts.BlobID(sha256.Sum256(body))
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}

	src := &fakeArtifactSource{
		etag: `"bad-etag"`,
		index: artifacts.ArtifactIndex{
			Artifacts: []artifacts.ArtifactSummary{
				{Slug: slug.String(), Title: "Bad", Live: &ver, Latest: 1, UpdatedAt: 1},
			},
		},
		manifests: map[string]artifacts.VersionManifest{
			slug.String() + "--v" + ver.String(): {
				Site:    slug,
				Version: ver,
				By:      artifacts.OwnerPublisher(),
				Files: map[artifacts.FilePath]artifacts.FileEntry{
					fp: {Path: fp, Blob: blobID, Size: 2, MIME: "text/html"},
				},
			},
		},
		blobs: map[artifacts.BlobID][]byte{
			blobID: body,
		},
	}

	syncArtifactMirror(context.Background(), mirrorDir, src, 10<<20)

	if got := store.MirrorEtagAt(mirrorDir); got != "" {
		t.Fatalf("etag advanced on size mismatch: got %q, want empty", got)
	}
	if _, err := os.Stat(filepath.Join(mirrorDir, slug.String(), "live")); !os.IsNotExist(err) {
		t.Fatalf("bad version should not be materialized, stat err = %v", err)
	}
}
