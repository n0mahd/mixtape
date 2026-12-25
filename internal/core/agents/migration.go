package agents

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// PortableBundleSchemaVersion is the current schema version of manifest.json
// inside a portable agent workspace export archive.
const PortableBundleSchemaVersion = 1

// MaxBundleBytes caps the total uncompressed byte size of a portable agent
// workspace bundle export (32 MiB).
const MaxBundleBytes = 32 * 1024 * 1024

// MigrationTargetKind identifies the destination platform for an agent workspace migration.
type MigrationTargetKind string

const (
	// TargetOpenBot migrates into an OpenBot workspace under Knowledge.
	TargetOpenBot MigrationTargetKind = "openbot"
	// TargetGrokBot migrates into a GrokBot workspace under Knowledge.
	TargetGrokBot MigrationTargetKind = "grokbot"
	// TargetMuse migrates into a Muse workspace under Knowledge.
	TargetMuse MigrationTargetKind = "muse"
	// TargetDot prepares a Dot workspace under Knowledge for MCP-based read/import.
	TargetDot MigrationTargetKind = "dot"
	// TargetMixtapeGlobal promotes workspace assets into Mixtape Global Knowledge
	// (AGENTS.md, memory/, and schema-v1 routines/).
	TargetMixtapeGlobal MigrationTargetKind = "mixtape-global"
)

// AllMigrationTargetKinds returns all supported MigrationTargetKind values in canonical order.
func AllMigrationTargetKinds() []MigrationTargetKind {
	return []MigrationTargetKind{
		TargetOpenBot,
		TargetGrokBot,
		TargetMuse,
		TargetDot,
		TargetMixtapeGlobal,
	}
}

// ParseMigrationTargetKind parses a canonical migration target identifier (case-insensitive).
func ParseMigrationTargetKind(raw string) (MigrationTargetKind, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(TargetOpenBot):
		return TargetOpenBot, nil
	case string(TargetGrokBot):
		return TargetGrokBot, nil
	case string(TargetMuse):
		return TargetMuse, nil
	case string(TargetDot):
		return TargetDot, nil
	case string(TargetMixtapeGlobal):
		return TargetMixtapeGlobal, nil
	default:
		return "", fmt.Errorf("unknown migration target %q", raw)
	}
}

// Valid reports whether k is a known MigrationTargetKind.
func (k MigrationTargetKind) Valid() bool {
	switch k {
	case TargetOpenBot, TargetGrokBot, TargetMuse, TargetDot, TargetMixtapeGlobal:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (k MigrationTargetKind) ID() string {
	switch k {
	case TargetOpenBot:
		return "openbot"
	case TargetGrokBot:
		return "grokbot"
	case TargetMuse:
		return "muse"
	case TargetDot:
		return "dot"
	case TargetMixtapeGlobal:
		return "mixtape-global"
	}
	return ""
}

// String implements fmt.Stringer.
func (k MigrationTargetKind) String() string { return k.ID() }

// DisplayName returns a human-readable label for the target.
func (k MigrationTargetKind) DisplayName() string {
	switch k {
	case TargetOpenBot:
		return "OpenBot"
	case TargetGrokBot:
		return "GrokBot"
	case TargetMuse:
		return "Muse"
	case TargetDot:
		return "Dot"
	case TargetMixtapeGlobal:
		return "Mixtape Global"
	}
	return ""
}

// ProviderKind maps agent-platform targets to their ProviderKind.
func (k MigrationTargetKind) ProviderKind() (ProviderKind, bool) {
	switch k {
	case TargetOpenBot:
		return ProviderOpenBot, true
	case TargetGrokBot:
		return ProviderGrokBot, true
	case TargetMuse:
		return ProviderMuse, true
	case TargetDot:
		return ProviderDot, true
	case TargetMixtapeGlobal:
		return "", false
	}
	return "", false
}

// UnmarshalJSON rejects unknown migration targets.
func (k *MigrationTargetKind) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseMigrationTargetKind(raw)
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}

// UnmarshalText rejects unknown migration targets.
func (k *MigrationTargetKind) UnmarshalText(text []byte) error {
	parsed, err := ParseMigrationTargetKind(string(text))
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}

// MigrationMode selects whether a migration copies files or moves them (archiving the source after confirmation).
type MigrationMode string

const (
	// MigrationCopy leaves the source workspace untouched and writes migrated copies.
	MigrationCopy MigrationMode = "copy"
	// MigrationMove prepares a migration that archives/disables the source only after target commit.
	MigrationMove MigrationMode = "move"
)

// AllMigrationModes returns all supported MigrationMode values in canonical order.
func AllMigrationModes() []MigrationMode {
	return []MigrationMode{MigrationCopy, MigrationMove}
}

// ParseMigrationMode parses a canonical migration mode identifier (case-insensitive).
func ParseMigrationMode(raw string) (MigrationMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(MigrationCopy):
		return MigrationCopy, nil
	case string(MigrationMove):
		return MigrationMove, nil
	default:
		return "", fmt.Errorf("unknown migration mode %q", raw)
	}
}

// Valid reports whether m is a known MigrationMode.
func (m MigrationMode) Valid() bool {
	switch m {
	case MigrationCopy, MigrationMove:
		return true
	}
	return false
}

// ID returns the stable wire identifier.
func (m MigrationMode) ID() string {
	switch m {
	case MigrationCopy:
		return "copy"
	case MigrationMove:
		return "move"
	}
	return ""
}

// String implements fmt.Stringer.
func (m MigrationMode) String() string { return m.ID() }

// DisplayName returns a human-readable label for the mode.
func (m MigrationMode) DisplayName() string {
	switch m {
	case MigrationCopy:
		return "Copy"
	case MigrationMove:
		return "Move"
	}
	return ""
}

