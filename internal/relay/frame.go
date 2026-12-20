//go:build unix

package relay

import (
	"crypto/sha1" // #nosec G505 -- RFC 6455 §1.3 mandates SHA-1 for Sec-WebSocket-Accept
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// wsGUID is the RFC 6455 §1.3 WebSocket handshake GUID.
	wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	// TunnelPath is the WebSocket upgrade endpoint on the relay server.
	TunnelPath = "/_mixtape/tunnel"
	// HealthPath is the relay server health-check endpoint.
	HealthPath = "/_mixtape/health"
	// SubdomainHeader carries the hub's target subdomain slug during the tunnel handshake.
	SubdomainHeader = "X-Mixtape-Subdomain"

	// MaxWSFrame is the maximum single WebSocket frame or reassembled binary message (256 KiB).
	MaxWSFrame = 256 * 1024
	// MaxFragments is the maximum number of fragments allowed in a single WebSocket message.
	MaxFragments = 64
	// MaxHandshakeBytes is the maximum HTTP upgrade handshake response size (16 KiB).
	MaxHandshakeBytes = 16 * 1024
	// MaxHeadBytes is the maximum serialized request/response header block (64 KiB).
	MaxHeadBytes = 64 * 1024
	// BodyChunkSize is the chunk size when streaming HTTP request/response bodies (64 KiB).
	BodyChunkSize = 64 * 1024
	// WSOutboxCap is the outbound WebSocket frame queue depth per tunnel connection.
	WSOutboxCap = 256
	// WriterShutdownGrace is the grace period to flush a Close frame on shutdown.
	WriterShutdownGrace = 2 * time.Second
	// HandshakeTimeout is the timeout for TCP connect, TLS handshake, and WS upgrade.
	HandshakeTimeout = 15 * time.Second

	maxRstReasonBytes = 256
)

// Binary tunnel frame tags matching crates/mixtape-hub/src/tunnel_ws.rs.
const (
	// TagReqHead identifies a JSON-encoded HTTP request head frame.
	TagReqHead byte = 1
	// TagReqBody identifies a raw HTTP request body chunk frame.
	TagReqBody byte = 2
	// TagReqEnd signals the end of an HTTP request body stream.
	TagReqEnd byte = 3
	// TagResHead identifies a JSON-encoded HTTP response head frame.
	TagResHead byte = 4
	// TagResBody identifies a raw HTTP response body chunk frame.
	TagResBody byte = 5
	// TagResEnd signals the end of an HTTP response body stream.
	TagResEnd byte = 6
	// TagRst resets a single multiplexed stream with an optional reason string.
	TagRst byte = 7
)

var (
	// ErrFrameTruncated reports a binary tunnel frame shorter than its 5-byte header.
	ErrFrameTruncated = errors.New("truncated tunnel frame")
	// ErrFrameTooLarge reports a serialized request/response head exceeding MaxHeadBytes.
	ErrFrameTooLarge = errors.New("tunnel frame head exceeds limit")
	// ErrFrameInvalid reports an unknown tunnel frame tag or malformed head JSON.
	ErrFrameInvalid = errors.New("invalid tunnel frame")
)

