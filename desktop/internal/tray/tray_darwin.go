//go:build darwin && cgo

package tray

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework LocalAuthentication

#include <stdlib.h>

extern void mixtapeTrayStart(void);
extern void mixtapeTrayUpdate(const char *statusText,
                              const char *tooltip,
                              int homeEnabled,
                              int reloadEnabled,
                              int hubBrowserEnabled,
                              int syncEnabled,
                              const char *syncLabel,
                              const char *updatesLabel);
extern void mixtapeTrayStop(void);
extern void mixtapeTrayRunLoop(void);
extern void mixtapeTrayStopRunLoop(void);
extern int  mixtapeLACanEvaluate(void);
extern int  mixtapeLAEvaluate(const char *reasonUTF8);
*/
import "C"

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"unsafe"
)

var (
	darwinMu sync.RWMutex
	darwinCB Callbacks
)

func invokeCallback(get func(Callbacks) func()) {
	darwinMu.RLock()
	fn := get(darwinCB)
	darwinMu.RUnlock()
	if fn != nil {
		go fn()
	}
}

//export goMixtapeTrayOpen
func goMixtapeTrayOpen() { invokeCallback(func(c Callbacks) func() { return c.OnOpen }) }

//export goMixtapeTrayHome
func goMixtapeTrayHome() { invokeCallback(func(c Callbacks) func() { return c.OnHome }) }

//export goMixtapeTrayReload
func goMixtapeTrayReload() { invokeCallback(func(c Callbacks) func() { return c.OnReload }) }

//export goMixtapeTrayThisMachine
func goMixtapeTrayThisMachine() {
	invokeCallback(func(c Callbacks) func() { return c.OnThisMachine })
}

//export goMixtapeTrayOpenInBrowser
func goMixtapeTrayOpenInBrowser() {
	invokeCallback(func(c Callbacks) func() { return c.OnOpenInBrowser })
}

//export goMixtapeTraySync
func goMixtapeTraySync() { invokeCallback(func(c Callbacks) func() { return c.OnSync }) }

//export goMixtapeTrayUpdates
func goMixtapeTrayUpdates() { invokeCallback(func(c Callbacks) func() { return c.OnUpdates }) }

//export goMixtapeTrayQuit
func goMixtapeTrayQuit() { invokeCallback(func(c Callbacks) func() { return c.OnQuit }) }

//export goMixtapeTrayReopen
func goMixtapeTrayReopen() { invokeCallback(func(c Callbacks) func() { return c.OnReopen }) }

type darwinTray struct {
	active bool
	dedup  stateDedup
}

func (t *darwinTray) Active() bool { return t.active }

func (t *darwinTray) Update(state MenuState) {
	if !t.dedup.shouldUpdate(state) {
		return
	}
	cStatus := C.CString(state.StatusText)
	cTip := C.CString(state.Tooltip)
	cSync := C.CString(state.SyncLabel)
	cUpd := C.CString(state.UpdatesLabel)
	defer C.free(unsafe.Pointer(cStatus))
	defer C.free(unsafe.Pointer(cTip))
	defer C.free(unsafe.Pointer(cSync))
	defer C.free(unsafe.Pointer(cUpd))

	b2i := func(v bool) C.int {
		if v {
			return 1
		}
		return 0
	}
	C.mixtapeTrayUpdate(
		cStatus,
		cTip,
		b2i(state.HomeEnabled),
		b2i(state.ReloadEnabled),
		b2i(state.HubBrowserEnabled),
		b2i(state.SyncEnabled),
		cSync,
		cUpd,
	)
}

func (t *darwinTray) Close() error {
	C.mixtapeTrayStop()
	return nil
}

// Start registers an AppKit NSStatusItem 9-item menubar icon for Mixtape Desktop on macOS.
func Start(cb Callbacks) (Handle, error) {
	darwinMu.Lock()
	darwinCB = cb
	darwinMu.Unlock()
	C.mixtapeTrayStart()
	return &darwinTray{active: true}, nil
}

// Run pumps the macOS AppKit Cocoa run loop on the caller's locked main OS thread until
// ctx is canceled (via signal or Quit menu action).
func Run(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if ctx.Err() != nil {
		return
	}
	go func() {
		<-ctx.Done()
		C.mixtapeTrayStopRunLoop()
	}()
	C.mixtapeTrayRunLoop()
}

// CanEvaluateTouchID reports whether macOS LocalAuthentication (Touch ID / password) is available.
func CanEvaluateTouchID() bool {
	return C.mixtapeLACanEvaluate() == 1
}

// EvaluateTouchID prompts native macOS LocalAuthentication (Touch ID / Apple Watch / password).
func EvaluateTouchID(reason string) error {
	cReason := C.CString(reason)
	defer C.free(unsafe.Pointer(cReason))
	rc := C.mixtapeLAEvaluate(cReason)
	switch rc {
	case 1:
		return nil
	case -1:
		return errors.New("macOS LocalAuthentication is unavailable")
	default:
		return errors.New("macOS LocalAuthentication was cancelled or failed")
	}
}
