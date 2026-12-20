package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// BridgeMarker is the line-1 HTML comment Mixtape stamps into generated Claude
	// import bridges (e.g. CLAUDE.md importing @AGENTS.md). Invariant #3: Mixtape
	// NEVER modifies or deletes a regular file that lacks this exact marker + single
	// @<filename> line.
	BridgeMarker = "<!-- mixtape-instruction-bridge -->"

	// BridgeExcludeStart marks the beginning of Mixtape's managed block in .git/info/exclude.
	BridgeExcludeStart = "# mixtape:instruction-bridges:start"
	// BridgeExcludeEnd marks the end of Mixtape's managed block in .git/info/exclude.
	BridgeExcludeEnd = "# mixtape:instruction-bridges:end"

	maxBridgeFileBytes   = 4096
	maxExcludeBlockBytes = 256 * 1024
)

// RenderClaudeImportBridge renders the canonical Claude import bridge file content
// pointing to target (a plain project-root filename such as "AGENTS.md").
func RenderClaudeImportBridge(target string) string {
	return BridgeMarker + "\n@" + target + "\n"
}

// IsMixtapeInstructionBridgeContent reports whether text is strictly a Mixtape-owned
// instruction bridge: line 1 equals BridgeMarker, line 2 is `@<plain-filename>`, and
// there are no other non-empty lines.
func IsMixtapeInstructionBridgeContent(text string) (target string, ok bool) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(normalized, "\n"), "\n")
	if len(lines) != 2 {
		return "", false
	}
	if lines[0] != BridgeMarker {
		return "", false
	}
	if !strings.HasPrefix(lines[1], "@") {
		return "", false
	}
	cand := lines[1][1:]
	if !isPlainBridgeFilename(cand) {
		return "", false
	}
	return cand, true
}

func isPlainBridgeFilename(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			return false
		}
	}
	return true
}

// IsKnownBridgeSymlink reports whether path inside repoRoot is a symlink pointing
// directly to a plain project-root filename (e.g. "AGENTS.md" or "./AGENTS.md")
// with no traversal.
func IsKnownBridgeSymlink(path string) (target string, ok bool) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	raw, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	cleaned := strings.TrimPrefix(raw, "./")
	if !isPlainBridgeFilename(cleaned) {
		return "", false
	}
	return cleaned, true
}

// BridgeSpec describes one desired project-root instruction bridge.
type BridgeSpec struct {
	// Name is the project-root filename to create (e.g. "CLAUDE.md" or "GEMINI.md").
	Name string
	// Target is the project-root source filename (e.g. "AGENTS.md").
	Target string
	// Kind is either catalog.BridgeClaudeImport or catalog.BridgeSymlink.
	Kind any
}

// BridgeSyncResult summarizes what SyncProjectInstructionBridges created, updated,
// removed, or refused to clobber.
type BridgeSyncResult struct {
	Created []string
	Updated []string
	Removed []string
	Skipped []string
}

// ReadManagedBridgeNames returns the sorted list of filenames recorded inside the
// BridgeExcludeStart..BridgeExcludeEnd block of repoRoot's .git/info/exclude.
func ReadManagedBridgeNames(repoRoot string) ([]string, error) {
	commonDir, err := resolveRepoCommonDir(repoRoot)
	if err != nil {
		return nil, err
	}
	excludePath := filepath.Join(commonDir, "info", "exclude")
	fi, err := os.Lstat(excludePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, errors.New("git exclude file is not a regular file")
	}
	data, err := safefs.ReadBoundedRegular(excludePath, maxExcludeBlockBytes)
	if err != nil {
		return nil, err
	}
	return parseManagedBridgeBlock(string(data)), nil
}

