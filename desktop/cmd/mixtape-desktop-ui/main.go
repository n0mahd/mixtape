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
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/localui"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/webview"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func init() {
	// Lock the main goroutine to OS thread 0 so macOS AppKit / Cocoa run loop always
	// executes on the primary OS thread (matching mixtape-desktop).
	runtime.LockOSThread()
}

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

	client := ipc.NewClient(cfg)
	defer client.Close()

	mode := cfg.EffectiveMode()
	if mode == policy.ModePasskeyPrompt {
		return runNativePasskeyPrompt(cfg, client)
	}

	bridgeNonce, err := ipc.GenerateToken()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: generate bridge nonce: %v\n", err)
		return 2
	}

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
	var subWG sync.WaitGroup
	defer func() {
		subCancel()
		subWG.Wait()
	}()

	if reach != nil {
		subWG.Add(1)
		go func() {
			defer subWG.Done()
			reach.Start(subCtx)
		}()
	}

	subWG.Add(1)
	go func() {
		defer subWG.Done()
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

func resolvePasskeyPromptPageURL(cfg ipc.Bootstrap) string {
	if raw := strings.TrimSpace(cfg.InitialURL); raw != "" {
		if u, err := url.Parse(raw); err == nil && policy.OnHub(u, cfg.MainOrigin) {
			return raw
		}
	}
	return strings.TrimRight(cfg.MainOrigin, "/") + "/passkey-prompt.html"
}

// marshalPINPayload encodes {"pin":"..."} directly from raw UTF-8 PIN bytes into a
// zeroable byte slice sized to the exact encoded length so append never reallocates or
// leaves an un-wiped prefix copy on the Go heap.
func marshalPINPayload(pin []byte) []byte {
	const (
		hexDigits = "0123456789abcdef"
		prefix    = `{"pin":"`
		suffix    = `"}`
	)
	exactLen := len(prefix) + len(suffix)
	for _, b := range pin {
		switch b {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			exactLen += 2
		default:
			if b < 0x20 {
				exactLen += 6
			} else {
				exactLen++
			}
		}
	}
	buf := make([]byte, 0, exactLen)
	buf = append(buf, prefix...)
	for _, b := range pin {
		switch b {
		case '"':
			buf = append(buf, '\\', '"')
		case '\\':
			buf = append(buf, '\\', '\\')
		case '\b':
			buf = append(buf, '\\', 'b')
		case '\f':
			buf = append(buf, '\\', 'f')
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		default:
			if b < 0x20 {
				buf = append(buf, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0x0f])
			} else {
				buf = append(buf, b)
			}
		}
	}
	buf = append(buf, suffix...)
	return buf
}

func runNativePasskeyPrompt(cfg ipc.Bootstrap, client *ipc.Client) int {
	promptPageURL := resolvePasskeyPromptPageURL(cfg)

	subCtx, subCancel := context.WithCancel(context.Background())
	var subWG sync.WaitGroup
	defer func() {
		subCancel()
		subWG.Wait()
	}()
	subWG.Add(1)
	go func() {
		defer subWG.Done()
		if subErr := client.Subscribe(subCtx, func(ev ipc.ControlEvent) {
			switch ev.Kind {
			case ipc.EventFocus:
				webview.FocusPasskeyPrompt()
			case ipc.EventClose:
				webview.ClosePasskeyPrompt()
			case ipc.EventNavigate, ipc.EventReload, ipc.EventEvalUpdate, ipc.EventMainEvent, ipc.EventLocalSynced:
				// Native passkey prompt handles only focus and close control events.
			}
		}); subErr != nil {
			_ = subErr
		}
	}()

	err := webview.RunPasskeyPrompt(webview.PasskeyPromptConfig{
		Title:           cfg.Title,
		Width:           cfg.Width,
		Height:          cfg.Height,
		MinWidth:        cfg.MinWidth,
		MinHeight:       cfg.MinHeight,
		NonResizable:    cfg.NonResizable,
		AlwaysOnTop:     cfg.AlwaysOnTop,
		DarkMode:        cfg.DarkMode,
		AutoCloseTestMS: cfg.AutoCloseTestMS,
		FetchInfo: func() (webview.PasskeyPromptInfo, error) {
			resp, callErr := client.Call("passkey_prompt_info", promptPageURL, nil)
			if callErr != nil {
				return webview.PasskeyPromptInfo{}, callErr
			}
			var info webview.PasskeyPromptInfo
			if len(resp.Result) > 0 {
				if uErr := json.Unmarshal(resp.Result, &info); uErr != nil {
					return webview.PasskeyPromptInfo{}, uErr
				}
			}
			return info, nil
		},
		OnSubmit: func(pin []byte) error {
			payload := marshalPINPayload(pin)
			defer clear(payload)
			_, callErr := client.Call("passkey_prompt_submit", promptPageURL, payload)
			return callErr
		},
		OnCancel: func() {
			if _, callErr := client.Call("passkey_prompt_cancel", promptPageURL, nil); callErr != nil {
				_ = callErr
			}
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", err)
		return 1
	}
	return 0
}
