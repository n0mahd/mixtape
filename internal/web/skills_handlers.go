package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func parseSkillHome(raw string) (catalog.SkillHome, bool) {
	switch {
	case raw == "private":
		return catalog.PrivateHome(), true
	case raw == "public":
		return catalog.PublicHome(), true
	case strings.HasPrefix(raw, "project:"):
		slug, err := kernel.NewSlug(strings.TrimPrefix(raw, "project:"))
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	default:
		slug, err := kernel.NewSlug(raw)
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	}
}

func skillHomeKey(h catalog.SkillHome) string {
	return webviews.SkillHomeKey(h)
}

func skillLivesIn(h catalog.SkillHome) string {
	return webviews.SkillLivesIn(h)
}

func (s *Server) skillRepoRoot(home catalog.SkillHome) (string, catalog.RepoKind, bool) {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return s.state.Sources.Knowledge, catalog.RepoKnowledge{}, true
	case catalog.SkillHomePublic:
		if s.state.Sources.PublicSkills == "" {
			return "", nil, false
		}
		return s.state.Sources.PublicSkills, catalog.RepoPublicSkills{}, true
	case catalog.SkillHomeProject:
		for _, p := range s.state.Sources.Projects {
			if p.Name == home.Project {
				return p.Root, catalog.RepoProject{Slug: home.Project}, true
			}
		}
		return "", nil, false
	default:
		return "", nil, false
	}
}

func skillFolderRel(home catalog.SkillHome, name kernel.Slug) string {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return "skills/" + name.String()
	case catalog.SkillHomePublic:
		return name.String()
	case catalog.SkillHomeProject:
		return ".agents/skills/" + name.String()
	default:
		return "skills/" + name.String()
	}
}

func findSkill(cat *catalog.StoreCatalog, home catalog.SkillHome, name kernel.Slug) (*catalog.Skill, bool) {
	for i := range cat.Skills {
		if cat.Skills[i].Home == home && cat.Skills[i].Name == name {
			return &cat.Skills[i], true
		}
	}
	return nil, false
}

func isOutsideSkillKept(snap *hubapi.Snapshot, osItem store.OutsideSkill, shortPath string) bool {
	if osItem.Kept {
		return true
	}
	keep := snap.Catalog.Placements.Keep
	altKey := catalog.KeepKey(catalog.KeepSkill, shortPath)
	if slices.Contains(keep.Items, altKey) || keep.Keeps(catalog.KeepSkill, shortPath) {
		return true
	}
	if osItem.Key != "" && slices.Contains(keep.Items, osItem.Key) {
		return true
	}
	return false
}

func (s *Server) presentHarnessSet() map[kernel.HarnessKind]struct{} {
	presentSet := make(map[kernel.HarnessKind]struct{})
	if s.state != nil {
		if mf, err := s.state.MachineFacts(); err == nil && mf != nil {
			for _, hv := range mf.Harnesses {
				if hv.Present {
					presentSet[hv.Kind] = struct{}{}
				}
			}
		}
	}
	return presentSet
}

func (s *Server) pairedClientsList() []hubapi.Client {
	if s.state != nil && s.state.Writer != nil && s.state.Writer.Clients != nil {
		return s.state.Writer.Clients.List()
	}
	return nil
}

func (s *Server) buildSkillPlace(page webviews.Page, sk catalog.Skill, cat *catalog.StoreCatalog, back string, presentSet map[kernel.HarnessKind]struct{}) webviews.SkillPlace {
	homeStr := skillHomeKey(sk.Home)
	key := homeStr + "/" + sk.Name.String()
	if presentSet == nil {
		presentSet = s.presentHarnessSet()
	}
	switches := make([]webviews.PlaceAgentSwitch, 0)
	var rule catalog.Placement
	var hasRule bool
	if sk.Home.Kind == catalog.SkillHomeProject {
		if pMap, okP := cat.Placements.Project[sk.Home.Project]; okP {
			rule, hasRule = pMap[sk.Name]
		}
	} else {
		rule, hasRule = cat.Placements.Global[sk.Name]
	}
	allOn := true
	var onNames []kernel.HarnessKind
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		if _, present := presentSet[k]; !present {
			continue
		}
		locked := ""
		if sk.Home.Kind == catalog.SkillHomeProject && (k == kernel.HarnessCodex || k == kernel.HarnessAntigravity || k == kernel.HarnessAmp || k == kernel.HarnessCursor || k == kernel.HarnessCopilot || k == kernel.HarnessKiro) {
			locked = fmt.Sprintf("%s reads .agents/skills/ directly in a project repo, so Mixtape can't turn this skill off for it here.", webviews.ShortHarnessName(k))
		}
		on := locked != "" || !hasRule || rule.Wants(k)
		if !on {
			allOn = false
		} else {
			onNames = append(onNames, k)
		}
		switches = append(switches, webviews.PlaceAgentSwitch{
			ID:     k.ID(),
			Name:   webviews.ShortHarnessName(k),
			Icon:   webviews.AgentMarkSVG(k),
			On:     on,
			Locked: locked,
		})
	}
	summary := "Every agent"
	if !allOn {
		if len(onNames) == 0 {
			summary = "No agents"
		} else {
			summary = webviews.JoinNames(onNames)
		}
	}
	useMode := "global"
	currentProj := ""
	badge := ""
	onlySet := make(map[string]bool)
	if sk.Home.Kind == catalog.SkillHomeProject {
		useMode = "project"
		currentProj = sk.Home.Project.String()
	} else if rule.OnlyProjects != nil && len(*rule.OnlyProjects) > 0 {
		useMode = "only"
		var pNames []string
		for _, p := range *rule.OnlyProjects {
			onlySet[p.String()] = true
			pNames = append(pNames, p.String())
		}
		badge = strings.Join(pNames, ", ")
	}
	projects := make([]webviews.PlaceProjectChoice, 0, len(s.state.Sources.Projects))
	for _, p := range s.state.Sources.Projects {
		projects = append(projects, webviews.PlaceProjectChoice{
			Name:    p.Name.String(),
			Checked: onlySet[p.Name.String()],
		})
	}
	return webviews.SkillPlace{
		DOM:       homeStr + "--" + sk.Name.String(),
		Name:      sk.Name.String(),
		Key:       key,
		Action:    fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String()),
		Back:      back,
		MoveBack:  back,
		Scope:     homeStr,
		Send:      page.Sync != nil && page.Sync.On(),
		AllOn:     allOn,
		Summary:   summary,
		Badge:     badge,
		UseMode:   useMode,
		Current:   currentProj,
		Signin:    webauth.SignInHref(back),
		CanEdit:   page.SignedIn,
		ShowLogin: page.CanSignIn && !page.SignedIn,
		Switches:  switches,
		Projects:  projects,
	}
}

type skillMachineInfo struct {
	name         string
	hub          bool
	missingTools []string
	hasReport    bool
}

