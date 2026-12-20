//go:build unix

package relay

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	// DefaultRelayBind is the default loopback listen address for mxtp relay.
	DefaultRelayBind = "127.0.0.1:8443"
	// DefaultMaxBodyBytes is the default maximum forwarded request body size (64 MiB).
	DefaultMaxBodyBytes = 64 * 1024 * 1024
	// DefaultMaxStreams is the default maximum concurrent requests per connected hub.
	DefaultMaxStreams = 128

	resBodyCap        = 32
	maxTokensFileSize = 1024 * 1024
)

// AuthVerdict is the outcome of constant-time tunnel token verification.
type AuthVerdict int

const (
	// AuthAuthorized means the token matches the requested subdomain slug.
	AuthAuthorized AuthVerdict = iota
	// AuthWrongSubdomain means the token belongs to a different configured subdomain.
	AuthWrongSubdomain
	// AuthUnauthorized means the token does not match any configured subdomain.
	AuthUnauthorized
)

type tokenEntry struct {
	slug   string
	digest [32]byte
}

// TokenStore maps allowed subdomain slugs to SHA-256 token digests for
// constant-time verification without storing plaintext tokens.
type TokenStore struct {
	entries []tokenEntry
}

// HashTokenHex computes "sha256:<64-lowercase-hex>" for a raw tunnel bearer token.
func HashTokenHex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseSHA256Hex parses a 64-character ASCII hex SHA-256 digest (with optional "sha256:" prefix).
func ParseSHA256Hex(raw string) ([32]byte, error) {
	trimmed := strings.TrimSpace(raw)
	hexStr := strings.TrimPrefix(trimmed, "sha256:")
	if len(hexStr) != 64 {
		return [32]byte{}, fmt.Errorf("expected a 64-character hex SHA-256 digest (optionally prefixed with sha256:), got %d chars", len(hexStr))
	}
	digest, ok := kernel.HexDecode32(hexStr)
	if !ok {
		return [32]byte{}, errors.New("invalid hex character in SHA-256 digest")
	}
	return digest, nil
}

// NewTokenStore builds a TokenStore from a map of subdomain -> SHA-256 hex digest.
func NewTokenStore(digests map[string]string) (*TokenStore, error) {
	entries := make([]tokenEntry, 0, len(digests))
	for slug, rawDigest := range digests {
		if !IsValidSubdomain(slug) {
			return nil, fmt.Errorf("invalid subdomain %q in tokens file (must be 1-63 lowercase letters, digits, or hyphens)", slug)
		}
		digest, err := ParseSHA256Hex(rawDigest)
		if err != nil {
			return nil, fmt.Errorf("subdomain %q: %w", slug, err)
		}
		entries = append(entries, tokenEntry{slug: slug, digest: digest})
	}
	return &TokenStore{entries: entries}, nil
}

// LoadTokenStore loads a TokenStore from a TOML tokens file containing a
// `[subdomains]` table, refusing symlinks and oversized files via safefs.
func LoadTokenStore(path string) (*TokenStore, error) {
	raw, err := safefs.ReadBoundedRegular(path, maxTokensFileSize)
	if err != nil {
		return nil, fmt.Errorf("can't read tokens file %s: %w", path, err)
	}
	return ParseTokenStoreTOML(raw)
}

