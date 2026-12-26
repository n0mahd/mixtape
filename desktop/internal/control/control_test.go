//go:build unix

package control

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func TestResolveSocketPath(t *testing.T) {
	if got := ResolveSocketPath("/home/u", "/run/user/1000", "/home/u/.state"); got != "/run/user/1000/mixtape-desktop.sock" {
		t.Errorf("got %q", got)
	}
	if got := ResolveSocketPath("/home/u", "relative", "/home/u/.state"); got != "/home/u/.state/mixtape-desktop/control.sock" {
		t.Errorf("got %q", got)
	}
	if got := ResolveSocketPath("/home/u", "", ""); got != "/home/u/.local/state/mixtape-desktop/control.sock" {
		t.Errorf("got %q", got)
	}
}

func TestParseCommandSecurity(t *testing.T) {
	cmd, err := ParseCommand("open\n")
	if err != nil || cmd.Kind != KindOpen || cmd.Path != "/" {
		t.Fatalf("ParseCommand(open) = (%+v, %v)", cmd, err)
	}

	cmd, err = ParseCommand("open /_desktop/this-machine\r\n")
	if err != nil || cmd.Kind != KindOpen || cmd.Path != "/_desktop/this-machine" {
		t.Fatalf("ParseCommand(open path) = (%+v, %v)", cmd, err)
	}

	cmd, err = ParseCommand("pair mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d\n")
	if err != nil || cmd.Kind != KindPair || cmd.Pair.Hub != "https://hub.example.ts.net:7443" || cmd.Pair.Code != "K7QF-9XMR2D" {
		t.Fatalf("ParseCommand(pair) = (%+v, %v)", cmd, err)
	}

	oversized := "open /" + strings.Repeat("a", MaxCommandBytes) + "\n"
	for _, bad := range []string{
		"",
		oversized,
		"open /../etc/passwd\n",
		"open //evil.example/a\n",
		"open /a?x=1\n",
		"open /a\x00b\n",
		"exec /bin/sh\n",
		"pair http://evil.example\n",
	} {
		if _, err := ParseCommand(bad); err == nil {
			t.Errorf("ParseCommand(%q) succeeded, want error", bad)
		}
	}
}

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

