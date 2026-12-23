//go:build unix

package webviews

import (
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"golang.org/x/sys/unix"
)

const localMaxSkillFileBytes int64 = 1024 * 1024

// LocalInput supplies the local read-only snapshot inputs projected by the
// LocalMode view builders.
type LocalInput struct {
	Base                string
	HubOrigin           string
	HubName             string
	MachineName         string
	HomeDir             string
	KnowledgeDir        string
	LocalOnline         bool
	StatusTitle         string
	UIGen               *uint64
	Catalog             *catalog.StoreCatalog
	Harnesses           []catalog.HarnessView
	Outside             *store.Outside
	Overrides           *catalog.Overrides
	ArtifactMirror      *store.ArtifactMirror
	ArtifactOrigin      string
	Subagents           []store.StoredSubagent
	SubagentsOn         bool
	ArtifactsOn         bool
	CookiesOn           bool
	BoardOn             bool
	RoutinesT3Backup    bool
	Projects            []catalog.ProjectView
	Dream               *DreamView
	AgentConflictCounts map[kernel.Slug]int
}

// SkillsQuery holds filter parameters for BuildSkillsView.
type SkillsQuery struct {
	Scope     string
	Q         string
	Attention bool
	Open      string
}

// MemoryQuery holds filter parameters for BuildMemoryView.
type MemoryQuery struct {
	Scope string
	Q     string
	Host  string
	Kind  string
}

// ---------------------------------------------------------------- Shared Helpers

// SkillHomeKey returns the URL key segment ("private", "public", or project slug) for h.
func SkillHomeKey(h catalog.SkillHome) string {
	return h.Key()
}

// SkillLivesIn returns the human-readable storage location label for h.
func SkillLivesIn(h catalog.SkillHome) string {
	switch h.Kind {
	case catalog.SkillHomePrivate:
		return "Global, private"
	case catalog.SkillHomePublic:
		return "Global, public"
	case catalog.SkillHomeProject:
		return fmt.Sprintf("The %s repo", h.Project.String())
	default:
		return "Global, private"
	}
}

// ScopeURLKey returns "global" or the project slug for sc.
func ScopeURLKey(sc kernel.Scope) string {
	if sc.IsGlobal() {
		return "global"
	}
	return sc.Project.String()
}

// InstructionDOM returns the stable DOM identifier for an instruction file row.
func InstructionDOM(scopeKey, fileName string) string {
	return scopeKey + "--" + strings.ReplaceAll(fileName, ".", "-")
}

// ShortenHome replaces a homeDir prefix with "~" and converts slashes to forward slashes.
func ShortenHome(homeDir, p string) string {
	if homeDir == "" || p == "" {
		return filepath.ToSlash(p)
	}
	home := filepath.Clean(homeDir)
	cleaned := filepath.Clean(p)
	if cleaned == home {
		return "~"
	}
	if strings.HasPrefix(cleaned, home+string(filepath.Separator)) {
		return "~/" + filepath.ToSlash(strings.TrimPrefix(cleaned, home+string(filepath.Separator)))
	}
	return filepath.ToSlash(p)
}

// FormatDay formats a Unix timestamp (seconds) as UTC YYYY-MM-DD, or "never" for 0.
func FormatDay(ts uint64) string {
	if ts == 0 {
		return "never"
	}
	return time.Unix(int64(ts), 0).UTC().Format("2006-01-02") // #nosec G115 -- unix timestamp in range
}

// HumanBytes formats n in binary KiB/MiB/GiB units.
func HumanBytes(n uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// HumanDecimalBytes formats n in decimal KB/MB/GB/TB units (matching instruction sizes).
func HumanDecimalBytes(n uint64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n) / 1000.0
	units := []string{"KB", "MB", "GB", "TB"}
	u := 0
	for v >= 1000.0 && u < len(units)-1 {
		v /= 1000.0
		u++
	}
	if v < 10.0 {
		return fmt.Sprintf("%.1f %s", v, units[u])
	}
	return fmt.Sprintf("%.0f %s", v, units[u])
}

// GatewayServerSecretNames returns every secret name referenced by gs (names only, never values).
func GatewayServerSecretNames(gs catalog.GatewayServer) []string {
	var out []string
	switch k := gs.Kind.(type) {
	case catalog.GatewayRemote:
		if k.Key != nil && *k.Key != "" {
			out = append(out, *k.Key)
		}
		if k.OAuth != nil {
			if k.OAuth.TokenKey != "" {
				out = append(out, k.OAuth.TokenKey)
			}
			if k.OAuth.ClientSecretKey != nil && *k.OAuth.ClientSecretKey != "" {
				out = append(out, *k.OAuth.ClientSecretKey)
			}
		}
	case catalog.GatewayHub:
		for _, v := range k.Env {
			if sec, ok := v.(catalog.EnvSecret); ok && sec.KeyName != "" {
				out = append(out, sec.KeyName)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func localCatalog(in LocalInput) *catalog.StoreCatalog {
	if in.Catalog != nil {
		return in.Catalog
	}
	return &catalog.StoreCatalog{}
}

func localOutside(in LocalInput) *store.Outside {
	if in.Outside != nil {
		return in.Outside
	}
	return &store.Outside{}
}

func localHubDisplay(in LocalInput) string {
	if in.HubName != "" {
		return in.HubName
	}
	if in.MachineName != "" {
		return in.MachineName
	}
	return "Local"
}

func localNormalizeScope(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, scope string) string {
	return NormalizeScopeParam(section, projects, workspaces, scope)
}

func localScopeChoices(section string, projects []catalog.ProjectView, workspaces []coreagents.WorkspaceView, active string) ([]Choice, []ChoiceGroup) {
	return BuildScopeChoicesAndGroups(section, projects, workspaces, active)
}

func localLivePath(section, scope string) string {
	if section == "" || section == "/" {
		return "/?live=1"
	}
	if scope != "" && scope != "global" && (section == "/skills" || section == "/instructions" || section == "/memory") {
		return section + "?scope=" + url.QueryEscape(scope) + "&live=1"
	}
	return section + "?live=1"
}

// BuildLocalNav constructs the left navigation rail items for LocalMode.
// Base.html resolves local-first routes via Route(Page.Base, ...) and Hub-only
// routes (/board, /machines, /cookies, /settings) via HubURL(Page.HubOrigin, ...).
func BuildLocalNav(in LocalInput, section, scope string) []NavItem {
	supportsAll := func(href string) bool {
		return href == "/skills" || href == "/instructions"
	}
	supportsAgent := func(href string) bool {
		return href == "/instructions" || href == "/memory"
	}
	carry := func(href string, scopedPage bool) string {
		if !scopedPage || scope == "" || scope == "global" || (scope == "all" && !supportsAll(href)) {
			return href
		}
		if strings.HasPrefix(scope, "agent:") && !supportsAgent(href) {
			return href
		}
		return href + "?scope=" + url.QueryEscape(scope)
	}
	hasHub := NormalizeHubOrigin(in.HubOrigin) != ""
	var items []NavItem
	if hasHub && in.BoardOn {
		items = append(items, NavItem{
			Stripe: Stripe("/board"),
			Icon:   SectionIcon("Board"),
			Label:  "Board",
			Href:   "/board",
			Active: section == "/board",
		})
	}
	items = append(items,
		NavItem{Stripe: Stripe("/skills"), Icon: SectionIcon("Skills"), Label: "Skills", Href: carry("/skills", true), Active: section == "/skills", Sep: len(items) > 0},
		NavItem{Stripe: Stripe("/instructions"), Icon: SectionIcon("Instructions"), Label: "Instructions", Href: carry("/instructions", true), Active: section == "/instructions"},
		NavItem{Stripe: Stripe("/memory"), Icon: SectionIcon("Memory"), Label: "Memory", Href: carry("/memory", true), Active: section == "/memory"},
		NavItem{Stripe: Stripe("/hooks"), Icon: SectionIcon("Hooks"), Label: "Hooks", Href: "/hooks", Active: section == "/hooks"},
		NavItem{Stripe: Stripe("/mcp"), Icon: SectionIcon("MCP"), Label: "MCP", Href: "/mcp", Active: section == "/mcp"},
	)
	if in.SubagentsOn || len(in.Subagents) > 0 {
		items = append(items, NavItem{
			Stripe: Stripe("/subagents"),
			Icon:   SectionIcon("Subagents"),
			Label:  "Subagents",
			Href:   "/subagents",
			Active: section == "/subagents",
		})
	}
	if hasHub && in.CookiesOn {
		items = append(items, NavItem{
			Stripe: Stripe("/cookies"),
			Icon:   SectionIcon("Cookies"),
			Label:  "Cookies",
			Href:   "/cookies",
			Active: section == "/cookies",
		})
	}
	if hasHub {
		items = append(items, NavItem{
			Stripe: "",
			Icon:   SectionIcon("Machines"),
			Label:  "Machines",
			Href:   "/machines",
			Active: section == "/machines",
			Sep:    true,
		})
	}
	cat := localCatalog(in)
	agentsCount := len(cat.Workspaces)
	agentsItem := NavItem{
		Stripe:     "",
		Icon:       SectionIcon("Agents"),
		Label:      "Agents",
		Href:       "/agents",
		Active:     section == "/agents",
		Sep:        !hasHub,
		Badge:      agentsCount,
		BadgeMuted: true,
	}
	if agentsCount > 0 {
		agentsItem.BadgeAria = fmt.Sprintf("%d connected", agentsCount)
		agentsItem.BadgeTitle = fmt.Sprintf("%d connected", agentsCount)
	}
	items = append(items, agentsItem)
	if in.ArtifactsOn || in.ArtifactMirror != nil {
		items = append(items, NavItem{
			Stripe: "",
			Icon:   SectionIcon("Artifacts"),
			Label:  "Artifacts",
			Href:   "/artifacts",
			Active: section == "/artifacts",
		})
	}
	return items
}

// BuildLocalPage builds the shared LocalMode Page frame for a read-only local screen.
func BuildLocalPage(in LocalInput, section, title, scope string, showScope bool) Page {
	cat := localCatalog(in)
	normScope := localNormalizeScope(section, in.Projects, cat.Workspaces, scope)
	scopes, scopeGroups := localScopeChoices(section, in.Projects, cat.Workspaces, normScope)
	hubOrigin := NormalizeHubOrigin(in.HubOrigin)
	statusTitle := in.StatusTitle
	if statusTitle == "" {
		if in.LocalOnline {
			statusTitle = "Serving locally from synced cache · Hub reachable"
		} else {
			statusTitle = "Serving locally from synced cache · Offline"
		}
	}
	liveHref := ""
	if hubOrigin != "" {
		liveHref = HubURL(hubOrigin, localLivePath(section, normScope))
	}
	return Page{
		Title:            title,
		Section:          section,
		Hub:              localHubDisplay(in),
		Nav:              BuildLocalNav(in, section, normScope),
		Problems:         len(cat.Problems),
		Scope:            normScope,
		Scopes:           scopes,
		ScopeGroups:      scopeGroups,
		ShowScope:        showScope,
		CanSignIn:        false,
		SignedIn:         false,
		UIGen:            in.UIGen,
		Base:             NormalizeBase(in.Base),
		LocalMode:        true,
		LocalOnline:      in.LocalOnline,
		LocalStatusTitle: statusTitle,
		HubOrigin:        hubOrigin,
		LiveHref:         liveHref,
	}
}

func localPresentHarnesses(harnesses []catalog.HarnessView) map[kernel.HarnessKind]catalog.HarnessView {
	out := make(map[kernel.HarnessKind]catalog.HarnessView, len(harnesses))
	for _, hv := range harnesses {
		if hv.Present {
			out[hv.Kind] = hv
		}
	}
	return out
}

func localSkillDisabledByOverride(ov *catalog.Overrides, name string) bool {
	if ov == nil {
		return false
	}
	return slices.Contains(ov.SkillsOff, name)
}

func localHookDisabledByOverride(ov *catalog.Overrides, name string) bool {
	if ov == nil {
		return false
	}
	return slices.Contains(ov.HooksOff, name)
}

// ---------------------------------------------------------------- Overview

// BuildOverviewView projects local snapshot inputs into the Home OverviewPage.
func BuildOverviewView(in LocalInput) OverviewPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/", "Home", "global", false)

	tiles := []Tile{
		{Stripe: Stripe("/skills"), Label: "Skills", Count: len(cat.Skills), Detail: "Reusable agent playbooks", Href: "/skills"},
		{Stripe: Stripe("/instructions"), Label: "Instructions", Count: len(cat.Instructions), Detail: "Global and project rules", Href: "/instructions"},
		{Stripe: Stripe("/memory"), Label: "Memory", Count: len(cat.Memory), Detail: "Shared knowledge notes", Href: "/memory"},
		{Stripe: Stripe("/hooks"), Label: "Hooks", Count: len(cat.Hooks), Detail: "Lifecycle automation", Href: "/hooks"},
		{Stripe: Stripe("/mcp"), Label: "MCP", Count: len(cat.MCPServers) + len(cat.MCPGateway), Detail: "Tool servers & gateway", Href: "/mcp"},
	}
	if in.SubagentsOn || len(in.Subagents) > 0 {
		tiles = append(tiles, Tile{
			Stripe: Stripe("/subagents"),
			Label:  "Subagents",
			Count:  len(in.Subagents),
			Detail: "Specialized helpers",
			Href:   "/subagents",
		})
	}
	if len(cat.Workspaces) > 0 {
		tiles = append(tiles, Tile{
			Stripe: "",
			Label:  "Agents",
			Count:  len(cat.Workspaces),
			Detail: "Connected workspaces",
			Href:   "/agents",
		})
	}
	if in.ArtifactsOn || in.ArtifactMirror != nil {
		mirrored := listMirroredArtifacts(in.ArtifactMirror)
		detail := "None mirrored yet"
		if len(mirrored) > 0 {
			detail = Plural(len(mirrored), "page", "pages")
		}
		tiles = append(tiles, Tile{
			Stripe: "",
			Label:  "Artifacts",
			Count:  len(mirrored),
			Detail: detail,
			Href:   "/artifacts",
		})
	}

	problems := make([]ProblemRow, 0, len(cat.Problems))
	for _, p := range cat.Problems {
		problems = append(problems, ProblemRow{Path: p.Path, Message: p.Message})
	}

	var flagged []FlaggedItem
	for _, sk := range cat.Skills {
		if len(sk.Flags) == 0 {
			continue
		}
		r := RiskOf(sk.Flags)
		flagged = append(flagged, FlaggedItem{
			What:    "Skill",
			Name:    sk.Name.String(),
			Summary: r.Summary,
			Href:    fmt.Sprintf("/skills/%s/%s", SkillHomeKey(sk.Home), sk.Name.String()),
		})
	}
	for _, n := range cat.Memory {
		if len(n.Flags) == 0 {
			continue
		}
		r := RiskOf(n.Flags)
		flagged = append(flagged, FlaggedItem{
			What:    "Memory note",
			Name:    n.Name,
			Summary: r.Summary,
			Href:    "/memory/" + n.Name,
		})
	}

	var notices []Notice
	if len(out.Skills) > 0 {
		notices = append(notices, Notice{
			Text:     fmt.Sprintf("%s found outside Mixtape on %s", Plural(len(out.Skills), "skill", "skills"), localHubDisplay(in)),
			Href:     "/skills#outside",
			Action:   "Review",
			Category: NoticeCategoryIncoming,
		})
	}
	if len(out.Hooks) > 0 {
		notices = append(notices, Notice{
			Text:     fmt.Sprintf("%s found outside Mixtape", Plural(len(out.Hooks), "hook", "hooks")),
			Href:     "/hooks#outside",
			Action:   "Review",
			Category: NoticeCategoryIncoming,
		})
	}

	return OverviewPage{
		Page: page,
		V: Overview{
			Tiles:    tiles,
			Problems: problems,
			Notices:  notices,
			Flagged:  flagged,
		},
	}
}

// ---------------------------------------------------------------- Skills

func localSkillAgentMarks(in LocalInput, sk catalog.Skill, cat *catalog.StoreCatalog, present map[kernel.HarnessKind]catalog.HarnessView) (bool, []AgentMark, []AgentState) {
	var rule catalog.Placement
	var hasRule bool
	if sk.Home.Kind == catalog.SkillHomeProject {
		if pm, ok := cat.Placements.Project[sk.Home.Project]; ok {
			rule, hasRule = pm[sk.Name]
		}
	} else {
		rule, hasRule = cat.Placements.Global[sk.Name]
	}

	offOverride := localSkillDisabledByOverride(in.Overrides, sk.Name.String())
	var marks []AgentMark
	var states []AgentState
	allOn := true
	eligible := 0

	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		if _, ok := present[k]; !ok {
			continue
		}
		eligible++
		want := !offOverride && (!hasRule || rule.Wants(k))
		if want {
			marks = append(marks, AgentMark{
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				Label: ShortHarnessName(k),
			})
			states = append(states, AgentState{
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				Name:  ShortHarnessName(k),
				State: "enabled",
				Class: "ok",
			})
		} else {
			allOn = false
			st := "off"
			if offOverride {
				st = "off on this machine (local override)"
			}
			states = append(states, AgentState{
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				Name:  ShortHarnessName(k),
				State: st,
				Class: "muted",
			})
		}
	}
	if eligible > 0 && allOn {
		return true, []AgentMark{{Icon: AllAgentsMarkSVGWithBase(in.Base), Label: "Every agent"}}, states
	}
	return false, marks, states
}

func buildLocalSkillPlace(in LocalInput, sk catalog.Skill, cat *catalog.StoreCatalog, back string, present map[kernel.HarnessKind]catalog.HarnessView) SkillPlace {
	homeStr := SkillHomeKey(sk.Home)
	key := homeStr + "/" + sk.Name.String()
	var rule catalog.Placement
	var hasRule bool
	if sk.Home.Kind == catalog.SkillHomeProject {
		if pm, ok := cat.Placements.Project[sk.Home.Project]; ok {
			rule, hasRule = pm[sk.Name]
		}
	} else {
		rule, hasRule = cat.Placements.Global[sk.Name]
	}
	offOverride := localSkillDisabledByOverride(in.Overrides, sk.Name.String())

	switches := make([]PlaceAgentSwitch, 0)
	allOn := true
	var onNames []kernel.HarnessKind
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		if _, ok := present[k]; !ok {
			continue
		}
		locked := ""
		if sk.Home.Kind == catalog.SkillHomeProject && (k == kernel.HarnessCodex || k == kernel.HarnessAntigravity || k == kernel.HarnessAmp || k == kernel.HarnessCursor || k == kernel.HarnessCopilot || k == kernel.HarnessKiro) {
			locked = fmt.Sprintf("%s reads .agents/skills/ directly in a project repo, so Mixtape can't turn this skill off for it here.", ShortHarnessName(k))
		}
		on := !offOverride && (locked != "" || !hasRule || rule.Wants(k))
		if !on {
			allOn = false
		} else {
			onNames = append(onNames, k)
		}
		note := ""
		if offOverride {
			note = "Turned off locally via machine override."
		}
		switches = append(switches, PlaceAgentSwitch{
			ID:     k.ID(),
			Name:   ShortHarnessName(k),
			Icon:   AgentMarkSVGWithBase(in.Base, k),
			On:     on,
			Locked: locked,
			Note:   note,
		})
	}
	summary := "Every agent"
	if !allOn {
		if len(onNames) == 0 {
			summary = "No agents"
		} else {
			summary = JoinNames(onNames)
		}
	}
	useMode := "global"
	currentProj := ""
	badge := ""
	if sk.Home.Kind == catalog.SkillHomeProject {
		useMode = "project"
		currentProj = sk.Home.Project.String()
	} else if rule.OnlyProjects != nil && len(*rule.OnlyProjects) > 0 {
		useMode = "only"
		names := make([]string, 0, len(*rule.OnlyProjects))
		for _, p := range *rule.OnlyProjects {
			names = append(names, p.String())
		}
		badge = strings.Join(names, ", ")
	}
	return SkillPlace{
		DOM:       strings.ReplaceAll(key, "/", "-"),
		Name:      sk.Name.String(),
		Key:       key,
		Action:    fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String()),
		Back:      back,
		MoveBack:  back,
		Scope:     homeStr,
		AllOn:     allOn,
		Summary:   summary,
		Badge:     badge,
		UseMode:   useMode,
		Current:   currentProj,
		CanEdit:   false,
		ShowLogin: false,
		Switches:  switches,
	}
}

