//go:build unix

package cookies

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

func mustTCPPort(t *testing.T, addr net.Addr) uint16 {
	t.Helper()
	tcpAddr, ok := addr.(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		t.Fatalf("unexpected TCP addr: %v", addr)
	}
	//nolint:gosec // G115: tcpAddr.Port is validated to be in 1..65535.
	return uint16(tcpAddr.Port)
}

func asString(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

func asMap(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m
}

func asSlice(v any) []any {
	s, ok := v.([]any)
	if !ok {
		return nil
	}
	return s
}

func asFloat(v any) float64 {
	f, ok := v.(float64)
	if !ok {
		return 0
	}
	return f
}

func readHTTPHead(t *testing.T, conn net.Conn) (string, [][2]string) {
	t.Helper()
	br := bufio.NewReader(conn)
	reqLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString reqLine: %v", err)
	}
	parts := strings.Fields(reqLine)
	path := ""
	if len(parts) >= 2 {
		path = parts[1]
	}
	var headers [][2]string
	for {
		line, lErr := br.ReadString('\n')
		if lErr != nil {
			t.Fatalf("ReadString header: %v", lErr)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok {
			headers = append(headers, [2]string{strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)})
		}
	}
	if br.Buffered() != 0 {
		t.Fatalf("client sent %d unexpected bytes past HTTP head", br.Buffered())
	}
	return path, headers
}

func upgradeTestWS(t *testing.T, conn net.Conn, headers [][2]string, lie bool) {
	t.Helper()
	key := ""
	for _, h := range headers {
		if h[0] == "sec-websocket-key" {
			key = h[1]
			break
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		t.Fatalf("bad Sec-WebSocket-Key %q: err=%v len=%d", key, err, len(decoded))
	}
	accept := AcceptKey(key)
	if lie {
		accept = AcceptKey("something else")
	}
	resp := fmt.Sprintf(
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		accept,
	)
	if err := writeAll(conn, []byte(resp)); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
}

func readClientWSFrame(conn net.Conn) (fin bool, opcode byte, payload []byte, lenByte byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(conn, h[:]); err != nil {
		return false, 0, nil, 0, err
	}
	if h[1]&0x80 == 0 {
		return false, 0, nil, 0, errors.New("client frame not masked")
	}
	lenByte = h[1] & 0x7f
	var length uint64
	switch lenByte {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(conn, b[:]); err != nil {
			return false, 0, nil, 0, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(conn, b[:]); err != nil {
			return false, 0, nil, 0, err
		}
		length = binary.BigEndian.Uint64(b[:])
	default:
		length = uint64(lenByte)
	}
	var mask [4]byte
	if _, err = io.ReadFull(conn, mask[:]); err != nil {
		return false, 0, nil, 0, err
	}
	//nolint:gosec // G115: test frame length bounded by test inputs.
	payload = make([]byte, int(length))
	if _, err = io.ReadFull(conn, payload); err != nil {
		return false, 0, nil, 0, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return h[0]&0x80 != 0, h[0] & 0x0f, payload, lenByte, nil
}

func writeServerWSFrame(conn net.Conn, fin bool, opcode byte, payload []byte) error {
	var f []byte
	b0 := opcode
	if fin {
		b0 |= 0x80
	}
	f = append(f, b0)
	n := len(payload)
	switch {
	case n < 126:
		//nolint:gosec // G115: n < 126.
		f = append(f, byte(n))
	case n <= 0xffff:
		f = append(f, 126)
		var b [2]byte
		//nolint:gosec // G115: n <= 0xffff.
		binary.BigEndian.PutUint16(b[:], uint16(n))
		f = append(f, b[:]...)
	default:
		f = append(f, 127)
		var b [8]byte
		//nolint:gosec // G115: len(payload) >= 0.
		binary.BigEndian.PutUint64(b[:], uint64(n))
		f = append(f, b[:]...)
	}
	f = append(f, payload...)
	return writeAll(conn, f)
}

func startWSServer(t *testing.T, lie bool, serve func(net.Conn)) (string, chan struct{}) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeQuietly(ln)
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer closeQuietly(conn)
		_, headers := readHTTPHead(t, conn)
		upgradeTestWS(t, conn, headers, lie)
		if !lie {
			serve(conn)
		}
	}()
	return ln.Addr().String(), done
}

func TestWSAcceptKeyAndFrameEncoding(t *testing.T) {
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("AcceptKey = %q", got)
	}
	m := [4]byte{1, 2, 3, 4}
	f1 := EncodeWSFrame(OpText, make([]byte, 125), m)
	if f1[0] != 0x81 || f1[1] != (0x80|0x7d) || len(f1) != 2+4+125 {
		t.Fatalf("short frame mismatch")
	}
	f2 := EncodeWSFrame(OpText, make([]byte, 126), m)
	if f2[1] != (0x80|0x7e) || binary.BigEndian.Uint16(f2[2:4]) != 126 {
		t.Fatalf("medium frame mismatch")
	}
	f3 := EncodeWSFrame(OpText, make([]byte, 70_000), m)
	if f3[1] != (0x80|0x7f) || binary.BigEndian.Uint64(f3[2:10]) != 70_000 || !bytes.Equal(f3[14:18], m[:]) {
		t.Fatalf("large frame mismatch")
	}
}

func TestWSHandshakeFramingFragmentsPingsAndOversize(t *testing.T) {
	ctx := context.Background()

	// Bad Sec-WebSocket-Accept rejected.
	addr, done := startWSServer(t, true, func(net.Conn) {})
	_, err := ConnectWS(ctx, addr, "127.0.0.1", "/devtools/browser/x")
	if err == nil || !strings.Contains(err.Error(), "Accept") {
		t.Fatalf("expected Accept error, got %v", err)
	}
	<-done

	// All 3 length forms masked & echoed.
	addr2, done2 := startWSServer(t, false, func(conn net.Conn) {
		for _, tc := range [][2]int{{10, 10}, {300, 126}, {70_000, 127}} {
			fin, op, p, lenByte, fErr := readClientWSFrame(conn)
			if fErr != nil || !fin || op != OpText || len(p) != tc[0] || int(lenByte) != tc[1] {
				t.Errorf("frame check failed: fin=%v op=%d len=%d lenByte=%d err=%v", fin, op, len(p), lenByte, fErr)
				return
			}
			if wErr := writeServerWSFrame(conn, true, OpText, p); wErr != nil {
				t.Errorf("echo: %v", wErr)
				return
			}
		}
	})
	ws2, err := ConnectWS(ctx, addr2, "127.0.0.1", "/devtools/browser/x")
	if err != nil {
		t.Fatalf("ConnectWS: %v", err)
	}
	for _, n := range []int{10, 300, 70_000} {
		if sendErr := ws2.SendText(bytes.Repeat([]byte{'a'}, n)); sendErr != nil {
			t.Fatalf("SendText(%d): %v", n, sendErr)
		}
		got, recvErr := ws2.Recv()
		if recvErr != nil || got.Len() != n {
			t.Fatalf("Recv(%d): len=%d err=%v", n, got.Len(), recvErr)
		}
		got.Zero()
	}
	closeQuietly(ws2)
	<-done2

	// Fragments joined with interleaved ping/pong and close handshake.
	addr3, done3 := startWSServer(t, false, func(conn net.Conn) {
		for _, frame := range []struct {
			fin bool
			op  byte
			msg string
		}{
			{false, OpText, "hel"},
			{true, OpPing, "p1"},
			{false, OpContinuation, "lo "},
			{true, OpContinuation, "world"},
		} {
			if wErr := writeServerWSFrame(conn, frame.fin, frame.op, []byte(frame.msg)); wErr != nil {
				t.Errorf("write frame: %v", wErr)
				return
			}
		}
		fin, op, p, _, fErr := readClientWSFrame(conn)
		if fErr != nil || !fin || op != OpPong || string(p) != "p1" {
			t.Errorf("expected pong p1, got fin=%v op=%d p=%q err=%v", fin, op, p, fErr)
			return
		}
		var code [2]byte
		binary.BigEndian.PutUint16(code[:], 1000)
		if wErr := writeServerWSFrame(conn, true, OpClose, code[:]); wErr != nil {
			t.Errorf("write close: %v", wErr)
			return
		}
		_, closeOp, _, _, cErr := readClientWSFrame(conn)
		if cErr != nil || closeOp != OpClose {
			t.Errorf("expected close echo, got op=%d err=%v", closeOp, cErr)
		}
	})
	ws3, err := ConnectWS(ctx, addr3, "127.0.0.1", "/p")
	if err != nil {
		t.Fatalf("ConnectWS: %v", err)
	}
	msg3, err := ws3.Recv()
	if err != nil || string(msg3.Bytes()) != "hello world" {
		t.Fatalf("Recv fragmented: %q err=%v", string(msg3.Bytes()), err)
	}
	msg3.Zero()
	if _, closeErr := ws3.Recv(); closeErr == nil {
		t.Fatal("expected error after server close")
	}
	closeQuietly(ws3)
	<-done3

	// Oversized frame (> 16 MiB) refused.
	addr4, done4 := startWSServer(t, false, func(conn net.Conn) {
		var hdr [10]byte
		hdr[0] = 0x81
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], 17<<20)
		if wErr := writeAll(conn, hdr[:]); wErr != nil {
			t.Errorf("write oversize hdr: %v", wErr)
		}
	})
	ws4, err := ConnectWS(ctx, addr4, "127.0.0.1", "/p")
	if err != nil {
		t.Fatalf("ConnectWS: %v", err)
	}
	if _, err = ws4.Recv(); err == nil || !strings.Contains(err.Error(), "too big") {
		t.Fatalf("expected oversized frame error, got %v", err)
	}
	closeQuietly(ws4)
	<-done4
}