// UnmarshalJSON rejects unknown migration modes.
func (m *MigrationMode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseMigrationMode(raw)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// UnmarshalText rejects unknown migration modes.
func (m *MigrationMode) UnmarshalText(text []byte) error {
	parsed, err := ParseMigrationMode(string(text))
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// MigrationCategories selects which workspace asset groups are included in a migration or bundle.
type MigrationCategories struct {
	Instructions bool `json:"instructions"`
	Skills       bool `json:"skills"`
	Memory       bool `json:"memory"`
	Routines     bool `json:"routines"`
	MCP          bool `json:"mcp"`
}

// AllMigrationCategories returns MigrationCategories with every category enabled.
func AllMigrationCategories() MigrationCategories {
	return MigrationCategories{
		Instructions: true,
		Skills:       true,
		Memory:       true,
		Routines:     true,
		MCP:          true,
	}
}

// Any reports whether at least one category is selected.
func (c MigrationCategories) Any() bool {
	return c.Instructions || c.Skills || c.Memory || c.Routines || c.MCP
}

// MigrationTarget describes the destination workspace or global Knowledge target.
type MigrationTarget struct {
	Kind        MigrationTargetKind `json:"kind"`
	Slug        kernel.Slug         `json:"slug,omitempty"`
	DisplayName string              `json:"display_name,omitempty"`
	Machine     string              `json:"machine,omitempty"`
	ExternalID  string              `json:"external_id,omitempty"`
}

// CompatibilityBucket classifies how cleanly a source asset transfers to the target.
type CompatibilityBucket string

const (
	// CompatExact means the file carries over with identical semantics and layout.
	CompatExact CompatibilityBucket = "exact"
	// CompatAdapted means the file was converted to match the target platform's schema or conventions.
	CompatAdapted CompatibilityBucket = "adapted"
	// CompatRelink means manual follow-up is required (for example re-linking MCP keys, skills, or blocked secrets).
	CompatRelink CompatibilityBucket = "relink"
)

// CompatibilityItem explains one migration transfer decision in plain English.
type CompatibilityItem struct {
	Bucket     CompatibilityBucket `json:"bucket"`
	Category   string              `json:"category"`
	SourcePath string              `json:"source_path,omitempty"`
	TargetPath string              `json:"target_path,omitempty"`
	Summary    string              `json:"summary"`
}

// PlannedFile is one deterministic, validated, secret-free file emitted by a
// migration plan or portable bundle plan.
type PlannedFile struct {
	RelPath       string      `json:"rel_path"`
	SourcePath    string      `json:"source_path,omitempty"`
	Category      string      `json:"category"`
	Content       string      `json:"content"`
	SHA256        string      `json:"sha256"`
	NonExecutable bool        `json:"non_executable"`
	Flags         []scan.Flag `json:"flags,omitempty"`
}

// MigrationPlan is the complete deterministic, pure output of PlanMigration.
type MigrationPlan struct {
	SourceSlug    kernel.Slug         `json:"source_slug"`
	SourceKind    ProviderKind        `json:"source_provider"`
	Target        MigrationTarget     `json:"target"`
	Mode          MigrationMode       `json:"mode"`
	Categories    MigrationCategories `json:"categories"`
	Files         []PlannedFile       `json:"files"`
	Compatibility []CompatibilityItem `json:"compatibility,omitempty"`
	SecretBlocks  []string            `json:"secret_blocks,omitempty"`
	RelinkNotices []string            `json:"relink_notices,omitempty"`
	Warnings      []string            `json:"warnings,omitempty"`
	PlanHash      string              `json:"plan_hash"`
}

// HasSecretBlocks reports whether any source file was refused due to secret-shaped content.
func (p MigrationPlan) HasSecretBlocks() bool {
	return len(p.SecretBlocks) > 0
}

// PlanMigration computes a deterministic, pure cross-platform migration plan
// from source into target under mode for the selected categories.
//
// Invariants enforced:
//   - Every candidate file is checked via secret.FirstLine and refused into
//     SecretBlocks if secret-shaped content is found.
//   - Every emitted PlannedFile is marked NonExecutable: true and scanned via scan.Scan.
//   - TargetMixtapeGlobal emits valid internal/core/routines schema v1
//     routine.toml + PROMPT.md files for each non-secret workspace routine.
//   - MCP credentials never migrate; MCP transfers always emit plain-English
//     re-link notices.
func PlanMigration(
	source WorkspaceView,
	target MigrationTarget,
	mode MigrationMode,
	cats MigrationCategories,
) (MigrationPlan, error) {
	validSourceSlug, err := kernel.NewSlug(string(source.Config.Slug))
	if err != nil {
		return MigrationPlan{}, fmt.Errorf("invalid source workspace slug: %w", err)
	}
	if !source.Config.Provider.Valid() {
		return MigrationPlan{}, fmt.Errorf("invalid source provider %q", source.Config.Provider)
	}
	if !target.Kind.Valid() {
		return MigrationPlan{}, fmt.Errorf("invalid migration target %q", target.Kind)
	}
	if !mode.Valid() {
		return MigrationPlan{}, fmt.Errorf("invalid migration mode %q", mode)
	}
	if !cats.Any() {
		return MigrationPlan{}, errors.New("select at least one category to migrate")
	}

	resolvedTarget := target
	if resolvedTarget.DisplayName != "" {
		if err := validatePlainLabel("target display_name", resolvedTarget.DisplayName, MaxDisplayNameLen); err != nil {
			return MigrationPlan{}, err
		}
	}
	if resolvedTarget.Machine != "" {
		if err := validatePlainLabel("target machine", resolvedTarget.Machine, MaxMachineLen); err != nil {
			return MigrationPlan{}, err
		}
	}
	if resolvedTarget.ExternalID != "" {
		if err := validateExternalID(resolvedTarget.ExternalID); err != nil {
			return MigrationPlan{}, err
		}
	}

	if targetProv, isAgentTarget := resolvedTarget.Kind.ProviderKind(); isAgentTarget {
		if resolvedTarget.Slug != "" {
			s, sErr := kernel.NewSlug(string(resolvedTarget.Slug))
			if sErr != nil {
				return MigrationPlan{}, fmt.Errorf("invalid target workspace slug: %w", sErr)
			}
			resolvedTarget.Slug = s
		} else {
			baseName := resolvedTarget.DisplayName
			if baseName == "" {
				baseName = source.Config.EffectiveDisplayName() + "-" + targetProv.ID()
			}
			existing := map[kernel.Slug]struct{}{validSourceSlug: {}}
			resolvedTarget.Slug = DeriveWorkspaceSlug(baseName, resolvedTarget.ExternalID, existing)
		}
		if resolvedTarget.Slug == validSourceSlug {
			return MigrationPlan{}, fmt.Errorf("target workspace slug %q cannot match source workspace slug", resolvedTarget.Slug)
		}
		if resolvedTarget.DisplayName == "" {
			resolvedTarget.DisplayName = source.Config.EffectiveDisplayName()
		}
		if resolvedTarget.Machine == "" {
			resolvedTarget.Machine = source.Config.Machine
		}
	} else {
		resolvedTarget.Slug = ""
	}

	plan := MigrationPlan{
		SourceSlug: validSourceSlug,
		SourceKind: source.Config.Provider,
		Target:     resolvedTarget,
		Mode:       mode,
		Categories: cats,
	}

	if mode == MigrationMove {
		plan.Warnings = append(plan.Warnings,
			fmt.Sprintf("Move mode keeps %s intact until the migrated files are reviewed and committed.", validSourceSlug))
	}

	tracker := newRelPathCollisionTracker()

	switch resolvedTarget.Kind {
	case TargetOpenBot, TargetGrokBot, TargetMuse, TargetDot:
		if err := planAgentWorkspaceMigration(&plan, tracker, source, resolvedTarget, cats); err != nil {
			return MigrationPlan{}, err
		}
	case TargetMixtapeGlobal:
		if err := planMixtapeGlobalMigration(&plan, tracker, source, cats); err != nil {
			return MigrationPlan{}, err
		}
	}

	finalizeMigrationPlan(&plan)
	return plan, nil
}

func planAgentWorkspaceMigration(
	plan *MigrationPlan,
	tracker *relPathCollisionTracker,
	source WorkspaceView,
	target MigrationTarget,
	cats MigrationCategories,
) error {
	targetProv, ok := target.Kind.ProviderKind()
	if !ok {
		return fmt.Errorf("target %q is not an agent provider", target.Kind)
	}
	wsPrefix := WorkspacesDir + "/" + string(target.Slug) + "/"

	cfg := WorkspaceConfig{
		Slug:        target.Slug,
		Provider:    targetProv,
		DisplayName: target.DisplayName,
		Mode:        SyncModeBackup,
		Machine:     target.Machine,
		ExternalID:  target.ExternalID,
	}
	if cats.Skills && len(source.Config.Skills) > 0 {
		cfg.Skills = slices.Clone(source.Config.Skills)
	}
	cfgText, err := FormatWorkspaceConfig(cfg)
	if err != nil {
		return fmt.Errorf("build target workspace.toml: %w", err)
	}
	if err := addPlannedFile(plan, tracker, wsPrefix+WorkspaceConfigFile, WorkspaceConfigFile, "config", cfgText); err != nil {
		return err
	}

	sameProvider := source.Config.Provider == targetProv
	if targetProv == ProviderDot {
		note := "Dot is cloud-coordinated over MCP (no direct hub push); connect Dot to Mixtape's Remote MCP URL and ask Dot to read this workspace via read_agent_workspace."
		plan.Warnings = append(plan.Warnings, note)
		plan.RelinkNotices = append(plan.RelinkNotices, note)
	}

	if cats.Instructions && source.Instructions != nil {
		body := string(source.Instructions.Body.Raw())
		relPath := wsPrefix + InstructionsFile
		added, addErr := tryAddPlannedFile(plan, tracker, relPath, source.Instructions.RelPath, "instructions", body)
		if addErr != nil {
			return addErr
		}
		if added {
			bucket := CompatAdapted
			summary := fmt.Sprintf("Adapted agent instructions from %s into %s workspace instructions.",
				source.Config.Provider.DisplayName(), targetProv.DisplayName())
			if targetProv == ProviderDot {
				if sameProvider {
					bucket = CompatExact
					summary = "Copied Dot instructions into the target workspace; Dot can read them over Mixtape MCP."
				} else {
					summary = fmt.Sprintf("Prepared %s instructions as Markdown for Dot to read over Mixtape MCP (read_agent_workspace).", source.Config.Provider.DisplayName())
				}
			} else if sameProvider {
				bucket = CompatExact
				summary = fmt.Sprintf("Copied agent instructions directly into %s workspace.", targetProv.DisplayName())
			}
			plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
				Bucket:     bucket,
				Category:   "instructions",
				SourcePath: source.Instructions.RelPath,
				TargetPath: relPath,
				Summary:    summary,
			})
		}
	}

	if cats.Memory {
		memFiles := sortedWorkspaceFiles(source.Memory)
		for _, mf := range memFiles {
			rel, okRel := cleanMigrationSubpath(mf.RelPath)
			if !okRel {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("skipped invalid memory path %q", mf.RelPath))
				continue
			}
			targetPath := wsPrefix + rel
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, mf.RelPath, "memory", string(mf.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     CompatExact,
					Category:   "memory",
					SourcePath: mf.RelPath,
					TargetPath: targetPath,
					Summary:    "Portable Markdown memory note copied without changes.",
				})
			}
		}
		chanFiles := sortedWorkspaceFiles(source.Channels)
		for _, cf := range chanFiles {
			rel, okRel := cleanMigrationSubpath(cf.RelPath)
			if !okRel {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("skipped invalid channel path %q", cf.RelPath))
				continue
			}
			targetPath := wsPrefix + rel
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, cf.RelPath, "memory", string(cf.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				bucket := CompatExact
				summary := "Channel memory note copied without changes."
				if targetProv != ProviderOpenBot {
					bucket = CompatAdapted
					summary = fmt.Sprintf("Copied channel memory note as reference Markdown for %s.", targetProv.DisplayName())
				}
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     bucket,
					Category:   "memory",
					SourcePath: cf.RelPath,
					TargetPath: targetPath,
					Summary:    summary,
				})
			}
		}
	}

	if cats.Routines {
		routineFiles := sortedWorkspaceFiles(source.Routines)
		for _, rf := range routineFiles {
			rel, okRel := cleanMigrationSubpath(rf.RelPath)
			if !okRel {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("skipped invalid routine path %q", rf.RelPath))
				continue
			}
			targetPath := wsPrefix + rel
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, rf.RelPath, "routines", string(rf.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				bucket := CompatAdapted
				summary := fmt.Sprintf("Saved routine as reference Markdown because %s does not run scheduled routines natively.", targetProv.DisplayName())
				switch targetProv {
				case ProviderOpenBot:
					if sameProvider {
						bucket = CompatExact
						summary = "Copied OpenBot routine definition into the target workspace."
					} else {
						summary = "Adapted routine Markdown for the OpenBot workspace."
					}
				case ProviderDot:
					summary = "Saved routine as Markdown for Dot to read via Mixtape MCP and recreate as a Dot routine."
				case ProviderGrokBot, ProviderMuse:
					// Keep default reference Markdown summary.
				}
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     bucket,
					Category:   "routines",
					SourcePath: rf.RelPath,
					TargetPath: targetPath,
					Summary:    summary,
				})
			}
		}
	}

	if cats.Skills {
		if source.SkillsDoc != nil {
			targetPath := wsPrefix + SkillsDocFile
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, source.SkillsDoc.RelPath, "skills", string(source.SkillsDoc.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     CompatRelink,
					Category:   "skills",
					SourcePath: source.SkillsDoc.RelPath,
					TargetPath: targetPath,
					Summary:    fmt.Sprintf("Copied skill inventory; install or place the referenced skills for %s on the target machine.", targetProv.DisplayName()),
				})
				plan.RelinkNotices = append(plan.RelinkNotices,
					fmt.Sprintf("Verify and install the skills listed in %s on %s.", targetPath, targetProv.DisplayName()))
			}
		}
		if len(source.Config.Skills) > 0 {
			plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
				Bucket:     CompatExact,
				Category:   "skills",
				SourcePath: WorkspaceConfigFile,
				TargetPath: wsPrefix + WorkspaceConfigFile,
				Summary:    fmt.Sprintf("Carried over %d Mixtape skill placement(s) in workspace.toml.", len(source.Config.Skills)),
			})
		}
	}

	if cats.MCP && source.MCPServers != nil {
		targetPath := wsPrefix + MCPServersFile
		added, addErr := tryAddPlannedFile(plan, tracker, targetPath, source.MCPServers.RelPath, "mcp", string(source.MCPServers.Body.Raw()))
		if addErr != nil {
			return addErr
		}
		if added {
			notice := fmt.Sprintf("MCP server metadata was copied to %s, but credentials never migrate; re-link keys in Mixtape's keystore or %s.",
				targetPath, targetProv.DisplayName())
			plan.RelinkNotices = append(plan.RelinkNotices, notice)
			plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
				Bucket:     CompatRelink,
				Category:   "mcp",
				SourcePath: source.MCPServers.RelPath,
				TargetPath: targetPath,
				Summary:    notice,
			})
		}
	}

	return nil
}

