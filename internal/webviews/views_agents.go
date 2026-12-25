package webviews

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// AgentSyncBadge describes the live sync status badge & LED shown for a
// connected persistent agent workspace.
type AgentSyncBadge struct {
	State  string // "synced" | "pending" | "error" | "conflict"
	LED    string // "live" | "locked" | "conflict" | "offline"
	Label  string // "Synced" | "Pending" | "Error" | "Conflict"
	Detail string
}

// AgentRow is one connected workspace card/row on /agents.
type AgentRow struct {
	Slug          string
	DisplayName   string
	Provider      string
	ProviderID    string
	ModeLabel     string
	IsTwoWay      bool
	ConflictCount int
	Route         string
	Machine       string
	Paused        bool
	MigratedTo    string
	Sync          AgentSyncBadge
	LastSyncText  string
	FileCount     int
	MemoryCount   int
	SkillCount    int
	ChannelCount  int
	RoutineCount  int
	MCPCount      int
	FlagCount     int
	InventoryText string
	ErrorText     string
	Href          string
	MigrateHref   string
	JustImported  bool
	HasAvatar     bool
	AvatarIsBloub bool
	AvatarHref    string
	Icon          template.HTML
}

// DiscoveredAgentItem is one selectable unimported agent inside a Discovery Card.
type DiscoveredAgentItem struct {
	Key           string
	DisplayName   string
	Provider      string
	ProviderID    string
	Role          string
	Machine       string
	ExternalID    string
	SuggestedSlug string
	Endpoint      string
	NotesCount    int
	SkillsCount   int
	RoutinesCount int
	MCPCount      int
	CountsSummary string
	SelectionJSON string
}

// DiscoveredAgentGroup groups unimported discovered agents by (Provider, Machine).
type DiscoveredAgentGroup struct {
	ID           string
	ProviderName string
	ProviderID   string
	Machine      string
	Count        int
	ReadyLabel   string
	Open         bool
	Icon         template.HTML
	Items        []DiscoveredAgentItem
}

// AgentImportBanner renders the post-import confirmation banner with direct Open CTA.
type AgentImportBanner struct {
	Title         string
	Sub           string
	OpenAgentHref string
	OpenAgentName string
}

// AgentSignInForm holds non-JS progressive state and options for the Direct
// Platform Sign-In flow (Flow 1B).
type AgentSignInForm struct {
	Open         bool
	Provider     string
	Endpoint     string
	AllowTailnet bool
	SecretKey    string
	Error        string
	Providers    []AgentProviderOption
	KeystoreKeys []string
	Probed       []DiscoveredAgentItem
	ProbedHost   string
	SecretSaved  bool
}

// AgentProviderOption is one selectable provider in the Connect Agent form.
type AgentProviderOption struct {
	ID      string
	Name    string
	Desc    string
	Ready   bool
	Checked bool
	Icon    template.HTML
}

// AgentConnectForm holds values and validation feedback for the guided
// zero-terminal Connect Agent form on /agents.
type AgentConnectForm struct {
	DisplayName     string
	Slug            string
	Provider        string
	IsDot           bool
	Machine         string
	Endpoint        string
	SecretKey       string
	ExternalID      string
	Model           string
	ProviderName    string
	AllowTailnet    bool
	Error           string
	Providers       []AgentProviderOption
	Machines        []string
	KeystoreKeys    []string
	CLISnippet      string
	RemoteMCPURL    string
	DotPrompt       string
	DotStdioSnippet string
}

// AgentsListView is the view model body for agents.html.
type AgentsListView struct {
	Rows            []AgentRow
	TotalCount      int
	SyncedCount     int
	AttentionCount  int
	DiscoveredTotal int
	Discovered      []DiscoveredAgentGroup
	ImportBanner    *AgentImportBanner
	OpenConnect     bool
	Connect         AgentConnectForm
	SignIn          AgentSignInForm
	ConnectHref     string
	SignInHref      string
	CancelHref      string
	CLISnippet      string
	Icon            template.HTML
}

// AgentsPage is the full-page view model for agents.html.
type AgentsPage struct {
	Page Page
	V    AgentsListView
}

// AgentFileRow is one backed-up Markdown file entry inside an agent workspace.
type AgentFileRow struct {
	RelPath   string
	Name      string
	Kind      string
	KindLabel string
	SizeLabel string
	Href      string
	Active    bool
	FlagCount int
	Risk      Risk
}

// AgentFilePreview holds the sanitized Markdown preview of one backed-up agent file.
type AgentFilePreview struct {
	RelPath      string
	Name         string
	KindLabel    string
	SizeLabel    string
	BodyHTML     template.HTML
	BodyWithheld bool
	Risk         Risk
	Href         string
	Path         string
}

// AgentDetailTab is one segmented tab on /agents/{slug}.
type AgentDetailTab struct {
	ID       string
	Label    string
	Count    int
	HasCount bool
	Href     string
	Active   bool
}

// AgentSkillEntry represents one skill listed in an agent workspace's Skills tab.
type AgentSkillEntry struct {
	Name        string
	Description string
	Portable    bool
	SourceLabel string
}

// AgentSkillPickerItem is one selectable Mixtape catalog skill rendered in the
// per-agent Mixtape skills picker on /agents/{slug}?tab=skills.
type AgentSkillPickerItem struct {
	Slug        string
	Name        string
	Description string
	Checked     bool
	Missing     bool
}

// AgentRoutineEntry represents one routine Markdown file inside an agent workspace.
type AgentRoutineEntry struct {
	RelPath      string
	Name         string
	Schedule     string
	Snippet      string
	SizeLabel    string
	Href         string
	BodyWithheld bool
	Risk         Risk
}

// AgentMemoryEntry represents one memory note inside an agent workspace's Memory tab.
type AgentMemoryEntry struct {
	RelPath      string
	Name         string
	Category     string
	Snippet      string
	SizeLabel    string
	Href         string
	BodyWithheld bool
	Risk         Risk
}

// AgentMigrationTargetOpt is one destination card option in Flow 3.
type AgentMigrationTargetOpt struct {
	ID       string
	Title    string
	Desc     string
	Selected bool
}

// AgentConflictRow is one open three-way conflict rendered on /agents/{slug}.
type AgentConflictRow struct {
	RelPath       string
	Reason        string
	BaseShort     string
	LocalShort    string
	RemoteShort   string
	LocalDeleted  bool
	RemoteDeleted bool
}

// AgentPushPreviewItemView is one planned outgoing file in the non-JS Push Preview panel.
type AgentPushPreviewItemView struct {
	RelPath   string
	KindLabel string
	SizeLabel string
	SHA256    string
	ShortSHA  string
	Risk      Risk
}

// AgentPushPreviewView holds a PlanHash-bound push preview for non-JS progressive enhancement.
type AgentPushPreviewView struct {
	PlanHash      string
	PlanShortHash string
	Transport     string
	CanExecute    bool
	Reason        string
	Items         []AgentPushPreviewItemView
	SecretBlocks  []string
	HasConflicts  bool
	Warnings      []string
}

// AgentDetailView is the view model body for agent_detail.html.
type AgentDetailView struct {
	Slug                  string
	DisplayName           string
	Provider              string
	ProviderID            string
	Mode                  string
	ModeLabel             string
	IsTwoWay              bool
	IsLocalOpenBot        bool
	IsDot                 bool
	CanTwoWay             bool
	CanPushNow            bool
	NeedsLocalAllowPush   bool
	AllowPushSnippet      string
	RemoteMCPURL          string
	DotPrompt             string
	DotStdioSnippet       string
	Paused                bool
	MigratedTo            string
	Machine               string
	Endpoint              string
	SecretKey             string
	ExternalID            string
	Model                 string
	ProviderName          string
	AllowTailnet          bool
	PollIntervalSecs      uint32
	Sync                  AgentSyncBadge
	LastSyncText          string
	ErrorText             string
	ConflictCount         int
	Conflicts             []AgentConflictRow
	PushPreview           *AgentPushPreviewView
	ActiveTab             string
	Tabs                  []AgentDetailTab
	InventoryText         string
	SublineText           string
	IdentityDocs          []AgentFilePreview
	MemoryItems           []AgentMemoryEntry
	SkillItems            []AgentSkillEntry
	SkillPicker           []AgentSkillPickerItem
	SkillsDoc             *AgentFilePreview
	RoutineItems          []AgentRoutineEntry
	MCPDoc                *AgentFilePreview
	Files                 []AgentFileRow
	Selected              *AgentFilePreview
	FileCount             int
	MemoryCount           int
	SkillCount            int
	ChannelCount          int
	RoutineCount          int
	MCPCount              int
	FlagCount             int
	CLISyncSnippet        string
	RemoveAction          string
	ModeAction            string
	SkillsAction          string
	SignInHref            string
	ConflictResolveAction string
	PushPreviewAction     string
	PushAction            string
	InstructionsHref      string
	MemoryHref            string
	MigrateHref           string
	BundleHref            string
	MigrateAction         string
	MigratePreviewHref    string
	MigrateUndoAction     string
	OpenMigrate           bool
	DefaultMigrateDest    string
	MigrationTargets      []AgentMigrationTargetOpt
	UndoSHA               string
	UndoShortSHA          string
	MigrationBanner       string
	MigrationTargetHref   string
	MigrationTargetName   string
	HasAvatar             bool
	AvatarIsBloub         bool
	AvatarHref            string
	Icon                  template.HTML
}

