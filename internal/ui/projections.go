package ui

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// ---------------------------------------------------------------- Navigation Projection

// NavProjectionInput configures the canonical left-rail navigation projection
// shared by Web Hub (internal/web/server.go) and Desktop (internal/ui/source.go).
type NavProjectionInput struct {
	State        *hubapi.State
	ActiveRoute  string
	Scope        string // optional scope carry for Web URLs (/skills, /instructions, /memory)
	IncludeShell bool   // include Home and Settings shell endpoints (for Desktop Shell.Nav)
	BoardEnabled bool   // fallback when State == nil (offline LocalSource)
	BoardNeeds   int    // fallback when State == nil (offline LocalSource)
	CookiesOn    bool   // fallback when State == nil (offline LocalSource)
	ArtifactsOn  bool   // fallback when State == nil (offline LocalSource)
}

func carryNavScope(href, scope string) string {
	if scope == "" || scope == "global" {
		return href
	}
	supportsAll := href == "/skills" || href == "/instructions"
	supportsAgent := href == "/instructions" || href == "/memory"
	scopedPage := href == "/skills" || href == "/instructions" || href == "/memory"
	if !scopedPage || (scope == "all" && !supportsAll) {
		return href
	}
	if strings.HasPrefix(scope, "agent:") && !supportsAgent {
		return href
	}
	return href + "?scope=" + url.QueryEscape(scope)
}

// ProjectNav computes the canonical sidebar navigation list in exact rail order:
// Board -> sep -> Skills, Instructions, Memory, Hooks, MCP[, Cookies] -> sep ->
// Machines, Agents[, Artifacts]. Board carries an amber needs-you badge ONLY
// when needs > 0; zero non-Board items carry count pills; Artifacts is gated
// through State.ArtifactsActive() when live.
func ProjectNav(in NavProjectionInput) []coreui.NavItem {
	boardEnabled := in.BoardEnabled
	boardNeeds := in.BoardNeeds
	cookiesOn := in.CookiesOn
	artifactsOn := in.ArtifactsOn

	if in.State != nil {
		boardEnabled = in.State.Board != nil
		if in.State.Board != nil {
			boardNeeds = 0
			for _, rep := range in.State.Board.ListReports() {
				boardNeeds += len(rep.WaitingOnYou)
			}
		} else {
			boardNeeds = 0
		}
		cookiesOn = in.State.Writer != nil && in.State.Writer.Settings().Cookies && in.State.Cookies != nil
		artifactsOn = in.State.ArtifactsActive() != nil
	}

	activeMeta, hasMeta := coreui.RouteByPath(in.ActiveRoute)
	var nav []coreui.NavItem
	hasBoard := false

	for _, r := range coreui.CanonicalRoutes {
		if r.ID == "this-machine" {
			continue
		}
		if !in.IncludeShell && (r.ID == "home" || r.ID == "settings") {
			continue
		}
		if r.ID == "board" && !boardEnabled {
			continue
		}
		if r.OptIn {
			if r.ID == "cookies" && !cookiesOn {
				continue
			}
			if r.ID == "artifacts" && !artifactsOn {
				continue
			}
		}
		route := r.Path
		if in.Scope != "" {
			route = carryNavScope(route, in.Scope)
		}
		item := coreui.NavItem{
			ID:     r.ID,
			Label:  r.Title,
			Route:  route,
			Stripe: r.Stripe,
			Icon:   r.Icon,
			Group:  r.Group,
			Active: hasMeta && activeMeta.ID == r.ID,
		}
		switch r.ID {
		case "board":
			hasBoard = true
			item.Stripe = "board"
			if boardNeeds > 0 {
				item.Count = boardNeeds
				item.BadgeTone = coreui.ToneWarn
			}
		case "skills":
			item.Sep = hasBoard
		case "machines":
			item.Sep = true
		}
		nav = append(nav, item)
	}
	return nav
}

// ---------------------------------------------------------------- Home Projection

// HomeProjectionInput supplies state and snapshot inputs for projecting the
// canonical Home screen shared by Web Hub and Desktop.
type HomeProjectionInput struct {
	State               *hubapi.State
	Catalog             *catalog.StoreCatalog
	Outside             *store.Outside
	DismissedFlags      map[string]struct{}
	HubName             string
	SignedIn            bool
	SyncState           coreui.SyncState
	UnsentCount         int
	CookiesOn           bool // fallback when State == nil (offline)
	ArtifactsOn         bool // fallback when State == nil (offline)
	LocalArtifactCount  int  // fallback when State == nil (offline)
	SkillUpdateStatuses map[string]SkillUpdateStatus
	NowUnix             int64
}

// BoardNeedsProjection describes the top Work Board attention banner on Home.
type BoardNeedsProjection struct {
	Count       int
	Heading     string
	TopHeadline string
	TopContext  string
	Body        string
}

// StartStepProjection describes one step in the 3-step Get started checklist.
type StartStepProjection struct {
	Num          int
	ID           string
	Title        string
	Detail       string
	Done         bool
	Primary      bool
	OfferKind    string // "none", "link", "verify"
	OfferLabel   string
	OfferRoute   string // canonical Desktop route
	OfferWebHref string // Web Hub href (may include anchors or /signin?next=...)
	ActionID     string // mutation action ID when OfferKind == "verify"
}

// StartGuideProjection describes the 3-step Get started checklist when incomplete.
type StartGuideProjection struct {
	Done     int
	Steps    []StartStepProjection
	Verifies bool
}

// HomeSyncNoticeProjection describes the Sync status row inside To review.
type HomeSyncNoticeProjection struct {
	Kind        string // "paused", "off", "needs-tap"
	Title       string
	Text        string
	BadgeLabel  string
	ActionLabel string
	Sends       bool
}

// FlaggedItemProjection describes one non-dismissed content-scanner flag on Home.
type FlaggedItemProjection struct {
	RowID   string
	Kind    string // "skill", "instruction", "memory", "hook"
	What    string // "Skill", "Instructions", "Memory note", "Hook"
	Name    string
	Summary string
	Stripe  string
	Route   string // canonical Desktop route
	WebHref string // Web Hub href
}

