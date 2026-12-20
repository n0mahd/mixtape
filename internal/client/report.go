package client

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/cookies"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	corecookies "github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// BuildHarnessReports scans all harnesses on home and produces bounded,
// secret-free HarnessReport entries for POST /api/report.
func BuildHarnessReports(home, sourcesDir string, managedRoots []string, mcpNotes MCPNotes) []catalog.HarnessReport {
	knowledgeDir := filepath.Join(sourcesDir, "knowledge")
	unpinned := store.UnpinnedForHub(knowledgeDir)
	keep := catalog.Keep{}

	outsideSubagents := store.OutsideSubagents(home, knowledgeDir, keep)
	outsideInsts := store.ScanOutsideInstructions(store.Sources{Home: home, Knowledge: knowledgeDir}, keep)
	outsideMCP := store.ScanOutsideMCP(home, unpinned, keep)

	layouts := harness.Layouts()
	reports := make([]catalog.HarnessReport, 0, len(layouts))
	for _, l := range layouts {
		coreKind := toCoreHarness(l.Kind)
		present := isHarnessPresent(home, l)
		rep := catalog.HarnessReport{
			Kind:         coreKind,
			Present:      present,
			Instructions: "missing",
		}
		if !present {
			reports = append(reports, rep)
			continue
		}

		// Count managed vs outside vs broken skills in this harness's skill dirs.
		// Built-in skills (e.g. mixtape, dream) are managed by mxtp but excluded
		// from both skills_from_mixtape and skills_outside (matching Rust report.rs).
		builtinDir := NewPaths(home).BuiltinSkills
		seenNames := make(map[string]struct{})
		for _, relDir := range l.SkillDirs {
			absDir := filepath.Join(home, filepath.FromSlash(relDir))
			entries, err := os.ReadDir(absDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				if _, dup := seenNames[name]; dup {
					continue
				}
				seenNames[name] = struct{}{}
				full := filepath.Join(absDir, name)
				info, lerr := os.Lstat(full)
				if lerr != nil {
					continue
				}
				if info.Mode()&fs.ModeSymlink != 0 {
					target, rlErr := os.Readlink(full)
					if rlErr != nil {
						rep.Broken++
						continue
					}
					resolved := target
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(absDir, target)
					}
					if _, statErr := os.Stat(resolved); statErr != nil {
						rep.Broken++
					} else if isUnderAnyRoot(resolved, []string{builtinDir}) {
						// Built-in skill: neither owner skill from Mixtape nor outside.
					} else if isUnderAnyRoot(resolved, managedRoots) {
						rep.SkillsFromMixtape++
					} else {
						rep.SkillsOutside++
					}
				} else if name == harness.ClaudePluginName && l.Kind == harness.HarnessClaudeCode {
					// Mixtape's own MCP plugin folder under ~/.claude/skills/mixtape-mcp.
				} else {
					rep.SkillsOutside++
				}
			}
		}

		if l.HasHookConfig {
			hookPath := HookFileFor(l.Kind, filepath.Join(home, filepath.FromSlash(l.HookConfig)))
			rep.HooksManaged = countManagedHooks(l.Kind, hookPath)
		}
		for _, relDir := range l.AgentDirs {
			rep.AgentsFromMixtape += countLinkedAgents(filepath.Join(home, filepath.FromSlash(relDir)), sourcesDir)
		}

		// Instruction link status.
		for _, rel := range l.InstructionFiles {
			abs := filepath.Join(home, filepath.FromSlash(rel))
			cur := readInstructionFile(abs)
			switch cur.Kind {
			case harness.InstructionMissing:
				// keep "missing"
			case harness.InstructionLink:
				resolved := cur.Target
				if !filepath.IsAbs(resolved) {
					resolved = filepath.Join(filepath.Dir(abs), resolved)
				}
				if isUnderAnyRoot(resolved, managedRoots) {
					rep.Instructions = "linked"
				} else {
					rep.Instructions = "separate"
				}
			case harness.InstructionRegular:
				if strings.Contains(cur.Text, "@") && strings.Contains(cur.Text, "AGENTS.md") {
					rep.Instructions = "imports"
				} else {
					rep.Instructions = "separate"
				}
			}
			if rep.Instructions != "missing" {
				break
			}
		}

		// Outside instructions for this harness.
		for _, oi := range outsideInsts {
			if oi.Kind != coreKind {
				continue
			}
			if len(rep.InstructionsOutside) >= catalog.MaxOutsideInstructionsPerHarness {
				break
			}
			lines := uint32(strings.Count(oi.OwnText, "\n")) //nolint:gosec // bounded
			if oi.OwnText != "" {
				lines++
			}
			if clean, ok := catalog.SanitizeOutsideInstruction(catalog.OutsideInstructionSummary{
				Shown: oi.Shown,
				Lines: lines,
				Bytes: uint32(oi.Size), //nolint:gosec // bounded
			}); ok {
				rep.InstructionsOutside = append(rep.InstructionsOutside, clean)
			}
		}

		// Outside subagents for this harness.
		for _, oa := range outsideSubagents {
			if oa.Kind != coreKind {
				continue
			}
			if len(rep.SubagentsOutside) >= catalog.MaxOutsideSubagentsPerHarness {
				break
			}
			if clean, ok := catalog.SanitizeOutsideSubagent(catalog.OutsideSubagentSummary{
				Name:        oa.Name,
				Shown:       oa.Shown,
				Description: oa.Description,
				Format:      defFormatName(oa.Format),
				HasSecret:   oa.HasSecret,
			}); ok {
				rep.SubagentsOutside = append(rep.SubagentsOutside, clean)
			}
		}

		// MCP servers written & by hand.
		if written := mcpNotes.Written[coreKind]; len(written) > 0 {
			rep.MCPFromMixtape = uint32(len(written)) //nolint:gosec // bounded
			rep.MCPServers = slices.Clone(written)
		}
		if byHand := mcpNotes.ByHand[coreKind]; len(byHand) > 0 {
			rep.MCPByHand = slices.Clone(byHand)
		}
		for _, om := range outsideMCP {
			if om.Kind != coreKind {
				continue
			}
			if len(rep.MCPOutside) >= catalog.MaxOutsideMCPPerHarness {
				break
			}
			var urlPtr *string
			if om.HasURL {
				u := om.URL
				urlPtr = &u
			}
			notice := store.OutsideMCPCleanupNotice(om.Kind, om.File)
			var noticePtr *string
			if notice != "" {
				noticePtr = &notice
			}
			if clean, ok := catalog.SanitizeOutsideMCP(catalog.OutsideMCPReport{
				Key:           om.Key,
				Name:          om.Name,
				Transport:     om.Transport,
				Command:       om.Command,
				Args:          om.Args,
				Env:           om.Env,
				URL:           urlPtr,
				HasSecrets:    om.KeyHeld,
				SecretEnvKeys: om.SecretKeys,
				Config:        om.Shown,
				CleanupNotice: noticePtr,
			}); ok {
				rep.MCPOutside = append(rep.MCPOutside, clean)
			}
		}

		reports = append(reports, rep)
	}
	return reports
}

