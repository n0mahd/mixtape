//go:build unix

package overlay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/n0mahd/mixtape/internal/board"
	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Loopback API constants matching crates/mixtape-client/src/t3_overlay/api.rs.
const (
	T3DesktopOrigin          = "t3code://app"
	T3DesktopDevOrigin       = "t3code-dev://app"
	MaxBoardActionBodyBytes  = 32 * 1024
	BoardPreviewGrantTTLSecs = 300
	BoardPreviewCSP          = "sandbox allow-scripts allow-forms; frame-ancestors 'self' t3code://app t3code-dev://app http://127.0.0.1:* http://localhost:*"

	mcpTimeout         = 20 * time.Second
	maxAPIBodyBytes    = 4 * 1024 * 1024
	maxGatewayRespSize = 16 * 1024 * 1024
)

func (s *State) apiHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", s.handleGetStatus)
	mux.HandleFunc("GET /review", s.handleGetReview)
	mux.HandleFunc("POST /review/bring-in", s.handleReviewBringIn)
	mux.HandleFunc("GET /skills", s.handleListSkills)
	mux.HandleFunc("POST /skills/import-github", s.handleImportSkillFromGitHub)
	mux.HandleFunc("GET /skills/{scope}/{name}", s.handleReadSkill)
	mux.HandleFunc("PUT /skills/{scope}/{name}", s.handleUpsertSkill)
	mux.HandleFunc("DELETE /skills/{scope}/{name}", s.handleDeleteSkill)
	mux.HandleFunc("POST /skills/{scope}/{name}/agents", s.handleSetSkillAgents)
	mux.HandleFunc("POST /skills/{scope}/{name}/placement", s.handleSetSkillPlacement)
	mux.HandleFunc("GET /memory", s.handleListMemory)
	mux.HandleFunc("GET /memory/{name...}", s.handleReadMemory)
	mux.HandleFunc("PUT /memory/{name...}", s.handleUpsertMemory)
	mux.HandleFunc("GET /instructions", s.handleListInstructions)
	mux.HandleFunc("GET /instructions/{scope}/{file}", s.handleReadInstruction)
	mux.HandleFunc("PUT /instructions/{scope}/{file}", s.handleUpsertInstruction)
	mux.HandleFunc("GET /hooks", s.handleListHooks)
	mux.HandleFunc("GET /hooks/{scope}/{name}", s.handleReadHook)
	mux.HandleFunc("GET /mcp", s.handleListMCP)
	mux.HandleFunc("POST /mcp/secret-link", s.handleRequestMCPSecretLink)
	mux.HandleFunc("GET /artifacts", s.handleListArtifacts)
	mux.HandleFunc("GET /artifacts/{slug}", s.handleReadArtifact)
	mux.HandleFunc("POST /artifacts/{slug}/promote", s.handlePromoteArtifact)
	mux.HandleFunc("POST /sync", s.handleTriggerSync)
	mux.HandleFunc("POST /open-hub", s.handleOpenHub)
	mux.HandleFunc("GET /board", s.handleGetBoard)
	mux.HandleFunc("POST /board/action", s.handlePostBoardAction)
	mux.HandleFunc("GET /board/preview/{file}", s.handleGetBoardPreview)
	mux.HandleFunc("GET /board/preview-grant/{file}", s.handleGetBoardPreviewGrant)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotFound, "Unknown Mixtape overlay API route.")
	})

	stripped := http.StripPrefix("/__mixtape__/api", mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.apiGate(w, r, stripped)
	})
}

