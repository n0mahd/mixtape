// Package webview provides the thin direct native WebView host for mixtape-desktop-ui:
//   - Linux: GTK3 + WebKit2GTK 4.1 (direct CGo binding, zero Wails/Tauri overhead).
//   - macOS: AppKit NSWindow + WKWebView (direct ObjC CGo binding).
//
// The host exits cleanly when its single OS window closes so the kernel immediately
// reclaims 100% of WebKit / WKWebView renderer, network, and GPU process RAM.
package webview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

// Config controls the single native WebView window and its security callbacks.
type Config struct {
	Title           string
	HubOrigin       string
	InitialURL      string
	UserAgent       string
	InitScript      string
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
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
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
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.CommandContext(context.Background(), "xdg-open", u.String()) // #nosec G204
	case "darwin":
		cmd = exec.CommandContext(context.Background(), "open", u.String()) // #nosec G204
	default:
		return errors.New("unsupported platform for OpenExternalURL")
	}
	return cmd.Start()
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
