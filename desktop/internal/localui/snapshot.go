//go:build unix

package localui

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// Snapshot holds one consistent, read-only local view of synced Mixtape sources,
// discovered project checkouts, harness state, and local outside items.
type Snapshot struct {
	Fingerprint      uint64
	Config           LocalReaderConfig
	State            LocalState
	LastUpdate       LocalLastUpdate
	Overrides        catalog.Overrides
	Catalog          catalog.StoreCatalog
	Harnesses        []catalog.HarnessView
	Projects         []catalog.ProjectView
	Outside          store.Outside
	ArtifactsOn      bool
	CookiesOn        bool
	BoardOn          bool
	RoutinesT3Backup bool
	Dream            *webviews.DreamView
	KnowledgeDir     string
}

type snapshotCache struct {
	home      string
	paths     localPaths
	readCache *store.ReadCache

	mu        sync.RWMutex
	snap      *Snapshot
	dirty     bool
	mirrorMu  sync.Mutex
	mirrorFP  uint64
	mirrorSet bool
	mirror    *store.ArtifactMirror
}

const (
	desktopMaxCachedScans = 512
	desktopMaxCachedFiles = 512
	desktopMaxCachedTrees = 256
)

func newSnapshotCache(home string) *snapshotCache {
	return &snapshotCache{
		home:      filepath.Clean(home),
		paths:     makeLocalPaths(home),
		readCache: store.NewReadCache(),
	}
}

// trimReadCacheLocked keeps Desktop's in-memory ReadCache strictly bounded to
// desktop-sized thresholds (512 scans / 512 files / 256 trees) rather than
// growing toward the Hub's 16,384-entry ceiling.
func (c *snapshotCache) trimReadCacheLocked() {
	if c.readCache == nil {
		c.readCache = store.NewReadCache()
		return
	}
	scans, files, trees := c.readCache.Sizes()
	if scans > desktopMaxCachedScans || files > desktopMaxCachedFiles || trees > desktopMaxCachedTrees {
		c.readCache = store.NewReadCache()
	}
}

// ReadCacheSizes returns the current (scans, files, trees) entry counts in ReadCache
// while holding the snapshot cache read lock.
func (c *snapshotCache) ReadCacheSizes() (scans, files, trees int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.readCache == nil {
		return 0, 0, 0
	}
	return c.readCache.Sizes()
}

// ShrinkForIdle releases cached scan/file/tree maps and lazy ArtifactMirror handles
// when the Desktop window enters Soft Idle or Deep Hibernation.
func (c *snapshotCache) ShrinkForIdle() {
	c.mu.Lock()
	if c.readCache != nil {
		scans, files, trees := c.readCache.Sizes()
		if scans > 0 || files > 0 || trees > 0 {
			c.readCache = store.NewReadCache()
		}
	}
	c.mu.Unlock()

	c.mirrorMu.Lock()
	c.mirrorSet = false
	c.mirror = nil
	c.mirrorMu.Unlock()
}

// CoreFingerprint computes an lstat-only fingerprint of Mixtape's own synced
// sources, state, and harness paths while skipping ~/Projects git polling
// (used when no SSE subscribers are connected).
func (c *snapshotCache) CoreFingerprint() uint64 {
	return computeLocalFingerprintWithRoots(c.paths, nil)
}

// Invalidate marks both the cached catalog snapshot and lazy ArtifactMirror handle
// stale so the next read rebuilds from disk.
func (c *snapshotCache) Invalidate() {
	c.mu.Lock()
	c.dirty = true
	c.mu.Unlock()

	c.mirrorMu.Lock()
	c.mirrorSet = false
	c.mirror = nil
	c.mirrorMu.Unlock()
}

// Fingerprint computes a lightweight lstat-only fingerprint across the key client
// state, config, source git refs/packed-refs, shallow workspace/harness/project
// directories, and artifact ETag paths.
func (c *snapshotCache) Fingerprint() uint64 {
	c.mu.RLock()
	snap := c.snap
	c.mu.RUnlock()
	return c.fingerprintForSnap(snap)
}

