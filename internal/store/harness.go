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

	// T3AntigravityProvidersRel is the home-relative directory holding T3 Code's
	// isolated Antigravity profiles.
	T3AntigravityProvidersRel = ".t3/userdata/providers/antigravity"

	maxHookFileBytes = 512 * 1024
)

// T3AntigravityConfigDirs returns the sorted list of T3 Code isolated Antigravity
// config directories under home (e.g. ~/.t3/userdata/providers/antigravity/<hash>/config),
// bounded to MaxT3AntigravityProfiles and refusing symlinks at every ancestor and segment.
func T3AntigravityConfigDirs(home string) []string {
	providers := filepath.Join(home, filepath.FromSlash(T3AntigravityProvidersRel))
	ok, err := checkNoSymlinksUnder(home, providers, false)
	if err != nil || !ok {
		return nil
	}
	entries, err := os.ReadDir(providers)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !isSafeProfileName(name) {
			continue
		}
		profilePath := filepath.Join(providers, name)
		fi, err := os.Lstat(profilePath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > MaxT3AntigravityProfiles {
		names = names[:MaxT3AntigravityProfiles]
	}

	var out []string
	for _, name := range names {
		cfg := filepath.Join(providers, name, "config")
		if VerifyT3AntigravityConfigDir(home, cfg) {
			out = append(out, cfg)
		}
	}
	return out
}

// VerifyT3AntigravityConfigDir reports whether cfg is an existing real directory
// directly at ~/.t3/userdata/providers/antigravity/<profile>/config with no symlinks
// along the path from home.
func VerifyT3AntigravityConfigDir(home, cfg string) bool {
	rel, err := filepath.Rel(home, cfg)
	if err != nil {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	prefix := strings.Split(T3AntigravityProvidersRel, "/")
	if len(parts) != len(prefix)+2 {
		return false
	}
	for i, seg := range prefix {
		if parts[i] != seg {
			return false
		}
	}
	if !isSafeProfileName(parts[len(prefix)]) || parts[len(prefix)+1] != "config" {
		return false
	}
	ok, err := checkNoSymlinksUnder(home, cfg, false)
	if err != nil || !ok {
		return false
	}
	fi, err := os.Lstat(cfg)
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.IsDir()
}

func isSafeProfileName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 128 {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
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
	globalAgents := filepath.Join(srcs.Knowledge, "AGENTS.md")
	layouts := harness.Layouts()
	views := make([]catalog.HarnessView, 0, len(layouts))
	for _, layout := range layouts {
		present := IsHarnessPresent(srcs.Home, layout)
		var skillDirs []catalog.SkillDir
		for _, rel := range layout.SkillDirs {
			full := filepath.Join(srcs.Home, filepath.FromSlash(rel))
			skillDirs = append(skillDirs, scanSkillDir(full, srcs.Display(full), srcs))
		}
		var instructions []catalog.InstructionView
		for _, rel := range layout.InstructionFiles {
			full := filepath.Join(srcs.Home, filepath.FromSlash(rel))
			instructions = append(instructions, catalog.InstructionView{
				Path: srcs.Display(full),
				Link: inspectInstructionFile(full, globalAgents, srcs.Home),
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

func scanSkillDir(dir, display string, srcs Sources) catalog.SkillDir {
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
	knowledgeSkills := filepath.Join(srcs.Knowledge, "skills")
	if canonKS, err := filepath.EvalSymlinks(knowledgeSkills); err == nil {
		knowledgeSkills = canonKS
	}
	if rel, ok := directChildRel(knowledgeSkills, canon); ok {
		if slug, err := kernel.NewSlug(rel); err == nil {
			return catalog.PrivateHome(), slug, true
		}
	}
	if srcs.PublicSkills != "" {
		pub := srcs.PublicSkills
		if canonPub, err := filepath.EvalSymlinks(pub); err == nil {
			pub = canonPub
		}
		if rel, ok := directChildRel(pub, canon); ok {
			if slug, err := kernel.NewSlug(rel); err == nil {
				return catalog.PublicHome(), slug, true
			}
		}
	}
	for _, proj := range srcs.Projects {
		for _, sub := range []string{"skills", ".agents/skills", ".claude/skills"} {
			root := filepath.Join(proj.Root, filepath.FromSlash(sub))
			if canonRoot, err := filepath.EvalSymlinks(root); err == nil {
				root = canonRoot
			}
			if rel, ok := directChildRel(root, canon); ok {
				if slug, err := kernel.NewSlug(rel); err == nil {
					return catalog.ProjectHome(proj.Name), slug, true
				}
			}
		}
	}
	return catalog.SkillHome{}, "", false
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
	return false
}

func inspectInstructionFile(path, globalAgents, home string) catalog.InstructionLink {
	fi, err := os.Lstat(path)
	if err != nil {
		return catalog.InstructionMissing
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if SymlinkPointsToGlobal(path, globalAgents) {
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
		if harness.IsMixtapeImport(line, globalAgents, nil, dir, home) {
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

// scanHarnessHooks reads hooks from one harness's hook config path (JSON file or
// folder for Grok/Copilot).
func scanHarnessHooks(kind harness.Kind, path string) []catalog.FoundHook {
	switch kind {
	case harness.HarnessGrok, harness.HarnessCopilot:
		return scanHookDir(kind, path)
	case harness.HarnessClaudeCode, harness.HarnessCodex, harness.HarnessAntigravity, harness.HarnessGemini:
		data, ok := readHookFileBounded(path)
		if !ok {
			return nil
		}
		return parseHooksJSON(kind, data)
	case harness.HarnessOpenCode, harness.HarnessPi, harness.HarnessAmp, harness.HarnessMuse,
		harness.HarnessCursor, harness.HarnessKiro, harness.HarnessT3, harness.HarnessHerdr,
		harness.HarnessClaudeDesktop:
		return nil
	}
	return nil
}

func scanHookDir(kind harness.Kind, dir string) []catalog.FoundHook {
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
		// Nested matcher group format (Claude Code, Codex, Gemini, Grok, Antigravity tool events).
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
	if kind == harness.HarnessGemini {
		// Gemini stores hook timeouts in milliseconds; round up to whole seconds.
		secs := (n + 999) / 1000
		if secs == 0 {
			return nil
		}
		return &secs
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