func reportedMissingTools(cl hubapi.Client, skillName string, requires []string) ([]string, bool) {
	if cl.Report == nil || len(requires) == 0 {
		return nil, false
	}
	miss, ok := cl.Report.MissingRequires[skillName]
	if !ok || len(miss) == 0 {
		return nil, false
	}
	reqSet := make(map[string]struct{}, len(requires))
	for _, r := range requires {
		reqSet[r] = struct{}{}
	}
	var out []string
	for _, m := range miss {
		if _, wanted := reqSet[m]; wanted {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func pairedMachineInfos(clients []hubapi.Client, hub, skillName string, requires []string) []skillMachineInfo {
	byMachine := make(map[string]*skillMachineInfo)
	var order []string
	for _, cl := range clients {
		key := strings.ToLower(cl.Machine)
		info, exists := byMachine[key]
		if !exists {
			info = &skillMachineInfo{
				name: cl.Machine,
				hub:  strings.EqualFold(cl.Machine, hub),
			}
			byMachine[key] = info
			order = append(order, key)
		}
		if cl.Report != nil {
			info.hasReport = true
			if miss, ok := reportedMissingTools(cl, skillName, requires); ok {
				for _, t := range miss {
					if !slices.Contains(info.missingTools, t) {
						info.missingTools = append(info.missingTools, t)
					}
				}
			}
		}
	}
	out := make([]skillMachineInfo, 0, len(order))
	for _, k := range order {
		if info, ok := byMachine[k]; ok && info != nil {
			out = append(out, *info)
		}
	}
	return out
}

func missingToolsSubtitle(tools []string) string {
	switch len(tools) {
	case 0:
		return ""
	case 1:
		return tools[0] + " not installed"
	default:
		return strings.Join(tools, ", ") + " not installed"
	}
}

func buildRowMachineCopy(pl catalog.Placement, skillName string, requires []string, href string, clients []hubapi.Client, hub string) (*webviews.SkillMachineMeta, *webviews.SkillDrawerMachines) {
	infos := pairedMachineInfos(clients, hub, skillName, requires)
	n := len(infos)
	onNames := make([]string, 0, n)
	offNames := make([]string, 0, n)
	offMissingNames := make([]string, 0, n)
	missingUnique := make([]string, 0)
	for _, info := range infos {
		mode := pl.MachineModeFor(info.name)
		switch {
		case mode == catalog.MachineModeOff:
			offNames = append(offNames, info.name)
		case mode == catalog.MachineModeAuto && len(info.missingTools) > 0:
			offNames = append(offNames, info.name)
			offMissingNames = append(offMissingNames, info.name)
			for _, t := range info.missingTools {
				if !slices.Contains(missingUnique, t) {
					missingUnique = append(missingUnique, t)
				}
			}
		default:
			onNames = append(onNames, info.name)
		}
	}
	manage := ""
	if href != "" {
		manage = href + "?open=machines#machines"
	}
	var meta *webviews.SkillMachineMeta
	if n > 0 && len(onNames) < n {
		switch {
		case n >= 2:
			if len(onNames) == 0 {
				meta = &webviews.SkillMachineMeta{
					Text:  "Off on all machines",
					Title: fmt.Sprintf("Off on all %d machines", n),
				}
			} else {
				meta = &webviews.SkillMachineMeta{
					Text:  fmt.Sprintf("%d of %d machines", len(onNames), n),
					Title: fmt.Sprintf("On %s; off on %s", strings.Join(onNames, ", "), strings.Join(offNames, ", ")),
				}
			}
		case len(offMissingNames) > 0:
			txt := fmt.Sprintf("Missing %d tools", len(missingUnique))
			if len(missingUnique) == 1 {
				txt = "Missing " + missingUnique[0]
			}
			meta = &webviews.SkillMachineMeta{
				Text:  txt,
				Title: fmt.Sprintf("%s on %s", missingToolsSubtitle(missingUnique), offMissingNames[0]),
			}
		default:
			meta = &webviews.SkillMachineMeta{
				Text:  "Turned off",
				Title: "Turned off on " + offNames[0],
			}
		}
	}

	var drawer *webviews.SkillDrawerMachines
	switch {
	case n > 0 && len(onNames) < n:
		if len(onNames) > 0 {
			detail := ""
			if len(offMissingNames) > 0 {
				detail = fmt.Sprintf("%s on %s", missingToolsSubtitle(missingUnique), strings.Join(offMissingNames, ", "))
			}
			drawer = &webviews.SkillDrawerMachines{
				Headline:   fmt.Sprintf("On %d of %d machines", len(onNames), n),
				Detail:     detail,
				ManageHref: manage,
			}
		} else if len(offMissingNames) > 0 {
			hl := "Off on all machines"
			if n == 1 {
				hl = "Off on " + offNames[0]
			}
			drawer = &webviews.SkillDrawerMachines{
				Headline:   hl,
				Detail:     missingToolsSubtitle(missingUnique),
				ManageHref: manage,
			}
		} else {
			hl := "Turned off on all machines"
			if n == 1 {
				hl = "Turned off on " + offNames[0]
			}
			drawer = &webviews.SkillDrawerMachines{
				Headline:   hl,
				ManageHref: manage,
			}
		}
	case len(requires) > 0:
		mh := ""
		if n > 0 && (len(pl.MachinesOff) > 0 || len(pl.MachinesOn) > 0) {
			mh = manage
		}
		drawer = &webviews.SkillDrawerMachines{
			Headline:   "Requires " + strings.Join(requires, ", "),
			ManageHref: mh,
		}
	}
	return meta, drawer
}

func buildSkillMachinesView(pl catalog.Placement, skillName string, requires []string, clients []hubapi.Client, hub string, openRequested bool) webviews.SkillMachines {
	infos := pairedMachineInfos(clients, hub, skillName, requires)
	rows := make([]webviews.SkillMachineRow, 0, len(infos))
	activeCount := 0
	for _, info := range infos {
		var row webviews.SkillMachineRow
		mode := pl.MachineModeFor(info.name)
		switch {
		case mode == catalog.MachineModeOff:
			row = webviews.SkillMachineRow{
				Name:         info.name,
				Hub:          info.hub,
				Active:       false,
				NextMode:     "auto",
				FlipOnValue:  "off",
				FlipOffValue: "auto",
				Subtitle:     "Turned off",
			}
		case mode == catalog.MachineModeOn:
			activeCount++
			if len(requires) > 0 && len(info.missingTools) > 0 {
				row = webviews.SkillMachineRow{
					Name:         info.name,
					Hub:          info.hub,
					Active:       true,
					NextMode:     "auto",
					FlipOnValue:  "auto",
					FlipOffValue: "on",
					Subtitle:     "On without " + strings.Join(info.missingTools, ", "),
				}
			} else {
				sub := ""
				if len(requires) > 0 && !info.hasReport {
					sub = "Waiting for first sync"
				}
				row = webviews.SkillMachineRow{
					Name:         info.name,
					Hub:          info.hub,
					Active:       true,
					NextMode:     "off",
					FlipOnValue:  "off",
					FlipOffValue: "auto",
					Subtitle:     sub,
				}
			}
		case len(info.missingTools) > 0:
			row = webviews.SkillMachineRow{
				Name:         info.name,
				Hub:          info.hub,
				Active:       false,
				NextMode:     "on",
				FlipOnValue:  "auto",
				FlipOffValue: "on",
				Subtitle:     missingToolsSubtitle(info.missingTools),
			}
		case !info.hasReport:
			activeCount++
			row = webviews.SkillMachineRow{
				Name:         info.name,
				Hub:          info.hub,
				Active:       true,
				NextMode:     "off",
				FlipOnValue:  "off",
				FlipOffValue: "auto",
				Subtitle:     "Waiting for first sync",
			}
		default:
			activeCount++
			row = webviews.SkillMachineRow{
				Name:         info.name,
				Hub:          info.hub,
				Active:       true,
				NextMode:     "off",
				FlipOnValue:  "off",
				FlipOffValue: "auto",
			}
		}
		rows = append(rows, row)
	}
	n := len(rows)
	hasOverrides := len(pl.MachinesOff) > 0 || len(pl.MachinesOn) > 0
	hasException := hasOverrides || activeCount < n
	show := n >= 2 || (n == 1 && hasException)
	open := hasException || openRequested
	summary := ""
	switch {
	case n == 1 && activeCount == 0:
		summary = "Off"
	case n == 1:
		summary = "On"
	case activeCount == n:
		summary = fmt.Sprintf("All %d", n)
	case activeCount == 0:
		summary = "Off on all"
	default:
		summary = fmt.Sprintf("%d of %d", activeCount, n)
	}
	helper := "New machines get this automatically."
	if len(requires) == 1 {
		helper = fmt.Sprintf("Turns on automatically where %s is installed.", requires[0])
	} else if len(requires) > 1 {
		helper = "Turns on automatically where required tools are installed."
	}
	resetLabel := ""
	if hasOverrides {
		if len(requires) == 0 {
			resetLabel = "Use on all machines"
		} else {
			resetLabel = "Reset to automatic"
		}
	}
	return webviews.SkillMachines{
		Show:       show,
		Open:       open,
		Summary:    summary,
		Rows:       rows,
		Helper:     helper,
		ResetLabel: resetLabel,
	}
}

func formatSkillToolName(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch low {
	case "":
		return ""
	case "omarchy":
		return "Omarchy"
	case "herdr":
		return "Herdr"
	case "cua-driver":
		return "cua-driver"
	default:
		return strings.ToUpper(low[:1]) + low[1:]
	}
}

var genericSkillBins = map[string]struct{}{
	"sh": {}, "bash": {}, "zsh": {}, "fish": {}, "dash": {}, "ash": {}, "env": {},
	"git": {}, "curl": {}, "wget": {}, "python": {}, "python3": {}, "pip": {}, "pip3": {},
	"node": {}, "npm": {}, "npx": {}, "jq": {}, "awk": {}, "sed": {}, "grep": {}, "find": {},
	"xargs": {}, "tar": {}, "gzip": {}, "unzip": {}, "zip": {}, "ssh": {}, "make": {},
	"cat": {}, "ls": {}, "rm": {}, "cp": {}, "mv": {}, "mkdir": {}, "chmod": {}, "date": {},
	"mktemp": {}, "diff": {}, "patch": {}, "base64": {}, "tr": {},
}

func domainSkillBinary(req string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(req), "/")
	base := trimmed
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 {
		base = trimmed[idx+1:]
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return ""
	}
	if _, generic := genericSkillBins[strings.ToLower(base)]; generic {
		return ""
	}
	return base
}

func catalogHasMCPServer(cat *catalog.StoreCatalog, name string) bool {
	if cat == nil {
		return false
	}
	for _, s := range cat.MCPServers {
		if s.Name.String() == name {
			return true
		}
	}
	for _, g := range cat.MCPGateway {
		if g.Name.String() == name {
			return true
		}
	}
	return false
}

func deriveSkillToolTag(cat *catalog.StoreCatalog, sk catalog.Skill, displaySource string, grouped bool) string {
	if catalogHasMCPServer(cat, sk.Name.String()) {
		return "MCP · " + sk.Name.String()
	}
	for _, req := range sk.Requires {
		if bin := domainSkillBinary(req); bin != "" && catalogHasMCPServer(cat, bin) {
			return "MCP · " + bin
		}
	}
	for _, req := range sk.Requires {
		if bin := domainSkillBinary(req); bin != "" {
			return bin
		}
	}
	if !grouped && displaySource != "" {
		return displaySource
	}
	return ""
}

func buildSkillRowMarks(pl catalog.Placement, presentSet map[kernel.HarnessKind]struct{}) (bool, []webviews.AgentMark, []webviews.AgentState) {
	var eligible []kernel.HarnessKind
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		if len(presentSet) > 0 {
			if _, ok := presentSet[k]; !ok {
				continue
			}
		}
		eligible = append(eligible, k)
	}
	allOn := true
	var marks []webviews.AgentMark
	var states []webviews.AgentState
	for _, k := range eligible {
		if pl.Wants(k) {
			marks = append(marks, webviews.AgentMark{
				Icon:  webviews.AgentMarkSVG(k),
				Label: webviews.ShortHarnessName(k),
			})
			states = append(states, webviews.AgentState{
				Icon:  webviews.AgentMarkSVG(k),
				Name:  webviews.ShortHarnessName(k),
				State: "enabled",
				Class: "ok",
			})
		} else {
			allOn = false
			states = append(states, webviews.AgentState{
				Icon:  webviews.AgentMarkSVG(k),
				Name:  webviews.ShortHarnessName(k),
				State: "off",
				Class: "muted",
			})
		}
	}
	if len(eligible) > 0 && allOn {
		return true, []webviews.AgentMark{{Icon: webviews.AllAgentsMarkSVG(), Label: "Every agent"}}, states
	}
	return false, marks, states
}

func buildSkillsListHref(scope, q string, attention, selectMode bool) string {
	var parts []string
	if scope != "" && scope != "global" {
		parts = append(parts, "scope="+url.QueryEscape(scope))
	}
	if strings.TrimSpace(q) != "" {
		parts = append(parts, "q="+url.QueryEscape(strings.TrimSpace(q)))
	}
	if attention {
		parts = append(parts, "attention=1")
	}
	if selectMode {
		parts = append(parts, "select=1")
	}
	if len(parts) == 0 {
		return "/skills"
	}
	return "/skills?" + strings.Join(parts, "&")
}

func buildSkillsDrawerQuery(scope string, attention bool) string {
	var parts []string
	if scope != "" && scope != "global" {
		parts = append(parts, "scope="+url.QueryEscape(scope))
	}
	if attention {
		parts = append(parts, "attention=1")
	}
	return strings.Join(parts, "&")
}

func (s *Server) buildSkillRow(sk catalog.Skill, snap *hubapi.Snapshot, globalLock *store.LockFile, clients []hubapi.Client) webviews.SkillRow {
	homeStr := skillHomeKey(sk.Home)
	href := fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String())
	ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}).Key()
	risk := webviews.RiskForItem(sk.Flags, ackKey, href, snap.DismissedFlags)
	src := ""
	if sk.Source != nil {
		src = *sk.Source
	}
	if src == "" {
		if rec, ok := s.skillLockRecord(sk, globalLock); ok {
			src = rec.Source
		}
	}
	author := ""
	if sk.Author != nil {
		author = *sk.Author
	}
	homepage := ""
	if sk.Homepage != nil {
		homepage = *sk.Homepage
	}
	flag := ""
	if !risk.IsEmpty() {
		flag = risk.Summary
	}
	scopeLabel := "Global"
	switch sk.Home.Kind {
	case catalog.SkillHomePublic:
		scopeLabel = "Public"
	case catalog.SkillHomeProject:
		scopeLabel = sk.Home.Project.String()
	case catalog.SkillHomePrivate:
		scopeLabel = "Global"
	}
	pl := snap.Catalog.Placements.Of(sk.Home, sk.Name)
	allOn, marks, agentStates := buildSkillRowMarks(pl, s.presentHarnessSet())
	machineMeta, drawerMachines := buildRowMachineCopy(pl, sk.Name.String(), sk.Requires, href, clients, s.state.HubName)

	alsoGlobal := false
	conflict := false
	var conflictOthers []string
	myBytes, myErr := s.readSkillMDBytes(sk.Path)
	for _, other := range snap.Catalog.Skills {
		if other.Name != sk.Name || other.Home == sk.Home {
			continue
		}
		if sk.Home.Kind == catalog.SkillHomeProject && other.Home.Kind != catalog.SkillHomeProject {
			alsoGlobal = true
		}
		if myErr == nil {
			if otherBytes, oErr := s.readSkillMDBytes(other.Path); oErr == nil && string(otherBytes) != string(myBytes) {
				conflict = true
				otherShown := strings.TrimSuffix(s.shortenHome(other.Path), "/SKILL.md")
				if !slices.Contains(conflictOthers, otherShown) {
					conflictOthers = append(conflictOthers, otherShown)
				}
			}
		}
	}

	reasons := make([]string, 0, len(risk.Items)+3)
	for _, it := range risk.Items {
		reasons = append(reasons, fmt.Sprintf("%s: %s — %s", it.Place, it.Label, it.Reason))
	}
	if conflict && len(conflictOthers) > 0 {
		switch len(conflictOthers) {
		case 1:
			reasons = append(reasons, "Conflict with "+conflictOthers[0])
		case 2:
			reasons = append(reasons, "Conflict with "+conflictOthers[0]+" and "+conflictOthers[1])
		default:
			reasons = append(reasons, fmt.Sprintf("Conflict with %s and %d more", conflictOthers[0], len(conflictOthers)-1))
		}
	}
	if sk.DeclaredName != nil && strings.TrimSpace(*sk.DeclaredName) != "" && *sk.DeclaredName != sk.Name.String() {
		reasons = append(reasons, fmt.Sprintf("Its SKILL.md names it “%s”, not %s", *sk.DeclaredName, sk.Name.String()))
	}
	if strings.TrimSpace(sk.Description) == "" {
		reasons = append(reasons, "No description, so agents can't tell when to use it")
	}

	toolTag := deriveSkillToolTag(snap.Catalog, sk, src, false)

	return webviews.SkillRow{
		Name:           sk.Name.String(),
		Home:           homeStr,
		Href:           href,
		Description:    sk.Description,
		ScopeLabel:     scopeLabel,
		ToolTag:        toolTag,
		Source:         src,
		DisplaySource:  src,
		Author:         author,
		Homepage:       homepage,
		Path:           s.shortenHome(sk.Path),
		Files:          len(sk.Files),
		AlsoGlobal:     alsoGlobal,
		Conflict:       conflict,
		Flag:           flag,
		Reasons:        reasons,
		Risk:           risk,
		Marks:          marks,
		Agents:         agentStates,
		MachineMeta:    machineMeta,
		DrawerMachines: drawerMachines,
		All:            allOn,
	}
}

func (s *Server) buildAutoUpdateRow(sk catalog.Skill, pl catalog.Placements, globalLock *store.LockFile) *webviews.AutoUpdateRow {
	tracked := sk.Source != nil && *sk.Source != ""
	if !tracked {
		_, tracked = s.skillLockRecord(sk, globalLock)
	}
	if !tracked {
		return nil
	}
	sc := kernel.GlobalScope()
	var explicit *bool
	if sk.Home.Kind == catalog.SkillHomeProject {
		sc = kernel.ProjectScope(sk.Home.Project)
		if pMap, ok := pl.Project[sk.Home.Project]; ok {
			if p, has := pMap[sk.Name]; has {
				explicit = p.AutoUpdate
			}
		}
	} else if p, has := pl.Global[sk.Name]; has {
		explicit = p.AutoUpdate
	}
	return &webviews.AutoUpdateRow{
		Scope:      skillHomeKey(sk.Home) + "/" + sk.Name.String(),
		On:         pl.AutoUpdatesSkill(sc, sk.Name),
		Overridden: explicit != nil,
	}
}

func (s *Server) handleSkillsPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/skills", "", s.handleSkillsPageInner)
}