func planMixtapeGlobalMigration(
	plan *MigrationPlan,
	tracker *relPathCollisionTracker,
	source WorkspaceView,
	cats MigrationCategories,
) error {
	sourceSlug := string(plan.SourceSlug)

	if cats.Instructions && source.Instructions != nil {
		targetPath := "AGENTS.md"
		added, addErr := tryAddPlannedFile(plan, tracker, targetPath, source.Instructions.RelPath, "instructions", string(source.Instructions.Body.Raw()))
		if addErr != nil {
			return addErr
		}
		if added {
			plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
				Bucket:     CompatAdapted,
				Category:   "instructions",
				SourcePath: source.Instructions.RelPath,
				TargetPath: targetPath,
				Summary:    fmt.Sprintf("Appends agent instructions to global AGENTS.md under a labeled <!-- mixtape:migrated-from:%s --> section without overwriting existing global instructions.", sourceSlug),
			})
		}
	}

	if cats.Memory {
		memFiles := sortedWorkspaceFiles(source.Memory)
		for _, mf := range memFiles {
			rel, okRel := cleanMigrationSubpath(mf.RelPath)
			if !okRel {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("skipped invalid memory path %q", mf.RelPath))
				continue
			}
			inner := strings.TrimPrefix(rel, MemoryDir+"/")
			targetPath := MemoryDir + "/" + sourceSlug + "/" + inner
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, mf.RelPath, "memory", string(mf.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     CompatExact,
					Category:   "memory",
					SourcePath: mf.RelPath,
					TargetPath: targetPath,
					Summary:    "Copied Markdown memory note directly into Mixtape Global memory.",
				})
			}
		}
		chanFiles := sortedWorkspaceFiles(source.Channels)
		for _, cf := range chanFiles {
			rel, okRel := cleanMigrationSubpath(cf.RelPath)
			if !okRel {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("skipped invalid channel path %q", cf.RelPath))
				continue
			}
			inner := strings.TrimPrefix(rel, ChannelsDir+"/")
			targetPath := resolveGlobalChannelTargetPath(tracker, sourceSlug, inner)
			added, addErr := tryAddPlannedFile(plan, tracker, targetPath, cf.RelPath, "memory", string(cf.Body.Raw()))
			if addErr != nil {
				return addErr
			}
			if added {
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     CompatAdapted,
					Category:   "memory",
					SourcePath: cf.RelPath,
					TargetPath: targetPath,
					Summary:    "Converted channel memory note into a Mixtape Global memory note.",
				})
			}
		}
	}

	if cats.Routines {
		usedSlugs := make(map[kernel.Slug]struct{})
		routineFiles := sortedWorkspaceFiles(source.Routines)
		for _, rf := range routineFiles {
			body := string(rf.Body.Raw())
			if !validateMigratableContent(plan, rf.RelPath, "routines", body) {
				continue
			}
			rCfg, promptBody := buildGlobalRoutineFromWorkspaceFile(source.Config, rf, body, usedSlugs)
			tomlText, err := coreroutines.FormatRoutineConfig(rCfg)
			if err != nil {
				isSecretErr := isRoutineConfigSecretErr(err)
				if isSecretErr {
					plan.SecretBlocks = append(plan.SecretBlocks, rf.RelPath)
				}
				msg := fmt.Sprintf("%s: refused routine migration (%v)", rf.RelPath, err)
				plan.Warnings = append(plan.Warnings, msg)
				summary := "Skipped routine because its metadata failed validation."
				if isSecretErr {
					summary = "Skipped routine because its metadata could not be migrated cleanly without secrets."
				}
				plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
					Bucket:     CompatRelink,
					Category:   "routines",
					SourcePath: rf.RelPath,
					Summary:    summary,
				})
				continue
			}
			if _, hasSecret := secret.FirstLine(tomlText); hasSecret {
				plan.SecretBlocks = append(plan.SecretBlocks, rf.RelPath)
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s: refused routine.toml because it looks like a secret", rf.RelPath))
				continue
			}

			routineDir := coreroutines.RoutinesDir + "/" + string(rCfg.Slug) + "/"
			tomlPath := routineDir + coreroutines.ConfigFile
			promptPath := routineDir + coreroutines.PromptFile

			if err := addPlannedFile(plan, tracker, tomlPath, rf.RelPath, "routines", tomlText); err != nil {
				return err
			}
			if err := addPlannedFile(plan, tracker, promptPath, rf.RelPath, "routines", promptBody); err != nil {
				return err
			}
			plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
				Bucket:     CompatAdapted,
				Category:   "routines",
				SourcePath: rf.RelPath,
				TargetPath: routineDir,
				Summary:    "Converted workspace routine into Mixtape schema v1 routine.toml and PROMPT.md (disabled by default until reviewed).",
			})
		}
	}

	if cats.Skills && (source.SkillsDoc != nil || len(source.Config.Skills) > 0) {
		srcPath := SkillsDocFile
		if source.SkillsDoc == nil {
			srcPath = WorkspaceConfigFile
		}
		notice := "Review and enable this agent's skills in Mixtape's global Skills placements."
		plan.RelinkNotices = append(plan.RelinkNotices, notice)
		plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
			Bucket:     CompatRelink,
			Category:   "skills",
			SourcePath: srcPath,
			Summary:    notice,
		})
	}

	if cats.MCP && source.MCPServers != nil {
		notice := "MCP servers from this workspace cannot auto-migrate credentials; add them in Mixtape MCP and store keys in the hub keystore."
		plan.RelinkNotices = append(plan.RelinkNotices, notice)
		plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
			Bucket:     CompatRelink,
			Category:   "mcp",
			SourcePath: source.MCPServers.RelPath,
			Summary:    notice,
		})
	}

	return nil
}

