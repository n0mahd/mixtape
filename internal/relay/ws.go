//go:build unix

package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	opContinuation byte = 0x0
	opBinary       byte = 0x2
	opClose        byte = 0x8
	opPing         byte = 0x9
	opPong         byte = 0xA

	defaultWSWriteDeadline = 15 * time.Second
)

// WSEventKind identifies an incoming RFC 6455 WebSocket event.
type WSEventKind int

const (
	// WSEventBinary is a complete (or reassembled) binary message.
	WSEventBinary WSEventKind = iota
	// WSEventPing is a control Ping frame (<= 125 bytes).
	WSEventPing
	// WSEventPong is a control Pong frame (<= 125 bytes).
	WSEventPong
	// WSEventClose is a control Close frame.
	WSEventClose
)

// WSEvent is one incoming WebSocket event produced by WSReader.
type WSEvent struct {
	Kind    WSEventKind
	Payload []byte
}

// WSReader reads RFC 6455 WebSocket frames, enforcing masking polarity,
// zero RSV bits, MaxWSFrame (256 KiB), MaxFragments (64), control frame rules,
// and interleaved control frames during fragmented binary messages.
type WSReader struct {
	r            *bufio.Reader
	expectMasked bool
	assembled    []byte
	inFragment   bool
	fragments    int
}

// NewWSReader wraps r as an RFC 6455 frame reader.
// isClient=true expects unmasked frames from the server; isClient=false expects masked frames from the client.
func NewWSReader(r io.Reader, isClient bool) *WSReader {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 8192)
	}
	return &WSReader{
		r:            br,
		expectMasked: !isClient,
	}
}

// NextEvent reads the next WebSocket event, reassembling fragmented binary
// messages while still delivering interleaved Ping/Pong/Close frames.
// Returns (WSEvent{}, io.EOF) on clean EOF between frames.
func (r *WSReader) NextEvent() (WSEvent, error) {
	for {
		fin, opcode, payload, err := r.readOneFrame()
		if err != nil {
			if errors.Is(err, io.EOF) && !r.inFragment {
				return WSEvent{}, io.EOF
			}
			if errors.Is(err, io.EOF) {
				return WSEvent{}, io.ErrUnexpectedEOF
			}
			return WSEvent{}, err
		}

		ev, ready, err := r.handleFrame(fin, opcode, payload)
		if err != nil {
			return WSEvent{}, err
		}
		if ready {
			return ev, nil
		}
	}
}

