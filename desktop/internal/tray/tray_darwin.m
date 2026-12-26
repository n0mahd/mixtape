//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <LocalAuthentication/LocalAuthentication.h>
#include <stdlib.h>

extern void goMixtapeTrayOpen(void);
extern void goMixtapeTrayHome(void);
extern void goMixtapeTrayReload(void);
extern void goMixtapeTrayThisMachine(void);
extern void goMixtapeTrayOpenInBrowser(void);
extern void goMixtapeTraySync(void);
extern void goMixtapeTrayUpdates(void);
extern void goMixtapeTrayQuit(void);
extern void goMixtapeTrayReopen(void);

@interface MixtapeTrayDelegate : NSObject <NSApplicationDelegate>
@property (strong) NSStatusItem *statusItem;
@property (strong) NSMenuItem *statusMenuItem;
@property (strong) NSMenuItem *homeMenuItem;
@property (strong) NSMenuItem *reloadMenuItem;
@property (strong) NSMenuItem *hubBrowserMenuItem;
@property (strong) NSMenuItem *syncMenuItem;
@property (strong) NSMenuItem *updatesMenuItem;
- (void)onOpen:(id)sender;
- (void)onHome:(id)sender;
- (void)onReload:(id)sender;
- (void)onThisMachine:(id)sender;
- (void)onOpenInBrowser:(id)sender;
- (void)onSync:(id)sender;
- (void)onUpdates:(id)sender;
- (void)onQuit:(id)sender;
@end

@implementation MixtapeTrayDelegate
- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    (void)sender;
    if (!flag) {
        goMixtapeTrayReopen();
    }
    return YES;
}
- (void)onOpen:(id)sender { (void)sender; goMixtapeTrayOpen(); }
- (void)onHome:(id)sender { (void)sender; goMixtapeTrayHome(); }
- (void)onReload:(id)sender { (void)sender; goMixtapeTrayReload(); }
- (void)onThisMachine:(id)sender { (void)sender; goMixtapeTrayThisMachine(); }
- (void)onOpenInBrowser:(id)sender { (void)sender; goMixtapeTrayOpenInBrowser(); }
- (void)onSync:(id)sender { (void)sender; goMixtapeTraySync(); }
- (void)onUpdates:(id)sender { (void)sender; goMixtapeTrayUpdates(); }
- (void)onQuit:(id)sender { (void)sender; goMixtapeTrayQuit(); }
@end

static MixtapeTrayDelegate *gTrayDelegate = nil;
static volatile int gTrayStopRequested = 0;

void mixtapeTrayStart(void) {
    @autoreleasepool {
        gTrayStopRequested = 0;
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                NSURLCache *zeroCache = nil;
                if (@available(macOS 10.15, *)) {
                    zeroCache = [[NSURLCache alloc] initWithMemoryCapacity:0 diskCapacity:0 directoryURL:nil];
                } else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
                    zeroCache = [[NSURLCache alloc] initWithMemoryCapacity:0 diskCapacity:0 diskPath:nil];
#pragma clang diagnostic pop
                }
                [NSURLCache setSharedURLCache:zeroCache];
                [NSApplication sharedApplication];
                [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
                if (gTrayDelegate != nil) {
                    return;
                }
                gTrayDelegate = [[MixtapeTrayDelegate alloc] init];
                [NSApp setDelegate:gTrayDelegate];

                NSStatusItem *item = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
                item.button.title = @"Mixtape";
                NSMenu *menu = [[NSMenu alloc] initWithTitle:@"Mixtape"];
                [menu setAutoenablesItems:NO];

                NSMenuItem *statusItem = [[NSMenuItem alloc] initWithTitle:@"Mixtape" action:nil keyEquivalent:@""];
                statusItem.enabled = NO;
                [menu addItem:statusItem];

                [menu addItem:[NSMenuItem separatorItem]];

                NSMenuItem *openItem = [[NSMenuItem alloc] initWithTitle:@"Open Mixtape" action:@selector(onOpen:) keyEquivalent:@""];
                openItem.target = gTrayDelegate;
                [menu addItem:openItem];

                NSMenuItem *homeItem = [[NSMenuItem alloc] initWithTitle:@"Home" action:@selector(onHome:) keyEquivalent:@""];
                homeItem.target = gTrayDelegate;
                homeItem.enabled = NO;
                [menu addItem:homeItem];

                NSMenuItem *reloadItem = [[NSMenuItem alloc] initWithTitle:@"Reload" action:@selector(onReload:) keyEquivalent:@""];
                reloadItem.target = gTrayDelegate;
                reloadItem.enabled = NO;
                [menu addItem:reloadItem];

                NSMenuItem *machineItem = [[NSMenuItem alloc] initWithTitle:@"This machine" action:@selector(onThisMachine:) keyEquivalent:@""];
                machineItem.target = gTrayDelegate;
                [menu addItem:machineItem];

                NSMenuItem *hubItem = [[NSMenuItem alloc] initWithTitle:@"Open Mixtape in browser" action:@selector(onOpenInBrowser:) keyEquivalent:@""];
                hubItem.target = gTrayDelegate;
                hubItem.enabled = NO;
                [menu addItem:hubItem];

                NSMenuItem *syncItem = [[NSMenuItem alloc] initWithTitle:@"Sync now" action:@selector(onSync:) keyEquivalent:@""];
                syncItem.target = gTrayDelegate;
                syncItem.enabled = NO;
                [menu addItem:syncItem];

                NSMenuItem *updatesItem = [[NSMenuItem alloc] initWithTitle:@"Check for updates…" action:@selector(onUpdates:) keyEquivalent:@""];
                updatesItem.target = gTrayDelegate;
                [menu addItem:updatesItem];

                [menu addItem:[NSMenuItem separatorItem]];

                NSMenuItem *quitItem = [[NSMenuItem alloc] initWithTitle:@"Quit Mixtape" action:@selector(onQuit:) keyEquivalent:@"q"];
                quitItem.target = gTrayDelegate;
                [menu addItem:quitItem];

                item.menu = menu;
                gTrayDelegate.statusItem = item;
                gTrayDelegate.statusMenuItem = statusItem;
                gTrayDelegate.homeMenuItem = homeItem;
                gTrayDelegate.reloadMenuItem = reloadItem;
                gTrayDelegate.hubBrowserMenuItem = hubItem;
                gTrayDelegate.syncMenuItem = syncItem;
                gTrayDelegate.updatesMenuItem = updatesItem;
            }
        });
    }
}

