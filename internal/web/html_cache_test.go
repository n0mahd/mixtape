package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/store"
)

var (
	csrfMetaRe  = regexp.MustCompile(`<meta name="mixtape-csrf" content="([^"]+)"`)
	csrfInputRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	uiGenBodyRe = regexp.MustCompile(`data-ui-gen="([0-9]+)"`)
)

func newWhiteBoxTestServer(t *testing.T) (*Server, *hubapi.State, string, string) {
	t.Helper()
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close repo: %v", cErr)
	}
	stateDir := filepath.Join(root, "state")

	var handler http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	origin := "http://localhost:" + u.Port()

	wr, err := hubapi.OpenWriter(origin, stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	st := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(st.Close)

	srv := NewServer(st, hubapi.PasskeyOnlyAccess(), WithVersion("0.1.5"))
	handler = srv.Handler()

	// Create a live owner session directly for white-box HTTP tests.
	tok := wr.Auth.SignIn("test-cred-1", "")
	cookie := wr.Auth.CookieName() + "=" + tok.Expose()
	return srv, st, origin, cookie
}

type wbResp struct {
	status int
	header http.Header
	body   string
}

func doWhiteBoxGet(t *testing.T, origin, path, cookie, ua string) wbResp {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, origin+path, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest(%s): %v", path, err)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := (&http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			t.Errorf("close body: %v", cErr)
		}
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body %s: %v", path, err)
	}
	return wbResp{status: resp.StatusCode, header: resp.Header.Clone(), body: string(raw)}
}

func TestHTMLMicroCache_FreshMaskedCSRFPerHitAndHeaders(t *testing.T) {
	srv, st, origin, cookie := newWhiteBoxTestServer(t)

	// Extract raw session CSRF to verify it never appears in cached bytes or wire HTML.
	hdr := http.Header{"Cookie": []string{cookie}}
	sess, ok := st.Writer.Auth.Session(hdr)
	if !ok {
		t.Fatalf("expected active session")
	}
	rawCSRF := sess.CSRF.Expose()

	resp1 := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	if resp1.status != http.StatusOK {
		t.Fatalf("first GET /skills = %d, want 200", resp1.status)
	}
	entries, totalBytes := srv.htmlCache.stats()
	if entries != 1 || totalBytes == 0 {
		t.Fatalf("expected 1 cached entry after miss, got entries=%d bytes=%d", entries, totalBytes)
	}

	// Verify cached bytes hold sentinel and never raw CSRF.
	srv.htmlCache.mu.Lock()
	for _, el := range srv.htmlCache.entries {
		ent, okEnt := el.Value.(*htmlCacheEntry)
		if !okEnt {
			t.Fatalf("unexpected cache entry type")
		}
		if !bytes.Contains(ent.html, srv.htmlCache.sentinelBytes) {
			t.Fatalf("cached HTML missing CSRF sentinel")
		}
		if bytes.Contains(ent.html, []byte(rawCSRF)) {
			t.Fatalf("cached HTML leaked raw session CSRF secret")
		}
	}
	srv.htmlCache.mu.Unlock()

	resp2 := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	if resp2.status != http.StatusOK {
		t.Fatalf("second GET /skills = %d, want 200", resp2.status)
	}

	// Security headers must stay intact on cache hits.
	for i, resp := range []wbResp{resp1, resp2} {
		if got := resp.header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("resp%d Cache-Control = %q, want no-store", i+1, got)
		}
		if got := resp.header.Get("Content-Security-Policy"); !strings.Contains(got, "style-src 'self'") {
			t.Fatalf("resp%d missing strict CSP: %q", i+1, got)
		}
	}

	body1, body2 := resp1.body, resp2.body

	// Neither response may leak the sentinel or raw CSRF.
	for i, body := range []string{body1, body2} {
		if strings.Contains(body, srv.htmlCache.sentinel) {
			t.Fatalf("resp%d leaked CSRF sentinel into response HTML", i+1)
		}
		if strings.Contains(body, rawCSRF) {
			t.Fatalf("resp%d leaked raw CSRF secret into response HTML", i+1)
		}
	}

	m1 := csrfMetaRe.FindStringSubmatch(body1)
	m2 := csrfMetaRe.FindStringSubmatch(body2)
	if len(m1) < 2 || len(m2) < 2 {
		t.Fatalf("missing mixtape-csrf meta tag in HTML responses")
	}
	if m1[1] == m2[1] {
		t.Fatalf("two consecutive hits produced identical masked CSRF tokens: %q", m1[1])
	}
	// Both masked tokens must validate against the session.
	for i, tok := range []string{m1[1], m2[1]} {
		h := http.Header{
			"Cookie": []string{cookie},
			"Origin": []string{origin},
		}
		if _, _, valid := st.Writer.Auth.ValidateSessionAndCSRF(h, origin, tok); !valid {
			t.Fatalf("resp%d masked CSRF token failed validation", i+1)
		}
	}
	// Hidden form inputs must match the response's fresh masked token too.
	in2 := csrfInputRe.FindStringSubmatch(body2)
	if len(in2) < 2 || in2[1] != m2[1] {
		t.Fatalf("form CSRF input %v did not match meta CSRF %q", in2, m2[1])
	}
}

