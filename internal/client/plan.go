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
	"github.com/n0mahd/mixtape/internal/store"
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
	return PlanMachineWithMemory(home, desired, managedRoots, checkouts, stateDir, MemoryStore{})
}

// PlanMachineWithMemory is PlanMachine with an optional writable MemoryStore for
// linking Claude Code's per-project memory folders.
func PlanMachineWithMemory(home string, desired Desired, managedRoots []string, checkouts []Checkout, stateDir string, memStore MemoryStore) Plan {
	plan := Plan{
		MCP: MCPNotes{
			Written: make(map[kernel.HarnessKind][]string),
			ByHand:  make(map[kernel.HarnessKind][]string),
		},
	}

	allLayouts := harness.Layouts()
	var present []harness.Layout
	var presentMCP []harness.Layout
	for _, l := range allLayouts {
		if !isHarnessPresent(home, l) {
			continue
		}
		if _, hasMCP := harness.MCPConfig(l.Kind); hasMCP {
			presentMCP = append(presentMCP, l)
		}
		if !l.Kind.IsHost() {
			present = append(present, l)
			plan.Agents = append(plan.Agents, toCoreHarness(l.Kind))
		}
	}
	if len(present) == 0 && len(presentMCP) == 0 && !overlay.IsT3Detected(home) {
		return plan
	}

	cfgEdits := newConfigComposer()

	if !desired.PlacementsInvalid && len(present) > 0 {
		planHomeSkills(home, present, desired, managedRoots, cfgEdits, &plan)
	}
	if desired.InstructionsSrc != "" && len(present) > 0 {
		planInstructions(home, present, desired, managedRoots, &plan)
	}
	if len(present) > 0 {
		planHooksAndClaudeSettings(home, present, desired, cfgEdits, &plan)
	}
	if !desired.PlacementsInvalid && len(present) > 0 {
		planDefs(home, present, desired, &plan)
	}
	if desired.MCP != nil && len(presentMCP) > 0 {
		planMCP(home, presentMCP, *desired.MCP, managedRoots, stateDir, cfgEdits, &plan)
	}
	cfgEdits.applyToPlan(home, &plan)
	if overlay.IsT3Detected(home) {
		planT3Themes(home, desired, &plan)
	}
	if !desired.PlacementsInvalid {
		planProjectCheckouts(home, present, checkouts, desired, managedRoots, memStore, &plan)
	}

	return plan
}

// HookFileFor returns the file Mixtape writes hooks into for kind.
// Grok Build and Copilot CLI read a folder of hook files, so Mixtape keeps its own
// `mixtape.json` beside the owner's files.
func HookFileFor(kind harness.Kind, configPath string) string {
	if kind == harness.HarnessGrok || kind == harness.HarnessCopilot {
		return filepath.Join(configPath, "mixtape.json")
	}
	return configPath
}

type configStep struct {
	what       string
	wanted     bool
	createMode fs.FileMode
	render     func(cur []byte) (harness.Change, error)
	after      func(changed bool)
}

type configComposer struct {
	order []string
	steps map[string][]configStep
}

func newConfigComposer() *configComposer {
	return &configComposer{
		steps: make(map[string][]configStep),
	}
}

func (c *configComposer) add(path string, step configStep) {
	if _, ok := c.steps[path]; !ok {
		c.order = append(c.order, path)
	}
	c.steps[path] = append(c.steps[path], step)
}

func (c *configComposer) applyToPlan(home string, plan *Plan) {
	for _, absPath := range c.order {
		steps := c.steps[absPath]
		if len(steps) == 0 {
			continue
		}
		shown := DisplayPath(home, absPath)
		info, lerr := os.Lstat(absPath)
		var orig []byte
		hasOrig := false
		if lerr == nil {
			if info.Mode()&fs.ModeSymlink != 0 {
				var wanted []string
				for _, s := range steps {
					if s.wanted {
						wanted = append(wanted, s.what)
					}
				}
				if len(wanted) > 0 {
					plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s is a link; Mixtape doesn't write %s through it", shown, strings.Join(wanted, " or ")))
				}
				continue
			}
			if !info.Mode().IsRegular() || info.Size() > 2*1024*1024 {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s isn't a small regular file; left alone", shown))
				continue
			}
			b, rErr := safefs.ReadBoundedRegular(absPath, 2*1024*1024)
			if rErr != nil {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s: %v", shown, rErr))
				continue
			}
			orig = b
			hasOrig = true
		} else if !os.IsNotExist(lerr) {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s: %v", shown, lerr))
			continue
		}

		working := orig
		existsNow := hasOrig
		var changedWhats []string
		type pendingAfter struct {
			fn      func(changed bool)
			changed bool
		}
		var afters []pendingAfter
		failed := false
		for _, s := range steps {
			var in []byte
			if existsNow {
				in = working
			}
			ch, err := s.render(in)
			if err != nil {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("couldn't plan %s in %s: %v", s.what, shown, err))
				failed = true
				break
			}
			stepChanged := false
			switch ch.Kind {
			case harness.ChangeUnchanged:
				// keep working as is
			case harness.ChangeWrite:
				working = ch.Bytes
				existsNow = true
				changedWhats = append(changedWhats, s.what)
				stepChanged = true
			case harness.ChangeRemove:
				working = nil
				existsNow = false
				changedWhats = append(changedWhats, s.what)
				stepChanged = true
			}
			if s.after != nil {
				afters = append(afters, pendingAfter{fn: s.after, changed: stepChanged})
			}
		}
		if failed || len(changedWhats) == 0 {
			continue
		}
		if !existsNow {
			if hasOrig {
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionRemoveFile,
					Path:        absPath,
					Expected:    orig,
					HasExpected: true,
					KeepBefore:  true,
					Description: fmt.Sprintf("remove %s (Mixtape's entries were all it held)", shown),
				})
				for _, a := range afters {
					a.fn(a.changed)
				}
			}
			continue
		}
		if hasOrig && bytes.Equal(orig, working) {
			continue
		}
		why := formatConfigWhy(changedWhats)
		mode := fs.FileMode(0o644)
		for _, s := range steps {
			if s.createMode != 0 {
				mode = s.createMode
			}
		}
		if hasOrig && info != nil {
			mode = info.Mode().Perm()
		}
		plan.Actions = append(plan.Actions, Action{
			Kind:        ActionWriteFile,
			Path:        absPath,
			Bytes:       working,
			Expected:    orig,
			HasExpected: hasOrig,
			Mode:        mode,
			KeepBefore:  hasOrig,
			Description: fmt.Sprintf("write %s (%s)", shown, why),
		})
		for _, a := range afters {
			a.fn(a.changed)
		}
	}
}

