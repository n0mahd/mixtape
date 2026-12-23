package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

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
	outsideHooks := store.ScanOutsideHooks(store.Sources{Home: home, Knowledge: knowledgeDir}, keep, "")
	outsideMCP := store.ScanOutsideMCP(home, unpinned, keep)

	layouts := harness.Layouts()
	reports := make([]catalog.HarnessReport, 0, len(layouts))
	for _, l := range layouts {
		coreKind := toCoreHarness(l.Kind)
		present := isHarnessPresent(home, l)
		instStatus := "missing"
		if len(l.InstructionFiles) == 0 {
			instStatus = "none"
		}
		rep := catalog.HarnessReport{
			Kind:         coreKind,
			Present:      present,
			Instructions: instStatus,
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
			rep.HooksManaged = countManagedHooks(home, l.Kind, hookPath)
		}
		for _, oh := range outsideHooks {
			if oh.Kind != coreKind || oh.Kept {
				continue
			}
			if len(rep.HooksOutside) >= catalog.MaxOutsideHooksPerHarness {
				break
			}
			var toolOwner *string
			if tool, ok := oh.ToolOwner(); ok {
				toolOwner = &tool
			}
			var blocked *string
			if hard := oh.HardBlocked(); hard != "" {
				blocked = &hard
			} else if catalog.CommandHoldsSecret(oh.Command) {
				b := "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first"
				blocked = &b
			}
			rep.HooksOutside = append(rep.HooksOutside, catalog.SanitizeOutsideHook(catalog.OutsideHookSummary{
				Key:       oh.Key,
				Event:     oh.Event,
				Matcher:   oh.Matcher,
				Command:   catalog.RedactHookCommand(oh.Command),
				Config:    oh.Config,
				Name:      oh.Name,
				Timeout:   oh.Timeout,
				ToolOwner: toolOwner,
				Blocked:   blocked,
			}))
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
			var blockedPtr *string
			if oi.Blocked != "" {
				b := oi.Blocked
				blockedPtr = &b
			}
			if clean, ok := catalog.SanitizeOutsideInstruction(catalog.OutsideInstructionSummary{
				Key:           oi.Key,
				Shown:         oi.Shown,
				ImportsGlobal: oi.ImportsGlobal,
				Lines:         oi.Lines,
				Bytes:         uint32(oi.Size), //nolint:gosec // bounded
				HasSecret:     oi.HasSecret,
				Blocked:       blockedPtr,
			}); ok {
				rep.InstructionsOutside = append(rep.InstructionsOutside, clean)
			}
		}

		// Outside subagents for this harness.
		for _, oa := range outsideSubagents {
			if oa.Kind != coreKind || oa.State.Kind == store.SubagentStateSame {
				continue
			}
			if len(rep.SubagentsOutside) >= catalog.MaxOutsideSubagentsPerHarness {
				break
			}
			var blockedPtr *string
			if oa.State.Kind == store.SubagentStateBlocked && oa.State.Reason != "" {
				b := oa.State.Reason
				blockedPtr = &b
			}
			if clean, ok := catalog.SanitizeOutsideSubagent(catalog.OutsideSubagentSummary{
				Key:         oa.Key,
				Name:        oa.Name,
				Shown:       oa.Shown,
				Description: oa.Description,
				Format:      defFormatName(oa.Format),
				HasSecret:   oa.HasSecret,
				Blocked:     blockedPtr,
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
			target := ""
			if om.Remote {
				target = om.URL
			} else {
				parts := strings.Split(om.Shown, " ")
				for i, p := range parts {
					parts[i] = homeRelativeValue(p, home)
				}
				target = strings.Join(parts, " ")
			}
			var cmd string
			var args []string
			var env map[string]string
			if !om.KeyHeld && !om.Remote {
				cmd = homeRelativeValue(om.Command, home)
				if len(om.Args) > 0 {
					args = make([]string, len(om.Args))
					for i, a := range om.Args {
						args[i] = homeRelativeValue(a, home)
					}
				}
				if len(om.Env) > 0 {
					env = make(map[string]string, len(om.Env))
					for k, v := range om.Env {
						env[k] = homeRelativeValue(v, home)
					}
				}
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
				Target:        target,
				Command:       cmd,
				Args:          args,
				Env:           env,
				URL:           urlPtr,
				HasSecrets:    om.KeyHeld,
				SecretEnvKeys: om.SecretKeys,
				Config:        om.File,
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
	out := make([]catalog.OutsideSkill, 0)
	seen := make(map[string]int)
	canonHome := home
	if resolvedHome, err := filepath.EvalSymlinks(home); err == nil {
		canonHome = resolvedHome
	}
	rules := store.DefaultRules()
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
				if relDir == ".claude/skills" && (name == harness.ClaudePluginName || store.IsClaudeNonSkillDir(name)) {
					continue
				}
				full := filepath.Join(absDir, name)
				shown := DisplayPath(home, full)
				if idx, dup := seen[shown]; dup {
					if !slices.Contains(out[idx].Agents, coreKind) {
						out[idx].Agents = append(out[idx].Agents, coreKind)
					}
					continue
				}
				info, lerr := os.Lstat(full)
				if lerr != nil {
					continue
				}
				key := catalog.KeepKey(catalog.KeepSkill, shown)
				var kind catalog.OutsideKind
				var targetPtr *string
				var toolOwnerPtr *string
				var digestPtr *string
				var blockedPtr *string
				desc := ""
				hasSecret := false
				if info.Mode()&fs.ModeSymlink != 0 {
					target, rlErr := os.Readlink(full)
					if rlErr != nil {
						continue
					}
					t := DisplayPath(home, target)
					targetPtr = &t
					resolved := target
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(absDir, target)
					}
					canon, evalErr := filepath.EvalSymlinks(resolved)
					if evalErr != nil {
						kind = catalog.OutsideBroken
						b := "Broken link"
						blockedPtr = &b
					} else if isUnderAnyRoot(canon, managedRoots) {
						continue
					} else if st, statErr := os.Stat(canon); statErr != nil || !st.IsDir() {
						continue
					} else {
						kind = catalog.OutsideLink
						place := store.PlaceOf(canonHome, rules, canon)
						if place.Kind == store.PlaceClaudePlugin || place.Kind == store.PlaceCodexSystem {
							continue
						}
						if place.Kind == store.PlaceTool {
							tName := store.FormatToolName(place.Tool)
							if tName == "" {
								tName = "a tool"
							}
							toolOwnerPtr = &tName
						}
						if insp, iErr := store.InspectSkillTree(canon); iErr == nil {
							desc = insp.Description
							hasSecret = insp.HasSecret
							if d := insp.Tree.Digest(); d != "" {
								digestPtr = &d
							}
							if insp.Blocked != "" {
								b := insp.Blocked
								blockedPtr = &b
							}
						}
					}
				} else if info.IsDir() {
					kind = catalog.OutsideFolder
					if symErr := safefs.CheckNoSymlinksAlong(full); symErr != nil {
						b := "It sits behind a symlink; Mixtape only reads regular folders"
						blockedPtr = &b
					} else if insp, iErr := store.InspectSkillTree(full); iErr == nil {
						desc = insp.Description
						hasSecret = insp.HasSecret
						if d := insp.Tree.Digest(); d != "" {
							digestPtr = &d
						}
						if insp.Blocked != "" {
							b := insp.Blocked
							blockedPtr = &b
						}
					}
				} else {
					continue
				}
				if clean, ok := catalog.SanitizeOutsideSkill(catalog.OutsideSkill{
					Name:        name,
					Path:        shown,
					Kind:        kind,
					Target:      targetPtr,
					Digest:      digestPtr,
					Key:         key,
					Description: desc,
					Agents:      []kernel.HarnessKind{coreKind},
					ToolOwner:   toolOwnerPtr,
					HasSecret:   hasSecret,
					Blocked:     blockedPtr,
				}); ok {
					seen[shown] = len(out)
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
// Supports outside skills (`skill:`), instructions (`instruction:`), memory notes (`memory:`),
// hooks (`hook:`), subagents (`subagent:` / `agent:`), and provides hub-import guidance for
// outside MCP servers (`mcp:`).
func BuildProposalForKey(paths Paths, key string) (catalog.NewProposal, error) {
	cfg, cfgErr := LoadConfig(paths.Config)
	machine := ""
	if cfgErr == nil {
		machine = cfg.Machine
	}
	knowledgeDir := filepath.Join(paths.Sources, "knowledge")
	var keep catalog.Keep
	if pl, _, pErr := store.ReadPlacements(knowledgeDir); pErr == nil {
		keep = pl.Keep
	}
	srcs := store.Sources{
		Home:      paths.Home,
		Knowledge: knowledgeDir,
	}

	switch {
	case strings.HasPrefix(key, "skill:"):
		return buildSkillProposalForKey(paths, cfg, cfgErr, keep, machine, key)
	case strings.HasPrefix(key, "instruction:"):
		return buildInstructionProposalForKey(srcs, keep, machine, key)
	case strings.HasPrefix(key, "memory:"):
		return buildMemoryProposalForKey(paths, cfg, cfgErr, keep, knowledgeDir, key)
	case strings.HasPrefix(key, "hook:"):
		return buildHookProposalForKey(srcs, keep, machine, cfgErr, key)
	case strings.HasPrefix(key, "subagent:"), strings.HasPrefix(key, "agent:"):
		return buildSubagentProposalForKey(paths.Home, knowledgeDir, keep, machine, key)
	case strings.HasPrefix(key, "mcp:"):
		return buildMCPProposalErrorForKey(paths.Home, knowledgeDir, keep, key)
	default:
		return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
	}
}

func buildSkillProposalForKey(paths Paths, cfg Config, cfgErr error, keep catalog.Keep, machine, key string) (catalog.NewProposal, error) {
	managed := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	if cfgErr == nil {
		managed = append(managed, cfg.AdoptRoots(paths.Home)...)
	}
	outside := BuildOutsideSkills(paths.Home, managed)
	for _, sk := range outside {
		if sk.Key != key {
			continue
		}
		if keep.Keeps(catalog.KeepSkill, sk.Path) || (machine != "" && keep.KeepsRemote(catalog.KeepSkill, machine, sk.Path)) {
			return catalog.NewProposal{}, fmt.Errorf("%s is already in Mixtape or left outside", sk.Name)
		}
		if sk.Blocked != nil && *sk.Blocked != "" {
			return catalog.NewProposal{}, fmt.Errorf("%s cannot be brought in: %s", sk.Name, *sk.Blocked)
		}
		absDir, ok := expandHome(paths.Home, sk.Path)
		if !ok {
			return catalog.NewProposal{}, fmt.Errorf("cannot resolve %s", sk.Path)
		}
		var readDir string
		switch sk.Kind {
		case catalog.OutsideLink:
			canonHome, homeErr := filepath.EvalSymlinks(paths.Home)
			if homeErr != nil {
				canonHome = filepath.Clean(paths.Home)
			}
			canonTarget, evalErr := filepath.EvalSymlinks(absDir)
			if evalErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("cannot resolve %s: %w", sk.Path, evalErr)
			}
			if !isStrictlyWithinDir(canonTarget, canonHome) {
				return catalog.NewProposal{}, errors.New("skills can only be brought in from your home folder")
			}
			readDir = canonTarget
		case catalog.OutsideFolder:
			if symErr := safefs.CheckNoSymlinksAlong(absDir); symErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("%s sits behind a symlink; Mixtape only reads regular folders", sk.Path)
			}
			readDir = absDir
		case catalog.OutsideBroken:
			return catalog.NewProposal{}, fmt.Errorf("%s is a broken link, so it cannot be brought in", sk.Name)
		default:
			return catalog.NewProposal{}, fmt.Errorf("%s cannot be brought in", sk.Name)
		}
		if sk.ToolOwner != nil {
			owner := *sk.ToolOwner
			if owner == "" {
				owner = "a tool"
			}
			return catalog.NewProposal{}, fmt.Errorf("%s is owned by %s, so it cannot be brought in", sk.Name, owner)
		}
		tree, err := store.ReadTree(readDir)
		if err != nil {
			return catalog.NewProposal{}, err
		}
		if len(tree.Skipped) > 0 {
			return catalog.NewProposal{}, fmt.Errorf("%s contains symlinks or special files (%s), so it cannot be brought in", sk.Name, strings.Join(tree.Skipped, ", "))
		}
		files := make([]catalog.ProposalFile, 0, len(tree.Files))
		sizes := make([]int, 0, len(tree.Files))
		h := sha256.New()
		for _, item := range tree.Files {
			// Hidden files (.env, tool settings) stay on this machine.
			relSlash := filepath.ToSlash(item.Rel)
			hidden := false
			for _, seg := range strings.Split(relSlash, "/") {
				if strings.HasPrefix(seg, ".") {
					hidden = true
					break
				}
			}
			if hidden {
				continue
			}
			if utf8.Valid(item.Bytes) {
				if line, found := secret.FirstLine(string(item.Bytes)); found {
					return catalog.NewProposal{}, fmt.Errorf("%s/%s looks like it holds a key (line %d), so it stays on this machine; take the key out first", sk.Name, relSlash, line)
				}
			}
			files = append(files, catalog.ProposalFile{
				Path:       relSlash,
				Content:    base64.StdEncoding.EncodeToString(item.Bytes),
				Executable: item.Executable,
			})
			sizes = append(sizes, len(item.Bytes))
			if _, wErr := h.Write([]byte(relSlash)); wErr != nil {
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
			Found: cleanProposalFound(sk.Path),
		}
		if chkErr := catalog.CheckProposal(prop, sizes); chkErr != nil {
			return catalog.NewProposal{}, chkErr
		}
		return prop, nil
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func buildInstructionProposalForKey(srcs store.Sources, keep catalog.Keep, machine, key string) (catalog.NewProposal, error) {
	items := store.ScanOutsideInstructionsForMachine(srcs, keep, machine)
	for _, item := range items {
		if item.Key != key {
			continue
		}
		return proposalForInstruction(item, srcs)
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func buildMemoryProposalForKey(paths Paths, cfg Config, cfgErr error, keep catalog.Keep, knowledgeDir, key string) (catalog.NewProposal, error) {
	var projects []store.Project
	if cfgErr == nil {
		if st, stErr := LoadState(paths.State); stErr == nil && len(st.LastProjects) > 0 {
			for _, co := range DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), st.LastProjects) {
				slug, slugErr := kernel.NewSlug(co.Name)
				if slugErr != nil {
					continue
				}
				projects = append(projects, store.Project{Name: slug, Root: co.Dir})
			}
		}
	}
	srcs := store.Sources{
		Home:      paths.Home,
		Knowledge: knowledgeDir,
		Projects:  projects,
	}
	machine := ""
	if cfgErr == nil {
		machine = cfg.Machine
	}
	projGroups, strayGroups := store.OutsideMemoryForMachine(srcs, keep, machine)
	for _, group := range projGroups {
		if group.Kept {
			continue
		}
		folderKey := filepath.Base(filepath.Dir(group.Dir))
		for _, file := range group.Files {
			noteShown := group.Shown + "/" + file
			if keep.Keeps(catalog.KeepMemory, noteShown) || (machine != "" && keep.KeepsRemote(catalog.KeepMemory, machine, noteShown)) {
				continue
			}
			if catalog.KeepKey(catalog.KeepMemory, noteShown) != key {
				continue
			}
			full := filepath.Join(group.Dir, file)
			if symErr := safefs.CheckNoSymlinksAlong(full); symErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("%s sits behind a symlink; Mixtape only reads regular files", noteShown)
			}
			raw, rErr := safefs.ReadBoundedRegular(full, maxMemoryNoteBytes)
			if rErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("can't read %s: %w", noteShown, rErr)
			}
			return proposalForMemoryNote(foundMemoryNote{
				project:   group.Project,
				folderKey: folderKey,
				file:      file,
				bytes:     raw,
				shown:     noteShown,
			})
		}
	}
	for _, stray := range strayGroups {
		if stray.Kept {
			continue
		}
		folderKey := filepath.Base(filepath.Dir(stray.Dir))
		for _, file := range stray.Files {
			noteShown := stray.Shown + "/" + file
			if keep.Keeps(catalog.KeepMemory, noteShown) || (machine != "" && keep.KeepsRemote(catalog.KeepMemory, machine, noteShown)) {
				continue
			}
			if catalog.KeepKey(catalog.KeepMemory, noteShown) != key {
				continue
			}
			full := filepath.Join(stray.Dir, file)
			if symErr := safefs.CheckNoSymlinksAlong(full); symErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("%s sits behind a symlink; Mixtape only reads regular files", noteShown)
			}
			raw, rErr := safefs.ReadBoundedRegular(full, maxMemoryNoteBytes)
			if rErr != nil {
				return catalog.NewProposal{}, fmt.Errorf("can't read %s: %w", noteShown, rErr)
			}
			return proposalForMemoryNote(foundMemoryNote{
				project:   "",
				folderKey: folderKey,
				file:      file,
				bytes:     raw,
				shown:     noteShown,
			})
		}
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func buildHookProposalForKey(srcs store.Sources, keep catalog.Keep, machine string, cfgErr error, key string) (catalog.NewProposal, error) {
	hooks := store.ScanOutsideHooks(srcs, keep, machine)
	for _, hk := range hooks {
		if hk.Key != key {
			continue
		}
		if hk.Kept || hk.Owner.Kind == store.HookOwnerMixtape {
			return catalog.NewProposal{}, fmt.Errorf("hook %s is already in Mixtape or left outside", hk.Name)
		}
		if why := hk.Blocked(); why != "" {
			return catalog.NewProposal{}, fmt.Errorf("%s, so it can't be brought in", why)
		}
		if hk.Owner.Kind != store.HookOwnerUser {
			return catalog.NewProposal{}, fmt.Errorf("hook %s is owned by a tool, so it can't be brought in from Local Mixtape", hk.Name)
		}
		if catalog.CommandHoldsSecret(hk.Command) {
			return catalog.NewProposal{}, fmt.Errorf("hook %s looks like it holds a secret, so it stays on this machine; move it to an environment variable first", hk.Name)
		}
		if hk.Carry.MachineOnly != nil && *hk.Carry.MachineOnly != "" && cfgErr != nil {
			return catalog.NewProposal{}, fmt.Errorf("%w, so it can't be brought in", cfgErr)
		}
		manifest, err := store.HookManifestForOutside(hk, machine)
		if err != nil {
			return catalog.NewProposal{}, err
		}
		script := store.HookScriptForOutside(hk)
		for _, pair := range [2][2]string{{"hook.toml", manifest}, {store.HookScriptName, script}} {
			if line, found := secret.FirstLine(pair[1]); found {
				return catalog.NewProposal{}, fmt.Errorf("%s for hook %s looks like it holds a key (line %d), so it stays on this machine; take the key out first", pair[0], hk.Name, line)
			}
		}
		files := []catalog.ProposalFile{
			{Path: "hook.toml", Content: base64.StdEncoding.EncodeToString([]byte(manifest)), Executable: false},
			{Path: store.HookScriptName, Content: base64.StdEncoding.EncodeToString([]byte(script)), Executable: true},
		}
		sizes := []int{len(manifest), len(script)}
		if hk.Carry.File != nil {
			rel := filepath.ToSlash(hk.Carry.File.Rel)
			if utf8.Valid(hk.Carry.File.Bytes) {
				if line, found := secret.FirstLine(string(hk.Carry.File.Bytes)); found {
					return catalog.NewProposal{}, fmt.Errorf("%s for hook %s looks like it holds a key (line %d), so it stays on this machine; take the key out first", rel, hk.Name, line)
				}
			}
			files = append(files, catalog.ProposalFile{
				Path:       rel,
				Content:    base64.StdEncoding.EncodeToString(hk.Carry.File.Bytes),
				Executable: hk.Carry.File.Executable,
			})
			sizes = append(sizes, len(hk.Carry.File.Bytes))
		}
		h := sha256.New()
		_, _ = h.Write([]byte("mixtape-hook-proposal-v1\x00"))
		_, _ = h.Write([]byte(hk.Key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(manifest))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(script))
		if hk.Carry.File != nil {
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(hk.Carry.File.Bytes)
		}
		propKey := hex.EncodeToString(h.Sum(nil)[:16])
		found := cleanProposalFound(fmt.Sprintf("%s · %s in %s", hk.Kind.DisplayName(), hk.Event, hk.Config))
		prop := catalog.NewProposal{
			Key:   propKey,
			Kind:  catalog.ProposalHook,
			Name:  hk.Name,
			Files: files,
			Found: found,
		}
		if chkErr := catalog.CheckProposal(prop, sizes); chkErr != nil {
			return catalog.NewProposal{}, chkErr
		}
		return prop, nil
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func buildSubagentProposalForKey(home, knowledgeDir string, keep catalog.Keep, machine, key string) (catalog.NewProposal, error) {
	items := store.OutsideSubagentsForMachine(home, knowledgeDir, keep, machine)
	for _, item := range items {
		if item.Key != key && catalog.KeepKey(catalog.KeepAgent, item.Shown) != key {
			continue
		}
		return ProposalForSubagent(item)
	}
	return catalog.NewProposal{}, fmt.Errorf("no outside item matching %q was found", key)
}

func buildMCPProposalErrorForKey(home, knowledgeDir string, keep catalog.Keep, key string) (catalog.NewProposal, error) {
	unpinned := store.UnpinnedForHub(knowledgeDir)
	servers := store.ScanOutsideMCP(home, unpinned, keep)
	for _, srv := range servers {
		if "mcp:"+srv.Key != key && srv.Key != key {
			continue
		}
		if srv.KeyHeld {
			return catalog.NewProposal{}, fmt.Errorf("MCP server %s holds a secret; import it from the hub's MCP page so secrets stay in the keystore", srv.Name)
		}
		return catalog.NewProposal{}, fmt.Errorf("MCP server %s must be imported from the hub's MCP page (or `mxtp mcp import %s`)", srv.Name, srv.Name)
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

func countManagedHooks(home string, kind harness.Kind, hookPath string) uint32 {
	if kind == harness.HarnessAntigravity {
		names := make(map[string]struct{})
		collectAntigravityHooks(hookPath, names)
		for _, cfgDir := range store.T3AntigravityConfigDirs(home) {
			collectAntigravityHooks(filepath.Join(cfgDir, "hooks.json"), names)
		}
		return uint32(len(names)) //nolint:gosec // bounded
	}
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
	hooksObj, ok := obj.Get("hooks").AsObject()
	if !ok {
		return 0
	}
	names := make(map[string]struct{})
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
							if name, managed := harness.HookManagedName(cmd); managed {
								names[name] = struct{}{}
							}
						}
					}
				}
			} else if cmd, okC := itemObj.Get("command").AsString(); okC {
				if name, managed := harness.HookManagedName(cmd); managed {
					names[name] = struct{}{}
				}
			}
		}
	}
	return uint32(len(names)) //nolint:gosec // bounded
}

func collectAntigravityHooks(hookPath string, out map[string]struct{}) {
	raw, err := safefs.ReadBoundedRegular(hookPath, 1024*1024)
	if err != nil {
		return
	}
	val, err := harness.JSONCToValue(string(raw))
	if err != nil || val == nil {
		return
	}
	obj, ok := val.AsObject()
	if !ok {
		return
	}
	for _, m := range obj.Members {
		if strings.HasPrefix(m.Key, harness.AntigravityPrefix) {
			out[m.Key] = struct{}{}
		}
	}
}

func homeRelativeValue(val, home string) string {
	h := strings.TrimRight(home, "/")
	if h == "" {
		return val
	}
	parts := strings.Split(val, "=")
	for i, v := range parts {
		if v == h {
			parts[i] = "~"
		} else if rest, ok := strings.CutPrefix(v, h+"/"); ok {
			parts[i] = "~/" + rest
		}
	}
	return strings.Join(parts, "=")
}

// BuildOutsideMemorySummaries scans unmanaged Claude Code memory notes (registered
// projects and stray ~/.claude/projects/*/memory folders) on this machine, returning
// zero-secret bounded summaries matching Rust report.rs:outside_memory_summaries.
func BuildOutsideMemorySummaries(paths Paths, cfg Config, state State) []catalog.OutsideMemorySummary {
	knowledgeDir := filepath.Join(paths.Sources, "knowledge")
	if info, err := os.Stat(knowledgeDir); err != nil || !info.IsDir() {
		return nil
	}
	var checkouts []Checkout
	if len(state.LastProjects) > 0 {
		checkouts = DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), state.LastProjects)
	}
	projects := make([]store.Project, 0, len(checkouts))
	for _, co := range checkouts {
		slug, err := kernel.NewSlug(co.Name)
		if err != nil {
			continue
		}
		projects = append(projects, store.Project{Name: slug, Root: co.Dir})
	}
	srcs := store.Sources{
		Home:      paths.Home,
		Knowledge: knowledgeDir,
		Projects:  projects,
	}
	// Empty keep: the hub filters remote rows by machine-qualified Keep::remote_key.
	projGroups, strayGroups := store.OutsideMemoryForMachine(srcs, catalog.Keep{}, cfg.Machine)
	var out []catalog.OutsideMemorySummary

	inspectNote := func(filePath, storePath string) (same, hasSecret bool, blocked *string) {
		if symErr := safefs.CheckNoSymlinksAlong(filePath); symErr != nil {
			b := "It sits behind a symlink; Mixtape only reads regular files"
			return false, false, &b
		}
		raw, rErr := safefs.ReadBoundedRegular(filePath, maxMemoryNoteBytes)
		if rErr != nil {
			if errors.Is(rErr, safefs.ErrTooLarge) {
				b := "It is larger than 1 MB"
				return false, false, &b
			}
			b := "It couldn't be read safely"
			return false, false, &b
		}
		if storeBytes, sErr := safefs.ReadBoundedRegular(storePath, maxMemoryNoteBytes); sErr == nil && bytes.Equal(storeBytes, raw) {
			return true, false, nil
		}
		if !utf8.Valid(raw) {
			b := "It isn't valid UTF-8 text"
			return false, false, &b
		}
		if _, found := secret.FirstLine(string(raw)); found {
			b := "Holds what looks like a secret; secrets never go in git. Remove the secret first"
			return false, true, &b
		}
		return false, false, nil
	}

	for _, group := range projGroups {
		folderKey := filepath.Base(filepath.Dir(group.Dir))
		projSlug, slugErr := kernel.NewSlug(group.Project)
		if slugErr != nil {
			continue
		}
		for _, file := range group.Files {
			if len(out) >= catalog.MaxOutsideMemory {
				return out
			}
			shown := group.Shown + "/" + file
			filePath := filepath.Join(group.Dir, file)
			storePath := filepath.Join(knowledgeDir, "memory", "projects", group.Project, file)
			same, hasSec, blocked := inspectNote(filePath, storePath)
			if same {
				continue
			}
			pCopy := projSlug
			if clean, ok := catalog.SanitizeOutsideMemory(catalog.OutsideMemorySummary{
				Key:       catalog.KeepKey(catalog.KeepMemory, shown),
				File:      file,
				Shown:     shown,
				Project:   &pCopy,
				FolderKey: folderKey,
				HasSecret: hasSec,
				Blocked:   blocked,
			}); ok {
				out = append(out, clean)
			}
		}
	}

	for _, stray := range strayGroups {
		folderKey := filepath.Base(filepath.Dir(stray.Dir))
		for _, file := range stray.Files {
			if len(out) >= catalog.MaxOutsideMemory {
				return out
			}
			shown := stray.Shown + "/" + file
			filePath := filepath.Join(stray.Dir, file)
			storePath := filepath.Join(knowledgeDir, "memory", file)
			same, hasSec, blocked := inspectNote(filePath, storePath)
			if same {
				continue
			}
			if clean, ok := catalog.SanitizeOutsideMemory(catalog.OutsideMemorySummary{
				Key:       catalog.KeepKey(catalog.KeepMemory, shown),
				File:      file,
				Shown:     shown,
				Project:   nil,
				FolderKey: folderKey,
				HasSecret: hasSec,
				Blocked:   blocked,
			}); ok {
				out = append(out, clean)
			}
		}
	}
	return out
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

func isStrictlyWithinDir(target, root string) bool {
	cleanTarget := filepath.Clean(target)
	cleanRoot := filepath.Clean(root)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

const mcpProposeUsage = `usage:
  mxtp mcp propose [--json]                      list local outside MCP servers
  mxtp mcp propose <name|--all> [--dry-run] [--json]
                                                 publish secret-free outside MCP metadata to your hub`

type outsideMCPItem struct {
	agent  kernel.HarnessKind
	report catalog.OutsideMCPReport
}

func scanLocalOutsideMCPItems(paths Paths) []outsideMCPItem {
	knowledge := filepath.Join(paths.Sources, "knowledge")
	var keep catalog.Keep
	if pl, _, err := store.ReadPlacements(knowledge); err == nil {
		keep = pl.Keep
	}
	unpinned := store.UnpinnedForHub(knowledge)
	found := store.ScanOutsideMCP(paths.Home, unpinned, keep)
	var items []outsideMCPItem
	for _, om := range found {
		if om.Kept {
			continue
		}
		var urlPtr *string
		if om.HasURL {
			u := om.URL
			urlPtr = &u
		}
		target := ""
		if om.Remote {
			target = om.URL
		} else {
			parts := strings.Split(om.Shown, " ")
			for i, w := range parts {
				parts[i] = homeRelativeValue(w, paths.Home)
			}
			target = strings.Join(parts, " ")
		}
		var cmd string
		var args []string
		var env map[string]string
		if !om.KeyHeld && !om.Remote {
			cmd = homeRelativeValue(om.Command, paths.Home)
			args = make([]string, len(om.Args))
			for i, a := range om.Args {
				args[i] = homeRelativeValue(a, paths.Home)
			}
			if len(om.Env) > 0 {
				env = make(map[string]string, len(om.Env))
				for k, v := range om.Env {
					env[k] = homeRelativeValue(v, paths.Home)
				}
			}
		}
		notice := store.OutsideMCPCleanupNotice(om.Kind, om.File)
		clean, ok := catalog.SanitizeOutsideMCP(catalog.OutsideMCPReport{
			Key:           om.Key,
			Name:          om.Name,
			Transport:     om.Transport,
			Target:        target,
			Command:       cmd,
			Args:          args,
			Env:           env,
			URL:           urlPtr,
			HasSecrets:    om.KeyHeld,
			SecretEnvKeys: slices.Clone(om.SecretKeys),
			Config:        om.File,
			CleanupNotice: &notice,
		})
		if ok {
			items = append(items, outsideMCPItem{agent: om.Kind, report: clean})
		}
	}
	slices.SortFunc(items, func(a, b outsideMCPItem) int {
		if c := strings.Compare(a.report.Name, b.report.Name); c != 0 {
			return c
		}
		return strings.Compare(a.agent.ID(), b.agent.ID())
	})
	return items
}

// RunMCPProposeCLI runs `mxtp mcp propose [name|--all] [--dry-run] [--json]`,
// publishing secret-free outside MCP metadata to the paired hub immediately so
// it appears under `/mcp#outside-mixtape`.
func RunMCPProposeCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	return runMCPProposeWith(ctx, paths, defaultHubHTTP, args, stdout, stderr)
}

func runMCPProposeWith(ctx context.Context, paths Paths, httpClient *HubHTTPClient, args []string, stdout, _ io.Writer) error {
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	var target string
	var allFlag, dryRun, jsonFlag bool
	for _, arg := range args {
		switch arg {
		case "--all":
			allFlag = true
		case "--dry-run":
			dryRun = true
		case "--json":
			jsonFlag = true
		case "-h", "--help":
			writeLine(stdout, mcpProposeUsage)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown flag %s", arg)
			}
			if target != "" {
				return fmt.Errorf("unexpected argument %q", arg)
			}
			target = arg
		}
	}
	if target != "" && allFlag {
		return errors.New("pass either a server name or --all, not both")
	}

	items := scanLocalOutsideMCPItems(paths)
	var reviewURL *string
	if cfg, err := LoadConfig(paths.Config); err == nil && cfg.Hub != "" {
		u := strings.TrimRight(cfg.Hub, "/") + "/mcp#outside-mixtape"
		reviewURL = &u
	}

	var selected []outsideMCPItem
	if target != "" {
		for _, it := range items {
			if it.report.Name == target || it.report.Key == target {
				selected = append(selected, it)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no outside MCP server matching %q on this machine; run `mxtp mcp propose` to list them", target)
		}
	} else {
		selected = items
	}

	renderItem := func(it outsideMCPItem) map[string]any {
		keys := it.report.SecretEnvKeys
		if keys == nil {
			keys = []string{}
		}
		return map[string]any{
			"key":             it.report.Key,
			"name":            it.report.Name,
			"agent":           it.agent.ID(),
			"transport":       it.report.Transport.Label(),
			"target":          it.report.Target,
			"config":          it.report.Config,
			"has_secrets":     it.report.HasSecrets,
			"secret_env_keys": keys,
		}
	}

	rendered := make([]map[string]any, 0, len(selected))
	for _, it := range selected {
		rendered = append(rendered, renderItem(it))
	}

	if target == "" && !allFlag {
		if jsonFlag {
			return writePrettyJSON(stdout, map[string]any{
				"servers": rendered,
				"hub_url": reviewURL,
			})
		}
		if len(selected) == 0 {
			writeLine(stdout, "No outside MCP servers found on this machine.")
			return nil
		}
		for _, it := range selected {
			sec := ""
			if it.report.HasSecrets {
				if len(it.report.SecretEnvKeys) == 0 {
					sec = "  (holds secret)"
				} else {
					sec = fmt.Sprintf("  (holds secret: %s)", strings.Join(it.report.SecretEnvKeys, ", "))
				}
			}
			writeFmt(stdout, "%s  (%s · %s)  %s%s\n", it.report.Name, it.agent.ID(), it.report.Transport.Label(), it.report.Config, sec)
		}
		return nil
	}

	if dryRun {
		if jsonFlag {
			return writePrettyJSON(stdout, map[string]any{
				"dry_run": true,
				"servers": rendered,
				"hub_url": reviewURL,
			})
		}
		writeFmt(stdout, "Dry run: would report %d outside MCP server(s) to the hub (no secrets sent).\n", len(selected))
		return nil
	}

	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	state, err := LoadState(paths.State)
	if err != nil {
		return err
	}
	rep := snapshotReport(paths, cfg, state, NowSecs())
	if err := httpClient.Report(ctx, cfg.Hub, cfg.Token, rep); err != nil {
		return fmt.Errorf("couldn't report outside MCP servers to the hub: %w", err)
	}
	urlStr := strings.TrimRight(cfg.Hub, "/") + "/mcp#outside-mixtape"
	if jsonFlag {
		return writePrettyJSON(stdout, map[string]any{
			"reported": true,
			"servers":  rendered,
			"hub_url":  urlStr,
		})
	}
	writeFmt(stdout, "Reported %d outside MCP server(s) (secret-free metadata) to %s\n", len(selected), urlStr)
	return nil
}
