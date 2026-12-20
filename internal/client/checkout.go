package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// Checkout identifies a local git checkout matching a registered project remote.
type Checkout struct {
	Name       string
	Dir        string
	Remote     string
	Tracked    []string
	TrackedErr string
}

// Covers reports whether git tracks rel or any path inside rel.
func (c Checkout) Covers(rel string) bool {
	if len(c.Tracked) == 0 {
		return false
	}
	trimmed := strings.TrimSuffix(rel, "/")
	idx, found := slices.BinarySearch(c.Tracked, trimmed)
	if found {
		return true
	}
	if idx < len(c.Tracked) {
		p := c.Tracked[idx]
		if rest, ok := strings.CutPrefix(p, trimmed); ok && strings.HasPrefix(rest, "/") {
			return true
		}
	}
	return false
}

// DiscoverCheckouts searches roots for direct child directories whose git remote
// matches one of the registered project references from the signed manifest.
func DiscoverCheckouts(roots []string, projects []crypto.ProjectRef) []Checkout {
	if len(roots) == 0 || len(projects) == 0 {
		return nil
	}
	byNorm := make(map[string]crypto.ProjectRef, len(projects))
	for _, p := range projects {
		if norm := normalizeGitRemote(p.Remote); norm != "" {
			byNorm[norm] = p
		}
	}
	if len(byNorm) == 0 {
		return nil
	}

	var found []Checkout
	seenDirs := make(map[string]struct{})
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(root, e.Name())
			if _, seen := seenDirs[dir]; seen {
				continue
			}
			urls := store.GitRemotes(dir)
			for _, u := range urls {
				if ref, ok := byNorm[normalizeGitRemote(u)]; ok {
					seenDirs[dir] = struct{}{}
					tracked, tErr := readGitIndexPaths(dir)
					co := Checkout{
						Name:    ref.Name,
						Dir:     dir,
						Remote:  ref.Remote,
						Tracked: tracked,
					}
					if tErr != nil {
						co.TrackedErr = tErr.Error()
					}
					found = append(found, co)
					break
				}
			}
		}
	}
	slices.SortFunc(found, func(a, b Checkout) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Dir, b.Dir)
	})
	return found
}

// readGitIndexPaths reads tracked repo-relative paths directly from .git/index
// (versions 2..4), matching crates/mixtape-client/src/checkout.rs without running git.
func readGitIndexPaths(repoDir string) ([]string, error) {
	gitDir := filepath.Join(repoDir, ".git")
	indexPath := filepath.Join(gitDir, "index")
	if err := safefs.CheckNoSymlinksAlong(indexPath); err != nil {
		return nil, errors.New("its git index can't be read")
	}
	gitInfo, err := os.Lstat(gitDir)
	if err != nil || !gitInfo.IsDir() {
		return nil, errors.New("its git index can't be read")
	}
	if _, statErr := os.Lstat(indexPath); os.IsNotExist(statErr) {
		return nil, nil
	}
	raw, err := safefs.ReadBoundedRegular(indexPath, 64*1024*1024)
	if err != nil {
		return nil, errors.New("its git index can't be read")
	}
	hashLen := 20
	if cfgRaw, cErr := safefs.ReadBoundedRegular(filepath.Join(gitDir, "config"), 64*1024); cErr == nil {
		if strings.Contains(strings.ToLower(string(cfgRaw)), "objectformat = sha256") {
			hashLen = 32
		}
	}
	return parseGitIndex(raw, hashLen)
}

