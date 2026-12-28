//go:build unix

package nativeui

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

func TestThemeUsesSharedCoreTokens(t *testing.T) {
	toks := coreui.DefaultTokens()
	light := LightPalette()
	dark := DarkPalette()

	if light.Ground != mustHexNRGBA(toks.Light.Ground) {
		t.Fatalf("light ground mismatch: got %v want %v", light.Ground, mustHexNRGBA(toks.Light.Ground))
	}
	if dark.Ground != mustHexNRGBA(toks.Dark.Ground) {
		t.Fatalf("dark ground mismatch: got %v want %v", dark.Ground, mustHexNRGBA(toks.Dark.Ground))
	}
	if StripeColor("skills") != mustHexNRGBA(toks.Stripes.Skills) {
		t.Fatalf("skills stripe mismatch")
	}
	if StripeColor("cookies") != mustHexNRGBA(toks.Stripes.Cookies) {
		t.Fatalf("cookies stripe mismatch")
	}
	if SharedLayoutTokens().RailWidth != toks.Layout.RailWidth {
		t.Fatalf("rail width mismatch: got %d want %d", SharedLayoutTokens().RailWidth, toks.Layout.RailWidth)
	}
}

func TestValidateExternalURL(t *testing.T) {
	valid := []string{
		"https://hub.example.ts.net:7443/auth/app/approve/abc",
		"http://localhost:7443/a/demo/",
		"https://docs.mxtp.dev/security",
	}
	for _, u := range valid {
		if got, ok := ValidateExternalURL(u); !ok || got == "" {
			t.Errorf("ValidateExternalURL(%q) = (%q, %v), want valid", u, got, ok)
		}
	}

	invalid := []string{
		"",
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
		"//evil.example/path",
		"https://user:pass@hub.example/",
		"https://hub.example/path\r\nX-Inject: 1",
		"https://hub.example\\evil",
		"https:///missing-host",
	}
	for _, u := range invalid {
		if got, ok := ValidateExternalURL(u); ok {
			t.Errorf("ValidateExternalURL(%q) = (%q, true), want refused", u, got)
		}
	}
}

