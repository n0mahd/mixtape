//go:build unix

package localui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	defaultWatchInterval      = 2 * time.Second
	defaultNoSubWatchInterval = 30 * time.Second
	shutdownTimeout           = 3 * time.Second
	readHeaderTimeout         = 5 * time.Second
	idleTimeout               = 60 * time.Second
	artifactWriteTimeout      = 30 * time.Second
	maxArtifactBlobBytes      = int64(artifacts.MaxFileBytes)

	localCSPPreamble = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; "
	localCSPTrailer  = "; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'"
)

// Config configures the dual loopback LocalUI and sandboxed Artifact servers.
type Config struct {
	Home               string
	WatchInterval      time.Duration
	NoSubWatchInterval time.Duration
	InitialOnline      bool
	InitialStatusTitle string
}

// Server hosts Mixtape Desktop's read-only local-first UI on LocalOrigin (+ LocalBase)
// and sandboxed mirrored-artifact previews on a separate ArtifactOrigin (+ ArtifactBase).
type Server struct {
	home           string
	localAddr      string
	localOrigin    string
	localBase      string
	artifactAddr   string
	artifactOrigin string
	artifactBase   string

	localLn     net.Listener
	artifactLn  net.Listener
	localSrv    *http.Server
	artifactSrv *http.Server

	cache  *snapshotCache
	events *eventHub

	onlineMu    sync.RWMutex
	online      bool
	statusTitle string

	watchInterval      time.Duration
	noSubWatchInterval time.Duration
	lastWatchFP        atomic.Uint64
	lastCoreWatchFP    atomic.Uint64
	windowIdle         atomic.Bool
	watchWakeCh        chan struct{}
	watchImmediate     atomic.Bool

	ctx    context.Context
	cancel context.CancelFunc
	closed atomic.Bool
	wg     sync.WaitGroup
}

// New binds two distinct 127.0.0.1:0 loopback listeners and starts serving immediately
// with two distinct 256-bit random capability bases. ArtifactMirror disk reads remain
// lazy until the first artifact request.
func New(cfg Config) (*Server, error) {
	if strings.TrimSpace(cfg.Home) == "" {
		return nil, errors.New("localui: Config.Home is required")
	}
	home := filepath.Clean(cfg.Home)

	localBase, err := generateRandomBase()
	if err != nil {
		return nil, err
	}
	artifactBase, err := generateRandomBase()
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(localBase), []byte(artifactBase)) == 1 {
		return nil, errors.New("localui: generated duplicate capability bases")
	}

	lc := net.ListenConfig{}
	localLn, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("localui: bind local listener: %w", err)
	}
	artifactLn, err := lc.Listen(context.Background(), "tcp4", "127.0.0.1:0")
	if err != nil {
		closeQuiet(localLn)
		return nil, fmt.Errorf("localui: bind artifact listener: %w", err)
	}

	localAddr := localLn.Addr().String()
	artifactAddr := artifactLn.Addr().String()
	if localAddr == artifactAddr {
		closeQuiet(localLn)
		closeQuiet(artifactLn)
		return nil, errors.New("localui: listeners bound identical addresses")
	}

	localOrigin, err := policy.ValidateLocalOrigin("http://" + localAddr)
	if err != nil {
		closeQuiet(localLn)
		closeQuiet(artifactLn)
		return nil, fmt.Errorf("localui: invalid local origin: %w", err)
	}
	artifactOrigin, err := policy.ValidateLocalOrigin("http://" + artifactAddr)
	if err != nil {
		closeQuiet(localLn)
		closeQuiet(artifactLn)
		return nil, fmt.Errorf("localui: invalid artifact origin: %w", err)
	}

	watchInterval := cfg.WatchInterval
	if watchInterval <= 0 {
		watchInterval = defaultWatchInterval
	}
	noSubWatchInterval := cfg.NoSubWatchInterval
	if noSubWatchInterval <= 0 {
		noSubWatchInterval = defaultNoSubWatchInterval
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		home:               home,
		localAddr:          localAddr,
		localOrigin:        localOrigin,
		localBase:          localBase,
		artifactAddr:       artifactAddr,
		artifactOrigin:     artifactOrigin,
		artifactBase:       artifactBase,
		localLn:            localLn,
		artifactLn:         artifactLn,
		cache:              newSnapshotCache(home),
		events:             newEventHub(),
		online:             cfg.InitialOnline,
		statusTitle:        cfg.InitialStatusTitle,
		watchInterval:      watchInterval,
		noSubWatchInterval: noSubWatchInterval,
		watchWakeCh:        make(chan struct{}, 1),
		ctx:                ctx,
		cancel:             cancel,
	}
	s.lastWatchFP.Store(s.cache.Fingerprint())
	s.lastCoreWatchFP.Store(s.cache.CoreFingerprint())
	s.events.onSubChange = func(count int) {
		if count == 0 || count == 1 {
			s.signalWatchLoop()
		}
	}

	baseCtxFn := func(net.Listener) context.Context { return s.ctx }

	s.localSrv = &http.Server{
		Handler:           s.buildLocalHandler(),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       baseCtxFn,
	}
	s.artifactSrv = &http.Server{
		Handler:           s.buildArtifactHandler(),
		ReadHeaderTimeout: readHeaderTimeout,
		WriteTimeout:      artifactWriteTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       baseCtxFn,
	}

	s.wg.Add(3)
	go s.serveHTTP(s.localSrv, s.localLn)
	go s.serveHTTP(s.artifactSrv, s.artifactLn)
	go s.watchLoop()

	return s, nil
}