void mixtapeTrayUpdate(const char *statusText,
                       const char *tooltip,
                       int homeEnabled,
                       int reloadEnabled,
                       int hubBrowserEnabled,
                       int syncEnabled,
                       const char *syncLabel,
                       const char *updatesLabel) {
    @autoreleasepool {
        NSString *nsStatus = statusText ? [NSString stringWithUTF8String:statusText] : @"Mixtape";
        NSString *nsTip = tooltip ? [NSString stringWithUTF8String:tooltip] : @"Mixtape";
        NSString *nsSync = syncLabel ? [NSString stringWithUTF8String:syncLabel] : @"Sync now";
        NSString *nsUpd = updatesLabel ? [NSString stringWithUTF8String:updatesLabel] : @"Check for updates…";
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (gTrayDelegate == nil) return;
                gTrayDelegate.statusMenuItem.title = nsStatus;
                gTrayDelegate.homeMenuItem.enabled = homeEnabled ? YES : NO;
                gTrayDelegate.reloadMenuItem.enabled = reloadEnabled ? YES : NO;
                gTrayDelegate.hubBrowserMenuItem.enabled = hubBrowserEnabled ? YES : NO;
                gTrayDelegate.syncMenuItem.enabled = syncEnabled ? YES : NO;
                gTrayDelegate.syncMenuItem.title = nsSync;
                gTrayDelegate.updatesMenuItem.title = nsUpd;
                gTrayDelegate.statusItem.button.toolTip = nsTip;
            }
        });
    }
}

void mixtapeTrayStop(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (gTrayDelegate != nil && gTrayDelegate.statusItem != nil) {
                    [[NSStatusBar systemStatusBar] removeStatusItem:gTrayDelegate.statusItem];
                    gTrayDelegate.statusItem = nil;
                    gTrayDelegate = nil;
                }
            }
        });
    }
}

void mixtapeTrayRunLoop(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        if (gTrayStopRequested) {
            return;
        }
        [NSApp run];
    }
}

void mixtapeTrayStopRunLoop(void) {
    @autoreleasepool {
        gTrayStopRequested = 1;
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (NSApp != nil) {
                    [NSApp stop:nil];
                    NSEvent *event = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
                                                        location:NSMakePoint(0, 0)
                                                   modifierFlags:0
                                                       timestamp:0
                                                    windowNumber:0
                                                         context:nil
                                                         subtype:0
                                                           data1:0
                                                           data2:0];
                    if (event != nil) {
                        [NSApp postEvent:event atStart:YES];
                    }
                }
            }
        });
    }
}

int mixtapeLACanEvaluate(void) {
    @autoreleasepool {
        LAContext *ctx = [[LAContext alloc] init];
        NSError *err = nil;
        BOOL ok = [ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&err];
        return ok ? 1 : 0;
    }
}

int mixtapeLAEvaluate(const char *reasonUTF8) {
    if (reasonUTF8 == NULL) return 0;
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
                          @autoreleasepool {
                              (void)evalErr;
                              succeeded = success;
                              dispatch_semaphore_signal(sem);
                          }
                      }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(120 * NSEC_PER_SEC)));
        return succeeded ? 1 : 0;
    }
}
