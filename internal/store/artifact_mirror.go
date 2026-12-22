package store

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	mirrorBlobsDir   = ".blobs"
	mirrorMetaFile   = ".meta.json"
	mirrorEtagFile   = ".etag"
	mirrorKeepDir    = "keep"
	mirrorMaxMeta    = 4 << 20
	mirrorMaxEtag    = 256
	mirrorKeepMaxCap = 25 << 20
)

// MirrorWant describes the desired versions of one artifact to mirror locally.
type MirrorWant struct {
	Slug     artifacts.SiteSlug
	Live     *artifacts.VersionManifest
	Preview  *artifacts.VersionManifest
	KeepLive bool
}

// MirrorApplied summarizes what ArtifactMirror.Apply changed on disk.
type MirrorApplied struct {
	WrittenVersions []string
	RemovedVersions []string
	RemovedSites    []string
	KeptEdits       []string
	PrunedBlobs     int
	Unchanged       bool
}

// ArtifactMirror maintains a read-only local mirror of published artifacts under
// ~/.local/share/mixtape/artifacts/ using APFS-safe 0555 sealing (rename staging
// directory while writable, THEN seal 0555 deepest-first via safefs.RenameAndSeal).
type ArtifactMirror struct {
	root string
}

// OpenArtifactMirror creates or opens an ArtifactMirror at root, verifying root
// contains no symlink components under its parent and cleaning up stale staging dirs.
func OpenArtifactMirror(root string) (*ArtifactMirror, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, errors.New("artifact mirror root is not a real directory")
	}
	blobsDir := filepath.Join(root, mirrorBlobsDir)
	if err := os.MkdirAll(blobsDir, 0o700); err != nil {
		return nil, err
	}
	m := &ArtifactMirror{root: root}
	m.cleanupStaleStaging()
	return m, nil
}

// OpenArtifactMirrorReadOnly opens an existing ArtifactMirror at root without
// creating directories or cleaning up staging directories. It verifies that
// root and root/.blobs exist as real non-symlink directories with no symlink
// components along root.
func OpenArtifactMirrorReadOnly(root string) (*ArtifactMirror, error) {
	cleanRoot := filepath.Clean(root)
	if err := safefs.CheckNoSymlinksAlong(cleanRoot); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(cleanRoot)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, errors.New("artifact mirror root is not a real directory")
	}
	blobsDir := filepath.Join(cleanRoot, mirrorBlobsDir)
	bfi, err := os.Lstat(blobsDir)
	if err != nil {
		return nil, err
	}
	if bfi.Mode()&os.ModeSymlink != 0 || !bfi.IsDir() {
		return nil, errors.New("artifact mirror .blobs is not a real directory")
	}
	return &ArtifactMirror{root: cleanRoot}, nil
}

// Root returns the mirror's root directory path.
func (m *ArtifactMirror) Root() string {
	return m.root
}

// MirrorEtagAt reads the saved ETag from root/.etag if present, without modifying disk.
func MirrorEtagAt(root string) string {
	data, err := safefs.ReadBoundedRegular(filepath.Join(root, mirrorEtagFile), mirrorMaxEtag)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SetEtag atomically persists the hub's ETag under root/.etag.
func (m *ArtifactMirror) SetEtag(etag string) error {
	return safefs.WriteAtomicPath(filepath.Join(m.root, mirrorEtagFile), []byte(strings.TrimSpace(etag)+"\n"), 0o600)
}

func (m *ArtifactMirror) blobPath(id artifacts.BlobID) string {
	h := id.Hex()
	return filepath.Join(m.root, mirrorBlobsDir, h[:2], h)
}

// HasBlob reports whether content-addressed blob id is already cached in .blobs/.
func (m *ArtifactMirror) HasBlob(id artifacts.BlobID) bool {
	fi, err := os.Lstat(m.blobPath(id))
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

// PutBlob verifies data hashes to id and stores it in .blobs/<2hex>/<64hex> at mode 0444.
func (m *ArtifactMirror) PutBlob(id artifacts.BlobID, data []byte) error {
	if artifacts.BlobID(sha256.Sum256(data)) != id {
		return errors.New("mirror blob SHA-256 mismatch")
	}
	if m.HasBlob(id) {
		return nil
	}
	dst := m.blobPath(id)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return safefs.WriteAtomicPath(dst, data, 0o444)
}

// Manifest reads the saved manifest for slug at version v from <root>/<slug>/v<n>/.meta.json.
func (m *ArtifactMirror) Manifest(slug artifacts.SiteSlug, v artifacts.VersionNo) (*artifacts.VersionManifest, error) {
	vDir := m.versionDir(slug, v)
	metaPath := filepath.Join(vDir, mirrorMetaFile)
	ok, err := checkNoSymlinksUnder(m.root, metaPath, false)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil //nolint:nilnil // missing version manifest returns (nil, nil)
	}
	data, err := safefs.ReadBoundedRegular(metaPath, mirrorMaxMeta)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // missing version manifest returns (nil, nil)
		}
		return nil, err
	}
	var manifest artifacts.VersionManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// HasVersion reports whether <root>/<slug>/v<n> exists and holds a valid manifest.
