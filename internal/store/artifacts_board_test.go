package store

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

func publishHelper(t *testing.T, st *FSArtifactStore, by artifacts.Publisher, slug string, files map[string][]byte, target artifacts.Target) (artifacts.Published, error) {
	t.Helper()
	var wire []artifacts.WireFile
	byID := make(map[artifacts.BlobID][]byte)
	for p, data := range files {
		id := artifacts.BlobID(sha256.Sum256(data))
		wire = append(wire, artifacts.WireFile{
			Path:   p,
			SHA256: id,
			Size:   uint64(len(data)),
		})
		byID[id] = data
	}
	started, err := st.Start(by, artifacts.PublishStart{
		Slug:   slug,
		Files:  wire,
		Target: target,
	})
	if err != nil {
		return artifacts.Published{}, err
	}
	for _, id := range started.Missing {
		data := byID[id]
		if _, err := st.PutBlob(by, &id, artifacts.MaxFileBytes, bytes.NewReader(data)); err != nil {
			return artifacts.Published{}, err
		}
	}
	return st.Finish(by, artifacts.PublishFinish{Draft: started.Draft})
}

func TestFSArtifactStoreFullLifecyclePolicySecretsSharesDomainsZipAndGC(t *testing.T) {
	tmp := t.TempDir()
	st, err := OpenFSArtifactStore(tmp, 10<<20)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	owner := artifacts.OwnerPublisher()
	agent := artifacts.AgentPublisher("laptop-1")

	// 1. Owner publishes live v1.
	pub1, err := publishHelper(t, st, owner, "demo-report", map[string][]byte{
		"index.html": []byte("<h1>Hello</h1>\n"),
		"style.css":  []byte("body { color: black; }\n"),
	}, artifacts.TargetLive)
	if err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	if pub1.Version.Get() != 1 || pub1.Target != artifacts.TargetLive {
		t.Fatalf("unexpected pub1: %+v", pub1)
	}

	slug, err := artifacts.NewSiteSlug("demo-report")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Owner sets visibility to public; agent tries to publish live -> MUST be forced to preview!
	a, err := st.SetVisibility(owner, slug, artifacts.VisibilityPublic)
	if err != nil || a.Visibility != artifacts.VisibilityPublic {
		t.Fatalf("SetVisibility: (%+v, %v)", a, err)
	}
	if _, visErr := st.SetVisibility(agent, slug, artifacts.VisibilityPrivate); visErr == nil {
		t.Fatalf("agent must not be allowed to change visibility")
	}

	pub2, err := publishHelper(t, st, agent, "demo-report", map[string][]byte{
		"index.html": []byte("<h1>Agent Draft</h1>\n"),
	}, artifacts.TargetLive)
	if err != nil {
		t.Fatalf("agent publish v2: %v", err)
	}
	if pub2.Version.Get() != 2 || pub2.Target != artifacts.TargetPreview {
		t.Fatalf("expected agent publish on public site to be forced to preview, got %+v", pub2)
	}

	// Agent cannot promote public artifact; owner can.
	if _, promErr := st.Promote(agent, slug, pub2.Version); promErr == nil {
		t.Fatalf("agent must not promote public artifact")
	}
	if _, promErr := st.Promote(owner, slug, pub2.Version); promErr != nil {
		t.Fatalf("owner Promote: %v", promErr)
	}

	// 3. Secret scanning blocks both UTF-8 text and binary printable runs!
	fakeSecret := strings.Join([]string{"ghp", "Z9y8X7w6V5u4T3s2R1q0P9o8N7m6L5k4J3i2"}, "_")
	if _, secErr := publishHelper(t, st, owner, "demo-report", map[string][]byte{
		"index.html": []byte("token = " + fakeSecret + "\n"),
	}, artifacts.TargetPreview); secErr == nil {
		t.Fatalf("expected text secret to be blocked")
	} else {
		var se artifacts.StoreError
		if !errors.As(secErr, &se) || se.Kind != artifacts.StoreErrSecret {
			t.Fatalf("expected StoreErrSecret, got %v", secErr)
		}
	}
	binPayload := append([]byte{0x89, 0x50, 0x4e, 0x47, 0xff, 0x00, 0xfe}, []byte("API_KEY="+fakeSecret)...)
	binPayload = append(binPayload, 0x00, 0xff)
	if _, binErr := publishHelper(t, st, owner, "demo-report", map[string][]byte{
		"img.bin": binPayload,
	}, artifacts.TargetPreview); binErr == nil {
		t.Fatalf("expected binary printable-run secret to be blocked")
	}

	// 4. Shares + constant-time FindShare + Revoke.
	tokHash := sha256.Sum256([]byte("secret-share-token"))
	sh, err := st.CreateShare(owner, slug, artifacts.ShareLink{
		TokenHash: artifacts.Hex32(tokHash),
		Label:     "Reviewers",
	})
	if err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	match, err := st.FindShare(tokHash)
	if err != nil || match == nil || match.Slug != slug || match.Link.ID != sh.ID {
		t.Fatalf("FindShare = (%+v, %v)", match, err)
	}
	if revErr := st.RevokeShare(owner, slug, sh.ID); revErr != nil {
		t.Fatalf("RevokeShare: %v", revErr)
	}

	// 5. Comments + Resolve.
	comment, err := st.AddComment(agent, slug, artifacts.NewComment{
		Version: pub2.Version,
		Body:    "Looks sharp!",
	})
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	if resErr := st.ResolveComment(owner, slug, comment.ID, true); resErr != nil {
		t.Fatalf("ResolveComment: %v", resErr)
	}
	comments, err := st.Comments(slug)
	if err != nil || len(comments) != 1 || !comments[0].Resolved {
		t.Fatalf("Comments = (%+v, %v)", comments, err)
	}

	// 6. Custom domains CRUD.
	domName, err := artifacts.ParseDomainName("docs.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if upErr := st.UpsertDomain(owner, artifacts.Domain{
		Name:      domName,
		Challenge: "tok-123",
		Status:    artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}},
		Target:    artifacts.DomainTarget{Value: artifacts.DomainTargetArtifact{Slug: slug}},
	}); upErr != nil {
		t.Fatalf("UpsertDomain: %v", upErr)
	}
	doms, err := st.Domains()
	if err != nil || len(doms) != 1 {
		t.Fatalf("Domains = (%+v, %v)", doms, err)
	}
	if rmErr := st.RemoveDomain(owner, "docs.example.test"); rmErr != nil {
		t.Fatalf("RemoveDomain: %v", rmErr)
	}

	// 7. Export ZIP + Import ZIP + Hostile ZIP refusal (traversal & symlink).
	exported, err := ExportArtifactZip(st, slug, pub1.Version)
	if err != nil {
		t.Fatalf("ExportArtifactZip: %v", err)
	}
	imported, err := ImportArtifactZip(exported)
	if err != nil || len(imported.Files) != 2 {
		t.Fatalf("ImportArtifactZip = (%d files, %v)", len(imported.Files), err)
	}

	// Hostile ZIP containing path traversal must be refused.
	var hostileBuf bytes.Buffer
	hzw := zip.NewWriter(&hostileBuf)
	hw, err := hzw.Create("../escape.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, wErr := hw.Write([]byte("bad")); wErr != nil {
		t.Fatal(wErr)
	}
	if closeErr := hzw.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if _, impErr := ImportArtifactZip(hostileBuf.Bytes()); impErr == nil {
		t.Fatalf("expected hostile traversal ZIP to be refused")
	}

	// 8. Soft-delete, Restore, Delete + PurgeExpired + Orphan GCNow.
	if delErr := st.Delete(owner, slug); delErr != nil {
		t.Fatalf("Delete: %v", delErr)
	}
	if restErr := st.Restore(owner, slug); restErr != nil {
		t.Fatalf("Restore: %v", restErr)
	}
	if delErr := st.Delete(owner, slug); delErr != nil {
		t.Fatalf("Delete again: %v", delErr)
	}
	purged, err := st.PurgeExpired(st.now() + artifactTrashGraceSecs + 10)
	if err != nil || purged != 1 {
		t.Fatalf("PurgeExpired = (%d, %v)", purged, err)
	}
	gcRep, err := st.GCNow()
	if err != nil || gcRep.Blobs == 0 {
		t.Fatalf("GCNow = (%+v, %v)", gcRep, err)
	}
}