// AcceptKey computes Sec-WebSocket-Accept from a Sec-WebSocket-Key per RFC 6455 §1.3.
func AcceptKey(key string) string {
	// #nosec G401 -- SHA-1 is required by RFC 6455 §1.3 for WebSocket handshake accept key
	h := sha1.New()
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte(wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// IsValidSubdomain validates a relay subdomain slug: a single lowercase DNS label
// (a-z, 0-9, -, 1..=63 bytes, starting and ending with an alphanumeric character)
// and not one of the reserved names ("www", "relay", "admin").
func IsValidSubdomain(slug string) bool {
	n := len(slug)
	if n == 0 || n > 63 {
		return false
	}
	isAlnum := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
	}
	if !isAlnum(slug[0]) || !isAlnum(slug[n-1]) {
		return false
	}
	for i := range n {
		b := slug[i]
		if !isAlnum(b) && b != '-' {
			return false
		}
	}
	switch slug {
	case "www", "relay", "admin":
		return false
	default:
		return true
	}
}

// IsHopByHop reports whether name is an RFC 9110 §7.6.1 hop-by-hop header
// (including all proxy-* headers) that must not cross proxy boundaries.
func IsHopByHop(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "proxy-") {
		return true
	}
	switch lower {
	case "connection", "keep-alive", "te", "trailers", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

// IsStrippedIdentityHeader reports whether name is an untrusted proxy or
// Tailscale identity header stripped at tunnel boundaries for defense in depth.
func IsStrippedIdentityHeader(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "tailscale-") || lower == "x-forwarded-user"
}

// HeaderPair is one HTTP header (name, value) serialized on the tunnel wire as
// a 2-element JSON array ["name","value"] matching Rust's Vec<(String, String)>.
type HeaderPair [2]string

// ConnectionNominated collects lowercase header names nominated in any
// Connection header value per RFC 9110 §7.6.1.
func ConnectionNominated(headers []HeaderPair) map[string]struct{} {
	nominated := make(map[string]struct{})
	for _, h := range headers {
		if strings.EqualFold(h[0], "connection") {
			for token := range strings.SplitSeq(h[1], ",") {
				clean := strings.ToLower(strings.TrimSpace(token))
				if clean != "" {
					nominated[clean] = struct{}{}
				}
			}
		}
	}
	return nominated
}

// FilterRequestHeaders strips RFC 9110 hop-by-hop headers, Connection-nominated
// headers, and untrusted identity headers (tailscale-*, x-forwarded-user).
func FilterRequestHeaders(headers []HeaderPair) []HeaderPair {
	nominated := ConnectionNominated(headers)
	out := make([]HeaderPair, 0, len(headers))
	for _, h := range headers {
		lower := strings.ToLower(h[0])
		if IsHopByHop(lower) || IsStrippedIdentityHeader(lower) {
			continue
		}
		if _, drop := nominated[lower]; drop {
			continue
		}
		out = append(out, h)
	}
	return out
}

// FilterResponseHeaders strips RFC 9110 hop-by-hop and Connection-nominated headers.
func FilterResponseHeaders(headers []HeaderPair) []HeaderPair {
	nominated := ConnectionNominated(headers)
	out := make([]HeaderPair, 0, len(headers))
	for _, h := range headers {
		lower := strings.ToLower(h[0])
		if IsHopByHop(lower) {
			continue
		}
		if _, drop := nominated[lower]; drop {
			continue
		}
		out = append(out, h)
	}
	return out
}

// HeaderContainsToken reports whether a comma-separated header value contains
// token (case-insensitive).
func HeaderContainsToken(value, token string) bool {
	for part := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// IsEphemeralTunnelHost reports whether host belongs to a known ephemeral
// random-subdomain tunnel provider whose hostname changes across restarts and
// breaks WebAuthn passkeys (rp_id).
func IsEphemeralTunnelHost(host string) bool {
	suffixes := []string{
		".trycloudflare.com",
		".ngrok-free.app",
		".ngrok-free.dev",
		".ngrok.io",
		".loca.lt",
		".serveo.net",
	}
	h := strings.ToLower(strings.TrimRight(strings.TrimSpace(host), "."))
	for _, s := range suffixes {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	return false
}

// ReqHead is the HTTP request head forwarded from the relay to the hub.
type ReqHead struct {
	Method  string       `json:"method"`
	URI     string       `json:"uri"`
	Headers []HeaderPair `json:"headers"`
}

// ResHead is the HTTP response head forwarded from the hub back to the relay.
type ResHead struct {
	Status  uint16       `json:"status"`
	Headers []HeaderPair `json:"headers"`
}

// TunnelFrame is one multiplexed frame carried inside a WebSocket binary message:
// [tag: u8][stream_id: u32 BE][payload...].
type TunnelFrame struct {
	Tag     byte
	ID      uint32
	ReqHead *ReqHead
	ResHead *ResHead
	Data    []byte
	Reason  string
}

func encodeFrameBytes(tag byte, id uint32, payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = tag
	binary.BigEndian.PutUint32(out[1:5], id)
	copy(out[5:], payload)
	return out
}

// Encode serializes f as [tag: u8][stream_id: u32 BE][payload...].
func (f TunnelFrame) Encode() ([]byte, error) {
	switch f.Tag {
	case TagReqHead:
		if f.ReqHead == nil {
			return nil, fmt.Errorf("%w: missing ReqHead", ErrFrameInvalid)
		}
		h := *f.ReqHead
		if h.Headers == nil {
			h.Headers = []HeaderPair{}
		}
		raw, err := mcrypto.MarshalCanonicalJSON(h)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFrameInvalid, err)
		}
		if len(raw) > MaxHeadBytes {
			return nil, fmt.Errorf("%w: request headers exceed tunnel limit", ErrFrameTooLarge)
		}
		return encodeFrameBytes(TagReqHead, f.ID, raw), nil

	case TagReqBody:
		return encodeFrameBytes(TagReqBody, f.ID, f.Data), nil

	case TagReqEnd:
		return encodeFrameBytes(TagReqEnd, f.ID, nil), nil

	case TagResHead:
		if f.ResHead == nil {
			return nil, fmt.Errorf("%w: missing ResHead", ErrFrameInvalid)
		}
		h := *f.ResHead
		if h.Headers == nil {
			h.Headers = []HeaderPair{}
		}
		raw, err := mcrypto.MarshalCanonicalJSON(h)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFrameInvalid, err)
		}
		if len(raw) > MaxHeadBytes {
			return nil, fmt.Errorf("%w: response headers exceed tunnel limit", ErrFrameTooLarge)
		}
		return encodeFrameBytes(TagResHead, f.ID, raw), nil

	case TagResBody:
		return encodeFrameBytes(TagResBody, f.ID, f.Data), nil

	case TagResEnd:
		return encodeFrameBytes(TagResEnd, f.ID, nil), nil

	case TagRst:
		b := []byte(f.Reason)
		if len(b) > maxRstReasonBytes {
			b = b[:maxRstReasonBytes]
		}
		return encodeFrameBytes(TagRst, f.ID, b), nil

	default:
		return nil, fmt.Errorf("%w: unknown tunnel frame tag %d", ErrFrameInvalid, f.Tag)
	}
}