func (s *State) apiGate(w http.ResponseWriter, r *http.Request, next http.Handler) {
	port := s.Port()
	if !hostAllowed(r, port) {
		writeJSONError(w, http.StatusForbidden, "Invalid Host header.")
		return
	}

	var corsOrigin string
	switch {
	case len(r.Header.Values("Origin")) > 0:
		allowed, ok := allowedOrigin(r.Header, port)
		if !ok {
			writeJSONError(w, http.StatusForbidden, "Origin not allowed.")
			return
		}
		corsOrigin = allowed
	case r.Header.Get("Sec-Fetch-Site") != "":
		if r.Method == http.MethodOptions || !isSameOriginFetch(r.Header) {
			writeJSONError(w, http.StatusForbidden, "Origin not allowed.")
			return
		}
	default:
		// Matches Rust api.rs: production T3 Code Desktop strips Origin & Sec-Fetch-* on
		// http://*/* while Chromium enforces CORS for t3code://app, and non-browser clients
		// (Herdr QuickJS) also omit Origin. Pin ACAO strictly to t3code://app (never '*').
		if r.Method == http.MethodOptions && !hasCORSRequestMethod(r.Header) {
			writeJSONError(w, http.StatusForbidden, "Origin not allowed.")
			return
		}
		corsOrigin = T3DesktopOrigin
	}

	if r.Method == http.MethodOptions {
		applyCORS(w.Header(), corsOrigin)
		w.Header().Set("Vary", "Origin, Access-Control-Request-Private-Network")
		if requestsPrivateNetwork(r.Header) {
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	applyCORS(w.Header(), corsOrigin)

	tok, ok := extractBearerToken(r.Header)
	if !ok || !s.Identity.VerifyAPIToken(tok) {
		writeJSONError(w, http.StatusUnauthorized, "Missing or invalid overlay token.")
		return
	}

	next.ServeHTTP(w, r)
}

func hostAllowed(r *http.Request, port uint16) bool {
	host := r.Host
	if host == "" {
		return false
	}
	return host == fmt.Sprintf("127.0.0.1:%d", port) || host == fmt.Sprintf("localhost:%d", port)
}

func isSameOriginFetch(h http.Header) bool {
	return strings.EqualFold(strings.TrimSpace(h.Get("Sec-Fetch-Site")), "same-origin")
}

func hasCORSRequestMethod(h http.Header) bool {
	return strings.TrimSpace(h.Get("Access-Control-Request-Method")) != ""
}

func requestsPrivateNetwork(h http.Header) bool {
	return strings.EqualFold(strings.TrimSpace(h.Get("Access-Control-Request-Private-Network")), "true")
}

func allowedOrigin(h http.Header, port uint16) (string, bool) {
	origins := h.Values("Origin")
	if len(origins) != 1 {
		return "", false
	}
	origin := origins[0]
	if origin == T3DesktopOrigin ||
		origin == T3DesktopDevOrigin ||
		origin == fmt.Sprintf("http://127.0.0.1:%d", port) ||
		origin == fmt.Sprintf("http://localhost:%d", port) {
		return origin, true
	}
	return "", false
}

func extractBearerToken(h http.Header) (string, bool) {
	val := h.Get("Authorization")
	scheme, tok, ok := strings.Cut(val, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return "", false
	}
	trimmed := strings.TrimSpace(tok)
	return trimmed, trimmed != ""
}

func applyCORS(h http.Header, origin string) {
	if origin != "" {
		h.Set("Access-Control-Allow-Origin", origin)
	}
	h.Set("Vary", "Origin")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	h.Set("X-Content-Type-Options", "nosniff")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to encode JSON response.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(data); err != nil {
		_ = err
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	data, err := json.Marshal(map[string]string{"error": message})
	if err != nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(data); err != nil {
		_ = err
	}
}

func readJSONBodyStrict(r *http.Request, maxBytes int64, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return errors.New("failed to read request body")
	}
	if int64(len(raw)) > maxBytes {
		return errBodyTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

var errBodyTooLarge = errors.New("request body exceeds size limit")

func validateSegment(val, label string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" || len(trimmed) > 256 || trimmed == "." || trimmed == ".." ||
		strings.ContainsAny(trimmed, "/\\") || strings.ContainsFunc(trimmed, unicode.IsControl) {
		return fmt.Errorf("invalid %s", label)
	}
	return nil
}

func validateRelPath(val, label string) (string, error) {
	cleaned := strings.TrimLeft(strings.TrimSpace(val), "/")
	if cleaned == "" || len(cleaned) > 512 || strings.ContainsRune(cleaned, '\\') ||
		strings.ContainsFunc(cleaned, unicode.IsControl) {
		return "", fmt.Errorf("invalid %s", label)
	}
	for seg := range strings.SplitSeq(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid %s", label)
		}
	}
	return cleaned, nil
}

// ---------------------------------------------------------------- MCP gateway bridge

type gatewayErrorKind uint8

const (
	gwErrUnconfigured gatewayErrorKind = iota + 1
	gwErrUnreachable
	gwErrTool
)

type gatewayError struct {
	kind    gatewayErrorKind
	status  int
	message string
}

func (e *gatewayError) Error() string { return e.message }

func (e *gatewayError) write(w http.ResponseWriter) {
	switch e.kind {
	case gwErrUnconfigured:
		writeJSONError(w, http.StatusServiceUnavailable, e.message)
	case gwErrUnreachable:
		writeJSONError(w, http.StatusBadGateway, e.message)
	case gwErrTool:
		writeJSONError(w, e.status, e.message)
	default:
		writeJSONError(w, http.StatusBadGateway, e.message)
	}
}

func (s *State) resolveGateway() (string, SecretToken, error) {
	if s.GatewayOverride != nil {
		return strings.TrimRight(s.GatewayOverride.HubURL, "/"), s.GatewayOverride.Token, nil
	}
	cfg, ok := loadClientConfigBasic(s.Paths.Config)
	if !ok {
		return "", SecretToken{}, errors.New("this machine is not paired with a Mixtape hub yet")
	}
	tokenPath := filepath.Join(s.Paths.Home, gatewayRelDir, "token")
	raw, err := safefs.ReadBoundedRegular(tokenPath, maxGatewayTokenSize)
	if err != nil {
		return "", SecretToken{}, errors.New("no gateway token on this machine yet; run `mxtp run` after pairing")
	}
	defer clear(raw)
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", SecretToken{}, errors.New("gateway token file is empty; run `mxtp run`")
	}
	return cfg.hub, NewSecretToken(tok), nil
}

func (s *State) resolveHubOrigin() string {
	if s.GatewayOverride != nil {
		return strings.TrimRight(s.GatewayOverride.HubURL, "/")
	}
	cfg, ok := loadClientConfigBasic(s.Paths.Config)
	if !ok {
		return ""
	}
	return cfg.hub
}

func (s *State) callMCPTool(ctx context.Context, tool string, arguments map[string]any, timeout time.Duration) (any, *gatewayError) {
	hub, token, err := s.resolveGateway()
	if err != nil {
		return nil, &gatewayError{kind: gwErrUnconfigured, message: err.Error()}
	}
	if arguments == nil {
		arguments = map[string]any{}
	}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": arguments,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Couldn't encode gateway request."}
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hub+"/gateway/mixtape", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Invalid Mixtape hub URL."}
	}
	req.Header.Set("Authorization", "Bearer "+token.Expose())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := s.HTTPClient.Do(req)
	if err != nil {
		return nil, &gatewayError{
			kind:    gwErrUnreachable,
			message: fmt.Sprintf("Couldn't reach Mixtape hub: %s", sanitizeNetErr(err)),
		}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	rawResp, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGatewayRespSize+1))
	if readErr != nil || len(rawResp) > maxGatewayRespSize {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Couldn't read Mixtape gateway response."}
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &gatewayError{
			kind:    gwErrTool,
			status:  http.StatusBadGateway,
			message: "This machine's gateway token was rejected by the hub. Run `mxtp status`.",
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(rawResp))
		if msg == "" {
			msg = fmt.Sprintf("Mixtape hub returned HTTP %d.", resp.StatusCode)
		}
		return nil, &gatewayError{kind: gwErrUnreachable, message: msg}
	}

	sse := strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	return parseMCPResponse(string(rawResp), sse)
}

func extractMCPMessages(body string, sse bool) []string {
	if !sse {
		trimmed := strings.TrimSpace(body)
		if trimmed == "" {
			return nil
		}
		var v any
		if json.Unmarshal([]byte(trimmed), &v) == nil {
			if b, err := json.Marshal(v); err == nil {
				return []string{string(b)}
			}
		}
		return []string{strings.NewReplacer("\r", " ", "\n", " ").Replace(trimmed)}
	}

	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	var out []string
	for event := range strings.SplitSeq(normalized, "\n\n") {
		var dataLines []string
		for line := range strings.SplitSeq(event, "\n") {
			if d, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(d, " "))
			}
		}
		if len(dataLines) == 0 {
			continue
		}
		trimmed := strings.TrimSpace(strings.Join(dataLines, "\n"))
		if trimmed == "" {
			continue
		}
		var v any
		if json.Unmarshal([]byte(trimmed), &v) == nil {
			if b, err := json.Marshal(v); err == nil {
				out = append(out, string(b))
			} else {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func parseMCPResponse(text string, sse bool) (any, *gatewayError) {
	msgs := extractMCPMessages(text, sse)
	if len(msgs) == 0 {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Empty response from Mixtape gateway."}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(msgs[0]), &parsed); err != nil {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Invalid JSON-RPC response from Mixtape gateway."}
	}
	if errObj, ok := parsed["error"].(map[string]any); ok {
		code := int64(-32603)
		if f, okF := errObj["code"].(float64); okF {
			code = int64(f)
		}
		msg, okMsg := errObj["message"].(string)
		if !okMsg || msg == "" {
			msg = "Gateway error."
		}
		st := http.StatusBadGateway
		if code == -32602 {
			st = http.StatusBadRequest
		}
		return nil, &gatewayError{kind: gwErrTool, status: st, message: msg}
	}
	result, ok := parsed["result"].(map[string]any)
	if !ok {
		return nil, &gatewayError{kind: gwErrUnreachable, message: "Missing result from Mixtape gateway."}
	}
	isErr, okIsErr := result["isError"].(bool)
	if !okIsErr {
		isErr = false
	}
	contentText := ""
	if arr, okArr := result["content"].([]any); okArr && len(arr) > 0 {
		if first, okFirst := arr[0].(map[string]any); okFirst {
			if txt, okTxt := first["text"].(string); okTxt {
				contentText = txt
			}
		}
	}
	if isErr {
		st := http.StatusUnprocessableEntity
		if strings.Contains(strings.ToLower(contentText), "not found") {
			st = http.StatusNotFound
		}
		msg := contentText
		if strings.TrimSpace(msg) == "" {
			msg = "Mixtape refused this request."
		}
		return nil, &gatewayError{kind: gwErrTool, status: st, message: msg}
	}
	var decoded any
	if json.Unmarshal([]byte(contentText), &decoded) == nil {
		return decoded, nil
	}
	return map[string]any{"text": contentText}, nil
}

func (s *State) attachHubURL(val any, suffix string) {
	hub := s.resolveHubOrigin()
	if hub == "" {
		return
	}
	if obj, ok := val.(map[string]any); ok {
		obj["hub_url"] = hub + suffix
	}
}

func (s *State) bridgeMCP(w http.ResponseWriter, r *http.Request, tool string, args map[string]any, timeout time.Duration) {
	v, gwErr := s.callMCPTool(r.Context(), tool, args, timeout)
	if gwErr != nil {
		gwErr.write(w)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *State) bridgeMCPWithHub(w http.ResponseWriter, r *http.Request, tool string, args map[string]any, hubSuffix string) {
	v, gwErr := s.callMCPTool(r.Context(), tool, args, mcpTimeout)
	if gwErr != nil {
		gwErr.write(w)
		return
	}
	s.attachHubURL(v, hubSuffix)
	writeJSON(w, http.StatusOK, v)
}

func isFeatureDisabledErr(err *gatewayError, phrase string) bool {
	if err == nil || err.kind != gwErrTool {
		return false
	}
	lower := strings.ToLower(err.message)
	return err.status == http.StatusBadRequest || strings.Contains(lower, phrase) || strings.Contains(lower, "unknown tool")
}

func (s *State) bridgeFeatureList(w http.ResponseWriter, r *http.Request, tool, hubSuffix, listKey string, disabledPhrases [2]string) {
	v, gwErr := s.callMCPTool(r.Context(), tool, map[string]any{}, mcpTimeout)
	if gwErr != nil {
		for _, p := range disabledPhrases {
			if isFeatureDisabledErr(gwErr, p) {
				writeJSON(w, http.StatusOK, map[string]any{"enabled": false, listKey: []any{}})
				return
			}
		}
		gwErr.write(w)
		return
	}
	if obj, ok := v.(map[string]any); ok {
		obj["enabled"] = true
	}
	s.attachHubURL(v, hubSuffix)
	writeJSON(w, http.StatusOK, v)
}

// ---------------------------------------------------------------- /status & /review

func actionableLocalProblems(lastUpdatePath string) []string {
	u, ok := loadLastUpdate(lastUpdatePath)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(u.Problems))
	for _, p := range u.Problems {
		if !catalog.IsBenignRequiresSkip(p) {
			out = append(out, p)
		}
	}
	return out
}

func jsonPathUint64(root any, path ...string) (uint64, bool) {
	cur := root
	for _, seg := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return 0, false
		}
		cur = m[seg]
	}
	f, ok := cur.(float64)
	if !ok || f < 0 {
		return 0, false
	}
	return uint64(f), true
}

