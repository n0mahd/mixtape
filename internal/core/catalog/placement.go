package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// PlacementsFile is the path of placements.toml inside the Knowledge repo.
const PlacementsFile = "mixtape/placements.toml"

// MaxMachineNameBytes is the maximum byte length for a machine name in placements.toml.
const MaxMachineNameBytes = 128

// MachineMode configures how a skill behaves on a specific machine.
type MachineMode string

const (
	// MachineModeAuto follows automatic requires checks (default).
	MachineModeAuto MachineMode = "auto"
	// MachineModeOff explicitly excludes the skill on this machine (silent).
	MachineModeOff MachineMode = "off"
	// MachineModeOn explicitly enables the skill even when requires are missing.
	MachineModeOn MachineMode = "on"
)

// AllMachineModes returns all machine modes in display order.
func AllMachineModes() [3]MachineMode {
	return [3]MachineMode{MachineModeAuto, MachineModeOff, MachineModeOn}
}

// ID returns the canonical lowercase identifier ("auto", "off", "on").
func (m MachineMode) ID() string {
	switch m {
	case MachineModeAuto:
		return "auto"
	case MachineModeOff:
		return "off"
	case MachineModeOn:
		return "on"
	}
	return "auto"
}

// ParseMachineMode parses a machine mode identifier case-insensitively.
func ParseMachineMode(raw string) (MachineMode, bool) {
	s := strings.TrimSpace(raw)
	for _, m := range AllMachineModes() {
		if strings.EqualFold(m.ID(), s) {
			return m, true
		}
	}
	return "", false
}

