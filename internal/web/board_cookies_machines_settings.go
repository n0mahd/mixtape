package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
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
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/ui"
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
			hubBoardOrigin = webviews.NormalizeHubOrigin(s.state.Writer.CurrentOrigin())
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
	act := hubapi.BuildBoardAction(hubapi.BoardActionInput{
		ActionType: form.Get("action_type"),
		ThreadID:   form.Get("thread_id"),
		RunID:      form.Get("run_id"),
		WaitName:   form.Get("wait_name"),
		ValueJSON:  form.Get("value_json"),
		Message:    form.Get("message"),
		Reason:     form.Get("reason"),
	})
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

// countSyncedCookieDomains computes the exact same synced/kept domain count shown
// on /cookies ("Synced (N)" and "N domains") so Home and /cookies always agree.
func countSyncedCookieDomains(idx cookies.CookieIndex, hubHost string) int {
	return cookies.CountSyncedDomains(idx, hubHost)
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
	proj := ui.ProjectCookies(ui.CookiesProjectionInput{
		Index:           idx,
		HubHost:         s.state.Cookies.HubHost(),
		Clients:         s.state.Writer.Clients.List(),
		Query:           q,
		Show:            rawShow,
		DesktopV2:       desktopV2,
		DesktopClientID: desktopClientID,
		NowUnix:         int64(nowUnix()), // #nosec G115 -- unix timestamp in range
	})

	machRows := make([]webviews.CookieMachineRow, 0, len(proj.Machines))
	for _, m := range proj.Machines {
		browsers := make([]webviews.Choice, 0, len(m.Browsers))
		for _, b := range m.Browsers {
			browsers = append(browsers, webviews.Choice{
				Value:   b.Value,
				Label:   b.Label,
				Checked: b.Selected,
			})
		}
		var hint *webviews.CookieHint
		if m.Hint != nil {
			hint = &webviews.CookieHint{
				Text:             m.Hint.Text,
				DesktopAction:    m.Hint.DesktopAction,
				Command:          m.Hint.Command,
				SecondaryCommand: m.Hint.SecondaryCommand,
				Warn:             m.Hint.Warn,
			}
		}
		machRows = append(machRows, webviews.CookieMachineRow{
			ID:            m.ID,
			Name:          m.Name,
			Role:          m.Role,
			ConsentSource: m.ConsentSource,
			SinkLine:      m.SinkLine,
			Browsers:      browsers,
			Hint:          hint,
		})
	}
	sharedHints := make([]webviews.CookieHint, 0, len(proj.SharedHints))
	for _, sh := range proj.SharedHints {
		sharedHints = append(sharedHints, webviews.CookieHint{
			Text:             sh.Text,
			DesktopAction:    sh.DesktopAction,
			Command:          sh.Command,
			SecondaryCommand: sh.SecondaryCommand,
			Warn:             sh.Warn,
		})
	}
	shows := make([]webviews.Choice, 0, len(proj.Tabs))
	for _, tb := range proj.Tabs {
		shows = append(shows, webviews.Choice{
			Value:   tb.Value,
			Label:   tb.LabelWithCount,
			Checked: tb.Active,
		})
	}
	rows := make([]webviews.CookieDomainRow, 0, len(proj.Domains))
	for _, d := range proj.Domains {
		rows = append(rows, webviews.CookieDomainRow{
			ID:      cookieDomID(d.Domain),
			Domain:  d.Domain,
			InVault: d.InVault,
			Source:  d.Source,
			Sinks:   d.Sinks,
			Synced:  d.Synced,
			New:     d.New,
			Count:   d.Count,
			Status:  cookieDomainStatusFromCore(d.Status),
			HasRule: d.HasRule,
		})
	}
	discovered := make([]webviews.DiscoveredDomainRow, 0, len(proj.Discovered))
	for _, d := range proj.Discovered {
		discovered = append(discovered, webviews.DiscoveredDomainRow{
			Domain:   d.Domain,
			Machines: d.Machines,
			Browsers: d.Browsers,
		})
	}

	page.Totals = proj.Totals

	s.renderPageForRequest(w, r, "cookies.html", page, webviews.CookiesPage{
		Page: page,
		Show: proj.EffectiveShow,
		V: webviews.CookiesView{
			Machines:       machRows,
			SharedHints:    sharedHints,
			Blocklist:      proj.Blocklist,
			HubHost:        proj.HubHost,
			Q:              proj.Query,
			Shows:          shows,
			SourcesWaiting: proj.SourcesWaiting,
			Rows:           rows,
			Discovered:     discovered,
		},
	})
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
		if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), confirmCookiesOn, passkeyGateGrantOnly).Allowed {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to turn on browser sign-in sync.")
			return
		}
	}
	if err := hubapi.ToggleCookies(s.state, enable); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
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
		if err := hubapi.KeepCookieSite(s.state, form.Get("domain"), cookieTargetFromForm(form)); err != nil {
			s.writeOpsError(w, r, err)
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
		if err := hubapi.RemoveCookieSite(s.state, form.Get("domain")); err != nil {
			s.writeOpsError(w, r, err)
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
		if err := hubapi.RevokeCookieSite(s.state, form.Get("domain"), cookieTargetFromForm(form)); err != nil {
			s.writeOpsError(w, r, err)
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
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), confirmCookiesRevokeAll, passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke all synced cookies.")
		return
	}
	if s.state.Cookies != nil {
		if err := hubapi.RevokeAllCookies(s.state); err != nil {
			s.writeOpsError(w, r, err)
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
	mode := string(cookies.ModeAllowlist)
	if form.Get("mode") == "blocklist" {
		if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), confirmCookiesBlocklist, passkeyGateGrantOnly).Allowed {
			s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to enable blocklist mode.")
			return
		}
		mode = string(cookies.ModeBlocklist)
	}
	if s.state.Cookies != nil {
		if _, err := hubapi.SetCookiesMode(s.state, mode); err != nil {
			s.writeOpsError(w, r, err)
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
	asked := strings.TrimSpace(form.Get("role"))
	if asked == "" {
		asked = strings.TrimSpace(form.Get("current"))
	}
	if s.state.Cookies != nil {
		if err := hubapi.SetCookiesMachineRole(s.state, clientID, asked, form.Get("browser")); err != nil {
			s.writeOpsError(w, r, err)
			return
		}
	} else if s.state.Writer == nil || !s.state.Writer.Clients.Knows(clientID) {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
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
	if (strings.HasPrefix(text, "skill ") || strings.HasPrefix(text, "command ")) &&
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
	origin := wr.CurrentOrigin()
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
		if err := hubapi.ForgetMachine(s.state, name); err != nil {
			s.writeOpsError(w, r, err)
			return
		}
	}
	s.finishSave(w, r, "/machines?flash=forgotten")
}

func (s *Server) handleMachineUnpair(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if err := hubapi.UnpairMachineClient(s.state, r.PathValue("id")); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
	s.finishSave(w, r, "/machines?flash=unpaired")
}

func (s *Server) handleMachineGatewayRevoke(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), confirmRevokeGWPrefix+id, passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to revoke this gateway token.")
		return
	}
	if s.state.Gateway != nil {
		if err := hubapi.RevokeMachineGatewayToken(s.state, id); err != nil {
			s.writeOpsError(w, r, err)
			return
		}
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
	case "tunnel_saved":
		return "Remote access tunnel updated.", ""
	case "tunnel_disconnected":
		return "Remote access tunnel disconnected.", ""
	case "recovery_revoked":
		return "Recovery codes revoked.", ""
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
		cookiesPtr    *bool
		keys          []webviews.SettingsKeyRow
		updates       []webviews.UpdateHistoryRow
		tokens        []webviews.CLITokenRow
		connApps      []webviews.ConnectedAppRow
		remoteMCPURL  string
		oauthPRURL    string
		oauthASURL    string
		pvView        webviews.PasskeyVerificationView
		recoveryView  webviews.SettingsRecoveryCodesView
		remoteView    webviews.SettingsRemoteAccessView
		artView       *webviews.SettingsArtifactsView
		gwSummary     webviews.GatewayUseSummary
		buildsWaiting string
	)

	if s.state.Writer != nil {
		wr := s.state.Writer
		st := wr.Settings()
		pushAfter = st.PushAfterSave
		if s.state.Cookies != nil {
			c := st.Cookies
			cookiesPtr = &c
		}
		if page.Sync != nil {
			settingsSync = &webviews.SettingsSyncView{State: *page.Sync}
		}
		for _, k := range wr.CurrentSigner().Keys() {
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
		origin := strings.TrimRight(wr.CurrentOrigin(), "/")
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
		if recSt, rErr := signer.RecoveryCodeStatus(wr.StateDir); rErr == nil && recSt.Configured {
			recoveryView = webviews.SettingsRecoveryCodesView{
				Configured: true,
				Remaining:  recSt.Remaining,
				Total:      recSt.Total,
				Summary:    fmt.Sprintf("%d of %d codes remaining", recSt.Remaining, recSt.Total),
			}
		} else {
			recoveryView = webviews.SettingsRecoveryCodesView{
				Summary: "Not set up yet",
			}
		}
	} else {
		recoveryView = webviews.SettingsRecoveryCodesView{
			Summary: "Not set up yet",
		}
	}
	remoteView = buildSettingsRemoteAccessView(s.state)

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

	unsentCount := 0
	if page.SignedIn {
		unsentCount = s.unsentChangeCount()
	}
	updProj := ui.ProjectSettingsUpdates(ui.SettingsUpdatesInput{
		State:       s.state,
		HubVersion:  s.hubVersion,
		SignedIn:    page.SignedIn,
		NowUnix:     int64(nowUnix()), // #nosec G115 -- unix timestamp in range
		UnsentCount: unsentCount,
	})
	updates = make([]webviews.UpdateHistoryRow, 0, len(updProj.History))
	for _, h := range updProj.History {
		updates = append(updates, webviews.UpdateHistoryRow{
			Number:     h.Number,
			Date:       h.Date,
			Passkey:    h.Passkey,
			AutoSynced: h.AutoSynced,
		})
	}
	buildsWaiting = updProj.BuildsWaiting
	hubUpdStatus := updProj.HubUpdateStatus
	hubUpdAvail := updProj.HubUpdateAvailable
	hubUpdLabel := updProj.HubUpdateActionLabel
	waiting := updProj.Waiting
	needsTap := updProj.NeedsTap
	if settingsSync != nil && needsTap != "" {
		settingsSync.NeedsTap = needsTap
	}
	offersSend := updProj.OffersSend

	autoUpdateAll := false
	routinesCount := 0
	if cat, cErr := s.state.Catalog(); cErr == nil && cat != nil {
		autoUpdateAll = cat.Placements.Updates.AutoUpdateAll
		routinesCount = len(cat.Routines)
	}
	t3BackupEnabled := hubapi.ReadRoutineSettings(s.state.Sources.Knowledge).T3Backup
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
		RecoveryCodes:             recoveryView,
		RemoteAccess:              remoteView,
		NewToken:                  newTok,
		TokenError:                tokErr,
		Tokens:                    tokens,
		RemoteMCPURL:              remoteMCPURL,
		OAuthProtectedResourceURL: oauthPRURL,
		OAuthAuthServerURL:        oauthASURL,
		ConnectedApps:             connApps,
		Dream:                     s.buildDreamView(),
		Cookies:                   cookiesPtr,
		Artifacts:                 artView,
		T3BackupEnabled:           t3BackupEnabled,
		RoutinesCount:             routinesCount,
		GatewaySummary:            gwSummary,
	})
}

