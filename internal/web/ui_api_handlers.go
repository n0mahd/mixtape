package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/ui"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const maxUIActionBytes int64 = maxMarkdownBytes + 64*1024

type uiActionRequest struct {
	Action  string                     `json:"action"`
	Target  string                     `json:"target,omitempty"`
	Grant   string                     `json:"grant,omitempty"`
	Skills  []string                   `json:"skills,omitempty"`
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
		hubURL = strings.TrimRight(s.state.Writer.CurrentOrigin(), "/")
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

// handleAPIScreen serves GET /api/ui/screen?path=/...&q=...&tab=...&thread=...&show=...&project=...&machine=...&scope=...&host=...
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
	fwdQ := url.Values{}
	for k, vals := range q {
		if k == "path" {
			continue
		}
		fwdQ[k] = append([]string(nil), vals...)
	}
	artCfg := s.artifacts.Config()
	bindLocked, pubLocked := s.artifacts.FileLocks()

	var skillUpdatesCheckedAt int64
	var skillStatuses map[string]ui.SkillUpdateStatus
	if s.skillUpdates != nil {
		s.skillUpdates.mu.Lock()
		if !s.skillUpdates.checked.IsZero() {
			skillUpdatesCheckedAt = s.skillUpdates.checked.Unix()
		}
		if len(s.skillUpdates.rows) > 0 {
			skillStatuses = make(map[string]ui.SkillUpdateStatus, len(s.skillUpdates.rows))
			for k, v := range s.skillUpdates.rows {
				skillStatuses[k] = ui.SkillUpdateStatus{
					Status: v.Status,
					Short:  v.Short,
					Detail: v.Detail,
					Source: v.Source,
					Flags:  slices.Clone(v.Flags),
				}
			}
		}
		s.skillUpdates.mu.Unlock()
	}

	nowUnixVal := nowUnixSigned()
	auth := ui.BuildAuthState(s.state, sessKey, nowUnixVal)
	unsentCount := 0
	if auth.SignedIn && ((rawPath == "/" && auth.SyncState == coreui.SyncPaused) || rawPath == "/settings") {
		unsentCount = s.unsentChangeCount()
	}

	var snap *hubapi.Snapshot
	if s.state != nil {
		if sn, snErr := s.state.Snapshot(); snErr == nil {
			snap = sn
		}
	}
	skillSources := s.resolveSkillSources(snap)

	screen, err := ui.BuildHubScreen(ui.HubSource{
		State:                 s.state,
		Snapshot:              snap,
		SessionKey:            sessKey,
		Auth:                  &auth,
		Tab:                   strings.TrimSpace(q.Get("tab")),
		ThreadID:              strings.TrimSpace(q.Get("thread")),
		NowUnix:               nowUnixVal,
		HubVersion:            s.hubVersion,
		ArtifactPublicBind:    artCfg.Bind,
		ArtifactPublicURL:     artCfg.PublicURL,
		ArtifactBindLocked:    bindLocked,
		ArtifactPubLocked:     pubLocked,
		SkillUpdatesCheckedAt: skillUpdatesCheckedAt,
		SkillUpdateStatuses:   skillStatuses,
		SkillSources:          skillSources,
		UnsentCount:           unsentCount,
	}, rawPath, fwdQ.Encode())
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
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) || !webauth.CSRFMatches(sess.CSRF.Expose(), csrfHeader(r.Header)) {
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

	// 4. Hub self-update enforces its own atomic fresh-tap grant consumption
	// inside HubUpdater.ConfirmApply (shared with Web POST /updates/apply).
	if req.Action == "apply_updates" {
		s.uiApplyUpdates(w, r, sessKey, req)
		return
	}

	// 4b. 1-click tunnel disconnect requires signed-in session + CSRF only
	// (NO passkey tap required so the owner can cut external exposure immediately).
	if req.Action == "tunnel_disconnect" {
		s.uiTunnelDisconnect(w, r, sessKey)
		return
	}

	// 5. All other mutations enforce the shared passkey gate policy (always
	// requiring UseGrant for fresh-tap actions, and allowing either an active
	// verification window or single-use grant otherwise). Fresh-tap Settings
	// security mutations additionally pass passkeyGateGrantOnly explicitly.
	confirmAction := s.uiConfirmActionFor(req)
	gateMode := passkeyGateWindowOrGrant
	switch req.Action {
	case "tunnel_apply", "recovery_generate", "recovery_revoke":
		gateMode = passkeyGateGrantOnly
	}
	gate := s.evaluatePasskeyGate(sessKey, req.Grant, confirmAction, gateMode)
	if !gate.Allowed {
		s.writePasskeyRequired(w, gate.Action, gate.FreshTap)
		return
	}

	s.dispatchUnlockedUIAction(w, r, sessKey, req)
}