// HomeHookRepairProjection describes one global hook calling a script outside Mixtape.
type HomeHookRepairProjection struct {
	Name        string
	Action      string // "script", "machine", "pair"
	Script      string
	Why         string
	Title       string
	Subtitle    string
	Route       string
	NeedsRepair bool
}

// HomeHeldUpdateProjection describes a held GitHub skill update waiting in To review.
type HomeHeldUpdateProjection struct {
	RowID   string
	Name    string
	Reason  string
	Source  string
	Flags   []string
	Route   string
	WebHref string
}

// HomeNoticeProjection describes an incoming/sync review notice row on Home.
type HomeNoticeProjection struct {
	RowID    string
	Text     string
	Stripe   string
	Route    string
	WebHref  string
	Action   string
	Category string // "sync", "attention", "incoming"
	Warn     bool
}

// HomeProjection holds the canonical Home view data shared by Web and Desktop.
type HomeProjection struct {
	BoardNeeds      *BoardNeedsProjection
	Tiles           []coreui.Tile
	StartGuide      *StartGuideProjection
	SyncNotice      *HomeSyncNoticeProjection
	BuildsWaiting   string
	Flagged         []FlaggedItemProjection
	Repairs         []HomeHookRepairProjection
	Problems        []catalog.Problem
	HeldUpdates     []HomeHeldUpdateProjection
	ProposalNotices []HomeNoticeProjection
	OutsideNotices  []HomeNoticeProjection
	ReviewCount     int
	ShowAgentTip    bool
}

