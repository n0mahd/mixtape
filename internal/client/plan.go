package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// ActionKind identifies one atomic filesystem operation in a sync plan.
type ActionKind uint8

const (
	// ActionSymlink creates or repoints a symlink.
	ActionSymlink ActionKind = iota + 1
	// ActionRemoveLink removes a stale Mixtape-managed symlink.
	ActionRemoveLink
	// ActionWriteFile writes a file atomically after checking expected prior bytes.
	ActionWriteFile
	// ActionRemoveFile removes a stale Mixtape-managed file.
	ActionRemoveFile
)

// Action is one planned filesystem change produced by PlanMachine.
type Action struct {
	Kind        ActionKind
	Path        string
	Target      string
	Bytes       []byte
	Expected    []byte
	HasExpected bool
	Mode        fs.FileMode
	Description string
	KeepBefore  bool
}

// MCPNotes summarizes MCP servers written, skipped, or found by hand during planning.
type MCPNotes struct {
	Written map[kernel.HarnessKind][]string
	ByHand  map[kernel.HarnessKind][]string
	Skipped []string
}

// Plan is the pure output of planning a release for this machine.
type Plan struct {
	Actions   []Action
	Lines     []string
	Conflicts []string
	LeftAlone []string
	Typed     []catalog.ReportedProblem
	MCP       MCPNotes
	Agents    []kernel.HarnessKind
}

// PlanMachine computes the complete reconciliation plan for all present harnesses
// on home using desired items, managed roots, and discovered project checkouts.
func PlanMachine(home string, desired Desired, managedRoots []string, checkouts []Checkout, stateDir string) Plan {
	plan := Plan{
		MCP: MCPNotes{
			Written: make(map[kernel.HarnessKind][]string),
			ByHand:  make(map[kernel.HarnessKind][]string),
		},
	}

	allLayouts := harness.Layouts()
	var present []harness.Layout
	for _, l := range allLayouts {
		if isHarnessPresent(home, l) {
			present = append(present, l)
			plan.Agents = append(plan.Agents, toCoreHarness(l.Kind))
		}
	}
	if len(present) == 0 {
		return plan
	}

	planHomeSkills(home, present, desired, managedRoots, &plan)
	if desired.InstructionsSrc != "" {
		planInstructions(home, present, desired, managedRoots, &plan)
	}
	planHooks(home, present, desired, &plan)
	planDefs(home, present, desired, &plan)
	if desired.MCP != nil {
		planMCP(home, present, *desired.MCP, stateDir, &plan)
	}
	if overlay.IsT3Detected(home) {
		planT3Themes(home, desired, &plan)
	}
	planProjectCheckouts(home, checkouts, desired, &plan)

	return plan
}

func isHarnessPresent(home string, l harness.Layout) bool {
	if l.Marker == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(home, filepath.FromSlash(l.Marker)))
	return err == nil
}

