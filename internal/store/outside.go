package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// HookScriptName is the conventional script file name inside a Mixtape hook folder.
const HookScriptName = "run.sh"

// Rules configures owner-vs-tool path classification for outside scanning.
type Rules struct {
	OwnerDirs    []string
	ToolPrefixes []string
	ToolNames    map[string]string
}

// DefaultRules returns Mixtape's default owner vs tool path classification rules.
func DefaultRules() Rules {
	return Rules{
		OwnerDirs: []string{
			".claude",
			".codex",
			".agents",
			".config/opencode",
			".gemini",
			".copilot",
			".cursor",
			".kiro",
			".grok",
			".pi",
			".local/bin",
			"Projects",
		},
		ToolPrefixes: []string{
			".local/share/",
			".local/lib/",
			".local/state/",
			".config/herdr/",
			".t3/",
			".cua-driver/",
			".npm/",
			".cargo/",
		},
		ToolNames: map[string]string{
			"herdr":      "Herdr",
			"cua-driver": "cua-driver",
			"omarchy":    "omarchy",
			"t3":         "t3",
		},
	}
}

// PlaceKind classifies who owns a filesystem path discovered during outside scanning.
type PlaceKind int

const (
	// PlaceOwner means the path belongs to the machine owner.
	PlaceOwner PlaceKind = iota
	// PlaceTool means the path belongs to an installed tool or package.
	PlaceTool
	// PlaceClaudePlugin means the path is inside Claude Code's plugin cache.
	PlaceClaudePlugin
	// PlaceCodexSystem means the path is inside Codex's built-in .system directory.
	PlaceCodexSystem
)

// Place identifies the owner category (and optional tool name) of a path.
type Place struct {
	Kind PlaceKind
	Tool string
}

// PlaceOf classifies path relative to home using rules.
func PlaceOf(home string, rules Rules, path string) Place {
	slash := filepath.ToSlash(filepath.Clean(path))
	homeSlash := strings.TrimRight(filepath.ToSlash(filepath.Clean(home)), "/")

	if strings.Contains(slash, "/.claude/plugins/cache/") {
		return Place{Kind: PlaceClaudePlugin}
	}
	if strings.Contains(slash, "/.codex/skills/.system/") || strings.HasSuffix(slash, "/.codex/skills/.system") {
		return Place{Kind: PlaceCodexSystem}
	}
	if strings.Contains(slash, "/node_modules/") {
		return Place{Kind: PlaceTool}
	}
	if strings.HasPrefix(slash, "/nix/store/") {
		rest := strings.TrimPrefix(slash, "/nix/store/")
		seg := rest
		if idx := strings.IndexByte(seg, '/'); idx >= 0 {
			seg = seg[:idx]
		}
		if dash := strings.IndexByte(seg, '-'); dash >= 0 && dash+1 < len(seg) {
			return Place{Kind: PlaceTool, Tool: seg[dash+1:]}
		}
		return Place{Kind: PlaceTool}
	}
	if strings.HasPrefix(slash, "/usr/share/") {
		rest := strings.TrimPrefix(slash, "/usr/share/")
		seg := rest
		if idx := strings.IndexByte(seg, '/'); idx >= 0 {
			seg = seg[:idx]
		}
		return Place{Kind: PlaceTool, Tool: seg}
	}
	if homeSlash != "" && strings.HasPrefix(slash, homeSlash+"/") {
		rel := strings.TrimPrefix(slash, homeSlash+"/")
		if strings.HasPrefix(rel, ".local/share/") {
			rest := strings.TrimPrefix(rel, ".local/share/")
			seg := rest
			if idx := strings.IndexByte(seg, '/'); idx >= 0 {
				seg = seg[:idx]
			}
			return Place{Kind: PlaceTool, Tool: seg}
		}
		if strings.HasPrefix(rel, ".local/lib/") || strings.HasPrefix(rel, ".local/state/") {
			return Place{Kind: PlaceTool}
		}
		if strings.HasPrefix(rel, ".config/herdr/") {
			return Place{Kind: PlaceTool, Tool: "herdr"}
		}
		if strings.HasPrefix(rel, ".t3/") {
			return Place{Kind: PlaceTool, Tool: "t3"}
		}
		if strings.HasPrefix(rel, ".cua-driver/") {
			return Place{Kind: PlaceTool, Tool: "cua-driver"}
		}
		for _, prefix := range rules.ToolPrefixes {
			if strings.HasPrefix(rel, prefix) {
				seg := strings.Trim(strings.TrimPrefix(prefix, "."), "/")
				if idx := strings.IndexByte(seg, '/'); idx >= 0 {
					seg = seg[idx+1:]
				}
				return Place{Kind: PlaceTool, Tool: seg}
			}
		}
		return Place{Kind: PlaceOwner}
	}
	return Place{Kind: PlaceTool}
}

// OriginKind describes how an outside skill sits in a harness skill directory.
type OriginKind int

const (
	// OriginOwnFolder means a real directory directly in the harness skill dir.
	OriginOwnFolder OriginKind = iota
	// OriginLinked means a symlink pointing outside the Mixtape store.
	OriginLinked
)

// Origin describes where an outside skill lives.
type Origin struct {
	Kind   OriginKind
	Target string
}

// OutsideSkill describes one unmanaged skill discovered in a harness skill directory.
type OutsideSkill struct {
	Key         string
	Name        string
	Path        string
	Shown       string
	Harnesses   []kernel.HarnessKind
	Origin      Origin
	Place       Place
	Description string
	FileCount   int
	Kept        bool
	Blocked     string
}

// SkillInspection summarizes safety and readability checks on an outside skill folder.
type SkillInspection struct {
	Tree        Tree
	Description string
	HasSecret   bool
	Blocked     string
}