// ProjectHome computes the single-source Home projection for both Web Hub and Desktop.
func ProjectHome(in HomeProjectionInput) HomeProjection {
	nowUnix := in.NowUnix
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	cat := in.Catalog
	if cat == nil {
		cat = &catalog.StoreCatalog{}
	}
	outside := in.Outside
	if outside == nil {
		outside = &store.Outside{}
	}
	hubName := in.HubName
	if hubName == "" && in.State != nil {
		hubName = in.State.HubName
	}

	var out HomeProjection

	// 1. Work Board attention banner.
	if in.State != nil && in.State.Board != nil {
		count := 0
		topHeadline := ""
		topContext := ""
		for _, rep := range in.State.Board.ListReports() {
			for _, item := range rep.WaitingOnYou {
				count++
				if topHeadline == "" {
					topHeadline = stripInlineMarkdown(item.Headline)
					if item.ProjectTitle != "" && rep.MachineName != "" {
						topContext = item.ProjectTitle + " · " + rep.MachineName
					} else if item.ProjectTitle != "" {
						topContext = item.ProjectTitle
					} else {
						topContext = rep.MachineName
					}
				}
			}
		}
		if count > 0 {
			heading := fmt.Sprintf("%d items need you", count)
			if count == 1 {
				heading = "1 item needs you"
			}
			body := topHeadline
			if topHeadline != "" && topContext != "" {
				body = topHeadline + " · " + topContext
			} else if topContext != "" {
				body = topContext
			}
			out.BoardNeeds = &BoardNeedsProjection{
				Count:       count,
				Heading:     heading,
				TopHeadline: topHeadline,
				TopContext:  topContext,
				Body:        body,
			}
		}
	}

	// 2. Exact 8-tile order, labels, counts, and subtitles.
	tiles := []coreui.Tile{
		{
			Title:    "Skills",
			Count:    len(cat.Skills),
			Subtitle: "Reusable agent playbooks",
			Route:    "/skills",
			Stripe:   "skills",
			Icon:     "skills",
		},
		{
			Title:    "Instructions",
			Count:    len(cat.Instructions),
			Subtitle: "Global and project rules",
			Route:    "/instructions",
			Stripe:   "instructions",
			Icon:     "instructions",
		},
		{
			Title:    "Memory",
			Count:    len(cat.Memory),
			Subtitle: "Shared knowledge notes",
			Route:    "/memory",
			Stripe:   "memory",
			Icon:     "memory",
		},
		{
			Title:    "Hooks",
			Count:    len(cat.Hooks),
			Subtitle: "Lifecycle automation",
			Route:    "/hooks",
			Stripe:   "hooks",
			Icon:     "hooks",
		},
		{
			Title:    "MCP",
			Count:    len(cat.MCPServers) + len(cat.MCPGateway),
			Subtitle: "Tool servers & gateway",
			Route:    "/mcp",
			Stripe:   "mcp",
			Icon:     "mcp",
		},
	}
	if len(cat.Workspaces) > 0 {
		tiles = append(tiles, coreui.Tile{
			Title:    "Agents",
			Count:    len(cat.Workspaces),
			Subtitle: "Connected workspaces",
			Route:    "/agents",
			Icon:     "agents",
		})
	}
	cookiesOn := in.CookiesOn
	cookieCount := 0
	if in.State != nil {
		cookiesOn = in.State.Writer != nil && in.State.Writer.Settings().Cookies && in.State.Cookies != nil
		if cookiesOn {
			if idx, iErr := in.State.Cookies.Index(); iErr == nil {
				cookieCount = cookies.CountSyncedDomains(idx, in.State.Cookies.HubHost())
			}
		}
	}
	if cookiesOn {
		tiles = append(tiles, coreui.Tile{
			Title:    "Cookies",
			Count:    cookieCount,
			Subtitle: "Synced browser sign-ins",
			Route:    "/cookies",
			Stripe:   "cookies",
			Icon:     "cookies",
		})
	}
	artifactsOn := in.ArtifactsOn
	artCount := in.LocalArtifactCount
	if in.State != nil {
		if st := in.State.ArtifactsActive(); st != nil {
			artifactsOn = true
			if list, lErr := st.List(false); lErr == nil {
				artCount = len(list)
			}
		} else {
			artifactsOn = false
			artCount = 0
		}
	}
	if artifactsOn {
		artDetail := "None yet"
		if artCount > 0 {
			artDetail = countLabel(artCount, "page", "pages")
		}
		tiles = append(tiles, coreui.Tile{
			Title:    "Artifacts",
			Count:    artCount,
			Subtitle: artDetail,
			Route:    "/artifacts",
			Icon:     "artifacts",
		})
	}
	out.Tiles = tiles

	// 3. Get started 3-step checklist (when live writer is present).
	if in.State != nil && in.State.Writer != nil {
		out.StartGuide = projectStartGuide(in.State, cat, outside, in.SignedIn, nowUnix)
	}

	// 4. To review aggregation.
	startVerifies := out.StartGuide != nil && out.StartGuide.Verifies
	if in.State != nil && in.SignedIn {
		switch in.SyncState {
		case coreui.SyncPaused:
			pausedText := "Changes you save stay on the hub until you resume."
			if in.UnsentCount == 1 {
				pausedText = "1 change isn't on your machines yet."
			} else if in.UnsentCount > 1 {
				pausedText = fmt.Sprintf("%d changes aren't on your machines yet.", in.UnsentCount)
			}
			out.SyncNotice = &HomeSyncNoticeProjection{
				Kind:        "paused",
				Title:       "Background sync is paused",
				Text:        pausedText,
				BadgeLabel:  "Paused",
				ActionLabel: "Resume",
			}
		case coreui.SyncAttention:
			if in.State.Writer != nil && in.State.Writer.Delegation != nil && in.State.Writer.Delegation.IsActive(uint64(max(nowUnix, 0))) {
				// Active delegation but last auto-release held/failed -> needs-tap.
				out.SyncNotice = &HomeSyncNoticeProjection{
					Kind:        "needs-tap",
					Title:       "Some changes need your passkey before they reach your machines.",
					Text:        "Some changes need your passkey before they reach your machines.",
					BadgeLabel:  "Attention",
					ActionLabel: "Send update",
					Sends:       true,
				}
			} else if !startVerifies {
				out.SyncNotice = &HomeSyncNoticeProjection{
					Kind:        "off",
					Title:       "Background sync needs one passkey check",
					Text:        "Check your passkey once and every change syncs on its own.",
					BadgeLabel:  "Attention",
					ActionLabel: "Turn on",
				}
			}
		case coreui.SyncSynced, coreui.SyncSyncing, coreui.SyncOffline:
		}
	}

	out.BuildsWaiting = BuildsWaitingLine(in.State)
	out.Flagged = projectFlaggedItems(cat, in.DismissedFlags)
	if in.State != nil && in.State.Sources.Home != "" {
		out.Repairs = projectHomeHookRepairs(in.State, cat, hubName)
	}
	if len(cat.Problems) > 0 {
		out.Problems = append([]catalog.Problem(nil), cat.Problems...)
	}
	out.HeldUpdates = projectHomeHeldUpdates(in.State, cat, in.SkillUpdateStatuses)
	if in.State != nil && in.State.Writer != nil && in.State.Writer.Proposals != nil {
		out.ProposalNotices = ProjectProposalHomeNotices(in.State.Writer.Proposals.Waiting())
	}
	if outsideSkills := len(outside.Skills); outsideSkills > 0 {
		text := fmt.Sprintf("%s found outside Mixtape", countLabel(outsideSkills, "skill", "skills"))
		if hubName != "" {
			text = fmt.Sprintf("%s found outside Mixtape on %s", countLabel(outsideSkills, "skill", "skills"), hubName)
		}
		out.OutsideNotices = append(out.OutsideNotices, HomeNoticeProjection{
			RowID:    "notice-outside-skills",
			Text:     text,
			Stripe:   "skills",
			Route:    "/skills",
			WebHref:  "/skills#outside",
			Action:   "Review",
			Category: "incoming",
		})
	}
	if outsideHooks := len(outside.Hooks); outsideHooks > 0 {
		out.OutsideNotices = append(out.OutsideNotices, HomeNoticeProjection{
			RowID:    "notice-outside-hooks",
			Text:     fmt.Sprintf("%s found outside Mixtape", countLabel(outsideHooks, "hook", "hooks")),
			Stripe:   "hooks",
			Route:    "/hooks",
			WebHref:  "/hooks#outside",
			Action:   "Review",
			Category: "incoming",
		})
	}

	reviewCount := len(out.Flagged) + len(out.Repairs) + len(out.Problems) +
		len(out.HeldUpdates) + len(out.ProposalNotices) + len(out.OutsideNotices)
	if out.SyncNotice != nil {
		reviewCount++
	}
	if out.BuildsWaiting != "" {
		reviewCount++
	}
	out.ReviewCount = reviewCount
	out.ShowAgentTip = in.SignedIn && reviewCount > 0

	return out
}