func buildGlobalRoutineFromWorkspaceFile(
	wsCfg WorkspaceConfig,
	rf WorkspaceFile,
	body string,
	usedSlugs map[kernel.Slug]struct{},
) (coreroutines.RoutineConfig, string) {
	title := extractRoutineTitle(rf, body)
	title = sanitizeDiscoveredText(title, coreroutines.MaxTitleLen)
	if title == "" {
		title = "Migrated routine"
	}

	machine := sanitizeDiscoveredText(wsCfg.Machine, coreroutines.MaxMachineLen)
	seedID := string(wsCfg.Slug) + ":" + rf.RelPath
	slug := coreroutines.DeriveRoutineSlug(machine, title, seedID)
	if _, exists := usedSlugs[slug]; exists {
		slug = DeriveWorkspaceSlug(string(slug), seedID, usedSlugs)
	}
	usedSlugs[slug] = struct{}{}

	sched := extractRoutineScheduleSpec(body)
	createdBy := sanitizeDiscoveredText(string(wsCfg.Slug), coreroutines.MaxLabelLen)

	cfg := coreroutines.RoutineConfig{
		Schema:         coreroutines.SchemaVersion,
		Slug:           slug,
		Source:         coreroutines.SourceManual,
		Machine:        machine,
		Title:          title,
		Enabled:        false,
		CreatedBy:      createdBy,
		CreationSource: "migration",
		Schedule:       sched,
	}
	prompt := strings.TrimRight(body, "\n") + "\n"
	return cfg, prompt
}

