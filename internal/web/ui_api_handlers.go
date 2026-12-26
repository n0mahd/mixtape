package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const maxUIActionBytes int64 = maxMarkdownBytes + 64*1024

type uiActionRequest struct {
	Action  string                     `json:"action"`
	Target  string                     `json:"target,omitempty"`
	Grant   string                     `json:"grant,omitempty"`
	Payload map[string]json.RawMessage `json:"payload,omitempty"`
}

type uiActionResponse struct {
	OK       bool             `json:"ok"`
	Message  string           `json:"message,omitempty"`
	Redirect string           `json:"redirect,omitempty"`
	Auth     coreui.AuthState `json:"auth"`
	Data     map[string]any   `json:"data,omitempty"`
}

func (s *Server) writeUINoStoreJSON(w http.ResponseWriter, status int, payload any) {
	markCustomCacheControl(w, "no-store")
	w.Header().Set("Cache-Control", "no-store")
	writeJSONNoCompress(w, status, payload)
}

func (s *Server) requireUISession(w http.ResponseWriter, r *http.Request) (string, webauth.Session, bool) {
	hubURL := ""
	if s.state != nil && s.state.Writer != nil {
		hubURL = strings.TrimRight(s.state.Writer.Origin, "/")
	}
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		s.writeUINoStoreJSON(w, http.StatusUnauthorized, map[string]string{
			"error":   "sign_in_required",
			"hub_url": hubURL,
		})
		return "", webauth.Session{}, false
	}
	sessKey, sess, ok := s.state.Writer.Auth.SessionWithKey(r.Header)
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusUnauthorized, map[string]string{
			"error":   "sign_in_required",
			"hub_url": hubURL,
		})
		return "", webauth.Session{}, false
	}
	return sessKey, sess, true
}

// handleAPICSRF serves GET /api/ui/csrf with BREACH-safe no-compress and no-store headers.
func (s *Server) handleAPICSRF(w http.ResponseWriter, r *http.Request) {
	sessKey, sess, ok := s.requireUISession(w, r)
	if !ok {
		return
	}
	masked := webauth.MaskCSRF(sess.CSRF.Expose())
	auth := ui.BuildAuthState(s.state, sessKey, nowUnixSigned())
	s.writeUINoStoreJSON(w, http.StatusOK, map[string]any{
		"csrf": masked,
		"auth": auth,
	})
}

// handleAPIScreen serves GET /api/ui/screen?path=/...&q=...&tab=...&thread=...
func (s *Server) handleAPIScreen(w http.ResponseWriter, r *http.Request) {
	sessKey, sess, ok := s.requireUISession(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	rawPath := strings.TrimSpace(q.Get("path"))
	if rawPath == "" {
		rawPath = "/"
	}
	if !coreui.IsSafeRoute(rawPath) {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_route",
		})
		return
	}
	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:      s.state,
		SessionKey: sessKey,
		Tab:        strings.TrimSpace(q.Get("tab")),
		ThreadID:   strings.TrimSpace(q.Get("thread")),
		NowUnix:    nowUnixSigned(),
	}, rawPath, strings.TrimSpace(q.Get("q")))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ui.ErrInvalidRoute) {
			status = http.StatusBadRequest
		} else if errors.Is(err, ui.ErrNotFound) {
			status = http.StatusNotFound
		}
		s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("X-Mixtape-CSRF", webauth.MaskCSRF(sess.CSRF.Expose()))
	s.writeUINoStoreJSON(w, http.StatusOK, screen)
}

// handleAPIAction serves POST /api/ui/action with passkey session, CSRF, and
// edit-unlock verification gating.
func (s *Server) handleAPIAction(w http.ResponseWriter, r *http.Request) {
	sessKey, sess, ok := s.requireUISession(w, r)
	if !ok {
		return
	}
	wr := s.state.Writer
	if !webauth.SameOrigin(r.Header, wr.Origin) || !webauth.CSRFMatches(sess.CSRF.Expose(), csrfHeader(r.Header)) {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{
			"error": "invalid_csrf",
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUIActionBytes)
	rawBody, err := io.ReadAll(r.Body)
	defer clear(rawBody)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
			"error": "request body too large",
		})
		return
	}
	var req uiActionRequest
	defer func() {
		for _, v := range req.Payload {
			clear(v)
		}
	}()
	if err := json.Unmarshal(rawBody, &req); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid JSON payload",
		})
		return
	}
	req.Action = strings.TrimSpace(req.Action)
	if req.Action == "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "action is required",
		})
		return
	}

	// 1. Immediate relock requires only signed-in + CSRF.
	if req.Action == "lock_edit" {
		wr.Auth.LockVerification()
		s.state.Invalidate()
		s.writeUINoStoreJSON(w, http.StatusOK, uiActionResponse{
			OK:      true,
			Message: "Editing locked.",
			Auth:    ui.BuildAuthState(s.state, sessKey, nowUnixSigned()),
		})
		return
	}

	// 2. Board reply / action works with a signed-in session (matching Web Hub).
	if req.Action == "board_reply" || req.Action == "board_action" {
		s.handleUIBoardAction(w, sessKey, req)
		return
	}

	// 3. Passkey verification window updates enforce their own atomic grant
	// check inside Auth.UpdateVerifyTTL (shortening is allowed on a signed-in
	// session; lengthening strictly requires a real ConfirmPasskeyWindow grant).
	if req.Action == "passkey_window_save" {
		s.uiPasskeyWindowSave(w, sessKey, req)
		return
	}

	// 4. All other mutations require passkey edit-unlock (or a single-use
	// passkey grant when verifyTTL == 0 / locked, and ALWAYS a fresh-tap grant
	// for high-impact actions).
	confirmAction := s.uiConfirmActionFor(req)
	freshTap := webauth.ActionRequiresFreshTap(confirmAction)
	if freshTap {
		if !wr.Auth.UseGrant(req.Grant, sessKey, confirmAction) {
			s.writePasskeyRequired(w, confirmAction, true)
			return
		}
	} else if !wr.Auth.IsVerified(sessKey) {
		if !wr.Auth.UseGrant(req.Grant, sessKey, confirmAction) {
			s.writePasskeyRequired(w, confirmAction, false)
			return
		}
	}

	s.dispatchUnlockedUIAction(w, r, sessKey, req)
}

