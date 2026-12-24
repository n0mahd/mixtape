package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func stripInlineMarkdown(s string) string {
	return webviews.StripInlineMarkdown(s)
}

const (
	// BoardEmbedBaseHeader is the optional exact-match request header accepted on
	// GET /board?embed=1 when proxied same-origin by the local T3 Code overlay.
	BoardEmbedBaseHeader = "X-Mixtape-Embed-Base"

	// BoardOverlayMachineHeader identifies the requesting local machine when
	// proxying GET /board?embed=1 from the local T3 Code overlay.
	BoardOverlayMachineHeader = "X-Mixtape-Overlay-Machine"

	// BoardOverlayClientHeader identifies the requesting paired client_id when
	// proxying GET /board?embed=1 from the local T3 Code overlay.
	BoardOverlayClientHeader = "X-Mixtape-Overlay-Client"
)

func (s *Server) boardCanonicalMachineForClientID(clientID string) string {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" || s.state == nil || s.state.Writer == nil || s.state.Writer.Clients == nil {
		return ""
	}
	clients := s.state.Writer.Clients.List()
	for _, cl := range clients {
		if cl.ID == clientID {
			return hubapi.CanonicalMachineID(clients, cl)
		}
	}
	return ""
}

func (s *Server) desktopBoardMachineID(h http.Header) string {
	ua := h.Get("User-Agent")
	idxD := strings.Index(ua, "MixtapeDesktop/")
	if idxD < 0 {
		return ""
	}
	rest := ua[idxD+len("MixtapeDesktop/"):]
	if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
		rest = rest[:sp]
	}
	v, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil || v < 2 {
		return ""
	}
	idxC := strings.Index(ua, "MixtapeClient/")
	if idxC < 0 {
		return ""
	}
	cRest := ua[idxC+len("MixtapeClient/"):]
	if sp := strings.IndexAny(cRest, " \t;"); sp >= 0 {
		cRest = cRest[:sp]
	}
	return s.boardCanonicalMachineForClientID(cRest)
}

func (s *Server) boardThisMachineID(h http.Header, boardEmbed bool) string {
	if mid := s.desktopBoardMachineID(h); mid != "" {
		return mid
	}
	if !boardEmbed {
		return ""
	}
	if cid := strings.TrimSpace(h.Get(BoardOverlayClientHeader)); cid != "" {
		if mid := s.boardCanonicalMachineForClientID(cid); mid != "" {
			return mid
		}
	}
	rawMachine := strings.TrimSpace(h.Get(BoardOverlayMachineHeader))
	if rawMachine == "" || !board.IsValidMachineID(rawMachine) {
		return ""
	}
	if mid := s.boardCanonicalMachineForClientID(rawMachine); mid != "" {
		return mid
	}
	return rawMachine
}

func (s *Server) renderBoardMarkdownCached(text string) template.HTML {
	if s.boardMarkdown != nil {
		return s.boardMarkdown.renderText(text)
	}
	return webviews.RenderBoardMarkdown(text)
}

func (s *Server) hydrateBoardContext(machineID string, ctxRef *board.ThreadContextRef, fallbackText string) webviews.HydratedBoardContext {
	if s.state.Board != nil && ctxRef != nil && board.IsValidSHA256Hex(ctxRef.SHA256) {
		if s.boardMarkdown != nil {
			if cached, ok := s.boardMarkdown.getContext(machineID, ctxRef.SHA256); ok {
				return renderCachedBoardContext(cached)
			}
		}
		ctx, err := s.state.Board.ReadContext(machineID, ctxRef.SHA256)
		if err == nil && ctx != nil && len(ctx.Messages) > 0 {
			cached := buildCachedBoardContext(ctx)
			if s.boardMarkdown != nil {
				s.boardMarkdown.putContext(machineID, ctxRef.SHA256, cached)
			}
			return renderCachedBoardContext(cached)
		}
	}
	return webviews.HydratedBoardContext{
		LatestHTML: s.renderBoardMarkdownCached(fallbackText),
	}
}

func (s *Server) buildBoardPreviewsWithBase(base, machineID string, refs []board.PreviewRef) []webviews.BoardPreviewCard {
	if s.state.Board == nil || len(refs) == 0 {
		return nil
	}
	var out []webviews.BoardPreviewCard
	for _, prev := range refs {
		fn, ok := prev.Filename()
		if !ok || !s.state.Board.HasPreview(machineID, fn) {
			continue
		}
		isHTML := prev.Kind == board.PreviewHTMLRender
		kindLbl := "Visual Preview"
		if isHTML {
			kindLbl = "HTML Render"
		}
		title := prev.Title
		if title == "" {
			title = "Preview"
		}
		out = append(out, webviews.BoardPreviewCard{
			KindLabel: kindLbl,
			Title:     title,
			URL:       webviews.Route(base, fmt.Sprintf("/board/preview/%s/%s", machineID, fn)),
			IsHTML:    isHTML,
		})
	}
	return out
}

// ---------------------------------------------------------------- Live Work Board

func isBoardEmbedRequest(r *http.Request) bool {
	embedParam := strings.TrimSpace(r.URL.Query().Get("embed"))
	return embedParam == "1" || strings.EqualFold(embedParam, "true")
}

func (s *Server) handleBoardPage(w http.ResponseWriter, r *http.Request) {
	markFramesSelf(w)
	if isBoardEmbedRequest(r) ||
		strings.TrimSpace(r.Header.Get(BoardEmbedBaseHeader)) != "" ||
		strings.TrimSpace(r.Header.Get(BoardOverlayMachineHeader)) != "" ||
		strings.TrimSpace(r.Header.Get(BoardOverlayClientHeader)) != "" {
		s.handleBoardPageInner(w, r)
		return
	}
	s.serveCachedPage(w, r, "/board", "", s.handleBoardPageInner)
}

func (s *Server) handleBoardPageInner(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePageForRequest(r, "/board", "Work Board", frame)

	q := r.URL.Query()
	requestedNeed := strings.TrimSpace(q.Get("need"))
	openReaderKey := strings.TrimSpace(q.Get("reader"))
	if requestedNeed != "" || openReaderKey != "" {
		markHTMLNoCache(r.Context())
	}

	boardEmbed := isBoardEmbedRequest(r)
	embedTheme := ""
	hubBoardOrigin := ""
	if boardEmbed {
		markHTMLNoCache(r.Context())
		embedTheme = webviews.NormalizeEmbedTheme(q.Get("theme"))
		if r.Header.Get(BoardEmbedBaseHeader) == webviews.OverlayHubBoardBase {
			page.Base = webviews.NormalizeBase(webviews.OverlayHubBoardBase)
		}
		if s.state != nil && s.state.Writer != nil {
			hubBoardOrigin = webviews.NormalizeHubOrigin(s.state.Writer.Origin)
		}
	}

	var (
		reports       []board.MachineReport
		recentResults []board.ActionResult
	)
	if s.state.Board != nil {
		reports = s.state.Board.ListReports()
		recentResults = s.state.Board.ListRecentResults(20)
	}

	previewBase := page.Base
	boardPage := webviews.BuildBoardPage(webviews.BuildBoardPageInput{
		Page:            page,
		Reports:         reports,
		RecentResults:   recentResults,
		ActiveTab:       q.Get("tab"),
		SelectedProject: q.Get("project"),
		SelectedMachine: q.Get("machine"),
		SelectedFeature: q.Get("feature"),
		RequestedNeed:   requestedNeed,
		OpenReaderKey:   openReaderKey,
		ThisMachineID:   s.boardThisMachineID(r.Header, boardEmbed),
		BoardEmbed:      boardEmbed,
		EmbedTheme:      embedTheme,
		HubBoardOrigin:  hubBoardOrigin,
		Now:             time.Now().UTC(),
		RenderMarkdown:  s.renderBoardMarkdownCached,
		HydrateContext:  s.hydrateBoardContext,
		BuildPreviews: func(machineID string, refs []board.PreviewRef) []webviews.BoardPreviewCard {
			return s.buildBoardPreviewsWithBase(previewBase, machineID, refs)
		},
	})
	markFramesSelf(w)
	s.renderPageForRequest(w, r, "board.html", boardPage.Page, boardPage)
}

func boardWantsJSON(h http.Header) bool {
	return wantsJSON(h) || strings.TrimSpace(h.Get("X-Requested-With")) != ""
}

