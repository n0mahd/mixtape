package webviews

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

//go:embed static
var embeddedStatic embed.FS

const (
	// CacheImmutable is the 1-year immutable Cache-Control header for versioned assets.
	CacheImmutable = "public, max-age=31536000, immutable"
	// CacheNoCache revalidates unversioned or stale asset URLs via ETag.
	CacheNoCache = "no-cache"
)

type assetSpec struct {
	name     string
	mime     string
	compress bool
}

var staticAssetSpecs = []assetSpec{
	{name: "mixtape.css", mime: "text/css; charset=utf-8", compress: true},
	{name: "mixtape.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "agents.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "board.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "passkey.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "artifacts.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "home-tip.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "optimistic.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "this-machine.js", mime: "text/javascript; charset=utf-8", compress: true},
	{name: "optimistic.css", mime: "text/css; charset=utf-8", compress: true},
	{name: "mark.svg", mime: "image/svg+xml", compress: true},
	{name: "emblem.svg", mime: "image/svg+xml", compress: true},
	{name: "logo.png", mime: "image/png", compress: false},
	{name: "favicon.png", mime: "image/png", compress: false},
	{name: "icon-192.png", mime: "image/png", compress: false},
	{name: "icon-512.png", mime: "image/png", compress: false},
	{name: "manifest.webmanifest", mime: "application/manifest+json", compress: true},
	{name: "fonts/inter.woff2", mime: "font/woff2", compress: false},
	{name: "fonts/alfa-slab-one.woff2", mime: "font/woff2", compress: false},
	{name: "fonts/ibm-plex-mono-400.woff2", mime: "font/woff2", compress: false},
	{name: "fonts/ibm-plex-mono-500.woff2", mime: "font/woff2", compress: false},
}

var serviceWorkerSpec = assetSpec{
	name:     "sw.js",
	mime:     "text/javascript; charset=utf-8",
	compress: true,
}

// Asset represents one embedded or generated static asset with its content hash and optional compressed form.
type Asset struct {
	Name    string
	MIME    string
	Raw     []byte
	Gzip    []byte
	Version string
	URL     string
}

// ETag returns the quoted strong ETag for this asset version.
func (a *Asset) ETag() string {
	return `"` + a.Version + `"`
}

type assetStore struct {
	byName map[string]*Asset
	list   []*Asset
	sw     *Asset
	marks  map[string]template.HTML
}

var (
	skipPrecompressAssets atomic.Bool
	getAssets             = sync.OnceValue(buildAssets)
)

// SetPrecompressAssets controls whether embedded static assets pre-allocate
// gzip buffers when the asset store is built. Defaults to true (used by the
// Hub). Loopback-only desktop UI processes can call SetPrecompressAssets(false)
// at startup before serving any requests to avoid allocating gzip copies.
func SetPrecompressAssets(enabled bool) {
	skipPrecompressAssets.Store(!enabled)
}

func buildAssets() assetStore {
	fontBytes := make([][]byte, 0, 4)
	rawByName := make(map[string][]byte, len(staticAssetSpecs))
	for _, spec := range staticAssetSpecs {
		data, err := embeddedStatic.ReadFile("static/" + spec.name)
		if err != nil {
			panic(fmt.Sprintf("webviews: missing embedded static asset %q: %v", spec.name, err))
		}
		rawByName[spec.name] = data
		if strings.HasPrefix(spec.name, "fonts/") {
			fontBytes = append(fontBytes, data)
		}
	}

	byName := make(map[string]*Asset, len(staticAssetSpecs)+1)
	list := make([]*Asset, 0, len(staticAssetSpecs)+1)

	for _, spec := range staticAssetSpecs {
		raw := rawByName[spec.name]
		h := sha256.New()
		_, _ = h.Write(raw)
		if spec.name == "mixtape.css" {
			for _, f := range fontBytes {
				_, _ = h.Write(f)
			}
		}
		version := hex8(h.Sum(nil))
		a := newAsset(spec.name, spec.mime, raw, version, spec.compress)
		byName[a.Name] = a
		list = append(list, a)
	}

	spriteBytes := []byte(Sprite())
	spriteSum := sha256.Sum256(spriteBytes)
	spriteAsset := newAsset("icons.svg", "image/svg+xml", spriteBytes, hex8(spriteSum[:]), true)
	byName[spriteAsset.Name] = spriteAsset
	list = append(list, spriteAsset)

	swRaw, err := embeddedStatic.ReadFile("static/" + serviceWorkerSpec.name)
	if err != nil {
		panic(fmt.Sprintf("webviews: missing embedded service worker %q: %v", serviceWorkerSpec.name, err))
	}
	swSum := sha256.Sum256(swRaw)
	sw := newAsset(serviceWorkerSpec.name, serviceWorkerSpec.mime, swRaw, hex8(swSum[:]), serviceWorkerSpec.compress)

	marks := make(map[string]template.HTML, len(spriteMarks))
	href := spriteAsset.URL
	for _, k := range kernel.AllHarnesses() {
		id := SpriteID(k)
		if _, exists := marks[id]; !exists {
			marks[id] = SpriteUse(href, id)
		}
	}
	marks["all"] = SpriteUse(href, "all")

	return assetStore{
		byName: byName,
		list:   list,
		sw:     sw,
		marks:  marks,
	}
}

func newAsset(name, mime string, raw []byte, version string, compress bool) *Asset {
	var gz []byte
	if compress && !skipPrecompressAssets.Load() {
		if compressed, ok := gzipBytes(raw); ok && len(compressed) < len(raw) {
			gz = compressed
		}
	}
	return &Asset{
		Name:    name,
		MIME:    mime,
		Raw:     raw,
		Gzip:    gz,
		Version: version,
		URL:     "/static/" + version + "/" + name,
	}
}

func hex8(digest []byte) string {
	if len(digest) < 4 {
		return "00000000"
	}
	return hex.EncodeToString(digest[:4])
}

func gzipBytes(in []byte) ([]byte, bool) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, false
	}
	if _, err := zw.Write(in); err != nil {
		if closeErr := zw.Close(); closeErr != nil {
			return nil, false
		}
		return nil, false
	}
	if err := zw.Close(); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// AssetURL returns the content-hashed URL `/static/<version>/<name>` for an embedded asset,
