//go:build unix

package nativeui

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	sharedUI "github.com/n0mahd/mixtape/internal/ui"
)

const (
	maxLocalConfigBytes int64 = 2 * 1024 * 1024
	maxLocalStateBytes  int64 = 4 * 1024 * 1024
	maxFPDirEntries           = 256
	maxGitHeadReadBytes       = 4096
	cacheMaxCachedScans       = 512
	cacheMaxCachedFiles       = 512
	cacheMaxCachedTrees       = 256
)

// LocalReaderConfig holds strictly non-secret fields parsed from ~/.config/mixtape/client.toml.
// Token values are NEVER parsed into Go strings; raw bytes are wiped immediately.
type LocalReaderConfig struct {
	Hub          string
	Machine      string
	ProjectRoots []string
	Paired       bool
}

// HubOrigin returns the canonical Hub origin or "" if unset/invalid.
func (c LocalReaderConfig) HubOrigin() string {
	canon, ok := policy.ParseOriginString(c.Hub)
	if !ok {
		return ""
	}
	return canon
}

// HubDisplayName returns a concise human-readable hub/machine label.
func (c LocalReaderConfig) HubDisplayName() string {
	if origin := c.HubOrigin(); origin != "" {
		host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
		if host != "" {
			return host
		}
	}
	if c.Machine != "" {
		return c.Machine
	}
	return "Mixtape"
}

func (c LocalReaderConfig) projectRootPaths(home string) []string {
	out := make([]string, 0, len(c.ProjectRoots))
	for _, r := range c.ProjectRoots {
		if p, ok := expandLocalHome(home, r); ok {
			out = append(out, p)
		}
	}
	return out
}

type localPaths struct {
	Home          string
	Config        string
	State         string
	Sources       string
	Knowledge     string
	PublicSkills  string
	Artifacts     string
	ArtifactsEtag string
}

func makeLocalPaths(home string) localPaths {
	cleanHome := filepath.Clean(home)
	sources := filepath.Join(cleanHome, ".local", "share", "mixtape", "sources")
	artDir := filepath.Join(cleanHome, ".local", "share", "mixtape", "artifacts")
	return localPaths{
		Home:          cleanHome,
		Config:        filepath.Join(cleanHome, ".config", "mixtape", "client.toml"),
		State:         filepath.Join(cleanHome, ".local", "state", "mixtape-client", "state.json"),
		Sources:       sources,
		Knowledge:     filepath.Join(sources, "knowledge"),
		PublicSkills:  filepath.Join(sources, "public-skills"),
		Artifacts:     artDir,
		ArtifactsEtag: filepath.Join(artDir, ".etag"),
	}
}

type localSnapshot struct {
	fingerprint uint64
	config      LocalReaderConfig
	catalog     catalog.StoreCatalog
	harnesses   []catalog.HarnessView
	projects    []catalog.ProjectView
	outside     store.Outside
	artifacts   []artifacts.Artifact
	mirror      *store.ArtifactMirror
	cookiesOn   bool
	artifactsOn bool
}

// LocalCache reads local synced Mixtape files read-only (zero Hub network I/O,
// zero token reads) to build instant frame-1 coreui.Screen models via internal/ui.BuildLocalScreen.
type LocalCache struct {
	home      string
	paths     localPaths
	readCache *store.ReadCache

	mu    sync.RWMutex
	snap  *localSnapshot
	dirty bool
}

// NewLocalCache initializes a LocalCache rooted at home.
func NewLocalCache(home string) *LocalCache {
	clean := filepath.Clean(home)
	return &LocalCache{
		home:      clean,
		paths:     makeLocalPaths(clean),
		readCache: store.NewReadCache(),
	}
}

// Invalidate forces the next BuildScreen call to refresh from disk.
func (c *LocalCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.dirty = true
	c.mu.Unlock()
}

// Release drops cached snapshot and store read buffers after a live Hub screen
// succeeds so the UI process does not retain both local-disk and live-Hub state.
// Subsequent offline/local reads rebuild the cache lazily.
func (c *LocalCache) Release() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.snap = nil
	c.readCache = nil
	c.dirty = true
	c.mu.Unlock()
}

