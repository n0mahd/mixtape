//go:build darwin && cgo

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
static volatile int gTrayStopRequested = 0;

void mixtapeTrayStart(void) {
    gTrayStopRequested = 0;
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

void mixtapeTrayStop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (gTrayDelegate != nil && gTrayDelegate.statusItem != nil) {
            [[NSStatusBar systemStatusBar] removeStatusItem:gTrayDelegate.statusItem];
            gTrayDelegate.statusItem = nil;
            gTrayDelegate = nil;
        }
    });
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
    gTrayStopRequested = 1;
    dispatch_async(dispatch_get_main_queue(), ^{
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
    });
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
