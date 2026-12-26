//go:build unix

// Command mixtape-desktop-ui is the on-demand native WebView child process spawned by
// mixtape-desktop. It reads its ephemeral 256-bit IPC bearer token exclusively from an
// inherited pipe file descriptor (never argv or env), subscribes to live daemon control
// events (navigate, focus, reload, update status push, main events, close), and exits 0
// on window close so the OS kernel immediately reclaims 100% of WebKit / WKWebView memory.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strings"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/localui"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/webview"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func main() {
	os.Exit(run())
}

func run() int {
	// Keep the disposable Go UI helper's heap tightly bounded and skip pre-allocating
	// gzip copies of embedded static assets for loopback-only local serving.
	debug.SetGCPercent(25)
	debug.SetMemoryLimit(16 << 20)
	webviews.SetPrecompressAssets(false)

	fdNum := flag.Uint("bootstrap-fd", 3, "inherited pipe file descriptor carrying bootstrap JSON")
	flag.Parse()

	cfg, err := ipc.ReadBootstrapFD(uintptr(*fdNum))
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", err)
		return 2
	}

	bridgeNonce, err := ipc.GenerateToken()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: generate bridge nonce: %v\n", err)
		return 2
	}

	client := ipc.NewClient(cfg)
	defer client.Close()

	mode := cfg.EffectiveMode()

	var (
		localSrv         *localui.Server
		localBridgeNonce string
		localOrigin      string
		localBase        string
		artifactOrigin   string
		artifactBase     string
		localInitScript  string
		reach            *hubReachability
	)

	if mode == policy.ModeHub && strings.TrimSpace(cfg.Home) != "" {
		srv, lErr := localui.New(localui.Config{
			Home:          cfg.Home,
			InitialOnline: false,
		})
		if lErr != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: start localui failed (falling back to hub): %v\n", lErr)
		} else {
			nonce, nErr := ipc.GenerateToken()
			if nErr != nil {
				if closeErr := srv.Close(); closeErr != nil {
					_ = closeErr
				}
				fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: generate local bridge nonce: %v\n", nErr)
				return 2
			}
			if subtle.ConstantTimeCompare([]byte(nonce), []byte(bridgeNonce)) == 1 {
				if closeErr := srv.Close(); closeErr != nil {
					_ = closeErr
				}
				fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: duplicate bridge nonce\n")
				return 2
			}
			regErr := client.RegisterLocalOrigin(ipc.LocalOriginRegistration{
				LocalOrigin:    srv.LocalOrigin(),
				LocalBase:      srv.LocalBase(),
				ArtifactOrigin: srv.ArtifactOrigin(),
				ArtifactBase:   srv.ArtifactBase(),
			})
			if regErr != nil {
				if closeErr := srv.Close(); closeErr != nil {
					_ = closeErr
				}
				fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: register local origin failed (falling back to hub): %v\n", regErr)
			} else {
				localSrv = srv
				defer func() {
					if closeErr := localSrv.Close(); closeErr != nil {
						_ = closeErr
					}
				}()
				localBridgeNonce = nonce
				localOrigin = srv.LocalOrigin()
				localBase = srv.LocalBase()
				artifactOrigin = srv.ArtifactOrigin()
				artifactBase = srv.ArtifactBase()
				localInitScript = policy.BuildLocalInitScript(localOrigin, localBase, cfg.HubOrigin, localBridgeNonce)
				reach = newHubReachability(cfg.HubOrigin, localSrv)
			}
		}
	}

	var initScript string
	var ua string
	switch mode {
	case policy.ModeHub:
		initScript = policy.BuildInitScriptWithLocal(cfg.HubOrigin, cfg.BackendName, cfg.CredentialBackend, bridgeNonce, localSrv != nil)
		ua = policy.UserAgent(cfg.ClientID)
	case policy.ModeMain, policy.ModePasskeyPrompt:
		initScript = policy.BuildMainInitScript(cfg.MainOrigin, bridgeNonce)
		ua = policy.UserAgent("")
	}

	ctrl := &uiController{
		mode:        mode,
		hubOrigin:   cfg.HubOrigin,
		mainOrigin:  cfg.MainOrigin,
		localOrigin: localOrigin,
		localBase:   localBase,
		localSrv:    localSrv,
		reach:       reach,
		navigate:    webview.Navigate,
		focus:       webview.Focus,
		reload:      webview.Reload,
		eval:        webview.Eval,
		closeWin:    webview.Close,
	}

	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()

	if reach != nil {
		go reach.Start(subCtx)
	}

	go func() {
		if subErr := client.Subscribe(subCtx, ctrl.handleControlEvent); subErr != nil {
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

	initialURL := chooseInitialURL(cfg, localOrigin, localBase)

	err = webview.Run(webview.Config{
		Title:            title,
		WindowMode:       mode,
		HubOrigin:        cfg.HubOrigin,
		MainOrigin:       cfg.MainOrigin,
		LocalOrigin:      localOrigin,
		LocalBase:        localBase,
		ArtifactOrigin:   artifactOrigin,
		ArtifactBase:     artifactBase,
		InitialURL:       initialURL,
		UserAgent:        ua,
		InitScript:       initScript,
		LocalInitScript:  localInitScript,
		BridgeNonce:      bridgeNonce,
		LocalBridgeNonce: localBridgeNonce,
		Width:            width,
		Height:           height,
		MinWidth:         minWidth,
		MinHeight:        minHeight,
		NonResizable:     cfg.NonResizable,
		AlwaysOnTop:      cfg.AlwaysOnTop,
		DarkMode:         cfg.DarkMode,
		AutoCloseTestMS:  cfg.AutoCloseTestMS,
		CookieDir:        cfg.CookieDir,
		OnWindowIdle: func(idle bool) {
			if localSrv != nil {
				localSrv.SetWindowIdle(idle)
			}
			if reach != nil {
				reach.SetWindowIdle(idle)
			}
		},
		OnIPC: func(method, nativeURL string, params json.RawMessage) (any, error) {
			if res, handled, hErr := ctrl.handleLocalIPC(method, params); handled {
				return res, hErr
			}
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
		return 1
	}
	return 0
}