func (s *Server) writePasskeyRequired(w http.ResponseWriter, confirmAction string, freshTap bool) {
	summary := webauth.DescribeAction(confirmAction, func(id string) (string, bool) {
		if s.state == nil || s.state.Writer == nil {
			return "", false
		}
		sig := s.state.Writer.CurrentSigner()
		if sig == nil {
			return "", false
		}
		for _, k := range sig.Keys() {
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
		if en, ok := payloadBool(req.Payload, "enabled"); ok && !en {
			return webauth.ConfirmUnlockEdit
		}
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
	case "machines_gateway_revoke":
		id := strings.TrimSpace(payloadString(req.Payload, "id"))
		if id == "" {
			id = strings.TrimSpace(req.Target)
		}
		if id != "" {
			return confirmRevokeGWPrefix + id
		}
		return webauth.ConfirmUnlockEdit
	case "passkey_remove":
		id := strings.TrimSpace(payloadString(req.Payload, "id"))
		if id == "" {
			id = strings.TrimSpace(req.Target)
		}
		if id != "" {
			return webauth.ConfirmRemoveKey(id)
		}
		return webauth.ConfirmUnlockEdit
	case "cli_token_create":
		return webauth.ConfirmCreateToken
	case "tunnel_apply":
		return webauth.ConfirmTunnelConfig
	case "recovery_generate":
		return webauth.ConfirmRecoveryGenerate
	case "recovery_revoke":
		return webauth.ConfirmRecoveryRevoke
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

func payloadHas(m map[string]json.RawMessage, key string) bool {
	if m == nil {
		return false
	}
	_, ok := m[key]
	return ok
}

func payloadStringSlice(m map[string]json.RawMessage, key string) []string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		var out []string
		for _, s := range arr {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	s := payloadString(m, key)
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	}) {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseUIOAuthScopes(m map[string]json.RawMessage, key string) []string {
	raw, ok := m[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		var out []string
		for _, item := range arr {
			out = append(out, parseOAuthScopes(item)...)
		}
		return out
	}
	return parseOAuthScopes(payloadString(m, key))
}

func (s *Server) handleUIBoardAction(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Board == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Work Board is unavailable."})
		return
	}
	machineID := strings.TrimSpace(payloadString(req.Payload, "machine_id"))
	if machineID == "" {
		machineID = strings.TrimSpace(payloadString(req.Payload, "machine"))
	}
	act := hubapi.BuildBoardAction(hubapi.BoardActionInput{
		ActionType: payloadString(req.Payload, "action_type"),
		Target:     req.Target,
		ThreadID:   payloadString(req.Payload, "thread_id"),
		RunID:      payloadString(req.Payload, "run_id"),
		WaitName:   payloadString(req.Payload, "wait_name"),
		ValueJSON:  payloadString(req.Payload, "value_json"),
		Message:    payloadString(req.Payload, "message"),
		Reason:     payloadString(req.Payload, "reason"),
	})
	resp, status, err := hubapi.EnqueueBoardAction(s.state, machineID, act)
	if err != nil {
		s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	s.state.UIEvents.BumpTopic(webauth.UITopicBoard)
	s.writeUINoStoreJSON(w, http.StatusOK, uiActionResponse{
		OK:      true,
		Message: "Sent to board.",
		Auth:    ui.BuildAuthState(s.state, sessKey, nowUnixSigned()),
		Data:    map[string]any{"action_id": resp.ID},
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
	case "skills_bulk_delete":
		s.uiSkillsBulkDelete(w, r, sessKey, req)
	case "skills_bulk_agents":
		s.uiSkillsBulkAgents(w, r, sessKey, req)
	case "skill_agents":
		s.uiSkillAgents(w, r, sessKey, req)
	case "skill_machines":
		s.uiSkillMachines(w, r, sessKey, req)
	case "skill_use":
		s.uiSkillUse(w, r, sessKey, req)
	case "skill_duplicate":
		s.uiSkillDuplicate(w, r, sessKey, req)
	case "skill_updates_check":
		s.uiSkillUpdatesCheck(w, r, sessKey)
	case "skill_updates_apply":
		s.uiSkillUpdatesApply(w, r, sessKey, req)
	case "skills_updates_auto", "skill_updates_auto":
		s.uiSkillUpdatesAuto(w, r, sessKey, req)
	case "skill_add_github":
		s.uiSkillAddGitHub(w, r, sessKey, req)
	case "risk_ack":
		s.uiRiskAck(w, sessKey, req)
	case "import_keep":
		s.uiImportKeep(w, r, sessKey, req)
	case "create_instruction":
		s.uiCreateInstruction(w, r, sessKey, req)
	case "save_instruction":
		s.uiSaveInstruction(w, r, sessKey, req)
	case "instruction_agents":
		s.uiInstructionAgents(w, r, sessKey, req)
	case "claude_agents_md":
		s.uiClaudeAgentsMD(w, r, sessKey, req)
	case "instruction_action":
		s.uiInstructionAction(w, r, sessKey, req)
	case "create_memory":
		s.uiCreateMemory(w, r, sessKey, req)
	case "save_memory":
		s.uiSaveMemory(w, r, sessKey, req)
	case "delete_memory":
		s.uiDeleteMemory(w, r, sessKey, req)
	case "duplicate_memory":
		s.uiDuplicateMemory(w, r, sessKey, req)
	case "save_hook":
		s.uiSaveHook(w, r, sessKey, req)
	case "toggle_hook":
		s.uiToggleHook(w, r, sessKey, req)
	case "delete_hook":
		s.uiDeleteHook(w, r, sessKey, req)
	case "save_mcp":
		s.uiSaveMCP(w, r, sessKey, req)
	case "delete_mcp":
		s.uiDeleteMCP(w, r, sessKey, req)
	case "set_mcp_secret":
		s.uiSetMCPSecret(w, sessKey, req)
	case "drop_mcp_secret":
		s.uiDropMCPSecret(w, sessKey, req)
	case "mcp_probe":
		s.uiMCPProbe(w, r, sessKey, req)
	case "mcp_oauth_start":
		s.uiMCPOAuthStart(w, r, sessKey, req)
	case "mcp_approve":
		s.uiMCPApprove(w, sessKey, req)
	case "proposal_approve":
		s.uiDecideProposal(w, r, sessKey, req, catalog.ProposalApproved)
	case "proposal_reject":
		s.uiDecideProposal(w, r, sessKey, req, catalog.ProposalDeclined)
	case "cookies_toggle":
		s.uiCookiesToggle(w, sessKey, req)
	case "cookies_mode":
		s.uiCookiesMode(w, sessKey, req)
	case "cookies_machine_role":
		s.uiCookiesMachineRole(w, sessKey, req)
	case "cookies_site_add":
		s.uiCookiesSiteAdd(w, sessKey, req)
	case "cookies_site_revoke":
		s.uiCookiesSiteRevoke(w, sessKey, req)
	case "cookies_site_remove":
		s.uiCookiesSiteRemove(w, sessKey, req)
	case "cookies_revoke_all":
		s.uiCookiesRevokeAll(w, sessKey)
	case "machines_unpair":
		s.uiMachinesUnpair(w, sessKey, req)
	case "machines_forget":
		s.uiMachinesForget(w, sessKey, req)
	case "machines_gateway_revoke":
		s.uiMachinesGatewayRevoke(w, sessKey, req)
	case "send_update":
		s.uiSendUpdate(w, sessKey)
	case "agents_import_discovered":
		s.uiAgentsImportDiscovered(w, r, sessKey, req)
	case "agent_connect":
		s.uiAgentConnect(w, r, sessKey, req)
	case "agent_mode":
		s.uiAgentMode(w, r, sessKey, req)
	case "agent_skills":
		s.uiAgentSkills(w, r, sessKey, req)
	case "agent_conflict_resolve":
		s.uiAgentConflictResolve(w, sessKey, req)
	case "agent_push_preview":
		s.uiAgentPushPreview(w, r, sessKey, req)
	case "agent_push":
		s.uiAgentPushExecute(w, r, sessKey, req)
	case "agent_disconnect":
		s.uiAgentDisconnect(w, r, sessKey, req)
	case "routines_settings":
		s.uiRoutinesSettings(w, r, sessKey, req)
	case "routine_remove":
		s.uiRoutineRemove(w, r, sessKey, req)
	case "artifact_delete":
		s.uiArtifactDelete(w, sessKey, req)
	case "artifact_restore":
		s.uiArtifactRestore(w, sessKey, req)
	case "artifact_visibility":
		s.uiArtifactVisibility(w, sessKey, req)
	case "artifact_promote":
		s.uiArtifactPromote(w, sessKey, req)
	case "artifact_comment":
		s.uiArtifactComment(w, sessKey, req)
	case "artifact_comment_resolve":
		s.uiArtifactCommentResolve(w, sessKey, req)
	case "artifact_share_revoke":
		s.uiArtifactShareRevoke(w, sessKey, req)
	case "sync_pause":
		s.uiSyncPause(w, sessKey)
	case "sync_resume":
		s.uiSyncResume(w, sessKey)
	case "settings_save":
		s.uiSettingsSave(w, r, sessKey, req)
	case "passkey_window_save":
		s.uiPasskeyWindowSave(w, sessKey, req)
	case "passkey_remove":
		s.uiPasskeyRemove(w, sessKey, req)
	case "signout_everywhere":
		s.uiSignOutEverywhere(w, sessKey)
	case "cli_token_create":
		s.uiCLITokenCreate(w, sessKey, req)
	case "cli_token_revoke":
		s.uiCLITokenRevoke(w, sessKey, req)
	case "tunnel_apply":
		s.uiTunnelApply(w, r, sessKey, req)
	case "recovery_generate":
		s.uiRecoveryGenerate(w, sessKey)
	case "recovery_revoke":
		s.uiRecoveryRevoke(w, sessKey)
	case "connected_app_revoke":
		s.uiConnectedAppRevoke(w, sessKey, req)
	case "artifacts_public_save":
		s.uiArtifactsPublicSave(w, r, sessKey, req)
	case "dream_save":
		s.uiDreamSave(w, r, sessKey, req)
	case "check_updates":
		s.uiCheckUpdates(w, r, sessKey)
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
	homeKey := strings.TrimSpace(payloadString(req.Payload, "home"))
	if homeKey == "" {
		homeKey = "private"
	}
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill home."})
		return
	}
	res, createErr := hubapi.CreateSkill(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.CreateSkillRequest{
		Home:        home,
		Name:        payloadString(req.Payload, "name"),
		Description: payloadString(req.Payload, "description"),
		Body:        payloadString(req.Payload, "body"),
	})
	if createErr != nil {
		s.writeUIChangeError(w, createErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill created.", "/skills/"+home.Key()+"/"+res.Slug.String(), nil)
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
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill home."})
		return
	}
	res, saveErr := hubapi.SaveSkill(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.SaveSkillRequest{
		Home:     home,
		Name:     nameRaw,
		Text:     payloadString(req.Payload, "body"),
		BaseHash: strings.TrimSpace(payloadString(req.Payload, "base")),
		Message:  "Update skill " + strings.TrimSpace(nameRaw),
	})
	if saveErr != nil {
		s.writeUIChangeError(w, saveErr)
		return
	}
	if !res.Unchanged {
		hubapi.NudgeSync(s.state)
	}
	s.uiOK(w, sessKey, "Skill saved.", "/skills/"+home.Key()+"/"+res.Slug.String(), nil)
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
	if _, delErr := hubapi.DeleteSkills(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), []hubapi.SkillTarget{{
		Home: home,
		Name: slug,
	}}); delErr != nil {
		s.writeUIChangeError(w, delErr)
		return
	}
	if home.Kind == catalog.SkillHomePrivate {
		s.pruneGlobalLockFiles([]string{slug.String()})
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill deleted.", "/skills", nil)
}

func parseUISkillTargets(req uiActionRequest) ([]hubapi.SkillTarget, string) {
	rawSkills := make([]string, 0, len(req.Skills))
	rawSkills = append(rawSkills, req.Skills...)
	if raw, ok := req.Payload["skills"]; ok && len(raw) > 0 {
		var arr []string
		if err := json.Unmarshal(raw, &arr); err == nil {
			rawSkills = append(rawSkills, arr...)
		} else {
			var csv string
			if err := json.Unmarshal(raw, &csv); err == nil && strings.TrimSpace(csv) != "" {
				for _, part := range strings.Split(csv, ",") {
					if p := strings.TrimSpace(part); p != "" {
						rawSkills = append(rawSkills, p)
					}
				}
			} else {
				return nil, "Invalid skills list."
			}
		}
	}
	if len(rawSkills) == 0 {
		return nil, "Pick at least one skill first."
	}

	seen := make(map[string]struct{}, len(rawSkills))
	targets := make([]hubapi.SkillTarget, 0, len(rawSkills))
	for _, rawKey := range rawSkills {
		key := strings.TrimSpace(rawKey)
		homePart, namePart, hasSlash := strings.Cut(key, "/")
		if !hasSlash || homePart == "" || namePart == "" || strings.Contains(namePart, "/") {
			return nil, "Invalid skill target."
		}
		home, hErr := parseUISkillHome(homePart)
		if hErr != nil || home.Kind == catalog.SkillHomePublic {
			return nil, "Invalid skill home."
		}
		slug, sErr := kernel.NewSlug(namePart)
		if sErr != nil {
			return nil, "Invalid skill name."
		}
		canon := home.Key() + "/" + slug.String()
		if _, dup := seen[canon]; dup {
			continue
		}
		seen[canon] = struct{}{}
		targets = append(targets, hubapi.SkillTarget{Home: home, Name: slug})
	}
	if len(targets) == 0 {
		return nil, "Pick at least one skill first."
	}
	return targets, ""
}

func (s *Server) uiSkillsBulkDelete(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	targets, errMsg := parseUISkillTargets(req)
	if errMsg != "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	var deletedGlobal []string
	for _, item := range targets {
		if item.Home.Kind == catalog.SkillHomePrivate {
			deletedGlobal = append(deletedGlobal, item.Name.String())
		}
	}

	if _, delErr := hubapi.DeleteSkills(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), targets); delErr != nil {
		s.writeUIChangeError(w, delErr)
		return
	}
	s.pruneGlobalLockFiles(deletedGlobal)
	hubapi.NudgeSync(s.state)

	msg := fmt.Sprintf("Removed %d skills.", len(targets))
	if len(targets) == 1 {
		msg = "Removed 1 skill."
	}
	s.uiOK(w, sessKey, msg, "/skills", map[string]any{"removed": len(targets)})
}

func (s *Server) uiSkillsBulkAgents(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	targets, errMsg := parseUISkillTargets(req)
	if errMsg != "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": errMsg})
		return
	}
	agentParam := strings.TrimSpace(payloadString(req.Payload, "agent"))
	if agentParam == "" {
		agentParam = "all"
	}
	wantOn, hasOn := payloadBool(req.Payload, "on")
	if !hasOn {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing on parameter."})
		return
	}

	if _, cErr := hubapi.SetSkillsAgents(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), targets, agentParam, wantOn); cErr != nil {
		s.writeUIChangeError(w, cErr)
		return
	}
	hubapi.NudgeSync(s.state)

	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/skills"
	}
	msg := fmt.Sprintf("Disabled %d skills.", len(targets))
	if wantOn {
		msg = fmt.Sprintf("Enabled %d skills.", len(targets))
	}
	if len(targets) == 1 {
		if wantOn {
			msg = "Enabled 1 skill."
		} else {
			msg = "Disabled 1 skill."
		}
	}
	s.uiOK(w, sessKey, msg, back, map[string]any{"updated": len(targets)})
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
	res, err := hubapi.CreateInstruction(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.CreateInstructionRequest{
		Scope:       payloadString(req.Payload, "scope"),
		File:        payloadString(req.Payload, "file"),
		Body:        payloadString(req.Payload, "body"),
		PrepareBody: true,
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Instruction created.", res.Redirect, nil)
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
	res, err := hubapi.SaveInstruction(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.SaveInstructionRequest{
		Scope:    scopeKey,
		File:     fileName,
		Text:     payloadString(req.Payload, "body"),
		BaseHash: strings.TrimSpace(payloadString(req.Payload, "base")),
		Message:  "Update " + fileName,
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	if !res.Unchanged {
		hubapi.NudgeSync(s.state)
	}
	s.uiOK(w, sessKey, "Instructions saved.", res.Redirect, nil)
}

func (s *Server) uiCreateMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	res, err := hubapi.CreateMemory(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.CreateMemoryRequest{
		Name:  payloadString(req.Payload, "name"),
		Scope: payloadString(req.Payload, "scope"),
		Body:  payloadString(req.Payload, "body"),
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Memory note created.", "/memory/"+res.Name, nil)
}

func (s *Server) uiSaveMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	scopeParam := strings.TrimSpace(payloadString(req.Payload, "scope"))
	res, err := hubapi.SaveMemory(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.SaveMemoryRequest{
		Name:     name,
		Scope:    scopeParam,
		Text:     payloadString(req.Payload, "body"),
		BaseHash: strings.TrimSpace(payloadString(req.Payload, "base")),
		Message:  "Update memory " + name,
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	if !res.Unchanged {
		hubapi.NudgeSync(s.state)
	}
	redirect := "/memory/" + url.PathEscape(name)
	if scopeParam != "" && scopeParam != "global" {
		redirect += "?scope=" + url.QueryEscape(scopeParam)
	}
	s.uiOK(w, sessKey, "Memory note saved.", redirect, nil)
}

func (s *Server) uiDeleteMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	scopeParam := strings.TrimSpace(payloadString(req.Payload, "scope"))
	if _, err := hubapi.DeleteMemory(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.DeleteMemoryRequest{
		Name:  name,
		Scope: scopeParam,
	}); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	redirect := "/memory"
	if scopeParam != "" && scopeParam != "global" {
		redirect += "?scope=" + url.QueryEscape(scopeParam)
	}
	s.uiOK(w, sessKey, "Memory note deleted.", redirect, nil)
}

func (s *Server) uiDuplicateMemory(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	scopeParam := strings.TrimSpace(payloadString(req.Payload, "scope"))
	res, err := hubapi.DuplicateMemory(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.DuplicateMemoryRequest{
		Name:    name,
		Scope:   scopeParam,
		NewName: payloadString(req.Payload, "new_name"),
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	redirect := "/memory/" + url.PathEscape(res.Name)
	if scopeParam != "" && scopeParam != "global" {
		redirect += "?scope=" + url.QueryEscape(scopeParam)
	}
	s.uiOK(w, sessKey, "Memory note duplicated.", redirect, map[string]any{"name": res.Name})
}

func (s *Server) uiSaveHook(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scope := strings.TrimSpace(payloadString(req.Payload, "scope"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scope == "" {
			scope = strings.TrimSpace(parts[0])
		}
		if nameRaw == "" {
			nameRaw = strings.TrimSpace(parts[1])
		}
	} else if scope == "" && strings.TrimSpace(req.Target) != "" {
		scope = strings.TrimSpace(req.Target)
	}
	if scope == "" {
		scope = "global"
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid hook name."})
		return
	}
	_, repoRoot, hooksDir, scopeErr := hubapi.ResolveHookRepoScope(s.state, scope)
	if scopeErr != nil {
		s.writeUIChangeError(w, scopeErr)
		return
	}

	isNewFlag, hasIsNew := payloadBool(req.Payload, "is_new")
	if !hasIsNew {
		if c, okC := payloadBool(req.Payload, "create"); okC {
			isNewFlag = c
			hasIsNew = true
		}
	}

	// Preserve existing hook manifest fields when editing if not explicitly overridden.
	var existing *store.LoadedHook
	if loaded, rErr := store.ReadHookIn(repoRoot, hooksDir, slug); rErr == nil {
		existing = &loaded
	}
	isNew := existing == nil
	if hasIsNew {
		isNew = isNewFlag
	}

	var fields store.HookFields
	if existing != nil && !isNew {
		fields = store.HookFieldsOf(existing.Manifest)
	} else {
		fields = store.HookFields{
			Mode:    catalog.HookModeStandard,
			Event:   catalog.HookPreToolUse,
			Run:     store.HookScriptName,
			Enabled: true,
		}
	}

	if payloadHas(req.Payload, "description") {
		fields.Description = strings.TrimSpace(payloadString(req.Payload, "description"))
	}
	if payloadHas(req.Payload, "hook_mode") || payloadHas(req.Payload, "mode") {
		rawHM := strings.TrimSpace(payloadString(req.Payload, "hook_mode"))
		if rawHM == "" {
			rawHM = strings.TrimSpace(payloadString(req.Payload, "mode"))
		}
		if rawHM != "" {
			parsedHM, hmErr := catalog.ParseHookMode(rawHM)
			if hmErr != nil {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick standard or custom hook mode."})
				return
			}
			fields.Mode = parsedHM
		}
	}
	if fields.Mode == catalog.HookModeCustom {
		if payloadHas(req.Payload, "events") {
			rawEvs := payloadStringSlice(req.Payload, "events")
			seenEv := map[catalog.HookEvent]struct{}{}
			customEvs := make([]catalog.HookEvent, 0, len(rawEvs))
			for _, re := range rawEvs {
				parsedEv, pErr := catalog.ParseHookEvent(re)
				if pErr != nil {
					s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": pErr.Error()})
					return
				}
				if _, dup := seenEv[parsedEv]; !dup {
					seenEv[parsedEv] = struct{}{}
					customEvs = append(customEvs, parsedEv)
				}
			}
			fields.Events = customEvs
		}
		fields.Replaces = nil
	} else if payloadHas(req.Payload, "event") {
		evRaw := strings.TrimSpace(payloadString(req.Payload, "event"))
		if evRaw == "" {
			evRaw = catalog.HookPreToolUse.ID()
		}
		ev, evErr := catalog.ParseHookEvent(evRaw)
		if evErr != nil {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": evErr.Error()})
			return
		}
		fields.Event = ev
	}
	rawMatcher := ""
	if fields.Matcher != nil {
		rawMatcher = *fields.Matcher
	}
	if payloadHas(req.Payload, "matcher") {
		rawMatcher = strings.TrimSpace(payloadString(req.Payload, "matcher"))
		if rawMatcher != "" {
			m := rawMatcher
			fields.Matcher = &m
		} else {
			fields.Matcher = nil
		}
	}
	if payloadHas(req.Payload, "timeout") {
		rawT := strings.TrimSpace(payloadString(req.Payload, "timeout"))
		if rawT == "" {
			fields.Timeout = nil
		} else {
			n, tErr := strconv.ParseUint(rawT, 10, 32)
			if tErr != nil || n == 0 || n > uint64(store.MaxHookTimeout) {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Timeout must be between 1 and %d seconds.", store.MaxHookTimeout)})
				return
			}
			v := uint32(n)
			fields.Timeout = &v
		}
	}
	if payloadHas(req.Payload, "harnesses") {
		rawH := payloadStringSlice(req.Payload, "harnesses")
		seenH := map[kernel.HarnessKind]struct{}{}
		chosen := make([]kernel.HarnessKind, 0, len(rawH))
		for _, h := range rawH {
			hk, hErr := kernel.ParseHarnessKind(h)
			if hErr != nil {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("Unknown harness %q.", h)})
				return
			}
			if _, dup := seenH[hk]; !dup {
				seenH[hk] = struct{}{}
				chosen = append(chosen, hk)
			}
		}
		fields.Harnesses = chosen
	}
	if payloadHas(req.Payload, "run") && isNew {
		runFile := strings.TrimSpace(payloadString(req.Payload, "run"))
		if runFile != "" {
			if runErr := store.CheckHookRun(runFile); runErr != nil {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": runErr.Error()})
				return
			}
			fields.Run = runFile
		}
	}
	if fields.Run == "" {
		fields.Run = store.HookScriptName
	}
	if b, has := payloadBool(req.Payload, "enabled"); has {
		fields.Enabled = b
	}

	folder := store.HookFolderRelIn(hooksDir, slug)
	script := payloadString(req.Payload, "script")
	if !payloadHas(req.Payload, "script") && existing != nil && !isNew {
		scriptFull := filepath.Join(repoRoot, filepath.FromSlash(folder), fields.Run)
		rawScript, sErr := safefs.ReadBoundedRegularUnder(repoRoot, scriptFull, store.MaxHookBytes)
		if sErr != nil {
			msg := "Could not read existing hook script."
			if errors.Is(sErr, safefs.ErrSymlink) {
				msg = "Hook script is a symlink; Mixtape only edits real files."
			} else if errors.Is(sErr, safefs.ErrTooLarge) {
				msg = sErr.Error()
			}
			s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": msg})
			return
		}
		script = string(rawScript)
	}
	script = strings.ReplaceAll(script, "\r\n", "\n")
	if strings.TrimSpace(script) == "" {
		script = "#!/bin/sh\n"
	}

	res, saveErr := hubapi.SaveHook(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.SaveHookRequest{
		Scope:      scope,
		Name:       slug.String(),
		IsNew:      isNew,
		BaseHash:   strings.TrimSpace(payloadString(req.Payload, "base")),
		Fields:     fields,
		Script:     script,
		RawMatcher: rawMatcher,
		Message:    "Save hook " + slug.String(),
	})
	if saveErr != nil {
		s.writeUIChangeError(w, saveErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Hook saved.", "/hooks/"+url.PathEscape(scope)+"/"+res.Slug.String(), nil)
}

func (s *Server) uiToggleHook(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scope := strings.TrimSpace(payloadString(req.Payload, "scope"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scope == "" {
			scope = strings.TrimSpace(parts[0])
		}
		if nameRaw == "" {
			nameRaw = strings.TrimSpace(parts[1])
		}
	}
	if scope == "" {
		scope = "global"
	}
	var enabledPtr *bool
	if b, has := payloadBool(req.Payload, "enabled"); has {
		enabledPtr = &b
	}
	res, err := hubapi.ToggleHook(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.ToggleHookRequest{
		Scope:    scope,
		Name:     nameRaw,
		Enabled:  enabledPtr,
		BaseHash: strings.TrimSpace(payloadString(req.Payload, "base")),
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	if !res.Unchanged {
		hubapi.NudgeSync(s.state)
	}
	s.uiOK(w, sessKey, "Hook updated.", "/hooks", nil)
}

func (s *Server) uiDeleteHook(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scope := strings.TrimSpace(payloadString(req.Payload, "scope"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scope == "" {
			scope = strings.TrimSpace(parts[0])
		}
		if nameRaw == "" {
			nameRaw = strings.TrimSpace(parts[1])
		}
	}
	if scope == "" {
		scope = "global"
	}
	if _, err := hubapi.DeleteHook(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.DeleteHookRequest{
		Scope: scope,
		Name:  nameRaw,
	}); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Hook deleted.", "/hooks", nil)
}

func parseUIArgs(m map[string]json.RawMessage) []string {
	raw, ok := m["args"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		var out []string
		for _, a := range arr {
			if t := strings.TrimSpace(a); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	rawStr := payloadString(m, "args")
	if strings.TrimSpace(rawStr) == "" {
		return nil
	}
	if strings.Contains(rawStr, "\n") {
		return parseLineList(rawStr)
	}
	return strings.Fields(rawStr)
}

func (s *Server) uiSaveMCP(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	rawExtras := []string{req.Target}
	for _, field := range []string{
		"name",
		"old",
		"description",
		"url",
		"key",
		"key_select",
		"key_custom",
		"header_name",
		"oauth_token_key",
		"oauth_client_id",
		"oauth_client_secret",
		"oauth_authorize_url",
		"oauth_token_url",
		"machines_extra",
	} {
		rawExtras = append(rawExtras, payloadString(req.Payload, field))
	}
	for _, field := range []string{"machines", "machine"} {
		rawExtras = append(rawExtras, payloadStringSlice(req.Payload, field)...)
	}
	rawExtras = append(rawExtras, strings.FieldsFunc(payloadString(req.Payload, "machines_extra"), func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})...)
	for _, field := range []string{"requires", "tools", "approve_tools"} {
		rawExtras = append(rawExtras, parseLineList(payloadString(req.Payload, field))...)
		rawExtras = append(rawExtras, payloadStringSlice(req.Payload, field)...)
	}
	rawExtras = append(rawExtras, parseUIOAuthScopes(req.Payload, "oauth_scopes")...)

	rawEnv := payloadString(req.Payload, "env")
	if secErr := hubapi.ValidateNoMCPSecret(store.ServerInput{
		Command: strings.TrimSpace(payloadString(req.Payload, "command")),
		Args:    parseUIArgs(req.Payload),
	}, rawEnv, rawExtras...); secErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": hubapi.MCPSecretRefusalMsg})
		return
	}

	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if nameRaw == "" {
		nameRaw = strings.TrimSpace(req.Target)
	}
	oldName := strings.TrimSpace(payloadString(req.Payload, "old"))
	if oldName == "" {
		oldName = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Server name must be a lowercase slug."})
		return
	}

	_, saveErr := hubapi.SaveMCPServer(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.SaveMCPServerRequest{
		OldName:   oldName,
		BaseHash:  strings.TrimSpace(payloadString(req.Payload, "base")),
		RawEnv:    rawEnv,
		RawExtras: rawExtras,
		Message:   "Save MCP server " + slug.String(),
		Build: func(current string) (string, store.ServerInput, error) {
			parsedCurrent := store.ParseMCP(current)
			var in store.ServerInput
			var existed bool
			if oldName == "" {
				if hubapi.MCPServerExistsInText(current, slug.String()) {
					return "", store.ServerInput{}, &hubapi.WriteError{
						Status:  http.StatusConflict,
						Message: fmt.Sprintf("server named %s is already in Mixtape", slug.String()),
					}
				}
				in.Kind = catalog.MCPKindLocal
			} else {
				in, existed = hubapi.ServerInputFromExisting(parsedCurrent, oldName)
				if !existed {
					in.Kind = catalog.MCPKindLocal
				}
			}
			in.Name = slug.String()

			if payloadHas(req.Payload, "kind") {
				if kRaw := strings.TrimSpace(payloadString(req.Payload, "kind")); kRaw != "" {
					in.Kind = catalog.MCPKind(kRaw)
				}
			}
			if payloadHas(req.Payload, "description") {
				in.Description = strings.TrimSpace(payloadString(req.Payload, "description"))
			}
			if payloadHas(req.Payload, "command") {
				in.Command = strings.TrimSpace(payloadString(req.Payload, "command"))
			}
			if payloadHas(req.Payload, "args") {
				in.Args = parseUIArgs(req.Payload)
			}
			if payloadHas(req.Payload, "url") {
				in.URL = strings.TrimSpace(payloadString(req.Payload, "url"))
			}
			if payloadHas(req.Payload, "env") {
				envMap, eErrMsg := parseEnvLinesStrict(rawEnv)
				if eErrMsg != "" {
					return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: eErrMsg}
				}
				in.Env = envMap
			}
			if payloadHas(req.Payload, "requires") {
				in.Requires = parseLineList(payloadString(req.Payload, "requires"))
			}
			if b, okB := payloadBool(req.Payload, "network"); okB {
				netCopy := b
				in.Network = &netCopy
			}
			if payloadHas(req.Payload, "tools") {
				in.Tools = parseLineList(payloadString(req.Payload, "tools"))
			}
			if payloadHas(req.Payload, "approve_tools") {
				in.ApproveTools = parseLineList(payloadString(req.Payload, "approve_tools"))
			}
			if b, okB := payloadBool(req.Payload, "approve_destructive"); okB {
				in.ApproveDestructive = b
			}

			if in.Kind == catalog.MCPKindRemote && (payloadHas(req.Payload, "auth_mode") || payloadHas(req.Payload, "key") || payloadHas(req.Payload, "key_select") || payloadHas(req.Payload, "key_custom") || payloadHas(req.Payload, "header_mode") || payloadHas(req.Payload, "header_name") || payloadHas(req.Payload, "oauth_token_key") || payloadHas(req.Payload, "oauth_scopes") || payloadHas(req.Payload, "oauth_client_id") || payloadHas(req.Payload, "oauth_client_secret") || payloadHas(req.Payload, "oauth_authorize_url") || payloadHas(req.Payload, "oauth_token_url")) {
				authMode := strings.TrimSpace(payloadString(req.Payload, "auth_mode"))
				if authMode == "" {
					switch {
					case in.Auth.OAuth:
						authMode = "oauth2"
					case in.Auth.Key != "":
						authMode = "key"
					default:
						authMode = "none"
					}
				}
				switch authMode {
				case "none":
					in.Auth = store.RemoteAuth{}
				case "key":
					keyName := strings.TrimSpace(payloadString(req.Payload, "key"))
					if keyName == "" {
						sel := strings.TrimSpace(payloadString(req.Payload, "key_select"))
						if sel != "" && sel != "__custom__" {
							keyName = sel
						} else {
							keyName = strings.TrimSpace(payloadString(req.Payload, "key_custom"))
						}
					}
					if keyName == "" && !payloadHas(req.Payload, "key") && !payloadHas(req.Payload, "key_select") && !payloadHas(req.Payload, "key_custom") {
						if !in.Auth.OAuth {
							keyName = in.Auth.Key
						}
					}
					if keyName == "" {
						return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Specify a secret key name or choose None for Remote auth."}
					}
					headerMode := strings.TrimSpace(payloadString(req.Payload, "header_mode"))
					headerName := strings.TrimSpace(payloadString(req.Payload, "header_name"))
					if headerMode == "bearer" {
						headerName = ""
					} else if headerMode == "custom" && headerName == "" {
						return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Give the custom header name or choose Authorization: Bearer."}
					} else if headerMode == "" && !payloadHas(req.Payload, "header_name") {
						headerName = in.Auth.Header
					}
					in.Auth = store.RemoteAuth{Key: keyName, Header: headerName}
				case "oauth2":
					var auth store.RemoteAuth
					if in.Auth.OAuth {
						auth = in.Auth
					}
					auth.OAuth = true
					auth.Header = ""
					if payloadHas(req.Payload, "oauth_token_key") {
						auth.Key = strings.TrimSpace(payloadString(req.Payload, "oauth_token_key"))
					}
					if payloadHas(req.Payload, "oauth_scopes") {
						auth.OAuthScopes = parseUIOAuthScopes(req.Payload, "oauth_scopes")
					}
					if payloadHas(req.Payload, "oauth_client_id") {
						auth.OAuthClientID = strings.TrimSpace(payloadString(req.Payload, "oauth_client_id"))
					}
					if payloadHas(req.Payload, "oauth_client_secret") {
						auth.OAuthClientSecret = strings.TrimSpace(payloadString(req.Payload, "oauth_client_secret"))
					}
					if payloadHas(req.Payload, "oauth_authorize_url") {
						auth.OAuthAuthorizeURL = strings.TrimSpace(payloadString(req.Payload, "oauth_authorize_url"))
					}
					if payloadHas(req.Payload, "oauth_token_url") {
						auth.OAuthTokenURL = strings.TrimSpace(payloadString(req.Payload, "oauth_token_url"))
					}
					in.Auth = auth
				default:
					return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Choose none, key, or oauth2 for auth_mode."}
				}
			}

			if payloadHas(req.Payload, "harnesses_mode") || payloadHas(req.Payload, "harnesses") {
				hMode := strings.TrimSpace(payloadString(req.Payload, "harnesses_mode"))
				rawHs := payloadStringSlice(req.Payload, "harnesses")
				if hMode == "" {
					if len(rawHs) > 0 {
						hMode = "only"
					} else {
						hMode = "all"
					}
				}
				switch hMode {
				case "all":
					in.Harnesses = nil
				case "only", "except":
					chosen := make([]kernel.HarnessKind, 0, len(rawHs))
					for _, h := range rawHs {
						hk, hErr := kernel.ParseHarnessKind(h)
						if hErr != nil {
							return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: fmt.Sprintf("Unknown agent %q.", h)}
						}
						chosen = append(chosen, hk)
					}
					if len(chosen) == 0 {
						return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Pick at least one agent, or choose Every agent."}
					}
					if hMode == "only" {
						hf := catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: chosen}}
						in.Harnesses = &hf
					} else {
						hf := catalog.HarnessFilter{Value: catalog.HarnessFilterExcept{Harnesses: chosen}}
						in.Harnesses = &hf
					}
				default:
					return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Invalid harnesses_mode."}
				}
			}

			if payloadHas(req.Payload, "machines_mode") || payloadHas(req.Payload, "machines") {
				mMode := strings.TrimSpace(payloadString(req.Payload, "machines_mode"))
				rawMs := payloadStringSlice(req.Payload, "machines")
				if mMode == "" {
					if len(rawMs) > 0 {
						mMode = "only"
					} else {
						mMode = "all"
					}
				}
				switch mMode {
				case "all":
					in.Machines = nil
				case "only":
					if len(rawMs) == 0 {
						return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Pick at least one machine, or choose All machines."}
					}
					in.Machines = rawMs
				default:
					return "", store.ServerInput{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Invalid machines_mode."}
				}
			}

			switch in.Kind {
			case catalog.MCPKindLocal:
				in.URL = ""
				in.Auth = store.RemoteAuth{}
				in.Tools = nil
				in.ApproveTools = nil
				in.ApproveDestructive = false
				in.Network = nil
			case catalog.MCPKindHub:
				in.URL = ""
				in.Auth = store.RemoteAuth{}
				in.Requires = nil
			case catalog.MCPKindRemote:
				in.Command = ""
				in.Args = nil
				in.Env = nil
				in.Requires = nil
				in.Network = nil
			}

			saveOld := ""
			if existed {
				saveOld = oldName
			}
			return saveOld, in, nil
		},
	})
	if saveErr != nil {
		s.writeUIChangeError(w, saveErr)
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
	if _, err := hubapi.DeleteMCPServer(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), nameRaw); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "MCP server removed.", "/mcp", nil)
}

func (s *Server) uiSetMCPSecret(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	valBuf, err := decodePayloadSecretBytes(req.Payload, "value")
	defer clear(valBuf)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Secret value is required."})
		return
	}
	if _, setErr := hubapi.SetMCPSecret(s.state, name, valBuf); setErr != nil {
		s.writeUIChangeError(w, setErr)
		return
	}
	// Never echo the secret value in the response!
	s.uiOK(w, sessKey, "Secret saved.", "/mcp", map[string]any{"name": name})
}

func (s *Server) uiDropMCPSecret(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	if err := hubapi.DeleteMCPSecret(s.state, name); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Secret removed.", "/mcp", map[string]any{"name": name})
}

func (s *Server) uiMCPProbe(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	res, err := s.probeMCPServer(r.Context(), name)
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	data := map[string]any{"name": res.Name}
	if res.HasSnapshot {
		data["health"] = res.Health
		data["tool_count"] = res.ToolCount
		if res.HealthError != "" {
			data["health_error"] = res.HealthError
		}
	}
	s.uiOK(w, sessKey, "Server tested.", "/mcp", data)
}

func (s *Server) uiMCPOAuthStart(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	res, err := s.startMCPOAuth(r.Context(), w, name)
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "OAuth sign-in started.", "/mcp", map[string]any{
		"auth_url":        res.AuthURL,
		"oauth_tools_url": res.ToolsURL,
	})
}

func (s *Server) uiMCPApprove(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Gateway == nil || s.state.Gateway.Approvals == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Tool approvals unavailable."})
		return
	}
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if id == "" {
		id = strings.TrimSpace(req.Target)
	}
	if id == "" {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Approval ID is required."})
		return
	}
	approve := false
	if dec := strings.ToLower(strings.TrimSpace(payloadString(req.Payload, "decision"))); dec != "" {
		switch dec {
		case "approve", "approved", "allow":
			approve = true
		case "deny", "decline", "declined", "reject":
			approve = false
		default:
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Decision must be approve or deny."})
			return
		}
	} else if b, okB := payloadBool(req.Payload, "approve"); okB {
		approve = b
	} else {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Decision must be approve or deny."})
		return
	}
	if _, err := s.state.Gateway.Approvals.Decide(id, approve); err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	msg := "Tool call denied."
	if approve {
		msg = "Tool call approved."
	}
	s.uiOK(w, sessKey, msg, "/mcp", map[string]any{"id": id, "approved": approve})
}

func safeProposalBackRoute(raw string) string {
	const fallback = "/memory/proposals"
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return fallback
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fallback
		}
	}
	norm, ok := coreui.NormalizeRoute(raw)
	if !ok {
		return fallback
	}
	rm, okRoute := coreui.RouteByPath(norm)
	if !okRoute {
		return fallback
	}
	switch rm.Path {
	case "/", "/skills", "/instructions", "/memory", "/hooks", "/board", "/mcp", "/cookies", "/machines", "/agents", "/artifacts", "/settings":
		return norm
	default:
		return fallback
	}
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
	back := safeProposalBackRoute(payloadString(req.Payload, "back"))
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
		s.uiOK(w, sessKey, "Proposal approved.", back, nil)
		return
	}
	if err := hubapi.DeclineProposal(s.state, actor, id, payloadString(req.Payload, "note")); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Proposal declined.", back, nil)
}

func (s *Server) writeUIChangeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var we *hubapi.WriteError
	if errors.As(err, &we) {
		status = we.HTTPStatus()
	} else {
		var ce *hubapi.ChangeError
		if errors.As(err, &ce) {
			status = ce.HTTPStatus()
		}
	}
	s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *Server) uiCookiesToggle(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	enabled, ok := payloadBool(req.Payload, "enabled")
	if !ok {
		enabled = !s.state.Writer.Settings().Cookies
	}
	if err := hubapi.ToggleCookies(s.state, enabled); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Browser sign-ins updated.", "/cookies", nil)
}

func (s *Server) uiCookiesMode(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if _, err := hubapi.SetCookiesMode(s.state, payloadString(req.Payload, "mode")); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Cookie sync mode saved.", "/cookies", nil)
}

func uiCookieTarget(m map[string]json.RawMessage) *cookies.CookieTarget {
	name := strings.TrimSpace(payloadString(m, "name"))
	if name == "" {
		return nil
	}
	p := strings.TrimSpace(payloadString(m, "path"))
	if p == "" {
		p = "/"
	}
	return &cookies.CookieTarget{Name: name, Path: p}
}

func (s *Server) uiCookiesMachineRole(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	clientID := strings.TrimSpace(payloadString(req.Payload, "client_id"))
	if clientID == "" {
		clientID = strings.TrimSpace(req.Target)
	}
	if err := hubapi.SetCookiesMachineRole(s.state, clientID, payloadString(req.Payload, "role"), payloadString(req.Payload, "browser")); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Machine cookie role saved.", "/cookies", nil)
}

func (s *Server) uiCookiesSiteAdd(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	domain := strings.TrimSpace(payloadString(req.Payload, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(req.Target)
	}
	if err := hubapi.KeepCookieSite(s.state, domain, uiCookieTarget(req.Payload)); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Site added.", "/cookies", nil)
}

func (s *Server) uiCookiesSiteRevoke(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	domain := strings.TrimSpace(payloadString(req.Payload, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(req.Target)
	}
	if err := hubapi.RevokeCookieSite(s.state, domain, uiCookieTarget(req.Payload)); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Site blocked.", "/cookies", nil)
}

func (s *Server) uiCookiesSiteRemove(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	domain := strings.TrimSpace(payloadString(req.Payload, "domain"))
	if domain == "" {
		domain = strings.TrimSpace(req.Target)
	}
	if err := hubapi.RemoveCookieSite(s.state, domain); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Site removed.", "/cookies", nil)
}

func (s *Server) uiCookiesRevokeAll(w http.ResponseWriter, sessKey string) {
	if err := hubapi.RevokeAllCookies(s.state); err != nil {
		s.writeUIChangeError(w, err)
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
	if remErr := hubapi.RemoveAgentWorkspace(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), slug); remErr != nil {
		s.writeUIChangeError(w, remErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Agent workspace disconnected.", "/agents", nil)
}

func (s *Server) uiSyncPause(w http.ResponseWriter, sessKey string) {
	if err := hubapi.PauseSyncDelegation(s.state); err != nil {
		s.writeUIChangeError(w, err)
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
	var settingsReq hubapi.HubSettingsRequest
	if v, ok := payloadBool(req.Payload, "push_after_save"); ok {
		settingsReq.PushAfterSave = &v
	}
	if v, ok := payloadBool(req.Payload, "cookies"); ok {
		settingsReq.Cookies = &v
	}
	if v, ok := payloadBool(req.Payload, "artifacts"); ok {
		settingsReq.Artifacts = &v
	}
	if err := hubapi.SaveHubSettings(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), settingsReq); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	redirect := "/settings"
	if strings.TrimSpace(req.Target) == "/artifacts" {
		redirect = "/artifacts"
	}
	s.uiOK(w, sessKey, "Settings saved.", redirect, nil)
}

func (s *Server) uiPasskeyWindowSave(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if err := s.savePasskeyWindow(sessKey, payloadString(req.Payload, "seconds"), req.Grant); err != nil {
		if errors.Is(err, webauth.ErrWindowNeedsConfirm) {
			s.writePasskeyRequired(w, webauth.ConfirmPasskeyWindow, false)
			return
		}
		var we *hubapi.WriteError
		if errors.As(err, &we) {
			s.writeUINoStoreJSON(w, we.HTTPStatus(), map[string]string{"error": we.Error()})
			return
		}
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	s.uiOK(w, sessKey, "Passkey verification window updated.", "/settings", nil)
}

func (s *Server) uiDreamSave(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	updateReq := hubapi.DreamUpdateRequest{
		Cadence:           payloadString(req.Payload, "cadence"),
		MachineSet:        payloadHas(req.Payload, "machine"),
		Machine:           payloadString(req.Payload, "machine"),
		AgentSet:          payloadHas(req.Payload, "agent"),
		Agent:             payloadString(req.Payload, "agent"),
		MemoryScope:       payloadString(req.Payload, "memory"),
		InstructionsScope: payloadString(req.Payload, "instructions"),
		SkillsScope:       payloadString(req.Payload, "skills"),
	}
	if en, ok := payloadBool(req.Payload, "enabled"); ok {
		updateReq.Enabled = &en
	}
	if payloadHas(req.Payload, "session_threshold") {
		rawThr := strings.TrimSpace(payloadString(req.Payload, "session_threshold"))
		if rawThr != "" {
			n, pErr := strconv.ParseUint(rawThr, 10, 32)
			if pErr != nil {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Session count must be a whole number."})
				return
			}
			v := uint32(n)
			updateReq.SessionThreshold = &v
		}
	}
	if payloadHas(req.Payload, "deep_interval_days") {
		rawDeep := strings.TrimSpace(payloadString(req.Payload, "deep_interval_days"))
		if rawDeep != "" {
			n, pErr := strconv.ParseUint(rawDeep, 10, 32)
			if pErr != nil {
				s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Deep audit interval must be a whole number of days."})
				return
			}
			v := uint32(n)
			updateReq.DeepIntervalDays = &v
		}
	}
	if _, err := hubapi.UpdateDreamConfig(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), updateReq); err != nil {
		s.writeUIChangeError(w, err)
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

func (s *Server) uiApplyUpdates(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	out, err := s.confirmApplyHubUpdate(r.Context(), sessKey, req.Grant)
	if err != nil {
		if errors.Is(err, webauth.ErrUpdateNeedsConfirm) {
			s.writePasskeyRequired(w, webauth.ConfirmHubUpdate, true)
			return
		}
		var we *hubapi.WriteError
		if errors.As(err, &we) {
			s.writeUINoStoreJSON(w, we.HTTPStatus(), map[string]string{"error": we.Error()})
			return
		}
		status := http.StatusBadGateway
		if errors.Is(err, webauth.ErrUpdateBusy) {
			status = http.StatusConflict
		}
		s.writeUINoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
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
	origin := s.state.Writer.CurrentOrigin()
	cmd := fmt.Sprintf("mxtp pair %s %s", origin, code)
	if hubapi.HasBuilds(s.state.Writer.StateDir) {
		cmd = hubapi.InstallCommand(origin, code)
	}
	deepLink := webauth.PairURI(origin, code)
	s.uiOK(w, sessKey, "Pairing code created.", "/machines", map[string]any{
		"code":        code,
		"origin":      origin,
		"deep_link":   deepLink,
		"command":     cmd,
		"ttl_seconds": uint64(hubapi.PairingTTL.Seconds()),
	})
}

// ---------------------------------------------------------------- T-190b Parity UI Actions

func extractUISkillTarget(req uiActionRequest) (string, string) {
	homeKey := strings.TrimSpace(payloadString(req.Payload, "home"))
	nameRaw := strings.TrimSpace(payloadString(req.Payload, "name"))
	if (homeKey == "" || nameRaw == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if homeKey == "" {
			homeKey = strings.TrimSpace(parts[0])
		}
		if nameRaw == "" {
			nameRaw = strings.TrimSpace(parts[1])
		}
	}
	return homeKey, nameRaw
}

func (s *Server) uiSkillAgents(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey, nameRaw := extractUISkillTarget(req)
	home, err := parseUISkillHome(homeKey)
	slug, sErr := kernel.NewSlug(nameRaw)
	if err != nil || sErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill target."})
		return
	}
	if cat, catErr := s.state.Catalog(); catErr == nil && cat != nil {
		if _, exists := findSkill(cat, home, slug); !exists {
			s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Skill not found."})
			return
		}
	}
	agentParam := strings.TrimSpace(payloadString(req.Payload, "agent"))
	if agentParam == "" {
		agentParam = "all"
	}
	wantOn, hasOn := payloadBool(req.Payload, "on")
	if !hasOn {
		wantOn = true
	}
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), "Update agents for "+slug.String(), func(pl *catalog.Placements) error {
		rule := pl.Of(home, slug)
		if agentParam == "all" {
			if wantOn {
				rule.Off = nil
			} else {
				var off []kernel.HarnessKind
				for _, k := range kernel.AllHarnesses() {
					if k.IsHost() || k == kernel.HarnessClaudeDesktop {
						continue
					}
					off = append(off, k)
				}
				rule.Off = off
			}
		} else {
			target, kErr := kernel.ParseHarnessKind(agentParam)
			if kErr != nil {
				return fmt.Errorf("unknown agent %q", agentParam)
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
		}
		pl.Set(home, slug, rule)
		return nil
	}); cErr != nil {
		s.writeUIChangeError(w, cErr)
		return
	}
	hubapi.NudgeSync(s.state)
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/skills"
	}
	s.uiOK(w, sessKey, "Skill agents updated.", back, nil)
}

func (s *Server) uiSkillMachines(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey, nameRaw := extractUISkillTarget(req)
	home, err := parseUISkillHome(homeKey)
	slug, sErr := kernel.NewSlug(nameRaw)
	if err != nil || sErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill target."})
		return
	}
	if cat, catErr := s.state.Catalog(); catErr == nil && cat != nil {
		if _, exists := findSkill(cat, home, slug); !exists {
			s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Skill not found."})
			return
		}
	}
	reset, _ := payloadBool(req.Payload, "reset")
	machine := strings.TrimSpace(payloadString(req.Payload, "machine"))
	modeRaw := strings.TrimSpace(payloadString(req.Payload, "mode"))
	if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), "Update machines for "+slug.String(), func(pl *catalog.Placements) error {
		rule := pl.Of(home, slug)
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
			return errors.New("specify machine or reset=1")
		}
		pl.Set(home, slug, rule)
		return nil
	}); cErr != nil {
		s.writeUIChangeError(w, cErr)
		return
	}
	hubapi.NudgeSync(s.state)
	redirect := fmt.Sprintf("/skills/%s/%s", home.Key(), slug.String())
	s.uiOK(w, sessKey, "Skill machines updated.", redirect, nil)
}

func (s *Server) uiSkillUse(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey, nameRaw := extractUISkillTarget(req)
	home, err := parseUISkillHome(homeKey)
	slug, sErr := kernel.NewSlug(nameRaw)
	if err != nil || sErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill target."})
		return
	}
	useMode := strings.TrimSpace(payloadString(req.Payload, "use"))
	csrf := csrfHeader(r.Header)
	switch useMode {
	case "global":
		if home.Kind == catalog.SkillHomeProject {
			srcRoot, srcRepoKind, hasSrc := s.skillRepoRoot(home)
			dstHome := catalog.PrivateHome()
			dstRoot, dstRepoKind, hasDst := s.skillRepoRoot(dstHome)
			if !hasSrc || !hasDst {
				s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Repository not found."})
				return
			}
			if mvErr := s.moveSkillFolder(r, csrf, slug, home, srcRoot, srcRepoKind, dstHome, dstRoot, dstRepoKind, "Global"); mvErr != nil {
				s.writeUIChangeError(w, mvErr)
				return
			}
			hubapi.NudgeSync(s.state)
			s.uiOK(w, sessKey, "Moved skill to Global.", "/skills/private/"+slug.String(), nil)
			return
		}
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, csrf), "Use "+slug.String()+" globally", func(pl *catalog.Placements) error {
			if pl.Global == nil {
				return nil
			}
			rule := pl.Global[slug]
			rule.OnlyProjects = nil
			pl.Global[slug] = rule
			return nil
		}); cErr != nil {
			s.writeUIChangeError(w, cErr)
			return
		}
		hubapi.NudgeSync(s.state)
		s.uiOK(w, sessKey, "Skill set to global.", "/skills/"+home.Key()+"/"+slug.String(), nil)
	case "only":
		rawProjs := payloadStringSlice(req.Payload, "projects")
		var slugs []kernel.Slug
		for _, pRaw := range rawProjs {
			if pSlug, pErr := kernel.NewSlug(pRaw); pErr == nil {
				slugs = append(slugs, pSlug)
			}
		}
		if len(slugs) == 0 {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose at least one project."})
			return
		}
		sort.Slice(slugs, func(i, j int) bool { return slugs[i].String() < slugs[j].String() })
		if _, cErr := hubapi.EditPlacements(s.state, hubapi.OwnerActor(r.Header, csrf), "Limit "+slug.String()+" to selected projects", func(pl *catalog.Placements) error {
			if pl.Global == nil {
				pl.Global = make(map[kernel.Slug]catalog.Placement)
			}
			rule := pl.Global[slug]
			rule.OnlyProjects = &slugs
			pl.Global[slug] = rule
			return nil
		}); cErr != nil {
			s.writeUIChangeError(w, cErr)
			return
		}
		hubapi.NudgeSync(s.state)
		s.uiOK(w, sessKey, "Skill projects updated.", "/skills/"+home.Key()+"/"+slug.String(), nil)
	case "project":
		projSlug, pErr := kernel.NewSlug(strings.TrimSpace(payloadString(req.Payload, "project")))
		if pErr != nil {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a valid project."})
			return
		}
		dstHome := catalog.ProjectHome(projSlug)
		if home == dstHome {
			s.uiOK(w, sessKey, "Skill already in project.", "/skills/"+projSlug.String()+"/"+slug.String(), nil)
			return
		}
		srcRoot, srcRepoKind, hasSrc := s.skillRepoRoot(home)
		dstRoot, dstRepoKind, hasDst := s.skillRepoRoot(dstHome)
		if !hasSrc || !hasDst {
			s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Repository not found."})
			return
		}
		if mvErr := s.moveSkillFolder(r, csrf, slug, home, srcRoot, srcRepoKind, dstHome, dstRoot, dstRepoKind, projSlug.String()); mvErr != nil {
			s.writeUIChangeError(w, mvErr)
			return
		}
		hubapi.NudgeSync(s.state)
		s.uiOK(w, sessKey, "Moved skill to project.", "/skills/"+projSlug.String()+"/"+slug.String(), nil)
	default:
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose global, only, or project."})
	}
}

