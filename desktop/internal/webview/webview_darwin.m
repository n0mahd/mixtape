//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <stdint.h>
#include <stdlib.h>

extern void  goWebViewOnIPC(char *msgJSON, char *webViewURI, char *frameURI);
extern int   goWebViewDecideNavigation(char *uri, int isNewWindow);
extern int   goWebViewDecideMainFrameResponse(char *uri);
extern void  goWebViewLoadFinished(char *nativeURI);
extern void  goWebViewOnWindowIdle(int idle);
extern int   goWebViewIsAllowedRestoreURL(char *uri);
extern int   goWebViewParseHibernateCheck(char *jsonStr, char *nativeURL, char *lastValidURL, char **outURL, int *outScrollX, int *outScrollY);
extern void  goWebViewFreeOSMemory(void);
extern char *goWebViewBuildLoadFailedHTML(char *failingURI, char *errMsg);
extern char *goWebViewBuildTerminatedHTML(char *currentURI, int reason);

@interface MixtapeWebViewHost : NSObject <NSApplicationDelegate, NSWindowDelegate, WKScriptMessageHandler, WKNavigationDelegate, WKUIDelegate>
@property (strong) NSWindow *window;
@property (strong) WKWebView *webView;
@property (copy) NSString *lastValidURL;
@property (copy) NSString *userAgent;
@property (copy) NSString *hubInitScript;
@property (copy) NSString *localInitScript;
@property (copy) NSString *softIdleEnterJS;
@property (copy) NSString *softIdleExitJS;
@property (copy) NSString *hibernateCheckJS;
@property (assign) BOOL isEphemeral;
@property (assign) int idleSecs;
@property (assign) int hibernateSecs;
@property (assign) BOOL lastOccluded;
@property (assign) BOOL firstLoadDone;
@property (assign) BOOL softIdle;
@property (assign) BOOL hibernated;
@property (assign) BOOL hibernatePending;
@property (assign) uint64_t hibernateCheckGen;
@property (strong) NSTimer *idleTimer;
@property (strong) NSTimer *hibernateTimer;
@property (copy) NSString *hibernatedURL;
@property (assign) int hibernatedScrollX;
@property (assign) int hibernatedScrollY;
@property (assign) BOOL pendingScrollRestore;
@end

static MixtapeWebViewHost *g_host = nil;

static void mixtape_activate_app(void) {
    if (@available(macOS 14.0, *)) {
        [NSApp activate];
    } else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        [NSApp activateIgnoringOtherApps:YES];
#pragma clang diagnostic pop
    }
}

@implementation MixtapeWebViewHost

- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)sender {
    (void)sender;
    return YES;
}

- (void)cancelBackgroundTimers {
    if (self.idleTimer != nil) {
        [self.idleTimer invalidate];
        self.idleTimer = nil;
    }
    if (self.hibernateTimer != nil) {
        [self.hibernateTimer invalidate];
        self.hibernateTimer = nil;
    }
}

- (void)cancelPendingHibernateCheck {
    self.hibernatePending = NO;
    self.hibernateCheckGen += 1;
}

- (void)purgeWebKitCaches {
    [[NSURLCache sharedURLCache] removeAllCachedResponses];
    if (self.isEphemeral) {
        return;
    }
    // Purge only memory and disk caches; NEVER touch cookies or auth storage.
    NSSet<NSString *> *cacheTypes = [NSSet setWithObjects:
        WKWebsiteDataTypeMemoryCache,
        WKWebsiteDataTypeDiskCache,
        nil];
    NSDate *since = [NSDate dateWithTimeIntervalSince1970:0];
    [[WKWebsiteDataStore defaultDataStore] removeDataOfTypes:cacheTypes
                                               modifiedSince:since
                                           completionHandler:^{}];
}

