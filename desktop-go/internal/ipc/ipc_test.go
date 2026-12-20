//go:build unix

package ipc

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIPCBootstrapPipeAuthAndOriginEnforcement(t *testing.T) {
	const hub = "https://hub.example.ts.net:7443"
	tmp := t.TempDir()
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
	gotCfg, err := ReadBootstrapFD(rPipe.Fd())
	if err != nil {
		t.Fatalf("ReadBootstrapFD: %v", err)
	}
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
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Lstat(srv.SocketPath()); !os.IsNotExist(err) {
		t.Errorf("ipc socket still present after Close: %v", err)
	}
}