func TestOwnerProcNetAndLsofChecks(t *testing.T) {
	tcpTable := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:2406 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 11 1 0 100 0 0 10 0
   1: 0100007F:2406 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 12 1 0 20 4 30 10 -1
   2: 0100007F:D431 0100007F:2406 01 00000000:00000000 00:00000000 00:00000000  1000        0 13 1 0 20 4 30 10 -1
   3: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 14 1 0 100 0 0 10 0
   4: 0100007F:1F90 0100007F:D432 03 00000000:00000000 00:00000000 00:00000000  1001        0 0 1 0 20 4 30 10 -1
   5: 0500A8C0:2382 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 15 1 0 100 0 0 10 0
`
	tcp6Table := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1002        0 16 1 0 100 0 0 10 0
   1: 0000000000000000FFFF00000100007F:0FA0 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 17 1 0 100 0 0 10 0
`
	all := append(ParseProcNet(tcpTable), ParseProcNet(tcp6Table)...)
	if len(all) != 8 {
		t.Fatalf("got %d sockets, want 8", len(all))
	}
	if all[0].Local.String() != "127.0.0.1:9222" || all[0].State != tcpStateListen || all[0].UID != 1000 {
		t.Fatalf("unexpected socket 0: %+v", all[0])
	}
	if all[6].Local.String() != "[::]:3000" || all[7].Local.String() != "[::ffff:127.0.0.1]:4000" {
		t.Fatalf("unexpected v6 sockets: %v %v", all[6].Local, all[7].Local)
	}

	uid, ok := EffectiveUID("Name:\tmxtp\nUid:\t1000\t1001\t1000\t1000\n")
	if !ok || uid != 1001 {
		t.Fatalf("EffectiveUID=(%d, %v), want (1001, true)", uid, ok)
	}

	c54321 := uint16(54321)
	if err := CheckSockets(all, 9222, &c54321, 1000); err != nil {
		t.Fatalf("expected own listener allowed: %v", err)
	}
	if err := CheckSockets(all, 4000, nil, 1000); err != nil {
		t.Fatalf("expected v4-mapped loopback allowed: %v", err)
	}
	c54322 := uint16(54322)
	if err := CheckSockets(all, 8080, &c54322, 1000); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("expected another user error, got %v", err)
	}
	if err := CheckSockets(all, 3000, nil, 1000); err == nil {
		t.Fatal("expected IPv6 wildcard of another user refused")
	}
	if err := CheckSockets(all, 9090, nil, 1000); err != nil {
		t.Fatalf("non-loopback listener should not block 127.0.0.1: %v", err)
	}
	c1 := uint16(1)
	if err := CheckSockets(all, 9222, &c1, 1000); err == nil || !strings.Contains(err.Error(), "couldn't tell") {
		t.Fatalf("expected couldn't tell error, got %v", err)
	}

	uids := LsofUIDs("p123\nu501\np456\nu501\n")
	if !slices.Equal(uids, []uint32{501, 501}) || CheckLsof(uids, 9222, 501) != nil {
		t.Fatalf("unexpected lsof check: %v", uids)
	}
	if CheckLsof(LsofUIDs("p9\nu502\np123\nu501\n"), 9222, 501) == nil || CheckLsof(nil, 9222, 501) == nil {
		t.Fatal("expected lsof refusal")
	}

	if runtime.GOOS == "linux" {
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer closeQuietly(ln)
		port := mustTCPPort(t, ln.Addr())
		var dialer net.Dialer
		conn, err := dialer.DialContext(context.Background(), "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer closeQuietly(conn)
		clientPort := mustTCPPort(t, conn.LocalAddr())
		if err = CheckCDPOwner(context.Background(), port, clientPort); err != nil {
			t.Fatalf("real Linux listener check failed: %v", err)
		}
	}
}

type chunkedTestReader struct {
	chunks [][]byte
}

func (r *chunkedTestReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, errors.New("would block")
	}
	c := r.chunks[0]
	r.chunks = r.chunks[1:]
	n := copy(p, c)
	return n, nil
}

func TestCDPHTTPReadAnswerAndBrowserOf(t *testing.T) {
	dec, ok := dechunkHTTP([]byte("4\r\nWiki\r\n5\r\npedia\r\n0\r\n\r\n"))
	if !ok || string(dec) != "Wikipedia" {
		t.Fatalf("dechunk = (%q, %v)", dec, ok)
	}
	if _, okBad := dechunkHTTP([]byte("zz\r\n")); okBad {
		t.Fatal("expected bad chunked body to fail")
	}

	head, body, err := readHTTPAnswer(&chunkedTestReader{chunks: [][]byte{
		[]byte("HTTP/1.1 200 OK\r\nContent-Length:"),
		[]byte("7\r\nContent-Type:application/json\r\n\r\n{\"a\""),
		[]byte(":1}"),
	}})
	if err != nil || !strings.HasPrefix(head, "http/1.1 200 ok") || string(body) != `{"a":1}` {
		t.Fatalf("readHTTPAnswer content-length: head=%q body=%q err=%v", head, body, err)
	}

	_, body2, err := readHTTPAnswer(&chunkedTestReader{chunks: [][]byte{
		[]byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nWiki\r\n0\r\n\r\n"),
	}})
	if err != nil {
		t.Fatalf("readHTTPAnswer chunked: %v", err)
	}
	if d, okD := dechunkHTTP(body2); !okD || string(d) != "Wiki" {
		t.Fatalf("dechunk body2 = (%q, %v)", d, okD)
	}

	var cdpErr *CDPError
	if _, _, err = readHTTPAnswer(&chunkedTestReader{chunks: [][]byte{[]byte("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n{}")}}); !errors.As(err, &cdpErr) || cdpErr.Kind != CDPErrUnreachable {
		t.Fatalf("expected truncated answer to fail Unreachable, got %v", err)
	}

	_, body3, err := readHTTPAnswer(bytes.NewReader([]byte("HTTP/1.1 200 OK\r\n\r\n{}")))
	if err != nil || string(body3) != "{}" {
		t.Fatalf("readHTTPAnswer EOF: %q err=%v", body3, err)
	}

	if b, okB := BrowserOf("Chrome/131.0.6778.85"); !okB || b != BrowserChrome {
		t.Fatalf("BrowserOf Chrome: %v %v", b, okB)
	}
	if b, okB := BrowserOf("HeadlessChrome/131.0"); !okB || b != BrowserChrome {
		t.Fatalf("BrowserOf HeadlessChrome: %v %v", b, okB)
	}
	if b, okB := BrowserOf("Edg/120.0"); !okB || b != BrowserEdge {
		t.Fatalf("BrowserOf Edge: %v %v", b, okB)
	}
	if _, okB := BrowserOf("Netscape/4"); okB {
		t.Fatal("BrowserOf Netscape should be false")
	}
}