func TestSessionStorePersistenceOriginBindingAndSymlinkRefusal(t *testing.T) {
	tmp := t.TempDir()
	storeDir := filepath.Join(tmp, "session")
	st, err := NewSessionStore(storeDir, tmp)
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}

	const origin = "https://hub.example.ts.net:7443"
	cookie := []byte("sess-token-1234567890abcdef")
	if err := st.Save(origin, cookie); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Verify 0700 dir and 0600 file perms.
	dInfo, err := os.Lstat(storeDir)
	if err != nil || dInfo.Mode().Perm() != 0o700 {
		t.Fatalf("session dir perms = %v (err=%v), want 0700", dInfo.Mode().Perm(), err)
	}
	fInfo, err := os.Lstat(filepath.Join(storeDir, "session.json"))
	if err != nil || fInfo.Mode().Perm() != 0o600 {
		t.Fatalf("session file perms = %v (err=%v), want 0600", fInfo.Mode().Perm(), err)
	}

	// Same origin loads cleanly.
	loaded, err := st.Load(origin)
	if err != nil || string(loaded) != string(cookie) {
		t.Fatalf("Load(same origin) = (%q, %v), want %q", loaded, err, cookie)
	}
	clear(loaded)

	// Different origin must NEVER receive the cookie.
	other, err := st.Load("https://other.example.ts.net:7443")
	if err != nil || len(other) != 0 {
		t.Fatalf("Load(other origin) = (%q, %v), want nil", other, err)
	}

	// Clear deletes cleanly.
	if err := st.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	afterClear, err := st.Load(origin)
	if err != nil || len(afterClear) != 0 {
		t.Fatalf("Load after Clear = (%q, %v), want nil", afterClear, err)
	}

	// Symlinked session.json must be refused.
	target := filepath.Join(tmp, "target.json")
	if err := os.WriteFile(target, []byte(`{"hub_origin":"https://hub.example.ts.net:7443","cookie":"evil"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(storeDir, "session.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(origin); err == nil {
		t.Fatal("Load accepted symlinked session.json, want error")
	}

	// Clear must refuse symlinked parent directories without unlinking target files.
	realDir := filepath.Join(tmp, "real-dir")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(realDir, "session.json")
	if err := os.WriteFile(victim, []byte(`{"hub_origin":"https://hub.example.ts.net:7443","cookie":"keep"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(tmp, "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	linkStore, err := NewSessionStore(linkDir, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := linkStore.Clear(); err == nil {
		t.Fatal("Clear accepted symlinked session dir, want error")
	}
	if _, err := os.Lstat(victim); err != nil {
		t.Fatalf("victim file should still exist after refused Clear: %v", err)
	}
}

func TestHubClientAuthUnlockActionAndSSE(t *testing.T) {
	var (
		signedIn atomic.Bool
		unlocked atomic.Bool
		gotGrant atomic.Value
		gotSec   atomic.Value
	)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/app/start":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"poll":    "poll-signin-1",
				"approve": srvURL + "/auth/app/approve/approve_token_001",
				"code":    "123 456",
			})
		case "/auth/app/poll":
			signedIn.Store(true)
			w.Header().Set("Set-Cookie", "mixtape=live-sess-abc; Path=/; HttpOnly; SameSite=Lax")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"next": "/skills"})
		case "/api/ui/screen":
			if !signedIn.Load() || !strings.Contains(r.Header.Get("Cookie"), "mixtape=live-sess-abc") {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "sign_in_required"})
				return
			}
			w.Header().Set("X-Mixtape-CSRF", "csrf-tok-1")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(coreui.Screen{
				Route: "/skills",
				Kind:  "list",
				Title: "Skills",
				Shell: coreui.Shell{
					Auth: coreui.AuthState{SignedIn: true, EditUnlocked: unlocked.Load()},
				},
			})
		case "/api/ui/csrf":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"csrf": "csrf-tok-1",
				"auth": coreui.AuthState{SignedIn: true, EditUnlocked: unlocked.Load()},
			})
		case "/auth/app/confirm/start":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"poll":    "poll-confirm-1",
				"approve": srvURL + "/auth/app/confirm/confirm_token_001",
				"code":    "999 111",
			})
		case "/auth/app/confirm/poll":
			unlocked.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"grant": "grant-xyz"})
		case "/api/ui/action":
			if r.Header.Get("X-Mixtape-CSRF") != "csrf-tok-1" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_csrf"})
				return
			}
			var req struct {
				Action  string            `json:"action"`
				Grant   string            `json:"grant"`
				Payload map[string]string `json:"payload"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !unlocked.Load() && req.Grant == "" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":   "passkey_required",
					"action":  "set_key",
					"summary": "Confirm saving MCP key.",
				})
				return
			}
			gotGrant.Store(req.Grant)
			gotSec.Store(req.Payload["value"])
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ActionResult{
				OK:      true,
				Message: "Saved secret.",
				Auth:    coreui.AuthState{SignedIn: true, EditUnlocked: true},
			})
		case "/ui/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: state\ndata: {\"gen\":7}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	tmp := t.TempDir()
	store, err := NewSessionStore(filepath.Join(tmp, "sess"), tmp)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewHubClient(srvURL, "a1b2c3d4", store)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()

	// 1. Unauthenticated FetchScreen returns ErrSignInRequired.
	if _, err := client.FetchScreen(ctx, "/skills"); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("FetchScreen signed out = %v, want ErrSignInRequired", err)
	}

	// 2. Start + Poll sign-in persists session cookie and loads live Screen.
	ho, err := client.StartAppSignIn(ctx, "/skills")
	if err != nil || ho.Code != "123 456" {
		t.Fatalf("StartAppSignIn = (%+v, %v)", ho, err)
	}
	approved, next, err := client.PollAppSignIn(ctx, ho.Poll)
	if err != nil || !approved || next != "/skills" {
		t.Fatalf("PollAppSignIn = (%v, %q, %v)", approved, next, err)
	}
	scr, err := client.FetchScreen(ctx, "/skills")
	if err != nil || scr.Title != "Skills" {
		t.Fatalf("FetchScreen signed in = (%+v, %v)", scr, err)
	}

	// 3. Mutation while locked returns *PasskeyRequiredError, then confirm hand-off yields grant, then retry succeeds.
	secVal := []byte("sk-live-secret-999")
	_, err = client.PostAction(ctx, ActionRequest{
		Action:      "set_mcp_secret",
		Payload:     map[string]string{"name": "search_key"},
		SecretField: "value",
		SecretBytes: secVal,
	})
	var pkErr *PasskeyRequiredError
	if !errors.As(err, &pkErr) || pkErr.Action != "set_key" {
		t.Fatalf("expected PasskeyRequiredError(set_key), got %v", err)
	}

	cStart, err := client.StartAppConfirm(ctx, pkErr.Action)
	if err != nil || cStart.Code != "999 111" {
		t.Fatalf("StartAppConfirm = (%+v, %v)", cStart, err)
	}
	okConf, grant, err := client.PollAppConfirm(ctx, cStart.Poll)
	if err != nil || !okConf || grant != "grant-xyz" {
		t.Fatalf("PollAppConfirm = (%v, %q, %v)", okConf, grant, err)
	}

	res, err := client.PostAction(ctx, ActionRequest{
		Action:      "set_mcp_secret",
		Grant:       grant,
		Payload:     map[string]string{"name": "search_key"},
		SecretField: "value",
		SecretBytes: secVal,
	})
	clear(secVal)
	if err != nil || !res.OK {
		t.Fatalf("PostAction retry = (%+v, %v)", res, err)
	}
	if gotGrant.Load() != "grant-xyz" || gotSec.Load() != "sk-live-secret-999" {
		t.Fatalf("server received grant=%v sec=%v", gotGrant.Load(), gotSec.Load())
	}

	// 4. SSE /ui/events delivers state generation.
	sseCtx, sseCancel := context.WithTimeout(ctx, 2*time.Second)
	defer sseCancel()
	genCh := make(chan int64, 1)
	go client.StreamEvents(sseCtx, func(gen int64) {
		select {
		case genCh <- gen:
			sseCancel()
		default:
		}
	})
	select {
	case gen := <-genCh:
		if gen != 7 {
			t.Fatalf("SSE gen = %d, want 7", gen)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE gen=7")
	}
}

func TestLocalCacheConfigAndFrame1Screen(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "mixtape")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawCfg := `
hub = "https://hub.example.ts.net:7443"
machine = "studio-box"
token = "super-secret-machine-token-must-never-be-parsed"
project_roots = ["~/Projects"]
`
	if err := os.WriteFile(filepath.Join(cfgDir, "client.toml"), []byte(rawCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ReadLocalReaderConfig(home)
	if err != nil {
		t.Fatalf("ReadLocalReaderConfig: %v", err)
	}
	if !cfg.Paired || cfg.HubOrigin() != "https://hub.example.ts.net:7443" || cfg.Machine != "studio-box" {
		t.Fatalf("unexpected LocalReaderConfig: %+v", cfg)
	}

	cache := NewLocalCache(home)
	scr, err := cache.BuildScreen("/", coreui.AuthState{Offline: true}, coreui.ThemeDark)
	if err != nil {
		t.Fatalf("BuildScreen(/): %v", err)
	}
	if scr.Title != "Home" || scr.Shell.Auth.HubURL != "https://hub.example.ts.net:7443" {
		t.Fatalf("unexpected local frame-1 screen: %+v", scr)
	}
}

func TestWorkBoardPrunesStaleStateAndRefreshesOnOpenLink(t *testing.T) {
	var opened []string
	wb := &WorkBoardState{
		OnOpenBrowser: func(u string) { opened = append(opened, u) },
		Threads: []BoardThread{
			{ID: "t1", Messages: []BoardMessage{{Markdown: "hi"}}},
			{ID: "t2", Messages: []BoardMessage{{Markdown: "bye"}}},
		},
	}
	wb.pruneStaleState()
	_ = wb.threadClick("t1")
	_ = wb.threadClick("t2")
	_ = wb.previewClick("t2:1")
	mv1 := wb.mdView("t1:1", "hi", nil)
	_ = wb.mdView("t2:1", "bye", nil)

	// Remove t2 and verify stale entries are pruned.
	wb.Threads = wb.Threads[:1]
	wb.pruneStaleState()
	if _, exists := wb.threadClicks["t2"]; exists {
		t.Fatal("stale threadClick t2 was not pruned")
	}
	if _, exists := wb.previewClicks["t2:1"]; exists {
		t.Fatal("stale previewClick t2:1 was not pruned")
	}
	if _, exists := wb.mdViews["t2:1"]; exists {
		t.Fatal("stale mdView t2:1 was not pruned")
	}

	// Verify OnOpenLink refreshes cleanly and rejects unsafe URLs.
	var opened2 []string
	wb.OnOpenBrowser = func(u string) { opened2 = append(opened2, u) }
	mv1 = wb.mdView("t1:1", "hi", nil)
	mv1.OnOpenLink("javascript:alert(1)")
	mv1.OnOpenLink("https://docs.mxtp.dev/")
	if len(opened) != 0 || len(opened2) != 1 || opened2[0] != "https://docs.mxtp.dev/" {
		t.Fatalf("unexpected opened URLs: old=%v new=%v", opened, opened2)
	}
}

func TestValidateSameOriginApproveURL(t *testing.T) {
	const origin = "https://hub.example.ts.net:7443"
	client, err := NewHubClient(origin, "a1b2c3d4", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer client.Close()

	validCases := []struct {
		raw    string
		prefix string
	}{
		{origin + "/auth/app/approve/AbCdEf01_23-4567", "/auth/app/approve/"},
		{origin + "/auth/app/confirm/confirm_tok_9876543210", "/auth/app/confirm/"},
		{origin + "/auth/app/approve/" + strings.Repeat("a", 8), "/auth/app/approve/"},
		{origin + "/auth/app/approve/" + strings.Repeat("z", 256), "/auth/app/approve/"},
	}
	for _, tc := range validCases {
		got, err := client.validateSameOriginApproveURL(tc.raw, tc.prefix)
		if err != nil || got != tc.raw {
			t.Errorf("validateSameOriginApproveURL(%q, %q) = (%q, %v), want (%q, nil)", tc.raw, tc.prefix, got, err, tc.raw)
		}
	}

	invalidCases := []struct {
		name   string
		raw    string
		prefix string
	}{
		{"path traversal raw", origin + "/auth/app/approve/../../../a/evil", "/auth/app/approve/"},
		{"path traversal encoded", origin + "/auth/app/approve/%2e%2e/a/evil", "/auth/app/approve/"},
		{"encoded slash RawPath", origin + "/auth/app/approve/validtok%2f1234", "/auth/app/approve/"},
		{"encoded alpha percent", origin + "/auth/app/approve/%41%42%43%44%45%46%47%48", "/auth/app/approve/"},
		{"extra segment", origin + "/auth/app/approve/valid_token_1234/extra", "/auth/app/approve/"},
		{"dot in token", origin + "/auth/app/approve/valid.token.1234", "/auth/app/approve/"},
		{"query injection", origin + "/auth/app/approve/valid_token_1234?next=https://evil.example", "/auth/app/approve/"},
		{"empty query", origin + "/auth/app/approve/valid_token_1234?", "/auth/app/approve/"},
		{"fragment injection", origin + "/auth/app/approve/valid_token_1234#evil", "/auth/app/approve/"},
		{"empty fragment", origin + "/auth/app/approve/valid_token_1234#", "/auth/app/approve/"},
		{"too short", origin + "/auth/app/approve/short77", "/auth/app/approve/"},
		{"too long", origin + "/auth/app/approve/" + strings.Repeat("a", 257), "/auth/app/approve/"},
		{"untrusted artifact path", origin + "/a/evil_artifact", "/auth/app/approve/"},
		{"wrong prefix", origin + "/auth/app/confirm/valid_token_1234", "/auth/app/approve/"},
		{"cross origin", "https://evil.example/auth/app/approve/valid_token_1234", "/auth/app/approve/"},
		{"backslash", origin + "/auth/app/approve/valid_tok\\1234", "/auth/app/approve/"},
		{"control byte", origin + "/auth/app/approve/valid_tok\x001234", "/auth/app/approve/"},
	}
	for _, tc := range invalidCases {
		if got, err := client.validateSameOriginApproveURL(tc.raw, tc.prefix); err == nil {
			t.Errorf("%s: validateSameOriginApproveURL(%q, %q) = (%q, nil), want error", tc.name, tc.raw, tc.prefix, got)
		}
	}
}

func assertAllZero(t *testing.T, name string, b []byte) {
	t.Helper()
	for i, v := range b {
		if v != 0 {
			t.Fatalf("%s byte[%d] = %#x, want 0 (wiped)", name, i, v)
		}
	}
}

func waitForErrorToast(t *testing.T, d *DesktopApp) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.RLock()
		txt := d.toastText
		isErr := d.toastIsErr
		d.mu.RUnlock()
		if isErr && txt != "" {
			return txt
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for error toast")
	return ""
}

func TestExecuteMutationRejectedGrantDoesNotLoopAndWipesSecret(t *testing.T) {
	var actionCalls atomic.Int32
	var confirmStartCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"csrf": "csrf-tok-loop-test",
				"auth": coreui.AuthState{SignedIn: true},
			})
		case "/auth/app/confirm/start":
			confirmStartCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"grant": "cached-rejected-grant-01",
			})
		case "/api/ui/action":
			actionCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":   "passkey_required",
				"action":  "set_key",
				"summary": "Fresh passkey tap required.",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewHubClient(srv.URL, "a1b2c3d4", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := &DesktopApp{
		hub:   client,
		ctx:   ctx,
		route: "/mcp",
	}

	// Case 1: Initial call triggers startUnlockFlow once, receives a cached grant that the
	// Hub rejects with 403 passkey_required; must stop after max 1 auto-retry and wipe secretBytes.
	sec1 := []byte("sk-super-secret-value-1")
	d.executeMutation(coreui.Action{ID: "set_mcp_secret", Target: "demo"}, "value", sec1, "")
	msg := waitForErrorToast(t, d)
	if msg != "Fresh passkey tap required." {
		t.Fatalf("toast = %q, want %q", msg, "Fresh passkey tap required.")
	}
	// Give any hypothetical runaway goroutine a brief window to prove no second loop starts.
	time.Sleep(60 * time.Millisecond)
	if got := actionCalls.Load(); got != 2 {
		t.Fatalf("actionCalls = %d, want 2 (initial + 1 bounded retry)", got)
	}
	if got := confirmStartCalls.Load(); got != 1 {
		t.Fatalf("confirmStartCalls = %d, want 1", got)
	}
	assertAllZero(t, "sec1", sec1)

	// Case 2: Direct call with an already-supplied grant must NEVER enter startUnlockFlow.
	d.mu.Lock()
	d.toastText = ""
	d.toastIsErr = false
	d.mu.Unlock()
	actionCalls.Store(0)
	confirmStartCalls.Store(0)

	sec2 := []byte("sk-super-secret-value-2")
	d.executeMutation(coreui.Action{ID: "set_mcp_secret", Target: "demo"}, "value", sec2, "already-supplied-grant")
	msg = waitForErrorToast(t, d)
	if msg != "Fresh passkey tap required." {
		t.Fatalf("case 2 toast = %q, want %q", msg, "Fresh passkey tap required.")
	}
	time.Sleep(60 * time.Millisecond)
	if got := actionCalls.Load(); got != 1 {
		t.Fatalf("case 2 actionCalls = %d, want 1", got)
	}
	if got := confirmStartCalls.Load(); got != 0 {
		t.Fatalf("case 2 confirmStartCalls = %d, want 0", got)
	}
	assertAllZero(t, "sec2", sec2)

	// Case 3: Empty grant passed to finishUnlockWithGrant with a pending secret must NOT
	// re-enter executeMutation/startUnlockFlow and must wipe secretBytes cleanly.
	d.mu.Lock()
	d.toastText = ""
	d.toastIsErr = false
	sec3 := []byte("sk-super-secret-value-3")
	d.pending = &pendingMutation{
		act:         coreui.Action{ID: "set_mcp_secret", Target: "demo"},
		secretField: "value",
		secretBytes: sec3,
	}
	d.mu.Unlock()
	actionCalls.Store(0)
	confirmStartCalls.Store(0)

	d.finishUnlockWithGrant(d.authGen.Load(), "   ")
	msg = waitForErrorToast(t, d)
	if !strings.Contains(msg, "Passkey confirmation failed") {
		t.Fatalf("case 3 toast = %q, want passkey confirmation failed message", msg)
	}
	if got := actionCalls.Load(); got != 0 || confirmStartCalls.Load() != 0 {
		t.Fatalf("case 3 unexpected calls: action=%d confirmStart=%d", actionCalls.Load(), confirmStartCalls.Load())
	}
	assertAllZero(t, "sec3", sec3)
}

func TestSessionCookieNameForOriginAndNonLoopbackRefusal(t *testing.T) {
	cases := []struct {
		origin   string
		wantName string
		wantOK   bool
	}{
		{"https://hub.example.ts.net:7443", "__Host-mixtape", true},
		{"https://127.0.0.1:7443", "__Host-mixtape", true},
		{"http://127.0.0.1:7443", "mixtape", true},
		{"http://[::1]:7443", "mixtape", true},
		{"http://localhost:7443", "mixtape", true},
		{"http://localhost.evil.com:7443", "", false},
		{"http://127.0.0.1.evil.com:7443", "", false},
		{"http://10.0.0.5:7443", "", false},
		{"http://hub.example.com:7443", "", false},
	}
	for _, tc := range cases {
		gotName, gotOK := sessionCookieNameForOrigin(tc.origin)
		if gotName != tc.wantName || gotOK != tc.wantOK {
			t.Errorf("sessionCookieNameForOrigin(%q) = (%q, %v), want (%q, %v)", tc.origin, gotName, gotOK, tc.wantName, tc.wantOK)
		}
	}

	// SessionStore must refuse persisting cookies on non-loopback HTTP.
	tmp := t.TempDir()
	st, err := NewSessionStore(filepath.Join(tmp, "sess"), tmp)
	if err != nil {
		t.Fatal(err)
	}
	if saveErr := st.Save("http://10.0.0.5:7443", []byte("tok-123456")); saveErr == nil {
		t.Fatal("SessionStore.Save accepted non-loopback HTTP origin, want error")
	}
	if saveErr := st.Save("http://127.0.0.1:7443", []byte("tok-loopback")); saveErr != nil {
		t.Fatalf("SessionStore.Save loopback HTTP failed: %v", saveErr)
	}
	got, err := st.Load("http://127.0.0.1:7443")
	if err != nil || string(got) != "tok-loopback" {
		t.Fatalf("SessionStore.Load loopback HTTP = (%q, %v), want tok-loopback", got, err)
	}
	clear(got)

	// HubClient on HTTPS must use __Host-mixtape and ignore plain mixtape=.
	httpsClient, err := NewHubClient("https://hub.example.ts.net:7443", "c1", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer httpsClient.Close()
	if httpsClient.cookieName != "__Host-mixtape" {
		t.Fatalf("httpsClient.cookieName = %q, want __Host-mixtape", httpsClient.cookieName)
	}
	if httpsClient.http.Transport == httpsClient.sseHTTP.Transport {
		t.Fatal("sseHTTP must use a separate cloned http.Transport from http")
	}

	// HubClient on non-loopback HTTP must refuse cookies completely.
	badHTTPClient, err := NewHubClient("http://10.0.0.5:7443", "c1", st)
	if err != nil {
		t.Fatal(err)
	}
	defer badHTTPClient.Close()
	badHTTPClient.setCookieBytes([]byte("should-not-stick"))
	if badHTTPClient.HasSession() {
		t.Fatal("non-loopback HTTP HubClient must refuse storing cookies")
	}
}

func TestScreenRendererScreenSeqUpdatesSegmentedSameSecond(t *testing.T) {
	sr := &ScreenRenderer{}
	ts := int64(1700000000)

	makeSettings := func(val string) coreui.Screen {
		return coreui.Screen{
			Route:           "/settings",
			Kind:            "settings",
			Title:           "Settings",
			GeneratedAtUnix: ts,
			Sections: []coreui.Section{
				{
					ID:    "passkey-window",
					Title: "Passkey verification window",
					Form: &coreui.Form{
						ID: "passkey-window",
						Fields: []coreui.Field{
							{
								Name:  "ttl_secs",
								Label: "Window",
								Kind:  coreui.FieldSegmented,
								Value: val,
								Options: []coreui.FieldOption{
									{Value: "0", Label: "Always ask"},
									{Value: "3600", Label: "1 hour"},
									{Value: "86400", Label: "24 hours"},
								},
							},
						},
					},
				},
			},
		}
	}

	// Frame-0 local cache arrives with ttl_secs=0 ("Always ask").
	sr.ScreenSeq = 1
	sr.ResetForScreen(makeSettings("0"))
	if got := sr.segments["passkey-window:ttl_secs"].Selected; got != 0 {
		t.Fatalf("initial selected = %d, want 0", got)
	}

	// Same-second live Hub screen arrives with ttl_secs=86400 ("24 hours") and bumped ScreenSeq.
	sr.ScreenSeq = 2
	sr.ResetForScreen(makeSettings("86400"))
	if got := sr.segments["passkey-window:ttl_secs"].Selected; got != 2 {
		t.Fatalf("after live same-second refresh selected = %d, want 2", got)
	}
}

func TestShouldReloadForSSEGen(t *testing.T) {
	var lastGen int64
	if shouldReloadForSSEGen(&lastGen, 0) {
		t.Fatal("gen=0 must be ignored")
	}
	if shouldReloadForSSEGen(&lastGen, 5) {
		t.Fatal("initial handshake gen=5 must record lastGen without triggering reload")
	}
	if lastGen != 5 {
		t.Fatalf("lastGen = %d, want 5", lastGen)
	}
	if shouldReloadForSSEGen(&lastGen, 5) {
		t.Fatal("duplicate gen=5 must be ignored")
	}
	if shouldReloadForSSEGen(&lastGen, 4) {
		t.Fatal("stale gen=4 must be ignored")
	}
	if !shouldReloadForSSEGen(&lastGen, 6) {
		t.Fatal("newer gen=6 must trigger reload")
	}
	if lastGen != 6 {
		t.Fatalf("lastGen = %d, want 6", lastGen)
	}
}

func TestDarkPaletteTokensAndBackgroundSyncSummary(t *testing.T) {
	dark := DarkPalette()
	if want := hexNRGBA(0xFFECC8, 0x09); dark.Wash != want {
		t.Fatalf("DarkPalette().Wash = %+v, want %+v", dark.Wash, want)
	}
	if want := hexNRGBA(0x16161B, 0xFF); dark.KeyActiveTop != want {
		t.Fatalf("DarkPalette().KeyActiveTop = %+v, want %+v", dark.KeyActiveTop, want)
	}
	if want := hexNRGBA(0x09090B, 0xFF); dark.KeyExtrude != want {
		t.Fatalf("DarkPalette().KeyExtrude = %+v, want %+v", dark.KeyExtrude, want)
	}
	light := LightPalette()
	if want := hexNRGBA(0xEAE5DA, 0xFF); light.Well != want {
		t.Fatalf("LightPalette().Well = %+v, want %+v", light.Well, want)
	}
	if light.Grain.A != 0x07 {
		t.Fatalf("LightPalette().Grain.A = %#x, want 0x07", light.Grain.A)
	}
	if lbl, attn := backgroundSyncSummary("missing", "missing"); lbl != "Background sync not installed" || !attn {
		t.Fatalf("backgroundSyncSummary(missing, missing) = (%q, %v)", lbl, attn)
	}
	if lbl, attn := backgroundSyncSummary("active", "active"); lbl != "Active" || attn {
		t.Fatalf("backgroundSyncSummary(active, active) = (%q, %v)", lbl, attn)
	}
}

func TestNavItemsFromShellWebHubParity(t *testing.T) {
	shell := coreui.Shell{
		Nav: []coreui.NavItem{
			{ID: "board", Label: "Board", Route: "/board", Stripe: "board", Count: 4, BadgeTone: coreui.ToneWarn, Group: coreui.NavGroupPrimary},
			{ID: "skills", Label: "Skills", Route: "/skills", Stripe: "skills", Count: 55, Sep: true, Group: coreui.NavGroupPrimary},
			{ID: "instructions", Label: "Instructions", Route: "/instructions", Stripe: "instructions", Count: 4, Group: coreui.NavGroupPrimary},
			{ID: "memory", Label: "Memory", Route: "/memory", Stripe: "memory", Count: 27, Group: coreui.NavGroupPrimary},
			{ID: "hooks", Label: "Hooks", Route: "/hooks", Stripe: "hooks", Count: 6, Group: coreui.NavGroupPrimary},
			{ID: "mcp", Label: "MCP", Route: "/mcp", Stripe: "mcp", Count: 9, Group: coreui.NavGroupPrimary},
			{ID: "cookies", Label: "Cookies", Route: "/cookies", Stripe: "cookies", Count: 18, Group: coreui.NavGroupPrimary},
			{ID: "machines", Label: "Machines", Route: "/machines", Icon: "machines", Count: 3, Sep: true, Group: coreui.NavGroupSecondary},
			{ID: "agents", Label: "Agents", Route: "/agents", Icon: "agents", Group: coreui.NavGroupSecondary},
			{ID: "routines", Label: "Routines", Route: "/routines", Icon: "routines", Group: coreui.NavGroupSecondary},
			{ID: "artifacts", Label: "Artifacts", Route: "/artifacts", Icon: "artifacts", Group: coreui.NavGroupSecondary},
		},
	}
	items := NavItemsFromShell(shell)
	if len(items) != 10 {
		t.Fatalf("len(items) = %d, want 10 (no Routines, no This machine in nav)", len(items))
	}
	if items[0].ID != NavBoard || items[0].Stripe != StripeColor("board") || items[0].Badge != "4" || items[0].BadgeTone != BadgeWarn {
		t.Fatalf("board item = %+v, want cyan stripe lamp + amber '4'", items[0])
	}
	if !items[1].Divider || items[1].ID != NavSkills {
		t.Fatalf("skills item = %+v, want Divider=true after Board", items[1])
	}
	for _, it := range items[1:] {
		if it.ID == "routines" || it.ID == NavThisMachine {
			t.Fatalf("unexpected rail item %q", it.ID)
		}
		if it.Badge != "" {
			t.Fatalf("non-board item %q has noisy badge %q, want empty", it.ID, it.Badge)
		}
	}
	if !items[7].Divider || items[7].ID != NavMachines {
		t.Fatalf("machines item = %+v, want Divider=true", items[7])
	}
}

func TestPrefsStorePersistenceAndSymlinkRefusal(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "state")
	ps, err := NewPrefsStore(dir, tmp)
	if err != nil {
		t.Fatalf("NewPrefsStore: %v", err)
	}
	loaded, err := ps.Load()
	if err != nil || loaded.ThemeMode != "" {
		t.Fatalf("initial Load = (%+v, %v)", loaded, err)
	}
	want := UserPrefs{
		ThemeMode:     "dark",
		DismissedTips: map[string]bool{"mixtape.homeAgentTipDismissed": true},
	}
	if saveErr := ps.Save(want); saveErr != nil {
		t.Fatalf("Save: %v", saveErr)
	}
	fInfo, statErr := os.Lstat(filepath.Join(dir, "prefs.json"))
	if statErr != nil || fInfo.Mode().Perm() != 0o600 {
		t.Fatalf("prefs.json perms = %v (err=%v), want 0600", fInfo.Mode().Perm(), statErr)
	}
	got, loadErr := ps.Load()
	if loadErr != nil || got.ThemeMode != "dark" || !got.DismissedTips["mixtape.homeAgentTipDismissed"] {
		t.Fatalf("Load after Save = (%+v, %v)", got, loadErr)
	}

	// Refuse symlinked prefs.json.
	if rmErr := os.Remove(filepath.Join(dir, "prefs.json")); rmErr != nil {
		t.Fatal(rmErr)
	}
	victim := filepath.Join(tmp, "victim.json")
	if wErr := os.WriteFile(victim, []byte(`{"theme_mode":"light"}`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if lnErr := os.Symlink(victim, filepath.Join(dir, "prefs.json")); lnErr != nil {
		t.Fatal(lnErr)
	}
	if _, symErr := ps.Load(); symErr == nil {
		t.Fatal("Load accepted symlinked prefs.json, want error")
	}
}

func TestBoardReplyUsesReaderMachineIDDirectly(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	sr := &ScreenRenderer{}
	scr := coreui.Screen{
		Route: "/board",
		Kind:  "board",
		Title: "Board",
		Board: &coreui.BoardScreen{
			Tabs:       []coreui.Tab{{ID: "needs", Label: "Needs you", Count: 1, Active: true}},
			SelectedID: "thr-42",
			Threads: []coreui.BoardThreadSummary{
				{ID: "thr-42", Title: "Deploy release", Machine: "studio-hub", Project: "mixtape", Status: "Needs you"},
			},
			Reader: &coreui.BoardReader{
				ThreadID:  "thr-42",
				Title:     "Deploy release",
				Machine:   "studio-hub",
				MachineID: "mach-abc-123",
				Project:   "mixtape",
				Branch:    "feat/parity",
				PRURL:     "https://github.com/n0mahd/mixtape/pull/302",
				Kind:      "Approval",
				Messages:  []coreui.BoardMessage{{ID: "m1", Role: "assistant", Markdown: coreui.ParseMarkdown("Ready?")}},
			},
		},
	}

	var gotMachine, gotThread, gotMsg string
	var ops op.Ops
	gtx := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1280, 760)),
	}
	sr.Layout(gtx, th, scr, ScreenCallbacks{
		OnBoardReply: func(machineID, threadID, message string) {
			gotMachine = machineID
			gotThread = threadID
			gotMsg = message
		},
	})
	if sr.board.OnSendReply == nil {
		t.Fatal("board OnSendReply not wired")
	}
	sr.board.OnSendReply("thr-42", "Ship it")
	if gotMachine != "mach-abc-123" || gotThread != "thr-42" || gotMsg != "Ship it" {
		t.Fatalf("OnBoardReply got (%q, %q, %q), want (mach-abc-123, thr-42, Ship it)", gotMachine, gotThread, gotMsg)
	}
}

type fakeDaemonIPC struct {
	mu      sync.Mutex
	calls   []fakeIPCCall
	onCall  func(method string, params json.RawMessage) (json.RawMessage, error)
	consent chan fakeIPCCall
}

type fakeIPCCall struct {
	method string
	params json.RawMessage
}

func (f *fakeDaemonIPC) Call(method, _ string, params json.RawMessage) (json.RawMessage, error) {
	c := fakeIPCCall{method: method, params: append(json.RawMessage(nil), params...)}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if method == "set_cookie_consent" && f.consent != nil {
		f.consent <- c
	}
	if f.onCall != nil {
		return f.onCall(method, params)
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func TestThisMachineCookiePillSwitchDispatchesIPC(t *testing.T) {
	var curStatus MachineStatusView
	curStatus.Paired = true
	curStatus.MachineName = "test-box"
	curStatus.HubHost = "hub.example.ts.net"
	curStatus.Cookies.Source = false
	curStatus.Cookies.Sink = true

	var stMu sync.Mutex
	ipc := &fakeDaemonIPC{consent: make(chan fakeIPCCall, 4)}
	ipc.onCall = func(method string, params json.RawMessage) (json.RawMessage, error) {
		stMu.Lock()
		defer stMu.Unlock()
		switch method {
		case "set_cookie_consent":
			var p struct {
				Role    string `json:"role"`
				Enabled bool   `json:"enabled"`
			}
			if err := json.Unmarshal(params, &p); err == nil {
				switch p.Role {
				case "source":
					curStatus.Cookies.Source = p.Enabled
				case "sink":
					curStatus.Cookies.Sink = p.Enabled
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		case "get_status":
			return json.Marshal(curStatus)
		default:
			return json.RawMessage(`{}`), nil
		}
	}

	view := NewThisMachineView(ipc, "https://hub.example.ts.net:7443/_desktop/this-machine", "https://hub.example.ts.net:7443/_desktop/update", false, nil)
	view.SetDemoStatus(curStatus, DesktopUpdateStatus{State: "up_to_date"})

	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, false)
	var router input.Router
	var ops op.Ops
	viewport := image.Pt(1024, 2400)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(viewport),
			Source:      router.Source(),
		}
		view.Layout(gtx, th)
		router.Frame(&ops)
	}

	// Initial frame registers hit areas.
	render()

	// Helper to locate a PillSwitch hit area via pointer hover.
	locateSwitch := func(b *widget.Bool, name string) f32.Point {
		t.Helper()
		for y := 200; y < viewport.Y; y += 8 {
			pt := f32.Pt(60, float32(y))
			router.Queue(pointer.Event{
				Kind:     pointer.Move,
				Source:   pointer.Mouse,
				Position: pt,
			})
			render()
			if b.Hovered() {
				return pt
			}
		}
		t.Fatalf("failed to locate %s PillSwitch", name)
		return f32.Point{}
	}

	srcPt := locateSwitch(&view.cookieSrcToggle, "cookieSrcToggle")

	waitIdle := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			view.mu.RLock()
			busy := view.busyMsg
			view.mu.RUnlock()
			if busy == "" {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timed out waiting for ThisMachineView IPC to finish")
	}

	// Click Source toggle: false -> true.
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: srcPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: srcPt},
	)
	render()
	if !view.cookieSrcToggle.Value {
		t.Fatal("cookieSrcToggle snapped back to false on click frame")
	}
	select {
	case c := <-ipc.consent:
		var got struct {
			Role    string `json:"role"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(c.params, &got); err != nil {
			t.Fatalf("unmarshal source params: %v", err)
		}
		if got.Role != "source" || !got.Enabled {
			t.Fatalf("source set_cookie_consent = %+v, want {Role:source Enabled:true}", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for source set_cookie_consent IPC")
	}
	waitIdle()
	// Intermediate frame must not snap back before/after refresh.
	render()
	if !view.cookieSrcToggle.Value {
		t.Fatal("cookieSrcToggle snapped back after refresh")
	}

	// Re-locate Sink toggle after feedback banner appears, then click: true -> false.
	sinkPt := locateSwitch(&view.cookieSinkToggle, "cookieSinkToggle")
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: sinkPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: sinkPt},
	)
	render()
	if view.cookieSinkToggle.Value {
		t.Fatal("cookieSinkToggle snapped back to true on click frame")
	}
	select {
	case c := <-ipc.consent:
		var got struct {
			Role    string `json:"role"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(c.params, &got); err != nil {
			t.Fatalf("unmarshal sink params: %v", err)
		}
		if got.Role != "sink" || got.Enabled {
			t.Fatalf("sink set_cookie_consent = %+v, want {Role:sink Enabled:false}", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sink set_cookie_consent IPC")
	}
	waitIdle()
	render()
	if view.cookieSinkToggle.Value {
		t.Fatal("cookieSinkToggle snapped back after refresh")
	}
}

func TestStripInlineMarkdownEmphasis(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bold",
			in:   "**Status:** Ready for review",
			want: "Status: Ready for review",
		},
		{
			name: "italic",
			in:   "Run *quick* check now",
			want: "Run quick check now",
		},
		{
			name: "bold_italic",
			in:   "***Important*** update",
			want: "Important update",
		},
		{
			name: "nested_bold_and_italic",
			in:   "**bold and *italic* text**",
			want: "bold and italic text",
		},
		{
			name: "preserve_code_spans",
			in:   "Use `a * b` and `**not bold**` with **real bold**",
			want: "Use `a * b` and `**not bold**` with real bold",
		},
		{
			name: "bold_wrapped_code_span",
			in:   "**`hooks/lint/hook.toml`**",
			want: "`hooks/lint/hook.toml`",
		},
		{
			name: "preserve_math_and_unclosed",
			in:   "Compute 2 * 3 * 4 and unclosed **marker",
			want: "Compute 2 * 3 * 4 and unclosed **marker",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripInlineMarkdownEmphasis(tc.in); got != tc.want {
				t.Fatalf("stripInlineMarkdownEmphasis(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func testParityShellNav() []coreui.NavItem {
	return []coreui.NavItem{
		{ID: "board", Label: "Board", Route: "/board", Stripe: "board", Count: 2, BadgeTone: coreui.ToneWarn, Group: coreui.NavGroupPrimary},
		{ID: "skills", Label: "Skills", Route: "/skills", Stripe: "skills", Sep: true, Group: coreui.NavGroupPrimary},
		{ID: "instructions", Label: "Instructions", Route: "/instructions", Stripe: "instructions", Group: coreui.NavGroupPrimary},
		{ID: "memory", Label: "Memory", Route: "/memory", Stripe: "memory", Group: coreui.NavGroupPrimary},
		{ID: "hooks", Label: "Hooks", Route: "/hooks", Stripe: "hooks", Group: coreui.NavGroupPrimary},
		{ID: "mcp", Label: "MCP", Route: "/mcp", Stripe: "mcp", Group: coreui.NavGroupPrimary},
		{ID: "cookies", Label: "Cookies", Route: "/cookies", Stripe: "cookies", Group: coreui.NavGroupPrimary},
		{ID: "machines", Label: "Machines", Route: "/machines", Icon: "machines", Sep: true, Group: coreui.NavGroupSecondary},
		{ID: "agents", Label: "Agents", Route: "/agents", Icon: "agents", Group: coreui.NavGroupSecondary},
		{ID: "artifacts", Label: "Artifacts", Route: "/artifacts", Icon: "artifacts", Group: coreui.NavGroupSecondary},
	}
}

func buildTestNavScreen(route string) coreui.Screen {
	shell := coreui.Shell{
		Nav: testParityShellNav(),
		Auth: coreui.AuthState{
			SignedIn:  true,
			SyncState: coreui.SyncSynced,
			SyncLabel: "Synced",
		},
	}
	if route == "/board" {
		return coreui.Screen{
			Route: "/board",
			Kind:  "board",
			Title: "Board",
			Shell: shell,
			Board: &coreui.BoardScreen{
				Tabs:       []coreui.Tab{{ID: "needs", Label: "Needs you", Count: 1, Active: true}},
				SelectedID: "t1",
				Threads: []coreui.BoardThreadSummary{
					{ID: "t1", Title: "Check PR", Machine: "box", Project: "mixtape", Status: "Needs you"},
				},
			},
		}
	}
	return coreui.Screen{
		Route: route,
		Kind:  "list",
		Title: "Screen " + route,
		Shell: shell,
		Sections: []coreui.Section{
			{
				ID:    "sec-1",
				Title: "Items",
				Rows: []coreui.ListRow{
					{ID: "r1", Title: "Row 1", Subtitle: "Sub"},
				},
			},
		},
	}
}

func TestLeftNavPointerClicks(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/screen":
			route := r.URL.Query().Get("path")
			if route == "" {
				route = "/"
			}
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(buildTestNavScreen(route)); encErr != nil {
				t.Errorf("encode screen: %v", encErr)
			}
		case "/auth/app/start":
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]string{
				"poll":    "poll-signout",
				"approve": "http://127.0.0.1/auth/app/approve/token12345678",
				"code":    "111 222",
			}); encErr != nil {
				t.Errorf("encode sign-in start: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	newTestApp := func(t *testing.T) (*DesktopApp, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		hc, hErr := NewHubClient(srv.URL, "c1", nil)
		if hErr != nil {
			cancel()
			t.Fatalf("NewHubClient: %v", hErr)
		}
		t.Cleanup(func() {
			cancel()
			hc.Close()
		})
		d := &DesktopApp{
			cfg: RunConfig{
				WindowMode: policy.ModeHub,
				HubOrigin:  srv.URL,
			},
			lightTh:   NewTheme(shaper, false),
			darkTh:    NewTheme(shaper, true),
			hub:       hc,
			renderer:  &ScreenRenderer{},
			machine:   NewThisMachineView(nil, "", "", false, nil),
			route:     "/",
			screen:    buildTestNavScreen("/"),
			screenSeq: 1,
			hasScreen: true,
			themeMode: ThemeDark,
			ctx:       ctx,
			cancel:    cancel,
			chrome: ChromeState{
				ThemeMode: ThemeDark,
				Sync:      SyncStatus{Tone: LEDLive, Label: "Synced"},
			},
		}
		return d, cancel
	}

	for _, vp := range []image.Point{{X: 1280, Y: 760}, {X: 1522, Y: 802}, {X: 1280, Y: 668}} {
		t.Run(vp.String(), func(t *testing.T) {
			d, _ := newTestApp(t)
			var router input.Router
			var ops op.Ops

			render := func() {
				ops.Reset()
				gtx := layout.Context{
					Ops:         &ops,
					Now:         time.Now(),
					Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
					Constraints: layout.Exact(vp),
					Source:      router.Source(),
				}
				d.layoutFrame(gtx)
				router.Frame(&ops)
			}

			clickAt := func(pt f32.Point) {
				router.Queue(
					pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
					pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
					pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
				)
				render()
			}

			waitScreenRoute := func(want string) {
				t.Helper()
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					d.mu.RLock()
					gotRoute := d.route
					gotScreen := d.screen.Route
					d.mu.RUnlock()
					if gotRoute == want && (want == policy.ThisMachinePath || gotScreen == want) {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				d.mu.RLock()
				gotRoute := d.route
				gotScreen := d.screen.Route
				d.mu.RUnlock()
				t.Fatalf("after click, route=%q screen.Route=%q, want %q", gotRoute, gotScreen, want)
			}

			// Initial frame registers all hit areas.
			render()

			// 1. Primary & secondary sidebar nav items (all 10 including Artifacts fit unclipped without scrolling!).
			navTargets := []struct {
				name  string
				route string
				pt    f32.Point
			}{
				{"Board", "/board", f32.Pt(100, 74)},
				{"Skills", "/skills", f32.Pt(100, 120)},
				{"Instructions", "/instructions", f32.Pt(100, 158)},
				{"Memory", "/memory", f32.Pt(100, 196)},
				{"Hooks", "/hooks", f32.Pt(100, 234)},
				{"MCP", "/mcp", f32.Pt(100, 272)},
				{"Cookies", "/cookies", f32.Pt(100, 310)},
				{"Machines", "/machines", f32.Pt(100, 356)},
				{"Agents", "/agents", f32.Pt(100, 394)},
				{"Artifacts", "/artifacts", f32.Pt(100, 432)},
			}
			for _, tc := range navTargets {
				clickAt(tc.pt)
				if got := d.currentRoute(); got != tc.route {
					t.Fatalf("click %s at %v: route = %q, want %q", tc.name, tc.pt, got, tc.route)
				}
				waitScreenRoute(tc.route)
				render()
			}

			// 2. Brand MIXTAPE button navigates back to "/".
			clickAt(f32.Pt(70, 28))
			if got := d.currentRoute(); got != "/" {
				t.Fatalf("click MIXTAPE brand: route = %q, want /", got)
			}
			waitScreenRoute("/")
			render()

			// 3. Footer buttons: Synced -> /settings, This machine -> /_desktop/this-machine, Settings -> /settings.
			h := float32(vp.Y)
			clickAt(f32.Pt(100, h-173)) // Synced
			if got := d.currentRoute(); got != "/settings" {
				t.Fatalf("click Synced footer button: route = %q, want /settings", got)
			}
			waitScreenRoute("/settings")
			render()

			clickAt(f32.Pt(100, h-135)) // This machine
			if got := d.currentRoute(); got != policy.ThisMachinePath {
				t.Fatalf("click This machine footer button: route = %q, want %q", got, policy.ThisMachinePath)
			}
			render()

			clickAt(f32.Pt(100, h-97)) // Settings
			if got := d.currentRoute(); got != "/settings" {
				t.Fatalf("click Settings footer button: route = %q, want /settings", got)
			}
			waitScreenRoute("/settings")
			render()

			// 4. Theme switch icons: [Monitor (System) | Sun (Light) | Moon (Dark)].
			clickAt(f32.Pt(101, h-23)) // Sun -> ThemeLight
			d.mu.RLock()
			gotMode := d.themeMode
			d.mu.RUnlock()
			if gotMode != ThemeLight {
				t.Fatalf("click Sun theme icon: themeMode = %v, want ThemeLight", gotMode)
			}
			render()

			clickAt(f32.Pt(42, h-23)) // Monitor -> ThemeSystem
			d.mu.RLock()
			gotMode = d.themeMode
			d.mu.RUnlock()
			if gotMode != ThemeSystem {
				t.Fatalf("click Monitor theme icon: themeMode = %v, want ThemeSystem", gotMode)
			}
			render()

			clickAt(f32.Pt(160, h-23)) // Moon -> ThemeDark
			d.mu.RLock()
			gotMode = d.themeMode
			d.mu.RUnlock()
			if gotMode != ThemeDark {
				t.Fatalf("click Moon theme icon: themeMode = %v, want ThemeDark", gotMode)
			}
			render()

			// 5. Sign out footer button triggers sign-in modal & clears session.
			clickAt(f32.Pt(100, h-59)) // Sign out
			d.mu.RLock()
			gotModal := d.modalMode
			d.mu.RUnlock()
			if gotModal != authModalSignIn {
				t.Fatalf("click Sign out footer button: modalMode = %v, want authModalSignIn", gotModal)
			}
			render()

			// While modal is open, scrim must block left-nav clicks underneath, and Esc closes the modal.
			clickAt(f32.Pt(100, 120)) // Skills behind modal scrim
			if got := d.currentRoute(); got != "/settings" {
				t.Fatalf("click behind modal scrim changed route to %q, want /settings", got)
			}
			router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
			render()
			d.mu.RLock()
			gotModal = d.modalMode
			d.mu.RUnlock()
			if gotModal != authModalNone {
				t.Fatalf("Escape did not dismiss auth modal: modalMode = %v", gotModal)
			}
		})
	}

	// 6. Narrow 720x760: hamburger toggle opens drawer -> drawer nav click closes drawer & navigates,
	// plus scrim tap, mobile brand, and mobile sync pill.
	t.Run("narrow-720x760-drawer", func(t *testing.T) {
		d, _ := newTestApp(t)
		vp := image.Pt(720, 760)
		var router input.Router
		var ops op.Ops

		render := func() {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(vp),
				Source:      router.Source(),
			}
			d.layoutFrame(gtx)
			router.Frame(&ops)
		}

		clickAt := func(pt f32.Point) {
			router.Queue(
				pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
				pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
				pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
			)
			render()
		}

		render()

		// Click hamburger button in sticky 48dp mobile top bar.
		clickAt(f32.Pt(30, 27))
		if !d.chrome.DrawerOpen {
			t.Fatal("click hamburger toggle: DrawerOpen = false, want true")
		}
		render()

		// Click Skills inside the open slide-over drawer.
		clickAt(f32.Pt(100, 122))
		if d.chrome.DrawerOpen {
			t.Fatal("click Skills in drawer: DrawerOpen = true, want false")
		}
		if got := d.currentRoute(); got != "/skills" {
			t.Fatalf("click Skills in drawer: route = %q, want /skills", got)
		}
		render()

		// Mobile brand navigates back to "/".
		clickAt(f32.Pt(95, 27))
		if got := d.currentRoute(); got != "/" {
			t.Fatalf("click mobile brand: route = %q, want /", got)
		}
		render()

		// Mobile sync pill navigates to "/settings".
		clickAt(f32.Pt(670, 27))
		if got := d.currentRoute(); got != "/settings" {
			t.Fatalf("click mobile sync pill: route = %q, want /settings", got)
		}
		render()

		// Verify Escape closes an open drawer, and scrim tap closes an open drawer.
		clickAt(f32.Pt(30, 27))
		if !d.chrome.DrawerOpen {
			t.Fatal("re-open drawer: DrawerOpen = false, want true")
		}
		render()
		router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
		render()
		if d.chrome.DrawerOpen {
			t.Fatal("Escape key did not close mobile drawer")
		}
		clickAt(f32.Pt(30, 27))
		render()
		clickAt(f32.Pt(500, 300)) // scrim outside 256dp drawer
		if d.chrome.DrawerOpen {
			t.Fatal("scrim tap did not close mobile drawer")
		}
	})

	// 7. Short height 1280x520: pinned footer remains unclipped & clickable while nav scrolls.
	t.Run("short-1280x520-pinned-footer", func(t *testing.T) {
		d, _ := newTestApp(t)
		vp := image.Pt(1280, 520)
		var router input.Router
		var ops op.Ops

		render := func() {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(vp),
				Source:      router.Source(),
			}
			d.layoutFrame(gtx)
			router.Frame(&ops)
		}
		clickAt := func(pt f32.Point) {
			router.Queue(
				pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
				pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
				pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
			)
			render()
		}

		render()
		clickAt(f32.Pt(100, 520-135)) // This machine
		if got := d.currentRoute(); got != policy.ThisMachinePath {
			t.Fatalf("short viewport click This machine: route = %q, want %q", got, policy.ThisMachinePath)
		}
		render()
		clickAt(f32.Pt(100, 520-97)) // Settings
		if got := d.currentRoute(); got != "/settings" {
			t.Fatalf("short viewport click Settings: route = %q, want /settings", got)
		}
	})

	// 8. CodeEditor inside a SectionCard must not block sibling buttons above it, and Cmd+S still saves.
	t.Run("code-editor-does-not-block-siblings", func(t *testing.T) {
		th := NewTheme(shaper, true)
		var topBtn widget.Clickable
		topClicked := false
		var saved string
		ce := &CodeEditor{
			OnSave: func(content string) { saved = content },
		}
		ce.SetContent("hook.toml", "command = 'echo hi'")

		var router input.Router
		var ops op.Ops
		vp := image.Pt(800, 500)
		render := func() {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(vp),
				Source:      router.Source(),
			}
			if topBtn.Clicked(gtx) {
				topClicked = true
			}
			SectionCard{Title: "Edit"}.Layout(gtx, th, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{Label: "Top Action", Variant: ButtonSecondary}.Layout(gtx, th, &topBtn)
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return ce.Layout(gtx, th)
					}),
				)
			})
			router.Frame(&ops)
		}

		render()
		// Locate topBtn via hover to click it accurately.
		var btnPt f32.Point
		for y := 40; y < 120; y += 4 {
			pt := f32.Pt(50, float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if topBtn.Hovered() {
				btnPt = pt
				break
			}
		}
		if btnPt == (f32.Point{}) {
			t.Fatal("topBtn above CodeEditor was not hoverable (pointer blocked)")
		}
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: btnPt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: btnPt},
		)
		render()
		if !topClicked {
			t.Fatal("topBtn above CodeEditor did not receive click")
		}
		router.Queue(key.Event{Name: "S", Modifiers: key.ModShortcut, State: key.Press})
		render()
		if saved != "command = 'echo hi'" {
			t.Fatalf("Cmd+S on CodeEditor saved = %q, want %q", saved, "command = 'echo hi'")
		}
	})
}

func TestSendUpdateOpensPersistentSendReviewModal(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}

	var confirmStartCalls atomic.Int32
	var screenCalls atomic.Int32
	var sendReviewURL atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"csrf": "csrf-send-update-test",
				"auth": coreui.AuthState{SignedIn: true, EditUnlocked: true},
			}); encErr != nil {
				t.Errorf("encode csrf: %v", encErr)
			}
		case "/api/ui/screen":
			screenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(buildTestNavScreen("/settings")); encErr != nil {
				t.Errorf("encode screen: %v", encErr)
			}
		case "/auth/app/confirm/start":
			confirmStartCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]string{
				"grant": "cached-instant-grant",
			}); encErr != nil {
				t.Errorf("encode confirm start: %v", encErr)
			}
		case "/api/ui/action":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			u, ok := sendReviewURL.Load().(string)
			if !ok {
				u = ""
			}
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"error":           "passkey_required",
				"summary":         "Signing and sending this update requires your passkey. Review and sign it in your browser.",
				"message":         "Signing and sending this update requires your passkey. Review and sign it in your browser.",
				"send_review_url": u,
			}); encErr != nil {
				t.Errorf("encode action 403: %v", encErr)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	wantReviewURL := srv.URL + "/settings#updates"
	sendReviewURL.Store(wantReviewURL)

	hc, err := NewHubClient(srv.URL, "c1", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer hc.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var openedMu sync.Mutex
	var openedURLs []string
	d := &DesktopApp{
		cfg: RunConfig{
			WindowMode: policy.ModeHub,
			HubOrigin:  srv.URL,
		},
		lightTh:   NewTheme(shaper, false),
		darkTh:    NewTheme(shaper, true),
		hub:       hc,
		renderer:  &ScreenRenderer{},
		machine:   NewThisMachineView(nil, "", "", false, nil),
		route:     "/settings",
		screen:    buildTestNavScreen("/settings"),
		screenSeq: 1,
		hasScreen: true,
		themeMode: ThemeDark,
		openExternalFn: func(u string) error {
			openedMu.Lock()
			openedURLs = append(openedURLs, u)
			openedMu.Unlock()
			return nil
		},
		ctx:    ctx,
		cancel: cancel,
		chrome: ChromeState{
			ThemeMode: ThemeDark,
			Sync:      SyncStatus{Tone: LEDLive, Label: "Synced"},
		},
	}

	// 1. Clicking Send update opens persistent authModalSendReview without calling /auth/app/confirm/start.
	d.executeMutation(coreui.Action{ID: "send_update", Label: "Send update", Kind: coreui.ActionMutate}, "", nil, "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.RLock()
		mode := d.modalMode
		d.mu.RUnlock()
		if mode == authModalSendReview {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	d.mu.RLock()
	gotMode := d.modalMode
	gotURL := d.modalURL
	gotToast := d.toastText
	prevSeq := d.screenSeq
	d.mu.RUnlock()
	if gotMode != authModalSendReview {
		t.Fatalf("modalMode = %v, want authModalSendReview (toast=%q)", gotMode, gotToast)
	}
	if gotURL != wantReviewURL {
		t.Fatalf("modalURL = %q, want %q", gotURL, wantReviewURL)
	}
	if gotToast != "" {
		t.Fatalf("unexpected error toast while opening Send review modal: %q", gotToast)
	}
	if got := confirmStartCalls.Load(); got != 0 {
		t.Fatalf("send_update must never call /auth/app/confirm/start, got %d calls", got)
	}

	// 2. Immediate SSE / live screen refresh must NOT dismiss or flash the confirmation modal.
	d.fetchLiveScreen("/settings")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.RLock()
		seq := d.screenSeq
		d.mu.RUnlock()
		if seq > prevSeq {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if screenCalls.Load() == 0 {
		t.Fatal("expected live screen refresh to complete")
	}
	d.mu.RLock()
	stillMode := d.modalMode
	stillURL := d.modalURL
	d.mu.RUnlock()
	if stillMode != authModalSendReview || stillURL != wantReviewURL {
		t.Fatalf("screen refresh clobbered Send review modal: mode=%v url=%q", stillMode, stillURL)
	}

	// 3. Clicking the primary "Review & sign in browser" button opens wantReviewURL and closes the modal.
	var router input.Router
	var ops op.Ops
	vp := image.Pt(1280, 760)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      router.Source(),
		}
		d.layoutFrame(gtx)
		router.Frame(&ops)
	}
	render()
	var btnPt f32.Point
	for y := 300; y < 560 && btnPt == (f32.Point{}); y += 6 {
		for x := 430; x < 740; x += 20 {
			pt := f32.Pt(float32(x), float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if d.modalPrimaryBtn.Hovered() {
				btnPt = pt
				break
			}
		}
	}
	if btnPt == (f32.Point{}) {
		t.Fatal("Review & sign in browser button was not hoverable inside Send review modal")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: btnPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: btnPt},
	)
	render()

	openedMu.Lock()
	opened := append([]string(nil), openedURLs...)
	openedMu.Unlock()
	if len(opened) != 1 || opened[0] != wantReviewURL {
		t.Fatalf("opened URLs = %v, want [%q]", opened, wantReviewURL)
	}
	d.mu.RLock()
	closedMode := d.modalMode
	d.mu.RUnlock()
	if closedMode != authModalNone {
		t.Fatalf("modal should close after launching browser review, got mode=%v", closedMode)
	}

	// 4. Fail-closed: cross-origin send_review_url must be rejected and never open modal.
	sendReviewURL.Store("https://evil.example/settings#updates")
	d.mu.Lock()
	d.toastText = ""
	d.toastIsErr = false
	d.mu.Unlock()
	d.executeMutation(coreui.Action{ID: "send_update", Label: "Send update", Kind: coreui.ActionMutate}, "", nil, "")
	errMsg := waitForErrorToast(t, d)
	if !strings.Contains(errMsg, "paired hub origin") {
		t.Fatalf("cross-origin send_review_url toast = %q, want paired hub origin refusal", errMsg)
	}
	d.mu.RLock()
	badMode := d.modalMode
	d.mu.RUnlock()
	if badMode != authModalNone {
		t.Fatalf("cross-origin send_review_url must not open modal, got mode=%v", badMode)
	}
}

func TestVerificationCodeRowSpacerSeparatesDigits(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	const code = "193 082"
	formatted := "193 · 082"

	var ops op.Ops
	measure := func(maxX int, fn func(layout.Context) layout.Dimensions) layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Max: image.Pt(maxX, 200)},
		}
		return fn(gtx)
	}

	ledDims := measure(400, func(gtx layout.Context) layout.Dimensions {
		return th.StatusLED(gtx, LEDAccent, "Verification code")
	})
	codeDims := measure(400, func(gtx layout.Context) layout.Dimensions {
		return th.Text(gtx, FontMonoMedium(), unit.Sp(16), th.Palette.Ink, formatted)
	})

	const modalWidth = 390
	rowDims := measure(modalWidth, func(gtx layout.Context) layout.Dimensions {
		return layoutVerificationCodeRow(gtx, th, code)
	})
	// Padding is 12dp left + 12dp right; Flexed(1) spacer must expand row to modalWidth
	// and always leave strictly positive horizontal separation >= 12dp between label and digits.
	minUnspacedWidth := ledDims.Size.X + codeDims.Size.X + 24
	if rowDims.Size.X < modalWidth-2 {
		t.Fatalf("verification code row width = %d, want full card width (~%d) via Flexed(1) spacer (unspaced=%d)", rowDims.Size.X, modalWidth, minUnspacedWidth)
	}
	if gap := rowDims.Size.X - minUnspacedWidth; gap < 12 {
		t.Fatalf("verification code row horizontal gap = %dpx, want >= 12px (row=%d, led=%d, code=%d)", gap, rowDims.Size.X, ledDims.Size.X, codeDims.Size.X)
	}
}

func TestUnlockFlowModalCopyActionConfirmVsEditUnlock(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/app/confirm/start" {
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]string{
				"code":        "193 082",
				"approve_url": "http://" + r.Host + "/auth/app/confirm/tok1234567890",
				"poll":        "poll1234567890",
			}); encErr != nil {
				t.Errorf("encode confirm start: %v", encErr)
			}
			return
		}
		if r.URL.Path == "/auth/app/confirm/poll" {
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]any{"approved": false}); encErr != nil {
				t.Errorf("encode confirm poll: %v", encErr)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	hc, err := NewHubClient(srv.URL, "c1", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer hc.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	newApp := func() *DesktopApp {
		return &DesktopApp{
			cfg:            RunConfig{WindowMode: policy.ModeHub, HubOrigin: srv.URL},
			lightTh:        NewTheme(shaper, false),
			darkTh:         NewTheme(shaper, true),
			hub:            hc,
			renderer:       &ScreenRenderer{},
			machine:        NewThisMachineView(nil, "", "", false, nil),
			route:          "/settings",
			screen:         buildTestNavScreen("/settings"),
			hasScreen:      true,
			themeMode:      ThemeDark,
			openExternalFn: func(string) error { return nil },
			ctx:            ctx,
			cancel:         cancel,
		}
	}

	// 1. Sensitive-action confirmation (confirmAction != "unlock_edit" or pending != nil)
	//    must use "CONFIRM ACTION", dismiss "Cancel", and retry "Try again".
	dAction := newApp()
	dAction.startUnlockFlow("apply_updates", "Confirm installing the Hub update.", &pendingMutation{
		act: coreui.Action{ID: "apply_updates"},
	})
	dAction.mu.RLock()
	actTitle := dAction.modalTitle
	actFlag := dAction.modalIsActionConfirm
	dAction.mu.RUnlock()
	dAction.closeAuthModal()

	if actTitle != "CONFIRM ACTION" || !actFlag {
		t.Fatalf("sensitive-action confirm: title=%q isActionConfirm=%v, want CONFIRM ACTION / true", actTitle, actFlag)
	}
	primWithURL, cancelAct, _ := authModalButtonLabels(authModalUnlock, true, srv.URL+"/auth/app/confirm/tok1234567890")
	if primWithURL != "Open in browser" || cancelAct != "Cancel" {
		t.Fatalf("action confirm with URL labels = (%q, %q), want (Open in browser, Cancel)", primWithURL, cancelAct)
	}
	primRetry, cancelRetry, _ := authModalButtonLabels(authModalUnlock, true, "")
	if primRetry != "Try again" || cancelRetry != "Cancel" {
		t.Fatalf("action confirm retry labels = (%q, %q), want (Try again, Cancel)", primRetry, cancelRetry)
	}

	// 2. Genuine read-only edit unlock (confirmAction == "unlock_edit" && pending == nil)
	//    keeps "UNLOCK MIXTAPE", "Stay read-only", and "Unlock with passkey".
	dUnlock := newApp()
	dUnlock.startUnlockFlow("unlock_edit", "", nil)
	dUnlock.mu.RLock()
	unlockTitle := dUnlock.modalTitle
	unlockFlag := dUnlock.modalIsActionConfirm
	dUnlock.mu.RUnlock()
	dUnlock.closeAuthModal()

	if unlockTitle != "UNLOCK MIXTAPE" || unlockFlag {
		t.Fatalf("edit unlock: title=%q isActionConfirm=%v, want UNLOCK MIXTAPE / false", unlockTitle, unlockFlag)
	}
	primUnlock, cancelUnlock, _ := authModalButtonLabels(authModalUnlock, false, "")
	if primUnlock != "Unlock with passkey" || cancelUnlock != "Stay read-only" {
		t.Fatalf("edit unlock labels = (%q, %q), want (Unlock with passkey, Stay read-only)", primUnlock, cancelUnlock)
	}
}

func TestValidateSendReviewURLRejectsControlCharsAndOpenModalValidatesDefensively(t *testing.T) {
	hc, err := NewHubClient("https://hub.example", "c1", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer hc.Close()

	for _, bad := range []string{
		"\nhttps://hub.example/settings#updates",
		"https://hub.example/settings#updates\r",
		"\thttps://hub.example/settings#updates",
		"https://hub.example/settings\x00#updates",
		"https://hub.example/settings#updates\x7f",
		"https://evil.example/settings#updates",
	} {
		if got, vErr := hc.validateSameOriginSendReviewURL(bad); vErr == nil {
			t.Fatalf("validateSameOriginSendReviewURL(%q) = %q, want error", bad, got)
		}
	}

	if got, vErr := hc.validateSameOriginSendReviewURL("https://hub.example/settings#updates"); vErr != nil || got != "https://hub.example/settings#updates" {
		t.Fatalf("validateSameOriginSendReviewURL(valid) = (%q, %v), want valid URL", got, vErr)
	}

	// Calling openSendReviewModal directly with an off-origin URL must fail closed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &DesktopApp{
		hub:    hc,
		ctx:    ctx,
		cancel: cancel,
	}
	d.openSendReviewModal("Sign update", "https://evil.example/settings#updates")
	d.mu.RLock()
	mode := d.modalMode
	toast := d.toastText
	isErr := d.toastIsErr
	d.mu.RUnlock()
	if mode != authModalNone {
		t.Fatalf("openSendReviewModal opened modal for off-origin URL: mode=%v", mode)
	}
	if !isErr || !strings.Contains(toast, "paired hub origin") {
		t.Fatalf("openSendReviewModal off-origin toast = (%q, isErr=%v), want paired hub origin error", toast, isErr)
	}
}

func TestCookiesParityPrimitivesAndLayout(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	// 1. Non-truncating WrapText ListRow expands vertically vs 1-line clipped row.
	longSub := "Empties the hub's cookie vault, marks every synced site as blocked, and tells your agent machines to remove every cookie they were given."
	var ops op.Ops
	rowConstraints := layout.Constraints{Min: image.Pt(360, 0), Max: image.Pt(360, 400)}
	gtxClip := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: rowConstraints,
	}
	dClip := ListRow{Title: "Revoke all", Subtitle: longSub, WrapText: false}.Layout(gtxClip, th)
	ops.Reset()
	gtxWrap := layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: rowConstraints,
	}
	dWrap := ListRow{Title: "Revoke all", Subtitle: longSub, WrapText: true}.Layout(gtxWrap, th)
	if dWrap.Size.Y <= dClip.Size.Y {
		t.Fatalf("WrapText=true height (%d) must exceed 1-line clipped height (%d)", dWrap.Size.Y, dClip.Size.Y)
	}

	// 2. Section.Tabs, Section.SearchPlaceholder, Section.FormFirst, ListRow.Segmented,
	//    ListRow.Select, and ListRow.InfoPopover render and dispatch cleanly.
	scr := coreui.Screen{
		Route:      "/cookies",
		Kind:       "cookies",
		Title:      "Cookies",
		Stripe:     "cookies",
		CountLabel: "1 domain · 2 cookies",
		Sections: []coreui.Section{
			{
				ID:    "cookies-machines",
				Title: "Machines",
				Count: 1,
				Rows: []coreui.ListRow{{
					ID:       "m1",
					Title:    "laptop",
					Subtitle: "Shares sign-ins ✓",
					WrapText: true,
					Segmented: []coreui.RowSegmentOption{
						{Value: "off", Label: "Off", Action: coreui.Action{ID: "cookies_machine_role", Kind: coreui.ActionMutate, Payload: map[string]string{"client_id": "m1", "role": "off"}}},
						{Value: "source", Label: "Shares sign-ins", Active: true, Action: coreui.Action{ID: "cookies_machine_role", Kind: coreui.ActionMutate, Payload: map[string]string{"client_id": "m1", "role": "source"}}},
						{Value: "sink", Label: "Receives sign-ins", Action: coreui.Action{ID: "cookies_machine_role", Kind: coreui.ActionMutate, Payload: map[string]string{"client_id": "m1", "role": "sink"}}},
						{Value: "both", Label: "Both", Action: coreui.Action{ID: "cookies_machine_role", Kind: coreui.ActionMutate, Payload: map[string]string{"client_id": "m1", "role": "both"}}},
					},
					Select: &coreui.RowSelect{
						Name:  "browser",
						Value: "",
						Options: []coreui.FieldOption{
							{Value: "", Label: "Any browser"},
							{Value: "chromium", Label: "Chrome"},
							{Value: "firefox", Label: "Firefox"},
						},
						Action: coreui.Action{
							ID:      "cookies_machine_role",
							Kind:    coreui.ActionMutate,
							Target:  "m1",
							Payload: map[string]string{"client_id": "m1", "role": "source"},
						},
					},
					Hint:    "Waiting for laptop.",
					HintCLI: "mxtp cookies enable --source",
				}},
			},
			{
				ID:    "cookies-policy",
				Title: "Policy",
				Rows: []coreui.ListRow{
					{
						ID:          "cookies-sites-that-sync",
						Title:       "Sites that sync",
						InfoPopover: "Only allowed sites vs All except blocked.",
						WrapText:    true,
						Segmented: []coreui.RowSegmentOption{
							{Value: "allowlist", Label: "Only allowed sites", Active: true, Action: coreui.Action{ID: "cookies_mode", Kind: coreui.ActionMutate, Payload: map[string]string{"mode": "allowlist"}}},
							{Value: "blocklist", Label: "All except blocked", Action: coreui.Action{ID: "cookies_mode", Kind: coreui.ActionMutate, Payload: map[string]string{"mode": "blocklist"}}},
						},
					},
					{
						ID:          "cookies-never-synced",
						Title:       "Never synced",
						InfoPopover: "This hub's own address never syncs.",
						Badges:      []coreui.Badge{{Label: "localhost", Tone: coreui.ToneNeutral, Icon: "lock"}},
					},
				},
			},
			{
				ID:                "cookies-domains",
				Title:             "Domains",
				Count:             1,
				SearchPlaceholder: "Filter domains or cookie names…",
				FormFirst:         true,
				Tabs: []coreui.Tab{
					{ID: "kept", Label: "Synced", Route: "/cookies?show=kept", Count: 1, Active: true},
					{ID: "revoked", Label: "Blocked", Route: "/cookies?show=revoked", Count: 1},
					{ID: "all", Label: "All", Route: "/cookies?show=all", Count: 2},
				},
				Form: &coreui.Form{
					ID:          "cookies-add-site",
					SubmitLabel: "Allow website",
					Action:      coreui.Action{ID: "cookies_site_add", Kind: coreui.ActionMutate},
					Fields:      []coreui.Field{{Name: "domain", Label: "Website", Kind: coreui.FieldText}},
				},
				Rows: []coreui.ListRow{{ID: "site-example.com", Title: "example.com"}},
			},
		},
	}

	var sr ScreenRenderer
	var navigated string
	var dispatched []coreui.Action
	cb := ScreenCallbacks{
		OnNavigate: func(r string) { navigated = r },
		OnAction:   func(act coreui.Action, _ string, _ []byte) { dispatched = append(dispatched, act) },
	}

	var router input.Router
	renderFrame := func() layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1040, 760)),
		}
		d := sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
		return d
	}

	dims := renderFrame()
	if dims.Size.X == 0 || dims.Size.Y == 0 {
		t.Fatalf("expected non-zero render dimensions, got %v", dims.Size)
	}

	// Verify Section.Tabs SegmentedControl state was created for cookies-domains.
	domTabSeg := sr.segments["sectabs:main:2:cookies-domains"]
	if domTabSeg == nil || domTabSeg.Selected != 0 {
		t.Fatalf("expected sectabs SegmentedControl at index 0, got %+v", domTabSeg)
	}
	// Simulate clicking "Blocked" tab (index 1).
	domTabSeg.clicks[1].Click()
	renderFrame()
	if navigated != "/cookies?show=revoked" {
		t.Fatalf("Section.Tabs click navigated = %q, want /cookies?show=revoked", navigated)
	}

	// Verify ListRow.Segmented role selector click dispatches cookies_machine_role.
	roleSeg := sr.segments["rowseg:main:0:0:m1"]
	if roleSeg == nil || roleSeg.Selected != 1 {
		t.Fatalf("expected machine role SegmentedControl at index 1, got %+v", roleSeg)
	}
	roleSeg.clicks[2].Click()
	renderFrame()
	if len(dispatched) == 0 || dispatched[len(dispatched)-1].ID != "cookies_machine_role" || dispatched[len(dispatched)-1].Payload["role"] != "sink" {
		t.Fatalf("role Segmented click dispatched = %+v, want cookies_machine_role role=sink", dispatched)
	}

	// Verify ListRow.Select opens inline browser options and dispatches browser payload.
	selKey := "rowsel:main:0:0:m1"
	sr.click(selKey).Click()
	renderFrame()
	if !sr.pickerOpen[selKey] {
		t.Fatalf("expected RowSelect picker %q to open on click", selKey)
	}
	// Render once more so option clickables are materialized, then click "firefox" (index 2).
	renderFrame()
	sr.click(selKey + ":opt:2:firefox").Click()
	renderFrame()
	if sr.pickerOpen[selKey] {
		t.Fatalf("expected RowSelect picker %q to close after selection", selKey)
	}
	lastAct := dispatched[len(dispatched)-1]
	if lastAct.ID != "cookies_machine_role" || lastAct.Payload["browser"] != "firefox" || lastAct.Payload["client_id"] != "m1" {
		t.Fatalf("RowSelect option click dispatched = %+v, want cookies_machine_role browser=firefox", lastAct)
	}
}

func TestLayoutUnpairedLocalHubSetupCardAndIPCDispatch(t *testing.T) {
	type ipcCall struct {
		method string
		params string
	}
	var mu sync.Mutex
	var calls []ipcCall
	callCh := make(chan ipcCall, 16)

	ipc := &fakeDaemonIPC{
		onCall: func(method string, params json.RawMessage) (json.RawMessage, error) {
			c := ipcCall{method: method, params: string(params)}
			mu.Lock()
			calls = append(calls, c)
			mu.Unlock()
			callCh <- c
			switch method {
			case "hub_setup_checks":
				return json.RawMessage(`{"os_supported":true,"tailscale_installed":false,"tailscale_running":false,"hub_installed":true,"hub_configured":false}`), nil
			case "setup_local_hub":
				return json.RawMessage(`{"ok":true,"hub_url":"http://localhost:7443","setup_opened":true}`), nil
			case "open_hub_first_run":
				return json.RawMessage(`{"ok":true}`), nil
			case "get_status":
				return json.RawMessage(`{"paired":false}`), nil
			case "get_update_status":
				return json.RawMessage(`{"state":"up_to_date"}`), nil
			default:
				return json.RawMessage(`{}`), nil
			}
		},
	}

	view := NewThisMachineView(ipc, "http://127.0.0.1:49152/index.html", "http://127.0.0.1:49152/index.html", true, nil)

	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, false)
	var router input.Router
	var ops op.Ops
	render := func() layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(900, 1200)),
			Source:      router.Source(),
		}
		d := view.LayoutUnpaired(gtx, th)
		router.Frame(&ops)
		return d
	}

	waitIdle := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			view.mu.RLock()
			busy := view.busyMsg
			view.mu.RUnlock()
			if busy == "" {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timed out waiting for unpaired ThisMachineView IPC to finish")
	}

	waitForMethod := func(want string) ipcCall {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case c := <-callCh:
				if c.method == want {
					return c
				}
			case <-deadline:
				t.Fatalf("timed out waiting for IPC method %q", want)
			}
		}
	}

	if dims := render(); dims.Size.X == 0 || dims.Size.Y == 0 {
		t.Fatalf("LayoutUnpaired returned empty dimensions: %v", dims.Size)
	}

	// 1. Click "Check readiness" -> dispatches hub_setup_checks and populates readiness state.
	view.checkHubSetupBtn.Click()
	render()
	waitForMethod("hub_setup_checks")
	waitIdle()
	view.mu.RLock()
	loaded := view.hubSetupLoaded
	supported := view.hubSetup.OSSupported
	view.mu.RUnlock()
	if !loaded || !supported {
		t.Fatalf("hub_setup_checks did not update view state: loaded=%v supported=%v", loaded, supported)
	}

	// 2. Click "Set up local Hub" -> dispatches setup_local_hub with mode=local and enters waiting-browser state.
	view.setupLocalHubBtn.Click()
	render()
	setupCall := waitForMethod("setup_local_hub")
	if !strings.Contains(setupCall.params, `"mode":"local"`) {
		t.Fatalf("setup_local_hub params = %s, want mode=local", setupCall.params)
	}
	waitIdle()
	view.mu.RLock()
	waiting := view.hubSetupWaitingBrowser
	view.mu.RUnlock()
	if !waiting {
		t.Fatal("expected hubSetupWaitingBrowser=true after setup_local_hub opened browser")
	}

	// 3. Re-render so "Open setup link again" is visible, then click -> dispatches open_hub_first_run.
	render()
	view.reopenSetupLinkBtn.Click()
	render()
	waitForMethod("open_hub_first_run")
	waitIdle()
}

func TestSectionFormFirstWithCollapsibleRowsToggle(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, false)
	sr := &ScreenRenderer{}

	var dispatched []coreui.Action
	cb := ScreenCallbacks{
		OnAction: func(act coreui.Action, _ string, _ []byte) {
			dispatched = append(dispatched, act)
		},
	}

	scr := coreui.Screen{
		Route: "/settings",
		Kind:  "settings",
		Title: "Settings",
		Sections: []coreui.Section{
			{
				ID:                   "dreaming",
				Title:                "Dreaming",
				FormFirst:            true,
				RowsCollapsibleTitle: "Past Dreams",
				RowsDefaultCollapsed: true,
				PageLimit:            1,
				Form: &coreui.Form{
					ID:          "dream-settings",
					SubmitLabel: "Save dreaming",
					Action:      coreui.Action{ID: "dream_save", Label: "Save dreaming", Kind: coreui.ActionMutate},
					Fields: []coreui.Field{
						{Name: "enabled", Label: "Dreaming enabled", Kind: coreui.FieldToggle, Value: "true"},
					},
				},
				Rows: []coreui.ListRow{
					{ID: "dream-run-0", Title: "2026-12-20 (Light, box)", Subtitle: "Mode & scopes: Light"},
					{ID: "dream-run-1", Title: "2026-12-19 (Deep, box)", Subtitle: "Merged 2 notes"},
				},
			},
		},
	}

	var router input.Router
	var ops op.Ops
	renderFrame := func() layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1040, 760)),
		}
		d := sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
		return d
	}

	// Frame 1: collapsed by default -> rows and Show more button are hidden.
	renderFrame()
	if !sr.rowsFolded["dreaming"] {
		t.Fatalf("expected dreaming rows to start collapsed")
	}
	if _, exists := sr.clicks["secmore:main:0:dreaming"]; exists {
		t.Fatalf("expected Show more clickable not to be materialized while rows are collapsed")
	}

	// Form submit button above collapsed Past Dreams still works without click-swallowing.
	submitClk := sr.clicks["formsubmit:dream-settings"]
	if submitClk == nil {
		t.Fatalf("expected form submit clickable above collapsed rows")
	}
	submitClk.Click()
	renderFrame()
	if len(dispatched) != 1 || dispatched[0].ID != "dream_save" {
		t.Fatalf("expected dream_save action from form above collapsed rows, got %+v", dispatched)
	}

	// Click "Past Dreams" disclosure header -> expands rows and reveals Show more pagination.
	toggleClk := sr.clicks["secrows:main:0:dreaming"]
	if toggleClk == nil {
		t.Fatalf("expected secrows toggle clickable for Past Dreams")
	}
	toggleClk.Click()
	renderFrame()
	if sr.rowsFolded["dreaming"] {
		t.Fatalf("expected dreaming rows to expand after clicking Past Dreams")
	}
	// Render once more so expanded rows & Show more button materialize cleanly.
	renderFrame()
	moreClk := sr.clicks["secmore:main:0:dreaming"]
	if moreClk == nil {
		t.Fatalf("expected Show more clickable after expanding Past Dreams with PageLimit=1")
	}
	// Click Show more -> increases pageShown without collapsing Past Dreams.
	moreClk.Click()
	renderFrame()
	if sr.rowsFolded["dreaming"] {
		t.Fatalf("clicking Show more must not collapse Past Dreams")
	}
	if sr.pageShown["dreaming"] < 2 {
		t.Fatalf("pageShown[dreaming] = %d, want >= 2 after Show more click", sr.pageShown["dreaming"])
	}
}

func TestPointerClickIsolationListRowAndSectionCard(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	scr := coreui.Screen{
		Route: "/hooks",
		Kind:  "hooks",
		Title: "Hooks",
		Sections: []coreui.Section{
			{
				ID:          "hook-proposals",
				Title:       "Proposed hooks",
				Count:       1,
				Collapsible: true,
				Collapsed:   false,
				InfoPopover: "Proposed hooks stay inactive until approved.",
				Actions: []coreui.Action{
					{ID: "check_updates", Label: "Check for updates", Kind: coreui.ActionMutate},
				},
				Rows: []coreui.ListRow{
					{
						ID:          "prop-1",
						Title:       "pre-commit-lint",
						Subtitle:    "Proposed from workstation · 5 files",
						Meta:        "Claude",
						InfoPopover: "Runs lint checks before commit.",
						Actions: []coreui.Action{
							{ID: "proposal_approve", Label: "Approve & Enable", Kind: coreui.ActionMutate, Tone: coreui.ActionTonePrimary, Payload: map[string]string{"id": "prop-1", "mode": "enable"}},
							{ID: "proposal_pause", Label: "Approve Paused", Kind: coreui.ActionMutate, Payload: map[string]string{"id": "prop-1", "mode": "paused"}},
							{ID: "proposal_reject", Label: "Reject", Kind: coreui.ActionMutate, Tone: coreui.ActionToneDanger, Payload: map[string]string{"id": "prop-1"}},
						},
						Details: &coreui.RowDetails{
							Summary: "Adds pre-commit hook script.",
						},
					},
					{
						ID:       "nav-row",
						Title:    "audit-hook",
						Subtitle: "Enabled on all machines",
						Route:    "/hooks/audit-hook",
						Actions: []coreui.Action{
							{ID: "hook_delete", Label: "Delete", Kind: coreui.ActionMutate, Tone: coreui.ActionToneDanger},
						},
					},
				},
			},
			{
				ID:          "skill-pack-github",
				Title:       "GitHub skill pack",
				Count:       3,
				Collapsible: true,
				Collapsed:   false,
				Actions: []coreui.Action{
					{ID: "skill_pack_check_updates", Label: "Check for updates", Kind: coreui.ActionMutate},
				},
				Rows: []coreui.ListRow{
					{ID: "sk-1", Title: "deploy-helper", Subtitle: "Synced from pack"},
				},
			},
		},
	}

	var sr ScreenRenderer
	var dispatched []coreui.Action
	var navigated []string
	cb := ScreenCallbacks{
		OnAction:   func(act coreui.Action, _ string, _ []byte) { dispatched = append(dispatched, act) },
		OnNavigate: func(route string) { navigated = append(navigated, route) },
	}

	var router input.Router
	var ops op.Ops
	vp := image.Pt(1040, 760)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
		}
		sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
	}

	locateClickable := func(clk *widget.Clickable, name string) f32.Point {
		t.Helper()
		if clk == nil {
			t.Fatalf("clickable %s is nil", name)
		}
		// Coarse pass first (hits wide titles/buttons immediately), then finer passes
		// for compact 14-20px targets like (i) popovers and chevrons.
		for _, step := range [][2]int{{40, 20}, {12, 12}, {6, 6}} {
			dx, dy := step[0], step[1]
			for y := 60; y < 520; y += dy {
				for x := 20; x < vp.X-10; x += dx {
					pt := f32.Pt(float32(x), float32(y))
					router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
					render()
					if clk.Hovered() {
						return pt
					}
				}
			}
		}
		t.Fatalf("could not locate hover point for clickable %s", name)
		return f32.Point{}
	}

	clickAt := func(pt f32.Point) {
		router.Queue(
			pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt},
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: pt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pt},
		)
		render()
	}

	render()

	expandKey := "main:0:rowexp:0:prop-1"
	approveClk := sr.clicks["rowact:main:0:0:0:proposal_approve"]
	titleClk := sr.clicks[expandKey]
	chevClk := sr.clicks[expandKey+":chev"]
	rowPop := sr.popovers["rowpop:main:0:0:prop-1"]
	if rowPop == nil {
		t.Fatal("expected row InfoPopover to be materialized")
	}

	// 1. Clicking Approve & Enable via real pointer Press/Release dispatches proposal_approve
	//    and MUST NOT expand the row.
	approvePt := locateClickable(approveClk, "Approve & Enable")
	clickAt(approvePt)
	if len(dispatched) != 1 || dispatched[0].ID != "proposal_approve" {
		t.Fatalf("Approve & Enable click dispatched = %+v, want [proposal_approve]", dispatched)
	}
	if sr.rowExpanded[expandKey] {
		t.Fatalf("clicking Approve & Enable bubbled to row expand: rowExpanded[%q] = true, want false", expandKey)
	}

	// 2. Clicking the (i) TitleAccessory popover opens the popover without expanding the row or dispatching actions.
	rowPopPt := locateClickable(&rowPop.click, "row InfoPopover")
	clickAt(rowPopPt)
	if !rowPop.Open {
		t.Fatal("clicking row (i) popover did not open it")
	}
	if sr.rowExpanded[expandKey] {
		t.Fatalf("clicking row (i) popover bubbled to row expand: rowExpanded[%q] = true, want false", expandKey)
	}
	if len(dispatched) != 1 {
		t.Fatalf("clicking row (i) popover unexpectedly dispatched action: %+v", dispatched)
	}
	// Close popover so coordinates stay compact for subsequent clicks.
	clickAt(rowPopPt)

	// 3. Clicking the row title expands the row without dispatching proposal_approve.
	titlePt := locateClickable(titleClk, "proposal row title")
	clickAt(titlePt)
	if !sr.rowExpanded[expandKey] {
		t.Fatalf("clicking proposal row title did not expand row: rowExpanded[%q] = false", expandKey)
	}
	if len(dispatched) != 1 {
		t.Fatalf("clicking row title unexpectedly dispatched action: %+v", dispatched)
	}

	// 4. Clicking the far-right chevron collapses the row without dispatching proposal_approve.
	chevPt := locateClickable(chevClk, "proposal row chevron")
	clickAt(chevPt)
	if sr.rowExpanded[expandKey] {
		t.Fatalf("clicking proposal row chevron did not collapse row: rowExpanded[%q] = true", expandKey)
	}
	if len(dispatched) != 1 {
		t.Fatalf("clicking row chevron unexpectedly dispatched action: %+v", dispatched)
	}

	// 5. Clicking a trailing action on a navigable row dispatches the action without navigating,
	//    while clicking the row title navigates without dispatching the action.
	navDeleteClk := sr.clicks["rowact:main:0:1:0:hook_delete"]
	navRowClk := sr.clicks["row:main:0:1:nav-row"]
	navDeletePt := locateClickable(navDeleteClk, "nav row Delete")
	clickAt(navDeletePt)
	if len(dispatched) != 2 || dispatched[1].ID != "hook_delete" {
		t.Fatalf("nav row Delete click dispatched = %+v, want hook_delete", dispatched)
	}
	if len(navigated) != 0 {
		t.Fatalf("clicking nav row Delete unexpectedly navigated: %v", navigated)
	}
	navTitlePt := locateClickable(navRowClk, "nav row title")
	clickAt(navTitlePt)
	if len(navigated) != 1 || navigated[0] != "/hooks/audit-hook" {
		t.Fatalf("clicking nav row title navigated = %v, want [/hooks/audit-hook]", navigated)
	}

	// 6. Collapsible SectionCard with Trailing button ("Check for updates", no TitleAccessory):
	//    clicking Check for updates dispatches skill_pack_check_updates without collapsing the section.
	packCheckClk := sr.clicks["secact:main:1:0:skill_pack_check_updates"]
	packFoldClk := sr.clicks["secfold:main:1:skill-pack-github"]
	packChevClk := sr.clicks["secfoldchev:main:1:skill-pack-github"]
	packCheckPt := locateClickable(packCheckClk, "GitHub skill pack Check for updates")
	clickAt(packCheckPt)
	if len(dispatched) != 3 || dispatched[2].ID != "skill_pack_check_updates" {
		t.Fatalf("Check for updates dispatched = %+v, want skill_pack_check_updates", dispatched)
	}
	if sr.sectionFolded["skill-pack-github"] {
		t.Fatal("clicking Check for updates bubbled to collapsible SectionCard toggle")
	}

	// Clicking the section header title collapses it; clicking the far-right chevron expands it again.
	packTitlePt := locateClickable(packFoldClk, "GitHub skill pack title")
	clickAt(packTitlePt)
	if !sr.sectionFolded["skill-pack-github"] {
		t.Fatal("clicking collapsible SectionCard title did not collapse it")
	}
	packChevPt := locateClickable(packChevClk, "GitHub skill pack chevron")
	clickAt(packChevPt)
	if sr.sectionFolded["skill-pack-github"] {
		t.Fatal("clicking collapsible SectionCard chevron did not expand it")
	}

	// 7. Collapsible SectionCard with BOTH InfoPopover and Trailing button:
	//    neither button collapses the section.
	sec0Pop := sr.popovers["pop:main:0:hook-proposals"]
	sec0CheckClk := sr.clicks["secact:main:0:0:check_updates"]
	sec0CheckPt := locateClickable(sec0CheckClk, "hook-proposals Check for updates")
	clickAt(sec0CheckPt)
	if sr.sectionFolded["hook-proposals"] {
		t.Fatal("clicking Check for updates on SectionCard with InfoPopover collapsed the section")
	}
	sec0PopPt := locateClickable(&sec0Pop.click, "hook-proposals InfoPopover")
	clickAt(sec0PopPt)
	if !sec0Pop.Open || sr.sectionFolded["hook-proposals"] {
		t.Fatalf("clicking section InfoPopover: Open=%v folded=%v, want Open=true folded=false", sec0Pop.Open, sr.sectionFolded["hook-proposals"])
	}
}

func TestVirtualizedDiffAndCodePerfAndSizing(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	// 1. Short 3-line DiffView and MarkdownCode size naturally (never a 360dp box).
	var ops op.Ops
	unbounded := layout.Constraints{Min: image.Pt(640, 0), Max: image.Pt(640, 1_000_000)}
	shortDiff := DiffView{
		Lines: []string{"@@ -1,2 +1,3 @@", " line one", "+line two"},
		List:  &ScrollList{},
	}.Layout(layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: unbounded,
	}, th)
	if shortDiff.Size.Y <= 0 || shortDiff.Size.Y >= 140 {
		t.Fatalf("short 3-line DiffView height = %dpx, want compact natural height (< 140px)", shortDiff.Size.Y)
	}

	ops.Reset()
	shortMV := &MarkdownView{
		Blocks: []coreui.MarkdownBlock{{Kind: coreui.MarkdownCode, Text: "echo one\necho two\necho three"}},
	}
	shortCode := shortMV.Layout(layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: unbounded,
	}, th)
	if shortCode.Size.Y <= 0 || shortCode.Size.Y >= 140 {
		t.Fatalf("short 3-line MarkdownCode height = %dpx, want compact natural height (< 140px)", shortCode.Size.Y)
	}

	// 2. Large 1,000-line DiffView and MarkdownCode stay bounded to <= 360dp inside Max.Y = inf.
	longDiffLines := make([]string, 1000)
	var codeBuilder strings.Builder
	for i := range longDiffLines {
		longDiffLines[i] = "+diff line " + strconv.Itoa(i) + " payload=0123456789abcdef"
		codeBuilder.WriteString("const value_" + strconv.Itoa(i) + " = \"line_" + strconv.Itoa(i) + "\"\n")
	}
	ops.Reset()
	longDiffDims := DiffView{
		Lines: longDiffLines,
		List:  &ScrollList{},
	}.Layout(layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: unbounded,
	}, th)
	if longDiffDims.Size.Y > 360 || longDiffDims.Size.Y < 200 {
		t.Fatalf("1,000-line DiffView height = %dpx, want bounded in [200, 360]", longDiffDims.Size.Y)
	}

	ops.Reset()
	longMV := &MarkdownView{
		Blocks: []coreui.MarkdownBlock{{Kind: coreui.MarkdownCode, Text: codeBuilder.String()}},
	}
	longCodeDims := longMV.Layout(layout.Context{
		Ops:         &ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: unbounded,
	}, th)
	if longCodeDims.Size.Y > 360 || longCodeDims.Size.Y < 200 {
		t.Fatalf("1,000-line MarkdownCode height = %dpx, want bounded in [200, 360]", longCodeDims.Size.Y)
	}

	// 3. Expanded hook proposal drawer containing 5 files x 1,000 diff lines +
	//    5 x 1,000-line code blocks (10,000 total lines) across 10 consecutive frames.
	nestedSections := make([]coreui.Section, 5)
	for f := range nestedSections {
		diffLines := make([]coreui.DiffLine, 1000)
		var cb strings.Builder
		for i := range diffLines {
			kind := coreui.DiffLineAdd
			switch i % 3 {
			case 0:
				kind = coreui.DiffLineContext
			case 1:
				kind = coreui.DiffLineDel
			}
			diffLines[i] = coreui.DiffLine{
				Kind: kind,
				Text: "file" + strconv.Itoa(f) + "_diff_line_" + strconv.Itoa(i) + "_unique_text",
			}
			cb.WriteString("file" + strconv.Itoa(f) + "_code_line_" + strconv.Itoa(i) + "()\n")
		}
		nestedSections[f] = coreui.Section{
			ID:    "file-" + strconv.Itoa(f),
			Title: "scripts/hook_" + strconv.Itoa(f) + ".sh",
			Diff: []coreui.DiffHunk{{
				Header: "@@ -1,500 +1,500 @@",
				Lines:  diffLines,
			}},
			Markdown: []coreui.MarkdownBlock{{
				Kind: coreui.MarkdownCode,
				Text: cb.String(),
			}},
		}
	}

	scr := coreui.Screen{
		Route: "/hooks",
		Kind:  "hooks",
		Title: "Hooks",
		Sections: []coreui.Section{{
			ID:    "proposals",
			Title: "Proposed hooks",
			Rows: []coreui.ListRow{{
				ID:       "huge-hook",
				Title:    "massive-proposed-hook",
				Subtitle: "5 files · 10,000 lines",
				Details: &coreui.RowDetails{
					Summary:  "Large hook proposal with 5 files.",
					Sections: nestedSections,
				},
			}},
		}},
	}

	var sr ScreenRenderer
	sr.ensureMaps()
	sr.rowExpanded["main:0:rowexp:0:huge-hook"] = true

	var router input.Router
	vp := image.Pt(1040, 760)
	for frame := 0; frame < 10; frame++ {
		start := time.Now()
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         start,
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
		}
		dims := sr.Layout(gtx, th, scr, ScreenCallbacks{})
		router.Frame(&ops)
		elapsed := time.Since(start)
		if dims.Size.X == 0 || dims.Size.Y == 0 {
			t.Fatalf("frame %d rendered empty dimensions: %v", frame, dims.Size)
		}
		if elapsed > 100*time.Millisecond {
			t.Fatalf("frame %d took %v (> 100ms limit) on 10,000-line expanded hook drawer", frame, elapsed)
		}
	}
}

func TestScreenRendererRouteStatePersistenceAndScrollReset(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	skillsScreen := func() coreui.Screen {
		rows := make([]coreui.ListRow, 0, 35)
		for i := 0; i < 35; i++ {
			id := "skill-" + strconv.Itoa(i)
			title := "skill-" + strconv.Itoa(i)
			if i == 10 {
				id = "ux-designer"
				title = "ux-designer"
			}
			rows = append(rows, coreui.ListRow{
				ID:       id,
				Title:    title,
				Subtitle: "Skill description for " + title,
				Route:    "/skills/" + id,
				Details: &coreui.RowDetails{
					Summary: "Details for " + title,
				},
			})
		}
		return coreui.Screen{
			Route: "/skills",
			Kind:  "list",
			Title: "Skills",
			Sections: []coreui.Section{
				{
					ID:        "global-skills",
					Title:     "Global skills",
					PageLimit: 35,
					Rows:      rows,
				},
				{
					ID:                   "extra-skills",
					Title:                "Extra skills",
					Collapsible:          true,
					Collapsed:            false,
					RowsCollapsibleTitle: "Archived skills",
					RowsDefaultCollapsed: false,
					PageLimit:            5,
					Rows: []coreui.ListRow{
						{ID: "e1", Title: "extra-1", Subtitle: "Extra skill 1"},
						{ID: "e2", Title: "extra-2", Subtitle: "Extra skill 2"},
					},
				},
			},
		}
	}

	detailScreen := func() coreui.Screen {
		return coreui.Screen{
			Route:         "/skills/ux-designer",
			BackRoute:     "/skills",
			Kind:          "detail",
			Title:         "ux-designer",
			IsDetailTitle: true,
			Sections: []coreui.Section{
				{
					ID:    "skill-body",
					Title: "SKILL.md",
					Markdown: []coreui.MarkdownBlock{
						{Kind: coreui.MarkdownHeading, Level: 2, Text: "UX Designer"},
						{Kind: coreui.MarkdownList, Items: []string{
							"See [references/interaction-craft.md](references/interaction-craft.md) for `focus-visible` rules.",
						}},
					},
				},
			},
		}
	}

	hooksScreen := coreui.Screen{
		Route: "/hooks",
		Kind:  "list",
		Title: "Hooks",
		Sections: []coreui.Section{
			{
				ID:    "hooks-list",
				Title: "Hooks",
				Rows:  []coreui.ListRow{{ID: "h1", Title: "pre-commit", Subtitle: "Active"}},
			},
		},
	}

	var sr ScreenRenderer
	var navigated []string
	cb := ScreenCallbacks{
		OnNavigate: func(route string) {
			navigated = append(navigated, route)
		},
	}

	var router input.Router
	var ops op.Ops
	render := func(scr coreui.Screen) {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(1040, 760)),
		}
		sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
	}

	// 1. Render /skills, scroll down (Offset = 900), expand ux-designer, tweak section state & filter.
	sr.ScreenSeq = 1
	render(skillsScreen())

	const expandKey = "main:0:rowexp:10:ux-designer"
	sr.scroll.Position = layout.Position{First: 0, Offset: 900}
	sr.rowExpanded[expandKey] = true
	sr.sectionFolded["extra-skills"] = true
	sr.rowsFolded["extra-skills"] = true
	sr.pageShown["extra-skills"] = 10
	sr.search.Editor.SetText("skill")

	// 2. Same-route live refresh on /skills preserves scroll, expanded rows, section state, and filter.
	sr.ScreenSeq = 2
	render(skillsScreen())
	if sr.scroll.Position.Offset != 900 {
		t.Fatalf("same-route refresh lost scroll offset: got %d, want 900", sr.scroll.Position.Offset)
	}
	if !sr.rowExpanded[expandKey] {
		t.Fatalf("same-route refresh lost rowExpanded[%q]", expandKey)
	}
	if sr.search.Editor.Text() != "skill" {
		t.Fatalf("same-route refresh lost search text: got %q, want %q", sr.search.Editor.Text(), "skill")
	}

	// 3. Navigate forward to /skills/ux-designer -> starts cleanly at top ({0, 0}) with clean state.
	sr.ScreenSeq = 3
	render(detailScreen())
	if sr.scroll.Position.First != 0 || sr.scroll.Position.Offset != 0 {
		t.Fatalf("forward detail nav scroll = %+v, want {First:0 Offset:0}", sr.scroll.Position)
	}
	if sr.rowExpanded[expandKey] {
		t.Fatalf("forward detail nav leaked rowExpanded[%q]", expandKey)
	}
	if sr.search.Editor.Text() != "" {
		t.Fatalf("forward detail nav leaked search text %q", sr.search.Editor.Text())
	}

	// 4. Scroll down on /skills/ux-designer, then press Alt+Left to navigate Back to /skills.
	sr.scroll.Position = layout.Position{First: 0, Offset: 420}
	router.Queue(key.Event{Name: key.NameLeftArrow, Modifiers: key.ModAlt, State: key.Press})
	render(detailScreen())
	if len(navigated) != 1 || navigated[0] != "/skills" {
		t.Fatalf("Alt+Left navigated = %v, want [/skills]", navigated)
	}

	// Render /skills after Back -> restores scroll=900, expanded ux-designer, folds, pagination, and filter!
	sr.ScreenSeq = 4
	render(skillsScreen())
	if sr.scroll.Position.First != 0 || sr.scroll.Position.Offset != 900 {
		t.Fatalf("Back to /skills scroll = %+v, want {First:0 Offset:900}", sr.scroll.Position)
	}
	if !sr.rowExpanded[expandKey] {
		t.Fatalf("Back to /skills lost rowExpanded[%q]", expandKey)
	}
	if !sr.sectionFolded["extra-skills"] || !sr.rowsFolded["extra-skills"] {
		t.Fatalf("Back to /skills lost fold state: sectionFolded=%v rowsFolded=%v", sr.sectionFolded["extra-skills"], sr.rowsFolded["extra-skills"])
	}
	if sr.pageShown["extra-skills"] != 10 {
		t.Fatalf("Back to /skills pageShown = %d, want 10", sr.pageShown["extra-skills"])
	}
	if sr.search.Editor.Text() != "skill" {
		t.Fatalf("Back to /skills search text = %q, want %q", sr.search.Editor.Text(), "skill")
	}

	// 5. Navigate forward a SECOND time to /skills/ux-designer -> must start cleanly at top ({0, 0}),
	//    NOT stuck at the old 420 offset!
	sr.ScreenSeq = 5
	render(detailScreen())
	if sr.scroll.Position.First != 0 || sr.scroll.Position.Offset != 0 {
		t.Fatalf("second forward nav to /skills/ux-designer scroll = %+v, want {First:0 Offset:0}", sr.scroll.Position)
	}

	// 6. Test Cmd+[ keyboard Back shortcut too.
	router.Queue(key.Event{Name: "[", Modifiers: key.ModCommand, State: key.Press})
	render(detailScreen())
	if len(navigated) != 2 || navigated[1] != "/skills" {
		t.Fatalf("Cmd+[ navigated = %v, want [/skills /skills]", navigated)
	}

	// 7. Switching sidebar tabs (/skills -> /hooks -> /skills) restores /skills saved state.
	sr.ScreenSeq = 6
	render(skillsScreen())
	sr.ScreenSeq = 7
	render(hooksScreen)
	if sr.scroll.Position.Offset != 0 {
		t.Fatalf("first visit to /hooks scroll = %+v, want Offset 0", sr.scroll.Position)
	}
	sr.ScreenSeq = 8
	render(skillsScreen())
	if sr.scroll.Position.Offset != 900 || !sr.rowExpanded[expandKey] || sr.search.Editor.Text() != "skill" {
		t.Fatalf("sidebar tab return to /skills lost state: scroll=%+v expanded=%v search=%q",
			sr.scroll.Position, sr.rowExpanded[expandKey], sr.search.Editor.Text())
	}

	// 8. LRU cache stays bounded to maxSavedRouteStates (32).
	for i := 0; i < maxSavedRouteStates+10; i++ {
		sr.ScreenSeq++
		sr.ResetForScreen(coreui.Screen{
			Route: "/skills/item-" + strconv.Itoa(i),
			Kind:  "detail",
			Title: "Item " + strconv.Itoa(i),
		})
	}
	if len(sr.routeStates) > maxSavedRouteStates {
		t.Fatalf("routeStates len = %d, want <= %d", len(sr.routeStates), maxSavedRouteStates)
	}
}

func TestFormatInlineMarkdownText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "relative_link_and_inline_code",
			in:   "See [references/interaction-craft.md](references/interaction-craft.md) for `focus-visible` rules.",
			want: "See references/interaction-craft.md for focus-visible rules.",
		},
		{
			name: "bold_code_and_external_link",
			in:   "**`hooks/lint/hook.toml`** — read [Docs](https://docs.mxtp.dev/hooks) and run `mxtp status`",
			want: "hooks/lint/hook.toml — read Docs and run mxtp status",
		},
		{
			name: "code_wrapped_link_label",
			in:   "[`references/motion.md`](references/motion.md) (*spring* timings)",
			want: "references/motion.md (spring timings)",
		},
		{
			name: "preserve_unmatched_brackets_and_backticks",
			in:   "Array [0] and unmatched `backtick stay intact",
			want: "Array [0] and unmatched `backtick stay intact",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatInlineMarkdownText(tc.in); got != tc.want {
				t.Fatalf("formatInlineMarkdownText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestToggleChipsPointerClickAndWrap(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	chips := []coreui.ToggleChip{
		{
			ID:     "agent-all",
			Icon:   "all-agents",
			Label:  "All Agents",
			Active: false,
			Accent: true,
			Action: &coreui.Action{
				ID:      "skill_agents",
				Label:   "All Agents",
				Kind:    coreui.ActionMutate,
				Target:  "private/code-review",
				Payload: map[string]string{"home": "private", "name": "code-review", "agent": "all", "on": "1"},
			},
		},
		{
			ID:     "agent-claude",
			Icon:   "claude",
			Label:  "Claude Code",
			Active: true,
			Action: &coreui.Action{
				ID:      "skill_agents",
				Label:   "Claude Code",
				Kind:    coreui.ActionMutate,
				Target:  "private/code-review",
				Payload: map[string]string{"home": "private", "name": "code-review", "agent": "claude-code", "on": "0"},
			},
		},
		{
			ID:     "agent-codex",
			Icon:   "codex",
			Label:  "Codex",
			Active: false,
			Action: &coreui.Action{
				ID:      "skill_agents",
				Label:   "Codex",
				Kind:    coreui.ActionMutate,
				Target:  "private/code-review",
				Payload: map[string]string{"home": "private", "name": "code-review", "agent": "codex", "on": "1"},
			},
		},
		{ID: "agent-opencode", Icon: "opencode", Label: "OpenCode", Active: true},
		{ID: "agent-pi", Icon: "pi", Label: "Pi", Active: true},
		{ID: "agent-antigravity", Icon: "antigravity", Label: "Antigravity", Active: true},
		{ID: "agent-amp", Icon: "amp", Label: "Amp", Active: true},
		{ID: "agent-muse", Icon: "muse", Label: "Muse", Active: true},
		{ID: "agent-grok", Icon: "grok", Label: "Grok Build", Active: true},
		{ID: "agent-cursor", Icon: "cursor", Label: "Cursor", Active: true},
		{ID: "agent-copilot", Icon: "copilot", Label: "Copilot CLI", Active: true},
		{ID: "agent-kiro", Icon: "kiro", Label: "Kiro", Active: true},
	}

	sec := coreui.Section{
		ID:          "who-private-code-review",
		Title:       "Who gets it",
		ToggleChips: chips,
	}

	// Verify responsive wrapping and compact height at 1280x760 and 720x760.
	for _, tc := range []struct {
		name string
		w    int
		maxH int
	}{
		{name: "laptop_1280", w: 960, maxH: 180},
		{name: "narrow_720", w: 460, maxH: 260},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sr ScreenRenderer
			var ops op.Ops
			gtx := layout.Context{
				Ops:         &ops,
				Constraints: layout.Constraints{Max: image.Pt(tc.w, 760)},
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			}
			dims := sr.layoutSection(gtx, th, "sec:who", coreui.Screen{}, sec, "", nil, ScreenCallbacks{})
			if dims.Size.X > tc.w {
				t.Fatalf("width overflow: got %d > max %d", dims.Size.X, tc.w)
			}
			if dims.Size.Y <= 0 || dims.Size.Y > tc.maxH {
				t.Fatalf("unexpected section height %d (want 1..%d)", dims.Size.Y, tc.maxH)
			}
		})
	}

	// Verify real pointer clicks dispatch "All Agents" and "Codex" without swallowing.
	var sr ScreenRenderer
	var dispatched []coreui.Action
	cb := ScreenCallbacks{
		OnAction: func(a coreui.Action, _ string, _ []byte) {
			dispatched = append(dispatched, a)
		},
	}
	var router input.Router
	var ops op.Ops
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Constraints{Max: image.Pt(960, 760)},
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		sr.layoutSection(gtx, th, "sec:who", coreui.Screen{}, sec, "", nil, cb)
		router.Frame(&ops)
	}
	clickAt := func(x, y float32) {
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(x, y)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(x, y)},
		)
		render()
	}

	// Prime layout so hit targets are registered.
	render()

	// Click first chip ("All Agents") near top-left of card body (below card header ~44dp + 14dp padding).
	clickAt(55, 62)
	if len(dispatched) != 1 || dispatched[0].ID != "skill_agents" || dispatched[0].Payload["agent"] != "all" {
		t.Fatalf("clicking All Agents chip dispatched %+v, want skill_agents agent=all", dispatched)
	}

	// Scan across the first row to click the third chip ("Codex").
	dispatched = nil
	for x := float32(180); x < 420; x += 20 {
		clickAt(x, 62)
		if len(dispatched) > 0 && dispatched[0].Payload["agent"] == "codex" {
			break
		}
		dispatched = nil
	}
	if len(dispatched) != 1 || dispatched[0].ID != "skill_agents" || dispatched[0].Payload["agent"] != "codex" {
		t.Fatalf("clicking Codex chip dispatched %+v, want skill_agents agent=codex", dispatched)
	}
}