func extractRoutineTitle(rf WorkspaceFile, body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "# "); ok {
			if t := strings.TrimSpace(rest); t != "" {
				return t
			}
		}
	}
	base := rf.Name
	if base == "" {
		base = rf.RelPath
		if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
			base = base[idx+1:]
		}
	}
	base = strings.TrimSuffix(base, ".md")
	base = strings.TrimSuffix(base, ".MD")
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.ReplaceAll(base, "_", " ")
	return strings.TrimSpace(base)
}

func extractRoutineScheduleSpec(body string) coreroutines.ScheduleSpec {
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(trimmed, "- **Schedule:**")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		lower := strings.ToLower(rest)

		tz := ""
		if openIdx := strings.LastIndexByte(rest, '('); openIdx >= 0 && strings.HasSuffix(rest, ")") {
			tz = sanitizeDiscoveredText(rest[openIdx+1:len(rest)-1], coreroutines.MaxScheduleFieldLen)
		}

		backtickVal := ""
		if first := strings.IndexByte(rest, '`'); first >= 0 {
			if second := strings.IndexByte(rest[first+1:], '`'); second >= 0 {
				backtickVal = strings.TrimSpace(rest[first+1 : first+1+second])
			}
		}

		switch {
		case strings.Contains(lower, "cron") && backtickVal != "":
			return coreroutines.ScheduleSpec{
				Type:     coreroutines.ScheduleCron,
				Cron:     sanitizeDiscoveredText(backtickVal, coreroutines.MaxScheduleFieldLen),
				Timezone: tz,
			}
		case strings.Contains(lower, "interval") && backtickVal != "":
			if ms, err := strconv.ParseInt(backtickVal, 10, 64); err == nil && ms >= 0 {
				return coreroutines.ScheduleSpec{
					Type:     coreroutines.ScheduleInterval,
					EveryMS:  ms,
					Timezone: tz,
				}
			}
		case strings.Contains(lower, "event") && backtickVal != "":
			return coreroutines.ScheduleSpec{
				Type:     coreroutines.ScheduleEvent,
				Event:    sanitizeDiscoveredText(backtickVal, coreroutines.MaxScheduleFieldLen),
				Timezone: tz,
			}
		case strings.Contains(lower, "webhook"):
			return coreroutines.ScheduleSpec{
				Type:     coreroutines.ScheduleWebhook,
				Timezone: tz,
			}
		}
	}
	return coreroutines.ScheduleSpec{
		Type:  coreroutines.ScheduleEvent,
		Event: "manual",
	}
}