// SyncProjectInstructionBridges reconciles project-root instruction bridges for
// repoRoot while strictly enforcing all 5 safety invariants:
//  1. Never touch any tracked path (or when git index cannot be parsed).
//  2. Never follow symlinks in .git, gitdir, commondir, info/, or info/exclude.
//  3. Never clobber an existing regular file without BridgeMarker + single @target,
//     nor a foreign symlink pointing outside plain project-root files.
//  4. Record new bridge names in .git/info/exclude BEFORE creating files on disk.
//  5. Remove stale bridge names from .git/info/exclude ONLY AFTER removing files.
func SyncProjectInstructionBridges(repoRoot string, desired []BridgeSpec) (BridgeSyncResult, error) {
	var res BridgeSyncResult
	commonDir, err := resolveRepoCommonDir(repoRoot)
	if err != nil {
		return res, err
	}
	// Validate info/ and info/exclude are free of symlinks inside commonDir.
	infoDir := filepath.Join(commonDir, "info")
	infoOK, infoErr := checkNoSymlinksUnder(commonDir, infoDir, false)
	if infoErr != nil {
		return res, infoErr
	}
	if !infoOK {
		if mkErr := os.MkdirAll(infoDir, 0o755); mkErr != nil { // #nosec G301 -- git info dir
			return res, mkErr
		}
		if okAfter, afterErr := checkNoSymlinksUnder(commonDir, infoDir, false); afterErr != nil {
			return res, afterErr
		} else if !okAfter {
			return res, errors.New("git info directory missing after creation")
		}
	}
	excludePath := filepath.Join(infoDir, "exclude")
	if fi, statErr := os.Lstat(excludePath); statErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return res, errors.New("git exclude path is not a regular file")
		}
	} else if !os.IsNotExist(statErr) {
		return res, statErr
	}

	prevManaged, err := ReadManagedBridgeNames(repoRoot)
	if err != nil {
		return res, err
	}
	managedSet := make(map[string]struct{}, len(prevManaged))
	for _, n := range prevManaged {
		managedSet[n] = struct{}{}
	}

	// Validate desired specs and filter out unsafe/tracked/user-owned conflicts.
	desiredMap := make(map[string]BridgeSpec, len(desired))
	var validDesired []BridgeSpec
	for _, spec := range desired {
		if !isPlainBridgeFilename(spec.Name) || !isPlainBridgeFilename(spec.Target) || spec.Name == spec.Target {
			res.Skipped = append(res.Skipped, spec.Name)
			continue
		}
		if IsPathTracked(repoRoot, spec.Name) != TrackedNo {
			res.Skipped = append(res.Skipped, spec.Name)
			continue
		}
		// Ensure target exists as a regular file inside repoRoot (not a symlink escape).
		targetPath := filepath.Join(repoRoot, spec.Target)
		tfi, err := os.Lstat(targetPath)
		if err != nil || tfi.Mode()&os.ModeSymlink != 0 || !tfi.Mode().IsRegular() {
			res.Skipped = append(res.Skipped, spec.Name)
			continue
		}
		bridgePath := filepath.Join(repoRoot, spec.Name)
		if !canSafelyManageBridgePath(bridgePath) {
			res.Skipped = append(res.Skipped, spec.Name)
			continue
		}
		desiredMap[spec.Name] = spec
		validDesired = append(validDesired, spec)
	}

	// Invariant #4: record union(prevManaged, validDesired) in .git/info/exclude BEFORE creating files.
	preWriteNames := make(map[string]struct{}, len(managedSet)+len(validDesired))
	for n := range managedSet {
		preWriteNames[n] = struct{}{}
	}
	for _, spec := range validDesired {
		preWriteNames[spec.Name] = struct{}{}
	}
	if err := writeManagedBridgeExclude(excludePath, sortedKeys(preWriteNames)); err != nil {
		return res, err
	}

	// Create or update desired bridges atomically.
	for _, spec := range validDesired {
		bridgePath := filepath.Join(repoRoot, spec.Name)
		action, err := applyOneBridge(repoRoot, bridgePath, spec)
		if err != nil {
			return res, err
		}
		switch action {
		case "created":
			res.Created = append(res.Created, spec.Name)
		case "updated":
			res.Updated = append(res.Updated, spec.Name)
		}
	}

	// Remove stale bridges that were previously managed by Mixtape and are no longer desired.
	finalManaged := make(map[string]struct{}, len(validDesired))
	for _, spec := range validDesired {
		finalManaged[spec.Name] = struct{}{}
	}
	for _, oldName := range prevManaged {
		if _, stillWanted := desiredMap[oldName]; stillWanted {
			continue
		}
		if !isPlainBridgeFilename(oldName) {
			continue
		}
		if IsPathTracked(repoRoot, oldName) != TrackedNo {
			// Never touch tracked files; drop from managed list only.
			continue
		}
		oldPath := filepath.Join(repoRoot, oldName)
		fi, err := os.Lstat(oldPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			// Couldn't inspect; keep in exclude so it isn't exposed accidentally.
			finalManaged[oldName] = struct{}{}
			continue
		}
		if !isOwnedBridgeOnDisk(oldPath, fi) {
			// User replaced our bridge with their own file: NEVER delete it!
			continue
		}
		if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
			finalManaged[oldName] = struct{}{}
			continue
		}
		res.Removed = append(res.Removed, oldName)
	}

	// Invariant #5: prune stale exclude entries ONLY AFTER removing files.
	if err := writeManagedBridgeExclude(excludePath, sortedKeys(finalManaged)); err != nil {
		return res, err
	}
	sort.Strings(res.Created)
	sort.Strings(res.Updated)
	sort.Strings(res.Removed)
	sort.Strings(res.Skipped)
	return res, nil
}