func TestCDPParamsPreserveSourceSchemeAndPortWithoutForcingSecure(t *testing.T) {
	v := crypto.NewSecretBytes([]byte("not-a-real-value"))
	defer v.Zero()
	exp := int64(2_000_000_000)

	toMap := func(p cdpCookieParam) map[string]any {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("Marshal param: %v", err)
		}
		var m map[string]any
		if err = json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("Unmarshal param: %v", err)
		}
		return m
	}

	// Case 1: domain cookie with secure=false & source_scheme=Secure (.google.com SID)
	p1 := toMap(buildCDPCookieParam(CookieMeta{
		Key:          CookieKey{Domain: "google.com", Name: "SID", Path: "/"},
		HostOnly:     false,
		Secure:       false,
		SourceScheme: SourceSchemeSecure,
		Expires:      &exp,
	}, v))
	if p1["domain"] != ".google.com" || p1["url"] != nil || p1["secure"] != false || p1["sourceScheme"] != "Secure" || p1["sourcePort"] != float64(443) {
		t.Fatalf("Case 1 mismatch: %+v", p1)
	}

	// Case 2: host-only cookie with secure=false & source_scheme=Secure (must keep http:// url!)
	p2 := toMap(buildCDPCookieParam(CookieMeta{
		Key:          CookieKey{Domain: "flow.google.com", Name: "pref", Path: "/"},
		HostOnly:     true,
		Secure:       false,
		SameSite:     SameSiteLax,
		SourceScheme: SourceSchemeSecure,
	}, v))
	if p2["url"] != "http://flow.google.com/" || p2["domain"] != nil || p2["secure"] != false || p2["sourceScheme"] != "Secure" || p2["sourcePort"] != float64(443) {
		t.Fatalf("Case 2 mismatch: %+v", p2)
	}

	// Case 3: Unspecified source_scheme with secure=false defaults to Secure/443.
	p3 := toMap(buildCDPCookieParam(CookieMeta{
		Key:          CookieKey{Domain: "flow.google.com", Name: "pref", Path: "/"},
		HostOnly:     true,
		Secure:       false,
		SourceScheme: SourceSchemeUnspecified,
	}, v))
	if p3["url"] != "http://flow.google.com/" || p3["sourceScheme"] != "Secure" || p3["sourcePort"] != float64(443) {
		t.Fatalf("Case 3 mismatch: %+v", p3)
	}

	// Case 4: NonSecure with secure=false emits NonSecure/80.
	p4 := toMap(buildCDPCookieParam(CookieMeta{
		Key:          CookieKey{Domain: "flow.google.com", Name: "pref", Path: "/"},
		HostOnly:     true,
		Secure:       false,
		SourceScheme: SourceSchemeNonSecure,
	}, v))
	if p4["url"] != "http://flow.google.com/" || p4["secure"] != false || p4["sourceScheme"] != "NonSecure" || p4["sourcePort"] != float64(80) {
		t.Fatalf("Case 4 mismatch: %+v", p4)
	}

	// Case 5: secure=true always emits https:// + Secure/443 even if source_scheme were NonSecure.
	p5 := toMap(buildCDPCookieParam(CookieMeta{
		Key:          CookieKey{Domain: "flow.google.com", Name: "pref", Path: "/"},
		HostOnly:     true,
		Secure:       true,
		SourceScheme: SourceSchemeNonSecure,
	}, v))
	if p5["url"] != "https://flow.google.com/" || p5["sourceScheme"] != "Secure" || p5["sourcePort"] != float64(443) {
		t.Fatalf("Case 5 mismatch: %+v", p5)
	}

	// Deletion fallback (value == nil) emits value="" and expires=1.
	pDel := toMap(buildCDPCookieParam(CookieMeta{
		Key:      CookieKey{Domain: "example.com", Name: "sid", Path: "/"},
		HostOnly: false,
		Secure:   true,
		SameSite: SameSiteLax,
	}, nil))
	if pDel["value"] != "" || pDel["expires"] != float64(1) || pDel["domain"] != ".example.com" {
		t.Fatalf("Delete param mismatch: %+v", pDel)
	}
}

func TestCDPGetCookiesMetadataOnlySkipsPartitioned(t *testing.T) {
	payload := `{"cookies":[
		{"domain":".Google.com","name":"SID","path":"/","value":"secret-1","secure":false},
		{"domain":"flow.google.com","name":"host_sid","path":"/app","value":"secret-2","secure":true},
		{"domain":".example.com","name":"part","path":"/","value":"secret-3","partitionKey":{"topLevelSite":"https://a.example","hasCrossSiteAncestor":false}},
		{"domain":"127.0.0.1","name":"local","path":"/","value":"secret-4"}
	]}`
	var res cdpGetCookiesResult
	if err := json.Unmarshal([]byte(payload), &res); err != nil {
		t.Fatal(err)
	}
	keys := parseCDPCookieKeys(res.Cookies)
	if len(keys) != 2 {
		t.Fatalf("got %d keys, want 2: %+v", len(keys), keys)
	}
	if _, ok := keys[CookieID{Key: CookieKey{Domain: "google.com", Name: "SID", Path: "/"}, HostOnly: false}]; !ok {
		t.Fatal("missing .google.com SID")
	}
	if _, ok := keys[CookieID{Key: CookieKey{Domain: "flow.google.com", Name: "host_sid", Path: "/app"}, HostOnly: true}]; !ok {
		t.Fatal("missing flow.google.com host_sid")
	}
}

type fakeCDPBrowser struct {
	port  uint16
	mu    sync.Mutex
	calls []map[string]any
	ln    net.Listener
}

func (b *fakeCDPBrowser) getCalls() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]map[string]any, len(b.calls))
	copy(cp, b.calls)
	return cp
}

func startFakeCDPBrowser(t *testing.T, customWSURL string, openPages bool) *fakeCDPBrowser {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := mustTCPPort(t, ln.Addr())
	fb := &fakeCDPBrowser{port: port, ln: ln}
	t.Cleanup(func() { closeQuietly(ln) })

	go func() {
		var keptOpen []net.Conn
		defer func() {
			for _, c := range keptOpen {
				closeQuietly(c)
			}
		}()
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			path, headers := readHTTPHead(t, conn)
			if path == "/json/version" {
				wsURL := customWSURL
				if wsURL == "" {
					wsURL = fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/abc-123", port)
				}
				body, mErr := json.Marshal(map[string]any{
					"Browser":              "Chrome/131.0.6778.85",
					"webSocketDebuggerUrl": wsURL,
				})
				if mErr != nil {
					closeQuietly(conn)
					continue
				}
				resp := fmt.Sprintf(
					"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
					len(body), string(body),
				)
				if wErr := writeAll(conn, []byte(resp)); wErr != nil {
					closeQuietly(conn)
					continue
				}
				keptOpen = append(keptOpen, conn)
				continue
			}
			upgradeTestWS(t, conn, headers, false)
			for {
				_, op, p, _, fErr := readClientWSFrame(conn)
				if fErr != nil || op == OpClose {
					break
				}
				var msg map[string]any
				if uErr := json.Unmarshal(p, &msg); uErr != nil {
					break
				}
				fb.mu.Lock()
				fb.calls = append(fb.calls, msg)
				fb.mu.Unlock()

				// Send an unrelated event first to prove client skips events.
				if wErr := writeServerWSFrame(conn, true, OpText, []byte(`{"method":"Target.targetCreated","params":{}}`)); wErr != nil {
					break
				}

				id := msg["id"]
				method := asString(msg["method"])
				var reply map[string]any
				switch method {
				case "Target.getTargets":
					if openPages {
						reply = map[string]any{"id": id, "result": map[string]any{"targetInfos": []map[string]any{{"targetId": "PAGE1", "type": "page"}}}}
					} else {
						reply = map[string]any{"id": id, "result": map[string]any{"targetInfos": []map[string]any{{"targetId": "SW", "type": "service_worker"}}}}
					}
				case "Target.createTarget":
					reply = map[string]any{"id": id, "result": map[string]any{"targetId": "NEW1"}}
				case "Target.attachToTarget":
					reply = map[string]any{"id": id, "result": map[string]any{"sessionId": "S1"}}
				case "Network.deleteCookies":
					params := asMap(msg["params"])
					if params["name"] == "stuck" {
						reply = map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": "nope"}}
					} else {
						reply = map[string]any{"id": id, "result": map[string]any{}}
					}
				case "Storage.getCookies":
					reply = map[string]any{"id": id, "result": map[string]any{"cookies": []map[string]any{
						{"domain": ".google.com", "name": "SID", "path": "/", "value": "never-retained-1", "secure": false},
						{"domain": "flow.google.com", "name": "host_cookie", "path": "/", "value": "never-retained-2", "secure": true},
						{"domain": ".example.com", "name": "partitioned", "path": "/", "value": "never-retained-3", "partitionKey": map[string]any{"topLevelSite": "https://a.example"}},
					}}}
				case "Storage.setCookies":
					params := asMap(msg["params"])
					arr := asSlice(params["cookies"])
					poisoned := false
					for _, item := range arr {
						if m := asMap(item); m != nil && m["name"] == "poison" {
							poisoned = true
						}
					}
					if poisoned {
						reply = map[string]any{"id": id, "error": map[string]any{"code": -32602, "message": "Invalid cookie fields"}}
					} else {
						reply = map[string]any{"id": id, "result": map[string]any{}}
					}
				default:
					reply = map[string]any{"id": id, "result": map[string]any{}}
				}
				rawReply, mErr := json.Marshal(reply)
				if mErr != nil {
					break
				}
				if wErr := writeServerWSFrame(conn, true, OpText, rawReply); wErr != nil {
					break
				}
			}
			closeQuietly(conn)
		}
	}()
	return fb
}

