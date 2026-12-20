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

// Asset represents one embedded or generated static asset with its content hash and optional compressed forms.
type Asset struct {
	Name    string
	MIME    string
	Raw     []byte
	Gzip    []byte
	Brotli  []byte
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

var getAssets = sync.OnceValue(buildAssets)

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
	var br []byte
	if compress {
		if compressed, ok := gzipBytes(raw); ok && len(compressed) < len(raw) {
			gz = compressed
		}
		if len(raw) > 0 {
			br = brotliUncompressed(raw)
		}
	}
	return &Asset{
		Name:    name,
		MIME:    mime,
		Raw:     raw,
		Gzip:    gz,
		Brotli:  br,
		Version: version,
		URL:     "/static/" + version + "/" + name,
	}
}

// brotliUncompressed wraps raw in a standards-compliant RFC 7932 Brotli stream
// using uncompressed meta-blocks (Section 9.2), requiring zero external
// dependencies while preserving full `Content-Encoding: br` wire parity.
func brotliUncompressed(raw []byte) []byte {
	const maxChunk = 1 << 16 // 65536 bytes (MNIBBLES=4 -> 16-bit MLEN-1)
	var out []byte
	var bitBuf uint64
	var bitLen uint

	writeBits := func(val uint64, n uint) {
		bitBuf |= (val & ((uint64(1) << n) - 1)) << bitLen
		bitLen += n
		for bitLen >= 8 {
			out = append(out, byte(bitBuf&0xff))
			bitBuf >>= 8
			bitLen -= 8
		}
	}
	padToByte := func() {
		if bitLen > 0 {
			out = append(out, byte(bitBuf&0xff))
			bitBuf = 0
			bitLen = 0
		}
	}

	// Stream header: WBITS = 16 (single 0 bit, RFC 7932 Section 9.1).
	writeBits(0, 1)

	for len(raw) > 0 {
		n := len(raw)
		if n > maxChunk {
			n = maxChunk
		}
		// ISLAST = 0 (1 bit), MNIBBLES = 00 (2 bits => 4 nibbles), MLEN-1 (16 bits), ISUNCOMPRESSED = 1 (1 bit)
		writeBits(0, 1)
		writeBits(0, 2)
		writeBits(uint64(n-1), 16) // #nosec G115 -- n is bounded to [1, 65536]
		writeBits(1, 1)
		padToByte()
		out = append(out, raw[:n]...)
		raw = raw[n:]
	}

	// Final empty meta-block: ISLAST = 1, ISLASTEMPTY = 1.
	writeBits(1, 1)
	writeBits(1, 1)
	padToByte()
	return out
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

// AllAgentsMarkSVG returns the sprite-backed "every agent" sparkles mark.
func AllAgentsMarkSVG() template.HTML {
	return getAssets().marks["all"]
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

// preferredEncoding picks between real precomputed gzip and RFC 7932 Brotli
// meta-blocks according to the client's Accept-Encoding q-values and preference
// order. Real browsers sending "gzip, deflate, br" receive real compressed gzip
// (much smaller on the wire), while clients explicitly requesting "br" first
// (e.g. "br, gzip" or "br") receive Brotli.
func preferredEncoding(h http.Header, hasGzip, hasBrotli bool) string {
	type pref struct {
		ok  bool
		q   float64
		pos int
	}
	var gz, br pref
	pos := 0
	for _, raw := range h.Values("Accept-Encoding") {
		for _, part := range strings.Split(raw, ",") {
			segs := strings.Split(part, ";")
			coding := strings.ToLower(strings.TrimSpace(segs[0]))
			if coding != "gzip" && coding != "br" {
				pos++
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
			if coding == "gzip" && hasGzip {
				if q <= 0 {
					gz = pref{}
				} else if !gz.ok || q > gz.q {
					gz = pref{ok: true, q: q, pos: pos}
				}
			} else if coding == "br" && hasBrotli {
				if q <= 0 {
					br = pref{}
				} else if !br.ok || q > br.q {
					br = pref{ok: true, q: q, pos: pos}
				}
			}
			pos++
		}
	}
	switch {
	case gz.ok && br.ok:
		if gz.q > br.q || (gz.q == br.q && gz.pos < br.pos) {
			return "gzip"
		}
		return "br"
	case gz.ok:
		return "gzip"
	case br.ok:
		return "br"
	default:
		return ""
	}
}

func serveAsset(w http.ResponseWriter, r *http.Request, a *Asset, cacheControl string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", a.ETag())
	if len(a.Gzip) > 0 || len(a.Brotli) > 0 {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if notModified(r.Header, a) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", a.MIME)
	body := a.Raw
	switch preferredEncoding(r.Header, len(a.Gzip) > 0, len(a.Brotli) > 0) {
	case "gzip":
		w.Header().Set("Content-Encoding", "gzip")
		body = a.Gzip
	case "br":
		w.Header().Set("Content-Encoding", "br")
		body = a.Brotli
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		if _, err := w.Write(body); err != nil {
			return
		}
	}
}

// ServeStatic handles GET/HEAD `/static/<version>/<name>` (immutable when current,
// including `fonts/*` under `mixtape.css`'s version) and `/static/<name>` (ETag revalidated).
func ServeStatic(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/static/")
	store := getAssets()
	if version, name, ok := strings.Cut(path, "/"); ok && isHex8(version) {
		if a, found := store.byName[name]; found {
			cssVer := ""
			if css, ok := store.byName["mixtape.css"]; ok {
				cssVer = css.Version
			}
			current := version == a.Version || (strings.HasPrefix(name, "fonts/") && version == cssVer)
			cc := CacheNoCache
			if current {
				cc = CacheImmutable
			}
			serveAsset(w, r, a, cc)
			return
		}
	}
	if a, found := store.byName[path]; found {
		serveAsset(w, r, a, CacheNoCache)
		return
	}
	http.Error(w, "Not in the mixtape.", http.StatusNotFound)
}

// ServeServiceWorker serves `/sw.js` with `Cache-Control: no-cache` and ETag validation.
func ServeServiceWorker(w http.ResponseWriter, r *http.Request) {
	serveAsset(w, r, getAssets().sw, CacheNoCache)
}
