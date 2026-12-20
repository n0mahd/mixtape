//go:build unix

package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
)

func closeBestEffort(c io.Closer) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}

func mustWriteString(w io.Writer, s string) {
	if _, err := io.WriteString(w, s); err != nil {
		_ = err
	}
}

func rawUnmaskedWSFrame(fin bool, opcode byte, payload []byte) []byte {
	var out []byte
	first := opcode & 0x0f
	if fin {
		first |= 0x80
	}
	out = append(out, first)
	n := len(payload)
	switch {
	case n < 126:
		out = append(out, byte(n)) // #nosec G115 -- n < 126
	case n <= 65535:
		out = append(out, 0x7e)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n)) // #nosec G115 -- n <= 65535
		out = append(out, ext[:]...)
	default:
		out = append(out, 0x7f)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n)) // #nosec G115 -- n >= 0
		out = append(out, ext[:]...)
	}
	return append(out, payload...)
}

func TestRFC6455AcceptKeyAndValidationHelpers(t *testing.T) {
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("AcceptKey = %q, want s3pPLMBiTxaQ9kYGzzhZRbK+xOo=", got)
	}

	for _, ok := range []string{"a", "alice", "my-hub-1", "a1b2c3"} {
		if !IsValidSubdomain(ok) {
			t.Fatalf("IsValidSubdomain(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{
		"", "-alice", "alice-", "Alice", "a.b", "a_b", "www", "relay", "admin", strings.Repeat("a", 64),
	} {
		if IsValidSubdomain(bad) {
			t.Fatalf("IsValidSubdomain(%q) = true, want false", bad)
		}
	}

	for _, eph := range []string{"random-words.trycloudflare.com", "abc123.ngrok-free.app", "xyz.loca.lt"} {
		if !IsEphemeralTunnelHost(eph) {
			t.Fatalf("IsEphemeralTunnelHost(%q) = false, want true", eph)
		}
	}
	for _, stable := range []string{"hub.example.com", "alice.hub.mixtapeai.dev", "localhost"} {
		if IsEphemeralTunnelHost(stable) {
			t.Fatalf("IsEphemeralTunnelHost(%q) = true, want false", stable)
		}
	}

	raw := []HeaderPair{
		{"host", "alice.hub.example.com"},
		{"connection", "keep-alive, X-Custom-Hop"},
		{"x-custom-hop", "drop-me"},
		{"proxy-connection", "keep-alive"},
		{"tailscale-user-login", "owner@github"},
		{"tailscale-user-name", "Owner"},
		{"x-forwarded-user", "owner"},
		{"cookie", "__Host-mixtape=abc"},
	}
	reqFiltered := FilterRequestHeaders(raw)
	if len(reqFiltered) != 2 || reqFiltered[0][0] != "host" || reqFiltered[1][0] != "cookie" {
		t.Fatalf("FilterRequestHeaders = %+v", reqFiltered)
	}
	respFiltered := FilterResponseHeaders(raw)
	for _, h := range respFiltered {
		if h[0] == "connection" || h[0] == "x-custom-hop" || h[0] == "proxy-connection" {
			t.Fatalf("FilterResponseHeaders leaked %q", h[0])
		}
	}
}

func TestTunnelFrameRoundTripAndLimits(t *testing.T) {
	frames := []TunnelFrame{
		{
			Tag: TagReqHead,
			ID:  7,
			ReqHead: &ReqHead{
				Method:  "POST",
				URI:     "/api/events?x=1&y=2",
				Headers: []HeaderPair{{"host", "alice.hub.example.com"}},
			},
		},
		{Tag: TagReqBody, ID: 7, Data: []byte("hello")},
		{Tag: TagReqEnd, ID: 7},
		{
			Tag: TagResHead,
			ID:  7,
			ResHead: &ResHead{
				Status: 200,
				Headers: []HeaderPair{
					{"set-cookie", "a=1"},
					{"set-cookie", "b=2"},
				},
			},
		},
		{Tag: TagResBody, ID: 7, Data: []byte("event: update\ndata: 1\n\n")},
		{Tag: TagResEnd, ID: 7},
		{Tag: TagRst, ID: 7, Reason: "client closed"},
	}
	for _, f := range frames {
		raw, err := f.Encode()
		if err != nil {
			t.Fatalf("Encode(%+v): %v", f, err)
		}
		if f.Tag == TagReqHead && !bytes.Contains(raw, []byte("x=1&y=2")) {
			t.Fatalf("ReqHead escaped '&': %s", string(raw[5:]))
		}
		dec, err := DecodeTunnelFrame(raw)
		if err != nil {
			t.Fatalf("DecodeTunnelFrame: %v", err)
		}
		if dec.Tag != f.Tag || dec.ID != f.ID || dec.Reason != f.Reason || !bytes.Equal(dec.Data, f.Data) {
			t.Fatalf("roundtrip mismatch: got %+v want %+v", dec, f)
		}
	}

	if _, err := DecodeTunnelFrame([]byte{1, 2, 3}); !errors.Is(err, ErrFrameTruncated) {
		t.Fatalf("truncated err = %v, want ErrFrameTruncated", err)
	}
	if _, err := DecodeTunnelFrame([]byte{99, 0, 0, 0, 1}); !errors.Is(err, ErrFrameInvalid) {
		t.Fatalf("unknown tag err = %v, want ErrFrameInvalid", err)
	}
	bigHead := TunnelFrame{
		Tag: TagReqHead,
		ID:  1,
		ReqHead: &ReqHead{
			Method:  "GET",
			URI:     "/" + strings.Repeat("a", MaxHeadBytes),
			Headers: []HeaderPair{},
		},
	}
	if _, err := bigHead.Encode(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized ReqHead Encode err = %v, want ErrFrameTooLarge", err)
	}
}

func TestWSReaderWriterRoundTripFragmentationAndRejection(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() {
		closeBestEffort(c1)
		closeBestEffort(c2)
	}()
	cr, cw := NewWSReader(c1, true), NewWSWriter(c1, true)
	sr, sw := NewWSReader(c2, false), NewWSWriter(c2, false)

	go func() {
		if err := cw.WriteBinary([]byte("from-client")); err != nil {
			t.Errorf("WriteBinary client: %v", err)
		}
		if err := cw.WritePong([]byte("hi")); err != nil {
			t.Errorf("WritePong client: %v", err)
		}
		if err := cw.WriteClose(); err != nil {
			t.Errorf("WriteClose client: %v", err)
		}
	}()

	ev1, err := sr.NextEvent()
	if err != nil || ev1.Kind != WSEventBinary || string(ev1.Payload) != "from-client" {
		t.Fatalf("server read binary = (%+v, %v)", ev1, err)
	}
	go func() {
		if wErr := sw.WriteBinary([]byte("from-server")); wErr != nil {
			t.Errorf("WriteBinary server: %v", wErr)
		}
		if wErr := sw.WritePing([]byte("hi")); wErr != nil {
			t.Errorf("WritePing server: %v", wErr)
		}
	}()
	ev2, err := cr.NextEvent()
	if err != nil || ev2.Kind != WSEventBinary || string(ev2.Payload) != "from-server" {
		t.Fatalf("client read binary = (%+v, %v)", ev2, err)
	}
	ev3, err := cr.NextEvent()
	if err != nil || ev3.Kind != WSEventPing || string(ev3.Payload) != "hi" {
		t.Fatalf("client read ping = (%+v, %v)", ev3, err)
	}
	ev4, err := sr.NextEvent()
	if err != nil || ev4.Kind != WSEventPong || string(ev4.Payload) != "hi" {
		t.Fatalf("server read pong = (%+v, %v)", ev4, err)
	}
	ev5, err := sr.NextEvent()
	if err != nil || ev5.Kind != WSEventClose {
		t.Fatalf("server read close = (%+v, %v)", ev5, err)
	}

	var frag bytes.Buffer
	frag.Write(rawUnmaskedWSFrame(false, opBinary, []byte("part1-")))
	frag.Write(rawUnmaskedWSFrame(true, opPing, []byte("p1")))
	frag.Write(rawUnmaskedWSFrame(false, opContinuation, []byte("part2-")))
	frag.Write(rawUnmaskedWSFrame(true, opPong, []byte("p2")))
	frag.Write(rawUnmaskedWSFrame(true, opContinuation, []byte("part3")))
	fr := NewWSReader(&frag, true)
	if ev, e := fr.NextEvent(); e != nil || ev.Kind != WSEventPing || string(ev.Payload) != "p1" {
		t.Fatalf("interleaved ping = (%+v, %v)", ev, e)
	}
	if ev, e := fr.NextEvent(); e != nil || ev.Kind != WSEventPong || string(ev.Payload) != "p2" {
		t.Fatalf("interleaved pong = (%+v, %v)", ev, e)
	}
	if ev, e := fr.NextEvent(); e != nil || ev.Kind != WSEventBinary || string(ev.Payload) != "part1-part2-part3" {
		t.Fatalf("reassembled binary = (%+v, %v)", ev, e)
	}

	badInputs := [][]byte{
		rawUnmaskedWSFrame(false, opClose, nil),
		rawUnmaskedWSFrame(true, opClose, bytes.Repeat([]byte("x"), 126)),
		rawUnmaskedWSFrame(true, opBinary, bytes.Repeat([]byte("a"), MaxWSFrame+1)),
		{0x92, 0x00},             // RSV1 bit set
		{0x82, 0x80, 1, 2, 3, 4}, // masked frame sent to client expecting unmasked
		rawUnmaskedWSFrame(true, 0x1, []byte("text-forbidden")),
	}
	for i, bad := range badInputs {
		r := NewWSReader(bytes.NewReader(bad), true)
		if _, rErr := r.NextEvent(); rErr == nil {
			t.Fatalf("bad input #%d should have failed", i)
		}
	}

	var flood bytes.Buffer
	flood.Write(rawUnmaskedWSFrame(false, opBinary, []byte("a")))
	for range MaxFragments {
		flood.Write(rawUnmaskedWSFrame(false, opContinuation, nil))
	}
	if _, fErr := NewWSReader(&flood, true).NextEvent(); fErr == nil {
		t.Fatal("exceeding MaxFragments should fail")
	}
}

func TestTokenStoreSubdomainParsingAndPingTick(t *testing.T) {
	store, err := NewTokenStore(map[string]string{
		"alice": HashTokenHex("alice-secret-token"),
		"bob":   HashTokenHex("bob-secret-token"),
	})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	if store.Verify("alice", "alice-secret-token") != AuthAuthorized {
		t.Fatal("alice should be authorized")
	}
	if store.Verify("bob", "alice-secret-token") != AuthWrongSubdomain {
		t.Fatal("alice token for bob should return AuthWrongSubdomain")
	}
	if store.Verify("alice", "wrong-token") != AuthUnauthorized {
		t.Fatal("wrong token should return AuthUnauthorized")
	}
	if store.Verify("alice", "") != AuthUnauthorized {
		t.Fatal("empty token should return AuthUnauthorized")
	}

	tmp := t.TempDir()
	tomlPath := filepath.Join(tmp, "tokens.toml")
	tomlData := fmt.Sprintf("[subdomains]\nalice = %q\n# comment\nbob = %q\n",
		HashTokenHex("tok-a"), HashTokenHex("tok-b"))
	if writeErr := os.WriteFile(tomlPath, []byte(tomlData), 0o600); writeErr != nil {
		t.Fatalf("write tokens.toml: %v", writeErr)
	}
	loaded, err := LoadTokenStore(tomlPath)
	if err != nil || loaded.Len() != 2 || loaded.Verify("alice", "tok-a") != AuthAuthorized {
		t.Fatalf("LoadTokenStore = (%v, %v)", loaded, err)
	}
	if _, pErr := ParseTokenStoreTOML([]byte("[other]\na = \"b\"\n")); pErr == nil {
		t.Fatal("unknown section in tokens.toml should fail")
	}
	linkPath := filepath.Join(tmp, "tokens-link.toml")
	if symErr := os.Symlink(tomlPath, linkPath); symErr != nil {
		t.Fatalf("symlink: %v", symErr)
	}
	if _, lErr := LoadTokenStore(linkPath); !errors.Is(lErr, safefs.ErrSymlink) {
		t.Fatalf("symlink tokens.toml err = %v, want safefs.ErrSymlink", lErr)
	}

	if slug, ok := SubdomainFromHost("alice.hub.example.com", "hub.example.com"); !ok || slug != "alice" {
		t.Fatalf("SubdomainFromHost valid = (%q, %v)", slug, ok)
	}
	if slug, ok := SubdomainFromHost("ALICE.Hub.Example.COM.:8443", "hub.example.com"); !ok || slug != "alice" {
		t.Fatalf("SubdomainFromHost uppercase+port = (%q, %v)", slug, ok)
	}
	for _, bad := range []string{
		"hub.example.com", "a.b.hub.example.com", "evil.other.com",
		"alice.hub.example.com:bogus", "alice.hub.example.com:80@evil.com",
		"alice.hub.example.com:99999", "alice.hub.example.com:",
		"alice.hub.example.com..", "al\xc3\xadce.hub.example.com",
	} {
		if slug, ok := SubdomainFromHost(bad, "hub.example.com"); ok {
			t.Fatalf("SubdomainFromHost(%q) = (%q, true), want false", bad, slug)
		}
	}

	outbox := &WSOutbox{
		ch:       make(chan WSOutbound, 1),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
	}
	outbox.ch <- WSOutbound{Kind: WSEventBinary, Payload: []byte{1}}
	t0 := time.Now()
	timeout := 10 * time.Second
	var awaiting *pingState

	var got pingTickOutcome
	got, awaiting = handlePingTick(outbox, awaiting, timeout, t0)
	if got != pingTickContinue {
		t.Fatalf("full outbox tick = %v, want continue", got)
	}
	if awaiting == nil || awaiting.sent {
		t.Fatalf("expected awaiting.sent=false, got %+v", awaiting)
	}
	<-outbox.ch
	got, awaiting = handlePingTick(outbox, awaiting, timeout, t0.Add(5*time.Second))
	if got != pingTickContinue {
		t.Fatalf("retry tick = %v, want continue", got)
	}
	if awaiting == nil || !awaiting.sent {
		t.Fatalf("expected awaiting.sent=true, got %+v", awaiting)
	}
	pingMsg := <-outbox.ch
	if pingMsg.Kind != WSEventPing || string(pingMsg.Payload) != "mx" {
		t.Fatalf("unexpected ping msg: %+v", pingMsg)
	}
	got, _ = handlePingTick(outbox, awaiting, timeout, t0.Add(10*time.Second))
	if got != pingTickTimedOut {
		t.Fatalf("expired tick = %v, want timed out", got)
	}
	close(outbox.done)
	got, _ = handlePingTick(outbox, nil, timeout, t0)
	if got != pingTickClosed {
		t.Fatalf("closed outbox tick = %v, want closed", got)
	}
}

func TestTunnelConfigValidationReadTokenFileAndCloudflaredSupervision(t *testing.T) {
	if _, err := ParseTunnelConfigTOML([]byte("provider = \"cloudflare\"\ntoken = \"eyJ-secret\"\n")); err == nil {
		t.Fatal("plaintext token in cloudflare config must be rejected")
	}
	neither, err := ParseTunnelConfigTOML([]byte("provider = \"cloudflare\"\n"))
	if err != nil {
		t.Fatalf("parse neither: %v", err)
	}
	if valErr := ValidateTunnelConfig(neither); valErr == nil {
		t.Fatal("cloudflare with neither token_file nor token_env must fail")
	}
	both, err := ParseTunnelConfigTOML([]byte("provider = \"cloudflare\"\ntoken_file = \"/tmp/a\"\ntoken_env = \"CF_TOK\"\n"))
	if err != nil {
		t.Fatalf("parse both: %v", err)
	}
	if valErr := ValidateTunnelConfig(both); valErr == nil {
		t.Fatal("cloudflare with both token_file and token_env must fail")
	}
	byEnv, err := ParseTunnelConfigTOML([]byte("provider = \"cloudflare\"\ntoken_env = \"CLOUDFLARE_TUNNEL_TOKEN\"\n"))
	if err != nil || ValidateTunnelConfig(byEnv) != nil {
		t.Fatalf("valid cloudflare token_env failed: %v", err)
	}

	for _, good := range []string{"https://relay.example.com", "http://127.0.0.1:8443", "http://localhost:8443", "http://[::1]:8443"} {
		if _, valErr := ValidateRelayURL(good); valErr != nil {
			t.Fatalf("ValidateRelayURL(%q) = %v, want nil", good, valErr)
		}
	}
	for _, bad := range []string{"http://relay.example.com", "https://user:pass@relay.example.com", "ftp://relay.example.com"} {
		if _, valErr := ValidateRelayURL(bad); valErr == nil {
			t.Fatalf("ValidateRelayURL(%q) = nil, want error", bad)
		}
	}

	if got := NormalizeLocalAddr(netip.MustParseAddrPort("0.0.0.0:7443")).String(); got != "127.0.0.1:7443" {
		t.Fatalf("NormalizeLocalAddr(0.0.0.0) = %q", got)
	}
	if got := NormalizeLocalAddr(netip.MustParseAddrPort("[::]:7443")).String(); got != "[::1]:7443" {
		t.Fatalf("NormalizeLocalAddr([::]) = %q", got)
	}

	tmp := t.TempDir()
	tokPath := filepath.Join(tmp, "tunnel.token")
	if writeErr := os.WriteFile(tokPath, []byte("super-secret-token\n"), 0o644); writeErr != nil { // #nosec G306 -- intentional insecure mode test
		t.Fatalf("write token: %v", writeErr)
	}
	if _, readErr := ReadTokenFile(tokPath); readErr == nil || !strings.Contains(readErr.Error(), "0644") {
		t.Fatalf("0644 token file err = %v, want chmod 600 error", readErr)
	}
	if chErr := os.Chmod(tokPath, 0o640); chErr != nil { // #nosec G302 -- intentional insecure mode test
		t.Fatalf("chmod 0640: %v", chErr)
	}
	if _, readErr := ReadTokenFile(tokPath); readErr == nil {
		t.Fatal("0640 token file should be rejected")
	}
	if chErr := os.Chmod(tokPath, 0o600); chErr != nil {
		t.Fatalf("chmod 0600: %v", chErr)
	}
	tok, err := ReadTokenFile(tokPath)
	if err != nil || tok.Expose() != "super-secret-token" {
		t.Fatalf("0600 ReadTokenFile = (%q, %v)", tok.Expose(), err)
	}
	tok.Zero()

	symPath := filepath.Join(tmp, "link.token")
	if symErr := os.Symlink(tokPath, symPath); symErr != nil {
		t.Fatalf("symlink: %v", symErr)
	}
	if _, readErr := ReadTokenFile(symPath); readErr == nil || !strings.Contains(readErr.Error(), "symlink") {
		t.Fatalf("symlink token file err = %v, want symlink error", readErr)
	}
	dangling := filepath.Join(tmp, "dangling.token")
	if symErr := os.Symlink(filepath.Join(tmp, "missing.token"), dangling); symErr != nil {
		t.Fatalf("dangling symlink: %v", symErr)
	}
	if _, readErr := ReadTokenFile(dangling); readErr == nil || !strings.Contains(readErr.Error(), "symlink") {
		t.Fatalf("dangling symlink err = %v, want symlink error", readErr)
	}

	const secret = "cf-secret-xyz-987654321"
	cfTokPath := filepath.Join(tmp, "cf.token")
	if writeErr := os.WriteFile(cfTokPath, []byte(secret+"\n"), 0o600); writeErr != nil {
		t.Fatalf("write cf.token: %v", writeErr)
	}
	argvOut := filepath.Join(tmp, "argv.txt")
	envOut := filepath.Join(tmp, "env.txt")
	fakeBin := filepath.Join(tmp, "fake-cloudflared")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" > %q\nprintf '%%s' \"$TUNNEL_TOKEN\" > %q\nexec sleep 30\n", argvOut, envOut)
	if writeErr := os.WriteFile(fakeBin, []byte(script), 0o700); writeErr != nil { // #nosec G306 -- test executable script
		t.Fatalf("write fake-cloudflared: %v", writeErr)
	}

	t.Setenv("MIXTAPE_CLOUDFLARED", fakeBin)
	prepared, err := PrepareTunnel(tmp, TunnelConfig{
		Provider:  ProviderCloudflare,
		TokenFile: cfTokPath,
	})
	if err != nil {
		t.Fatalf("PrepareTunnel cloudflare: %v", err)
	}
	defer prepared.Close()

	cmd := BuildCloudflaredCommand(context.Background(), fakeBin, prepared.Token)
	for _, arg := range cmd.Args {
		if strings.Contains(arg, secret) {
			t.Fatalf("token leaked into cloudflared argv: %v", cmd.Args)
		}
	}

	cfCtx, cfCancel := context.WithCancel(context.Background())
	done := prepared.Start(cfCtx, "127.0.0.1:7443")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, readErr := os.ReadFile(envOut); readErr == nil && len(b) > 0 { // #nosec G304 -- test tempdir file
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotArgv, err := os.ReadFile(argvOut) // #nosec G304 -- test tempdir file
	if err != nil {
		t.Fatalf("read argvOut: %v", err)
	}
	gotEnv, err := os.ReadFile(envOut) // #nosec G304 -- test tempdir file
	if err != nil {
		t.Fatalf("read envOut: %v", err)
	}
	if strings.TrimSpace(string(gotArgv)) != "tunnel --no-autoupdate run" {
		t.Fatalf("cloudflared argv = %q", string(gotArgv))
	}
	if strings.Contains(string(gotArgv), secret) {
		t.Fatal("secret leaked into argv")
	}
	if string(gotEnv) != secret {
		t.Fatalf("TUNNEL_TOKEN env = %q, want %q", string(gotEnv), secret)
	}

	cfCancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cloudflared supervisor did not stop cleanly")
	}
}

