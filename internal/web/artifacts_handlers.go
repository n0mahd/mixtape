package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/pbkdf2"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	// DefaultArtifactPublicBind is the default loopback address for the isolated
	// public artifact listener.
	DefaultArtifactPublicBind = "127.0.0.1:8787"

	// ArtifactSandboxHubCSP enforces opaque-origin sandboxing for Hub previews (/a/*).
	// Never includes allow-same-origin.
	ArtifactSandboxHubCSP = "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'self'"
	// ArtifactSandboxSharedCSP enforces opaque-origin sandboxing for share links (/s/*).
	// Never includes allow-same-origin.
	ArtifactSandboxSharedCSP = "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'none'"

	artifactGrantSecs     uint64 = 12 * 3600
	artifactPBKDF2Rounds  uint32 = 600_000
	artifactMaxAttempts          = 5
	artifactAttemptWin           = 15 * time.Minute
	artifactCacheCap             = 256
	artifactVersionsShown uint32 = 50
	artifactProbeTimeout         = 5 * time.Second
	artifactProbeMaxBytes        = 256
)

// ArtifactSurface distinguishes Hub preview, dedicated custom domain, and share link serving.
type ArtifactSurface int

const (
	// SurfaceHub serves previews at /a/<site>/... inside the Hub.
	SurfaceHub ArtifactSurface = iota + 1
	// SurfaceDedicated serves public artifacts on a dedicated custom domain.
	SurfaceDedicated
	// SurfaceSharedPath serves share links at /s/<token>/... on the share host.
	SurfaceSharedPath
)

// ArtifactConfig holds public artifact listener & share-link origin configuration.
type ArtifactConfig struct {
	PublicURL   string
	Bind        string
	DNSResolver string
}