func makeInCookie(domain, name string, hostOnly bool, value string) *InCookie {
	exp := int64(2_000_000_000)
	return NewInCookie(CookieMeta{
		Key:          CookieKey{Domain: domain, Name: name, Path: "/"},
		HostOnly:     hostOnly,
		Secure:       true,
		HTTPOnly:     true,
		SameSite:     SameSiteLax,
		Expires:      &exp,
		SourceScheme: SourceSchemeSecure,
	}, []byte(value))
}

func TestCDPCookiesSetDeletedAndPerCookieFallback(t *testing.T) {
	ctx := context.Background()
	fb := startFakeCDPBrowser(t, "", false)
	cdp, err := ConnectCDP(ctx, fb.port)
	if err != nil {
		t.Fatalf("ConnectCDP: %v", err)
	}
	if cdp.Browser != "Chrome/131.0.6778.85" {
		t.Fatalf("Browser=%q", cdp.Browser)
	}

	c1 := makeInCookie("example.com", "host", true, "set-value-not-real-1")
	c2 := makeInCookie("example.com", "dom", false, "set-value-not-real-2")
	defer c1.Zero()
	defer c2.Zero()

	if rej, setErr := cdp.SetCookies(ctx, []*InCookie{c1, c2}); setErr != nil || len(rej) != 0 {
		t.Fatalf("SetCookies: rej=%+v err=%v", rej, setErr)
	}
	if delErr := cdp.DeleteCookies(ctx, []CookieID{
		{Key: CookieKey{Domain: "example.com", Name: "gone", Path: "/"}, HostOnly: true},
		{Key: CookieKey{Domain: "example.com", Name: "stuck", Path: "/"}, HostOnly: false},
	}); delErr != nil {
		t.Fatalf("DeleteCookies: %v", delErr)
	}
	closeQuietly(cdp)

	calls := fb.getCalls()
	var methods []string
	for _, c := range calls {
		methods = append(methods, asString(c["method"]))
	}
	wantMethods := []string{
		"Storage.setCookies",
		"Target.getTargets",
		"Target.createTarget",
		"Target.attachToTarget",
		"Network.deleteCookies",
		"Network.deleteCookies",
		"Target.detachFromTarget",
		"Target.closeTarget",
		"Storage.setCookies",
	}
	if !slices.Equal(methods, wantMethods) {
		t.Fatalf("methods=%v, want %v", methods, wantMethods)
	}

	// Open page reused and NOT closed.
	fb2 := startFakeCDPBrowser(t, "", true)
	cdp2, err := ConnectCDP(ctx, fb2.port)
	if err != nil {
		t.Fatal(err)
	}
	if err = cdp2.DeleteCookies(ctx, []CookieID{{Key: CookieKey{Domain: "example.com", Name: "gone", Path: "/"}, HostOnly: true}}); err != nil {
		t.Fatal(err)
	}
	closeQuietly(cdp2)
	var methods2 []string
	for _, c := range fb2.getCalls() {
		methods2 = append(methods2, asString(c["method"]))
	}
	if !slices.Equal(methods2, []string{"Target.getTargets", "Target.attachToTarget", "Network.deleteCookies", "Target.detachFromTarget"}) {
		t.Fatalf("open page methods=%v", methods2)
	}

	// GetCookieKeys reads metadata only without partitioned cookies.
	fb3 := startFakeCDPBrowser(t, "", false)
	cdp3, err := ConnectCDP(ctx, fb3.port)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := cdp3.GetCookieKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	closeQuietly(cdp3)
	if len(keys) != 2 {
		t.Fatalf("GetCookieKeys=%+v", keys)
	}

	// Batch protocol error falls back to per-cookie calls.
	fb4 := startFakeCDPBrowser(t, "", false)
	cdp4, err := ConnectCDP(ctx, fb4.port)
	if err != nil {
		t.Fatal(err)
	}
	good1 := makeInCookie("google.com", "SID", false, "val-good-1")
	bad := makeInCookie("bad.example", "poison", true, "val-bad-secret-never-logged")
	good2 := makeInCookie("flow.google.com", "session", true, "val-good-2")
	defer good1.Zero()
	defer bad.Zero()
	defer good2.Zero()

	rejected, err := cdp4.SetCookies(ctx, []*InCookie{good1, bad, good2})
	if err != nil {
		t.Fatalf("per-cookie fallback SetCookies: %v", err)
	}
	closeQuietly(cdp4)
	if len(rejected) != 1 || rejected[0].Key.Name != "poison" || !rejected[0].HostOnly {
		t.Fatalf("unexpected rejected: %+v", rejected)
	}
	if strings.Contains(rejected[0].Reason, "val-bad-secret") {
		t.Fatal("rejection reason leaked cookie value")
	}
	if len(fb4.getCalls()) != 4 {
		t.Fatalf("expected 1 batch + 3 single retries = 4 calls, got %d", len(fb4.getCalls()))
	}
}

