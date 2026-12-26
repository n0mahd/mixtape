package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// MaxT3AntigravityProfiles caps the number of T3 Code isolated Antigravity
	// provider profiles scanned under ~/.t3/userdata/providers/antigravity/.
	MaxT3AntigravityProfiles = 32

	// maxT3ProviderDirScan caps the number of directory entries read directly
	// under ~/.t3/userdata/providers/antigravity/.
	maxT3ProviderDirScan = 1024

	// T3AntigravityProvidersRel is the home-relative directory holding T3 Code's
	// isolated Antigravity profiles.
	T3AntigravityProvidersRel = ".t3/userdata/providers/antigravity"

	maxHookFileBytes = 512 * 1024
)

// T3AntigravityConfigDirs returns the sorted list of T3 Code isolated Antigravity
// config directories under home (e.g. ~/.t3/userdata/providers/antigravity/<64-hex>/config),
// bounded to MaxT3AntigravityProfiles, scanning at most 1024 directory entries,
// enforcing exact 64-lowercase-hex profile directory names, and refusing symlinks
// at every ancestor and segment under canonical home.
func T3AntigravityConfigDirs(home string) []string {
	if home == "" || hasRawParentTraversal(home) {
		return nil
	}
	canonHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil
	}
	providers := filepath.Join(canonHome, filepath.FromSlash(T3AntigravityProvidersRel))
	ok, err := checkNoSymlinksUnder(canonHome, providers, false)
	if err != nil || !ok {
		return nil
	}
	pfi, err := os.Lstat(providers)
	if err != nil || pfi.Mode()&os.ModeSymlink != 0 || !pfi.IsDir() {
		return nil
	}
	dirFile, err := os.Open(providers) // #nosec G304 -- validated symlink-free path under canonHome
	if err != nil {
		return nil
	}
	entries, readErr := dirFile.ReadDir(maxT3ProviderDirScan)
	closeQuiet(dirFile)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !isLowerHex64(name) {
			continue
		}
		profilePath := filepath.Join(providers, name)
		fi, lerr := os.Lstat(profilePath)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	var out []string
	for _, name := range names {
		if len(out) >= MaxT3AntigravityProfiles {
			break
		}
		canonCfg := filepath.Join(providers, name, "config")
		okCfg, chkErr := checkNoSymlinksUnder(canonHome, canonCfg, false)
		if chkErr != nil || !okCfg {
			continue
		}
		cfi, lerr := os.Lstat(canonCfg)
		if lerr != nil || cfi.Mode()&os.ModeSymlink != 0 || !cfi.IsDir() {
			continue
		}
		out = append(out, filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel), name, "config"))
	}
	return out
}

// VerifyT3AntigravityConfigDir reports whether cfg is an existing real directory
// directly at ~/.t3/userdata/providers/antigravity/<64-hex>/config with no symlinks
// along the path from canonical home and no ".." components before cleaning.
func VerifyT3AntigravityConfigDir(home, cfg string) bool {
	if home == "" || cfg == "" || strings.ContainsRune(home, 0) || strings.ContainsRune(cfg, 0) {
		return false
	}
	if hasRawParentTraversal(home) || hasRawParentTraversal(cfg) {
		return false
	}
	canonHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return false
	}
	rel, ok := stripRawPathPrefix(home, cfg)
	if !ok {
		rel, ok = stripRawPathPrefix(canonHome, cfg)
	}
	if !ok || rel == "" {
		return false
	}
	rawParts := strings.Split(filepath.ToSlash(rel), "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return false
		}
		parts = append(parts, seg)
	}
	if len(parts) != 6 ||
		parts[0] != ".t3" ||
		parts[1] != "userdata" ||
		parts[2] != "providers" ||
		parts[3] != "antigravity" ||
		!isLowerHex64(parts[4]) ||
		parts[5] != "config" {
		return false
	}
	canonCfg := filepath.Join(canonHome, parts[0], parts[1], parts[2], parts[3], parts[4], parts[5])
	okSymlink, chkErr := checkNoSymlinksUnder(canonHome, canonCfg, false)
	if chkErr != nil || !okSymlink {
		return false
	}
	fi, err := os.Lstat(canonCfg)
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.IsDir()
}