// PublicOrigin returns the normalized public origin for share links if configured.
func (c ArtifactConfig) PublicOrigin() string {
	u, err := url.Parse(strings.TrimSpace(c.PublicURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host
}

// PublicHost returns the lowercased hostname of PublicURL, if configured.
func (c ArtifactConfig) PublicHost() string {
	u, err := url.Parse(strings.TrimSpace(c.PublicURL))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// Listener reports whether a public artifact listener bind address is active.
func (c ArtifactConfig) Listener() bool {
	return strings.TrimSpace(c.Bind) != ""
}

// PublicListenerControl manages live start/rebind/stop of the isolated public artifact listener.
type PublicListenerControl interface {
	Apply(ctx context.Context, addr *netip.AddrPort) error
}

// ArtifactRuntime holds manifest caching, live public config, share unlock rate
// limiting, and concurrency bounds for artifact serving.
type ArtifactRuntime struct {
	mu                sync.RWMutex
	cfg               ArtifactConfig
	bindFromFile      bool
	publicURLFromFile bool
	ctrl              PublicListenerControl

	cacheMu    sync.Mutex
	cacheGen   uint64
	manifests  map[string]*artifacts.VersionManifest
	attemptsMu sync.Mutex
	attempts   map[string][]time.Time
	unlockSem  chan struct{}
}

// NewArtifactRuntime initializes an ArtifactRuntime with cfg.
func NewArtifactRuntime(cfg ArtifactConfig) *ArtifactRuntime {
	return &ArtifactRuntime{
		cfg:       cfg,
		manifests: make(map[string]*artifacts.VersionManifest),
		attempts:  make(map[string][]time.Time),
		unlockSem: make(chan struct{}, 2),
	}
}

// Config returns a copy of the current ArtifactConfig.
func (rt *ArtifactRuntime) Config() ArtifactConfig {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.cfg
}

// SetConfig replaces the live ArtifactConfig.
func (rt *ArtifactRuntime) SetConfig(cfg ArtifactConfig) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.cfg = cfg
}

// SetFileLocks marks which public artifact fields are locked by hub.toml.
func (rt *ArtifactRuntime) SetFileLocks(bindFromFile, publicURLFromFile bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.bindFromFile = bindFromFile
	rt.publicURLFromFile = publicURLFromFile
}

// FileLocks reports whether bind and/or public_url are locked by hub.toml.
func (rt *ArtifactRuntime) FileLocks() (bindFromFile, publicURLFromFile bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.bindFromFile, rt.publicURLFromFile
}

// SetListenerControl wires live start/rebind/stop control.
func (rt *ArtifactRuntime) SetListenerControl(ctrl PublicListenerControl) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.ctrl = ctrl
}

// ListenerControl returns the configured PublicListenerControl (may be nil).
func (rt *ArtifactRuntime) ListenerControl() PublicListenerControl {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.ctrl
}

type persistedArtifactPublic struct {
	Bind      string `json:"bind,omitempty"`
	PublicURL string `json:"public_url,omitempty"`
}

// LoadPersistedSettings merges UI-saved public settings from `<stateDir>/artifacts/public.json`
// into rt when not locked by hub.toml.
func (rt *ArtifactRuntime) LoadPersistedSettings(stateDir, _ string, _ artifacts.ArtifactStore) {
	p := filepath.Join(stateDir, "artifacts", "public.json")
	raw, err := safefs.ReadBoundedRegular(p, 64*1024)
	if err != nil {
		return
	}
	var saved persistedArtifactPublic
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.bindFromFile && rt.cfg.Bind == "" && saved.Bind != "" {
		rt.cfg.Bind = saved.Bind
	}
	if !rt.publicURLFromFile && rt.cfg.PublicURL == "" && saved.PublicURL != "" {
		rt.cfg.PublicURL = saved.PublicURL
	}
}

func (rt *ArtifactRuntime) cachedManifest(st artifacts.ArtifactStore, slug artifacts.SiteSlug, v artifacts.VersionNo) (*artifacts.VersionManifest, error) {
	gen := st.Generation()
	key := slug.String() + ":" + v.String()

	rt.cacheMu.Lock()
	if rt.cacheGen != gen {
		rt.cacheGen = gen
		rt.manifests = make(map[string]*artifacts.VersionManifest)
	}
	if m, ok := rt.manifests[key]; ok {
		rt.cacheMu.Unlock()
		return m, nil
	}
	rt.cacheMu.Unlock()

	m, err := st.Manifest(slug, v)
	if err != nil || m == nil {
		return nil, err
	}

	rt.cacheMu.Lock()
	if rt.cacheGen == gen {
		if len(rt.manifests) >= artifactCacheCap {
			rt.manifests = make(map[string]*artifacts.VersionManifest)
		}
		rt.manifests[key] = m
	}
	rt.cacheMu.Unlock()
	return m, nil
}

func (rt *ArtifactRuntime) allowUnlockAttempt(linkID string) bool {
	rt.attemptsMu.Lock()
	defer rt.attemptsMu.Unlock()
	now := time.Now()
	if len(rt.attempts) > 10_000 {
		for k, times := range rt.attempts {
			var kept []time.Time
			for _, t := range times {
				if now.Sub(t) < artifactAttemptWin {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(rt.attempts, k)
			} else {
				rt.attempts[k] = kept
			}
		}
	}
	prev := rt.attempts[linkID]
	var active []time.Time
	for _, t := range prev {
		if now.Sub(t) < artifactAttemptWin {
			active = append(active, t)
		}
	}
	if len(active) >= artifactMaxAttempts {
		rt.attempts[linkID] = active
		return false
	}
	rt.attempts[linkID] = append(active, now)
	return true
}

// ---------------------------------------------------------------- Crypto Grants & Passwords

func signArtifactMAC(key [32]byte, parts ...[]byte) [32]byte {
	m := hmac.New(sha256.New, key[:])
	for _, p := range parts {
		_, _ = m.Write(p)
	}
	var out [32]byte
	copy(out[:], m.Sum(nil))
	return out
}

func shareGrantMAC(key [32]byte, link artifacts.ShareLink, expiry uint64) [32]byte {
	var expBuf [8]byte
	var epochBuf [4]byte
	binary.BigEndian.PutUint64(expBuf[:], expiry)
	binary.BigEndian.PutUint32(epochBuf[:], link.PwEpoch)
	return signArtifactMAC(key, []byte(link.ID), []byte{0}, expBuf[:], epochBuf[:])
}

func previewGrantMAC(key [32]byte, site string, expiry uint64) [32]byte {
	var expBuf [8]byte
	binary.BigEndian.PutUint64(expBuf[:], expiry)
	return signArtifactMAC(key, []byte("preview:"), []byte(site), []byte{0}, expBuf[:])
}

func encodeArtifactGrant(now uint64, macFn func(uint64) [32]byte) string {
	expiry := now + artifactGrantSecs
	var raw [40]byte
	binary.BigEndian.PutUint64(raw[:8], expiry)
	mac := macFn(expiry)
	copy(raw[8:], mac[:])
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

func verifyArtifactGrant(grant string, now uint64, macFn func(uint64) [32]byte) bool {
	raw, err := base64.RawURLEncoding.DecodeString(grant)
	if err != nil || len(raw) != 40 {
		return false
	}
	expiry := binary.BigEndian.Uint64(raw[:8])
	if expiry <= now || expiry > now+artifactGrantSecs {
		return false
	}
	want := macFn(expiry)
	return subtle.ConstantTimeCompare(raw[8:], want[:]) == 1
}

// MakeShareGrant creates an HMAC-SHA256 unlock grant for link valid for 12 hours.
func MakeShareGrant(key [32]byte, link artifacts.ShareLink, now uint64) string {
	return encodeArtifactGrant(now, func(e uint64) [32]byte {
		return shareGrantMAC(key, link, e)
	})
}

// CheckShareGrant verifies grant in constant time against link and now.
func CheckShareGrant(key [32]byte, link artifacts.ShareLink, grant string, now uint64) bool {
	return verifyArtifactGrant(grant, now, func(e uint64) [32]byte {
		return shareGrantMAC(key, link, e)
	})
}

// MakePreviewGrant creates a domain-separated ("preview:") grant for site.
func MakePreviewGrant(key [32]byte, site string, now uint64) string {
	return encodeArtifactGrant(now, func(e uint64) [32]byte {
		return previewGrantMAC(key, site, e)
	})
}

// CheckPreviewGrant verifies a preview grant for site in constant time.
func CheckPreviewGrant(key [32]byte, site, grant string, now uint64) bool {
	return verifyArtifactGrant(grant, now, func(e uint64) [32]byte {
		return previewGrantMAC(key, site, e)
	})
}

// VerifySharePassword checks password against h using PBKDF2-HMAC-SHA256 in constant time.
func VerifySharePassword(password string, h artifacts.PasswordHash) bool {
	iters := int(h.Iters)
	if iters < 1 {
		iters = 1
	}
	got := pbkdf2.Key([]byte(password), h.Salt[:], iters, 32, sha256.New)
	return subtle.ConstantTimeCompare(got, h.Hash[:]) == 1
}

func hashSharePassword(password string) (artifacts.PasswordHash, error) {
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return artifacts.PasswordHash{}, err
	}
	derived := pbkdf2.Key([]byte(password), salt[:], int(artifactPBKDF2Rounds), 32, sha256.New)
	var hash [32]byte
	copy(hash[:], derived)
	return artifacts.PasswordHash{
		Salt:  artifacts.Hex16(salt),
		Iters: artifactPBKDF2Rounds,
		Hash:  artifacts.Hex32(hash),
	}, nil
}

func validShareTokenShape(t string) bool {
	if len(t) != 43 {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- Sandbox Headers & Fetch-Metadata Gate

func applyArtifactHeaders(surface ArtifactSurface, h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Permissions-Policy", webauth.DefaultPermissionsPolicy)
	switch surface {
	case SurfaceHub:
		h.Set("Content-Security-Policy", ArtifactSandboxHubCSP)
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Cache-Control", "private, no-store")
	case SurfaceDedicated:
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	case SurfaceSharedPath:
		h.Set("Content-Security-Policy", ArtifactSandboxSharedCSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
		h.Set("Cache-Control", "private, no-store")
	}
}

func openToArtifactSandbox(reqH, resH http.Header) {
	resH.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if reqH.Get("Origin") == "null" {
		resH.Set("Access-Control-Allow-Origin", "null")
	}
	resH.Add("Vary", "Origin")
}

type hubAdmit int

const (
	admitServe hubAdmit = iota
	admitServeToSandbox
	admitGrant
	admitRefuse
)

func evaluateHubRequest(h http.Header, granted bool, host string) hubAdmit {
	if granted {
		origin := h.Get("Origin")
		if origin == "" || origin == "null" {
			return admitServeToSandbox
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
		if host != "" && strings.EqualFold(trimmed, host) {
			return admitServeToSandbox
		}
		return admitRefuse
	}
	site := h.Get("Sec-Fetch-Site")
	if site == "" {
		return admitServe
	}
	dest := h.Get("Sec-Fetch-Dest")
	navigation := dest == "document" || dest == "iframe" || dest == "frame"
	if navigation && (site == "same-origin" || site == "none") {
		return admitGrant
	}
	return admitRefuse
}

func artifactWantsHTML(h http.Header) bool {
	if dest := h.Get("Sec-Fetch-Dest"); dest != "" {
		return dest == "document" || dest == "iframe" || dest == "frame"
	}
	return strings.Contains(h.Get("Accept"), "text/html")
}

func serveArtifactVersion(
	w http.ResponseWriter,
	r *http.Request,
	st artifacts.ArtifactStore,
	rt *ArtifactRuntime,
	slug artifacts.SiteSlug,
	v artifacts.VersionNo,
	prefix string,
	surface ArtifactSurface,
	immutable bool,
	subPath string,
	openSandbox bool,
) {
	markArtifactPassthrough(w)
	webauth.MarkNoCompress(w)

	manifest, err := rt.cachedManifest(st, slug, v)
	if err != nil || manifest == nil {
		applyArtifactHeaders(surface, w.Header())
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}

	applyArtifactHeaders(surface, w.Header())
	if openSandbox {
		openToArtifactSandbox(r.Header, w.Header())
	}

	res := artifacts.Resolve(manifest.Files, manifest.Config, subPath, artifactWantsHTML(r.Header))
	rawQuery := r.URL.Query().Has("raw")

	switch vRes := res.(type) {
	case artifacts.ResolutionRedirect:
		inside := strings.HasPrefix(vRes.Location, "/") && !strings.HasPrefix(vRes.Location, "//")
		if !inside && surface != SurfaceDedicated {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		loc := vRes.Location
		if inside {
			loc = prefix + vRes.Location
		}
		code := int(vRes.Status)
		if code < 300 || code > 399 {
			code = http.StatusTemporaryRedirect
		}
		w.Header().Set("Location", loc)
		w.WriteHeader(code)
		return
	case artifacts.ResolutionMarkdown:
		entry, ok := manifest.Files[vRes.Path]
		if !ok {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		if rawQuery {
			serveArtifactBlob(w, r, st, entry, http.StatusOK, surface, immutable)
			return
		}
		rc, oErr := st.OpenBlob(entry.Blob)
		if oErr != nil {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		data, rErr := io.ReadAll(io.LimitReader(rc, int64(entry.Size))) // #nosec G115 -- artifact file sizes bounded by core limits
		ignoreErr(rc.Close())
		if rErr != nil {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		title := manifest.Config.Meta.Title
		if title == "" {
			title = vRes.Path.Name()
		}
		rendered := webviews.RenderArtifactMarkdown(string(data))
		doc := fmt.Sprintf("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>%s</title></head><body>%s</body></html>\n", html.EscapeString(title), string(rendered))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			ignoreErr(writeAll(w, []byte(doc)))
		}
		return
	case artifacts.ResolutionFile:
		entry, ok := manifest.Files[vRes.Path]
		if !ok {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		code := int(vRes.Status)
		if code < 200 || code > 599 {
			code = http.StatusOK
		}
		serveArtifactBlob(w, r, st, entry, code, surface, immutable)
		return
	case artifacts.ResolutionListing:
		entries := artifacts.Listing(manifest.Files, vRes.Dir)
		var b strings.Builder
		fmt.Fprintf(&b, "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>/%s</title></head><body><h1>Index of /%s</h1><ul>", html.EscapeString(vRes.Dir), html.EscapeString(vRes.Dir))
		if vRes.Dir != "" {
			b.WriteString(`<li><a href="../">../</a></li>`)
		}
		for _, e := range entries {
			slash := ""
			if e.IsFolder {
				slash = "/"
			}
			fmt.Fprintf(&b, `<li><a href="%s%s">%s%s</a></li>`, url.PathEscape(e.Name), slash, html.EscapeString(e.Name), slash)
		}
		b.WriteString("</ul></body></html>\n")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			ignoreErr(writeAll(w, []byte(b.String())))
		}
		return
	case artifacts.ResolutionNotFound:
		if vRes.Page != nil {
			if entry, ok := manifest.Files[*vRes.Page]; ok {
				serveArtifactBlob(w, r, st, entry, http.StatusNotFound, surface, immutable)
				return
			}
		}
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	default:
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
}

func serveArtifactBlob(w http.ResponseWriter, r *http.Request, st artifacts.ArtifactStore, entry artifacts.FileEntry, status int, surface ArtifactSurface, immutable bool) {
	etag := `"` + entry.Blob.Hex() + `"`
	w.Header().Set("ETag", etag)
	if surface == SurfaceDedicated {
		if immutable {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
	}
	if status == http.StatusOK {
		for _, raw := range r.Header.Values("If-None-Match") {
			for _, part := range strings.Split(raw, ",") {
				tok := strings.TrimSpace(part)
				if tok == etag || tok == "*" {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
	}
	ct := entry.MIME
	if ct == "" {
		ct = "application/octet-stream"
	}
	rc, err := st.OpenBlob(entry.Blob)
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	defer func() { ignoreErr(rc.Close()) }()
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.FormatUint(entry.Size, 10))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, cpErr := io.CopyN(w, rc, int64(entry.Size)) // #nosec G115 -- bounded artifact file size
		ignoreErr(cpErr)
	}
}

// ---------------------------------------------------------------- Hub Preview Handlers (/a/*)

func (s *Server) handleArtifactPreviewRoot(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.ArtifactsActive() == nil {
		s.handleNotFound(w, r)
		return
	}
	site := r.PathValue("site")
	markArtifactPassthrough(w)
	applyArtifactHeaders(SurfaceHub, w.Header())
	slug, err := artifacts.NewSiteSlug(site)
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	http.Redirect(w, r, "/a/"+slug.String()+"/", http.StatusPermanentRedirect) // #nosec G710 -- path-only redirect using validated SiteSlug
}

func (s *Server) handleArtifactPreviewPath(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	seg := r.PathValue("site")
	rest := r.PathValue("rest")

	var (
		siteStr string
		subPath string
		granted bool
	)
	if grant, isGrant := strings.CutPrefix(seg, "~"); isGrant {
		sitePart, tail, hasSlash := strings.Cut(rest, "/")
		if sitePart == "" || !CheckPreviewGrant(st.GrantKey(), sitePart, grant, nowUnix()) {
			markArtifactPassthrough(w)
			applyArtifactHeaders(SurfaceHub, w.Header())
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		if !hasSlash {
			markArtifactPassthrough(w)
			applyArtifactHeaders(SurfaceHub, w.Header())
			if slug, sErr := artifacts.NewSiteSlug(sitePart); sErr == nil {
				http.Redirect(w, r, "/a/~"+grant+"/"+slug.String()+"/", http.StatusPermanentRedirect) // #nosec G710 -- path-only redirect with verified preview grant and SiteSlug
				return
			}
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		siteStr = sitePart
		subPath = "/" + tail
		granted = true
	} else {
		siteStr = seg
		subPath = "/" + rest
	}

	ref, err := artifacts.ParseSiteRef(siteStr)
	if err != nil {
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}

	admit := evaluateHubRequest(r.Header, granted, r.Host)
	switch admit {
	case admitRefuse:
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		writePlain(w, http.StatusForbidden, "Forbidden.\n")
		return
	case admitGrant:
		grant := MakePreviewGrant(st.GrantKey(), siteStr, nowUnix())
		target := "/a/~" + grant + "/" + siteStr + subPath
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		http.Redirect(w, r, target, http.StatusSeeOther) // #nosec G710 -- internal validated /a/~<grant>/<site>/ path
		return
	case admitServe, admitServeToSandbox:
	}

	art, err := st.Get(ref.Slug())
	if err != nil || art == nil || art.DeletedAt != nil {
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	var ver artifacts.VersionNo
	immutable := false
	if v, has := ref.Version(); has {
		ver = v
		immutable = true
	} else if art.Live != nil {
		ver = *art.Live
	} else if art.Latest > 0 {
		ver, _ = artifacts.NewVersionNo(art.Latest)
	} else {
		markArtifactPassthrough(w)
		applyArtifactHeaders(SurfaceHub, w.Header())
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}

	prefix := "/a/" + siteStr
	if granted {
		prefix = "/a/" + seg + "/" + siteStr
	}
	serveArtifactVersion(w, r, st, s.artifacts, art.Slug, ver, prefix, SurfaceHub, immutable, subPath, admit == admitServeToSandbox)
}

func (s *Server) handleShareOnHubNotFound(w http.ResponseWriter, _ *http.Request) {
	markArtifactPassthrough(w)
	applyArtifactHeaders(SurfaceSharedPath, w.Header())
	writePlain(w, http.StatusNotFound, "Not found.\n")
}

// ---------------------------------------------------------------- Isolated Public Listener Handler

type noCookieResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *noCookieResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *noCookieResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.ResponseWriter.Header().Del("Set-Cookie")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noCookieResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// PublicHandler returns an isolated http.Handler for the public artifact listener
// (`artifact_bind` in hub.toml). It exposes ZERO Hub routes, never reads or sets
// session cookies, and serves only public custom domains, wildcard domains,
// `/s/<token>` share links, and `/.well-known/mixtape-artifacts/*`.
func PublicHandler(s *hubapi.State, rt *ArtifactRuntime) http.Handler {
	return http.HandlerFunc(func(rawW http.ResponseWriter, r *http.Request) {
		w := &noCookieResponseWriter{ResponseWriter: rawW}
		st := s.ArtifactsActive()
		if st == nil {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		host := normalizedHost(r.Host)
		path := r.URL.Path
		shareHost := rt.Config().PublicHost()
		onShareHost := shareHost != "" && strings.EqualFold(shareHost, host)

		if rest, ok := strings.CutPrefix(path, "/.well-known/mixtape-artifacts/"); ok {
			if r.Method != http.MethodGet {
				writePlain(w, http.StatusNotFound, "Not found.\n")
				return
			}
			handlePublicWellKnown(w, r, st, rt, rest)
			return
		}

		if r.Method == http.MethodPost {
			if onShareHost {
				if rest, ok := strings.CutPrefix(path, "/s/"); ok {
					if token, hasUnlock := strings.CutSuffix(rest, "/__unlock"); hasUnlock {
						handlePublicShareUnlock(w, r, st, rt, token)
						return
					}
				}
			}
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writePlain(w, http.StatusNotFound, "Not found.\n")
			return
		}
		if onShareHost {
			handlePublicShare(w, r, st, rt, path)
			return
		}
		handlePublicDomain(w, r, st, rt, host, path)
	})
}

func normalizedHost(raw string) string {
	h := raw
	if strings.HasPrefix(h, "[") {
		if idx := strings.IndexByte(h, ']'); idx >= 0 {
			h = h[1:idx]
		}
	} else if idx := strings.IndexByte(h, ':'); idx >= 0 {
		h = h[:idx]
	}
	return strings.ToLower(strings.TrimRight(h, "."))
}

func handlePublicWellKnown(w http.ResponseWriter, r *http.Request, st artifacts.ArtifactStore, rt *ArtifactRuntime, rest string) {
	if rest == "ask" {
		domain := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("domain")))
		if domain != "" && domain == rt.Config().PublicHost() {
			writePlain(w, http.StatusOK, "ok\n")
			return
		}
		if domains, err := st.Domains(); err == nil {
			for _, d := range domains {
				if d.Status.Serves() && strings.EqualFold(d.Name.Display(), domain) {
					writePlain(w, http.StatusOK, "ok\n")
					return
				}
			}
		}
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	host := normalizedHost(r.Host)
	if domains, err := st.Domains(); err == nil {
		for _, d := range domains {
			if d.Challenge != rest {
				continue
			}
			matched := false
			switch v := d.Name.Value.(type) {
			case artifacts.DomainExact:
				matched = strings.EqualFold(v.Name, host)
			case artifacts.DomainWildcard:
				if prefix, ok := strings.CutSuffix(host, "."+v.Base); ok && prefix != "" && !strings.Contains(prefix, ".") {
					matched = true
				}
			}
			if matched {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusOK)
				_, wErr := w.Write([]byte(d.Challenge))
				ignoreErr(wErr)
				return
			}
		}
	}
	writePlain(w, http.StatusNotFound, "Not found.\n")
}

func findLiveShare(st artifacts.ArtifactStore, token string) (*artifacts.ShareMatch, *artifacts.Artifact, bool) {
	if !validShareTokenShape(token) {
		return nil, nil, false
	}
	hash := sha256.Sum256([]byte(token))
	match, err := st.FindShare(hash)
	if err != nil || match == nil {
		return nil, nil, false
	}
	art, err := st.Get(match.Slug)
	if err != nil || art == nil || art.DeletedAt != nil || !match.Link.Live(nowUnix()) {
		return nil, nil, false
	}
	return match, art, true
}

func renderShareUnlockPage(w http.ResponseWriter, token string, status int, errMsg string) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	errHTML := ""
	if errMsg != "" {
		errHTML = `<p role="alert">` + html.EscapeString(errMsg) + `</p>`
	}
	doc := fmt.Sprintf(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Password needed</title></head><body><h1>Password needed</h1>%s<form method="post" action="/s/%s/__unlock"><label>Password <input type="password" name="password" required autofocus></label><button type="submit">Open</button></form></body></html>`, errHTML, html.EscapeString(token))
	ignoreErr(writeAll(w, []byte(doc)))
}

func handlePublicShareUnlock(w http.ResponseWriter, r *http.Request, st artifacts.ArtifactStore, rt *ArtifactRuntime, token string) {
	match, _, ok := findLiveShare(st, token)
	if !ok || match.Link.Password == nil {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	if !rt.allowUnlockAttempt(match.Link.ID) {
		renderShareUnlockPage(w, token, http.StatusTooManyRequests, "Too many attempts. Wait 15 minutes and try again.")
		return
	}
	form, err := readBoundedForm(r, 4096)
	if err != nil {
		renderShareUnlockPage(w, token, http.StatusBadRequest, "Invalid request.")
		return
	}
	rt.unlockSem <- struct{}{}
	valid := VerifySharePassword(form.Get("password"), *match.Link.Password)
	<-rt.unlockSem
	if !valid {
		renderShareUnlockPage(w, token, http.StatusForbidden, "That password isn't right.")
		return
	}
	grant := MakeShareGrant(st.GrantKey(), match.Link, nowUnix())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/s/"+token+"/~"+grant+"/", http.StatusSeeOther) // #nosec G710 -- validated share grant path
}

func handlePublicShare(w http.ResponseWriter, r *http.Request, st artifacts.ArtifactStore, rt *ArtifactRuntime, path string) {
	rest, ok := strings.CutPrefix(path, "/s/")
	if !ok {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	token, after, hasSlash := strings.Cut(rest, "/")
	match, art, found := findLiveShare(st, token)
	if !found {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	if !hasSlash {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, "/s/"+token+"/", http.StatusPermanentRedirect) // #nosec G710 -- path-only redirect using verified live share token
		return
	}
	var prefix, sub string
	if match.Link.Password != nil {
		if grantRest, hasTilde := strings.CutPrefix(after, "~"); hasTilde {
			grant, tail, _ := strings.Cut(grantRest, "/")
			if CheckShareGrant(st.GrantKey(), match.Link, grant, nowUnix()) {
				prefix = "/s/" + token + "/~" + grant
				sub = "/" + tail
			}
		}
		if prefix == "" {
			if after == "" {
				renderShareUnlockPage(w, token, http.StatusOK, "")
				return
			}
			http.Redirect(w, r, "/s/"+token+"/", http.StatusSeeOther) // #nosec G710 -- path-only redirect using verified live share token
			return
		}
	} else {
		prefix = "/s/" + token
		sub = "/" + after
	}
	var ver artifacts.VersionNo
	immutable := false
	if match.Link.Version != nil {
		ver = *match.Link.Version
		immutable = true
	} else if art.Live != nil {
		ver = *art.Live
	} else {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	serveArtifactVersion(w, r, st, rt, art.Slug, ver, prefix, SurfaceSharedPath, immutable, sub, true)
}

func handlePublicDomain(w http.ResponseWriter, r *http.Request, st artifacts.ArtifactStore, rt *ArtifactRuntime, host, path string) {
	domains, err := st.Domains()
	if err != nil {
		writePlain(w, http.StatusNotFound, "Not found.\n")
		return
	}
	for _, d := range domains {
		if !d.Status.Serves() {
			continue
		}
		switch dn := d.Name.Value.(type) {
		case artifacts.DomainExact:
			if strings.EqualFold(dn.Name, host) {
				if ta, ok := d.Target.Value.(artifacts.DomainTargetArtifact); ok {
					art, gErr := st.Get(ta.Slug)
					if gErr == nil && art != nil && art.Visibility == artifacts.VisibilityPublic && art.DeletedAt == nil && art.Live != nil {
						serveArtifactVersion(w, r, st, rt, art.Slug, *art.Live, "", SurfaceDedicated, false, path, false)
						return
					}
				}
			}
		case artifacts.DomainWildcard:
			suffix := "." + strings.ToLower(dn.Base)
			if label, ok := strings.CutSuffix(host, suffix); ok && !strings.Contains(label, ".") {
				ref, pErr := artifacts.ParseSiteRef(label)
				if pErr == nil {
					art, gErr := st.Get(ref.Slug())
					if gErr == nil && art != nil && art.Visibility == artifacts.VisibilityPublic && art.DeletedAt == nil {
						var ver artifacts.VersionNo
						imm := false
						if v, has := ref.Version(); has && art.ServesPublicly(v) {
							ver = v
							imm = true
						} else if !has && art.Live != nil {
							ver = *art.Live
						}
						if ver != 0 {
							serveArtifactVersion(w, r, st, rt, art.Slug, ver, "", SurfaceDedicated, imm, path, false)
							return
						}
					}
				}
			}
		}
	}
	writePlain(w, http.StatusNotFound, "Not found.\n")
}

// ---------------------------------------------------------------- Hub Artifacts Management Pages

func (s *Server) handleArtifactsPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/artifacts", "", s.handleArtifactsPageInner)
}

func (s *Server) handleArtifactsPageInner(w http.ResponseWriter, r *http.Request) {
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePageForRequest(r, "/artifacts", "Artifacts", frame)
	st := s.state.ArtifactsActive()
	if st == nil {
		s.renderPageForRequest(w, r, "artifacts_off.html", page, webviews.ArtifactsOffPage{Page: page})
		return
	}
	activeList, listErr := st.List(false)
	ignoreErr(listErr)
	deletedList, delErr := st.List(true)
	ignoreErr(delErr)
	filter := strings.TrimSpace(r.URL.Query().Get("filter"))
	if filter != "private" && filter != "public" && filter != "shared" {
		filter = "all"
	}
	var rows []webviews.ArtifactListRow
	var deleted []webviews.DeletedArtifactRow
	for _, a := range deletedList {
		if a.DeletedAt == nil {
			continue
		}
		title := a.Title
		if title == "" {
			title = a.Slug.String()
		}
		deleted = append(deleted, webviews.DeletedArtifactRow{
			Title:   title,
			Slug:    a.Slug.String(),
			Deleted: formatDay(*a.DeletedAt),
		})
	}
	now := nowUnix()
	for _, a := range activeList {
		title := a.Title
		if title == "" {
			title = a.Slug.String()
		}
		shares, shErr := st.Shares(a.Slug)
		ignoreErr(shErr)
		liveShares := 0
		for _, sh := range shares {
			if sh.Live(now) {
				liveShares++
			}
		}
		vis := a.Visibility.Effective()
		keep := true
		switch filter {
		case "private":
			keep = vis == artifacts.VisibilityPrivate
		case "public":
			keep = vis == artifacts.VisibilityPublic
		case "shared":
			keep = liveShares > 0
		}
		if !keep {
			continue
		}
		var live string
		switch {
		case a.Live != nil && a.Preview != nil:
			live = fmt.Sprintf("v%s live · v%s in preview", a.Live.String(), a.Preview.String())
		case a.Live != nil:
			live = "v" + a.Live.String() + " live"
		case a.Preview != nil:
			live = "v" + a.Preview.String() + " in preview"
		default:
			live = "no version yet"
		}
		rows = append(rows, webviews.ArtifactListRow{
			Href:    "/artifacts/" + a.Slug.String(),
			Title:   title,
			Slug:    a.Slug.String(),
			Live:    live,
			Updated: formatDay(a.UpdatedAt),
			Vis:     string(vis),
			Shares:  liveShares,
		})
	}
	domains, domErr := st.Domains()
	ignoreErr(domErr)
	page.Totals = webviews.Plural(len(activeList), "artifact", "artifacts")
	emptyLine := "Nothing published yet. Use Upload HTML / files, Upload folder, or drop files above."
	if len(activeList) > 0 {
		emptyLine = "None match this filter."
	}
	flashText := ""
	switch r.URL.Query().Get("flash") {
	case "deleted":
		flashText = "Moved to Recently deleted. Restore it within 30 days."
	case "restored":
		flashText = "Restored."
	}
	s.renderPageForRequest(w, r, "artifacts.html", page, webviews.ArtifactsPage{
		Page:         page,
		Flash:        flashText,
		Usage:        humanBytes(st.UsageBytes()),
		Quota:        humanBytes(st.QuotaBytes()),
		DomainsCount: len(domains),
		Filters: []webviews.ArtifactFilterLink{
			{Href: "/artifacts", Label: "All", Active: filter == "all"},
			{Href: "/artifacts?filter=private", Label: "Private", Active: filter == "private"},
			{Href: "/artifacts?filter=public", Label: "Public", Active: filter == "public"},
			{Href: "/artifacts?filter=shared", Label: "Shared", Active: filter == "shared"},
		},
		EmptyLine: emptyLine,
		Rows:      rows,
		Deleted:   deleted,
	})
}

func (s *Server) handleArtifactDetailPage(w http.ResponseWriter, r *http.Request) {
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	tab := r.URL.Query().Get("tab")
	if tab == "" {
		tab = "preview"
	}
	s.renderArtifactDetail(w, r, slug, tab, "")
}

func (s *Server) renderArtifactDetail(w http.ResponseWriter, r *http.Request, slug artifacts.SiteSlug, tab, newLink string) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.handleNotFound(w, r)
		return
	}
	art, err := st.Get(slug)
	if err != nil || art == nil {
		s.handleNotFound(w, r)
		return
	}
	frame, fErr := s.state.Frame()
	if fErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	title := art.Title
	if title == "" {
		title = slug.String()
	}
	page := s.buildFramePage(r.Header, "/artifacts", title, frame)
	page.BackHref = "/artifacts"
	page.IsDetail = true
	flashText := ""
	switch r.URL.Query().Get("flash") {
	case "published":
		flashText = "Published."
	case "published_preview":
		flashText = "Published to Preview. Review it below, then promote it when ready."
	case "promoted":
		flashText = "That version is live now."
	case "comment":
		flashText = "Comment added."
	case "revoked":
		flashText = "Link revoked. It stopped working at once."
	case "public":
		flashText = "Public now."
	case "private":
		flashText = "Private now."
	case "deleted":
		flashText = "Deleted."
	case "restored":
		flashText = "Restored."
	case "attached":
		flashText = "Domain attached."
	case "resolved":
		flashText = "Comment resolved."
	case "reopened":
		flashText = "Comment reopened."
	}
	markFramesSelf(w)

	shown := 0
	var askedVer artifacts.VersionNo
	var shownVer artifacts.VersionNo
	if rawV := strings.TrimSpace(r.URL.Query().Get("v")); rawV != "" {
		if n, pErr := strconv.ParseUint(rawV, 10, 32); pErr == nil && n > 0 && uint32(n) <= art.Latest {
			if vn, okV := artifacts.NewVersionNo(uint32(n)); okV {
				askedVer = vn
				shownVer = vn
				shown = int(vn)
			}
		}
	}
	if shownVer == 0 {
		if art.Live != nil {
			shownVer = *art.Live
			shown = int(shownVer)
		} else if art.Preview != nil {
			shownVer = *art.Preview
			shown = int(shownVer)
		} else if art.Latest > 0 {
			shownVer, _ = artifacts.NewVersionNo(art.Latest)
			shown = int(shownVer)
		}
	}
	lowest := uint32(1)
	if art.Latest > artifactVersionsShown {
		lowest = art.Latest - artifactVersionsShown + 1
	}
	moreVersions := 0
	if art.Latest > artifactVersionsShown {
		moreVersions = int(art.Latest - artifactVersionsShown)
	}
	var versions []webviews.ArtifactVersionRow
	for n := art.Latest; n >= lowest && n >= 1; n-- {
		vn, okV := artifacts.NewVersionNo(n)
		if !okV {
			continue
		}
		row := webviews.ArtifactVersionRow{
			N:        int(vn),
			Selected: vn == shownVer,
			Live:     art.Live != nil && *art.Live == vn,
			Preview:  art.Preview != nil && *art.Preview == vn,
			Href:     fmt.Sprintf("/artifacts/%s?tab=preview&v=%d", slug.String(), vn),
		}
		if vm, mErr := st.Manifest(slug, vn); mErr == nil && vm != nil {
			row.Message = vm.Message
			row.By = vm.By.Words()
			row.At = formatDay(vm.At)
			row.Files = len(vm.Files)
			var totalSize uint64
			for _, fe := range vm.Files {
				totalSize += fe.Size
			}
			row.Size = humanBytes(totalSize)
		}
		versions = append(versions, row)
	}
	siteRef := slug.String()
	if shownVer != 0 && (askedVer != 0 || art.Live == nil || shownVer != *art.Live) {
		siteRef = fmt.Sprintf("%s--v%d", slug.String(), shownVer)
	}
	var files []webviews.ArtifactFileRow
	if shownVer != 0 {
		if m, mErr := st.Manifest(slug, shownVer); mErr == nil && m != nil {
			paths := make([]string, 0, len(m.Files))
			for p := range m.Files {
				paths = append(paths, p.String())
			}
			sort.Strings(paths)
			for _, p := range paths {
				fp, fpErr := artifacts.NewFilePath(p)
				if fpErr != nil {
					continue
				}
				fe := m.Files[fp]
				segs := strings.Split(p, "/")
				for i, seg := range segs {
					segs[i] = url.PathEscape(seg)
				}
				files = append(files, webviews.ArtifactFileRow{
					Href: fmt.Sprintf("/a/%s/%s?raw", siteRef, strings.Join(segs, "/")),
					Path: p,
					MIME: fe.MIME,
					Size: humanBytes(fe.Size),
				})
			}
		}
	}
	shares, shErr := st.Shares(slug)
	ignoreErr(shErr)
	shareRows := make([]webviews.ArtifactShareRow, 0, len(shares))
	now := nowUnix()
	hasLiveShares := false
	for _, sh := range shares {
		isLive := sh.Live(now)
		if isLive {
			hasLiveShares = true
		}
		stateLabel := "Working"
		if sh.Revoked {
			stateLabel = "Revoked"
		} else if !isLive {
			stateLabel = "Expired"
		}
		verStr := "live version"
		if sh.Version != nil {
			verStr = "v" + sh.Version.String()
		}
		expStr := "never expires"
		if sh.ExpiresAt != nil {
			expStr = "expires " + formatDay(*sh.ExpiresAt)
		}
		shareRows = append(shareRows, webviews.ArtifactShareRow{
			ID:       sh.ID,
			Label:    sh.Label,
			State:    stateLabel,
			Version:  verStr,
			Expires:  expStr,
			Password: sh.Password != nil,
			Live:     isLive,
		})
	}
	comments, cmErr := st.Comments(slug)
	ignoreErr(cmErr)
	commentRows := make([]webviews.ArtifactCommentRow, 0, len(comments))
	for _, c := range comments {
		cPath := ""
		if c.Path != nil {
			cPath = c.Path.String()
		}
		commentRows = append(commentRows, webviews.ArtifactCommentRow{
			ID:       c.ID,
			Version:  int(c.Version),
			Path:     cPath,
			By:       c.By.Words(),
			At:       formatDay(c.At),
			Body:     c.Body,
			Resolved: c.Resolved,
		})
	}
	allDomains, domErr := st.Domains()
	ignoreErr(domErr)
	var attached []webviews.ArtifactAttachedDomain
	var attachableDomains []string
	var publicURLs []string
	for _, d := range allDomains {
		statusLbl, _, _, _ := artifactDomainStatusWords(d.Status)
		isAttached := false
		isDirectToSlug := false
		switch tgt := d.Target.Value.(type) {
		case artifacts.DomainTargetArtifact:
			if tgt.Slug == slug {
				isAttached = true
				isDirectToSlug = true
			}
		case artifacts.DomainTargetAllPublic:
			isAttached = true
		}
		if isAttached {
			attached = append(attached, webviews.ArtifactAttachedDomain{
				Name:   d.Name.Display(),
				Status: statusLbl,
			})
		}
		if _, isExact := d.Name.Value.(artifacts.DomainExact); isExact && !isDirectToSlug {
			attachableDomains = append(attachableDomains, d.Name.Display())
		}
		if art.Visibility == artifacts.VisibilityPublic && d.Status.Serves() {
			switch dn := d.Name.Value.(type) {
			case artifacts.DomainExact:
				switch tgt := d.Target.Value.(type) {
				case artifacts.DomainTargetArtifact:
					if tgt.Slug == slug {
						publicURLs = append(publicURLs, fmt.Sprintf("https://%s/", dn.Name))
					}
				case artifacts.DomainTargetAllPublic:
					publicURLs = append(publicURLs, fmt.Sprintf("https://%s/%s/", dn.Name, slug.String()))
				}
			case artifacts.DomainWildcard:
				publicURLs = append(publicURLs, fmt.Sprintf("https://%s.%s/", slug.String(), dn.Base))
			}
		}
	}

	if tab == "" {
		tab = "preview"
	}
	cfg := s.artifacts.Config()
	previewGrant := MakePreviewGrant(st.GrantKey(), siteRef, nowUnix())
	frameSrc := fmt.Sprintf("/a/~%s/%s/", previewGrant, siteRef)
	exportHref := fmt.Sprintf("/artifacts/%s/export.zip", slug.String())
	if shown > 0 {
		exportHref = fmt.Sprintf("/artifacts/%s/export.zip?v=%d", slug.String(), shown)
	}
	tabHref := func(id string) string {
		if askedVer != 0 {
			return fmt.Sprintf("/artifacts/%s?tab=%s&v=%d", slug.String(), id, askedVer)
		}
		if id == "preview" {
			return "/artifacts/" + slug.String()
		}
		return fmt.Sprintf("/artifacts/%s?tab=%s", slug.String(), id)
	}
	seenByOthers := art.Visibility == artifacts.VisibilityPublic || hasLiveShares
	s.renderPage(w, "artifact.html", webviews.ArtifactPage{
		Page:         page,
		Flash:        flashText,
		Description:  art.Description,
		Title:        title,
		Slug:         slug.String(),
		Vis:          string(art.Visibility.Effective()),
		OpenHref:     frameSrc,
		ExportHref:   exportHref,
		SeenByOthers: seenByOthers,
		Tab:          tab,
		Tabs: []webviews.ArtifactFilterLink{
			{Href: tabHref("preview"), Label: "Preview", Active: tab == "preview"},
			{Href: tabHref("versions"), Label: "Versions", Active: tab == "versions"},
			{Href: tabHref("files"), Label: "Files", Active: tab == "files"},
			{Href: tabHref("comments"), Label: "Comments", Active: tab == "comments"},
			{Href: tabHref("sharing"), Label: "Sharing", Active: tab == "sharing"},
		},
		Shown:             shown,
		FrameSrc:          frameSrc,
		Versions:          versions,
		MoreVersions:      moreVersions,
		Files:             files,
		Comments:          commentRows,
		Public:            art.Visibility == artifacts.VisibilityPublic,
		Listener:          cfg.Listener(),
		PublicURLs:        publicURLs,
		Shares:            shareRows,
		SharesReady:       cfg.Listener() && cfg.PublicOrigin() != "",
		NewLink:           newLink,
		Attached:          attached,
		AttachableDomains: attachableDomains,
	})
}

func artifactDomainStatusWords(st artifacts.DomainStatus) (label, problem string, ok, verifiedPending bool) {
	switch v := st.Value.(type) {
	case artifacts.DomainActive:
		return "Live", "", true, false
	case artifacts.DomainVerified:
		return "Verified, not reaching this hub yet", "", false, true
	case artifacts.DomainFailing:
		return "Failing", v.Why, false, false
	case artifacts.DomainPendingDNS:
		return "Waiting for DNS", "", false, false
	default:
		return "Waiting for DNS", "", false, false
	}
}

func artifactDomainSnippets(name artifacts.DomainName, bind string) []webviews.ProxySnippet {
	host := name.Display()
	upstream := bind
	if upstream == "" {
		upstream = DefaultArtifactPublicBind
	}
	caddySite := host
	nginxServer := host
	if wc, ok := name.Value.(artifacts.DomainWildcard); ok {
		caddySite = "*." + wc.Base
		nginxServer = "*." + wc.Base
	}
	port := "8787"
	if idx := strings.LastIndexByte(upstream, ':'); idx >= 0 && idx+1 < len(upstream) {
		port = upstream[idx+1:]
	}
	caddy := fmt.Sprintf("{\n\ton_demand_tls {\n\t\task http://%s/.well-known/mixtape-artifacts/ask\n\t}\n}\n\n%s {\n\ttls {\n\t\ton_demand\n\t}\n\treverse_proxy %s\n}\n", upstream, caddySite, upstream)
	cloudflared := fmt.Sprintf("ingress:\n  - hostname: %q\n    service: http://%s\n  - service: http_status:404\n", host, upstream)
	nginx := fmt.Sprintf("server {\n    listen 443 ssl;\n    server_name %s;\n    # ssl_certificate / ssl_certificate_key for this name\n    location / {\n        proxy_pass http://%s;\n        proxy_set_header Host $host;\n    }\n}\n", nginxServer, upstream)
	funnel := fmt.Sprintf("# Funnel serves this machine's own *.ts.net name, not %s.\n# Use it as the share-link address in Settings → Artifacts:\ntailscale funnel --bg %s\n", host, port)
	return []webviews.ProxySnippet{
		{ID: "caddy", Label: "Caddy", Text: caddy},
		{ID: "cloudflared", Label: "cloudflared", Text: cloudflared},
		{ID: "nginx", Label: "Nginx", Text: nginx},
		{ID: "funnel", Label: "Tailscale Funnel", Text: funnel},
	}
}

func artifactDomainTargetLabels(t artifacts.DomainTarget) (label, value string) {
	if art, ok := t.Value.(artifacts.DomainTargetArtifact); ok {
		return art.Slug.String(), art.Slug.String()
	}
	return "all public artifacts", "all"
}

func artifactOwnHosts(s *Server) []string {
	var out []string
	if s.state != nil && s.state.Writer != nil {
		if u, err := url.Parse(s.state.Writer.Origin); err == nil && u.Hostname() != "" {
			out = append(out, strings.ToLower(u.Hostname()))
		}
	}
	if pub := s.artifacts.Config().PublicHost(); pub != "" {
		out = append(out, pub)
	}
	return out
}

func artifactDomainReserved(name artifacts.DomainName, own []string) bool {
	base := name.Base()
	for _, h := range own {
		if h == "" {
			continue
		}
		if base == h || strings.HasSuffix(base, "."+h) {
			return true
		}
	}
	return false
}

func lookupArtifactDNS(ctx context.Context, resolverAddr, name string, qt artifacts.QType) ([]artifacts.Record, error) {
	var idBuf [2]byte
	if _, err := rand.Read(idBuf[:]); err != nil {
		return nil, err
	}
	id := binary.BigEndian.Uint16(idBuf[:])
	query, err := artifacts.EncodeQuery(id, name, qt)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	conn, err := dialer.DialContext(ctx, "udp", resolverAddr)
	if err != nil {
		return nil, err
	}
	defer func() { ignoreErr(conn.Close()) }()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	if _, err := conn.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	for {
		n, rErr := conn.Read(buf)
		if rErr != nil {
			return nil, errors.New("dns server timeout")
		}
		recs, pErr := artifacts.ParseAnswer(buf[:n], id, name)
		if pErr != nil {
			var de artifacts.DNSError
			if errors.As(pErr, &de) && de.Kind == artifacts.DNSErrMismatch {
				continue
			}
			return nil, pErr
		}
		return recs, nil
	}
}

// artifactDomainProbeFn is the outward-only HTTPS probe invoked after DNS TXT verification.
// Overridable in tests only.
var artifactDomainProbeFn = probeArtifactDomain

func artifactProbeHost(name artifacts.DomainName) string {
	switch v := name.Value.(type) {
	case artifacts.DomainExact:
		return v.Name
	case artifacts.DomainWildcard:
		return "mixtape-check." + v.Base
	default:
		return name.Base()
	}
}

// strictOutwardDialContext resolves host via DNS and refuses ALL IP literals and
// any resolved inward IP (loopback, private, link-local, CGNAT/tailnet, multicast, unspecified).
func strictOutwardDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if _, parseErr := netip.ParseAddr(host); parseErr == nil {
		return nil, gateway.ErrInwardHost
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, gateway.ErrInwardHost
	}
	for _, ip := range ips {
		if gateway.IsInwardIP(ip) {
			return nil, gateway.ErrInwardHost
		}
	}
	dialer := &net.Dialer{Timeout: artifactProbeTimeout}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, gateway.ErrInwardHost
}

func probeArtifactDomain(ctx context.Context, probeHost, challenge string) error {
	probeCtx, cancel := context.WithTimeout(ctx, artifactProbeTimeout)
	defer cancel()
	tr := &http.Transport{
		DialContext:           strictOutwardDialContext,
		TLSHandshakeTimeout:   artifactProbeTimeout,
		ResponseHeaderTimeout: artifactProbeTimeout,
		DisableKeepAlives:     true,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   artifactProbeTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	probeURL := "https://" + probeHost + "/.well-known/mixtape-artifacts/" + url.PathEscape(challenge)
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, http.NoBody)
	if err != nil {
		return errors.New("the check couldn't start")
	}
	req.Header.Set("User-Agent", "mixtape-hub-domain-check")
	resp, err := client.Do(req) // #nosec G704 -- strictOutwardDialContext refuses IP literals and all inward IPs, and CheckRedirect refuses redirects
	if err != nil {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, artifactProbeMaxBytes+1))
	if rErr != nil {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	if len(body) > artifactProbeMaxBytes || strings.TrimSpace(string(body)) != challenge {
		return fmt.Errorf("%s answered with something else", probeHost)
	}
	return nil
}

func checkArtifactDomainStatus(ctx context.Context, resolverAddr string, d artifacts.Domain) artifacts.DomainStatus {
	resolverAddr = strings.TrimSpace(resolverAddr)
	if resolverAddr == "" {
		return artifacts.DomainStatus{Value: artifacts.DomainFailing{Why: "No DNS resolver is configured on this hub. Ask the hub administrator to configure one."}}
	}
	if _, _, err := net.SplitHostPort(resolverAddr); err != nil {
		resolverAddr = net.JoinHostPort(resolverAddr, "53")
	}
	challengeName := "_mixtape-challenge." + d.Name.Base()
	want := "mixtape-verify=" + d.Challenge
	recs, err := lookupArtifactDNS(ctx, resolverAddr, challengeName, artifacts.QTypeTXT)
	if err != nil {
		why := err.Error()
		if why == "dns server timeout" {
			why = "The DNS server didn't answer in time."
		}
		return artifacts.DomainStatus{Value: artifacts.DomainFailing{Why: why}}
	}
	found := false
	for _, r := range recs {
		if txt, ok := r.(artifacts.RecordTXT); ok && strings.TrimSpace(txt.Value) == want {
			found = true
			break
		}
	}
	if !found {
		return artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}}
	}
	if pErr := artifactDomainProbeFn(ctx, artifactProbeHost(d.Name), d.Challenge); pErr == nil {
		return artifacts.DomainStatus{Value: artifacts.DomainActive{}}
	}
	return artifacts.DomainStatus{Value: artifacts.DomainVerified{}}
}

func (s *Server) handleArtifactsDomainsPage(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.handleNotFound(w, r)
		return
	}
	frame, fErr := s.state.Frame()
	if fErr != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	page := s.buildFramePage(r.Header, "/artifacts", "Custom domains", frame)
	page.BackHref = "/artifacts"
	cfg := s.artifacts.Config()
	bindFromFile, pubFromFile := s.artifacts.FileLocks()
	bindInput := cfg.Bind
	if bindInput == "" {
		bindInput = DefaultArtifactPublicBind
	}
	targets := []webviews.TargetOption{{Value: "all", Label: "All public artifacts"}}
	if arts, lErr := st.List(false); lErr == nil {
		for _, a := range arts {
			lbl := a.Slug.String()
			if a.Title != "" && a.Title != lbl {
				lbl = a.Title + " (" + lbl + ")"
			}
			targets = append(targets, webviews.TargetOption{Value: a.Slug.String(), Label: lbl})
		}
	}
	flashText := ""
	switch r.URL.Query().Get("flash") {
	case "added":
		flashText = "Domain added. Set up its DNS records below."
	case "checked":
		if stMsg := strings.TrimSpace(r.URL.Query().Get("status")); stMsg != "" {
			flashText = "Checked: " + stMsg + "."
		} else {
			flashText = "Checked."
		}
	case "attached":
		flashText = "Saved."
	case "removed":
		flashText = "Domain removed."
	case "listener_on":
		flashText = "Public listener enabled. Add a custom domain below."
	case "listener_saved":
		flashText = "Public listener settings saved."
	case "listener_off":
		flashText = "Public listener turned off."
	}
	var rows []webviews.ArtifactDomainRow
	if domains, err := st.Domains(); err == nil {
		for _, d := range domains {
			_, isWild := d.Name.Value.(artifacts.DomainWildcard)
			statusLbl, prob, okSt, verifiedPending := artifactDomainStatusWords(d.Status)
			targetLbl, targetVal := artifactDomainTargetLabels(d.Target)
			checkedStr := ""
			if d.CheckedAt != nil && *d.CheckedAt > 0 {
				checkedStr = formatRelTime(*d.CheckedAt)
			}
			recs := []webviews.DNSRecordRow{
				{Type: "TXT", Name: "_mixtape-challenge." + d.Name.Base(), Value: "mixtape-verify=" + d.Challenge},
				{Type: "CNAME or A", Name: d.Name.Display(), Value: "your proxy (the machine running Caddy, cloudflared or Nginx)"},
			}
			rows = append(rows, webviews.ArtifactDomainRow{
				Name:                 d.Name.Display(),
				OK:                   okSt,
				Status:               statusLbl,
				Target:               targetLbl,
				TargetValue:          targetVal,
				Checked:              checkedStr,
				VerifiedPendingProxy: verifiedPending,
				Problem:              prob,
				Open:                 !okSt,
				Wildcard:             isWild,
				Records:              recs,
				Snippets:             artifactDomainSnippets(d.Name, cfg.Bind),
			})
		}
	}
	selectedTarget := strings.TrimSpace(r.URL.Query().Get("target"))
	if selectedTarget == "" {
		selectedTarget = "all"
	}
	s.renderPage(w, "artifacts_domains.html", webviews.ArtifactsDomainsPage{
		Page:              page,
		Flash:             flashText,
		Listener:          cfg.Listener(),
		ListenerNext:      "/artifacts/domains",
		Bind:              cfg.Bind,
		BindInput:         bindInput,
		BindFromFile:      bindFromFile,
		ShareURL:          cfg.PublicURL,
		PublicURLFromFile: pubFromFile,
		Targets:           targets,
		SelectedTarget:    selectedTarget,
		Rows:              rows,
	})
}

func (s *Server) handleArtifactsDomainAdd(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	rawName := strings.TrimSpace(form.Get("name"))
	dn, err := artifacts.ParseDomainName(rawName)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if artifactDomainReserved(dn, artifactOwnHosts(s)) {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, fmt.Sprintf("%s is this hub's own address or the share host; use a name of your own.", dn.Display()))
		return
	}
	var target artifacts.DomainTarget
	if _, isWild := dn.Value.(artifacts.DomainWildcard); isWild {
		target = artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}}
	} else {
		rawTarget := strings.TrimSpace(form.Get("target"))
		if rawTarget == "" || rawTarget == "all" {
			target = artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}}
		} else {
			sl, sErr := artifacts.NewSiteSlug(rawTarget)
			if sErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
				return
			}
			target = artifacts.DomainTarget{Value: artifacts.DomainTargetArtifact{Slug: sl}}
		}
	}
	var chalBytes [16]byte
	if _, rErr := rand.Read(chalBytes[:]); rErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Randomness error.")
		return
	}
	d := artifacts.Domain{
		Name:      dn,
		Challenge: hex.EncodeToString(chalBytes[:]),
		Status:    artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}},
		Target:    target,
	}
	if err := st.UpsertDomain(artifacts.OwnerPublisher(), d); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/domains?flash=added#d-"+url.PathEscape(dn.Display()))
}

func (s *Server) handleArtifactsDomainCheck(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		name = strings.TrimSpace(form.Get("name"))
	}
	domains, err := st.Domains()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	var found *artifacts.Domain
	for i := range domains {
		if strings.EqualFold(domains[i].Name.Display(), name) {
			d := domains[i]
			found = &d
			break
		}
	}
	if found == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Domain not found.")
		return
	}
	status := checkArtifactDomainStatus(r.Context(), s.artifacts.Config().DNSResolver, *found)
	now := nowUnix()
	found.Status = status
	found.CheckedAt = &now
	if err := st.UpsertDomain(artifacts.OwnerPublisher(), *found); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	statusLbl, _, _, _ := artifactDomainStatusWords(status)
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/domains?flash=checked&status="+url.QueryEscape(statusLbl)+"#d-"+url.PathEscape(found.Name.Display()))
}

func (s *Server) handleArtifactsDomainAttach(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(form.Get("name"))
	rawTarget := strings.TrimSpace(form.Get("target"))
	var target artifacts.DomainTarget
	if rawTarget == "" || rawTarget == "all" {
		target = artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}}
	} else {
		sl, sErr := artifacts.NewSiteSlug(rawTarget)
		if sErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, sErr.Error())
			return
		}
		target = artifacts.DomainTarget{Value: artifacts.DomainTargetArtifact{Slug: sl}}
	}
	if err := st.AttachDomain(artifacts.OwnerPublisher(), name, target); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	next := "/artifacts/domains?flash=attached"
	if rawNext := strings.TrimSpace(form.Get("next")); rawNext != "" {
		next = webauth.SafeNext(rawNext)
	}
	s.finishSave(w, r, next)
}

func (s *Server) handleArtifactsDomainRemove(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		name = strings.TrimSpace(form.Get("name"))
	}
	if err := st.RemoveDomain(artifacts.OwnerPublisher(), name); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/domains?flash=removed")
}

func writeArtifactWebErr(w http.ResponseWriter, err error) {
	var se artifacts.StoreError
	if errors.As(err, &se) {
		status := http.StatusBadRequest
		switch se.Kind {
		case artifacts.StoreErrInvalid:
			status = http.StatusBadRequest
		case artifacts.StoreErrNotFound:
			status = http.StatusNotFound
		case artifacts.StoreErrRefused:
			status = http.StatusForbidden
		case artifacts.StoreErrQuota:
			status = http.StatusRequestEntityTooLarge
		case artifacts.StoreErrSecret:
			status = http.StatusUnprocessableEntity
		case artifacts.StoreErrConflict:
			status = http.StatusConflict
		case artifacts.StoreErrIO:
			status = http.StatusInternalServerError
		}
		writeJSONError(w, status, se.Error())
		return
	}
	writeJSONError(w, http.StatusInternalServerError, err.Error())
}

func (s *Server) handleArtifactsUpload(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.ArtifactsActive() == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	if _, _, ok := s.requireOwnerForm(w, r); !ok {
		return
	}
	s.finishSave(w, r, "/artifacts")
}

func (s *Server) handleArtifactsUploadStart(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return
	}
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	var req artifacts.PublishStart
	if err := decodeBoundedJSON(r, maxSmallJSONBytes*8, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid upload request.")
		return
	}
	res, err := st.Start(artifacts.OwnerPublisher(), req)
	if err != nil {
		writeArtifactWebErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleArtifactsUploadBlob(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return
	}
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	expected, err := artifacts.ParseBlobID(r.PathValue("sha"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a SHA-256.")
		return
	}
	defer func() { ignoreErr(r.Body.Close()) }()
	lr := io.LimitReader(r.Body, int64(artifacts.MaxFileBytes)+1)
	data, rErr := io.ReadAll(lr)
	if rErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Couldn't read blob.")
		return
	}
	if uint64(len(data)) > artifacts.MaxFileBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "File exceeds size cap.")
		return
	}
	id, pErr := st.PutBlob(artifacts.OwnerPublisher(), &expected, artifacts.MaxFileBytes, bytes.NewReader(data))
	if pErr != nil {
		writeArtifactWebErr(w, pErr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha256": id.Hex()})
}

func (s *Server) handleArtifactsUploadFinish(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return
	}
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	var req artifacts.PublishFinish
	if err := decodeBoundedJSON(r, maxSmallJSONBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid finish request.")
		return
	}
	pub, err := st.Finish(artifacts.OwnerPublisher(), req)
	if err != nil {
		writeArtifactWebErr(w, err)
		return
	}
	s.state.UIEvents.Bump()
	writeJSON(w, http.StatusOK, pub)
}

func (s *Server) handleArtifactsUploadZip(w http.ResponseWriter, r *http.Request) {
	st := s.state.ArtifactsActive()
	if st == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return
	}
	if _, ok := s.requireOwnerHeader(w, r); !ok {
		return
	}
	defer func() { ignoreErr(r.Body.Close()) }()
	lr := io.LimitReader(r.Body, int64(artifacts.MaxVersionBytes)+1)
	zipBytes, rErr := io.ReadAll(lr)
	if rErr != nil {
		writeJSONError(w, http.StatusBadRequest, "Couldn't read ZIP archive.")
		return
	}
	if uint64(len(zipBytes)) > artifacts.MaxVersionBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "ZIP archive exceeds size cap.")
		return
	}
	extracted, zErr := store.ImportArtifactZip(zipBytes)
	if zErr != nil {
		writeArtifactWebErr(w, zErr)
		return
	}
	q := r.URL.Query()
	slug := strings.TrimSpace(q.Get("slug"))
	title := strings.TrimSpace(q.Get("title"))
	msg := strings.TrimSpace(q.Get("message"))
	target := artifacts.TargetLive
	if q.Get("preview") == "1" {
		target = artifacts.TargetPreview
	}
	var titlePtr *string
	if title != "" {
		titlePtr = &title
	}
	var msgPtr *string
	if msg != "" {
		msgPtr = &msg
	}
	var files []artifacts.WireFile
	byHash := make(map[artifacts.BlobID][]byte, len(extracted.Files))
	for fp, data := range extracted.Files {
		sum := sha256.Sum256(data)
		bid, bErr := artifacts.ParseBlobID(hex.EncodeToString(sum[:]))
		if bErr != nil {
			writeArtifactWebErr(w, bErr)
			return
		}
		files = append(files, artifacts.WireFile{
			Path:   fp.String(),
			SHA256: bid,
			Size:   uint64(len(data)),
		})
		byHash[bid] = data
	}
	started, sErr := st.Start(artifacts.OwnerPublisher(), artifacts.PublishStart{
		Slug:    slug,
		Title:   titlePtr,
		Message: msgPtr,
		Target:  target,
		Config:  extracted.Config,
		Files:   files,
	})
	if sErr != nil {
		writeArtifactWebErr(w, sErr)
		return
	}
	for _, miss := range started.Missing {
		data := byHash[miss]
		if _, pErr := st.PutBlob(artifacts.OwnerPublisher(), &miss, artifacts.MaxFileBytes, bytes.NewReader(data)); pErr != nil {
			writeArtifactWebErr(w, pErr)
			return
		}
	}
	pub, fErr := st.Finish(artifacts.OwnerPublisher(), artifacts.PublishFinish{Draft: started.Draft})
	if fErr != nil {
		writeArtifactWebErr(w, fErr)
		return
	}
	s.state.UIEvents.Bump()
	writeJSON(w, http.StatusOK, pub)
}

func (s *Server) handleArtifactExport(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.ArtifactsActive() == nil {
		s.handleNotFound(w, r)
		return
	}
	st := s.state.ArtifactsActive()
	fsStore, okFS := st.(*store.FSArtifactStore)
	if !okFS {
		writePlain(w, http.StatusNotImplemented, "Export unavailable.\n")
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	art, err := st.Get(slug)
	if err != nil || art == nil {
		s.handleNotFound(w, r)
		return
	}
	var ver artifacts.VersionNo
	if rawV := strings.TrimSpace(r.URL.Query().Get("v")); rawV != "" {
		if n, pErr := strconv.ParseUint(rawV, 10, 32); pErr == nil && n > 0 {
			ver, _ = artifacts.NewVersionNo(uint32(n))
		}
	}
	if ver == 0 {
		if art.Live != nil {
			ver = *art.Live
		} else {
			ver, _ = artifacts.NewVersionNo(art.Latest)
		}
	}
	zipBytes, zErr := store.ExportArtifactZip(fsStore, slug, ver)
	if zErr != nil {
		s.handleNotFound(w, r)
		return
	}
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-v%d.zip"`, slug.String(), ver))
	w.WriteHeader(http.StatusOK)
	_, wErr := w.Write(zipBytes) // #nosec G705 -- binary application/zip download with explicit Content-Type and Content-Disposition
	ignoreErr(wErr)
}

func (s *Server) handleArtifactVisibility(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	vis := artifacts.VisibilityPrivate
	if form.Get("visibility") == "public" {
		vis = artifacts.VisibilityPublic
	}
	if _, err := st.SetVisibility(artifacts.OwnerPublisher(), slug, vis); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	flashVis := "private"
	if vis == artifacts.VisibilityPublic {
		flashVis = "public"
	}
	s.finishSave(w, r, "/artifacts/"+slug.String()+"?tab=sharing&flash="+flashVis)
}

func (s *Server) handleArtifactPromote(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	vNum, pErr := strconv.ParseUint(form.Get("version"), 10, 32)
	vNo, okV := artifacts.NewVersionNo(uint32(vNum))
	if pErr != nil || !okV {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid version number.")
		return
	}
	if _, err := st.Promote(artifacts.OwnerPublisher(), slug, vNo); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/"+slug.String()+"?tab=versions&flash=promoted")
}

func (s *Server) handleArtifactCommentAdd(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	body := strings.TrimSpace(form.Get("body"))
	if body == "" {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Comment cannot be empty.")
		return
	}
	vNum, pErr := strconv.ParseUint(form.Get("version"), 10, 32)
	var vNo artifacts.VersionNo = 1
	if pErr == nil {
		if parsed, okV := artifacts.NewVersionNo(uint32(vNum)); okV {
			vNo = parsed
		}
	}
	var pathPtr *string
	if p := strings.TrimSpace(form.Get("path")); p != "" {
		pathPtr = &p
	}
	if _, err := st.AddComment(artifacts.OwnerPublisher(), slug, artifacts.NewComment{
		Version: vNo,
		Path:    pathPtr,
		Body:    body,
	}); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/"+slug.String()+"?tab=comments&flash=comment")
}

func (s *Server) handleArtifactCommentResolve(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	resolved := form.Get("resolved") != "0"
	if err := st.ResolveComment(artifacts.OwnerPublisher(), slug, r.PathValue("id"), resolved); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/"+slug.String()+"?tab=comments")
}

func (s *Server) handleArtifactShareCreate(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	var rawTok [32]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Randomness error.")
		return
	}
	tokStr := base64.RawURLEncoding.EncodeToString(rawTok[:])
	tokHash := sha256.Sum256([]byte(tokStr))
	var idBytes [12]byte
	_, _ = rand.Read(idBytes[:])
	var pwHash *artifacts.PasswordHash
	if pw := form.Get("password"); pw != "" {
		h, hErr := hashSharePassword(pw)
		if hErr != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, hErr.Error())
			return
		}
		pwHash = &h
	}
	var versionPtr *artifacts.VersionNo
	if rawVer := strings.TrimSpace(form.Get("version")); rawVer != "" && rawVer != "live" {
		if n, vErr := strconv.ParseUint(strings.TrimPrefix(rawVer, "v"), 10, 32); vErr == nil {
			if vn, okV := artifacts.NewVersionNo(uint32(n)); okV {
				versionPtr = &vn
			}
		}
	}
	now := nowUnix()
	var expiresPtr *uint64
	if rawExp := strings.TrimSpace(form.Get("expires")); rawExp != "" && rawExp != "never" {
		if days, dErr := strconv.ParseUint(rawExp, 10, 64); dErr == nil && days > 0 {
			exp := now + days*86400
			expiresPtr = &exp
		}
	}
	link := artifacts.ShareLink{
		ID:        base64.RawURLEncoding.EncodeToString(idBytes[:]),
		TokenHash: artifacts.Hex32(tokHash),
		Version:   versionPtr,
		ExpiresAt: expiresPtr,
		Password:  pwHash,
		Label:     strings.TrimSpace(form.Get("label")),
		CreatedAt: now,
	}
	if _, err := st.CreateShare(artifacts.OwnerPublisher(), slug, link); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	shareURL := "/s/" + tokStr + "/"
	if pubOrigin := s.artifacts.Config().PublicOrigin(); pubOrigin != "" {
		shareURL = strings.TrimRight(pubOrigin, "/") + "/s/" + tokStr + "/"
	}
	webauth.MarkNoCompress(w)
	if wantsJSON(r.Header) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"url":   shareURL,
			"token": tokStr,
		})
		return
	}
	s.renderArtifactDetail(w, r, slug, "sharing", shareURL)
}

func (s *Server) handleArtifactShareRevoke(w http.ResponseWriter, r *http.Request) {
	_, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	if err := st.RevokeShare(artifacts.OwnerPublisher(), slug, r.PathValue("id")); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/"+slug.String()+"?tab=sharing&flash=revoked")
}

func (s *Server) handleArtifactDelete(w http.ResponseWriter, r *http.Request) {
	_, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	if err := st.Delete(artifacts.OwnerPublisher(), slug); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts")
}

func (s *Server) handleArtifactRestore(w http.ResponseWriter, r *http.Request) {
	_, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	st := s.state.ArtifactsActive()
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if st == nil || err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Artifact not found.")
		return
	}
	if err := st.Restore(artifacts.OwnerPublisher(), slug); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.state.UIEvents.Bump()
	s.finishSave(w, r, "/artifacts/"+slug.String())
}

func (s *Server) handleSettingsArtifacts(w http.ResponseWriter, r *http.Request) {
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	raw := strings.TrimSpace(form.Get("mode"))
	if raw == "" {
		raw = strings.TrimSpace(form.Get("enabled"))
	}
	enabled := raw == "1" || raw == "on" || raw == "true"
	rel := artifacts.ArtifactsFile
	full := filepath.Join(s.state.Sources.Knowledge, filepath.FromSlash(rel))
	tomlText := store.ArtifactConfigTOML(artifacts.Settings{Enabled: enabled})
	if _, err := hubapi.CommitChange(s.state, r.Header, form.Get("csrf"), []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.state.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Toggle Artifacts setting",
	}}, func() error {
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o755); mkErr != nil { // #nosec G301,G703 -- git working tree mixtape dir
			return mkErr
		}
		return safefs.WriteAtomicPath(full, []byte(tomlText), 0o644)
	}); err != nil {
		hubapi.WriteChangeError(w, r, err)
		return
	}
	s.finishSave(w, r, "/settings#artifacts")
}

func validateUIArtifactBind(raw string) (netip.AddrPort, string) {
	trimmed := strings.TrimSpace(raw)
	ap, err := netip.ParseAddrPort(trimmed)
	if err != nil {
		return netip.AddrPort{}, "Enter a loopback IP:port address such as 127.0.0.1:8787 or [::1]:8787."
	}
	if !ap.Addr().IsLoopback() {
		return netip.AddrPort{}, "From the web UI, the public listener can only bind to loopback (127.0.0.1 or [::1]). Put a reverse proxy or tunnel in front of it, or set artifact_bind in hub.toml for another address."
	}
	if ap.Port() < 1024 {
		return netip.AddrPort{}, "Choose a port of 1024 or higher (for example 127.0.0.1:8787). Privileged ports below 1024 cannot be set from the web UI."
	}
	return ap, ""
}

func validateUIArtifactPublicURL(raw, hubHost string, existingDomains []artifacts.Domain) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", "Share-link address cannot contain spaces."
	}
	if strings.ContainsAny(trimmed, "?#") {
		return "", "Share-link address must be an origin only (https://share.example.org), with no query or fragment."
	}
	if strings.Contains(trimmed, "@") {
		return "", "Share-link address cannot include a username or password."
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "Enter a full address such as https://share.example.org (or leave blank)."
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "Share-link address must start with https:// or http:// (for example https://share.example.org)."
	}
	if u.User != nil {
		return "", "Share-link address cannot include a username or password."
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "Share-link address must be an origin only (https://share.example.org), with no query or fragment."
	}
	if u.Path != "" && u.Path != "/" {
		return "", "Share-link address cannot include a path. Use only the host, such as https://share.example.org."
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	if host == "" {
		return "", "Share-link address must include a hostname."
	}
	if _, ipErr := netip.ParseAddr(host); ipErr == nil || host == "localhost" || strings.HasSuffix(host, ".localhost") || !artifacts.ValidHost(host) {
		return "", "Share-link address must use a domain name, not localhost or an IP address (for example https://share.example.org)."
	}
	portStr := u.Port()
	if portStr != "" {
		pNum, pErr := strconv.ParseUint(portStr, 10, 16)
		if pErr != nil || pNum == 0 {
			return "", "Share-link address port must be between 1 and 65535."
		}
	}
	hubHost = strings.ToLower(strings.TrimRight(strings.TrimSpace(hubHost), "."))
	if hubHost != "" && (host == hubHost || strings.HasSuffix(host, "."+hubHost)) {
		return "", fmt.Sprintf("Share-link address cannot use the hub's own host (%s). Pick a separate domain such as share.example.org.", hubHost)
	}
	for _, d := range existingDomains {
		base := d.Name.Base()
		if base == host || strings.HasSuffix(base, "."+host) {
			return "", fmt.Sprintf("That address conflicts with custom domain %s. Choose a different host or remove the custom domain first.", d.Name.Display())
		}
	}
	if portStr != "" {
		return fmt.Sprintf("%s://%s:%s", scheme, host, portStr), ""
	}
	return fmt.Sprintf("%s://%s", scheme, host), ""
}

func appendArtifactFlash(base, flash string) string {
	pathPart, fragPart, hasFrag := strings.Cut(base, "#")
	if strings.Contains(pathPart, "?flash=") || strings.Contains(pathPart, "&flash=") {
		if hasFrag {
			return pathPart + "#" + fragPart
		}
		return pathPart
	}
	sep := "?"
	if strings.Contains(pathPart, "?") {
		sep = "&"
	}
	out := pathPart + sep + "flash=" + flash
	if hasFrag {
		out += "#" + fragPart
	}
	return out
}

func (s *Server) handleSettingsArtifactsPublic(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Artifacts == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "Not in the mixtape.")
		return
	}
	form, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	bindLocked, pubLocked := s.artifacts.FileLocks()
	if bindLocked && pubLocked {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Public listener settings are set in hub.toml. Edit hub.toml and restart the hub to change them.")
		return
	}
	prevCfg := s.artifacts.Config()
	wasListening := prevCfg.Listener()
	var prevAddr *netip.AddrPort
	if prevCfg.Bind != "" {
		if ap, pErr := netip.ParseAddrPort(prevCfg.Bind); pErr == nil {
			prevAddr = &ap
		}
	}

	action := strings.TrimSpace(form.Get("action"))
	if action == "" && form.Get("listener") == "off" && strings.TrimSpace(form.Get("bind")) == "" {
		action = "disable"
	}

	nextCfg := prevCfg
	var nextAddr *netip.AddrPort
	var updateKind string

	switch action {
	case "disable", "off":
		if bindLocked {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "The public listener address is set in hub.toml and cannot be turned off from the web UI.")
			return
		}
		nextCfg.Bind = ""
		nextAddr = nil
		updateKind = "disabled"
	case "", "enable", "save":
		if bindLocked {
			if rawBind := strings.TrimSpace(form.Get("bind")); rawBind != "" && rawBind != prevCfg.Bind {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "The public listener address is set in hub.toml and cannot be changed from the web UI.")
				return
			}
			nextAddr = prevAddr
		} else {
			ap, vMsg := validateUIArtifactBind(form.Get("bind"))
			if vMsg != "" {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, vMsg)
				return
			}
			nextCfg.Bind = ap.String()
			nextAddr = &ap
		}
		if pubLocked {
			rawPub := strings.TrimRight(strings.TrimSpace(form.Get("public_url")), "/")
			curPub := strings.TrimRight(strings.TrimSpace(prevCfg.PublicURL), "/")
			if rawPub != "" && rawPub != curPub {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "The share-link address is set in hub.toml and cannot be changed from the web UI.")
				return
			}
		} else {
			var hubHost string
			if s.state.Writer != nil {
				if u, uErr := url.Parse(strings.TrimSpace(s.state.Writer.Origin)); uErr == nil {
					hubHost = strings.ToLower(u.Hostname())
				}
			}
			existingDomains, dErr := s.state.Artifacts.Domains()
			if dErr != nil {
				s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not load custom domains.")
				return
			}
			pub, vMsg := validateUIArtifactPublicURL(form.Get("public_url"), hubHost, existingDomains)
			if vMsg != "" {
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, vMsg)
				return
			}
			nextCfg.PublicURL = pub
		}
		if wasListening {
			updateKind = "saved"
		} else {
			updateKind = "enabled"
		}
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Unknown public listener action.")
		return
	}

	ctrl := s.artifacts.ListenerControl()
	if !bindLocked && ctrl != nil {
		if err := ctrl.Apply(r.Context(), nextAddr); err != nil {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	if s.state.Writer != nil {
		saved := persistedArtifactPublic{}
		if !bindLocked {
			saved.Bind = nextCfg.Bind
		}
		if !pubLocked {
			saved.PublicURL = nextCfg.PublicURL
		}
		raw, mErr := json.Marshal(saved)
		if mErr != nil {
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(r.Context(), prevAddr))
			}
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not encode public listener settings.")
			return
		}
		p := filepath.Join(s.state.Writer.StateDir, "artifacts", "public.json")
		if mkErr := os.MkdirAll(filepath.Dir(p), 0o700); mkErr != nil { // #nosec G301,G703 -- hub state artifacts dir
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(r.Context(), prevAddr))
			}
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not save public listener settings.")
			return
		}
		if wErr := safefs.WriteAtomicPath(p, raw, 0o600); wErr != nil {
			if !bindLocked && ctrl != nil {
				ignoreErr(ctrl.Apply(r.Context(), prevAddr))
			}
			s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Could not save public listener settings.")
			return
		}
	}
	s.artifacts.SetConfig(nextCfg)
	s.state.UIEvents.Bump()

	baseNext := "/settings#artifacts"
	if rawNext := strings.TrimSpace(form.Get("next")); rawNext != "" {
		baseNext = webauth.SafeNext(rawNext)
	}
	var next string
	if strings.HasPrefix(baseNext, "/artifacts/domains") {
		flash := "listener_saved"
		switch updateKind {
		case "enabled":
			flash = "listener_on"
		case "disabled":
			flash = "listener_off"
		}
		next = appendArtifactFlash(baseNext, flash)
	} else {
		next = appendArtifactFlash(baseNext, "saved")
	}
	s.finishSave(w, r, next)
}