func (c *snapshotCache) fingerprintForSnap(snap *Snapshot) uint64 {
	var roots []string
	if snap != nil {
		roots = snap.Config.ProjectRootPaths(c.paths.Home)
	} else if cfg, err := ReadLocalReaderConfig(c.paths.Home); err == nil {
		roots = cfg.ProjectRootPaths(c.paths.Home)
	} else {
		roots = []string{filepath.Join(c.paths.Home, "Projects")}
	}
	return computeLocalFingerprintWithRoots(c.paths, roots)
}

// Get returns the current cached Snapshot if its stat fingerprint is unchanged,
// or rebuilds it read-only from disk.
func (c *snapshotCache) Get() *Snapshot {
	fp := c.Fingerprint()
	c.mu.RLock()
	if c.snap != nil && !c.dirty && c.snap.Fingerprint == fp {
		s := c.snap
		c.mu.RUnlock()
		return s
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	fp = c.fingerprintForSnap(c.snap)
	if c.snap != nil && !c.dirty && c.snap.Fingerprint == fp {
		return c.snap
	}
	loaded := loadLocalSnapshot(c.paths, c.readCache, fp)
	c.trimReadCacheLocked()
	c.snap = loaded
	c.dirty = false
	return loaded
}

// ArtifactMirror lazily opens the read-only local ArtifactMirror only if
// ~/.local/share/mixtape/artifacts (and its .blobs directory) already exist as
// real non-symlink directories. Never creates directories or writes to disk.
func (c *snapshotCache) ArtifactMirror() *store.ArtifactMirror {
	fp := computeArtifactFingerprint(c.paths)
	c.mirrorMu.Lock()
	defer c.mirrorMu.Unlock()

	if c.mirrorSet && c.mirrorFP == fp {
		return c.mirror
	}

	c.mirrorSet = true
	c.mirrorFP = fp
	c.mirror = nil

	artDir, err := safeExistingDir(c.paths.Home, c.paths.Artifacts)
	if err != nil || artDir == "" {
		return nil
	}
	blobsDir, err := safeExistingDir(c.paths.Home, filepath.Join(artDir, ".blobs"))
	if err != nil || blobsDir == "" {
		return nil
	}
	mirror, err := store.OpenArtifactMirrorReadOnly(artDir)
	if err != nil {
		return nil
	}
	c.mirror = mirror
	return mirror
}

const (
	maxFingerprintDirEntries = 256
	maxGitHeadBytes          = 4096
)

func computeLocalFingerprint(paths localPaths) uint64 {
	var roots []string
	if cfg, err := ReadLocalReaderConfig(paths.Home); err == nil {
		roots = cfg.ProjectRootPaths(paths.Home)
	} else {
		roots = []string{filepath.Join(paths.Home, "Projects")}
	}
	return computeLocalFingerprintWithRoots(paths, roots)
}

func computeLocalFingerprintWithRoots(paths localPaths, projectRoots []string) uint64 {
	h := fnv.New64a()
	hashLstat(h, paths.State)
	hashLstat(h, paths.LastUpdate)
	hashLstat(h, paths.Overrides)
	hashLstat(h, paths.Config)
	hashLstat(h, paths.Sources)
	hashLstat(h, paths.Knowledge)
	hashGitRepoHead(h, paths.Knowledge)
	hashShallowDir(h, filepath.Join(paths.Knowledge, coreagents.WorkspacesDir), 2)
	hashShallowDir(h, filepath.Join(paths.Knowledge, coreroutines.RoutinesDir), 2)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "skills"), 1)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "memory"), 2)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "hooks"), 1)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "commands"), 1)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "agents"), 1)
	hashShallowDir(h, filepath.Join(paths.Knowledge, "mixtape"), 1)

	hashLstat(h, paths.PublicSkills)
	hashGitRepoHead(h, paths.PublicSkills)
	hashShallowDir(h, paths.PublicSkills, 1)

	hashLstat(h, paths.BuiltinSkills)
	hashLstat(h, paths.BuiltinHooks)
	hashLstat(h, paths.Artifacts)
	hashLstat(h, paths.ArtifactsEtag)

	// Shallow mtimes of watched harness marker & config directories.
	for _, l := range harness.Layouts() {
		hashLstat(h, filepath.Join(paths.Home, filepath.FromSlash(l.Marker)))
		for _, sd := range l.SkillDirs {
			hashShallowDir(h, filepath.Join(paths.Home, filepath.FromSlash(sd)), 1)
		}
		for _, inf := range l.InstructionFiles {
			hashLstat(h, filepath.Join(paths.Home, filepath.FromSlash(inf)))
		}
		if l.HasHookConfig && l.HookConfig != "" {
			hashLstat(h, filepath.Join(paths.Home, filepath.FromSlash(l.HookConfig)))
		}
		for _, cd := range l.CommandDirs {
			hashShallowDir(h, filepath.Join(paths.Home, filepath.FromSlash(cd)), 1)
		}
	}

	// Shallow mtimes and git HEAD/refs of watched project roots and direct repo checkouts.
	for _, root := range projectRoots {
		hashLstat(h, root)
		if err := safefs.CheckNoSymlinksAlong(root); err != nil {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		limit := min(len(entries), maxFingerprintDirEntries)
		for _, e := range entries[:limit] {
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.Type()&fs.ModeSymlink != 0 || !e.IsDir() {
				continue
			}
			projDir := filepath.Join(root, name)
			hashLstat(h, projDir)
			hashGitRepoHead(h, projDir)
			hashShallowDir(h, filepath.Join(projDir, ".agents", "skills"), 1)
			hashShallowDir(h, filepath.Join(projDir, ".claude", "skills"), 1)
			hashShallowDir(h, filepath.Join(projDir, ".agents", "hooks"), 1)
			hashLstat(h, filepath.Join(projDir, "AGENTS.md"))
			hashLstat(h, filepath.Join(projDir, "CLAUDE.md"))
		}
	}

	return h.Sum64()
}

