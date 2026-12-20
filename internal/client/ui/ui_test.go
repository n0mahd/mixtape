package ui

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
)

type fakeBackend struct {
	uiDir    string
	toggled  bool
	brought  string
	removed  string
	saved    string
	flushed  bool
	xssTitle string
}

func (f *fakeBackend) UIDir() string { return f.uiDir }
func (f *fakeBackend) MachineView(context.Context) MachineView {
	return MachineView{
		Machine:  "box-1",
		Hub:      "https://hub.example.ts.net",
		Headline: f.xssTitle,
		Agents:   []AgentRow{{Name: "Claude Code", Skills: "2 from Mixtape", Instructions: "imports"}},
		Found:    []FoundRow{{Kind: "skill", Name: "local-skill", Detail: "~/.claude/skills/local-skill", Key: "skill:abc"}},
	}
}
func (f *fakeBackend) NextPreview(context.Context) NextView {
	return NextView{
		Title: "This machine has the hub's latest, update 1.",
		Lines: []string{"Link alpha."},
	}
}
func (f *fakeBackend) BringOutside(_ context.Context, key string) (string, error) {
	f.brought = key
	return "sent", nil
}
func (f *fakeBackend) ListWaitingProposals() []OutboxRow {
	return []OutboxRow{{Key: "0123456789abcdef0123456789abcdef", Kind: "skill", Name: "local-skill", Found: "~/.claude/skills/local-skill"}}
}
func (f *fakeBackend) ListHubProposals(context.Context) ([]HubProposalRow, error) {
	return []HubProposalRow{{Kind: "skill", Name: "local-skill", State: "waiting"}}, nil
}
func (f *fakeBackend) FlushProposals(context.Context) (string, error) {
	f.flushed = true
	return "sent", nil
}
func (f *fakeBackend) RemoveProposal(key string) error {
	f.removed = key
	return nil
}
func (f *fakeBackend) ListSwitches() []SwitchItem {
	return []SwitchItem{{Kind: "skill", Name: "alpha", IsOff: false}}
}
func (f *fakeBackend) ToggleSwitch(_ string, _ string, off bool) error {
	f.toggled = off
	return nil
}
func (f *fakeBackend) ListProjects() (string, []ProjectCheckoutRow) {
	return "~/Projects", []ProjectCheckoutRow{
		{Name: "demo", Shown: "~/Projects/demo", Skills: []ProjectSkillRow{{Name: "deploy", Description: "Deploy helper", RelPath: ".agents/skills/deploy/SKILL.md"}}},
	}
}
func (f *fakeBackend) OpenProjectSkill(_, _ string) (string, string, string, error) {
	return "~/Projects/demo", ".agents/skills/deploy/SKILL.md", "# Deploy\n", nil
}
func (f *fakeBackend) SaveProjectSkill(_, _, content string) (string, bool, error) {
	f.saved = content
	return "deadbeef", false, nil
}

