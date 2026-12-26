//go:build darwin && cgo

package webview

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa

#include <stdlib.h>

extern void mixtape_prompt_cocoa_submit_done(int ok, const char *errUTF8);
extern void mixtape_prompt_cocoa_focus(void);
extern void mixtape_prompt_cocoa_close(void);
extern int  mixtape_run_passkey_prompt_cocoa(const char *windowTitleUTF8,
                                             const char *headingUTF8,
                                             const char *ledeUTF8,
                                             const char *originLineUTF8,
                                             const char *pinLabelUTF8,
                                             const char *confirmLabelUTF8,
                                             int showConfirm,
                                             const char *submitLabelUTF8,
                                             const char *cancelLabelUTF8,
                                             const char *helperHintUTF8,
                                             const char *initialErrorUTF8,
                                             int darkMode,
                                             int width,
                                             int height,
                                             int minWidth,
                                             int minHeight,
                                             int nonResizable,
                                             int alwaysOnTop);
*/
import "C"

import (
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

type activePromptState struct {
	cfg            PasskeyPromptConfig
	requireConfirm bool
	submitted      atomic.Bool
}

var (
	promptMu    sync.RWMutex
	promptState *activePromptState
)

//export goPasskeyPromptSubmit
func goPasskeyPromptSubmit(pinPtr *C.char, pinLen C.int, confirmPtr *C.char, confirmLen C.int, outErr **C.char, outFocus *C.int) C.int {
	promptMu.RLock()
	st := promptState
	promptMu.RUnlock()
	if st == nil {
		if outErr != nil {
			*outErr = C.CString("Passkey prompt is no longer active.")
		}
		return 0
	}

	var pinBytes []byte
	if pinPtr != nil && pinLen > 0 {
		pinBytes = C.GoBytes(unsafe.Pointer(pinPtr), pinLen)
	}
	var confirmBytes []byte
	if confirmPtr != nil && confirmLen > 0 {
		confirmBytes = C.GoBytes(unsafe.Pointer(confirmPtr), confirmLen)
	}

	errMsg, focusTarget := validatePasskeyPromptInput(pinBytes, confirmBytes, st.requireConfirm)
	clear(confirmBytes)
	if errMsg != "" {
		clear(pinBytes)
		if outErr != nil {
			*outErr = C.CString(errMsg)
		}
		if outFocus != nil {
			*outFocus = C.int(focusTarget)
		}
		return 0
	}

	if st.cfg.OnSubmit == nil {
		clear(pinBytes)
		if outErr != nil {
			*outErr = C.CString("Passkey submit handler unavailable.")
		}
		return 0
	}

	go func(pin []byte, submitFn func([]byte) error) {
		defer clear(pin)
		err := submitFn(pin)
		if err != nil {
			cErr := C.CString(err.Error())
			defer C.free(unsafe.Pointer(cErr))
			C.mixtape_prompt_cocoa_submit_done(0, cErr)
			return
		}
		st.submitted.Store(true)
		C.mixtape_prompt_cocoa_submit_done(1, nil)
	}(pinBytes, st.cfg.OnSubmit)
	return 1
}

// FocusPasskeyPrompt raises and focuses the active native AppKit passkey PIN panel.
func FocusPasskeyPrompt() {
	C.mixtape_prompt_cocoa_focus()
}

// ClosePasskeyPrompt closes the active native AppKit passkey PIN panel cleanly from any goroutine.
func ClosePasskeyPrompt() {
	C.mixtape_prompt_cocoa_close()
}

// RunPasskeyPrompt opens the pure-AppKit native passkey PIN modal (zero WKWebView instantiated)
// and blocks until the user submits, cancels, or closes the window.
func RunPasskeyPrompt(cfg PasskeyPromptConfig) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	normalizePasskeyPromptDimensions(&cfg)

	var info PasskeyPromptInfo
	var fetchErr error
	if cfg.FetchInfo != nil {
		info, fetchErr = cfg.FetchInfo()
	}
	view := buildPasskeyPromptView(cfg.Title, info, fetchErr)

	st := &activePromptState{
		cfg:            cfg,
		requireConfirm: view.ShowConfirm,
	}
	promptMu.Lock()
	promptState = st
	promptMu.Unlock()
	defer func() {
		promptMu.Lock()
		if promptState == st {
			promptState = nil
		}
		promptMu.Unlock()
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	doneCh := make(chan struct{})
	defer func() {
		signal.Stop(sigCh)
		close(doneCh)
	}()
	go func() {
		select {
		case <-sigCh:
			ClosePasskeyPrompt()
		case <-doneCh:
		}
	}()

	if cfg.AutoCloseTestMS > 0 {
		go func(ms int) {
			timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				ClosePasskeyPrompt()
			case <-doneCh:
			}
		}(cfg.AutoCloseTestMS)
	}

	darkMode := 0
	if cfg.DarkMode {
		darkMode = 1
	}
	showConfirm := 0
	if view.ShowConfirm {
		showConfirm = 1
	}
	nonRes := 0
	if cfg.NonResizable {
		nonRes = 1
	}
	topMost := 0
	if cfg.AlwaysOnTop {
		topMost = 1
	}

	cTitle := C.CString(view.WindowTitle)
	cHeading := C.CString(view.Heading)
	cLede := C.CString(view.Lede)
	cOrigin := C.CString(view.OriginLine)
	cPINLabel := C.CString(view.PINLabel)
	cConfirmLabel := C.CString(view.ConfirmLabel)
	cSubmitLabel := C.CString(view.SubmitLabel)
	cCancelLabel := C.CString(view.CancelLabel)
	cHint := C.CString(view.HelperHint)
	cInitErr := C.CString(view.InitialError)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cHeading))
	defer C.free(unsafe.Pointer(cLede))
	defer C.free(unsafe.Pointer(cOrigin))
	defer C.free(unsafe.Pointer(cPINLabel))
	defer C.free(unsafe.Pointer(cConfirmLabel))
	defer C.free(unsafe.Pointer(cSubmitLabel))
	defer C.free(unsafe.Pointer(cCancelLabel))
	defer C.free(unsafe.Pointer(cHint))
	defer C.free(unsafe.Pointer(cInitErr))

	C.mixtape_run_passkey_prompt_cocoa(
		cTitle, cHeading, cLede, cOrigin,
		cPINLabel, cConfirmLabel, C.int(showConfirm),
		cSubmitLabel, cCancelLabel, cHint, cInitErr,
		C.int(darkMode),
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.int(nonRes), C.int(topMost),
	)

	if !st.submitted.Load() && cfg.OnCancel != nil {
		cfg.OnCancel()
	}
	return nil
}
