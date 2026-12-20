package web_test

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
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/web"
	"github.com/n0mahd/mixtape/internal/webauth"
)

type testHubEnv struct {
	t        *testing.T
	root     string
	stateDir string
	origin   string
	state    *hubapi.State
	server   *web.Server
	ts       *httptest.Server
	client   *http.Client
	cookie   string
	csrf     string
	passkey  *webauth.TestPasskey
}

func newTestHub(t *testing.T) *testHubEnv {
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
	// Enable artifacts in mixtape/artifacts.toml so /artifacts & /a/{slug} are active.
	artCfgPath := filepath.Join(knowledge, filepath.FromSlash(artifacts.ArtifactsFile))
	if mkErr := os.MkdirAll(filepath.Dir(artCfgPath), 0o750); mkErr != nil {
		t.Fatalf("mkdir mixtape: %v", mkErr)
	}
	if wErr := os.WriteFile(artCfgPath, []byte(store.ArtifactConfigTOML(artifacts.Settings{Enabled: true})), 0o600); wErr != nil {
		t.Fatalf("write artifacts.toml: %v", wErr)
	}
	// Commit artifacts.toml so repo stays clean for subsequent hub commits.
	repo2, err := git.Open(knowledge)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	if _, cmErr := repo2.CommitPaths([]string{artifacts.ArtifactsFile}, "Enable artifacts", ""); cmErr != nil {
		t.Fatalf("commit artifacts.toml: %v", cmErr)
	}
	if cErr := repo2.Close(); cErr != nil {
		t.Fatalf("close repo2: %v", cErr)
	}

	stateDir := filepath.Join(root, "state")
	// Bind an httptest server first so we know its exact http://localhost:<port> origin.
	var handler http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("parse ts URL: %v", err)
	}
	origin := "http://localhost:" + u.Port()

	wr, err := hubapi.OpenWriter(origin, stateDir, 30*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	sources := store.Sources{
		Home:      root,
		Knowledge: knowledge,
	}
	state := hubapi.NewState(sources, "test-hub", []string{"laptop"}, wr)
	t.Cleanup(state.Close)

	artStore, err := store.OpenFSArtifactStore(stateDir, artifacts.DefaultQuotaBytes)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	state.WithArtifacts(artStore)

	srv := web.NewServer(
		state,
		hubapi.PasskeyOnlyAccess(),
		web.WithVersion("0.1.4"),
		web.WithArtifactConfig(web.ArtifactConfig{
			Bind:      "127.0.0.1:18787",
			PublicURL: "https://share.example.test",
		}),
	)
	handler = srv.Handler()

	pk, err := webauth.NewTestPasskey(7, webauth.TestPasskeyES256, origin)
	if err != nil {
		t.Fatalf("NewTestPasskey: %v", err)
	}

	noRedirect := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &testHubEnv{
		t:        t,
		root:     root,
		stateDir: stateDir,
		origin:   origin,
		state:    state,
		server:   srv,
		ts:       ts,
		client:   noRedirect,
		passkey:  pk,
	}
}

type testResp struct {
	StatusCode int
	Header     http.Header
}

