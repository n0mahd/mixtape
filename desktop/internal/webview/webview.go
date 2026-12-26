// Package webview provides the thin direct native WebView host for mixtape-desktop-ui:
//   - Linux: GTK3 + WebKit2GTK 4.1 (direct CGo binding, zero Wails/Tauri overhead).
//   - macOS: AppKit NSWindow + WKWebView (direct ObjC CGo binding).
//
// The host exits cleanly when its single OS window closes so the kernel immediately
// reclaims 100% of WebKit / WKWebView renderer, network, and GPU process RAM.
package webview

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

// StructuredError may be implemented by OnIPC errors to forward exact error codes and DOMNames.
type StructuredError interface {
	error
	IPCErrorCode() string
	IPCDOMName() string
}

// Config controls the single native WebView window and its security callbacks.
type Config struct {
	Title            string
	WindowMode       policy.WindowMode
	HubOrigin        string
	MainOrigin       string
	LocalOrigin      string
	LocalBase        string
	ArtifactOrigin   string
	ArtifactBase     string
	InitialURL       string
	UserAgent        string
	InitScript       string
	LocalInitScript  string
	BridgeNonce      string
	LocalBridgeNonce string
	Width            int
	Height           int
	MinWidth         int
	MinHeight        int
	NonResizable     bool
	AlwaysOnTop      bool
	DarkMode         bool
	AutoCloseTestMS  int
	CookieDir        string

	// OnIPC handles a top-frame JS bridge request authenticated against the trusted native URL.
	OnIPC func(method, nativeURL string, params json.RawMessage) (any, error)
	// OnOpenExternal routes non-hub origins and external links to the system browser.
	OnOpenExternal func(rawURL string)
	// OnLoadFinished is invoked when a top-level document finishes loading.
	OnLoadFinished func(nativeURL string)
	// OnWindowIdle is invoked when the Hub window enters (true) or exits (false)
	// background Soft Idle / Deep Hibernation.
	OnWindowIdle func(idle bool)
}

const (
	defaultIdleSecs      = 30
	defaultHibernateSecs = 300
	maxScrollRestorePX   = 1_000_000

	// softIdleEnterJS marks the document idle and notifies page scripts to pause non-essential timers.
	softIdleEnterJS = `(function(){try{if(document.documentElement)document.documentElement.dataset.windowIdle="1";window.dispatchEvent(new CustomEvent("mixtape:window-idle",{detail:{idle:true}}));}catch(_){}})();`
	// softIdleExitJS clears the idle marker and notifies page scripts that the window is active again.
	softIdleExitJS = `(function(){try{if(document.documentElement)delete document.documentElement.dataset.windowIdle;window.dispatchEvent(new CustomEvent("mixtape:window-idle",{detail:{idle:false}}));}catch(_){}})();`
	// hibernateCheckJS inspects passkey/unsaved-form state and captures scroll offsets before Stage 2 hibernation.
	// Page URL is NEVER taken from page JS; native hosts pass the trusted WebView URI into Go for origin validation.
	hibernateCheckJS = `(function(){try{var b=Boolean(window.__MIXTAPE_PASSKEY_BUSY__)||(typeof window.__MIXTAPE_HAS_UNSAVED_STATE__==="function"&&Boolean(window.__MIXTAPE_HAS_UNSAVED_STATE__()))||(typeof window.__MIXTAPE_DESKTOP_FORM_DIRTY__==="function"&&Boolean(window.__MIXTAPE_DESKTOP_FORM_DIRTY__()));return JSON.stringify({busy:b,scrollX:Math.round(window.scrollX||0),scrollY:Math.round(window.scrollY||0)});}catch(_){return JSON.stringify({busy:true,scrollX:0,scrollY:0});}})()`
)

func parseNonNegativeSecsEnv(raw string, fallback int) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return fallback
	}
	return v
}