func TestRelayEndToEndHTTPStreamingConcurrentLargePayloadsHardeningAndNoGoroutineLeaks(t *testing.T) {
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	tmp := t.TempDir()
	const aliceToken = "alice-tunnel-token-secret-0123456789"
	const bobToken = "bob-tunnel-token-secret-9876543210"

	tokens, err := NewTokenStore(map[string]string{
		"alice": HashTokenHex(aliceToken),
		"bob":   HashTokenHex(bobToken),
	})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	relayCfg, err := NewConfig("hub.example.test", tokens)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	relayCfg.MaxStreamsPerHub = 20
	relayCfg.RequestBodyIdleTimeout = 250 * time.Millisecond
	relayCfg.RequestBodyTotalTimeout = 3 * time.Second
	relayCfg.PingInterval = 120 * time.Millisecond
	relayCfg.PongTimeout = 2 * time.Second

	var lc net.ListenConfig
	relayLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	relayAddr := relayLn.Addr().String()
	relayBase := "http://" + relayAddr
	relayURL, err := url.Parse(relayBase)
	if err != nil {
		t.Fatalf("parse relayBase: %v", err)
	}

	relayCtx, relayCancel := context.WithCancel(context.Background())
	relaySrv := NewServer(relayCfg)
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- relaySrv.Serve(relayCtx, relayLn)
	}()

	httpClient := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	doHostReq := func(method, path, host string, body io.Reader, extra map[string]string) (*http.Response, error) {
		req, rErr := http.NewRequestWithContext(context.Background(), method, relayBase+path, body)
		if rErr != nil {
			return nil, rErr
		}
		if host != "" {
			req.Host = host
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		return httpClient.Do(req)
	}

	respHealth, err := doHostReq(http.MethodGet, HealthPath, "", nil, nil)
	if err != nil {
		t.Fatalf("health req: %v", err)
	}
	if closeErr := respHealth.Body.Close(); closeErr != nil {
		t.Fatalf("close health body: %v", closeErr)
	}
	if respHealth.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", respHealth.StatusCode)
	}

	respOffline, err := doHostReq(http.MethodGet, "/fast", "alice.hub.example.test", nil, nil)
	if err != nil {
		t.Fatalf("offline req: %v", err)
	}
	if closeErr := respOffline.Body.Close(); closeErr != nil {
		t.Fatalf("close offline body: %v", closeErr)
	}
	if respOffline.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("offline status = %d, want 503", respOffline.StatusCode)
	}

	respUnknown, err := doHostReq(http.MethodGet, "/fast", "evil.other.test", nil, nil)
	if err != nil {
		t.Fatalf("unknown req: %v", err)
	}
	if closeErr := respUnknown.Body.Close(); closeErr != nil {
		t.Fatalf("close unknown body: %v", closeErr)
	}
	if respUnknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown status = %d, want 404", respUnknown.StatusCode)
	}

	badTok, err := NewTunnelToken("not-a-valid-token")
	if err != nil {
		t.Fatalf("NewTunnelToken bad: %v", err)
	}
	badErr := RunRelayOnce(context.Background(), relayURL, "alice", badTok, "127.0.0.1:1", nil)
	var ce *ConnectError
	if !errors.As(badErr, &ce) || !ce.Rejected || ce.Status != http.StatusUnauthorized {
		t.Fatalf("bad token err = %v, want 401 Rejected", badErr)
	}
	aliceTok, err := NewTunnelToken(aliceToken)
	if err != nil {
		t.Fatalf("NewTunnelToken alice: %v", err)
	}
	hijackErr := RunRelayOnce(context.Background(), relayURL, "bob", aliceTok, "127.0.0.1:1", nil)
	ce = nil
	if !errors.As(hijackErr, &ce) || !ce.Rejected || ce.Status != http.StatusForbidden {
		t.Fatalf("hijack err = %v, want 403 Rejected", hijackErr)
	}
	if _, crlfErr := ConnectWebSocket(context.Background(), relayURL, "alice", TunnelToken{}, nil); crlfErr == nil {
		t.Fatal("empty TunnelToken should fail ConnectWebSocket")
	}

	sseGate := make(chan struct{})
	slowStarted := make(chan struct{}, 8)
	var backendMu sync.Mutex
	sseUsed := false

	mux := http.NewServeMux()
	mux.HandleFunc("/fast", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Backend", "go-hub")
		mustWriteString(w, "fast-ok")
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		data, rErr := io.ReadAll(r.Body)
		if rErr != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256(data)
		w.Header().Set("X-Payload-SHA256", fmt.Sprintf("%x", sum))
		if _, wErr := w.Write(data); wErr != nil {
			_ = wErr
		}
	})
	mux.HandleFunc("/echo-headers", func(w http.ResponseWriter, r *http.Request) {
		names := make([]string, 0, len(r.Header))
		for k := range r.Header {
			names = append(names, strings.ToLower(k))
		}
		sort.Strings(names)
		mustWriteString(w, strings.Join(names, ","))
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, _ *http.Request) {
		backendMu.Lock()
		first := !sseUsed
		sseUsed = true
		backendMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)
		mustWriteString(w, "data: first\n\n")
		if fErr := rc.Flush(); fErr != nil {
			_ = fErr
		}
		if first {
			<-sseGate
		}
		mustWriteString(w, "data: second\n\n")
		if fErr := rc.Flush(); fErr != nil {
			_ = fErr
		}
	})
	mux.HandleFunc("/flood", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		chunk := bytes.Repeat([]byte("A"), 16*1024)
		for range 64 {
			if r.Context().Err() != nil {
				return
			}
			if _, wErr := w.Write(chunk); wErr != nil {
				return
			}
			if fErr := rc.Flush(); fErr != nil {
				_ = fErr
			}
		}
	})
	mux.HandleFunc("/slow-header", func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		select {
		case <-time.After(10 * time.Second):
			mustWriteString(w, "late")
		case <-r.Context().Done():
		}
	})

	backendLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen backend: %v", err)
	}
	backendSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	backendDone := make(chan struct{})
	go func() {
		defer close(backendDone)
		if sErr := backendSrv.Serve(backendLn); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			t.Errorf("backend Serve: %v", sErr)
		}
	}()

	aliceTokFile := filepath.Join(tmp, "alice.token")
	if writeErr := os.WriteFile(aliceTokFile, []byte(aliceToken+"\n"), 0o600); writeErr != nil {
		t.Fatalf("write alice.token: %v", writeErr)
	}
	prepared, err := PrepareTunnel(tmp, TunnelConfig{
		Provider:  ProviderRelay,
		RelayURL:  relayBase,
		Subdomain: "alice",
		TokenFile: aliceTokFile,
	})
	if err != nil {
		t.Fatalf("PrepareTunnel relay: %v", err)
	}
	defer prepared.Close()

	tunCtx, tunCancel := context.WithCancel(context.Background())
	tunDone := prepared.Start(tunCtx, backendLn.Addr().String())

	waitOnline := func() {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			r, reqErr := doHostReq(http.MethodGet, "/fast", "alice.hub.example.test", nil, nil)
			if reqErr == nil {
				body, readErr := io.ReadAll(r.Body)
				if closeErr := r.Body.Close(); closeErr != nil {
					_ = closeErr
				}
				if readErr == nil && r.StatusCode == http.StatusOK && string(body) == "fast-ok" {
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("hub tunnel did not come online")
	}
	waitOnline()

	// Streaming SSE without buffering: chunk 1 arrives before sseGate closes.
	sseResp, err := doHostReq(http.MethodGet, "/sse", "alice.hub.example.test", nil, nil)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer func() {
		if closeErr := sseResp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: %d %q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}
	sseReader := bufio.NewReader(sseResp.Body)
	line1Ch := make(chan string, 1)
	go func() {
		l, rErr := sseReader.ReadString('\n')
		if rErr != nil {
			line1Ch <- ""
			return
		}
		line1Ch <- l
	}()
	select {
	case l1 := <-line1Ch:
		if l1 != "data: first\n" {
			t.Fatalf("SSE chunk 1 = %q, want %q", l1, "data: first\n")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSE chunk 1 did not stream before gate opened")
	}
	close(sseGate)
	restSSE, err := io.ReadAll(sseReader)
	if closeErr := sseResp.Body.Close(); closeErr != nil {
		t.Fatalf("close sse body: %v", closeErr)
	}
	if err != nil || !strings.Contains(string(restSSE), "data: second\n") {
		t.Fatalf("SSE chunk 2 = (%q, %v)", string(restSSE), err)
	}

	// 12 concurrent streams + large payload chunking (> 256 KiB).
	const concurrentN = 12
	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := range concurrentN {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := bytes.Repeat([]byte{byte('a' + (idx % 26))}, 300*1024+idx*17)
			wantSum := fmt.Sprintf("%x", sha256.Sum256(payload))
			r, rErr := doHostReq(http.MethodPost, "/echo", "alice.hub.example.test", bytes.NewReader(payload), nil)
			if rErr != nil {
				t.Errorf("concurrent #%d error: %v", idx, rErr)
				failed.Add(1)
				return
			}
			got, readErr := io.ReadAll(r.Body)
			if closeErr := r.Body.Close(); closeErr != nil {
				_ = closeErr
			}
			if readErr != nil || r.StatusCode != http.StatusOK || !bytes.Equal(got, payload) || r.Header.Get("X-Payload-SHA256") != wantSum {
				t.Errorf("concurrent #%d mismatch: status=%d len=%d want=%d err=%v", idx, r.StatusCode, len(got), len(payload), readErr)
				failed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d concurrent large-payload streams failed", failed.Load())
	}

	// Slow client isolation.
	var dialer net.Dialer
	stalledConn, err := dialer.DialContext(context.Background(), "tcp", relayAddr)
	if err != nil {
		t.Fatalf("dial stalled: %v", err)
	}
	mustWriteString(stalledConn, "GET /flood HTTP/1.1\r\nHost: alice.hub.example.test\r\nConnection: close\r\n\r\n")
	time.Sleep(150 * time.Millisecond)
	fastResp, err := doHostReq(http.MethodGet, "/fast", "alice.hub.example.test", nil, nil)
	if err != nil {
		t.Fatalf("/fast under flood error: %v", err)
	}
	fastBody, readErr := io.ReadAll(fastResp.Body)
	if closeErr := fastResp.Body.Close(); closeErr != nil {
		t.Fatalf("close fast body: %v", closeErr)
	}
	if readErr != nil || fastResp.StatusCode != http.StatusOK || string(fastBody) != "fast-ok" {
		t.Fatalf("/fast under flood = (%d, %q, %v)", fastResp.StatusCode, string(fastBody), readErr)
	}
	closeBestEffort(stalledConn)

	// Slowloris POST -> 408 Request Timeout.
	slowPost, err := dialer.DialContext(context.Background(), "tcp", relayAddr)
	if err != nil {
		t.Fatalf("dial slowloris: %v", err)
	}
	mustWriteString(slowPost, "POST /echo HTTP/1.1\r\nHost: alice.hub.example.test\r\nContent-Length: 100\r\nConnection: close\r\n\r\nhello")
	if dlErr := slowPost.SetReadDeadline(time.Now().Add(2 * time.Second)); dlErr != nil {
		t.Fatalf("SetReadDeadline: %v", dlErr)
	}
	buf := make([]byte, 512)
	n, err := slowPost.Read(buf)
	closeBestEffort(slowPost)
	if err != nil || !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 408") {
		t.Fatalf("slowloris response = (%q, %v), want HTTP/1.1 408", string(buf[:n]), err)
	}

	// Identity, Proxy-*, Connection-nominated headers stripped; uppercase Host normalized; duplicate Host -> 400.
	hdrConn, err := dialer.DialContext(context.Background(), "tcp", relayAddr)
	if err != nil {
		t.Fatalf("dial hdrConn: %v", err)
	}
	mustWriteString(hdrConn,
		"GET /echo-headers HTTP/1.1\r\n"+
			"Host: ALICE.hub.example.test\r\n"+
			"Connection: close, X-Custom-Hop\r\n"+
			"X-Custom-Hop: secret-hop\r\n"+
			"Proxy-Connection: keep-alive\r\n"+
			"Tailscale-User-Login: owner@github\r\n"+
			"X-Forwarded-User: owner\r\n"+
			"X-Keep-Me: yes\r\n\r\n",
	)
	hdrRespBytes, err := io.ReadAll(hdrConn)
	closeBestEffort(hdrConn)
	if err != nil {
		t.Fatalf("read hdrConn: %v", err)
	}
	hdrResp := string(hdrRespBytes)
	if !strings.HasPrefix(hdrResp, "HTTP/1.1 200") {
		t.Fatalf("uppercase Host failed: %q", hdrResp)
	}
	_, hdrBody, _ := strings.Cut(hdrResp, "\r\n\r\n")
	if !strings.Contains(hdrBody, "x-keep-me") {
		t.Fatalf("normal header lost: %q", hdrBody)
	}
	for _, forbidden := range []string{"tailscale-user-login", "x-forwarded-user", "proxy-connection", "x-custom-hop"} {
		if strings.Contains(hdrBody, forbidden) {
			t.Fatalf("forbidden header %q leaked across tunnel: %q", forbidden, hdrBody)
		}
	}

	dupConn, err := dialer.DialContext(context.Background(), "tcp", relayAddr)
	if err != nil {
		t.Fatalf("dial dupConn: %v", err)
	}
	mustWriteString(dupConn, "GET /fast HTTP/1.1\r\nHost: alice.hub.example.test\r\nHost: bob.hub.example.test\r\nConnection: close\r\n\r\n")
	dupRespBytes, err := io.ReadAll(dupConn)
	closeBestEffort(dupConn)
	if err != nil || !strings.HasPrefix(string(dupRespBytes), "HTTP/1.1 400") {
		t.Fatalf("duplicate Host response = (%q, %v), want 400", string(dupRespBytes), err)
	}

	// Pre-header disconnect cleanup.
	preConn, err := dialer.DialContext(context.Background(), "tcp", relayAddr)
	if err != nil {
		t.Fatalf("dial preConn: %v", err)
	}
	mustWriteString(preConn, "GET /slow-header HTTP/1.1\r\nHost: alice.hub.example.test\r\nConnection: close\r\n\r\n")
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("/slow-header did not reach backend")
	}
	closeBestEffort(preConn)

	// Disconnect -> 503 offline, then reconnect -> 200 online again.
	tunCancel()
	select {
	case <-tunDone:
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel did not exit after cancel")
	}

	deadlineOffline := time.Now().Add(2 * time.Second)
	wentOffline := false
	for time.Now().Before(deadlineOffline) {
		r, rErr := doHostReq(http.MethodGet, "/fast", "alice.hub.example.test", nil, nil)
		if rErr == nil {
			if closeErr := r.Body.Close(); closeErr != nil {
				_ = closeErr
			}
			if r.StatusCode == http.StatusServiceUnavailable {
				wentOffline = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !wentOffline {
		t.Fatal("relay did not transition to 503 after hub disconnect")
	}

	tunCtx2, tunCancel2 := context.WithCancel(context.Background())
	tunDone2 := prepared.Start(tunCtx2, backendLn.Addr().String())
	waitOnline()

	tunCancel2()
	select {
	case <-tunDone2:
	case <-time.After(3 * time.Second):
		t.Fatal("second tunnel did not exit cleanly")
	}
	relayCancel()
	select {
	case srvErr := <-relayDone:
		if srvErr != nil {
			t.Fatalf("relay Serve error: %v", srvErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit cleanly")
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	if shutErr := backendSrv.Shutdown(shutCtx); shutErr != nil {
		_ = shutErr
	}
	shutCancel()
	<-backendDone

	leakDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(leakDeadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+2 {
		t.Fatalf("goroutine leak detected: before=%d after=%d", baseGoroutines, after)
	}
}

func TestRelayIPv6LoopbackConnection(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	const tokStr = "ipv6-token-12345"
	tokens, err := NewTokenStore(map[string]string{"v6": HashTokenHex(tokStr)})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	cfg, err := NewConfig("hub.example.test", tokens)
	if err != nil {
		t.Fatalf("NewConfig: %v", err)
	}
	srv := NewServer(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()

	u, err := url.Parse("http://" + ln.Addr().String())
	if err != nil {
		t.Fatalf("parse IPv6 URL: %v", err)
	}
	tok, err := NewTunnelToken(tokStr)
	if err != nil {
		t.Fatalf("NewTunnelToken: %v", err)
	}
	wsConn, err := ConnectWebSocket(context.Background(), u, "v6", tok, nil)
	if err != nil {
		t.Fatalf("ConnectWebSocket IPv6: %v", err)
	}
	if wErr := wsConn.Writer.WriteClose(); wErr != nil {
		t.Fatalf("WriteClose: %v", wErr)
	}
	closeBestEffort(wsConn)

	cancel()
	if sErr := <-done; sErr != nil {
		t.Fatalf("IPv6 relay Serve error: %v", sErr)
	}
}

func TestRelaySecretRedactionValueReceiversAndZeroing(t *testing.T) {
	var _ fmt.Stringer = TunnelToken{}
	var _ fmt.GoStringer = TunnelToken{}
	var _ json.Marshaler = TunnelToken{}
	var _ encoding.TextMarshaler = TunnelToken{}

	var _ fmt.Stringer = PreparedTunnel{}
	var _ fmt.GoStringer = PreparedTunnel{}
	var _ json.Marshaler = PreparedTunnel{}
	var _ encoding.TextMarshaler = PreparedTunnel{}

	const canary = "relay-canary-secret-token-xyz"
	tok, err := NewTunnelToken(canary)
	if err != nil {
		t.Fatalf("NewTunnelToken: %v", err)
	}
	for _, out := range []string{
		fmt.Sprintf("%v", tok),
		fmt.Sprintf("%+v", tok),
		fmt.Sprintf("%#v", tok),
		fmt.Sprintf("%v", &tok),
		fmt.Sprintf("%#v", &tok),
	} {
		if strings.Contains(out, canary) {
			t.Fatalf("TunnelToken leaked canary: %q", out)
		}
	}
	if _, mErr := json.Marshal(tok); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(TunnelToken val) = %v, want ErrSecretSerialization", mErr)
	}
	if _, mErr := tok.MarshalText(); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("MarshalText(TunnelToken val) = %v, want ErrSecretSerialization", mErr)
	}

	pt := PreparedTunnel{
		Provider:  ProviderRelay,
		Subdomain: "alice",
		Token:     tok,
	}
	if got := fmt.Sprintf("%v %+v %#v", pt, pt, pt); strings.Contains(got, canary) {
		t.Fatalf("PreparedTunnel leaked canary: %q", got)
	}
	if _, mErr := json.Marshal(pt); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("json.Marshal(PreparedTunnel val) = %v, want ErrSecretSerialization", mErr)
	}
	if _, mErr := pt.MarshalText(); !errors.Is(mErr, ErrSecretSerialization) {
		t.Fatalf("MarshalText(PreparedTunnel val) = %v, want ErrSecretSerialization", mErr)
	}

	backing := tok.raw.Bytes()
	pt.Close()
	if !bytes.Equal(backing, make([]byte, len(backing))) {
		t.Fatal("PreparedTunnel.Close did not zero TunnelToken backing bytes")
	}
}

func TestProxyLocalRequestEarlyExitWithoutReqEnd(t *testing.T) {
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	mux := http.NewServeMux()
	mux.HandleFunc("/auth-check", func(w http.ResponseWriter, _ *http.Request) {
		// Return 401 immediately without reading r.Body.
		w.WriteHeader(http.StatusUnauthorized)
	})
	var lc net.ListenConfig
	backendLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen backend: %v", err)
	}
	backendSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	backendDone := make(chan struct{})
	go func() {
		defer close(backendDone)
		if sErr := backendSrv.Serve(backendLn); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			t.Errorf("backend Serve: %v", sErr)
		}
	}()

	c1, c2 := net.Pipe()
	outbox := StartWSOutbox(NewWSWriter(c1, true), c1, WSOutboxCap)
	wsReader := NewWSReader(c2, false)

	sessCtx, sessCancel := context.WithCancel(context.Background())
	normLocal := backendLn.Addr().String()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dCtx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dCtx, "tcp", normLocal)
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: LocalHeaderTimeout,
	}
	httpClient := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	var activeMu sync.Mutex
	active := make(map[uint32]*hubStream)
	var streamsWG sync.WaitGroup
	removeActive := func(id uint32) *hubStream {
		activeMu.Lock()
		st := active[id]
		delete(active, id)
		activeMu.Unlock()
		return st
	}

	// Send POST headers with Content-Length > 0 and deliberately omit TagReqEnd.
	const streamID uint32 = 42
	handleHubIncomingFrame(
		sessCtx,
		TunnelFrame{
			Tag: TagReqHead,
			ID:  streamID,
			ReqHead: &ReqHead{
				Method:  http.MethodPost,
				URI:     "/auth-check",
				Headers: []HeaderPair{{"content-length", "1024"}},
			},
		},
		&activeMu,
		active,
		&streamsWG,
		removeActive,
		httpClient,
		normLocal,
		outbox,
	)

	// Read frames emitted by proxyLocalRequest: expect TagResHead(401) then TagResEnd.
	evHead, err := wsReader.NextEvent()
	if err != nil || evHead.Kind != WSEventBinary {
		t.Fatalf("read ResHead event = (%+v, %v)", evHead, err)
	}
	headFrame, err := DecodeTunnelFrame(evHead.Payload)
	if err != nil || headFrame.Tag != TagResHead || headFrame.ID != streamID || headFrame.ResHead == nil || headFrame.ResHead.Status != http.StatusUnauthorized {
		t.Fatalf("ResHead frame = (%+v, %v), want status 401", headFrame, err)
	}

	evEnd, err := wsReader.NextEvent()
	if err != nil || evEnd.Kind != WSEventBinary {
		t.Fatalf("read ResEnd event = (%+v, %v)", evEnd, err)
	}
	endFrame, err := DecodeTunnelFrame(evEnd.Payload)
	if err != nil || endFrame.Tag != TagResEnd || endFrame.ID != streamID {
		t.Fatalf("ResEnd frame = (%+v, %v), want TagResEnd", endFrame, err)
	}

	// proxyLocalRequest must exit promptly without waiting for TagReqEnd or sessCancel.
	waitDone := make(chan struct{})
	go func() {
		streamsWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		sessCancel()
		t.Fatal("proxyLocalRequest deadlocked on early 401 before TagReqEnd")
	}

	activeMu.Lock()
	remaining := len(active)
	activeMu.Unlock()
	if remaining != 0 {
		t.Fatalf("stream slot leaked: active=%d, want 0", remaining)
	}

	sessCancel()
	outbox.CloseAndDrain(WriterShutdownGrace, false)
	closeBestEffort(c1)
	closeBestEffort(c2)
	transport.CloseIdleConnections()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	if shutErr := backendSrv.Shutdown(shutCtx); shutErr != nil {
		_ = shutErr
	}
	shutCancel()
	<-backendDone

	leakDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(leakDeadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+2 {
		t.Fatalf("goroutine leak detected: before=%d after=%d", baseGoroutines, after)
	}
}
