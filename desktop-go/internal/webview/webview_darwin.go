//go:build darwin

package webview

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#include <stdlib.h>

extern void goWebViewOnIPC(char *msgJSON, char *nativeURI);
extern int  goWebViewDecideNavigation(char *uri, int isNewWindow);
extern void goWebViewLoadFinished(char *nativeURI);

@interface MixtapeWebViewHost : NSObject <NSApplicationDelegate, WKScriptMessageHandler, WKNavigationDelegate, WKUIDelegate>
@property (strong) NSWindow *window;
@property (strong) WKWebView *webView;
@end

static MixtapeWebViewHost *g_host = nil;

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
    NSString *uri = self.webView.URL.absoluteString ?: @"";
    goWebViewOnIPC((char *)[bodyStr UTF8String], (char *)[uri UTF8String]);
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
    goWebViewLoadFinished((char *)[uri UTF8String]);
}

@end

static void mixtape_eval_js(const char *jsUTF8) {
    if (jsUTF8 == NULL) return;
    NSString *script = [NSString stringWithUTF8String:jsUTF8];
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.webView != nil) {
            [g_host.webView evaluateJavaScript:script completionHandler:nil];
        }
    });
}

static void mixtape_close_window(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (g_host != nil && g_host.window != nil) {
            [g_host.window close];
        }
        [NSApp terminate:nil];
    });
}

static int mixtape_run_cocoa(const char *titleUTF8,
                             const char *initialURLUTF8,
                             const char *userAgentUTF8,
                             const char *initScriptUTF8,
                             int width,
                             int height,
                             int minWidth,
                             int minHeight,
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
                                  NSWindowStyleMaskMiniaturizable |
                                  NSWindowStyleMaskResizable;
        NSWindow *win = [[NSWindow alloc] initWithContentRect:frame
                                                    styleMask:style
                                                      backing:NSBackingStoreBuffered
                                                        defer:NO];
        win.title = [NSString stringWithUTF8String:titleUTF8];
        win.minSize = NSMakeSize(minWidth, minHeight);
        win.backgroundColor = [NSColor colorWithSRGBRed:bgR green:bgG blue:bgB alpha:1.0];
        [win center];

        WKWebViewConfiguration *wvCfg = [[WKWebViewConfiguration alloc] init];
        WKUserContentController *ucc = [[WKUserContentController alloc] init];
        if (initScriptUTF8 != NULL && initScriptUTF8[0] != '\0') {
            NSString *src = [NSString stringWithUTF8String:initScriptUTF8];
            WKUserScript *script = [[WKUserScript alloc] initWithSource:src
                                                          injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                       forMainFrameOnly:YES];
            [ucc addUserScript:script];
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
            NSURL *url = [NSURL URLWithString:[NSString stringWithUTF8String:initialURLUTF8]];
            if (url != nil) {
                [webView loadRequest:[NSURLRequest requestWithURL:url]];
            }
        }

        [win makeKeyAndOrderFront:nil];
        [NSApp activateIgnoringOtherApps:YES];
        [NSApp run];
    }
    return 0;
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

var (
	activeMu  sync.RWMutex
	activeCfg *Config
)

//export goWebViewOnIPC
func goWebViewOnIPC(msgJSON *C.char, nativeURI *C.char) {
	rawMsg := C.GoString(msgJSON)
	uri := C.GoString(nativeURI)

	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg == nil {
		return
	}

	var env ipcEnvelope
	if err := json.Unmarshal([]byte(rawMsg), &env); err != nil || env.ID == "" {
		return
	}

	go func(id, method, pageURL string, params json.RawMessage) {
		if err := policy.VerifyMethodOrigin(method, pageURL, cfg.HubOrigin); err != nil {
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    "security_error",
				"domName": "SecurityError",
			}))
			return
		}
		if cfg.OnIPC == nil {
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   "IPC handler unavailable",
				"code":    "not_allowed",
				"domName": "NotAllowedError",
			}))
			return
		}
		res, err := cfg.OnIPC(method, pageURL, params)
		if err != nil {
			code := "not_allowed"
			domName := "NotAllowedError"
			if errors.Is(err, policy.ErrSecurity) {
				code = "security_error"
				domName = "SecurityError"
			}
			evalJS(formatResolveJS(id, false, map[string]string{
				"error":   err.Error(),
				"code":    code,
				"domName": domName,
			}))
			return
		}
		evalJS(formatResolveJS(id, true, res))
	}(env.ID, env.Method, uri, env.Params)
}

//export goWebViewDecideNavigation
func goWebViewDecideNavigation(rawURI *C.char, isNewWindow C.int) C.int {
	uriStr := C.GoString(rawURI)
	activeMu.RLock()
	cfg := activeCfg
	activeMu.RUnlock()
	if cfg == nil {
		return 0
	}
	u, err := url.Parse(uriStr)
	if err != nil {
		return 0
	}
	if isNewWindow != 0 {
		if policy.IsThisMachine(u, cfg.HubOrigin) {
			return 2
		}
		if cfg.OnOpenExternal != nil {
			go cfg.OnOpenExternal(uriStr)
		}
		return 0
	}
	if policy.OnHub(u, cfg.HubOrigin) || strings.EqualFold(u.Scheme, "about") {
		return 1
	}
	if cfg.OnOpenExternal != nil {
		go cfg.OnOpenExternal(uriStr)
	}
	return 0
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

func evalJS(js string) {
	cJS := C.CString(js)
	defer C.free(unsafe.Pointer(cJS))
	C.mixtape_eval_js(cJS)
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

	cTitle := C.CString(cfg.Title)
	cURL := C.CString(cfg.InitialURL)
	cUA := C.CString(cfg.UserAgent)
	cScript := C.CString(cfg.InitScript)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cUA))
	defer C.free(unsafe.Pointer(cScript))

	C.mixtape_run_cocoa(
		cTitle, cURL, cUA, cScript,
		C.int(cfg.Width), C.int(cfg.Height),
		C.int(cfg.MinWidth), C.int(cfg.MinHeight),
		C.double(bgR), C.double(bgG), C.double(bgB),
	)
	return nil
}