func (s *Server) serveHTTP(srv *http.Server, ln net.Listener) {
	defer s.wg.Done()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		_ = err
	}
}

func (s *Server) signalWatchLoop() {
	if s == nil {
		return
	}
	select {
	case s.watchWakeCh <- struct{}{}:
	default:
	}
}

// SetWindowIdle pauses background filesystem polling and shrinks in-memory caches
// while the Desktop window is unfocused/occluded or hibernated, and performs an
// immediate refresh when focus returns.
func (s *Server) SetWindowIdle(idle bool) {
	if s == nil {
		return
	}
	prev := s.windowIdle.Swap(idle)
	if idle {
		s.cache.ShrinkForIdle()
		if !prev {
			s.signalWatchLoop()
		}
		return
	}
	if prev {
		s.watchImmediate.Store(true)
		s.signalWatchLoop()
	}
}

func (s *Server) pollWatchOnce() {
	if s.events.Count() > 0 {
		fp := s.cache.Fingerprint()
		prev := s.lastWatchFP.Swap(fp)
		if fp != prev {
			s.events.Bump()
		}
		return
	}
	// With zero SSE subscribers, skip ~/Projects git polling and only check core Mixtape files.
	cfp := s.cache.CoreFingerprint()
	prev := s.lastCoreWatchFP.Swap(cfp)
	if cfp != prev {
		s.events.Bump()
	}
}

func (s *Server) watchLoop() {
	defer s.wg.Done()

	var (
		timer   *time.Timer
		timerCh <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	armTimer := func() {
		stopTimer()
		if s.windowIdle.Load() {
			return
		}
		d := s.noSubWatchInterval
		if s.events.Count() > 0 {
			d = s.watchInterval
		}
		timer = time.NewTimer(d)
		timerCh = timer.C
	}

	armTimer()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timerCh:
			timer = nil
			timerCh = nil
			if !s.windowIdle.Load() {
				s.pollWatchOnce()
			}
			armTimer()
		case <-s.watchWakeCh:
			if s.watchImmediate.Swap(false) && !s.windowIdle.Load() {
				s.pollWatchOnce()
			}
			armTimer()
		}
	}
}

// LocalOrigin returns the bound loopback LocalOrigin (http://127.0.0.1:<port>).
func (s *Server) LocalOrigin() string { return s.localOrigin }

// LocalBase returns the 256-bit random capability prefix (/<64-lowercase-hex>) for LocalOrigin.
func (s *Server) LocalBase() string { return s.localBase }

// ArtifactOrigin returns the bound loopback ArtifactOrigin (http://127.0.0.1:<port>).
func (s *Server) ArtifactOrigin() string { return s.artifactOrigin }

// ArtifactBase returns the 256-bit random capability prefix (/<64-lowercase-hex>) for ArtifactOrigin.
func (s *Server) ArtifactBase() string { return s.artifactBase }

// LocalURL joins LocalOrigin + LocalBase + path (ensuring leading slash on path).
func (s *Server) LocalURL(path string) string {
	if path == "" || path[0] != '/' {
		path = "/" + path
	}
	return s.localOrigin + s.localBase + path
}

// NotifySynced invalidates cached local snapshots and broadcasts a new SSE state generation.
func (s *Server) NotifySynced() {
	if s == nil {
		return
	}
	s.cache.Invalidate()
	s.lastWatchFP.Store(s.cache.Fingerprint())
	s.lastCoreWatchFP.Store(s.cache.CoreFingerprint())
	s.events.Bump()
}

// SetHubOnline updates the local UI's Hub reachability indicator and status tooltip,
// broadcasting a new SSE state generation whenever either value changes.
func (s *Server) SetHubOnline(online bool, statusTitle string) {
	if s == nil {
		return
	}
	s.onlineMu.Lock()
	changed := s.online != online || s.statusTitle != statusTitle
	s.online = online
	s.statusTitle = statusTitle
	s.onlineMu.Unlock()
	if changed {
		s.events.Bump()
	}
}