// InspectSkillTree reads a skill folder via ReadTree and checks for secrets, symlinks,
// and missing SKILL.md.
func InspectSkillTree(folder string) (SkillInspection, error) {
	tree, err := ReadTree(folder)
	if err != nil {
		return SkillInspection{}, err
	}
	var desc string
	hasSkillMD := false
	hasSecret := false
	for _, f := range tree.Files {
		if f.Rel == "SKILL.md" {
			hasSkillMD = true
			if utf8.Valid(f.Bytes) {
				fm, err := ParseSkillFrontmatter(string(f.Bytes))
				if err == nil {
					desc = fm.Description
				}
			}
		}
		if utf8.Valid(f.Bytes) && secret.InScript(string(f.Bytes)) {
			hasSecret = true
		}
	}
	var blocked string
	switch {
	case !hasSkillMD:
		blocked = "Missing SKILL.md"
	case len(tree.Skipped) > 0:
		blocked = "Folder contains symlinks or special files"
	case hasSecret:
		blocked = "Looks like it holds a key or token"
	}
	return SkillInspection{
		Tree:        tree,
		Description: desc,
		HasSecret:   hasSecret,
		Blocked:     blocked,
	}, nil
}

// ReadSkillTreeSafe reads an outside skill strictly anchored inside home, refusing
// symlinked ancestor directories when item.Origin is OriginOwnFolder.
func ReadSkillTreeSafe(home string, item OutsideSkill, allowLinked bool) (Tree, error) {
	if item.Origin.Kind == OriginOwnFolder {
		ok, err := checkNoSymlinksUnder(home, item.Path, false)
		if err != nil {
			return Tree{}, fmt.Errorf("skill path contains a symlink: %w", err)
		}
		if !ok {
			return Tree{}, os.ErrNotExist
		}
		return ReadTree(item.Path)
	}
	if !allowLinked {
		return Tree{}, errors.New("skill is a symlink; explicit approval required to read target")
	}
	target := item.Origin.Target
	if target == "" {
		return Tree{}, errors.New("symlink target is empty")
	}
	return ReadTree(target)
}

// FormatToolName formats a discovered tool owner slug for display.
func FormatToolName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case "omarchy":
		return "Omarchy"
	case "homebrew", "brew":
		return "Homebrew"
	case "nix":
		return "Nix"
	case "mixtape":
		return "Mixtape"
	case "codex":
		return "Codex"
	case "claude":
		return "Claude"
	case "cua":
		return "Cua"
	case "herdr":
		return "Herdr"
	case "cua-driver":
		return "cua-driver"
	default:
		allASCIIAlpha := true
		for i := 0; i < len(trimmed); i++ {
			c := trimmed[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				allASCIIAlpha = false
				break
			}
		}
		if allASCIIAlpha {
			return strings.ToUpper(trimmed[:1]) + trimmed[1:]
		}
		return trimmed
	}
}

const maxOutsideDirEntries = 1024

// IsClaudeNonSkillDir reports whether a real directory under ~/.claude/skills is
// a known non-skill folder owned by Mixtape's Claude Code MCP plugin
// (`mixtape-mcp/.claude-plugin/`) or Claude Code's internal cloud-sync bucket
// (`synced/.bucket-*` with no `SKILL.md`), matching crates/mixtape-fs/src/outside.rs.
//
// An optional full path may be passed as the second argument for full on-disk
// verification; single-argument callers fall back to basic name filtering.
func IsClaudeNonSkillDir(name string, path ...string) bool {
	if len(path) > 0 && path[0] != "" {
		dir := path[0]
		if !isRealDir(dir) {
			return false
		}
		if name == harness.ClaudePluginName && isRealDir(filepath.Join(dir, ".claude-plugin")) {
			return true
		}
		if name == "synced" && !HasSkillMD(dir) {
			f, err := os.Open(dir) // #nosec G304 -- validated real dir inside ~/.claude/skills
			if err != nil {
				return false
			}
			entries, readErr := f.ReadDir(maxOutsideDirEntries)
			closeQuiet(f)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return false
			}
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), ".bucket-") {
					continue
				}
				fi, lerr := os.Lstat(filepath.Join(dir, e.Name()))
				if lerr == nil && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular() {
					return true
				}
			}
		}
		return false
	}
	return strings.HasPrefix(name, ".") || name == "cache" || name == "plugins"
}

func isRealDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir()
}

// HookOwnerKind classifies who installed a hook command found in a harness config.
type HookOwnerKind int

const (
	// HookOwnerUser means the machine owner wrote the hook.
	HookOwnerUser HookOwnerKind = iota
	// HookOwnerTool means an external tool installed the hook.
	HookOwnerTool
	// HookOwnerMixtape means Mixtape already manages this hook.
	HookOwnerMixtape
)

// HookOwner identifies who owns a discovered harness hook.
type HookOwner struct {
	Kind HookOwnerKind
	Name string
}

