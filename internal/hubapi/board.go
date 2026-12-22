package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// BoardPreviewCSPHTML enforces opaque-origin sandboxing for Work Board HTML
	// previews (matching crates/mixtape-web/src/board/pages.rs).
	BoardPreviewCSPHTML = "sandbox allow-scripts allow-forms; default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; font-src data:; frame-ancestors 'self'"
	// BoardPreviewCSPImage enforces opaque-origin sandboxing for Work Board
	// image previews.
	BoardPreviewCSPImage = "sandbox; default-src 'none'; img-src 'self' data:; frame-ancestors 'self'"
)

const (
	// BoardActionTTLSecs is the default 5-minute TTL for queued remote actions.
	BoardActionTTLSecs uint64 = 300

	maxBoardActionBodyBytes  int64 = 32 * 1024
	maxBoardPreviewBodyBytes int64 = 4 << 20
)

// CanonicalMachineID returns a collision-free machine slug for client. When
// multiple clients share the same sanitized machine slug, appends a short
// client ID suffix so no machine can collide with or spoof another.
func CanonicalMachineID(allClients []Client, client Client) string {
	base := board.SanitizeMachineSlug(client.Machine)
	collisions := 0
	for _, cl := range allClients {
		if board.SanitizeMachineSlug(cl.Machine) == base {
			collisions++
		}
	}
	if collisions <= 1 {
		return base
	}
	suffix := client.ID
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	return board.SanitizeMachineSlug(base + "-" + suffix)
}

// ForgetUnpairedBoard removes board reports belonging to unpaired machines.
func ForgetUnpairedBoard(s *State) {
	if s == nil || s.Writer == nil || s.Board == nil {
		return
	}
	clients := s.Writer.Clients.List()
	active := make(map[string]struct{}, len(clients))
	for _, cl := range clients {
		active[CanonicalMachineID(clients, cl)] = struct{}{}
	}
	for _, rep := range s.Board.ListReports() {
		if _, ok := active[rep.MachineID]; !ok {
			s.Board.RemoveMachine(rep.MachineID)
		}
	}
}

func buildBoardAdminSnapshot(s *State) board.AdminSnapshot {
	reports := s.Board.ListReports()
	recent := s.Board.ListRecentResults(20)
	summaries := make([]board.MachineSummary, 0, len(reports))
	for _, rep := range reports {
		summaries = append(summaries, board.MachineSummary{
			MachineID:            rep.MachineID,
			MachineName:          rep.MachineName,
			CollectedAt:          rep.CollectedAt,
			ReceivedAt:           rep.CollectedAt,
			RemoteActionsEnabled: rep.RemoteActionsEnabled,
			Projects:             len(rep.Projects),
			Threads:              len(rep.Threads),
			WaitingOnYou:         len(rep.WaitingOnYou),
			Workstreams:          len(rep.Workstreams),
		})
	}
	if reports == nil {
		reports = []board.MachineReport{}
	}
	if recent == nil {
		recent = []board.ActionResult{}
	}
	return board.AdminSnapshot{
		Machines:      summaries,
		Reports:       reports,
		RecentResults: recent,
	}
}

func newBoardActionID() (string, error) {
	hexPart, err := randomHex(16)
	if err != nil {
		return "", err
	}
	return "act-" + hexPart, nil
}

// EnqueueBoardAction validates targetMachine and enqueues action onto s.Board.
func EnqueueBoardAction(s *State, targetMachineRaw string, action board.Action) (board.ActionEnqueueResponse, int, error) {
	if s == nil || s.Board == nil {
		return board.ActionEnqueueResponse{}, http.StatusForbidden, errors.New("this hub is read-only")
	}
	if action.HasSecret() {
		return board.ActionEnqueueResponse{}, http.StatusBadRequest, board.ErrActionContainsSecret
	}
	rawTrimmed := strings.TrimSpace(targetMachineRaw)
	if !board.IsValidMachineID(rawTrimmed) {
		return board.ActionEnqueueResponse{}, http.StatusBadRequest, errors.New("invalid target machine id")
	}
	targetID := rawTrimmed
	rep, ok := s.Board.GetReport(targetID)
	if !ok || rep == nil {
		slug := board.SanitizeMachineSlug(rawTrimmed)
		if slug != targetID {
			if slugRep, slugOK := s.Board.GetReport(slug); slugOK && slugRep != nil {
				targetID = slug
				rep = slugRep
				ok = true
			}
		}
	}
	if !ok || rep == nil {
		return board.ActionEnqueueResponse{}, http.StatusBadRequest, fmt.Errorf("machine %s has not reported to the Live Work Board", targetID)
	}
	if !rep.RemoteActionsEnabled {
		return board.ActionEnqueueResponse{}, http.StatusBadRequest, fmt.Errorf("remote replies are disabled on %s; run mxtp board remote-actions enable on that machine first", rep.MachineName)
	}
	id, err := newBoardActionID()
	if err != nil {
		return board.ActionEnqueueResponse{}, http.StatusInternalServerError, err
	}
	now := nowUnix()
	expiresAt := now + BoardActionTTLSecs
	req := board.ActionRequest{
		ID:              id,
		TargetMachineID: targetID,
		Action:          action,
		CreatedAt:       now,
		ExpiresAt:       expiresAt,
	}
	if err := s.Board.EnqueueAction(req); err != nil {
		return board.ActionEnqueueResponse{}, http.StatusBadRequest, err
	}
	return board.ActionEnqueueResponse{
		OK:              true,
		ID:              id,
		TargetMachineID: targetID,
		ExpiresAt:       expiresAt,
	}, http.StatusOK, nil
}