// Close stops the background watcher, unblocks all active SSE streams, and shuts down
// both loopback HTTP servers cleanly with zero leaked goroutines.
func (s *Server) Close() error {
	if s == nil || !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.cancel()
	s.events.Close()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutCancel()

	err1 := s.localSrv.Shutdown(shutCtx)
	err2 := s.artifactSrv.Shutdown(shutCtx)
	if err1 != nil {
		closeQuiet(s.localSrv)
	}
	if err2 != nil {
		closeQuiet(s.artifactSrv)
	}
	s.wg.Wait()
	return errors.Join(err1, err2)
}

func generateRandomBase() (string, error) {
	var raw [32]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", fmt.Errorf("localui: generate random base: %w", err)
	}
	defer clear(raw[:])
	base := "/" + hex.EncodeToString(raw[:])
	validated, err := policy.ValidateLocalBase(base)
	if err != nil {
		return "", fmt.Errorf("localui: validate generated base: %w", err)
	}
	return validated, nil
}

// ---------------------------------------------------------------- Shared Security Middleware

type noCookieWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *noCookieWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *noCookieWriter) Flush() {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.ResponseWriter.Header().Del("Set-Cookie")
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *noCookieWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.ResponseWriter.Header().Del("Set-Cookie")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noCookieWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func extractRawRequestPath(r *http.Request) string {
	if r.RequestURI != "" {
		raw := r.RequestURI
		if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
			raw = raw[:idx]
		}
		if strings.HasPrefix(raw, "/") {
			return raw
		}
	}
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

func hasUnsafePathBytes(p string) bool {
	if strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') || strings.Contains(p, "//") {
		return true
	}
	low := strings.ToLower(p)
	for _, bad := range [...]string{"%2e", "%2f", "%5c", "%00"} {
		if strings.Contains(low, bad) {
			return true
		}
	}
	current := p
	for range 2 {
		next, ok := artifacts.PercentDecode(current)
		if !ok {
			return true
		}
		if strings.ContainsRune(next, 0) || strings.ContainsRune(next, '\\') || strings.Contains(next, "//") {
			return true
		}
		if next == current {
			break
		}
		current = next
	}
	if strings.ContainsRune(current, 0) || strings.ContainsRune(current, '\\') || strings.ContainsRune(current, '%') || strings.Contains(current, "//") {
		return true
	}
	for seg := range strings.SplitSeq(current, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// stripBaseConstantTime checks that both raw and parsed request paths start with base
// in constant time and contain no traversal or backslash/NUL escapes.
func stripBaseConstantTime(r *http.Request, base string) (relPath string, rawRel string, ok bool) {
	rawPath := extractRawRequestPath(r)
	parsedPath := r.URL.Path
	if hasUnsafePathBytes(rawPath) || hasUnsafePathBytes(parsedPath) {
		return "", "", false
	}
	if len(rawPath) < len(base) || len(parsedPath) < len(base) {
		return "", "", false
	}
	rawOK := subtle.ConstantTimeCompare([]byte(rawPath[:len(base)]), []byte(base)) == 1
	parsedOK := subtle.ConstantTimeCompare([]byte(parsedPath[:len(base)]), []byte(base)) == 1
	if !rawOK || !parsedOK {
		return "", "", false
	}
	rawTail := rawPath[len(base):]
	parsedTail := parsedPath[len(base):]
	if rawTail != "" && rawTail[0] != '/' {
		return "", "", false
	}
	if parsedTail != "" && parsedTail[0] != '/' {
		return "", "", false
	}
	if parsedTail == "" {
		parsedTail = "/"
	}
	if rawTail == "" {
		rawTail = "/"
	}
	return parsedTail, rawTail, true
}

func applyLocalBaseHeaders(h http.Header, frameSrc string) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", localCSPPreamble+"frame-src "+frameSrc+localCSPTrailer)
}

func applyArtifactOriginHeaders(h http.Header, localOrigin string) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	// Strictly NO allow-same-origin in sandbox CSP.
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors "+localOrigin)
}

// ---------------------------------------------------------------- LocalOrigin Handler

