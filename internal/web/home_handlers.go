package web

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/", "", s.handleOverviewInner)
}

func (s *Server) handleOverviewInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPageForRequest(r, "/", "Home", snap, "global", false)
	if fl := homeDoneFlash(r.URL.Query()); fl != "" {
		page.Flash = fl
	}

	cat := snap.Catalog
	tiles := []webviews.Tile{
		{
			Stripe: webviews.Stripe("/skills"),
			Label:  "Skills",
			Count:  len(cat.Skills),
			Detail: "Reusable agent playbooks",
			Href:   "/skills",
		},
		{
			Stripe: webviews.Stripe("/instructions"),
			Label:  "Instructions",
			Count:  len(cat.Instructions),
			Detail: "Global and project rules",
			Href:   "/instructions",
		},
		{
			Stripe: webviews.Stripe("/memory"),
			Label:  "Memory",
			Count:  len(cat.Memory),
			Detail: "Shared knowledge notes",
			Href:   "/memory",
		},
		{
			Stripe: webviews.Stripe("/hooks"),
			Label:  "Hooks",
			Count:  len(cat.Hooks),
			Detail: "Lifecycle automation",
			Href:   "/hooks",
		},
		{
			Stripe: webviews.Stripe("/mcp"),
			Label:  "MCP",
			Count:  len(cat.MCPServers) + len(cat.MCPGateway),
			Detail: "Tool servers & gateway",
			Href:   "/mcp",
		},
	}
	if s.state.SubagentsEnabled() {
		tiles = append(tiles, webviews.Tile{
			Stripe: webviews.Stripe("/subagents"),
			Label:  "Subagents",
			Count:  len(store.ListSubagents(s.state.Sources.Knowledge)),
			Detail: "Specialized helpers",
			Href:   "/subagents",
		})
	}
	if len(cat.Workspaces) > 0 {
		tiles = append(tiles, webviews.Tile{
			Stripe: "",
			Label:  "Agents",
			Count:  len(cat.Workspaces),
			Detail: "Connected workspaces",
			Href:   "/agents",
		})
	}
	if s.state.Writer != nil && s.state.Writer.Settings().Cookies && s.state.Cookies != nil {
		cookieCount := 0
		if idx, iErr := s.state.Cookies.Index(); iErr == nil {
			cookieCount = countSyncedCookieDomains(idx, s.state.Cookies.HubHost())
		}
		tiles = append(tiles, webviews.Tile{
			Stripe: webviews.Stripe("/cookies"),
			Label:  "Cookies",
			Count:  cookieCount,
			Detail: "Synced browser sign-ins",
			Href:   "/cookies",
		})
	}
	if st := s.state.ArtifactsActive(); st != nil {
		artCount := 0
		if list, lErr := st.List(false); lErr == nil {
			artCount = len(list)
		}
		artDetail := "None yet"
		if artCount > 0 {
			artDetail = webviews.Plural(artCount, "page", "pages")
		}
		tiles = append(tiles, webviews.Tile{
			Stripe: "",
			Label:  "Artifacts",
			Count:  artCount,
			Detail: artDetail,
			Href:   "/artifacts",
		})
	}

	problems := make([]webviews.ProblemRow, 0, len(cat.Problems))
	for _, p := range cat.Problems {
		problems = append(problems, webviews.ProblemRow{
			Path:    p.Path,
			Message: p.Message,
		})
	}

	var flagged []webviews.FlaggedItem
	for _, sk := range cat.Skills {
		if len(sk.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindSkill, SkillHome: sk.Home, Name: sk.Name}).Key()
		if _, dismissed := snap.DismissedFlags[key]; dismissed {
			continue
		}
		homeStr := skillHomeKey(sk.Home)
		risk := webviews.RiskOf(sk.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Skill",
			Name:    sk.Name.String(),
			Summary: risk.Summary,
			Href:    fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String()),
		})
	}
	for _, inst := range cat.Instructions {
		if len(inst.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindInstruction, Scope: inst.Scope, FileName: inst.FileName}).Key()
		if _, dismissed := snap.DismissedFlags[key]; dismissed {
			continue
		}
		scopeKey := scopeURLKey(inst.Scope)
		displayName := "Global " + inst.FileName
		if !inst.Scope.IsGlobal() {
			displayName = scopeKey + " · " + inst.FileName
		}
		risk := webviews.RiskOf(inst.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Instructions",
			Name:    displayName,
			Summary: risk.Summary,
			Href:    fmt.Sprintf("/instructions/%s/%s", scopeKey, inst.FileName),
		})
	}
	for _, n := range cat.Memory {
		if len(n.Flags) == 0 {
			continue
		}
		claudeLocal := n.KeptBy != nil && *n.KeptBy == kernel.HarnessClaudeCode
		key := (hubapi.AckTarget{Kind: hubapi.AckKindMemory, Scope: n.Scope, ClaudeLocal: claudeLocal, File: n.File}).Key()
		if _, dismissed := snap.DismissedFlags[key]; dismissed {
			continue
		}
		risk := webviews.RiskOf(n.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Memory note",
			Name:    n.Name,
			Summary: risk.Summary,
			Href:    memoryNoteHref(n),
		})
	}
	for _, h := range cat.Hooks {
		if len(h.Flags) == 0 {
			continue
		}
		key := (hubapi.AckTarget{Kind: hubapi.AckKindHook, Scope: h.Scope, Name: h.Name}).Key()
		if _, dismissed := snap.DismissedFlags[key]; dismissed {
			continue
		}
		sk := scopeURLKey(h.Scope)
		risk := webviews.RiskOf(h.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Hook",
			Name:    h.Name.String(),
			Summary: risk.Summary,
			Href:    fmt.Sprintf("/hooks?open=%s/%s#hook-%s-%s", sk, h.Name.String(), sk, h.Name.String()),
		})
	}

	var notices []webviews.Notice
	if s.state.Writer != nil {
		waitingProps := s.state.Writer.Proposals.Waiting()
		notices = append(notices, buildProposalHomeNotices(waitingProps)...)
	}
	outsideSkills := len(snap.Outside.Skills)
	if outsideSkills > 0 {
		notices = append(notices, webviews.Notice{
			Text:     fmt.Sprintf("%s found outside Mixtape on %s", webviews.Plural(outsideSkills, "skill", "skills"), s.state.HubName),
			Href:     "/skills#outside",
			Action:   "Review",
			Category: webviews.NoticeCategoryIncoming,
		})
	}
	if len(snap.Outside.Hooks) > 0 {
		notices = append(notices, webviews.Notice{
			Text:     fmt.Sprintf("%s found outside Mixtape", webviews.Plural(len(snap.Outside.Hooks), "hook", "hooks")),
			Href:     "/hooks#outside",
			Action:   "Review",
			Category: webviews.NoticeCategoryIncoming,
		})
	}

	var startGuide *webviews.StartGuide
	if s.state.Writer != nil {
		wr := s.state.Writer
		hasKey := wr.Signer.HasKeys()
		syncSettled := wr.Delegation.IsActive(nowUnix()) || wr.Delegation.IsPaused()
		paired := s.state.PairedMachines()

		var step1 webviews.StartStep
		switch {
		case !hasKey:
			step1 = webviews.StartStep{
				Num:       1,
				Title:     "Add your passkey",
				Detail:    "Check it once and everything syncs on its own",
				OfferKind: webviews.OfferLink,
				OfferLbl:  "Create passkey",
				OfferHref: "/signin?next=/",
			}
		case syncSettled:
			step1 = webviews.StartStep{
				Num:    1,
				Title:  "Add your passkey",
				Detail: "Added · syncing in the background",
				Done:   true,
			}
		case !page.SignedIn:
			step1 = webviews.StartStep{
				Num:       1,
				Title:     "Add your passkey",
				Detail:    "Sign in once to turn on background sync",
				OfferKind: webviews.OfferLink,
				OfferLbl:  "Sign in",
				OfferHref: "/signin?next=/",
			}
		default:
			step1 = webviews.StartStep{
				Num:       1,
				Title:     "Add your passkey",
				Detail:    "Added · one passkey check turns on background sync",
				OfferKind: webviews.OfferVerify,
				OfferLbl:  "Turn on sync",
			}
		}

		held := countedHomeItems(len(cat.Skills), len(cat.Memory), len(cat.Hooks))
		var step2 webviews.StartStep
		outsideNotes := len(snap.Outside.ProjectNotes) + len(snap.Outside.StrayNotes)
		switch {
		case held != "":
			step2 = webviews.StartStep{
				Num:    2,
				Title:  "Import what's here",
				Detail: held + " in Mixtape",
				Done:   true,
			}
		case len(snap.Outside.Skills)+outsideNotes+len(snap.Outside.Hooks) > 0:
			foundHref := "/hooks#outside"
			if len(snap.Outside.Skills) > 0 {
				foundHref = "/skills/tidy"
			} else if outsideNotes > 0 {
				foundHref = "/memory#outside"
			}
			words := countedHomeItems(len(snap.Outside.Skills), outsideNotes, len(snap.Outside.Hooks))
			step2 = webviews.StartStep{
				Num:       2,
				Title:     "Import what's here",
				Detail:    words + " on this machine",
				OfferKind: webviews.OfferLink,
				OfferLbl:  "Import",
				OfferHref: foundHref,
			}
		default:
			newHref := "/skills/new"
			if !page.SignedIn {
				newHref = "/signin?next=/skills/new"
			}
			step2 = webviews.StartStep{
				Num:       2,
				Title:     "Import what's here",
				Detail:    "Nothing found on this machine",
				OfferKind: webviews.OfferLink,
				OfferLbl:  "New skill",
				OfferHref: newHref,
			}
		}

		var step3 webviews.StartStep
		switch len(paired) {
		case 0:
			step3 = webviews.StartStep{
				Num:       3,
				Title:     "Add a machine",
				Detail:    "Each one takes every update you send",
				OfferKind: webviews.OfferLink,
				OfferLbl:  "Add",
				OfferHref: "/machines",
			}
		case 1:
			step3 = webviews.StartStep{
				Num:    3,
				Title:  "Add a machine",
				Detail: paired[0] + " paired",
				Done:   true,
			}
		default:
			step3 = webviews.StartStep{
				Num:    3,
				Title:  "Add a machine",
				Detail: fmt.Sprintf("%d machines paired", len(paired)),
				Done:   true,
			}
		}

		steps := []webviews.StartStep{step1, step2, step3}
		done := 0
		for _, st := range steps {
			if st.Done {
				done++
			}
		}
		if done < len(steps) {
			for i := range steps {
				if !steps[i].Done && steps[i].OfferKind != webviews.OfferNone {
					steps[i].Primary = true
					break
				}
			}
			startGuide = &webviews.StartGuide{Done: done, Steps: steps}
		}
	}

	if bw := s.buildsWaitingLine(); bw != "" {
		notices = append(notices, webviews.Notice{
			Text:     bw,
			Href:     "/settings#updates",
			Action:   "Send update",
			Category: webviews.NoticeCategorySync,
		})
	}

	var syncNotice *webviews.SyncNotice
	if page.SignedIn && page.Sync != nil {
		asksSync := startGuide != nil && startGuide.Verifies()
		switch *page.Sync {
		case webviews.SyncStatePaused:
			pausedText := "Changes you save stay on the hub until you resume."
			if n := s.unsentChangeCount(); n > 0 {
				if n == 1 {
					pausedText = "1 change isn't on your machines yet."
				} else {
					pausedText = fmt.Sprintf("%d changes aren't on your machines yet.", n)
				}
			}
			syncNotice = &webviews.SyncNotice{
				Kind: webviews.SyncNoticePaused,
				Text: pausedText,
			}
		case webviews.SyncStateOff:
			if !asksSync {
				syncNotice = &webviews.SyncNotice{
					Kind: webviews.SyncNoticeOff,
					Text: "Check your passkey once and every change syncs on its own.",
				}
			}
		case webviews.SyncStateHeld:
			syncNotice = &webviews.SyncNotice{
				Kind: webviews.SyncNoticeNeedsTap,
				Text: "Some changes need your passkey before they reach your machines.",
			}
		case webviews.SyncStateSynced, webviews.SyncStateSyncing:
		}
	}

	var boardBanner *webviews.BoardOverviewBanner
	if s.state.Board != nil {
		count := 0
		topHeadline := ""
		topContext := ""
		for _, rep := range s.state.Board.ListReports() {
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
			boardBanner = &webviews.BoardOverviewBanner{
				Count:       count,
				TopHeadline: topHeadline,
				TopContext:  topContext,
			}
		}
	}

	machineName, pairErr := hubPairedMachineName(s.state.HubName, s.state.PairedMachines())
	repairs := hookRepairRows(s.cachedWrappedHooks(cat), machineName, pairErr)
	held := s.overviewHeldUpdates(snap)

	s.renderPageForRequest(w, r, "overview.html", page, webviews.OverviewPage{
		Page: page,
		V: webviews.Overview{
			Tiles:    tiles,
			Problems: problems,
			Notices:  notices,
			Repairs:  repairs,
			Flagged:  flagged,
		},
		BoardNeeds: boardBanner,
		Start:      startGuide,
		SyncNotice: syncNotice,
		Held:       held,
	})
}