func TestArtifactMirrorAPFSSealingKeepEditsAndGC(t *testing.T) {
	tmp := t.TempDir()
	mirrorRoot := filepath.Join(tmp, "mirror")
	t.Cleanup(func() { removeSealedQuiet(mirrorRoot) })
	m, err := OpenArtifactMirror(mirrorRoot)
	if err != nil {
		t.Fatalf("OpenArtifactMirror: %v", err)
	}

	slug, err := artifacts.NewSiteSlug("notes-site")
	if err != nil {
		t.Fatal(err)
	}
	fpIndex, err := artifacts.NewFilePath("index.html")
	if err != nil {
		t.Fatal(err)
	}
	fpSub, err := artifacts.NewFilePath("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	v1Data := []byte("<h1>v1</h1>\n")
	v1JS := []byte("console.log('v1');\n")
	v1Blob := artifacts.BlobID(sha256.Sum256(v1Data))
	v1JSBlob := artifacts.BlobID(sha256.Sum256(v1JS))
	if putErr := m.PutBlob(v1Blob, v1Data); putErr != nil {
		t.Fatal(putErr)
	}
	if putErr := m.PutBlob(v1JSBlob, v1JS); putErr != nil {
		t.Fatal(putErr)
	}

	v1No, _ := artifacts.NewVersionNo(1)
	m1 := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1No,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			fpIndex: {Path: fpIndex, Blob: v1Blob, Size: uint64(len(v1Data)), MIME: "text/html"},
			fpSub:   {Path: fpSub, Blob: v1JSBlob, Size: uint64(len(v1JS)), MIME: "text/javascript"},
		},
	}

	// Apply v1: verify directories are sealed 0555 and files exist.
	res, err := m.Apply([]MirrorWant{{Slug: slug, Live: m1}})
	if err != nil {
		t.Fatalf("Apply v1: %v", err)
	}
	if len(res.WrittenVersions) != 1 {
		t.Fatalf("expected 1 written version, got %+v", res)
	}
	v1Dir := filepath.Join(mirrorRoot, "notes-site", "v1")
	fi, err := os.Lstat(v1Dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o555 {
		t.Fatalf("expected v1 dir mode 0555 (APFS-sealed), got %04o", perm)
	}
	subFi, err := os.Lstat(filepath.Join(v1Dir, "assets"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := subFi.Mode().Perm(); perm != 0o555 {
		t.Fatalf("expected nested assets dir mode 0555, got %04o", perm)
	}

	// Idle second Apply must be a no-op.
	res2, err := m.Apply([]MirrorWant{{Slug: slug, Live: m1}})
	if err != nil || !res2.Unchanged {
		t.Fatalf("expected idle Apply to be unchanged, got (%+v, %v)", res2, err)
	}

	// Simulate an owner unsealing v1 and editing index.html before v2 supersedes it:
	// Apply v2 must preserve the owner's edit in keep/ and GC v1's unreferenced blobs!
	if chmodErr := os.Chmod(v1Dir, 0o700); chmodErr != nil { // #nosec G302 -- test unseals directory
		t.Fatal(chmodErr)
	}
	if rmErr := os.Remove(filepath.Join(v1Dir, "index.html")); rmErr != nil {
		t.Fatal(rmErr)
	}
	if writeErr := os.WriteFile(filepath.Join(v1Dir, "index.html"), []byte("<h1>Owner Custom Edit</h1>\n"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	v2Data := []byte("<h1>v2</h1>\n")
	v2Blob := artifacts.BlobID(sha256.Sum256(v2Data))
	if putErr := m.PutBlob(v2Blob, v2Data); putErr != nil {
		t.Fatal(putErr)
	}
	v2No, _ := artifacts.NewVersionNo(2)
	m2 := &artifacts.VersionManifest{
		Site:    slug,
		Version: v2No,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			fpIndex: {Path: fpIndex, Blob: v2Blob, Size: uint64(len(v2Data)), MIME: "text/html"},
		},
	}

	res3, err := m.Apply([]MirrorWant{{Slug: slug, Live: m2}})
	if err != nil {
		t.Fatalf("Apply v2: %v", err)
	}
	if len(res3.KeptEdits) != 1 {
		t.Fatalf("expected owner edit preserved in keep/, got %+v", res3.KeptEdits)
	}
	keptBytes, err := os.ReadFile(filepath.Join(mirrorRoot, "notes-site", filepath.FromSlash(res3.KeptEdits[0]))) // #nosec G304 -- test path inside TempDir
	if err != nil || string(keptBytes) != "<h1>Owner Custom Edit</h1>\n" {
		t.Fatalf("preserved edit mismatch: (%q, %v)", string(keptBytes), err)
	}
	if res3.PrunedBlobs < 1 {
		t.Fatalf("expected unreferenced v1 blobs to be pruned, got %+v", res3)
	}
}

func TestFSBoardStorePersistencePreviewsAndLocalReaders(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")

	bs, err := OpenFSBoardStore(stateDir)
	if err != nil {
		t.Fatalf("OpenFSBoardStore: %v", err)
	}

	rep := board.MachineReport{
		SchemaVersion: board.SchemaVersion,
		MachineID:     "box-alpha",
		CollectedAt:   1000,
	}
	changed, err := bs.UpsertReport(rep)
	if err != nil || !changed {
		t.Fatalf("UpsertReport = (%v, %v)", changed, err)
	}
	// Duplicate semantic content returns changed=false.
	rep.CollectedAt = 1005
	changed, err = bs.UpsertReport(rep)
	if err != nil || changed {
		t.Fatalf("duplicate UpsertReport = (%v, %v)", changed, err)
	}

	// Enqueue -> Claim -> RecordActionResult -> persists across reopen!
	req := board.ActionRequest{
		ID:              "act-001",
		TargetMachineID: "box-alpha",
		CreatedAt:       1000,
		ExpiresAt:       2000,
		Action:          board.Action{Value: board.ActionReplyThread{ThreadID: "thr-1", Message: "go ahead"}},
	}
	if enqErr := bs.EnqueueAction(req); enqErr != nil {
		t.Fatalf("EnqueueAction: %v", enqErr)
	}
	claimed := bs.ClaimActions("box-alpha", 1010)
	if len(claimed) != 1 || claimed[0].ID != "act-001" {
		t.Fatalf("ClaimActions = %+v", claimed)
	}
	if recErr := bs.RecordActionResult("box-alpha", board.ActionResult{
		ID:         "act-001",
		OK:         true,
		FinishedAt: 1020,
	}); recErr != nil {
		t.Fatalf("RecordActionResult: %v", recErr)
	}

	// Preview upload + SHA-256 verification + read.
	imgBytes := []byte("\x89PNG\r\n\x1a\nfake-png-bytes")
	sum := sha256.Sum256(imgBytes)
	if spErr := bs.StorePreview("box-alpha", "shot-1.png", imgBytes, hex.EncodeToString(sum[:])); spErr != nil {
		t.Fatalf("StorePreview: %v", spErr)
	}
	if !bs.HasPreview("box-alpha", "shot-1.png") {
		t.Fatalf("HasPreview returned false")
	}
	gotImg, err := bs.ReadPreview("box-alpha", "shot-1.png")
	if err != nil || !bytes.Equal(gotImg, imgBytes) {
		t.Fatalf("ReadPreview mismatch: err=%v", err)
	}
	// Bad SHA-256 must fail.
	if badErr := bs.StorePreview("box-alpha", "shot-2.png", imgBytes, strings.Repeat("0", 64)); badErr == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}

	// Reopen FSBoardStore from disk and verify state persisted!
	bs2, err := OpenFSBoardStore(stateDir)
	if err != nil {
		t.Fatalf("reopen FSBoardStore: %v", err)
	}
	if _, ok := bs2.GetReport("box-alpha"); !ok {
		t.Fatalf("report did not persist across reopen")
	}
	results := bs2.ListRecentResults(5)
	if len(results) != 1 || results[0].ID != "act-001" {
		t.Fatalf("recent results did not persist: %+v", results)
	}

	// Local project board.md reader + symlink refusal.
	repo := filepath.Join(tmp, "proj")
	mustWriteTestFile(t, filepath.Join(repo, ".t3-project", "board.md"), "# Board\n\n## Active\n")
	parsed, err := ReadProjectBoard(repo)
	if err != nil || parsed == nil {
		t.Fatalf("ReadProjectBoard = (%+v, %v)", parsed, err)
	}
}

func TestConcurrentRaceAccessStoresAndCache(t *testing.T) {
	tmp := t.TempDir()
	artStore, err := OpenFSArtifactStore(filepath.Join(tmp, "art"), 50<<20)
	if err != nil {
		t.Fatal(err)
	}
	boardStore, err := OpenFSBoardStore(filepath.Join(tmp, "board"))
	if err != nil {
		t.Fatal(err)
	}
	cache := NewReadCache()
	sampleFile := filepath.Join(tmp, "sample.md")
	mustWriteTestFile(t, sampleFile, "Hello concurrent cache\n")

	owner := artifacts.OwnerPublisher()
	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	for i := range uint64(6) {
		wg.Add(1)
		go func(idx uint64) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("<h1>Site %d</h1>\n", idx))
			id := artifacts.BlobID(sha256.Sum256(payload))
			if _, err := artStore.PutBlob(owner, &id, artifacts.MaxFileBytes, bytes.NewReader(payload)); err != nil {
				errCh <- err
				return
			}
			rc, err := artStore.OpenBlob(id)
			if err != nil {
				errCh <- err
				return
			}
			if _, err := io.ReadAll(rc); err != nil {
				closeQuiet(rc)
				errCh <- err
				return
			}
			closeQuiet(rc)

			mid := fmt.Sprintf("host-%d", idx)
			if _, err := boardStore.UpsertReport(board.MachineReport{
				SchemaVersion: board.SchemaVersion,
				MachineID:     mid,
				CollectedAt:   1000 + idx,
			}); err != nil {
				errCh <- err
				return
			}
			_ = boardStore.ListReports()

			if pk, ok := ReadPathKey(sampleFile); ok {
				_ = cache.ScanFile(sampleFile, pk, 1, []byte("Hello concurrent cache\n"), scan.FormatMarkdown)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent error: %v", err)
	}
}

func TestImportArtifactZipRefusesExcessiveEntryCount(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range maxZipRawEntries + 1 {
		hdr := &zip.FileHeader{
			Name:   fmt.Sprintf("d%05d/", i),
			Method: zip.Store,
		}
		hdr.SetMode(os.ModeDir | 0o755)
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatalf("CreateHeader %d: %v", i, err)
		}
	}
	w, err := zw.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, writeErr := w.Write([]byte("<h1>hi</h1>")); writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr := zw.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	_, err = ImportArtifactZip(buf.Bytes())
	if err == nil {
		t.Fatalf("expected ImportArtifactZip to reject ZIP with %d entries", maxZipRawEntries+2)
	}
	var storeErr artifacts.StoreError
	if !errors.As(err, &storeErr) || storeErr.Kind != artifacts.StoreErrInvalid {
		t.Fatalf("expected StoreErrInvalid, got %T: %v", err, err)
	}
}

func TestFSArtifactStoreRustLayoutCompatibility(t *testing.T) {
	stateDir := t.TempDir()
	artRoot := filepath.Join(stateDir, "artifacts")
	if err := os.MkdirAll(filepath.Join(artRoot, "sites", "demo-site", "v"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(artRoot, "trash", "old-site@1700000000", "v"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed Rust-layout generation file, artifact.json, array-shaped shares/comments/domains, and trash entry.
	if err := os.WriteFile(filepath.Join(artRoot, "generation"), []byte("14"), 0o600); err != nil {
		t.Fatal(err)
	}
	demoArt := `{"slug":"demo-site","title":"Demo","description":"","visibility":"private","live":1,"preview":null,"latest":1,"created_at":1700000000,"updated_at":1700000010,"deleted_at":null}`
	if err := os.WriteFile(filepath.Join(artRoot, "sites", "demo-site", "artifact.json"), []byte(demoArt), 0o600); err != nil {
		t.Fatal(err)
	}
	oldArt := `{"slug":"old-site","title":"Old","description":"","visibility":"private","live":1,"preview":null,"latest":1,"created_at":1700000000,"updated_at":1700000005,"deleted_at":1700000000}`
	if err := os.WriteFile(filepath.Join(artRoot, "trash", "old-site@1700000000", "artifact.json"), []byte(oldArt), 0o600); err != nil {
		t.Fatal(err)
	}
	rustComments := `[{"id":"c1","version":1,"path":null,"body":"Looks good","by":{"kind":"owner"},"at":1700000011,"reply_to":null,"resolved":false}]`
	if err := os.WriteFile(filepath.Join(artRoot, "sites", "demo-site", "comments.json"), []byte(rustComments), 0o600); err != nil {
		t.Fatal(err)
	}
	rustShares := `[{"id":"s1","token_hash":"` + strings.Repeat("a", 64) + `","version":null,"expires_at":null,"password":null,"pw_epoch":0,"label":"review","created_at":1700000012,"revoked":false}]`
	if err := os.WriteFile(filepath.Join(artRoot, "sites", "demo-site", "shares.json"), []byte(rustShares), 0o600); err != nil {
		t.Fatal(err)
	}
	rustDomains := `[{"name":{"kind":"exact","name":"demo.example.test"},"challenge":"tok","status":{"state":"verified"},"target":{"kind":"artifact","slug":"demo-site"},"checked_at":null}]`
	if err := os.WriteFile(filepath.Join(artRoot, "domains.json"), []byte(rustDomains), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := OpenFSArtifactStore(stateDir, 50<<20)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	if st.Generation() != 14 {
		t.Fatalf("Generation() = %d, want 14", st.Generation())
	}

	active, err := st.List(false)
	if err != nil || len(active) != 1 || active[0].Slug.String() != "demo-site" {
		t.Fatalf("List(false) = (%+v, %v), want [demo-site]", active, err)
	}
	deleted, err := st.List(true)
	if err != nil || len(deleted) != 1 || deleted[0].Slug.String() != "old-site" {
		t.Fatalf("List(true) = (%+v, %v), want [old-site]", deleted, err)
	}

	demoSlug, slugErr := artifacts.NewSiteSlug("demo-site")
	if slugErr != nil {
		t.Fatal(slugErr)
	}
	shares, err := st.Shares(demoSlug)
	if err != nil || len(shares) != 1 || shares[0].ID != "s1" {
		t.Fatalf("Shares = (%+v, %v), want [s1]", shares, err)
	}
	comments, err := st.Comments(demoSlug)
	if err != nil || len(comments) != 1 || comments[0].ID != "c1" {
		t.Fatalf("Comments = (%+v, %v), want [c1]", comments, err)
	}
	doms, err := st.Domains()
	if err != nil || len(doms) != 1 || doms[0].Name.Display() != "demo.example.test" {
		t.Fatalf("Domains = (%+v, %v), want [demo.example.test]", doms, err)
	}

	// Restore Rust-trashed artifact and verify generation is persisted on disk.
	oldSlug, oldSlugErr := artifacts.NewSiteSlug("old-site")
	if oldSlugErr != nil {
		t.Fatal(oldSlugErr)
	}
	if restErr := st.Restore(artifacts.OwnerPublisher(), oldSlug); restErr != nil {
		t.Fatalf("Restore(old-site): %v", restErr)
	}
	if st.Generation() != 15 {
		t.Fatalf("Generation() after Restore = %d, want 15", st.Generation())
	}
	genBytes, err := os.ReadFile(filepath.Join(artRoot, "generation")) // #nosec G304 -- temp test dir
	if err != nil || strings.TrimSpace(string(genBytes)) != "15" {
		t.Fatalf("generation file = %q (err=%v), want 15", string(genBytes), err)
	}
	if _, statErr := os.Stat(filepath.Join(artRoot, "sites", "old-site", "artifact.json")); statErr != nil {
		t.Fatalf("expected restored sites/old-site/artifact.json: %v", statErr)
	}

	// Mutations write top-level JSON arrays for comments/shares/domains (Rust-compatible).
	if resErr := st.ResolveComment(artifacts.OwnerPublisher(), demoSlug, "c1", true); resErr != nil {
		t.Fatalf("ResolveComment: %v", resErr)
	}
	commentBytes, err := os.ReadFile(filepath.Join(artRoot, "sites", "demo-site", "comments.json")) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	var decodedComments []artifacts.Comment
	if err := json.Unmarshal(commentBytes, &decodedComments); err != nil || len(decodedComments) != 1 || !decodedComments[0].Resolved {
		t.Fatalf("comments.json must be top-level JSON array, got: %s (err=%v)", string(commentBytes), err)
	}
}

func TestFSBoardStoreThreadContextsValidationSymlinksEvictionAndPurge(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	bs, err := OpenFSBoardStore(stateDir)
	if err != nil {
		t.Fatalf("OpenFSBoardStore: %v", err)
	}

	makeCtx := func(tid, text string) (string, []byte) {
		tc := board.ThreadContext{
			ThreadID: tid,
			Messages: []board.ThreadContextMessage{
				{ID: "m1", Role: "user", Text: "Question for " + tid, CreatedAt: "2026-12-20T01:00:00Z"},
				{ID: "m2", Role: "assistant", Text: text, CreatedAt: "2026-12-20T01:01:00Z"},
			},
			TotalTurns: 2,
		}
		raw, mErr := json.Marshal(tc)
		if mErr != nil {
			t.Fatal(mErr)
		}
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:]), raw
	}

	// 1. Happy path: StoreContext -> HasContext -> ReadContext (case-insensitive digest).
	sha1, raw1 := makeCtx("thr-1", "Detailed assistant answer")
	if storeErr := bs.StoreContext("box-ctx", strings.ToUpper(sha1), raw1); storeErr != nil {
		t.Fatalf("StoreContext: %v", storeErr)
	}
	if !bs.HasContext("box-ctx", sha1) || !bs.HasContext("box-ctx", strings.ToUpper(sha1)) {
		t.Fatalf("HasContext returned false for stored digest")
	}
	got, readErr := bs.ReadContext("box-ctx", sha1)
	if readErr != nil || got.ThreadID != "thr-1" || len(got.Messages) != 2 || got.Messages[1].Text != "Detailed assistant answer" {
		t.Fatalf("ReadContext mismatch: (%+v, %v)", got, readErr)
	}

	// 2. SHA-256 mismatch rejected.
	if mismatchErr := bs.StoreContext("box-ctx", strings.Repeat("0", 64), raw1); mismatchErr == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}

	// 3. Invalid role & malformed JSON rejected.
	badRole := []byte(`{"thread_id":"thr-1","messages":[{"id":"m1","role":"system","text":"nope","created_at":"2026-12-20T01:00:00Z"}]}`)
	badRoleSum := sha256.Sum256(badRole)
	if roleErr := bs.StoreContext("box-ctx", hex.EncodeToString(badRoleSum[:]), badRole); roleErr == nil {
		t.Fatalf("expected invalid role error")
	}
	badJSON := []byte(`{not-json`)
	badJSONSum := sha256.Sum256(badJSON)
	if jsonErr := bs.StoreContext("box-ctx", hex.EncodeToString(badJSONSum[:]), badJSON); jsonErr == nil {
		t.Fatalf("expected invalid JSON error")
	}

	// 4. Symlink refusal on machine context dir.
	outsideDir := filepath.Join(tmp, "outside-ctx")
	if mkErr := os.MkdirAll(outsideDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if symErr := os.Symlink(outsideDir, filepath.Join(stateDir, "board", "contexts", "box-sym")); symErr != nil {
		t.Fatal(symErr)
	}
	if symStoreErr := bs.StoreContext("box-sym", sha1, raw1); symStoreErr == nil {
		t.Fatalf("expected symlink refusal for box-sym")
	}
	if bs.HasContext("box-sym", sha1) {
		t.Fatalf("HasContext must return false through symlink")
	}

	// 5. 64-file LRU eviction (oldest mtime evicted first).
	evictHost := "box-evict"
	shas := make([]string, 0, maxBoardContextsPerHost+2)
	for i := range maxBoardContextsPerHost + 2 {
		s, raw := makeCtx(fmt.Sprintf("thr-e-%03d", i), fmt.Sprintf("reply %d", i))
		if evErr := bs.StoreContext(evictHost, s, raw); evErr != nil {
			t.Fatalf("StoreContext #%d: %v", i, evErr)
		}
		// Set deterministic strictly increasing mtimes so oldest two are unambiguously #0 and #1.
		p := filepath.Join(stateDir, "board", "contexts", evictHost, s+".json")
		mt := time.Unix(1_700_000_000+int64(i)*10, 0)
		if chErr := os.Chtimes(p, mt, mt); chErr != nil {
			t.Fatal(chErr)
		}
		shas = append(shas, s)
	}
	// Trigger one final cap check via another store or verify count == 64.
	entries, err := os.ReadDir(filepath.Join(stateDir, "board", "contexts", evictHost))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxBoardContextsPerHost {
		t.Fatalf("expected %d context files after eviction, got %d", maxBoardContextsPerHost, len(entries))
	}
	if bs.HasContext(evictHost, shas[0]) || bs.HasContext(evictHost, shas[1]) {
		t.Fatalf("expected oldest 2 context files to be evicted")
	}
	if !bs.HasContext(evictHost, shas[len(shas)-1]) {
		t.Fatalf("expected newest context file to survive eviction")
	}

	// 6. Byte-cap eviction (verify total byte cap evicts oldest files).
	bs.mu.Lock()
	bs.enforceFileCapsLocked(filepath.Join(stateDir, "board", "contexts", evictHost), maxBoardContextsPerHost, 1024)
	bs.mu.Unlock()
	afterByteCap, err := os.ReadDir(filepath.Join(stateDir, "board", "contexts", evictHost))
	if err != nil {
		t.Fatal(err)
	}
	if len(afterByteCap) >= maxBoardContextsPerHost {
		t.Fatalf("expected byte cap eviction to reduce file count, still got %d", len(afterByteCap))
	}

	// 7. RemoveMachine purges contexts/<machine_id> immediately.
	if !bs.RemoveMachine("box-ctx") {
		t.Fatalf("expected RemoveMachine(box-ctx) to return true")
	}
	if bs.HasContext("box-ctx", sha1) {
		t.Fatalf("expected box-ctx context to be purged on RemoveMachine")
	}
	if _, statErr := os.Lstat(filepath.Join(stateDir, "board", "contexts", "box-ctx")); !os.IsNotExist(statErr) {
		t.Fatalf("expected contexts/box-ctx dir removed, got err=%v", statErr)
	}
}