func TestSkillsMultiSelectAndRemoveGroup(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, false)
	fullScr := coreui.Screen{
		Route:      "/skills",
		Kind:       "list",
		Title:      "Skills",
		Stripe:     "skills",
		CountLabel: "3 skills",
		BulkSelect: &coreui.BulkSelectConfig{
			ToggleLabel:  "Select",
			DoneLabel:    "Done",
			RemoveLabel:  "Remove selected",
			RemoveAction: "skills_bulk_delete",
			ItemSingular: "skill",
			ItemPlural:   "skills",
		},
		ToolbarActions: []coreui.Action{
			{ID: "new-skill", Label: "New skill", Kind: coreui.ActionNavigate, Route: "/skills/new", Tone: coreui.ActionTonePrimary},
		},
		Sections: []coreui.Section{
			{
				ID:          "skills-global",
				Title:       "Your skills",
				Count:       1,
				Stripe:      "skills",
				Collapsible: true,
				Rows: []coreui.ListRow{
					{
						ID:         "private/my-skill",
						Title:      "my-skill",
						Subtitle:   "Personal skill",
						Stripe:     "skills",
						Selectable: true,
						Details:    &coreui.RowDetails{Facts: []coreui.Fact{{Key: "File", Value: "skills/my-skill/SKILL.md", Mono: true}}},
					},
				},
			},
			{
				ID:          "skills-source-0",
				GroupLabel:  "Imported from GitHub",
				Icon:        "github",
				Title:       "From acme/pack",
				Badges:      []coreui.Badge{{Label: "Auto-updates", Tone: coreui.ToneLive}},
				Count:       2,
				Stripe:      "skills",
				Collapsible: true,
				OverflowActions: []coreui.Action{
					{
						ID:                 "skill_updates_check",
						Label:              "Check for updates",
						Kind:               coreui.ActionMutate,
						RequiresEditUnlock: true,
					},
					{
						ID:                 "skills_bulk_delete",
						Label:              "Remove group…",
						Kind:               coreui.ActionMutate,
						Target:             "acme/pack",
						Payload:            map[string]string{"skills": "private/pack-a,private/pack-b", "source": "acme/pack"},
						Tone:               coreui.ActionToneDanger,
						RequiresEditUnlock: true,
						ConfirmText:        "Remove all 2 skills from acme/pack?",
					},
				},
				Rows: []coreui.ListRow{
					{
						ID:         "private/pack-a",
						Title:      "pack-a",
						Subtitle:   "First pack skill",
						Stripe:     "skills",
						Selectable: true,
						Details:    &coreui.RowDetails{Facts: []coreui.Fact{{Key: "Source", Value: "acme/pack", Mono: true}}},
					},
					{
						ID:         "private/pack-b",
						Title:      "pack-b",
						Subtitle:   "Second pack skill",
						Stripe:     "skills",
						Selectable: true,
						Details:    &coreui.RowDetails{Facts: []coreui.Fact{{Key: "Source", Value: "acme/pack", Mono: true}}},
					},
				},
			},
		},
	}

	var sr ScreenRenderer
	var dispatched []coreui.Action
	cb := ScreenCallbacks{
		OnAction: func(a coreui.Action, _ string, _ []byte) {
			dispatched = append(dispatched, a)
		},
	}
	var router input.Router
	var ops op.Ops
	render := func(scr coreui.Screen) {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Constraints{Max: image.Pt(1040, 760)},
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
	}

	// Prime initial frame and verify Select toggle enters multi-select mode.
	render(fullScr)
	if sr.selectMode {
		t.Fatal("expected selectMode=false initially")
	}
	sr.click("tb:bulk-select-toggle").Click()
	render(fullScr)
	if !sr.selectMode {
		t.Fatal("expected selectMode=true after clicking Select")
	}

	// Click leading checkbox for private/my-skill: must select row WITHOUT expanding its drawer!
	sr.click("selbox:skills-global:private/my-skill").Click()
	render(fullScr)
	if !sr.selectedRows["private/my-skill"] {
		t.Fatal("expected private/my-skill to be selected")
	}
	for k, exp := range sr.rowExpanded {
		if exp {
			t.Fatalf("checkbox click must NOT expand row (expanded=%q)", k)
		}
	}

	// Filtered screen: Select all must select ONLY visible selectable rows.
	filteredScr := fullScr
	filteredScr.SearchQuery = "pack-a"
	filteredScr.Sections = []coreui.Section{
		{
			ID:     "skills-source-0",
			Icon:   "github",
			Title:  "From acme/pack",
			Count:  1,
			Stripe: "skills",
			Rows:   []coreui.ListRow{fullScr.Sections[1].Rows[0]},
		},
	}
	clear(sr.selectedRows)
	render(filteredScr)
	sr.click("bulk:select-all").Click()
	render(filteredScr)
	if !sr.selectedRows["private/pack-a"] || sr.selectedRows["private/pack-b"] || sr.selectedRows["private/my-skill"] {
		t.Fatalf("Select all must respect search filter, got selectedRows=%+v", sr.selectedRows)
	}

	// Clicking Remove selected dispatches skills_bulk_delete with confirmation text.
	sr.click("bulk:remove").Click()
	render(filteredScr)
	if len(dispatched) != 1 || dispatched[0].ID != "skills_bulk_delete" || dispatched[0].Payload["skills"] != "private/pack-a" || dispatched[0].ConfirmText != "Remove 1 skill?" {
		t.Fatalf("unexpected Remove selected dispatch: %+v", dispatched)
	}

	// Clicking Done exits selectMode and clears selection.
	sr.click("bulk:done").Click()
	render(fullScr)
	if sr.selectMode || len(sr.selectedRows) != 0 {
		t.Fatalf("Done must exit selectMode and clear selectedRows, got selectMode=%v selected=%+v", sr.selectMode, sr.selectedRows)
	}

	// Clicking More opens the overflow menu WITHOUT collapsing the section, and Escape closes it.
	dispatched = nil
	render(fullScr)
	sr.click("secoverflow:main:1:skills-source-0").Click()
	render(fullScr)
	if sr.overflowMenuOpen != "secoverflow:main:1:skills-source-0" {
		t.Fatalf("expected overflow menu to open, got %q", sr.overflowMenuOpen)
	}
	if sr.sectionFolded["skills-source-0"] {
		t.Fatal("opening More menu must NOT collapse section")
	}
	router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	render(fullScr)
	if sr.overflowMenuOpen != "" {
		t.Fatalf("Escape must close overflow menu, got %q", sr.overflowMenuOpen)
	}

	// Re-open More menu and click outside (dismiss scrim): closes without dispatching.
	sr.click("secoverflow:main:1:skills-source-0").Click()
	render(fullScr)
	sr.overflowDismissClick.Click()
	render(fullScr)
	if sr.overflowMenuOpen != "" || len(dispatched) != 0 {
		t.Fatalf("outside click must close overflow menu without dispatch, open=%q dispatched=%+v", sr.overflowMenuOpen, dispatched)
	}

	// Re-open More menu and click Remove group…: dispatches skills_bulk_delete with ConfirmText and closes menu.
	sr.click("secoverflow:main:1:skills-source-0").Click()
	render(fullScr)
	sr.click("secoverflowact:main:1:1:skills_bulk_delete").Click()
	render(fullScr)
	if sr.overflowMenuOpen != "" {
		t.Fatalf("selecting menu item must close overflow menu, got %q", sr.overflowMenuOpen)
	}
	if len(dispatched) != 1 || dispatched[0].ID != "skills_bulk_delete" || dispatched[0].ConfirmText != "Remove all 2 skills from acme/pack?" {
		t.Fatalf("unexpected Remove group dispatch: %+v", dispatched)
	}
}