// HookOwnerOf determines whether command belongs to Mixtape, an external tool, or the owner.
func HookOwnerOf(home string, rules Rules, command string) HookOwner {
	if managedName, ok := harness.HookManagedName(command); ok {
		return HookOwner{Kind: HookOwnerMixtape, Name: managedName}
	}
	lower := strings.ToLower(command)
	if strings.Contains(lower, "herdr-") || strings.Contains(lower, "/.config/herdr/") {
		return HookOwner{Kind: HookOwnerTool, Name: "Herdr"}
	}
	parsed := catalog.ReadHookCommand(command)
	var allPaths []catalog.PathAt
	for _, sc := range parsed.Scripts {
		allPaths = append(allPaths, sc.Path)
	}
	allPaths = append(allPaths, parsed.AlsoAt...)
	for _, ref := range allPaths {
		var abs string
		switch p := ref.(type) {
		case catalog.PathAtAbsolute:
			abs = p.Path
		case catalog.PathAtHome:
			abs = filepath.Join(home, filepath.FromSlash(p.Rest))
		case catalog.PathAtOwn:
			continue
		default:
			continue
		}
		// Standard system binaries/temp paths outside home as command arguments are not tool installs.
		homeSlash := strings.TrimRight(filepath.ToSlash(filepath.Clean(home)), "/")
		absSlash := filepath.ToSlash(filepath.Clean(abs))
		inHome := homeSlash != "" && strings.HasPrefix(absSlash, homeSlash+"/")
		if !inHome && isSystemUtilityPath(abs) {
			continue
		}
		place := PlaceOf(home, rules, abs)
		if place.Kind == PlaceTool && place.Tool != "" {
			return HookOwner{Kind: HookOwnerTool, Name: place.Tool}
		}
	}
	return HookOwner{Kind: HookOwnerUser}
}

func isSystemBinPath(abs string) bool {
	if abs == "/" {
		return true
	}
	for _, prefix := range []string{"/bin/", "/usr/bin/", "/sbin/", "/usr/sbin/", "/dev/", "/etc/"} {
		if strings.HasPrefix(abs, prefix) {
			return true
		}
	}
	return false
}

func isSystemUtilityPath(abs string) bool {
	if isSystemBinPath(abs) {
		return true
	}
	for _, prefix := range []string{"/tmp/", "/var/tmp/"} {
		if strings.HasPrefix(abs, prefix) {
			return true
		}
	}
	return false
}

// MixtapeEvent maps a harness-specific hook event string to Mixtape's canonical HookEvent.
func MixtapeEvent(event string) (catalog.HookEvent, bool) {
	switch event {
	case "SessionStart", "sessionStart":
		return catalog.HookSessionStart, true
	case "UserPromptSubmit", "UserPrompt", "PreInvocation", "pre_invocation", "pre_user_prompt", "userPromptSubmitted", "BeforeAgent":
		return catalog.HookUserPrompt, true
	case "PreToolUse", "preToolUse", "BeforeTool", "pre_run_command", "pre_write_code", "pre_read_code", "pre_mcp_tool_use":
		return catalog.HookPreToolUse, true
	case "PostToolUse", "postToolUse", "AfterTool", "post_run_command", "post_write_code", "post_read_code", "post_mcp_tool_use":
		return catalog.HookPostToolUse, true
	case "Stop", "stop", "AfterAgent", "post_agent_response":
		return catalog.HookStop, true
	default:
		return "", false
	}
}

// SuggestHookName derives a kebab-case Mixtape hook slug from a command's script
// filename, falling back to "<harness>-<event>".
func SuggestHookName(kind kernel.HarnessKind, event, command string) string {
	parsed := catalog.ReadHookCommand(command)
	var allPaths []catalog.PathAt
	for _, sc := range parsed.Scripts {
		allPaths = append(allPaths, sc.Path)
	}
	allPaths = append(allPaths, parsed.AlsoAt...)
	for _, ref := range allPaths {
		var p string
		switch v := ref.(type) {
		case catalog.PathAtAbsolute:
			p = v.Path
		case catalog.PathAtHome:
			p = v.Rest
		case catalog.PathAtOwn:
			p = v.File
		}
		if p == "" || isSystemBinPath(p) {
			continue
		}
		base := filepath.Base(p)
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		if slug := slugifyName(stem); slug != "" {
			return slug
		}
	}
	prefix := strings.Split(string(kind), "-")[0]
	return slugifyName(prefix + "-" + event)
}

// OutsideHook describes an unmanaged hook discovered in a harness config file.
type OutsideHook struct {
	Key          string
	Kind         kernel.HarnessKind
	Config       string
	Event        string
	Matcher      *string
	Command      string
	Timeout      *uint64
	Owner        HookOwner
	MixtapeEvent *catalog.HookEvent
	Name         string
	Kept         bool
	Carry        HookCarry
}

// Project returns the project slug if this hook came from a project config ("<proj>:.<rel>").
func (h OutsideHook) Project() (string, bool) {
	return projectOfConfig(h.Config)
}

func projectOfConfig(config string) (string, bool) {
	project, rel, ok := strings.Cut(config, ":")
	if !ok || !strings.HasPrefix(rel, ".") {
		return "", false
	}
	if _, err := kernel.NewSlug(project); err != nil {
		return "", false
	}
	return project, true
}

// ToolOwner returns the external tool name when this hook is tool-owned.
func (h OutsideHook) ToolOwner() (string, bool) {
	if h.Owner.Kind == HookOwnerTool && h.Owner.Name != "" {
		return h.Owner.Name, true
	}
	return "", false
}

// CleanupNotice returns manual removal guidance when mxtp will not auto-replace the entry.
func (h OutsideHook) CleanupNotice() string {
	return cleanupNoticeFor(h.Kind, h.Config)
}