func canSafelyManageBridgePath(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	return isOwnedBridgeOnDisk(path, fi)
}

func isOwnedBridgeOnDisk(path string, fi os.FileInfo) bool {
	if fi.Mode()&os.ModeSymlink != 0 {
		_, ok := IsKnownBridgeSymlink(path)
		return ok
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxBridgeFileBytes {
		return false
	}
	data, err := safefs.ReadBoundedRegular(path, maxBridgeFileBytes)
	if err != nil {
		return false
	}
	_, ok := IsMixtapeInstructionBridgeContent(string(data))
	return ok
}

func applyOneBridge(repoRoot, bridgePath string, spec BridgeSpec) (string, error) {
	fi, err := os.Lstat(bridgePath)
	existed := err == nil && fi != nil
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}

	switch spec.Kind.(type) {
	case catalog.BridgeClaudeImport:
		want := RenderClaudeImportBridge(spec.Target)
		if existed && fi != nil && fi.Mode().IsRegular() {
			if cur, readErr := safefs.ReadBoundedRegular(bridgePath, maxBridgeFileBytes); readErr == nil && string(cur) == want {
				return "", nil
			}
		}
		if existed && fi != nil && fi.Mode()&os.ModeSymlink != 0 {
			// Replace our known bridge symlink atomically by writing a temp file in repoRoot and renaming.
			if repErr := atomicReplacePathWithFile(repoRoot, spec.Name, []byte(want)); repErr != nil {
				return "", repErr
			}
			return "updated", nil
		}
		if writeErr := safefs.WriteAtomicPath(bridgePath, []byte(want), 0o644); writeErr != nil {
			return "", writeErr
		}
		if existed {
			return "updated", nil
		}
		return "created", nil

	case catalog.BridgeSymlink:
		if existed && fi != nil && fi.Mode()&os.ModeSymlink != 0 {
			if cur, linkErr := os.Readlink(bridgePath); linkErr == nil && cur == spec.Target {
				return "", nil
			}
		}
		if err := atomicReplacePathWithSymlink(repoRoot, spec.Name, spec.Target); err != nil {
			return "", err
		}
		if existed {
			return "updated", nil
		}
		return "created", nil

	default:
		return "", fmt.Errorf("unsupported bridge kind %T", spec.Kind)
	}
}

func atomicReplacePathWithFile(dir, name string, data []byte) error {
	root, err := safefs.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer closeQuiet(root)
	return root.WriteAtomic(name, data, 0o644)
}

var bridgeSymlinkSeq atomic.Uint64

func atomicReplacePathWithSymlink(dir, name, target string) error {
	seq := bridgeSymlinkSeq.Add(1)
	tmpName := fmt.Sprintf(".%s.mixtape-bridge-%d-%d", name, os.Getpid(), seq)
	tmpPath := filepath.Join(dir, tmpName)
	removeQuiet(tmpPath)
	if err := os.Symlink(target, tmpPath); err != nil {
		return err
	}
	dstPath := filepath.Join(dir, name)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		removeQuiet(tmpPath)
		return err
	}
	return nil
}

func parseManagedBridgeBlock(text string) []string {
	lines := strings.Split(text, "\n")
	inBlock := false
	var out []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == BridgeExcludeStart {
			inBlock = true
			continue
		}
		if trimmed == BridgeExcludeEnd {
			inBlock = false
			continue
		}
		if inBlock && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			out = append(out, strings.TrimPrefix(trimmed, "/"))
		}
	}
	sort.Strings(out)
	return out
}

func writeManagedBridgeExclude(excludePath string, names []string) error {
	var existing string
	if data, err := safefs.ReadBoundedRegular(excludePath, maxExcludeBlockBytes); err == nil {
		existing = string(data)
	} else if !os.IsNotExist(err) {
		return err
	}

	var kept []string
	inBlock := false
	for _, line := range strings.Split(strings.TrimRight(existing, "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == BridgeExcludeStart {
			inBlock = true
			continue
		}
		if trimmed == BridgeExcludeEnd {
			inBlock = false
			continue
		}
		if !inBlock {
			if existing != "" || line != "" {
				kept = append(kept, line)
			}
		}
	}
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}

	var b strings.Builder
	for _, line := range kept {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if len(names) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(BridgeExcludeStart)
		b.WriteByte('\n')
		for _, n := range names {
			b.WriteByte('/')
			b.WriteString(n)
			b.WriteByte('\n')
		}
		b.WriteString(BridgeExcludeEnd)
		b.WriteByte('\n')
	}

	newText := b.String()
	if newText == existing {
		return nil
	}
	return safefs.WriteAtomicPath(excludePath, []byte(newText), 0o644)
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
