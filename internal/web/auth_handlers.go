package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	confirmCookiesOn         = "cookies_on"
	confirmCookiesBlocklist  = "cookies_blocklist"
	confirmCookiesRevokeAll  = "cookies_revoke_all"
	confirmDream             = "dream_config"
	confirmSetKey            = "set_key"
	confirmBringInKey        = "bring_in_key"
	confirmDropKeyPrefix     = "drop_key:"
	confirmApprovePrefix     = "approve_proposal:"
	confirmRevokeGWPrefix    = "revoke_gateway:"
	confirmAgentTwoWayPrefix = "agent_two_way:"
)

func (s *Server) storeRegFlow(flowID string, reg *signer.PasskeyRegistration) {
	s.flowMu.Lock()
	defer s.flowMu.Unlock()
	now := webauth.Now()
	for k, v := range s.regFlows {
		if !v.expires.After(now) {
			delete(s.regFlows, k)
		}
	}
	s.regFlows[flowID] = regFlowState{reg: reg, expires: now.Add(webauth.FlowTTL)}
}

func (s *Server) takeRegFlow(flowID string) (*signer.PasskeyRegistration, bool) {
	s.flowMu.Lock()
	defer s.flowMu.Unlock()
	entry, ok := s.regFlows[flowID]
	if ok {
		delete(s.regFlows, flowID)
	}
	if !ok || !entry.expires.After(webauth.Now()) || entry.reg == nil {
		return nil, false
	}
	return entry.reg, true
}

func (s *Server) storeAuthFlow(flowID string, auth *signer.PasskeyAuthentication) {
	s.flowMu.Lock()
	defer s.flowMu.Unlock()
	now := webauth.Now()
	for k, v := range s.authFlows {
		if !v.expires.After(now) {
			delete(s.authFlows, k)
		}
	}
	s.authFlows[flowID] = authFlowState{auth: auth, expires: now.Add(webauth.FlowTTL)}
}

func (s *Server) takeAuthFlow(flowID string) (*signer.PasskeyAuthentication, bool) {
	s.flowMu.Lock()
	defer s.flowMu.Unlock()
	entry, ok := s.authFlows[flowID]
	if ok {
		delete(s.authFlows, flowID)
	}
	if !ok || !entry.expires.After(webauth.Now()) || entry.auth == nil {
		return nil, false
	}
	return entry.auth, true
}

func (s *Server) handleSignInPage(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	wr := s.state.Writer
	next := webauth.SafeNext(r.URL.Query().Get("next"))
	if _, ok := wr.Auth.Session(r.Header); ok {
		http.Redirect(w, r, next, http.StatusSeeOther) // #nosec G710 -- next validated via webauth.SafeNext
		return
	}
	var mode webviews.SignInMode
	switch {
	case wr.CurrentSigner().HasKeys():
		mode = webviews.SignInModeSignIn
	case s.state.PasskeyOnly:
		mode = webviews.SignInModeSetupRequired
	case wr.FirstRunOpen():
		mode = webviews.SignInModeFirstRun
	default:
		mode = webviews.SignInModeClosed
	}
	title := "Welcome to Mixtape"
	if mode == webviews.SignInModeSignIn {
		title = "Sign in"
	}
	s.renderSignIn(w, r, mode, title, next, "")
}

func (s *Server) renderSignIn(w http.ResponseWriter, r *http.Request, mode webviews.SignInMode, title, next, token string) {
	wr := s.state.Writer
	var page webviews.Page
	if s.state.PasskeyOnly {
		if _, ok := wr.Auth.Session(r.Header); !ok {
			// Fail-closed: never expose hub name, nav, projects, machines, or problem counts before login.
			page = webviews.Page{
				Title:       title,
				Section:     "/signin",
				CanSignIn:   true,
				PasskeyOnly: true,
			}
		}
	}
	if page.Title == "" {
		frame, err := s.state.Frame()
		if err != nil {
			writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
			return
		}
		page = s.buildFramePage(r.Header, "/signin", title, frame)
	}
	login := ""
	if !s.state.PasskeyOnly {
		login = safeTailscaleLogin(r.Header)
	}
	s.renderPage(w, "signin.html", webviews.SignInPage{
		Page:     page,
		Mode:     mode,
		Login:    login,
		TimeLeft: hubapi.HoursMinutes(wr.FirstRunMinutesLeft()),
		Token:    token,
		Next:     next,
	})
}

