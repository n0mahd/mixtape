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

	// 2. Non-user-gesture, non-redirect OTHER/RELOAD/BACK_FORWARD data:/blob: subframes inside
	// ModeHub defer cleanly to RESPONSE without triggering OnOpenExternal or outbound network I/O.
	for _, navType := range []int{webkitNavOther, webkitNavReload, webkitNavBackForward} {
		for _, u := range []string{"data:text/html,<h1>ok</h1>", "blob:https://hub.example.ts.net:7443/abc"} {
			if got := decideLinuxNavigationAction(cfg, u, navType, false, false); got != 1 {
				t.Errorf("subframe-deferral decideLinuxNavigationAction(%q, nav=%d) = %d, want 1", u, navType, got)
			}
		}
	}

	// 3. Off-origin non-user-gesture http/https navigations MUST fail closed (0) immediately
	// at NAVIGATION_ACTION without calling OnOpenExternal (no pre-response network/SSRF leak).
	for _, navType := range []int{webkitNavOther, webkitNavReload, webkitNavBackForward, webkitNavLinkClicked} {
		for _, u := range []string{"https://embed.example/widget", "http://127.0.0.1:9999/preview"} {
			if got := decideLinuxNavigationAction(cfg, u, navType, false, false); got != 0 {
				t.Errorf("non-user-gesture off-origin decideLinuxNavigationAction(%q, nav=%d) = %d, want 0", u, navType, got)
			}
		}
	}

	// 4. Redirects (isRedirect == true) are NEVER deferred, even for data:/blob: in ModeHub.
	for _, u := range []string{"data:text/html,<h1>redir</h1>", "blob:https://hub.example.ts.net:7443/redir", "https://evil.example/redir"} {
		if got := decideLinuxNavigationAction(cfg, u, webkitNavOther, false, true); got != 0 {
			t.Errorf("redirect decideLinuxNavigationAction(%q, isRedirect=true) = %d, want 0", u, got)
		}
	}

	// 5. Disallowed schemes (file://, javascript:) fail closed without triggering OnOpenExternal.
	for _, u := range []string{"file:///etc/passwd", "javascript:alert(1)"} {
		if got := decideLinuxNavigationAction(cfg, u, webkitNavOther, false, false); got != 0 {
			t.Errorf("%q returned %d, want 0", u, got)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if extCalls.Load() != 0 {
		t.Fatalf("non-user-gesture navigations triggered OnOpenExternal %d times, want 0", extCalls.Load())
	}

	// 6. User link clicks to external URLs are blocked in WebView and opened externally.
	if got := decideLinuxNavigationAction(cfg, "https://github.com/n0mahd", webkitNavLinkClicked, true, false); got != 0 {
		t.Errorf("external LINK_CLICKED returned %d, want 0", got)
	}
	select {
	case gotExt := <-extCh:
		if gotExt != "https://github.com/n0mahd" {
			t.Errorf("unexpected external URL %q, want %q", gotExt, "https://github.com/n0mahd")
		}
	case <-time.After(time.Second):
		t.Fatal("expected OnOpenExternal for external LINK_CLICKED")
	}

	// 7. ModeMain stays strictly fail-closed even for non-user-gesture OTHER data:/blob:.
	mainCfg := &Config{WindowMode: policy.ModeMain, MainOrigin: "http://127.0.0.1:41234"}
	for _, u := range []string{"https://evil.example/", "data:text/html,x", "blob:http://127.0.0.1:41234/x"} {
		if got := decideLinuxNavigationAction(mainCfg, u, webkitNavOther, false, false); got != 0 {
			t.Errorf("ModeMain external OTHER(%q) returned %d, want 0", u, got)
		}
	}

	// 8. decideMainFrameResponse strictly enforces origin confinement on main-frame responses.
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

	// 4. sanitizeErrorDetail strips paths/queries/userinfo across Unicode quotes, prefixes,
	// uppercase schemes, IPv6 hosts, and malformed URLs.
	cases := []struct {
		name      string
		in        string
		wantSub   string
		forbidSub []string
	}{
		{
			name:      "glib unicode quotes",
			in:        `Error resolving “https://hub.example/setup/SECRET?code=LEAK”: connection refused.`,
			wantSub:   `“https://hub.example”:`,
			forbidSub: []string{"SECRET", "LEAK", "setup"},
		},
		{
			name:      "prefixed url",
			in:        `request failed url=https://hub.example/setup/SECRET?k=v`,
			wantSub:   `url=https://hub.example`,
			forbidSub: []string{"SECRET", "k=v", "setup"},
		},
		{
			name:      "userinfo stripped",
			in:        `proxy error for https://user:pass@hub.example/x?tok=99.`,
			wantSub:   `https://hub.example.`,
			forbidSub: []string{"user", "pass", "tok=99", "/x"},
		},
		{
			name:      "uppercase scheme",
			in:        `Cannot reach HTTPS://HUB.EXAMPLE/setup/SECRET?k=v`,
			wantSub:   `https://HUB.EXAMPLE`,
			forbidSub: []string{"SECRET", "k=v", "setup"},
		},
		{
			name:      "ipv6 host",
			in:        `failed on https://[::1]:7443/setup/SECRET?k=v`,
			wantSub:   `https://[::1]:7443`,
			forbidSub: []string{"SECRET", "k=v", "setup"},
		},
		{
			name:      "malformed url falls back to redacted placeholder",
			in:        `bad target https://bad%zzhost/setup/SECRET?k=v`,
			wantSub:   `[redacted-url]`,
			forbidSub: []string{"SECRET", "k=v", "bad%zzhost"},
		},
	}
	for _, tc := range cases {
		got := sanitizeErrorDetail(tc.in)
		if !strings.Contains(got, tc.wantSub) {
			t.Errorf("%s: sanitizeErrorDetail(%q) = %q, want substring %q", tc.name, tc.in, got, tc.wantSub)
		}
		for _, bad := range tc.forbidSub {
			if strings.Contains(got, bad) {
				t.Errorf("%s: sanitizeErrorDetail(%q) = %q, leaked forbidden %q", tc.name, tc.in, got, bad)
			}
		}
	}
}

func TestDispatchIPCDualNonceOriginBindingAndArtifactRejection(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
		hubNonce       = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		localNonce     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	var called atomic.Int32
	evalCh := make(chan string, 16)
	evalFn := func(js string) { evalCh <- js }

	cfg := &Config{
		WindowMode:       policy.ModeHub,
		HubOrigin:        hubOrigin,
		LocalOrigin:      localOrigin,
		LocalBase:        localBase,
		ArtifactOrigin:   artifactOrigin,
		ArtifactBase:     artifactBase,
		BridgeNonce:      hubNonce,
		LocalBridgeNonce: localNonce,
		OnIPC: func(method, _ string, _ json.RawMessage) (any, error) {
			called.Add(1)
			return map[string]string{"method": method}, nil
		},
	}

	expectSecurityError := func(name, nonce, method, wvURI, frameURI string, checkFrame bool) {
		t.Helper()
		before := called.Load()
		msg := `{"id":"` + name + `","nonce":"` + nonce + `","method":"` + method + `","params":{}}`
		dispatchIPC(cfg, msg, wvURI, frameURI, checkFrame, evalFn)
		select {
		case js := <-evalCh:
			if !strings.Contains(js, `"security_error"`) || !strings.Contains(js, `false`) {
				t.Errorf("%s: expected security_error resolve, got: %s", name, js)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: timeout waiting for security_error", name)
		}
		if called.Load() != before {
			t.Errorf("%s: OnIPC was unexpectedly called", name)
		}
	}

	expectOK := func(name, nonce, method, wvURI, frameURI string, checkFrame bool) {
		t.Helper()
		before := called.Load()
		msg := `{"id":"` + name + `","nonce":"` + nonce + `","method":"` + method + `","params":{}}`
		dispatchIPC(cfg, msg, wvURI, frameURI, checkFrame, evalFn)
		select {
		case js := <-evalCh:
			if !strings.Contains(js, `true`) || !strings.Contains(js, `"`+method+`"`) {
				t.Errorf("%s: expected OK resolve, got: %s", name, js)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: timeout waiting for OK resolve", name)
		}
		if called.Load() != before+1 {
			t.Errorf("%s: OnIPC call count = %d, want %d", name, called.Load(), before+1)
		}
	}

	// 1. Cross-origin nonce misuse MUST fail closed!
	expectSecurityError("local-nonce-on-hub", localNonce, "get_update_status", hubOrigin+"/skills", hubOrigin+"/skills", true)
	expectSecurityError("local-nonce-on-hub-this-machine", localNonce, "get_status", hubOrigin+policy.ThisMachinePath, hubOrigin+policy.ThisMachinePath, true)
	expectSecurityError("hub-nonce-on-local", hubNonce, "get_update_status", localOrigin+localBase+"/skills", localOrigin+localBase+"/skills", true)
	expectSecurityError("hub-nonce-on-local-this-machine", hubNonce, "get_status", localOrigin+localBase+policy.ThisMachinePath, localOrigin+localBase+policy.ThisMachinePath, true)

	// 2. macOS frameURI mismatch across origins MUST fail closed!
	expectSecurityError("frame-race-hub-vs-local", hubNonce, "get_update_status", hubOrigin+"/skills", localOrigin+localBase+"/skills", true)
	expectSecurityError("frame-race-local-vs-artifact", localNonce, "get_update_status", localOrigin+localBase+"/skills", artifactOrigin+artifactBase+"/index.html", true)

	// 3. ArtifactOrigin MUST reject EVERY method with EITHER nonce!
	for _, m := range []string{"get_status", "get_update_status", "open_hub", "open_local", "local_reachability", "passkey_status", "passkey_get"} {
		expectSecurityError("art-hub-"+m, hubNonce, m, artifactOrigin+artifactBase+policy.ThisMachinePath, artifactOrigin+artifactBase+policy.ThisMachinePath, true)
		expectSecurityError("art-local-"+m, localNonce, m, artifactOrigin+artifactBase+policy.ThisMachinePath, artifactOrigin+artifactBase+policy.ThisMachinePath, true)
	}

	// 4. LocalOrigin MUST reject passkey IPCs and path-gated this-machine IPCs outside /_desktop/this-machine.
	for _, m := range []string{"passkey_status", "passkey_create", "passkey_get"} {
		expectSecurityError("local-passkey-"+m, localNonce, m, localOrigin+localBase+"/", localOrigin+localBase+"/", true)
	}
	expectSecurityError("local-status-wrong-path", localNonce, "get_status", localOrigin+localBase+"/skills", localOrigin+localBase+"/skills", true)

	// 5. Valid origin-bound nonces succeed.
	expectOK("hub-open-local", hubNonce, "open_local", hubOrigin+"/skills", hubOrigin+"/skills", true)
	expectOK("hub-passkey", hubNonce, "passkey_status", hubOrigin+"/signin", hubOrigin+"/signin", true)
	expectOK("local-open-hub", localNonce, "open_hub", localOrigin+localBase+"/skills", localOrigin+localBase+"/skills", true)
	expectOK("local-reachability", localNonce, "local_reachability", localOrigin+localBase+"/skills", localOrigin+localBase+"/skills", true)
	expectOK("local-this-machine", localNonce, "get_status", localOrigin+localBase+policy.ThisMachinePath, localOrigin+localBase+policy.ThisMachinePath, true)

	// 6. Misconfigured identical nonces drop fail-closed without invoking OnIPC.
	dupCfg := &Config{
		WindowMode:       policy.ModeHub,
		HubOrigin:        hubOrigin,
		LocalOrigin:      localOrigin,
		LocalBase:        localBase,
		BridgeNonce:      hubNonce,
		LocalBridgeNonce: hubNonce,
		OnIPC:            cfg.OnIPC,
	}
	beforeDup := called.Load()
	dispatchIPC(dupCfg, `{"id":"dup","nonce":"`+hubNonce+`","method":"get_update_status","params":{}}`, hubOrigin+"/skills", hubOrigin+"/skills", true, evalFn)
	time.Sleep(40 * time.Millisecond)
	if called.Load() != beforeDup {
		t.Fatal("OnIPC called when BridgeNonce == LocalBridgeNonce")
	}
}

func TestDualOriginNavigationAndArtifactOriginWalls(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	var extCalls atomic.Int32
	cfg := &Config{
		WindowMode:     policy.ModeHub,
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
		OnOpenExternal: func(_ string) {
			extCalls.Add(1)
		},
	}

	// 1. Top-frame allows HubOrigin, LocalOrigin + LocalBase, and about:.
	for _, good := range []string{
		hubOrigin + "/skills",
		localOrigin + localBase,
		localOrigin + localBase + "/",
		localOrigin + localBase + "/skills",
		localOrigin + localBase + policy.ThisMachinePath,
		"about:blank",
	} {
		if got := decideNavigation(cfg, good, false); got != 1 {
			t.Errorf("decideNavigation(%q) = %d, want 1", good, got)
		}
		if got := decideLinuxNavigationAction(cfg, good, webkitNavLinkClicked, true, false); got != 1 {
			t.Errorf("decideLinuxNavigationAction(%q) = %d, want 1", good, got)
		}
		if got := decideMainFrameResponse(cfg, good); got != 1 {
			t.Errorf("decideMainFrameResponse(%q) = %d, want 1", good, got)
		}
	}

	// 2. Top-frame MUST NEVER allow ArtifactOrigin (neither via decideNavigation nor decideMainFrameResponse),
	// and MUST NOT open ArtifactOrigin in the external browser.
	artURL := artifactOrigin + artifactBase + "/demo/index.html"
	if got := decideNavigation(cfg, artURL, false); got != 0 {
		t.Errorf("decideNavigation(ArtifactOrigin) = %d, want 0", got)
	}
	if got := decideNavigation(cfg, artURL, true); got != 0 {
		t.Errorf("decideNavigation(ArtifactOrigin, newWindow) = %d, want 0", got)
	}
	if got := decideMainFrameResponse(cfg, artURL); got != 0 {
		t.Errorf("decideMainFrameResponse(ArtifactOrigin) = %d, want 0", got)
	}
	if got := decideMainFrameResponse(cfg, artifactOrigin+"/"); got != 0 {
		t.Errorf("decideMainFrameResponse(ArtifactOrigin root) = %d, want 0", got)
	}

	// 3. Linux subframe deferral: non-user-gesture, non-redirect OTHER/RELOAD/BACK_FORWARD
	// targeting ArtifactOrigin + ArtifactBase defers (1) to RESPONSE; redirects, user clicks,
	// and wrong ArtifactBase fail closed (0).
	for _, navType := range []int{webkitNavOther, webkitNavReload, webkitNavBackForward} {
		if got := decideLinuxNavigationAction(cfg, artURL, navType, false, false); got != 1 {
			t.Errorf("subframe deferral decideLinuxNavigationAction(ArtifactOrigin, nav=%d) = %d, want 1", navType, got)
		}
	}
	if got := decideLinuxNavigationAction(cfg, artURL, webkitNavOther, false, true); got != 0 {
		t.Errorf("redirect to ArtifactOrigin returned %d, want 0", got)
	}
	if got := decideLinuxNavigationAction(cfg, artURL, webkitNavLinkClicked, true, false); got != 0 {
		t.Errorf("user click to ArtifactOrigin returned %d, want 0", got)
	}
	if got := decideLinuxNavigationAction(cfg, artifactOrigin+"/wrongbase/index.html", webkitNavOther, false, false); got != 0 {
		t.Errorf("wrong ArtifactBase returned %d, want 0", got)
	}

	// 4. LocalOrigin with wrong base or traversal MUST be blocked on top-frame.
	for _, badLocal := range []string{
		localOrigin + "/",
		localOrigin + "/wrongbase/skills",
		localOrigin + localBase + "/../other",
		localOrigin + localBase + "/%252e%252e/other",
	} {
		if got := decideMainFrameResponse(cfg, badLocal); got != 0 {
			t.Errorf("decideMainFrameResponse(%q) = %d, want 0", badLocal, got)
		}
	}

	// 5. New-window targeting LocalOrigin + LocalBase + /_desktop/this-machine opens in same window (2).
	if got := decideNavigation(cfg, localOrigin+localBase+policy.ThisMachinePath, true); got != 2 {
		t.Errorf("decideNavigation(LocalThisMachine, newWindow) = %d, want 2", got)
	}

	time.Sleep(30 * time.Millisecond)
	if extCalls.Load() != 0 {
		t.Fatalf("OnOpenExternal called %d times for ArtifactOrigin / internal navigations, want 0", extCalls.Load())
	}
}

func TestEnhancedOfflineRecoveryCardWithLocalMixtape(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	cfg := &Config{
		WindowMode:     policy.ModeHub,
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
		InitialURL:     hubOrigin + "/skills",
		DarkMode:       true,
	}

	// 1. Failing HubOrigin navigation while LocalOrigin+LocalBase is active renders primary
	// "Back to Local Mixtape" and secondary "Try Hub again" with strict CSP and URL redaction.
	doc, retryURI, ok := buildLoadFailedErrorPage(
		cfg,
		hubOrigin+"/board",
		"Connection refused talking to "+hubOrigin+"/setup/SECRET_TOKEN?code=LEAK and "+localOrigin+localBase+"/secret-leak <script>alert(1)</script>",
	)
	if !ok {
		t.Fatal("buildLoadFailedErrorPage returned ok=false")
	}
	if retryURI != hubOrigin+"/board" {
		t.Fatalf("retryURI = %q, want %q", retryURI, hubOrigin+"/board")
	}
	wantLocalHref := `href="` + localOrigin + localBase + `/"`
	if !strings.Contains(doc, wantLocalHref+`>Back to Local Mixtape</a>`) {
		t.Fatalf("error card missing Back to Local Mixtape button pointing to %s:\n%s", wantLocalHref, doc)
	}
	if !strings.Contains(doc, `href="`+hubOrigin+`/board">Try Hub again</a>`) {
		t.Fatalf("error card missing Try Hub again button:\n%s", doc)
	}
	if !strings.Contains(doc, `default-src 'none'`) {
		t.Fatal("error card missing strict CSP")
	}
	if strings.Contains(doc, "<script>") {
		t.Fatal("error card failed to escape <script>")
	}
	if strings.Contains(doc, "SECRET_TOKEN") || strings.Contains(doc, "LEAK") || strings.Contains(doc, "secret-leak") {
		t.Fatalf("error card leaked sensitive URL path/query in error detail:\n%s", doc)
	}

	// 2. Failing ArtifactOrigin navigation MUST NOT replace the current page.
	if _, _, artOK := buildLoadFailedErrorPage(cfg, artifactOrigin+artifactBase+"/demo/index.html", "err"); artOK {
		t.Fatal("buildLoadFailedErrorPage should return ok=false for ArtifactOrigin")
	}
}

func TestDecideMainFrameResponseFailClosedMatrix(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
		mainOrigin     = "http://127.0.0.1:49999"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	hubCfg := &Config{
		WindowMode:     policy.ModeHub,
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
	}

	// Nil config or empty/malformed URI must fail closed.
	if got := decideMainFrameResponse(nil, hubOrigin+"/skills"); got != 0 {
		t.Errorf("decideMainFrameResponse(nil, hub) = %d, want 0", got)
	}
	for _, bad := range []string{"", "   ", "://bad-url", "javascript:alert(1)", "file:///etc/passwd"} {
		if got := decideMainFrameResponse(hubCfg, bad); got != 0 {
			t.Errorf("decideMainFrameResponse(hubCfg, %q) = %d, want 0", bad, got)
		}
	}

	// Allowed Hub/Local/about responses on main frame.
	for _, allowed := range []string{
		hubOrigin + "/",
		hubOrigin + "/skills",
		localOrigin + localBase,
		localOrigin + localBase + "/",
		localOrigin + localBase + policy.ThisMachinePath,
		"about:blank",
	} {
		if got := decideMainFrameResponse(hubCfg, allowed); got != 1 {
			t.Errorf("decideMainFrameResponse(hubCfg, %q) = %d, want 1", allowed, got)
		}
	}

	// ArtifactOrigin and off-origin responses must be refused on main frame.
	for _, denied := range []string{
		artifactOrigin + "/",
		artifactOrigin + artifactBase + "/",
		artifactOrigin + artifactBase + "/demo/index.html",
		"https://evil.example/",
		"http://127.0.0.1:9999/",
		localOrigin + "/",
		localOrigin + "/wrong-base/",
		"data:text/html,<h1>xss</h1>",
		"blob:" + hubOrigin + "/abc",
	} {
		if got := decideMainFrameResponse(hubCfg, denied); got != 0 {
			t.Errorf("decideMainFrameResponse(hubCfg, %q) = %d, want 0", denied, got)
		}
	}

	// ModeMain allows MainOrigin and about:, refuses HubOrigin/LocalOrigin/ArtifactOrigin/off-origin.
	mainCfg := &Config{
		WindowMode:     policy.ModeMain,
		MainOrigin:     mainOrigin,
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
	}
	if got := decideMainFrameResponse(mainCfg, mainOrigin+"/"); got != 1 {
		t.Errorf("decideMainFrameResponse(mainCfg, mainOrigin) = %d, want 1", got)
	}
	for _, denied := range []string{
		hubOrigin + "/",
		localOrigin + localBase + "/",
		artifactOrigin + artifactBase + "/index.html",
		"https://evil.example/",
	} {
		if got := decideMainFrameResponse(mainCfg, denied); got != 0 {
			t.Errorf("decideMainFrameResponse(mainCfg, %q) = %d, want 0", denied, got)
		}
	}
}

func TestResolveHibernationTimeouts(t *testing.T) {
	env := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}

	// Defaults in ModeHub.
	idle, hib := resolveHibernationTimeouts(policy.ModeHub, env(nil))
	if idle != 30 || hib != 300 {
		t.Fatalf("ModeHub default timeouts = (%d, %d), want (30, 300)", idle, hib)
	}

	// Custom values & explicit 0 disable.
	idle, hib = resolveHibernationTimeouts(policy.ModeHub, env(map[string]string{
		"MIXTAPE_IDLE_SECS":      "1",
		"MIXTAPE_HIBERNATE_SECS": "2",
	}))
	if idle != 1 || hib != 2 {
		t.Fatalf("ModeHub custom timeouts = (%d, %d), want (1, 2)", idle, hib)
	}

	idle, hib = resolveHibernationTimeouts(policy.ModeHub, env(map[string]string{
		"MIXTAPE_IDLE_SECS":      "0",
		"MIXTAPE_HIBERNATE_SECS": "0",
	}))
	if idle != 0 || hib != 0 {
		t.Fatalf("ModeHub disabled timeouts = (%d, %d), want (0, 0)", idle, hib)
	}

	// Invalid or negative values fall back to defaults.
	idle, hib = resolveHibernationTimeouts(policy.ModeHub, env(map[string]string{
		"MIXTAPE_IDLE_SECS":      "-5",
		"MIXTAPE_HIBERNATE_SECS": "abc",
	}))
	if idle != 30 || hib != 300 {
		t.Fatalf("ModeHub invalid timeouts = (%d, %d), want (30, 300)", idle, hib)
	}

	// Non-Hub modes NEVER hibernate regardless of env.
	for _, mode := range []policy.WindowMode{policy.ModeMain, policy.ModePasskeyPrompt} {
		idle, hib = resolveHibernationTimeouts(mode, env(map[string]string{
			"MIXTAPE_IDLE_SECS":      "1",
			"MIXTAPE_HIBERNATE_SECS": "2",
		}))
		if idle != 0 || hib != 0 {
			t.Fatalf("%s timeouts = (%d, %d), want (0, 0)", mode, idle, hib)
		}
	}
}

func TestResolveHibernateCheckSecurityAndGuards(t *testing.T) {
	const (
		hubOrigin      = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	cfg := &Config{
		WindowMode:     policy.ModeHub,
		HubOrigin:      hubOrigin,
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
	}

	// Verify hibernateCheckJS checks all three busy/unsaved guards and never reads location.href.
	for _, want := range []string{
		"__MIXTAPE_PASSKEY_BUSY__",
		"__MIXTAPE_HAS_UNSAVED_STATE__",
		"__MIXTAPE_DESKTOP_FORM_DIRTY__",
	} {
		if !strings.Contains(hibernateCheckJS, want) {
			t.Errorf("hibernateCheckJS missing guard %q", want)
		}
	}
	if strings.Contains(hibernateCheckJS, "location.href") {
		t.Error("hibernateCheckJS must not read untrusted location.href from page JS")
	}

	// 1. Normal idle Hub page with scroll coordinates: trusted nativeURL wins; any poisoned JS url is ignored.
	u, sx, sy, ok := resolveHibernateCheck(
		cfg,
		`{"busy":false,"url":"https://evil.example/phish","scrollX":12,"scrollY":420}`,
		hubOrigin+"/skills",
		hubOrigin+"/",
	)
	if !ok || u != hubOrigin+"/skills" || sx != 12 || sy != 420 {
		t.Fatalf("resolveHibernateCheck(hub + poisoned JS url) = (%q, %d, %d, %t)", u, sx, sy, ok)
	}

	// 2. Normal idle LocalOrigin+LocalBase page is allowed; scroll is clamped.
	localPage := localOrigin + localBase + "/skills"
	u, sx, sy, ok = resolveHibernateCheck(
		cfg,
		`{"busy":false,"scrollX":-10,"scrollY":9999999}`,
		localPage,
		hubOrigin+"/",
	)
	if !ok || u != localPage || sx != 0 || sy != maxScrollRestorePX {
		t.Fatalf("resolveHibernateCheck(local clamped) = (%q, %d, %d, %t)", u, sx, sy, ok)
	}

	// 3. Busy page (passkey ceremony or unsaved form) must refuse hibernation.
	if _, _, _, busyOK := resolveHibernateCheck(cfg, `{"busy":true,"scrollX":0,"scrollY":100}`, hubOrigin+"/skills/new", hubOrigin+"/"); busyOK {
		t.Fatal("resolveHibernateCheck(busy=true) = ok, want false")
	}

	// 4. Malformed JSON or nil config fails closed (skips hibernation).
	if _, _, _, badOK := resolveHibernateCheck(cfg, `not-json`, hubOrigin+"/skills", hubOrigin+"/"); badOK {
		t.Fatal("resolveHibernateCheck(malformed) = ok, want false")
	}
	if _, _, _, nilOK := resolveHibernateCheck(nil, `{"busy":false,"scrollX":0,"scrollY":0}`, hubOrigin+"/skills", hubOrigin+"/"); nilOK {
		t.Fatal("resolveHibernateCheck(nil cfg) = ok, want false")
	}

	// 5. Poisoned / off-origin / ArtifactOrigin / non-http(s) nativeURL MUST NOT be returned.
	//    When a validated lastValidURL exists, fall back cleanly with scroll zeroed.
	//    When lastValidURL is also untrusted or empty, refuse hibernation (ok=false).
	untrustedURLs := []string{
		"",
		"about:blank",
		"about:srcdoc",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<h1>xss</h1>",
		"https://evil.example/steal",
		"http://127.0.0.1:9999/other",
		"https://user:pass@hub.example.ts.net:7443/skills",
		localOrigin + "/",
		localOrigin + "/wrongbase/skills",
		localOrigin + localBase + "/../escape",
		artifactOrigin + "/",
		artifactOrigin + artifactBase + "/demo/index.html",
	}
	for _, bad := range untrustedURLs {
		if _, vok := validateHibernateRestoreURL(cfg, bad); vok {
			t.Errorf("validateHibernateRestoreURL(%q) = true, want false", bad)
		}
		// With valid fallback -> returns fallback with scroll (0, 0).
		gotURL, gotX, gotY, gotOK := resolveHibernateCheck(cfg, `{"busy":false,"scrollX":50,"scrollY":200}`, bad, hubOrigin+"/board")
		if !gotOK || gotURL != hubOrigin+"/board" || gotX != 0 || gotY != 0 {
			t.Errorf("resolveHibernateCheck(bad=%q, valid fallback) = (%q, %d, %d, %t), want (%q, 0, 0, true)",
				bad, gotURL, gotX, gotY, gotOK, hubOrigin+"/board")
		}
		// With untrusted fallback -> skips hibernation cleanly (ok=false).
		if gotURL, _, _, gotOK := resolveHibernateCheck(cfg, `{"busy":false,"scrollX":0,"scrollY":0}`, bad, bad); gotOK {
			t.Errorf("resolveHibernateCheck(bad=%q, bad fallback) = (%q, ok=true), want ok=false", bad, gotURL)
		}
	}
}