func formatConfigWhy(changed []string) string {
	has := func(w string) bool { return slices.Contains(changed, w) }
	if has("MCP servers") {
		if len(changed) == 1 {
			return "update Mixtape's MCP servers"
		}
		return "update Mixtape's MCP servers and skill switches"
	}
	h, sw, am := has("hooks"), has("skill switches"), has("Claude Code's AGENTS.md option")
	switch {
	case h && !sw && !am:
		return "update Mixtape's hooks"
	case !h && sw && !am:
		return "update Mixtape's skill switches"
	case !h && !sw && am:
		return "set Claude Code's AGENTS.md option"
	case h && sw && !am:
		return "update Mixtape's hooks and skill switches"
	case h && !sw && am:
		return "update Mixtape's hooks and Claude Code's AGENTS.md option"
	case !h && sw && am:
		return "update Mixtape's skill switches and Claude Code's AGENTS.md option"
	default:
		return "update Mixtape's hooks, skill switches and Claude Code's AGENTS.md option"
	}
}

func isHarnessPresent(home string, l harness.Layout) bool {
	return store.IsHarnessPresent(home, l)
}

func planHomeSkills(home string, present []harness.Layout, desired Desired, managedRoots []string, cfgEdits *configComposer, plan *Plan) {
	dirDesired := make(map[string]map[string]string)
	switchOffByHarness := make(map[harness.Kind][]harness.SwitchOff)

	layoutByKind := make(map[harness.Kind]harness.Layout, len(present))
	for _, l := range present {
		layoutByKind[l.Kind] = l
	}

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
			var skillMDPath string
			if lay, okL := layoutByKind[offKind]; okL {
				for _, relDir := range solved.Folders {
					if slices.Contains(lay.SkillDirs, relDir) {
						skillMDPath = filepath.Join(home, filepath.FromSlash(relDir), sk.Name, "SKILL.md")
						break
					}
				}
			}
			if skillMDPath != "" {
				switchOffByHarness[offKind] = append(switchOffByHarness[offKind], harness.SwitchOffAt(sk.Name, skillMDPath))
			} else {
				switchOffByHarness[offKind] = append(switchOffByHarness[offKind], harness.SwitchOffNamed(sk.Name))
			}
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
					Description: fmt.Sprintf("link %s → %s", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
				})
			case harness.SkillOpReplaceLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      op.To,
					Description: fmt.Sprintf("repoint %s from %s to %s", DisplayPath(home, linkPath), DisplayPath(home, op.From), DisplayPath(home, op.To)),
				})
			case harness.SkillOpRemoveLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionRemoveLink,
					Path:        linkPath,
					Description: fmt.Sprintf("remove link %s (it pointed at %s)", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
				})
			case harness.SkillOpAdoptDir:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        linkPath,
					Target:      op.Target,
					Description: fmt.Sprintf("replace folder %s with a link to %s (Mixtape has all its files)", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
				})
			}
		}
		for _, c := range sp.Conflicts {
			cPath := filepath.Join(absDir, c.Name)
			shown := DisplayPath(home, cPath)
			var msg string
			switch c.Kind {
			case harness.SkillConflictForeignLink:
				msg = fmt.Sprintf("%s links to %s, which Mixtape doesn't manage, so it was left alone", shown, DisplayPath(home, c.Target))
			case harness.SkillConflictNotALink:
				msg = fmt.Sprintf("%s is your own folder or file, so Mixtape didn't link its skill %s there", shown, c.Name)
			case harness.SkillConflictSourceOutsideRoots:
				msg = fmt.Sprintf("skill %s at %s is outside Mixtape's folders, so it wasn't linked", c.Name, DisplayPath(home, c.Source))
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
		targetRel := sf.Create
		for _, cand := range sf.Candidates {
			if _, statErr := os.Lstat(filepath.Join(home, filepath.FromSlash(cand))); statErr == nil {
				targetRel = cand
				break
			}
		}
		absPath := filepath.Join(home, filepath.FromSlash(targetRel))
		kind := l.Kind
		offCopy := slices.Clone(off)
		cfgEdits.add(absPath, configStep{
			what:   "skill switches",
			wanted: len(offCopy) > 0,
			render: func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(offCopy) == 0 {
					return harness.Unchanged(), nil
				}
				return harness.RenderSwitches(kind, harness.ReachHome, cur, offCopy)
			},
		})
	}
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
					Description: fmt.Sprintf("link %s → %s", DisplayPath(home, absPath), DisplayPath(home, act.Target)),
				})
			case harness.InstructionReplaceLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        absPath,
					Target:      act.To,
					Description: fmt.Sprintf("repoint %s from %s to %s", DisplayPath(home, absPath), DisplayPath(home, act.From), DisplayPath(home, act.To)),
				})
			case harness.InstructionReplaceFileWithLink:
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionSymlink,
					Path:        absPath,
					Target:      act.Target,
					Description: fmt.Sprintf("replace %s with a link to %s (all its text is there)", DisplayPath(home, absPath), DisplayPath(home, act.Target)),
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
					Description: fmt.Sprintf("write %s (add the import of the global instructions)", DisplayPath(home, absPath)),
				})
			case harness.InstructionActionConflict:
				msg := fmt.Sprintf("%s has text that isn't in the global instructions, so Mixtape kept it unlinked; Use Global instead on the hub's Instructions page adds that text first", DisplayPath(home, absPath))
				plan.Conflicts = append(plan.Conflicts, msg)
				plan.LeftAlone = append(plan.LeftAlone, msg)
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

