//go:build unix

package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			t.Logf("remove temp dir: %v", rmErr)
		}
	})
	return dir
}

func readBootstrapFromPipe(t *testing.T, rPipe *os.File) Bootstrap {
	t.Helper()
	dupFD, err := syscall.Dup(int(rPipe.Fd()))
	if err != nil {
		t.Fatalf("dup bootstrap pipe fd: %v", err)
	}
	closeQuiet(rPipe)
	cfg, err := ReadBootstrapFD(uintptr(dupFD))
	if err != nil {
		t.Fatalf("ReadBootstrapFD: %v", err)
	}
	return cfg
}

func TestIPCBootstrapPipeAuthAndOriginEnforcement(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")

	srv, token, err := NewServer(ipcDir, hub, func(method, _ string, _ json.RawMessage) (any, error) {
		switch method {
		case "get_status":
			return map[string]any{"paired": true, "hub": hub}, nil
		case "get_update_status":
			return map[string]any{"state": "up-to-date"}, nil
		default:
			return nil, errors.New("unexpected method")
		}
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer closeQuiet(srv)

	// Verify 0600 socket permissions.
	info, err := os.Lstat(srv.SocketPath())
	if err != nil {
		t.Fatalf("lstat ipc sock: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("ipc socket mode = %04o, want 0600", info.Mode().Perm())
	}

	// Pass ephemeral 256-bit token via inherited pipe fd (never argv/env).
	rPipe, err := NewBootstrapPipe(Bootstrap{
		IPCSocket:   srv.SocketPath(),
		Token:       token,
		HubOrigin:   hub,
		InitialURL:  hub + "/_desktop/this-machine",
		BackendName: "encrypted-vault",
	})
	if err != nil {
		t.Fatalf("NewBootstrapPipe: %v", err)
	}
	gotCfg := readBootstrapFromPipe(t, rPipe)
	if gotCfg.Token != token || gotCfg.IPCSocket != srv.SocketPath() {
		t.Fatalf("bootstrap mismatch: %+v", gotCfg)
	}

	client := NewClient(gotCfg)

	// 1. Valid get_status on /_desktop/this-machine succeeds.
	resp, err := client.Call("get_status", hub+"/_desktop/this-machine", nil)
	if err != nil || !resp.OK {
		t.Fatalf("get_status on this-machine failed: (%+v, %v)", resp, err)
	}
	if !strings.Contains(string(resp.Result), `"paired":true`) {
		t.Errorf("unexpected result: %s", resp.Result)
	}

	// 2. Valid get_update_status on / succeeds.
	resp, err = client.Call("get_update_status", hub+"/", nil)
	if err != nil || !resp.OK {
		t.Fatalf("get_update_status on / failed: (%+v, %v)", resp, err)
	}

	// 3. Invalid bearer token is rejected fail-closed by the daemon.
	badClient := NewClient(Bootstrap{
		IPCSocket: srv.SocketPath(),
		Token:     strings.Repeat("0", 64),
		HubOrigin: hub,
	})
	resp, err = badClient.CallRaw("get_update_status", hub+"/", nil)
	if err == nil || resp.OK || resp.Code != "security_error" {
		t.Fatalf("invalid token accepted: (%+v, %v)", resp, err)
	}

	// 4. Blocked artifact/preview paths and external origins are refused BOTH by client AND daemon.
	blockedCases := []struct {
		method string
		url    string
	}{
		{"get_status", hub + "/"},
		{"get_update_status", hub + "/a/foo"},
		{"get_update_status", hub + "/%2561/foo"},
		{"get_update_status", hub + "/s/share-tok"},
		{"get_update_status", hub + "/board/preview/m1/shot.png"},
		{"get_update_status", "https://evil.example/"},
		{"passkey_get", hub + "/a/evil"},
	}
	for _, tc := range blockedCases {
		if r, e := client.Call(tc.method, tc.url, nil); e == nil || r.OK {
			t.Errorf("client.Call(%q, %q) succeeded, want refusal", tc.method, tc.url)
		}
		if r, e := client.CallRaw(tc.method, tc.url, nil); e == nil || r.OK || r.Code != "security_error" {
			t.Errorf("daemon CallRaw(%q, %q) = (%+v, %v), want security_error", tc.method, tc.url, r, e)
		}
	}

	// 5. Close unlinks private IPC socket cleanly.
	client.Close()
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(srv.SocketPath()); !os.IsNotExist(err) {
		t.Errorf("ipc socket still present after Close: %v", err)
	}
}

func TestIPCTokenRedactionAndZeroing(t *testing.T) {
	const (
		hub         = "https://hub.example.ts.net:7443"
		secretToken = "deadbeef0123456789abcdefdeadbeef0123456789abcdefdeadbeef01234567"
	)

	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")
	srv, srvToken, err := NewServer(ipcDir, hub, func(_, _ string, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer closeQuiet(srv)

	boot := Bootstrap{
		IPCSocket:   srv.SocketPath(),
		Token:       secretToken,
		HubOrigin:   hub,
		InitialURL:  hub + "/",
		BackendName: "encrypted-vault",
	}
	req := Request{
		Token:  secretToken,
		Method: "get_status",
		URL:    hub + "/_desktop/this-machine",
	}
	client := NewClient(boot)

	checkRedacted := func(label, secret string, val any) {
		t.Helper()
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			out := fmt.Sprintf(verb, val)
			if strings.Contains(out, secret) {
				t.Errorf("%s formatted with %s leaked secret token: %s", label, verb, out)
			}
			if !strings.Contains(out, "[REDACTED]") {
				t.Errorf("%s formatted with %s missing [REDACTED]: %s", label, verb, out)
			}
		}
	}

	// Verify both value AND pointer forms for Bootstrap, Request, Client, and Server.
	checkRedacted("Bootstrap", secretToken, boot)
	checkRedacted("*Bootstrap", secretToken, &boot)
	checkRedacted("Request", secretToken, req)
	checkRedacted("*Request", secretToken, &req)
	checkRedacted("Client", secretToken, *client)
	checkRedacted("*Client", secretToken, client)
	checkRedacted("Server", srvToken, *srv)
	checkRedacted("*Server", srvToken, srv)

	// Verify Client.Close() zeros the underlying token slice.
	tokenSlice := client.token
	client.Close()
	for i, b := range tokenSlice {
		if b != 0 {
			t.Fatalf("Client.Close did not zero token byte %d (got %d)", i, b)
		}
	}
	if client.token != nil {
		t.Error("Client.Close did not nil client.token")
	}
}

func TestNewServerRejectsPermissiveSocketDir(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	tmp := shortTempDir(t)
	badDir := filepath.Join(tmp, "wide")
	if err := os.Mkdir(badDir, 0o755); err != nil { // #nosec G301 -- intentionally testing refusal of 0755 dir
		t.Fatal(err)
	}
	if err := os.Chmod(badDir, 0o755); err != nil { // #nosec G302 -- intentionally testing refusal of 0755 dir
		t.Fatal(err)
	}
	if _, _, err := NewServer(badDir, hub, func(_, _ string, _ json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	}); err == nil {
		t.Fatal("NewServer accepted 0755 socketDir, want refusal")
	}
}

func TestEventLocalSyncedAndBootstrapHome(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"

	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")

	srv, token, err := NewServerWithConfig(ServerConfig{
		SocketDir: ipcDir,
		Mode:      policy.ModeHub,
		HubOrigin: hub,
		Handler: func(method, _ string, _ json.RawMessage) (any, error) {
			return map[string]string{"method": method}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig: %v", err)
	}
	defer closeQuiet(srv)

	rPipe, err := NewBootstrapPipe(Bootstrap{
		IPCSocket:  srv.SocketPath(),
		Token:      token,
		HubOrigin:  hub,
		InitialURL: hub + "/skills",
		Home:       "/secret/user/home",
	})
	if err != nil {
		t.Fatalf("NewBootstrapPipe: %v", err)
	}
	cfg := readBootstrapFromPipe(t, rPipe)
	if cfg.Home != "/secret/user/home" {
		t.Fatalf("Bootstrap.Home lost: %q", cfg.Home)
	}
	if strings.Contains(fmt.Sprintf("%#v", cfg), "/secret/user/home") {
		t.Error("Bootstrap GoString leaked Home path")
	}

	client := NewClient(cfg)
	defer client.Close()

	if EventLocalSynced != "local_synced" {
		t.Fatalf("EventLocalSynced = %q, want local_synced", EventLocalSynced)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	evCh := make(chan ControlEvent, 1)
	go func() {
		if subErr := client.Subscribe(ctx, func(ev ControlEvent) {
			evCh <- ev
		}); subErr != nil {
			_ = subErr
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !srv.HasSubscriber() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.SendEvent(ControlEvent{Kind: EventLocalSynced}) {
		t.Fatal("SendEvent(EventLocalSynced) returned false")
	}
	select {
	case got := <-evCh:
		if got.Kind != EventLocalSynced {
			t.Fatalf("got event kind %q, want %q", got.Kind, EventLocalSynced)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for EventLocalSynced")
	}
}

func TestClientConcurrentCallSubscribeAndCloseRace(t *testing.T) {
	const mainOrigin = "http://127.0.0.1:1"
	const promptURL = mainOrigin + "/passkey-prompt.html"

	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")
	srv, token, err := NewServerWithConfig(ServerConfig{
		SocketDir:  ipcDir,
		Mode:       policy.ModePasskeyPrompt,
		MainOrigin: mainOrigin,
		Handler: func(_, _ string, _ json.RawMessage) (any, error) {
			return map[string]bool{"ok": true}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig: %v", err)
	}
	defer closeQuiet(srv)

	for i := range 12 {
		client := NewClient(Bootstrap{
			IPCSocket:  srv.SocketPath(),
			Token:      token,
			WindowMode: policy.ModePasskeyPrompt,
			MainOrigin: mainOrigin,
		})
		ctx, cancel := context.WithCancel(context.Background())

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			if subErr := client.Subscribe(ctx, func(ControlEvent) {}); subErr != nil {
				_ = subErr
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				if _, callErr := client.CallRaw("passkey_prompt_info", promptURL, nil); callErr != nil {
					_ = callErr
				}
			}
		}()
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i%3) * time.Millisecond)
			client.Close()
			cancel()
		}()
		wg.Wait()

		if _, callErr := client.CallRaw("passkey_prompt_info", promptURL, nil); callErr == nil {
			t.Fatalf("iter %d: CallRaw succeeded after Close, want error", i)
		}
		if subErr := client.Subscribe(context.Background(), nil); subErr == nil {
			t.Fatalf("iter %d: Subscribe succeeded after Close, want error", i)
		}
	}
}