func TestHTMLMicroCache_NoticeAndFlashBypass(t *testing.T) {
	srv, st, origin, cookie := newWhiteBoxTestServer(t)

	// Warm /skills cache first.
	resp1 := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	if resp1.status != http.StatusOK {
		t.Fatalf("warm GET /skills = %d", resp1.status)
	}
	if n, _ := srv.htmlCache.stats(); n != 1 {
		t.Fatalf("expected 1 cached entry, got %d", n)
	}

	// Create a second session carrying a one-time notice.
	const noticeMsg = "One-time security notice XYZ"
	noticeTok := st.Writer.Auth.SignIn("test-cred-notice", noticeMsg)
	noticeCookie := st.Writer.Auth.CookieName() + "=" + noticeTok.Expose()

	// Next GET /skills MUST bypass cache and display the one-time notice.
	respNotice := doWhiteBoxGet(t, origin, "/skills", noticeCookie, "")
	if respNotice.status != http.StatusOK {
		t.Fatalf("GET /skills with notice = %d", respNotice.status)
	}
	if !strings.Contains(respNotice.body, noticeMsg) {
		t.Fatalf("expected one-time notice %q to render, not dropped by cache", noticeMsg)
	}

	// Subsequent GET /skills MUST NOT repeat the notice (was consumed and never cached).
	respAfter := doWhiteBoxGet(t, origin, "/skills", noticeCookie, "")
	if respAfter.status != http.StatusOK {
		t.Fatalf("GET /skills after notice = %d", respAfter.status)
	}
	if strings.Contains(respAfter.body, noticeMsg) {
		t.Fatalf("one-time notice leaked into subsequent cached response")
	}

	// Flash query (?flash=revoked on /machines) must bypass cache storage.
	srv.htmlCache.clear()
	respFlash := doWhiteBoxGet(t, origin, "/machines?flash=revoked", cookie, "")
	if respFlash.status != http.StatusOK {
		t.Fatalf("GET /machines?flash=revoked = %d", respFlash.status)
	}
	if !strings.Contains(respFlash.body, "Gateway token revoked.") {
		t.Fatalf("expected flash message on /machines?flash=revoked")
	}
	if n, _ := srv.htmlCache.stats(); n != 0 {
		t.Fatalf("flash page should never be stored in cache, got %d entries", n)
	}
}

func TestHTMLMicroCache_EvictionCaps(t *testing.T) {
	// Cap 1: maxEntries = 16
	c1 := newHTMLMicroCache(16, 2<<20, time.Minute)
	for i := range 25 {
		k := htmlCacheKey{route: fmt.Sprintf("/r/%d", i)}
		c1.put(k, bytes.Repeat([]byte("a"), 1024))
	}
	entries, totalBytes := c1.stats()
	if entries != 16 {
		t.Fatalf("entries = %d, want 16", entries)
	}
	if totalBytes != 16*1024 {
		t.Fatalf("totalBytes = %d, want %d", totalBytes, 16*1024)
	}
	// Oldest (0..8) should be evicted; newest (9..24) should remain.
	if _, ok := c1.get(htmlCacheKey{route: "/r/0"}); ok {
		t.Fatalf("expected /r/0 to be evicted")
	}
	if _, ok := c1.get(htmlCacheKey{route: "/r/24"}); !ok {
		t.Fatalf("expected /r/24 to remain in cache")
	}

	// Cap 2: maxTotalBytes = 2 MiB
	c2 := newHTMLMicroCache(16, 2<<20, time.Minute)
	chunk := bytes.Repeat([]byte("x"), 600*1024) // 600 KiB -> at most 3 fit under 2 MiB (1800 KiB <= 2048 KiB)
	for i := range 6 {
		c2.put(htmlCacheKey{route: fmt.Sprintf("/big/%d", i)}, chunk)
	}
	entries2, totalBytes2 := c2.stats()
	if totalBytes2 > 2<<20 {
		t.Fatalf("totalBytes = %d exceeds 2 MiB cap", totalBytes2)
	}
	if entries2 != 3 {
		t.Fatalf("entries = %d, want 3 under 2 MiB cap", entries2)
	}

	// Oversized single entry (> 2 MiB) is rejected without wiping existing cache.
	c2.put(htmlCacheKey{route: "/huge"}, bytes.Repeat([]byte("z"), (2<<20)+1))
	entries3, totalBytes3 := c2.stats()
	if entries3 != 3 || totalBytes3 > 2<<20 {
		t.Fatalf("oversized put corrupted cache: entries=%d bytes=%d", entries3, totalBytes3)
	}
}

