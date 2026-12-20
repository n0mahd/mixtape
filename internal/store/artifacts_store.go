package store

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	artifactTrashGraceSecs     uint64 = 30 * 24 * 3600
	artifactDraftTTLSecs       uint64 = 30 * 60
	artifactGCGraceSecs        uint64 = 3600
	maxArtifactStateFileBytes  int64  = 16 << 20
	maxArtifactDrafts          int    = 64
	binaryPrintableRunMinBytes int    = 16
)

// Compile-time check that *FSArtifactStore satisfies artifacts.ArtifactStore.
var _ artifacts.ArtifactStore = (*FSArtifactStore)(nil)

type artifactDraft struct {
	id          string
	slug        artifacts.SiteSlug
	title       string
	description string
	files       map[artifacts.FilePath]artifacts.FileEntry
	config      artifacts.SiteConfig
	message     string
	target      artifacts.Target
	warnings    []string
	by          artifacts.Publisher
	createdAt   uint64
}

type persistedDomains struct {
	Domains []artifacts.Domain `json:"domains"`
}

type persistedShares struct {
	Shares []artifacts.ShareLink `json:"shares"`
}

type persistedComments struct {
	Comments []artifacts.Comment `json:"comments"`
}

// FSArtifactStore is the filesystem adapter for artifacts.ArtifactStore.
//
// Layout under stateDir/artifacts:
//   - generation         (0600, decimal mutation counter)
//   - grant.key          (0600, 32 random bytes for share-link cookies)
//   - domains.json       (0600, JSON array of custom domains)
//   - blobs/<2hex>/<64>  (0444, content-addressed SHA-256 blobs)
//   - sites/<slug>/
//     artifact.json    (0600, Artifact metadata; legacy meta.json read fallback)
//     shares.json      (0600, JSON array of ShareLinks)
//     comments.json    (0600, JSON array of Comments)
//     v/<n>.json       (0400, immutable VersionManifest via O_CREATE|O_EXCL)
//   - trash/<slug>@<ts>/ (Rust-deleted artifacts kept for 30 days)
type FSArtifactStore struct {
	root       string
	quotaBytes uint64
	grantKey   [32]byte
	nowFn      func() uint64

	mu         sync.Mutex
	generation uint64
	usageBytes uint64
	drafts     map[string]artifactDraft
}

// OpenFSArtifactStore opens or initializes an FSArtifactStore under stateDir/artifacts.
// When quotaBytes == 0, artifacts.DefaultQuotaBytes (5 GiB) is used.
func OpenFSArtifactStore(stateDir string, quotaBytes uint64) (*FSArtifactStore, error) {
	if quotaBytes == 0 {
		quotaBytes = artifacts.DefaultQuotaBytes
	}
	root := filepath.Join(stateDir, "artifacts")
	for _, dir := range []string{
		root,
		filepath.Join(root, "blobs"),
		filepath.Join(root, "sites"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, storeIOErr(err)
		}
	}
	if ok, err := checkNoSymlinksUnder(stateDir, root, false); err != nil || !ok {
		return nil, artifacts.StoreError{Kind: artifacts.StoreErrIO, Message: "artifact store root contains a symlink"}
	}

	grantKey, err := loadOrCreateGrantKey(filepath.Join(root, "grant.key"))
	if err != nil {
		return nil, storeIOErr(err)
	}

	s := &FSArtifactStore{
		root:       root,
		quotaBytes: quotaBytes,
		grantKey:   grantKey,
		generation: loadGeneration(filepath.Join(root, "generation")),
		nowFn: func() uint64 {
			if sec := time.Now().Unix(); sec > 0 {
				return uint64(sec)
			}
			return 0
		},
		drafts: make(map[string]artifactDraft),
	}
	s.usageBytes = s.computeBlobUsage()
	return s, nil
}

func loadGeneration(path string) uint64 {
	data, err := safefs.ReadBoundedRegular(path, 64)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *FSArtifactStore) generationPath() string {
	return filepath.Join(s.root, "generation")
}

func (s *FSArtifactStore) bumpGenerationLocked() {
	s.generation++
	if err := safefs.WriteAtomicPath(s.generationPath(), []byte(strconv.FormatUint(s.generation, 10)), 0o600); err != nil {
		// Best-effort counter persistence (matches Rust FsArtifactStore::bump).
		return
	}
}

// ParseArtifactConfig parses mixtape/artifacts.toml bytes into artifacts.Settings.
func ParseArtifactConfig(text string) (artifacts.Settings, error) {
	var settings artifacts.Settings
	if strings.TrimSpace(text) == "" {
		return settings, nil
	}
	tbl, err := parseTOML(text)
	if err != nil {
		return settings, err
	}
	if v, ok := tbl.get("enabled"); ok {
		if enabled, ok := v.asBool(); ok {
			settings.Enabled = enabled
		}
	}
	return settings, nil
}

// ArtifactConfigTOML renders artifacts.Settings as mixtape/artifacts.toml text.
func ArtifactConfigTOML(settings artifacts.Settings) string {
	if settings.Enabled {
		return "enabled = true\n"
	}
	return "enabled = false\n"
}

func loadOrCreateGrantKey(path string) ([32]byte, error) {
	var key [32]byte
	if data, err := safefs.ReadBoundedRegular(path, 64); err == nil && len(data) == 32 {
		copy(key[:], data)
		return key, nil
	} else if err != nil && !os.IsNotExist(err) {
		return key, err
	}
	if _, err := rand.Read(key[:]); err != nil {
		return key, err
	}
	if err := safefs.WriteAtomicPath(path, key[:], 0o600); err != nil {
		return key, err
	}
	return key, nil
}

func (s *FSArtifactStore) now() uint64 {
	return s.nowFn()
}

func (s *FSArtifactStore) blobPath(id artifacts.BlobID) string {
	h := id.Hex()
	return filepath.Join(s.root, "blobs", h[:2], h)
}

func (s *FSArtifactStore) siteDir(slug artifacts.SiteSlug) string {
	return filepath.Join(s.root, "sites", slug.String())
}

func (s *FSArtifactStore) metaPath(slug artifacts.SiteSlug) string {
	return filepath.Join(s.siteDir(slug), "artifact.json")
}

func (s *FSArtifactStore) legacyMetaPath(slug artifacts.SiteSlug) string {
	return filepath.Join(s.siteDir(slug), "meta.json")
}

func (s *FSArtifactStore) sharesPath(slug artifacts.SiteSlug) string {
	return filepath.Join(s.siteDir(slug), "shares.json")
}

func (s *FSArtifactStore) commentsPath(slug artifacts.SiteSlug) string {
	return filepath.Join(s.siteDir(slug), "comments.json")
}

func (s *FSArtifactStore) manifestPath(slug artifacts.SiteSlug, v artifacts.VersionNo) string {
	return filepath.Join(s.siteDir(slug), "v", v.String()+".json")
}

