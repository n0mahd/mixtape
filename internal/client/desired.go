package client

import (
	"fmt"
	"os"
	"os/exec"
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

// DesiredSkill represents one global skill resolved from the synced copies (or built-in).
type DesiredSkill struct {
	Name      string
	SourceDir string
	BuiltIn   bool
	Placement catalog.Placement
	Requires  []string
}

// HookSpec represents one resolved global hook with optional machine/harness filters.
type HookSpec struct {
	Hook      harness.ManagedHook
	Harnesses []kernel.HarnessKind
	Machines  []string
	Requires  []string
}

// DesiredDef represents one slash command or subagent definition from Knowledge.
type DesiredDef struct {
	Kind       harness.DefKind
	Name       string
	SourcePath string
	Text       string
	Def        *harness.Definition
}

// MCPDesired holds the resolved MCP server list and optional gateway access for this machine.
type MCPDesired struct {
	Machine string
	Local   []catalog.LocalServer
	Gateway []catalog.GatewayServer
	Mode    catalog.GatewayMode
	Access  *GatewayAccess
}

// DesiredT3Theme represents a T3 Code theme file to sync to ~/.t3/userdata/themes/.
type DesiredT3Theme struct {
	Filename string
	Bytes    []byte
	BuiltIn  bool
}

// Desired holds everything a sync pass intends to link or configure on this machine.
type Desired struct {
	Skills          []DesiredSkill
	Instructions    string
	InstructionsSrc string
	ClaudeAgentsMD  harness.ClaudeAgentsMD
	Hooks           []HookSpec
	Commands        []DesiredDef
	Subagents       []DesiredDef
	MCP             *MCPDesired
	T3Themes        []DesiredT3Theme
	T3Keybindings   []byte
	HasT3Keybind    bool
	ArtifactsOn     bool
	Problems        []string
	Typed           []catalog.ReportedProblem
	MissingRequires map[string][]string
}

// ReadDesired loads skills, placements, instructions, hooks, commands, subagents,
// MCP servers, and T3 themes from the synced Knowledge and PublicSkills copies.
func ReadDesired(knowledgeDir, publicDir string) Desired {
	out := Desired{
		ClaudeAgentsMD:  harness.ClaudeAgentsMDWhenNoClaudeMD,
		MissingRequires: make(map[string][]string),
	}
	if knowledgeDir == "" && publicDir == "" {
		return out
	}

	srcs := store.Sources{
		Knowledge:    knowledgeDir,
		PublicSkills: publicDir,
	}
	cat := store.LoadCatalog(srcs)
	for _, p := range cat.Problems {
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %s", p.Path, p.Message))
	}

	seenSkills := make(map[string]int)
	for _, sk := range cat.Skills {
		var baseDir string
		switch sk.Home.Kind {
		case catalog.SkillHomePrivate:
			baseDir = filepath.Join(knowledgeDir, "skills", sk.Name.String())
		case catalog.SkillHomePublic:
			baseDir = filepath.Join(publicDir, "skills", sk.Name.String())
		case catalog.SkillHomeProject:
			continue
		default:
			continue
		}
		if _, statErr := os.Stat(filepath.Join(baseDir, "SKILL.md")); statErr != nil {
			continue
		}
		name := sk.Name.String()
		if _, dup := seenSkills[name]; dup {
			msg := fmt.Sprintf("skill %s is in both the knowledge repo and the public skills repo; using the knowledge copy", name)
			out.Problems = append(out.Problems, msg)
			out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemSkillSkipped{Name: name}, Text: msg})
			continue
		}
		placement := cat.Placements.Of(sk.Home, sk.Name)
		seenSkills[name] = len(out.Skills)
		out.Skills = append(out.Skills, DesiredSkill{
			Name:      name,
			SourceDir: baseDir,
			Placement: placement,
			Requires:  slices.Clone(sk.Requires),
		})
	}

	if knowledgeDir != "" {
		agentsPath := filepath.Join(knowledgeDir, "AGENTS.md")
		if raw, err := safefs.ReadBoundedRegular(agentsPath, 2*1024*1024); err == nil {
			out.Instructions = string(raw)
			out.InstructionsSrc = agentsPath
		}
		if raw, err := safefs.ReadBoundedRegular(filepath.Join(knowledgeDir, "mixtape", "settings.toml"), 64*1024); err == nil {
			doc := parseSimpleTOML(string(raw))
			if modeStr := doc.getString("", "claude_reads_agents_md"); modeStr != "" {
				if choice, ok := harness.ClaudeAgentsMDChoice(modeStr); ok {
					out.ClaudeAgentsMD = choice
				}
			}
		}
		for _, hk := range cat.Hooks {
			if !hk.Scope.IsGlobal() {
				continue
			}
			if !hk.Manifest.Enabled {
				continue
			}
			ev, ok := mapCatalogHookEvent(hk.Manifest.Event)
			if !ok {
				continue
			}
			slug, slugErr := harness.NewSlug(hk.Name.String())
			if slugErr != nil {
				continue
			}
			script := hk.Manifest.Run
			if hk.ScriptPresent && !filepath.IsAbs(script) && !strings.Contains(script, " ") {
				script = filepath.Join(knowledgeDir, "hooks", hk.Name.String(), script)
			}
			mh := harness.ManagedHook{
				Name:   slug,
				Event:  ev,
				Script: script,
			}
			if hk.Manifest.Matcher != nil && *hk.Manifest.Matcher != "" {
				mh.Matcher = *hk.Manifest.Matcher
				mh.HasMatcher = true
			}
			if hk.Manifest.Timeout != nil && *hk.Manifest.Timeout > 0 {
				if secs, okT := harness.NormalizeTimeoutSecs(uint64(*hk.Manifest.Timeout)); okT {
					mh.Timeout = secs
					mh.HasTimeout = true
				}
			}
			if hk.Manifest.Replaces != nil && *hk.Manifest.Replaces != "" {
				mh.Replaces = *hk.Manifest.Replaces
				mh.HasReplaces = true
			}
			out.Hooks = append(out.Hooks, HookSpec{
				Hook:      mh,
				Harnesses: slices.Clone(hk.Manifest.Harnesses),
				Machines:  slices.Clone(hk.Manifest.Machines),
			})
		}

		out.Commands = readDesiredDefs(filepath.Join(knowledgeDir, "commands"), harness.DefKindCommand)
		out.Subagents = readDesiredDefs(filepath.Join(knowledgeDir, "agents"), harness.DefKindAgent)

		if mcpText, err := store.ReadMCPFile(knowledgeDir); err == nil && strings.TrimSpace(mcpText) != "" {
			list := store.ParseMCP(mcpText)
			for _, p := range list.Unparsed {
				if p.Server != "" {
					out.Problems = append(out.Problems, fmt.Sprintf("MCP server %s skipped: %s", p.Server, p.Reason))
				} else {
					out.Problems = append(out.Problems, p.Reason)
				}
			}
			out.MCP = &MCPDesired{
				Local:   list.Servers,
				Gateway: list.Gateway,
				Mode:    list.GatewayMode,
			}
		} else {
			out.MCP = &MCPDesired{Mode: catalog.GatewayModePerServer}
		}

		out.ArtifactsOn = ArtifactsEnabledInKnowledge(knowledgeDir)
		readDesiredT3(knowledgeDir, &out)
	}

	return out
}