// hashGitRepoHead hashes .git/HEAD, .git/packed-refs, and any resolved symbolic
// ref target (e.g., .git/refs/heads/main) using symlink-refusing bounded I/O.
func hashGitRepoHead(h interface{ Write([]byte) (int, error) }, repoDir string) {
	gitDir := filepath.Join(repoDir, ".git")
	headPath := filepath.Join(gitDir, "HEAD")
	hashLstat(h, headPath)
	hashLstat(h, filepath.Join(gitDir, "packed-refs"))

	raw, err := safefs.ReadBoundedRegular(headPath, maxGitHeadBytes)
	if err != nil {
		return
	}
	line := strings.TrimSpace(string(raw))
	refTarget, isSymRef := strings.CutPrefix(line, "ref:")
	if !isSymRef {
		writeQuiet(h, []byte(line))
		writeQuiet(h, []byte{0})
		return
	}
	refRel := strings.TrimSpace(refTarget)
	if refRel == "" || filepath.IsAbs(refRel) || strings.HasPrefix(refRel, "/") ||
		strings.Contains(refRel, "..") || strings.ContainsRune(refRel, '\\') || strings.ContainsRune(refRel, 0) {
		return
	}
	refPath := filepath.Join(gitDir, filepath.FromSlash(refRel))
	hashLstat(h, refPath)
	if refRaw, rErr := safefs.ReadBoundedRegular(refPath, 256); rErr == nil {
		writeQuiet(h, bytes.TrimSpace(refRaw))
		writeQuiet(h, []byte{0})
	}
}

// hashShallowDir hashes dir's lstat and bounded shallow children up to maxDepth,
// refusing any symlink along dir's ancestry before reading dir and never following
// symbolic links during bounded recursion.
func hashShallowDir(h interface{ Write([]byte) (int, error) }, dir string, maxDepth int) {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return
	}
	hashShallowDirVerified(h, dir, maxDepth)
}