func (s *Server) writePasskeyRequired(w http.ResponseWriter, confirmAction string, freshTap bool) {
	summary := webauth.DescribeAction(confirmAction, func(id string) (string, bool) {
		if s.state == nil || s.state.Writer == nil || s.state.Writer.Signer == nil {
			return "", false
		}
		for _, k := range s.state.Writer.Signer.Keys() {
			if k.ID == id {
				return k.Name, true
			}
		}
		return "", false
	})
	s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]any{
		"error":     "passkey_required",
		"action":    confirmAction,
		"summary":   summary,
		"fresh_tap": freshTap,
	})
}

func (s *Server) uiConfirmActionFor(req uiActionRequest) string {
	switch req.Action {
	case "apply_updates":
		return webauth.ConfirmHubUpdate
	case "cookies_toggle":
		enabled, ok := payloadBool(req.Payload, "enabled")
		if !ok && s.state != nil && s.state.Writer != nil {
			enabled = !s.state.Writer.Settings().Cookies
		}
		if enabled && s.state != nil && s.state.Cookies != nil {
			return confirmCookiesOn
		}
		return webauth.ConfirmUnlockEdit
	case "cookies_mode":
		if strings.TrimSpace(payloadString(req.Payload, "mode")) == string(cookies.ModeBlocklist) && s.state != nil && s.state.Cookies != nil {
			return confirmCookiesBlocklist
		}
		return webauth.ConfirmUnlockEdit
	case "cookies_revoke_all":
		if s.state != nil && s.state.Cookies != nil {
			return confirmCookiesRevokeAll
		}
		return webauth.ConfirmUnlockEdit
	case "settings_save":
		if enabled, ok := payloadBool(req.Payload, "cookies"); ok && enabled && s.state != nil && s.state.Cookies != nil {
			if s.state.Writer == nil || !s.state.Writer.Settings().Cookies {
				return confirmCookiesOn
			}
		}
		return webauth.ConfirmUnlockEdit
	case "agent_mode":
		if slugStr, mode, err := uiAgentModeTarget(req); err == nil && mode == coreagents.SyncModeTwoWay {
			if slug, sErr := kernel.NewSlug(slugStr); sErr == nil {
				return hubapi.ConfirmAgentTwoWay(slug)
			}
		}
		return webauth.ConfirmUnlockEdit
	case "proposal_approve":
		id := strings.TrimSpace(req.Target)
		if id == "" {
			id = strings.TrimSpace(payloadString(req.Payload, "id"))
		}
		if id != "" {
			return confirmApprovePrefix + id
		}
		return webauth.ConfirmUnlockEdit
	case "passkey_window_save":
		return webauth.ConfirmPasskeyWindow
	case "dream_save":
		return confirmDream
	case "set_mcp_secret":
		return confirmSetKey
	case "drop_mcp_secret":
		name := strings.TrimSpace(payloadString(req.Payload, "name"))
		if name == "" {
			name = strings.TrimSpace(req.Target)
		}
		if name != "" {
			return confirmDropKeyPrefix + name
		}
		return webauth.ConfirmUnlockEdit
	default:
		return webauth.ConfirmUnlockEdit
	}
}

func uiAgentModeTarget(req uiActionRequest) (string, coreagents.SyncMode, error) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	mode, err := coreagents.ParseSyncMode(strings.TrimSpace(payloadString(req.Payload, "mode")))
	return slugStr, mode, err
}

func payloadString(m map[string]json.RawMessage, key string) string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.Trim(strings.TrimSpace(string(raw)), "\"")
}

