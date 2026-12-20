package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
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
	indexPath := filepath.Join(repoDir, ".git", "index")
	if _, err := os.Lstat(indexPath); os.IsNotExist(err) {
		return nil, nil
	}
	raw, err := safefs.ReadBoundedRegular(indexPath, 64*1024*1024)
	if err != nil {
		return nil, errors.New("its git index can't be read")
	}
	hashLen := 20
	if cfgRaw, cErr := safefs.ReadBoundedRegular(filepath.Join(repoDir, ".git", "config"), 64*1024); cErr == nil {
		if strings.Contains(strings.ToLower(string(cfgRaw)), "objectformat = sha256") {
			hashLen = 32
		}
	}
	return parseGitIndex(raw, hashLen)
}

func parseGitIndex(b []byte, hashLen int) ([]string, error) {
	bad := errors.New("its git index isn't one Mixtape can read")
	if len(b) < 12 || !bytes.Equal(b[:4], []byte("DIRC")) {
		return nil, bad
	}
	ver := binary.BigEndian.Uint32(b[4:8])
	if ver < 2 || ver > 4 {
		return nil, bad
	}
	count := int(binary.BigEndian.Uint32(b[8:12]))
	at := 12
	var prev []byte
	out := make([]string, 0, min(count, 1024))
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
			drop := int(c & 0x7f)
			for c&0x80 != 0 {
				if at >= len(b) {
					return nil, bad
				}
				c = b[at]
				at++
				drop = (drop+1)*128 | int(c&0x7f)
			}
			if drop > len(prev) {
				return nil, bad
			}
			nul := bytes.IndexByte(b[at:], 0)
			if nul < 0 {
				return nil, bad
			}
			name = append(append([]byte(nil), prev[:len(prev)-drop]...), b[at:at+nul]...)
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