func hashShallowDirVerified(h interface{ Write([]byte) (int, error) }, dir string, maxDepth int) {
	hashLstat(h, dir)
	if maxDepth <= 0 {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	limit := min(len(entries), maxFingerprintDirEntries)
	for _, e := range entries[:limit] {
		name := e.Name()
		if name == ".git" {
			continue
		}
		child := filepath.Join(dir, name)
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() {
			hashLstat(h, child)
			continue
		}
		hashShallowDirVerified(h, child, maxDepth-1)
	}
}

func computeArtifactFingerprint(paths localPaths) uint64 {
	h := fnv.New64a()
	hashLstat(h, paths.Artifacts)
	hashLstat(h, filepath.Join(paths.Artifacts, ".blobs"))
	hashLstat(h, paths.ArtifactsEtag)
	return h.Sum64()
}

func hashLstat(h interface{ Write([]byte) (int, error) }, path string) {
	writeQuiet(h, []byte(path))
	writeQuiet(h, []byte{0})
	info, err := os.Lstat(path)
	if err != nil {
		writeQuiet(h, []byte{0})
		return
	}
	if sk, ok := store.StatKeyOf(info); ok {
		var buf [44]byte
		binary.LittleEndian.PutUint64(buf[0:8], sk.Dev)
		binary.LittleEndian.PutUint64(buf[8:16], sk.Ino)
		binary.LittleEndian.PutUint64(buf[16:24], sk.Size)
		binary.LittleEndian.PutUint32(buf[24:28], sk.Mode)
		binary.LittleEndian.PutUint64(buf[28:36], uint64(sk.MtimeNS)) // #nosec G115 -- bit-preserving hash input
		binary.LittleEndian.PutUint64(buf[36:44], uint64(sk.CtimeNS)) // #nosec G115 -- bit-preserving hash input
		writeQuiet(h, buf[:])
		return
	}
	var fallback [16]byte
	binary.LittleEndian.PutUint64(fallback[0:8], uint64(info.Size()))                // #nosec G115 -- bit-preserving hash input
	binary.LittleEndian.PutUint64(fallback[8:16], uint64(info.ModTime().UnixNano())) // #nosec G115 -- bit-preserving hash input
	writeQuiet(h, fallback[:])
}

// safeExistingDir verifies target is strictly under anchor (or equals anchor), has no
// symlinks at any component along the path, and is a real directory. Returns ("", nil)
// if target (or an intermediate directory) does not exist, and ("", err) on symlink/escape.
func safeExistingDir(anchor, target string) (string, error) {
	cleanAnchor := filepath.Clean(anchor)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanAnchor, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %s escapes %s", safefs.ErrPathEscapes, target, anchor)
	}
	if symErr := safefs.CheckNoSymlinksAlong(cleanTarget); symErr != nil {
		return "", symErr
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: %s", safefs.ErrSymlink, cleanTarget)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s", safefs.ErrNotDir, cleanTarget)
	}
	return cleanTarget, nil
}