func (s *Server) buildLocalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleOverview)
	mux.HandleFunc("HEAD /{$}", s.handleOverview)

	mux.HandleFunc("GET /skills", s.handleSkills)
	mux.HandleFunc("HEAD /skills", s.handleSkills)
	mux.HandleFunc("GET /skills/{home}/{slug}", s.handleSkillDetail)
	mux.HandleFunc("HEAD /skills/{home}/{slug}", s.handleSkillDetail)
	mux.HandleFunc("GET /skills/{home}/{slug}/files/{path...}", s.handleSkillFile)
	mux.HandleFunc("HEAD /skills/{home}/{slug}/files/{path...}", s.handleSkillFile)

	mux.HandleFunc("GET /instructions", s.handleInstructions)
	mux.HandleFunc("HEAD /instructions", s.handleInstructions)
	mux.HandleFunc("GET /instructions/{scope}/{file}", s.handleInstructionDetail)
	mux.HandleFunc("HEAD /instructions/{scope}/{file}", s.handleInstructionDetail)

	mux.HandleFunc("GET /memory", s.handleMemory)
	mux.HandleFunc("HEAD /memory", s.handleMemory)
	mux.HandleFunc("GET /memory/{name}", s.handleMemoryDetail)
	mux.HandleFunc("HEAD /memory/{name}", s.handleMemoryDetail)

	mux.HandleFunc("GET /hooks", s.handleHooks)
	mux.HandleFunc("HEAD /hooks", s.handleHooks)

	mux.HandleFunc("GET /mcp", s.handleMCP)
	mux.HandleFunc("HEAD /mcp", s.handleMCP)

	mux.HandleFunc("GET /agents", s.handleAgents)
	mux.HandleFunc("HEAD /agents", s.handleAgents)
	mux.HandleFunc("GET /agents/{slug}", s.handleAgentDetail)
	mux.HandleFunc("HEAD /agents/{slug}", s.handleAgentDetail)
	mux.HandleFunc("GET /agents/{slug}/avatar", s.handleAgentAvatar)
	mux.HandleFunc("HEAD /agents/{slug}/avatar", s.handleAgentAvatar)

	mux.HandleFunc("GET /routines", s.handleRoutines)
	mux.HandleFunc("HEAD /routines", s.handleRoutines)
	mux.HandleFunc("GET /routines/{slug}", s.handleRoutineDetail)
	mux.HandleFunc("HEAD /routines/{slug}", s.handleRoutineDetail)

	mux.HandleFunc("GET /artifacts", s.handleArtifacts)
	mux.HandleFunc("HEAD /artifacts", s.handleArtifacts)
	mux.HandleFunc("GET /artifacts/{slug}", s.handleArtifactDetail)
	mux.HandleFunc("HEAD /artifacts/{slug}", s.handleArtifactDetail)
	mux.HandleFunc("GET /artifacts/{slug}/v/{ver}", s.handleArtifactDetailVersion)
	mux.HandleFunc("HEAD /artifacts/{slug}/v/{ver}", s.handleArtifactDetailVersion)

	mux.HandleFunc("GET /_desktop/this-machine", s.handleThisMachine)
	mux.HandleFunc("HEAD /_desktop/this-machine", s.handleThisMachine)

	mux.HandleFunc("GET /static/{path...}", s.handleStatic)
	mux.HandleFunc("HEAD /static/{path...}", s.handleStatic)

	mux.HandleFunc("GET /ui/events", s.handleUIEvents)
	mux.HandleFunc("HEAD /ui/events", s.handleUIEvents)

	return http.HandlerFunc(func(rawW http.ResponseWriter, r *http.Request) {
		w := &noCookieWriter{ResponseWriter: rawW}
		r.Header.Del("Cookie")
		applyLocalBaseHeaders(w.Header(), "'none'")

		if r.Host != s.localAddr {
			writePlain(w, r, http.StatusMisdirectedRequest, "Misdirected request.\n")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writePlain(w, r, http.StatusMethodNotAllowed, "Method not allowed.\n")
			return
		}
		relPath, rawRel, ok := stripBaseConstantTime(r, s.localBase)
		if !ok {
			writePlain(w, r, http.StatusNotFound, "Not in the mixtape.\n")
			return
		}

		cloned := r.Clone(r.Context())
		u := *r.URL
		u.Path = relPath
		if rawRel != relPath {
			u.RawPath = rawRel
		} else {
			u.RawPath = ""
		}
		cloned.URL = &u

		if _, pattern := mux.Handler(cloned); pattern != "" {
			mux.ServeHTTP(w, cloned)
			return
		}
		s.renderNotFound(w, cloned)
	})
}