func (m *ArtifactMirror) HasVersion(slug artifacts.SiteSlug, v artifacts.VersionNo) bool {
	manifest, err := m.Manifest(slug, v)
	return err == nil && manifest != nil && manifest.Site == slug && manifest.Version == v
}

func (m *ArtifactMirror) siteDir(slug artifacts.SiteSlug) string {
	return filepath.Join(m.root, slug.String())
}

func (m *ArtifactMirror) versionDir(slug artifacts.SiteSlug, v artifacts.VersionNo) string {
	return filepath.Join(m.siteDir(slug), "v"+v.String())
}

// Apply reconciles the mirror directory to match wants, preserving any owner
// edits in a fallback directory if no external keep root is supplied.
func (m *ArtifactMirror) Apply(wants []MirrorWant) (MirrorApplied, error) {
	return m.ApplyKeeping(wants, "")
}

// ApplyKeeping reconciles the mirror directory to match wants:
//   - Stages each missing version in <slug>/.v<n>.tmp (writable), hard-linking blobs
//     with copy fallback, then calls safefs.RenameAndSeal(staging, v<n>) so APFS
//     renameat(2) ALWAYS runs while writable and seals 0555 deepest-first afterward.
//   - Updates <slug>/live and <slug>/preview symlinks atomically.
//   - Preserves any owner-modified or added files inside superseded, deleted, or
//     max_mb-evicted versions into keepRoot (outside the mirror when supplied)
//     before removing sealed version directories.
//   - Removes only Mixtape-managed version dirs, slot symlinks, and temp/manifest
//     files for removed sites, followed by non-recursive os.Remove on the site
//     directory so owner-placed files in the site directory are never deleted.
//   - GCs unreferenced blobs (nlink <= 1).
func (m *ArtifactMirror) ApplyKeeping(wants []MirrorWant, keepRoot string) (MirrorApplied, error) {
	var res MirrorApplied
	wantSites := make(map[string]MirrorWant, len(wants))
	for _, w := range wants {
		wantSites[w.Slug.String()] = w
	}

	// Ensure every wanted site and version is materialized and sealed.
	sortedWants := append([]MirrorWant(nil), wants...)
	sort.Slice(sortedWants, func(i, j int) bool {
		return sortedWants[i].Slug < sortedWants[j].Slug
	})

	linksChanged := false
	for _, w := range sortedWants {
		sDir := m.siteDir(w.Slug)
		if err := os.MkdirAll(sDir, 0o700); err != nil {
			return res, err
		}
		if ok, err := checkNoSymlinksUnder(m.root, sDir, false); err != nil || !ok {
			return res, fmt.Errorf("mirror site directory %s contains a symlink", w.Slug)
		}

		wantedVers := make(map[uint32]*artifacts.VersionManifest)
		if w.Live != nil {
			wantedVers[w.Live.Version.Get()] = w.Live
		}
		if w.Preview != nil {
			wantedVers[w.Preview.Version.Get()] = w.Preview
		}

		for _, verNum := range sortedUint32Keys(wantedVers) {
			manifest, ok := wantedVers[verNum]
			if !ok || manifest == nil {
				continue
			}
			if m.HasVersion(w.Slug, manifest.Version) {
				continue
			}
			if err := m.stageAndSealVersion(w.Slug, manifest); err != nil {
				return res, err
			}
			res.WrittenVersions = append(res.WrittenVersions, fmt.Sprintf("%s/v%d", w.Slug, verNum))
		}

		// Reconcile live / preview symlinks.
		if changed, err := reconcileMirrorSlotLink(sDir, "live", w.Live); err != nil {
			return res, err
		} else if changed {
			linksChanged = true
		}
		if changed, err := reconcileMirrorSlotLink(sDir, "preview", w.Preview); err != nil {
			return res, err
		} else if changed {
			linksChanged = true
		}

		// Remove superseded version directories after preserving any owner edits.
		entries, err := os.ReadDir(sDir)
		if err != nil {
			return res, err
		}
		for _, e := range entries {
			vNum, isVer := parseMirrorVersionDir(e.Name())
			if !isVer {
				continue
			}
			if _, keep := wantedVers[vNum]; keep {
				continue
			}
			vPath := filepath.Join(sDir, e.Name())
			vfi, lerr := os.Lstat(vPath)
			if lerr != nil || vfi.Mode()&os.ModeSymlink != 0 || !vfi.IsDir() {
				continue
			}
			kept, err := m.preserveOwnerEdits(sDir, w.Slug.String(), vPath, keepRoot)
			if err != nil {
				return res, err
			}
			res.KeptEdits = append(res.KeptEdits, kept...)
			if err := safefs.RemoveSealedAll(vPath); err != nil && !os.IsNotExist(err) {
				return res, err
			}
			res.RemovedVersions = append(res.RemovedVersions, fmt.Sprintf("%s/%s", w.Slug, e.Name()))
		}
	}

	// Remove sites no longer present in wants (deleted or evicted by max_mb):
	// preserve owner edits in every version dir first, then remove only
	// Mixtape-managed version dirs, slot symlinks, and temp/manifest files,
	// and finish with a non-recursive os.Remove on the site dir so owner files survive.
	rootEntries, err := os.ReadDir(m.root)
	if err != nil {
		return res, err
	}
	for _, e := range rootEntries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if _, wanted := wantSites[name]; wanted {
			continue
		}
		if _, slugErr := artifacts.NewSiteSlug(name); slugErr != nil {
			continue
		}
		sitePath := filepath.Join(m.root, name)
		fi, err := os.Lstat(sitePath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		siteEntries, err := os.ReadDir(sitePath)
		if err != nil {
			return res, err
		}
		siteTouched := false
		for _, se := range siteEntries {
			child := se.Name()
			childPath := filepath.Join(sitePath, child)
			cfi, lerr := os.Lstat(childPath)
			if lerr != nil {
				continue
			}
			if _, isVer := parseMirrorVersionDir(child); isVer && cfi.Mode()&os.ModeSymlink == 0 && cfi.IsDir() {
				kept, kErr := m.preserveOwnerEdits(sitePath, name, childPath, keepRoot)
				if kErr != nil {
					return res, kErr
				}
				res.KeptEdits = append(res.KeptEdits, kept...)
				if rmErr := safefs.RemoveSealedAll(childPath); rmErr != nil && !os.IsNotExist(rmErr) {
					return res, rmErr
				}
				res.RemovedVersions = append(res.RemovedVersions, fmt.Sprintf("%s/%s", name, child))
				siteTouched = true
				continue
			}
			if (child == "live" || child == "preview") && cfi.Mode()&os.ModeSymlink != 0 {
				if rmErr := os.Remove(childPath); rmErr != nil && !os.IsNotExist(rmErr) {
					return res, rmErr
				}
				siteTouched = true
				continue
			}
			if isMirrorManagedLeftover(child) {
				if cfi.Mode()&os.ModeSymlink == 0 && cfi.IsDir() {
					if rmErr := safefs.RemoveSealedAll(childPath); rmErr != nil && !os.IsNotExist(rmErr) {
						return res, rmErr
					}
				} else if rmErr := os.Remove(childPath); rmErr != nil && !os.IsNotExist(rmErr) {
					return res, rmErr
				}
				siteTouched = true
			}
		}
		// Non-recursive remove: succeeds only when no owner files remain in sitePath.
		if rmErr := os.Remove(sitePath); rmErr == nil {
			siteTouched = true
		}
		if siteTouched {
			res.RemovedSites = append(res.RemovedSites, name)
		}
	}

	// Garbage collect unreferenced blobs (link count <= 1).
	res.PrunedBlobs = m.gcUnreferencedBlobs()
	res.Unchanged = !linksChanged && len(res.WrittenVersions) == 0 && len(res.RemovedVersions) == 0 && len(res.RemovedSites) == 0 && len(res.KeptEdits) == 0 && res.PrunedBlobs == 0
	return res, nil
}