// ParseTokenStoreTOML strictly parses a tokens.toml payload (`[subdomains]` table,
// denying unknown sections/fields).
func ParseTokenStoreTOML(raw []byte) (*TokenStore, error) {
	sections, err := parseStrictTOML(string(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid tokens TOML: %w", err)
	}
	if len(sections) == 0 {
		return nil, errors.New("invalid tokens TOML: missing [subdomains] section")
	}
	var sub map[string]string
	for name, kv := range sections {
		if name != "subdomains" {
			return nil, fmt.Errorf("invalid tokens TOML: unknown section %q", name)
		}
		sub = kv
	}
	if sub == nil {
		return nil, errors.New("invalid tokens TOML: missing [subdomains] section")
	}
	return NewTokenStore(sub)
}

// Verify checks presentedToken against requestedSubdomain in constant time
// across every configured entry so callers cannot probe unknown tokens by
// timing and one hub can never hijack another hub's subdomain.
func (ts *TokenStore) Verify(requestedSubdomain, presentedToken string) AuthVerdict {
	if ts == nil || presentedToken == "" || len(presentedToken) > MaxTokenBytes {
		return AuthUnauthorized
	}
	presented := sha256.Sum256([]byte(presentedToken))
	authorized := false
	wrongSubdomain := false
	for i := range ts.entries {
		if subtle.ConstantTimeCompare(ts.entries[i].digest[:], presented[:]) == 1 {
			if ts.entries[i].slug == requestedSubdomain {
				authorized = true
			} else {
				wrongSubdomain = true
			}
		}
	}
	if authorized {
		return AuthAuthorized
	}
	if wrongSubdomain {
		return AuthWrongSubdomain
	}
	return AuthUnauthorized
}

// Len returns the number of configured subdomains.
func (ts *TokenStore) Len() int {
	if ts == nil {
		return 0
	}
	return len(ts.entries)
}

// Config holds validated runtime configuration for a relay Server.
type Config struct {
	Domain                  string
	Tokens                  *TokenStore
	MaxBodyBytes            int64
	MaxStreamsPerHub        int
	ResponseHeaderTimeout   time.Duration
	RequestBodyIdleTimeout  time.Duration
	RequestBodyTotalTimeout time.Duration
	PingInterval            time.Duration
	PongTimeout             time.Duration
}

// NewConfig builds a Config with production defaults.
func NewConfig(domain string, tokens *TokenStore) (Config, error) {
	norm, err := normalizeDomain(domain)
	if err != nil {
		return Config{}, err
	}
	if tokens == nil {
		return Config{}, errors.New("token store cannot be nil")
	}
	return Config{
		Domain:                  norm,
		Tokens:                  tokens,
		MaxBodyBytes:            DefaultMaxBodyBytes,
		MaxStreamsPerHub:        DefaultMaxStreams,
		ResponseHeaderTimeout:   60 * time.Second,
		RequestBodyIdleTimeout:  30 * time.Second,
		RequestBodyTotalTimeout: 300 * time.Second,
		PingInterval:            20 * time.Second,
		PongTimeout:             10 * time.Second,
	}, nil
}

func normalizeDomain(raw string) (string, error) {
	d := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "."))
	if d == "" || !strings.ContainsRune(d, '.') || len(d) > 253 {
		return "", fmt.Errorf("domain %q must be a valid DNS domain name (such as hub.example.com)", raw)
	}
	for i := range len(d) {
		b := d[i]
		isLower := b >= 'a' && b <= 'z'
		isDigit := b >= '0' && b <= '9'
		if !isLower && !isDigit && b != '.' && b != '-' {
			return "", fmt.Errorf("domain %q must be a valid DNS domain name (such as hub.example.com)", raw)
		}
	}
	return d, nil
}