func skillMatchesQuery(sk catalog.Skill, q string) bool {
	if q == "" {
		return true
	}
	ql := strings.ToLower(q)
	if strings.Contains(strings.ToLower(sk.Name.String()), ql) ||
		strings.Contains(strings.ToLower(sk.Description), ql) {
		return true
	}
	if sk.Source != nil && strings.Contains(strings.ToLower(*sk.Source), ql) {
		return true
	}
	if sk.Author != nil && strings.Contains(strings.ToLower(*sk.Author), ql) {
		return true
	}
	return false
}

// BuildSkillsView projects local snapshot inputs into SkillsPage.
func BuildSkillsView(in LocalInput, query SkillsQuery) SkillsPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/skills", "Skills", query.Scope, true)
	scope := page.Scope
	q := strings.TrimSpace(query.Q)
	present := localPresentHarnesses(in.Harnesses)

	var globalRows []SkillRow
	projectRows := make(map[string][]SkillRow)
	attentionCount := 0
	total := 0

	for _, sk := range cat.Skills {
		inScope := scope == "all" ||
			(scope == "global" && sk.Home.Kind != catalog.SkillHomeProject) ||
			(sk.Home.Kind == catalog.SkillHomeProject && sk.Home.Project.String() == scope)
		if !inScope {
			continue
		}
		total++
		hasAttention := len(sk.Flags) > 0 || sk.Skipped != nil || localSkillDisabledByOverride(in.Overrides, sk.Name.String())
		if hasAttention {
			attentionCount++
		}
		if query.Attention && !hasAttention {
			continue
		}
		if !skillMatchesQuery(sk, q) {
			continue
		}
		homeStr := SkillHomeKey(sk.Home)
		href := fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String())
		all, marks, agents := localSkillAgentMarks(in, sk, cat, present)
		flag := ""
		if sk.Skipped != nil {
			flag = *sk.Skipped
		} else if localSkillDisabledByOverride(in.Overrides, sk.Name.String()) {
			flag = "Off locally"
		}
		src := ""
		if sk.Source != nil {
			src = *sk.Source
		}
		author := ""
		if sk.Author != nil {
			author = *sk.Author
		}
		homepage := ""
		if sk.Homepage != nil {
			homepage = *sk.Homepage
		}
		scopeLabel := ""
		if sk.Home.Kind == catalog.SkillHomePublic {
			scopeLabel = "Public"
		}
		row := SkillRow{
			Name:          sk.Name.String(),
			Home:          homeStr,
			Href:          href,
			Description:   sk.Description,
			ScopeLabel:    scopeLabel,
			Source:        src,
			DisplaySource: src,
			Author:        author,
			Homepage:      homepage,
			Path:          ShortenHome(in.HomeDir, sk.Path),
			Files:         len(sk.Files),
			Flag:          flag,
			Risk:          RiskOf(sk.Flags),
			All:           all,
			Marks:         marks,
			Agents:        agents,
		}
		if sk.Home.Kind == catalog.SkillHomeProject {
			pName := sk.Home.Project.String()
			projectRows[pName] = append(projectRows[pName], row)
		} else {
			globalRows = append(globalRows, row)
		}
	}

	var sections []SkillSection
	secNum := 1
	roman := func(n int) string {
		switch n {
		case 1:
			return "I"
		case 2:
			return "II"
		case 3:
			return "III"
		case 4:
			return "IV"
		default:
			return strconv.Itoa(n)
		}
	}
	if scope == "global" || scope == "all" {
		sections = append(sections, SkillSection{
			ID:    "global",
			Num:   roman(secNum),
			Title: "Global",
			Rows:  globalRows,
		})
		secNum++
	}
	if scope != "global" {
		pNames := make([]string, 0, len(projectRows))
		for p := range projectRows {
			pNames = append(pNames, p)
		}
		sort.Strings(pNames)
		if scope != "all" && len(pNames) == 0 {
			pNames = []string{scope}
		}
		for _, p := range pNames {
			sections = append(sections, SkillSection{
				ID:    "project-" + p,
				Num:   roman(secNum),
				Title: p,
				Rows:  projectRows[p],
			})
			secNum++
		}
	}

	var outsideRows []OutsideSkillRow
	var builtinRows []BuiltInSkillRow
	for _, osItem := range out.Skills {
		if osItem.Kept {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(osItem.Name+" "+osItem.Description+" "+osItem.Shown), strings.ToLower(q)) {
			continue
		}
		marks := make([]AgentMark, 0, len(osItem.Harnesses))
		for _, hk := range osItem.Harnesses {
			marks = append(marks, AgentMark{Icon: AgentMarkSVGWithBase(in.Base, hk), Label: ShortHarnessName(hk)})
		}
		if osItem.Place.Kind != store.PlaceOwner {
			toolFlag := "Tool"
			if osItem.Place.Tool != "" {
				toolFlag = osItem.Place.Tool
			}
			builtinRows = append(builtinRows, BuiltInSkillRow{
				Name:   osItem.Name,
				State:  "tool",
				Flag:   toolFlag,
				Source: osItem.Shown,
				Path:   osItem.Shown,
				Key:    osItem.Key,
				Marks:  marks,
			})
			continue
		}
		outsideRows = append(outsideRows, OutsideSkillRow{
			Name:   osItem.Name,
			Key:    osItem.Key,
			State:  "import",
			Flag:   osItem.Blocked,
			Source: osItem.Shown,
			Marks:  marks,
		})
	}

	back := "/skills?scope=" + url.QueryEscape(scope)
	if q != "" {
		back += "&q=" + url.QueryEscape(q)
	}
	attHref := "/skills?scope=" + url.QueryEscape(scope)
	if !query.Attention {
		attHref += "&attention=1"
	}
	if q != "" {
		attHref += "&q=" + url.QueryEscape(q)
	}
	openMap := make(map[string]bool)
	if query.Open != "" {
		openMap["/skills/"+query.Open] = true
	}

	page.Totals = Plural(total, "skill", "skills")
	return SkillsPage{
		Page: page,
		V: SkillsList{
			Sections:       sections,
			Total:          total,
			Q:              q,
			Attention:      query.Attention,
			AttentionCount: attentionCount,
			AttentionHref:  attHref,
			NewHref:        "/skills/new",
			Back:           back,
			BackEnc:        url.QueryEscape(back),
			DrawerQuery:    "scope=" + url.QueryEscape(scope),
		},
		Place: ListPlace{Open: openMap},
		Outside: OutsideSkillsView{
			Show:    len(outsideRows) > 0 || len(builtinRows) > 0,
			Rows:    outsideRows,
			BuiltIn: builtinRows,
		},
	}
}

