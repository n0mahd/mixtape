//go:build darwin

package tray

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework LocalAuthentication

#import <Cocoa/Cocoa.h>
#import <LocalAuthentication/LocalAuthentication.h>
#include <stdlib.h>

extern void goMixtapeTrayOpen(void);
extern void goMixtapeTrayThisMachine(void);
extern void goMixtapeTrayQuit(void);

@interface MixtapeTrayDelegate : NSObject
@property (strong) NSStatusItem *statusItem;
- (void)onOpen:(id)sender;
- (void)onThisMachine:(id)sender;
- (void)onQuit:(id)sender;
@end

@implementation MixtapeTrayDelegate
- (void)onOpen:(id)sender {
    (void)sender;
    goMixtapeTrayOpen();
}
- (void)onThisMachine:(id)sender {
    (void)sender;
    goMixtapeTrayThisMachine();
}
- (void)onQuit:(id)sender {
    (void)sender;
    goMixtapeTrayQuit();
}
@end

static MixtapeTrayDelegate *gTrayDelegate = nil;

static void mixtapeTrayStart(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        if (gTrayDelegate != nil) {
            return;
        }
        gTrayDelegate = [[MixtapeTrayDelegate alloc] init];
        NSStatusItem *item = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
        item.button.title = @"Mixtape";
        NSMenu *menu = [[NSMenu alloc] initWithTitle:@"Mixtape"];
        NSMenuItem *openItem = [[NSMenuItem alloc] initWithTitle:@"Open Mixtape" action:@selector(onOpen:) keyEquivalent:@""];
        openItem.target = gTrayDelegate;
        [menu addItem:openItem];

        NSMenuItem *machineItem = [[NSMenuItem alloc] initWithTitle:@"This machine" action:@selector(onThisMachine:) keyEquivalent:@""];
        machineItem.target = gTrayDelegate;
        [menu addItem:machineItem];

        [menu addItem:[NSMenuItem separatorItem]];

        NSMenuItem *quitItem = [[NSMenuItem alloc] initWithTitle:@"Quit Mixtape" action:@selector(onQuit:) keyEquivalent:@"q"];
        quitItem.target = gTrayDelegate;
        [menu addItem:quitItem];

        item.menu = menu;
        gTrayDelegate.statusItem = item;
    });
}

static void mixtapeTrayStop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gTrayDelegate != nil && gTrayDelegate.statusItem != nil) {
            [[NSStatusBar systemStatusBar] removeStatusItem:gTrayDelegate.statusItem];
            gTrayDelegate.statusItem = nil;
            gTrayDelegate = nil;
        }
    });
}

static int mixtapeLACanEvaluate(void) {
    @autoreleasepool {
        LAContext *ctx = [[LAContext alloc] init];
        NSError *err = nil;
        BOOL ok = [ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&err];
        return ok ? 1 : 0;
    }
}

static int mixtapeLAEvaluate(const char *reasonUTF8) {
    @autoreleasepool {
        LAContext *ctx = [[LAContext alloc] init];
        NSError *err = nil;
        if (![ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&err]) {
            return -1;
        }
        NSString *reason = [NSString stringWithUTF8String:reasonUTF8];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        __block BOOL succeeded = NO;
        [ctx evaluatePolicy:LAPolicyDeviceOwnerAuthentication
            localizedReason:reason
                      reply:^(BOOL success, NSError * _Nullable evalErr) {
                          (void)evalErr;
                          succeeded = success;
                          dispatch_semaphore_signal(sem);
                      }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(120 * NSEC_PER_SEC)));
        return succeeded ? 1 : 0;
    }
}
*/
import "C"

import (
	"errors"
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