// resolveHibernationTimeouts returns (idleSecs, hibernateSecs) for the given WindowMode.
// Hibernation applies exclusively to policy.ModeHub (returns 0, 0 for ModeMain and ModePasskeyPrompt).
func resolveHibernationTimeouts(mode policy.WindowMode, getenv func(string) string) (int, int) {
	if mode != policy.ModeHub {
		return 0, 0
	}
	if getenv == nil {
		return defaultIdleSecs, defaultHibernateSecs
	}
	idle := parseNonNegativeSecsEnv(getenv("MIXTAPE_IDLE_SECS"), defaultIdleSecs)
	hib := parseNonNegativeSecsEnv(getenv("MIXTAPE_HIBERNATE_SECS"), defaultHibernateSecs)
	return idle, hib
}

// validateHibernateRestoreURL strictly validates a native WebView URL for Stage 2 hibernation
// restore or lastValidURL recording. Requires http(s) without userinfo and cfg.isAllowedTopFrameURL(u)
// (HubOrigin or LocalOrigin+LocalBase in ModeHub; MainOrigin in ModeMain/ModePasskeyPrompt; never ArtifactOrigin).
func validateHibernateRestoreURL(cfg *Config, rawURL string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	clean := strings.TrimSpace(rawURL)
	if clean == "" || strings.ContainsRune(clean, 0) || strings.ContainsRune(clean, '\\') {
		return "", false
	}
	u, err := url.Parse(clean)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", false
	}
	if !cfg.isAllowedTopFrameURL(u) {
		return "", false
	}
	return clean, true
}