func (r *WSReader) readOneFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(r.r, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = hdr[0]&0x80 != 0
	if hdr[0]&0x70 != 0 {
		return false, 0, nil, errors.New("unexpected WebSocket RSV bits")
	}
	opcode = hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	if masked != r.expectMasked {
		return false, 0, nil, errors.New("WebSocket frame masking mismatch")
	}

	var length uint64
	lenCode := hdr[1] & 0x7f
	switch {
	case lenCode <= 125:
		length = uint64(lenCode)
	case lenCode == 126:
		var ext [2]byte
		if _, err = io.ReadFull(r.r, ext[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return false, 0, nil, io.ErrUnexpectedEOF
			}
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	default:
		var ext [8]byte
		if _, err = io.ReadFull(r.r, ext[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return false, 0, nil, io.ErrUnexpectedEOF
			}
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > MaxWSFrame {
		return false, 0, nil, errors.New("WebSocket frame exceeds limit")
	}

	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(r.r, mask[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return false, 0, nil, io.ErrUnexpectedEOF
			}
			return false, 0, nil, err
		}
	}

	payload = make([]byte, int(length)) // #nosec G115 -- length <= MaxWSFrame (256 KiB)
	if len(payload) > 0 {
		if _, err = io.ReadFull(r.r, payload); err != nil {
			if errors.Is(err, io.EOF) {
				return false, 0, nil, io.ErrUnexpectedEOF
			}
			return false, 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return fin, opcode, payload, nil
}

func (r *WSReader) handleFrame(fin bool, opcode byte, payload []byte) (WSEvent, bool, error) {
	switch opcode {
	case opPing:
		if !fin || len(payload) > 125 {
			return WSEvent{}, false, errors.New("invalid WebSocket control frame")
		}
		return WSEvent{Kind: WSEventPing, Payload: payload}, true, nil
	case opPong:
		if !fin || len(payload) > 125 {
			return WSEvent{}, false, errors.New("invalid WebSocket control frame")
		}
		return WSEvent{Kind: WSEventPong, Payload: payload}, true, nil
	case opClose:
		if !fin || len(payload) > 125 {
			return WSEvent{}, false, errors.New("invalid WebSocket control frame")
		}
		return WSEvent{Kind: WSEventClose}, true, nil
	case opBinary:
		if r.inFragment {
			return WSEvent{}, false, errors.New("nested fragmented WebSocket message")
		}
		if fin {
			return WSEvent{Kind: WSEventBinary, Payload: payload}, true, nil
		}
		r.assembled = payload
		r.inFragment = true
		r.fragments = 1
		return WSEvent{}, false, nil
	case opContinuation:
		if !r.inFragment {
			return WSEvent{}, false, errors.New("unexpected WebSocket continuation frame")
		}
		r.fragments++
		if r.fragments > MaxFragments {
			return WSEvent{}, false, errors.New("fragmented WebSocket message exceeds fragment limit")
		}
		if len(r.assembled)+len(payload) > MaxWSFrame {
			return WSEvent{}, false, errors.New("fragmented WebSocket message exceeds limit")
		}
		r.assembled = append(r.assembled, payload...)
		if fin {
			msg := r.assembled
			r.assembled = nil
			r.inFragment = false
			r.fragments = 0
			return WSEvent{Kind: WSEventBinary, Payload: msg}, true, nil
		}
		return WSEvent{}, false, nil
	default:
		return WSEvent{}, false, fmt.Errorf("unsupported WebSocket opcode 0x%x", opcode)
	}
}

// WSWriter writes RFC 6455 WebSocket frames, applying random 4-byte masks when
// clientMasked is true.
type WSWriter struct {
	w            io.Writer
	conn         net.Conn
	clientMasked bool
	writeTimeout time.Duration
	mu           sync.Mutex
}

// NewWSWriter wraps w as an RFC 6455 frame writer.
func NewWSWriter(w io.Writer, isClient bool) *WSWriter {
	var conn net.Conn
	if c, ok := w.(net.Conn); ok {
		conn = c
	}
	return &WSWriter{
		w:            w,
		conn:         conn,
		clientMasked: isClient,
		writeTimeout: defaultWSWriteDeadline,
	}
}

func (w *WSWriter) writeFrame(opcode byte, payload []byte) error {
	if len(payload) > MaxWSFrame {
		return errors.New("WebSocket payload exceeds limit")
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.conn != nil && w.writeTimeout > 0 {
		if err := w.conn.SetWriteDeadline(time.Now().Add(w.writeTimeout)); err != nil {
			return err
		}
	}

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	var maskBit byte
	if w.clientMasked {
		maskBit = 0x80
	}
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = maskBit | byte(n) // #nosec G115 -- n < 126
	case n <= 65535:
		hdr[1] = maskBit | 0x7e
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n)) // #nosec G115 -- n <= 65535
		hdrLen = 4
	default:
		hdr[1] = maskBit | 0x7f
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n)) // #nosec G115 -- n >= 0
		hdrLen = 10
	}

	if w.clientMasked {
		var mask [4]byte
		if _, err := io.ReadFull(rand.Reader, mask[:]); err != nil {
			return fmt.Errorf("random mask failed: %w", err)
		}
		copy(hdr[hdrLen:hdrLen+4], mask[:])
		hdrLen += 4
		if _, err := w.w.Write(hdr[:hdrLen]); err != nil {
			return err
		}
		if n > 0 {
			masked := make([]byte, n)
			for i := range n {
				masked[i] = payload[i] ^ mask[i&3]
			}
			if _, err := w.w.Write(masked); err != nil {
				return err
			}
		}
	} else {
		if _, err := w.w.Write(hdr[:hdrLen]); err != nil {
			return err
		}
		if n > 0 {
			if _, err := w.w.Write(payload); err != nil {
				return err
			}
		}
	}
	return nil
}

// WriteBinary writes a single binary WebSocket frame.
func (w *WSWriter) WriteBinary(payload []byte) error {
	return w.writeFrame(opBinary, payload)
}

// WritePing writes a Ping control frame (payload truncated to 125 bytes per RFC 6455).
func (w *WSWriter) WritePing(payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return w.writeFrame(opPing, payload)
}

