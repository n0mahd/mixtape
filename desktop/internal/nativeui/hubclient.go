package nativeui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const (
	maxHubJSONBytes = 4 * 1024 * 1024
	maxSSELineBytes = 64 * 1024
)

// ErrSignInRequired indicates the Hub returned 401 sign_in_required.
var ErrSignInRequired = errors.New("sign in with passkey required")

// ErrHandoffExpired indicates a browser sign-in or confirmation hand-off expired (HTTP 410).
var ErrHandoffExpired = errors.New("passkey hand-off expired")

// PasskeyRequiredError indicates POST /api/ui/action returned 403 passkey_required.
type PasskeyRequiredError struct {
	Action        string `json:"action"`
	Summary       string `json:"summary"`
	Message       string `json:"message,omitempty"`
	FreshTap      bool   `json:"fresh_tap"`
	SendReviewURL string `json:"send_review_url,omitempty"`
}

// Error implements error.
func (e *PasskeyRequiredError) Error() string {
	if e.Summary != "" {
		return e.Summary
	}
	if e.Message != "" {
		return e.Message
	}
	return "Passkey confirmation required."
}

// DelegationRequiredError indicates POST /api/ui/action returned 403 delegation_required.
type DelegationRequiredError struct {
	Message   string `json:"message,omitempty"`
	StartURL  string `json:"start_url,omitempty"`
	FinishURL string `json:"finish_url,omitempty"`
}

// Error implements error.
func (e *DelegationRequiredError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "Confirm with a passkey to resume automatic background sync."
}

// ConfirmStart holds the response from POST /auth/confirm/start.
type ConfirmStart struct {
	Grant   string
	Flow    string
	Options PasskeyGetOptions
}

// SignInStart holds the response from POST /auth/signin/start.
type SignInStart struct {
	Flow    string
	Options PasskeyGetOptions
}

// EnrolStart holds the response from POST /auth/enrol/start.
type EnrolStart struct {
	Flow    string
	Options PasskeyCreateOptions
}

// DelegationStart holds the response from POST /delegation/start.
type DelegationStart struct {
	Flow      string
	Pending   string
	Options   PasskeyGetOptions
	ExpiresAt uint64
}

// SendStart holds the response from POST /send/start.
type SendStart struct {
	Nothing  bool
	Message  string
	Review   string
	ReviewID string
	Pending  string
	Number   uint64
	Code     string
	Summary  string
	Note     string
	Next     string
	Options  PasskeyGetOptions
}

// SendFinishResult holds the response from POST /send/finish.
type SendFinishResult struct {
	OK     bool
	Number uint64
	Next   string
}

// SendReviewDiffLine mirrors one diff line returned by GET /api/ui/send/review/{id}.
type SendReviewDiffLine struct {
	Class string `json:"class"`
	Text  string `json:"text"`
}

// SendReviewFactPair mirrors one structured fact returned by GET /api/ui/send/review/{id}.
type SendReviewFactPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SendReviewKeyRow mirrors a trusted-passkey change row returned by GET /api/ui/send/review/{id}.
type SendReviewKeyRow struct {
	Added bool   `json:"added"`
	Text  string `json:"text"`
}

// SendReviewBuildRow mirrors a client build row returned by GET /api/ui/send/review/{id}.
type SendReviewBuildRow struct {
	Target string `json:"target"`
	Text   string `json:"text"`
}

// SendReviewFileView mirrors a hook/plugin file preview returned by GET /api/ui/send/review/{id}.
type SendReviewFileView struct {
	Name string `json:"name"`
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
}

// SendReviewHookRow mirrors a hook change row returned by GET /api/ui/send/review/{id}.
type SendReviewHookRow struct {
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
	Files       []SendReviewFileView `json:"files,omitempty"`
	Diff        []SendReviewDiffLine `json:"diff,omitempty"`
}