// SubdomainFromHost extracts and lowercases the single `<subdomain>` label from
// a Host header for baseDomain, enforcing ASCII input, valid optional :u16 port,
// at most one trailing dot, and RFC 1123 single-label rules.
func SubdomainFromHost(hostHeader, baseDomain string) (string, bool) {
	for i := range len(hostHeader) {
		if hostHeader[i] > 0x7f {
			return "", false
		}
	}
	trimmed := strings.TrimSpace(hostHeader)
	if trimmed == "" {
		return "", false
	}
	for i := range len(trimmed) {
		b := trimmed[i]
		if b < 0x20 || b == 0x7f || b == ' ' {
			return "", false
		}
	}

	hostNoPort := trimmed
	if h, portStr, hasColon := strings.Cut(trimmed, ":"); hasColon {
		if portStr == "" {
			return "", false
		}
		for i := range len(portStr) {
			if portStr[i] < '0' || portStr[i] > '9' {
				return "", false
			}
		}
		portNum, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || portNum > 65535 {
			return "", false
		}
		hostNoPort = h
	}

	// Allow at most one trailing DNS root dot; reject double dots.
	host := strings.TrimSuffix(hostNoPort, ".")
	if strings.HasSuffix(host, ".") {
		return "", false
	}

	suffixLen := len(baseDomain) + 1
	if len(host) <= suffixLen {
		return "", false
	}
	splitAt := len(host) - suffixLen
	prefix := host[:splitAt]
	suffix := host[splitAt:]
	if suffix[0] != '.' || !strings.EqualFold(suffix[1:], baseDomain) {
		return "", false
	}

	slug := strings.ToLower(prefix)
	if !IsValidSubdomain(slug) {
		return "", false
	}
	return slug, true
}

type resHeadResult struct {
	head ResHead
	err  error
}

type resBodyChunk struct {
	data []byte
	err  error
}

type streamSink struct {
	mu         sync.Mutex
	headCh     chan resHeadResult
	bodyCh     chan resBodyChunk
	headSent   bool
	bodyClosed bool
}

func newStreamSink() *streamSink {
	return &streamSink{
		headCh: make(chan resHeadResult, 1),
		bodyCh: make(chan resBodyChunk, resBodyCap),
	}
}

func (s *streamSink) deliverHead(head ResHead) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headSent {
		return false
	}
	s.headSent = true
	s.headCh <- resHeadResult{head: head}
	return true
}

func (s *streamSink) tryDeliverBody(data []byte) (delivered, closed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bodyClosed {
		return false, true
	}
	select {
	case s.bodyCh <- resBodyChunk{data: data}:
		return true, false
	default:
		return false, false
	}
}

func (s *streamSink) finishBody() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.bodyClosed {
		s.bodyClosed = true
		close(s.bodyCh)
	}
}

func (s *streamSink) fail(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := errors.New(reason)
	if !s.headSent {
		s.headSent = true
		s.headCh <- resHeadResult{err: err}
	}
	if !s.bodyClosed {
		select {
		case s.bodyCh <- resBodyChunk{err: err}:
		default:
		}
		s.bodyClosed = true
		close(s.bodyCh)
	}
}

type activeTunnel struct {
	connID       uint64
	nextStreamID atomic.Uint32
	outbox       *WSOutbox
	permits      chan struct{}
	cancel       context.CancelFunc
	conn         net.Conn

	mu      sync.Mutex
	streams map[uint32]*streamSink
}

func newActiveTunnel(connID uint64, outbox *WSOutbox, maxStreams int, cancel context.CancelFunc, conn net.Conn) *activeTunnel {
	if maxStreams < 1 {
		maxStreams = DefaultMaxStreams
	}
	return &activeTunnel{
		connID:  connID,
		outbox:  outbox,
		permits: make(chan struct{}, maxStreams),
		cancel:  cancel,
		conn:    conn,
		streams: make(map[uint32]*streamSink),
	}
}

func (t *activeTunnel) allocStreamID() uint32 {
	for {
		id := t.nextStreamID.Add(1)
		if id != 0 {
			return id
		}
	}
}

func (t *activeTunnel) tryAcquirePermit() bool {
	select {
	case t.permits <- struct{}{}:
		return true
	default:
		return false
	}
}

func (t *activeTunnel) releasePermit() {
	select {
	case <-t.permits:
	default:
	}
}

func (t *activeTunnel) insertStream(id uint32, sink *streamSink) {
	t.mu.Lock()
	t.streams[id] = sink
	t.mu.Unlock()
}

func (t *activeTunnel) getStream(id uint32) *streamSink {
	t.mu.Lock()
	sink := t.streams[id]
	t.mu.Unlock()
	return sink
}

