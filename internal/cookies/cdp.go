//go:build unix

package cookies

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	cdpHTTPTimeout = 2 * time.Second
	maxCDPHTTP     = 64 * 1024
	// CDPBatchSize is the maximum cookies sent per Storage.setCookies call.
	CDPBatchSize = 200
	// MaxCDPSkipped is the maximum unrelated DevTools messages skipped before giving up.
	MaxCDPSkipped = 256
)

// CDPErrorKind classifies why Chromium DevTools failed.
type CDPErrorKind uint8

const (
	// CDPErrUnreachable means nothing answered or the transport timed out / dropped.
	CDPErrUnreachable CDPErrorKind = iota
	// CDPErrRefused means the endpoint failed loopback/owner/protocol validation.
	CDPErrRefused
	// CDPErrProtocol means the browser rejected a CDP RPC call or sent invalid RPC output.
	CDPErrProtocol
)

// CDPError describes a DevTools failure without ever carrying cookie values.
type CDPError struct {
	Kind   CDPErrorKind
	Detail string
}

// Error implements error.
func (e *CDPError) Error() string {
	switch e.Kind {
	case CDPErrUnreachable:
		return fmt.Sprintf("the browser isn't reachable (%s)", e.Detail)
	case CDPErrRefused:
		return fmt.Sprintf("the DevTools endpoint was refused (%s)", e.Detail)
	case CDPErrProtocol:
		return fmt.Sprintf("the browser refused a call (%s)", e.Detail)
	default:
		return "DevTools call failed"
	}
}

// Version holds the parsed /json/version browser name and WebSocket path.
type Version struct {
	Browser string
	Path    string
}

// RejectedCookie records a cookie Chromium refused during Storage.setCookies
// (metadata and error reason only; never carries a cookie value).
type RejectedCookie struct {
	Key      CookieKey
	HostOnly bool
	Reason   string
}

func connectChecked(ctx context.Context, port uint16, timeout time.Duration) (net.Conn, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, &CDPError{Kind: CDPErrUnreachable, Detail: err.Error()}
	}
	tcpAddr, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		closeQuietly(conn)
		return nil, &CDPError{Kind: CDPErrUnreachable, Detail: "invalid local tcp address"}
	}
	//nolint:gosec // G115: tcpAddr.Port is validated to be in 1..65535.
	if ownerErr := CheckCDPOwner(ctx, port, uint16(tcpAddr.Port)); ownerErr != nil {
		closeQuietly(conn)
		return nil, &CDPError{Kind: CDPErrRefused, Detail: ownerErr.Error()}
	}
	return conn, nil
}

type deadlineReader struct {
	conn     net.Conn
	deadline time.Time
}

func (r *deadlineReader) Read(p []byte) (int, error) {
	left := time.Until(r.deadline)
	if left <= 0 {
		return 0, errors.New("timed out")
	}
	wait := min(left, cdpHTTPTimeout)
	if err := r.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return 0, err
	}
	return r.conn.Read(p)
}

func dechunkHTTP(body []byte) ([]byte, bool) {
	var out []byte
	rest := body
	for {
		lineEnd := bytes.Index(rest, []byte("\r\n"))
		if lineEnd < 0 {
			return nil, false
		}
		sizePart := string(rest[:lineEnd])
		if semi := strings.IndexByte(sizePart, ';'); semi >= 0 {
			sizePart = sizePart[:semi]
		}
		szU64, err := strconv.ParseUint(strings.TrimSpace(sizePart), 16, 64)
		if err != nil || szU64 > maxCDPHTTP {
			return nil, false
		}
		//nolint:gosec // G115: szU64 <= maxCDPHTTP (64 KiB).
		sz := int(szU64)
		rest = rest[lineEnd+2:]
		if sz == 0 {
			return out, true
		}
		if len(rest) < sz+2 {
			return nil, false
		}
		out = append(out, rest[:sz]...)
		rest = rest[sz+2:]
	}
}

func isChunkedHead(head string) bool {
	return strings.Contains(head, "transfer-encoding: chunked")
}