func (s *FSArtifactStore) domainsPath() string {
	return filepath.Join(s.root, "domains.json")
}

func (s *FSArtifactStore) computeBlobUsage() uint64 {
	blobsDir := filepath.Join(s.root, "blobs")
	var total uint64
	buckets, err := os.ReadDir(blobsDir)
	if err != nil {
		return 0
	}
	for _, b := range buckets {
		if !b.IsDir() || len(b.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(blobsDir, b.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if isTempName(e.Name()) {
				continue
			}
			fi, err := os.Lstat(filepath.Join(blobsDir, b.Name(), e.Name()))
			if err == nil && fi != nil && fi.Mode().IsRegular() && fi.Size() >= 0 {
				total += uint64(fi.Size()) // #nosec G115 -- non-negative checked above
			}
		}
	}
	return total
}

// Generation returns the monotonic mutation counter.
func (s *FSArtifactStore) Generation() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation
}

// GrantKey returns the 32-byte key used to authenticate share-link cookies.
func (s *FSArtifactStore) GrantKey() [32]byte {
	return s.grantKey
}

// UsageBytes returns total bytes currently stored in blobs/.
func (s *FSArtifactStore) UsageBytes() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usageBytes
}

// QuotaBytes returns the configured byte quota.
func (s *FSArtifactStore) QuotaBytes() uint64 {
	return s.quotaBytes
}

// List lists all artifacts (active when deleted == false, or Recently deleted when deleted == true).
func (s *FSArtifactStore) List(deleted bool) ([]artifacts.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(deleted)
}

func (s *FSArtifactStore) listLocked(deleted bool) ([]artifacts.Artifact, error) {
	sitesDir := filepath.Join(s.root, "sites")
	entries, err := os.ReadDir(sitesDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, storeIOErr(err)
	}
	var out []artifacts.Artifact
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		slug, err := artifacts.NewSiteSlug(e.Name())
		if err != nil {
			continue
		}
		a, err := s.readMetaLocked(slug)
		if err != nil || a == nil {
			continue
		}
		isDel := a.DeletedAt != nil
		if isDel == deleted {
			out = append(out, *a)
		}
	}
	if deleted {
		for _, te := range s.trashEntriesLocked() {
			if a, err := readArtifactMetaFile(filepath.Join(s.root, "trash", te.dir, "artifact.json")); err == nil && a != nil {
				out = append(out, *a)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

type trashEntry struct {
	dir  string
	slug artifacts.SiteSlug
	at   uint64
}

func (s *FSArtifactStore) trashEntriesLocked() []trashEntry {
	entries, err := os.ReadDir(filepath.Join(s.root, "trash"))
	if err != nil {
		return nil
	}
	var out []trashEntry
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		slugStr, tsStr, ok := strings.Cut(e.Name(), "@")
		if !ok {
			continue
		}
		slug, err := artifacts.NewSiteSlug(slugStr)
		if err != nil {
			continue
		}
		ts, err := strconv.ParseUint(tsStr, 10, 64)
		if err != nil {
			continue
		}
		out = append(out, trashEntry{dir: e.Name(), slug: slug, at: ts})
	}
	return out
}

func readArtifactMetaFile(path string) (*artifacts.Artifact, error) {
	data, err := safefs.ReadBoundedRegular(path, maxArtifactStateFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // ArtifactStore port contract: (nil, nil) means missing
		}
		return nil, storeIOErr(err)
	}
	var a artifacts.Artifact
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, storeIOErr(err)
	}
	return &a, nil
}

// Get returns the Artifact metadata for slug, or (nil, nil) if not found.
func (s *FSArtifactStore) Get(slug artifacts.SiteSlug) (*artifacts.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readMetaLocked(slug)
}

func (s *FSArtifactStore) readMetaLocked(slug artifacts.SiteSlug) (*artifacts.Artifact, error) {
	a, err := readArtifactMetaFile(s.metaPath(slug))
	if err != nil || a != nil {
		return a, err
	}
	return readArtifactMetaFile(s.legacyMetaPath(slug))
}

func (s *FSArtifactStore) writeMetaLocked(a artifacts.Artifact) error {
	dir := s.siteDir(a.Slug)
	if err := os.MkdirAll(filepath.Join(dir, "v"), 0o700); err != nil {
		return storeIOErr(err)
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return storeIOErr(err)
	}
	data = append(data, '\n')
	if err := safefs.WriteAtomicPath(s.metaPath(a.Slug), data, 0o600); err != nil {
		return storeIOErr(err)
	}
	if rmErr := os.Remove(s.legacyMetaPath(a.Slug)); rmErr != nil && !os.IsNotExist(rmErr) {
		return storeIOErr(rmErr)
	}
	return nil
}

// Manifest reads the immutable VersionManifest for slug at version v, or (nil, nil) if missing.
func (s *FSArtifactStore) Manifest(slug artifacts.SiteSlug, v artifacts.VersionNo) (*artifacts.VersionManifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readManifestLocked(slug, v)
}

func (s *FSArtifactStore) readManifestLocked(slug artifacts.SiteSlug, v artifacts.VersionNo) (*artifacts.VersionManifest, error) {
	data, err := safefs.ReadBoundedRegular(s.manifestPath(slug, v), maxArtifactStateFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // ArtifactStore port contract: (nil, nil) means missing
		}
		return nil, storeIOErr(err)
	}
	var m artifacts.VersionManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, storeIOErr(err)
	}
	return &m, nil
}

// OpenBlob opens a stored content-addressed blob for reading, refusing symlinks.
func (s *FSArtifactStore) OpenBlob(id artifacts.BlobID) (io.ReadCloser, error) {
	p := s.blobPath(id)
	ok, err := checkNoSymlinksUnder(s.root, p, false)
	if err != nil {
		return nil, artifacts.StoreError{Kind: artifacts.StoreErrIO, Message: "blob path contains a symlink"}
	}
	if !ok {
		return nil, artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	fi, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
		}
		return nil, storeIOErr(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, artifacts.StoreError{Kind: artifacts.StoreErrIO, Message: "blob is not a regular file"}
	}
	f, err := os.Open(p) // #nosec G304 -- validated content-addressed blob path
	if err != nil {
		return nil, storeIOErr(err)
	}
	return f, nil
}

// Missing returns the subset of blobs not currently stored on disk.
func (s *FSArtifactStore) Missing(blobs []artifacts.BlobID) []artifacts.BlobID {
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []artifacts.BlobID
	seen := make(map[artifacts.BlobID]struct{}, len(blobs))
	for _, id := range blobs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if !s.hasBlobLocked(id) {
			missing = append(missing, id)
		}
	}
	return missing
}