// BuildScreen builds an instant local-cache coreui.Screen for route.
func (c *LocalCache) BuildScreen(route string, auth coreui.AuthState, theme coreui.ThemeMode) (coreui.Screen, error) {
	if c == nil || c.home == "" {
		return sharedUI.BuildLocalScreen(sharedUI.LocalSource{
			Auth:    auth,
			Theme:   theme,
			NowUnix: time.Now().Unix(),
		}, route, "")
	}
	snap := c.get()
	src := sharedUI.LocalSource{
		Catalog:        &snap.catalog,
		Outside:        &snap.outside,
		Harnesses:      snap.harnesses,
		Projects:       snap.projects,
		Artifacts:      snap.artifacts,
		ArtifactMirror: snap.mirror,
		HubURL:         snap.config.HubOrigin(),
		HubName:        snap.config.HubDisplayName(),
		MachineName:    snap.config.Machine,
		Auth:           auth,
		Theme:          theme,
		CookiesOn:      snap.cookiesOn,
		ArtifactsOn:    snap.artifactsOn,
		NowUnix:        time.Now().Unix(),
	}
	return sharedUI.BuildLocalScreen(src, route, "")
}

func (c *LocalCache) get() *localSnapshot {
	fp := c.fingerprint()
	c.mu.RLock()
	if c.snap != nil && !c.dirty && c.snap.fingerprint == fp {
		s := c.snap
		c.mu.RUnlock()
		return s
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	fp = c.fingerprintLocked()
	if c.snap != nil && !c.dirty && c.snap.fingerprint == fp {
		return c.snap
	}
	if c.readCache == nil {
		c.readCache = store.NewReadCache()
	}
	loaded := loadLocalSnapshot(c.paths, c.readCache, fp)
	if c.readCache != nil {
		scans, files, trees := c.readCache.Sizes()
		if scans > cacheMaxCachedScans || files > cacheMaxCachedFiles || trees > cacheMaxCachedTrees {
			c.readCache = store.NewReadCache()
		}
	}
	c.snap = loaded
	c.dirty = false
	return loaded
}

func (c *LocalCache) fingerprint() uint64 {
	c.mu.RLock()
	snap := c.snap
	c.mu.RUnlock()
	return c.fingerprintFor(snap)
}

func (c *LocalCache) fingerprintLocked() uint64 {
	return c.fingerprintFor(c.snap)
}

func (c *LocalCache) fingerprintFor(snap *localSnapshot) uint64 {
	var roots []string
	if snap != nil {
		roots = snap.config.projectRootPaths(c.paths.Home)
	} else if cfg, err := ReadLocalReaderConfig(c.paths.Home); err == nil {
		roots = cfg.projectRootPaths(c.paths.Home)
	}
	h := fnv.New64a()
	hashLstat(h, c.paths.State)
	hashLstat(h, c.paths.Config)
	hashLstat(h, c.paths.Knowledge)
	hashGitHead(h, c.paths.Knowledge)
	hashShallowDir(h, filepath.Join(c.paths.Knowledge, "skills"), 1)
	hashShallowDir(h, filepath.Join(c.paths.Knowledge, "memory"), 2)
	hashShallowDir(h, filepath.Join(c.paths.Knowledge, "hooks"), 1)
	hashShallowDir(h, filepath.Join(c.paths.Knowledge, coreagents.WorkspacesDir), 2)
	hashShallowDir(h, filepath.Join(c.paths.Knowledge, coreroutines.RoutinesDir), 2)
	hashLstat(h, c.paths.PublicSkills)
	hashGitHead(h, c.paths.PublicSkills)
	hashLstat(h, c.paths.ArtifactsEtag)

	for _, l := range harness.Layouts() {
		hashLstat(h, filepath.Join(c.paths.Home, filepath.FromSlash(l.Marker)))
	}
	for _, root := range roots {
		hashLstat(h, root)
	}
	return h.Sum64()
}

// ReadLocalReaderConfig parses ONLY non-secret allowlisted fields from client.toml
// directly from raw []byte slices (defer clear(raw)) without ever converting raw
// bytes or `token` into an immutable Go string.
func ReadLocalReaderConfig(home string) (LocalReaderConfig, error) {
	cfg := LocalReaderConfig{
		ProjectRoots: []string{"~/Projects"},
	}
	if strings.TrimSpace(home) == "" {
		return cfg, errors.New("nativeui: empty home dir")
	}
	paths := makeLocalPaths(home)
	raw, err := safefs.ReadBoundedRegular(paths.Config, maxLocalConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return LocalReaderConfig{}, err
	}
	defer clear(raw)

	parseClientConfigBytes(raw, &cfg)
	if cfg.Hub != "" {
		cfg.Paired = true
	}
	return cfg, nil
}

var (
	keyHubBytes          = []byte("hub")
	keyMachineBytes      = []byte("machine")
	keyProjectRootsBytes = []byte("project_roots")
	tripleDoubleBytes    = []byte(`"""`)
	tripleSingleBytes    = []byte(`'''`)
)

func parseClientConfigBytes(raw []byte, cfg *LocalReaderConfig) {
	var (
		section        []byte
		multilineDelim []byte
		inRootsArray   bool
		inSkipArray    bool
		arrayBuf       []byte
	)

	for rawLine := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(multilineDelim) > 0 {
			if closesMultiline(rawLine, multilineDelim) {
				multilineDelim = nil
			}
			continue
		}
		line := bytes.TrimSpace(stripTOMLCommentBytes(rawLine))
		if len(line) == 0 {
			continue
		}
		if inRootsArray || inSkipArray {
			if inRootsArray {
				arrayBuf = append(arrayBuf, ' ')
				arrayBuf = append(arrayBuf, line...)
			}
			if hasClosingBracketBytes(line) {
				if inRootsArray {
					cfg.ProjectRoots = parseTOMLStringSliceBytes(arrayBuf)
				}
				inRootsArray = false
				inSkipArray = false
				arrayBuf = arrayBuf[:0]
			}
			continue
		}
		if len(line) >= 2 && line[0] == '[' && line[len(line)-1] == ']' && !bytes.HasPrefix(line, []byte("[[")) {
			section = bytes.Trim(bytes.TrimSpace(line[1:len(line)-1]), `"'`)
			continue
		}
		k, v, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			continue
		}
		key := bytes.Trim(bytes.TrimSpace(k), `"'`)
		val := bytes.TrimSpace(v)
		if delim := openMultilineDelim(val); len(delim) > 0 {
			multilineDelim = delim
			continue
		}
		isOpenArray := len(val) > 0 && val[0] == '[' && !hasClosingBracketBytes(val)

		if len(section) == 0 {
			switch {
			case bytes.Equal(key, keyHubBytes):
				cfg.Hub = strings.TrimRight(strings.TrimSpace(unquoteTOMLBytes(val)), "/")
			case bytes.Equal(key, keyMachineBytes):
				cfg.Machine = strings.TrimSpace(unquoteTOMLBytes(val))
			case bytes.Equal(key, keyProjectRootsBytes):
				if isOpenArray {
					inRootsArray = true
					arrayBuf = append(arrayBuf[:0], val...)
				} else {
					cfg.ProjectRoots = parseTOMLStringSliceBytes(val)
				}
			default:
				if isOpenArray {
					inSkipArray = true
				}
			}
		} else if isOpenArray {
			inSkipArray = true
		}
	}
}