// WritePong writes a Pong control frame (payload truncated to 125 bytes per RFC 6455).
func (w *WSWriter) WritePong(payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return w.writeFrame(opPong, payload)
}

// WriteClose writes an empty Close control frame.
func (w *WSWriter) WriteClose() error {
	return w.writeFrame(opClose, nil)
}

// WSOutbound represents one queued message for the bounded background writer goroutine.
type WSOutbound struct {
	Kind    WSEventKind
	Payload []byte
}

// WSOutbox drives a WSWriter from a bounded channel so concurrent stream
// goroutines never serialize directly on TCP writes and shutdown is bounded.
// It never closes the send channel, eliminating send-on-closed-channel races.
type WSOutbox struct {
	ch        chan WSOutbound
	closeReq  chan struct{}
	done      chan struct{}
	conn      io.Closer
	sendClose atomic.Bool
	once      sync.Once
}

// StartWSOutbox spawns a single writer goroutine draining a bounded channel of
// size cap into writer. Call CloseAndDrain to stop cleanly without leaking.
func StartWSOutbox(writer *WSWriter, conn io.Closer, cap int) *WSOutbox {
	if cap < 1 {
		cap = WSOutboxCap
	}
	o := &WSOutbox{
		ch:       make(chan WSOutbound, cap),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
		conn:     conn,
	}
	go func() {
		defer close(o.done)
		for {
			select {
			case <-o.closeReq:
				if o.sendClose.Load() {
					if closeErr := writer.WriteClose(); closeErr != nil {
						_ = closeErr
					}
				}
				return
			case msg := <-o.ch:
				var err error
				switch msg.Kind {
				case WSEventBinary:
					err = writer.WriteBinary(msg.Payload)
				case WSEventPing:
					err = writer.WritePing(msg.Payload)
				case WSEventPong:
					err = writer.WritePong(msg.Payload)
				case WSEventClose:
					if closeErr := writer.WriteClose(); closeErr != nil {
						_ = closeErr
					}
					return
				}
				if err != nil {
					return
				}
			}
		}
	}()
	return o
}

// Send blocks until msg is queued, ctx is cancelled, or the writer exits.
func (o *WSOutbox) Send(ctx context.Context, msg WSOutbound) bool {
	select {
	case <-o.closeReq:
		return false
	case <-o.done:
		return false
	default:
	}
	select {
	case o.ch <- msg:
		return true
	case <-o.closeReq:
		return false
	case <-o.done:
		return false
	case <-ctx.Done():
		return false
	}
}

// TrySend attempts a non-blocking enqueue; returns (sent, closed).
func (o *WSOutbox) TrySend(msg WSOutbound) (sent, closed bool) {
	select {
	case <-o.closeReq:
		return false, true
	case <-o.done:
		return false, true
	default:
	}
	select {
	case o.ch <- msg:
		return true, false
	case <-o.closeReq:
		return false, true
	case <-o.done:
		return false, true
	default:
		return false, false
	}
}

// SendFrame encodes frame and enqueues it on the outbox.
func (o *WSOutbox) SendFrame(ctx context.Context, frame TunnelFrame) bool {
	raw, err := frame.Encode()
	if err != nil {
		return false
	}
	return o.Send(ctx, WSOutbound{Kind: WSEventBinary, Payload: raw})
}

// TrySendRst best-effort enqueues a Rst frame without ever blocking the caller.
func (o *WSOutbox) TrySendRst(id uint32, reason string) {
	raw, err := (TunnelFrame{Tag: TagRst, ID: id, Reason: reason}).Encode()
	if err != nil {
		return
	}
	_, _ = o.TrySend(WSOutbound{Kind: WSEventBinary, Payload: raw})
}

// SendRst encodes and enqueues a Rst frame, respecting ctx cancellation.
func (o *WSOutbox) SendRst(ctx context.Context, id uint32, reason string) {
	_ = o.SendFrame(ctx, TunnelFrame{Tag: TagRst, ID: id, Reason: reason})
}