func isLowerHex64(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

func hasRawParentTraversal(path string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func stripRawPathPrefix(prefix, path string) (string, bool) {
	p := strings.TrimRight(filepath.ToSlash(prefix), "/")
	s := filepath.ToSlash(path)
	if p == "" {
		if !strings.HasPrefix(s, "/") {
			return "", false
		}
		return strings.TrimLeft(s, "/"), true
	}
	if !strings.HasPrefix(s, p+"/") {
		return "", false
	}
	return s[len(p)+1:], true
}

// IsHarnessPresent reports whether the harness described by layout is installed
// under home, including isolated T3 Antigravity config dirs when checking Antigravity.
func IsHarnessPresent(home string, layout harness.Layout) bool {
	if layout.Marker != "" {
		if _, err := os.Lstat(filepath.Join(home, filepath.FromSlash(layout.Marker))); err == nil {
			return true
		}
	}
	if layout.Kind == harness.HarnessAntigravity {
		return len(T3AntigravityConfigDirs(home)) > 0
	}
	return false
}

// SymlinkPointsToGlobal reports whether path is a symlink whose target resolves to
// globalPath (after canonicalizing both when possible, or joining relative targets).
func SymlinkPointsToGlobal(path, globalPath string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(path)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	if canonTarget, err := filepath.EvalSymlinks(target); err == nil {
		if canonGlobal, err := filepath.EvalSymlinks(globalPath); err == nil {
			return canonTarget == canonGlobal
		}
	}
	return filepath.Clean(target) == filepath.Clean(globalPath)
}

// ScanHarnesses inspects every supported harness's global skills directories,
// instruction files, and hook configs under srcs.Home.
func ScanHarnesses(srcs Sources) []catalog.HarnessView {
	globalTargets := globalInstructionTargets(srcs.Home, srcs.Knowledge)
	layouts := harness.Layouts()
	views := make([]catalog.HarnessView, 0, len(layouts))
	for _, layout := range layouts {
		present := IsHarnessPresent(srcs.Home, layout)
		var skillDirs []catalog.SkillDir
		for _, rel := range layout.SkillDirs {
			full := filepath.Join(srcs.Home, filepath.FromSlash(rel))
			skillDirs = append(skillDirs, scanSkillDir(full, rel, srcs.Display(full), srcs))
		}
		var instructions []catalog.InstructionView
		for _, rel := range layout.InstructionFiles {
			full := filepath.Join(srcs.Home, filepath.FromSlash(rel))
			instructions = append(instructions, catalog.InstructionView{
				Path: srcs.Display(full),
				Link: inspectInstructionFile(full, globalTargets, srcs.Home),
			})
		}
		var hookConfig *string
		var hooks []catalog.FoundHook
		if layout.HasHookConfig {
			cfgPath := filepath.Join(srcs.Home, filepath.FromSlash(layout.HookConfig))
			disp := srcs.Display(cfgPath)
			hookConfig = &disp
			hooks = scanHarnessHooks(layout.Kind, cfgPath)
		}
		views = append(views, catalog.HarnessView{
			Kind:         harnessKindToKernel(layout.Kind),
			Present:      present,
			SkillDirs:    skillDirs,
			Instructions: instructions,
			HookConfig:   hookConfig,
			Hooks:        hooks,
		})
	}
	return views
}

// ScanProjects inspects each configured project repository for what skills and
// instruction files each harness sees.
func ScanProjects(srcs Sources) []catalog.ProjectView {
	layouts := harness.Layouts()
	views := make([]catalog.ProjectView, 0, len(srcs.Projects))
	for _, proj := range srcs.Projects {
		var harnesses []catalog.ProjectHarness
		for _, layout := range layouts {
			seen := make(map[string]struct{})
			var skills []string
			for _, rel := range layout.ProjectSkillDirs {
				dir := filepath.Join(proj.Root, filepath.FromSlash(rel))
				entries, err := os.ReadDir(dir)
				if err != nil {
					continue
				}
				for _, entry := range entries {
					name := entry.Name()
					if strings.HasPrefix(name, ".") {
						continue
					}
					if _, dup := seen[name]; dup {
						continue
					}
					p := filepath.Join(dir, name)
					if HasSkillMD(p) {
						seen[name] = struct{}{}
						skills = append(skills, name)
					}
				}
			}
			sort.Strings(skills)

			var instr *string
			for _, rel := range layout.ProjectInstructions {
				p := filepath.Join(proj.Root, filepath.FromSlash(rel))
				if _, err := os.Stat(p); err == nil {
					s := rel
					instr = &s
					break
				}
			}
			if len(skills) > 0 || instr != nil {
				harnesses = append(harnesses, catalog.ProjectHarness{
					Kind:         harnessKindToKernel(layout.Kind),
					Skills:       skills,
					Instructions: instr,
				})
			}
		}
		views = append(views, catalog.ProjectView{
			Project:   proj.Name,
			Harnesses: harnesses,
		})
	}
	return views
}

func scanSkillDir(dir, relDir, display string, srcs Sources) catalog.SkillDir {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return catalog.SkillDir{Path: display, Exists: false}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return catalog.SkillDir{Path: display, Exists: true}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if relDir == ".claude/skills" && IsClaudeNonSkillDir(name, filepath.Join(dir, name)) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	installed := make([]catalog.InstalledSkill, 0, len(names))
	for _, name := range names {
		full := filepath.Join(dir, name)
		installed = append(installed, classifyInstalledSkill(full, name, srcs))
	}
	return catalog.SkillDir{
		Path:    display,
		Exists:  true,
		Entries: installed,
	}
}

func classifyInstalledSkill(path, name string, srcs Sources) catalog.InstalledSkill {
	fi, err := os.Lstat(path)
	if err != nil {
		return catalog.SkillOutside{SkillName: name, Detail: "unreadable"}
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return catalog.SkillOutside{SkillName: name, Detail: "folder"}
	}
	rawTarget, err := os.Readlink(path)
	if err != nil {
		return catalog.SkillBroken{SkillName: name, Target: ""}
	}
	resolved := rawTarget
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(path), resolved)
	}
	canon, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		return catalog.SkillBroken{SkillName: name, Target: rawTarget}
	}
	if home, slug, ok := skillHomeOfTarget(canon, srcs); ok {
		return catalog.SkillFromMixtape{Home: home, SkillName: slug}
	}
	if isBuiltInSkillTarget(canon, srcs.Home) {
		if slug, err := kernel.NewSlug(name); err == nil {
			return catalog.SkillBuiltIn{SkillName: slug}
		}
	}
	return catalog.SkillOutside{
		SkillName: name,
		Detail:    "link to " + srcs.Display(canon),
	}
}