func (t *activeTunnel) removeStream(id uint32) *streamSink {
	t.mu.Lock()
	sink := t.streams[id]
	delete(t.streams, id)
	t.mu.Unlock()
	return sink
}

func (t *activeTunnel) failAll(reason string) {
	t.mu.Lock()
	drained := make([]*streamSink, 0, len(t.streams))
	for id, sink := range t.streams {
		drained = append(drained, sink)
		delete(t.streams, id)
	}
	t.mu.Unlock()
	for _, sink := range drained {
		sink.fail(reason)
	}
}

func (t *activeTunnel) closeTunnel(reason string) {
	t.cancel()
	t.failAll(reason)
	if t.conn != nil {
		if err := t.conn.Close(); err != nil {
			_ = err
		}
	}
}

type pingState struct {
	awaitingSince time.Time
	sent          bool
}

type pingTickOutcome int

const (
	pingTickContinue pingTickOutcome = iota
	pingTickTimedOut
	pingTickClosed
)

// handlePingTick evaluates one periodic heartbeat tick matching relay.rs:
// a temporarily full outbox does not disconnect immediately; pongTimeout
// decides whether the peer is dead, while a closed outbox disconnects at once.
func handlePingTick(outbox *WSOutbox, awaiting *pingState, pongTimeout time.Duration, now time.Time) (pingTickOutcome, *pingState) {
	if awaiting != nil && now.Sub(awaiting.awaitingSince) >= pongTimeout {
		return pingTickTimedOut, awaiting
	}
	if awaiting == nil || !awaiting.sent {
		since := now
		if awaiting != nil {
			since = awaiting.awaitingSince
		}
		sent, closed := outbox.TrySend(WSOutbound{Kind: WSEventPing, Payload: []byte("mx")})
		if closed {
			return pingTickClosed, awaiting
		}
		return pingTickContinue, &pingState{
			awaitingSince: since,
			sent:          sent,
		}
	}
	return pingTickContinue, awaiting
}

// Server is the zero-trust reverse-tunnel relay server (`mxtp relay`).
type Server struct {
	cfg        Config
	nextConnID atomic.Uint64

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu      sync.Mutex
	tunnels map[string]*activeTunnel

	wg sync.WaitGroup
}

// NewServer constructs a relay Server from a validated Config.
func NewServer(cfg Config) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		cfg:        cfg,
		baseCtx:    ctx,
		baseCancel: cancel,
		tunnels:    make(map[string]*activeTunnel),
	}
}

// ActiveTunnelCount returns the number of currently connected hub tunnels.
func (s *Server) ActiveTunnelCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tunnels)
}

func (s *Server) getTunnel(subdomain string) *activeTunnel {
	s.mu.Lock()
	t := s.tunnels[subdomain]
	s.mu.Unlock()
	return t
}

func (s *Server) registerTunnel(subdomain string, tunnel *activeTunnel) {
	s.mu.Lock()
	prev := s.tunnels[subdomain]
	s.tunnels[subdomain] = tunnel
	s.mu.Unlock()
	if prev != nil {
		prev.closeTunnel("superseded by new hub connection")
	}
}

func (s *Server) unregisterIfSame(subdomain string, connID uint64) {
	s.mu.Lock()
	if cur := s.tunnels[subdomain]; cur != nil && cur.connID == connID {
		delete(s.tunnels, subdomain)
	}
	s.mu.Unlock()
}

// Close closes all active hub tunnels and waits for all tunnel goroutines to exit.
func (s *Server) Close() {
	s.baseCancel()
	s.mu.Lock()
	active := make([]*activeTunnel, 0, len(s.tunnels))
	for slug, t := range s.tunnels {
		active = append(active, t)
		delete(s.tunnels, slug)
	}
	s.mu.Unlock()
	for _, t := range active {
		t.closeTunnel("relay shutting down")
	}
	s.wg.Wait()
}