func TestLocalUIRoutesSecurityHeadersCSRFHostAndXSS(t *testing.T) {
	gate, err := NewGate(45123)
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	backend := &fakeBackend{
		uiDir:    t.TempDir(),
		xssTitle: `<script>alert(1)</script>`,
	}
	srv, err := NewServer(gate, backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	doReq := func(method, host, path string, form url.Values, origin, secFetch string) *httptest.ResponseRecorder {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req := httptest.NewRequestWithContext(context.Background(), method, "http://"+host+path, body)
		req.Host = host
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if secFetch != "" {
			req.Header.Set("Sec-Fetch-Site", secFetch)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Wrong Host or wrong secret must return bare 404.
	if rec := doReq("GET", "evil.example:45123", gate.Base(), nil, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong Host, got %d", rec.Code)
	}
	if rec := doReq("GET", gate.Host(), "/wrong-secret/", nil, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong secret, got %d", rec.Code)
	}

	// 2. GET all read routes and verify strict CSP/security headers + XSS escaping + zero innerHTML.
	for _, sub := range []string{"", "next", "proposals", "proposals/hub", "off", "projects", "projects/demo/deploy", "alive", "static/local.css", "static/local.js", "static/favicon.png"} {
		rec := doReq("GET", gate.Host(), gate.Base()+sub, nil, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", sub, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Content-Security-Policy") != CSPHeader {
			t.Fatalf("GET %s missing strict CSP: %q", sub, rec.Header().Get("Content-Security-Policy"))
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s missing frame/nosniff headers", sub)
		}
		if sub == "" && strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
			t.Fatal("XSS payload was not HTML-escaped!")
		}
		if sub == "static/local.js" && strings.Contains(rec.Body.String(), "innerHTML") {
			t.Fatal("local.js must never use innerHTML")
		}
		if sub == "alive" && rec.Body.String() != AliveSentinel {
			t.Fatalf("unexpected /alive body: %q", rec.Body.String())
		}
	}

	// 3. Cross-origin POST must be rejected with 403.
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {gate.CSRF()}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, "https://evil.example", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", rec.Code)
	}

	// 4. Same-origin POST with wrong CSRF must be rejected with 403.
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {"wrong"}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, gate.Origin(), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad CSRF, got %d", rec.Code)
	}

	// 5. Valid same-origin POSTs with valid CSRF succeed on all mutation routes.
	if rec := doReq("POST", gate.Host(), gate.Base()+"bring", url.Values{"csrf": {gate.CSRF()}, "key": {"skill:abc"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.brought != "skill:abc" {
		t.Fatalf("POST /bring failed: code=%d brought=%q", rec.Code, backend.brought)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"proposals/send", url.Values{"csrf": {gate.CSRF()}}, "", "same-origin"); rec.Code != http.StatusSeeOther || !backend.flushed {
		t.Fatalf("POST /proposals/send failed: code=%d flushed=%v", rec.Code, backend.flushed)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"proposals/remove", url.Values{"csrf": {gate.CSRF()}, "key": {"0123456789abcdef0123456789abcdef"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.removed != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("POST /proposals/remove failed: code=%d removed=%q", rec.Code, backend.removed)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"off", url.Values{"csrf": {gate.CSRF()}, "kind": {"skill"}, "name": {"alpha"}, "off": {"1"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || !backend.toggled {
		t.Fatalf("POST /off failed: code=%d toggled=%v", rec.Code, backend.toggled)
	}
	if rec := doReq("POST", gate.Host(), gate.Base()+"projects/demo/deploy", url.Values{"csrf": {gate.CSRF()}, "content": {"# Updated\n"}}, gate.Origin(), ""); rec.Code != http.StatusSeeOther || backend.saved != "# Updated\n" {
		t.Fatalf("POST /projects/demo/deploy failed: code=%d saved=%q", rec.Code, backend.saved)
	}

	// 6. WellFormedLocalAddress validator & writeOpenerHTML guard.
	if !WellFormedLocalAddress(gate.Address()) {
		t.Fatalf("expected valid gate address: %s", gate.Address())
	}
	if WellFormedLocalAddress("http://evil.example:45123/" + strings.Repeat("a", 64) + "/") {
		t.Fatal("expected non-loopback address to be rejected")
	}
	if err := writeOpenerHTML(filepath.Join(t.TempDir(), "opener.html"), "http://evil.example:45123/bad/"); err == nil {
		t.Fatal("expected writeOpenerHTML to reject malformed local address")
	}
}

func TestRenderMessageSetsHTMLContentTypeOnWire(t *testing.T) {
	gate, err := NewGate(45124)
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	backend := &fakeBackend{uiDir: t.TempDir()}
	srv, err := NewServer(gate, backend)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// Test over a real httptest.Server so net/http freezes headers on WriteHeader.
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	form := url.Values{"csrf": {gate.CSRF()}} // missing "key" triggers renderMessage(400)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+gate.Base()+"bring", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Host = gate.Host()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", gate.Origin())

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /bring: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("expected Content-Type text/html; charset=utf-8 on wire, got %q", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", got)
	}
}

func TestRunConcurrentSecondAttemptPreservesLockAndAddress(t *testing.T) {
	uiDir := t.TempDir()
	backend := &fakeBackend{uiDir: uiDir}
	lockPath := filepath.Join(uiDir, "lock")
	addrPath := filepath.Join(uiDir, "address")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out1 bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, backend, OpenPrint, "", &out1)
	}()

	// Wait until the first server writes a valid address file while holding lock.
	var firstAddr string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(addrPath) //nolint:gosec // test file in temp dir
		if err == nil {
			cand := strings.TrimSpace(string(raw))
			if WellFormedLocalAddress(cand) {
				firstAddr = cand
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if firstAddr == "" {
		t.Fatalf("timed out waiting for first server address file %s", addrPath)
	}

	// Verify lock is held exclusively by the first server.
	probeLock, err := safefs.OpenFileLock(lockPath)
	if err != nil {
		t.Fatalf("OpenFileLock: %v", err)
	}
	acquired, err := probeLock.TryLockExclusive()
	if closeErr := probeLock.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatalf("TryLockExclusive: %v", err)
	}
	if acquired {
		t.Fatal("expected first server to hold exclusive flock on lock file")
	}

	// Second concurrent Run must detect the existing instance cleanly and return immediately.
	var out2 bytes.Buffer
	if runErr := Run(ctx, backend, OpenPrint, "", &out2); runErr != nil {
		t.Fatalf("second concurrent Run returned error: %v", runErr)
	}
	if !strings.Contains(out2.String(), firstAddr) {
		t.Fatalf("expected second Run output to contain %q, got %q", firstAddr, out2.String())
	}

	// Lock must STILL be held and address file must NOT be truncated.
	probeLock2, err := safefs.OpenFileLock(lockPath)
	if err != nil {
		t.Fatalf("OpenFileLock after second Run: %v", err)
	}
	acquired2, err := probeLock2.TryLockExclusive()
	if closeErr := probeLock2.Close(); closeErr != nil {
		_ = closeErr
	}
	if err != nil {
		t.Fatalf("TryLockExclusive after second Run: %v", err)
	}
	if acquired2 {
		t.Fatal("second Run broke exclusive flock on lock file")
	}

	rawAfter, err := os.ReadFile(addrPath) //nolint:gosec // test file in temp dir
	if err != nil {
		t.Fatalf("ReadFile(%s) after second Run: %v", addrPath, err)
	}
	if got := strings.TrimSpace(string(rawAfter)); got != firstAddr {
		t.Fatalf("address file mutated/truncated by second Run: got %q, want %q", got, firstAddr)
	}

	// Shut down first server cleanly and ensure it exits without error.
	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("first Run returned error on shutdown: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first server shutdown")
	}
}

func TestRunCreatesFreshNonexistentStateAndRuntimeDirs(t *testing.T) {
	base := t.TempDir()
	uiDir := filepath.Join(base, "nonexistent-state", "ui")
	runtimeDir := filepath.Join(base, "nonexistent-run")
	backend := &fakeBackend{uiDir: uiDir}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, backend, OpenPrint, runtimeDir, &out)
	}()

	expectedOpenerPath := filepath.Join(runtimeDir, "mixtape-open.html")
	if runtime.GOOS == "darwin" {
		expectedOpenerPath = filepath.Join(uiDir, "mixtape-open.html")
	}

	addrPath := filepath.Join(uiDir, "address")
	var addr string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(addrPath); err == nil { //nolint:gosec // test file in temp dir
			cand := strings.TrimSpace(string(raw))
			if WellFormedLocalAddress(cand) {
				if _, statErr := os.Stat(expectedOpenerPath); statErr == nil {
					addr = cand
					break
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("timed out waiting for fresh ui server to start; out=%q", out.String())
	}

	uiInfo, err := os.Stat(uiDir)
	if err != nil {
		t.Fatalf("stat uiDir %s: %v", uiDir, err)
	}
	if uiInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 uiDir, got mode=%o", uiInfo.Mode().Perm())
	}
	if runtime.GOOS != "darwin" {
		rtInfo, rtErr := os.Stat(runtimeDir)
		if rtErr != nil {
			t.Fatalf("stat runtimeDir %s: %v", runtimeDir, rtErr)
		}
		if rtInfo.Mode().Perm() != 0o700 {
			t.Fatalf("expected 0700 runtimeDir, got mode=%o", rtInfo.Mode().Perm())
		}
	}
	openerInfo, err := os.Stat(expectedOpenerPath)
	if err != nil {
		t.Fatalf("stat opener HTML %s: %v", expectedOpenerPath, err)
	}
	if openerInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 opener HTML at %s, got mode=%o", expectedOpenerPath, openerInfo.Mode().Perm())
	}

	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("Run returned error on shutdown: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Run shutdown")
	}
	if _, err := os.Stat(expectedOpenerPath); !os.IsNotExist(err) {
		t.Fatalf("expected opener HTML to be removed on shutdown, got err=%v", err)
	}
}

func TestEnsurePrivateDirRefusesSymlinkParentAndLeaf(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o750); err != nil { //nolint:gosec // test non-0700 target mode
		t.Fatal(err)
	}

	parentLink := filepath.Join(base, "parent-link")
	if err := os.Symlink(target, parentLink); err != nil {
		t.Fatal(err)
	}
	childUnderLink := filepath.Join(parentLink, "nested")
	if err := ensurePrivateDir(childUnderLink); err == nil {
		t.Fatalf("expected ensurePrivateDir to refuse symlinked parent %s", childUnderLink)
	}
	if _, err := os.Lstat(filepath.Join(target, "nested")); !os.IsNotExist(err) {
		t.Fatalf("expected no directory created inside symlink target, got err=%v", err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("expected symlink target mode to remain 0750, got err=%v mode=%o", err, info.Mode().Perm())
	}

	leafLink := filepath.Join(base, "leaf-link")
	if err := os.Symlink(target, leafLink); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(leafLink); err == nil {
		t.Fatalf("expected ensurePrivateDir to refuse symlinked leaf %s", leafLink)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("expected symlink target mode to remain 0750 after leaf refusal, got err=%v mode=%o", err, info.Mode().Perm())
	}
}

func TestLocalUIFaviconLinkAndStaticAsset(t *testing.T) {
	gate, err := NewGate(45125)
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	srv, err := NewServer(gate, &fakeBackend{uiDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	doGet := func(reqPath string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+gate.Host()+reqPath, nil)
		req.Host = gate.Host()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Base layout must declare the secret-prefixed favicon link so browsers never fall back to /favicon.ico.
	pageRec := doGet(gate.Base())
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET %s returned %d", gate.Base(), pageRec.Code)
	}
	wantLink := `<link rel="icon" href="` + gate.Base() + `static/favicon.png" type="image/png" sizes="64x64">`
	if !strings.Contains(pageRec.Body.String(), wantLink) {
		t.Fatalf("page HTML missing secret-prefixed favicon link %q", wantLink)
	}

	// Authenticated /<secret>/static/favicon.png must serve a valid PNG with security headers.
	iconRec := doGet(gate.Base() + "static/favicon.png")
	if iconRec.Code != http.StatusOK {
		t.Fatalf("GET static/favicon.png returned %d", iconRec.Code)
	}
	if got := iconRec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("expected Content-Type image/png, got %q", got)
	}
	if got := iconRec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("expected Cache-Control no-cache, got %q", got)
	}
	if !bytes.HasPrefix(iconRec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatalf("static/favicon.png does not start with PNG signature (len=%d)", iconRec.Body.Len())
	}

	// Unauthenticated /favicon.ico and /static/favicon.png must still return 404.
	for _, unauth := range []string{"/favicon.ico", "/static/favicon.png"} {
		if rec := doGet(unauth); rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for unauthenticated %s, got %d", unauth, rec.Code)
		}
	}
}
