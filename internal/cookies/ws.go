//go:build unix

package cookies

import (
	"bytes"
	"context"
	"crypto/rand"
	//nolint:gosec // G505: RFC 6455 §1.3 mandates SHA-1 for Sec-WebSocket-Accept handshake verification.
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// MaxWSMessage is the largest WebSocket frame or assembled message accepted (16 MiB).
	MaxWSMessage = 16 << 20
	// WSTimeout is the per-operation socket read/write timeout.
	WSTimeout = 5 * time.Second
	// WSDeadline is the overall deadline for a WebSocket handshake or one CDP call.
	WSDeadline     = 10 * time.Second
	wsGUID         = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxWSHandshake = 16 * 1024

	// OpContinuation is the RFC 6455 continuation frame opcode.
	OpContinuation byte = 0x0
	// OpText is the RFC 6455 text frame opcode.
	OpText byte = 0x1
	// OpBinary is the RFC 6455 binary frame opcode.
	OpBinary byte = 0x2
	// OpClose is the RFC 6455 close frame opcode.
	OpClose byte = 0x8
	// OpPing is the RFC 6455 ping frame opcode.
	OpPing byte = 0x9
	// OpPong is the RFC 6455 pong frame opcode.
	OpPong byte = 0xA
)

// AcceptKey computes RFC 6455 Sec-WebSocket-Accept for key.
func AcceptKey(key string) string {
	//nolint:gosec // G401: RFC 6455 §1.3 mandates SHA-1 for Sec-WebSocket-Accept.
	h := sha1.New()
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte(wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// EncodeWSFrame builds a single client-to-server RFC 6455 frame with FIN set,
// opcode, shortest length representation, and 4-byte mask applied.
// Callers holding sensitive payloads must clear() the returned slice after sending.
func EncodeWSFrame(opcode byte, payload []byte, mask [4]byte) []byte {
	out := make([]byte, 0, len(payload)+14)
	out = append(out, 0x80|(opcode&0x0f))
	n := len(payload)
	switch {
	case n < 126:
		//nolint:gosec // G115: n < 126 fits in 7 bits.
		out = append(out, 0x80|byte(n))
	case n <= 0xffff:
		out = append(out, 0x80|0x7e)
		var b [2]byte
		//nolint:gosec // G115: n <= 0xffff fits in uint16.
		binary.BigEndian.PutUint16(b[:], uint16(n))
		out = append(out, b[:]...)
	default:
		out = append(out, 0x80|0x7f)
		var b [8]byte
		//nolint:gosec // G115: len(payload) is non-negative.
		binary.BigEndian.PutUint64(b[:], uint64(n))
		out = append(out, b[:]...)
	}
	out = append(out, mask[:]...)
	base := len(out)
	out = append(out, payload...)
	for i := range n {
		out[base+i] ^= mask[i%4]
	}
	return out
}

// WS is a minimal RFC 6455 client connection over a plain loopback TCP socket,
// zeroing frame and message buffers that may carry cookie values.
type WS struct {
	conn     net.Conn
	closed   bool
	deadline time.Time
}

// ConnectWS dials addr and completes a WebSocket upgrade for path with Host header host.
func ConnectWS(ctx context.Context, addr, host, path string) (*WS, error) {
	dialer := net.Dialer{Timeout: WSTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	ws, err := HandshakeWS(ctx, conn, host, path)
	if err != nil {
		closeQuietly(conn)
		return nil, err
	}
	return ws, nil
}

// HandshakeWS performs an RFC 6455 client opening handshake on an already-connected socket.
func HandshakeWS(ctx context.Context, conn net.Conn, host, path string) (*WS, error) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetNoDelay(true); err != nil {
			return nil, err
		}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	request := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, host, key,
	)

	overallDeadline := time.Now().Add(WSDeadline)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(overallDeadline) {
		overallDeadline = ctxDeadline
	}

	writeDeadline := time.Now().Add(WSTimeout)
	if overallDeadline.Before(writeDeadline) {
		writeDeadline = overallDeadline
	}
	if err := conn.SetWriteDeadline(writeDeadline); err != nil {
		return nil, err
	}
	if err := writeAll(conn, []byte(request)); err != nil {
		return nil, err
	}

	ws := &WS{
		conn:     conn,
		closed:   true,
		deadline: overallDeadline,
	}

	// Read byte-by-byte up to \r\n\r\n so no frame bytes are ever over-read.
	head := make([]byte, 0, 512)
	var b [1]byte
	for !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		if len(head) >= maxWSHandshake {
			return nil, errors.New("the handshake answer is too long")
		}
		if err := ws.fill(b[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, errors.New("the server closed during the handshake")
			}
			return nil, err
		}
		head = append(head, b[0])
	}

	lines := strings.Split(string(head), "\r\n")
	if len(lines) == 0 {
		return nil, errors.New("the server didn't switch to a WebSocket")
	}
	statusFields := strings.Fields(lines[0])
	if len(statusFields) < 2 || statusFields[1] != "101" {
		return nil, errors.New("the server didn't switch to a WebSocket")
	}
	want := AcceptKey(key)
	accepted := false
	for _, line := range lines[1:] {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "sec-websocket-accept") && strings.TrimSpace(v) == want {
			accepted = true
			break
		}
	}
	if !accepted {
		return nil, errors.New("the server's Sec-WebSocket-Accept is wrong")
	}

	ws.closed = false
	ws.deadline = time.Time{}
	return ws, nil
}