// resolveHibernateCheck validates the JSON payload returned by hibernateCheckJS (busy flag and
// scroll offsets only — any URL field from page JS is ignored) and resolves a strictly validated
// restore URL from the trusted native WebView URL, falling back to a validated lastValidURL.
// Returns ok=false when busy is true, JSON is malformed, or neither URL is an allowed http(s) top-frame URL.
func resolveHibernateCheck(cfg *Config, rawJSON, nativeURL, lastValidURL string) (restoreURL string, scrollX, scrollY int, ok bool) {
	var payload struct {
		Busy    bool    `json:"busy"`
		ScrollX float64 `json:"scrollX"`
		ScrollY float64 `json:"scrollY"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawJSON)), &payload); err != nil {
		return "", 0, 0, false
	}
	if payload.Busy {
		return "", 0, 0, false
	}
	clamp := func(v float64) int {
		if v <= 0 {
			return 0
		}
		if v > maxScrollRestorePX {
			return maxScrollRestorePX
		}
		return int(v)
	}
	if valid, vok := validateHibernateRestoreURL(cfg, nativeURL); vok {
		return valid, clamp(payload.ScrollX), clamp(payload.ScrollY), true
	}
	if valid, vok := validateHibernateRestoreURL(cfg, lastValidURL); vok {
		return valid, 0, 0, true
	}
	return "", 0, 0, false
}

func (c *Config) effectiveMode() policy.WindowMode {
	if c == nil || c.WindowMode == "" {
		return policy.ModeHub
	}
	return c.WindowMode
}

func (c *Config) allowedNavOrigin() string {
	if c == nil {
		return ""
	}
	if c.effectiveMode() == policy.ModeHub {
		return c.HubOrigin
	}
	return c.MainOrigin
}

func (c *Config) originPolicy() policy.OriginPolicy {
	if c == nil {
		return policy.OriginPolicy{}
	}
	return policy.OriginPolicy{
		HubOrigin:      c.HubOrigin,
		MainOrigin:     c.MainOrigin,
		LocalOrigin:    c.LocalOrigin,
		LocalBase:      c.LocalBase,
		ArtifactOrigin: c.ArtifactOrigin,
		ArtifactBase:   c.ArtifactBase,
	}
}

func (c *Config) validLocalTarget() (string, string, bool) {
	if c == nil || c.effectiveMode() != policy.ModeHub {
		return "", "", false
	}
	origin, err := policy.ValidateLocalOrigin(c.LocalOrigin)
	if err != nil {
		return "", "", false
	}
	base, err := policy.ValidateLocalBase(c.LocalBase)
	if err != nil {
		return "", "", false
	}
	return origin, base, true
}

func (c *Config) isArtifactURL(u *url.URL) bool {
	if c == nil || u == nil || strings.TrimSpace(c.ArtifactOrigin) == "" {
		return false
	}
	return policy.OnArtifact(u, c.ArtifactOrigin, c.ArtifactBase) || policy.OnHub(u, c.ArtifactOrigin)
}

func (c *Config) isAllowedTopFrameURL(u *url.URL) bool {
	if c == nil || u == nil {
		return false
	}
	if c.isArtifactURL(u) {
		return false
	}
	if strings.EqualFold(u.Scheme, "about") {
		return true
	}
	if c.effectiveMode() == policy.ModeHub {
		return policy.OnHub(u, c.HubOrigin) || policy.OnLocal(u, c.LocalOrigin, c.LocalBase)
	}
	return policy.OnHub(u, c.MainOrigin)
}

type ipcEnvelope struct {
	ID     string          `json:"id"`
	Nonce  string          `json:"nonce"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// verifyNonceOriginBinding enforces that BridgeNonce is accepted ONLY on HubOrigin (non-artifact)
// or MainOrigin, LocalBridgeNonce is accepted ONLY on LocalOrigin + LocalBase (non-artifact),
// and ArtifactOrigin is unconditionally rejected for every nonce.
func verifyNonceOriginBinding(cfg *Config, mode policy.WindowMode, rawURL string, matchedLocal bool) error {
	if strings.ContainsRune(rawURL, 0) || strings.ContainsRune(rawURL, '\\') {
		return fmt.Errorf("%w: invalid characters in webview URL", policy.ErrSecurity)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: invalid webview URL", policy.ErrSecurity)
	}
	if cfg.isArtifactURL(u) {
		return fmt.Errorf("%w: desktop IPC is unconditionally disabled on artifact origin", policy.ErrSecurity)
	}
	if mode != policy.ModeHub {
		if matchedLocal {
			return fmt.Errorf("%w: local bridge nonce is forbidden outside hub mode", policy.ErrSecurity)
		}
		return nil
	}
	if matchedLocal {
		if !policy.OnLocal(u, cfg.LocalOrigin, cfg.LocalBase) {
			return fmt.Errorf("%w: local bridge nonce is bound strictly to local origin and base", policy.ErrSecurity)
		}
		return nil
	}
	if _, err := policy.VerifyIPCOrigin(rawURL, cfg.HubOrigin); err != nil {
		return fmt.Errorf("%w: hub bridge nonce is bound strictly to non-artifact hub origin", policy.ErrSecurity)
	}
	return nil
}

// dispatchIPC verifies the per-window 256-bit bridge nonce in constant time with strict
// dual-nonce origin binding (BridgeNonce -> HubOrigin, LocalBridgeNonce -> LocalOrigin+LocalBase,
// ArtifactOrigin -> unconditionally rejected) and enforces policy.VerifyMethodOriginWithLocal
// fail-closed before dispatching to cfg.OnIPC asynchronously.
// When checkFrameURI is true (macOS WKWebView), both webViewURI and frameURI must pass
// both nonce-origin binding and VerifyMethodOriginWithLocal to eliminate navigation-race mismatches.
func dispatchIPC(cfg *Config, rawMsg, webViewURI, frameURI string, checkFrameURI bool, eval func(string)) {
	if cfg == nil || (cfg.BridgeNonce == "" && cfg.LocalBridgeNonce == "") {
		return
	}
	// Fail closed if caller misconfigured identical nonces for HubOrigin and LocalOrigin.
	if cfg.BridgeNonce != "" && cfg.LocalBridgeNonce != "" &&
		subtle.ConstantTimeCompare([]byte(cfg.BridgeNonce), []byte(cfg.LocalBridgeNonce)) == 1 {
		return
	}

	var env ipcEnvelope
	if err := json.Unmarshal([]byte(rawMsg), &env); err != nil || env.ID == "" || env.Nonce == "" {
		return
	}

	mode := cfg.effectiveMode()
	hubNonceOK := cfg.BridgeNonce != "" && subtle.ConstantTimeCompare([]byte(env.Nonce), []byte(cfg.BridgeNonce)) == 1
	localNonceOK := mode == policy.ModeHub &&
		cfg.LocalBridgeNonce != "" &&
		subtle.ConstantTimeCompare([]byte(env.Nonce), []byte(cfg.LocalBridgeNonce)) == 1
	if !hubNonceOK && !localNonceOK {
		return
	}

	scope := cfg.originPolicy()
	go func(id, method, pageURL, msgFrameURL string, params json.RawMessage, isLocalNonce bool) {
		if err := verifyNonceOriginBinding(cfg, mode, pageURL, isLocalNonce); err != nil {
			eval(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    "security_error",
				"domName": "SecurityError",
			}))
			return
		}
		if err := policy.VerifyMethodOriginWithLocal(mode, method, pageURL, scope); err != nil {
			eval(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    "security_error",
				"domName": "SecurityError",
			}))
			return
		}
		if checkFrameURI {
			if msgFrameURL == "" {
				eval(formatResolveJS(id, false, map[string]string{
					"error":   policy.ErrSecurity.Error() + ": missing frame URL",
					"code":    "security_error",
					"domName": "SecurityError",
				}))
				return
			}
			if err := verifyNonceOriginBinding(cfg, mode, msgFrameURL, isLocalNonce); err != nil {
				eval(formatResolveJS(id, false, map[string]string{
					"error":   err.Error(),
					"code":    "security_error",
					"domName": "SecurityError",
				}))
				return
			}
			if err := policy.VerifyMethodOriginWithLocal(mode, method, msgFrameURL, scope); err != nil {
				eval(formatResolveJS(id, false, map[string]string{
					"error":   err.Error(),
					"code":    "security_error",
					"domName": "SecurityError",
				}))
				return
			}
		}
		if cfg.OnIPC == nil {
			eval(formatResolveJS(id, false, map[string]string{
				"error":   "IPC handler unavailable",
				"code":    "not_allowed",
				"domName": "NotAllowedError",
			}))
			return
		}
		res, err := cfg.OnIPC(method, pageURL, params)
		if err != nil {
			code := "not_allowed"
			domName := "NotAllowedError"
			var se StructuredError
			if errors.As(err, &se) {
				code = se.IPCErrorCode()
				domName = se.IPCDOMName()
			} else if errors.Is(err, policy.ErrSecurity) {
				code = "security_error"
				domName = "SecurityError"
			}
			eval(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    code,
				"domName": domName,
			}))
			return
		}
		eval(formatResolveJS(id, true, res))
	}(env.ID, env.Method, webViewURI, frameURI, env.Params, localNonceOK)
}