// ---------------------------------------------------------------- Paired Machine Board APIs

// HandleAPIBoardReport handles `POST /api/board/report` from paired machines.
func (s *State) HandleAPIBoardReport(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	var report board.MachineReport
	if err := decodeBoundedJSON(r, int64(board.MaxReportBytes), &report); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Board report is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Invalid board report JSON.\n")
		return
	}
	allClients := s.Writer.Clients.List()
	canonicalID := CanonicalMachineID(allClients, client)
	remoteEnabled := report.RemoteActionsEnabled

	// Strictly bind report identity to the authenticated client.
	report.MachineID = canonicalID
	report.MachineName = client.Machine
	for i := range report.WaitingOnYou {
		report.WaitingOnYou[i].MachineID = canonicalID
		report.WaitingOnYou[i].MachineName = client.Machine
	}
	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)

	changed, err := s.Board.UpsertReport(report)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	if changed {
		s.UIEvents.BumpTopic(webauth.UITopicBoard)
	}

	var missing []string
	var missingContexts []string
	for _, need := range report.WaitingOnYou {
		for _, prev := range need.Previews {
			if fn, ok := prev.Filename(); ok && !s.Board.HasPreview(canonicalID, fn) {
				missing = appendUniqueString(missing, fn)
			}
		}
		if need.ContextRef != nil && board.IsValidSHA256Hex(need.ContextRef.SHA256) {
			sha := strings.ToLower(need.ContextRef.SHA256)
			if !s.Board.HasContext(canonicalID, sha) {
				missingContexts = appendUniqueString(missingContexts, sha)
			}
		}
	}
	for _, th := range report.Threads {
		for _, prev := range th.Previews {
			if fn, ok := prev.Filename(); ok && !s.Board.HasPreview(canonicalID, fn) {
				missing = appendUniqueString(missing, fn)
			}
		}
		if th.ContextRef != nil && board.IsValidSHA256Hex(th.ContextRef.SHA256) {
			sha := strings.ToLower(th.ContextRef.SHA256)
			if !s.Board.HasContext(canonicalID, sha) {
				missingContexts = appendUniqueString(missingContexts, sha)
			}
		}
	}
	if missing == nil {
		missing = []string{}
	}

	// Only return claimed actions when machine explicitly opts in via remote_actions_enabled.
	var actions []board.ActionRequest
	if remoteEnabled {
		actions = s.Board.ClaimActions(canonicalID, nowUnix())
	}
	if actions == nil {
		actions = []board.ActionRequest{}
	}

	writeJSON(w, http.StatusOK, board.ReportResponse{
		Changed:         changed,
		MissingPreviews: missing,
		MissingContexts: missingContexts,
		Actions:         actions,
	})
}

// HandleAPIBoardSnapshot serves `GET /api/board/snapshot` for paired machines or CLI tokens.
func (s *State) HandleAPIBoardSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	_, isClient := s.Writer.Clients.Authenticate(r.Header)
	_, isCLI := s.Writer.Tokens.Check(r.Header)
	if !isClient && !isCLI {
		writeJSONError(w, http.StatusUnauthorized, "Send a valid machine or CLI Bearer token.")
		return
	}
	writeJSON(w, http.StatusOK, buildBoardAdminSnapshot(s))
}

