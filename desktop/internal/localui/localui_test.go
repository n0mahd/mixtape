//go:build unix

package localui

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	sentinelClientToken  = "SENTINEL_CLIENT_TOKEN_NEVER_LEAK_99999"
	sentinelCLIToken     = "SENTINEL_CLI_TOKEN_NEVER_READ_88888"
	sentinelGatewayToken = "SENTINEL_GATEWAY_TOKEN_NEVER_READ_77777"
	sentinelCookieBlob   = "SENTINEL_COOKIE_VALUE_NEVER_READ_66666"
)

type testResp struct {
	StatusCode int
	Header     http.Header
	Body       string
}

func mustWriteFile(t testing.TB, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustSiteSlug(t testing.TB, raw string) artifacts.SiteSlug {
	t.Helper()
	s, err := artifacts.NewSiteSlug(raw)
	if err != nil {
		t.Fatalf("NewSiteSlug(%q): %v", raw, err)
	}
	return s
}

func mustFilePath(t testing.TB, raw string) artifacts.FilePath {
	t.Helper()
	fp, err := artifacts.NewFilePath(raw)
	if err != nil {
		t.Fatalf("NewFilePath(%q): %v", raw, err)
	}
	return fp
}

func closeTestServer(t testing.TB, srv *Server) {
	t.Helper()
	if err := srv.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func setupRichLocalHome(t testing.TB) string {
	t.Helper()
	home := t.TempDir()

	clientTOML := fmt.Sprintf(`# Client config
hub = "https://hub.example.test"
client_id = "0123456789abcdef"
token = %q
machine = "dev-workstation"
adopt = ["~/adopted"]
project_roots = ["~/Projects"]
memory_store = "~/Knowledge"
board_remote_actions = true

[artifacts]
mirror = true
max_mb = 1024
`, sentinelClientToken)
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "client.toml"), []byte(clientTOML), 0o600)

	// Sensitive sibling files that localui must NEVER read.
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "cli.toml"),
		[]byte(fmt.Sprintf("hub = \"https://hub.example.test\"\ntoken = %q\n", sentinelCLIToken)), 0o600)
	mustWriteFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "gateway", "token"),
		[]byte(sentinelGatewayToken), 0o600)
	mustWriteFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "cookies.json"),
		[]byte(fmt.Sprintf(`{"secret":%q}`, sentinelCookieBlob)), 0o600)

	// overrides.toml disabling one hook.
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "overrides.toml"),
		[]byte("hooks_off = [\"guard-rm\"]\n"), 0o600)

	// state.json + last-update.json.
	lastApplied := uint64(42)
	stBytes, err := json.Marshal(LocalState{
		LastApplied: &lastApplied,
		LastProjects: []crypto.ProjectRef{
			{Name: "demo-app", Remote: "https://git.example.test/org/demo-app.git"},
		},
	})
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	mustWriteFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "state.json"), stBytes, 0o600)
	mustWriteFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "last-update.json"),
		[]byte(`{"number":42,"at":1700000000,"summary":["Applied update 42"]}`), 0o600)

	// Synced Knowledge source under ~/.local/share/mixtape/sources/knowledge/.
	knowledge := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	mustWriteFile(t, filepath.Join(knowledge, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "AGENTS.md"),
		[]byte("# Global Instructions\n\nKeep changes focused and link [[architecture-notes]].\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "mixtape", "settings.toml"),
		[]byte("cookies = true\nboard = true\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "mixtape", "artifacts.toml"),
		[]byte("enabled = true\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "mixtape", "dream.toml"),
		[]byte("enabled = true\n\n[scopes]\nmemory = \"suggest\"\ninstructions = \"off\"\nskills = \"off\"\n"), 0o600)

	// Private skill with helper script.
	mustWriteFile(t, filepath.Join(knowledge, "skills", "deploy-app", "SKILL.md"),
		[]byte("---\nname: deploy-app\ndescription: Deploy application safely\n---\n\nSee [[architecture-notes]] before deploying.\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "skills", "deploy-app", "scripts", "check.sh"),
		[]byte("#!/bin/sh\necho deploy-check-ok\n"), 0o700)

	// Public skill under ~/.local/share/mixtape/sources/public-skills/.
	pubDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "public-skills")
	mustWriteFile(t, filepath.Join(pubDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	mustWriteFile(t, filepath.Join(pubDir, "clean-code", "SKILL.md"),
		[]byte("---\nname: clean-code\ndescription: Keep modules small and readable\n---\n\nWrite clear code.\n"), 0o600)

	// Memory note.
	mustWriteFile(t, filepath.Join(knowledge, "memory", "architecture-notes.md"),
		[]byte("---\nname: architecture-notes\ndescription: Core system invariants\ntype: reference\n---\n\nPrefer simple boundaries.\n"), 0o600)

	// Hook.
	mustWriteFile(t, filepath.Join(knowledge, "hooks", "guard-rm", "hook.toml"),
		[]byte("description = \"Warn before recursive deletes\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "hooks", "guard-rm", "run.sh"),
		[]byte("#!/bin/sh\nexit 0\n"), 0o700)

	// MCP servers (local + gateway with secret reference).
	mcpTOML := `version = 1

[servers.filesystem]
description = "Local filesystem helper"
kind = "local"
command = "npx"
args = ["-y", "@example/mcp-fs"]

[servers.search-api]
description = "Remote search gateway"
kind = "remote"
url = "https://mcp.example.test/search"
key = "search_api_key"
`
	mustWriteFile(t, filepath.Join(knowledge, "mcp.toml"), []byte(mcpTOML), 0o600)

	// Discovered project checkout under ~/Projects/demo-app matching state.json:last_projects.
	projDir := filepath.Join(home, "Projects", "demo-app")
	mustWriteFile(t, filepath.Join(projDir, ".git", "config"),
		[]byte("[remote \"origin\"]\n\turl = https://git.example.test/org/demo-app.git\n"), 0o600)
	mustWriteFile(t, filepath.Join(projDir, "AGENTS.md"),
		[]byte("# Demo App Rules\n\nAlways run unit tests.\n"), 0o600)
	mustWriteFile(t, filepath.Join(projDir, ".agents", "skills", "demo-skill", "SKILL.md"),
		[]byte("---\nname: demo-skill\ndescription: Demo repo helper\n---\n\nRun demo checks.\n"), 0o600)

	// Present harness (~/.claude) with one outside skill.
	mustWriteFile(t, filepath.Join(home, ".claude", "settings.json"), []byte("{}\n"), 0o600)
	mustWriteFile(t, filepath.Join(home, ".claude", "skills", "local-scratch", "SKILL.md"),
		[]byte("---\nname: local-scratch\ndescription: Unmanaged scratch skill\n---\n\nScratch.\n"), 0o600)

	// Mirrored artifact under ~/.local/share/mixtape/artifacts/.
	artRoot := filepath.Join(home, ".local", "share", "mixtape", "artifacts")
	mirror, err := store.OpenArtifactMirror(artRoot)
	if err != nil {
		t.Fatalf("open artifact mirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(artRoot); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})
	indexHTML := []byte("<!doctype html><html><head><link rel=\"stylesheet\" href=\"style.css\"></head><body><h1>Demo Artifact v1</h1><div id=\"out\">loading</div><script src=\"app.js\"></script></body></html>\n")
	styleCSS := []byte("body { font-family: sans-serif; color: #17171a; }\n")
	appJS := []byte("document.getElementById('out').textContent = 'sandbox-script-ran';\n")

	putFile := func(fp artifacts.FilePath, data []byte, mime string) artifacts.FileEntry {
		id := artifacts.BlobID(sha256.Sum256(data))
		if pErr := mirror.PutBlob(id, data); pErr != nil {
			t.Fatalf("put blob: %v", pErr)
		}
		return artifacts.FileEntry{Path: fp, Blob: id, Size: uint64(len(data)), MIME: mime}
	}

	slug := mustSiteSlug(t, "quarterly-report")
	v1, _ := artifacts.NewVersionNo(1)
	idxPath := mustFilePath(t, "index.html")
	cssPath := mustFilePath(t, "style.css")
	jsPath := mustFilePath(t, "app.js")
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		At:      1700000100,
		By:      artifacts.OwnerPublisher(),
		Message: "Initial mirrored report",
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			idxPath: putFile(idxPath, indexHTML, "text/html; charset=utf-8"),
			cssPath: putFile(cssPath, styleCSS, "text/css; charset=utf-8"),
			jsPath:  putFile(jsPath, appJS, "text/javascript; charset=utf-8"),
		},
	}
	if _, aErr := mirror.Apply([]store.MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}); aErr != nil {
		t.Fatalf("apply mirror: %v", aErr)
	}
	if eErr := mirror.SetEtag("etag-v1"); eErr != nil {
		t.Fatalf("set etag: %v", eErr)
	}

	return home
}

func doReq(t testing.TB, client *http.Client, method, rawURL string, headers map[string]string, hostOverride string) testResp {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, rawURL, nil)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, rawURL, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if hostOverride != "" {
		req.Host = hostOverride
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, rawURL, err)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			t.Errorf("close body: %v", cErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body %s %s: %v", method, rawURL, err)
	}
	return testResp{
		StatusCode: resp.StatusCode,
		Header:     resp.Header.Clone(),
		Body:       string(body),
	}
}

func TestReadLocalReaderConfigNoTokenLeak(t *testing.T) {
	home := setupRichLocalHome(t)

	cfg, err := ReadLocalReaderConfig(home)
	if err != nil {
		t.Fatalf("ReadLocalReaderConfig failed: %v", err)
	}
	if !cfg.Paired {
		t.Fatal("expected Paired=true")
	}
	if cfg.Hub != "https://hub.example.test" {
		t.Errorf("Hub = %q, want https://hub.example.test", cfg.Hub)
	}
	if cfg.Machine != "dev-workstation" {
		t.Errorf("Machine = %q, want dev-workstation", cfg.Machine)
	}
	if len(cfg.Adopt) != 1 || cfg.Adopt[0] != "~/adopted" {
		t.Errorf("Adopt = %#v, want [~/adopted]", cfg.Adopt)
	}
	if len(cfg.ProjectRoots) != 1 || cfg.ProjectRoots[0] != "~/Projects" {
		t.Errorf("ProjectRoots = %#v, want [~/Projects]", cfg.ProjectRoots)
	}
	if cfg.MemoryStore != "~/Knowledge" {
		t.Errorf("MemoryStore = %q, want ~/Knowledge", cfg.MemoryStore)
	}
	if !cfg.Artifacts.Mirror || cfg.Artifacts.MaxMB != 1024 {
		t.Errorf("Artifacts = %#v, want {Mirror:true MaxMB:1024}", cfg.Artifacts)
	}
	if !cfg.BoardRemoteActions {
		t.Error("expected BoardRemoteActions=true")
	}

	dumped := fmt.Sprintf("%+v %#v", cfg, cfg)
	for _, secret := range []string{sentinelClientToken, sentinelCLIToken, sentinelGatewayToken, sentinelCookieBlob, "0123456789abcdef"} {
		if strings.Contains(dumped, secret) {
			t.Fatalf("LocalReaderConfig leaked sensitive string %q", secret)
		}
	}

	// Symlinked client.toml must be refused.
	symHome := t.TempDir()
	outside := filepath.Join(t.TempDir(), "real.toml")
	mustWriteFile(t, outside, []byte("hub = \"https://evil.test\"\n"), 0o600)
	if mkErr := os.MkdirAll(filepath.Join(symHome, ".config", "mixtape"), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if symErr := os.Symlink(outside, filepath.Join(symHome, ".config", "mixtape", "client.toml")); symErr != nil {
		t.Fatal(symErr)
	}
	if _, readErr := ReadLocalReaderConfig(symHome); readErr == nil || !errors.Is(readErr, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked client.toml, got %v", readErr)
	}
}

func TestSecurityWallsHostMethodSecretCookiesAndCSP(t *testing.T) {
	home := setupRichLocalHome(t)
	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer closeTestServer(t, srv)

	// Verify origins & capability bases pass policy validators and are distinct.
	if _, vErr := policy.ValidateLocalOrigin(srv.LocalOrigin()); vErr != nil {
		t.Fatalf("LocalOrigin invalid: %v", vErr)
	}
	if _, vErr := policy.ValidateLocalOrigin(srv.ArtifactOrigin()); vErr != nil {
		t.Fatalf("ArtifactOrigin invalid: %v", vErr)
	}
	if srv.LocalOrigin() == srv.ArtifactOrigin() {
		t.Fatal("LocalOrigin and ArtifactOrigin must be distinct")
	}
	if _, vErr := policy.ValidateLocalBase(srv.LocalBase()); vErr != nil {
		t.Fatalf("LocalBase invalid: %v", vErr)
	}
	if _, vErr := policy.ValidateLocalBase(srv.ArtifactBase()); vErr != nil {
		t.Fatalf("ArtifactBase invalid: %v", vErr)
	}
	if srv.LocalBase() == srv.ArtifactBase() {
		t.Fatal("LocalBase and ArtifactBase must be distinct")
	}

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. 421 Host mismatch on BOTH listeners.
	for _, target := range []string{
		srv.LocalOrigin() + srv.LocalBase() + "/",
		srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/",
	} {
		resp := doReq(t, client, http.MethodGet, target, nil, "evil.example:9999")
		if resp.StatusCode != http.StatusMisdirectedRequest {
			t.Errorf("GET %s with bad Host = %d, want 421", target, resp.StatusCode)
		}
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("unexpected Set-Cookie on 421 for %s", target)
		}
	}

	// 2. 405 Method Not Allowed with Allow: GET, HEAD on BOTH listeners.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for _, target := range []string{
			srv.LocalOrigin() + srv.LocalBase() + "/skills",
			srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/",
		} {
			resp := doReq(t, client, method, target, nil, "")
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("%s %s = %d, want 405", method, target, resp.StatusCode)
			}
			if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
				t.Errorf("%s %s Allow = %q, want GET, HEAD", method, target, got)
			}
		}
	}

	// 3. 404 on bad/missing/wrong/traversal capability base on BOTH listeners.
	wrongBase := "/" + strings.Repeat("a", 64)
	if wrongBase == srv.LocalBase() || wrongBase == srv.ArtifactBase() {
		wrongBase = "/" + strings.Repeat("b", 64)
	}
	badURLs := []string{
		srv.LocalOrigin() + "/",
		srv.LocalOrigin() + "/skills",
		srv.LocalOrigin() + wrongBase + "/",
		srv.LocalOrigin() + srv.LocalBase() + "extra/",
		srv.LocalOrigin() + srv.LocalBase() + "//skills",
		srv.LocalOrigin() + srv.LocalBase() + "//",
		srv.LocalOrigin() + srv.LocalBase() + "/%2e%2e/skills",
		srv.LocalOrigin() + srv.LocalBase() + "/%252e%252e/skills",
		srv.LocalOrigin() + srv.LocalBase() + "/%25252e%25252e/skills",
		srv.LocalOrigin() + srv.LocalBase() + "/%25ZZ/skills",
		srv.ArtifactOrigin() + "/",
		srv.ArtifactOrigin() + "/a/quarterly-report/v/1/",
		srv.ArtifactOrigin() + wrongBase + "/a/quarterly-report/v/1/",
		srv.ArtifactOrigin() + srv.LocalBase() + "/a/quarterly-report/v/1/",
		srv.ArtifactOrigin() + srv.ArtifactBase() + "//a/quarterly-report/v/1/",
		srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/%2e%2e/secret",
		srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/%252f%252f/secret",
	}
	for _, u := range badURLs {
		resp := doReq(t, client, http.MethodGet, u, nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", u, resp.StatusCode)
		}
		if strings.Contains(resp.Body, srv.LocalBase()) || strings.Contains(resp.Body, srv.ArtifactBase()) {
			t.Errorf("404 body leaked capability base for %s", u)
		}
	}

	// 4. Zero Set-Cookie & incoming Cookie ignored + strict headers & CSP on LocalOrigin.
	cookieHeaders := map[string]string{
		"Cookie":          "mixtape_session=forged; theme=dark",
		"Accept-Encoding": "gzip, br",
		"User-Agent":      policy.BaseUserAgent,
	}
	localRoutes := []string{
		"/",
		"/skills",
		"/skills/private/deploy-app",
		"/skills/private/deploy-app/files/scripts/check.sh",
		"/skills/public/clean-code",
		"/skills/demo-app/demo-skill",
		"/instructions",
		"/instructions/global/AGENTS.md",
		"/instructions/demo-app/AGENTS.md",
		"/memory",
		"/memory/architecture-notes",
		"/hooks",
		"/mcp",
		"/artifacts",
		"/_desktop/this-machine",
	}
	for _, route := range localRoutes {
		resp := doReq(t, client, http.MethodGet, srv.LocalURL(route), cookieHeaders, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", route, resp.StatusCode)
		}
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("GET %s emitted Set-Cookie", route)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s X-Content-Type-Options = %q", route, got)
		}
		if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("GET %s Referrer-Policy = %q", route, got)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, want no-store", route, got)
		}
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("GET %s X-Frame-Options = %q", route, got)
		}
		if got := resp.Header.Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
			t.Errorf("GET %s COOP = %q", route, got)
		}
		if got := resp.Header.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
			t.Errorf("GET %s CORP = %q", route, got)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "form-action 'self'") {
			t.Errorf("GET %s CSP = %q, want frame-src 'none', frame-ancestors 'none', and form-action 'self'", route, csp)
		}
		if strings.Contains(csp, "form-action 'none'") {
			t.Errorf("GET %s CSP must allow same-origin GET forms (form-action 'self'): %q", route, csp)
		}
		for _, secret := range []string{sentinelClientToken, sentinelCLIToken, sentinelGatewayToken, sentinelCookieBlob} {
			if strings.Contains(resp.Body, secret) {
				t.Fatalf("GET %s leaked secret sentinel %q", route, secret)
			}
		}
		hResp := doReq(t, client, http.MethodHead, srv.LocalURL(route), cookieHeaders, "")
		if hResp.StatusCode != http.StatusOK || hResp.Body != "" {
			t.Errorf("HEAD %s = %d (body len %d), want 200 empty", route, hResp.StatusCode, len(hResp.Body))
		}
	}

	// Verify MCP page renders calm "Encrypted on Hub" and ZERO red "Not set".
	mcpResp := doReq(t, client, http.MethodGet, srv.LocalURL("/mcp"), nil, "")
	if !strings.Contains(mcpResp.Body, "Encrypted on Hub") {
		t.Error("MCP page missing calm 'Encrypted on Hub' label")
	}
	if strings.Contains(mcpResp.Body, `title="Not set"`) || strings.Contains(mcpResp.Body, `aria-label="Not set"`) {
		t.Error("MCP page must NEVER show red 'Not set' in LocalMode")
	}

	// Verify 404 page under valid LocalBase renders not_found.html cleanly.
	nfResp := doReq(t, client, http.MethodGet, srv.LocalURL("/does-not-exist"), nil, "")
	if nfResp.StatusCode != http.StatusNotFound || !strings.Contains(nfResp.Body, "Not in the mixtape.") {
		t.Errorf("unknown local route = %d, body contains not_found=%v", nfResp.StatusCode, strings.Contains(nfResp.Body, "Not in the mixtape."))
	}

	// 5. Versioned static assets: immutable + raw uncompressed bytes on loopback.
	cssAsset := webviews.LookupAsset("mixtape.css")
	if cssAsset == nil {
		t.Fatal("mixtape.css asset missing")
	}
	cssURL := srv.LocalURL(cssAsset.URL)
	cssResp := doReq(t, client, http.MethodGet, cssURL, map[string]string{"Accept-Encoding": "gzip, br"}, "")
	if cssResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", cssURL, cssResp.StatusCode)
	}
	if got := cssResp.Header.Get("Cache-Control"); got != webviews.CacheImmutable {
		t.Errorf("static Cache-Control = %q, want %q", got, webviews.CacheImmutable)
	}
	if got := cssResp.Header.Get("Content-Encoding"); got != "" {
		t.Errorf("static loopback Content-Encoding = %q, want empty (raw uncompressed)", got)
	}
	if len(cssResp.Body) != len(cssAsset.Raw) {
		t.Errorf("static body len = %d, want %d", len(cssResp.Body), len(cssAsset.Raw))
	}
	fontURL := srv.LocalURL("/static/" + cssAsset.Version + "/fonts/inter.woff2")
	fontResp := doReq(t, client, http.MethodGet, fontURL, nil, "")
	if fontResp.StatusCode != http.StatusOK || fontResp.Header.Get("Cache-Control") != webviews.CacheImmutable {
		t.Errorf("font GET = %d cc=%q, want 200 immutable", fontResp.StatusCode, fontResp.Header.Get("Cache-Control"))
	}

	// 6. Artifact detail page relaxes ONLY frame-src to ArtifactOrigin, and iframe points to ArtifactOrigin+ArtifactBase.
	artResp := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report"), nil, "")
	if artResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /artifacts/quarterly-report = %d, want 200", artResp.StatusCode)
	}
	artCSP := artResp.Header.Get("Content-Security-Policy")
	wantFrameSrc := "frame-src " + srv.ArtifactOrigin() + ";"
	if !strings.Contains(artCSP, wantFrameSrc) {
		t.Errorf("artifact detail CSP = %q, want %q", artCSP, wantFrameSrc)
	}
	if !strings.Contains(artCSP, "frame-ancestors 'none'") || !strings.Contains(artCSP, "form-action 'self'") {
		t.Errorf("artifact detail CSP missing frame-ancestors 'none' or form-action 'self': %q", artCSP)
	}
	wantIframeSrc := srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/"
	if !strings.Contains(artResp.Body, `src="`+wantIframeSrc+`"`) {
		t.Errorf("artifact detail HTML missing iframe src %q", wantIframeSrc)
	}
	parsedFrame, parseErr := url.Parse(wantIframeSrc)
	if parseErr != nil || !policy.OnArtifact(parsedFrame, srv.ArtifactOrigin(), srv.ArtifactBase()) {
		t.Fatalf("iframe src %q failed policy.OnArtifact", wantIframeSrc)
	}

	// 7. ArtifactOrigin serves manifest-backed blobs with strict sandbox CSP (NO allow-same-origin).
	aResp := doReq(t, client, http.MethodGet, wantIframeSrc, cookieHeaders, "")
	if aResp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", wantIframeSrc, aResp.StatusCode)
	}
	if !strings.Contains(aResp.Body, "Demo Artifact v1") {
		t.Errorf("ArtifactOrigin index body unexpected: %q", aResp.Body)
	}
	if ct := aResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("ArtifactOrigin index Content-Type = %q", ct)
	}
	aCSP := aResp.Header.Get("Content-Security-Policy")
	wantArtCSP := "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors " + srv.LocalOrigin()
	if aCSP != wantArtCSP {
		t.Errorf("ArtifactOrigin CSP = %q, want %q", aCSP, wantArtCSP)
	}
	if strings.Contains(aCSP, "allow-same-origin") {
		t.Fatalf("ArtifactOrigin CSP MUST NEVER contain allow-same-origin: %q", aCSP)
	}
	if got := aResp.Header.Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
		t.Errorf("ArtifactOrigin CORP = %q, want cross-origin", got)
	}
	if len(aResp.Header.Values("Set-Cookie")) != 0 {
		t.Error("ArtifactOrigin emitted Set-Cookie")
	}

	// Subresource JS file served with manifest MIME type; unmanifested file returns 404.
	jsResp := doReq(t, client, http.MethodGet, wantIframeSrc+"app.js", nil, "")
	if jsResp.StatusCode != http.StatusOK || !strings.Contains(jsResp.Body, "sandbox-script-ran") {
		t.Fatalf("ArtifactOrigin app.js = %d body=%q", jsResp.StatusCode, jsResp.Body)
	}
	if ct := jsResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("ArtifactOrigin app.js Content-Type = %q", ct)
	}
	metaResp := doReq(t, client, http.MethodGet, wantIframeSrc+".meta.json", nil, "")
	if metaResp.StatusCode != http.StatusNotFound {
		t.Errorf("ArtifactOrigin .meta.json = %d, want 404", metaResp.StatusCode)
	}

	// Versioned path route /artifacts/<slug>/v/1 also works.
	vResp := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report/v/1"), nil, "")
	if vResp.StatusCode != http.StatusOK {
		t.Errorf("GET /artifacts/quarterly-report/v/1 = %d, want 200", vResp.StatusCode)
	}
}