// ServeHTTP handles health checks, WebSocket tunnel upgrades, and HTTP forwarding.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case HealthPath:
		w.WriteHeader(http.StatusOK)
		if _, err := io.WriteString(w, "ok\n"); err != nil {
			_ = err
		}
	case TunnelPath:
		s.handleTunnelUpgrade(w, r)
	default:
		s.forwardHTTP(w, r)
	}
}

// Serve runs the relay HTTP server on listener until ctx is cancelled, then
// shuts down all HTTP connections and active hub tunnels cleanly.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	httpSrv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 15 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.Serve(listener)
	}()

	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			if closeErr := httpSrv.Close(); closeErr != nil {
				_ = closeErr
			}
		}
		cancel()
		serveErr = <-errCh
	}

	s.Close()
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func bearerTokenFromHeader(h http.Header) (string, bool) {
	val := h.Get("Authorization")
	tok, ok := strings.CutPrefix(val, "Bearer ")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(tok), true
}

func (s *Server) handleTunnelUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "expected GET", http.StatusMethodNotAllowed)
		return
	}
	slug := strings.TrimSpace(r.Header.Get(SubdomainHeader))
	if slug == "" {
		http.Error(w, "missing subdomain header", http.StatusBadRequest)
		return
	}
	if !IsValidSubdomain(slug) {
		http.Error(w, "invalid subdomain", http.StatusBadRequest)
		return
	}
	token, ok := bearerTokenFromHeader(r.Header)
	if !ok {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	switch s.cfg.Tokens.Verify(slug, token) {
	case AuthAuthorized:
	case AuthWrongSubdomain:
		http.Error(w, "token is not authorized for this subdomain", http.StatusForbidden)
		return
	case AuthUnauthorized:
		http.Error(w, "invalid tunnel token", http.StatusUnauthorized)
		return
	}

	isWS := strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
	hasConnUpgrade := false
	for _, v := range r.Header.Values("Connection") {
		if HeaderContainsToken(v, "upgrade") {
			hasConnUpgrade = true
			break
		}
	}
	hasVersion13 := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) == "13"
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	if !isWS || !hasConnUpgrade || !hasVersion13 {
		http.Error(w, "invalid WebSocket upgrade headers", http.StatusBadRequest)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, bufrw, err := hijacker.Hijack()
	if err != nil {
		return
	}

	accept := AcceptKey(wsKey)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if dlErr := conn.SetWriteDeadline(time.Now().Add(HandshakeTimeout)); dlErr != nil {
		_ = dlErr
	}
	if _, writeErr := conn.Write([]byte(resp)); writeErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return
	}
	if dlErr := conn.SetDeadline(time.Time{}); dlErr != nil {
		_ = dlErr
	}

	var readerSource io.Reader = conn
	if bufrw != nil && bufrw.Reader != nil && bufrw.Reader.Buffered() > 0 {
		readerSource = bufrw.Reader
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runTunnelConnection(slug, conn, readerSource)
	}()
}