func loadLocalSnapshot(paths localPaths, readCache *store.ReadCache, fp uint64) *Snapshot {
	snap := &Snapshot{
		Fingerprint: fp,
	}

	var extraProblems []catalog.Problem
	addProblem := func(path, msg string) {
		extraProblems = append(extraProblems, catalog.Problem{
			Path:    webviews.ShortenHome(paths.Home, path),
			Message: msg,
		})
	}

	cfg, cfgErr := ReadLocalReaderConfig(paths.Home)
	if cfgErr != nil {
		addProblem(paths.Config, cfgErr.Error())
		cfg = LocalReaderConfig{
			ProjectRoots: []string{"~/Projects"},
			Artifacts:    DefaultArtifactsMirrorConfig(),
		}
	}
	snap.Config = cfg

	ov, ovErr := ReadOverrides(paths.Home)
	if ovErr != nil {
		addProblem(paths.Overrides, ovErr.Error())
	} else {
		snap.Overrides = ov
	}

	st, stErr := ReadLocalState(paths.Home)
	if stErr != nil {
		addProblem(paths.State, stErr.Error())
	} else {
		snap.State = st
	}

	lu, luErr := ReadLocalLastUpdate(paths.Home)
	if luErr != nil {
		addProblem(paths.LastUpdate, luErr.Error())
	} else {
		snap.LastUpdate = lu
	}

	// Refuse symlinked sources/knowledge, sources/public-skills, builtin-skills, builtin-hooks.
	knowledgeDir, kErr := safeExistingDir(paths.Home, paths.Knowledge)
	if kErr != nil {
		addProblem(paths.Knowledge, "refused symlink or unsafe sources directory")
		knowledgeDir = ""
	}
	publicDir, pErr := safeExistingDir(paths.Home, paths.PublicSkills)
	if pErr != nil {
		addProblem(paths.PublicSkills, "refused symlink or unsafe public-skills directory")
		publicDir = ""
	}
	if _, bErr := safeExistingDir(paths.Home, paths.BuiltinSkills); bErr != nil {
		addProblem(paths.BuiltinSkills, "refused symlink or unsafe builtin-skills directory")
	}
	if _, bhErr := safeExistingDir(paths.Home, paths.BuiltinHooks); bhErr != nil {
		addProblem(paths.BuiltinHooks, "refused symlink or unsafe builtin-hooks directory")
	}

	projects := discoverLocalProjects(cfg.ProjectRootPaths(paths.Home), st.LastProjects)
	srcs := store.Sources{
		Home:         paths.Home,
		Knowledge:    knowledgeDir,
		PublicSkills: publicDir,
		Projects:     projects,
	}

	var cat catalog.StoreCatalog
	if knowledgeDir != "" {
		cat = store.LoadCatalogWith(srcs, readCache)
	} else if publicDir != "" || len(projects) > 0 {
		// Load public skills and/or local project checkouts even before Knowledge syncs,
		// filtering out any empty-Knowledge open error.
		cat = store.LoadCatalogWith(srcs, readCache)
		cat.Problems = slices.DeleteFunc(cat.Problems, func(p catalog.Problem) bool {
			return p.Path == "" && strings.HasPrefix(p.Message, "can't open:")
		})
	}
	cat.Problems = append(cat.Problems, extraProblems...)
	snap.Catalog = cat
	snap.KnowledgeDir = knowledgeDir

	snap.Harnesses = store.ScanHarnesses(srcs)
	snap.Projects = store.ScanProjects(srcs)
	snap.Outside = store.ScanOutsideWith(srcs, &snap.Catalog, store.DefaultRules(), snap.Catalog.Placements.Keep, cfg.Machine)

	if knowledgeDir != "" {
		settings := readKnowledgeSettings(knowledgeDir)
		snap.CookiesOn = settings.cookies
		snap.BoardOn = settings.board || cfg.BoardRemoteActions
		snap.ArtifactsOn = readKnowledgeArtifactsEnabled(knowledgeDir)
		snap.RoutinesT3Backup = readKnowledgeRoutinesT3Backup(knowledgeDir)
		snap.Dream = readKnowledgeDreamView(knowledgeDir)
	} else {
		snap.BoardOn = cfg.BoardRemoteActions
	}
	if !snap.ArtifactsOn {
		if artDir, aErr := safeExistingDir(paths.Home, paths.Artifacts); aErr == nil && artDir != "" {
			if hasMirroredSiteDir(artDir) {
				snap.ArtifactsOn = true
			}
		}
	}

	return snap
}

func hasMirroredSiteDir(artDir string) bool {
	entries, err := os.ReadDir(artDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !e.IsDir() {
			continue
		}
		if _, err := artifacts.NewSiteSlug(name); err == nil {
			return true
		}
	}
	return false
}

type knowledgeSettings struct {
	cookies bool
	board   bool
}

func readKnowledgeSettings(knowledgeDir string) knowledgeSettings {
	var out knowledgeSettings
	raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, "mixtape", "settings.toml"), 64*1024)
	if err != nil {
		return out
	}
	section := ""
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.HasPrefix(line, "[[") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			section = strings.Trim(sec, `"'`)
			continue
		}
		if section != "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.Trim(strings.TrimSpace(k), `"'`)
		val := strings.TrimSpace(v)
		switch key {
		case "cookies":
			out.cookies = parseTOMLBool(val, false)
		case "board":
			out.board = parseTOMLBool(val, false)
		}
	}
	return out
}

func readKnowledgeArtifactsEnabled(knowledgeDir string) bool {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, filepath.FromSlash(artifacts.ArtifactsFile)), 64*1024)
	if err != nil {
		return false
	}
	section := ""
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.HasPrefix(line, "[[") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			section = strings.Trim(sec, `"'`)
			continue
		}
		if section != "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.Trim(strings.TrimSpace(k), `"'`) == "enabled" {
			return parseTOMLBool(strings.TrimSpace(v), false)
		}
	}
	return false
}

