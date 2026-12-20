//go:build unix

package store

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/harness"
)

// RacyWindow is the duration after a file's last change before its stat is trusted
// to stand for its bytes (git's "racily clean" rule).
const RacyWindow = 2 * time.Second

const (
	maxCachedScans = 16 * 1024
	maxCachedFiles = 16 * 1024
	maxCachedTrees = 4 * 1024
	maxWatched     = 50_000
)

// StatKey captures the lstat fields needed to detect any write, rename, chmod, or touch.
type StatKey struct {
	Dev     uint64
	Ino     uint64
	Size    uint64
	Mode    uint32
	MtimeNS int64
	CtimeNS int64
}

// StatKeyOf extracts a StatKey from a FileInfo.
func StatKeyOf(info fs.FileInfo) (StatKey, bool) {
	return extractStatKey(info)
}

func (k StatKey) changedNS() int64 {
	if k.CtimeNS > k.MtimeNS {
		return k.CtimeNS
	}
	return k.MtimeNS
}

// SettledAt reports whether k had last changed at least RacyWindow before seenNS.
func (k StatKey) SettledAt(seenNS int64) bool {
	return isSettled(k.changedNS(), seenNS)
}

// PathKey identifies a path by its own lstat and, for symlinks, its target and target stat.
type PathKey struct {
	Lstat      StatKey
	IsLink     bool
	LinkTarget string
	LinkStat   StatKey
}

// ReadPathKey reads the PathKey of path, returning (PathKey{}, false) if unreadable.
func ReadPathKey(path string) (PathKey, bool) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return PathKey{}, false
	}
	lstat, ok := extractStatKey(linfo)
	if !ok {
		return PathKey{}, false
	}
	pk := PathKey{Lstat: lstat}
	if linfo.Mode()&os.ModeSymlink != 0 {
		target, linkErr := os.Readlink(path)
		if linkErr != nil {
			return PathKey{}, false
		}
		tinfo, statErr := os.Stat(path)
		if statErr != nil {
			return PathKey{}, false
		}
		tstat, okT := extractStatKey(tinfo)
		if !okT {
			return PathKey{}, false
		}
		pk.IsLink = true
		pk.LinkTarget = target
		pk.LinkStat = tstat
	}
	return pk, true
}

func (p PathKey) changedNS() int64 {
	own := p.Lstat.changedNS()
	if p.IsLink {
		t := p.LinkStat.changedNS()
		if t > own {
			return t
		}
	}
	return own
}

// SettledAt reports whether p had last changed at least RacyWindow before seenNS.
func (p PathKey) SettledAt(seenNS int64) bool {
	return isSettled(p.changedNS(), seenNS)
}

func nowNS() int64 {
	return time.Now().UnixNano()
}

func isSettled(changedNS, seenNS int64) bool {
	return seenNS-changedNS >= int64(RacyWindow)
}

type lruEntry[V any] struct {
	val  V
	tick uint64
}

type lruCache[K comparable, V any] struct {
	items map[K]lruEntry[V]
	tick  uint64
	cap   int
}

func newLRUCache[K comparable, V any](capacity int) *lruCache[K, V] {
	return &lruCache[K, V]{
		items: make(map[K]lruEntry[V]),
		cap:   capacity,
	}
}

func (c *lruCache[K, V]) get(k K) (V, bool) {
	c.tick++
	e, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	e.tick = c.tick
	c.items[k] = e
	return e.val, true
}

func (c *lruCache[K, V]) put(k K, v V) {
	c.tick++
	c.items[k] = lruEntry[V]{val: v, tick: c.tick}
	if len(c.items) > c.cap {
		ticks := make([]uint64, 0, len(c.items))
		for _, e := range c.items {
			ticks = append(ticks, e.tick)
		}
		slices.Sort(ticks)
		cut := ticks[len(ticks)/4]
		for key, e := range c.items {
			if e.tick <= cut {
				delete(c.items, key)
			}
		}
	}
}

func (c *lruCache[K, V]) len() int {
	return len(c.items)
}

type scanCacheKey struct {
	sha    [32]byte
	format scan.Format
}

type fileSeen struct {
	key    PathKey
	seenNS int64
	sha    [32]byte
}

type treeEntryKey struct {
	rel string
	key PathKey
}

type treeSeen struct {
	print    []treeEntryKey
	newestNS int64
	seenNS   int64
	digest   string
	hasDig   bool
}