- (WKWebView *)buildConfiguredWebView {
    WKWebViewConfiguration *wvCfg = [[WKWebViewConfiguration alloc] init];
    if (self.isEphemeral) {
        wvCfg.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore];
    } else {
        wvCfg.websiteDataStore = [WKWebsiteDataStore defaultDataStore];
    }

    WKUserContentController *ucc = [[WKUserContentController alloc] init];
    if (self.hubInitScript.length > 0) {
        WKUserScript *script = [[WKUserScript alloc] initWithSource:self.hubInitScript
                                                      injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                   forMainFrameOnly:YES];
        [ucc addUserScript:script];
    }
    if (self.localInitScript.length > 0) {
        WKUserScript *localScript = [[WKUserScript alloc] initWithSource:self.localInitScript
                                                           injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                        forMainFrameOnly:YES];
        [ucc addUserScript:localScript];
    }
    [ucc addScriptMessageHandler:self name:@"mixtape"];
    wvCfg.userContentController = ucc;

    NSRect bounds = self.window != nil ? self.window.contentView.bounds : NSMakeRect(0, 0, 800, 600);
    WKWebView *wv = [[WKWebView alloc] initWithFrame:bounds configuration:wvCfg];
    wv.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
    wv.navigationDelegate = self;
    wv.UIDelegate = self;
    if (self.userAgent.length > 0) {
        wv.customUserAgent = self.userAgent;
    }
    return wv;
}

- (void)releaseWebViewCleanly {
    if (self.webView == nil) {
        return;
    }
    WKWebView *wv = self.webView;
    self.webView = nil;
    [wv stopLoading];
    [wv.configuration.userContentController removeScriptMessageHandlerForName:@"mixtape"];
    wv.navigationDelegate = nil;
    wv.UIDelegate = nil;
    [wv removeFromSuperview];
}

- (void)exitSoftIdle {
    if (!self.softIdle) {
        return;
    }
    self.softIdle = NO;
    if (!self.hibernated && self.webView != nil && self.softIdleExitJS.length > 0) {
        [self.webView evaluateJavaScript:self.softIdleExitJS completionHandler:nil];
    }
    goWebViewOnWindowIdle(0);
}

- (void)wakeFromHibernationWithURL:(NSString *)overrideURL {
    [self cancelBackgroundTimers];
    [self cancelPendingHibernateCheck];
    self.hibernated = NO;
    if (self.softIdle) {
        self.softIdle = NO;
        goWebViewOnWindowIdle(0);
    }

    NSString *targetURL = nil;
    if (overrideURL != nil && overrideURL.length > 0) {
        targetURL = overrideURL;
        self.pendingScrollRestore = NO;
        self.hibernatedScrollX = 0;
        self.hibernatedScrollY = 0;
    } else {
        NSString *candidate = self.hibernatedURL.length > 0 ? self.hibernatedURL : self.lastValidURL;
        if (candidate.length > 0 && goWebViewIsAllowedRestoreURL((char *)[candidate UTF8String]) == 1) {
            targetURL = candidate;
            self.pendingScrollRestore = (self.hibernatedScrollX > 0 || self.hibernatedScrollY > 0);
        } else {
            self.pendingScrollRestore = NO;
            self.hibernatedScrollX = 0;
            self.hibernatedScrollY = 0;
        }
    }
    self.hibernatedURL = nil;

    if (self.webView == nil && self.window != nil) {
        WKWebView *wv = [self buildConfiguredWebView];
        [self.window.contentView addSubview:wv];
        self.webView = wv;
    }
    if (self.webView != nil && targetURL.length > 0) {
        NSURL *url = [NSURL URLWithString:targetURL];
        if (url != nil) {
            if (goWebViewIsAllowedRestoreURL((char *)[targetURL UTF8String]) == 1) {
                self.lastValidURL = targetURL;
            }
            [self.webView loadRequest:[NSURLRequest requestWithURL:url]];
        }
    }
}

- (BOOL)isWindowFocusedAndVisible {
    if (self.window == nil || self.window.isMiniaturized) {
        return NO;
    }
    BOOL visible = (self.window.occlusionState & NSWindowOcclusionStateVisible) != 0;
    return visible && self.window.isKeyWindow;
}