func (s *Server) handleSetupLink(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("setup_link", webauth.LimitSetupLink, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	token := r.PathValue("token")
	if !hubapi.IsSetupLinkValid(wr.StateDir, token) {
		writePlain(w, http.StatusNotFound, "This setup link has expired or was already used. On the hub, run: mxtp hub setup\n")
		return
	}
	s.renderSignIn(w, r, webviews.SignInModeSetupLink, "Add a passkey", "/settings", token)
}

type enrolStartReq struct {
	Name  string `json:"name"`
	Token string `json:"token"`
	Grant string `json:"grant"`
}

func (s *Server) handleEnrolStart(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if _, signedIn := wr.Auth.Session(r.Header); !signedIn {
		if !wr.Auth.Limits.Allow("enrol_start", webauth.LimitEnrolStart, webauth.RateWindow) {
			webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
			return
		}
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	var req enrolStartReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid enrolment request.")
		return
	}

	var (
		addedBy   string
		authority webauth.Authority
	)
	switch {
	case req.Token != "":
		if !hubapi.IsSetupLinkValid(wr.StateDir, req.Token) {
			writeJSONError(w, http.StatusForbidden, "This setup link has expired or was already used. Run mxtp hub setup for a new one.")
			return
		}
		addedBy = "setup link"
		authority = webauth.Authority{Kind: webauth.AuthoritySetupLink, Token: webauth.NewSecretString(req.Token)}
	case wr.CurrentSigner().HasKeys():
		sessKey, _, ok := wr.Auth.ValidateSessionAndCSRF(r.Header, wr.CurrentOrigin(), csrfHeader(r.Header))
		if !ok {
			writeJSONError(w, http.StatusForbidden, "Sign in to add another passkey.")
			return
		}
		if !wr.Auth.UseGrant(req.Grant, sessKey, webauth.ConfirmEnrol) {
			writeJSONError(w, http.StatusForbidden, "Confirm with a passkey you already have, then add the new one.")
			return
		}
		addedBy = "signed in"
		authority = webauth.Authority{Kind: webauth.AuthoritySession, Token: webauth.NewSecretString(sessKey)}
	case !s.state.PasskeyOnly && wr.FirstRunOpen():
		addedBy = safeTailscaleLogin(r.Header)
		authority = webauth.Authority{Kind: webauth.AuthorityFirstRun}
	case s.state.PasskeyOnly:
		writeJSONError(w, http.StatusForbidden, "A one-time setup link is required to register your first passkey. On the hub, run mxtp hub setup for a link.")
		return
	default:
		writeJSONError(w, http.StatusForbidden, "The first-run window has closed. On the hub, run mxtp hub setup for a link.")
		return
	}

	options, regState, err := wr.CurrentSigner().StartEnrol()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	flowTok := wr.Auth.StartFlow(webauth.Flow{
		Kind:      webauth.FlowEnrol,
		Name:      req.Name,
		AddedBy:   addedBy,
		Authority: authority,
	})
	flowID := flowTok.Expose()
	s.storeRegFlow(flowID, regState)
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"flow":    flowID,
		"options": options,
	})
}

type enrolFinishReq struct {
	Flow       string                             `json:"flow"`
	Credential signer.RegisterPublicKeyCredential `json:"credential"`
}