func (s *Server) buildLocalInput(snap *Snapshot, includeMirror bool) webviews.LocalInput {
	s.onlineMu.RLock()
	online := s.online
	statusTitle := s.statusTitle
	s.onlineMu.RUnlock()

	gen := s.events.Current()
	in := webviews.LocalInput{
		Base:             s.localBase,
		HubOrigin:        snap.Config.HubOrigin(),
		HubName:          snap.Config.HubDisplayName(),
		MachineName:      snap.Config.Machine,
		HomeDir:          s.home,
		KnowledgeDir:     snap.KnowledgeDir,
		LocalOnline:      online,
		StatusTitle:      statusTitle,
		UIGen:            &gen,
		Catalog:          &snap.Catalog,
		Harnesses:        snap.Harnesses,
		Outside:          &snap.Outside,
		Overrides:        &snap.Overrides,
		ArtifactOrigin:   s.artifactOrigin,
		ArtifactsOn:      snap.ArtifactsOn,
		CookiesOn:        snap.CookiesOn,
		BoardOn:          snap.BoardOn,
		RoutinesT3Backup: snap.RoutinesT3Backup,
		Projects:         snap.Projects,
		Dream:            snap.Dream,
	}
	if includeMirror {
		in.ArtifactMirror = s.cache.ArtifactMirror()
	}
	return in
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, snap.ArtifactsOn)
	s.renderHTML(w, r, http.StatusOK, "overview.html", webviews.BuildOverviewView(in))
}

func (s *Server) handleSkills(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	q := r.URL.Query()
	view := webviews.BuildSkillsView(in, webviews.SkillsQuery{
		Scope:     q.Get("scope"),
		Q:         q.Get("q"),
		Attention: q.Get("attention") == "1",
		Open:      q.Get("open"),
	})
	s.renderHTML(w, r, http.StatusOK, "skills.html", view)
}

func parseSkillHome(raw string) (catalog.SkillHome, bool) {
	switch {
	case raw == "private":
		return catalog.PrivateHome(), true
	case raw == "public":
		return catalog.PublicHome(), true
	case strings.HasPrefix(raw, "project:"):
		slug, err := kernel.NewSlug(strings.TrimPrefix(raw, "project:"))
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	default:
		slug, err := kernel.NewSlug(raw)
		if err != nil {
			return catalog.SkillHome{}, false
		}
		return catalog.ProjectHome(slug), true
	}
}

func (s *Server) handleSkillDetail(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.renderNotFound(w, r)
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("slug"))
	if err != nil {
		s.renderNotFound(w, r)
		return
	}
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildSkillDetailView(in, home, slug, r.URL.Query().Get("scope"))
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "skill.html", view)
}

func (s *Server) handleSkillFile(w http.ResponseWriter, r *http.Request) {
	home, ok := parseSkillHome(r.PathValue("home"))
	if !ok {
		s.renderNotFound(w, r)
		return
	}
	slug, err := kernel.NewSlug(r.PathValue("slug"))
	if err != nil {
		s.renderNotFound(w, r)
		return
	}
	rel := r.PathValue("path")
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || strings.ContainsRune(rel, '\\') || strings.ContainsRune(rel, 0) {
		s.renderNotFound(w, r)
		return
	}
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildSkillFileView(in, home, slug, rel)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "skill_file.html", view)
}

func (s *Server) handleInstructions(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	s.renderHTML(w, r, http.StatusOK, "instructions.html", webviews.BuildInstructionsView(in, r.URL.Query().Get("scope")))
}

func (s *Server) handleInstructionDetail(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	file := r.PathValue("file")
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildInstructionDetailView(in, scope, file)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "instruction.html", view)
}

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	q := r.URL.Query()
	view := webviews.BuildMemoryView(in, webviews.MemoryQuery{
		Scope: q.Get("scope"),
		Q:     q.Get("q"),
		Host:  q.Get("host"),
		Kind:  q.Get("kind"),
	})
	s.renderHTML(w, r, http.StatusOK, "memory.html", view)
}

func (s *Server) handleMemoryDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildMemoryPageView(in, name)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "memory_page.html", view)
}

func (s *Server) handleHooks(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	q := r.URL.Query()
	s.renderHTML(w, r, http.StatusOK, "hooks.html", webviews.BuildHooksView(in, q.Get("scope"), q.Get("open")))
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	s.renderHTML(w, r, http.StatusOK, "mcp.html", webviews.BuildMCPView(in))
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	s.renderHTML(w, r, http.StatusOK, "agents.html", webviews.BuildAgentsView(in))
}

func (s *Server) handleAgentDetail(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(r.PathValue("slug"))
	if err != nil {
		s.renderNotFound(w, r)
		return
	}
	fileParam := strings.TrimSpace(r.URL.Query().Get("file"))
	if fileParam != "" {
		if pathErr := coreagents.ValidateIndexedMarkdownPath(fileParam); pathErr != nil {
			writePlain(w, r, http.StatusBadRequest, "Invalid workspace file path.\n")
			return
		}
	}
	tabParam := strings.TrimSpace(r.URL.Query().Get("tab"))
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildAgentDetailViewWithTab(in, slug, tabParam, fileParam)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "agent_detail.html", view)
}