func planHomeSkills(home string, present []harness.Layout, desired Desired, managedRoots []string, plan *Plan) {
	dirDesired := make(map[string]map[string]string)
	switchOffByHarness := make(map[harness.Kind][]harness.SwitchOff)

	for _, sk := range desired.Skills {
		if !sk.Placement.Global() {
			continue
		}
		wantSet := make(map[harness.Kind]struct{}, len(present))
		for _, l := range present {
			if l.Kind.IsHost() {
				continue
			}
			if sk.Placement.Wants(toCoreHarness(l.Kind)) {
				wantSet[l.Kind] = struct{}{}
			}
		}
		solved := harness.SolvePlacement(present, wantSet, harness.ReachHome, nil, func(k harness.Kind) bool {
			return harness.CanSwitchOff(k, harness.ReachHome)
		})
		for _, relDir := range solved.Folders {
			if _, ok := dirDesired[relDir]; !ok {
				dirDesired[relDir] = make(map[string]string)
			}
			dirDesired[relDir][sk.Name] = sk.SourceDir
		}
		for offKind := range solved.SwitchOff {
			switchOffByHarness[offKind] = append(switchOffByHarness[offKind], harness.SwitchOffNamed(sk.Name))
		}
	}

	seenDirs := make(map[string]struct{})
	for _, l := range present {
		for _, d := range l.SkillDirs {
			seenDirs[d] = struct{}{}
		}
	}
	dirs := make([]string, 0, len(seenDirs))
	for d := range seenDirs {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)

	for _, relDir := range dirs {
		absDir := filepath.Join(home, filepath.FromSlash(relDir))
		current := readSkillEntries(absDir)
		want := dirDesired[relDir]
		if want == nil {
			want = map[string]string{}
		}
		sp := harness.PlanSkillLinksAdopting(absDir, current, want, nil, managedRoots)
		for _, op := range sp.Ops {
			linkPath := filepath.Join(absDir, op.Name)
			switch op.Kind {
			case harness.SkillOpCreateLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      op.Target,
					Description: fmt.Sprintf("link %s -> %s", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
				})
			case harness.SkillOpReplaceLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      op.To,
					Description: fmt.Sprintf("repoint %s -> %s", DisplayPath(home, linkPath), DisplayPath(home, op.To)),
				})
			case harness.SkillOpRemoveLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionRemoveLink,
					Path:        linkPath,
					Description: fmt.Sprintf("remove link %s", DisplayPath(home, linkPath)),
				})
			case harness.SkillOpAdoptDir:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      op.Target,
					Description: fmt.Sprintf("adopt %s -> %s", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
				})
			}
		}
		for _, c := range sp.Conflicts {
			cPath := filepath.Join(absDir, c.Name)
			shown := DisplayPath(home, cPath)
			var msg string
			switch c.Kind {
			case harness.SkillConflictForeignLink:
				msg = fmt.Sprintf("%s links to %s, which Mixtape doesn't manage, so it was left alone", shown, c.Target)
			case harness.SkillConflictNotALink:
				msg = fmt.Sprintf("%s is your own folder or file, so Mixtape didn't link %s", shown, c.Name)
			case harness.SkillConflictSourceOutsideRoots:
				msg = fmt.Sprintf("%s points outside managed roots, so it was left alone", shown)
			default:
				msg = fmt.Sprintf("%s was left alone", shown)
			}
			plan.Conflicts = append(plan.Conflicts, msg)
			plan.LeftAlone = append(plan.LeftAlone, msg)
		}
	}

	for _, l := range present {
		sf, ok := harness.SwitchFileFor(l.Kind, harness.ReachHome)
		if !ok {
			continue
		}
		off := switchOffByHarness[l.Kind]
		if len(off) == 0 && !switchFileExists(home, sf) {
			continue
		}
		targetRel := sf.Create
		for _, cand := range sf.Candidates {
			if _, statErr := os.Lstat(filepath.Join(home, filepath.FromSlash(cand))); statErr == nil {
				targetRel = cand
				break
			}
		}
		absPath := filepath.Join(home, filepath.FromSlash(targetRel))
		curBytes, readErr := safefs.ReadBoundedRegular(absPath, 2*1024*1024)
		hasExpected := readErr == nil
		change, err := harness.RenderSwitches(l.Kind, harness.ReachHome, curBytes, off)
		if err != nil {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("couldn't plan skill switches in %s: %v", DisplayPath(home, absPath), err))
			continue
		}
		addChangeAction(home, absPath, curBytes, hasExpected, change, "update skill switches in ", plan)
	}
}

func switchFileExists(home string, sf harness.SwitchFile) bool {
	for _, cand := range sf.Candidates {
		if _, err := os.Lstat(filepath.Join(home, filepath.FromSlash(cand))); err == nil {
			return true
		}
	}
	return false
}

func readSkillEntries(dir string) map[string]harness.SkillEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return map[string]harness.SkillEntry{}
	}
	out := make(map[string]harness.SkillEntry, len(entries))
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		info, lerr := os.Lstat(full)
		if lerr != nil {
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, rlErr := os.Readlink(full)
			if rlErr != nil {
				continue
			}
			resolved := target
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(dir, target)
			}
			kind := harness.SkillEntryLink
			if _, statErr := os.Stat(resolved); statErr != nil {
				kind = harness.SkillEntryBrokenLink
			}
			out[e.Name()] = harness.SkillEntry{
				Kind:   kind,
				Target: target,
			}
		} else if info.IsDir() {
			out[e.Name()] = harness.SkillEntry{Kind: harness.SkillEntryDir}
		} else {
			out[e.Name()] = harness.SkillEntry{Kind: harness.SkillEntryFile}
		}
	}
	return out
}