func (s *Server) handleEnrolFinish(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if _, signedIn := wr.Auth.Session(r.Header); !signedIn {
		if !wr.Auth.Limits.Allow("enrol_finish", webauth.LimitEnrolFinish, webauth.RateWindow) {
			webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
			return
		}
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	var req enrolFinishReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid enrolment payload.")
		return
	}
	flow, ok := wr.Auth.TakeFlow(req.Flow)
	regState, hasReg := s.takeRegFlow(req.Flow)
	if !ok || flow.Kind != webauth.FlowEnrol || !hasReg {
		writeJSONError(w, http.StatusForbidden, "That passkey request expired. Try again.")
		return
	}

	var stillAllowed bool
	switch flow.Authority.Kind {
	case webauth.AuthorityFirstRun:
		stillAllowed = !s.state.PasskeyOnly && wr.FirstRunOpen()
	case webauth.AuthoritySetupLink:
		redeemed, rErr := hubapi.RedeemSetupLink(wr.StateDir, flow.Authority.Token.Expose())
		if rErr != nil {
			writeJSONError(w, http.StatusBadRequest, rErr.Error())
			return
		}
		stillAllowed = redeemed
	case webauth.AuthoritySession:
		curSess, hasSess := wr.Auth.SessionKey(r.Header)
		stillAllowed = hasSess && webauth.SameSecret(curSess, flow.Authority.Token.Expose())
	}
	if !stillAllowed {
		writeJSONError(w, http.StatusForbidden, "This setup has already been used or has expired.")
		return
	}

	key, err := wr.CurrentSigner().FinishEnrol(req.Credential, regState, flow.Name, flow.AddedBy)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()

	verify := flow.Authority.Kind != webauth.AuthoritySession && wr.Delegation.WantsActivation(nowUnix())
	if flow.Authority.Kind == webauth.AuthoritySession {
		wr.Auth.MarkVerified(flow.Authority.Token.Expose())
	} else {
		sessTok := wr.Auth.SignIn(key.ID, "")
		w.Header().Set("Set-Cookie", wr.Auth.SetCookieHeader(sessTok))
	}
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"next":   "/settings",
		"verify": verify,
	})
}

type nextReq struct {
	Next string `json:"next"`
}

func (s *Server) handleSignInStart(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("signin_start", webauth.LimitSignInStart, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	var req nextReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		// Allow empty body.
		req = nextReq{}
	}
	next := webauth.SafeNext(req.Next)
	keys := wr.CurrentSigner().OwnerKeys()
	if len(keys) > 0 && wr.Delegation.WantsActivation(nowUnix()) {
		bind := webauth.Token()
		pending, digest, _, err := wr.Delegation.StartSignInCeremony(wr.CurrentOrigin(), bind, nowUnix(), nil)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		options := map[string]any{
			"publicKey": map[string]any{
				"challenge":        signer.B64URL(digest[:]),
				"rpId":             wr.RPID(),
				"allowCredentials": allowCredentialsFor(wr),
				"userVerification": "required",
				"timeout":          120_000,
			},
		}
		flowTok := wr.Auth.StartFlow(webauth.Flow{
			Kind:    webauth.FlowSignInSync,
			Pending: webauth.NewSecretString(pending),
			Bind:    webauth.NewSecretString(bind),
			Next:    next,
		})
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"flow":    flowTok.Expose(),
			"options": options,
		})
		return
	}

	options, authState, err := wr.CurrentSigner().StartSignIn()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if options == nil || authState == nil {
		writeJSONError(w, http.StatusForbidden, "No passkey yet. Add one with the setup code.")
		return
	}
	flowTok := wr.Auth.StartFlow(webauth.Flow{
		Kind: webauth.FlowSignIn,
		Next: next,
	})
	flowID := flowTok.Expose()
	s.storeAuthFlow(flowID, authState)
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"flow":    flowID,
		"options": options,
	})
}

type signInFinishReq struct {
	Flow       string                     `json:"flow"`
	Credential signer.PublicKeyCredential `json:"credential"`
}

func assertionFromPublicKeyCredential(c signer.PublicKeyCredential) mcrypto.Assertion {
	credID := c.RawID
	if credID == "" {
		credID = c.ID
	}
	return mcrypto.Assertion{
		CredentialID:      credID,
		AuthenticatorData: c.Response.AuthenticatorData,
		ClientDataJSON:    c.Response.ClientDataJSON,
		Signature:         c.Response.Signature,
	}
}