func TestCDPNonLoopbackAndFloodRefused(t *testing.T) {
	ctx := context.Background()
	for _, badURL := range []string{
		"ws://192.0.2.7:9222/devtools/browser/abc-123",
		"ws://localhost:9222/devtools/browser/abc-123",
		"wss://127.0.0.1:9222/devtools/browser/abc-123",
		"ws://127.0.0.1:1/devtools/browser/abc-123",
		"ws://127.0.0.1:9222/devtools/page/abc-123",
	} {
		fb := startFakeCDPBrowser(t, badURL, false)
		var cdpErr *CDPError
		if _, err := FetchVersion(ctx, fb.port); !errors.As(err, &cdpErr) || cdpErr.Kind != CDPErrRefused {
			t.Fatalf("url %q: expected CDPErrRefused, got %v", badURL, err)
		}
	}

	// Event flood aborts after MaxCDPSkipped.
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(ln)
	port := mustTCPPort(t, ln.Addr())
	go func() {
		var kept []net.Conn
		defer func() {
			for _, c := range kept {
				closeQuietly(c)
			}
		}()
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			path, headers := readHTTPHead(t, conn)
			if path == "/json/version" {
				body := fmt.Sprintf(`{"Browser":"Chrome/131.0","webSocketDebuggerUrl":"ws://127.0.0.1:%d/devtools/browser/abc-123"}`, port)
				if wErr := writeAll(conn, []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body))); wErr != nil {
					closeQuietly(conn)
					continue
				}
				kept = append(kept, conn)
				continue
			}
			upgradeTestWS(t, conn, headers, false)
			if _, _, _, _, rErr := readClientWSFrame(conn); rErr != nil {
				closeQuietly(conn)
				continue
			}
			event := []byte(`{"method":"Target.targetInfoChanged","params":{}}`)
			for writeServerWSFrame(conn, true, OpText, event) == nil {
				// flood until client disconnects
			}
			closeQuietly(conn)
		}
	}()

	cdp, err := ConnectCDP(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(cdp)
	c := makeInCookie("example.com", "a", true, "flood-value-not-real")
	defer c.Zero()
	start := time.Now()
	_, err = cdp.SetCookies(ctx, []*InCookie{c})
	var cdpErr *CDPError
	if !errors.As(err, &cdpErr) || cdpErr.Kind != CDPErrProtocol || !strings.Contains(cdpErr.Detail, "256") {
		t.Fatalf("expected 256-message protocol error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("flood took too long: %v", time.Since(start))
	}
}

func TestSinkPlanDriftVerificationAndEmptyAllowlist(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	pol := PolicyAnswer{
		Protocol:       1,
		Enabled:        true,
		Role:           RoleSink,
		Policy:         Policy{Mode: ModeAllowlist},
		HardBlockHosts: []string{"hub.example.ts.net"},
		HardBlockNames: []string{HubCookie},
	}

	sink := &SinkState{
		AppliedGen: 4,
		Injected: []InjectedCookie{
			{Key: CookieKey{Domain: "a.com", Name: "x", Path: "/"}},
			{Key: CookieKey{Domain: "a.com", Name: "y", Path: "/"}},
			{Key: CookieKey{Domain: "b.com", Name: "z", Path: "/"}},
			{Key: CookieKey{Domain: "c.com", Name: "w", Path: "/"}},
		},
	}
	ans := &SyncAnswer{
		Protocol:   1,
		Enabled:    true,
		Role:       RoleSink,
		Policy:     pol,
		Generation: 7,
		Full:       false,
		Domains:    []string{"a.com", "d.com"},
		Cookies: []*InCookie{
			makeInCookie("a.com", "x", false, "v"),
			makeInCookie("d.com", "n", false, "v"),
			makeInCookie("hub.example.ts.net", "s", false, "v"),
			makeInCookie("d.com", HubCookie, false, "v"),
		},
		Delete: []Tombstone{
			{Kind: TombstoneDomain, Domain: "b.com"},
			{Kind: TombstoneCookie, Cookie: CookieKey{Domain: "c.com", Name: "w", Path: "/"}},
		},
	}
	defer ans.Zero()

	plan := PlanSink(ans, sink, hub)
	var delNames []string
	for _, id := range plan.Delete {
		delNames = append(delNames, id.Key.Domain+"/"+id.Key.Name)
	}
	if !slices.Equal(delNames, []string{"a.com/y", "b.com/z", "c.com/w"}) {
		t.Fatalf("delete=%v", delNames)
	}
	var setNames []string
	for _, c := range plan.Set {
		setNames = append(setNames, c.Meta.Key.Domain+"/"+c.Meta.Key.Name)
	}
	if !slices.Equal(setNames, []string{"a.com/x", "d.com/n"}) {
		t.Fatalf("set=%v (hard blocks must never be injected)", setNames)
	}
	if plan.Generation != 7 {
		t.Fatalf("gen=%d, want 7", plan.Generation)
	}

	// Drift detection & loop prevention.
	now := int64(1_800_000_000)
	fut := now + 3600
	past := now - 10
	driftSink := &SinkState{
		AppliedGen: 12,
		Injected: []InjectedCookie{
			{Key: CookieKey{Domain: "google.com", Name: "SID", Path: "/"}, HostOnly: false, Expires: &fut},
			{Key: CookieKey{Domain: "flow.google.com", Name: "session", Path: "/"}, HostOnly: true, Expires: nil},
			{Key: CookieKey{Domain: "example.com", Name: "stale", Path: "/"}, HostOnly: false, Expires: &past},
			{Key: CookieKey{Domain: "google.com", Name: "__Secure-1PSIDTS", Path: "/"}, HostOnly: false, Expires: &fut, BoundHint: true},
			{Key: CookieKey{Domain: "google.com", Name: "__Secure-3PSIDTS", Path: "/"}, HostOnly: false, Expires: nil, BoundHint: false},
		},
	}
	live := map[CookieID]struct{}{
		{Key: CookieKey{Domain: "google.com", Name: "SID", Path: "/"}, HostOnly: false}:         {},
		{Key: CookieKey{Domain: "flow.google.com", Name: "session", Path: "/"}, HostOnly: true}: {},
	}
	if HasLiveJarDrift(driftSink, live, now) {
		t.Fatal("expected no drift when only expired/DBSC cookies are absent")
	}
	delete(live, CookieID{Key: CookieKey{Domain: "flow.google.com", Name: "session", Path: "/"}, HostOnly: true})
	if !HasLiveJarDrift(driftSink, live, now) {
		t.Fatal("expected drift when session cookie disappears")
	}
	if ComputeSince(true, true, false, 12) != 12 || ComputeSince(true, true, true, 12) != 0 {
		t.Fatal("ComputeSince mismatch")
	}

	// Empty allowlist skips opening a corrupt Firefox DB.
	tmp := t.TempDir()
	prof := filepath.Join(tmp, ".mozilla/firefox/abc.default-release")
	if err := os.MkdirAll(prof, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".mozilla/firefox/profiles.ini"), []byte("[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prof, "cookies.sqlite"), []byte("not a valid sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	ff := BrowserFirefox
	emptyPol := &PolicyAnswer{
		Protocol: 1, Enabled: true, Role: RoleSource, Browser: &ff,
		Policy: Policy{Mode: ModeAllowlist},
	}
	eng := NewEngine(OSLinux)
	defer eng.Zero()
	prep, hasPrep, err := PrepareSourcePush(context.Background(), tmp, hub, LocalConfig{Source: true, Browsers: []string{"firefox"}}, eng, emptyPol, 1000)
	if err != nil || hasPrep || prep != nil {
		t.Fatalf("empty allowlist must skip opening DB: prep=%v hasPrep=%v err=%v", prep, hasPrep, err)
	}
	// Adding a Keep rule forces opening the corrupt DB -> error.
	withKeep := *emptyPol
	withKeep.Policy.Version = 2
	withKeep.Policy.Rules = []Rule{{Pattern: "github.com", Verdict: VerdictKeep}}
	if _, _, err = PrepareSourcePush(context.Background(), tmp, hub, LocalConfig{Source: true, Browsers: []string{"firefox"}}, eng, &withKeep, 1000); err == nil {
		t.Fatal("expected error once Keep rule triggers DB open")
	}
}

func TestTickDetectsLiveJarDriftHealsSingleCDPConnectAndNeverLoops(t *testing.T) {
	ctx := context.Background()

	// Stateful fake CDP server tracking live jar & WS connect count.
	var jarMu sync.Mutex
	var jar []map[string]any
	wsConnects := 0

	var lc net.ListenConfig
	cdpLn, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(cdpLn)
	cdpPort := mustTCPPort(t, cdpLn.Addr())

	go func() {
		var kept []net.Conn
		defer func() {
			for _, c := range kept {
				closeQuietly(c)
			}
		}()
		for {
			conn, aErr := cdpLn.Accept()
			if aErr != nil {
				return
			}
			path, headers := readHTTPHead(t, conn)
			if path == "/json/version" {
				body := fmt.Sprintf(`{"Browser":"Chrome/155.0.0.0","webSocketDebuggerUrl":"ws://127.0.0.1:%d/devtools/browser/drift-1"}`, cdpPort)
				if wErr := writeAll(conn, []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body))); wErr != nil {
					closeQuietly(conn)
					continue
				}
				kept = append(kept, conn)
				continue
			}
			jarMu.Lock()
			wsConnects++
			jarMu.Unlock()
			upgradeTestWS(t, conn, headers, false)
			for {
				_, op, p, _, fErr := readClientWSFrame(conn)
				if fErr != nil || op == OpClose {
					break
				}
				var msg map[string]any
				if uErr := json.Unmarshal(p, &msg); uErr != nil {
					break
				}
				id := msg["id"]
				method := asString(msg["method"])
				var reply map[string]any
				switch method {
				case "Storage.getCookies":
					jarMu.Lock()
					cp := make([]map[string]any, len(jar))
					copy(cp, jar)
					jarMu.Unlock()
					reply = map[string]any{"id": id, "result": map[string]any{"cookies": cp}}
				case "Storage.setCookies":
					params := asMap(msg["params"])
					arr := asSlice(params["cookies"])
					jarMu.Lock()
					for _, item := range arr {
						c := asMap(item)
						name := asString(c["name"])
						if name == "dropme" {
							continue
						}
						domain := asString(c["domain"])
						if domain == "" {
							u := asString(c["url"])
							_, after, _ := strings.Cut(u, "://")
							domain, _, _ = strings.Cut(after, "/")
						}
						cpath := asString(c["path"])
						if cpath == "" {
							cpath = "/"
						}
						jar = slices.DeleteFunc(jar, func(ex map[string]any) bool {
							return ex["domain"] == domain && ex["name"] == name && ex["path"] == cpath
						})
						jar = append(jar, map[string]any{
							"domain": domain, "name": name, "path": cpath,
							"value": c["value"], "secure": c["secure"],
						})
					}
					jarMu.Unlock()
					reply = map[string]any{"id": id, "result": map[string]any{}}
				default:
					reply = map[string]any{"id": id, "result": map[string]any{}}
				}
				rawReply, mErr := json.Marshal(reply)
				if mErr != nil {
					break
				}
				if wErr := writeServerWSFrame(conn, true, OpText, rawReply); wErr != nil {
					break
				}
			}
			closeQuietly(conn)
		}
	}()

	// Fake Hub HTTP server tracking `since` values.
	var sinceMu sync.Mutex
	var seenSinces []uint64
	policyJSON := map[string]any{
		"protocol": 1, "enabled": true, "role": "sink", "browser": nil,
		"policy":           map[string]any{"mode": "allowlist", "rules": []any{}, "revoked": []any{}, "version": 1},
		"hard_block_hosts": []string{"hub.example.ts.net"},
		"hard_block_names": []string{HubCookie},
	}
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/cookies/policy" {
			if eErr := json.NewEncoder(w).Encode(policyJSON); eErr != nil {
				t.Errorf("encode policy: %v", eErr)
			}
			return
		}
		var req map[string]any
		if dErr := json.NewDecoder(r.Body).Decode(&req); dErr != nil {
			t.Errorf("decode sync req: %v", dErr)
			return
		}
		since := uint64(asFloat(req["since"]))
		sinceMu.Lock()
		seenSinces = append(seenSinces, since)
		sinceMu.Unlock()
		if since == 0 {
			if eErr := json.NewEncoder(w).Encode(map[string]any{
				"protocol": 1, "enabled": true, "role": "sink", "browser": nil,
				"policy": policyJSON, "generation": 5, "full": true,
				"domains": []string{"google.com", "flow.google.com"},
				"cookies": []map[string]any{
					{"domain": "google.com", "name": "SID", "path": "/", "host_only": false,
						"secure": false, "http_only": false, "same_site": "unspecified",
						"expires": 4_000_000_000, "bound_hint": false, "source_scheme": "secure",
						"value": "secret-sid-never-in-problem"},
					{"domain": "flow.google.com", "name": "session", "path": "/", "host_only": true,
						"secure": true, "http_only": true, "same_site": "lax",
						"expires": nil, "bound_hint": false, "source_scheme": "secure",
						"value": "secret-flow-never-in-problem"},
					{"domain": "flow.google.com", "name": "dropme", "path": "/", "host_only": true,
						"secure": true, "http_only": true, "same_site": "lax",
						"expires": nil, "bound_hint": false, "source_scheme": "secure",
						"value": "secret-dropme-never-in-problem"},
				},
				"delete": []any{},
			}); eErr != nil {
				t.Errorf("encode full answer: %v", eErr)
			}
			return
		}
		if eErr := json.NewEncoder(w).Encode(map[string]any{
			"protocol": 1, "enabled": true, "role": "sink", "browser": nil,
			"policy": policyJSON, "generation": 5, "full": false,
			"domains": []string{}, "cookies": []any{}, "delete": []any{},
		}); eErr != nil {
			t.Errorf("encode delta answer: %v", eErr)
		}
	}))
	defer hubSrv.Close()

	tmp := t.TempDir()
	cfg := SyncConfig{
		Home:      tmp,
		StatePath: filepath.Join(tmp, "cookies.json"),
		HubURL:    hubSrv.URL,
		Token:     "tok",
		Local:     LocalConfig{CDPPort: cdpPort},
	}
	transport := &HTTPHubTransport{Client: hubSrv.Client()}
	engine := NewEngine(CurrentOS())
	defer engine.Zero()

	// Tick 1: initial full sync.
	t1 := Tick(ctx, cfg, transport, engine)
	if !slices.Equal(t1.Lines, []string{"Cookies: injected 2 into Chrome/155.0.0.0, removed 0."}) {
		t.Fatalf("t1 lines=%v", t1.Lines)
	}
	if len(t1.Problems) != 1 || !strings.Contains(t1.Problems[0], "flow.google.com/dropme") || strings.Contains(t1.Problems[0], "secret-") {
		t.Fatalf("t1 problems=%v", t1.Problems)
	}
	st1 := LoadSinkState(cfg.StatePath)
	if st1.AppliedGen != 5 || len(st1.Injected) != 2 {
		t.Fatalf("st1=%+v", st1)
	}
	jarMu.Lock()
	c1 := wsConnects
	jarMu.Unlock()
	if c1 != 1 {
		t.Fatalf("expected 1 CDP connect after tick 1, got %d", c1)
	}

	// Tick 2: no drift -> since=5 (no infinite loop despite dropme missing).
	t2 := Tick(ctx, cfg, transport, engine)
	if len(t2.Lines) != 0 || len(t2.Problems) != 0 {
		t.Fatalf("t2 unexpected: %+v", t2)
	}
	sinceMu.Lock()
	s2 := slices.Clone(seenSinces)
	sinceMu.Unlock()
	if !slices.Equal(s2, []uint64{0, 5}) {
		t.Fatalf("sinces after tick 2: %v", s2)
	}

	// Tick 3: wipe flow.google.com/session from live jar -> drift triggers since=0 & single CDP connect!
	jarMu.Lock()
	jar = slices.DeleteFunc(jar, func(c map[string]any) bool { return c["name"] == "session" })
	jarMu.Unlock()

	t3 := Tick(ctx, cfg, transport, engine)
	if !slices.Equal(t3.Lines, []string{"Cookies: injected 2 into Chrome/155.0.0.0, removed 0."}) {
		t.Fatalf("t3 lines=%v", t3.Lines)
	}
	sinceMu.Lock()
	s3 := slices.Clone(seenSinces)
	sinceMu.Unlock()
	if !slices.Equal(s3, []uint64{0, 5, 0}) {
		t.Fatalf("sinces after drift tick 3: %v", s3)
	}
	jarMu.Lock()
	c3 := wsConnects
	healed := false
	for _, item := range jar {
		if item["name"] == "session" && item["domain"] == "flow.google.com" {
			healed = true
		}
	}
	jarMu.Unlock()
	if c3 != 3 || !healed {
		t.Fatalf("drift heal check failed: wsConnects=%d healed=%v", c3, healed)
	}

	// Tick 4: TickForce always sends since=0 even with zero drift.
	t4 := TickForce(ctx, cfg, transport, engine, true)
	if !slices.Equal(t4.Lines, []string{"Cookies: injected 2 into Chrome/155.0.0.0, removed 0."}) {
		t.Fatalf("t4 lines=%v", t4.Lines)
	}
	sinceMu.Lock()
	s4 := slices.Clone(seenSinces)
	sinceMu.Unlock()
	if !slices.Equal(s4, []uint64{0, 5, 0, 0}) {
		t.Fatalf("sinces after force tick 4: %v", s4)
	}
}

