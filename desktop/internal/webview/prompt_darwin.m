//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

extern int goPasskeyPromptSubmit(char *pinPtr, int pinLen, char *confirmPtr, int confirmLen, char **outErr, int *outFocus);

static void prompt_cocoa_volatile_zero(void *ptr, size_t len) {
    if (ptr == NULL || len == 0) {
        return;
    }
    volatile unsigned char *p = (volatile unsigned char *)ptr;
    while (len--) {
        *p++ = 0;
    }
}

static NSString *prompt_cocoa_utf8(const char *s, NSString *fallback) {
    if (s == NULL) {
        return fallback;
    }
    NSString *str = [NSString stringWithUTF8String:s];
    return str != nil ? str : fallback;
}

static void prompt_cocoa_activate_app(void) {
    if (@available(macOS 14.0, *)) {
        [NSApp activate];
    } else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        [NSApp activateIgnoringOtherApps:YES];
#pragma clang diagnostic pop
    }
}

@interface MixtapePasskeyPromptController : NSObject <NSApplicationDelegate, NSWindowDelegate, NSTextFieldDelegate>
@property (strong) NSPanel *panel;
@property (strong) NSSecureTextField *pinField;
@property (strong) NSSecureTextField *confirmField;
@property (strong) NSTextField *errorLabel;
@property (strong) NSButton *cancelButton;
@property (strong) NSButton *submitButton;
@property (assign) BOOL requireConfirm;
@property (assign) BOOL busy;
@property (assign) BOOL closing;
@property (assign) BOOL forceClose;
@property (assign) uint64_t generation;
- (void)clearSecretFields;
- (void)showInlineError:(NSString *)message;
- (void)clearInlineError;
- (void)onSubmitClicked:(id)sender;
- (void)onCancelClicked:(id)sender;
- (void)applySubmitResultOK:(BOOL)ok errorMessage:(NSString *)errMsg;
@end

static MixtapePasskeyPromptController *g_prompt_ctrl = nil;

@implementation MixtapePasskeyPromptController

- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)sender {
    (void)sender;
    return NO;
}

- (void)stopRunLoop {
    if (NSApp == nil) {
        return;
    }
    [NSApp stop:nil];
    NSEvent *ev = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
                                     location:NSMakePoint(0, 0)
                                modifierFlags:0
                                    timestamp:0
                                 windowNumber:0
                                      context:nil
                                      subtype:0
                                        data1:0
                                        data2:0];
    if (ev != nil) {
        [NSApp postEvent:ev atStart:YES];
    }
}

- (void)clearSecretFields {
    if (self.pinField != nil) {
        self.pinField.stringValue = @"";
    }
    if (self.confirmField != nil) {
        self.confirmField.stringValue = @"";
    }
}

- (void)showInlineError:(NSString *)message {
    if (self.errorLabel == nil) {
        return;
    }
    if (message == nil || message.length == 0) {
        self.errorLabel.stringValue = @"";
        self.errorLabel.hidden = YES;
        return;
    }
    self.errorLabel.stringValue = message;
    self.errorLabel.hidden = NO;
}

- (void)clearInlineError {
    [self showInlineError:nil];
}

- (void)closePanelAndTerminate {
    if (self.closing) {
        return;
    }
    self.closing = YES;
    self.forceClose = YES;
    [self clearSecretFields];
    if (self.panel != nil) {
        [self.panel close];
    }
    [self stopRunLoop];
}

- (BOOL)windowShouldClose:(NSWindow *)sender {
    (void)sender;
    if (self.busy && !self.forceClose) {
        return NO;
    }
    return YES;
}

- (void)windowWillClose:(NSNotification *)notification {
    (void)notification;
    [self clearSecretFields];
    self.closing = YES;
    [self stopRunLoop];
}

- (BOOL)control:(NSControl *)control textView:(NSTextView *)textView doCommandBySelector:(SEL)commandSelector {
    (void)control;
    (void)textView;
    if (commandSelector == @selector(insertNewline:)) {
        [self onSubmitClicked:nil];
        return YES;
    }
    if (commandSelector == @selector(cancelOperation:)) {
        [self onCancelClicked:nil];
        return YES;
    }
    return NO;
}

- (void)onCancelClicked:(id)sender {
    (void)sender;
    if (self.busy) {
        return;
    }
    [self closePanelAndTerminate];
}