func planHooksAndClaudeSettings(home string, present []harness.Layout, desired Desired, cfgEdits *configComposer, _ *Plan) {
	claudePresent := false
	for _, l := range present {
		if l.Kind == harness.HarnessClaudeCode {
			claudePresent = true
			break
		}
	}
	hooksForKind := func(kind harness.Kind) []harness.ManagedHook {
		coreKind := toCoreHarness(kind)
		var out []harness.ManagedHook
		for _, spec := range desired.Hooks {
			if len(spec.Harnesses) > 0 && !slices.Contains(spec.Harnesses, coreKind) {
				continue
			}
			hk := spec.Hook
			if (hk.Event == harness.HookPreToolUse || hk.Event == harness.HookPostToolUse) && len(spec.MatcherByHarness) > 0 {
				if m, ok := spec.MatcherByHarness[coreKind]; ok && m != "" {
					hk.Matcher = m
					hk.HasMatcher = true
				}
			}
			out = append(out, hk)
		}
		return out
	}

	for _, l := range present {
		if !l.HasHookConfig {
			continue
		}
		hooksFor := hooksForKind(l.Kind)
		if l.Kind == harness.HarnessGrok && claudePresent {
			viaClaude := hooksForKind(harness.HarnessClaudeCode)
			hooksFor = slices.DeleteFunc(hooksFor, func(h harness.ManagedHook) bool {
				return slices.ContainsFunc(viaClaude, func(c harness.ManagedHook) bool {
					return c.Name == h.Name && c.Event == h.Event
				})
			})
		}
		absPath := HookFileFor(l.Kind, filepath.Join(home, filepath.FromSlash(l.HookConfig)))
		kind := l.Kind
		wanted := slices.Clone(hooksFor)
		var renderFn func([]byte) (harness.Change, error)
		switch kind {
		case harness.HarnessClaudeCode, harness.HarnessGrok:
			renderFn = func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(wanted) == 0 {
					return harness.Unchanged(), nil
				}
				return harness.ClaudeHookSettings(cur, wanted)
			}
		case harness.HarnessCodex:
			renderFn = func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(wanted) == 0 {
					return harness.Unchanged(), nil
				}
				return harness.CodexHooks(cur, wanted)
			}
		case harness.HarnessAntigravity:
			renderFn = func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(wanted) == 0 {
					return harness.Unchanged(), nil
				}
				return harness.AntigravityHooks(cur, wanted)
			}
		case harness.HarnessCopilot:
			renderFn = func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(wanted) == 0 {
					return harness.Unchanged(), nil
				}
				return harness.CopilotHooks(cur, wanted)
			}
		case harness.HarnessOpenCode, harness.HarnessPi, harness.HarnessAmp,
			harness.HarnessMuse, harness.HarnessCursor,
			harness.HarnessKiro, harness.HarnessT3, harness.HarnessHerdr,
			harness.HarnessClaudeDesktop:
			// hooks are read-only for these harnesses
		}
		if renderFn != nil {
			cfgEdits.add(absPath, configStep{
				what:   "hooks",
				wanted: len(wanted) > 0,
				render: renderFn,
			})
			if kind == harness.HarnessAntigravity {
				for _, cfgDir := range store.T3AntigravityConfigDirs(home) {
					if !store.VerifyT3AntigravityConfigDir(home, cfgDir) {
						continue
					}
					profileHooks := filepath.Join(cfgDir, "hooks.json")
					if store.SymlinkPointsToGlobal(profileHooks, absPath) {
						continue
					}
					cfgEdits.add(profileHooks, configStep{
						what:       "hooks",
						wanted:     len(wanted) > 0,
						createMode: 0o600,
						render:     renderFn,
					})
				}
			}
		}
		if kind == harness.HarnessClaudeCode && desired.HasClaudeAgentsMD {
			choice := desired.ClaudeAgentsMD
			cfgEdits.add(absPath, configStep{
				what:   "Claude Code's AGENTS.md option",
				wanted: true,
				render: func(cur []byte) (harness.Change, error) {
					return harness.ClaudeAgentsMDSetting(cur, choice)
				},
			})
		}
	}
}