- (void)updateBackgroundTimers {
    if (self.window == nil) {
        return;
    }
    if ([self isWindowFocusedAndVisible]) {
        [self cancelBackgroundTimers];
        [self cancelPendingHibernateCheck];
        if (self.hibernated || self.webView == nil) {
            [self wakeFromHibernationWithURL:nil];
        } else if (self.softIdle) {
            [self exitSoftIdle];
        }
        return;
    }

    if (self.hibernated || !self.firstLoadDone) {
        return;
    }
    if (self.idleSecs > 0 && !self.softIdle && self.idleTimer == nil) {
        self.idleTimer = [NSTimer scheduledTimerWithTimeInterval:(NSTimeInterval)self.idleSecs
                                                          target:self
                                                        selector:@selector(onSoftIdleTimerFired:)
                                                        userInfo:nil
                                                         repeats:NO];
    }
    if (self.hibernateSecs > 0 && !self.hibernatePending && self.hibernateTimer == nil) {
        self.hibernateTimer = [NSTimer scheduledTimerWithTimeInterval:(NSTimeInterval)self.hibernateSecs
                                                               target:self
                                                             selector:@selector(onHibernateTimerFired:)
                                                             userInfo:nil
                                                              repeats:NO];
    }
}

- (void)onSoftIdleTimerFired:(NSTimer *)timer {
    (void)timer;
    self.idleTimer = nil;
    if (self.window == nil || self.webView == nil || self.hibernated || [self isWindowFocusedAndVisible]) {
        return;
    }
    if (!self.softIdle) {
        self.softIdle = YES;
        if (self.softIdleEnterJS.length > 0) {
            [self.webView evaluateJavaScript:self.softIdleEnterJS completionHandler:nil];
        }
        [self purgeWebKitCaches];
        goWebViewOnWindowIdle(1);
    }
}

- (void)rescheduleHibernateTimerIfBackground {
    if (self.hibernateSecs > 0 && self.hibernateTimer == nil && !self.hibernated &&
        self.window != nil && ![self isWindowFocusedAndVisible]) {
        self.hibernateTimer = [NSTimer scheduledTimerWithTimeInterval:(NSTimeInterval)self.hibernateSecs
                                                               target:self
                                                             selector:@selector(onHibernateTimerFired:)
                                                             userInfo:nil
                                                              repeats:NO];
    }
}

- (void)onHibernateTimerFired:(NSTimer *)timer {
    (void)timer;
    self.hibernateTimer = nil;
    if (self.window == nil || self.webView == nil || self.hibernated || self.hibernatePending || [self isWindowFocusedAndVisible]) {
        return;
    }
    if (self.hibernateCheckJS.length == 0) {
        return;
    }
    self.hibernatePending = YES;
    uint64_t reqGen = ++self.hibernateCheckGen;
    WKWebView *targetWV = self.webView;
    __weak MixtapeWebViewHost *weakSelf = self;
    [targetWV evaluateJavaScript:self.hibernateCheckJS completionHandler:^(id result, NSError *error) {
        MixtapeWebViewHost *strongSelf = weakSelf;
        if (strongSelf == nil) {
            return;
        }
        if (reqGen != strongSelf.hibernateCheckGen || !strongSelf.hibernatePending ||
            strongSelf.window == nil || strongSelf.webView != targetWV ||
            strongSelf.hibernated || [strongSelf isWindowFocusedAndVisible]) {
            if (reqGen == strongSelf.hibernateCheckGen) {
                strongSelf.hibernatePending = NO;
            }
            return;
        }
        strongSelf.hibernatePending = NO;

        if (error != nil || ![result isKindOfClass:[NSString class]]) {
            [strongSelf rescheduleHibernateTimerIfBackground];
            return;
        }

        NSString *jsonStr = (NSString *)result;
        NSString *nativeURI = targetWV.URL.absoluteString ?: @"";
        NSString *lastValid = strongSelf.lastValidURL ?: @"";
        char *parsedURL = NULL;
        int scrollX = 0;
        int scrollY = 0;
        int allowHibernate = goWebViewParseHibernateCheck(
            (char *)[jsonStr UTF8String],
            (char *)[nativeURI UTF8String],
            (char *)[lastValid UTF8String],
            &parsedURL,
            &scrollX,
            &scrollY
        );
        if (!allowHibernate || parsedURL == NULL || parsedURL[0] == '\0') {
            if (parsedURL != NULL) {
                free(parsedURL);
            }
            [strongSelf rescheduleHibernateTimerIfBackground];
            return;
        }

        NSString *savedURL = [NSString stringWithUTF8String:parsedURL];
        free(parsedURL);
        if (savedURL.length == 0) {
            [strongSelf rescheduleHibernateTimerIfBackground];
            return;
        }

        if (!strongSelf.softIdle) {
            strongSelf.softIdle = YES;
            goWebViewOnWindowIdle(1);
        }
        [strongSelf cancelBackgroundTimers];

        strongSelf.hibernatedURL = savedURL;
        strongSelf.lastValidURL = savedURL;
        strongSelf.hibernatedScrollX = scrollX;
        strongSelf.hibernatedScrollY = scrollY;
        strongSelf.hibernated = YES;

        // Release WKWebView (and its WebContent process) while keeping NSWindow intact on its Space.
        [strongSelf releaseWebViewCleanly];
        [strongSelf purgeWebKitCaches];
        goWebViewFreeOSMemory();
    }];
}