func cleanupNoticeFor(kind kernel.HarnessKind, config string) string {
	isJSONFile := strings.EqualFold(filepath.Ext(config), ".json")
	switch kind {
	case kernel.HarnessGrok:
		if isJSONFile {
			return fmt.Sprintf("Remove %s after syncing so it doesn't run twice", config)
		}
		return "Remove the original file in ~/.grok/hooks/ after syncing so it doesn't run twice"
	case kernel.HarnessCopilot:
		if isJSONFile {
			return fmt.Sprintf("Remove %s after syncing so it doesn't run twice", config)
		}
		return "Remove the original file in ~/.copilot/hooks/ after syncing so it doesn't run twice"
	case kernel.HarnessClaudeCode:
		if config != "~/.claude/settings.json" {
			return fmt.Sprintf("Remove the original entry in %s after syncing so it doesn't run twice", config)
		}
	case kernel.HarnessCodex:
		if config != "~/.codex/hooks.json" {
			return fmt.Sprintf("Remove the original entry in %s after syncing so it doesn't run twice", config)
		}
	case kernel.HarnessOpenCode, kernel.HarnessPi, kernel.HarnessAntigravity, kernel.HarnessAmp,
		kernel.HarnessMuse, kernel.HarnessCursor, kernel.HarnessKiro, kernel.HarnessT3,
		kernel.HarnessHerdr, kernel.HarnessClaudeDesktop:
		// Checked below for project configs.
	}
	if _, ok := projectOfConfig(config); ok {
		return fmt.Sprintf("Remove the original entry in %s after syncing so it doesn't run twice", config)
	}
	return ""
}

// HardBlocked returns the non-overridable block reason (secret, unsupported event,
// project-scoped hook, or unsupported harness event combo).
func (h OutsideHook) HardBlocked() string {
	if catalog.CommandHoldsSecret(h.Command) || secret.InScript(h.Command) {
		return "Command looks like it holds a key or token"
	}
	if proj, ok := h.Project(); ok {
		return fmt.Sprintf("Belongs to project %s; project hooks stay in their repo", proj)
	}
	if h.MixtapeEvent == nil {
		return fmt.Sprintf("Mixtape has no %s event", h.Event)
	}
	hKind := kernelKindToHarness(h.Kind)
	hev := hookEventToHarness(*h.MixtapeEvent)
	switch hKind {
	case harness.HarnessAntigravity:
		if _, supported := harness.AntigravityEvent(hev); !supported {
			return fmt.Sprintf("Antigravity does not support managed %s hooks", *h.MixtapeEvent)
		}
	case harness.HarnessClaudeCode:
		if _, supported := harness.ClaudeEvent(hev); !supported {
			return fmt.Sprintf("Claude Code does not support managed %s hooks", *h.MixtapeEvent)
		}
	case harness.HarnessCodex:
		if _, supported := harness.CodexEvent(hev); !supported {
			return fmt.Sprintf("Codex does not support managed %s hooks", *h.MixtapeEvent)
		}
	case harness.HarnessCopilot:
		if _, supported := harness.CopilotEvent(hev); !supported {
			return fmt.Sprintf("Copilot does not support managed %s hooks", *h.MixtapeEvent)
		}
	case harness.HarnessOpenCode, harness.HarnessPi, harness.HarnessAmp, harness.HarnessMuse,
		harness.HarnessGrok, harness.HarnessCursor, harness.HarnessKiro, harness.HarnessT3,
		harness.HarnessHerdr, harness.HarnessClaudeDesktop:
		// No managed event mismatch for these harnesses.
	}
	return ""
}

// Blocked returns why this hook cannot be auto-imported (hard block OR tool-owned).
func (h OutsideHook) Blocked() string {
	if hard := h.HardBlocked(); hard != "" {
		return hard
	}
	if tool, ok := h.ToolOwner(); ok {
		return "Added by " + tool
	}
	return ""
}

// CanImportWithOverride reports whether an owner may explicitly override a soft tool block.
func (h OutsideHook) CanImportWithOverride() bool {
	return h.HardBlocked() == ""
}

// HookScriptForOutside renders run.sh for an imported outside hook.
func HookScriptForOutside(hook OutsideHook) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&b, "# Brought into Mixtape from %s (%s).\n", hook.Config, hook.Event)
	if notice := hook.CleanupNotice(); notice != "" {
		b.WriteString("# Note: ")
		b.WriteString(notice)
		b.WriteString(".\n")
	}
	b.WriteString(strings.TrimSpace(hook.Carry.Command))
	b.WriteByte('\n')
	return b.String()
}

// MachinesLine formats `machines = ["<machine>"]\n` for hook.toml.
func MachinesLine(machine string) string {
	return fmt.Sprintf("machines = [%s]\n", formatTOMLBasicString(machine))
}

// HookManifestForOutside renders hook.toml for an imported outside hook and verifies
// it parses back cleanly as a HookManifest.
func HookManifestForOutside(hook OutsideHook, machine string) (string, error) {
	if hook.MixtapeEvent == nil {
		return "", &userError{msg: fmt.Sprintf("Mixtape has no %s event", hook.Event)}
	}
	ev := *hook.MixtapeEvent
	var b strings.Builder
	desc := fmt.Sprintf("Brought in from %s's %s", hook.Kind.DisplayName(), hook.Config)
	b.WriteString("description = ")
	b.WriteString(formatTOMLBasicString(desc))
	b.WriteByte('\n')
	b.WriteString("event = ")
	b.WriteString(formatTOMLBasicString(string(ev)))
	b.WriteByte('\n')
	if hook.Matcher != nil && strings.TrimSpace(*hook.Matcher) != "" {
		b.WriteString("matcher = ")
		b.WriteString(formatTOMLBasicString(*hook.Matcher))
		b.WriteByte('\n')
	}
	b.WriteString("run = ")
	b.WriteString(formatTOMLBasicString(HookScriptName))
	b.WriteByte('\n')
	if hook.Timeout != nil {
		if norm, ok := harness.NormalizeTimeoutSecs(*hook.Timeout); ok {
			fmt.Fprintf(&b, "timeout = %d\n", norm)
		}
	}
	b.WriteString("harnesses = [")
	b.WriteString(formatTOMLBasicString(string(hook.Kind)))
	b.WriteString("]\n")
	if hook.CleanupNotice() == "" {
		b.WriteString("replaces = ")
		b.WriteString(formatTOMLBasicString(hook.Command))
		b.WriteByte('\n')
	}
	if hook.Carry.MachineOnly != nil && machine != "" {
		b.WriteString(MachinesLine(machine))
	}
	text := b.String()
	if _, err := ParseHookManifest(text); err != nil {
		return "", err
	}
	return text, nil
}