// HandleAPIBoardActions serves `GET /api/board/actions` (claims pending actions
// for an authenticated paired machine that has remote_actions_enabled = true).
func (s *State) HandleAPIBoardActions(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	canonicalID := CanonicalMachineID(s.Writer.Clients.List(), client)
	rep, exists := s.Board.GetReport(canonicalID)
	var actions []board.ActionRequest
	if exists && rep != nil && rep.RemoteActionsEnabled {
		actions = s.Board.ClaimActions(canonicalID, nowUnix())
	}
	if actions == nil {
		actions = []board.ActionRequest{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": actions})
}

// HandleAPIBoardActionResult handles `POST /api/board/actions/{id}/result`.
// Always stamps FinishedAt from the Hub's server clock (REV-135b).
func (s *State) HandleAPIBoardActionResult(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	actionID := r.PathValue("id")
	if !board.IsValidT3ID(actionID) {
		writePlain(w, http.StatusBadRequest, "Invalid action id.\n")
		return
	}
	var result board.ActionResult
	if err := decodeBoundedJSON(r, maxBoardActionBodyBytes, &result); err != nil {
		writePlain(w, http.StatusBadRequest, "Invalid action result JSON.\n")
		return
	}
	result.ID = actionID
	result.FinishedAt = nowUnix()

	canonicalID := CanonicalMachineID(s.Writer.Clients.List(), client)
	if err := s.Board.RecordActionResult(canonicalID, result); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not claimed") {
			writePlain(w, http.StatusConflict, "Action is not claimed or expired.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// HandleAPIBoardPutPreview handles `PUT /api/board/previews/{file}` from paired machines.
func (s *State) HandleAPIBoardPutPreview(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	file := r.PathValue("file")
	data, err := readBoundedBody(r, maxBoardPreviewBodyBytes)
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Preview attachment is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Couldn't read preview bytes.\n")
		return
	}
	canonicalID := CanonicalMachineID(s.Writer.Clients.List(), client)
	expectedSHA := ""
	if rep, exists := s.Board.GetReport(canonicalID); exists && rep != nil {
		for _, need := range rep.WaitingOnYou {
			for _, prev := range need.Previews {
				if fn, fok := prev.Filename(); fok && fn == file && prev.SHA256 != nil {
					expectedSHA = *prev.SHA256
				}
			}
		}
		if expectedSHA == "" {
			for _, th := range rep.Threads {
				for _, prev := range th.Previews {
					if fn, fok := prev.Filename(); fok && fn == file && prev.SHA256 != nil {
						expectedSHA = *prev.SHA256
					}
				}
			}
		}
	}
	if err := s.Board.StorePreview(canonicalID, file, data, expectedSHA); err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stored": true})
}

func reportReferencesContext(rep *board.MachineReport, sha256Hex string) bool {
	if rep == nil {
		return false
	}
	for _, need := range rep.WaitingOnYou {
		if need.ContextRef != nil && strings.EqualFold(need.ContextRef.SHA256, sha256Hex) {
			return true
		}
	}
	for _, th := range rep.Threads {
		if th.ContextRef != nil && strings.EqualFold(th.ContextRef.SHA256, sha256Hex) {
			return true
		}
	}
	return false
}

// HandleAPIBoardPutContext handles `PUT /api/board/contexts/{sha256}` from paired machines.
func (s *State) HandleAPIBoardPutContext(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	sha256Hex := strings.ToLower(strings.TrimSpace(r.PathValue("sha256")))
	if !board.IsValidSHA256Hex(sha256Hex) {
		writePlain(w, http.StatusBadRequest, "Invalid context sha256.\n")
		return
	}
	canonicalID := CanonicalMachineID(s.Writer.Clients.List(), client)
	rep, exists := s.Board.GetReport(canonicalID)
	if !exists || !reportReferencesContext(rep, sha256Hex) {
		writePlain(w, http.StatusBadRequest, "Context digest is not referenced by this machine's report.\n")
		return
	}
	data, err := readBoundedBody(r, int64(board.MaxThreadContextBytes))
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Thread context is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Couldn't read context bytes.\n")
		return
	}
	if err := s.Board.StoreContext(canonicalID, sha256Hex, data); err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	s.UIEvents.BumpTopic(webauth.UITopicBoard)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stored": true})
}

// HandleBoardPreview serves `GET /board/preview/{machine_id}/{file}` and
// `GET /api/board/preview/{machine_id}/{file}` with strict sandboxing headers.
func (s *State) HandleBoardPreview(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Board == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if s.PasskeyOnly {
		_, hasSession := s.Writer.Auth.Session(r.Header)
		if !hasSession {
			if strings.HasPrefix(r.URL.Path, "/api/board/preview/") {
				_, hasCLI := s.Writer.Tokens.Check(r.Header)
				_, hasClient := s.Writer.Clients.Authenticate(r.Header)
				if !hasCLI && !hasClient {
					writePlain(w, http.StatusUnauthorized, "Authentication required.\n")
					return
				}
			} else {
				writePlain(w, http.StatusUnauthorized, "Sign in with a passkey first.\n")
				return
			}
		}
	}
	machineID := r.PathValue("machine_id")
	file := r.PathValue("file")
	_, ext, ok := board.ParsePreviewFilename(file)
	if !ok || !board.IsValidMachineID(machineID) {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	data, err := s.Board.ReadPreview(machineID, file)
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	contentType := "application/octet-stream"
	csp := BoardPreviewCSPImage
	switch ext {
	case "html":
		contentType = "text/html; charset=utf-8"
		csp = BoardPreviewCSPHTML
	case "png":
		contentType = "image/png"
	case "jpg", "jpeg":
		contentType = "image/jpeg"
	case "webp":
		contentType = "image/webp"
	case "gif":
		contentType = "image/gif"
	}
	webauth.MarkArtifactPassthrough(w)
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Permissions-Policy", webauth.DefaultPermissionsPolicy)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	w.WriteHeader(http.StatusOK)
	_, wErr := w.Write(data) // #nosec G705 -- sandboxed preview response with opaque-origin CSP and nosniff
	ignoreErr(wErr)
}

// ---------------------------------------------------------------- Admin Board CLI APIs

// HandleAdminBoard serves `GET /api/admin/board`.
func (s *State) HandleAdminBoard(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Board == nil {
		writeJSONError(w, http.StatusForbidden, "This hub is read-only.")
		return
	}
	writeJSON(w, http.StatusOK, buildBoardAdminSnapshot(s))
}

// HandleAdminBoardAction serves `POST /api/admin/board/action`.
func (s *State) HandleAdminBoardAction(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	var req board.ActionEnqueueRequest
	if err := decodeBoundedJSON(r, maxBoardActionBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid board action request JSON.")
		return
	}
	resp, status, err := EnqueueBoardAction(s, req.TargetMachineID, req.Action)
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}
	if s.UIEvents != nil {
		s.UIEvents.BumpTopic(webauth.UITopicBoard)
	}
	writeJSON(w, http.StatusOK, resp)
}

// HandleAdminBoardContext serves `GET /api/admin/board/contexts/{machine_id}/{sha256}`.
func (s *State) HandleAdminBoardContext(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Board == nil {
		writeJSONError(w, http.StatusForbidden, "This hub is read-only.")
		return
	}
	machineID := strings.TrimSpace(r.PathValue("machine_id"))
	sha256Hex := strings.ToLower(strings.TrimSpace(r.PathValue("sha256")))
	if !board.IsValidMachineID(machineID) {
		writeJSONError(w, http.StatusBadRequest, "Invalid machine id.")
		return
	}
	if !board.IsValidSHA256Hex(sha256Hex) {
		writeJSONError(w, http.StatusBadRequest, "Invalid context sha256.")
		return
	}
	ctxObj, err := s.Board.ReadContext(machineID, sha256Hex)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, "Thread context not found.")
			return
		}
		var se board.StoreError
		if errors.As(err, &se) && se.Kind == board.StoreErrInvalid {
			writeJSONError(w, http.StatusBadRequest, se.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Failed to read thread context.")
		return
	}
	ctxObj.Sanitize()
	writeJSON(w, http.StatusOK, ctxObj)
}

// HandleAdminBoardActions serves `GET /api/admin/board/actions` with an optional
// `?machine=<id>` filter, returning `{pending, claimed, recent_results}`.
func (s *State) HandleAdminBoardActions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Board == nil {
		writeJSONError(w, http.StatusForbidden, "This hub is read-only.")
		return
	}
	machineID := strings.TrimSpace(r.URL.Query().Get("machine"))
	if machineID != "" && !board.IsValidMachineID(machineID) {
		writeJSONError(w, http.StatusBadRequest, "Invalid machine id.")
		return
	}
	snap := s.Board.ListActions(machineID, nowUnix(), board.MaxRecentResults).Redacted()
	writeJSON(w, http.StatusOK, snap)
}
