package tailscale_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/tailscale"
)

func currentEUID(t *testing.T) uint32 {
	t.Helper()
	uid := os.Geteuid()
	if uid < 0 || int64(uid) > math.MaxUint32 {
		t.Fatalf("unexpected euid %d", uid)
	}
	// Bounds checked against [0, math.MaxUint32] above.
	return uint32(uid) // #nosec G115
}

func TestExtractLoginDirectCases(t *testing.T) {
	newReq := func(headers map[string][]string) *http.Request {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://hub.internal/", nil)
		if err != nil {
			t.Fatalf("NewRequestWithContext: %v", err)
		}
		for k, vals := range headers {
			req.Header[k] = vals
		}
		return req
	}

	// Happy path: matching UID + valid login.
	req := newReq(map[string][]string{tailscale.LoginHeader: {"owner@example.com"}})
	got, err := tailscale.ExtractLogin(req, 0, true, tailscale.DefaultServeUID)
	if err != nil || got != "owner@example.com" {
		t.Fatalf("ExtractLogin(valid) = (%q, %v), want (owner@example.com, nil)", got, err)
	}

	// Non-canonical lowercase header key also works.
	reqLower := newReq(map[string][]string{"tailscale-user-login": {"alice@github"}})
	got, err = tailscale.ExtractLogin(reqLower, 1000, true, 1000)
	if err != nil || got != "alice@github" {
		t.Fatalf("ExtractLogin(lowercase header) = (%q, %v), want (alice@github, nil)", got, err)
	}

	// Missing peer UID fails closed.
	if _, noUIDErr := tailscale.ExtractLogin(req, 0, false, 0); !errors.Is(noUIDErr, tailscale.ErrNotTailscaled) {
		t.Fatalf("ExtractLogin(no peer UID) err = %v, want ErrNotTailscaled", noUIDErr)
	}

	// Wrong peer UID fails closed and records observed UID.
	_, err = tailscale.ExtractLogin(req, 1000, true, 0)
	var notTSErr *tailscale.NotTailscaledError
	if !errors.As(err, &notTSErr) || !notTSErr.HasUID || notTSErr.UID != 1000 {
		t.Fatalf("ExtractLogin(wrong UID) err = %v, want NotTailscaledError{UID:1000, HasUID:true}", err)
	}

	// Funnel header rejected even when empty or non-canonical casing.
	funnelCases := []map[string][]string{
		{tailscale.LoginHeader: {"owner@example.com"}, tailscale.FunnelHeader: {"?1"}},
		{tailscale.LoginHeader: {"owner@example.com"}, tailscale.FunnelHeader: {""}},
		{tailscale.LoginHeader: {"owner@example.com"}, "tailscale-funnel-request": {""}},
		{tailscale.LoginHeader: {"owner@example.com"}, "tailscale-funnel-request": nil},
	}
	for i, hdrs := range funnelCases {
		if _, err := tailscale.ExtractLogin(newReq(hdrs), 0, true, 0); !errors.Is(err, tailscale.ErrFunnel) {
			t.Fatalf("funnel case %d err = %v, want ErrFunnel", i, err)
		}
	}

	// Multiple Tailscale-User-Login headers rejected (both same-key and mixed-case keys).
	dupSame := newReq(map[string][]string{tailscale.LoginHeader: {"a@example.com", "b@example.com"}})
	if _, err := tailscale.ExtractLogin(dupSame, 0, true, 0); !errors.Is(err, tailscale.ErrSeveralLogins) {
		t.Fatalf("ExtractLogin(duplicate same key) err = %v, want ErrSeveralLogins", err)
	}
	dupMixed := newReq(map[string][]string{
		tailscale.LoginHeader:  {"a@example.com"},
		"tailscale-user-login": {"b@example.com"},
	})
	if _, err := tailscale.ExtractLogin(dupMixed, 0, true, 0); !errors.Is(err, tailscale.ErrSeveralLogins) {
		t.Fatalf("ExtractLogin(duplicate mixed key) err = %v, want ErrSeveralLogins", err)
	}

	// Missing, empty, whitespace-only, or non-ASCII/control login rejected.
	badLogins := []map[string][]string{
		{},
		{tailscale.LoginHeader: {""}},
		{tailscale.LoginHeader: {"   \t  "}},
		{tailscale.LoginHeader: {"user\x00@example.com"}},
		{tailscale.LoginHeader: {"user\r\n@example.com"}},
		{tailscale.LoginHeader: {"user\x7f@example.com"}},
		{tailscale.LoginHeader: {"üser@example.com"}},
	}
	for i, hdrs := range badLogins {
		if _, err := tailscale.ExtractLogin(newReq(hdrs), 0, true, 0); !errors.Is(err, tailscale.ErrNoLogin) {
			t.Fatalf("bad login case %d err = %v, want ErrNoLogin", i, err)
		}
	}

	// Nil request fails closed.
	if _, err := tailscale.ExtractLogin(nil, 0, true, 0); !errors.Is(err, tailscale.ErrNoLogin) {
		t.Fatalf("ExtractLogin(nil req) err = %v, want ErrNoLogin", err)
	}
}