// CacheCounts tracks how much real work ReadCache let through (for tests & benchmarks).
type CacheCounts struct {
	Scanned   int
	TreesRead int
}

// ReadCache memoizes content scanner answers (by content SHA-256 + format) and
// folder exact digests (guarded by settled lstat fingerprints). Thread-safe.
type ReadCache struct {
	mu     sync.Mutex
	scans  *lruCache[scanCacheKey, []scan.Flag]
	files  *lruCache[string, fileSeen]
	trees  *lruCache[string, treeSeen]
	counts CacheCounts
}

// NewReadCache creates an empty bounded ReadCache.
func NewReadCache() *ReadCache {
	return &ReadCache{
		scans: newLRUCache[scanCacheKey, []scan.Flag](maxCachedScans),
		files: newLRUCache[string, fileSeen](maxCachedFiles),
		trees: newLRUCache[string, treeSeen](maxCachedTrees),
	}
}

// NowNS returns the current Unix nanoseconds timestamp to record before a stat+read.
func NowNS() int64 {
	return nowNS()
}

// Counts returns how many real scans and tree reads were performed.
func (c *ReadCache) Counts() CacheCounts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts
}

// Sizes returns the current entry counts (scans, files, trees).
func (c *ReadCache) Sizes() (scans, files, trees int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scans.len(), c.files.len(), c.trees.len()
}

func (c *ReadCache) byContent(digest [32]byte, format scan.Format, text string, isUTF8 bool) []scan.Flag {
	key := scanCacheKey{sha: digest, format: format}
	c.mu.Lock()
	if hit, ok := c.scans.get(key); ok {
		c.mu.Unlock()
		return slices.Clone(hit)
	}
	c.mu.Unlock()

	var flags []scan.Flag
	if isUTF8 {
		flags = scan.Scan(text, format)
	}
	c.mu.Lock()
	if isUTF8 {
		c.counts.Scanned++
	}
	c.scans.put(key, slices.Clone(flags))
	c.mu.Unlock()
	return flags
}

// Scan returns scan.Scan(text, format), served from cache when those exact bytes
// were already scanned in that format.
func (c *ReadCache) Scan(text string, format scan.Format) []scan.Flag {
	return c.byContent(sha256.Sum256([]byte(text)), format, text, true)
}

// ScanUnread returns cached flags for path without reading it when its stat matches
// the recorded settled stat; returns (nil, false) when the caller must read the file.
func (c *ReadCache) ScanUnread(path string, key PathKey, format scan.Format) ([]scan.Flag, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen, ok := c.files.get(path)
	if !ok || seen.key != key || !isSettled(seen.key.changedNS(), seen.seenNS) {
		return nil, false
	}
	hit, ok := c.scans.get(scanCacheKey{sha: seen.sha, format: format})
	if !ok {
		return nil, false
	}
	return slices.Clone(hit), true
}

// ScanFile scans bytes (when valid UTF-8) and records (path, key, seenNS, sha).
func (c *ReadCache) ScanFile(path string, key PathKey, seenNS int64, data []byte, format scan.Format) []scan.Flag {
	digest := sha256.Sum256(data)
	c.mu.Lock()
	c.files.put(path, fileSeen{key: key, seenNS: seenNS, sha: digest})
	c.mu.Unlock()
	if utf8.Valid(data) {
		return c.byContent(digest, format, string(data), true)
	}
	return c.byContent(digest, format, "", false)
}

// ExactDigest returns ReadTree(folder).ExactDigest(), served from cache when every
// entry's stat matches the previous settled read.
func (c *ReadCache) ExactDigest(folder string) (string, bool) {
	seen := nowNS()
	fp, ok := fingerprintFolder(folder)
	if !ok {
		c.mu.Lock()
		c.counts.TreesRead++
		c.mu.Unlock()
		tree, err := ReadTree(folder)
		if err != nil {
			return "", false
		}
		return tree.ExactDigest()
	}
	var newest int64
	for _, e := range fp {
		if ch := e.key.changedNS(); ch > newest {
			newest = ch
		}
	}
	c.mu.Lock()
	if prev, hit := c.trees.get(folder); hit &&
		slices.Equal(prev.print, fp) &&
		isSettled(prev.newestNS, prev.seenNS) {
		c.mu.Unlock()
		return prev.digest, prev.hasDig
	}
	c.mu.Unlock()

	tree, err := ReadTree(folder)
	var dig string
	var hasDig bool
	if err == nil {
		dig, hasDig = tree.ExactDigest()
	}
	c.mu.Lock()
	c.counts.TreesRead++
	c.trees.put(folder, treeSeen{
		print:    fp,
		newestNS: newest,
		seenNS:   seen,
		digest:   dig,
		hasDig:   hasDig,
	})
	c.mu.Unlock()
	return dig, hasDig
}