// or `/static/missing` if the name is unknown.
func AssetURL(name string) string {
	if a, ok := getAssets().byName[name]; ok {
		return a.URL
	}
	return "/static/missing"
}

// AssetURLWithBase returns the content-hashed URL for an embedded asset, prefixed
// with base when base is a valid `/<64-lowercase-hex>` prefix.
func AssetURLWithBase(base, name string) string {
	return Route(base, AssetURL(name))
}

// LookupAsset returns the embedded Asset metadata by name, or nil if unknown.
func LookupAsset(name string) *Asset {
	return getAssets().byName[name]
}

// ServiceWorkerAsset returns the embedded sw.js asset.
func ServiceWorkerAsset() *Asset {
	return getAssets().sw
}

// AllAssets returns every static asset served under /static/ (excluding sw.js).
func AllAssets() []*Asset {
	src := getAssets().list
	out := make([]*Asset, len(src))
	copy(out, src)
	return out
}

// AgentMarkSVG returns the sprite-backed <svg><use .../></svg> mark for a harness.
func AgentMarkSVG(kind kernel.HarnessKind) template.HTML {
	return getAssets().marks[SpriteID(kind)]
}

// AgentMarkSVGWithBase returns the sprite-backed mark for a harness with the
// sprite href prefixed by base when base is a valid `/<64-lowercase-hex>` prefix.
func AgentMarkSVGWithBase(base string, kind kernel.HarnessKind) template.HTML {
	safeBase := NormalizeBase(base)
	if safeBase == "" {
		return AgentMarkSVG(kind)
	}
	return SpriteUse(AssetURLWithBase(safeBase, "icons.svg"), SpriteID(kind))
}

// AllAgentsMarkSVG returns the sprite-backed "every agent" sparkles mark.
func AllAgentsMarkSVG() template.HTML {
	return getAssets().marks["all"]
}