func openMultilineDelim(val []byte) []byte {
	for _, delim := range [...][]byte{tripleDoubleBytes, tripleSingleBytes} {
		if bytes.HasPrefix(val, delim) && !closesMultiline(val[len(delim):], delim) {
			return delim
		}
	}
	return nil
}

func closesMultiline(line, delim []byte) bool {
	basic := delim[0] == '"'
	escaped := false
	for i := 0; i < len(line); i++ {
		if basic && escaped {
			escaped = false
			continue
		}
		if basic && line[i] == '\\' {
			escaped = true
			continue
		}
		if i+len(delim) <= len(line) && bytes.Equal(line[i:i+len(delim)], delim) {
			return true
		}
	}
	return false
}

func hasClosingBracketBytes(b []byte) bool {
	inDouble, inSingle, escaped := false, false, false
	for _, c := range b {
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case ']':
			return true
		}
	}
	return false
}

func stripTOMLCommentBytes(line []byte) []byte {
	inDouble, inSingle, escaped := false, false, false
	for i, c := range line {
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func unquoteTOMLBytes(raw []byte) string {
	b := bytes.TrimSpace(raw)
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		if u, err := strconv.Unquote(string(b)); err == nil {
			return u
		}
		return string(b[1 : len(b)-1])
	}
	if len(b) >= 2 && b[0] == '\'' && b[len(b)-1] == '\'' {
		return string(b[1 : len(b)-1])
	}
	return string(b)
}

func parseTOMLStringSliceBytes(raw []byte) []string {
	b := bytes.TrimSpace(raw)
	if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
		return nil
	}
	inner := bytes.TrimSpace(b[1 : len(b)-1])
	if len(inner) == 0 {
		return nil
	}
	var out []string
	var cur []byte
	inDouble, inSingle, escaped := false, false, false
	for _, c := range inner {
		if escaped {
			cur = append(cur, c)
			escaped = false
			continue
		}
		if inDouble {
			cur = append(cur, c)
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			cur = append(cur, c)
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
			cur = append(cur, c)
		case '\'':
			inSingle = true
			cur = append(cur, c)
		case ',':
			if item := unquoteTOMLBytes(cur); item != "" {
				out = append(out, item)
			}
			cur = cur[:0]
		default:
			cur = append(cur, c)
		}
	}
	if item := unquoteTOMLBytes(cur); item != "" {
		out = append(out, item)
	}
	return out
}