// BuildOutsideSkills scans unmanaged skills across home and returns sanitized summaries.
func BuildOutsideSkills(home string, managedRoots []string) []catalog.OutsideSkill {
	var out []catalog.OutsideSkill
	seen := make(map[string]struct{})
	for _, l := range harness.Layouts() {
		if !isHarnessPresent(home, l) {
			continue
		}
		coreKind := toCoreHarness(l.Kind)
		for _, relDir := range l.SkillDirs {
			absDir := filepath.Join(home, filepath.FromSlash(relDir))
			entries, err := os.ReadDir(absDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				full := filepath.Join(absDir, name)
				shown := DisplayPath(home, full)
				if _, dup := seen[shown]; dup {
					continue
				}
				info, lerr := os.Lstat(full)
				if lerr != nil {
					continue
				}
				var kind catalog.OutsideKind
				var targetPtr *string
				if info.Mode()&fs.ModeSymlink != 0 {
					target, rlErr := os.Readlink(full)
					if rlErr != nil {
						continue
					}
					resolved := target
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(absDir, target)
					}
					if isUnderAnyRoot(resolved, managedRoots) {
						continue
					}
					if _, statErr := os.Stat(resolved); statErr != nil {
						kind = catalog.OutsideBroken
					} else {
						kind = catalog.OutsideLink
					}
					t := target
					targetPtr = &t
				} else if info.IsDir() {
					if name == harness.ClaudePluginName && relDir == ".claude/skills" {
						continue
					}
					kind = catalog.OutsideFolder
				} else {
					continue
				}
				seen[shown] = struct{}{}
				desc := ""
				hasSecret := false
				if kind != catalog.OutsideBroken {
					if raw, rErr := safefs.ReadBoundedRegular(filepath.Join(full, "SKILL.md"), 256*1024); rErr == nil {
						text := string(raw)
						if _, found := secret.FirstLine(text); found {
							hasSecret = true
						} else if fm, fmErr := store.ParseSkillFrontmatter(text); fmErr == nil {
							desc = fm.Description
						}
					}
				}
				if clean, ok := catalog.SanitizeOutsideSkill(catalog.OutsideSkill{
					Name:        name,
					Path:        shown,
					Kind:        kind,
					Target:      targetPtr,
					Description: desc,
					Agents:      []kernel.HarnessKind{coreKind},
					HasSecret:   hasSecret,
				}); ok {
					out = append(out, clean)
					if len(out) >= catalog.MaxOutsideSkills {
						return out
					}
				}
			}
		}
	}
	return out
}