func (s *Server) handleSkillsPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := r.URL.Query().Get("scope")
	attention := r.URL.Query().Get("attention") == "1"
	selectMode := r.URL.Query().Get("select") == "1"
	openParam := r.URL.Query().Get("open")

	page := s.buildPageForRequest(r, "/skills", "Skills", snap, scope, true)
	activeScope := page.Scope

	openSet := make(map[string]bool)
	if openParam != "" {
		openSet["/skills/"+openParam] = true
	}
	for _, k := range webviews.OpenRowsFromContext(r.Context()) {
		openSet["/skills/"+k] = true
	}

	type globalSkillEntry struct {
		sk  catalog.Skill
		row webviews.SkillRow
	}
	var globalEntries []globalSkillEntry
	projRows := make(map[string][]webviews.SkillRow)
	placeRows := make(map[string]*webviews.SkillPlace)
	autoRows := make(map[string]*webviews.AutoUpdateRow)
	globalLock, _ := s.loadGlobalLock()
	clients := s.pairedClientsList()
	presentHarnesses := s.presentHarnessSet()
	attentionCount := 0
	totalInScope := 0

	for _, sk := range snap.Catalog.Skills {
		inScope := activeScope == "all" ||
			sk.Home.Kind != catalog.SkillHomeProject ||
			(activeScope != "global" && sk.Home.Project.String() == activeScope)
		if !inScope {
			continue
		}
		totalInScope++
		row := s.buildSkillRow(sk, snap, globalLock, clients)
		needsAttention := len(row.Reasons) > 0 || row.Flag != "" || !row.Risk.IsEmpty() || row.Conflict
		if needsAttention {
			attentionCount++
		}
		if attention && !needsAttention {
			continue
		}
		if q != "" {
			hay := strings.ToLower(row.Name + " " + row.Description + " " + row.ToolTag + " " + row.DisplaySource + " " + row.Author)
			if !strings.Contains(hay, strings.ToLower(q)) {
				continue
			}
		}
		pl := s.buildSkillPlace(page, sk, snap.Catalog, "list", presentHarnesses)
		placeRows[row.Href] = &pl
		if au := s.buildAutoUpdateRow(sk, snap.Catalog.Placements, globalLock); au != nil {
			autoRows[row.Key()] = au
		}
		if sk.Home.Kind == catalog.SkillHomeProject {
			p := sk.Home.Project.String()
			projRows[p] = append(projRows[p], row)
		} else {
			globalEntries = append(globalEntries, globalSkillEntry{sk: sk, row: row})
		}
	}

	page.Totals = webviews.Plural(totalInScope, "skill", "skills")

	var sections []webviews.SkillSection
	secIdx := 0
	nextSecNum := func() string {
		secIdx++
		return romanNum(secIdx)
	}
	// Group global rows by shared GitHub source ("From owner/repo") when 2+ skills share a source.
	sourceCounts := make(map[string]int)
	for _, e := range globalEntries {
		if e.row.Source != "" {
			sourceCounts[e.row.Source]++
		}
	}
	var ungroupedGlobal []webviews.SkillRow
	groupedBySource := make(map[string][]webviews.SkillRow)
	var groupOrder []string
	for _, e := range globalEntries {
		r := e.row
		if r.Source != "" && sourceCounts[r.Source] >= 2 {
			r.ToolTag = deriveSkillToolTag(snap.Catalog, e.sk, r.DisplaySource, true)
			if _, exists := groupedBySource[r.Source]; !exists {
				groupOrder = append(groupOrder, r.Source)
			}
			groupedBySource[r.Source] = append(groupedBySource[r.Source], r)
		} else {
			ungroupedGlobal = append(ungroupedGlobal, r)
		}
	}
	sort.Strings(groupOrder)
	var globalGroups []webviews.SkillGroup
	for _, src := range groupOrder {
		globalGroups = append(globalGroups, webviews.SkillGroup{
			ID:     "src-" + strings.ReplaceAll(src, "/", "-"),
			Source: src,
			Rows:   groupedBySource[src],
		})
	}

	switch activeScope {
	case "global":
		sections = append(sections, webviews.SkillSection{
			ID:     "global",
			Num:    nextSecNum(),
			Title:  "Global",
			Rows:   ungroupedGlobal,
			Groups: globalGroups,
		})
	case "all":
		sections = append(sections, webviews.SkillSection{
			ID:     "global",
			Num:    nextSecNum(),
			Title:  "Global",
			Rows:   ungroupedGlobal,
			Groups: globalGroups,
		})
		projNames := make([]string, 0, len(projRows))
		for name := range projRows {
			projNames = append(projNames, name)
		}
		sort.Strings(projNames)
		for _, pname := range projNames {
			sections = append(sections, webviews.SkillSection{
				ID:    "project-" + pname,
				Num:   nextSecNum(),
				Title: pname,
				Rows:  projRows[pname],
			})
		}
	default:
		// Specific project scope: project section first ("This project"), then Global ("II").
		sections = append(sections, webviews.SkillSection{
			ID:    "project",
			Num:   nextSecNum(),
			Title: "This project",
			Rows:  projRows[activeScope],
		})
		sections = append(sections, webviews.SkillSection{
			ID:     "global",
			Num:    nextSecNum(),
			Title:  "Global",
			Rows:   ungroupedGlobal,
			Groups: globalGroups,
		})
	}

	globalSkillByName := make(map[string]catalog.Skill)
	for _, sk := range snap.Catalog.Skills {
		if sk.Home.Kind != catalog.SkillHomeProject {
			globalSkillByName[sk.Name.String()] = sk
		}
	}
	var outsideRows []webviews.OutsideSkillRow
	var builtInRows []webviews.BuiltInSkillRow
	keptOutside := 0
	importableOutside := 0
	for _, osItem := range snap.Outside.Skills {
		shortPath := s.shortenHome(osItem.Path)
		if isOutsideSkillKept(snap, osItem, shortPath) {
			keptOutside++
			continue
		}
		keepKey := osItem.Key
		if keepKey == "" {
			keepKey = catalog.KeepKey(catalog.KeepSkill, shortPath)
		}
		var marks []webviews.AgentMark
		for _, hk := range osItem.Harnesses {
			marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(hk), Label: webviews.ShortHarnessName(hk)})
		}
		if osItem.Place.Kind == store.PlaceTool {
			toolName := formatSkillToolName(osItem.Place.Tool)
			flagLbl := "Installed by a tool"
			if toolName != "" {
				flagLbl = "Installed by " + toolName
			}
			_, alreadyIn := globalSkillByName[osItem.Name]
			builtInRows = append(builtInRows, webviews.BuiltInSkillRow{
				Name:        osItem.Name,
				Flag:        flagLbl,
				Marks:       marks,
				Source:      shortPath,
				SourceTitle: shortPath,
				Note:        flagLbl + " — you can still copy it into Mixtape.",
				Path:        s.shortenHome(osItem.Origin.Target),
				Key:         keepKey,
				CanCopy:     !alreadyIn && osItem.Blocked == "",
				State:       "tool",
			})
			continue
		}
		state := "import"
		flag := ""
		compareHref := ""
		if existing, has := globalSkillByName[osItem.Name]; has {
			oursBytes, oErr := s.readSkillMDBytes(existing.Path)
			theirsBytes, tErr := s.readSkillMDBytes(osItem.Path)
			if oErr == nil && tErr == nil && string(oursBytes) == string(theirsBytes) {
				continue
			}
			state = "differs"
			flag = "Differs"
			compareHref = "/import/compare?key=" + url.QueryEscape(keepKey)
		} else {
			importableOutside++
		}
		outsideRows = append(outsideRows, webviews.OutsideSkillRow{
			Name:        osItem.Name,
			Key:         keepKey,
			State:       state,
			Flag:        flag,
			Source:      shortPath,
			SourceTitle: shortPath,
			Compare:     compareHref,
			Marks:       marks,
		})
	}

	var remoteOutsideRows []webviews.RemoteOutsideSkillRow
	remoteImportable := 0
	if s.state.Writer != nil {
		keepItems := snap.Catalog.Placements.Keep.Items
		waitingSkills := dedupePendingProposals(s.state.Writer.Proposals.Waiting())
		for _, cl := range s.state.Writer.Clients.List() {
			if cl.Report == nil || strings.EqualFold(cl.Machine, s.state.HubName) {
				continue
			}
			for _, rs := range cl.Report.Outside {
				keepKey := catalog.RemoteKeepKey(catalog.KeepSkill, cl.Machine, rs.Path)
				if slices.Contains(keepItems, keepKey) {
					keptOutside++
					continue
				}
				var matchedProp *hubapi.StoredProposal
				for i := range waitingSkills {
					p := &waitingSkills[i]
					if p.Proposal.Kind != catalog.ProposalSkill || p.ClientID != cl.ID {
						continue
					}
					if (p.Proposal.Found != "" && p.Proposal.Found == rs.Path) || p.Proposal.Name == rs.Name {
						matchedProp = p
						break
					}
				}
				_, inMixtape := globalSkillByName[rs.Name]
				if inMixtape && matchedProp == nil && !rs.HasSecret && rs.Blocked == nil {
					continue
				}
				toolOwner := ""
				if rs.ToolOwner != nil {
					toolOwner = formatSkillToolName(*rs.ToolOwner)
				}
				toolLabel := ""
				if toolOwner != "" {
					toolLabel = "Installed by " + toolOwner
				}
				state := "pending"
				note := fmt.Sprintf("Waiting for %s to upload its contents on its next check-in.", cl.Machine)
				propID := ""
				switch {
				case rs.HasSecret || rs.Blocked != nil:
					state = "blocked"
					if rs.Blocked != nil && *rs.Blocked != "" {
						note = *rs.Blocked
					} else {
						note = "Holds what looks like a secret; secrets never go in git. Remove the secret first."
					}
				case toolOwner != "":
					state = "tool"
					if matchedProp != nil {
						propID = matchedProp.ID
						note = fmt.Sprintf("Managed by %s on %s. Copy into Mixtape to sync your own copy across machines.", toolOwner, cl.Machine)
					} else {
						note = fmt.Sprintf("Managed by %s on %s.", toolOwner, cl.Machine)
					}
				case matchedProp != nil:
					propID = matchedProp.ID
					if inMixtape {
						state = "differs"
						note = fmt.Sprintf("Mixtape has another skill named %s. Review the proposal from %s above.", rs.Name, cl.Machine)
					} else {
						state = "ready"
						note = fmt.Sprintf("Staged from %s. Import copies it into Mixtape and syncs it to your machines.", cl.Machine)
						remoteImportable++
					}
				}
				var marks []webviews.AgentMark
				for _, hk := range rs.Agents {
					marks = append(marks, webviews.AgentMark{Icon: webviews.AgentMarkSVG(hk), Label: webviews.ShortHarnessName(hk)})
				}
				target := ""
				if rs.Target != nil {
					target = *rs.Target
				}
				remoteOutsideRows = append(remoteOutsideRows, webviews.RemoteOutsideSkillRow{
					Machine:     cl.Machine,
					Name:        rs.Name,
					Description: rs.Description,
					Path:        rs.Path,
					Target:      target,
					KeepKey:     keepKey,
					Marks:       marks,
					ToolLabel:   toolLabel,
					HasSecret:   rs.HasSecret,
					HasScripts:  rs.HasScripts,
					HasFlags:    rs.HasFlags,
					State:       state,
					Note:        note,
					ProposalID:  propID,
				})
			}
		}
		sort.Slice(remoteOutsideRows, func(i, j int) bool {
			if remoteOutsideRows[i].Machine != remoteOutsideRows[j].Machine {
				return strings.ToLower(remoteOutsideRows[i].Machine) < strings.ToLower(remoteOutsideRows[j].Machine)
			}
			return remoteOutsideRows[i].Name < remoteOutsideRows[j].Name
		})
	}

	newHref := "/skills/new"
	addGitHubHref := "/skills/add-github"
	if activeScope != "global" {
		newHref = "/skills/new?scope=" + url.QueryEscape(activeScope)
		if activeScope != "all" {
			addGitHubHref = "/skills/add-github?scope=" + url.QueryEscape(activeScope)
		}
	}
	backURL := buildSkillsListHref(activeScope, "", attention, false)
	var bulkAgents []webviews.Choice
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
			continue
		}
		bulkAgents = append(bulkAgents, webviews.Choice{Value: k.ID(), Label: webviews.ShortHarnessName(k)})
	}
	bulkDests := []webviews.Choice{{Value: "private", Label: "Global"}}
	if s.state.Sources.PublicSkills != "" {
		bulkDests = append(bulkDests, webviews.Choice{Value: "public", Label: "Public"})
	}
	for _, p := range snap.Projects {
		bulkDests = append(bulkDests, webviews.Choice{Value: p.Project.String(), Label: p.Project.String()})
	}
	list := webviews.SkillsList{
		Sections:       sections,
		Total:          totalInScope,
		Q:              q,
		Attention:      attention,
		AttentionCount: attentionCount,
		AttentionHref:  buildSkillsListHref(activeScope, q, !attention, selectMode),
		Select:         selectMode,
		SelectHref:     buildSkillsListHref(activeScope, q, attention, !selectMode),
		NewHref:        newHref,
		Agents:         bulkAgents,
		Destinations:   bulkDests,
		Back:           backURL,
		BackEnc:        url.QueryEscape(backURL),
		DrawerQuery:    buildSkillsDrawerQuery(activeScope, attention),
	}
	tidyText := ""
	dupsCount := len(hubapi.FindTidyDuplicates(snap.Catalog))
	claudeOnlyCount := len(s.scanClaudeOnlyProjectSkills())
	if len(outsideRows) > 0 || dupsCount > 0 || claudeOnlyCount > 0 {
		var tParts []string
		if len(outsideRows) > 0 {
			tParts = append(tParts, fmt.Sprintf("%s outside Mixtape on %s", webviews.Plural(len(outsideRows), "skill", "skills"), s.state.HubName))
		}
		if projTotal := dupsCount + claudeOnlyCount; projTotal > 0 {
			tParts = append(tParts, webviews.Plural(projTotal, "project skill", "project skills")+" to tidy")
		}
		tidyText = strings.Join(tParts, ", ")
	}
	s.renderPageForRequest(w, r, "skills.html", page, webviews.SkillsPage{
		Page: page,
		V:    list,
		Place: webviews.ListPlace{
			Rows:    placeRows,
			Open:    openSet,
			LazyAll: true,
		},
		Auto: webviews.AutoUpdatesList{
			Send: page.Sync != nil && page.Sync.On(),
			Rows: autoRows,
		},
		Outside: webviews.OutsideSkillsView{
			Show:             len(outsideRows) > 0 || len(remoteOutsideRows) > 0 || len(builtInRows) > 0,
			Tidy:             tidyText,
			Kept:             keptOutside,
			Importable:       importableOutside + remoteImportable,
			RemoteImportable: remoteImportable,
			Rows:             outsideRows,
			Remote:           remoteOutsideRows,
			BuiltIn:          builtInRows,
		},
		Proposals:     s.proposalsSectionFor(r.Header, "skill", "/skills"),
		AddGitHubHref: addGitHubHref,
	})
}

func (s *Server) handleSkillDetail(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	snap, sErr := s.state.Snapshot()
	if sErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	sk, found := findSkill(snap.Catalog, home, name)
	if !found {
		s.handleNotFound(w, r)
		return
	}
	homeStr := skillHomeKey(home)
	href := fmt.Sprintf("/skills/%s/%s", homeStr, name.String())
	page := s.buildPage(r.Header, "/skills", name.String(), snap, "global", false)
	page.BackHref = "/skills"
	page.IsDetail = true
	page.Flash = editFlashFromQuery(r.URL.Query())
	if r.URL.Query().Get("used") == "project" {
		page.Flash = "Moved into the project."
	}
	if page.SignedIn {
		page.EditHref = href + "/edit"
	}

	ackKey := (hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}).Key()
	risk := webviews.RiskForItem(sk.Flags, ackKey, href, snap.DismissedFlags)
	rawMD := string(sk.Body.Raw())
	bodyHTML := webviews.RenderMarkdown(rawMD, nil)

	fileEntries := make([]webviews.SkillFileEntry, 0, len(sk.Files)+1)
	fileEntries = append(fileEntries, webviews.SkillFileEntry{
		Href: href + "/files/SKILL.md",
		Rel:  "SKILL.md",
		Leaf: "SKILL.md",
	})
	for _, rel := range sk.Files {
		if rel == "SKILL.md" {
			continue
		}
		dir := filepath.Dir(rel)
		if dir == "." {
			dir = ""
		} else {
			dir += "/"
		}
		fileEntries = append(fileEntries, webviews.SkillFileEntry{
			Href:   href + "/files/" + rel,
			Rel:    rel,
			Dir:    dir,
			Leaf:   filepath.Base(rel),
			Script: strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, ".py"),
		})
	}
	src := ""
	if sk.Source != nil {
		src = *sk.Source
	}
	if src == "" {
		globalLock, _ := s.loadGlobalLock()
		if rec, okR := s.skillLockRecord(*sk, globalLock); okR {
			src = rec.Source
		}
	}
	author := ""
	if sk.Author != nil {
		author = *sk.Author
	}
	homepage := ""
	if sk.Homepage != nil {
		homepage = *sk.Homepage
	}
	declared := ""
	if sk.DeclaredName != nil {
		declared = *sk.DeclaredName
	}

	addHref := ""
	deleteHref := ""
	if page.SignedIn {
		addHref = href + "/add"
		if homeStr != "public" {
			deleteHref = "/skills/confirm?action=delete&s=" + url.QueryEscape(homeStr+"/"+name.String()) + "&back=%2Fskills"
		}
	}
	updateHref := ""
	if src != "" {
		updateHref = href + "/update"
	}

	var clients []hubapi.Client
	if s.state != nil && s.state.Writer != nil {
		clients = s.state.Writer.Clients.List()
	}
	skillPl := snap.Catalog.Placements.Of(home, name)
	machinesView := buildSkillMachinesView(skillPl, name.String(), sk.Requires, clients, s.state.HubName, r.URL.Query().Get("open") == "machines")

	s.renderPage(w, "skill.html", webviews.SkillPage{
		Page: page,
		V: webviews.SkillDetail{
			Name:         name.String(),
			Home:         homeStr,
			Description:  sk.Description,
			BodyHTML:     bodyHTML,
			RawMarkdown:  rawMD,
			CopySlug:     name.String() + "-copy",
			LivesIn:      skillLivesIn(home),
			Path:         s.shortenHome(sk.Path),
			Source:       src,
			Author:       author,
			Homepage:     homepage,
			Requires:     sk.Requires,
			DeclaredName: declared,
			Risk:         risk,
			Machines:     machinesView,
		},
		P: s.buildSkillPlace(page, *sk, snap.Catalog, href, s.presentHarnessSet()),
		Files: webviews.SkillFilesView{
			Scripts:    sk.Executables,
			Entries:    fileEntries,
			Folder:     sk.Path,
			AddHref:    addHref,
			DeleteHref: deleteHref,
		},
		UpdateHref: updateHref,
	})
}