func (s *Server) handleAgentAvatar(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		writePlain(w, r, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	snap := s.cache.Get()
	ws, found := webviews.FindWorkspaceBySlug(snap.Catalog.Workspaces, slug)
	if !found {
		writePlain(w, r, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	data, contentType, _, rErr := webviews.ReadAgentAvatar(snap.KnowledgeDir, ws)
	if rErr != nil {
		writePlain(w, r, http.StatusNotFound, "Avatar not found.\n")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		writeQuiet(w, data)
	}
}

func (s *Server) handleRoutines(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	s.renderHTML(w, r, http.StatusOK, "routines.html", webviews.BuildLocalRoutinesList(in, r.URL.Query().Get("source")))
}

func (s *Server) handleRoutineDetail(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.renderNotFound(w, r)
		return
	}
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	view, found := webviews.BuildLocalRoutineDetail(in, slug)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	s.renderHTML(w, r, http.StatusOK, "routine_detail.html", view)
}

func (s *Server) handleArtifacts(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, true)
	s.renderHTML(w, r, http.StatusOK, "artifacts.html", webviews.BuildArtifactsView(in))
}

func (s *Server) handleArtifactDetail(w http.ResponseWriter, r *http.Request) {
	var ver uint32
	if rawV := strings.TrimSpace(r.URL.Query().Get("v")); rawV != "" {
		if n, err := strconv.ParseUint(rawV, 10, 32); err == nil && n > 0 {
			ver = uint32(n)
		}
	}
	s.serveArtifactDetail(w, r, r.PathValue("slug"), r.URL.Query().Get("tab"), ver)
}

func (s *Server) handleArtifactDetailVersion(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseUint(r.PathValue("ver"), 10, 32)
	if err != nil || n == 0 {
		s.renderNotFound(w, r)
		return
	}
	s.serveArtifactDetail(w, r, r.PathValue("slug"), r.URL.Query().Get("tab"), uint32(n))
}

func (s *Server) serveArtifactDetail(w http.ResponseWriter, r *http.Request, rawSlug, tab string, ver uint32) {
	slug, err := artifacts.NewSiteSlug(rawSlug)
	if err != nil {
		s.renderNotFound(w, r)
		return
	}
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, true)
	view, found := webviews.BuildArtifactDetailView(in, slug, tab, ver)
	if !found {
		s.renderNotFound(w, r)
		return
	}
	// Prefix ArtifactBase onto FrameSrc so ArtifactOrigin enforces its 256-bit
	// capability prefix for the sandboxed preview iframe. OpenHref and file links
	// target HubOrigin (/a/...) directly when configured (or stay empty when unpaired).
	view.FrameSrc = s.prefixArtifactBase(view.FrameSrc)

	// Relax ONLY frame-src to the exact ArtifactOrigin on the artifact detail page.
	applyLocalBaseHeaders(w.Header(), s.artifactOrigin)
	s.renderHTML(w, r, http.StatusOK, "artifact.html", view)
}

func (s *Server) prefixArtifactBase(raw string) string {
	prefix := s.artifactOrigin + "/"
	if !strings.HasPrefix(raw, prefix) {
		return raw
	}
	rest := strings.TrimPrefix(raw, s.artifactOrigin)
	if strings.HasPrefix(rest, s.artifactBase+"/") {
		return raw
	}
	return s.artifactOrigin + s.artifactBase + rest
}

func (s *Server) handleThisMachine(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	page := webviews.BuildLocalPage(in, policy.ThisMachinePath, "This machine", "global", false)
	s.renderHTML(w, r, http.StatusOK, "desktop_this_machine.html", webviews.DesktopThisMachinePage{
		Page:         page,
		InDesktopApp: isDesktopV2UserAgent(r.Header.Get("User-Agent")),
	})
}