func skillHomeOfTarget(canon string, srcs Sources) (catalog.SkillHome, kernel.Slug, bool) {
	checkDir := func(dir string, home catalog.SkillHome) (catalog.SkillHome, kernel.Slug, bool) {
		if dir == "" {
			return catalog.SkillHome{}, "", false
		}
		if canonDir, err := filepath.EvalSymlinks(dir); err == nil {
			dir = canonDir
		}
		if rel, ok := directChildRel(dir, canon); ok {
			if slug, err := kernel.NewSlug(rel); err == nil {
				return home, slug, true
			}
		}
		return catalog.SkillHome{}, "", false
	}

	if srcs.Knowledge != "" {
		if h, s, ok := checkDir(filepath.Join(srcs.Knowledge, "skills"), catalog.PrivateHome()); ok {
			return h, s, true
		}
	}
	if srcs.PublicSkills != "" {
		if h, s, ok := checkDir(srcs.PublicSkills, catalog.PublicHome()); ok {
			return h, s, true
		}
	}
	// On the hub machine itself, mxtp links agent folders into its own checked-out
	// copies under ~/.local/share/mixtape/sources/, not the hub's working repo.
	for _, root := range clientPlacedSkillRoots(srcs.Home) {
		if h, s, ok := checkDir(root.dir, root.home); ok {
			return h, s, true
		}
	}
	for _, proj := range srcs.Projects {
		for _, sub := range []string{"skills", ".agents/skills", ".claude/skills"} {
			if h, s, ok := checkDir(filepath.Join(proj.Root, filepath.FromSlash(sub)), catalog.ProjectHome(proj.Name)); ok {
				return h, s, true
			}
		}
	}
	return catalog.SkillHome{}, "", false
}

type placedSkillRoot struct {
	dir  string
	home catalog.SkillHome
}

func clientPlacedSkillRoots(home string) []placedSkillRoot {
	if home == "" {
		return nil
	}
	mxtpSources := filepath.Join(home, ".local", "share", "mixtape", "sources")
	return []placedSkillRoot{
		{dir: filepath.Join(mxtpSources, "knowledge", "skills"), home: catalog.PrivateHome()},
		{dir: filepath.Join(mxtpSources, "public-skills"), home: catalog.PublicHome()},
	}
}