func TestSearchAutoExpandsCollapsedSectionWithoutOverwritingFoldState(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	const packSecID = "skills-source-firecrawl"
	const otherSecID = "skills-source-other"

	packRows := make([]coreui.ListRow, 0, 13)
	for i := 0; i < 13; i++ {
		name := "fire-tool-" + strconv.Itoa(i)
		sub := "Firecrawl helper skill " + strconv.Itoa(i)
		if i == 2 {
			name = "firecrawl-crawl"
			sub = "Crawl entire websites cleanly"
		} else if i == 9 {
			name = "firecrawl-map"
			sub = "Map URLs before crawl"
		}
		packRows = append(packRows, coreui.ListRow{
			ID:         "private/" + name,
			Title:      name,
			Subtitle:   sub,
			Stripe:     "skills",
			Selectable: true,
			Route:      "/skills/private/" + name,
		})
	}

	otherRows := []coreui.ListRow{
		{ID: "private/alpha", Title: "alpha", Subtitle: "Unrelated local skill", Stripe: "skills", Selectable: true, Route: "/skills/private/alpha"},
		{ID: "private/beta", Title: "beta", Subtitle: "Another unrelated skill", Stripe: "skills", Selectable: true, Route: "/skills/private/beta"},
	}

	scr := coreui.Screen{
		Route:      "/skills",
		Kind:       "list",
		Title:      "Skills",
		Stripe:     "skills",
		CountLabel: "15 skills",
		BulkSelect: &coreui.BulkSelectConfig{
			ToggleLabel:  "Select",
			DoneLabel:    "Done",
			RemoveLabel:  "Remove selected",
			RemoveAction: "skills_bulk_delete",
			ItemSingular: "skill",
			ItemPlural:   "skills",
		},
		Sections: []coreui.Section{
			{
				ID:          packSecID,
				GroupLabel:  "Imported from GitHub",
				Icon:        "github",
				Title:       "From firecrawl/cli",
				Count:       len(packRows),
				Stripe:      "skills",
				Collapsible: true,
				Collapsed:   true,
				Rows:        packRows,
			},
			{
				ID:          otherSecID,
				Title:       "Your skills",
				Count:       len(otherRows),
				Stripe:      "skills",
				Collapsible: true,
				Collapsed:   true,
				Rows:        otherRows,
			},
		},
	}

	var sr ScreenRenderer
	var navigated []string
	cb := ScreenCallbacks{
		OnNavigate: func(route string) {
			navigated = append(navigated, route)
		},
	}
	var router input.Router
	var ops op.Ops

	renderScreen := func(s coreui.Screen) {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Exact(image.Pt(1040, 760)),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		sr.Layout(gtx, th, s, cb)
		router.Frame(&ops)
	}
	measurePackSection := func(s coreui.Screen, query string) int {
		var mOps op.Ops
		gtx := layout.Context{
			Ops:         &mOps,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Constraints{Max: image.Pt(960, 4000)},
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		dims := sr.layoutSection(gtx, th, "main:0", s, s.Sections[0], query, nil, cb)
		return dims.Size.Y
	}

	// 1. At rest: collapsible 13-row pack starts collapsed.
	sr.ScreenSeq = 1
	renderScreen(scr)
	if !sr.sectionFolded[packSecID] {
		t.Fatalf("expected %s to start collapsed (sectionFolded=true)", packSecID)
	}
	collapsedH := measurePackSection(scr, "")
	if collapsedH > 72 {
		t.Fatalf("collapsed pack height = %d, want header-only (<= 72)", collapsedH)
	}

	// 2. Typing a matching query ("crawl") auto-expands the pack and renders matching rows,
	//    while hiding the non-matching section and keeping sr.sectionFolded[packSecID] == true.
	sr.search.Editor.SetText("crawl")
	renderScreen(scr)
	if !sr.sectionFolded[packSecID] {
		t.Fatalf("search must NOT overwrite persisted sectionFolded[%q]; got false, want true", packSecID)
	}
	filteredH := measurePackSection(scr, "crawl")
	if filteredH <= collapsedH+60 {
		t.Fatalf("filtered pack height = %d, want expanded (> %d)", filteredH, collapsedH+60)
	}
	if !sr.shouldHideSectionForFilter(scr, scr.Sections[1], "crawl") {
		t.Fatalf("expected non-matching section %s to be hidden when filtering by 'crawl'", otherSecID)
	}
	// Verify matching row inside auto-expanded pack is actually interactive (clickable).
	sr.click("row:main:0:2:private/firecrawl-crawl").Click()
	renderScreen(scr)
	if len(navigated) != 1 || navigated[0] != "/skills/private/firecrawl-crawl" {
		t.Fatalf("clicking matching row inside auto-expanded section navigated=%v, want [/skills/private/firecrawl-crawl]", navigated)
	}

	// Verify collectSelectableRowIDs / Select all in multi-select mode only selects visible matching rows.
	sr.click("tb:bulk-select-toggle").Click()
	renderScreen(scr)
	sr.click("bulk:select-all").Click()
	renderScreen(scr)
	if len(sr.selectedRows) != 13 {
		// Note: "crawl" matches "From firecrawl/cli" in sec.Title so all 13 firecrawl rows match;
		// narrow the query to "firecrawl-crawl" to verify exact row-level filtering!
		t.Fatalf("expected 13 firecrawl rows selected for 'crawl', got %d (%+v)", len(sr.selectedRows), sr.selectedRows)
	}
	if sr.selectedRows["private/alpha"] || sr.selectedRows["private/beta"] {
		t.Fatalf("Select all must not include non-matching section rows: %+v", sr.selectedRows)
	}
	clear(sr.selectedRows)
	sr.search.Editor.SetText("firecrawl-crawl")
	renderScreen(scr)
	sr.click("bulk:select-all").Click()
	renderScreen(scr)
	if len(sr.selectedRows) != 1 || !sr.selectedRows["private/firecrawl-crawl"] {
		t.Fatalf("Select all for 'firecrawl-crawl' = %+v, want only private/firecrawl-crawl", sr.selectedRows)
	}
	sr.click("bulk:done").Click()
	renderScreen(scr)

	narrowFilteredH := measurePackSection(scr, "firecrawl-crawl")
	if narrowFilteredH <= collapsedH+30 {
		t.Fatalf("single-match filtered pack height = %d, want expanded (> %d)", narrowFilteredH, collapsedH+30)
	}

	// 3. Clearing the search query restores the section to its collapsed state.
	sr.search.Editor.SetText("")
	renderScreen(scr)
	if !sr.sectionFolded[packSecID] {
		t.Fatalf("after clearing search, sectionFolded[%q] = false, want true", packSecID)
	}
	restoredCollapsedH := measurePackSection(scr, "")
	if restoredCollapsedH != collapsedH {
		t.Fatalf("after clearing search, pack height = %d, want collapsed height %d", restoredCollapsedH, collapsedH)
	}

	// 4. Manually expanding the section before searching and then clearing search keeps it expanded.
	sr.click("secfold:main:0:" + packSecID).Click()
	renderScreen(scr)
	if sr.sectionFolded[packSecID] {
		t.Fatalf("after manual expand, sectionFolded[%q] = true, want false", packSecID)
	}
	expandedAllH := measurePackSection(scr, "")
	if expandedAllH <= narrowFilteredH {
		t.Fatalf("expanded 13-row height = %d, want > single-match filtered height %d", expandedAllH, narrowFilteredH)
	}

	sr.search.Editor.SetText("firecrawl-crawl")
	renderScreen(scr)
	if sr.sectionFolded[packSecID] {
		t.Fatalf("searching while manually expanded must keep sectionFolded[%q]=false", packSecID)
	}

	sr.search.Editor.SetText("")
	renderScreen(scr)
	if sr.sectionFolded[packSecID] {
		t.Fatalf("after clearing search from manually expanded state, sectionFolded[%q] = true, want false", packSecID)
	}
	afterClearExpandedH := measurePackSection(scr, "")
	if afterClearExpandedH != expandedAllH {
		t.Fatalf("after clearing search from manually expanded state, height = %d, want %d", afterClearExpandedH, expandedAllH)
	}
}

func TestHubClientFetchScreenForwardsAllQueryParamsAndGuardsPath(t *testing.T) {
	var gotQuery url.Values
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ui/screen" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(coreui.Screen{
			Route: gotQuery.Get("path"),
			Title: "OK",
		})
	}))
	defer ts.Close()

	hc, err := NewHubClient(ts.URL, "a1b2c3d4", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}

	cases := []struct {
		name     string
		route    string
		wantPath string
		wantQ    map[string]string
	}{
		{
			name:     "memory project scope and kind",
			route:    "/memory?scope=sample-proj&kind=feedback&q=auth",
			wantPath: "/memory",
			wantQ:    map[string]string{"scope": "sample-proj", "kind": "feedback", "q": "auth"},
		},
		{
			name:     "memory agent scope",
			route:    "/memory?scope=agent%3Ahelper",
			wantPath: "/memory",
			wantQ:    map[string]string{"scope": "agent:helper"},
		},
		{
			name:     "memory host shared",
			route:    "/memory?host=shared",
			wantPath: "/memory",
			wantQ:    map[string]string{"host": "shared"},
		},
		{
			name:     "skills machine and attention",
			route:    "/skills?machine=node1&attention=1&scope=sample-proj",
			wantPath: "/skills",
			wantQ:    map[string]string{"machine": "node1", "attention": "1", "scope": "sample-proj"},
		},
		{
			name:     "board project and machine",
			route:    "/board?project=p&machine=node1&tab=done&thread=th-1",
			wantPath: "/board",
			wantQ:    map[string]string{"project": "p", "machine": "node1", "tab": "done", "thread": "th-1"},
		},
		{
			name:     "cookies show revoked",
			route:    "/cookies?show=revoked",
			wantPath: "/cookies",
			wantQ:    map[string]string{"show": "revoked"},
		},
		{
			name:     "artifacts vis and version",
			route:    "/artifacts?vis=public&v=2",
			wantPath: "/artifacts",
			wantQ:    map[string]string{"vis": "public", "v": "2"},
		},
		{
			name:     "mcp activity verdict and server",
			route:    "/mcp/activity?verdict=denied&server=fs",
			wantPath: "/mcp/activity",
			wantQ:    map[string]string{"verdict": "denied", "server": "fs"},
		},
		{
			name:     "agent workspace file",
			route:    "/agents/helper?file=SOUL.md",
			wantPath: "/agents/helper",
			wantQ:    map[string]string{"file": "SOUL.md"},
		},
		{
			name:     "guards against path overwrite",
			route:    "/memory?path=/evil&PATH=/also-evil&scope=sample-proj",
			wantPath: "/memory",
			wantQ:    map[string]string{"scope": "sample-proj"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotQuery = nil
			scr, err := hc.FetchScreen(context.Background(), tc.route)
			if err != nil {
				t.Fatalf("FetchScreen(%q): %v", tc.route, err)
			}
			if scr.Route != tc.wantPath {
				t.Fatalf("scr.Route = %q, want %q", scr.Route, tc.wantPath)
			}
			if got := gotQuery.Get("path"); got != tc.wantPath {
				t.Fatalf("query path = %q, want %q (all=%v)", got, tc.wantPath, gotQuery)
			}
			if len(gotQuery["path"]) != 1 || len(gotQuery["PATH"]) != 0 {
				t.Fatalf("path parameter leaked/overwritten: %v", gotQuery)
			}
			for k, want := range tc.wantQ {
				if got := gotQuery.Get(k); got != want {
					t.Fatalf("query %q = %q, want %q (all=%v)", k, got, want, gotQuery)
				}
			}
		})
	}
}