func payloadBool(m map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := m[key]
	if !ok || len(raw) == 0 {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	s := strings.ToLower(strings.TrimSpace(payloadString(m, key)))
	switch s {
	case "true", "1", "on", "yes":
		return true, true
	case "false", "0", "off", "no":
		return false, true
	default:
		return false, false
	}
}

// decodePayloadSecretBytes decodes a JSON string field into a mutable []byte
// buffer without copying the secret into an immutable Go string.
func decodePayloadSecretBytes(m map[string]json.RawMessage, key string) ([]byte, error) {
	raw, ok := m[key]
	if !ok || len(raw) == 0 {
		return nil, errors.New("secret value is required")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return nil, errors.New("secret value must be a string")
	}
	inner := trimmed[1 : len(trimmed)-1]
	buf := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			buf = append(buf, inner[i])
			continue
		}
		i++
		if i >= len(inner) {
			clear(buf)
			return nil, errors.New("invalid escape in secret value")
		}
		switch inner[i] {
		case '"', '\\', '/':
			buf = append(buf, inner[i])
		case 'b':
			buf = append(buf, '\b')
		case 'f':
			buf = append(buf, '\f')
		case 'n':
			buf = append(buf, '\n')
		case 'r':
			buf = append(buf, '\r')
		case 't':
			buf = append(buf, '\t')
		case 'u':
			if i+4 >= len(inner) {
				clear(buf)
				return nil, errors.New("invalid unicode escape in secret value")
			}
			r1, ok := parseHex4(inner[i+1 : i+5])
			if !ok {
				clear(buf)
				return nil, errors.New("invalid unicode escape in secret value")
			}
			if utf16.IsSurrogate(r1) && i+10 < len(inner) && inner[i+5] == '\\' && inner[i+6] == 'u' {
				if r2, ok2 := parseHex4(inner[i+7 : i+11]); ok2 {
					if dec := utf16.DecodeRune(r1, r2); dec != unicode.ReplacementChar {
						buf = utf8.AppendRune(buf, dec)
						i += 10
						continue
					}
				}
			}
			buf = utf8.AppendRune(buf, r1)
			i += 4
		default:
			clear(buf)
			return nil, errors.New("invalid escape in secret value")
		}
	}
	return buf, nil
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v rune
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			v |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

func (s *Server) handleUIBoardAction(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Board == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Work Board is unavailable."})
		return
	}
	machineID := strings.TrimSpace(payloadString(req.Payload, "machine_id"))
	threadID := strings.TrimSpace(payloadString(req.Payload, "thread_id"))
	if threadID == "" {
		threadID = strings.TrimSpace(req.Target)
	}
	message := strings.TrimSpace(payloadString(req.Payload, "message"))
	now := nowUnix()
	actionReq := board.ActionRequest{
		ID:              "ui-" + webauth.Token()[:16],
		TargetMachineID: machineID,
		Action: board.Action{
			Value: board.ActionReplyThread{
				ThreadID: threadID,
				Message:  message,
			},
		},
		CreatedAt: now,
		ExpiresAt: now + 300,
	}
	if err := s.state.Board.EnqueueAction(actionReq); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.state.UIEvents.Bump()
	s.writeUINoStoreJSON(w, http.StatusOK, uiActionResponse{
		OK:      true,
		Message: "Sent to board.",
		Auth:    ui.BuildAuthState(s.state, sessKey, nowUnixSigned()),
		Data:    map[string]any{"action_id": actionReq.ID},
	})
}

func (s *Server) dispatchUnlockedUIAction(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	switch req.Action {
	case "create_skill":
		s.uiCreateSkill(w, r, sessKey, req)
	case "save_skill":
		s.uiSaveSkill(w, r, sessKey, req)
	case "delete_skill":
		s.uiDeleteSkill(w, r, sessKey, req)
	case "create_instruction":
		s.uiCreateInstruction(w, r, sessKey, req)
	case "save_instruction":
		s.uiSaveInstruction(w, r, sessKey, req)
	case "create_memory":
		s.uiCreateMemory(w, r, sessKey, req)
	case "save_memory":
		s.uiSaveMemory(w, r, sessKey, req)
	case "save_hook":
		s.uiSaveHook(w, r, sessKey, req)
	case "toggle_hook":
		s.uiToggleHook(w, r, sessKey, req)
	case "save_mcp":
		s.uiSaveMCP(w, r, sessKey, req)
	case "delete_mcp":
		s.uiDeleteMCP(w, r, sessKey, req)
	case "set_mcp_secret":
		s.uiSetMCPSecret(w, sessKey, req)
	case "drop_mcp_secret":
		s.uiDropMCPSecret(w, sessKey, req)
	case "proposal_approve":
		s.uiDecideProposal(w, r, sessKey, req, catalog.ProposalApproved)
	case "proposal_reject":
		s.uiDecideProposal(w, r, sessKey, req, catalog.ProposalDeclined)
	case "cookies_toggle":
		s.uiCookiesToggle(w, sessKey, req)
	case "cookies_mode":
		s.uiCookiesMode(w, sessKey, req)
	case "cookies_site_add":
		s.uiCookiesSiteAdd(w, sessKey, req)
	case "cookies_site_remove":
		s.uiCookiesSiteRemove(w, sessKey, req)
	case "cookies_revoke_all":
		s.uiCookiesRevokeAll(w, sessKey)
	case "agent_mode":
		s.uiAgentMode(w, r, sessKey, req)
	case "agent_disconnect":
		s.uiAgentDisconnect(w, r, sessKey, req)
	case "sync_pause":
		s.uiSyncPause(w, sessKey)
	case "sync_resume":
		s.uiSyncResume(w, sessKey)
	case "settings_save":
		s.uiSettingsSave(w, r, sessKey, req)
	case "passkey_window_save":
		s.uiPasskeyWindowSave(w, sessKey, req)
	case "dream_save":
		s.uiDreamSave(w, r, sessKey, req)
	case "check_updates":
		s.uiCheckUpdates(w, r, sessKey)
	case "apply_updates":
		s.uiApplyUpdates(w, r, sessKey)
	case "pair_code_create":
		s.uiPairCodeCreate(w, sessKey)
	case "import_item":
		s.writeUINoStoreJSON(w, http.StatusOK, uiActionResponse{
			OK:       true,
			Message:  "Open import flow to review this item.",
			Redirect: "/import",
			Auth:     ui.BuildAuthState(s.state, sessKey, nowUnixSigned()),
		})
	default:
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unknown action: " + req.Action,
		})
	}
}

