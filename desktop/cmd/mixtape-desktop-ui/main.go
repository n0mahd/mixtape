//go:build unix

// Command mixtape-desktop-ui is the on-demand Pure-Go Gio native window process
// spawned by mixtape-desktop. It reads its ephemeral 256-bit IPC bearer token
// exclusively from an inherited pipe file descriptor (never argv or env), renders
// all 14 Mixtape surfaces natively via Tactile Studio Gio (zero WebKit, zero GTK3,
// zero WKWebView), subscribes to live daemon control events, and exits 0 on window
// close so the OS kernel immediately reclaims 100% of UI memory.
package main

import (
	"context"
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
	"github.com/n0mahd/mixtape/desktop/internal/nativeui"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func init() {
	// Lock the main goroutine to OS thread 0 so macOS AppKit / Cocoa run loop and
	// Gio's native window loop execute on the primary OS thread.
	runtime.LockOSThread()
}

func main() {
	os.Exit(run())
}

func run() int {
	// Keep the disposable Pure-Go Gio UI process heap tightly bounded.
	debug.SetGCPercent(15)
	debug.SetMemoryLimit(20 << 20)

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

	err = nativeui.Run(nativeui.RunConfig{
		Title:           cfg.Title,
		WindowMode:      mode,
		HubOrigin:       cfg.HubOrigin,
		MainOrigin:      cfg.MainOrigin,
		InitialRoute:    cfg.InitialURL,
		Home:            cfg.Home,
		ClientID:        cfg.ClientID,
		CookieDir:       cfg.CookieDir,
		Width:           cfg.Width,
		Height:          cfg.Height,
		MinWidth:        cfg.MinWidth,
		MinHeight:       cfg.MinHeight,
		DarkMode:        cfg.DarkMode,
		LightMode:       cfg.LightMode,
		AutoCloseTestMS: cfg.AutoCloseTestMS,
		IPC:             client,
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
				nativeui.FocusPasskeyPrompt()
			case ipc.EventClose:
				nativeui.ClosePasskeyPrompt()
			case ipc.EventNavigate, ipc.EventReload, ipc.EventEvalUpdate, ipc.EventMainEvent, ipc.EventLocalSynced:
				// Native passkey prompt handles only focus and close control events.
			}
		}); subErr != nil {
			_ = subErr
		}
	}()

	err := nativeui.RunPasskeyPrompt(nativeui.PasskeyPromptConfig{
		Title:           cfg.Title,
		Width:           cfg.Width,
		Height:          cfg.Height,
		MinWidth:        cfg.MinWidth,
		MinHeight:       cfg.MinHeight,
		NonResizable:    cfg.NonResizable,
		AlwaysOnTop:     cfg.AlwaysOnTop,
		DarkMode:        cfg.DarkMode,
		AutoCloseTestMS: cfg.AutoCloseTestMS,
		FetchInfo: func() (nativeui.PasskeyPromptInfo, error) {
			resp, callErr := client.Call("passkey_prompt_info", promptPageURL, nil)
			if callErr != nil {
				return nativeui.PasskeyPromptInfo{}, callErr
			}
			var info nativeui.PasskeyPromptInfo
			if len(resp.Result) > 0 {
				if uErr := json.Unmarshal(resp.Result, &info); uErr != nil {
					return nativeui.PasskeyPromptInfo{}, uErr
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
		OnShutdown: func() {
			subCancel()
			subWG.Wait()
			client.Close()
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop-ui: %v\n", err)
		return 1
	}
	return 0
}