func TestRealHeadlessChromium155SourceSchemeAndLiveJar(t *testing.T) {
	const chromiumBin = "/usr/bin/chromium"
	if _, err := os.Stat(chromiumBin); err != nil {
		t.Skipf("%s not present on host: %v", chromiumBin, err)
	}

	ctx := context.Background()
	profileDir := t.TempDir()
	var lc net.ListenConfig
	probe, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate ephemeral port: %v", err)
	}
	port := mustTCPPort(t, probe.Addr())
	closeQuietly(probe)

	cmdCtx, cancelCmd := context.WithCancel(ctx)
	//nolint:gosec // G204: launching host /usr/bin/chromium against isolated t.TempDir() profile for real CDP verification.
	cmd := exec.CommandContext(
		cmdCtx,
		chromiumBin,
		"--headless=new",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-gpu",
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		fmt.Sprintf("--user-data-dir=%s", profileDir),
		"about:blank",
	)
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if startErr := cmd.Start(); startErr != nil {
		cancelCmd()
		t.Fatalf("spawn %s: %v", chromiumBin, startErr)
	}
	t.Cleanup(func() {
		cancelCmd()
		if cmd.Process != nil {
			if killErr := cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
		}
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	})

	deadline := time.Now().Add(15 * time.Second)
	var ver Version
	for {
		v, vErr := FetchVersion(ctx, port)
		if vErr == nil {
			ver = v
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("chromium CDP never became ready on port %d: %v", port, vErr)
		}
		time.Sleep(100 * time.Millisecond)
	}

	future := int64(2_100_000_000)
	samples := []*InCookie{
		NewInCookie(CookieMeta{
			Key:      CookieKey{Domain: "google.com", Name: "SID", Path: "/"},
			HostOnly: false, Secure: false, HTTPOnly: false, SameSite: SameSiteUnspecified,
			Expires: &future, SourceScheme: SourceSchemeSecure,
		}, []byte("test-sid-val")),
		NewInCookie(CookieMeta{
			Key:      CookieKey{Domain: "google.com", Name: "HSID", Path: "/"},
			HostOnly: false, Secure: false, HTTPOnly: true, SameSite: SameSiteUnspecified,
			Expires: &future, SourceScheme: SourceSchemeSecure,
		}, []byte("test-hsid-val")),
		NewInCookie(CookieMeta{
			Key:      CookieKey{Domain: "flow.google.com", Name: "host_pref", Path: "/"},
			HostOnly: true, Secure: false, HTTPOnly: false, SameSite: SameSiteLax,
			Expires: nil, SourceScheme: SourceSchemeSecure,
		}, []byte("test-flow-pref")),
		NewInCookie(CookieMeta{
			Key:      CookieKey{Domain: "flow.google.com", Name: "host_sess", Path: "/"},
			HostOnly: true, Secure: true, HTTPOnly: true, SameSite: SameSiteLax,
			Expires: &future, SourceScheme: SourceSchemeSecure,
		}, []byte("test-flow-sess")),
		NewInCookie(CookieMeta{
			Key:      CookieKey{Domain: "plain.example", Name: "http_id", Path: "/"},
			HostOnly: true, Secure: false, HTTPOnly: false, SameSite: SameSiteLax,
			Expires: &future, SourceScheme: SourceSchemeNonSecure,
		}, []byte("test-http-val")),
	}
	for _, s := range samples {
		defer s.Zero()
	}

	cdp, err := ConnectCDP(ctx, port)
	if err != nil {
		t.Fatalf("ConnectCDP: %v", err)
	}
	rejected, err := cdp.SetCookies(ctx, samples)
	if err != nil {
		closeQuietly(cdp)
		t.Fatalf("SetCookies: %v", err)
	}
	if len(rejected) != 0 {
		closeQuietly(cdp)
		t.Fatalf("unexpected rejected cookies: %+v", rejected)
	}

	keys, err := cdp.GetCookieKeys(ctx)
	if err != nil {
		closeQuietly(cdp)
		t.Fatalf("GetCookieKeys: %v", err)
	}
	for _, want := range []struct {
		domain   string
		name     string
		hostOnly bool
	}{
		{"google.com", "SID", false},
		{"google.com", "HSID", false},
		{"flow.google.com", "host_pref", true},
		{"flow.google.com", "host_sess", true},
		{"plain.example", "http_id", true},
	} {
		id := CookieID{Key: CookieKey{Domain: want.domain, Name: want.name, Path: "/"}, HostOnly: want.hostOnly}
		if _, ok := keys[id]; !ok {
			closeQuietly(cdp)
			t.Fatalf("missing cookie %+v in GetCookieKeys: %+v", id, keys)
		}
	}
	closeQuietly(cdp)

	// Inspect raw Storage.getCookies attributes directly to verify sourceScheme/sourcePort/secure.
	ws, err := ConnectWS(ctx, fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("127.0.0.1:%d", port), ver.Path)
	if err != nil {
		t.Fatalf("ConnectWS raw check: %v", err)
	}
	defer closeQuietly(ws)
	if sendErr := ws.SendText([]byte(`{"id":1,"method":"Storage.getCookies","params":{}}`)); sendErr != nil {
		t.Fatalf("SendText: %v", sendErr)
	}
	var rawCookies []map[string]any
	for {
		msg, rErr := ws.Recv()
		if rErr != nil {
			t.Fatalf("Recv raw: %v", rErr)
		}
		var parsed struct {
			ID     uint64 `json:"id"`
			Result struct {
				Cookies []map[string]any `json:"cookies"`
			} `json:"result"`
		}
		if uErr := json.Unmarshal(msg.Bytes(), &parsed); uErr != nil {
			msg.Zero()
			t.Fatalf("unmarshal raw Storage.getCookies: %v", uErr)
		}
		msg.Zero()
		if parsed.ID == 1 {
			rawCookies = parsed.Result.Cookies
			break
		}
	}

	for _, want := range []struct {
		domain       string
		name         string
		secure       bool
		sourceScheme string
		sourcePort   float64
	}{
		{".google.com", "SID", false, "Secure", 443},
		{".google.com", "HSID", false, "Secure", 443},
		{"flow.google.com", "host_pref", false, "Secure", 443},
		{"flow.google.com", "host_sess", true, "Secure", 443},
		{"plain.example", "http_id", false, "NonSecure", 80},
	} {
		var found map[string]any
		for _, c := range rawCookies {
			if c["domain"] == want.domain && c["name"] == want.name {
				found = c
				break
			}
		}
		if found == nil {
			t.Fatalf("raw Storage.getCookies missing %s/%s", want.domain, want.name)
		}
		if found["secure"] != want.secure || found["sourceScheme"] != want.sourceScheme || found["sourcePort"] != want.sourcePort {
			t.Fatalf("%s/%s: got secure=%v sourceScheme=%v sourcePort=%v, want secure=%v sourceScheme=%s sourcePort=%.0f",
				want.domain, want.name, found["secure"], found["sourceScheme"], found["sourcePort"],
				want.secure, want.sourceScheme, want.sourcePort)
		}
	}

	// Verify DeleteCookies cleanly removes a cookie from the real live jar.
	cdpDel, err := ConnectCDP(ctx, port)
	if err != nil {
		t.Fatalf("ConnectCDP delete: %v", err)
	}
	defer closeQuietly(cdpDel)
	delTarget := CookieID{Key: CookieKey{Domain: "plain.example", Name: "http_id", Path: "/"}, HostOnly: true}
	if delErr := cdpDel.DeleteCookies(ctx, []CookieID{delTarget}); delErr != nil {
		t.Fatalf("DeleteCookies: %v", delErr)
	}
	afterKeys, err := cdpDel.GetCookieKeys(ctx)
	if err != nil {
		t.Fatalf("GetCookieKeys after delete: %v", err)
	}
	if _, stillThere := afterKeys[delTarget]; stillThere {
		t.Fatal("deleted cookie plain.example/http_id is still present in live jar")
	}

	t.Logf("Headless %s verified: .google.com SID/HSID (secure=false, sourceScheme=Secure, sourcePort=443), flow.google.com host-only cookies, plain.example (NonSecure/80), GetCookieKeys readback, and DeleteCookies removal.", ver.Browser)
}