func (s *Server) runTunnelConnection(subdomain string, conn net.Conn, readerSource io.Reader) {
	connCtx, connCancel := context.WithCancel(s.baseCtx)
	defer connCancel()

	wsReader := NewWSReader(readerSource, false)
	wsWriter := NewWSWriter(conn, false)
	outbox := StartWSOutbox(wsWriter, conn, WSOutboxCap)

	connID := s.nextConnID.Add(1)
	tunnel := newActiveTunnel(connID, outbox, s.cfg.MaxStreamsPerHub, connCancel, conn)
	s.registerTunnel(subdomain, tunnel)

	var pingMu sync.Mutex
	var awaitingPong *pingState

	// Watch parent cancellation to unblock conn.Read promptly.
	var auxWG sync.WaitGroup
	auxWG.Add(1)
	go func() {
		defer auxWG.Done()
		<-connCtx.Done()
		if err := conn.Close(); err != nil {
			_ = err
		}
	}()

	// Periodic ping/pong liveness heartbeat.
	pingInterval := s.cfg.PingInterval
	if pingInterval <= 0 {
		pingInterval = 20 * time.Second
	}
	pongTimeout := s.cfg.PongTimeout
	if pongTimeout <= 0 {
		pongTimeout = 10 * time.Second
	}

	auxWG.Add(1)
	go func() {
		defer auxWG.Done()
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case now := <-ticker.C:
				pingMu.Lock()
				var outcome pingTickOutcome
				outcome, awaitingPong = handlePingTick(outbox, awaitingPong, pongTimeout, now)
				pingMu.Unlock()
				if outcome != pingTickContinue {
					connCancel()
					return
				}
			}
		}
	}()

	for {
		ev, err := wsReader.NextEvent()
		if err != nil {
			break
		}
		switch ev.Kind {
		case WSEventPing:
			_, _ = outbox.TrySend(WSOutbound{Kind: WSEventPong, Payload: ev.Payload})
		case WSEventPong:
			pingMu.Lock()
			awaitingPong = nil
			pingMu.Unlock()
		case WSEventClose:
			goto done
		case WSEventBinary:
			pingMu.Lock()
			awaitingPong = nil
			pingMu.Unlock()
			frame, decErr := DecodeTunnelFrame(ev.Payload)
			if decErr != nil {
				goto done
			}
			dispatchHubFrame(tunnel, frame)
		}
	}

done:
	connCancel()
	s.unregisterIfSame(subdomain, connID)
	tunnel.failAll("hub tunnel disconnected")
	outbox.CloseAndDrain(WriterShutdownGrace, true)
	auxWG.Wait()
}

// dispatchHubFrame handles one incoming frame from the hub without ever
// blocking the shared WebSocket reader loop.
func dispatchHubFrame(tunnel *activeTunnel, frame TunnelFrame) {
	switch frame.Tag {
	case TagResHead:
		if frame.ResHead == nil {
			tunnel.outbox.TrySendRst(frame.ID, "malformed response head")
			return
		}
		sink := tunnel.getStream(frame.ID)
		if sink == nil || !sink.deliverHead(*frame.ResHead) {
			tunnel.outbox.TrySendRst(frame.ID, "unknown stream")
		}

	case TagResBody:
		sink := tunnel.getStream(frame.ID)
		if sink == nil {
			tunnel.outbox.TrySendRst(frame.ID, "unknown stream")
			return
		}
		delivered, closed := sink.tryDeliverBody(frame.Data)
		if !delivered {
			tunnel.removeStream(frame.ID)
			sink.fail("slow client")
			if closed {
				tunnel.outbox.TrySendRst(frame.ID, "client disconnected")
			} else {
				tunnel.outbox.TrySendRst(frame.ID, "slow client")
			}
		}

	case TagResEnd:
		if sink := tunnel.removeStream(frame.ID); sink != nil {
			sink.finishBody()
		}

	case TagRst:
		if sink := tunnel.removeStream(frame.ID); sink != nil {
			sink.fail(frame.Reason)
		}

	case TagReqHead, TagReqBody, TagReqEnd:
		// Relay ignores client-only request tags sent upstream.
	}
}