func validateMigratableContent(plan *MigrationPlan, sourcePath, category, content string) bool {
	if len(content) > MaxFileBytes || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		msg := fmt.Sprintf("%s: skipped because file is oversized, non-UTF-8, or contains NUL bytes", sourcePath)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
			Bucket:     CompatRelink,
			Category:   category,
			SourcePath: sourcePath,
			Summary:    msg,
		})
		return false
	}
	if line, hasSecret := secret.FirstLine(content); hasSecret {
		plan.SecretBlocks = append(plan.SecretBlocks, sourcePath)
		msg := fmt.Sprintf("%s: excluded because line %d looks like a secret", sourcePath, line)
		plan.Warnings = append(plan.Warnings, msg)
		plan.Compatibility = append(plan.Compatibility, CompatibilityItem{
			Bucket:     CompatRelink,
			Category:   category,
			SourcePath: sourcePath,
			Summary:    "Excluded from migration because secret-shaped content was detected; remove or move the secret to Mixtape's keystore first.",
		})
		return false
	}
	return true
}

func isRoutineConfigSecretErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "secret-shaped value") || strings.Contains(lower, "looks like a secret")
}

type relPathCollisionTracker struct {
	folded map[string]string
	dirs   map[string]string
}

func newRelPathCollisionTracker() *relPathCollisionTracker {
	return &relPathCollisionTracker{
		folded: make(map[string]string),
		dirs:   make(map[string]string),
	}
}

func (t *relPathCollisionTracker) check(relPath string) error {
	lower := strings.ToLower(relPath)
	if other, ok := t.folded[lower]; ok {
		if other == relPath {
			return fmt.Errorf("duplicate path %q", relPath)
		}
		return fmt.Errorf("paths %q and %q differ only in case", relPath, other)
	}
	if dir, ok := t.dirs[lower]; ok {
		return fmt.Errorf("path %q is a file while %q is a directory", relPath, dir)
	}
	for i := range len(relPath) {
		if relPath[i] != '/' {
			continue
		}
		dir := relPath[:i]
		key := strings.ToLower(dir)
		if file, ok := t.folded[key]; ok {
			return fmt.Errorf("path %q is a file while %q is a directory", file, dir)
		}
		if existing, ok := t.dirs[key]; ok && existing != dir {
			return fmt.Errorf("directories %q and %q differ only in case", dir, existing)
		}
	}
	return nil
}

func (t *relPathCollisionTracker) add(relPath string) error {
	if err := t.check(relPath); err != nil {
		return err
	}
	lower := strings.ToLower(relPath)
	for i := range len(relPath) {
		if relPath[i] != '/' {
			continue
		}
		dir := relPath[:i]
		key := strings.ToLower(dir)
		if _, ok := t.dirs[key]; !ok {
			t.dirs[key] = dir
		}
	}
	t.folded[lower] = relPath
	return nil
}

func resolveGlobalChannelTargetPath(tracker *relPathCollisionTracker, sourceSlug, inner string) string {
	base := MemoryDir + "/" + sourceSlug + "/channels/" + inner
	if ValidateRelPath(base) == nil && tracker.check(base) == nil {
		return base
	}
	dir := ""
	file := inner
	if slash := strings.LastIndexByte(inner, '/'); slash >= 0 {
		dir = inner[:slash+1]
		file = inner[slash+1:]
	}
	stem := file
	ext := ""
	if dot := strings.LastIndexByte(file, '.'); dot > 0 {
		stem = file[:dot]
		ext = file[dot:]
	}
	for n := 2; n <= 1000; n++ {
		cand := MemoryDir + "/" + sourceSlug + "/channels/" + dir + stem + "-" + strconv.Itoa(n) + ext
		if ValidateRelPath(cand) == nil && tracker.check(cand) == nil {
			return cand
		}
	}
	alt := MemoryDir + "/" + sourceSlug + "/channel-notes/" + inner
	if ValidateRelPath(alt) == nil && tracker.check(alt) == nil {
		return alt
	}
	for n := 2; n <= 1000; n++ {
		cand := MemoryDir + "/" + sourceSlug + "/channel-notes-" + strconv.Itoa(n) + "/" + inner
		if ValidateRelPath(cand) == nil && tracker.check(cand) == nil {
			return cand
		}
	}
	return base
}