func (e *testHubEnv) do(method, path string, body io.Reader, headers map[string]string) (testResp, string) {
	e.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, e.ts.URL+path, body)
	if err != nil {
		e.t.Fatalf("NewRequest(%s %s): %v", method, path, err)
	}
	u, err := url.Parse(e.origin)
	if err != nil || u == nil {
		e.t.Fatalf("url.Parse(%q): %v", e.origin, err)
	}
	req.Host = u.Host
	if e.cookie != "" {
		req.Header.Set("Cookie", e.cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil || resp == nil {
		e.t.Fatalf("Do(%s %s): %v", method, path, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil {
		e.t.Fatalf("Close(%s %s): %v", method, path, closeErr)
	}
	if readErr != nil {
		e.t.Fatalf("ReadAll(%s %s): %v", method, path, readErr)
	}
	return testResp{StatusCode: resp.StatusCode, Header: resp.Header.Clone()}, string(raw)
}

func (e *testHubEnv) enrolAndSignIn() {
	e.t.Helper()
	setupTok, err := signer.IssueSetupLink(e.stateDir, 15*time.Minute)
	if err != nil {
		e.t.Fatalf("IssueSetupLink: %v", err)
	}

	// Setup link page renders cleanly.
	resp, body := e.do(http.MethodGet, "/setup/"+setupTok.Expose(), nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Add a passkey") {
		e.t.Fatalf("GET /setup: status=%d body=%s", resp.StatusCode, body)
	}

	// Start enrolment.
	startPayload, err := json.Marshal(map[string]string{
		"name":  "Test Key",
		"token": setupTok.Expose(),
	})
	if err != nil {
		e.t.Fatalf("marshal enrol start: %v", err)
	}
	resp, body = e.do(http.MethodPost, "/auth/enrol/start", bytes.NewReader(startPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/enrol/start: status=%d body=%s", resp.StatusCode, body)
	}
	var enrolStart struct {
		Flow    string                            `json:"flow"`
		Options webauth.CreationChallengeResponse `json:"options"`
	}
	if uErr := json.Unmarshal([]byte(body), &enrolStart); uErr != nil {
		e.t.Fatalf("unmarshal enrol start: %v", uErr)
	}

	regCred, err := e.passkey.Register(&enrolStart.Options)
	if err != nil {
		e.t.Fatalf("passkey.Register: %v", err)
	}
	finishPayload, err := json.Marshal(map[string]any{
		"flow":       enrolStart.Flow,
		"credential": regCred,
	})
	if err != nil {
		e.t.Fatalf("marshal enrol finish: %v", err)
	}
	resp, body = e.do(http.MethodPost, "/auth/enrol/finish", bytes.NewReader(finishPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/enrol/finish: status=%d body=%s", resp.StatusCode, body)
	}

	// Now complete sign-in (which also activates delegation sync on first tap!).
	resp, body = e.do(http.MethodPost, "/auth/signin/start", strings.NewReader(`{"next":"/"}`), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/signin/start: status=%d body=%s", resp.StatusCode, body)
	}
	var signStart struct {
		Flow    string                           `json:"flow"`
		Options webauth.RequestChallengeResponse `json:"options"`
	}
	if uErr := json.Unmarshal([]byte(body), &signStart); uErr != nil {
		e.t.Fatalf("unmarshal signin start: %v", uErr)
	}
	assertCred, err := e.passkey.Assert(&signStart.Options)
	if err != nil {
		e.t.Fatalf("passkey.Assert: %v", err)
	}
	signFinishPayload, err := json.Marshal(map[string]any{
		"flow":       signStart.Flow,
		"credential": assertCred,
	})
	if err != nil {
		e.t.Fatalf("marshal signin finish: %v", err)
	}
	resp, body = e.do(http.MethodPost, "/auth/signin/finish", bytes.NewReader(signFinishPayload), map[string]string{
		"Content-Type": "application/json",
		"Origin":       e.origin,
	})
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST /auth/signin/finish: status=%d body=%s", resp.StatusCode, body)
	}
	setCookie := resp.Header.Get("Set-Cookie")
	if setCookie == "" {
		e.t.Fatalf("expected Set-Cookie from /auth/signin/finish")
	}
	pair, _, _ := strings.Cut(setCookie, ";")
	e.cookie = pair

	// Extract masked CSRF token from authenticated Home page.
	_, homeHTML := e.do(http.MethodGet, "/", nil, nil)
	const marker = `<meta name="mixtape-csrf" content="`
	idx := strings.Index(homeHTML, marker)
	if idx < 0 {
		e.t.Fatalf("missing mixtape-csrf meta tag on Home page")
	}
	rest := homeHTML[idx+len(marker):]
	end := strings.IndexByte(rest, '"')
	if end <= 0 {
		e.t.Fatalf("malformed mixtape-csrf meta tag")
	}
	e.csrf = rest[:end]
}

func TestHubAuthPagesSecurityCSRFUpdatesAndArtifactsSandbox(t *testing.T) {
	env := newTestHub(t)

	// 1. Unauthenticated requests fail closed and redirect to /signin.
	resp, _ := env.do(http.MethodGet, "/", nil, nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/signin") {
		t.Fatalf("expected redirect to /signin, got status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = env.do(http.MethodGet, "/updates/status", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /updates/status, got %d", resp.StatusCode)
	}
	resp, _ = env.do(http.MethodHead, "/ui/events", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated HEAD /ui/events, got %d", resp.StatusCode)
	}

	// 2. Static assets & service worker serve publicly with proper MIME types.
	resp, css := env.do(http.MethodGet, "/static/mixtape.css", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/css") || len(css) < 1000 {
		t.Fatalf("GET /static/mixtape.css failed: status=%d ct=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(css))
	}
	resp, sw := env.do(http.MethodGet, "/sw.js", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "javascript") || len(sw) == 0 {
		t.Fatalf("GET /sw.js failed: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, manifest := env.do(http.MethodGet, "/manifest.webmanifest", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(manifest, "Mixtape") {
		t.Fatalf("GET /manifest.webmanifest failed: status=%d", resp.StatusCode)
	}

	// 3. Register passkey + sign in.
	env.enrolAndSignIn()

	// 4. All key authenticated Hub pages render 200 HTML with strict CSP (no unsafe-inline) and #rail-update.
	pages := []string{
		"/",
		"/skills",
		"/skills/new",
		"/skills/tidy",
		"/skills/updates",
		"/skills/add-github",
		"/instructions",
		"/memory",
		"/hooks",
		"/hooks/new",
		"/subagents",
		"/mcp",
		"/mcp/new",
		"/mcp/activity",
		"/proposals",
		"/artifacts",
		"/artifacts/domains",
		"/board",
		"/cookies",
		"/machines",
		"/settings",
		"/_desktop/this-machine",
	}
	for _, p := range pages {
		r, html := env.do(http.MethodGet, p, nil, map[string]string{"Accept": "text/html"})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d", p, r.StatusCode)
		}
		csp := r.Header.Get("Content-Security-Policy")
		if strings.Contains(csp, "unsafe-inline") || !strings.Contains(csp, "default-src 'none'") {
			t.Fatalf("GET %s: bad CSP %q", p, csp)
		}
		if r.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s: missing nosniff", p)
		}
		if r.Header.Get("X-Frame-Options") != "DENY" {
			t.Fatalf("GET %s: expected X-Frame-Options DENY, got %q", p, r.Header.Get("X-Frame-Options"))
		}
		if !strings.Contains(html, `id="rail-update"`) {
			t.Fatalf("GET %s: missing #rail-update in base layout", p)
		}
	}

	// 5. Authenticated /updates/status JSON & HEAD /ui/events.
	resp, body := env.do(http.MethodGet, "/updates/status", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /updates/status: expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var updPayload map[string]any
	if err := json.Unmarshal([]byte(body), &updPayload); err != nil {
		t.Fatalf("invalid /updates/status JSON: %v", err)
	}
	if _, ok := updPayload["builds_waiting"]; !ok {
		t.Fatalf("missing builds_waiting in /updates/status: %v", updPayload)
	}
	resp, _ = env.do(http.MethodHead, "/ui/events", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD /ui/events: expected 200, got %d", resp.StatusCode)
	}

	// 6. CSRF rejection on missing or wrong token.
	formMissing := url.Values{"push_after_save": {"1"}}.Encode()
	resp, _ = env.do(http.MethodPost, "/settings", strings.NewReader(formMissing), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings without CSRF: expected 403, got %d", resp.StatusCode)
	}
	formBad := url.Values{"csrf": {"wrong-token"}, "push_after_save": {"1"}}.Encode()
	resp, _ = env.do(http.MethodPost, "/settings", strings.NewReader(formBad), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings with bad CSRF: expected 403, got %d", resp.StatusCode)
	}

	// 7. Valid CSRF mutation + optimistic fragment rendering with r.Host propagation (REV-180 Nit #3).
	formOK := url.Values{"csrf": {env.csrf}, "push_after_save": {"1"}}.Encode()
	resp, body = env.do(http.MethodPost, "/settings", strings.NewReader(formOK), map[string]string{
		"Content-Type":        "application/x-www-form-urlencoded",
		"Accept":              "application/json",
		"Origin":              env.origin,
		"X-Mixtape-Page":      "/settings",
		"X-Mixtape-Fragments": "rail-update",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /settings valid CSRF: status=%d body=%s", resp.StatusCode, body)
	}
	var doneResp struct {
		OK        bool              `json:"ok"`
		Fragments map[string]string `json:"fragments"`
	}
	if err := json.Unmarshal([]byte(body), &doneResp); err != nil || !doneResp.OK {
		t.Fatalf("unexpected Done JSON: err=%v body=%s", err, body)
	}
	if !strings.Contains(doneResp.Fragments["rail-update"], `id="rail-update"`) {
		t.Fatalf("expected rendered rail-update fragment, got: %v", doneResp.Fragments)
	}

	// 8. Single-lock fail-closed app_confirm:<id> fresh-tap check (REV-160b / REV-160c).
	resp, body = env.do(http.MethodPost, "/auth/confirm/start", strings.NewReader(`{"action":"app_confirm:nonexistent"}`), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown app_confirm must fail closed with 400, got %d body=%s", resp.StatusCode, body)
	}

	// 9. Hub update apply requires fresh CONFIRM_HUB_UPDATE passkey grant (even if unlocked).
	resp, _ = env.do(http.MethodPost, "/updates/apply", strings.NewReader(`{"grant":"bogus"}`), map[string]string{
		"Content-Type":   "application/json",
		"Origin":         env.origin,
		"X-Mixtape-CSRF": env.csrf,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /updates/apply with bogus grant must return 403, got %d", resp.StatusCode)
	}

	// 10. Publish an artifact and verify /a/{slug}/ sandbox CSP isolation + /s/{token}/ public isolation!
	slug, err := artifacts.NewSiteSlug("demo-site")
	if err != nil {
		t.Fatalf("NewSiteSlug: %v", err)
	}
	idxContent := []byte("<!doctype html><html><body><h1>Sandboxed Artifact</h1></body></html>")
	blobID, err := env.state.Artifacts.PutBlob(artifacts.OwnerPublisher(), nil, uint64(len(idxContent)), bytes.NewReader(idxContent))
	if err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	title := "Demo Site"
	msg := "initial"
	started, err := env.state.Artifacts.Start(artifacts.OwnerPublisher(), artifacts.PublishStart{
		Slug:  slug.String(),
		Title: &title,
		Files: []artifacts.WireFile{{
			Path:   "index.html",
			SHA256: blobID,
			Size:   uint64(len(idxContent)),
		}},
		Message: &msg,
		Target:  artifacts.TargetLive,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := env.state.Artifacts.Finish(artifacts.OwnerPublisher(), artifacts.PublishFinish{
		Draft: started.Draft,
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	// Artifact detail page allows framing self.
	resp, _ = env.do(http.MethodGet, "/artifacts/demo-site", nil, map[string]string{"Accept": "text/html"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Fatalf("GET /artifacts/demo-site: status=%d csp=%q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}

	// Direct /a/demo-site/ preview carries strict sandbox CSP (NO allow-same-origin).
	resp, artBody := env.do(http.MethodGet, "/a/demo-site/", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(artBody, "Sandboxed Artifact") {
		t.Fatalf("GET /a/demo-site/: status=%d body=%q", resp.StatusCode, artBody)
	}
	artCSP := resp.Header.Get("Content-Security-Policy")
	if artCSP != web.ArtifactSandboxHubCSP || strings.Contains(artCSP, "allow-same-origin") {
		t.Fatalf("bad artifact sandbox CSP: %q", artCSP)
	}
	if resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("expected SAMEORIGIN on /a/demo-site/, got %q", resp.Header.Get("X-Frame-Options"))
	}

	// Fetch-metadata navigation redirects to HMAC-signed preview grant /a/~<grant>/demo-site/.
	resp, _ = env.do(http.MethodGet, "/a/demo-site/", nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
		"Sec-Fetch-Dest": "iframe",
	})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/a/~") {
		t.Fatalf("expected preview grant redirect, got status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Cross-site subresource without grant is refused.
	resp, _ = env.do(http.MethodGet, "/a/demo-site/index.html", nil, map[string]string{
		"Sec-Fetch-Site": "cross-site",
		"Sec-Fetch-Dest": "script",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site ungranted /a/ subresource, got %d", resp.StatusCode)
	}

	// PublicHandler serves /s/<token>/ with sandbox CSP, frame-ancestors 'none', and zero cookies.
	shareTok := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ" // 43 chars
	tokHash := sha256.Sum256([]byte(shareTok))
	nowSec := max(time.Now().Unix(), 0)
	if _, err := env.state.Artifacts.CreateShare(artifacts.OwnerPublisher(), slug, artifacts.ShareLink{
		ID:        "share1",
		TokenHash: artifacts.Hex32(tokHash),
		Label:     "test share",
		CreatedAt: uint64(nowSec), // #nosec G115 -- clamped non-negative unix timestamp
	}); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	pubHandler := web.PublicHandler(env.state, env.server.ArtifactsRuntime())
	pubReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://share.example.test/s/"+shareTok+"/", http.NoBody)
	pubReq.Header.Set("Origin", "null")
	pubRec := httptest.NewRecorder()
	pubHandler.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK || !strings.Contains(pubRec.Body.String(), "Sandboxed Artifact") {
		t.Fatalf("public share GET failed: status=%d body=%q", pubRec.Code, pubRec.Body.String())
	}
	if pubRec.Header().Get("Content-Security-Policy") != web.ArtifactSandboxSharedCSP {
		t.Fatalf("bad shared CSP: %q", pubRec.Header().Get("Content-Security-Policy"))
	}
	if pubRec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("public share must never set a cookie")
	}
	if pubRec.Header().Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("expected ACAO: null for sandboxed Origin: null, got %q", pubRec.Header().Get("Access-Control-Allow-Origin"))
	}

	// Invalid site ref on /a/<bad>/ must return 404 and never mint a preview grant redirect.
	resp, _ = env.do(http.MethodGet, "/a/INVALID_SITE!/", nil, map[string]string{
		"Sec-Fetch-Site": "same-origin",
		"Sec-Fetch-Dest": "iframe",
	})
	if resp.StatusCode != http.StatusNotFound || strings.HasPrefix(resp.Header.Get("Location"), "/a/~") {
		t.Fatalf("invalid site ref should return 404 without grant, got status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestOAuthAuthorizeRejectsUnregisteredAndMismatchedRedirectURI(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	challenge := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ" // 43 valid base64url chars
	evilQuery := url.Values{
		"client_id":             {"mxtp_cli_unregistered"},
		"redirect_uri":          {"https://evil.example/cb"},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {hubapi.OAuthScopeRead},
	}

	// 1. Unregistered client + evil redirect_uri -> 400 Bad Request, CSP must NOT include evil.example.
	resp, body := env.do(http.MethodGet, "/oauth/authorize?"+evilQuery.Encode(), nil, map[string]string{
		"Accept": "text/html",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unregistered GET /oauth/authorize: got %d, want 400 (body=%q)", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); strings.Contains(csp, "evil.example") {
		t.Fatalf("CSP leaked unvalidated redirect_uri origin: %q", csp)
	}
	if strings.Contains(body, `action="/oauth/authorize"`) {
		t.Fatalf("unregistered client must not render oauth_authorize consent form")
	}

	// 2. Register a valid OAuth client via POST /oauth/register.
	regBody := `{"client_name":"Trusted MCP Client","redirect_uris":["https://trusted.example/cb"]}`
	resp, body = env.do(http.MethodPost, "/oauth/register", strings.NewReader(regBody), map[string]string{
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /oauth/register: got %d, body=%q", resp.StatusCode, body)
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal([]byte(body), &regResp); err != nil || regResp.ClientID == "" {
		t.Fatalf("decode register response: err=%v body=%q", err, body)
	}

	// 3. Registered client with MISMATCHED redirect_uri -> 400 Bad Request, CSP must NOT include evil.example.
	mismatchQuery := url.Values{
		"client_id":             {regResp.ClientID},
		"redirect_uri":          {"https://evil.example/cb"},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {hubapi.OAuthScopeRead},
	}
	resp, body = env.do(http.MethodGet, "/oauth/authorize?"+mismatchQuery.Encode(), nil, map[string]string{
		"Accept": "text/html",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatched redirect_uri GET /oauth/authorize: got %d, want 400 (body=%q)", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); strings.Contains(csp, "evil.example") {
		t.Fatalf("CSP leaked mismatched redirect_uri origin: %q", csp)
	}

	// 4. Registered client with matching redirect_uri -> 200 OK, CSP allows trusted.example, renders ClientName.
	goodQuery := url.Values{
		"client_id":             {regResp.ClientID},
		"redirect_uri":          {"https://trusted.example/cb"},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {hubapi.OAuthScopeRead},
	}
	resp, body = env.do(http.MethodGet, "/oauth/authorize?"+goodQuery.Encode(), nil, map[string]string{
		"Accept": "text/html",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid GET /oauth/authorize: got %d, want 200 (body=%q)", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "https://trusted.example") {
		t.Fatalf("valid GET /oauth/authorize CSP missing trusted.example: %q", csp)
	}
	if !strings.Contains(body, "Trusted MCP Client") {
		t.Fatalf("expected rendered consent page to display registered ClientName, got body=%q", body)
	}
}

func TestUpdatesRestartSchedulesCallbackAndRefusesWhenNotReady(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	hostTarget, ok := webauth.ThisTarget()
	if !ok {
		t.Skip("unsupported host target for hub self-update test")
	}

	// Wire a HubUpdater pointing at a fake loopback release server and a writable temp binary.
	exePath := filepath.Join(env.root, "mxtp-live")
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\necho 'mxtp 0.1.4'\n"), 0o700); err != nil { // #nosec G306 -- test executable script
		t.Fatalf("write exePath: %v", err)
	}
	newBin := []byte("#!/bin/sh\necho 'mxtp 9.9.9'\n")
	sum := sha256.Sum256(newBin)
	sumsTxt := fmt.Sprintf("%s  mxtp-%s\n", hex.EncodeToString(sum[:]), hostTarget)

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v9.9.9", http.StatusFound)
		case "/releases/download/v9.9.9/SHA256SUMS":
			if _, wErr := io.WriteString(w, sumsTxt); wErr != nil {
				t.Errorf("write SHA256SUMS: %v", wErr)
			}
		case "/releases/download/v9.9.9/mxtp-" + hostTarget:
			if _, wErr := w.Write(newBin); wErr != nil {
				t.Errorf("write binary: %v", wErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(relSrv.Close)

	src, err := webauth.ParseReleaseOverride(relSrv.URL, true)
	if err != nil {
		t.Fatalf("ParseReleaseOverride: %v", err)
	}
	updater := webauth.NewHubUpdater(webauth.HubUpdaterConfig{
		CurrentVersion:    "0.1.4",
		HostTarget:        hostTarget,
		StateDir:          env.stateDir,
		CurrentExe:        exePath,
		Source:            src,
		UIEvents:          env.state.UIEvents,
		RestartFlushDelay: 5 * time.Millisecond,
	})
	restartedCh := make(chan string, 2)
	updater.SetRestartHandler(func(path string) {
		restartedCh <- path
	})
	env.state.HubUpdater = updater

	sessKey, ok := env.state.Writer.Auth.SessionKey(http.Header{"Cookie": []string{env.cookie}})
	if !ok {
		t.Fatalf("failed to resolve session key")
	}
	grant := env.state.Writer.Auth.Grant(sessKey, webauth.ConfirmHubUpdate).Expose()

	// 1. Before any update is staged/latched: POST /updates/restart must fail cleanly (409)
	// without invoking the restart callback AND without burning the fresh-tap grant.
	formBody := url.Values{
		"csrf":  {env.csrf},
		"grant": {grant},
	}.Encode()
	resp, body := env.do(http.MethodPost, "/updates/restart", strings.NewReader(formBody), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("POST /updates/restart when not ready: got %d, want 409 (body=%q)", resp.StatusCode, body)
	}
	select {
	case p := <-restartedCh:
		t.Fatalf("unexpected restart callback when not ready: %q", p)
	default:
	}

	// 2. Latch an update via ApplyUpdate so HubUpdateRestarting is active.
	outcome, applyErr := updater.ApplyUpdate(context.Background())
	if applyErr != nil || !outcome.Restarting {
		t.Fatalf("ApplyUpdate: outcome=%+v err=%v", outcome, applyErr)
	}

	// 3. Reusing the SAME grant (proving step 1 did NOT burn it!) with form CSRF now succeeds
	// and schedules the restart callback.
	resp, body = env.do(http.MethodPost, "/updates/restart", strings.NewReader(formBody), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Origin":       env.origin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /updates/restart when ready: got %d, want 200 (body=%q)", resp.StatusCode, body)
	}
	var restartResp struct {
		OK         bool `json:"ok"`
		Restarting bool `json:"restarting"`
	}
	if err := json.Unmarshal([]byte(body), &restartResp); err != nil || !restartResp.OK || !restartResp.Restarting {
		t.Fatalf("unexpected restart response: err=%v body=%q", err, body)
	}
	select {
	case gotPath := <-restartedCh:
		if gotPath == "" {
			t.Fatalf("expected non-empty exec path in restart callback")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ScheduleRestart callback")
	}
}