const (
	autoReviewFileName = "auto-review.json"
	maxAutoReviewBytes = 1024 * 1024
)

type persistedAutoReviewItem struct {
	HomeKey string   `json:"home_key"`
	Name    string   `json:"name"`
	Source  string   `json:"source"`
	Reason  string   `json:"reason"`
	Flags   []string `json:"flags"`
	Href    string   `json:"href"`
}

func (s *Server) readPersistedAutoReview() ([]persistedAutoReviewItem, time.Time) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.StateDir == "" {
		return nil, time.Time{}
	}
	reviewPath := filepath.Join(s.state.Writer.StateDir, autoReviewFileName)
	raw, err := safefs.ReadBoundedRegular(reviewPath, maxAutoReviewBytes)
	if err != nil {
		return nil, time.Time{}
	}
	var items []persistedAutoReviewItem
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return nil, time.Time{}
	}
	var modTime time.Time
	if info, sErr := os.Lstat(reviewPath); sErr == nil && info.Mode().IsRegular() {
		modTime = info.ModTime().UTC()
	}
	return items, modTime
}

func (s *Server) overviewHeldUpdates(snap *hubapi.Snapshot) []webviews.HeldUpdate {
	if snap == nil || snap.Catalog == nil {
		return nil
	}
	liveSkills := make(map[string]catalog.Skill, len(snap.Catalog.Skills))
	for _, sk := range snap.Catalog.Skills {
		liveSkills[skillHomeKey(sk.Home)+"/"+sk.Name.String()] = sk
	}
	seen := make(map[string]struct{})
	var out []webviews.HeldUpdate

	if items, _ := s.readPersistedAutoReview(); len(items) > 0 {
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
			href := fmt.Sprintf("/skills/%s/%s/update", skillHomeKey(sk.Home), sk.Name.String())
			out = append(out, webviews.HeldUpdate{
				Name:   it.Name,
				Href:   href,
				Reason: it.Reason,
				Source: normalizeGitHubSourceDisplay(it.Source),
				Flags:  it.Flags,
			})
		}
	}

	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		order := append([]string(nil), s.skillUpdates.order...)
		rows := make(map[string]skillUpdateEntry, len(s.skillUpdates.rows))
		for k, v := range s.skillUpdates.rows {
			rows[k] = v
		}
		s.skillUpdates.mu.Unlock()
		if len(order) == 0 && len(rows) > 0 {
			for k := range rows {
				order = append(order, k)
			}
			sort.Strings(order)
		}
		for _, k := range order {
			if _, dup := seen[k]; dup {
				continue
			}
			entry := rows[k]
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
			if !snap.Catalog.Placements.AutoUpdatesSkill(sc, sk.Name) {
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
			out = append(out, webviews.HeldUpdate{
				Name:   entry.Name.String(),
				Href:   fmt.Sprintf("/skills/%s/%s/update", entry.HomeKey, entry.Name.String()),
				Reason: reason,
				Source: entry.Source,
				Flags:  entry.Flags,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Href < out[j].Href
	})
	return out
}

func homeDoneFlash(q map[string][]string) string {
	done := ""
	if vals := q["done"]; len(vals) > 0 {
		done = vals[0]
	}
	switch done {
	case "script":
		return "Its script is in Mixtape now, so the next update carries it to your machines."
	case "machine":
		return "From the next update it runs on this machine only."
	case "imported":
		return "Imported into Mixtape."
	case "proposal":
		return "It's in Mixtape now, and reaches your machines with the next update."
	}
	return ""
}

func buildProposalHomeNotices(waiting []hubapi.StoredProposal) []webviews.Notice {
	waiting = dedupePendingProposals(waiting)
	if len(waiting) == 0 {
		return nil
	}
	var out []webviews.Notice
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
		out = append(out, webviews.Notice{
			Text:     text,
			Href:     "/hooks#hook-proposals",
			Action:   "Review",
			Category: webviews.NoticeCategoryIncoming,
		})
	} else if len(agentHooks) > 1 {
		out = append(out, webviews.Notice{
			Text:     fmt.Sprintf("%d hook proposals wait for approval", len(agentHooks)),
			Href:     "/hooks#hook-proposals",
			Action:   "Review",
			Category: webviews.NoticeCategoryIncoming,
		})
	}
	sort.Strings(machines)
	for _, machine := range machines {
		b, ok := byMachine[machine]
		if !ok || b == nil {
			continue
		}
		if b.notes > 0 {
			text := fmt.Sprintf("%d notes from %s wait to come in", b.notes, machine)
			if b.notes == 1 {
				text = fmt.Sprintf("1 note from %s waits to come in", machine)
			}
			out = append(out, webviews.Notice{
				Text:     text,
				Href:     "/memory#from-machines",
				Action:   "Review",
				Category: webviews.NoticeCategoryIncoming,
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
			href := "/proposals"
			if len(b.others) == 1 {
				switch onlyKind {
				case "hook":
					href = "/hooks#hook-proposals"
				case "skill":
					href = "/skills#skill-proposals"
				case "subagent":
					href = "/subagents#subagent-proposals"
				case "instruction":
					href = "/instructions#instruction-proposals"
				}
			}
			out = append(out, webviews.Notice{
				Text:     fmt.Sprintf("%s from %s %s to come in", what, machine, verb),
				Href:     href,
				Action:   "Review",
				Category: webviews.NoticeCategoryIncoming,
			})
		}
	}
	return out
}

func (s *Server) unsentChangeCount() int {
	if s.state == nil || s.state.Writer == nil {
		return 0
	}
	wr := s.state.Writer
	latest := wr.Releases.Latest()
	if latest == nil {
		return 1
	}

	roots := make([]string, 0, 2)
	if s.state.Sources.Knowledge != "" {
		roots = append(roots, s.state.Sources.Knowledge)
	}
	if s.state.Sources.PublicSkills != "" {
		roots = append(roots, s.state.Sources.PublicSkills)
	}
	var gen uint64
	if s.state.Slices != nil {
		gen = s.state.Slices.Generation.Load()
	}
	key := unsentCountKey{
		generation: gen,
		latestNum:  latest.Number,
		repoFP:     store.RepoMetaFingerprint(roots),
	}
	s.unsentMu.Lock()
	if s.unsentSet && s.unsentKey == key && time.Since(s.unsentAt) < hubapi.MemoMaxAge {
		cached := s.unsentVal
		s.unsentMu.Unlock()
		return cached
	}
	s.unsentMu.Unlock()

	manifest, _, err := hubapi.BuildManifest(s.state.Sources, wr.Repo, latest.Number+1, wr.Origin, wr.Signer.OwnerKeys(), nowUnix())
	if err != nil {
		return 0
	}
	if rev := wr.Delegation.RevokedBefore(); rev != nil {
		v := *rev
		manifest.DelegationsNotBefore = &v
	}
	rawPrev, decErr := mcrypto.DecodeBase64URL(latest.Manifest)
	if decErr != nil {
		return 1
	}
	var prevM mcrypto.Manifest
	if json.Unmarshal(rawPrev, &prevM) != nil {
		return 1
	}
	total := 0
	prevByKind := make(map[string]string, len(prevM.Sources))
	for _, src := range prevM.Sources {
		prevByKind[src.ID.Kind] = src.Commit
	}
	for _, src := range manifest.Sources {
		prevCommit := prevByKind[src.ID.Kind]
		if prevCommit == src.Commit {
			continue
		}
		var repoRoot string
		switch src.ID.Kind {
		case "knowledge":
			repoRoot = s.state.Sources.Knowledge
		case "public-skills":
			repoRoot = s.state.Sources.PublicSkills
		}
		if repoRoot != "" && prevCommit != "" {
			if repo, rErr := wr.Repo(repoRoot); rErr == nil {
				if commits, cErr := repo.CommitsBetween(prevCommit, src.Commit); cErr == nil && len(commits) > 0 {
					total += len(commits)
					continue
				}
			}
		}
		total++
	}
	s.unsentMu.Lock()
	s.unsentSet = true
	s.unsentKey = key
	s.unsentVal = total
	s.unsentAt = time.Now()
	s.unsentMu.Unlock()
	return total
}

func countedHomeItems(skills, notes, hooks int) string {
	var parts []string
	if skills > 0 {
		parts = append(parts, webviews.Plural(skills, "skill", "skills"))
	}
	if notes > 0 {
		parts = append(parts, webviews.Plural(notes, "note", "notes"))
	}
	if hooks > 0 {
		parts = append(parts, webviews.Plural(hooks, "hook", "hooks"))
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
}

func (s *Server) handleLibraryRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/skills", http.StatusSeeOther)
}

func (s *Server) handleReleasesMoved(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/settings#updates", http.StatusSeeOther)
}

func (s *Server) handleDesktopThisMachine(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/_desktop/this-machine", "This machine", frame)
	ua := r.Header.Get("User-Agent")
	inDesktop := false
	if idxD := strings.Index(ua, "MixtapeDesktop/"); idxD >= 0 {
		rest := ua[idxD+len("MixtapeDesktop/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		if v, pErr := strconv.Atoi(strings.TrimSpace(rest)); pErr == nil && v >= 2 {
			inDesktop = true
		}
	}
	s.renderPage(w, "desktop_this_machine.html", webviews.DesktopThisMachinePage{
		Page:         page,
		InDesktopApp: inDesktop,
	})
}

func (s *Server) handleFlagDismiss(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawKey := form.Get("key")
	if rawKey == "" {
		rawKey = form.Get("target")
	}
	target, valid := hubapi.ParseAckTarget(rawKey)
	if !valid {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown flag target.")
		return
	}
	digest, okDigest := hubapi.DigestTarget(s.state.Sources, target)
	if !okDigest {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Item not found.")
		return
	}
	if err := s.state.Writer.FlagAcks.Dismiss(target.Key(), digest, nowUnix()); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	next := form.Get("back")
	if next == "" {
		next = target.DefaultHref()
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleFlagRestore(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawKey := form.Get("key")
	if rawKey == "" {
		rawKey = form.Get("target")
	}
	target, valid := hubapi.ParseAckTarget(rawKey)
	if !valid {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown flag target.")
		return
	}
	if _, err := s.state.Writer.FlagAcks.Restore(target.Key()); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	next := form.Get("back")
	if next == "" {
		next = target.DefaultHref()
	}
	s.finishSave(w, r, next)
}

func (s *Server) handlePreviewMarkdown(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	text := form.Get("text")
	if int64(len(text)) > maxMarkdownBytes {
		writePlain(w, http.StatusRequestEntityTooLarge, "Markdown preview is too large.\n")
		return
	}
	memNames := make(map[string]struct{})
	if cat, cErr := s.state.Catalog(); cErr == nil && cat != nil {
		for _, n := range cat.Memory {
			memNames[n.Name] = struct{}{}
		}
	}
	webauth.MarkNoCompress(w)
	rendered := string(webviews.RenderPreviewMarkdown(text, memNames))
	if strings.TrimSpace(rendered) == "" {
		rendered = `<p class="empty">Nothing to preview yet.</p>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, []byte(rendered)))
}

// ---------------------------------------------------------------- Delegation & Send (passkey.js compatible)

func (s *Server) handleDelegationStart(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	ceremonyID, challenge, expiresAt, err := wr.Delegation.StartCeremony(wr.Origin, sessKey, nowUnix(), nil)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"flow":             ceremonyID,
		"pending":          ceremonyID,
		"challenge":        signer.B64URL(challenge[:]),
		"rpId":             wr.RPID(),
		"allowCredentials": allowCredentialsFor(wr),
		"userVerification": "required",
		"timeout":          120_000,
		"expires_at":       expiresAt,
	})
}

type delegationFinishBody struct {
	Flow       string            `json:"flow"`
	Pending    string            `json:"pending"`
	Credential mcrypto.Assertion `json:"credential"`
}

func (s *Server) handleDelegationFinish(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	var req delegationFinishBody
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid delegation completion payload.")
		return
	}
	ceremonyID := req.Pending
	if ceremonyID == "" {
		ceremonyID = req.Flow
	}
	res, err := wr.Delegation.FinishCeremony(ceremonyID, sessKey, req.Credential, wr.Origin, wr.Signer, nowUnix(), true)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	hubapi.NudgeSync(s.state)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"active":       res.Activated,
		"expires_at":   res.ExpiresAt,
		"post_quantum": wr.Delegation.Status(nowUnix()).PostQuantum,
	})
}

func (s *Server) handleDelegationRevoke(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	csrf := csrfHeader(r.Header)
	if csrf == "" {
		if form, err := readBoundedForm(r, maxSmallJSONBytes); err == nil {
			csrf = form.Get("csrf")
		}
	}
	if !wr.Authorised(r.Header, csrf) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	if err := wr.Delegation.Pause(); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	if wantsJSON(r.Header) || r.URL.Path == "/delegation/revoke" {
		writeJSON(w, http.StatusOK, map[string]any{"paused": true, "active": false})
		return
	}
	http.Redirect(w, r, "/settings#sync", http.StatusSeeOther)
}

type sendStartBody struct {
	Next    string `json:"next"`
	Back    string `json:"back"`
	Pending string `json:"pending"`
}

func (s *Server) buildPendingSend(sessKey, next, back string) (*pendingSendReview, error) {
	wr := s.state.Writer
	nums := wr.Releases.Numbers()
	var nextNum uint64 = 1
	var prevManifest *catalog.Manifest
	if len(nums) > 0 {
		nextNum = nums[len(nums)-1] + 1
		if latest := wr.Releases.Latest(); latest != nil {
			if m, okM := hubapi.DecodeCatalogManifest(latest); okM {
				prevManifest = &m
			}
		}
	}
	manifest, skipped, err := hubapi.BuildManifest(s.state.Sources, wr.Repo, nextNum, wr.Origin, wr.Signer.OwnerKeys(), nowUnix())
	if err != nil {
		return nil, err
	}
	var notes []string
	if s.state.Sources.PublicSkills != "" {
		if pubRepo, pErr := wr.Repo(s.state.Sources.PublicSkills); pErr == nil {
			if info, iErr := pubRepo.RemoteInfo(); iErr == nil && info.URL != "" && info.Ahead != nil && *info.Ahead > 0 {
				notes = append(notes, "Public skills reach your machines after you push them.")
			}
		}
	}
	for _, sk := range skipped {
		notes = append(notes, fmt.Sprintf("%s %s.", sk.Source, sk.Reason))
	}
	if rev := wr.Delegation.RevokedBefore(); rev != nil {
		v := *rev
		manifest.DelegationsNotBefore = &v
	}
	distDir := filepath.Join(wr.StateDir, "dist")
	if builds := hubapi.ClientBuilds(distDir); len(builds) > 0 {
		manifest.ClientBuilds = builds
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	var catManifest catalog.Manifest
	ignoreErr(json.Unmarshal(manifestBytes, &catManifest))
	review := store.ReviewUpdate(s.state.Sources, prevManifest, catManifest)
	nonRunnableHooks, extraHooks := s.inspectPendingHooksAndPlugins(prevManifest, catManifest, review)
	summary := fmt.Sprintf("Update %d", nextNum)
	if line := review.Others.Line(); line != "" {
		summary = fmt.Sprintf("Update %d · %s", nextNum, line)
	}
	id := webauth.Token()
	now := webauth.Now()
	pr := &pendingSendReview{
		id:               id,
		number:           nextNum,
		manifestBytes:    manifestBytes,
		review:           review,
		extraHooks:       extraHooks,
		nonRunnableHooks: nonRunnableHooks,
		next:             webauth.SafeNext(next),
		back:             webauth.SafeNext(back),
		sessionKey:       sessKey,
		summary:          summary,
		note:             strings.Join(notes, " "),
		createdAt:        now,
	}
	s.pendingMu.Lock()
	for k, v := range s.sendReview {
		if now.Sub(v.createdAt) > 10*time.Minute {
			delete(s.sendReview, k)
		}
	}
	s.sendReview[id] = pr
	s.pendingMu.Unlock()
	return pr, nil
}

func isAgentStartedSkillFile(rel string) bool {
	low := strings.ToLower(rel)
	base := filepath.Base(low)
	if base == ".mcp.json" || base == "mcp.json" || base == "plugin.json" || base == "hooks.json" {
		return true
	}
	return strings.HasPrefix(low, ".claude-plugin/") ||
		strings.Contains(low, "/.claude-plugin/") ||
		strings.HasPrefix(low, "hooks/") ||
		strings.Contains(low, "/hooks/")
}

func (s *Server) inspectPendingHooksAndPlugins(prevManifest *catalog.Manifest, nextManifest catalog.Manifest, review store.Review) (map[string]bool, []webviews.ReviewHookRow) {
	wr := s.state.Writer
	if wr == nil {
		return nil, nil
	}
	nonRunnable := make(map[string]bool)
	var extraHooks []webviews.ReviewHookRow

	prevCommits := make(map[string]string)
	if prevManifest != nil {
		for _, src := range prevManifest.Sources {
			prevCommits[src.ID.Key()] = string(src.Commit)
		}
	}

	for _, src := range nextManifest.Sources {
		var repoRoot, skillPrefix string
		switch src.ID.Kind {
		case kernel.SourceKindKnowledge:
			repoRoot = s.state.Sources.Knowledge
			skillPrefix = "skills/"
		case kernel.SourceKindPublicSkills:
			repoRoot = s.state.Sources.PublicSkills
			skillPrefix = ""
		case kernel.SourceKindProject:
			continue
		default:
			continue
		}
		if repoRoot == "" || src.Commit == "" {
			continue
		}
		repo, rErr := wr.Repo(repoRoot)
		if rErr != nil {
			continue
		}
		prevCommit := prevCommits[src.ID.Key()]
		commitStr := string(src.Commit)

		// 1. Check non-executable scripts for hooks in Knowledge.
		if src.ID.Kind == kernel.SourceKindKnowledge {
			for _, hc := range review.Hooks {
				dir := ""
				switch {
				case strings.HasPrefix(hc.Place, "hooks/"):
					dir = hc.Place
				case hc.Place == "" && hc.Name != "":
					dir = "hooks/" + hc.Name
				default:
					continue
				}
				runFile := "run.sh"
				if tomlBytes, okToml, fErr := repo.FileAt(commitStr, dir+"/hook.toml", 64*1024); fErr == nil && okToml {
					if parsed, pErr := store.ParseHookManifest(string(tomlBytes)); pErr == nil && parsed.Run != "" {
						runFile = parsed.Run
					}
				}
				if mode, okMode, mErr := repo.ModeAt(commitStr, dir+"/"+runFile); mErr == nil && okMode && mode == "100644" {
					if hc.Name != "" {
						nonRunnable[hc.Name] = true
					}
					if hc.Place != "" {
						nonRunnable[hc.Place] = true
					}
				}
			}
		}

		// 2. Check added/changed skills for agent-started plugin/MCP files (e.g. .mcp.json, .claude-plugin/plugin.json).
		if prevCommit == commitStr {
			continue
		}
		candidateSkills := make(map[string]bool)
		if prevCommit != "" {
			if changed, cErr := repo.ChangedPaths(prevCommit, commitStr); cErr == nil {
				for _, ch := range changed {
					rel := ch.Path
					if skillPrefix != "" {
						if !strings.HasPrefix(rel, skillPrefix) {
							continue
						}
						rel = strings.TrimPrefix(rel, skillPrefix)
					}
					if name, rest, has := strings.Cut(rel, "/"); has && name != "" && isAgentStartedSkillFile(rest) {
						candidateSkills[name] = true
					}
				}
			}
		} else {
			if entries, eErr := repo.TreeEntries(commitStr, strings.TrimSuffix(skillPrefix, "/")); eErr == nil {
				for _, ent := range entries {
					rel := ent.Path
					if skillPrefix != "" {
						rel = strings.TrimPrefix(rel, skillPrefix)
					}
					if name, rest, has := strings.Cut(rel, "/"); has && name != "" && isAgentStartedSkillFile(rest) {
						candidateSkills[name] = true
					}
				}
			}
		}
		if len(candidateSkills) == 0 {
			continue
		}
		names := make([]string, 0, len(candidateSkills))
		for n := range candidateSkills {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, name := range names {
			dir := skillPrefix + name
			entries, eErr := repo.TreeEntries(commitStr, dir)
			if eErr != nil {
				continue
			}
			var files []webviews.ReviewFileView
			for _, ent := range entries {
				rel := strings.TrimPrefix(ent.Path, dir+"/")
				if !isAgentStartedSkillFile(rel) {
					continue
				}
				raw, okF, fErr := repo.FileAt(commitStr, ent.Path, 64*1024)
				if fErr != nil || !okF {
					continue
				}
				files = append(files, webviews.ReviewFileView{
					Name: rel,
					Text: string(raw),
				})
			}
			if len(files) == 0 {
				continue
			}
			extraHooks = append(extraHooks, webviews.ReviewHookRow{
				New:   true,
				Name:  name,
				Place: "in the skill " + name,
				When:  "Starts with your agents",
				Link:  "It holds files an agent would start by itself, so your machines won't install this skill.",
				Files: files,
			})
		}
	}
	return nonRunnable, extraHooks
}

func (s *Server) handleSendStart(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	var req sendStartBody
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		req = sendStartBody{}
	}
	now := webauth.Now()
	var pr *pendingSendReview
	if req.Pending != "" {
		s.pendingMu.Lock()
		existing, found := s.sendReview[req.Pending]
		var valid, needsReview bool
		var existingID string
		if found && existing != nil && now.Sub(existing.createdAt) <= 10*time.Minute && webauth.SameSecret(existing.sessionKey, sessKey) {
			valid = true
			needsReview = existing.needsLook() && !existing.shown
			existingID = existing.id
			pr = existing
		}
		s.pendingMu.Unlock()
		if !valid || pr == nil {
			writeJSONError(w, http.StatusForbidden, "That request expired. Send again.")
			return
		}
		if needsReview {
			writeJSONNoCompress(w, http.StatusOK, map[string]any{
				"review": "/send/review/" + existingID,
			})
			return
		}
	} else {
		var err error
		pr, err = s.buildPendingSend(sessKey, req.Next, req.Back)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if latest := wr.Releases.Latest(); latest != nil {
			var prevM, nextM mcrypto.Manifest
			if rawPrev, decErr := mcrypto.DecodeBase64URL(latest.Manifest); decErr == nil &&
				json.Unmarshal(rawPrev, &prevM) == nil &&
				json.Unmarshal(pr.manifestBytes, &nextM) == nil &&
				hubapi.ManifestEqualContent(prevM, nextM) {
				s.pendingMu.Lock()
				delete(s.sendReview, pr.id)
				s.pendingMu.Unlock()
				resp := map[string]any{
					"nothing": true,
					"next":    pr.next,
					"message": "Your machines already have everything.",
				}
				if pr.note != "" {
					resp["note"] = pr.note
				}
				writeJSONNoCompress(w, http.StatusOK, resp)
				return
			}
		}
		if pr.needsLook() {
			writeJSONNoCompress(w, http.StatusOK, map[string]any{
				"review": "/send/review/" + pr.id,
			})
			return
		}
	}
	digest := sha256.Sum256(pr.manifestBytes)
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"id":               pr.id,
		"pending":          pr.id,
		"number":           pr.number,
		"challenge":        signer.B64URL(digest[:]),
		"rpId":             wr.RPID(),
		"allowCredentials": allowCredentialsFor(wr),
		"userVerification": "required",
		"timeout":          120_000,
		"summary":          pr.summary,
		"note":             pr.note,
		"next":             pr.next,
	})
}

type sendFinishBody struct {
	ID         string            `json:"id"`
	Pending    string            `json:"pending"`
	Next       string            `json:"next"`
	Credential mcrypto.Assertion `json:"credential"`
	Signature  mcrypto.Assertion `json:"signature"`
}

func (s *Server) handleSendFinish(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	var req sendFinishBody
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid send completion payload.")
		return
	}
	id := req.Pending
	if id == "" {
		id = req.ID
	}
	now := webauth.Now()
	s.pendingMu.Lock()
	pr, found := s.sendReview[id]
	var valid, unshownReview bool
	if found && pr != nil && now.Sub(pr.createdAt) <= 10*time.Minute && webauth.SameSecret(pr.sessionKey, sessKey) {
		valid = true
		unshownReview = pr.needsLook() && !pr.shown
		if !unshownReview {
			delete(s.sendReview, id)
		}
	}
	s.pendingMu.Unlock()
	if !valid || pr == nil {
		writeJSONError(w, http.StatusForbidden, "That request expired. Send again.")
		return
	}
	if unshownReview {
		writeJSONError(w, http.StatusForbidden, "Review the changes before sending.")
		return
	}
	sig := req.Credential
	if sig.Signature == "" {
		sig = req.Signature
	}
	signed := mcrypto.SignedRelease{
		Number:    pr.number,
		Manifest:  mcrypto.EncodeBase64URL(pr.manifestBytes),
		Signature: &sig,
	}
	verified, err := signer.VerifyRelease(signed, wr.Signer.OwnerKeys(), wr.Origin, wr.RPID())
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "That signature didn't check out, so nothing was sent.")
		return
	}
	if repo, rErr := wr.Repo(s.state.Sources.Knowledge); rErr == nil {
		if info, iErr := repo.RemoteInfo(); iErr == nil && info.URL != "" {
			var parsedManifest mcrypto.Manifest
			pinnedCommit := ""
			if json.Unmarshal(pr.manifestBytes, &parsedManifest) == nil {
				for _, src := range parsedManifest.Sources {
					if src.ID.Kind == "knowledge" && src.Commit != "" {
						pinnedCommit = src.Commit
						break
					}
				}
			}
			var pErr error
			if pinnedCommit != "" {
				pErr = repo.PushCommit(pinnedCommit)
			} else {
				pErr = repo.Push()
			}
			if pErr != nil {
				writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("Update %d couldn't be pushed: %v", pr.number, pErr))
				return
			}
		}
	}
	if err := wr.Releases.Save(verified); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	fmt.Fprintf(os.Stderr, "mixtape-hub: update %d signed and sent\n", pr.number)
	s.state.Invalidate()
	s.state.LoadGateway(r.Context())
	next := req.Next
	if next == "" {
		next = pr.next
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"number": pr.number,
		"next":   webauth.SafeNext(next),
	})
}

func (s *Server) handleSendReviewBuild(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	pr, err := s.buildPendingSend(sessKey, form.Get("next"), form.Get("back"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	http.Redirect(w, r, "/send/review/"+pr.id, http.StatusSeeOther)
}

func romanNum(n int) string {
	numerals := []string{"", "I", "II", "III", "IV", "V", "VI", "VII", "VIII"}
	if n > 0 && n < len(numerals) {
		return numerals[n]
	}
	return fmt.Sprintf("%d", n)
}

func (s *Server) handleSendReviewPage(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerPage(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	now := webauth.Now()
	s.pendingMu.Lock()
	pr, found := s.sendReview[id]
	valid := false
	if found && pr != nil && now.Sub(pr.createdAt) <= 10*time.Minute && webauth.SameSecret(pr.sessionKey, sessKey) {
		valid = true
		pr.shown = true
	}
	s.pendingMu.Unlock()
	if !valid || pr == nil {
		http.Redirect(w, r, "/settings#updates", http.StatusSeeOther)
		return
	}
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Check before sending", frame)
	page.BackHref = pr.back
	digest := sha256.Sum256(pr.manifestBytes)
	trusted := make([]string, 0)
	for _, k := range s.state.Writer.Signer.Keys() {
		trusted = append(trusted, k.Name)
	}
	sort.Strings(trusted)

	secNum := 0
	nextSec := func() string {
		secNum++
		return romanNum(secNum)
	}

	var keys []webviews.ReviewKeyRow
	for _, kc := range pr.review.Keys {
		keys = append(keys, webviews.ReviewKeyRow{
			Added: kc.Kind == "added",
			Text:  kc.Text,
		})
	}
	if len(keys) > 0 {
		_ = nextSec()
	}

	var builds []webviews.ReviewBuildRow
	var buildsNum string
	for _, bc := range pr.review.Builds {
		builds = append(builds, webviews.ReviewBuildRow{
			Target: bc.Target,
			Text:   bc.Text(),
		})
	}
	if len(builds) > 0 {
		buildsNum = nextSec()
	}

	var hooks []webviews.ReviewHookRow
	var hooksNum string
	for _, hc := range pr.review.Hooks {
		var files []webviews.ReviewFileView
		for _, f := range hc.Files {
			files = append(files, webviews.ReviewFileView{Name: f.Name, Text: f.Text, Note: f.Note})
		}
		var diff []webviews.DiffLine
		for _, dl := range hc.Diff {
			diff = append(diff, webviews.DiffLine{Class: dl.Class, Text: dl.Text})
		}
		hooks = append(hooks, webviews.ReviewHookRow{
			New:         hc.New,
			Name:        hc.Name,
			Place:       hc.Place,
			When:        hc.When,
			Link:        hc.Link,
			NotRunnable: pr.nonRunnableHooks[hc.Name] || pr.nonRunnableHooks[hc.Place],
			Files:       files,
			Diff:        diff,
		})
	}
	hooks = append(hooks, pr.extraHooks...)
	if len(hooks) > 0 {
		hooksNum = nextSec()
	}

	var mcpRows []webviews.ReviewMCPRow
	var mcpNum string
	for _, mc := range pr.review.MCP {
		var diff []webviews.DiffLine
		for _, dl := range mc.Diff {
			diff = append(diff, webviews.DiffLine{Class: dl.Class, Text: dl.Text})
		}
		var flag string
		if mc.Kind == "hub" {
			flag = "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine."
		}
		var facts []webviews.FactPair
		if mc.Action == "added" && (mc.Kind == "remote" || mc.Kind == "hub") {
			if mc.Kind == "hub" {
				facts = append(facts, webviews.FactPair{Key: "Kind", Value: "hub: runs on the hub, reached through its gateway"})
			} else {
				facts = append(facts, webviews.FactPair{Key: "Kind", Value: "remote: reached through the hub's gateway"})
			}
			for _, dl := range mc.Diff {
				line := strings.TrimPrefix(dl.Text, "+")
				if k, v, hasEq := strings.Cut(line, " = "); hasEq {
					k = strings.TrimSpace(k)
					v = strings.TrimSpace(v)
					switch k {
					case "url":
						facts = append(facts, webviews.FactPair{Key: "URL", Value: fmt.Sprintf("%q", v)})
					case "command":
						facts = append(facts, webviews.FactPair{Key: "Runs", Value: v})
					case "key":
						facts = append(facts, webviews.FactPair{Key: "Key", Value: v + " from the hub's keystore, sent as Authorization: Bearer"})
					}
				}
			}
			facts = append(facts, webviews.FactPair{Key: "Agents get", Value: "Gateway address and token file (Claude Code, OpenCode, Pi); never a key"})
			diff = nil
		}
		mcpRows = append(mcpRows, webviews.ReviewMCPRow{
			New:         mc.Action == "added",
			Name:        mc.Name,
			Description: mc.Summary,
			Flag:        flag,
			Facts:       facts,
			Diff:        diff,
		})
	}
	if len(mcpRows) > 0 {
		mcpNum = nextSec()
	}

	var flagged []webviews.ReviewFlaggedFile
	var flaggedNum string
	for _, ff := range pr.review.Flagged {
		flagged = append(flagged, webviews.ReviewFlaggedFile{
			Name: ff.Path,
			Risk: webviews.RiskOf(ff.Flags),
		})
	}
	if len(flagged) > 0 {
		flaggedNum = nextSec()
	}

	var others *webviews.OthersView
	if line := pr.review.Others.Line(); line != "" {
		others = &webviews.OthersView{Line: line}
	}

	s.renderPage(w, "send_review.html", webviews.SendReviewPage{
		Page:       page,
		ID:         pr.id,
		Next:       pr.next,
		Back:       pr.back,
		Code:       fmt.Sprintf("%x", digest[:4]),
		Keys:       keys,
		Trusted:    trusted,
		Builds:     builds,
		BuildsNum:  buildsNum,
		Hooks:      hooks,
		HooksNum:   hooksNum,
		ShowHooks:  len(hooks) > 0,
		MCP:        mcpRows,
		MCPNum:     mcpNum,
		Flagged:    flagged,
		FlaggedNum: flaggedNum,
		Others:     others,
	})
}

func (s *Server) handleSendCheckPage(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Check update", frame)
	s.renderPage(w, "send_check.html", webviews.SendCheckPage{Page: page})
}