func projectStartGuide(state *hubapi.State, cat *catalog.StoreCatalog, outside *store.Outside, signedIn bool, nowUnix int64) *StartGuideProjection {
	wr := state.Writer
	sig := wr.CurrentSigner()
	hasKey := sig != nil && sig.HasKeys()
	nowU64 := uint64(max(nowUnix, 0))
	syncSettled := wr.Delegation != nil && (wr.Delegation.IsActive(nowU64) || wr.Delegation.IsPaused())
	paired := state.PairedMachines()

	var step1 StartStepProjection
	switch {
	case !hasKey:
		step1 = StartStepProjection{
			Num:          1,
			ID:           "step-1",
			Title:        "Add your passkey",
			Detail:       "Check it once and everything syncs on its own",
			OfferKind:    "link",
			OfferLabel:   "Create passkey",
			OfferRoute:   "/settings",
			OfferWebHref: "/signin?next=/",
		}
	case syncSettled:
		step1 = StartStepProjection{
			Num:       1,
			ID:        "step-1",
			Title:     "Add your passkey",
			Detail:    "Added · syncing in the background",
			Done:      true,
			OfferKind: "none",
		}
	case !signedIn:
		step1 = StartStepProjection{
			Num:          1,
			ID:           "step-1",
			Title:        "Add your passkey",
			Detail:       "Sign in once to turn on background sync",
			OfferKind:    "link",
			OfferLabel:   "Sign in",
			OfferRoute:   "/settings",
			OfferWebHref: "/signin?next=/",
		}
	default:
		step1 = StartStepProjection{
			Num:        1,
			ID:         "step-1",
			Title:      "Add your passkey",
			Detail:     "Added · one passkey check turns on background sync",
			OfferKind:  "verify",
			OfferLabel: "Turn on sync",
			ActionID:   "sync_resume",
		}
	}

	held := countedHomeItems(len(cat.Skills), len(cat.Memory), len(cat.Hooks))
	outsideNotes := len(outside.ProjectNotes) + len(outside.StrayNotes)
	var step2 StartStepProjection
	switch {
	case held != "":
		step2 = StartStepProjection{
			Num:       2,
			ID:        "step-2",
			Title:     "Import what's here",
			Detail:    held + " in Mixtape",
			Done:      true,
			OfferKind: "none",
		}
	case len(outside.Skills)+outsideNotes+len(outside.Hooks) > 0:
		foundRoute := "/hooks"
		foundWebHref := "/hooks#outside"
		if len(outside.Skills) > 0 {
			foundRoute = "/skills"
			foundWebHref = "/skills/tidy"
		} else if outsideNotes > 0 {
			foundRoute = "/memory"
			foundWebHref = "/memory#outside"
		}
		words := countedHomeItems(len(outside.Skills), outsideNotes, len(outside.Hooks))
		step2 = StartStepProjection{
			Num:          2,
			ID:           "step-2",
			Title:        "Import what's here",
			Detail:       words + " on this machine",
			OfferKind:    "link",
			OfferLabel:   "Import",
			OfferRoute:   foundRoute,
			OfferWebHref: foundWebHref,
		}
	default:
		newWebHref := "/skills/new"
		if !signedIn {
			newWebHref = "/signin?next=/skills/new"
		}
		step2 = StartStepProjection{
			Num:          2,
			ID:           "step-2",
			Title:        "Import what's here",
			Detail:       "Nothing found on this machine",
			OfferKind:    "link",
			OfferLabel:   "New skill",
			OfferRoute:   "/skills/new",
			OfferWebHref: newWebHref,
		}
	}

	var step3 StartStepProjection
	switch len(paired) {
	case 0:
		step3 = StartStepProjection{
			Num:          3,
			ID:           "step-3",
			Title:        "Add a machine",
			Detail:       "Each one takes every update you send",
			OfferKind:    "link",
			OfferLabel:   "Add",
			OfferRoute:   "/machines",
			OfferWebHref: "/machines",
		}
	case 1:
		step3 = StartStepProjection{
			Num:       3,
			ID:        "step-3",
			Title:     "Add a machine",
			Detail:    paired[0] + " paired",
			Done:      true,
			OfferKind: "none",
		}
	default:
		step3 = StartStepProjection{
			Num:       3,
			ID:        "step-3",
			Title:     "Add a machine",
			Detail:    fmt.Sprintf("%d machines paired", len(paired)),
			Done:      true,
			OfferKind: "none",
		}
	}

	steps := []StartStepProjection{step1, step2, step3}
	done := 0
	for _, st := range steps {
		if st.Done {
			done++
		}
	}
	if done >= len(steps) {
		return nil
	}
	verifies := false
	for i := range steps {
		if steps[i].OfferKind == "verify" {
			verifies = true
		}
	}
	for i := range steps {
		if !steps[i].Done && steps[i].OfferKind != "none" {
			steps[i].Primary = true
			break
		}
	}
	return &StartGuideProjection{
		Done:     done,
		Steps:    steps,
		Verifies: verifies,
	}
}

func projectFlaggedItems(cat *catalog.StoreCatalog, dismissedFlags map[string]struct{}) []FlaggedItemProjection {
	var out []FlaggedItemProjection
	for _, sk := range cat.Skills {
		if len(sk.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}).Key()
		if _, dismissed := dismissedFlags[key]; dismissed {
			continue
		}
		homeStr := sk.Home.Key()
		route := fmt.Sprintf("/skills/%s/%s", url.PathEscape(homeStr), url.PathEscape(sk.Name.String()))
		out = append(out, FlaggedItemProjection{
			RowID:   "flag-skill-" + homeStr + "-" + sk.Name.String(),
			Kind:    "skill",
			What:    "Skill",
			Name:    sk.Name.String(),
			Summary: riskSummary(sk.Flags),
			Stripe:  "skills",
			Route:   route,
			WebHref: fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String()),
		})
	}
	for _, inst := range cat.Instructions {
		if len(inst.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}).Key()
		if _, dismissed := dismissedFlags[key]; dismissed {
			continue
		}
		scKey := scopeKeyOf(inst.Scope)
		displayName := "Global " + inst.FileName
		if !inst.Scope.IsGlobal() {
			displayName = scKey + " · " + inst.FileName
		}
		route := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
		out = append(out, FlaggedItemProjection{
			RowID:   "flag-inst-" + scKey + "-" + inst.FileName,
			Kind:    "instruction",
			What:    "Instructions",
			Name:    displayName,
			Summary: riskSummary(inst.Flags),
			Stripe:  "instructions",
			Route:   route,
			WebHref: fmt.Sprintf("/instructions/%s/%s", scKey, inst.FileName),
		})
	}
	for _, n := range cat.Memory {
		if len(n.Flags) == 0 {
			continue
		}
		claudeLocal := n.KeptBy != nil && *n.KeptBy == kernel.HarnessClaudeCode
		key := (hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: n.Scope, ClaudeLocal: claudeLocal, File: n.File}).Key()
		if _, dismissed := dismissedFlags[key]; dismissed {
			continue
		}
		route := memoryNoteRoute(n)
		out = append(out, FlaggedItemProjection{
			RowID:   "flag-memory-" + n.Name,
			Kind:    "memory",
			What:    "Memory note",
			Name:    n.Name,
			Summary: riskSummary(n.Flags),
			Stripe:  "memory",
			Route:   route,
			WebHref: route,
		})
	}
	for _, h := range cat.Hooks {
		if len(h.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindHook, Scope: h.Scope, Name: h.Name}).Key()
		if _, dismissed := dismissedFlags[key]; dismissed {
			continue
		}
		scKey := scopeKeyOf(h.Scope)
		out = append(out, FlaggedItemProjection{
			RowID:   "flag-hook-" + scKey + "-" + h.Name.String(),
			Kind:    "hook",
			What:    "Hook",
			Name:    h.Name.String(),
			Summary: riskSummary(h.Flags),
			Stripe:  "hooks",
			Route:   fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(h.Name.String())),
			WebHref: fmt.Sprintf("/hooks?open=%s/%s#hook-%s-%s", scKey, h.Name.String(), scKey, h.Name.String()),
		})
	}
	return out
}

