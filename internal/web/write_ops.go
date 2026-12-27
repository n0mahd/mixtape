package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// ---------------------------------------------------------------- Shared Passkey Gate Policy

type passkeyGateMode uint8

const (
	// passkeyGateGrantOnly requires consuming a single-use grant bound to
	// (sessKey, action). Web HTML forms obtain this grant via /auth/confirm/start
	// (which auto-mints for !freshTap actions while IsVerified is active, and
	// requires a real WebAuthn tap otherwise).
	passkeyGateGrantOnly passkeyGateMode = iota
	// passkeyGateWindowOrGrant accepts either an active verification window
	// (IsVerified) or a valid single-use grant for non-fresh-tap actions, while
	// ALWAYS enforcing Auth.UseGrant for fresh-tap actions (Auth.RequiresFreshTap).
	passkeyGateWindowOrGrant
)

type passkeyGateResult struct {
	Allowed  bool
	FreshTap bool
	Action   string
}

// evaluatePasskeyGate is the single passkey-gate policy shared across Web HTML
// handlers and POST /api/ui/action. Fresh-tap actions (webauth.ActionRequiresFreshTap:
// app_signin:*, hub_update) NEVER bypass Auth.UseGrant, even while IsVerified.
func (s *Server) evaluatePasskeyGate(sessKey, grant, action string, mode passkeyGateMode) passkeyGateResult {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		return passkeyGateResult{Allowed: false, FreshTap: true, Action: action}
	}
	auth := s.state.Writer.Auth
	freshTap := auth.RequiresFreshTap(action)
	if freshTap {
		return passkeyGateResult{
			Allowed:  auth.UseGrant(grant, sessKey, action),
			FreshTap: true,
			Action:   action,
		}
	}
	if grant != "" && auth.UseGrant(grant, sessKey, action) {
		return passkeyGateResult{Allowed: true, FreshTap: false, Action: action}
	}
	if mode == passkeyGateWindowOrGrant && auth.IsVerified(sessKey) {
		return passkeyGateResult{Allowed: true, FreshTap: false, Action: action}
	}
	return passkeyGateResult{Allowed: false, FreshTap: false, Action: action}
}

func (s *Server) writeOpsError(w http.ResponseWriter, r *http.Request, err error) {
	var we *hubapi.WriteError
	if errors.As(err, &we) {
		s.writeForbiddenOrJSON(w, r, we.HTTPStatus(), we.Error())
		return
	}
	var ce *hubapi.ChangeError
	if errors.As(err, &ce) {
		hubapi.WriteChangeError(w, r, ce)
		return
	}
	s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
}

// ---------------------------------------------------------------- Hub Self-Update (Atomic ConfirmApply)

// confirmApplyHubUpdate enforces atomic HubUpdater.ConfirmApply across both Web
// (/updates/apply) and /api/ui/action (apply_updates), scheduling the staged
// restart when needed and invalidating Hub views.
func (s *Server) confirmApplyHubUpdate(ctx context.Context, sessKey, grant string) (webauth.ApplyUpdateOutcome, error) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		return webauth.ApplyUpdateOutcome{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	if s.state.HubUpdater == nil {
		// Still enforce fresh-tap grant before revealing updater unavailability.
		if !s.evaluatePasskeyGate(sessKey, grant, webauth.ConfirmHubUpdate, passkeyGateGrantOnly).Allowed {
			return webauth.ApplyUpdateOutcome{}, webauth.ErrUpdateNeedsConfirm
		}
		return webauth.ApplyUpdateOutcome{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Hub updater is unavailable."}
	}
	out, err := s.state.HubUpdater.ConfirmApply(ctx, s.state.Writer.Auth, sessKey, grant)
	if err != nil {
		return webauth.ApplyUpdateOutcome{}, err
	}
	if out.Restarting && out.ExecPath != "" {
		s.setStagedRestartExec(out.ExecPath)
		s.state.HubUpdater.ScheduleRestart(out.ExecPath)
	}
	s.state.Invalidate()
	return out, nil
}

// ---------------------------------------------------------------- Passkey Window

func (s *Server) savePasskeyWindow(sessKey, rawSecs, grant string) error {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		return &hubapi.WriteError{Status: http.StatusNotFound, Message: "This hub is read-only."}
	}
	secs, err := strconv.ParseUint(strings.TrimSpace(rawSecs), 10, 64)
	if err != nil || !webauth.IsAllowedVerifyTTL(secs) {
		return &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Invalid verification window."}
	}
	if err := s.state.Writer.Auth.UpdateVerifyTTL(secs, sessKey, grant, webauth.ConfirmPasskeyWindow); err != nil {
		return err
	}
	s.state.Invalidate()
	return nil
}

