//go:build unix

// Command mixtape-desktop-ui is the on-demand native WebView child process spawned by
// mixtape-desktop. It reads its ephemeral 256-bit IPC bearer token exclusively from an
// inherited pipe file descriptor (never argv or env), subscribes to live daemon control
// events (navigate, focus, reload, update status push, main events, close), and exits 0
// on window close so the OS kernel immediately reclaims 100% of WebKit / WKWebView memory.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/webview"
)

func main() {
	fdNum := flag.Uint("bootstrap-fd", 3, "inherited pipe file descriptor carrying bootstrap JSON")
	flag.Parse()

	cfg, err := ipc.ReadBootstrapFD(uintptr(*fdNum))
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", err)
		os.Exit(2)
	}

	bridgeNonce, err := ipc.GenerateToken()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: generate bridge nonce: %v\n", err)
		os.Exit(2)
	}

	client := ipc.NewClient(cfg)
	defer client.Close()

	mode := cfg.EffectiveMode()
	var initScript string
	var ua string
	switch mode {
	case policy.ModeHub:
		initScript = policy.BuildInitScript(cfg.HubOrigin, cfg.BackendName, cfg.CredentialBackend, bridgeNonce)
		ua = policy.UserAgent(cfg.ClientID)
	case policy.ModeMain, policy.ModePasskeyPrompt:
		initScript = policy.BuildMainInitScript(cfg.MainOrigin, bridgeNonce)
		ua = policy.UserAgent("")
	}

	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()

	go func() {
		if subErr := client.Subscribe(subCtx, func(ev ipc.ControlEvent) {
			switch ev.Kind {
			case ipc.EventNavigate:
				if ev.URL == "" {
					return
				}
				u, parseErr := url.Parse(ev.URL)
				if parseErr != nil {
					return
				}
				allowed := cfg.HubOrigin
				if mode != policy.ModeHub {
					allowed = cfg.MainOrigin
				}
				if policy.OnHub(u, allowed) {
					webview.Navigate(ev.URL)
				}
			case ipc.EventFocus:
				webview.Focus()
			case ipc.EventReload:
				webview.Reload()
			case ipc.EventEvalUpdate:
				if mode == policy.ModeHub && len(ev.Payload) > 0 {
					if js := policy.BuildHubUpdateStatusPushScript(cfg.HubOrigin, ev.Payload); js != "" {
						webview.Eval(js)
					}
				}
			case ipc.EventMainEvent:
				if mode == policy.ModeMain && ev.Event != "" {
					if js := policy.BuildMainEventPushScript(cfg.MainOrigin, ev.Event, ev.Payload); js != "" {
						webview.Eval(js)
					}
				}
			case ipc.EventClose:
				webview.Close()
			}
		}); subErr != nil {
			_ = subErr
		}
	}()

	title := cfg.Title
	if title == "" {
		title = "Mixtape"
	}
	width := cfg.Width
	if width <= 0 {
		width = policy.DefaultWindowWidth
	}
	height := cfg.Height
	if height <= 0 {
		height = policy.DefaultWindowHeight
	}
	minWidth := cfg.MinWidth
	if minWidth <= 0 {
		minWidth = policy.MinWindowWidth
	}
	minHeight := cfg.MinHeight
	if minHeight <= 0 {
		minHeight = policy.MinWindowHeight
	}

	err = webview.Run(webview.Config{
		Title:           title,
		WindowMode:      mode,
		HubOrigin:       cfg.HubOrigin,
		MainOrigin:      cfg.MainOrigin,
		InitialURL:      cfg.InitialURL,
		UserAgent:       ua,
		InitScript:      initScript,
		BridgeNonce:     bridgeNonce,
		Width:           width,
		Height:          height,
		MinWidth:        minWidth,
		MinHeight:       minHeight,
		NonResizable:    cfg.NonResizable,
		AlwaysOnTop:     cfg.AlwaysOnTop,
		DarkMode:        cfg.DarkMode,
		AutoCloseTestMS: cfg.AutoCloseTestMS,
		CookieDir:       cfg.CookieDir,
		OnIPC: func(method, nativeURL string, params json.RawMessage) (any, error) {
			resp, callErr := client.Call(method, nativeURL, params)
			if callErr != nil {
				return nil, callErr
			}
			var decoded any
			if len(resp.Result) > 0 {
				if uerr := json.Unmarshal(resp.Result, &decoded); uerr != nil {
					return nil, uerr
				}
			}
			return decoded, nil
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}