- (void)onWindowDidBecomeKey:(NSNotification *)notification {
    (void)notification;
    [self updateBackgroundTimers];
}

- (void)onWindowDidResignKey:(NSNotification *)notification {
    (void)notification;
    [self updateBackgroundTimers];
}

- (void)onWindowDidMiniaturize:(NSNotification *)notification {
    (void)notification;
    [self updateBackgroundTimers];
}

- (void)onWindowDidDeminiaturize:(NSNotification *)notification {
    (void)notification;
    if (self.hibernated || self.webView == nil) {
        [self wakeFromHibernationWithURL:nil];
    }
    [self updateBackgroundTimers];
}

- (void)onWindowDidChangeOcclusionState:(NSNotification *)notification {
    (void)notification;
    if (self.window == nil) {
        return;
    }
    BOOL visible = (self.window.occlusionState & NSWindowOcclusionStateVisible) != 0;
    BOOL becameVisible = visible && self.lastOccluded && !self.window.isMiniaturized;
    self.lastOccluded = !visible;
    if (becameVisible && (self.hibernated || self.webView == nil)) {
        [self wakeFromHibernationWithURL:nil];
        return;
    }
    [self updateBackgroundTimers];
}

- (void)windowWillClose:(NSNotification *)notification {
    (void)notification;
    [self cancelBackgroundTimers];
    [self cancelPendingHibernateCheck];
    [[NSNotificationCenter defaultCenter] removeObserver:self];
    [self releaseWebViewCleanly];
    self.window = nil;
}

- (void)userContentController:(WKUserContentController *)userContentController
      didReceiveScriptMessage:(WKScriptMessage *)message {
    (void)userContentController;
    if (self.hibernated || self.webView == nil || !message.frameInfo.isMainFrame) {
        return;
    }
    NSString *bodyStr = nil;
    if ([message.body isKindOfClass:[NSString class]]) {
        bodyStr = (NSString *)message.body;
    } else if ([NSJSONSerialization isValidJSONObject:message.body]) {
        NSData *data = [NSJSONSerialization dataWithJSONObject:message.body options:0 error:nil];
        if (data != nil) {
            bodyStr = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
        }
    }
    if (bodyStr == nil) {
        return;
    }
    NSString *webViewURI = self.webView.URL.absoluteString ?: @"";
    NSString *frameURI = message.frameInfo.request.URL.absoluteString ?: @"";
    goWebViewOnIPC((char *)[bodyStr UTF8String], (char *)[webViewURI UTF8String], (char *)[frameURI UTF8String]);
}

- (void)webView:(WKWebView *)webView
decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    (void)webView;
    if (navigationAction.targetFrame != nil && !navigationAction.targetFrame.isMainFrame) {
        decisionHandler(WKNavigationActionPolicyAllow);
        return;
    }
    NSString *uri = navigationAction.request.URL.absoluteString ?: @"";
    int isNew = (navigationAction.targetFrame == nil) ? 1 : 0;
    int verdict = goWebViewDecideNavigation((char *)[uri UTF8String], isNew);
    if (verdict == 1) {
        decisionHandler(WKNavigationActionPolicyAllow);
    } else if (verdict == 2) {
        decisionHandler(WKNavigationActionPolicyCancel);
        [self.webView loadRequest:navigationAction.request];
    } else {
        decisionHandler(WKNavigationActionPolicyCancel);
    }
}

