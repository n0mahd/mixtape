//go:build unix

package agents

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// MixtapeSkillMarkerFile is the ownership marker written inside every
	// Mixtape-materialized native agent skill directory.
	MixtapeSkillMarkerFile = ".mixtape-managed.json"
	// OpenBotSkillMarkerFile is OpenBot's own skill ownership marker; Mixtape
	// never overwrites, modifies, or prunes directories holding this file.
	OpenBotSkillMarkerFile = ".openbot-managed.json"
	// OpenBotSkillsLockRel is OpenBot's workspace skills lockfile path; Mixtape
	// never writes, modifies, or prunes any slug listed here.
	OpenBotSkillsLockRel = ".openbot/skills-lock.json"

	maxNativeSkillFiles      = 200
	maxNativeSkillFileBytes  = 2 * 1024 * 1024  // 2 MiB per file
	maxNativeSkillTotalBytes = 16 * 1024 * 1024 // 16 MiB per skill directory
	maxNativeSkillDepth      = 8
	maxSkillsLockBytes       = 1024 * 1024 // 1 MiB
	maxManagedMarkerBytes    = 8 * 1024    // 8 KiB
)

// MixtapeManagedSkillMarker is persisted as <skillsRoot>/<slug>/.mixtape-managed.json
// (mode 0644) to establish explicit, non-clobbering ownership for updates and pruning.
type MixtapeManagedSkillMarker struct {
	ManagedBy string `json:"managed_by"`
	Slug      string `json:"slug"`
	Workspace string `json:"workspace"`
	SHA256    string `json:"sha256"`
}

// NativeSkillSyncOptions configures SyncAgentNativeSkills for a single agent workspace.
type NativeSkillSyncOptions struct {
	// Workspace holds the workspace slug, provider, provider_name, and desired Skills list.
	Workspace coreagents.WorkspaceConfig
	// ProviderRoot is <workspacePath> for OpenBot, <grokRoot> (~/.grok) for GrokBot,
	// or <museRoot> (~/.config/muse) for Muse.
	ProviderRoot string
	// SkillCatalog maps validated skill slugs to absolute source skill directories
	// from Mixtape's local synced skill catalog.
	SkillCatalog map[kernel.Slug]string
}