func isDesktopV2UserAgent(ua string) bool {
	idx := strings.Index(ua, "MixtapeDesktop/")
	if idx < 0 {
		return false
	}
	rest := ua[idx+len("MixtapeDesktop/"):]
	if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
		rest = rest[:sp]
	}
	v, err := strconv.Atoi(strings.TrimSpace(rest))
	return err == nil && v >= 2
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	rel := r.PathValue("path")
	if rel == "" || strings.Contains(rel, "..") || strings.ContainsRune(rel, '\\') {
		writePlain(w, r, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	var asset *webviews.Asset
	cacheControl := webviews.CacheNoCache
	if ver, name, ok := strings.Cut(rel, "/"); ok && isHex8(ver) {
		if a := webviews.LookupAsset(name); a != nil {
			asset = a
			cssVer := ""
			if css := webviews.LookupAsset("mixtape.css"); css != nil {
				cssVer = css.Version
			}
			if ver == a.Version || (strings.HasPrefix(name, "fonts/") && ver == cssVer) {
				cacheControl = webviews.CacheImmutable
			}
		}
	}
	if asset == nil {
		asset = webviews.LookupAsset(rel)
	}
	if asset == nil {
		writePlain(w, r, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}

	// Serve raw uncompressed bytes on loopback (zero Content-Encoding overhead).
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", asset.ETag())
	if etagMatches(r.Header, asset.Version) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", asset.MIME)
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.Raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		writeQuiet(w, asset.Raw)
	}
}

func (s *Server) handleUIEvents(w http.ResponseWriter, r *http.Request) {
	s.events.serveHTTP(w, r)
}

func (s *Server) renderNotFound(w http.ResponseWriter, r *http.Request) {
	snap := s.cache.Get()
	in := s.buildLocalInput(snap, false)
	page := webviews.BuildLocalPage(in, "", "Not found", "global", false)
	s.renderHTML(w, r, http.StatusNotFound, "not_found.html", webviews.NotFoundPage{Page: page})
}

func (s *Server) renderHTML(w http.ResponseWriter, r *http.Request, status int, tmpl string, data any) {
	var buf bytes.Buffer
	if err := webviews.DefaultEngine().RenderPage(&buf, tmpl, data); err != nil {
		writePlain(w, r, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	body := buf.Bytes()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		writeQuiet(w, body)
	}
}

// ---------------------------------------------------------------- ArtifactOrigin Handler

func (s *Server) buildArtifactHandler() http.Handler {
	return http.HandlerFunc(func(rawW http.ResponseWriter, r *http.Request) {
		w := &noCookieWriter{ResponseWriter: rawW}
		r.Header.Del("Cookie")
		applyArtifactOriginHeaders(w.Header(), s.localOrigin)
		if r.Header.Get("Origin") == "null" {
			w.Header().Set("Access-Control-Allow-Origin", "null")
		}
		w.Header().Add("Vary", "Origin")

		if r.Host != s.artifactAddr {
			writePlain(w, r, http.StatusMisdirectedRequest, "Misdirected request.\n")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writePlain(w, r, http.StatusMethodNotAllowed, "Method not allowed.\n")
			return
		}
		relPath, rawRel, ok := stripBaseConstantTime(r, s.artifactBase)
		if !ok {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}

		// Parse strictly /a/<slug>/v/<ver>[/<filePath...>]
		slug, ver, subPath, valid := parseArtifactRequestPath(relPath, rawRel)
		if !valid {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}

		mirror := s.cache.ArtifactMirror()
		if mirror == nil {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}
		manifest, err := mirror.Manifest(slug, ver)
		if err != nil || manifest == nil || manifest.Site != slug || manifest.Version != ver {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}

		s.serveMirroredManifest(w, r, mirror.Root(), manifest, subPath)
	})
}

func parseArtifactRequestPath(relPath, rawRel string) (artifacts.SiteSlug, artifacts.VersionNo, string, bool) {
	rest, ok := strings.CutPrefix(relPath, "/a/")
	if !ok {
		return "", 0, "", false
	}
	rawRest, okRaw := strings.CutPrefix(rawRel, "/a/")
	if !okRaw {
		return "", 0, "", false
	}

	parts := strings.SplitN(rest, "/", 4)
	rawParts := strings.SplitN(rawRest, "/", 4)
	if len(parts) < 3 || len(rawParts) < 3 || parts[1] != "v" || rawParts[1] != "v" {
		return "", 0, "", false
	}
	slug, err := artifacts.NewSiteSlug(parts[0])
	if err != nil {
		return "", 0, "", false
	}
	v64, err := strconv.ParseUint(parts[2], 10, 32)
	if err != nil || v64 == 0 {
		return "", 0, "", false
	}
	ver, okV := artifacts.NewVersionNo(uint32(v64))
	if !okV {
		return "", 0, "", false
	}
	subPath := "/"
	if len(rawParts) == 4 && rawParts[3] != "" {
		subPath = "/" + rawParts[3]
	}
	return slug, ver, subPath, true
}

func artifactWantsHTML(h http.Header) bool {
	if dest := h.Get("Sec-Fetch-Dest"); dest != "" {
		return dest == "document" || dest == "iframe" || dest == "frame"
	}
	return strings.Contains(h.Get("Accept"), "text/html")
}

func (s *Server) serveMirroredManifest(
	w http.ResponseWriter,
	r *http.Request,
	mirrorRoot string,
	manifest *artifacts.VersionManifest,
	subPath string,
) {
	res := artifacts.Resolve(manifest.Files, manifest.Config, subPath, artifactWantsHTML(r.Header))
	switch v := res.(type) {
	case artifacts.ResolutionFile:
		entry, ok := manifest.Files[v.Path]
		if !ok {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}
		code := int(v.Status)
		if code < 200 || code > 599 {
			code = http.StatusOK
		}
		s.serveMirroredBlob(w, r, mirrorRoot, entry, code)
	case artifacts.ResolutionMarkdown:
		entry, ok := manifest.Files[v.Path]
		if !ok {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}
		if r.URL.Query().Has("raw") {
			s.serveMirroredBlob(w, r, mirrorRoot, entry, http.StatusOK)
			return
		}
		data, err := readMirroredBlob(mirrorRoot, entry)
		if err != nil {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}
		title := manifest.Config.Meta.Title
		if title == "" {
			title = v.Path.Name()
		}
		rendered := webviews.RenderArtifactMarkdown(string(data))
		doc := fmt.Sprintf("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>%s</title></head><body>%s</body></html>\n", html.EscapeString(title), string(rendered))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(doc)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			writeQuiet(w, []byte(doc))
		}
	case artifacts.ResolutionListing:
		entries := artifacts.Listing(manifest.Files, v.Dir)
		var b strings.Builder
		fmt.Fprintf(&b, "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>/%s</title></head><body><h1>Index of /%s</h1><ul>", html.EscapeString(v.Dir), html.EscapeString(v.Dir))
		if v.Dir != "" {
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
		doc := b.String()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(doc)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			writeQuiet(w, []byte(doc))
		}
	case artifacts.ResolutionNotFound:
		if v.Page != nil {
			if entry, ok := manifest.Files[*v.Page]; ok {
				s.serveMirroredBlob(w, r, mirrorRoot, entry, http.StatusNotFound)
				return
			}
		}
		writePlain(w, r, http.StatusNotFound, "Not found.\n")
	case artifacts.ResolutionRedirect:
		inside := strings.HasPrefix(v.Location, "/") && !strings.HasPrefix(v.Location, "//")
		if !inside {
			writePlain(w, r, http.StatusNotFound, "Not found.\n")
			return
		}
		prefix := s.artifactBase + "/a/" + manifest.Site.String() + "/v/" + manifest.Version.String()
		code := int(v.Status)
		if code < 300 || code > 399 {
			code = http.StatusTemporaryRedirect
		}
		w.Header().Set("Location", prefix+v.Location)
		w.WriteHeader(code)
		return
	default:
		writePlain(w, r, http.StatusNotFound, "Not found.\n")
	}
}

func readMirroredBlob(mirrorRoot string, entry artifacts.FileEntry) ([]byte, error) {
	if entry.Size > artifacts.MaxFileBytes {
		return nil, safefs.ErrTooLarge
	}
	hexHash := entry.Blob.Hex()
	if len(hexHash) != 64 {
		return nil, errors.New("invalid blob digest")
	}
	blobPath := filepath.Join(mirrorRoot, ".blobs", hexHash[:2], hexHash)
	limit := min(int64(entry.Size), maxArtifactBlobBytes) // #nosec G115 -- bounded by artifacts.MaxFileBytes
	data, err := safefs.ReadBoundedRegular(blobPath, limit)
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) != entry.Size {
		return nil, errors.New("mirrored blob size mismatch")
	}
	return data, nil
}

func (s *Server) serveMirroredBlob(w http.ResponseWriter, r *http.Request, mirrorRoot string, entry artifacts.FileEntry, status int) {
	data, err := readMirroredBlob(mirrorRoot, entry)
	if err != nil {
		writePlain(w, r, http.StatusNotFound, "Not found.\n")
		return
	}
	ct := entry.MIME
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		writeQuiet(w, data)
	}
}

// ---------------------------------------------------------------- Helpers

func closeQuiet(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		return
	}
}

func writeQuiet(w io.Writer, b []byte) {
	if _, err := w.Write(b); err != nil {
		return
	}
}

func writePlain(w http.ResponseWriter, r *http.Request, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(msg)))
	w.WriteHeader(status)
	if r == nil || r.Method != http.MethodHead {
		writeQuiet(w, []byte(msg))
	}
}

func isHex8(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func etagMatches(h http.Header, version string) bool {
	for _, raw := range h.Values("If-None-Match") {
		for part := range strings.SplitSeq(raw, ",") {
			tag := strings.TrimSpace(part)
			tag = strings.TrimPrefix(tag, "W/")
			tag = strings.Trim(tag, `"`)
			if tag == "*" || tag == version {
				return true
			}
		}
	}
	return false
}
