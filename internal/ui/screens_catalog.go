package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// ---------------------------------------------------------------- Home (/)

type persistedAutoReviewItem struct {
	HomeKey string   `json:"home_key"`
	Name    string   `json:"name"`
	Source  string   `json:"source"`
	Reason  string   `json:"reason"`
	Flags   []string `json:"flags"`
	Href    string   `json:"href"`
}

func (c *buildContext) buildHome() coreui.Screen {
	s := c.baseScreen("/", "home", "Home", "")
	s.HideMasthead = true

	// Top amber Work Board banner mirroring internal/web/home_handlers.go:397-425.
	if c.live && c.state != nil && c.state.Board != nil {
		count := 0
		topHeadline := ""
		topContext := ""
		for _, rep := range c.state.Board.ListReports() {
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
			s.Banners = append(s.Banners, coreui.Banner{
				Tone:  coreui.ToneWarn,
				Title: heading,
				Body:  body,
				Actions: []coreui.Action{{
					ID:    "open-board",
					Label: "Open board",
					Kind:  coreui.ActionNavigate,
					Route: "/board",
					Tone:  coreui.ActionTonePrimary,
				}},
			})
		}
	}

	// Exact 8-tile order & subtitles mirroring internal/web/home_handlers.go:42-117.
	// Do NOT populate Tile.Attention so subtitles are never overwritten.
	tiles := []coreui.Tile{
		{
			Title:    "Skills",
			Count:    len(c.cat.Skills),
			Subtitle: "Reusable agent playbooks",
			Route:    "/skills",
			Stripe:   "skills",
			Icon:     "skills",
		},
		{
			Title:    "Instructions",
			Count:    len(c.cat.Instructions),
			Subtitle: "Global and project rules",
			Route:    "/instructions",
			Stripe:   "instructions",
			Icon:     "instructions",
		},
		{
			Title:    "Memory",
			Count:    len(c.cat.Memory),
			Subtitle: "Shared knowledge notes",
			Route:    "/memory",
			Stripe:   "memory",
			Icon:     "memory",
		},
		{
			Title:    "Hooks",
			Count:    len(c.cat.Hooks),
			Subtitle: "Lifecycle automation",
			Route:    "/hooks",
			Stripe:   "hooks",
			Icon:     "hooks",
		},
		{
			Title:    "MCP",
			Count:    len(c.cat.MCPServers) + len(c.cat.MCPGateway),
			Subtitle: "Tool servers & gateway",
			Route:    "/mcp",
			Stripe:   "mcp",
			Icon:     "mcp",
		},
	}
	if len(c.cat.Workspaces) > 0 {
		tiles = append(tiles, coreui.Tile{
			Title:    "Agents",
			Count:    len(c.cat.Workspaces),
			Subtitle: "Connected workspaces",
			Route:    "/agents",
			Icon:     "agents",
		})
	}
	if c.cookiesOn {
		tiles = append(tiles, coreui.Tile{
			Title:    "Cookies",
			Count:    c.cookiesKeptCount(),
			Subtitle: "Synced browser sign-ins",
			Route:    "/cookies",
			Stripe:   "cookies",
			Icon:     "cookies",
		})
	}
	if c.artifactsOn {
		artCount := c.artifactsCount()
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

	// Get started 3-step checklist mirroring internal/web/home_handlers.go:224-352.
	startSection, startVerifies := c.buildHomeStartGuide()
	if startSection != nil {
		s.Sections = append(s.Sections, *startSection)
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:    "library",
		Title: "Library",
		Tiles: tiles,
	})

	// Full To review parity mirroring internal/webviews/views_overview.go:178-213
	// & internal/web/home_handlers.go:119-428.
	reviewRows := c.buildHomeReviewRows(startVerifies)
	if len(reviewRows) > 0 {
		if c.auth.SignedIn {
			s.AgentTip = &coreui.AgentTip{
				Title:      "Let your coding agent clean this up",
				Body:       "Ask any connected agent (Claude Code, Codex, T3 Code, Cursor, etc.) to import outside skills, notes, hooks, and MCPs and fix flagged issues for you.",
				Prompt:     "Use $mixtape to import my outside skills, notes, hooks, and MCPs and clean up anything flagged on my hub.",
				CopyLabel:  "Copy prompt",
				DismissKey: "mixtape.homeAgentTipDismissed",
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "to-review",
			Title: "To review",
			Count: len(reviewRows),
			Rows:  reviewRows,
		})
	}

	return s
}

func countedHomeItems(skills, notes, hooks int) string {
	var parts []string
	if skills > 0 {
		parts = append(parts, countLabel(skills, "skill", "skills"))
	}
	if notes > 0 {
		parts = append(parts, countLabel(notes, "note", "notes"))
	}
	if hooks > 0 {
		parts = append(parts, countLabel(hooks, "hook", "hooks"))
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return parts[0] + ", " + parts[1] + " and " + parts[2]
	}
}

func (c *buildContext) buildHomeStartGuide() (*coreui.Section, bool) {
	if !c.live || c.state == nil || c.state.Writer == nil {
		if len(c.cat.Skills) == 0 && len(c.cat.Instructions) == 0 && len(c.cat.Memory) == 0 {
			return &coreui.Section{
				ID:          "get-started",
				Title:       "Get started",
				Description: "Create your first skill, instruction file, or memory note.",
				Actions: []coreui.Action{
					{ID: "new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: "/skills/new", Tone: coreui.ActionTonePrimary},
					{ID: "open-settings", Label: "Settings", Kind: coreui.ActionNavigate, Route: "/settings"},
				},
			}, false
		}
		return nil, false
	}

	wr := c.state.Writer
	hasKey := wr.Signer != nil && wr.Signer.HasKeys()
	nowU64 := uint64(max(c.nowUnix, 0))
	syncSettled := wr.Delegation != nil && (wr.Delegation.IsActive(nowU64) || wr.Delegation.IsPaused())
	paired := c.state.PairedMachines()

	type startStep struct {
		id       string
		title    string
		detail   string
		done     bool
		verifies bool
		action   *coreui.Action
	}

	var step1 startStep
	switch {
	case !hasKey:
		step1 = startStep{
			id:     "step-1",
			title:  "Add your passkey",
			detail: "Check it once and everything syncs on its own",
			action: &coreui.Action{ID: "step-create-passkey", Label: "Create passkey", Kind: coreui.ActionNavigate, Route: "/settings"},
		}
	case syncSettled:
		step1 = startStep{
			id:     "step-1",
			title:  "Add your passkey",
			detail: "Added · syncing in the background",
			done:   true,
		}
	case !c.auth.SignedIn:
		step1 = startStep{
			id:     "step-1",
			title:  "Add your passkey",
			detail: "Sign in once to turn on background sync",
			action: &coreui.Action{ID: "step-signin", Label: "Sign in", Kind: coreui.ActionNavigate, Route: "/settings"},
		}
	default:
		step1 = startStep{
			id:       "step-1",
			title:    "Add your passkey",
			detail:   "Added · one passkey check turns on background sync",
			verifies: true,
			action:   &coreui.Action{ID: "sync_resume", Label: "Turn on sync", Kind: coreui.ActionMutate, RequiresEditUnlock: true},
		}
	}

	held := countedHomeItems(len(c.cat.Skills), len(c.cat.Memory), len(c.cat.Hooks))
	outsideNotes := len(c.outside.ProjectNotes) + len(c.outside.StrayNotes)
	var step2 startStep
	switch {
	case held != "":
		step2 = startStep{
			id:     "step-2",
			title:  "Import what's here",
			detail: held + " in Mixtape",
			done:   true,
		}
	case len(c.outside.Skills)+outsideNotes+len(c.outside.Hooks) > 0:
		foundRoute := "/hooks"
		if len(c.outside.Skills) > 0 {
			foundRoute = "/skills"
		} else if outsideNotes > 0 {
			foundRoute = "/memory"
		}
		words := countedHomeItems(len(c.outside.Skills), outsideNotes, len(c.outside.Hooks))
		step2 = startStep{
			id:     "step-2",
			title:  "Import what's here",
			detail: words + " on this machine",
			action: &coreui.Action{ID: "step-import", Label: "Import", Kind: coreui.ActionNavigate, Route: foundRoute},
		}
	default:
		step2 = startStep{
			id:     "step-2",
			title:  "Import what's here",
			detail: "Nothing found on this machine",
			action: &coreui.Action{ID: "step-new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: "/skills/new"},
		}
	}

	var step3 startStep
	switch len(paired) {
	case 0:
		step3 = startStep{
			id:     "step-3",
			title:  "Add a machine",
			detail: "Each one takes every update you send",
			action: &coreui.Action{ID: "step-add-machine", Label: "Add", Kind: coreui.ActionNavigate, Route: "/machines"},
		}
	case 1:
		step3 = startStep{
			id:     "step-3",
			title:  "Add a machine",
			detail: paired[0] + " paired",
			done:   true,
		}
	default:
		step3 = startStep{
			id:     "step-3",
			title:  "Add a machine",
			detail: fmt.Sprintf("%d machines paired", len(paired)),
			done:   true,
		}
	}

	steps := []startStep{step1, step2, step3}
	done := 0
	for _, st := range steps {
		if st.done {
			done++
		}
	}
	if done >= len(steps) {
		return nil, false
	}
	primarySet := false
	rows := make([]coreui.ListRow, 0, len(steps))
	verifies := false
	for _, st := range steps {
		var acts []coreui.Action
		if st.action != nil {
			act := *st.action
			if !st.done && !primarySet {
				act.Tone = coreui.ActionTonePrimary
				primarySet = true
			}
			acts = append(acts, act)
		}
		if st.verifies {
			verifies = true
		}
		var badges []coreui.Badge
		tone := coreui.ToneNeutral
		if st.done {
			badges = []coreui.Badge{{Label: "Done", Tone: coreui.ToneLive}}
			tone = coreui.ToneLive
		}
		rows = append(rows, coreui.ListRow{
			ID:         st.id,
			Title:      st.title,
			Subtitle:   st.detail,
			StatusTone: tone,
			Badges:     badges,
			Actions:    acts,
			Muted:      st.done,
		})
	}
	return &coreui.Section{
		ID:          "get-started",
		Title:       "Get started",
		Description: fmt.Sprintf("%d of %d", done, len(steps)),
		Rows:        rows,
	}, verifies
}

func (c *buildContext) buildHomeReviewRows(startVerifies bool) []coreui.ListRow {
	var rows []coreui.ListRow

	// 1. Sync notices (when signed in) + staged client builds waiting.
	if c.live && c.auth.SignedIn {
		switch c.auth.SyncState {
		case coreui.SyncPaused:
			rows = append(rows, coreui.ListRow{
				ID:         "sync-notice-paused",
				Title:      "Background sync is paused",
				Subtitle:   "Changes you save stay on the hub until you resume.",
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: "Paused", Tone: coreui.ToneWarn}},
				Actions: []coreui.Action{{
					ID:                 "sync_resume",
					Label:              "Resume",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				}},
			})
		case coreui.SyncAttention:
			if !startVerifies {
				rows = append(rows, coreui.ListRow{
					ID:         "sync-notice-off",
					Title:      "Background sync needs one passkey check",
					Subtitle:   "Check your passkey once and every change syncs on its own.",
					StatusTone: coreui.ToneWarn,
					Badges:     []coreui.Badge{{Label: "Attention", Tone: coreui.ToneWarn}},
					Actions: []coreui.Action{{
						ID:                 "sync_resume",
						Label:              "Turn on",
						Kind:               coreui.ActionMutate,
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					}},
				})
			}
		case coreui.SyncSynced, coreui.SyncSyncing, coreui.SyncOffline:
		}
	}
	if bw := c.homeBuildsWaitingLine(); bw != "" {
		rows = append(rows, coreui.ListRow{
			ID:         "notice-builds-waiting",
			Title:      bw,
			StatusTone: coreui.ToneWarn,
			Route:      "/settings",
			Actions:    []coreui.Action{{ID: "review-builds", Label: "Send update", Kind: coreui.ActionNavigate, Route: "/settings"}},
		})
	}

	// 2. Non-dismissed content-scanner flags across skills, instructions, memory, hooks.
	for _, sk := range c.cat.Skills {
		if len(sk.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}).Key()
		if _, dismissed := c.dismissedFlags[key]; dismissed {
			continue
		}
		route := fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(sk.Name.String()))
		rows = append(rows, coreui.ListRow{
			ID:         "flag-skill-" + sk.Home.Key() + "-" + sk.Name.String(),
			Title:      "Skill " + sk.Name.String(),
			Subtitle:   riskSummary(sk.Flags),
			Stripe:     "skills",
			StatusTone: coreui.ToneWarn,
			Route:      route,
			Badges:     []coreui.Badge{{Label: "Flagged", Tone: coreui.ToneWarn}},
		})
	}
	for _, inst := range c.cat.Instructions {
		if len(inst.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}).Key()
		if _, dismissed := c.dismissedFlags[key]; dismissed {
			continue
		}
		scKey := scopeKeyOf(inst.Scope)
		displayName := "Global " + inst.FileName
		if !inst.Scope.IsGlobal() {
			displayName = scKey + " · " + inst.FileName
		}
		route := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
		rows = append(rows, coreui.ListRow{
			ID:         "flag-inst-" + scKey + "-" + inst.FileName,
			Title:      "Instructions " + displayName,
			Subtitle:   riskSummary(inst.Flags),
			Stripe:     "instructions",
			StatusTone: coreui.ToneWarn,
			Route:      route,
			Badges:     []coreui.Badge{{Label: "Flagged", Tone: coreui.ToneWarn}},
		})
	}
	for _, n := range c.cat.Memory {
		if len(n.Flags) == 0 {
			continue
		}
		claudeLocal := n.KeptBy != nil && *n.KeptBy == kernel.HarnessClaudeCode
		key := (hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: n.Scope, ClaudeLocal: claudeLocal, File: n.File}).Key()
		if _, dismissed := c.dismissedFlags[key]; dismissed {
			continue
		}
		rows = append(rows, coreui.ListRow{
			ID:         "flag-memory-" + n.Name,
			Title:      "Memory note " + n.Name,
			Subtitle:   riskSummary(n.Flags),
			Stripe:     "memory",
			StatusTone: coreui.ToneWarn,
			Route:      memoryNoteRoute(n),
			Badges:     []coreui.Badge{{Label: "Flagged", Tone: coreui.ToneWarn}},
		})
	}
	for _, h := range c.cat.Hooks {
		if len(h.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindHook, Scope: h.Scope, Name: h.Name}).Key()
		if _, dismissed := c.dismissedFlags[key]; dismissed {
			continue
		}
		scKey := scopeKeyOf(h.Scope)
		route := fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(h.Name.String()))
		rows = append(rows, coreui.ListRow{
			ID:         "flag-hook-" + scKey + "-" + h.Name.String(),
			Title:      "Hook " + h.Name.String(),
			Subtitle:   riskSummary(h.Flags),
			Stripe:     "hooks",
			StatusTone: coreui.ToneWarn,
			Route:      route,
			Badges:     []coreui.Badge{{Label: "Flagged", Tone: coreui.ToneWarn}},
		})
	}

	// 3. Hook repairs (global hooks calling scripts outside Mixtape).
	if c.live && c.state != nil && c.state.Sources.Home != "" {
		rows = append(rows, c.homeHookRepairRows()...)
	}

	// 4. Catalog problems.
	for i, p := range c.cat.Problems {
		rows = append(rows, coreui.ListRow{
			ID:         fmt.Sprintf("problem-%d", i),
			Title:      p.Message,
			Subtitle:   p.Path,
			StatusTone: coreui.ToneProblem,
			Badges:     []coreui.Badge{{Label: "Problem", Tone: coreui.ToneProblem}},
		})
	}

	// 5. Held GitHub skill updates persisted in auto-review.json.
	rows = append(rows, c.homeHeldUpdateRows()...)

	// 6. Deduped machine proposal notices (mirroring buildProposalHomeNotices).
	rows = append(rows, c.homeProposalNoticeRows()...)

	// 7. Outside skills & hooks summaries (mirroring home_handlers.go:205-221).
	if outsideSkills := len(c.outside.Skills); outsideSkills > 0 {
		text := fmt.Sprintf("%s found outside Mixtape", countLabel(outsideSkills, "skill", "skills"))
		if c.hubName != "" {
			text = fmt.Sprintf("%s found outside Mixtape on %s", countLabel(outsideSkills, "skill", "skills"), c.hubName)
		}
		rows = append(rows, coreui.ListRow{
			ID:     "notice-outside-skills",
			Title:  text,
			Stripe: "skills",
			Route:  "/skills",
			Badges: []coreui.Badge{{Label: "Review", Tone: coreui.ToneNeutral}},
		})
	}
	if outsideHooks := len(c.outside.Hooks); outsideHooks > 0 {
		rows = append(rows, coreui.ListRow{
			ID:     "notice-outside-hooks",
			Title:  fmt.Sprintf("%s found outside Mixtape", countLabel(outsideHooks, "hook", "hooks")),
			Stripe: "hooks",
			Route:  "/hooks",
			Badges: []coreui.Badge{{Label: "Review", Tone: coreui.ToneNeutral}},
		})
	}

	return rows
}

func (c *buildContext) homeBuildsWaitingLine() string {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.Releases == nil {
		return ""
	}
	wr := c.state.Writer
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

func pathInHomeDir(p catalog.PathAt, home string) bool {
	switch v := p.(type) {
	case catalog.PathAtHome:
		return true
	case catalog.PathAtAbsolute:
		if home == "" {
			return false
		}
		cleanHome := filepath.Clean(home)
		cleanAbs := filepath.Clean(v.Path)
		return cleanAbs == cleanHome || strings.HasPrefix(cleanAbs, cleanHome+string(filepath.Separator))
	case catalog.PathAtOwn:
		return false
	default:
		return false
	}
}

func (c *buildContext) homeHookRepairRows() []coreui.ListRow {
	home := c.state.Sources.Home
	paired := c.state.PairedMachines()
	hubName := strings.TrimSpace(c.hubName)
	hubPaired := false
	for _, m := range paired {
		if strings.EqualFold(strings.TrimSpace(m), hubName) && hubName != "" {
			hubPaired = true
			break
		}
	}
	var out []coreui.ListRow
	for _, h := range c.cat.Hooks {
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
		title := h.Name.String() + " needs a file outside Mixtape"
		subtitle := outside[0]
		if needsLimit && !hubPaired {
			subtitle = fmt.Sprintf("No paired machine is named %s. Pair this machine's mxtp as %s first to keep this hook here", c.hubName, c.hubName)
		} else if carry.File != nil {
			title = h.Name.String() + " calls a script outside Mixtape"
		} else if len(h.Manifest.Machines) == 0 {
			if carry.MachineOnly != nil && *carry.MachineOnly != "" {
				subtitle = *carry.MachineOnly
			}
		} else {
			continue
		}
		out = append(out, coreui.ListRow{
			ID:         "repair-" + h.Name.String(),
			Title:      title,
			Subtitle:   subtitle,
			Stripe:     "hooks",
			StatusTone: coreui.ToneWarn,
			Route:      "/hooks/global/" + url.PathEscape(h.Name.String()),
			Badges:     []coreui.Badge{{Label: "Repair", Tone: coreui.ToneWarn}},
		})
	}
	return out
}

func (c *buildContext) homeHeldUpdateRows() []coreui.ListRow {
	if !c.live || c.state == nil || c.state.Writer == nil || c.state.Writer.StateDir == "" {
		return nil
	}
	reviewPath := filepath.Join(c.state.Writer.StateDir, "auto-review.json")
	raw, err := safefs.ReadBoundedRegular(reviewPath, 1024*1024)
	if err != nil {
		return nil
	}
	var items []persistedAutoReviewItem
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return nil
	}
	liveSkills := make(map[string]catalog.Skill, len(c.cat.Skills))
	for _, sk := range c.cat.Skills {
		liveSkills[sk.Home.Key()+"/"+sk.Name.String()] = sk
	}
	seen := make(map[string]struct{})
	var out []coreui.ListRow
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
		sub := it.Reason
		if it.Source != "" {
			if sub != "" {
				sub += " · "
			}
			sub += it.Source
		}
		out = append(out, coreui.ListRow{
			ID:         "held-" + k,
			Title:      fmt.Sprintf("Skill update %s waits for you", it.Name),
			Subtitle:   sub,
			Stripe:     "skills",
			StatusTone: coreui.ToneWarn,
			Route:      fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(sk.Name.String())),
			Badges:     []coreui.Badge{{Label: "Review", Tone: coreui.ToneWarn}},
		})
	}
	return out
}

func (c *buildContext) homeProposalNoticeRows() []coreui.ListRow {
	waiting := c.waitingProposals()
	if len(waiting) == 0 {
		return nil
	}
	var out []coreui.ListRow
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
		out = append(out, coreui.ListRow{
			ID:         "notice-agent-hooks",
			Title:      text,
			Stripe:     "hooks",
			Route:      "/hooks",
			StatusTone: coreui.ToneWarn,
			Badges:     []coreui.Badge{{Label: "Review", Tone: coreui.ToneWarn}},
		})
	} else if len(agentHooks) > 1 {
		out = append(out, coreui.ListRow{
			ID:         "notice-agent-hooks",
			Title:      fmt.Sprintf("%d hook proposals wait for approval", len(agentHooks)),
			Stripe:     "hooks",
			Route:      "/hooks",
			StatusTone: coreui.ToneWarn,
			Badges:     []coreui.Badge{{Label: "Review", Tone: coreui.ToneWarn}},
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
			out = append(out, coreui.ListRow{
				ID:         "notice-notes-" + machine,
				Title:      text,
				Stripe:     "memory",
				Route:      "/memory/proposals",
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: "Review", Tone: coreui.ToneWarn}},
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
			stripe := ""
			if len(b.others) == 1 {
				switch onlyKind {
				case "hook":
					route = "/hooks"
					stripe = "hooks"
				case "skill":
					route = "/skills"
					stripe = "skills"
				case "instruction":
					route = "/instructions"
					stripe = "instructions"
				}
			}
			out = append(out, coreui.ListRow{
				ID:         "notice-items-" + machine,
				Title:      fmt.Sprintf("%s from %s %s to come in", what, machine, verb),
				Stripe:     stripe,
				Route:      route,
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: "Review", Tone: coreui.ToneWarn}},
			})
		}
	}
	return out
}