func loadLocalSnapshot(paths localPaths, readCache *store.ReadCache, fp uint64) *localSnapshot {
	snap := &localSnapshot{fingerprint: fp}
	cfg, err := ReadLocalReaderConfig(paths.Home)
	if err != nil {
		cfg = LocalReaderConfig{ProjectRoots: []string{"~/Projects"}}
	}
	snap.config = cfg

	var lastProjects []crypto.ProjectRef
	if raw, sErr := safefs.ReadBoundedRegular(paths.State, maxLocalStateBytes); sErr == nil {
		var st struct {
			LastProjects []crypto.ProjectRef `json:"last_projects"`
		}
		if json.Unmarshal(raw, &st) == nil {
			lastProjects = st.LastProjects
		}
	}

	knowledgeDir, _ := safeExistingDir(paths.Home, paths.Knowledge)
	publicDir, _ := safeExistingDir(paths.Home, paths.PublicSkills)
	projects := discoverLocalProjects(cfg.projectRootPaths(paths.Home), lastProjects)

	srcs := store.Sources{
		Home:         paths.Home,
		Knowledge:    knowledgeDir,
		PublicSkills: publicDir,
		Projects:     projects,
	}
	if knowledgeDir != "" || publicDir != "" || len(projects) > 0 {
		snap.catalog = store.LoadCatalogWith(srcs, readCache)
		if knowledgeDir == "" {
			snap.catalog.Problems = slices.DeleteFunc(snap.catalog.Problems, func(p catalog.Problem) bool {
				return p.Path == "" && strings.HasPrefix(p.Message, "can't open:")
			})
		}
	}
	snap.harnesses = store.ScanHarnesses(srcs)
	snap.projects = store.ScanProjects(srcs)
	snap.outside = store.ScanOutsideWith(srcs, &snap.catalog, store.DefaultRules(), snap.catalog.Placements.Keep, cfg.Machine)

	if knowledgeDir != "" {
		snap.cookiesOn = readLocalBoolSetting(filepath.Join(knowledgeDir, "mixtape", "settings.toml"), "cookies")
		snap.artifactsOn = readLocalBoolSetting(filepath.Join(knowledgeDir, filepath.FromSlash(artifacts.ArtifactsFile)), "enabled")
	}

	if artDir, aErr := safeExistingDir(paths.Home, paths.Artifacts); aErr == nil && artDir != "" {
		if blobsDir, bErr := safeExistingDir(paths.Home, filepath.Join(artDir, ".blobs")); bErr == nil && blobsDir != "" {
			if m, mErr := store.OpenArtifactMirrorReadOnly(artDir); mErr == nil {
				snap.mirror = m
				snap.artifacts = listMirroredArtifactsReadOnly(artDir)
				if len(snap.artifacts) > 0 {
					snap.artifactsOn = true
				}
			}
		}
	}
	return snap
}