func planDefs(home string, present []harness.Layout, desired Desired, plan *Plan) {
	planDefSet := func(kind harness.DefKind, reach harness.Reach, defs []DesiredDef, dirsOf func(harness.Layout) []string) {
		dirDesired := make(map[string][]DesiredDef)
		for _, d := range defs {
			wantSet := make(map[harness.Kind]struct{}, len(present))
			for _, l := range present {
				if len(dirsOf(l)) == 0 {
					continue
				}
				wantSet[l.Kind] = struct{}{}
			}
			if len(wantSet) == 0 {
				continue
			}
			solved := harness.SolvePlacement(present, wantSet, reach, nil, nil)
			for _, relDir := range solved.Folders {
				dirDesired[relDir] = append(dirDesired[relDir], d)
			}
		}

		dirs := make([]string, 0, len(dirDesired))
		for relDir := range dirDesired {
			dirs = append(dirs, relDir)
		}
		slices.Sort(dirs)

		for _, relDir := range dirs {
			format, ok := harness.FormatOf(kind, relDir)
			if !ok {
				continue
			}
			absDir := filepath.Join(home, filepath.FromSlash(relDir))
			for _, d := range dirDesired[relDir] {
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
						Description: fmt.Sprintf("link %s → %s", DisplayPath(home, dst), DisplayPath(home, d.SourcePath)),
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
	planDefSet(harness.DefKindCommand, harness.ReachCommands, desired.Commands, func(l harness.Layout) []string { return l.CommandDirs })
}

func planMCP(home string, present []harness.Layout, mcp MCPDesired, managedRoots []string, stateDir string, cfgEdits *configComposer, plan *Plan) {
	mxtpBin := resolveMxtpBinary(home)
	repoRoots := append(slices.Clone(managedRoots), filepath.Join(home, "Knowledge"))

	var usableLocal []catalog.LocalServer
	for _, srv := range mcp.Local {
		if !srv.AllowsMachine(mcp.Machine) {
			continue
		}
		missingReq := false
		for _, r := range srv.Requires {
			expanded := catalog.ExpandHome(r, home)
			if _, err := os.Stat(expanded); err != nil {
				missingReq = true
				break
			}
		}
		if missingReq {
			if srv.Machines != nil {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("MCP server %s is pinned to this machine, but a path it requires is missing", srv.Name.String()))
			} else {
				plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("MCP server %s isn't set up on this machine: a path it requires is missing", srv.Name.String()))
			}
			plan.MCP.Skipped = append(plan.MCP.Skipped, srv.Name.String())
			continue
		}
		fromRepo := false
		for _, p := range catalog.PathsNamed(srv, home) {
			if isUnderAnyRoot(p, repoRoots) {
				fromRepo = true
				break
			}
		}
		if fromRepo {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("MCP server %s refused: machines can't run MCP servers from a repo yet; install its files on the machine and point to them there", srv.Name.String()))
			plan.MCP.Skipped = append(plan.MCP.Skipped, srv.Name.String())
			continue
		}
		usableLocal = append(usableLocal, srv)
	}

	for _, l := range present {
		cfgRel, hasMCP := harness.MCPConfig(l.Kind)
		if !hasMCP {
			continue
		}
		coreKind := toCoreHarness(l.Kind)
		var entries []harness.MCPEntry
		for _, srv := range usableLocal {
			if !srv.Wants(coreKind) {
				continue
			}
			slug, err := harness.NewSlug(srv.Name.String())
			if err != nil {
				continue
			}
			args := make([]string, len(srv.Args))
			for i, a := range srv.Args {
				args[i] = catalog.ExpandHome(a, home)
			}
			env := make(map[string]string, len(srv.Env))
			for k, v := range srv.Env {
				env[k] = catalog.ExpandHome(v, home)
			}
			entries = append(entries, harness.MCPEntry{
				Name:    slug,
				Command: catalog.ExpandHome(srv.Command, home),
				Args:    args,
				Env:     env,
			})
		}
		if mcp.Access != nil {
			appendGatewayEntries(l.Kind, coreKind, mcp, mxtpBin, &entries)
		}

		absPath := filepath.Join(home, filepath.FromSlash(cfgRel))
		if l.Kind == harness.HarnessClaudeCode {
			planClaudeMCPPlugin(home, absPath, entries, plan)
			continue
		}

		kind := l.Kind
		knownPath := mcpKnownFile(stateDir, kind)
		known := loadKnownMCP(knownPath)
		entriesCopy := slices.Clone(entries)
		var leave map[string]struct{}
		if mcp.Access == nil {
			leave = make(map[string]struct{})
			leave[harness.BuiltinServer] = struct{}{}
			leave[catalog.UnifiedGatewayEntry] = struct{}{}
			for _, gs := range mcp.Gateway {
				leave[gs.Name.String()] = struct{}{}
			}
		}

		cfgEdits.add(absPath, configStep{
			what:   "MCP servers",
			wanted: len(entriesCopy) > 0,
			render: func(cur []byte) (harness.Change, error) {
				if len(cur) == 0 && len(entriesCopy) == 0 {
					return harness.Unchanged(), nil
				}
				res, err := harness.RenderMCPKnown(kind, cur, entriesCopy, leave, known)
				if err != nil {
					return harness.Unchanged(), err
				}
				if len(res.HandMade) > 0 {
					plan.MCP.ByHand[coreKind] = slices.Clone(res.HandMade)
					for _, name := range res.HandMade {
						msg := fmt.Sprintf("MCP server %s is set up by hand in %s, so Mixtape left it alone; remove it there to let Mixtape manage it", name, DisplayPath(home, absPath))
						plan.Conflicts = append(plan.Conflicts, msg)
						plan.LeftAlone = append(plan.LeftAlone, msg)
					}
				}
				writtenNames := make([]string, 0, len(entriesCopy))
				for _, e := range entriesCopy {
					if !slices.Contains(res.HandMade, e.Name.String()) {
						writtenNames = append(writtenNames, e.Name.String())
					}
				}
				plan.MCP.Written[coreKind] = writtenNames
				return res.Change, nil
			},
			after: func(changed bool) {
				if !changed || knownPath == "" {
					return
				}
				nextKnown := make(harness.Known)
				for _, e := range entriesCopy {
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
						Description: fmt.Sprintf("write %s (record Mixtape's MCP servers)", DisplayPath(home, knownPath)),
					})
				}
			},
		})
	}
}

