package web

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildPage(r.Header, "/", "Home", snap, "global", false)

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

	problems := make([]webviews.ProblemRow, 0, len(cat.Problems))
	for _, p := range cat.Problems {
		problems = append(problems, webviews.ProblemRow{
			Path:    p.Path,
			Message: p.Message,
		})
	}

	var flagged []webviews.FlaggedItem
	for _, sk := range cat.Skills {
		homeStr := skillHomeKey(sk.Home)
		key := "skill:" + homeStr + ":" + sk.Name.String()
		if _, dismissed := snap.DismissedFlags[key]; dismissed || len(sk.Flags) == 0 {
			continue
		}
		risk := webviews.RiskOf(sk.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Skill",
			Name:    sk.Name.String(),
			Summary: risk.Summary,
			Href:    fmt.Sprintf("/skills/%s/%s", homeStr, sk.Name.String()),
		})
	}
	for _, n := range cat.Memory {
		key := "memory:" + n.Name
		if _, dismissed := snap.DismissedFlags[key]; dismissed || len(n.Flags) == 0 {
			continue
		}
		risk := webviews.RiskOf(n.Flags)
		flagged = append(flagged, webviews.FlaggedItem{
			What:    "Memory",
			Name:    n.Name,
			Summary: risk.Summary,
			Href:    "/memory/" + n.Name,
		})
	}

	var notices []webviews.Notice
	if s.state.Writer != nil {
		waitingProps := s.state.Writer.Proposals.Waiting()
		if len(waitingProps) > 0 {
			notices = append(notices, webviews.Notice{
				Text:     fmt.Sprintf("%s waiting from your machines or agents", webviews.Plural(len(waitingProps), "proposal", "proposals")),
				Href:     "/proposals",
				Action:   "Review",
				Category: webviews.NoticeCategoryIncoming,
			})
		}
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

	var syncNotice *webviews.SyncNotice
	if page.Sync != nil {
		switch *page.Sync {
		case webviews.SyncStatePaused:
			syncNotice = &webviews.SyncNotice{
				Kind: webviews.SyncNoticePaused,
				Text: "Background sync is paused. Resume it in Settings when you want saves to reach your machines automatically.",
			}
		case webviews.SyncStateOff:
			syncNotice = &webviews.SyncNotice{
				Kind: webviews.SyncNoticeOff,
				Text: "Background sync needs one passkey check before saves reach your machines automatically.",
			}
		case webviews.SyncStateHeld:
			syncNotice = &webviews.SyncNotice{
				Kind: webviews.SyncNoticeNeedsTap,
				Text: "Changes are waiting for a passkey tap before they can be sent to your machines.",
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
					topHeadline = item.Headline
					topContext = rep.MachineName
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

	var startGuide *webviews.StartGuide
	if s.state.Writer != nil && !snap.Delivered {
		hasKey := s.state.Writer.Signer.HasKeys()
		syncOn := s.state.Writer.Delegation.IsActive(nowUnix())
		paired := len(s.state.PairedMachines()) > 0
		done := 0
		if hasKey {
			done++
		}
		if syncOn {
			done++
		}
		if paired {
			done++
		}
		steps := []webviews.StartStep{
			{
				Num:       1,
				Title:     "Set up a passkey",
				Detail:    "Your passkey signs updates sent to your machines.",
				Done:      hasKey,
				Primary:   !hasKey,
				OfferKind: offerLinkIf(!hasKey),
				OfferLbl:  "Sign in",
				OfferHref: "/signin",
			},
			{
				Num:       2,
				Title:     "Turn on background sync",
				Detail:    "One tap lets saved changes reach your machines automatically.",
				Done:      syncOn,
				Primary:   hasKey && !syncOn,
				OfferKind: offerVerifyIf(hasKey && !syncOn),
				OfferLbl:  "Turn on sync",
			},
			{
				Num:       3,
				Title:     "Pair a machine",
				Detail:    "Connect a laptop or workstation to receive updates.",
				Done:      paired,
				Primary:   hasKey && syncOn && !paired,
				OfferKind: offerLinkIf(!paired),
				OfferLbl:  "Pair a machine",
				OfferHref: "/machines",
			},
		}
		startGuide = &webviews.StartGuide{Done: done, Steps: steps}
	}

	s.renderPage(w, "overview.html", webviews.OverviewPage{
		Page: page,
		V: webviews.Overview{
			Tiles:    tiles,
			Problems: problems,
			Notices:  notices,
			Flagged:  flagged,
		},
		BoardNeeds: boardBanner,
		Start:      startGuide,
		SyncNotice: syncNotice,
	})
}

func offerLinkIf(cond bool) webviews.OfferKind {
	if cond {
		return webviews.OfferLink
	}
	return webviews.OfferNone
}

func offerVerifyIf(cond bool) webviews.OfferKind {
	if cond {
		return webviews.OfferVerify
	}
	return webviews.OfferNone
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
	inDesktop := strings.Contains(ua, "MixtapeDesktop/")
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
	target, valid := hubapi.ParseAckTarget(form.Get("target"))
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
	target, valid := hubapi.ParseAckTarget(form.Get("target"))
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
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxMarkdownBytes+1))
	if err != nil || int64(len(raw)) > maxMarkdownBytes {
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
	rendered := webviews.RenderPreviewMarkdown(string(raw), memNames)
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
	if len(nums) > 0 {
		nextNum = nums[len(nums)-1] + 1
	}
	manifest, _, err := hubapi.BuildManifest(s.state.Sources, wr.Repo, nextNum, wr.Origin, wr.Signer.OwnerKeys(), nowUnix())
	if err != nil {
		return nil, err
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
	id := webauth.Token()
	pr := &pendingSendReview{
		id:            id,
		number:        nextNum,
		manifestBytes: manifestBytes,
		next:          webauth.SafeNext(next),
		back:          webauth.SafeNext(back),
		sessionKey:    sessKey,
		summary:       fmt.Sprintf("Update #%d", nextNum),
		createdAt:     time.Now(),
	}
	s.pendingMu.Lock()
	now := time.Now()
	for k, v := range s.sendReview {
		if now.Sub(v.createdAt) > 10*time.Minute {
			delete(s.sendReview, k)
		}
	}
	s.sendReview[id] = pr
	s.pendingMu.Unlock()
	return pr, nil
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
	var pr *pendingSendReview
	if req.Pending != "" {
		s.pendingMu.Lock()
		existing, found := s.sendReview[req.Pending]
		s.pendingMu.Unlock()
		if found && time.Since(existing.createdAt) <= 10*time.Minute && webauth.SameSecret(existing.sessionKey, sessKey) {
			pr = existing
		}
	}
	if pr == nil {
		var err error
		pr, err = s.buildPendingSend(sessKey, req.Next, req.Back)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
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
	s.pendingMu.Lock()
	pr, found := s.sendReview[id]
	if found {
		delete(s.sendReview, id)
	}
	s.pendingMu.Unlock()
	if !found || time.Since(pr.createdAt) > 10*time.Minute || !webauth.SameSecret(pr.sessionKey, sessKey) {
		writeJSONError(w, http.StatusBadRequest, "Pending update expired or not found.")
		return
	}
	sig := req.Credential
	if sig.Signature == "" {
		sig = req.Signature
	}
	signed := mcrypto.SignedRelease{
		Number:    pr.number,
		Manifest:  base64.StdEncoding.EncodeToString(pr.manifestBytes),
		Signature: &sig,
	}
	verified, err := signer.VerifyRelease(signed, wr.Signer.OwnerKeys(), wr.Origin, wr.RPID())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Signature verification failed: %v", err))
		return
	}
	if err := wr.Releases.Save(verified); err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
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

func (s *Server) handleSendReviewPage(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	id := r.PathValue("id")
	sessKey, hasSess := s.state.Writer.Auth.SessionKey(r.Header)
	if !hasSess {
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
		return
	}
	s.pendingMu.Lock()
	pr, found := s.sendReview[id]
	s.pendingMu.Unlock()
	if !found || time.Since(pr.createdAt) > 10*time.Minute || !webauth.SameSecret(pr.sessionKey, sessKey) {
		http.Redirect(w, r, "/settings#updates", http.StatusSeeOther)
		return
	}
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Review before sending", frame)
	page.BackHref = pr.back
	digest := sha256.Sum256(pr.manifestBytes)
	trusted := make([]string, 0)
	for _, k := range s.state.Writer.Signer.Keys() {
		trusted = append(trusted, k.Name)
	}
	sort.Strings(trusted)
	s.renderPage(w, "send_review.html", webviews.SendReviewPage{
		Page:    page,
		ID:      pr.id,
		Next:    pr.next,
		Back:    pr.back,
		Code:    fmt.Sprintf("%x", digest[:4]),
		Trusted: trusted,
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