func (s *Server) handleSignInFinish(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("signin_finish", webauth.LimitSignInFinish, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	var req signInFinishReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid sign-in payload.")
		return
	}
	flow, ok := wr.Auth.TakeFlow(req.Flow)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "That sign-in expired. Try again.")
		return
	}

	var keyID string
	switch flow.Kind {
	case webauth.FlowSignIn:
		authState, hasAuth := s.takeAuthFlow(req.Flow)
		if !hasAuth {
			writeJSONError(w, http.StatusForbidden, "That sign-in expired. Try again.")
			return
		}
		key, err := wr.CurrentSigner().FinishSignIn(req.Credential, authState)
		if err != nil {
			writeJSONError(w, http.StatusForbidden, "That passkey didn't check out.")
			return
		}
		keyID = key.ID
	case webauth.FlowSignInSync:
		assertion := assertionFromPublicKeyCredential(req.Credential)
		res, err := wr.Delegation.FinishCeremony(
			flow.Pending.Expose(),
			flow.Bind.Expose(),
			assertion,
			wr.CurrentOrigin(),
			wr.CurrentSigner(),
			nowUnix(),
			false,
		)
		if err != nil {
			writeJSONError(w, http.StatusForbidden, "That passkey didn't check out.")
			return
		}
		if res.Activated {
			s.state.UIEvents.Bump()
			if wr.Releases.Latest() == nil {
				hubapi.TryAutoRelease(r.Context(), s.state)
			} else {
				hubapi.NudgeSync(s.state)
			}
		}
		found := false
		for _, k := range wr.CurrentSigner().Keys() {
			if k.ID == assertion.CredentialID {
				keyID = k.ID
				found = true
				break
			}
		}
		if !found {
			writeJSONError(w, http.StatusForbidden, "That passkey didn't check out.")
			return
		}
	case webauth.FlowEnrol, webauth.FlowConfirm:
		writeJSONError(w, http.StatusForbidden, "That sign-in expired. Try again.")
		return
	default:
		writeJSONError(w, http.StatusForbidden, "That sign-in expired. Try again.")
		return
	}

	notice := ""
	if added, err := wr.CurrentSigner().TakeNewKeys(keyID); err == nil && len(added) > 0 {
		parts := make([]string, 0, len(added))
		for _, k := range added {
			parts = append(parts, fmt.Sprintf("A passkey was added: %s, %s.", k.Name, formatDay(k.Added)))
		}
		notice = strings.Join(parts, " ")
	}
	sessTok := wr.Auth.SignIn(keyID, notice)
	w.Header().Set("Set-Cookie", wr.Auth.SetCookieHeader(sessTok))
	writeJSONNoCompress(w, http.StatusOK, map[string]string{
		"next": webauth.SafeNext(flow.Next),
	})
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request) {
	_, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	wr.Auth.SignOut(r.Header)
	w.Header().Set("Set-Cookie", wr.Auth.ClearCookieHeader())
	to := "/"
	if s.state.PasskeyOnly {
		to = "/signin"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) knownConfirmAction(action string) bool {
	if s.state == nil || s.state.Writer == nil {
		return false
	}
	wr := s.state.Writer
	switch action {
	case webauth.ConfirmEnrol,
		webauth.ConfirmCreateToken,
		webauth.ConfirmPasskeyWindow,
		webauth.ConfirmImportRemoteHook,
		webauth.ConfirmImportToolSkill,
		webauth.ConfirmImportAllSkills,
		webauth.ConfirmHubUpdate,
		webauth.ConfirmTunnelConfig,
		webauth.ConfirmRecoveryGenerate,
		webauth.ConfirmRecoveryRevoke,
		webauth.ConfirmUnlockEdit,
		confirmDream,
		confirmSetKey,
		confirmBringInKey:
		return true
	case confirmCookiesOn, confirmCookiesBlocklist, confirmCookiesRevokeAll:
		return s.state.Cookies != nil
	}
	if keyID, ok := strings.CutPrefix(action, "remove_key:"); ok {
		for _, k := range wr.CurrentSigner().Keys() {
			if k.ID == keyID {
				return true
			}
		}
		return false
	}
	if name, ok := strings.CutPrefix(action, confirmDropKeyPrefix); ok {
		return name != "" && s.state.Gateway != nil && s.state.Gateway.Keystore() != nil && s.state.Gateway.Keystore().Exists(name)
	}
	if propID, ok := strings.CutPrefix(action, confirmApprovePrefix); ok {
		prop, exists := wr.Proposals.Get(propID)
		return exists && prop.State == catalog.ProposalWaiting
	}
	if clientID, ok := strings.CutPrefix(action, confirmRevokeGWPrefix); ok && s.state.Gateway != nil {
		for _, rec := range s.state.Gateway.Tokens.List() {
			if rec.Active() && rec.Client == clientID {
				return true
			}
		}
	}
	if rawSlug, ok := strings.CutPrefix(action, confirmAgentTwoWayPrefix); ok {
		slug, err := kernel.NewSlug(rawSlug)
		if err != nil {
			return false
		}
		snap, snapErr := s.state.Snapshot()
		if snapErr != nil || snap == nil {
			return false
		}
		_, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, slug)
		return found
	}
	return false
}