// ---------------------------------------------------------------- Discovered Agents Batch Import

func (s *Server) importDiscoveredAgents(ctx context.Context, actor hubapi.Actor, selectedKeys []string) (hubapi.AgentBatchConnectResult, error) {
	if len(selectedKeys) == 0 {
		return hubapi.AgentBatchConnectResult{}, &hubapi.WriteError{
			Status:  http.StatusBadRequest,
			Message: "Select at least one discovered agent to import.",
		}
	}
	discovered := s.state.DiscoveredAgents()
	byKey := make(map[string]coreagents.DiscoveredAgent, len(discovered)*2)
	for _, d := range discovered {
		byKey[webviews.DiscoveredAgentKey(d)] = d
		altKey := strings.ToLower(strings.TrimSpace(d.Machine)) + "|" + d.Provider.ID() + "|" + strings.TrimSpace(d.ExternalID) + "|" + strings.TrimSpace(d.DisplayName)
		byKey[altKey] = d
	}
	seen := make(map[string]struct{}, len(selectedKeys))
	batchItems := make([]hubapi.AgentConnectRequest, 0, len(selectedKeys))
	for _, rawKey := range selectedKeys {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			continue
		}
		d, found := byKey[key]
		if !found {
			continue
		}
		canon := webviews.DiscoveredAgentKey(d)
		if _, dup := seen[canon]; dup {
			continue
		}
		seen[canon] = struct{}{}
		batchItems = append(batchItems, hubapi.AgentConnectRequest{
			Provider:    d.Provider.ID(),
			DisplayName: d.DisplayName,
			Mode:        coreagents.SyncModeBackup.ID(),
			Machine:     d.Machine,
			Endpoint:    d.Endpoint,
			ExternalID:  d.ExternalID,
		})
	}
	if len(batchItems) == 0 {
		return hubapi.AgentBatchConnectResult{}, &hubapi.WriteError{
			Status:  http.StatusBadRequest,
			Message: "None of the selected discovered agents are still waiting to import.",
		}
	}
	res, statusCode, bErr := s.state.BatchConnectAgents(ctx, actor, hubapi.AgentBatchConnectRequest{
		Agents:  batchItems,
		SyncNow: false,
	})
	if bErr != nil {
		var ce *hubapi.ChangeError
		if errors.As(bErr, &ce) {
			return hubapi.AgentBatchConnectResult{}, ce
		}
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		return hubapi.AgentBatchConnectResult{}, &hubapi.WriteError{Status: statusCode, Message: bErr.Error(), Wrapped: bErr}
	}
	return res, nil
}

// ---------------------------------------------------------------- Artifacts Public Listener & Core Ops

type artifactPublicSaveReq struct {
	Action    string
	Listener  string
	Bind      string
	PublicURL string
}

type artifactPublicSaveResult struct {
	UpdateKind string // "disabled", "enabled", or "saved"
}

