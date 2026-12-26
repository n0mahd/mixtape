//go:build unix

package control

import (
	"regexp"
	"strings"
)

var (
	waylandDisplayRe    = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,64}\z`)
	x11DisplayRe        = regexp.MustCompile(`\A:[0-9]{1,4}(\.[0-9]{1,3})?\z`)
	xdgCurrentDesktopRe = regexp.MustCompile(`\A[A-Za-z0-9:._-]{1,64}\z`)
	hyprlandSignatureRe = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,128}\z`)
)

func isValidDisplayEnvPair(key, val string) bool {
	switch key {
	case "WAYLAND_DISPLAY":
		return val != "." && !strings.Contains(val, "..") && waylandDisplayRe.MatchString(val)
	case "DISPLAY":
		return x11DisplayRe.MatchString(val)
	case "XDG_SESSION_TYPE":
		return val == "wayland" || val == "x11"
	case "XDG_CURRENT_DESKTOP":
		return xdgCurrentDesktopRe.MatchString(val)
	case "HYPRLAND_INSTANCE_SIGNATURE":
		return val != "." && !strings.Contains(val, "..") && hyprlandSignatureRe.MatchString(val)
	default:
		return false
	}
}

// SanitizeDisplayEnv extracts strictly allowlisted, syntax-validated display
// locator environment variables from KEY=VALUE entries (such as os.Environ or
// systemctl --user show-environment output). Returns nil if none are valid.
func SanitizeDisplayEnv(env []string) map[string]string {
	var out map[string]string
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || !isValidDisplayEnvPair(k, v) {
			continue
		}
		if out == nil {
			out = make(map[string]string, 5)
		}
		out[k] = v
	}
	return out
}

// ValidateDisplayEnv returns a fresh map containing only strictly allowlisted,
// syntax-validated display locator entries from in. Returns nil if none are valid.
func ValidateDisplayEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range in {
		if !isValidDisplayEnvPair(k, v) {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(in))
		}
		out[k] = v
	}
	return out
}
