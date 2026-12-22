package hubapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"golang.org/x/sys/unix"
)

// ClientTargets lists the supported mxtp release binary target triples.
var ClientTargets = []string{
	"linux-x86_64",
	"linux-aarch64",
	"macos-x86_64",
	"macos-aarch64",
}

// SkippedSource records a source repo excluded when building a release manifest.
type SkippedSource struct {
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// AppliedKind distinguishes what a machine reported via `?applied=`.
type AppliedKind int

const (
	// AppliedNotSaid means an older client omitted `?applied=`.
	AppliedNotSaid AppliedKind = iota
	// AppliedNothing means `?applied=none`.
	AppliedNothing
	// AppliedNumber means `?applied=<N>`.
	AppliedNumber
)

// Applied represents the last update number reported by a paired machine.
type Applied struct {
	Kind   AppliedKind
	Number uint64
}

// ParseApplied parses the `?applied=` query parameter.
func ParseApplied(raw string) Applied {
	if raw == "" {
		return Applied{Kind: AppliedNotSaid}
	}
	if raw == "none" {
		return Applied{Kind: AppliedNothing}
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return Applied{Kind: AppliedNotSaid}
	}
	return Applied{Kind: AppliedNumber, Number: n}
}

// ReleaseStore persists immutable signed releases under `<stateDir>/releases/%08d.json`
// (mode 0600, atomic create-new + hard-link so a release number is never overwritten).
// Save accepts ONLY a cryptographically verified *mcrypto.VerifiedRelease.
type ReleaseStore struct {
	dir  string
	wake *webauth.Wake

	mu          sync.Mutex
	cacheValid  bool
	cacheGen    uint64
	dirMtime    time.Time
	dirSize     int64
	numbers     []uint64
	byNumber    map[uint64]*mcrypto.SignedRelease
	latest      *mcrypto.SignedRelease
	latestSet   bool
	latestOwner *mcrypto.SignedRelease
	ownerSet    bool
}

// NewReleaseStore creates a ReleaseStore rooted at `<stateDir>/releases`.
func NewReleaseStore(stateDir string) *ReleaseStore {
	return &ReleaseStore{dir: filepath.Join(stateDir, "releases")}
}

// WithWake attaches a Wake broadcaster notified whenever a release is saved.
func (s *ReleaseStore) WithWake(w *webauth.Wake) *ReleaseStore {
	s.wake = w
	return s
}

func (s *ReleaseStore) path(number uint64) string {
	return filepath.Join(s.dir, fmt.Sprintf("%08d.json", number))
}

func (s *ReleaseStore) syncCacheLocked() bool {
	info, err := os.Stat(s.dir)
	if err != nil {
		s.cacheValid = false
		s.cacheGen++
		s.numbers = nil
		s.byNumber = nil
		s.latest = nil
		s.latestSet = false
		s.latestOwner = nil
		s.ownerSet = false
		return false
	}
	mt := info.ModTime()
	sz := info.Size()
	if s.cacheValid && s.dirMtime.Equal(mt) && s.dirSize == sz {
		return true
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		s.cacheValid = false
		s.cacheGen++
		s.numbers = nil
		s.byNumber = nil
		s.latest = nil
		s.latestSet = false
		s.latestOwner = nil
		s.ownerSet = false
		return false
	}
	nums := make([]uint64, 0, len(entries))
	present := make(map[uint64]struct{}, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		numStr := strings.TrimSuffix(name, ".json")
		if n, perr := strconv.ParseUint(numStr, 10, 64); perr == nil {
			nums = append(nums, n)
			present[n] = struct{}{}
		}
	}
	sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
	nextByNum := make(map[uint64]*mcrypto.SignedRelease, len(nums))
	for n, rel := range s.byNumber {
		if _, ok := present[n]; ok {
			nextByNum[n] = rel
		}
	}
	s.cacheValid = true
	s.cacheGen++
	s.dirMtime = mt
	s.dirSize = sz
	s.numbers = nums
	s.byNumber = nextByNum
	s.latest = nil
	s.latestSet = false
	s.latestOwner = nil
	s.ownerSet = false
	return true
}

func (s *ReleaseStore) invalidateCache() {
	s.mu.Lock()
	s.cacheValid = false
	s.cacheGen++
	s.latest = nil
	s.latestSet = false
	s.latestOwner = nil
	s.ownerSet = false
	s.mu.Unlock()
}

// Numbers returns all release numbers present on disk, sorted ascending.
func (s *ReleaseStore) Numbers() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.syncCacheLocked() {
		return []uint64{}
	}
	out := make([]uint64, len(s.numbers))
	copy(out, s.numbers)
	return out
}

