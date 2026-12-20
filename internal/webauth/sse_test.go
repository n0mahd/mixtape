package webauth

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustNewRequest(t *testing.T, ctx context.Context, method, rawURL string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext(%s %s): %v", method, rawURL, err)
	}
	return req
}

func closeBody(t *testing.T, body io.Closer) {
	t.Helper()
	if err := body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}

func readSSEFrame(t *testing.T, r *bufio.Reader, timeout time.Duration) (string, bool) {
	t.Helper()
	type res struct {
		frame string
		ok    bool
	}
	ch := make(chan res, 1)
	go func() {
		var b strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				ch <- res{"", false}
				return
			}
			b.WriteString(line)
			if line == "\n" {
				ch <- res{b.String(), true}
				return
			}
		}
	}()
	select {
	case out := <-ch:
		return out.frame, out.ok
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for SSE frame after %v", timeout)
		return "", false
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %v: %s", timeout, msg)
}

func TestWakeSSEFanOutUnpairBackpressureKeepaliveAndCleanup(t *testing.T) {
	wake := NewWake()
	wake.keepalive = 40 * time.Millisecond

	var latest atomic.Uint64
	latest.Store(2)
	var knownClient atomic.Bool
	knownClient.Store(true)

	deps := WakeStreamDeps{
		Authenticate: func(h http.Header) (string, bool) {
			if h.Get("Authorization") == "Bearer valid-client-token" {
				return "client-1", true
			}
			return "", false
		},
		Knows: func(id string) bool {
			return id == "client-1" && knownClient.Load()
		},
		LatestRelease: func() (uint64, bool) {
			n := latest.Load()
			return n, n > 0
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wake.ServeHTTPStream(w, r, deps)
	}))
	defer srv.Close()

	// 1. Unauthorized rejected with 401.
	reqBad := mustNewRequest(t, context.Background(), http.MethodGet, srv.URL)
	respBad, err := srv.Client().Do(reqBad)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := respBad.Body.Close(); closeErr != nil {
		t.Errorf("close respBad: %v", closeErr)
	}
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", respBad.StatusCode)
	}

	// 2. Authorized stream receives initial frame, release updates, keepalive, and cleans up on disconnect.
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := mustNewRequest(t, ctx1, http.MethodGet, srv.URL)
	req1.Header.Set("Authorization", "Bearer valid-client-token")
	resp1, err := srv.Client().Do(req1)
	if err != nil {
		cancel1()
		t.Fatal(err)
	}
	defer func() {
		if closeErr := resp1.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp1.StatusCode != http.StatusOK ||
		resp1.Header.Get("Content-Type") != "text/event-stream" ||
		resp1.Header.Get("Cache-Control") != "no-store" ||
		resp1.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("unexpected SSE headers: status=%d hdr=%+v", resp1.StatusCode, resp1.Header)
	}
	br1 := bufio.NewReader(resp1.Body)
	if frame, ok := readSSEFrame(t, br1, 2*time.Second); !ok || frame != "event: release\ndata: {\"latest\":2}\n\n" {
		t.Fatalf("initial frame = (%q, %v)", frame, ok)
	}

	// Broadcast release 3.
	latest.Store(3)
	wake.Release(3)
	if frame, ok := readSSEFrame(t, br1, 2*time.Second); !ok || frame != "event: release\ndata: {\"latest\":3}\n\n" {
		t.Fatalf("release 3 frame = (%q, %v)", frame, ok)
	}

	// Keepalive arrives on idle stream.
	if frame, ok := readSSEFrame(t, br1, 2*time.Second); !ok || frame != ": keepalive\n\n" {
		t.Fatalf("keepalive frame = (%q, %v)", frame, ok)
	}

	// Disconnect must clean up slot and subscriber with zero leaks.
	cancel1()
	if closeErr := resp1.Body.Close(); closeErr != nil {
		t.Errorf("close resp1: %v", closeErr)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return wake.OpenStreams() == 0 && wake.SubscriberCount() == 0
	}, "wake stream cleanup after client disconnect")

	// 3. Backpressure burst (> wakeBufCap) never blocks publisher and resyncs to latest.
	wake.keepalive = 10 * time.Second
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2 := mustNewRequest(t, ctx2, http.MethodGet, srv.URL)
	req2.Header.Set("Authorization", "Bearer valid-client-token")
	resp2, err := srv.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := resp2.Body.Close(); closeErr != nil {
			t.Errorf("close resp2: %v", closeErr)
		}
	}()
	br2 := bufio.NewReader(resp2.Body)
	_, _ = readSSEFrame(t, br2, 2*time.Second) // initial

	for n := uint64(4); n <= 100; n++ {
		latest.Store(n)
		wake.Release(n)
	}
	sawLatest := false
	for range 40 {
		frame, ok := readSSEFrame(t, br2, 2*time.Second)
		if !ok {
			t.Fatal("stream closed unexpectedly during burst")
		}
		if frame == "event: release\ndata: {\"latest\":100}\n\n" {
			sawLatest = true
			break
		}
	}
	if !sawLatest {
		t.Fatal("backpressure resync never delivered latest=100")
	}

	// 4. Unpairing immediately closes the stream and reclaims its slot.
	wake.Unpaired("client-1")
	closed := false
	for range 40 {
		if _, ok := readSSEFrame(t, br2, 2*time.Second); !ok {
			closed = true
			break
		}
	}
	if !closed {
		t.Fatal("expected stream EOF after Unpaired")
	}
	waitUntil(t, 2*time.Second, func() bool {
		return wake.OpenStreams() == 0 && wake.SubscriberCount() == 0
	}, "slot cleanup after Unpaired")

	// 5. Per-client limit (WakeMaxPerClient = 4) returns 429 with Retry-After: 60.
	openBodies := make([]io.Closer, 0, WakeMaxPerClient)
	cancels := make([]context.CancelFunc, 0, WakeMaxPerClient)
	for range WakeMaxPerClient {
		c, cancel := context.WithCancel(context.Background())
		r := mustNewRequest(t, c, http.MethodGet, srv.URL)
		r.Header.Set("Authorization", "Bearer valid-client-token")
		res, rErr := srv.Client().Do(r) //nolint:bodyclose // closed via openBodies slice after Stop
		if rErr != nil {
			cancel()
			t.Fatalf("stream open failed: %v", rErr)
		}
		if res.StatusCode != http.StatusOK {
			cancel()
			closeBody(t, res.Body)
			t.Fatalf("stream open status = %d, want 200", res.StatusCode)
		}
		openBodies = append(openBodies, res.Body)
		cancels = append(cancels, cancel)
	}
	req5 := mustNewRequest(t, context.Background(), http.MethodGet, srv.URL)
	req5.Header.Set("Authorization", "Bearer valid-client-token")
	resp5, err := srv.Client().Do(req5)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := resp5.Body.Close(); closeErr != nil {
		t.Errorf("close resp5: %v", closeErr)
	}
	if resp5.StatusCode != http.StatusTooManyRequests || resp5.Header.Get("Retry-After") != "60" {
		t.Fatalf("5th stream = (%d, Retry-After=%q), want (429, 60)", resp5.StatusCode, resp5.Header.Get("Retry-After"))
	}

	// 6. Stop closes all active streams and returns 503 for new ones.
	wake.Stop()
	for i := range cancels {
		cancels[i]()
		closeBody(t, openBodies[i])
	}
	waitUntil(t, 2*time.Second, func() bool {
		return wake.OpenStreams() == 0 && wake.SubscriberCount() == 0
	}, "cleanup after Stop")

	reqAfter := mustNewRequest(t, context.Background(), http.MethodGet, srv.URL)
	reqAfter.Header.Set("Authorization", "Bearer valid-client-token")
	respAfter, err := srv.Client().Do(reqAfter)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := respAfter.Body.Close(); closeErr != nil {
		t.Errorf("close respAfter: %v", closeErr)
	}
	if respAfter.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("after Stop status = %d, want 503", respAfter.StatusCode)
	}
}