func TestWireCodecAndRedaction(t *testing.T) {
	ck, ok := NewCookie(CookieMeta{
		Key:          CookieKey{Domain: "github.com", Name: "sid", Path: "/"},
		HostOnly:     false,
		Secure:       true,
		HTTPOnly:     true,
		SameSite:     SameSiteLax,
		SourceScheme: SourceSchemeSecure,
	}, []byte("super-secret-wire-value"))
	if !ok {
		t.Fatal("NewCookie failed")
	}
	defer ck.Zero()

	// Redaction check: none of String/GoString leak cookie values.
	if strings.Contains(ck.String(), "super-secret") || strings.Contains(ck.GoString(), "super-secret") {
		t.Fatal("Cookie String/GoString leaked value")
	}
	if _, okBad := NewCookie(ck.Meta, []byte{0xff, 0xfe}); okBad {
		t.Fatal("NewCookie must reject non-UTF-8 bytes")
	}

	// HasPush: false omits "cookies".
	reqNoPush := &SyncRequest{Protocol: Protocol, Consent: Consent{Source: true}}
	rawNoPush, err := reqNoPush.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON no push: %v", err)
	}
	if strings.Contains(string(rawNoPush.Bytes()), `"cookies"`) {
		t.Fatalf("HasPush=false must omit cookies: %s", string(rawNoPush.Bytes()))
	}
	rawNoPush.Zero()

	// HasPush: true with empty slice emits "cookies":[].
	reqEmpty := &SyncRequest{Protocol: Protocol, HasPush: true}
	rawEmpty, err := reqEmpty.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON empty push: %v", err)
	}
	if !strings.Contains(string(rawEmpty.Bytes()), `"cookies":[]`) {
		t.Fatalf("HasPush=true empty must emit cookies:[]: %s", string(rawEmpty.Bytes()))
	}
	rawEmpty.Zero()

	// HasPush: true with cookie emits flattened CookieMeta + value and redacts SyncRequest.String().
	reqPush := &SyncRequest{Protocol: Protocol, HasPush: true, Cookies: []*Cookie{ck}}
	if strings.Contains(reqPush.String(), "super-secret") {
		t.Fatal("SyncRequest.String() leaked value")
	}
	rawPush, err := reqPush.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON push: %v", err)
	}
	if !strings.Contains(string(rawPush.Bytes()), `"super-secret-wire-value"`) || !strings.Contains(string(rawPush.Bytes()), `"source_scheme":"secure"`) {
		t.Fatalf("ToJSON push missing expected fields")
	}
	rawPush.Zero()

	// ParseSyncAnswer never leaks raw cookie values on parse error.
	if _, err = ParseSyncAnswer([]byte(`{"value":"secret-never-echoed"`)); err == nil || strings.Contains(err.Error(), "secret-never-echoed") {
		t.Fatalf("ParseSyncAnswer leaked raw text or unexpectedly succeeded: %v", err)
	}
}