func (s *FSArtifactStore) hasBlobLocked(id artifacts.BlobID) bool {
	fi, err := os.Lstat(s.blobPath(id))
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

// PutBlob streams, hashes, quota-checks, and atomically stores one blob at mode 0444.
func (s *FSArtifactStore) PutBlob(_ artifacts.Publisher, expected *artifacts.BlobID, maxBytes uint64, data io.Reader) (artifacts.BlobID, error) {
	var zero artifacts.BlobID
	limit := maxBytes
	if limit == 0 || limit > artifacts.MaxFileBytes {
		limit = artifacts.MaxFileBytes
	}
	buf, err := io.ReadAll(io.LimitReader(data, int64(limit)+1))
	if err != nil {
		return zero, storeIOErr(err)
	}
	if uint64(len(buf)) > limit {
		return zero, artifacts.StoreError{
			Kind:    artifacts.StoreErrInvalid,
			Message: fmt.Sprintf("File is larger than the %d-byte limit.", limit),
		}
	}
	digest := sha256.Sum256(buf)
	id := artifacts.BlobID(digest)
	if expected != nil && *expected != id {
		return zero, artifacts.StoreError{
			Kind:    artifacts.StoreErrInvalid,
			Message: "Uploaded blob digest does not match expected SHA-256.",
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasBlobLocked(id) {
		return id, nil
	}
	need := uint64(len(buf))
	if s.usageBytes+need > s.quotaBytes {
		return zero, artifacts.StoreError{
			Kind:   artifacts.StoreErrQuota,
			Needed: (s.usageBytes + need) - s.quotaBytes,
			Quota:  s.quotaBytes,
		}
	}
	dst := s.blobPath(id)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return zero, storeIOErr(err)
	}
	if err := safefs.WriteAtomicPath(dst, buf, 0o444); err != nil {
		return zero, storeIOErr(err)
	}
	s.usageBytes += need
	return id, nil
}

// Start begins step 1 of the three-step publish protocol: validates slug, files,
// config, policy, and quota, and returns a draft token plus missing blobs.
func (s *FSArtifactStore) Start(by artifacts.Publisher, req artifacts.PublishStart) (artifacts.PublishStarted, error) {
	slug, err := artifacts.NewSiteSlug(req.Slug)
	if err != nil {
		return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: err.Error()}
	}
	if len(req.Files) == 0 {
		return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "An artifact must contain at least one file."}
	}
	if len(req.Files) > artifacts.MaxFilesPerVersion {
		return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("Too many files (%d > %d).", len(req.Files), artifacts.MaxFilesPerVersion)}
	}

	var cfg artifacts.SiteConfig
	var warnings []string
	if req.Config != nil && strings.TrimSpace(*req.Config) != "" {
		parsed, w, cfgErr := artifacts.ParseSiteConfigJSONC(*req.Config)
		if cfgErr != nil {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: cfgErr.Error()}
		}
		cfg = parsed
		warnings = append(warnings, w...)
	} else {
		cfg = artifacts.DefaultSiteConfig()
	}

	files := make(map[artifacts.FilePath]artifacts.FileEntry, len(req.Files))
	lowerSeen := make(map[string]artifacts.FilePath, len(req.Files))
	var totalBytes uint64
	var blobOrder []artifacts.BlobID
	for _, wf := range req.Files {
		fp, fpErr := artifacts.NewFilePath(wf.Path)
		if fpErr != nil {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fpErr.Error()}
		}
		if slices.Contains(artifacts.ConfigFiles, fp.String()) {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("%s is a config file and cannot be published as a site file.", fp)}
		}
		if wf.Size > artifacts.MaxFileBytes {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("%s exceeds the %d-byte per-file limit.", fp, artifacts.MaxFileBytes)}
		}
		lower := strings.ToLower(fp.String())
		if _, dup := lowerSeen[lower]; dup {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("Duplicate file path %s (case-insensitive).", fp)}
		}
		lowerSeen[lower] = fp
		totalBytes += wf.Size
		if totalBytes > artifacts.MaxVersionBytes {
			return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("Version exceeds the %d-byte limit.", artifacts.MaxVersionBytes)}
		}
		files[fp] = artifacts.FileEntry{
			Path: fp,
			Blob: wf.SHA256,
			Size: wf.Size,
			MIME: artifacts.MIMEForPath(fp.String()),
		}
		blobOrder = append(blobOrder, wf.SHA256)
	}

	title := slug.String()
	if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
		title = truncateRunes(strings.TrimSpace(*req.Title), artifacts.MaxTitleChars)
	}
	var desc string
	if req.Description != nil {
		desc = truncateRunes(strings.TrimSpace(*req.Description), artifacts.MaxDescriptionChars)
	}
	var message string
	if req.Message != nil {
		message = truncateRunes(strings.TrimSpace(*req.Message), artifacts.MaxMessageChars)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneDraftsLocked()
	if len(s.drafts) >= maxArtifactDrafts {
		return artifacts.PublishStarted{}, artifacts.StoreError{Kind: artifacts.StoreErrConflict, Message: "Too many in-flight artifact drafts."}
	}

	existing, err := s.readMetaLocked(slug)
	if err != nil {
		return artifacts.PublishStarted{}, err
	}
	liveShares := s.countLiveSharesLocked(slug)
	eff, err := artifacts.May(by, artifacts.ActionPublish{Target: req.Target}, existing, liveShares)
	if err != nil {
		return artifacts.PublishStarted{}, mapRefusal(err)
	}
	effectiveTarget := req.Target.Effective()
	if ep, ok := eff.(artifacts.EffectivePublish); ok {
		effectiveTarget = ep.Target
	}

	var missing []artifacts.BlobID
	var missingBytes uint64
	seenMissing := make(map[artifacts.BlobID]struct{})
	for _, entry := range files {
		if !s.hasBlobLocked(entry.Blob) {
			if _, dup := seenMissing[entry.Blob]; !dup {
				seenMissing[entry.Blob] = struct{}{}
				missing = append(missing, entry.Blob)
				missingBytes += entry.Size
			}
		}
	}
	if s.usageBytes+missingBytes > s.quotaBytes {
		return artifacts.PublishStarted{}, artifacts.StoreError{
			Kind:   artifacts.StoreErrQuota,
			Needed: (s.usageBytes + missingBytes) - s.quotaBytes,
			Quota:  s.quotaBytes,
		}
	}
	// Preserve deterministic order of missing blobs.
	sort.Slice(missing, func(i, j int) bool {
		return missing[i].Hex() < missing[j].Hex()
	})
	_ = blobOrder

	draftID, err := randomHexID(16)
	if err != nil {
		return artifacts.PublishStarted{}, storeIOErr(err)
	}
	s.drafts[draftID] = artifactDraft{
		id:          draftID,
		slug:        slug,
		title:       title,
		description: desc,
		files:       files,
		config:      cfg,
		message:     message,
		target:      effectiveTarget,
		warnings:    warnings,
		by:          by,
		createdAt:   s.now(),
	}
	return artifacts.PublishStarted{
		Draft:    draftID,
		Missing:  missing,
		Warnings: warnings,
	}, nil
}