func projectHomeHookRepairs(state *hubapi.State, cat *catalog.StoreCatalog, hubName string) []HomeHookRepairProjection {
	home := state.Sources.Home
	paired := state.PairedMachines()
	trimHub := strings.TrimSpace(hubName)
	hubPaired := false
	for _, m := range paired {
		if strings.EqualFold(strings.TrimSpace(m), trimHub) && trimHub != "" {
			hubPaired = true
			break
		}
	}
	var out []HomeHookRepairProjection
	for _, h := range cat.Hooks {
		if !h.Scope.IsGlobal() || h.ScriptLine == nil {
			continue
		}
		read, ok := h.Command()
		if !ok || read == nil {
			continue
		}
		local := false
		for _, sc := range read.ScriptsOutside() {
			if pathInHomeDir(sc.Path, home) {
				local = true
				break
			}
		}
		if !local {
			for _, ap := range read.AlsoAt {
				if pathInHomeDir(ap, home) {
					local = true
					break
				}
			}
		}
		if !local {
			for _, a := range read.Also {
				if strings.HasPrefix(a, "~") || strings.HasPrefix(a, ".") || strings.HasPrefix(a, "$") || strings.Contains(a, " ") {
					local = true
					break
				}
			}
		}
		outside := read.Outside()
		if !local || len(outside) == 0 {
			continue
		}
		carry := store.CarryHook(home, *h.ScriptLine)
		needsLimit := len(h.Manifest.Machines) == 0 && (carry.File == nil || carry.MachineOnly != nil)
		action := "script"
		why := ""
		var title string
		subtitle := outside[0]
		if needsLimit && !hubPaired {
			action = "pair"
			why = fmt.Sprintf("No paired machine is named %s. Pair this machine's mxtp as %s first to keep this hook here", hubName, hubName)
			title = h.Name.String() + " needs a file outside Mixtape"
			subtitle = why
		} else if carry.File != nil {
			action = "script"
			title = h.Name.String() + " calls a script outside Mixtape"
		} else if len(h.Manifest.Machines) == 0 {
			action = "machine"
			title = h.Name.String() + " needs a file outside Mixtape"
			if carry.MachineOnly != nil && *carry.MachineOnly != "" {
				why = *carry.MachineOnly
				subtitle = why
			}
		} else {
			continue
		}
		out = append(out, HomeHookRepairProjection{
			Name:        h.Name.String(),
			Action:      action,
			Script:      outside[0],
			Why:         why,
			Title:       title,
			Subtitle:    subtitle,
			Route:       "/hooks/global/" + url.PathEscape(h.Name.String()),
			NeedsRepair: true,
		})
	}
	return out
}

func projectHomeHeldUpdates(state *hubapi.State, cat *catalog.StoreCatalog, memStatuses map[string]SkillUpdateStatus) []HomeHeldUpdateProjection {
	liveSkills := make(map[string]catalog.Skill, len(cat.Skills))
	for _, sk := range cat.Skills {
		liveSkills[sk.Home.Key()+"/"+sk.Name.String()] = sk
	}
	seen := make(map[string]struct{})
	var out []HomeHeldUpdateProjection

	if state != nil && state.Writer != nil && state.Writer.StateDir != "" {
		reviewPath := filepath.Join(state.Writer.StateDir, "auto-review.json")
		if raw, err := safefs.ReadBoundedRegular(reviewPath, 1024*1024); err == nil {
			var items []persistedAutoReviewItem
			if json.Unmarshal(raw, &items) == nil {
				for _, it := range items {
					k := it.HomeKey + "/" + it.Name
					sk, live := liveSkills[k]
					if !live {
						continue
					}
					if _, dup := seen[k]; dup {
						continue
					}
					seen[k] = struct{}{}
					out = append(out, HomeHeldUpdateProjection{
						RowID:   "held-" + k,
						Name:    it.Name,
						Reason:  it.Reason,
						Source:  it.Source,
						Flags:   it.Flags,
						Route:   fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(sk.Name.String())),
						WebHref: fmt.Sprintf("/skills/%s/%s/update", sk.Home.Key(), sk.Name.String()),
					})
				}
			}
		}
	}

	if len(memStatuses) > 0 {
		keys := make([]string, 0, len(memStatuses))
		for k := range memStatuses {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, dup := seen[k]; dup {
				continue
			}
			entry := memStatuses[k]
			if entry.Status != "flagged" && entry.Status != "conflict" {
				continue
			}
			sk, live := liveSkills[k]
			if !live {
				continue
			}
			sc := kernel.GlobalScope()
			if sk.Home.Kind == catalog.SkillHomeProject {
				sc = kernel.ProjectScope(sk.Home.Project)
			}
			if !cat.Placements.AutoUpdatesSkill(sc, sk.Name) {
				continue
			}
			reason := entry.Detail
			if reason == "" {
				if entry.Status == "flagged" {
					reason = "Flagged by content scanner"
				} else {
					reason = "Edited locally"
				}
			}
			seen[k] = struct{}{}
			out = append(out, HomeHeldUpdateProjection{
				RowID:   "held-" + k,
				Name:    sk.Name.String(),
				Reason:  reason,
				Source:  entry.Source,
				Flags:   entry.Flags,
				Route:   fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(sk.Name.String())),
				WebHref: fmt.Sprintf("/skills/%s/%s/update", sk.Home.Key(), sk.Name.String()),
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].WebHref < out[j].WebHref
	})
	return out
}