// ---------------------------------------------------------------- Skills

func (c *buildContext) buildSkillsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildSkillsList(normPath), nil
	}
	if len(segs) == 2 {
		switch segs[1] {
		case "new":
			return c.buildSkillNewForm(normPath), nil
		case "updates":
			return c.buildSkillsUpdates(normPath), nil
		case "add-github":
			return c.buildSkillsAddGitHub(normPath), nil
		}
	}
	if len(segs) >= 3 {
		homeKey, name := segs[1], segs[2]
		sk, found := c.findSkill(homeKey, name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: skill %s/%s", ErrNotFound, homeKey, name)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildSkillEdit(normPath, sk), nil
		}
		if len(segs) == 3 {
			return c.buildSkillDetail(normPath, sk), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findSkill(homeKey, name string) (catalog.Skill, bool) {
	for _, sk := range c.cat.Skills {
		if sk.Home.Key() == homeKey && string(sk.Name) == name {
			return sk, true
		}
	}
	return catalog.Skill{}, false
}

func skillHasActiveAttention(c *buildContext, sk catalog.Skill) bool {
	if len(sk.Flags) > 0 {
		target := hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}
		if !c.isFlagDismissed(target) {
			return true
		}
	}
	return sk.Skipped != nil && *sk.Skipped != ""
}

func skillLivesInLabel(h catalog.SkillHome) string {
	switch h.Kind {
	case catalog.SkillHomePrivate:
		return "Global (private)"
	case catalog.SkillHomePublic:
		return "Global (public)"
	case catalog.SkillHomeProject:
		return h.Project.String()
	default:
		return h.Key()
	}
}

func skillGitHubSource(sk catalog.Skill) string {
	if sk.Source == nil {
		return ""
	}
	raw := strings.TrimSpace(*sk.Source)
	raw = strings.TrimPrefix(raw, "https://github.com/")
	raw = strings.TrimPrefix(raw, "http://github.com/")
	raw = strings.TrimSuffix(raw, ".git")
	raw = strings.TrimSuffix(raw, "/")
	return raw
}

func skillGitHubURL(sk catalog.Skill) string {
	src := skillGitHubSource(sk)
	if src == "" {
		return ""
	}
	parts := strings.Split(src, "/")
	if len(parts) < 2 {
		return ""
	}
	return "https://github.com/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
}

func (c *buildContext) skillUseForm(sk catalog.Skill, backRoute string) *coreui.Form {
	homeKey := sk.Home.Key()
	nameStr := sk.Name.String()
	rule := c.cat.Placements.Of(sk.Home, sk.Name)
	useMode := "global"
	var selectedProjs []string
	if sk.Home.Kind == catalog.SkillHomeProject {
		useMode = "project"
	} else if rule.OnlyProjects != nil && len(*rule.OnlyProjects) > 0 {
		useMode = "only"
		for _, p := range *rule.OnlyProjects {
			selectedProjs = append(selectedProjs, p.String())
		}
	}
	projOpts := make([]coreui.FieldOption, 0, len(c.projects))
	for _, p := range c.projects {
		if slug := p.Project.String(); slug != "" {
			projOpts = append(projOpts, coreui.FieldOption{Value: slug, Label: slug})
		}
	}
	useOpts := []coreui.FieldOption{
		{Value: "global", Label: "Globally"},
	}
	if len(projOpts) > 0 {
		useOpts = append(useOpts,
			coreui.FieldOption{Value: "only", Label: "Only these projects"},
			coreui.FieldOption{Value: "project", Label: "One project only"},
		)
	}
	fields := []coreui.Field{
		{Name: "use", Label: "Use " + nameStr, Kind: coreui.FieldSegmented, Value: useMode, Options: useOpts},
	}
	if len(projOpts) > 0 {
		curProj := ""
		if sk.Home.Kind == catalog.SkillHomeProject {
			curProj = sk.Home.Project.String()
		} else if len(projOpts) > 0 {
			curProj = projOpts[0].Value
		}
		fields = append(fields,
			coreui.Field{Name: "projects", Label: "Only these projects", Kind: coreui.FieldCheckboxes, Values: selectedProjs, Options: projOpts},
			coreui.Field{Name: "project", Label: "Target project", Kind: coreui.FieldSelect, Value: curProj, Options: projOpts},
		)
	}
	return &coreui.Form{
		ID:                 "skill-use-" + homeKey + "-" + nameStr,
		Title:              "Use in…",
		SubmitLabel:        "Apply",
		RequiresEditUnlock: true,
		Action: coreui.Action{
			ID:                 "skill_use",
			Label:              "Apply",
			Kind:               coreui.ActionMutate,
			Target:             homeKey + "/" + nameStr,
			Payload:            map[string]string{"home": homeKey, "name": nameStr, "back": backRoute},
			Tone:               coreui.ActionToneDefault,
			RequiresEditUnlock: true,
		},
		Fields: fields,
	}
}

func (c *buildContext) skillAgentSwitchRows(sk catalog.Skill, backRoute string) (bool, []coreui.ListRow) {
	homeKey := sk.Home.Key()
	nameStr := sk.Name.String()
	rule := c.cat.Placements.Of(sk.Home, sk.Name)
	offSet := make(map[kernel.HarnessKind]bool, len(rule.Off))
	for _, k := range rule.Off {
		offSet[k] = true
	}
	harnesses := skillHarnessesList()
	allOn := true
	rows := make([]coreui.ListRow, 0, len(harnesses))
	for _, k := range harnesses {
		on := !offSet[k]
		if !on {
			allOn = false
		}
		nextOn := "1"
		if on {
			nextOn = "0"
		}
		var toggle *coreui.RowToggle
		if c.live {
			toggle = &coreui.RowToggle{
				Checked: on,
				Action: coreui.Action{
					ID:                 "skill_agents",
					Label:              k.DisplayName(),
					Kind:               coreui.ActionMutate,
					Target:             homeKey + "/" + nameStr,
					Payload:            map[string]string{"home": homeKey, "name": nameStr, "agent": k.ID(), "on": nextOn, "back": backRoute},
					RequiresEditUnlock: true,
				},
			}
		}
		rows = append(rows, coreui.ListRow{
			ID:     "agent-" + homeKey + "-" + nameStr + "-" + k.ID(),
			Title:  k.DisplayName(),
			Toggle: toggle,
			Muted:  !on,
		})
	}
	return allOn, rows
}

func (c *buildContext) buildSkillListRow(sk catalog.Skill, backRoute string) coreui.ListRow {
	homeKey := sk.Home.Key()
	nameStr := sk.Name.String()
	key := homeKey + "/" + nameStr
	route := fmt.Sprintf("/skills/%s/%s", url.PathEscape(homeKey), url.PathEscape(nameStr))

	var badges []coreui.Badge
	switch sk.Home.Kind {
	case catalog.SkillHomePublic:
		badges = append(badges, coreui.Badge{Label: "public", Tone: coreui.ToneNeutral})
	case catalog.SkillHomeProject:
		badges = append(badges, coreui.Badge{Label: sk.Home.Project.String(), Tone: coreui.ToneNeutral})
	case catalog.SkillHomePrivate:
		// Default home has no badge.
	}
	ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}
	activeFlag := len(sk.Flags) > 0 && !c.isFlagDismissed(ackTarget)
	statusTone := coreui.ToneNeutral
	if activeFlag {
		badges = append(badges, coreui.Badge{Label: riskSummary(sk.Flags), Tone: coreui.ToneWarn})
		statusTone = coreui.ToneWarn
	}
	if sk.Skipped != nil && *sk.Skipped != "" {
		badges = append(badges, coreui.Badge{Label: "Skipped", Tone: coreui.ToneNeutral})
	}

	allOn, agentRows := c.skillAgentSwitchRows(sk, backRoute)
	var rowToggle *coreui.RowToggle
	if c.live {
		nextAll := "1"
		if allOn {
			nextAll = "0"
		}
		rowToggle = &coreui.RowToggle{
			Checked: allOn,
			Action: coreui.Action{
				ID:                 "skill_agents",
				Label:              "All agents",
				Kind:               coreui.ActionMutate,
				Target:             key,
				Payload:            map[string]string{"home": homeKey, "name": nameStr, "agent": "all", "on": nextAll, "back": backRoute},
				RequiresEditUnlock: true,
			},
		}
	}

	facts := []coreui.Fact{
		{Key: "Lives in", Value: skillLivesInLabel(sk.Home)},
		{Key: "File", Value: sk.Path, Mono: true},
	}
	if src := skillGitHubSource(sk); src != "" {
		facts = append(facts, coreui.Fact{Key: "Source", Value: src, Mono: true})
	}
	if sk.Author != nil && *sk.Author != "" {
		facts = append(facts, coreui.Fact{Key: "Author", Value: *sk.Author})
	}
	if len(sk.Requires) > 0 {
		facts = append(facts, coreui.Fact{Key: "Needs", Value: strings.Join(sk.Requires, ", "), Mono: true})
	}
	rule := c.cat.Placements.Of(sk.Home, sk.Name)
	machSummary := "All machines"
	if len(rule.MachinesOff) > 0 {
		machSummary = fmt.Sprintf("Off on %d machine(s)", len(rule.MachinesOff))
	} else if len(rule.MachinesOn) > 0 {
		machSummary = fmt.Sprintf("Pinned on %d machine(s)", len(rule.MachinesOn))
	}
	facts = append(facts, coreui.Fact{Key: "Machines", Value: machSummary})

	detailSections := []coreui.Section{
		{
			ID:    "who-" + homeKey + "-" + nameStr,
			Title: "Who gets it",
			Rows:  agentRows,
		},
	}
	if c.live {
		detailSections = append(detailSections, coreui.Section{
			ID:    "use-" + homeKey + "-" + nameStr,
			Title: "Use in…",
			Form:  c.skillUseForm(sk, backRoute),
		})
		if src := skillGitHubSource(sk); src != "" {
			sc := kernel.GlobalScope()
			if sk.Home.Kind == catalog.SkillHomeProject {
				sc = kernel.ProjectScope(sk.Home.Project)
			}
			autoOn := c.cat.Placements.AutoUpdatesSkill(sc, sk.Name)
			nextMode := "on"
			if autoOn {
				nextMode = "off"
			}
			detailSections = append(detailSections, coreui.Section{
				ID:          "auto-" + homeKey + "-" + nameStr,
				Title:       "Auto-update",
				Description: fmt.Sprintf("When on, clean updates from %s come in on their own.", src),
				Rows: []coreui.ListRow{{
					ID:    "auto-toggle-" + key,
					Title: "Auto-update",
					Toggle: &coreui.RowToggle{
						Checked: autoOn,
						Action: coreui.Action{
							ID:                 "skills_updates_auto",
							Label:              "Auto-update",
							Kind:               coreui.ActionMutate,
							Target:             key,
							Payload:            map[string]string{"scope": key, "name": nameStr, "mode": nextMode, "back": backRoute},
							RequiresEditUnlock: true,
						},
					},
				}},
			})
		}
	}

	var detailActs []coreui.Action
	if c.live && len(sk.Flags) > 0 {
		if c.isFlagDismissed(ackTarget) {
			detailActs = append(detailActs, coreui.Action{
				ID:                 "risk_ack",
				Label:              "Restore flag",
				Kind:               coreui.ActionMutate,
				Target:             ackTarget.Key(),
				Payload:            map[string]string{"key": ackTarget.Key(), "mode": "restore", "back": backRoute},
				RequiresEditUnlock: true,
			})
		} else {
			detailActs = append(detailActs, coreui.Action{
				ID:                 "risk_ack",
				Label:              "Dismiss flag",
				Kind:               coreui.ActionMutate,
				Target:             ackTarget.Key(),
				Payload:            map[string]string{"key": ackTarget.Key(), "mode": "dismiss", "back": backRoute},
				RequiresEditUnlock: true,
			})
		}
	}
	if c.live && sk.Home.Kind == catalog.SkillHomeProject {
		detailActs = append(detailActs, coreui.Action{
			ID:                 "skill_use",
			Label:              "Move to Global",
			Kind:               coreui.ActionMutate,
			Target:             key,
			Payload:            map[string]string{"home": homeKey, "name": nameStr, "use": "global", "back": backRoute},
			RequiresEditUnlock: true,
		})
	}
	detailActs = append(detailActs,
		coreui.Action{ID: "manage-machines", Label: "Manage machines", Kind: coreui.ActionNavigate, Route: route + "#machines"},
		coreui.Action{ID: "read-skill", Label: "Read the skill", Kind: coreui.ActionNavigate, Route: route},
	)
	if c.live && sk.Home.Kind != catalog.SkillHomePublic {
		detailActs = append(detailActs, coreui.Action{
			ID:                 "delete_skill",
			Label:              "Delete",
			Kind:               coreui.ActionMutate,
			Target:             key,
			Payload:            map[string]string{"home": homeKey, "name": nameStr},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Delete skill %q?", sk.Name),
		})
	}

	return coreui.ListRow{
		ID:         key,
		Title:      nameStr,
		Subtitle:   sk.Description,
		Meta:       machSummary,
		Stripe:     "skills",
		StatusTone: statusTone,
		Badges:     badges,
		Route:      route,
		Toggle:     rowToggle,
		Details: &coreui.RowDetails{
			Summary:  sk.Description,
			Facts:    facts,
			Sections: detailSections,
			Actions:  detailActs,
		},
		Muted: sk.Skipped != nil && *sk.Skipped != "",
	}
}

func (c *buildContext) buildSkillsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Skills", "skills")
	s.CountLabel = countLabel(len(c.cat.Skills), "skill", "skills")
	s.ScopePicker = c.scopePicker("/skills", false)
	s.MachinePicker = c.machinePicker("/skills")

	attention := c.param("attention") == "1"
	attentionCount := 0
	for _, sk := range c.cat.Skills {
		if skillHasActiveAttention(c, sk) {
			attentionCount++
		}
	}
	attRoute := "/skills?attention=1"
	attTone := coreui.ActionToneDefault
	if attention {
		attRoute = "/skills"
		attTone = coreui.ActionTonePrimary
	}
	newRoute := "/skills/new"
	if c.scope != "" && c.scope != "global" {
		newRoute += "?scope=" + url.QueryEscape(c.scope)
	}
	toolbar := []coreui.Action{
		{
			ID:    "skills-attention",
			Label: fmt.Sprintf("Needs attention %d", attentionCount),
			Kind:  coreui.ActionNavigate,
			Route: attRoute,
			Tone:  attTone,
		},
	}
	if c.live {
		toolbar = append(toolbar,
			coreui.Action{ID: "skills-updates", Label: "Updates", Kind: coreui.ActionNavigate, Route: "/skills/updates"},
			coreui.Action{ID: "skills-add-github", Label: "Add from GitHub", Kind: coreui.ActionNavigate, Route: "/skills/add-github"},
			coreui.Action{ID: "new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: newRoute, Tone: coreui.ActionTonePrimary},
		)
	}
	s.ToolbarActions = toolbar

	// 1. Pending skill proposals.
	if skillProps := c.waitingProposalsOfKind(catalog.ProposalSkill); len(skillProps) > 0 {
		propRows := make([]coreui.ListRow, 0, len(skillProps))
		for _, p := range skillProps {
			desc := p.Note
			if p.Summary != nil && *p.Summary != "" {
				desc = *p.Summary
			}
			badges := []coreui.Badge{{Label: p.Machine, Tone: coreui.ToneNeutral}}
			facts := []coreui.Fact{
				{Key: "From", Value: p.Machine},
				{Key: "Found", Value: p.Proposal.Found, Mono: true},
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "proposal_approve",
						Label:              "Approve",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/skills"},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "proposal_reject",
						Label:              "Decline",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/skills"},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					},
				)
			}
			propRows = append(propRows, coreui.ListRow{
				ID:         "proposal-" + p.ID,
				Title:      p.Proposal.Name,
				Subtitle:   desc,
				Stripe:     "skills",
				StatusTone: coreui.ToneWarn,
				Badges:     badges,
				Actions:    acts,
				Details:    &coreui.RowDetails{Facts: facts, Actions: acts},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "skill-proposals",
			Title:       "Pending skill proposals",
			Count:       len(propRows),
			Stripe:      "skills",
			InfoPopover: "Paired machines staged these skills for review. They stay out of Mixtape until you approve them with your passkey or decline them.",
			Rows:        propRows,
			Collapsible: true,
		})
	}

	// 2. Group catalog skills by scope (Global vs per-project) and GitHub source.
	scopeFilter := c.scope
	if scopeFilter == "" {
		scopeFilter = "global"
	}
	var globalCustom []coreui.ListRow
	globalBySource := map[string][]coreui.ListRow{}
	var globalSourceOrder []string
	projCustom := map[string][]coreui.ListRow{}
	projBySource := map[string]map[string][]coreui.ListRow{}
	projSourceOrder := map[string][]string{}
	var projOrder []string
	seenProj := map[string]bool{}

	for _, sk := range c.cat.Skills {
		if scopeFilter != "global" {
			if sk.Home.Kind != catalog.SkillHomeProject || sk.Home.Project.String() != scopeFilter {
				continue
			}
		}
		if attention && !skillHasActiveAttention(c, sk) {
			continue
		}
		src := skillGitHubSource(sk)
		if !matchesQuery(c.query, string(sk.Name), sk.Description, sk.Home.Key(), src) {
			continue
		}
		if c.machine != "" {
			rule := c.cat.Placements.Of(sk.Home, sk.Name)
			if rule.MachineModeFor(c.machine) == catalog.MachineModeOff {
				continue
			}
		}
		row := c.buildSkillListRow(sk, normPath)
		if sk.Home.Kind == catalog.SkillHomeProject {
			pKey := sk.Home.Project.String()
			if !seenProj[pKey] {
				seenProj[pKey] = true
				projOrder = append(projOrder, pKey)
			}
			if src != "" {
				if projBySource[pKey] == nil {
					projBySource[pKey] = map[string][]coreui.ListRow{}
				}
				if _, ok := projBySource[pKey][src]; !ok {
					projSourceOrder[pKey] = append(projSourceOrder[pKey], src)
				}
				projBySource[pKey][src] = append(projBySource[pKey][src], row)
			} else {
				projCustom[pKey] = append(projCustom[pKey], row)
			}
		} else {
			if src != "" {
				if _, ok := globalBySource[src]; !ok {
					globalSourceOrder = append(globalSourceOrder, src)
				}
				globalBySource[src] = append(globalBySource[src], row)
			} else {
				globalCustom = append(globalCustom, row)
			}
		}
	}

	if scopeFilter == "global" {
		emptyMsg := "No custom skills yet."
		if c.query != "" {
			emptyMsg = "No skill here matches."
		} else if attention {
			emptyMsg = "Nothing here needs attention."
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "skills-global",
			Title:       "Global",
			Count:       len(globalCustom),
			Stripe:      "skills",
			Rows:        globalCustom,
			EmptyText:   emptyMsg,
			Collapsible: true,
		})
		sort.Strings(globalSourceOrder)
		for i, src := range globalSourceOrder {
			var srcActs []coreui.Action
			if c.live {
				srcActs = append(srcActs, coreui.Action{
					ID:                 "skill_updates_check",
					Label:              "Check for updates",
					Kind:               coreui.ActionMutate,
					RequiresEditUnlock: true,
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:          fmt.Sprintf("skills-source-%d", i),
				Title:       "From " + src,
				Count:       len(globalBySource[src]),
				Stripe:      "skills",
				Rows:        globalBySource[src],
				Actions:     srcActs,
				Collapsible: true,
			})
		}
	}

	sort.Strings(projOrder)
	for _, pKey := range projOrder {
		if len(projCustom[pKey]) > 0 || len(projSourceOrder[pKey]) == 0 {
			s.Sections = append(s.Sections, coreui.Section{
				ID:          "skills-project-" + pKey,
				Title:       pKey,
				Count:       len(projCustom[pKey]),
				Stripe:      "skills",
				Rows:        projCustom[pKey],
				EmptyText:   "None here.",
				Collapsible: true,
			})
		}
		sort.Strings(projSourceOrder[pKey])
		for i, src := range projSourceOrder[pKey] {
			s.Sections = append(s.Sections, coreui.Section{
				ID:          fmt.Sprintf("skills-project-%s-source-%d", pKey, i),
				Title:       fmt.Sprintf("%s · From %s", pKey, src),
				Count:       len(projBySource[pKey][src]),
				Stripe:      "skills",
				Rows:        projBySource[pKey][src],
				Collapsible: true,
			})
		}
	}

	// 3. Outside Mixtape (local + paired-machine remote).
	var outRows []coreui.ListRow
	keepItems := c.cat.Placements.Keep.Items
	for _, sk := range c.outside.Skills {
		if !matchesQuery(c.query, sk.Name, sk.Path) {
			continue
		}
		keepKey := "skill:" + sk.Name
		var acts []coreui.Action
		if c.live {
			acts = append(acts,
				coreui.Action{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             keepKey,
					Payload:            map[string]string{"kind": "skill", "name": sk.Name, "path": sk.Path},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             keepKey,
					Payload:            map[string]string{"key": keepKey, "back": "/skills"},
					RequiresEditUnlock: true,
				},
			)
		}
		outRows = append(outRows, coreui.ListRow{
			ID:       "outside-" + sk.Name,
			Title:    sk.Name,
			Subtitle: sk.Path,
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions:  acts,
			Details: &coreui.RowDetails{
				Facts:   []coreui.Fact{{Key: "Path", Value: sk.Path, Mono: true}},
				Actions: acts,
			},
		})
	}
	for _, cl := range c.pairedClients() {
		if cl.Report == nil || strings.EqualFold(cl.Machine, c.hubName) {
			continue
		}
		if c.machine != "" && !strings.EqualFold(c.machine, cl.Machine) {
			continue
		}
		for _, rs := range cl.Report.Outside {
			keepKey := rs.Key
			if keepKey == "" {
				keepKey = fmt.Sprintf("skill:%s:%s", strings.ToLower(cl.Machine), rs.Name)
			}
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			if !matchesQuery(c.query, rs.Name, cl.Machine, rs.Path, rs.Description) {
				continue
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts, coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             keepKey,
					Payload:            map[string]string{"key": keepKey, "back": "/skills"},
					RequiresEditUnlock: true,
				})
			}
			badges := []coreui.Badge{{Label: cl.Machine, Tone: coreui.ToneNeutral}}
			if rs.ToolOwner != nil && *rs.ToolOwner != "" {
				badges = append(badges, coreui.Badge{Label: *rs.ToolOwner, Tone: coreui.ToneNeutral})
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       fmt.Sprintf("remote-skill-%s-%s", cl.Machine, rs.Name),
				Title:    rs.Name,
				Subtitle: fmt.Sprintf("%s · %s", cl.Machine, rs.Path),
				Badges:   badges,
				Actions:  acts,
				Details: &coreui.RowDetails{
					Summary: rs.Description,
					Facts: []coreui.Fact{
						{Key: "Machine", Value: cl.Machine},
						{Key: "Path", Value: rs.Path, Mono: true},
					},
					Actions: acts,
				},
			})
		}
	}
	if len(outRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "skills-outside",
			Title:       "Outside Mixtape",
			Count:       len(outRows),
			InfoPopover: "Import copies the skill into Mixtape. Each machine then swaps its old folder for Mixtape's identical copy.",
			Rows:        outRows,
			Collapsible: true,
		})
	}

	// 4. Collapsible Agent & tool skills (built-ins reported on harnesses).
	var builtInRows []coreui.ListRow
	seenBuiltIn := map[string]bool{}
	for _, hv := range c.harnesses {
		for _, dir := range hv.SkillDirs {
			for _, ent := range dir.Entries {
				if _, isBI := ent.(catalog.SkillBuiltIn); !isBI {
					continue
				}
				name := ent.Name()
				if seenBuiltIn[name] || !matchesQuery(c.query, name, hv.Kind.DisplayName(), dir.Path) {
					continue
				}
				seenBuiltIn[name] = true
				builtInRows = append(builtInRows, coreui.ListRow{
					ID:       "builtin-" + name,
					Title:    name,
					Subtitle: hv.Kind.DisplayName(),
					Badges:   []coreui.Badge{{Label: "Built-in", Tone: coreui.ToneNeutral}},
					Details: &coreui.RowDetails{
						Facts: []coreui.Fact{
							{Key: "Agent", Value: hv.Kind.DisplayName()},
							{Key: "Path", Value: dir.Path, Mono: true},
						},
					},
				})
			}
		}
	}
	if len(builtInRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "skills-built-in",
			Title:       "Agent & tool skills",
			Count:       len(builtInRows),
			Rows:        builtInRows,
			Collapsible: true,
			Collapsed:   len(c.cat.Skills) > 0 && c.query == "",
		})
	}
	return s
}