type confirmStartReq struct {
	Action string `json:"action"`
}

func (s *Server) handleConfirmStart(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	var req confirmStartReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid confirmation request.")
		return
	}

	// Single-lock fail-closed resolution for app_confirm:<id> (REV-160b / REV-160c).
	known, freshTap := wr.Auth.ResolveConfirmAction(req.Action, s.knownConfirmAction)
	if !known {
		writeJSONError(w, http.StatusBadRequest, "That confirmation expired or was already used. Start the action again.")
		return
	}
	if !freshTap && wr.Auth.IsVerified(sessKey) {
		grant := wr.Auth.Grant(sessKey, req.Action)
		writeJSONNoCompress(w, http.StatusOK, map[string]string{
			"grant": grant.Expose(),
		})
		return
	}

	options, authState, err := wr.CurrentSigner().StartSignIn()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if options == nil || authState == nil {
		writeJSONError(w, http.StatusForbidden, "No passkey yet.")
		return
	}
	flowTok := wr.Auth.StartFlow(webauth.Flow{
		Kind:       webauth.FlowConfirm,
		Action:     req.Action,
		SessionKey: webauth.NewSecretString(sessKey),
	})
	flowID := flowTok.Expose()
	s.storeAuthFlow(flowID, authState)
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"flow":    flowID,
		"options": options,
	})
}

func (s *Server) handleConfirmFinish(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	var req signInFinishReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid confirmation payload.")
		return
	}
	flow, hasFlow := wr.Auth.TakeFlow(req.Flow)
	authState, hasAuth := s.takeAuthFlow(req.Flow)
	if !hasFlow || flow.Kind != webauth.FlowConfirm || !hasAuth {
		writeJSONError(w, http.StatusForbidden, "That passkey request expired. Try again.")
		return
	}
	if !webauth.SameSecret(sessKey, flow.SessionKey.Expose()) {
		writeJSONError(w, http.StatusForbidden, "Sign in again first.")
		return
	}
	if _, err := wr.CurrentSigner().FinishSignIn(req.Credential, authState); err != nil {
		writeJSONError(w, http.StatusForbidden, "That passkey didn't check out.")
		return
	}
	wr.Auth.MarkVerified(sessKey)
	grant := wr.Auth.Grant(sessKey, flow.Action)
	writeJSONNoCompress(w, http.StatusOK, map[string]string{
		"grant": grant.Expose(),
	})
}

// ---------------------------------------------------------------- App Sign-In & Confirm Hand-offs

func (s *Server) handleAppSignInStart(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("app_start", webauth.LimitAppStart, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	if !wr.CurrentSigner().HasKeys() {
		writeJSONError(w, http.StatusForbidden, "This hub has no passkey yet. Set it up in your browser first.")
		return
	}
	var req nextReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		req = nextReq{}
	}
	started := wr.Auth.Handoffs.Start(webauth.SafeNext(req.Next))
	writeJSONNoCompress(w, http.StatusOK, map[string]string{
		"poll":    started.PollSecret.Expose(),
		"approve": strings.TrimRight(wr.CurrentOrigin(), "/") + "/auth/app/approve/" + started.ApprovalID.Expose(),
		"code":    started.Code,
	})
}

type pollReq struct {
	Poll string `json:"poll"`
}