// SendReviewMCPRow mirrors an MCP server change row returned by GET /api/ui/send/review/{id}.
type SendReviewMCPRow struct {
	New         bool                 `json:"new"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Flag        string               `json:"flag,omitempty"`
	Notes       []string             `json:"notes,omitempty"`
	Facts       []SendReviewFactPair `json:"facts,omitempty"`
	Diff        []SendReviewDiffLine `json:"diff,omitempty"`
}

// SendReviewRiskLine mirrors a single content-scanner risk item returned by GET /api/ui/send/review/{id}.
type SendReviewRiskLine struct {
	Place  string `json:"place"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

// SendReviewRisk mirrors a content-scanner risk block returned by GET /api/ui/send/review/{id}.
type SendReviewRisk struct {
	Summary string               `json:"summary"`
	Items   []SendReviewRiskLine `json:"items"`
}

// SendReviewFlaggedFile mirrors a content-scanner flagged file returned by GET /api/ui/send/review/{id}.
type SendReviewFlaggedFile struct {
	Name string         `json:"name"`
	Risk SendReviewRisk `json:"risk"`
}

// SendReviewOthers mirrors the non-sensitive changed files summary returned by GET /api/ui/send/review/{id}.
type SendReviewOthers struct {
	Line  string   `json:"line"`
	Names []string `json:"names"`
}

// SendReviewPayload mirrors the JSON contract returned by GET /api/ui/send/review/{id}.
type SendReviewPayload struct {
	ID        string                  `json:"id"`
	Number    uint64                  `json:"number"`
	Code      string                  `json:"code"`
	Summary   string                  `json:"summary"`
	Note      string                  `json:"note"`
	Keys      []SendReviewKeyRow      `json:"keys"`
	Trusted   []string                `json:"trusted"`
	Builds    []SendReviewBuildRow    `json:"builds"`
	Hooks     []SendReviewHookRow     `json:"hooks"`
	MCP       []SendReviewMCPRow      `json:"mcp"`
	Flagged   []SendReviewFlaggedFile `json:"flagged"`
	Others    *SendReviewOthers       `json:"others"`
	NeedsLook bool                    `json:"needs_look"`
}

type hubStatusError struct {
	status int
	msg    string
}

func (e *hubStatusError) Error() string { return e.msg }

// ActionRequest is sent to POST /api/ui/action.
type ActionRequest struct {
	Action  string            `json:"action"`
	Target  string            `json:"target,omitempty"`
	Grant   string            `json:"grant,omitempty"`
	Payload map[string]string `json:"payload,omitempty"`
	// SecretField, when non-empty, encodes SecretField: SecretBytes into payload
	// directly in a wiped []byte buffer so secrets are never copied into Go strings.
	SecretField string `json:"-"`
	SecretBytes []byte `json:"-"`
}

// ActionResult is returned by POST /api/ui/action.
type ActionResult struct {
	OK       bool             `json:"ok"`
	Message  string           `json:"message,omitempty"`
	Redirect string           `json:"redirect,omitempty"`
	Auth     coreui.AuthState `json:"auth"`
	Data     map[string]any   `json:"data,omitempty"`
}

// AppHandoff holds the response from POST /auth/app/start.
type AppHandoff struct {
	Poll       string
	ApproveURL string
	Code       string
}

// AppConfirmStart holds the response from POST /auth/app/confirm/start.
type AppConfirmStart struct {
	Grant      string
	Poll       string
	ApproveURL string
	Code       string
}

// HubClient talks directly to the paired Mixtape Hub over HTTPS using the
// unified JSON Screen & Action API (/api/ui/screen, /api/ui/csrf, /api/ui/action,
// /ui/events, /auth/app/*). Zero WebView, zero LocalOrigin split.
type HubClient struct {
	origin     string
	cookieName string
	userAgent  string
	store      *SessionStore
	http       *http.Client
	sseHTTP    *http.Client

	mu     sync.RWMutex
	cookie []byte
	csrf   string
}

// NewHubClient creates a HubClient strictly bound to hubOrigin.
func NewHubClient(hubOrigin, clientID string, store *SessionStore) (*HubClient, error) {
	canon, ok := policy.ParseOriginString(hubOrigin)
	if !ok {
		return nil, fmt.Errorf("nativeui: invalid hub origin %q", hubOrigin)
	}
	cookieName, _ := sessionCookieNameForOrigin(canon)
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !policy.OnHub(req.URL, canon) {
			return errors.New("refusing cross-origin redirect")
		}
		return nil
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 4
	tr.MaxIdleConnsPerHost = 2
	tr.IdleConnTimeout = 60 * time.Second

	var sseTr *http.Transport
	if baseTr, ok := http.DefaultTransport.(*http.Transport); ok {
		sseTr = baseTr.Clone()
	} else {
		sseTr = &http.Transport{}
	}
	sseTr.MaxIdleConns = 2
	sseTr.MaxIdleConnsPerHost = 1
	sseTr.IdleConnTimeout = 60 * time.Second

	c := &HubClient{
		origin:     canon,
		cookieName: cookieName,
		userAgent:  policy.UserAgent(clientID),
		store:      store,
		http: &http.Client{
			Timeout:       20 * time.Second,
			Transport:     tr,
			CheckRedirect: checkRedirect,
		},
		sseHTTP: &http.Client{
			Timeout:       0, // streaming SSE controlled via ctx
			Transport:     sseTr,
			CheckRedirect: checkRedirect,
		},
	}
	if store != nil && cookieName != "" {
		if saved, err := store.Load(canon); err == nil && len(saved) > 0 {
			c.cookie = saved
		}
	}
	return c, nil
}

// Origin returns the canonical paired Hub origin.
func (c *HubClient) Origin() string {
	if c == nil {
		return ""
	}
	return c.origin
}

// HasSession reports whether a session cookie is currently loaded.
func (c *HubClient) HasSession() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	has := len(c.cookie) > 0
	c.mu.RUnlock()
	return has
}

// ClearSession wipes the in-memory cookie and CSRF token and removes the persisted session.
func (c *HubClient) ClearSession() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.cookie)
	c.cookie = nil
	c.csrf = ""
	c.mu.Unlock()
	if c.store != nil {
		_ = c.store.Clear()
	}
}

// Close wipes in-memory session bytes and closes idle HTTP connections.
func (c *HubClient) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.cookie)
	c.cookie = nil
	c.csrf = ""
	c.mu.Unlock()
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
	if c.sseHTTP != nil {
		c.sseHTTP.CloseIdleConnections()
	}
}

func (c *HubClient) setCookieBytes(val []byte) {
	if c.cookieName == "" || !isSafeCookieBytes(val) {
		return
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	c.mu.Lock()
	clear(c.cookie)
	c.cookie = cp
	c.mu.Unlock()
	if c.store != nil {
		_ = c.store.Save(c.origin, cp)
	}
}

func (c *HubClient) applyHeaders(req *http.Request, includeCSRF bool) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Origin", c.origin)
	req.Header.Set("Accept", "application/json")

	c.mu.RLock()
	if c.cookieName != "" && len(c.cookie) > 0 {
		// Build cookie header without logging; net/http requires string header value.
		hdr := make([]byte, 0, len(c.cookieName)+1+len(c.cookie))
		hdr = append(hdr, c.cookieName...)
		hdr = append(hdr, '=')
		hdr = append(hdr, c.cookie...)
		req.Header.Set("Cookie", string(hdr))
		clear(hdr)
	}
	if includeCSRF && c.csrf != "" {
		req.Header.Set("X-Mixtape-CSRF", c.csrf)
	}
	c.mu.RUnlock()
}

func (c *HubClient) captureResponseHeaders(resp *http.Response) {
	if resp == nil {
		return
	}
	hdrCSRF := strings.TrimSpace(resp.Header.Get("X-Mixtape-CSRF"))
	if hdrCSRF != "" {
		c.mu.Lock()
		c.csrf = hdrCSRF
		c.mu.Unlock()
	}
	if c.cookieName == "" {
		return
	}
	for _, rawSetCookie := range resp.Header.Values("Set-Cookie") {
		if val, ok := extractSessionCookieBytes(rawSetCookie, c.cookieName); ok {
			c.setCookieBytes(val)
			clear(val)
			if hdrCSRF == "" {
				c.mu.Lock()
				c.csrf = ""
				c.mu.Unlock()
			}
		}
	}
}