// Finish commits step 3 of the publish protocol: verifies every blob exists and
// matches declared size, runs the full text + binary printable-run secret scanner,
// writes the immutable VersionManifest via O_CREATE|O_EXCL at mode 0400, and updates meta.json.
func (s *FSArtifactStore) Finish(by artifacts.Publisher, req artifacts.PublishFinish) (artifacts.Published, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneDraftsLocked()

	draft, ok := s.drafts[req.Draft]
	if !ok {
		return artifacts.Published{}, artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: "Draft not found or expired."}
	}
	if draft.by != by {
		return artifacts.Published{}, artifacts.StoreError{Kind: artifacts.StoreErrConflict, Message: "Draft belongs to a different publisher."}
	}

	existing, err := s.readMetaLocked(draft.slug)
	if err != nil {
		return artifacts.Published{}, err
	}
	liveShares := s.countLiveSharesLocked(draft.slug)
	eff, err := artifacts.May(by, artifacts.ActionPublish{Target: draft.target}, existing, liveShares)
	if err != nil {
		return artifacts.Published{}, mapRefusal(err)
	}
	target := draft.target
	if ep, isPub := eff.(artifacts.EffectivePublish); isPub {
		target = ep.Target
	}

	// Verify all blobs are present, match declared size, and pass secret scanning.
	paths := make([]artifacts.FilePath, 0, len(draft.files))
	for fp := range draft.files {
		paths = append(paths, fp)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i] < paths[j] })

	var totalBytes uint64
	for _, fp := range paths {
		entry := draft.files[fp]
		bpath := s.blobPath(entry.Blob)
		data, err := safefs.ReadBoundedRegular(bpath, int64(artifacts.MaxFileBytes))
		if err != nil {
			return artifacts.Published{}, artifacts.StoreError{
				Kind:    artifacts.StoreErrInvalid,
				Message: fmt.Sprintf("Missing blob %s for %s.", entry.Blob.Hex(), fp),
			}
		}
		if uint64(len(data)) != entry.Size {
			return artifacts.Published{}, artifacts.StoreError{
				Kind:    artifacts.StoreErrInvalid,
				Message: fmt.Sprintf("Blob size mismatch for %s.", fp),
			}
		}
		if line, bad := scanArtifactBytesForSecret(data); bad {
			return artifacts.Published{}, artifacts.StoreError{
				Kind: artifacts.StoreErrSecret,
				Path: fp.String(),
				Line: line,
			}
		}
		totalBytes += entry.Size
	}

	now := s.now()
	var meta artifacts.Artifact
	if existing != nil {
		meta = *existing
		if draft.title != "" && draft.title != draft.slug.String() {
			meta.Title = draft.title
		}
		if draft.description != "" {
			meta.Description = draft.description
		}
	} else {
		meta = artifacts.Artifact{
			Slug:        draft.slug,
			Title:       draft.title,
			Description: draft.description,
			Visibility:  artifacts.VisibilityPrivate,
			CreatedAt:   now,
		}
	}

	nextNum := meta.Latest + 1
	ver, ok := artifacts.NewVersionNo(nextNum)
	if !ok {
		return artifacts.Published{}, artifacts.StoreError{Kind: artifacts.StoreErrConflict, Message: "Version number overflow."}
	}

	manifest := artifacts.VersionManifest{
		Site:       draft.slug,
		Version:    ver,
		Files:      draft.files,
		Config:     draft.config,
		Message:    draft.message,
		By:         by,
		At:         now,
		TotalBytes: totalBytes,
		NewBytes:   totalBytes,
	}
	if err := s.writeImmutableManifestLocked(manifest); err != nil {
		return artifacts.Published{}, err
	}

	meta.Latest = nextNum
	meta.UpdatedAt = now
	if target == artifacts.TargetLive {
		meta.WentLive(ver)
	} else {
		vCopy := ver
		meta.Preview = &vCopy
	}
	if err := s.writeMetaLocked(meta); err != nil {
		return artifacts.Published{}, err
	}
	delete(s.drafts, req.Draft)
	s.bumpGenerationLocked()

	return artifacts.Published{
		Slug:       draft.slug.String(),
		Version:    ver,
		Target:     target,
		TotalBytes: totalBytes,
		NewBytes:   totalBytes,
		Warnings:   draft.warnings,
	}, nil
}

func (s *FSArtifactStore) writeImmutableManifestLocked(m artifacts.VersionManifest) error {
	vDir := filepath.Join(s.siteDir(m.Site), "v")
	if err := os.MkdirAll(vDir, 0o700); err != nil {
		return storeIOErr(err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return storeIOErr(err)
	}
	data = append(data, '\n')
	dst := s.manifestPath(m.Site, m.Version)
	// Immutable O_CREATE|O_EXCL write at mode 0400 so an existing version can never be overwritten.
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400) // #nosec G304 -- validated site/version path
	if err != nil {
		if os.IsExist(err) {
			return artifacts.StoreError{Kind: artifacts.StoreErrConflict, Message: "Version manifest already exists."}
		}
		return storeIOErr(err)
	}
	if _, err := f.Write(data); err != nil {
		closeQuiet(f)
		removeQuiet(dst)
		return storeIOErr(err)
	}
	if err := f.Sync(); err != nil {
		closeQuiet(f)
		removeQuiet(dst)
		return storeIOErr(err)
	}
	if err := f.Close(); err != nil {
		return storeIOErr(err)
	}
	return nil
}

// Promote promotes version v of slug to Live after enforcing artifacts.May.
func (s *FSArtifactStore) Promote(by artifacts.Publisher, slug artifacts.SiteSlug, v artifacts.VersionNo) (artifacts.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return artifacts.Artifact{}, err
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionPromote{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
		return artifacts.Artifact{}, mapRefusal(mayErr)
	}
	if a == nil {
		return artifacts.Artifact{}, artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	m, err := s.readManifestLocked(slug, v)
	if err != nil {
		return artifacts.Artifact{}, err
	}
	if m == nil {
		return artifacts.Artifact{}, artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: fmt.Sprintf("Version %s does not exist.", v)}
	}
	a.WentLive(v)
	a.UpdatedAt = s.now()
	if err := s.writeMetaLocked(*a); err != nil {
		return artifacts.Artifact{}, err
	}
	s.bumpGenerationLocked()
	return *a, nil
}

// SetVisibility updates slug's visibility (owner-only via artifacts.May).
func (s *FSArtifactStore) SetVisibility(by artifacts.Publisher, slug artifacts.SiteSlug, vis artifacts.Visibility) (artifacts.Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return artifacts.Artifact{}, err
	}
	if _, err := artifacts.May(by, artifacts.ActionSetVisibility{}, a, s.countLiveSharesLocked(slug)); err != nil {
		return artifacts.Artifact{}, mapRefusal(err)
	}
	if a == nil {
		return artifacts.Artifact{}, artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	a.Visibility = vis.Effective()
	if a.Visibility == artifacts.VisibilityPublic {
		a.NotePublicLive()
	}
	a.UpdatedAt = s.now()
	if err := s.writeMetaLocked(*a); err != nil {
		return artifacts.Artifact{}, err
	}
	s.bumpGenerationLocked()
	return *a, nil
}

