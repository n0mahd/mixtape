//go:build linux

package nativeui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// detectSystemDarkMode inspects the Linux desktop dark-mode preference off the UI thread.
// Order:
//  1. xdg-desktop-portal org.freedesktop.portal.Settings (color-scheme == 1) when DBus is active.
//  2. gsettings org.gnome.desktop.interface color-scheme / gtk-theme when DBus is active.
//  3. Omarchy current theme directory (~/.config/omarchy/current/theme) light/dark markers.
//  4. GTK_THEME environment variable (:dark suffix).
func detectSystemDarkMode(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}

	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		if dark, known := detectPortalColorScheme(ctx); known {
			return dark
		}
		if dark, known := detectGSettingsDark(ctx); known {
			return dark
		}
	}

	if dark, known := detectOmarchyThemeDark(); known {
		return dark
	}

	if gtkTheme := strings.ToLower(strings.TrimSpace(os.Getenv("GTK_THEME"))); gtkTheme != "" {
		if strings.Contains(gtkTheme, ":dark") || strings.HasSuffix(gtkTheme, "-dark") {
			return true
		}
		if strings.Contains(gtkTheme, ":light") || strings.HasSuffix(gtkTheme, "-light") {
			return false
		}
	}

	return false
}

func detectPortalColorScheme(parent context.Context) (dark, known bool) {
	cctx, cancel := context.WithTimeout(parent, 700*time.Millisecond)
	defer cancel()

	if out, err := exec.CommandContext(
		cctx, "gdbus", "call", "--session",
		"--dest", "org.freedesktop.portal.Desktop",
		"--object-path", "/org/freedesktop/portal/desktop",
		"--method", "org.freedesktop.portal.Settings.Read",
		"org.freedesktop.appearance", "color-scheme",
	).Output(); err == nil {
		return parsePortalColorSchemeOutput(string(out))
	}
	if out, err := exec.CommandContext(
		cctx, "dbus-send", "--session", "--print-reply=literal",
		"--dest=org.freedesktop.portal.Desktop",
		"/org/freedesktop/portal/desktop",
		"org.freedesktop.portal.Settings.Read",
		"string:org.freedesktop.appearance", "string:color-scheme",
	).Output(); err == nil {
		return parsePortalColorSchemeOutput(string(out))
	}
	return false, false
}

func parsePortalColorSchemeOutput(raw string) (dark, known bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	// org.freedesktop.appearance color-scheme:
	//   1 = Prefer Dark, 2 = Prefer Light, 0 = No preference.
	if strings.Contains(s, "uint32 1") || strings.Contains(s, "<uint32 1>") {
		return true, true
	}
	if strings.Contains(s, "uint32 2") || strings.Contains(s, "<uint32 2>") {
		return false, true
	}
	return false, false
}

func detectGSettingsDark(parent context.Context) (dark, known bool) {
	cctx, cancel := context.WithTimeout(parent, 500*time.Millisecond)
	defer cancel()

	if out, err := exec.CommandContext(cctx, "gsettings", "get", "org.gnome.desktop.interface", "color-scheme").Output(); err == nil {
		v := strings.ToLower(strings.Trim(strings.TrimSpace(string(out)), "'\""))
		switch v {
		case "prefer-dark":
			return true, true
		case "prefer-light":
			return false, true
		}
	}
	if out, err := exec.CommandContext(cctx, "gsettings", "get", "org.gnome.desktop.interface", "gtk-theme").Output(); err == nil {
		v := strings.ToLower(strings.Trim(strings.TrimSpace(string(out)), "'\""))
		if strings.Contains(v, "-dark") || strings.Contains(v, ":dark") {
			return true, true
		}
	}
	return false, false
}

func detectOmarchyThemeDark() (dark, known bool) {
	cfgRoot := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if cfgRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return false, false
		}
		cfgRoot = filepath.Join(home, ".config")
	}
	themeDir := filepath.Join(filepath.Clean(cfgRoot), "omarchy", "current", "theme")
	resolved, err := filepath.EvalSymlinks(themeDir)
	if err != nil {
		return false, false
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return false, false
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	// Omarchy themes place a `light.mode` marker file in light themes.
	if _, err := root.Stat("light.mode"); err == nil {
		return false, true
	}
	if _, err := root.Stat("dark.mode"); err == nil {
		return true, true
	}
	name := strings.ToLower(filepath.Base(resolved))
	if strings.Contains(name, "light") {
		return false, true
	}
	return true, true
}