func TestSymlinkRefusalSourcesAndArtifacts(t *testing.T) {
	home := t.TempDir()
	outsideDir := t.TempDir()

	// Outside knowledge dir with sentinel skill that must NEVER be loaded through a symlink.
	const outsideSentinel = "OUTSIDE_SYMLINK_SECRET_SKILL_TEXT"
	mustWriteFile(t, filepath.Join(outsideDir, "skills", "escaped", "SKILL.md"),
		[]byte("---\nname: escaped\ndescription: "+outsideSentinel+"\n---\n\n"+outsideSentinel+"\n"), 0o600)

	sourcesDir := filepath.Join(home, ".local", "share", "mixtape", "sources")
	if err := os.MkdirAll(sourcesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(sourcesDir, "knowledge")); err != nil {
		t.Fatal(err)
	}

	// Mirrored artifact whose blob file is replaced with a symlink to an outside secret file.
	outsideBlob := filepath.Join(outsideDir, "secret.txt")
	mustWriteFile(t, outsideBlob, []byte("OUTSIDE_BLOB_SECRET"), 0o600)

	artRoot := filepath.Join(home, ".local", "share", "mixtape", "artifacts")
	mirror, err := store.OpenArtifactMirror(artRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(artRoot); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})
	origBytes := []byte("OUTSIDE_BLOB_SECRET")
	blobID := artifacts.BlobID(sha256.Sum256(origBytes))
	if putErr := mirror.PutBlob(blobID, origBytes); putErr != nil {
		t.Fatal(putErr)
	}
	slug := mustSiteSlug(t, "sym-test")
	v1, _ := artifacts.NewVersionNo(1)
	idxPath := mustFilePath(t, "index.html")
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		At:      1700000100,
		By:      artifacts.OwnerPublisher(),
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			idxPath: {Path: idxPath, Blob: blobID, Size: uint64(len(origBytes)), MIME: "text/html"},
		},
	}
	if _, appErr := mirror.Apply([]store.MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}); appErr != nil {
		t.Fatal(appErr)
	}

	// Replace the blob inside .blobs/<2hex>/<64hex> with a symlink to outsideBlob.
	blobPath := filepath.Join(artRoot, ".blobs", blobID.Hex()[:2], blobID.Hex())
	if chErr := os.Chmod(blobPath, 0o600); chErr != nil {
		t.Fatal(chErr)
	}
	if rmErr := os.Remove(blobPath); rmErr != nil {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(outsideBlob, blobPath); symErr != nil {
		t.Fatal(symErr)
	}

	srv, err := New(Config{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	skillsResp := doReq(t, client, http.MethodGet, srv.LocalURL("/skills"), nil, "")
	if strings.Contains(skillsResp.Body, outsideSentinel) {
		t.Fatal("symlinked sources/knowledge was followed!")
	}
	homeResp := doReq(t, client, http.MethodGet, srv.LocalURL("/"), nil, "")
	if !strings.Contains(homeResp.Body, "refused symlink") {
		t.Error("expected Home page to record refused symlink problem")
	}

	// ArtifactOrigin must refuse symlinked blob with 404.
	artURL := srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/sym-test/v/1/"
	resp := doReq(t, client, http.MethodGet, artURL, nil, "")
	if resp.StatusCode != http.StatusNotFound || strings.Contains(resp.Body, "OUTSIDE_BLOB_SECRET") {
		t.Fatalf("symlinked artifact blob returned status=%d body=%q, want 404", resp.StatusCode, resp.Body)
	}
}

func TestLazyArtifactMirrorDoesNotCreateDirs(t *testing.T) {
	home := t.TempDir()
	srv, err := New(Config{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	for _, route := range []string{"/", "/skills", "/instructions", "/memory", "/hooks", "/mcp", "/artifacts", "/_desktop/this-machine"} {
		resp := doReq(t, client, http.MethodGet, srv.LocalURL(route), nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unpaired GET %s = %d, want 200", route, resp.StatusCode)
		}
	}
	if _, statErr := os.Lstat(filepath.Join(home, ".local", "share", "mixtape", "artifacts")); !os.IsNotExist(statErr) {
		t.Fatalf("read-only localui must never create artifacts directory on disk (stat err=%v)", statErr)
	}
}

func TestSSEPushAndCleanShutdownNoLeak(t *testing.T) {
	home := setupRichLocalHome(t)
	beforeGoroutines := runtime.NumGoroutine()

	srv, err := New(Config{
		Home:          home,
		WatchInterval: 40 * time.Millisecond,
		InitialOnline: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.LocalURL("/ui/events"), nil)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			t.Logf("close SSE body: %v", cErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("SSE Content-Type = %q", ct)
	}

	lines := make(chan string, 32)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	waitEvent := func(wantData string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		var gotEvent string
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("SSE stream closed before %q", wantData)
				}
				if strings.HasPrefix(line, "event: ") {
					gotEvent = strings.TrimPrefix(line, "event: ")
				} else if strings.HasPrefix(line, "data: ") {
					gotData := strings.TrimPrefix(line, "data: ")
					if gotEvent == "state" && gotData == wantData {
						return
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE data %q", wantData)
			}
		}
	}

	// 1. Initial frame.
	waitEvent(`{"gen": 1}`)

	// 2. NotifySynced() bumps gen -> 2.
	srv.NotifySynced()
	waitEvent(`{"gen": 2}`)

	// 3. SetHubOnline() bumps gen -> 3 and updates rendered status pill.
	srv.SetHubOnline(true, "Serving locally · Hub reachable")
	waitEvent(`{"gen": 3}`)
	homeResp := doReq(t, httpClient, http.MethodGet, srv.LocalURL("/"), nil, "")
	if !strings.Contains(homeResp.Body, "Local · Online") {
		t.Error("expected Local · Online after SetHubOnline(true)")
	}

	// 4. Filesystem change to state.json triggers background stat watcher bump -> 4.
	time.Sleep(60 * time.Millisecond)
	mustWriteFile(t, filepath.Join(home, ".local", "state", "mixtape-client", "state.json"),
		[]byte(`{"last_applied":43}`), 0o600)
	waitEvent(`{"gen": 4}`)

	// 5. Close() must cleanly unblock the active SSE stream without waiting for reqCancel.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- srv.Close()
	}()
	select {
	case cErr := <-closeDone:
		if cErr != nil {
			t.Fatalf("Close returned error: %v", cErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung with active SSE subscriber")
	}

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE reader did not unblock after Close()")
	}

	httpClient.CloseIdleConnections()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= beforeGoroutines+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > beforeGoroutines+4 {
		t.Errorf("possible goroutine leak: before=%d after=%d", beforeGoroutines, after)
	}
}

func TestWarmRenderLatency(t *testing.T) {
	home := setupRichLocalHome(t)
	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	for _, route := range []string{"/", "/skills", "/mcp"} {
		resp := doReq(t, client, http.MethodGet, srv.LocalURL(route), nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("warm-up %s = %d", route, resp.StatusCode)
		}
	}

	beforeSnap := srv.cache.Get()
	if beforeSnap == nil {
		t.Fatal("expected non-nil cached snapshot after warm-up")
	}

	const iters = 10
	start := time.Now()
	for range iters {
		resp := doReq(t, client, http.MethodGet, srv.LocalURL("/skills"), nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("warm GET /skills = %d", resp.StatusCode)
		}
	}
	avg := time.Since(start) / iters
	t.Logf("warm /skills average render+HTTP latency: %v", avg)

	afterSnap := srv.cache.Get()
	if afterSnap != beforeSnap {
		t.Fatalf("expected warm /skills requests to reuse cached snapshot without reloading from disk")
	}
	if avg > 500*time.Millisecond {
		t.Errorf("warm render latency too high even under -race load: %v", avg)
	}
}

func BenchmarkWarmRender(b *testing.B) {
	home := setupRichLocalHome(b)
	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		b.Fatal(err)
	}
	defer closeTestServer(b, srv)

	client := &http.Client{}
	for _, route := range []string{"/", "/skills", "/mcp"} {
		resp := doReq(b, client, http.MethodGet, srv.LocalURL(route), nil, "")
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("warm-up %s = %d", route, resp.StatusCode)
		}
	}

	url := srv.LocalURL("/skills")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		resp := doReq(b, client, http.MethodGet, url, nil, "")
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("warm GET /skills = %d", resp.StatusCode)
		}
	}
}