// AgentDetailPage is the full-page view model for agent_detail.html.
type AgentDetailPage struct {
	Page Page
	V    AgentDetailView
}

// AgentScopeView renders read-only backed-up instruction/identity files for an
// agent workspace when `?scope=agent:<slug>` is selected on /instructions.
type AgentScopeView struct {
	Slug        string
	DisplayName string
	Provider    string
	ModeLabel   string
	Sync        AgentSyncBadge
	DetailHref  string
	Icon        template.HTML
	Files       []AgentFilePreview
}

// AgentScopeMemoryNote is one read-only backed-up memory note for `?scope=agent:<slug>` on /memory.
type AgentScopeMemoryNote struct {
	RelPath   string
	Name      string
	Category  string
	SizeLabel string
	Href      string
	BodyHTML  template.HTML
	Risk      Risk
}

// AgentScopeMemoryView renders read-only backed-up memory notes for an agent
// workspace when `?scope=agent:<slug>` is selected on /memory.
type AgentScopeMemoryView struct {
	Slug        string
	DisplayName string
	Provider    string
	ModeLabel   string
	Sync        AgentSyncBadge
	DetailHref  string
	Icon        template.HTML
	Total       int
	Notes       []AgentScopeMemoryNote
}

// AgentProvidersList returns the guided Connect Agent provider options.
func AgentProvidersList(selected string) []AgentProviderOption {
	if selected == "" {
		selected = coreagents.ProviderOpenBot.ID()
	}
	return []AgentProviderOption{
		{
			ID:      coreagents.ProviderOpenBot.ID(),
			Name:    coreagents.ProviderOpenBot.DisplayName(),
			Desc:    "Self-hosted agents on your paired machines or network.",
			Ready:   true,
			Checked: selected == coreagents.ProviderOpenBot.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderOpenBot),
		},
		{
			ID:      coreagents.ProviderGrokBot.ID(),
			Name:    coreagents.ProviderGrokBot.DisplayName(),
			Desc:    "Fast team & workflow agents over HTTPS or Tailscale.",
			Ready:   true,
			Checked: selected == coreagents.ProviderGrokBot.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderGrokBot),
		},
		{
			ID:      coreagents.ProviderMuse.ID(),
			Name:    coreagents.ProviderMuse.DisplayName(),
			Desc:    "Creative & research workspaces over HTTPS or Tailscale.",
			Ready:   true,
			Checked: selected == coreagents.ProviderMuse.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderMuse),
		},
		{
			ID:      coreagents.ProviderDot.ID(),
			Name:    "Dot (OpenAI)",
			Desc:    "Cloud agent backed up via Mixtape MCP.",
			Ready:   true,
			Checked: selected == coreagents.ProviderDot.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderDot),
		},
	}
}

// AgentSignInProvidersList returns the remote-pull platforms selectable in the
// Direct Platform Sign-In flow (Dot connects via MCP OAuth, not remote polling).
func AgentSignInProvidersList(selected string) []AgentProviderOption {
	if selected == "" || selected == coreagents.ProviderDot.ID() {
		selected = coreagents.ProviderGrokBot.ID()
	}
	return []AgentProviderOption{
		{
			ID:      coreagents.ProviderOpenBot.ID(),
			Name:    coreagents.ProviderOpenBot.DisplayName(),
			Desc:    "Self-hosted agents on your paired machines or network.",
			Ready:   true,
			Checked: selected == coreagents.ProviderOpenBot.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderOpenBot),
		},
		{
			ID:      coreagents.ProviderGrokBot.ID(),
			Name:    coreagents.ProviderGrokBot.DisplayName(),
			Desc:    "Fast team & workflow agents over HTTPS or Tailscale.",
			Ready:   true,
			Checked: selected == coreagents.ProviderGrokBot.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderGrokBot),
		},
		{
			ID:      coreagents.ProviderMuse.ID(),
			Name:    coreagents.ProviderMuse.DisplayName(),
			Desc:    "Creative & research workspaces over HTTPS or Tailscale.",
			Ready:   true,
			Checked: selected == coreagents.ProviderMuse.ID(),
			Icon:    AgentProviderIcon(coreagents.ProviderMuse),
		},
	}
}

// AgentDotBackupPrompt builds a concise, ready-to-paste prompt telling OpenAI Dot
// (or a Dot routine) to back up its workspace through `backup_agent_workspace`.
func AgentDotBackupPrompt(slug, displayName string) string {
	s := strings.TrimSpace(slug)
	if s == "" {
		s = "dot-main"
	}
	nameClause := ""
	if dn := strings.TrimSpace(displayName); dn != "" {
		nameClause = fmt.Sprintf(" with display_name %q", dn)
	}
	return fmt.Sprintf(
		"Back up my Dot workspace to Mixtape by calling backup_agent_workspace with slug %q%s. Include INSTRUCTIONS.md, memory/*.md notes, routines/*.md summaries, skills.md, and mcp-servers.md. Never include API keys, tokens, passwords, or private keys.",
		s, nameClause,
	)
}

// AgentDotStdioSnippet returns the local stdio command for Dot when running
// with local computer access on a paired machine.
func AgentDotStdioSnippet() string {
	return "mxtp mcp-stdio"
}

// AgentAvatarHref returns the authenticated avatar URL with a short deterministic
// cache-busting query (?v=<8hex>) derived from AvatarFile, AvatarColor, and
// AvatarVariant, plus whether the workspace has a valid avatar configured.
func AgentAvatarHref(cfg coreagents.WorkspaceConfig) (string, bool) {
	hasFile := cfg.AvatarFile != "" && coreagents.ValidateAvatarFile(cfg.AvatarFile) == nil
	normColor, hasColor := coreagents.NormalizeAvatarColor(cfg.AvatarColor)
	if !hasFile && !hasColor {
		return "", false
	}
	variant := ""
	if cfg.AvatarVariant != "" && coreagents.ValidateAvatarVariant(cfg.AvatarVariant) == nil {
		variant = cfg.AvatarVariant
	}
	sum := sha256.Sum256([]byte("mixtape-avatar-etag-v1\x00" + cfg.AvatarFile + "\x00" + normColor + "\x00" + variant))
	tag := hex.EncodeToString(sum[:4])
	return "/agents/" + url.PathEscape(string(cfg.Slug)) + "/avatar?v=" + tag, true
}

// AgentAvatarIsBloub reports whether cfg renders as a free-standing OpenBot
// Bloub SVG avatar (no uploaded raster avatar_file, valid avatar_color, and a
// validated bloub-<shape>-<expression>-<style> variant).
func AgentAvatarIsBloub(cfg coreagents.WorkspaceConfig) bool {
	if cfg.AvatarFile != "" {
		return false
	}
	if _, ok := coreagents.NormalizeAvatarColor(cfg.AvatarColor); !ok {
		return false
	}
	_, ok := coreagents.ParseBloubAvatarVariant(cfg.AvatarVariant)
	return ok
}

