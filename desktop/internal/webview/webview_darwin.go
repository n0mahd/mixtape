//go:build darwin && cgo

package webview

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#include <stdlib.h>

extern void mixtape_eval_js(const char *jsUTF8);
extern void mixtape_navigate(const char *urlUTF8);
extern void mixtape_focus(void);
extern void mixtape_reload(void);
extern void mixtape_close_window(void);
extern int  mixtape_run_cocoa(const char *titleUTF8,
                              const char *initialURLUTF8,
                              const char *userAgentUTF8,
                              const char *initScriptUTF8,
                              const char *localInitScriptUTF8,
                              const char *softIdleEnterJSUTF8,
                              const char *softIdleExitJSUTF8,
                              const char *hibernateCheckJSUTF8,
                              int isEphemeral,
                              int idleSecs,
                              int hibernateSecs,
                              int width,
                              int height,
                              int minWidth,
                              int minHeight,
                              int nonResizable,
                              int alwaysOnTop,
                              double bgR,
                              double bgG,
                              double bgB);
*/
import "C"

import (
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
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
	return C.int(decideNavigation(cfg, uriStr, isNewWindow != 0))
}

//export goWebViewDecideMainFrameResponse
func goWebViewDecideMainFrameResponse(rawURI *C.char) C.int {
	if rawURI == nil {
		return 0
	}
	uriStr := C.GoString(rawURI)
	if uriStr == "" {
		return 0
	}
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	return C.int(decideMainFrameResponse(cfg, uriStr))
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

//export goWebViewOnWindowIdle
func goWebViewOnWindowIdle(idle C.int) {
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg != nil && cfg.OnWindowIdle != nil {
		go cfg.OnWindowIdle(idle != 0)
	}
}

//export goWebViewIsAllowedRestoreURL
func goWebViewIsAllowedRestoreURL(rawURI *C.char) C.int {
	if rawURI == nil {
		return 0
	}
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if _, ok := validateHibernateRestoreURL(cfg, C.GoString(rawURI)); ok {
		return 1
	}
	return 0
}

//export goWebViewParseHibernateCheck
func goWebViewParseHibernateCheck(jsonStr *C.char, nativeURL *C.char, lastValidURL *C.char, outURL **C.char, outScrollX *C.int, outScrollY *C.int) C.int {
	raw := C.GoString(jsonStr)
	nativeURI := ""
	if nativeURL != nil {
		nativeURI = C.GoString(nativeURL)
	}
	fallbackURI := ""
	if lastValidURL != nil {
		fallbackURI = C.GoString(lastValidURL)
	}
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	pageURL, sx, sy, ok := resolveHibernateCheck(cfg, raw, nativeURI, fallbackURI)
	if !ok || pageURL == "" {
		return 0
	}
	if outURL != nil {
		*outURL = C.CString(pageURL)
	}
	if outScrollX != nil {
		*outScrollX = C.int(sx)
	}
	if outScrollY != nil {
		*outScrollY = C.int(sy)
	}
	return 1
}

//export goWebViewFreeOSMemory
func goWebViewFreeOSMemory() {
	go func() {
		runtime.GC()
		debug.FreeOSMemory()
	}()
}

//export goWebViewBuildLoadFailedHTML
func goWebViewBuildLoadFailedHTML(failingURI *C.char, errMsg *C.char) *C.char {
	uriStr := C.GoString(failingURI)
	msgStr := C.GoString(errMsg)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	htmlDoc, _, ok := buildLoadFailedErrorPage(cfg, uriStr, msgStr)
	if !ok {
		return nil
	}
	return C.CString(htmlDoc)
}

//export goWebViewBuildTerminatedHTML
func goWebViewBuildTerminatedHTML(currentURI *C.char, reason C.int) *C.char {
	uriStr := C.GoString(currentURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	htmlDoc, _, ok := buildTerminatedErrorPage(cfg, uriStr, int(reason))
	if !ok {
		return nil
	}
	return C.CString(htmlDoc)
}

func evalJS(js string) {
	cJS := C.CString(js)
	defer C.free(unsafe.Pointer(cJS))
	C.mixtape_eval_js(cJS)
}

// Eval evaluates js asynchronously on the main Cocoa thread inside the active WKWebView.
func Eval(js string) {
	evalJS(js)
}

// Navigate loads rawURL in-place and focuses the active NSWindow.
func Navigate(rawURL string) {
	cURL := C.CString(rawURL)
	defer C.free(unsafe.Pointer(cURL))
	C.mixtape_navigate(cURL)
}

// Focus raises and activates the active NSWindow.
func Focus() {
	C.mixtape_focus()
}

// Reload reloads the active WKWebView and focuses the window.
func Reload() {
	C.mixtape_reload()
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

	mode := cfg.effectiveMode()
	idleSecs, hibernateSecs := resolveHibernationTimeouts(mode, os.Getenv)
	isEphemeral := 0
	if mode != policy.ModeHub {
		isEphemeral = 1
	}

	cTitle := C.CString(cfg.Title)
	cURL := C.CString(cfg.InitialURL)
	cUA := C.CString(cfg.UserAgent)
	cScript := C.CString(cfg.InitScript)
	cLocalScript := C.CString(cfg.LocalInitScript)
	cSoftIdleEnter := C.CString(softIdleEnterJS)
	cSoftIdleExit := C.CString(softIdleExitJS)
	cHibernateCheck := C.CString(hibernateCheckJS)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cUA))
	defer C.free(unsafe.Pointer(cScript))
	defer C.free(unsafe.Pointer(cLocalScript))
	defer C.free(unsafe.Pointer(cSoftIdleEnter))
	defer C.free(unsafe.Pointer(cSoftIdleExit))
	defer C.free(unsafe.Pointer(cHibernateCheck))

	nonRes := 0
	if cfg.NonResizable {
		nonRes = 1
	}
	topMost := 0
	if cfg.AlwaysOnTop {
		topMost = 1
	}

	C.mixtape_run_cocoa(
		cTitle, cURL, cUA, cScript, cLocalScript,
		cSoftIdleEnter, cSoftIdleExit, cHibernateCheck,
		C.int(isEphemeral), C.int(idleSecs), C.int(hibernateSecs),
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.int(nonRes), C.int(topMost),
		C.double(bgR), C.double(bgG), C.double(bgB),
	)
	return nil
}