func (s *Server) uiOK(w http.ResponseWriter, sessKey, msg, redirect string, data map[string]any) {
	s.state.Invalidate()
	s.writeUINoStoreJSON(w, http.StatusOK, uiActionResponse{
		OK:       true,
		Message:  msg,
		Redirect: redirect,
		Auth:     ui.BuildAuthState(s.state, sessKey, nowUnixSigned()),
		Data:     data,
	})
}

func parseUISkillHome(homeKey string) (catalog.SkillHome, error) {
	switch homeKey {
	case "", "private":
		return catalog.PrivateHome(), nil
	case "public":
		return catalog.PublicHome(), nil
	default:
		sl, err := kernel.NewSlug(homeKey)
		if err != nil {
			return catalog.SkillHome{}, err
		}
		return catalog.ProjectHome(sl), nil
	}
}

func (s *Server) uiCreateSkill(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill name."})
		return
	}
	homeKey := strings.TrimSpace(payloadString(req.Payload, "home"))
	if homeKey == "" {
		homeKey = "private"
	}
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill home."})
		return
	}
	body := payloadString(req.Payload, "body")
	if strings.TrimSpace(body) == "" {
		desc := strings.TrimSpace(payloadString(req.Payload, "description"))
		body = fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n", slug, desc)
	}
	if secErr := hubapi.NoSecret("SKILL.md", body); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	root, rel, ok := store.LocateSkillFolder(s.state.Sources, home, string(slug))
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Skill home repository is not configured."})
		return
	}
	fileRel := filepath.ToSlash(filepath.Join(rel, "SKILL.md"))
	repoKind := repoKindForSkillHome(home)
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{fileRel},
		Message: "Add skill " + string(slug),
	}}, func() error {
		return store.WriteFile(root, fileRel, []byte(body))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill created.", "/skills/"+home.Key()+"/"+string(slug), nil)
}

func (s *Server) uiSaveSkill(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey := strings.TrimSpace(payloadString(req.Payload, "home"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if (homeKey == "" || nameRaw == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if homeKey == "" {
			homeKey = parts[0]
		}
		if nameRaw == "" {
			nameRaw = parts[1]
		}
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill name."})
		return
	}
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill home."})
		return
	}
	body := payloadString(req.Payload, "body")
	if secErr := hubapi.NoSecret("SKILL.md", body); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	root, rel, ok := store.LocateSkillFolder(s.state.Sources, home, string(slug))
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Skill not found."})
		return
	}
	fileRel := filepath.ToSlash(filepath.Join(rel, "SKILL.md"))
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    repoKindForSkillHome(home),
		Root:    root,
		Paths:   []string{fileRel},
		Message: "Update skill " + string(slug),
	}}, func() error {
		return store.WriteFile(root, fileRel, []byte(body))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill saved.", "/skills/"+home.Key()+"/"+string(slug), nil)
}

func (s *Server) uiDeleteSkill(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey := strings.TrimSpace(payloadString(req.Payload, "home"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if (homeKey == "" || nameRaw == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if homeKey == "" {
			homeKey = parts[0]
		}
		if nameRaw == "" {
			nameRaw = parts[1]
		}
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill name."})
		return
	}
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill home."})
		return
	}
	root, rel, ok := store.LocateSkillFolder(s.state.Sources, home, string(slug))
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Skill not found."})
		return
	}
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    repoKindForSkillHome(home),
		Root:    root,
		Paths:   []string{rel},
		Message: "Delete skill " + string(slug),
	}}, func() error {
		return store.RemoveTree(root, rel)
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill deleted.", "/skills", nil)
}

func repoKindForSkillHome(home catalog.SkillHome) catalog.RepoKind {
	switch home.Kind {
	case catalog.SkillHomePrivate:
		return catalog.RepoKnowledge{}
	case catalog.SkillHomePublic:
		return catalog.RepoPublicSkills{}
	case catalog.SkillHomeProject:
		return catalog.RepoProject{Slug: home.Project}
	default:
		return catalog.RepoKnowledge{}
	}
}