func (c *buildContext) buildSkillNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New skill", "skills")
	s.BackRoute = "/skills"
	whereOpts := []coreui.FieldOption{{Value: "private", Label: "Global"}}
	if c.live && c.state != nil && c.state.Sources.PublicSkills != "" {
		whereOpts = append(whereOpts, coreui.FieldOption{Value: "public", Label: "Public"})
	}
	for _, p := range c.projects {
		if slug := p.Project.String(); slug != "" {
			whereOpts = append(whereOpts, coreui.FieldOption{Value: slug, Label: slug})
		}
	}
	defaultWhere := "private"
	if c.scope != "" && c.scope != "global" {
		defaultWhere = c.scope
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "skill-new-form",
		Title:  "New skill",
		Stripe: "skills",
		Form: &coreui.Form{
			ID:                 "create-skill",
			Title:              "New skill",
			SubmitLabel:        "Create",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_skill",
				Label:              "Create",
				Kind:               coreui.ActionMutate,
				Target:             defaultWhere,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "pdf-tools", Help: "Lowercase letters, digits and hyphens", Required: true},
				{Name: "description", Label: "One-line description", Kind: coreui.FieldText, Placeholder: "What it does and when to use it", Required: true},
				{Name: "home", Label: "Where", Kind: coreui.FieldSelect, Value: defaultWhere, Options: whereOpts},
				{Name: "body", Label: "SKILL.md (optional)", Kind: coreui.FieldCode, Placeholder: "Leave blank to generate a starter SKILL.md from the name and description"},
			},
		},
	})
	return s
}

func (c *buildContext) buildSkillsUpdates(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Skill updates", "skills")
	s.BackRoute = "/skills"
	autoAll := c.cat.Placements.Updates.AutoUpdateAll
	nextAll := "on"
	if autoAll {
		nextAll = "off"
	}

	var rows []coreui.ListRow
	updatable := 0
	for _, sk := range c.cat.Skills {
		src := skillGitHubSource(sk)
		key := sk.Home.Key() + "/" + sk.Name.String()
		st, hasCached := c.skillUpdateStatuses[key]
		if src == "" && !hasCached {
			continue
		}
		if src == "" {
			src = st.Source
		}
		sc := kernel.GlobalScope()
		if sk.Home.Kind == catalog.SkillHomeProject {
			sc = kernel.ProjectScope(sk.Home.Project)
		}
		autoOn := c.cat.Placements.AutoUpdatesSkill(sc, sk.Name)
		nextAuto := "on"
		if autoOn {
			nextAuto = "off"
		}
		stateLabel := "Not checked"
		tone := coreui.ToneNeutral
		var rowActs []coreui.Action
		if hasCached {
			stateLabel = st.Short
			if stateLabel == "" {
				stateLabel = st.Status
			}
			switch st.Status {
			case "clean", "merged":
				tone = coreui.ToneLive
				updatable++
				if c.live {
					rowActs = append(rowActs, coreui.Action{
						ID:                 "skill_updates_apply",
						Label:              "Update",
						Kind:               coreui.ActionMutate,
						Target:             key,
						Payload:            map[string]string{"key": key},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					})
				}
			case "conflict", "flagged", "error":
				tone = coreui.ToneWarn
			}
		}
		var toggle *coreui.RowToggle
		if c.live {
			toggle = &coreui.RowToggle{
				Checked: autoOn,
				Action: coreui.Action{
					ID:                 "skills_updates_auto",
					Label:              "Auto-update",
					Kind:               coreui.ActionMutate,
					Target:             key,
					Payload:            map[string]string{"scope": key, "name": sk.Name.String(), "mode": nextAuto, "back": "/skills/updates"},
					RequiresEditUnlock: true,
				},
			}
		}
		sub := stateLabel
		if src != "" {
			sub += " · " + src
		}
		if st.Detail != "" {
			sub += " · " + st.Detail
		}
		rows = append(rows, coreui.ListRow{
			ID:         "update-" + key,
			Title:      sk.Name.String(),
			Subtitle:   sub,
			Stripe:     "skills",
			StatusTone: tone,
			Badges:     []coreui.Badge{{Label: stateLabel, Tone: tone}},
			Route:      fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(sk.Name.String())),
			Toggle:     toggle,
			Actions:    rowActs,
		})
	}

	if c.live {
		s.ToolbarActions = []coreui.Action{
			{ID: "skill_updates_check", Label: "Check for updates", Kind: coreui.ActionMutate, RequiresEditUnlock: true},
			{ID: "skills-add-github", Label: "Add from GitHub", Kind: coreui.ActionNavigate, Route: "/skills/add-github"},
		}
		if updatable > 0 {
			s.ToolbarActions = append(s.ToolbarActions, coreui.Action{
				ID:                 "skill_updates_apply",
				Label:              fmt.Sprintf("Update all (%d)", updatable),
				Kind:               coreui.ActionMutate,
				Target:             "all",
				Payload:            map[string]string{"all": "true"},
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			})
		}
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:          "skills-updates-auto",
		Title:       "Auto-update",
		Description: "Auto-update checks GitHub every 6 hours.",
		Stripe:      "skills",
		Rows: []coreui.ListRow{{
			ID:       "auto-update-all",
			Title:    "Auto-update tracked skills",
			Subtitle: "Commits clean, unedited, unflagged updates automatically.",
			Toggle: &coreui.RowToggle{
				Checked: autoAll,
				Action: coreui.Action{
					ID:                 "skills_updates_auto",
					Label:              "Auto-update",
					Kind:               coreui.ActionMutate,
					Target:             "all",
					Payload:            map[string]string{"scope": "all", "mode": nextAll, "back": "/skills/updates"},
					RequiresEditUnlock: true,
				},
			},
		}},
	})

	checkedNote := "Not checked yet."
	if c.skillUpdatesCheckedAt > 0 {
		checkedNote = "Checked at " + time.Unix(c.skillUpdatesCheckedAt, 0).UTC().Format("15:04") + " UTC."
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "from-github",
		Title:       "Installed from GitHub",
		Count:       len(rows),
		Description: checkedNote,
		Stripe:      "skills",
		Rows:        rows,
		EmptyText:   "No skill here was installed from GitHub.",
	})
	return s
}

func (c *buildContext) buildSkillsAddGitHub(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "Add from GitHub", "skills")
	s.BackRoute = "/skills"
	targetOpts := []coreui.FieldOption{{Value: "global", Label: "Global (private)"}}
	if c.live && c.state != nil && c.state.Sources.PublicSkills != "" {
		targetOpts = append(targetOpts, coreui.FieldOption{Value: "public", Label: "Public skills"})
	}
	for _, p := range c.projects {
		if slug := p.Project.String(); slug != "" {
			targetOpts = append(targetOpts, coreui.FieldOption{Value: "project:" + slug, Label: slug})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "add-github",
		Title:       "Find skills in a repo",
		Description: "Reads the public repo once, without signing in to GitHub.",
		Stripe:      "skills",
		Form: &coreui.Form{
			ID:                 "skill-add-github",
			SubmitLabel:        "Add from GitHub",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "skill_add_github",
				Label:              "Add from GitHub",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "repo", Label: "Repository", Kind: coreui.FieldText, Placeholder: "owner/repo, GitHub URL, or folder/SKILL.md URL", Required: true},
				{Name: "git_ref", Label: "Branch or tag", Kind: coreui.FieldText, Placeholder: "default branch"},
				{Name: "target", Label: "Add to", Kind: coreui.FieldSelect, Value: "global", Options: targetOpts},
				{Name: "skills", Label: "Specific skill folders (optional)", Kind: coreui.FieldText, Placeholder: "Leave blank to add all clean skills found"},
			},
		},
	})
	return s
}

func (c *buildContext) buildSkillDetail(normPath string, sk catalog.Skill) coreui.Screen {
	homeKey := sk.Home.Key()
	nameStr := sk.Name.String()
	key := homeKey + "/" + nameStr
	s := c.baseScreen(normPath, "detail", nameStr, "skills")
	s.IsDetailTitle = true
	s.BackRoute = "/skills"
	editRoute := fmt.Sprintf("/skills/%s/%s/edit", url.PathEscape(homeKey), url.PathEscape(nameStr))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-skill", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
			{
				ID:                 "delete_skill",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             key,
				Payload:            map[string]string{"home": homeKey, "name": nameStr},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Delete skill %q?", sk.Name),
			},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "skill-body",
		Title:       "SKILL.md",
		Description: sk.Description,
		Stripe:      "skills",
		Markdown:    coreui.ParseMarkdown(string(sk.Body.Raw())),
	})

	// 2-col Aside: Risk, Facts, Who gets it, Machines, Files.
	ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}
	if riskSec := c.buildRiskSection(sk.Flags, ackTarget, normPath); riskSec != nil {
		s.Aside = append(s.Aside, *riskSec)
	}

	factRows := []coreui.ListRow{
		{ID: "fact-lives-in", Title: "Lives in", Meta: skillLivesInLabel(sk.Home)},
		{ID: "fact-file", Title: "File", Meta: sk.Path},
	}
	if src := skillGitHubSource(sk); src != "" {
		factRows = append(factRows, coreui.ListRow{ID: "fact-source", Title: "Source", Meta: src})
	}
	if sk.Author != nil && *sk.Author != "" {
		factRows = append(factRows, coreui.ListRow{ID: "fact-author", Title: "Author", Meta: *sk.Author})
	}
	if sk.Homepage != nil && *sk.Homepage != "" {
		factRows = append(factRows, coreui.ListRow{ID: "fact-homepage", Title: "Homepage", Meta: *sk.Homepage})
	}
	if len(sk.Requires) > 0 {
		factRows = append(factRows, coreui.ListRow{ID: "fact-needs", Title: "Needs", Meta: strings.Join(sk.Requires, ", ")})
	}
	factActions := []coreui.Action{
		{ID: "copy-raw-markdown", Label: "Copy raw markdown", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": string(sk.Body.Raw())}},
	}
	if ghURL := skillGitHubURL(sk); ghURL != "" {
		factActions = append(factActions, coreui.Action{ID: "open-github", Label: "Open on GitHub", Kind: coreui.ActionOpenExternal, Target: ghURL})
	}
	var dupForm *coreui.Form
	if c.live {
		dupForm = &coreui.Form{
			ID:                 "duplicate-skill",
			Title:              "Duplicate skill",
			SubmitLabel:        "Duplicate",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "skill_duplicate",
				Label:              "Duplicate",
				Kind:               coreui.ActionMutate,
				Target:             key,
				Payload:            map[string]string{"home": homeKey, "name": nameStr},
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "new_name", Label: "New skill name", Kind: coreui.FieldText, Value: nameStr + "-copy", Placeholder: nameStr + "-copy", Required: true},
			},
		}
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:      "skill-facts",
		Title:   "Facts",
		Rows:    factRows,
		Actions: factActions,
		Form:    dupForm,
	})

	allOn, agentRows := c.skillAgentSwitchRows(sk, normPath)
	whoRows := make([]coreui.ListRow, 0, len(agentRows)+1)
	if c.live {
		nextAll := "1"
		if allOn {
			nextAll = "0"
		}
		whoRows = append(whoRows, coreui.ListRow{
			ID:    "skill-all-agents",
			Title: "All agents",
			Toggle: &coreui.RowToggle{
				Checked: allOn,
				Action: coreui.Action{
					ID:                 "skill_agents",
					Label:              "All agents",
					Kind:               coreui.ActionMutate,
					Target:             key,
					Payload:            map[string]string{"home": homeKey, "name": nameStr, "agent": "all", "on": nextAll, "back": normPath},
					RequiresEditUnlock: true,
				},
			},
		})
	}
	whoRows = append(whoRows, agentRows...)
	var useForm *coreui.Form
	if c.live {
		useForm = c.skillUseForm(sk, normPath)
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:    "skill-who-gets-it",
		Title: "Who gets it",
		Rows:  whoRows,
		Form:  useForm,
	})

	machines := c.allMachineNames()
	if len(machines) > 0 {
		rule := c.cat.Placements.Of(sk.Home, sk.Name)
		mRows := make([]coreui.ListRow, 0, len(machines))
		for _, m := range machines {
			active := rule.MachineModeFor(m) != catalog.MachineModeOff
			nextMode := "on"
			if active {
				nextMode = "off"
			}
			var toggle *coreui.RowToggle
			if c.live {
				toggle = &coreui.RowToggle{
					Checked: active,
					Action: coreui.Action{
						ID:                 "skill_machines",
						Label:              m,
						Kind:               coreui.ActionMutate,
						Target:             key,
						Payload:            map[string]string{"home": homeKey, "name": nameStr, "machine": m, "mode": nextMode, "back": normPath},
						RequiresEditUnlock: true,
					},
				}
			}
			var badges []coreui.Badge
			if strings.EqualFold(m, c.hubName) && c.hubName != "" {
				badges = append(badges, coreui.Badge{Label: "Hub", Tone: coreui.ToneNeutral})
			}
			mRows = append(mRows, coreui.ListRow{
				ID:     "skill-machine-" + m,
				Title:  m,
				Badges: badges,
				Toggle: toggle,
				Muted:  !active,
			})
		}
		var machActs []coreui.Action
		if c.live && (len(rule.MachinesOff) > 0 || len(rule.MachinesOn) > 0) {
			machActs = append(machActs, coreui.Action{
				ID:                 "skill_machines",
				Label:              "Use on all machines",
				Kind:               coreui.ActionMutate,
				Target:             key,
				Payload:            map[string]string{"home": homeKey, "name": nameStr, "reset": "1", "back": normPath},
				RequiresEditUnlock: true,
			})
		}
		s.Aside = append(s.Aside, coreui.Section{
			ID:          "skill-machines",
			Title:       "Machines",
			Count:       len(mRows),
			Rows:        mRows,
			Actions:     machActs,
			Collapsible: true,
		})
	}

	if len(sk.Files) > 0 {
		fileRows := make([]coreui.ListRow, 0, len(sk.Files))
		for _, f := range sk.Files {
			fileRows = append(fileRows, coreui.ListRow{ID: f, Title: f})
		}
		s.Aside = append(s.Aside, coreui.Section{
			ID:      "skill-files",
			Title:   "Files",
			Count:   len(fileRows),
			Rows:    fileRows,
			Actions: []coreui.Action{{ID: "all-skills", Label: "All skills", Kind: coreui.ActionNavigate, Route: "/skills"}},
		})
	}
	return s
}

