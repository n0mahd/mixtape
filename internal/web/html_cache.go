package web

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	htmlCacheMaxEntries    = 16
	htmlCacheMaxTotalBytes = 2 << 20 // 2 MiB
	htmlCacheTTL           = 5 * time.Second

	boardMarkdownCacheMaxEntries = 64
)

// ---------------------------------------------------------------- CSRF-Safe Rendered-HTML Micro-Cache

type htmlCacheKey struct {
	route           string
	normalizedQuery string
	signedIn        bool
	canSignIn       bool
	passkeyOnly     bool
	allowLive       bool
	desktopV2       bool
	desktopClientID string
	uiGen           uint64
	snapshotGen     uint64
	syncStateKey    string
	settingsBits    uint8
	stateFP         uint64
	extra           string
}

type htmlCacheEntry struct {
	key  htmlCacheKey
	html []byte
	at   time.Time
}

type htmlMicroCache struct {
	mu            sync.Mutex
	maxEntries    int
	maxTotalBytes int
	ttl           time.Duration
	sentinel      string
	sentinelBytes []byte
	entries       map[htmlCacheKey]*list.Element
	order         *list.List // front = most recently used, back = least recently used
	totalBytes    int
	nowFn         func() time.Time
}

func newHTMLMicroCache(maxEntries, maxTotalBytes int, ttl time.Duration) *htmlMicroCache {
	if maxEntries <= 0 {
		maxEntries = htmlCacheMaxEntries
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = htmlCacheMaxTotalBytes
	}
	if ttl <= 0 {
		ttl = htmlCacheTTL
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand never fails on supported kernels; panic rather than running with a weak sentinel.
		panic("mixtape: crypto/rand failed generating HTML cache CSRF sentinel: " + err.Error())
	}
	sentinel := "__MIXTAPE_CSRF_SENTINEL_" + hex.EncodeToString(raw[:]) + "__"
	return &htmlMicroCache{
		maxEntries:    maxEntries,
		maxTotalBytes: maxTotalBytes,
		ttl:           ttl,
		sentinel:      sentinel,
		sentinelBytes: []byte(sentinel),
		entries:       make(map[htmlCacheKey]*list.Element, maxEntries),
		order:         list.New(),
		nowFn:         time.Now,
	}
}

func (c *htmlMicroCache) get(key htmlCacheKey) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	ent, ok := el.Value.(*htmlCacheEntry)
	if !ok {
		return nil, false
	}
	if c.nowFn().Sub(ent.at) > c.ttl {
		c.removeElementLocked(el)
		return nil, false
	}
	c.order.MoveToFront(el)
	return ent.html, true
}

func (c *htmlMicroCache) put(key htmlCacheKey, htmlBytes []byte) {
	if len(htmlBytes) == 0 || len(htmlBytes) > c.maxTotalBytes {
		return
	}
	stored := make([]byte, len(htmlBytes))
	copy(stored, htmlBytes)

	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.entries[key]; ok {
		c.removeElementLocked(existing)
	}
	for (len(c.entries) >= c.maxEntries || c.totalBytes+len(stored) > c.maxTotalBytes) && c.order.Len() > 0 {
		c.removeElementLocked(c.order.Back())
	}
	if len(c.entries) >= c.maxEntries || c.totalBytes+len(stored) > c.maxTotalBytes {
		return
	}
	ent := &htmlCacheEntry{
		key:  key,
		html: stored,
		at:   c.nowFn(),
	}
	el := c.order.PushFront(ent)
	c.entries[key] = el
	c.totalBytes += len(stored)
}

func (c *htmlMicroCache) removeElementLocked(el *list.Element) {
	if el == nil {
		return
	}
	ent, ok := el.Value.(*htmlCacheEntry)
	if !ok {
		c.order.Remove(el)
		return
	}
	delete(c.entries, ent.key)
	c.order.Remove(el)
	c.totalBytes -= len(ent.html)
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

func (c *htmlMicroCache) stats() (entries, totalBytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries), c.totalBytes
}

func (c *htmlMicroCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[htmlCacheKey]*list.Element, c.maxEntries)
	c.order.Init()
	c.totalBytes = 0
}