// BuildSkillDetailView projects one skill into SkillPage (returns false if not found).
func BuildSkillDetailView(in LocalInput, home catalog.SkillHome, name kernel.Slug, scope string) (SkillPage, bool) {
	cat := localCatalog(in)
	var found *catalog.Skill
	for i := range cat.Skills {
		if cat.Skills[i].Home == home && cat.Skills[i].Name == name {
			found = &cat.Skills[i]
			break
		}
	}
	if found == nil {
		return SkillPage{}, false
	}
	homeStr := SkillHomeKey(found.Home)
	page := BuildLocalPage(in, "/skills", found.Name.String(), scope, false)
	page.IsDetail = true
	page.BackHref = "/skills"
	if found.Home.Kind != catalog.SkillHomePublic {
		page.EditHref = fmt.Sprintf("/skills/%s/%s/edit", homeStr, found.Name.String())
	}
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, fmt.Sprintf("/skills/%s/%s", homeStr, found.Name.String()))
	}

	present := localPresentHarnesses(in.Harnesses)
	_, _, agents := localSkillAgentMarks(in, *found, cat, present)
	place := buildLocalSkillPlace(in, *found, cat, fmt.Sprintf("/skills/%s/%s", homeStr, found.Name.String()), present)

	rawMD := string(found.Body.Raw())
	_, _, bodyText, splitErr := catalog.SplitFrontmatter(rawMD)
	if splitErr != nil {
		bodyText = rawMD
	}
	memNames := make(map[string]struct{}, len(cat.Memory))
	for _, m := range cat.Memory {
		memNames[m.Name] = struct{}{}
	}
	bodyHTML := RenderMarkdownWithBase(bodyText, memNames, page.Base)

	execSet := make(map[string]bool, len(found.Executables))
	for _, e := range found.Executables {
		execSet[e] = true
	}
	entries := make([]SkillFileEntry, 0, len(found.Files))
	for _, rel := range found.Files {
		dir := ""
		leaf := rel
		if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
			dir = rel[:idx+1]
			leaf = rel[idx+1:]
		}
		entries = append(entries, SkillFileEntry{
			Href:   fmt.Sprintf("/skills/%s/%s/files/%s", homeStr, found.Name.String(), rel),
			Rel:    rel,
			Dir:    dir,
			Leaf:   leaf,
			Script: execSet[rel],
		})
	}
	var src, author, homepage, declared string
	if found.Source != nil {
		src = *found.Source
	}
	if found.Author != nil {
		author = *found.Author
	}
	if found.Homepage != nil {
		homepage = *found.Homepage
	}
	if found.DeclaredName != nil {
		declared = *found.DeclaredName
	}

	return SkillPage{
		Page: page,
		V: SkillDetail{
			Name:         found.Name.String(),
			Home:         homeStr,
			Description:  found.Description,
			BodyHTML:     bodyHTML,
			RawMarkdown:  rawMD,
			CopySlug:     found.Name.String() + "-copy",
			LivesIn:      SkillLivesIn(found.Home),
			Path:         ShortenHome(in.HomeDir, found.Path),
			Source:       src,
			Author:       author,
			Homepage:     homepage,
			Requires:     found.Requires,
			DeclaredName: declared,
			Risk:         RiskOf(found.Flags),
			Agents:       agents,
		},
		P: place,
		Files: SkillFilesView{
			Base:    page.Base,
			Scripts: found.Executables,
			Entries: entries,
			Folder:  ShortenHome(in.HomeDir, filepath.Dir(found.Path)),
		},
	}, true
}

// BuildSkillFileView projects one auxiliary file inside a skill folder into SkillFilePage.
func BuildSkillFileView(in LocalInput, home catalog.SkillHome, name kernel.Slug, rel string) (SkillFilePage, bool) {
	cat := localCatalog(in)
	var found *catalog.Skill
	for i := range cat.Skills {
		if cat.Skills[i].Home == home && cat.Skills[i].Name == name {
			found = &cat.Skills[i]
			break
		}
	}
	if found == nil || !slices.Contains(found.Files, rel) {
		return SkillFilePage{}, false
	}
	homeStr := SkillHomeKey(found.Home)
	skillHref := fmt.Sprintf("/skills/%s/%s", homeStr, found.Name.String())
	page := BuildLocalPage(in, "/skills", rel, "global", false)
	page.IsDetail = true
	page.BackHref = skillHref
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, skillHref+"/files/"+rel)
	}

	var htmlOut template.HTML
	var textOut, notice, shown string
	if found.Path == "" {
		notice = "This file can't be read locally."
	} else {
		folder := filepath.Dir(found.Path)
		fullPath := filepath.Join(folder, filepath.FromSlash(rel))
		shown = ShortenHome(in.HomeDir, fullPath)
		root, openErr := safefs.OpenRoot(folder)
		if openErr != nil {
			notice = "This file can't be read locally."
		} else {
			data, err := root.ReadFileCapped(rel, localMaxSkillFileBytes)
			if closeErr := root.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
			if err != nil {
				notice = "This file can't be read locally."
			} else if !utf8.Valid(data) {
				notice = "Binary file (not shown as text)."
			} else if strings.HasSuffix(strings.ToLower(rel), ".md") {
				htmlOut = RenderMarkdownWithBase(string(data), nil, page.Base)
			} else {
				textOut = string(data)
			}
		}
	}

	return SkillFilePage{
		Page:      page,
		HTML:      htmlOut,
		Text:      textOut,
		Script:    slices.Contains(found.Executables, rel),
		Notice:    notice,
		Skill:     found.Name.String(),
		SkillHref: skillHref,
		Shown:     shown,
	}, true
}

// ---------------------------------------------------------------- Instructions

func buildLocalInstructionPlace(in LocalInput, scopeKey, fileName string, cat *catalog.StoreCatalog, present map[kernel.HarnessKind]catalog.HarnessView) (InstructionPlace, []AgentMark) {
	dom := InstructionDOM(scopeKey, fileName)
	var switches []InstructionSwitch
	var uninstalled []InstructionReader
	var marks []AgentMark

	for _, k := range kernel.AllHarnesses() {
		if k.IsHost() {
			continue
		}
		hv, ok := present[k]
		if !ok {
			uninstalled = append(uninstalled, InstructionReader{
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				Name:  ShortHarnessName(k),
				State: "not set up here",
				Class: "muted",
			})
			continue
		}
		if scopeKey == "global" {
			optedOut := cat.Placements.Instructions.InstructionGlobalOff(k)
			if optedOut {
				switches = append(switches, InstructionSwitch{
					ID:    k.ID(),
					Name:  ShortHarnessName(k),
					Icon:  AgentMarkSVGWithBase(in.Base, k),
					On:    false,
					State: "off (opted out of Global)",
					Class: "muted",
				})
				continue
			}
			state := "reads global instructions"
			cls := "ok"
			reads := true
			if len(hv.Instructions) > 0 {
				iv := hv.Instructions[0]
				shown := ShortenHome(in.HomeDir, iv.Path)
				switch iv.Link {
				case catalog.InstructionLinked:
					state = fmt.Sprintf("reads it through %s, a link to it", shown)
					cls = "ok"
				case catalog.InstructionImports:
					state = fmt.Sprintf("reads it through %s's import", shown)
					cls = "ok"
				case catalog.InstructionSeparate:
					state = fmt.Sprintf("uses its own %s", shown)
					cls = "warn"
					reads = false
				case catalog.InstructionMissing:
					state = fmt.Sprintf("no %s yet; mxtp links it", shown)
					cls = "warn"
					reads = false
				}
			}
			if reads {
				marks = append(marks, AgentMark{Icon: AgentMarkSVGWithBase(in.Base, k), Label: ShortHarnessName(k)})
			}
			switches = append(switches, InstructionSwitch{
				ID:    k.ID(),
				Name:  ShortHarnessName(k),
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				On:    true,
				State: state,
				Class: cls,
			})
		} else {
			marks = append(marks, AgentMark{Icon: AgentMarkSVGWithBase(in.Base, k), Label: ShortHarnessName(k)})
			switches = append(switches, InstructionSwitch{
				ID:    k.ID(),
				Name:  ShortHarnessName(k),
				Icon:  AgentMarkSVGWithBase(in.Base, k),
				On:    true,
				State: "reads project instructions",
				Class: "ok",
			})
		}
	}

	return InstructionPlace{
		DOM:         dom,
		Action:      fmt.Sprintf("/instructions/%s/%s/agents", scopeKey, fileName),
		Back:        "/instructions",
		FileName:    fileName,
		Switches:    switches,
		Uninstalled: uninstalled,
	}, marks
}