// ValidateMachineName validates a machine name for machines-off / machines-on.
func ValidateMachineName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("machine name cannot be empty")
	}
	if len(trimmed) > MaxMachineNameBytes {
		return "", errors.New("machine name is too long")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", errors.New("machine name cannot contain control characters")
		}
	}
	if strings.ContainsAny(trimmed, `/\`) {
		return "", errors.New("machine name cannot contain slashes")
	}
	return trimmed, nil
}

func parseHarnessSliceSkippingRetired(raw []string) ([]kernel.HarnessKind, error) {
	if raw == nil {
		return nil, nil
	}
	out := make([]kernel.HarnessKind, 0, len(raw))
	for _, s := range raw {
		if kernel.IsRetiredHarness(s) {
			continue
		}
		h, err := kernel.ParseHarnessKind(s)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// Placement holds one skill or slash command's exceptions from default-on behavior.
type Placement struct {
	Off          []kernel.HarnessKind `json:"off,omitempty"`
	OnlyProjects *[]kernel.Slug       `json:"only-projects,omitempty"`
	AutoUpdate   *bool                `json:"auto-update,omitempty"`
	MachinesOff  []string             `json:"machines-off,omitempty"`
	MachinesOn   []string             `json:"machines-on,omitempty"`
}

// UnmarshalJSON decodes Placement while gracefully ignoring retired harness IDs in Off.
func (p *Placement) UnmarshalJSON(data []byte) error {
	type placementAlias Placement
	var raw struct {
		*placementAlias
		Off []string `json:"off,omitempty"`
	}
	var out Placement
	raw.placementAlias = (*placementAlias)(&out)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Off) > 0 {
		off, err := parseHarnessSliceSkippingRetired(raw.Off)
		if err != nil {
			return err
		}
		if len(off) > 0 {
			out.Off = off
		}
	}
	*p = out
	return nil
}

// IsDefault returns true when no exception is set.
func (p Placement) IsDefault() bool {
	return len(p.Off) == 0 &&
		p.OnlyProjects == nil &&
		p.AutoUpdate == nil &&
		len(p.MachinesOff) == 0 &&
		len(p.MachinesOn) == 0
}

// Wants reports whether kind should receive the skill.
func (p Placement) Wants(kind kernel.HarnessKind) bool {
	return !slices.Contains(p.Off, kind)
}

// Global reports whether a global skill applies in home folders (not project-restricted).
func (p Placement) Global() bool {
	return p.OnlyProjects == nil
}

// LinkedInto reports whether a global skill is restricted to projects and includes project.
func (p Placement) LinkedInto(project kernel.Slug) bool {
	return p.OnlyProjects != nil && slices.Contains(*p.OnlyProjects, project)
}

// MachineModeFor returns the configured MachineMode for machine (case-insensitive).
func (p Placement) MachineModeFor(machine string) MachineMode {
	m := strings.TrimSpace(machine)
	if m == "" {
		return MachineModeAuto
	}
	for _, x := range p.MachinesOff {
		if strings.EqualFold(strings.TrimSpace(x), m) {
			return MachineModeOff
		}
	}
	for _, x := range p.MachinesOn {
		if strings.EqualFold(strings.TrimSpace(x), m) {
			return MachineModeOn
		}
	}
	return MachineModeAuto
}

// SetMachineMode updates machine's override while keeping machines-off and machines-on
// mutually exclusive (case-insensitive) and sorted.
func (p *Placement) SetMachineMode(machine string, mode MachineMode) error {
	clean, err := ValidateMachineName(machine)
	if err != nil {
		return err
	}
	p.MachinesOff = removeCaseInsensitive(p.MachinesOff, clean)
	p.MachinesOn = removeCaseInsensitive(p.MachinesOn, clean)
	switch mode {
	case MachineModeAuto:
	case MachineModeOff:
		p.MachinesOff = insertSortedUnique(p.MachinesOff, clean)
	case MachineModeOn:
		p.MachinesOn = insertSortedUnique(p.MachinesOn, clean)
	}
	return nil
}

// ResetMachines clears all per-machine overrides.
func (p *Placement) ResetMachines() {
	p.MachinesOff = nil
	p.MachinesOn = nil
}

// HasMachineOverrides returns true if any machine has an explicit off or on override.
func (p Placement) HasMachineOverrides() bool {
	return len(p.MachinesOff) > 0 || len(p.MachinesOn) > 0
}

func removeCaseInsensitive(list []string, target string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, x := range list {
		if !strings.EqualFold(strings.TrimSpace(x), target) {
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func insertSortedUnique(list []string, v string) []string {
	if !slices.Contains(list, v) {
		list = append(list, v)
	}
	slices.Sort(list)
	return list
}

// KeepKind classifies an outside item stored under [keep].
type KeepKind uint8

const (
	// KeepSkill is an outside skill.
	KeepSkill KeepKind = iota + 1
	// KeepInstruction is an outside instruction file.
	KeepInstruction
	// KeepMemory is an outside memory note.
	KeepMemory
	// KeepHook is an outside hook.
	KeepHook
	// KeepCommand is an outside slash command.
	KeepCommand
)

func (k KeepKind) prefix() string {
	switch k {
	case KeepSkill:
		return "skill"
	case KeepInstruction:
		return "instruction"
	case KeepMemory:
		return "memory"
	case KeepHook:
		return "hook"
	case KeepCommand:
		return "command"
	}
	return ""
}

// IsRetiredKeepItem reports whether item uses a retired keep prefix that should
// be silently dropped during rolling upgrades.
func IsRetiredKeepItem(item string) bool {
	return strings.HasPrefix(item, "agent:") || strings.HasPrefix(item, "subagent:")
}

// Keep lists outside items the owner chose to leave outside Mixtape.
type Keep struct {
	Items []string `json:"items,omitempty"`
}

// UnmarshalJSON decodes Keep while silently dropping retired keep prefixes.
func (k *Keep) UnmarshalJSON(data []byte) error {
	var raw struct {
		Items []string `json:"items,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.Items) == 0 {
		k.Items = nil
		return nil
	}
	filtered := make([]string, 0, len(raw.Items))
	for _, item := range raw.Items {
		if IsRetiredKeepItem(item) {
			continue
		}
		filtered = append(filtered, item)
	}
	if len(filtered) == 0 {
		k.Items = nil
	} else {
		k.Items = filtered
	}
	return nil
}