- (void)webView:(WKWebView *)webView
decidePolicyForNavigationResponse:(WKNavigationResponse *)navigationResponse
decisionHandler:(void (^)(WKNavigationResponsePolicy))decisionHandler {
    (void)webView;
    if (navigationResponse == nil) {
        decisionHandler(WKNavigationResponsePolicyCancel);
        return;
    }
    if (!navigationResponse.isForMainFrame) {
        decisionHandler(WKNavigationResponsePolicyAllow);
        return;
    }
    NSString *uri = navigationResponse.response.URL.absoluteString;
    if (uri == nil || uri.length == 0) {
        decisionHandler(WKNavigationResponsePolicyCancel);
        return;
    }
    int verdict = goWebViewDecideMainFrameResponse((char *)[uri UTF8String]);
    if (verdict == 1) {
        decisionHandler(WKNavigationResponsePolicyAllow);
    } else {
        decisionHandler(WKNavigationResponsePolicyCancel);
    }
}

- (WKWebView *)webView:(WKWebView *)webView
createWebViewWithConfiguration:(WKWebViewConfiguration *)configuration
   forNavigationAction:(WKNavigationAction *)navigationAction
        windowFeatures:(WKWindowFeatures *)windowFeatures {
    (void)webView;
    (void)configuration;
    (void)windowFeatures;
    NSString *uri = navigationAction.request.URL.absoluteString ?: @"";
    int verdict = goWebViewDecideNavigation((char *)[uri UTF8String], 1);
    if (verdict == 2 && navigationAction.request != nil && self.webView != nil) {
        [self.webView loadRequest:navigationAction.request];
    }
    return nil;
}

- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
    (void)navigation;
    if (self.hibernated || webView != self.webView) {
        return;
    }
    NSString *uri = webView.URL.absoluteString ?: @"";
    BOOL isAbout = (webView.URL == nil || [webView.URL.scheme.lowercaseString isEqualToString:@"about"]);
    if (!isAbout && goWebViewIsAllowedRestoreURL((char *)[uri UTF8String]) == 1) {
        self.lastValidURL = uri;
    }
    if (self.pendingScrollRestore) {
        self.pendingScrollRestore = NO;
        if (!isAbout && (self.hibernatedScrollX > 0 || self.hibernatedScrollY > 0)) {
            NSString *scrollJS = [NSString stringWithFormat:@"(function(){try{window.scrollTo(%d,%d);}catch(_){}})();",
                                  self.hibernatedScrollX, self.hibernatedScrollY];
            [webView evaluateJavaScript:scrollJS completionHandler:nil];
        }
        self.hibernatedScrollX = 0;
        self.hibernatedScrollY = 0;
    }
    goWebViewLoadFinished((char *)[uri UTF8String]);
    if (!self.firstLoadDone) {
        self.firstLoadDone = YES;
        [self updateBackgroundTimers];
    }
}

- (void)handleNavigationError:(NSError *)error inWebView:(WKWebView *)webView {
    if (self.hibernated || webView != self.webView) {
        return;
    }
    if (error != nil) {
        if ([error.domain isEqualToString:NSURLErrorDomain] && error.code == NSURLErrorCancelled) {
            return;
        }
        // WebKitErrorFrameLoadInterruptedByPolicyChange == 102,
        // WebKitErrorPlugInWillHandleLoad == 204 in WebKitErrorDomain / WKErrorDomain.
        if (([error.domain isEqualToString:@"WebKitErrorDomain"] || [error.domain isEqualToString:WKErrorDomain]) &&
            (error.code == 102 || error.code == 204)) {
            return;
        }
    }
    NSString *failingURI = nil;
    id failingObj = error.userInfo[NSURLErrorFailingURLErrorKey];
    if ([failingObj isKindOfClass:[NSURL class]]) {
        failingURI = [(NSURL *)failingObj absoluteString];
    }
    if (failingURI == nil || failingURI.length == 0) {
        failingURI = self.lastValidURL ?: (webView.URL.absoluteString ?: @"");
    }
    NSString *errMsg = error.localizedDescription ?: @"";
    char *html = goWebViewBuildLoadFailedHTML((char *)[failingURI UTF8String], (char *)[errMsg UTF8String]);
    if (html != NULL) {
        NSString *htmlStr = [NSString stringWithUTF8String:html];
        free(html);
        if (htmlStr != nil) {
            [webView loadHTMLString:htmlStr baseURL:nil];
        }
    }
}