// ProjectProposalHomeNotices groups deduplicated waiting proposals into
// canonical Home review notices shared by Web Hub and Desktop.
func ProjectProposalHomeNotices(waiting []hubapi.StoredProposal) []HomeNoticeProjection {
	waiting = DedupePendingProposals(waiting)
	if len(waiting) == 0 {
		return nil
	}
	var out []HomeNoticeProjection
	var agentHooks []hubapi.StoredProposal
	type machineBucket struct {
		notes  int
		others map[string]int
	}
	byMachine := make(map[string]*machineBucket)
	var machines []string
	bucketOf := func(m string) *machineBucket {
		if b, ok := byMachine[m]; ok {
			return b
		}
		b := &machineBucket{others: make(map[string]int)}
		byMachine[m] = b
		machines = append(machines, m)
		return b
	}
	for _, p := range waiting {
		if p.AgentProposed && p.Proposal.Kind == catalog.ProposalHook {
			agentHooks = append(agentHooks, p)
			continue
		}
		b := bucketOf(p.Machine)
		if p.Proposal.Kind == catalog.ProposalNote {
			b.notes++
		} else {
			b.others[string(p.Proposal.Kind)]++
		}
	}
	if len(agentHooks) == 1 {
		only := agentHooks[0]
		text := fmt.Sprintf("Hook proposal %s waits for approval", only.Proposal.Name)
		if only.Machine != "" {
			text = fmt.Sprintf("Hook proposal %s from %s waits for approval", only.Proposal.Name, only.Machine)
		}
		out = append(out, HomeNoticeProjection{
			RowID:    "notice-agent-hooks",
			Text:     text,
			Stripe:   "hooks",
			Route:    "/hooks",
			WebHref:  "/hooks#hook-proposals",
			Action:   "Review",
			Category: "incoming",
			Warn:     true,
		})
	} else if len(agentHooks) > 1 {
		out = append(out, HomeNoticeProjection{
			RowID:    "notice-agent-hooks",
			Text:     fmt.Sprintf("%d hook proposals wait for approval", len(agentHooks)),
			Stripe:   "hooks",
			Route:    "/hooks",
			WebHref:  "/hooks#hook-proposals",
			Action:   "Review",
			Category: "incoming",
			Warn:     true,
		})
	}
	sort.Strings(machines)
	for _, machine := range machines {
		b := byMachine[machine]
		if b == nil {
			continue
		}
		if b.notes > 0 {
			text := fmt.Sprintf("%d notes from %s wait to come in", b.notes, machine)
			if b.notes == 1 {
				text = fmt.Sprintf("1 note from %s waits to come in", machine)
			}
			out = append(out, HomeNoticeProjection{
				RowID:    "notice-notes-" + machine,
				Text:     text,
				Stripe:   "memory",
				Route:    "/memory/proposals",
				WebHref:  "/memory#from-machines",
				Action:   "Review",
				Category: "incoming",
				Warn:     true,
			})
		}
		total := 0
		var onlyKind string
		for k, n := range b.others {
			total += n
			onlyKind = k
		}
		if total > 0 {
			what := fmt.Sprintf("%d items", total)
			if len(b.others) == 1 {
				if total == 1 {
					what = "1 " + onlyKind
				} else {
					what = fmt.Sprintf("%d %ss", total, onlyKind)
				}
			}
			verb := "wait"
			if total == 1 {
				verb = "waits"
			}
			route := "/memory/proposals"
			webHref := "/proposals"
			stripe := ""
			if len(b.others) == 1 {
				switch onlyKind {
				case "hook":
					route = "/hooks"
					webHref = "/hooks#hook-proposals"
					stripe = "hooks"
				case "skill":
					route = "/skills"
					webHref = "/skills#skill-proposals"
					stripe = "skills"
				case "instruction":
					route = "/instructions"
					webHref = "/instructions#instruction-proposals"
					stripe = "instructions"
				}
			}
			out = append(out, HomeNoticeProjection{
				RowID:    "notice-items-" + machine,
				Text:     fmt.Sprintf("%s from %s %s to come in", what, machine, verb),
				Stripe:   stripe,
				Route:    route,
				WebHref:  webHref,
				Action:   "Review",
				Category: "incoming",
				Warn:     true,
			})
		}
	}
	return out
}

// ---------------------------------------------------------------- Settings Updates Projection

// SettingsUpdatesInput supplies inputs for computing the canonical Settings ->
// Updates projection shared by Web renderSettings, Desktop buildSettings, and
// BuildAuthState.
type SettingsUpdatesInput struct {
	State                       *hubapi.State
	HubVersion                  string
	SignedIn                    bool
	NowUnix                     int64
	UnsentCount                 int
	FallbackAuthUpdateAvailable bool
	FallbackAuthUpdateVersion   string
}

// UpdateHistoryItem is one row in the Settings -> Updates release history.
type UpdateHistoryItem struct {
	Number     uint64
	Date       string
	Passkey    string
	AutoSynced bool
}

// SettingsUpdatesProjection holds the canonical Updates state for Web and Desktop.
type SettingsUpdatesProjection struct {
	HubUpdateAvailable   bool
	HubUpdateVersion     string // normalized "vX.Y.Z" when available, else ""
	HubUpdateStatus      string // e.g. "Up to date", "v0.2.3 available", or raw state
	HubUpdateActionLabel string // e.g. "Update to v0.2.3" or "Update Hub"
	BuildsWaiting        string
	PasskeysDiffer       bool
	NeedsTap             string
	Waiting              string
	OffersSend           bool
	History              []UpdateHistoryItem
}