- (void)onSubmitClicked:(id)sender {
    (void)sender;
    if (self.busy || self.closing || self.pinField == nil) {
        return;
    }
    [self clearInlineError];

    char *pinCopy = NULL;
    size_t pinLen = 0;
    char *confirmCopy = NULL;
    size_t confirmLen = 0;
    BOOL oom = NO;

    @autoreleasepool {
        NSString *pinStr = self.pinField.stringValue ?: @"";
        const char *pinUTF8 = [pinStr UTF8String];
        pinLen = pinUTF8 != NULL ? strlen(pinUTF8) : 0;
        pinCopy = (char *)malloc(pinLen + 1);
        if (pinCopy == NULL) {
            oom = YES;
        } else {
            if (pinLen > 0 && pinUTF8 != NULL) {
                memcpy(pinCopy, pinUTF8, pinLen);
            }
            pinCopy[pinLen] = '\0';
        }

        if (!oom && self.confirmField != nil && self.requireConfirm) {
            NSString *cStr = self.confirmField.stringValue ?: @"";
            const char *cUTF8 = [cStr UTF8String];
            confirmLen = cUTF8 != NULL ? strlen(cUTF8) : 0;
            confirmCopy = (char *)malloc(confirmLen + 1);
            if (confirmCopy == NULL) {
                oom = YES;
            } else {
                if (confirmLen > 0 && cUTF8 != NULL) {
                    memcpy(confirmCopy, cUTF8, confirmLen);
                }
                confirmCopy[confirmLen] = '\0';
            }
        }
    }

    if (oom) {
        if (pinCopy != NULL) {
            prompt_cocoa_volatile_zero(pinCopy, pinLen + 1);
            free(pinCopy);
        }
        [self showInlineError:@"Out of memory."];
        return;
    }

    char *errMsg = NULL;
    int focusTarget = 0;
    self.busy = YES;
    self.submitButton.enabled = NO;
    self.cancelButton.enabled = NO;

    int started = goPasskeyPromptSubmit(
        pinCopy, (int)pinLen,
        confirmCopy, (int)confirmLen,
        &errMsg, &focusTarget
    );

    prompt_cocoa_volatile_zero(pinCopy, pinLen + 1);
    free(pinCopy);
    if (confirmCopy != NULL) {
        prompt_cocoa_volatile_zero(confirmCopy, confirmLen + 1);
        free(confirmCopy);
    }

    if (!started) {
        self.busy = NO;
        self.submitButton.enabled = YES;
        self.cancelButton.enabled = YES;
        if (errMsg != NULL) {
            NSString *msg = prompt_cocoa_utf8(errMsg, @"Invalid input.");
            free(errMsg);
            [self showInlineError:msg];
        }
        if (focusTarget == 2 && self.confirmField != nil) {
            [self.panel makeFirstResponder:self.confirmField];
        } else if (self.pinField != nil) {
            [self.panel makeFirstResponder:self.pinField];
        }
    } else if (errMsg != NULL) {
        free(errMsg);
    }
}

- (void)applySubmitResultOK:(BOOL)ok errorMessage:(NSString *)errMsg {
    if (ok) {
        self.busy = NO;
        [self closePanelAndTerminate];
        return;
    }
    if (self.closing) {
        return;
    }
    self.busy = NO;
    self.submitButton.enabled = YES;
    self.cancelButton.enabled = YES;
    [self showInlineError:(errMsg != nil && errMsg.length > 0 ? errMsg : @"Unlock failed.")];
    if (self.pinField != nil) {
        [self.panel makeFirstResponder:self.pinField];
    }
}

@end

void mixtape_prompt_cocoa_submit_done(int ok, const char *errUTF8, uint64_t gen) {
    @autoreleasepool {
        NSString *errStr = (errUTF8 != NULL && errUTF8[0] != '\0') ? prompt_cocoa_utf8(errUTF8, @"Unlock failed.") : nil;
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (g_prompt_ctrl != nil && g_prompt_ctrl.generation == gen) {
                    [g_prompt_ctrl applySubmitResultOK:(ok != 0) errorMessage:errStr];
                }
            }
        });
    }
}

void mixtape_prompt_cocoa_focus(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (g_prompt_ctrl != nil && g_prompt_ctrl.panel != nil && !g_prompt_ctrl.closing) {
                    [g_prompt_ctrl.panel deminiaturize:nil];
                    [g_prompt_ctrl.panel makeKeyAndOrderFront:nil];
                    prompt_cocoa_activate_app();
                }
            }
        });
    }
}

void mixtape_prompt_cocoa_close(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (g_prompt_ctrl != nil) {
                    g_prompt_ctrl.forceClose = YES;
                    [g_prompt_ctrl closePanelAndTerminate];
                } else if (NSApp != nil) {
                    [NSApp stop:nil];
                }
            }
        });
    }
}