func readDesiredDefs(dir string, kind harness.DefKind) []DesiredDef {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []DesiredDef
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".md")
		full := filepath.Join(dir, entry.Name())
		raw, rErr := safefs.ReadBoundedRegular(full, 512*1024)
		if rErr != nil {
			continue
		}
		text := string(raw)
		def, pErr := harness.ParseDefinition(text)
		if pErr != nil {
			continue
		}
		out = append(out, DesiredDef{
			Kind:       kind,
			Name:       name,
			SourcePath: full,
			Text:       text,
			Def:        def,
		})
	}
	slices.SortFunc(out, func(a, b DesiredDef) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func readDesiredT3(knowledgeDir string, out *Desired) {
	seen := make(map[string]struct{})
	themesDir := filepath.Join(knowledgeDir, "t3", "themes")
	if entries, err := os.ReadDir(themesDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			raw, rErr := safefs.ReadBoundedRegular(filepath.Join(themesDir, entry.Name()), 512*1024)
			if rErr != nil {
				continue
			}
			if vErr := harness.ValidateThemeJSON(string(raw)); vErr != nil {
				out.Problems = append(out.Problems, fmt.Sprintf("t3 theme %s skipped: %v", entry.Name(), vErr))
				continue
			}
			seen[entry.Name()] = struct{}{}
			out.T3Themes = append(out.T3Themes, DesiredT3Theme{
				Filename: entry.Name(),
				Bytes:    raw,
			})
		}
	}
	for _, asset := range overlay.BuiltinT3Themes {
		if _, exists := seen[asset.Name]; exists {
			continue
		}
		out.T3Themes = append(out.T3Themes, DesiredT3Theme{
			Filename: asset.Name,
			Bytes:    []byte(asset.Content),
			BuiltIn:  true,
		})
	}
	kbPath := filepath.Join(knowledgeDir, "t3", "keybindings.json")
	if raw, err := safefs.ReadBoundedRegular(kbPath, 256*1024); err == nil {
		if vErr := harness.ValidateKeybindingsJSON(string(raw)); vErr != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("t3 keybindings.json skipped: %v", vErr))
		} else {
			out.T3Keybindings = raw
			out.HasT3Keybind = true
		}
	}
}