// AllAgentsMarkSVGWithBase returns the sprite-backed "every agent" mark with the
// sprite href prefixed by base when base is a valid `/<64-lowercase-hex>` prefix.
func AllAgentsMarkSVGWithBase(base string) template.HTML {
	safeBase := NormalizeBase(base)
	if safeBase == "" {
		return AllAgentsMarkSVG()
	}
	return SpriteUse(AssetURLWithBase(safeBase, "icons.svg"), "all")
}

func isHex8(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func notModified(h http.Header, a *Asset) bool {
	for _, raw := range h.Values("If-None-Match") {
		for _, part := range strings.Split(raw, ",") {
			tag := strings.TrimSpace(part)
			tag = strings.TrimPrefix(tag, "W/")
			tag = strings.Trim(tag, `"`)
			if tag == "*" || tag == a.Version {
				return true
			}
		}
	}
	return false
}

// preferredEncoding returns "gzip" whenever the client accepts gzip with q > 0
// and a precomputed gzip representation exists (even for "br, gzip" or
// "gzip, deflate, br"), and "" (identity) otherwise.
func preferredEncoding(h http.Header, hasGzip bool) string {
	if !hasGzip {
		return ""
	}
	accepted := false
	for _, raw := range h.Values("Accept-Encoding") {
		for _, part := range strings.Split(raw, ",") {
			segs := strings.Split(part, ";")
			coding := strings.ToLower(strings.TrimSpace(segs[0]))
			if coding != "gzip" {
				continue
			}
			q := 1.0
			for _, p := range segs[1:] {
				p = strings.TrimSpace(p)
				if qStr, ok := strings.CutPrefix(p, "q="); ok {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(qStr), 64); err == nil {
						q = parsed
					}
				}
			}
			if q <= 0 {
				accepted = false
			} else {
				accepted = true
			}
		}
	}
	if accepted {
		return "gzip"
	}
	return ""
}

func serveAsset(w http.ResponseWriter, r *http.Request, a *Asset, cacheControl string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", a.ETag())
	if len(a.Gzip) > 0 {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if notModified(r.Header, a) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", a.MIME)
	body := a.Raw
	if preferredEncoding(r.Header, len(a.Gzip) > 0) == "gzip" {
		w.Header().Set("Content-Encoding", "gzip")
		body = a.Gzip
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		if _, err := w.Write(body); err != nil {
			return
		}
	}
}

// ResolveStatic resolves a `/static/...` URL path to its embedded Asset and
// appropriate Cache-Control header (`CacheImmutable` when versioned & current,
// including `fonts/*` under `mixtape.css`'s version; `CacheNoCache` otherwise).
func ResolveStatic(urlPath string) (asset *Asset, cacheControl string, ok bool) {
	path := strings.TrimPrefix(urlPath, "/static/")
	store := getAssets()
	if version, name, hasSlash := strings.Cut(path, "/"); hasSlash && isHex8(version) {
		if a, found := store.byName[name]; found {
			cssVer := ""
			if css, hasCSS := store.byName["mixtape.css"]; hasCSS {
				cssVer = css.Version
			}
			current := version == a.Version || (strings.HasPrefix(name, "fonts/") && version == cssVer)
			cc := CacheNoCache
			if current {
				cc = CacheImmutable
			}
			return a, cc, true
		}
	}
	if a, found := store.byName[path]; found {
		return a, CacheNoCache, true
	}
	return nil, "", false
}

// ServeStatic handles GET/HEAD `/static/<version>/<name>` (immutable when current,
// including `fonts/*` under `mixtape.css`'s version) and `/static/<name>` (ETag revalidated).
func ServeStatic(w http.ResponseWriter, r *http.Request) {
	if a, cc, ok := ResolveStatic(r.URL.Path); ok {
		serveAsset(w, r, a, cc)
		return
	}
	http.Error(w, "Not in the mixtape.", http.StatusNotFound)
}

// ServeServiceWorker serves `/sw.js` with `Cache-Control: no-cache` and ETag validation.
func ServeServiceWorker(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, getAssets().sw, CacheNoCache)
}