func readKnowledgeRoutinesT3Backup(knowledgeDir string) bool {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, "mixtape", "routines.toml"), 64*1024)
	if err != nil {
		return false
	}
	section := ""
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.HasPrefix(line, "[[") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			section = strings.Trim(sec, `"'`)
			continue
		}
		if section != "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.Trim(strings.TrimSpace(k), `"'`) == "t3_backup" {
			return parseTOMLBool(strings.TrimSpace(v), false)
		}
	}
	return false
}

func readKnowledgeDreamView(knowledgeDir string) *webviews.DreamView {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, filepath.FromSlash(dream.File)), 64*1024)
	if err != nil {
		return nil
	}
	var enabled bool
	var memMode, insMode, skMode dream.ScopeMode
	section := ""
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") && !strings.HasPrefix(line, "[[") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			section = strings.Trim(sec, `"'`)
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.Trim(strings.TrimSpace(k), `"'`)
		val := strings.TrimSpace(v)
		switch section {
		case "":
			if key == "enabled" {
				enabled = parseTOMLBool(val, false)
			}
		case "scopes":
			mode, okMode := dream.ParseScopeMode(unquoteTOMLString(val))
			if !okMode {
				continue
			}
			switch key {
			case "memory":
				memMode = mode
			case "instructions":
				insMode = mode
			case "skills":
				skMode = mode
			}
		}
	}
	var parts []string
	if memMode.IsActive() {
		parts = append(parts, "Memory: "+memMode.Label())
	}
	if insMode.IsActive() {
		parts = append(parts, "Instructions: "+insMode.Label())
	}
	if skMode.IsActive() {
		parts = append(parts, "Skills: "+skMode.Label())
	}
	summary := "All scopes off"
	if len(parts) > 0 {
		summary = strings.Join(parts, " · ")
	}
	return &webviews.DreamView{
		Enabled:        enabled,
		ScopesSummary:  summary,
		AnyScopeActive: len(parts) > 0,
	}
}

// discoverLocalProjects searches projectRoots for direct non-symlink git checkouts
// whose git remote matches an entry in state.json:last_projects.
func discoverLocalProjects(roots []string, refs []crypto.ProjectRef) []store.Project {
	if len(roots) == 0 || len(refs) == 0 {
		return nil
	}
	byNorm := make(map[string]crypto.ProjectRef, len(refs))
	for _, p := range refs {
		if norm := normalizeGitRemote(p.Remote); norm != "" {
			byNorm[norm] = p
		}
	}
	if len(byNorm) == 0 {
		return nil
	}

	seenSlugs := make(map[kernel.Slug]struct{})
	var out []store.Project
	for _, root := range roots {
		if err := safefs.CheckNoSymlinksAlong(root); err != nil {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.Type()&fs.ModeSymlink != 0 || !e.IsDir() {
				continue
			}
			dir := filepath.Join(root, name)
			info, lErr := os.Lstat(dir)
			if lErr != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
				continue
			}
			for _, u := range store.GitRemotes(dir) {
				ref, matched := byNorm[normalizeGitRemote(u)]
				if !matched {
					continue
				}
				slug, slugErr := kernel.NewSlug(ref.Name)
				if slugErr != nil {
					break
				}
				if _, dup := seenSlugs[slug]; dup {
					break
				}
				seenSlugs[slug] = struct{}{}
				out = append(out, store.Project{Name: slug, Root: dir})
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b store.Project) int {
		return strings.Compare(a.Name.String(), b.Name.String())
	})
	return out
}

func normalizeGitRemote(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if rest, ok := strings.CutPrefix(s, "git@"); ok {
		if host, path, okColon := strings.Cut(rest, ":"); okColon {
			return strings.ToLower(host) + "/" + strings.TrimPrefix(path, "/")
		}
	}
	for _, scheme := range []string{"https://", "http://", "ssh://"} {
		if rest, ok := strings.CutPrefix(s, scheme); ok {
			if idx := strings.IndexByte(rest, '@'); idx >= 0 {
				rest = rest[idx+1:]
			}
			if host, path, okSlash := strings.Cut(rest, "/"); okSlash {
				return strings.ToLower(host) + "/" + strings.TrimPrefix(path, "/")
			}
		}
	}
	return strings.ToLower(s)
}