// RenderAgentAvatarSVG deterministically renders an original, minimal geometric
// SVG avatar (or faithful OpenBot Bloub avatar when avatarVariant matches a
// validated bloub-<shape>-<expression>-<style> spec) using ONLY a strictly
// validated #rrggbb hex color and bounded allowlisted indices (zero raw user
// strings are ever interpolated into the SVG markup).
func RenderAgentAvatarSVG(avatarColor, avatarVariant string) ([]byte, bool) {
	normHex, ok := coreagents.NormalizeAvatarColor(avatarColor)
	if !ok {
		return nil, false
	}
	r64, errR := strconv.ParseUint(normHex[1:3], 16, 8)
	g64, errG := strconv.ParseUint(normHex[3:5], 16, 8)
	b64, errB := strconv.ParseUint(normHex[5:7], 16, 8)
	if errR != nil || errG != nil || errB != nil {
		return nil, false
	}
	r, g, b := uint8(r64), uint8(g64), uint8(b64)
	if spec, okBloub := coreagents.ParseBloubAvatarVariant(avatarVariant); okBloub {
		return renderBloubAvatarSVG(r, g, b, spec), true
	}
	bgHex := fmt.Sprintf("#%02x%02x%02x", r, g, b)
	darkHex := fmt.Sprintf("#%02x%02x%02x", scaleChannel(r, 0.76), scaleChannel(g, 0.76), scaleChannel(b, 0.76))
	lightHex := fmt.Sprintf("#%02x%02x%02x", blendChannel(r, 255, 0.18), blendChannel(g, 255, 0.18), blendChannel(b, 255, 0.18))

	fg := "#ffffff"
	if relativeLuminance(r, g, b) > 0.30 {
		fg = "#19191e"
	}

	variant := ""
	if avatarVariant != "" && coreagents.ValidateAvatarVariant(avatarVariant) == nil {
		variant = avatarVariant
	}
	sum := sha256.Sum256([]byte("mixtape-agent-avatar-v1\x00" + bgHex + "\x00" + variant))
	bgMotifIdx := sum[0] % 4
	visorIdx := sum[1] % 4
	eyesIdx := sum[2] % 4
	crestIdx := sum[3] % 4

	var out strings.Builder
	out.Grow(768)
	fmt.Fprintf(&out,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" width="64" height="64">`+
			`<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%%" stop-color="%s"/><stop offset="52%%" stop-color="%s"/><stop offset="100%%" stop-color="%s"/></linearGradient></defs>`+
			`<rect width="64" height="64" rx="14" fill="url(#g)"/>`+
			`<rect x="1.5" y="1.5" width="61" height="61" rx="12.5" fill="none" stroke="%s" stroke-opacity="0.16" stroke-width="1.5"/>`,
		lightHex, bgHex, darkHex, fg,
	)

	// Layer 1: subtle geometric background texture (bounded 0..3).
	switch bgMotifIdx {
	case 0:
		fmt.Fprintf(&out, `<circle cx="32" cy="32" r="24" fill="none" stroke="%s" stroke-opacity="0.14" stroke-width="1.5"/>`, fg)
	case 1:
		fmt.Fprintf(&out, `<path d="M10 48 L48 10 M16 54 L54 16" fill="none" stroke="%s" stroke-opacity="0.13" stroke-width="2" stroke-linecap="round"/>`, fg)
	case 2:
		fmt.Fprintf(&out, `<circle cx="14" cy="14" r="3" fill="%s" fill-opacity="0.14"/><circle cx="50" cy="50" r="3" fill="%s" fill-opacity="0.14"/><circle cx="50" cy="14" r="2" fill="%s" fill-opacity="0.12"/><circle cx="14" cy="50" r="2" fill="%s" fill-opacity="0.12"/>`, fg, fg, fg, fg)
	default:
		fmt.Fprintf(&out, `<path d="M12 20 A22 22 0 0 1 52 20 M12 44 A22 22 0 0 0 52 44" fill="none" stroke="%s" stroke-opacity="0.14" stroke-width="1.8" stroke-linecap="round"/>`, fg)
	}

	// Layer 2: top crest / beacon accent (bounded 0..3).
	switch crestIdx {
	case 0:
		fmt.Fprintf(&out, `<line x1="32" y1="13" x2="32" y2="21" stroke="%s" stroke-width="2.6" stroke-linecap="round"/><circle cx="32" cy="11.5" r="2.8" fill="%s"/>`, fg, fg)
	case 1:
		fmt.Fprintf(&out, `<circle cx="24" cy="14" r="2.2" fill="%s"/><circle cx="40" cy="14" r="2.2" fill="%s"/><line x1="24" y1="16" x2="26" y2="21" stroke="%s" stroke-width="2.2" stroke-linecap="round"/><line x1="40" y1="16" x2="38" y2="21" stroke="%s" stroke-width="2.2" stroke-linecap="round"/>`, fg, fg, fg, fg)
	case 2:
		fmt.Fprintf(&out, `<path d="M23 16 A12 12 0 0 1 41 16" fill="none" stroke="%s" stroke-width="2.4" stroke-linecap="round"/><circle cx="32" cy="11" r="2" fill="%s"/>`, fg, fg)
	default:
		fmt.Fprintf(&out, `<rect x="25" y="13" width="14" height="3.2" rx="1.6" fill="%s"/>`, fg)
	}

	// Layer 3: geometric visor / head frame (bounded 0..3).
	switch visorIdx {
	case 0:
		fmt.Fprintf(&out, `<rect x="14" y="21" width="36" height="26" rx="10" fill="none" stroke="%s" stroke-width="2.8"/>`, fg)
	case 1:
		fmt.Fprintf(&out, `<path d="M20 21 H44 L50 28 V40 L44 47 H20 L14 40 V28 Z" fill="none" stroke="%s" stroke-width="2.8" stroke-linejoin="round"/>`, fg)
	case 2:
		fmt.Fprintf(&out, `<rect x="13" y="22" width="38" height="24" rx="12" fill="none" stroke="%s" stroke-width="2.8"/>`, fg)
	default:
		fmt.Fprintf(&out, `<rect x="15" y="21" width="34" height="26" rx="7" fill="none" stroke="%s" stroke-width="2.8"/>`, fg)
	}

	// Layer 4: eyes / optical sensors (bounded 0..3).
	switch eyesIdx {
	case 0:
		fmt.Fprintf(&out, `<circle cx="25" cy="33" r="3.4" fill="%s"/><circle cx="39" cy="33" r="3.4" fill="%s"/><line x1="27" y1="41" x2="37" y2="41" stroke="%s" stroke-width="2.4" stroke-linecap="round"/>`, fg, fg, fg)
	case 1:
		fmt.Fprintf(&out, `<rect x="22" y="29" width="5.5" height="8" rx="2.75" fill="%s"/><rect x="36.5" y="29" width="5.5" height="8" rx="2.75" fill="%s"/><path d="M27.5 41.5 Q32 44.5 36.5 41.5" fill="none" stroke="%s" stroke-width="2.2" stroke-linecap="round"/>`, fg, fg, fg)
	case 2:
		fmt.Fprintf(&out, `<path d="M21.5 34 Q25 29.5 28.5 34" fill="none" stroke="%s" stroke-width="2.8" stroke-linecap="round"/><path d="M35.5 34 Q39 29.5 42.5 34" fill="none" stroke="%s" stroke-width="2.8" stroke-linecap="round"/><circle cx="32" cy="40.5" r="2.2" fill="%s"/>`, fg, fg, fg)
	default:
		fmt.Fprintf(&out, `<rect x="21" y="30.5" width="7" height="4.5" rx="2.25" fill="%s"/><rect x="36" y="30.5" width="7" height="4.5" rx="2.25" fill="%s"/><line x1="25" y1="41" x2="39" y2="41" stroke="%s" stroke-width="2.4" stroke-linecap="round"/>`, fg, fg, fg)
	}

	out.WriteString(`</svg>`)
	return []byte(out.String()), true
}