- (void)webView:(WKWebView *)webView
didFailProvisionalNavigation:(WKNavigation *)navigation
      withError:(NSError *)error {
    (void)navigation;
    [self handleNavigationError:error inWebView:webView];
}

- (void)webView:(WKWebView *)webView
didFailNavigation:(WKNavigation *)navigation
        withError:(NSError *)error {
    (void)navigation;
    [self handleNavigationError:error inWebView:webView];
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
    if (self.hibernated || webView != self.webView) {
        return;
    }
    NSString *uri = self.lastValidURL ?: (webView.URL.absoluteString ?: @"");
    char *html = goWebViewBuildTerminatedHTML((char *)[uri UTF8String], 0);
    if (html != NULL) {
        NSString *htmlStr = [NSString stringWithUTF8String:html];
        free(html);
        if (htmlStr != nil) {
            [webView loadHTMLString:htmlStr baseURL:nil];
        }
    }
}

@end

void mixtape_eval_js(const char *jsUTF8) {
    if (jsUTF8 == NULL) return;
    @autoreleasepool {
        NSString *script = [NSString stringWithUTF8String:jsUTF8];
        dispatch_async(dispatch_get_main_queue(), ^{
            if (g_host != nil && !g_host.hibernated && g_host.webView != nil && script != nil) {
                [g_host.webView evaluateJavaScript:script completionHandler:nil];
            }
        });
    }
}

void mixtape_navigate(const char *urlUTF8) {
    if (urlUTF8 == NULL) return;
    @autoreleasepool {
        NSString *urlStr = [NSString stringWithUTF8String:urlUTF8];
        dispatch_async(dispatch_get_main_queue(), ^{
            if (g_host == nil) {
                return;
            }
            if (g_host.hibernated || g_host.webView == nil) {
                [g_host wakeFromHibernationWithURL:urlStr];
            } else {
                [g_host cancelBackgroundTimers];
                [g_host cancelPendingHibernateCheck];
                [g_host exitSoftIdle];
                if (urlStr != nil) {
                    NSURL *url = [NSURL URLWithString:urlStr];
                    if (url != nil) {
                        [g_host.webView loadRequest:[NSURLRequest requestWithURL:url]];
                    }
                }
            }
            if (g_host.window != nil) {
                [g_host.window deminiaturize:nil];
                [g_host.window makeKeyAndOrderFront:nil];
                mixtape_activate_app();
            }
        });
    }
}

void mixtape_focus(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (g_host == nil) {
                return;
            }
            if (g_host.hibernated || g_host.webView == nil) {
                [g_host wakeFromHibernationWithURL:nil];
            } else {
                [g_host cancelBackgroundTimers];
                [g_host cancelPendingHibernateCheck];
                [g_host exitSoftIdle];
            }
            if (g_host.window != nil) {
                [g_host.window deminiaturize:nil];
                [g_host.window makeKeyAndOrderFront:nil];
                mixtape_activate_app();
            }
        });
    }
}

void mixtape_reload(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (g_host == nil) {
                return;
            }
            if (g_host.hibernated || g_host.webView == nil) {
                [g_host wakeFromHibernationWithURL:nil];
            } else {
                [g_host cancelBackgroundTimers];
                [g_host cancelPendingHibernateCheck];
                [g_host exitSoftIdle];
                NSURL *cur = g_host.webView.URL;
                if ((cur == nil || [cur.scheme.lowercaseString isEqualToString:@"about"]) && g_host.lastValidURL.length > 0) {
                    NSURL *retryURL = [NSURL URLWithString:g_host.lastValidURL];
                    if (retryURL != nil) {
                        [g_host.webView loadRequest:[NSURLRequest requestWithURL:retryURL]];
                    }
                } else {
                    [g_host.webView reload];
                }
            }
            if (g_host.window != nil) {
                [g_host.window deminiaturize:nil];
                [g_host.window makeKeyAndOrderFront:nil];
                mixtape_activate_app();
            }
        });
    }
}

void mixtape_close_window(void) {
    @autoreleasepool {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (g_host != nil && g_host.window != nil) {
                [g_host.window close];
            }
            [NSApp terminate:nil];
        });
    }
}