func (c *buildContext) buildSkillEdit(normPath string, sk catalog.Skill) coreui.Screen {
	detailRoute := fmt.Sprintf("/skills/%s/%s", url.PathEscape(sk.Home.Key()), url.PathEscape(string(sk.Name)))
	s := c.baseScreen(normPath, "form", "Edit "+string(sk.Name), "skills")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "skill-edit-form",
		Title:  "SKILL.md",
		Stripe: "skills",
		Form: &coreui.Form{
			ID:                 "save-skill",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_skill",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             sk.Home.Key() + "/" + string(sk.Name),
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "home", Label: "Home", Kind: coreui.FieldText, Value: sk.Home.Key(), ReadOnly: true},
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: string(sk.Name), ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(sk.Body.Raw()), Required: true},
			},
			SecondaryActions: []coreui.Action{
				{
					ID:                 "delete_skill",
					Label:              "Delete",
					Kind:               coreui.ActionMutate,
					Target:             sk.Home.Key() + "/" + string(sk.Name),
					Payload:            map[string]string{"home": sk.Home.Key(), "name": string(sk.Name)},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Delete skill %q?", sk.Name),
				},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Instructions

const codexInstructionMaxBytes = 32 * 1024

func (c *buildContext) buildInstructionsRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildInstructionsList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildInstructionNewForm(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, fileName := segs[1], segs[2]
		inst, found := c.findInstruction(scopeKey, fileName)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: instruction %s/%s", ErrNotFound, scopeKey, fileName)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildInstructionEdit(normPath, inst), nil
		}
		if len(segs) == 3 {
			return c.buildInstructionDetail(normPath, inst), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func scopeKeyOf(sc kernel.Scope) string {
	if sc.IsGlobal() {
		return "global"
	}
	return sc.Project.String()
}

func (c *buildContext) findInstruction(scopeKey, fileName string) (catalog.InstructionFile, bool) {
	for _, inst := range c.cat.Instructions {
		if scopeKeyOf(inst.Scope) == scopeKey && inst.FileName == fileName {
			return inst, true
		}
	}
	return catalog.InstructionFile{}, false
}

func instructionSubtitle(inst catalog.InstructionFile, scKey string) string {
	if p := strings.TrimSpace(inst.Path); p != "" && p != inst.FileName && p != scKey {
		return p
	}
	for _, line := range strings.Split(string(inst.Body.Raw()), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "---" {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "# ")
		trimmed = strings.TrimSpace(trimmed)
		if trimmed == "" || trimmed == scKey || trimmed == inst.FileName {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 96 {
			return string(runes[:95]) + "…"
		}
		return trimmed
	}
	return ""
}

func instructionSizeInfo(text string) (label string, detail string, warn bool) {
	n := len(text)
	lines := strings.Count(text, "\n") + 1
	if n == 0 {
		lines = 0
	}
	label = formatHumanBytes(uint64(max(n, 0))) // #nosec G115 -- non-negative len
	detail = fmt.Sprintf("%s · %d lines", label, lines)
	if n > codexInstructionMaxBytes {
		warn = true
		detail += " · exceeds Codex 32 KB limit"
	}
	return label, detail, warn
}

func (c *buildContext) instructionAgentSwitchRows(inst catalog.InstructionFile, scKey, backRoute string) []coreui.ListRow {
	harnesses := skillHarnessesList()
	rows := make([]coreui.ListRow, 0, len(harnesses))
	for _, k := range harnesses {
		var on bool
		if inst.Scope.IsGlobal() {
			on = !c.cat.Placements.Instructions.InstructionGlobalOff(k)
		} else {
			on = true
			if rule, ok := c.cat.Placements.Instructions.ProjectInstructionRule(scKey, inst.FileName); ok && rule != nil {
				on = !slices.Contains(rule.Off, k)
			}
		}
		nextMode := "on"
		if on {
			nextMode = "off"
		}
		var toggle *coreui.RowToggle
		if c.live {
			toggle = &coreui.RowToggle{
				Checked: on,
				Action: coreui.Action{
					ID:                 "instruction_agents",
					Label:              k.DisplayName(),
					Kind:               coreui.ActionMutate,
					Target:             scKey + "/" + inst.FileName,
					Payload:            map[string]string{"scope": scKey, "file": inst.FileName, "agent": k.ID(), "mode": nextMode, "back": backRoute},
					RequiresEditUnlock: true,
				},
			}
		}
		rows = append(rows, coreui.ListRow{
			ID:     "inst-agent-" + scKey + "-" + inst.FileName + "-" + k.ID(),
			Title:  k.DisplayName(),
			Toggle: toggle,
			Muted:  !on,
		})
	}
	return rows
}

func (c *buildContext) claudeAgentsMDForm(backRoute string) *coreui.Form {
	cur := catalog.ClaudeAgentsMdWhenNoClaudeMd
	if c.cat.Placements.Instructions.ClaudeReadsAgentsMd != nil {
		cur = *c.cat.Placements.Instructions.ClaudeReadsAgentsMd
	}
	return &coreui.Form{
		ID:                 "claude-agents-md",
		SubmitLabel:        "Save",
		RequiresEditUnlock: true,
		Action: coreui.Action{
			ID:                 "claude_agents_md",
			Label:              "Save",
			Kind:               coreui.ActionMutate,
			Payload:            map[string]string{"back": backRoute},
			Tone:               coreui.ActionToneDefault,
			RequiresEditUnlock: true,
		},
		Fields: []coreui.Field{{
			Name:  "value",
			Label: "Claude Code reads a project's AGENTS.md",
			Kind:  coreui.FieldSelect,
			Value: cur.ID(),
			Options: []coreui.FieldOption{
				{Value: catalog.ClaudeAgentsMdWhenNoClaudeMd.ID(), Label: "When there's no CLAUDE.md"},
				{Value: catalog.ClaudeAgentsMdAlongside.ID(), Label: "Alongside CLAUDE.md"},
				{Value: catalog.ClaudeAgentsMdNever.ID(), Label: "Never"},
			},
		}},
	}
}

func (c *buildContext) buildInstructionListRow(inst catalog.InstructionFile, scKey, backRoute string) coreui.ListRow {
	route := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
	sizeLbl, sizeDetail, sizeWarn := instructionSizeInfo(string(inst.Body.Raw()))
	var badges []coreui.Badge
	statusTone := coreui.ToneNeutral
	if sizeWarn {
		badges = append(badges, coreui.Badge{Label: "> 32 KB (Codex limit)", Tone: coreui.ToneWarn})
		statusTone = coreui.ToneWarn
	}
	ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}
	if len(inst.Flags) > 0 && !c.isFlagDismissed(ackTarget) {
		badges = append(badges, coreui.Badge{Label: riskSummary(inst.Flags), Tone: coreui.ToneWarn})
		statusTone = coreui.ToneWarn
	}
	agentRows := c.instructionAgentSwitchRows(inst, scKey, backRoute)
	facts := []coreui.Fact{
		{Key: "File", Value: inst.Path, Mono: true},
		{Key: "Size", Value: sizeDetail, Mono: true},
	}
	detailActs := []coreui.Action{
		{ID: "open-instruction", Label: "Open " + inst.FileName, Kind: coreui.ActionNavigate, Route: route},
	}
	if c.live {
		detailActs = append(detailActs, coreui.Action{ID: "edit-instruction", Label: "Edit", Kind: coreui.ActionNavigate, Route: route + "/edit"})
		if !inst.Scope.IsGlobal() {
			if inst.FileName == "CLAUDE.md" {
				detailActs = append(detailActs, coreui.Action{
					ID:                 "instruction_action",
					Label:              "Rename to AGENTS.md",
					Kind:               coreui.ActionMutate,
					Target:             scKey + "/" + inst.FileName,
					Payload:            map[string]string{"scope": scKey, "file": inst.FileName, "action": "to-agents"},
					RequiresEditUnlock: true,
				})
			}
			detailActs = append(detailActs, coreui.Action{
				ID:                 "instruction_action",
				Label:              "Move to Global",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + inst.FileName,
				Payload:            map[string]string{"scope": scKey, "file": inst.FileName, "action": "to-global"},
				RequiresEditUnlock: true,
			})
		}
		if len(inst.Flags) > 0 {
			mode := "dismiss"
			lbl := "Dismiss flag"
			if c.isFlagDismissed(ackTarget) {
				mode = "restore"
				lbl = "Restore flag"
			}
			detailActs = append(detailActs, coreui.Action{
				ID:                 "risk_ack",
				Label:              lbl,
				Kind:               coreui.ActionMutate,
				Target:             ackTarget.Key(),
				Payload:            map[string]string{"key": ackTarget.Key(), "mode": mode, "back": backRoute},
				RequiresEditUnlock: true,
			})
		}
	}
	return coreui.ListRow{
		ID:         scKey + "/" + inst.FileName,
		Title:      inst.FileName,
		Subtitle:   instructionSubtitle(inst, scKey),
		Meta:       sizeLbl,
		Stripe:     "instructions",
		StatusTone: statusTone,
		Badges:     badges,
		Route:      route,
		Details: &coreui.RowDetails{
			Facts: facts,
			Sections: []coreui.Section{{
				ID:    "inst-who-" + scKey + "-" + inst.FileName,
				Title: "Who reads it",
				Rows:  agentRows,
			}},
			Actions: detailActs,
		},
	}
}

func (c *buildContext) buildInstructionsList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Instructions", "instructions")
	s.CountLabel = countLabel(len(c.cat.Instructions), "file", "files")
	s.ScopePicker = c.scopePicker("/instructions", true)
	s.MachinePicker = c.machinePicker("/instructions")

	// Read-only agent workspace scope view (agent:<slug>).
	if strings.HasPrefix(c.scope, "agent:") {
		slug := strings.TrimPrefix(c.scope, "agent:")
		if ws, ok := c.findWorkspace(slug); ok {
			title := ws.Config.EffectiveDisplayName()
			s.Banners = append(s.Banners, coreui.Banner{
				Tone:  coreui.ToneNeutral,
				Title: title + " · Synced backup (read-only)",
				Body:  "Viewing backed-up agent instructions read-only.",
				Actions: []coreui.Action{{
					ID:    "open-agent-workspace",
					Label: "Open workspace →",
					Kind:  coreui.ActionNavigate,
					Route: "/agents/" + url.PathEscape(slug),
				}},
			})
			if ws.Instructions != nil {
				s.Sections = append(s.Sections, coreui.Section{
					ID:          "agent-instructions",
					Title:       ws.Instructions.RelPath,
					Description: "Synced backup (read-only)",
					Stripe:      "instructions",
					Markdown:    coreui.ParseMarkdown(string(ws.Instructions.Body.Raw())),
				})
			} else {
				s.Sections = append(s.Sections, coreui.Section{
					ID:        "agent-instructions-empty",
					Title:     "Backed-up instructions",
					Stripe:    "instructions",
					EmptyText: fmt.Sprintf("No instruction or identity files backed up for %s yet.", title),
				})
			}
			return s
		}
	}

	// 1. Pending instruction proposals.
	if instProps := c.waitingProposalsOfKind(catalog.ProposalInstruction); len(instProps) > 0 {
		propRows := make([]coreui.ListRow, 0, len(instProps))
		for _, p := range instProps {
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "proposal_approve",
						Label:              "Merge into Global",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/instructions"},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "proposal_reject",
						Label:              "Decline",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/instructions"},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					},
				)
			}
			propRows = append(propRows, coreui.ListRow{
				ID:         "inst-proposal-" + p.ID,
				Title:      p.Proposal.Name,
				Subtitle:   p.Proposal.Found,
				Meta:       formatRelTime(p.ReceivedAt, c.nowUnix),
				Stripe:     "instructions",
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: p.Machine, Tone: coreui.ToneNeutral}},
				Actions:    acts,
				Details: &coreui.RowDetails{
					Facts: []coreui.Fact{
						{Key: "From", Value: p.Machine},
						{Key: "Found", Value: p.Proposal.Found, Mono: true},
						{Key: "Goes to", Value: "AGENTS.md", Mono: true},
					},
					Actions: acts,
				},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "instruction-proposals",
			Title:       "Pending instruction proposals",
			Count:       len(propRows),
			Stripe:      "instructions",
			InfoPopover: "Paired machines staged these home instruction files. Merging appends their text to Global AGENTS.md without overwriting existing rules.",
			Rows:        propRows,
			Collapsible: true,
		})
	}

	// 2. Global + per-project instruction sections.
	scopeFilter := c.scope
	if scopeFilter == "" {
		scopeFilter = "global"
	}
	var globalRows []coreui.ListRow
	projRows := map[string][]coreui.ListRow{}
	var projOrder []string
	seenProj := map[string]bool{}
	for _, inst := range c.cat.Instructions {
		scKey := scopeKeyOf(inst.Scope)
		if scopeFilter != "global" && scKey != scopeFilter {
			continue
		}
		if !matchesQuery(c.query, inst.FileName, scKey, inst.Path) {
			continue
		}
		row := c.buildInstructionListRow(inst, scKey, normPath)
		if inst.Scope.IsGlobal() {
			globalRows = append(globalRows, row)
		} else {
			if !seenProj[scKey] {
				seenProj[scKey] = true
				projOrder = append(projOrder, scKey)
			}
			projRows[scKey] = append(projRows[scKey], row)
		}
	}

	if scopeFilter == "global" {
		globalCount := 0
		if c.query != "" || len(projOrder) > 0 || len(c.outside.Instructions) > 0 {
			globalCount = len(globalRows)
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "instructions-global",
			Title:     "Global",
			Count:     globalCount,
			Stripe:    "instructions",
			Rows:      globalRows,
			EmptyText: "No global instructions file yet.",
		})
	}

	sort.Strings(projOrder)
	for _, pKey := range projOrder {
		var pActs []coreui.Action
		if c.live {
			pActs = append(pActs, coreui.Action{
				ID:                 "instruction_action",
				Label:              "Copy Global into AGENTS.md",
				Kind:               coreui.ActionMutate,
				Target:             pKey + "/AGENTS.md",
				Payload:            map[string]string{"scope": pKey, "file": "AGENTS.md", "action": "from-global"},
				RequiresEditUnlock: true,
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:        "instructions-project-" + pKey,
			Title:     pKey,
			Count:     len(projRows[pKey]),
			Stripe:    "instructions",
			Rows:      projRows[pKey],
			Actions:   pActs,
			EmptyText: "No instruction files in this project.",
		})
	}

	// 3. Agents' own files (local + paired-machine remote).
	var outRows []coreui.ListRow
	keepItems := c.cat.Placements.Keep.Items
	for _, inst := range c.outside.Instructions {
		label := inst.Shown
		if label == "" {
			label = inst.Path
		}
		if !matchesQuery(c.query, label, inst.Path, inst.Key, inst.Kind.DisplayName()) {
			continue
		}
		var acts []coreui.Action
		if c.live {
			acts = append(acts,
				coreui.Action{
					ID:                 "instruction_action",
					Label:              "Use Global instead",
					Kind:               coreui.ActionMutate,
					Target:             "global/" + inst.Kind.ID(),
					Payload:            map[string]string{"scope": "global", "file": inst.Kind.ID(), "action": "use-global"},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             inst.Key,
					Payload:            map[string]string{"key": inst.Key, "back": "/instructions"},
					RequiresEditUnlock: true,
				},
			)
		}
		outRows = append(outRows, coreui.ListRow{
			ID:       "outside-" + inst.Key,
			Title:    inst.Kind.DisplayName(),
			Subtitle: label,
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions:  acts,
			Details: &coreui.RowDetails{
				Facts: []coreui.Fact{
					{Key: "Agent", Value: inst.Kind.DisplayName()},
					{Key: "File", Value: inst.Path, Mono: true},
				},
				Actions: acts,
			},
		})
	}
	for _, cl := range c.pairedClients() {
		if cl.Report == nil || strings.EqualFold(cl.Machine, c.hubName) {
			continue
		}
		if c.machine != "" && !strings.EqualFold(c.machine, cl.Machine) {
			continue
		}
		for _, hv := range cl.Report.Harnesses {
			if hv.Instructions != "separate" {
				continue
			}
			keepKey := fmt.Sprintf("instruction:%s:%s", strings.ToLower(cl.Machine), hv.Kind.ID())
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			if !matchesQuery(c.query, cl.Machine, hv.Kind.DisplayName()) {
				continue
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts, coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             keepKey,
					Payload:            map[string]string{"key": keepKey, "back": "/instructions"},
					RequiresEditUnlock: true,
				})
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       fmt.Sprintf("remote-inst-%s-%s", cl.Machine, hv.Kind.ID()),
				Title:    hv.Kind.DisplayName(),
				Subtitle: fmt.Sprintf("%s · Own instructions file", cl.Machine),
				Badges:   []coreui.Badge{{Label: cl.Machine, Tone: coreui.ToneNeutral}},
				Actions:  acts,
				Details: &coreui.RowDetails{
					Facts: []coreui.Fact{
						{Key: "Machine", Value: cl.Machine},
						{Key: "Agent", Value: hv.Kind.DisplayName()},
					},
					Actions: acts,
				},
			})
		}
	}
	if len(outRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "instructions-outside",
			Title:       "Agents' own files",
			Count:       len(outRows),
			Rows:        outRows,
			Collapsible: true,
		})
	}

	// 4. More settings: Claude Code reads a project's AGENTS.md.
	if c.live {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "claude-agents-md-section",
			Title:       "More settings",
			InfoPopover: "Global Claude Code setting (applies to all projects on Claude Code >= 2.1.277). Use a project file's Claude switch for a per-project local git-excluded @AGENTS.md bridge instead.",
			Form:        c.claudeAgentsMDForm(normPath),
		})
	}
	return s
}

func (c *buildContext) buildInstructionNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New instruction", "instructions")
	s.BackRoute = "/instructions"
	scopeOpts := []coreui.FieldOption{{Value: "global", Label: "Global"}}
	for _, p := range c.projects {
		if slug := string(p.Project); slug != "" {
			scopeOpts = append(scopeOpts, coreui.FieldOption{Value: slug, Label: slug})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "instruction-new-form",
		Title:  "Create instruction",
		Stripe: "instructions",
		Form: &coreui.Form{
			ID:                 "create-instruction",
			Title:              "New instruction",
			SubmitLabel:        "Create instruction",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_instruction",
				Label:              "Create instruction",
				Kind:               coreui.ActionMutate,
				Target:             "global",
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldSelect, Value: "global", Options: scopeOpts},
				{Name: "file", Label: "File name", Kind: coreui.FieldText, Value: "AGENTS.md", Placeholder: "AGENTS.md", Help: "Use AGENTS.md (global or project) or CLAUDE.md (project).", Required: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Placeholder: "# Instructions\n\n", Required: true},
			},
		},
	})
	return s
}

func (c *buildContext) buildInstructionDetail(normPath string, inst catalog.InstructionFile) coreui.Screen {
	scKey := scopeKeyOf(inst.Scope)
	s := c.baseScreen(normPath, "detail", inst.FileName, "instructions")
	s.IsDetailTitle = true
	s.BackRoute = "/instructions"
	editRoute := fmt.Sprintf("/instructions/%s/%s/edit", url.PathEscape(scKey), url.PathEscape(inst.FileName))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-instruction", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:       "instruction-body",
		Title:    inst.FileName,
		Stripe:   "instructions",
		Markdown: coreui.ParseMarkdown(string(inst.Body.Raw())),
	})

	// 2-col Aside: Risk, Facts, Who reads it, Claude reads AGENTS.md, Change.
	ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}
	if riskSec := c.buildRiskSection(inst.Flags, ackTarget, normPath); riskSec != nil {
		s.Aside = append(s.Aside, *riskSec)
	}
	_, sizeDetail, sizeWarn := instructionSizeInfo(string(inst.Body.Raw()))
	sizeTone := coreui.ToneNeutral
	if sizeWarn {
		sizeTone = coreui.ToneWarn
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:    "instruction-facts",
		Title: "Facts",
		Rows: []coreui.ListRow{
			{ID: "fact-file", Title: "File", Meta: inst.Path},
			{ID: "fact-size", Title: "Size", Meta: sizeDetail, StatusTone: sizeTone},
		},
		Actions: []coreui.Action{
			{ID: "copy-raw-markdown", Label: "Copy raw markdown", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": string(inst.Body.Raw())}},
		},
	})
	s.Aside = append(s.Aside, coreui.Section{
		ID:    "instruction-who-reads",
		Title: "Who reads it",
		Rows:  c.instructionAgentSwitchRows(inst, scKey, normPath),
	})
	if c.live && !inst.Scope.IsGlobal() && (inst.FileName == "AGENTS.md" || inst.FileName == "CLAUDE.md") {
		s.Aside = append(s.Aside, coreui.Section{
			ID:          "instruction-claude-rule",
			Title:       "Claude reads AGENTS.md",
			InfoPopover: "Global Claude Code setting (applies to all projects on Claude Code >= 2.1.277). Use the Claude switch above for a per-project local git-excluded @AGENTS.md bridge instead.",
			Form:        c.claudeAgentsMDForm(normPath),
		})
	}
	changeActs := []coreui.Action{}
	if c.live && !inst.Scope.IsGlobal() {
		if inst.FileName == "CLAUDE.md" {
			changeActs = append(changeActs, coreui.Action{
				ID:                 "instruction_action",
				Label:              "Rename to AGENTS.md",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + inst.FileName,
				Payload:            map[string]string{"scope": scKey, "file": inst.FileName, "action": "to-agents"},
				RequiresEditUnlock: true,
			})
		}
		changeActs = append(changeActs, coreui.Action{
			ID:                 "instruction_action",
			Label:              "Move to Global",
			Kind:               coreui.ActionMutate,
			Target:             scKey + "/" + inst.FileName,
			Payload:            map[string]string{"scope": scKey, "file": inst.FileName, "action": "to-global"},
			RequiresEditUnlock: true,
		})
	}
	changeActs = append(changeActs, coreui.Action{ID: "all-instructions", Label: "All instructions", Kind: coreui.ActionNavigate, Route: "/instructions"})
	s.Aside = append(s.Aside, coreui.Section{
		ID:      "instruction-change",
		Title:   "Change",
		Actions: changeActs,
	})
	return s
}

