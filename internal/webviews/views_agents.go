package webviews

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"slices"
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
	Slug         string
	DisplayName  string
	Provider     string
	ProviderID   string
	ModeLabel    string
	Route        string
	Sync         AgentSyncBadge
	LastSyncText string
	FileCount    int
	MemoryCount  int
	ChannelCount int
	RoutineCount int
	FlagCount    int
	ErrorText    string
	Href         string
	Icon         template.HTML
}

// AgentProviderOption is one selectable provider in the Connect Agent form.
type AgentProviderOption struct {
	ID      string
	Name    string
	Desc    string
	Ready   bool
	Checked bool
}

// AgentConnectForm holds values and validation feedback for the guided
// zero-terminal Connect Agent form on /agents.
type AgentConnectForm struct {
	DisplayName  string
	Slug         string
	Provider     string
	Machine      string
	Endpoint     string
	SecretKey    string
	ExternalID   string
	Model        string
	ProviderName string
	AllowTailnet bool
	Error        string
	Providers    []AgentProviderOption
	Machines     []string
	KeystoreKeys []string
	CLISnippet   string
}

// AgentsListView is the view model body for agents.html.
type AgentsListView struct {
	Rows           []AgentRow
	TotalCount     int
	SyncedCount    int
	AttentionCount int
	OpenConnect    bool
	Connect        AgentConnectForm
	ConnectHref    string
	CancelHref     string
	CLISnippet     string
	Icon           template.HTML
	SubagentIcon   template.HTML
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

// AgentDetailView is the view model body for agent_detail.html.
type AgentDetailView struct {
	Slug             string
	DisplayName      string
	Provider         string
	ProviderID       string
	ModeLabel        string
	Machine          string
	Endpoint         string
	SecretKey        string
	ExternalID       string
	Model            string
	ProviderName     string
	AllowTailnet     bool
	PollIntervalSecs uint32
	Sync             AgentSyncBadge
	LastSyncText     string
	ErrorText        string
	ConflictCount    int
	Files            []AgentFileRow
	Selected         *AgentFilePreview
	FileCount        int
	MemoryCount      int
	ChannelCount     int
	RoutineCount     int
	FlagCount        int
	CLISyncSnippet   string
	RemoveAction     string
	InstructionsHref string
	MemoryHref       string
	Icon             template.HTML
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
			Desc:    "Paired machine local SQLite + workspace collector or endpoint backup.",
			Ready:   true,
			Checked: selected == coreagents.ProviderOpenBot.ID(),
		},
		{
			ID:      coreagents.ProviderGrokBot.ID(),
			Name:    coreagents.ProviderGrokBot.DisplayName(),
			Desc:    "Persistent workspace backup adapter (backup-only).",
			Ready:   false,
			Checked: selected == coreagents.ProviderGrokBot.ID(),
		},
		{
			ID:      coreagents.ProviderMuse.ID(),
			Name:    coreagents.ProviderMuse.DisplayName(),
			Desc:    "Persistent studio assistant workspace backup (backup-only).",
			Ready:   false,
			Checked: selected == coreagents.ProviderMuse.ID(),
		},
	}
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
