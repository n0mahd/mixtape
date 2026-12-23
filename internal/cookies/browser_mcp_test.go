//go:build unix

package cookies

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCDPMethodCall struct {
	Method string
	Params map[string]any
}

type fakeBrowserCDP struct {
	t    *testing.T
	ln   net.Listener
	port uint16

	mu           sync.Mutex
	calls        []fakeCDPMethodCall
	currentURL   string
	currentTitle string
	redirectMap  map[string]string
	clickURL     string
	enterURL     string
	axNodes      []map[string]any
	domAttrs     map[int64][]string
	screenshot   []byte
	closed       bool
	wg           sync.WaitGroup
}

func startFakeBrowserCDP(t *testing.T) *fakeBrowserCDP {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	f := &fakeBrowserCDP{
		t:            t,
		ln:           ln,
		port:         mustTCPPort(t, ln.Addr()),
		currentURL:   "about:blank",
		currentTitle: "",
		redirectMap:  make(map[string]string),
		domAttrs:     make(map[int64][]string),
		screenshot:   []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00},
	}
	f.wg.Add(1)
	go f.serve()
	t.Cleanup(func() {
		f.Close()
	})
	return f
}

func (f *fakeBrowserCDP) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	f.mu.Unlock()
	closeQuietly(f.ln)
	f.wg.Wait()
}

func (f *fakeBrowserCDP) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.Method
	}
	return out
}

func (f *fakeBrowserCDP) recordedCalls() []fakeCDPMethodCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeCDPMethodCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeBrowserCDP) setState(urlStr, title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentURL = urlStr
	f.currentTitle = title
}

func (f *fakeBrowserCDP) url() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.currentURL
}

func (f *fakeBrowserCDP) serve() {
	defer f.wg.Done()
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go func(c net.Conn) {
			defer f.wg.Done()
			defer closeQuietly(c)
			f.handleConn(c)
		}(conn)
	}
}

func (f *fakeBrowserCDP) handleConn(conn net.Conn) {
	path, headers := readHTTPHead(f.t, conn)
	if path == "/json/version" {
		body := fmt.Sprintf(
			`{"Browser":"Chromium/136.0.0.0","webSocketDebuggerUrl":"ws://127.0.0.1:%d/devtools/browser/fake-browser-1"}`,
			f.port,
		)
		resp := fmt.Sprintf(
			"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			len(body), body,
		)
		if err := writeAll(conn, []byte(resp)); err != nil {
			f.t.Errorf("write /json/version: %v", err)
		}
		return
	}
	if path != "/devtools/browser/fake-browser-1" {
		if err := writeAll(conn, []byte("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")); err != nil {
			f.t.Errorf("write 404: %v", err)
		}
		return
	}

	upgradeTestWS(f.t, conn, headers, false)
	for {
		_, op, payload, _, err := readClientWSFrame(conn)
		if err != nil {
			return
		}
		if op == OpClose {
			return
		}
		if op != OpText {
			continue
		}
		var req struct {
			ID        uint64         `json:"id"`
			Method    string         `json:"method"`
			Params    map[string]any `json:"params"`
			SessionID string         `json:"sessionId"`
		}
		if jErr := json.Unmarshal(payload, &req); jErr != nil {
			return
		}
		result := f.dispatchCDP(req.Method, req.Params)
		respBytes, mErr := json.Marshal(map[string]any{
			"id":     req.ID,
			"result": result,
		})
		if mErr != nil {
			return
		}
		if wErr := writeServerWSFrame(conn, true, OpText, respBytes); wErr != nil {
			return
		}
	}
}