func (s *Server) uiSkillDuplicate(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	homeKey, nameRaw := extractUISkillTarget(req)
	home, err := parseUISkillHome(homeKey)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid skill target."})
		return
	}
	res, dupErr := hubapi.DuplicateSkill(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.DuplicateSkillRequest{
		Home:    home,
		Name:    nameRaw,
		NewName: payloadString(req.Payload, "new_name"),
	})
	if dupErr != nil {
		s.writeUIChangeError(w, dupErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Skill duplicated.", fmt.Sprintf("/skills/%s/%s", home.Key(), res.Slug.String()), map[string]any{"name": res.Slug.String()})
}

func (s *Server) uiSkillUpdatesAuto(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scope := strings.TrimSpace(payloadString(req.Payload, "scope"))
	if scope == "" {
		scope = strings.TrimSpace(req.Target)
	}
	mode := strings.TrimSpace(payloadString(req.Payload, "mode"))
	wantOn := mode == "on" || mode == "1" || mode == "true"
	if b, okB := payloadBool(req.Payload, "enabled"); okB && mode == "" {
		wantOn = b
	}
	if _, cErr := hubapi.SetSkillAutoUpdate(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), scope, mode, wantOn); cErr != nil {
		s.writeUIChangeError(w, cErr)
		return
	}
	hubapi.NudgeSync(s.state)
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/skills/updates"
	}
	s.uiOK(w, sessKey, "Auto-update setting saved.", back, nil)
}