func planInstructions(home string, present []harness.Layout, desired Desired, managedRoots []string, plan *Plan) {
	seen := make(map[string]struct{})
	for _, l := range present {
		for _, rel := range l.InstructionFiles {
			if _, dup := seen[rel]; dup {
				continue
			}
			seen[rel] = struct{}{}
			absPath := filepath.Join(home, filepath.FromSlash(rel))
			cur := readInstructionFile(absPath)
			var act harness.InstructionAction
			if l.Kind == harness.HarnessClaudeCode && strings.HasSuffix(rel, "CLAUDE.md") {
				act = harness.PlanClaudeMD(absPath, cur, desired.InstructionsSrc, desired.Instructions, managedRoots, home)
			} else {
				act = harness.PlanInstructionLink(absPath, cur, desired.InstructionsSrc, desired.Instructions, managedRoots)
			}
			switch act.Kind {
			case harness.InstructionKeep:
				// up to date
			case harness.InstructionCreateLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        absPath,
					Target:      act.Target,
					Description: fmt.Sprintf("link instructions %s -> %s", DisplayPath(home, absPath), DisplayPath(home, act.Target)),
				})
			case harness.InstructionReplaceLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        absPath,
					Target:      act.To,
					Description: fmt.Sprintf("repoint instructions %s -> %s", DisplayPath(home, absPath), DisplayPath(home, act.To)),
				})
			case harness.InstructionReplaceFileWithLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        absPath,
					Target:      act.Target,
					Description: fmt.Sprintf("link instructions %s -> %s", DisplayPath(home, absPath), DisplayPath(home, act.Target)),
				})
			case harness.InstructionWrite:
				var exp []byte
				hasExp := cur.Kind == harness.InstructionRegular
				if hasExp {
					exp = []byte(cur.Text)
				}
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionWriteFile,
					Path:        absPath,
					Bytes:       act.Bytes,
					Expected:    exp,
					HasExpected: hasExp,
					Mode:        0o644,
					KeepBefore:  hasExp,
					Description: fmt.Sprintf("update instructions %s", DisplayPath(home, absPath)),
				})
			case harness.InstructionActionConflict:
				msg := fmt.Sprintf("%s isn't a file Mixtape made, so it was left alone", DisplayPath(home, absPath))
				plan.Conflicts = append(plan.Conflicts, msg)
				plan.LeftAlone = append(plan.LeftAlone, msg)
			}
		}
		if l.Kind == harness.HarnessClaudeCode {
			settingsPath := filepath.Join(home, ".claude", "settings.json")
			curBytes, readErr := safefs.ReadBoundedRegular(settingsPath, 2*1024*1024)
			if readErr == nil || desired.ClaudeAgentsMD != harness.ClaudeAgentsMDWhenNoClaudeMD {
				ch, err := harness.ClaudeAgentsMDSetting(curBytes, desired.ClaudeAgentsMD)
				if err == nil {
					addChangeAction(home, settingsPath, curBytes, readErr == nil, ch, "update Claude AGENTS.md setting in ", plan)
				}
			}
		}
	}
}

func readInstructionFile(absPath string) harness.InstructionFile {
	info, err := os.Lstat(absPath)
	if err != nil {
		return harness.InstructionFile{Kind: harness.InstructionMissing}
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, rlErr := os.Readlink(absPath)
		if rlErr != nil {
			return harness.InstructionFile{Kind: harness.InstructionMissing}
		}
		return harness.InstructionFile{Kind: harness.InstructionLink, Target: target}
	}
	if info.Mode().IsRegular() {
		raw, rErr := safefs.ReadBoundedRegular(absPath, 2*1024*1024)
		if rErr != nil {
			return harness.InstructionFile{Kind: harness.InstructionMissing}
		}
		return harness.InstructionFile{Kind: harness.InstructionRegular, Text: string(raw)}
	}
	return harness.InstructionFile{Kind: harness.InstructionMissing}
}

