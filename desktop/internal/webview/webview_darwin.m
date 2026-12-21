//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <stdlib.h>

extern void  goWebViewOnIPC(char *msgJSON, char *webViewURI, char *frameURI);
extern int   goWebViewDecideNavigation(char *uri, int isNewWindow);
extern int   goWebViewDecideMainFrameResponse(char *uri);
extern void  goWebViewLoadFinished(char *nativeURI);
extern char *goWebViewBuildLoadFailedHTML(char *failingURI, char *errMsg);
extern char *goWebViewBuildTerminatedHTML(char *currentURI, int reason);

@interface MixtapeWebViewHost : NSObject <NSApplicationDelegate, WKScriptMessageHandler, WKNavigationDelegate, WKUIDelegate>
@property (strong) NSWindow *window;
@property (strong) WKWebView *webView;
@property (copy) NSString *lastValidURL;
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

- (void)userContentController:(WKUserContentController *)userContentController
      didReceiveScriptMessage:(WKScriptMessage *)message {
    (void)userContentController;
    if (!message.frameInfo.isMainFrame) {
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
    if (verdict == 2 && navigationAction.request != nil) {
        [self.webView loadRequest:navigationAction.request];
    }
    return nil;
}

- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
    (void)navigation;
    NSString *uri = webView.URL.absoluteString ?: @"";
    if (webView.URL != nil && ![webView.URL.scheme.lowercaseString isEqualToString:@"about"]) {
        self.lastValidURL = uri;
    }
    goWebViewLoadFinished((char *)[uri UTF8String]);
}

- (void)handleNavigationError:(NSError *)error inWebView:(WKWebView *)webView {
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
    NSString *script = [NSString stringWithUTF8String:jsUTF8];
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.webView != nil) {
            [g_host.webView evaluateJavaScript:script completionHandler:nil];
        }
    });
}

void mixtape_navigate(const char *urlUTF8) {
    if (urlUTF8 == NULL) return;
    NSString *urlStr = [NSString stringWithUTF8String:urlUTF8];
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.webView != nil) {
            NSURL *url = [NSURL URLWithString:urlStr];
            if (url != nil) {
                [g_host.webView loadRequest:[NSURLRequest requestWithURL:url]];
            }
        }
        if (g_host != nil && g_host.window != nil) {
            [g_host.window deminiaturize:nil];
            [g_host.window makeKeyAndOrderFront:nil];
            mixtape_activate_app();
        }
    });
}

void mixtape_focus(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.window != nil) {
            [g_host.window deminiaturize:nil];
            [g_host.window makeKeyAndOrderFront:nil];
            mixtape_activate_app();
        }
    });
}

void mixtape_reload(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.webView != nil) {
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
        if (g_host != nil && g_host.window != nil) {
            [g_host.window deminiaturize:nil];
            [g_host.window makeKeyAndOrderFront:nil];
            mixtape_activate_app();
        }
    });
}

void mixtape_close_window(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.window != nil) {
            [g_host.window close];
        }
        [NSApp terminate:nil];
    });
}

int mixtape_run_cocoa(const char *titleUTF8,
                      const char *initialURLUTF8,
                      const char *userAgentUTF8,
                      const char *initScriptUTF8,
                      const char *localInitScriptUTF8,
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
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];

        g_host = [[MixtapeWebViewHost alloc] init];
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
        [win center];

        WKWebViewConfiguration *wvCfg = [[WKWebViewConfiguration alloc] init];
        WKUserContentController *ucc = [[WKUserContentController alloc] init];
        if (initScriptUTF8 != NULL && initScriptUTF8[0] != '\0') {
            NSString *src = [NSString stringWithUTF8String:initScriptUTF8];
            if (src != nil) {
                WKUserScript *script = [[WKUserScript alloc] initWithSource:src
                                                              injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                           forMainFrameOnly:YES];
                [ucc addUserScript:script];
            }
        }
        if (localInitScriptUTF8 != NULL && localInitScriptUTF8[0] != '\0') {
            NSString *localSrc = [NSString stringWithUTF8String:localInitScriptUTF8];
            if (localSrc != nil) {
                WKUserScript *localScript = [[WKUserScript alloc] initWithSource:localSrc
                                                                   injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                                forMainFrameOnly:YES];
                [ucc addUserScript:localScript];
            }
        }
        [ucc addScriptMessageHandler:g_host name:@"mixtape"];
        wvCfg.userContentController = ucc;

        WKWebView *webView = [[WKWebView alloc] initWithFrame:win.contentView.bounds configuration:wvCfg];
        webView.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        webView.navigationDelegate = g_host;
        webView.UIDelegate = g_host;
        if (userAgentUTF8 != NULL && userAgentUTF8[0] != '\0') {
            webView.customUserAgent = [NSString stringWithUTF8String:userAgentUTF8];
        }

        [win.contentView addSubview:webView];
        g_host.window = win;
        g_host.webView = webView;

        if (initialURLUTF8 != NULL && initialURLUTF8[0] != '\0') {
            NSString *initStr = [NSString stringWithUTF8String:initialURLUTF8];
            g_host.lastValidURL = initStr;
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