// DecodeManifest decodes the base64url (or standard base64) manifest payload
// inside a SignedRelease.
func DecodeManifest(rel *mcrypto.SignedRelease) (mcrypto.Manifest, bool) {
	if rel == nil || rel.Manifest == "" {
		return mcrypto.Manifest{}, false
	}
	raw, err := mcrypto.DecodeBase64URL(rel.Manifest)
	if err != nil {
		return mcrypto.Manifest{}, false
	}
	var m mcrypto.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return mcrypto.Manifest{}, false
	}
	return m, true
}

// DecodeCatalogManifest decodes rel's manifest into a catalog.Manifest for
// store.ReviewUpdate.
func DecodeCatalogManifest(rel *mcrypto.SignedRelease) (catalog.Manifest, bool) {
	if rel == nil || rel.Manifest == "" {
		return catalog.Manifest{}, false
	}
	raw, err := mcrypto.DecodeBase64URL(rel.Manifest)
	if err != nil {
		return catalog.Manifest{}, false
	}
	var m catalog.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return catalog.Manifest{}, false
	}
	return m, true
}

// Get reads a single SignedRelease by number, serving parsed immutable
// releases from the in-memory cache when the releases directory is unchanged.
func (s *ReleaseStore) Get(number uint64) (*mcrypto.SignedRelease, bool) {
	s.mu.Lock()
	if s.syncCacheLocked() {
		if cached, ok := s.byNumber[number]; ok {
			s.mu.Unlock()
			return cached, true
		}
	}
	valid := s.cacheValid
	gen := s.cacheGen
	s.mu.Unlock()

	data, err := os.ReadFile(s.path(number))
	if err != nil {
		return nil, false
	}
	var rel mcrypto.SignedRelease
	if err := json.Unmarshal(data, &rel); err != nil {
		return nil, false
	}
	res := &rel
	s.mu.Lock()
	if valid && s.cacheValid && s.cacheGen == gen {
		if s.byNumber == nil {
			s.byNumber = map[uint64]*mcrypto.SignedRelease{}
		}
		s.byNumber[number] = res
	}
	s.mu.Unlock()
	return res, true
}

func (s *ReleaseStore) newest(match func(*mcrypto.SignedRelease) bool) *mcrypto.SignedRelease {
	nums := s.Numbers()
	for i := len(nums) - 1; i >= 0; i-- {
		rel, ok := s.Get(nums[i])
		if !ok {
			continue
		}
		if match(rel) {
			return rel
		}
	}
	return nil
}

// Latest returns the newest readable SignedRelease (owner or delegated).
func (s *ReleaseStore) Latest() *mcrypto.SignedRelease {
	s.mu.Lock()
	if s.syncCacheLocked() && s.latestSet {
		res := s.latest
		s.mu.Unlock()
		return res
	}
	valid := s.cacheValid
	gen := s.cacheGen
	s.mu.Unlock()

	res := s.newest(func(_ *mcrypto.SignedRelease) bool { return true })
	s.mu.Lock()
	if valid && s.cacheValid && s.cacheGen == gen {
		s.latest = res
		s.latestSet = true
	}
	s.mu.Unlock()
	return res
}

// LatestOwner returns the newest readable owner-signed release.
func (s *ReleaseStore) LatestOwner() *mcrypto.SignedRelease {
	s.mu.Lock()
	if s.syncCacheLocked() && s.ownerSet {
		res := s.latestOwner
		s.mu.Unlock()
		return res
	}
	valid := s.cacheValid
	gen := s.cacheGen
	s.mu.Unlock()

	res := s.newest(func(r *mcrypto.SignedRelease) bool { return r.Signature != nil })
	s.mu.Lock()
	if valid && s.cacheValid && s.cacheGen == gen {
		s.latestOwner = res
		s.ownerSet = true
	}
	s.mu.Unlock()
	return res
}

// ForMachine selects the update to hand a machine reporting applied: a new or
// behind machine bootstraps from the newest owner-signed update first if a
// delegated update sits on top.
func (s *ReleaseStore) ForMachine(applied Applied) *mcrypto.SignedRelease {
	latest := s.Latest()
	if latest == nil {
		return nil
	}
	if latest.Signature != nil {
		return latest
	}
	owner := s.LatestOwner()
	if owner == nil {
		return latest
	}
	switch applied.Kind {
	case AppliedNotSaid:
		return latest
	case AppliedNothing:
		return owner
	case AppliedNumber:
		if applied.Number < owner.Number {
			return owner
		}
		return latest
	default:
		return latest
	}
}