func (s *Server) uiSkillUpdatesCheck(w http.ResponseWriter, r *http.Request, sessKey string) {
	checked, updatable, err := s.checkSkillUpdates(r.Context())
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.state.Invalidate()
	s.uiOK(w, sessKey, "Checked for skill updates.", "/skills/updates", map[string]any{
		"checked":   checked,
		"updatable": updatable,
	})
}

func (s *Server) uiSkillUpdatesApply(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	applyAll, _ := payloadBool(req.Payload, "all")
	key := strings.TrimSpace(payloadString(req.Payload, "key"))
	if key == "" && req.Target != "all" {
		key = strings.TrimSpace(req.Target)
	}
	if req.Target == "all" {
		applyAll = true
	}

	if applyAll {
		var picks []skillUpdateBatchPick
		if s.skillUpdates != nil {
			s.skillUpdates.mu.Lock()
			for _, k := range s.skillUpdates.order {
				if e, ok := s.skillUpdates.rows[k]; ok && (e.Status == "clean" || e.Status == "merged") {
					picks = append(picks, skillUpdateBatchPick{
						Key:         k,
						LocalPin:    e.LocalPin,
						UpstreamPin: e.UpstreamPin,
					})
				}
			}
			s.skillUpdates.mu.Unlock()
		}
		if len(picks) == 0 {
			s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": "Run Check for updates first, or no clean updates available."})
			return
		}
		updatedCount, err := s.applySkillUpdatesBatch(r.Context(), r.Header, csrfHeader(r.Header), picks)
		if err != nil {
			s.writeUIChangeError(w, err)
			return
		}
		if updatedCount > 0 {
			hubapi.NudgeSync(s.state)
		}
		s.uiOK(w, sessKey, fmt.Sprintf("Updated %d skill(s).", updatedCount), "/skills/updates", map[string]any{"updated": updatedCount})
		return
	}

	homePart, namePart, hasSlash := strings.Cut(key, "/")
	home, okHome := parseSkillHome(homePart)
	name, nameErr := kernel.NewSlug(namePart)
	if !hasSlash || !okHome || nameErr != nil {
		s.writeUINoStoreJSON(w, http.StatusConflict, map[string]string{"error": "Run Check for updates first, or specify a valid skill key."})
		return
	}
	localPin := strings.TrimSpace(payloadString(req.Payload, "local_pin"))
	if localPin == "" {
		localPin = strings.TrimSpace(payloadString(req.Payload, "local"))
	}
	upstreamPin := strings.TrimSpace(payloadString(req.Payload, "upstream_pin"))
	if upstreamPin == "" {
		upstreamPin = strings.TrimSpace(payloadString(req.Payload, "upstream"))
	}
	var choices map[string]string
	if rawChoices, okC := req.Payload["choices"]; okC && len(rawChoices) > 0 {
		ignoreErr(json.Unmarshal(rawChoices, &choices))
	}
	changed, err := s.applySingleSkillUpdate(r.Context(), r.Header, csrfHeader(r.Header), sessKey, singleSkillUpdateReq{
		Home:        home,
		Name:        name,
		LocalPin:    localPin,
		UpstreamPin: upstreamPin,
		Choices:     choices,
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	updatedCount := 0
	if changed {
		updatedCount = 1
		hubapi.NudgeSync(s.state)
	}
	s.uiOK(w, sessKey, fmt.Sprintf("Updated %d skill(s).", updatedCount), "/skills/updates", map[string]any{"updated": updatedCount})
}

func parseUIGitHubPins(payload map[string]json.RawMessage) map[string]string {
	raw, ok := payload["pins"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var obj map[string]string
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj) > 0 {
		return obj
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
		pins := make(map[string]string, len(list))
		for _, item := range list {
			if sha, fld, has := strings.Cut(item, ":"); has {
				pins[fld] = sha
			}
		}
		return pins
	}
	return nil
}

func (s *Server) uiSkillAddGitHub(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	targetStr := strings.TrimSpace(payloadString(req.Payload, "target"))
	if targetStr == "" {
		targetStr = "global"
	}
	pins := parseUIGitHubPins(req.Payload)
	res, err := s.installGitHubSkills(r.Context(), r.Header, csrfHeader(r.Header), githubInstallReq{
		RepoInput:    strings.TrimSpace(payloadString(req.Payload, "repo")),
		GitRef:       strings.TrimSpace(payloadString(req.Payload, "git_ref")),
		Target:       targetStr,
		FilterSkills: payloadStringSlice(req.Payload, "skills"),
		Pins:         pins,
		RequirePins:  payloadHas(req.Payload, "pins"),
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, fmt.Sprintf("Added %d skill(s) from %s/%s.", len(res.Added), res.Owner, res.Repo), "/skills", map[string]any{"added": res.Added})
}

func (s *Server) uiRiskAck(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	if s.state.Writer == nil || s.state.Writer.FlagAcks == nil {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Flag acknowledgements unavailable."})
		return
	}
	rawKey := strings.TrimSpace(payloadString(req.Payload, "key"))
	if rawKey == "" {
		rawKey = strings.TrimSpace(req.Target)
	}
	target, valid := hubapi.ParseAckTarget(rawKey)
	if !valid {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown flag target."})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(payloadString(req.Payload, "mode")))
	if mode == "restore" {
		if _, err := s.state.Writer.FlagAcks.Restore(target.Key()); err != nil {
			s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		back := webauth.SafeNext(payloadString(req.Payload, "back"))
		if back == "" || back == "/" {
			back = target.DefaultHref()
		}
		s.uiOK(w, sessKey, "Flag restored.", back, nil)
		return
	}
	digest, okDigest := hubapi.DigestTarget(s.state.Sources, target)
	if !okDigest {
		s.writeUINoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "Flagged item not found."})
		return
	}
	if err := s.state.Writer.FlagAcks.Dismiss(target.Key(), digest, nowUnix()); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = target.DefaultHref()
	}
	s.uiOK(w, sessKey, "Flag dismissed.", back, nil)
}

func (s *Server) uiImportKeep(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	rawKey := payloadString(req.Payload, "key")
	if rawKey == "" {
		rawKey = req.Target
	}
	if _, _, cErr := hubapi.KeepOutsideItem(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), rawKey); cErr != nil {
		s.writeUIChangeError(w, cErr)
		return
	}
	hubapi.NudgeSync(s.state)
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/skills"
	}
	s.uiOK(w, sessKey, "Left outside Mixtape.", back, nil)
}