func (s *Server) uiCreateInstruction(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scopeKey := strings.TrimSpace(payloadString(req.Payload, "scope"))
	fileName := strings.TrimSpace(payloadString(req.Payload, "file"))
	if fileName == "" {
		fileName = "AGENTS.md"
	}
	if strings.ContainsAny(fileName, "/\\") || fileName == ".." {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid instruction file."})
		return
	}
	body := payloadString(req.Payload, "body")
	prepared, err := catalog.PrepareEdit(body, false)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid instruction content."})
		return
	}
	if secErr := hubapi.NoSecret(fileName, prepared); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	var (
		repoKind catalog.RepoKind
		root     string
	)
	if scopeKey == "" || strings.EqualFold(scopeKey, "global") {
		if fileName != "AGENTS.md" {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Global instructions only support AGENTS.md."})
			return
		}
		scopeKey = "global"
		repoKind = catalog.RepoKnowledge{}
		root = s.state.Sources.Knowledge
	} else {
		sl, slErr := kernel.NewSlug(scopeKey)
		if slErr != nil {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid scope."})
			return
		}
		if fileName != "AGENTS.md" && fileName != "CLAUDE.md" {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Project instruction file must be AGENTS.md or CLAUDE.md."})
			return
		}
		found := false
		for _, p := range s.state.Sources.Projects {
			if p.Name == sl {
				root = p.Root
				found = true
				break
			}
		}
		if !found || root == "" {
			s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Project not found."})
			return
		}
		scopeKey = string(sl)
		repoKind = catalog.RepoProject{Slug: sl}
	}
	if root == "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Instruction repository is not configured."})
		return
	}
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    repoKind,
		Root:    root,
		Paths:   []string{fileName},
		Message: "Add " + fileName,
	}}, func() error {
		return store.WriteFile(root, fileName, []byte(prepared))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Instruction created.", "/instructions/"+scopeKey+"/"+fileName, nil)
}

func (s *Server) uiSaveInstruction(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scopeKey := strings.TrimSpace(payloadString(req.Payload, "scope"))
	fileName := strings.TrimSpace(payloadString(req.Payload, "file"))
	if (scopeKey == "" || fileName == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scopeKey == "" {
			scopeKey = parts[0]
		}
		if fileName == "" {
			fileName = parts[1]
		}
	}
	if fileName == "" || strings.ContainsAny(fileName, "/\\") || fileName == ".." {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid instruction file."})
		return
	}
	body := payloadString(req.Payload, "body")
	if err := hubapi.NoSecret(fileName, body); err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	var sc kernel.Scope
	if scopeKey == "" || scopeKey == "global" {
		scopeKey = "global"
		sc = kernel.GlobalScope()
	} else {
		sl, err := kernel.NewSlug(scopeKey)
		if err != nil {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid scope."})
			return
		}
		scopeKey = string(sl)
		sc = kernel.ProjectScope(sl)
	}
	loc, ok := store.LocateEdit(s.state.Sources, catalog.EditInstructions{Scope: sc, File: fileName})
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Instruction file not found."})
		return
	}
	_, err := hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    loc.Kind,
		Root:    loc.Root,
		Paths:   []string{loc.Rel},
		Message: "Update " + fileName,
	}}, func() error {
		return store.WriteFile(loc.Root, loc.Rel, []byte(body))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Instructions saved.", "/instructions/"+scopeKey+"/"+fileName, nil)
}

func (s *Server) uiCreateMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	nameRaw = strings.TrimSuffix(nameRaw, ".md")
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid memory note name."})
		return
	}
	body := payloadString(req.Payload, "body")
	prepared, err := catalog.PrepareEdit(body, true)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid memory note content."})
		return
	}
	rel := "memory/" + string(slug) + ".md"
	if secErr := hubapi.NoSecret(rel, prepared); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	if s.state.Sources.Knowledge == "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Knowledge repository is not configured."})
		return
	}
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Add memory " + string(slug),
	}}, func() error {
		return store.WriteFile(s.state.Sources.Knowledge, rel, []byte(prepared))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Memory note created.", "/memory/"+string(slug), nil)
}

func (s *Server) uiSaveMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	if name == "" || strings.ContainsAny(name, "/\\") || name == ".." {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid memory note name."})
		return
	}
	body := payloadString(req.Payload, "body")
	if err := hubapi.NoSecret(name+".md", body); err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	loc, ok := store.LocateEdit(s.state.Sources, catalog.EditMemory{Name: name, File: "memory/" + name + ".md"})
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Memory note not found."})
		return
	}
	_, err := hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    loc.Kind,
		Root:    loc.Root,
		Paths:   []string{loc.Rel},
		Message: "Update memory " + name,
	}}, func() error {
		return store.WriteFile(loc.Root, loc.Rel, []byte(body))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Memory note saved.", "/memory/"+name, nil)
}

func (s *Server) uiSaveHook(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if nameRaw == "" && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		nameRaw = parts[1]
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid hook name."})
		return
	}
	evRaw := strings.TrimSpace(payloadString(req.Payload, "event"))
	if evRaw == "" {
		evRaw = catalog.HookPreToolUse.ID()
	}
	ev, err := catalog.ParseHookEvent(evRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	script := payloadString(req.Payload, "script")
	if strings.TrimSpace(script) == "" {
		script = "#!/bin/sh\n"
	}
	if chkErr := store.CheckHookScript(script); chkErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": chkErr.Error()})
		return
	}
	if secErr := hubapi.NoSecret("run.sh", script); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	enabled := true
	if b, has := payloadBool(req.Payload, "enabled"); has {
		enabled = b
	}
	var matcherPtr *string
	if m := strings.TrimSpace(payloadString(req.Payload, "matcher")); m != "" {
		matcherPtr = &m
	}
	fields := store.HookFields{
		Description: strings.TrimSpace(payloadString(req.Payload, "description")),
		Event:       ev,
		Matcher:     matcherPtr,
		Run:         store.HookScriptName,
		Enabled:     enabled,
	}
	manifestText, err := store.HookManifestText(fields)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if secErr := hubapi.NoSecret("hook.toml", manifestText); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	folder := store.HookFolderRel(slug)
	manifestRel := folder + "/hook.toml"
	scriptRel := folder + "/" + store.HookScriptName
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel, scriptRel},
		Message: "Save hook " + string(slug),
	}}, func() error {
		if wErr := store.WriteFile(s.state.Sources.Knowledge, manifestRel, []byte(manifestText)); wErr != nil {
			return wErr
		}
		return store.WriteFileMode(s.state.Sources.Knowledge, scriptRel, []byte(script), true)
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Hook saved.", "/hooks/global/"+string(slug), nil)
}