func (s *Server) handleAppSignInPoll(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("app_poll", webauth.LimitAppPoll, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		writeJSONError(w, http.StatusForbidden, "Wrong origin.")
		return
	}
	var req pollReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid poll request.")
		return
	}
	status, next, credID := wr.Auth.Handoffs.Poll(req.Poll, nil)
	switch status {
	case webauth.PollWaiting:
		writeJSONNoCompress(w, http.StatusOK, map[string]bool{"waiting": true})
	case webauth.PollGone:
		writeJSONError(w, http.StatusGone, "That sign-in expired. Try again.")
	case webauth.PollApproved:
		keyValid := false
		for _, k := range wr.CurrentSigner().Keys() {
			if k.ID == credID {
				keyValid = true
				break
			}
		}
		if !keyValid {
			writeJSONError(w, http.StatusForbidden, "That passkey was removed.")
			return
		}
		sessTok := wr.Auth.SignIn(credID, "")
		w.Header().Set("Set-Cookie", wr.Auth.SetCookieHeader(sessTok))
		writeJSONNoCompress(w, http.StatusOK, map[string]string{"next": webauth.SafeNext(next)})
	}
}

func (s *Server) handleAppApprovePage(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	wr := s.state.Writer
	if _, signedIn := wr.Auth.Session(r.Header); !signedIn {
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
		return
	}
	id := r.PathValue("id")
	code := ""
	wr.Auth.Handoffs.Pending(id, func(c string, _ string) { code = c })
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Sign in the desktop app", frame)
	s.renderPage(w, "app_signin.html", webviews.AppSignInPage{
		Page: page,
		ID:   id,
		Code: code,
		Done: false,
	})
}

func (s *Server) handleAppApprovePost(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	id := r.PathValue("id")
	if !wr.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmActionForSignIn(id)) {
		writePlain(w, http.StatusForbidden, "Confirm with a fresh passkey tap first.\n")
		return
	}
	sess, hasSess := wr.Auth.Session(r.Header)
	if !hasSess {
		writePlain(w, http.StatusForbidden, "Sign in again first.\n")
		return
	}
	_, done := wr.Auth.Handoffs.Approve(id, sess.Credential)
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Sign in the desktop app", frame)
	s.renderPage(w, "app_signin.html", webviews.AppSignInPage{
		Page: page,
		ID:   id,
		Code: "",
		Done: done,
	})
}

func (s *Server) handleAppConfirmStart(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("app_confirm_start", webauth.LimitAppStart, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	var req confirmStartReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid confirmation request.")
		return
	}
	if !s.knownConfirmAction(req.Action) {
		writeJSONError(w, http.StatusBadRequest, "Unknown confirmation action.")
		return
	}
	if !webauth.ActionRequiresFreshTap(req.Action) && wr.Auth.IsVerified(sessKey) {
		grant := wr.Auth.Grant(sessKey, req.Action)
		writeJSONNoCompress(w, http.StatusOK, map[string]string{
			"grant": grant.Expose(),
		})
		return
	}
	summary := webauth.DescribeAction(req.Action, func(id string) (string, bool) {
		for _, k := range wr.CurrentSigner().Keys() {
			if k.ID == id {
				return k.Name, true
			}
		}
		return "", false
	})
	started := wr.Auth.ConfirmHandoffs.Start(webauth.NewConfirmPayload(req.Action, summary, sessKey))
	writeJSONNoCompress(w, http.StatusOK, map[string]string{
		"poll":    started.PollSecret.Expose(),
		"approve": strings.TrimRight(wr.CurrentOrigin(), "/") + "/auth/app/confirm/" + started.ApprovalID.Expose(),
		"code":    started.Code,
	})
}