// NotesIndex builds or appends to memory/projects/<project>/index.md when importing
// Claude Code project notes, preserving existing lines.
func NotesIndex(existing *string, project, host string, files []string) string {
	var text string
	if existing == nil {
		text = fmt.Sprintf(
			"# %s: Claude Code's notes\n\nClaude Code's own notes on %s, brought into Mixtape. Each line says which\nmachine a note came from.\n\n",
			project, project,
		)
	} else {
		text = *existing
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	var b strings.Builder
	b.WriteString(text)
	for _, f := range files {
		needle := fmt.Sprintf("](%s)", f)
		if !strings.Contains(text, needle) {
			fmt.Fprintf(&b, "- [%s](%s) · from %s\n", f, f, host)
		}
	}
	return b.String()
}

// ProjectNotes describes unmanaged Claude Code project memory notes for one project.
type ProjectNotes struct {
	Project string
	Dir     string
	Shown   string
	Files   []string
	Kept    bool
}

// StrayNotes describes unmanaged notes sitting in an unlinked Claude memory folder.
type StrayNotes struct {
	Key   string
	Dir   string
	Shown string
	Files []string
	Kept  bool
}

// OutsideDef describes an unmanaged command or agent definition outside Mixtape.
type OutsideDef struct {
	Key     string
	Kind    catalog.DefKind
	Harness kernel.HarnessKind
	Name    string
	Path    string
	Shown   string
	Kept    bool
}

// SwitchedOff records a project skill currently switched off for one or more present harnesses.
type SwitchedOff struct {
	Project kernel.Slug
	Name    kernel.Slug
	Agents  []kernel.HarnessKind
}

// Outside aggregates every unmanaged item discovered across harnesses and projects.
type Outside struct {
	Skills       []OutsideSkill
	Instructions []OutsideInstruction
	Hooks        []OutsideHook
	MCP          []OutsideServer
	Subagents    []OutsideAgent
	Defs         []OutsideDef
	ProjectNotes []ProjectNotes
	StrayNotes   []StrayNotes
	SwitchedOff  []SwitchedOff
}

// ScanOutside scans all harnesses and projects under srcs for unmanaged items without
// modifying anything on disk.
func ScanOutside(srcs Sources, cat *catalog.StoreCatalog, keep catalog.Keep) Outside {
	return ScanOutsideWith(srcs, cat, DefaultRules(), keep, "")
}

// ScanOutsideWith scans with explicit rules and optional machine name for machine-scoped keep.
func ScanOutsideWith(srcs Sources, cat *catalog.StoreCatalog, rules Rules, keep catalog.Keep, machine string) Outside {
	var out Outside
	out.Skills = ScanSkillsForMachine(srcs, cat, rules, keep, machine)
	out.Instructions = ScanOutsideInstructionsForMachine(srcs, keep, machine)
	out.Hooks = scanOutsideHooks(srcs, cat, rules, keep, machine)
	managedMCP := UnpinnedForHub(srcs.Knowledge)
	out.MCP = ScanOutsideMCP(srcs.Home, managedMCP, keep)
	out.Subagents = OutsideSubagentsForMachine(srcs.Home, srcs.Knowledge, keep, machine)
	out.Defs = scanOutsideDefs(srcs, keep, machine)
	out.ProjectNotes, out.StrayNotes = OutsideMemoryForMachine(srcs, keep, machine)

	if cat != nil {
		present := make(map[kernel.HarnessKind]struct{})
		for _, hv := range ScanHarnesses(srcs) {
			if hv.Present {
				present[hv.Kind] = struct{}{}
			}
		}
		for proj, skills := range cat.Placements.Project {
			for name, pl := range skills {
				exists := false
				for _, s := range cat.Skills {
					if s.Name == name && s.Home.Kind == catalog.SkillHomeProject && s.Home.Project == proj {
						exists = true
						break
					}
				}
				if !exists {
					continue
				}
				var agents []kernel.HarnessKind
				for _, k := range pl.Off {
					if _, ok := present[k]; ok {
						agents = append(agents, k)
					}
				}
				if len(agents) > 0 {
					out.SwitchedOff = append(out.SwitchedOff, SwitchedOff{
						Project: proj,
						Name:    name,
						Agents:  agents,
					})
				}
			}
		}
	}
	return out
}

// SkillsOutsideCount returns the count of non-kept outside skills.
func SkillsOutsideCount(out Outside) int {
	n := 0
	for _, s := range out.Skills {
		if !s.Kept {
			n++
		}
	}
	return n
}

// ScanSkillsForMachine scans all harness skill directories under srcs.Home for unmanaged skills.
func ScanSkillsForMachine(srcs Sources, _ *catalog.StoreCatalog, rules Rules, keep catalog.Keep, machine string) []OutsideSkill {
	byPath := make(map[string]*OutsideSkill)
	var order []string

	for _, layout := range harness.Layouts() {
		kKind := harnessKindToKernel(layout.Kind)
		for _, relDir := range layout.SkillDirs {
			dir := filepath.Join(srcs.Home, filepath.FromSlash(relDir))
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				name := entry.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				full := filepath.Join(dir, name)
				if relDir == ".claude/skills" && IsClaudeNonSkillDir(name, full) {
					continue
				}
				classified := classifyInstalledSkill(full, name, srcs)
				if _, isOutside := classified.(catalog.SkillOutside); !isOutside {
					continue
				}
				fi, err := os.Lstat(full)
				if err != nil {
					continue
				}
				var origin Origin
				var targetForPlace string
				if fi.Mode()&os.ModeSymlink != 0 {
					rawTarget, err := os.Readlink(full)
					if err != nil {
						continue
					}
					resolved := rawTarget
					if !filepath.IsAbs(resolved) {
						resolved = filepath.Join(dir, resolved)
					}
					canon, err := filepath.EvalSymlinks(resolved)
					if err != nil {
						continue
					}
					origin = Origin{Kind: OriginLinked, Target: canon}
					targetForPlace = canon
				} else if fi.IsDir() {
					if !HasSkillMD(full) {
						continue
					}
					origin = Origin{Kind: OriginOwnFolder}
					targetForPlace = full
				} else {
					continue
				}

				cleanKey := filepath.Clean(targetForPlace)
				if existing, dup := byPath[cleanKey]; dup {
					if !containsHarnessKind(existing.Harnesses, kKind) {
						existing.Harnesses = append(existing.Harnesses, kKind)
					}
					continue
				}

				shown := srcs.Display(full)
				kept := isKeptForMachine(keep, catalog.KeepSkill, machine, shown)
				var desc, blocked string
				var fileCount int
				if insp, err := InspectSkillTree(targetForPlace); err == nil {
					desc = insp.Description
					blocked = insp.Blocked
					fileCount = len(insp.Tree.Files)
				}
				item := &OutsideSkill{
					Key:         catalog.KeepKey(catalog.KeepSkill, shown),
					Name:        name,
					Path:        full,
					Shown:       shown,
					Harnesses:   []kernel.HarnessKind{kKind},
					Origin:      origin,
					Place:       PlaceOf(srcs.Home, rules, targetForPlace),
					Description: desc,
					FileCount:   fileCount,
					Kept:        kept,
					Blocked:     blocked,
				}
				byPath[cleanKey] = item
				order = append(order, cleanKey)
			}
		}
	}

	sort.Strings(order)
	out := make([]OutsideSkill, 0, len(order))
	for _, k := range order {
		if item, ok := byPath[k]; ok && item != nil {
			out = append(out, *item)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Shown < out[j].Shown
	})
	return out
}