func scaleChannel(c uint8, factor float64) uint8 {
	v := math.Round(float64(c) * factor)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func blendChannel(c, target uint8, t float64) uint8 {
	v := math.Round(float64(c)*(1-t) + float64(target)*t)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func relativeLuminance(r, g, b uint8) float64 {
	linear := func(c uint8) float64 {
		s := float64(c) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
}

// DiscoveredAgentKey returns a stable, URL/form-safe lookup key for one
// discovered agent without exposing internal paths or credentials.
func DiscoveredAgentKey(d coreagents.DiscoveredAgent) string {
	id := strings.TrimSpace(d.ExternalID)
	if id == "" {
		id = string(d.SuggestedSlug)
	}
	return d.Provider.ID() + "|" + strings.ToLower(strings.TrimSpace(d.Machine)) + "|" + id
}

// FormatAgentInventoryCounts formats plain-English inventory counts for cards
// and sublines (e.g., "Instructions · 14 notes · 6 skills · 4 routines").
func FormatAgentInventoryCounts(hasInstructions bool, notes, skills, routines, mcp int) string {
	parts := make([]string, 0, 5)
	if hasInstructions {
		parts = append(parts, "Instructions")
	}
	if notes > 0 || !hasInstructions {
		parts = append(parts, Plural(notes, "note", "notes"))
	}
	if skills > 0 {
		parts = append(parts, Plural(skills, "skill", "skills"))
	}
	if routines > 0 {
		parts = append(parts, Plural(routines, "routine", "routines"))
	}
	if mcp > 0 {
		parts = append(parts, Plural(mcp, "MCP server", "MCP servers"))
	}
	if len(parts) == 0 {
		return "Workspace ready"
	}
	return strings.Join(parts, " · ")
}

// GroupDiscoveredAgents groups unimported discovered agents by (Provider, Machine)
// for Flow 1A Discovery Cards on /agents.
func GroupDiscoveredAgents(discovered []coreagents.DiscoveredAgent, expandAll bool) []DiscoveredAgentGroup {
	if len(discovered) == 0 {
		return nil
	}
	type grpKey struct {
		provider coreagents.ProviderKind
		machine  string
	}
	idxByKey := make(map[grpKey]int)
	groups := make([]DiscoveredAgentGroup, 0)
	for _, d := range discovered {
		mach := strings.TrimSpace(d.Machine)
		if mach == "" {
			mach = "paired machine"
		}
		k := grpKey{provider: d.Provider, machine: strings.ToLower(mach)}
		item := DiscoveredAgentItem{
			Key:           DiscoveredAgentKey(d),
			DisplayName:   d.DisplayName,
			Provider:      d.Provider.DisplayName(),
			ProviderID:    d.Provider.ID(),
			Role:          d.Role,
			Machine:       mach,
			ExternalID:    d.ExternalID,
			SuggestedSlug: string(d.SuggestedSlug),
			Endpoint:      d.Endpoint,
			NotesCount:    d.NotesCount,
			SkillsCount:   d.SkillsCount,
			RoutinesCount: d.RoutinesCount,
			MCPCount:      d.MCPCount,
			CountsSummary: FormatAgentInventoryCounts(true, d.NotesCount, d.SkillsCount, d.RoutinesCount, d.MCPCount),
		}
		if gi, ok := idxByKey[k]; ok {
			groups[gi].Items = append(groups[gi].Items, item)
			continue
		}
		idxByKey[k] = len(groups)
		groups = append(groups, DiscoveredAgentGroup{
			ID:           fmt.Sprintf("discover-%s-%d", d.Provider.ID(), len(groups)+1),
			ProviderName: d.Provider.DisplayName(),
			ProviderID:   d.Provider.ID(),
			Machine:      mach,
			Open:         expandAll,
			Icon:         AgentProviderIcon(d.Provider),
			Items:        []DiscoveredAgentItem{item},
		})
	}
	for i := range groups {
		groups[i].Count = len(groups[i].Items)
		groups[i].ReadyLabel = Plural(groups[i].Count, "agent ready", "agents ready")
	}
	return groups
}

// WorkspaceInventoryCounts computes plain-English counts for a WorkspaceView.
func WorkspaceInventoryCounts(ws *coreagents.WorkspaceView) (hasInstr bool, notes, skills, routines, mcp int) {
	if ws == nil {
		return false, 0, 0, 0, 0
	}
	hasInstr = len(WorkspaceInstructionFiles(ws)) > 0
	notes = len(WorkspaceMemoryFiles(ws))
	skills = len(ws.Config.Skills)
	if skills == 0 && ws.SkillsDoc != nil {
		raw := string(ws.SkillsDoc.Body.Raw())
		skills = countMarkdownListItems(raw)
		if skills == 0 && strings.TrimSpace(raw) != "" {
			skills = 1
		}
	}
	routines = len(ws.Routines)
	if ws.MCPServers != nil {
		raw := string(ws.MCPServers.Body.Raw())
		mcp = countMarkdownListItems(raw)
		if mcp == 0 && strings.TrimSpace(raw) != "" {
			mcp = 1
		}
	}
	return hasInstr, notes, skills, routines, mcp
}

// countMarkdownListItems counts structured inventory items inside a Markdown
// document: pipe-delimited Markdown table data rows (skipping the header row
// and `| --- |` separator row), bullet list items (`- `, `* `), and section
// headings (`## `, `### `) when no table or bullet items are present. Fenced
// code blocks are skipped.
func countMarkdownListItems(md string) int {
	lines := strings.Split(md, "\n")
	tableRows := 0
	listItems := 0
	headingItems := 0
	inFence := false

	for i := 0; i < len(lines); {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			i++
			continue
		}
		if inFence {
			i++
			continue
		}
		if i+1 < len(lines) && isMarkdownTableRow(t) && isMarkdownTableSeparator(strings.TrimSpace(lines[i+1])) {
			i += 2
			for i < len(lines) {
				row := strings.TrimSpace(lines[i])
				if row == "" || strings.HasPrefix(row, "```") || strings.HasPrefix(row, "~~~") {
					break
				}
				if isMarkdownTableSeparator(row) {
					i++
					continue
				}
				if !isMarkdownTableRow(row) {
					break
				}
				tableRows++
				i++
			}
			continue
		}
		if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
			listItems++
		} else if strings.HasPrefix(t, "## ") || strings.HasPrefix(t, "### ") {
			headingItems++
		}
		i++
	}
	if tableRows > 0 || listItems > 0 {
		return tableRows + listItems
	}
	return headingItems
}

func isMarkdownTableRow(trimmed string) bool {
	if trimmed == "" || !strings.Contains(trimmed, "|") || strings.HasPrefix(trimmed, ">") {
		return false
	}
	return true
}

func isMarkdownTableSeparator(trimmed string) bool {
	if !strings.Contains(trimmed, "|") || !strings.Contains(trimmed, "-") {
		return false
	}
	inner := strings.TrimPrefix(trimmed, "|")
	inner = strings.TrimSuffix(inner, "|")
	if inner == "" {
		return false
	}
	cells := strings.Split(inner, "|")
	for _, cell := range cells {
		c := strings.TrimSpace(cell)
		if c == "" {
			return false
		}
		c = strings.TrimPrefix(c, ":")
		c = strings.TrimSuffix(c, ":")
		if c == "" {
			return false
		}
		for idx := range len(c) {
			if c[idx] != '-' {
				return false
			}
		}
	}
	return true
}

// NormalizeAgentTab normalizes a `?tab=` query parameter for `/agents/{slug}`.
// When rawTab is empty and fileParam is non-empty, it selects "files" to
// preserve Phase 1 raw-file links.
func NormalizeAgentTab(rawTab, fileParam string) string {
	switch strings.ToLower(strings.TrimSpace(rawTab)) {
	case "identity":
		return "identity"
	case "memory":
		return "memory"
	case "skills":
		return "skills"
	case "routines":
		return "routines"
	case "mcp":
		return "mcp"
	case "files":
		return "files"
	default:
		if strings.TrimSpace(fileParam) != "" {
			return "files"
		}
		return "identity"
	}
}

// AgentTabHref builds `/agents/<slug>?tab=<tab>` cleanly.
func AgentTabHref(slug, tab string) string {
	return "/agents/" + url.PathEscape(slug) + "?tab=" + url.QueryEscape(tab)
}

// AgentDetailTabs builds the 6 segmented tabs for `/agents/{slug}`.
func AgentDetailTabs(slug, activeTab string, notes, skills, routines, mcp, files int) []AgentDetailTab {
	return []AgentDetailTab{
		{ID: "identity", Label: "Identity", Href: AgentTabHref(slug, "identity"), Active: activeTab == "identity"},
		{ID: "memory", Label: "Memory", Count: notes, HasCount: true, Href: AgentTabHref(slug, "memory"), Active: activeTab == "memory"},
		{ID: "skills", Label: "Skills", Count: skills, HasCount: true, Href: AgentTabHref(slug, "skills"), Active: activeTab == "skills"},
		{ID: "routines", Label: "Routines", Count: routines, HasCount: true, Href: AgentTabHref(slug, "routines"), Active: activeTab == "routines"},
		{ID: "mcp", Label: "MCP", Count: mcp, HasCount: true, Href: AgentTabHref(slug, "mcp"), Active: activeTab == "mcp"},
		{ID: "files", Label: "Files", Count: files, HasCount: true, Href: AgentTabHref(slug, "files"), Active: activeTab == "files"},
	}
}

// AgentMigrationTargets returns the destination cards for Flow 3, with a
// sensible default destination based on the source provider.
func AgentMigrationTargets(srcProvider coreagents.ProviderKind) (opts []AgentMigrationTargetOpt, defaultDest string) {
	defaultDest = coreagents.TargetGrokBot.ID()
	if srcProvider == coreagents.ProviderGrokBot {
		defaultDest = coreagents.TargetMuse.ID()
	}
	opts = []AgentMigrationTargetOpt{
		{
			ID:       coreagents.TargetGrokBot.ID(),
			Title:    "GrokBot",
			Desc:     "Copy into a GrokBot workspace",
			Selected: defaultDest == coreagents.TargetGrokBot.ID(),
		},
		{
			ID:       coreagents.TargetMuse.ID(),
			Title:    "Muse",
			Desc:     "Copy into a Muse workspace",
			Selected: defaultDest == coreagents.TargetMuse.ID(),
		},
		{
			ID:       coreagents.TargetOpenBot.ID(),
			Title:    "Another OpenBot",
			Desc:     "Clone into a new OpenBot workspace",
			Selected: defaultDest == coreagents.TargetOpenBot.ID(),
		},
		{
			ID:       coreagents.TargetDot.ID(),
			Title:    "Dot (OpenAI)",
			Desc:     "Prepare workspace for Dot over MCP",
			Selected: defaultDest == coreagents.TargetDot.ID(),
		},
		{
			ID:       coreagents.TargetMixtapeGlobal.ID(),
			Title:    "Mixtape Global",
			Desc:     "Share with Claude, Codex & Antigravity",
			Selected: defaultDest == coreagents.TargetMixtapeGlobal.ID(),
		},
	}
	return opts, defaultDest
}

// MarkdownPreviewSnippet extracts a calm single-line plain-text summary from
// Markdown content (caller must check secret.FirstLine before calling).
func MarkdownPreviewSnippet(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 140
	}
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "```") {
			continue
		}
		t = strings.TrimLeft(t, "-*> ")
		t = strings.Join(strings.Fields(t), " ")
		if t == "" {
			continue
		}
		if utf8.RuneCountInString(t) > maxRunes {
			var b strings.Builder
			n := 0
			for _, r := range t {
				if n >= maxRunes-1 {
					break
				}
				b.WriteRune(r)
				n++
			}
			b.WriteRune('…')
			return b.String()
		}
		return t
	}
	return ""
}