func jsonPathBool(root any, key string) *bool {
	m, ok := root.(map[string]any)
	if !ok {
		return nil
	}
	b, ok := m[key].(bool)
	if !ok {
		return nil
	}
	return &b
}

func (s *State) buildStatus(ctx context.Context) map[string]any {
	cfg, hasCfg := loadClientConfigBasic(s.Paths.Config)
	localState, hasState := loadClientStateBasic(s.Paths.State)
	localProblems := actionableLocalProblems(s.Paths.LastUpdate)
	syncing := s.syncing.Load()

	hubURL := s.resolveHubOrigin()
	machine := ""
	if hasCfg {
		machine = cfg.machine
	}
	var localRelease *uint64
	var contactErr any
	if hasState {
		localRelease = localState.LastApplied
		if localState.LastContactError != nil {
			contactErr = localState.LastContactError.Kind
		}
	}

	hubStatus, gwErr := s.callMCPTool(ctx, "mixtape_status", map[string]any{}, 4*time.Second)
	hubReachable := gwErr == nil

	var hubRelease *uint64
	var hubReviewCount uint64
	var counts any
	var artifactsEnabled *bool

	if hubReachable {
		if n, ok := jsonPathUint64(hubStatus, "latest_update"); ok {
			hubRelease = &n
		}
		if n, ok := jsonPathUint64(hubStatus, "counts", "pending_review_items", "total"); ok {
			hubReviewCount = n
		}
		sk, _ := jsonPathUint64(hubStatus, "counts", "skills", "total")
		ins, _ := jsonPathUint64(hubStatus, "counts", "instructions")
		mem, _ := jsonPathUint64(hubStatus, "counts", "memory")
		hk, _ := jsonPathUint64(hubStatus, "counts", "hooks")
		mcpN, _ := jsonPathUint64(hubStatus, "counts", "mcp_servers", "total")
		counts = map[string]any{
			"skills":       sk,
			"instructions": ins,
			"memory":       mem,
			"hooks":        hk,
			"mcp":          mcpN,
		}
		artifactsEnabled = jsonPathBool(hubStatus, "artifacts_enabled")
	}

	localProblemCount := uint64(len(localProblems))
	reviewCount := localProblemCount
	if hubReachable && hubReviewCount > reviewCount {
		reviewCount = hubReviewCount
	}

	paired := hasCfg || s.GatewayOverride != nil
	statusWord := "synced"
	switch {
	case syncing:
		statusWord = "syncing"
	case !paired || !hubReachable:
		statusWord = "offline"
	case len(localProblems) > 0 || reviewCount > 0:
		statusWord = "needs_attention"
	}

	agentHarnesses := kernel.AgentHarnesses()
	agents := make([]map[string]string, 0, len(agentHarnesses))
	for _, k := range agentHarnesses {
		agents = append(agents, map[string]string{
			"id":   k.ID(),
			"name": k.DisplayName(),
		})
	}

	release := localRelease
	if release == nil {
		release = hubRelease
	}

	return map[string]any{
		"state":             statusWord,
		"build_id":          BuildID(),
		"release":           release,
		"latest_update":     hubRelease,
		"hub_url":           hubURL,
		"machine":           machine,
		"review_count":      reviewCount,
		"hub_review_count":  hubReviewCount,
		"problems":          localProblems,
		"contact_error":     contactErr,
		"hub_reachable":     hubReachable,
		"artifacts_enabled": artifactsEnabled,
		"counts":            counts,
		"agents":            agents,
	}
}

func (s *State) handleGetStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildStatus(r.Context()))
}

func localNoticeGuidance(problem string) (string, string) {
	lower := strings.ToLower(problem)
	switch {
	case strings.Contains(lower, "mcp server") &&
		(strings.Contains(lower, "missing") || strings.Contains(lower, "isn't set up") || strings.Contains(lower, "not found")):
		return "/mcp", "Install the required command or path on this machine, or open MCP in the hub to restrict this server to the machine where it lives."
	case strings.Contains(lower, "mcp"):
		return "/mcp", "Check this machine's MCP configuration or open MCP in the hub to review server settings."
	case strings.Contains(lower, "hook"):
		return "/hooks", "Check the hook script on this machine, or open Hooks in the hub to limit it to machines that have it."
	case strings.Contains(lower, "skill"):
		return "/skills", "Check the skill folder on this machine, or review it on the hub's Skills page."
	default:
		return "/", "Run `mxtp status` on this machine for details, or open the hub to review."
	}
}

func localNoticeItem(problem, machine string) map[string]any {
	hubPath, how := localNoticeGuidance(problem)
	item := map[string]any{
		"id":       nil,
		"kind":     "local-notice",
		"title":    problem,
		"fix":      "on_machine",
		"how":      how,
		"hub_path": hubPath,
		"source":   "local",
	}
	if machine != "" {
		item["machine"] = machine
	}
	return item
}