func TestParseClientConfigAllowlistedEdgeCases(t *testing.T) {
	home := t.TempDir()
	rawTOML := `# Leading comment
hub = 'https://hub.example.test///' # trailing slashes & inline comment
machine = "my \"quoted\" #machine"
token = """
hub = "https://poison.example.test"
` + sentinelClientToken + `
"""
adopt = [
  "~/first", # inline comment
  '~/second',
  "~/third,with,comma",
]
project_roots = [
  "~/Work",
  '~/OSS',
]
memory_store = ~/UnquotedKnowledge
board_remote_actions = true
ignored_array = [
  "hub = 'https://ignored.test'",
]

["artifacts"]
mirror = false
max_mb = 4_096
`
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "client.toml"), []byte(rawTOML), 0o600)

	cfg, err := ReadLocalReaderConfig(home)
	if err != nil {
		t.Fatalf("ReadLocalReaderConfig failed: %v", err)
	}
	if !cfg.Paired {
		t.Fatal("expected Paired=true")
	}
	if cfg.Hub != "https://hub.example.test" {
		t.Errorf("Hub = %q, want https://hub.example.test", cfg.Hub)
	}
	if cfg.Machine != `my "quoted" #machine` {
		t.Errorf("Machine = %q, want %q", cfg.Machine, `my "quoted" #machine`)
	}
	wantAdopt := []string{"~/first", "~/second", "~/third,with,comma"}
	if fmt.Sprintf("%#v", cfg.Adopt) != fmt.Sprintf("%#v", wantAdopt) {
		t.Errorf("Adopt = %#v, want %#v", cfg.Adopt, wantAdopt)
	}
	wantRoots := []string{"~/Work", "~/OSS"}
	if fmt.Sprintf("%#v", cfg.ProjectRoots) != fmt.Sprintf("%#v", wantRoots) {
		t.Errorf("ProjectRoots = %#v, want %#v", cfg.ProjectRoots, wantRoots)
	}
	if cfg.MemoryStore != "~/UnquotedKnowledge" {
		t.Errorf("MemoryStore = %q, want ~/UnquotedKnowledge", cfg.MemoryStore)
	}
	if !cfg.BoardRemoteActions {
		t.Error("expected BoardRemoteActions=true")
	}
	if cfg.Artifacts.Mirror {
		t.Error("expected Artifacts.Mirror=false")
	}
	if cfg.Artifacts.MaxMB != 4096 {
		t.Errorf("Artifacts.MaxMB = %d, want 4096", cfg.Artifacts.MaxMB)
	}
	if strings.Contains(fmt.Sprintf("%#v", cfg), sentinelClientToken) {
		t.Fatal("sentinel token leaked into parsed config")
	}
}