// KeepKey builds the canonical `<kind>:<shown>` key.
func KeepKey(kind KeepKind, shown string) string {
	return kind.prefix() + ":" + shown
}

// RemoteKeepKey builds the machine-qualified `<kind>:<machine_lower>:<shown>` key.
func RemoteKeepKey(kind KeepKind, machine, shown string) string {
	return kind.prefix() + ":" + strings.ToLower(machine) + ":" + shown
}

// Keeps reports whether (kind, shown) is marked keep.
func (k Keep) Keeps(kind KeepKind, shown string) bool {
	return slices.Contains(k.Items, KeepKey(kind, shown))
}

// KeepsRemote reports whether (kind, machine, shown) is marked keep.
func (k Keep) KeepsRemote(kind KeepKind, machine, shown string) bool {
	return slices.Contains(k.Items, RemoteKeepKey(kind, machine, shown))
}

// IsEmpty reports whether no keep items exist.
func (k Keep) IsEmpty() bool { return len(k.Items) == 0 }

// UpdatesConfig models [updates] in mixtape/placements.toml.
type UpdatesConfig struct {
	AutoUpdateAll bool `json:"auto-update-all,omitempty"`
}

// IsDefault returns true when AutoUpdateAll is false.
func (u UpdatesConfig) IsDefault() bool { return !u.AutoUpdateAll }

// ClaudeAgentsMd controls when Claude Code reads a project's AGENTS.md.
type ClaudeAgentsMd string

const (
	// ClaudeAgentsMdWhenNoClaudeMd reads AGENTS.md only when no CLAUDE.md exists.
	ClaudeAgentsMdWhenNoClaudeMd ClaudeAgentsMd = "when-no-claude-md"
	// ClaudeAgentsMdAlongside reads AGENTS.md alongside CLAUDE.md.
	ClaudeAgentsMdAlongside ClaudeAgentsMd = "alongside"
	// ClaudeAgentsMdNever disables reading AGENTS.md in Claude Code.
	ClaudeAgentsMdNever ClaudeAgentsMd = "never"
)

// AllClaudeAgentsMd returns all ClaudeAgentsMd values.
func AllClaudeAgentsMd() [3]ClaudeAgentsMd {
	return [3]ClaudeAgentsMd{ClaudeAgentsMdWhenNoClaudeMd, ClaudeAgentsMdAlongside, ClaudeAgentsMdNever}
}

// ID returns the kebab-case identifier.
func (c ClaudeAgentsMd) ID() string {
	switch c {
	case ClaudeAgentsMdWhenNoClaudeMd:
		return "when-no-claude-md"
	case ClaudeAgentsMdAlongside:
		return "alongside"
	case ClaudeAgentsMdNever:
		return "never"
	}
	return ""
}

// ParseClaudeAgentsMd parses a kebab-case ClaudeAgentsMd id.
func ParseClaudeAgentsMd(id string) (ClaudeAgentsMd, bool) {
	for _, v := range AllClaudeAgentsMd() {
		if v.ID() == id {
			return v, true
		}
	}
	return "", false
}

// ProjectInstructionRule stores per-project instruction overrides.
type ProjectInstructionRule struct {
	Off    []kernel.HarnessKind `json:"off,omitempty"`
	Bridge []kernel.HarnessKind `json:"bridge,omitempty"`
}