// AddBuiltins stages the read-only built-in skills (`mixtape`, `dream`, and
// `mixtape-artifacts` + its nudge hook when Artifacts is on) into desired unless
// the owner already defined a skill/hook with the same name.
func AddBuiltins(paths Paths, desired *Desired, writeFiles bool) []string {
	var problems []string
	hasSkill := func(name string) bool {
		for _, s := range desired.Skills {
			if s.Name == name {
				return true
			}
		}
		return false
	}
	hasHook := func(name string) bool {
		for _, h := range desired.Hooks {
			if h.Hook.Name.String() == name {
				return true
			}
		}
		return false
	}

	addSkill := func(name, content string) {
		if hasSkill(name) {
			return
		}
		dir := filepath.Join(paths.BuiltinSkills, name)
		if writeFiles {
			if written, err := EnsureBuiltinSkill(paths.BuiltinSkills, name, content); err != nil {
				problems = append(problems, fmt.Sprintf("couldn't write built-in skill %s: %v", name, err))
				return
			} else {
				dir = written
			}
		}
		desired.Skills = append(desired.Skills, DesiredSkill{
			Name:      name,
			SourceDir: dir,
			BuiltIn:   true,
		})
	}

	addSkill(BuiltinSkillName, BuiltinMixtapeSkillMD)
	addSkill(BuiltinDreamSkillName, BuiltinDreamSkillMD)

	if desired.ArtifactsOn {
		addSkill(BuiltinArtifactsName, BuiltinArtifactsSkillMD)
		if !hasHook(BuiltinArtifactsName) {
			script := filepath.Join(paths.BuiltinHooks, "artifacts", "run.sh")
			if writeFiles {
				if written, err := EnsureArtifactsWrapper(paths.Home, paths.BuiltinHooks); err != nil {
					problems = append(problems, fmt.Sprintf("couldn't write built-in artifacts hook: %v", err))
				} else {
					script = written
				}
			}
			desired.Hooks = append(desired.Hooks, ArtifactsNudgeHook(script))
		}
	}
	return problems
}

// KeepWhatRunsHere filters desired skills and hooks according to machine-specific
// placement rules (`machines-on`/`machines-off`) and `requires` binaries/paths.
// Returns human-readable skip notes.
func (d *Desired) KeepWhatRunsHere(home, machine string) []string {
	var skipped []string

	keptSkills := make([]DesiredSkill, 0, len(d.Skills))
	for _, sk := range d.Skills {
		if slices.Contains(sk.Placement.MachinesOff, machine) {
			continue
		}
		forcedOn := slices.Contains(sk.Placement.MachinesOn, machine)
		missing := missingRequires(home, sk.Requires)
		if len(missing) > 0 {
			d.MissingRequires[sk.Name] = missing
			if !forcedOn {
				msg := fmt.Sprintf("skill %s skipped here: requires %s", sk.Name, strings.Join(missing, ", "))
				skipped = append(skipped, msg)
				d.Typed = append(d.Typed, catalog.ReportedProblem{Kind: catalog.ProblemSkillSkipped{Name: sk.Name}, Text: msg})
				continue
			}
		}
		keptSkills = append(keptSkills, sk)
	}
	d.Skills = keptSkills

	keptHooks := make([]HookSpec, 0, len(d.Hooks))
	for _, hk := range d.Hooks {
		if len(hk.Machines) > 0 && !slices.Contains(hk.Machines, machine) {
			continue
		}
		if missing := missingRequires(home, hk.Requires); len(missing) > 0 {
			msg := fmt.Sprintf("hook %s skipped here: requires %s", hk.Hook.Name.String(), strings.Join(missing, ", "))
			skipped = append(skipped, msg)
			d.Typed = append(d.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hk.Hook.Name.String()}, Text: msg})
			continue
		}
		keptHooks = append(keptHooks, hk)
	}
	d.Hooks = keptHooks
	return skipped
}

func missingRequires(home string, reqs []string) []string {
	var missing []string
	for _, req := range reqs {
		r := strings.TrimSpace(req)
		if r == "" {
			continue
		}
		if strings.HasPrefix(r, "~/") || strings.HasPrefix(r, "/") {
			target := r
			if expanded, ok := expandHome(home, r); ok {
				target = expanded
			}
			if _, err := os.Stat(target); err != nil {
				missing = append(missing, r)
			}
		} else {
			if _, err := exec.LookPath(r); err != nil {
				missing = append(missing, r)
			}
		}
	}
	return missing
}

func mapCatalogHookEvent(ev catalog.HookEvent) (harness.HookEvent, bool) {
	switch ev {
	case catalog.HookSessionStart:
		return harness.HookSessionStart, true
	case catalog.HookUserPrompt:
		return harness.HookUserPrompt, true
	case catalog.HookPreToolUse:
		return harness.HookPreToolUse, true
	case catalog.HookPostToolUse:
		return harness.HookPostToolUse, true
	case catalog.HookStop:
		return harness.HookStop, true
	default:
		return 0, false
	}
}