// BuildDiscoveredCookieDomains runs read-only, zero-decryption browser domain
// discovery when local cookie source consent is enabled.
func BuildDiscoveredCookieDomains(home string, cfg Config) []corecookies.DiscoveredCookieDomain {
	if !cfg.Cookies.Source {
		return nil
	}
	osKind := cookies.OSLinux
	if runtime.GOOS == "darwin" {
		osKind = cookies.OSMacOS
	}
	var blocked []string
	if host, ok := cookies.HubHost(cfg.Hub); ok {
		blocked = append(blocked, host)
	}
	found := cookies.DiscoverDomains(home, osKind, blocked)
	if len(found) == 0 {
		return nil
	}
	out := make([]corecookies.DiscoveredCookieDomain, 0, len(found))
	for _, d := range found {
		browsers := make([]corecookies.Browser, 0, len(d.Browsers))
		for _, b := range d.Browsers {
			if parsed, ok := corecookies.BrowserFromSlug(string(b)); ok {
				browsers = append(browsers, parsed)
			}
		}
		out = append(out, corecookies.DiscoveredCookieDomain{
			Domain:   d.Domain,
			Browsers: browsers,
		})
	}
	return corecookies.SanitizeDiscoveredCookieDomains(out)
}

func defFormatName(f harness.DefFormat) string {
	switch f {
	case harness.DefFormatClaude:
		return "claude"
	case harness.DefFormatOpenCode:
		return "opencode"
	case harness.DefFormatCodex:
		return "codex"
	default:
		return ""
	}
}

// IsT3OverlayEnabledReport reports whether the T3 overlay is opted in on this machine.
func IsT3OverlayEnabledReport(paths Paths) bool {
	t3, err := LoadT3Config(paths.Config)
	if err == nil && t3.Overlay {
		return true
	}
	return overlay.IsHerdrOverlayEnabled(paths.OverlayPaths())
}