func planHooks(home string, present []harness.Layout, desired Desired, plan *Plan) {
	for _, l := range present {
		if !l.HasHookConfig {
			continue
		}
		var hooksFor []harness.ManagedHook
		coreKind := toCoreHarness(l.Kind)
		for _, spec := range desired.Hooks {
			if len(spec.Harnesses) > 0 && !slices.Contains(spec.Harnesses, coreKind) {
				continue
			}
			hooksFor = append(hooksFor, spec.Hook)
		}
		absPath := filepath.Join(home, filepath.FromSlash(l.HookConfig))
		curBytes, readErr := safefs.ReadBoundedRegular(absPath, 2*1024*1024)
		if readErr != nil && len(hooksFor) == 0 {
			continue
		}
		var ch harness.Change
		var err error
		switch l.Kind {
		case harness.HarnessClaudeCode:
			ch, err = harness.ClaudeHookSettings(curBytes, hooksFor)
		case harness.HarnessCodex:
			ch, err = harness.CodexHooks(curBytes, hooksFor)
		case harness.HarnessAntigravity:
			ch, err = harness.AntigravityHooks(curBytes, hooksFor)
		case harness.HarnessGemini:
			ch, err = harness.GeminiHookSettings(curBytes, hooksFor)
		case harness.HarnessCopilot:
			ch, err = harness.CopilotHooks(curBytes, hooksFor)
		case harness.HarnessOpenCode, harness.HarnessPi, harness.HarnessAmp,
			harness.HarnessMuse, harness.HarnessGrok, harness.HarnessCursor,
			harness.HarnessKiro, harness.HarnessT3, harness.HarnessHerdr,
			harness.HarnessClaudeDesktop:
			continue
		default:
			continue
		}
		if err != nil {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("couldn't plan hooks for %s: %v", l.Kind.DisplayName(), err))
			continue
		}
		addChangeAction(home, absPath, curBytes, readErr == nil, ch, "update hooks in ", plan)
	}
}

func planDefs(home string, present []harness.Layout, desired Desired, plan *Plan) {
	planDefSet := func(kind harness.DefKind, defs []DesiredDef, dirsOf func(harness.Layout) []string) {
		seen := make(map[string]struct{})
		for _, l := range present {
			for _, relDir := range dirsOf(l) {
				if _, dup := seen[relDir]; dup {
					continue
				}
				seen[relDir] = struct{}{}
				format, ok := harness.FormatOf(kind, relDir)
				if !ok {
					continue
				}
				absDir := filepath.Join(home, filepath.FromSlash(relDir))
				for _, d := range defs {
					rendered := harness.RenderDefinition(kind, format, d.Name, d.Def)
					filename := format.EntryName(d.Name)
					dst := filepath.Join(absDir, filename)
					switch rendered.Kind {
					case harness.RenderedStore:
						if d.SourcePath == "" {
							continue
						}
						if curTarget, lerr := os.Readlink(dst); lerr == nil && curTarget == d.SourcePath {
							continue
						}
						if info, lerr := os.Lstat(dst); lerr == nil && info.Mode()&fs.ModeSymlink == 0 {
							msg := fmt.Sprintf("%s isn't a file Mixtape made, so it was left alone", DisplayPath(home, dst))
							plan.Conflicts = append(plan.Conflicts, msg)
							plan.LeftAlone = append(plan.LeftAlone, msg)
							continue
						}
						plan.Actions = append(plan.Actions, Action{
							Kind:        ActionSymlink,
							Path:        dst,
							Target:      d.SourcePath,
							Description: fmt.Sprintf("link %s -> %s", DisplayPath(home, dst), DisplayPath(home, d.SourcePath)),
						})
					case harness.RenderedFile:
						cur, readErr := safefs.ReadBoundedRegular(dst, 2*1024*1024)
						if readErr == nil && bytes.Equal(cur, rendered.Bytes) {
							continue
						}
						plan.Actions = append(plan.Actions, Action{
							Kind:        ActionWriteFile,
							Path:        dst,
							Bytes:       rendered.Bytes,
							Expected:    cur,
							HasExpected: readErr == nil,
							Mode:        0o644,
							Description: fmt.Sprintf("write %s", DisplayPath(home, dst)),
						})
					case harness.RenderedSkip:
						// skipped for this harness format
					}
				}
			}
		}
	}
	planDefSet(harness.DefKindCommand, desired.Commands, func(l harness.Layout) []string { return l.CommandDirs })
	planDefSet(harness.DefKindAgent, desired.Subagents, func(l harness.Layout) []string { return l.AgentDirs })
}