func decideNavigation(cfg *Config, uriStr string, isNewWindow bool) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if cfg.isArtifactURL(u) {
		return 0
	}
	if isNewWindow {
		if cfg.effectiveMode() == policy.ModeHub &&
			(policy.IsThisMachine(u, cfg.HubOrigin) || policy.IsLocalThisMachine(u, cfg.LocalOrigin, cfg.LocalBase)) {
			return 2
		}
		if cfg.OnOpenExternal != nil {
			go cfg.OnOpenExternal(uriStr)
		}
		return 0
	}
	if cfg.isAllowedTopFrameURL(u) {
		return 1
	}
	if cfg.OnOpenExternal != nil {
		go cfg.OnOpenExternal(uriStr)
	}
	return 0
}

// WebKitNavigationType constants matching WebKit2GTK 4.1 WebKitNavigationAction.h.
const (
	webkitNavLinkClicked     = 0
	webkitNavFormSubmitted   = 1
	webkitNavBackForward     = 2
	webkitNavReload          = 3
	webkitNavFormResubmitted = 4
	webkitNavOther           = 5
)

// WebKitWebProcessTerminationReason constants matching WebKit2GTK 4.1 WebKitWebView.h.
const (
	webProcessCrashed             = 0
	webProcessExceededMemoryLimit = 1
	webProcessTerminatedByAPI     = 2
)