func (c *buildContext) buildInstructionEdit(normPath string, inst catalog.InstructionFile) coreui.Screen {
	scKey := scopeKeyOf(inst.Scope)
	detailRoute := fmt.Sprintf("/instructions/%s/%s", url.PathEscape(scKey), url.PathEscape(inst.FileName))
	s := c.baseScreen(normPath, "form", "Edit "+inst.FileName, "instructions")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "instruction-edit-form",
		Title:  inst.FileName,
		Stripe: "instructions",
		Form: &coreui.Form{
			ID:                 "save-instruction",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_instruction",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + inst.FileName,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldText, Value: scKey, ReadOnly: true},
				{Name: "file", Label: "File", Kind: coreui.FieldText, Value: inst.FileName, ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(inst.Body.Raw()), Required: true},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Memory

func memoryNoteRoute(p catalog.MemoryPage) string {
	route := "/memory/" + url.PathEscape(p.Name)
	if !p.Scope.IsGlobal() {
		route += "?scope=" + url.QueryEscape(p.Scope.Project.String())
	}
	return route
}

func (c *buildContext) buildMemoryRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildMemoryList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildMemoryNewForm(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "proposals" {
		return c.buildMemoryProposals(normPath), nil
	}
	if len(segs) >= 2 {
		isEdit := len(segs) >= 3 && segs[len(segs)-1] == "edit"
		nameSegs := segs[1:]
		if isEdit {
			nameSegs = segs[1 : len(segs)-1]
		}
		name := strings.Join(nameSegs, "/")
		page, found := c.findMemory(name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: memory %s", ErrNotFound, name)
		}
		if isEdit {
			return c.buildMemoryEdit(normPath, page), nil
		}
		return c.buildMemoryDetail(normPath, page), nil
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findMemory(name string) (catalog.MemoryPage, bool) {
	clean := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(name)), "/"), ".md")
	scopeParam := c.scope
	var fallback *catalog.MemoryPage
	for i := range c.cat.Memory {
		p := &c.cat.Memory[i]
		rel := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(p.File), "memory/"), ".md")
		matched := p.Name == name || p.Name == clean || rel == clean || filepath.ToSlash(p.File) == name
		if !matched {
			continue
		}
		if scopeParam != "" && scopeParam != "global" {
			if !p.Scope.IsGlobal() && p.Scope.Project.String() == scopeParam {
				return *p, true
			}
			if fallback == nil {
				fallback = p
			}
			continue
		}
		if p.Scope.IsGlobal() {
			return *p, true
		}
		if fallback == nil {
			fallback = p
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return catalog.MemoryPage{}, false
}

func formatDreamLastRun(run dream.RunReport) string {
	date := formatDay(run.At)
	mode := run.Mode.DisplayName()
	if mode == "" {
		mode = string(run.Mode)
	}
	var meta []string
	if mode != "" {
		meta = append(meta, mode)
	}
	if run.Machine != "" {
		meta = append(meta, run.Machine)
	}
	out := " · Last dreamed " + date
	if len(meta) > 0 {
		out += " (" + strings.Join(meta, ", ") + ")"
	}
	if !run.OK {
		out += " · failed"
	}
	return out
}

func dreamScopesSummary(cfg dream.Config) string {
	var parts []string
	if cfg.Scopes.Memory != dream.ScopeOff {
		parts = append(parts, "Memory: "+string(cfg.Scopes.Memory))
	}
	if cfg.Scopes.Instructions != dream.ScopeOff {
		parts = append(parts, "Instructions: "+string(cfg.Scopes.Instructions))
	}
	if cfg.Scopes.Skills != dream.ScopeOff {
		parts = append(parts, "Skills: "+string(cfg.Scopes.Skills))
	}
	if len(parts) == 0 {
		return "Reviews recent sessions in the background to tidy memory, instructions, and skills."
	}
	return strings.Join(parts, " · ")
}

func (c *buildContext) memoryHostPicker(route string) *coreui.SelectPicker {
	opts := []coreui.FieldOption{
		{Value: "all", Label: "All hosts"},
		{Value: "shared", Label: "Shared"},
	}
	seen := map[string]bool{"": true, "all": true, "shared": true}
	var extra []string
	add := func(h string) {
		h = strings.TrimSpace(h)
		low := strings.ToLower(h)
		if h == "" || seen[low] {
			return
		}
		seen[low] = true
		extra = append(extra, h)
	}
	for _, p := range c.cat.Memory {
		add(p.Host)
	}
	for _, m := range c.allMachineNames() {
		add(m)
	}
	sort.Strings(extra)
	for _, h := range extra {
		opts = append(opts, coreui.FieldOption{Value: h, Label: h})
	}
	sel := c.host
	if sel == "" {
		sel = "all"
	}
	return &coreui.SelectPicker{
		Name:     "host",
		Label:    "Host",
		Selected: sel,
		Options:  opts,
		Route:    route,
	}
}

func (c *buildContext) buildMemoryList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Memory", "memory")
	s.CountLabel = countLabel(len(c.cat.Memory), "note", "notes")
	s.ScopePicker = c.scopePicker("/memory", true)

	// Read-only agent workspace memory view (agent:<slug>).
	if strings.HasPrefix(c.scope, "agent:") {
		slug := strings.TrimPrefix(c.scope, "agent:")
		if ws, ok := c.findWorkspace(slug); ok {
			title := ws.Config.EffectiveDisplayName()
			s.Banners = append(s.Banners, coreui.Banner{
				Tone:  coreui.ToneNeutral,
				Title: title + " · Synced backup (read-only)",
				Body:  "Viewing backed-up agent memory notes read-only.",
				Actions: []coreui.Action{{
					ID:    "open-agent-workspace",
					Label: "Open workspace →",
					Kind:  coreui.ActionNavigate,
					Route: "/agents/" + url.PathEscape(slug),
				}},
			})
			var aRows []coreui.ListRow
			for _, f := range ws.Memory {
				if !matchesQuery(c.query, f.Name, f.RelPath) {
					continue
				}
				aRows = append(aRows, coreui.ListRow{
					ID:      "agent-mem-" + f.RelPath,
					Title:   f.RelPath,
					Meta:    formatHumanBytes(uint64(max(len(f.Body.Raw()), 0))), // #nosec G115 -- non-negative len
					Stripe:  "memory",
					Badges:  []coreui.Badge{{Label: "Synced backup (read-only)", Tone: coreui.ToneNeutral}},
					Details: &coreui.RowDetails{Markdown: coreui.ParseMarkdown(string(f.Body.Raw()))},
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:        "agent-memory-notes",
				Title:     title + " memory",
				Count:     len(aRows),
				Stripe:    "memory",
				Rows:      aRows,
				EmptyText: fmt.Sprintf("No memory notes backed up for %s yet.", title),
			})
			return s
		}
	}

	if c.scope == "" || c.scope == "global" {
		s.MachinePicker = c.memoryHostPicker("/memory")
	}
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-memory", Label: "New note", Kind: coreui.ActionNavigate, Route: "/memory/new", Tone: coreui.ActionTonePrimary},
		}
	}
	memProps := c.waitingMemoryProposals()
	s.Tabs = []coreui.Tab{
		{ID: "notes", Label: "Notes", Route: "/memory", Active: true},
		{ID: "proposals", Label: "Proposals", Route: "/memory/proposals", Count: len(memProps)},
	}

	kindFilter := strings.ToLower(c.param("kind"))
	buildKindRoute := func(k string) string {
		q := url.Values{}
		if c.scope != "" && c.scope != "global" {
			q.Set("scope", c.scope)
		}
		if c.host != "" && c.host != "all" {
			q.Set("host", c.host)
		}
		if c.query != "" {
			q.Set("q", c.query)
		}
		if k != "" && k != "all" {
			q.Set("kind", k)
		}
		if enc := q.Encode(); enc != "" {
			return "/memory?" + enc
		}
		return "/memory"
	}
	s.FilterChips = []coreui.Tab{
		{ID: "all", Label: "All", Route: buildKindRoute("all"), Active: kindFilter == "" || kindFilter == "all"},
		{ID: "user", Label: "User", Route: buildKindRoute("user"), Active: kindFilter == "user"},
		{ID: "feedback", Label: "Feedback", Route: buildKindRoute("feedback"), Active: kindFilter == "feedback"},
		{ID: "project", Label: "Project", Route: buildKindRoute("project"), Active: kindFilter == "project"},
		{ID: "reference", Label: "Reference", Route: buildKindRoute("reference"), Active: kindFilter == "reference"},
	}

	// Dreaming summary bar linking to /settings (matching memory.html).
	if c.live && c.state != nil && c.state.Sources.Knowledge != "" && (c.scope == "" || c.scope == "global") {
		cfg := hubapi.ReadDreamConfig(c.state.Sources.Knowledge)
		statusLabel := "Off"
		statusTone := coreui.ToneNeutral
		btnLabel := "Configure in Settings →"
		sub := "Reviews recent sessions in the background to tidy memory, instructions, and skills."
		if cfg.Enabled {
			statusLabel = "On"
			statusTone = coreui.ToneLive
			btnLabel = "Manage in Settings →"
			sub = dreamScopesSummary(cfg)
			if c.state.Writer != nil && c.state.Writer.DreamRuns != nil {
				if last := c.state.Writer.DreamRuns.LastRun(); last != nil {
					sub += formatDreamLastRun(*last)
				}
			}
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:    "dreaming",
			Title: "Dreaming",
			Rows: []coreui.ListRow{{
				ID:         "dreaming-summary",
				Title:      "Dreaming",
				Subtitle:   sub,
				StatusTone: statusTone,
				Badges:     []coreui.Badge{{Label: statusLabel, Tone: statusTone}},
				Route:      "/settings",
				Actions: []coreui.Action{{
					ID:    "open-dreaming-settings",
					Label: btnLabel,
					Kind:  coreui.ActionNavigate,
					Route: "/settings",
				}},
			}},
		})
	}

	// From your machines (inline waiting memory proposals, matching from_machines.html).
	if len(memProps) > 0 {
		propRows := make([]coreui.ListRow, 0, len(memProps))
		for _, p := range memProps {
			summary := p.Proposal.Name
			if p.Summary != nil && *p.Summary != "" {
				summary = *p.Summary
			} else if summary == "" {
				summary = p.ID
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "proposal_approve",
						Label:              "Approve",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/memory"},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "proposal_reject",
						Label:              "Decline",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/memory"},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					},
				)
			}
			propRows = append(propRows, coreui.ListRow{
				ID:         "from-machine-" + p.ID,
				Title:      summary,
				Subtitle:   p.Machine,
				Meta:       formatRelTime(p.ReceivedAt, c.nowUnix),
				Stripe:     "memory",
				StatusTone: coreui.ToneWarn,
				Badges:     []coreui.Badge{{Label: p.Machine, Tone: coreui.ToneNeutral}},
				Actions:    acts,
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "memory-from-machines",
			Title:       "From your machines",
			Count:       len(propRows),
			Stripe:      "memory",
			Rows:        propRows,
			Collapsible: true,
		})
	}

	hostFilter := strings.ToLower(c.host)
	scopeFilter := strings.ToLower(c.scope)
	isFiltered := c.query != "" || (hostFilter != "" && hostFilter != "all") || (kindFilter != "" && kindFilter != "all") || (scopeFilter != "" && scopeFilter != "global")

	var rows []coreui.ListRow
	for _, p := range c.cat.Memory {
		if scopeFilter != "" && scopeFilter != "global" {
			if p.Scope.IsGlobal() || !strings.EqualFold(p.Scope.Project.String(), scopeFilter) {
				continue
			}
		}
		if hostFilter != "" && hostFilter != "all" {
			if hostFilter == "shared" {
				if p.Host != "" && !strings.EqualFold(p.Host, "all") && !strings.EqualFold(p.Host, "shared") {
					continue
				}
			} else if !strings.EqualFold(p.Host, hostFilter) {
				continue
			}
		}
		if kindFilter != "" && kindFilter != "all" {
			lbl := ""
			if p.Kind != nil {
				lbl = strings.ToLower(p.Kind.Label())
			}
			if lbl != kindFilter {
				continue
			}
		}
		if !matchesQuery(c.query, p.Name, p.Description, p.Host, p.File, p.Kind.Label()) {
			continue
		}
		var badges []coreui.Badge
		if p.Kind != nil && p.Kind.Label() != "" && p.Kind.Label() != "untyped" {
			badges = append(badges, coreui.Badge{Label: p.Kind.Label(), Tone: coreui.ToneNeutral})
		}
		if p.Host != "" && p.Host != "all" {
			badges = append(badges, coreui.Badge{Label: p.Host, Tone: coreui.ToneNeutral})
		}
		claudeLocal := p.KeptBy != nil && *p.KeptBy == kernel.HarnessClaudeCode
		ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: p.Scope, ClaudeLocal: claudeLocal, File: p.File}
		if len(p.Flags) > 0 && !c.isFlagDismissed(ackTarget) {
			badges = append(badges, coreui.Badge{Label: riskSummary(p.Flags), Tone: coreui.ToneWarn})
		}
		rows = append(rows, coreui.ListRow{
			ID:       p.Name,
			Title:    p.Name,
			Subtitle: p.Description,
			Stripe:   "memory",
			Badges:   badges,
			Route:    memoryNoteRoute(p),
		})
	}
	memCount := 0
	if isFiltered || len(c.outside.ProjectNotes)+len(c.outside.StrayNotes) > 0 {
		memCount = len(rows)
	}
	pageLimit := 0
	if !isFiltered {
		pageLimit = 15
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "memory-list",
		Title:       "In Mixtape",
		Count:       memCount,
		Stripe:      "memory",
		Rows:        rows,
		EmptyText:   "No memory notes match.",
		PageLimit:   pageLimit,
		Collapsible: true,
	})

	// Outside Mixtape: local project notes + stray notes + remote paired-machine notes.
	var outRows []coreui.ListRow
	keepItems := c.cat.Placements.Keep.Items
	for _, pn := range c.outside.ProjectNotes {
		for _, f := range pn.Files {
			if !matchesQuery(c.query, f, pn.Project) {
				continue
			}
			keepKey := "note:" + pn.Project + ":" + f
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "import_item",
						Label:              "Import",
						Kind:               coreui.ActionMutate,
						Target:             "note:" + f,
						Payload:            map[string]string{"kind": "note", "name": f, "project": pn.Project},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "import_keep",
						Label:              "Leave it outside",
						Kind:               coreui.ActionMutate,
						Target:             keepKey,
						Payload:            map[string]string{"key": keepKey, "back": "/memory"},
						RequiresEditUnlock: true,
					},
				)
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       "outside-note-" + pn.Project + "-" + f,
				Title:    f,
				Subtitle: pn.Project,
				Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
				Actions:  acts,
			})
		}
	}
	for _, sn := range c.outside.StrayNotes {
		for _, f := range sn.Files {
			if !matchesQuery(c.query, f, sn.Dir) {
				continue
			}
			keepKey := "stray-note:" + sn.Dir + ":" + f
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "import_item",
						Label:              "Import",
						Kind:               coreui.ActionMutate,
						Target:             "note:" + f,
						Payload:            map[string]string{"kind": "note", "name": f, "path": sn.Dir},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "import_keep",
						Label:              "Leave it outside",
						Kind:               coreui.ActionMutate,
						Target:             keepKey,
						Payload:            map[string]string{"key": keepKey, "back": "/memory"},
						RequiresEditUnlock: true,
					},
				)
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       "stray-note-" + sn.Dir + "-" + f,
				Title:    f,
				Subtitle: sn.Dir,
				Badges:   []coreui.Badge{{Label: "Stray", Tone: coreui.ToneNeutral}},
				Actions:  acts,
			})
		}
	}
	for _, cl := range c.pairedClients() {
		if cl.Report == nil || strings.EqualFold(cl.Machine, c.hubName) {
			continue
		}
		for _, rn := range cl.Report.MemoryOutside {
			if !matchesQuery(c.query, rn.File, rn.Shown, cl.Machine) {
				continue
			}
			keepKey := rn.Key
			if keepKey == "" {
				keepKey = fmt.Sprintf("note:%s:%s", strings.ToLower(cl.Machine), rn.Shown)
			}
			if slices.Contains(keepItems, keepKey) {
				continue
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts, coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             keepKey,
					Payload:            map[string]string{"key": keepKey, "back": "/memory"},
					RequiresEditUnlock: true,
				})
			}
			outRows = append(outRows, coreui.ListRow{
				ID:       fmt.Sprintf("remote-note-%s-%s", cl.Machine, rn.File),
				Title:    rn.File,
				Subtitle: fmt.Sprintf("%s · %s", cl.Machine, rn.Shown),
				Badges:   []coreui.Badge{{Label: cl.Machine, Tone: coreui.ToneNeutral}},
				Actions:  acts,
			})
		}
	}
	if len(outRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "memory-outside",
			Title:       "Outside Mixtape",
			Count:       len(outRows),
			Rows:        outRows,
			Collapsible: true,
		})
	}
	return s
}

func (c *buildContext) buildMemoryProposals(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Proposals", "memory")
	s.BackRoute = "/memory"
	waiting := c.waitingMemoryProposals()
	s.Tabs = []coreui.Tab{
		{ID: "notes", Label: "Notes", Route: "/memory", Count: len(c.cat.Memory)},
		{ID: "proposals", Label: "Proposals", Route: "/memory/proposals", Count: len(waiting), Active: true},
	}
	var rows []coreui.ListRow
	for _, p := range waiting {
		summary := p.ID
		if p.Summary != nil && *p.Summary != "" {
			summary = *p.Summary
		} else if p.Proposal.Name != "" {
			summary = p.Proposal.Name
		} else if p.Note != "" {
			summary = p.Note
		}
		rows = append(rows, coreui.ListRow{
			ID:         p.ID,
			Title:      summary,
			Subtitle:   p.Machine,
			Stripe:     "memory",
			StatusTone: coreui.ToneWarn,
			Actions: []coreui.Action{
				{
					ID:                 "proposal_approve",
					Label:              "Approve",
					Kind:               coreui.ActionMutate,
					Target:             p.ID,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				{
					ID:                 "proposal_reject",
					Label:              "Reject",
					Kind:               coreui.ActionMutate,
					Target:             p.ID,
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
				},
			},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "memory-proposals",
		Title:     "Waiting proposals",
		Count:     len(rows),
		Stripe:    "memory",
		Rows:      rows,
		EmptyText: "No proposals waiting.",
	})
	return s
}

func (c *buildContext) buildMemoryNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New note", "memory")
	s.BackRoute = "/memory"
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "memory-new-form",
		Title:  "Create memory note",
		Stripe: "memory",
		Form: &coreui.Form{
			ID:                 "create-memory",
			Title:              "New note",
			SubmitLabel:        "Create note",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "create_memory",
				Label:              "Create note",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "my-note", Help: "Lowercase slug (letters, digits, hyphens).", Required: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Placeholder: "# Note title\n\n", Required: true},
			},
		},
	})
	return s
}

func memoryScopeParam(c *buildContext, p catalog.MemoryPage) string {
	if !p.Scope.IsGlobal() {
		return p.Scope.Project.String()
	}
	sc := strings.TrimSpace(c.scope)
	if sc != "" && sc != "global" {
		return sc
	}
	return ""
}

func (c *buildContext) buildMemoryDetail(normPath string, p catalog.MemoryPage) coreui.Screen {
	scope := memoryScopeParam(c, p)
	scopeQuery := ""
	if scope != "" {
		scopeQuery = "?scope=" + url.QueryEscape(scope)
	}
	s := c.baseScreen(normPath, "detail", p.Name, "memory")
	s.IsDetailTitle = true
	s.BackRoute = "/memory" + scopeQuery
	dupPayload := map[string]string{"name": p.Name}
	delPayload := map[string]string{"name": p.Name}
	if scope != "" {
		dupPayload["scope"] = scope
		delPayload["scope"] = scope
	}
	if c.live && p.KeptBy == nil {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-memory", Label: "Edit", Kind: coreui.ActionNavigate, Route: "/memory/" + url.PathEscape(p.Name) + "/edit" + scopeQuery, Tone: coreui.ActionTonePrimary},
			{
				ID:                 "duplicate_memory",
				Label:              "Duplicate",
				Kind:               coreui.ActionMutate,
				Target:             p.Name,
				Payload:            dupPayload,
				RequiresEditUnlock: true,
			},
			{
				ID:                 "delete_memory",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             p.Name,
				Payload:            delPayload,
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Delete memory note %q?", p.Name),
			},
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "memory-body",
		Title:       p.Name,
		Description: p.Description,
		Stripe:      "memory",
		Markdown:    coreui.ParseMarkdown(string(p.Body.Raw())),
	})

	// 2-col Aside: Risk, Facts, Links to, Linked from, Actions.
	claudeLocal := p.KeptBy != nil && *p.KeptBy == kernel.HarnessClaudeCode
	ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: p.Scope, ClaudeLocal: claudeLocal, File: p.File}
	if riskSec := c.buildRiskSection(p.Flags, ackTarget, normPath+scopeQuery); riskSec != nil {
		s.Aside = append(s.Aside, *riskSec)
	}

	kindLabel := "untyped"
	if p.Kind != nil && p.Kind.Label() != "" {
		kindLabel = p.Kind.Label()
	}
	hostLabel := p.Host
	if hostLabel == "" {
		hostLabel = "all"
	}
	factRows := []coreui.ListRow{}
	if p.KeptBy != nil {
		factRows = append(factRows, coreui.ListRow{ID: "fact-source", Title: "Source", Meta: p.KeptBy.DisplayName()})
	}
	factRows = append(factRows,
		coreui.ListRow{ID: "fact-kind", Title: "Kind", Meta: kindLabel},
		coreui.ListRow{ID: "fact-host", Title: "Host", Meta: hostLabel},
		coreui.ListRow{ID: "fact-file", Title: "File", Meta: p.File},
	)
	factActs := []coreui.Action{
		{ID: "copy-raw-markdown", Label: "Copy raw markdown", Kind: coreui.ActionLocalCmd, Payload: map[string]string{"copy": string(p.Body.Raw())}},
	}
	var dupForm *coreui.Form
	if c.live && p.KeptBy == nil {
		dupForm = &coreui.Form{
			ID:                 "duplicate-memory",
			Title:              "Duplicate note",
			SubmitLabel:        "Duplicate",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "duplicate_memory",
				Label:              "Duplicate",
				Kind:               coreui.ActionMutate,
				Target:             p.Name,
				Payload:            dupPayload,
				Tone:               coreui.ActionToneDefault,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "new_name", Label: "New note name", Kind: coreui.FieldText, Value: p.Name + "-copy", Placeholder: p.Name + "-copy", Required: true},
			},
		}
		factActs = append(factActs, coreui.Action{
			ID:                 "delete_memory",
			Label:              "Delete note",
			Kind:               coreui.ActionMutate,
			Target:             p.Name,
			Payload:            delPayload,
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Delete %s? Git keeps history.", p.Name),
		})
	}
	s.Aside = append(s.Aside, coreui.Section{
		ID:      "memory-facts",
		Title:   "Facts",
		Rows:    factRows,
		Actions: factActs,
		Form:    dupForm,
	})

	// Wiki-links: Links to / Linked from.
	byName := make(map[string]catalog.MemoryPage, len(c.cat.Memory))
	for _, mp := range c.cat.Memory {
		byName[mp.Name] = mp
	}
	outLinks := extractWikiLinks(string(p.Body.Raw()))
	if len(outLinks) > 0 {
		lRows := make([]coreui.ListRow, 0, len(outLinks))
		for _, target := range outLinks {
			if targetPage, exists := byName[target]; exists {
				lRows = append(lRows, coreui.ListRow{
					ID:    "link-to-" + target,
					Title: target,
					Route: memoryNoteRoute(targetPage),
				})
			} else {
				lRows = append(lRows, coreui.ListRow{
					ID:       "link-to-" + target,
					Title:    target,
					Subtitle: "no page yet",
					Muted:    true,
				})
			}
		}
		s.Aside = append(s.Aside, coreui.Section{
			ID:    "memory-links-to",
			Title: "Links to",
			Count: len(lRows),
			Rows:  lRows,
		})
	}
	var backlinkRows []coreui.ListRow
	for _, other := range c.cat.Memory {
		if other.Name == p.Name && other.File == p.File {
			continue
		}
		if slices.Contains(extractWikiLinks(string(other.Body.Raw())), p.Name) {
			backlinkRows = append(backlinkRows, coreui.ListRow{
				ID:    "linked-from-" + other.Name,
				Title: other.Name,
				Route: memoryNoteRoute(other),
			})
		}
	}
	if len(backlinkRows) > 0 {
		s.Aside = append(s.Aside, coreui.Section{
			ID:    "memory-linked-from",
			Title: "Linked from",
			Count: len(backlinkRows),
			Rows:  backlinkRows,
		})
	}
	return s
}

func (c *buildContext) buildMemoryEdit(normPath string, p catalog.MemoryPage) coreui.Screen {
	scope := memoryScopeParam(c, p)
	scopeQuery := ""
	if scope != "" {
		scopeQuery = "?scope=" + url.QueryEscape(scope)
	}
	s := c.baseScreen(normPath, "form", "Edit "+p.Name, "memory")
	s.IsDetailTitle = true
	s.BackRoute = "/memory/" + url.PathEscape(p.Name) + scopeQuery
	var savePayload map[string]string
	delPayload := map[string]string{"name": p.Name}
	if scope != "" {
		savePayload = map[string]string{"scope": scope}
		delPayload["scope"] = scope
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "memory-edit-form",
		Title:  p.Name,
		Stripe: "memory",
		Form: &coreui.Form{
			ID:                 "save-memory",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_memory",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             p.Name,
				Payload:            savePayload,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: p.Name, ReadOnly: true},
				{Name: "body", Label: "Content", Kind: coreui.FieldCode, Value: string(p.Body.Raw()), Required: true},
			},
			SecondaryActions: []coreui.Action{
				{
					ID:                 "delete_memory",
					Label:              "Delete",
					Kind:               coreui.ActionMutate,
					Target:             p.Name,
					Payload:            delPayload,
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Delete memory note %q?", p.Name),
				},
			},
		},
	})
	return s
}

// ---------------------------------------------------------------- Hooks