func (s *Server) uiInstructionAgents(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scopeStr := strings.TrimSpace(payloadString(req.Payload, "scope"))
	file := strings.TrimSpace(payloadString(req.Payload, "file"))
	if (scopeStr == "" || file == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scopeStr == "" {
			scopeStr = strings.TrimSpace(parts[0])
		}
		if file == "" {
			file = strings.TrimSpace(parts[1])
		}
	}
	if strings.HasPrefix(scopeStr, "agent:") {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{"error": "Agent workspace instructions are read-only."})
		return
	}
	if scopeStr == "" {
		scopeStr = "global"
	}
	agentID := strings.TrimSpace(payloadString(req.Payload, "agent"))
	target, kErr := kernel.ParseHarnessKind(agentID)
	if kErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Unknown agent."})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(payloadString(req.Payload, "mode")))
	wantOn := mode == "on" || mode == "1" || mode == "true"
	if b, okB := payloadBool(req.Payload, "on"); okB && mode == "" {
		wantOn = b
	}
	if _, err := hubapi.SetInstructionAgent(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.InstructionAgentRequest{
		Scope:      scopeStr,
		File:       file,
		Agent:      target,
		AgentLabel: webviews.ShortHarnessName(target),
		WantOn:     wantOn,
	}); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Instruction agents updated.", "/instructions", nil)
}