func clientPlacedSkillRootDirs(home string) []string {
	roots := clientPlacedSkillRoots(home)
	if len(roots) == 0 {
		return nil
	}
	dirs := make([]string, len(roots))
	for i, r := range roots {
		dirs[i] = r.dir
	}
	return dirs
}

// IsManagedSkillSymlink reports whether scanDir/entryName is a symlink whose
// raw Readlink target is clean (no control bytes, backslashes, trailing slash,
// empty segments, or mid-path "..") and points directly to <root>/<entryName>
// for one of the absolute skillRoots. It never calls EvalSymlinks on the
// symlink target itself; for relative targets it canonicalizes scanDir (or its
// deepest existing ancestor), and for each skillRoot it compares against both
// the cleaned root and its canonicalized existing-ancestor prefix so macOS
// /var <-> /private/var symlinks remain symmetric even for broken/retired links.
func IsManagedSkillSymlink(scanDir, entryName string, skillRoots []string) bool {
	if len(skillRoots) == 0 {
		return false
	}
	if _, err := kernel.NewSlug(entryName); err != nil {
		return false
	}
	rawTarget, err := os.Readlink(filepath.Join(scanDir, entryName))
	if err != nil || !isCleanSkillSymlinkTarget(rawTarget) {
		return false
	}

	var candidates [2]string
	nCandidates := 0
	if filepath.IsAbs(rawTarget) {
		candidates[0] = filepath.Clean(rawTarget)
		nCandidates = 1
	} else {
		rawResolved := filepath.Clean(filepath.Join(scanDir, rawTarget))
		candidates[0] = rawResolved
		nCandidates = 1
		if canonScan := canonicalizeExistingPrefix(scanDir); canonScan != "" && canonScan != filepath.Clean(scanDir) {
			canonResolved := filepath.Clean(filepath.Join(canonScan, rawTarget))
			if canonResolved != rawResolved {
				candidates[1] = canonResolved
				nCandidates = 2
			}
		}
	}

	matches := func(root string) bool {
		want := filepath.Join(root, entryName)
		for i := range nCandidates {
			if candidates[i] == want {
				return true
			}
		}
		return false
	}

	for _, root := range skillRoots {
		cleanRoot := filepath.Clean(root)
		if cleanRoot == "" || !filepath.IsAbs(cleanRoot) {
			continue
		}
		if matches(cleanRoot) {
			return true
		}
		if canonRoot := canonicalizeExistingPrefix(cleanRoot); canonRoot != "" && canonRoot != cleanRoot {
			if matches(canonRoot) {
				return true
			}
		}
	}
	return false
}

// canonicalizeExistingPrefix resolves symlinks in the deepest existing ancestor
// of p without chasing any non-existent suffix. Returns filepath.Clean(p) when
// no ancestor can be resolved.
func canonicalizeExistingPrefix(p string) string {
	clean := filepath.Clean(p)
	if clean == "" {
		return ""
	}
	if canon, err := filepath.EvalSymlinks(clean); err == nil {
		return canon
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if canon, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, canon)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

func isCleanSkillSymlinkTarget(raw string) bool {
	if raw == "" || strings.HasSuffix(raw, "/") || strings.Contains(raw, "//") {
		return false
	}
	for i := range len(raw) {
		b := raw[i]
		if b < 0x20 || b == 0x7f || b == '\\' {
			return false
		}
	}
	if filepath.IsAbs(raw) {
		for seg := range strings.SplitSeq(raw[1:], "/") {
			if seg == "" || seg == "." || seg == ".." {
				return false
			}
		}
		return true
	}
	seenNonParent := false
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == "" || seg == "." {
			return false
		}
		if seg == ".." {
			if seenNonParent {
				return false
			}
			continue
		}
		seenNonParent = true
	}
	return seenNonParent
}

func directChildRel(parent, target string) (string, bool) {
	rel, err := filepath.Rel(parent, target)
	if err != nil || rel == "." || rel == "" || strings.HasPrefix(rel, "..") || strings.ContainsRune(rel, filepath.Separator) {
		return "", false
	}
	return rel, true
}