// BuildAgentTabContent projects Identity, Memory, Skills, Routines, and MCP tab
// view slices for a WorkspaceView, applying defense-in-depth secret.FirstLine
// withholding on every file body read via readFile (or snapshot fallback when nil).
func BuildAgentTabContent(
	ws *coreagents.WorkspaceView,
	readFile func(relPath string) (string, error),
	homeDir string,
	base string,
) (
	identityDocs []AgentFilePreview,
	memoryItems []AgentMemoryEntry,
	skillItems []AgentSkillEntry,
	skillsDoc *AgentFilePreview,
	routineItems []AgentRoutineEntry,
	mcpDoc *AgentFilePreview,
) {
	if ws == nil {
		return
	}
	slug := ws.Config.Slug
	readBody := func(f coreagents.WorkspaceFile) (string, bool) {
		raw := string(f.Body.Raw())
		if readFile != nil {
			diskRaw, err := readFile(f.RelPath)
			if err != nil {
				return "", false
			}
			raw = diskRaw
		}
		return raw, true
	}

	buildPreview := func(f coreagents.WorkspaceFile) AgentFilePreview {
		raw, ok := readBody(f)
		href := AgentFileHref(string(slug), f.RelPath)
		if !ok {
			return AgentFilePreview{
				RelPath:      f.RelPath,
				Name:         f.Name,
				KindLabel:    AgentFileKindLabel(f),
				BodyWithheld: true,
				Risk:         RiskOf(f.Flags),
				Href:         href,
				Path:         ShortenHome(homeDir, f.Path),
			}
		}
		withheld := false
		sizeLabel := ""
		var bodyHTML template.HTML
		if _, hasSec := secret.FirstLine(raw); hasSec {
			withheld = true
		} else {
			sizeLabel = HumanDecimalBytes(uint64(len(raw)))
			bodyHTML = RenderMarkdownWithBase(raw, nil, base)
		}
		return AgentFilePreview{
			RelPath:      f.RelPath,
			Name:         f.Name,
			KindLabel:    AgentFileKindLabel(f),
			SizeLabel:    sizeLabel,
			BodyHTML:     bodyHTML,
			BodyWithheld: withheld,
			Risk:         RiskOf(f.Flags),
			Href:         href,
			Path:         ShortenHome(homeDir, f.Path),
		}
	}

	for _, f := range WorkspaceInstructionFiles(ws) {
		identityDocs = append(identityDocs, buildPreview(f))
	}

	for _, f := range WorkspaceMemoryFiles(ws) {
		raw, ok := readBody(f)
		withheld := !ok
		snippet := ""
		sizeLabel := ""
		if ok {
			if _, hasSec := secret.FirstLine(raw); hasSec {
				withheld = true
			} else {
				sizeLabel = HumanDecimalBytes(uint64(len(raw)))
				snippet = MarkdownPreviewSnippet(raw, 150)
			}
		}
		catLabel := "Memory"
		if strings.HasPrefix(f.RelPath, "channels/") {
			catLabel = "Channel"
		} else if strings.EqualFold(f.RelPath, "MEMORY.md") {
			catLabel = "Index"
		}
		memoryItems = append(memoryItems, AgentMemoryEntry{
			RelPath:      f.RelPath,
			Name:         f.Name,
			Category:     catLabel,
			Snippet:      snippet,
			SizeLabel:    sizeLabel,
			Href:         AgentFileHref(string(slug), f.RelPath),
			BodyWithheld: withheld,
			Risk:         RiskOf(f.Flags),
		})
	}

	for _, sk := range ws.Config.Skills {
		skillItems = append(skillItems, AgentSkillEntry{
			Name:        string(sk),
			Description: "Linked Mixtape skill in workspace configuration",
			Portable:    true,
			SourceLabel: "Portable",
		})
	}
	if ws.SkillsDoc != nil {
		p := buildPreview(*ws.SkillsDoc)
		skillsDoc = &p
	}

	for _, f := range ws.Routines {
		raw, ok := readBody(f)
		withheld := !ok
		snippet := ""
		sizeLabel := ""
		schedule := "Scheduled routine"
		if ok {
			if _, hasSec := secret.FirstLine(raw); hasSec {
				withheld = true
			} else {
				sizeLabel = HumanDecimalBytes(uint64(len(raw)))
				snippet = MarkdownPreviewSnippet(raw, 160)
				if s := extractRoutineScheduleHint(raw); s != "" {
					schedule = s
				}
			}
		}
		routineItems = append(routineItems, AgentRoutineEntry{
			RelPath:      f.RelPath,
			Name:         strings.TrimSuffix(f.Name, ".md"),
			Schedule:     schedule,
			Snippet:      snippet,
			SizeLabel:    sizeLabel,
			Href:         AgentFileHref(string(slug), f.RelPath),
			BodyWithheld: withheld,
			Risk:         RiskOf(f.Flags),
		})
	}

	if ws.MCPServers != nil {
		p := buildPreview(*ws.MCPServers)
		mcpDoc = &p
	}

	return identityDocs, memoryItems, skillItems, skillsDoc, routineItems, mcpDoc
}

func extractRoutineScheduleHint(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		low := strings.ToLower(t)
		for _, prefix := range []string{"schedule:", "cron:", "- schedule:", "**schedule:**"} {
			if strings.HasPrefix(low, prefix) {
				val := strings.TrimSpace(t[len(prefix):])
				val = strings.Trim(val, "`* ")
				if val != "" && len(val) <= 80 {
					return val
				}
			}
		}
	}
	return ""
}