// saveArtifactsPublicListener validates file locks, loopback bind address, and
// share-link origin, applies the live listener change with atomic rollback on
// disk write failure, persists public.json (0600), and invalidates Hub views.
func (s *Server) saveArtifactsPublicListener(ctx context.Context, req artifactPublicSaveReq) (artifactPublicSaveResult, error) {
	if s.state == nil || s.state.Artifacts == nil {
		return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifacts unavailable."}
	}
	bindLocked, pubLocked := s.artifacts.FileLocks()
	if bindLocked && pubLocked {
		return artifactPublicSaveResult{}, &hubapi.WriteError{
			Status:  http.StatusBadRequest,
			Message: "Public listener settings are set in hub.toml. Edit hub.toml and restart the hub to change them.",
		}
	}
	prevCfg := s.artifacts.Config()
	wasListening := prevCfg.Listener()
	var prevAddr *netip.AddrPort
	if prevCfg.Bind != "" {
		if ap, pErr := netip.ParseAddrPort(prevCfg.Bind); pErr == nil {
			prevAddr = &ap
		}
	}

	action := strings.TrimSpace(req.Action)
	if action == "" && strings.TrimSpace(req.Listener) == "off" && strings.TrimSpace(req.Bind) == "" {
		action = "disable"
	}

	nextCfg := prevCfg
	var nextAddr *netip.AddrPort
	var updateKind string

	switch action {
	case "disable", "off":
		if bindLocked {
			return artifactPublicSaveResult{}, &hubapi.WriteError{
				Status:  http.StatusBadRequest,
				Message: "The public listener address is set in hub.toml and cannot be turned off from the web UI.",
			}
		}
		nextCfg.Bind = ""
		nextAddr = nil
		updateKind = "disabled"
	case "", "enable", "save":
		if bindLocked {
			if rawBind := strings.TrimSpace(req.Bind); rawBind != "" && rawBind != prevCfg.Bind {
				return artifactPublicSaveResult{}, &hubapi.WriteError{
					Status:  http.StatusBadRequest,
					Message: "The public listener address is set in hub.toml and cannot be changed from the web UI.",
				}
			}
			nextAddr = prevAddr
		} else {
			ap, vMsg := validateUIArtifactBind(req.Bind)
			if vMsg != "" {
				return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: vMsg}
			}
			nextCfg.Bind = ap.String()
			nextAddr = &ap
		}
		if pubLocked {
			rawPub := strings.TrimRight(strings.TrimSpace(req.PublicURL), "/")
			curPub := strings.TrimRight(strings.TrimSpace(prevCfg.PublicURL), "/")
			if rawPub != "" && rawPub != curPub {
				return artifactPublicSaveResult{}, &hubapi.WriteError{
					Status:  http.StatusBadRequest,
					Message: "The share-link address is set in hub.toml and cannot be changed from the web UI.",
				}
			}
		} else {
			var hubHost string
			if s.state.Writer != nil {
				if u, uErr := url.Parse(strings.TrimSpace(s.state.Writer.CurrentOrigin())); uErr == nil {
					hubHost = strings.ToLower(u.Hostname())
				}
			}
			existingDomains, dErr := s.state.Artifacts.Domains()
			if dErr != nil {
				return artifactPublicSaveResult{}, &hubapi.WriteError{
					Status:  http.StatusInternalServerError,
					Message: "Could not load custom domains.",
					Wrapped: dErr,
				}
			}
			pub, vMsg := validateUIArtifactPublicURL(req.PublicURL, hubHost, existingDomains)
			if vMsg != "" {
				return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: vMsg}
			}
			nextCfg.PublicURL = pub
		}
		if wasListening {
			updateKind = "saved"
		} else {
			updateKind = "enabled"
		}
	default:
		return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Unknown public listener action."}
	}

	ctrl := s.artifacts.ListenerControl()
	if !bindLocked && ctrl != nil {
		if err := ctrl.Apply(ctx, nextAddr); err != nil {
			return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
		}
	}
	if s.state.Writer != nil {
		saved := persistedArtifactPublic{}
		if !bindLocked {
			saved.Bind = nextCfg.Bind
		}
		if !pubLocked {
			saved.PublicURL = nextCfg.PublicURL
		}
		raw, mErr := json.Marshal(saved)
		if mErr != nil {
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(ctx, prevAddr))
			}
			return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusInternalServerError, Message: "Could not encode public listener settings.", Wrapped: mErr}
		}
		p := filepath.Join(s.state.Writer.StateDir, "artifacts", "public.json")
		if mkErr := os.MkdirAll(filepath.Dir(p), 0o700); mkErr != nil { // #nosec G301,G703 -- hub state artifacts dir
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(ctx, prevAddr))
			}
			return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusInternalServerError, Message: "Could not save public listener settings.", Wrapped: mkErr}
		}
		if wErr := safefs.WriteAtomicPath(p, raw, 0o600); wErr != nil {
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(ctx, prevAddr))
			}
			return artifactPublicSaveResult{}, &hubapi.WriteError{Status: http.StatusInternalServerError, Message: "Could not save public listener settings.", Wrapped: wErr}
		}
	}
	s.artifacts.SetConfig(nextCfg)
	s.state.Invalidate()
	return artifactPublicSaveResult{UpdateKind: updateKind}, nil
}