func parseGitIndex(b []byte, hashLen int) ([]string, error) {
	bad := errors.New("its git index isn't one Mixtape can read")
	if hashLen <= 0 || len(b) < 12 || !bytes.Equal(b[:4], []byte("DIRC")) {
		return nil, bad
	}
	ver := binary.BigEndian.Uint32(b[4:8])
	if ver < 2 || ver > 4 {
		return nil, bad
	}
	count := uint64(binary.BigEndian.Uint32(b[8:12]))
	// Every entry has at least 40 + hashLen + 2 fixed header bytes plus a NUL terminator.
	//nolint:gosec // G115: hashLen > 0 and len(b) >= 12 are checked above.
	minEntrySize := uint64(40 + hashLen + 3)
	//nolint:gosec // G115: len(b) >= 12 is checked above.
	if count > uint64(len(b)-12)/minEntrySize {
		return nil, bad
	}
	at := 12
	var prev []byte
	capHint := 1024
	if count < uint64(capHint) {
		//nolint:gosec // G115: count < 1024.
		capHint = int(count)
	}
	out := make([]string, 0, capHint)
	for range count {
		start := at
		if at+40+hashLen+2 > len(b) {
			return nil, bad
		}
		at += 40 + hashLen
		flags := binary.BigEndian.Uint16(b[at : at+2])
		at += 2
		if ver >= 3 && flags&0x4000 != 0 {
			if at+2 > len(b) {
				return nil, bad
			}
			at += 2
		}
		var name []byte
		if ver == 4 {
			if at >= len(b) {
				return nil, bad
			}
			c := b[at]
			at++
			drop := uint64(c & 0x7f)
			for c&0x80 != 0 {
				if at >= len(b) {
					return nil, bad
				}
				c = b[at]
				at++
				if drop >= math.MaxUint64/128 {
					return nil, bad
				}
				drop = (drop+1)*128 | uint64(c&0x7f)
				if drop > uint64(len(prev)) {
					return nil, bad
				}
			}
			if drop > uint64(len(prev)) {
				return nil, bad
			}
			nul := bytes.IndexByte(b[at:], 0)
			if nul < 0 {
				return nil, bad
			}
			keep := len(prev) - int(drop)
			name = append(append([]byte(nil), prev[:keep]...), b[at:at+nul]...)
			at += nul + 1
		} else {
			nul := bytes.IndexByte(b[at:], 0)
			if nul < 0 {
				return nil, bad
			}
			name = append([]byte(nil), b[at:at+nul]...)
			entryLen := (at - start) + nul + 1
			pad := (8 - (entryLen % 8)) % 8
			at += nul + 1 + pad
		}
		prev = name
		out = append(out, string(name))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// reconcileProjectExclude updates Mixtape's managed block in .git/info/exclude:
// it removes stale project-skill entries under skillDirs that are not in keepExclude,
// adds any missing keepExclude entries, and removes the managed block when empty.
func reconcileProjectExclude(current string, keepExclude []string, skillDirs map[string]struct{}) string {
	keepSet := make(map[string]struct{}, len(keepExclude))
	for _, k := range keepExclude {
		keepSet[k] = struct{}{}
	}
	trimmed := strings.TrimSuffix(current, "\n")
	lines := []string{}
	if trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	begin := -1
	for i, l := range lines {
		if strings.TrimRight(l, "\r \t") == harness.ExcludeBegin {
			begin = i
			break
		}
	}
	if begin < 0 {
		if len(keepExclude) == 0 {
			return current
		}
		return harness.ExcludeWith(current, keepExclude)
	}
	end := len(lines)
	for i := begin + 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r \t") == harness.ExcludeEnd {
			end = i
			break
		}
	}
	var after []string
	if end+1 < len(lines) {
		after = lines[end+1:]
	}
	var block []string
	for _, raw := range lines[begin+1 : end] {
		line := strings.TrimRight(raw, "\r \t")
		if rel, ok := strings.CutPrefix(line, "/"); ok {
			if idx := strings.LastIndexByte(rel, '/'); idx > 0 {
				if _, knownDir := skillDirs[rel[:idx]]; knownDir {
					if _, keep := keepSet[line]; !keep {
						continue
					}
				}
			}
		}
		block = append(block, raw)
	}
	for _, k := range keepExclude {
		found := false
		for _, raw := range block {
			if strings.TrimRight(raw, "\r \t") == k {
				found = true
				break
			}
		}
		if !found {
			block = append(block, k)
		}
	}
	out := make([]string, 0, len(lines)+len(keepExclude))
	out = append(out, lines[:begin]...)
	if len(block) > 0 {
		out = append(out, harness.ExcludeBegin)
		out = append(out, block...)
		out = append(out, harness.ExcludeEnd)
	}
	out = append(out, after...)
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// listedExclude returns every path (without leading "/") inside Mixtape's managed
// `# mixtape:begin` .. `# mixtape:end` block of .git/info/exclude.
func listedExclude(text string) map[string]struct{} {
	out := make(map[string]struct{})
	inside := false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r \t")
		switch line {
		case harness.ExcludeBegin:
			inside = true
		case harness.ExcludeEnd:
			inside = false
		default:
			if inside {
				if trimmed := strings.TrimPrefix(line, "/"); trimmed != "" {
					out[trimmed] = struct{}{}
				}
			}
		}
	}
	return out
}