// BuildInstructionsView projects local snapshot inputs into InstructionsPage.
func BuildInstructionsView(in LocalInput, scope string) InstructionsPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/instructions", "Instructions", scope, true)
	normScope := page.Scope
	if agentSlug, ok := ParseAgentScope(normScope); ok {
		if ws, found := FindWorkspaceBySlug(cat.Workspaces, agentSlug); found {
			agentFiles := WorkspaceInstructionFiles(ws)
			previews := make([]AgentFilePreview, 0, len(agentFiles))
			for _, f := range agentFiles {
				raw := string(f.Body.Raw())
				previews = append(previews, AgentFilePreview{
					RelPath:   f.RelPath,
					Name:      f.Name,
					KindLabel: AgentFileKindLabel(f),
					SizeLabel: HumanDecimalBytes(uint64(len(raw))),
					BodyHTML:  RenderMarkdownWithBase(raw, nil, page.Base),
					Risk:      RiskOf(f.Flags),
					Href:      AgentFileHref(string(agentSlug), f.RelPath),
					Path:      ShortenHome(in.HomeDir, f.Path),
				})
			}
			badge, _, _ := AgentSyncBadgeOf(nil, len(WorkspaceAllFiles(ws)), nil)
			page.Totals = Plural(len(previews), "file", "files")
			return InstructionsPage{
				Page: page,
				V: InstructionsList{
					AgentScope: &AgentScopeView{
						Slug:        string(agentSlug),
						DisplayName: ws.Config.EffectiveDisplayName(),
						Provider:    ws.Config.Provider.DisplayName(),
						ModeLabel:   "Synced backup (read-only)",
						Sync:        badge,
						DetailHref:  "/agents/" + string(agentSlug),
						Icon:        AgentProviderIcon(ws.Config.Provider),
						Files:       previews,
					},
				},
			}
		}
	}
	present := localPresentHarnesses(in.Harnesses)

	var globalRows []InstructionRow
	projRows := make(map[string][]InstructionRow)

	for _, ins := range cat.Instructions {
		sKey := ScopeURLKey(ins.Scope)
		if normScope == "global" && !ins.Scope.IsGlobal() {
			continue
		}
		if normScope != "global" && normScope != "all" && sKey != normScope {
			continue
		}
		raw := string(ins.Body.Raw())
		sizeBytes := uint64(len(raw))
		lines := strings.Count(raw, "\n") + 1
		if raw == "" {
			lines = 0
		}
		place, marks := buildLocalInstructionPlace(in, sKey, ins.FileName, cat, present)
		row := InstructionRow{
			DOM:       InstructionDOM(sKey, ins.FileName),
			Name:      ins.FileName,
			Href:      fmt.Sprintf("/instructions/%s/%s", sKey, ins.FileName),
			Editable:  true,
			Risk:      RiskOf(ins.Flags),
			SizeLabel: HumanDecimalBytes(sizeBytes),
			SizeTitle: fmt.Sprintf("%s · %s", HumanDecimalBytes(sizeBytes), Plural(lines, "line", "lines")),
			SizeWarn:  sizeBytes >= 16000,
			Marks:     marks,
			Place:     place,
		}
		if ins.Scope.IsGlobal() {
			globalRows = append(globalRows, row)
		} else {
			projRows[sKey] = append(projRows[sKey], row)
		}
	}

	var sections []InstructionSection
	secNum := 1
	if normScope == "global" || normScope == "all" {
		sections = append(sections, InstructionSection{
			Num:   "I",
			Title: "Global",
			Empty: "No global AGENTS.md yet.",
			Rows:  globalRows,
		})
		secNum++
	}
	if normScope != "global" {
		pNames := make([]string, 0, len(projRows))
		for p := range projRows {
			pNames = append(pNames, p)
		}
		sort.Strings(pNames)
		for _, p := range pNames {
			sections = append(sections, InstructionSection{
				Num:   strconv.Itoa(secNum),
				Title: p,
				Empty: "No instruction files in this project.",
				Rows:  projRows[p],
			})
			secNum++
		}
	}

	var own []OwnRow
	for _, oi := range out.Instructions {
		if oi.Kept {
			continue
		}
		note := "Separate file"
		if oi.Blocked != "" {
			note = oi.Blocked
		}
		own = append(own, OwnRow{
			Agent: ShortHarnessName(oi.Kind),
			Href:  "/instructions#outside",
			Shown: oi.Shown,
			Note:  note,
			Icon:  AgentMarkSVGWithBase(in.Base, oi.Kind),
		})
	}

	shownCount := 0
	for _, sec := range sections {
		shownCount += len(sec.Rows)
	}
	page.Totals = Plural(shownCount, "file", "files")
	return InstructionsPage{
		Page: page,
		V: InstructionsList{
			Sections: sections,
			OwnNum:   "§",
			Own:      own,
		},
	}
}

// BuildInstructionDetailView projects one instruction file into InstructionPage.
func BuildInstructionDetailView(in LocalInput, scope, file string) (InstructionPage, bool) {
	cat := localCatalog(in)
	var found *catalog.InstructionFile
	for i := range cat.Instructions {
		if ScopeURLKey(cat.Instructions[i].Scope) == scope && cat.Instructions[i].FileName == file {
			found = &cat.Instructions[i]
			break
		}
	}
	if found == nil {
		return InstructionPage{}, false
	}
	page := BuildLocalPage(in, "/instructions", found.FileName, scope, false)
	page.IsDetail = true
	page.BackHref = "/instructions"
	page.EditHref = fmt.Sprintf("/instructions/%s/%s/edit", scope, found.FileName)
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, fmt.Sprintf("/instructions/%s/%s", scope, found.FileName))
	}

	raw := string(found.Body.Raw())
	sizeBytes := uint64(len(raw))
	lines := strings.Count(raw, "\n") + 1
	if raw == "" {
		lines = 0
	}
	present := localPresentHarnesses(in.Harnesses)
	place, _ := buildLocalInstructionPlace(in, scope, found.FileName, cat, present)
	memNames := make(map[string]struct{}, len(cat.Memory))
	for _, m := range cat.Memory {
		memNames[m.Name] = struct{}{}
	}

	return InstructionPage{
		Page: page,
		V: InstructionDetail{
			DOM:         InstructionDOM(scope, found.FileName),
			Path:        ShortenHome(in.HomeDir, found.Path),
			BodyHTML:    RenderMarkdownWithBase(raw, memNames, page.Base),
			RawMarkdown: raw,
			Risk:        RiskOf(found.Flags),
			SizeSummary: fmt.Sprintf("%s · %s", HumanDecimalBytes(sizeBytes), Plural(lines, "line", "lines")),
			SizeWarn:    sizeBytes >= 16000,
			Place:       place,
		},
	}, true
}

// ---------------------------------------------------------------- Memory

func memoryKindLabel(k catalog.MemoryKind) (string, string) {
	if k == nil {
		return "untyped", "kind-untyped"
	}
	lbl := k.Label()
	switch k.(type) {
	case catalog.MemoryKindUser:
		return lbl, "kind-user"
	case catalog.MemoryKindFeedback:
		return lbl, "kind-feedback"
	case catalog.MemoryKindProject:
		return lbl, "kind-project"
	case catalog.MemoryKindReference:
		return lbl, "kind-reference"
	case catalog.MemoryKindUnknown:
		return lbl, "kind-untyped"
	default:
		return lbl, "kind-untyped"
	}
}

// BuildMemoryView projects local snapshot inputs into MemoryPage.
func BuildMemoryView(in LocalInput, query MemoryQuery) MemoryPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/memory", "Memory", query.Scope, true)
	scope := page.Scope
	q := strings.TrimSpace(query.Q)
	ql := strings.ToLower(q)
	if agentSlug, ok := ParseAgentScope(scope); ok {
		if ws, found := FindWorkspaceBySlug(cat.Workspaces, agentSlug); found {
			memFiles := WorkspaceMemoryFiles(ws)
			notes := make([]AgentScopeMemoryNote, 0, len(memFiles))
			for _, f := range memFiles {
				raw := string(f.Body.Raw())
				if ql != "" && !strings.Contains(strings.ToLower(f.RelPath+" "+f.Name+" "+raw), ql) {
					continue
				}
				catLabel := "Core memory"
				if f.Kind == coreagents.FileKindChannel {
					catLabel = "Channel memory"
				}
				notes = append(notes, AgentScopeMemoryNote{
					RelPath:   f.RelPath,
					Name:      f.Name,
					Category:  catLabel,
					SizeLabel: HumanDecimalBytes(uint64(len(raw))),
					Href:      AgentFileHref(string(agentSlug), f.RelPath),
					BodyHTML:  RenderMarkdownWithBase(raw, nil, page.Base),
					Risk:      RiskOf(f.Flags),
				})
			}
			badge, _, _ := AgentSyncBadgeOf(nil, len(WorkspaceAllFiles(ws)), nil)
			page.Totals = Plural(len(memFiles), "note", "notes")
			return MemoryPage{
				Page: page,
				V: MemoryList{
					Q:     q,
					Total: len(memFiles),
					AgentScope: &AgentScopeMemoryView{
						Slug:        string(agentSlug),
						DisplayName: ws.Config.EffectiveDisplayName(),
						Provider:    ws.Config.Provider.DisplayName(),
						ModeLabel:   "Synced backup (read-only)",
						Sync:        badge,
						DetailHref:  "/agents/" + string(agentSlug),
						Icon:        AgentProviderIcon(ws.Config.Provider),
						Total:       len(memFiles),
						Notes:       notes,
					},
					IsFiltered: q != "",
				},
			}
		}
	}
	hostFilter := strings.TrimSpace(query.Host)
	kindFilter := strings.TrimSpace(query.Kind)

	hostSet := make(map[string]struct{})
	var rows []MemoryRow
	total := 0

	for _, mp := range cat.Memory {
		sKey := ScopeURLKey(mp.Scope)
		if scope == "global" && !mp.Scope.IsGlobal() {
			continue
		}
		if scope != "global" && sKey != scope {
			continue
		}
		total++
		if mp.Host != "" && mp.Host != "all" {
			hostSet[mp.Host] = struct{}{}
		}
		kindLbl, kindCls := memoryKindLabel(mp.Kind)
		if hostFilter != "" && hostFilter != "all" && mp.Host != hostFilter {
			continue
		}
		if kindFilter != "" && kindFilter != "all" && kindLbl != kindFilter {
			continue
		}
		if ql != "" {
			hay := strings.ToLower(mp.Name + " " + mp.Description + " " + string(mp.Body.Raw()))
			if !strings.Contains(hay, ql) {
				continue
			}
		}
		var srcMark *AgentMark
		if mp.KeptBy != nil {
			srcMark = &AgentMark{
				Icon:  AgentMarkSVGWithBase(in.Base, *mp.KeptBy),
				Label: ShortHarnessName(*mp.KeptBy),
			}
		}
		hostDisp := ""
		if mp.Host != "" && mp.Host != "all" {
			hostDisp = mp.Host
		}
		href := "/memory/" + mp.Name
		if !mp.Scope.IsGlobal() {
			href = fmt.Sprintf("/memory/%s?scope=%s", mp.Name, url.QueryEscape(sKey))
		}
		rows = append(rows, MemoryRow{
			Name:        mp.Name,
			File:        mp.File,
			Href:        href,
			Description: mp.Description,
			Source:      srcMark,
			Risk:        RiskOf(mp.Flags),
			Host:        hostDisp,
			Kind:        kindLbl,
			KindClass:   kindCls,
		})
	}

	hostNames := make([]string, 0, len(hostSet))
	for h := range hostSet {
		hostNames = append(hostNames, h)
	}
	sort.Strings(hostNames)
	hosts := []Choice{{Value: "", Label: "All hosts", Checked: hostFilter == "" || hostFilter == "all"}}
	for _, h := range hostNames {
		hosts = append(hosts, Choice{Value: h, Label: h, Checked: hostFilter == h})
	}
	kindChoices := []Choice{
		{Value: "", Label: "All", Checked: kindFilter == "" || kindFilter == "all"},
		{Value: "user", Label: "User", Checked: kindFilter == "user"},
		{Value: "feedback", Label: "Feedback", Checked: kindFilter == "feedback"},
		{Value: "project", Label: "Project", Checked: kindFilter == "project"},
		{Value: "reference", Label: "Reference", Checked: kindFilter == "reference"},
	}

	var outsideGroups []OutsideNoteGroup
	importable := 0
	for _, pg := range out.ProjectNotes {
		if pg.Kept {
			continue
		}
		if scope != "global" && pg.Project != scope {
			continue
		}
		gRows := make([]OutsideNoteRow, 0, len(pg.Files))
		for _, f := range pg.Files {
			importable++
			gRows = append(gRows, OutsideNoteRow{
				File:  f,
				State: "new",
				Label: "new",
				Key:   pg.Project + "/" + f,
			})
		}
		if len(gRows) > 0 {
			folder := pg.Shown
			if folder == "" {
				folder = ShortenHome(in.HomeDir, pg.Dir)
			}
			outsideGroups = append(outsideGroups, OutsideNoteGroup{
				Project: pg.Project,
				Folder:  folder,
				Rows:    gRows,
			})
		}
	}

	var dream DreamView
	if in.Dream != nil {
		dream = *in.Dream
	}

	proj := ""
	if scope != "global" {
		proj = scope
	}
	page.Totals = Plural(total, "note", "notes")
	return MemoryPage{
		Page: page,
		V: MemoryList{
			Q:          q,
			Project:    proj,
			Total:      total,
			Hosts:      hosts,
			Kinds:      kindChoices,
			Rows:       rows,
			IsFiltered: q != "" || (hostFilter != "" && hostFilter != "all") || (kindFilter != "" && kindFilter != "all"),
		},
		Dream: dream,
		Outside: OutsideMemoryView{
			Project:    proj,
			Importable: importable,
			Groups:     outsideGroups,
		},
	}
}