func (s *Server) handleSkillDrawer(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	snap, sErr := s.state.Snapshot()
	if sErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	sk, found := findSkill(snap.Catalog, home, name)
	if !found {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	globalLock, _ := s.loadGlobalLock()
	page := s.buildPage(r.Header, "/skills", name.String(), snap, "global", false)
	row := s.buildSkillRow(*sk, snap, globalLock, s.pairedClientsList())
	pl := s.buildSkillPlace(page, *sk, snap.Catalog, "list", s.presentHarnessSet())
	autoRows := map[string]*webviews.AutoUpdateRow{}
	if au := s.buildAutoUpdateRow(*sk, snap.Catalog.Placements, globalLock); au != nil {
		autoRows[row.Key()] = au
	}
	s.renderPartial(w, "skill_drawer_fragment.html", webviews.SkillDrawerFragment{
		Page: page,
		V:    webviews.SkillsList{Back: "/skills"},
		Place: webviews.ListPlace{
			Rows: map[string]*webviews.SkillPlace{row.Href: &pl},
		},
		Auto: webviews.AutoUpdatesList{
			Send: page.Sync != nil && page.Sync.On(),
			Rows: autoRows,
		},
		R: row,
	})
}

func (s *Server) handleSkillNewForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/skills", "New skill", frame)
	page.BackHref = "/skills"
	place := "global"
	projScope := strings.TrimSpace(r.URL.Query().Get("scope"))
	projScope = strings.TrimPrefix(projScope, "project:")
	projectLabel := ""
	for _, p := range frame.Projects {
		if p.Project.String() == projScope {
			projectLabel = projScope
			place = projScope
			break
		}
	}
	s.renderPage(w, "skill_new.html", webviews.SkillNewPage{
		Page:    page,
		Max:     200,
		Place:   place,
		Project: projectLabel,
	})
}

func (s *Server) handleSkillNewSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	desc := strings.TrimSpace(form.Get("description"))
	place := strings.TrimSpace(form.Get("where"))
	if place == "" {
		place = strings.TrimSpace(form.Get("place"))
	}
	if place == "" {
		place = "global"
	}
	renderFormErr := func(status int, msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, status, msg)
			return
		}
		frame := s.frameOrEmpty()
		page := s.buildFramePage(r.Header, "/skills", "New skill", frame)
		page.BackHref = "/skills"
		proj := ""
		if place != "global" && place != "private" && place != "public" {
			proj = strings.TrimPrefix(place, "project:")
		}
		s.renderPageStatus(w, status, "skill_new.html", webviews.SkillNewPage{
			Page:        page,
			Error:       msg,
			Name:        rawName,
			Description: desc,
			Max:         200,
			Place:       place,
			Project:     proj,
		})
	}
	slug, err := kernel.NewSlug(rawName)
	if err != nil {
		renderFormErr(http.StatusBadRequest, "Skill name must be a lowercase slug (letters, numbers, hyphens).")
		return
	}
	homeKey := place
	if homeKey == "global" {
		homeKey = "private"
	}
	home, validHome := parseSkillHome(homeKey)
	if !validHome {
		home = catalog.PrivateHome()
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		renderFormErr(http.StatusBadRequest, "Target repository is not configured.")
		return
	}
	rel := skillFolderRel(home, slug) + "/SKILL.md"
	full := filepath.Join(root, filepath.FromSlash(rel))
	if _, statErr := os.Stat(full); statErr == nil { // #nosec G703 -- rel constrained by validated kernel.Slug under repo root
		renderFormErr(http.StatusConflict, fmt.Sprintf("A skill named %s already exists here.", slug.String()))
		return
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n", slug.String(), desc, slug.String())
	if err := hubapi.NoSecret("SKILL.md", content); err != nil {
		renderFormErr(http.StatusBadRequest, err.Error())
		return
	}
	if _, err := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{rel},
		Message: "Create skill " + slug.String() + " in Mixtape",
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder constrained by validated kernel.Slug
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(content), 0o644)
	}); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), slug.String()))
}

func (s *Server) handleEditSkillPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.handleNotFound(w, r)
		return
	}
	name, err := kernel.NewSlug(r.PathValue("name"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), "SKILL.md")
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	href := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", "Edit "+name.String(), frame)
	page.BackHref = href
	syncOn := page.Sync != nil && page.Sync.On()
	shown := s.shortenHome(filepath.Join(root, filepath.FromSlash(skillFolderRel(home, name)+"/SKILL.md")))
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      shown,
		Base:       opened.Hash,
		Back:       href,
		Text:       opened.Text,
		Note:       s.editorNoteForRepo(repoKind, syncOn),
		SendOnSave: syncOn,
		Preview:    true,
	})
}

func (s *Server) handleSaveSkillPage(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerEditForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill repository not found.")
		return
	}
	text := form.Get("text")
	base := form.Get("base")
	href := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	folder := skillFolderRel(home, name)
	opened, oErr := store.ReadSkillFileText(root, folder, "SKILL.md")
	if oErr == nil {
		if base != "" && base != opened.Hash {
			frame := s.frameOrEmpty()
			page := s.buildFramePage(r.Header, "/skills", "Edit "+name.String(), frame)
			page.BackHref = href
			syncOn := page.Sync != nil && page.Sync.On()
			shown := s.shortenHome(filepath.Join(root, filepath.FromSlash(folder+"/SKILL.md")))
			s.renderPageStatus(w, http.StatusConflict, "edit.html", webviews.EditPage{
				Page:       page,
				Shown:      shown,
				Base:       opened.Hash,
				Back:       href,
				Text:       text,
				Error:      "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Note:       s.editorNoteForRepo(repoKind, syncOn),
				SendOnSave: syncOn,
				Preview:    true,
			})
			return
		}
		if text == opened.Text {
			s.finishEditSave(w, r, href, "", repoKind)
			return
		}
	}
	if sErr := hubapi.NoSecret("SKILL.md", text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{folder + "/SKILL.md"},
		Message: "Edit skill " + name.String() + " in Mixtape",
	}}, func() error {
		return store.SaveSkillFile(root, folder, "SKILL.md", text, base)
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, href, outcome.SHA, repoKind)
}

func (s *Server) handleSkillDuplicate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	srcFolderRel := skillFolderRel(home, name)
	srcDir := filepath.Join(root, filepath.FromSlash(srcFolderRel))
	if _, oErr := store.ReadSkillFileText(root, srcFolderRel, "SKILL.md"); oErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	rawDst := strings.TrimSpace(form.Get("name"))
	if rawDst == "" {
		rawDst = name.String() + "-copy"
	}
	copySlug, sErr := kernel.NewSlug(rawDst)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Skill name must be lowercase letters, digits, and hyphens.")
		return
	}
	dstFolderRel := skillFolderRel(home, copySlug)
	dstDir := filepath.Join(root, filepath.FromSlash(dstFolderRel))
	if _, statErr := os.Stat(dstDir); statErr == nil { // #nosec G703 -- copySlug validated as kernel.Slug under repo root
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "A skill with that name already exists.")
		return
	}
	type copiedFile struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	var toWrite []copiedFile
	var touched []string
	walkErr := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, wErr error) error { // #nosec G703 -- srcDir constrained by validated kernel.Slug under repo root
		if wErr != nil || d.IsDir() {
			return wErr
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relFromSrc, rErr := filepath.Rel(srcDir, p)
		if rErr != nil {
			return rErr
		}
		relSlash := filepath.ToSlash(relFromSrc)
		raw, rdErr := safefs.ReadBoundedRegular(p, 4*1024*1024)
		if rdErr != nil {
			return rdErr
		}
		if relSlash == "SKILL.md" {
			body := string(raw)
			if strings.HasPrefix(body, "---\n") {
				if endIdx := strings.Index(body[4:], "\n---"); endIdx >= 0 {
					fm := body[4 : 4+endIdx]
					rest := body[4+endIdx:]
					lines := strings.Split(fm, "\n")
					for i, l := range lines {
						if strings.HasPrefix(strings.TrimSpace(l), "name:") {
							lines[i] = "name: " + copySlug.String()
							break
						}
					}
					raw = []byte("---\n" + strings.Join(lines, "\n") + rest)
				}
			}
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		dstRel := dstFolderRel + "/" + relSlash
		toWrite = append(toWrite, copiedFile{rel: dstRel, data: raw, mode: mode})
		touched = append(touched, dstRel)
		return nil
	})
	if walkErr != nil || len(toWrite) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not copy skill files.")
		return
	}
	if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   touched,
		Message: fmt.Sprintf("Duplicate skill %s as %s in Mixtape", name.String(), copySlug.String()),
	}}, func() error {
		for _, cf := range toWrite {
			full := filepath.Join(root, filepath.FromSlash(cf.rel))
			if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder constrained by validated kernel.Slug
				return mkErr
			}
			if wErr := safefs.WriteAtomicPath(full, cf.data, cf.mode); wErr != nil {
				return wErr
			}
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), copySlug.String()))
}

func (s *Server) handleSkillAgents(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	if cat, catErr := s.state.Catalog(); catErr == nil && cat != nil {
		if _, exists := findSkill(cat, home, name); !exists {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "That skill isn't in Mixtape anymore. Nothing changed.")
			return
		}
	}
	agentParam := strings.TrimSpace(form.Get("agent"))
	onParam := strings.TrimSpace(form.Get("on"))
	commitMsg := "Update agents for " + name.String()
	if onParam != "" {
		wantOn := onParam == "1" || onParam == "true" || onParam == "on"
		stateWord := "off"
		if wantOn {
			stateWord = "on"
		}
		who := "every agent"
		if agentParam != "all" {
			if target, kErr := kernel.ParseHarnessKind(agentParam); kErr == nil {
				who = webviews.ShortHarnessName(target)
			}
		}
		commitMsg = fmt.Sprintf("Turn %s %s for %s in Mixtape", name.String(), stateWord, who)
	}
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), commitMsg, func(pl *catalog.Placements) error {
		rule := pl.Of(home, name)
		if onParam != "" {
			wantOn := onParam == "1" || onParam == "true" || onParam == "on"
			if agentParam == "all" {
				if wantOn {
					rule.Off = nil
				} else {
					var off []kernel.HarnessKind
					for _, k := range kernel.AllHarnesses() {
						if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
							continue
						}
						off = append(off, k)
					}
					rule.Off = off
				}
			} else if target, kErr := kernel.ParseHarnessKind(agentParam); kErr == nil {
				filtered := make([]kernel.HarnessKind, 0, len(rule.Off)+1)
				for _, existing := range rule.Off {
					if existing != target {
						filtered = append(filtered, existing)
					}
				}
				if !wantOn {
					filtered = append(filtered, target)
				}
				rule.Off = filtered
			}
		} else {
			selected := make(map[kernel.HarnessKind]struct{})
			for _, raw := range form["agent"] {
				if k, errK := kernel.ParseHarnessKind(raw); errK == nil {
					selected[k] = struct{}{}
				}
			}
			if form.Get("mode") == "all" || len(selected) == 0 {
				rule.Off = nil
			} else {
				var off []kernel.HarnessKind
				for _, k := range kernel.AllHarnesses() {
					if k == kernel.HarnessT3 || k == kernel.HarnessHerdr || k == kernel.HarnessClaudeDesktop {
						continue
					}
					if _, want := selected[k]; !want {
						off = append(off, k)
					}
				}
				rule.Off = off
			}
		}
		pl.Set(home, name, rule)
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	back := form.Get("back")
	if back == "" || back == "list" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillMachines(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	if cat, catErr := s.state.Catalog(); catErr == nil && cat != nil {
		if _, exists := findSkill(cat, home, name); !exists {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "That skill isn't in Mixtape anymore. Nothing changed.")
			return
		}
	}
	reset := strings.TrimSpace(form.Get("reset")) == "1"
	machine := strings.TrimSpace(form.Get("machine"))
	modeRaw := strings.TrimSpace(form.Get("mode"))
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Update machines for "+name.String(), func(pl *catalog.Placements) error {
		rule := pl.Of(home, name)
		switch {
		case reset || modeRaw == "all":
			rule.MachinesOff = nil
			rule.MachinesOn = nil
		case machine != "":
			var mode catalog.MachineMode
			switch modeRaw {
			case "on":
				mode = catalog.MachineModeOn
			case "off":
				mode = catalog.MachineModeOff
			default:
				mode = catalog.MachineModeAuto
			}
			if err := rule.SetMachineMode(machine, mode); err != nil {
				return err
			}
		default:
			machines := make(map[string]struct{})
			for _, m := range form["machine"] {
				m = strings.ToLower(strings.TrimSpace(m))
				if m != "" {
					machines[m] = struct{}{}
				}
			}
			if len(machines) == 0 {
				rule.MachinesOff = nil
				rule.MachinesOn = nil
			} else {
				var off []string
				for _, known := range s.state.KnownMachines() {
					if _, want := machines[strings.ToLower(known)]; !want {
						off = append(off, known)
					}
				}
				rule.MachinesOff = off
			}
		}
		pl.Set(home, name, rule)
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = fmt.Sprintf("/skills/%s/%s?open=machines#machines", r.PathValue("home"), name.String())
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleSkillUse(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	useMode := strings.TrimSpace(form.Get("use"))
	back := strings.TrimSpace(form.Get("back"))
	if back == "" || back == "list" {
		back = fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	}

	switch useMode {
	case "global":
		if home.Kind == catalog.SkillHomeProject {
			// Move from project to Global.
			srcRoot, srcRepoKind, hasSrc := s.skillRepoRoot(home)
			dstHome := catalog.SkillHome{Kind: catalog.SkillHomePrivate}
			dstRoot, dstRepoKind, hasDst := s.skillRepoRoot(dstHome)
			if !hasSrc || !hasDst {
				s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
				return
			}
			if mvErr := s.moveSkillFolder(r, form.Get("csrf"), name, home, srcRoot, srcRepoKind, dstHome, dstRoot, dstRepoKind, "Global"); mvErr != nil {
				hubapi.WriteChangeError(w, r, mvErr)
				return
			}
			s.finishSave(w, r, fmt.Sprintf("/skills/private/%s?used=global", name.String()))
			return
		}
		msg := fmt.Sprintf("Use %s globally in Mixtape", name.String())
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
			if pl.Global == nil {
				return nil
			}
			rule := pl.Global[name]
			rule.OnlyProjects = nil
			pl.Global[name] = rule
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		s.finishSave(w, r, back)
	case "only":
		var slugs []kernel.Slug
		var names []string
		for _, pRaw := range form["projects"] {
			if pSlug, pErr := kernel.NewSlug(strings.TrimSpace(pRaw)); pErr == nil {
				slugs = append(slugs, pSlug)
				names = append(names, pSlug.String())
			}
		}
		if len(slugs) == 0 {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose at least one project.")
			return
		}
		sort.Slice(slugs, func(i, j int) bool { return slugs[i].String() < slugs[j].String() })
		sort.Strings(names)
		msg := fmt.Sprintf("Use %s only in %s in Mixtape", name.String(), strings.Join(names, ", "))
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
			if pl.Global == nil {
				pl.Global = make(map[kernel.Slug]catalog.Placement)
			}
			rule := pl.Global[name]
			rule.OnlyProjects = &slugs
			pl.Global[name] = rule
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		s.finishSave(w, r, back)
	case "project":
		projSlug, pErr := kernel.NewSlug(strings.TrimSpace(form.Get("project")))
		if pErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose a project.")
			return
		}
		dstHome := catalog.SkillHome{Kind: catalog.SkillHomeProject, Project: projSlug}
		if home == dstHome {
			s.finishSave(w, r, back)
			return
		}
		srcRoot, srcRepoKind, hasSrc := s.skillRepoRoot(home)
		dstRoot, dstRepoKind, hasDst := s.skillRepoRoot(dstHome)
		if !hasSrc || !hasDst {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
			return
		}
		if mvErr := s.moveSkillFolder(r, form.Get("csrf"), name, home, srcRoot, srcRepoKind, dstHome, dstRoot, dstRepoKind, projSlug.String()); mvErr != nil {
			hubapi.WriteChangeError(w, r, mvErr)
			return
		}
		s.finishSave(w, r, fmt.Sprintf("/skills/%s/%s?used=project", projSlug.String(), name.String()))
	default:
		s.finishSave(w, r, back)
	}
}

