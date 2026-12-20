package store

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const maxGitIndexBytes = 64 * 1024 * 1024

// Tracked describes whether a path inside a git repository is tracked in the git index.
type Tracked int

const (
	// TrackedUnknown means the git index could not be read (or uses an unsupported
	// feature like split-index), so callers must fail safe and assume tracked.
	TrackedUnknown Tracked = iota
	// TrackedNo means the git index was parsed cleanly and does not contain the path.
	TrackedNo
	// TrackedYes means the git index contains an entry for the path (or under it).
	TrackedYes
)

// IsPathTracked checks whether relPath (slash-separated, repo-relative) is tracked in
// the git index of repoRoot. Returns TrackedUnknown on errors, symlinks, or split-index
// so callers never clobber a tracked file when unsure.
func IsPathTracked(repoRoot, relPath string) Tracked {
	gitDir, err := resolveRepoGitDir(repoRoot)
	if err != nil {
		return TrackedUnknown
	}
	indexPath := filepath.Join(gitDir, "index")
	fi, err := os.Lstat(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Fresh repo with no index yet has no tracked files.
			return TrackedNo
		}
		return TrackedUnknown
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() > maxGitIndexBytes {
		return TrackedUnknown
	}
	data, err := safefs.ReadBoundedRegular(indexPath, maxGitIndexBytes)
	if err != nil {
		return TrackedUnknown
	}
	hashLen := detectGitHashLen(gitDir)
	paths, ok := parseGitIndexPaths(data, hashLen)
	if !ok {
		return TrackedUnknown
	}
	target := strings.Trim(filepath.ToSlash(relPath), "/")
	prefix := target + "/"
	for p := range paths {
		if p == target || strings.HasPrefix(p, prefix) {
			return TrackedYes
		}
	}
	return TrackedNo
}

func resolveRepoGitDir(repoRoot string) (string, error) {
	dotGit := filepath.Join(repoRoot, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New(".git is a symlink")
	}
	if fi.IsDir() {
		return dotGit, nil
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New(".git is neither dir nor file")
	}
	data, err := safefs.ReadBoundedRegular(dotGit, 4096)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(data))
	const prefix = "gitdir:"
	if !strings.HasPrefix(line, prefix) {
		return "", errors.New("invalid .git file")
	}
	raw := strings.TrimSpace(line[len(prefix):])
	if raw == "" {
		return "", errors.New("empty gitdir")
	}
	gitDir := raw
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoRoot, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	// Refuse symlinked gitdir itself.
	gfi, err := os.Lstat(gitDir)
	if err != nil || gfi.Mode()&os.ModeSymlink != 0 || !gfi.IsDir() {
		return "", errors.New("gitdir is not a real directory")
	}
	return gitDir, nil
}

func resolveRepoCommonDir(repoRoot string) (string, error) {
	gitDir, err := resolveRepoGitDir(repoRoot)
	if err != nil {
		return "", err
	}
	commonFile := filepath.Join(gitDir, "commondir")
	cfi, err := os.Lstat(commonFile)
	if err != nil {
		if os.IsNotExist(err) {
			return gitDir, nil
		}
		return "", err
	}
	if cfi.Mode()&os.ModeSymlink != 0 || !cfi.Mode().IsRegular() {
		return "", errors.New("commondir is not a regular file")
	}
	data, err := safefs.ReadBoundedRegular(commonFile, 4096)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(string(data))
	if raw == "" {
		return "", errors.New("empty commondir")
	}
	commonDir := raw
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	dfi, err := os.Lstat(commonDir)
	if err != nil || dfi.Mode()&os.ModeSymlink != 0 || !dfi.IsDir() {
		return "", errors.New("commondir target is not a real directory")
	}
	return commonDir, nil
}