func (f *fakeBrowserCDP) dispatchCDP(method string, params map[string]any) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	copied := make(map[string]any, len(params))
	for k, v := range params {
		copied[k] = v
	}
	f.calls = append(f.calls, fakeCDPMethodCall{Method: method, Params: copied})

	switch method {
	case "Target.getTargets":
		return map[string]any{
			"targetInfos": []map[string]any{
				{"targetId": "page-1", "type": "page", "url": f.currentURL, "title": f.currentTitle},
			},
		}
	case "Target.attachToTarget":
		return map[string]any{"sessionId": "sess-1"}
	case "Target.getTargetInfo":
		return map[string]any{
			"targetInfo": map[string]any{
				"targetId": "page-1",
				"type":     "page",
				"url":      f.currentURL,
				"title":    f.currentTitle,
			},
		}
	case "Page.navigate":
		target := asString(params["url"])
		if redir, ok := f.redirectMap[target]; ok {
			f.currentURL = redir
		} else {
			f.currentURL = target
		}
		if f.currentURL == "about:blank" {
			f.currentTitle = ""
		}
		return map[string]any{"frameId": "frame-1"}
	case "Page.getFrameTree":
		return map[string]any{
			"frameTree": map[string]any{
				"frame": map[string]any{
					"id":  "frame-1",
					"url": f.currentURL,
				},
			},
		}
	case "Accessibility.getFullAXTree":
		return map[string]any{"nodes": f.axNodes}
	case "DOM.describeNode":
		nodeID := int64(asFloat(params["backendNodeId"]))
		return map[string]any{
			"node": map[string]any{
				"attributes": f.domAttrs[nodeID],
			},
		}
	case "DOM.scrollIntoViewIfNeeded", "DOM.focus", "Input.insertText":
		return map[string]any{}
	case "DOM.getBoxModel":
		return map[string]any{
			"model": map[string]any{
				"content": []float64{10, 20, 110, 20, 110, 60, 10, 60},
			},
		}
	case "Input.dispatchMouseEvent":
		if asString(params["type"]) == "mouseReleased" && f.clickURL != "" {
			f.currentURL = f.clickURL
			f.clickURL = ""
		}
		return map[string]any{}
	case "Input.dispatchKeyEvent":
		if asString(params["type"]) == "keyUp" && asString(params["key"]) == "Enter" && f.enterURL != "" {
			f.currentURL = f.enterURL
			f.enterURL = ""
		}
		return map[string]any{}
	case "Page.captureScreenshot":
		return map[string]any{
			"data": base64.StdEncoding.EncodeToString(f.screenshot),
		}
	default:
		return map[string]any{}
	}
}

func assertNoForbiddenCDPMethods(t *testing.T, methods []string) {
	t.Helper()
	forbiddenPrefixes := []string{"Runtime.", "Network.", "Storage.", "Debugger."}
	for _, m := range methods {
		for _, pfx := range forbiddenPrefixes {
			if strings.HasPrefix(m, pfx) {
				t.Fatalf("forbidden CDP method %q was sent over the wire (all=%v)", m, methods)
			}
		}
		if m == "Page.getResourceContent" {
			t.Fatalf("forbidden CDP method %q was sent over the wire", m)
		}
	}
}

func writeTestSinkState(t *testing.T, path string, domains ...string) {
	t.Helper()
	injected := make([]InjectedCookie, 0, len(domains))
	for _, d := range domains {
		injected = append(injected, InjectedCookie{
			Key: CookieKey{Domain: d, Name: "session_secret_cookie_name", Path: "/"},
		})
	}
	st := SinkState{AppliedGen: 1, Injected: injected}
	if err := st.Save(path); err != nil {
		t.Fatalf("save sink state: %v", err)
	}
}

func callMCPTool(t *testing.T, srv *BrowserMCPServer, name string, args map[string]any) (text string, isErr bool, raw map[string]any) {
	t.Helper()
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	respBytes, send := srv.handleRPC(context.Background(), reqBytes)
	if !send {
		t.Fatalf("expected RPC response for tool %s", name)
	}
	var parsed map[string]any
	if jErr := json.Unmarshal(respBytes, &parsed); jErr != nil {
		t.Fatalf("unmarshal response: %v (%s)", jErr, string(respBytes))
	}
	if parsed["error"] != nil {
		t.Fatalf("unexpected JSON-RPC error for %s: %v", name, parsed["error"])
	}
	res := asMap(parsed["result"])
	var errFlag bool
	if b, ok := res["isError"].(bool); ok {
		errFlag = b
	}
	content := asSlice(res["content"])
	if len(content) > 0 {
		first := asMap(content[0])
		text = asString(first["text"])
	}
	return text, errFlag, res
}