func (s *Server) uiToggleHook(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if nameRaw == "" && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		nameRaw = parts[1]
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid hook name."})
		return
	}
	loaded, err := store.ReadHook(s.state.Sources.Knowledge, slug)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Hook not found."})
		return
	}
	fields := store.HookFieldsOf(loaded.Manifest)
	if b, has := payloadBool(req.Payload, "enabled"); has {
		fields.Enabled = b
	} else {
		fields.Enabled = !fields.Enabled
	}
	manifestText, err := store.HookManifestText(fields)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if secErr := hubapi.NoSecret("hook.toml", manifestText); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	manifestRel := store.HookFolderRel(slug) + "/hook.toml"
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{manifestRel},
		Message: "Toggle hook " + string(slug),
	}}, func() error {
		return store.WriteFile(s.state.Sources.Knowledge, manifestRel, []byte(manifestText))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Hook updated.", "/hooks", nil)
}

func (s *Server) uiSaveMCP(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if nameRaw == "" {
		nameRaw = strings.TrimSpace(req.Target)
	}
	kindRaw := strings.TrimSpace(payloadString(req.Payload, "kind"))
	if kindRaw == "" {
		kindRaw = "local"
	}
	var args []string
	if rawArgs := strings.TrimSpace(payloadString(req.Payload, "args")); rawArgs != "" {
		args = strings.Fields(rawArgs)
	}
	in := store.ServerInput{
		Name:        nameRaw,
		Kind:        catalog.MCPKind(kindRaw),
		Command:     strings.TrimSpace(payloadString(req.Payload, "command")),
		Args:        args,
		URL:         strings.TrimSpace(payloadString(req.Payload, "url")),
		Description: strings.TrimSpace(payloadString(req.Payload, "description")),
	}
	if err := store.CheckMCPServer(in); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	current, readErr := store.ReadMCPFile(s.state.Sources.Knowledge)
	if readErr != nil {
		current = ""
	}
	updated, err := store.UpsertMCPServer(current, in)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if secErr := hubapi.NoSecret(catalog.MCPFile, updated); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": secErr.Error()})
		return
	}
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: "Save MCP server " + nameRaw,
	}}, func() error {
		return store.WriteFile(s.state.Sources.Knowledge, catalog.MCPFile, []byte(updated))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "MCP server saved.", "/mcp", nil)
}

func (s *Server) uiDeleteMCP(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if nameRaw == "" {
		nameRaw = strings.TrimSpace(req.Target)
	}
	current, err := store.ReadMCPFile(s.state.Sources.Knowledge)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "mcp.toml not found."})
		return
	}
	updated, removed, err := store.RemoveMCPServer(current, nameRaw)
	if err != nil || !removed {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "MCP server not found."})
		return
	}
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{catalog.MCPFile},
		Message: "Remove MCP server " + nameRaw,
	}}, func() error {
		return store.WriteFile(s.state.Sources.Knowledge, catalog.MCPFile, []byte(updated))
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "MCP server removed.", "/mcp", nil)
}

func (s *Server) uiSetMCPSecret(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Keystore is unavailable."})
		return
	}
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if !catalog.ValidKeyName(name) {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid secret key name."})
		return
	}
	valBuf, err := decodePayloadSecretBytes(req.Payload, "value")
	defer clear(valBuf)
	if err != nil || len(bytes.TrimSpace(valBuf)) == 0 {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Secret value is required."})
		return
	}
	sec := mcrypto.NewSecretBytes(valBuf)
	defer sec.Zero()
	if err := s.state.Gateway.Keystore().Set(name, sec); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not save secret."})
		return
	}
	s.state.Gateway.KeyChanged(name)
	// Never echo the secret value in the response!
	s.uiOK(w, sessKey, "Secret saved.", "/mcp", map[string]any{"name": name})
}

func (s *Server) uiDropMCPSecret(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Gateway == nil || s.state.Gateway.Keystore() == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Keystore is unavailable."})
		return
	}
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	if !catalog.ValidKeyName(name) {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid secret key name."})
		return
	}
	if _, err := s.state.Gateway.Keystore().Delete(name); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not remove secret."})
		return
	}
	s.state.Gateway.KeyChanged(name)
	s.uiOK(w, sessKey, "Secret removed.", "/mcp", map[string]any{"name": name})
}

