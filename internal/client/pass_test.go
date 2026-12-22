package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/safefs"
)

type failingArtifactSource struct {
	err error
}

func (f failingArtifactSource) ArtifactIndex(_ context.Context, _ string) (artifacts.ArtifactIndex, string, bool, error) {
	return artifacts.ArtifactIndex{}, "", false, f.err
}

func (f failingArtifactSource) ArtifactManifest(_ context.Context, _ artifacts.SiteSlug, _ artifacts.VersionNo) (artifacts.VersionManifest, error) {
	return artifacts.VersionManifest{}, f.err
}

func (f failingArtifactSource) ArtifactBlob(_ context.Context, _ artifacts.BlobID, _ uint64) ([]byte, error) {
	return nil, f.err
}

func TestMirrorArtifactsReportsErrorsAndPreservesEditsUnderReplaced(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	paths := NewPaths(home)
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(paths.Artifacts); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup artifacts: %v", rmErr)
		}
	})

	cfg := Config{
		Artifacts: ArtifactsConfig{Mirror: true, MaxMB: 10},
	}
	keeper := NewKeeper(paths.Replaced, paths.Home, 1700000000)

	// 1. Mirror error must NOT be silently swallowed.
	outErr := &passOutcome{}
	mirrorArtifacts(context.Background(), paths, cfg, failingArtifactSource{err: errors.New("hub 503")}, keeper, outErr)
	if len(outErr.problems) == 0 || !strings.Contains(outErr.problems[0], "hub 503") {
		t.Fatalf("expected mirror error reported in out.problems, got %+v", outErr.problems)
	}

	// 2. Sync a site, edit a file inside v1, then evict/delete the site.
	slug, err := artifacts.NewSiteSlug("report-site")
	if err != nil {
		t.Fatal(err)
	}
	v1, _ := artifacts.NewVersionNo(1)
	fp, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("<h1>v1</h1>\n")
	blobID := artifacts.BlobID(sha256.Sum256(body))

	src := &fakeArtifactSource{
		etag: `"e1"`,
		index: artifacts.ArtifactIndex{
			Artifacts: []artifacts.ArtifactSummary{
				{Slug: slug.String(), Title: "Report", Live: &v1, Latest: 1, UpdatedAt: 100},
			},
		},
		manifests: map[string]artifacts.VersionManifest{
			slug.String() + "--v1": {
				Site:    slug,
				Version: v1,
				By:      artifacts.OwnerPublisher(),
				Files: map[artifacts.FilePath]artifacts.FileEntry{
					fp: {Path: fp, Blob: blobID, Size: uint64(len(body)), MIME: "text/html"},
				},
			},
		},
		blobs: map[artifacts.BlobID][]byte{blobID: body},
	}

	out1 := &passOutcome{}
	mirrorArtifacts(context.Background(), paths, cfg, src, keeper, out1)
	if len(out1.problems) != 0 {
		t.Fatalf("initial mirror problems: %v", out1.problems)
	}

	// Owner modifies mirrored file.
	v1Dir := filepath.Join(paths.Artifacts, slug.String(), "v1")
	if err := os.Chmod(v1Dir, 0o700); err != nil { // #nosec G302 -- test unsealing
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v1Dir, "hand-edit.txt"), []byte("important\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hub marks the site deleted with a new ETag.
	src.etag = `"e2"`
	src.index.Artifacts[0].Deleted = true

	out2 := &passOutcome{}
	mirrorArtifacts(context.Background(), paths, cfg, src, keeper, out2)
	if len(out2.problems) != 0 {
		t.Fatalf("delete mirror problems: %v", out2.problems)
	}
	if len(out2.kept) != 1 {
		t.Fatalf("expected 1 kept copy recorded in out.kept, got %+v", out2.kept)
	}
	if !strings.Contains(out2.kept[0].Copy, ".local/state/mixtape-client/replaced/") {
		t.Fatalf("kept copy path = %q, want under replaced/", out2.kept[0].Copy)
	}
	foundNotice := false
	for _, line := range out2.lines {
		if strings.Contains(line, "Artifacts copy: kept a changed file at") {
			foundNotice = true
			break
		}
	}
	if !foundNotice {
		t.Fatalf("expected kept-edit notice in out.lines, got %v", out2.lines)
	}
}