func (s *Server) moveSkillFolder(r *http.Request, csrf string, name kernel.Slug, srcHome catalog.SkillHome, srcRoot string, srcRepoKind catalog.RepoKind, dstHome catalog.SkillHome, dstRoot string, dstRepoKind catalog.RepoKind, destLabel string) error {
	srcFolderRel := skillFolderRel(srcHome, name)
	dstFolderRel := skillFolderRel(dstHome, name)
	srcDir := filepath.Join(srcRoot, filepath.FromSlash(srcFolderRel))
	type copiedFile struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	var toWrite []copiedFile
	var dstPaths []string
	walkErr := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, wErr error) error { // #nosec G703 -- srcDir constrained by validated kernel.Slug under repo root
		if wErr != nil || d.IsDir() {
			return wErr
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relFromSrc, rErr := filepath.Rel(srcDir, p)
		if rErr != nil {
			return rErr
		}
		raw, rdErr := safefs.ReadBoundedRegular(p, 4*1024*1024)
		if rdErr != nil {
			return rdErr
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		dstRel := dstFolderRel + "/" + filepath.ToSlash(relFromSrc)
		toWrite = append(toWrite, copiedFile{rel: dstRel, data: raw, mode: mode})
		dstPaths = append(dstPaths, dstRel)
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	msg := fmt.Sprintf("Move %s to %s in Mixtape", name.String(), destLabel)
	if _, cErr := hubapi.CommitChange(s.state, r.Header, csrf, []store.RepoChange{{
		Kind:    dstRepoKind,
		Root:    dstRoot,
		Paths:   dstPaths,
		Message: msg,
	}}, func() error {
		for _, cf := range toWrite {
			full := filepath.Join(dstRoot, filepath.FromSlash(cf.rel))
			if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
				return mkErr
			}
			if wErr := safefs.WriteAtomicPath(full, cf.data, cf.mode); wErr != nil {
				return wErr
			}
		}
		return nil
	}); cErr != nil {
		return cErr
	}
	_, cErr := hubapi.CommitChange(s.state, r.Header, csrf, []store.RepoChange{{
		Kind:    srcRepoKind,
		Root:    srcRoot,
		Paths:   []string{srcFolderRel},
		Message: msg,
	}}, func() error {
		return os.RemoveAll(srcDir) // #nosec G703 -- path constrained by validated kernel.Slug under repo root
	})
	return cErr
}

func (s *Server) handleSkillFileView(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !ok || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), fileRel)
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", fileRel, frame)
	page.BackHref = skillHref
	if page.SignedIn {
		page.EditHref = skillHref + "/edit/" + fileRel
	}
	var htmlBody template.HTML
	if strings.HasSuffix(strings.ToLower(fileRel), ".md") {
		htmlBody = webviews.RenderMarkdown(opened.Text, nil)
	}
	s.renderPage(w, "skill_file.html", webviews.SkillFilePage{
		Page:       page,
		HTML:       htmlBody,
		Text:       opened.Text,
		Script:     strings.HasSuffix(fileRel, ".sh") || strings.HasSuffix(fileRel, ".py"),
		Skill:      name.String(),
		SkillHref:  skillHref,
		Shown:      fileRel,
		RenameHref: skillHref + "/rename/" + fileRel,
		DeleteHref: skillHref + "/delete/" + fileRel,
	})
}

func (s *Server) handleSkillFileEditPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !ok || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	opened, oErr := store.ReadSkillFileText(root, skillFolderRel(home, name), fileRel)
	if oErr != nil {
		s.handleNotFound(w, r)
		return
	}
	frame := s.frameOrEmpty()
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	page := s.buildFramePage(r.Header, "/skills", "Edit "+fileRel, frame)
	page.BackHref = skillHref + "/files/" + fileRel
	s.renderPage(w, "edit.html", webviews.EditPage{
		Page:       page,
		Shown:      fileRel,
		Base:       opened.Hash,
		Back:       skillHref + "/files/" + fileRel,
		Text:       opened.Text,
		SendOnSave: page.Sync != nil && page.Sync.On(),
		Preview:    strings.HasSuffix(strings.ToLower(fileRel), ".md"),
	})
}

func (s *Server) handleSkillFileEditSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	fileRel := r.PathValue("path")
	if !okHome || err != nil || store.CheckSkillFilePath(fileRel) != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid skill file path.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	text := form.Get("text")
	if sErr := hubapi.NoSecret(fileRel, text); sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
		return
	}
	folder := skillFolderRel(home, name)
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   store.SkillFilesTouched(folder, []string{fileRel}),
		Message: fmt.Sprintf("Edit %s/%s in Mixtape", name.String(), fileRel),
	}}, func() error {
		return store.SaveSkillFile(root, folder, fileRel, text, form.Get("base"))
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String()), outcome.SHA, repoKind)
}

func (s *Server) handleSkillFileAddPage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "add", "")
}

func (s *Server) handleSkillFileRenamePage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "rename", r.PathValue("path"))
}

func (s *Server) handleSkillFileDeletePage(w http.ResponseWriter, r *http.Request) {
	s.renderSkillFileChange(w, r, "delete", r.PathValue("path"))
}

func formatSkillFileError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "skill.md") {
		return "SKILL.md can't be renamed or deleted."
	}
	if strings.Contains(low, "path") || strings.Contains(low, "..") || strings.Contains(low, "escape") || strings.Contains(low, "outside") {
		return "That isn't an allowed path inside this skill."
	}
	return msg
}

func skillFileChangeLines(folderShown, op, path, to, text string, executable bool) ([]string, string, bool) {
	switch op {
	case "add":
		n := 0
		if text != "" {
			n = len(strings.Split(strings.TrimSuffix(text, "\n"), "\n"))
		}
		unit := "lines"
		if n == 1 {
			unit = "line"
		}
		return []string{
			fmt.Sprintf("Add %s/%s", folderShown, path),
			fmt.Sprintf("%d %s · not executable", n, unit),
		}, "Add file", false
	case "rename":
		lines := []string{
			fmt.Sprintf("%s/%s", folderShown, path),
			fmt.Sprintf("→ %s/%s", folderShown, to),
		}
		if executable {
			lines = append(lines, "It stays executable.")
		}
		return lines, "Rename", false
	default:
		return []string{fmt.Sprintf("Delete %s/%s", folderShown, path)}, "Delete file", true
	}
}

func (s *Server) renderSkillFileChangePage(w http.ResponseWriter, r *http.Request, home catalog.SkillHome, name kernel.Slug, op, stage, path, to, text string, executable bool, errMsg string, blocked bool) {
	frame := s.frameOrEmpty()
	root, _, _ := s.skillRepoRoot(home)
	folderRel := skillFolderRel(home, name)
	folderShown := s.shortenHome(filepath.Join(root, filepath.FromSlash(folderRel)))
	skillHref := fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String())
	leaf := filepath.Base(path)
	if path == "" {
		leaf = ""
	}
	var title string
	switch {
	case op == "add" && stage == "form":
		title = "Add a file to " + name.String()
	case op == "add":
		title = "Add " + leaf + "?"
	case op == "rename" && stage == "form":
		title = "Rename " + leaf
	case op == "rename":
		title = "Rename " + leaf + "?"
	default:
		title = "Delete " + leaf + "?"
	}
	cancel := skillHref
	if op != "add" && path != "" {
		cancel = skillHref + "/files/" + path
	}
	lines, button, danger := skillFileChangeLines(folderShown, op, path, to, text, executable)
	page := s.buildFramePage(r.Header, "/skills", title, frame)
	page.BackHref = cancel
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusConflict
	}
	s.renderPageStatus(w, status, "skill_file_change.html", webviews.SkillFileChangePage{
		Page:    page,
		Blocked: blocked && errMsg != "",
		Stage:   stage,
		Action:  skillHref + "/files",
		Op:      op,
		Path:    path,
		To:      to,
		Text:    text,
		Folder:  folderShown,
		Cancel:  cancel,
		Lines:   lines,
		Button:  button,
		Danger:  danger,
		Error:   errMsg,
	})
}

func (s *Server) renderSkillFileChange(w http.ResponseWriter, r *http.Request, op, path string) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	home, ok := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !ok || err != nil {
		s.handleNotFound(w, r)
		return
	}
	root, _, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.handleNotFound(w, r)
		return
	}
	folder := skillFolderRel(home, name)
	if op == "add" {
		s.renderSkillFileChangePage(w, r, home, name, "add", "form", "", "", "", false, "", false)
		return
	}
	if strings.Contains(path, "..") {
		s.handleNotFound(w, r)
		return
	}
	checkErr := store.CheckDeleteSkillFile(root, folder, path)
	errMsg := formatSkillFileError(checkErr)
	stage := "confirm"
	if op == "rename" && errMsg == "" {
		stage = "form"
	}
	s.renderSkillFileChangePage(w, r, home, name, op, stage, path, path, "", false, errMsg, true)
}

func (s *Server) handleSkillFilesChange(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	home, okHome := parseSkillHome(r.PathValue("home"))
	name, err := kernel.NewSlug(r.PathValue("name"))
	if !okHome || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Skill not found.")
		return
	}
	root, repoKind, hasRoot := s.skillRepoRoot(home)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	folder := skillFolderRel(home, name)
	op := strings.TrimSpace(form.Get("op"))
	fileRel := strings.TrimSpace(form.Get("path"))
	to := strings.TrimSpace(form.Get("to"))
	text := form.Get("text")
	confirmed := form.Get("confirmed") == "1"

	refuse := func(msg string) {
		if wantsJSON(r.Header) {
			writeJSONError(w, http.StatusConflict, msg)
			return
		}
		stage := "form"
		if op == "delete" || confirmed {
			stage = "confirm"
		}
		s.renderSkillFileChangePage(w, r, home, name, op, stage, fileRel, to, text, false, msg, false)
	}

	var executable bool
	switch op {
	case "add":
		if sErr := hubapi.NoSecret(fileRel, text); sErr != nil {
			refuse(sErr.Error())
			return
		}
		if cErr := store.CheckAddSkillFile(root, folder, fileRel, text); cErr != nil {
			refuse(formatSkillFileError(cErr))
			return
		}
	case "rename":
		execBit, cErr := store.CheckRenameSkillFile(root, folder, fileRel, to)
		if cErr != nil {
			refuse(formatSkillFileError(cErr))
			return
		}
		executable = execBit
	case "delete":
		if cErr := store.CheckDeleteSkillFile(root, folder, fileRel); cErr != nil {
			refuse(formatSkillFileError(cErr))
			return
		}
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown file operation.")
		return
	}

	if !confirmed {
		s.renderSkillFileChangePage(w, r, home, name, op, "confirm", fileRel, to, text, executable, "", false)
		return
	}

	var paths []string
	var msg string
	var apply func() error
	switch op {
	case "add":
		paths = store.SkillFilesTouched(folder, []string{fileRel})
		msg = fmt.Sprintf("Add %s/%s in Mixtape", name.String(), fileRel)
		apply = func() error { return store.AddSkillFile(root, folder, fileRel, text) }
	case "rename":
		paths = store.SkillFilesTouched(folder, []string{fileRel, to})
		msg = fmt.Sprintf("Rename %s/%s to %s in Mixtape", name.String(), fileRel, to)
		apply = func() error { return store.RenameSkillFile(root, folder, fileRel, to) }
	case "delete":
		paths = store.SkillFilesTouched(folder, []string{fileRel})
		msg = fmt.Sprintf("Delete %s/%s in Mixtape", name.String(), fileRel)
		apply = func() error { return store.DeleteSkillFile(root, folder, fileRel) }
	}
	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   paths,
		Message: msg,
	}}, apply)
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	s.finishEditSave(w, r, fmt.Sprintf("/skills/%s/%s", skillHomeKey(home), name.String()), outcome.SHA, repoKind)
}

func formatSkillNameList(names []string) string {
	switch len(names) {
	case 0:
		return "0 skills"
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return fmt.Sprintf("%d skills", len(names))
	}
}

func (s *Server) handleSkillsConfirm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerPage(w, r); !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	skills := r.URL.Query()["s"]
	if len(skills) == 0 {
		skills = r.URL.Query()["skill"]
	}
	agentID := strings.TrimSpace(r.URL.Query().Get("agent"))
	to := strings.TrimSpace(r.URL.Query().Get("to"))
	back := strings.TrimSpace(r.URL.Query().Get("back"))
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/skills"
	}

	var lines []string
	var validSkills []string
	for _, key := range skills {
		hPart, nPart, has := strings.Cut(key, "/")
		if !has {
			continue
		}
		home, okH := parseSkillHome(hPart)
		slug, sErr := kernel.NewSlug(nPart)
		if !okH || sErr != nil {
			continue
		}
		if _, found := findSkill(snap.Catalog, home, slug); !found {
			continue
		}
		validSkills = append(validSkills, key)
		lines = append(lines, skillFolderRel(home, slug))
	}

	countLbl := webviews.Plural(len(validSkills), "skill", "skills")
	title := "Confirm"
	button := "Confirm"
	danger := false
	switch action {
	case "delete":
		title = "Delete " + countLbl + "?"
		button = "Delete " + countLbl
		danger = true
	case "off":
		who := agentID
		if hk, kErr := kernel.ParseHarnessKind(agentID); kErr == nil {
			who = webviews.ShortHarnessName(hk)
		}
		title = fmt.Sprintf("Turn %s off for %s?", countLbl, who)
		button = "Turn off"
	case "move":
		destLbl := to
		switch to {
		case "private", "global":
			destLbl = "Global"
		case "public":
			destLbl = "Public"
		}
		title = fmt.Sprintf("Move %s to %s?", countLbl, destLbl)
		button = "Move " + countLbl
	}
	page := s.buildPage(r.Header, "/skills", title, snap, "global", false)
	page.BackHref = back
	errMsg := ""
	if len(validSkills) == 0 {
		errMsg = "Pick at least one skill first."
	}
	s.renderPage(w, "confirm.html", webviews.ConfirmPage{
		Page:   page,
		Error:  errMsg,
		Back:   back,
		Action: action,
		Skills: validSkills,
		Lines:  lines,
		Agent:  agentID,
		To:     to,
		Button: button,
		Danger: danger,
	})
}