func listMirroredArtifactsReadOnly(artDir string) []artifacts.Artifact {
	entries, err := os.ReadDir(artDir)
	if err != nil {
		return nil
	}
	var out []artifacts.Artifact
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || e.Type()&fs.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		slug, sErr := artifacts.NewSiteSlug(name)
		if sErr != nil {
			continue
		}
		out = append(out, artifacts.Artifact{
			Slug:  slug,
			Title: slug.String(),
		})
	}
	return out
}

func readLocalBoolSetting(path, key string) bool {
	raw, err := safefs.ReadBoundedRegular(path, 64*1024)
	if err != nil {
		return false
	}
	inSection := false
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(string(stripTOMLCommentBytes([]byte(rawLine))))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inSection = true
			continue
		}
		if inSection {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.Trim(strings.TrimSpace(k), `"'`) == key {
			return strings.TrimSpace(v) == "true"
		}
	}
	return false
}

func safeExistingDir(anchor, target string) (string, error) {
	cleanAnchor := filepath.Clean(anchor)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanAnchor, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %s escapes %s", safefs.ErrPathEscapes, target, anchor)
	}
	if err := safefs.CheckNoSymlinksAlong(cleanTarget); err != nil {
		return "", err
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: %s", safefs.ErrNotDir, cleanTarget)
	}
	return cleanTarget, nil
}

func expandLocalHome(home, raw string) (string, bool) {
	var p string
	switch {
	case raw == "~":
		p = home
	case strings.HasPrefix(raw, "~/"):
		p = filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(raw, "~/")))
	default:
		p = raw
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	return filepath.Clean(p), true
}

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
	seen := make(map[kernel.Slug]struct{})
	var out []store.Project
	for _, root := range roots {
		if safefs.CheckNoSymlinksAlong(root) != nil {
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
			for _, u := range store.GitRemotes(dir) {
				ref, ok := byNorm[normalizeGitRemote(u)]
				if !ok {
					continue
				}
				slug, sErr := kernel.NewSlug(ref.Name)
				if sErr != nil {
					break
				}
				if _, dup := seen[slug]; dup {
					break
				}
				seen[slug] = struct{}{}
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
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.ToLower(s)
}

func hashLstat(h interface{ Write([]byte) (int, error) }, path string) {
	_, _ = h.Write([]byte(path))
	_, _ = h.Write([]byte{0})
	info, err := os.Lstat(path)
	if err != nil {
		_, _ = h.Write([]byte{0})
		return
	}
	var buf [16]byte
	binary.LittleEndian.PutUint64(buf[0:8], uint64(info.Size()))                // #nosec G115 -- hash input
	binary.LittleEndian.PutUint64(buf[8:16], uint64(info.ModTime().UnixNano())) // #nosec G115 -- hash input
	_, _ = h.Write(buf[:])
}

func hashGitHead(h interface{ Write([]byte) (int, error) }, repoDir string) {
	gitDir := filepath.Join(repoDir, ".git")
	headPath := filepath.Join(gitDir, "HEAD")
	hashLstat(h, headPath)
	hashLstat(h, filepath.Join(gitDir, "packed-refs"))
	raw, err := safefs.ReadBoundedRegular(headPath, maxGitHeadReadBytes)
	if err != nil {
		return
	}
	line := strings.TrimSpace(string(raw))
	if refTarget, ok := strings.CutPrefix(line, "ref:"); ok {
		refRel := strings.TrimSpace(refTarget)
		if refRel != "" && !filepath.IsAbs(refRel) && !strings.Contains(refRel, "..") {
			refPath := filepath.Join(gitDir, filepath.FromSlash(refRel))
			hashLstat(h, refPath)
		}
	}
}

func hashShallowDir(h interface{ Write([]byte) (int, error) }, dir string, depth int) {
	if safefs.CheckNoSymlinksAlong(dir) != nil {
		return
	}
	hashLstat(h, dir)
	if depth <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	limit := min(len(entries), maxFPDirEntries)
	for _, e := range entries[:limit] {
		if e.Name() == ".git" {
			continue
		}
		child := filepath.Join(dir, e.Name())
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() {
			hashLstat(h, child)
			continue
		}
		hashShallowDir(h, child, depth-1)
	}
}
