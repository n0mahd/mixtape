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
	Hook             harness.ManagedHook
	Harnesses        []kernel.HarnessKind
	Machines         []string
	Requires         []string
	Needs            hookNeeds
	MatcherByHarness map[kernel.HarnessKind]string
}

type hookWrappedScript struct {
	path        catalog.PathAt
	interpreter bool
}

type hookNeeds struct {
	scripts []hookWrappedScript
	paths   []catalog.PathAt
	unsure  string
}

// DesiredDef represents one slash command definition from Knowledge.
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
	Skills            []DesiredSkill
	ExcludedSkills    map[string]struct{}
	Machine           string
	Placements        catalog.Placements
	PlacementsInvalid bool
	Instructions      string
	InstructionsSrc   string
	ClaudeAgentsMD    harness.ClaudeAgentsMD
	HasClaudeAgentsMD bool
	Hooks             []HookSpec
	Commands          []DesiredDef
	MCP               *MCPDesired
	T3Themes          []DesiredT3Theme
	T3Keybindings     []byte
	HasT3Keybind      bool
	ArtifactsOn       bool
	Problems          []string
	Typed             []catalog.ReportedProblem
	MissingRequires   map[string][]string
}

// skillsIn scans dir (inside repo) for skill folders, validating each with
// store.InstallableFolder and reporting skipped skills with ProblemSkillSkipped.
func skillsIn(dir, repo string, problems *[]string, typed *[]catalog.ReportedProblem) map[string]string {
	return skillsInWithManagedRoots(dir, repo, nil, problems, typed)
}