func TestLocalUIPreservesActiveArtifactStagingDir(t *testing.T) {
	home := setupRichLocalHome(t)
	stagingDir := filepath.Join(home, ".local", "share", "mixtape", "artifacts", "quarterly-report", ".v1.tmp.12345")
	markerPath := filepath.Join(stagingDir, "staging-marker.txt")
	mustWriteFile(t, markerPath, []byte("active-sync"), 0o600)

	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	for _, u := range []string{
		srv.LocalURL("/artifacts"),
		srv.LocalURL("/artifacts/quarterly-report"),
		srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/",
	} {
		resp := doReq(t, client, http.MethodGet, u, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", u, resp.StatusCode)
		}
	}

	got, err := safefs.ReadBoundedRegular(markerPath, 1024)
	if err != nil {
		t.Fatalf("active staging dir was removed or damaged by localui: %v", err)
	}
	if string(got) != "active-sync" {
		t.Fatalf("staging marker = %q, want active-sync", string(got))
	}
}

func TestArtifactOriginRedirectAndSecFetchDest(t *testing.T) {
	home := t.TempDir()
	artRoot := filepath.Join(home, ".local", "share", "mixtape", "artifacts")
	mirror, err := store.OpenArtifactMirror(artRoot)
	if err != nil {
		t.Fatalf("open artifact mirror: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(artRoot); rmErr != nil && !os.IsNotExist(rmErr) {
			t.Errorf("cleanup mirror: %v", rmErr)
		}
	})

	putFile := func(fp artifacts.FilePath, data []byte, mime string) artifacts.FileEntry {
		id := artifacts.BlobID(sha256.Sum256(data))
		if pErr := mirror.PutBlob(id, data); pErr != nil {
			t.Fatalf("put blob: %v", pErr)
		}
		return artifacts.FileEntry{Path: fp, Blob: id, Size: uint64(len(data)), MIME: mime}
	}

	slug := mustSiteSlug(t, "docs-site")
	v1, _ := artifacts.NewVersionNo(1)
	rootIdx := mustFilePath(t, "index.html")
	docsIdx := mustFilePath(t, "docs/index.html")
	docsCSS := mustFilePath(t, "docs/sub.css")
	extPat, err := artifacts.NewPattern("/ext")
	if err != nil {
		t.Fatalf("NewPattern: %v", err)
	}
	manifest := &artifacts.VersionManifest{
		Site:    slug,
		Version: v1,
		At:      1700000100,
		By:      artifacts.OwnerPublisher(),
		Config: artifacts.SiteConfig{
			Redirects: []artifacts.Redirect{
				{From: extPat, To: "https://evil.example/escape", Status: 302},
			},
		},
		Files: map[artifacts.FilePath]artifacts.FileEntry{
			rootIdx: putFile(rootIdx, []byte("<h1>Root</h1>\n"), "text/html; charset=utf-8"),
			docsIdx: putFile(docsIdx, []byte(`<link rel="stylesheet" href="sub.css"><h1>Docs</h1>`), "text/html; charset=utf-8"),
			docsCSS: putFile(docsCSS, []byte("h1 { color: teal; }\n"), "text/css; charset=utf-8"),
		},
	}
	if _, appErr := mirror.Apply([]store.MirrorWant{{Slug: slug, Live: manifest, KeepLive: true}}); appErr != nil {
		t.Fatalf("apply mirror: %v", appErr)
	}

	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestServer(t, srv)

	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	basePrefix := srv.ArtifactBase() + "/a/docs-site/v/1"
	// 1. /docs redirects to same-origin relative /<ArtifactBase>/a/docs-site/v/1/docs/
	redirResp := doReq(t, noFollow, http.MethodGet, srv.ArtifactOrigin()+basePrefix+"/docs", nil, "")
	if redirResp.StatusCode < 300 || redirResp.StatusCode > 399 {
		t.Fatalf("GET /docs status = %d, want 3xx redirect", redirResp.StatusCode)
	}
	wantLoc := basePrefix + "/docs/"
	if got := redirResp.Header.Get("Location"); got != wantLoc {
		t.Fatalf("GET /docs Location = %q, want %q", got, wantLoc)
	}

	// 2. Following the redirect resolves docs/index.html and relative asset docs/sub.css cleanly.
	docsURL := srv.ArtifactOrigin() + wantLoc
	docsResp := doReq(t, noFollow, http.MethodGet, docsURL, nil, "")
	if docsResp.StatusCode != http.StatusOK || !strings.Contains(docsResp.Body, "<h1>Docs</h1>") {
		t.Fatalf("GET %s = %d body=%q", docsURL, docsResp.StatusCode, docsResp.Body)
	}
	baseParsed, err := url.Parse(docsURL)
	if err != nil {
		t.Fatal(err)
	}
	assetURL, err := baseParsed.Parse("sub.css")
	if err != nil {
		t.Fatal(err)
	}
	cssResp := doReq(t, noFollow, http.MethodGet, assetURL.String(), nil, "")
	if cssResp.StatusCode != http.StatusOK || !strings.Contains(cssResp.Body, "color: teal") {
		t.Fatalf("GET %s = %d body=%q", assetURL, cssResp.StatusCode, cssResp.Body)
	}

	// 3. External redirect rule is refused with 404.
	extResp := doReq(t, noFollow, http.MethodGet, srv.ArtifactOrigin()+basePrefix+"/ext", nil, "")
	if extResp.StatusCode != http.StatusNotFound {
		t.Fatalf("external redirect /ext status = %d, want 404", extResp.StatusCode)
	}
	if loc := extResp.Header.Get("Location"); loc != "" {
		t.Fatalf("external redirect /ext emitted Location %q", loc)
	}

	// 4. Sec-Fetch-Dest takes priority over Accept in artifactWantsHTML.
	if artifactWantsHTML(http.Header{"Sec-Fetch-Dest": {"script"}, "Accept": {"text/html, */*"}}) {
		t.Error("expected Sec-Fetch-Dest: script to override Accept: text/html")
	}
	if !artifactWantsHTML(http.Header{"Sec-Fetch-Dest": {"iframe"}, "Accept": {"*/*"}}) {
		t.Error("expected Sec-Fetch-Dest: iframe to want HTML")
	}
	if !artifactWantsHTML(http.Header{"Accept": {"text/html"}}) {
		t.Error("expected Accept: text/html without Sec-Fetch-Dest to want HTML")
	}
}

