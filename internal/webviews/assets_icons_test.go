package webviews

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func TestStaticAssetsIntegrity(t *testing.T) {
	t.Parallel()

	expected := []string{
		"agents.js",
		"artifacts.js",
		"board.js",
		"emblem.svg",
		"favicon.png",
		"fonts/LICENSES.md",
		"fonts/alfa-slab-one.woff2",
		"fonts/ibm-plex-mono-400.woff2",
		"fonts/ibm-plex-mono-500.woff2",
		"fonts/inter.woff2",
		"home-tip.js",
		"icon-192.png",
		"icon-512.png",
		"logo.png",
		"manifest.webmanifest",
		"mark.svg",
		"mixtape.css",
		"mixtape.js",
		"optimistic.css",
		"optimistic.js",
		"passkey.js",
		"sw.js",
		"this-machine.js",
	}

	goFS := os.DirFS("static")
	goFiles := make(map[string][]byte)
	err := fs.WalkDir(goFS, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(goFS, path)
		if readErr != nil {
			return readErr
		}
		goFiles[path] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk static dir: %v", err)
	}

	if len(goFiles) != len(expected) {
		t.Fatalf("static file count = %d, want %d", len(goFiles), len(expected))
	}
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	for _, rel := range expected {
		diskBytes, ok := goFiles[rel]
		if !ok {
			t.Errorf("missing expected static file: %s", rel)
			continue
		}
		if len(diskBytes) == 0 {
			t.Errorf("static/%s is empty", rel)
			continue
		}
		embBytes, embErr := embeddedStatic.ReadFile("static/" + rel)
		if embErr != nil {
			t.Errorf("missing from //go:embed: static/%s: %v", rel, embErr)
			continue
		}
		if !bytes.Equal(diskBytes, embBytes) {
			t.Errorf("embedded static/%s differs from disk (%d vs %d bytes)", rel, len(embBytes), len(diskBytes))
		}
		switch filepath.Ext(rel) {
		case ".png":
			if !bytes.HasPrefix(embBytes, pngMagic) {
				t.Errorf("static/%s missing PNG signature", rel)
			}
		case ".woff2":
			if !bytes.HasPrefix(embBytes, []byte("wOF2")) {
				t.Errorf("static/%s missing wOF2 signature", rel)
			}
		case ".webmanifest":
			if !json.Valid(embBytes) {
				t.Errorf("static/%s is not valid JSON", rel)
			}
		case ".svg":
			if !strings.Contains(string(embBytes), "<svg") {
				t.Errorf("static/%s missing <svg", rel)
			}
		case ".js", ".css", ".md":
			if !utf8.Valid(embBytes) {
				t.Errorf("static/%s is not valid UTF-8", rel)
			}
		}
	}
}