func extractSessionCookieBytes(setCookieHeader, cookieName string) ([]byte, bool) {
	if cookieName == "" {
		return nil, false
	}
	raw := []byte(setCookieHeader)
	defer clear(raw)
	prefix := []byte(cookieName + "=")
	if !bytes.HasPrefix(raw, prefix) {
		return nil, false
	}
	rest := raw[len(prefix):]
	if semi := bytes.IndexByte(rest, ';'); semi >= 0 {
		rest = rest[:semi]
	}
	rest = bytes.TrimSpace(rest)
	if len(rest) == 0 || !isSafeCookieBytes(rest) {
		return nil, false
	}
	out := make([]byte, len(rest))
	copy(out, rest)
	return out, true
}

// FetchScreen fetches a live declarative coreui.Screen from GET /api/ui/screen.
func (c *HubClient) FetchScreen(ctx context.Context, route string) (coreui.Screen, error) {
	norm, ok := coreui.NormalizeRoute(route)
	if !ok {
		norm = "/"
	}
	pathPart := norm
	extraQ := url.Values{}
	if idx := strings.IndexByte(norm, '?'); idx >= 0 {
		pathPart = norm[:idx]
		rawQ := norm[idx+1:]
		if hIdx := strings.IndexByte(rawQ, '#'); hIdx >= 0 {
			rawQ = rawQ[:hIdx]
		}
		if parsed, err := url.ParseQuery(rawQ); err == nil {
			extraQ = parsed
		}
	} else if hIdx := strings.IndexByte(pathPart, '#'); hIdx >= 0 {
		pathPart = pathPart[:hIdx]
	}

	q := url.Values{}
	for k, vals := range extraQ {
		if k == "" || strings.EqualFold(k, "path") {
			continue
		}
		for _, v := range vals {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				q.Add(k, trimmed)
			}
		}
	}
	q.Set("path", pathPart)

	endpoint := c.origin + "/api/ui/screen?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return coreui.Screen{}, err
	}
	c.applyHeaders(req, false)

	resp, err := c.http.Do(req)
	if err != nil {
		return coreui.Screen{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return coreui.Screen{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return coreui.Screen{}, ErrSignInRequired
	}
	if resp.StatusCode != http.StatusOK {
		return coreui.Screen{}, parseHubError(resp.StatusCode, body)
	}
	var scr coreui.Screen
	if err := json.Unmarshal(body, &scr); err != nil {
		return coreui.Screen{}, fmt.Errorf("parse screen JSON: %w", err)
	}
	return scr, nil
}

// FetchCSRF retrieves a fresh masked CSRF token and AuthState from GET /api/ui/csrf.
func (c *HubClient) FetchCSRF(ctx context.Context) (string, coreui.AuthState, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/ui/csrf", nil)
	if err != nil {
		return "", coreui.AuthState{}, err
	}
	c.applyHeaders(req, false)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", coreui.AuthState{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return "", coreui.AuthState{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return "", coreui.AuthState{}, ErrSignInRequired
	}
	if resp.StatusCode != http.StatusOK {
		return "", coreui.AuthState{}, parseHubError(resp.StatusCode, body)
	}
	var out struct {
		CSRF string           `json:"csrf"`
		Auth coreui.AuthState `json:"auth"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", coreui.AuthState{}, err
	}
	if out.CSRF != "" {
		c.mu.Lock()
		c.csrf = out.CSRF
		c.mu.Unlock()
	}
	return out.CSRF, out.Auth, nil
}

func (c *HubClient) ensureCSRF(ctx context.Context) error {
	c.mu.RLock()
	has := c.csrf != ""
	c.mu.RUnlock()
	if has {
		return nil
	}
	_, _, err := c.FetchCSRF(ctx)
	return err
}

// PostAction executes a UI mutation against POST /api/ui/action with CSRF protection.
// Returns *PasskeyRequiredError on 403 passkey_required and ErrSignInRequired on 401.
func (c *HubClient) PostAction(ctx context.Context, act ActionRequest) (ActionResult, error) {
	if err := c.ensureCSRF(ctx); err != nil {
		return ActionResult{}, err
	}
	res, retryCSRF, err := c.postActionOnce(ctx, act)
	if retryCSRF {
		if _, _, csrfErr := c.FetchCSRF(ctx); csrfErr != nil {
			return ActionResult{}, csrfErr
		}
		res, _, err = c.postActionOnce(ctx, act)
	}
	return res, err
}

func (c *HubClient) postActionOnce(ctx context.Context, act ActionRequest) (ActionResult, bool, error) {
	bodyBytes, err := marshalActionRequestBytes(act)
	if err != nil {
		return ActionResult{}, false, err
	}
	defer clear(bodyBytes)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/api/ui/action", bytes.NewReader(bodyBytes))
	if err != nil {
		return ActionResult{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, true)

	resp, err := c.http.Do(req)
	if err != nil {
		return ActionResult{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return ActionResult{}, false, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ActionResult{}, false, ErrSignInRequired
	}
	if resp.StatusCode == http.StatusForbidden {
		var errBody struct {
			Error         string `json:"error"`
			Action        string `json:"action"`
			Summary       string `json:"summary"`
			Message       string `json:"message"`
			FreshTap      bool   `json:"fresh_tap"`
			SendReviewURL string `json:"send_review_url"`
			StartURL      string `json:"start_url"`
			FinishURL     string `json:"finish_url"`
		}
		if json.Unmarshal(raw, &errBody) == nil {
			switch errBody.Error {
			case "invalid_csrf":
				return ActionResult{}, true, errors.New("invalid_csrf")
			case "delegation_required":
				return ActionResult{}, false, &DelegationRequiredError{
					Message:   errBody.Message,
					StartURL:  errBody.StartURL,
					FinishURL: errBody.FinishURL,
				}
			case "passkey_required":
				var safeReviewURL string
				if strings.TrimSpace(errBody.SendReviewURL) != "" {
					validated, vErr := c.validateSameOriginSendReviewURL(errBody.SendReviewURL)
					if vErr != nil {
						return ActionResult{}, false, vErr
					}
					safeReviewURL = validated
				}
				return ActionResult{}, false, &PasskeyRequiredError{
					Action:        errBody.Action,
					Summary:       errBody.Summary,
					Message:       errBody.Message,
					FreshTap:      errBody.FreshTap,
					SendReviewURL: safeReviewURL,
				}
			}
		}
		return ActionResult{}, false, parseHubError(resp.StatusCode, raw)
	}
	if resp.StatusCode != http.StatusOK {
		return ActionResult{}, false, parseHubError(resp.StatusCode, raw)
	}
	var out ActionResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return ActionResult{}, false, fmt.Errorf("parse action response: %w", err)
	}
	return out, false, nil
}

// marshalActionRequestBytes encodes ActionRequest into a zeroable []byte buffer,
// splicing SecretField: SecretBytes directly without converting SecretBytes into a Go string.
func marshalActionRequestBytes(act ActionRequest) ([]byte, error) {
	if act.SecretField == "" || len(act.SecretBytes) == 0 {
		return json.Marshal(act)
	}
	payloadMap := make(map[string]json.RawMessage, len(act.Payload)+1)
	for k, v := range act.Payload {
		enc, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		payloadMap[k] = enc
	}
	secJSON := marshalJSONStringBytes(act.SecretBytes)
	defer clear(secJSON)
	payloadMap[act.SecretField] = json.RawMessage(secJSON)

	wire := struct {
		Action  string                     `json:"action"`
		Target  string                     `json:"target,omitempty"`
		Grant   string                     `json:"grant,omitempty"`
		Payload map[string]json.RawMessage `json:"payload,omitempty"`
	}{
		Action:  act.Action,
		Target:  act.Target,
		Grant:   act.Grant,
		Payload: payloadMap,
	}
	return json.Marshal(wire)
}

func marshalJSONStringBytes(b []byte) []byte {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 0, len(b)+8)
	out = append(out, '"')
	for _, c := range b {
		switch c {
		case '"':
			out = append(out, '\\', '"')
		case '\\':
			out = append(out, '\\', '\\')
		case '\b':
			out = append(out, '\\', 'b')
		case '\f':
			out = append(out, '\\', 'f')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			if c < 0x20 {
				out = append(out, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
			} else {
				out = append(out, c)
			}
		}
	}
	out = append(out, '"')
	return out
}

// postOwnerJSON sends an authenticated JSON POST with CSRF protection, refreshing a stale
// CSRF token once if the Hub rejects the request before consuming flow state.
func (c *HubClient) postOwnerJSON(ctx context.Context, path string, payload any) ([]byte, error) {
	if err := c.ensureCSRF(ctx); err != nil {
		return nil, err
	}
	raw, retryCSRF, err := c.postJSONOnce(ctx, path, payload, true)
	if retryCSRF {
		if _, _, csrfErr := c.FetchCSRF(ctx); csrfErr != nil {
			return nil, csrfErr
		}
		raw, _, err = c.postJSONOnce(ctx, path, payload, true)
	}
	return raw, err
}

func (c *HubClient) postJSONOnce(ctx context.Context, path string, payload any, withCSRF bool) ([]byte, bool, error) {
	var body []byte
	var err error
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, false, err
		}
		defer clear(body)
	} else {
		body = []byte("{}")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, withCSRF)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer closeBody(resp.Body)
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, false, ErrSignInRequired
	}
	if resp.StatusCode == http.StatusForbidden && withCSRF {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil {
			e := strings.TrimSpace(errBody.Error)
			if e == "invalid_csrf" || strings.Contains(e, "Your session ended") || strings.Contains(e, "Sign in to add another passkey.") {
				return nil, true, parseHubError(resp.StatusCode, raw)
			}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, parseHubError(resp.StatusCode, raw)
	}
	return raw, false, nil
}

// StartConfirm begins a direct WebAuthn confirmation ceremony via POST /auth/confirm/start.
// Returns either an immediate Grant (when within verification window and !fresh_tap) or
// a Flow and WebAuthn GetOptions challenge.
func (c *HubClient) StartConfirm(ctx context.Context, action string) (ConfirmStart, error) {
	if strings.TrimSpace(action) == "" {
		action = "unlock_edit"
	}
	raw, err := c.postOwnerJSON(ctx, "/auth/confirm/start", map[string]string{"action": action})
	if err != nil {
		return ConfirmStart{}, err
	}
	var parsed struct {
		Grant   string `json:"grant"`
		Flow    string `json:"flow"`
		Options struct {
			PublicKey PasskeyGetOptions `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ConfirmStart{}, fmt.Errorf("parse confirm start response: %w", err)
	}
	if grant := strings.TrimSpace(parsed.Grant); grant != "" {
		return ConfirmStart{Grant: grant}, nil
	}
	if strings.TrimSpace(parsed.Flow) == "" || strings.TrimSpace(parsed.Options.PublicKey.Challenge) == "" {
		return ConfirmStart{}, errors.New("hub returned incomplete passkey confirmation options")
	}
	return ConfirmStart{
		Flow:    strings.TrimSpace(parsed.Flow),
		Options: parsed.Options.PublicKey,
	}, nil
}