func isBuiltInSkillTarget(canon, home string) bool {
	if home == "" {
		return false
	}
	for _, rel := range []string{
		".local/share/mixtape/builtin-skills",
		".local/share/mixtape/skills",
	} {
		root := filepath.Join(home, filepath.FromSlash(rel))
		if canonRoot, err := filepath.EvalSymlinks(root); err == nil {
			root = canonRoot
		}
		if _, ok := directChildRel(root, canon); ok {
			return true
		}
	}
	legacyMixtape := filepath.Join(home, ".local", "share", "mixtape", "skills", "mixtape")
	if canonLegacy, err := filepath.EvalSymlinks(legacyMixtape); err == nil {
		if canon == canonLegacy {
			return true
		}
	}
	return filepath.Clean(canon) == filepath.Clean(legacyMixtape)
}

func globalInstructionTargets(home, knowledge string) []string {
	var targets []string
	if knowledge != "" {
		targets = append(targets, filepath.Join(knowledge, "AGENTS.md"))
	}
	if home != "" {
		targets = append(targets, filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge", "AGENTS.md"))
	}
	return targets
}

func isGlobalInstructionSymlink(path string, targets []string) bool {
	for _, tgt := range targets {
		if SymlinkPointsToGlobal(path, tgt) {
			return true
		}
	}
	return false
}

func isGlobalInstructionImportLine(line string, targets []string, dir, home string) bool {
	for _, tgt := range targets {
		if harness.IsMixtapeImport(line, tgt, nil, dir, home) {
			return true
		}
	}
	imported, ok := harness.ImportsPath(line, dir, home)
	if !ok {
		return false
	}
	canonImp, impErr := filepath.EvalSymlinks(imported)
	for _, tgt := range targets {
		if filepath.Clean(imported) == filepath.Clean(tgt) {
			return true
		}
		if impErr == nil {
			if canonTgt, tgtErr := filepath.EvalSymlinks(tgt); tgtErr == nil && canonImp == canonTgt {
				return true
			}
		}
	}
	return false
}

func inspectInstructionFile(path string, globalTargets []string, home string) catalog.InstructionLink {
	fi, err := os.Lstat(path)
	if err != nil {
		return catalog.InstructionMissing
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if isGlobalInstructionSymlink(path, globalTargets) {
			return catalog.InstructionLinked
		}
		return catalog.InstructionSeparate
	}
	if !fi.Mode().IsRegular() {
		return catalog.InstructionSeparate
	}
	data, err := readBoundedFile(path, catalog.MaxEditBytes)
	if err != nil {
		return catalog.InstructionSeparate
	}
	dir := filepath.Dir(path)
	for _, line := range strings.Split(string(data), "\n") {
		if isGlobalInstructionImportLine(line, globalTargets, dir, home) {
			return catalog.InstructionImports
		}
	}
	return catalog.InstructionSeparate
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- caller bounds path and checks metadata
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	lr := io.LimitReader(f, maxBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds size limit")
	}
	return data, nil
}

func readHookFileBounded(path string) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, false
	}
	if fi.Size() > maxHookFileBytes {
		return nil, false
	}
	data, err := safefs.ReadBoundedRegular(path, int64(maxHookFileBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}

func readHookFileBoundedUnder(anchor string, kind harness.Kind, path string) []catalog.FoundHook {
	data, err := safefs.ReadBoundedRegularUnder(anchor, path, int64(maxHookFileBytes))
	if err != nil {
		return nil
	}
	return parseHooksJSON(kind, data)
}

// scanHarnessHooks reads hooks from one harness's hook config path (JSON file or
// folder for Grok/Copilot).
func scanHarnessHooks(kind harness.Kind, path string) []catalog.FoundHook {
	switch kind {
	case harness.HarnessGrok, harness.HarnessCopilot:
		return scanHookDir(kind, path)
	case harness.HarnessClaudeCode, harness.HarnessCodex, harness.HarnessMuse, harness.HarnessAntigravity:
		data, ok := readHookFileBounded(path)
		if !ok {
			return nil
		}
		return parseHooksJSON(kind, data)
	case harness.HarnessOpenCode, harness.HarnessPi, harness.HarnessAmp,
		harness.HarnessCursor, harness.HarnessKiro, harness.HarnessT3, harness.HarnessHerdr,
		harness.HarnessClaudeDesktop:
		return nil
	}
	return nil
}

func scanHookDir(kind harness.Kind, dir string) []catalog.FoundHook {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return nil
	}
	fi, err := os.Lstat(dir)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out []catalog.FoundHook
	for _, name := range names {
		data, ok := readHookFileBounded(filepath.Join(dir, name))
		if !ok {
			continue
		}
		out = append(out, parseHooksJSON(kind, data)...)
	}
	return out
}