// BuildsWaitingLine reports staged client builds in <stateDir>/dist that are not
// yet pinned in the latest signed release manifest.
func BuildsWaitingLine(state *hubapi.State) string {
	if state == nil || state.Writer == nil || state.Writer.Releases == nil {
		return ""
	}
	wr := state.Writer
	latest := wr.Releases.Latest()
	if latest == nil {
		return ""
	}
	m, okM := hubapi.DecodeManifest(latest)
	if !okM {
		return ""
	}
	staged := hubapi.ClientBuilds(filepath.Join(wr.StateDir, "dist"))
	if len(staged) == 0 {
		return ""
	}
	var waiting []string
	for target, sha := range staged {
		if m.ClientBuilds[target] != sha {
			waiting = append(waiting, target)
		}
	}
	sort.Strings(waiting)
	switch len(waiting) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("A new mxtp build for %s is ready. It goes out with your next passkey-signed update.", waiting[0])
	default:
		return fmt.Sprintf("New mxtp builds for %s are ready. They go out with your next passkey-signed update.", strings.Join(waiting, ", "))
	}
}

// PasskeysDifferFromLatestRelease reports whether the Hub's enrolled owner keys
// differ from the latest signed release manifest.
func PasskeysDifferFromLatestRelease(state *hubapi.State) bool {
	if state == nil || state.Writer == nil || state.Writer.Releases == nil {
		return false
	}
	sig := state.Writer.CurrentSigner()
	if sig == nil {
		return false
	}
	latest := state.Writer.Releases.Latest()
	if latest == nil {
		return false
	}
	m, okM := hubapi.DecodeManifest(latest)
	if !okM {
		return false
	}
	cur := sig.OwnerKeys()
	if len(cur) != len(m.OwnerKeys) {
		return true
	}
	have := make(map[string]string, len(m.OwnerKeys))
	for _, k := range m.OwnerKeys {
		have[k.CredentialID] = k.PublicKey
	}
	for _, k := range cur {
		if pub, ok := have[k.CredentialID]; !ok || pub != k.PublicKey {
			return true
		}
	}
	return false
}

// ProjectSettingsUpdates computes the canonical Hub update availability (strictly
// gated with kernel.IsNewer and kernel.NormalizeVersionDisplay), Send update
// gating (OffersSend, BuildsWaiting, NeedsTap), and recent release history.
func ProjectSettingsUpdates(in SettingsUpdatesInput) SettingsUpdatesProjection {
	nowUnix := in.NowUnix
	if nowUnix <= 0 {
		nowUnix = time.Now().Unix()
	}
	out := SettingsUpdatesProjection{
		HubUpdateStatus:      "Up to date",
		HubUpdateActionLabel: "Update Hub",
	}

	// 1. Hub binary update status & availability.
	curVer := strings.TrimSpace(in.HubVersion)
	var candidate string
	if in.State != nil && in.State.HubUpdater != nil {
		ust := in.State.HubUpdater.Status()
		if curVer == "" {
			curVer = strings.TrimSpace(ust.CurrentVersion)
		}
		if ust.State == webauth.HubUpdateAvailable && ust.LatestVersion != nil {
			candidate = strings.TrimSpace(*ust.LatestVersion)
		} else if ust.State == webauth.HubUpdateUpToDate {
			out.HubUpdateStatus = "Up to date"
		} else if ust.State != "" {
			out.HubUpdateStatus = string(ust.State)
		}
	} else if in.FallbackAuthUpdateAvailable {
		candidate = strings.TrimSpace(in.FallbackAuthUpdateVersion)
	}
	if candidate != "" && (curVer == "" || kernel.IsNewer(curVer, candidate)) {
		if norm := kernel.NormalizeVersionDisplay(candidate); norm != "" {
			ver := "v" + norm
			out.HubUpdateAvailable = true
			out.HubUpdateVersion = ver
			out.HubUpdateStatus = ver + " available"
			out.HubUpdateActionLabel = "Update to " + ver
		}
	}

	if in.State == nil || in.State.Writer == nil {
		return out
	}
	wr := in.State.Writer

	// 2. BuildsWaiting, PasskeysDiffer, NeedsTap, Waiting, OffersSend.
	out.BuildsWaiting = BuildsWaitingLine(in.State)
	out.PasskeysDiffer = PasskeysDifferFromLatestRelease(in.State)

	if in.SignedIn && in.UnsentCount > 0 {
		if in.UnsentCount == 1 {
			out.Waiting = "1 change isn't on your machines yet."
		} else {
			out.Waiting = fmt.Sprintf("%d changes aren't on your machines yet.", in.UnsentCount)
		}
	}

	sig := wr.CurrentSigner()
	hasKeys := sig != nil && sig.HasKeys()
	nowU64 := uint64(max(nowUnix, 0))
	delegationOn := wr.Delegation != nil && !wr.Delegation.IsPaused() && wr.Delegation.IsActive(nowU64)
	lastHeld := false
	if wr.Sync != nil {
		if _, last := wr.Sync.Activity(); last != nil && (last.Status == hubapi.AutoReleaseFailed || last.Status == hubapi.AutoReleaseNeedsPasskey) {
			lastHeld = true
		}
	}
	syncOn := hasKeys && delegationOn && !lastHeld

	if in.SignedIn {
		if hasKeys && delegationOn && lastHeld {
			out.NeedsTap = "Some changes need your passkey before they reach your machines."
		} else if out.PasskeysDiffer {
			out.NeedsTap = "Passkeys changed — send with your passkey so your machines trust the new list."
		}
	}
	out.OffersSend = in.SignedIn && (out.BuildsWaiting != "" || !syncOn || out.NeedsTap != "")

	// 3. Recent release history (newest first, up to 20).
	if wr.Releases != nil {
		keyNames := map[string]string{}
		if sig != nil {
			for _, okKey := range sig.OwnerKeys() {
				keyNames[okKey.CredentialID] = okKey.Name
			}
		}
		nums := wr.Releases.Numbers()
		for i := len(nums) - 1; i >= 0 && len(out.History) < 20; i-- {
			num := nums[i]
			dateStr := "unknown"
			passkeyName := "passkey"
			autoSynced := false
			if rel, okRel := wr.Releases.Get(num); okRel {
				if m, okM := hubapi.DecodeManifest(rel); okM {
					dateStr = formatDay(m.Created)
				}
				if rel.Signature != nil {
					if name, okN := keyNames[rel.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					}
				} else if rel.Delegated != nil {
					autoSynced = true
					if name, okN := keyNames[rel.Delegated.Delegation.Signature.CredentialID]; okN && name != "" {
						passkeyName = name
					} else {
						passkeyName = "background sync"
					}
				}
			}
			out.History = append(out.History, UpdateHistoryItem{
				Number:     num,
				Date:       dateStr,
				Passkey:    passkeyName,
				AutoSynced: autoSynced,
			})
		}
	}

	return out
}