func TestBrowserMCPAllowlistSSRFAndHubHostBlocks(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "cookies.json")
	// Even if hub.example.com somehow appeared in cookies.json, hubHost MUST still block it.
	writeTestSinkState(t, stateFile, "app.example.com", "hub.example.com", "rebind.example.com")

	cdp := startFakeBrowserCDP(t)
	srv, err := NewBrowserMCPServer(BrowserMCPConfig{
		CDPPort:     cdp.port,
		StateFile:   stateFile,
		HubHost:     "https://hub.example.com:8443",
		PostNavWait: time.Millisecond,
		LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "app.example.com", "sub.app.example.com":
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			case "rebind.example.com":
				return []netip.Addr{netip.MustParseAddr("100.64.0.1")}, nil
			default:
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("NewBrowserMCPServer: %v", err)
	}
	defer func() {
		if cErr := srv.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	blockedURLs := []string{
		"https://evil.example.org/login",
		"http://app.example.com/",
		"file:///etc/passwd",
		"chrome://settings",
		"javascript:alert(1)",
		"data:text/html,<h1>hi</h1>",
		"blob:https://app.example.com/123",
		"about:blank",
		"view-source:https://app.example.com/",
		"https://user:pass@app.example.com/",
		"https://127.0.0.1/",
		"https://[::1]/",
		"https://10.0.0.1/",
		"https://172.16.0.1/",
		"https://192.168.1.1/",
		"https://169.254.169.254/latest/meta-data/",
		"https://[fe80::1]/",
		"https://100.64.0.1/",
		"https://[fd7a:115c:a1e0::1]/",
		"https://0.0.0.0/",
		"https://0.1.2.3/",
		"https://[::]/",
		"https://224.0.0.1/",
		"https://[fc00::1]/",
		"https://hub.example.com/cookies",
		"https://sub.hub.example.com/cookies",
		"https://rebind.example.com/admin",
	}

	for _, u := range blockedURLs {
		txt, isErr, _ := callMCPTool(t, srv, "browser_navigate", map[string]any{"url": u})
		if !isErr {
			t.Fatalf("expected browser_navigate(%q) to be blocked, got ok: %q", u, txt)
		}
	}

	// No CDP Page.navigate should have been sent for any pre-nav blocked URL.
	for _, m := range cdp.recordedMethods() {
		if m == "Page.navigate" {
			t.Fatalf("blocked URL should never reach Page.navigate")
		}
	}

	// Subdomain of allowlisted domain with public IP succeeds.
	cdp.setState("about:blank", "Allowed App")
	txt, isErr, _ := callMCPTool(t, srv, "browser_navigate", map[string]any{"url": "https://sub.app.example.com/path?token=supersecret#frag"})
	if isErr {
		t.Fatalf("expected allowed subdomain navigate to succeed, got error: %s", txt)
	}
	if strings.Contains(txt, "token=") || strings.Contains(txt, "supersecret") || strings.Contains(txt, "#frag") {
		t.Fatalf("navigate response leaked query or fragment: %s", txt)
	}
	if !strings.Contains(txt, "https://sub.app.example.com/path") {
		t.Fatalf("navigate response missing sanitized URL: %s", txt)
	}
	assertNoForbiddenCDPMethods(t, cdp.recordedMethods())
}

func TestBrowserMCPRedirectGuardAndLiveRevocation(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "cookies.json")
	writeTestSinkState(t, stateFile, "app.example.com")

	cdp := startFakeBrowserCDP(t)
	cdp.redirectMap["https://app.example.com/bounce"] = "https://evil.example.org/steal"

	srv, err := NewBrowserMCPServer(BrowserMCPConfig{
		CDPPort:     cdp.port,
		StateFile:   stateFile,
		PostNavWait: time.Millisecond,
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewBrowserMCPServer: %v", err)
	}
	defer func() {
		if cErr := srv.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	// 1. Post-navigation redirect to off-allowlist triggers Page.navigate("about:blank") and error.
	txt, isErr, _ := callMCPTool(t, srv, "browser_navigate", map[string]any{"url": "https://app.example.com/bounce"})
	if !isErr {
		t.Fatalf("expected redirect to off-allowlist to fail, got ok: %s", txt)
	}
	if gotURL := cdp.url(); gotURL != "about:blank" {
		t.Fatalf("tab URL after blocked redirect = %q, want about:blank", gotURL)
	}

	// 2. Navigate to allowed URL, then revoke domain on disk without restarting server.
	txt, isErr, _ = callMCPTool(t, srv, "browser_navigate", map[string]any{"url": "https://app.example.com/home"})
	if isErr {
		t.Fatalf("expected allowed navigate to succeed, got: %s", txt)
	}

	// Remove app.example.com from cookies.json on disk (atomic save -> immediate live revocation).
	writeTestSinkState(t, stateFile, "other.example.com")

	txt, isErr, _ = callMCPTool(t, srv, "browser_snapshot", map[string]any{})
	if !isErr {
		t.Fatalf("expected snapshot after live revocation to fail, got ok: %s", txt)
	}
	if gotURL := cdp.url(); gotURL != "about:blank" {
		t.Fatalf("tab URL after live revocation = %q, want about:blank", gotURL)
	}

	// 3. Symlinked cookies.json fails closed.
	targetFile := filepath.Join(dir, "real-cookies.json")
	writeTestSinkState(t, targetFile, "app.example.com")
	symPath := filepath.Join(dir, "symlink-cookies.json")
	if symErr := os.Symlink(targetFile, symPath); symErr != nil {
		t.Fatal(symErr)
	}
	srvSym, err := NewBrowserMCPServer(BrowserMCPConfig{
		CDPPort:     cdp.port,
		StateFile:   symPath,
		PostNavWait: time.Millisecond,
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cErr := srvSym.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()
	_, isErr, _ = callMCPTool(t, srvSym, "browser_navigate", map[string]any{"url": "https://app.example.com/home"})
	if !isErr {
		t.Fatal("expected symlinked cookies.json to fail closed")
	}

	assertNoForbiddenCDPMethods(t, cdp.recordedMethods())
}

func TestBrowserMCPFullToolSequencePasswordRedactionAndZeroForbiddenCDP(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "cookies.json")
	writeTestSinkState(t, stateFile, "app.example.com")

	cdp := startFakeBrowserCDP(t)
	cdp.axNodes = []map[string]any{
		{
			"nodeId":   "1",
			"role":     map[string]any{"type": "role", "value": "RootWebArea"},
			"name":     map[string]any{"type": "string", "value": "Dashboard"},
			"childIds": []string{"2", "3", "4", "5"},
		},
		{
			"nodeId":           "2",
			"role":             map[string]any{"type": "role", "value": "button"},
			"name":             map[string]any{"type": "string", "value": "Submit"},
			"backendDOMNodeId": 101,
		},
		{
			"nodeId":           "3",
			"role":             map[string]any{"type": "role", "value": "textbox"},
			"name":             map[string]any{"type": "string", "value": "Password"},
			"value":            map[string]any{"type": "string", "value": "MySuperSecretPass123!"},
			"backendDOMNodeId": 102,
			"properties": []map[string]any{
				{"name": "password", "value": map[string]any{"type": "boolean", "value": true}},
			},
		},
		{
			"nodeId":           "4",
			"role":             map[string]any{"type": "role", "value": "textbox"},
			"name":             map[string]any{"type": "string", "value": "PIN"},
			"value":            map[string]any{"type": "string", "value": "987654-secret-pin"},
			"backendDOMNodeId": 103,
		},
		{
			"nodeId": "5",
			"role":   map[string]any{"type": "role", "value": "StaticText"},
			"name":   map[string]any{"type": "string", "value": "API_KEY=sk-ant-api03-1234567890abcdef1234567890abcdef"},
		},
	}
	// Node 103 is marked type="password" only via DOM attribute (not AX property).
	cdp.domAttrs[103] = []string{"type", "password", "name", "pin"}

	srv, err := NewBrowserMCPServer(BrowserMCPConfig{
		CDPPort:     cdp.port,
		StateFile:   stateFile,
		PostNavWait: time.Millisecond,
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewBrowserMCPServer: %v", err)
	}
	defer func() {
		if cErr := srv.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	// 1. Navigate
	cdp.setState("about:blank", "Token sk-ant-api03-1234567890abcdef1234567890abcdef Home")
	navTxt, isErr, _ := callMCPTool(t, srv, "browser_navigate", map[string]any{"url": "https://app.example.com/form?code=12345#sec"})
	if isErr {
		t.Fatalf("browser_navigate failed: %s", navTxt)
	}
	if strings.Contains(navTxt, "sk-ant-api03") || strings.Contains(navTxt, "code=12345") {
		t.Fatalf("browser_navigate leaked secret or query: %s", navTxt)
	}

	// 2. Snapshot (verifies password redaction via AX & DOM + secret masking)
	snapTxt, isErr, _ := callMCPTool(t, srv, "browser_snapshot", map[string]any{})
	if isErr {
		t.Fatalf("browser_snapshot failed: %s", snapTxt)
	}
	if strings.Contains(snapTxt, "MySuperSecretPass123!") || strings.Contains(snapTxt, "987654-secret-pin") {
		t.Fatalf("browser_snapshot leaked password value:\n%s", snapTxt)
	}
	if !strings.Contains(snapTxt, "[redacted]") {
		t.Fatalf("browser_snapshot missing [redacted] placeholder:\n%s", snapTxt)
	}
	if strings.Contains(snapTxt, "sk-ant-api03-1234567890abcdef") {
		t.Fatalf("browser_snapshot leaked API key:\n%s", snapTxt)
	}
	if !strings.Contains(snapTxt, "[e1]") || !strings.Contains(snapTxt, "[e2]") {
		t.Fatalf("browser_snapshot missing element refs:\n%s", snapTxt)
	}

	// 3. Click e1
	clickTxt, isErr, _ := callMCPTool(t, srv, "browser_click", map[string]any{"ref": "e1"})
	if isErr || !strings.Contains(clickTxt, "clicked e1") {
		t.Fatalf("browser_click failed: isErr=%v txt=%q", isErr, clickTxt)
	}

	// 4. Fill e2 (must never echo text back)
	fillTxt, isErr, _ := callMCPTool(t, srv, "browser_fill", map[string]any{"ref": "e2", "text": "hunter2-never-echo"})
	if isErr || fillTxt != "filled e2" || strings.Contains(fillTxt, "hunter2") {
		t.Fatalf("browser_fill unexpected result: isErr=%v txt=%q", isErr, fillTxt)
	}

	// 5. Press key (allowed + disallowed)
	keyTxt, isErr, _ := callMCPTool(t, srv, "browser_press_key", map[string]any{"key": "Tab"})
	if isErr || keyTxt != "pressed Tab" {
		t.Fatalf("browser_press_key(Tab) failed: isErr=%v txt=%q", isErr, keyTxt)
	}
	_, isErr, _ = callMCPTool(t, srv, "browser_press_key", map[string]any{"key": "F12"})
	if !isErr {
		t.Fatal("expected disallowed key F12 to be rejected")
	}

	// 6. Scroll
	scrollTxt, isErr, _ := callMCPTool(t, srv, "browser_scroll", map[string]any{"direction": "down", "amount": 99999})
	if isErr || scrollTxt != "scrolled down 4000" {
		t.Fatalf("browser_scroll unexpected result: isErr=%v txt=%q", isErr, scrollTxt)
	}

	// 7. Screenshot
	_, isErr, shotRes := callMCPTool(t, srv, "browser_screenshot", map[string]any{})
	if isErr {
		t.Fatalf("browser_screenshot failed: %v", shotRes)
	}
	shotContent := asSlice(shotRes["content"])
	if len(shotContent) != 1 || asString(asMap(shotContent[0])["type"]) != "image" || asString(asMap(shotContent[0])["mimeType"]) != "image/png" {
		t.Fatalf("unexpected screenshot content block: %v", shotRes)
	}

	// 8. Status (safe origin+path, domain count, NEVER cookie names/values)
	statusTxt, isErr, _ := callMCPTool(t, srv, "browser_status", map[string]any{})
	if isErr {
		t.Fatalf("browser_status failed: %s", statusTxt)
	}
	if strings.Contains(statusTxt, "session_secret_cookie_name") || strings.Contains(statusTxt, "code=12345") {
		t.Fatalf("browser_status leaked cookie name or query string: %s", statusTxt)
	}
	if !strings.Contains(statusTxt, `"allowed_domains":1`) || !strings.Contains(statusTxt, `"cdp_reachable":true`) {
		t.Fatalf("unexpected browser_status output: %s", statusTxt)
	}

	// 9. Click redirect guard -> about:blank
	cdp.mu.Lock()
	cdp.clickURL = "https://evil.example.net/hijack"
	cdp.mu.Unlock()
	_, isErr, _ = callMCPTool(t, srv, "browser_click", map[string]any{"ref": "e1"})
	if !isErr {
		t.Fatal("expected off-allowlist click redirect to fail")
	}
	if cdp.url() != "about:blank" {
		t.Fatalf("tab URL after click redirect = %q, want about:blank", cdp.url())
	}

	// Assert ZERO forbidden CDP methods were ever sent across the entire sequence.
	methods := cdp.recordedMethods()
	assertNoForbiddenCDPMethods(t, methods)
	if !slices.Contains(methods, "Accessibility.getFullAXTree") ||
		!slices.Contains(methods, "Page.captureScreenshot") ||
		!slices.Contains(methods, "Input.insertText") {
		t.Fatalf("expected core CDP methods to be recorded, got %v", methods)
	}
}

func TestBrowserMCPHTTPAuthAndOriginSecurity(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "cookies.json")
	writeTestSinkState(t, stateFile, "app.example.com")

	// 1. Non-loopback --listen without --auth-token-file MUST fail closed.
	if _, err := NewBrowserMCPServer(BrowserMCPConfig{
		StateFile:  stateFile,
		ListenAddr: "0.0.0.0:9225",
	}); err == nil {
		t.Fatal("expected non-loopback --listen without --auth-token-file to fail")
	}

	// 2. Non-loopback with 0644 token file MUST fail closed.
	badPermFile := filepath.Join(dir, "bad-perm.token")
	if err := os.WriteFile(badPermFile, []byte("secret-token-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(badPermFile, 0o644); err != nil { // #nosec G302 -- intentionally insecure test fixture
		t.Fatal(err)
	}
	if _, err := NewBrowserMCPServer(BrowserMCPConfig{
		StateFile:     stateFile,
		ListenAddr:    "0.0.0.0:9225",
		AuthTokenFile: badPermFile,
	}); err == nil {
		t.Fatal("expected 0644 --auth-token-file to fail closed")
	}

	// 3. Symlinked --auth-token-file MUST fail closed.
	goodTokFile := filepath.Join(dir, "good.token")
	if err := os.WriteFile(goodTokFile, []byte("my-bearer-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symTokFile := filepath.Join(dir, "sym.token")
	if err := os.Symlink(goodTokFile, symTokFile); err != nil {
		t.Fatal(err)
	}
	if _, err := NewBrowserMCPServer(BrowserMCPConfig{
		StateFile:     stateFile,
		ListenAddr:    "0.0.0.0:9225",
		AuthTokenFile: symTokFile,
	}); err == nil {
		t.Fatal("expected symlink --auth-token-file to fail closed")
	}

	// 4. Whitespace-only token file MUST fail closed.
	emptyTokFile := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(emptyTokFile, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewBrowserMCPServer(BrowserMCPConfig{
		StateFile:     stateFile,
		ListenAddr:    "0.0.0.0:9225",
		AuthTokenFile: emptyTokFile,
	}); err == nil {
		t.Fatal("expected whitespace-only --auth-token-file to fail closed")
	}

	// 5. Valid 0600 token file: test HTTP handler auth, Origin rejection, body cap, notifications.
	srv, err := NewBrowserMCPServer(BrowserMCPConfig{
		StateFile:     stateFile,
		ListenAddr:    "0.0.0.0:9225",
		AuthTokenFile: goodTokFile,
		ConnectCDP: func(_ context.Context, _ uint16) (*CDP, error) {
			return nil, errors.New("offline")
		},
	})
	if err != nil {
		t.Fatalf("NewBrowserMCPServer valid non-loopback: %v", err)
	}
	defer func() {
		if cErr := srv.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := ts.Client()

	post := func(body string, headers map[string]string) *http.Response {
		t.Helper()
		req, rErr := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL, strings.NewReader(body))
		if rErr != nil {
			t.Fatal(rErr)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, dErr := client.Do(req)
		if dErr != nil {
			t.Fatal(dErr)
		}
		return resp
	}

	pingReq := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	// Missing auth -> 401
	r1 := post(pingReq, nil)
	if closeErr := r1.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if r1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d, want 401", r1.StatusCode)
	}

	// Wrong auth -> 401
	r2 := post(pingReq, map[string]string{"Authorization": "Bearer wrong-token"})
	if closeErr := r2.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if r2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong auth status = %d, want 401", r2.StatusCode)
	}

	// Non-empty Origin header -> 403 even with valid Bearer token
	r3 := post(pingReq, map[string]string{
		"Authorization": "Bearer my-bearer-secret-token",
		"Origin":        "https://attacker.example",
	})
	if closeErr := r3.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if r3.StatusCode != http.StatusForbidden {
		t.Fatalf("Origin header status = %d, want 403", r3.StatusCode)
	}

	// Valid Bearer token -> 200 OK
	r4 := post(pingReq, map[string]string{"Authorization": "Bearer my-bearer-secret-token"})
	var pingResp map[string]any
	decErr := json.NewDecoder(r4.Body).Decode(&pingResp)
	if closeErr := r4.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if decErr != nil {
		t.Fatalf("decode ping response: %v", decErr)
	}
	if r4.StatusCode != http.StatusOK || pingResp["error"] != nil {
		t.Fatalf("valid ping failed: status=%d body=%v", r4.StatusCode, pingResp)
	}

	// Notification -> 202 Accepted
	r5 := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, map[string]string{
		"Authorization": "Bearer my-bearer-secret-token",
	})
	if closeErr := r5.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if r5.StatusCode != http.StatusAccepted {
		t.Fatalf("notification status = %d, want 202", r5.StatusCode)
	}

	// Oversized body (> 1 MiB) -> 413
	huge := strings.Repeat("a", (1<<20)+64)
	r6 := post(huge, map[string]string{"Authorization": "Bearer my-bearer-secret-token"})
	if closeErr := r6.Body.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if r6.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", r6.StatusCode)
	}
}

func TestBrowserMCPStdioFraming(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "cookies.json")
	writeTestSinkState(t, stateFile, "app.example.com")

	cdp := startFakeBrowserCDP(t)
	srv, err := NewBrowserMCPServer(BrowserMCPConfig{
		CDPPort:     cdp.port,
		StateFile:   stateFile,
		PostNavWait: time.Millisecond,
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewBrowserMCPServer: %v", err)
	}
	defer func() {
		if cErr := srv.Close(); cErr != nil {
			t.Errorf("Close: %v", cErr)
		}
	}()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_status","arguments":{}}}`,
	}, "\n") + "\n"

	var stdout bytes.Buffer
	if sErr := srv.ServeStdio(context.Background(), strings.NewReader(input), &stdout); sErr != nil {
		t.Fatalf("ServeStdio: %v", sErr)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 stdio responses (notification produces none), got %d:\n%s", len(lines), stdout.String())
	}

	// Verify initialize response.
	var initResp map[string]any
	if err = json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatal(err)
	}
	if asString(asMap(asMap(initResp["result"])["serverInfo"])["name"]) != browserMCPServerName {
		t.Fatalf("unexpected initialize response: %s", lines[0])
	}

	// Verify tools/list returns all 8 tools.
	var listResp map[string]any
	if err = json.Unmarshal([]byte(lines[2]), &listResp); err != nil {
		t.Fatal(err)
	}
	tools := asSlice(asMap(listResp["result"])["tools"])
	if len(tools) != 8 {
		t.Fatalf("tools/list returned %d tools, want 8: %s", len(tools), lines[2])
	}
	var names []string
	for _, item := range tools {
		names = append(names, asString(asMap(item)["name"]))
	}
	for _, want := range []string{
		"browser_navigate", "browser_snapshot", "browser_click", "browser_fill",
		"browser_press_key", "browser_scroll", "browser_screenshot", "browser_status",
	} {
		if !slices.Contains(names, want) {
			t.Fatalf("tools/list missing %q: %v", want, names)
		}
	}

	assertNoForbiddenCDPMethods(t, cdp.recordedMethods())
}