// SanitizeAgentError scrubs secrets, control characters, URL userinfo, and
// local filesystem paths from untrusted sync error text before rendering in HTML.
func SanitizeAgentError(raw string) string {
	var norm strings.Builder
	norm.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			norm.WriteByte(' ')
			continue
		}
		norm.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(norm.String()), " ")
	if collapsed == "" {
		return ""
	}
	cleaned := secret.MaskSecrets(redactPEMBlocks(collapsed))
	fields := strings.Fields(cleaned)
	out := make([]string, 0, len(fields))
	afterAuthScheme := false
	for _, tok := range fields {
		trimmed := strings.Trim(tok, `"'()[]{}.,;:`)
		lowTrim := strings.ToLower(trimmed)
		if afterAuthScheme && trimmed != "" {
			out = append(out, secret.Hidden)
			afterAuthScheme = false
			continue
		}
		if redacted, stripped, hadUserinfo := redactURLUserinfo(tok); hadUserinfo {
			if secret.LooksLikeSecret(strings.Trim(stripped, `"'()[]{}.,;:`)) {
				out = append(out, secret.Hidden)
			} else {
				out = append(out, redacted)
			}
			afterAuthScheme = false
			continue
		}
		if trimmed != "" && secret.LooksLikeSecret(trimmed) {
			out = append(out, secret.Hidden)
			afterAuthScheme = false
			continue
		}
		if looksLikeFilesystemPath(trimmed) {
			out = append(out, "[path]")
			afterAuthScheme = false
			continue
		}
		if replaced, ok := redactEmbeddedPath(tok); ok {
			out = append(out, replaced)
			afterAuthScheme = false
			continue
		}
		out = append(out, tok)
		afterAuthScheme = lowTrim == "bearer" ||
			lowTrim == "basic" ||
			lowTrim == "token" ||
			strings.HasSuffix(lowTrim, ":bearer") ||
			strings.HasSuffix(lowTrim, ":basic") ||
			strings.HasSuffix(lowTrim, ":token")
	}
	res := strings.Join(out, " ")
	const maxRunes = 200
	if utf8.RuneCountInString(res) > maxRunes {
		var trunc strings.Builder
		n := 0
		for _, r := range res {
			if n >= maxRunes-1 {
				break
			}
			trunc.WriteRune(r)
			n++
		}
		trunc.WriteRune('…')
		return trunc.String()
	}
	return res
}

func redactPEMBlocks(s string) string {
	for {
		start := strings.Index(s, "-----BEGIN")
		if start < 0 {
			return s
		}
		rest := s[start:]
		if !strings.Contains(rest, "PRIVATE KEY") {
			return s
		}
		if endIdx := strings.Index(rest, "-----END"); endIdx >= 0 {
			afterEnd := rest[endIdx+len("-----END"):]
			if closeDashes := strings.Index(afterEnd, "-----"); closeDashes >= 0 {
				stop := start + endIdx + len("-----END") + closeDashes + len("-----")
				s = s[:start] + secret.Hidden + s[stop:]
				continue
			}
		}
		return s[:start] + secret.Hidden
	}
}

func redactURLUserinfo(tok string) (redacted, stripped string, ok bool) {
	idx := strings.Index(tok, "://")
	if idx < 0 {
		return tok, tok, false
	}
	afterScheme := tok[idx+3:]
	authEnd := strings.IndexAny(afterScheme, "/?#")
	if authEnd < 0 {
		authEnd = len(afterScheme)
	}
	at := strings.LastIndexByte(afterScheme[:authEnd], '@')
	if at <= 0 {
		return tok, tok, false
	}
	return tok[:idx+3] + secret.Hidden + afterScheme[at:], tok[:idx+3] + afterScheme[at+1:], true
}

func redactEmbeddedPath(tok string) (string, bool) {
	if idx := strings.IndexByte(tok, '('); idx >= 0 {
		if inner, ok := redactPathSuffix(tok[idx+1:]); ok {
			return tok[:idx+1] + inner, true
		}
	}
	if idx := strings.IndexByte(tok, '='); idx >= 0 {
		if inner, ok := redactPathSuffix(tok[idx+1:]); ok {
			return tok[:idx+1] + inner, true
		}
	}
	if len(tok) >= len("file://") {
		if idx := strings.Index(strings.ToLower(tok), "file://"); idx >= 0 {
			prefix := tok[:idx+len("file://")]
			rest := tok[idx+len("file://"):]
			trimmedRest := strings.TrimRight(rest, `"'()[]{}.,;:`)
			if trimmedRest != "" {
				suffix := rest[len(trimmedRest):]
				return prefix + "[path]" + suffix, true
			}
		}
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] != ':' {
			continue
		}
		if strings.HasPrefix(tok[i:], "://") {
			i += 2
			continue
		}
		if inner, ok := redactPathSuffix(tok[i+1:]); ok {
			return tok[:i+1] + inner, true
		}
	}
	return tok, false
}

func redactPathSuffix(rest string) (string, bool) {
	if rest == "" {
		return rest, false
	}
	leadQuote := ""
	body := rest
	if body[0] == '"' || body[0] == '\'' {
		leadQuote = body[:1]
		body = body[1:]
	}
	trimmed := strings.TrimRight(body, `"'()[]{}.,;:`)
	suffix := body[len(trimmed):]
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		return leadQuote + "file://[path]" + suffix, true
	}
	if looksLikeFilesystemPath(trimmed) {
		return leadQuote + "[path]" + suffix, true
	}
	return rest, false
}