func (s *Server) uiDecideProposal(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest, state catalog.ProposalState) {
	if s.state.Writer.Proposals == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Proposals unavailable."})
		return
	}
	id := strings.TrimSpace(req.Target)
	if id == "" {
		id = strings.TrimSpace(payloadString(req.Payload, "id"))
	}
	actor := hubapi.OwnerActor(r.Header, csrfHeader(r.Header))
	if state == catalog.ProposalApproved {
		var mode hubapi.HookApproveMode
		switch strings.TrimSpace(payloadString(req.Payload, "mode")) {
		case "", "enable":
			mode = hubapi.ApproveModeEnable
		case "paused":
			mode = hubapi.ApproveModePaused
		default:
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose Approve & Enable or Approve Paused."})
			return
		}
		if _, _, err := hubapi.ApproveProposalWithMode(s.state, actor, id, mode); err != nil {
			s.writeUIChangeError(w, err)
			return
		}
		hubapi.NudgeSync(s.state)
		s.uiOK(w, sessKey, "Proposal approved.", "/memory/proposals", nil)
		return
	}
	if err := hubapi.DeclineProposal(s.state, actor, id, payloadString(req.Payload, "note")); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Proposal declined.", "/memory/proposals", nil)
}

func (s *Server) writeUIChangeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var ce *hubapi.ChangeError
	if errors.As(err, &ce) {
		status = ce.HTTPStatus()
	}
	s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *Server) uiCookiesToggle(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	enabled, ok := payloadBool(req.Payload, "enabled")
	if !ok {
		enabled = !s.state.Writer.Settings().Cookies
	}
	st := s.state.Writer.Settings()
	st.Cookies = enabled
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if s.state.Cookies != nil {
		var cErr error
		if enabled {
			cErr = s.state.Cookies.On()
		} else {
			cErr = s.state.Cookies.Off()
		}
		if cErr != nil {
			s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": cErr.Error()})
			return
		}
	}
	s.uiOK(w, sessKey, "Browser sign-ins updated.", "/cookies", nil)
}

func (s *Server) uiCookiesMode(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Cookies == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Cookies unavailable."})
		return
	}
	mode := cookies.Mode(strings.TrimSpace(payloadString(req.Payload, "mode")))
	if mode != cookies.ModeAllowlist && mode != cookies.ModeBlocklist {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid cookie sync mode."})
		return
	}
	if err := s.state.Cookies.SetMode(mode); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Cookie sync mode saved.", "/cookies", nil)
}

func (s *Server) uiCookiesSiteAdd(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Cookies == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Cookies unavailable."})
		return
	}
	domain := strings.TrimSpace(payloadString(req.Payload, "domain"))
	if err := s.state.Cookies.Keep(domain, nil); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Site added.", "/cookies", nil)
}

func (s *Server) uiCookiesSiteRemove(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Cookies == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Cookies unavailable."})
		return
	}
	domain := strings.TrimSpace(payloadString(req.Payload, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(req.Target)
	}
	if _, err := s.state.Cookies.Remove(domain); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Site removed.", "/cookies", nil)
}

func (s *Server) uiCookiesRevokeAll(w http.ResponseWriter, sessKey string) {
	if s.state.Cookies == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Cookies unavailable."})
		return
	}
	if _, err := s.state.Cookies.RevokeAll(); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "All synced cookies revoked.", "/cookies", nil)
}

func (s *Server) uiAgentMode(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr, targetMode, modeErr := uiAgentModeTarget(req)
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	if modeErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent sync mode."})
		return
	}
	confirm, _ := payloadBool(req.Payload, "confirm")
	// handleAPIAction already enforced either an active passkey verification
	// window or a single-use grant bound to agent_two_way:<slug>.
	_, _, statusCode, setErr := s.state.SetAgentSyncMode(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrfHeader(r.Header)),
		slug,
		targetMode,
		hubapi.AgentModeUpdateOptions{
			Confirm:         confirm,
			PasskeyVerified: true,
		},
	)
	if setErr != nil {
		if errors.Is(setErr, hubapi.ErrAgentModeNeedsPasskey) {
			s.writePasskeyRequired(w, hubapi.ConfirmAgentTwoWay(slug), false)
			return
		}
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		s.writeUINoStoreJSON(w, statusCode, map[string]string{"error": setErr.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Agent mode updated.", "/agents/"+string(slug), nil)
}

func (s *Server) uiAgentDisconnect(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	wsRel := filepath.ToSlash(filepath.Join(coreagents.WorkspacesDir, string(slug)))
	_, err = hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{wsRel},
		Message: "Disconnect agent workspace " + string(slug),
	}}, func() error {
		return store.RemoveTree(s.state.Sources.Knowledge, wsRel)
	})
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Agent workspace disconnected.", "/agents", nil)
}

func (s *Server) uiSyncPause(w http.ResponseWriter, sessKey string) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Delegation == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Background sync delegation is unavailable."})
		return
	}
	if err := s.state.Writer.Delegation.Pause(); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Background sync paused.", "/settings", nil)
}

func (s *Server) uiSyncResume(w http.ResponseWriter, sessKey string) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Delegation == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Background sync delegation is unavailable."})
		return
	}
	del := s.state.Writer.Delegation
	if del.IsPaused() || !del.IsActive(nowUnix()) {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]any{
			"error":      "delegation_required",
			"message":    "Confirm with a passkey to resume automatic background sync.",
			"start_url":  "/delegation/start",
			"finish_url": "/delegation/finish",
		})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Background sync active.", "/settings", nil)
}