// NativeSkillSyncResult summarizes what SyncAgentNativeSkills wrote, skipped, and pruned.
type NativeSkillSyncResult struct {
	SkillsDir string   `json:"skills_dir"`
	Written   []string `json:"written,omitempty"`
	Unchanged []string `json:"unchanged,omitempty"`
	Skipped   []string `json:"skipped,omitempty"`
	Pruned    []string `json:"pruned,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// ResolveNativeSkillsRelDir returns the exact provider-native skills directory
// relative to ProviderRoot:
//   - OpenBot: ".claude/skills" when providerName (case-insensitive) is "claude",
//     ".agents/skills" otherwise.
//   - GrokBot: "skills"
//   - Muse: "skills"
func ResolveNativeSkillsRelDir(provider coreagents.ProviderKind, providerName string) (string, error) {
	switch provider {
	case coreagents.ProviderOpenBot:
		if strings.EqualFold(strings.TrimSpace(providerName), "claude") {
			return ".claude/skills", nil
		}
		return ".agents/skills", nil
	case coreagents.ProviderGrokBot, coreagents.ProviderMuse:
		return "skills", nil
	case coreagents.ProviderDot:
		return "", errors.New("dot workspaces consume Mixtape skills over MCP and do not have a local native skills directory")
	default:
		return "", fmt.Errorf("unsupported agent provider %q", provider)
	}
}

// SyncAgentNativeSkills materializes opts.Workspace.Skills from opts.SkillCatalog
// into the provider's native skills directory using symlink-refused safefs I/O
// and strict non-clobber ownership markers (.mixtape-managed.json).
//
// Ownership and non-clobber invariants:
//   - Refuses symlinks on every path segment via safefs.OpenRootNoSymlinkAncestors.
//   - For OpenBot, reads <workspacePath>/.openbot/skills-lock.json (failing closed
//     if corrupt/symlinked) and never writes, modifies, or deletes any locked slug.
//   - Never writes or overwrites an existing skill directory that contains
//     .openbot-managed.json OR does not contain a valid .mixtape-managed.json
//     owned by this workspace.
//   - Only prunes a directory when its slug is absent from opts.Workspace.Skills,
//     it is a real non-symlink directory, it holds a valid regular non-symlink
//     .mixtape-managed.json with managed_by=="mixtape" and workspace==<ws-slug>,
//     and it does not hold .openbot-managed.json or appear in skills-lock.json.
func SyncAgentNativeSkills(ctx context.Context, opts NativeSkillSyncOptions) (NativeSkillSyncResult, error) {
	if err := ctx.Err(); err != nil {
		return NativeSkillSyncResult{}, err
	}
	wsSlug, err := kernel.NewSlug(string(opts.Workspace.Slug))
	if err != nil {
		return NativeSkillSyncResult{}, fmt.Errorf("invalid workspace slug %q: %w", opts.Workspace.Slug, err)
	}
	if !opts.Workspace.Provider.Valid() {
		return NativeSkillSyncResult{}, fmt.Errorf("invalid workspace provider %q", opts.Workspace.Provider)
	}
	skillsRelDir, relErr := ResolveNativeSkillsRelDir(opts.Workspace.Provider, opts.Workspace.ProviderName)
	if relErr != nil {
		return NativeSkillSyncResult{}, relErr
	}

	cleanRoot, rootErr := cleanLocalAgentDir(opts.Workspace.Provider.ID(), opts.ProviderRoot)
	if rootErr != nil {
		return NativeSkillSyncResult{}, rootErr
	}
	if looksLikeUserHomeDir(cleanRoot) {
		return NativeSkillSyncResult{}, errors.New("refusing native skill sync targeting user home directory")
	}

	providerRoot, openErr := safefs.OpenRootNoSymlinkAncestors(cleanRoot)
	if openErr != nil {
		return NativeSkillSyncResult{}, fmt.Errorf("cannot open provider root %s: %w", cleanRoot, openErr)
	}
	defer closeQuiet(providerRoot)

	var lockedSlugs map[string]struct{}
	if opts.Workspace.Provider == coreagents.ProviderOpenBot {
		var lockErr error
		lockedSlugs, lockErr = readOpenBotSkillsLock(providerRoot)
		if lockErr != nil {
			return NativeSkillSyncResult{}, lockErr
		}
	}

	// Normalize desired skills (validate, sort, deduplicate, bound by MaxSkills).
	if len(opts.Workspace.Skills) > coreagents.MaxSkills {
		return NativeSkillSyncResult{}, fmt.Errorf("workspace skills exceed maximum of %d entries", coreagents.MaxSkills)
	}
	desired := make([]kernel.Slug, 0, len(opts.Workspace.Skills))
	for _, rawSk := range opts.Workspace.Skills {
		sk, skErr := kernel.NewSlug(string(rawSk))
		if skErr != nil {
			return NativeSkillSyncResult{}, fmt.Errorf("invalid workspace skill slug %q: %w", rawSk, skErr)
		}
		desired = append(desired, sk)
	}
	slices.SortFunc(desired, func(a, b kernel.Slug) int {
		return cmp.Compare(string(a), string(b))
	})
	desired = slices.Compact(desired)

	desiredSet := make(map[string]struct{}, len(desired))
	for _, sk := range desired {
		desiredSet[strings.ToLower(string(sk))] = struct{}{}
	}

	skillsAbsDir := filepath.Join(cleanRoot, filepath.FromSlash(skillsRelDir))
	res := NativeSkillSyncResult{
		SkillsDir: skillsAbsDir,
	}

	// If no skills are desired and the native skills directory does not exist yet,
	// skip creating it (zero-write no-op pass for the active directory), while still
	// checking the alternate OpenBot skills directory for stale Mixtape-managed skills.
	activeExists := true
	if len(desired) == 0 {
		exists, chkErr := subdirExistsNoSymlink(providerRoot, skillsRelDir)
		if chkErr != nil {
			return NativeSkillSyncResult{}, chkErr
		}
		activeExists = exists
	} else {
		if mkErr := ensureSubdirInRoot(providerRoot, skillsRelDir, 0o755); mkErr != nil {
			return NativeSkillSyncResult{}, mkErr
		}
	}

	if activeExists {
		skillsRoot, openSkillsErr := safefs.OpenRootNoSymlinkAncestors(skillsAbsDir)
		if openSkillsErr != nil {
			return NativeSkillSyncResult{}, fmt.Errorf("cannot open native skills directory %s: %w", skillsAbsDir, openSkillsErr)
		}
		defer closeQuiet(skillsRoot)

		// 1. Materialize or update desired skills.
		for _, skillSlug := range desired {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return res, ctxErr
			}
			slugStr := string(skillSlug)
			lowerSlug := strings.ToLower(slugStr)

			if _, locked := lockedSlugs[lowerSlug]; locked {
				res.Skipped = append(res.Skipped, slugStr)
				res.Warnings = append(res.Warnings, fmt.Sprintf("skipped skill %q: managed by OpenBot skills-lock.json", slugStr))
				continue
			}

			srcDir, found := opts.SkillCatalog[skillSlug]
			if !found || strings.TrimSpace(srcDir) == "" {
				res.Skipped = append(res.Skipped, slugStr)
				res.Warnings = append(res.Warnings, fmt.Sprintf("skipped skill %q: not found in local synced skill catalog", slugStr))
				continue
			}

			srcFiles, srcHash, readErr := readSourceSkillTree(srcDir)
			if readErr != nil {
				res.Skipped = append(res.Skipped, slugStr)
				res.Warnings = append(res.Warnings, fmt.Sprintf("skipped skill %q: %v", slugStr, readErr))
				continue
			}

			status, warn, syncErr := syncOneNativeSkill(skillsRoot, wsSlug, skillSlug, srcFiles, srcHash)
			if syncErr != nil {
				return res, syncErr
			}
			if warn != "" {
				res.Warnings = append(res.Warnings, warn)
			}
			switch status {
			case nativeSkillWritten:
				res.Written = append(res.Written, slugStr)
			case nativeSkillUnchanged:
				res.Unchanged = append(res.Unchanged, slugStr)
			case nativeSkillSkipped:
				res.Skipped = append(res.Skipped, slugStr)
			}
		}

		// 2. Safe pruning pass: remove ONLY Mixtape-managed directories for this workspace
		// that are no longer desired, never touching OpenBot-managed, locked, symlinked,
		// or hand-created user skills.
		pruned, pruneWarnings, pruneErr := pruneRemovedNativeSkills(ctx, skillsRoot, wsSlug, desiredSet, lockedSlugs)
		if pruneErr != nil {
			return res, pruneErr
		}
		res.Pruned = pruned
		res.Warnings = append(res.Warnings, pruneWarnings...)
	}

	// 3. For OpenBot, also inspect the alternate inactive skills directory
	// (.agents/skills when active is .claude/skills, and vice versa) so switching
	// ProviderName prunes stale Mixtape-managed skills without touching
	// .openbot-managed.json, locked, or unmanaged user skills.
	if opts.Workspace.Provider == coreagents.ProviderOpenBot {
		altRelDir := ".claude/skills"
		if skillsRelDir == ".claude/skills" {
			altRelDir = ".agents/skills"
		}
		altExists, altChkErr := subdirExistsNoSymlink(providerRoot, altRelDir)
		if altChkErr != nil {
			return res, altChkErr
		}
		if altExists {
			altAbsDir := filepath.Join(cleanRoot, filepath.FromSlash(altRelDir))
			altRoot, openAltErr := safefs.OpenRootNoSymlinkAncestors(altAbsDir)
			if openAltErr != nil {
				return res, fmt.Errorf("cannot open alternate native skills directory %s: %w", altAbsDir, openAltErr)
			}
			altPruned, altWarnings, altPruneErr := pruneRemovedNativeSkills(ctx, altRoot, wsSlug, map[string]struct{}{}, lockedSlugs)
			closeQuiet(altRoot)
			if altPruneErr != nil {
				return res, altPruneErr
			}
			res.Pruned = append(res.Pruned, altPruned...)
			res.Warnings = append(res.Warnings, altWarnings...)
		}
	}
	return res, nil
}

type nativeSkillStatus uint8

const (
	nativeSkillWritten nativeSkillStatus = iota + 1
	nativeSkillUnchanged
	nativeSkillSkipped
)

type nativeSkillFile struct {
	relPath string
	data    []byte
	perm    fs.FileMode
}

func subdirExistsNoSymlink(root *safefs.Root, relDir string) (bool, error) {
	parts := strings.Split(relDir, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(prefix)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, fmt.Errorf("inspect %s: %w", prefix, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%w: refusing symlinked directory %s", safefs.ErrSymlink, prefix)
		}
		if !info.IsDir() {
			return false, fmt.Errorf("%w: %s is not a directory", safefs.ErrNotDir, prefix)
		}
	}
	return true, nil
}

// readOpenBotSkillsLock reads <workspacePath>/.openbot/skills-lock.json safely.
// Returns an empty map when absent, and fails closed on symlinks, non-regular
// files, oversized files, or invalid JSON so locked skills are never clobbered.
func readOpenBotSkillsLock(providerRoot *safefs.Root) (map[string]struct{}, error) {
	obInfo, obErr := providerRoot.Lstat(".openbot")
	if obErr != nil {
		if errors.Is(obErr, os.ErrNotExist) {
			return map[string]struct{}{}, nil
		}
		return nil, fmt.Errorf("inspect .openbot directory: %w", obErr)
	}
	if obInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: refusing symlinked .openbot directory", safefs.ErrSymlink)
	}
	if !obInfo.IsDir() {
		return nil, fmt.Errorf("%w: .openbot is not a directory", safefs.ErrNotDir)
	}

	raw, readErr := providerRoot.ReadFileCapped(OpenBotSkillsLockRel, maxSkillsLockBytes)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return map[string]struct{}{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", OpenBotSkillsLockRel, readErr)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("parse %s: lockfile is empty", OpenBotSkillsLockRel)
	}
	locked, parseErr := parseOpenBotSkillsLockJSON(raw)
	if parseErr != nil {
		return nil, fmt.Errorf("parse %s: %w", OpenBotSkillsLockRel, parseErr)
	}
	return locked, nil
}

func isOpenBotLockMetadataKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "version", "lockfileversion", "lockfile_version", "schema", "$schema", "updatedat", "updated_at", "generatedat", "generated_at", "createdat", "created_at":
		return true
	default:
		return false
	}
}

func isValidSkillMapEntryValue(v json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(v))
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]json.RawMessage
		return json.Unmarshal(v, &obj) == nil && obj != nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		return json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != ""
	}
	return false
}

func parseOpenBotSkillsLockJSON(raw []byte) (map[string]struct{}, error) {
	trimmedRaw := strings.TrimSpace(string(raw))
	if trimmedRaw == "" {
		return nil, errors.New("lockfile is empty")
	}

	out := make(map[string]struct{})
	addSlug := func(s string) bool {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			return false
		}
		out[s] = struct{}{}
		return true
	}

	parseSkillCollection := func(msg json.RawMessage) error {
		trimmed := strings.TrimSpace(string(msg))
		switch {
		case strings.HasPrefix(trimmed, "{"):
			var bySlug map[string]json.RawMessage
			if err := json.Unmarshal(msg, &bySlug); err != nil || bySlug == nil {
				return errors.New("invalid skill map container")
			}
			for k, v := range bySlug {
				if strings.TrimSpace(k) == "" {
					return errors.New("empty skill slug key in map container")
				}
				if !isValidSkillMapEntryValue(v) {
					return fmt.Errorf("unsupported value for skill %q", k)
				}
				addSlug(k)
			}
			return nil
		case strings.HasPrefix(trimmed, "["):
			var arr []json.RawMessage
			if err := json.Unmarshal(msg, &arr); err != nil || arr == nil {
				return errors.New("invalid skill array container")
			}
			for idx, elem := range arr {
				et := strings.TrimSpace(string(elem))
				switch {
				case strings.HasPrefix(et, "\""):
					var str string
					if err := json.Unmarshal(elem, &str); err != nil || !addSlug(str) {
						return fmt.Errorf("invalid string skill entry at index %d", idx)
					}
				case strings.HasPrefix(et, "{"):
					var obj map[string]json.RawMessage
					if err := json.Unmarshal(elem, &obj); err != nil || obj == nil {
						return fmt.Errorf("invalid object skill entry at index %d", idx)
					}
					found := false
					for _, field := range [...]string{"slug", "name", "id"} {
						rawField, ok := obj[field]
						if !ok {
							continue
						}
						var s string
						if err := json.Unmarshal(rawField, &s); err == nil && addSlug(s) {
							found = true
							break
						}
					}
					if !found {
						return fmt.Errorf("skill object at index %d missing valid slug, name, or id", idx)
					}
				default:
					return fmt.Errorf("unsupported skill array element at index %d", idx)
				}
			}
			return nil
		default:
			return errors.New("skill container must be a JSON object or array")
		}
	}

	if strings.HasPrefix(trimmedRaw, "{") {
		var topObj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &topObj); err != nil || topObj == nil {
			return nil, errors.New("invalid JSON object in skills-lock.json")
		}
		hasContainer := false
		for _, key := range [...]string{"skills", "entries", "packages"} {
			if sub, ok := topObj[key]; ok {
				hasContainer = true
				if err := parseSkillCollection(sub); err != nil {
					return nil, fmt.Errorf("container %q: %w", key, err)
				}
			}
		}
		if hasContainer {
			for k := range topObj {
				if k == "skills" || k == "entries" || k == "packages" || isOpenBotLockMetadataKey(k) {
					continue
				}
				return nil, fmt.Errorf("unrecognized non-metadata key %q in skills-lock.json", k)
			}
			return out, nil
		}
		// Fallback for flat map lockfiles: {"my-skill": {...}} ignoring known metadata keys.
		for k, v := range topObj {
			if isOpenBotLockMetadataKey(k) {
				continue
			}
			if strings.TrimSpace(k) == "" {
				return nil, errors.New("empty key in skills-lock.json")
			}
			if !isValidSkillMapEntryValue(v) {
				return nil, fmt.Errorf("unrecognized non-metadata value for key %q in skills-lock.json", k)
			}
			addSlug(k)
		}
		return out, nil
	}

	if strings.HasPrefix(trimmedRaw, "[") {
		if err := parseSkillCollection(raw); err != nil {
			return nil, err
		}
		return out, nil
	}
	return nil, errors.New("unsupported skills-lock.json structure")
}

func isIgnoredSkillEntryName(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".jj", ".DS_Store", MixtapeSkillMarkerFile, OpenBotSkillMarkerFile:
		return true
	}
	return false
}

func readSourceSkillTree(srcDir string) ([]nativeSkillFile, string, error) {
	cleanSrc := filepath.Clean(strings.TrimSpace(srcDir))
	srcRoot, err := safefs.OpenRootNoSymlinkAncestors(cleanSrc)
	if err != nil {
		return nil, "", fmt.Errorf("open skill source: %w", err)
	}
	defer closeQuiet(srcRoot)

	var (
		files      []nativeSkillFile
		totalBytes int64
		hasSkillMD bool
	)

	var walk func(cur *safefs.Root, prefix string, depth int) error
	walk = func(cur *safefs.Root, prefix string, depth int) error {
		f, fErr := cur.OpenFile(".", os.O_RDONLY, 0)
		if fErr != nil {
			return fErr
		}
		entries, rErr := f.ReadDir(-1)
		closeQuiet(f)
		if rErr != nil {
			return rErr
		}
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return cmp.Compare(a.Name(), b.Name())
		})
		for _, entry := range entries {
			name := entry.Name()
			if isIgnoredSkillEntryName(name) {
				continue
			}
			linfo, lErr := cur.Lstat(name)
			if lErr != nil {
				return lErr
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: source skill contains symlink %s", safefs.ErrSymlink, name)
			}
			rel := name
			if prefix != "" {
				rel = prefix + "/" + name
			}
			if linfo.IsDir() {
				if depth >= maxNativeSkillDepth {
					return fmt.Errorf("source skill exceeds maximum nesting depth %d", maxNativeSkillDepth)
				}
				child, cErr := cur.OpenRoot(name)
				if cErr != nil {
					return cErr
				}
				wErr := walk(child, rel, depth+1)
				closeQuiet(child)
				if wErr != nil {
					return wErr
				}
				continue
			}
			if !linfo.Mode().IsRegular() {
				return fmt.Errorf("%w: source skill contains non-regular file %s", safefs.ErrNotRegular, rel)
			}
			if len(files) >= maxNativeSkillFiles {
				return fmt.Errorf("source skill exceeds maximum file count %d", maxNativeSkillFiles)
			}
			raw, readErr := cur.ReadFileCapped(name, maxNativeSkillFileBytes)
			if readErr != nil {
				return fmt.Errorf("read %s: %w", rel, readErr)
			}
			totalBytes += int64(len(raw))
			if totalBytes > maxNativeSkillTotalBytes {
				return fmt.Errorf("source skill exceeds maximum total size %d bytes", maxNativeSkillTotalBytes)
			}
			perm := fs.FileMode(0o644)
			if linfo.Mode().Perm()&0o111 != 0 {
				perm = 0o755
			}
			if rel == "SKILL.md" {
				hasSkillMD = true
			}
			files = append(files, nativeSkillFile{
				relPath: rel,
				data:    raw,
				perm:    perm,
			})
		}
		return nil
	}

	if err := walk(srcRoot, "", 0); err != nil {
		return nil, "", err
	}
	if !hasSkillMD {
		return nil, "", errors.New("source skill is missing SKILL.md")
	}

	slices.SortFunc(files, func(a, b nativeSkillFile) int {
		return cmp.Compare(a.relPath, b.relPath)
	})
	return files, hashNativeSkillTree(files), nil
}

func hashNativeSkillTree(files []nativeSkillFile) string {
	h := sha256.New()
	_, _ = h.Write([]byte("mixtape-native-skill-v1\n"))
	for _, f := range files {
		_, _ = h.Write([]byte(strconv.Itoa(len(f.relPath))))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(f.relPath))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(strconv.FormatUint(uint64(f.perm), 8)))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(strconv.Itoa(len(f.data))))
		_, _ = h.Write([]byte("\n"))
		_, _ = h.Write(f.data)
		_, _ = h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readMixtapeSkillMarker(dirRoot *safefs.Root) (MixtapeManagedSkillMarker, bool) {
	info, err := dirRoot.Lstat(MixtapeSkillMarkerFile)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return MixtapeManagedSkillMarker{}, false
	}
	raw, readErr := dirRoot.ReadFileCapped(MixtapeSkillMarkerFile, maxManagedMarkerBytes)
	if readErr != nil {
		return MixtapeManagedSkillMarker{}, false
	}
	var m MixtapeManagedSkillMarker
	if json.Unmarshal(raw, &m) != nil {
		return MixtapeManagedSkillMarker{}, false
	}
	return m, true
}

func hasOpenBotSkillMarker(dirRoot *safefs.Root) bool {
	_, err := dirRoot.Lstat(OpenBotSkillMarkerFile)
	// Fail closed: treat any error other than ErrNotExist as potentially OpenBot-managed.
	return !errors.Is(err, os.ErrNotExist)
}

func syncOneNativeSkill(
	skillsRoot *safefs.Root,
	wsSlug kernel.Slug,
	skillSlug kernel.Slug,
	srcFiles []nativeSkillFile,
	srcHash string,
) (nativeSkillStatus, string, error) {
	slugStr := string(skillSlug)
	existed := false

	info, lErr := skillsRoot.Lstat(slugStr)
	switch {
	case lErr == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return nativeSkillSkipped, fmt.Sprintf("skipped skill %q: existing target is a symlink", slugStr), nil
		}
		if !info.IsDir() {
			return nativeSkillSkipped, fmt.Sprintf("skipped skill %q: existing target is not a directory", slugStr), nil
		}
		existed = true
	case errors.Is(lErr, os.ErrNotExist):
		existed = false
	default:
		return nativeSkillSkipped, "", fmt.Errorf("inspect skill target %s: %w", slugStr, lErr)
	}

	if existed {
		destRoot, openErr := skillsRoot.OpenRoot(slugStr)
		if openErr != nil {
			return nativeSkillSkipped, "", fmt.Errorf("open existing skill directory %s: %w", slugStr, openErr)
		}
		defer closeQuiet(destRoot)

		if hasOpenBotSkillMarker(destRoot) {
			return nativeSkillSkipped, fmt.Sprintf("skipped skill %q: directory contains %s", slugStr, OpenBotSkillMarkerFile), nil
		}
		marker, okMarker := readMixtapeSkillMarker(destRoot)
		if !okMarker || marker.ManagedBy != "mixtape" || marker.Workspace != string(wsSlug) || marker.Slug != slugStr {
			return nativeSkillSkipped, fmt.Sprintf("skipped skill %q: existing directory is not managed by Mixtape for workspace %q", slugStr, wsSlug), nil
		}
		if marker.SHA256 == srcHash {
			if smInfo, smErr := destRoot.Lstat("SKILL.md"); smErr == nil && smInfo.Mode()&os.ModeSymlink == 0 && smInfo.Mode().IsRegular() {
				return nativeSkillUnchanged, "", nil
			}
		}

		if err := writeSkillTreeIntoRoot(destRoot, wsSlug, skillSlug, srcFiles, srcHash, true); err != nil {
			return nativeSkillSkipped, "", fmt.Errorf("update skill %s: %w", slugStr, err)
		}
		return nativeSkillWritten, "", nil
	}

	// New Mixtape-managed skill directory.
	if mkErr := skillsRoot.Mkdir(slugStr, 0o755); mkErr != nil {
		return nativeSkillSkipped, "", fmt.Errorf("create skill directory %s: %w", slugStr, mkErr)
	}
	destRoot, openErr := skillsRoot.OpenRoot(slugStr)
	if openErr != nil {
		if rmErr := skillsRoot.RemoveAll(slugStr); rmErr != nil {
			_ = rmErr
		}
		return nativeSkillSkipped, "", fmt.Errorf("open new skill directory %s: %w", slugStr, openErr)
	}
	wErr := writeSkillTreeIntoRoot(destRoot, wsSlug, skillSlug, srcFiles, srcHash, false)
	closeQuiet(destRoot)
	if wErr != nil {
		// Clean up partial directory so a failed write never leaves an unmarked
		// directory that future runs would mistake for a hand-created user skill.
		if rmErr := skillsRoot.RemoveAll(slugStr); rmErr != nil {
			_ = rmErr
		}
		return nativeSkillSkipped, "", fmt.Errorf("materialize skill %s: %w", slugStr, wErr)
	}
	return nativeSkillWritten, "", nil
}

func writeSkillTreeIntoRoot(
	destRoot *safefs.Root,
	wsSlug kernel.Slug,
	skillSlug kernel.Slug,
	srcFiles []nativeSkillFile,
	srcHash string,
	pruneStale bool,
) error {
	desiredPaths := make(map[string]struct{}, len(srcFiles)+1)
	desiredPaths[MixtapeSkillMarkerFile] = struct{}{}

	for _, f := range srcFiles {
		desiredPaths[f.relPath] = struct{}{}
		if slash := strings.LastIndexByte(f.relPath, '/'); slash >= 0 {
			if err := ensureSubdirInRoot(destRoot, f.relPath[:slash], 0o755); err != nil {
				return err
			}
		}
		if info, lErr := destRoot.Lstat(f.relPath); lErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: refusing symlinked skill file %s", safefs.ErrSymlink, f.relPath)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: refusing non-regular skill file %s", safefs.ErrNotRegular, f.relPath)
			}
		} else if !errors.Is(lErr, os.ErrNotExist) {
			return lErr
		}
		if wErr := destRoot.WriteAtomic(f.relPath, f.data, f.perm); wErr != nil {
			return wErr
		}
	}

	if pruneStale {
		if err := pruneStaleFilesInSkillDir(destRoot, "", desiredPaths, 0); err != nil {
			return err
		}
	}

	markerBytes, err := json.Marshal(MixtapeManagedSkillMarker{
		ManagedBy: "mixtape",
		Slug:      string(skillSlug),
		Workspace: string(wsSlug),
		SHA256:    srcHash,
	})
	if err != nil {
		return err
	}
	markerBytes = append(markerBytes, '\n')
	return destRoot.WriteAtomic(MixtapeSkillMarkerFile, markerBytes, 0o644)
}

func pruneStaleFilesInSkillDir(cur *safefs.Root, prefix string, desiredPaths map[string]struct{}, depth int) error {
	if depth > maxNativeSkillDepth {
		return nil
	}
	f, err := cur.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	entries, rErr := f.ReadDir(-1)
	closeQuiet(f)
	if rErr != nil {
		return rErr
	}
	for _, entry := range entries {
		name := entry.Name()
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		info, lErr := cur.Lstat(name)
		if lErr != nil {
			return lErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: unexpected symlink %s inside managed skill", safefs.ErrSymlink, rel)
		}
		if info.IsDir() {
			child, cErr := cur.OpenRoot(name)
			if cErr != nil {
				return cErr
			}
			pErr := pruneStaleFilesInSkillDir(child, rel, desiredPaths, depth+1)
			closeQuiet(child)
			if pErr != nil {
				return pErr
			}
			// Remove directory only if empty now.
			if rmDirErr := cur.Remove(name); rmDirErr != nil {
				_ = rmDirErr
			}
			continue
		}
		if _, keep := desiredPaths[rel]; keep {
			continue
		}
		if rmErr := cur.Remove(name); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return rmErr
		}
	}
	return nil
}

func pruneRemovedNativeSkills(
	ctx context.Context,
	skillsRoot *safefs.Root,
	wsSlug kernel.Slug,
	desiredSet map[string]struct{},
	lockedSlugs map[string]struct{},
) ([]string, []string, error) {
	f, err := skillsRoot.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("list native skills directory: %w", err)
	}
	entries, readErr := f.ReadDir(-1)
	closeQuiet(f)
	if readErr != nil {
		return nil, nil, fmt.Errorf("read native skills directory: %w", readErr)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	var (
		pruned   []string
		warnings []string
	)
	for _, entry := range entries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return pruned, warnings, ctxErr
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		lowerName := strings.ToLower(name)
		if _, keep := desiredSet[lowerName]; keep {
			continue
		}
		if _, locked := lockedSlugs[lowerName]; locked {
			continue
		}
		info, lErr := skillsRoot.Lstat(name)
		if lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		dirRoot, openErr := skillsRoot.OpenRoot(name)
		if openErr != nil {
			continue
		}
		if hasOpenBotSkillMarker(dirRoot) {
			closeQuiet(dirRoot)
			continue
		}
		marker, okMarker := readMixtapeSkillMarker(dirRoot)
		closeQuiet(dirRoot)
		if !okMarker || marker.ManagedBy != "mixtape" || marker.Workspace != string(wsSlug) || marker.Slug != name {
			continue
		}

		// Re-verify non-symlink directory immediately before removal.
		reInfo, reErr := skillsRoot.Lstat(name)
		if reErr != nil || reInfo.Mode()&os.ModeSymlink != 0 || !reInfo.IsDir() {
			continue
		}
		if rmErr := skillsRoot.RemoveAll(name); rmErr != nil {
			warnings = append(warnings, fmt.Sprintf("failed to prune removed skill %q: %v", name, rmErr))
			continue
		}
		pruned = append(pruned, name)
	}
	return pruned, warnings, nil
}