func TestLocalUIAgentsReadOnlyOfflineAndGroupedScopes(t *testing.T) {
	home := setupRichLocalHome(t)
	wsDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge", "workspaces", "openbot-ops")
	mustWriteFile(t, filepath.Join(wsDir, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"OpenBot · Ops\"\nmachine = \"dev-workstation\"\nendpoint = \"https://openbot.example.test/mcp\"\nsecret_key = \"openbot-ops-key\"\n",
	), 0o600)
	mustWriteFile(t, filepath.Join(wsDir, "INSTRUCTIONS.md"), []byte("# Ops Rules\n\nStay calm.\n<script>alert(1)</script>\n"), 0o600)
	mustWriteFile(t, filepath.Join(wsDir, "SOUL.md"), []byte("# Soul\n\nHelpful and exact.\n"), 0o600)
	mustWriteFile(t, filepath.Join(wsDir, "memory", "oncall.md"), []byte("# On-call\n\nPage on Sev-1.\n"), 0o600)

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}

	// 1. /agents renders backed-up workspaces read-only with strict CSP and zero cookies.
	resp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents"), nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents = %d body=%s", resp.StatusCode, resp.Body)
	}
	if got := resp.Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("GET /agents emitted Set-Cookie: %q", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("GET /agents weak CSP: %q", csp)
	}
	for _, want := range []string{
		"OpenBot · Ops",
		"Backup (read-only)",
		"Local offline view (read-only)",
		srv.LocalBase() + "/agents/openbot-ops",
	} {
		if !strings.Contains(resp.Body, want) {
			t.Fatalf("GET /agents missing %q", want)
		}
	}
	if strings.Contains(resp.Body, `action="/agents/connect"`) {
		t.Fatalf("GET /agents in localui must not render write form")
	}
	if strings.Contains(resp.Body, `class="nav-badge`) {
		t.Fatalf("GET /agents in localui must not render a .nav-badge pill on the Agents rail item")
	}

	// 2. /agents/openbot-ops renders tabbed read-only inspector, metadata, file list, and sanitized Markdown preview.
	detail := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops"), nil, "")
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-ops = %d", detail.StatusCode)
	}
	for _, want := range []string{"OpenBot · Ops", "Synced backup (read-only)", "Stay calm.", "SOUL.md", "memory/oncall.md", `role="tablist"`, "Manage on Hub"} {
		if !strings.Contains(strings.ReplaceAll(detail.Body, "<wbr>", ""), want) {
			t.Fatalf("GET /agents/openbot-ops missing %q", want)
		}
	}
	if strings.Contains(detail.Body, "<script>alert(1)") {
		t.Fatalf("GET /agents/openbot-ops failed to sanitize Markdown")
	}
	if strings.Contains(detail.Body, `data-migrate-modal`) || strings.Contains(detail.Body, `action="/agents/openbot-ops/migrate"`) {
		t.Fatalf("localui /agents/openbot-ops must not render Hub-only migration modal or write form")
	}

	// 2b. Tabbed ?tab=memory|skills|routines|mcp|files render read-only with strict CSP & zero cookies.
	for _, tab := range []string{"identity", "memory", "skills", "routines", "mcp", "files"} {
		tabResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?tab="+tab), nil, "")
		if tabResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /agents/openbot-ops?tab=%s = %d", tab, tabResp.StatusCode)
		}
		if got := tabResp.Header.Get("Set-Cookie"); got != "" {
			t.Fatalf("GET /agents/openbot-ops?tab=%s emitted Set-Cookie: %q", tab, got)
		}
		if csp := tabResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
			t.Fatalf("GET /agents/openbot-ops?tab=%s weak CSP: %q", tab, csp)
		}
	}
	memTab := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?tab=memory"), nil, "")
	if !strings.Contains(memTab.Body, "Page on Sev-1.") {
		t.Fatalf("GET /agents/openbot-ops?tab=memory missing memory snippet")
	}

	// 2c. localui strictly refuses POST on Phase 2 agent mutations.
	for _, postPath := range []string{
		"/agents/import-discovered",
		"/agents/signin/probe",
		"/agents/signin/import",
		"/agents/openbot-ops/migrate",
		"/agents/openbot-ops/migrate/preview",
		"/agents/openbot-ops/migrate/undo",
	} {
		pResp := doReq(t, client, http.MethodPost, srv.LocalURL(postPath), nil, "")
		if pResp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s in localui = %d, want 405", postPath, pResp.StatusCode)
		}
	}

	// 3. ?file=SOUL.md renders SOUL.md; traversal/workspace.toml returns 400.
	soul := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?file=SOUL.md"), nil, "")
	if soul.StatusCode != http.StatusOK || !strings.Contains(soul.Body, "Helpful and exact.") {
		t.Fatalf("GET /agents/openbot-ops?file=SOUL.md = %d", soul.StatusCode)
	}
	for _, bad := range []string{"../AGENTS.md", "workspace.toml", ".hidden.md"} {
		badResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?file="+url.QueryEscape(bad)), nil, "")
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET /agents/openbot-ops?file=%s = %d, want 400", bad, badResp.StatusCode)
		}
	}

	// 3b. Symlinked workspace file must be strictly refused and never leak outside file content.
	outsideSecret := filepath.Join(t.TempDir(), "outside-agent-secret.md")
	mustWriteFile(t, outsideSecret, []byte("OUTSIDE_AGENT_SYMLINK_SECRET"), 0o600)
	symFile := filepath.Join(wsDir, "LEAK.md")
	if symErr := os.Symlink(outsideSecret, symFile); symErr != nil {
		t.Fatalf("symlink workspace file: %v", symErr)
	}
	srv.NotifySynced()
	symResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?file=LEAK.md"), nil, "")
	if symResp.StatusCode == http.StatusOK || strings.Contains(symResp.Body, "OUTSIDE_AGENT_SYMLINK_SECRET") {
		t.Fatalf("symlinked workspace file in localui leaked: status=%d", symResp.StatusCode)
	}
	if rmErr := os.Remove(symFile); rmErr != nil {
		t.Fatalf("remove symlink: %v", rmErr)
	}
	srv.NotifySynced()

	// 4. Grouped scope picker & ?scope=agent:openbot-ops on /instructions and /memory.
	inst := doReq(t, client, http.MethodGet, srv.LocalURL("/instructions?scope=agent:openbot-ops"), nil, "")
	if inst.StatusCode != http.StatusOK {
		t.Fatalf("GET /instructions?scope=agent:openbot-ops = %d", inst.StatusCode)
	}
	for _, want := range []string{`<optgroup label="Agents">`, "Synced backup (read-only)", "Stay calm.", srv.LocalBase() + "/agents/openbot-ops"} {
		if !strings.Contains(inst.Body, want) {
			t.Fatalf("localui /instructions?scope=agent:openbot-ops missing %q", want)
		}
	}

	mem := doReq(t, client, http.MethodGet, srv.LocalURL("/memory?scope=agent:openbot-ops"), nil, "")
	if mem.StatusCode != http.StatusOK {
		t.Fatalf("GET /memory?scope=agent:openbot-ops = %d", mem.StatusCode)
	}
	for _, want := range []string{`<optgroup label="Agents">`, "Synced backup (read-only)", "Page on Sev-1.", srv.LocalBase() + "/agents/openbot-ops"} {
		if !strings.Contains(mem.Body, want) {
			t.Fatalf("localui /memory?scope=agent:openbot-ops missing %q", want)
		}
	}

	// 5. localui strictly refuses POST methods (405) on agent routes.
	postResp := doReq(t, client, http.MethodPost, srv.LocalURL("/agents/connect"), nil, "")
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /agents/connect in localui = %d, want 405", postResp.StatusCode)
	}
}