// MemoryStore identifies the owner's writable knowledge checkout for linking
// Claude Code's project memory folders.
type MemoryStore struct {
	Dir      string
	Unusable string
}

// ResolveMemoryStore validates memory_store (or adopted folders) against the
// knowledge repo's remote, refusing paths inside Mixtape's read-only sources.
func ResolveMemoryStore(explicit string, adopted []string, home, sources, knowledgeRemote string) MemoryStore {
	if knowledgeRemote == "" {
		return MemoryStore{}
	}
	wantNorm := normalizeGitRemote(knowledgeRemote)
	isOwnCopy := func(dir string) bool {
		return isUnderAnyRoot(dir, []string{sources})
	}
	isKnowledgeCheckout := func(dir string) bool {
		if isOwnCopy(dir) {
			return false
		}
		for _, u := range store.GitRemotes(dir) {
			if normalizeGitRemote(u) == wantNorm {
				return true
			}
		}
		return false
	}
	if explicit != "" {
		expanded := expandHomePath(home, explicit)
		if isOwnCopy(expanded) {
			return MemoryStore{
				Unusable: fmt.Sprintf("memory_store %s in client.toml is inside Mixtape's read-only copies, so Claude Code's memory folders weren't linked; set it to your own checkout of the knowledge repo", DisplayPath(home, expanded)),
			}
		}
		if isKnowledgeCheckout(expanded) {
			return MemoryStore{Dir: expanded}
		}
		return MemoryStore{
			Unusable: fmt.Sprintf("memory_store %s in client.toml isn't a checkout of the knowledge repo, so Claude Code's memory folders weren't linked", DisplayPath(home, expanded)),
		}
	}
	for _, root := range adopted {
		cur := root
		for cur != "" && cur != home {
			if isKnowledgeCheckout(cur) {
				return MemoryStore{Dir: cur}
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return MemoryStore{}
}

func expandHomePath(home, raw string) string {
	if raw == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(raw, "~/"); ok {
		return filepath.Join(home, filepath.FromSlash(rest))
	}
	return raw
}

// ProjectCheckoutSummary summarizes one local project checkout and its skills for Local Mixtape.
type ProjectCheckoutSummary struct {
	Name   string
	Dir    string
	Shown  string
	Skills []ProjectSkillSummary
}

// ProjectSkillSummary names one skill inside a local project checkout.
type ProjectSkillSummary struct {
	Name        string
	Description string
	RelPath     string
}

// FoundProjectCheckouts lists discovered project checkouts and their local `.agents/skills` / `.claude/skills`.
func FoundProjectCheckouts(paths Paths, cfg Config) []ProjectCheckoutSummary {
	st, err := LoadState(paths.State)
	if err != nil {
		return nil
	}
	checkouts := DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), st.LastProjects)
	out := make([]ProjectCheckoutSummary, 0, len(checkouts))
	for _, co := range checkouts {
		skills := readProjectCheckoutSkills(co.Dir)
		out = append(out, ProjectCheckoutSummary{
			Name:   co.Name,
			Dir:    co.Dir,
			Shown:  DisplayPath(paths.Home, co.Dir),
			Skills: skills,
		})
	}
	return out
}

func readProjectCheckoutSkills(repoDir string) []ProjectSkillSummary {
	seen := make(map[string]struct{})
	var out []ProjectSkillSummary
	for _, base := range []string{".agents/skills", ".claude/skills"} {
		dir := filepath.Join(repoDir, filepath.FromSlash(base))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			name := e.Name()
			if _, ok := seen[name]; ok {
				continue
			}
			rel := base + "/" + name + "/SKILL.md"
			raw, rErr := safefs.ReadBoundedRegular(filepath.Join(repoDir, filepath.FromSlash(rel)), 256*1024)
			if rErr != nil {
				continue
			}
			desc := ""
			if fm, fmErr := store.ParseSkillFrontmatter(string(raw)); fmErr == nil {
				desc = fm.Description
			}
			seen[name] = struct{}{}
			out = append(out, ProjectSkillSummary{
				Name:        name,
				Description: desc,
				RelPath:     rel,
			})
		}
	}
	slices.SortFunc(out, func(a, b ProjectSkillSummary) int {
		return strings.Compare(a.Name, b.Name)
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
