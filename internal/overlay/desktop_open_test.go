//go:build unix

package overlay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseSystemdDisplayEnvStrictAllowlist(t *testing.T) {
	raw := strings.Join([]string{
		"WAYLAND_DISPLAY=wayland-1",
		"DISPLAY=:0.0",
		"XDG_SESSION_TYPE=wayland",
		"XDG_CURRENT_DESKTOP=Hyprland",
		"HYPRLAND_INSTANCE_SIGNATURE=abc123_def.456-789",
		"LD_PRELOAD=/tmp/evil.so",
		"PATH=/tmp/evil:/usr/bin",
		"HOME=/tmp/evil",
		"XDG_RUNTIME_DIR=/tmp/evil",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/evil",
		"XAUTHORITY=/tmp/evil",
	}, "\n")
	got := parseSystemdDisplayEnv(raw)
	if len(got) != 5 {
		t.Fatalf("parseSystemdDisplayEnv len = %d, want 5: %+v", len(got), got)
	}
	if got["WAYLAND_DISPLAY"] != "wayland-1" || got["DISPLAY"] != ":0.0" ||
		got["XDG_SESSION_TYPE"] != "wayland" || got["XDG_CURRENT_DESKTOP"] != "Hyprland" ||
		got["HYPRLAND_INSTANCE_SIGNATURE"] != "abc123_def.456-789" {
		t.Fatalf("unexpected parsed map: %+v", got)
	}

	badLines := []string{
		"WAYLAND_DISPLAY=../wayland-1",
		"WAYLAND_DISPLAY=.",
		"WAYLAND_DISPLAY=..",
		"WAYLAND_DISPLAY=a/b",
		"WAYLAND_DISPLAY=" + strings.Repeat("a", 65),
		"DISPLAY=host:0",
		"DISPLAY=:0;rm",
		"XDG_SESSION_TYPE=tty",
		"XDG_CURRENT_DESKTOP=Hyprland;rm",
		"HYPRLAND_INSTANCE_SIGNATURE=bad..sig",
		"HYPRLAND_INSTANCE_SIGNATURE=" + strings.Repeat("a", 129),
		"LD_PRELOAD=/evil.so",
	}
	for _, line := range badLines {
		if m := parseSystemdDisplayEnv(line); len(m) != 0 {
			t.Errorf("parseSystemdDisplayEnv(%q) = %+v, want empty", line, m)
		}
	}
}

func TestTryOpenDesktopHeadlessGuard(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux headless display guard test")
	}
	tmp := t.TempDir()
	marker := filepath.Join(tmp, "spawned.env")
	fakeBin := filepath.Join(tmp, "mixtape-desktop")
	script := "#!/bin/sh\nenv > " + marker + "\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil { // #nosec G306 -- test executable script
		t.Fatal(err)
	}

	// 1. Truly headless (no WAYLAND_DISPLAY/DISPLAY in env or systemd) must refuse to spawn.
	cfgHeadless := DesktopOpenConfig{
		BinaryCandidates: []string{fakeBin},
		environFn:        func() []string { return []string{"HOME=" + tmp, "PATH=/usr/bin:/bin"} },
		systemdShowEnvFn: func(context.Context) (string, error) { return "", errors.New("no graphical session") },
	}
	method, err := tryOpenDesktop(context.Background(), cfgHeadless, "/", true, false)
	if method != "" || !errors.Is(err, errNoGraphicalDisplay) {
		t.Fatalf("headless tryOpenDesktop = (%q, %v), want (\"\", errNoGraphicalDisplay)", method, err)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("headless guard spawned mixtape-desktop anyway (marker exists)")
	}

	// 2. Pre-graphical service env recovers allowlisted display vars from systemd and spawns cleanly.
	cfgRecovered := DesktopOpenConfig{
		BinaryCandidates: []string{fakeBin},
		environFn:        func() []string { return []string{"HOME=" + tmp, "PATH=/usr/bin:/bin"} },
		systemdShowEnvFn: func(context.Context) (string, error) {
			return "WAYLAND_DISPLAY=wayland-1\nXDG_SESSION_TYPE=wayland\nLD_PRELOAD=/tmp/evil.so\n", nil
		},
	}
	method, err = tryOpenDesktop(context.Background(), cfgRecovered, "/", true, false)
	if err != nil || method != "launch" {
		t.Fatalf("recovered tryOpenDesktop = (%q, %v), want (\"launch\", nil)", method, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, err = os.ReadFile(marker) // #nosec G304 -- test temp file
		if err == nil && len(data) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("expected fake mixtape-desktop to write %s: %v", marker, err)
	}
	gotEnv := string(data)
	if !strings.Contains(gotEnv, "WAYLAND_DISPLAY=wayland-1") {
		t.Errorf("spawned env missing WAYLAND_DISPLAY=wayland-1:\n%s", gotEnv)
	}
	if !strings.Contains(gotEnv, "XDG_SESSION_TYPE=wayland") {
		t.Errorf("spawned env missing XDG_SESSION_TYPE=wayland:\n%s", gotEnv)
	}
	if strings.Contains(gotEnv, "LD_PRELOAD=") {
		t.Errorf("LD_PRELOAD leaked into spawned env:\n%s", gotEnv)
	}
}