func (s *State) handleGetReview(w http.ResponseWriter, r *http.Request) {
	cfg, _ := loadClientConfigBasic(s.Paths.Config)
	hubURL := s.resolveHubOrigin()
	localProblems := actionableLocalProblems(s.Paths.LastUpdate)

	hubVal, gwErr := s.callMCPTool(r.Context(), "list_review_items", map[string]any{}, mcpTimeout)
	if gwErr == nil {
		var items []any
		var hubField any
		var nextStep any
		if m, ok := hubVal.(map[string]any); ok {
			hubField = m["hub"]
			nextStep = m["next_step"]
			if rawItems, okArr := m["items"].([]any); okArr {
				items = append(items, rawItems...)
			}
		}
		if items == nil {
			items = []any{}
		}
		seenTitles := make(map[string]bool)
		for _, it := range items {
			if obj, ok := it.(map[string]any); ok {
				if title, okStr := obj["title"].(string); okStr {
					seenTitles[strings.ToLower(strings.TrimSpace(title))] = true
				}
			}
		}
		for _, problem := range localProblems {
			key := strings.ToLower(strings.TrimSpace(problem))
			if key != "" && !seenTitles[key] {
				items = append(items, localNoticeItem(problem, cfg.machine))
			}
		}
		canBringIn := 0
		for _, it := range items {
			if obj, ok := it.(map[string]any); ok && obj["fix"] == "bring_in" {
				canBringIn++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"hub":            hubField,
			"hub_url":        hubURL,
			"hub_reachable":  true,
			"count":          len(items),
			"can_bring_in":   canBringIn,
			"items":          items,
			"local_problems": localProblems,
			"next_step":      nextStep,
		})
		return
	}

	if len(localProblems) > 0 {
		items := make([]any, 0, len(localProblems))
		for _, p := range localProblems {
			items = append(items, localNoticeItem(p, cfg.machine))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"hub":            nil,
			"hub_url":        hubURL,
			"hub_reachable":  false,
			"hub_error":      gwErr.message,
			"count":          len(items),
			"can_bring_in":   0,
			"items":          items,
			"local_problems": localProblems,
			"next_step":      nil,
		})
		return
	}

	gwErr.write(w)
}

func validateReviewID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 256 || strings.ContainsRune(trimmed, '\\') ||
		strings.Contains(trimmed, "..") || strings.ContainsFunc(trimmed, unicode.IsControl) ||
		!strings.ContainsRune(trimmed, ':') {
		return "", errors.New("invalid review item id")
	}
	return trimmed, nil
}

func (s *State) handleReviewBringIn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	if err := readJSONBodyStrict(r, maxAPIBodyBytes, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if !body.All && len(body.IDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Pass at least one item id, or set all: true.")
		return
	}
	if len(body.IDs) > 200 {
		writeJSONError(w, http.StatusBadRequest, "At most 200 ids at once.")
		return
	}
	args := map[string]any{}
	if body.All {
		args["all"] = true
	} else {
		cleaned := make([]string, 0, len(body.IDs))
		for _, raw := range body.IDs {
			id, err := validateReviewID(raw)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			cleaned = append(cleaned, id)
		}
		args["ids"] = cleaned
	}
	s.bridgeMCP(w, r, "bring_in", args, 30*time.Second)
}

// ---------------------------------------------------------------- /skills, /memory, /instructions, /hooks, /mcp, /artifacts

func scopeArgsFromQuery(r *http.Request) map[string]any {
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" {
		return map[string]any{}
	}
	return map[string]any{"scope": scope}
}

func (s *State) handleListSkills(w http.ResponseWriter, r *http.Request) {
	s.bridgeMCP(w, r, "list_skills", scopeArgsFromQuery(r), mcpTimeout)
}

func (s *State) handleReadSkill(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "skill name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	args := map[string]any{"scope": scope, "name": name}
	if file := strings.TrimSpace(r.URL.Query().Get("file")); file != "" {
		cleanFile, err := validateRelPath(file, "file path")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		args["file"] = cleanFile
	}
	s.bridgeMCP(w, r, "read_skill", args, mcpTimeout)
}