func (s *Server) handleSkillsBulk(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	action := strings.TrimSpace(form.Get("action"))
	skills := form["s"]
	if len(skills) == 0 {
		skills = form["skill"]
	}
	agentID := strings.TrimSpace(form.Get("agent"))
	to := strings.TrimSpace(form.Get("to"))
	back := strings.TrimSpace(form.Get("back"))
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/skills"
	}
	if len(skills) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Pick at least one skill first.")
		return
	}

	needsConfirm := action == "delete" || action == "off" || action == "move"
	if needsConfirm && form.Get("confirmed") != "1" {
		q := url.Values{}
		q.Set("action", action)
		for _, sk := range skills {
			q.Add("s", sk)
		}
		if agentID != "" {
			q.Set("agent", agentID)
		}
		if to != "" {
			q.Set("to", to)
		}
		q.Set("back", back)
		confirmURL := "/skills/confirm?" + q.Encode()
		if wantsJSON(r.Header) {
			writeJSON(w, http.StatusOK, hubapi.NewDone(confirmURL, false, nil))
			return
		}
		http.Redirect(w, r, confirmURL, http.StatusSeeOther) // #nosec G710 -- internal relative route with url.Values encoding
		return
	}

	type parsedSkill struct {
		home catalog.SkillHome
		slug kernel.Slug
	}
	var chosen []parsedSkill
	for _, key := range skills {
		hPart, nPart, has := strings.Cut(key, "/")
		if !has {
			continue
		}
		home, okH := parseSkillHome(hPart)
		slug, sErr := kernel.NewSlug(nPart)
		if !okH || sErr != nil {
			continue
		}
		chosen = append(chosen, parsedSkill{home: home, slug: slug})
	}
	if len(chosen) == 0 {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Pick at least one skill first.")
		return
	}

	switch action {
	case "delete":
		type repoGroup struct {
			kind  catalog.RepoKind
			root  string
			paths []string
			fulls []string
			names []string
		}
		groups := map[string]*repoGroup{}
		var order []string
		for _, item := range chosen {
			root, repoKind, hasRoot := s.skillRepoRoot(item.home)
			if !hasRoot {
				continue
			}
			folder := skillFolderRel(item.home, item.slug)
			full := filepath.Join(root, filepath.FromSlash(folder))
			g, exists := groups[root]
			if !exists {
				g = &repoGroup{kind: repoKind, root: root}
				groups[root] = g
				order = append(order, root)
			}
			g.paths = append(g.paths, folder)
			g.fulls = append(g.fulls, full)
			g.names = append(g.names, item.slug.String())
		}
		for _, root := range order {
			g, okG := groups[root]
			if !okG || g == nil {
				continue
			}
			msg := fmt.Sprintf("Delete %s in Mixtape", formatSkillNameList(g.names))
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    g.kind,
				Root:    g.root,
				Paths:   g.paths,
				Message: msg,
			}}, func() error {
				for _, full := range g.fulls {
					if err := os.RemoveAll(full); err != nil { // #nosec G703 -- path constrained by validated kernel.Slug under repo root
						return err
					}
				}
				return nil
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
	case "off", "on":
		target, kErr := kernel.ParseHarnessKind(agentID)
		if kErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose an agent first.")
			return
		}
		wantOn := action == "on"
		countLbl := webviews.Plural(len(chosen), "skill", "skills")
		if len(chosen) == 1 {
			countLbl = chosen[0].slug.String()
		}
		msg := fmt.Sprintf("Turn %s %s for %s in Mixtape", countLbl, action, webviews.ShortHarnessName(target))
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
			for _, item := range chosen {
				var rule catalog.Placement
				if item.home.Kind == catalog.SkillHomeProject {
					if pl.Project == nil {
						pl.Project = make(map[kernel.Slug]map[kernel.Slug]catalog.Placement)
					}
					if pl.Project[item.home.Project] == nil {
						pl.Project[item.home.Project] = make(map[kernel.Slug]catalog.Placement)
					}
					rule = pl.Project[item.home.Project][item.slug]
				} else {
					if pl.Global == nil {
						pl.Global = make(map[kernel.Slug]catalog.Placement)
					}
					rule = pl.Global[item.slug]
				}
				filtered := make([]kernel.HarnessKind, 0, len(rule.Off)+1)
				for _, existing := range rule.Off {
					if existing != target {
						filtered = append(filtered, existing)
					}
				}
				if !wantOn {
					filtered = append(filtered, target)
				}
				rule.Off = filtered
				if item.home.Kind == catalog.SkillHomeProject {
					pl.Project[item.home.Project][item.slug] = rule
				} else {
					pl.Global[item.slug] = rule
				}
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
	case "move":
		dstHome, okDst := parseAddGitHubTarget(to)
		if !okDst {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose a destination first.")
			return
		}
		dstRoot, dstRepoKind, hasDst := s.skillRepoRoot(dstHome)
		if !hasDst {
			s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Destination repository not found.")
			return
		}
		destLabel := to
		switch dstHome.Kind {
		case catalog.SkillHomePrivate:
			destLabel = "Global"
		case catalog.SkillHomePublic:
			destLabel = "Public"
		case catalog.SkillHomeProject:
		}
		for _, item := range chosen {
			if item.home == dstHome {
				continue
			}
			srcRoot, srcRepoKind, hasSrc := s.skillRepoRoot(item.home)
			if !hasSrc {
				continue
			}
			srcFolderRel := skillFolderRel(item.home, item.slug)
			dstFolderRel := skillFolderRel(dstHome, item.slug)
			srcDir := filepath.Join(srcRoot, filepath.FromSlash(srcFolderRel))
			dstDir := filepath.Join(dstRoot, filepath.FromSlash(dstFolderRel))

			type copiedFile struct {
				rel  string
				data []byte
				mode os.FileMode
			}
			var toWrite []copiedFile
			var dstPaths []string
			wErr := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, wErr error) error { // #nosec G703 -- srcDir constrained by validated kernel.Slug under repo root
				if wErr != nil || d.IsDir() {
					return wErr
				}
				info, iErr := d.Info()
				if iErr != nil {
					return iErr
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				relFromSrc, rErr := filepath.Rel(srcDir, p)
				if rErr != nil {
					return rErr
				}
				raw, rdErr := safefs.ReadBoundedRegular(p, 4*1024*1024)
				if rdErr != nil {
					return rdErr
				}
				mode := os.FileMode(0o644)
				if info.Mode()&0o111 != 0 {
					mode = 0o755
				}
				dstRel := dstFolderRel + "/" + filepath.ToSlash(relFromSrc)
				toWrite = append(toWrite, copiedFile{rel: dstRel, data: raw, mode: mode})
				dstPaths = append(dstPaths, dstRel)
				return nil
			})
			if wErr != nil || len(toWrite) == 0 {
				continue
			}
			msg := fmt.Sprintf("Move %s to %s in Mixtape", item.slug.String(), destLabel)
			// Commit destination FIRST, then remove from source so nothing is lost on failure.
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    dstRepoKind,
				Root:    dstRoot,
				Paths:   dstPaths,
				Message: msg,
			}}, func() error {
				for _, cf := range toWrite {
					full := filepath.Join(dstRoot, filepath.FromSlash(cf.rel))
					if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
						return mkErr
					}
					if wErr := safefs.WriteAtomicPath(full, cf.data, cf.mode); wErr != nil {
						return wErr
					}
				}
				return nil
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
			if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
				Kind:    srcRepoKind,
				Root:    srcRoot,
				Paths:   []string{srcFolderRel},
				Message: msg,
			}}, func() error {
				_ = dstDir
				return os.RemoveAll(srcDir) // #nosec G703 -- path constrained by validated kernel.Slug under repo root
			}); cErr != nil {
				hubapi.WriteChangeError(w, r, cErr)
				return
			}
		}
	}
	s.finishSave(w, r, back)
}

type claudeOnlySkill struct {
	Project kernel.Slug
	Root    string
	Name    kernel.Slug
	Taken   bool
}

func (s *Server) scanClaudeOnlyProjectSkills() []claudeOnlySkill {
	if s == nil || s.state == nil {
		return nil
	}
	var out []claudeOnlySkill
	for _, p := range s.state.Sources.Projects {
		claudeDir := filepath.Join(p.Root, ".claude", "skills")
		entries, err := os.ReadDir(claudeDir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			name := de.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(claudeDir, name)
			lfi, lErr := os.Lstat(full)
			if lErr != nil || lfi.Mode()&os.ModeSymlink != 0 || !lfi.IsDir() {
				continue
			}
			if _, sErr := os.Stat(filepath.Join(full, "SKILL.md")); sErr != nil {
				continue
			}
			slug, slugErr := kernel.NewSlug(name)
			if slugErr != nil {
				continue
			}
			taken := false
			if _, tErr := os.Lstat(filepath.Join(p.Root, ".agents", "skills", name)); tErr == nil {
				taken = true
			}
			out = append(out, claudeOnlySkill{
				Project: p.Name,
				Root:    p.Root,
				Name:    slug,
				Taken:   taken,
			})
		}
	}
	return out
}

func (s *Server) handleTidyPage(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/skills", "Tidy up", snap, "global", false)
	page.BackHref = "/skills"
	q := r.URL.Query()
	switch {
	case q.Get("unchanged") != "":
		page.Flash = "Nothing was chosen, so nothing changed."
	case q.Get("sent") != "":
		page.Flash = "Tidied"
	case q.Get("saved") != "":
		page.Flash = "Tidied and committed."
	}

	globalSkillByName := make(map[string]catalog.Skill)
	projSkillByKey := make(map[string]catalog.Skill)
	for _, sk := range snap.Catalog.Skills {
		if sk.Home.Kind != catalog.SkillHomeProject {
			if prev, exists := globalSkillByName[sk.Name.String()]; !exists || prev.Home.Kind != catalog.SkillHomePrivate {
				globalSkillByName[sk.Name.String()] = sk
			}
		} else {
			projSkillByKey[sk.Home.Project.String()+"/"+sk.Name.String()] = sk
		}
	}

	var outsideRows []webviews.TidyOutsideRow
	var differsRows []webviews.TidyLinkRow
	for _, o := range snap.Outside.Skills {
		shortPath := s.shortenHome(o.Path)
		if isOutsideSkillKept(snap, o, shortPath) {
			continue
		}
		keepKey := o.Key
		if keepKey == "" {
			keepKey = catalog.KeepKey(catalog.KeepSkill, shortPath)
		}
		if existing, has := globalSkillByName[o.Name]; has {
			oursB, oErr := s.readSkillMDBytes(existing.Path)
			theirsB, tErr := s.readSkillMDBytes(o.Path)
			if oErr == nil && tErr == nil && string(oursB) == string(theirsB) {
				continue
			}
			differsRows = append(differsRows, webviews.TidyLinkRow{
				Name: o.Name,
				Href: "/import/compare?key=" + url.QueryEscape(keepKey),
			})
			continue
		}
		outsideRows = append(outsideRows, webviews.TidyOutsideRow{
			Name:   o.Name,
			Source: shortPath,
			Field:  "outside:" + keepKey,
			Key:    keepKey,
		})
	}

	dups := hubapi.FindTidyDuplicates(snap.Catalog)
	byProjDups := make(map[string][]webviews.TidyDuplicateRow)
	projNamesSet := make(map[string]bool)
	for _, d := range dups {
		gsk := globalSkillByName[d.Name.String()]
		gBytes, gErr := s.readSkillMDBytes(gsk.Path)
		for _, proj := range d.Projects {
			pStr := proj.String()
			projNamesSet[pStr] = true
			psk := projSkillByKey[pStr+"/"+d.Name.String()]
			pBytes, pErr := s.readSkillMDBytes(psk.Path)
			note := fmt.Sprintf("In both Global and %s · copies differ", pStr)
			if gErr == nil && pErr == nil && string(gBytes) == string(pBytes) {
				note = fmt.Sprintf("In both Global and %s · identical", pStr)
			}
			byProjDups[pStr] = append(byProjDups[pStr], webviews.TidyDuplicateRow{
				Name:    d.Name.String(),
				Note:    note,
				Compare: fmt.Sprintf("/import/compare-copies?project=%s&name=%s", url.QueryEscape(pStr), url.QueryEscape(d.Name.String())),
				Field:   "dup:" + pStr + ":" + d.Name.String(),
				ID:      pStr + "/" + d.Name.String(),
			})
		}
	}

	byProjClaude := make(map[string][]webviews.TidyCheckRow)
	for _, co := range s.scanClaudeOnlyProjectSkills() {
		pStr := co.Project.String()
		projNamesSet[pStr] = true
		note := "Only Claude-style agents read .claude/skills"
		if co.Taken {
			note = ".agents/skills already has a folder of that name"
		}
		byProjClaude[pStr] = append(byProjClaude[pStr], webviews.TidyCheckRow{
			Name:     co.Name.String(),
			Note:     note,
			ID:       pStr + "/" + co.Name.String(),
			Disabled: co.Taken,
		})
	}

	byProjSwitchedOff := make(map[string][]webviews.TidyCheckRow)
	for _, sw := range snap.Outside.SwitchedOff {
		pStr := sw.Project.String()
		projNamesSet[pStr] = true
		for _, agent := range sw.Agents {
			byProjSwitchedOff[pStr] = append(byProjSwitchedOff[pStr], webviews.TidyCheckRow{
				ID:   fmt.Sprintf("%s/%s/%s", pStr, sw.Name.String(), agent.ID()),
				Name: sw.Name.String(),
				Note: "Off for " + webviews.ShortHarnessName(agent),
			})
		}
	}

	projNames := make([]string, 0, len(projNamesSet))
	for pn := range projNamesSet {
		projNames = append(projNames, pn)
	}
	sort.Strings(projNames)
	var projSections []webviews.TidyProjectSection
	romanIdx := 1
	if len(outsideRows) > 0 || len(differsRows) > 0 {
		romanIdx = 2
	}
	for _, pname := range projNames {
		projSections = append(projSections, webviews.TidyProjectSection{
			Num:         romanNum(romanIdx),
			Name:        pname,
			Duplicates:  byProjDups[pname],
			ClaudeOnly:  byProjClaude[pname],
			SwitchedOff: byProjSwitchedOff[pname],
		})
		romanIdx++
	}
	s.renderPage(w, "tidy.html", webviews.TidyPage{
		Page: page,
		V: webviews.TidyView{
			Outside:  outsideRows,
			Differs:  differsRows,
			Projects: projSections,
		},
	})
}