func appendGatewayEntries(kind harness.Kind, coreKind kernel.HarnessKind, mcp MCPDesired, mxtpBin string, entries *[]harness.MCPEntry) {
	if mcp.Access == nil {
		return
	}
	var allowed []catalog.GatewayServer
	for _, gs := range mcp.Gateway {
		if gs.Wants(coreKind) && gs.AllowsMachine(mcp.Machine) {
			allowed = append(allowed, gs)
		}
	}
	hasEntry := func(name string) bool {
		for _, e := range *entries {
			if e.Name.String() == name {
				return true
			}
		}
		return false
	}
	makeRef := func(server string) harness.GatewayRef {
		return harness.GatewayRef{
			URL:         mcp.Access.Base + server,
			TokenFile:   filepath.Join(mcp.Access.Dir, "token"),
			AuthFile:    filepath.Join(mcp.Access.Dir, "auth"),
			HeadersFile: filepath.Join(mcp.Access.Dir, "headers.json"),
		}
	}

	if harness.ReadsTokenFile(kind) {
		if !hasEntry(harness.BuiltinServer) {
			if slug, err := harness.NewSlug(harness.BuiltinServer); err == nil {
				*entries = append(*entries, harness.GatewayMCPEntry(slug, makeRef(harness.BuiltinServer)))
			}
		}
		switch mcp.Mode {
		case catalog.GatewayModeUnified:
			if len(allowed) > 0 && !hasEntry(catalog.UnifiedGatewayEntry) {
				if slug, err := harness.NewSlug(catalog.UnifiedGatewayEntry); err == nil {
					*entries = append(*entries, harness.GatewayMCPEntry(slug, makeRef(catalog.MetaServer)))
				}
			}
		case catalog.GatewayModePerServer:
			for _, gs := range allowed {
				if hasEntry(gs.Name.String()) {
					continue
				}
				if slug, err := harness.NewSlug(gs.Name.String()); err == nil {
					*entries = append(*entries, harness.GatewayMCPEntry(slug, makeRef(gs.Name.String())))
				}
			}
		}
		return
	}

	if kind == harness.HarnessClaudeDesktop && mxtpBin != "" {
		if !hasEntry(harness.BuiltinServer) {
			if slug, err := harness.NewSlug(harness.BuiltinServer); err == nil {
				*entries = append(*entries, harness.MCPEntry{
					Name:    slug,
					Command: mxtpBin,
					Args:    []string{"mcp-stdio"},
				})
			}
		}
		switch mcp.Mode {
		case catalog.GatewayModeUnified:
			if len(allowed) > 0 && !hasEntry(catalog.UnifiedGatewayEntry) {
				if slug, err := harness.NewSlug(catalog.UnifiedGatewayEntry); err == nil {
					*entries = append(*entries, harness.MCPEntry{
						Name:    slug,
						Command: mxtpBin,
						Args:    []string{"mcp-stdio", "--server", catalog.MetaServer},
					})
				}
			}
		case catalog.GatewayModePerServer:
			for _, gs := range allowed {
				if hasEntry(gs.Name.String()) {
					continue
				}
				if slug, err := harness.NewSlug(gs.Name.String()); err == nil {
					*entries = append(*entries, harness.MCPEntry{
						Name:    slug,
						Command: mxtpBin,
						Args:    []string{"mcp-stdio", "--server", gs.Name.String()},
					})
				}
			}
		}
		return
	}

	if mcp.Mode == catalog.GatewayModeUnified && mxtpBin != "" {
		if !hasEntry(harness.BuiltinServer) {
			if slug, err := harness.NewSlug(harness.BuiltinServer); err == nil {
				*entries = append(*entries, harness.MCPEntry{
					Name:    slug,
					Command: mxtpBin,
					Args:    []string{"mcp-proxy", harness.BuiltinServer},
				})
			}
		}
		if len(allowed) > 0 && !hasEntry(catalog.UnifiedGatewayEntry) {
			if slug, err := harness.NewSlug(catalog.UnifiedGatewayEntry); err == nil {
				*entries = append(*entries, harness.MCPEntry{
					Name:    slug,
					Command: mxtpBin,
					Args:    []string{"mcp-proxy", catalog.MetaServer},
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

const projectOwnSkillsDir = ".agents/skills"

func projectHolders(present []harness.Layout, co Checkout, name string) []string {
	holders := []string{projectOwnSkillsDir}
	for _, l := range present {
		for _, d := range l.ProjectSkillDirs {
			if !slices.Contains(holders, d) && co.Covers(d+"/"+name) {
				holders = append(holders, d)
			}
		}
	}
	return holders
}

func relativeLinkTarget(dir, target, coRoot string) string {
	cleanRoot := filepath.Clean(coRoot)
	cleanTarget := filepath.Clean(target)
	if cleanTarget == cleanRoot || strings.HasPrefix(cleanTarget, cleanRoot+string(filepath.Separator)) {
		if rel, err := filepath.Rel(dir, cleanTarget); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return target
}

func managedSkillSourceRoots(managedRoots []string, desired Desired) []string {
	seen := make(map[string]struct{}, len(managedRoots)*3)
	var out []string
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if clean == "" || !filepath.IsAbs(clean) {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	for _, r := range managedRoots {
		clean := filepath.Clean(r)
		if clean == "" || !filepath.IsAbs(clean) {
			continue
		}
		add(filepath.Join(clean, "knowledge", "skills"))
		add(filepath.Join(clean, "public-skills"))
		add(filepath.Join(clean, "skills"))
		if base := filepath.Base(clean); base == "public-skills" || base == "skills" || base == "builtin-skills" {
			add(clean)
		}
	}
	for _, sk := range desired.Skills {
		if sk.SourceDir == "" {
			continue
		}
		cleanSrc := filepath.Clean(sk.SourceDir)
		if filepath.Base(cleanSrc) != sk.Name {
			continue
		}
		if isUnderAnyRoot(cleanSrc, managedRoots) {
			add(filepath.Dir(cleanSrc))
		}
	}
	return out
}

func planProjectCheckouts(home string, present []harness.Layout, checkouts []Checkout, desired Desired, managedRoots []string, memStore MemoryStore, plan *Plan) {
	allProjectSkillDirs := make(map[string]struct{})
	for _, l := range harness.Layouts() {
		for _, d := range l.ProjectSkillDirs {
			allProjectSkillDirs[d] = struct{}{}
		}
	}
	skillRoots := managedSkillSourceRoots(managedRoots, desired)

	for _, co := range checkouts {
		coSlug, slugErr := kernel.NewSlug(co.Name)
		if slugErr != nil {
			continue
		}
		shownCo := DisplayPath(home, co.Dir)
		if co.TrackedErr != "" {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s was left alone: %s", shownCo, co.TrackedErr))
			continue
		}

		ownSkills := skillsInWithManagedRoots(filepath.Join(co.Dir, filepath.FromSlash(projectOwnSkillsDir)), co.Dir, skillRoots, co.Covers, &plan.Conflicts, &plan.Typed)
		dirDesired := make(map[string]map[string]string)
		addWanted := func(relDir, name, src string) {
			if _, ok := dirDesired[relDir]; !ok {
				dirDesired[relDir] = make(map[string]string)
			}
			dirDesired[relDir][name] = src
		}

		// 1. Project's own skills in .agents/skills/.
		ownNames := make([]string, 0, len(ownSkills))
		for n := range ownSkills {
			ownNames = append(ownNames, n)
		}
		slices.Sort(ownNames)
		projHome := catalog.ProjectHome(coSlug)
		for _, name := range ownNames {
			src := ownSkills[name]
			wantSet := make(map[harness.Kind]struct{}, len(present))
			var pl catalog.Placement
			if skSlug, sErr := kernel.NewSlug(name); sErr == nil {
				pl = desired.Placements.Of(projHome, skSlug)
			}
			machineOff := desired.Machine != "" && pl.MachineModeFor(desired.Machine) == catalog.MachineModeOff
			if !machineOff {
				for _, l := range present {
					if l.Kind.IsHost() {
						continue
					}
					if pl.Wants(toCoreHarness(l.Kind)) {
						wantSet[l.Kind] = struct{}{}
					}
				}
			}
			holders := projectHolders(present, co, name)
			solved := harness.SolvePlacement(present, wantSet, harness.ReachProject, holders, func(k harness.Kind) bool {
				return harness.CanSwitchOff(k, harness.ReachProject)
			})
			for _, relDir := range solved.Folders {
				addWanted(relDir, name, src)
			}
		}

		// 2. Global skills restricted to this project (only-projects).
		for _, sk := range desired.Skills {
			if sk.Placement.OnlyProjects == nil || !sk.Placement.LinkedInto(coSlug) {
				continue
			}
			if _, shadowed := ownSkills[sk.Name]; shadowed {
				msg := fmt.Sprintf("%s has its own skill %s, so the global skill of that name isn't linked there", co.Dir, sk.Name)
				plan.Conflicts = append(plan.Conflicts, msg)
				plan.Typed = append(plan.Typed, catalog.ReportedProblem{
					Kind: catalog.ProblemSkillShadowed{Name: sk.Name, Project: coSlug.String()},
					Text: msg,
				})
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
			solved := harness.SolvePlacement(present, wantSet, harness.ReachProject, nil, func(k harness.Kind) bool {
				return harness.CanSwitchOff(k, harness.ReachProject)
			})
			for _, relDir := range solved.Folders {
				addWanted(relDir, sk.Name, sk.SourceDir)
			}
		}

		excludePath := filepath.Join(co.Dir, ".git", "info", "exclude")
		if err := safefs.CheckNoSymlinksAlong(excludePath); err != nil {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s: %v", DisplayPath(home, excludePath), err))
			planProjectMemory(home, co, managedRoots, memStore, plan)
			continue
		}
		curBytes, readErr := safefs.ReadBoundedRegular(excludePath, 1024*1024)
		if readErr != nil && !os.IsNotExist(readErr) {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s: %v", DisplayPath(home, excludePath), readErr))
			planProjectMemory(home, co, managedRoots, memStore, plan)
			continue
		}
		listed := listedExclude(string(curBytes))

		// Ensure stale Mixtape-managed links in previously used folders are also cleaned up.
		for rel := range listed {
			if idx := strings.LastIndexByte(rel, '/'); idx > 0 {
				folder := rel[:idx]
				if _, knownDir := allProjectSkillDirs[folder]; knownDir {
					if _, ok := dirDesired[folder]; !ok {
						dirDesired[folder] = map[string]string{}
					}
				}
			}
		}

		folders := make([]string, 0, len(dirDesired))
		for f := range dirDesired {
			folders = append(folders, f)
		}
		slices.Sort(folders)

		var keepExclude []string
		var linkActions []Action
		for _, folder := range folders {
			wanted := dirDesired[folder]
			dir := filepath.Join(co.Dir, filepath.FromSlash(folder))
			roots := slices.Clone(managedRoots)
			if folder != projectOwnSkillsDir {
				roots = append(roots, filepath.Join(co.Dir, filepath.FromSlash(projectOwnSkillsDir)))
			}
			current := readSkillEntries(dir)
			sp := harness.PlanSkillLinksAdopting(dir, current, wanted, nil, roots)
			refused := make(map[string]struct{})
			dirShown := DisplayPath(home, dir)
			for _, c := range sp.Conflicts {
				refused[c.Name] = struct{}{}
				var msg string
				switch c.Kind {
				case harness.SkillConflictNotALink:
					msg = fmt.Sprintf("%s/%s is your own folder or file, so Mixtape left it alone", dirShown, c.Name)
				case harness.SkillConflictForeignLink:
					msg = fmt.Sprintf("%s/%s links to %s, which Mixtape doesn't manage, so it was left alone", dirShown, c.Name, DisplayPath(home, c.Target))
				case harness.SkillConflictSourceOutsideRoots:
					msg = fmt.Sprintf("skill %s's source %s is outside Mixtape's copies, so it wasn't linked", c.Name, DisplayPath(home, c.Source))
				}
				if msg != "" {
					plan.Conflicts = append(plan.Conflicts, msg)
					plan.LeftAlone = append(plan.LeftAlone, msg)
				}
			}
			for _, op := range sp.Ops {
				relEntry := folder + "/" + op.Name
				if co.Covers(relEntry) {
					if op.Kind != harness.SkillOpRemoveLink {
						plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s/%s is tracked by git, so Mixtape left it alone", dirShown, op.Name))
						refused[op.Name] = struct{}{}
					}
					continue
				}
				linkPath := filepath.Join(dir, op.Name)
				switch op.Kind {
				case harness.SkillOpRemoveLink:
					if _, wasListed := listed[relEntry]; wasListed {
						linkActions = append(linkActions, Action{
							Kind:        ActionRemoveLink,
							Path:        linkPath,
							Description: fmt.Sprintf("remove link %s (it pointed at %s)", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
						})
					}
				case harness.SkillOpCreateLink:
					target := relativeLinkTarget(dir, op.Target, co.Dir)
					linkActions = append(linkActions, Action{
						Kind:        ActionSymlink,
						Path:        linkPath,
						Target:      target,
						Description: fmt.Sprintf("link %s → %s", DisplayPath(home, linkPath), DisplayPath(home, op.Target)),
					})
				case harness.SkillOpReplaceLink:
					target := relativeLinkTarget(dir, op.To, co.Dir)
					linkActions = append(linkActions, Action{
						Kind:        ActionSymlink,
						Path:        linkPath,
						Target:      target,
						Description: fmt.Sprintf("repoint %s from %s to %s", DisplayPath(home, linkPath), DisplayPath(home, op.From), DisplayPath(home, op.To)),
					})
				case harness.SkillOpAdoptDir:
					// Leave existing unmanaged directory alone in checkout.
				}
			}
			wantedNames := make([]string, 0, len(wanted))
			for n := range wanted {
				if _, isRef := refused[n]; !isRef {
					wantedNames = append(wantedNames, n)
				}
			}
			slices.Sort(wantedNames)
			for _, n := range wantedNames {
				keepExclude = append(keepExclude, "/"+folder+"/"+n)
			}
		}

		// Write .git/info/exclude BEFORE creating links so git status stays clean.
		if len(keepExclude) > 0 || len(listed) > 0 {
			nextText := reconcileProjectExclude(string(curBytes), keepExclude, allProjectSkillDirs)
			if nextText != string(curBytes) {
				plan.Actions = append(plan.Actions, Action{
					Kind:        ActionWriteFile,
					Path:        excludePath,
					Bytes:       []byte(nextText),
					Expected:    curBytes,
					HasExpected: readErr == nil,
					Mode:        0o644,
					Description: fmt.Sprintf("write %s (keep Mixtape's links out of git status)", DisplayPath(home, excludePath)),
				})
			}
		}
		plan.Actions = append(plan.Actions, linkActions...)

		// 3. Project memory folder linking when memory_store is configured.
		planProjectMemory(home, co, managedRoots, memStore, plan)
	}
}

func planProjectMemory(home string, co Checkout, managedRoots []string, memStore MemoryStore, plan *Plan) {
	if memStore.Dir == "" {
		return
	}
	link := harness.ClaudeProjectMemory(home, co.Dir)
	target := filepath.Join(memStore.Dir, "memory", "projects", co.Name)
	shown := DisplayPath(home, link)
	targetInfo, tErr := os.Lstat(target)
	targetOK := tErr == nil && targetInfo != nil && targetInfo.IsDir()

	info, lerr := os.Lstat(link)
	if os.IsNotExist(lerr) {
		if targetOK {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionSymlink,
				Path:        link,
				Target:      target,
				Description: fmt.Sprintf("link %s → %s", shown, DisplayPath(home, target)),
			})
		}
		return
	}
	if lerr != nil {
		plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s: %v", shown, lerr))
		return
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		raw, rlErr := os.Readlink(link)
		if rlErr != nil {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("can't read %s", shown))
			return
		}
		at := raw
		if !filepath.IsAbs(at) {
			at = filepath.Join(filepath.Dir(link), raw)
		}
		if filepath.Clean(at) == filepath.Clean(target) {
			return
		}
		roots := append(slices.Clone(managedRoots), memStore.Dir)
		if !isUnderAnyRoot(at, roots) {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s links to %s, which Mixtape doesn't manage, so it was left alone", shown, DisplayPath(home, at)))
		} else if targetOK {
			plan.Actions = append(plan.Actions, Action{
				Kind:        ActionSymlink,
				Path:        link,
				Target:      target,
				Description: fmt.Sprintf("repoint %s from %s to %s", shown, DisplayPath(home, at), DisplayPath(home, target)),
			})
		}
		return
	}
	if !info.IsDir() {
		plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s isn't a folder, so Mixtape left it alone", shown))
		return
	}

	tree, treeErr := store.ReadTree(link)
	if treeErr != nil || len(tree.Skipped) > 0 {
		plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s holds links or other things besides notes, so Mixtape left it alone", shown))
		return
	}
	for _, f := range tree.Files {
		if strings.Contains(f.Rel, "/") || !strings.HasSuffix(f.Rel, ".md") {
			plan.Conflicts = append(plan.Conflicts, fmt.Sprintf("%s holds files that aren't notes, so Mixtape left it alone", shown))
			return
		}
	}
	theirs := make(map[string][]byte)
	if targetOK {
		if tTree, err := store.ReadTree(target); err == nil {
			for _, f := range tTree.Files {
				theirs[f.Rel] = f.Bytes
			}
		}
	}
	missing := 0
	for _, f := range tree.Files {
		if tb, ok := theirs[f.Rel]; !ok || !bytes.Equal(tb, f.Bytes) {
			missing++
		}
	}
	if missing > 0 {
		var text string
		if missing == 1 {
			text = fmt.Sprintf("1 note in %s isn't in Mixtape yet, so the folder stays; bring it in from the hub's Memory page", shown)
		} else {
			text = fmt.Sprintf("%d notes in %s aren't in Mixtape yet, so the folder stays; bring them in from the hub's Memory page", missing, shown)
		}
		plan.Typed = append(plan.Typed, catalog.ReportedProblem{
			Kind: catalog.ProblemNotesToBringIn{Count: missing, Folders: 1},
			Text: text,
		})
		plan.Conflicts = append(plan.Conflicts, text)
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
		harness.HarnessGrok, harness.HarnessCursor,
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