int mixtape_run_passkey_prompt_cocoa(const char *windowTitleUTF8,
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
                                     int alwaysOnTop,
                                     uint64_t gen) {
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

        g_prompt_ctrl = [[MixtapePasskeyPromptController alloc] init];
        g_prompt_ctrl.requireConfirm = (showConfirm != 0);
        g_prompt_ctrl.generation = gen;
        [NSApp setDelegate:g_prompt_ctrl];

        NSRect frame = NSMakeRect(0, 0, width, height);
        NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable;
        if (!nonResizable) {
            style |= NSWindowStyleMaskResizable;
        }
        NSPanel *panel = [[NSPanel alloc] initWithContentRect:frame
                                                    styleMask:style
                                                      backing:NSBackingStoreBuffered
                                                        defer:NO];
        panel.releasedWhenClosed = NO;
        panel.title = prompt_cocoa_utf8(windowTitleUTF8, @"Mixtape · Passkey");
        panel.minSize = NSMakeSize(minWidth, minHeight);
        if (alwaysOnTop) {
            panel.level = NSFloatingWindowLevel;
        }
        if (darkMode) {
            if (@available(macOS 10.14, *)) {
                panel.appearance = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
            }
            panel.backgroundColor = [NSColor colorWithSRGBRed:0x18/255.0 green:0x17/255.0 blue:0x1D/255.0 alpha:1.0];
        } else {
            panel.appearance = [NSAppearance appearanceNamed:NSAppearanceNameAqua];
            panel.backgroundColor = [NSColor colorWithSRGBRed:0xF5/255.0 green:0xF2/255.0 blue:0xEB/255.0 alpha:1.0];
        }
        panel.delegate = g_prompt_ctrl;
        [panel center];

        NSColor *inkColor = darkMode
            ? [NSColor colorWithSRGBRed:0xED/255.0 green:0xEA/255.0 blue:0xE4/255.0 alpha:1.0]
            : [NSColor colorWithSRGBRed:0x17/255.0 green:0x17/255.0 blue:0x1A/255.0 alpha:1.0];
        NSColor *mutedColor = darkMode
            ? [NSColor colorWithSRGBRed:0xA2/255.0 green:0x9D/255.0 blue:0xAA/255.0 alpha:1.0]
            : [NSColor colorWithSRGBRed:0x5C/255.0 green:0x58/255.0 blue:0x66/255.0 alpha:1.0];
        NSColor *problemColor = darkMode
            ? [NSColor colorWithSRGBRed:0xFF/255.0 green:0x6B/255.0 blue:0x60/255.0 alpha:1.0]
            : [NSColor colorWithSRGBRed:0xBA/255.0 green:0x2A/255.0 blue:0x20/255.0 alpha:1.0];

        NSView *content = panel.contentView;
        NSMutableArray<NSView *> *rows = [NSMutableArray array];

        NSString *headingStr = prompt_cocoa_utf8(headingUTF8, @"Verify Mixtape passkey");
        NSTextField *titleLbl = [NSTextField wrappingLabelWithString:headingStr];
        titleLbl.font = [NSFont systemFontOfSize:15 weight:NSFontWeightSemibold];
        titleLbl.textColor = inkColor;
        [rows addObject:titleLbl];

        NSString *ledeStr = prompt_cocoa_utf8(ledeUTF8, @"");
        NSTextField *ledeLbl = [NSTextField wrappingLabelWithString:ledeStr];
        ledeLbl.font = [NSFont systemFontOfSize:13 weight:NSFontWeightRegular];
        ledeLbl.textColor = mutedColor;
        [rows addObject:ledeLbl];

        if (originLineUTF8 != NULL && originLineUTF8[0] != '\0') {
            NSString *originStr = prompt_cocoa_utf8(originLineUTF8, @"");
            if (originStr.length > 0) {
                NSTextField *originLbl = [NSTextField wrappingLabelWithString:originStr];
                if (@available(macOS 10.15, *)) {
                    originLbl.font = [NSFont monospacedSystemFontOfSize:12 weight:NSFontWeightRegular];
                } else {
                    originLbl.font = [NSFont userFixedPitchFontOfSize:12];
                }
                originLbl.textColor = inkColor;
                [rows addObject:originLbl];
            }
        }

        NSString *pinLblStr = prompt_cocoa_utf8(pinLabelUTF8, @"Unlock PIN or passphrase");
        NSTextField *pinLbl = [NSTextField labelWithString:pinLblStr];
        pinLbl.font = [NSFont systemFontOfSize:12.5 weight:NSFontWeightMedium];
        pinLbl.textColor = inkColor;
        [rows addObject:pinLbl];

        NSSecureTextField *pinField = [[NSSecureTextField alloc] initWithFrame:NSZeroRect];
        pinField.translatesAutoresizingMaskIntoConstraints = NO;
        pinField.delegate = g_prompt_ctrl;
        [pinField.widthAnchor constraintEqualToConstant:(CGFloat)(width - 40)].active = YES;
        [rows addObject:pinField];

        NSSecureTextField *confirmField = nil;
        if (showConfirm) {
            NSString *cLblStr = prompt_cocoa_utf8(confirmLabelUTF8, @"Confirm PIN or passphrase");
            NSTextField *cLbl = [NSTextField labelWithString:cLblStr];
            cLbl.font = [NSFont systemFontOfSize:12.5 weight:NSFontWeightMedium];
            cLbl.textColor = inkColor;
            [rows addObject:cLbl];

            confirmField = [[NSSecureTextField alloc] initWithFrame:NSZeroRect];
            confirmField.translatesAutoresizingMaskIntoConstraints = NO;
            confirmField.delegate = g_prompt_ctrl;
            [confirmField.widthAnchor constraintEqualToConstant:(CGFloat)(width - 40)].active = YES;
            [rows addObject:confirmField];
        }

        NSTextField *errLbl = [NSTextField wrappingLabelWithString:@""];
        errLbl.font = [NSFont systemFontOfSize:12.5 weight:NSFontWeightMedium];
        errLbl.textColor = problemColor;
        errLbl.hidden = YES;
        if (initialErrorUTF8 != NULL && initialErrorUTF8[0] != '\0') {
            NSString *initErrStr = prompt_cocoa_utf8(initialErrorUTF8, @"");
            if (initErrStr.length > 0) {
                errLbl.stringValue = initErrStr;
                errLbl.hidden = NO;
            }
        }
        [rows addObject:errLbl];

        if (helperHintUTF8 != NULL && helperHintUTF8[0] != '\0') {
            NSString *hintStr = prompt_cocoa_utf8(helperHintUTF8, @"");
            if (hintStr.length > 0) {
                NSTextField *hintLbl = [NSTextField wrappingLabelWithString:hintStr];
                hintLbl.font = [NSFont systemFontOfSize:11.5 weight:NSFontWeightRegular];
                hintLbl.textColor = mutedColor;
                [rows addObject:hintLbl];
            }
        }

        NSString *cancelTitle = prompt_cocoa_utf8(cancelLabelUTF8, @"Cancel");
        NSButton *cancelBtn = [NSButton buttonWithTitle:cancelTitle target:g_prompt_ctrl action:@selector(onCancelClicked:)];
        cancelBtn.bezelStyle = NSBezelStyleRounded;
        cancelBtn.keyEquivalent = @"\033";

        NSString *submitTitle = prompt_cocoa_utf8(submitLabelUTF8, @"Continue");
        NSButton *submitBtn = [NSButton buttonWithTitle:submitTitle target:g_prompt_ctrl action:@selector(onSubmitClicked:)];
        submitBtn.bezelStyle = NSBezelStyleRounded;
        submitBtn.keyEquivalent = @"\r";

        NSStackView *btnRow = [NSStackView stackViewWithViews:@[cancelBtn, submitBtn]];
        btnRow.orientation = NSUserInterfaceLayoutOrientationHorizontal;
        btnRow.spacing = 8.0;
        btnRow.translatesAutoresizingMaskIntoConstraints = NO;

        NSStackView *stack = [NSStackView stackViewWithViews:rows];
        stack.orientation = NSUserInterfaceLayoutOrientationVertical;
        stack.alignment = NSLayoutAttributeLeading;
        stack.spacing = 9.0;
        stack.detachesHiddenViews = YES;
        stack.translatesAutoresizingMaskIntoConstraints = NO;

        [content addSubview:stack];
        [content addSubview:btnRow];

        [NSLayoutConstraint activateConstraints:@[
            [stack.topAnchor constraintEqualToAnchor:content.topAnchor constant:18.0],
            [stack.leadingAnchor constraintEqualToAnchor:content.leadingAnchor constant:20.0],
            [stack.trailingAnchor constraintEqualToAnchor:content.trailingAnchor constant:-20.0],
            [btnRow.trailingAnchor constraintEqualToAnchor:content.trailingAnchor constant:-20.0],
            [btnRow.bottomAnchor constraintEqualToAnchor:content.bottomAnchor constant:-16.0],
            [btnRow.topAnchor constraintGreaterThanOrEqualToAnchor:stack.bottomAnchor constant:12.0],
        ]];

        g_prompt_ctrl.panel = panel;
        g_prompt_ctrl.pinField = pinField;
        g_prompt_ctrl.confirmField = confirmField;
        g_prompt_ctrl.errorLabel = errLbl;
        g_prompt_ctrl.cancelButton = cancelBtn;
        g_prompt_ctrl.submitButton = submitBtn;

        panel.initialFirstResponder = pinField;
        [panel makeKeyAndOrderFront:nil];
        [panel makeFirstResponder:pinField];
        prompt_cocoa_activate_app();
        [NSApp run];

        [g_prompt_ctrl clearSecretFields];
        pinField.delegate = nil;
        if (confirmField != nil) {
            confirmField.delegate = nil;
        }
        panel.delegate = nil;
        [NSApp setDelegate:nil];
        g_prompt_ctrl = nil;
    }
    return 0;
}