// Shares lists all share links for slug.
func (s *FSArtifactStore) Shares(slug artifacts.SiteSlug) ([]artifacts.ShareLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readSharesLocked(slug)
}

func (s *FSArtifactStore) readSharesLocked(slug artifacts.SiteSlug) ([]artifacts.ShareLink, error) {
	data, err := safefs.ReadBoundedRegular(s.sharesPath(slug), maxArtifactStateFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, storeIOErr(err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var list []artifacts.ShareLink
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, storeIOErr(err)
		}
		return list, nil
	}
	var p persistedShares
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return nil, storeIOErr(err)
	}
	return p.Shares, nil
}

func (s *FSArtifactStore) writeSharesLocked(slug artifacts.SiteSlug, shares []artifacts.ShareLink) error {
	if shares == nil {
		shares = []artifacts.ShareLink{}
	}
	data, err := json.MarshalIndent(shares, "", "  ")
	if err != nil {
		return storeIOErr(err)
	}
	data = append(data, '\n')
	return safefs.WriteAtomicPath(s.sharesPath(slug), data, 0o600)
}

func (s *FSArtifactStore) countLiveSharesLocked(slug artifacts.SiteSlug) int {
	shares, err := s.readSharesLocked(slug)
	if err != nil {
		return 0
	}
	now := s.now()
	n := 0
	for _, sh := range shares {
		if sh.Live(now) {
			n++
		}
	}
	return n
}

// FindShare searches all active artifacts for a share link matching tokenHash using
// constant-time comparison.
func (s *FSArtifactStore) FindShare(tokenHash [32]byte) (*artifacts.ShareMatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.listLocked(false)
	if err != nil {
		return nil, err
	}
	var found *artifacts.ShareMatch
	for _, a := range all {
		shares, err := s.readSharesLocked(a.Slug)
		if err != nil {
			continue
		}
		for _, sh := range shares {
			if subtle.ConstantTimeCompare(sh.TokenHash[:], tokenHash[:]) == 1 && found == nil {
				shCopy := sh
				found = &artifacts.ShareMatch{Slug: a.Slug, Link: shCopy}
			}
		}
	}
	return found, nil
}

// CreateShare attaches a new share link to slug (owner-only via artifacts.May).
func (s *FSArtifactStore) CreateShare(by artifacts.Publisher, slug artifacts.SiteSlug, link artifacts.ShareLink) (artifacts.ShareLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return artifacts.ShareLink{}, err
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionShare{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
		return artifacts.ShareLink{}, mapRefusal(mayErr)
	}
	shares, err := s.readSharesLocked(slug)
	if err != nil {
		return artifacts.ShareLink{}, err
	}
	if link.ID == "" {
		id, err := randomHexID(8)
		if err != nil {
			return artifacts.ShareLink{}, storeIOErr(err)
		}
		link.ID = id
	}
	if link.CreatedAt == 0 {
		link.CreatedAt = s.now()
	}
	shares = append(shares, link)
	if err := s.writeSharesLocked(slug, shares); err != nil {
		return artifacts.ShareLink{}, storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return link, nil
}

// RevokeShare marks share link id on slug as revoked (owner-only via artifacts.May).
func (s *FSArtifactStore) RevokeShare(by artifacts.Publisher, slug artifacts.SiteSlug, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return err
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionUnshare{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
		return mapRefusal(mayErr)
	}
	shares, err := s.readSharesLocked(slug)
	if err != nil {
		return err
	}
	found := false
	for i := range shares {
		if shares[i].ID == id {
			shares[i].Revoked = true
			found = true
		}
	}
	if !found {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: "Share link not found."}
	}
	if err := s.writeSharesLocked(slug, shares); err != nil {
		return storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return nil
}

// Comments lists all comments on slug.
func (s *FSArtifactStore) Comments(slug artifacts.SiteSlug) ([]artifacts.Comment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readCommentsLocked(slug)
}

func (s *FSArtifactStore) readCommentsLocked(slug artifacts.SiteSlug) ([]artifacts.Comment, error) {
	data, err := safefs.ReadBoundedRegular(s.commentsPath(slug), maxArtifactStateFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, storeIOErr(err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var list []artifacts.Comment
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, storeIOErr(err)
		}
		return list, nil
	}
	var p persistedComments
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return nil, storeIOErr(err)
	}
	return p.Comments, nil
}

func (s *FSArtifactStore) writeCommentsLocked(slug artifacts.SiteSlug, comments []artifacts.Comment) error {
	if comments == nil {
		comments = []artifacts.Comment{}
	}
	data, err := json.MarshalIndent(comments, "", "  ")
	if err != nil {
		return storeIOErr(err)
	}
	data = append(data, '\n')
	return safefs.WriteAtomicPath(s.commentsPath(slug), data, 0o600)
}

