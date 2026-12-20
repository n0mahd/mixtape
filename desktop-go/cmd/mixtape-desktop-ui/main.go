//go:build unix

// Command mixtape-desktop-ui is the on-demand native WebView child process spawned by
// mixtape-desktop. It reads its ephemeral 256-bit IPC bearer token exclusively from an
// inherited pipe file descriptor (never argv or env) and exits 0 on window close so the
// OS kernel immediately reclaims 100% of WebKit / WKWebView memory.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/n0mahd/mixtape/desktop-go/internal/ipc"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
	"github.com/n0mahd/mixtape/desktop-go/internal/webview"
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
	initScript := policy.BuildInitScript(cfg.HubOrigin, cfg.BackendName, "", bridgeNonce)
	ua := policy.UserAgent(cfg.ClientID)

	err = webview.Run(webview.Config{
		Title:           "Mixtape",
		HubOrigin:       cfg.HubOrigin,
		InitialURL:      cfg.InitialURL,
		UserAgent:       ua,
		InitScript:      initScript,
		BridgeNonce:     bridgeNonce,
		Width:           policy.DefaultWindowWidth,
		Height:          policy.DefaultWindowHeight,
		MinWidth:        policy.MinWindowWidth,
		MinHeight:       policy.MinWindowHeight,
		DarkMode:        cfg.DarkMode,
		AutoCloseTestMS: cfg.AutoCloseTestMS,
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