// FinishConfirm completes a direct WebAuthn confirmation ceremony via POST /auth/confirm/finish
// and returns the minted single-use grant.
func (c *HubClient) FinishConfirm(ctx context.Context, flow string, cred PasskeyGetResponse) (string, error) {
	raw, err := c.postOwnerJSON(ctx, "/auth/confirm/finish", struct {
		Flow       string                      `json:"flow"`
		Credential WebAuthnPublicKeyCredential `json:"credential"`
	}{
		Flow:       strings.TrimSpace(flow),
		Credential: cred.ToPublicKeyCredential(),
	})
	if err != nil {
		return "", err
	}
	var parsed struct {
		Grant string `json:"grant"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse confirm finish response: %w", err)
	}
	grant := strings.TrimSpace(parsed.Grant)
	if grant == "" {
		return "", errors.New("hub did not return a confirmation grant")
	}
	return grant, nil
}

// StartSignIn begins a direct WebAuthn sign-in ceremony via POST /auth/signin/start.
func (c *HubClient) StartSignIn(ctx context.Context, nextPath string) (SignInStart, error) {
	if !coreui.IsSafeRoute(nextPath) {
		nextPath = "/"
	}
	raw, _, err := c.postJSONOnce(ctx, "/auth/signin/start", map[string]string{"next": nextPath}, false)
	if err != nil {
		return SignInStart{}, err
	}
	var parsed struct {
		Flow    string `json:"flow"`
		Options struct {
			PublicKey PasskeyGetOptions `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return SignInStart{}, fmt.Errorf("parse sign-in start response: %w", err)
	}
	if strings.TrimSpace(parsed.Flow) == "" || strings.TrimSpace(parsed.Options.PublicKey.Challenge) == "" {
		return SignInStart{}, errors.New("hub returned incomplete passkey sign-in options")
	}
	return SignInStart{
		Flow:    strings.TrimSpace(parsed.Flow),
		Options: parsed.Options.PublicKey,
	}, nil
}