// BuildProposalForKey constructs a NewProposal for an outside item identified by its KeepKey.
func BuildProposalForKey(paths Paths, key string) (catalog.NewProposal, error) {
	managed := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	if cfg, err := LoadConfig(paths.Config); err == nil {
		managed = append(managed, cfg.AdoptRoots(paths.Home)...)
	}
	outside := BuildOutsideSkills(paths.Home, managed)
	for _, sk := range outside {
		if sk.Key != key {
			continue
		}
		if sk.Blocked != nil && *sk.Blocked != "" {
			return catalog.NewProposal{}, fmt.Errorf("%s cannot be brought in: %s", sk.Name, *sk.Blocked)
		}
		absDir, ok := expandHome(paths.Home, sk.Path)
		if !ok {
			return catalog.NewProposal{}, fmt.Errorf("cannot resolve %s", sk.Path)
		}
		tree, err := store.ReadTree(absDir)
		if err != nil {
			return catalog.NewProposal{}, err
		}
		files := make([]catalog.ProposalFile, 0, len(tree.Files))
		sizes := make([]int, 0, len(tree.Files))
		h := sha256.New()
		for _, item := range tree.Files {
			files = append(files, catalog.ProposalFile{
				Path:       item.Rel,
				Content:    base64.StdEncoding.EncodeToString(item.Bytes),
				Executable: item.Executable,
			})
			sizes = append(sizes, len(item.Bytes))
			if _, wErr := h.Write([]byte(item.Rel)); wErr != nil {
				_ = wErr
			}
			if _, wErr := h.Write(item.Bytes); wErr != nil {
				_ = wErr
			}
		}
		propKey := hex.EncodeToString(h.Sum(nil))[:32]
		slug, slugErr := kernel.NewSlug(sk.Name)
		if slugErr != nil {
			return catalog.NewProposal{}, slugErr
		}
		prop := catalog.NewProposal{
			Key:   propKey,
			Kind:  catalog.ProposalSkill,
			Name:  slug.String(),
			Files: files,
			Found: sk.Path,
		}
		if chkErr := catalog.CheckProposal(prop, sizes); chkErr != nil {
			return catalog.NewProposal{}, chkErr
		}
		return prop, nil
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func resolveExistingPrefix(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, filepath.Clean(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

func hasCaseFoldedPathPrefix(path, prefix string) bool {
	cp := strings.ToLower(filepath.Clean(path))
	cpre := strings.ToLower(filepath.Clean(prefix))
	if cp == cpre {
		return true
	}
	if cpre == string(filepath.Separator) {
		return strings.HasPrefix(cp, cpre)
	}
	return strings.HasPrefix(cp, cpre+string(filepath.Separator))
}

func isUnderAnyRoot(path string, roots []string) bool {
	clean := filepath.Clean(path)
	resolved := resolveExistingPrefix(clean)
	for _, r := range roots {
		if r == "" {
			continue
		}
		cleanRoot := filepath.Clean(r)
		resolvedRoot := resolveExistingPrefix(cleanRoot)
		if hasCaseFoldedPathPrefix(clean, cleanRoot) ||
			hasCaseFoldedPathPrefix(resolved, cleanRoot) ||
			hasCaseFoldedPathPrefix(clean, resolvedRoot) ||
			hasCaseFoldedPathPrefix(resolved, resolvedRoot) {
			return true
		}
	}
	return false
}

func countManagedHooks(kind harness.Kind, hookPath string) uint32 {
	raw, err := safefs.ReadBoundedRegular(hookPath, 1024*1024)
	if err != nil {
		return 0
	}
	val, err := harness.JSONCToValue(string(raw))
	if err != nil || val == nil {
		return 0
	}
	obj, ok := val.AsObject()
	if !ok {
		return 0
	}
	if kind == harness.HarnessAntigravity {
		var n uint32
		for _, m := range obj.Members {
			if strings.HasPrefix(m.Key, harness.AntigravityPrefix) {
				n++
			}
		}
		return n
	}
	hooksObj, ok := obj.Get("hooks").AsObject()
	if !ok {
		return 0
	}
	var n uint32
	for _, ev := range hooksObj.Members {
		arr, okA := ev.Value.AsArray()
		if !okA {
			continue
		}
		for _, item := range arr {
			itemObj, okI := item.AsObject()
			if !okI {
				continue
			}
			if sub, okSub := itemObj.Get("hooks").AsArray(); okSub {
				for _, h := range sub {
					if hObj, okH := h.AsObject(); okH {
						if cmd, okC := hObj.Get("command").AsString(); okC {
							if _, managed := harness.HookManagedName(cmd); managed {
								n++
							}
						}
					}
				}
			} else if cmd, okC := itemObj.Get("command").AsString(); okC {
				if _, managed := harness.HookManagedName(cmd); managed {
					n++
				}
			}
		}
	}
	return n
}

func countLinkedAgents(dir, sourcesDir string) uint32 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n uint32
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		if _, statErr := os.Stat(full); statErr != nil {
			continue
		}
		target, rlErr := os.Readlink(full)
		if rlErr != nil {
			continue
		}
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, target)
		}
		if isUnderAnyRoot(resolved, []string{sourcesDir}) {
			n++
		}
	}
	return n
}