func tryAddPlannedFile(plan *MigrationPlan, tracker *relPathCollisionTracker, targetPath, sourcePath, category, content string) (bool, error) {
	if !validateMigratableContent(plan, sourcePath, category, content) {
		return false, nil
	}
	if err := ValidateRelPath(targetPath); err != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s: skipped invalid target path %q (%v)", sourcePath, targetPath, err))
		return false, nil
	}
	if err := addPlannedFile(plan, tracker, targetPath, sourcePath, category, content); err != nil {
		return false, err
	}
	return true, nil
}

func addPlannedFile(plan *MigrationPlan, tracker *relPathCollisionTracker, targetPath, sourcePath, category, content string) error {
	if err := tracker.add(targetPath); err != nil {
		return fmt.Errorf("migration target path collision for %q: %w", targetPath, err)
	}
	plan.Files = append(plan.Files, PlannedFile{
		RelPath:       targetPath,
		SourcePath:    sourcePath,
		Category:      category,
		Content:       content,
		SHA256:        ContentSHA256(content),
		NonExecutable: true,
		Flags:         scanTagged(targetPath, content),
	})
	return nil
}

func finalizeMigrationPlan(plan *MigrationPlan) {
	slices.SortFunc(plan.Files, func(a, b PlannedFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	slices.SortFunc(plan.Compatibility, func(a, b CompatibilityItem) int {
		if c := cmp.Compare(string(a.Bucket), string(b.Bucket)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		if c := cmp.Compare(a.SourcePath, b.SourcePath); c != 0 {
			return c
		}
		if c := cmp.Compare(a.TargetPath, b.TargetPath); c != 0 {
			return c
		}
		return cmp.Compare(a.Summary, b.Summary)
	})
	slices.Sort(plan.SecretBlocks)
	plan.SecretBlocks = slices.Compact(plan.SecretBlocks)
	slices.Sort(plan.RelinkNotices)
	plan.RelinkNotices = slices.Compact(plan.RelinkNotices)
	slices.Sort(plan.Warnings)
	plan.Warnings = slices.Compact(plan.Warnings)

	plan.PlanHash = computeMigrationPlanHash(*plan)
}

func computeMigrationPlanHash(plan MigrationPlan) string {
	h := sha256.New()
	writeField := func(s string) {
		_, _ = h.Write([]byte(strconv.Itoa(len(s))))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte("\n"))
	}
	writeField("migration-plan-v1")
	writeField(string(plan.SourceSlug))
	writeField(string(plan.SourceKind))
	writeField(string(plan.Target.Kind))
	writeField(string(plan.Target.Slug))
	writeField(string(plan.Mode))
	writeField(fmt.Sprintf("%t,%t,%t,%t,%t",
		plan.Categories.Instructions,
		plan.Categories.Skills,
		plan.Categories.Memory,
		plan.Categories.Routines,
		plan.Categories.MCP,
	))
	for _, f := range plan.Files {
		writeField("file")
		writeField(f.RelPath)
		writeField(f.SHA256)
		writeField(strconv.FormatBool(f.NonExecutable))
	}
	for _, blk := range plan.SecretBlocks {
		writeField("secret-block")
		writeField(blk)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PortableBundleEntry describes one regular, non-executable file stored in a portable bundle archive.
type PortableBundleEntry struct {
	Path          string      `json:"path"`
	Category      string      `json:"category"`
	SHA256        string      `json:"sha256"`
	Bytes         int         `json:"bytes"`
	NonExecutable bool        `json:"non_executable"`
	Flags         []scan.Flag `json:"flags,omitempty"`
}

// PortableBundleManifest is the deterministic manifest.json written inside an
// exported portable agent workspace zip bundle.
type PortableBundleManifest struct {
	Schema        int                   `json:"schema"`
	SourceSlug    kernel.Slug           `json:"source_slug"`
	Provider      ProviderKind          `json:"provider"`
	DisplayName   string                `json:"display_name"`
	Categories    MigrationCategories   `json:"categories"`
	Entries       []PortableBundleEntry `json:"entries"`
	SecretBlocks  []string              `json:"secret_blocks,omitempty"`
	RelinkNotices []string              `json:"relink_notices,omitempty"`
	BundleHash    string                `json:"bundle_hash"`
}

// PortableBundlePlan pairs the deterministic manifest with the exact validated,
// secret-free file payloads ready to stream into a portable zip archive.
type PortableBundlePlan struct {
	Manifest PortableBundleManifest `json:"manifest"`
	Files    []PlannedFile          `json:"files"`
}

// PlanPortableBundle computes a pure, deterministic, secret-free portable
// export plan for ws covering the requested categories.
func PlanPortableBundle(ws WorkspaceView, cats MigrationCategories) (PortableBundlePlan, error) {
	validSlug, err := kernel.NewSlug(string(ws.Config.Slug))
	if err != nil {
		return PortableBundlePlan{}, fmt.Errorf("invalid workspace slug: %w", err)
	}
	if !ws.Config.Provider.Valid() {
		return PortableBundlePlan{}, fmt.Errorf("invalid workspace provider %q", ws.Config.Provider)
	}
	if !cats.Any() {
		return PortableBundlePlan{}, errors.New("select at least one category to export")
	}

	displayName := sanitizeDiscoveredText(ws.Config.EffectiveDisplayName(), MaxDisplayNameLen)
	if displayName == "" {
		displayName = string(validSlug)
	}

	tracker := newRelPathCollisionTracker()
	if err := tracker.add("manifest.json"); err != nil {
		return PortableBundlePlan{}, err
	}

	var (
		files         []PlannedFile
		totalBytes    int64
		secretBlocks  []string
		relinkNotices []string
	)
	addBundleFile := func(relPath, category, content string) error {
		if err := ValidateRemoteRelPath(relPath); err != nil {
			return fmt.Errorf("invalid bundle file path %q: %w", relPath, err)
		}
		if len(content) > MaxFileBytes {
			return fmt.Errorf("bundle file %q exceeds maximum size of %d bytes", relPath, MaxFileBytes)
		}
		if !utf8.ValidString(content) {
			return fmt.Errorf("bundle file %q is not valid UTF-8", relPath)
		}
		if strings.ContainsRune(content, 0) {
			return fmt.Errorf("bundle file %q contains a NUL byte", relPath)
		}
		if _, hasSecret := secret.FirstLine(content); hasSecret {
			secretBlocks = append(secretBlocks, relPath)
			return nil
		}
		if err := tracker.add(relPath); err != nil {
			return fmt.Errorf("portable bundle path collision for %q: %w", relPath, err)
		}
		if len(files) >= MaxFilesPerWorkspace {
			return fmt.Errorf("portable bundle exceeds maximum of %d files", MaxFilesPerWorkspace)
		}
		if totalBytes+int64(len(content)) > MaxBundleBytes {
			return fmt.Errorf("portable bundle exceeds maximum uncompressed size of %d bytes", MaxBundleBytes)
		}
		totalBytes += int64(len(content))
		files = append(files, PlannedFile{
			RelPath:       relPath,
			SourcePath:    relPath,
			Category:      category,
			Content:       content,
			SHA256:        ContentSHA256(content),
			NonExecutable: true,
			Flags:         scanTagged(relPath, content),
		})
		return nil
	}

	if cats.Instructions && ws.Instructions != nil {
		if err := addBundleFile(InstructionsFile, "instructions", string(ws.Instructions.Body.Raw())); err != nil {
			return PortableBundlePlan{}, err
		}
	}
	if cats.Memory {
		for _, mf := range sortedWorkspaceFiles(ws.Memory) {
			if err := addBundleFile(mf.RelPath, "memory", string(mf.Body.Raw())); err != nil {
				return PortableBundlePlan{}, err
			}
		}
		for _, cf := range sortedWorkspaceFiles(ws.Channels) {
			if err := addBundleFile(cf.RelPath, "memory", string(cf.Body.Raw())); err != nil {
				return PortableBundlePlan{}, err
			}
		}
	}
	if cats.Routines {
		for _, rf := range sortedWorkspaceFiles(ws.Routines) {
			if err := addBundleFile(rf.RelPath, "routines", string(rf.Body.Raw())); err != nil {
				return PortableBundlePlan{}, err
			}
		}
	}
	if cats.Skills && ws.SkillsDoc != nil {
		if err := addBundleFile(SkillsDocFile, "skills", string(ws.SkillsDoc.Body.Raw())); err != nil {
			return PortableBundlePlan{}, err
		}
		relinkNotices = append(relinkNotices, "Skill directories are not bundled; re-install or place skills from Mixtape after import.")
	}
	if cats.MCP && ws.MCPServers != nil {
		if err := addBundleFile(MCPServersFile, "mcp", string(ws.MCPServers.Body.Raw())); err != nil {
			return PortableBundlePlan{}, err
		}
		relinkNotices = append(relinkNotices, "MCP credentials are never exported in portable bundles; re-link API keys after import.")
	}

	slices.SortFunc(files, func(a, b PlannedFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	slices.Sort(secretBlocks)
	secretBlocks = slices.Compact(secretBlocks)
	slices.Sort(relinkNotices)
	relinkNotices = slices.Compact(relinkNotices)

	entries := make([]PortableBundleEntry, 0, len(files))
	h := sha256.New()
	writeHashField := func(s string) {
		_, _ = h.Write([]byte(strconv.Itoa(len(s))))
		_, _ = h.Write([]byte(":"))
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte("\n"))
	}
	writeHashField("portable-bundle-v1")
	writeHashField(string(validSlug))
	writeHashField(string(ws.Config.Provider))
	for _, f := range files {
		entries = append(entries, PortableBundleEntry{
			Path:          f.RelPath,
			Category:      f.Category,
			SHA256:        f.SHA256,
			Bytes:         len(f.Content),
			NonExecutable: true,
			Flags:         f.Flags,
		})
		writeHashField("entry")
		writeHashField(f.RelPath)
		writeHashField(f.SHA256)
	}
	for _, blk := range secretBlocks {
		writeHashField("secret-block")
		writeHashField(blk)
	}

	manifest := PortableBundleManifest{
		Schema:        PortableBundleSchemaVersion,
		SourceSlug:    validSlug,
		Provider:      ws.Config.Provider,
		DisplayName:   displayName,
		Categories:    cats,
		Entries:       entries,
		SecretBlocks:  secretBlocks,
		RelinkNotices: relinkNotices,
		BundleHash:    hex.EncodeToString(h.Sum(nil)),
	}
	return PortableBundlePlan{
		Manifest: manifest,
		Files:    files,
	}, nil
}

func sortedWorkspaceFiles(in []WorkspaceFile) []WorkspaceFile {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b WorkspaceFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return out
}

func cleanMigrationSubpath(rel string) (string, bool) {
	if err := ValidateRemoteRelPath(rel); err != nil {
		return "", false
	}
	return rel, true
}
