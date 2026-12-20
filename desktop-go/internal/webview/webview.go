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
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

// Config controls the single native WebView window and its security callbacks.
type Config struct {
	Title           string
	HubOrigin       string
	InitialURL      string
	UserAgent       string
	InitScript      string
	BridgeNonce     string
	Width           int
	Height          int
	MinWidth        int
	MinHeight       int
	DarkMode        bool
	AutoCloseTestMS int

	// OnIPC handles a top-frame JS bridge request authenticated against the trusted native URL.
	OnIPC func(method, nativeURL string, params json.RawMessage) (any, error)
	// OnOpenExternal routes non-hub origins and external links to the system browser.
	OnOpenExternal func(rawURL string)
	// OnLoadFinished is invoked when a top-level document finishes loading.
	OnLoadFinished func(nativeURL string)
}

type ipcEnvelope struct {
	ID     string          `json:"id"`
	Nonce  string          `json:"nonce"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// dispatchIPC verifies the per-window 256-bit bridge nonce in constant time and enforces
// policy.VerifyMethodOrigin fail-closed before dispatching to cfg.OnIPC asynchronously.
// When checkFrameURI is true (macOS WKWebView), both webViewURI and frameURI must pass
// VerifyMethodOrigin to eliminate navigation-race mismatches.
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

	go func(id, method, pageURL, msgFrameURL string, params json.RawMessage) {
		if err := policy.VerifyMethodOrigin(method, pageURL, cfg.HubOrigin); err != nil {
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
			if err := policy.VerifyMethodOrigin(method, msgFrameURL, cfg.HubOrigin); err != nil {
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
			if errors.Is(err, policy.ErrSecurity) {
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