func TestUIEventsTopicsHeadProbeBackpressureAndAllowLiveRefresh(t *testing.T) {
	auth := NewAuth()
	sessionTok := auth.SignIn("cred-1", "")
	cookieHdr := CookieName + "=" + sessionTok.Expose()

	ui := NewUIEvents()
	ui.Bump()
	ui.Bump()
	if ui.Current() != 2 {
		t.Fatalf("Current = %d, want 2", ui.Current())
	}

	deps := UIStreamDeps{
		PasskeyOnly: true,
		Auth:        auth,
	}
	srv := httptest.NewServer(CompressMiddleware(DefaultGzipEncoder())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ui.ServeHTTPStream(w, r, deps)
	})))
	defer srv.Close()

	// Unauthenticated GET & HEAD fail with 401.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := mustNewRequest(t, context.Background(), method, srv.URL+"/ui/events")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close unauth %s: %v", method, closeErr)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s unauth = %d, want 401", method, resp.StatusCode)
		}
	}

	// Authenticated HEAD probe succeeds and consumes zero slots.
	headReq := mustNewRequest(t, context.Background(), http.MethodHead, srv.URL+"/ui/events")
	headReq.Header.Set("Cookie", cookieHdr)
	headResp, err := srv.Client().Do(headReq)
	if err != nil {
		t.Fatal(err)
	}
	if closeErr := headResp.Body.Close(); closeErr != nil {
		t.Errorf("close headResp: %v", closeErr)
	}
	if headResp.StatusCode != http.StatusOK || ui.OpenStreams() != 0 {
		t.Fatalf("HEAD probe status=%d open=%d", headResp.StatusCode, ui.OpenStreams())
	}

	// Authenticated GET stream never compresses and receives initial gen + topic ticks.
	ctx, cancel := context.WithCancel(context.Background())
	req := mustNewRequest(t, ctx, http.MethodGet, srv.URL+"/ui/events")
	req.Header.Set("Cookie", cookieHdr)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.Header.Get("Content-Encoding") != "" {
		cancel()
		t.Fatalf("/ui/events must never compress, got %q", resp.Header.Get("Content-Encoding"))
	}
	br := bufio.NewReader(resp.Body)
	if frame, ok := readSSEFrame(t, br, 2*time.Second); !ok || frame != "event: state\ndata: {\"gen\":2}\n\n" {
		cancel()
		t.Fatalf("initial UI frame = (%q, %v)", frame, ok)
	}

	ui.BumpTopic(UITopicUpdateStatus)
	if frame, ok := readSSEFrame(t, br, 2*time.Second); !ok || frame != "event: state\ndata: {\"gen\":3,\"topic\":\"update_status\"}\n\n" {
		cancel()
		t.Fatalf("update_status frame = (%q, %v)", frame, ok)
	}
	ui.BumpTopic(UITopicBoard)
	if frame, ok := readSSEFrame(t, br, 2*time.Second); !ok || frame != "event: state\ndata: {\"gen\":4,\"topic\":\"board\"}\n\n" {
		cancel()
		t.Fatalf("board frame = (%q, %v)", frame, ok)
	}
	ui.BumpTopic(UITopicReview)
	if frame, ok := readSSEFrame(t, br, 2*time.Second); !ok || frame != "event: state\ndata: {\"gen\":5,\"topic\":\"review\"}\n\n" {
		cancel()
		t.Fatalf("review frame = (%q, %v)", frame, ok)
	}
	ui.BumpTopic(UITopicProposals)
	if frame, ok := readSSEFrame(t, br, 2*time.Second); !ok || frame != "event: state\ndata: {\"gen\":6,\"topic\":\"proposals\"}\n\n" {
		cancel()
		t.Fatalf("proposals frame = (%q, %v)", frame, ok)
	}

	cancel()
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Errorf("close UI resp: %v", closeErr)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return ui.OpenStreams() == 0 && ui.SubscriberCount() == 0
	}, "UI stream disconnect cleanup")

	// AllowLiveRefresh parity checks.
	for _, allowed := range []string{"/", "/skills", "/board", "/settings", "/machines", "/instructions/global/CLAUDE.md"} {
		if !AllowLiveRefresh(allowed) {
			t.Errorf("AllowLiveRefresh(%q) = false, want true", allowed)
		}
	}
	for _, blocked := range []string{
		"/skills/add-github", "/skills/tidy", "/signin", "/auth/app/approve/123",
		"/mcp/new", "/skills/private/foo/edit", "/instructions/global/CLAUDE.md/confirm",
	} {
		if AllowLiveRefresh(blocked) {
			t.Errorf("AllowLiveRefresh(%q) = true, want false", blocked)
		}
	}
}
