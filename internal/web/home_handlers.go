package web

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/", "", s.handleOverviewInner)
}

func webSyncStateToCore(st *webviews.SyncState) coreui.SyncState {
	if st == nil {
		return coreui.SyncSynced
	}
	switch *st {
	case webviews.SyncStatePaused:
		return coreui.SyncPaused
	case webviews.SyncStateOff, webviews.SyncStateHeld:
		return coreui.SyncAttention
	case webviews.SyncStateSyncing:
		return coreui.SyncSyncing
	case webviews.SyncStateSynced:
		return coreui.SyncSynced
	default:
		return coreui.SyncSynced
	}
}

func (s *Server) snapshotSkillUpdateStatuses() map[string]ui.SkillUpdateStatus {
	if s.skillUpdates == nil {
		return nil
	}
	s.skillUpdates.mu.Lock()
	defer s.skillUpdates.mu.Unlock()
	if len(s.skillUpdates.rows) == 0 {
		return nil
	}
	out := make(map[string]ui.SkillUpdateStatus, len(s.skillUpdates.rows))
	for k, v := range s.skillUpdates.rows {
		out[k] = ui.SkillUpdateStatus{
			Status: v.Status,
			Short:  v.Short,
			Detail: v.Detail,
			Source: v.Source,
			Flags:  slices.Clone(v.Flags),
		}
	}
	return out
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

	unsentCount := 0
	if page.SignedIn && page.Sync != nil && *page.Sync == webviews.SyncStatePaused {
		unsentCount = s.unsentChangeCount()
	}

	proj := ui.ProjectHome(ui.HomeProjectionInput{
		State:               s.state,
		Catalog:             snap.Catalog,
		Outside:             &snap.Outside,
		DismissedFlags:      snap.DismissedFlags,
		HubName:             s.state.HubName,
		SignedIn:            page.SignedIn,
		SyncState:           webSyncStateToCore(page.Sync),
		UnsentCount:         unsentCount,
		SkillUpdateStatuses: s.snapshotSkillUpdateStatuses(),
		NowUnix:             int64(nowUnix()), // #nosec G115 -- unix timestamp in range
	})

	tiles := make([]webviews.Tile, 0, len(proj.Tiles))
	for _, t := range proj.Tiles {
		tiles = append(tiles, webviews.Tile{
			Stripe: t.Stripe,
			Label:  t.Title,
			Count:  t.Count,
			Detail: t.Subtitle,
			Href:   t.Route,
		})
	}

	problems := make([]webviews.ProblemRow, 0, len(proj.Problems))
	for _, p := range proj.Problems {
		problems = append(problems, webviews.ProblemRow{
			Path:    p.Path,
			Message: p.Message,
		})
	}

	flagged := make([]webviews.FlaggedItem, 0, len(proj.Flagged))
	for _, fl := range proj.Flagged {
		flagged = append(flagged, webviews.FlaggedItem{
			What:    fl.What,
			Name:    fl.Name,
			Summary: fl.Summary,
			Href:    fl.WebHref,
		})
	}

	var notices []webviews.Notice
	for _, n := range proj.ProposalNotices {
		notices = append(notices, webviews.Notice{
			Text:     n.Text,
			Href:     n.WebHref,
			Action:   n.Action,
			Category: webviews.NoticeCategory(n.Category),
		})
	}
	for _, n := range proj.OutsideNotices {
		notices = append(notices, webviews.Notice{
			Text:     n.Text,
			Href:     n.WebHref,
			Action:   n.Action,
			Category: webviews.NoticeCategory(n.Category),
		})
	}
	if proj.BuildsWaiting != "" {
		notices = append(notices, webviews.Notice{
			Text:     proj.BuildsWaiting,
			Href:     "/settings#updates",
			Action:   "Send update",
			Category: webviews.NoticeCategorySync,
		})
	}

	var startGuide *webviews.StartGuide
	if proj.StartGuide != nil {
		steps := make([]webviews.StartStep, 0, len(proj.StartGuide.Steps))
		for _, st := range proj.StartGuide.Steps {
			kind := webviews.OfferNone
			switch st.OfferKind {
			case "link":
				kind = webviews.OfferLink
			case "verify":
				kind = webviews.OfferVerify
			}
			steps = append(steps, webviews.StartStep{
				Num:       st.Num,
				Title:     st.Title,
				Detail:    st.Detail,
				Done:      st.Done,
				Primary:   st.Primary,
				OfferKind: kind,
				OfferLbl:  st.OfferLabel,
				OfferHref: st.OfferWebHref,
			})
		}
		startGuide = &webviews.StartGuide{Done: proj.StartGuide.Done, Steps: steps}
	}

	var syncNotice *webviews.SyncNotice
	if proj.SyncNotice != nil {
		var kind webviews.SyncNoticeKind
		switch proj.SyncNotice.Kind {
		case "paused":
			kind = webviews.SyncNoticePaused
		case "off":
			kind = webviews.SyncNoticeOff
		case "needs-tap":
			kind = webviews.SyncNoticeNeedsTap
		}
		if kind != "" {
			syncNotice = &webviews.SyncNotice{
				Kind: kind,
				Text: proj.SyncNotice.Text,
			}
		}
	}

	var boardBanner *webviews.BoardOverviewBanner
	if proj.BoardNeeds != nil {
		boardBanner = &webviews.BoardOverviewBanner{
			Count:       proj.BoardNeeds.Count,
			TopHeadline: proj.BoardNeeds.TopHeadline,
			TopContext:  proj.BoardNeeds.TopContext,
		}
	}

	repairs := make([]webviews.HookRepairRow, 0, len(proj.Repairs))
	for _, rep := range proj.Repairs {
		repairs = append(repairs, webviews.HookRepairRow{
			Name:   rep.Name,
			Script: rep.Script,
			Action: rep.Action,
			Why:    rep.Why,
		})
	}

	held := make([]webviews.HeldUpdate, 0, len(proj.HeldUpdates))
	for _, h := range proj.HeldUpdates {
		held = append(held, webviews.HeldUpdate{
			Name:   h.Name,
			Href:   h.WebHref,
			Reason: h.Reason,
			Source: normalizeGitHubSourceDisplay(h.Source),
			Flags:  h.Flags,
		})
	}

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
	proj := ui.ProjectProposalHomeNotices(waiting)
	if len(proj) == 0 {
		return nil
	}
	out := make([]webviews.Notice, 0, len(proj))
	for _, n := range proj {
		out = append(out, webviews.Notice{
			Text:     n.Text,
			Href:     n.WebHref,
			Action:   n.Action,
			Category: webviews.NoticeCategory(n.Category),
		})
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

	manifest, _, err := hubapi.BuildManifest(s.state.Sources, wr.Repo, latest.Number+1, wr.CurrentOrigin(), wr.CurrentSigner().OwnerKeys(), nowUnix())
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
	ceremonyID, challenge, expiresAt, err := wr.Delegation.StartCeremony(wr.CurrentOrigin(), sessKey, nowUnix(), nil)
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
	res, err := wr.Delegation.FinishCeremony(ceremonyID, sessKey, req.Credential, wr.CurrentOrigin(), wr.CurrentSigner(), nowUnix(), true)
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
	if err := hubapi.PauseSyncDelegation(s.state); err != nil {
		s.writeOpsError(w, r, err)
		return
	}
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
	manifest, skipped, err := hubapi.BuildManifest(s.state.Sources, wr.Repo, nextNum, wr.CurrentOrigin(), wr.CurrentSigner().OwnerKeys(), nowUnix())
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
	curSigner := wr.CurrentSigner()
	if curSigner == nil {
		writeJSONError(w, http.StatusForbidden, "That signature didn't check out, so nothing was sent.")
		return
	}
	verified, err := signer.VerifyRelease(signed, curSigner.OwnerKeys(), wr.CurrentOrigin(), wr.RPID())
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "That signature didn't check out, so nothing was sent.")
		return
	}
	sc, err := mcrypto.ExtractAssertionSignCount(sig)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "That signature didn't check out, so nothing was sent.")
		return
	}
	if err := curSigner.RecordAssertionUse(sig.CredentialID, sc); err != nil {
		if errors.Is(err, signer.ErrSignCountReplay) {
			writeJSONError(w, http.StatusForbidden, "That passkey signature counter did not advance, so nothing was sent.")
			return
		}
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

type sendReviewDiffLine struct {
	Class string `json:"class"`
	Text  string `json:"text"`
}

type sendReviewFactPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type sendReviewKeyRow struct {
	Added bool   `json:"added"`
	Text  string `json:"text"`
}

type sendReviewBuildRow struct {
	Target string `json:"target"`
	Text   string `json:"text"`
}

type sendReviewFileView struct {
	Name string `json:"name"`
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
}

type sendReviewHookRow struct {
	New         bool                 `json:"new"`
	Name        string               `json:"name"`
	Place       string               `json:"place,omitempty"`
	Description string               `json:"description,omitempty"`
	When        string               `json:"when,omitempty"`
	Matcher     string               `json:"matcher,omitempty"`
	Link        string               `json:"link,omitempty"`
	NotRunnable bool                 `json:"not_runnable"`
	Carries     []string             `json:"carries,omitempty"`
	Outside     []string             `json:"outside,omitempty"`
	Machines    string               `json:"machines,omitempty"`
	Files       []sendReviewFileView `json:"files,omitempty"`
	Diff        []sendReviewDiffLine `json:"diff,omitempty"`
}

type sendReviewMCPRow struct {
	New         bool                 `json:"new"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Flag        string               `json:"flag,omitempty"`
	Notes       []string             `json:"notes,omitempty"`
	Facts       []sendReviewFactPair `json:"facts,omitempty"`
	Diff        []sendReviewDiffLine `json:"diff,omitempty"`
}

type sendReviewRiskLine struct {
	Place  string `json:"place"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

type sendReviewRisk struct {
	Summary string               `json:"summary"`
	Items   []sendReviewRiskLine `json:"items"`
}

type sendReviewFlaggedFile struct {
	Name string         `json:"name"`
	Risk sendReviewRisk `json:"risk"`
}

type sendReviewOthers struct {
	Line  string   `json:"line"`
	Names []string `json:"names"`
}

type sendReviewPayload struct {
	ID        string                  `json:"id"`
	Number    uint64                  `json:"number"`
	Code      string                  `json:"code"`
	Summary   string                  `json:"summary"`
	Note      string                  `json:"note"`
	Keys      []sendReviewKeyRow      `json:"keys"`
	Trusted   []string                `json:"trusted"`
	Builds    []sendReviewBuildRow    `json:"builds"`
	Hooks     []sendReviewHookRow     `json:"hooks"`
	MCP       []sendReviewMCPRow      `json:"mcp"`
	Flagged   []sendReviewFlaggedFile `json:"flagged"`
	Others    *sendReviewOthers       `json:"others"`
	NeedsLook bool                    `json:"needs_look"`
}

func (s *Server) buildSendReviewPayload(pr *pendingSendReview) sendReviewPayload {
	digest := sha256.Sum256(pr.manifestBytes)
	trusted := make([]string, 0)
	if s.state != nil && s.state.Writer != nil {
		if curSigner := s.state.Writer.CurrentSigner(); curSigner != nil {
			for _, k := range curSigner.Keys() {
				trusted = append(trusted, k.Name)
			}
		}
	}
	sort.Strings(trusted)

	keys := make([]sendReviewKeyRow, 0, len(pr.review.Keys))
	for _, kc := range pr.review.Keys {
		keys = append(keys, sendReviewKeyRow{
			Added: kc.Kind == "added",
			Text:  kc.Text,
		})
	}

	builds := make([]sendReviewBuildRow, 0, len(pr.review.Builds))
	for _, bc := range pr.review.Builds {
		builds = append(builds, sendReviewBuildRow{
			Target: bc.Target,
			Text:   bc.Text(),
		})
	}

	hooks := make([]sendReviewHookRow, 0, len(pr.review.Hooks)+len(pr.extraHooks))
	for _, hc := range pr.review.Hooks {
		var files []sendReviewFileView
		for _, f := range hc.Files {
			files = append(files, sendReviewFileView{Name: f.Name, Text: f.Text, Note: f.Note})
		}
		var diff []sendReviewDiffLine
		for _, dl := range hc.Diff {
			diff = append(diff, sendReviewDiffLine{Class: dl.Class, Text: dl.Text})
		}
		hooks = append(hooks, sendReviewHookRow{
			New:         hc.New,
			Name:        hc.Name,
			Place:       hc.Place,
			When:        hc.When,
			Link:        hc.Link,
			NotRunnable: hc.NotRunnable || pr.nonRunnableHooks[hc.Name] || pr.nonRunnableHooks[hc.Place],
			Files:       files,
			Diff:        diff,
		})
	}
	for _, eh := range pr.extraHooks {
		var files []sendReviewFileView
		for _, f := range eh.Files {
			files = append(files, sendReviewFileView{Name: f.Name, Text: f.Text, Note: f.Note})
		}
		var diff []sendReviewDiffLine
		for _, dl := range eh.Diff {
			diff = append(diff, sendReviewDiffLine{Class: dl.Class, Text: dl.Text})
		}
		hooks = append(hooks, sendReviewHookRow{
			New:         eh.New,
			Name:        eh.Name,
			Place:       eh.Place,
			Description: eh.Description,
			When:        eh.When,
			Matcher:     eh.Matcher,
			Link:        eh.Link,
			NotRunnable: eh.NotRunnable,
			Carries:     slices.Clone(eh.Carries),
			Outside:     slices.Clone(eh.Outside),
			Machines:    eh.Machines,
			Files:       files,
			Diff:        diff,
		})
	}

	mcpRows := make([]sendReviewMCPRow, 0, len(pr.review.MCP))
	for _, mc := range pr.review.MCP {
		var diff []sendReviewDiffLine
		for _, dl := range mc.Diff {
			diff = append(diff, sendReviewDiffLine{Class: dl.Class, Text: dl.Text})
		}
		var flag string
		if mc.Kind == "hub" {
			flag = "Runs on the hub. Can use the network, read what Mixtape shows, and reach other services on this machine."
		}
		var facts []sendReviewFactPair
		if mc.Action == "added" && (mc.Kind == "remote" || mc.Kind == "hub") {
			if mc.Kind == "hub" {
				facts = append(facts, sendReviewFactPair{Key: "Kind", Value: "hub: runs on the hub, reached through its gateway"})
			} else {
				facts = append(facts, sendReviewFactPair{Key: "Kind", Value: "remote: reached through the hub's gateway"})
			}
			for _, dl := range mc.Diff {
				line := strings.TrimPrefix(dl.Text, "+")
				if k, v, hasEq := strings.Cut(line, " = "); hasEq {
					k = strings.TrimSpace(k)
					v = strings.TrimSpace(v)
					switch k {
					case "url":
						facts = append(facts, sendReviewFactPair{Key: "URL", Value: fmt.Sprintf("%q", v)})
					case "command":
						facts = append(facts, sendReviewFactPair{Key: "Runs", Value: v})
					case "key":
						facts = append(facts, sendReviewFactPair{Key: "Key", Value: v + " from the hub's keystore, sent as Authorization: Bearer"})
					}
				}
			}
			facts = append(facts, sendReviewFactPair{Key: "Agents get", Value: "Gateway address and token file (Claude Code, OpenCode, Pi); never a key"})
			diff = nil
		}
		mcpRows = append(mcpRows, sendReviewMCPRow{
			New:         mc.Action == "added",
			Name:        mc.Name,
			Description: mc.Summary,
			Flag:        flag,
			Facts:       facts,
			Diff:        diff,
		})
	}

	flagged := make([]sendReviewFlaggedFile, 0, len(pr.review.Flagged))
	for _, ff := range pr.review.Flagged {
		r := webviews.RiskOf(ff.Flags)
		items := make([]sendReviewRiskLine, 0, len(r.Items))
		for _, it := range r.Items {
			items = append(items, sendReviewRiskLine{
				Place:  it.Place,
				Label:  it.Label,
				Reason: it.Reason,
			})
		}
		flagged = append(flagged, sendReviewFlaggedFile{
			Name: ff.Path,
			Risk: sendReviewRisk{
				Summary: r.Summary,
				Items:   items,
			},
		})
	}

	var others *sendReviewOthers
	if line := pr.review.Others.Line(); line != "" {
		names := pr.review.Others.Names()
		if names == nil {
			names = []string{}
		}
		others = &sendReviewOthers{
			Line:  line,
			Names: names,
		}
	}

	return sendReviewPayload{
		ID:        pr.id,
		Number:    pr.number,
		Code:      fmt.Sprintf("%x", digest[:4]),
		Summary:   pr.summary,
		Note:      pr.note,
		Keys:      keys,
		Trusted:   trusted,
		Builds:    builds,
		Hooks:     hooks,
		MCP:       mcpRows,
		Flagged:   flagged,
		Others:    others,
		NeedsLook: pr.needsLook(),
	}
}

func (p sendReviewPayload) toWebviewsPage(page webviews.Page, next, back string) webviews.SendReviewPage {
	secNum := 0
	nextSec := func() string {
		secNum++
		return romanNum(secNum)
	}

	var keys []webviews.ReviewKeyRow
	for _, kc := range p.Keys {
		keys = append(keys, webviews.ReviewKeyRow{
			Added: kc.Added,
			Text:  kc.Text,
		})
	}
	if len(keys) > 0 {
		_ = nextSec()
	}

	var builds []webviews.ReviewBuildRow
	var buildsNum string
	for _, bc := range p.Builds {
		builds = append(builds, webviews.ReviewBuildRow{
			Target: bc.Target,
			Text:   bc.Text,
		})
	}
	if len(builds) > 0 {
		buildsNum = nextSec()
	}

	var hooks []webviews.ReviewHookRow
	var hooksNum string
	for _, hc := range p.Hooks {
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
			Description: hc.Description,
			When:        hc.When,
			Matcher:     hc.Matcher,
			Link:        hc.Link,
			NotRunnable: hc.NotRunnable,
			Carries:     slices.Clone(hc.Carries),
			Outside:     slices.Clone(hc.Outside),
			Machines:    hc.Machines,
			Files:       files,
			Diff:        diff,
		})
	}
	if len(hooks) > 0 {
		hooksNum = nextSec()
	}

	var mcpRows []webviews.ReviewMCPRow
	var mcpNum string
	for _, mc := range p.MCP {
		var facts []webviews.FactPair
		for _, fp := range mc.Facts {
			facts = append(facts, webviews.FactPair{Key: fp.Key, Value: fp.Value})
		}
		var diff []webviews.DiffLine
		for _, dl := range mc.Diff {
			diff = append(diff, webviews.DiffLine{Class: dl.Class, Text: dl.Text})
		}
		mcpRows = append(mcpRows, webviews.ReviewMCPRow{
			New:         mc.New,
			Name:        mc.Name,
			Description: mc.Description,
			Flag:        mc.Flag,
			Notes:       slices.Clone(mc.Notes),
			Facts:       facts,
			Diff:        diff,
		})
	}
	if len(mcpRows) > 0 {
		mcpNum = nextSec()
	}

	var flagged []webviews.ReviewFlaggedFile
	var flaggedNum string
	for _, ff := range p.Flagged {
		items := make([]webviews.RiskLine, 0, len(ff.Risk.Items))
		for _, it := range ff.Risk.Items {
			items = append(items, webviews.RiskLine{
				Place:  it.Place,
				Label:  it.Label,
				Reason: it.Reason,
			})
		}
		flagged = append(flagged, webviews.ReviewFlaggedFile{
			Name: ff.Name,
			Risk: webviews.Risk{
				Summary: ff.Risk.Summary,
				Items:   items,
			},
		})
	}
	if len(flagged) > 0 {
		flaggedNum = nextSec()
	}

	var others *webviews.OthersView
	if p.Others != nil {
		others = &webviews.OthersView{
			Line:  p.Others.Line,
			Names: slices.Clone(p.Others.Names),
		}
	}

	return webviews.SendReviewPage{
		Page:       page,
		ID:         p.ID,
		Next:       next,
		Back:       back,
		Code:       p.Code,
		Keys:       keys,
		Trusted:    slices.Clone(p.Trusted),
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
	}
}

func (s *Server) handleAPISendReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Pragma", "no-cache")
	sessKey, _, ok := s.requireUISession(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{
			"error": "invalid_origin",
		})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{
			"error": "Review request not found or expired.",
		})
		return
	}
	now := webauth.Now()
	s.pendingMu.Lock()
	pr, found := s.sendReview[id]
	valid := false
	if found && pr != nil {
		if now.Sub(pr.createdAt) > 10*time.Minute {
			delete(s.sendReview, id)
		} else if webauth.SameSecret(pr.sessionKey, sessKey) {
			valid = true
			pr.shown = true
		}
	}
	s.pendingMu.Unlock()
	if !valid || pr == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{
			"error": "Review request not found or expired.",
		})
		return
	}
	payload := s.buildSendReviewPayload(pr)
	s.writeUINoStoreJSON(w, http.StatusOK, payload)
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
	payload := s.buildSendReviewPayload(pr)
	s.renderPage(w, "send_review.html", payload.toWebviewsPage(page, pr.next, pr.back))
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