// BuildMemoryPageView projects one memory note into MemoryDetailPage.
func BuildMemoryPageView(in LocalInput, name string) (MemoryDetailPage, bool) {
	cat := localCatalog(in)
	var found *catalog.MemoryPage
	memNames := make(map[string]struct{}, len(cat.Memory))
	for i := range cat.Memory {
		memNames[cat.Memory[i].Name] = struct{}{}
		if cat.Memory[i].Name == name && found == nil {
			found = &cat.Memory[i]
		}
	}
	if found == nil {
		return MemoryDetailPage{}, false
	}
	page := BuildLocalPage(in, "/memory", found.Name, ScopeURLKey(found.Scope), false)
	page.IsDetail = true
	page.BackHref = "/memory"
	page.EditHref = "/memory/" + found.Name + "/edit"
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, "/memory/"+found.Name)
	}

	raw := string(found.Body.Raw())
	_, _, bodyText, splitErr := catalog.SplitFrontmatter(raw)
	if splitErr != nil {
		bodyText = raw
	}
	bodyHTML := RenderMarkdownWithBase(bodyText, memNames, page.Base)
	kindLbl, kindCls := memoryKindLabel(found.Kind)

	var srcMark *AgentMark
	if found.KeptBy != nil {
		srcMark = &AgentMark{
			Icon:  AgentMarkSVGWithBase(in.Base, *found.KeptBy),
			Label: ShortHarnessName(*found.KeptBy),
		}
	}
	links := make([]LinkRow, 0, len(found.Links))
	for _, target := range found.Links {
		_, exists := memNames[target]
		links = append(links, LinkRow{Name: target, Exists: exists})
	}
	var backlinks []string
	for _, other := range cat.Memory {
		if other.Name == found.Name {
			continue
		}
		if slices.Contains(other.Links, found.Name) {
			backlinks = append(backlinks, other.Name)
		}
	}
	sort.Strings(backlinks)

	return MemoryDetailPage{
		Page: page,
		V: MemoryDetail{
			Name:        found.Name,
			File:        found.File,
			CopySlug:    found.Name + "-copy",
			Description: found.Description,
			BodyHTML:    bodyHTML,
			RawMarkdown: raw,
			Risk:        RiskOf(found.Flags),
			Source:      srcMark,
			Kind:        kindLbl,
			KindClass:   kindCls,
			Host:        found.Host,
			Path:        ShortenHome(in.HomeDir, found.Path),
			Links:       links,
			Backlinks:   backlinks,
		},
	}, true
}

// ---------------------------------------------------------------- Hooks

// BuildHooksView projects local snapshot inputs into HooksPage.
func BuildHooksView(in LocalInput, scope, openKey string) HooksPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/hooks", "Hooks", scope, true)

	rows := make([]MixtapeHookRow, 0, len(cat.Hooks))
	for _, h := range cat.Hooks {
		sKey := ScopeURLKey(h.Scope)
		scopeLbl := sKey
		if h.Scope.IsGlobal() {
			scopeLbl = "Global"
		}
		timeout := ""
		if h.Manifest.Timeout != nil {
			timeout = fmt.Sprintf("%ds", *h.Manifest.Timeout)
		}
		scriptPreview := ""
		if h.ScriptPreview != nil {
			scriptPreview = *h.ScriptPreview
		}
		run := h.Manifest.Run
		if run == "" && h.ScriptLine != nil {
			run = *h.ScriptLine
		}
		matcher := ""
		if h.Manifest.Matcher != nil {
			matcher = *h.Manifest.Matcher
		}
		harnessesLbl := HookHarnessesDefaultLabel(h.Manifest)
		if len(h.Manifest.Harnesses) > 0 {
			harnessesLbl = JoinNames(h.Manifest.Harnesses)
		}
		machinesLbl := "All machines"
		if len(h.Manifest.Machines) > 0 {
			machinesLbl = strings.Join(h.Manifest.Machines, ", ")
		}
		enabled := h.Manifest.Enabled && !localHookDisabledByOverride(in.Overrides, h.Name.String())
		rows = append(rows, MixtapeHookRow{
			Name:          h.Name.String(),
			ScopeKey:      sKey,
			ScopeLabel:    scopeLbl,
			Description:   h.Manifest.Description,
			IsCustom:      h.Manifest.IsCustom(),
			Event:         HookWhenLabel(h.Manifest),
			Matcher:       matcher,
			Run:           run,
			Timeout:       timeout,
			Harnesses:     harnessesLbl,
			Machines:      machinesLbl,
			Path:          ShortenHome(in.HomeDir, h.Path),
			ScriptPreview: scriptPreview,
			Enabled:       enabled,
			OK:            h.ScriptPresent,
			Risk:          RiskOf(h.Flags),
		})
	}

	outsideRows := make([]FoundHookRow, 0, len(out.Hooks))
	importable := 0
	for _, oh := range out.Hooks {
		if oh.Kept {
			continue
		}
		ev := oh.Event
		if oh.Matcher != nil && *oh.Matcher != "" {
			ev += " · " + *oh.Matcher
		}
		timeout := ""
		if oh.Timeout != nil && *oh.Timeout > 0 {
			timeout = fmt.Sprintf("%ds", *oh.Timeout)
		}
		if oh.MixtapeEvent != nil {
			importable++
		}
		outsideRows = append(outsideRows, FoundHookRow{
			Name:       oh.Name,
			Command:    oh.Command,
			Harness:    ShortHarnessName(oh.Kind),
			Icon:       Icon(oh.Kind),
			Event:      ev,
			Config:     ShortenHome(in.HomeDir, oh.Config),
			Timeout:    timeout,
			Key:        oh.Key,
			Importable: oh.MixtapeEvent != nil,
		})
	}

	page.Totals = Plural(len(rows), "hook", "hooks")
	return HooksPage{
		Page: page,
		V: Hooks{
			Mixtape: rows,
			OpenKey: openKey,
		},
		Outside: OutsideHooksView{
			Importable: importable,
			Rows:       outsideRows,
		},
	}
}

// ---------------------------------------------------------------- MCP

func mcpFilterModeAndMarks(f *catalog.HarnessFilter) (string, []FormAgentInfo) {
	if f == nil {
		return "all", nil
	}
	switch v := f.Value.(type) {
	case catalog.HarnessFilterOnly:
		marks := make([]FormAgentInfo, 0, len(v.Harnesses))
		for _, k := range v.Harnesses {
			marks = append(marks, FormAgentInfo{ID: k.ID(), Name: k.DisplayName(), Icon: Icon(k)})
		}
		return "only", marks
	case catalog.HarnessFilterExcept:
		marks := make([]FormAgentInfo, 0, len(v.Harnesses))
		for _, k := range v.Harnesses {
			marks = append(marks, FormAgentInfo{ID: k.ID(), Name: k.DisplayName(), Icon: Icon(k)})
		}
		return "except", marks
	default:
		return "all", nil
	}
}

// BuildMCPView projects local snapshot inputs into MCPPage.
// LocalMode NEVER inspects the Hub keystore, so secrets are projected by name only
// and rendered by mcp.html with calm "Encrypted on Hub" text (never red "Not set").
func BuildMCPView(in LocalInput) MCPPage {
	cat := localCatalog(in)
	out := localOutside(in)
	page := BuildLocalPage(in, "/mcp", "MCP", "global", false)
	totalServers := len(cat.MCPServers) + len(cat.MCPGateway)
	page.Totals = Plural(totalServers, "server", "servers")

	keyUsedBy := make(map[string][]string)
	for _, gs := range cat.MCPGateway {
		for _, kn := range GatewayServerSecretNames(gs) {
			keyUsedBy[kn] = append(keyUsedBy[kn], gs.Name.String())
		}
	}
	keyNames := make([]string, 0, len(keyUsedBy))
	for k := range keyUsedBy {
		keyNames = append(keyNames, k)
	}
	sort.Strings(keyNames)
	keys := make([]MCPKeyRow, 0, len(keyNames))
	for _, n := range keyNames {
		sort.Strings(keyUsedBy[n])
		keyUsedBy[n] = slices.Compact(keyUsedBy[n])
		keys = append(keys, MCPKeyRow{Name: n, Set: true, UsedBy: keyUsedBy[n]})
	}

	localRows := make([]MCPLocalServerRow, 0, len(cat.MCPServers))
	for _, srv := range cat.MCPServers {
		desc := ""
		if srv.Description != nil {
			desc = *srv.Description
		}
		runs := srv.Command
		if len(srv.Args) > 0 {
			runs += " " + strings.Join(srv.Args, " ")
		}
		envPairs := make([]FactPair, 0, len(srv.Env))
		for k, v := range srv.Env {
			envPairs = append(envPairs, FactPair{Key: k, Value: fmt.Sprintf("%q", v)})
		}
		sort.Slice(envPairs, func(i, j int) bool { return envPairs[i].Key < envPairs[j].Key })
		mode, marks := mcpFilterModeAndMarks(srv.Harnesses)
		machines := "All machines"
		if len(srv.Machines) > 0 {
			ms := make([]string, 0, len(srv.Machines))
			for m := range srv.Machines {
				ms = append(ms, m)
			}
			sort.Strings(ms)
			machines = strings.Join(ms, ", ")
		}
		localRows = append(localRows, MCPLocalServerRow{
			Name:        srv.Name.String(),
			Description: desc,
			Mode:        mode,
			Marks:       marks,
			Runs:        runs,
			Env:         envPairs,
			Needs:       strings.Join(srv.Requires, ", "),
			Machines:    machines,
		})
	}

	gwRows := make([]MCPGatewayServerRow, 0, len(cat.MCPGateway))
	for _, gs := range cat.MCPGateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		kindLabel := "Remote"
		kindIcon := IconKindRemote
		runs := ""
		var envPairs []FactPair
		isOAuth := false
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindLabel = "Hub"
			kindIcon = IconKindHub
			runs = k.Command
			if len(k.Args) > 0 {
				runs += " " + strings.Join(k.Args, " ")
			}
			for ek, ev := range k.Env {
				switch v := ev.(type) {
				case catalog.EnvPlain:
					envPairs = append(envPairs, FactPair{Key: ek, Value: fmt.Sprintf("%q", v.Value)})
				case catalog.EnvSecret:
					envPairs = append(envPairs, FactPair{Key: ek, Value: "{secret:" + v.KeyName + "}"})
				}
			}
			sort.Slice(envPairs, func(i, j int) bool { return envPairs[i].Key < envPairs[j].Key })
		case catalog.GatewayRemote:
			runs = k.URL
			isOAuth = k.OAuth != nil
		}
		secNames := GatewayServerSecretNames(gs)
		secRefs := make([]MCPKeyRef, 0, len(secNames))
		for _, sn := range secNames {
			secRefs = append(secRefs, MCPKeyRef{Name: sn, Set: true})
		}
		mode, marks := mcpFilterModeAndMarks(gs.Harnesses)
		machines := "All machines"
		if len(gs.Machines) > 0 {
			ms := make([]string, 0, len(gs.Machines))
			for m := range gs.Machines {
				ms = append(ms, m)
			}
			sort.Strings(ms)
			machines = strings.Join(ms, ", ")
		}
		toolsLabel := "All tools"
		if len(gs.Tools) > 0 {
			ts := make([]string, 0, len(gs.Tools))
			for t := range gs.Tools {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			toolsLabel = strings.Join(ts, ", ")
		}
		gwRows = append(gwRows, MCPGatewayServerRow{
			Name:        gs.Name.String(),
			Description: desc,
			Kind:        kindLabel,
			KindIcon:    kindIcon,
			Mode:        mode,
			Marks:       marks,
			Runs:        runs,
			Env:         envPairs,
			Keys:        secRefs,
			Tools:       toolsLabel,
			HealthClass: "muted",
			HealthLabel: "Checked on Hub",
			Machines:    machines,
			IsOAuth:     isOAuth,
		})
	}

	inMixtapeNames := make(map[string]bool, len(cat.MCPServers)+len(cat.MCPGateway))
	for _, s := range cat.MCPServers {
		inMixtapeNames[s.Name.String()] = true
	}
	for _, g := range cat.MCPGateway {
		inMixtapeNames[g.Name.String()] = true
	}

	outsideRows := make([]MCPOutsideRow, 0, len(out.MCP))
	for _, om := range out.MCP {
		if om.Kept {
			continue
		}
		shortFile := ShortenHome(in.HomeDir, om.File)
		if shortFile != "" && shortFile != "~" && !strings.HasPrefix(shortFile, "~/") && !filepath.IsAbs(shortFile) {
			shortFile = "~/" + shortFile
		}
		envNames := slices.Clone(om.SecretKeys)
		if len(envNames) == 0 && len(om.Env) > 0 {
			for k := range om.Env {
				envNames = append(envNames, k)
			}
		}
		sort.Strings(envNames)
		envNames = slices.Compact(envNames)
		outsideRows = append(outsideRows, MCPOutsideRow{
			Name:          om.Name,
			Agent:         FormAgentInfo{ID: om.Kind.ID(), Name: om.Kind.DisplayName(), Icon: Icon(om.Kind)},
			Machine:       localHubDisplay(in),
			File:          shortFile,
			Transport:     om.Transport.Label(),
			Shown:         om.Shown,
			IsRemote:      om.Remote,
			AlsoInMixtape: inMixtapeNames[om.Name],
			Keyed:         om.KeyHeld,
			EnvNames:      envNames,
			Key:           om.Key,
		})
	}

	return MCPPage{
		Page: page,
		V: MCPView{
			Keys:           keys,
			Servers:        localRows,
			Gateway:        gwRows,
			Outside:        outsideRows,
			StOK:           IconStOK,
			StSkipped:      IconStSkipped,
			StWarn:         IconStWarn,
			StWait:         IconStWait,
			StOff:          IconStOff,
			UnifiedGateway: cat.MCPGatewayMode == catalog.GatewayModeUnified,
			KLocal:         IconKindLocal,
			HubReach:       "Runs on the hub",
			Key:            IconKey,
			AllAgents:      AllAgentsMarkSVGWithBase(in.Base),
		},
	}
}