// UnmarshalJSON decodes ProjectInstructionRule while ignoring retired harness IDs.
func (r *ProjectInstructionRule) UnmarshalJSON(data []byte) error {
	var raw struct {
		Off    []string `json:"off,omitempty"`
		Bridge []string `json:"bridge,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out ProjectInstructionRule
	if len(raw.Off) > 0 {
		off, err := parseHarnessSliceSkippingRetired(raw.Off)
		if err != nil {
			return err
		}
		if len(off) > 0 {
			out.Off = off
		}
	}
	if len(raw.Bridge) > 0 {
		bridge, err := parseHarnessSliceSkippingRetired(raw.Bridge)
		if err != nil {
			return err
		}
		if len(bridge) > 0 {
			out.Bridge = bridge
		}
	}
	*r = out
	return nil
}

// IsEmpty returns true when neither off nor bridge has entries.
func (r ProjectInstructionRule) IsEmpty() bool {
	return len(r.Off) == 0 && len(r.Bridge) == 0
}

// InstructionSettings models [instructions] in mixtape/placements.toml.
type InstructionSettings struct {
	ClaudeReadsAgentsMd *ClaudeAgentsMd                              `json:"claude-reads-agents-md,omitempty"`
	GlobalOff           []kernel.HarnessKind                         `json:"global-off,omitempty"`
	Project             map[string]map[string]ProjectInstructionRule `json:"project,omitempty"`
}

// UnmarshalJSON decodes InstructionSettings while ignoring retired harness IDs in GlobalOff.
func (s *InstructionSettings) UnmarshalJSON(data []byte) error {
	type instructionSettingsAlias InstructionSettings
	var raw struct {
		*instructionSettingsAlias
		GlobalOff []string `json:"global-off,omitempty"`
	}
	var out InstructionSettings
	raw.instructionSettingsAlias = (*instructionSettingsAlias)(&out)
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw.GlobalOff) > 0 {
		off, err := parseHarnessSliceSkippingRetired(raw.GlobalOff)
		if err != nil {
			return err
		}
		if len(off) > 0 {
			out.GlobalOff = off
		}
	}
	*s = out
	return nil
}

// IsDefault reports whether all instruction settings are at their defaults.
func (s InstructionSettings) IsDefault() bool {
	if s.ClaudeReadsAgentsMd != nil || len(s.GlobalOff) > 0 {
		return false
	}
	for _, files := range s.Project {
		for _, rule := range files {
			if !rule.IsEmpty() {
				return false
			}
		}
	}
	return true
}

// InstructionGlobalOff reports whether h is opted out of Global AGENTS.md.
func (s InstructionSettings) InstructionGlobalOff(h kernel.HarnessKind) bool {
	return slices.Contains(s.GlobalOff, h)
}

// SetInstructionGlobalOff opts h out of (off=true) or back into (off=false) Global AGENTS.md.
func (s *InstructionSettings) SetInstructionGlobalOff(h kernel.HarnessKind, off bool) bool {
	has := slices.Contains(s.GlobalOff, h)
	if off {
		if has {
			return false
		}
		s.GlobalOff = append(s.GlobalOff, h)
		slices.Sort(s.GlobalOff)
		return true
	}
	if !has {
		return false
	}
	out := make([]kernel.HarnessKind, 0, len(s.GlobalOff)-1)
	for _, existing := range s.GlobalOff {
		if existing != h {
			out = append(out, existing)
		}
	}
	if len(out) == 0 {
		s.GlobalOff = nil
	} else {
		s.GlobalOff = out
	}
	return true
}

// ProjectInstructionRule returns the non-empty rule for (slug, file), if any.
func (s InstructionSettings) ProjectInstructionRule(slug, file string) (*ProjectInstructionRule, bool) {
	files, ok := s.Project[slug]
	if !ok {
		return nil, false
	}
	rule, ok := files[file]
	if !ok || rule.IsEmpty() {
		return nil, false
	}
	return &rule, true
}

func removeHarness(list []kernel.HarnessKind, h kernel.HarnessKind) ([]kernel.HarnessKind, bool) {
	if !slices.Contains(list, h) {
		return list, false
	}
	out := make([]kernel.HarnessKind, 0, len(list)-1)
	for _, existing := range list {
		if existing != h {
			out = append(out, existing)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

func insertHarness(list []kernel.HarnessKind, h kernel.HarnessKind) ([]kernel.HarnessKind, bool) {
	if slices.Contains(list, h) {
		return list, false
	}
	list = append(list, h)
	slices.Sort(list)
	return list, true
}

// SetProjectInstructionOff toggles off for (slug, file, h), mutually exclusive with bridge,
// auto-pruning empty rules and project maps.
func (s *InstructionSettings) SetProjectInstructionOff(slug, file string, h kernel.HarnessKind, off bool) bool {
	if off {
		if s.Project == nil {
			s.Project = make(map[string]map[string]ProjectInstructionRule)
		}
		if s.Project[slug] == nil {
			s.Project[slug] = make(map[string]ProjectInstructionRule)
		}
		rule := s.Project[slug][file]
		var clearedBridge, insertedOff bool
		rule.Bridge, clearedBridge = removeHarness(rule.Bridge, h)
		rule.Off, insertedOff = insertHarness(rule.Off, h)
		s.Project[slug][file] = rule
		return clearedBridge || insertedOff
	}
	files, ok := s.Project[slug]
	if !ok {
		return false
	}
	rule, ok := files[file]
	if !ok {
		return false
	}
	var removed bool
	rule.Off, removed = removeHarness(rule.Off, h)
	if rule.IsEmpty() {
		delete(files, file)
	} else {
		files[file] = rule
	}
	if len(files) == 0 {
		delete(s.Project, slug)
	}
	if len(s.Project) == 0 {
		s.Project = nil
	}
	return removed
}

// SetProjectInstructionBridge toggles bridge for (slug, file, h), mutually exclusive with off,
// auto-pruning empty rules and project maps.
func (s *InstructionSettings) SetProjectInstructionBridge(slug, file string, h kernel.HarnessKind, on bool) bool {
	if on {
		if s.Project == nil {
			s.Project = make(map[string]map[string]ProjectInstructionRule)
		}
		if s.Project[slug] == nil {
			s.Project[slug] = make(map[string]ProjectInstructionRule)
		}
		rule := s.Project[slug][file]
		var clearedOff, insertedBridge bool
		rule.Off, clearedOff = removeHarness(rule.Off, h)
		rule.Bridge, insertedBridge = insertHarness(rule.Bridge, h)
		s.Project[slug][file] = rule
		return clearedOff || insertedBridge
	}
	files, ok := s.Project[slug]
	if !ok {
		return false
	}
	rule, ok := files[file]
	if !ok {
		return false
	}
	var removed bool
	rule.Bridge, removed = removeHarness(rule.Bridge, h)
	if rule.IsEmpty() {
		delete(files, file)
	} else {
		files[file] = rule
	}
	if len(files) == 0 {
		delete(s.Project, slug)
	}
	if len(s.Project) == 0 {
		s.Project = nil
	}
	return removed
}

// InstructionBridgeKind is the sealed sum type for local git-excluded instruction bridges.
//
//sumtype:decl
type InstructionBridgeKind interface {
	isInstructionBridgeKind()
	OutputFile() string
	SourceFile() string
}

// BridgeSymlink creates `<project_root>/<LinkName> -> <Target>`.
type BridgeSymlink struct {
	LinkName string
	Target   string
}

func (BridgeSymlink) isInstructionBridgeKind() {}

// OutputFile returns LinkName.
func (b BridgeSymlink) OutputFile() string { return b.LinkName }

// SourceFile returns Target.
func (b BridgeSymlink) SourceFile() string { return b.Target }

// BridgeClaudeImport creates `<project_root>/<FileName>` importing `@<ImportTarget>`.
type BridgeClaudeImport struct {
	FileName     string
	ImportTarget string
}

func (BridgeClaudeImport) isInstructionBridgeKind() {}

// OutputFile returns FileName.
func (b BridgeClaudeImport) OutputFile() string { return b.FileName }

// SourceFile returns ImportTarget.
func (b BridgeClaudeImport) SourceFile() string { return b.ImportTarget }

func isPlainRootFilename(name string) bool {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`+"\x00") ||
		strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// BridgeForProjectInstruction returns the local git-excluded bridge letting harness
// read sourceFile in a project root, or (nil, false) if read natively, host, or unsupported.
func BridgeForProjectInstruction(sourceFile string, harness kernel.HarnessKind) (InstructionBridgeKind, bool) {
	if !isPlainRootFilename(sourceFile) || harness.IsHost() {
		return nil, false
	}
	switch sourceFile {
	case "CLAUDE.md":
		switch harness {
		case kernel.HarnessCodex, kernel.HarnessAntigravity, kernel.HarnessKiro:
			return BridgeSymlink{LinkName: "AGENTS.md", Target: sourceFile}, true
		case kernel.HarnessClaudeCode, kernel.HarnessOpenCode, kernel.HarnessPi,
			kernel.HarnessAmp, kernel.HarnessMuse, kernel.HarnessGrok,
			kernel.HarnessCursor, kernel.HarnessCopilot,
			kernel.HarnessT3, kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
			return nil, false
		}
	case "CLAUDE.local.md":
		switch harness {
		case kernel.HarnessCodex, kernel.HarnessOpenCode, kernel.HarnessPi,
			kernel.HarnessAntigravity, kernel.HarnessAmp, kernel.HarnessMuse,
			kernel.HarnessCopilot, kernel.HarnessKiro:
			return BridgeSymlink{LinkName: "AGENTS.md", Target: sourceFile}, true
		case kernel.HarnessClaudeCode, kernel.HarnessGrok, kernel.HarnessCursor,
			kernel.HarnessT3, kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
			return nil, false
		}
	case "AGENTS.md":
		switch harness {
		case kernel.HarnessClaudeCode:
			return BridgeClaudeImport{FileName: "CLAUDE.md", ImportTarget: "AGENTS.md"}, true
		case kernel.HarnessCodex, kernel.HarnessOpenCode, kernel.HarnessPi,
			kernel.HarnessAntigravity, kernel.HarnessAmp, kernel.HarnessMuse,
			kernel.HarnessGrok, kernel.HarnessCursor, kernel.HarnessCopilot,
			kernel.HarnessKiro, kernel.HarnessT3, kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
			return nil, false
		}
	case "GEMINI.md":
		switch harness {
		case kernel.HarnessCodex, kernel.HarnessOpenCode, kernel.HarnessPi,
			kernel.HarnessAmp, kernel.HarnessMuse, kernel.HarnessCursor, kernel.HarnessKiro:
			return BridgeSymlink{LinkName: "AGENTS.md", Target: "GEMINI.md"}, true
		case kernel.HarnessClaudeCode:
			return BridgeClaudeImport{FileName: "CLAUDE.md", ImportTarget: "GEMINI.md"}, true
		case kernel.HarnessAntigravity, kernel.HarnessCopilot,
			kernel.HarnessGrok, kernel.HarnessT3, kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
			return nil, false
		}
	}
	return nil, false
}

// Placements models mixtape/placements.toml, storing only exceptions from default-on.
type Placements struct {
	Global       map[kernel.Slug]Placement                 `json:"global,omitempty"`
	Project      map[kernel.Slug]map[kernel.Slug]Placement `json:"project,omitempty"`
	Command      map[kernel.Slug]Placement                 `json:"command,omitempty"`
	Keep         Keep                                      `json:"keep,omitempty"`
	Instructions InstructionSettings                       `json:"instructions,omitempty"`
	Updates      UpdatesConfig                             `json:"updates,omitempty"`
}

// MarshalJSON elides default Keep, Instructions, and Updates sections so empty Placements marshals as "{}".
func (p Placements) MarshalJSON() ([]byte, error) {
	wire := struct {
		Global       map[kernel.Slug]Placement                 `json:"global,omitempty"`
		Project      map[kernel.Slug]map[kernel.Slug]Placement `json:"project,omitempty"`
		Command      map[kernel.Slug]Placement                 `json:"command,omitempty"`
		Keep         *Keep                                     `json:"keep,omitempty"`
		Instructions *InstructionSettings                      `json:"instructions,omitempty"`
		Updates      *UpdatesConfig                            `json:"updates,omitempty"`
	}{
		Global:  p.Global,
		Project: p.Project,
		Command: p.Command,
	}
	if !p.Keep.IsEmpty() {
		k := p.Keep
		wire.Keep = &k
	}
	if !p.Instructions.IsDefault() {
		ins := p.Instructions
		wire.Instructions = &ins
	}
	if !p.Updates.IsDefault() {
		upd := p.Updates
		wire.Updates = &upd
	}
	return json.Marshal(wire)
}

// Of returns the Placement of a skill (zero Placement when unlisted).
func (p Placements) Of(home SkillHome, name kernel.Slug) Placement {
	switch home.Kind {
	case SkillHomePrivate, SkillHomePublic:
		return p.Global[name]
	case SkillHomeProject:
		if m, ok := p.Project[home.Project]; ok {
			return m[name]
		}
	}
	return Placement{}
}

// Set updates a skill's placement, removing default entries to keep placements.toml minimal.
func (p *Placements) Set(home SkillHome, name kernel.Slug, placement Placement) {
	if home.Kind == SkillHomeProject {
		placement.OnlyProjects = nil
	}
	switch home.Kind {
	case SkillHomePrivate, SkillHomePublic:
		if placement.IsDefault() {
			delete(p.Global, name)
			if len(p.Global) == 0 {
				p.Global = nil
			}
		} else {
			if p.Global == nil {
				p.Global = make(map[kernel.Slug]Placement)
			}
			p.Global[name] = placement
		}
	case SkillHomeProject:
		if placement.IsDefault() {
			if m, ok := p.Project[home.Project]; ok {
				delete(m, name)
				if len(m) == 0 {
					delete(p.Project, home.Project)
				}
			}
			if len(p.Project) == 0 {
				p.Project = nil
			}
		} else {
			if p.Project == nil {
				p.Project = make(map[kernel.Slug]map[kernel.Slug]Placement)
			}
			if p.Project[home.Project] == nil {
				p.Project[home.Project] = make(map[kernel.Slug]Placement)
			}
			p.Project[home.Project][name] = placement
		}
	}
}

// OfDef returns the Placement for a command definition.
func (p Placements) OfDef(kind DefKind, name kernel.Slug) Placement {
	switch kind {
	case DefCommand:
		return p.Command[name]
	}
	return Placement{}
}

// SetDef sets off harnesses for a command definition, pruning empty entries.
func (p *Placements) SetDef(kind DefKind, name kernel.Slug, placement Placement) {
	var target *map[kernel.Slug]Placement
	switch kind {
	case DefCommand:
		target = &p.Command
	default:
		return
	}
	if len(placement.Off) == 0 {
		delete(*target, name)
		if len(*target) == 0 {
			*target = nil
		}
		return
	}
	if *target == nil {
		*target = make(map[kernel.Slug]Placement)
	}
	(*target)[name] = Placement{Off: slices.Clone(placement.Off)}
}

// Remove resets a skill back to default placement.
func (p *Placements) Remove(home SkillHome, name kernel.Slug) {
	p.Set(home, name, Placement{})
}

// AutoUpdatesSkill reports whether background auto-update is enabled for name in scope.
func (p Placements) AutoUpdatesSkill(scope kernel.Scope, name kernel.Slug) bool {
	var pl Placement
	var exists bool
	if proj, isProj := scope.ProjectSlug(); isProj {
		if m, ok := p.Project[proj]; ok {
			pl, exists = m[name]
		}
	} else {
		pl, exists = p.Global[name]
	}
	if exists && pl.AutoUpdate != nil {
		return *pl.AutoUpdate
	}
	return p.Updates.AutoUpdateAll
}

// SetAutoUpdate sets or clears a per-skill auto-update override.
func (p *Placements) SetAutoUpdate(scope kernel.Scope, name kernel.Slug, value *bool) {
	home := PrivateHome()
	if proj, isProj := scope.ProjectSlug(); isProj {
		home = ProjectHome(proj)
	}
	pl := p.Of(home, name)
	if value != nil {
		v := *value
		pl.AutoUpdate = &v
	} else {
		pl.AutoUpdate = nil
	}
	p.Set(home, name, pl)
}

// String returns a compact debug representation for tests/logging.
func (k Keep) String() string {
	return fmt.Sprintf("Keep(%d)", len(k.Items))
}