// AddComment appends a validated comment to slug.
func (s *FSArtifactStore) AddComment(by artifacts.Publisher, slug artifacts.SiteSlug, c artifacts.NewComment) (artifacts.Comment, error) {
	body := strings.TrimSpace(c.Body)
	if body == "" {
		return artifacts.Comment{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Comment body cannot be empty."}
	}
	if utf8.RuneCountInString(body) > artifacts.MaxCommentChars {
		return artifacts.Comment{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("Comment exceeds %d characters.", artifacts.MaxCommentChars)}
	}
	var fpPtr *artifacts.FilePath
	if c.Path != nil && strings.TrimSpace(*c.Path) != "" {
		fp, err := artifacts.NewFilePath(*c.Path)
		if err != nil {
			return artifacts.Comment{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: err.Error()}
		}
		fpPtr = &fp
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionComment{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
		return artifacts.Comment{}, mapRefusal(mayErr)
	}
	comments, err := s.readCommentsLocked(slug)
	if err != nil {
		return artifacts.Comment{}, err
	}
	if len(comments) >= artifacts.MaxCommentsPerArtifact {
		return artifacts.Comment{}, artifacts.StoreError{Kind: artifacts.StoreErrConflict, Message: "Artifact has reached the comment limit."}
	}
	id, err := randomHexID(8)
	if err != nil {
		return artifacts.Comment{}, storeIOErr(err)
	}
	comment := artifacts.Comment{
		ID:      id,
		Version: c.Version,
		Path:    fpPtr,
		Body:    body,
		By:      by,
		At:      s.now(),
		ReplyTo: c.ReplyTo,
	}
	comments = append(comments, comment)
	if err := s.writeCommentsLocked(slug, comments); err != nil {
		return artifacts.Comment{}, storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return comment, nil
}

// ResolveComment marks a comment resolved or unresolved.
func (s *FSArtifactStore) ResolveComment(by artifacts.Publisher, slug artifacts.SiteSlug, id string, resolved bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return err
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionResolveComment{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
		return mapRefusal(mayErr)
	}
	comments, err := s.readCommentsLocked(slug)
	if err != nil {
		return err
	}
	found := false
	for i := range comments {
		if comments[i].ID == id {
			comments[i].Resolved = resolved
			found = true
		}
	}
	if !found {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: "Comment not found."}
	}
	if err := s.writeCommentsLocked(slug, comments); err != nil {
		return storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return nil
}

// Domains returns all configured custom domains.
func (s *FSArtifactStore) Domains() ([]artifacts.Domain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readDomainsLocked()
}

func (s *FSArtifactStore) readDomainsLocked() ([]artifacts.Domain, error) {
	data, err := safefs.ReadBoundedRegular(s.domainsPath(), maxArtifactStateFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, storeIOErr(err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var list []artifacts.Domain
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, storeIOErr(err)
		}
		return list, nil
	}
	var p persistedDomains
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return nil, storeIOErr(err)
	}
	return p.Domains, nil
}

func (s *FSArtifactStore) writeDomainsLocked(domains []artifacts.Domain) error {
	if domains == nil {
		domains = []artifacts.Domain{}
	}
	data, err := json.MarshalIndent(domains, "", "  ")
	if err != nil {
		return storeIOErr(err)
	}
	data = append(data, '\n')
	return safefs.WriteAtomicPath(s.domainsPath(), data, 0o600)
}

// UpsertDomain adds or updates a custom domain (owner-only).
func (s *FSArtifactStore) UpsertDomain(by artifacts.Publisher, d artifacts.Domain) error {
	if by.IsAgent() {
		ref := artifacts.Refusal{Kind: artifacts.RefusalAgentMayNot, Blocked: "manage custom domains"}
		return artifacts.StoreError{Kind: artifacts.StoreErrRefused, Refusal: &ref}
	}
	if err := d.Check(); err != nil {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	domains, err := s.readDomainsLocked()
	if err != nil {
		return err
	}
	nameStr := d.Name.Display()
	updated := false
	for i := range domains {
		if domains[i].Name.Display() == nameStr {
			domains[i] = d
			updated = true
			break
		}
	}
	if !updated {
		domains = append(domains, d)
	}
	if err := s.writeDomainsLocked(domains); err != nil {
		return storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return nil
}

// RemoveDomain removes a custom domain by name (owner-only).
func (s *FSArtifactStore) RemoveDomain(by artifacts.Publisher, name string) error {
	if by.IsAgent() {
		ref := artifacts.Refusal{Kind: artifacts.RefusalAgentMayNot, Blocked: "manage custom domains"}
		return artifacts.StoreError{Kind: artifacts.StoreErrRefused, Refusal: &ref}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	domains, err := s.readDomainsLocked()
	if err != nil {
		return err
	}
	var kept []artifacts.Domain
	found := false
	for _, d := range domains {
		if d.Name.Display() == name {
			found = true
			continue
		}
		kept = append(kept, d)
	}
	if !found {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: "Domain not found."}
	}
	if err := s.writeDomainsLocked(kept); err != nil {
		return storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return nil
}

// AttachDomain updates a custom domain's target (owner-only).
func (s *FSArtifactStore) AttachDomain(by artifacts.Publisher, name string, target artifacts.DomainTarget) error {
	if by.IsAgent() {
		ref := artifacts.Refusal{Kind: artifacts.RefusalAgentMayNot, Blocked: "manage custom domains"}
		return artifacts.StoreError{Kind: artifacts.StoreErrRefused, Refusal: &ref}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	domains, err := s.readDomainsLocked()
	if err != nil {
		return err
	}
	found := false
	for i := range domains {
		if domains[i].Name.Display() == name {
			domains[i].Target = target
			if err := domains[i].Check(); err != nil {
				return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: err.Error()}
			}
			found = true
			break
		}
	}
	if !found {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound, Message: "Domain not found."}
	}
	if err := s.writeDomainsLocked(domains); err != nil {
		return storeIOErr(err)
	}
	s.bumpGenerationLocked()
	return nil
}

// Delete soft-deletes slug into Recently deleted (owner-only via artifacts.May).
func (s *FSArtifactStore) Delete(by artifacts.Publisher, slug artifacts.SiteSlug) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return err
	}
	if _, err := artifacts.May(by, artifacts.ActionDelete{}, a, s.countLiveSharesLocked(slug)); err != nil {
		return mapRefusal(err)
	}
	if a == nil {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	now := s.now()
	a.DeletedAt = &now
	a.UpdatedAt = now
	if err := s.writeMetaLocked(*a); err != nil {
		return err
	}
	s.bumpGenerationLocked()
	return nil
}

// Restore restores a soft-deleted artifact from Recently deleted (owner-only via artifacts.May).
func (s *FSArtifactStore) Restore(by artifacts.Publisher, slug artifacts.SiteSlug) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.readMetaLocked(slug)
	if err != nil {
		return err
	}
	if a != nil {
		if _, mayErr := artifacts.May(by, artifacts.ActionRestore{}, a, s.countLiveSharesLocked(slug)); mayErr != nil {
			return mapRefusal(mayErr)
		}
		a.DeletedAt = nil
		a.UpdatedAt = s.now()
		if wErr := s.writeMetaLocked(*a); wErr != nil {
			return wErr
		}
		s.bumpGenerationLocked()
		return nil
	}
	// Check Rust-style trash/<slug>@<unix> directory.
	var newest *trashEntry
	for _, te := range s.trashEntriesLocked() {
		if te.slug != slug {
			continue
		}
		if newest == nil || te.at > newest.at {
			cp := te
			newest = &cp
		}
	}
	var trashed *artifacts.Artifact
	if newest != nil {
		trashed, err = readArtifactMetaFile(filepath.Join(s.root, "trash", newest.dir, "artifact.json"))
		if err != nil {
			return err
		}
	}
	if _, err := artifacts.May(by, artifacts.ActionRestore{}, trashed, 0); err != nil {
		return mapRefusal(err)
	}
	if newest == nil || trashed == nil {
		return artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	trashed.DeletedAt = nil
	trashed.UpdatedAt = s.now()
	srcDir := filepath.Join(s.root, "trash", newest.dir)
	if err := os.Rename(srcDir, s.siteDir(slug)); err != nil {
		return storeIOErr(err)
	}
	if err := s.writeMetaLocked(*trashed); err != nil {
		return err
	}
	s.bumpGenerationLocked()
	return nil
}

// PurgeExpired permanently deletes soft-deleted artifacts older than 30 days.
func (s *FSArtifactStore) PurgeExpired(now uint64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	purged := 0
	// 1. In-place soft-deleted artifacts under sites/<slug>.
	sitesDir := filepath.Join(s.root, "sites")
	if entries, err := os.ReadDir(sitesDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			slug, sErr := artifacts.NewSiteSlug(e.Name())
			if sErr != nil {
				continue
			}
			a, rErr := s.readMetaLocked(slug)
			if rErr != nil || a == nil || a.DeletedAt == nil {
				continue
			}
			if now >= *a.DeletedAt && now-*a.DeletedAt >= artifactTrashGraceSecs {
				if err := safefs.RemoveSealedAll(s.siteDir(a.Slug)); err != nil && !os.IsNotExist(err) {
					return purged, storeIOErr(err)
				}
				purged++
			}
		}
	}
	// 2. Rust-style trash/<slug>@<unix> entries.
	for _, te := range s.trashEntriesLocked() {
		if now >= te.at && now-te.at >= artifactTrashGraceSecs {
			if err := safefs.RemoveSealedAll(filepath.Join(s.root, "trash", te.dir)); err != nil && !os.IsNotExist(err) {
				return purged, storeIOErr(err)
			}
			purged++
		}
	}
	if purged > 0 {
		s.bumpGenerationLocked()
	}
	return purged, nil
}

// GC removes unreferenced blobs older than the 1-hour grace window (protecting in-flight uploads).
func (s *FSArtifactStore) GC() (artifacts.GCReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gcWithGraceLocked(artifactGCGraceSecs)
}

// GCNow removes all unreferenced blobs regardless of grace window (useful in tests/maintenance).
func (s *FSArtifactStore) GCNow() (artifacts.GCReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gcWithGraceLocked(0)
}

func (s *FSArtifactStore) gcWithGraceLocked(graceSecs uint64) (artifacts.GCReport, error) {
	referenced := make(map[artifacts.BlobID]struct{})
	for _, d := range s.drafts {
		for _, entry := range d.files {
			referenced[entry.Blob] = struct{}{}
		}
	}
	collectVersionDir := func(vDir string) {
		entries, err := os.ReadDir(vDir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			data, err := safefs.ReadBoundedRegular(filepath.Join(vDir, e.Name()), maxArtifactStateFileBytes)
			if err != nil {
				continue
			}
			var m artifacts.VersionManifest
			if err := json.Unmarshal(data, &m); err != nil {
				continue
			}
			for _, f := range m.Files {
				referenced[f.Blob] = struct{}{}
			}
		}
	}
	for _, deleted := range []bool{false, true} {
		list, err := s.listLocked(deleted)
		if err != nil {
			continue
		}
		for _, a := range list {
			collectVersionDir(filepath.Join(s.siteDir(a.Slug), "v"))
		}
	}
	for _, te := range s.trashEntriesLocked() {
		collectVersionDir(filepath.Join(s.root, "trash", te.dir, "v"))
	}

	now := s.now()
	blobsDir := filepath.Join(s.root, "blobs")
	var report artifacts.GCReport
	buckets, err := os.ReadDir(blobsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return report, nil
		}
		return report, storeIOErr(err)
	}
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
			id, err := artifacts.ParseBlobID(e.Name())
			if err != nil {
				continue
			}
			if _, used := referenced[id]; used {
				continue
			}
			full := filepath.Join(bDir, e.Name())
			fi, err := os.Lstat(full)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			mtimeUnix := fi.ModTime().Unix()
			var mtime uint64
			if mtimeUnix > 0 {
				mtime = uint64(mtimeUnix)
			}
			if graceSecs > 0 && now >= mtime && now-mtime < graceSecs {
				continue
			}
			sizeInt := fi.Size()
			if sizeInt < 0 {
				continue
			}
			size := uint64(sizeInt)
			if err := os.Chmod(full, 0o600); err != nil && !os.IsNotExist(err) {
				continue
			}
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
				continue
			}
			report.Blobs++
			report.Bytes += size
			if s.usageBytes >= size {
				s.usageBytes -= size
			} else {
				s.usageBytes = 0
			}
		}
	}
	return report, nil
}