// decideLinuxNavigationAction handles WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION on Linux.
// WebKit2GTK 4.1 does not expose an is_main_frame predicate on WebKitNavigationPolicyDecision
// or WebKitNavigationAction (only on WebKitResponsePolicyDecision). Non-user-gesture, non-redirect
// OTHER/RELOAD/BACK_FORWARD navigations in ModeHub targeting data:, blob:, or ArtifactOrigin+ArtifactBase
// (subframe artifact previews) are deferred to WEBKIT_POLICY_DECISION_TYPE_RESPONSE with zero
// remote network I/O, while top-frame responses remain strictly fail-closed via
// decideMainFrameResponse (which unconditionally rejects ArtifactOrigin). All other non-user-gesture
// off-origin navigations (including remote http/https and redirects) fail closed immediately without
// calling OnOpenExternal.
func decideLinuxNavigationAction(cfg *Config, uriStr string, navType int, isUserGesture bool, isRedirect bool) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if cfg.isAllowedTopFrameURL(u) {
		return 1
	}
	if !isUserGesture {
		if cfg.effectiveMode() == policy.ModeHub && !isRedirect {
			switch navType {
			case webkitNavOther, webkitNavReload, webkitNavBackForward:
				switch strings.ToLower(u.Scheme) {
				case "data", "blob":
					// Defer main-frame vs subframe verification to WEBKIT_POLICY_DECISION_TYPE_RESPONSE.
					return 1
				}
				if policy.OnArtifact(u, cfg.ArtifactOrigin, cfg.ArtifactBase) {
					// Defer main-frame vs subframe verification to WEBKIT_POLICY_DECISION_TYPE_RESPONSE;
					// decideMainFrameResponse unconditionally rejects ArtifactOrigin on main frame.
					return 1
				}
			}
		}
		return 0
	}
	return decideNavigation(cfg, uriStr, false)
}

// decideMainFrameResponse enforces fail-closed origin confinement for main-frame navigation
// responses on Linux (WEBKIT_POLICY_DECISION_TYPE_RESPONSE when
// webkit_response_policy_decision_is_main_frame_main_resource is true) and macOS
// (WKNavigationDelegate decidePolicyForNavigationResponse when navigationResponse.isForMainFrame
// is true). Returns 1 to allow the response (HubOrigin, LocalOrigin+LocalBase, or about: in
// ModeHub; MainOrigin or about: in ModeMain/ModePasskeyPrompt), or 0 to ignore/cancel it
// fail-closed (always 0 for empty/invalid URI, nil config, off-origin, or ArtifactOrigin).
func decideMainFrameResponse(cfg *Config, uriStr string) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if cfg.isAllowedTopFrameURL(u) {
		return 1
	}
	return 0
}

// safeRetryURL computes a retry target strictly confined to cfg's allowed top-frame origins
// (never ArtifactOrigin). Returns (retryURL, displayHost, true) on success.
func safeRetryURL(cfg *Config, candidate string) (string, string, bool) {
	if cfg == nil {
		return "", "", false
	}
	allowed, ok := policy.ParseOriginString(cfg.allowedNavOrigin())
	if !ok {
		return "", "", false
	}
	allowedURL, err := url.Parse(allowed)
	if err != nil {
		return "", "", false
	}
	displayHost := allowedURL.Host

	for _, raw := range []string{candidate, cfg.InitialURL} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		u, parseErr := url.Parse(strings.TrimSpace(raw))
		if parseErr != nil || cfg.isArtifactURL(u) {
			continue
		}
		if policy.OnHub(u, allowed) {
			u.User = nil
			return u.String(), u.Host, true
		}
		if cfg.effectiveMode() == policy.ModeHub && policy.OnLocal(u, cfg.LocalOrigin, cfg.LocalBase) {
			u.User = nil
			return u.String(), u.Host, true
		}
	}
	return allowed + "/", displayHost, true
}

var embeddedURLPattern = regexp.MustCompile(`(?i)https?://(?:[^\s"'<>()\[\]{}“”‘’@]+@)?(?:\[[0-9a-f:.]+\][^\s"'<>()\[\]{}“”‘’]*|[^\s"'<>()\[\]{}“”‘’]+)`)