func TestHTMLMicroCache_KeyIsolation(t *testing.T) {
	srv, st, origin, cookie := newWhiteBoxTestServer(t)

	// 1. uiGen change invalidates cached HTML (body data-ui-gen updates immediately).
	respGen1 := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	g1 := uiGenBodyRe.FindStringSubmatch(respGen1.body)
	if len(g1) < 2 {
		t.Fatalf("missing data-ui-gen in /skills")
	}
	st.UIEvents.Bump()
	respGen2 := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	g2 := uiGenBodyRe.FindStringSubmatch(respGen2.body)
	if len(g2) < 2 || g2[1] == g1[1] {
		t.Fatalf("expected data-ui-gen to advance after UIEvents.Bump(): got %v -> %v", g1, g2)
	}

	// 2. Query change never serves unfiltered HTML.
	respAll := doWhiteBoxGet(t, origin, "/skills", cookie, "")
	respFiltered := doWhiteBoxGet(t, origin, "/skills?q=zzznomatch999", cookie, "")
	if respAll.body == respFiltered.body || !strings.Contains(respFiltered.body, "zzznomatch999") {
		t.Fatalf("query filter did not isolate cache entry")
	}

	// 3. Desktop client ID isolation on /cookies (desktop client A vs client B).
	ws := st.Writer.Settings()
	ws.Cookies = true
	if err := st.Writer.SaveSettings(ws); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	clA, err := st.Writer.Clients.Pair("mac-alpha", "alice", "")
	if err != nil {
		t.Fatalf("Pair alpha: %v", err)
	}
	clB, err := st.Writer.Clients.Pair("linux-beta", "bob", "")
	if err != nil {
		t.Fatalf("Pair beta: %v", err)
	}
	if err := st.Cookies.SetRole(clA.ID, cookies.RoleSource, nil); err != nil {
		t.Fatalf("SetRole alpha: %v", err)
	}
	if err := st.Cookies.SetRole(clB.ID, cookies.RoleSource, nil); err != nil {
		t.Fatalf("SetRole beta: %v", err)
	}

	uaA := "MixtapeDesktop/2 MixtapeClient/" + clA.ID
	uaB := "MixtapeDesktop/2 MixtapeClient/" + clB.ID
	respA := doWhiteBoxGet(t, origin, "/cookies", cookie, uaA)
	respB := doWhiteBoxGet(t, origin, "/cookies", cookie, uaB)
	respWeb := doWhiteBoxGet(t, origin, "/cookies", cookie, "Mozilla/5.0")

	if !strings.Contains(respA.body, "Share sign-ins from this machine") {
		t.Fatalf("expected desktop action for client A")
	}
	if !strings.Contains(respB.body, "Share sign-ins from this machine") {
		t.Fatalf("expected desktop action for client B")
	}
	if strings.Contains(respWeb.body, "Share sign-ins from this machine") {
		t.Fatalf("web browser received Desktop client HTML from cache")
	}
	// Verify client A and client B produced separate cache entries with distinct keys.
	reqA := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/cookies", http.NoBody)
	reqA.Header.Set("User-Agent", uaA)
	reqB := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/cookies", http.NoBody)
	reqB.Header.Set("User-Agent", uaB)
	if srv.buildHTMLCacheKey(reqA, "/cookies", true, "") == srv.buildHTMLCacheKey(reqB, "/cookies", true, "") {
		t.Fatalf("distinct desktop clients produced identical cache keys")
	}

	// 4. /board preserves frame-src 'self' CSP on cache hit!
	respBoard1 := doWhiteBoxGet(t, origin, "/board", cookie, "")
	respBoard2 := doWhiteBoxGet(t, origin, "/board", cookie, "")
	for i, resp := range []wbResp{respBoard1, respBoard2} {
		if csp := resp.header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src 'self'") {
			t.Fatalf("/board resp%d missing frame-src 'self': %q", i+1, csp)
		}
	}
}