func (s *Server) handleBoardAction(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	machineID := strings.TrimSpace(form.Get("machine"))
	if machineID == "" {
		machineID = strings.TrimSpace(form.Get("machine_id"))
	}
	actionType := strings.TrimSpace(form.Get("action_type"))
	var act board.Action
	switch actionType {
	case "signal_workflow":
		valJSON := strings.TrimSpace(form.Get("value_json"))
		if valJSON == "" {
			msg := strings.TrimSpace(form.Get("message"))
			valJSON = fmt.Sprintf("%q", msg)
		}
		act.Value = board.ActionSignalWorkflow{
			RunID:     strings.TrimSpace(form.Get("run_id")),
			WaitName:  strings.TrimSpace(form.Get("wait_name")),
			ValueJSON: valJSON,
		}
	case "resume_workflow":
		act.Value = board.ActionResumeWorkflow{
			RunID: strings.TrimSpace(form.Get("run_id")),
		}
	case "withdraw_workflow":
		var reason *string
		if rStr := strings.TrimSpace(form.Get("reason")); rStr != "" {
			reason = &rStr
		}
		act.Value = board.ActionWithdrawWorkflow{
			RunID:    strings.TrimSpace(form.Get("run_id")),
			WaitName: strings.TrimSpace(form.Get("wait_name")),
			Reason:   reason,
		}
	default:
		act.Value = board.ActionReplyThread{
			ThreadID: strings.TrimSpace(form.Get("thread_id")),
			Message:  strings.TrimSpace(form.Get("message")),
		}
	}
	resp, status, err := hubapi.EnqueueBoardAction(s.state, machineID, act)
	if err != nil {
		if boardWantsJSON(r.Header) {
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		s.writeForbiddenOrJSON(w, r, status, err.Error())
		return
	}
	s.state.UIEvents.BumpTopic(webauth.UITopicBoard)
	if boardWantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	http.Redirect(w, r, "/board?queued=1", http.StatusSeeOther)
}

func cookieDomainUniverse(idx cookies.CookieIndex) []string {
	domainNamesSet := make(map[string]struct{}, len(idx.Domains)+len(idx.Seen)+len(idx.Policy.Rules))
	for domain := range idx.Domains {
		domainNamesSet[domain] = struct{}{}
	}
	for domain := range idx.Seen {
		domainNamesSet[domain] = struct{}{}
	}
	for _, rule := range idx.Policy.Rules {
		if !strings.HasPrefix(rule.Pattern, "*") {
			domainNamesSet[rule.Pattern] = struct{}{}
		}
	}
	domainNames := make([]string, 0, len(domainNamesSet))
	for d := range domainNamesSet {
		domainNames = append(domainNames, d)
	}
	sort.Strings(domainNames)
	return domainNames
}

// countSyncedCookieDomains computes the exact same synced/kept domain count shown
// on /cookies ("Synced (N)" and "N domains") so Home and /cookies always agree.
func countSyncedCookieDomains(idx cookies.CookieIndex, hubHost string) int {
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}
	kept := 0
	for _, domain := range cookieDomainUniverse(idx) {
		if cookieDomainStatusFromCore(idx.Policy.DomainStatus(domain, hardHosts)) == webviews.CookieStatusKept {
			kept++
		}
	}
	return kept
}

// ---------------------------------------------------------------- Cookies

func (s *Server) handleCookiesPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/cookies", "", s.handleCookiesPageInner)
}

