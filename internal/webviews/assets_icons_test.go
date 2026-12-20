package webviews

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func TestStaticAssetParityWithRustCrate(t *testing.T) {
	t.Parallel()

	rustFS := os.DirFS(filepath.Join("..", "..", "crates", "mixtape-web", "static"))
	goFS := os.DirFS("static")

	rustFiles := make(map[string][]byte)
	err := fs.WalkDir(rustFS, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(rustFS, path)
		if readErr != nil {
			return readErr
		}
		rustFiles[path] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk rust static dir: %v", err)
	}

	goFiles := make(map[string][]byte)
	err = fs.WalkDir(goFS, ".", func(path string, d fs.DirEntry, walkErr error) error {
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
		t.Fatalf("walk go static dir: %v", err)
	}

	if len(rustFiles) != len(goFiles) {
		t.Fatalf("static file count mismatch: rust=%d go=%d", len(rustFiles), len(goFiles))
	}
	for rel, rustBytes := range rustFiles {
		goBytes, ok := goFiles[rel]
		if !ok {
			t.Errorf("missing static file in Go package: %s", rel)
			continue
		}
		if !bytes.Equal(rustBytes, goBytes) {
			t.Errorf("byte-for-byte mismatch for static/%s (rust=%d bytes, go=%d bytes)", rel, len(rustBytes), len(goBytes))
		}
		// Verify embedded FS matches disk byte-for-byte as well.
		embBytes, err := embeddedStatic.ReadFile("static/" + rel)
		if err != nil {
			t.Errorf("missing from //go:embed: static/%s: %v", rel, err)
			continue
		}
		if !bytes.Equal(rustBytes, embBytes) {
			t.Errorf("embedded static/%s differs from crates/mixtape-web/static/%s", rel, rel)
		}
	}
}

func TestAssetURLsETagGzipAndHTTPServing(t *testing.T) {
	t.Parallel()

	textAssets := []string{
		"mixtape.css",
		"optimistic.css",
		"mixtape.js",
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

	// 1b. Browser Accept-Encoding ("gzip, deflate, br") prefers real precomputed
	// gzip over uncompressed Brotli meta-blocks; explicit "br, gzip" or "br"
	// serves Brotli (keeping E2E headers.spec.mjs green).
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("browser Accept-Encoding gzip, deflate, br: code=%d ce=%q, want gzip", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if rec.Body.Len() >= len(css.Raw) {
		t.Errorf("expected real gzip compression smaller than raw (%d >= %d)", rec.Body.Len(), len(css.Raw))
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "br, gzip")
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "br" {
		t.Errorf("Accept-Encoding br, gzip: code=%d ce=%q, want br", rec.Code, rec.Header().Get("Content-Encoding"))
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, css.URL, http.NoBody)
	req.Header.Set("Accept-Encoding", "br;q=0.5, gzip;q=0.9")
	rec = httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("Accept-Encoding br;q=0.5, gzip;q=0.9: code=%d ce=%q, want gzip", rec.Code, rec.Header().Get("Content-Encoding"))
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

	if all := string(AllAgentsMarkSVG()); !strings.Contains(all, "#agent-all") {
		t.Errorf("AllAgentsMarkSVG() = %q missing #agent-all", all)
	}

	sections := []string{"Board", "Skills", "Subagents", "Instructions", "Memory", "Hooks", "Cookies", "Artifacts", "Machines", "MCP"}
	for _, label := range sections {
		svg := string(SectionIcon(label))
		if !strings.HasPrefix(svg, `<svg class="nav-icon"`) || !strings.HasSuffix(svg, "</svg>") {
			t.Errorf("SectionIcon(%q) invalid SVG: %q", label, svg)
		}
	}

	for name, svg := range map[string]string{
		"BadgeOK":        string(BadgeOK),
		"BadgeMissing":   string(BadgeMissing),
		"BadgeAbsent":    string(BadgeAbsent),
		"IconAllAgents":  string(IconAllAgents),
		"IconStOK":       string(IconStOK),
		"IconStSkipped":  string(IconStSkipped),
		"IconStWarn":     string(IconStWarn),
		"IconStWait":     string(IconStWait),
		"IconStOff":      string(IconStOff),
		"IconKindLocal":  string(IconKindLocal),
		"IconKindHub":    string(IconKindHub),
		"IconKindRemote": string(IconKindRemote),
		"IconKey":        string(IconKey),
	} {
		if !strings.HasPrefix(svg, "<svg ") || !strings.HasSuffix(svg, "</svg>") {
			t.Errorf("%s invalid SVG constant", name)
		}
	}
}