func fingerprintFolder(folder string) ([]treeEntryKey, bool) {
	topKey, ok := ReadPathKey(folder)
	if !ok {
		return nil, false
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return nil, false
	}
	realKey, ok := ReadPathKey(real)
	if !ok {
		return nil, false
	}
	out := []treeEntryKey{
		{rel: "", key: topKey},
		{rel: ".", key: realKey},
	}
	var walk func(dir, prefix string, depth int) bool
	walk = func(dir, prefix string, depth int) bool {
		if depth > MaxTreeDepth {
			return false
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return false
		}
		if len(out)+len(entries) > MaxTreeEntries {
			return false
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		slices.Sort(names)
		for _, name := range names {
			full := filepath.Join(dir, name)
			rel := name
			if prefix != "" {
				rel = prefix + "/" + name
			}
			linfo, lErr := os.Lstat(full)
			if lErr != nil {
				return false
			}
			own, okOwn := extractStatKey(linfo)
			if !okOwn {
				return false
			}
			pk := PathKey{Lstat: own}
			if linfo.Mode()&os.ModeSymlink != 0 {
				target, rlErr := os.Readlink(full)
				if rlErr != nil {
					return false
				}
				tstat := own
				if tinfo, stErr := os.Stat(full); stErr == nil {
					if tk, okTK := extractStatKey(tinfo); okTK {
						tstat = tk
					}
				}
				pk.IsLink = true
				pk.LinkTarget = target
				pk.LinkStat = tstat
			}
			out = append(out, treeEntryKey{rel: rel, key: pk})
			if linfo.Mode()&os.ModeSymlink == 0 && linfo.IsDir() && name != ".git" {
				if !walk(full, rel, depth+1) {
					return false
				}
			}
		}
		return true
	}
	if !walk(real, "", 0) {
		return nil, false
	}
	return out, true
}

type statPrinter struct {
	h        hash.Hash64
	seen     int
	newestNS int64
}

func newStatPrinter() *statPrinter {
	return &statPrinter{h: fnv.New64a()}
}

func (p *statPrinter) writeU64(v uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	_, _ = p.h.Write(b[:])
}

func (p *statPrinter) writeU32(v uint32) {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	_, _ = p.h.Write(b[:])
}

func (p *statPrinter) writeI64(v int64) {
	p.writeU64(uint64(v)) // #nosec G115 -- bit-preserving hash input
}

func (p *statPrinter) entry(path string) fs.FileInfo {
	if p.seen >= maxWatched {
		return nil
	}
	p.seen++
	_, _ = p.h.Write([]byte(path))
	info, err := os.Lstat(path)
	if err != nil {
		_, _ = p.h.Write([]byte{0})
		return nil
	}
	k, ok := extractStatKey(info)
	if !ok {
		return info
	}
	if ch := k.changedNS(); ch > p.newestNS {
		p.newestNS = ch
	}
	p.writeU64(k.Dev)
	p.writeU64(k.Ino)
	p.writeU64(k.Size)
	p.writeU32(k.Mode)
	p.writeI64(k.MtimeNS)
	p.writeI64(k.CtimeNS)
	if info.Mode()&os.ModeSymlink != 0 {
		if target, rlErr := os.Readlink(path); rlErr == nil {
			_, _ = p.h.Write([]byte(target))
		}
		if tinfo, stErr := os.Stat(path); stErr == nil {
			if tk, okTK := extractStatKey(tinfo); okTK {
				p.writeU64(tk.Ino)
				p.writeU64(tk.Size)
				p.writeI64(tk.MtimeNS)
				p.writeI64(tk.CtimeNS)
			}
		}
	}
	return info
}

func (p *statPrinter) tree(path string, depth int) {
	info := p.entry(path)
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || depth == 0 {
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	slices.Sort(names)
	for _, name := range names {
		if name != ".git" && name != "node_modules" {
			p.tree(filepath.Join(path, name), depth-1)
		}
	}
}

func (p *statPrinter) gitDir(root string) {
	git := filepath.Join(root, ".git")
	for _, f := range [...]string{"HEAD", "index", "packed-refs", "FETCH_HEAD", "logs/HEAD"} {
		p.entry(filepath.Join(git, f))
	}
	p.tree(filepath.Join(git, "refs"), 8)
}

func (p *statPrinter) commits(root string) {
	git := filepath.Join(root, ".git")
	for _, f := range [...]string{"HEAD", "packed-refs", "logs/HEAD"} {
		p.entry(filepath.Join(git, f))
	}
	p.tree(filepath.Join(git, "refs", "heads"), 8)
}

func (p *statPrinter) repo(root string) {
	p.tree(root, 12)
	p.gitDir(root)
}

// RepoMetaFingerprint hashes each repo's .git metadata (HEAD, index, config,
// packed-refs, FETCH_HEAD, logs/HEAD, and refs/) without blocking on RacyWindow.
func RepoMetaFingerprint(roots []string) uint64 {
	p := newStatPrinter()
	for _, root := range roots {
		p.gitDir(root)
		p.entry(filepath.Join(root, ".git", "config"))
	}
	return p.h.Sum64()
}

// CommitFingerprint hashes each repo's local commit refs (HEAD, packed-refs,
// logs/HEAD, refs/heads) without waiting on index or remote-tracking refs.
func CommitFingerprint(roots []string) uint64 {
	p := newStatPrinter()
	for _, root := range roots {
		p.commits(root)
	}
	return p.h.Sum64()
}

// GitFingerprint hashes each repo's .git metadata and returns (hash, true) only
// when every touched entry has settled past RacyWindow.
func GitFingerprint(roots []string) (uint64, bool) {
	p := newStatPrinter()
	for _, root := range roots {
		p.gitDir(root)
	}
	if !isSettled(p.newestNS, nowNS()) {
		return 0, false
	}
	return p.h.Sum64(), true
}

// Fingerprint computes a fast lstat-only fingerprint of everything the hub's
// page snapshot reads from disk.
func Fingerprint(sources Sources, extra []string) uint64 {
	p := newStatPrinter()
	p.repo(sources.Knowledge)
	if sources.PublicSkills != "" {
		p.repo(sources.PublicSkills)
	}
	home := sources.Home
	for _, project := range sources.Projects {
		for _, f := range [...]string{
			"AGENTS.md",
			"CLAUDE.md",
			".claude/settings.json",
			".claude/settings.local.json",
			".codex/hooks.json",
		} {
			p.entry(filepath.Join(project.Root, f))
		}
		p.tree(filepath.Join(project.Root, ".agents"), 8)
		p.tree(filepath.Join(project.Root, ".claude", "skills"), 3)
		p.tree(harness.ClaudeProjectMemory(home, project.Root), 4)
	}
	for _, layout := range harness.Layouts() {
		p.entry(filepath.Join(home, layout.Marker))
		for _, d := range layout.SkillDirs {
			p.tree(filepath.Join(home, d), 3)
		}
		for _, d := range layout.CommandDirs {
			p.tree(filepath.Join(home, d), 1)
		}
		for _, d := range layout.AgentDirs {
			p.tree(filepath.Join(home, d), 1)
		}
		for _, f := range layout.InstructionFiles {
			p.entry(filepath.Join(home, f))
		}
		if layout.HasHookConfig {
			p.tree(filepath.Join(home, layout.HookConfig), 1)
		}
	}
	p.entry(filepath.Join(home, ".claude", "settings.local.json"))
	claudeProjects := filepath.Join(home, ".claude", "projects")
	if p.entry(claudeProjects) != nil {
		if entries, err := os.ReadDir(claudeProjects); err == nil {
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			slices.Sort(names)
			for _, name := range names {
				p.tree(filepath.Join(claudeProjects, name, "memory"), 2)
			}
		}
	}
	p.entry(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"))
	p.entry(filepath.Join(home, T3AntigravityProvidersRel))
	for _, cfgDir := range T3AntigravityConfigDirs(home) {
		p.entry(cfgDir)
		p.entry(filepath.Join(cfgDir, "hooks.json"))
		p.entry(filepath.Join(cfgDir, "AGENTS.md"))
	}
	for _, path := range extra {
		p.tree(path, 1)
	}
	return p.h.Sum64()
}