func TestMemoryScopePickerClickAndSearchPreservesScope(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	scr := coreui.Screen{
		Route: "/memory",
		Title: "Memory",
		Kind:  "list",
		ScopePicker: &coreui.SelectPicker{
			Name:     "scope",
			Label:    "Showing",
			Selected: "global",
			Route:    "/memory",
			Options: []coreui.FieldOption{
				{Value: "global", Label: "Global"},
				{Value: "sample-proj", Label: "sample-proj"},
				{Value: "agent:helper", Label: "Agent: Helper"},
			},
		},
	}

	var sr ScreenRenderer
	var navigated []string
	cb := ScreenCallbacks{
		OnNavigate: func(route string) {
			navigated = append(navigated, route)
		},
	}
	var router input.Router
	var ops op.Ops

	render := func(s coreui.Screen) {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Exact(image.Pt(1040, 760)),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		sr.Layout(gtx, th, s, cb)
		router.Frame(&ops)
	}

	// 1. Open ScopePicker and click project option "sample-proj".
	sr.ScreenSeq = 1
	render(scr)
	sr.click("picker:scope").Click()
	render(scr)
	if !sr.pickerOpen["scope"] {
		t.Fatalf("expected pickerOpen[scope] to be true after clicking picker button")
	}
	sr.click("pickeropt:scope:1:sample-proj").Click()
	render(scr)
	if sr.pickerOpen["scope"] {
		t.Fatalf("expected pickerOpen[scope] == false after choosing sample-proj")
	}
	if len(navigated) != 1 || navigated[0] != "/memory?scope=sample-proj" {
		t.Fatalf("navigated = %v, want [/memory?scope=sample-proj]", navigated)
	}

	// 2. Open ScopePicker again and click agent option "agent:helper".
	sr.click("picker:scope").Click()
	render(scr)
	sr.click("pickeropt:scope:2:agent:helper").Click()
	render(scr)
	if sr.pickerOpen["scope"] {
		t.Fatalf("expected pickerOpen[scope] == false after choosing agent:helper")
	}
	if len(navigated) != 2 || navigated[1] != "/memory?scope=agent%3Ahelper" {
		t.Fatalf("navigated = %v, want [..., /memory?scope=agent%%3Ahelper]", navigated)
	}

	// 3. Switching back to Global deletes the scope param cleanly.
	scrProj := scr
	scrProj.ScopePicker = &coreui.SelectPicker{
		Name:     "scope",
		Label:    "Showing",
		Selected: "sample-proj",
		Route:    "/memory?kind=feedback",
		Options:  scr.ScopePicker.Options,
	}
	sr.ScreenSeq = 2
	render(scrProj)
	sr.click("picker:scope").Click()
	render(scrProj)
	sr.click("pickeropt:scope:0:global").Click()
	render(scrProj)
	if len(navigated) != 3 || navigated[2] != "/memory?kind=feedback" {
		t.Fatalf("switching back to global navigated = %v, want /memory?kind=feedback", navigated)
	}

	// 4. OnSearch preserves active scope query param and clears only q when empty.
	if got := setRouteQueryParam("/memory?scope=sample-proj", "q", "auth"); got != "/memory?q=auth&scope=sample-proj" {
		t.Fatalf("OnSearch with active scope = %q, want /memory?q=auth&scope=sample-proj", got)
	}
	if got := setRouteQueryParam("/memory?q=auth&scope=sample-proj", "q", ""); got != "/memory?scope=sample-proj" {
		t.Fatalf("OnSearch clear with active scope = %q, want /memory?scope=sample-proj", got)
	}
	// Switching scope away from global also clears host.
	if got := setRouteQueryParam("/memory?host=shared&kind=user", "scope", "sample-proj"); got != "/memory?kind=user&scope=sample-proj" {
		t.Fatalf("switching scope away from global = %q, want /memory?kind=user&scope=sample-proj", got)
	}
}