func (c *buildContext) buildHooksRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildHooksList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildHookNewForm(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, name := segs[1], segs[2]
		hk, found := c.findHook(scopeKey, name)
		if !found {
			return coreui.Screen{}, fmt.Errorf("%w: hook %s/%s", ErrNotFound, scopeKey, name)
		}
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildHookEdit(normPath, hk), nil
		}
		if len(segs) == 3 {
			return c.buildHookDetail(normPath, hk), nil
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func (c *buildContext) findHook(scopeKey, name string) (catalog.HookDef, bool) {
	for _, h := range c.cat.Hooks {
		if scopeKeyOf(h.Scope) == scopeKey && string(h.Name) == name {
			return h, true
		}
	}
	return catalog.HookDef{}, false
}

func simpleLineDiffHunk(header, before, after string) coreui.DiffHunk {
	oldLines := strings.Split(strings.TrimRight(before, "\n"), "\n")
	newLines := strings.Split(strings.TrimRight(after, "\n"), "\n")
	if before == "" {
		oldLines = nil
	}
	if after == "" {
		newLines = nil
	}
	var lines []coreui.DiffLine
	i, j := 0, 0
	for i < len(oldLines) && j < len(newLines) {
		if oldLines[i] == newLines[j] {
			lines = append(lines, coreui.DiffLine{Kind: coreui.DiffLineContext, Text: oldLines[i]})
			i++
			j++
			continue
		}
		lines = append(lines, coreui.DiffLine{Kind: coreui.DiffLineDel, Text: oldLines[i]})
		lines = append(lines, coreui.DiffLine{Kind: coreui.DiffLineAdd, Text: newLines[j]})
		i++
		j++
	}
	for ; i < len(oldLines); i++ {
		lines = append(lines, coreui.DiffLine{Kind: coreui.DiffLineDel, Text: oldLines[i]})
	}
	for ; j < len(newLines); j++ {
		lines = append(lines, coreui.DiffLine{Kind: coreui.DiffLineAdd, Text: newLines[j]})
	}
	return coreui.DiffHunk{Header: header, Lines: lines}
}

func (c *buildContext) buildHooksList(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "Hooks", "hooks")
	s.CountLabel = countLabel(len(c.cat.Hooks), "hook", "hooks")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-hook", Label: "New hook", Kind: coreui.ActionNavigate, Route: "/hooks/new", Tone: coreui.ActionTonePrimary},
		}
	}

	// 1. Pending hook proposals (matching _hook_proposal_row.html).
	if hookProps := c.waitingProposalsOfKind(catalog.ProposalHook); len(hookProps) > 0 {
		propRows := make([]coreui.ListRow, 0, len(hookProps))
		for _, p := range hookProps {
			isEdit := p.EditTarget != nil || (p.HookBase != nil && *p.HookBase != "")
			title := p.Proposal.Name
			if title == "" {
				title = p.ID
			}
			var liveRoot *safefs.Root
			if c.live && c.state != nil && c.state.Sources.Knowledge != "" {
				if slug, slugErr := kernel.NewSlug(title); slugErr == nil {
					hooksRoot := filepath.Join(c.state.Sources.Knowledge, store.HooksDir)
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
			desc := p.Note
			if p.Summary != nil && *p.Summary != "" {
				desc = *p.Summary
			}
			var badges []coreui.Badge
			if isEdit {
				badges = append(badges, coreui.Badge{Label: "Edit", Tone: coreui.ToneWarn})
			} else {
				badges = append(badges, coreui.Badge{Label: "New", Tone: coreui.ToneLive})
			}
			if p.Machine != "" {
				badges = append(badges, coreui.Badge{Label: p.Machine, Tone: coreui.ToneNeutral})
			}
			facts := []coreui.Fact{
				{Key: "From", Value: p.Machine},
				{Key: "Goes to", Value: "hooks/" + title, Mono: true},
			}
			if isEdit {
				facts = append(facts, coreui.Fact{Key: "Change", Value: "Edit existing hook"})
			} else {
				facts = append(facts, coreui.Fact{Key: "Change", Value: "New hook"})
			}
			var detailSections []coreui.Section
			if files, dErr := p.DecodeFiles(); dErr == nil {
				var diffs []coreui.DiffHunk
				var codeBlocks []string
				for _, f := range files {
					codeBlocks = append(codeBlocks, fmt.Sprintf("**`%s`**\n\n```\n%s\n```", f.Path, string(f.Data)))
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
				if len(diffs) > 0 {
					detailSections = append(detailSections, coreui.Section{
						ID:    "hook-prop-diff-" + p.ID,
						Title: "Changes against live hook",
						Diff:  diffs,
					})
				}
				if len(codeBlocks) > 0 {
					detailSections = append(detailSections, coreui.Section{
						ID:       "hook-prop-code-" + p.ID,
						Title:    "Proposed files",
						Markdown: coreui.ParseMarkdown(strings.Join(codeBlocks, "\n\n")),
					})
				}
			}
			if liveRoot != nil {
				if closeErr := liveRoot.Close(); closeErr != nil {
					_ = closeErr
				}
			}
			var acts []coreui.Action
			if c.live {
				acts = append(acts,
					coreui.Action{
						ID:                 "proposal_approve",
						Label:              "Approve & Enable",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "mode": "enable", "back": "/hooks"},
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "proposal_approve",
						Label:              "Approve Paused",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "mode": "paused", "back": "/hooks"},
						RequiresEditUnlock: true,
					},
					coreui.Action{
						ID:                 "proposal_reject",
						Label:              "Reject",
						Kind:               coreui.ActionMutate,
						Target:             p.ID,
						Payload:            map[string]string{"id": p.ID, "back": "/hooks"},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
					},
				)
			}
			propRows = append(propRows, coreui.ListRow{
				ID:         "hook-proposal-" + p.ID,
				Title:      title,
				Subtitle:   desc,
				Meta:       p.Machine,
				Stripe:     "hooks",
				StatusTone: coreui.ToneWarn,
				Badges:     badges,
				Actions:    acts,
				Details: &coreui.RowDetails{
					Facts:    facts,
					Sections: detailSections,
					Actions:  acts,
				},
			})
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "hook-proposals",
			Title:       "Pending hook proposals",
			Count:       len(propRows),
			Stripe:      "hooks",
			InfoPopover: "Proposed hooks stay inactive until you approve them with your passkey. Approve Paused adds the hook disabled until you turn it on.",
			Rows:        propRows,
			Collapsible: true,
		})
	}

	// 2. In Mixtape hooks.
	var rows []coreui.ListRow
	for _, hk := range c.cat.Hooks {
		scKey := scopeKeyOf(hk.Scope)
		if !matchesQuery(c.query, string(hk.Name), hk.Manifest.Description, hk.Manifest.Event.ID()) {
			continue
		}
		var badges []coreui.Badge
		if hk.Manifest.EffectiveMode() == catalog.HookModeCustom {
			badges = append(badges, coreui.Badge{Label: "Custom", Tone: coreui.ToneNeutral})
		}
		if !hk.Manifest.Enabled {
			badges = append(badges, coreui.Badge{Label: "Paused", Tone: coreui.ToneNeutral})
		}
		statusTone := coreui.ToneNeutral
		ackTarget := hubapi.AckTarget{Kind: hubapi.AckKindHook, Scope: hk.Scope, Name: hk.Name}
		if len(hk.Flags) > 0 && !c.isFlagDismissed(ackTarget) {
			badges = append(badges, coreui.Badge{Label: riskSummary(hk.Flags), Tone: coreui.ToneWarn})
			statusTone = coreui.ToneWarn
		} else if !hk.ScriptPresent {
			badges = append(badges, coreui.Badge{Label: "Script missing", Tone: coreui.ToneWarn})
			statusTone = coreui.ToneWarn
		}
		nextVal := "true"
		if hk.Manifest.Enabled {
			nextVal = "false"
		}
		route := fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
		var toggle *coreui.RowToggle
		if c.live {
			toggle = &coreui.RowToggle{
				Checked: hk.Manifest.Enabled,
				Action: coreui.Action{
					ID:                 "toggle_hook",
					Label:              "Enable hook " + hk.Name.String(),
					Kind:               coreui.ActionMutate,
					Target:             scKey + "/" + string(hk.Name),
					Payload:            map[string]string{"scope": scKey, "name": string(hk.Name), "enabled": nextVal},
					RequiresEditUnlock: true,
				},
			}
		}
		runStr := hk.Manifest.Run
		if runStr == "" {
			runStr = store.HookScriptName
		}
		if hk.Manifest.Timeout != nil && *hk.Manifest.Timeout > 0 {
			runStr = fmt.Sprintf("%s · %ds", runStr, *hk.Manifest.Timeout)
		}
		harnessesStr := "Every agent"
		if len(hk.Manifest.Harnesses) > 0 {
			names := make([]string, 0, len(hk.Manifest.Harnesses))
			for _, h := range hk.Manifest.Harnesses {
				names = append(names, h.DisplayName())
			}
			harnessesStr = strings.Join(names, ", ")
		}
		facts := []coreui.Fact{
			{Key: "When", Value: hk.Manifest.Event.Label()},
			{Key: "Scope", Value: scKey},
			{Key: "Runs", Value: runStr, Mono: true},
			{Key: "Agents", Value: harnessesStr},
			{Key: "File", Value: hk.Path, Mono: true},
		}
		if hk.Manifest.Matcher != nil && *hk.Manifest.Matcher != "" {
			facts = append(facts, coreui.Fact{Key: "Tools", Value: *hk.Manifest.Matcher, Mono: true})
		}
		if len(hk.Manifest.Machines) > 0 {
			facts = append(facts, coreui.Fact{Key: "Machines", Value: strings.Join(hk.Manifest.Machines, ", ")})
		}
		var scriptMD []coreui.MarkdownBlock
		if hk.ScriptPreview != nil && *hk.ScriptPreview != "" {
			scriptMD = coreui.ParseMarkdown("```sh\n" + *hk.ScriptPreview + "\n```")
		}
		var detailActs []coreui.Action
		if c.live {
			if len(hk.Flags) > 0 {
				mode := "dismiss"
				lbl := "Dismiss flag"
				if c.isFlagDismissed(ackTarget) {
					mode = "restore"
					lbl = "Restore flag"
				}
				detailActs = append(detailActs, coreui.Action{
					ID:                 "risk_ack",
					Label:              lbl,
					Kind:               coreui.ActionMutate,
					Target:             ackTarget.Key(),
					Payload:            map[string]string{"key": ackTarget.Key(), "mode": mode, "back": "/hooks"},
					RequiresEditUnlock: true,
				})
			}
			if hk.Scope.IsGlobal() {
				detailActs = append(detailActs,
					coreui.Action{ID: "edit-hook", Label: "Edit hook", Kind: coreui.ActionNavigate, Route: route + "/edit"},
					coreui.Action{
						ID:                 "delete_hook",
						Label:              "Delete hook",
						Kind:               coreui.ActionMutate,
						Target:             scKey + "/" + string(hk.Name),
						Payload:            map[string]string{"scope": scKey, "name": string(hk.Name)},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
						ConfirmText:        fmt.Sprintf("Delete %s? Git keeps the history, and Mixtape removes it from your machines.", hk.Name),
					},
				)
			}
		}
		rows = append(rows, coreui.ListRow{
			ID:         scKey + "/" + string(hk.Name),
			Title:      string(hk.Name),
			Subtitle:   hk.Manifest.Description,
			Stripe:     "hooks",
			StatusTone: statusTone,
			Badges:     badges,
			Route:      route,
			Toggle:     toggle,
			Details: &coreui.RowDetails{
				Summary:  hk.Manifest.Description,
				Facts:    facts,
				Markdown: scriptMD,
				Actions:  detailActs,
			},
			Muted: !hk.Manifest.Enabled,
		})
	}
	hooksCount := 0
	if c.query != "" || len(c.outside.Hooks) > 0 {
		hooksCount = len(rows)
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "hooks-list",
		Title:       "In Mixtape",
		Count:       hooksCount,
		Description: "Global hooks run for every project. A project's own live in its repo.",
		Stripe:      "hooks",
		Rows:        rows,
		EmptyText:   "No hooks in Mixtape yet.",
		Collapsible: true,
	})
	if len(rows) == 0 && c.query == "" {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "hooks-format-help",
			Title:       "Advanced: file format (hook.toml)",
			Description: "Add a hook folder directly in your repository",
			Stripe:      "hooks",
			Collapsible: true,
			Collapsed:   true,
			Markdown:    coreui.ParseMarkdown("```toml\n# Standard (single event) — hooks/no-worktrees/hook.toml\ndescription = \"Keep git worktrees out of project folders\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.py\"\ntimeout = 10\nharnesses = [\"claude-code\"]\n\n# Custom (code) — hooks/session-guard/hook.toml\ndescription = \"Handle dynamic logic in code via MIXTAPE_HOOK_EVENT\"\nmode = \"custom\"\nevents = [\"session-start\", \"user-prompt\", \"stop\"]\nrun = \"run.sh\"\n```"),
		})
	}

	// 3. Outside Mixtape (local + paired-machine remote hooks).
	var outRows []coreui.ListRow
	keepItems := c.cat.Placements.Keep.Items
	for _, hk := range c.outside.Hooks {
		if !matchesQuery(c.query, hk.Event, hk.Command, hk.Config, hk.Kind.DisplayName()) {
			continue
		}
		if slices.Contains(keepItems, hk.Key) {
			continue
		}
		var acts []coreui.Action
		if c.live {
			acts = append(acts,
				coreui.Action{
					ID:                 "import_item",
					Label:              "Import",
					Kind:               coreui.ActionMutate,
					Target:             "hook:" + hk.Event,
					Payload:            map[string]string{"kind": "hook", "event": hk.Event, "command": hk.Command, "key": hk.Key},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				coreui.Action{
					ID:                 "import_keep",
					Label:              "Leave it outside",
					Kind:               coreui.ActionMutate,
					Target:             hk.Key,
					Payload:            map[string]string{"key": hk.Key, "back": "/hooks"},
					RequiresEditUnlock: true,
				},
			)
		}
		outRows = append(outRows, coreui.ListRow{
			ID:       "outside-hook-" + hk.Event + "-" + hk.Command,
			Title:    hk.Command,
			Subtitle: hk.Kind.DisplayName() + " · " + hk.Event,
			Meta:     hk.Event,
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions:  acts,
			Details: &coreui.RowDetails{
				Facts: []coreui.Fact{
					{Key: "Agent", Value: hk.Kind.DisplayName()},
					{Key: "Config", Value: hk.Config, Mono: true},
				},
				Markdown: coreui.ParseMarkdown("```sh\n" + hk.Command + "\n```"),
				Actions:  acts,
			},
		})
	}
	for _, cl := range c.pairedClients() {
		if cl.Report == nil || strings.EqualFold(cl.Machine, c.hubName) {
			continue
		}
		for _, hv := range cl.Report.Harnesses {
			for _, rh := range hv.HooksOutside {
				if !matchesQuery(c.query, rh.Command, rh.Event, cl.Machine, hv.Kind.DisplayName()) {
					continue
				}
				keepKey := fmt.Sprintf("hook:%s:%s:%s:%s", strings.ToLower(cl.Machine), hv.Kind.ID(), rh.Event, rh.Command)
				if slices.Contains(keepItems, keepKey) {
					continue
				}
				var acts []coreui.Action
				if c.live {
					acts = append(acts, coreui.Action{
						ID:                 "import_keep",
						Label:              "Leave it outside",
						Kind:               coreui.ActionMutate,
						Target:             keepKey,
						Payload:            map[string]string{"key": keepKey, "back": "/hooks"},
						RequiresEditUnlock: true,
					})
				}
				outRows = append(outRows, coreui.ListRow{
					ID:       fmt.Sprintf("remote-hook-%s-%s-%s", cl.Machine, hv.Kind.ID(), rh.Event),
					Title:    rh.Command,
					Subtitle: fmt.Sprintf("%s · %s · %s", cl.Machine, hv.Kind.DisplayName(), rh.Event),
					Meta:     rh.Event,
					Badges:   []coreui.Badge{{Label: cl.Machine, Tone: coreui.ToneNeutral}},
					Actions:  acts,
					Details: &coreui.RowDetails{
						Facts: []coreui.Fact{
							{Key: "Machine", Value: cl.Machine},
							{Key: "Agent", Value: hv.Kind.DisplayName()},
							{Key: "Config", Value: rh.Config, Mono: true},
						},
						Markdown: coreui.ParseMarkdown("```sh\n" + rh.Command + "\n```"),
						Actions:  acts,
					},
				})
			}
		}
	}
	if len(outRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "hooks-outside",
			Title:       "Outside Mixtape",
			Count:       len(outRows),
			Rows:        outRows,
			Collapsible: true,
		})
	}
	return s
}

func hookHarnessFieldOptions() []coreui.FieldOption {
	harnesses := store.HookHarnesses()
	opts := make([]coreui.FieldOption, 0, len(harnesses))
	for _, h := range harnesses {
		opts = append(opts, coreui.FieldOption{Value: h.ID(), Label: h.DisplayName()})
	}
	return opts
}

func (c *buildContext) buildHookNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "New hook", "hooks")
	s.BackRoute = "/hooks"
	allEvents := catalog.AllHookEvents()
	evOpts := make([]coreui.FieldOption, 0, len(allEvents))
	for _, ev := range allEvents {
		evOpts = append(evOpts, coreui.FieldOption{Value: ev.ID(), Label: ev.Label()})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "hook-new-form",
		Title:  "Create hook",
		Stripe: "hooks",
		Form: &coreui.Form{
			ID:                 "save-hook",
			SubmitLabel:        "Create hook",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_hook",
				Label:              "Create hook",
				Kind:               coreui.ActionMutate,
				Target:             "global",
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Placeholder: "my-hook", Required: true},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Placeholder: "What this hook does"},
				{
					Name:  "hook_mode",
					Label: "Hook mode",
					Kind:  coreui.FieldSegmented,
					Value: catalog.HookModeStandard.ID(),
					Options: []coreui.FieldOption{
						{Value: catalog.HookModeStandard.ID(), Label: "Standard"},
						{Value: catalog.HookModeCustom.ID(), Label: "Custom (code)"},
					},
				},
				{Name: "event", Label: "Event", Kind: coreui.FieldSelect, Value: catalog.HookPreToolUse.ID(), Options: evOpts},
				{Name: "events", Label: "Custom events", Kind: coreui.FieldCheckboxes, Options: evOpts, Help: "Used when Hook mode is Custom."},
				{Name: "matcher", Label: "Tool matcher", Kind: coreui.FieldText, Placeholder: "Bash|Edit"},
				{Name: "timeout", Label: "Timeout (seconds)", Kind: coreui.FieldText, Placeholder: "30"},
				{Name: "harnesses", Label: "Agents", Kind: coreui.FieldCheckboxes, Options: hookHarnessFieldOptions(), Help: "Leave unchecked for every agent."},
				{Name: "run", Label: "Script filename", Kind: coreui.FieldText, Value: store.HookScriptName, Placeholder: store.HookScriptName},
				{Name: "script", Label: "Script (run.sh)", Kind: coreui.FieldCode, Value: "#!/bin/sh\n", Required: true},
				{Name: "enabled", Label: "Enabled", Kind: coreui.FieldToggle, Value: "true"},
			},
		},
	})
	return s
}

func (c *buildContext) buildHookDetail(normPath string, hk catalog.HookDef) coreui.Screen {
	scKey := scopeKeyOf(hk.Scope)
	s := c.baseScreen(normPath, "detail", string(hk.Name), "hooks")
	s.IsDetailTitle = true
	s.BackRoute = "/hooks"
	editRoute := fmt.Sprintf("/hooks/%s/%s/edit", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-hook", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
		}
		if hk.Scope.IsGlobal() {
			s.HeaderActions = append(s.HeaderActions, coreui.Action{
				ID:                 "delete_hook",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + string(hk.Name),
				Payload:            map[string]string{"scope": scKey, "name": string(hk.Name)},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Delete hook %q?", hk.Name),
			})
		}
	}
	preview := ""
	if hk.ScriptPreview != nil {
		preview = *hk.ScriptPreview
	} else if hk.ScriptLine != nil {
		preview = *hk.ScriptLine
	}
	md := fmt.Sprintf("**Event:** `%s`\n\n**Enabled:** `%v`\n\n```sh\n%s\n```", hk.Manifest.Event.ID(), hk.Manifest.Enabled, preview)
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "hook-detail",
		Title:       string(hk.Name),
		Description: hk.Manifest.Description,
		Stripe:      "hooks",
		Markdown:    coreui.ParseMarkdown(md),
	})
	return s
}