func detectGitHashLen(gitDir string) int {
	// Check repo config (or commondir config) for extensions.objectformat = sha256.
	cfgPath := filepath.Join(gitDir, "config")
	if _, err := os.Lstat(cfgPath); err != nil {
		if commonFile := filepath.Join(gitDir, "commondir"); func() bool {
			_, e := os.Lstat(commonFile)
			return e == nil
		}() {
			if data, err := safefs.ReadBoundedRegular(commonFile, 4096); err == nil {
				raw := strings.TrimSpace(string(data))
				if raw != "" {
					dir := raw
					if !filepath.IsAbs(dir) {
						dir = filepath.Join(gitDir, dir)
					}
					cfgPath = filepath.Join(filepath.Clean(dir), "config")
				}
			}
		}
	}
	data, err := safefs.ReadBoundedRegular(cfgPath, MaxGitConfigBytes)
	if err != nil {
		return 20
	}
	inExt := false
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			sec := strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			inExt = sec == "extensions"
			continue
		}
		if !inExt {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq < 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
		v := strings.ToLower(strings.TrimSpace(trimmed[eq+1:]))
		if k == "objectformat" && v == "sha256" {
			return 32
		}
	}
	return 20
}

// parseGitIndexPaths parses Git binary index format v2, v3, and v4, refusing split-index
// ('link' extension) so callers fall back to TrackedUnknown safely.
func parseGitIndexPaths(data []byte, hashLen int) (map[string]struct{}, bool) {
	if len(data) < 12+hashLen {
		return nil, false
	}
	if string(data[0:4]) != "DIRC" {
		return nil, false
	}
	version := binary.BigEndian.Uint32(data[4:8])
	if version < 2 || version > 4 {
		return nil, false
	}
	count := binary.BigEndian.Uint32(data[8:12])
	// Sanity bound against corrupt headers.
	if uint64(count) > uint64(len(data))/40+1 {
		return nil, false
	}

	pos := 12
	limit := len(data) - hashLen
	paths := make(map[string]struct{}, count)
	var prevPath string

	for range count {
		entryStart := pos
		fixedLen := 40 + hashLen + 2 // 10*4 bytes stat/dev/ino/mode/uid/gid/size + oid + flags
		if pos+fixedLen > limit {
			return nil, false
		}
		flags := binary.BigEndian.Uint16(data[pos+40+hashLen : pos+fixedLen])
		pos += fixedLen
		if version >= 3 && (flags&0x4000) != 0 {
			if pos+2 > limit {
				return nil, false
			}
			pos += 2
		}

		var name string
		if version == 4 {
			stripLen, n, ok := decodeGitVarint(data[pos:limit])
			if !ok {
				return nil, false
			}
			pos += n
			if stripLen > uint64(len(prevPath)) {
				return nil, false
			}
			strip := int(stripLen) // #nosec G115 -- bounded by len(prevPath)
			nul := indexByte(data[pos:limit], 0)
			if nul < 0 {
				return nil, false
			}
			suffix := string(data[pos : pos+nul])
			name = prevPath[:len(prevPath)-strip] + suffix
			pos += nul + 1
			prevPath = name
		} else {
			nul := indexByte(data[pos:limit], 0)
			if nul < 0 {
				return nil, false
			}
			name = string(data[pos : pos+nul])
			pos += nul + 1
			// Pad to 8-byte boundary from entryStart.
			rem := (pos - entryStart) % 8
			if rem != 0 {
				pad := 8 - rem
				if pos+pad > limit {
					return nil, false
				}
				pos += pad
			}
		}
		paths[name] = struct{}{}
	}

	// Scan trailing extensions: refuse split-index ("link") because base index entries
	// are stored in a separate sharedindex file.
	for pos+8 <= limit {
		sig := string(data[pos : pos+4])
		extLen := binary.BigEndian.Uint32(data[pos+4 : pos+8])
		if sig == "link" {
			return nil, false
		}
		pos += 8
		if pos > limit || uint64(extLen) > uint64(limit-pos) { // #nosec G115 -- pos <= limit checked above
			return nil, false
		}
		pos += int(extLen)
	}
	return paths, true
}

func decodeGitVarint(b []byte) (val uint64, read int, ok bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	c := b[0]
	val = uint64(c & 0x7f)
	read = 1
	for c&0x80 != 0 {
		if read >= len(b) || read > 10 {
			return 0, 0, false
		}
		val++
		c = b[read]
		val = (val << 7) | uint64(c&0x7f)
		read++
	}
	return val, read, true
}