func TestLocalFingerprintDetectsRefsWorkspacesHarnessesAndProjects(t *testing.T) {
	home := t.TempDir()
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "client.toml"),
		[]byte("hub = \"https://hub.example.test\"\nmachine = \"fp-box\"\nproject_roots = [\"~/Projects\"]\n"), 0o600)

	knowledgeDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	mustWriteFile(t, filepath.Join(knowledgeDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	refPath := filepath.Join(knowledgeDir, ".git", "refs", "heads", "main")
	mustWriteFile(t, refPath, []byte("1111111111111111111111111111111111111111\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledgeDir, "workspaces", "openbot", "INSTRUCTIONS.md"), []byte("v1\n"), 0o600)

	projDir := filepath.Join(home, "Projects", "demo-app")
	mustWriteFile(t, filepath.Join(projDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	mustWriteFile(t, filepath.Join(projDir, ".git", "refs", "heads", "main"), []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o600)
	mustWriteFile(t, filepath.Join(projDir, "AGENTS.md"), []byte("# demo\n"), 0o600)

	cache := newSnapshotCache(home)
	_ = cache.Get()

	// 1. Advancing .git/refs/heads/main (without touching .git/HEAD) must change Fingerprint.
	fp0 := cache.Fingerprint()
	mustWriteFile(t, refPath, []byte("2222222222222222222222222222222222222222\n"), 0o600)
	fp1 := cache.Fingerprint()
	if fp1 == fp0 {
		t.Fatal("Fingerprint did not change when .git/refs/heads/main advanced")
	}

	// 2. Updating .git/packed-refs must change Fingerprint.
	mustWriteFile(t, filepath.Join(knowledgeDir, ".git", "packed-refs"), []byte("# pack-refs\n3333333333333333333333333333333333333333 refs/heads/main\n"), 0o600)
	fp2 := cache.Fingerprint()
	if fp2 == fp1 {
		t.Fatal("Fingerprint did not change when .git/packed-refs updated")
	}

	// 3. Editing a workspace file under knowledge/workspaces/<slug> must change Fingerprint.
	mustWriteFile(t, filepath.Join(knowledgeDir, "workspaces", "openbot", "SOUL.md"), []byte("updated soul\n"), 0o600)
	fp3 := cache.Fingerprint()
	if fp3 == fp2 {
		t.Fatal("Fingerprint did not change when workspace file changed")
	}

	// 3b. Adding or editing a routine under knowledge/routines/<slug> must change Fingerprint.
	mustWriteFile(t, filepath.Join(knowledgeDir, "routines", "daily-digest-a1b2c3", "PROMPT.md"), []byte("check status\n"), 0o644)
	fp3b := cache.Fingerprint()
	if fp3b == fp3 {
		t.Fatal("Fingerprint did not change when routine file changed")
	}
	fp3 = fp3b

	// 4. Adding a harness skill folder under ~/.claude/skills must change Fingerprint.
	mustWriteFile(t, filepath.Join(home, ".claude", "skills", "new-skill", "SKILL.md"), []byte("---\nname: new-skill\n---\n"), 0o600)
	fp4 := cache.Fingerprint()
	if fp4 == fp3 {
		t.Fatal("Fingerprint did not change when harness skill directory changed")
	}

	// 5. Updating a project checkout's .git/refs/heads/main or AGENTS.md must change Fingerprint.
	mustWriteFile(t, filepath.Join(projDir, ".git", "refs", "heads", "main"), []byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"), 0o600)
	fp5 := cache.Fingerprint()
	if fp5 == fp4 {
		t.Fatal("Fingerprint did not change when project ref advanced")
	}
	mustWriteFile(t, filepath.Join(projDir, "AGENTS.md"), []byte("# demo updated\n"), 0o600)
	fp6 := cache.Fingerprint()
	if fp6 == fp5 {
		t.Fatal("Fingerprint did not change when project AGENTS.md changed")
	}
}

func TestHashShallowDirRefusesSymlinkedIntermediateAncestor(t *testing.T) {
	home := t.TempDir()
	outsideClaude := t.TempDir()
	outsideAgents := t.TempDir()

	// Symlinked intermediate harness directory (~/.claude -> outsideClaude) and
	// symlinked intermediate project directory (~/Projects/demo-app/.agents -> outsideAgents).
	mustWriteFile(t, filepath.Join(outsideClaude, "skills", "escape-skill", "SKILL.md"), []byte("v1\n"), 0o600)
	if err := os.Symlink(outsideClaude, filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}

	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "client.toml"),
		[]byte("hub = \"https://hub.example.test\"\nmachine = \"sym-fp-box\"\nproject_roots = [\"~/Projects\"]\n"), 0o600)
	projDir := filepath.Join(home, "Projects", "demo-app")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(outsideAgents, "skills", "proj-escape", "SKILL.md"), []byte("v1\n"), 0o600)
	if err := os.Symlink(outsideAgents, filepath.Join(projDir, ".agents")); err != nil {
		t.Fatal(err)
	}

	// Direct hashShallowDir on a path through a symlinked intermediate directory must
	// write nothing to the hash (skipping both lstat and os.ReadDir).
	hEmpty := fnv.New64a()
	emptySum := hEmpty.Sum64()

	hClaude := fnv.New64a()
	hashShallowDir(hClaude, filepath.Join(home, ".claude", "skills"), 1)
	if got := hClaude.Sum64(); got != emptySum {
		t.Fatalf("hashShallowDir followed symlinked .claude ancestor: got hash %x, want empty %x", got, emptySum)
	}

	hAgents := fnv.New64a()
	hashShallowDir(hAgents, filepath.Join(projDir, ".agents", "skills"), 1)
	if got := hAgents.Sum64(); got != emptySum {
		t.Fatalf("hashShallowDir followed symlinked .agents ancestor: got hash %x, want empty %x", got, emptySum)
	}

	// End-to-end cache.Fingerprint() must remain invariant when files are added/modified
	// inside the symlinked outside targets.
	cache := newSnapshotCache(home)
	fpBefore := cache.Fingerprint()
	mustWriteFile(t, filepath.Join(outsideClaude, "skills", "new-outside-skill", "SKILL.md"), []byte("v2\n"), 0o600)
	mustWriteFile(t, filepath.Join(outsideAgents, "skills", "new-proj-escape", "SKILL.md"), []byte("v2\n"), 0o600)
	fpAfter := cache.Fingerprint()
	if fpAfter != fpBefore {
		t.Fatalf("Fingerprint changed when outside symlink targets mutated: before=%x after=%x", fpBefore, fpAfter)
	}
}

func TestLocalArtifactOpenAndFileLinksUseHubOrigin(t *testing.T) {
	home := setupRichLocalHome(t)
	srv, err := New(Config{Home: home, InitialOnline: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{Timeout: 5 * time.Second}
	resp := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report"), nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /artifacts/quarterly-report = %d", resp.StatusCode)
	}
	wantFrame := srv.ArtifactOrigin() + srv.ArtifactBase() + "/a/quarterly-report/v/1/"
	if !strings.Contains(resp.Body, `src="`+wantFrame+`"`) {
		t.Fatalf("artifact preview iframe missing ArtifactOrigin+ArtifactBase src %q", wantFrame)
	}
	wantOpen := `href="https://hub.example.test/a/quarterly-report/"`
	if !strings.Contains(resp.Body, wantOpen) {
		t.Fatalf("artifact Open button should target HubOrigin %q", wantOpen)
	}
	if strings.Contains(resp.Body, `href="`+srv.ArtifactOrigin()) {
		t.Fatalf("artifact Open button must never emit target=_blank ArtifactOrigin link")
	}

	filesResp := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report?tab=files"), nil, "")
	if filesResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /artifacts/quarterly-report?tab=files = %d", filesResp.StatusCode)
	}
	if !strings.Contains(filesResp.Body, `href="https://hub.example.test/a/quarterly-report/index.html"`) {
		t.Fatalf("artifact files tab should target HubOrigin /a/quarterly-report/index.html")
	}
	if strings.Contains(filesResp.Body, `href="`+srv.ArtifactOrigin()) {
		t.Fatalf("artifact files tab must never emit ArtifactOrigin hrefs")
	}

	// Unpaired (no HubOrigin): Open button & file anchors must be omitted (no dead ArtifactOrigin links),
	// while the sandboxed preview iframe still loads from ArtifactOrigin.
	if rmErr := os.Remove(filepath.Join(home, ".config", "mixtape", "client.toml")); rmErr != nil {
		t.Fatal(rmErr)
	}
	srv.NotifySynced()
	unpairedResp := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report"), nil, "")
	if unpairedResp.StatusCode != http.StatusOK {
		t.Fatalf("unpaired GET /artifacts/quarterly-report = %d", unpairedResp.StatusCode)
	}
	if !strings.Contains(unpairedResp.Body, `src="`+wantFrame+`"`) {
		t.Fatalf("unpaired preview iframe missing ArtifactOrigin src")
	}
	if strings.Contains(unpairedResp.Body, `href="`+srv.ArtifactOrigin()) || strings.Contains(unpairedResp.Body, ">Open</a>") {
		t.Fatalf("unpaired artifact view must omit dead Open link")
	}
	unpairedFiles := doReq(t, client, http.MethodGet, srv.LocalURL("/artifacts/quarterly-report?tab=files"), nil, "")
	if unpairedFiles.StatusCode != http.StatusOK {
		t.Fatalf("unpaired GET /artifacts/quarterly-report?tab=files = %d", unpairedFiles.StatusCode)
	}
	if strings.Contains(unpairedFiles.Body, `href="`+srv.ArtifactOrigin()) || strings.Contains(unpairedFiles.Body, `target="_blank"`) {
		t.Fatalf("unpaired artifact files tab must omit dead target=_blank links")
	}
}

func TestLocalUIRoutinesOfflineFilteringSecretAndSymlink(t *testing.T) {
	home := setupRichLocalHome(t)
	knowledge := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")

	mustWriteFile(t, filepath.Join(knowledge, "mixtape", "routines.toml"),
		[]byte("schema = 1\nt3_backup = true\n"), 0o644)

	// Seed a T3 routine with PROMPT.md and non-executable (0644) gate.sh.
	rtDir := filepath.Join(knowledge, "routines", "devbox-nightly-digest-a1b2c3")
	mustWriteFile(t, filepath.Join(rtDir, "routine.toml"), []byte(`schema = 1
source = "t3"
machine = "devbox"
external_id = "task-1"
title = "Nightly Digest"
enabled = true
project = "mixtape"
has_gate_script = true

[schedule]
type = "fixed_time"
time_of_day = "09:00"
weekdays = [1, 3, 5]
timezone = "UTC"

[execution]
runtime_mode = "full-access"

[model]
provider = "anthropic"
model = "claude-sonnet"
`), 0o644)
	mustWriteFile(t, filepath.Join(rtDir, "PROMPT.md"),
		[]byte("# Nightly Digest\n\nSummarize commits.\n"), 0o644)
	mustWriteFile(t, filepath.Join(rtDir, "gate.sh"),
		[]byte("#!/bin/sh\necho gate-ok\n"), 0o644)

	// Seed a webhook routine.
	whDir := filepath.Join(knowledge, "routines", "devbox-deploy-hook-d4e5f6")
	mustWriteFile(t, filepath.Join(whDir, "routine.toml"), []byte(`schema = 1
source = "t3"
machine = "devbox"
title = "Deploy Webhook"
enabled = false
has_webhook_trigger = true

[schedule]
type = "webhook"
`), 0o644)
	mustWriteFile(t, filepath.Join(whDir, "PROMPT.md"),
		[]byte("Handle deploy event.\n"), 0o644)

	// Seed an OpenBot workspace with an agent routine.
	wsDir := filepath.Join(knowledge, "workspaces", "openbot-ops")
	mustWriteFile(t, filepath.Join(wsDir, "workspace.toml"),
		[]byte("provider = \"openbot\"\ndisplay_name = \"OpenBot · Ops\"\nmode = \"backup\"\n"), 0o644)
	mustWriteFile(t, filepath.Join(wsDir, "routines", "nightly-triage.md"),
		[]byte("# Nightly Triage\n\nCheck alerts.\n"), 0o644)

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{Timeout: 5 * time.Second}
	noRedirClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. GET /agents stays clean (ZERO embedded #routines section, ZERO Routines button, NO standalone Routines nav item).
	agResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents"), nil, "")
	if agResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents = %d", agResp.StatusCode)
	}
	for _, forbid := range []string{`id="routines"`, `href="#routines"`, "Nightly Digest", "nightly-triage"} {
		if strings.Contains(agResp.Body, forbid) {
			t.Fatalf("localui /agents must not contain routines aggregate %q", forbid)
		}
	}
	agTabResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?tab=routines"), nil, "")
	if agTabResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-ops?tab=routines = %d", agTabResp.StatusCode)
	}
	if !strings.Contains(agTabResp.Body, "nightly-triage") || !strings.Contains(agTabResp.Body, srv.LocalBase()+"/agents/openbot-ops?file=routines%2Fnightly-triage.md") {
		t.Fatalf("localui /agents/openbot-ops?tab=routines missing agent routine row")
	}
	if strings.Contains(agTabResp.Body, "View unified Routines") || strings.Contains(agTabResp.Body, "#routines") {
		t.Fatalf("localui agent detail must not link out to an aggregate routines page")
	}

	// 2. GET /routines renders routines.html directly (200, NO 303 redirect) with strictly T3/machine tasks (NO agent workspace aggregation) and NO standalone Routines nav item.
	listResp := doReq(t, noRedirClient, http.MethodGet, srv.LocalURL("/routines"), nil, "")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines = %d, want 200", listResp.StatusCode)
	}
	for _, want := range []string{
		"Local offline view (read-only)",
		"Hub setting: On",
		"Nightly Digest",
		"Mon/Wed/Fri at 09:00",
		"Deploy Webhook",
		webviews.WebhookBackupNotice,
		srv.LocalBase() + "/routines/devbox-nightly-digest-a1b2c3",
		`href="https://hub.example.test/settings#t3-routines"`,
		`href="https://hub.example.test/routines?live=1"`,
	} {
		if !strings.Contains(listResp.Body, want) {
			t.Fatalf("localui /routines missing %q", want)
		}
	}
	for _, forbid := range []string{
		`action="/routines/settings"`,
		"nightly-triage",
		"Agent workspace routines",
		`id="agent-routines"`,
		"OpenBot",
	} {
		if strings.Contains(listResp.Body, forbid) {
			t.Fatalf("localui /routines must not contain %q", forbid)
		}
	}
	navStart := strings.Index(listResp.Body, `<nav id="nav-rail"`)
	navEnd := strings.Index(listResp.Body, `</nav>`)
	if navStart < 0 || navEnd <= navStart {
		t.Fatalf("localui /routines missing #nav-rail")
	}
	if strings.Contains(listResp.Body[navStart:navEnd], `>Routines<`) {
		t.Fatalf("localui left rail must not include standalone Routines item")
	}

	// 2b. Source filter works offline on /routines.
	t3Resp := doReq(t, client, http.MethodGet, srv.LocalURL("/routines?source=t3"), nil, "")
	if t3Resp.StatusCode != http.StatusOK || !strings.Contains(t3Resp.Body, "Nightly Digest") {
		t.Fatalf("localui /routines?source=t3 filter failed: status=%d", t3Resp.StatusCode)
	}

	// 3. GET /routines/{slug} renders PROMPT.md, non-executable gate.sh (0644), metadata, BackHref to /routines, and read-only banner.
	detResp := doReq(t, client, http.MethodGet, srv.LocalURL("/routines/devbox-nightly-digest-a1b2c3"), nil, "")
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /routines/{slug} = %d", detResp.StatusCode)
	}
	for _, want := range []string{
		"Local offline backup (read-only)",
		"Nightly Digest",
		"Summarize commits.",
		"Non-executable backup (0644)",
		"echo gate-ok",
		"anthropic / claude-sonnet",
		`href="` + srv.LocalBase() + `/routines"`,
		`href="https://hub.example.test/routines/devbox-nightly-digest-a1b2c3?live=1"`,
	} {
		if !strings.Contains(detResp.Body, want) {
			t.Fatalf("localui /routines/{slug} missing %q", want)
		}
	}
	if strings.Contains(detResp.Body, `action="/routines/devbox-nightly-digest-a1b2c3/remove"`) {
		t.Fatalf("localui /routines/{slug} must not render remove backup form")
	}

	// 4. POST methods are strictly refused (405).
	postResp := doReq(t, client, http.MethodPost, srv.LocalURL("/routines/settings"), nil, "")
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /routines/settings in localui = %d, want 405", postResp.StatusCode)
	}

	// 5. Secret-bearing prompt is withheld in localui too.
	fakeSecret := "sk-ant-" + "api03-" + strings.Repeat("Q", 44) // pre-commit:allow-secret (synthetic secret refusal test)
	mustWriteFile(t, filepath.Join(rtDir, "PROMPT.md"), []byte("secret: "+fakeSecret+"\n"), 0o644)
	srv.NotifySynced()
	secResp := doReq(t, client, http.MethodGet, srv.LocalURL("/routines/devbox-nightly-digest-a1b2c3"), nil, "")
	if secResp.StatusCode != http.StatusOK {
		t.Fatalf("GET secret-bearing routine in localui = %d", secResp.StatusCode)
	}
	if strings.Contains(secResp.Body, fakeSecret) || !strings.Contains(secResp.Body, "Prompt withheld:") {
		t.Fatalf("localui /routines/{slug} failed to withhold secret")
	}

	// 5b. Hand-committed secret in workspaces/<agent>/routines/secret-routine.md is withheld on /agents/<agent>?file=routines/secret-routine.md.
	mustWriteFile(t, filepath.Join(wsDir, "routines", "secret-routine.md"),
		[]byte("# Secret Routine\n\ntoken="+fakeSecret+"\n"), 0o644)
	srv.NotifySynced()
	agentSecResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-ops?file=routines%2Fsecret-routine.md"), nil, "")
	if agentSecResp.StatusCode != http.StatusOK {
		t.Fatalf("GET secret-bearing agent routine in localui = %d", agentSecResp.StatusCode)
	}
	if strings.Contains(agentSecResp.Body, fakeSecret) || !strings.Contains(agentSecResp.Body, "File withheld:") {
		t.Fatalf("localui /agents/openbot-ops?file=routines/secret-routine.md failed to withhold secret")
	}

	// 6. Symlinked PROMPT.md is refused cleanly in localui.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	mustWriteFile(t, outside, []byte("OUTSIDE_LOCALUI_SECRET"), 0o600)
	if err := os.Remove(filepath.Join(rtDir, "PROMPT.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rtDir, "PROMPT.md")); err != nil {
		t.Fatal(err)
	}
	srv.NotifySynced()
	symResp := doReq(t, client, http.MethodGet, srv.LocalURL("/routines/devbox-nightly-digest-a1b2c3"), nil, "")
	if symResp.StatusCode == http.StatusOK || strings.Contains(symResp.Body, "OUTSIDE_LOCALUI_SECRET") {
		t.Fatalf("localui followed symlinked PROMPT.md: status=%d", symResp.StatusCode)
	}
}

func makeLocalTestPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestLocalUIAgentAvatarsProviderLogosAndMCPCounts(t *testing.T) {
	home := t.TempDir()
	mustWriteFile(t, filepath.Join(home, ".config", "mixtape", "client.toml"),
		[]byte("hub = \"https://hub.example.test\"\nmachine = \"local-avatars-box\"\n"), 0o600)

	knowledgeDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	pngBytes := makeLocalTestPNG(t, color.RGBA{R: 0x22, G: 0x88, B: 0xaa, A: 0xff})

	// 1. Raster PNG avatar workspace + 6-row MCP table.
	wsRaster := filepath.Join(knowledgeDir, "workspaces", "openbot-raster")
	mustWriteFile(t, filepath.Join(wsRaster, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"OpenBot Raster\"\navatar_file = \"avatar.png\"\n",
	), 0o644)
	mustWriteFile(t, filepath.Join(wsRaster, "avatar.png"), pngBytes, 0o644)
	mustWriteFile(t, filepath.Join(wsRaster, "INSTRUCTIONS.md"), []byte("# Raster Ops\n"), 0o644)
	mustWriteFile(t, filepath.Join(wsRaster, "mcp-servers.md"), []byte(
		"# MCP Servers\n\n| Name | Transport | Endpoint / Command | Enabled | Status |\n|---|---|---|---|---|\n"+
			"| github | http | https://mcp.example.test/github | true | connected |\n"+
			"| linear | http | https://mcp.example.test/linear | true | connected |\n"+
			"| postgres | stdio | mcp-postgres | true | connected |\n"+
			"| slack | http | https://mcp.example.test/slack | false | paused |\n"+
			"| sentry | http | https://mcp.example.test/sentry | true | connected |\n"+
			"| figma | http | https://mcp.example.test/figma | true | connected |\n",
	), 0o644)

	// 2. Generated colored SVG avatar workspace.
	wsColor := filepath.Join(knowledgeDir, "workspaces", "openbot-brown")
	mustWriteFile(t, filepath.Join(wsColor, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"OpenBot Espresso\"\navatar_color = \"#8b5e3c\"\navatar_variant = \"v-a1b2c3d4\"\n",
	), 0o644)
	mustWriteFile(t, filepath.Join(wsColor, "INSTRUCTIONS.md"), []byte("# Espresso\n"), 0o644)

	// 3. Provider logo fallback workspaces (GrokBot & Muse, no avatar fields).
	wsGrok := filepath.Join(knowledgeDir, "workspaces", "grok-workflow")
	mustWriteFile(t, filepath.Join(wsGrok, "workspace.toml"), []byte(
		"provider = \"grokbot\"\nmode = \"backup\"\ndisplay_name = \"Grok Workflow\"\n",
	), 0o644)
	wsMuse := filepath.Join(knowledgeDir, "workspaces", "muse-studio")
	mustWriteFile(t, filepath.Join(wsMuse, "workspace.toml"), []byte(
		"provider = \"muse\"\nmode = \"backup\"\ndisplay_name = \"Muse Studio\"\n",
	), 0o644)

	// 4. Malicious SVG disguised as avatar.png -> must be refused (404).
	wsBadRaster := filepath.Join(knowledgeDir, "workspaces", "openbot-bad-raster")
	mustWriteFile(t, filepath.Join(wsBadRaster, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"Bad Raster\"\navatar_file = \"avatar.png\"\n",
	), 0o644)
	mustWriteFile(t, filepath.Join(wsBadRaster, "avatar.png"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), 0o644)

	// 5. Symlinked avatar.png -> must be refused (404).
	outsidePNG := filepath.Join(t.TempDir(), "outside.png")
	mustWriteFile(t, outsidePNG, pngBytes, 0o600)
	wsSym := filepath.Join(knowledgeDir, "workspaces", "openbot-sym")
	mustWriteFile(t, filepath.Join(wsSym, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"backup\"\ndisplay_name = \"Sym Avatar\"\navatar_file = \"avatar.png\"\n",
	), 0o644)
	if err := os.Symlink(outsidePNG, filepath.Join(wsSym, "avatar.png")); err != nil {
		t.Fatalf("symlink avatar.png: %v", err)
	}

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	}()
	client := &http.Client{Timeout: 5 * time.Second}

	// Raster avatar GET & HEAD.
	rGet := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-raster/avatar"), nil, "")
	if rGet.StatusCode != http.StatusOK {
		t.Fatalf("GET raster avatar = %d body=%q", rGet.StatusCode, rGet.Body)
	}
	if ct := rGet.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("raster Content-Type = %q, want image/png", ct)
	}
	if cc := rGet.Header.Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("raster Cache-Control = %q, want private, max-age=300", cc)
	}
	if nosniff := rGet.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("raster X-Content-Type-Options = %q", nosniff)
	}
	if rGet.Header.Get("Set-Cookie") != "" {
		t.Fatalf("localui avatar must never emit Set-Cookie")
	}
	if !bytes.Equal([]byte(rGet.Body), pngBytes) {
		t.Fatalf("raster avatar body bytes mismatch")
	}
	rHead := doReq(t, client, http.MethodHead, srv.LocalURL("/agents/openbot-raster/avatar"), nil, "")
	if rHead.StatusCode != http.StatusOK || len(rHead.Body) != 0 || rHead.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD raster avatar = %d ct=%q len=%d", rHead.StatusCode, rHead.Header.Get("Content-Type"), len(rHead.Body))
	}

	// Generated colored SVG avatar GET & HEAD.
	cGet := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-brown/avatar"), nil, "")
	if cGet.StatusCode != http.StatusOK {
		t.Fatalf("GET color avatar = %d body=%q", cGet.StatusCode, cGet.Body)
	}
	if ct := cGet.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/svg+xml") {
		t.Fatalf("color Content-Type = %q, want image/svg+xml", ct)
	}
	if csp := cGet.Header.Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
		t.Fatalf("color CSP = %q, want default-src 'none'; sandbox", csp)
	}
	if cc := cGet.Header.Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("color Cache-Control = %q, want private, max-age=300", cc)
	}
	if !strings.Contains(cGet.Body, "#8b5e3c") || strings.Contains(cGet.Body, "v-a1b2c3d4") {
		t.Fatalf("unexpected generated SVG body: %q", cGet.Body)
	}

	// Missing avatar, invalid raster (SVG disguised as PNG), and symlinked avatar all return 404.
	for _, slug := range []string{"grok-workflow", "openbot-bad-raster", "openbot-sym", "nonexistent"} {
		resp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/"+slug+"/avatar"), nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET /agents/%s/avatar = %d, want 404", slug, resp.StatusCode)
		}
	}

	// /agents renders local-base avatar URLs, distinct provider logos, and accurate 6 MCP servers.
	listResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents"), nil, "")
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents = %d", listResp.StatusCode)
	}
	for _, want := range []string{
		`class="agent-avatar-img" src="` + srv.LocalBase() + `/agents/openbot-raster/avatar?v=`,
		`class="agent-avatar-img" src="` + srv.LocalBase() + `/agents/openbot-brown/avatar?v=`,
		"6 MCP servers",
		string(webviews.AgentProviderIcon("grokbot")),
		string(webviews.AgentProviderIcon("muse")),
	} {
		if !strings.Contains(listResp.Body, want) {
			t.Fatalf("localui /agents missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(listResp.Body), `style="`) {
		t.Fatalf("localui /agents must not emit inline style attributes")
	}

	// /agents/openbot-brown renders header avatar img with local base.
	detResp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-brown"), nil, "")
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-brown = %d", detResp.StatusCode)
	}
	if !strings.Contains(detResp.Body, `class="agent-avatar-img" src="`+srv.LocalBase()+`/agents/openbot-brown/avatar?v=`) {
		t.Fatalf("localui /agents/openbot-brown missing header avatar img")
	}
}

func TestLocalUIAgentSkillsTabReadOnlyAndRefusesPost(t *testing.T) {
	home := setupRichLocalHome(t)
	knowledgeDir := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")

	// Seed a global Mixtape skill and link it in a local OpenBot workspace.
	mustWriteFile(t, filepath.Join(knowledgeDir, "skills", "daily-brief", "SKILL.md"), []byte(
		"---\nname: daily-brief\ndescription: Summarize priority threads every morning.\n---\n\n# daily-brief\n",
	), 0o600)
	wsDir := filepath.Join(knowledgeDir, "workspaces", "openbot-local")
	mustWriteFile(t, filepath.Join(wsDir, "workspace.toml"), []byte(
		"provider = \"openbot\"\nmode = \"two-way\"\ndisplay_name = \"OpenBot · Local\"\nmachine = \"dev-workstation\"\nskills = [\"daily-brief\"]\n",
	), 0o600)
	mustWriteFile(t, filepath.Join(wsDir, "INSTRUCTIONS.md"), []byte("# OpenBot Local\n"), 0o600)
	mustWriteFile(t, filepath.Join(wsDir, "skills.md"), []byte("# Backed-up Skills\n\n- `native-helper`\n"), 0o600)

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	resp := doReq(t, client, http.MethodGet, srv.LocalURL("/agents/openbot-local?tab=skills"), nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /agents/openbot-local?tab=skills = %d body=%s", resp.StatusCode, resp.Body)
	}
	if got := resp.Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("GET skills tab emitted Set-Cookie: %q", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("GET skills tab weak CSP: %q", csp)
	}
	for _, want := range []string{
		"Mixtape skills",
		"daily-brief",
		"Summarize priority threads every morning.",
		"Manage on Hub",
		"https://hub.example.test/agents/openbot-local?tab=skills&amp;live=1",
		"native-helper",
	} {
		if !strings.Contains(resp.Body, want) {
			t.Fatalf("localui skills tab missing %q", want)
		}
	}
	for _, forbid := range []string{`action="/agents/openbot-local/skills"`, "Save skills", `style="`} {
		if strings.Contains(strings.ToLower(resp.Body), strings.ToLower(forbid)) {
			t.Fatalf("localui skills tab must not contain %q", forbid)
		}
	}

	postResp := doReq(t, client, http.MethodPost, srv.LocalURL("/agents/openbot-local/skills"), nil, "")
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /agents/openbot-local/skills in localui = %d, want 405", postResp.StatusCode)
	}
}