func (s *Server) setArtifactVisibility(rawSlug, rawVis string) (artifacts.SiteSlug, artifacts.Visibility, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	if st == nil || err != nil {
		return "", "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifact not found."}
	}
	vis := artifacts.Visibility(strings.TrimSpace(rawVis))
	if vis != artifacts.VisibilityPrivate && vis != artifacts.VisibilityPublic {
		return "", "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Visibility must be private or public."}
	}
	if _, err := st.SetVisibility(artifacts.OwnerPublisher(), slug, vis); err != nil {
		return "", "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, vis, nil
}

func (s *Server) promoteArtifactVersion(rawSlug, rawVersion string) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	if st == nil || err != nil {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifact not found."}
	}
	vNum, pErr := strconv.ParseUint(strings.TrimSpace(rawVersion), 10, 32)
	vNo, okV := artifacts.NewVersionNo(uint32(vNum))
	if pErr != nil || !okV {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Invalid version number."}
	}
	if _, err := st.Promote(artifacts.OwnerPublisher(), slug, vNo); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}

func (s *Server) addArtifactComment(rawSlug, rawVersion, rawPath, rawBody string) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	if st == nil || err != nil {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifact not found."}
	}
	body := strings.TrimSpace(rawBody)
	if body == "" {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Comment text is required."}
	}
	var vNo artifacts.VersionNo = 1
	if vNum, pErr := strconv.ParseUint(strings.TrimSpace(rawVersion), 10, 32); pErr == nil {
		if parsed, okV := artifacts.NewVersionNo(uint32(vNum)); okV {
			vNo = parsed
		}
	}
	var fpPtr *string
	if trimmedPath := strings.TrimSpace(rawPath); trimmedPath != "" {
		fp, fpErr := artifacts.NewFilePath(trimmedPath)
		if fpErr != nil {
			return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Invalid file path.", Wrapped: fpErr}
		}
		fpStr := string(fp)
		fpPtr = &fpStr
	}
	if _, err := st.AddComment(artifacts.OwnerPublisher(), slug, artifacts.NewComment{
		Version: vNo,
		Path:    fpPtr,
		Body:    body,
	}); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}

func (s *Server) resolveArtifactComment(rawSlug, id string, resolved bool) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	id = strings.TrimSpace(id)
	if st == nil || err != nil || id == "" {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Comment not found."}
	}
	if err := st.ResolveComment(artifacts.OwnerPublisher(), slug, id, resolved); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}

func (s *Server) revokeArtifactShare(rawSlug, id string) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	id = strings.TrimSpace(id)
	if st == nil || err != nil || id == "" {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Share link not found."}
	}
	if err := st.RevokeShare(artifacts.OwnerPublisher(), slug, id); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}

func (s *Server) deleteArtifact(rawSlug string) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	if st == nil || err != nil {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifact not found."}
	}
	if err := st.Delete(artifacts.OwnerPublisher(), slug); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}

func (s *Server) restoreArtifact(rawSlug string) (artifacts.SiteSlug, error) {
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(strings.TrimSpace(rawSlug))
	if st == nil || err != nil {
		return "", &hubapi.WriteError{Status: http.StatusNotFound, Message: "Artifact not found."}
	}
	if err := st.Restore(artifacts.OwnerPublisher(), slug); err != nil {
		return "", &hubapi.WriteError{Status: http.StatusBadRequest, Message: err.Error(), Wrapped: err}
	}
	s.state.Invalidate()
	return slug, nil
}