func (s *Server) uiSettingsSave(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	st := s.state.Writer.Settings()
	prevCookies := st.Cookies
	if v, ok := payloadBool(req.Payload, "push_after_save"); ok {
		st.PushAfterSave = v
	}
	cookiesVal, cookiesProvided := payloadBool(req.Payload, "cookies")
	if cookiesProvided {
		st.Cookies = cookiesVal
	}
	if cookiesProvided && st.Cookies != prevCookies && s.state.Cookies != nil {
		var cErr error
		if st.Cookies {
			cErr = s.state.Cookies.On()
		} else {
			cErr = s.state.Cookies.Off()
		}
		if cErr != nil {
			s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": cErr.Error()})
			return
		}
	}
	if err := s.state.Writer.SaveSettings(st); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if artOn, ok := payloadBool(req.Payload, "artifacts"); ok && s.state.Sources.Knowledge != "" {
		cfgText := store.ArtifactConfigTOML(artifacts.Settings{Enabled: artOn})
		_, err := hubapi.CommitChange(s.state, r.Header, csrfHeader(r.Header), []store.RepoChange{{
			Kind:    catalog.RepoKnowledge{},
			Root:    s.state.Sources.Knowledge,
			Paths:   []string{artifacts.ArtifactsFile},
			Message: "Update artifacts setting",
		}}, func() error {
			return store.WriteFile(s.state.Sources.Knowledge, artifacts.ArtifactsFile, []byte(cfgText))
		})
		if err != nil {
			s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	}
	redirect := "/settings"
	if strings.TrimSpace(req.Target) == "/artifacts" {
		redirect = "/artifacts"
	}
	s.uiOK(w, sessKey, "Settings saved.", redirect, nil)
}

func (s *Server) uiPasskeyWindowSave(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	secStr := strings.TrimSpace(payloadString(req.Payload, "seconds"))
	secs, err := strconv.ParseUint(secStr, 10, 64)
	if err != nil || !webauth.IsAllowedVerifyTTL(secs) {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid verification window."})
		return
	}
	if err := s.state.Writer.Auth.UpdateVerifyTTL(secs, sessKey, req.Grant, webauth.ConfirmPasskeyWindow); err != nil {
		if errors.Is(err, webauth.ErrWindowNeedsConfirm) {
			s.writePasskeyRequired(w, webauth.ConfirmPasskeyWindow, false)
			return
		}
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Passkey verification window updated.", "/settings", nil)
}

func (s *Server) uiDreamSave(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	cur := hubapi.ReadDreamConfig(s.state.Sources.Knowledge)
	prevEnabled := cur.Enabled
	next := cur
	if v := strings.TrimSpace(payloadString(req.Payload, "memory")); v != "" {
		next.Scopes.Memory = dream.ScopeMode(v)
	}
	if v := strings.TrimSpace(payloadString(req.Payload, "instructions")); v != "" {
		next.Scopes.Instructions = dream.ScopeMode(v)
	}
	if v := strings.TrimSpace(payloadString(req.Payload, "skills")); v != "" {
		next.Scopes.Skills = dream.ScopeMode(v)
	}
	next.Enabled = next.Scopes.AnyActive()
	if _, err := hubapi.SaveDreamConfig(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), next, prevEnabled); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Dreaming settings saved.", "/settings", nil)
}

func (s *Server) uiCheckUpdates(w http.ResponseWriter, r *http.Request, sessKey string) {
	if s.state == nil || s.state.HubUpdater == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Hub updater is unavailable."})
		return
	}
	st := s.state.HubUpdater.CheckLatest(r.Context(), false)
	s.uiOK(w, sessKey, "Checked for updates.", "/settings", map[string]any{"status": st})
}

func (s *Server) uiApplyUpdates(w http.ResponseWriter, r *http.Request, sessKey string) {
	if s.state == nil || s.state.HubUpdater == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Hub updater is unavailable."})
		return
	}
	out, err := s.state.HubUpdater.ApplyUpdate(r.Context())
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, webauth.ErrUpdateNeedsConfirm) {
			status = http.StatusForbidden
		} else if errors.Is(err, webauth.ErrUpdateBusy) {
			status = http.StatusConflict
		}
		s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if out.Restarting && out.ExecPath != "" {
		s.setStagedRestartExec(out.ExecPath)
		s.state.HubUpdater.ScheduleRestart(out.ExecPath)
	}
	s.uiOK(w, sessKey, "Update staged.", "/settings", map[string]any{
		"restarting":     out.Restarting,
		"target_version": out.TargetVersion,
		"staged_targets": out.StagedTargets,
	})
}

func (s *Server) uiPairCodeCreate(w http.ResponseWriter, sessKey string) {
	tok, err := hubapi.IssuePairingCode(s.state.Writer.StateDir, hubapi.PairingTTL)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	code := tok.Expose()
	origin := s.state.Writer.Origin
	cmd := fmt.Sprintf("mxtp pair %s %s", origin, code)
	if hubapi.HasBuilds(s.state.Writer.StateDir) {
		cmd = hubapi.InstallCommand(origin, code)
	}
	s.uiOK(w, sessKey, "Pairing code created.", "/machines", map[string]any{
		"code":        code,
		"origin":      origin,
		"command":     cmd,
		"ttl_seconds": uint64(hubapi.PairingTTL.Seconds()),
	})
}

func nowUnixSigned() int64 {
	return time.Now().Unix()
}