// SetDeadline bounds all subsequent reads; a zero time lifts the overall deadline.
func (w *WS) SetDeadline(d time.Time) {
	if w == nil {
		return
	}
	w.deadline = d
}

func (w *WS) fill(buf []byte) error {
	at := 0
	for at < len(buf) {
		wait := WSTimeout
		if !w.deadline.IsZero() {
			left := time.Until(w.deadline)
			if left <= 0 {
				return errors.New("the browser took too long to answer")
			}
			if left < wait {
				wait = left
			}
		}
		if err := w.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			return err
		}
		n, err := w.conn.Read(buf[at:])
		at += n
		if err != nil {
			if errors.Is(err, io.EOF) && at < len(buf) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func randomMask() ([4]byte, error) {
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return mask, err
	}
	return mask, nil
}

// SendText sends one masked RFC 6455 text frame and zeroes its scratch frame buffer.
func (w *WS) SendText(payload []byte) error {
	return w.send(OpText, payload)
}

func (w *WS) send(opcode byte, payload []byte) error {
	if w == nil || w.closed {
		return errors.New("websocket is closed")
	}
	if len(payload) > MaxWSMessage {
		return errors.New("the message is too big")
	}
	mask, err := randomMask()
	if err != nil {
		return err
	}
	f := EncodeWSFrame(opcode, payload, mask)
	defer clear(f)

	writeDeadline := time.Now().Add(WSTimeout)
	if !w.deadline.IsZero() && w.deadline.Before(writeDeadline) {
		writeDeadline = w.deadline
	}
	if setErr := w.conn.SetWriteDeadline(writeDeadline); setErr != nil {
		return setErr
	}
	return writeAll(w.conn, f)
}

func (w *WS) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var h [2]byte
	if err = w.fill(h[:]); err != nil {
		return false, 0, nil, err
	}
	fin = h[0]&0x80 != 0
	if h[0]&0x70 != 0 {
		return false, 0, nil, errors.New("a frame sets reserved bits")
	}
	opcode = h[0] & 0x0f
	masked := h[1]&0x80 != 0

	var length uint64
	switch low := h[1] & 0x7f; low {
	case 126:
		var b [2]byte
		if err = w.fill(b[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if err = w.fill(b[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(b[:])
	default:
		length = uint64(low)
	}
	if length > MaxWSMessage {
		return false, 0, nil, errors.New("a frame is too big")
	}

	var mask [4]byte
	if masked {
		if err = w.fill(mask[:]); err != nil {
			return false, 0, nil, err
		}
	}
	//nolint:gosec // G115: length <= MaxWSMessage (16 MiB), fits safely in int.
	payload = make([]byte, int(length))
	if err = w.fill(payload); err != nil {
		clear(payload)
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, opcode, payload, nil
}

// Recv reads the next complete text or binary message, joining continuation frames
// and answering pings with pongs. The caller must call Zero() on the returned SecretBytes.
func (w *WS) Recv() (*crypto.SecretBytes, error) {
	var msg []byte
	hasMsg := false
	cleanup := func() {
		clear(msg)
		msg = nil
	}

	for {
		if w == nil || w.closed {
			cleanup()
			return nil, errors.New("websocket is closed")
		}
		fin, opcode, payload, err := w.readFrame()
		if err != nil {
			cleanup()
			return nil, err
		}
		switch opcode {
		case OpPing:
			if !fin || len(payload) > 125 {
				clear(payload)
				cleanup()
				return nil, errors.New("a bad ping")
			}
			sendErr := w.send(OpPong, payload)
			clear(payload)
			if sendErr != nil {
				cleanup()
				return nil, sendErr
			}
		case OpPong:
			clear(payload)
		case OpClose:
			codeLen := min(len(payload), 2)
			if closeSendErr := w.send(OpClose, payload[:codeLen]); closeSendErr != nil {
				_ = closeSendErr
			}
			clear(payload)
			w.closed = true
			cleanup()
			return nil, errors.New("the server closed the WebSocket")
		case OpText, OpBinary:
			if hasMsg {
				clear(payload)
				cleanup()
				return nil, errors.New("a new message began before the last ended")
			}
			if fin {
				return crypto.AdoptSecretBytes(payload), nil
			}
			msg = payload
			hasMsg = true
		case OpContinuation:
			if !hasMsg {
				clear(payload)
				return nil, errors.New("a continuation frame with no message")
			}
			if len(msg)+len(payload) > MaxWSMessage {
				clear(payload)
				cleanup()
				return nil, errors.New("a message is too big")
			}
			joined := make([]byte, len(msg)+len(payload))
			copy(joined, msg)
			copy(joined[len(msg):], payload)
			clear(msg)
			clear(payload)
			msg = joined
			if fin {
				return crypto.AdoptSecretBytes(msg), nil
			}
		default:
			clear(payload)
			cleanup()
			return nil, errors.New("an unknown opcode")
		}
	}
}

// Close sends a best-effort RFC 6455 close frame (1000) and closes the underlying socket.
func (w *WS) Close() error {
	if w == nil {
		return nil
	}
	if !w.closed {
		var code [2]byte
		binary.BigEndian.PutUint16(code[:], 1000)
		if err := w.send(OpClose, code[:]); err != nil {
			_ = err
		}
		w.closed = true
	}
	if w.conn != nil {
		return w.conn.Close()
	}
	return nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		data = data[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func closeQuietly(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}