func (s *Server) uiClaudeAgentsMD(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	if strings.HasPrefix(strings.TrimSpace(payloadString(req.Payload, "scope")), "agent:") {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{"error": "Agent workspace instructions are read-only."})
		return
	}
	raw := strings.TrimSpace(payloadString(req.Payload, "value"))
	if raw == "" {
		raw = strings.TrimSpace(payloadString(req.Payload, "mode"))
	}
	if _, _, err := hubapi.SetClaudeAgentsMD(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), raw); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	hubapi.NudgeSync(s.state)
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/instructions"
	}
	s.uiOK(w, sessKey, "Claude Code AGENTS.md setting saved.", back, nil)
}

func (s *Server) uiInstructionAction(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	scopeStr := strings.TrimSpace(payloadString(req.Payload, "scope"))
	file := strings.TrimSpace(payloadString(req.Payload, "file"))
	action := strings.TrimSpace(payloadString(req.Payload, "action"))
	if (scopeStr == "" || file == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if scopeStr == "" {
			scopeStr = strings.TrimSpace(parts[0])
		}
		if file == "" {
			file = strings.TrimSpace(parts[1])
		}
	}
	if strings.HasPrefix(scopeStr, "agent:") {
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]string{"error": "Agent workspace instructions are read-only."})
		return
	}
	enableClaude, _ := payloadBool(req.Payload, "claude")
	if !enableClaude {
		enableClaude = isTruthyFormValue(payloadString(req.Payload, "claude"))
	}
	res, err := hubapi.RunInstructionAction(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.InstructionActionRequest{
		Scope:                 scopeStr,
		File:                  file,
		Action:                action,
		Text:                  payloadString(req.Payload, "text"),
		EnableClaudeAlongside: enableClaude,
		ShortenPath:           s.shortenHome,
	})
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	if !res.LocalOnly {
		hubapi.NudgeSync(s.state)
	}
	s.uiOK(w, sessKey, res.Message, res.Redirect, nil)
}