func (s *FSArtifactStore) pruneDraftsLocked() {
	now := s.now()
	for id, d := range s.drafts {
		if now >= d.createdAt && now-d.createdAt >= artifactDraftTTLSecs {
			delete(s.drafts, id)
		}
	}
}

// scanArtifactBytesForSecret scans both valid UTF-8 text and printable ASCII runs
// inside binary payloads so secrets embedded in images/binaries cannot bypass the gate.
func scanArtifactBytesForSecret(data []byte) (line int, found bool) {
	if utf8.Valid(data) {
		if ln, ok := secret.FirstLine(string(data)); ok {
			return ln, true
		}
		return 0, false
	}
	// Binary payload: extract printable ASCII runs of length >= 16 and scan them.
	var runs []string
	start := -1
	for i, b := range data {
		isPrintable := (b >= 0x20 && b <= 0x7e) || b == '\t'
		if isPrintable {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			if i-start >= binaryPrintableRunMinBytes {
				runs = append(runs, string(data[start:i]))
			}
			start = -1
		}
	}
	if start >= 0 && len(data)-start >= binaryPrintableRunMinBytes {
		runs = append(runs, string(data[start:]))
	}
	if len(runs) == 0 {
		return 0, false
	}
	if ln, ok := secret.FirstLine(strings.Join(runs, "\n")); ok {
		return ln, true
	}
	return 0, false
}

func mapRefusal(err error) error {
	var ref artifacts.Refusal
	if errors.As(err, &ref) {
		return artifacts.StoreError{Kind: artifacts.StoreErrRefused, Refusal: &ref}
	}
	return artifacts.StoreError{Kind: artifacts.StoreErrRefused, Message: err.Error()}
}

func storeIOErr(err error) error {
	return artifacts.StoreError{Kind: artifacts.StoreErrIO, Message: err.Error()}
}