func (s *Server) handleTidyRun(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}

	// Collect choices from form fields.
	var bringKeys []string
	var leaveKeys []string
	dropProjDups := make(map[string][]kernel.Slug)
	var dropGlobal []struct {
		home catalog.SkillHome
		name kernel.Slug
	}
	shareByProj := make(map[string][]kernel.Slug)

	dups := hubapi.FindTidyDuplicates(snap.Catalog)
	dupGlobalHome := make(map[string]catalog.SkillHome)
	for _, d := range dups {
		dupGlobalHome[d.Name.String()] = d.GlobalHome
	}

	for k, vals := range form {
		if len(vals) == 0 || vals[0] == "" {
			continue
		}
		v := vals[0]
		switch {
		case strings.HasPrefix(k, "outside:"):
			if rest, okP := strings.CutPrefix(v, "bring:"); okP && rest != "" {
				bringKeys = append(bringKeys, rest)
			} else if rest, okP := strings.CutPrefix(v, "leave:"); okP && rest != "" {
				leaveKeys = append(leaveKeys, rest)
			}
		case strings.HasPrefix(k, "dup:"):
			if rest, okP := strings.CutPrefix(v, "keep-global:"); okP {
				pStr, nStr, has := strings.Cut(rest, "/")
				if has {
					if nSlug, nErr := kernel.NewSlug(nStr); nErr == nil {
						dropProjDups[pStr] = append(dropProjDups[pStr], nSlug)
					}
				}
			} else if rest, okP := strings.CutPrefix(v, "keep-project:"); okP {
				_, nStr, has := strings.Cut(rest, "/")
				if has {
					if gh, hasGH := dupGlobalHome[nStr]; hasGH {
						if nSlug, nErr := kernel.NewSlug(nStr); nErr == nil {
							dropGlobal = append(dropGlobal, struct {
								home catalog.SkillHome
								name kernel.Slug
							}{home: gh, name: nSlug})
						}
					}
				}
			}
		}
	}
	for _, v := range form["share"] {
		pStr, nStr, has := strings.Cut(v, "/")
		if !has {
			continue
		}
		if nSlug, nErr := kernel.NewSlug(nStr); nErr == nil {
			shareByProj[pStr] = append(shareByProj[pStr], nSlug)
		}
	}

	type fileWrite struct {
		full string
		data []byte
		mode os.FileMode
	}
	var allRepos []store.RepoChange
	var removes []string
	var writes []fileWrite
	var dropHomes []struct {
		home catalog.SkillHome
		name kernel.Slug
	}
	hasKnowledgeChange := false

	// 1. Public skills removals.
	var droppedPublic []kernel.Slug
	var droppedPrivate []kernel.Slug
	seenDropPub := map[string]bool{}
	seenDropPriv := map[string]bool{}
	for _, dg := range dropGlobal {
		switch dg.home.Kind {
		case catalog.SkillHomePublic:
			if !seenDropPub[dg.name.String()] {
				seenDropPub[dg.name.String()] = true
				droppedPublic = append(droppedPublic, dg.name)
				dropHomes = append(dropHomes, dg)
			}
		case catalog.SkillHomePrivate:
			if !seenDropPriv[dg.name.String()] {
				seenDropPriv[dg.name.String()] = true
				droppedPrivate = append(droppedPrivate, dg.name)
				dropHomes = append(dropHomes, dg)
			}
		case catalog.SkillHomeProject:
		}
	}
	if len(droppedPublic) > 0 && s.state.Sources.PublicSkills != "" {
		var pPaths []string
		for _, n := range droppedPublic {
			rel := n.String()
			pPaths = append(pPaths, rel)
			removes = append(removes, filepath.Join(s.state.Sources.PublicSkills, filepath.FromSlash(rel)))
		}
		allRepos = append(allRepos, store.RepoChange{
			Kind:    catalog.RepoPublicSkills{},
			Root:    s.state.Sources.PublicSkills,
			Paths:   pPaths,
			Message: fmt.Sprintf("Tidy up: remove %s from public skills", webviews.Plural(len(droppedPublic), "duplicate", "duplicates")),
		})
	}

	// 2. Knowledge changes: bring outside skills, drop private duplicates, update placements.toml.
	var kPaths []string
	var kParts []string
	broughtCount := 0
	sort.Strings(bringKeys)
	for _, bk := range bringKeys {
		chosen := s.findOutsideSkillByKey(snap, bk)
		if chosen == nil {
			continue
		}
		slug, sErr := kernel.NewSlug(chosen.Name)
		if sErr != nil {
			continue
		}
		dstFolderRel := skillFolderRel(catalog.SkillHome{Kind: catalog.SkillHomePrivate}, slug)
		files, paths, cErr := collectRealSkillFiles(chosen.Path, dstFolderRel)
		if cErr != nil || len(files) == 0 {
			continue
		}
		for _, f := range files {
			writes = append(writes, fileWrite{
				full: filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(f.rel)),
				data: f.data,
				mode: f.mode,
			})
		}
		kPaths = append(kPaths, paths...)
		broughtCount++
	}
	if broughtCount > 0 {
		kParts = append(kParts, fmt.Sprintf("import %s", webviews.Plural(broughtCount, "skill", "skills")))
	}
	if len(droppedPrivate) > 0 {
		for _, n := range droppedPrivate {
			rel := filepath.ToSlash(filepath.Join("skills", n.String()))
			kPaths = append(kPaths, rel)
			removes = append(removes, filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel)))
		}
		kParts = append(kParts, fmt.Sprintf("remove %s from Global", webviews.Plural(len(droppedPrivate), "duplicate", "duplicates")))
	}
	for pStr, slugs := range dropProjDups {
		pSlug, pErr := kernel.NewSlug(pStr)
		if pErr != nil {
			continue
		}
		if pMap, hasP := snap.Catalog.Placements.Project[pSlug]; hasP {
			for _, n := range slugs {
				if _, exists := pMap[n]; exists {
					dropHomes = append(dropHomes, struct {
						home catalog.SkillHome
						name kernel.Slug
					}{home: catalog.SkillHome{Kind: catalog.SkillHomeProject, Project: pSlug}, name: n})
				}
			}
		}
	}
	type reenableItem struct {
		project kernel.Slug
		name    kernel.Slug
		agent   kernel.HarnessKind
	}
	var onItems []reenableItem
	for _, v := range form["on"] {
		parts := strings.Split(v, "/")
		if len(parts) != 3 {
			continue
		}
		pSlug, pErr := kernel.NewSlug(parts[0])
		nSlug, nErr := kernel.NewSlug(parts[1])
		hk, hErr := kernel.ParseHarnessKind(parts[2])
		if pErr == nil && nErr == nil && hErr == nil {
			onItems = append(onItems, reenableItem{project: pSlug, name: nSlug, agent: hk})
		}
	}

	needPlacements := len(leaveKeys) > 0 || len(dropHomes) > 0 || len(onItems) > 0
	if len(leaveKeys) > 0 {
		kParts = append(kParts, fmt.Sprintf("leave %s outside", webviews.Plural(len(leaveKeys), "skill", "skills")))
	}
	if len(dropHomes) > 0 {
		kParts = append(kParts, fmt.Sprintf("forget %s", webviews.Plural(len(dropHomes), "dropped copy", "dropped copies")))
	}
	if len(onItems) > 0 {
		kParts = append(kParts, fmt.Sprintf("turn %s back on", webviews.Plural(len(onItems), "skill", "skills")))
	}
	if needPlacements {
		kPaths = append(kPaths, catalog.PlacementsFile)
	}
	if len(kPaths) > 0 {
		hasKnowledgeChange = true
		allRepos = append(allRepos, store.RepoChange{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   kPaths,
			Message: "Tidy up: " + strings.Join(kParts, ", "),
		})
	}

	// 3. Project repo changes.
	projRootByName := make(map[string]string)
	for _, p := range s.state.Sources.Projects {
		projRootByName[p.Name.String()] = p.Root
	}
	touchedProjs := make(map[string]bool)
	for p := range dropProjDups {
		touchedProjs[p] = true
	}
	for p := range shareByProj {
		touchedProjs[p] = true
	}
	sortedProjs := make([]string, 0, len(touchedProjs))
	for p := range touchedProjs {
		sortedProjs = append(sortedProjs, p)
	}
	sort.Strings(sortedProjs)
	for _, pStr := range sortedProjs {
		pRoot, okRoot := projRootByName[pStr]
		pSlug, pErr := kernel.NewSlug(pStr)
		if !okRoot || pErr != nil {
			continue
		}
		var pPaths []string
		var pWhat []string
		dropped := 0
		for _, n := range dropProjDups[pStr] {
			rel := filepath.ToSlash(filepath.Join(".agents", "skills", n.String()))
			pPaths = append(pPaths, rel)
			removes = append(removes, filepath.Join(pRoot, filepath.FromSlash(rel)))
			dropped++
		}
		if dropped > 0 {
			pWhat = append(pWhat, fmt.Sprintf("drop %s also in Global", webviews.Plural(dropped, "copy", "copies")))
		}
		moved := 0
		for _, n := range shareByProj[pStr] {
			fromRel := filepath.ToSlash(filepath.Join(".claude", "skills", n.String()))
			toRel := filepath.ToSlash(filepath.Join(".agents", "skills", n.String()))
			files, dstPaths, cErr := collectRealSkillFiles(filepath.Join(pRoot, filepath.FromSlash(fromRel)), toRel)
			if cErr != nil || len(files) == 0 {
				continue
			}
			for _, f := range files {
				writes = append(writes, fileWrite{
					full: filepath.Join(pRoot, filepath.FromSlash(f.rel)),
					data: f.data,
					mode: f.mode,
				})
			}
			pPaths = append(pPaths, dstPaths...)
			pPaths = append(pPaths, fromRel)
			removes = append(removes, filepath.Join(pRoot, filepath.FromSlash(fromRel)))
			moved++
		}
		if moved > 0 {
			pWhat = append(pWhat, fmt.Sprintf("move %s to .agents/skills", webviews.Plural(moved, "skill", "skills")))
		}
		if len(pPaths) > 0 {
			allRepos = append(allRepos, store.RepoChange{
				Kind:    catalog.RepoProject{Slug: pSlug},
				Root:    pRoot,
				Paths:   pPaths,
				Message: fmt.Sprintf("Tidy up %s: %s", pStr, strings.Join(pWhat, ", ")),
			})
		}
	}

	if len(allRepos) == 0 {
		http.Redirect(w, r, "/skills/tidy?unchanged=1", http.StatusSeeOther)
		return
	}

	outcome, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), allRepos, func() error {
		for _, fw := range writes {
			if mkErr := os.MkdirAll(filepath.Dir(fw.full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
				return mkErr
			}
			if wErr := safefs.WriteAtomicPath(fw.full, fw.data, fw.mode); wErr != nil {
				return wErr
			}
		}
		for _, rem := range removes {
			if rErr := os.RemoveAll(rem); rErr != nil {
				return rErr
			}
		}
		if needPlacements {
			if pErr := store.RewritePlacements(s.state.Sources.Knowledge, func(pl *catalog.Placements) error {
				for _, lk := range leaveKeys {
					if !slices.Contains(pl.Keep.Items, lk) {
						pl.Keep.Items = append(pl.Keep.Items, lk)
					}
				}
				for _, dh := range dropHomes {
					pl.Remove(dh.home, dh.name)
				}
				for _, oi := range onItems {
					home := catalog.ProjectHome(oi.project)
					rule := pl.Of(home, oi.name)
					filtered := make([]kernel.HarnessKind, 0, len(rule.Off))
					for _, existing := range rule.Off {
						if existing != oi.agent {
							filtered = append(filtered, existing)
						}
					}
					rule.Off = filtered
					pl.Set(home, oi.name, rule)
				}
				return nil
			}); pErr != nil {
				return pErr
			}
		}
		return nil
	})
	if cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	if hasKnowledgeChange {
		s.finishSave(w, r, "/skills/tidy")
		return
	}
	sha := outcome.SHA
	if sha == "" {
		sha = "1"
	}
	target := "/skills/tidy?saved=" + url.QueryEscape(sha)
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, hubapi.NewDone(target, false, nil))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// ---------------------------------------------------------------- Skill Updates (auto-update & single-skill preview)

func (s *Server) handleSkillUpdatesAuto(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	scope := strings.TrimSpace(form.Get("scope"))
	mode := strings.TrimSpace(form.Get("mode"))
	wantOn := mode == "on" || mode == "1" || mode == "true"
	msg := "Turn auto-update off in Mixtape"
	if wantOn {
		msg = "Turn auto-update on in Mixtape"
	}
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), msg, func(pl *catalog.Placements) error {
		if scope == "" || scope == "all" {
			pl.Updates.AutoUpdateAll = wantOn
			return nil
		}
		homePart, namePart, hasSlash := strings.Cut(scope, "/")
		if !hasSlash {
			return nil
		}
		slug, sErr := kernel.NewSlug(namePart)
		if sErr != nil {
			return sErr
		}
		sc := kernel.GlobalScope()
		if homePart != "private" && homePart != "public" && homePart != "global" {
			if pSlug, pErr := kernel.NewSlug(strings.TrimPrefix(homePart, "project:")); pErr == nil {
				sc = kernel.ProjectScope(pSlug)
			}
		}
		if mode == "default" {
			pl.SetAutoUpdate(sc, slug, nil)
		} else {
			v := wantOn
			pl.SetAutoUpdate(sc, slug, &v)
		}
		return nil
	}); cErr != nil {
		hubapi.WriteChangeError(w, r, cErr)
		return
	}
	back := strings.TrimSpace(form.Get("next"))
	if back == "" {
		back = strings.TrimSpace(form.Get("back"))
	}
	if back == "" {
		back = "/skills/updates"
	}
	s.finishSave(w, r, back)
}

// ---------------------------------------------------------------- Import Handlers

func (s *Server) handleImportOverview(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/skills#outside", http.StatusSeeOther)
}