// FinishSignIn completes a direct WebAuthn sign-in ceremony via POST /auth/signin/finish,
// persisting the Set-Cookie session in HubClient and returning the validated next route.
func (c *HubClient) FinishSignIn(ctx context.Context, flow string, cred PasskeyGetResponse) (string, error) {
	raw, _, err := c.postJSONOnce(ctx, "/auth/signin/finish", struct {
		Flow       string                      `json:"flow"`
		Credential WebAuthnPublicKeyCredential `json:"credential"`
	}{
		Flow:       strings.TrimSpace(flow),
		Credential: cred.ToPublicKeyCredential(),
	}, false)
	if err != nil {
		return "", err
	}
	var parsed struct {
		Next string `json:"next"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse sign-in finish response: %w", err)
	}
	if coreui.IsSafeRoute(parsed.Next) {
		return parsed.Next, nil
	}
	return "/", nil
}

// StartEnrol begins a direct WebAuthn passkey enrollment ceremony via POST /auth/enrol/start.
func (c *HubClient) StartEnrol(ctx context.Context, grant, name string) (EnrolStart, error) {
	raw, err := c.postOwnerJSON(ctx, "/auth/enrol/start", struct {
		Name  string `json:"name"`
		Grant string `json:"grant"`
	}{
		Name:  strings.TrimSpace(name),
		Grant: strings.TrimSpace(grant),
	})
	if err != nil {
		return EnrolStart{}, err
	}
	var parsed struct {
		Flow    string `json:"flow"`
		Options struct {
			PublicKey PasskeyCreateOptions `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return EnrolStart{}, fmt.Errorf("parse enrol start response: %w", err)
	}
	if strings.TrimSpace(parsed.Flow) == "" || strings.TrimSpace(parsed.Options.PublicKey.Challenge) == "" {
		return EnrolStart{}, errors.New("hub returned incomplete passkey enrollment options")
	}
	return EnrolStart{
		Flow:    strings.TrimSpace(parsed.Flow),
		Options: parsed.Options.PublicKey,
	}, nil
}

// FinishEnrol completes a direct WebAuthn passkey enrollment via POST /auth/enrol/finish.
func (c *HubClient) FinishEnrol(ctx context.Context, flow string, cred PasskeyCreateResponse) error {
	_, err := c.postOwnerJSON(ctx, "/auth/enrol/finish", struct {
		Flow       string                     `json:"flow"`
		Credential WebAuthnRegisterCredential `json:"credential"`
	}{
		Flow:       strings.TrimSpace(flow),
		Credential: cred.ToRegisterCredential(),
	})
	return err
}