func (s *Server) forwardHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		http.Error(w, "missing Host header", http.StatusBadRequest)
		return
	}
	if len(r.Header.Values("Host")) > 1 {
		http.Error(w, "multiple Host headers", http.StatusBadRequest)
		return
	}
	slug, ok := SubdomainFromHost(host, s.cfg.Domain)
	if !ok {
		http.Error(w, "unknown host", http.StatusNotFound)
		return
	}
	tunnel := s.getTunnel(slug)
	if tunnel == nil {
		http.Error(w, "hub offline", http.StatusServiceUnavailable)
		return
	}
	if !tunnel.tryAcquirePermit() {
		http.Error(w, "hub busy", http.StatusServiceUnavailable)
		return
	}
	defer tunnel.releasePermit()

	if r.ContentLength > s.cfg.MaxBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	rawHeaders := make([]HeaderPair, 0, len(r.Header)+1)
	rawHeaders = append(rawHeaders, HeaderPair{"host", host})
	for k, vals := range r.Header {
		for _, v := range vals {
			rawHeaders = append(rawHeaders, HeaderPair{strings.ToLower(k), v})
		}
	}
	headers := FilterRequestHeaders(rawHeaders)

	uri := r.URL.RequestURI()
	if uri == "" {
		uri = "/"
	}

	id := tunnel.allocStreamID()
	headFrame := TunnelFrame{
		Tag: TagReqHead,
		ID:  id,
		ReqHead: &ReqHead{
			Method:  r.Method,
			URI:     uri,
			Headers: headers,
		},
	}
	headPayload, encErr := headFrame.Encode()
	if encErr != nil {
		http.Error(w, "request headers too large", http.StatusBadRequest)
		return
	}

	sink := newStreamSink()
	tunnel.insertStream(id, sink)

	streamFinished := false
	defer func() {
		if !streamFinished {
			tunnel.removeStream(id)
			sink.finishBody()
			tunnel.outbox.TrySendRst(id, "client disconnected")
		}
	}()

	if !tunnel.outbox.Send(r.Context(), WSOutbound{Kind: WSEventBinary, Payload: headPayload}) {
		http.Error(w, "hub tunnel closed", http.StatusBadGateway)
		return
	}

	if status, msg, bodyErr := s.streamRequestBody(w, r, id, tunnel); bodyErr {
		http.Error(w, msg, status)
		return
	}

	hdrTimeout := s.cfg.ResponseHeaderTimeout
	if hdrTimeout <= 0 {
		hdrTimeout = 60 * time.Second
	}
	timer := time.NewTimer(hdrTimeout)
	defer timer.Stop()

	var resHead ResHead
	select {
	case res := <-sink.headCh:
		if res.err != nil {
			http.Error(w, "hub did not return a response", http.StatusBadGateway)
			return
		}
		resHead = res.head
	case <-r.Context().Done():
		return
	case <-timer.C:
		http.Error(w, "hub response timed out", http.StatusGatewayTimeout)
		return
	}

	statusCode := int(resHead.Status)
	if statusCode < 200 || statusCode > 599 {
		statusCode = http.StatusBadGateway
	}
	for _, h := range FilterResponseHeaders(resHead.Headers) {
		if h[0] != "" {
			w.Header().Add(h[0], h[1])
		}
	}
	w.WriteHeader(statusCode)
	rc := http.NewResponseController(w)
	if flushErr := rc.Flush(); flushErr != nil {
		_ = flushErr
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case chunk, open := <-sink.bodyCh:
			if !open {
				streamFinished = true
				return
			}
			if chunk.err != nil {
				return
			}
			if len(chunk.data) > 0 {
				if _, writeErr := w.Write(chunk.data); writeErr != nil {
					return
				}
				if flushErr := rc.Flush(); flushErr != nil {
					_ = flushErr
				}
			}
		}
	}
}

