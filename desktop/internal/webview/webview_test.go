package webview

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func TestDispatchIPCBridgeNonceAndFrameURLFailClosed(t *testing.T) {
	const (
		hub        = "https://hub.example.ts.net:7443"
		validNonce = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		wrongNonce = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)

	var called atomic.Int32
	evalCh := make(chan string, 8)
	evalFn := func(js string) { evalCh <- js }

	cfg := &Config{
		HubOrigin:   hub,
		BridgeNonce: validNonce,
		OnIPC: func(method, _ string, _ json.RawMessage) (any, error) {
			called.Add(1)
			return map[string]string{"method": method}, nil
		},
	}

	// 1. Untrusted iframe / missing nonce -> dropped fail-closed, OnIPC never invoked.
	dispatchIPC(cfg, `{"id":"1","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)
	// 2. Wrong nonce -> dropped fail-closed, OnIPC never invoked.
	dispatchIPC(cfg, `{"id":"2","nonce":"`+wrongNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)
	// 3. Empty BridgeNonce in config -> dropped fail-closed.
	emptyCfg := &Config{HubOrigin: hub, BridgeNonce: "", OnIPC: cfg.OnIPC}
	dispatchIPC(emptyCfg, `{"id":"3","nonce":"","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)

	time.Sleep(50 * time.Millisecond)
	if called.Load() != 0 {
		t.Fatalf("OnIPC called %d times for missing/wrong nonce, want 0", called.Load())
	}
	select {
	case js := <-evalCh:
		t.Fatalf("unexpected evalJS for invalid nonce: %s", js)
	default:
	}

	// 4. macOS navigation-race mismatch: webViewURI is trusted, frameURI is untrusted artifact -> refused.
	dispatchIPC(cfg, `{"id":"4","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/a/untrusted", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `"security_error"`) || !strings.Contains(js, `false`) {
			t.Fatalf("expected security_error for untrusted frameURI, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for security_error on untrusted frameURI")
	}
	if called.Load() != 0 {
		t.Fatalf("OnIPC called for untrusted frameURI")
	}

	// 5. macOS navigation-race mismatch: empty frameURI -> refused.
	dispatchIPC(cfg, `{"id":"5","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", "", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `"security_error"`) || !strings.Contains(js, `false`) {
			t.Fatalf("expected security_error for empty frameURI, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for security_error on empty frameURI")
	}
	if called.Load() != 0 {
		t.Fatalf("OnIPC called for empty frameURI")
	}

	// 6. Valid nonce + trusted webViewURI + trusted frameURI -> succeeds.
	dispatchIPC(cfg, `{"id":"6","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `true`) || !strings.Contains(js, `"get_status"`) {
			t.Fatalf("expected successful resolve JS, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for valid IPC resolve")
	}
	if called.Load() != 1 {
		t.Fatalf("OnIPC call count = %d, want 1", called.Load())
	}
}

func TestOpenExternalURLValidation(t *testing.T) {
	badURLs := []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"https://",
		"http://",
		"https:///just-a-path",
		"http:///path?x=1",
	}
	for _, u := range badURLs {
		if err := OpenExternalURL(u); err == nil {
			t.Errorf("OpenExternalURL(%q) = nil, want error", u)
		}
	}
}

func TestDecideLinuxNavigationActionSubframeParity(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	var extCalls atomic.Int32
	extCh := make(chan string, 8)
	cfg := &Config{
		WindowMode: policy.ModeHub,
		HubOrigin:  hub,
		OnOpenExternal: func(rawURL string) {
			extCalls.Add(1)
			extCh <- rawURL
		},
	}

	// 1. Same-origin Hub and about:srcdoc allowed immediately without OnOpenExternal.
	for _, u := range []string{hub + "/board", hub + "/board/preview/m1/shot.html", hub + "/a/~g/demo/", "about:blank", "about:srcdoc"} {
		if got := decideLinuxNavigationAction(cfg, u, webkitNavOther, false, false); got != 1 {
			t.Errorf("decideLinuxNavigationAction(%q) = %d, want 1", u, got)
		}
	}

	// 2. Non-user-gesture OTHER/RELOAD/BACK_FORWARD subframe loads (http/https/data/blob)
	// inside ModeHub are deferred to RESPONSE and MUST NOT trigger OnOpenExternal.
	for _, u := range []string{"https://embed.example/widget", "http://127.0.0.1:9999/preview", "data:text/html,<h1>ok</h1>", "blob:https://hub.example.ts.net:7443/abc"} {
		if got := decideLinuxNavigationAction(cfg, u, webkitNavOther, false, false); got != 1 {
			t.Errorf("subframe-deferral decideLinuxNavigationAction(%q) = %d, want 1", u, got)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if extCalls.Load() != 0 {
		t.Fatalf("subframe loads triggered OnOpenExternal %d times, want 0", extCalls.Load())
	}

	// 3. Disallowed schemes (file://, javascript:) NEVER defer even for non-user-gesture OTHER.
	if got := decideLinuxNavigationAction(cfg, "file:///etc/passwd", webkitNavOther, false, false); got != 0 {
		t.Errorf("file:// returned %d, want 0", got)
	}

	// 4. User link clicks to external URLs are blocked in WebView and opened externally.
	if got := decideLinuxNavigationAction(cfg, "https://github.com/n0mahd", webkitNavLinkClicked, true, false); got != 0 {
		t.Errorf("external LINK_CLICKED returned %d, want 0", got)
	}
	select {
	case gotExt := <-extCh:
		if gotExt != "https://github.com/n0mahd" && gotExt != "file:///etc/passwd" {
			t.Errorf("unexpected external URL %q", gotExt)
		}
	case <-time.After(time.Second):
		t.Fatal("expected OnOpenExternal for external LINK_CLICKED")
	}

	// 5. ModeMain stays strictly fail-closed even for non-user-gesture OTHER.
	mainCfg := &Config{WindowMode: policy.ModeMain, MainOrigin: "http://127.0.0.1:41234"}
	if got := decideLinuxNavigationAction(mainCfg, "https://evil.example/", webkitNavOther, false, false); got != 0 {
		t.Errorf("ModeMain external OTHER returned %d, want 0", got)
	}

	// 6. decideMainFrameResponse strictly enforces origin confinement on main-frame responses.
	if got := decideMainFrameResponse(cfg, hub+"/skills"); got != 1 {
		t.Errorf("decideMainFrameResponse(hub) = %d, want 1", got)
	}
	for _, offOrigin := range []string{"https://evil.example/", "data:text/html,xss", "blob:https://hub.example.ts.net:7443/x"} {
		if got := decideMainFrameResponse(cfg, offOrigin); got != 0 {
			t.Errorf("decideMainFrameResponse(%q) = %d, want 0", offOrigin, got)
		}
	}
}

func TestErrorRecoveryHTMLSanitizationAndPinning(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	cfg := &Config{
		WindowMode: policy.ModeHub,
		HubOrigin:  hub,
		InitialURL: hub + "/skills",
		DarkMode:   true,
	}

	// 1. Failing Hub URL renders escaped, CSP-locked HTML with Retry pinned to Hub URL,
	// stripping sensitive query tokens / paths from error detail text.
	doc, retryURI, ok := buildLoadFailedErrorPage(
		cfg,
		hub+"/board",
		`Could not connect to https://hub.example.ts.net:7443/setup/SECRET_TOKEN?code=LEAK <script>alert(1)</script>`,
	)
	if !ok {
		t.Fatal("buildLoadFailedErrorPage returned ok=false for Hub URL")
	}
	if retryURI != hub+"/board" {
		t.Fatalf("retryURI = %q, want %q", retryURI, hub+"/board")
	}
	if strings.Contains(doc, "<script>") {
		t.Fatal("error HTML failed to escape <script> tag")
	}
	if !strings.Contains(doc, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("error HTML missing escaped error text")
	}
	if strings.Contains(doc, "SECRET_TOKEN") || strings.Contains(doc, "LEAK") {
		t.Fatalf("error HTML leaked URL path/query token in error detail:\n%s", doc)
	}
	if !strings.Contains(doc, `default-src 'none'`) {
		t.Fatal("error HTML missing strict CSP")
	}
	if !strings.Contains(doc, `href="`+hub+`/board"`) {
		t.Fatalf("error HTML missing Retry link to %s/board", hub)
	}

	// 2. Off-origin failing URL does NOT replace the current Hub page.
	if _, _, offOK := buildLoadFailedErrorPage(cfg, "https://evil.example/phish", "connection refused"); offOK {
		t.Fatal("buildLoadFailedErrorPage should return ok=false for off-origin failing URI")
	}

	// 3. Web-process termination builds recovery card for crash/OOM and ignores API termination.
	termDoc, termRetry, termOK := buildTerminatedErrorPage(cfg, "about:blank", webProcessCrashed)
	if !termOK || termRetry != hub+"/skills" || !strings.Contains(termDoc, `href="`+hub+`/skills"`) {
		t.Fatalf("buildTerminatedErrorPage(crashed) = (ok=%v, retry=%q)", termOK, termRetry)
	}
	if _, _, apiOK := buildTerminatedErrorPage(cfg, hub+"/", webProcessTerminatedByAPI); apiOK {
		t.Fatal("buildTerminatedErrorPage should ignore webProcessTerminatedByAPI")
	}
}