func randomHexID(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// ExtractedZip holds the validated files and optional config extracted from an artifact ZIP.
type ExtractedZip struct {
	Files  map[artifacts.FilePath][]byte
	Config *string
}

const maxZipRawEntries = artifacts.MaxFilesPerVersion * 4

// ImportArtifactZip safely unpacks a ZIP archive for Artifacts, refusing:
//   - ZIP64 / encrypted entries / symlinks / non-Stored-or-Deflate methods
//   - Zip bombs (compression ratio > artifacts.MaxZipRatio or total > MaxVersionBytes)
//   - Path traversal, absolute paths, or case-insensitive duplicates
//   - Central-directory vs local-file-header mismatches
func ImportArtifactZip(zipBytes []byte) (ExtractedZip, error) {
	if uint64(len(zipBytes)) > artifacts.MaxVersionBytes {
		return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP archive exceeds size limit."}
	}
	if err := checkZipRawHeaders(zipBytes); err != nil {
		return ExtractedZip{}, err
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Not a valid ZIP archive."}
	}
	if len(zr.File) > maxZipRawEntries {
		return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP contains too many entries."}
	}

	files := make(map[artifacts.FilePath][]byte)
	lowerSeen := make(map[string]struct{})
	var configText *string
	var totalBytes uint64

	for _, f := range zr.File {
		if f.Flags&0x1 != 0 {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Encrypted ZIP entries are not supported."}
		}
		if f.Method != zip.Store && f.Method != zip.Deflate {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Unsupported ZIP compression method."}
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP archive contains a symlink."}
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if f.UncompressedSize64 > artifacts.MaxFileBytes {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("%s exceeds the per-file size limit.", f.Name)}
		}
		if f.CompressedSize64 > 0 && f.UncompressedSize64 > f.CompressedSize64*artifacts.MaxZipRatio {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP compression ratio exceeds safety limit."}
		}

		cleanName := strings.TrimPrefix(f.Name, "./")
		if isIgnoredZipEntry(cleanName) {
			continue
		}
		fp, err := artifacts.NewFilePath(cleanName)
		if err != nil {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: err.Error()}
		}
		lower := strings.ToLower(fp.String())
		if _, dup := lowerSeen[lower]; dup {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("Duplicate file path %s in ZIP.", fp)}
		}
		lowerSeen[lower] = struct{}{}

		rc, err := f.Open()
		if err != nil {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Could not read ZIP entry."}
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, int64(artifacts.MaxFileBytes)+1))
		closeErr := rc.Close()
		if readErr != nil || closeErr != nil {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Corrupt ZIP entry."}
		}
		if uint64(len(data)) > artifacts.MaxFileBytes {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: fmt.Sprintf("%s exceeds the per-file size limit.", fp)}
		}
		if f.CompressedSize64 > 0 && uint64(len(data)) > f.CompressedSize64*artifacts.MaxZipRatio {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP decompression ratio exceeds safety limit."}
		}
		totalBytes += uint64(len(data))
		if totalBytes > artifacts.MaxVersionBytes {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP total uncompressed size exceeds limit."}
		}

		if slices.Contains(artifacts.ConfigFiles, fp.String()) {
			if !utf8.Valid(data) {
				return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Site config file must be valid UTF-8."}
			}
			txt := string(data)
			configText = &txt
			continue
		}
		files[fp] = data
		if len(files) > artifacts.MaxFilesPerVersion {
			return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP contains too many files."}
		}
	}
	if len(files) == 0 {
		return ExtractedZip{}, artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP archive contains no site files."}
	}
	return ExtractedZip{Files: files, Config: configText}, nil
}

func isIgnoredZipEntry(name string) bool {
	return strings.HasPrefix(name, "__MACOSX/") || filepath.Base(name) == ".DS_Store"
}

// checkZipRawHeaders refuses ZIP64 records and validates local-header signature alignment.
func checkZipRawHeaders(data []byte) error {
	// Refuse ZIP64 end-of-central-directory signature (0x06064b50).
	if bytes.Contains(data, []byte{0x50, 0x4b, 0x06, 0x06}) {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP64 archives are not supported."}
	}
	if len(data) < 22 {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Not a valid ZIP archive."}
	}
	// Verify every central directory header points to a valid local file header with matching filename.
	eocd := bytes.LastIndex(data, []byte{0x50, 0x4b, 0x05, 0x06})
	if eocd < 0 || eocd+22 > len(data) {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP end-of-central-directory missing."}
	}
	totalEntries := int(binary.LittleEndian.Uint16(data[eocd+10 : eocd+12]))
	if totalEntries > maxZipRawEntries {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP contains too many entries."}
	}
	cdSize := binary.LittleEndian.Uint32(data[eocd+12 : eocd+16])
	cdOffset := binary.LittleEndian.Uint32(data[eocd+16 : eocd+20])
	if uint64(cdOffset)+uint64(cdSize) > uint64(eocd) {
		return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP central directory out of bounds."}
	}
	pos := int(cdOffset)
	end := int(cdOffset + cdSize)
	entries := 0
	for pos < end {
		entries++
		if entries > maxZipRawEntries {
			return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP contains too many entries."}
		}
		if pos+46 > end || !bytes.Equal(data[pos:pos+4], []byte{0x50, 0x4b, 0x01, 0x02}) {
			return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Corrupt ZIP central directory entry."}
		}
		nameLen := int(binary.LittleEndian.Uint16(data[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(data[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(data[pos+32 : pos+34]))
		localOff := int(binary.LittleEndian.Uint32(data[pos+42 : pos+46]))
		if pos+46+nameLen+extraLen+commentLen > end {
			return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "Truncated ZIP central directory entry."}
		}
		cdName := data[pos+46 : pos+46+nameLen]
		if localOff < 0 || localOff+30 > len(data) || !bytes.Equal(data[localOff:localOff+4], []byte{0x50, 0x4b, 0x03, 0x04}) {
			return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP local header mismatch."}
		}
		lhNameLen := int(binary.LittleEndian.Uint16(data[localOff+26 : localOff+28]))
		if localOff+30+lhNameLen > len(data) || !bytes.Equal(cdName, data[localOff+30:localOff+30+lhNameLen]) {
			return artifacts.StoreError{Kind: artifacts.StoreErrInvalid, Message: "ZIP central directory and local header names differ."}
		}
		pos += 46 + nameLen + extraLen + commentLen
	}
	return nil
}

// ExportArtifactZip writes a deterministic ZIP archive of slug at version v from store s.
func ExportArtifactZip(s *FSArtifactStore, slug artifacts.SiteSlug, v artifacts.VersionNo) ([]byte, error) {
	m, err := s.Manifest(slug, v)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, artifacts.StoreError{Kind: artifacts.StoreErrNotFound}
	}
	paths := make([]artifacts.FilePath, 0, len(m.Files))
	for fp := range m.Files {
		paths = append(paths, fp)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i] < paths[j] })

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, fp := range paths {
		entry := m.Files[fp]
		rc, err := s.OpenBlob(entry.Blob)
		if err != nil {
			closeQuiet(zw)
			return nil, err
		}
		data, readErr := io.ReadAll(rc)
		closeErr := rc.Close()
		if readErr != nil {
			closeQuiet(zw)
			return nil, storeIOErr(readErr)
		}
		if closeErr != nil {
			closeQuiet(zw)
			return nil, storeIOErr(closeErr)
		}
		hdr := &zip.FileHeader{
			Name:   fp.String(),
			Method: zip.Deflate,
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			closeQuiet(zw)
			return nil, storeIOErr(err)
		}
		if _, err := w.Write(data); err != nil {
			closeQuiet(zw)
			return nil, storeIOErr(err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, storeIOErr(err)
	}
	return buf.Bytes(), nil
}