func (s *Server) handleAppConfirmPoll(w http.ResponseWriter, r *http.Request) {
	sessKey, ok := s.requireOwnerHeader(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	if !wr.Auth.Limits.Allow("app_confirm_poll", webauth.LimitAppPoll, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	var req pollReq
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid poll request.")
		return
	}
	status, payload, _ := wr.Auth.ConfirmHandoffs.Poll(req.Poll, func(p webauth.ConfirmPayload) bool {
		return p.MatchesSession(sessKey)
	})
	switch status {
	case webauth.PollWaiting:
		writeJSONNoCompress(w, http.StatusOK, map[string]bool{"waiting": true})
	case webauth.PollGone:
		writeJSONError(w, http.StatusGone, "That confirmation expired. Try again.")
	case webauth.PollApproved:
		grant := wr.Auth.Grant(sessKey, payload.Action)
		writeJSONNoCompress(w, http.StatusOK, map[string]string{"grant": grant.Expose()})
	}
}

func (s *Server) handleAppConfirmPage(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	wr := s.state.Writer
	if _, signedIn := wr.Auth.Session(r.Header); !signedIn {
		http.Redirect(w, r, webauth.SignInHref(r.URL.RequestURI()), http.StatusSeeOther) // #nosec G710 -- SignInHref returns validated relative path
		return
	}
	id := r.PathValue("id")
	var pending *webviews.PendingAppConfirm
	wr.Auth.ConfirmHandoffs.Pending(id, func(code string, p webauth.ConfirmPayload) {
		pending = &webviews.PendingAppConfirm{
			Summary: p.Summary,
			Code:    code,
		}
	})
	label, _ := webauth.VerifyTTLLabel(wr.Auth.VerifyTTLSecs())
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Confirm action", frame)
	s.renderPage(w, "app_confirm.html", webviews.AppConfirmPage{
		Page:              page,
		ID:                id,
		Pending:           pending,
		Done:              false,
		VerifyWindowLabel: label,
	})
}

func (s *Server) handleAppConfirmPost(w http.ResponseWriter, r *http.Request) {
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	id := r.PathValue("id")
	if !wr.Auth.UseGrant(form.Get("grant"), sessKey, webauth.ConfirmActionForHandoff(id)) {
		writePlain(w, http.StatusForbidden, "Confirm with a passkey first.\n")
		return
	}
	_, done := wr.Auth.ConfirmHandoffs.Approve(id, struct{}{})
	label, _ := webauth.VerifyTTLLabel(wr.Auth.VerifyTTLSecs())
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/settings", "Confirm action", frame)
	s.renderPage(w, "app_confirm.html", webviews.AppConfirmPage{
		Page:              page,
		ID:                id,
		Pending:           nil,
		Done:              done,
		VerifyWindowLabel: label,
	})
}

func (s *Server) handlePasskeysRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/settings#passkeys", http.StatusSeeOther)
}

func (s *Server) handleConfirmRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// ---------------------------------------------------------------- Live UI SSE & Hub Self-Updater

func (s *Server) handleUIEvents(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.UIEvents == nil {
		writePlain(w, http.StatusServiceUnavailable, "Live events are unavailable.\n")
		return
	}
	var authStore *webauth.Auth
	if s.state.Writer != nil {
		authStore = s.state.Writer.Auth
	}
	s.state.UIEvents.ServeHTTPStream(w, r, webauth.UIStreamDeps{
		PasskeyOnly: s.state.PasskeyOnly,
		Auth:        authStore,
		TailscaleAllowed: func(req *http.Request) bool {
			if s.access.Mode != hubapi.AccessModeTailscale {
				return true
			}
			allowed, err := s.access.AllowsTailscale(req)
			return err == nil && allowed
		},
	})
}

func (s *Server) buildsWaitingCount() int {
	if s.state == nil || s.state.Writer == nil {
		return 0
	}
	wr := s.state.Writer
	latest := wr.Releases.Latest()
	if latest == nil {
		return 0
	}
	m, ok := hubapi.DecodeManifest(latest)
	if !ok {
		return 0
	}
	dist := filepath.Join(wr.StateDir, "dist")
	avail := hubapi.ClientBuilds(dist)
	waiting := 0
	for target, build := range avail {
		if m.ClientBuilds[target] != build {
			waiting++
		}
	}
	return waiting
}

type hubUpdateStatusPayload struct {
	webauth.HubUpdateStatus
	BuildsWaiting int `json:"builds_waiting"`
}

func (s *Server) handleUpdatesStatus(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if _, signedIn := s.state.Writer.Auth.Session(r.Header); !signedIn {
		writeJSONError(w, http.StatusUnauthorized, "Sign in with a passkey first.")
		return
	}
	st := s.state.HubUpdater.Status()
	writeJSON(w, http.StatusOK, hubUpdateStatusPayload{
		HubUpdateStatus: st,
		BuildsWaiting:   s.buildsWaitingCount(),
	})
}

func (s *Server) handleUpdatesVersion(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if _, signedIn := s.state.Writer.Auth.Session(r.Header); !signedIn {
		writeJSONError(w, http.StatusUnauthorized, "Sign in with a passkey first.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"version": s.state.HubUpdater.CurrentVersion(),
	})
}