// DecodeTunnelFrame decodes a binary WebSocket message into a TunnelFrame.
func DecodeTunnelFrame(raw []byte) (TunnelFrame, error) {
	if len(raw) < 5 {
		return TunnelFrame{}, ErrFrameTruncated
	}
	tag := raw[0]
	id := binary.BigEndian.Uint32(raw[1:5])
	payload := raw[5:]

	switch tag {
	case TagReqHead:
		if len(payload) > MaxHeadBytes {
			return TunnelFrame{}, fmt.Errorf("%w: request head too large", ErrFrameTooLarge)
		}
		var head ReqHead
		if err := json.Unmarshal(payload, &head); err != nil {
			return TunnelFrame{}, fmt.Errorf("%w: %w", ErrFrameInvalid, err)
		}
		return TunnelFrame{Tag: TagReqHead, ID: id, ReqHead: &head}, nil

	case TagReqBody:
		cp := make([]byte, len(payload))
		copy(cp, payload)
		return TunnelFrame{Tag: TagReqBody, ID: id, Data: cp}, nil

	case TagReqEnd:
		return TunnelFrame{Tag: TagReqEnd, ID: id}, nil

	case TagResHead:
		if len(payload) > MaxHeadBytes {
			return TunnelFrame{}, fmt.Errorf("%w: response head too large", ErrFrameTooLarge)
		}
		var head ResHead
		if err := json.Unmarshal(payload, &head); err != nil {
			return TunnelFrame{}, fmt.Errorf("%w: %w", ErrFrameInvalid, err)
		}
		return TunnelFrame{Tag: TagResHead, ID: id, ResHead: &head}, nil

	case TagResBody:
		cp := make([]byte, len(payload))
		copy(cp, payload)
		return TunnelFrame{Tag: TagResBody, ID: id, Data: cp}, nil

	case TagResEnd:
		return TunnelFrame{Tag: TagResEnd, ID: id}, nil

	case TagRst:
		return TunnelFrame{Tag: TagRst, ID: id, Reason: string(payload)}, nil

	default:
		return TunnelFrame{}, fmt.Errorf("%w: unknown tunnel frame tag %d", ErrFrameInvalid, tag)
	}
}