func (s *Server) buildsWaitingLine() string {
	return ui.BuildsWaitingLine(s.state)
}

func (s *Server) passkeysDifferFromLatestRelease() bool {
	return ui.PasskeysDifferFromLatestRelease(s.state)
}

func tunnelStateDisplay(state string) (word, led string) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "connected":
		return "Connected", "live"
	case "connecting":
		return "Connecting", "syncing"
	case "reconnecting":
		return "Reconnecting", "syncing"
	case "error":
		return "Error", "attention"
	default:
		return "Stopped", "locked"
	}
}

func buildSettingsRemoteAccessView(st *hubapi.State) webviews.SettingsRemoteAccessView {
	if st == nil || !st.PasskeyOnly {
		return webviews.SettingsRemoteAccessView{
			PasskeyOnly: false,
			StateWord:   "Tailscale",
			StateLED:    "live",
		}
	}
	tst := st.TunnelStatus()
	word, led := tunnelStateDisplay(tst.State)
	pubURL := strings.TrimSpace(tst.PublicURL)
	if pubURL == "" && st.Writer != nil {
		if orig := strings.TrimSpace(st.Writer.CurrentOrigin()); strings.HasPrefix(orig, "https://") {
			pubURL = orig
		}
	}
	canPairHTTPS := strings.HasPrefix(pubURL, "https://") && (tst.State == "connected" || tst.Enabled || (st.Writer != nil && strings.HasPrefix(st.Writer.CurrentOrigin(), "https://")))
	return webviews.SettingsRemoteAccessView{
		PasskeyOnly:      true,
		Enabled:          tst.Enabled,
		Provider:         tst.Provider,
		State:            tst.State,
		StateWord:        word,
		StateLED:         led,
		PublicURL:        pubURL,
		RelayURL:         tst.RelayURL,
		Subdomain:        tst.Subdomain,
		LastError:        tst.LastError,
		HasToken:         tst.HasToken,
		CloudflaredFound: tst.CloudflaredFound,
		CanPairHTTPS:     canPairHTTPS,
	}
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
	pushAfterSave := form.Get("push_after_save") == "1" || form.Get("push_after_save") == "on" || form.Get("push_after_save") == "true"
	if err := hubapi.SaveHubSettings(s.state, hubapi.OwnerActor(r.Header, resolvedFormCSRF(form, r.Header)), hubapi.HubSettingsRequest{
		PushAfterSave: &pushAfterSave,
	}); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
	s.finishSave(w, r, "/settings?flash=saved")
}