func TestWrappedHooksCache_InvalidatesOnFileAndGenChange(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	scriptPath := filepath.Join(binDir, "lint.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write lint.sh: %v", err)
	}

	scriptLine := "~/bin/lint.sh"
	slug, err := kernel.NewSlug("lint-hook")
	if err != nil {
		t.Fatalf("NewSlug: %v", err)
	}
	cat := &catalog.StoreCatalog{
		Hooks: []catalog.HookDef{{
			Name:       slug,
			Scope:      kernel.GlobalScope(),
			ScriptLine: &scriptLine,
			Manifest:   catalog.HookManifest{Run: scriptLine},
		}},
	}

	cache := &wrappedHooksCache{}
	res1 := cache.getOrCompute(home, 1, cat)
	if len(res1) != 1 || res1[0].Carry.File == nil {
		t.Fatalf("expected carryable hook script on first call, got %+v", res1)
	}

	// Cache hit with identical gen, cat, and file stat.
	res2 := cache.getOrCompute(home, 1, cat)
	if len(res2) != 1 || res2[0].Carry.File == nil {
		t.Fatalf("expected cached carryable hook script on second call, got %+v", res2)
	}

	// Remove the external script on disk -> stat fingerprint changes -> cache invalidates immediately!
	if err := os.Remove(scriptPath); err != nil {
		t.Fatalf("remove lint.sh: %v", err)
	}
	res3 := cache.getOrCompute(home, 1, cat)
	if len(res3) != 1 || res3[0].Carry.File != nil || res3[0].Carry.MachineOnly == nil {
		t.Fatalf("expected cache invalidation after removing external script, got %+v", res3)
	}

	// Recreate script and bump generation -> cache invalidates cleanly.
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok2\n"), 0o600); err != nil {
		t.Fatalf("rewrite lint.sh: %v", err)
	}
	res4 := cache.getOrCompute(home, 2, cat)
	if len(res4) != 1 || res4[0].Carry.File == nil {
		t.Fatalf("expected fresh carryable hook script after recreate + gen bump, got %+v", res4)
	}
}

func TestBoardMarkdownCache_ContentAddressedAndBounded(t *testing.T) {
	srv, st, _, _ := newWhiteBoxTestServer(t)

	storeCtx := func(machineID string, text string) *board.ThreadContextRef {
		t.Helper()
		ctxObj := board.ThreadContext{
			ThreadID:   "th-1",
			TotalTurns: 2,
			Messages: []board.ThreadContextMessage{
				{ID: "m1", Role: "user", Text: "Question?", CreatedAt: "2m ago"},
				{ID: "m2", Role: "assistant", Text: text, CreatedAt: "1m ago"},
			},
		}
		raw, err := json.Marshal(ctxObj)
		if err != nil {
			t.Fatalf("marshal context: %v", err)
		}
		sum := sha256.Sum256(raw)
		shaHex := hex.EncodeToString(sum[:])
		if err := st.Board.StoreContext(machineID, shaHex, raw); err != nil {
			t.Fatalf("StoreContext: %v", err)
		}
		return &board.ThreadContextRef{
			SHA256:       shaHex,
			MessageCount: len(ctxObj.Messages),
			ByteLen:      len(raw),
		}
	}

	ref1 := storeCtx("mac-1", "Answer **version one**")
	html1, earlier1, turns1, _ := srv.hydrateBoardContext("mac-1", ref1, "")
	if !strings.Contains(string(html1), "<strong>version one</strong>") || len(earlier1) != 1 || turns1 != 2 {
		t.Fatalf("unexpected first hydrate: html=%q earlier=%d turns=%d", html1, len(earlier1), turns1)
	}
	// Cache hit for same (machineID, sha256).
	html1b, _, _, _ := srv.hydrateBoardContext("mac-1", ref1, "")
	if html1b != html1 {
		t.Fatalf("cached hydrate mismatch: %q vs %q", html1b, html1)
	}

	// New content -> new SHA-256 -> cache miss with updated rendered HTML.
	ref2 := storeCtx("mac-1", "Answer **version two**")
	html2, _, _, _ := srv.hydrateBoardContext("mac-1", ref2, "")
	if !strings.Contains(string(html2), "<strong>version two</strong>") {
		t.Fatalf("expected updated markdown HTML on new SHA-256, got %q", html2)
	}

	// Bounded cap: inserting > 64 distinct contexts and texts never exceeds 64 entries.
	mc := newBoardMarkdownCache(64)
	for i := range 80 {
		sha := fmt.Sprintf("%064x", i+1)
		mc.putContext("m", sha, cachedBoardContext{latestHTML: "ok"})
		_ = mc.renderText(fmt.Sprintf("item **%d**", i))
	}
	ctxN, textN := mc.counts()
	if ctxN != 64 || textN != 64 {
		t.Fatalf("boardMarkdownCache counts = (%d, %d), want (64, 64)", ctxN, textN)
	}
}
