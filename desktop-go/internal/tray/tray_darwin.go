//go:build darwin && cgo

package tray

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework LocalAuthentication

#include <stdlib.h>

extern void mixtapeTrayStart(void);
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

//export goMixtapeTrayOpen
func goMixtapeTrayOpen() {
	darwinMu.RLock()
	fn := darwinCB.OnOpen
	darwinMu.RUnlock()
	if fn != nil {
		go fn()
	}
}

//export goMixtapeTrayThisMachine
func goMixtapeTrayThisMachine() {
	darwinMu.RLock()
	fn := darwinCB.OnThisMachine
	darwinMu.RUnlock()
	if fn != nil {
		go fn()
	}
}

//export goMixtapeTrayQuit
func goMixtapeTrayQuit() {
	darwinMu.RLock()
	fn := darwinCB.OnQuit
	darwinMu.RUnlock()
	if fn != nil {
		go fn()
	}
}

type darwinTray struct {
	active bool
}

func (t *darwinTray) Active() bool { return t.active }

func (t *darwinTray) Close() error {
	C.mixtapeTrayStop()
	return nil
}

// Start registers an AppKit NSStatusItem menubar icon for Mixtape Desktop on macOS.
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