func planMCP(home string, present []harness.Layout, mcp MCPDesired, stateDir string, plan *Plan) {
	mxtpBin := resolveMxtpBinary(home)
	if mxtpBin == "" {
		mxtpBin = "mxtp"
	}
	for _, l := range present {
		cfgRel, hasMCP := harness.MCPConfig(l.Kind)
		if !hasMCP {
			continue
		}
		coreKind := toCoreHarness(l.Kind)
		var entries []harness.MCPEntry
		for _, srv := range mcp.Local {
			if !srv.Wants(coreKind) || !srv.AllowsMachine(mcp.Machine) {
				continue
			}
			slug, err := harness.NewSlug(srv.Name.String())
			if err != nil {
				continue
			}
			entries = append(entries, harness.MCPEntry{
				Name:    slug,
				Command: srv.Command,
				Args:    slices.Clone(srv.Args),
				Env:     srv.Env,
			})
		}
		if mcp.Access != nil {
			tokenFile := filepath.Join(mcp.Access.Dir, "token")
			authFile := filepath.Join(mcp.Access.Dir, "token.json")
			makeGWEntry := func(name harness.Slug) harness.MCPEntry {
				if !harness.ReadsTokenFile(l.Kind) {
					return harness.MCPEntry{
						Name:    name,
						Command: mxtpBin,
						Args:    []string{"mcp-stdio", "--server", name.String()},
					}
				}
				return harness.GatewayMCPEntry(name, harness.GatewayRef{
					URL:       mcp.Access.Base + name.String(),
					TokenFile: tokenFile,
					AuthFile:  authFile,
				})
			}
			if builtinSlug, bErr := harness.NewSlug(harness.BuiltinServer); bErr == nil {
				entries = append(entries, makeGWEntry(builtinSlug))
			}
			for _, gs := range mcp.Gateway {
				if !gs.Wants(coreKind) || !gs.AllowsMachine(mcp.Machine) {
					continue
				}
				slug, err := harness.NewSlug(gs.Name.String())
				if err != nil {
					continue
				}
				entries = append(entries, makeGWEntry(slug))
			}
		}

		absPath := filepath.Join(home, filepath.FromSlash(cfgRel))
		if l.Kind == harness.HarnessClaudeCode {
			planClaudeMCPPlugin(home, absPath, entries, plan)
			continue
		}

		knownPath := mcpKnownFile(stateDir, l.Kind)
		known := loadKnownMCP(knownPath)
		curBytes, readErr := safefs.ReadBoundedRegular(absPath, 2*1024*1024)
		if readErr != nil && len(entries) == 0 {
			continue
		}
		res, err := harness.RenderMCPKnown(l.Kind, curBytes, entries, nil, known)
		if err != nil {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("couldn't plan MCP servers in %s: %v", DisplayPath(home, absPath), err))
			continue
		}
		if len(res.HandMade) > 0 {
			plan.MCP.ByHand[coreKind] = slices.Clone(res.HandMade)
			for _, name := range res.HandMade {
				msg := fmt.Sprintf("MCP server %s is set up by hand in %s; leaving yours", name, DisplayPath(home, absPath))
				plan.Conflicts = append(plan.Conflicts, msg)
				plan.LeftAlone = append(plan.LeftAlone, msg)
			}
		}
		writtenNames := make([]string, 0, len(entries))
		for _, e := range entries {
			if !slices.Contains(res.HandMade, e.Name.String()) {
				writtenNames = append(writtenNames, e.Name.String())
			}
		}
		plan.MCP.Written[coreKind] = writtenNames
		addChangeAction(home, absPath, curBytes, readErr == nil, res.Change, "update MCP servers in ", plan)
		if knownPath != "" && res.Change.Kind == harness.ChangeWrite {
			nextKnown := make(harness.Known)
			for _, e := range entries {
				fp := harness.Fingerprint(e)
				fps := nextKnown[e.Name.String()]
				if fps == nil {
					fps = map[string]struct{}{}
					nextKnown[e.Name.String()] = fps
				}
				fps[fp] = struct{}{}
			}
			if kb, mErr := marshalKnownMCP(nextKnown); mErr == nil {
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionWriteFile,
					Path:        knownPath,
					Bytes:       kb,
					Mode:        0o600,
					Description: fmt.Sprintf("record managed MCP state in %s", DisplayPath(home, knownPath)),
				})
			}
		}
	}
}

