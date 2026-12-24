//go:build unix

package overlay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/board"
	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/webviews"
)

// OverlayBoardCSP is the strict CSP applied to GET /__mixtape__/board:
// zero inline scripts or styles (matching Mixtape Hub), while allowing
// embedding from T3 Code Desktop and loopback hosts (matching BoardPreviewCSP).
const OverlayBoardCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src 'self'; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'self' t3code://app t3code-dev://app http://127.0.0.1:* http://localhost:*"

// OverlayBoardPath is the local embedded Work Board HTML endpoint.
const OverlayBoardPath = "/__mixtape__/board"

// OverlayBoardEventsPath is the lightweight board generation SSE endpoint.
const OverlayBoardEventsPath = "/__mixtape__/board/events"

// OverlayStaticPrefix mounts read-only embedded webviews static assets.
const OverlayStaticPrefix = "/__mixtape__/static/"

var computeOverlayBuildID = sync.OnceValue(func() string {
	h := sha256.New()
	_, _ = h.Write([]byte("mixtape-overlay-build-v1\x00"))
	_, _ = h.Write([]byte(OverlayJSTemplate))
	_, _ = h.Write([]byte("\x00"))
	_, _ = h.Write([]byte(OverlayCoreJS))
	for _, name := range []string{"mixtape.css", "mixtape.js", "board.js", "optimistic.css"} {
		if a := webviews.LookupAsset(name); a != nil {
			_, _ = h.Write([]byte("\x00"))
			_, _ = h.Write([]byte(a.Version))
		}
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
})

// BuildID returns a deterministic content-derived build identifier for the
// embedded overlay and Work Board assets so long-lived host windows detect restarts
// after self-updates.
func BuildID() string {
	return computeOverlayBuildID()
}

func (s *State) subscribeBoardEvents() (uint64, chan uint64, func()) {
	ch := make(chan uint64, 4)
	s.boardMu.Lock()
	if s.boardSubs == nil {
		s.boardSubs = make(map[chan uint64]struct{})
	}
	s.boardSubs[ch] = struct{}{}
	gen := s.boardCache.generation
	s.boardMu.Unlock()

	unsub := func() {
		s.boardMu.Lock()
		delete(s.boardSubs, ch)
		s.boardMu.Unlock()
	}
	return gen, ch, unsub
}

func (s *State) notifyBoardSubscribersLocked(gen uint64) {
	for ch := range s.boardSubs {
		select {
		case ch <- gen:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- gen:
			default:
			}
		}
	}
}

func (s *State) collectBoardWithContextsCached(ctx context.Context) (board.CollectedBoard, error) {
	s.boardMu.Lock()
	if s.BoardCacheTTL > 0 && s.boardCache.entry != nil && time.Since(s.boardCache.entry.at) < s.BoardCacheTTL {
		cached := s.boardCache.entry.collected
		s.boardMu.Unlock()
		return cached, nil
	}
	genBefore := s.boardCache.generation
	s.boardMu.Unlock()

	machineName := "This machine"
	if cfg, ok := loadClientConfigBasic(s.Paths.Config); ok && strings.TrimSpace(cfg.machine) != "" {
		machineName = cfg.machine
	}
	colCfg := board.DefaultCollectorConfig(s.Paths.Home, machineName)
	colCfg.T3UserdataDir = s.resolveBoardUserdataDir()
	colCfg.SQLite3Bin = s.BoardSQLite3BinOverride
	colCfg.SQLiteTimeout = board.DefaultSQLiteTimeout

	collected, err := board.CollectMachineBoardWithContexts(ctx, colCfg)
	if err != nil {
		return board.CollectedBoard{}, err
	}

	if s.BoardCacheTTL > 0 {
		s.boardMu.Lock()
		if s.boardCache.generation == genBefore {
			s.boardCache.entry = &boardCacheEntry{
				at:        time.Now(),
				collected: collected,
			}
		}
		s.boardMu.Unlock()
	}
	return collected, nil
}

func (s *State) handleStaticAsset(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodRejected(w, r)
		return
	}

	strippedPath := strings.TrimPrefix(r.URL.Path, webviews.OverlayBase)
	challenge, hasChallenge := extractChallenge(r.Header)
	if hasChallenge {
		a, cc, ok := webviews.ResolveStatic(strippedPath)
		if !ok {
			s.writeSignedResponse(w, challenge, true, r.URL.RequestURI(), http.StatusNotFound, "text/plain; charset=utf-8", "", []byte("Not in the mixtape.\n"))
			return
		}
		h := w.Header()
		applySecurityHeaders(h)
		h.Set("Cache-Control", cc)
		h.Set("ETag", a.ETag())
		h.Set("Content-Type", a.MIME)
		if proof, err := s.Identity.SignResponse(challenge, r.URL.RequestURI(), http.StatusOK, a.MIME, a.Raw); err == nil {
			h.Set(DesktopFrontendHeader, s.Identity.Instance())
			h.Set(DesktopFrontendProof, proof)
		}
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			//nolint:gosec // G705: embedded read-only Mixtape webviews static asset.
			if _, err := w.Write(a.Raw); err != nil {
				_ = err
			}
		}
		return
	}

	cloned := r.Clone(r.Context())
	cloned.URL.Path = strippedPath
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	webviews.ServeStatic(w, cloned)
}

func (s *State) handleBoardPage(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodRejected(w, r)
		return
	}
	s.serveBoardPage(w, r)
}