func (s *Server) handleUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	st := s.state.HubUpdater.CheckLatest(r.Context(), false)
	writeJSON(w, http.StatusOK, hubUpdateStatusPayload{
		HubUpdateStatus: st,
		BuildsWaiting:   s.buildsWaitingCount(),
	})
}

func extractUpdateGrant(body []byte, h http.Header) string {
	ct := strings.ToLower(h.Get("Content-Type"))
	if strings.Contains(ct, "application/json") || (len(body) > 0 && body[0] == '{') {
		var parsed struct {
			Grant string `json:"grant"`
		}
		if err := json.Unmarshal(body, &parsed); err == nil {
			return parsed.Grant
		}
	}
	if vals, err := url.ParseQuery(string(body)); err == nil {
		return vals.Get("grant")
	}
	return ""
}

func (s *Server) handleUpdatesApply(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxSmallJSONBytes+1))
	if err != nil || int64(len(raw)) > maxSmallJSONBytes {
		writeJSONError(w, http.StatusBadRequest, "Invalid update request.")
		return
	}
	csrf := csrfHeader(r.Header)
	if csrf == "" {
		if vals, pErr := url.ParseQuery(string(raw)); pErr == nil {
			csrf = vals.Get("csrf")
		}
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.CurrentOrigin(), csrf)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	grant := extractUpdateGrant(raw, r.Header)
	outcome, applyErr := s.confirmApplyHubUpdate(r.Context(), sessKey, grant)
	if applyErr != nil {
		var we *hubapi.WriteError
		switch {
		case errors.Is(applyErr, webauth.ErrUpdateNeedsConfirm):
			writeJSONError(w, http.StatusForbidden, "Confirm with a fresh passkey tap to update Mixtape Hub.")
		case errors.Is(applyErr, webauth.ErrUpdateBusy):
			writeJSONError(w, http.StatusConflict, applyErr.Error())
		case errors.As(applyErr, &we):
			writeJSONError(w, we.HTTPStatus(), we.Error())
		default:
			writeJSONError(w, http.StatusBadGateway, applyErr.Error())
		}
		return
	}
	var managed *string
	if outcome.HubManagedReason != "" {
		m := outcome.HubManagedReason
		managed = &m
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"restarting":         outcome.Restarting,
		"target_version":     outcome.TargetVersion,
		"staged_targets":     outcome.StagedTargets,
		"builds_waiting":     s.buildsWaitingCount(),
		"hub_managed_reason": managed,
	})
}

func (s *Server) setStagedRestartExec(execPath string) {
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	s.restartExecPath = execPath
}

func (s *Server) pendingRestartExecPath() string {
	s.restartMu.Lock()
	p := s.restartExecPath
	s.restartMu.Unlock()
	if p != "" {
		return p
	}
	if s.state == nil || s.state.HubUpdater == nil {
		return ""
	}
	if s.state.HubUpdater.Status().State != webauth.HubUpdateRestarting {
		return ""
	}
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		return ""
	}
	if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && filepath.IsAbs(resolved) {
		exe = resolved
	}
	info, lErr := os.Lstat(exe)
	if lErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return exe
}

func (s *Server) handleUpdatesRestart(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil || s.state.HubUpdater == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxSmallJSONBytes+1))
	if err != nil || int64(len(raw)) > maxSmallJSONBytes {
		writeJSONError(w, http.StatusBadRequest, "Invalid restart request.")
		return
	}
	csrf := csrfHeader(r.Header)
	if csrf == "" {
		if vals, pErr := url.ParseQuery(string(raw)); pErr == nil {
			csrf = vals.Get("csrf")
		}
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.CurrentOrigin(), csrf)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	execPath := s.pendingRestartExecPath()
	if execPath == "" {
		writeJSONError(w, http.StatusConflict, "No Hub update is ready to restart.")
		return
	}
	grant := extractUpdateGrant(raw, r.Header)
	if !s.evaluatePasskeyGate(sessKey, grant, webauth.ConfirmHubUpdate, passkeyGateGrantOnly).Allowed {
		writeJSONError(w, http.StatusForbidden, "Confirm with a fresh passkey tap to restart Mixtape Hub.")
		return
	}
	s.state.HubUpdater.ScheduleRestart(execPath)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": true,
	})
}