// ---------------------------------------------------------------- Proposal Deduplication & Hook Proposals Projection

func proposalDedupeKey(p hubapi.StoredProposal, files []hubapi.DecodedProposalFile) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeBytes := func(b []byte) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(b)))
		h.Write(lenBuf[:])
		h.Write(b)
	}
	writeStr := func(s string) {
		writeBytes([]byte(s))
	}
	writeBool := func(v bool) {
		if v {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	writeStr(string(p.Proposal.Kind))
	writeStr(p.Machine)
	writeStr(p.Proposal.Name)
	writeStr(p.Proposal.Found)
	if p.Proposal.Project != nil {
		writeBool(true)
		writeStr(string(*p.Proposal.Project))
	} else {
		writeBool(false)
	}
	if p.EditTarget != nil {
		writeBool(true)
		writeStr(p.EditTarget.Repo)
		writeStr(string(p.EditTarget.Project))
	} else {
		writeBool(false)
	}
	if p.HookBase != nil {
		writeBool(true)
		writeStr(*p.HookBase)
	} else {
		writeBool(false)
	}
	writeBool(p.IsAgent())
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(files)))
	h.Write(lenBuf[:])
	for _, f := range files {
		writeStr(f.Path)
		writeBytes(f.Data)
		writeBool(f.Executable)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// DedupePendingProposals sorts waiting proposals newest-first and collapses
// identical retries/duplicates into a single entry.
func DedupePendingProposals(waiting []hubapi.StoredProposal) []hubapi.StoredProposal {
	if len(waiting) == 0 {
		return nil
	}
	sorted := make([]hubapi.StoredProposal, len(waiting))
	copy(sorted, waiting)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].ReceivedAt > sorted[j].ReceivedAt
	})
	out := make([]hubapi.StoredProposal, 0, len(sorted))
	seen := make(map[string]struct{}, len(sorted))
	for _, p := range sorted {
		if files, dErr := p.DecodeFiles(); dErr == nil {
			dKey := proposalDedupeKey(p, files)
			if _, dup := seen[dKey]; dup {
				continue
			}
			seen[dKey] = struct{}{}
		}
		out = append(out, p)
	}
	return out
}

// HookProposalProjection holds the canonical Edit-vs-New classification,
// decoded files, and live-hook diff hunks for one pending hook proposal.
type HookProposalProjection struct {
	Proposal    hubapi.StoredProposal
	Title       string
	Description string
	IsEdit      bool
	Files       []hubapi.DecodedProposalFile
	Diffs       []coreui.DiffHunk
}

// ProjectHookProposals deduplicates waiting hook proposals, detects Edit vs New
// against live hooks/<slug>/hook.toml via safefs.OpenRootNoSymlinkAncestors,
// and computes line diff hunks against the live hook files.
func ProjectHookProposals(state *hubapi.State, waiting []hubapi.StoredProposal) []HookProposalProjection {
	if waiting == nil && state != nil && state.Writer != nil && state.Writer.Proposals != nil {
		waiting = state.Writer.Proposals.Waiting()
	}
	deduped := DedupePendingProposals(waiting)
	if len(deduped) == 0 {
		return nil
	}
	knowledge := ""
	if state != nil {
		knowledge = state.Sources.Knowledge
	}
	var out []HookProposalProjection
	for _, p := range deduped {
		if p.Proposal.Kind != catalog.ProposalHook {
			continue
		}
		out = append(out, projectOneHookProposal(knowledge, p))
	}
	return out
}

func projectOneHookProposal(knowledge string, p hubapi.StoredProposal) HookProposalProjection {
	isEdit := p.EditTarget != nil || (p.HookBase != nil && *p.HookBase != "")
	title := p.Proposal.Name
	if title == "" {
		title = p.ID
	}
	desc := p.Note
	if p.Summary != nil && *p.Summary != "" {
		desc = *p.Summary
	}

	var liveRoot *safefs.Root
	if knowledge != "" {
		if slug, slugErr := kernel.NewSlug(title); slugErr == nil {
			hooksRoot := filepath.Join(knowledge, store.HooksDir)
			candDir := filepath.Join(hooksRoot, string(slug))
			if store.IsRealDir(hooksRoot) && store.IsRealDir(candDir) {
				if root, rErr := safefs.OpenRootNoSymlinkAncestors(candDir); rErr == nil {
					if _, mErr := root.ReadFileCapped(store.HookManifestName, store.MaxHookBytes); mErr == nil {
						isEdit = true
						liveRoot = root
					} else if isEdit {
						liveRoot = root
					} else if closeErr := root.Close(); closeErr != nil {
						_ = closeErr
					}
				}
			}
		}
	}
	if liveRoot != nil {
		defer func() {
			if closeErr := liveRoot.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
	}

	var files []hubapi.DecodedProposalFile
	var diffs []coreui.DiffHunk
	if decoded, dErr := p.DecodeFiles(); dErr == nil {
		files = decoded
		for _, f := range files {
			if liveRoot != nil && catalog.CheckProposalPath(f.Path) == nil {
				prev := ""
				if rawPrev, rErr := liveRoot.ReadFileCapped(f.Path, store.MaxHookBytes); rErr == nil {
					prev = string(rawPrev)
				} else if !errors.Is(rErr, os.ErrNotExist) {
					continue
				}
				if prev != string(f.Data) {
					diffs = append(diffs, simpleLineDiffHunk(f.Path, prev, string(f.Data)))
				}
			}
		}
	}

	return HookProposalProjection{
		Proposal:    p,
		Title:       title,
		Description: desc,
		IsEdit:      isEdit,
		Files:       files,
		Diffs:       diffs,
	}
}