func containsHarnessKind(list []kernel.HarnessKind, k kernel.HarnessKind) bool {
	for _, x := range list {
		if x == k {
			return true
		}
	}
	return false
}

func isKeptForMachine(keep catalog.Keep, kind catalog.KeepKind, machine, shown string) bool {
	if machine != "" {
		return keep.KeepsRemote(kind, machine, shown)
	}
	return keep.Keeps(kind, shown)
}

func outsideHookFingerprint(parts ...string) string {
	h := sha256.New()
	var lenBuf [8]byte
	for _, p := range parts {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(p)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(p))
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:6])
}

func trimmedOptStr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func alreadyInMixtapeHook(cat *catalog.StoreCatalog, kKind kernel.HarnessKind, cfgShown string, fh catalog.FoundHook) bool {
	if cat == nil {
		return false
	}
	if _, isProj := projectOfConfig(cfgShown); isProj || cleanupNoticeFor(kKind, cfgShown) != "" {
		return false
	}
	ev, okEv := MixtapeEvent(fh.Event)
	if !okEv {
		return false
	}
	foundMatcher := trimmedOptStr(fh.Matcher)
	var foundTimeout uint32
	hasFoundTimeout := false
	if fh.Timeout != nil {
		if norm, ok := harness.NormalizeTimeoutSecs(*fh.Timeout); ok {
			foundTimeout = norm
			hasFoundTimeout = true
		}
	}
	for _, h := range cat.Hooks {
		if h.Scope.Kind != kernel.ScopeKindGlobal {
			continue
		}
		if h.Manifest.IsCustom() {
			continue
		}
		if h.Manifest.Replaces == nil || *h.Manifest.Replaces != fh.Command {
			continue
		}
		if h.Manifest.Event != ev {
			continue
		}
		if trimmedOptStr(h.Manifest.Matcher) != foundMatcher {
			continue
		}
		if hasFoundTimeout {
			if h.Manifest.Timeout == nil || *h.Manifest.Timeout != foundTimeout {
				continue
			}
		} else if h.Manifest.Timeout != nil {
			continue
		}
		if len(h.Manifest.Harnesses) > 0 && !containsHarnessKind(h.Manifest.Harnesses, kKind) {
			continue
		}
		return true
	}
	return false
}

// ScanOutsideHooks discovers unmanaged hooks in harness config files under srcs.Home.
func ScanOutsideHooks(srcs Sources, keep catalog.Keep, machine string) []OutsideHook {
	return scanOutsideHooks(srcs, nil, DefaultRules(), keep, machine)
}