func indexByte(b []byte, target byte) int {
	for i, c := range b {
		if c == target {
			return i
		}
	}
	return -1
}

// HasOriginRemote reports whether repoRoot's git config defines any remote URL.
func HasOriginRemote(repoRoot string) bool {
	return len(GitRemotes(repoRoot)) > 0
}

// ClaudeLinkState describes the state of .claude/skills/<name> inside a project repo
// relative to .agents/skills/<name>.
type ClaudeLinkState int

const (
	// ClaudeLinkMissing means .claude/skills/<name> does not exist.
	ClaudeLinkMissing ClaudeLinkState = iota
	// ClaudeLinkLinked means .claude/skills/<name> is our relative symlink to ../../.agents/skills/<name>.
	ClaudeLinkLinked
	// ClaudeLinkOwn means something else (a real folder or foreign symlink) sits there.
	ClaudeLinkOwn
)

// ProjectClaudeLinkState inspects .claude/skills/<skillName> inside repoRoot.
func ProjectClaudeLinkState(repoRoot string, skillName kernel.Slug) ClaudeLinkState {
	linkPath := filepath.Join(repoRoot, ".claude", "skills", skillName.String())
	fi, err := os.Lstat(linkPath)
	if err != nil {
		return ClaudeLinkMissing
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return ClaudeLinkOwn
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		return ClaudeLinkOwn
	}
	want := filepath.ToSlash(filepath.Join("..", "..", ".agents", "skills", skillName.String()))
	if filepath.ToSlash(target) == want {
		return ClaudeLinkLinked
	}
	return ClaudeLinkOwn
}

// LinkProjectSkillForClaude creates a relative symlink .claude/skills/<name> ->
// ../../.agents/skills/<name> inside repoRoot and adds it to .git/info/exclude,
// refusing to clobber any tracked file, real folder, or symlinked parent directory.
func LinkProjectSkillForClaude(repoRoot string, skillName kernel.Slug) (bool, error) {
	relLink := ".claude/skills/" + skillName.String()
	if IsPathTracked(repoRoot, relLink) != TrackedNo {
		return false, nil
	}
	claudeDir := filepath.Join(repoRoot, ".claude")
	skillsDir := filepath.Join(claudeDir, "skills")
	if ok, err := checkNoSymlinksUnder(repoRoot, skillsDir, false); err != nil {
		return false, err
	} else if !ok {
		if err := os.MkdirAll(skillsDir, 0o755); err != nil { // #nosec G301 -- project dir
			return false, err
		}
		if okAfter, err := checkNoSymlinksUnder(repoRoot, skillsDir, false); err != nil {
			return false, err
		} else if !okAfter {
			return false, errors.New("skills directory missing after creation")
		}
	}
	linkPath := filepath.Join(skillsDir, skillName.String())
	wantTarget := filepath.Join("..", "..", ".agents", "skills", skillName.String())
	if fi, err := os.Lstat(linkPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if cur, err := os.Readlink(linkPath); err == nil && filepath.ToSlash(cur) == filepath.ToSlash(wantTarget) {
				_, err := AddToGitExclude(repoRoot, []string{relLink})
				return false, err
			}
		}
		return false, nil
	}
	if _, err := AddToGitExclude(repoRoot, []string{relLink}); err != nil {
		return false, err
	}
	if err := os.Symlink(wantTarget, linkPath); err != nil {
		return false, err
	}
	return true, nil
}

// UnlinkProjectSkillForClaude removes .claude/skills/<name> only if it is our
// unmanaged relative symlink to ../../.agents/skills/<name>.
func UnlinkProjectSkillForClaude(repoRoot string, skillName kernel.Slug) (bool, error) {
	if ProjectClaudeLinkState(repoRoot, skillName) != ClaudeLinkLinked {
		return false, nil
	}
	relLink := ".claude/skills/" + skillName.String()
	if IsPathTracked(repoRoot, relLink) != TrackedNo {
		return false, nil
	}
	linkPath := filepath.Join(repoRoot, ".claude", "skills", skillName.String())
	if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	return true, nil
}