// StartDelegation begins a background-sync delegation ceremony via POST /delegation/start.
func (c *HubClient) StartDelegation(ctx context.Context) (DelegationStart, error) {
	raw, err := c.postOwnerJSON(ctx, "/delegation/start", map[string]any{})
	if err != nil {
		return DelegationStart{}, err
	}
	var parsed struct {
		Flow             string                        `json:"flow"`
		Pending          string                        `json:"pending"`
		Challenge        string                        `json:"challenge"`
		RPID             string                        `json:"rpId"`
		AllowCredentials []PasskeyCredentialDescriptor `json:"allowCredentials"`
		UserVerification string                        `json:"userVerification"`
		Timeout          *uint64                       `json:"timeout"`
		ExpiresAt        uint64                        `json:"expires_at"`
		Options          *struct {
			PublicKey PasskeyGetOptions `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return DelegationStart{}, fmt.Errorf("parse delegation start response: %w", err)
	}
	flow := strings.TrimSpace(parsed.Pending)
	if flow == "" {
		flow = strings.TrimSpace(parsed.Flow)
	}
	opts := PasskeyGetOptions{
		Challenge:        parsed.Challenge,
		RPID:             parsed.RPID,
		AllowCredentials: parsed.AllowCredentials,
		UserVerification: parsed.UserVerification,
		Timeout:          parsed.Timeout,
	}
	if strings.TrimSpace(opts.Challenge) == "" && parsed.Options != nil {
		opts = parsed.Options.PublicKey
	}
	if flow == "" || strings.TrimSpace(opts.Challenge) == "" {
		return DelegationStart{}, errors.New("hub returned incomplete sync delegation options")
	}
	return DelegationStart{
		Flow:      flow,
		Pending:   flow,
		Options:   opts,
		ExpiresAt: parsed.ExpiresAt,
	}, nil
}

// FinishDelegation activates background-sync delegation via POST /delegation/finish
// using the snake_case internal/crypto.Assertion wire format.
func (c *HubClient) FinishDelegation(ctx context.Context, flow string, assertion mcrypto.Assertion) error {
	f := strings.TrimSpace(flow)
	_, err := c.postOwnerJSON(ctx, "/delegation/finish", struct {
		Flow       string            `json:"flow"`
		Pending    string            `json:"pending"`
		Credential mcrypto.Assertion `json:"credential"`
	}{
		Flow:       f,
		Pending:    f,
		Credential: assertion,
	})
	return err
}

// ValidateSendReviewID validates a pending Send Update review token fail-closed,
// rejecting empty values, path traversal, slashes, query/fragment delimiters,
// percent-encoding, control characters, and non-token characters.
func ValidateSendReviewID(raw string) (string, error) {
	if raw == "" || hasASCIIControl(raw) {
		return "", errors.New("hub returned invalid send review token")
	}
	if strings.ContainsAny(raw, " \t/%?#\\.:") || strings.Contains(raw, "..") {
		return "", errors.New("hub returned invalid send review token")
	}
	if !isSafeApproveToken(raw) {
		return "", errors.New("hub returned invalid send review token")
	}
	return raw, nil
}

// ExtractSendReviewID strictly parses a Hub relative review path of the form
// "/send/review/<safe-token>", rejecting cross-origin URLs, path traversal,
// extra slashes, query strings, fragments, percent-encoding, or malformed tokens.
func ExtractSendReviewID(raw string) (string, error) {
	if raw == "" || hasASCIIControl(raw) {
		return "", errors.New("hub returned unsafe send review path")
	}
	if strings.ContainsAny(raw, " \t%?#\\") {
		return "", errors.New("hub returned unsafe send review path")
	}
	const prefix = "/send/review/"
	if !strings.HasPrefix(raw, prefix) {
		return "", errors.New("hub send review path is not allowlisted")
	}
	id := strings.TrimPrefix(raw, prefix)
	return ValidateSendReviewID(id)
}

// StartSend starts or resumes a Send Update ceremony via POST /send/start.
func (c *HubClient) StartSend(ctx context.Context, nextPath, backPath, pending string) (SendStart, error) {
	if nextPath != "" && !coreui.IsSafeRoute(nextPath) {
		nextPath = "/settings"
	}
	if backPath != "" && !coreui.IsSafeRoute(backPath) {
		backPath = "/settings"
	}
	cleanPending := ""
	if pending != "" {
		validID, err := ValidateSendReviewID(pending)
		if err != nil {
			return SendStart{}, err
		}
		cleanPending = validID
	}
	raw, err := c.postOwnerJSON(ctx, "/send/start", struct {
		Next    string `json:"next,omitempty"`
		Back    string `json:"back,omitempty"`
		Pending string `json:"pending,omitempty"`
	}{
		Next:    nextPath,
		Back:    backPath,
		Pending: cleanPending,
	})
	if err != nil {
		return SendStart{}, err
	}
	var parsed struct {
		Nothing          bool                          `json:"nothing"`
		Message          string                        `json:"message"`
		Review           string                        `json:"review"`
		ID               string                        `json:"id"`
		Pending          string                        `json:"pending"`
		Number           uint64                        `json:"number"`
		Code             string                        `json:"code"`
		Challenge        string                        `json:"challenge"`
		RPID             string                        `json:"rpId"`
		AllowCredentials []PasskeyCredentialDescriptor `json:"allowCredentials"`
		UserVerification string                        `json:"userVerification"`
		Timeout          *uint64                       `json:"timeout"`
		Summary          string                        `json:"summary"`
		Note             string                        `json:"note"`
		Next             string                        `json:"next"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return SendStart{}, fmt.Errorf("parse send start response: %w", err)
	}
	safeNext := ""
	if coreui.IsSafeRoute(parsed.Next) {
		safeNext = parsed.Next
	}
	if parsed.Nothing {
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = "Your machines already have everything."
		}
		return SendStart{
			Nothing: true,
			Message: msg,
			Note:    strings.TrimSpace(parsed.Note),
			Next:    safeNext,
		}, nil
	}
	if parsed.Review != "" {
		reviewID, err := ExtractSendReviewID(parsed.Review)
		if err != nil {
			return SendStart{}, err
		}
		return SendStart{
			Review:   "/send/review/" + reviewID,
			ReviewID: reviewID,
			Pending:  reviewID,
		}, nil
	}
	pendID := strings.TrimSpace(parsed.Pending)
	if pendID == "" {
		pendID = strings.TrimSpace(parsed.ID)
	}
	validPend, err := ValidateSendReviewID(pendID)
	if err != nil {
		return SendStart{}, errors.New("hub returned incomplete send update token")
	}
	challenge := strings.TrimSpace(parsed.Challenge)
	if challenge == "" {
		return SendStart{}, errors.New("hub returned incomplete send update challenge")
	}
	code := strings.TrimSpace(parsed.Code)
	if code == "" {
		if decoded, decErr := mcrypto.DecodeBase64URL(challenge); decErr == nil && len(decoded) >= 4 {
			code = fmt.Sprintf("%x", decoded[:4])
		}
	}
	return SendStart{
		Pending: validPend,
		Number:  parsed.Number,
		Code:    code,
		Summary: strings.TrimSpace(parsed.Summary),
		Note:    strings.TrimSpace(parsed.Note),
		Next:    safeNext,
		Options: PasskeyGetOptions{
			Challenge:        challenge,
			RPID:             strings.TrimSpace(parsed.RPID),
			AllowCredentials: parsed.AllowCredentials,
			UserVerification: strings.TrimSpace(parsed.UserVerification),
			Timeout:          parsed.Timeout,
		},
	}, nil
}