func planClaudeMCPPlugin(home, pluginDir string, entries []harness.MCPEntry, plan *Plan) {
	manifestPath := filepath.Join(pluginDir, ".claude-plugin", "plugin.json")
	mcpPath := filepath.Join(pluginDir, ".mcp.json")
	curManifest, mErr := safefs.ReadBoundedRegular(manifestPath, 512*1024)
	if mErr != nil {
		curManifest = nil
	}
	curMCP, readMCPErr := safefs.ReadBoundedRegular(mcpPath, 2*1024*1024)

	claudeJSON, cjErr := safefs.ReadBoundedRegular(filepath.Join(home, ".claude.json"), 4*1024*1024)
	if cjErr != nil {
		claudeJSON = nil
	}
	userServers := harness.ClaudeUserServers(claudeJSON)
	var filtered []harness.MCPEntry
	for _, e := range entries {
		if _, dup := userServers[e.Name.String()]; dup {
			plan.MCP.ByHand[kernel.HarnessClaudeCode] = append(plan.MCP.ByHand[kernel.HarnessClaudeCode], e.Name.String())
			msg := fmt.Sprintf("MCP server %s is set up by hand in ~/.claude.json; leaving yours", e.Name.String())
			plan.Conflicts = append(plan.Conflicts, msg)
			plan.LeftAlone = append(plan.LeftAlone, msg)
			continue
		}
		filtered = append(filtered, e)
		plan.MCP.Written[kernel.HarnessClaudeCode] = append(plan.MCP.Written[kernel.HarnessClaudeCode], e.Name.String())
	}

	rendered, err := harness.RenderClaudePlugin(curManifest, curMCP, filtered)
	if err != nil {
		plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("couldn't plan Claude Code MCP plugin: %v", err))
		return
	}
	switch rendered.Kind {
	case harness.ClaudePluginUnchanged:
		return
	case harness.ClaudePluginWrite:
		if !bytes.Equal(curManifest, rendered.Manifest) {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionWriteFile,
				Path:        manifestPath,
				Bytes:       rendered.Manifest,
				Mode:        0o644,
				Description: fmt.Sprintf("update Claude MCP plugin manifest %s", DisplayPath(home, manifestPath)),
			})
		}
		if !bytes.Equal(curMCP, rendered.Servers) {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionWriteFile,
				Path:        mcpPath,
				Bytes:       rendered.Servers,
				Expected:    curMCP,
				HasExpected: readMCPErr == nil,
				Mode:        0o644,
				Description: fmt.Sprintf("update Claude MCP servers in %s", DisplayPath(home, mcpPath)),
			})
		}
	case harness.ClaudePluginRemove:
		if readMCPErr == nil {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionRemoveFile,
				Path:        mcpPath,
				Description: fmt.Sprintf("remove Claude MCP config %s", DisplayPath(home, mcpPath)),
			})
		}
	}
}

func planT3Themes(home string, desired Desired, plan *Plan) {
	themesDir := filepath.Join(home, filepath.FromSlash(harness.T3ThemesDir))
	for _, th := range desired.T3Themes {
		dst := filepath.Join(themesDir, th.Filename)
		info, lerr := os.Lstat(dst)
		if lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionWriteFile,
				Path:        dst,
				Bytes:       th.Bytes,
				Mode:        0o644,
				Description: fmt.Sprintf("write T3 theme %s", DisplayPath(home, dst)),
			})
			continue
		}
		if lerr == nil && info.Mode().IsRegular() {
			cur, rErr := safefs.ReadBoundedRegular(dst, 512*1024)
			if rErr == nil && bytes.Equal(cur, th.Bytes) {
				continue
			}
			if th.BuiltIn {
				continue
			}
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionWriteFile,
				Path:        dst,
				Bytes:       th.Bytes,
				Expected:    cur,
				HasExpected: rErr == nil,
				Mode:        0o644,
				KeepBefore:  true,
				Description: fmt.Sprintf("update T3 theme %s", DisplayPath(home, dst)),
			})
			continue
		}
		plan.Actions = append(plan.Actions, Action{
			Kind:        ActionWriteFile,
			Path:        dst,
			Bytes:       th.Bytes,
			Mode:        0o644,
			Description: fmt.Sprintf("install T3 theme %s", DisplayPath(home, dst)),
		})
	}
	if desired.HasT3Keybind {
		kbDst := filepath.Join(home, ".t3", "userdata", "keybindings.json")
		cur, rErr := safefs.ReadBoundedRegular(kbDst, 256*1024)
		if rErr != nil || !bytes.Equal(cur, desired.T3Keybindings) {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionWriteFile,
				Path:        kbDst,
				Bytes:       desired.T3Keybindings,
				Expected:    cur,
				HasExpected: rErr == nil,
				Mode:        0o644,
				KeepBefore:  rErr == nil,
				Description: fmt.Sprintf("update T3 keybindings %s", DisplayPath(home, kbDst)),
			})
		}
	}
}