// sanitizeErrorDetail cleans a native WebKit/NSURL error message for display, stripping
// embedded URL userinfo/paths/query/fragments and bounding length so secrets or setup tokens never leak.
func sanitizeErrorDetail(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = r == ' '
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	cleaned = embeddedURLPattern.ReplaceAllStringFunc(cleaned, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:!?")
		suffix := match[len(trimmed):]
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return "[redacted-url]" + suffix
		}
		return strings.ToLower(u.Scheme) + "://" + u.Host + suffix
	})
	const maxRunes = 220
	if utf8.RuneCountInString(cleaned) > maxRunes {
		var out strings.Builder
		n := 0
		for _, r := range cleaned {
			if n >= maxRunes-1 {
				out.WriteRune('…')
				break
			}
			out.WriteRune(r)
			n++
		}
		cleaned = out.String()
	}
	return cleaned
}

func buildLoadFailedErrorPage(cfg *Config, failingURI, errMsg string) (string, string, bool) {
	if cfg == nil {
		return "", "", false
	}
	var failingURL *url.URL
	if strings.TrimSpace(failingURI) != "" {
		u, err := url.Parse(strings.TrimSpace(failingURI))
		if err == nil {
			if !cfg.isAllowedTopFrameURL(u) {
				// Off-origin or ArtifactOrigin navigation failed; keep current page intact.
				return "", "", false
			}
			failingURL = u
		}
	}
	retryURI, displayHost, ok := safeRetryURL(cfg, failingURI)
	if !ok {
		return "", "", false
	}
	title := "Couldn't reach Mixtape Hub"
	summary := "Check that your Hub is running and reachable on your network, then try again."
	if cfg.effectiveMode() != policy.ModeHub {
		title = "Couldn't load Mixtape"
		summary = "Mixtape Desktop couldn't load its local screen. Try again."
	}

	var localHomeURL string
	if localOrigin, localBase, hasLocal := cfg.validLocalTarget(); hasLocal {
		failingIsHub := false
		if failingURL != nil {
			failingIsHub = policy.OnHub(failingURL, cfg.HubOrigin)
		} else if ru, rErr := url.Parse(retryURI); rErr == nil {
			failingIsHub = policy.OnHub(ru, cfg.HubOrigin)
		}
		if failingIsHub {
			localHomeURL = localOrigin + localBase + "/"
		}
	}

	doc := renderErrorHTML(cfg.DarkMode, title, summary, sanitizeErrorDetail(errMsg), displayHost, retryURI, localHomeURL)
	return doc, retryURI, true
}

func buildTerminatedErrorPage(cfg *Config, currentURI string, reason int) (string, string, bool) {
	if cfg == nil || reason == webProcessTerminatedByAPI {
		return "", "", false
	}
	retryURI, displayHost, ok := safeRetryURL(cfg, currentURI)
	if !ok {
		return "", "", false
	}
	title := "Page stopped unexpectedly"
	summary := "The page renderer closed unexpectedly. Reload to pick up where you left off."
	if reason == webProcessExceededMemoryLimit {
		summary = "The page ran out of memory and was closed. Reload to continue."
	}
	doc := renderErrorHTML(cfg.DarkMode, title, summary, "", displayHost, retryURI, "")
	return doc, retryURI, true
}