func (s *Server) handleSignOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if err := hubapi.SignOutEverywhere(s.state); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
	w.Header().Set("Set-Cookie", s.state.Writer.Auth.ClearCookieHeader())
	http.Redirect(w, r, "/signin?next=/settings", http.StatusSeeOther)
}

func (s *Server) handleSavePasskeyWindow(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if err := s.savePasskeyWindow(sessKey, form.Get("window"), form.Get("grant")); err != nil {
		var we *hubapi.WriteError
		if errors.As(err, &we) {
			s.writeForbiddenOrJSON(w, r, we.HTTPStatus(), we.Error())
			return
		}
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, err.Error())
		return
	}
	s.finishSave(w, r, "/settings?flash=window_saved#passkeys")
}

func (s *Server) handleLockPasskeyVerification(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.state.Writer.Auth.LockVerification()
	s.state.Invalidate()
	s.finishSave(w, r, "/settings?flash=locked#passkeys")
}

func (s *Server) handleRemoveKey(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	keyID := r.PathValue("id")
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), webauth.ConfirmRemoveKey(keyID), passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to remove a passkey.")
		return
	}
	if err := hubapi.RemovePasskey(s.state, keyID); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
	s.finishSave(w, r, "/settings?flash=removed#passkeys")
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), webauth.ConfirmCreateToken, passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a passkey to create a CLI token.")
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	if name == "" {
		http.Redirect(w, r, "/settings?flash=token_name#cli-tokens", http.StatusSeeOther)
		return
	}
	rec, rawTok, err := hubapi.CreateCLIToken(s.state, name)
	if err != nil {
		http.Redirect(w, r, "/settings?flash=token_failed#cli-tokens", http.StatusSeeOther)
		return
	}
	s.state.Writer.StoreNewToken(sessKey, rec.Name, "mxtp login "+s.state.Writer.CurrentOrigin(), rawTok.Expose())
	http.Redirect(w, r, "/settings#cli-tokens", http.StatusSeeOther)
}

func (s *Server) handleRemoveToken(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	if err := hubapi.RevokeCLIToken(s.state, r.PathValue("id")); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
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
	removed, err := hubapi.RevokeConnectedApp(s.state, r.PathValue("id"))
	if err != nil {
		s.writeOpsError(w, r, err)
		return
	}
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": removed})
		return
	}
	http.Redirect(w, r, "/settings#connected-apps", http.StatusSeeOther)
}