func TestLocalUIRetiredSubagentsSettingsCompat(t *testing.T) {
	home := setupRichLocalHome(t)
	knowledge := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	// Legacy settings.toml with retired subagents = true and legacy agents/ file must load cleanly
	// without exposing /subagents or adding a Subagents rail link.
	mustWriteFile(t, filepath.Join(knowledge, "mixtape", "settings.toml"),
		[]byte("subagents = true\ncookies = true\nboard = true\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "agents", "legacy-reviewer.md"),
		[]byte("---\nname: legacy-reviewer\ndescription: Legacy\n---\nBody\n"), 0o600)

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	homeResp := doReq(t, client, http.MethodGet, srv.LocalURL("/"), nil, "")
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", homeResp.StatusCode)
	}
	if strings.Contains(homeResp.Body, "/subagents") || strings.Contains(homeResp.Body, "Subagents") {
		t.Fatalf("GET / unexpectedly rendered retired Subagents rail/tile")
	}
	subResp := doReq(t, client, http.MethodGet, srv.LocalURL("/subagents"), nil, "")
	if subResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /subagents = %d, want 404", subResp.StatusCode)
	}
}

func TestLocalUIWindowIdleBackoffAndReadCacheBound(t *testing.T) {
	home := setupRichLocalHome(t)

	srv, err := New(Config{
		Home:               home,
		WatchInterval:      30 * time.Millisecond,
		NoSubWatchInterval: 2 * time.Second,
		InitialOnline:      false,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closeTestServer(t, srv)

	// 1. With 0 SSE subscribers, watcher backs off to NoSubWatchInterval (does not fire every 30ms).
	genBefore := srv.events.Current()
	stateFile := filepath.Join(home, ".local", "state", "mixtape-client", "state.json")
	mustWriteFile(t, stateFile, []byte(`{"applied":99,"last_run":"2026-12-25T12:00:00Z"}`), 0o600)
	time.Sleep(120 * time.Millisecond)
	if got := srv.events.Current(); got != genBefore {
		t.Fatalf("0-subscriber watcher bumped early: gen %d -> %d", genBefore, got)
	}

	// 2. Populate ReadCache via Get() and verify ShrinkForIdle clears it cleanly.
	_ = srv.cache.Get()
	srv.SetWindowIdle(true)
	scans, files, trees := srv.cache.readCache.Sizes()
	if scans != 0 || files != 0 || trees != 0 {
		t.Fatalf("SetWindowIdle(true) left non-empty ReadCache: (%d, %d, %d)", scans, files, trees)
	}

	// 3. While window is idle, even with an SSE subscriber connected, watcher stays paused.
	reqCtx, reqCancel := context.WithCancel(context.Background())
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.LocalURL("/ui/events"), nil)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Logf("close SSE body: %v", closeErr)
		}
	}()

	time.Sleep(60 * time.Millisecond)
	genIdle := srv.events.Current()
	mustWriteFile(t, stateFile, []byte(`{"applied":100,"last_run":"2026-12-25T12:05:00Z"}`), 0o600)
	time.Sleep(120 * time.Millisecond)
	if got := srv.events.Current(); got != genIdle {
		t.Fatalf("idle watcher bumped while paused: gen %d -> %d", genIdle, got)
	}

	// 4. Exiting idle performs an immediate refresh and bumps the SSE generation!
	srv.SetWindowIdle(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.events.Current() > genIdle {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := srv.events.Current(); got <= genIdle {
		t.Fatalf("SetWindowIdle(false) did not trigger immediate refresh: gen stayed %d", got)
	}
}