func isMirrorManagedLeftover(name string) bool {
	if name == ".live.tmp" || name == ".preview.tmp" {
		return true
	}
	if strings.HasPrefix(name, ".live.mixtape-bridge-") || strings.HasPrefix(name, ".preview.mixtape-bridge-") {
		return true
	}
	if !strings.HasPrefix(name, ".v") {
		return false
	}
	return strings.HasSuffix(name, ".json") || strings.Contains(name, ".tmp")
}

// stageAndSealVersion builds <slug>/.v<n>.tmp while writable, writes every file
// (hard-linking from .blobs/ with copy fallback) and .meta.json, then calls
// safefs.RenameAndSeal so rename happens BEFORE 0555 sealing (APFS-safe!).
func (m *ArtifactMirror) stageAndSealVersion(slug artifacts.SiteSlug, manifest *artifacts.VersionManifest) error {
	sDir := m.siteDir(slug)
	staging := filepath.Join(sDir, fmt.Sprintf(".v%s.tmp.%d", manifest.Version.String(), os.Getpid()))
	dst := m.versionDir(slug, manifest.Version)

	if err := safefs.RemoveSealedAll(staging); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return err
	}
	success := false
	defer func() {
		if !success {
			removeSealedQuiet(staging)
		}
	}()

	paths := make([]artifacts.FilePath, 0, len(manifest.Files))
	for fp := range manifest.Files {
		paths = append(paths, fp)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i] < paths[j] })

	for _, fp := range paths {
		entry := manifest.Files[fp]
		srcBlob := m.blobPath(entry.Blob)
		if !m.HasBlob(entry.Blob) {
			return fmt.Errorf("missing blob %s for %s/%s", entry.Blob.Hex(), slug, fp)
		}
		target := filepath.Join(staging, filepath.FromSlash(fp.String()))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := linkOrCopyBlob(srcBlob, target); err != nil {
			return err
		}
	}

	metaBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	metaBytes = append(metaBytes, '\n')
	if err := safefs.WriteAtomicPath(filepath.Join(staging, mirrorMetaFile), metaBytes, 0o444); err != nil {
		return err
	}

	// If destination somehow already exists, clear it safely before rename.
	if _, err := os.Lstat(dst); err == nil {
		if err := safefs.RemoveSealedAll(dst); err != nil {
			return err
		}
	}

	// CRITICAL APFS INVARIANT: rename staging -> dst while writable, THEN seal 0555 deepest-first!
	if err := safefs.RenameAndSeal(staging, dst); err != nil {
		return err
	}
	success = true
	return nil
}