// CloseAndDrain signals shutdown (optionally writing a Close frame), waits up
// to grace for the writer goroutine to exit, and closes the underlying
// connection to unblock any stalled write.
func (o *WSOutbox) CloseAndDrain(grace time.Duration, sendClose bool) {
	o.once.Do(func() {
		if sendClose {
			o.sendClose.Store(true)
		}
		close(o.closeReq)
	})
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-o.done:
	case <-timer.C:
		if o.conn != nil {
			if err := o.conn.Close(); err != nil {
				_ = err
			}
		}
		<-o.done
	}
	if o.conn != nil {
		if err := o.conn.Close(); err != nil {
			_ = err
		}
	}
}

// ConnectError distinguishes relay authentication rejection (HTTP 401/403)
// from transport, TLS, or handshake failures.
type ConnectError struct {
	Rejected bool
	Status   int
	Body     string
	Cause    string
}

func (e *ConnectError) Error() string {
	if e.Rejected {
		if e.Body == "" {
			return fmt.Sprintf("relay rejected tunnel authentication (HTTP %d)", e.Status)
		}
		return fmt.Sprintf("relay rejected tunnel authentication (HTTP %d): %s", e.Status, e.Body)
	}
	return e.Cause
}

// WSConn bundles an upgraded RFC 6455 connection with its reader and writer.
type WSConn struct {
	Conn   net.Conn
	Reader *WSReader
	Writer *WSWriter
}

// Close closes the underlying network connection.
func (c *WSConn) Close() error {
	if c == nil || c.Conn == nil {
		return nil
	}
	return c.Conn.Close()
}

// ConnectWebSocket opens an authenticated outbound RFC 6455 WebSocket tunnel
// connection to relayURL for subdomain using token (matching tunnel_ws::connect_websocket).
func ConnectWebSocket(
	ctx context.Context,
	relayURL *url.URL,
	subdomain string,
	token TunnelToken,
	tlsCfg *tls.Config,
) (*WSConn, error) {
	if relayURL == nil {
		return nil, &ConnectError{Cause: "relay_url is nil"}
	}
	if !IsValidSubdomain(subdomain) {
		return nil, &ConnectError{Cause: fmt.Sprintf("invalid subdomain %q", subdomain)}
	}
	rawTok := token.Expose()
	if err := ValidateTunnelToken(rawTok); err != nil {
		return nil, &ConnectError{Cause: err.Error()}
	}

	var useTLS bool
	switch relayURL.Scheme {
	case "https":
		useTLS = true
	case "http":
		useTLS = false
	default:
		return nil, &ConnectError{Cause: fmt.Sprintf("unsupported relay_url scheme %q", relayURL.Scheme)}
	}

	dialHost := relayURL.Hostname()
	if dialHost == "" {
		return nil, &ConnectError{Cause: "relay_url has no host"}
	}
	port := relayURL.Port()
	if port == "" {
		if useTLS {
			port = "443"
		} else {
			port = "80"
		}
	}
	hostHeader := relayURL.Host
	requestPath := strings.TrimRight(relayURL.Path, "/") + TunnelPath

	hsCtx, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()

	var dialer net.Dialer
	rawConn, err := dialer.DialContext(hsCtx, "tcp", net.JoinHostPort(dialHost, port))
	if err != nil {
		return nil, &ConnectError{Cause: fmt.Sprintf("connect %s:%s: %v", dialHost, port, err)}
	}
	if tcp, ok := rawConn.(*net.TCPConn); ok {
		if ndErr := tcp.SetNoDelay(true); ndErr != nil {
			_ = ndErr
		}
	}

	conn := rawConn
	if useTLS {
		var cfg *tls.Config
		if tlsCfg != nil {
			cfg = tlsCfg.Clone()
		} else {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		if cfg.ServerName == "" {
			cfg.ServerName = dialHost
		}
		cfg.NextProtos = []string{"http/1.1"}
		tlsConn := tls.Client(rawConn, cfg)
		if hsErr := tlsConn.HandshakeContext(hsCtx); hsErr != nil {
			if closeErr := rawConn.Close(); closeErr != nil {
				_ = closeErr
			}
			return nil, &ConnectError{Cause: fmt.Sprintf("TLS handshake failed: %v", hsErr)}
		}
		conn = tlsConn
	}

	if deadline, ok := hsCtx.Deadline(); ok {
		if dlErr := conn.SetDeadline(deadline); dlErr != nil {
			if closeErr := conn.Close(); closeErr != nil {
				_ = closeErr
			}
			return nil, &ConnectError{Cause: fmt.Sprintf("set handshake deadline: %v", dlErr)}
		}
	}

	var nonce [16]byte
	if _, randErr := io.ReadFull(rand.Reader, nonce[:]); randErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, &ConnectError{Cause: fmt.Sprintf("random key failed: %v", randErr)}
	}
	wsKey := base64.StdEncoding.EncodeToString(nonce[:])

	var reqBuf bytes.Buffer
	_, _ = fmt.Fprintf(&reqBuf, "GET %s HTTP/1.1\r\n", requestPath)
	_, _ = fmt.Fprintf(&reqBuf, "Host: %s\r\n", hostHeader)
	_, _ = reqBuf.WriteString("Upgrade: websocket\r\n")
	_, _ = reqBuf.WriteString("Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(&reqBuf, "Sec-WebSocket-Key: %s\r\n", wsKey)
	_, _ = reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(&reqBuf, "Authorization: Bearer %s\r\n", rawTok)
	_, _ = fmt.Fprintf(&reqBuf, "%s: %s\r\n\r\n", SubdomainHeader, subdomain)

	reqBytes := reqBuf.Bytes()
	_, writeErr := conn.Write(reqBytes)
	clear(reqBytes)
	if writeErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, &ConnectError{Cause: fmt.Sprintf("handshake write failed: %v", writeErr)}
	}

	if verErr := verifyHandshakeResponse(conn, wsKey); verErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, verErr
	}

	// Clear handshake deadline before handing off to steady-state framing.
	if dlErr := conn.SetDeadline(time.Time{}); dlErr != nil {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
		return nil, &ConnectError{Cause: fmt.Sprintf("clear handshake deadline: %v", dlErr)}
	}

	return &WSConn{
		Conn:   conn,
		Reader: NewWSReader(conn, true),
		Writer: NewWSWriter(conn, true),
	}, nil
}

