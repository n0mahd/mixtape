//go:build unix

package store

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MaxGitConfigBytes is the maximum .git/config file size read without spawning git.
const MaxGitConfigBytes = 64 * 1024

func readSmallGitFile(path string, maxBytes int64) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, false
	}
	//nolint:gosec // G304: bounded read of .git/config / .git / commondir.
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer closeQuiet(f)
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}

// ParseGitConfig parses a git config file into section.key or section.subsection.key
// (section and key lowercased). Does not follow includes.
func ParseGitConfig(text string) map[string]string {
	out := make(map[string]string)
	section := ""
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				continue
			}
			inner := line[1:end]
			idx := strings.IndexAny(inner, " \t")
			if idx >= 0 {
				name := strings.ToLower(inner[:idx])
				sub := strings.Trim(strings.TrimSpace(inner[idx+1:]), `"`)
				section = name + "." + sub
			} else {
				section = strings.ToLower(inner)
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || section == "" {
			continue
		}
		key := line
		val := "true"
		if k, v, ok := strings.Cut(line, "="); ok {
			key = k
			val = v
		}
		var clean strings.Builder
		quoted := false
		for _, r := range strings.TrimSpace(val) {
			if r == '"' {
				quoted = !quoted
				continue
			}
			if (r == '#' || r == ';') && !quoted {
				break
			}
			clean.WriteRune(r)
		}
		out[section+"."+strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(clean.String())
	}
	return out
}

func resolveGitConfigDir(dir string) (string, bool) {
	gitPath := filepath.Join(dir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		return gitPath, true
	}
	raw, ok := readSmallGitFile(gitPath, 4096)
	if !ok {
		return "", false
	}
	text := strings.TrimSpace(string(raw))
	rest, ok := strings.CutPrefix(text, "gitdir:")
	if !ok {
		return "", false
	}
	at := strings.TrimSpace(rest)
	if !filepath.IsAbs(at) {
		at = filepath.Join(dir, at)
	}
	if commonRaw, okC := readSmallGitFile(filepath.Join(at, "commondir"), 4096); okC {
		common := strings.TrimSpace(string(commonRaw))
		if filepath.IsAbs(common) {
			return common, true
		}
		return filepath.Join(at, common), true
	}
	return at, true
}

// GitRemotes returns every remote URL configured for the checkout at dir
// (including linked worktrees), sorted by config key, without running git.
func GitRemotes(dir string) []string {
	gitDir, ok := resolveGitConfigDir(dir)
	if !ok {
		return nil
	}
	bytes, ok := readSmallGitFile(filepath.Join(gitDir, "config"), MaxGitConfigBytes)
	if !ok {
		return nil
	}
	cfg := ParseGitConfig(string(bytes))
	var keys []string
	for k := range cfg {
		if strings.HasPrefix(k, "remote.") && strings.HasSuffix(k, ".url") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, cfg[k])
	}
	return out
}