func (s *Server) uiMachinesUnpair(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if id == "" {
		id = strings.TrimSpace(req.Target)
	}
	if err := hubapi.UnpairMachineClient(s.state, id); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Machine unpaired.", "/machines", nil)
}

func (s *Server) uiMachinesForget(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	name := strings.TrimSpace(payloadString(req.Payload, "name"))
	if name == "" {
		name = strings.TrimSpace(req.Target)
	}
	if err := hubapi.ForgetMachine(s.state, name); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Machine forgotten.", "/machines", nil)
}

func (s *Server) uiMachinesGatewayRevoke(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if id == "" {
		id = strings.TrimSpace(req.Target)
	}
	if err := hubapi.RevokeMachineGatewayToken(s.state, id); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Gateway token revoked.", "/machines", nil)
}

func (s *Server) uiSendUpdate(w http.ResponseWriter, sessKey string) {
	wr := s.state.Writer
	buildsWaiting := s.buildsWaitingLine() != ""
	passkeysChanged := s.passkeysDifferFromLatestRelease()
	needsPasskeySign := buildsWaiting || passkeysChanged
	if wr.Delegation == nil || wr.Delegation.IsPaused() || !wr.Delegation.IsActive(nowUnix()) {
		needsPasskeySign = true
	}
	if needsPasskeySign {
		msg := "Signing and sending this update requires your passkey. Review and sign it in your browser."
		if buildsWaiting {
			msg = "A new mxtp build is ready and must be signed with your passkey. Review and sign this update in your browser."
		} else if passkeysChanged {
			msg = "Passkeys changed since the last release and must be signed with your passkey. Review and sign this update in your browser."
		}
		s.writeUINoStoreJSON(w, http.StatusForbidden, map[string]any{
			"error":           "passkey_required",
			"summary":         msg,
			"message":         msg,
			"send_review_url": strings.TrimRight(wr.CurrentOrigin(), "/") + "/settings#updates",
		})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Update queued for connected machines.", "/settings", nil)
}

func (s *Server) uiAgentsImportDiscovered(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	selectedKeys := payloadStringSlice(req.Payload, "agents")
	if single := strings.TrimSpace(payloadString(req.Payload, "agent")); single != "" {
		selectedKeys = append(selectedKeys, single)
	}
	if len(selectedKeys) == 0 && strings.TrimSpace(req.Target) != "" {
		selectedKeys = append(selectedKeys, strings.TrimSpace(req.Target))
	}
	res, bErr := s.importDiscoveredAgents(r.Context(), hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), selectedKeys)
	if bErr != nil {
		s.writeUIChangeError(w, bErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, fmt.Sprintf("Imported %d agent(s).", len(res.Connected)), "/agents", map[string]any{"imported": len(res.Connected)})
}

func (s *Server) uiAgentConnect(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	allowTailnet, _ := payloadBool(req.Payload, "allow_tailnet")
	res, bErr := hubapi.ConnectAgentWorkspace(r.Context(), s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), hubapi.ConnectAgentWorkspaceRequest{
		Slug:         payloadString(req.Payload, "slug"),
		Provider:     payloadString(req.Payload, "provider"),
		DisplayName:  payloadString(req.Payload, "display_name"),
		Mode:         payloadString(req.Payload, "mode"),
		Machine:      payloadString(req.Payload, "machine"),
		Endpoint:     payloadString(req.Payload, "endpoint"),
		SecretKey:    payloadString(req.Payload, "secret_key"),
		ExternalID:   payloadString(req.Payload, "external_id"),
		Model:        payloadString(req.Payload, "model"),
		ProviderName: payloadString(req.Payload, "provider_name"),
		AllowTailnet: allowTailnet,
	})
	if bErr != nil {
		s.writeUIChangeError(w, bErr)
		return
	}
	hubapi.NudgeSync(s.state)
	redirect := "/agents"
	if len(res.Connected) > 0 {
		redirect = "/agents/" + res.Connected[0].Slug
	}
	s.uiOK(w, sessKey, "Agent workspace connected.", redirect, nil)
}

func (s *Server) uiAgentSkills(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	rawSkills := payloadStringSlice(req.Payload, "skills")
	_, _, statusCode, skErr := s.state.SetAgentWorkspaceSkills(
		r.Context(),
		hubapi.OwnerActor(r.Header, csrfHeader(r.Header)),
		slug,
		rawSkills,
	)
	if skErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(skErr, &ce) {
			s.writeUIChangeError(w, ce)
			return
		}
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		s.writeUINoStoreJSON(w, statusCode, map[string]string{"error": skErr.Error()})
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Agent skills saved.", "/agents/"+slug.String()+"?tab=skills", nil)
}

func (s *Server) uiAgentConflictResolve(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	relPath := strings.TrimSpace(payloadString(req.Payload, "rel_path"))
	choice, cErr := coreagents.ParseConflictChoice(strings.TrimSpace(payloadString(req.Payload, "choice")))
	if cErr != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose keep-local or keep-remote."})
		return
	}
	nextState, statusCode, rErr := s.state.ResolveAgentConflict(slug, relPath, choice)
	if rErr != nil {
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		s.writeUINoStoreJSON(w, statusCode, map[string]string{"error": rErr.Error()})
		return
	}
	s.uiOK(w, sessKey, "Conflict resolved.", "/agents/"+slug.String(), map[string]any{
		"remaining_conflicts": len(nextState.Conflicts),
	})
}

func (s *Server) uiAgentPushPreview(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	res, statusCode, pErr := s.state.PreviewAgentPush(r.Context(), slug)
	if pErr != nil {
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		s.writeUINoStoreJSON(w, statusCode, map[string]string{"error": pErr.Error()})
		return
	}
	s.uiOK(w, sessKey, "Push preview ready.", "/agents/"+slug.String(), map[string]any{
		"plan_hash":     res.PlanHash,
		"transport":     res.Transport,
		"can_execute":   res.CanExecute,
		"reason":        res.Reason,
		"items":         len(res.Items),
		"secret_blocks": res.SecretBlocks,
	})
}