func (c *buildContext) buildHookEdit(normPath string, hk catalog.HookDef) coreui.Screen {
	scKey := scopeKeyOf(hk.Scope)
	detailRoute := fmt.Sprintf("/hooks/%s/%s", url.PathEscape(scKey), url.PathEscape(string(hk.Name)))
	s := c.baseScreen(normPath, "form", "Edit "+string(hk.Name), "hooks")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute
	allEvents := catalog.AllHookEvents()
	evOpts := make([]coreui.FieldOption, 0, len(allEvents))
	for _, ev := range allEvents {
		evOpts = append(evOpts, coreui.FieldOption{Value: ev.ID(), Label: ev.Label()})
	}
	matcher := ""
	if hk.Manifest.Matcher != nil {
		matcher = *hk.Manifest.Matcher
	}
	timeoutVal := ""
	if hk.Manifest.Timeout != nil && *hk.Manifest.Timeout > 0 {
		timeoutVal = fmt.Sprintf("%d", *hk.Manifest.Timeout)
	}
	customEvs := make([]string, 0, len(hk.Manifest.Events))
	for _, ev := range hk.Manifest.Events {
		customEvs = append(customEvs, ev.ID())
	}
	selHarnesses := make([]string, 0, len(hk.Manifest.Harnesses))
	for _, h := range hk.Manifest.Harnesses {
		selHarnesses = append(selHarnesses, h.ID())
	}
	runFile := hk.Manifest.Run
	if runFile == "" {
		runFile = store.HookScriptName
	}
	script := ""
	if hk.ScriptPreview != nil {
		script = *hk.ScriptPreview
	}
	enabledVal := "false"
	if hk.Manifest.Enabled {
		enabledVal = "true"
	}
	var secondary []coreui.Action
	if hk.Scope.IsGlobal() {
		secondary = append(secondary, coreui.Action{
			ID:                 "delete_hook",
			Label:              "Delete",
			Kind:               coreui.ActionMutate,
			Target:             scKey + "/" + string(hk.Name),
			Payload:            map[string]string{"scope": scKey, "name": string(hk.Name)},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Delete hook %q?", hk.Name),
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "hook-edit-form",
		Title:  string(hk.Name),
		Stripe: "hooks",
		Form: &coreui.Form{
			ID:                 "save-hook",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_hook",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             scKey + "/" + string(hk.Name),
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: []coreui.Field{
				{Name: "scope", Label: "Scope", Kind: coreui.FieldText, Value: scKey, ReadOnly: true},
				{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: string(hk.Name), ReadOnly: true},
				{Name: "description", Label: "Description", Kind: coreui.FieldText, Value: hk.Manifest.Description},
				{
					Name:  "hook_mode",
					Label: "Hook mode",
					Kind:  coreui.FieldSegmented,
					Value: hk.Manifest.EffectiveMode().ID(),
					Options: []coreui.FieldOption{
						{Value: catalog.HookModeStandard.ID(), Label: "Standard"},
						{Value: catalog.HookModeCustom.ID(), Label: "Custom (code)"},
					},
				},
				{Name: "event", Label: "Event", Kind: coreui.FieldSelect, Value: hk.Manifest.Event.ID(), Options: evOpts},
				{Name: "events", Label: "Custom events", Kind: coreui.FieldCheckboxes, Values: customEvs, Options: evOpts, Help: "Used when Hook mode is Custom."},
				{Name: "matcher", Label: "Tool matcher", Kind: coreui.FieldText, Value: matcher},
				{Name: "timeout", Label: "Timeout (seconds)", Kind: coreui.FieldText, Value: timeoutVal},
				{Name: "harnesses", Label: "Agents", Kind: coreui.FieldCheckboxes, Values: selHarnesses, Options: hookHarnessFieldOptions(), Help: "Leave unchecked for every agent."},
				{Name: "run", Label: "Script filename", Kind: coreui.FieldText, Value: runFile, ReadOnly: true},
				{Name: "script", Label: "Script (" + runFile + ")", Kind: coreui.FieldCode, Value: script, Required: true},
				{Name: "enabled", Label: "Enabled", Kind: coreui.FieldToggle, Value: enabledVal},
			},
			SecondaryActions: secondary,
		},
	})
	return s
}

// ---------------------------------------------------------------- MCP

func (c *buildContext) buildMCPRoute(normPath string, segs []string) (coreui.Screen, error) {
	if len(segs) == 1 {
		return c.buildMCPList(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "new" {
		return c.buildMCPNewForm(normPath), nil
	}
	if len(segs) == 2 && segs[1] == "activity" {
		return c.buildMCPActivity(normPath), nil
	}
	if len(segs) >= 3 {
		scopeKey, name := segs[1], segs[2]
		if len(segs) == 4 && segs[3] == "edit" {
			return c.buildMCPEdit(normPath, scopeKey, name)
		}
		if len(segs) == 3 {
			return c.buildMCPDetail(normPath, scopeKey, name)
		}
	}
	return coreui.Screen{}, fmt.Errorf("%w: %s", ErrNotFound, normPath)
}

func gatewayServerSecretNames(gs catalog.GatewayServer) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	switch k := gs.Kind.(type) {
	case catalog.GatewayRemote:
		if k.Key != nil {
			add(*k.Key)
		}
		if k.OAuth != nil {
			add(k.OAuth.TokenKey)
			if k.OAuth.ClientSecretKey != nil {
				add(*k.OAuth.ClientSecretKey)
			}
		}
	case catalog.GatewayHub:
		for _, v := range k.Env {
			if sec, ok := v.(catalog.EnvSecret); ok {
				add(sec.KeyName)
			}
		}
	}
	sort.Strings(out)
	return out
}

func mcpMachinesSummary(machines map[string]struct{}) string {
	if len(machines) == 0 {
		return "All machines"
	}
	list := make([]string, 0, len(machines))
	for m := range machines {
		list = append(list, m)
	}
	sort.Strings(list)
	return strings.Join(list, ", ")
}

func mcpHarnessesSummary(hf *catalog.HarnessFilter) string {
	if hf == nil || hf.Value == nil {
		return "Every agent"
	}
	switch v := hf.Value.(type) {
	case catalog.HarnessFilterOnly:
		names := make([]string, 0, len(v.Harnesses))
		for _, h := range v.Harnesses {
			names = append(names, h.DisplayName())
		}
		return "Only " + strings.Join(names, ", ")
	case catalog.HarnessFilterExcept:
		names := make([]string, 0, len(v.Harnesses))
		for _, h := range v.Harnesses {
			names = append(names, h.DisplayName())
		}
		return "All except " + strings.Join(names, ", ")
	default:
		return "Every agent"
	}
}

func mcpHealthTone(st gateway.HealthStatus) coreui.Tone {
	switch st {
	case gateway.HealthHealthy:
		return coreui.ToneLive
	case gateway.HealthUnknown:
		return coreui.ToneNeutral
	case gateway.HealthAuthFailed, gateway.HealthMissingKey, gateway.HealthOAuthNeeded, gateway.HealthUnreachable:
		return coreui.ToneWarn
	default:
		return coreui.ToneNeutral
	}
}

func mcpHarnessFieldOptions() []coreui.FieldOption {
	var opts []coreui.FieldOption
	for _, k := range kernel.AllHarnesses() {
		if k == kernel.HarnessHerdr {
			continue
		}
		opts = append(opts, coreui.FieldOption{Value: k.ID(), Label: k.DisplayName()})
	}
	return opts
}

func (c *buildContext) mcpMachineFieldOptions(selected map[string]struct{}) []coreui.FieldOption {
	paired := map[string]string{}
	if c.live && c.state != nil && c.state.Writer != nil && c.state.Writer.Clients != nil {
		for _, cl := range c.state.Writer.Clients.List() {
			low := strings.ToLower(cl.Machine)
			if _, ok := paired[low]; !ok {
				paired[low] = cl.Machine
			}
		}
	}
	for m := range selected {
		low := strings.ToLower(m)
		if _, ok := paired[low]; !ok {
			paired[low] = m
		}
	}
	keys := make([]string, 0, len(paired))
	for k := range paired {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	opts := make([]coreui.FieldOption, 0, len(keys))
	for _, k := range keys {
		opts = append(opts, coreui.FieldOption{Value: paired[k], Label: paired[k]})
	}
	return opts
}

func (c *buildContext) buildMCPList(normPath string) coreui.Screen {
	total := len(c.cat.MCPServers) + len(c.cat.MCPGateway)
	s := c.baseScreen(normPath, "list", "MCP", "mcp")
	s.CountLabel = countLabel(total, "server", "servers")
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "new-mcp", Label: "Add a server", Kind: coreui.ActionNavigate, Route: "/mcp/new", Tone: coreui.ActionTonePrimary},
		}
		s.Tabs = []coreui.Tab{
			{ID: "servers", Label: "Servers", Route: "/mcp", Count: total, Active: true},
			{ID: "activity", Label: "Activity", Route: "/mcp/activity"},
		}
	}

	// Problems for mcp.toml surfaced as banners.
	for _, p := range c.cat.Problems {
		if strings.HasSuffix(p.Path, catalog.MCPFile) {
			s.Banners = append(s.Banners, coreui.Banner{
				Tone:  coreui.ToneWarn,
				Title: "mcp.toml problem",
				Body:  p.Message,
			})
		}
	}

	// Pending tool approvals section (matching mcp.html).
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Approvals != nil {
		pending := c.state.Gateway.Approvals.ListPending()
		if len(pending) > 0 {
			appRows := make([]coreui.ListRow, 0, len(pending))
			for _, pa := range pending {
				appRows = append(appRows, coreui.ListRow{
					ID:         "approval-" + pa.ID,
					Title:      pa.Server + "." + pa.Tool,
					Subtitle:   fmt.Sprintf("%s · expires %s", pa.Machine, formatRelTime(pa.ExpiresAt, c.nowUnix)),
					Stripe:     "mcp",
					StatusTone: coreui.ToneWarn,
					Badges:     []coreui.Badge{{Label: "Pending", Tone: coreui.ToneWarn}},
					Actions: []coreui.Action{
						{
							ID:                 "mcp_approve",
							Label:              "Approve",
							Kind:               coreui.ActionMutate,
							Target:             pa.ID,
							Payload:            map[string]string{"id": pa.ID, "decision": "approve"},
							Tone:               coreui.ActionTonePrimary,
							RequiresEditUnlock: true,
						},
						{
							ID:                 "mcp_approve",
							Label:              "Deny",
							Kind:               coreui.ActionMutate,
							Target:             pa.ID,
							Payload:            map[string]string{"id": pa.ID, "decision": "deny"},
							Tone:               coreui.ActionToneDanger,
							RequiresEditUnlock: true,
						},
					},
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:     "mcp-approvals",
				Title:  "Pending tool approvals",
				Count:  len(appRows),
				Stripe: "mcp",
				Rows:   appRows,
			})
		}
	}

	// Build key map (stored keys + referenced-but-unset keys) matching mcp_handlers.go.
	keySet := make(map[string]bool)
	keyUsedBy := make(map[string][]string)
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Keystore() != nil {
		if names, listErr := c.state.Gateway.Keystore().List(); listErr == nil {
			for _, k := range names {
				keySet[k] = true
			}
		}
	}
	for _, gs := range c.cat.MCPGateway {
		for _, kn := range gatewayServerSecretNames(gs) {
			if _, exists := keySet[kn]; !exists {
				keySet[kn] = false
			}
			keyUsedBy[kn] = append(keyUsedBy[kn], gs.Name.String())
		}
	}

	// Section 1: Secrets FIRST (matching mcp.html). NEVER returns secret values.
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Keystore() != nil {
		keyNames := make([]string, 0, len(keySet))
		for k := range keySet {
			keyNames = append(keyNames, k)
		}
		sort.Strings(keyNames)
		secRows := make([]coreui.ListRow, 0, len(keyNames))
		for _, k := range keyNames {
			sort.Strings(keyUsedBy[k])
			usage := ""
			if len(keyUsedBy[k]) > 0 {
				usage = "Used by " + strings.Join(keyUsedBy[k], ", ")
			}
			if !matchesQuery(c.query, k, usage) {
				continue
			}
			isSet := keySet[k]
			var badges []coreui.Badge
			statusTone := coreui.ToneLive
			var actions []coreui.Action
			if isSet {
				badges = append(badges, coreui.Badge{Label: "Stored", Tone: coreui.ToneLive})
				actions = append(actions, coreui.Action{
					ID:                 "drop_mcp_secret",
					Label:              "Remove",
					Kind:               coreui.ActionMutate,
					Target:             k,
					Payload:            map[string]string{"name": k},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Remove secret %q from keystore? Servers using it stop.", k),
				})
			} else {
				statusTone = coreui.ToneWarn
				badges = append(badges, coreui.Badge{Label: "Not set", Tone: coreui.ToneWarn})
			}
			secRows = append(secRows, coreui.ListRow{
				ID:         "secret-" + k,
				Title:      k,
				Subtitle:   usage,
				StatusTone: statusTone,
				Badges:     badges,
				Actions:    actions,
			})
		}
		metaDesc := "Encrypted on the hub and never committed to git. Values are write-only and never displayed."
		metaCLI := ""
		if c.hubURL != "" {
			metaDesc = fmt.Sprintf("Shared hub endpoint: %s/gateway/all", c.hubURL)
			metaCLI = "mxtp mcp-proxy all"
		}
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "mcp-secrets",
			Title:       "Secrets",
			Count:       len(secRows),
			Description: metaDesc,
			InfoPopover: "Encrypted on the hub and never committed to git. Store API keys, tokens or sensitive env vars here, then reference one as {secret:name}. Plain non-secret env vars go directly in a server's Env field.",
			AdvancedCLI: metaCLI,
			Rows:        secRows,
			EmptyText:   "No secrets yet.",
			Form: &coreui.Form{
				ID:                 "set-mcp-secret",
				Title:              "Add or update secret",
				SubmitLabel:        "Save secret",
				RequiresEditUnlock: true,
				Action: coreui.Action{
					ID:                 "set_mcp_secret",
					Label:              "Save secret",
					Kind:               coreui.ActionMutate,
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				},
				Fields: []coreui.Field{
					{Name: "name", Label: "Key name", Kind: coreui.FieldText, Placeholder: "github_token", Required: true},
					{Name: "value", Label: "Secret value", Kind: coreui.FieldSecret, Placeholder: "Paste secret (write-only)", Required: true},
				},
			},
		})
	}

	// Section 2: In Mixtape (Local, Hub, Remote servers).
	var pairedClients []hubapi.Client
	if c.live && c.state != nil && c.state.Writer != nil && c.state.Writer.Clients != nil {
		pairedClients = c.state.Writer.Clients.List()
	}
	hubRefusal := ""
	if c.live && c.state != nil && c.state.Gateway != nil {
		if ref, hasRef := c.state.Gateway.Isolation().Refusal(); hasRef {
			hubRefusal = ref
		}
	}

	var rows []coreui.ListRow
	for _, srv := range c.cat.MCPServers {
		desc := ""
		if srv.Description != nil {
			desc = *srv.Description
		}
		runs := srv.Command
		if len(srv.Args) > 0 {
			runs += " " + strings.Join(srv.Args, " ")
		}
		if !matchesQuery(c.query, string(srv.Name), desc, runs, "local") {
			continue
		}
		var skippedOn []string
		var byHand []string
		for _, cl := range pairedClients {
			if cl.Report == nil {
				continue
			}
			if srv.AllowsMachine(cl.Machine) && slices.Contains(cl.Report.MCPSkipped, srv.Name.String()) {
				skippedOn = append(skippedOn, cl.Machine)
			}
			for _, hr := range cl.Report.Harnesses {
				if slices.Contains(hr.MCPByHand, srv.Name.String()) {
					byHand = append(byHand, fmt.Sprintf("%s · also set up by hand in %s", cl.Machine, hr.Kind.DisplayName()))
				}
			}
		}
		badges := []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}}
		statusTone := coreui.ToneNeutral
		if len(byHand) > 0 {
			badges = append(badges, coreui.Badge{Label: "Also set up by hand", Tone: coreui.ToneWarn})
			statusTone = coreui.ToneWarn
		}
		meta := ""
		if len(skippedOn) > 0 {
			meta = strings.Join(skippedOn, ", ") + " skipped"
		}
		facts := []coreui.Fact{
			{Key: "Runs", Value: runs, Mono: true},
			{Key: "Machines", Value: mcpMachinesSummary(srv.Machines)},
			{Key: "Agents", Value: mcpHarnessesSummary(srv.Harnesses)},
		}
		if len(srv.Requires) > 0 {
			facts = append(facts, coreui.Fact{Key: "Needs", Value: strings.Join(srv.Requires, ", "), Mono: true})
		}
		detailRoute := "/mcp/global/" + url.PathEscape(string(srv.Name))
		editRoute := detailRoute + "/edit"
		var detailActs []coreui.Action
		if c.live {
			detailActs = append(detailActs,
				coreui.Action{ID: "edit-mcp", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute},
				coreui.Action{
					ID:                 "delete_mcp",
					Label:              "Remove",
					Kind:               coreui.ActionMutate,
					Target:             string(srv.Name),
					Payload:            map[string]string{"name": string(srv.Name)},
					Tone:               coreui.ActionToneDanger,
					RequiresEditUnlock: true,
					ConfirmText:        fmt.Sprintf("Remove MCP server %q?", srv.Name),
				},
			)
		}
		rows = append(rows, coreui.ListRow{
			ID:         "local/" + string(srv.Name),
			Title:      string(srv.Name),
			Subtitle:   desc,
			Meta:       meta,
			Stripe:     "mcp",
			StatusTone: statusTone,
			Badges:     badges,
			Route:      detailRoute,
			Details: &coreui.RowDetails{
				Facts:   facts,
				Actions: detailActs,
			},
		})
	}
	for _, gs := range c.cat.MCPGateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		kindLabel := "Remote"
		runs := ""
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindLabel = "Hub"
			runs = k.Command
			if len(k.Args) > 0 {
				runs += " " + strings.Join(k.Args, " ")
			}
		case catalog.GatewayRemote:
			runs = k.URL
		}
		if !matchesQuery(c.query, string(gs.Name), desc, kindLabel, runs) {
			continue
		}
		var missingKeys []string
		for _, kn := range gatewayServerSecretNames(gs) {
			if !keySet[kn] {
				missingKeys = append(missingKeys, kn)
			}
		}
		flagStr := ""
		if kindLabel == "Hub" && hubRefusal != "" {
			flagStr = hubRefusal
		} else if len(missingKeys) > 0 {
			flagStr = "Secret not set: " + strings.Join(missingKeys, ", ")
		}

		healthLabel := "Not checked"
		healthTone := coreui.ToneNeutral
		toolCount := 0
		if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Catalog != nil {
			if cached, okCat := c.state.Gateway.Catalog.Snapshot(gs.Name.String()); okCat {
				healthLabel = cached.Health.Status.Label()
				healthTone = mcpHealthTone(cached.Health.Status)
				toolCount = len(cached.Tools)
			}
		}

		badges := []coreui.Badge{{Label: kindLabel, Tone: coreui.ToneAccent}}
		if flagStr != "" {
			badges = append(badges, coreui.Badge{Label: flagStr, Tone: coreui.ToneWarn})
		} else if healthLabel != "Not checked" {
			badges = append(badges, coreui.Badge{Label: healthLabel, Tone: healthTone})
		}
		meta := ""
		if toolCount > 0 {
			meta = countLabel(toolCount, "tool", "tools")
		}
		toolsLabel := "All"
		if len(gs.Tools) > 0 {
			ts := make([]string, 0, len(gs.Tools))
			for t := range gs.Tools {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			toolsLabel = strings.Join(ts, ", ")
		}
		runKey := "URL"
		if kindLabel == "Hub" {
			runKey = "Runs"
		}
		facts := []coreui.Fact{
			{Key: runKey, Value: runs, Mono: true},
			{Key: "Tools", Value: toolsLabel},
			{Key: "Health", Value: healthLabel},
			{Key: "Machines", Value: mcpMachinesSummary(gs.Machines)},
			{Key: "Agents", Value: mcpHarnessesSummary(gs.Harnesses)},
		}
		if secNames := gatewayServerSecretNames(gs); len(secNames) > 0 {
			facts = append(facts, coreui.Fact{Key: "Secrets", Value: strings.Join(secNames, ", "), Mono: true})
		}

		detailRoute := "/mcp/global/" + url.PathEscape(string(gs.Name))
		editRoute := detailRoute + "/edit"
		var rowActs []coreui.Action
		var detailActs []coreui.Action
		if c.live {
			probeAct := coreui.Action{
				ID:                 "mcp_probe",
				Label:              "Test",
				Kind:               coreui.ActionMutate,
				Target:             string(gs.Name),
				Payload:            map[string]string{"name": string(gs.Name)},
				RequiresEditUnlock: true,
			}
			toolsAct := coreui.Action{
				ID:    "tools-try",
				Label: "Tools & Try",
				Kind:  coreui.ActionNavigate,
				Route: detailRoute,
			}
			rowActs = append(rowActs, probeAct, toolsAct)
			detailActs = append(detailActs,
				coreui.Action{ID: "edit-mcp", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute},
				toolsAct,
				probeAct,
			)
			if gs.IsOAuth() {
				detailActs = append(detailActs, coreui.Action{
					ID:                 "mcp_oauth_start",
					Label:              "Connect OAuth",
					Kind:               coreui.ActionMutate,
					Target:             string(gs.Name),
					Payload:            map[string]string{"name": string(gs.Name)},
					Tone:               coreui.ActionTonePrimary,
					RequiresEditUnlock: true,
				})
			}
			detailActs = append(detailActs, coreui.Action{
				ID:                 "delete_mcp",
				Label:              "Remove",
				Kind:               coreui.ActionMutate,
				Target:             string(gs.Name),
				Payload:            map[string]string{"name": string(gs.Name)},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Remove MCP server %q?", gs.Name),
			})
		}
		statusTone := healthTone
		if flagStr != "" {
			statusTone = coreui.ToneWarn
		}
		rows = append(rows, coreui.ListRow{
			ID:         "gateway/" + string(gs.Name),
			Title:      string(gs.Name),
			Subtitle:   desc,
			Meta:       meta,
			Stripe:     "mcp",
			StatusTone: statusTone,
			Badges:     badges,
			Route:      detailRoute,
			Actions:    rowActs,
			Details: &coreui.RowDetails{
				Facts:   facts,
				Actions: detailActs,
			},
		})
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:          "mcp-servers",
		Title:       "In Mixtape",
		Count:       len(rows),
		Stripe:      "mcp",
		InfoPopover: "Local servers run on each machine. Hub servers run sandboxed on the hub with secrets from the keystore. Remote servers are proxied through the hub gateway.",
		Rows:        rows,
		EmptyText:   "No MCP servers in Mixtape yet.",
		Collapsible: true,
	})

	// Section 3: Outside Mixtape (hub-local + paired-machine RemoteOutside).
	var outRows []coreui.ListRow
	for _, o := range c.outside.MCP {
		if !matchesQuery(c.query, o.Name, o.File, c.hubName) {
			continue
		}
		outRows = append(outRows, coreui.ListRow{
			ID:       "outside-mcp-" + o.Name,
			Title:    o.Name,
			Subtitle: o.File,
			Badges:   []coreui.Badge{{Label: "Local", Tone: coreui.ToneNeutral}},
			Actions: []coreui.Action{{
				ID:                 "import_item",
				Label:              "Import",
				Kind:               coreui.ActionMutate,
				Target:             "mcp:" + o.Name,
				Payload:            map[string]string{"kind": "mcp", "name": o.Name, "file": o.File},
				RequiresEditUnlock: true,
			}},
		})
	}
	if c.live && c.state != nil && c.state.Writer != nil {
		keepItems := c.cat.Placements.Keep.Items
		for _, cl := range pairedClients {
			if cl.Report == nil || strings.EqualFold(cl.Machine, c.hubName) {
				continue
			}
			for _, hv := range cl.Report.Harnesses {
				for _, rm := range hv.MCPOutside {
					cfg := rm.Config
					if cfg != "" && !strings.HasPrefix(cfg, "~/") && !strings.HasPrefix(cfg, "/") {
						cfg = "~/" + strings.TrimPrefix(cfg, "./")
					}
					keepKey := fmt.Sprintf("mcp:%s:%s:%s#%s", strings.ToLower(cl.Machine), hv.Kind.ID(), cfg, rm.Name)
					legacyKey := fmt.Sprintf("mcp:%s:%s:%s#%s", strings.ToLower(cl.Machine), hv.Kind.ID(), rm.Config, rm.Name)
					if slices.Contains(keepItems, keepKey) || slices.Contains(keepItems, legacyKey) {
						continue
					}
					if !matchesQuery(c.query, rm.Name, cl.Machine, rm.Config, hv.Kind.DisplayName()) {
						continue
					}
					outRows = append(outRows, coreui.ListRow{
						ID:       fmt.Sprintf("remote-outside-mcp-%s-%s-%s", cl.Machine, hv.Kind.ID(), rm.Name),
						Title:    rm.Name,
						Subtitle: fmt.Sprintf("%s · %s · %s", cl.Machine, hv.Kind.DisplayName(), cfg),
						Badges:   []coreui.Badge{{Label: cl.Machine, Tone: coreui.ToneNeutral}, {Label: string(rm.Transport), Tone: coreui.ToneNeutral}},
						Actions: []coreui.Action{{
							ID:                 "import_item",
							Label:              "Import",
							Kind:               coreui.ActionMutate,
							Target:             "mcp:" + rm.Name,
							Payload:            map[string]string{"kind": "mcp", "name": rm.Name, "machine": cl.Machine, "config": rm.Config},
							RequiresEditUnlock: true,
						}},
					})
				}
			}
		}
	}
	if len(outRows) > 0 {
		s.Sections = append(s.Sections, coreui.Section{
			ID:          "mcp-outside",
			Title:       "Outside Mixtape",
			Count:       len(outRows),
			Rows:        outRows,
			Collapsible: true,
		})
	}
	return s
}