func TestTextInputSingleLinePlaceholderNeverWraps(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)

	shortTI := &TextInput{Placeholder: "Website"}
	shortTI.Editor.SingleLine = true

	longTI := &TextInput{Placeholder: "Allow or block a website (e.g. github.com or https://linear.app)"}
	longTI.Editor.SingleLine = true

	var ops op.Ops
	measure := func(ti *TextInput, maxW int) layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Constraints: layout.Constraints{Max: image.Pt(maxW, 400)},
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		return ti.Layout(gtx, th)
	}

	shortWide := measure(shortTI, 600)
	longNarrow := measure(longTI, 220)
	longWide := measure(longTI, 600)

	if longNarrow.Size.Y != shortWide.Size.Y {
		t.Fatalf("narrow single-line TextInput height = %d, want %d (single-line, no wrap)", longNarrow.Size.Y, shortWide.Size.Y)
	}
	if longWide.Size.Y != shortWide.Size.Y {
		t.Fatalf("wide single-line TextInput height = %d, want %d", longWide.Size.Y, shortWide.Size.Y)
	}

	// Verify MaxLines: 1 placeholder measurement itself never exceeds single-line height.
	ops.Reset()
	gtxNarrow := layout.Context{
		Ops:         &ops,
		Now:         time.Now(),
		Constraints: layout.Constraints{Max: image.Pt(200, 400)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	oneLineShort := th.TextAligned(gtxNarrow, FontUI(), unit.Sp(13), th.Palette.Muted, 0, 1, "Website")
	ops.Reset()
	oneLineLong := th.TextAligned(gtxNarrow, FontUI(), unit.Sp(13), th.Palette.Muted, 0, 1, longTI.Placeholder)
	if oneLineLong.Size.Y != oneLineShort.Size.Y {
		t.Fatalf("single-line placeholder height = %d, want %d", oneLineLong.Size.Y, oneLineShort.Size.Y)
	}
}

func testCookiesDomainsScreen() coreui.Screen {
	return coreui.Screen{
		Route: "/cookies",
		Title: "Cookies",
		Kind:  "list",
		Sections: []coreui.Section{
			{
				ID:        "cookies-domains",
				Title:     "Domains",
				Count:     1,
				Stripe:    "cookies",
				FormFirst: true,
				Form: &coreui.Form{
					ID:                 "cookies-add-site",
					Title:              "Allow or block a website",
					SubmitLabel:        "Allow website",
					RequiresEditUnlock: true,
					Action: coreui.Action{
						ID:                 "cookies_site_add",
						Label:              "Allow website",
						Kind:               coreui.ActionMutate,
						Tone:               coreui.ActionTonePrimary,
						RequiresEditUnlock: true,
					},
					Fields: []coreui.Field{
						{Name: "domain", Label: "Website", Kind: coreui.FieldText, Placeholder: "Allow or block a website (e.g. github.com or https://linear.app)", Required: true},
					},
					SecondaryActions: []coreui.Action{{
						ID:                 "cookies_site_revoke",
						Label:              "Block",
						Kind:               coreui.ActionMutate,
						Tone:               coreui.ActionToneDefault,
						RequiresEditUnlock: true,
					}},
				},
				Rows: []coreui.ListRow{
					{ID: "dom-github", Title: "github.com", Subtitle: "from laptop · synced 2m ago", Badges: []coreui.Badge{{Label: "Allowed", Tone: coreui.ToneLive}}},
				},
			},
		},
	}
}

func TestCookiesInlineAllowWebsiteFormLayoutWideAndNarrow(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	scr := testCookiesDomainsScreen()
	form := scr.Sections[0].Form

	if !isInlineSingleTextForm(true, form) {
		t.Fatalf("expected cookies-add-site with FormFirst=true to use inline single-text form layout")
	}
	if isInlineSingleTextForm(false, form) {
		t.Fatalf("expected FormFirst=false not to use inline single-text form layout")
	}

	var sr ScreenRenderer
	var ops op.Ops

	measureForm := func(width int) layout.Dimensions {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Constraints: layout.Constraints{Max: image.Pt(width, 400)},
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		return sr.layoutForm(gtx, th, form, true, ScreenCallbacks{})
	}

	wide := measureForm(900)
	if wide.Size.X > 900 {
		t.Fatalf("wide inline form overflowed: width=%d > 900", wide.Size.X)
	}
	if wide.Size.Y > 44 {
		t.Fatalf("wide inline form should fit on a single row (<= 44px), got height=%d", wide.Size.Y)
	}

	narrow := measureForm(460)
	if narrow.Size.X > 460 {
		t.Fatalf("narrow inline form overflowed: width=%d > 460", narrow.Size.X)
	}
	if narrow.Size.Y <= wide.Size.Y {
		t.Fatalf("narrow inline form should stack buttons below input: narrow.Y=%d <= wide.Y=%d", narrow.Size.Y, wide.Size.Y)
	}

	// Render the full screen at 1280x760 and 720x760 (content widths ~1040 and ~490).
	for _, sz := range []image.Point{{X: 1040, Y: 760}, {X: 490, Y: 760}} {
		ops.Reset()
		var router input.Router
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Exact(sz),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		dims := sr.Layout(gtx, th, scr, ScreenCallbacks{})
		router.Frame(&ops)
		if dims.Size != sz {
			t.Fatalf("screen layout size = %v, want %v", dims.Size, sz)
		}
	}
}

func TestCookiesInlineFormSubmitBlockAndEnter(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatalf("NewShaper: %v", err)
	}
	th := NewTheme(shaper, true)
	scr := testCookiesDomainsScreen()

	var sr ScreenRenderer
	var gotActions []coreui.Action
	cb := ScreenCallbacks{
		OnAction: func(a coreui.Action, _ string, _ []byte) {
			gotActions = append(gotActions, a)
		},
	}

	var router input.Router
	var ops op.Ops
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Source:      router.Source(),
			Constraints: layout.Exact(image.Pt(1040, 760)),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		sr.Layout(gtx, th, scr, cb)
		router.Frame(&ops)
	}

	sr.ScreenSeq = 1
	render()

	ti := sr.inputs["cookies-add-site:domain"]
	if ti == nil {
		t.Fatalf("expected cookies-add-site:domain input to be initialized")
	}

	// 1. Typing a domain and clicking the secondary "Block" button submits cookies_site_revoke with domain.
	ti.Editor.SetText("linear.app")
	sr.click("formsec:cookies-add-site:0:cookies_site_revoke").Click()
	render()
	if len(gotActions) != 1 {
		t.Fatalf("expected 1 action after clicking Block, got %d (%+v)", len(gotActions), gotActions)
	}
	if gotActions[0].ID != "cookies_site_revoke" || gotActions[0].Payload["domain"] != "linear.app" {
		t.Fatalf("Block action = %+v, want ID=cookies_site_revoke domain=linear.app", gotActions[0])
	}

	// 2. Pressing Enter inside the single-line input submits the primary Allow website action.
	ti.Editor.SetText("github.com")
	router.Queue(key.FocusEvent{Focus: true})
	ops.Reset()
	gtxFocus := layout.Context{
		Ops:         &ops,
		Now:         time.Now(),
		Source:      router.Source(),
		Constraints: layout.Exact(image.Pt(1040, 760)),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	gtxFocus.Execute(key.FocusCmd{Tag: &ti.Editor})
	sr.Layout(gtxFocus, th, scr, cb)
	router.Frame(&ops)

	router.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	render()
	if len(gotActions) != 2 {
		t.Fatalf("expected 2 actions after pressing Enter, got %d (%+v)", len(gotActions), gotActions)
	}
	if gotActions[1].ID != "cookies_site_add" || gotActions[1].Payload["domain"] != "github.com" {
		t.Fatalf("Enter action = %+v, want ID=cookies_site_add domain=github.com", gotActions[1])
	}
}