func contentLengthHead(head string) (int, bool) {
	for line := range strings.SplitSeq(head, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if rest, ok := strings.CutPrefix(line, "content-length:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(rest))
			if err == nil && n >= 0 {
				return n, true
			}
		}
	}
	return 0, false
}

func readHTTPAnswer(r io.Reader) (string, []byte, error) {
	raw := make([]byte, 0, 1024)
	buf := make([]byte, 4096)
	for {
		split := bytes.Index(raw, []byte("\r\n\r\n"))
		if split >= 0 {
			head := strings.ToLower(string(raw[:split]))
			body := raw[split+4:]
			whole := false
			if isChunkedHead(head) {
				_, whole = dechunkHTTP(body)
			} else if n, hasCL := contentLengthHead(head); hasCL && len(body) >= n {
				whole = true
			}
			if whole {
				outBody := make([]byte, len(body))
				copy(outBody, body)
				if n, hasCL := contentLengthHead(head); hasCL && !isChunkedHead(head) && len(outBody) > n {
					outBody = outBody[:n]
				}
				return head, outBody, nil
			}
		}
		if len(raw) > maxCDPHTTP {
			return "", nil, &CDPError{Kind: CDPErrRefused, Detail: "/json/version's answer is too long"}
		}
		n, err := r.Read(buf)
		if n > 0 {
			raw = append(raw, buf[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				split = bytes.Index(raw, []byte("\r\n\r\n"))
				if split < 0 {
					return "", nil, &CDPError{Kind: CDPErrRefused, Detail: "not an HTTP answer"}
				}
				head := strings.ToLower(string(raw[:split]))
				outBody := make([]byte, len(raw[split+4:]))
				copy(outBody, raw[split+4:])
				return head, outBody, nil
			}
			return "", nil, &CDPError{Kind: CDPErrUnreachable, Detail: err.Error()}
		}
	}
}

// FetchVersion queries http://127.0.0.1:<port>/json/version after verifying the
// socket owner and validates that webSocketDebuggerUrl targets this loopback port's browser.
func FetchVersion(ctx context.Context, port uint16) (Version, error) {
	conn, err := connectChecked(ctx, port, cdpHTTPTimeout)
	if err != nil {
		return Version{}, err
	}
	defer closeQuietly(conn)

	if setErr := conn.SetWriteDeadline(time.Now().Add(cdpHTTPTimeout)); setErr != nil {
		return Version{}, &CDPError{Kind: CDPErrUnreachable, Detail: setErr.Error()}
	}
	req := fmt.Sprintf(
		"GET /json/version HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAccept: application/json\r\nConnection: close\r\n\r\n",
		port,
	)
	if writeErr := writeAll(conn, []byte(req)); writeErr != nil {
		return Version{}, &CDPError{Kind: CDPErrUnreachable, Detail: writeErr.Error()}
	}

	deadline := time.Now().Add(WSDeadline)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	head, body, err := readHTTPAnswer(&deadlineReader{conn: conn, deadline: deadline})
	if err != nil {
		return Version{}, err
	}
	fields := strings.Fields(head)
	if len(fields) < 2 || fields[1] != "200" {
		return Version{}, &CDPError{Kind: CDPErrRefused, Detail: "/json/version didn't answer 200"}
	}
	if isChunkedHead(head) {
		var ok bool
		body, ok = dechunkHTTP(body)
		if !ok {
			return Version{}, &CDPError{Kind: CDPErrRefused, Detail: "a broken chunked answer"}
		}
	}

	var parsed struct {
		Browser              string `json:"Browser"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if jsonErr := json.Unmarshal(body, &parsed); jsonErr != nil {
		return Version{}, &CDPError{Kind: CDPErrRefused, Detail: "/json/version isn't JSON"}
	}
	if parsed.WebSocketDebuggerURL == "" {
		return Version{}, &CDPError{Kind: CDPErrRefused, Detail: "no webSocketDebuggerUrl"}
	}

	prefix := fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/", port)
	id, okPrefix := strings.CutPrefix(parsed.WebSocketDebuggerURL, prefix)
	if !okPrefix || len(id) == 0 || len(id) > 128 || !isBrowserID(id) {
		return Version{}, &CDPError{
			Kind:   CDPErrRefused,
			Detail: fmt.Sprintf("its WebSocket isn't this port's browser on 127.0.0.1 (%s…)", prefix),
		}
	}

	browser := sanitizeBrowserLabel(parsed.Browser)
	return Version{
		Browser: browser,
		Path:    "/devtools/browser/" + id,
	}, nil
}

func isBrowserID(id string) bool {
	for i := range len(id) {
		b := id[i]
		isAlphaNum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' {
			return false
		}
	}
	return true
}

func sanitizeBrowserLabel(raw string) string {
	if raw == "" {
		return "unknown"
	}
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if isCTL(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 80 {
			break
		}
	}
	return b.String()
}

// cdpCookieParam encodes one cookie for CDP Storage.setCookies with full
// Chromium 155 sourceScheme/sourcePort parity.
type cdpCookieParam struct {
	Name         string `json:"name"`
	Value        string `json:"value"`
	URL          string `json:"url,omitempty"`
	Domain       string `json:"domain,omitempty"`
	Path         string `json:"path"`
	Secure       bool   `json:"secure"`
	HTTPOnly     bool   `json:"httpOnly"`
	SourceScheme string `json:"sourceScheme"`
	SourcePort   int    `json:"sourcePort"`
	SameSite     string `json:"sameSite,omitempty"`
	Expires      *int64 `json:"expires,omitempty"`
}

func buildCDPCookieParam(meta CookieMeta, value *crypto.SecretBytes) cdpCookieParam {
	var val string
	if value != nil {
		// One of the three sanctioned exposure sites: injecting a cookie into the sink browser.
		val = string(value.Bytes())
	}
	p := cdpCookieParam{
		Name:     meta.Key.Name,
		Value:    val,
		Path:     meta.Key.Path,
		Secure:   meta.Secure,
		HTTPOnly: meta.HTTPOnly,
	}
	if meta.HostOnly {
		// Keep http:// when !secure: passing https:// with secure=false makes
		// Chromium silently force secure=true. sourceScheme/sourcePort below
		// preserve Schemeful SameSite without altering the Secure flag.
		scheme := "http"
		if meta.Secure {
			scheme = "https"
		}
		p.URL = fmt.Sprintf("%s://%s%s", scheme, meta.Key.Domain, meta.Key.Path)
	} else {
		p.Domain = "." + meta.Key.Domain
	}
	if !meta.Secure && meta.SourceScheme.Normalized() == SourceSchemeNonSecure {
		p.SourceScheme = "NonSecure"
		p.SourcePort = 80
	} else {
		p.SourceScheme = "Secure"
		p.SourcePort = 443
	}
	if ss := meta.SameSite.Normalized(); ss != SameSiteUnspecified {
		p.SameSite = ss.Label()
	}
	if value == nil {
		exp := int64(1)
		p.Expires = &exp
	} else if meta.Expires != nil {
		exp := *meta.Expires
		p.Expires = &exp
	}
	return p
}

type cdpCall struct {
	ID        uint64 `json:"id"`
	Method    string `json:"method"`
	Params    any    `json:"params"`
	SessionID string `json:"sessionId,omitempty"`
}

type cdpSetCookiesParams struct {
	Cookies []cdpCookieParam `json:"cookies"`
}

type cdpRPCError struct {
	Message string `json:"message"`
}

type cdpRPCResponse struct {
	ID     *uint64         `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *cdpRPCError    `json:"error"`
}

type cdpCookieMetaWire struct {
	Domain       string          `json:"domain"`
	Name         string          `json:"name"`
	Path         string          `json:"path"`
	PartitionKey json.RawMessage `json:"partitionKey"`
}

type cdpGetCookiesResult struct {
	Cookies []cdpCookieMetaWire `json:"cookies"`
}

type rpcRejectedError struct {
	reason string
}

func (e *rpcRejectedError) Error() string {
	return e.reason
}

func parseCDPCookieKeys(raw []cdpCookieMetaWire) map[CookieID]struct{} {
	out := make(map[CookieID]struct{}, len(raw))
	for _, c := range raw {
		if len(c.PartitionKey) > 0 && !bytes.Equal(bytes.TrimSpace(c.PartitionKey), []byte("null")) {
			continue
		}
		hostOnly := !strings.HasPrefix(c.Domain, ".")
		domain, err := NormalizeDomain(c.Domain)
		if err != nil {
			continue
		}
		out[CookieID{
			Key: CookieKey{
				Domain: domain,
				Name:   c.Name,
				Path:   c.Path,
			},
			HostOnly: hostOnly,
		}] = struct{}{}
	}
	return out
}

// CDP is an active DevTools Protocol session connected to a loopback Chromium browser target.
type CDP struct {
	ws      *WS
	nextID  uint64
	Browser string
}

// ConnectCDP connects to the Chromium DevTools endpoint on 127.0.0.1:<port>
// after checking socket ownership and validating /json/version.
func ConnectCDP(ctx context.Context, port uint16) (*CDP, error) {
	v, err := FetchVersion(ctx, port)
	if err != nil {
		return nil, err
	}
	conn, err := connectChecked(ctx, port, WSTimeout)
	if err != nil {
		return nil, err
	}
	ws, err := HandshakeWS(ctx, conn, fmt.Sprintf("127.0.0.1:%d", port), v.Path)
	if err != nil {
		closeQuietly(conn)
		return nil, &CDPError{Kind: CDPErrUnreachable, Detail: err.Error()}
	}
	return &CDP{
		ws:      ws,
		Browser: v.Browser,
	}, nil
}

// Close closes the underlying WebSocket connection.
func (c *CDP) Close() error {
	if c == nil || c.ws == nil {
		return nil
	}
	return c.ws.Close()
}

// callRPC sends one DevTools RPC call and reads past unrelated events up to MaxCDPSkipped
// within WSDeadline. Returns *rpcRejectedError on JSON-RPC error or *CDPError on transport/protocol error.
// The raw result is decoded directly into dst (if non-nil) and the WS buffer is immediately zeroed.
func (c *CDP) callRPC(ctx context.Context, method string, params any, session string, dst any) error {
	c.nextID++
	id := c.nextID

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cdpCall{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: session,
	}); err != nil {
		clear(buf.Bytes())
		return &CDPError{Kind: CDPErrProtocol, Detail: "a call couldn't be written"}
	}
	msg := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	defer clear(buf.Bytes())

	deadline := time.Now().Add(WSDeadline)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	c.ws.SetDeadline(deadline)
	defer c.ws.SetDeadline(time.Time{})

	if err := c.ws.SendText(msg); err != nil {
		return &CDPError{Kind: CDPErrUnreachable, Detail: err.Error()}
	}

	for range MaxCDPSkipped + 1 {
		raw, err := c.ws.Recv()
		if err != nil {
			return &CDPError{Kind: CDPErrUnreachable, Detail: err.Error()}
		}
		var resp cdpRPCResponse
		unmarshalErr := json.Unmarshal(raw.Bytes(), &resp)
		if unmarshalErr != nil {
			raw.Zero()
			continue
		}
		if resp.ID == nil || *resp.ID != id {
			raw.Zero()
			continue
		}
		if resp.Error != nil {
			said := resp.Error.Message
			if said == "" {
				said = "an error"
			}
			said = truncateRunes(said, 200)
			raw.Zero()
			return &rpcRejectedError{reason: said}
		}
		var decodeErr error
		if dst != nil && len(resp.Result) > 0 {
			decodeErr = json.Unmarshal(resp.Result, dst)
		}
		// Zero raw response bytes (which for Storage.getCookies contained cookie values) immediately.
		clear(resp.Result)
		raw.Zero()
		if decodeErr != nil {
			return &CDPError{Kind: CDPErrProtocol, Detail: "an unexpected DevTools answer"}
		}
		return nil
	}
	return &CDPError{
		Kind:   CDPErrProtocol,
		Detail: fmt.Sprintf("no answer among %d other messages", MaxCDPSkipped),
	}
}

func (c *CDP) call(ctx context.Context, method string, params any, session string, dst any) error {
	err := c.callRPC(ctx, method, params, session, dst)
	if err == nil {
		return nil
	}
	var rej *rpcRejectedError
	if errors.As(err, &rej) {
		return &CDPError{Kind: CDPErrProtocol, Detail: rej.reason}
	}
	return err
}

func truncateRunes(s string, maxRunes int) string {
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

// GetCookieKeys reads metadata-only keys (and host-only flags) of non-partitioned
// cookies currently in the browser's default context via Storage.getCookies.
// Cookie values are never extracted or retained and the raw response buffer is zeroed immediately.
func (c *CDP) GetCookieKeys(ctx context.Context) (map[CookieID]struct{}, error) {
	var res cdpGetCookiesResult
	if err := c.call(ctx, "Storage.getCookies", struct{}{}, "", &res); err != nil {
		return nil, err
	}
	return parseCDPCookieKeys(res.Cookies), nil
}

func (c *CDP) setParams(ctx context.Context, metas []CookieMeta, params []cdpCookieParam) ([]RejectedCookie, error) {
	var rejected []RejectedCookie
	for start := 0; start < len(params); start += CDPBatchSize {
		end := min(start+CDPBatchSize, len(params))
		chunk := params[start:end]
		chunkMetas := metas[start:end]

		err := c.callRPC(ctx, "Storage.setCookies", cdpSetCookiesParams{Cookies: chunk}, "", nil)
		if err == nil {
			continue
		}
		var rej *rpcRejectedError
		if !errors.As(err, &rej) {
			return nil, err
		}
		if len(chunk) == 1 {
			rejected = append(rejected, RejectedCookie{
				Key:      chunkMetas[0].Key,
				HostOnly: chunkMetas[0].HostOnly,
				Reason:   rej.reason,
			})
			continue
		}
		// Per-cookie fallback so one invalid cookie never poisons the rest of the batch.
		for i := range chunk {
			singleErr := c.callRPC(ctx, "Storage.setCookies", cdpSetCookiesParams{Cookies: chunk[i : i+1]}, "", nil)
			if singleErr == nil {
				continue
			}
			var singleRej *rpcRejectedError
			if errors.As(singleErr, &singleRej) {
				rejected = append(rejected, RejectedCookie{
					Key:      chunkMetas[i].Key,
					HostOnly: chunkMetas[i].HostOnly,
					Reason:   singleRej.reason,
				})
				continue
			}
			return nil, singleErr
		}
	}
	return rejected, nil
}

// SetCookies injects cookies in batches of up to 200 with per-cookie fallback on
// Chromium RPC rejection. Returns any cookies Chromium refused (metadata only).
func (c *CDP) SetCookies(ctx context.Context, cookies []*InCookie) ([]RejectedCookie, error) {
	metas := make([]CookieMeta, 0, len(cookies))
	params := make([]cdpCookieParam, 0, len(cookies))
	for _, ck := range cookies {
		if ck == nil {
			continue
		}
		metas = append(metas, ck.Meta)
		params = append(params, buildCDPCookieParam(ck.Meta, ck.Value))
	}
	return c.setParams(ctx, metas, params)
}

// DeleteCookies removes the given cookies using Network.deleteCookies in a page
// session (reusing an open page target or temporarily creating and closing about:blank),
// falling back to setting any remaining cookies expired (expires: 1) via Storage.setCookies.
func (c *CDP) DeleteCookies(ctx context.Context, keys []CookieID) error {
	if len(keys) == 0 {
		return nil
	}
	var left []CookieID
	session, createdTarget, err := c.pageSession(ctx)
	if err == nil {
		for _, id := range keys {
			domain := id.Key.Domain
			if !id.HostOnly {
				domain = "." + domain
			}
			delParams := struct {
				Name   string `json:"name"`
				Domain string `json:"domain"`
				Path   string `json:"path"`
			}{
				Name:   id.Key.Name,
				Domain: domain,
				Path:   id.Key.Path,
			}
			if delErr := c.call(ctx, "Network.deleteCookies", delParams, session, nil); delErr != nil {
				left = append(left, id)
			}
		}
		if detErr := c.call(ctx, "Target.detachFromTarget", map[string]string{"sessionId": session}, "", nil); detErr != nil {
			_ = detErr
		}
		if createdTarget != "" {
			if closeErr := c.call(ctx, "Target.closeTarget", map[string]string{"targetId": createdTarget}, "", nil); closeErr != nil {
				_ = closeErr
			}
		}
	} else {
		left = append(left, keys...)
	}

	if len(left) == 0 {
		return nil
	}

	metas := make([]CookieMeta, 0, len(left))
	params := make([]cdpCookieParam, 0, len(left))
	for _, id := range left {
		meta := CookieMeta{
			Key:          id.Key,
			HostOnly:     id.HostOnly,
			Secure:       true, // Ensures __Secure-/__Host- names are accepted for expiry removal.
			HTTPOnly:     false,
			SameSite:     SameSiteUnspecified,
			Expires:      nil,
			BoundHint:    false,
			SourceScheme: SourceSchemeSecure,
		}
		metas = append(metas, meta)
		params = append(params, buildCDPCookieParam(meta, nil))
	}
	rejected, setErr := c.setParams(ctx, metas, params)
	if setErr != nil {
		return setErr
	}
	if len(rejected) > 0 {
		return &CDPError{Kind: CDPErrProtocol, Detail: rejected[0].Reason}
	}
	return nil
}

func (c *CDP) pageSession(ctx context.Context) (sessionID, createdTarget string, err error) {
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if err = c.call(ctx, "Target.getTargets", struct{}{}, "", &targets); err != nil {
		return "", "", err
	}
	targetID := ""
	for _, t := range targets.TargetInfos {
		if t.Type == "page" && t.TargetID != "" {
			targetID = t.TargetID
			break
		}
	}
	if targetID == "" {
		var made struct {
			TargetID string `json:"targetId"`
		}
		if err = c.call(ctx, "Target.createTarget", map[string]string{"url": "about:blank"}, "", &made); err != nil {
			return "", "", err
		}
		if made.TargetID == "" {
			return "", "", &CDPError{Kind: CDPErrProtocol, Detail: "no target was made"}
		}
		targetID = made.TargetID
		createdTarget = made.TargetID
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}
	attachParams := struct {
		TargetID string `json:"targetId"`
		Flatten  bool   `json:"flatten"`
	}{
		TargetID: targetID,
		Flatten:  true,
	}
	if err = c.call(ctx, "Target.attachToTarget", attachParams, "", &attached); err != nil || attached.SessionID == "" {
		if createdTarget != "" {
			if closeErr := c.call(ctx, "Target.closeTarget", map[string]string{"targetId": createdTarget}, "", nil); closeErr != nil {
				_ = closeErr
			}
		}
		if err != nil {
			return "", "", err
		}
		return "", "", &CDPError{Kind: CDPErrProtocol, Detail: "no session"}
	}
	return attached.SessionID, createdTarget, nil
}

// BrowserOf identifies the Chromium-family browser from a /json/version Browser string.
func BrowserOf(said string) (Browser, bool) {
	s := strings.ToLower(said)
	order := [...]struct {
		needle  string
		browser Browser
	}{
		{"edg", BrowserEdge},
		{"brave", BrowserBrave},
		{"ardia", BrowserArdia},
		{"arc", BrowserArc},
		{"dia/", BrowserDia},
		{"chromium", BrowserChromium},
		{"chrome", BrowserChrome},
	}
	for _, entry := range order {
		if strings.Contains(s, entry.needle) {
			return entry.browser, true
		}
	}
	return "", false
}