int mixtape_run_cocoa(const char *titleUTF8,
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
                      double bgB) {
    @autoreleasepool {
        // Bound shared NSURLCache strictly (4 MiB RAM, 16 MiB disk).
        NSURLCache *urlCache = [NSURLCache sharedURLCache];
        urlCache.memoryCapacity = 4 * 1024 * 1024;
        urlCache.diskCapacity = 16 * 1024 * 1024;

        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];

        g_host = [[MixtapeWebViewHost alloc] init];
        g_host.isEphemeral = (isEphemeral != 0);
        g_host.idleSecs = idleSecs;
        g_host.hibernateSecs = hibernateSecs;
        if (userAgentUTF8 != NULL && userAgentUTF8[0] != '\0') {
            g_host.userAgent = [NSString stringWithUTF8String:userAgentUTF8];
        }
        if (initScriptUTF8 != NULL && initScriptUTF8[0] != '\0') {
            g_host.hubInitScript = [NSString stringWithUTF8String:initScriptUTF8];
        }
        if (localInitScriptUTF8 != NULL && localInitScriptUTF8[0] != '\0') {
            g_host.localInitScript = [NSString stringWithUTF8String:localInitScriptUTF8];
        }
        if (softIdleEnterJSUTF8 != NULL && softIdleEnterJSUTF8[0] != '\0') {
            g_host.softIdleEnterJS = [NSString stringWithUTF8String:softIdleEnterJSUTF8];
        }
        if (softIdleExitJSUTF8 != NULL && softIdleExitJSUTF8[0] != '\0') {
            g_host.softIdleExitJS = [NSString stringWithUTF8String:softIdleExitJSUTF8];
        }
        if (hibernateCheckJSUTF8 != NULL && hibernateCheckJSUTF8[0] != '\0') {
            g_host.hibernateCheckJS = [NSString stringWithUTF8String:hibernateCheckJSUTF8];
        }
        [NSApp setDelegate:g_host];

        NSRect frame = NSMakeRect(0, 0, width, height);
        NSWindowStyleMask style = NSWindowStyleMaskTitled |
                                  NSWindowStyleMaskClosable |
                                  NSWindowStyleMaskMiniaturizable;
        if (!nonResizable) {
            style |= NSWindowStyleMaskResizable;
        }
        NSWindow *win = [[NSWindow alloc] initWithContentRect:frame
                                                    styleMask:style
                                                      backing:NSBackingStoreBuffered
                                                        defer:NO];
        win.title = [NSString stringWithUTF8String:titleUTF8];
        win.minSize = NSMakeSize(minWidth, minHeight);
        win.backgroundColor = [NSColor colorWithSRGBRed:bgR green:bgG blue:bgB alpha:1.0];
        if (alwaysOnTop) {
            win.level = NSFloatingWindowLevel;
        }
        win.delegate = g_host;
        [win center];

        g_host.window = win;
        WKWebView *webView = [g_host buildConfiguredWebView];
        [win.contentView addSubview:webView];
        g_host.webView = webView;

        NSNotificationCenter *nc = [NSNotificationCenter defaultCenter];
        [nc addObserver:g_host selector:@selector(onWindowDidChangeOcclusionState:) name:NSWindowDidChangeOcclusionStateNotification object:win];
        [nc addObserver:g_host selector:@selector(onWindowDidResignKey:) name:NSWindowDidResignKeyNotification object:win];
        [nc addObserver:g_host selector:@selector(onWindowDidBecomeKey:) name:NSWindowDidBecomeKeyNotification object:win];
        [nc addObserver:g_host selector:@selector(onWindowDidMiniaturize:) name:NSWindowDidMiniaturizeNotification object:win];
        [nc addObserver:g_host selector:@selector(onWindowDidDeminiaturize:) name:NSWindowDidDeminiaturizeNotification object:win];

        if (initialURLUTF8 != NULL && initialURLUTF8[0] != '\0') {
            NSString *initStr = [NSString stringWithUTF8String:initialURLUTF8];
            if (initStr.length > 0 && goWebViewIsAllowedRestoreURL((char *)[initStr UTF8String]) == 1) {
                g_host.lastValidURL = initStr;
            }
            NSURL *url = [NSURL URLWithString:initStr];
            if (url != nil) {
                [webView loadRequest:[NSURLRequest requestWithURL:url]];
            }
        }

        [win makeKeyAndOrderFront:nil];
        mixtape_activate_app();
        [NSApp run];
    }
    return 0;
}