func (s *Server) streamRequestBody(
	w http.ResponseWriter,
	r *http.Request,
	id uint32,
	tunnel *activeTunnel,
) (errStatus int, errMsg string, failed bool) {
	if r.Body == nil || r.Body == http.NoBody {
		if !tunnel.outbox.SendFrame(r.Context(), TunnelFrame{Tag: TagReqEnd, ID: id}) {
			return http.StatusBadGateway, "hub tunnel closed", true
		}
		return 0, "", false
	}

	rc := http.NewResponseController(w)
	defer func() {
		if dlErr := rc.SetReadDeadline(time.Time{}); dlErr != nil {
			_ = dlErr
		}
	}()

	idleTimeout := s.cfg.RequestBodyIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 30 * time.Second
	}
	totalTimeout := s.cfg.RequestBodyTotalTimeout
	if totalTimeout <= 0 {
		totalTimeout = 300 * time.Second
	}
	totalDeadline := time.Now().Add(totalTimeout)

	buf := make([]byte, BodyChunkSize)
	var totalBytes int64
	for {
		remaining := time.Until(totalDeadline)
		if remaining <= 0 {
			return http.StatusRequestTimeout, "request body timed out", true
		}
		wait := min(idleTimeout, remaining)
		if dlErr := rc.SetReadDeadline(time.Now().Add(wait)); dlErr != nil {
			_ = dlErr
		}

		n, readErr := r.Body.Read(buf)
		if n > 0 {
			totalBytes += int64(n)
			if totalBytes > s.cfg.MaxBodyBytes {
				return http.StatusRequestEntityTooLarge, "request body too large", true
			}
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if !tunnel.outbox.SendFrame(r.Context(), TunnelFrame{Tag: TagReqBody, ID: id, Data: chunk}) {
				return http.StatusBadGateway, "hub tunnel closed", true
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			var netErr net.Error
			if errors.As(readErr, &netErr) && netErr.Timeout() {
				return http.StatusRequestTimeout, "request body timed out", true
			}
			return http.StatusBadRequest, "failed reading request body", true
		}
	}

	if !tunnel.outbox.SendFrame(r.Context(), TunnelFrame{Tag: TagReqEnd, ID: id}) {
		return http.StatusBadGateway, "hub tunnel closed", true
	}
	return 0, "", false
}

// parseStrictTOML parses simple flat or sectioned key="value" TOML documents
// (used by tokens.toml and [tunnel] config), rejecting syntax errors and
// duplicate keys.
func parseStrictTOML(text string) (map[string]map[string]string, error) {
	sections := make(map[string]map[string]string)
	current := ""

	scanner := bufio.NewScanner(strings.NewReader(text))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(stripTOMLComment(scanner.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") || strings.HasPrefix(line, "[[") {
				return nil, fmt.Errorf("line %d: malformed section header", lineNum)
			}
			sec := strings.TrimSpace(line[1 : len(line)-1])
			if sec == "" {
				return nil, fmt.Errorf("line %d: empty section name", lineNum)
			}
			if _, exists := sections[sec]; !exists {
				sections[sec] = make(map[string]string)
			}
			current = sec
			continue
		}
		rawKey, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", lineNum)
		}
		key, err := parseTOMLKey(strings.TrimSpace(rawKey))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum, err)
		}
		val, err := parseTOMLString(strings.TrimSpace(rawVal))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNum, err)
		}
		if _, exists := sections[current]; !exists {
			sections[current] = make(map[string]string)
		}
		if _, dup := sections[current][key]; dup {
			return nil, fmt.Errorf("line %d: duplicate key %q", lineNum, key)
		}
		sections[current][key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return sections, nil
}

func stripTOMLComment(line string) string {
	inDouble := false
	inSingle := false
	escaped := false
	for i := range len(line) {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func parseTOMLKey(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty key")
	}
	if strings.HasPrefix(raw, "\"") || strings.HasPrefix(raw, "'") {
		return parseTOMLString(raw)
	}
	for i := range len(raw) {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return "", fmt.Errorf("invalid bare key %q", raw)
		}
	}
	return raw, nil
}

func parseTOMLString(raw string) (string, error) {
	if len(raw) < 2 {
		return "", fmt.Errorf("expected quoted string, got %q", raw)
	}
	if raw[0] == '"' && raw[len(raw)-1] == '"' {
		unq, err := strconv.Unquote(raw)
		if err != nil {
			return "", fmt.Errorf("invalid double-quoted string: %w", err)
		}
		return unq, nil
	}
	if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		inner := raw[1 : len(raw)-1]
		if strings.ContainsRune(inner, '\'') {
			return "", errors.New("unexpected single quote in literal string")
		}
		return inner, nil
	}
	return "", fmt.Errorf("expected quoted string, got %q", raw)
}
