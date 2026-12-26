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

func TestRegisterLocalOriginWriteOnceAndDualOriginEnforcement(t *testing.T) {
	const (
		hub            = "https://hub.example.ts.net:7443"
		localOrigin    = "http://127.0.0.1:41234"
		artifactOrigin = "http://127.0.0.1:45678"
	)
	localBase := "/" + strings.Repeat("0123456789abcdef", 4)
	artifactBase := "/" + strings.Repeat("fedcba9876543210", 4)

	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")

	var callbackReg *LocalOriginRegistration
	srv, token, err := NewServerWithConfig(ServerConfig{
		SocketDir: ipcDir,
		Mode:      policy.ModeHub,
		HubOrigin: hub,
		OnRegisterLocalOrigin: func(reg LocalOriginRegistration) {
			cp := reg
			callbackReg = &cp
		},
		Handler: func(method, _ string, _ json.RawMessage) (any, error) {
			return map[string]string{"method": method}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig: %v", err)
	}
	defer closeQuiet(srv)

	// Bootstrap carries InitialLocalPath and Home without leaking Home or Token in String/GoString.
	rPipe, err := NewBootstrapPipe(Bootstrap{
		IPCSocket:        srv.SocketPath(),
		Token:            token,
		HubOrigin:        hub,
		InitialURL:       hub + "/",
		InitialLocalPath: "/skills",
		Home:             "/secret/user/home",
	})
	if err != nil {
		t.Fatalf("NewBootstrapPipe: %v", err)
	}
	cfg := readBootstrapFromPipe(t, rPipe)
	if cfg.InitialLocalPath != "/skills" || cfg.Home != "/secret/user/home" {
		t.Fatalf("Bootstrap fields lost: InitialLocalPath=%q Home=%q", cfg.InitialLocalPath, cfg.Home)
	}
	if strings.Contains(fmt.Sprintf("%#v", cfg), "/secret/user/home") {
		t.Error("Bootstrap GoString leaked Home path")
	}

	client := NewClient(cfg)
	defer client.Close()

	// Invalid registrations are rejected fail-closed by daemon before registration locks.
	invalidRegs := []LocalOriginRegistration{
		{LocalOrigin: "https://127.0.0.1:41234", LocalBase: localBase},
		{LocalOrigin: "http://localhost:41234", LocalBase: localBase},
		{LocalOrigin: "http://127.0.0.1:0", LocalBase: localBase},
		{LocalOrigin: "http://127.0.0.1:41234/path", LocalBase: localBase},
		{LocalOrigin: localOrigin, LocalBase: "/short"},
		{LocalOrigin: localOrigin, LocalBase: "/" + strings.Repeat("A", 64)},
		{LocalOrigin: localOrigin, LocalBase: localBase, ArtifactOrigin: artifactOrigin},
		{LocalOrigin: localOrigin, LocalBase: localBase, ArtifactOrigin: localOrigin, ArtifactBase: artifactBase},
	}
	for _, bad := range invalidRegs {
		raw, mErr := json.Marshal(bad)
		if mErr != nil {
			t.Fatalf("json.Marshal(bad): %v", mErr)
		}
		if resp, rErr := client.CallRaw(RegisterLocalOriginMethod, "", raw); rErr == nil || resp.OK || resp.Code != "security_error" {
			t.Errorf("invalid register_local_origin(%+v) = (%+v, %v), want security_error", bad, resp, rErr)
		}
	}

	// Before valid registration, server reports unregistered and local URLs are refused.
	if _, _, ok := srv.LocalOrigin(); ok {
		t.Fatal("srv.LocalOrigin() = ok before valid registration")
	}
	if resp, rErr := client.CallRaw("get_update_status", localOrigin+localBase+"/skills", nil); rErr == nil || resp.OK {
		t.Fatalf("local RPC accepted before registration: (%+v, %v)", resp, rErr)
	}

	// First valid registration succeeds.
	if err := client.RegisterLocalOrigin(LocalOriginRegistration{
		LocalOrigin:    localOrigin,
		LocalBase:      localBase,
		ArtifactOrigin: artifactOrigin,
		ArtifactBase:   artifactBase,
	}); err != nil {
		t.Fatalf("RegisterLocalOrigin failed: %v", err)
	}
	gotLO, gotLB, ok := srv.LocalOrigin()
	if !ok || gotLO != localOrigin || gotLB != localBase {
		t.Fatalf("srv.LocalOrigin() = (%q, %q, %v), want (%q, %q, true)", gotLO, gotLB, ok, localOrigin, localBase)
	}
	gotAO, gotAB, aOK := srv.ArtifactOrigin()
	if !aOK || gotAO != artifactOrigin || gotAB != artifactBase {
		t.Fatalf("srv.ArtifactOrigin() = (%q, %q, %v), want (%q, %q, true)", gotAO, gotAB, aOK, artifactOrigin, artifactBase)
	}
	if callbackReg == nil || callbackReg.LocalOrigin != localOrigin || callbackReg.ArtifactOrigin != artifactOrigin {
		t.Fatalf("OnRegisterLocalOrigin callback got %+v", callbackReg)
	}

	// Duplicate / re-registration attempt MUST fail closed and preserve original values.
	otherBase := "/" + strings.Repeat("1111222233334444", 4)
	dupRaw, mErr := json.Marshal(LocalOriginRegistration{
		LocalOrigin: "http://127.0.0.1:49999",
		LocalBase:   otherBase,
	})
	if mErr != nil {
		t.Fatalf("json.Marshal(dup): %v", mErr)
	}
	if resp, rErr := client.CallRaw(RegisterLocalOriginMethod, "", dupRaw); rErr == nil || resp.OK || resp.Code != "security_error" {
		t.Fatalf("duplicate register_local_origin accepted: (%+v, %v)", resp, rErr)
	}
	if err := client.RegisterLocalOrigin(LocalOriginRegistration{
		LocalOrigin: localOrigin,
		LocalBase:   localBase,
	}); err == nil {
		t.Fatal("second RegisterLocalOrigin succeeded, want error")
	}
	gotLO2, gotLB2, _ := srv.LocalOrigin()
	if gotLO2 != localOrigin || gotLB2 != localBase {
		t.Fatalf("duplicate registration mutated stored origin: (%q, %q)", gotLO2, gotLB2)
	}

	// Post-registration allowed dual-origin RPCs succeed.
	allowedCalls := []struct {
		method string
		url    string
	}{
		{"get_status", localOrigin + localBase + policy.ThisMachinePath},
		{"install_linux_passkey_helper", localOrigin + localBase + policy.ThisMachinePath},
		{"get_update_status", localOrigin + localBase + "/skills"},
		{"open_hub", localOrigin + localBase + "/skills"},
		{"local_reachability", localOrigin + localBase + "/skills"},
		{"open_local", hub + "/skills"},
		{"passkey_status", hub + "/signin"},
	}
	for _, tc := range allowedCalls {
		resp, callErr := client.Call(tc.method, tc.url, nil)
		if callErr != nil || !resp.OK {
			t.Errorf("client.Call(%q, %q) = (%+v, %v), want OK", tc.method, tc.url, resp, callErr)
		}
	}

	// Post-registration denied RPCs fail closed on BOTH client and daemon.
	deniedCalls := []struct {
		method string
		url    string
	}{
		{"passkey_status", localOrigin + localBase + "/"},
		{"passkey_create", localOrigin + localBase + "/"},
		{"passkey_get", localOrigin + localBase + "/"},
		{"get_status", localOrigin + localBase + "/skills"},
		{"install_linux_passkey_helper", localOrigin + localBase + "/settings"},
		{"pair_machine", localOrigin + localBase + "/"},
		{"setup_local_hub", localOrigin + localBase + "/"},
		{"get_update_status", artifactOrigin + artifactBase + "/index.html"},
		{"get_status", artifactOrigin + artifactBase + policy.ThisMachinePath},
		{"open_hub", artifactOrigin + artifactBase + "/"},
		{"passkey_get", artifactOrigin + artifactBase + "/"},
	}
	for _, tc := range deniedCalls {
		if r, e := client.Call(tc.method, tc.url, nil); e == nil || r.OK {
			t.Errorf("client.Call(%q, %q) succeeded, want refusal", tc.method, tc.url)
		}
		if r, e := client.CallRaw(tc.method, tc.url, nil); e == nil || r.OK || r.Code != "security_error" {
			t.Errorf("daemon CallRaw(%q, %q) = (%+v, %v), want security_error", tc.method, tc.url, r, e)
		}
	}

	// EventLocalSynced ("local_synced") delivers cleanly over Subscribe.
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

func TestRegisterLocalOriginForbiddenInModeMain(t *testing.T) {
	tmp := shortTempDir(t)
	ipcDir := filepath.Join(tmp, "ipc")
	srv, token, err := NewServerWithConfig(ServerConfig{
		SocketDir:  ipcDir,
		Mode:       policy.ModeMain,
		MainOrigin: "http://127.0.0.1:41111",
		Handler: func(_, _ string, _ json.RawMessage) (any, error) {
			return map[string]bool{"ok": true}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServerWithConfig(ModeMain): %v", err)
	}
	defer closeQuiet(srv)

	client := NewClient(Bootstrap{
		IPCSocket:  srv.SocketPath(),
		Token:      token,
		WindowMode: policy.ModeMain,
		MainOrigin: "http://127.0.0.1:41111",
	})
	defer client.Close()

	raw, mErr := json.Marshal(LocalOriginRegistration{
		LocalOrigin: "http://127.0.0.1:41234",
		LocalBase:   "/" + strings.Repeat("a", 64),
	})
	if mErr != nil {
		t.Fatalf("json.Marshal: %v", mErr)
	}
	if resp, rErr := client.CallRaw(RegisterLocalOriginMethod, "", raw); rErr == nil || resp.OK || resp.Code != "security_error" {
		t.Fatalf("register_local_origin in ModeMain = (%+v, %v), want security_error", resp, rErr)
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