func (s *State) handleUpsertSkill(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "skill name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Content string `json:"content"`
		Files   []any  `json:"files"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes+1))
	if err != nil || len(raw) > maxAPIBodyBytes || json.Unmarshal(raw, &body) != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	args := map[string]any{"scope": scope, "name": name, "content": body.Content}
	if body.Files != nil {
		args["files"] = body.Files
	}
	s.bridgeMCP(w, r, "upsert_skill", args, mcpTimeout)
}

func (s *State) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "skill name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bridgeMCP(w, r, "delete_skill", map[string]any{"scope": scope, "name": name}, mcpTimeout)
}

func validSlashParts(raw string) bool {
	parts := strings.Split(raw, "/")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}

func validateGitHubRepo(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 || strings.ContainsRune(trimmed, '\\') ||
		strings.Contains(trimmed, "..") || strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", errors.New("enter a GitHub repository like owner/repo or https://github.com/owner/repo")
	}
	if strings.Contains(trimmed, "://") {
		rest, ok := strings.CutPrefix(trimmed, "https://github.com/")
		if !ok {
			return "", errors.New("only public https://github.com/ URLs or owner/repo slugs are supported")
		}
		if !validSlashParts(strings.TrimRight(rest, "/")) {
			return "", errors.New("enter a GitHub repository URL like https://github.com/owner/repo")
		}
	} else if !validSlashParts(trimmed) {
		return "", errors.New("enter a repository as owner/repo or a https://github.com/ URL")
	}
	return trimmed, nil
}

func validateGitRef(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 256 || strings.ContainsRune(trimmed, '\\') ||
		strings.Contains(trimmed, "..") || strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", errors.New("invalid git ref")
	}
	return trimmed, nil
}

func (s *State) handleImportSkillFromGitHub(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo   string   `json:"repo"`
		GitRef *string  `json:"git_ref"`
		Names  []string `json:"names"`
		Target *string  `json:"target"`
	}
	if err := readJSONBodyStrict(r, maxAPIBodyBytes, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	repo, err := validateGitHubRepo(body.Repo)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	args := map[string]any{"repo": repo}
	if body.GitRef != nil && strings.TrimSpace(*body.GitRef) != "" {
		cleanRef, refErr := validateGitRef(*body.GitRef)
		if refErr != nil {
			writeJSONError(w, http.StatusBadRequest, refErr.Error())
			return
		}
		args["git_ref"] = cleanRef
	}
	if body.Target != nil && strings.TrimSpace(*body.Target) != "" {
		target := strings.TrimSpace(*body.Target)
		if segErr := validateSegment(target, "target scope"); segErr != nil {
			writeJSONError(w, http.StatusBadRequest, segErr.Error())
			return
		}
		args["target"] = target
	}
	if len(body.Names) > 0 {
		if len(body.Names) > 100 {
			writeJSONError(w, http.StatusBadRequest, "At most 100 skill names at once.")
			return
		}
		cleaned := make([]string, 0, len(body.Names))
		for _, n := range body.Names {
			t := strings.TrimSpace(n)
			if t == "" {
				continue
			}
			if segErr := validateSegment(t, "skill name"); segErr != nil {
				writeJSONError(w, http.StatusBadRequest, segErr.Error())
				return
			}
			cleaned = append(cleaned, t)
		}
		if len(cleaned) > 0 {
			args["names"] = cleaned
		}
	}
	s.bridgeMCP(w, r, "add_skill_from_github", args, 45*time.Second)
}

func validateAgentID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	k, err := kernel.ParseHarnessKind(trimmed)
	if err != nil || k.IsHost() {
		return "", fmt.Errorf("unknown agent %q", trimmed)
	}
	return k.ID(), nil
}

func (s *State) handleSetSkillAgents(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "skill name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		On    bool    `json:"on"`
		Agent *string `json:"agent"`
	}
	if err := readJSONBodyStrict(r, maxAPIBodyBytes, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	args := map[string]any{"scope": scope, "name": name, "on": body.On}
	if body.Agent != nil {
		ag := strings.TrimSpace(*body.Agent)
		if ag != "" && !strings.EqualFold(ag, "all") {
			id, err := validateAgentID(ag)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			args["agent"] = id
		}
	}
	s.bridgeMCP(w, r, "set_skill_agents", args, mcpTimeout)
}

func (s *State) handleSetSkillPlacement(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "skill name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes+1))
	if err != nil || len(raw) > maxAPIBodyBytes {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	for k := range rawMap {
		if k != "agents_off" && k != "only_projects" {
			writeJSONError(w, http.StatusBadRequest, "Unknown field in placement request.")
			return
		}
	}
	_, hasOff := rawMap["agents_off"]
	_, hasOnly := rawMap["only_projects"]
	if !hasOff && !hasOnly {
		writeJSONError(w, http.StatusBadRequest, "Specify agents_off, only_projects, or both.")
		return
	}

	args := map[string]any{"scope": scope, "name": name}
	if hasOff {
		var off []string
		if err := json.Unmarshal(rawMap["agents_off"], &off); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid agents_off.")
			return
		}
		if len(off) > 64 {
			writeJSONError(w, http.StatusBadRequest, "Too many agents in agents_off.")
			return
		}
		cleaned := make([]string, 0, len(off))
		for _, a := range off {
			id, idErr := validateAgentID(a)
			if idErr != nil {
				writeJSONError(w, http.StatusBadRequest, idErr.Error())
				return
			}
			cleaned = append(cleaned, id)
		}
		args["agents_off"] = cleaned
	}
	if hasOnly {
		trimmed := bytes.TrimSpace(rawMap["only_projects"])
		if bytes.Equal(trimmed, []byte("null")) {
			args["only_projects"] = nil
		} else {
			var projects []string
			if err := json.Unmarshal(trimmed, &projects); err != nil {
				writeJSONError(w, http.StatusBadRequest, "Invalid only_projects.")
				return
			}
			if len(projects) > 200 {
				writeJSONError(w, http.StatusBadRequest, "Too many projects in only_projects.")
				return
			}
			cleaned := make([]string, 0, len(projects))
			for _, p := range projects {
				tp := strings.TrimSpace(p)
				if segErr := validateSegment(tp, "project name"); segErr != nil {
					writeJSONError(w, http.StatusBadRequest, segErr.Error())
					return
				}
				cleaned = append(cleaned, tp)
			}
			args["only_projects"] = cleaned
		}
	}
	s.bridgeMCP(w, r, "set_skill_placement", args, mcpTimeout)
}

func (s *State) handleListMemory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := map[string]any{}
	for _, key := range []string{"kind", "host", "query"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			args[key] = v
		}
	}
	s.bridgeMCP(w, r, "list_memory", args, mcpTimeout)
}

func (s *State) handleReadMemory(w http.ResponseWriter, r *http.Request) {
	name, err := validateRelPath(r.PathValue("name"), "memory note name")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bridgeMCP(w, r, "read_memory", map[string]any{"name": name}, mcpTimeout)
}

func (s *State) handleUpsertMemory(w http.ResponseWriter, r *http.Request) {
	name, err := validateRelPath(r.PathValue("name"), "memory note name")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes+1))
	if err != nil || len(raw) > maxAPIBodyBytes || json.Unmarshal(raw, &body) != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	s.bridgeMCP(w, r, "upsert_memory", map[string]any{"name": name, "content": body.Content}, mcpTimeout)
}

func (s *State) handleListInstructions(w http.ResponseWriter, r *http.Request) {
	s.bridgeMCP(w, r, "list_instructions", scopeArgsFromQuery(r), mcpTimeout)
}

func (s *State) handleReadInstruction(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	file := r.PathValue("file")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(file, "instruction file"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bridgeMCP(w, r, "read_instruction", map[string]any{"scope": scope, "file": file}, mcpTimeout)
}

func (s *State) handleUpsertInstruction(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	file := r.PathValue("file")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(file, "instruction file"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes+1))
	if err != nil || len(raw) > maxAPIBodyBytes || json.Unmarshal(raw, &body) != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	s.bridgeMCP(w, r, "upsert_instruction", map[string]any{"scope": scope, "file": file, "content": body.Content}, mcpTimeout)
}

func (s *State) handleListHooks(w http.ResponseWriter, r *http.Request) {
	s.bridgeMCPWithHub(w, r, "list_hooks", scopeArgsFromQuery(r), "/hooks")
}

func (s *State) handleReadHook(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	name := r.PathValue("name")
	if err := validateSegment(scope, "scope"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSegment(name, "hook name"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bridgeMCPWithHub(w, r, "read_hook", map[string]any{"scope": scope, "name": name}, "/hooks")
}

func (s *State) handleListMCP(w http.ResponseWriter, r *http.Request) {
	s.bridgeMCPWithHub(w, r, "list_mcp_servers", map[string]any{}, "/mcp")
}

func (s *State) handleRequestMCPSecretLink(w http.ResponseWriter, r *http.Request) {
	var body struct {
		KeyName     *string `json:"key_name"`
		OAuthServer *string `json:"oauth_server"`
		Note        *string `json:"note"`
	}
	if err := readJSONBodyStrict(r, maxAPIBodyBytes, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	keyName := ""
	if body.KeyName != nil {
		keyName = strings.TrimSpace(*body.KeyName)
	}
	oauthServer := ""
	if body.OAuthServer != nil {
		oauthServer = strings.TrimSpace(*body.OAuthServer)
	}
	args := map[string]any{}
	switch {
	case keyName != "" && oauthServer == "":
		if !catalog.ValidKeyName(keyName) {
			writeJSONError(w, http.StatusBadRequest, "Invalid key_name (lowercase letters, digits, '.', '-', '_').")
			return
		}
		args["key_name"] = keyName
	case keyName == "" && oauthServer != "":
		if err := validateSegment(oauthServer, "oauth_server"); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		args["oauth_server"] = oauthServer
	default:
		writeJSONError(w, http.StatusBadRequest, "Pass exactly one of key_name or oauth_server.")
		return
	}
	if body.Note != nil {
		note := strings.TrimSpace(*body.Note)
		if note != "" {
			if len(note) > 256 || strings.ContainsFunc(note, unicode.IsControl) {
				writeJSONError(w, http.StatusBadRequest, "Invalid note.")
				return
			}
			args["note"] = note
		}
	}
	s.bridgeMCP(w, r, "request_secret_link", args, mcpTimeout)
}

func (s *State) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	s.bridgeFeatureList(w, r, "list_artifacts", "/artifacts", "artifacts", [2]string{"artifacts is off", "artifacts off"})
}

func (s *State) handleReadArtifact(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if err := validateSegment(slug, "artifact slug"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	args := map[string]any{"slug": slug}
	if rawVer := strings.TrimSpace(r.URL.Query().Get("version")); rawVer != "" {
		v, err := strconv.ParseUint(rawVer, 10, 32)
		if err != nil || v == 0 {
			writeJSONError(w, http.StatusBadRequest, "Version must be >= 1.")
			return
		}
		args["version"] = v
	}
	detail, gwErr := s.callMCPTool(r.Context(), "read_artifact", args, mcpTimeout)
	if gwErr != nil {
		gwErr.write(w)
		return
	}
	commentsVal, cErr := s.callMCPTool(r.Context(), "list_artifact_comments", map[string]any{"slug": slug}, mcpTimeout)
	comments := []any{}
	if cErr == nil {
		if cm, ok := commentsVal.(map[string]any); ok {
			if arr, okArr := cm["comments"].([]any); okArr {
				comments = arr
			}
		}
	}
	unresolved := 0
	for _, c := range comments {
		if cm, ok := c.(map[string]any); ok {
			res, okRes := cm["resolved"].(bool)
			if !okRes || !res {
				unresolved++
			}
		}
	}
	if obj, ok := detail.(map[string]any); ok {
		obj["comments"] = comments
		obj["unresolved_comments"] = unresolved
	}
	s.attachHubURL(detail, "/artifacts/"+slug)
	writeJSON(w, http.StatusOK, detail)
}

func (s *State) handlePromoteArtifact(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if err := validateSegment(slug, "artifact slug"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Version uint64 `json:"version"`
	}
	if err := readJSONBodyStrict(r, maxAPIBodyBytes, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if body.Version == 0 || body.Version > uint64(^uint32(0)) {
		writeJSONError(w, http.StatusBadRequest, "Version must be >= 1.")
		return
	}
	s.bridgeMCP(w, r, "promote_artifact", map[string]any{"slug": slug, "version": uint32(body.Version)}, mcpTimeout)
}

// ---------------------------------------------------------------- /sync & /open-hub

func daemonSocketPath(paths Paths) string {
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" && filepath.IsAbs(runtimeDir) {
		return filepath.Join(runtimeDir, "mixtape", "daemon.sock")
	}
	return filepath.Join(paths.StateDir(), "run", "daemon.sock")
}

func pokeDaemonSocket(ctx context.Context, sockPath string) bool {
	dialer := &net.Dialer{Timeout: 300 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return false
	}
	closeQuietly(conn)
	return true
}

func (s *State) handleTriggerSync(w http.ResponseWriter, r *http.Request) {
	if !s.syncing.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusOK, map[string]any{
			"triggered": false,
			"mode":      "already_running",
			"status":    s.buildStatus(r.Context()),
		})
		return
	}

	mode := "refresh"
	if !s.DisableLocalSync {
		if pokeDaemonSocket(r.Context(), daemonSocketPath(s.Paths)) {
			mode = "daemon"
		} else {
			detachedCtx := context.WithoutCancel(r.Context())
			go func() {
				defer s.syncing.Store(false)
				exe, err := os.Executable()
				if err != nil {
					return
				}
				bgCtx, cancel := context.WithTimeout(detachedCtx, 2*time.Minute)
				defer cancel()
				//nolint:gosec // G204: invoking our own executable with fixed "run" argument.
				cmd := exec.CommandContext(bgCtx, exe, "run")
				if runErr := cmd.Run(); runErr != nil {
					_ = runErr
				}
			}()
			writeJSON(w, http.StatusOK, map[string]any{
				"triggered": true,
				"mode":      "run",
				"status":    s.buildStatus(r.Context()),
			})
			return
		}
	}

	s.syncing.Store(false)
	writeJSON(w, http.StatusOK, map[string]any{
		"triggered": true,
		"mode":      mode,
		"status":    s.buildStatus(r.Context()),
	})
}

func validateHubPath(raw *string) (socketPath string, hasSocketPath bool, urlSuffix string, err error) {
	if raw == nil || *raw == "" {
		return "/", true, "", nil
	}
	p := *raw
	if len(p) > 512 || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") ||
		strings.ContainsAny(p, "\\#") || strings.Contains(p, "://") ||
		strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", false, "", errors.New("invalid hub path")
	}
	lower := strings.ToLower(p)
	for _, bad := range []string{"%00", "%0a", "%0d", "%2e", "%2f", "%5c", "%25"} {
		if strings.Contains(lower, bad) {
			return "", false, "", errors.New("invalid hub path")
		}
	}
	pathOnly, _, hasQuery := strings.Cut(p, "?")
	if strings.Contains(pathOnly, "//") {
		return "", false, "", errors.New("invalid hub path")
	}
	for seg := range strings.SplitSeq(pathOnly, "/") {
		if seg == "." || seg == ".." {
			return "", false, "", errors.New("invalid hub path")
		}
	}
	if !hasQuery && isDesktopSocketPathSafe(pathOnly) {
		return pathOnly, true, p, nil
	}
	return "", false, p, nil
}

func isDesktopSocketPathSafe(p string) bool {
	for i := range len(p) {
		b := p[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '/' || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return p != ""
}

func defaultDesktopOpenConfig(home string) DesktopOpenConfig {
	var socks []string
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		socks = append(socks, filepath.Join(rt, "mixtape-desktop.sock"))
	}
	if st := os.Getenv("XDG_STATE_HOME"); st != "" {
		socks = append(socks, filepath.Join(st, "mixtape-desktop", "control.sock"))
	}
	socks = append(socks, filepath.Join(home, ".local", "state", "mixtape-desktop", "control.sock"))

	if runtime.GOOS == "darwin" {
		return DesktopOpenConfig{
			SocketCandidates: socks,
			BinaryCandidates: []string{
				filepath.Join(home, "Applications", "Mixtape.app"),
				"/Applications/Mixtape.app",
			},
		}
	}
	return DesktopOpenConfig{
		SocketCandidates: socks,
		BinaryCandidates: []string{
			filepath.Join(home, ".local", "bin", "mixtape-desktop"),
			"/usr/local/bin/mixtape-desktop",
			"/usr/bin/mixtape-desktop",
		},
		SearchPath: true,
	}
}

func tryFocusDesktopSocket(ctx context.Context, candidates []string, socketPath string, euid uint32) bool {
	for _, cand := range candidates {
		parent := filepath.Dir(cand)
		parentInfo, err := os.Lstat(parent)
		if err != nil || parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
			continue
		}
		pStat, okP := parentInfo.Sys().(*syscall.Stat_t)
		if !okP || pStat == nil || pStat.Uid != euid || parentInfo.Mode().Perm()&0o022 != 0 {
			continue
		}
		info, err := os.Lstat(cand)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		cStat, okC := info.Sys().(*syscall.Stat_t)
		if !okC || cStat == nil || cStat.Uid != euid {
			continue
		}
		dialer := &net.Dialer{Timeout: 500 * time.Millisecond}
		conn, err := dialer.DialContext(ctx, "unix", cand)
		if err != nil {
			continue
		}
		if dlErr := conn.SetDeadline(time.Now().Add(500 * time.Millisecond)); dlErr != nil {
			closeQuietly(conn)
			continue
		}
		_, writeErr := io.WriteString(conn, "open "+socketPath+"\n")
		closeQuietly(conn)
		if writeErr == nil {
			return true
		}
	}
	return false
}

var (
	overlayWaylandDisplayRe    = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,64}\z`)
	overlayX11DisplayRe        = regexp.MustCompile(`\A:[0-9]{1,4}(\.[0-9]{1,3})?\z`)
	overlayXDGCurrentDesktopRe = regexp.MustCompile(`\A[A-Za-z0-9:._-]{1,64}\z`)
	overlayHyprlandSignatureRe = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,128}\z`)

	errNoGraphicalDisplay = errors.New("cannot launch Mixtape Desktop without a graphical display (WAYLAND_DISPLAY/DISPLAY unavailable); open Mixtape in your browser or start a desktop session")
)

func isValidOverlayDisplayEnvPair(key, val string) bool {
	switch key {
	case "WAYLAND_DISPLAY":
		return val != "." && !strings.Contains(val, "..") && overlayWaylandDisplayRe.MatchString(val)
	case "DISPLAY":
		return overlayX11DisplayRe.MatchString(val)
	case "XDG_SESSION_TYPE":
		return val == "wayland" || val == "x11"
	case "XDG_CURRENT_DESKTOP":
		return overlayXDGCurrentDesktopRe.MatchString(val)
	case "HYPRLAND_INSTANCE_SIGNATURE":
		return val != "." && !strings.Contains(val, "..") && overlayHyprlandSignatureRe.MatchString(val)
	default:
		return false
	}
}

func parseSystemdDisplayEnv(out string) map[string]string {
	var parsed map[string]string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		k, v, ok := strings.Cut(line, "=")
		if !ok || !isValidOverlayDisplayEnvPair(k, v) {
			continue
		}
		if parsed == nil {
			parsed = make(map[string]string, 5)
		}
		parsed[k] = v
	}
	return parsed
}

func querySystemdDisplayEnv(ctx context.Context) (string, error) {
	qctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	//nolint:gosec // G204: fixed systemctl binary with static arguments, zero shell.
	cmd := exec.CommandContext(qctx, "systemctl", "--user", "show-environment")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func envHasGraphicalDisplay(env []string) bool {
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || v == "" {
			continue
		}
		if k == "WAYLAND_DISPLAY" || k == "DISPLAY" {
			return true
		}
	}
	return false
}

func mergeOverlayDisplayEnv(baseEnv []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return baseEnv
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, len(baseEnv), len(baseEnv)+len(keys))
	copy(out, baseEnv)
	for _, k := range keys {
		val := extra[k]
		if !isValidOverlayDisplayEnvPair(k, val) {
			continue
		}
		prefix := k + "="
		replaced := false
		hasNonEmpty := false
		for i, entry := range out {
			if !strings.HasPrefix(entry, prefix) {
				continue
			}
			if entry[len(prefix):] != "" {
				hasNonEmpty = true
				break
			}
			out[i] = prefix + val
			replaced = true
		}
		if !hasNonEmpty && !replaced {
			out = append(out, prefix+val)
		}
	}
	return out
}

func tryOpenDesktop(ctx context.Context, cfg DesktopOpenConfig, socketPath string, hasSocketPath, preferBrowserIfCold bool) (string, error) {
	euid := os.Geteuid()
	if hasSocketPath && euid >= 0 && euid <= int(^uint32(0)>>1) {
		if tryFocusDesktopSocket(ctx, cfg.SocketCandidates, socketPath, uint32(euid)) {
			return "focus", nil
		}
	}
	if preferBrowserIfCold {
		return "", nil
	}
	if runtime.GOOS == "darwin" {
		for _, app := range cfg.BinaryCandidates {
			if info, err := os.Stat(app); err == nil && info.IsDir() {
				//nolint:gosec // G204: launching validated Mixtape.app bundle path via /usr/bin/open.
				cmd := exec.CommandContext(context.Background(), "/usr/bin/open", "-a", app)
				if startAndReap(cmd) {
					return "launch", nil
				}
			}
		}
		return "", nil
	}
	bin := ""
	for _, cand := range cfg.BinaryCandidates {
		if isExecutableFile(cand) {
			bin = cand
			break
		}
	}
	if bin == "" && cfg.SearchPath {
		if p, err := exec.LookPath("mixtape-desktop"); err == nil && isExecutableFile(p) {
			bin = p
		}
	}
	if bin != "" {
		//nolint:gosec // G204: launching verified mixtape-desktop binary.
		cmd := exec.CommandContext(context.Background(), bin)
		if runtime.GOOS == "linux" {
			envFn := cfg.environFn
			if envFn == nil {
				envFn = os.Environ
			}
			launchEnv := envFn()
			if !envHasGraphicalDisplay(launchEnv) {
				showEnvFn := cfg.systemdShowEnvFn
				if showEnvFn == nil {
					showEnvFn = querySystemdDisplayEnv
				}
				if out, err := showEnvFn(ctx); err == nil {
					if extra := parseSystemdDisplayEnv(out); len(extra) > 0 {
						launchEnv = mergeOverlayDisplayEnv(launchEnv, extra)
					}
				}
			}
			if !envHasGraphicalDisplay(launchEnv) {
				return "", errNoGraphicalDisplay
			}
			cmd.Env = launchEnv
		}
		if startAndReap(cmd) {
			return "launch", nil
		}
	}
	return "", nil
}

func startAndReap(cmd *exec.Cmd) bool {
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() {
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	}()
	return true
}

func (s *State) handleOpenHub(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path                *string `json:"path"`
		PreferBrowserIfCold bool    `json:"prefer_browser_if_cold"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024+1))
	if err != nil || len(raw) > 16*1024 {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if decErr := dec.Decode(&body); decErr != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
			return
		}
	}

	sockPath, hasSockPath, urlSuffix, err := validateHubPath(body.Path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	hub := s.resolveHubOrigin()
	webURL := ""
	if hub != "" {
		webURL = hub + urlSuffix
	}

	cfg := defaultDesktopOpenConfig(s.Paths.Home)
	if s.DesktopOpenOverride != nil {
		cfg = *s.DesktopOpenOverride
	}
	method, desktopErr := tryOpenDesktop(r.Context(), cfg, sockPath, hasSockPath, body.PreferBrowserIfCold)
	if method != "" {
		out := map[string]any{"opened": "desktop", "method": method}
		if webURL != "" {
			out["url"] = webURL
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if webURL == "" {
		if desktopErr != nil {
			writeJSONError(w, http.StatusServiceUnavailable, desktopErr.Error())
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Mixtape hub URL is not configured on this machine.")
		return
	}
	out := map[string]any{
		"opened": "web",
		"url":    webURL,
	}
	if desktopErr != nil {
		out["desktop_error"] = desktopErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- /board, /board/action, /board/preview*

func (s *State) handleGetBoard(w http.ResponseWriter, r *http.Request) {
	collected, err := s.collectBoardWithContextsCached(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, collected.Report)
}

func (s *State) resolveLocalMachineName() string {
	if cfg, ok := loadClientConfigBasic(s.Paths.Config); ok {
		if name := strings.TrimSpace(cfg.machine); name != "" {
			return name
		}
	}
	if host, err := os.Hostname(); err == nil {
		return strings.TrimSpace(host)
	}
	return ""
}

func (s *State) handlePostBoardAction(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBoardActionBodyBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "Failed to read board action body.")
		return
	}
	if len(raw) > MaxBoardActionBodyBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "Board action payload exceeds 32 KiB limit.")
		return
	}
	var action coreboard.Action
	if decErr := json.Unmarshal(raw, &action); decErr != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Invalid board action: %v", decErr))
		return
	}
	if valErr := action.Validate(); valErr != nil {
		writeJSONError(w, http.StatusBadRequest, valErr.Error())
		return
	}

	runnerCfg := board.DefaultActionRunnerConfig(s.Paths.Home)
	runnerCfg.T3Bin = s.BoardT3BinOverride
	runnerCfg.MachineName = s.resolveLocalMachineName()

	idSuffix, uuidErr := freshUUIDv4()
	if uuidErr != nil {
		idSuffix = strconv.FormatInt(s.now().UnixNano(), 16)
	}
	actionID := "local-" + idSuffix

	result, execErr := board.ExecuteBoardAction(r.Context(), runnerCfg, actionID, action)

	// Invalidate board cache with monotonic generation bump.
	s.boardMu.Lock()
	s.boardCache.generation++
	nextGen := s.boardCache.generation
	s.boardCache.entry = nil
	s.notifyBoardSubscribersLocked(nextGen)
	s.boardMu.Unlock()

	if execErr != nil {
		var actErr *board.ActionError
		if errors.As(execErr, &actErr) {
			switch actErr.Kind {
			case board.ActionErrValidation:
				writeJSONError(w, http.StatusBadRequest, actErr.Message)
			case board.ActionErrUnavailable:
				writeJSONError(w, http.StatusServiceUnavailable, actErr.Message)
			case board.ActionErrExecution:
				writeJSONError(w, http.StatusBadGateway, actErr.Message)
			default:
				writeJSONError(w, http.StatusBadGateway, actErr.Message)
			}
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "Board action task failed.")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func previewGrantHMACKey(apiToken []byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte("mixtape-board-preview-grant-key-v1\x00"))
	_, _ = h.Write(apiToken)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func previewGrantMessage(expiresAtSecs uint64, file string) []byte {
	return []byte(fmt.Sprintf("mixtape-board-preview-v1\x00%d\x00%s", expiresAtSecs, file))
}

// MintPreviewGrantAt creates a file-bound HMAC-SHA256 preview grant valid until expiresAtSecs.
func MintPreviewGrantAt(apiToken []byte, file string, expiresAtSecs uint64) string {
	subkey := previewGrantHMACKey(apiToken)
	defer clear(subkey[:])
	mac := hmac.New(sha256.New, subkey[:])
	_, _ = mac.Write(previewGrantMessage(expiresAtSecs, file))
	sig := crypto.EncodeBase64URL(mac.Sum(nil))
	return fmt.Sprintf("%d.%s", expiresAtSecs, sig)
}

// VerifyPreviewGrantAt verifies a file-bound HMAC-SHA256 preview grant in constant time
// BEFORE checking expiry so timing cannot distinguish expired valid grants from forgeries.
func VerifyPreviewGrantAt(apiToken []byte, grant, file string, nowSecs uint64) bool {
	expStr, sigB64, ok := strings.Cut(grant, ".")
	if !ok || expStr == "" || sigB64 == "" {
		return false
	}
	for i := range len(expStr) {
		if expStr[i] < '0' || expStr[i] > '9' {
			return false
		}
	}
	expiresAt, err := strconv.ParseUint(expStr, 10, 64)
	if err != nil {
		return false
	}
	tagBytes, err := crypto.DecodeBase64URLStrict(sigB64)
	if err != nil || len(tagBytes) != sha256.Size {
		return false
	}
	subkey := previewGrantHMACKey(apiToken)
	defer clear(subkey[:])
	mac := hmac.New(sha256.New, subkey[:])
	_, _ = mac.Write(previewGrantMessage(expiresAt, file))
	expected := mac.Sum(nil)
	sigOK := hmac.Equal(expected, tagBytes)
	return sigOK && nowSecs < expiresAt
}

func (s *State) serveBoardPreviewFile(w http.ResponseWriter, r *http.Request, file string) {
	stem, ext, contentType, ok := board.ParsePreviewFilename(file)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Invalid preview filename.")
		return
	}
	attDir := board.AttachmentsDir(s.resolveBoardUserdataDir())
	data, found := board.ReadAttachmentBytes(attDir, stem, ext)
	if !found {
		writeJSONError(w, http.StatusNotFound, "Preview attachment not found.")
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", BoardPreviewCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")
	if r != nil {
		if challenge, hasChallenge := extractChallenge(r.Header); hasChallenge {
			if proof, err := s.Identity.SignResponse(challenge, r.URL.RequestURI(), http.StatusOK, contentType, data); err == nil {
				h.Set(DesktopFrontendHeader, s.Identity.Instance())
				h.Set(DesktopFrontendProof, proof)
			}
		}
	}
	w.WriteHeader(http.StatusOK)
	//nolint:gosec // G705: preview attachment bytes are read from validated allowlisted local attachment with strict sandbox CSP (no allow-same-origin) and nosniff.
	if _, err := w.Write(data); err != nil {
		_ = err
	}
}

func (s *State) handleGetBoardPreview(w http.ResponseWriter, r *http.Request) {
	s.serveBoardPreviewFile(w, nil, r.PathValue("file"))
}

func (s *State) handleGetBoardPreviewGrant(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	stem, ext, _, ok := board.ParsePreviewFilename(file)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Invalid preview filename.")
		return
	}
	attDir := board.AttachmentsDir(s.resolveBoardUserdataDir())
	if _, _, exists := board.ResolveAttachmentPath(attDir, stem, ext); !exists {
		writeJSONError(w, http.StatusNotFound, "Preview attachment not found.")
		return
	}
	ttl := s.BoardPreviewGrantTTL
	if ttl <= 0 {
		ttl = BoardPreviewGrantTTLSecs * time.Second
	}
	ttlSecs := uint64(ttl / time.Second)
	nowSecs := unixSecs(s.now())
	expiresAt := nowSecs + ttlSecs
	grant := MintPreviewGrantAt(s.Identity.APIToken().Bytes(), file, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":             fmt.Sprintf("/__mixtape__/board-preview/~%s/%s", grant, file),
		"expires_in_secs": ttlSecs,
	})
}

func (s *State) handleBoardPreviewGranted(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		writeJSONError(w, http.StatusForbidden, "Invalid Host header.")
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/__mixtape__/board-preview/")
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Invalid preview grant.")
		return
	}
	grantSeg, file, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || strings.ContainsRune(file, '/') {
		writeJSONError(w, http.StatusForbidden, "Invalid preview grant.")
		return
	}
	grant, hasTilde := strings.CutPrefix(grantSeg, "~")
	if !hasTilde {
		writeJSONError(w, http.StatusForbidden, "Invalid preview grant.")
		return
	}
	if !VerifyPreviewGrantAt(s.Identity.APIToken().Bytes(), grant, file, unixSecs(s.now())) {
		writeJSONError(w, http.StatusForbidden, "Invalid or expired preview grant.")
		return
	}
	s.serveBoardPreviewFile(w, r, file)
}

func unixSecs(t time.Time) uint64 {
	sec := t.Unix()
	if sec < 0 {
		return 0
	}
	return uint64(sec)
}