func (c *buildContext) buildMCPNewForm(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "form", "Add MCP server", "mcp")
	s.BackRoute = "/mcp"
	s.Sections = append(s.Sections, coreui.Section{
		ID:     "mcp-new-form",
		Title:  "New MCP server",
		Stripe: "mcp",
		Form: &coreui.Form{
			ID:                 "save-mcp",
			SubmitLabel:        "Save server",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_mcp",
				Label:              "Save server",
				Kind:               coreui.ActionMutate,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: c.mcpFormFields("", "local", "", "", "", "", "", "", true, "none", "", "bearer", "", "", "", "", "", "", "", "", "", false, "all", nil, "all", nil, false),
		},
	})
	return s
}

func (c *buildContext) mcpFormFields(
	name, kindVal, descVal, cmdVal, argsVal, envVal, reqVal, urlVal string,
	network bool,
	authMode, keyName, headerMode, headerName string,
	oauthTokenKey, oauthScopes, oauthClientID, oauthClientSecret, oauthAuthURL, oauthTokenURL string,
	toolsVal, approveToolsVal string,
	approveDestructive bool,
	harnessMode string, selectedHarnesses []string,
	machinesMode string, selectedMachines []string,
	readOnlyName bool,
) []coreui.Field {
	selMachMap := make(map[string]struct{}, len(selectedMachines))
	for _, m := range selectedMachines {
		selMachMap[m] = struct{}{}
	}
	return []coreui.Field{
		{Name: "name", Label: "Name", Kind: coreui.FieldText, Value: name, Placeholder: "filesystem", ReadOnly: readOnlyName, Required: true},
		{
			Name:  "kind",
			Label: "Kind",
			Kind:  coreui.FieldSegmented,
			Value: kindVal,
			Options: []coreui.FieldOption{
				{Value: "local", Label: "Local"},
				{Value: "hub", Label: "Hub"},
				{Value: "remote", Label: "Remote"},
			},
		},
		{Name: "description", Label: "Description", Kind: coreui.FieldText, Value: descVal},
		{Name: "command", Label: "Command", Kind: coreui.FieldText, Value: cmdVal, Placeholder: "npx"},
		{Name: "args", Label: "Arguments (one per line)", Kind: coreui.FieldTextarea, Value: argsVal, Placeholder: "-y\n@modelcontextprotocol/server-filesystem"},
		{Name: "env", Label: "Env (NAME=value, one per line)", Kind: coreui.FieldTextarea, Value: envVal, Placeholder: "API_KEY={secret:my-key}"},
		{Name: "requires", Label: "Requires (local files, one per line)", Kind: coreui.FieldTextarea, Value: reqVal},
		{Name: "network", Label: "Allow network access (Hub)", Kind: coreui.FieldToggle, Value: boolStr(network)},
		{Name: "url", Label: "Remote URL", Kind: coreui.FieldText, Value: urlVal, Placeholder: "https://mcp.example.com/mcp"},
		{
			Name:  "auth_mode",
			Label: "Remote auth",
			Kind:  coreui.FieldSegmented,
			Value: authMode,
			Options: []coreui.FieldOption{
				{Value: "none", Label: "None"},
				{Value: "key", Label: "Secret key"},
				{Value: "oauth2", Label: "OAuth 2"},
			},
		},
		{Name: "key", Label: "Secret key name", Kind: coreui.FieldText, Value: keyName, Placeholder: "my-api-key"},
		{
			Name:  "header_mode",
			Label: "Header format",
			Kind:  coreui.FieldSegmented,
			Value: headerMode,
			Options: []coreui.FieldOption{
				{Value: "bearer", Label: "Authorization: Bearer"},
				{Value: "custom", Label: "Custom header"},
			},
		},
		{Name: "header_name", Label: "Custom header name", Kind: coreui.FieldText, Value: headerName, Placeholder: "X-Api-Key"},
		{Name: "oauth_token_key", Label: "OAuth token secret key", Kind: coreui.FieldText, Value: oauthTokenKey},
		{Name: "oauth_scopes", Label: "OAuth scopes", Kind: coreui.FieldText, Value: oauthScopes},
		{Name: "oauth_client_id", Label: "OAuth client ID", Kind: coreui.FieldText, Value: oauthClientID},
		{Name: "oauth_client_secret", Label: "OAuth client secret key", Kind: coreui.FieldText, Value: oauthClientSecret},
		{Name: "oauth_authorize_url", Label: "OAuth authorize URL", Kind: coreui.FieldText, Value: oauthAuthURL},
		{Name: "oauth_token_url", Label: "OAuth token URL", Kind: coreui.FieldText, Value: oauthTokenURL},
		{Name: "tools", Label: "Allowed tools (one per line)", Kind: coreui.FieldTextarea, Value: toolsVal},
		{Name: "approve_tools", Label: "Tools requiring approval (one per line)", Kind: coreui.FieldTextarea, Value: approveToolsVal},
		{Name: "approve_destructive", Label: "Require approval for destructive tools", Kind: coreui.FieldToggle, Value: boolStr(approveDestructive)},
		{
			Name:  "harnesses_mode",
			Label: "Agents",
			Kind:  coreui.FieldSegmented,
			Value: harnessMode,
			Options: []coreui.FieldOption{
				{Value: "all", Label: "Every agent"},
				{Value: "only", Label: "Only selected"},
				{Value: "except", Label: "All except selected"},
			},
		},
		{Name: "harnesses", Label: "Selected agents", Kind: coreui.FieldCheckboxes, Values: selectedHarnesses, Options: mcpHarnessFieldOptions()},
		{
			Name:  "machines_mode",
			Label: "Machines",
			Kind:  coreui.FieldSegmented,
			Value: machinesMode,
			Options: []coreui.FieldOption{
				{Value: "all", Label: "All machines"},
				{Value: "only", Label: "Only selected"},
			},
		},
		{Name: "machines", Label: "Selected machines", Kind: coreui.FieldCheckboxes, Values: selectedMachines, Options: c.mcpMachineFieldOptions(selMachMap)},
	}
}

func (c *buildContext) buildMCPActivity(normPath string) coreui.Screen {
	s := c.baseScreen(normPath, "list", "MCP Activity", "mcp")
	s.BackRoute = "/mcp"
	total := len(c.cat.MCPServers) + len(c.cat.MCPGateway)
	s.Tabs = []coreui.Tab{
		{ID: "servers", Label: "Servers", Route: "/mcp", Count: total},
		{ID: "activity", Label: "Activity", Route: "/mcp/activity", Active: true},
	}

	srvFilter := c.param("server")
	machFilter := c.machine
	verdictFilter := c.param("verdict")

	buildChipRoute := func(v string) string {
		q := url.Values{}
		if c.query != "" {
			q.Set("q", c.query)
		}
		if srvFilter != "" {
			q.Set("server", srvFilter)
		}
		if machFilter != "" {
			q.Set("machine", machFilter)
		}
		if v != "" {
			q.Set("verdict", v)
		}
		if enc := q.Encode(); enc != "" {
			return "/mcp/activity?" + enc
		}
		return "/mcp/activity"
	}
	s.FilterChips = []coreui.Tab{
		{ID: "all", Label: "All", Route: buildChipRoute(""), Active: verdictFilter == ""},
		{ID: "allowed", Label: "Allowed", Route: buildChipRoute("allowed"), Active: verdictFilter == "allowed"},
		{ID: "denied", Label: "Denied", Route: buildChipRoute("denied"), Active: verdictFilter == "denied"},
		{ID: "approved", Label: "Approved", Route: buildChipRoute("approved"), Active: verdictFilter == "approved"},
		{ID: "error", Label: "Error", Route: buildChipRoute("error"), Active: verdictFilter == "error"},
	}

	var rows []coreui.ListRow
	if c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Log != nil {
		var vPtr *gateway.Verdict
		if v, ok := gateway.ParseVerdict(verdictFilter); ok {
			vPtr = &v
		}
		entries := c.state.Gateway.Log.Query(gateway.LogFilter{
			Q:       c.query,
			Server:  srvFilter,
			Machine: machFilter,
			Verdict: vPtr,
			Limit:   200,
		})
		for i, e := range entries {
			ev := e.EffectiveVerdict()
			tone := coreui.ToneLive
			switch ev {
			case gateway.VerdictDenied, gateway.VerdictDeclined, gateway.VerdictError:
				tone = coreui.ToneProblem
			case gateway.VerdictApprovalPending:
				tone = coreui.ToneWarn
			case gateway.VerdictAllowed, gateway.VerdictApproved:
				tone = coreui.ToneLive
			}
			var subParts []string
			if e.Machine != "" {
				subParts = append(subParts, e.Machine)
			}
			if e.Reason != "" {
				subParts = append(subParts, e.Reason)
			}
			if e.CallRef != "" {
				subParts = append(subParts, e.CallRef)
			}
			meta := formatRelTime(e.At, c.nowUnix)
			if e.DurationMs != nil {
				dur := fmt.Sprintf("%d ms", *e.DurationMs)
				if meta != "" {
					meta = dur + " · " + meta
				} else {
					meta = dur
				}
			}
			var facts []coreui.Fact
			if e.Machine != "" {
				facts = append(facts, coreui.Fact{Key: "Machine", Value: e.Machine})
			}
			if e.DurationMs != nil {
				facts = append(facts, coreui.Fact{Key: "Duration", Value: fmt.Sprintf("%d ms", *e.DurationMs), Mono: true})
			}
			if e.CallRef != "" {
				facts = append(facts, coreui.Fact{Key: "Call ref", Value: e.CallRef, Mono: true})
			}
			if e.Reason != "" {
				facts = append(facts, coreui.Fact{Key: "Reason", Value: e.Reason})
			}
			rows = append(rows, coreui.ListRow{
				ID:         fmt.Sprintf("log-%d-%d", e.At, i),
				Title:      e.Server + " · " + e.Tool,
				Subtitle:   strings.Join(subParts, " · "),
				Meta:       meta,
				StatusTone: tone,
				Badges:     []coreui.Badge{{Label: ev.Label(), Tone: tone}},
				Details:    &coreui.RowDetails{Facts: facts},
			})
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:        "mcp-activity",
		Title:     "Recent gateway calls",
		Count:     len(rows),
		Stripe:    "mcp",
		Rows:      rows,
		EmptyText: "No recent gateway activity.",
	})
	return s
}

func (c *buildContext) findMCP(name string) (*catalog.LocalServer, *catalog.GatewayServer) {
	for i := range c.cat.MCPServers {
		if string(c.cat.MCPServers[i].Name) == name {
			return &c.cat.MCPServers[i], nil
		}
	}
	for i := range c.cat.MCPGateway {
		if string(c.cat.MCPGateway[i].Name) == name {
			return nil, &c.cat.MCPGateway[i]
		}
	}
	return nil, nil
}

func (c *buildContext) buildMCPDetail(normPath, scopeKey, name string) (coreui.Screen, error) {
	ls, gs := c.findMCP(name)
	if ls == nil && gs == nil {
		return coreui.Screen{}, fmt.Errorf("%w: mcp %s", ErrNotFound, name)
	}
	s := c.baseScreen(normPath, "detail", name, "mcp")
	s.IsDetailTitle = true
	s.BackRoute = "/mcp"
	editRoute := fmt.Sprintf("/mcp/%s/%s/edit", url.PathEscape(scopeKey), url.PathEscape(name))
	if c.live {
		s.HeaderActions = []coreui.Action{
			{ID: "edit-mcp", Label: "Edit", Kind: coreui.ActionNavigate, Route: editRoute, Tone: coreui.ActionTonePrimary},
		}
		if gs != nil {
			s.HeaderActions = append(s.HeaderActions, coreui.Action{
				ID:                 "mcp_probe",
				Label:              "Test",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Payload:            map[string]string{"name": name},
				RequiresEditUnlock: true,
			})
			if gs.IsOAuth() {
				s.HeaderActions = append(s.HeaderActions, coreui.Action{
					ID:                 "mcp_oauth_start",
					Label:              "Connect OAuth",
					Kind:               coreui.ActionMutate,
					Target:             name,
					Payload:            map[string]string{"name": name},
					RequiresEditUnlock: true,
				})
			}
		}
		s.HeaderActions = append(s.HeaderActions, coreui.Action{
			ID:                 "delete_mcp",
			Label:              "Delete",
			Kind:               coreui.ActionMutate,
			Target:             name,
			Payload:            map[string]string{"name": name},
			Tone:               coreui.ActionToneDanger,
			RequiresEditUnlock: true,
			ConfirmText:        fmt.Sprintf("Remove MCP server %q?", name),
		})
	}
	var md string
	if ls != nil {
		md = fmt.Sprintf("**Kind:** `local`\n\n**Command:** `%s %s`", ls.Command, strings.Join(ls.Args, " "))
	} else {
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			md = fmt.Sprintf("**Kind:** `hub`\n\n**Command:** `%s %s`", k.Command, strings.Join(k.Args, " "))
		case catalog.GatewayRemote:
			md = fmt.Sprintf("**Kind:** `remote`\n\n**URL:** `%s`", k.URL)
		}
	}
	s.Sections = append(s.Sections, coreui.Section{
		ID:       "mcp-detail",
		Title:    name,
		Stripe:   "mcp",
		Markdown: coreui.ParseMarkdown(md),
	})
	if gs != nil && c.live && c.state != nil && c.state.Gateway != nil && c.state.Gateway.Catalog != nil {
		if cached, okCat := c.state.Gateway.Catalog.Snapshot(name); okCat && len(cached.Tools) > 0 {
			tRows := make([]coreui.ListRow, 0, len(cached.Tools))
			for _, t := range cached.Tools {
				tRows = append(tRows, coreui.ListRow{
					ID:       "tool-" + t.Name,
					Title:    t.Name,
					Subtitle: t.Description,
					Badges:   []coreui.Badge{{Label: t.Effect.Label(), Tone: coreui.ToneNeutral}},
				})
			}
			s.Sections = append(s.Sections, coreui.Section{
				ID:     "mcp-tools",
				Title:  "Cached tools",
				Count:  len(tRows),
				Stripe: "mcp",
				Rows:   tRows,
			})
		}
	}
	return s, nil
}

func (c *buildContext) buildMCPEdit(normPath, scopeKey, name string) (coreui.Screen, error) {
	ls, gs := c.findMCP(name)
	if ls == nil && gs == nil {
		return coreui.Screen{}, fmt.Errorf("%w: mcp %s", ErrNotFound, name)
	}
	detailRoute := fmt.Sprintf("/mcp/%s/%s", url.PathEscape(scopeKey), url.PathEscape(name))
	s := c.baseScreen(normPath, "form", "Edit "+name, "mcp")
	s.IsDetailTitle = true
	s.BackRoute = detailRoute

	kindVal := "local"
	cmdVal := ""
	argsVal := ""
	envVal := ""
	reqVal := ""
	urlVal := ""
	descVal := ""
	network := true
	authMode := "none"
	keyName := ""
	headerMode := "bearer"
	headerName := ""
	oauthTokenKey := ""
	oauthScopes := ""
	oauthClientID := ""
	oauthClientSecret := ""
	oauthAuthURL := ""
	oauthTokenURL := ""
	toolsVal := ""
	approveToolsVal := ""
	approveDestructive := false
	harnessMode := "all"
	var selectedHarnesses []string
	machinesMode := "all"
	var selectedMachines []string

	extractHarnesses := func(hf *catalog.HarnessFilter) {
		if hf == nil || hf.Value == nil {
			return
		}
		switch v := hf.Value.(type) {
		case catalog.HarnessFilterOnly:
			harnessMode = "only"
			for _, h := range v.Harnesses {
				selectedHarnesses = append(selectedHarnesses, h.ID())
			}
		case catalog.HarnessFilterExcept:
			harnessMode = "except"
			for _, h := range v.Harnesses {
				selectedHarnesses = append(selectedHarnesses, h.ID())
			}
		}
	}
	extractMachines := func(ms map[string]struct{}) {
		if len(ms) == 0 {
			return
		}
		machinesMode = "only"
		for m := range ms {
			selectedMachines = append(selectedMachines, m)
		}
		sort.Strings(selectedMachines)
	}

	if ls != nil {
		cmdVal = ls.Command
		argsVal = strings.Join(ls.Args, "\n")
		if ls.Description != nil {
			descVal = *ls.Description
		}
		envKeys := make([]string, 0, len(ls.Env))
		for k := range ls.Env {
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
		envLines := make([]string, 0, len(envKeys))
		for _, k := range envKeys {
			envLines = append(envLines, k+"="+ls.Env[k])
		}
		envVal = strings.Join(envLines, "\n")
		reqVal = strings.Join(ls.Requires, "\n")
		extractHarnesses(ls.Harnesses)
		extractMachines(ls.Machines)
	} else if gs != nil {
		if gs.Description != nil {
			descVal = *gs.Description
		}
		if len(gs.Tools) > 0 {
			ts := make([]string, 0, len(gs.Tools))
			for t := range gs.Tools {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			toolsVal = strings.Join(ts, "\n")
		}
		if len(gs.ApproveTools) > 0 {
			ats := make([]string, 0, len(gs.ApproveTools))
			for t := range gs.ApproveTools {
				ats = append(ats, t)
			}
			sort.Strings(ats)
			approveToolsVal = strings.Join(ats, "\n")
		}
		approveDestructive = gs.ApproveDestructive
		extractHarnesses(gs.Harnesses)
		extractMachines(gs.Machines)
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			kindVal = "hub"
			cmdVal = k.Command
			argsVal = strings.Join(k.Args, "\n")
			network = k.Network
			envKeys := make([]string, 0, len(k.Env))
			for ek := range k.Env {
				envKeys = append(envKeys, ek)
			}
			sort.Strings(envKeys)
			envLines := make([]string, 0, len(envKeys))
			for _, ek := range envKeys {
				switch ev := k.Env[ek].(type) {
				case catalog.EnvPlain:
					envLines = append(envLines, ek+"="+ev.Value)
				case catalog.EnvSecret:
					envLines = append(envLines, fmt.Sprintf("%s={secret:%s}", ek, ev.KeyName))
				}
			}
			envVal = strings.Join(envLines, "\n")
		case catalog.GatewayRemote:
			kindVal = "remote"
			urlVal = k.URL
			if k.OAuth != nil {
				authMode = "oauth2"
				oauthTokenKey = k.OAuth.TokenKey
				oauthScopes = strings.Join(k.OAuth.Scopes, " ")
				if k.OAuth.ClientID != nil {
					oauthClientID = *k.OAuth.ClientID
				}
				if k.OAuth.ClientSecretKey != nil {
					oauthClientSecret = *k.OAuth.ClientSecretKey
				}
				if k.OAuth.AuthorizeURL != nil {
					oauthAuthURL = *k.OAuth.AuthorizeURL
				}
				if k.OAuth.TokenURL != nil {
					oauthTokenURL = *k.OAuth.TokenURL
				}
			} else if k.Key != nil {
				authMode = "key"
				keyName = *k.Key
				if named, okNamed := k.Header.(catalog.KeyHeaderNamed); okNamed {
					headerMode = "custom"
					headerName = named.Name
				}
			}
		}
	}

	s.Sections = append(s.Sections, coreui.Section{
		ID:     "mcp-edit-form",
		Title:  name,
		Stripe: "mcp",
		Form: &coreui.Form{
			ID:                 "save-mcp",
			SubmitLabel:        "Save",
			RequiresEditUnlock: true,
			Action: coreui.Action{
				ID:                 "save_mcp",
				Label:              "Save",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Tone:               coreui.ActionTonePrimary,
				RequiresEditUnlock: true,
			},
			Fields: c.mcpFormFields(
				name, kindVal, descVal, cmdVal, argsVal, envVal, reqVal, urlVal,
				network,
				authMode, keyName, headerMode, headerName,
				oauthTokenKey, oauthScopes, oauthClientID, oauthClientSecret, oauthAuthURL, oauthTokenURL,
				toolsVal, approveToolsVal,
				approveDestructive,
				harnessMode, selectedHarnesses,
				machinesMode, selectedMachines,
				true,
			),
			SecondaryActions: []coreui.Action{{
				ID:                 "delete_mcp",
				Label:              "Delete",
				Kind:               coreui.ActionMutate,
				Target:             name,
				Payload:            map[string]string{"name": name},
				Tone:               coreui.ActionToneDanger,
				RequiresEditUnlock: true,
				ConfirmText:        fmt.Sprintf("Remove MCP server %q?", name),
			}},
		},
	})
	return s, nil
}