func TestCDPDrippingAnswerGivesUpAtDeadline(t *testing.T) {
	ctx := context.Background()
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(ln)
	port := mustTCPPort(t, ln.Addr())

	stopDrip := make(chan struct{})
	t.Cleanup(func() { close(stopDrip) })

	go func() {
		var kept []net.Conn
		defer func() {
			for _, c := range kept {
				closeQuietly(c)
			}
		}()
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			path, headers := readHTTPHead(t, conn)
			if path == "/json/version" {
				body := fmt.Sprintf(`{"Browser":"Chrome/155.0","webSocketDebuggerUrl":"ws://127.0.0.1:%d/devtools/browser/drip-1"}`, port)
				if wErr := writeAll(conn, []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body))); wErr != nil {
					closeQuietly(conn)
					continue
				}
				kept = append(kept, conn)
				continue
			}
			upgradeTestWS(t, conn, headers, false)
			if _, _, _, _, rErr := readClientWSFrame(conn); rErr != nil {
				closeQuietly(conn)
				continue
			}
			// Drip a 100-byte frame header then 1 byte every 200ms so each individual read
			// succeeds well under WSTimeout, proving the overall call deadline stops it.
			if wErr := writeAll(conn, []byte{0x81, 100}); wErr != nil {
				closeQuietly(conn)
				continue
			}
			go func(c net.Conn) {
				defer closeQuietly(c)
				ticker := time.NewTicker(200 * time.Millisecond)
				defer ticker.Stop()
				for range 100 {
					select {
					case <-stopDrip:
						return
					case <-ticker.C:
						if wErr := writeAll(c, []byte(" ")); wErr != nil {
							return
						}
					}
				}
			}(conn)
		}
	}()

	cdp, err := ConnectCDP(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(cdp)

	callCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	c := makeInCookie("example.com", "a", true, "drip-value-not-real")
	defer c.Zero()
	start := time.Now()
	_, err = cdp.SetCookies(callCtx, []*InCookie{c})
	elapsed := time.Since(start)
	var cdpErr *CDPError
	if !errors.As(err, &cdpErr) || cdpErr.Kind != CDPErrUnreachable {
		t.Fatalf("expected CDPErrUnreachable at deadline, got %v", err)
	}
	if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("dripping deadline elapsed=%v, expected ~1.2s", elapsed)
	}
}

func TestAllowlistNeverReadsOrReportsNonAllowlistedDomains(t *testing.T) {
	tmp := t.TempDir()
	prof := filepath.Join(tmp, ".mozilla/firefox/abc.default-release")
	if err := os.MkdirAll(prof, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".mozilla/firefox/profiles.ini"), []byte("[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(prof, "cookies.sqlite")
	sql := `
CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, isSecure INTEGER, isHttpOnly INTEGER, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0);
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('gh', 'gh-val', '.github.com', '/', 4000000000, 1, 1, 1, 1);
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('bank', 'bank-val', '.private-bank.example', '/', 4000000000, 1, 1, 1, 1);
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('hub', 'hub-val', 'hub.example.ts.net', '/', 4000000000, 1, 1, 1, 1);`
	runSQLite3(t, dbPath, sql)

	ff := BrowserFirefox
	pol := &PolicyAnswer{
		Protocol: 1,
		Enabled:  true,
		Role:     RoleSource,
		Browser:  &ff,
		Policy: Policy{
			Mode:    ModeAllowlist,
			Rules:   []Rule{{Pattern: "github.com", Verdict: VerdictKeep}},
			Version: 1,
		},
		HardBlockHosts: []string{"hub.example.ts.net"},
		HardBlockNames: []string{HubCookie},
	}
	eng := NewEngine(OSLinux)
	defer eng.Zero()

	prep, hasPrep, err := PrepareSourcePush(context.Background(), tmp, "https://hub.example.ts.net:7443", LocalConfig{Source: true, Browsers: []string{"firefox"}}, eng, pol, 1000)
	if err != nil || !hasPrep || prep == nil {
		t.Fatalf("PrepareSourcePush: prep=%v hasPrep=%v err=%v", prep, hasPrep, err)
	}
	defer prep.Zero()

	if len(prep.Seen) != 1 || prep.Seen[0].Domain != "github.com" {
		t.Fatalf("seen=%+v, want only github.com", prep.Seen)
	}
	if len(prep.Cookies) != 1 || prep.Cookies[0].Meta.Key.Domain != "github.com" {
		t.Fatalf("cookies=%+v, want only github.com", prep.Cookies)
	}
}

func TestPostInjectionVerificationExcludesAbsentCookiesAndPreventsLoop(t *testing.T) {
	now := int64(1_800_000_000)
	fut := now + 3600
	past := now - 60

	ans := &SyncAnswer{
		Protocol:   1,
		Enabled:    true,
		Role:       RoleSink,
		Policy:     PolicyAnswer{Protocol: 1, Enabled: true, Role: RoleSink},
		Generation: 15,
		Full:       true,
		Domains:    []string{"google.com", "flow.google.com"},
		Cookies: []*InCookie{
			NewInCookie(CookieMeta{
				Key:      CookieKey{Domain: "google.com", Name: "SID", Path: "/"},
				HostOnly: false, Secure: false, Expires: &fut, SourceScheme: SourceSchemeSecure,
			}, []byte("sid-not-real")),
			NewInCookie(CookieMeta{
				Key:      CookieKey{Domain: "google.com", Name: "__Secure-1PSIDTS", Path: "/"},
				HostOnly: false, Secure: true, HTTPOnly: true, SameSite: SameSiteLax, Expires: &fut, BoundHint: true,
			}, []byte("dbsc-not-real")),
			NewInCookie(CookieMeta{
				Key:      CookieKey{Domain: "google.com", Name: "OLD", Path: "/"},
				HostOnly: false, Secure: true, HTTPOnly: true, SameSite: SameSiteLax, Expires: &past,
			}, []byte("expired-not-real")),
			NewInCookie(CookieMeta{
				Key:      CookieKey{Domain: "flow.google.com", Name: "dropped_by_chrome", Path: "/"},
				HostOnly: true, Secure: true, HTTPOnly: true, SameSite: SameSiteLax,
			}, []byte("dropped-not-real")),
		},
	}
	defer ans.Zero()

	plan := PlanSink(ans, &SinkState{}, "https://hub.example.ts.net:7443")
	if len(plan.Set) != 4 {
		t.Fatalf("plan.Set=%d, want 4", len(plan.Set))
	}

	live := map[CookieID]struct{}{
		{Key: CookieKey{Domain: "google.com", Name: "SID", Path: "/"}, HostOnly: false}: {},
	}
	verified := VerifyInjection(plan.Injected, plan.Set, nil, live, now)
	if verified.Landed != 1 || len(verified.Injected) != 1 || verified.Injected[0].Key.Name != "SID" {
		t.Fatalf("unexpected verified: %+v", verified)
	}
	if len(verified.Missing) != 1 || verified.Missing[0].Domain != "flow.google.com" || verified.Missing[0].Name != "dropped_by_chrome" {
		t.Fatalf("unexpected missing: %+v", verified.Missing)
	}

	nextSink := &SinkState{
		AppliedGen: plan.Generation,
		Injected:   verified.Injected,
		InjectedAt: &now,
	}
	if HasLiveJarDrift(nextSink, live, now) {
		t.Fatal("persistently dropped cookie excluded from sink.Injected must not trigger drift loop")
	}

	// IPv6 hub host and session cookie are always hard-blocked even if hub omits them.
	hosts, names := HardLists(&PolicyAnswer{}, "http://[fd7a::1]:7443")
	if !slices.Equal(hosts, []string{"fd7a::1"}) || !slices.Equal(names, []string{HubCookie}) {
		t.Fatalf("HardLists IPv6: hosts=%v names=%v", hosts, names)
	}
}