// Save atomically persists a verified release under its immutable number (mode 0600)
// and wakes subscribed machines.
func (s *ReleaseStore) Save(verified *mcrypto.VerifiedRelease) error {
	if verified == nil {
		return errors.New("cannot save nil verified release")
	}
	signed := verified.Signed()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(signed, "", "  ")
	if err != nil {
		return err
	}
	tmpName := fmt.Sprintf(".%08d.json.%d.%d.tmp", signed.Number, os.Getpid(), time.Now().UnixNano())
	dirRoot, err := os.OpenRoot(s.dir)
	if err != nil {
		return fmt.Errorf("release %d dir: %w", signed.Number, err)
	}
	defer func() { ignoreErr(dirRoot.Close()) }()
	f, err := dirRoot.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("release %d temp file: %w", signed.Number, err)
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		ignoreErr(dirRoot.Remove(tmpName))
		if writeErr != nil {
			return writeErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	tmp := filepath.Join(s.dir, tmpName)
	linkErr := os.Link(tmp, s.path(signed.Number))
	ignoreErr(dirRoot.Remove(tmpName))
	if linkErr != nil {
		return fmt.Errorf("release %d can't be saved: %w", signed.Number, linkErr)
	}
	s.invalidateCache()
	if s.wake != nil {
		s.wake.Release(signed.Number)
	}
	return nil
}

// SourceRepo holds an opened source git repo and its RemoteInfo snapshot.
type SourceRepo struct {
	ID   mcrypto.SourceID
	Repo *git.Repo
	Info git.RemoteInfo
	Err  error
}

// ReadSourceRepos opens Knowledge (and optional PublicSkills) and queries RemoteInfo once each.
func ReadSourceRepos(sources store.Sources, open func(string) (*git.Repo, error)) []SourceRepo {
	type entry struct {
		id   mcrypto.SourceID
		root string
	}
	roots := []entry{{id: mcrypto.SourceID{Kind: "knowledge"}, root: sources.Knowledge}}
	if sources.PublicSkills != "" {
		roots = append(roots, entry{id: mcrypto.SourceID{Kind: "public-skills"}, root: sources.PublicSkills})
	}
	out := make([]SourceRepo, 0, len(roots))
	for _, r := range roots {
		repo, err := open(r.root)
		if err != nil {
			out = append(out, SourceRepo{ID: r.id, Err: err})
			continue
		}
		info, ierr := repo.RemoteInfo()
		out = append(out, SourceRepo{ID: r.id, Repo: repo, Info: info, Err: ierr})
	}
	return out
}

func pinSourceRepo(info git.RemoteInfo, includeUnpushed bool) (*string, string, string, error) {
	var (
		remote *string
		ct     git.CommitTree
	)
	if info.URL != "" {
		u := info.URL
		remote = &u
		if info.Upstream == nil {
			return nil, "", "", errors.New("isn't pushed to its remote yet, so machines can't fetch it")
		}
		if includeUnpushed && info.Ahead != nil && *info.Ahead > 0 {
			if info.Head == nil {
				return nil, "", "", errors.New("has no commits yet")
			}
			ct = *info.Head
		} else {
			ct = *info.Upstream
		}
	} else {
		if info.Head == nil {
			return nil, "", "", errors.New("has no commits yet")
		}
		ct = *info.Head
	}
	return remote, ct.Commit, ct.Tree, nil
}

func sourceLabel(id mcrypto.SourceID) string {
	switch id.Kind {
	case "knowledge":
		return "Knowledge"
	case "public-skills":
		return "Public skills"
	case "project":
		return id.Name
	default:
		return "source"
	}
}

// BuildManifest constructs the next release Manifest from sources (Knowledge,
// optional PublicSkills, and registered project remotes).
func BuildManifest(
	sources store.Sources,
	open func(string) (*git.Repo, error),
	number uint64,
	hub string,
	ownerKeys []mcrypto.OwnerKey,
	now uint64,
) (mcrypto.Manifest, []SkippedSource, error) {
	read := ReadSourceRepos(sources, open)
	return BuildManifestFrom(read, sources, open, number, hub, ownerKeys, now)
}

// BuildManifestFrom builds a Manifest from already-read source repos.
func BuildManifestFrom(
	read []SourceRepo,
	sources store.Sources,
	open func(string) (*git.Repo, error),
	number uint64,
	hub string,
	ownerKeys []mcrypto.OwnerKey,
	now uint64,
) (mcrypto.Manifest, []SkippedSource, error) {
	var (
		pinned  []mcrypto.Source
		skipped []SkippedSource
	)
	for _, sr := range read {
		if sr.Err != nil {
			skipped = append(skipped, SkippedSource{Source: sourceLabel(sr.ID), Reason: sr.Err.Error()})
			continue
		}
		remote, commit, tree, err := pinSourceRepo(sr.Info, sr.ID.Kind == "knowledge")
		if err != nil {
			skipped = append(skipped, SkippedSource{Source: sourceLabel(sr.ID), Reason: err.Error()})
			continue
		}
		var cleanRemote *string
		if remote != nil {
			stripped, ok := catalog.WithoutCredentials(*remote)
			if !ok {
				return mcrypto.Manifest{}, nil, fmt.Errorf(
					"your %s repo's address contains a password or token; remove it from the remote URL, then send again",
					strings.ToLower(sourceLabel(sr.ID)),
				)
			}
			cleanRemote = &stripped
		}
		pinned = append(pinned, mcrypto.Source{
			ID:     sr.ID,
			Remote: cleanRemote,
			Commit: commit,
			Tree:   tree,
		})
	}

	var projects []mcrypto.ProjectRef
	for _, p := range sources.Projects {
		repo, err := open(p.Root)
		if err != nil {
			skipped = append(skipped, SkippedSource{Source: string(p.Name), Reason: err.Error()})
			continue
		}
		remoteURL, err := repo.RemoteURL()
		if err != nil {
			skipped = append(skipped, SkippedSource{Source: string(p.Name), Reason: err.Error()})
			continue
		}
		if remoteURL == "" {
			skipped = append(skipped, SkippedSource{
				Source: string(p.Name),
				Reason: "has no git remote, so machines can't find their checkouts",
			})
			continue
		}
		clean, ok := catalog.WithoutCredentials(remoteURL)
		if !ok {
			skipped = append(skipped, SkippedSource{
				Source: string(p.Name),
				Reason: "its remote address contains a password or token, so it was left out; remove it from the remote URL",
			})
			continue
		}
		projects = append(projects, mcrypto.ProjectRef{
			Name:   string(p.Name),
			Remote: clean,
		})
	}
	sort.Slice(projects, func(i, j int) bool {
		if projects[i].Name != projects[j].Name {
			return projects[i].Name < projects[j].Name
		}
		return projects[i].Remote < projects[j].Remote
	})
	deduped := projects[:0]
	for _, p := range projects {
		if len(deduped) == 0 || deduped[len(deduped)-1].Name != p.Name {
			deduped = append(deduped, p)
		}
	}
	if pinned == nil {
		pinned = []mcrypto.Source{}
	}
	if ownerKeys == nil {
		ownerKeys = []mcrypto.OwnerKey{}
	}
	return mcrypto.Manifest{
		Format:    mcrypto.ReleaseFormat,
		Number:    number,
		Created:   now,
		Hub:       hub,
		Sources:   pinned,
		OwnerKeys: ownerKeys,
		Projects:  deduped,
	}, skipped, nil
}

// DistBuildPath returns the path to `mxtp-<target>` inside distDir if it is a
// regular file with no symlink ancestors or terminal symlink.
func DistBuildPath(distDir, target string) (string, bool) {
	p := filepath.Join(distDir, "mxtp-"+target)
	if err := safefs.CheckNoSymlinksAlong(p); err != nil {
		return "", false
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

func openRegularNoFollow(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	root, err := safefs.OpenRootNoSymlinkAncestors(dir)
	if err != nil {
		return nil, err
	}
	defer func() { ignoreErr(root.Close()) }()
	linfo, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", base)
	}
	f, err := root.OpenFile(base, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		ignoreErr(f.Close())
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("not a regular file: %s", base)
	}
	return f, nil
}

// ClientBuilds returns the SHA-256 digest of every `mxtp-<target>` binary
// present in distDir, hashing every file afresh so signed release manifests
// never rely on an (mtime, size) cache.
func ClientBuilds(distDir string) map[string]mcrypto.ClientBuild {
	out := map[string]mcrypto.ClientBuild{}
	for _, target := range ClientTargets {
		p, ok := DistBuildPath(distDir, target)
		if !ok {
			continue
		}
		sum, err := sha256FileHex(p)
		if err != nil {
			continue
		}
		out[target] = mcrypto.ClientBuild{SHA256: sum}
	}
	return out
}

func sha256FileHex(path string) (string, error) {
	f, err := openRegularNoFollow(path)
	if err != nil {
		return "", err
	}
	defer func() { ignoreErr(f.Close()) }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HasBuilds reports whether `<stateDir>/dist` contains at least one mxtp build.
func HasBuilds(stateDir string) bool {
	distDir := filepath.Join(stateDir, "dist")
	for _, target := range ClientTargets {
		if _, ok := DistBuildPath(distDir, target); ok {
			return true
		}
	}
	return false
}

// SourceIDFromKey converts a URL source key ("knowledge", "public-skills") into mcrypto.SourceID.
func SourceIDFromKey(key string) (mcrypto.SourceID, bool) {
	sid, ok := kernel.ParseSourceIDKey(key)
	if !ok {
		return mcrypto.SourceID{}, false
	}
	switch sid.Kind {
	case kernel.SourceKindKnowledge:
		return mcrypto.SourceID{Kind: "knowledge"}, true
	case kernel.SourceKindPublicSkills:
		return mcrypto.SourceID{Kind: "public-skills"}, true
	case kernel.SourceKindProject:
		return mcrypto.SourceID{}, false
	default:
		return mcrypto.SourceID{}, false
	}
}
