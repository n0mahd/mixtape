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
	Title           string
	WindowMode      policy.WindowMode
	HubOrigin       string
	MainOrigin      string
	InitialURL      string
	UserAgent       string
	InitScript      string
	BridgeNonce     string
	Width           int
	Height          int
	MinWidth        int
	MinHeight       int
	NonResizable    bool
	AlwaysOnTop     bool
	DarkMode        bool
	AutoCloseTestMS int
	CookieDir       string

	// OnIPC handles a top-frame JS bridge request authenticated against the trusted native URL.
	OnIPC func(method, nativeURL string, params json.RawMessage) (any, error)
	// OnOpenExternal routes non-hub origins and external links to the system browser.
	OnOpenExternal func(rawURL string)
	// OnLoadFinished is invoked when a top-level document finishes loading.
	OnLoadFinished func(nativeURL string)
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

type ipcEnvelope struct {
	ID     string          `json:"id"`
	Nonce  string          `json:"nonce"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// dispatchIPC verifies the per-window 256-bit bridge nonce in constant time and enforces
// policy.VerifyMethodOriginForMode fail-closed before dispatching to cfg.OnIPC asynchronously.
// When checkFrameURI is true (macOS WKWebView), both webViewURI and frameURI must pass
// VerifyMethodOriginForMode to eliminate navigation-race mismatches.
func dispatchIPC(cfg *Config, rawMsg, webViewURI, frameURI string, checkFrameURI bool, eval func(string)) {
	if cfg == nil || cfg.BridgeNonce == "" {
		return
	}

	var env ipcEnvelope
	if err := json.Unmarshal([]byte(rawMsg), &env); err != nil || env.ID == "" {
		return
	}

	if subtle.ConstantTimeCompare([]byte(env.Nonce), []byte(cfg.BridgeNonce)) != 1 {
		return
	}

	mode := cfg.effectiveMode()
	go func(id, method, pageURL, msgFrameURL string, params json.RawMessage) {
		if err := policy.VerifyMethodOriginForMode(mode, method, pageURL, cfg.HubOrigin, cfg.MainOrigin); err != nil {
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
			if err := policy.VerifyMethodOriginForMode(mode, method, msgFrameURL, cfg.HubOrigin, cfg.MainOrigin); err != nil {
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
	}(env.ID, env.Method, webViewURI, frameURI, env.Params)
}

func decideNavigation(cfg *Config, uriStr string, isNewWindow bool) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	allowed := cfg.allowedNavOrigin()
	if isNewWindow {
		if cfg.effectiveMode() == policy.ModeHub && policy.IsThisMachine(u, cfg.HubOrigin) {
			return 2
		}
		if cfg.OnOpenExternal != nil {
			go cfg.OnOpenExternal(uriStr)
		}
		return 0
	}
	if policy.OnHub(u, allowed) || strings.EqualFold(u.Scheme, "about") {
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
// OTHER/RELOAD/BACK_FORWARD data:/blob: navigations in ModeHub (such as inline subframes inside
// /board/preview/* or /a/*) are deferred to WEBKIT_POLICY_DECISION_TYPE_RESPONSE with zero
// outbound network I/O, while top-frame responses remain strictly fail-closed via
// decideMainFrameResponse. All other non-user-gesture off-origin navigations (including http/https
// and redirects) fail closed immediately without calling OnOpenExternal.
func decideLinuxNavigationAction(cfg *Config, uriStr string, navType int, isUserGesture bool, isRedirect bool) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	allowed := cfg.allowedNavOrigin()
	if policy.OnHub(u, allowed) || strings.EqualFold(u.Scheme, "about") {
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
			}
		}
		return 0
	}
	return decideNavigation(cfg, uriStr, false)
}

// decideMainFrameResponse enforces fail-closed origin confinement on Linux for
// WEBKIT_POLICY_DECISION_TYPE_RESPONSE when webkit_response_policy_decision_is_main_frame_main_resource
// is true. Returns 1 to allow the response, or 0 to ignore it fail-closed.
func decideMainFrameResponse(cfg *Config, uriStr string) int {
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if policy.OnHub(u, cfg.allowedNavOrigin()) || strings.EqualFold(u.Scheme, "about") {
		return 1
	}
	return 0
}

// safeRetryURL computes a retry target strictly confined to cfg.allowedNavOrigin().
// Returns (retryURL, displayHost, true) on success.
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
		if parseErr != nil || !policy.OnHub(u, allowed) {
			continue
		}
		u.User = nil
		return u.String(), displayHost, true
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
	allowed := cfg.allowedNavOrigin()
	if strings.TrimSpace(failingURI) != "" {
		u, err := url.Parse(strings.TrimSpace(failingURI))
		if err == nil && !policy.OnHub(u, allowed) && !strings.EqualFold(u.Scheme, "about") {
			// Off-origin navigation failed before response; keep current Hub page intact.
			return "", "", false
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
	doc := renderErrorHTML(cfg.DarkMode, title, summary, sanitizeErrorDetail(errMsg), displayHost, retryURI)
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
	doc := renderErrorHTML(cfg.DarkMode, title, summary, "", displayHost, retryURI)
	return doc, retryURI, true
}

// renderErrorHTML returns a self-contained, zero-external-dep, CSP-locked HTML error card
// whose Retry action is a pure HTML link strictly pointing to retryURL (zero inline JS).
func renderErrorHTML(darkMode bool, title, summary, detail, displayHost, retryURL string) string {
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
.actions{display:flex;justify-content:flex-end;margin-top:4px}
.btn{display:inline-flex;align-items:center;justify-content:center;min-height:34px;padding:0 16px;border-radius:6px;background:var(--btn-bg);color:var(--btn-fg);text-decoration:none;font-weight:600;font-size:13px}
.btn:hover{background:var(--btn-hv)}
</style>
</head>
<body>
<div class="trim" aria-hidden="true"></div>
<main class="card" role="alert">
<div class="card-head">` + html.EscapeString(title) + `</div>
<div class="card-body">
<p class="summary">` + html.EscapeString(summary) + `</p>` + hostBlock + detailBlock + `
<div class="actions"><a class="btn" href="` + html.EscapeString(retryURL) + `">Try again</a></div>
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