func parseHooksJSON(kind harness.Kind, data []byte) []catalog.FoundHook {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil
	}
	if kind == harness.HarnessAntigravity {
		return parseAntigravityHooksJSON(root)
	}
	hooksObj, ok := root["hooks"].(map[string]any)
	if !ok {
		return nil
	}

	events := make([]string, 0, len(hooksObj))
	for ev := range hooksObj {
		events = append(events, ev)
	}
	sort.Strings(events)

	var out []catalog.FoundHook
	for _, event := range events {
		rawList, ok := hooksObj[event].([]any)
		if !ok {
			continue
		}
		out = append(out, parseHookEventArray(kind, event, rawList)...)
	}
	return out
}

func parseAntigravityHooksJSON(root map[string]any) []catalog.FoundHook {
	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []catalog.FoundHook
	for _, k := range keys {
		if strings.HasPrefix(k, harness.AntigravityPrefix) {
			continue
		}
		switch v := root[k].(type) {
		case []any:
			out = append(out, parseHookEventArray(harness.HarnessAntigravity, k, v)...)
		case map[string]any:
			subKeys := make([]string, 0, len(v))
			for sk := range v {
				subKeys = append(subKeys, sk)
			}
			sort.Strings(subKeys)
			for _, sk := range subKeys {
				rawList, ok := v[sk].([]any)
				if !ok {
					continue
				}
				out = append(out, parseHookEventArray(harness.HarnessAntigravity, sk, rawList)...)
			}
		}
	}
	return out
}

func parseHookEventArray(kind harness.Kind, event string, rawList []any) []catalog.FoundHook {
	var out []catalog.FoundHook
	for _, item := range rawList {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// Direct handler format (Antigravity, Copilot, or flat entries).
		if cmd := extractHookCommand(kind, entry); cmd != "" {
			out = append(out, catalog.FoundHook{
				Event:   event,
				Matcher: extractMatcher(entry),
				Command: cmd,
				Timeout: extractTimeout(kind, entry),
			})
			continue
		}
		// Nested matcher group format (Claude Code, Codex, Grok, Antigravity tool events).
		matcher := extractMatcher(entry)
		nested, ok := entry["hooks"].([]any)
		if !ok {
			continue
		}
		for _, sub := range nested {
			handler, ok := sub.(map[string]any)
			if !ok {
				continue
			}
			cmd := extractHookCommand(kind, handler)
			if cmd == "" {
				continue
			}
			out = append(out, catalog.FoundHook{
				Event:   event,
				Matcher: matcher,
				Command: cmd,
				Timeout: extractTimeout(kind, handler),
			})
		}
	}
	return out
}

func extractHookCommand(kind harness.Kind, obj map[string]any) string {
	if t, ok := obj["type"].(string); ok && t != "" && t != "command" {
		return ""
	}
	if cmd, ok := obj["command"].(string); ok && strings.TrimSpace(cmd) != "" {
		return cmd
	}
	if kind == harness.HarnessCopilot {
		if bash, ok := obj["bash"].(string); ok && strings.TrimSpace(bash) != "" {
			return bash
		}
	}
	return ""
}

func extractMatcher(obj map[string]any) *string {
	m, ok := obj["matcher"].(string)
	if !ok {
		return nil
	}
	m = strings.TrimSpace(m)
	if m == "" || m == "*" {
		return nil
	}
	return &m
}

func extractTimeout(kind harness.Kind, obj map[string]any) *uint64 {
	if kind == harness.HarnessCopilot {
		if n, ok := jsonUint64(obj["timeoutSec"]); ok && n > 0 {
			return &n
		}
	}
	n, ok := jsonUint64(obj["timeout"])
	if !ok || n == 0 {
		return nil
	}
	return &n
}

func jsonUint64(v any) (uint64, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f > float64(^uint64(0)) {
		return 0, false
	}
	return uint64(f), true
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func slugifyName(raw string) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(raw) {
		switch {
		case isASCIIAlphaNum(r):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == ' ' || unicode.IsPunct(r):
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}