// renderErrorHTML returns a self-contained, zero-external-dep, CSP-locked HTML error card
// whose recovery actions are pure HTML links strictly pointing to validated origins (zero inline JS).
// When localHomeURL is non-empty (HubOrigin failed while LocalOrigin+LocalBase is available),
// it renders primary "Back to Local Mixtape" alongside secondary "Try Hub again".
func renderErrorHTML(darkMode bool, title, summary, detail, displayHost, retryURL, localHomeURL string) string {
	themeAttr := ""
	if darkMode {
		themeAttr = ` data-theme="dark"`
	}
	var hostBlock string
	if displayHost != "" {
		hostBlock = `<p class="host">` + html.EscapeString(displayHost) + `</p>`
	}
	var detailBlock string
	if detail != "" {
		detailBlock = `<p class="detail">` + html.EscapeString(detail) + `</p>`
	}
	var actionsHTML string
	if localHomeURL != "" {
		actionsHTML = `<a class="btn btn-secondary" href="` + html.EscapeString(retryURL) + `">Try Hub again</a><a class="btn" href="` + html.EscapeString(localHomeURL) + `">Back to Local Mixtape</a>`
	} else {
		actionsHTML = `<a class="btn" href="` + html.EscapeString(retryURL) + `">Try again</a>`
	}
	return `<!doctype html>
<html lang="en"` + themeAttr + `>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none';">
<title>` + html.EscapeString(title) + ` · Mixtape</title>
<style>
:root{--ground:#F5F2EB;--surface:#FFFFFF;--head:#FAF7F0;--ink:#17171A;--muted:#5C5866;--hair:#E4E0D7;--btn-bg:#17171A;--btn-fg:#FFF4DC;--btn-hv:#34323A;color-scheme:light}
@media (prefers-color-scheme:dark){:root{--ground:#0D0C10;--surface:#18171D;--head:#1F1E25;--ink:#EDEAE4;--muted:#A29DAA;--hair:#2B2930;--btn-bg:#FFF4DC;--btn-fg:#0A0A0C;--btn-hv:#FFFFFF;color-scheme:dark}}
:root[data-theme="dark"]{--ground:#0D0C10;--surface:#18171D;--head:#1F1E25;--ink:#EDEAE4;--muted:#A29DAA;--hair:#2B2930;--btn-bg:#FFF4DC;--btn-fg:#0A0A0C;--btn-hv:#FFFFFF;color-scheme:dark}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:grid;place-items:center;padding:24px;background:var(--ground);color:var(--ink);font:400 14px/1.55 system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif}
.trim{position:fixed;top:0;left:0;right:0;height:3px;background:linear-gradient(90deg,#FF4436 0 20%,#FF8A1F 20% 40%,#FFB800 40% 60%,#3DBE7A 60% 80%,#3EC6E0 80% 100%)}
.card{width:100%;max-width:440px;background:var(--surface);border:1px solid var(--hair);border-radius:10px;overflow:hidden;box-shadow:0 4px 16px rgba(0,0,0,.08)}
.card-head{padding:12px 18px;background:var(--head);border-bottom:1px solid var(--hair);font-weight:600;font-size:15px}
.card-body{padding:18px;display:flex;flex-direction:column;gap:12px}
p{margin:0}
.summary{color:var(--ink)}
.host{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;color:var(--muted)}
.detail{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12px;color:var(--muted);padding:9px 11px;border-radius:6px;border:1px solid var(--hair);background:var(--head);word-break:break-word}
.actions{display:flex;justify-content:flex-end;gap:8px;flex-wrap:wrap;margin-top:4px}
.btn{display:inline-flex;align-items:center;justify-content:center;min-height:34px;padding:0 16px;border-radius:6px;background:var(--btn-bg);color:var(--btn-fg);text-decoration:none;font-weight:600;font-size:13px}
.btn:hover{background:var(--btn-hv)}
.btn-secondary{background:transparent;color:var(--ink);border:1px solid var(--hair)}
.btn-secondary:hover{background:var(--head)}
</style>
</head>
<body>
<div class="trim" aria-hidden="true"></div>
<main class="card" role="alert">
<div class="card-head">` + html.EscapeString(title) + `</div>
<div class="card-body">
<p class="summary">` + html.EscapeString(summary) + `</p>` + hostBlock + detailBlock + `
<div class="actions">` + actionsHTML + `</div>
</div>
</main>
</body>
</html>`
}

// OpenExternalURL opens an http(s) URL in the OS system browser without a shell.
func OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid external URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("refusing non-http(s) external URL scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("refusing external URL with empty host")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.CommandContext(context.Background(), "xdg-open", u.String()) // #nosec G204
	case "darwin":
		cmd = exec.CommandContext(context.Background(), "open", u.String()) // #nosec G204
	default:
		return errors.New("unsupported platform for OpenExternalURL")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	}()
	return nil
}

func formatResolveJS(id string, ok bool, payload any) string {
	idJSON, err := json.Marshal(id)
	if err != nil {
		idJSON = []byte(`""`)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		payloadJSON = []byte(`{"error":"failed to encode IPC response"}`)
		ok = false
	}
	okStr := "false"
	if ok {
		okStr = "true"
	}
	return fmt.Sprintf("window.__MIXTAPE_IPC_RESOLVE__ && window.__MIXTAPE_IPC_RESOLVE__(%s, %s, %s);", string(idJSON), okStr, string(payloadJSON))
}
