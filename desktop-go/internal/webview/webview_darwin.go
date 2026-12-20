//go:build darwin && cgo

package webview

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#include <stdlib.h>

extern void mixtape_eval_js(const char *jsUTF8);
extern void mixtape_close_window(void);
extern int  mixtape_run_cocoa(const char *titleUTF8,
                              const char *initialURLUTF8,
                              const char *userAgentUTF8,
                              const char *initScriptUTF8,
                              int width,
                              int height,
                              int minWidth,
                              int minHeight,
                              double bgR,
                              double bgG,
                              double bgB);
*/
import "C"

import (
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

var (
	activeMu  sync.RWMutex
	activeCfg *Config
)

//export goWebViewOnIPC
func goWebViewOnIPC(msgJSON *C.char, webViewURI *C.char, frameURI *C.char) {
	rawMsg := C.GoString(msgJSON)
	wvURI := C.GoString(webViewURI)
	frURI := C.GoString(frameURI)

	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	dispatchIPC(cfg, rawMsg, wvURI, frURI, true, evalJS)
}

//export goWebViewDecideNavigation
func goWebViewDecideNavigation(rawURI *C.char, isNewWindow C.int) C.int {
	uriStr := C.GoString(rawURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if isNewWindow != 0 {
		if policy.IsThisMachine(u, cfg.HubOrigin) {
			return 2
		}
		if cfg.OnOpenExternal != nil {
			go cfg.OnOpenExternal(uriStr)
		}
		return 0
	}
	if policy.OnHub(u, cfg.HubOrigin) || strings.EqualFold(u.Scheme, "about") {
		return 1
	}
	if cfg.OnOpenExternal != nil {
		go cfg.OnOpenExternal(uriStr)
	}
	return 0
}

//export goWebViewLoadFinished
func goWebViewLoadFinished(nativeURI *C.char) {
	uriStr := C.GoString(nativeURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg != nil && cfg.OnLoadFinished != nil {
		go cfg.OnLoadFinished(uriStr)
	}
}

func evalJS(js string) {
	cJS := C.CString(js)
	defer C.free(unsafe.Pointer(cJS))
	C.mixtape_eval_js(cJS)
}

// Close requests a clean window close from any goroutine.
func Close() {
	C.mixtape_close_window()
}

// Run opens the single native AppKit + WKWebView window and blocks until closed.
func Run(cfg Config) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if cfg.Title == "" {
		cfg.Title = "Mixtape"
	}
	if cfg.Width <= 0 {
		cfg.Width = policy.DefaultWindowWidth
	}
	if cfg.Height <= 0 {
		cfg.Height = policy.DefaultWindowHeight
	}
	if cfg.MinWidth <= 0 {
		cfg.MinWidth = policy.MinWindowWidth
	}
	if cfg.MinHeight <= 0 {
		cfg.MinHeight = policy.MinWindowHeight
	}
	if cfg.OnOpenExternal == nil {
		cfg.OnOpenExternal = func(u string) {
			if openErr := OpenExternalURL(u); openErr != nil {
				_ = openErr
			}
		}
	}

	bgR, bgG, bgB := 0xF5/255.0, 0xF2/255.0, 0xEB/255.0
	if cfg.DarkMode {
		bgR, bgG, bgB = 0x0D/255.0, 0x0C/255.0, 0x10/255.0
	}

	activeMu.Lock()
	activeCfg = &cfg
	activeMu.Unlock()
	defer func() {
		activeMu.Lock()
		activeCfg = nil
		activeMu.Unlock()
	}()

	if cfg.AutoCloseTestMS > 0 {
		go func(ms int) {
			time.Sleep(time.Duration(ms) * time.Millisecond)
			Close()
		}(cfg.AutoCloseTestMS)
	}

	cTitle := C.CString(cfg.Title)
	cURL := C.CString(cfg.InitialURL)
	cUA := C.CString(cfg.UserAgent)
	cScript := C.CString(cfg.InitScript)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cUA))
	defer C.free(unsafe.Pointer(cScript))

	C.mixtape_run_cocoa(
		cTitle, cURL, cUA, cScript,
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.double(bgR), C.double(bgG), C.double(bgB),
	)
	return nil
}