func TestControlServerRoundTripPermissionsAndSymlinkRefusal(t *testing.T) {
	tmp := shortTempDir(t)
	sockDir := filepath.Join(tmp, "rt")
	sockPath := filepath.Join(sockDir, "mixtape-desktop.sock")

	received := make(chan Command, 4)
	srv, err := Listen(sockPath, func(cmd Command) {
		received <- cmd
	})
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	defer closeQuiet(srv)

	// Verify 0700 parent dir and 0600 socket permissions.
	dirInfo, err := os.Lstat(sockDir)
	if err != nil {
		t.Fatalf("lstat dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("parent dir mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("lstat sock: %v", err)
	}
	if sockInfo.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %04o, want 0600", sockInfo.Mode().Perm())
	}

	// Open command roundtrip.
	if !TryActivate(sockPath, Command{Kind: KindOpen, Path: "/_desktop/this-machine"}) {
		t.Fatal("TryActivate(open) returned false")
	}
	select {
	case got := <-received:
		if got.Kind != KindOpen || got.Path != "/_desktop/this-machine" {
			t.Fatalf("got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for open command")
	}

	// Pair command roundtrip.
	if !TryActivate(sockPath, Command{Kind: KindPair, Pair: policy.PairInput{Hub: "https://hub.example.ts.net:7443", Code: "K7QF-9XMR2D"}}) {
		t.Fatal("TryActivate(pair) returned false")
	}
	select {
	case got := <-received:
		if got.Kind != KindPair || got.Pair.Hub != "https://hub.example.ts.net:7443" || got.Pair.Code != "K7QF-9XMR2D" {
			t.Fatalf("got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for pair command")
	}

	// Oversized raw wire command (>512 bytes) must be rejected with "err\n".
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(context.Background(), "unix", sockPath)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, werr := conn.Write([]byte("open /" + strings.Repeat("a", MaxCommandBytes+10) + "\n")); werr != nil {
		t.Fatalf("write oversized: %v", werr)
	}
	var resp [16]byte
	n, rerr := conn.Read(resp[:])
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		t.Fatalf("read oversized resp: %v", rerr)
	}
	closeQuiet(conn)
	if string(resp[:n]) != "err\n" {
		t.Errorf("oversized command response = %q, want %q", string(resp[:n]), "err\n")
	}

	// Second listener on live socket must be refused.
	if _, err := Listen(sockPath, func(Command) {}); err == nil {
		t.Error("second Listen on live socket succeeded, want error")
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := os.Lstat(sockPath); !os.IsNotExist(err) {
		t.Errorf("socket file still exists after Close: %v", err)
	}

	// Symlink at socket path must be refused.
	target := filepath.Join(tmp, "victim")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	symSock := filepath.Join(sockDir, "sym.sock")
	if err := os.Symlink(target, symSock); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(symSock, func(Command) {}); err == nil {
		t.Error("Listen replaced symlink, want refusal")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" { // #nosec G304 -- test temp file
		t.Errorf("symlink target altered: %q, %v", string(data), err)
	}

	// Symlink parent directory must be refused.
	symDir := filepath.Join(tmp, "sym-parent")
	if err := os.Symlink(sockDir, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(symDir, "test.sock"), func(Command) {}); err == nil {
		t.Error("Listen accepted symlink parent dir, want refusal")
	}

	// Regular file at socket path must be refused.
	regPath := filepath.Join(sockDir, "regular.sock")
	if err := os.WriteFile(regPath, []byte("important"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(regPath, func(Command) {}); err == nil {
		t.Error("Listen replaced regular file, want refusal")
	}
}

func TestSanitizeAndValidateDisplayEnv(t *testing.T) {
	rawEnv := []string{
		"WAYLAND_DISPLAY=wayland-1",
		"DISPLAY=:0.0",
		"XDG_SESSION_TYPE=wayland",
		"XDG_CURRENT_DESKTOP=Hyprland",
		"HYPRLAND_INSTANCE_SIGNATURE=abc123_def.456-789",
		// Forbidden / dangerous keys must never pass.
		"LD_PRELOAD=/tmp/evil.so",
		"LD_LIBRARY_PATH=/tmp/evil",
		"PATH=/tmp/evil:/usr/bin",
		"HOME=/tmp/evil",
		"XDG_RUNTIME_DIR=/tmp/evil",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/evil",
		"XAUTHORITY=/tmp/evil",
		"MALFORMED_ENTRY_WITHOUT_EQUALS",
	}
	got := SanitizeDisplayEnv(rawEnv)
	want := map[string]string{
		"WAYLAND_DISPLAY":             "wayland-1",
		"DISPLAY":                     ":0.0",
		"XDG_SESSION_TYPE":            "wayland",
		"XDG_CURRENT_DESKTOP":         "Hyprland",
		"HYPRLAND_INSTANCE_SIGNATURE": "abc123_def.456-789",
	}
	if len(got) != len(want) {
		t.Fatalf("SanitizeDisplayEnv len = %d, want %d: %+v", len(got), len(want), got)
	}
	for k, wantV := range want {
		if got[k] != wantV {
			t.Errorf("SanitizeDisplayEnv[%s] = %q, want %q", k, got[k], wantV)
		}
	}

	// X11 session type and multi-colon desktop names are valid.
	x11 := ValidateDisplayEnv(map[string]string{
		"DISPLAY":             ":10",
		"XDG_SESSION_TYPE":    "x11",
		"XDG_CURRENT_DESKTOP": "ubuntu:GNOME",
	})
	if x11["DISPLAY"] != ":10" || x11["XDG_SESSION_TYPE"] != "x11" || x11["XDG_CURRENT_DESKTOP"] != "ubuntu:GNOME" {
		t.Fatalf("unexpected valid x11 env: %+v", x11)
	}

	// Invalid values and dangerous keys must all be rejected.
	bad := ValidateDisplayEnv(map[string]string{
		"LD_PRELOAD":                  "/lib/evil.so",
		"PATH":                        "/tmp",
		"XDG_RUNTIME_DIR":             "/run/user/0",
		"WAYLAND_DISPLAY":             "../wayland-1",
		"DISPLAY":                     "host:0",
		"XDG_SESSION_TYPE":            "tty",
		"XDG_CURRENT_DESKTOP":         "Hyprland;rm -rf /",
		"HYPRLAND_INSTANCE_SIGNATURE": "bad..sig",
	})
	if len(bad) != 0 {
		t.Errorf("ValidateDisplayEnv accepted bad entries: %+v", bad)
	}

	// Edge-case rejections per key.
	badCases := [][2]string{
		{"WAYLAND_DISPLAY", "."},
		{"WAYLAND_DISPLAY", ".."},
		{"WAYLAND_DISPLAY", "a..b"},
		{"WAYLAND_DISPLAY", "sub/wayland-0"},
		{"WAYLAND_DISPLAY", "wayland-0\nEVIL=1"},
		{"WAYLAND_DISPLAY", "wayland-0\x00"},
		{"WAYLAND_DISPLAY", strings.Repeat("a", 65)},
		{"DISPLAY", "evil:0;rm"},
		{"DISPLAY", ":0;rm"},
		{"DISPLAY", ":12345"},
		{"DISPLAY", ":0.1234"},
		{"DISPLAY", ""},
		{"XDG_SESSION_TYPE", "WAYLAND"},
		{"XDG_CURRENT_DESKTOP", strings.Repeat("a", 65)},
		{"XDG_CURRENT_DESKTOP", "a/b"},
		{"HYPRLAND_INSTANCE_SIGNATURE", "."},
		{"HYPRLAND_INSTANCE_SIGNATURE", ".."},
		{"HYPRLAND_INSTANCE_SIGNATURE", "a/b"},
		{"HYPRLAND_INSTANCE_SIGNATURE", strings.Repeat("a", 129)},
	}
	for _, tc := range badCases {
		if out := ValidateDisplayEnv(map[string]string{tc[0]: tc[1]}); len(out) != 0 {
			t.Errorf("ValidateDisplayEnv(%s=%q) = %+v, want empty", tc[0], tc[1], out)
		}
	}
}

func TestControlServerDisplayEnvRoundTripAndWireValidation(t *testing.T) {
	tmp := shortTempDir(t)
	sockPath := filepath.Join(tmp, "rt", "mixtape-desktop.sock")

	received := make(chan Command, 4)
	srv, err := Listen(sockPath, func(cmd Command) {
		received <- cmd
	})
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	defer closeQuiet(srv)

	if !TryActivate(sockPath, Command{
		Kind: KindOpen,
		Path: "/_desktop/this-machine",
		DisplayEnv: map[string]string{
			"WAYLAND_DISPLAY":  "wayland-2",
			"XDG_SESSION_TYPE": "wayland",
			"LD_PRELOAD":       "/tmp/evil.so",
		},
	}) {
		t.Fatal("TryActivate(open with display_env) returned false")
	}
	select {
	case got := <-received:
		if got.Kind != KindOpen || got.Path != "/_desktop/this-machine" {
			t.Fatalf("unexpected cmd: %+v", got)
		}
		if got.DisplayEnv["WAYLAND_DISPLAY"] != "wayland-2" || got.DisplayEnv["XDG_SESSION_TYPE"] != "wayland" {
			t.Fatalf("unexpected display env: %+v", got.DisplayEnv)
		}
		if _, leaked := got.DisplayEnv["LD_PRELOAD"]; leaked {
			t.Fatalf("LD_PRELOAD leaked through wire: %+v", got.DisplayEnv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for display_env open command")
	}

	// Raw JSON wire with untrusted display_env must strip disallowed keys/values.
	cmd, err := ParseCommand(`{"kind":"open","path":"/","display_env":{"WAYLAND_DISPLAY":"wayland-1","LD_PRELOAD":"/evil.so","DISPLAY":"host:0"}}` + "\n")
	if err != nil {
		t.Fatalf("ParseCommand(json) failed: %v", err)
	}
	if len(cmd.DisplayEnv) != 1 || cmd.DisplayEnv["WAYLAND_DISPLAY"] != "wayland-1" {
		t.Fatalf("ParseCommand(json) DisplayEnv = %+v, want only WAYLAND_DISPLAY=wayland-1", cmd.DisplayEnv)
	}

	// Unknown JSON fields and trailing data must be rejected.
	for _, badJSON := range []string{
		`{"kind":"open","path":"/","unknown":1}` + "\n",
		`{"kind":"open","path":"/"} {"extra":1}` + "\n",
		`{"kind":"exec","path":"/"}` + "\n",
		`{"kind":"open","path":"/../etc/passwd"}` + "\n",
	} {
		if _, err := ParseCommand(badJSON); err == nil {
			t.Errorf("ParseCommand(%q) succeeded, want error", badJSON)
		}
	}
}