func looksLikeFilesystemPath(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.HasPrefix(tok, "~/") || strings.HasPrefix(tok, `~\`) {
		return true
	}
	if strings.HasPrefix(tok, "/") && strings.Count(tok, "/") >= 2 {
		return true
	}
	for _, prefix := range []string{"/home/", "/Users/", "/tmp/", "/var/", "/etc/", "/run/", "/opt/", "/srv/", "/root/", "/private/"} {
		if strings.HasPrefix(tok, prefix) {
			return true
		}
	}
	if len(tok) >= 3 && ((tok[0] >= 'A' && tok[0] <= 'Z') || (tok[0] >= 'a' && tok[0] <= 'z')) && tok[1] == ':' && (tok[2] == '\\' || tok[2] == '/') {
		return true
	}
	return false
}

// WorkspaceAllFiles returns every indexed Markdown file in ws in deterministic
// priority order: INSTRUCTIONS.md, well-known identity/top-level docs
// (SOUL.md, IDENTITY.md, USER.md, AGENTS.md, TOOLS.md, MEMORY.md, mcp*.md, skills.md),
// then memory/*, channels/*, routines/*, and any other extra files.
func WorkspaceAllFiles(ws *coreagents.WorkspaceView) []coreagents.WorkspaceFile {
	if ws == nil {
		return nil
	}
	var files []coreagents.WorkspaceFile
	if ws.Instructions != nil {
		files = append(files, *ws.Instructions)
	}
	files = append(files, ws.ExtraFiles...)
	if ws.SkillsDoc != nil {
		files = append(files, *ws.SkillsDoc)
	}
	if ws.MCPServers != nil {
		files = append(files, *ws.MCPServers)
	}
	files = append(files, ws.Memory...)
	files = append(files, ws.Channels...)
	files = append(files, ws.Routines...)

	slices.SortFunc(files, func(a, b coreagents.WorkspaceFile) int {
		pa, pb := workspaceFileOrder(a), workspaceFileOrder(b)
		if pa != pb {
			return cmp.Compare(pa, pb)
		}
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return files
}

func workspaceFileOrder(f coreagents.WorkspaceFile) int {
	switch strings.ToUpper(f.RelPath) {
	case "INSTRUCTIONS.MD":
		return 10
	case "SOUL.MD":
		return 11
	case "IDENTITY.MD":
		return 12
	case "USER.MD":
		return 13
	case "AGENTS.MD":
		return 14
	case "TOOLS.MD":
		return 15
	case "MEMORY.MD":
		return 20
	case "SKILLS.MD":
		return 40
	case "MCP.MD", "MCP-SERVERS.MD":
		return 45
	}
	switch f.Kind {
	case coreagents.FileKindInstruction:
		return 16
	case coreagents.FileKindMemory:
		return 25
	case coreagents.FileKindChannel:
		return 30
	case coreagents.FileKindRoutine:
		return 35
	case coreagents.FileKindSkills:
		return 40
	case coreagents.FileKindMCP:
		return 45
	case coreagents.FileKindMeta:
		return 50
	default:
		return 50
	}
}

// WorkspaceInstructionFiles returns the backed-up instruction and identity
// Markdown files for `?scope=agent:<slug>` on /instructions.
func WorkspaceInstructionFiles(ws *coreagents.WorkspaceView) []coreagents.WorkspaceFile {
	if ws == nil {
		return nil
	}
	all := WorkspaceAllFiles(ws)
	out := make([]coreagents.WorkspaceFile, 0, len(all))
	for _, f := range all {
		if IsAgentInstructionFile(f) {
			out = append(out, f)
		}
	}
	return out
}

// IsAgentInstructionFile reports whether f belongs in the Instructions view
// for an agent workspace (`INSTRUCTIONS.md`, `SOUL.md`, `IDENTITY.md`,
// `USER.md`, `AGENTS.md`, `TOOLS.md`, or other top-level non-memory/non-mcp/non-skills docs).
func IsAgentInstructionFile(f coreagents.WorkspaceFile) bool {
	if f.Kind == coreagents.FileKindInstruction {
		return true
	}
	if f.Kind == coreagents.FileKindMemory || f.Kind == coreagents.FileKindChannel || f.Kind == coreagents.FileKindRoutine || f.Kind == coreagents.FileKindMCP || f.Kind == coreagents.FileKindSkills {
		return false
	}
	switch strings.ToUpper(f.RelPath) {
	case "MEMORY.MD", "MCP.MD", "MCP-SERVERS.MD", "SKILLS.MD":
		return false
	default:
		return !strings.Contains(f.RelPath, "/")
	}
}

// WorkspaceMemoryFiles returns the backed-up memory Markdown files for
// `?scope=agent:<slug>` on /memory (`MEMORY.md`, `memory/**/*.md`, and
// channel memory files under `channels/`).
func WorkspaceMemoryFiles(ws *coreagents.WorkspaceView) []coreagents.WorkspaceFile {
	if ws == nil {
		return nil
	}
	all := WorkspaceAllFiles(ws)
	out := make([]coreagents.WorkspaceFile, 0, len(all))
	for _, f := range all {
		if IsAgentMemoryFile(f) {
			out = append(out, f)
		}
	}
	return out
}

// IsAgentMemoryFile reports whether f is a memory note inside an agent workspace.
func IsAgentMemoryFile(f coreagents.WorkspaceFile) bool {
	if f.Kind == coreagents.FileKindMemory {
		return true
	}
	if strings.EqualFold(f.RelPath, "MEMORY.md") {
		return true
	}
	if f.Kind == coreagents.FileKindChannel && strings.HasSuffix(strings.ToLower(f.RelPath), "/memory.md") {
		return true
	}
	return false
}

// AgentFileKindLabel returns a calm human-readable label for a workspace file kind.
func AgentFileKindLabel(f coreagents.WorkspaceFile) string {
	switch strings.ToUpper(f.RelPath) {
	case "SOUL.MD", "IDENTITY.MD", "USER.MD", "AGENTS.MD", "TOOLS.MD":
		return "Identity"
	case "MEMORY.MD":
		return "Memory"
	case "MCP.MD", "MCP-SERVERS.MD":
		return "MCP"
	}
	switch f.Kind {
	case coreagents.FileKindInstruction:
		return "Instructions"
	case coreagents.FileKindMemory:
		return "Memory"
	case coreagents.FileKindChannel:
		return "Channel"
	case coreagents.FileKindRoutine:
		return "Routine"
	case coreagents.FileKindMCP:
		return "MCP"
	case coreagents.FileKindSkills:
		return "Skills"
	case coreagents.FileKindMeta:
		return "Workspace"
	default:
		return "Workspace"
	}
}

// AgentFileHref builds the /agents/<slug>?file=<relpath> URL for a workspace file.
func AgentFileHref(slug, relPath string) string {
	return "/agents/" + url.PathEscape(slug) + "?file=" + url.QueryEscape(relPath)
}

// AgentRouteSummary builds a concise, secret-free route summary for an agent row.
func AgentRouteSummary(cfg coreagents.WorkspaceConfig) string {
	if cfg.Provider == coreagents.ProviderDot {
		return "MCP push"
	}
	switch {
	case cfg.Machine != "" && cfg.Endpoint != "":
		return cfg.Machine + " · " + cfg.Endpoint
	case cfg.Endpoint != "":
		return cfg.Endpoint
	case cfg.Machine != "":
		return "Paired machine · " + cfg.Machine
	default:
		return "Local collector backup"
	}
}

// AgentSyncBadgeOf computes the live Sync badge from an optional SyncState and
// the workspace's backed-up file count.
func AgentSyncBadgeOf(st *coreagents.SyncState, fileCount int, relTimeFn func(uint64) string) (AgentSyncBadge, string, string) {
	if st != nil && strings.TrimSpace(st.LastError) != "" {
		errTxt := SanitizeAgentError(st.LastError)
		lastTxt := "Never synced"
		if st.LastSyncAt > 0 && relTimeFn != nil {
			lastTxt = relTimeFn(uint64(st.LastSyncAt)) // #nosec G115 -- checked > 0
		}
		return AgentSyncBadge{
			State:  "error",
			LED:    "conflict",
			Label:  "Error",
			Detail: errTxt,
		}, lastTxt, errTxt
	}
	if st != nil && len(st.Conflicts) > 0 {
		lastTxt := "just now"
		if st.LastSyncAt > 0 && relTimeFn != nil {
			lastTxt = relTimeFn(uint64(st.LastSyncAt)) // #nosec G115 -- checked > 0
		}
		return AgentSyncBadge{
			State:  "conflict",
			LED:    "conflict",
			Label:  "Conflict",
			Detail: Plural(len(st.Conflicts), "conflict", "conflicts"),
		}, lastTxt, ""
	}
	if st != nil && st.LastSyncAt > 0 {
		lastTxt := FormatDay(uint64(st.LastSyncAt)) // #nosec G115 -- checked > 0
		if relTimeFn != nil {
			lastTxt = relTimeFn(uint64(st.LastSyncAt)) // #nosec G115 -- checked > 0
		}
		return AgentSyncBadge{
			State:  "synced",
			LED:    "live",
			Label:  "Synced",
			Detail: lastTxt,
		}, lastTxt, ""
	}
	if fileCount > 0 {
		return AgentSyncBadge{
			State:  "synced",
			LED:    "live",
			Label:  "Synced",
			Detail: "Backed up in git",
		}, "Backed up in git", ""
	}
	return AgentSyncBadge{
		State:  "pending",
		LED:    "locked",
		Label:  "Pending",
		Detail: "Waiting for first sync",
	}, "Not synced yet", ""
}

// AgentModeLabel returns the calm status pill text for mode.
func AgentModeLabel(mode coreagents.SyncMode) string {
	if mode == coreagents.SyncModeTwoWay {
		return "Two-way sync"
	}
	return "Backup (read-only)"
}

// BuildAgentSkillPicker builds the sorted, deduplicated list of global Mixtape
// catalog skills (Private taking precedence over Public, matching paired-machine
// native skill resolution) with pre-checked state for slugs in assigned. Any
// already-assigned slug missing from the global catalog is kept checked so
// saving never silently drops an existing workspace entry.
func BuildAgentSkillPicker(catalogSkills []catalog.Skill, assigned []kernel.Slug) []AgentSkillPickerItem {
	bySlug := make(map[kernel.Slug]catalog.Skill)
	for _, sk := range catalogSkills {
		if sk.Home.Kind == catalog.SkillHomeProject {
			continue
		}
		existing, ok := bySlug[sk.Name]
		if !ok || (existing.Home.Kind == catalog.SkillHomePublic && sk.Home.Kind == catalog.SkillHomePrivate) {
			bySlug[sk.Name] = sk
		}
	}
	checked := make(map[kernel.Slug]bool, len(assigned))
	for _, slug := range assigned {
		checked[slug] = true
	}

	items := make([]AgentSkillPickerItem, 0, len(bySlug)+len(assigned))
	for slug, sk := range bySlug {
		items = append(items, AgentSkillPickerItem{
			Slug:        string(slug),
			Name:        string(slug),
			Description: strings.TrimSpace(sk.Description),
			Checked:     checked[slug],
		})
	}
	seenMissing := make(map[kernel.Slug]bool)
	for _, slug := range assigned {
		if _, exists := bySlug[slug]; exists || seenMissing[slug] {
			continue
		}
		seenMissing[slug] = true
		items = append(items, AgentSkillPickerItem{
			Slug:        string(slug),
			Name:        string(slug),
			Description: "Configured in workspace.toml (not currently in global Mixtape skills)",
			Checked:     true,
			Missing:     true,
		})
	}
	slices.SortFunc(items, func(a, b AgentSkillPickerItem) int {
		return cmp.Compare(a.Slug, b.Slug)
	})
	return items
}

// EnrichAgentSkillItems fills in concise catalog descriptions for linked
// Mixtape skills rendered read-only (offline LocalMode or signed out).
func EnrichAgentSkillItems(items []AgentSkillEntry, catalogSkills []catalog.Skill) []AgentSkillEntry {
	if len(items) == 0 || len(catalogSkills) == 0 {
		return items
	}
	descBySlug := make(map[string]string, len(catalogSkills))
	homeBySlug := make(map[string]catalog.SkillHomeKind, len(catalogSkills))
	for _, sk := range catalogSkills {
		if sk.Home.Kind == catalog.SkillHomeProject {
			continue
		}
		slug := string(sk.Name)
		prevHome, ok := homeBySlug[slug]
		if !ok || (prevHome == catalog.SkillHomePublic && sk.Home.Kind == catalog.SkillHomePrivate) {
			homeBySlug[slug] = sk.Home.Kind
			descBySlug[slug] = strings.TrimSpace(sk.Description)
		}
	}
	out := make([]AgentSkillEntry, len(items))
	copy(out, items)
	for i := range out {
		if desc := descBySlug[out[i].Name]; desc != "" {
			out[i].Description = desc
		}
	}
	return out
}

// AgentCanTwoWay reports whether cfg supports opt-in two-way sync.
// Local OpenBot workspaces support opt-in two-way sync for INSTRUCTIONS.md and
// selected Mixtape skills while memories, routines, and openbot.db stay
// strictly read-only backups. Dot workspaces are MCP-push backup only.
func AgentCanTwoWay(cfg coreagents.WorkspaceConfig) bool {
	return cfg.Provider.Valid() && cfg.Provider != coreagents.ProviderDot
}

// AgentNeedsLocalAllowPush reports whether a workspace uses the paired-machine
// local push worker (OpenBot, GrokBot, or Muse without a direct remote endpoint),
// which requires explicit `allow_push = true` in that machine's `client.toml`.
func AgentNeedsLocalAllowPush(cfg coreagents.WorkspaceConfig) bool {
	return strings.TrimSpace(cfg.Endpoint) == "" && cfg.Provider.Valid() && cfg.Provider != coreagents.ProviderDot
}

// AgentAllowPushCLISnippet builds the collapsible `client.toml` opt-in snippet
// for paired-machine local OpenBot, GrokBot, or Muse two-way push.
func AgentAllowPushCLISnippet(slug string, provider coreagents.ProviderKind) string {
	if slug == "" {
		slug = "my-agent"
	}
	if !provider.Valid() {
		provider = coreagents.ProviderGrokBot
	}
	var dataDir string
	switch provider {
	case coreagents.ProviderOpenBot:
		dataDir = "~/.openbot"
	case coreagents.ProviderMuse:
		dataDir = "~/.config/muse"
	case coreagents.ProviderGrokBot, coreagents.ProviderDot:
		dataDir = "~/.grok"
	default:
		dataDir = "~/.grok"
	}
	return fmt.Sprintf("# In ~/.config/mixtape/client.toml on the paired machine:\n[[agents]]\nslug = %q\nprovider = %q\ndata_dir = %q\nallow_push = true", slug, provider.ID(), dataDir)
}

// BuildAgentConflictRows projects persisted three-way conflicts into safe UI rows.
func BuildAgentConflictRows(conflicts []coreagents.Conflict) []AgentConflictRow {
	if len(conflicts) == 0 {
		return nil
	}
	short := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) > 10 {
			return s[:10]
		}
		return s
	}
	out := make([]AgentConflictRow, 0, len(conflicts))
	for _, c := range conflicts {
		reason := SanitizeAgentError(c.Reason)
		if reason == "" {
			reason = "Both Mixtape and the remote agent changed this file."
		}
		out = append(out, AgentConflictRow{
			RelPath:       c.RelPath,
			Reason:        reason,
			BaseShort:     short(c.BaseSHA256),
			LocalShort:    short(c.LocalSHA256),
			RemoteShort:   short(c.RemoteSHA256),
			LocalDeleted:  strings.TrimSpace(c.LocalSHA256) == "",
			RemoteDeleted: strings.TrimSpace(c.RemoteSHA256) == "",
		})
	}
	return out
}

// AgentCLISyncSnippet builds a copy-friendly Advanced / CLI configuration snippet.
func AgentCLISyncSnippet(slug string, provider coreagents.ProviderKind) string {
	if slug == "" {
		slug = "my-agent"
	}
	if !provider.Valid() {
		provider = coreagents.ProviderOpenBot
	}
	return fmt.Sprintf("mxtp agents sync --slug %s --data-dir ~/.openbot\n\n# Or add to ~/.config/mixtape/client.toml:\n[[agents]]\nslug = %q\nprovider = %q\ndata_dir = \"~/.openbot\"", slug, slug, provider.ID())
}

// ParseAgentScope parses a `?scope=agent:<slug>` parameter using strict kernel.NewSlug validation.
func ParseAgentScope(raw string) (kernel.Slug, bool) {
	trimmed := strings.TrimSpace(raw)
	rest, ok := strings.CutPrefix(trimmed, "agent:")
	if !ok {
		return "", false
	}
	slug, err := kernel.NewSlug(rest)
	if err != nil {
		return "", false
	}
	return slug, true
}

// FindWorkspaceBySlug returns a copy of the WorkspaceView matching slug, if present.
func FindWorkspaceBySlug(workspaces []coreagents.WorkspaceView, slug kernel.Slug) (*coreagents.WorkspaceView, bool) {
	for i := range workspaces {
		if workspaces[i].Config.Slug == slug {
			cp := workspaces[i]
			return &cp, true
		}
	}
	return nil, false
}

// NormalizeScopeParam resolves a raw `?scope=` query value across Global,
// Projects (accepting both `<slug>` and `project:<slug>`), and Agents
// (`agent:<slug>` on /instructions and /memory).
func NormalizeScopeParam(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "global" {
		return "global"
	}
	supportsAll := section == "/skills" || section == "/instructions"
	if trimmed == "all" && supportsAll && len(projects) > 0 {
		return "all"
	}
	if section == "/instructions" || section == "/memory" {
		if slug, ok := ParseAgentScope(trimmed); ok {
			if _, found := FindWorkspaceBySlug(workspaces, slug); found {
				return "agent:" + slug.String()
			}
			return "global"
		}
	}
	projCandidate := strings.TrimPrefix(trimmed, "project:")
	for _, p := range projects {
		if p.Project.String() == projCandidate {
			return projCandidate
		}
	}
	return "global"
}

// BuildScopeChoicesAndGroups builds flat Scope choices (for backward compatibility)
// and grouped <optgroup> choices (Global, Projects, Agents) for /instructions and /memory.
func BuildScopeChoicesAndGroups(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, active string) ([]Choice, []ChoiceGroup) {
	supportsAll := section == "/skills" || section == "/instructions"
	supportsAgents := section == "/instructions" || section == "/memory"

	var globalChoices []Choice
	if len(projects) > 0 && supportsAll {
		globalChoices = append(globalChoices, Choice{
			Value:   "all",
			Label:   "All",
			Checked: active == "all",
		})
	}
	globalChoices = append(globalChoices, Choice{
		Value:   "global",
		Label:   "Global",
		Checked: active == "" || active == "global",
	})

	projectChoices := make([]Choice, 0, len(projects))
	for _, p := range projects {
		val := p.Project.String()
		projectChoices = append(projectChoices, Choice{
			Value:   val,
			Label:   val,
			Checked: active == val,
		})
	}

	var agentChoices []Choice
	if supportsAgents && len(workspaces) > 0 {
		agentChoices = make([]Choice, 0, len(workspaces))
		for i := range workspaces {
			ws := &workspaces[i]
			val := "agent:" + string(ws.Config.Slug)
			agentChoices = append(agentChoices, Choice{
				Value:   val,
				Label:   ws.Config.EffectiveDisplayName(),
				Checked: active == val,
			})
		}
	}

	flat := make([]Choice, 0, len(globalChoices)+len(projectChoices)+len(agentChoices))
	flat = append(flat, globalChoices...)
	flat = append(flat, projectChoices...)
	flat = append(flat, agentChoices...)

	if !supportsAgents {
		return flat, nil
	}

	var groups []ChoiceGroup
	groups = append(groups, ChoiceGroup{Label: "Global", Choices: globalChoices})
	if len(projectChoices) > 0 {
		groups = append(groups, ChoiceGroup{Label: "Projects", Choices: projectChoices})
	}
	if len(agentChoices) > 0 {
		groups = append(groups, ChoiceGroup{Label: "Agents", Choices: agentChoices})
	}
	return flat, groups
}