type htmlCacheCtxKey struct{}

type htmlCacheContext struct {
	preTakenNotice    string
	hasPreTakenNotice bool
	useSentinel       bool
	sentinel          string
	signedIn          bool
	sessCSRF          string
	key               htmlCacheKey
	noCache           bool
}

func htmlCacheCtxFrom(ctx context.Context) (*htmlCacheContext, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(htmlCacheCtxKey{}).(*htmlCacheContext)
	return v, ok && v != nil
}

func markHTMLNoCache(ctx context.Context) {
	if hctx, ok := htmlCacheCtxFrom(ctx); ok {
		hctx.noCache = true
	}
}

func parseDesktopUA(ua string) (desktopV2 bool, clientID string) {
	if idxD := strings.Index(ua, "MixtapeDesktop/"); idxD >= 0 {
		rest := ua[idxD+len("MixtapeDesktop/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		if v, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && v >= 2 {
			desktopV2 = true
		}
	}
	if idxC := strings.Index(ua, "MixtapeClient/"); idxC >= 0 {
		rest := ua[idxC+len("MixtapeClient/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		clientID = strings.TrimSpace(rest)
	}
	return desktopV2, clientID
}

func (s *Server) buildHTMLCacheKey(r *http.Request, route string, signedIn bool, extra string) htmlCacheKey {
	desktopV2, desktopClientID := parseDesktopUA(r.Header.Get("User-Agent"))
	k := htmlCacheKey{
		route:           route,
		normalizedQuery: r.URL.Query().Encode(),
		signedIn:        signedIn,
		allowLive:       r.Header.Get(webauth.AllowLiveRefreshHeader) == "1",
		desktopV2:       desktopV2,
		desktopClientID: desktopClientID,
		extra:           extra,
	}
	if s.state == nil {
		return k
	}
	k.passkeyOnly = s.state.PasskeyOnly
	if s.state.UIEvents != nil {
		k.uiGen = s.state.UIEvents.Current()
	}
	if s.state.Slices != nil {
		k.snapshotGen = s.state.Slices.Generation.Load()
	}
	if st := s.syncState(); st != nil {
		k.syncStateKey = st.Key()
	}
	var bits uint8
	if s.state.Writer != nil {
		k.canSignIn = true
		ws := s.state.Writer.Settings()
		if ws.PushAfterSave {
			bits |= 1 << 0
		}
		if ws.Cookies {
			bits |= 1 << 1
		}
		if sig := s.state.Writer.CurrentSigner(); sig != nil && sig.HasKeys() {
			bits |= 1 << 3
		}
	}
	if s.state.ArtifactsActive() != nil {
		bits |= 1 << 4
	}
	k.settingsBits = bits
	k.stateFP = s.computeLiveStateFP(route)
	return k
}

func (s *Server) computeLiveStateFP(route string) uint64 {
	h := fnv.New64a()
	var buf [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		_, _ = h.Write(buf[:])
	}
	writeBool := func(b bool) {
		if b {
			writeU64(1)
		} else {
			writeU64(0)
		}
	}
	writeStr := func(v string) {
		writeU64(uint64(len(v)))
		_, _ = h.Write([]byte(v))
	}
	writeOptI64 := func(p *int64) {
		if p == nil {
			writeU64(0)
			return
		}
		writeU64(1)
		writeStr(strconv.FormatInt(*p, 10))
	}

	// Board reports affect both /board and the persistent nav-rail badge on every page.
	if s.state.Board != nil {
		reps := s.state.Board.ListReports()
		writeU64(uint64(len(reps)))
		for _, rep := range reps {
			writeStr(rep.MachineID)
			writeStr(rep.MachineName)
			writeU64(rep.CollectedAt)
			writeU64(uint64(len(rep.WaitingOnYou)))
			writeU64(uint64(len(rep.Threads)))
			writeU64(uint64(len(rep.Workstreams)))
			if rep.RemoteActionsEnabled {
				writeU64(1)
			} else {
				writeU64(0)
			}
			for _, w := range rep.WaitingOnYou {
				writeStr(w.ID)
				writeStr(w.Headline)
			}
		}
		if route == "/board" {
			results := s.state.Board.ListRecentResults(20)
			writeU64(uint64(len(results)))
			for _, res := range results {
				writeStr(res.ID)
				if res.OK {
					writeU64(1)
				} else {
					writeU64(0)
				}
				writeU64(res.FinishedAt)
			}
		}
	}

	if s.state.Writer != nil {
		wr := s.state.Writer
		if wr.Clients != nil {
			clients := wr.Clients.List()
			writeU64(uint64(len(clients)))
			for _, cl := range clients {
				writeStr(cl.ID)
				writeStr(cl.Machine)
				writeStr(cl.User)
				if cl.LastSeen != nil {
					writeU64(*cl.LastSeen)
				} else {
					writeU64(0)
				}
				if cl.Report != nil {
					writeU64(1)
					writeU64(cl.Report.At)
					writeU64(uint64(len(cl.Report.Harnesses)))
					writeU64(uint64(len(cl.Report.Problems)))
					writeU64(uint64(len(cl.Report.AgentsDiscovered)))
					for _, da := range cl.Report.AgentsDiscovered {
						writeStr(da.Provider.ID())
						writeStr(da.Machine)
						writeStr(string(da.SuggestedSlug))
						writeStr(da.ExternalID)
						writeStr(da.DisplayName)
					}
					if cl.Report.T3OverlayEnabled {
						writeU64(1)
					} else {
						writeU64(0)
					}
				} else {
					writeU64(0)
				}
			}
		}
		if wr.Releases != nil {
			nums := wr.Releases.Numbers()
			writeU64(uint64(len(nums)))
			if len(nums) > 0 {
				writeU64(nums[len(nums)-1])
			}
		}
		if wr.Proposals != nil {
			waiting := wr.Proposals.Waiting()
			writeU64(uint64(len(waiting)))
			for _, p := range waiting {
				writeStr(p.ID)
			}
		}
		if wr.FlagAcks != nil {
			acks := wr.FlagAcks.Snapshot()
			writeU64(uint64(len(acks)))
		}
	}

	if route == "/" && s.state.Cookies != nil {
		if idx, err := s.state.Cookies.Index(); err == nil {
			writeU64(idx.Generation)
			writeU64(idx.Policy.Version)
			writeU64(uint64(len(idx.Domains)))
			synced := countSyncedCookieDomains(idx, s.state.Cookies.HubHost())
			if synced < 0 {
				synced = 0
			}
			writeU64(uint64(synced))
		}
	}

	if route == "/cookies" && s.state.Cookies != nil {
		if idx, err := s.state.Cookies.Index(); err == nil {
			writeU64(idx.Generation)
			writeU64(idx.Policy.Version)
			writeStr(string(idx.Policy.Mode))
			writeU64(uint64(len(idx.Machines)))
			writeU64(uint64(len(idx.Domains)))
			writeU64(uint64(len(idx.Seen)))
			writeU64(uint64(len(idx.Policy.Rules)))
			for _, rule := range idx.Policy.Rules {
				writeStr(rule.Pattern)
				writeStr(string(rule.Verdict))
			}
			writeU64(uint64(len(idx.Policy.Revoked)))
			writeU64(uint64(len(idx.Tombstones)))
			mKeys := make([]string, 0, len(idx.Machines))
			for mk := range idx.Machines {
				mKeys = append(mKeys, mk)
			}
			sort.Strings(mKeys)
			for _, mk := range mKeys {
				ms := idx.Machines[mk]
				writeStr(mk)
				writeStr(string(ms.Role))
				if ms.Browser != nil {
					writeU64(1)
					writeStr(string(*ms.Browser))
				} else {
					writeU64(0)
				}
				writeBool(ms.Consent.Source)
				writeBool(ms.Consent.Sink)
				writeU64(uint64(len(ms.Browsers)))
				for _, b := range ms.Browsers {
					writeStr(string(b))
				}
				writeU64(ms.Applied)
				writeOptI64(ms.LastPush)
				writeOptI64(ms.LastSync)
				if ms.Source != nil {
					writeU64(1)
					writeBool(ms.Source.NoBrowsers)
					writeU64(uint64(ms.Source.Undecryptable))
					if ms.Source.KeyringIssue != nil {
						writeU64(1)
						writeStr(string(*ms.Source.KeyringIssue))
					} else {
						writeU64(0)
					}
					writeOptI64(ms.Source.ReadAt)
				} else {
					writeU64(0)
				}
				if ms.Sink != nil {
					writeU64(1)
					writeStr(string(ms.Sink.Browser))
					writeBool(ms.Sink.Open)
					writeOptI64(ms.Sink.InjectedAt)
					if ms.Sink.CDPPort != nil {
						writeU64(1)
						writeU64(uint64(*ms.Sink.CDPPort))
					} else {
						writeU64(0)
					}
				} else {
					writeU64(0)
				}
			}
			dKeys := make([]string, 0, len(idx.Domains))
			for dk := range idx.Domains {
				dKeys = append(dKeys, dk)
			}
			sort.Strings(dKeys)
			for _, dk := range dKeys {
				de := idx.Domains[dk]
				writeStr(dk)
				writeU64(uint64(len(de.Cookies)))
				writeU64(de.Generation)
			}
			sKeys := make([]string, 0, len(idx.Seen))
			for sk := range idx.Seen {
				sKeys = append(sKeys, sk)
			}
			sort.Strings(sKeys)
			for _, sk := range sKeys {
				se := idx.Seen[sk]
				writeStr(sk)
				writeBool(se.Reviewed)
				writeU64(uint64(len(se.By)))
			}
		}
	}

	if (route == "/mcp" || route == "/agents") && s.state.Gateway != nil {
		if route == "/mcp" && s.state.Gateway.Approvals != nil {
			pending := s.state.Gateway.Approvals.ListPending()
			writeU64(uint64(len(pending)))
			for _, pa := range pending {
				writeStr(pa.ID)
				writeU64(pa.ExpiresAt)
			}
		}
		if s.state.Gateway.Keystore() != nil {
			if names, err := s.state.Gateway.Keystore().List(); err == nil {
				writeU64(uint64(len(names)))
				for _, n := range names {
					writeStr(n)
				}
			}
		}
	}

	if route == "/agents" && s.state.AgentStates != nil {
		if states, err := s.state.AgentStates.List(); err == nil {
			writeU64(uint64(len(states)))
			for _, st := range states {
				writeStr(string(st.Slug))
				writeStr(st.Provider.ID())
				if st.LastSyncAt > 0 {
					writeU64(uint64(st.LastSyncAt)) // #nosec G115 -- checked > 0
				} else {
					writeU64(0)
				}
				writeStr(st.LastError)
				writeU64(uint64(len(st.Files)))
				writeU64(uint64(len(st.Conflicts)))
			}
		}
	}

	if route == "/artifacts" {
		if st := s.state.ArtifactsActive(); st != nil {
			writeU64(st.UsageBytes())
			writeU64(st.QuotaBytes())
			if act, err := st.List(false); err == nil {
				writeU64(uint64(len(act)))
				for _, a := range act {
					writeStr(string(a.Slug))
					writeStr(string(a.Visibility))
					writeU64(a.UpdatedAt)
				}
			}
			if del, err := st.List(true); err == nil {
				writeU64(uint64(len(del)))
			}
			if doms, err := st.Domains(); err == nil {
				writeU64(uint64(len(doms)))
			}
		}
	}

	if (route == "/agents" || route == "/instructions" || route == "/memory") && s.state.AgentStates != nil {
		if states, err := s.state.AgentStates.List(); err == nil {
			writeU64(uint64(len(states)))
			for _, st := range states {
				writeStr(string(st.Slug))
				writeU64(uint64(max(st.LastSyncAt, 0))) // #nosec G115 -- non-negative timestamp
				writeStr(st.LastError)
				writeStr(st.LastMigrationUndoSHA)
				writeU64(uint64(len(st.Files)))
				writeU64(uint64(len(st.Conflicts)))
			}
		}
	}

	if route == "/settings" || route == "/routines" {
		if hubapi.ReadRoutineSettings(s.state.Sources.Knowledge).T3Backup {
			writeU64(1)
		} else {
			writeU64(0)
		}
		if s.state.RoutineStates != nil {
			if states, err := s.state.RoutineStates.List(); err == nil {
				writeU64(uint64(len(states)))
				for _, st := range states {
					writeStr(string(st.SourceKey))
					writeU64(uint64(max(st.LastSyncAt, 0))) // #nosec G115 -- non-negative timestamp
					writeStr(st.LastError)
					writeU64(uint64(len(st.Routines)))
					writeU64(uint64(len(st.Conflicts)))
				}
			}
		}
	}

	return h.Sum64()
}

func (s *Server) settingsCacheExtra(sessKey string) string {
	var b strings.Builder
	if s.state != nil && s.state.Writer != nil {
		wr := s.state.Writer
		if rem, unlocked := wr.Auth.VerifiedRemainingSecs(sessKey); unlocked {
			fmt.Fprintf(&b, "u=%d;", (rem+59)/60)
		}
		keyCount := 0
		if sig := wr.CurrentSigner(); sig != nil {
			keyCount = len(sig.Keys())
		}
		fmt.Fprintf(&b, "ttl=%d;fr=%d;k=%d;", wr.Auth.VerifyTTLSecs(), wr.FirstRunMinutesLeft(), keyCount)
		if toks, err := wr.Tokens.List(); err == nil {
			fmt.Fprintf(&b, "t=%d;", len(toks))
		}
		if recSt, rErr := signer.RecoveryCodeStatus(wr.StateDir); rErr == nil {
			fmt.Fprintf(&b, "rc=%t:%d/%d;", recSt.Configured, recSt.Remaining, recSt.Total)
		}
		fmt.Fprintf(&b, "ca=%d;", len(wr.OAuth.ListConnectedApps()))
		fmt.Fprintf(&b, "us=%d;", s.unsentChangeCount())
	}
	if s.state != nil {
		tst := s.state.TunnelStatus()
		fmt.Fprintf(&b, "po=%t;ts=%t:%s:%s:%s:%s:%s:%t:%t;", s.state.PasskeyOnly, tst.Enabled, tst.Provider, tst.State, tst.PublicURL, tst.RelayURL, tst.Subdomain, tst.HasToken, tst.CloudflaredFound)
		if tst.LastError != "" {
			b.WriteString("te=" + tst.LastError + ";")
		}
	}
	if s.state != nil && s.state.HubUpdater != nil {
		ust := s.state.HubUpdater.Status()
		b.WriteString("hu=" + string(ust.State) + ";")
		if ust.LatestVersion != nil {
			b.WriteString("hv=" + *ust.LatestVersion + ";")
		}
	}
	if s.state != nil && s.state.Gateway != nil && s.state.Gateway.Log != nil {
		recent := s.state.Gateway.Log.Recent(1)
		if len(recent) > 0 {
			fmt.Fprintf(&b, "gl=%d;", recent[0].At)
		}
	}
	if s.state != nil && s.state.Artifacts != nil {
		cfg := s.artifacts.Config()
		fmt.Fprintf(&b, "au=%d;ab=%s;ap=%s;", s.state.Artifacts.UsageBytes(), cfg.Bind, cfg.PublicURL)
	}
	return b.String()
}

// serveCachedPage wraps a GET HTML section handler with the bounded CSRF-safe
// rendered-HTML micro-cache. One-time notices and flashes bypass the cache
// completely; cache hits substitute the per-process random sentinel with a fresh
// per-response masked CSRF token (preserving BREACH defenses).
func (s *Server) serveCachedPage(w http.ResponseWriter, r *http.Request, route, extraKey string, handler func(http.ResponseWriter, *http.Request)) {
	if r.Method != http.MethodGet ||
		s.htmlCache == nil ||
		r.Header.Get(webviews.FragmentInternalHeader) != "" ||
		len(webviews.OpenRowsFromContext(r.Context())) > 0 {
		handler(w, r)
		return
	}

	var (
		signedIn bool
		sessCSRF string
	)
	if s.state != nil && s.state.Writer != nil && s.state.Writer.Auth != nil {
		if sess, ok := s.state.Writer.Auth.Session(r.Header); ok {
			signedIn = true
			sessCSRF = sess.CSRF.Expose()
			if notice, has := s.state.Writer.Auth.TakeNotice(r.Header); has && notice != "" {
				// One-time notice present: never read or write cache, and pass the
				// already-taken notice through context so decoratePage renders it once.
				bypassCtx := &htmlCacheContext{
					preTakenNotice:    notice,
					hasPreTakenNotice: true,
					noCache:           true,
				}
				handler(w, r.WithContext(context.WithValue(r.Context(), htmlCacheCtxKey{}, bypassCtx)))
				return
			}
		}
	}

	key := s.buildHTMLCacheKey(r, route, signedIn, extraKey)
	if cached, hit := s.htmlCache.get(key); hit {
		body := cached
		if signedIn {
			freshMask := webauth.MaskCSRF(sessCSRF)
			body = bytes.ReplaceAll(cached, s.htmlCache.sentinelBytes, []byte(freshMask))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		ignoreErr(writeAll(w, body))
		return
	}

	hctx := &htmlCacheContext{
		hasPreTakenNotice: true,
		useSentinel:       signedIn,
		sentinel:          s.htmlCache.sentinel,
		signedIn:          signedIn,
		sessCSRF:          sessCSRF,
		key:               key,
	}
	handler(w, r.WithContext(context.WithValue(r.Context(), htmlCacheCtxKey{}, hctx)))
}

func (s *Server) renderPageForRequest(w http.ResponseWriter, r *http.Request, name string, page webviews.Page, data any) {
	var buf bytes.Buffer
	if err := webviews.DefaultEngine().RenderPage(&buf, name, data); err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	raw := buf.Bytes()
	out := raw

	if hctx, ok := htmlCacheCtxFrom(r.Context()); ok && s.htmlCache != nil {
		canStore := page.Notice == "" && page.Flash == "" && !hctx.noCache && page.SignedIn == hctx.signedIn
		if canStore && hctx.signedIn {
			// Defense-in-depth invariant: never cache bytes containing raw session CSRF.
			if hctx.sessCSRF == "" || bytes.Contains(raw, []byte(hctx.sessCSRF)) {
				canStore = false
			}
		}
		if canStore {
			s.htmlCache.put(hctx.key, raw)
		}
		if hctx.useSentinel {
			freshMask := webauth.MaskCSRF(hctx.sessCSRF)
			out = bytes.ReplaceAll(raw, s.htmlCache.sentinelBytes, []byte(freshMask))
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, out))
}

// ---------------------------------------------------------------- Wrapped Hooks Memoization

type hookFileStat struct {
	path    string
	exists  bool
	mode    os.FileMode
	size    int64
	modNano int64
}

func statHookFile(p string) hookFileStat {
	st := hookFileStat{path: p}
	info, err := os.Lstat(p)
	if err != nil {
		return st
	}
	st.exists = true
	st.mode = info.Mode()
	st.size = info.Size()
	st.modNano = info.ModTime().UnixNano()
	return st
}

func hookCandidateScriptPaths(home string, cat *catalog.StoreCatalog) []string {
	if cat == nil {
		return nil
	}
	var paths []string
	seen := make(map[string]struct{})
	for _, h := range cat.Hooks {
		if !h.Scope.IsGlobal() || h.ScriptLine == nil {
			continue
		}
		read, ok := h.Command()
		if !ok || read == nil {
			continue
		}
		for _, sc := range read.ScriptsOutside() {
			var resolved string
			switch v := sc.Path.(type) {
			case catalog.PathAtHome:
				if home != "" {
					resolved = filepath.Join(home, filepath.FromSlash(v.Rest))
				}
			case catalog.PathAtAbsolute:
				resolved = v.Path
			case catalog.PathAtOwn:
				resolved = ""
			}
			if resolved == "" {
				continue
			}
			if _, dup := seen[resolved]; !dup {
				seen[resolved] = struct{}{}
				paths = append(paths, resolved)
			}
		}
	}
	return paths
}

type wrappedHooksCache struct {
	mu      sync.Mutex
	set     bool
	home    string
	gen     uint64
	cat     *catalog.StoreCatalog
	watched []hookFileStat
	result  []wrappedHookInfo
}

func (c *wrappedHooksCache) getOrCompute(home string, gen uint64, cat *catalog.StoreCatalog) []wrappedHookInfo {
	if cat == nil {
		return nil
	}
	c.mu.Lock()
	if c.set && c.home == home && c.gen == gen && c.cat == cat {
		fresh := true
		for _, w := range c.watched {
			if statHookFile(w.path) != w {
				fresh = false
				break
			}
		}
		if fresh {
			out := make([]wrappedHookInfo, len(c.result))
			copy(out, c.result)
			c.mu.Unlock()
			return out
		}
	}
	c.mu.Unlock()

	candidatePaths := hookCandidateScriptPaths(home, cat)
	statsBefore := make([]hookFileStat, len(candidatePaths))
	for i, p := range candidatePaths {
		statsBefore[i] = statHookFile(p)
	}
	computed := wrappedHooks(home, cat)

	c.mu.Lock()
	if !c.set || gen >= c.gen {
		c.set = true
		c.home = home
		c.gen = gen
		c.cat = cat
		c.watched = statsBefore
		c.result = make([]wrappedHookInfo, len(computed))
		copy(c.result, computed)
	}
	c.mu.Unlock()

	return computed
}

func (s *Server) cachedWrappedHooks(cat *catalog.StoreCatalog) []wrappedHookInfo {
	home := ""
	var gen uint64
	if s.state != nil {
		home = s.state.Sources.Home
		if s.state.Slices != nil {
			gen = s.state.Slices.Generation.Load()
		}
	}
	if s.wrappedHooks == nil {
		return wrappedHooks(home, cat)
	}
	return s.wrappedHooks.getOrCompute(home, gen, cat)
}

// ---------------------------------------------------------------- Bounded Board Markdown Cache

type boardCtxCacheKey struct {
	machineID string
	sha256    string
}

type cachedBoardTurn struct {
	MessageID    string
	RoleLabel    string
	RoleClass    string
	RawCreatedAt string
	BodyHTML     template.HTML
}

type cachedBoardContext struct {
	latestHTML      template.HTML
	latestMessageID string
	latestRole      string
	earlierRaw      []cachedBoardTurn
	totalTurns      int
	truncated       bool
}

type boardCtxEntry struct {
	key boardCtxCacheKey
	val cachedBoardContext
}

type boardTextEntry struct {
	key [32]byte
	val template.HTML
}

type boardMarkdownCache struct {
	mu         sync.Mutex
	maxEntries int
	ctxMap     map[boardCtxCacheKey]*list.Element
	ctxOrder   *list.List
	textMap    map[[32]byte]*list.Element
	textOrder  *list.List
}

func newBoardMarkdownCache(maxEntries int) *boardMarkdownCache {
	if maxEntries <= 0 {
		maxEntries = boardMarkdownCacheMaxEntries
	}
	return &boardMarkdownCache{
		maxEntries: maxEntries,
		ctxMap:     make(map[boardCtxCacheKey]*list.Element, maxEntries),
		ctxOrder:   list.New(),
		textMap:    make(map[[32]byte]*list.Element, maxEntries),
		textOrder:  list.New(),
	}
}

func (c *boardMarkdownCache) getContext(machineID, shaHex string) (cachedBoardContext, bool) {
	key := boardCtxCacheKey{machineID: machineID, sha256: shaHex}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.ctxMap[key]
	if !ok {
		return cachedBoardContext{}, false
	}
	c.ctxOrder.MoveToFront(el)
	ent, ok := el.Value.(*boardCtxEntry)
	if !ok {
		return cachedBoardContext{}, false
	}
	return ent.val, true
}

func (c *boardMarkdownCache) putContext(machineID, shaHex string, val cachedBoardContext) {
	key := boardCtxCacheKey{machineID: machineID, sha256: shaHex}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.ctxMap[key]; ok {
		if ent, okE := el.Value.(*boardCtxEntry); okE {
			ent.val = val
		}
		c.ctxOrder.MoveToFront(el)
		return
	}
	for len(c.ctxMap) >= c.maxEntries && c.ctxOrder.Len() > 0 {
		back := c.ctxOrder.Back()
		if ent, okE := back.Value.(*boardCtxEntry); okE {
			delete(c.ctxMap, ent.key)
		}
		c.ctxOrder.Remove(back)
	}
	el := c.ctxOrder.PushFront(&boardCtxEntry{key: key, val: val})
	c.ctxMap[key] = el
}

func (c *boardMarkdownCache) renderText(text string) template.HTML {
	if strings.TrimSpace(text) == "" {
		return webviews.RenderBoardMarkdown(text)
	}
	sum := sha256.Sum256([]byte(text))
	c.mu.Lock()
	if el, ok := c.textMap[sum]; ok {
		c.textOrder.MoveToFront(el)
		if ent, okE := el.Value.(*boardTextEntry); okE {
			out := ent.val
			c.mu.Unlock()
			return out
		}
	}
	c.mu.Unlock()

	rendered := webviews.RenderBoardMarkdown(text)

	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.textMap[sum]; ok {
		c.textOrder.MoveToFront(el)
		if ent, okE := el.Value.(*boardTextEntry); okE {
			return ent.val
		}
	}
	for len(c.textMap) >= c.maxEntries && c.textOrder.Len() > 0 {
		back := c.textOrder.Back()
		if ent, okE := back.Value.(*boardTextEntry); okE {
			delete(c.textMap, ent.key)
		}
		c.textOrder.Remove(back)
	}
	el := c.textOrder.PushFront(&boardTextEntry{key: sum, val: rendered})
	c.textMap[sum] = el
	return rendered
}

func (c *boardMarkdownCache) counts() (ctxCount, textCount int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ctxMap), len(c.textMap)
}

func renderCachedBoardContext(cached cachedBoardContext) webviews.HydratedBoardContext {
	now := time.Now().UTC()
	var earlier []webviews.BoardThreadTurn
	if len(cached.earlierRaw) > 0 {
		earlier = make([]webviews.BoardThreadTurn, len(cached.earlierRaw))
		for i, t := range cached.earlierRaw {
			earlier[i] = webviews.BoardThreadTurn{
				MessageID: t.MessageID,
				RoleLabel: t.RoleLabel,
				RoleClass: t.RoleClass,
				TimeLabel: webviews.FormatBoardTimestamp(t.RawCreatedAt, now),
				BodyHTML:  t.BodyHTML,
			}
		}
	}
	return webviews.HydratedBoardContext{
		LatestHTML:      cached.latestHTML,
		LatestMessageID: cached.latestMessageID,
		LatestRole:      cached.latestRole,
		Earlier:         earlier,
		TotalTurns:      cached.totalTurns,
		Truncated:       cached.truncated,
	}
}

func buildCachedBoardContext(ctx *board.ThreadContext) cachedBoardContext {
	latestIdx := len(ctx.Messages) - 1
	for i := len(ctx.Messages) - 1; i >= 0; i-- {
		if ctx.Messages[i].Role == "assistant" {
			latestIdx = i
			break
		}
	}
	latestMsg := ctx.Messages[latestIdx]
	latestHTML := webviews.RenderBoardMarkdown(latestMsg.Text)
	var earlierRaw []cachedBoardTurn
	for i, msg := range ctx.Messages {
		if i == latestIdx {
			continue
		}
		roleLabel := "Agent"
		roleClass := "agent"
		if msg.Role == "user" {
			roleLabel = "You"
			roleClass = "user"
		}
		earlierRaw = append(earlierRaw, cachedBoardTurn{
			MessageID:    msg.ID,
			RoleLabel:    roleLabel,
			RoleClass:    roleClass,
			RawCreatedAt: msg.CreatedAt,
			BodyHTML:     webviews.RenderBoardMarkdown(msg.Text),
		})
	}
	totalTurns := ctx.TotalTurns
	if totalTurns < len(ctx.Messages) {
		totalTurns = len(ctx.Messages)
	}
	return cachedBoardContext{
		latestHTML:      latestHTML,
		latestMessageID: latestMsg.ID,
		latestRole:      latestMsg.Role,
		earlierRaw:      earlierRaw,
		totalTurns:      totalTurns,
		truncated:       ctx.Truncated,
	}
}