func (s *Server) uiAgentPushExecute(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid agent slug."})
		return
	}
	planHash := strings.TrimSpace(payloadString(req.Payload, "plan_hash"))
	res, statusCode, eErr := s.state.ExecuteAgentPush(r.Context(), slug, planHash)
	if eErr != nil {
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		s.writeUINoStoreJSON(w, statusCode, map[string]string{"error": eErr.Error()})
		return
	}
	s.uiOK(w, sessKey, "Changes pushed to agent.", "/agents/"+slug.String(), map[string]any{
		"pushed":    res.Pushed,
		"queued":    res.Queued,
		"transport": res.Transport,
	})
}

func (s *Server) uiRoutinesSettings(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	enabled, ok := payloadBool(req.Payload, "t3_backup")
	if !ok {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "t3_backup must be true or false."})
		return
	}
	if _, changeErr := hubapi.SaveRoutineBackupEnabled(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), enabled); changeErr != nil {
		s.writeUIChangeError(w, changeErr)
		return
	}
	hubapi.NudgeSync(s.state)
	back := webauth.SafeNext(payloadString(req.Payload, "back"))
	if back == "" || back == "/" {
		back = "/routines"
	}
	s.uiOK(w, sessKey, "Routine backup setting saved.", back, map[string]any{"t3_backup": enabled})
}

func (s *Server) uiRoutineRemove(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := kernel.NewSlug(slugStr)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid routine slug."})
		return
	}
	if remErr := hubapi.RemoveRoutineBackup(s.state, hubapi.OwnerActor(r.Header, csrfHeader(r.Header)), slug); remErr != nil {
		s.writeUIChangeError(w, remErr)
		return
	}
	hubapi.NudgeSync(s.state)
	s.uiOK(w, sessKey, "Routine backup removed.", "/routines", nil)
}

func (s *Server) uiArtifactDelete(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	if _, err := s.deleteArtifact(slugStr); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Artifact moved to Recently deleted.", "/artifacts", nil)
}

func (s *Server) uiArtifactRestore(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := s.restoreArtifact(slugStr)
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Artifact restored.", "/artifacts/"+slug.String(), nil)
}

func (s *Server) uiArtifactVisibility(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, _, err := s.setArtifactVisibility(slugStr, payloadString(req.Payload, "visibility"))
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Artifact visibility updated.", "/artifacts/"+slug.String()+"?tab=sharing", nil)
}

func (s *Server) uiArtifactPromote(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := s.promoteArtifactVersion(slugStr, payloadString(req.Payload, "version"))
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Artifact version promoted.", "/artifacts/"+slug.String()+"?tab=versions", nil)
}

func (s *Server) uiArtifactComment(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	if slugStr == "" {
		slugStr = strings.TrimSpace(req.Target)
	}
	slug, err := s.addArtifactComment(slugStr, payloadString(req.Payload, "version"), payloadString(req.Payload, "path"), payloadString(req.Payload, "body"))
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Comment added.", "/artifacts/"+slug.String()+"?tab=comments", nil)
}

func (s *Server) uiArtifactCommentResolve(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if (slugStr == "" || id == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if slugStr == "" {
			slugStr = strings.TrimSpace(parts[0])
		}
		if id == "" {
			id = strings.TrimSpace(parts[1])
		}
	}
	resolved, _ := payloadBool(req.Payload, "resolved")
	slug, err := s.resolveArtifactComment(slugStr, id, resolved)
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Comment updated.", "/artifacts/"+slug.String()+"?tab=comments", nil)
}

func (s *Server) uiArtifactShareRevoke(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	slugStr := strings.TrimSpace(payloadString(req.Payload, "slug"))
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if (slugStr == "" || id == "") && strings.Contains(req.Target, "/") {
		parts := strings.SplitN(req.Target, "/", 2)
		if slugStr == "" {
			slugStr = strings.TrimSpace(parts[0])
		}
		if id == "" {
			id = strings.TrimSpace(parts[1])
		}
	}
	slug, err := s.revokeArtifactShare(slugStr, id)
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Share link revoked.", "/artifacts/"+slug.String()+"?tab=sharing", nil)
}

func (s *Server) uiPasskeyRemove(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	keyID := strings.TrimSpace(payloadString(req.Payload, "id"))
	if keyID == "" {
		keyID = strings.TrimSpace(req.Target)
	}
	if err := hubapi.RemovePasskey(s.state, keyID); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Passkey removed.", "/settings", nil)
}

func (s *Server) uiSignOutEverywhere(w http.ResponseWriter, sessKey string) {
	if err := hubapi.SignOutEverywhere(s.state); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	w.Header().Set("Set-Cookie", s.state.Writer.Auth.ClearCookieHeader())
	s.uiOK(w, sessKey, "Signed out everywhere.", "/signin", nil)
}

func (s *Server) uiCLITokenCreate(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	rec, rawTok, err := hubapi.CreateCLIToken(s.state, payloadString(req.Payload, "name"))
	if err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	// One-shot token returned strictly over no-store, no-compress JSON.
	s.uiOK(w, sessKey, "CLI token created (shown once).", "/settings", map[string]any{
		"id":      rec.ID,
		"name":    rec.Name,
		"command": "mxtp login " + s.state.Writer.CurrentOrigin(),
		"token":   rawTok.Expose(),
	})
}

func (s *Server) uiCLITokenRevoke(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if id == "" {
		id = strings.TrimSpace(req.Target)
	}
	if err := hubapi.RevokeCLIToken(s.state, id); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "CLI token revoked.", "/settings", nil)
}

func (s *Server) uiConnectedAppRevoke(w http.ResponseWriter, sessKey string, req uiActionRequest) {
	id := strings.TrimSpace(payloadString(req.Payload, "id"))
	if id == "" {
		id = strings.TrimSpace(req.Target)
	}
	if _, err := hubapi.RevokeConnectedApp(s.state, id); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Connected app revoked.", "/settings", nil)
}

func (s *Server) uiArtifactsPublicSave(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	if _, err := s.saveArtifactsPublicListener(r.Context(), artifactPublicSaveReq{
		Action:    payloadString(req.Payload, "action"),
		Listener:  payloadString(req.Payload, "listener"),
		Bind:      payloadString(req.Payload, "bind"),
		PublicURL: payloadString(req.Payload, "public_url"),
	}); err != nil {
		s.writeUIChangeError(w, err)
		return
	}
	s.uiOK(w, sessKey, "Artifacts public listener updated.", "/settings", nil)
}

func (s *Server) uiTunnelApply(w http.ResponseWriter, r *http.Request, sessKey string, req uiActionRequest) {
	if s.state == nil || s.state.Tunnel == nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Outbound tunnel management is unavailable in this mode.",
		})
		return
	}
	var tokenBytes []byte
	if rawTok, ok := req.Payload["token"]; ok && len(rawTok) > 0 {
		dec, err := decodeJSONStringBytes(rawTok)
		if err != nil {
			s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
				"error": err.Error(),
			})
			return
		}
		tokenBytes = dec
	}
	defer func() { clear(tokenBytes) }()

	applyReq := hubapi.TunnelApplyRequest{
		Provider:  strings.TrimSpace(payloadString(req.Payload, "provider")),
		PublicURL: strings.TrimSpace(payloadString(req.Payload, "public_url")),
		RelayURL:  strings.TrimSpace(payloadString(req.Payload, "relay_url")),
		Subdomain: strings.TrimSpace(payloadString(req.Payload, "subdomain")),
	}
	clearOldCookie := s.state.Writer.Auth.ClearCookieHeader()
	res, err := s.state.Tunnel.Apply(r.Context(), applyReq, tokenBytes)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": err.Error(),
		})
		return
	}
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}
	if res.Migrated {
		w.Header().Set("Set-Cookie", clearOldCookie)
	}
	data := map[string]any{
		"migrated":        res.Migrated,
		"previous_origin": res.PreviousOrigin,
		"new_origin":      res.NewOrigin,
		"status":          res.Status,
	}
	if res.SetupLink != "" {
		data["setup_link"] = res.SetupLink
	}
	s.uiOK(w, sessKey, "Remote access tunnel updated.", "/settings#tunnel", data)
}

func (s *Server) uiTunnelDisconnect(w http.ResponseWriter, r *http.Request, sessKey string) {
	if s.state == nil || s.state.Tunnel == nil {
		s.writeUINoStoreJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Outbound tunnel management is unavailable in this mode.",
		})
		return
	}
	if err := s.state.Tunnel.Disconnect(r.Context()); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{
			"error": err.Error(),
		})
		return
	}
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}
	s.uiOK(w, sessKey, "Remote access tunnel disconnected.", "/settings#tunnel", map[string]any{
		"status": s.state.TunnelStatus(),
	})
}

func (s *Server) uiRecoveryGenerate(w http.ResponseWriter, sessKey string) {
	codes, err := signer.GenerateRecoveryCodes(s.state.Writer.StateDir)
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Couldn't generate recovery codes.",
		})
		return
	}
	defer signer.WipeRecoveryCodes(codes)

	s.state.Invalidate()
	if s.state.UIEvents != nil {
		s.state.UIEvents.Bump()
	}
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}

	authJSON, err := json.Marshal(ui.BuildAuthState(s.state, sessKey, nowUnixSigned()))
	if err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Couldn't encode auth state.",
		})
		return
	}

	// Serialize one-time recovery codes directly from [][]byte into a single
	// pre-sized mutable bytes.Buffer (zero immutable Go string copies) and wipe
	// the entire backing array immediately after writing.
	var buf bytes.Buffer
	buf.Grow(len(authJSON) + 512 + len(codes)*40)
	defer func() {
		b := buf.Bytes()
		clear(b[:cap(b)])
		buf.Reset()
	}()

	buf.WriteString(`{"ok":true,"message":"Recovery codes generated (shown once).","redirect":"/settings#recovery-codes","auth":`)
	buf.Write(authJSON)
	buf.WriteString(`,"data":{"codes":[`)
	const hexDigits = "0123456789abcdef"
	for i, c := range codes {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		for _, ch := range c {
			if ch == '"' || ch == '\\' || ch < 0x20 {
				buf.WriteString(`\u00`)
				buf.WriteByte(hexDigits[ch>>4])
				buf.WriteByte(hexDigits[ch&0x0f])
			} else {
				buf.WriteByte(ch)
			}
		}
		buf.WriteByte('"')
	}
	fmt.Fprintf(&buf, `],"remaining":%d,"total":%d}}`, len(codes), len(codes))
	buf.WriteByte('\n')

	markCustomCacheControl(w, "no-store")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, buf.Bytes()))
}

func (s *Server) uiRecoveryRevoke(w http.ResponseWriter, sessKey string) {
	if err := signer.RevokeAllRecoveryCodes(s.state.Writer.StateDir); err != nil {
		s.writeUINoStoreJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Couldn't revoke recovery codes.",
		})
		return
	}
	if s.state.UIEvents != nil {
		s.state.UIEvents.Bump()
	}
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}
	s.uiOK(w, sessKey, "Recovery codes revoked.", "/settings#recovery-codes", nil)
}

func nowUnixSigned() int64 {
	return time.Now().Unix()
}