func (s *State) serveBoardPage(w http.ResponseWriter, r *http.Request) {
	challenge, hasChallenge := extractChallenge(r.Header)
	pq := r.URL.RequestURI()
	if pq == "" {
		pq = OverlayBoardPath
	}

	localParam := strings.TrimSpace(r.URL.Query().Get("local"))
	forceLocal := localParam == "1" || strings.EqualFold(localParam, "true")
	if !forceLocal {
		if s.tryProxyHubBoardPage(w, r, challenge, hasChallenge, pq) {
			return
		}
	}

	s.renderLocalBoardPage(w, r, challenge, hasChallenge, pq)
}

func (s *State) renderLocalBoardPage(w http.ResponseWriter, r *http.Request, challenge string, hasChallenge bool, pq string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set(OverlayBoardSourceHeader, "local")

	collected, err := s.collectBoardWithContextsCached(r.Context())
	if err != nil {
		s.writeSignedResponseWithMethod(w, r.Method, challenge, hasChallenge, pq, http.StatusInternalServerError, "text/plain; charset=utf-8", OverlayBoardCSP, []byte("Couldn't load local Work Board.\n"))
		return
	}

	now := s.now().UTC()
	q := r.URL.Query()
	attDir := board.AttachmentsDir(s.resolveBoardUserdataDir())

	ttl := s.BoardPreviewGrantTTL
	if ttl <= 0 {
		ttl = BoardPreviewGrantTTLSecs * time.Second
	}
	ttlSecs := uint64(ttl / time.Second)
	expiresAt := unixSecs(now) + ttlSecs

	boardPage := webviews.BuildBoardPage(webviews.BuildBoardPageInput{
		Page: webviews.Page{
			Title:   "Work Board",
			Section: "/board",
			Base:    webviews.OverlayBase,
		},
		Reports:         []coreboard.MachineReport{collected.Report},
		ActiveTab:       q.Get("tab"),
		SelectedProject: q.Get("project"),
		SelectedMachine: q.Get("machine"),
		SelectedFeature: q.Get("feature"),
		RequestedNeed:   q.Get("need"),
		OpenReaderKey:   q.Get("reader"),
		ThisMachineID:   collected.Report.MachineID,
		BoardEmbed:      true,
		EmbedTheme:      q.Get("theme"),
		BoardEventsURL:  OverlayBoardEventsPath,
		Now:             now,
		HydrateContext: func(_ string, ctxRef *coreboard.ThreadContextRef, fallbackText string) webviews.HydratedBoardContext {
			if ctxRef != nil && coreboard.IsValidSHA256Hex(ctxRef.SHA256) {
				if raw, ok := collected.Contexts[ctxRef.SHA256]; ok && len(raw) > 0 {
					var tc coreboard.ThreadContext
					if json.Unmarshal(raw, &tc) == nil && len(tc.Messages) > 0 {
						return webviews.HydrateThreadContext(&tc, now)
					}
				}
			}
			return webviews.HydratedBoardContext{
				LatestHTML: webviews.RenderBoardMarkdown(fallbackText),
			}
		},
		BuildPreviews: func(_ string, refs []coreboard.PreviewRef) []webviews.BoardPreviewCard {
			if len(refs) == 0 {
				return nil
			}
			out := make([]webviews.BoardPreviewCard, 0, len(refs))
			for _, prev := range refs {
				fn, ok := prev.Filename()
				if !ok {
					continue
				}
				stem, ext, _, okName := board.ParsePreviewFilename(fn)
				if !okName {
					continue
				}
				if _, _, exists := board.ResolveAttachmentPath(attDir, stem, ext); !exists {
					continue
				}
				grant := MintPreviewGrantAt(s.Identity.APIToken().Bytes(), fn, expiresAt)
				isHTML := prev.Kind == coreboard.PreviewHTMLRender
				kindLbl := "Visual Preview"
				if isHTML {
					kindLbl = "HTML Render"
				}
				title := prev.Title
				if title == "" {
					title = "Preview"
				}
				out = append(out, webviews.BoardPreviewCard{
					KindLabel: kindLbl,
					Title:     title,
					URL:       fmt.Sprintf("/__mixtape__/board-preview/~%s/%s", grant, fn),
					IsHTML:    isHTML,
				})
			}
			return out
		},
	})

	var buf bytes.Buffer
	if renderErr := webviews.DefaultEngine().RenderPage(&buf, "board.html", boardPage); renderErr != nil {
		s.writeSignedResponseWithMethod(w, r.Method, challenge, hasChallenge, pq, http.StatusInternalServerError, "text/plain; charset=utf-8", OverlayBoardCSP, []byte("Couldn't render Work Board.\n"))
		return
	}

	s.writeSignedResponseWithMethod(w, r.Method, challenge, hasChallenge, pq, http.StatusOK, "text/html; charset=utf-8", OverlayBoardCSP, buf.Bytes())
}

func (s *State) handleBoardEvents(w http.ResponseWriter, r *http.Request) {
	if !hostAllowed(r, s.Port()) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		writeMethodRejected(w, r)
		return
	}

	h := w.Header()
	applySecurityHeaders(h)
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, okFlush := w.(http.Flusher)
	if !okFlush {
		flusher = nil
	}

	gen, ch, unsub := s.subscribeBoardEvents()
	defer unsub()

	buildID := BuildID()
	writeState := func(g uint64) bool {
		frame := fmt.Sprintf("event: state\ndata: {\"gen\":%d,\"build_id\":%q}\n\n", g, buildID)
		if _, err := io.WriteString(w, frame); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	if !writeState(gen) {
		return
	}

	hb := s.Heartbeat
	if hb <= 0 {
		hb = DesktopFrontendHeartbeat
	}
	ticker := time.NewTicker(hb)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case nextGen := <-ch:
			if !writeState(nextGen) {
				return
			}
		case <-ticker.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}