// FetchSendReview retrieves the structured pending update review via
// GET /api/ui/send/review/{id}, marking the review as shown on the Hub.
func (c *HubClient) FetchSendReview(ctx context.Context, id string) (SendReviewPayload, error) {
	safeID, err := ValidateSendReviewID(id)
	if err != nil {
		return SendReviewPayload{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/ui/send/review/"+safeID, nil)
	if err != nil {
		return SendReviewPayload{}, err
	}
	c.applyHeaders(req, false)

	resp, err := c.http.Do(req)
	if err != nil {
		return SendReviewPayload{}, err
	}
	defer closeBody(resp.Body)
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return SendReviewPayload{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return SendReviewPayload{}, ErrSignInRequired
	}
	if resp.StatusCode != http.StatusOK {
		return SendReviewPayload{}, parseHubError(resp.StatusCode, raw)
	}
	var payload SendReviewPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return SendReviewPayload{}, fmt.Errorf("parse send review JSON: %w", err)
	}
	if strings.TrimSpace(payload.ID) == "" {
		payload.ID = safeID
	} else {
		validID, vErr := ValidateSendReviewID(payload.ID)
		if vErr != nil {
			return SendReviewPayload{}, vErr
		}
		payload.ID = validID
	}
	return payload, nil
}

// FinishSend completes a signed Send Update ceremony via POST /send/finish
// using the snake_case internal/crypto.Assertion wire format.
func (c *HubClient) FinishSend(ctx context.Context, pending, nextPath string, assertion mcrypto.Assertion) (SendFinishResult, error) {
	safeID, err := ValidateSendReviewID(pending)
	if err != nil {
		return SendFinishResult{}, err
	}
	if nextPath != "" && !coreui.IsSafeRoute(nextPath) {
		nextPath = "/settings"
	}
	raw, err := c.postOwnerJSON(ctx, "/send/finish", struct {
		ID         string            `json:"id"`
		Pending    string            `json:"pending"`
		Next       string            `json:"next,omitempty"`
		Credential mcrypto.Assertion `json:"credential"`
	}{
		ID:         safeID,
		Pending:    safeID,
		Next:       nextPath,
		Credential: assertion,
	})
	if err != nil {
		return SendFinishResult{}, err
	}
	var parsed struct {
		OK     bool   `json:"ok"`
		Number uint64 `json:"number"`
		Next   string `json:"next"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return SendFinishResult{}, fmt.Errorf("parse send finish response: %w", err)
	}
	safeNext := ""
	if coreui.IsSafeRoute(parsed.Next) {
		safeNext = parsed.Next
	}
	return SendFinishResult{
		OK:     parsed.OK,
		Number: parsed.Number,
		Next:   safeNext,
	}, nil
}

// StartAppSignIn begins a browser passkey sign-in hand-off via POST /auth/app/start.
// Strictly validates that the returned approve URL is on the paired Hub origin.
func (c *HubClient) StartAppSignIn(ctx context.Context, nextPath string) (AppHandoff, error) {
	if !coreui.IsSafeRoute(nextPath) {
		nextPath = "/"
	}
	body, err := json.Marshal(map[string]string{"next": nextPath})
	if err != nil {
		return AppHandoff{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/auth/app/start", bytes.NewReader(body))
	if err != nil {
		return AppHandoff{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, false)

	resp, err := c.http.Do(req)
	if err != nil {
		return AppHandoff{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return AppHandoff{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return AppHandoff{}, parseHubError(resp.StatusCode, raw)
	}
	var parsed struct {
		Poll    string `json:"poll"`
		Approve string `json:"approve"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return AppHandoff{}, err
	}
	approveURL, err := c.validateSameOriginApproveURL(parsed.Approve, "/auth/app/approve/")
	if err != nil {
		return AppHandoff{}, err
	}
	return AppHandoff{
		Poll:       parsed.Poll,
		ApproveURL: approveURL,
		Code:       parsed.Code,
	}, nil
}

// PollAppSignIn polls POST /auth/app/poll. Returns (approved=true, next, nil) when
// approved (and persists the newly set __Host-mixtape cookie), (false, "", nil) while
// waiting, or ErrHandoffExpired on HTTP 410.
func (c *HubClient) PollAppSignIn(ctx context.Context, poll string) (approved bool, next string, err error) {
	body, err := json.Marshal(map[string]string{"poll": poll})
	if err != nil {
		return false, "", err
	}
	defer clear(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/auth/app/poll", bytes.NewReader(body))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, false)

	resp, err := c.http.Do(req)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return false, "", err
	}
	if resp.StatusCode == http.StatusGone {
		return false, "", ErrHandoffExpired
	}
	if resp.StatusCode != http.StatusOK {
		return false, "", parseHubError(resp.StatusCode, raw)
	}
	var parsed struct {
		Waiting bool   `json:"waiting"`
		Next    string `json:"next"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, "", err
	}
	if parsed.Waiting {
		return false, "", nil
	}
	return true, parsed.Next, nil
}

// StartAppConfirm starts a passkey confirmation / edit-unlock hand-off via
// POST /auth/app/confirm/start. If the session is already within its verified
// window (and action doesn't require fresh tap), Grant is returned immediately.
func (c *HubClient) StartAppConfirm(ctx context.Context, action string) (AppConfirmStart, error) {
	if err := c.ensureCSRF(ctx); err != nil {
		return AppConfirmStart{}, err
	}
	if strings.TrimSpace(action) == "" {
		action = "unlock_edit"
	}
	body, err := json.Marshal(map[string]string{"action": action})
	if err != nil {
		return AppConfirmStart{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/auth/app/confirm/start", bytes.NewReader(body))
	if err != nil {
		return AppConfirmStart{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, true)

	resp, err := c.http.Do(req)
	if err != nil {
		return AppConfirmStart{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return AppConfirmStart{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return AppConfirmStart{}, ErrSignInRequired
	}
	if resp.StatusCode != http.StatusOK {
		return AppConfirmStart{}, parseHubError(resp.StatusCode, raw)
	}
	var parsed struct {
		Grant   string `json:"grant"`
		Poll    string `json:"poll"`
		Approve string `json:"approve"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return AppConfirmStart{}, err
	}
	if grant := strings.TrimSpace(parsed.Grant); grant != "" {
		return AppConfirmStart{Grant: grant}, nil
	}
	approveURL, err := c.validateSameOriginApproveURL(parsed.Approve, "/auth/app/confirm/")
	if err != nil {
		return AppConfirmStart{}, err
	}
	return AppConfirmStart{
		Poll:       parsed.Poll,
		ApproveURL: approveURL,
		Code:       parsed.Code,
	}, nil
}

// PollAppConfirm polls POST /auth/app/confirm/poll for a passkey grant.
func (c *HubClient) PollAppConfirm(ctx context.Context, poll string) (approved bool, grant string, err error) {
	if err := c.ensureCSRF(ctx); err != nil {
		return false, "", err
	}
	body, err := json.Marshal(map[string]string{"poll": poll})
	if err != nil {
		return false, "", err
	}
	defer clear(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/auth/app/confirm/poll", bytes.NewReader(body))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyHeaders(req, true)

	resp, err := c.http.Do(req)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	c.captureResponseHeaders(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubJSONBytes))
	if err != nil {
		return false, "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return false, "", ErrSignInRequired
	}
	if resp.StatusCode == http.StatusGone {
		return false, "", ErrHandoffExpired
	}
	if resp.StatusCode != http.StatusOK {
		return false, "", parseHubError(resp.StatusCode, raw)
	}
	var parsed struct {
		Waiting bool   `json:"waiting"`
		Grant   string `json:"grant"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, "", err
	}
	if parsed.Waiting {
		return false, "", nil
	}
	return true, parsed.Grant, nil
}

func (c *HubClient) validateSameOriginApproveURL(raw, requiredPrefix string) (string, error) {
	rawTrimmed := strings.TrimSpace(raw)
	safe, ok := ValidateExternalURL(rawTrimmed)
	if !ok {
		return "", fmt.Errorf("hub returned unsafe approve URL")
	}
	if strings.Contains(rawTrimmed, "%") || strings.Contains(rawTrimmed, "#") {
		return "", fmt.Errorf("hub approve URL contains disallowed encoding or fragment")
	}
	u, err := url.Parse(safe)
	if err != nil || !policy.OnHub(u, c.origin) {
		return "", fmt.Errorf("hub approve URL does not match paired hub origin")
	}
	if u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("hub approve URL contains disallowed path encoding, query, or fragment")
	}
	if policy.IsUntrustedArtifactPath(u.Path) {
		return "", fmt.Errorf("hub approve URL targets untrusted artifact path")
	}
	if !strings.HasPrefix(u.Path, requiredPrefix) {
		return "", fmt.Errorf("hub approve URL does not match required prefix")
	}
	suffix := strings.TrimPrefix(u.Path, requiredPrefix)
	if !isSafeApproveToken(suffix) {
		return "", fmt.Errorf("hub approve URL token is invalid")
	}
	return safe, nil
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func (c *HubClient) validateSameOriginSendReviewURL(raw string) (string, error) {
	if hasASCIIControl(raw) {
		return "", fmt.Errorf("hub send review URL contains disallowed control characters")
	}
	rawTrimmed := strings.TrimSpace(raw)
	safe, ok := ValidateExternalURL(rawTrimmed)
	if !ok {
		return "", fmt.Errorf("hub returned unsafe send review URL")
	}
	if strings.Contains(rawTrimmed, "%") {
		return "", fmt.Errorf("hub send review URL contains disallowed encoding")
	}
	u, err := url.Parse(safe)
	if err != nil || !policy.OnHub(u, c.origin) {
		return "", fmt.Errorf("hub send review URL does not match paired hub origin")
	}
	if u.RawPath != "" || u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("hub send review URL contains disallowed path encoding or query")
	}
	if policy.IsUntrustedArtifactPath(u.Path) {
		return "", fmt.Errorf("hub send review URL targets untrusted artifact path")
	}
	switch {
	case u.Path == "/settings":
		if u.Fragment != "" && !isSafeFragmentToken(u.Fragment) {
			return "", fmt.Errorf("hub send review URL fragment is invalid")
		}
	case strings.HasPrefix(u.Path, "/send/review/"):
		suffix := strings.TrimPrefix(u.Path, "/send/review/")
		if !isSafeApproveToken(suffix) || u.Fragment != "" {
			return "", fmt.Errorf("hub send review URL token is invalid")
		}
	default:
		return "", fmt.Errorf("hub send review URL path is not allowlisted")
	}
	return safe, nil
}

func isSafeFragmentToken(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlphaNum := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func isSafeApproveToken(s string) bool {
	if len(s) < 8 || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlphaNum := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

// StreamEvents subscribes to GET /ui/events SSE with exponential backoff and
// invokes onEvent(gen) whenever the Hub bumps its state generation.
func (c *HubClient) StreamEvents(ctx context.Context, onEvent func(gen int64)) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		healthy := c.streamEventsOnce(ctx, onEvent)
		if ctx.Err() != nil {
			return
		}
		if healthy {
			backoff = time.Second
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *HubClient) streamEventsOnce(ctx context.Context, onEvent func(gen int64)) bool {
	if !c.HasSession() {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/ui/events", nil)
	if err != nil {
		return false
	}
	c.applyHeaders(req, false)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.sseHTTP.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}

	healthy := false
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 4096), maxSSELineBytes)
	var eventName string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			eventName = ""
			continue
		}
		if rest, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(rest)
			continue
		}
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			healthy = true
			if eventName == "" || eventName == "state" {
				var payload struct {
					Gen int64 `json:"gen"`
				}
				if json.Unmarshal([]byte(strings.TrimSpace(rest)), &payload) == nil && onEvent != nil {
					onEvent(payload.Gen)
				}
			}
		}
	}
	return healthy
}

func closeBody(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}

func parseHubError(status int, body []byte) error {
	var parsed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		return &hubStatusError{status: status, msg: strings.TrimSpace(parsed.Error)}
	}
	txt := strings.TrimSpace(string(body))
	if txt != "" && len(txt) < 240 {
		return &hubStatusError{status: status, msg: txt}
	}
	return &hubStatusError{status: status, msg: fmt.Sprintf("hub returned HTTP %d", status)}
}