func scanOutsideHooks(srcs Sources, cat *catalog.StoreCatalog, rules Rules, keep catalog.Keep, machine string) []OutsideHook {
	taken := make(map[string]struct{})
	if cat != nil {
		for _, h := range cat.Hooks {
			if h.Scope.Kind == kernel.ScopeKindGlobal {
				taken[h.Name.String()] = struct{}{}
			}
		}
	}

	var out []OutsideHook
	pushFound := func(kKind kernel.HarnessKind, cfgShown string, found []catalog.FoundHook) {
		for _, fh := range found {
			owner := HookOwnerOf(srcs.Home, rules, fh.Command)
			if owner.Kind == HookOwnerMixtape || strings.TrimSpace(fh.Command) == "" || alreadyInMixtapeHook(cat, kKind, cfgShown, fh) {
				continue
			}
			var mev *catalog.HookEvent
			if ev, ok := MixtapeEvent(fh.Event); ok {
				evCopy := ev
				mev = &evCopy
			}
			matcher := ""
			if fh.Matcher != nil {
				matcher = *fh.Matcher
			}
			timeout := ""
			if fh.Timeout != nil {
				timeout = strconv.FormatUint(*fh.Timeout, 10)
			}
			shown := fmt.Sprintf("%s#%s", cfgShown, outsideHookFingerprint(string(kKind), fh.Event, matcher, fh.Command, timeout))
			kept := isKeptForMachine(keep, catalog.KeepHook, machine, shown)

			base := SuggestHookName(kKind, fh.Event, fh.Command)
			name := base
			for n := 2; ; n++ {
				if _, used := taken[name]; !used {
					break
				}
				name = fmt.Sprintf("%s-%d", base, n)
			}
			taken[name] = struct{}{}

			out = append(out, OutsideHook{
				Key:          catalog.KeepKey(catalog.KeepHook, shown),
				Kind:         kKind,
				Config:       cfgShown,
				Event:        fh.Event,
				Matcher:      fh.Matcher,
				Command:      fh.Command,
				Timeout:      fh.Timeout,
				Owner:        owner,
				MixtapeEvent: mev,
				Name:         name,
				Kept:         kept,
				Carry:        CarryHook(srcs.Home, fh.Command),
			})
		}
	}

	canonHome := srcs.Home
	if c, err := filepath.EvalSymlinks(srcs.Home); err == nil {
		canonHome = c
	}

	for _, layout := range harness.Layouts() {
		if !layout.HasHookConfig {
			continue
		}
		kKind := harnessKindToKernel(layout.Kind)
		cfgPath := filepath.Join(srcs.Home, filepath.FromSlash(layout.HookConfig))
		pushFound(kKind, srcs.Display(cfgPath), scanHarnessHooks(layout.Kind, cfgPath))
		if layout.Kind == harness.HarnessAntigravity {
			for _, cfgDir := range T3AntigravityConfigDirs(srcs.Home) {
				profileHooks := filepath.Join(cfgDir, "hooks.json")
				if SymlinkPointsToGlobal(profileHooks, cfgPath) {
					continue
				}
				canonHooks := profileHooks
				if rel, ok := stripRawPathPrefix(srcs.Home, profileHooks); ok {
					canonHooks = filepath.Join(canonHome, filepath.FromSlash(rel))
				}
				pushFound(kKind, srcs.Display(profileHooks), readHookFileBoundedUnder(canonHome, layout.Kind, canonHooks))
			}
		}
	}

	// Global local overrides in `~/.claude/settings.local.json` (read-only, symlink-refusing).
	claudeLocal := filepath.Join(srcs.Home, ".claude", "settings.local.json")
	canonClaudeLocal := filepath.Join(canonHome, ".claude", "settings.local.json")
	if localHooks := readHookFileBoundedUnder(canonHome, harness.HarnessClaudeCode, canonClaudeLocal); len(localHooks) > 0 {
		pushFound(kernel.HarnessClaudeCode, srcs.Display(claudeLocal), localHooks)
	}

	// Registered project repos' Claude Code and Codex hook configs (read-only, symlink-refusing).
	projectHookFiles := []struct {
		rel   string
		hKind harness.Kind
		kKind kernel.HarnessKind
	}{
		{".claude/settings.json", harness.HarnessClaudeCode, kernel.HarnessClaudeCode},
		{".claude/settings.local.json", harness.HarnessClaudeCode, kernel.HarnessClaudeCode},
		{".codex/hooks.json", harness.HarnessCodex, kernel.HarnessCodex},
	}
	for _, proj := range srcs.Projects {
		if proj.Root == "" {
			continue
		}
		canonRoot := proj.Root
		if c, err := filepath.EvalSymlinks(proj.Root); err == nil {
			canonRoot = c
		}
		for _, pf := range projectHookFiles {
			canonPath := filepath.Join(canonRoot, filepath.FromSlash(pf.rel))
			if found := readHookFileBoundedUnder(canonRoot, pf.hKind, canonPath); len(found) > 0 {
				cfgShown := fmt.Sprintf("%s:%s", proj.Name.String(), pf.rel)
				pushFound(pf.kKind, cfgShown, found)
			}
		}
	}

	return out
}

func defKeepKind(kind catalog.DefKind) catalog.KeepKind {
	if kind == catalog.DefCommand {
		return catalog.KeepCommand
	}
	return catalog.KeepAgent
}