func (s *Server) handleCookiesPageInner(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePageForRequest(r, "/cookies", "Cookies", frame)
	if s.state.Writer == nil || !s.state.Writer.Settings().Cookies || s.state.Cookies == nil {
		s.renderPageForRequest(w, r, "cookies_off.html", page, webviews.CookiesOffPage{Page: page})
		return
	}
	idx, iErr := s.state.Cookies.Index()
	if iErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	rawShow := strings.TrimSpace(r.URL.Query().Get("show"))

	ua := r.Header.Get("User-Agent")
	desktopV2 := false
	if idxD := strings.Index(ua, "MixtapeDesktop/"); idxD >= 0 {
		rest := ua[idxD+len("MixtapeDesktop/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		if v, pErr := strconv.Atoi(strings.TrimSpace(rest)); pErr == nil && v >= 2 {
			desktopV2 = true
		}
	}
	desktopClientID := ""
	if idxC := strings.Index(ua, "MixtapeClient/"); idxC >= 0 {
		rest := ua[idxC+len("MixtapeClient/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		desktopClientID = strings.TrimSpace(rest)
	}
	clients := s.state.Writer.Clients.List()
	nameCount := make(map[string]int, len(clients))
	for _, cl := range clients {
		nameCount[cl.Machine]++
	}
	type sinkHintKey struct {
		kind string // "not_listening" | "ready"
		port uint16
	}
	type hintMeta struct {
		sinkKey *sinkHintKey
	}
	machRows := make([]webviews.CookieMachineRow, 0, len(clients))
	hintMetas := make([]hintMeta, 0, len(clients))
	sourcesWaiting := false
	for _, cl := range clients {
		rCfg := idx.Machines[cl.ID]
		role := string(rCfg.Role)
		if role == "" {
			role = string(cookies.RoleOff)
		}
		consentSource := rCfg.Consent.Source
		displayName := cl.Machine
		if nameCount[cl.Machine] > 1 {
			displayName = fmt.Sprintf("%s · %s", cl.Machine, cl.User)
		}
		isThisDesktop := desktopV2 && desktopClientID != "" && desktopClientID == cl.ID
		var hint *webviews.CookieHint
		var sk *sinkHintKey
		isSource := role == string(cookies.RoleSource) || role == string(cookies.RoleBoth)
		isSink := role == string(cookies.RoleSink) || role == string(cookies.RoleBoth)

		if role != string(cookies.RoleOff) {
			switch {
			case isSource && !consentSource:
				if isThisDesktop {
					hint = &webviews.CookieHint{
						Text:          "Approve sharing sign-ins on this machine to start syncing.",
						DesktopAction: "Share sign-ins from this machine",
						Command:       "mxtp cookies enable --source",
					}
				} else {
					hint = &webviews.CookieHint{
						Text:    fmt.Sprintf("Waiting for %s to approve sharing. Open Mixtape Desktop on %s → This machine → Share this browser's sign-ins.", displayName, displayName),
						Command: "mxtp cookies enable --source",
					}
				}
			case isSource && consentSource && rCfg.Source != nil:
				hint = cookieSourceHint(*rCfg.Source)
			}
			if hint == nil && isSink {
				switch {
				case rCfg.Sink != nil && !rCfg.Sink.Open:
					port := uint16(9223)
					if rCfg.Sink.CDPPort != nil {
						port = *rCfg.Sink.CDPPort
					}
					sk = &sinkHintKey{kind: "not_listening", port: port}
					if isThisDesktop {
						hint = &webviews.CookieHint{
							Text:             fmt.Sprintf("No synced browser listening on this machine (port %d).", port),
							DesktopAction:    "Open synced browser",
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					} else {
						hint = &webviews.CookieHint{
							Text:             fmt.Sprintf("No synced browser listening on %s (port %d). Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName, port),
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					}
				case rCfg.Sink == nil:
					sk = &sinkHintKey{kind: "ready"}
					if isThisDesktop {
						hint = &webviews.CookieHint{
							Text:             "Ready to receive once a synced browser is running on this machine.",
							DesktopAction:    "Open synced browser",
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					} else {
						hint = &webviews.CookieHint{
							Text:             fmt.Sprintf("Ready to receive on %s. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.", displayName),
							Command:          "mxtp cookies launch",
							SecondaryCommand: "mxtp cookies launch --headless",
						}
					}
				}
			}
		}
		if isSource && hint != nil {
			sourcesWaiting = true
		}

		browsers := make([]webviews.Choice, 0, len(rCfg.Browsers)+2)
		browsers = append(browsers, webviews.Choice{
			Value:   "",
			Label:   "Any browser",
			Checked: rCfg.Browser == nil,
		})
		seenB := make(map[cookies.Browser]bool, len(rCfg.Browsers)+1)
		for _, b := range rCfg.Browsers {
			if seenB[b] {
				continue
			}
			seenB[b] = true
			browsers = append(browsers, webviews.Choice{
				Value:   b.Slug(),
				Label:   b.Name(),
				Checked: rCfg.Browser != nil && *rCfg.Browser == b,
			})
		}
		if rCfg.Browser != nil && !seenB[*rCfg.Browser] {
			b := *rCfg.Browser
			browsers = append(browsers, webviews.Choice{
				Value:   b.Slug(),
				Label:   b.Name(),
				Checked: true,
			})
		}

		sinkLine := ""
		if isSink && (sk == nil || sk.kind != "not_listening") {
			sinkLine = cookieSinkLine(rCfg.Sink)
		}
		machRows = append(machRows, webviews.CookieMachineRow{
			ID:            cl.ID,
			Name:          displayName,
			Role:          role,
			ConsentSource: consentSource,
			SinkLine:      sinkLine,
			Browsers:      browsers,
			Hint:          hint,
		})
		hintMetas = append(hintMetas, hintMeta{sinkKey: sk})
	}

	// Consolidate identical sink-browser hints shared across 2+ remote machines.
	groups := make(map[sinkHintKey][]int)
	var groupKeys []sinkHintKey
	for i, row := range machRows {
		if row.Hint != nil && row.Hint.DesktopAction == "" && hintMetas[i].sinkKey != nil {
			k := *hintMetas[i].sinkKey
			if _, exists := groups[k]; !exists {
				groupKeys = append(groupKeys, k)
			}
			groups[k] = append(groups[k], i)
		}
	}
	var sharedHints []webviews.CookieHint
	for _, k := range groupKeys {
		idxs := groups[k]
		if len(idxs) < 2 {
			continue
		}
		names := make([]string, 0, len(idxs))
		for _, idxRow := range idxs {
			names = append(names, machRows[idxRow].Name)
			machRows[idxRow].Hint = nil
			if k.kind == "not_listening" {
				machRows[idxRow].SinkLine = "Browser not listening"
			}
		}
		list := strings.Join(names, ", ")
		var text string
		if k.kind == "not_listening" {
			text = fmt.Sprintf("No synced browser listening on %s (port %d). Open it in Mixtape Desktop → This machine on desktop, or run it headless on servers.", list, k.port)
		} else {
			text = fmt.Sprintf("Ready to receive on %s. Open a synced browser in Mixtape Desktop → This machine on desktop, or run it headless on servers.", list)
		}
		sharedHints = append(sharedHints, webviews.CookieHint{
			Text:             text,
			Command:          "mxtp cookies launch",
			SecondaryCommand: "mxtp cookies launch --headless",
		})
	}

	blocklist := idx.Policy.EffectiveMode() == cookies.ModeBlocklist
	hubHost := s.state.Cookies.HubHost()
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}

	sinkIDs := make([]string, 0, len(clients))
	for _, cl := range clients {
		m := idx.Machines[cl.ID]
		if m.Role == cookies.RoleSink || m.Role == cookies.RoleBoth {
			sinkIDs = append(sinkIDs, cl.ID)
		}
	}
	sort.Strings(sinkIDs)
	sinks := make([]string, 0, len(sinkIDs))
	for _, id := range sinkIDs {
		sinks = append(sinks, cookieMachineName(clients, id))
	}
	sinksStr := strings.Join(sinks, ", ")

	domainNames := cookieDomainUniverse(idx)

	keptCount, notSyncedCount, revokedCount, cookiesKept := 0, 0, 0, 0
	allRows := make([]webviews.CookieDomainRow, 0, len(domainNames))
	for _, domain := range domainNames {
		status := cookieDomainStatusFromCore(idx.Policy.DomainStatus(domain, hardHosts))
		entry, inVault := idx.Domains[domain]
		seen, hasSeen := idx.Seen[domain]

		switch status {
		case webviews.CookieStatusKept:
			keptCount++
			if inVault {
				cookiesKept += len(entry.Cookies)
			}
		case webviews.CookieStatusRevoked:
			revokedCount++
		case webviews.CookieStatusUnset:
			notSyncedCount++
		default:
			notSyncedCount++
		}

		isNew := blocklist && status == webviews.CookieStatusUnset && hasSeen && !seen.Reviewed && len(seen.By) > 0
		var count int
		var source string
		var synced string
		if inVault {
			count = len(entry.Cookies)
			source = cookieMachineName(clients, entry.Source)
			if entry.Updated > 0 {
				synced = formatRelTime(uint64(entry.Updated))
			}
		} else if hasSeen {
			var maxSeen uint32
			ids := make([]string, 0, len(seen.By))
			for id, n := range seen.By {
				ids = append(ids, id)
				if n > maxSeen {
					maxSeen = n
				}
			}
			sort.Strings(ids)
			names := make([]string, 0, len(ids))
			for _, id := range ids {
				names = append(names, cookieMachineName(clients, id))
			}
			count = int(maxSeen)
			source = strings.Join(names, ", ")
		}

		hasRule := false
		for _, rule := range idx.Policy.Rules {
			if strings.EqualFold(rule.Pattern, domain) {
				hasRule = true
				break
			}
		}
		if !hasRule {
			for _, k := range idx.Policy.Revoked {
				if strings.EqualFold(k.Domain, domain) {
					hasRule = true
					break
				}
			}
		}
		rowSinks := ""
		if status == webviews.CookieStatusKept {
			rowSinks = sinksStr
		}
		allRows = append(allRows, webviews.CookieDomainRow{
			ID:      cookieDomID(domain),
			Domain:  domain,
			InVault: inVault,
			Source:  source,
			Sinks:   rowSinks,
			Synced:  synced,
			New:     isNew,
			Count:   count,
			Status:  status,
			HasRule: hasRule,
		})
	}
	sort.Slice(allRows, func(i, j int) bool {
		ri, rj := cookieStatusRank(allRows[i].Status), cookieStatusRank(allRows[j].Status)
		if ri != rj {
			return ri < rj
		}
		return allRows[i].Domain < allRows[j].Domain
	})

	show := rawShow
	validShow := show == "all" || show == "kept" || show == "revoked" ||
		(show == "not" && notSyncedCount > 0) ||
		(show == "new" && blocklist)
	if !validShow {
		if q == "" && keptCount > 0 {
			show = "kept"
		} else {
			show = "all"
		}
	}

	page.Totals = fmt.Sprintf("%s · %s", webviews.Plural(keptCount, "domain", "domains"), webviews.Plural(cookiesKept, "cookie", "cookies"))
	shows, effectiveShow := cookieShowChoices(show, blocklist, keptCount, notSyncedCount, revokedCount, len(allRows))

	var rows []webviews.CookieDomainRow
	qLow := strings.ToLower(q)
	for _, row := range allRows {
		if qLow != "" && !strings.Contains(strings.ToLower(row.Domain), qLow) {
			matchedCookie := false
			if entry, okE := idx.Domains[row.Domain]; okE {
				for _, c := range entry.Cookies {
					if strings.Contains(strings.ToLower(c.Name), qLow) {
						matchedCookie = true
						break
					}
				}
			}
			if !matchedCookie {
				continue
			}
		}
		switch effectiveShow {
		case "kept":
			if row.Status != webviews.CookieStatusKept {
				continue
			}
		case "not":
			if row.Status != webviews.CookieStatusUnset {
				continue
			}
		case "revoked":
			if row.Status != webviews.CookieStatusRevoked {
				continue
			}
		case "new":
			if !row.New {
				continue
			}
		}
		rows = append(rows, row)
	}

	discovered := buildDiscoveredCookieRows(idx, hubHost, s.state.Writer.Clients.List(), q)

	s.renderPageForRequest(w, r, "cookies.html", page, webviews.CookiesPage{
		Page: page,
		Show: effectiveShow,
		V: webviews.CookiesView{
			Machines:       machRows,
			SharedHints:    sharedHints,
			Blocklist:      blocklist,
			HubHost:        hubHost,
			Q:              q,
			Shows:          shows,
			SourcesWaiting: sourcesWaiting,
			Rows:           rows,
			Discovered:     discovered,
		},
	})
}

func cookieShowChoices(show string, blocklist bool, kept, notSynced, revoked, all int) ([]webviews.Choice, string) {
	type tabCount struct {
		val   string
		label string
		n     int
	}
	counts := []tabCount{{val: "kept", label: "Synced", n: kept}}
	if notSynced > 0 {
		counts = append(counts, tabCount{val: "not", label: "Not synced", n: notSynced})
	}
	counts = append(counts, tabCount{val: "revoked", label: "Blocked", n: revoked})
	counts = append(counts, tabCount{val: "all", label: "All", n: all})

	valid := blocklist && show == "new"
	if !valid {
		for _, c := range counts {
			if c.val == show {
				valid = true
				break
			}
		}
	}
	if !valid {
		show = "all"
	}
	shows := make([]webviews.Choice, 0, len(counts)+1)
	for _, c := range counts {
		lbl := c.label
		if all > 0 {
			lbl = fmt.Sprintf("%s (%d)", c.label, c.n)
		}
		shows = append(shows, webviews.Choice{
			Value:   c.val,
			Label:   lbl,
			Checked: c.val == show,
		})
	}
	if blocklist && show == "new" {
		shows = append(shows, webviews.Choice{
			Value:   "new",
			Label:   "New",
			Checked: true,
		})
	}
	return shows, show
}

func cookieSinkBrowserLabel(b cookies.Browser) string {
	if name := strings.TrimSpace(b.Name()); name != "" {
		return name
	}
	return strings.TrimSpace(string(b))
}

func cookieSinkLine(sink *cookies.SinkStatus) string {
	if sink == nil {
		return ""
	}
	if !sink.Open {
		return "Browser not listening"
	}
	label := cookieSinkBrowserLabel(sink.Browser)
	if sink.InjectedAt != nil && *sink.InjectedAt > 0 {
		base := "Injected " + formatRelTime(uint64(*sink.InjectedAt))
		if label != "" {
			return base + " · " + label
		}
		return base
	}
	if label != "" {
		return "Waiting to inject · " + label
	}
	return "Waiting to inject"
}

func cookieSourceHint(src cookies.SourceStatus) *webviews.CookieHint {
	if src.KeyringIssue != nil && src.Undecryptable > 0 {
		var text, cmd string
		switch *src.KeyringIssue {
		case cookies.KeyringToolMissing:
			text = fmt.Sprintf("Can't decrypt %d cookies: install libsecret (secret-tool) or kwallet-query on this machine.", src.Undecryptable)
			cmd = "mxtp cookies doctor"
		case cookies.KeyringUnavailable:
			text = fmt.Sprintf("Can't decrypt %d cookies: unlock the login keyring and open the browser once.", src.Undecryptable)
			cmd = "mxtp cookies sync"
		case cookies.KeyringKeychainDenied:
			text = fmt.Sprintf("macOS Keychain access is needed to decrypt %d cookies: unlock Keychain and choose Allow.", src.Undecryptable)
			cmd = "mxtp cookies doctor"
		default:
			text = fmt.Sprintf("%d cookies couldn't be decrypted on this machine.", src.Undecryptable)
			cmd = "mxtp cookies doctor"
		}
		return &webviews.CookieHint{Text: text, Command: cmd, Warn: true}
	}
	if src.NoBrowsers {
		return &webviews.CookieHint{
			Text:    "No supported browser cookie store was found on this machine.",
			Command: "mxtp cookies doctor",
			Warn:    true,
		}
	}
	if src.Undecryptable > 0 {
		return &webviews.CookieHint{
			Text:    fmt.Sprintf("%d cookies couldn't be decrypted on this machine.", src.Undecryptable),
			Command: "mxtp cookies doctor",
			Warn:    true,
		}
	}
	return nil
}

func buildDiscoveredCookieRows(idx cookies.CookieIndex, hubHost string, clients []hubapi.Client, q string) []webviews.DiscoveredDomainRow {
	if idx.Policy.EffectiveMode() == cookies.ModeBlocklist {
		return nil
	}
	var hard []string
	if hubHost != "" {
		hard = []string{hubHost}
	}
	qLow := strings.ToLower(strings.TrimSpace(q))
	type agg struct {
		machines map[string]struct{}
		browsers map[cookies.Browser]struct{}
	}
	grouped := make(map[string]*agg)
	for _, cl := range clients {
		if cl.Report == nil {
			continue
		}
		for _, item := range cl.Report.CookieDomainsDiscovered {
			domain, ok := cookies.NormalizeDiscoveredCookieDomain(item.Domain)
			if !ok {
				continue
			}
			if hubHost != "" && cookies.RuleMatches(hubHost, domain) {
				continue
			}
			if idx.Policy.DomainStatus(domain, hard) != cookies.StatusNotSynced {
				continue
			}
			if _, inVault := idx.Domains[domain]; inVault {
				continue
			}
			ruled := false
			for _, r := range idx.Policy.Rules {
				if cookies.RuleMatches(r.Pattern, domain) {
					ruled = true
					break
				}
			}
			if ruled {
				continue
			}
			entry := grouped[domain]
			if entry == nil {
				entry = &agg{
					machines: make(map[string]struct{}),
					browsers: make(map[cookies.Browser]struct{}),
				}
				grouped[domain] = entry
			}
			entry.machines[cl.Machine] = struct{}{}
			for _, b := range item.Browsers {
				entry.browsers[b] = struct{}{}
			}
		}
	}
	domains := make([]string, 0, len(grouped))
	for d := range grouped {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	out := make([]webviews.DiscoveredDomainRow, 0, len(domains))
	for _, d := range domains {
		entry, ok := grouped[d]
		if !ok || entry == nil {
			continue
		}
		machines := make([]string, 0, len(entry.machines))
		for m := range entry.machines {
			machines = append(machines, m)
		}
		sort.Strings(machines)
		browsers := make([]string, 0, len(entry.browsers))
		for b := range entry.browsers {
			browsers = append(browsers, b.Name())
		}
		sort.Strings(browsers)
		if qLow != "" {
			matched := strings.Contains(d, qLow)
			for _, m := range machines {
				if strings.Contains(strings.ToLower(m), qLow) {
					matched = true
					break
				}
			}
			if !matched {
				for _, b := range browsers {
					if strings.Contains(strings.ToLower(b), qLow) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, webviews.DiscoveredDomainRow{
			Domain:   d,
			Machines: machines,
			Browsers: browsers,
		})
	}
	return out
}

func cookieDomID(domain string) string {
	var b strings.Builder
	b.WriteString("cd-")
	for _, r := range strings.ToLower(domain) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func cookieExpiryLabel(c cookies.CookieMeta, now int64) (string, bool) {
	if c.Expires == nil || *c.Expires <= 0 {
		return "Session", false
	}
	diff := *c.Expires - now
	if diff <= 0 {
		return "Expired", true
	}
	if diff >= 86400 {
		days := diff / 86400
		if days == 1 {
			return "in 1 day", false
		}
		return fmt.Sprintf("in %d days", days), false
	}
	if diff >= 3600 {
		hours := diff / 3600
		if hours == 1 {
			return "in 1 hour", false
		}
		return fmt.Sprintf("in %d hours", hours), false
	}
	mins := max(diff/60, 1)
	if mins == 1 {
		return "in 1 minute", false
	}
	return fmt.Sprintf("in %d minutes", mins), false
}

func cookieSameSiteLabel(ss cookies.SameSite) string {
	switch ss {
	case cookies.SameSiteLax:
		return "Lax"
	case cookies.SameSiteStrict:
		return "Strict"
	case cookies.SameSiteNone:
		return "None"
	case cookies.SameSiteUnspecified:
		return ""
	default:
		return ""
	}
}

func cookieMachineName(clients []hubapi.Client, id string) string {
	for _, c := range clients {
		if c.ID == id {
			return c.Machine
		}
	}
	return "a removed machine"
}

func cookieDomainStatusFromCore(st cookies.Status) webviews.CookieDomainStatus {
	switch st {
	case cookies.StatusKept:
		return webviews.CookieStatusKept
	case cookies.StatusRevoked:
		return webviews.CookieStatusRevoked
	case cookies.StatusNotSynced:
		return webviews.CookieStatusUnset
	default:
		return webviews.CookieStatusUnset
	}
}

func cookieStatusRank(s webviews.CookieDomainStatus) uint8 {
	switch s {
	case webviews.CookieStatusKept:
		return 0
	case webviews.CookieStatusUnset:
		return 1
	case webviews.CookieStatusRevoked:
		return 2
	default:
		return 1
	}
}

func cookieTargetFromForm(form url.Values) *cookies.CookieTarget {
	name := form.Get("name")
	if name == "" {
		return nil
	}
	path := form.Get("path")
	if path == "" {
		path = "/"
	}
	return &cookies.CookieTarget{Name: name, Path: path}
}

func cookieNextOf(raw string) string {
	n := webauth.SafeNext(raw)
	if strings.HasPrefix(n, "/cookies") || strings.HasPrefix(n, "/browser-signins") || strings.HasPrefix(n, "/settings") {
		return n
	}
	return "/cookies"
}

func (s *Server) handleCookieDrawer(w http.ResponseWriter, r *http.Request) {
	if s.state.Writer == nil || !s.state.Writer.Settings().Cookies || s.state.Cookies == nil {
		s.handleNotFound(w, r)
		return
	}
	domain, nErr := cookies.NormalizeDomain(r.PathValue("domain"))
	if nErr != nil {
		s.handleNotFound(w, r)
		return
	}
	idx, iErr := s.state.Cookies.Index()
	if iErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/cookies", domain, frame)
	now := time.Now().Unix()
	var rows []webviews.CookieMetaRow
	entry, inVault := idx.Domains[domain]
	if inVault {
		for _, c := range entry.Cookies {
			var chips []string
			if c.HTTPOnly {
				chips = append(chips, "HttpOnly")
			}
			if c.Secure {
				chips = append(chips, "Secure")
			}
			if lbl := cookieSameSiteLabel(c.SameSite); lbl != "" {
				chips = append(chips, "SameSite="+lbl)
			}
			if c.BoundHint {
				chips = append(chips, "Bound")
			}
			exp, expired := cookieExpiryLabel(c, now)
			rows = append(rows, webviews.CookieMetaRow{
				Name:    c.Name,
				Path:    c.Path,
				Chips:   chips,
				Expired: expired,
				Expiry:  exp,
			})
		}
	}
	seenLine := ""
	if !inVault {
		if seen, okS := idx.Seen[domain]; okS && len(seen.By) > 0 {
			clients := s.state.Writer.Clients.List()
			ids := make([]string, 0, len(seen.By))
			for id := range seen.By {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			parts := make([]string, 0, len(ids))
			for _, id := range ids {
				n := seen.By[id]
				what := "cookies"
				if n == 1 {
					what = "cookie"
				}
				parts = append(parts, fmt.Sprintf("%d %s seen on %s", n, what, cookieMachineName(clients, id)))
			}
			seenLine = strings.Join(parts, " · ")
		}
	}
	var revoked []webviews.RevokedCookieRow
	for _, k := range idx.Policy.Revoked {
		if strings.EqualFold(k.Domain, domain) {
			revoked = append(revoked, webviews.RevokedCookieRow{
				Name: k.Name,
				Path: k.Path,
			})
		}
	}
	hubHost := s.state.Cookies.HubHost()
	var hardHosts []string
	if hubHost != "" {
		hardHosts = []string{hubHost}
	}
	status := cookieDomainStatusFromCore(idx.Policy.DomainStatus(domain, hardHosts))
	locked := hubHost != "" && cookies.RuleMatches(hubHost, domain)
	s.renderPartial(w, "cookies_drawer.html", webviews.CookiesDrawerFragment{
		Page: page,
		D: webviews.CookieDrawerView{
			ID:       cookieDomID(domain),
			Domain:   domain,
			Status:   status,
			Locked:   locked,
			SeenLine: seenLine,
			Rows:     rows,
			Revoked:  revoked,
		},
	})
}

func (s *Server) handleCookiesToggle(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawToggle := form.Get("on")
	if rawToggle == "" {
		rawToggle = form.Get("enabled")
	}
	enable := rawToggle == "1" || rawToggle == "on" || rawToggle == "true"
	if enable {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesOn) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to turn on browser sign-in sync.")
			return
		}
		if s.state.Cookies != nil {
			ignoreErr(s.state.Cookies.On())
		}
	} else if s.state.Cookies != nil {
		ignoreErr(s.state.Cookies.Off())
	}
	st := s.state.Writer.Settings()
	st.Cookies = enable
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.Invalidate()
	next := "/settings#browser-signins"
	if rawNext := strings.TrimSpace(form.Get("next")); rawNext != "" {
		next = cookieNextOf(rawNext)
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleCookiesKeep(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.Keep(strings.TrimSpace(form.Get("domain")), cookieTargetFromForm(form)); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, cookieNextOf(form.Get("next")))
}

func (s *Server) handleCookiesRemove(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if _, err := s.state.Cookies.Remove(strings.TrimSpace(form.Get("domain"))); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, cookieNextOf(form.Get("next")))
}

func (s *Server) handleCookiesRevoke(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.Revoke(strings.TrimSpace(form.Get("domain")), cookieTargetFromForm(form)); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, cookieNextOf(form.Get("next")))
}

func (s *Server) handleCookiesRevokeAll(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesRevokeAll) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke all synced cookies.")
		return
	}
	if s.state.Cookies != nil {
		if _, err := s.state.Cookies.RevokeAll(); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesPolicy(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	mode := cookies.ModeAllowlist
	if form.Get("mode") == "blocklist" {
		if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmCookiesBlocklist) {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to enable blocklist mode.")
			return
		}
		mode = cookies.ModeBlocklist
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.SetMode(mode); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies")
}

func (s *Server) handleCookiesRole(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	clientID := r.PathValue("id")
	if s.state.Writer == nil || !s.state.Writer.Clients.Knows(clientID) {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	asked := strings.TrimSpace(form.Get("role"))
	if asked == "" {
		asked = strings.TrimSpace(form.Get("current"))
	}
	var role cookies.Role
	switch asked {
	case "off":
		role = cookies.RoleOff
	case "source":
		role = cookies.RoleSource
	case "sink":
		role = cookies.RoleSink
	case "both":
		role = cookies.RoleBoth
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Choose Off, Shares sign-ins, Receives sign-ins, or Both.")
		return
	}
	var browser *cookies.Browser
	if rawBrowser := strings.TrimSpace(form.Get("browser")); rawBrowser != "" {
		b, okB := cookies.BrowserFromSlug(rawBrowser)
		if !okB {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "That browser isn't one Mixtape reads.")
			return
		}
		browser = &b
	}
	if s.state.Cookies != nil {
		if err := s.state.Cookies.SetRole(clientID, role, browser); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.finishSave(w, r, "/cookies#machines")
}

// ---------------------------------------------------------------- Machines

func (s *Server) buildMachinesList() []webviews.Machine {
	clientsByMachine := make(map[string][]webviews.PairedClient)
	var latestNum uint64
	if s.state.Writer != nil {
		nums := s.state.Writer.Releases.Numbers()
		if len(nums) > 0 {
			latestNum = nums[len(nums)-1]
		}
		for _, cl := range s.state.Writer.Clients.List() {
			gwLive := false
			gwState := ""
			if s.state.Gateway != nil {
				if held, ok := s.state.Gateway.Tokens.Held(cl.ID); ok {
					switch held.Kind {
					case gateway.HeldNothing:
					case gateway.HeldActive:
						gwLive = true
						gwState = "Gateway token · active"
						for _, rec := range s.state.Gateway.Tokens.List() {
							if rec.Client == cl.ID {
								if rec.LastUsed != nil {
									gwState = "Gateway token · used " + formatDay(*rec.LastUsed)
								} else if rec.Issued > 0 {
									gwState = "Gateway token · " + formatDay(rec.Issued)
								}
								break
							}
						}
					case gateway.HeldRevoked:
						gwState = "Gateway token revoked"
						for _, rec := range s.state.Gateway.Tokens.List() {
							if rec.Client == cl.ID && rec.Revoked != nil {
								gwState = "Gateway token revoked " + formatDay(*rec.Revoked)
								break
							}
						}
					}
				}
			}
			var applied uint64
			hasApplied := false
			if cl.Report != nil && cl.Report.Release != nil {
				applied = *cl.Report.Release
				hasApplied = true
			}
			now := nowUnix()
			var status, cls string
			switch {
			case latestNum == 0:
				status = "No update yet"
				cls = "muted"
			case hasApplied && applied >= latestNum:
				status = fmt.Sprintf("Update %d, up to date", applied)
				cls = "ok"
			case hasApplied:
				status = fmt.Sprintf("Update %d, %d behind", applied, latestNum-applied)
				cls = "warn"
			default:
				status = "Hasn't applied an update"
				cls = "warn"
			}
			var seen string
			const quietAfter uint64 = 5 * 60
			if cl.LastSeen == nil {
				seen = "never seen"
			} else {
				var quiet uint64
				if now > *cl.LastSeen {
					quiet = now - *cl.LastSeen
				}
				if quiet >= quietAfter {
					if cl.Report != nil && cl.Report.LastContactError != nil {
						seen = fmt.Sprintf("can't reach the hub (%s) · last seen %s", cl.Report.LastContactError.Kind.Label(), formatRelTime(*cl.LastSeen))
						cls = "warn"
					} else {
						seen = fmt.Sprintf("asleep or offline for %s", formatForHowLong(quiet))
						cls = "muted"
					}
				} else {
					seen = "seen " + formatRelTime(*cl.LastSeen)
				}
			}
			behind := latestNum > 0 && (!hasApplied || applied < latestNum)
			checking := cl.LastSeen != nil && now >= *cl.LastSeen && now-*cl.LastSeen < quietAfter
			var nextLine string
			if behind {
				if checking {
					nextLine = "Applies at the next check, within a minute"
				} else {
					nextLine = "Applies when this machine next checks in"
				}
			}
			ver := ""
			if cl.ClientVersion != nil && *cl.ClientVersion != "" {
				ver = "mxtp " + *cl.ClientVersion
			}
			var keptEdits string
			var problems []webviews.ClientNote
			if cl.Report != nil {
				keptEdits = keptEditsLine(cl.Report.KeptEdits)
				problems = clientFaultNotes(cl.Report)
			}
			pc := webviews.PairedClient{
				ID:          cl.ID,
				User:        cl.User,
				Status:      status + " · " + seen,
				Next:        nextLine,
				Class:       cls,
				Version:     ver,
				KeptEdits:   keptEdits,
				Problems:    problems,
				Gateway:     gwState,
				GatewayLive: gwLive,
				SuggestRun:  behind || !checking || len(problems) > 0,
			}
			key := strings.ToLower(cl.Machine)
			clientsByMachine[key] = append(clientsByMachine[key], pc)
		}
	}

	var machines []webviews.Machine
	hubApplied := false
	if s.state.Writer != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			if strings.EqualFold(cl.Machine, s.state.HubName) && cl.Report != nil && cl.Report.Release != nil {
				hubApplied = true
				break
			}
		}
	}
	hubHarnesses := make([]webviews.HarnessLine, 0)
	var hubAbsent []string
	allOutside := map[string]struct{}{}
	if mf, err := s.state.MachineFacts(); err == nil && mf != nil {
		byKind := make(map[kernel.HarnessKind]catalog.HarnessView, len(mf.Harnesses))
		for _, hv := range mf.Harnesses {
			byKind[hv.Kind] = hv
		}
		for _, k := range kernel.AllHarnesses() {
			if k.IsHost() {
				continue
			}
			hv, found := byKind[k]
			if !found {
				continue
			}
			if !hv.Present {
				hubAbsent = append(hubAbsent, webviews.ShortHarnessName(k))
				continue
			}
			fromSet := map[string]struct{}{}
			outsideSet := map[string]struct{}{}
			brokenCount := 0
			var dirs []string
			for _, d := range hv.SkillDirs {
				if d.Exists && d.Path != "" {
					dirs = append(dirs, d.Path)
				}
				for _, e := range d.Entries {
					switch e.(type) {
					case catalog.SkillFromMixtape:
						fromSet[e.Name()] = struct{}{}
					case catalog.SkillBuiltIn:
					case catalog.SkillOutside:
						outsideSet[e.Name()] = struct{}{}
						allOutside[e.Name()] = struct{}{}
					case catalog.SkillBroken:
						brokenCount++
					}
				}
			}
			for _, inst := range hv.Instructions {
				if inst.Path != "" {
					dirs = append(dirs, inst.Path)
				}
			}
			if hv.HookConfig != nil && *hv.HookConfig != "" {
				dirs = append(dirs, *hv.HookConfig)
			}
			instText, instCls := "No global file", ""
			if len(hv.Instructions) > 0 {
				switch hv.Instructions[0].Link {
				case catalog.InstructionLinked:
					instText, instCls = "Global AGENTS.md linked", "ok"
				case catalog.InstructionImports:
					instText, instCls = "Global AGENTS.md imported", "ok"
				case catalog.InstructionSeparate:
					instText = "Own instructions file"
					if hubApplied {
						instCls = "warn"
					}
				case catalog.InstructionMissing:
					instText = "No global instructions"
					if hubApplied {
						instCls = "warn"
					}
				}
			}
			skillsOutside := ""
			if len(outsideSet) > 0 {
				skillsOutside = fmt.Sprintf("%d outside", len(outsideSet))
			}
			skillsBroken := ""
			skillsBrokenCls := ""
			if brokenCount > 0 {
				skillsBroken = fmt.Sprintf("%d broken", brokenCount)
				if hubApplied {
					skillsBrokenCls = "warn"
				}
			}
			hooksStr := ""
			if len(hv.Hooks) > 0 {
				hooksStr = webviews.Plural(len(hv.Hooks), "hook", "hooks")
			}
			hubHarnesses = append(hubHarnesses, webviews.HarnessLine{
				Icon:              webviews.AgentMarkSVG(hv.Kind),
				Name:              webviews.ShortHarnessName(hv.Kind),
				Skills:            webviews.Plural(len(fromSet), "skill from Mixtape", "skills from Mixtape"),
				SkillsOutside:     skillsOutside,
				SkillsBroken:      skillsBroken,
				SkillsBrokenClass: skillsBrokenCls,
				Instructions:      instText,
				InstructionsClass: instCls,
				Hooks:             hooksStr,
				Dirs:              dirs,
			})
		}
	}
	hubSummary := webviews.Plural(len(hubHarnesses), "agent", "agents")
	if len(allOutside) > 0 {
		hubSummary += " · " + webviews.Plural(len(allOutside), "skill outside Mixtape", "skills outside Mixtape")
	}
	machines = append(machines, webviews.Machine{
		Name:      s.state.HubName,
		Hub:       true,
		Summary:   hubSummary,
		Clients:   clientsByMachine[strings.ToLower(s.state.HubName)],
		Harnesses: hubHarnesses,
		Absent:    hubAbsent,
	})

	seen := map[string]struct{}{strings.ToLower(s.state.HubName): {}}
	machineNames := make([]string, 0)
	addName := func(n string) {
		low := strings.ToLower(n)
		if _, ok := seen[low]; ok || n == "" {
			return
		}
		seen[low] = struct{}{}
		machineNames = append(machineNames, n)
	}
	for _, name := range s.state.KnownMachines() {
		addName(name)
	}
	if s.state.Writer != nil {
		for _, cl := range s.state.Writer.Clients.List() {
			addName(cl.Machine)
		}
	}
	for _, name := range machineNames {
		low := strings.ToLower(name)
		cls := clientsByMachine[low]
		summary := "Not paired yet"
		if len(cls) > 0 {
			summary = fmt.Sprintf("%d paired", len(cls))
		}
		var machHarnesses []webviews.HarnessLine
		if s.state.Writer != nil {
			for _, cl := range s.state.Writer.Clients.List() {
				if !strings.EqualFold(cl.Machine, name) || cl.Report == nil {
					continue
				}
				applied := cl.Report.Release != nil
				for _, hv := range cl.Report.Harnesses {
					if !hv.Present || hv.Kind.IsHost() {
						continue
					}
					machHarnesses = append(machHarnesses, harnessLineFromReport(hv, applied))
				}
				break
			}
		}
		machines = append(machines, webviews.Machine{
			Name:      name,
			Summary:   summary,
			Clients:   cls,
			Harnesses: machHarnesses,
		})
	}
	return machines
}

func keptEditsLine(kept []catalog.KeptCopy) string {
	n := len(kept)
	if n == 0 {
		return ""
	}
	many := ""
	if n >= catalog.MaxKeptEdits {
		many = " or more"
	}
	unit := "edits"
	if n == 1 {
		unit = "edit"
	}
	return fmt.Sprintf("Kept %d%s local %s", n, many, unit)
}

func isClientMessageFault(text string) bool {
	if strings.Contains(text, "isn't in Mixtape yet") || strings.Contains(text, "aren't in Mixtape yet") {
		return false
	}
	if strings.HasPrefix(text, "hook ") &&
		(strings.Contains(text, " skipped here: ") ||
			strings.Contains(text, " skipped: ") ||
			strings.Contains(text, " stays on this machine") ||
			strings.Contains(text, " wasn't queued for the hub")) {
		return false
	}
	if (strings.HasPrefix(text, "skill ") || strings.HasPrefix(text, "command ") || strings.HasPrefix(text, "subagent ")) &&
		(strings.Contains(text, " skipped: ") ||
			strings.Contains(text, " skipped here: ") ||
			strings.Contains(text, " is in both the knowledge repo and the public skills repo")) {
		return false
	}
	if strings.Contains(text, " has its own skill ") && strings.HasSuffix(text, "the global skill of that name isn't linked there") {
		return false
	}
	if strings.Contains(text, " links to ") && strings.HasSuffix(text, ", which Mixtape doesn't manage, so it was left alone") {
		return false
	}
	if strings.Contains(text, " is your own folder or file, so Mixtape didn't link ") {
		return false
	}
	if strings.HasSuffix(text, " isn't a file Mixtape made, so it was left alone") {
		return false
	}
	if strings.Contains(text, " has text that isn't in the global instructions") {
		return false
	}
	if (strings.HasPrefix(text, "MCP server ") &&
		(strings.Contains(text, " is set up by hand in ") ||
			strings.Contains(text, " isn't set up on this machine") ||
			strings.Contains(text, " skipped: ") ||
			strings.Contains(text, " refused: "))) ||
		strings.Contains(text, " is also set up by hand in ") {
		return false
	}
	return true
}

const faultHeadlineFits = 64

func capitalizeFirstRune(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && size == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func homeAsTilde(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	rest := text
	for {
		bestIdx := -1
		bestLen := 0
		for _, prefix := range []string{"/home/", "/Users/"} {
			if idx := strings.Index(rest, prefix); idx >= 0 && (bestIdx < 0 || idx < bestIdx) {
				bestIdx = idx
				bestLen = len(prefix)
			}
		}
		if bestIdx < 0 {
			break
		}
		after := rest[bestIdx+bestLen:]
		slash := strings.IndexByte(after, '/')
		if slash > 0 && !strings.ContainsFunc(after[:slash], unicode.IsSpace) {
			out.WriteString(rest[:bestIdx])
			out.WriteByte('~')
			rest = after[slash:]
		} else {
			out.WriteString(rest[:bestIdx+bestLen])
			rest = after
		}
	}
	out.WriteString(rest)
	return out.String()
}

func extractBacktickCommand(text string) (clean string, cmd string) {
	if !strings.ContainsRune(text, '`') {
		return text, ""
	}
	rest := text
	for {
		start := strings.IndexByte(rest, '`')
		if start < 0 {
			break
		}
		after := rest[start+1:]
		end := strings.IndexByte(after, '`')
		if end < 0 {
			break
		}
		cand := strings.TrimSpace(after[:end])
		if cmd == "" && (strings.Contains(cand, "chmod ") || strings.Contains(cand, "rm ") || strings.Contains(cand, "mxtp ")) {
			cmd = cand
		}
		rest = after[end+1:]
	}
	clean = stripInlineMarkdown(text)
	return clean, cmd
}

func faultRecoveryNote(text string) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "an interrupted update left mixtape's"),
		strings.Contains(low, "a failed update left a new copy"),
		strings.Contains(low, "partial"):
		return "Your previous files are still safe. Inspect that leftover folder on the machine for anything you need to keep, remove it (or run the recovery command under Advanced / CLI), and Mixtape will finish updating on the next sync."
	case strings.Contains(low, "couldn't be kept"),
		strings.Contains(low, "is a link or a special file"):
		return "Mixtape paused this update so nothing local is lost. Move or remove that file on the machine, then let the next sync run."
	case strings.Contains(low, "refused update"):
		return "Mixtape held this update to protect your machine. Once the issue above is resolved, the next sync applies it automatically."
	default:
		return ""
	}
}

func faultHeadline(kind catalog.ProblemKind, text string) (string, bool) {
	switch k := kind.(type) {
	case catalog.ProblemBuildRefused:
		return "Didn't take the hub's mxtp build", false
	case catalog.ProblemBuildRolledBack:
		return "New mxtp build failed here", false
	case catalog.ProblemHubUnreachable:
		return fmt.Sprintf("Can't reach the hub (%s)", k.Cause.Label()), false
	case catalog.ProblemAuthRevoked,
		catalog.ProblemClockUntrusted,
		catalog.ProblemDelegationRefused,
		catalog.ProblemHookSkipped,
		catalog.ProblemNotesToBringIn,
		catalog.ProblemOther,
		catalog.ProblemSkillShadowed,
		catalog.ProblemSkillSkipped,
		catalog.ProblemWriteFailed,
		nil:
	}
	short := stripInlineMarkdown(homeAsTilde(text))
	whole := utf8.RuneCountInString(short) <= faultHeadlineFits
	first := short
	if !whole {
		best := -1
		for _, sep := range []string{", so ", "; ", ": ", " ("} {
			if at := strings.Index(short, sep); at >= 12 && (best < 0 || at < best) {
				best = at
			}
		}
		if best >= 0 {
			first = short[:best]
		}
	}
	return capitalizeFirstRune(first), whole
}

func faultDetail(text string) string {
	cleaned, _ := extractBacktickCommand(homeAsTilde(text))
	out := capitalizeFirstRune(cleaned)
	if out != "" && !strings.HasSuffix(out, ".") && !strings.HasSuffix(out, "!") && !strings.HasSuffix(out, "?") {
		out += "."
	}
	return out
}

func clientFaultNote(text string, kind catalog.ProblemKind) webviews.ClientNote {
	headline, whole := faultHeadline(kind, text)
	_, cmd := extractBacktickCommand(text)
	note := faultRecoveryNote(text)
	if cmd != "" || note != "" {
		whole = false
	}
	return webviews.ClientNote{
		Headline:        headline,
		DetailText:      faultDetail(text),
		RecoveryNote:    note,
		RecoveryCommand: cmd,
		Whole:           whole,
	}
}

func clientFaultNotes(rep *catalog.Report) []webviews.ClientNote {
	if rep == nil {
		return nil
	}
	var out []webviews.ClientNote
	if len(rep.ProblemItems) > 0 {
		for _, item := range rep.ProblemItems {
			isFault := item.Kind.IsFault()
			if _, isOther := item.Kind.(catalog.ProblemOther); isOther {
				isFault = isClientMessageFault(item.Text)
			}
			if !isFault {
				continue
			}
			out = append(out, clientFaultNote(item.Text, item.Kind))
		}
		return out
	}
	for _, text := range rep.Problems {
		if !isClientMessageFault(text) {
			continue
		}
		out = append(out, clientFaultNote(text, nil))
	}
	return out
}

func harnessLineFromReport(hv catalog.HarnessReport, applied bool) webviews.HarnessLine {
	var inst, instCls string
	switch hv.Instructions {
	case "linked":
		inst = "Global AGENTS.md linked"
		instCls = "ok"
	case "imports":
		inst = "Global AGENTS.md imported"
		instCls = "ok"
	case "separate":
		inst = "Own instructions file"
		if applied {
			instCls = "warn"
		}
	case "none":
		inst = "No global file"
	default:
		inst = "No global instructions"
		if applied {
			instCls = "warn"
		}
	}
	skillsOut := ""
	if hv.SkillsOutside > 0 {
		skillsOut = fmt.Sprintf("%d outside", hv.SkillsOutside)
	}
	skillsBroken := ""
	skillsBrokenCls := ""
	if hv.Broken > 0 {
		skillsBroken = fmt.Sprintf("%d broken", hv.Broken)
		if applied {
			skillsBrokenCls = "warn"
		}
	}
	var hookParts []string
	if hv.HooksManaged > 0 {
		hookParts = append(hookParts, webviews.Plural(int(hv.HooksManaged), "hook", "hooks"))
	}
	if hv.AgentsFromMixtape > 0 {
		hookParts = append(hookParts, webviews.Plural(int(hv.AgentsFromMixtape), "subagent", "subagents"))
	}
	if hv.MCPFromMixtape > 0 {
		hookParts = append(hookParts, fmt.Sprintf("%d MCP", hv.MCPFromMixtape))
	}
	return webviews.HarnessLine{
		Icon:              webviews.AgentMarkSVG(hv.Kind),
		Name:              webviews.ShortHarnessName(hv.Kind),
		Skills:            webviews.Plural(int(hv.SkillsFromMixtape), "skill from Mixtape", "skills from Mixtape"),
		SkillsOutside:     skillsOut,
		SkillsBroken:      skillsBroken,
		SkillsBrokenClass: skillsBrokenCls,
		Instructions:      inst,
		InstructionsClass: instCls,
		Hooks:             strings.Join(hookParts, " · "),
	}
}

func formatForHowLong(secs uint64) string {
	switch {
	case secs < 90*60:
		m := secs / 60
		if m < 1 {
			m = 1
		}
		return fmt.Sprintf("%d min", m)
	case secs < 36*3600:
		return fmt.Sprintf("%d h", secs/3600)
	default:
		return fmt.Sprintf("%d days", secs/86400)
	}
}

func (s *Server) t3OverlayTip() *webviews.T3OverlayTip {
	if s.state == nil || s.state.Writer == nil {
		return nil
	}
	type machT3 struct {
		name    string
		hasT3   bool
		enabled bool
	}
	byMachine := map[string]*machT3{}
	for _, cl := range s.state.Writer.Clients.List() {
		if cl.Report == nil {
			continue
		}
		hasT3 := false
		for _, h := range cl.Report.Harnesses {
			if h.Kind == kernel.HarnessT3 && h.Present {
				hasT3 = true
				break
			}
		}
		if !hasT3 {
			continue
		}
		key := strings.ToLower(cl.Machine)
		entry, ok := byMachine[key]
		if !ok {
			entry = &machT3{name: cl.Machine}
			byMachine[key] = entry
		}
		entry.hasT3 = true
		if cl.Report.T3OverlayEnabled {
			entry.enabled = true
		}
	}
	var names []string
	for _, entry := range byMachine {
		if entry.hasT3 && !entry.enabled {
			names = append(names, entry.name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	var joined string
	switch len(names) {
	case 1:
		joined = names[0]
	case 2:
		joined = names[0] + " and " + names[1]
	default:
		joined = strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
	return &webviews.T3OverlayTip{Machines: joined}
}

func machinesFlashMessage(code string) string {
	switch code {
	case "revoked":
		return "Gateway token revoked."
	case "unpaired":
		return "Machine unpaired."
	case "forgotten":
		return "Machine removed."
	default:
		return ""
	}
}

func (s *Server) handleMachinesPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/machines", "", s.handleMachinesPageInner)
}

func (s *Server) handleMachinesPageInner(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePageForRequest(r, "/machines", "Machines", frame)
	if fl := machinesFlashMessage(r.URL.Query().Get("flash")); fl != "" {
		page.Flash = fl
	}
	machines := s.buildMachinesList()
	page.Totals = webviews.Plural(len(machines), "machine", "machines")
	s.renderPageForRequest(w, r, "machines.html", page, webviews.MachinesPage{
		Page:     page,
		Machines: machines,
		T3Tip:    s.t3OverlayTip(),
	})
}

func (s *Server) handleMachinesListFragment(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	s.renderPartial(w, "machines_list.html", webviews.MachinesListFragment{
		Page:     page,
		Machines: s.buildMachinesList(),
	})
}

func (s *Server) handleMachinesPairCode(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	wr := s.state.Writer
	codeTok, err := hubapi.IssuePairingCode(wr.StateDir, hubapi.PairingTTL)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	code := codeTok.Expose()
	origin := wr.Origin
	cmd := ""
	if hubapi.HasBuilds(wr.StateDir) {
		cmd = hubapi.InstallCommand(origin, code)
	}
	deepLink := webauth.PairURI(origin, code)
	qrSVG := ""
	if svg, okQR := webauth.QRSVG(deepLink); okQR {
		qrSVG = svg
	}
	webauth.MarkNoCompress(w)
	frame := s.frameOrEmpty()
	page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
	s.renderPage(w, "machines.html", webviews.MachinesPage{
		Page:         page,
		Machines:     s.buildMachinesList(),
		PairCode:     code,
		PairHubURL:   origin,
		PairDeepLink: deepLink,
		PairQRSVG:    template.HTML(qrSVG), // #nosec G203 -- generated locally by trusted webauth.QRSVG
		PairCommand:  cmd,
	})
}

func (s *Server) handleMachinesForget(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	if name == "" {
		name = strings.TrimSpace(form.Get("machine"))
	}
	if name != "" && !strings.EqualFold(name, s.state.HubName) {
		if form.Get("confirm") != "1" {
			frame, err := s.state.Frame()
			if err != nil {
				writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
				return
			}
			page := s.buildFramePage(r.Header, "/machines", "Machines", frame)
			machines := s.buildMachinesList()
			page.Totals = webviews.Plural(len(machines), "machine", "machines")
			s.renderPage(w, "machines.html", webviews.MachinesPage{
				Page:          page,
				Machines:      machines,
				T3Tip:         s.t3OverlayTip(),
				ConfirmForget: name,
			})
			return
		}
		_, mErr := s.state.Writer.Machines.Remove(name)
		ignoreErr(mErr)
		_, cErr := s.state.Writer.Clients.RemoveMachine(name)
		ignoreErr(cErr)
		hubapi.ForgetUnpairedGateway(s.state)
		hubapi.ForgetUnpairedBoard(s.state)
		s.state.UIEvents.Bump()
	}
	s.finishSave(w, r, "/machines?flash=forgotten")
}

func (s *Server) handleMachineUnpair(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if err := s.state.Writer.Clients.Remove(r.PathValue("id")); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	hubapi.ForgetUnpairedGateway(s.state)
	hubapi.ForgetUnpairedBoard(s.state)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/machines?flash=unpaired")
}

func (s *Server) handleMachineGatewayRevoke(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, confirmRevokeGWPrefix+id) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke this gateway token.")
		return
	}
	if s.state.Gateway != nil {
		if _, err := s.state.Gateway.Tokens.Revoke(id); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		s.state.UIEvents.Bump()
	}
	s.finishSave(w, r, "/machines?flash=revoked")
}

// ---------------------------------------------------------------- Settings

func howAddedPasskey(addedBy string) string {
	switch addedBy {
	case "":
		return ""
	case "signed in":
		return "while signed in"
	case "setup link":
		return "from a setup link"
	default:
		return "at first run, by " + addedBy
	}
}

func settingsFlashMessage(code string) (flash, tokenErr string) {
	switch code {
	case "saved":
		return "Settings saved.", ""
	case "window_saved":
		return "Verification window updated.", ""
	case "locked":
		return "Sensitive actions locked.", ""
	case "removed":
		return "Passkey removed.", ""
	case "last":
		return "That's your only passkey, so it stays.", ""
	case "unconfirmed_key":
		return "Confirm with your passkey to remove one.", ""
	case "sent":
		return "Sent", ""
	case "nothing":
		return "Your machines already have everything.", ""
	case "token_removed":
		return "CLI token revoked.", ""
	case "app_revoked":
		return "Connected app revoked.", ""
	case "token_name":
		return "", "Name the token first, such as laptop."
	case "token_failed":
		return "", "The token couldn't be saved. Try again."
	case "unconfirmed":
		return "", "Confirm with your passkey to do that."
	default:
		return "", ""
	}
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, flash string, newTok *webviews.NewCLITokenView, tokErr string) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePageForRequest(r, "/settings", "Settings", frame)
	page.Flash = flash

	var (
		settingsSync  *webviews.SettingsSyncView
		pushAfter     bool
		subagents     bool
		cookiesPtr    *bool
		keys          []webviews.SettingsKeyRow
		updates       []webviews.UpdateHistoryRow
		tokens        []webviews.CLITokenRow
		connApps      []webviews.ConnectedAppRow
		remoteMCPURL  string
		oauthPRURL    string
		oauthASURL    string
		pvView        webviews.PasskeyVerificationView
		artView       *webviews.SettingsArtifactsView
		gwSummary     webviews.GatewayUseSummary
		buildsWaiting string
	)

	if s.state.Writer != nil {
		wr := s.state.Writer
		st := wr.Settings()
		pushAfter = st.PushAfterSave
		subagents = st.Subagents
		if s.state.Cookies != nil {
			c := st.Cookies
			cookiesPtr = &c
		}
		if page.Sync != nil {
			settingsSync = &webviews.SettingsSyncView{State: *page.Sync}
		}
		keyNames := make(map[string]string)
		for _, okKey := range wr.Signer.OwnerKeys() {
			keyNames[okKey.CredentialID] = okKey.Name
		}
		for _, k := range wr.Signer.Keys() {
			addedBy := ""
			if k.AddedBy != nil {
				addedBy = howAddedPasskey(*k.AddedBy)
			}
			lastUsed := "never"
			if k.LastUsed != nil {
				lastUsed = formatDay(*k.LastUsed)
			}
			keys = append(keys, webviews.SettingsKeyRow{
				ID:       k.ID,
				Name:     k.Name,
				Added:    formatDay(k.Added),
				AddedBy:  addedBy,
				LastUsed: lastUsed,
			})
		}
		if tokList, tErr := wr.Tokens.List(); tErr == nil {
			for _, rec := range tokList {
				lu := "never"
				if rec.LastUsed != nil {
					lu = formatDay(*rec.LastUsed)
				}
				tokens = append(tokens, webviews.CLITokenRow{
					ID:       rec.ID,
					Name:     rec.Name,
					Created:  formatDay(rec.Created),
					LastUsed: lu,
				})
			}
		}
		for _, app := range wr.OAuth.ListConnectedApps() {
			connApps = append(connApps, webviews.ConnectedAppRow{
				ID:         app.ID,
				Name:       app.Name,
				ScopeLabel: app.ScopeLabel,
				Created:    app.Created,
				LastUsed:   app.LastUsed,
			})
		}
		origin := strings.TrimRight(wr.Origin, "/")
		remoteMCPURL = origin + "/mcp"
		oauthPRURL = origin + "/.well-known/oauth-protected-resource/mcp"
		oauthASURL = origin + "/.well-known/oauth-authorization-server"

		curSecs := wr.Auth.VerifyTTLSecs()
		var opts []webviews.PasskeyWindowOption
		for _, opt := range webauth.VerifyTTLOptions {
			opts = append(opts, webviews.PasskeyWindowOption{
				Secs:     int64(opt.Seconds), // #nosec G115 -- allowlisted TTL <= 7 days
				Label:    opt.Label,
				Selected: opt.Seconds == curSecs,
			})
		}
		unlockedLeft := ""
		if sessKey, hasSess := wr.Auth.SessionKey(r.Header); hasSess {
			if rem, unlocked := wr.Auth.VerifiedRemainingSecs(sessKey); unlocked {
				unlockedLeft = fmt.Sprintf("%d min", (rem+59)/60)
			}
		}
		pvView = webviews.PasskeyVerificationView{
			CurrentSecs:  int64(curSecs), // #nosec G115 -- allowlisted TTL <= 7 days
			Options:      opts,
			UnlockedLeft: unlockedLeft,
		}

		nums := wr.Releases.Numbers()
		for i := len(nums) - 1; i >= 0 && len(updates) < 20; i-- {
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
			updates = append(updates, webviews.UpdateHistoryRow{
				Number:     num,
				Date:       dateStr,
				Passkey:    passkeyName,
				AutoSynced: autoSynced,
			})
		}
		buildsWaiting = s.buildsWaitingLine()
	}

	if s.state.Artifacts != nil {
		cfg := s.artifacts.Config()
		bindFromFile, pubURLFromFile := s.artifacts.FileLocks()
		enabled := s.state.ArtifactsActive() != nil
		usage := s.state.Artifacts.UsageBytes()
		quota := s.state.Artifacts.QuotaBytes()
		pct := 0
		if quota > 0 {
			pct = int((usage * 100) / quota) // #nosec G115 -- bounded percentage
		}
		domTotal, domActive := 0, 0
		if enabled {
			if doms, dErr := s.state.Artifacts.Domains(); dErr == nil {
				domTotal = len(doms)
				for _, d := range doms {
					if d.Status.Serves() {
						domActive++
					}
				}
			}
		}
		bindInput := cfg.Bind
		if bindInput == "" {
			bindInput = DefaultArtifactPublicBind
		}
		artView = &webviews.SettingsArtifactsView{
			Enabled:           enabled,
			Listener:          cfg.Listener(),
			Bind:              cfg.Bind,
			BindInput:         bindInput,
			ShareURL:          cfg.PublicURL,
			BindFromFile:      bindFromFile,
			PublicURLFromFile: pubURLFromFile,
			DomainsTotal:      domTotal,
			DomainsActive:     domActive,
			Usage:             humanBytes(usage),
			Quota:             humanBytes(quota),
			Percent:           pct,
		}
	}

	if s.state.Gateway != nil && s.state.Gateway.Log != nil {
		entries := s.state.Gateway.Log.Recent(100)
		gwSummary.Total = len(entries)
		for _, e := range entries {
			if e.EffectiveVerdict().Slug() == "allowed" {
				gwSummary.Allowed++
			} else {
				gwSummary.Denied++
			}
		}
		if len(entries) > 0 {
			gwSummary.LatestServer = entries[0].Server
			gwSummary.LatestTool = entries[0].Tool
			gwSummary.LatestWhen = formatRelTime(entries[0].At)
			gwSummary.LatestAllowed = entries[0].EffectiveVerdict().Slug() == "allowed"
		}
	}

	hubUpdStatus := "Up to date"
	hubUpdAvail := false
	hubUpdLabel := "Update Hub"
	if s.state.HubUpdater != nil {
		ust := s.state.HubUpdater.Status()
		hubUpdStatus = string(ust.State)
		if ust.State == webauth.HubUpdateAvailable && ust.LatestVersion != nil {
			hubUpdAvail = true
			hubUpdStatus = "v" + *ust.LatestVersion + " available"
			hubUpdLabel = "Update to v" + *ust.LatestVersion
		}
	}

	autoUpdateAll := false
	routinesCount := 0
	if cat, cErr := s.state.Catalog(); cErr == nil && cat != nil {
		autoUpdateAll = cat.Placements.Updates.AutoUpdateAll
		routinesCount = len(cat.Routines)
	}
	t3BackupEnabled := hubapi.ReadRoutineSettings(s.state.Sources.Knowledge).T3Backup
	var waiting, needsTap string
	if page.SignedIn {
		if n := s.unsentChangeCount(); n > 0 {
			if n == 1 {
				waiting = "1 change isn't on your machines yet."
			} else {
				waiting = fmt.Sprintf("%d changes aren't on your machines yet.", n)
			}
		}
		if settingsSync != nil {
			if settingsSync.State == webviews.SyncStateHeld {
				needsTap = "Some changes need your passkey before they reach your machines."
				settingsSync.NeedsTap = needsTap
			} else if s.state.Writer != nil && s.passkeysDifferFromLatestRelease() {
				needsTap = "Passkeys changed — send with your passkey so your machines trust the new list."
				settingsSync.NeedsTap = needsTap
			}
		}
	}
	offersSend := page.SignedIn && (buildsWaiting != "" || settingsSync == nil || !settingsSync.State.On() || needsTap != "")
	if newTok != nil {
		webauth.MarkNoCompress(w)
		markHTMLNoCache(r.Context())
	}
	if tokErr != "" {
		markHTMLNoCache(r.Context())
	}
	s.renderPageForRequest(w, r, "settings.html", page, webviews.SettingsPage{
		Page:                      page,
		Sync:                      settingsSync,
		AutoUpdateAll:             autoUpdateAll,
		PushAfterSave:             pushAfter,
		HubVersion:                s.hubVersion,
		HubUpdateStatus:           hubUpdStatus,
		HubUpdateAvailable:        hubUpdAvail,
		HubUpdateActionLabel:      hubUpdLabel,
		OffersSend:                offersSend,
		NeedsTap:                  needsTap,
		Waiting:                   waiting,
		BuildsWaiting:             buildsWaiting,
		Updates:                   updates,
		Keys:                      keys,
		PasskeyVerification:       pvView,
		NewToken:                  newTok,
		TokenError:                tokErr,
		Tokens:                    tokens,
		RemoteMCPURL:              remoteMCPURL,
		OAuthProtectedResourceURL: oauthPRURL,
		OAuthAuthServerURL:        oauthASURL,
		ConnectedApps:             connApps,
		Dream:                     s.buildDreamView(),
		Subagents:                 subagents,
		Cookies:                   cookiesPtr,
		Artifacts:                 artView,
		T3BackupEnabled:           t3BackupEnabled,
		RoutinesCount:             routinesCount,
		GatewaySummary:            gwSummary,
	})
}

func (s *Server) buildsWaitingLine() string {
	if s.state == nil || s.state.Writer == nil {
		return ""
	}
	wr := s.state.Writer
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

func (s *Server) passkeysDifferFromLatestRelease() bool {
	if s.state == nil || s.state.Writer == nil {
		return false
	}
	latest := s.state.Writer.Releases.Latest()
	if latest == nil {
		return false
	}
	m, okM := hubapi.DecodeManifest(latest)
	if !okM {
		return false
	}
	cur := s.state.Writer.Signer.OwnerKeys()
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

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerPage(w, r)
	if !ok {
		return
	}
	flash, tokErr := settingsFlashMessage(r.URL.Query().Get("flash"))
	if flash == "" {
		switch r.URL.Query().Get("t3_backup") {
		case "true":
			flash = "Automatic T3 Code task backup turned on."
		case "false":
			flash = "Automatic T3 Code task backup turned off."
		}
	}
	var newTok *webviews.NewCLITokenView
	if tok, has := s.state.Writer.TakeNewToken(sessKey); has {
		newTok = &webviews.NewCLITokenView{
			Name:    tok.Name,
			Command: tok.Command,
			Token:   tok.Token,
		}
	}
	if flash != "" || tokErr != "" || newTok != nil {
		s.renderSettings(w, r, flash, newTok, tokErr)
		return
	}
	s.serveCachedPage(w, r, "/settings", s.settingsCacheExtra(sessKey), func(w http.ResponseWriter, r *http.Request) {
		s.renderSettings(w, r, "", nil, "")
	})
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.Writer.Settings()
	st.PushAfterSave = form.Get("push_after_save") == "1" || form.Get("push_after_save") == "on" || form.Get("push_after_save") == "true"
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.finishSave(w, r, "/settings?flash=saved")
}

func (s *Server) handleSignOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	wr := s.state.Writer
	wr.Auth.EndAll()
	s.state.UIEvents.Bump()
	w.Header().Set("Set-Cookie", wr.Auth.ClearCookieHeader())
	http.Redirect(w, r, "/signin?next=/settings", http.StatusSeeOther)
}

func (s *Server) handleSavePasskeyWindow(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	secs, err := strconv.ParseUint(strings.TrimSpace(form.Get("window")), 10, 64)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid verification window.")
		return
	}
	if err := s.state.Writer.Auth.UpdateVerifyTTL(secs, sessKey, form.Get("grant"), webauth.ConfirmPasskeyWindow); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings?flash=window_saved#passkeys")
}

func (s *Server) handleLockPasskeyVerification(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.state.Writer.Auth.LockVerification()
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings?flash=locked#passkeys")
}

func (s *Server) handleRemoveKey(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	keyID := r.PathValue("id")
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmRemoveKey(keyID)) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to remove a passkey.")
		return
	}
	if err := s.state.Writer.Signer.Remove(keyID); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.Writer.Auth.EndSessionsOf(keyID)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings?flash=removed#passkeys")
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.state.Writer.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmCreateToken) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to create a CLI token.")
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	if name == "" {
		http.Redirect(w, r, "/settings?flash=token_name#cli-tokens", http.StatusSeeOther)
		return
	}
	rec, rawTok, err := s.state.Writer.Tokens.Create(name)
	if err != nil {
		http.Redirect(w, r, "/settings?flash=token_failed#cli-tokens", http.StatusSeeOther)
		return
	}
	s.state.Writer.StoreNewToken(sessKey, rec.Name, "mxtp login "+s.state.Writer.Origin, rawTok.Expose())
	s.state.UIEvents.Bump()
	http.Redirect(w, r, "/settings#cli-tokens", http.StatusSeeOther)
}

func (s *Server) handleRemoveToken(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if _, err := s.state.Writer.Tokens.Remove(r.PathValue("id")); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/settings?flash=token_removed#cli-tokens")
}

func (s *Server) handleRevokeConnectedApp(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	csrf := csrfHeader(r.Header)
	if csrf == "" {
		if form, err := readBoundedForm(r, maxSmallJSONBytes); err == nil {
			csrf = form.Get("csrf")
		}
	}
	if !s.state.Writer.Authorised(r.Header, csrf) {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	removed, err := s.state.Writer.OAuth.RevokeGrant(r.PathValue("id"))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if removed {
		s.state.UIEvents.Bump()
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": removed})
		return
	}
	http.Redirect(w, r, "/settings#connected-apps", http.StatusSeeOther)
}