func TestUnixSocketRealPeerUIDAndHTTPServerConnContext(t *testing.T) {
	ctx := context.Background()
	// Keep Unix socket path well under macOS's 104-byte sun_path limit.
	sockDir, err := os.MkdirTemp("/tmp", "mt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(sockDir); rmErr != nil {
			t.Errorf("RemoveAll(%q): %v", sockDir, rmErr)
		}
	})
	sockPath := filepath.Join(sockDir, "hub.sock")
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		t.Fatalf("Listen(unix): %v", err)
	}
	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("close unix listener: %v", closeErr)
		}
	})

	myUID := currentEUID(t)
	serve := tailscale.NewServe(myUID)

	var (
		gotLogin   string
		gotErr     error
		gotPeerUID uint32
		gotHasUID  bool
	)

	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext:       tailscale.ConnContext,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPeerUID, gotHasUID = tailscale.PeerUIDFromContext(r.Context())
			gotLogin, gotErr = serve.Login(r)
			if gotErr != nil {
				http.Error(w, gotErr.Error(), http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			if _, writeErr := io.WriteString(w, gotLogin); writeErr != nil {
				t.Errorf("write response: %v", writeErr)
			}
		}),
	}

	serveErrCh := make(chan error, 1)
	go func() {
		if sErr := srv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			serveErrCh <- sErr
		}
		close(serveErrCh)
	}()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if sErr := srv.Shutdown(shutCtx); sErr != nil {
			t.Errorf("Shutdown: %v", sErr)
		}
		if sErr := <-serveErrCh; sErr != nil {
			t.Errorf("Serve: %v", sErr)
		}
	})

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	t.Cleanup(client.CloseIdleConnections)

	send := func(headers map[string][]string) (int, string) {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/check", nil)
		if reqErr != nil {
			t.Fatalf("NewRequestWithContext: %v", reqErr)
		}
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Fatalf("client.Do: %v", doErr)
		}
		body, readErr := io.ReadAll(resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatalf("Body.Close: %v", closeErr)
		}
		if readErr != nil {
			t.Fatalf("ReadAll: %v", readErr)
		}
		return resp.StatusCode, string(body)
	}

	// 1. Valid login from matching real kernel peer UID.
	status, body := send(map[string][]string{tailscale.LoginHeader: {"owner@github"}})
	if status != http.StatusOK || body != "owner@github" {
		t.Fatalf("valid request: status=%d body=%q err=%v", status, body, gotErr)
	}
	if !gotHasUID || gotPeerUID != myUID {
		t.Fatalf("kernel peer UID = (%d, %v), want (%d, true)", gotPeerUID, gotHasUID, myUID)
	}

	// 2. Funnel header (even empty) rejected over real Unix socket.
	status, _ = send(map[string][]string{
		tailscale.LoginHeader:  {"owner@github"},
		tailscale.FunnelHeader: {""},
	})
	if status != http.StatusUnauthorized || !errors.Is(gotErr, tailscale.ErrFunnel) {
		t.Fatalf("funnel request: status=%d err=%v, want 401/ErrFunnel", status, gotErr)
	}

	// 3. Duplicate login headers rejected over real Unix socket.
	status, _ = send(map[string][]string{
		tailscale.LoginHeader: {"owner@github", "other@github"},
	})
	if status != http.StatusUnauthorized || !errors.Is(gotErr, tailscale.ErrSeveralLogins) {
		t.Fatalf("duplicate header request: status=%d err=%v, want 401/ErrSeveralLogins", status, gotErr)
	}

	// 4. Empty login header rejected over real Unix socket.
	status, _ = send(map[string][]string{
		tailscale.LoginHeader: {"   "},
	})
	if status != http.StatusUnauthorized || !errors.Is(gotErr, tailscale.ErrNoLogin) {
		t.Fatalf("empty login request: status=%d err=%v, want 401/ErrNoLogin", status, gotErr)
	}

	// 5. Wrong expected UID rejects the real Unix socket connection.
	otherUID := myUID + 1
	wrongServe := tailscale.NewServe(otherUID)
	fakeReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	fakeReq.Header.Set(tailscale.LoginHeader, "owner@github")
	if _, err := wrongServe.LoginWithPeer(fakeReq, tailscale.PeerWithUID(myUID)); !errors.Is(err, tailscale.ErrNotTailscaled) {
		t.Fatalf("wrongServe.LoginWithPeer err = %v, want ErrNotTailscaled", err)
	}
}

func TestTCPConnectionFailsClosed(t *testing.T) {
	ctx := context.Background()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen(tcp): %v", err)
	}
	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("close tcp listener: %v", closeErr)
		}
	})

	myUID := currentEUID(t)
	serve := tailscale.NewServe(myUID)

	var (
		gotErr    error
		gotHasUID bool
	)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext:       tailscale.ConnContext,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, gotHasUID = tailscale.PeerUIDFromContext(r.Context())
			_, gotErr = serve.Login(r)
			if gotErr != nil {
				http.Error(w, gotErr.Error(), http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		}),
	}

	serveErrCh := make(chan error, 1)
	go func() {
		if sErr := srv.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			serveErrCh <- sErr
		}
		close(serveErrCh)
	}()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if sErr := srv.Shutdown(shutCtx); sErr != nil {
			t.Errorf("Shutdown: %v", sErr)
		}
		if sErr := <-serveErrCh; sErr != nil {
			t.Errorf("Serve: %v", sErr)
		}
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set(tailscale.LoginHeader, "spoofed@github")

	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do(tcp): %v", err)
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Fatalf("Body.Close: %v", closeErr)
	}

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("TCP request status = %d, want 401", resp.StatusCode)
	}
	if gotHasUID {
		t.Fatal("TCP connection reported a peer UID, want fail-closed (false)")
	}
	if !errors.Is(gotErr, tailscale.ErrNotTailscaled) {
		t.Fatalf("TCP request err = %v, want ErrNotTailscaled", gotErr)
	}

	// Direct PeerUID(nil) also fails closed.
	if uid, ok := tailscale.PeerUID(nil); ok || uid != 0 {
		t.Fatalf("PeerUID(nil) = (%d, %v), want (0, false)", uid, ok)
	}
}