func planProjectCheckouts(home string, checkouts []Checkout, desired Desired, plan *Plan) {
	for _, co := range checkouts {
		coSlug, slugErr := kernel.NewSlug(co.Name)
		if slugErr != nil {
			continue
		}
		var addExclude []string
		for _, sk := range desired.Skills {
			if sk.Placement.OnlyProjects == nil || !sk.Placement.LinkedInto(coSlug) {
				continue
			}
			linkPath := filepath.Join(co.Dir, ".agents", "skills", sk.Name)
			curTarget, err := os.Readlink(linkPath)
			if err != nil || curTarget != sk.SourceDir {
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      sk.SourceDir,
					Description: fmt.Sprintf("link project skill %s -> %s", DisplayPath(home, linkPath), DisplayPath(home, sk.SourceDir)),
				})
			}
			addExclude = append(addExclude, ".agents/skills/"+sk.Name)
		}
		if len(addExclude) > 0 {
			excludePath := filepath.Join(co.Dir, ".git", "info", "exclude")
			curBytes, readErr := safefs.ReadBoundedRegular(excludePath, 512*1024)
			nextText := harness.ExcludeWith(string(curBytes), addExclude)
			if nextText != string(curBytes) {
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionWriteFile,
					Path:        excludePath,
					Bytes:       []byte(nextText),
					Expected:    curBytes,
					HasExpected: readErr == nil,
					Mode:        0o644,
					Description: fmt.Sprintf("update %s", DisplayPath(home, excludePath)),
				})
			}
		}
	}
}

func addChangeAction(home, absPath string, curBytes []byte, hasExpected bool, ch harness.Change, verb string, plan *Plan) {
	switch ch.Kind {
	case harness.ChangeUnchanged:
		return
	case harness.ChangeWrite:
		plan.Actions = append(plan.Actions, Action{
			Kind:        ActionWriteFile,
			Path:        absPath,
			Bytes:       ch.Bytes,
			Expected:    curBytes,
			HasExpected: hasExpected,
			Mode:        0o644,
			KeepBefore:  hasExpected,
			Description: verb + DisplayPath(home, absPath),
		})
	case harness.ChangeRemove:
		if hasExpected {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionRemoveFile,
				Path:        absPath,
				Expected:    curBytes,
				HasExpected: true,
				KeepBefore:  true,
				Description: "remove " + DisplayPath(home, absPath),
			})
		}
	}
}

func mcpKnownFile(stateDir string, kind harness.Kind) string {
	if stateDir == "" {
		return ""
	}
	switch kind {
	case harness.HarnessCodex:
		return filepath.Join(stateDir, "codex-mcp.json")
	case harness.HarnessT3:
		return filepath.Join(stateDir, "t3-mcp.json")
	case harness.HarnessClaudeDesktop:
		return filepath.Join(stateDir, "claude-desktop-mcp.json")
	case harness.HarnessClaudeCode, harness.HarnessOpenCode, harness.HarnessPi,
		harness.HarnessAntigravity, harness.HarnessAmp, harness.HarnessMuse,
		harness.HarnessGrok, harness.HarnessCursor, harness.HarnessGemini,
		harness.HarnessCopilot, harness.HarnessKiro, harness.HarnessHerdr:
		return ""
	default:
		return ""
	}
}

func loadKnownMCP(path string) harness.Known {
	if path == "" {
		return nil
	}
	raw, err := safefs.ReadBoundedRegular(path, 512*1024)
	if err != nil {
		return nil
	}
	var wire map[string][]string
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil
	}
	out := make(harness.Known, len(wire))
	for name, fps := range wire {
		set := make(map[string]struct{}, len(fps))
		for _, fp := range fps {
			set[fp] = struct{}{}
		}
		out[name] = set
	}
	return out
}

func marshalKnownMCP(known harness.Known) ([]byte, error) {
	wire := make(map[string][]string, len(known))
	for name, set := range known {
		fps := make([]string, 0, len(set))
		for fp := range set {
			fps = append(fps, fp)
		}
		slices.Sort(fps)
		wire[name] = fps
	}
	data, err := json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func toCoreHarness(k harness.Kind) kernel.HarnessKind {
	if parsed, err := kernel.ParseHarnessKind(k.ID()); err == nil {
		return parsed
	}
	return kernel.HarnessClaudeCode
}