func TestAssetURLsETagGzipAndHTTPServing(t *testing.T) {
	t.Parallel()

	textAssets := []string{
		"mixtape.css",
		"optimistic.css",
		"mixtape.js",
		"agents.js",
		"board.js",
		"passkey.js",
		"artifacts.js",
		"home-tip.js",
		"optimistic.js",
		"this-machine.js",
		"icons.svg",
		"mark.svg",
		"emblem.svg",
		"manifest.webmanifest",
	}
	for _, name := range textAssets {
		a := LookupAsset(name)
		if a == nil {
			t.Fatalf("expected built-in asset %q", name)
		}
		if !isHex8(a.Version) {
			t.Errorf("%s version %q is not 8 lowercase hex chars", name, a.Version)
		}
		if got := AssetURL(name); got != "/static/"+a.Version+"/"+name {
			t.Errorf("AssetURL(%q) = %q, want %q", name, got, "/static/"+a.Version+"/"+name)
		}
		// Stability across repeated lookups.
		if got := AssetURL(name); got != a.URL {
			t.Errorf("AssetURL(%q) unstable: %q vs %q", name, got, a.URL)
		}
		if len(a.Gzip) == 0 {
			t.Errorf("%s expected pre-computed gzip bytes", name)
			continue
		}
		zr, err := gzip.NewReader(bytes.NewReader(a.Gzip))
		if err != nil {
			t.Errorf("%s invalid gzip: %v", name, err)
			continue
		}
		decoded, readErr := io.ReadAll(zr)
		if closeErr := zr.Close(); closeErr != nil {
			t.Errorf("%s gzip close failed: %v", name, closeErr)
		}
		if readErr != nil {
			t.Errorf("%s gunzip failed: %v", name, readErr)
			continue
		}
		if !bytes.Equal(decoded, a.Raw) {
			t.Errorf("%s gunzipped bytes differ from raw", name)
		}
	}

	if got := AssetURL("htmx.min.js"); got != "/static/missing" {
		t.Errorf("unknown asset returned %q, want /static/missing", got)
	}
	if font := LookupAsset("fonts/inter.woff2"); font == nil || len(font.Gzip) != 0 {
		t.Errorf("woff2 font should exist without redundant gzip")
	}

	// 1. Current versioned asset -> 200 immutable + gzip when accepted.
	css := LookupAsset("mixtape.css")
	if css == nil {
		t.Fatal("mixtape.css missing")
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", css.URL, rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != CacheImmutable {
		t.Errorf("Cache-Control = %q, want %q", cc, CacheImmutable)
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", ce)
	}
	if vary := rec.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Errorf("Vary = %q, want Accept-Encoding", vary)
	}
	if etag := rec.Header().Get("ETag"); etag != css.ETag() {
		t.Errorf("ETag = %q, want %q", etag, css.ETag())
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}

	// 1b. Real precomputed gzip is ALWAYS preferred over uncompressed Brotli
	// whenever gzip is accepted (both "gzip, deflate, br" and "br, gzip").
	for _, ae := range []string{"gzip, deflate, br", "br, gzip", "br;q=0.5, gzip;q=0.9"} {
		req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
		req.Header.Set("Accept-Encoding", ae)
		rec = httptest.NewRecorder()
		ServeStatic(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Errorf("Accept-Encoding %q: code=%d ce=%q, want gzip", ae, rec.Code, rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.Len() >= len(css.Raw) {
			t.Errorf("Accept-Encoding %q: expected real gzip compression smaller than raw (%d >= %d)", ae, rec.Body.Len(), len(css.Raw))
		}
	}

	// 1c. Client accepting only "br" (no gzip) receives plain identity rather
	// than bloated uncompressed Brotli meta-blocks.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "br")
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("Accept-Encoding br only: code=%d ce=%q, want identity", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if rec.Body.Len() != len(css.Raw) {
		t.Errorf("Accept-Encoding br only: body len=%d, want raw len=%d", rec.Body.Len(), len(css.Raw))
	}

	// 2. Font fetched under mixtape.css's version -> immutable!
	fontURL := "/static/" + css.Version + "/fonts/inter.woff2"
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, fontURL, http.NoBody)
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != CacheImmutable {
		t.Errorf("font under CSS version: code=%d cache=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}

	// 3. Stale version -> 200 no-cache; unversioned -> 200 no-cache.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/00000000/mixtape.css", http.NoBody)
	req.Header.Set("Accept-Encoding", "gzip;q=0")
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != CacheNoCache {
		t.Errorf("stale version: code=%d cache=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("gzip;q=0 must not return gzip, got %q", ce)
	}

	// 4. If-None-Match -> 304 Not Modified (strong, weak, wildcard).
	for _, inm := range []string{css.ETag(), "W/" + css.ETag(), "*"} {
		req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/mixtape.css", http.NoBody)
		req.Header.Set("If-None-Match", inm)
		rec = httptest.NewRecorder()
		ServeStatic(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %q: got %d, want 304", inm, rec.Code)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Errorf("304 X-Content-Type-Options = %q, want nosniff", nosniff)
		}
	}

	// 5. Missing file -> 404.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/nope.js", http.NoBody)
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown static file: got %d, want 404", rec.Code)
	}

	// 6. Service worker at /sw.js -> 200 no-cache + ETag + gzip.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/sw.js", http.NoBody)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	ServeServiceWorker(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != CacheNoCache || rec.Header().Get("ETag") == "" {
		t.Errorf("/sw.js unexpected response: code=%d cache=%q etag=%q", rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("ETag"))
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("/sw.js X-Content-Type-Options = %q, want nosniff", nosniff)
	}
}

func TestIconsAndSpriteParity(t *testing.T) {
	t.Parallel()

	sprite := Sprite()
	if !strings.HasPrefix(sprite, `<svg xmlns="http://www.w3.org/2000/svg">`) || !strings.HasSuffix(sprite, "</svg>\n") {
		t.Fatalf("invalid sprite wrapper: %q", sprite[:min(80, len(sprite))])
	}

	for _, kind := range kernel.AllHarnesses() {
		inline := string(Icon(kind))
		if !strings.HasPrefix(inline, `<svg class="agent-icon"`) || !strings.HasSuffix(inline, "</svg>") {
			t.Errorf("Icon(%s) not valid agent SVG", kind)
		}
		id := SpriteID(kind)
		symNeedle := `<symbol id="agent-` + id + `"`
		if !strings.Contains(sprite, symNeedle) {
			t.Errorf("Sprite() missing symbol for %s (%s)", kind, symNeedle)
		}
		use := string(AgentMarkSVG(kind))
		if !strings.Contains(use, `#agent-`+id+`"`) {
			t.Errorf("AgentMarkSVG(%s) = %q missing sprite reference", kind, use)
		}
	}

	if Icon(kernel.HarnessClaudeCode) == Icon(kernel.HarnessClaudeDesktop) {
		t.Errorf("Icon(HarnessClaudeCode) must be visually distinct from Icon(HarnessClaudeDesktop)")
	}
	if SpriteID(kernel.HarnessClaudeCode) == SpriteID(kernel.HarnessClaudeDesktop) {
		t.Errorf("SpriteID(HarnessClaudeCode) must be distinct from SpriteID(HarnessClaudeDesktop)")
	}

	if all := string(AllAgentsMarkSVG()); !strings.Contains(all, "#agent-all") {
		t.Errorf("AllAgentsMarkSVG() = %q missing #agent-all", all)
	}

	sections := []string{"Board", "Skills", "Instructions", "Memory", "Hooks", "Cookies", "Artifacts", "Machines", "Agents", "Routines", "MCP"}
	for _, label := range sections {
		svg := string(SectionIcon(label))
		if !strings.HasPrefix(svg, `<svg class="nav-icon"`) || !strings.HasSuffix(svg, "</svg>") {
			t.Errorf("SectionIcon(%q) invalid SVG: %q", label, svg)
		}
	}
	if SectionIcon("Routines") == SectionIcon("Agents") {
		t.Errorf("SectionIcon(\"Routines\") must be distinct from Agents")
	}

	for name, svg := range map[string]string{
		"BadgeOK":             string(BadgeOK),
		"BadgeMissing":        string(BadgeMissing),
		"BadgeAbsent":         string(BadgeAbsent),
		"IconAllAgents":       string(IconAllAgents),
		"IconPersistentAgent": string(IconPersistentAgent),
		"IconRoutines":        string(IconRoutines),
		"IconStOK":            string(IconStOK),
		"IconStSkipped":       string(IconStSkipped),
		"IconStWarn":          string(IconStWarn),
		"IconStWait":          string(IconStWait),
		"IconStOff":           string(IconStOff),
		"IconKindLocal":       string(IconKindLocal),
		"IconKindHub":         string(IconKindHub),
		"IconKindRemote":      string(IconKindRemote),
		"IconKey":             string(IconKey),
	} {
		if !strings.HasPrefix(svg, "<svg ") || !strings.HasSuffix(svg, "</svg>") {
			t.Errorf("%s invalid SVG constant", name)
		}
	}
}

func TestMixtapeJSLiveReloadGuardsAgentsModals(t *testing.T) {
	t.Parallel()

	asset := LookupAsset("mixtape.js")
	if asset == nil {
		t.Fatal("mixtape.js asset missing")
	}
	src := string(asset.Raw)
	start := strings.Index(src, "function isBlocked()")
	if start < 0 {
		t.Fatal("mixtape.js missing function isBlocked()")
	}
	rest := src[start:]
	end := strings.Index(rest, "function doReload()")
	if end < 0 {
		t.Fatal("mixtape.js missing function doReload() after isBlocked()")
	}
	body := rest[:end]
	for _, want := range []string{
		"[data-signin-modal]:not([hidden])",
		"[data-migrate-modal]:not([hidden])",
		"[data-push-modal]:not([hidden])",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("mixtape.js isBlocked() missing live-reload modal guard %q", want)
		}
	}
}

func TestMixtapeJSPjaxScriptAllowlistAndRejectionFallback(t *testing.T) {
	t.Parallel()

	asset := LookupAsset("mixtape.js")
	if asset == nil {
		t.Fatal("mixtape.js asset missing")
	}
	src := string(asset.Raw)

	// 1. Explicit allowlist must permit ONLY agents.js and artifacts.js.
	allowStart := strings.Index(src, "var PJAX_LOADABLE_SCRIPTS = {")
	if allowStart < 0 {
		t.Fatal("mixtape.js missing explicit PJAX_LOADABLE_SCRIPTS allowlist")
	}
	allowEnd := strings.Index(src[allowStart:], "};")
	if allowEnd < 0 {
		t.Fatal("mixtape.js PJAX_LOADABLE_SCRIPTS missing closing brace")
	}
	allowBlock := src[allowStart : allowStart+allowEnd+2]
	for _, want := range []string{`"agents.js": true`, `"artifacts.js": true`} {
		if !strings.Contains(allowBlock, want) {
			t.Errorf("PJAX_LOADABLE_SCRIPTS missing allowlisted entry %q", want)
		}
	}
	for _, forbidden := range []string{"board.js", "this-machine.js", "passkey.js", "optimistic.js", "home-tip.js", "mixtape.js"} {
		if strings.Contains(allowBlock, forbidden) {
			t.Errorf("PJAX_LOADABLE_SCRIPTS must not include %q", forbidden)
		}
	}

	// 2. isPjaxLoadableScript must check /static/ and PJAX_LOADABLE_SCRIPTS (no generic .js blocklist).
	fnStart := strings.Index(src, "function isPjaxLoadableScript(")
	if fnStart < 0 {
		t.Fatal("mixtape.js missing isPjaxLoadableScript")
	}
	fnEnd := strings.Index(src[fnStart:], "function ensureScriptsLoaded(")
	if fnEnd < 0 {
		t.Fatal("mixtape.js missing ensureScriptsLoaded after isPjaxLoadableScript")
	}
	fnBody := src[fnStart : fnStart+fnEnd]
	for _, want := range []string{`parsed.segments[0] !== "static"`, "PJAX_LOADABLE_SCRIPTS[base]"} {
		if !strings.Contains(fnBody, want) {
			t.Errorf("isPjaxLoadableScript missing strict allowlist check %q", want)
		}
	}
	if strings.Contains(fnBody, `".js"`) {
		t.Errorf("isPjaxLoadableScript must use explicit allowlist, not generic .js suffix check")
	}

	// 3. navigate() must fall back to full navigation when ensureScriptsLoaded rejects.
	navStart := strings.Index(src, "ensureScriptsLoaded(missing).then(")
	if navStart < 0 {
		t.Fatal("mixtape.js navigate() missing ensureScriptsLoaded(missing).then(")
	}
	navEnd := strings.Index(src[navStart:], "} else {")
	if navEnd < 0 {
		t.Fatal("mixtape.js navigate() missing else branch after ensureScriptsLoaded")
	}
	navSlice := src[navStart : navStart+navEnd]
	if !strings.Contains(navSlice, "fallback(result.finalUrl || u.href)") {
		t.Errorf("navigate() must call fallback(result.finalUrl || u.href) on script load rejection, got:\n%s", navSlice)
	}
	if strings.Count(navSlice, "dispatchPjax()") != 1 {
		t.Errorf("navigate() should call dispatchPjax() only on resolve (not rejection), got:\n%s", navSlice)
	}
}

func TestBoardJSReaderOnDemandClearsMissingOrFailedKey(t *testing.T) {
	t.Parallel()

	asset := LookupAsset("board.js")
	if asset == nil {
		t.Fatal("board.js asset missing")
	}
	src := string(asset.Raw)
	start := strings.Index(src, "function loadReaderSheetOnDemand(")
	if start < 0 {
		t.Fatal("board.js missing loadReaderSheetOnDemand")
	}
	end := strings.Index(src[start:], "function syncReaderState(")
	if end < 0 {
		t.Fatal("board.js missing syncReaderState after loadReaderSheetOnDemand")
	}
	body := src[start : start+end]
	if count := strings.Count(body, "clearOpenReaderKey(key, isDone)"); count < 3 {
		t.Errorf("loadReaderSheetOnDemand should clear open reader key on !html, !fresh, and catch (found %d calls)", count)
	}
}

func TestSetPrecompressAssetsDisablesGzipAllocation(t *testing.T) {
	t.Cleanup(func() {
		SetPrecompressAssets(true)
	})

	sample := []byte(strings.Repeat("body { color: #17171A; background: #F5F2EB; }\n", 32))

	SetPrecompressAssets(false)
	aNoGzip := newAsset("sample.css", "text/css; charset=utf-8", sample, "deadbeef", true)
	if len(aNoGzip.Gzip) != 0 {
		t.Fatalf("newAsset with SetPrecompressAssets(false) allocated %d gzip bytes, want 0", len(aNoGzip.Gzip))
	}

	// Serving an asset built without precomputed gzip must return identity cleanly without Vary/Content-Encoding.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, aNoGzip.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	serveAsset(rec, req, aNoGzip, CacheImmutable)
	if rec.Code != http.StatusOK {
		t.Fatalf("serveAsset(no-gzip) status = %d, want 200", rec.Code)
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("serveAsset(no-gzip) Content-Encoding = %q, want empty", ce)
	}
	if vary := rec.Header().Get("Vary"); vary != "" {
		t.Errorf("serveAsset(no-gzip) Vary = %q, want empty", vary)
	}
	if !bytes.Equal(rec.Body.Bytes(), sample) {
		t.Errorf("serveAsset(no-gzip) body mismatch")
	}

	SetPrecompressAssets(true)
	aWithGzip := newAsset("sample.css", "text/css; charset=utf-8", sample, "deadbeef", true)
	if len(aWithGzip.Gzip) == 0 || len(aWithGzip.Gzip) >= len(sample) {
		t.Fatalf("newAsset with SetPrecompressAssets(true) gzip len = %d (raw=%d), want compressed bytes", len(aWithGzip.Gzip), len(sample))
	}
}