func (s *Server) readSkillMDBytes(p string) ([]byte, error) {
	if s != nil && s.state != nil && s.state.Sources.Home != "" {
		if p == "~" {
			p = s.state.Sources.Home
		} else if strings.HasPrefix(p, "~/") {
			p = filepath.Join(s.state.Sources.Home, filepath.FromSlash(strings.TrimPrefix(p, "~/")))
		}
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	if filepath.Base(p) == "SKILL.md" {
		return safefs.ReadBoundedRegular(p, 1024*1024)
	}
	target := filepath.Join(p, "SKILL.md")
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	return safefs.ReadBoundedRegular(target, 1024*1024)
}

func collectRealSkillFiles(srcDir, dstFolderRel string) ([]struct {
	rel  string
	data []byte
	mode os.FileMode
}, []string, error) {
	resolved, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		resolved = srcDir
	}
	var out []struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	var paths []string
	walkErr := filepath.WalkDir(resolved, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".git") {
				return filepath.SkipDir
			}
			return nil
		}
		info, iErr := os.Stat(p)
		if iErr != nil {
			return iErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, rErr := filepath.Rel(resolved, p)
		if rErr != nil {
			return rErr
		}
		raw, rdErr := safefs.ReadBoundedRegular(p, 4*1024*1024)
		if rdErr != nil {
			return rdErr
		}
		if sErr := hubapi.NoSecret(rel, string(raw)); sErr != nil {
			return sErr
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		fullRel := dstFolderRel + "/" + filepath.ToSlash(rel)
		out = append(out, struct {
			rel  string
			data []byte
			mode os.FileMode
		}{rel: fullRel, data: raw, mode: mode})
		paths = append(paths, fullRel)
		return nil
	})
	return out, paths, walkErr
}

func (s *Server) findOutsideSkillByKey(snap *hubapi.Snapshot, key string) *store.OutsideSkill {
	unesc, uErr := url.QueryUnescape(key)
	if uErr != nil {
		unesc = ""
	}
	for i := range snap.Outside.Skills {
		osItem := &snap.Outside.Skills[i]
		shortPath := s.shortenHome(osItem.Path)
		keepKey := osItem.Key
		if keepKey == "" {
			keepKey = catalog.KeepKey(catalog.KeepSkill, shortPath)
		}
		if osItem.Key == key || keepKey == key || (unesc != "" && (osItem.Key == unesc || keepKey == unesc)) {
			return osItem
		}
	}
	return nil
}

func (s *Server) importOutsideSkill(w http.ResponseWriter, r *http.Request, replace bool) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	allowToolVal := strings.TrimSpace(form.Get("allow_tool"))
	allowTool := allowToolVal == "1" || allowToolVal == "true" || allowToolVal == "on"
	if allowTool {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmImportToolSkill) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to copy a tool-managed skill into Mixtape.")
			return
		}
	}
	key := strings.TrimSpace(form.Get("key"))
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	chosen := s.findOutsideSkillByKey(snap, key)
	if chosen == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Outside skill not found.")
		return
	}
	if chosen.Blocked != "" {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, chosen.Blocked+"; Mixtape doesn't bring it in.")
		return
	}
	if chosen.Place.Kind == store.PlaceClaudePlugin || chosen.Place.Kind == store.PlaceCodexSystem {
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, "Built-in agent skill; Mixtape doesn't bring it in.")
		return
	}
	if chosen.Place.Kind == store.PlaceTool && !allowTool {
		toolName := formatSkillToolName(chosen.Place.Tool)
		msg := "Installed by a tool; Mixtape doesn't bring it in."
		if toolName != "" {
			msg = fmt.Sprintf("Installed by %s; Mixtape doesn't bring it in.", toolName)
		}
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, msg)
		return
	}
	slug, sErr := kernel.NewSlug(chosen.Name)
	if sErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid skill name.")
		return
	}
	dstHome := catalog.SkillHome{Kind: catalog.SkillHomePrivate}
	if to := strings.TrimSpace(form.Get("to")); to != "" && to != "private" && to != "global" {
		if pSlug, pErr := kernel.NewSlug(to); pErr == nil {
			dstHome = catalog.SkillHome{Kind: catalog.SkillHomeProject, Project: pSlug}
		}
	}
	root, repoKind, hasRoot := s.skillRepoRoot(dstHome)
	if !hasRoot {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Target repository not found.")
		return
	}
	dstFolderRel := skillFolderRel(dstHome, slug)
	files, paths, cErr := collectRealSkillFiles(chosen.Path, dstFolderRel)
	if cErr != nil || len(files) == 0 {
		msg := "Could not read skill files."
		if cErr != nil {
			msg = cErr.Error()
		}
		s.writeForbiddenOrJSON(w, r, http.StatusConflict, msg)
		return
	}
	shown := s.shortenHome(chosen.Path)
	msg := fmt.Sprintf("Bring %s into Mixtape from %s", slug.String(), shown)
	if replace {
		msg = fmt.Sprintf("Take %s's copy of %s into Mixtape", shown, slug.String())
	}
	if _, commitErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   paths,
		Message: msg,
	}}, func() error {
		dstDir := filepath.Join(root, filepath.FromSlash(dstFolderRel))
		if replace {
			ignoreErr(os.RemoveAll(dstDir))
		}
		for _, f := range files {
			full := filepath.Join(root, filepath.FromSlash(f.rel))
			if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
				return mkErr
			}
			if wErr := safefs.WriteAtomicPath(full, f.data, f.mode); wErr != nil {
				return wErr
			}
		}
		return nil
	}); commitErr != nil {
		hubapi.WriteChangeError(w, r, commitErr)
		return
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportSkill(w http.ResponseWriter, r *http.Request) {
	s.importOutsideSkill(w, r, false)
}

func (s *Server) handleImportSkillTheirs(w http.ResponseWriter, r *http.Request) {
	s.importOutsideSkill(w, r, true)
}

func (s *Server) handleImportAllSkills(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	existing := make(map[string]bool)
	for _, sk := range snap.Catalog.Skills {
		if sk.Home.Kind != catalog.SkillHomeProject {
			existing[sk.Name.String()] = true
		}
	}
	type pendingWrite struct {
		rel  string
		data []byte
		mode os.FileMode
	}
	var allWrites []pendingWrite
	var allPaths []string
	importedNames := make(map[string]bool)
	for _, osItem := range snap.Outside.Skills {
		shortPath := s.shortenHome(osItem.Path)
		if isOutsideSkillKept(snap, osItem, shortPath) ||
			osItem.Place.Kind == store.PlaceTool ||
			osItem.Place.Kind == store.PlaceClaudePlugin ||
			osItem.Place.Kind == store.PlaceCodexSystem ||
			osItem.Blocked != "" ||
			existing[osItem.Name] ||
			importedNames[osItem.Name] {
			continue
		}
		slug, sErr := kernel.NewSlug(osItem.Name)
		if sErr != nil {
			continue
		}
		dstFolderRel := skillFolderRel(catalog.SkillHome{Kind: catalog.SkillHomePrivate}, slug)
		files, paths, cErr := collectRealSkillFiles(osItem.Path, dstFolderRel)
		if cErr != nil || len(files) == 0 {
			continue
		}
		for _, f := range files {
			allWrites = append(allWrites, pendingWrite{rel: f.rel, data: f.data, mode: f.mode})
		}
		allPaths = append(allPaths, paths...)
		importedNames[osItem.Name] = true
	}

	// Also collect clean staged remote skill proposals (non-tool, non-secret, not kept, not already in Mixtape).
	var remotePropIDs []string
	if s.state.Writer != nil {
		keepItems := snap.Catalog.Placements.Keep.Items
		for _, p := range s.state.Writer.Proposals.Waiting() {
			if p.Proposal.Kind != catalog.ProposalSkill {
				continue
			}
			if existing[p.Proposal.Name] || importedNames[p.Proposal.Name] {
				continue
			}
			if p.Proposal.Found != "" && slices.Contains(keepItems, catalog.RemoteKeepKey(catalog.KeepSkill, p.Machine, p.Proposal.Found)) {
				continue
			}
			// Skip tool-owned remote skills in Import all.
			isTool := false
			for _, cl := range s.state.Writer.Clients.List() {
				if cl.ID != p.ClientID || cl.Report == nil {
					continue
				}
				for _, rs := range cl.Report.Outside {
					if rs.Name == p.Proposal.Name && rs.ToolOwner != nil && *rs.ToolOwner != "" {
						isTool = true
						break
					}
				}
			}
			if isTool {
				continue
			}
			slug, sErr := kernel.NewSlug(p.Proposal.Name)
			if sErr != nil {
				continue
			}
			if vErr := hubapi.ValidateProposal(p.Proposal); vErr != nil {
				continue
			}
			dstFolderRel := skillFolderRel(catalog.SkillHome{Kind: catalog.SkillHomePrivate}, slug)
			if _, stErr := os.Lstat(filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(dstFolderRel))); stErr == nil {
				continue
			}
			files, dErr := p.DecodeFiles()
			if dErr != nil || len(files) == 0 {
				continue
			}
			propWrites := make([]pendingWrite, 0, len(files))
			propPaths := make([]string, 0, len(files))
			safe := true
			for _, f := range files {
				if err := catalog.CheckProposalPath(f.Path); err != nil {
					safe = false
					break
				}
				if f.Executable || catalog.IsScriptPath(f.Path) || harness.StartsByItself(strings.Split(f.Path, "/")) {
					safe = false
					break
				}
				if utf8.Valid(f.Data) {
					text := string(f.Data)
					if err := hubapi.NoSecret(f.Path, text); err != nil {
						safe = false
						break
					}
					if len(scan.Scan(text, scan.FormatOf(f.Path))) > 0 {
						safe = false
						break
					}
				}
				rel := dstFolderRel + "/" + f.Path
				propWrites = append(propWrites, pendingWrite{rel: rel, data: f.Data, mode: 0o644})
				propPaths = append(propPaths, rel)
			}
			if !safe || len(propWrites) == 0 {
				continue
			}
			allWrites = append(allWrites, propWrites...)
			allPaths = append(allPaths, propPaths...)
			importedNames[p.Proposal.Name] = true
			remotePropIDs = append(remotePropIDs, p.ID)
		}
		if len(remotePropIDs) > 0 {
			if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmImportAllSkills) {
				s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to import remote skills.")
				return
			}
		}
	}
	if len(allWrites) > 0 {
		if _, cErr := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   allPaths,
			Message: "Import skills into Mixtape",
		}}, func() error {
			for _, pw := range allWrites {
				full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(pw.rel))
				if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree skill folder
					return mkErr
				}
				if wErr := safefs.WriteAtomicPath(full, pw.data, pw.mode); wErr != nil {
					return wErr
				}
			}
			return nil
		}); cErr != nil {
			hubapi.WriteChangeError(w, r, cErr)
			return
		}
		for _, pid := range remotePropIDs {
			ignoreErr(s.state.Writer.Proposals.MarkDecided(pid, catalog.ProposalApproved, "Approved", nowUnix()))
		}
	}
	back := form.Get("back")
	if back == "" {
		back = "/skills"
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportKeep(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	key := strings.TrimSpace(form.Get("key"))
	if key != "" {
		if _, err := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, form.Get("csrf")), "Leave "+key+" outside Mixtape", func(pl *catalog.Placements) error {
			for _, existing := range pl.Keep.Items {
				if existing == key {
					return nil
				}
			}
			pl.Keep.Items = append(pl.Keep.Items, key)
			return nil
		}); err != nil {
			hubapi.WriteChangeError(w, r, err)
			return
		}
	}
	back := form.Get("back")
	if back == "" {
		switch {
		case strings.HasPrefix(key, "mcp:"):
			back = "/mcp?done=kept"
		case strings.HasPrefix(key, "hook:"):
			back = "/hooks?done=kept"
		case strings.HasPrefix(key, "memory:"):
			if scope := strings.TrimSpace(form.Get("scope")); scope != "" && scope != "global" {
				back = "/memory?scope=" + url.QueryEscape(scope) + "&done=kept"
			} else {
				back = "/memory?done=kept"
			}
		case strings.HasPrefix(key, "instruction:"):
			back = "/instructions?done=kept"
		default:
			back = "/skills?done=kept"
		}
	}
	s.finishSave(w, r, back)
}

func (s *Server) handleImportCompare(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	chosen := s.findOutsideSkillByKey(snap, key)
	if chosen == nil {
		s.handleNotFound(w, r)
		return
	}
	theirs, tErr := s.readSkillMDBytes(chosen.Path)
	ignoreErr(tErr)
	ours := ""
	for _, sk := range snap.Catalog.Skills {
		if sk.Home.Kind != catalog.SkillHomeProject && sk.Name.String() == chosen.Name {
			if raw, rErr := s.readSkillMDBytes(sk.Path); rErr == nil {
				ours = string(raw)
			}
			break
		}
	}
	shortPath := s.shortenHome(chosen.Path)
	keepKey := chosen.Key
	if keepKey == "" {
		keepKey = catalog.KeepKey(catalog.KeepSkill, shortPath)
	}
	page := s.buildPage(r.Header, "/skills", "Compare "+chosen.Name, snap, "global", false)
	page.BackHref = "/skills"
	s.renderPage(w, "compare.html", webviews.ComparePage{
		Page: page,
		V: webviews.CompareView{
			Left:  "In Mixtape",
			Right: shortPath,
			Files: []webviews.CompareFileRow{{Name: "SKILL.md", State: "differs", Label: "Differs"}},
			Texts: []webviews.CompareTextBlock{{Num: "II", Name: "SKILL.md", Left: ours, Right: string(theirs)}},
			Key:   keepKey,
			Take:  "/import/skill/theirs",
			Back:  "/skills",
		},
	})
}

func (s *Server) handleCompareCopies(w http.ResponseWriter, r *http.Request) {
	proj := strings.TrimSpace(r.URL.Query().Get("project"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if proj == "" || name == "" {
		s.handleImportCompare(w, r)
		return
	}
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	var globalCopy, projCopy string
	foundG, foundP := false, false
	for _, sk := range snap.Catalog.Skills {
		if sk.Name.String() != name {
			continue
		}
		if sk.Home.Kind != catalog.SkillHomeProject {
			if raw, rErr := s.readSkillMDBytes(sk.Path); rErr == nil {
				globalCopy = string(raw)
				foundG = true
			}
		} else if sk.Home.Project.String() == proj {
			if raw, rErr := s.readSkillMDBytes(sk.Path); rErr == nil {
				projCopy = string(raw)
				foundP = true
			}
		}
	}
	if !foundG && !foundP {
		s.handleNotFound(w, r)
		return
	}
	state := "differs"
	label := "Differs"
	if globalCopy == projCopy {
		state = "same"
		label = "Identical"
	}
	page := s.buildPage(r.Header, "/skills", "Compare "+name, snap, "global", false)
	page.BackHref = "/skills/tidy"
	s.renderPage(w, "compare.html", webviews.ComparePage{
		Page: page,
		V: webviews.CompareView{
			Left:  "Global",
			Right: proj,
			Files: []webviews.CompareFileRow{{Name: "SKILL.md", State: state, Label: label}},
			Texts: []webviews.CompareTextBlock{{Num: "II", Name: "SKILL.md", Left: globalCopy, Right: projCopy}},
			Back:  "/skills/tidy",
		},
	})
}