func scanOutsideDefs(srcs Sources, keep catalog.Keep, machine string) []OutsideDef {
	canonHome := srcs.Home
	if c, err := filepath.EvalSymlinks(srcs.Home); err == nil {
		canonHome = c
	}
	mixtapeCopies := filepath.Join(canonHome, ".local", "share", "mixtape")

	storeDirs := make(map[catalog.DefKind]string)
	if srcs.Knowledge != "" {
		for _, dk := range catalog.AllDefKinds() {
			p := filepath.Join(srcs.Knowledge, dk.StoreDir())
			if c, err := filepath.EvalSymlinks(p); err == nil {
				storeDirs[dk] = c
			}
		}
	}

	type dedupKey struct {
		kind catalog.DefKind
		path string
	}
	seen := make(map[dedupKey]struct{})
	var out []OutsideDef

	for _, layout := range harness.Layouts() {
		kKind := harnessKindToKernel(layout.Kind)
		for _, dk := range catalog.AllDefKinds() {
			var dirs []string
			if dk == catalog.DefCommand {
				dirs = layout.CommandDirs
			} else {
				dirs = layout.AgentDirs
			}
			for _, relDir := range dirs {
				var format harness.DefFormat
				var okFmt bool
				if dk == catalog.DefCommand {
					format, okFmt = harness.CommandFormat(relDir)
				} else {
					format, okFmt = harness.AgentFormat(relDir)
				}
				if !okFmt {
					continue
				}
				ext := ".md"
				if format == harness.DefFormatCodex {
					ext = ".toml"
				}
				dir := filepath.Join(srcs.Home, filepath.FromSlash(relDir))
				f, err := os.Open(dir) // #nosec G304 -- harness definition dir under srcs.Home
				if err != nil {
					continue
				}
				entries, readErr := f.ReadDir(maxOutsideDirEntries)
				closeQuiet(f)
				if readErr != nil && !errors.Is(readErr, io.EOF) {
					continue
				}
				names := make([]string, 0, len(entries))
				for _, e := range entries {
					names = append(names, e.Name())
				}
				sort.Strings(names)
				for _, fileName := range names {
					if strings.HasPrefix(fileName, ".") || !strings.HasSuffix(fileName, ext) {
						continue
					}
					stem := strings.TrimSuffix(fileName, ext)
					if stem == "" {
						continue
					}
					full := filepath.Join(dir, fileName)
					fi, lerr := os.Lstat(full)
					if lerr != nil {
						continue
					}
					isLink := fi.Mode()&os.ModeSymlink != 0
					if !isLink && !fi.Mode().IsRegular() {
						continue
					}
					keyPath := filepath.Clean(full)
					if realPath, rerr := filepath.EvalSymlinks(full); rerr == nil {
						rfi, serr := os.Stat(realPath)
						if serr != nil || !rfi.Mode().IsRegular() {
							continue
						}
						if storeDir, okStore := storeDirs[dk]; okStore && filepath.Dir(realPath) == storeDir {
							continue
						}
						if realPath == mixtapeCopies || strings.HasPrefix(realPath, mixtapeCopies+string(filepath.Separator)) {
							continue
						}
						keyPath = filepath.Clean(realPath)
					} else if !isLink {
						continue
					}
					dkKey := dedupKey{kind: dk, path: keyPath}
					if _, dup := seen[dkKey]; dup {
						continue
					}
					seen[dkKey] = struct{}{}

					shown := srcs.Display(full)
					kk := defKeepKind(dk)
					out = append(out, OutsideDef{
						Key:     catalog.KeepKey(kk, shown),
						Kind:    dk,
						Harness: kKind,
						Name:    stem,
						Path:    full,
						Shown:   shown,
						Kept:    isKeptForMachine(keep, kk, machine, shown),
					})
				}
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// OutsideMemoryForMachine discovers unmanaged Claude Code project memory folders
// (linked to configured projects or stray under ~/.claude/projects/).
func OutsideMemoryForMachine(srcs Sources, keep catalog.Keep, machine string) ([]ProjectNotes, []StrayNotes) {
	var projNotes []ProjectNotes
	var strayNotes []StrayNotes
	knownDirs := make(map[string]struct{})

	for _, proj := range srcs.Projects {
		memDir := harness.ClaudeProjectMemory(srcs.Home, proj.Root)
		knownDirs[filepath.Clean(memDir)] = struct{}{}
		fi, err := os.Lstat(memDir)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		files := listMarkdownFiles(memDir)
		if len(files) == 0 {
			continue
		}
		shown := srcs.Display(memDir)
		kept := isKeptForMachine(keep, catalog.KeepMemory, machine, shown)
		projNotes = append(projNotes, ProjectNotes{
			Project: proj.Name.String(),
			Dir:     memDir,
			Shown:   shown,
			Files:   files,
			Kept:    kept,
		})
	}

	claudeProjects := filepath.Join(srcs.Home, ".claude", "projects")
	if entries, err := os.ReadDir(claudeProjects); err == nil {
		for _, entry := range entries {
			memDir := filepath.Join(claudeProjects, entry.Name(), "memory")
			if _, known := knownDirs[filepath.Clean(memDir)]; known {
				continue
			}
			fi, err := os.Lstat(memDir)
			if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				continue
			}
			files := listMarkdownFiles(memDir)
			if len(files) == 0 {
				continue
			}
			shown := srcs.Display(memDir)
			kept := isKeptForMachine(keep, catalog.KeepMemory, machine, shown)
			strayNotes = append(strayNotes, StrayNotes{
				Key:   catalog.KeepKey(catalog.KeepMemory, shown),
				Dir:   memDir,
				Shown: shown,
				Files: files,
				Kept:  kept,
			})
		}
	}
	return projNotes, strayNotes
}

// ReadStrayNote reads one markdown note inside a Claude memory directory, refusing
// traversal and symlinks and blocking secrets.
func ReadStrayNote(home, dir, fileName string) (string, error) {
	if !catalog.PlainFileName(fileName) {
		return "", errors.New("invalid note filename")
	}
	full := filepath.Join(dir, fileName)
	ok, err := checkNoSymlinksUnder(home, full, false)
	if err != nil {
		return "", errors.New("note path contains a symlink")
	}
	if !ok {
		return "", os.ErrNotExist
	}
	data, err := safefs.ReadBoundedRegular(full, catalog.MaxEditBytes)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("note is not valid UTF-8")
	}
	text := string(data)
	if secret.InScript(text) {
		return "", &userError{msg: "This note looks like it holds a key or token, so Mixtape won't bring it into git."}
	}
	return text, nil
}

func listMarkdownFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".md") {
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