// ---------------------------------------------------------------- Artifacts

type mirroredSiteSummary struct {
	slug    artifacts.SiteSlug
	live    *artifacts.VersionManifest
	preview *artifacts.VersionManifest
	vers    []*artifacts.VersionManifest
}

func readMirrorSlotVersion(siteDir, slot string) (artifacts.VersionNo, bool) {
	linkPath := filepath.Join(siteDir, slot)
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return 0, false
	}
	target, err := os.Readlink(linkPath)
	if err != nil || !strings.HasPrefix(target, "v") || strings.ContainsAny(target, `/\`) {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(target, "v"), 10, 32)
	if err != nil || n == 0 {
		return 0, false
	}
	return artifacts.NewVersionNo(uint32(n))
}

func inspectMirroredSite(mirror *store.ArtifactMirror, slug artifacts.SiteSlug) (*mirroredSiteSummary, bool) {
	if mirror == nil {
		return nil, false
	}
	sDir := filepath.Join(mirror.Root(), slug.String())
	fi, err := os.Lstat(sDir)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, false
	}
	entries, err := os.ReadDir(sDir)
	if err != nil {
		return nil, false
	}
	var verNums []uint32
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "v") || len(name) < 2 {
			continue
		}
		n, pErr := strconv.ParseUint(name[1:], 10, 32)
		if pErr != nil || n == 0 {
			continue
		}
		verNums = append(verNums, uint32(n))
	}
	sort.Slice(verNums, func(i, j int) bool { return verNums[i] > verNums[j] })

	sum := &mirroredSiteSummary{slug: slug}
	byVer := make(map[uint32]*artifacts.VersionManifest, len(verNums))
	for _, n := range verNums {
		vn, ok := artifacts.NewVersionNo(n)
		if !ok {
			continue
		}
		m, mErr := mirror.Manifest(slug, vn)
		if mErr != nil || m == nil {
			continue
		}
		byVer[n] = m
		sum.vers = append(sum.vers, m)
	}
	if len(sum.vers) == 0 {
		return nil, false
	}
	if lv, ok := readMirrorSlotVersion(sDir, "live"); ok {
		sum.live = byVer[lv.Get()]
	}
	if pv, ok := readMirrorSlotVersion(sDir, "preview"); ok {
		sum.preview = byVer[pv.Get()]
	}
	return sum, true
}

func listMirroredArtifacts(mirror *store.ArtifactMirror) []*mirroredSiteSummary {
	if mirror == nil {
		return nil
	}
	entries, err := os.ReadDir(mirror.Root())
	if err != nil {
		return nil
	}
	var sites []*mirroredSiteSummary
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !e.IsDir() {
			continue
		}
		slug, sErr := artifacts.NewSiteSlug(name)
		if sErr != nil {
			continue
		}
		if sum, ok := inspectMirroredSite(mirror, slug); ok {
			sites = append(sites, sum)
		}
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].slug < sites[j].slug })
	return sites
}

// BuildArtifactsView projects mirrored local artifacts into ArtifactsPage.
func BuildArtifactsView(in LocalInput) ArtifactsPage {
	page := BuildLocalPage(in, "/artifacts", "Artifacts", "global", false)
	sites := listMirroredArtifacts(in.ArtifactMirror)

	rows := make([]ArtifactListRow, 0, len(sites))
	for _, s := range sites {
		latest := s.vers[0]
		live := "draft"
		if s.live != nil {
			live = "v" + s.live.Version.String()
		}
		updatedAt := latest.At
		if s.live != nil && s.live.At > updatedAt {
			updatedAt = s.live.At
		}
		rows = append(rows, ArtifactListRow{
			Href:    "/artifacts/" + s.slug.String(),
			Title:   s.slug.String(),
			Slug:    s.slug.String(),
			Live:    live,
			Updated: FormatDay(updatedAt),
			Vis:     "mirrored",
		})
	}
	page.Totals = Plural(len(rows), "artifact", "artifacts")
	return ArtifactsPage{
		Page: page,
		Filters: []ArtifactFilterLink{
			{Href: "/artifacts", Label: "All", Active: true},
		},
		EmptyLine: "No artifacts mirrored locally yet.",
		Rows:      rows,
	}
}

func artifactPreviewURL(artifactOrigin string, slug artifacts.SiteSlug, ver artifacts.VersionNo, filePath string) string {
	origin := NormalizeHubOrigin(artifactOrigin)
	if origin == "" {
		return ""
	}
	rel := fmt.Sprintf("/a/%s/v/%d/", url.PathEscape(slug.String()), ver.Get())
	if filePath != "" {
		parts := strings.Split(filePath, "/")
		escaped := make([]string, len(parts))
		for i, seg := range parts {
			escaped[i] = url.PathEscape(seg)
		}
		rel += strings.Join(escaped, "/")
	}
	return origin + rel
}

func artifactHubURL(hubOrigin string, slug artifacts.SiteSlug, ver artifacts.VersionNo, isLive bool, filePath string) string {
	origin := NormalizeHubOrigin(hubOrigin)
	if origin == "" {
		return ""
	}
	siteRef := slug.String()
	if !isLive {
		siteRef = fmt.Sprintf("%s--v%d", slug.String(), ver.Get())
	}
	rel := fmt.Sprintf("/a/%s/", url.PathEscape(siteRef))
	if filePath != "" {
		parts := strings.Split(filePath, "/")
		escaped := make([]string, len(parts))
		for i, seg := range parts {
			escaped[i] = url.PathEscape(seg)
		}
		rel += strings.Join(escaped, "/")
	}
	return origin + rel
}

// BuildArtifactDetailView projects one mirrored artifact into ArtifactPage.
// FrameSrc points to in.ArtifactOrigin for offline sandboxed iframe previews,
// while OpenHref and file links point to in.HubOrigin (/a/...) when configured
// (and remain empty when unpaired so LocalMode never emits dead target="_blank"
// ArtifactOrigin links).
func BuildArtifactDetailView(in LocalInput, slug artifacts.SiteSlug, tab string, ver uint32) (ArtifactPage, bool) {
	sum, ok := inspectMirroredSite(in.ArtifactMirror, slug)
	if !ok {
		return ArtifactPage{}, false
	}
	if tab == "" {
		tab = "preview"
	}
	switch tab {
	case "preview", "versions", "files":
	default:
		tab = "preview"
	}

	var chosen *artifacts.VersionManifest
	if ver > 0 {
		for _, m := range sum.vers {
			if m.Version.Get() == ver {
				chosen = m
				break
			}
		}
	}
	if chosen == nil {
		if sum.live != nil {
			chosen = sum.live
		} else {
			chosen = sum.vers[0]
		}
	}

	page := BuildLocalPage(in, "/artifacts", slug.String(), "global", false)
	page.IsDetail = true
	page.BackHref = "/artifacts"
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, "/artifacts/"+slug.String())
	}

	versions := make([]ArtifactVersionRow, 0, len(sum.vers))
	for _, m := range sum.vers {
		var totalSize uint64
		for _, fe := range m.Files {
			totalSize += fe.Size
		}
		versions = append(versions, ArtifactVersionRow{
			N:        int(m.Version.Get()),
			Selected: m.Version == chosen.Version,
			Live:     sum.live != nil && sum.live.Version == m.Version,
			Preview:  sum.preview != nil && sum.preview.Version == m.Version,
			Href:     fmt.Sprintf("/artifacts/%s?v=%d", slug.String(), m.Version.Get()),
			Message:  m.Message,
			By:       m.By.Words(),
			At:       FormatDay(m.At),
			Files:    len(m.Files),
			Size:     HumanBytes(totalSize),
		})
	}

	isLive := sum.live != nil && chosen.Version == sum.live.Version
	filePaths := make([]string, 0, len(chosen.Files))
	for fp := range chosen.Files {
		filePaths = append(filePaths, fp.String())
	}
	sort.Strings(filePaths)
	files := make([]ArtifactFileRow, 0, len(filePaths))
	for _, p := range filePaths {
		fp, fpErr := artifacts.NewFilePath(p)
		if fpErr != nil {
			continue
		}
		fe := chosen.Files[fp]
		files = append(files, ArtifactFileRow{
			Href: artifactHubURL(in.HubOrigin, slug, chosen.Version, isLive, p),
			Path: p,
			MIME: fe.MIME,
			Size: HumanBytes(fe.Size),
		})
	}

	frameSrc := artifactPreviewURL(in.ArtifactOrigin, slug, chosen.Version, "")
	openHref := artifactHubURL(in.HubOrigin, slug, chosen.Version, isLive, "")
	tabs := []ArtifactFilterLink{
		{Href: fmt.Sprintf("/artifacts/%s?tab=preview&v=%d", slug.String(), chosen.Version.Get()), Label: "Preview", Active: tab == "preview"},
		{Href: fmt.Sprintf("/artifacts/%s?tab=versions&v=%d", slug.String(), chosen.Version.Get()), Label: "Versions", Active: tab == "versions"},
		{Href: fmt.Sprintf("/artifacts/%s?tab=files&v=%d", slug.String(), chosen.Version.Get()), Label: "Files", Active: tab == "files"},
	}

	return ArtifactPage{
		Page:       page,
		Title:      slug.String(),
		Slug:       slug.String(),
		Vis:        "mirrored",
		OpenHref:   openHref,
		ExportHref: "/artifacts/" + slug.String() + "/export.zip",
		Tab:        tab,
		Tabs:       tabs,
		Shown:      int(chosen.Version.Get()),
		FrameSrc:   frameSrc,
		Versions:   versions,
		Files:      files,
	}, true
}

// ---------------------------------------------------------------- Subagents

// BuildSubagentsView projects local snapshot inputs into SubagentsPage.
func BuildSubagentsView(in LocalInput) SubagentsPage {
	out := localOutside(in)
	page := BuildLocalPage(in, "/subagents", "Subagents", "global", false)

	stored := make([]StoredSubagentRow, 0, len(in.Subagents))
	for _, sa := range in.Subagents {
		row := StoredSubagentRow{Name: sa.Name}
		if sa.Header != nil {
			row.Description = sa.Header.Description
		}
		if sa.Problem != nil {
			row.Problem = *sa.Problem
		}
		stored = append(stored, row)
	}

	outside := make([]OutsideSubagentRow, 0, len(out.Subagents))
	importable := 0
	for _, oa := range out.Subagents {
		if oa.Kept {
			continue
		}
		st := "new"
		note := ""
		switch oa.State.Kind {
		case store.SubagentStateNew:
			st = "new"
			importable++
		case store.SubagentStateSame:
			st = "same"
		case store.SubagentStateDiffers:
			st = "differs"
			importable++
		case store.SubagentStateBlocked:
			st = "blocked"
			note = oa.State.Reason
		}
		outside = append(outside, OutsideSubagentRow{
			Name:        oa.Name,
			Agent:       ShortHarnessName(oa.Kind),
			Icon:        Icon(oa.Kind),
			Shown:       oa.Shown,
			Description: oa.Description,
			State:       st,
			Note:        note,
			Key:         oa.Key,
		})
	}

	page.Totals = Plural(len(stored), "subagent", "subagents")
	return SubagentsPage{
		Page: page,
		V: SubagentsList{
			Stored:     stored,
			Outside:    outside,
			Importable: importable,
		},
	}
}

// BuildSubagentDetailView projects one stored subagent into SubagentPage.
func BuildSubagentDetailView(in LocalInput, name kernel.Slug) (SubagentPage, bool) {
	var found *store.StoredSubagent
	for i := range in.Subagents {
		if in.Subagents[i].Name == name.String() {
			found = &in.Subagents[i]
			break
		}
	}
	if found == nil {
		return SubagentPage{}, false
	}
	page := BuildLocalPage(in, "/subagents", found.Name, "global", false)
	page.IsDetail = true
	page.BackHref = "/subagents"
	page.EditHref = "/subagents/" + found.Name + "/edit"
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, "/subagents/"+found.Name)
	}

	detail := SubagentDetail{
		Name: found.Name,
		File: found.File,
	}
	if found.Problem != nil {
		detail.Problem = *found.Problem
	} else if found.Header != nil {
		detail.Description = found.Header.Description
		for _, f := range found.Header.Fields {
			detail.Fields = append(detail.Fields, FactPair{Key: f[0], Value: f[1]})
		}
		detail.BodyHTML = RenderMarkdownWithBase(found.Body, nil, page.Base)
	}
	return SubagentPage{
		Page: page,
		V:    detail,
	}, true
}

// ---------------------------------------------------------------- Agents (Phase 1C)

// BuildAgentsView projects local read-only agent workspaces into AgentsPage.
func BuildAgentsView(in LocalInput) AgentsPage {
	cat := localCatalog(in)
	page := BuildLocalPage(in, "/agents", "Agents", "global", false)

	rows := make([]AgentRow, 0, len(cat.Workspaces))
	syncedCount := 0
	attentionCount := 0
	for i := range cat.Workspaces {
		ws := &cat.Workspaces[i]
		files := WorkspaceAllFiles(ws)
		hasInstr, notes, skills, routines, mcp := WorkspaceInventoryCounts(ws)
		conflictCount := 0
		if in.AgentConflictCounts != nil {
			conflictCount = in.AgentConflictCounts[ws.Config.Slug]
		}
		badge, lastTxt, errTxt := AgentSyncBadgeOf(nil, len(files), nil)
		if conflictCount > 0 {
			badge = AgentSyncBadge{
				State:  "conflict",
				LED:    "conflict",
				Label:  "Conflict",
				Detail: Plural(conflictCount, "conflict", "conflicts"),
			}
		} else if ws.Config.Paused {
			badge = AgentSyncBadge{State: "paused", LED: "locked", Label: "Paused", Detail: "Source paused"}
		}
		switch badge.State {
		case "synced":
			syncedCount++
		case "error", "conflict":
			attentionCount++
		}
		avatarHref, hasAvatar := AgentAvatarHref(ws.Config)
		rows = append(rows, AgentRow{
			Slug:          string(ws.Config.Slug),
			DisplayName:   ws.Config.EffectiveDisplayName(),
			Provider:      ws.Config.Provider.DisplayName(),
			ProviderID:    ws.Config.Provider.ID(),
			ModeLabel:     AgentModeLabel(ws.Config.Mode),
			IsTwoWay:      ws.Config.Mode == coreagents.SyncModeTwoWay,
			ConflictCount: conflictCount,
			Route:         AgentRouteSummary(ws.Config),
			Machine:       ws.Config.Machine,
			Paused:        ws.Config.Paused,
			MigratedTo:    ws.Config.MigratedTo,
			Sync:          badge,
			LastSyncText:  lastTxt,
			FileCount:     len(files),
			MemoryCount:   notes,
			SkillCount:    skills,
			ChannelCount:  len(ws.Channels),
			RoutineCount:  routines,
			MCPCount:      mcp,
			FlagCount:     len(ws.Flags),
			InventoryText: FormatAgentInventoryCounts(hasInstr, notes, skills, routines, mcp),
			ErrorText:     errTxt,
			Href:          "/agents/" + string(ws.Config.Slug),
			HasAvatar:     hasAvatar,
			AvatarIsBloub: AgentAvatarIsBloub(ws.Config),
			AvatarHref:    avatarHref,
			Icon:          AgentProviderIcon(ws.Config.Provider),
		})
	}

	page.Totals = fmt.Sprintf("%d connected", len(rows))
	return AgentsPage{
		Page: page,
		V: AgentsListView{
			Rows:           rows,
			TotalCount:     len(rows),
			SyncedCount:    syncedCount,
			AttentionCount: attentionCount,
			ConnectHref:    "/agents?connect=1#connect-agent",
			CancelHref:     "/agents",
			CLISnippet:     AgentCLISyncSnippet("openbot-ops", coreagents.ProviderOpenBot),
			Icon:           IconPersistentAgent,
			SubagentIcon:   SectionIcon("Subagents"),
		},
	}
}

// ReadAgentAvatar resolves the authenticated per-agent avatar bytes and exact
// Content-Type for ws:
//   - When ws.Config.AvatarFile != "" (validated avatar.png/avatar.jpg/avatar.webp):
//     opens the workspace dir via safefs.OpenRootNoSymlinkAncestors, reads capped
//     to coreagents.MaxAvatarBytes, and validates strict raster bytes via
//     coreagents.DetectRasterAvatarMIME (never serving SVG or symlinks from disk).
//   - Else when ws.Config.AvatarColor != "" (strictly validated #rrggbb):
//     renders a deterministic original image/svg+xml avatar using ONLY the
//     validated hex color and bounded integer indices derived from AvatarVariant.
//   - Else: returns os.ErrNotExist.
func ReadAgentAvatar(knowledgeDir string, ws *coreagents.WorkspaceView) (data []byte, contentType string, isSVG bool, err error) {
	if ws == nil {
		return nil, "", false, os.ErrNotExist
	}
	if ws.Config.AvatarFile != "" {
		if err = coreagents.ValidateAvatarFile(ws.Config.AvatarFile); err != nil {
			return nil, "", false, err
		}
		if knowledgeDir == "" {
			return nil, "", false, os.ErrNotExist
		}
		wsDir := filepath.Join(knowledgeDir, coreagents.WorkspacesDir, string(ws.Config.Slug))
		wsRoot, openErr := safefs.OpenRootNoSymlinkAncestors(wsDir)
		if openErr != nil {
			return nil, "", false, openErr
		}
		defer func() {
			if closeErr := wsRoot.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
		}()
		raw, readErr := wsRoot.ReadFileCapped(ws.Config.AvatarFile, coreagents.MaxAvatarBytes)
		if readErr != nil {
			return nil, "", false, readErr
		}
		mime, mimeErr := coreagents.DetectRasterAvatarMIME(raw)
		if mimeErr != nil {
			return nil, "", false, mimeErr
		}
		return raw, mime, false, nil
	}
	if ws.Config.AvatarColor != "" {
		svgBytes, ok := RenderAgentAvatarSVG(ws.Config.AvatarColor, ws.Config.AvatarVariant)
		if !ok {
			return nil, "", false, errors.New("invalid avatar color")
		}
		return svgBytes, "image/svg+xml; charset=utf-8", true, nil
	}
	return nil, "", false, os.ErrNotExist
}

// ReadAgentWorkspaceMarkdown safely reads an indexed Markdown file inside
// <knowledgeDir>/workspaces/<slug>/<relPath> using ValidateIndexedMarkdownPath
// and safefs.OpenRootNoSymlinkAncestors (strict symlink refusal).
func ReadAgentWorkspaceMarkdown(knowledgeDir string, slug kernel.Slug, relPath string) (content string, err error) {
	if err = coreagents.ValidateIndexedMarkdownPath(relPath); err != nil {
		return "", err
	}
	wsDir := filepath.Join(knowledgeDir, coreagents.WorkspacesDir, string(slug))
	wsRoot, err := safefs.OpenRootNoSymlinkAncestors(wsDir)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := wsRoot.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	data, err := wsRoot.ReadFileCapped(relPath, coreagents.MaxFileBytes)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", fmt.Errorf("file %q is not valid UTF-8 Markdown", relPath)
	}
	return string(data), nil
}

// BuildAgentDetailView projects one backed-up agent workspace into AgentDetailPage.
// Returns (page, found). If fileParam is non-empty and fails ValidateIndexedMarkdownPath
// or does not exist in the workspace, found is false.
func BuildAgentDetailView(in LocalInput, slug kernel.Slug, fileParam string) (AgentDetailPage, bool) {
	return BuildAgentDetailViewWithTab(in, slug, "", fileParam)
}

// BuildAgentDetailViewWithTab projects one backed-up agent workspace into the
// tabbed read-only AgentDetailPage (`?tab=identity|memory|skills|routines|mcp|files&file=...`).
func BuildAgentDetailViewWithTab(in LocalInput, slug kernel.Slug, tabParam, fileParam string) (AgentDetailPage, bool) {
	cat := localCatalog(in)
	ws, ok := FindWorkspaceBySlug(cat.Workspaces, slug)
	if !ok {
		return AgentDetailPage{}, false
	}

	allFiles := WorkspaceAllFiles(ws)
	selectedPath := strings.TrimSpace(fileParam)
	if selectedPath != "" {
		if err := coreagents.ValidateIndexedMarkdownPath(selectedPath); err != nil {
			return AgentDetailPage{}, false
		}
	} else if len(allFiles) > 0 {
		selectedPath = allFiles[0].RelPath
	}
	activeTab := NormalizeAgentTab(tabParam, fileParam)

	var matched *coreagents.WorkspaceFile
	fileRows := make([]AgentFileRow, 0, len(allFiles))
	for i := range allFiles {
		f := &allFiles[i]
		active := f.RelPath == selectedPath
		if active {
			cp := *f
			matched = &cp
		}
		raw := string(f.Body.Raw())
		fileRows = append(fileRows, AgentFileRow{
			RelPath:   f.RelPath,
			Name:      f.Name,
			Kind:      string(f.Kind),
			KindLabel: AgentFileKindLabel(*f),
			SizeLabel: HumanDecimalBytes(uint64(len(raw))),
			Href:      AgentFileHref(string(slug), f.RelPath),
			Active:    active,
			FlagCount: len(f.Flags),
			Risk:      RiskOf(f.Flags),
		})
	}
	if selectedPath != "" && matched == nil {
		return AgentDetailPage{}, false
	}

	page := BuildLocalPage(in, "/agents", ws.Config.EffectiveDisplayName(), "global", false)
	page.IsDetail = true
	page.BackHref = "/agents"
	if page.HubOrigin != "" {
		livePath := "/agents/" + string(slug)
		q := url.Values{}
		if activeTab != "" && activeTab != "identity" {
			q.Set("tab", activeTab)
		}
		if strings.TrimSpace(fileParam) != "" {
			q.Set("file", selectedPath)
		}
		if enc := q.Encode(); enc != "" {
			livePath += "?" + enc
		}
		page.LiveHref = HubURL(page.HubOrigin, livePath)
	}

	var preview *AgentFilePreview
	if matched != nil {
		raw := string(matched.Body.Raw())
		if in.KnowledgeDir != "" {
			diskRaw, rErr := ReadAgentWorkspaceMarkdown(in.KnowledgeDir, slug, matched.RelPath)
			if rErr != nil {
				return AgentDetailPage{}, false
			}
			raw = diskRaw
		}
		bodyWithheld := false
		sizeLabel := ""
		var bodyHTML template.HTML
		if _, hasSec := secret.FirstLine(raw); hasSec {
			bodyWithheld = true
		} else {
			sizeLabel = HumanDecimalBytes(uint64(len(raw)))
			bodyHTML = RenderMarkdownWithBase(raw, nil, page.Base)
		}
		preview = &AgentFilePreview{
			RelPath:      matched.RelPath,
			Name:         matched.Name,
			KindLabel:    AgentFileKindLabel(*matched),
			SizeLabel:    sizeLabel,
			BodyHTML:     bodyHTML,
			BodyWithheld: bodyWithheld,
			Risk:         RiskOf(matched.Flags),
			Href:         AgentFileHref(string(slug), matched.RelPath),
			Path:         ShortenHome(in.HomeDir, matched.Path),
		}
	}

	var readDisk func(relPath string) (string, error)
	if in.KnowledgeDir != "" {
		readDisk = func(relPath string) (string, error) {
			return ReadAgentWorkspaceMarkdown(in.KnowledgeDir, slug, relPath)
		}
	}
	hasInstr, notesCount, skillsCount, routinesCount, mcpCount := WorkspaceInventoryCounts(ws)
	inventoryText := FormatAgentInventoryCounts(hasInstr, notesCount, skillsCount, routinesCount, mcpCount)
	identityDocs, memoryItems, skillItems, skillsDoc, routineItems, mcpDoc := BuildAgentTabContent(ws, readDisk, in.HomeDir, page.Base)
	skillItems = EnrichAgentSkillItems(skillItems, cat.Skills)

	conflictCount := 0
	if in.AgentConflictCounts != nil {
		conflictCount = in.AgentConflictCounts[slug]
	}
	badge, lastTxt, errTxt := AgentSyncBadgeOf(nil, len(allFiles), nil)
	if conflictCount > 0 {
		badge = AgentSyncBadge{
			State:  "conflict",
			LED:    "conflict",
			Label:  "Conflict",
			Detail: Plural(conflictCount, "conflict", "conflicts"),
		}
	} else if ws.Config.Paused {
		badge = AgentSyncBadge{State: "paused", LED: "locked", Label: "Paused", Detail: "Source paused"}
	}
	sublineParts := make([]string, 0, 2)
	if ws.Config.Machine != "" {
		sublineParts = append(sublineParts, ws.Config.Machine)
	}
	if ws.Config.Model != "" {
		sublineParts = append(sublineParts, ws.Config.Model)
	} else if ws.Config.ProviderName != "" {
		sublineParts = append(sublineParts, ws.Config.ProviderName)
	}

	avatarHref, hasAvatar := AgentAvatarHref(ws.Config)

	return AgentDetailPage{
		Page: page,
		V: AgentDetailView{
			Slug:                string(slug),
			DisplayName:         ws.Config.EffectiveDisplayName(),
			Provider:            ws.Config.Provider.DisplayName(),
			ProviderID:          ws.Config.Provider.ID(),
			Mode:                ws.Config.Mode.ID(),
			ModeLabel:           AgentModeLabel(ws.Config.Mode),
			IsTwoWay:            ws.Config.Mode == coreagents.SyncModeTwoWay,
			IsLocalOpenBot:      ws.Config.Provider == coreagents.ProviderOpenBot && strings.TrimSpace(ws.Config.Endpoint) == "",
			CanTwoWay:           AgentCanTwoWay(ws.Config),
			NeedsLocalAllowPush: AgentNeedsLocalAllowPush(ws.Config),
			AllowPushSnippet:    AgentAllowPushCLISnippet(string(slug), ws.Config.Provider),
			Paused:              ws.Config.Paused,
			MigratedTo:          ws.Config.MigratedTo,
			Machine:             ws.Config.Machine,
			Endpoint:            ws.Config.Endpoint,
			SecretKey:           ws.Config.SecretKey,
			ExternalID:          ws.Config.ExternalID,
			Model:               ws.Config.Model,
			ProviderName:        ws.Config.ProviderName,
			AllowTailnet:        ws.Config.AllowTailnet,
			PollIntervalSecs:    ws.Config.EffectivePollIntervalSecs(),
			Sync:                badge,
			LastSyncText:        lastTxt,
			ErrorText:           errTxt,
			ConflictCount:       conflictCount,
			ActiveTab:           activeTab,
			Tabs:                AgentDetailTabs(string(slug), activeTab, notesCount, skillsCount, routinesCount, mcpCount, len(allFiles)),
			InventoryText:       inventoryText,
			SublineText:         strings.Join(sublineParts, " · "),
			IdentityDocs:        identityDocs,
			MemoryItems:         memoryItems,
			SkillItems:          skillItems,
			SkillsDoc:           skillsDoc,
			RoutineItems:        routineItems,
			MCPDoc:              mcpDoc,
			Files:               fileRows,
			Selected:            preview,
			FileCount:           len(allFiles),
			MemoryCount:         notesCount,
			SkillCount:          skillsCount,
			ChannelCount:        len(ws.Channels),
			RoutineCount:        routinesCount,
			MCPCount:            mcpCount,
			FlagCount:           len(ws.Flags),
			CLISyncSnippet:      AgentCLISyncSnippet(string(slug), ws.Config.Provider),
			RemoveAction:        "/agents/" + string(slug) + "/remove",
			InstructionsHref:    "/instructions?scope=" + url.QueryEscape("agent:"+string(slug)),
			MemoryHref:          "/memory?scope=" + url.QueryEscape("agent:"+string(slug)),
			HasAvatar:           hasAvatar,
			AvatarIsBloub:       AgentAvatarIsBloub(ws.Config),
			AvatarHref:          avatarHref,
			Icon:                AgentProviderIcon(ws.Config.Provider),
		},
	}, true
}

// ---------------------------------------------------------------- Routines (Phase 1D)

// ReadRoutineFilesSafe reads PROMPT.md and optional non-executable (0644) gate.sh
// from <knowledgeDir>/routines/<slug>/ using safefs.OpenRootNoSymlinkAncestors
// with strict symlink and executable-bit refusal.
func ReadRoutineFilesSafe(knowledgeDir string, slug kernel.Slug) (promptText, gateText string, hasGate bool, err error) {
	rtDir := filepath.Join(knowledgeDir, coreroutines.RoutinesDir, string(slug))
	rtRoot, err := safefs.OpenRootNoSymlinkAncestors(rtDir)
	if err != nil {
		return "", "", false, err
	}
	defer func() {
		if closeErr := rtRoot.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	promptData, err := rtRoot.ReadFileCapped(coreroutines.PromptFile, int64(coreroutines.MaxPromptBytes))
	if err != nil {
		return "", "", false, err
	}
	if !utf8.Valid(promptData) || strings.ContainsRune(string(promptData), 0) {
		return "", "", false, fmt.Errorf("file %q is not valid UTF-8", coreroutines.PromptFile)
	}
	promptText = string(promptData)

	gInfo, gErr := rtRoot.Lstat(coreroutines.GateScriptFile)
	if gErr != nil {
		if errors.Is(gErr, os.ErrNotExist) {
			return promptText, "", false, nil
		}
		return "", "", false, gErr
	}
	if gInfo.Mode()&os.ModeSymlink != 0 {
		return "", "", false, fmt.Errorf("%w: %s", safefs.ErrSymlink, coreroutines.GateScriptFile)
	}
	if !gInfo.Mode().IsRegular() {
		return "", "", false, fmt.Errorf("%w: %s", safefs.ErrNotRegular, coreroutines.GateScriptFile)
	}
	if gInfo.Mode().Perm()&0o111 != 0 {
		return "", "", false, fmt.Errorf("refused executable gate.sh backup (must be 0644)")
	}
	if gInfo.Size() > int64(coreroutines.MaxGateScriptBytes) {
		return "", "", false, fmt.Errorf("%w: %s exceeds %d bytes", safefs.ErrTooLarge, coreroutines.GateScriptFile, coreroutines.MaxGateScriptBytes)
	}

	gf, openErr := rtRoot.OpenFile(coreroutines.GateScriptFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if openErr != nil {
		if errors.Is(openErr, unix.ELOOP) {
			return "", "", false, fmt.Errorf("%w: %s", safefs.ErrSymlink, coreroutines.GateScriptFile)
		}
		return "", "", false, openErr
	}
	defer func() {
		if closeErr := gf.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	finfo, fErr := gf.Stat()
	if fErr != nil {
		return "", "", false, fErr
	}
	if !finfo.Mode().IsRegular() {
		return "", "", false, fmt.Errorf("%w: %s", safefs.ErrNotRegular, coreroutines.GateScriptFile)
	}
	if !sameDeviceInode(gInfo, finfo) {
		return "", "", false, fmt.Errorf("%w: %s", safefs.ErrChanged, coreroutines.GateScriptFile)
	}
	if finfo.Mode().Perm()&0o111 != 0 {
		return "", "", false, fmt.Errorf("refused executable gate.sh backup (must be 0644)")
	}
	if finfo.Size() > int64(coreroutines.MaxGateScriptBytes) {
		return "", "", false, fmt.Errorf("%w: %s exceeds %d bytes", safefs.ErrTooLarge, coreroutines.GateScriptFile, coreroutines.MaxGateScriptBytes)
	}

	gateData, readErr := io.ReadAll(io.LimitReader(gf, int64(coreroutines.MaxGateScriptBytes)+1))
	if readErr != nil {
		return "", "", false, readErr
	}
	if int64(len(gateData)) > int64(coreroutines.MaxGateScriptBytes) {
		return "", "", false, fmt.Errorf("%w: %s exceeds %d bytes", safefs.ErrTooLarge, coreroutines.GateScriptFile, coreroutines.MaxGateScriptBytes)
	}
	if !utf8.Valid(gateData) || strings.ContainsRune(string(gateData), 0) {
		return "", "", false, fmt.Errorf("file %q is not valid UTF-8", coreroutines.GateScriptFile)
	}
	return promptText, string(gateData), true, nil
}

func sameDeviceInode(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB || sa == nil || sb == nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

// BuildLocalRoutinesList projects local read-only T3 Code & machine scheduled
// task backups (routines/<slug>/ only) into RoutinesPage for Mixtape Desktop's
// offline localui.
func BuildLocalRoutinesList(in LocalInput, source string) RoutinesPage {
	cat := localCatalog(in)
	page := BuildLocalPage(in, "/settings", "T3 Code tasks", "global", false)
	page.IsDetail = true
	if page.HubOrigin != "" {
		page.BackHref = HubURL(page.HubOrigin, "/settings#t3-routines")
		q := url.Values{}
		if strings.TrimSpace(source) != "" {
			q.Set("source", strings.TrimSpace(source))
		}
		q.Set("live", "1")
		page.LiveHref = HubURL(page.HubOrigin, "/routines?"+q.Encode())
	} else {
		page.BackHref = "/"
	}

	v := BuildRoutinesListView(
		cat.Routines,
		nil,
		in.RoutinesT3Backup,
		source,
		nil,
	)
	page.Totals = Plural(v.TotalCount, "task", "tasks")
	return RoutinesPage{
		Page: page,
		V:    v,
	}
}

// BuildLocalRoutineDetail projects one backed-up routine into RoutineDetailPage
// for Mixtape Desktop's offline localui.
func BuildLocalRoutineDetail(in LocalInput, slug kernel.Slug) (RoutineDetailPage, bool) {
	cat := localCatalog(in)
	rv, ok := FindRoutineBySlug(cat.Routines, slug)
	if !ok {
		return RoutineDetailPage{}, false
	}

	promptText := ""
	if rv.Prompt != nil {
		promptText = string(rv.Prompt.Body.Raw())
	}
	gateText := ""
	hasGate := rv.GateScript != nil
	if rv.GateScript != nil {
		gateText = string(rv.GateScript.Body.Raw())
	}
	if in.KnowledgeDir != "" {
		diskPrompt, diskGate, diskHasGate, rErr := ReadRoutineFilesSafe(in.KnowledgeDir, slug)
		if rErr != nil {
			return RoutineDetailPage{}, false
		}
		promptText = diskPrompt
		gateText = diskGate
		hasGate = diskHasGate
	}

	base := NormalizeBase(in.Base)
	v := BuildRoutineDetailViewModel(rv, promptText, gateText, hasGate, nil, in.HomeDir, base, nil)

	page := BuildLocalPage(in, "/settings", v.Title, "global", false)
	page.IsDetail = true
	page.BackHref = "/routines"
	page.Totals = v.ScheduleText
	if page.HubOrigin != "" {
		page.LiveHref = HubURL(page.HubOrigin, "/routines/"+url.PathEscape(string(slug))+"?live=1")
	}

	return RoutineDetailPage{
		Page: page,
		V:    v,
	}, true
}