func linkOrCopyBlob(srcBlob, dst string) error {
	if err := os.Link(srcBlob, dst); err == nil {
		return nil
	}
	// Fallback when hard-linking is unavailable (e.g. cross-device or FS restrictions).
	in, err := os.Open(srcBlob) // #nosec G304 -- validated content-addressed blob path
	if err != nil {
		return err
	}
	defer closeQuiet(in)
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444) // #nosec G302,G304 -- read-only mirror blob copy
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		closeQuiet(out)
		return err
	}
	return out.Close()
}

func reconcileMirrorSlotLink(siteDir, slot string, manifest *artifacts.VersionManifest) (bool, error) {
	linkPath := filepath.Join(siteDir, slot)
	if manifest == nil {
		if fi, err := os.Lstat(linkPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	want := "v" + manifest.Version.String()
	if fi, err := os.Lstat(linkPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if cur, err := os.Readlink(linkPath); err == nil && cur == want {
				return false, nil
			}
		} else {
			// Refuse to overwrite a non-symlink user file/dir.
			return false, fmt.Errorf("mirror slot %s is not a symlink", linkPath)
		}
	}
	if err := atomicReplacePathWithSymlink(siteDir, slot, want); err != nil {
		return false, err
	}
	return true, nil
}

// preserveOwnerEdits inspects a version directory about to be removed against its
// .meta.json manifest; any regular file that was modified or added by the owner is
// copied into keepRoot/<slug>/<version>/<rel> (outside the mirror) when keepRoot
// is non-empty, or <siteDir>/keep/<timestamp>-<version>/<rel> as a fallback.
func (m *ArtifactMirror) preserveOwnerEdits(siteDir, slugName, versionDir, keepRoot string) ([]string, error) {
	var manifest artifacts.VersionManifest
	metaPath := filepath.Join(versionDir, mirrorMetaFile)
	if metaBytes, readErr := safefs.ReadBoundedRegular(metaPath, mirrorMaxMeta); readErr == nil {
		if unmarshalErr := json.Unmarshal(metaBytes, &manifest); unmarshalErr != nil {
			manifest.Files = nil
		}
	} else if !os.IsNotExist(readErr) {
		return nil, readErr
	}

	var kept []string
	verBase := filepath.Base(versionDir)
	stamp := fmt.Sprintf("%d-%s", time.Now().Unix(), verBase)
	walkErr := filepath.WalkDir(versionDir, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, relErr := filepath.Rel(versionDir, p)
		if relErr != nil {
			return relErr
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == mirrorMetaFile {
			return nil
		}
		data, fileErr := safefs.ReadBoundedRegular(p, mirrorKeepMaxCap)
		if fileErr != nil {
			return fileErr
		}
		digest := artifacts.BlobID(sha256.Sum256(data))
		var matchedEntry *artifacts.FileEntry
		if fp, err := artifacts.NewFilePath(slashRel); err == nil {
			if entry, exists := manifest.Files[fp]; exists {
				if entry.Blob == digest {
					// Unmodified file matching manifest.
					return nil
				}
				entryCopy := entry
				matchedEntry = &entryCopy
			}
		}

		var dst string
		var label string
		if keepRoot != "" {
			dst = filepath.Join(keepRoot, slugName, verBase, filepath.FromSlash(slashRel))
			label = dst
		} else {
			dst = filepath.Join(siteDir, mirrorKeepDir, stamp, filepath.FromSlash(slashRel))
			label = filepath.ToSlash(filepath.Join(mirrorKeepDir, stamp, slashRel))
		}
		if err := safefs.CheckNoSymlinksAlong(filepath.Dir(dst)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := safefs.WriteAtomicPath(dst, data, 0o600); err != nil {
			return err
		}
		// If the owner edited a hard-linked blob in place, unlink the modified blob
		// from .blobs/ so the next sync re-fetches the authentic bytes.
		if matchedEntry != nil {
			blobP := m.blobPath(matchedEntry.Blob)
			if pfi, err1 := os.Lstat(p); err1 == nil {
				if bfi, err2 := os.Lstat(blobP); err2 == nil && os.SameFile(pfi, bfi) {
					chmodQuiet(blobP, 0o600)
					if rmErr := os.Remove(blobP); rmErr != nil && !os.IsNotExist(rmErr) {
						_ = rmErr
					}
				}
			}
		}
		kept = append(kept, label)
		return nil
	})
	return kept, walkErr
}

func (m *ArtifactMirror) cleanupStaleStaging() {
	sites, err := os.ReadDir(m.root)
	if err != nil {
		return
	}
	for _, s := range sites {
		if !s.IsDir() || strings.HasPrefix(s.Name(), ".") {
			continue
		}
		sDir := filepath.Join(m.root, s.Name())
		entries, err := os.ReadDir(sDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".v") && strings.Contains(e.Name(), ".tmp") {
				removeSealedQuiet(filepath.Join(sDir, e.Name()))
			}
		}
	}
}

func (m *ArtifactMirror) gcUnreferencedBlobs() int {
	blobsDir := filepath.Join(m.root, mirrorBlobsDir)
	buckets, err := os.ReadDir(blobsDir)
	if err != nil {
		return 0
	}
	pruned := 0
	for _, b := range buckets {
		if !b.IsDir() || len(b.Name()) != 2 {
			continue
		}
		bDir := filepath.Join(blobsDir, b.Name())
		entries, err := os.ReadDir(bDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if isTempName(e.Name()) {
				continue
			}
			full := filepath.Join(bDir, e.Name())
			fi, err := os.Lstat(full)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if extractNlink(fi) <= 1 {
				chmodQuiet(full, 0o600)
				if err := os.Remove(full); err == nil {
					pruned++
				}
			}
		}
	}
	return pruned
}

func parseMirrorVersionDir(name string) (uint32, bool) {
	if !strings.HasPrefix(name, "v") || len(name) < 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(name[1:], 10, 32)
	if err != nil || n == 0 {
		return 0, false
	}
	return uint32(n), true
}

func sortedUint32Keys(m map[uint32]*artifacts.VersionManifest) []uint32 {
	out := make([]uint32, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