func verifyHandshakeResponse(conn net.Conn, wsKey string) error {
	// Read byte-by-byte up to \r\n\r\n so zero WebSocket frame bytes are read ahead of WSReader.
	head := make([]byte, 0, 512)
	var b [1]byte
	for !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		if len(head) >= MaxHandshakeBytes {
			return &ConnectError{Cause: "relay handshake response headers too long"}
		}
		n, err := conn.Read(b[:])
		if err != nil {
			return &ConnectError{Cause: fmt.Sprintf("handshake read failed: %v", err)}
		}
		if n == 0 {
			return &ConnectError{Cause: "relay closed connection during handshake"}
		}
		head = append(head, b[0])
	}

	lines := strings.Split(string(head), "\r\n")
	if len(lines) == 0 {
		return &ConnectError{Cause: "empty relay handshake response"}
	}
	fields := strings.Fields(lines[0])
	if len(fields) < 2 {
		return &ConnectError{Cause: fmt.Sprintf("malformed relay HTTP status: %q", lines[0])}
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return &ConnectError{Cause: fmt.Sprintf("malformed relay HTTP status: %q", lines[0])}
	}
	if status == 401 || status == 403 {
		var bodyBuf [256]byte
		if dlErr := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); dlErr != nil {
			_ = dlErr
		}
		n, readErr := conn.Read(bodyBuf[:])
		if readErr != nil {
			_ = readErr
		}
		body := strings.TrimSpace(string(bodyBuf[:n]))
		return &ConnectError{Rejected: true, Status: status, Body: body}
	}
	if status != 101 {
		return &ConnectError{Cause: fmt.Sprintf("relay did not upgrade to WebSocket (HTTP %d)", status)}
	}

	wantAccept := AcceptKey(wsKey)
	var gotAccept, gotUpgrade, gotConnection bool
	for _, line := range lines[1:] {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch {
		case strings.EqualFold(k, "sec-websocket-accept") && v == wantAccept:
			gotAccept = true
		case strings.EqualFold(k, "upgrade") && strings.EqualFold(v, "websocket"):
			gotUpgrade = true
		case strings.EqualFold(k, "connection") && HeaderContainsToken(v, "upgrade"):
			gotConnection = true
		}
	}
	if !gotAccept || !gotUpgrade || !gotConnection {
		return &ConnectError{Cause: "relay sent incomplete WebSocket upgrade headers"}
	}
	return nil
}