// skillsInWithManagedRoots is skillsIn, additionally skipping symlinks that point
// directly to a Mixtape-managed global skill source folder (<managedRoot>/<name>)
// without loading them as project-owned skills or emitting external-symlink errors.
func skillsInWithManagedRoots(dir, repo string, managedSkillRoots []string, problems *[]string, typed *[]catalog.ReportedProblem) map[string]string {
	skip := func(name, text string) {
		*problems = append(*problems, text)
		*typed = append(*typed, catalog.ReportedProblem{
			Kind: catalog.ProblemSkillSkipped{Name: name},
			Text: text,
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		meta, lerr := os.Lstat(path)
		if lerr != nil {
			continue
		}
		isLink := meta.Mode()&os.ModeSymlink != 0
		if isLink && len(managedSkillRoots) > 0 && isManagedSkillSymlink(dir, name, managedSkillRoots) {
			continue
		}
		_, mdErr := os.Lstat(filepath.Join(path, "SKILL.md"))
		hasEntry := mdErr == nil
		if !isLink && (!meta.IsDir() || !hasEntry) {
			continue
		}
		if instErr := store.InstallableFolder(path, "SKILL.md", repo); instErr != nil {
			skip(name, fmt.Sprintf("skill %s skipped: %v", name, instErr))
			continue
		}
		if _, slugErr := kernel.NewSlug(name); slugErr != nil {
			skip(name, fmt.Sprintf("skill folder %q skipped: its name isn't lowercase-with-hyphens", name))
			continue
		}
		if name == harness.ClaudePluginName {
			skip(name, fmt.Sprintf("skill %s skipped: the name is kept for Mixtape's MCP plugin in Claude Code", name))
			continue
		}
		out[name] = path
	}
	return out
}

func isManagedSkillSymlink(scanDir, entryName string, skillRoots []string) bool {
	if _, err := kernel.NewSlug(entryName); err != nil {
		return false
	}
	rawTarget, err := os.Readlink(filepath.Join(scanDir, entryName))
	if err != nil || !isCleanSymlinkTarget(rawTarget) {
		return false
	}
	resolved := rawTarget
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(scanDir, resolved)
	}
	resolved = filepath.Clean(resolved)
	for _, root := range skillRoots {
		cleanRoot := filepath.Clean(root)
		if cleanRoot == "" || !filepath.IsAbs(cleanRoot) {
			continue
		}
		if resolved == filepath.Join(cleanRoot, entryName) {
			return true
		}
		if canonRoot, cerr := filepath.EvalSymlinks(cleanRoot); cerr == nil && canonRoot != cleanRoot {
			if resolved == filepath.Join(canonRoot, entryName) {
				return true
			}
		}
	}
	return false
}

func isCleanSymlinkTarget(raw string) bool {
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

func skillRequires(skillDir string) []string {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(skillDir, "SKILL.md"), 256*1024)
	if err != nil {
		return nil
	}
	fm, err := store.ParseSkillFrontmatter(string(raw))
	if err != nil {
		return nil
	}
	return slices.Clone(fm.Requires)
}

// ReadDesired loads skills, placements, instructions, hooks, commands,
// MCP servers, and T3 themes from the synced Knowledge and PublicSkills copies.
func ReadDesired(knowledgeDir, publicDir string) Desired {
	out := Desired{
		ClaudeAgentsMD:  harness.ClaudeAgentsMDWhenNoClaudeMD,
		ExcludedSkills:  make(map[string]struct{}),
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
	out.Placements = cat.Placements
	if cat.PlacementsError != nil {
		out.PlacementsInvalid = true
		out.Problems = append(out.Problems, fmt.Sprintf("%s: %s", filepath.Join(knowledgeDir, filepath.FromSlash(catalog.PlacementsFile)), *cat.PlacementsError))
	}

	seenSkills := make(map[string]struct{})
	addScanned := func(scanned map[string]string, home catalog.SkillHome, dupCheck bool) {
		names := make([]string, 0, len(scanned))
		for n := range scanned {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, name := range names {
			baseDir := scanned[name]
			if dupCheck {
				if _, dup := seenSkills[name]; dup {
					msg := fmt.Sprintf("skill %s is in both the knowledge repo and the public skills repo; using the knowledge copy", name)
					out.Problems = append(out.Problems, msg)
					out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemSkillSkipped{Name: name}, Text: msg})
					continue
				}
			}
			slug, err := kernel.NewSlug(name)
			if err != nil {
				continue
			}
			placement := cat.Placements.Of(home, slug)
			seenSkills[name] = struct{}{}
			out.Skills = append(out.Skills, DesiredSkill{
				Name:      name,
				SourceDir: baseDir,
				Placement: placement,
				Requires:  skillRequires(baseDir),
			})
		}
	}
	if knowledgeDir != "" {
		addScanned(skillsIn(filepath.Join(knowledgeDir, "skills"), knowledgeDir, &out.Problems, &out.Typed), catalog.PrivateHome(), false)
	}
	if publicDir != "" {
		addScanned(skillsIn(publicDir, publicDir, &out.Problems, &out.Typed), catalog.PublicHome(), true)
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
					out.HasClaudeAgentsMD = true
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
			effectiveEvents := hk.Manifest.EffectiveEvents()
			if len(effectiveEvents) == 0 {
				continue
			}
			slug, slugErr := harness.NewSlug(hk.Name.String())
			if slugErr != nil {
				continue
			}
			hookName := hk.Name.String()
			hookDir := filepath.Join(knowledgeDir, "hooks", hookName)
			runFile := hk.Manifest.Run
			if runFile == "" || strings.Contains(runFile, "/") || strings.HasPrefix(runFile, ".") {
				msg := fmt.Sprintf("hook %s skipped: `run = %q` must name a file in the hook's folder", hookName, runFile)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			script := filepath.Join(hookDir, runFile)
			meta, lerr := os.Lstat(script)
			if lerr != nil {
				msg := fmt.Sprintf("hook %s skipped: its script %s is missing", hookName, runFile)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			if meta.Mode()&os.ModeSymlink != 0 {
				msg := fmt.Sprintf("hook %s skipped: its script is a link, so machines will skip this hook", hookName)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			if !meta.Mode().IsRegular() {
				msg := fmt.Sprintf("hook %s skipped: its script %s is missing", hookName, runFile)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			links, linkErr := store.LinksIn(hookDir)
			if linkErr != nil {
				msg := fmt.Sprintf("hook %s skipped: couldn't check its folder for links (%v)", hookName, linkErr)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			if len(links) > 0 {
				msg := fmt.Sprintf("hook %s skipped: its folder holds a link (%s), so machines will skip this hook", hookName, links[0])
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			if meta.Mode().Perm()&0o111 == 0 {
				msg := fmt.Sprintf("hook %s skipped: its script %s isn't executable (mark it with chmod +x and commit)", hookName, runFile)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			rawScript, rErr := safefs.ReadBoundedRegular(script, 2*1024*1024)
			if rErr != nil {
				msg := fmt.Sprintf("hook %s skipped: couldn't read its script %s (%v)", hookName, runFile, rErr)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			needs, ownMissing := readHookWrapperNeeds(hookDir, rawScript)
			if ownMissing != "" {
				msg := fmt.Sprintf("hook %s skipped: its %s calls %s, which isn't in its folder", hookName, runFile, ownMissing)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			if hk.Manifest.Machines != nil && len(hk.Manifest.Machines) == 0 {
				msg := fmt.Sprintf("hook %s skipped: its machines list is empty, so it would run on no machine", hookName)
				out.Problems = append(out.Problems, msg)
				out.Typed = append(out.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: hookName}, Text: msg})
				continue
			}
			isCustom := hk.Manifest.IsCustom()
			for _, catEv := range effectiveEvents {
				ev, ok := mapCatalogHookEvent(catEv)
				if !ok {
					continue
				}
				mh := harness.ManagedHook{
					Name:         slug,
					Event:        ev,
					Script:       script,
					PassEventEnv: isCustom,
				}
				if catEv.TakesMatcher() && hk.Manifest.Matcher != nil && *hk.Manifest.Matcher != "" {
					mh.Matcher = *hk.Manifest.Matcher
					mh.HasMatcher = true
				}
				if hk.Manifest.Timeout != nil && *hk.Manifest.Timeout > 0 {
					if secs, okT := harness.NormalizeTimeoutSecs(uint64(*hk.Manifest.Timeout)); okT {
						mh.Timeout = secs
						mh.HasTimeout = true
					}
				}
				if !isCustom && hk.Manifest.Replaces != nil && *hk.Manifest.Replaces != "" {
					mh.Replaces = *hk.Manifest.Replaces
					mh.HasReplaces = true
				}
				out.Hooks = append(out.Hooks, HookSpec{
					Hook:      mh,
					Harnesses: slices.Clone(hk.Manifest.Harnesses),
					Machines:  slices.Clone(hk.Manifest.Machines),
					Needs:     needs,
				})
			}
		}

		out.Commands = readDesiredDefs(filepath.Join(knowledgeDir, "commands"), harness.DefKindCommand)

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
	d.Machine = machine
	var skipped []string
	if d.ExcludedSkills == nil {
		d.ExcludedSkills = make(map[string]struct{})
	}
	if d.MissingRequires == nil {
		d.MissingRequires = make(map[string][]string)
	}

	keptSkills := make([]DesiredSkill, 0, len(d.Skills))
	for _, sk := range d.Skills {
		mode := catalog.MachineModeAuto
		if !d.PlacementsInvalid {
			mode = sk.Placement.MachineModeFor(machine)
		}
		missing := missingRequires(home, sk.Requires)
		if len(missing) > 0 {
			d.MissingRequires[sk.Name] = missing
		}
		switch mode {
		case catalog.MachineModeOff:
			d.ExcludedSkills[sk.Name] = struct{}{}
			continue
		case catalog.MachineModeOn:
			keptSkills = append(keptSkills, sk)
		case catalog.MachineModeAuto:
			if len(missing) > 0 {
				d.ExcludedSkills[sk.Name] = struct{}{}
				msg := fmt.Sprintf("skill %s skipped here: requires %s (not installed)", sk.Name, strings.Join(missing, ", "))
				skipped = append(skipped, msg)
				d.Typed = append(d.Typed, catalog.ReportedProblem{Kind: catalog.ProblemSkillSkipped{Name: sk.Name}, Text: msg})
				continue
			}
			keptSkills = append(keptSkills, sk)
		}
	}
	d.Skills = keptSkills

	keptHooks := make([]HookSpec, 0, len(d.Hooks))
	reportedSkippedHooks := make(map[string]struct{})
	for _, hk := range d.Hooks {
		if len(hk.Machines) > 0 && !containsFold(hk.Machines, machine) {
			continue
		}
		name := hk.Hook.Name.String()
		if why := hookMissingHere(home, hk); why != "" {
			if _, seen := reportedSkippedHooks[name]; !seen {
				reportedSkippedHooks[name] = struct{}{}
				msg := fmt.Sprintf("hook %s skipped here: %s", name, why)
				skipped = append(skipped, msg)
				d.Typed = append(d.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: name}, Text: msg})
			}
			continue
		}
		if missing := missingRequires(home, hk.Requires); len(missing) > 0 {
			if _, seen := reportedSkippedHooks[name]; !seen {
				reportedSkippedHooks[name] = struct{}{}
				msg := fmt.Sprintf("hook %s skipped here: requires %s", name, strings.Join(missing, ", "))
				skipped = append(skipped, msg)
				d.Typed = append(d.Typed, catalog.ReportedProblem{Kind: catalog.ProblemHookSkipped{Name: name}, Text: msg})
			}
			continue
		}
		keptHooks = append(keptHooks, hk)
	}
	d.Hooks = keptHooks
	return skipped
}

func containsFold(items []string, target string) bool {
	t := strings.TrimSpace(target)
	for _, item := range items {
		if strings.EqualFold(strings.TrimSpace(item), t) {
			return true
		}
	}
	return false
}

func readHookWrapperNeeds(hookDir string, raw []byte) (hookNeeds, string) {
	line, ok := catalog.WrapperLine(string(raw))
	if !ok {
		return hookNeeds{}, ""
	}
	cmd := catalog.ReadHookCommand(line)
	needs := hookNeeds{
		paths: slices.Clone(cmd.AlsoAt),
	}
	if cmd.Unclear != nil && (len(cmd.ScriptsOutside()) > 0 || len(cmd.AlsoAt) > 0) {
		needs.unsure = *cmd.Unclear
	}
	for _, s := range cmd.Scripts {
		if own, isOwn := s.Path.(catalog.PathAtOwn); isOwn {
			info, err := os.Lstat(filepath.Join(hookDir, own.File))
			if err != nil || !info.Mode().IsRegular() {
				return hookNeeds{}, own.File
			}
		} else {
			needs.scripts = append(needs.scripts, hookWrappedScript{
				path:        s.Path,
				interpreter: s.Interpreter,
			})
		}
	}
	return needs, ""
}

func resolvePathAt(home string, p catalog.PathAt) (string, bool) {
	switch v := p.(type) {
	case catalog.PathAtHome:
		if v.Rest == "" {
			return home, true
		}
		return filepath.Join(home, filepath.FromSlash(v.Rest)), true
	case catalog.PathAtAbsolute:
		return v.Path, true
	case catalog.PathAtOwn:
		return "", false
	default:
		return "", false
	}
}

func checkPathNeed(absPath string, needFile, needRunnable bool) string {
	info, err := os.Stat(absPath)
	if err != nil {
		return "is not on this machine"
	}
	if needFile && !info.Mode().IsRegular() {
		return "is not a file on this machine"
	}
	if needRunnable {
		if !info.Mode().IsRegular() {
			return "is not a file on this machine"
		}
		if info.Mode().Perm()&0o111 == 0 {
			return "is not runnable on this machine"
		}
	}
	return ""
}

func hookMissingHere(home string, h HookSpec) string {
	for _, w := range h.Needs.scripts {
		at, ok := resolvePathAt(home, w.path)
		if !ok {
			continue
		}
		if why := checkPathNeed(at, w.interpreter, !w.interpreter); why != "" {
			return fmt.Sprintf("%s %s", w.path.Shown(), why)
		}
	}
	if len(h.Machines) > 0 {
		return ""
	}
	if h.Needs.unsure != "" {
		return fmt.Sprintf("Mixtape can't tell what its command needs (%s); limit it with machines in hook.toml", h.Needs.unsure)
	}
	for _, p := range h.Needs.paths {
		at, ok := resolvePathAt(home, p)
		if !ok {
			continue
		}
		if why := checkPathNeed(at, false, false); why != "" {
			return fmt.Sprintf("%s %s", p.Shown(), why)
		}
	}
	return ""
}

func missingRequires(home string, reqs []string) []string {
	var missing []string
	for _, req := range reqs {
		r := strings.TrimSpace(req)
		if r == "" {
			continue
		}
		if !hasRequirement(r, home) {
			missing = append(missing, r)
		}
	}
	return missing
}

func hasRequirement(req, home string) bool {
	if strings.Contains(req, "/") {
		expanded := catalog.ExpandHome(req, home)
		_, err := os.Stat(expanded)
		return err == nil
	}
	if _, err := exec.LookPath(req); err == nil {
		return true
	}
	for _, dir := range []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
	} {
		cand := filepath.Join(dir, req)
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return false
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
